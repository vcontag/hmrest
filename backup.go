package main

// CCU-Systemsicherung (.sbk) über das Sicherungsskript der CCU-Firmware.
//
// RaspberryMatic/OpenCCU bringen /bin/createBackup.sh mit – dasselbe Skript, das auch die
// automatische Sicherung der WebUI benutzt. Es speichert ReGaHSS, packt /usr/local, signiert
// das Archiv mit dem Schlüssel der CCU und legt eine .sbk-Datei ab, die sich ganz normal über
// die WebUI (Einstellungen → Systemsteuerung → Sicherheit) wieder einspielen lässt.
//
// POST /api/backup erzeugt eine Sicherung und liefert sie direkt als Download.
// Die Datei wird nur kurz unter /usr/local/tmp zwischengelagert (von der Sicherung selbst
// ausgenommen) und danach sofort gelöscht.

import (
	"context"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Überschreibbar für Tests.
var (
	backupScripts = []string{"/bin/createBackup.sh"}
	backupBaseDir = "/usr/local/tmp"
	backupTimeout = 15 * time.Minute
)

type backupState struct {
	mu      sync.Mutex
	running bool
	started time.Time
	last    map[string]interface{}
}

var backups backupState

func backupScript() string {
	for _, s := range backupScripts {
		if fi, err := os.Stat(s); err == nil && !fi.IsDir() {
			return s
		}
	}
	return ""
}

func (a *API) backupSupported() bool {
	return !a.cfg.DisableBackup && backupScript() != ""
}

// getBackup meldet, ob Sicherungen möglich sind und wie die letzte verlief.
func (a *API) getBackup(w http.ResponseWriter, r *http.Request) {
	backups.mu.Lock()
	out := map[string]interface{}{
		"supported": a.backupSupported(),
		"disabled":  a.cfg.DisableBackup,
		"script":    backupScript(),
		"running":   backups.running,
	}
	if backups.running {
		out["runningSince"] = backups.started.Format(time.RFC3339)
	}
	if backups.last != nil {
		out["last"] = backups.last
	}
	backups.mu.Unlock()
	writeJSON(w, 200, out)
}

func setLastBackup(ok bool, file string, size int64, dur time.Duration, msg string) {
	backups.mu.Lock()
	defer backups.mu.Unlock()
	backups.last = map[string]interface{}{
		"time": time.Now().Format(time.RFC3339), "success": ok, "file": file,
		"size": size, "seconds": int(dur.Round(time.Second).Seconds()),
	}
	if msg != "" {
		backups.last["error"] = msg
	}
}

// createBackup erzeugt eine .sbk-Sicherung und schickt sie als Download.
func (a *API) createBackup(w http.ResponseWriter, r *http.Request) {
	if a.cfg.DisableBackup {
		writeErr(w, httpErr(403, "Sicherung über HM-REST ist deaktiviert (disableBackup in config.json)"))
		return
	}
	script := backupScript()
	if script == "" {
		writeErr(w, httpErr(501, "Diese CCU-Firmware hat kein Sicherungsskript (%s) – unterstützt werden RaspberryMatic und OpenCCU",
			strings.Join(backupScripts, ", ")))
		return
	}

	backups.mu.Lock()
	if backups.running {
		since := backups.started
		backups.mu.Unlock()
		writeErr(w, httpErr(409, "Es läuft bereits eine Sicherung (seit %s)", since.Format("15:04:05")))
		return
	}
	backups.running, backups.started = true, time.Now()
	backups.mu.Unlock()
	start := time.Now()
	defer func() {
		backups.mu.Lock()
		backups.running = false
		backups.mu.Unlock()
	}()

	fail := func(status int, format string, args ...interface{}) {
		msg := fmt.Sprintf(format, args...)
		log.Printf("CCU-Sicherung fehlgeschlagen: %s", msg)
		setLastBackup(false, "", 0, time.Since(start), msg)
		writeErr(w, httpErr(status, "%s", msg))
	}

	if err := os.MkdirAll(backupBaseDir, 0755); err != nil {
		fail(500, "Arbeitsordner %s: %v", backupBaseDir, err)
		return
	}
	dir, err := os.MkdirTemp(backupBaseDir, "hmrest-backup-")
	if err != nil {
		fail(500, "Arbeitsordner anlegen: %v", err)
		return
	}
	defer os.RemoveAll(dir)

	log.Printf("CCU-Sicherung gestartet (von %s)", r.RemoteAddr)
	// Bricht der Client ab, wird auch das Skript beendet.
	ctx, cancel := context.WithTimeout(r.Context(), backupTimeout)
	defer cancel()
	out, err := exec.CommandContext(ctx, script, dir).CombinedOutput()
	if err != nil {
		if ctx.Err() == context.DeadlineExceeded {
			fail(504, "Sicherung nach %s abgebrochen", backupTimeout)
			return
		}
		if r.Context().Err() != nil {
			log.Printf("CCU-Sicherung: Client hat abgebrochen")
			setLastBackup(false, "", 0, time.Since(start), "vom Client abgebrochen")
			return
		}
		fail(502, "%s: %v%s", filepath.Base(script), err, tail(out, 400))
		return
	}

	files, _ := filepath.Glob(filepath.Join(dir, "*.sbk"))
	if len(files) == 0 {
		fail(502, "Sicherungsskript hat keine .sbk-Datei erzeugt%s", tail(out, 400))
		return
	}
	sort.Strings(files)
	path := files[len(files)-1]
	f, err := os.Open(path)
	if err != nil {
		fail(500, "Sicherung lesen: %v", err)
		return
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil || fi.Size() == 0 {
		fail(502, "Sicherungsdatei ist leer")
		return
	}

	name := filepath.Base(path)
	h := w.Header()
	h.Set("Content-Type", "application/octet-stream")
	h.Set("Content-Disposition", fmt.Sprintf("attachment; filename=%q", name))
	h.Set("Content-Length", strconv.FormatInt(fi.Size(), 10))
	h.Set("X-Backup-Filename", name)
	h.Set("Cache-Control", "no-store")
	w.WriteHeader(200)
	n, err := io.Copy(w, f)
	if err != nil {
		log.Printf("CCU-Sicherung %s: Übertragung abgebrochen nach %d Bytes: %v", name, n, err)
		setLastBackup(false, name, fi.Size(), time.Since(start), "Übertragung abgebrochen")
		return
	}
	log.Printf("CCU-Sicherung %s (%d Bytes) in %s übertragen", name, n, time.Since(start).Round(time.Second))
	setLastBackup(true, name, fi.Size(), time.Since(start), "")
}

// tail liefert die letzten Zeichen der Skriptausgabe für Fehlermeldungen.
func tail(b []byte, n int) string {
	s := strings.TrimSpace(string(b))
	if s == "" {
		return ""
	}
	if len(s) > n {
		s = "…" + s[len(s)-n:]
	}
	return " – " + s
}

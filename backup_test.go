package main

import (
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeBackupScript legt ein Skript an, das wie createBackup.sh eine .sbk im übergebenen Ordner erzeugt.
func fakeBackupScript(t *testing.T, body string) {
	t.Helper()
	dir := t.TempDir()
	script := filepath.Join(dir, "createBackup.sh")
	if err := os.WriteFile(script, []byte("#!/bin/sh\n"+body+"\n"), 0755); err != nil {
		t.Fatal(err)
	}
	oldS, oldB, oldT := backupScripts, backupBaseDir, backupTimeout
	backupScripts, backupBaseDir = []string{script}, filepath.Join(dir, "tmp")
	t.Cleanup(func() {
		backupScripts, backupBaseDir, backupTimeout = oldS, oldB, oldT
		backups = backupState{}
	})
}

func post(t *testing.T, url string) (*http.Response, []byte) {
	t.Helper()
	req, _ := http.NewRequest("POST", url, nil)
	req.Header.Set("X-API-Key", "geheim")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp, b
}

func TestBackupDownload(t *testing.T) {
	fakeBackupScript(t, `printf 'SBK-INHALT' > "$1/ccu-3.83.6-2026-11-28-2210.sbk"`)
	srv, _, _ := setup(t)

	_, m, _ := do(t, "GET", srv.URL+"/api/info", "")
	if m["backup"] != true {
		t.Fatalf("/api/info meldet keine Sicherung: %v", m["backup"])
	}
	resp, b := post(t, srv.URL+"/api/backup")
	if resp.StatusCode != 200 || string(b) != "SBK-INHALT" {
		t.Fatalf("Download: %d %q", resp.StatusCode, b)
	}
	if fn := resp.Header.Get("X-Backup-Filename"); fn != "ccu-3.83.6-2026-11-28-2210.sbk" {
		t.Fatalf("Dateiname: %q", fn)
	}
	if !strings.Contains(resp.Header.Get("Content-Disposition"), "attachment") {
		t.Fatalf("Content-Disposition fehlt")
	}
	// Arbeitsordner wieder aufgeräumt
	left, _ := filepath.Glob(filepath.Join(backupBaseDir, "*"))
	if len(left) != 0 {
		t.Fatalf("Reste im Arbeitsordner: %v", left)
	}
	_, st, _ := do(t, "GET", srv.URL+"/api/backup", "")
	last, _ := st["last"].(map[string]interface{})
	if last["success"] != true || last["size"] != float64(10) {
		t.Fatalf("Status: %v", st)
	}
}

func TestBackupScriptFails(t *testing.T) {
	fakeBackupScript(t, `echo "kein Platz" >&2; exit 2`)
	srv, _, _ := setup(t)
	code, m, _ := do(t, "POST", srv.URL+"/api/backup", "")
	if code != 502 || !strings.Contains(m["error"].(string), "kein Platz") {
		t.Fatalf("erwartet 502 mit Skriptausgabe: %d %v", code, m)
	}
	_, st, _ := do(t, "GET", srv.URL+"/api/backup", "")
	if last, _ := st["last"].(map[string]interface{}); last["success"] != false {
		t.Fatalf("Status: %v", st)
	}
}

func TestBackupUnsupportedAndDisabled(t *testing.T) {
	fakeBackupScript(t, "exit 0")
	backupScripts = []string{"/gibt/es/nicht.sh"}
	srv, _, api := setup(t)
	if code, _, _ := do(t, "POST", srv.URL+"/api/backup", ""); code != 501 {
		t.Fatalf("ohne Skript: %d", code)
	}
	api.cfg.DisableBackup = true
	if code, _, _ := do(t, "POST", srv.URL+"/api/backup", ""); code != 403 {
		t.Fatalf("deaktiviert: %d", code)
	}
}

func TestBackupReadOnlyAndAuth(t *testing.T) {
	fakeBackupScript(t, `printf 'x' > "$1/a.sbk"`)
	srv, _, api := setup(t)
	api.cfg.ReadOnly = true
	if resp, _ := post(t, srv.URL+"/api/backup"); resp.StatusCode != 200 {
		t.Fatalf("Nur-Lesen-Modus sollte Sicherung erlauben: %d", resp.StatusCode)
	}
	resp, err := http.Post(srv.URL+"/api/backup", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 401 {
		t.Fatalf("ohne Key: %d", resp.StatusCode)
	}
}

func TestBackupOnlyOneAtATime(t *testing.T) {
	fakeBackupScript(t, `sleep 1; printf 'x' > "$1/a.sbk"`)
	srv, _, _ := setup(t)
	var wg sync.WaitGroup
	codes := make([]int, 2)
	for i := range codes {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			time.Sleep(time.Duration(i) * 200 * time.Millisecond)
			resp, _ := post(t, srv.URL+"/api/backup")
			codes[i] = resp.StatusCode
		}(i)
	}
	wg.Wait()
	if codes[0] != 200 || codes[1] != 409 {
		t.Fatalf("erwartet 200/409, bekommen %v", codes)
	}
}

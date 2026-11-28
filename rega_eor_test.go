package main

import "testing"

func TestSysvarRecordsMultiline(t *testing.T) {
	out := "V\t1\tText\t20\t11\t\t\tts\t\t\t\t\tZeile 1\nZeile 2\t#EOR#\n" +
		"V\t2\tZahl\t4\t0\t\t\tts\t0\t10\t\t\t3.5\t#EOR#\n"
	recs := sysvarRecords(out)
	if len(recs) != 2 {
		t.Fatalf("erwartet 2 Datensätze, bekommen %d: %q", len(recs), recs)
	}
	if recs[0][12] != "Zeile 1\nZeile 2" || recs[1][12] != "3.5" {
		t.Fatalf("falsch: %q", recs)
	}
	// alte Ausgabe ohne Endmarke
	if n := len(sysvarRecords("V\t1\ta\nV\t2\tb\n")); n != 2 {
		t.Fatalf("Fallback zeilenweise: %d", n)
	}
}

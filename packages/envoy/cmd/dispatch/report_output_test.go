package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/causepaths"
)

// errCut is the error of a standard output that stops taking text partway, as a disk that fills
// does.
var errCut = errors.New("no space left on device")

// cutWriter takes left bytes, then fails each write with errCut.
type cutWriter struct{ left int }

func (w *cutWriter) Write(p []byte) (int, error) {
	if len(p) <= w.left {
		w.left -= len(p)
		return len(p), nil
	}
	n := w.left
	w.left = 0
	return n, errCut
}

// The text report is each evidence program's product, so a program whose standard output takes
// only part of its report exits 2 and names the failed write on standard error, never exiting 0, 1
// or 3 over a cut report. Each program first writes its whole report to a buffer, which proves its
// arguments good; the cut output then takes half of that report.
func TestAnEvidenceReportCutByItsOutputExits2(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	from := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	to := from.Add(time.Hour)
	log := filepath.Join(dir, "export.json")
	if err := os.WriteFile(log, []byte("[]"), 0o600); err != nil {
		t.Fatal(err)
	}
	processes := filepath.Join(dir, "processes.json")
	data, err := json.Marshal(causepaths.Enumeration{From: from, To: to, Processes: []causepaths.Process{{Source: "dispatch-b"}}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(processes, data, 0o600); err != nil {
		t.Fatal(err)
	}
	span := []string{"--from", stampOf(from), "--to", stampOf(to)}
	for _, row := range []struct {
		name string
		run  func(stdout, stderr io.Writer) int
	}{
		{"long-transactions", func(stdout, stderr io.Writer) int {
			return readLongTransactions(span, strings.NewReader(""), stdout, stderr)
		}},
		{"serving-processes", func(stdout, stderr io.Writer) int {
			return servingProcesses(context.Background(), append(span, log), nil, stdout, stderr)
		}},
		{"production-hour", func(stdout, stderr io.Writer) int {
			return productionHour(context.Background(), []string{"--baseline-from", stampOf(from), "--baseline-to", stampOf(to),
				"--baseline", log, "--roll", stampOf(from)}, nil, stdout, stderr)
		}},
		{"cause-paths", func(stdout, stderr io.Writer) int {
			return causePaths(context.Background(), append(span, "--local", "--processes", processes, log), nil, stdout, stderr)
		}},
	} {
		var whole, stderr bytes.Buffer
		if code := row.run(&whole, &stderr); code == 2 || whole.Len() < 2 || stderr.Len() != 0 {
			t.Fatalf("%s to an output that takes its whole report: exit %d, stdout %q, stderr %q; want a report and no error", row.name, code, &whole, &stderr)
		}
		stderr.Reset()
		cut := &cutWriter{left: whole.Len() / 2}
		if code := row.run(cut, &stderr); code != 2 || !strings.Contains(stderr.String(), errCut.Error()) {
			t.Errorf("%s to an output that takes %d of its report's %d bytes: exit %d, stderr %q; want exit 2 naming %q", row.name, whole.Len()/2, whole.Len(), code, &stderr, errCut)
		}
	}
}

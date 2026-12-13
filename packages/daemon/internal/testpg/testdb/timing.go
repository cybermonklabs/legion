package testdb

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// The template part of a test target's start: one JSON object
// {"service": "postgres", "part": "template", "seconds": …, "pid": …} on a line of its own,
// appended to services-start.jsonl in the directory where Bazel keeps a test's undeclared outputs
// ($TEST_UNDECLARED_OUTPUTS_DIR, which each CI job's bazel-bep-* artifact keeps), and written
// nowhere when that directory is not set, as under a plain go test. The Postgres launcher writes
// the server's own parts to the same file in the same shape (bazel/postgres/pg_server.sh); pid is
// this test process's. The optional server is host:port, with no credential or database name.
const (
	outputsVariable = "TEST_UNDECLARED_OUTPUTS_DIR"
	timingFile      = "services-start.jsonl"
)

// timingMu keeps two templates of this process from interleaving their lines. Another process
// appends its own lines whole: each is one write to a file opened to append.
var timingMu sync.Mutex

// writeTemplateTiming appends the line of a template that took took to make, and answers why it
// could not.
func writeTemplateTiming(took time.Duration, server string) error {
	dir := os.Getenv(outputsVariable)
	if dir == "" {
		return nil
	}
	line, err := json.Marshal(struct {
		Service string  `json:"service"`
		Part    string  `json:"part"`
		Seconds float64 `json:"seconds"`
		PID     int     `json:"pid"`
		Server  string  `json:"server,omitempty"`
	}{"postgres", "template", took.Seconds(), os.Getpid(), server})
	if err != nil {
		return fmt.Errorf("encode the template's timing line: %w", err)
	}
	path := filepath.Join(dir, timingFile)
	timingMu.Lock()
	defer timingMu.Unlock()
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o644)
	if err != nil {
		return fmt.Errorf("open %s for the template's timing line: %w", path, err)
	}
	_, err = file.Write(append(line, '\n'))
	if err == nil {
		_, err = file.Write(append(line, '\n'))
	}
	if closeErr := file.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return fmt.Errorf("append the template's timing line to %s: %w", path, err)
	}
	return nil
}

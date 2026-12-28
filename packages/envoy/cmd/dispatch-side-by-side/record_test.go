package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/sidebyside"
)

// A recorder that stops writing requests in one world, as a drive that waits on nothing does, ends
// the run once the world has run past its bound, naming the world, the drive and how many requests
// it had written; until then, the run says every beat where the recorder is.
func TestARecorderThatStallsInAWorldEndsTheRunNamingWhereItStopped(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, sidebyside.ProgressFile), []byte("world writes, test hooks on: start\n"+
		"drive writes, test hooks on: GET /api/v2/asks\n"+
		"drive writes, test hooks on: PUT /api/v2/test/pause\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, sidebyside.RequestsFile), []byte("{}\n{}\n{}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	recorder := &process{name: "the recorder", log: filepath.Join(dir, "record.log"), ended: make(chan struct{})}
	var progress bytes.Buffer
	err := (&both{}).record(t.Context(), recorder, dir, recordBounds{whole: time.Hour, world: 2 * time.Second, beat: 500 * time.Millisecond}, &progress)
	if err == nil {
		t.Fatal("the run went on past the world's bound")
	}
	for _, named := range []string{"writes, test hooks on: PUT /api/v2/test/pause", "3 requests"} {
		if !strings.Contains(err.Error(), named) {
			t.Errorf("the run's end %q does not name %q", err, named)
		}
	}
	if !strings.Contains(progress.String(), "recording: drive writes, test hooks on: PUT /api/v2/test/pause; 3 requests written") {
		t.Errorf("the beats %q do not say where the recorder is", progress.String())
	}
}

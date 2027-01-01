package main

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/sidebyside"
)

// A recorder that stops writing requests, as a drive that waits on nothing does, ends the run once
// it has written none for its bound, naming the drive and how many requests it had written; until
// then, the run says every beat where the recorder is.
func TestARecorderThatStallsInAWorldEndsTheRunNamingWhereItStopped(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, sidebyside.ProgressFile), []byte("GET /api/v2/asks\nPUT /api/v2/test/pause\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, sidebyside.RequestsFile), []byte("{}\n{}\n{}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	recorder := &process{name: "the recorder", log: filepath.Join(dir, "record.log"), ended: make(chan struct{})}
	var progress bytes.Buffer
	err := (&both{name: "writes, test hooks on"}).record(t.Context(), recorder, dir, recordBounds{silence: 2 * time.Second, beat: 500 * time.Millisecond}, &progress)
	if err == nil {
		t.Fatal("the run went on past the bound")
	}
	for _, named := range []string{"PUT /api/v2/test/pause", "3 requests"} {
		if !strings.Contains(err.Error(), named) {
			t.Errorf("the run's end %q does not name %q", err, named)
		}
	}
	if !strings.Contains(progress.String(), "writes, test hooks on: recording: PUT /api/v2/test/pause; 3 requests written") {
		t.Errorf("the beats %q do not say where the recorder is", progress.String())
	}
}

// The time that a world takes depends on the machine, so a recorder that writes requests goes on.
func TestARecorderThatWritesRequestsGoesOnPastTheBound(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	synctest.Test(t, func(t *testing.T) {
		recorder := &process{name: "the recorder", log: filepath.Join(dir, "record.log"), ended: make(chan struct{})}
		wrote := make(chan error, 1)
		go func() {
			for requests := range 60 {
				time.Sleep(time.Minute)
				if err := os.WriteFile(filepath.Join(dir, sidebyside.RequestsFile), bytes.Repeat([]byte("{}\n"), requests+1), 0o644); err != nil {
					wrote <- err
					return
				}
			}
			wrote <- os.WriteFile(filepath.Join(dir, sidebyside.RecordFile), []byte("{}"), 0o644)
		}()
		err := (&both{name: "writes, test hooks on"}).record(t.Context(), recorder, dir, recordBounds{silence: 2 * time.Minute, beat: 10 * time.Minute}, new(bytes.Buffer))
		if err := errors.Join(err, <-wrote); err != nil {
			t.Fatal(err)
		}
	})
}

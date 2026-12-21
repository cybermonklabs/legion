//go:build unix

// packages/envoy/cmd/cipher/pending_note_unix_test.go
//
// Notes of one pending request written at once (writePendingNote), as the sessions of one sign-in
// write them when several are refused over the same request in the same minute, while readers that
// take no lock read them, as recordedPending and the renewer do. Unix-only: the writers order
// themselves by a flock.
package main

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

// TestNotesWrittenAtOnceLeaveAWholeNote: two hundred writers of one request's note, half with what
// the request asked for (a longer note) and half with an ask refused over it (a shorter one), at
// once, beside readers that read the file throughout. Every read the readers make is a whole note,
// never a part of one; the note left says what the request asked for, since a note of a refused ask
// never replaces one of what it asked for at the same source, whichever writer comes last; and the
// renewal directory holds no temporary file afterwards.
func TestNotesWrittenAtOnceLeaveAWholeNote(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, renewalPendingDir), 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, renewalPendingDir, heldRequestID)
	source := noteSource{Enrollment: "enr-sign-in", Broker: strings.Repeat("a", 64), SessionID: new("session-a")}
	asked := askedNote(source, []string{"GCLOUD_EXAMPLE", "GITHUB_EXAMPLE_READ"}, []string{"example-org/first-repository", "example-org/second-repository"})
	refused := blockedNote(source, []string{"GCLOUD_EXAMPLE"})

	stop := make(chan struct{})
	var reads, partial atomic.Int64
	var readers sync.WaitGroup
	for range 2 {
		readers.Add(1)
		go func() {
			defer readers.Done()
			for {
				select {
				case <-stop:
					return
				default:
				}
				raw, err := os.ReadFile(path)
				if errors.Is(err, fs.ErrNotExist) {
					continue
				}
				if err != nil {
					t.Errorf("read the note: %v", err)
					return
				}
				reads.Add(1)
				var note pendingNote
				if err := json.Unmarshal(raw, &note); err != nil || !(note.asked() || len(note.Blocked) > 0) {
					partial.Add(1)
				}
			}
		}()
	}
	var writers sync.WaitGroup
	for i := range 200 {
		writers.Add(1)
		go func() {
			defer writers.Done()
			note := refused
			if i%2 == 0 {
				note = asked
			}
			if err := writePendingNote(dir, heldRequestID, note); err != nil {
				t.Errorf("writer %d: %v", i, err)
			}
		}()
	}
	writers.Wait()
	close(stop)
	readers.Wait()

	if n := partial.Load(); n != 0 {
		t.Errorf("%d of %d reads beside the writers were not a whole note", n, reads.Load())
	}
	left, ok := readPendingNote(path)
	if !ok || !slices.Equal(left.Names, asked.Names) || !slices.Equal(left.Locations, asked.Locations) || !left.noteSource.matches(source) {
		t.Errorf("the note left is %+v (%t); want what the request asked for, %+v", left, ok, asked)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	if want := []string{renewalPendingDir, renewalPendingLockFile}; !slices.Equal(names, want) {
		t.Errorf("the renewal directory holds %q; want %q, no temporary file", names, want)
	}
}

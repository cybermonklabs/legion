//go:build memory && testhooks

package main

import (
	"net/http"
	"os"
	"path/filepath"
	"runtime/pprof"
	"strings"
	"testing"
	"time"
)

// If this test fails because it is brittle, delete it.
func TestAColdEditOfTheHeaviestDocumentsStaysWithinTheMemoryBound(t *testing.T) {
	t.Parallel()
	profile, err := os.Create(filepath.Join(os.Getenv("TEST_UNDECLARED_OUTPUTS_DIR"), "cold-edit-fixture.pprof"))
	if err != nil {
		t.Fatal(err)
	}
	if err := pprof.StartCPUProfile(profile); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		pprof.StopCPUProfile()
		if err := profile.Close(); err != nil {
			t.Error(err)
		}
	})
	for _, shape := range heaviestAdmittedShapes(t) {
		t.Run(shape.name, func(t *testing.T) {
			t.Parallel()
			memory, artifactID := storedCopy(t, shape, nil).open(t)
			server := memory.start(t)
			startEdit := time.Now()
			peak := server.peakAboveIdle(t, func() {
				answer := server.edit(t, artifactID, map[string]any{"op": "replace", "find": sentinelWord, "with": "wird"})
				if answer.status != http.StatusOK {
					t.Fatalf("a one-word edit of %s answered %d %.300s, want 200", shape.name, answer.status, answer.body)
				}
				memory.waitForSettled(t, artifactID)
			})
			t.Logf("cold edit and settlement window: %s", time.Since(startEdit))
			server.kill(t)
			t.Logf("%s: a cold one-word edit and its settlement, %d MiB above idle", shape.name, peak>>20)
			if peak > requestMemoryBound {
				t.Errorf("a cold one-word edit of %s held %d MiB above idle, want at most %d MiB", shape.name, peak>>20, requestMemoryBound>>20)
			}
		})
	}
}

const sentinelWord = "wurd"

func withSentinelWord(t *testing.T, markdown string) string {
	t.Helper()
	at := strings.LastIndex(markdown, "\n\nword ")
	if at < 0 {
		t.Fatalf("no padding in the document")
	}
	return markdown[:at] + "\n\n" + sentinelWord + " " + markdown[at+len("\n\nword "):]
}

//go:build memory && testhooks

package main

import (
	"net/http"
	"strings"
	"testing"
)

// If this test fails because it is brittle, delete it.
func TestAColdEditOfTheHeaviestDocumentsStaysWithinTheMemoryBound(t *testing.T) {
	t.Parallel()
	for _, build := range heaviestAdmittedBuilds() {
		t.Run(build.subtestName(), func(t *testing.T) {
			t.Parallel()
			shape := requireAdmittedShape(t, build)
			storedMemoryRun(shape.name).Add(1)
			memory, artifactID := storedCopyForConsumer(t, shape).open(t)
			server := memory.start(t)
			peak := server.peakAboveIdle(t, func() {
				answer := server.edit(t, artifactID, map[string]any{"op": "replace", "find": sentinelWord, "with": "wird"})
				if answer.status != http.StatusOK {
					t.Fatalf("a one-word edit of %s answered %d %.300s, want 200", shape.name, answer.status, answer.body)
				}
				memory.waitForSettled(t, artifactID)
			})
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

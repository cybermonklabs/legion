//go:build memory && testhooks

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

var storedMemoryRuns sync.Map

const storedMemoryGroupsEnv = "DISPATCH_TEST_STORED_MEMORY_GROUPS"

func storedMemoryRun(shape string) *atomic.Int64 {
	run, _ := storedMemoryRuns.LoadOrStore(shape, new(atomic.Int64))
	return run.(*atomic.Int64)
}

type storedReading struct {
	uploadResult
	peak int64
}

func storedCopy(t *testing.T, shape admittedShape, onBuilt func(storedReading)) memoryTemplate[string] {
	t.Helper()
	requireMemoryLinux(t)
	key := fmt.Sprintf("stored %s #%d", shape.name, storedMemoryRun(shape.name).Load())
	return memorySnapshotFromSeed(t, key, func(t *testing.T, h *memoryHarness) string {
		markdown := withSentinelWord(t, shape.markdown)
		requireStoredCopyWeight(t, shape, markdown)
		writer := h.start(t)
		var upload uploadResult
		peak := writer.peakAboveIdle(t, func() {
			upload = writer.upload(t, "json", h.issue, markdown)
			h.waitForSettlement(t, upload)
		})
		if upload.status != http.StatusCreated {
			t.Fatalf("upload of the heaviest %s the limit admits: status %d body %.300s, want 201", shape.name, upload.status, upload.body)
		}
		writer.stop(t)
		h.drainAfterSnapshotBuild(t, writer.base, nil)
		onBuilt(storedReading{uploadResult: upload, peak: peak})
		return upload.artifactID
	})
}

func storedCopyForConsumer(t *testing.T, shape admittedShape) memoryTemplate[string] {
	t.Helper()
	return storedCopy(t, shape, func(reading storedReading) {
		if os.Getenv(storedMemoryGroupsEnv) != "" {
			t.Fatalf("the paired cold edit built its own stored copy of %s, want the copy from the measured upload", shape.name)
		}
		t.Logf("built the stored copy of %s: %d MiB above idle in %s (want at most %d MiB, not asserted here: the TestTheHeaviestStoredDocumentsStayWithinTheMemoryBound part that holds this shape asserts it)",
			shape.name, reading.peak>>20, reading.elapsed, requestMemoryBound>>20)
	})
}

func fullMarginStoredCopy(t *testing.T, shape admittedShape, documentIndexSlot chan struct{}) memoryTemplate[string] {
	t.Helper()
	requireMemoryLinux(t)
	seed := &seededMemory
	if documentIndexSlot != nil {
		seed = mediumMemorySeed(t)
	}
	return memorySnapshot(t, "full-margin stored "+shape.name, seed, func(t *testing.T, h *memoryHarness) string {
		markdown := withSentinelWord(t, shape.markdown)
		requireStoredCopyWeight(t, shape, markdown)
		body, err := json.Marshal(map[string]any{
			"name":    fmt.Sprintf("memory-%d.md", time.Now().UnixNano()),
			"content": markdown,
			"actor":   map[string]string{"kind": "session", "id": "memory-test"},
		})
		if err != nil {
			t.Fatalf("encode upload of %s: %v", shape.name, err)
		}
		var created struct {
			Artifact struct{ ID string }
		}
		h.buildSnapshotFixture(t, documentIndexSlot, func(ctx context.Context, handler http.Handler) error {
			answer := postMemoryFixture(ctx, handler, "/api/v1/issues/"+h.issue+"/artifacts", bytes.NewReader(body), "Authorization", "Bearer "+memoryTestToken)
			if answer.Code != http.StatusCreated {
				return fmt.Errorf("upload of the heaviest %s the limit admits: status %d body %.300s, want 201", shape.name, answer.Code, answer.Body.Bytes())
			}
			if err := json.Unmarshal(answer.Body.Bytes(), &created); err != nil {
				return fmt.Errorf("decode the upload of %s: %w", shape.name, err)
			}
			if created.Artifact.ID == "" {
				return fmt.Errorf("upload of %s returned no artifact ID", shape.name)
			}
			return nil
		})
		return created.Artifact.ID
	})
}

func requireLiveUploadSettles(t *testing.T) {
	t.Helper()
	h := newMemoryHarness(t)
	writer := h.startWriter(t)
	t.Logf("live upload fixture: pid=%d test=%s db=%s", writer.pid, writer.testName, writer.dbName)
	const name = "memory-upload-settlement.md"
	created, err := writer.tryUploadNamed("json", h.issue, name, "First paragraph.\n")
	if err != nil {
		t.Fatal(err)
	}
	if created.status != http.StatusCreated || created.artifactID == "" {
		t.Fatalf("live upload answered %d %.300s, want 201 and an artifact ID", created.status, created.body)
	}
	t.Log("live upload returned HTTP 201")
	h.waitForSettlement(t, created)
	t.Log("live fresh upload settled before its named lookup")
	base, err := writer.uploadBase(h.issue, name)
	if err != nil {
		t.Fatal(err)
	}
	if base["document"] == "" {
		t.Fatalf("existing upload by name returned no document token for %q", name)
	}
	replaced, err := writer.tryUploadNamed("json", h.issue, name, "Second paragraph.\n")
	if err != nil {
		t.Fatal(err)
	}
	if replaced.status != http.StatusCreated || replaced.artifactID != created.artifactID {
		t.Fatalf("live replacement upload answered %d %.300s, want 201 for the original artifact %s", replaced.status, replaced.body, created.artifactID)
	}
	t.Log("live replacement upload returned HTTP 201")
	h.waitForSettlement(t, replaced)
	t.Log("live replacement upload settled before its server stopped")
	writer.stop(t)
}

func requireStoredCopyWeight(t *testing.T, shape admittedShape, markdown string) {
	t.Helper()
	if len(markdown) != len(shape.markdown) {
		t.Fatalf("sentinel copy of %s has %d bytes, want %d", shape.name, len(markdown), len(shape.markdown))
	}
	measure := func(kind, markdown string) pmdoc.DocumentSize {
		t.Helper()
		tree, err := pmdoc.Parse(markdown)
		if err != nil {
			t.Fatalf("parse the %s of %s: %v", kind, shape.name, err)
		}
		rendered, err := pmdoc.Render(tree)
		if err != nil {
			t.Fatalf("render the %s of %s: %v", kind, shape.name, err)
		}
		return pmdoc.MeasureDocument(rendered)
	}
	plain := measure("plain document", shape.markdown)
	if stored := measure("sentinel copy", markdown); stored != plain {
		t.Fatalf("sentinel copy of %s weighs %+v, want %+v", shape.name, stored, plain)
	}
}

func requireStoredMemoryGroups(t *testing.T) {
	t.Helper()
	value := os.Getenv(storedMemoryGroupsEnv)
	if value == "" {
		return
	}
	var groups struct {
		Paired  [][]string
		Escaped []string
	}
	if err := json.Unmarshal([]byte(value), &groups); err != nil {
		t.Fatalf("read the stored-memory groups selected by Bazel: %v", err)
	}
	requireMemoryShapeCoverage(t, heaviestAdmittedBuilds(), groups.Paired)
	requireMemoryShapeCoverage(t, escapedAdmittedBuilds(), [][]string{groups.Escaped})
}

func requireMemoryShapeCoverage(t *testing.T, builds []admittedBuild, groups [][]string) {
	t.Helper()
	counts := make(map[string]int)
	for _, group := range groups {
		for _, name := range group {
			counts[name]++
		}
	}
	for _, build := range builds {
		name := build.subtestName()
		if counts[name] != 1 {
			t.Fatalf("the shape %q is selected by %d Bazel parts, want exactly one", name, counts[name])
		}
		delete(counts, name)
	}
	if len(counts) != 0 {
		t.Fatalf("Bazel parts name unknown memory shapes: %v", counts)
	}
}

// If this test fails because it is brittle, delete it.
//
//nolint:paralleltest // the paired cold edits clone the copies whose uploads this test measures.
func TestTheHeaviestStoredDocumentsStayWithinTheMemoryBound(t *testing.T) {
	requireStoredMemoryGroups(t)
	for _, build := range slices.Concat(heaviestAdmittedBuilds(), escapedAdmittedBuilds()) {
		t.Run(build.subtestName(), func(t *testing.T) {
			t.Parallel()
			requireMemoryLinux(t)
			shape := requireAdmittedShape(t, build)
			storedMemoryRun(shape.name).Add(1)
			var reading storedReading
			var built bool
			stored := storedCopy(t, shape, func(measured storedReading) {
				reading, built = measured, true
			})
			textDB, artifactID := stored.open(t)
			if !built {
				t.Fatalf("copy %q was built by another test before this row ran", stored.built.Key)
			}
			peak := reading.peak
			t.Logf("%s: stored, %d MiB above idle in %s", shape.name, peak>>20, reading.elapsed)
			if peak > requestMemoryBound {
				t.Errorf("storing %s held %d MiB above idle, want at most %d MiB", shape.name, peak>>20, requestMemoryBound>>20)
			}

			blocksDB, _ := stored.open(t)
			websocketDB, _ := stored.open(t)
			dispatchSlots.reserve(t, 3)
			reads := [...]*memoryWindow{
				{
					name: "text", harness: textDB, kill: true,
					during: func(p *memoryServer) error { return p.tryGet("/api/v1/artifacts/" + artifactID + "/text") },
				},
				{
					name: "blocks", harness: blocksDB, kill: true,
					during: func(p *memoryServer) error { return p.tryGet("/api/v1/artifacts/" + artifactID + "/blocks") },
				},
				{
					name: "websocket load", harness: websocketDB, kill: true,
					during: func(p *memoryServer) error { return p.tryLoadOverWebsocket(artifactID) },
				},
			}
			group := atOnce(t)
			group.start(reads[:]...)
			group.wait()
			for _, read := range reads {
				peak := read.peak
				t.Logf("%s: %s read, %d MiB above idle", shape.name, read.name, peak>>20)
				if peak > requestMemoryBound {
					t.Errorf("%s read of %s held %d MiB above idle, want at most %d MiB", read.name, shape.name, peak>>20, requestMemoryBound>>20)
				}
			}
			if shape.name == coldReadShapeName {
				seedDB, _ := stored.open(t)
				requireSeededCopyIsTheUpload(t, seedDB, artifactID, withSentinelWord(t, shape.markdown))
			}
		})
	}
}

//go:build memory && testhooks

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

var storedMemoryRun atomic.Int64

func storedCopyKey(shape admittedShape) string {
	return fmt.Sprintf("stored %s #%d", shape.name, storedMemoryRun.Load())
}

type storedReading struct {
	uploadResult
	peak int64
}

func storedCopy(t *testing.T, shape admittedShape, onBuilt func(storedReading)) memoryTemplate[string] {
	t.Helper()
	requireMemoryLinux(t)
	return memorySnapshotFromSeed(t, storedCopyKey(shape), func(t *testing.T, h *memoryHarness) string {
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
	return routedStoredCopy(t, shape, storedCopyKey(shape), nil)
}

func fullMarginStoredCopy(t *testing.T, shape admittedShape, documentIndexSlot chan struct{}) memoryTemplate[string] {
	t.Helper()
	return routedStoredCopy(t, shape, "full-margin stored "+shape.name, documentIndexSlot)
}

func routedStoredCopy(t *testing.T, shape admittedShape, key string, documentIndexSlot chan struct{}) memoryTemplate[string] {
	t.Helper()
	requireMemoryLinux(t)
	seed := &seededMemory
	if documentIndexSlot != nil {
		seed = mediumMemorySeed(t)
	}
	return memorySnapshot(t, key, seed, func(t *testing.T, h *memoryHarness) string {
		markdown := withSentinelWord(t, shape.markdown)
		requireStoredCopyWeight(t, shape, markdown)
		body, err := json.Marshal(map[string]any{
			"name":    fmt.Sprintf("memory-%d.md", time.Now().UnixNano()),
			"content": string(bytes.ReplaceAll([]byte(markdown), []byte(sentinelWord), []byte("gone"))),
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

// If this test fails because it is brittle, delete it.
//
//nolint:paralleltest // it builds the stored copies that the parallel tests clone, so it ends before they resume.
func TestTheHeaviestStoredDocumentsStayWithinTheMemoryBound(t *testing.T) {
	storedMemoryRun.Add(1)
	for _, shape := range append(heaviestAdmittedShapes(t), escapedAdmittedShapes(t)...) {
		t.Run(shape.name, func(t *testing.T) {
			t.Parallel()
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

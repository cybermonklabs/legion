//go:build memory

package main

import (
	"fmt"
	"net/http"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// storedMemoryRun advances before HeaviestStored's rows start, so -count measures each run's
// uploads. A run that selects only consumers uses zero.
var storedMemoryRun atomic.Int64

type storedReading struct {
	uploadResult
	peak int64
}

// storedCopy builds a shape's copy on the seeded database. Only the caller that builds it gets
// the upload reading; every caller gets the same artifact ID when it opens a clone.
func storedCopy(t *testing.T, shape admittedShape, onBuilt func(storedReading)) memoryTemplate[string] {
	t.Helper()
	requireMemoryLinux(t)
	key := fmt.Sprintf("stored %s #%d", shape.name, storedMemoryRun.Load())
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
		h.drainOwed(t, writer.base)
		onBuilt(storedReading{uploadResult: upload, peak: peak})
		return upload.artifactID
	})
}

// storedCopyForConsumer reports the upload reading only if this consumer built the copy.
// HeaviestStored alone asserts the upload bound.
func storedCopyForConsumer(t *testing.T, shape admittedShape) memoryTemplate[string] {
	t.Helper()
	return storedCopy(t, shape, func(reading storedReading) {
		t.Logf("built the stored copy of %s: %d MiB above idle in %s (want at most %d MiB, not asserted here: TestTheHeaviestStoredDocumentsStayWithinTheMemoryBound asserts it)",
			shape.name, reading.peak>>20, reading.elapsed, requestMemoryBound>>20)
	})
}

// requireStoredCopyWeight checks that making the document editable leaves both its upload length
// and its rendered weight unchanged.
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

// The heaviest documents the element limit admits are stored, and storing one - upload and
// settlement - and then reading it - its text, its blocks, and a websocket load of its room - each
// hold at most the bound. The three reads run together, each on its own clone and a server that
// has not loaded the document. The escaped shapes cover cases like a stored `\)\_`, which held
// 256 MiB to read cold before an escape weighed one element.
//
// go test runs serial top-level tests in file-name and source order before parallel tests resume.
// This file sorts after memory_test.go, so the parallel rows build the copies after BlockPaths
// and TableRows measure this test process's allocations and before any consumer can clone them.
func TestTheHeaviestStoredDocumentsStayWithinTheMemoryBound(t *testing.T) {
	// Not parallel: it builds the stored copies that the parallel tests clone, so it ends before they resume.
	storedMemoryRun.Add(1)
	storedCopyForConsumer(t, admittedShape{name: "headings", markdown: heaviestAdmittedNamed(t, "headings")}).open(t)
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
		})
	}
}

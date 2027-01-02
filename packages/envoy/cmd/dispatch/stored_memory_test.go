//go:build memory && testhooks

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

const sentinelWord = "wurd"

func withSentinelWord(t *testing.T, markdown string) string {
	t.Helper()
	at := strings.LastIndex(markdown, "\n\nword ")
	if at < 0 {
		t.Fatalf("no padding in the document")
	}
	return markdown[:at] + "\n\n" + sentinelWord + " " + markdown[at+len("\n\nword "):]
}

type storedReading struct {
	uploadResult
	peak int64
}

func storedCopy(t *testing.T, key string, shape admittedShape, onBuilt func(storedReading)) memoryTemplate[string] {
	t.Helper()
	requireMemoryLinux(t)
	return memorySnapshotFromSeed(t, "stored "+key, func(t *testing.T, h *memoryHarness) string {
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
		h.drainAfterSnapshotBuild(t, writer.base)
		onBuilt(storedReading{uploadResult: upload, peak: peak})
		return upload.artifactID
	})
}

func storedCopyForConsumer(t *testing.T, shape admittedShape) memoryTemplate[string] {
	t.Helper()
	return storedCopy(t, shape.name, shape, func(reading storedReading) {
		t.Logf("built the stored copy of %s: %d MiB above idle in %s (want at most %d MiB, not asserted here: requireStoredMemoryBound asserts it)",
			shape.name, reading.peak>>20, reading.elapsed, requestMemoryBound>>20)
	})
}

func fullMarginStoredCopy(t *testing.T, shape admittedShape) memoryTemplate[string] {
	t.Helper()
	requireMemoryLinux(t)
	return memorySnapshot(t, "full-margin stored "+shape.name, &seededMemory, func(t *testing.T, h *memoryHarness) string {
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
		h.buildSnapshotFixture(t, func(ctx context.Context, handler http.Handler) error {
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

type storedMemoryPart string

const (
	storedHeadings                 storedMemoryPart = "headings"
	storedListItems                storedMemoryPart = "list items"
	storedEmptyListItems           storedMemoryPart = "empty list items"
	storedEmptyQuotes              storedMemoryPart = "empty quotes"
	storedEmptyFootnotes           storedMemoryPart = "empty footnote definitions"
	storedTables                   storedMemoryPart = "tables"
	storedAutolinks                storedMemoryPart = "autolinks"
	storedHardBreaks               storedMemoryPart = "hard breaks"
	storedImages                   storedMemoryPart = "images"
	storedHTMLSpans                storedMemoryPart = "HTML spans"
	storedDelimiters               storedMemoryPart = "delimiters"
	storedFootnoteReferences       storedMemoryPart = "footnote references"
	storedEscapedUnderscores       storedMemoryPart = "escaped underscores"
	storedEscapedTildesAndBrackets storedMemoryPart = "escaped tildes and brackets"
)

func storedMemoryPartOf(name string) storedMemoryPart {
	switch name {
	case "headings":
		return storedHeadings
	case "list items":
		return storedListItems
	case "empty list items":
		return storedEmptyListItems
	case "empty quotes":
		return storedEmptyQuotes
	case "empty footnote definitions":
		return storedEmptyFootnotes
	case "a two-column table", "a four-column table":
		return storedTables
	case "autolinks":
		return storedAutolinks
	case "hard breaks of two spaces", "hard breaks of a backslash":
		return storedHardBreaks
	case "images", "linked images":
		return storedImages
	case "HTML spans":
		return storedHTMLSpans
	case ")_", "a_b*":
		return storedDelimiters
	case "footnote references":
		return storedFootnoteReferences
	case `)\_`, `\)\_`, "&#95;a":
		return storedEscapedUnderscores
	case `\~a`, `\[a`:
		return storedEscapedTildesAndBrackets
	default:
		return ""
	}
}

func TestStoredHeadingsStayWithinTheMemoryBound(t *testing.T) {
	t.Parallel()
	requireStoredPartMemoryBound(t, storedHeadings, 1)
}

func TestStoredListItemsStayWithinTheMemoryBound(t *testing.T) {
	t.Parallel()
	requireStoredPartMemoryBound(t, storedListItems, 1)
}

func TestStoredEmptyListItemsStayWithinTheMemoryBound(t *testing.T) {
	t.Parallel()
	requireStoredPartMemoryBound(t, storedEmptyListItems, 1)
}

func TestStoredEmptyQuotesStayWithinTheMemoryBound(t *testing.T) {
	t.Parallel()
	requireStoredPartMemoryBound(t, storedEmptyQuotes, 1)
}

func TestStoredEmptyFootnoteDefinitionsStayWithinTheMemoryBound(t *testing.T) {
	t.Parallel()
	requireStoredPartMemoryBound(t, storedEmptyFootnotes, 1)
}

func TestStoredTablesStayWithinTheMemoryBound(t *testing.T) {
	t.Parallel()
	requireStoredPartMemoryBound(t, storedTables, 2)
}

func TestStoredAutolinksStayWithinTheMemoryBound(t *testing.T) {
	t.Parallel()
	requireStoredPartMemoryBound(t, storedAutolinks, 1)
}

func TestStoredHardBreaksStayWithinTheMemoryBound(t *testing.T) {
	t.Parallel()
	requireStoredPartMemoryBound(t, storedHardBreaks, 2)
}

func TestStoredImagesStayWithinTheMemoryBound(t *testing.T) {
	t.Parallel()
	requireStoredPartMemoryBound(t, storedImages, 2)
}

func TestStoredHTMLSpansStayWithinTheMemoryBound(t *testing.T) {
	t.Parallel()
	requireStoredPartMemoryBound(t, storedHTMLSpans, 1)
}

func TestStoredDelimitersStayWithinTheMemoryBound(t *testing.T) {
	t.Parallel()
	requireStoredPartMemoryBound(t, storedDelimiters, 2)
}

func TestStoredFootnoteReferencesStayWithinTheMemoryBound(t *testing.T) {
	t.Parallel()
	requireStoredPartMemoryBound(t, storedFootnoteReferences, 1)
}

func TestStoredEscapedUnderscoresStayWithinTheMemoryBound(t *testing.T) {
	t.Parallel()
	requireStoredEscapesMemoryBound(t, storedEscapedUnderscores, 3)
}

func TestStoredEscapedTildesAndBracketsStayWithinTheMemoryBound(t *testing.T) {
	t.Parallel()
	requireStoredEscapesMemoryBound(t, storedEscapedTildesAndBrackets, 2)
}

func requireStoredEscapesMemoryBound(t *testing.T, part storedMemoryPart, want int) {
	t.Helper()
	requireStoredMemoryBound(t, storedBuildsOf(t, part, want), false)
}

func requireStoredPartMemoryBound(t *testing.T, part storedMemoryPart, want int) {
	t.Helper()
	requireStoredMemoryBound(t, storedBuildsOf(t, part, want), true)
}

func storedBuildsOf(t *testing.T, part storedMemoryPart, want int) []admittedBuild {
	t.Helper()
	return buildsOfPart(t, slices.Concat(heaviestAdmittedBuilds(), escapedAdmittedBuilds()), "stored-document", storedMemoryPartOf, part, want)
}

func requireStoredMemoryBound(t *testing.T, builds []admittedBuild, edited bool) {
	t.Helper()
	for _, build := range builds {
		t.Run(build.name, func(t *testing.T) {
			t.Parallel()
			shape := requireAdmittedShape(t, build)
			var reading storedReading
			stored := storedCopy(t, memorySnapshotRunKey(t), shape, func(measured storedReading) { reading = measured })
			textDB, artifactID := stored.open(t)
			t.Logf("%s: stored, %d MiB above idle in %s", shape.name, reading.peak>>20, reading.elapsed)
			if reading.peak > requestMemoryBound {
				t.Errorf("storing %s held %d MiB above idle, want at most %d MiB", shape.name, reading.peak>>20, requestMemoryBound>>20)
			}

			blocksDB, _ := stored.open(t)
			websocketDB, _ := stored.open(t)
			uses := []*memoryWindow{
				{
					name: "text read", harness: textDB, kill: true,
					during: func(p *memoryServer) error { return p.tryGet("/api/v2/artifacts/" + artifactID + "?include=text") },
				},
				{
					name: "blocks read", harness: blocksDB, kill: true,
					during: func(p *memoryServer) error { return p.tryGet("/api/v2/artifacts/" + artifactID + "?include=blocks") },
				},
				{
					name: "websocket load", harness: websocketDB, kill: true,
					during: func(p *memoryServer) error { return p.tryLoadOverWebsocket(artifactID) },
				},
			}
			if edited {
				editDB, _ := stored.open(t)
				uses = append(uses, &memoryWindow{
					name: "one-word edit and its settlement", harness: editDB, kill: true,
					during: func(p *memoryServer) error {
						answer, err := p.tryEdit(artifactID, map[string]any{"op": "replace", "find": sentinelWord, "with": "wird"})
						if err != nil {
							return err
						}
						if answer.status != http.StatusOK {
							return fmt.Errorf("a one-word edit of %s answered %d %.300s, want 200", shape.name, answer.status, answer.body)
						}
						return editDB.tryWaitForSettled(p.waitCtx, t.Name(), artifactID)
					},
				})
			}
			dispatchSlots.reserve(t, len(uses))
			group := atOnce(t)
			group.start(uses...)
			defer func() {
				for _, use := range uses {
					if !use.joined || use.err != nil {
						continue
					}
					t.Logf("%s: cold %s, %d MiB above idle", shape.name, use.name, use.peak>>20)
					if use.peak > requestMemoryBound {
						t.Errorf("a cold %s of %s held %d MiB above idle, want at most %d MiB", use.name, shape.name, use.peak>>20, requestMemoryBound>>20)
					}
				}
			}()
			group.wait()
			if shape.name == coldReadShapeName {
				seedDB, _ := stored.open(t)
				requireSeededCopyIsTheUpload(t, seedDB, artifactID, withSentinelWord(t, shape.markdown))
			}
		})
	}
}

//go:build memory && testhooks

package main

import (
	"net/http"
	"strings"
	"testing"
)

// If this test fails because it is brittle, delete it.
func TestAColdEditOfTheHeaviestDocumentsStaysWithinTheMemoryBoundForEmptyFootnoteDefinitions(t *testing.T) {
	t.Parallel()
	requireColdEditMemoryBound(t)
}

// If this test fails because it is brittle, delete it.
func TestAColdEditOfTheHeaviestDocumentsStaysWithinTheMemoryBoundForEmptyQuotes(t *testing.T) {
	t.Parallel()
	requireColdEditMemoryBound(t)
}

// If this test fails because it is brittle, delete it.
func TestAColdEditOfTheHeaviestDocumentsStaysWithinTheMemoryBoundForListItems(t *testing.T) {
	t.Parallel()
	requireColdEditMemoryBound(t)
}

// If this test fails because it is brittle, delete it.
func TestAColdEditOfTheHeaviestDocumentsStaysWithinTheMemoryBoundForHeadings(t *testing.T) {
	t.Parallel()
	requireColdEditMemoryBound(t)
}

// If this test fails because it is brittle, delete it.
func TestAColdEditOfTheHeaviestDocumentsStaysWithinTheMemoryBoundForEmptyListItems(t *testing.T) {
	t.Parallel()
	requireColdEditMemoryBound(t)
}

// If this test fails because it is brittle, delete it.
func TestAColdEditOfTheHeaviestDocumentsStaysWithinTheMemoryBoundForTablesAndAutolinks(t *testing.T) {
	t.Parallel()
	requireColdEditMemoryBound(t)
}

// If this test fails because it is brittle, delete it.
func TestAColdEditOfTheHeaviestDocumentsStaysWithinTheMemoryBoundForHardBreaksImagesAndHTMLSpans(t *testing.T) {
	t.Parallel()
	requireColdEditMemoryBound(t)
}

// If this test fails because it is brittle, delete it.
func TestAColdEditOfTheHeaviestDocumentsStaysWithinTheMemoryBoundForDelimiterRunsAndFootnoteReferences(t *testing.T) {
	t.Parallel()
	requireColdEditMemoryBound(t)
}

func coldEditParts() []shapePart {
	return []shapePart{
		{TestAColdEditOfTheHeaviestDocumentsStaysWithinTheMemoryBoundForEmptyFootnoteDefinitions, []string{"empty footnote definitions"}},
		{TestAColdEditOfTheHeaviestDocumentsStaysWithinTheMemoryBoundForEmptyQuotes, []string{"empty quotes"}},
		{TestAColdEditOfTheHeaviestDocumentsStaysWithinTheMemoryBoundForListItems, []string{"list items"}},
		{TestAColdEditOfTheHeaviestDocumentsStaysWithinTheMemoryBoundForHeadings, []string{"headings"}},
		{TestAColdEditOfTheHeaviestDocumentsStaysWithinTheMemoryBoundForEmptyListItems, []string{"empty list items"}},
		{TestAColdEditOfTheHeaviestDocumentsStaysWithinTheMemoryBoundForTablesAndAutolinks, []string{"a two-column table", "a four-column table", "autolinks"}},
		{TestAColdEditOfTheHeaviestDocumentsStaysWithinTheMemoryBoundForHardBreaksImagesAndHTMLSpans, []string{"hard breaks of two spaces", "hard breaks of a backslash", "images", "linked images", "HTML spans"}},
		{TestAColdEditOfTheHeaviestDocumentsStaysWithinTheMemoryBoundForDelimiterRunsAndFootnoteReferences, []string{")_", "a_b*", "footnote references"}},
	}
}

func requireColdEditMemoryBound(t *testing.T) {
	builds := heaviestAdmittedBuilds()
	names := make([]string, 0, len(builds))
	for _, build := range builds {
		names = append(names, build.name)
	}
	mine := shapesOfThisPart(t, "TestAColdEditOfTheHeaviestDocumentsStaysWithinTheMemoryBound", names, coldEditParts())
	for _, build := range builds {
		if !mine[build.name] {
			continue
		}
		t.Run(build.name, func(t *testing.T) {
			t.Parallel()
			markdown, units, err := heaviestAdmitted(build)
			if err != nil {
				t.Fatal(err)
			}
			if units != build.units {
				t.Logf("the heaviest %s the limit admits: its count %d is stale, the search found %d; update the count in memory_shapes_test.go", build.name, build.units, units)
			}
			shape := admittedShape{name: build.name, markdown: markdown}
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

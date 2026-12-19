//go:build basebuild

// The basebuild tag, and how a test of it is run: store_census_test.go. This file's test reads the
// base release the Verification document's preamble builds once per head (baseRelease). It is run
// as
//
//	go test -tags basebuild -timeout 60m ./cmd/dispatch -run '^TestAReuploadCostsAtMostTwiceTheBase$' -count=1 -v

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// costShape is a document and a whole-document upload over it whose pairing costs most where the
// pairing is weakest: many blocks of one content, or of one text and different attributes.
type costShape struct {
	name, live, upload string
}

func costShapes() []costShape {
	var table strings.Builder
	table.WriteString("| Item | Value |\n| --- | --- |\n")
	for row := range 2_000 {
		fmt.Fprintf(&table, "| item %d | same value |\n", row)
	}
	paragraphs := func(first, last string) string {
		return first + "\n\n" + strings.Repeat("Same paragraph.\n\n", 6_000) + last + "\n"
	}
	var callouts, code strings.Builder
	for index := range 4_000 {
		fmt.Fprintf(&callouts, ":::callout{#c%d}\nOne body.\n:::\n\n", index)
	}
	for index := range 6_000 {
		fmt.Fprintf(&code, "```lang%d\nsame code\n```\n\n", index)
	}
	return []costShape{
		{name: "an unchanged table of 2,000 rows", live: table.String(), upload: table.String()},
		{name: "6,000 equal paragraphs, their unique ends swapped", live: paragraphs("Start unique.", "End unique."), upload: paragraphs("End unique.", "Start unique.")},
		{name: "4,000 named callouts of one body, a paragraph inserted", live: callouts.String(), upload: "Inserted.\n\n" + callouts.String()},
		{name: "6,000 code blocks of one text in distinct languages, a paragraph inserted", live: code.String(), upload: "Inserted.\n\n" + code.String()},
		{name: "6,000 code blocks of one text in distinct languages, the first and the last swapped", live: code.String(), upload: swapEnds(code.String())},
	}
}

// swapEnds is markdown with its first and its last block swapped, its blocks parted by blank lines.
func swapEnds(markdown string) string {
	blocks := strings.Split(strings.TrimRight(markdown, "\n"), "\n\n")
	blocks[0], blocks[len(blocks)-1] = blocks[len(blocks)-1], blocks[0]
	return strings.Join(blocks, "\n\n") + "\n"
}

// uploadTimes writes each shape's live text as a document under binary on a database of its own,
// then uploads the shape's upload and its live text over it in turn, three times each, and
// answers the shortest time of an upload of the shape's upload text, settled before each upload so
// that no settlement runs beside it.
func uploadTimes(t *testing.T, binary string, shapes []costShape) []time.Duration {
	t.Helper()
	ctx := context.Background()
	databaseURL := storetest.Empty(t)
	database, err := pgx.Connect(ctx, databaseURL)
	if err != nil {
		t.Fatalf("connect to the run's database: %v", err)
	}
	defer database.Close(ctx)
	p := startDispatchProcessWith(t, databaseURL, dispatchOptions{Binary: binary, SigningKey: previousBuildSigningKey, SettleDelay: oneAnswerSettleDelay})
	defer stopProcess(t, p)
	p.waitHealthy(t)
	p.call(t, http.MethodPost, "/api/v1/projects", `{"key":"COST","name":"Upload cost"}`, http.StatusCreated)
	times := make([]time.Duration, len(shapes))
	for index, shape := range shapes {
		issue, _ := createCensusIssue(t, p, "COST", "An upload timed: "+shape.name, "The issue of a timed document.\n")
		name := fmt.Sprintf("timed-%d.md", index)
		upload := func(text string) (string, time.Duration) {
			started := time.Now()
			answer := p.send(t, http.MethodPost, "/api/v1/issues/"+issue+"/artifacts",
				encodeJSON(t, map[string]any{"name": name, "content": text}), asUser(dispatchTestLogin))
			took := time.Since(started)
			if answer.status != http.StatusCreated && answer.status != http.StatusOK {
				t.Fatalf("upload %s (%s): %s", name, shape.name, answer)
			}
			var stored struct {
				Artifact struct {
					ID string `json:"id"`
				} `json:"artifact"`
			}
			if err := json.Unmarshal(answer.body, &stored); err != nil || stored.Artifact.ID == "" {
				t.Fatalf("decode the upload of %s: %v: %s", name, err, answer.body)
			}
			return stored.Artifact.ID, took
		}
		artifactID, _ := upload(shape.live)
		for round := range 3 {
			settledReplay(t, ctx, p, database, artifactID)
			_, took := upload(shape.upload)
			if round == 0 || took < times[index] {
				times[index] = took
			}
			settledReplay(t, ctx, p, database, artifactID)
			upload(shape.live)
		}
	}
	return times
}

// A whole-document upload over the documents its pairing finds hardest - many blocks of one
// content, and many of one text that differ in an attribute alone - takes at most twice the time
// it takes under the base release, each timed on a server of its own in this one run, the
// shortest of three uploads on each side (c-upload-ids, the cost).
func TestAReuploadCostsAtMostTwiceTheBase(t *testing.T) {
	shapes := costShapes()
	base := baseRelease(t)
	head := cmdtest.BuildStamped(t, "envoy-dispatch", headBuildStamp)
	atBase := uploadTimes(t, base, shapes)
	atHead := uploadTimes(t, head, shapes)
	for index, shape := range shapes {
		t.Logf("%s: the upload took %s at this head and %s under the base release", shape.name, atHead[index], atBase[index])
		if atHead[index] > 2*atBase[index] {
			t.Errorf("%s: the upload took %s at this head, more than twice the base release's %s", shape.name, atHead[index], atBase[index])
		}
	}
}

//go:build basebuild && testhooks

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/reearth/ygo/crdt"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cmdtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc/pmdoctest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc/pmdoctest/crafted"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

const changedEnding = "Changed."

type costShape struct {
	name, live, upload string
	quotes             []string
	objectParagraphs   int
	keepParagraphIDs   bool
}

func costShapes(t *testing.T) []costShape {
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
	unique := numberedParagraphs(6_000, func(index int) string { return fmt.Sprintf("Paragraph %d with words of its own.", index) })
	twice := numberedParagraphs(6_000, func(index int) string { return fmt.Sprintf("Paragraph %d written twice.", index%3_000) })
	most := mostShortParagraphs(t)
	short := numberedParagraphs(most, shortParagraph)
	tbd := numberedParagraphs(most, func(index int) string {
		if index%10 == 9 {
			return "TBD."
		}
		return shortParagraph(index)
	})
	return []costShape{
		{name: "an unchanged table of 2,000 rows", live: table.String(), upload: table.String(), quotes: []string{"item", "same value"}},
		{name: "6,000 equal paragraphs, their unique ends swapped", live: paragraphs("Start unique.", "End unique."), upload: paragraphs("End unique.", "Start unique."), quotes: []string{"Same paragraph"}},
		{name: "4,000 named callouts of one body, a paragraph inserted", live: callouts.String(), upload: "Inserted.\n\n" + callouts.String(), quotes: []string{"One body"}},
		{name: "6,000 code blocks of one text in distinct languages, a paragraph inserted", live: code.String(), upload: "Inserted.\n\n" + code.String(), quotes: []string{"same code"}},
		{name: "6,000 code blocks of one text in distinct languages, the first and the last swapped", live: code.String(), upload: swapEnds(code.String()), quotes: []string{"same code"}},
		{name: "6,000 unique paragraphs, reversed", live: joinParagraphs(unique), upload: joinParagraphs(reversedParagraphs(unique)), quotes: []string{"words of its own"}},
		{name: "6,000 paragraphs of 3,000 texts each written twice, reversed", live: joinParagraphs(twice), upload: joinParagraphs(reversedParagraphs(twice)), quotes: []string{"written twice"}},
		{name: fmt.Sprintf("%d short unique paragraphs, as many as one upload may hold, reversed", most), live: joinParagraphs(short), upload: joinParagraphs(reversedParagraphs(short)), quotes: []string{"Short-"}},
		{
			name:   fmt.Sprintf("%d short paragraphs, every tenth TBD., the first half's unique ones reversed, the first written as TBD. and the last changed", most),
			live:   joinParagraphs(tbd),
			upload: joinParagraphs(firstHalfReversed(tbd, "TBD.")),
			quotes: []string{"Short-", "TBD"},
		},
	}
}

func additionalCostShapes() []costShape {
	objects := strings.Repeat("Same paragraph.\n\n", 4_000)
	texts := crafted.FNVCollidingTexts()
	paragraphs := make([]string, 0, 12*len(texts))
	for range 12 {
		paragraphs = append(paragraphs, texts...)
	}
	collisions := joinParagraphs(paragraphs)
	deleted := numberedParagraphs(12_000, func(index int) string { return fmt.Sprintf("Deleted-%05d.", index) })
	kept := numberedParagraphs(801, func(index int) string { return fmt.Sprintf("Kept-%04d.", index) })
	reversed := numberedParagraphs(800, func(index int) string { return fmt.Sprintf("Reversed-%04d.", index) })
	crossed := numberedParagraphs(10_000, func(index int) string { return fmt.Sprintf("Crossed-%05d.", index) })
	ordered := numberedParagraphs(12_000, func(index int) string { return fmt.Sprintf("Ordered-%05d.", index) })
	table, editedTable := "| A | B |\n| --- | --- |\n| 0 | 0 |", "| A | B |\n| --- | --- |\n| 0 | 1 |"
	return []costShape{
		{
			name: "object_attributes", live: objects, upload: "Inserted.\n\n" + objects,
			quotes: []string{"Same paragraph"}, objectParagraphs: 4_000,
		},
		{
			name: "colliding_texts", live: collisions, upload: "Inserted.\n\n" + collisions,
			quotes: texts, keepParagraphIDs: true,
		},
		{
			name:   "a_run_reversed_past_deleted_paragraphs",
			live:   joinParagraphs(slices.Concat(deleted, kept, reversed)),
			upload: joinParagraphs(slices.Concat(reversedParagraphs(reversed), kept)),
			quotes: []string{"Deleted-", "Kept-", "Reversed-"},
		},
		{
			name:   "a_paragraph_moved_past_a_run_between_equal_paragraphs",
			live:   joinParagraphs(slices.Concat([]string{"Same-words.", "Same-words."}, crossed, []string{"Moved-words.", "Same-words.", "Same-words."})),
			upload: joinParagraphs(slices.Concat([]string{"Same-words.", "Moved-words.", "Same-words."}, crossed, []string{"Same-words.", "Same-words."})),
			quotes: []string{"Crossed-"},
		},
		{
			name:   "nine_table_copies_past_the_coupled_bound_before_a_reversal",
			live:   joinParagraphs(slices.Concat([]string{"Alpha-unique."}, slices.Repeat([]string{table}, 9), ordered, []string{"Omega-unique."})),
			upload: joinParagraphs(slices.Concat([]string{"Omega-unique.", table}, slices.Repeat([]string{editedTable}, 8), reversedParagraphs(ordered), []string{"Alpha-unique."})),
			quotes: []string{"Ordered-"},
		},
	}
}

func swapEnds(markdown string) string {
	blocks := strings.Split(strings.TrimRight(markdown, "\n"), "\n\n")
	blocks[0], blocks[len(blocks)-1] = blocks[len(blocks)-1], blocks[0]
	return strings.Join(blocks, "\n\n") + "\n"
}

func shortParagraph(index int) string {
	return fmt.Sprintf("Short-%05d.", index)
}

func mostShortParagraphs(t *testing.T) int {
	t.Helper()
	measure := func(count int) pmdoc.DocumentSize {
		return pmdoc.MeasureDocument(joinParagraphs(numberedParagraphs(count, shortParagraph)))
	}
	one, two := measure(1), measure(2)
	elements, bytes := two.Elements-one.Elements, two.Bytes-one.Bytes
	most := min((pmdoc.MaxDocumentElements-(one.Elements-elements))/elements, (pmdoc.MaxDocumentBytes-(one.Bytes-bytes))/bytes)
	if size := measure(most); size.TooLong() || size.TooHeavy() {
		t.Fatalf("%d short paragraphs measure %+v, past what one upload may send", most, size)
	}
	if size := measure(most + 1); !size.TooLong() && !size.TooHeavy() {
		t.Fatalf("%d short paragraphs measure %+v, within what one upload may send, so %d is not the most", most+1, size, most)
	}
	return most
}

func numberedParagraphs(count int, text func(index int) string) []string {
	texts := make([]string, count)
	for index := range texts {
		texts[index] = text(index)
	}
	return texts
}

func joinParagraphs(texts []string) string {
	return strings.Join(texts, "\n\n") + "\n"
}

func reversedParagraphs(texts []string) []string {
	reversed := slices.Clone(texts)
	slices.Reverse(reversed)
	return reversed
}

func firstHalfReversed(texts []string, repeated string) []string {
	upload := slices.Clone(texts)
	var places []int
	for index, text := range texts[:len(texts)/2] {
		if text != repeated {
			places = append(places, index)
		}
	}
	for at, place := range places {
		upload[place] = texts[places[len(places)-1-at]]
	}
	upload[0], upload[len(upload)-1] = repeated, texts[len(texts)-1]+changedEnding
	return upload
}

type timedServer struct {
	process  *dispatchProcess
	database *pgx.Conn
}

func startTimedServer(t *testing.T, ctx context.Context, build dispatchOptions) timedServer {
	t.Helper()
	databaseURL := storetest.Empty(t)
	database, err := pgx.Connect(ctx, databaseURL)
	if err != nil {
		t.Fatalf("connect to the run's database: %v", err)
	}
	t.Cleanup(func() { _ = database.Close(ctx) })
	build.SigningKey, build.SettleDelay = previousBuildSigningKey, oneAnswerSettleDelay
	p := startDispatchProcessWith(t, databaseURL, build)
	t.Cleanup(func() { stopProcess(t, p) })
	p.waitHealthy(t)
	p.call(t, http.MethodPost, "/api/v1/projects", `{"key":"COST","name":"Upload cost"}`, http.StatusCreated)
	return timedServer{process: p, database: database}
}

func settledAndIndexed(t *testing.T, ctx context.Context, server timedServer, artifactID string) {
	t.Helper()
	settledReplay(t, ctx, server.process, server.database, artifactID)
	testwait.UntilPolling(t, time.Second, fmt.Sprintf("%s to owe no block index", artifactID), func() (string, bool) {
		var owed bool
		if err := server.database.QueryRow(ctx, `select exists (select 1 from document_block_versions
			where artifact_id = $1::uuid and (version is null or store_owed_at is not null))`, artifactID).Scan(&owed); err != nil {
			t.Fatalf("read whether %s owes a block index: %v", artifactID, err)
		}
		return "owed", !owed
	})
}

func uploadCostText(t *testing.T, p *dispatchProcess, issue, name, shape, text string) (string, time.Duration) {
	t.Helper()
	uploads := "/api/v1/issues/" + issue + "/artifacts"
	body := encodeJSON(t, map[string]any{"name": name, "content": text, "precondition": p.uploadBase(t, uploads, name)})
	started := time.Now()
	answer := p.send(t, http.MethodPost, uploads, body, asUser(dispatchTestLogin))
	took := time.Since(started)
	if answer.status != http.StatusCreated && answer.status != http.StatusOK {
		t.Fatalf("upload %s (%s): %s", name, shape, answer)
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

func costYjsState(t *testing.T, server timedServer, artifactID string) docs.YjsState {
	t.Helper()
	body := server.process.call(t, http.MethodGet, "/api/v1/artifacts/"+artifactID+"/_test/yjs-state", "", http.StatusOK)
	var state docs.YjsState
	if err := json.Unmarshal(body, &state); err != nil {
		t.Fatalf("decode the server's Yjs state of %s: %v", artifactID, err)
	}
	return state
}

func costFragment(t *testing.T, artifactID string, update *[]byte) *crdt.YXmlFragment {
	t.Helper()
	if update == nil {
		t.Fatalf("the server holds no requested Yjs state of %s", artifactID)
	}
	doc := crdt.New()
	if err := crdt.ApplyUpdateV1(doc, *update, nil); err != nil {
		t.Fatalf("decode the server's Yjs update of %s: %v", artifactID, err)
	}
	return doc.GetXmlFragment("prosemirror")
}

func storedCostFragment(t *testing.T, server timedServer, artifactID string) *crdt.YXmlFragment {
	t.Helper()
	state := costYjsState(t, server, artifactID)
	return costFragment(t, artifactID, state.Stored)
}

func costObjectMismatch(fragment *crdt.YXmlFragment, count int) string {
	children := fragment.Children()
	if len(children) != count {
		return fmt.Sprintf("the document holds %d top-level children, want %d paragraphs", len(children), count)
	}
	for index, child := range children {
		paragraph, ok := child.(*crdt.YXmlElement)
		if !ok || paragraph.NodeName != "paragraph" {
			return fmt.Sprintf("child %d is not a paragraph", index)
		}
		object, ok := paragraph.GetAttributeValues()["zz"].(map[string]any)
		if !ok || len(object) != 1 {
			return fmt.Sprintf("paragraph %d holds zz=%#v, want {n:%d}", index, paragraph.GetAttributeValues()["zz"], index)
		}
		var equal bool
		switch n := object["n"].(type) {
		case float32:
			equal = n == float32(index)
		case float64:
			equal = n == float64(index)
		case int64:
			equal = n == int64(index)
		}
		if !equal {
			return fmt.Sprintf("paragraph %d holds zz=%#v, want {n:%d}", index, object, index)
		}
	}
	return ""
}

func seedCostObjects(t *testing.T, server timedServer, artifactID string, count int) {
	t.Helper()
	tab := openTab(t, server.process, artifactID, "Same paragraph")
	defer tab.Close()
	fragment := tab.Doc.GetXmlFragment("prosemirror")
	children := fragment.Children()
	if len(children) != count {
		t.Fatalf("seed %s: got %d children, want %d paragraphs", artifactID, len(children), count)
	}
	for index, child := range children {
		if paragraph, ok := child.(*crdt.YXmlElement); !ok || paragraph.NodeName != "paragraph" {
			t.Fatalf("seed %s: child %d is not a paragraph", artifactID, index)
		}
	}
	if _, err := tab.Send(func(txn *crdt.Transaction) {
		for index, child := range children {
			child.(*crdt.YXmlElement).SetAttributeValue(txn, "zz", map[string]any{"n": float64(index)})
		}
	}); err != nil {
		t.Fatalf("seed %s's object-valued attributes: %v", artifactID, err)
	}
	testwait.UntilPolling(t, 100*time.Millisecond, artifactID+" to store every object-valued attribute", func() (string, bool) {
		state := costYjsState(t, server, artifactID)
		if state.Stored == nil {
			return "no stored history", false
		}
		mismatch := costObjectMismatch(costFragment(t, artifactID, state.Stored), count)
		return mismatch, mismatch == ""
	})
}

func requireCostObjects(t *testing.T, server timedServer, side int, artifactID string, count int) {
	t.Helper()
	if mismatch := costObjectMismatch(storedCostFragment(t, server, artifactID), count); mismatch != "" {
		t.Fatalf("binary %d's persisted object fixture on %s: %s", side, artifactID, mismatch)
	}
}

func costParagraphIDs(t *testing.T, fragment *crdt.YXmlFragment, markdown string) []string {
	t.Helper()
	tree, err := pmdoc.Read(fragment)
	if err != nil {
		t.Fatalf("read the server's persisted cost tree: %v", err)
	}
	texts := strings.Split(strings.TrimRight(markdown, "\n"), "\n\n")
	if len(tree.Children) != len(texts) {
		t.Fatalf("persisted cost tree holds %d blocks, want %d paragraphs", len(tree.Children), len(texts))
	}
	ids := make([]string, len(texts))
	seen := make(map[string]bool, len(texts))
	for index, paragraph := range tree.Children {
		if paragraph.Type != "paragraph" || pmdoc.TextContent(paragraph) != texts[index] {
			t.Fatalf("persisted block %d is %s holding %q, want a paragraph holding %q", index, paragraph.Type, pmdoc.TextContent(paragraph), texts[index])
		}
		ids[index] = paragraph.ID()
		if ids[index] == "" || seen[ids[index]] {
			t.Fatalf("persisted paragraph %d holds empty or repeated id %q", index, ids[index])
		}
		seen[ids[index]] = true
	}
	return ids
}

func requireCostUpload(t *testing.T, server timedServer, artifactID string, shape costShape, before []string) {
	t.Helper()
	if shape.objectParagraphs == 0 && !shape.keepParagraphIDs {
		return
	}
	fragment := storedCostFragment(t, server, artifactID)
	after := costParagraphIDs(t, fragment, shape.upload)
	if shape.objectParagraphs > 0 {
		for index, child := range fragment.Children() {
			if value, held := child.(*crdt.YXmlElement).GetAttributeValues()["zz"]; held {
				t.Fatalf("the Markdown upload left zz=%#v on persisted paragraph %d of %s", value, index, artifactID)
			}
		}
	}
	for index, id := range before {
		if after[index+1] != id {
			t.Fatalf("unchanged paragraph %d of %s has id %q after the insertion, want %q", index, artifactID, after[index+1], id)
		}
	}
}

func uploadTimes(t *testing.T, builds []dispatchOptions, shapes []costShape) [][]time.Duration {
	t.Helper()
	ctx := context.Background()
	servers := make([]timedServer, len(builds))
	times := make([][]time.Duration, len(builds))
	for side, build := range builds {
		servers[side] = startTimedServer(t, ctx, build)
		times[side] = make([]time.Duration, len(shapes))
	}
	for index, shape := range shapes {
		name := fmt.Sprintf("timed-%d.md", index)
		issues, artifacts := make([]string, len(servers)), make([]string, len(servers))
		upload := func(side int, text string) (string, time.Duration) {
			return uploadCostText(t, servers[side].process, issues[side], name, shape.name, text)
		}
		for side, server := range servers {
			issues[side], _ = createCensusIssue(t, server.process, "COST", "An upload timed: "+shape.name, "The issue of a timed document.\n")
			artifacts[side], _ = upload(side, shape.live)
		}
		quiet := func() {
			for side, server := range servers {
				settledAndIndexed(t, ctx, server, artifacts[side])
			}
		}
		for round := range 3 {
			for side := range servers {
				quiet()
				if shape.objectParagraphs > 0 {
					seedCostObjects(t, servers[side], artifacts[side], shape.objectParagraphs)
					quiet()
					requireCostObjects(t, servers[side], side, artifacts[side], shape.objectParagraphs)
				}
				var before []string
				if shape.keepParagraphIDs && side == len(servers)-1 {
					before = costParagraphIDs(t, storedCostFragment(t, servers[side], artifacts[side]), shape.live)
				}
				_, took := upload(side, shape.upload)
				t.Logf("%s: round %d binary %d upload took %s", shape.name, round, side, took)
				if round == 0 || took < times[side][index] {
					times[side][index] = took
				}
				quiet()
				requireCostUpload(t, servers[side], artifacts[side], shape, before)
				upload(side, shape.live)
			}
		}
		t.Logf("%s: the shortest upload took %v, one time per binary in the order given", shape.name, timesOf(times, index))
	}
	return times
}

func timesOf(times [][]time.Duration, index int) []time.Duration {
	of := make([]time.Duration, len(times))
	for side := range times {
		of[side] = times[side][index]
	}
	return of
}

//nolint:paralleltest // uploadTimes measures elapsed upload time against the twice-base bound without parallel tests' load.
func TestAReuploadCostsAtMostTwiceTheBase(t *testing.T) {
	shapes := costShapes(t)
	base := baseRelease(t)
	head := cmdtest.BuildStamped(t, "envoy-dispatch", headBuildStamp, serverTag)
	times := uploadTimes(t, []dispatchOptions{{Binary: base, EarlierBuild: true}, {Binary: head}}, shapes)
	atBase, atHead := times[0], times[1]
	for index, shape := range shapes {
		t.Logf("%s: the upload took %s at this head and %s under the base release", shape.name, atHead[index], atBase[index])
		if atHead[index] > 2*atBase[index] {
			t.Errorf("%s: the upload took %s at this head, more than twice the base release's %s", shape.name, atHead[index], atBase[index])
		}
	}
}

//nolint:paralleltest // testUploadCosts compares uploadTimes against the twice-base elapsed-time bound without parallel tests' load.
func TestTheAdditionalReuploadShapesCostAtMostTwiceTheBase(t *testing.T) {
	testUploadCosts(t, additionalCostShapes(), uploadTimes)
}

//nolint:paralleltest // testUploadCosts compares anchoredUploadTimes against the twice-base elapsed-time bound without parallel tests' load.
func TestTheAdditionalAnchoredReuploadShapesCostAtMostTwiceTheBase(t *testing.T) {
	testUploadCosts(t, additionalCostShapes(), anchoredUploadTimes)
}

//nolint:paralleltest // testUploadCosts compares uploadTimes against the twice-base elapsed-time bound without parallel tests' load.
func TestTheReadingsSearchShapesCostAtMostTwiceTheBase(t *testing.T) {
	testUploadCosts(t, readingsCostShapes(), uploadTimes)
}

func readingsCostShapes() []costShape {
	lines := func(text string) string { return "Kept.\n\n" + strings.Repeat(text+"\n\n", 4_096) }
	rows := func(count int, status string) string {
		var markdown strings.Builder
		for row := range count {
			fmt.Fprintf(&markdown, "Row %d\n\n%s\n\n", row, status)
		}
		return markdown.String()
	}
	return []costShape{
		{name: "equal_lines_all_replaced", live: lines("a"), upload: lines("b")},
		{name: "32_rows_each_status_changed", live: rows(32, "Status: open"), upload: rows(32, "Status: done")},
	}
}

func testUploadCosts(t *testing.T, shapes []costShape, measure func(*testing.T, []dispatchOptions, []costShape) [][]time.Duration) {
	t.Helper()
	for _, shape := range shapes {
		t.Run(shape.name, func(t *testing.T) {
			base := baseRelease(t)
			head := cmdtest.BuildStamped(t, "envoy-dispatch", headBuildStamp, serverTag)
			times := measure(t, []dispatchOptions{{Binary: base, EarlierBuild: true}, {Binary: head}}, []costShape{shape})
			atBase, atHead := times[0][0], times[1][0]
			t.Logf("%s: the upload took %s at this head and %s under the base release", shape.name, atHead, atBase)
			if atHead > 2*atBase {
				t.Errorf("%s: the upload took %s at this head, more than twice the base release's %s", shape.name, atHead, atBase)
			}
		})
	}
}

const anchoredComments = 3_000

func anchorsOf(t *testing.T, shape costShape) []map[string]any {
	t.Helper()
	type place struct {
		quote      string
		occurrence int
	}
	var places []place
	for _, quote := range shape.quotes {
		for occurrence := range strings.Count(shape.live, quote) {
			places = append(places, place{quote: quote, occurrence: occurrence})
		}
	}
	if len(places) < anchoredComments {
		t.Fatalf("%s: its quotes stand %d times, want at least %d", shape.name, len(places), anchoredComments)
	}
	anchors := make([]map[string]any, anchoredComments)
	for index := range anchors {
		at := places[index*len(places)/anchoredComments]
		anchors[index] = map[string]any{"quote": at.quote, "occurrence": at.occurrence}
	}
	return anchors
}

func seedAnchors(t *testing.T, ctx context.Context, server timedServer, issue, artifactID string, anchors []map[string]any, ids []string) {
	t.Helper()
	tab := openTab(t, server.process, artifactID, anchors[0]["quote"].(string))
	defer tab.Close()
	fragment := tab.Doc.GetXmlFragment("prosemirror")
	tree, err := pmdoc.Read(fragment)
	if err != nil {
		t.Fatalf("read %s from the tab: %v", artifactID, err)
	}
	ranges := make([]pmdoc.Range, len(anchors))
	for index, anchor := range anchors {
		occurrence := anchor["occurrence"].(int)
		if ranges[index], err = pmdoc.FindQuote(tree, anchor["quote"].(string), &occurrence, nil); err != nil {
			t.Fatalf("find occurrence %d of %q in %s: %v", occurrence, anchor["quote"], artifactID, err)
		}
	}
	blocks, _, err := pmdoc.BlockIDsForRanges(tree, ranges)
	if err != nil {
		t.Fatalf("read the blocks of %s's anchors: %v", artifactID, err)
	}
	var version int
	if err := server.database.QueryRow(ctx, `select max(number) from artifact_versions where artifact_id = $1::uuid`, artifactID).Scan(&version); err != nil {
		t.Fatalf("read the version of %s: %v", artifactID, err)
	}
	rows := make([]string, len(anchors))
	for index, anchor := range anchors {
		block := blocks[index].ID
		if block == "" {
			t.Fatalf("occurrence %d of %q in %s lies in no block with an id", anchor["occurrence"], anchor["quote"], artifactID)
		}
		encoded, err := json.Marshal(model.Anchor{ArtifactID: artifactID, MarkID: ids[index], Version: version, Quote: anchor["quote"].(string), BlockID: &block})
		if err != nil {
			t.Fatalf("encode an anchor of %s: %v", artifactID, err)
		}
		rows[index] = string(encoded)
	}
	if _, err := server.database.Exec(ctx, `
		insert into comments (id, issue_key, author, body, anchor)
		select seeded.id, $1, jsonb_build_object('kind', 'user', 'id', $2::text), 'Anchored comment', seeded.anchor::jsonb
		from unnest($3::uuid[], $4::text[]) as seeded(id, anchor)
	`, issue, dispatchTestLogin, ids, rows); err != nil {
		t.Fatalf("insert the anchored comments of %s: %v", artifactID, err)
	}
	by := docs.ActorRef(model.Actor{Kind: "user", ID: dispatchTestLogin})
	var markErr error
	if _, err := tab.Send(func(txn *crdt.Transaction) {
		for index, r := range ranges {
			mark := pmdoc.Mark{Type: string(docs.MarkComment), Attrs: pmdoc.MarkAttrs{Core: pmdoc.RecordMarkAttrs{ID: pmdoc.Some(ids[index]), By: pmdoc.Some(by)}}}
			if markErr = pmdoc.MarkRange(txn, fragment, r, mark); markErr != nil {
				return
			}
		}
	}); err != nil || markErr != nil {
		t.Fatalf("send the marks of %s's anchored comments: %v %v", artifactID, err, markErr)
	}
}

func requireSeeded(t *testing.T, ctx context.Context, server timedServer, side int, artifactID string, anchors []map[string]any) {
	t.Helper()
	var standing int
	if err := server.database.QueryRow(ctx, `
		select count(*) from comments
		where anchor->>'artifact_id' = $1 and coalesce(anchor->>'block_id', '') <> ''
			and not coalesce((anchor->>'orphaned')::boolean, false)
	`, artifactID).Scan(&standing); err != nil {
		t.Fatalf("count the anchored comments of %s under binary %d: %v", artifactID, side, err)
	}
	tab := openTab(t, server.process, artifactID, anchors[0]["quote"].(string))
	defer tab.Close()
	tree, err := pmdoc.Read(tab.Doc.GetXmlFragment("prosemirror"))
	if err != nil {
		t.Fatalf("read %s under binary %d: %v", artifactID, side, err)
	}
	marks := 0
	for _, mark := range pmdoc.ListMarks(tree) {
		if mark.Type == string(docs.MarkComment) {
			marks++
		}
	}
	if standing != len(anchors) || marks != len(anchors) {
		t.Fatalf("binary %d holds %d anchored comments naming a block and %d comment marks on %s, want %d of each", side, standing, marks, artifactID, len(anchors))
	}
}

func anchorRows(t *testing.T, ctx context.Context, server timedServer, artifactID string) map[string]string {
	t.Helper()
	rows, err := server.database.Query(ctx, `select id::text, anchor::text from comments where anchor->>'artifact_id' = $1`, artifactID)
	if err != nil {
		t.Fatalf("read the anchored comments of %s: %v", artifactID, err)
	}
	anchors, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) ([2]string, error) {
		var anchor [2]string
		err := row.Scan(&anchor[0], &anchor[1])
		return anchor, err
	})
	if err != nil {
		t.Fatalf("read the anchored comments of %s: %v", artifactID, err)
	}
	byID := make(map[string]string, len(anchors))
	for _, anchor := range anchors {
		byID[anchor[0]] = anchor[1]
	}
	return byID
}

func keptAnchorRows(before, after map[string]string) map[string]bool {
	kept := make(map[string]bool, len(before))
	for id, anchor := range before {
		kept[id] = after[id] == anchor
	}
	return kept
}

func anchorFields(t *testing.T, anchor string) map[string]any {
	t.Helper()
	if anchor == "" {
		return nil
	}
	var fields map[string]any
	if err := json.Unmarshal([]byte(anchor), &fields); err != nil {
		t.Fatalf("decode the anchor %s: %v", anchor, err)
	}
	return fields
}

func uncertainAnchors(t *testing.T, shape costShape, anchors []map[string]any, ids []string) map[string]string {
	t.Helper()
	live, err := pmdoc.Parse(shape.live)
	if err != nil {
		t.Fatalf("%s: parse the live text: %v", shape.name, err)
	}
	minted := map[string]bool{}
	next, err := pmdoc.ParseWithBlockIDs(shape.upload, func() string {
		id := fmt.Sprintf("cost-new-%d", len(minted))
		minted[id] = true
		return id
	})
	if err != nil {
		t.Fatalf("%s: parse the upload: %v", shape.name, err)
	}
	named := map[string]bool{}
	pmdoc.Walk(next, func(node *pmdoc.Node) bool {
		if pmdoctest.Block(node) && node.ID() != "" && !minted[node.ID()] {
			named[node.ID()] = true
		}
		return true
	})
	classes := pmdoctest.NewWrittenClasses(named, true)
	classes.Read(live)
	classes.Read(next)
	certain, err := pmdoctest.CertainPlaces(live, next, classes)
	if err != nil {
		t.Fatalf("%s: the certain places: %v", shape.name, err)
	}
	ranges := make([]pmdoc.Range, len(anchors))
	for index, anchor := range anchors {
		occurrence := anchor["occurrence"].(int)
		if ranges[index], err = pmdoc.FindQuote(live, anchor["quote"].(string), &occurrence, nil); err != nil {
			t.Fatalf("%s: find occurrence %d of %q: %v", shape.name, anchor["occurrence"], anchor["quote"], err)
		}
	}
	uncertain := make(map[string]string, len(ids))
	for index, spans := range pmdoc.TextblocksForRanges(live, ranges) {
		switch {
		case len(spans) != 1:
			uncertain[ids[index]] = ""
		case certain[spans[0].Node] == nil:
			uncertain[ids[index]] = pmdoc.TextContent(spans[0].Node)
		}
	}
	return uncertain
}

func costBlockTexts(t *testing.T, server timedServer, artifactID string) map[string]string {
	t.Helper()
	tree, err := pmdoc.Read(storedCostFragment(t, server, artifactID))
	if err != nil {
		t.Fatalf("read the server's persisted cost tree: %v", err)
	}
	texts := make(map[string]string, len(tree.Children))
	for _, block := range tree.Children {
		texts[block.ID()] = pmdoc.TextContent(block)
	}
	return texts
}

func requireAnchorRowsKept(t *testing.T, side int, shape costShape, before, after map[string]string, keptByBase map[string]bool, uncertain map[string]string, blockTexts func() map[string]string) {
	t.Helper()
	followsItsParagraph := func(id string, now map[string]any) bool {
		own := uncertain[id]
		block, named := now["block_id"].(string)
		return own != "" && named && blockTexts()[block] == own+changedEnding
	}
	changed, example := 0, ""
	for id, anchor := range before {
		was, now := anchorFields(t, anchor), anchorFields(t, after[id])
		if shape.objectParagraphs > 0 && now != nil {
			delete(was, "block_id")
			delete(now, "block_id")
		}
		_, unsure := uncertain[id]
		kept := !keptByBase[id] || reflect.DeepEqual(was, now) || unsure && (now["orphaned"] == true || followsItsParagraph(id, now))
		if now["quote"] != was["quote"] || !kept {
			changed++
			example = fmt.Sprintf("%s from %s to %s", id, anchor, after[id])
		}
	}
	if changed > 0 || len(after) != len(before) {
		t.Errorf("%s: the upload under binary %d changed the quote of, or a row the base keeps of, %d of the %d anchored comments (%d after it), other than orphaning one whose place is not certain or moving it to its own changed paragraph, such as %s", shape.name, side, changed, len(before), len(after), example)
	}
}

func anchoredUploadTimes(t *testing.T, builds []dispatchOptions, shapes []costShape) [][]time.Duration {
	t.Helper()
	ctx := context.Background()
	servers := make([]timedServer, len(builds))
	times := make([][]time.Duration, len(builds))
	for side, build := range builds {
		servers[side] = startTimedServer(t, ctx, build)
		times[side] = make([]time.Duration, len(shapes))
	}
	for index, shape := range shapes {
		name := fmt.Sprintf("anchored-%d.md", index)
		anchors := anchorsOf(t, shape)
		ids := make([]string, len(anchors))
		for at := range ids {
			ids[at] = uuid.NewString()
		}
		issues, artifacts := make([]string, len(servers)), make([]string, len(servers))
		for side, server := range servers {
			issues[side], _ = createCensusIssue(t, server.process, "COST", "An anchored upload timed: "+shape.name, "The issue of a timed document.\n")
			artifacts[side], _ = uploadCostText(t, server.process, issues[side], name, shape.name, shape.live)
			settledAndIndexed(t, ctx, server, artifacts[side])
			seeding := time.Now()
			seedAnchors(t, ctx, server, issues[side], artifacts[side], anchors, ids)
			t.Logf("%s: seeding its %d anchored comments under binary %d took %s", shape.name, len(anchors), side, time.Since(seeding))
		}
		uncertain := uncertainAnchors(t, shape, anchors, ids)
		var keptByBase map[string]bool
		for side, server := range servers {
			if shape.objectParagraphs > 0 {
				seedCostObjects(t, server, artifacts[side], shape.objectParagraphs)
			}
			for other, quiet := range servers {
				settledAndIndexed(t, ctx, quiet, artifacts[other])
			}
			var before []string
			if shape.keepParagraphIDs && side == len(servers)-1 {
				before = costParagraphIDs(t, storedCostFragment(t, server, artifacts[side]), shape.live)
			}
			requireSeeded(t, ctx, server, side, artifacts[side], anchors)
			if shape.objectParagraphs > 0 {
				requireCostObjects(t, server, side, artifacts[side], shape.objectParagraphs)
			}
			anchored := anchorRows(t, ctx, server, artifacts[side])
			_, times[side][index] = uploadCostText(t, server.process, issues[side], name, shape.name, shape.upload)
			for other, quiet := range servers {
				settledAndIndexed(t, ctx, quiet, artifacts[other])
			}
			if shape.objectParagraphs > 0 || shape.keepParagraphIDs {
				requireCostUpload(t, server, artifacts[side], shape, before)
			}
			if after := anchorRows(t, ctx, server, artifacts[side]); side == 0 {
				keptByBase = keptAnchorRows(anchored, after)
			} else {
				requireAnchorRowsKept(t, side, shape, anchored, after, keptByBase, uncertain, sync.OnceValue(func() map[string]string {
					return costBlockTexts(t, server, artifacts[side])
				}))
			}
		}
		t.Logf("%s, %d anchored comments: the upload took %v, one time per binary in the order given", shape.name, anchoredComments, timesOf(times, index))
	}
	return times
}

//nolint:paralleltest // anchoredUploadTimes measures elapsed upload time against the twice-base bound without parallel tests' load.
func TestAnAnchoredReuploadCostsAtMostTwiceTheBase(t *testing.T) {
	shapes := costShapes(t)
	base := baseRelease(t)
	head := cmdtest.BuildStamped(t, "envoy-dispatch", headBuildStamp, serverTag)
	times := anchoredUploadTimes(t, []dispatchOptions{{Binary: base, EarlierBuild: true}, {Binary: head}}, shapes)
	atBase, atHead := times[0], times[1]
	for index, shape := range shapes {
		t.Logf("%s, %d anchored comments: the upload took %s at this head and %s under the base release", shape.name, anchoredComments, atHead[index], atBase[index])
		if atHead[index] > 2*atBase[index] {
			t.Errorf("%s, %d anchored comments: the upload took %s at this head, more than twice the base release's %s", shape.name, anchoredComments, atHead[index], atBase[index])
		}
	}
}

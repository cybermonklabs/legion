//go:build basebuild

// The basebuild tag, and how a test of it is run: store_census_test.go. This file's test reads the
// base release the Verification document's preamble builds once per head (baseRelease), and is
// run as
//
//	go test -tags basebuild -timeout 30m ./cmd/dispatch -run '^TestAPastVersionKeepsItsBytesAndHashAndReadsTheSameIDsAcrossProcesses$' -count=1 -v

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// pastVersionDocument is the document the base release writes at round: a heading, two paragraphs
// of its own and a callout the markdown names, so each version holds blocks whose ids this head
// derives and one block whose id the markdown writes.
func pastVersionDocument(round int) string {
	return fmt.Sprintf("# Past versions\n\nThe opening paragraph of round %d.\n\nA second paragraph.\n\n"+
		":::callout{#kept kind=\"note\" title=\"\"}\nKept through every version.\n:::\n", round)
}

// pastVersionMarker is the text written into the stored tree of version 3, which no version's own
// markdown holds: a read that answers it served that row and did not read the markdown again.
const pastVersionMarker = "A row of the table, not a reading."

// pastVersionNode is a node of a version's markdown_tree as the answer carries it.
type pastVersionNode struct {
	Type    string            `json:"type"`
	Attrs   map[string]any    `json:"attrs"`
	Text    string            `json:"text"`
	Content []pastVersionNode `json:"content"`
}

// pastVersionAnswer is a document version as a caller that sent Dispatch-Trees: 1 is handed it.
type pastVersionAnswer struct {
	Markdown string           `json:"markdown"`
	Number   int              `json:"number"`
	Tree     *pastVersionNode `json:"markdown_tree"`
}

// pastVersionInline are the node types of a display tree that carry no block id (pmdoc's
// isInlineNodeType).
func pastVersionInline(nodeType string) bool {
	switch nodeType {
	case "text", "hardbreak", "image", "html", "footnote_reference":
		return true
	default:
		return false
	}
}

// blockIDsOf is the id of every block of tree in document order - every node but the document
// itself and the inline types - with "" for a block the answer names none, and the paths of the
// blocks, so a failure says where a missing id stands.
func blockIDsOf(tree *pastVersionNode) (ids, paths []string) {
	var walk func(node *pastVersionNode, path string, root bool)
	walk = func(node *pastVersionNode, path string, root bool) {
		if !root && !pastVersionInline(node.Type) {
			id, _ := node.Attrs["blockId"].(string)
			ids = append(ids, id)
			paths = append(paths, node.Type+" at "+path)
		}
		for index := range node.Content {
			step := strconv.Itoa(index)
			if path != "" {
				step = path + "." + step
			}
			walk(&node.Content[index], step, false)
		}
	}
	walk(tree, "", true)
	return ids, paths
}

// treeHolds reports whether any text node of tree reads text.
func treeHolds(node *pastVersionNode, text string) bool {
	if node.Type == "text" && strings.Contains(node.Text, text) {
		return true
	}
	for index := range node.Content {
		if treeHolds(&node.Content[index], text) {
			return true
		}
	}
	return false
}

// readPastVersion reads one version of the document through p as the dashboard reads it
// (Dispatch-Trees: 1), with query after the version's path ("" or "?blocks=true"), failing t
// unless the route answers 200 with a tree.
func readPastVersion(t *testing.T, p *dispatchProcess, artifactID string, number int, query string) pastVersionAnswer {
	t.Helper()
	header := asUser(dispatchTestLogin)
	header.Set("Dispatch-Trees", "1")
	answer := p.send(t, http.MethodGet, "/api/v1/artifacts/"+artifactID+"/versions/"+strconv.Itoa(number)+query, "", header)
	if answer.status != http.StatusOK {
		t.Fatalf("read version %d: %s", number, answer)
	}
	var read pastVersionAnswer
	if err := json.Unmarshal(answer.body, &read); err != nil {
		t.Fatalf("decode version %d: %v: %s", number, err, answer.body)
	}
	if read.Tree == nil {
		t.Fatalf("version %d answers no markdown_tree: %s", number, answer.body)
	}
	return read
}

// requireSameIDsWithBlocks reads version number through p again with ?blocks=true, which adds the
// version's blocks on a path of their own, and fails t unless that tree gives every block, in
// order, the id ids holds for it.
func requireSameIDsWithBlocks(t *testing.T, p *dispatchProcess, artifactID string, number int, ids []string) {
	t.Helper()
	withBlocks, paths := blockIDsOf(readPastVersion(t, p, artifactID, number, "?blocks=true").Tree)
	if len(withBlocks) != len(ids) {
		t.Fatalf("version %d read with blocks=true holds %d blocks, want the %d of the read without it", number, len(withBlocks), len(ids))
	}
	for index, id := range withBlocks {
		if id != ids[index] {
			t.Errorf("version %d read with blocks=true gives the %s the id %q, want %q", number, paths[index], id, ids[index])
		}
	}
}

// downloadPastVersion is the bytes ?download=true answers for one version: the text the store
// holds, with no JSON around it.
func downloadPastVersion(t *testing.T, p *dispatchProcess, artifactID string, number int) string {
	t.Helper()
	answer := p.send(t, http.MethodGet,
		"/api/v1/artifacts/"+artifactID+"/versions/"+strconv.Itoa(number)+"?download=true", "", asUser(dispatchTestLogin))
	if answer.status != http.StatusOK {
		t.Fatalf("download version %d: %s", number, answer)
	}
	return string(answer.body)
}

// storedVersionTree is the row text_trees holds for text read in the version mode under this
// build's display version, and whether it holds one at all.
func storedVersionTree(t *testing.T, ctx context.Context, database *pgx.Conn, text string) ([]byte, bool) {
	t.Helper()
	sum := pmdoc.TextSum(text)
	var tree []byte
	err := database.QueryRow(ctx, `select tree from text_trees where sum = $1 and mode = $2 and version = $3`,
		sum[:], int16(pmdoc.DisplayVersion), pmdoc.DisplayTreeVersionNow()).Scan(&tree)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, false
	}
	if err != nil {
		t.Fatalf("read the stored tree of %q: %v", text, err)
	}
	return tree, true
}

// awaitStoredVersionTree waits for the row a read's own store writes beside its answer
// (api's storeOf, a detached goroutine) and answers it.
func awaitStoredVersionTree(t *testing.T, ctx context.Context, database *pgx.Conn, text string) []byte {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	return testwait.Until(t, fmt.Sprintf("the text_trees row of %q", text), func() ([]byte, bool) {
		tree, held := storedVersionTree(t, ctx, database, text)
		if !held && time.Now().After(deadline) {
			t.Fatalf("no text_trees row of %q after 30s", text)
		}
		return tree, held
	})
}

// withMarkerText is the stored tree with the first text node reading from, rewritten to read
// marker: the row another reader of the same text would be served.
func withMarkerText(t *testing.T, stored []byte, from, marker string) []byte {
	t.Helper()
	var tree map[string]any
	if err := json.Unmarshal(stored, &tree); err != nil {
		t.Fatalf("decode the stored tree: %v", err)
	}
	var rewrite func(node map[string]any) bool
	rewrite = func(node map[string]any) bool {
		if text, _ := node["text"].(string); text == from {
			node["text"] = marker
			return true
		}
		content, _ := node["content"].([]any)
		for _, child := range content {
			if held, ok := child.(map[string]any); ok && rewrite(held) {
				return true
			}
		}
		return false
	}
	if !rewrite(tree) {
		t.Fatalf("the stored tree holds no text node reading %q: %s", from, stored)
	}
	rewritten, err := json.Marshal(tree)
	if err != nil {
		t.Fatalf("encode the rewritten tree: %v", err)
	}
	return rewritten
}

// A past version's bytes and its approval hash are what the release before wrote, and every
// process of this head reads the same block id on every block of it (c-past-version-ids, part 2).
// The base release writes three versions of one document and a person approves the third; this
// head then serves the same database, edits once more and reads each version, with and without
// blocks=true: the bytes and the hashes are the ones the base release left, and every block of
// every version's tree holds an id, the same in both reads.
// Those first reads are rebuilds - the test holds that text_trees has no row for any of them
// before the first one - and each stores its row. The stored row of version 3 is then rewritten to
// read a marker no version's markdown holds, and a second process of this head, whose display
// cache is empty, reads every version again: version 3's answer carries the marker, which is the
// control that this process serves the table's tree rather than reading the markdown again, and
// versions 1 and 2, whose rows are untouched, answer the complete id lists the first process gave,
// with and without blocks=true.
func TestAPastVersionKeepsItsBytesAndHashAndReadsTheSameIDsAcrossProcesses(t *testing.T) {
	ctx := context.Background()
	databaseURL := storetest.Empty(t)
	base := baseRelease(t)
	head := cmdtest.BuildStamped(t, "envoy-dispatch", headBuildStamp)
	database, err := pgx.Connect(ctx, databaseURL)
	if err != nil {
		t.Fatalf("connect to the run's database: %v", err)
	}
	defer func() { _ = database.Close(ctx) }()

	previous := startDispatchProcessWith(t, databaseURL, dispatchOptions{Binary: base, SigningKey: previousBuildSigningKey, SettleDelay: oneAnswerSettleDelay})
	previous.waitHealthy(t)
	baseCommit := announcedBaseCommit(t, ctx, database)
	previous.call(t, http.MethodPost, "/api/v1/projects", `{"key":"PVID","name":"Past version ids"}`, http.StatusCreated)
	issue, artifactID := createCensusIssue(t, previous, "PVID", "A past version's ids", pastVersionDocument(1))
	for round := 2; round <= 3; round++ {
		previous.call(t, http.MethodPost, "/api/v1/artifacts/"+artifactID+"/edits", encodeJSON(t, map[string]any{"ops": []map[string]string{{
			"op": "replace", "find": fmt.Sprintf("round %d", round-1), "with": fmt.Sprintf("round %d", round),
		}}}), http.StatusOK)
		settledDocument(t, ctx, previous, database, artifactID)
	}
	approved := approveAndCapture(t, ctx, previous, database, issue, artifactID, "the past-version document")
	if approved.version != 3 {
		t.Fatalf("the base release approved version %d, want its third", approved.version)
	}
	review := reviewHashOf(t, ctx, database, approved)
	if review.hash == "" || review.hash != textHash(approved.markdown) {
		t.Fatalf("the base release's review %s holds the hash %q, want the sha256 of the text the person approved, %s",
			review.review, review.hash, textHash(approved.markdown))
	}
	// Each version as the base release left it: its bytes and the digest the store takes of them,
	// beside the hash the newest review of that version holds.
	type captured struct {
		bytes          string
		stored, review string
	}
	before := map[int]captured{}
	for number := 1; number <= 3; number++ {
		stored, reviewed := versionHashOf(t, ctx, database, artifactID, number)
		before[number] = captured{bytes: downloadPastVersion(t, previous, artifactID, number), stored: stored, review: reviewed}
		if before[number].stored == "" {
			t.Fatalf("the base release's version %d holds no stored digest", number)
		}
	}
	t.Logf("the base release %s wrote three versions of %s and the person approved version %d under the review %s",
		baseCommit, artifactID, approved.version, review.review)
	stopProcess(t, previous)

	// This head serves the same database and edits once more, which neither moves a past version's
	// bytes nor its hash.
	current := startDispatchProcessWith(t, databaseURL, dispatchOptions{Binary: head, SigningKey: previousBuildSigningKey, SettleDelay: oneAnswerSettleDelay})
	current.waitHealthy(t)
	current.call(t, http.MethodPost, "/api/v1/artifacts/"+artifactID+"/edits", encodeJSON(t, map[string]any{"ops": []map[string]string{{
		"op": "replace", "find": "A second paragraph.", "with": "A second paragraph, this head's.",
	}}}), http.StatusOK)
	settledDocument(t, ctx, current, database, artifactID)
	for number := 1; number <= 3; number++ {
		if _, held := storedVersionTree(t, ctx, database, before[number].bytes); held {
			t.Fatalf("text_trees already holds the version-mode row of version %d, so its first read is no rebuild", number)
		}
	}

	firstIDs := map[int][]string{}
	for number := 1; number <= 3; number++ {
		answer := readPastVersion(t, current, artifactID, number, "")
		if answer.Markdown != before[number].bytes {
			t.Errorf("this head reads version %d as %q, want the bytes the base release wrote %q", number, answer.Markdown, before[number].bytes)
		}
		if got := downloadPastVersion(t, current, artifactID, number); got != before[number].bytes {
			t.Errorf("this head downloads version %d as %q, want %q", number, got, before[number].bytes)
		}
		stored, reviewed := versionHashOf(t, ctx, database, artifactID, number)
		if stored != before[number].stored || reviewed != before[number].review {
			t.Errorf("version %d holds the digests %q and %q, want the base release's %q and %q",
				number, stored, reviewed, before[number].stored, before[number].review)
		}
		ids, paths := blockIDsOf(answer.Tree)
		if len(ids) == 0 {
			t.Fatalf("version %d carries a tree with no block: %s", number, answer.Markdown)
		}
		held := map[string]string{}
		for index, id := range ids {
			if id == "" {
				t.Errorf("version %d: the %s holds no block id", number, paths[index])
				continue
			}
			if at, repeated := held[id]; repeated {
				t.Errorf("version %d: the %s holds the id %q, which the %s holds too", number, paths[index], id, at)
				continue
			}
			held[id] = paths[index]
		}
		firstIDs[number] = ids
		requireSameIDsWithBlocks(t, current, artifactID, number, ids)
	}

	// Each read stored its row. Version 3's is rewritten to read a marker; versions 1 and 2 keep
	// the rows this head wrote.
	rows := map[int][]byte{}
	for number := 1; number <= 3; number++ {
		rows[number] = awaitStoredVersionTree(t, ctx, database, before[number].bytes)
	}
	marked := withMarkerText(t, rows[3], "A second paragraph.", pastVersionMarker)
	sum := pmdoc.TextSum(before[3].bytes)
	if tag, err := database.Exec(ctx, `update text_trees set tree = $1 where sum = $2 and mode = $3 and version = $4`,
		marked, sum[:], int16(pmdoc.DisplayVersion), pmdoc.DisplayTreeVersionNow()); err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("write the marker into version 3's stored tree: %v, %d rows", err, tag.RowsAffected())
	}
	for _, number := range []int{1, 2} {
		again, held := storedVersionTree(t, ctx, database, before[number].bytes)
		if !held || string(again) != string(rows[number]) {
			t.Fatalf("version %d's stored row is %q (held %t), want the row this head wrote %q", number, again, held, rows[number])
		}
	}
	stopProcess(t, current)

	// A second process of this head, whose display cache holds nothing: it serves the table's
	// trees, and derives the same ids from them.
	second := startDispatchProcessWith(t, databaseURL, dispatchOptions{Binary: head, SigningKey: previousBuildSigningKey, SettleDelay: oneAnswerSettleDelay})
	second.waitHealthy(t)
	third := readPastVersion(t, second, artifactID, 3, "")
	if !treeHolds(third.Tree, pastVersionMarker) {
		t.Fatalf("the second process read version 3 without the marker, so it read the markdown rather than the stored row: %s", third.Markdown)
	}
	for _, number := range []int{1, 2} {
		answer := readPastVersion(t, second, artifactID, number, "")
		ids, paths := blockIDsOf(answer.Tree)
		if len(ids) != len(firstIDs[number]) {
			t.Fatalf("the second process reads version %d with %d blocks, want the %d of the first", number, len(ids), len(firstIDs[number]))
		}
		for index, id := range ids {
			if id != firstIDs[number][index] {
				t.Errorf("the second process reads version %d's %s as %q, want the first process's %q",
					number, paths[index], id, firstIDs[number][index])
			}
		}
		requireSameIDsWithBlocks(t, second, artifactID, number, firstIDs[number])
	}
}

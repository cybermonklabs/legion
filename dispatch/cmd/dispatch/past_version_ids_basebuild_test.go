//go:build basebuild

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/dispatch/internal/pmdoc"
	"github.com/cybermonklabs/legion/dispatch/internal/store/storetest"
	"github.com/cybermonklabs/legion/internal/testkit/cmdtest"
	"github.com/cybermonklabs/legion/internal/testkit/testwait"
)

func pastVersionDocument(round int) string {
	return fmt.Sprintf("# Past versions\n\nThe opening paragraph of round %d.\n\nA second paragraph.\n\n"+
		":::callout{#kept kind=\"note\" title=\"\"}\nKept through every version.\n:::\n", round)
}

const pastVersionMarker = "A row of the table, not a reading."

type pastVersionNode struct {
	Type    string            `json:"type"`
	Attrs   map[string]any    `json:"attrs"`
	Text    string            `json:"text"`
	Content []pastVersionNode `json:"content"`
}

type pastVersionAnswer struct {
	Markdown string           `json:"markdown"`
	Number   int              `json:"number"`
	Tree     *pastVersionNode `json:"markdown_tree"`
}

func blockIDsOf(tree *pastVersionNode) (ids, paths []string) {
	var walk func(node *pastVersionNode, path string, root bool)
	walk = func(node *pastVersionNode, path string, root bool) {
		if !root && !slices.Contains(inlineNodeTypes, node.Type) {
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

func readPastVersion(t *testing.T, p *dispatchProcess, artifactID string, number int) pastVersionAnswer {
	t.Helper()
	header := asUser(dispatchTestLogin)
	header.Set("Dispatch-Trees", "1")
	var reads [2]pastVersionAnswer
	for index, query := range []string{"", "?blocks=true"} {
		target := "/api/v1/artifacts/" + artifactID + "/versions/" + strconv.Itoa(number) + query
		answer := p.send(t, http.MethodGet, target, "", header)
		if answer.status != http.StatusOK {
			t.Fatalf("read %s: %s", target, answer)
		}
		if err := json.Unmarshal(answer.body, &reads[index]); err != nil {
			t.Fatalf("decode %s: %v: %s", target, err, answer.body)
		}
		if reads[index].Tree == nil {
			t.Fatalf("%s answers no markdown_tree: %s", target, answer.body)
		}
	}
	plain, blocked := reads[0], reads[1]
	plainIDs, paths := blockIDsOf(plain.Tree)
	blockedIDs, _ := blockIDsOf(blocked.Tree)
	if plain.Markdown != blocked.Markdown || !slices.Equal(plainIDs, blockedIDs) {
		t.Errorf("version %d reads %q with the block ids %q (%q) without blocks=true, and %q with the block ids %q with it; want one text and one id for each block",
			number, plain.Markdown, plainIDs, paths, blocked.Markdown, blockedIDs)
	}
	return plain
}

func downloadPastVersion(t *testing.T, p *dispatchProcess, artifactID string, number int) string {
	t.Helper()
	answer := p.send(t, http.MethodGet,
		"/api/v1/artifacts/"+artifactID+"/versions/"+strconv.Itoa(number)+"?download=true", "", asUser(dispatchTestLogin))
	if answer.status != http.StatusOK {
		t.Fatalf("download version %d: %s", number, answer)
	}
	return string(answer.body)
}

func storedVersionTree(t *testing.T, ctx context.Context, database *pgx.Conn, text string) ([]byte, bool) {
	t.Helper()
	sum := pmdoc.ServedSchema().DisplaySum(pmdoc.TextSum(text))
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

func awaitStoredVersionTree(t *testing.T, ctx context.Context, database *pgx.Conn, text string) []byte {
	t.Helper()
	return testwait.Until(t, fmt.Sprintf("the text_trees row of %q", text), func() ([]byte, bool) {
		return storedVersionTree(t, ctx, database, text)
	})
}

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

func TestAPastVersionKeepsItsBytesAndHashAndReadsTheSameIDsAcrossProcesses(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	databaseURL := storetest.Empty(t)
	base := baseRelease(t)
	head := cmdtest.BuildStamped(t, "envoy-dispatch", headBuildStamp, serverTag)
	database, err := pgx.Connect(ctx, databaseURL)
	if err != nil {
		t.Fatalf("connect to the run's database: %v", err)
	}
	defer func() { _ = database.Close(ctx) }()

	previous := startDispatchProcessWith(t, databaseURL, dispatchOptions{Binary: base, EarlierBuild: true, SigningKey: previousBuildSigningKey, SettleDelay: oneAnswerSettleDelay})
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
		answer := readPastVersion(t, current, artifactID, number)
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
	}

	rows := map[int][]byte{}
	for number := 1; number <= 3; number++ {
		rows[number] = awaitStoredVersionTree(t, ctx, database, before[number].bytes)
	}
	marked := withMarkerText(t, rows[3], "A second paragraph.", pastVersionMarker)
	sum := pmdoc.ServedSchema().DisplaySum(pmdoc.TextSum(before[3].bytes))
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

	second := startDispatchProcessWith(t, databaseURL, dispatchOptions{Binary: head, SigningKey: previousBuildSigningKey, SettleDelay: oneAnswerSettleDelay})
	second.waitHealthy(t)
	third := readPastVersion(t, second, artifactID, 3)
	if !treeHolds(third.Tree, pastVersionMarker) {
		t.Fatalf("the second process read version 3 without the marker, so it read the markdown rather than the stored row: %s", third.Markdown)
	}
	for _, number := range []int{1, 2} {
		answer := readPastVersion(t, second, artifactID, number)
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
	}
}

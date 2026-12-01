package api

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore/graphstoretest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// referencesAtBase is where TestReferencesWithoutTheNewRouteAnswerAsTheBase's answers are
// committed, from this package's directory: the answers the routes gave at commit 8d354c25.
var referencesAtBase = filepath.Join("testdata", "references-at-8d354c25")

// referencesBaseEpoch is the instant before the seed's first write: write n of the seed holds
// the instant n minutes after it (stampSeedWrite). referencesBaseUnstamped is after every such
// instant and before any time a clock reads where the test runs, so a time past it is one that no
// write fixed.
var (
	referencesBaseEpoch     = time.Date(2026, 1, 1, 9, 0, 0, 0, time.UTC)
	referencesBaseUnstamped = time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC)
)

// reserveForItsAuthor marks the comment the store holds as reserved for its author, as a later
// release's author-private write marks a node (graphstore.Write with the visibility
// graphstoretest.VisibilityFor answers for author).
func reserveForItsAuthor(t *testing.T, database *store.Store, comment string) {
	t.Helper()
	ctx := t.Context()
	if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		node, found, err := graphstore.ReadNode(ctx, tx, graphstore.KindComment, comment)
		if err != nil {
			return err
		}
		if !found {
			return errors.New("the store holds no node of the comment")
		}
		visibility, err := graphstoretest.VisibilityFor(graphstore.VisibilityAuthor, graphstore.ProvesAuthor(node.MadeBy))
		if err != nil {
			return err
		}
		node.Visibility = visibility
		return graphstore.Write(ctx, tx, []graphstore.Node{node}, nil)
	}); err != nil {
		t.Fatalf("reserve the comment %s for its author: %v", comment, err)
	}
}

// seedWriteTimes is each time column that the four routes read off the rows the seed
// writes: an issue's made_at and its child_of edge (issues), its changed_at, the time of its
// latest issue.* event (events), a blocked_by edge (issue_links), a document's made_at and its
// attached_to edge (artifacts), a document's changed_at and the made_at of a block its first
// version held (artifact_versions), a document block's changed_at (document_blocks), a document
// block's link as the graph store holds it (graph_tuples), the own mention of a document, a
// comment, an ask or a message (refs), and each item's made_at, its blocks' made_at and
// changed_at and the links its blocks hold (comments, asks and messages, and their _blocks and
// _block_refs).
var seedWriteTimes = []struct{ table, column string }{
	{"issues", "created_at"},
	{"events", "created_at"},
	{"issue_links", "created_at"},
	{"artifacts", "created_at"},
	{"artifact_versions", "created_at"},
	{"document_blocks", "changed_at"},
	{"graph_tuples", "at"},
	{"refs", "created_at"},
	{"comments", "created_at"},
	{"comment_blocks", "made_at"},
	{"comment_blocks", "changed_at"},
	{"comment_block_refs", "created_at"},
	{"asks", "created_at"},
	{"ask_blocks", "made_at"},
	{"ask_blocks", "changed_at"},
	{"ask_block_refs", "created_at"},
	{"messages", "created_at"},
	{"message_blocks", "made_at"},
	{"message_blocks", "changed_at"},
	{"message_block_refs", "created_at"},
}

// stampSeedWrite gives every time of seedWriteTimes that the write just made, each one past
// referencesBaseUnstamped, the instant at. The seed's writes run one after another and the server
// settles no document while the test runs, so each row a write made, or moved, holds that write's
// instant, and the edges, which the routes answer newest first, answer in the order of the writes.
func stampSeedWrite(t *testing.T, database *store.Store, what string, at time.Time) {
	t.Helper()
	for _, column := range seedWriteTimes {
		if _, err := database.Pool.Exec(t.Context(), `update `+column.table+` set `+column.column+` = $1 where `+column.column+` > $2`,
			at, referencesBaseUnstamped); err != nil {
			t.Fatalf("stamp %s.%s of %s: %v", column.table, column.column, what, err)
		}
	}
}

// TestReferencesWithoutTheNewRouteAnswerAsTheBase holds the four routes that read a node's links
// through refs' readEdgeRows to the answers they gave at commit 8d354c25, which
// testdata/references-at-8d354c25 holds: GET /api/v1/references and GET /api/v2/references of an
// issue, each without and with `Dispatch-Trees: 1`, and GET /api/v1/artifacts/{id}/references and
// GET /api/v2/artifacts/{id}/references of a document that cites the issue. Each answer's body is
// the file's, byte for byte: the file is the body indented, and the comparison reads it compacted
// again. -update (updateFixtures) writes the files. A change that moves an answer on purpose
// captures them again at the commit it merges onto, with this file copied there, by the same
// command; a change that moves none leaves them as they are.
//
// The seed is one issue, ACME-1, and a link into it of each kind the routes list: a child
// (child_of), an issue it blocks (blocked_by), its spec (attached_to), two blocks of a document
// that cite it, one whose text calls a footnote the document defines outside the block, a second
// document's own mention, its blocks left unindexed so that the document itself is listed with
// the excerpt the index stored and a footnote call in it, a comment of the issue's own, from its
// block, a comment of another issue, its blocks left unindexed so that the comment itself is
// listed, an ask's part (its question) and an ask, its parts left unindexed, and a message, from
// its block. One more comment, unindexed too, cites the issue and the first document and is
// reserved for its author, alice, as a later release's author-private write marks a node
// (graphstore.Write with the visibility graphstoretest.VisibilityFor answers for author, as
// seedHiddenComment writes one). The message cites the document as well, so the document's lists
// hold a link either reader sees. Last, the design notes cite the issue again, in a block added
// after every other link, so one source's links stand apart in the routes' order, as a list
// grouped by source would not answer them. Each route is read as alice and as bob, who may not
// see the reserved comment, so the two readers' answers differ by that comment: in the issue's
// edges and in the document's referenced_by.
//
// The seed fixes what a test can fix: the issue keys, which the test's own database numbers; each
// document's block ids, which a counter of the test's own mints while that document is written
// (pmdoc.SetBlockIDGenerator, which is why the test is not parallel); and each write's times, set
// to an instant of the write's own once it returns (stampSeedWrite). The comparison replaces one
// value: the uuid of each document, comment, ask and message, which Postgres mints
// (gen_random_uuid), which no route lets a caller choose, and which no update can change without
// rewriting every row and address that names it. Each is `<uuid-n>`, numbered in the order of its
// first appearance across the answers in the order the test reads them, so one id is one
// placeholder in every file. A time that no write fixed fails the test, which then asks for its
// column in seedWriteTimes.
func TestReferencesWithoutTheNewRouteAnswerAsTheBase(t *testing.T) {
	// Not parallel: it sets pmdoc's block ID generator for the whole process
	// (pmdoc.SetBlockIDGenerator).
	const rewrite = "go -C packages/envoy test -count=1 -run '^TestReferencesWithoutTheNewRouteAnswerAsTheBase$' ./internal/dispatch/api -update"
	handler, database, _ := newTestServer(t, testServerOptions{settle: time.Hour})
	writes := 0
	write := func(what string, seed func()) {
		t.Helper()
		seed()
		writes++
		stampSeedWrite(t, database, what, referencesBaseEpoch.Add(time.Duration(writes)*time.Minute))
	}
	// document writes a project document whose blocks are numbered <slug>-1, <slug>-2, … in the
	// order its write mints them.
	document := func(name, markdown string) model.Artifact {
		t.Helper()
		slug := strings.ToLower(strings.ReplaceAll(name, " ", "-"))
		minted := 0
		pmdoc.SetBlockIDGenerator(func() string {
			minted++
			return fmt.Sprintf("%s-%d", slug, minted)
		})
		defer pmdoc.SetBlockIDGenerator(nil)
		return createProjectDocument(t, handler, "ACME", name, markdown)
	}
	unindexed := func(what, table, column, id string) {
		t.Helper()
		seedExec(t, database, "leave "+what+"'s blocks unindexed", `delete from `+table+` where `+column+` = $1::uuid`, id)
	}

	createReferenceAPIProject(t, handler, "ACME")
	var target, blocked string
	write("the issue", func() {
		target = createAdvancingIssue(t, handler, map[string]any{"project": "ACME", "title": "The issue every link points at"}, "alice").Key
	})
	reference := "dispatch://" + target
	var child string
	write("its child", func() {
		child = createAdvancingIssue(t, handler, map[string]any{"project": "ACME", "title": "Child work", "parent": target}, "alice").Key
	})
	write("the issue it blocks", func() {
		blocked = createAdvancingIssue(t, handler, map[string]any{"project": "ACME", "title": "Work that waits on the issue", "blocked_by": []string{target}}, "alice").Key
	})
	var design model.Artifact
	write("the design notes", func() {
		design = document("Design notes", "# Design notes\n\nThe plan lives in "+reference+" and nowhere else.\n\n"+
			"The risk of "+reference+" is named in a note.[^risk]\n\n[^risk]: The risk is the read's probe.\n")
	})
	designRef := "dispatch://ACME/artifact/" + design.Slug
	write("the old notes", func() {
		old := document("Old notes", "# Old notes\n\nThe first draft named "+reference+" alone.[^draft]\n\n"+
			"[^draft]: The draft predates the block index.\n")
		seedExec(t, database, "leave the old notes' blocks unindexed", `delete from block_refs where artifact_id = $1`, old.ID)
	})
	write("the issue's own comment", func() {
		createReferenceAPIComment(t, handler, target, "This issue, "+reference+", holds the plan.")
	})
	write("the unindexed comment", func() {
		unindexed("the comment", "comment_block_refs", "comment_id", createReferenceAPIComment(t, handler, blocked, "Waiting on "+reference+" to land.").ID)
	})
	var private model.Comment
	write("the reserved comment", func() {
		private = createReferenceAPIComment(t, handler, blocked, "Alice keeps "+reference+" and "+designRef+" to herself.")
		unindexed("the reserved comment", "comment_block_refs", "comment_id", private.ID)
		reserveForItsAuthor(t, database, private.ID)
	})
	write("the ask", func() { createReferenceAPIAsk(t, handler, child, "Should "+reference+" land first?") })
	write("the unindexed ask", func() {
		unindexed("the ask", "ask_block_refs", "ask_id", createReferenceAPIAsk(t, handler, child, "Does "+reference+" need a review?").ID)
	})
	write("the message", func() {
		createSessionIssueMessage(t, handler, blocked, "Decided in "+reference+", see "+designRef+".")
	})
	// The design notes cite the issue again, in a block added after every other source linked it,
	// so the notes are a source whose links stand apart in the routes' order: a read that answered
	// the list grouped by source, as the Referenced by pages do, would answer them side by side and
	// fail this test.
	write("the design notes' later block", func() {
		minted := 0
		pmdoc.SetBlockIDGenerator(func() string {
			minted++
			return fmt.Sprintf("design-notes-later-%d", minted)
		})
		defer pmdoc.SetBlockIDGenerator(nil)
		response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+design.ID+"/edits", map[string]any{
			"ops":     []map[string]any{{"op": "insert", "after": "end", "markdown": "Later, " + reference + " took the plan whole.\n"}},
			"summary": "edit",
		}, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("add a block to the design notes: status=%d body=%s", response.Code, response.Body.String())
		}
	})

	type read struct {
		name, target, login string
		trees               bool
	}
	to := url.Values{"to": {reference}}.Encode()
	var reads []read
	for _, login := range []string{"alice", "bob"} {
		for _, trees := range []bool{false, true} {
			suffix := ""
			if trees {
				suffix = "-trees"
			}
			reads = append(reads,
				read{"v1-references-" + login + suffix + ".json", "/api/v1/references?" + to, login, trees},
				read{"v2-references-" + login + suffix + ".json", "/api/v2/references?" + to, login, trees})
		}
		reads = append(reads,
			read{"v1-artifact-references-" + login + ".json", "/api/v1/artifacts/" + design.ID + "/references", login, false},
			read{"v2-artifact-references-" + login + ".json", "/api/v2/artifacts/" + design.ID + "/references", login, false})
	}
	uuids := map[string]string{}
	for _, read := range reads {
		request := httptest.NewRequest(http.MethodGet, read.target, nil)
		request.Header.Set("X-Dispatch-User", read.login)
		if read.trees {
			request.Header.Set("Dispatch-Trees", "1")
		}
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		if response.Code != http.StatusOK {
			t.Fatalf("%s: GET %s as %s: status=%d body=%s", read.name, read.target, read.login, response.Code, response.Body.String())
		}
		body := response.Body.Bytes()
		if shown := bytes.Contains(body, []byte(private.ID)); shown != (read.login == "alice") {
			t.Errorf("%s: GET %s as %s shows the comment reserved for alice: %v, want %v", read.name, read.target, read.login, shown, read.login == "alice")
		}
		for _, stamp := range keywordTime.FindAll(body, -1) {
			if at, err := time.Parse(time.RFC3339Nano, string(stamp)); err != nil || at.After(referencesBaseUnstamped) {
				t.Errorf("%s answers the time %s, which no seed write fixed: add the column it is read from to seedWriteTimes", read.name, stamp)
			}
		}
		got := keywordUUID.ReplaceAllFunc(body, func(id []byte) []byte {
			placeholder, ok := uuids[string(id)]
			if !ok {
				placeholder = fmt.Sprintf("<uuid-%d>", len(uuids)+1)
				uuids[string(id)] = placeholder
			}
			return []byte(placeholder)
		})
		var indented bytes.Buffer
		if err := json.Indent(&indented, bytes.TrimSuffix(got, []byte("\n")), "", "  "); err != nil {
			t.Fatalf("%s: indent the answer: %v", read.name, err)
		}
		indented.WriteByte('\n')
		path := filepath.Join(referencesAtBase, read.name)
		if *updateFixtures {
			if err := os.MkdirAll(referencesAtBase, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, indented.Bytes(), 0o644); err != nil {
				t.Fatal(err)
			}
			t.Logf("wrote %s", path)
			continue
		}
		want, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("read %s (%s writes it): %v", path, rewrite, err)
		}
		var compacted bytes.Buffer
		if err := json.Compact(&compacted, want); err != nil {
			t.Fatalf("compact %s: %v", path, err)
		}
		compacted.WriteByte('\n')
		if !bytes.Equal(compacted.Bytes(), got) {
			t.Errorf("%s differs from the answer this run got; when the change is meant, rewrite it with %s:\n%s", path, rewrite, indented.Bytes())
		}
	}
}

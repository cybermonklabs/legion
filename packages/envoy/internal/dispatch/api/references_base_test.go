package api

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var referencesAtBase = filepath.Join("testdata", "references-base")

var (
	referencesBaseEpoch     = time.Date(2026, 1, 1, 9, 0, 0, 0, time.UTC)
	referencesBaseUnstamped = time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC)
)

var seedWriteTimes = []struct{ table, column string }{
	{"issues", "created_at"},
	{"events", "created_at"},
	{"issue_links", "created_at"},
	{"artifacts", "created_at"},
	{"artifact_versions", "created_at"},
	{"document_blocks", "changed_at"},
	{"graph_nodes", "made_at"},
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
// through refs' readEdgeRows to the answers testdata/references-base holds: GET /api/v1/references
// and GET /api/v2/references of an issue, each without and with `Dispatch-Trees: 1`, and GET
// /api/v1/artifacts/{id}/references and GET /api/v2/artifacts/{id}/references of a document that
// cites the issue. Each answer's body is the file's, byte for byte: the file is the body indented,
// and the comparison reads it compacted again. -update (updateFixtures) writes the files. A change
// that must keep the answers captures them again at its own merge base, whose code alone gives
// them, and a change that means to change one captures them at its own head and says so in its
// pull request, each as referencesBaseCapture says.
//
// The seed is one issue, ACME-1, and a link into it of each kind the routes list: a child
// (child_of), an issue it blocks (blocked_by), its spec (attached_to), two blocks of a document
// that cite it, one whose text calls a footnote the document defines outside the block, a second
// document's own mention, its blocks left unindexed so that the document itself is listed with
// the excerpt the index stored and a footnote call in it, a comment of the issue's own, from its
// block, a comment of another issue, its blocks left unindexed so that the comment itself is
// listed, an ask's part (its question) and an ask, its parts left unindexed, and a message, from
// its block. One more comment, unindexed too, cites the issue and the first document and is
// reserved for its author, alice (reserveForItsAuthor). The message cites the document as well,
// so the document's lists hold a link either reader sees. Last, the design notes cite the issue
// again, in a block added after every other link, so one source's links stand apart in the
// routes' order, as a list grouped by source would not answer them. Each route is read as alice
// and as bob, who may not see the reserved comment, so the two readers' answers differ by that
// comment: in the issue's edges and in the document's referenced_by.
//
// Beside them stand reasoning nodes whose parent, pin and issue key refs' reasoning-node loader
// (loadReasoningNodes) reads, each mentioning the issue but the lens placed on it: a lens and a
// risk on a block of the pinned notes, a document of ACME-3 whose second version removes that
// block, so each names it at version 1; a risk on the block of the moved notes, which moved to
// ACME-2 after the index stored the block, so the moved document's row holds the block's old
// address and no document stands at it; a risk on the finding of a lens since taken gone, whose
// node is gone and which no version pins; and a lens on the issue, listed by its part_of, with a
// risk under it, whose parent is that lens. The routes write the documents, the lenses, the gone
// state and the last risk; the test writes each mention, each other risk and the move, which no
// route writes.
//
// The seed fixes what a test can fix: the issue keys, which the test's own database numbers; each
// document's block ids, which a counter of the test's own mints while that document is written
// (pmdoc.SetBlockIDGenerator); and each write's times, set to an instant of the write's own once
// it returns (stampSeedWrite). The comparison replaces one value: the uuid of each document,
// comment, ask, message, lens, finding and risk, which the database or the server mints and no
// route lets a caller choose, and which no update can change without rewriting every row and
// address that names it. Each is `<uuid-n>`, numbered in the order of its first appearance across
// the answers in the order the test reads them, so one id is one placeholder in every file. A time
// that no write fixed fails the test, which then asks for its column in seedWriteTimes.
func TestReferencesWithoutTheNewRouteAnswerAsTheBase(t *testing.T) {
	// Not parallel: it sets pmdoc's block ID generator for the whole process
	handler, database, _ := newTestServer(t, testServerOptions{settle: time.Hour})
	writes := 0
	write := func(what string, seed func()) {
		t.Helper()
		seed()
		writes++
		stampSeedWrite(t, database, what, referencesBaseEpoch.Add(time.Duration(writes)*time.Minute))
	}
	blockIDs := func(prefix string) {
		minted := 0
		pmdoc.SetBlockIDGenerator(func() string {
			minted++
			return fmt.Sprintf("%s-%d", prefix, minted)
		})
	}
	slugOf := func(name string) string { return strings.ToLower(strings.ReplaceAll(name, " ", "-")) }
	document := func(name, markdown string) model.Artifact {
		t.Helper()
		blockIDs(slugOf(name))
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
		reserveForItsAuthor(t, database, graphstore.KindComment, private.ID)
	})
	write("the ask", func() { createReferenceAPIAsk(t, handler, child, "Should "+reference+" land first?") })
	write("the unindexed ask", func() {
		unindexed("the ask", "ask_block_refs", "ask_id", createReferenceAPIAsk(t, handler, child, "Does "+reference+" need a review?").ID)
	})
	write("the message", func() {
		createSessionIssueMessage(t, handler, blocked, "Decided in "+reference+", see "+designRef+".")
	})
	issueDocument := func(issue, name, markdown string) model.Artifact {
		t.Helper()
		blockIDs(slugOf(name))
		defer pmdoc.SetBlockIDGenerator(nil)
		return uploadDocument(t, handler, "/api/v1/issues/"+issue, name, markdown).Artifact
	}
	blockOf := func(document model.Artifact, text string) (id, node string) {
		t.Helper()
		id, ok := blockIDsByText(t, handler, document.ID)[text]
		if !ok {
			t.Fatalf("%s holds no block %q", document.RefKey, text)
		}
		if err := database.Pool.QueryRow(t.Context(), `select node_id from document_blocks where artifact_id = $1::uuid and block_id = $2`,
			document.ID, id).Scan(&node); err != nil {
			t.Fatalf("read the node of block %s of %s: %v", id, document.RefKey, err)
		}
		return id, node
	}
	invoke := func(issue, on string, findings ...string) lensInvoked {
		t.Helper()
		body := map[string]any{"on": on, "kind": graphstore.LensKindPreMortem}
		if len(findings) > 0 {
			body["findings"] = findings
		}
		response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue+"/lenses", body, "alice")
		if response.Code != http.StatusCreated {
			t.Fatalf("invoke a lens on %s: status=%d body=%s", on, response.Code, response.Body.String())
		}
		return decodeBody[lensInvoked](t, response)
	}
	mention := func(kind, id string) {
		t.Helper()
		seedExec(t, database, "the "+kind+" "+id+"'s mention of "+target,
			`insert into refs (from_kind, from_id, to_kind, to_id, kind) values ($1, $2, 'issue', $3, 'mentions')`, kind, id, target)
	}
	placedRisk := func(heading, block string) {
		t.Helper()
		seedExec(t, database, "the risk "+heading+" on "+block+" and its mention of "+target, `
			with node as (
				insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event, project_key)
				values ('risk', gen_random_uuid()::text, 'risk', 'project', 'live', jsonb_build_object('heading', $1::text), now(),
					'{"kind":"user","id":"alice"}', 0, 'ACME')
				returning id),
			placed as (
				insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
				select 'risk', node.id, 'part_of', 'block', $2, now(), '{"kind":"user","id":"alice"}', 0 from node)
			insert into refs (from_kind, from_id, to_kind, to_id, kind) select 'risk', node.id, 'issue', $3, 'mentions' from node`,
			heading, block, target)
	}
	var pinned model.Artifact
	var pinnedBlock, pinnedNode, pinnedLens string
	write("the pinned notes", func() {
		pinned = issueDocument(blocked, "Pinned notes", "The note that stays.\n\nThe note a later version removes.\n")
		pinnedBlock, pinnedNode = blockOf(pinned, "The note a later version removes.")
	})
	write("the lens on the note the pinned notes remove", func() {
		pinnedLens = invoke(blocked, "dispatch://"+blocked+"/artifact/"+pinned.Slug+"#b-"+pinnedBlock).ID
	})
	write("the pinned lens's mention of the issue", func() { mention(graphstore.KindLens, pinnedLens) })
	write("the pinned notes' version that removes the note", func() {
		blockIDs("pinned-notes-later")
		defer pmdoc.SetBlockIDGenerator(nil)
		editIssueDocumentAs(t, handler, blocked, pinned.Slug, "alice", []map[string]any{{"op": "delete", "block": pinnedBlock}})
	})
	write("the risk on the removed note", func() { placedRisk("The removed note comes back.", pinnedNode) })
	var movedNode string
	write("the moved notes", func() {
		moved := issueDocument(blocked, "Moved notes", "The note the notes keep as they move.\n")
		_, movedNode = blockOf(moved, "The note the notes keep as they move.")
		seedExec(t, database, "move the moved notes to "+child, `update artifacts set issue_key = $2 where id = $1::uuid`, moved.ID, child)
	})
	write("the risk on the moved note", func() { placedRisk("The moved note goes stale.", movedNode) })
	var goneFinding string
	write("the gone lens and its finding", func() {
		gone := invoke(blocked, "dispatch://"+blocked, "The import stalls.")
		if response := writeStateAs(t, handler, blocked, gone.Address, graphstore.StateGone, "alice"); response.Code != http.StatusOK {
			t.Fatalf("take the lens %s gone: status=%d body=%s", gone.Address, response.Code, response.Body.String())
		}
		goneFinding = gone.Findings[0].ID
	})
	write("the risk on the gone finding", func() { placedRisk("The stalled import spreads.", goneFinding) })
	var onIssue string
	write("the lens on the issue", func() { onIssue = invoke(target, reference).Address })
	write("the risk under the lens on the issue", func() {
		response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+target+"/risks", map[string]any{
			"lens": onIssue, "heading": "The plan slips.", "early_warning": "The child stalls.", "prevention": "Split the plan.",
		}, "alice")
		if response.Code != http.StatusCreated {
			t.Fatalf("write a risk under %s: status=%d body=%s", onIssue, response.Code, response.Body.String())
		}
		mention(graphstore.KindRisk, decodeBody[riskWritten](t, response).ID)
	})
	write("the design notes' later block", func() {
		blockIDs("design-notes-later")
		defer pmdoc.SetBlockIDGenerator(nil)
		response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+design.ID+"/edits", map[string]any{
			"ops":     []map[string]any{{"op": "insert", "after": "end", "markdown": "Later, " + reference + " took the plan whole.\n"}},
			"summary": "edit",
		}, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("add a block to the design notes: status=%d body=%s", response.Code, response.Body.String())
		}
	})
	var findingGone, movedHeld, movedAddressed, removedHeld bool
	if err := database.Pool.QueryRow(t.Context(), `
		select exists (select 1 from graph_nodes where kind = 'block' and id = $1 and state = 'gone'),
		       exists (select 1 from document_blocks where node_id = $2),
		       exists (select 1 from artifacts where ref_key = split_part($2, '#', 1)),
		       exists (select 1 from document_blocks where node_id = $3)`,
		goneFinding, movedNode, pinnedNode).Scan(&findingGone, &movedHeld, &movedAddressed, &removedHeld); err != nil {
		t.Fatalf("read the seed's reasoning-node parents: %v", err)
	}
	if !findingGone || !movedHeld || movedAddressed || removedHeld {
		t.Fatalf("the finding %s is gone: %t; a block row holds the moved note's address %s: %t, a document stands at it: %t; "+
			"a block row holds the removed note's address %s: %t; want gone, held, none and none", goneFinding, findingGone,
			movedNode, movedHeld, movedAddressed, pinnedNode, removedHeld)
	}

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
			request.Header.Set(displayTreesHeader, "1")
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
			t.Errorf("%s: GET %s as %s has no committed answer: %v; %s", read.name, read.target, read.login, err, referencesBaseCapture)
			continue
		}
		var compacted bytes.Buffer
		if err := json.Compact(&compacted, want); err != nil {
			t.Fatalf("compact %s: %v", path, err)
		}
		compacted.WriteByte('\n')
		if !bytes.Equal(compacted.Bytes(), got) {
			t.Errorf("%s differs from the answer this run got; %s:\n%s", path, referencesBaseCapture, indented.Bytes())
		}
	}
}

const referencesBaseCapture = "a change that must keep these answers captures them again at its own merge base: " +
	"copy internal/dispatch/api/references_base_test.go and internal/dispatch/api/testdata/references-base " +
	"into a worktree of the merge base, run " +
	"`go test ./internal/dispatch/api/ -run '^TestReferencesWithoutTheNewRouteAnswerAsTheBase$' -update -count=1` " +
	"in its packages/envoy, and copy the directory back; a change that means to change an answer captures them " +
	"with the same command at its own head and says so in its pull request"

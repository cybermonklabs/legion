package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const hiddenNodeSession = "session-of-a-hidden-project-0001"

// hideProject makes project private to alice, records alice and bob as full members, so bob may
// not read it, and places hiddenNodeSession in it, tied to alice alone, so the session's
// conversation is hers to read and not bob's.
func hideProject(t *testing.T, database *store.Store, deps Deps, project string) {
	t.Helper()
	seedMember(t, database, deps, "alice", "full", "")
	seedMember(t, database, deps, "bob", "full", "")
	seedExec(t, database, "make "+project+" private to alice", `update projects set owner = 'alice', visibility = 'private' where key = $1`, project)
	seedExec(t, database, "place the session in "+project, `insert into session_projects (session_id, project_key) values ($1, $2)`,
		hiddenNodeSession, project)
	seedExec(t, database, "tie the session to alice alone", `insert into session_owners (session_id, login) values ($1, 'alice')`, hiddenNodeSession)
	seedExec(t, database, "mark the session pairs filled", `insert into session_projects_filled default values`)
}

func requireAnsweredAsNobodys(t *testing.T, what string, hidden, nobody *httptest.ResponseRecorder, held *strings.Replacer) {
	t.Helper()
	for _, difference := range answerDifferences(hidden, nobody, held) {
		t.Errorf("bob's %s %s", what, difference)
	}
}

// TestAWholeReadOfAHiddenConversationFileAnswersAsAnAddressNobodyHolds: bob, a full member who
// may not read project HIDE, reads to= and from= a file of the conversation of a session that
// wrote in HIDE and is tied to alice alone, on v1 and v2, and each read answers byte for byte as
// the same read of a file address no row holds, the address replaced. alice reads the file.
func TestAWholeReadOfAHiddenConversationFileAnswersAsAnAddressNobodyHolds(t *testing.T) {
	t.Parallel()
	handler, database, deps := newTestServer(t, testServerOptions{})
	createTestProject(t, handler, "HIDE")
	hideProject(t, database, deps, "HIDE")
	uploaded := multipartRequest(t, handler, "/api/v1/agents/"+hiddenNodeSession+"/artifacts", map[string]string{"name": "notes.txt"},
		"notes.txt", "text/plain", []byte("Notes of the conversation.\n"), "alice")
	slug := decodeBody[struct {
		Artifact model.Artifact `json:"artifact"`
	}](t, wantStatus(t, "alice uploads a file to her session's conversation", uploaded, http.StatusCreated)).Artifact.Slug
	file := "dispatch://agent/" + hiddenNodeSession + "/artifact/" + slug
	nobody := "dispatch://agent/" + hiddenNodeSession + "/artifact/nobody-" + slug
	held := strings.NewReplacer("nobody-"+slug, slug)
	for _, version := range []string{"v1", "v2"} {
		for _, direction := range []string{"to", "from"} {
			read := func(address, login string) *httptest.ResponseRecorder {
				return dispatchRequest(t, handler, http.MethodGet, "/api/"+version+"/references?"+direction+"="+url.QueryEscape(address), nil, login)
			}
			what := "GET /api/" + version + "/references?" + direction + "= the conversation's file"
			requireAnsweredAsNobodys(t, what, read(file, "bob"), read(nobody, "bob"), held)
			wantStatus(t, "alice's "+what, read(file, "alice"), http.StatusOK)
		}
	}
}

// TestAnOwedBlockOfAHiddenDocumentAnswersAsAnAddressNobodyHolds: while the block index of a
// document is owed, bob reads a block of it, v1 and v2, and each read answers byte for byte as the
// same read of a block address no row holds, the address replaced, with nothing of the owed index;
// alice gets the owed answer of each. The spec of an issue of OWED, a private project bob may not
// read, is read by its address on the whole read (GET references?to=) and on the node read (GET
// lenses?on=, which resolves an address alone through nodeOf, as each node route does). A markdown
// file of the conversation of a session that wrote in OWED and is tied to alice alone, which only a
// test row can make, is read on the node read by its block's node id, the one address the grammar
// gives a block of a conversation's file.
func TestAnOwedBlockOfAHiddenDocumentAnswersAsAnAddressNobodyHolds(t *testing.T) {
	t.Parallel()
	rig := newOwedSpecRig(t)
	hideProject(t, rig.database, rig.deps, "OWED")
	seedExec(t, rig.database, "a markdown file of alice's conversation, its block index owed", `
		with file as (
			insert into artifacts (session_id, slug, name, kind, created_by)
			values ($1, 'notes-md', 'notes.md', 'doc', jsonb_build_object('kind', 'session', 'id', $1::text))
			returning id
		)
		insert into artifact_versions (artifact_id, number, markdown) select id, 1, $2 from file`,
		hiddenNodeSession, "# Notes\n\nThe conversation's notes.\n")
	wholeRead := []string{"/api/v1/references?to=", "/api/v2/references?to="}
	nodeRead := []string{"/api/v1/lenses?on=", "/api/v2/lenses?on="}
	conversation := "agent/" + hiddenNodeSession + "/"
	for _, owed := range []struct {
		what, block, nobody string
		held                *strings.Replacer
		document, version   string
		reads               []string
	}{
		{"a block of the hidden project's owed spec", rig.address("r1"), refs.BlockRef("dispatch://"+missingIssue+"/spec", "r1"),
			strings.NewReplacer(missingIssue, rig.issue), rig.spec, strconv.Itoa(rig.owed), slices.Concat(wholeRead, nodeRead)},
		{"a block of alice's conversation's owed file", conversation + "notes-md#b1", conversation + "nobody-md#b1",
			strings.NewReplacer("nobody-md", "notes-md"), "dispatch://" + conversation + "artifact/notes-md", "1", nodeRead},
	} {
		for _, path := range owed.reads {
			at := func(address, login string) *httptest.ResponseRecorder {
				return dispatchRequest(t, rig.handler, http.MethodGet, path+url.QueryEscape(address), nil, login)
			}
			what := "GET " + path + " " + owed.what
			hidden := at(owed.block, "bob")
			if strings.Contains(hidden.Body.String(), "BLOCK_INDEX_OWED") {
				t.Errorf("bob's %s answers %d %s, which tells that its block index is owed", what, hidden.Code, hidden.Body.String())
			}
			requireAnsweredAsNobodys(t, what, hidden, at(owed.nobody, "bob"), owed.held)
			requireRefusedNaming(t, "alice's "+what, at(owed.block, "alice"), http.StatusConflict, "BLOCK_INDEX_OWED", owed.document, owed.version)
		}
	}
}

// TestAReadOfABlockOfAHiddenCommentAnswersAsAnAddressNobodyHolds: bob reads to= a block of a
// comment on an issue of HIDE, a private project he may not read, that block pinned past the
// comment's current revision, a block id the comment does not hold, and a block of a deleted
// comment on that issue, and each answers byte for byte as the same read of a comment id no row
// holds, the id replaced. alice reads the block and gets each other read's own words.
func TestAReadOfABlockOfAHiddenCommentAnswersAsAnAddressNobodyHolds(t *testing.T) {
	t.Parallel()
	handler, database, deps := newTestServer(t, testServerOptions{})
	issue := createInteractionIssue(t, handler, "HIDE", "An issue of a hidden project", "# The hidden issue\n").Key
	firstBlock := func(comment string) string {
		t.Helper()
		var block string
		if err := database.Pool.QueryRow(context.Background(), `
			select block_id from comment_blocks where comment_id = $1::uuid order by position nulls last, block_id limit 1`, comment).Scan(&block); err != nil {
			t.Fatalf("read a block of comment %s: %v", comment, err)
		}
		return block
	}
	kept := createReferenceAPIComment(t, handler, issue, "A remark on the hidden issue.").ID
	deleted := createReferenceAPIComment(t, handler, issue, "A remark deleted once it is written.").ID
	keptBlock, deletedBlock := firstBlock(kept), firstBlock(deleted)
	wantStatus(t, "alice deletes her second comment", dispatchRequest(t, handler, http.MethodDelete, "/api/v1/comments/"+deleted, nil, "alice"),
		http.StatusOK)
	hideProject(t, database, deps, "HIDE")
	address := func(comment string) string { return "dispatch://" + issue + "/comment/" + comment }
	for _, read := range []struct {
		what, comment, block, pin, alice string
	}{
		{"a block of the comment", kept, keptBlock, "", ""},
		{"that block pinned past the comment's current revision", kept, keptBlock, "@v2", "its current revision is 1"},
		{"a block id the comment does not hold", kept, "the-block-it-does-not-hold", "", `no block "the-block-it-does-not-hold" in comment ` + kept},
		{"a block of the deleted comment", deleted, deletedBlock, "", "this comment is deleted"},
	} {
		at := func(comment, login string) *httptest.ResponseRecorder {
			return referencesAt(t, handler, "to", refs.BlockRef(address(comment), read.block)+read.pin, login)
		}
		requireAnsweredAsNobodys(t, "?to= "+read.what, at(read.comment, "bob"), at(missingComment, "bob"),
			strings.NewReplacer(missingComment, read.comment))
		own := at(read.comment, "alice")
		if read.alice == "" {
			wantStatus(t, "alice's ?to= "+read.what, own, http.StatusOK)
			continue
		}
		if text := requireRefusedNaming(t, "alice's ?to= "+read.what, own, http.StatusNotFound, "NOT_FOUND").Error; !strings.Contains(text, read.alice) {
			t.Errorf("alice's ?to= %s is refused %q, want its own words, %q", read.what, text, read.alice)
		}
	}
}

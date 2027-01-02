//go:build testhooks

package graph_test

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest/testserver"
	"github.com/cybermonklabs/legion/dispatch/internal/refs"
)

func requireAnsweredAsNobodys(t *testing.T, what string, hidden, nobody *httptest.ResponseRecorder, held *strings.Replacer) {
	t.Helper()
	for _, difference := range apitest.AnswerDifferences(hidden, nobody, held) {
		t.Errorf("bob's %s %s", what, difference)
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
	rig := testserver.NewOwedSpecRig(t)
	testserver.HideProject(t, rig.Database, rig.Deps, "OWED")
	apitest.SeedExec(t, rig.Database, "a markdown file of alice's conversation, its block index owed", `
		with file as (
			insert into artifacts (session_id, slug, name, kind, created_by)
			values ($1, 'notes-md', 'notes.md', 'doc', jsonb_build_object('kind', 'session', 'id', $1::text))
			returning id
		)
		insert into artifact_versions (artifact_id, number, markdown) select id, 1, $2 from file`,
		apitest.HiddenNodeSession, "# Notes\n\nThe conversation's notes.\n")
	wholeRead := []string{"/api/v1/references?to=", "/api/v2/references?to="}
	nodeRead := []string{"/api/v1/lenses?on=", "/api/v2/lenses?on="}
	conversation := "agent/" + apitest.HiddenNodeSession + "/"
	for _, owed := range []struct {
		what, block, nobody string
		held                *strings.Replacer
		document, version   string
		reads               []string
	}{
		{"a block of the hidden project's owed spec", rig.Address("r1"), refs.BlockRef("dispatch://"+apitest.MissingIssue+"/spec", "r1"),
			strings.NewReplacer(apitest.MissingIssue, rig.Issue), rig.Spec, strconv.Itoa(rig.Owed), slices.Concat(wholeRead, nodeRead)},
		{"a block of alice's conversation's owed file", conversation + "notes-md#b1", conversation + "nobody-md#b1",
			strings.NewReplacer("nobody-md", "notes-md"), "dispatch://" + conversation + "artifact/notes-md", "1", nodeRead},
	} {
		for _, path := range owed.reads {
			at := func(address, login string) *httptest.ResponseRecorder {
				return apitest.DispatchRequest(t, rig.Handler, http.MethodGet, path+url.QueryEscape(address), nil, login)
			}
			what := "GET " + path + " " + owed.what
			hidden := at(owed.block, "bob")
			if strings.Contains(hidden.Body.String(), "BLOCK_INDEX_OWED") {
				t.Errorf("bob's %s answers %d %s, which tells that its block index is owed", what, hidden.Code, hidden.Body.String())
			}
			requireAnsweredAsNobodys(t, what, hidden, at(owed.nobody, "bob"), owed.held)
			byAlice := at(owed.block, "alice")
			t.Run("alice's "+what, func(t *testing.T) {
				apitest.RequireRefused(t, byAlice, http.StatusConflict, "BLOCK_INDEX_OWED", owed.document, owed.version)
			})
		}
	}
}

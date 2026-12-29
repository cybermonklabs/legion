package api

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const hiddenNodeSession = "session-of-a-hidden-project-0001"

func hideProject(t *testing.T, database *store.Store, deps Deps, project string) {
	t.Helper()
	seedMember(t, database, deps, "alice", "full", "")
	seedMember(t, database, deps, "bob", "full", "")
	seedExec(t, database, "make "+project+" private to alice", `update projects set owner = 'alice', visibility = 'private' where key = $1`, project)
	seedExec(t, database, "place alice's session in "+project,
		`insert into agent_sessions (id, project_key, placed_by_broker, person) values ($1, $2, true, 'alice')`, hiddenNodeSession, project)
	endSessionFill(t, database)
}

// TestAnOwedBlockOfAHiddenDocumentAnswersAsAnAddressNobodyHolds: while the block index of a
// document is owed, a reader who may not see the document reads a block of it, v1 and v2, and each
// read answers byte for byte as the same read of a block address no row holds, the address
// replaced, with nothing of the owed index; alice gets the owed answer of each. The readers are a
// full member outside the project, a limited member, and a member of another private project. The
// spec of an issue of OWED, a private project of alice's, is read by its address on the whole read
// (GET references?to=) and on the node read (GET lenses?on=, which resolves an address alone
// through nodeOf, as each node route does). A markdown file of the conversation of a session of
// OWED is read on the node read by its block's node id, the one address the grammar gives a block
// of a conversation's file.
func TestAnOwedBlockOfAHiddenDocumentAnswersAsAnAddressNobodyHolds(t *testing.T) {
	t.Parallel()
	rig := newOwedSpecRig(t)
	const limited, neighbour = "limited@example.com", "neighbour@example.com"
	createTestProject(t, rig.handler, "NEXT")
	seedMember(t, rig.database, rig.deps, limited, "restricted", "")
	seedMember(t, rig.database, rig.deps, neighbour, "full", "")
	seedExec(t, rig.database, "make NEXT private to its owner", `update projects set owner = $1, visibility = 'private' where key = 'NEXT'`, neighbour)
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
			for _, reader := range []string{"bob", limited, neighbour} {
				hidden := at(owed.block, reader)
				if strings.Contains(hidden.Body.String(), "BLOCK_INDEX_OWED") {
					t.Errorf("%s's %s answers %d %s, which tells that its block index is owed", reader, what, hidden.Code, hidden.Body.String())
				}
				for _, difference := range answerDifferences(hidden, at(owed.nobody, reader), owed.held) {
					t.Errorf("%s's %s %s", reader, what, difference)
				}
			}
			requireRefusedNaming(t, "alice's "+what, at(owed.block, "alice"), http.StatusConflict, "BLOCK_INDEX_OWED", owed.document, owed.version)
		}
	}
}

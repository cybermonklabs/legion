package api

// rls_block_index_owed_test.go holds the row of a block of a document whose block index is owed
// (409 BLOCK_INDEX_OWED, owedBlock) under row security: a reader who does not see the document's
// project reads such a block as a block of a document nobody holds, never as the 409, which names
// the document and its owed version and so would tell the reader the document exists. Every path
// that answers the 409 reads the owed block through owedBlock (refs.OwedBlockNode) on the route's
// own transaction or pool, under the caller's viewer: a document of a project the reader does not
// see is no row of that read, so it owes nothing to the reader, and its block is read as
// refs.Node reads a block nobody holds. The row reads the block through the lens read (GET
// /api/v1/lenses?on=), which reads its node for no issue (lensReadNode), so no check of an issue
// key stands before the owed read, as none stands before a pointer's far end (pointerEnd) or a
// pre-mortem conversion's checks (premortemChecks).

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

// TestAnOwedBlockOfAProjectTheReaderDoesNotSeeAnswersAsAMissingDocumentsBlock: OWED's spec owes
// its block index (newOwedSpecRig, filed by alice), and then OWED turns private, alice its owner.
// bob, who does not see OWED, reads the lens read of its requirement r1 as he reads r1 of a spec
// nobody holds: 404 NOT_FOUND in the same words but the address. alice, who sees OWED, reads the
// 409 BLOCK_INDEX_OWED naming the spec and the owed version. While OWED is public, bob reads that
// 409 too, as on main.
//
// Red on a build whose owedBlock reads the owed block as the owner (store.AsOwnerIn), which no
// policy holds: bob's read finds OWED's spec owed and answers him the 409, naming the spec.
func TestAnOwedBlockOfAProjectTheReaderDoesNotSeeAnswersAsAMissingDocumentsBlock(t *testing.T) {
	t.Parallel()
	rig := newOwedSpecRig(t)
	project, _, _ := strings.Cut(rig.issue, "-")
	read := func(address, login string) *httptest.ResponseRecorder {
		t.Helper()
		return dispatchRequest(t, rig.handler, http.MethodGet, "/api/v1/lenses?on="+url.QueryEscape(address), nil, login)
	}
	requirement, missing := rig.address("r1"), refs.BlockRef("dispatch://NONE-1/spec", "r1")
	rig.requireOwed("bob's lens read of r1 while "+project+" is public", read(requirement, rlsMember))

	makeRLSPrivate(t, rig.database, rig.deps.Events, project)
	hidden, nobody := read(requirement, rlsMember), read(missing, rlsMember)
	if nobody.Code != http.StatusNotFound {
		t.Fatalf("bob's lens read of r1 of a spec nobody holds answers %d %s, want 404, or the comparison proves nothing", nobody.Code, nobody.Body.String())
	}
	if want := strings.ReplaceAll(nobody.Body.String(), missing, requirement); hidden.Code != nobody.Code || hidden.Body.String() != want {
		t.Errorf("bob's lens read of r1 of %s, which he does not see, answers %d, and of r1 of a spec nobody holds %d: want the same answer but the address:\n%s\n%s",
			project, hidden.Code, nobody.Code, hidden.Body.String(), want)
	}
	rig.requireOwed("alice's lens read of r1 of her private spec", read(requirement, rlsOwner))
}

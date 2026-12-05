package api

import (
	"context"
	"fmt"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

// A check's words are its assertion. Rewording it under an unchanged serves edge
// must stay stale; INFRA-1253 R4 inherits this characterization of today's carry.
func TestACheckWhoseWordsChangedCarriesNoApprovalThoughItsServesDidNot(t *testing.T) {
	t.Parallel()
	// Settling past the run (pastTheRun), so no settlement timer runs between the upload, alice's
	// approval and the agent's revisions, however long a loaded machine takes between the
	// requests. No step waits for a settlement: each version the test reads is one its own request
	// writes in that request's transaction - the upload's version 1, and each revision's
	// (reviseDocument), whose write carries or leaves alice's approval (docs.carryApproval) - and
	// her approval is the review route's own write.
	handler, database, _ := settlingCarryDocuments(t, pastTheRun)
	issue := createInteractionIssue(t, handler, "WORDS", "Check words", ":::requirement{#r1}\nThe read succeeds.\n:::\n")
	verification := uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", fmt.Sprintf(":::check{#c1 serves=\"dispatch://%s/spec#b-r1\" surface=\"api\" run=\"go test ./x\"}\nThe read returns 200.\n:::\n", issue.Key))
	id := verification.Artifact.ID
	reviewDocument(t, handler, id, "alice", "approved", "")
	reviseDocument(t, handler, id, "The read returns 200.", "The read returns 404.", 2)
	requireNoCarry(t, handler, id, 1, "stale")
	if approval := readApproval(t, handler, id).Approval; approval.Version == nil || *approval.Version != 1 {
		t.Fatalf("approval = %#v", approval)
	}
	// Both blocks' nodes are keyed under the room their document is edited in, the issue room on a
	// converted issue (refs.DocumentRoomSQL).
	var edges int
	if err := database.Pool.QueryRow(context.Background(), `select count(*) from block_refs r join artifacts a on r.from_node = a.ref_key || '#c1' join artifacts s on r.to_id = s.ref_key || '#r1' where a.id = `+refs.DocumentRoomSQL("$1::uuid")+` and s.id = `+refs.DocumentRoomSQL("$2::uuid")+` and r.to_kind = 'block' and r.kind = 'serves'`, id, issue.PrimaryArtifactID).Scan(&edges); err != nil {
		t.Fatal(err)
	}
	if edges != 1 {
		t.Fatalf("unchanged serves edges = %d, want 1", edges)
	}
	// Restoring the approved record makes the original review current without carrying it.
	reviseDocument(t, handler, id, "The read returns 404.", "The read returns 200.", 3)
	requireNoCarry(t, handler, id, 1, "approved")
	if approval := readApproval(t, handler, id).Approval; approval.Version == nil || *approval.Version != 1 || approval.LatestVersion != 3 {
		t.Fatalf("restore approval=%#v, want the person's review of version 1 standing at version 3", approval)
	}
}

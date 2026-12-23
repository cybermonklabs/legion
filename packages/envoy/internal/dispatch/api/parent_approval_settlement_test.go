package api

import (
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/poolguard"
)

func TestAnUngatedChildRepairsItsPublishedVerificationBasisAfterParentChanges(t *testing.T) {
	t.Parallel()
	f := newParentApprovalFixture(t)
	handler, database := f.rig.handler, f.rig.database
	publishGatedSteps(t, handler, f.parent.Project, []string{})
	setDefaultRepository(t, handler, f.parent.Project, ciJobRepository)
	child := f.child(t, f.parentRequirementRef())
	verification := f.verification(t, child.Key, f.check("read", parentApprovalReadCheck))
	writeHead(t, database, ciJobRepository, 70, eachHeadH1, "open", child.Key)

	served, _ := newSettlerServer(t, database, settlerServerOptions{})
	callers, err := database.Pool.Leases()
	if err != nil {
		t.Fatalf("open settlement lease pool: %v", err)
	}
	leases, err := callers.For("parent approval settlement")
	if err != nil {
		t.Fatalf("reserve settlement lease: %v", err)
	}
	settler := newCheckStatesSettler(served.deps, leases, checkStatesTestSchedule, checkStatesHooks{})
	ctx := poolguard.WithTransactionTracking(t.Context())
	basis := func(want int) {
		t.Helper()
		var got int
		if err := database.Pool.QueryRow(ctx, `select coalesce(approved_verification_version, 0)
			from check_state_sets where issue_key = $1 and head_sha = $2`, child.Key, eachHeadH1).Scan(&got); err != nil {
			t.Fatalf("read published Verification basis of %s at %s: %v", child.Key, eachHeadH1, err)
		}
		if got != want {
			t.Fatalf("published Verification basis of %s at %s = %d, want %d (0 is live)", child.Key, eachHeadH1, got, want)
		}
	}
	drainOlderBuildMarks := func() {
		t.Helper()
		if _, err := database.Pool.Exec(ctx, `delete from check_states_owed where issue_key = $1`, child.Key); err != nil {
			t.Fatalf("drain ordinary settlement marks: %v", err)
		}
	}

	settler.pass(ctx)
	basis(0)

	requireTaken(t, "approve the ungated child's Verification", f.approve(t, child.Key, parentApprovalOwnerToken,
		map[string]any{"verification_version": 1}), http.StatusCreated)
	f.requireReview(t, verification.Artifact.ID, 1)
	drainOlderBuildMarks()
	settler.pass(ctx)
	basis(1)

	f.verification(t, child.Key, f.check("read", parentApprovalDraftCheck))
	settler.pass(ctx)
	basis(1)

	other := asOfIssue(t, handler, map[string]any{"project": f.parent.Project, "title": "Own the reparented child"})
	requireTaken(t, "move the child to a different parent", dispatchRequest(t, handler, http.MethodPatch,
		"/api/v1/issues/"+child.Key, map[string]any{"parent": other.Key}, "alice"), http.StatusOK)
	drainOlderBuildMarks()
	settler.pass(ctx)
	basis(0)
}

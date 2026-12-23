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
	publishedVersion := func(want int) {
		t.Helper()
		var got int
		if err := database.Pool.QueryRow(ctx, `select check_version from check_states
			where issue_key = $1 and head_sha = $2 and check_block_id = 'read'`, child.Key, eachHeadH1).Scan(&got); err != nil {
			t.Fatalf("read published check of %s at %s: %v", child.Key, eachHeadH1, err)
		}
		if got != want {
			t.Fatalf("published check version of %s at %s = %d, want %d", child.Key, eachHeadH1, got, want)
		}
	}
	repairOwed := func(want bool) {
		t.Helper()
		var got bool
		if err := database.Pool.QueryRow(ctx, `select basis_owed is not null
			from check_state_serials where issue_key = $1`, child.Key).Scan(&got); err != nil {
			t.Fatalf("read the repair flag for %s: %v", child.Key, err)
		}
		if got != want {
			t.Fatalf("repair owed for %s = %t, want %t", child.Key, got, want)
		}
	}
	drainOlderBuildMarks := func() {
		t.Helper()
		if _, err := database.Pool.Exec(ctx, `delete from check_states_owed where issue_key = $1`, child.Key); err != nil {
			t.Fatalf("drain ordinary settlement marks: %v", err)
		}
	}

	settler.pass(ctx)
	publishedVersion(1)

	requireTaken(t, "approve the ungated child's Verification", f.approve(t, child.Key, parentApprovalOwnerToken,
		map[string]any{"verification_version": 1}), http.StatusCreated)
	f.requireReview(t, verification.Artifact.ID, 1)
	repairOwed(true)
	drainOlderBuildMarks()
	settler.pass(ctx)
	publishedVersion(1)
	repairOwed(false)

	draft := f.verification(t, child.Key, f.check("read", parentApprovalDraftCheck))
	if draft.Version.Number != 2 {
		t.Fatalf("draft version = %d, want 2", draft.Version.Number)
	}
	settler.pass(ctx)
	publishedVersion(1)

	other := asOfIssue(t, handler, map[string]any{"project": f.parent.Project, "title": "Own the reparented child"})
	requireTaken(t, "move the child to a different parent", dispatchRequest(t, handler, http.MethodPatch,
		"/api/v1/issues/"+child.Key, map[string]any{"parent": other.Key}, "alice"), http.StatusOK)
	drainOlderBuildMarks()
	settler.pass(ctx)
	publishedVersion(2)
	repairOwed(false)
}

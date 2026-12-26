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
	verification := f.verification(t, child.Key, checkStatesBlock("read", ciCheckOrdinary, parentApprovalReadCheck))
	writeHead(t, database, ciJobRepository, 70, eachHeadH1, "open", child.Key)

	served, _ := newSettlerServer(t, database)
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
	published := func(wantVersion int, wantState, wantReason string) {
		t.Helper()
		var version int
		var state, reason string
		if err := database.Pool.QueryRow(ctx, `select check_version, state, reason from check_states
			where issue_key = $1 and head_sha = $2 and check_block_id = 'read'`,
			child.Key, eachHeadH1).Scan(&version, &state, &reason); err != nil {
			t.Fatalf("read published check of %s at %s: %v", child.Key, eachHeadH1, err)
		}
		if version != wantVersion || state != wantState || reason != wantReason {
			t.Fatalf("published check for %s at %s = v%d %s %q, want v%d %s %q",
				child.Key, eachHeadH1, version, state, reason, wantVersion, wantState, wantReason)
		}
	}
	repairOwed := func(wantReview, wantParent bool) {
		t.Helper()
		var review, parent bool
		if err := database.Pool.QueryRow(ctx, `select basis_owed is not null, parent_verification_owed is not null
			from check_state_serials where issue_key = $1`, child.Key).Scan(&review, &parent); err != nil {
			t.Fatalf("read the repair flag for %s: %v", child.Key, err)
		}
		if review != wantReview || parent != wantParent {
			t.Fatalf("review and parent repairs owed for %s = (%t, %t), want (%t, %t)", child.Key, review, parent, wantReview, wantParent)
		}
	}
	drainOlderBuildMarks := func() {
		t.Helper()
		if _, err := database.Pool.Exec(ctx, `delete from check_states_owed where issue_key = $1`, child.Key); err != nil {
			t.Fatalf("drain ordinary settlement marks: %v", err)
		}
	}

	settler.pass(ctx)
	published(1, "no", "no_result")

	requireTaken(t, "approve the ungated child's Verification", f.approve(t, child.Key, parentApprovalOwnerToken,
		map[string]any{"verification_version": 1}), http.StatusCreated)
	f.requireReview(t, verification.Artifact.ID, 1)
	repairOwed(true, false)
	drainOlderBuildMarks()
	settler.pass(ctx)
	published(1, "no", "no_result")
	repairOwed(false, false)
	got := checkOf(t, readResults(t, handler, child.Key), "read")
	if got.Version != 1 || got.ApprovedVerificationVersion != 1 {
		t.Fatalf("the parent-only approval of %s was not present in the results: %+v", child.Key, got)
	}

	eachHeadResult(t, handler, child.Key, "read", "tester", "pass", eachHeadH1)
	settler.pass(ctx)
	published(1, "yes", "")

	draft := f.verification(t, child.Key, checkStatesBlock("read", ciCheckOrdinary, parentApprovalDraftCheck))
	if draft.Version.Number != 2 {
		t.Fatalf("draft version = %d, want 2", draft.Version.Number)
	}
	settler.pass(ctx)
	published(1, "yes", "")

	other := asOfIssue(t, handler, map[string]any{"project": f.parent.Project, "title": "Own the reparented child"})
	requireTaken(t, "move the child to a different parent", dispatchRequest(t, handler, http.MethodPatch,
		"/api/v1/issues/"+child.Key, map[string]any{"parent": other.Key}, "alice"), http.StatusOK)
	repairOwed(false, true)
	drainOlderBuildMarks()
	settler.pass(ctx)
	published(2, "no", "no_result")
	repairOwed(false, false)
	got = checkOf(t, readResults(t, handler, child.Key), "read")
	if got.Version != 2 || got.ApprovedVerificationVersion != 0 {
		t.Fatalf("the former parent's approval still covered the results of %s: %+v", child.Key, got)
	}
}

package api

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/reviewround"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// The commits a working copy stands on in turn in the rows below.
const (
	commitX = "1111111111111111111111111111111111111111"
	commitY = "2222222222222222222222222222222222222222"
	commitZ = "3333333333333333333333333333333333333333"
)

// phasesOf is every phases row of key as the record holds it now.
func phasesOf(t *testing.T, h *harness, key string) []record.PhaseRow {
	t.Helper()
	var rows []record.PhaseRow
	if err := store.Transact(context.Background(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		var err error
		rows, err = record.NewStore().Phases(ctx, tx, key)
		return err
	}); err != nil {
		t.Fatalf("read the phases rows of %s: %v", key, err)
	}
	return rows
}

// stepReported applies role's completion of its step of key through engine, as the route hands it
// on: with verdict, at commit ("" for none), with the handoff record handoff where role writes one,
// under the claim and at the entry the role's row names.
func stepReported(t *testing.T, h *harness, engine *workflow.Engine, key string, role claim.Role, verdict, commit, handoff string) {
	t.Helper()
	row := record.PhaseRowOf(phasesOf(t, h, key), role)
	fact := intake.HandoffComplete{Issue: key, Role: role, Claim: row.Claim, Generation: issueGeneration(t, h, key), Entry: row.Entry,
		Summary: "reported at " + commit, Verdict: verdict, Commit: commit}
	if handoff != "" {
		fact.HandoffRecord, fact.HandoffVersion = handoff, 1
	}
	result, err := intake.ApplyFact(context.Background(), h.store.Pool(), "api", fmt.Sprintf("%s-%s-%s", role, handoff, commit), fact, engine)
	if err != nil || result.Refusal != nil {
		t.Fatalf("the %s's completion of %s at %q = %+v, %v; want it taken", role, key, commit, result.Refusal, err)
	}
}

// moveBack posts c's request_backward_move of its issue to to, naming returnTo and commit where
// each is not zero, to the route a worker's and an architect's tool both post to.
func moveBack(h *harness, c liveClaim, to phase.Phase, returnTo int, commit string) *httptest.ResponseRecorder {
	h.t.Helper()
	req := PhaseBackwardRequest{GrantID: c.grant(h.t), Issue: c.issue, To: to, Reason: "the work misses a case"}
	if returnTo > 0 {
		req.ReturnTo = &returnTo
	}
	if commit != "" {
		req.Commit = &commit
	}
	return h.request(http.MethodPost, "/legion/v1/phase/backward", req, nil)
}

// taken fails the test unless answer is a 200.
func taken(t *testing.T, what string, answer *httptest.ResponseRecorder) {
	t.Helper()
	if answer.Code != http.StatusOK {
		t.Fatalf("%s = %d %s, want 200", what, answer.Code, answer.Body)
	}
}

// refusedChangingNothing fails the test unless answer is the 409 code, and key still stands in at
// with its phases rows as before held them.
func refusedChangingNothing(t *testing.T, h *harness, answer *httptest.ResponseRecorder, code, key string, at phase.Phase, before []record.PhaseRow) {
	t.Helper()
	if answer.Code != http.StatusConflict || !strings.Contains(answer.Body.String(), code) {
		t.Fatalf("the call = %d %s, want 409 %s", answer.Code, answer.Body, code)
	}
	if got := issuePhaseOf(t, h, key); got != at {
		t.Fatalf("%s after the refused call stands in %s, want %s", key, got, at)
	}
	if after := phasesOf(t, h, key); !reflect.DeepEqual(after, before) {
		t.Fatalf("the refused call changed the phases rows of %s:\nbefore %+v\nafter  %+v", key, before, after)
	}
}

// issuePhaseOf is the phase key stands in.
func issuePhaseOf(t *testing.T, h *harness, key string) phase.Phase {
	t.Helper()
	var at phase.Phase
	if err := h.store.Pool().QueryRow(context.Background(), `select phase from issues where key = $1`, key).Scan(&at); err != nil {
		t.Fatalf("read the phase of %s: %v", key, err)
	}
	return at
}

// namesReviewed fails the test unless task holds the line of the commit the step's run before
// read, ` Last reviewed commit: <commit>.`.
func namesReviewed(t *testing.T, whose, task, commit string) {
	t.Helper()
	if line := reviewround.CommitLabel + ": " + commit + "."; !strings.Contains(task, line) {
		t.Fatalf("the %s's task is %q, want it to hold %q", whose, task, line)
	}
}

// workerAt is a live claim of role on key that took the start its step's run queued.
func workerAt(t *testing.T, h *harness, key string, role claim.Role) liveClaim {
	t.Helper()
	worker := newLiveClaim(t, h, key, role)
	takeStart(t, h, worker.token, key, role)
	return worker
}

// plannerReportsThroughTheRoute is the planner's report of step 1 of key with no commit, posted to
// the completion route and taken: its task has a step of the type implementation, so the route
// takes a planner's report with no commit, as on main.
func plannerReportsThroughTheRoute(t *testing.T, h *harness, key string) {
	t.Helper()
	seedEntry(t, h, key, claim.RolePlanner, 1)
	planner := newLiveClaim(t, h, key, claim.RolePlanner)
	takeTask(t, h, planner.token, "outbox:77", "plan "+key, 1, 1)
	completion(t, h.complete(HandoffCompleteRequest{GrantID: planner.grant(t), Summary: "planned",
		HandoffID: planner.writeHandoff("plan", 1), HandoffVersion: 1}))
}

// A worker's own request_backward_move of a review step that ends by its verdict, posted to
// /legion/v1/phase/backward with its grant, records the commit it read as the step's reviewed
// commit, which its next run names: on `tester reviewer` with no pull request record, the
// reviewer's move records the commit the tester's report named, X, and after the tester reports Y
// the reviewer's next run names X. On `planner reviewer implementer` with no pull request record,
// where the planner's report names no commit (its task has a step of the type implementation), the
// reviewer's move naming no commit is refused 409 OWNER_COMMIT_REQUIRED and changes nothing, and
// naming X it is taken and the reviewer's next run names X. The fresh agent of acceptance on
// `tester acceptance`: as the reviewer of `tester reviewer`. And the fresh agent after a merge
// forward landed (round 53): on `implementer acceptance` with a pull request, the implementer
// reports X and the merge forward lands at Y; the agent's move naming no commit is 409
// OWNER_COMMIT_REQUIRED, naming X it is 409 HANDOFF_HEAD_MERGED_FORWARD and changes neither the
// task's place nor the reviewed commit, and naming Y it is taken, and the acceptance's next run
// names Y.
//
// The controls are p7-review-commit's: a backward move that records only an owner's review fails
// the `tester reviewer` and `tester acceptance` rows (their next run names no commit), and the
// fresh agent's direct move after a landing that records the nearest step's commit fails the
// landing's row (its next run names X), as does one that takes any commit named and records the
// landed head (the move naming X is taken).
func TestAReviewersMoveWithNoPullRequestRecordsTheCommitItRead(t *testing.T) {
	t.Parallel()
	const key = "LEGION-208"
	for _, tc := range []struct {
		name, steps string
		role        claim.Role
		at          phase.Phase
	}{
		{name: "tester reviewer: the reviewer's move", steps: "tester reviewer", role: claim.RoleReviewer, at: phase.Reviewing},
		{name: "tester acceptance: the fresh agent's move", steps: "tester acceptance", role: claim.RoleAcceptance, at: phase.Accepting},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h, engine, _ := workflowHarness(t)
			seedIssueAt(t, h, key, phase.Testing)
			seedOwnerPlan(t, h, key, tc.steps, stepAt(1))
			stepReported(t, h, engine, key, claim.RoleTester, "pass", commitX, "test-1")
			reviewer := workerAt(t, h, key, tc.role)
			taken(t, "the move back", moveBack(h, reviewer, phase.Testing, 0, ""))
			stepReported(t, h, engine, key, claim.RoleTester, "pass", commitY, "test-2")
			if got := issuePhaseOf(t, h, key); got != tc.at {
				t.Fatalf("%s after the tester's second pass stands in %s, want %s", key, got, tc.at)
			}
			_, next := queuedStart(t, h, key, tc.role)
			namesReviewed(t, string(tc.role), next.Task, commitX)
		})
	}

	t.Run("planner reviewer implementer: no step before holds a commit", func(t *testing.T) {
		t.Parallel()
		h, engine, _ := workflowHarness(t)
		seedIssueAt(t, h, key, phase.Planning)
		seedOwnerPlan(t, h, key, "planner reviewer implementer", stepAt(1))
		plannerReportsThroughTheRoute(t, h, key)
		reviewer := workerAt(t, h, key, claim.RoleReviewer)
		before := phasesOf(t, h, key)
		refusedChangingNothing(t, h, moveBack(h, reviewer, phase.Planning, 0, ""), "OWNER_COMMIT_REQUIRED", key, phase.Reviewing, before)
		taken(t, "the move back naming X", moveBack(h, reviewer, phase.Planning, 0, commitX))
		stepReported(t, h, engine, key, claim.RolePlanner, "", "", "plan-2")
		_, next := queuedStart(t, h, key, claim.RoleReviewer)
		namesReviewed(t, "reviewer", next.Task, commitX)
	})

	t.Run("implementer acceptance: the fresh agent's move after a landing", func(t *testing.T) {
		t.Parallel()
		h, engine, _ := workflowHarness(t)
		seedIssueAt(t, h, key, phase.Implementing)
		seedOwnerPlan(t, h, key, "implementer acceptance", stepAt(1))
		seedPullRequest(t, h, key, commitX)
		stepReported(t, h, engine, key, claim.RoleImplementer, "", commitX, "implement-1")
		agent := workerAt(t, h, key, claim.RoleAcceptance)
		landed := fmt.Sprintf(`{"head":%q,"base":"main","phase":"accepting","why":"required-check-not-green","askedAt":%q,"landed":%q}`,
			commitX, time.Now().UTC().Format(time.RFC3339), commitY)
		if _, err := h.store.Pool().Exec(context.Background(), `update pull_requests set head_sha = $2, merge_forward = $3::jsonb where issue = $1`,
			key, commitY, landed); err != nil {
			t.Fatalf("land the merge forward of %s at Y: %v", key, err)
		}
		before := phasesOf(t, h, key)
		refusedChangingNothing(t, h, moveBack(h, agent, phase.Implementing, 0, ""), "OWNER_COMMIT_REQUIRED", key, phase.Accepting, before)
		refusedChangingNothing(t, h, moveBack(h, agent, phase.Implementing, 0, commitX), "HANDOFF_HEAD_MERGED_FORWARD", key, phase.Accepting, before)
		taken(t, "the move back naming the landed head", moveBack(h, agent, phase.Implementing, 0, commitY))
		stepReported(t, h, engine, key, claim.RoleImplementer, "", commitY, "implement-2")
		_, next := queuedStart(t, h, key, claim.RoleAcceptance)
		namesReviewed(t, "fresh agent of acceptance", next.Task, commitY)
	})
}

// The owner's direct end of its review step names the commit it read where no step before its
// place holds one: on `planner acceptance:owner implementer` with no pull request record, where the
// planner's report names no commit, the owner's request_backward_move to planning with returnTo 1
// and no commit, posted to /legion/v1/phase/backward, is refused 409 OWNER_COMMIT_REQUIRED and
// changes nothing (the issue stays in accepting, its phases rows as before); naming X it is taken,
// and after the planner reports again the acceptance's next owner-step names X. On `acceptance:owner
// tester`, the sign_off posted to /legion/v1/signoff with no commit is refused the same way, and
// naming X it is taken and records X. The control is p7-review-commit's: a route that builds its
// fact without the request's commit, the backward route's and the sign-off route's alike, fails the
// rows naming X, each call then refused OWNER_COMMIT_REQUIRED.
func TestTheOwnersMoveTakesTheCommitTheCallerNames(t *testing.T) {
	t.Parallel()
	const key = "LEGION-208"
	t.Run("planner acceptance:owner implementer: request_backward_move", func(t *testing.T) {
		t.Parallel()
		h, engine, _ := workflowHarness(t)
		seedIssueAt(t, h, key, phase.Planning)
		seedOwnerPlan(t, h, key, "planner acceptance:owner implementer", stepAt(1))
		plannerReportsThroughTheRoute(t, h, key)
		if got := issuePhaseOf(t, h, key); got != phase.Accepting {
			t.Fatalf("%s after the planner's report stands in %s, want accepting", key, got)
		}
		owner := newLiveClaim(t, h, key, claim.RoleArchitect)
		before := phasesOf(t, h, key)
		refusedChangingNothing(t, h, moveBack(h, owner, phase.Planning, 1, ""), "OWNER_COMMIT_REQUIRED", key, phase.Accepting, before)
		taken(t, "the owner's move naming X", moveBack(h, owner, phase.Planning, 1, commitX))
		stepReported(t, h, engine, key, claim.RolePlanner, "", "", "plan-2")
		told := ownerStepsOf(t, h, key)
		if len(told) == 0 || told[len(told)-1].Role != claim.RoleAcceptance {
			t.Fatalf("the owner-steps of %s = %+v, want the acceptance's newest", key, told)
		}
		namesReviewed(t, "acceptance", told[len(told)-1].Reason, commitX)
	})

	t.Run("acceptance:owner tester: sign_off", func(t *testing.T) {
		t.Parallel()
		h, _, _ := workflowHarness(t)
		seedIssueAt(t, h, key, phase.Accepting)
		seedOwnerPlan(t, h, key, "acceptance:owner tester", stepAt(1))
		startRuns(t, h, key, taskStep("a", 1), 1)
		owner := newLiveClaim(t, h, key, claim.RoleArchitect)
		signOff := func(commit string) *httptest.ResponseRecorder {
			req := SignOffRequest{GrantID: owner.grant(t), Issue: key}
			if commit != "" {
				req.Commit = &commit
			}
			return h.request(http.MethodPost, "/legion/v1/signoff", req, nil)
		}
		before := phasesOf(t, h, key)
		refusedChangingNothing(t, h, signOff(""), "OWNER_COMMIT_REQUIRED", key, phase.Accepting, before)
		taken(t, "the sign_off naming X", signOff(commitX))
		if row := record.PhaseRowOf(phasesOf(t, h, key), claim.RoleAcceptance); row.ReviewedHead != commitX || row.HandoffCommit != commitX {
			t.Fatalf("the acceptance's row holds the reviewed commit %q and the commit %q, want X, %s, in both", row.ReviewedHead, row.HandoffCommit, commitX)
		}
	})
}

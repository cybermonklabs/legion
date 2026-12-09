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

const (
	commitX = "1111111111111111111111111111111111111111"
	commitY = "2222222222222222222222222222222222222222"
	commitZ = "3333333333333333333333333333333333333333"
)

func phasesOf(t *testing.T, h *harness, key string) []record.PhaseRow {
	t.Helper()
	var rows []record.PhaseRow
	if err := store.Transact(t.Context(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		var err error
		rows, err = record.NewStore().Phases(ctx, tx, key)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return rows
}

// Complete the actual open run, not the role's mutable phases row.
func stepReported(t *testing.T, h *harness, engine *workflow.Engine, key string, role claim.Role, verdict, commit, handoff string) {
	t.Helper()
	var run record.Run
	if err := store.Transact(t.Context(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		var found bool
		var err error
		run, found, err = record.NewStore().OpenRunOfRole(ctx, tx, key, role)
		if err == nil && !found {
			return fmt.Errorf("%s has no open run of %s", key, role)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	fact := intake.HandoffComplete{Issue: key, Task: run.Ref.Task().String(), Role: role,
		Claim: run.Claim, Generation: run.Ref.Generation(), Entry: run.Entry.Entry,
		Summary: "reported at " + commit, Verdict: verdict, Commit: commit}
	if handoff != "" {
		fact.HandoffRecord, fact.HandoffVersion = handoff, 1
	}
	result, err := intake.ApplyFact(t.Context(), h.store.Pool(), "api", fmt.Sprintf("%s-%s-%s", role, handoff, commit), fact, engine)
	if err != nil || result.Refusal != nil {
		t.Fatalf("%s completion = %+v, %v", role, result.Refusal, err)
	}
}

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

func taken(t *testing.T, what string, answer *httptest.ResponseRecorder) {
	t.Helper()
	if answer.Code != http.StatusOK {
		t.Fatalf("%s = %d %s, want 200", what, answer.Code, answer.Body)
	}
}

func refusedChangingNothing(t *testing.T, h *harness, answer *httptest.ResponseRecorder, code, key string, at phase.Phase, before []record.PhaseRow) {
	t.Helper()
	refused(t, answer, http.StatusConflict, code)
	if got := issuePhaseOf(t, h, key); got != at {
		t.Fatalf("phase = %s, want %s", got, at)
	}
	if after := phasesOf(t, h, key); !reflect.DeepEqual(after, before) {
		t.Fatalf("refusal changed rows:\nbefore %+v\nafter %+v", before, after)
	}
}

func namesReviewed(t *testing.T, whose, task, commit string) {
	t.Helper()
	if line := reviewround.CommitLabel + ": " + commit + "."; !strings.Contains(task, line) {
		t.Fatalf("%s task %q lacks %q", whose, task, line)
	}
}

func workerAt(t *testing.T, h *harness, key string, role claim.Role) liveClaim {
	t.Helper()
	worker := newLiveClaim(t, h, key, role)
	takeStart(t, h, worker.token, key, role)
	return worker
}

func plannerReportsThroughTheRoute(t *testing.T, h *harness, key string) {
	t.Helper()
	seedEntry(t, h, key, claim.RolePlanner, 1)
	planner := newLiveClaim(t, h, key, claim.RolePlanner)
	takeTask(t, h, planner.token, "outbox:77", "plan "+key, 1, 1)
	completion(t, h.complete(HandoffCompleteRequest{GrantID: planner.grant(t), Summary: "planned",
		HandoffID: planner.writeHandoff("plan", 1), HandoffVersion: 1}))
}

func TestAReviewersMoveWithNoPullRequestRecordsTheCommitItRead(t *testing.T) {
	t.Parallel()
	const key = "LEGION-208"
	for _, tc := range []struct {
		name, steps string
		role        claim.Role
		at          phase.Phase
	}{
		{"the reviewer", "tester reviewer", claim.RoleReviewer, phase.Reviewing},
		{"fresh acceptance", "tester acceptance", claim.RoleAcceptance, phase.Accepting},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h, engine, _ := workflowHarness(t)
			seedIssueAt(t, h, key, phase.Admitted)
			seedOwnerPlan(t, h, key, tc.steps, record.ReportedPlace(1))
			stepReported(t, h, engine, key, claim.RoleTester, "pass", commitX, "test-1")
			reviewer := workerAt(t, h, key, tc.role)
			taken(t, "move back", moveBack(h, reviewer, phase.Testing, 0, ""))
			stepReported(t, h, engine, key, claim.RoleTester, "pass", commitY, "test-2")
			if got := issuePhaseOf(t, h, key); got != tc.at {
				t.Fatalf("phase = %s, want %s", got, tc.at)
			}
			_, next := queuedStart(t, h, key, tc.role)
			namesReviewed(t, string(tc.role), next.Task, commitX)
		})
	}
	t.Run("no earlier step holds a commit", func(t *testing.T) {
		t.Parallel()
		h, engine, _ := workflowHarness(t)
		seedIssueAt(t, h, key, phase.Admitted)
		seedOwnerPlan(t, h, key, "planner reviewer implementer", record.ReportedPlace(1))
		plannerReportsThroughTheRoute(t, h, key)
		reviewer := workerAt(t, h, key, claim.RoleReviewer)
		before := phasesOf(t, h, key)
		refusedChangingNothing(t, h, moveBack(h, reviewer, phase.Planning, 0, ""), "OWNER_COMMIT_REQUIRED", key, phase.Reviewing, before)
		taken(t, "move naming X", moveBack(h, reviewer, phase.Planning, 0, commitX))
		stepReported(t, h, engine, key, claim.RolePlanner, "", "", "plan-2")
		_, next := queuedStart(t, h, key, claim.RoleReviewer)
		namesReviewed(t, "reviewer", next.Task, commitX)
	})
	t.Run("fresh acceptance after a landing", func(t *testing.T) {
		t.Parallel()
		h, engine, _ := workflowHarness(t)
		seedIssueAt(t, h, key, phase.Admitted)
		seedOwnerPlan(t, h, key, "implementer acceptance", record.ReportedPlace(1))
		seedPullRequest(t, h, key, commitX)
		stepReported(t, h, engine, key, claim.RoleImplementer, "", commitX, "implement-1")
		agent := workerAt(t, h, key, claim.RoleAcceptance)
		landed := fmt.Sprintf(`{"head":%q,"base":"main","phase":"accepting","why":"required-check-not-green","askedAt":%q,"landed":%q}`,
			commitX, time.Now().UTC().Format(time.RFC3339), commitY)
		if _, err := h.store.Pool().Exec(t.Context(), `update pull_requests set head_sha=$2, merge_forward=$3::jsonb where issue=$1`, key, commitY, landed); err != nil {
			t.Fatal(err)
		}
		before := phasesOf(t, h, key)
		refusedChangingNothing(t, h, moveBack(h, agent, phase.Implementing, 0, ""), "OWNER_COMMIT_REQUIRED", key, phase.Accepting, before)
		refusedChangingNothing(t, h, moveBack(h, agent, phase.Implementing, 0, commitX), "HANDOFF_HEAD_MERGED_FORWARD", key, phase.Accepting, before)
		taken(t, "move naming landed head", moveBack(h, agent, phase.Implementing, 0, commitY))
		stepReported(t, h, engine, key, claim.RoleImplementer, "", commitY, "implement-2")
		_, next := queuedStart(t, h, key, claim.RoleAcceptance)
		namesReviewed(t, "acceptance", next.Task, commitY)
	})
}

func TestTheOwnersMoveTakesTheCommitTheCallerNames(t *testing.T) {
	t.Parallel()
	const key = "LEGION-208"
	t.Run("request_backward_move", func(t *testing.T) {
		t.Parallel()
		h, engine, _ := workflowHarness(t)
		seedIssueAt(t, h, key, phase.Admitted)
		seedOwnerPlan(t, h, key, "planner acceptance:owner implementer", record.ReportedPlace(1))
		plannerReportsThroughTheRoute(t, h, key)
		if got := issuePhaseOf(t, h, key); got != phase.Accepting {
			t.Fatalf("phase = %s, want accepting", got)
		}
		owner := newLiveClaim(t, h, key, claim.RoleArchitect)
		before := phasesOf(t, h, key)
		refusedChangingNothing(t, h, moveBack(h, owner, phase.Planning, 1, ""), "OWNER_COMMIT_REQUIRED", key, phase.Accepting, before)
		taken(t, "owner move naming X", moveBack(h, owner, phase.Planning, 1, commitX))
		stepReported(t, h, engine, key, claim.RolePlanner, "", "", "plan-2")
		told := ownerStepsOf(t, h, key)
		if len(told) == 0 || told[len(told)-1].Role != claim.RoleAcceptance {
			t.Fatalf("acceptance notices = %+v", told)
		}
		namesReviewed(t, "acceptance", told[len(told)-1].Reason, commitX)
	})
	t.Run("sign_off", func(t *testing.T) {
		t.Parallel()
		h, _, _ := workflowHarness(t)
		seedIssueAt(t, h, key, phase.Admitted)
		seedOwnerPlan(t, h, key, "acceptance:owner tester", record.ReportedPlace(1))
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
		taken(t, "sign-off naming X", signOff(commitX))
		if row, _ := record.StepRowOf(phasesOf(t, h, key), claim.RoleAcceptance, "a", 1); row.ReviewedHead != commitX || row.HandoffCommit != commitX {
			t.Fatalf("acceptance row = %+v, want X in reviewed head and handoff commit", row)
		}
	})
}

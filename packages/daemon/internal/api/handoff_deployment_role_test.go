package api

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// checkerDeployment is Legion's own roles of a step and checker, a role of the deployment of the
// type testing.
func checkerDeployment() plan.Deployment {
	roles := plan.BuiltinRoles()
	roles["checker"] = plan.RoleDef{Name: "checker", Type: plan.TypeTesting}
	return plan.Deployment{Roles: roles}
}

// A deployment role completes its step with pass or fail, a commit and no handoff record.
// A keyed claim is judged by its stored run's role, not the role its grant currently names:
// a tester or reviewer claim can report a checker run, but a checker claim's reviewer run
// still cannot report a verdict. Every refusal happens before a fact is recorded.
func TestADeploymentRoleReportsWithAVerdictAndACommit(t *testing.T) {
	t.Parallel()
	const key = "LEGION-208"
	one, zero := 1, 0
	for _, tc := range []struct {
		name      string
		role      claim.Role
		claimRole claim.Role
		req       HandoffCompleteRequest
		status    int
		code      string
	}{
		{name: "pass with a commit", role: "checker", claimRole: "checker",
			req: HandoffCompleteRequest{Verdict: "pass", Commit: headSHA}, status: http.StatusOK},
		{name: "fail with a commit", role: "checker", claimRole: "checker",
			req: HandoffCompleteRequest{Verdict: "fail", Commit: headSHA}, status: http.StatusOK},
		{name: "fail naming returnTo 1", role: "checker", claimRole: "checker",
			req: HandoffCompleteRequest{Verdict: "fail", Commit: headSHA, ReturnTo: &one}, status: http.StatusOK},
		{name: "no verdict", role: "checker", claimRole: "checker",
			req: HandoffCompleteRequest{Commit: headSHA}, status: http.StatusBadRequest,
			code: "STEP_VERDICT_REQUIRED"},
		{name: "pending verdict", role: "checker", claimRole: "checker",
			req: HandoffCompleteRequest{Verdict: "pending", Commit: headSHA}, status: http.StatusBadRequest,
			code: "STEP_VERDICT_REQUIRED"},
		{name: "no commit", role: "checker", claimRole: "checker",
			req: HandoffCompleteRequest{Verdict: "pass"}, status: http.StatusBadRequest,
			code: "MISSING_FIELD"},
		{name: "a handoff record", role: "checker", claimRole: "checker",
			req:    HandoffCompleteRequest{Verdict: "pass", Commit: headSHA, HandoffID: "record-1", HandoffVersion: 1},
			status: http.StatusConflict, code: "HANDOFF_RECORD_MISMATCH"},
		{name: "pass naming returnTo", role: "checker", claimRole: "checker",
			req: HandoffCompleteRequest{Verdict: "pass", Commit: headSHA, ReturnTo: &one}, status: http.StatusBadRequest,
			code: "RETURN_TO_NEEDS_FAIL"},
		{name: "fail naming returnTo 0", role: "checker", claimRole: "checker",
			req: HandoffCompleteRequest{Verdict: "fail", Commit: headSHA, ReturnTo: &zero}, status: http.StatusBadRequest,
			code: "INVALID_RETURN_TO"},
		{name: "a builtin reviewer's verdict", role: claim.RoleReviewer, claimRole: claim.RoleReviewer,
			req: HandoffCompleteRequest{Verdict: "pass", Commit: headSHA}, status: http.StatusBadRequest,
			code: "VERDICT_ROLE_FORBIDDEN"},
		{name: "a tester claim's checker pass", role: "checker", claimRole: claim.RoleTester,
			req: HandoffCompleteRequest{Verdict: "pass", Commit: headSHA}, status: http.StatusOK},
		{name: "a reviewer claim's checker fail", role: "checker", claimRole: claim.RoleReviewer,
			req: HandoffCompleteRequest{Verdict: "fail", Commit: headSHA, ReturnTo: &one}, status: http.StatusOK},
		{name: "a tester claim's checker still needs a commit", role: "checker", claimRole: claim.RoleTester,
			req: HandoffCompleteRequest{Verdict: "pass"}, status: http.StatusBadRequest,
			code: "MISSING_FIELD"},
		{name: "a reviewer claim's checker still needs a verdict", role: "checker", claimRole: claim.RoleReviewer,
			req: HandoffCompleteRequest{Commit: headSHA}, status: http.StatusBadRequest,
			code: "STEP_VERDICT_REQUIRED"},
		{name: "a checker claim's reviewer cannot report a verdict", role: claim.RoleReviewer, claimRole: "checker",
			req: HandoffCompleteRequest{Verdict: "pass", Commit: headSHA}, status: http.StatusBadRequest,
			code: "VERDICT_ROLE_FORBIDDEN"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h, facts := newHandoffHarnessWith(t, newHandoffGitHub(t), nil, nil, func(options *Options) {
				options.Deployment = checkerDeployment()
			})
			seedIssueAt(t, h, key, phase.Admitted)
			worker := newLiveClaim(t, h, key, tc.claimRole)
			at, typ := phase.Step, plan.TypeTesting
			if tc.role == claim.RoleReviewer {
				at, typ = phase.Reviewing, plan.TypeReview
			}
			step := record.PlanStep{Issue: key, Generation: 1, Task: "a", Position: 2,
				Role: string(tc.role), Type: typ, Agent: claim.Agent(tc.claimRole)}
			if tc.claimRole != tc.role {
				step.AgentKey = "k"
			}
			ctx, records := context.Background(), record.NewStore()
			started := time.Date(2026, 11, 17, 6, 0, 0, 0, time.UTC)
			if err := store.Transact(ctx, h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
				version := record.PlanVersion{Issue: key, Generation: 1, Version: 1, ArtifactID: "plan-" + key,
					Source: record.PlanSourceOwner, GivenBy: "owner", GivenAt: started}
				task := record.PlanTask{Issue: key, Generation: 1, Task: "a", PlanVersion: 1,
					BlockText: "Build the widget.", State: record.TaskWaiting}
				steps := []record.PlanStep{
					{Issue: key, Generation: 1, Task: "a", Position: 1, Role: "implementer", Type: plan.TypeImplementation, Agent: "implementer"},
					step,
				}
				if err := records.PutPlan(ctx, tx, version, []record.PlanTask{task}, steps); err != nil {
					return err
				}
				id := storedTaskID(t, tx, records, key, 1, "a")
				if _, err := records.AssignTaskBranch(ctx, tx, id); err != nil {
					return err
				}
				place := record.TaskPlace{Kind: record.PlaceStep, Position: 2}
				if err := records.MoveTask(ctx, tx, id, place, record.TaskRunning); err != nil {
					return err
				}
				if _, err := records.StartRun(ctx, tx, id, place, record.RunStart{
					Claim: worker.token, StartedAt: started, Entry: record.RunEntry{Entry: 1, Task: "Work task a."},
					Record: func(ref record.StepRef) record.StepRecord {
						return record.StepRecord{ID: workflow.StepID(key, 1, ref.Place(), ref.Starts()), Task: "a", Step: 2,
							Kind: record.PlaceStep, Role: string(tc.role), Type: string(typ), Agent: string(worker.token),
							Generation: 1, StartedAt: &started}
					},
				}); err != nil {
					return err
				}
				return records.PutPhase(ctx, tx, record.PhaseRow{Issue: key, Role: tc.role, Claim: worker.token,
					StepTask: "a", StepPlace: 2})
			}); err != nil {
				t.Fatalf("seed the %s run under the %s claim: %v", tc.role, tc.claimRole, err)
			}
			seedIssueAt(t, h, key, at)
			worker.worksTask(t, supervise.RequestDeliver{ID: "outbox:step-entry-1", Task: "Work task a.",
				Phase: at, Generation: 1, Entry: 1, Role: tc.role, PlanTask: "a"})
			if current := h.stored(worker.token).Role; current != tc.claimRole {
				t.Fatalf("the claim's current role = %s, want %s: the case's premise", current, tc.claimRole)
			}
			req := tc.req
			req.GrantID, req.Summary = worker.grant(t), "reported the step"

			answer := h.complete(req)

			if tc.status != http.StatusOK {
				refused(t, answer, tc.status, tc.code)
				if got := facts.recorded(); len(got) != 0 {
					t.Fatalf("a refused completion recorded %#v, want nothing", got)
				}
				return
			}
			completion(t, answer)
			if got := facts.recorded(); len(got) != 1 {
				t.Fatalf("the completion recorded %#v, want one fact", got)
			}
			taken := lastCompletion(t, facts)
			returnTo := 0
			if req.ReturnTo != nil {
				returnTo = *req.ReturnTo
			}
			if taken.Issue != key || taken.Claim != worker.token || taken.Role != tc.role ||
				taken.Generation != 1 || taken.Task != "a" || taken.Entry != 1 ||
				taken.Verdict != req.Verdict || taken.Commit != headSHA || taken.ReturnTo != returnTo ||
				taken.HandoffRecord != "" || taken.HandoffVersion != 0 {
				t.Fatalf("the completion = %+v, want the stored %s run's verdict, commit and returnTo %d with no handoff record",
					taken, tc.role, returnTo)
			}
		})
	}
}

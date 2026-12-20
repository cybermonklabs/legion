package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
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

// seedCheckerStep writes the plan before the issue is seeded at step, because today's default
// line has no custom role and cannot stand in that phase.
func seedCheckerStep(t *testing.T, h *harness, key string) {
	t.Helper()
	err := store.Transact(context.Background(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		records := record.NewStore()
		v := record.PlanVersion{Issue: key, Generation: 1, Version: 2, ArtifactID: "plan-artifact", Source: record.PlanSourceOwner,
			GivenBy: "legion-legion-" + claim.Token(key) + "-architect"}
		task := record.PlanTask{Issue: key, Generation: 1, Task: "a", PlanVersion: 2, BlockText: "Build the widget.", State: record.TaskWaiting}
		steps := []record.PlanStep{
			{Issue: key, Generation: 1, Task: "a", Position: 1, Role: "implementer", Type: plan.TypeImplementation},
			{Issue: key, Generation: 1, Task: "a", Position: 2, Role: "checker", Type: plan.TypeTesting},
		}
		return records.PutPlan(ctx, tx, v, []record.PlanTask{task}, record.NameAgents(nil, nil, nil, steps))
	})
	if err != nil {
		t.Fatalf("seed the checker's step of %s: %v", key, err)
	}
}

// assertFailureText holds recorder to one refusal of status, code and sentence.
func assertFailureText(t *testing.T, recorder *httptest.ResponseRecorder, status int, code, text string) {
	t.Helper()
	if recorder.Code != status {
		t.Fatalf("status = %d, want %d; body %s", recorder.Code, status, recorder.Body)
	}
	var failure Failure
	if err := json.Unmarshal(recorder.Body.Bytes(), &failure); err != nil {
		t.Fatalf("decode %s: %v", recorder.Body, err)
	}
	if failure.Code != code || failure.Error != text {
		t.Fatalf("refusal = %s %q, want %s %q", failure.Code, failure.Error, code, text)
	}
}

// A role the deployment defines reports its step with the verdict pass or fail and a commit, and
// carries no handoff report: the checker at step with pass and a commit is taken, as one
// HandoffComplete; with no verdict it is refused STEP_VERDICT_REQUIRED, with no commit
// MISSING_FIELD, and with a report HANDOFF_REPORT_UNEXPECTED; with fail and returnTo 1 it is
// taken. Of Legion's roles, the reviewer reports a verdict too (contract entry reviewer-verdict):
// its pass with its review report is taken, as one HandoffComplete with that verdict, and its
// pending is refused VERDICT_ROLE_FORBIDDEN, as the implementer's verdict is.
func TestADeploymentRoleReportsWithAVerdictAndACommit(t *testing.T) {
	const key = "LEGION-208"
	const forbidden = "only a tester, a reviewer, a role of the deployment or a role of the issue's plan reports a verdict, pass or fail"
	one := 1
	for _, tc := range []struct {
		name string
		role claim.Role
		req  HandoffCompleteRequest
		// report is the phase word of the handoff report the completion carries, "" for none.
		report string
		status int
		code   string
		text   string
	}{
		{name: "pass with a commit", role: "checker", req: HandoffCompleteRequest{Summary: "checked", Verdict: "pass", Commit: headSHA}, status: http.StatusOK},
		{name: "no verdict", role: "checker", req: HandoffCompleteRequest{Summary: "checked", Commit: headSHA}, status: http.StatusBadRequest,
			code: "STEP_VERDICT_REQUIRED", text: "a step of the role checker reports the verdict pass or fail; nothing was recorded"},
		{name: "no commit", role: "checker", req: HandoffCompleteRequest{Summary: "checked", Verdict: "pass"}, status: http.StatusBadRequest,
			code: "MISSING_FIELD", text: "commit is required"},
		{name: "a report", role: "checker", req: HandoffCompleteRequest{Summary: "checked", Verdict: "pass", Commit: headSHA, Report: `{"note":"checked"}`},
			status: http.StatusBadRequest, code: "HANDOFF_REPORT_UNEXPECTED",
			text: "the checker's completion of phase step of LEGION-208 carries a report, and only the completion of a phase that ends with a handoff record, by the role that writes it, carries one; send it again without report; nothing was recorded"},
		{name: "fail naming returnTo 1", role: "checker", req: HandoffCompleteRequest{Summary: "a gap", Verdict: "fail", Commit: headSHA, ReturnTo: &one}, status: http.StatusOK},
		{name: "a reviewer's pass with its report", role: claim.RoleReviewer, report: "review",
			req: HandoffCompleteRequest{Summary: "looked", Verdict: "pass", Commit: headSHA}, status: http.StatusOK},
		{name: "a reviewer's pending", role: claim.RoleReviewer, req: HandoffCompleteRequest{Summary: "looked", Verdict: "pending", Commit: headSHA},
			status: http.StatusBadRequest, code: "VERDICT_ROLE_FORBIDDEN", text: forbidden},
		{name: "an implementer's verdict", role: claim.RoleImplementer, req: HandoffCompleteRequest{Summary: "built", Verdict: "pass", Commit: headSHA},
			status: http.StatusBadRequest, code: "VERDICT_ROLE_FORBIDDEN", text: forbidden},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, _, facts := newWorkflowHarness(t, workflow.Config{Project: testProject, Repositories: testRepositories,
				Steps: config.DesignGateRootIssues.Steps(), Deployment: checkerDeployment()})
			if claim.IsDeploymentRole(tc.role) {
				seedCheckerStep(t, h, key)
				seedIssueAt(t, h, key, phase.Step)
			} else {
				seedIssueAt(t, h, key, phase.Reviewing)
			}
			seedPullRequest(t, h, key, headSHA)
			seedEntry(t, h, key, tc.role, 1)
			worker := newLiveClaim(t, h, key, tc.role)
			takeTask(t, h, worker.token, "outbox:77", "check "+key, 1, 1)
			req := tc.req
			req.GrantID = worker.grant(t)
			if tc.report != "" {
				req.Report = worker.report(tc.report, 1)
			}

			answer := h.complete(req)

			if tc.status != http.StatusOK {
				assertFailureText(t, answer, tc.status, tc.code, tc.text)
				if got := recordedCompletions(t, h, tc.role); got != 0 {
					t.Fatalf("a refused completion left %d %s completions recorded, want none", got, tc.role)
				}
				return
			}
			completion(t, answer)
			var taken []intake.HandoffComplete
			for _, fact := range facts.recorded() {
				if completed, ok := fact.(intake.HandoffComplete); ok && completed.Role == tc.role {
					taken = append(taken, completed)
				}
			}
			if len(taken) != 1 || taken[0].Verdict != tc.req.Verdict || taken[0].Commit != headSHA {
				t.Fatalf("the %s's completions = %+v, want the one, with its verdict and commit", tc.role, taken)
			}
		})
	}
}

// An unread step task backs a completion only for the role at that task's current place.
// A second custom role cannot complete the checker's step merely because both run as step.
func TestAHeldStepTaskBacksOnlyTheRunningStepsRole(t *testing.T) {
	const key = "LEGION-208"
	deployment := checkerDeployment()
	deployment.Roles["critic"] = plan.RoleDef{Name: "critic", Type: plan.TypeReview}
	for _, tc := range []struct {
		role  claim.Role
		taken bool
	}{{"checker", true}, {"critic", false}} {
		t.Run(string(tc.role), func(t *testing.T) {
			h, _, facts := newWorkflowHarness(t, workflow.Config{Project: testProject, Repositories: testRepositories,
				Steps: config.DesignGateRootIssues.Steps(), Deployment: deployment})
			seedCheckerStep(t, h, key)
			seedIssueAt(t, h, key, phase.Step)
			seedPullRequest(t, h, key, headSHA)
			seedEntry(t, h, key, "checker", 1)
			worker := untaskedClaim(t, h, key, tc.role)
			holdingTask(t, h, worker, supervise.RequestDeliver{Task: "the step of " + key, ID: "outbox:77", Generation: 1, Phase: phase.Step, Entry: 1})

			answer := h.complete(HandoffCompleteRequest{GrantID: worker.grant(t), Summary: "checked", Verdict: "pass", Commit: headSHA})

			if tc.taken {
				completion(t, answer)
				if taken := lastCompletion(t, facts); taken.Role != tc.role || taken.Generation != 1 || taken.Entry != 1 {
					t.Fatalf("the completion = %+v, want the checker's, of the held task's generation 1 and entry 1", taken)
				}
				return
			}
			message := refused(t, answer, http.StatusConflict, "HANDOFF_NO_RUN")
			if want := "step 2 of task \"a\" of LEGION-208 is the checker's, not this claim's critic"; !strings.Contains(message, want) {
				t.Fatalf("the refusal = %q, want it to say %q", message, want)
			}
			if got := recordedCompletions(t, h, tc.role); got != 0 {
				t.Fatalf("the refused completion left %d %s completions recorded, want none", got, tc.role)
			}
		})
	}
}

// A keyed implementer claim can run a custom step. Its completion follows the stored run's
// custom role for every configured type: commit and pass/fail verdict, with no handoff record.
func TestAKeyedClaimReportsTheStoredCustomRoleRegardlessOfItsType(t *testing.T) {
	const key = "LEGION-208"
	for _, kind := range []plan.Type{plan.TypeTesting, plan.TypeReview, plan.TypeImplementation} {
		t.Run(string(kind), func(t *testing.T) {
			h, _, facts := newEntryHarness(t)
			if err := store.Transact(h.ctx, h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
				v := record.PlanVersion{Issue: key, Generation: 1, Version: 1, ArtifactID: "plan-artifact", Source: record.PlanSourceOwner, GivenBy: "owner"}
				task := record.PlanTask{Issue: key, Generation: 1, Task: "a", PlanVersion: 1, BlockText: "Build the widget.", State: record.TaskWaiting}
				steps := []record.PlanStep{
					{Issue: key, Generation: 1, Task: "a", Position: 1, Role: "implementer", Type: plan.TypeImplementation, AgentKey: "work", Agent: "implementer"},
					{Issue: key, Generation: 1, Task: "a", Position: 2, Role: "checker", Type: kind, AgentKey: "work", Agent: "implementer"},
				}
				return record.NewStore().PutPlan(ctx, tx, v, []record.PlanTask{task}, steps)
			}); err != nil {
				t.Fatalf("seed the keyed custom step: %v", err)
			}
			seedIssueAt(t, h, key, phase.Step)
			seedEntry(t, h, key, "checker", 2)
			worker := newLiveClaim(t, h, key, claim.RoleImplementer)
			run := entryRunOf(t, h, key, "checker")
			if err := store.Transact(h.ctx, h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
				records := record.NewStore()
				if _, _, err := records.EndRun(ctx, tx, run.Ref, ""); err != nil {
					return err
				}
				_, err := records.StartRun(ctx, tx, run.Ref.Task(), run.Ref.Place().TaskPlace(), record.RunStart{
					Claim: worker.token, StartedAt: run.StartedAt.Add(time.Microsecond), Entry: run.Entry,
					Record: func(ref record.StepRef) record.StepRecord {
						kept := run.Kept
						kept.ID = workflow.StepID(key, ref.Generation(), ref.Place(), ref.Starts())
						kept.Agent = string(worker.token)
						return kept
					},
				})
				return err
			}); err != nil {
				t.Fatalf("start the custom run under the keyed claim: %v", err)
			}
			worker.worksTask(t, supervise.RequestDeliver{ID: "outbox:checker-entry-2", Task: "Check the widget.",
				Phase: phase.Step, Generation: 1, Entry: 2, Role: "checker", PlanTask: "a"})

			for _, tc := range []struct {
				req    HandoffCompleteRequest
				status int
				code   string
			}{
				{HandoffCompleteRequest{Summary: "checked", Commit: headSHA}, http.StatusBadRequest, "STEP_VERDICT_REQUIRED"},
				{HandoffCompleteRequest{Summary: "checked", Verdict: "pass"}, http.StatusBadRequest, "MISSING_FIELD"},
				{HandoffCompleteRequest{Summary: "checked", Commit: headSHA, Verdict: "pass", Report: `{"note":"checked"}`}, http.StatusBadRequest, "HANDOFF_REPORT_UNEXPECTED"},
			} {
				req := tc.req
				req.GrantID = worker.grant(t)
				refused(t, h.complete(req), tc.status, tc.code)
			}
			if got := recordedCompletions(t, h, claim.RoleImplementer); got != 0 {
				t.Fatalf("refused custom completions left %d recorded under the implementer claim's key, want none", got)
			}

			completion(t, h.complete(HandoffCompleteRequest{GrantID: worker.grant(t), Summary: "checked", Commit: headSHA, Verdict: "pass"}))
			taken := lastCompletion(t, facts)
			if taken.Role != "checker" || taken.Claim != worker.token || taken.Task != "a" || taken.Entry != 2 ||
				taken.Commit != headSHA || taken.Verdict != "pass" || taken.HandoffRecord != "" {
				t.Fatalf("the implementer claim's custom completion = %+v, want checker's task a entry 2 with commit and verdict and no record", taken)
			}
		})
	}
}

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

// A keyed claim is judged by its stored run's role, not the role its grant currently names.
// Every refusal happens before a fact is recorded.
func TestADeploymentRoleReportsWithTheStoredRunsRole(t *testing.T) {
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
// names no handoff record: the checker at step with pass and a commit is taken, as one
// HandoffComplete; with no verdict it is refused STEP_VERDICT_REQUIRED, with no commit
// MISSING_FIELD, and with a handoff record HANDOFF_RECORD_MISMATCH; with fail and returnTo 1 it is
// taken. A verdict of one of Legion's roles but the tester is refused VERDICT_ROLE_FORBIDDEN.
func TestADeploymentRoleReportsWithAVerdictAndACommit(t *testing.T) {
	const key = "LEGION-208"
	one := 1
	for _, tc := range []struct {
		name   string
		role   claim.Role
		req    HandoffCompleteRequest
		status int
		code   string
		text   string
	}{
		{name: "pass with a commit", role: "checker", req: HandoffCompleteRequest{Summary: "checked", Verdict: "pass", Commit: headSHA}, status: http.StatusOK},
		{name: "no verdict", role: "checker", req: HandoffCompleteRequest{Summary: "checked", Commit: headSHA}, status: http.StatusBadRequest,
			code: "STEP_VERDICT_REQUIRED", text: "a step of the role checker reports the verdict pass or fail; nothing was recorded"},
		{name: "no commit", role: "checker", req: HandoffCompleteRequest{Summary: "checked", Verdict: "pass"}, status: http.StatusBadRequest,
			code: "MISSING_FIELD", text: "commit is required"},
		{name: "a handoff record", role: "checker", req: HandoffCompleteRequest{Summary: "checked", Verdict: "pass", Commit: headSHA, HandoffID: "record-1", HandoffVersion: 1},
			status: http.StatusConflict, code: "HANDOFF_RECORD_MISMATCH",
			text: "phase step of LEGION-208 ends with no handoff record, and this completion names one: complete without handoffId and handoffVersion; this completion changed nothing"},
		{name: "fail naming returnTo 1", role: "checker", req: HandoffCompleteRequest{Summary: "a gap", Verdict: "fail", Commit: headSHA, ReturnTo: &one}, status: http.StatusOK},
		{name: "a reviewer's verdict", role: claim.RoleReviewer, req: HandoffCompleteRequest{Summary: "looked", Verdict: "pass", Commit: headSHA},
			status: http.StatusBadRequest, code: "VERDICT_ROLE_FORBIDDEN", text: "only a tester or a role of the deployment reports a verdict"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, _, facts := newWorkflowHarness(t, workflow.Config{Project: testProject, Repositories: testRepositories,
				Steps: config.DesignGateRootIssues.Steps(), ReviewRoundCap: 3, Deployment: checkerDeployment()})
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

			answer := h.complete(req)

			if tc.status != http.StatusOK {
				assertFailureText(t, answer, tc.status, tc.code, tc.text)
				if got := facts.recorded(); len(got) != 0 {
					t.Fatalf("a refused completion recorded %#v, want nothing", got)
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
				Steps: config.DesignGateRootIssues.Steps(), ReviewRoundCap: 3, Deployment: deployment})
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
			if got := facts.recorded(); len(got) != 0 {
				t.Fatalf("the refused completion recorded %#v, want nothing", got)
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
			h, facts := newHandoffHarness(t, newHandoffGitHub(t), nil, nil)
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
				{HandoffCompleteRequest{Summary: "checked", Commit: headSHA, Verdict: "pass", HandoffID: "record-1", HandoffVersion: 1}, http.StatusConflict, "HANDOFF_RECORD_MISMATCH"},
			} {
				req := tc.req
				req.GrantID = worker.grant(t)
				refused(t, h.complete(req), tc.status, tc.code)
			}
			if got := facts.recorded(); len(got) != 0 {
				t.Fatalf("refused custom completions recorded %#v, want nothing", got)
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

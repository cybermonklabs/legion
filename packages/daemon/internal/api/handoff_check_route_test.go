package api

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/credential"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

func newWorkflowHarness(t *testing.T, cfg workflow.Config) (*harness, *workflow.Engine, *factRecorder) {
	t.Helper()
	return newWorkflowHarnessWith(t, cfg, nil)
}

func newWorkflowHarnessWith(t *testing.T, cfg workflow.Config, with func(*Options)) (*harness, *workflow.Engine, *factRecorder) {
	t.Helper()
	h := newHarness(t)
	h.handoffs = &statusRecorder{}
	github := newHandoffGitHub(t)
	facts := &factRecorder{}
	records := record.NewStore()
	engine := workflow.New(records, cfg, slog.New(slog.NewTextHandler(io.Discard, nil)), workflowtest.Core)
	h.completions = workflowCompletions(h, records, engine)
	options := Options{
		Steps:      cfg.Steps,
		Supervisor: h.supervisor, BootTokens: h.tokens, Project: testProject, OperatorToken: testOperatorToken,
		Controller: h.store, Grants: credential.New(nil), Pool: h.store.Pool(), Record: records,
		Handlers: []intake.Handler{engine, facts}, Completions: h.completions, Dispatch: h.handoffs, Deployment: cfg.Deployment,
		Acceptance: engine, ClaimTasks: engine,
		Tokens: handoffTokens{}, GitHubAPI: github.url, Log: slog.New(slog.NewTextHandler(h.serverLog, nil)),
	}
	if with != nil {
		with(&options)
	}
	h.handler = NewServer("127.0.0.1", 8437, options).Handler
	return h, engine, facts
}

func (c liveClaim) worksTask(t *testing.T, deliver supervise.RequestDeliver) *supervise.Machine {
	t.Helper()
	machine, ok := c.h.supervisor.Machine(c.token)
	if !ok {
		t.Fatalf("no machine for %s", c.token)
	}
	ctx := context.Background()
	if machine.Claim().State == supervise.StateWorking {
		if err := machine.Handle(ctx, supervise.StreamTurnEnd{Claim: c.token}); err != nil {
			t.Fatalf("end the turn of %s: %v", c.token, err)
		}
	}
	deliver.Claim = c.token
	if err := machine.Handle(ctx, deliver); err != nil {
		t.Fatalf("deliver %s to %s: %v", deliver.ID, c.token, err)
	}
	if err := machine.Handle(ctx, supervise.StreamTurnStart{Claim: c.token, DeliveryID: deliver.ID}); err != nil {
		t.Fatalf("start the turn of %s on %s: %v", deliver.ID, c.token, err)
	}
	return machine
}

func (c liveClaim) worksLook(t *testing.T, look int, openedAt time.Time) {
	t.Helper()
	var lookID string
	if err := store.Transact(context.Background(), c.h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		check, err := record.NewStore().ProductionCheckAt(ctx, tx, c.issue, openedAt)
		if check != nil && check.Looks == look && check.OpenedAt.Equal(openedAt) {
			lookID = check.CurrentLookID()
		}
		return err
	}); err != nil {
		t.Fatalf("read the production check of %s: %v", c.issue, err)
	}
	machine := c.worksTask(t, supervise.RequestDeliver{Task: "Production check of " + c.issue + ".",
		ID: fmt.Sprintf("outbox:look:%s:%d:%d", c.token, openedAt.UnixMicro(), look), Generation: issueGeneration(t, c.h, c.issue),
		CheckLook: supervise.CheckLook{Look: look, OpenedAt: openedAt}, LookID: lookID})
	if got := machine.Claim().ServingCheck(); got.Look != look {
		t.Fatalf("the claim serves look %+v, want look %d of the check opened %s", got, look, openedAt)
	}
}

func newCheckLookClaim(t *testing.T, h *harness, key string, role claim.Role, look int) liveClaim {
	t.Helper()
	c := newLiveClaim(t, h, key, role)
	c.worksLook(t, look, checkOpenedAt)
	return c
}

func taskTurnBeforeClose(t *testing.T, issue, root string, role claim.Role, configure ...func(*Options)) (*harness, *factRecorder, liveClaim, *supervise.Machine) {
	t.Helper()
	ctx := t.Context()
	const task, attempt, brief = "work", "0888d1f0-7f77-4cd5-aad7-b6fcc04f1a10", "Finish the selected task."
	board := &taskRegistrationDispatch{
		statusRecorder: &statusRecorder{
			documents: map[string]string{planDoc: issue},
			approvals: map[string]dispatch.Approval{planDoc: {LatestVersion: 1, Slug: "plan-md"}},
			plans:     make(map[string]dispatch.DocumentVersion),
		},
		snapshot: dispatch.WorkflowSnapshot{Issue: issue},
	}
	board.givePlan(planDoc, 1, dispatch.DocumentBlock{
		ID: task, BlockID: issue + "/plan-md#work@1", Type: plan.TaskBlockType, Text: brief,
		Attributes: map[string]string{"role": string(role), "agent": string(role)},
	})
	h, _, facts := newWorkflowHarnessWith(t, workflow.Config{Project: testProject, Repositories: testRepositories,
		Deployment: plan.Deployment{Roles: plan.BuiltinRoles()}, Clock: func() time.Time { return checkOpenedAt.Add(time.Hour) },
	}, func(options *Options) {
		options.Dispatch = board
		for _, change := range configure {
			change(options)
		}
	})
	seedIssueAt(t, h, root, phase.Admitted)
	if issue != root {
		seedMember(t, h, issue, root)
	}
	architect := newLiveClaim(t, h, root, claim.RoleArchitect)
	if given := registerPlan(h, architect.grant(t), issue, planDoc, 1); given.Code != http.StatusOK {
		t.Fatalf("select the task of %s: %d %s", issue, given.Code, given.Body)
	}
	selected := board.snapshot.Plan
	if selected == nil || len(selected.Tasks) != 1 || selected.Tasks[0].ID != task ||
		selected.Tasks[0].Role != string(role) || selected.Tasks[0].Agent != string(role) {
		t.Fatalf("selected plan = %+v, want %s task %s on its conventional agent key %s", selected, role, task, role)
	}
	token, boot := h.launchIn(root, issue, role)
	session := "ses_" + string(role) + "_" + issue
	worker := liveClaim{h: h, token: token, session: session, secret: h.registered(boot, session).Secret, tree: root, issue: issue}
	machine := machineOf(t, worker)
	generation := machine.Claim().Generation
	if err := machine.Handle(ctx, supervise.RequestReady{Claim: token, Generation: generation, Session: session}); err != nil {
		t.Fatalf("ready the task worker: %v", err)
	}
	take, err := h.store.ReserveTaskTake(ctx, issue, task, 1)
	if err != nil {
		t.Fatal(err)
	}
	if err := h.store.RecordTaskTake(ctx, take, attempt); err != nil {
		t.Fatal(err)
	}
	launch, err := h.store.ReserveTaskLaunch(ctx, claim.TaskLaunch{Issue: issue, Task: task, Attempt: attempt, Launch: 1}, take.TeamRun, token)
	if err != nil {
		t.Fatal(err)
	}
	if err := h.store.RecordTaskSession(ctx, launch, session); err != nil {
		t.Fatal(err)
	}
	if err := h.store.BindTaskProcess(ctx, launch, generation); err != nil {
		t.Fatal(err)
	}
	if err := machine.Handle(ctx, supervise.RequestDeliver{Claim: token, ID: launch.BindingID, Task: brief, PlanTask: task,
		TaskLaunch: &launch.TaskLaunch, TaskLaunchProof: launch.TaskLaunchProof}); err != nil {
		t.Fatal(err)
	}
	if err := machine.Handle(ctx, supervise.StreamTurnStart{Claim: token, DeliveryID: launch.BindingID}); err != nil {
		t.Fatal(err)
	}
	if pending := machine.Claim().Pending; pending == nil || pending.TaskLaunch == nil ||
		*pending.TaskLaunch != launch.TaskLaunch || pending.ConfirmedAt.IsZero() {
		t.Fatalf("worker holds %+v, want the confirmed task launch %+v", pending, launch.TaskLaunch)
	}
	if held, err := store.TaskDeliveryHeld(ctx, h.store.Pool(), launch.TaskLaunch, launch.TaskLaunchProof, token, generation, session); err != nil || !held {
		t.Fatalf("read task custody: held %t, %v", held, err)
	}
	setIssue(t, h, issue, func(row *record.Issue) {
		row.Phase, row.Status, row.DispatchStatus = phase.Done, "done", "done"
	})
	if closed := readIssue(t, h, issue); closed == nil || closed.Phase != phase.Done || closed.DispatchStatus != "done" {
		t.Fatalf("the issue behind the task turn = %+v, want the observed close of %s", closed, issue)
	}
	return h, facts, worker, machine
}

func mergedCloseBehindATestingTurn(t *testing.T, configure ...func(*Options)) (*harness, *factRecorder, liveClaim, *supervise.Machine) {
	t.Helper()
	const issue, root = "LEGION-209", "LEGION-208"
	const merge = "a1b2c3d4e5f6a7b8c9d0a1b2c3d4e5f6a7b8c9d0"
	h, facts, tester, machine := taskTurnBeforeClose(t, issue, root, claim.RoleTester, configure...)
	rows := record.NewStore()
	if err := store.Transact(t.Context(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		if err := rows.PutPullRequest(ctx, tx, record.PullRequest{State: record.PullRequestMerged, Issue: issue, Repo: "acme/widgets",
			Number: 42, Branch: "legion/LEGION-209", HeadSHA: headSHA, MergeSHA: merge, Failing: []string{}}); err != nil {
			return err
		}
		return rows.PutProductionCheck(ctx, tx, record.ProductionCheck{Issue: issue, Project: testProject, Tree: root, Repo: "acme/widgets",
			Number: 42, MergeSHA: merge, Role: claim.RoleTester, OpenedAt: checkOpenedAt, BoundAt: checkOpenedAt.Add(48 * time.Hour),
			Looks: 1, LookOpen: true, LookWakeAt: &checkOpenedAt, Generation: 1,
			LookID: checkLookID, LookIDLook: 1, LookIDOpenedAt: checkOpenedAt})
	}); err != nil {
		t.Fatalf("write the merge and production check: %v", err)
	}
	opened := recordedCheck(t, h, issue)
	if !opened.Open() || opened.Role != claim.RoleTester || opened.Looks != 1 || !opened.LookOpen {
		t.Fatalf("the check after the merged close = %+v, want the tester's open look 1", opened)
	}
	return h, facts, tester, machine
}

func theCheckIsUntouched(t *testing.T, h *harness, facts *factRecorder) {
	t.Helper()
	for _, fact := range facts.recorded() {
		if report, isReport := fact.(intake.CheckReport); isReport {
			t.Fatalf("the testing verdict reached the workflow as %#v, want no report on production: nobody looked at it", report)
		}
	}
	if got := stagedHandoffs(t, h, "LEGION-209"); len(got) != 0 {
		t.Fatalf("ordinary task verdict staged reports %+v, want none", got)
	}
	if got := checkEvents(t, h, "LEGION-209"); got != 0 {
		t.Fatalf("processed check events = %d, want none", got)
	}
	after := recordedCheck(t, h, "LEGION-209")
	if !after.Open() || after.Looks != 1 || !after.LookOpen || after.Outcome != "" {
		t.Fatalf("the check after the testing verdict = %+v, want it still open at look 1 with the look open", after)
	}
}

func stagedHandoffs(t *testing.T, h *harness, issue string) []store.StagedTaskWorkflowReport {
	t.Helper()
	got, err := store.ReadTaskWorkflowReports(t.Context(), h.store.Pool(), issue)
	if err != nil {
		t.Fatalf("read the staged reports of %s: %v", issue, err)
	}
	return got
}

func namesTheRuleAndNoLookID(t *testing.T, h *harness, key, message string) {
	t.Helper()
	for _, want := range []string{"checkOpenedAt", "recorded nothing", intake.LookIDRule} {
		if !strings.Contains(message, want) {
			t.Fatalf("the refusal is %q, want it to say %q", message, want)
		}
	}
	if strings.Contains(message, "read_record") || strings.Contains(message, "works no look") {
		t.Fatalf("the refusal is %q, want no read_record and no \"works no look\": the look's task gives a report its values", message)
	}
	if id := recordedCheck(t, h, key).LookID; id == "" || strings.Contains(message, id) {
		t.Fatalf("the refusal is %q, and the check's look id is %q: want a look id that the answer does not hold", message, id)
	}
}

func retireClosedTaskDelivery(t *testing.T, worker liveClaim, machine *supervise.Machine) {
	t.Helper()
	ctx := t.Context()
	pending := machine.Claim().Pending
	if pending == nil || pending.TaskLaunch == nil || pending.ConfirmedAt.IsZero() {
		t.Fatalf("retire the closed issue's delivery: want its confirmed task launch, got %+v", pending)
	}
	if err := machine.Handle(ctx, supervise.StreamTurnEnd{Claim: worker.token}); err != nil {
		t.Fatalf("end the closed issue's task turn: %v", err)
	}
	if err := machine.DropTaskDelivery(ctx, *pending.TaskLaunch); err != nil {
		t.Fatalf("retire the closed issue's task delivery: %v", err)
	}
	if got := machine.Claim().Pending; got != nil {
		t.Fatalf("the machine still holds %+v after retiring %s", got, pending.ID)
	}
}

func TestATestingVerdictAfterTheMergedCloseIsNoReportOnTheProductionCheck(t *testing.T) {
	t.Parallel()
	h, facts, tester, machine := mergedCloseBehindATestingTurn(t)
	if p := machine.Claim().Pending; p == nil || p.ConfirmedAt.IsZero() || p.TaskLaunch == nil || p.TaskLaunch.Issue != tester.issue {
		t.Fatalf("the tester's delivery after the close = %+v, want the confirmed task attempt", p)
	}
	if look := machine.Claim().ServingCheck(); look.Look != 0 {
		t.Fatalf("the tester serves check look %+v, want none: its live assignment is the testing task's", look)
	}

	refused(t, h.complete(HandoffCompleteRequest{GrantID: tester.grant(t), Summary: "tests pass", Verdict: "pass",
		Report: tester.report("test", 1)}), http.StatusConflict, "HANDOFF_NO_RUN")
	theCheckIsUntouched(t, h, facts)
	retireClosedTaskDelivery(t, tester, machine)

	tester.worksLook(t, 1, checkOpenedAt)
	completion(t, completeCheck(h, HandoffCompleteRequest{GrantID: tester.grant(t), Summary: "verified in production", Verdict: "pass",
		LookID: checkLookID}, checkOpenedAt))
	got := lastCheckReport(t, facts)
	want := intake.CheckReport{Issue: tester.issue, Claim: tester.token, Look: 1, OpenedAt: checkOpenedAt,
		Verdict: "pass", Summary: "verified in production"}
	if !sameCheckReport(got, want) {
		t.Fatalf("the confirmed production look persisted report %+v, want %+v", got, want)
	}
	if checked := recordedCheck(t, h, tester.issue); checked.Open() || checked.Outcome != record.CheckRecorded || checkEvents(t, h, tester.issue) != 1 {
		t.Fatalf("after the named report, check = %+v, want one recorded pass", checked)
	}
}

func TestATestingVerdictBehindAnUnreadLooksTaskIsNoReportOnTheProductionCheck(t *testing.T) {
	t.Parallel()
	h, facts, tester, machine := mergedCloseBehindATestingTurn(t)
	ctx := context.Background()
	retireClosedTaskDelivery(t, tester, machine)
	opened := recordedCheck(t, h, "LEGION-209")
	look := supervise.CheckLook{Look: 1, OpenedAt: opened.OpenedAt}
	id := "outbox:look:1"
	if err := machine.Handle(ctx, supervise.RequestDeliver{Claim: tester.token, Task: "Production check of LEGION-209.", ID: id,
		Generation: 1, CheckLook: look, LookID: opened.CurrentLookID()}); err != nil {
		t.Fatalf("deliver look 1 to the tester: %v", err)
	}
	if err := machine.Handle(ctx, supervise.PromptAcked{Claim: tester.token, Generation: machine.Claim().Generation, DeliveryID: id}); err != nil {
		t.Fatalf("acknowledge the look's prompt: %v", err)
	}
	c := machine.Claim()
	if p := c.Pending; p == nil || p.DeliveredAt.IsZero() || !p.ConfirmedAt.IsZero() || p.CheckLook != look {
		t.Fatalf("the tester's delivery is %+v, want look 1's task read and unconfirmed", p)
	}
	if c.ServingCheckLook != (supervise.CheckLook{}) {
		t.Fatalf("the tester has a confirmed look recorded before its turn: %+v", c.ServingCheckLook)
	}

	message := refused(t, completeCheck(h, HandoffCompleteRequest{GrantID: tester.grant(t), Summary: "tests pass", Verdict: "pass",
		Report: tester.report("test", 1)}, opened.OpenedAt), http.StatusBadRequest, "CHECK_LOOK_ID_REQUIRED")
	if strings.Contains(message, opened.CurrentLookID()) {
		t.Fatalf("the refusal exposed an unread look's ID: %q", message)
	}
	theCheckIsUntouched(t, h, facts)
}

func TestACompletionOfADoneIssueFromASessionWorkingNoRetroOrLookIsRefused(t *testing.T) {
	t.Parallel()
	retroReport := retroReportBy("")
	for _, tc := range []struct {
		name         string
		check, retro bool
		role         claim.Role
		req          HandoffCompleteRequest
		refusal      string
		wants        []string
	}{
		{name: "the plugin's done branch, which sends no commit", check: true, role: claim.RoleImplementer,
			req: HandoffCompleteRequest{Summary: "production carries it", Verdict: "pass"}, refusal: "HANDOFF_NO_RUN"},
		{name: "a task completion at its commit", check: true, role: claim.RoleImplementer,
			req: HandoffCompleteRequest{Summary: "merged", Commit: headSHA}, refusal: "HANDOFF_NO_RUN"},
		{name: "a retro's report from a claim that is not the retro's agent", retro: true, role: claim.RoleTester,
			req: retroReport, refusal: "CHECK_LOOK_NOT_SERVED",
			wants: []string{"LEGION-208 is done", "recorded nothing", "retro", "implementer"}},
		{name: "a look's report where the retro after the close is open", retro: true, role: claim.RoleTester,
			req: HandoffCompleteRequest{Summary: "production carries it", Verdict: "pass"}, refusal: "HANDOFF_NO_RUN"},
		{name: "a look's report where the check and the retro after the close are both open", check: true, retro: true, role: claim.RoleReviewer,
			req: HandoffCompleteRequest{Summary: "production carries it", Verdict: "pass"}, refusal: "HANDOFF_NO_RUN"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, facts := newHandoffHarness(t, newHandoffGitHub(t), nil, nil)
			seedIssueAt(t, h, "LEGION-208", phase.Done)
			if tc.check {
				seedCheck(t, h, "LEGION-208", claim.RoleTester, false, false)
			}
			if tc.retro {
				agent, err := claim.NewToken(testProject, "LEGION-208", claim.RoleImplementer)
				if err != nil {
					t.Fatal(err)
				}
				seedRetroAfterClose(t, h, "LEGION-208", agent, 0)
			}
			session := newLiveClaim(t, h, "LEGION-208", tc.role)
			req := tc.req
			req.GrantID = session.grant(t)

			message := refused(t, h.complete(req), http.StatusConflict, tc.refusal)
			for _, want := range tc.wants {
				if !strings.Contains(message, want) {
					t.Fatalf("the refusal is %q, want it to say %q", message, want)
				}
			}
			if tc.check && strings.Contains(message, checkLookID) {
				t.Fatalf("an unbound attempt exposed the production check's look ID: %q", message)
			}
			if got := facts.recorded(); len(got) != 0 {
				t.Fatalf("facts = %#v, want none: the refusal is written before any fact is applied", got)
			}
			if got := checkEvents(t, h, "LEGION-208"); got != 0 {
				t.Fatalf("processed check events = %d, want none", got)
			}
			if got := stagedHandoffs(t, h, "LEGION-208"); len(got) != 0 {
				t.Fatalf("refused request staged %+v, want none", got)
			}
		})
	}

	t.Run("a retro cannot replace the running task after close", func(t *testing.T) {
		h, facts, implementer, machine := closedBehindAnImplementingTurn(t)
		ctx := context.Background()
		retroID := "outbox:retro-after-close"
		key := implementer.issue
		generation := seedRetroAfterClose(t, h, key, implementer.token, 0)
		delivery := supervise.RequestDeliver{Claim: implementer.token, Task: retroTaskOf(key), ID: retroID,
			Generation: generation, RetroRun: supervise.RetroRun(generation)}
		if err := machine.Handle(ctx, delivery); !errors.Is(err, supervise.ErrDeliveryPending) {
			t.Fatalf("a retro offered during the task's turn = %v, want the current exact delivery to remain held", err)
		}
		if c := machine.Claim(); c.Pending == nil || c.Pending.TaskLaunch == nil || c.ServingRetro() != 0 || c.State != supervise.StateWorking {
			t.Fatalf("the retro offer changed the task turn or installed a retro: %+v", c.Pending)
		}

		refused(t, h.complete(HandoffCompleteRequest{GrantID: implementer.grant(t), Summary: "implemented", Commit: headSHA,
			Report: implementer.report("implement", 1)}), http.StatusConflict, "HANDOFF_NO_RUN")
		if got := facts.recorded(); len(got) != 0 {
			t.Fatalf("the unbound task reached the workflow: %#v", got)
		}
		if got := stagedHandoffs(t, h, key); len(got) != 0 {
			t.Fatalf("the unbound task staged reports: %+v", got)
		}

		retireClosedTaskDelivery(t, implementer, machine)
		if err := machine.Handle(ctx, delivery); err != nil {
			t.Fatalf("deliver the retro after the old turn and delivery ended: %v", err)
		}
		if err := machine.Handle(ctx, supervise.StreamTurnStart{Claim: implementer.token, DeliveryID: retroID}); err != nil {
			t.Fatalf("start the retro's turn: %v", err)
		}
		if got := machine.Claim().ServingRetro(); got != supervise.RetroRun(generation) {
			t.Fatalf("the implementer's retro turn serves run %d, want %d", got, generation)
		}
		completion(t, h.complete(retroReportBy(implementer.grant(t))))
		want := ratedReport(key, implementer.token, generation)
		if got := facts.recorded(); !oneRetroReport(got, want) {
			t.Fatalf("facts after the retro's own turn = %#v, want the one report %#v", got, want)
		}
	})
}

func closedBehindAnImplementingTurn(t *testing.T) (*harness, *factRecorder, liveClaim, *supervise.Machine) {
	t.Helper()
	const issue = "LEGION-208"
	return taskTurnBeforeClose(t, issue, issue, claim.RoleImplementer)
}

func TestACompletionOfADoneIssueWithNoOpenProductionCheckIsRefused(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		check func(t *testing.T, h *harness)
	}{
		{name: "a production check that opened and has since closed", check: func(t *testing.T, h *harness) {
			seedCheck(t, h, "LEGION-208", claim.RoleTester, true, false)
		}},
		{name: "an issue that never had a production check", check: nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, facts := newHandoffHarness(t, newHandoffGitHub(t), nil, nil)
			seedIssueAt(t, h, "LEGION-208", phase.Done)
			if tc.check != nil {
				tc.check(t, h)
			}
			implementer := newLiveClaim(t, h, "LEGION-208", claim.RoleImplementer)

			message := refused(t, completeCheck(h, HandoffCompleteRequest{GrantID: implementer.grant(t),
				Summary: "production carries it", Verdict: "pass", LookID: checkLookID}, checkOpenedAt), http.StatusConflict, "CHECK_NOT_OPEN")
			for _, want := range []string{"no open production check", checkOpenedAt.Format(time.RFC3339Nano), "changed nothing"} {
				if !strings.Contains(message, want) {
					t.Fatalf("the refusal is %q, want it to say %q", message, want)
				}
			}
			if strings.Contains(message, checkLookID) {
				t.Fatalf("the refusal exposed a look ID: %q", message)
			}
			if got := facts.recorded(); len(got) != 0 {
				t.Fatalf("facts = %#v, want none: the refusal is written before any fact is applied", got)
			}
			if got := checkEvents(t, h, "LEGION-208"); got != 0 {
				t.Fatalf("processed check events = %d, want none", got)
			}
		})
	}
}

func TestAPhaseCompletionNamingAWakeIsRefused(t *testing.T) {
	t.Parallel()
	h, facts := newHandoffHarness(t, newHandoffGitHub(t), nil, nil)
	seedIssueAt(t, h, "LEGION-208", phase.Testing)
	tester := newLiveClaim(t, h, "LEGION-208", claim.RoleTester)
	const attempt = "a3ffefbd-c3f7-472b-b55c-cfd4ce851174"
	generation := seedImportedHandoffClaim(t, h, tester, claim.RoleTester, attempt)

	handoff := tester.report("test", 1)
	message := refused(t, h.complete(HandoffCompleteRequest{GrantID: tester.grant(t), Summary: "tests pass", Verdict: "pass",
		Report: handoff, WakeAt: &checkWakeAt}), http.StatusBadRequest, "CHECK_WAKE_UNEXPECTED")
	if !strings.Contains(message, "wakeAt") || !strings.Contains(message, "pending report") || !strings.Contains(message, "nothing was recorded") {
		t.Fatalf("the refusal is %q, want it to name the field, say a wake belongs to a check's pending report, and say nothing was recorded", message)
	}
	if got := facts.recorded(); len(got) != 0 {
		t.Fatalf("facts = %#v, want none: the refusal is written before the fact is applied", got)
	}
	if got := stagedHandoffs(t, h, tester.issue); len(got) != 0 {
		t.Fatalf("the invalid wake staged reports %+v, want none", got)
	}
	completion(t, h.complete(HandoffCompleteRequest{GrantID: tester.grant(t), Summary: "tests pass", Verdict: "pass",
		Report: handoff}))
	got := stagedHandoffs(t, h, tester.issue)
	if len(got) != 1 || got[0].Attempt != attempt || got[0].Launch != generation || got[0].Session != tester.session ||
		got[0].Facts.Summary != "tests pass" || got[0].Facts.Verdict != "pass" || got[0].Facts.Body != handoff {
		t.Fatalf("corrected old tester report staged %+v, want the original imported attempt and evidence", got)
	}
	if recorded := facts.recorded(); len(recorded) != 0 {
		t.Fatalf("corrected report reached the positional workflow: %+v", recorded)
	}
}

func TestACheckReportCarriesTheLookItsIDNamesNotTheLookTheClaimServes(t *testing.T) {
	t.Parallel()
	h, facts := newHandoffHarness(t, newHandoffGitHub(t), nil, nil)
	seedIssueAt(t, h, "LEGION-208", phase.Done)
	seedCheck(t, h, "LEGION-208", claim.RoleImplementer, false, false)
	implementer := newCheckLookClaim(t, h, "LEGION-208", claim.RoleImplementer, 1)

	completion(t, h.complete(HandoffCompleteRequest{GrantID: implementer.grant(t), Summary: "looked", Verdict: "pass", CheckOpenedAt: &checkOpenedAt, LookID: checkLookID}))
	want := intake.CheckReport{Issue: "LEGION-208", Claim: implementer.token, Look: 2, OpenedAt: checkOpenedAt, Verdict: "pass", Summary: "looked"}
	if got := lastCheckReport(t, facts); !sameCheckReport(got, want) {
		t.Fatalf("check report = %+v, want %+v: the record is at look 2, which the report's look id names, and this worker's turn is on look 1", got, want)
	}
}

func TestACheckReportOfAReplacedChecksLookIsRefused(t *testing.T) {
	t.Parallel()
	h, facts := newHandoffHarness(t, newHandoffGitHub(t), nil, nil)
	seedIssueAt(t, h, "LEGION-208", phase.Done)
	seedCheck(t, h, "LEGION-208", claim.RoleImplementer, false, false)
	implementer := newLiveClaim(t, h, "LEGION-208", claim.RoleImplementer)
	opened := checkOpenedAt.Add(-24 * time.Hour)
	implementer.worksLook(t, 2, opened)

	const replacedLookID = "REPLACEDCHECKLOOKTWOABCDEF"
	message := refused(t, h.complete(HandoffCompleteRequest{GrantID: implementer.grant(t), Summary: "looked", Verdict: "pass", CheckOpenedAt: &opened, LookID: replacedLookID}),
		http.StatusConflict, "CHECK_NOT_OPEN")
	for _, want := range []string{opened.UTC().Format(time.RFC3339Nano), intake.AnotherCheckOpen(2)} {
		if !strings.Contains(message, want) {
			t.Fatalf("the refusal is %q, want it to say %q", message, want)
		}
	}
	for _, id := range []string{replacedLookID, checkLookID} {
		if strings.Contains(message, id) {
			t.Fatalf("the refusal is %q, which holds the look id %q", message, id)
		}
	}
	if got := facts.recorded(); len(got) != 0 {
		t.Fatalf("facts = %#v, want none", got)
	}
}

func TestAReportOfTheFirstOfTwoOpenChecksClosesTheFirst(t *testing.T) {
	t.Parallel()
	h, _, _ := newWorkflowHarness(t, workflow.Config{Project: testProject, Repositories: testRepositories,
		Steps: config.DesignGateRootIssues.Steps(), ProductionCheckRole: claim.RoleImplementer, ProductionCheckBound: 336 * time.Hour,
		Clock: func() time.Time { return checkOpenedAt.Add(2 * time.Hour) }})
	const issue = "LEGION-208"
	seedIssueAt(t, h, issue, phase.Done)
	first, second := checkOpenedAt, checkOpenedAt.Add(time.Hour)
	lookIDs := [...]string{"FIRSTCHECKLOOKIDABCDEFGHIJ", "SECONDCHECKLOOKIDABCDEFGHI"}
	if err := store.Transact(t.Context(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		for i, opened := range []time.Time{first, second} {
			if err := record.NewStore().PutProductionCheck(t.Context(), tx, record.ProductionCheck{
				Issue: issue, Project: testProject, Tree: issue, Repo: "acme/widgets", Number: 42 + i, Role: claim.RoleImplementer,
				OpenedAt: opened, BoundAt: opened.Add(336 * time.Hour), Looks: 1, LookOpen: true, LookWakeAt: &opened, Generation: 1,
				LookID: lookIDs[i], LookIDLook: 1, LookIDOpenedAt: opened,
			}); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	implementer := newLiveClaim(t, h, issue, claim.RoleImplementer)
	implementer.worksLook(t, 1, first)
	completion(t, completeCheck(h, HandoffCompleteRequest{GrantID: implementer.grant(t), Summary: "driven in production", Verdict: "pass", LookID: lookIDs[0]}, first))
	if err := store.Transact(t.Context(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		checks, err := record.NewStore().ProductionChecksOf(t.Context(), tx, issue, 1)
		if err != nil {
			return err
		}
		if len(checks) != 2 || !checks[0].OpenedAt.Equal(first) || checks[0].Open() || checks[0].Outcome != record.CheckRecorded ||
			!checks[1].OpenedAt.Equal(second) || !checks[1].Open() || !checks[1].LookOpen {
			t.Fatalf("checks after the first pass = %+v, want the first recorded and the second still open at look 1", checks)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

package api

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/config"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/plan"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow/workflowtest"
)

const retryIssue = "LEGION-209"

func retryHarness(t *testing.T) (*harness, *factRecorder) {
	t.Helper()
	h := newHarness(t)
	return h, serveRetries(t, h, "LEGION-208")
}

func serveRetries(t *testing.T, h *harness, root string) *factRecorder {
	t.Helper()
	facts := &factRecorder{}
	steps := config.DesignGateRootIssues.Steps()
	engine := workflow.New(record.NewStore(), workflow.Config{Project: testProject, Repositories: testRepositories, Steps: steps},
		slog.New(slog.NewTextHandler(io.Discard, nil)), workflowtest.Core)
	h.handler = NewServer("127.0.0.1", 8437, Options{
		Steps: steps, Supervisor: h.supervisor, BootTokens: h.tokens, Project: testProject, OperatorToken: testOperatorToken,
		Controller: h.store, Pool: h.store.Pool(), Record: record.NewStore(), Releaser: h.runtime, Trees: h.store,
		Handlers: []intake.Handler{engine, facts},
	}).Handler
	h.recordIssue(record.Issue{Key: root, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: root,
		Project: testProject, Title: root, Phase: phase.Planning, Generation: 1, Status: "in_progress", Rank: "U"})
	return facts
}

type retryWorker struct {
	task  string
	role  claim.Role
	agent claim.Agent
	place int
	entry int64
	token claim.Token
}

func (w retryWorker) step() record.TaskPlace {
	return record.TaskPlace{Kind: record.PlaceStep, Position: w.place}
}

func runningRetryTasks(t *testing.T, sameRole bool) (*harness, *factRecorder, retryWorker, retryWorker) {
	t.Helper()
	h, facts, a, b := liveRetryTasks(t, sameRole)
	at := readIssue(t, h, retryIssue).Phase
	for _, w := range []retryWorker{a, b} {
		if got := h.operator(http.MethodPost, "/legion/v1/operator/claims/"+string(w.token)+"/stop", nil); got.Code != http.StatusOK {
			t.Fatalf("retire %s = %d: %s", w.token, got.Code, got.Body)
		}
		if got := h.stored(w.token); got.State != supervise.StateQueued {
			t.Fatalf("%s is %s, want queued", w.token, got.State)
		}
		retryRun(t, h, w)
	}
	if issue := readIssue(t, h, retryIssue); issue == nil || issue.Phase != at || issue.Hold != nil {
		t.Fatalf("issue = %+v, want the running display phase %s without a hold", issue, at)
	}
	if starts := retryStarts(t, h); len(starts) != 0 {
		t.Fatalf("fixture already queued starts: %+v", starts)
	}
	return h, facts, a, b
}

func liveRetryTasks(t *testing.T, sameRole bool) (*harness, *factRecorder, retryWorker, retryWorker) {
	t.Helper()
	h, facts := retryHarness(t)
	const root = "LEGION-208"
	a := retryWorker{task: "a", role: claim.RoleImplementer, agent: "implementer", place: 1, entry: 7}
	b := retryWorker{task: "b", role: claim.RoleReviewer, agent: "reviewer", place: 2, entry: 11}
	at := phase.Implementing
	if sameRole {
		a.role, a.agent, a.place, at = claim.RoleReviewer, "reviewer-2", 2, phase.Reviewing
	}
	for _, w := range []*retryWorker{&a, &b} {
		var err error
		w.token, err = claim.AgentToken(testProject, retryIssue, w.agent)
		if err != nil {
			t.Fatal(err)
		}
		h.launchAs(root, retryIssue, w.role, w.token)
		h.ready(w.token, "ses_"+string(w.agent), 1)
	}

	now := time.Now().UTC()
	v := record.PlanVersion{Issue: retryIssue, Generation: 1, Version: 1, ArtifactID: "plan-" + retryIssue,
		Source: record.PlanSourceOwner, GivenBy: "owner", GivenAt: now}
	steps := []record.PlanStep{
		{Issue: retryIssue, Generation: 1, Task: "a", Position: 1, Role: "implementer", Type: plan.TypeImplementation, Agent: "implementer"},
		{Issue: retryIssue, Generation: 1, Task: "b", Position: 1, Role: "implementer", Type: plan.TypeImplementation, Agent: "implementer-2"},
		{Issue: retryIssue, Generation: 1, Task: "b", Position: 2, Role: "reviewer", Type: plan.TypeReview, Agent: b.agent},
		{Issue: retryIssue, Generation: 1, Task: "c", Position: 1, Role: "implementer", Type: plan.TypeImplementation, Agent: "implementer-3"},
	}
	if sameRole {
		steps = append(steps, record.PlanStep{Issue: retryIssue, Generation: 1, Task: "a", Position: 2, Role: "reviewer", Type: plan.TypeReview, Agent: a.agent})
	}
	records := record.NewStore()
	if err := store.Transact(h.ctx, h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		if err := records.PutPlan(ctx, tx, v, []record.PlanTask{
			{Issue: retryIssue, Generation: 1, Task: "a", PlanVersion: 1, BlockText: "Task a.", State: record.TaskWaiting},
			{Issue: retryIssue, Generation: 1, Task: "b", PlanVersion: 1, BlockText: "Task b.", State: record.TaskWaiting},
			{Issue: retryIssue, Generation: 1, Task: "c", PlanVersion: 1, BlockText: "Task c.", Needs: []string{"a", "b"}, State: record.TaskWaiting},
		}, steps); err != nil {
			return err
		}
		for _, w := range []retryWorker{a, b} {
			task := storedTaskID(t, tx, records, retryIssue, 1, w.task)
			if err := records.MoveTask(ctx, tx, task, w.step(), record.TaskRunning); err != nil {
				return err
			}
			text := "Continue task " + w.task + "."
			if _, err := records.StartRun(ctx, tx, task, w.step(), record.RunStart{Claim: w.token, StartedAt: now,
				Entry: record.RunEntry{Entry: w.entry, Task: text, Given: text},
				Record: func(ref record.StepRef) record.StepRecord {
					return record.StepRecord{ID: workflow.StepID(retryIssue, 1, ref.Place(), ref.Starts()), Task: w.task, Step: w.place,
						Kind: record.PlaceStep, Role: string(w.role), Agent: string(w.token), Generation: 1, StartedAt: &now}
				},
			}); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("store the running task entries: %v", err)
	}
	parent := root
	h.recordIssue(record.Issue{Key: retryIssue, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: root,
		Parent: &parent, Project: testProject, Title: retryIssue, Phase: at, Generation: 1, Status: "in_progress", Rank: "V"})
	slotOf(t, h, retryIssue)
	return h, facts, a, b
}

func TestAFreshSessionOfARunningAgentLaunchesOneAgentAndRestartsItsPhaseInIt(t *testing.T) {
	t.Parallel()
	h, facts, _, worker := liveRetryTasks(t, false)
	if got := h.stored(worker.token); got.State == supervise.StateQueued || got.Locator == nil {
		t.Fatalf("%s is %s with process %+v before the fresh session, want it running", worker.token, got.State, got.Locator)
	}
	spawns := len(h.runtime.CallsOf("Spawn"))
	got := h.request(http.MethodPost, "/legion/v1/claims/fresh-session", ClaimRequest{
		GrantID: controllerGrant(t, h).GrantID, Issue: retryIssue, Role: string(worker.role), Claim: string(worker.token),
	}, nil)
	if got.Code != http.StatusOK && got.Code != http.StatusAccepted {
		t.Fatalf("fresh session = %d: %s; want it started", got.Code, got.Body)
	}
	wantOnlyRestartFact(t, facts, intake.RestartPhase{Issue: retryIssue, Role: worker.role, Claim: worker.token, FreshSession: false})
	wantRetryStart(t, h, worker, false)
	if launched := len(h.runtime.CallsOf("Spawn")) - spawns; launched != 1 {
		t.Fatalf("the fresh session launched %d agents, want the one new agent it starts", launched)
	}
}

func retryRun(t *testing.T, h *harness, w retryWorker) record.Run {
	t.Helper()
	var run record.Run
	if err := store.Transact(h.ctx, h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		var err error
		run, _, err = record.NewStore().RunOfClaim(ctx, tx, retryIssue, 1, w.token)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if run.Mark != record.RunOpen || run.Claim != w.token || run.Role != w.role || run.Entry.Entry != w.entry || run.Ref.Place() != w.step().StepPlace(w.task) {
		t.Fatalf("run of %s = %+v, want %s/%d, %s, entry %d", w.token, run, w.task, w.place, w.role, w.entry)
	}
	return run
}

func retryStarts(t *testing.T, h *harness) []record.SuperviseRequest {
	t.Helper()
	return retryStartsOf(t, h, retryIssue)
}

func retryStartsOf(t *testing.T, h *harness, issue string) []record.SuperviseRequest {
	t.Helper()
	rows, err := h.store.Pool().Query(h.ctx, `select payload from outbox where issue = $1 and kind = 'supervise' and payload->>'op' = 'start'`, issue)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var starts []record.SuperviseRequest
	for rows.Next() {
		row := record.OutboxRow{Kind: record.OutboxKindSupervise, Issue: issue}
		if err := rows.Scan(&row.Payload); err != nil {
			t.Fatal(err)
		}
		payload, err := record.DecodeOutboxPayload(row)
		if err != nil {
			t.Fatal(err)
		}
		starts = append(starts, payload.(record.SuperviseRequest))
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return starts
}

func wantOnlyRestartFact(t *testing.T, facts *factRecorder, want intake.RestartPhase) {
	t.Helper()
	applied := facts.recorded()
	if len(applied) != 1 || applied[0] != want {
		t.Fatalf("facts = %#v, want just %+v", applied, want)
	}
}

func wantRetryStart(t *testing.T, h *harness, target retryWorker, fresh bool) {
	t.Helper()
	starts := retryStarts(t, h)
	if len(starts) != 1 {
		t.Fatalf("queued starts = %+v, want only %s's entry %d", starts, target.token, target.entry)
	}
	start := starts[0]
	token, err := start.ClaimOf(testProject, retryIssue)
	subject := fmt.Sprintf("%s/%s/%d/%s/%d", retryIssue, target.task, target.place, target.role, target.entry)
	if err != nil || token != target.token || start.Role != target.role || start.PlanTask != target.task || start.Generation != 1 ||
		start.Entry != target.entry || !start.ResendEntry || start.FreshSession != fresh || start.Obligation == nil || start.Obligation.Subject != subject {
		t.Fatalf("queued start = %+v, claim %s (%v), want %s's same entry %s, fresh=%t", start, token, err, target.token, subject, fresh)
	}
}

func TestRetryRoutesRestartOnlyTheRequestedRunningTask(t *testing.T) {
	t.Parallel()
	for _, door := range []struct {
		name   string
		fresh  bool
		status int
		ask    func(*testing.T, *harness, retryWorker) *httptest.ResponseRecorder
	}{
		{"operator retry", false, http.StatusAccepted, func(t *testing.T, h *harness, w retryWorker) *httptest.ResponseRecorder {
			return h.operator(http.MethodPost, "/legion/v1/operator/claims/"+string(w.token)+"/retry", nil)
		}},
		{"controller retry", false, http.StatusAccepted, func(t *testing.T, h *harness, w retryWorker) *httptest.ResponseRecorder {
			return h.request(http.MethodPost, "/legion/v1/agents/retry", ClaimRequest{
				GrantID: controllerGrant(t, h).GrantID, Issue: retryIssue, Role: string(w.role), PlanTask: w.task,
			}, nil)
		}},
		{"controller fresh session", true, http.StatusOK, func(t *testing.T, h *harness, w retryWorker) *httptest.ResponseRecorder {
			return h.request(http.MethodPost, "/legion/v1/claims/fresh-session", ClaimRequest{
				GrantID: controllerGrant(t, h).GrantID, Issue: retryIssue, Role: string(w.role), Claim: string(w.token),
			}, nil)
		}},
	} {
		t.Run(door.name, func(t *testing.T) {
			h, facts, sibling, worker := runningRetryTasks(t, false)
			beforeTasks, beforeRun := planTasksOf(t, h, retryIssue), retryRun(t, h, sibling)
			if got := door.ask(t, h, worker); got.Code != door.status {
				t.Fatalf("retry = %d: %s; want %d", got.Code, got.Body, door.status)
			}
			wantOnlyRestartFact(t, facts, intake.RestartPhase{Issue: retryIssue, Role: worker.role, Claim: worker.token, FreshSession: door.fresh})
			wantRetryStart(t, h, worker, door.fresh)
			retryRun(t, h, worker)
			if !reflect.DeepEqual(planTasksOf(t, h, retryIssue), beforeTasks) || !reflect.DeepEqual(retryRun(t, h, sibling), beforeRun) {
				t.Fatal("retry changed task standings or the other worker's run")
			}
		})
	}
}

func TestRetryRejectsTheWrongRoleOrPlanTask(t *testing.T) {
	t.Parallel()
	h, facts, sibling, worker := runningRetryTasks(t, false)
	grant := controllerGrant(t, h).GrantID
	const route = "/legion/v1/agents/retry"
	refused(t, h.request(http.MethodPost, route, ClaimRequest{GrantID: grant, Issue: retryIssue, Role: string(sibling.role), Claim: string(worker.token)}, nil),
		http.StatusConflict, "CLAIM_NOT_OF_ROLE")
	refused(t, h.request(http.MethodPost, route, ClaimRequest{GrantID: grant, Issue: retryIssue, Role: string(worker.role), PlanTask: sibling.task}, nil),
		http.StatusConflict, "PLAN_TASK_NOT_OF_ROLE")
	if applied, starts := facts.recorded(), retryStarts(t, h); len(applied) != 0 || len(starts) != 0 {
		t.Errorf("refused retries applied %#v and queued %+v, want neither", applied, starts)
	}
	for _, w := range []retryWorker{sibling, worker} {
		retryRun(t, h, w)
		if got := h.stored(w.token); got.State != supervise.StateQueued || got.Session != "ses_"+string(w.agent) {
			t.Errorf("refused retry left %s %s in %q", w.token, got.State, got.Session)
		}
	}
}

func stoppedTaskRetry(t *testing.T, h *harness, n int, stopped bool) (*factRecorder, string, claim.Token) {
	t.Helper()
	root, key := fmt.Sprintf("LEGION-%d", 300+n), fmt.Sprintf("LEGION-%d", 400+n)
	session := "ses_implementer_" + key
	facts := serveRetries(t, h, root)
	token, _ := h.launchIn(root, key, claim.RoleImplementer)
	h.ready(token, session, 1)
	parent := root
	issue := record.Issue{Key: key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: root,
		Parent: &parent, Project: testProject, Title: key, Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "V"}
	if stopped {
		issue.Phase, issue.Hold = phase.Held, &record.Hold{From: phase.Implementing, Reason: record.HoldTaskStopped}
	}
	h.recordIssue(issue)
	slotOf(t, h, key)
	// Slot indexes are unique, and each subtest holds index 0, which the fresh-session checks read.
	t.Cleanup(func() {
		if err := store.Transact(h.ctx, h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
			return record.NewStore().ReleaseSlot(ctx, tx, key)
		}); err != nil {
			t.Errorf("release %s's slot: %v", key, err)
		}
	})
	if got := h.operator(http.MethodPost, "/legion/v1/operator/claims/"+string(token)+"/stop", nil); got.Code != http.StatusOK {
		t.Fatalf("retire %s = %d: %s", token, got.Code, got.Body)
	}
	if got := h.stored(token); got.State != supervise.StateQueued || got.Session != session {
		t.Fatalf("%s is %s recording session %q, want it queued on %s", token, got.State, got.Session, session)
	}
	if starts := retryStartsOf(t, h, key); len(starts) != 0 {
		t.Fatalf("fixture already queued starts: %+v", starts)
	}
	return facts, key, token
}

func TestARetryOfAnOwnerStoppedTaskAnswersItsStop(t *testing.T) {
	t.Parallel()
	stop := func(issue string) string {
		return "task default of " + issue + " was stopped by its owner; a later version of the plan that changes the task starts it again at its first step (register_plan), and a task that never started waits for its gate and its line first. This retry changed nothing."
	}
	plain := []freshSessionDoor{
		{"the operator's retry", supervise.AskedByOperator, func(t *testing.T, h *harness, issue string, role claim.Role, _ http.Header) *httptest.ResponseRecorder {
			t.Helper()
			return h.operator(http.MethodPost, "/legion/v1/operator/claims/"+string(freshSessionToken(t, issue, role))+"/retry", nil)
		}},
		{"the controller's retry", supervise.AskedByController, func(t *testing.T, h *harness, issue string, role claim.Role, stated http.Header) *httptest.ResponseRecorder {
			t.Helper()
			return h.request(http.MethodPost, "/legion/v1/agents/retry",
				ClaimRequest{GrantID: controllerGrant(t, h).GrantID, Issue: issue, Role: string(role)}, stated)
		}},
	}
	h, subtests := newHarness(t), 0
	for _, fresh := range []bool{false, true} {
		doors := plain
		if fresh {
			doors = freshSessionDoors()
		}
		for _, door := range doors {
			for _, stopped := range []bool{true, false} {
				name := door.name + "/the twin, running"
				if stopped {
					name = door.name + "/a task its owner stopped"
				}
				n := subtests
				subtests++
				t.Run(name, func(t *testing.T) {
					facts, issue, token := stoppedTaskRetry(t, h, n, stopped)

					recorder := door.ask(t, h, issue, claim.RoleImplementer, nil)

					wantOnlyRestartFact(t, facts, intake.RestartPhase{Issue: issue, Role: claim.RoleImplementer, Claim: token, FreshSession: fresh})
					starts := retryStartsOf(t, h, issue)
					if !stopped {
						if recorder.Code != http.StatusOK && recorder.Code != http.StatusAccepted {
							t.Fatalf("%s = %d, want 200 or 202; body %s", door.name, recorder.Code, recorder.Body)
						}
						if fresh {
							if note := freshSessionNote(t, recorder); note != "" {
								t.Errorf("%s says %q, want no phase left unrestarted", door.name, note)
							}
						}
						if len(starts) != 1 || starts[0].Role != claim.RoleImplementer {
							t.Fatalf("%s queued %+v, want the implementer's start", door.name, starts)
						}
						return
					}
					if fresh {
						if recorder.Code != http.StatusOK {
							t.Fatalf("%s = %d, want 200: the forget changed the claim; body %s", door.name, recorder.Code, recorder.Body)
						}
						if got, want := freshSessionNote(t, recorder), string(token)+" is back in a new session owing no task, and nothing restarted its phase: "+stop(issue); got != want {
							t.Errorf("%s says %q, want %q", door.name, got, want)
						}
					} else {
						wantRefusal(t, recorder, http.StatusConflict, stop(issue))
					}
					if len(starts) != 0 {
						t.Errorf("the refused %s queued %+v, want no start", door.name, starts)
					}
					if recorded := readIssue(t, h, issue); recorded == nil || !record.HeldFor(*recorded, record.HoldTaskStopped) || recorded.Hold.From != phase.Implementing {
						t.Errorf("after the refused %s, %s = %+v, want it still held from implementing for its stop", door.name, issue, recorded)
					}
				})
			}
		}
	}
}

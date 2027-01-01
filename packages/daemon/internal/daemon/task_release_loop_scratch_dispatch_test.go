package daemon

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/dispatchwire/report"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/admit"
	"github.com/cybermonklabs/legion/packages/daemon/internal/config"
	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow"
)

func TestCancelledPlannerReleaseDoesNotRepeatOnScratchDispatch(t *testing.T) {
	t.Parallel()
	const project = "LEGION"
	const planner = "default/planner"
	const hold = "default/hold"
	ctx := t.Context()
	s := newLateEchoScratch(t)
	setDispatchStatus(t, s.board.base, s.issue, "in_progress")
	blocked := createBlockersIssue(t, s.board.base, project, "Root waiting for the first issue", "", []string{s.issue})
	setDispatchStatus(t, s.board.base, blocked, "todo")
	cfg := config.Config{Project: project, DispatchURL: s.board.base, DispatchTokenBroker: true}
	identity := sharedScratchBroker().withDaemonIdentity(nil)
	transport, err := settledDispatch(ctx, cfg, func(key string) string {
		value, _ := envValue(identity, key)
		return value
	}, quietLogger())
	if err != nil {
		t.Fatal(err)
	}
	traffic := &taskReleaseTraffic{RoundTripper: transport}
	client := daemonDispatchClient(cfg, traffic, "")
	local := openOutboxStore(t, s.pool)
	logger := slog.New(slog.NewTextHandler(t.Output(), &slog.HandlerOptions{Level: slog.LevelDebug}))
	if _, err := client.PutTaskPlan(ctx, s.issue, workflow.PlanID(s.issue, 1), dispatch.TaskPlanWrite{
		Generation: 1, Source: "default", Group: "owner", Tasks: []dispatch.WorkflowTask{
			{ID: "hold", Type: "testing", Role: "tester", Agent: "tester", Needs: []string{}, Merges: new(false)},
		},
	}); err != nil {
		t.Fatal(err)
	}
	findSlot := func(snapshot dispatch.WorkflowSnapshot, key string) dispatch.WorkflowTaskSlot {
		t.Helper()
		for _, slot := range snapshot.Tasks {
			if slot.Key == key {
				return slot
			}
		}
		t.Fatalf("the workflow has no %s: %+v", key, snapshot.Tasks)
		return dispatch.WorkflowTaskSlot{}
	}
	holdSlot := findSlot(readTypedPlan(t, client, s.issue), hold)
	take, err := local.ReserveTaskTake(ctx, s.issue, hold, holdSlot.ReadinessRevision)
	if err != nil {
		t.Fatal(err)
	}
	held, err := client.TakeTask(ctx, s.issue, hold, dispatch.TaskTake{
		TeamRun: take.TeamRun, RequestID: take.RequestID, ReadinessRevision: take.ReadinessRevision,
	})
	if err != nil {
		t.Fatalf("take %s: %v", hold, err)
	}
	if err := local.RecordTaskTake(ctx, take, held.Attempt); err != nil {
		t.Fatal(err)
	}
	grant := dispatch.TaskGrant{Task: planner, TeamRun: held.TeamRun, Attempt: uuid.NewString()}
	boardDB, err := pgx.Connect(ctx, s.board.database)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = boardDB.Close(context.Background()) })
	if err := pgx.BeginFunc(ctx, boardDB, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `insert into workflow_task_slots (issue_key, task_key, task_id, attempt, cancelled)
			values ($1, $2, 'planner', $3, true)`, s.issue, planner, grant.Attempt); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `insert into workflow_task_attempts (issue_key, id, task_key, task_id, team_run, team_project, plan_id, plan_version, task)
			values ($1, $2, $3, 'planner', $4, 'LEGION', $5, 1, '{"id":"planner","role":"planner","type":"planning"}')`,
			s.issue, grant.Attempt, planner, grant.TeamRun, workflow.PlanID(s.issue, 1))
		return err
	}); err != nil {
		t.Fatalf("seed the cancelled planner and its earlier attempt: %v", err)
	}
	for _, launch := range []struct {
		attempt, session string
		ended            bool
	}{{grant.Attempt, "planner", true}, {held.Attempt, "tester", false}} {
		if _, err := boardDB.Exec(ctx, `insert into workflow_run_launches
			(issue_key, run_id, launch, task, kind, place, start_no, session, binding_id, ended_at)
			values ($1, $2::uuid, 1, $2::uuid::text, 'task', 0, 1, $3, gen_random_uuid(), case when $4 then now() end)`,
			s.issue, launch.attempt, launch.session, launch.ended); err != nil {
			t.Fatal(err)
		}
		if _, err := boardDB.Exec(ctx, `insert into workflow_task_waits
			(issue_key, id, attempt, launch, session, waiting_on, wake_at, declared_at)
			values ($1, gen_random_uuid(), $2::uuid, 1, $3, 'waiting for the next message', now() + interval '1 hour', now())`,
			s.issue, launch.attempt, launch.session); err != nil {
			t.Fatal(err)
		}
	}
	before := readTypedPlan(t, client, s.issue)
	slot := findSlot(before, planner)
	if !before.Admission.Eligible || !slot.Cancelled || slot.Attempt != grant.Attempt || slot.TeamRun != grant.TeamRun || slot.ClosedAt != nil || slot.ReleaseID != "" {
		t.Fatalf("unexpected cancelled planner or root admission: %+v, %+v", slot, before.Admission)
	}
	attempt, found := taskAttemptOf(before, slot.Attempt)
	if !found || len(attempt.Launches) != 1 || attempt.Report != nil {
		t.Fatalf("expected one cancelled planner launch without a report, got %+v (found %t)", attempt, found)
	}
	waits := before.TaskWaits()
	if len(waits) != 2 || !slices.ContainsFunc(waits, func(wait report.TaskWait) bool { return wait.Attempt == held.Attempt && wait.Current }) {
		t.Fatalf("expected two stored waits and a standing wait for the held task, got %+v", waits)
	}
	waiting := readTypedPlan(t, client, blocked)
	if !waiting.Labeled || waiting.Status != "todo" || waiting.Admission.Eligible {
		t.Fatalf("expected the linked root to be blocked in todo, got %s, labeled %t, admission %+v", waiting.Status, waiting.Labeled, waiting.Admission)
	}
	_, err = client.CloseTaskRelease(ctx, s.issue, planner, dispatch.TaskReleaseClose{TeamRun: grant.TeamRun, Attempt: grant.Attempt})
	var refusal *dispatch.Error
	if !errors.As(err, &refusal) || refusal.Status != http.StatusNotFound || refusal.Code != "RUN_REPORT_NOT_FOUND" || traffic.closes != 1 {
		t.Fatalf("scratch Dispatch refused the cancelled planner with %v after %d requests, want 404 RUN_REPORT_NOT_FOUND", err, traffic.closes)
	}
	shown := s.shown()
	listed := intake.ListedIssue(summaryOf(shown))
	var resolved *int
	if listed.Resolved.Known {
		resolved = listed.Resolved.Priority.Level()
	}
	if err := store.Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `update issues set phase = 'admitted', dispatch_status = 'todo', priority = $2,
			resolved_known = $3, resolved_priority = $4, priority_from = $5, priority_seq = $6 where key = $1`,
			s.issue, listed.Priority.Level(), listed.Resolved.Known, resolved, listed.Resolved.From, shown.LastSeq); err != nil {
			return err
		}
		return s.records.PutGate(ctx, tx, record.DesignGate{Issue: s.issue, Step: record.DesignStepSpec,
			ArtifactID: "approved-spec", LatestVersion: 1, ApprovedVersion: new(1), EverOpened: true,
			ApprovedMark: record.EventMark{Seq: before.Revision, At: time.Now()}})
	}); err != nil {
		t.Fatal(err)
	}
	putOutboxIssue(t, s.pool, s.records, record.Issue{Key: blocked, Tree: blocked, Project: project, Title: "Blocked root",
		HandedOver: true, Phase: phase.Admitted, Status: waiting.Status, DispatchStatus: waiting.Status,
		LastDispatchSeq: waiting.Revision, Generation: 1, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Rank: shown.Rank})
	var missingAdmissionWakes, directWakes int
	var pending []string
	start := func() (*workflowRuntime, *taskIssueQueue) {
		t.Helper()
		w := &workflowRuntime{pool: s.pool, bootStore: local, dispatch: client, dispatchProject: project, projectID: "legion",
			log: logger, now: time.Now, records: s.records, engine: s.engine,
			admission: admit.New(s.records, s.engine, 10, project, logger), life: ctx, issueReconcileWake: make(chan struct{}, 1)}
		queue, err := newTaskIssueQueue(w, client, func(ctx context.Context, snapshot dispatch.WorkflowSnapshot) error {
			return w.applyTaskSnapshot(ctx, snapshot, client, nil)
		})
		if err != nil {
			t.Fatal(err)
		}
		w.taskIssues = queue
		w.admission.UseTaskAdmission(client.WorkflowSnapshot, func(issue string) {
			missingAdmissionWakes++
			w.wakeIssueReconcile(issue)
		})
		w.admission.UseTaskWorkReadiness(w.taskWorkNeedsSlot)
		w.admission.UseTaskWaitOwnership(w.ownsStandingAdmissionWait)
		w.admission.UseTaskReader(func(issue string) { pending = append(pending, issue) })
		if err := w.readRankOrder(ctx); err != nil {
			t.Fatal(err)
		}
		return w, queue
	}
	w, queue := start()
	reload := func(issue string) {
		t.Helper()
		hint := intake.IssueHint{Issue: issue, Reload: true}
		owed, requested := w.owesIssueReconcile(), missingAdmissionWakes
		if err := queue.reconcile(ctx, hint); err != nil {
			t.Fatal(err)
		}
		if !owed && w.owesIssueReconcile() && missingAdmissionWakes == requested {
			directWakes++
		}
	}
	settle := func(when string) {
		t.Helper()
		traffic.closes, traffic.workflows, missingAdmissionWakes, directWakes = 0, 0, 0, 0
		pending = nil
		reload(s.issue)
		t.Logf("%s, first task pass: missing-admission wakes %d, direct wakes %d", when, missingAdmissionWakes, directWakes)
		const passes = 4
		for pass := range passes {
			admissions := w.owesIssueReconcile()
			w.reconcileOwed(ctx)
			reads := slices.Clone(pending)
			pending = nil
			for _, issue := range reads {
				reload(issue)
			}
			localRoot := readIssue(t, s.pool, s.issue)
			t.Logf("%s, pass %d: phase %s, admission %t, queued task reloads %v, workflow reads %d, closes %d, missing-admission wakes %d, direct wakes %d",
				when, pass+1, localRoot.Phase, admissions, reads, traffic.workflows, traffic.closes, missingAdmissionWakes, directWakes)
		}
		if traffic.closes != 0 || traffic.workflows != 1 || missingAdmissionWakes != 0 || directWakes != 0 ||
			w.owesIssueReconcile() || len(pending) != 0 {
			t.Errorf("%s, %d passes left admission owed=%t and task reloads=%v, with %d workflow reads, %d release closes, and %d admission wakes",
				when, passes, w.owesIssueReconcile(), pending, traffic.workflows, traffic.closes, missingAdmissionWakes+directWakes)
		}
	}
	settle("first runtime")
	w, queue = start()
	settle("restarted runtime")
	still := readTypedPlan(t, client, s.issue)
	if still.Revision != before.Revision || !still.Admission.Eligible {
		t.Fatalf("the active root changed during the unchanged passes: revision %d, admission %+v", still.Revision, still.Admission)
	}
	setDispatchStatus(t, s.board.base, s.issue, "backlog")
	parked := readTypedPlan(t, client, s.issue)
	if parked.Revision <= still.Revision {
		t.Fatalf("parking the issue did not advance its revision from %d", still.Revision)
	}
	traffic.closes = 0
	if err := w.applyTaskSnapshot(ctx, parked, client, nil); err != nil {
		t.Fatalf("reconcile a live grant after parking: %v", err)
	}
	released := readTypedPlan(t, client, s.issue)
	if made := findSlot(released, hold); traffic.closes != 1 || made.ClosedAt == nil || made.ReleaseID == "" {
		t.Fatalf("parking sent %d release closes and left the selected task at %+v, want one successful close", traffic.closes, made)
	}
}

type taskReleaseTraffic struct {
	http.RoundTripper
	closes, workflows int
}

func (c *taskReleaseTraffic) RoundTrip(r *http.Request) (*http.Response, error) {
	switch {
	case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/release/close"):
		c.closes++
	case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/workflow"):
		c.workflows++
	}
	return c.RoundTripper.RoundTrip(r)
}

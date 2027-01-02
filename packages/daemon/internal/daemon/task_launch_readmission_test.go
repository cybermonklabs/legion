package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/prompts"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

// A person's backlog stops a root and a person's todo re-admits it (spec R36, spec.md:293-295), through the
// task workflow's lifecycle path. The task launch on the attempt Dispatch makes after the todo takes the
// re-admission, as the outbox's start of a re-admitted issue did: the worker whose launches failed within the
// hour before the stop is launched at once (spec R42, spec.md:343).
func TestATaskLaunchAfterAPersonsTodoOfAStoppedRootLaunchesTheWorkerWhoseHourWasFull(t *testing.T) {
	t.Parallel()
	r := newReadmitTaskRig(t)
	r.failedWithinTheHour()
	r.stopByPerson()

	r.todoByPerson()
	readmitted := r.readmission()
	r.take()
	r.launch()
	if got := len(r.rt.CallsOf("Spawn")); got != 3 {
		t.Fatalf("the worker was launched %d times in all, want 3: the 2 that filled the hour and the 1 of the attempt the todo made", got)
	}
	machine := r.worker()
	wantReadmitTaskLaunched(t, machine)
	if c := machine.Claim(); !c.Readmissions.Took(readmitted) {
		t.Fatalf("%s took the re-admissions %v, want %+v taken", c.Token, c.Readmissions, readmitted)
	}
}

// An attempt whose failed launches filled the hour launches nothing more by itself, before a person's todo and
// after the todo's re-admission was taken, so the re-admission is no free retry. A new attempt is somebody's
// decision about the task, so it launches the worker with its budgets whole.
func TestATaskLaunchStartsTheFailedLaunchHourOverOnlyOnceForAPersonsTodo(t *testing.T) {
	t.Parallel()
	r := newReadmitTaskRig(t)
	r.failedWithinTheHour()
	r.launchNothing("the attempt's next launch before any todo")

	r.stopByPerson()
	r.todoByPerson()
	refused := runtime.NoProcessStarted(errors.New("the cluster refused the Sandbox again"))
	r.rt.ScriptSpawn(fake.SpawnResult{Err: refused}, fake.SpawnResult{Err: refused})
	r.take()
	r.launch()
	r.launch()
	if got := len(r.rt.CallsOf("Spawn")); got != 4 {
		t.Fatalf("the worker was launched %d times in all, want 4: the 2 that filled the hour and the 2 of the attempt the todo made", got)
	}
	if c := r.worker().Claim(); c.State != supervise.StateExhausted || len(c.LaunchFailureTimes) != 2 {
		t.Fatalf("%s is %s counting the failed launches %v, want exhausted with the hour the todo started over full again", c.Token, c.State, c.LaunchFailureTimes)
	}

	r.launchNothing("the attempt's next launch after the todo's re-admission was taken")

	r.newAttempt()
	r.launch()
	if got := len(r.rt.CallsOf("Spawn")); got != 5 {
		t.Fatalf("the worker was launched %d times in all, want 5: the new attempt launches it once more", got)
	}
	wantReadmitTaskLaunched(t, r.worker())
}

func TestFirstTaskLaunchRespectsTheClaimStop(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		resume bool
	}{
		{name: "person_todo_then_new_attempt", resume: true},
		{name: "attempt_taken_before_stop"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newReadmitTaskRig(t)
			r.sup.deps.StopRow = outboxStopRow(r.st)
			r.sup.deps.LiftStop = r.st.LiftClaimStop
			token, err := claim.AgentToken(r.w.projectID, r.root, claim.Agent(r.definition.Agent))
			if err != nil {
				t.Fatal(err)
			}
			if err := r.st.AdmitTaskClaim(r.ctx, supervise.Claim{Token: token, Project: r.w.projectID, Issue: r.root,
				Tree: r.root, Role: claim.RoleImplementer, State: supervise.StateQueued}); err != nil {
				t.Fatalf("seed the queued worker: %v", err)
			}
			persisted := func() supervise.Claim {
				t.Helper()
				c, found, err := r.st.ReadClaim(r.ctx, token)
				if err != nil || !found {
					t.Fatalf("read worker %s: found=%t err=%v", token, found, err)
				}
				return c
			}

			if tc.resume {
				applyReadmitTaskMove(t, r.queue, r.board, r.root, "backlog")
			} else {
				r.take()
			}
			if err := r.worker().Handle(r.ctx, supervise.RequestStop{Claim: token, By: supervise.AskedByOperator, Asked: true}); err != nil {
				t.Fatalf("stop the claim: %v", err)
			}
			stopped := persisted()
			if stopped.StoppedStartRow == 0 || stopped.State != supervise.StateQueued || stopped.Locator != nil {
				t.Fatalf("stopped claim %s: mark=%d state=%s locator=%+v, want a mark and no process", token,
					stopped.StoppedStartRow, stopped.State, stopped.Locator)
			}

			if tc.resume {
				r.todoByPerson()
				r.readmission()
				r.take()
			}
			rows, err := r.st.TaskLaunches(r.ctx, r.root, readmitTaskKey)
			if err != nil || len(rows) != 0 {
				t.Fatalf("launch rows before the first launch = %+v, err=%v, want none", rows, err)
			}
			r.launch()
			after := persisted()
			rows, err = r.st.TaskLaunches(r.ctx, r.root, readmitTaskKey)
			if err != nil {
				t.Fatalf("read launch rows after reconciliation: %v", err)
			}
			starts := len(r.rt.CallsOf("Spawn")) + len(r.rt.CallsOf("Resume"))
			if !tc.resume {
				if after.StoppedStartRow != stopped.StoppedStartRow || after.LastStartRow != stopped.LastStartRow ||
					after.State != supervise.StateQueued || after.Locator != nil || len(rows) != 0 || starts != 0 {
					t.Fatalf("pre-stop attempt %s changed the claim: mark=%d -> %d, state=%s locator=%+v, launch rows=%+v, starts=%d",
						r.attempt.ID, stopped.StoppedStartRow, after.StoppedStartRow, after.State, after.Locator, rows, starts)
				}
				return
			}
			if after.StoppedStartRow != 0 || after.State != supervise.StateLaunching || after.Locator == nil || starts != 1 {
				t.Fatalf("claim after the person's todo: mark=%d state=%s locator=%+v starts=%d, want one start and the mark cleared",
					after.StoppedStartRow, after.State, after.Locator, starts)
			}
			if len(rows) != 1 || rows[0].Attempt != r.attempt.ID || rows[0].Launch != 1 || rows[0].Claim != token ||
				rows[0].ProcessGeneration != after.Generation || rows[0].EndedAt != nil {
				t.Fatalf("launch rows = %+v, want the first launch of %s bound to %s generation %d", rows, r.attempt.ID, token, after.Generation)
			}
		})
	}
}

const readmitTaskKey = "build"

// readmitTaskRig runs a handed-over root's first task through the task workflow. A person's backlog and
// todo are moves on a Dispatch board that the lifecycle path (taskIssueQueue.applyLifecycle) reads, and
// the task's worker comes by task launch (workflowRuntime.launchSelectedTask) on the attempts Dispatch
// grants.
type readmitTaskRig struct {
	t          *testing.T
	ctx        context.Context
	root       string
	st         *store.Store
	rt         *fake.Runtime
	sup        *supervisor
	board      *readmitTaskBoard
	w          *workflowRuntime
	queue      *taskIssueQueue
	snapshot   dispatch.WorkflowSnapshot
	definition dispatch.WorkflowTask
	attempt    dispatch.WorkflowAttempt
	revision   int64
}

func newReadmitTaskRig(t *testing.T) *readmitTaskRig {
	t.Helper()
	return newReadmitTaskRigOf(t, 2, record.Issue{Key: "LEGION-208", Repo: secondDeathRepo, DefaultBranch: "main", GitHubRepo: secondDeathRepo, Project: "LEGION",
		Tree: "LEGION-208", Title: "Workflow", Phase: phase.Planning, Generation: 1, Status: "in_progress", DispatchStatus: "in_progress",
		Rank: "U", LastDispatchSeq: 5, HandedOver: true})
}

func newReadmitTaskRigOf(t *testing.T, slots int, tree ...record.Issue) *readmitTaskRig {
	t.Helper()
	ctx, root := t.Context(), tree[len(tree)-1]
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	for _, issue := range tree {
		putOutboxIssue(t, pool, records, issue)
	}
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		for index, issue := range tree {
			if err := records.PutSlot(ctx, tx, record.Slot{Issue: issue.Key, Index: index, AdmittedAt: time.Now()}); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("put slots: %v", err)
	}
	st := outboxTreeStore(t, pool, root.Tree)
	issues := newIssueRig(t)
	composer, err := prompts.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	clock := &heldClock{}
	issues.rt.Now = clock.Now
	issues.sup.store, issues.sup.deps.Store = st, st
	issues.sup.deps.Clock, issues.sup.deps.TaskClaim, issues.sup.deps.TaskProcessHeld = clock, st.HasTaskClaim, st.TaskProcessHeld
	issues.sup.deps.Specs = specs{project: issues.project, stateDir: t.TempDir(), prompts: composer}
	engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps()}, quietLogger(), workflowtest.Core)
	admission := admit.New(records, engine, slots, "LEGION", quietLogger())
	workspace := "worktree"
	board := newReadmitTaskBoard("LEGION")
	board.placement = report.Placement{Workspace: workspace, PlaceKey: root.Key + "/" + readmitTaskKey,
		Repository: secondDeathRepo, PullRequest: secondDeathPull, Revision: secondDeathHead}
	w := &workflowRuntime{pool: pool, bootStore: st, dispatch: board, dispatchProject: "LEGION", projectID: issues.project,
		outbox: &outbox{supervisor: issues.sup}, records: records, engine: engine, admission: admission, log: quietLogger(), now: time.Now}
	queue := &taskIssueQueue{work: w, lifecycleHandlers: admit.Handlers(records, "LEGION", engine, admission)}
	// The task workflow owns the engine, as configureTaskWorkflow and the receiver's intake set it.
	queue.configureIntake(&intake.ConsumerSpec{})
	return &readmitTaskRig{t: t, ctx: ctx, root: root.Key, st: st, rt: issues.rt, sup: issues.sup, board: board, w: w, queue: queue,
		snapshot: dispatch.WorkflowSnapshot{Issue: root.Key, Project: "LEGION", Open: true, Labeled: true, Status: "in_progress",
			PullRequests: []dispatch.WorkflowPull{{Repository: secondDeathRepo, Number: secondDeathPull, Head: secondDeathHead}}},
		definition: dispatch.WorkflowTask{ID: readmitTaskKey, Role: "implementer", Agent: "implementer", Workspace: &workspace,
			Repository: secondDeathRepo, PullRequest: secondDeathPull}}
}

// worker is the claim the root's task launches on every attempt: the task's agent on the root.
func (r *readmitTaskRig) worker() *supervise.Machine {
	r.t.Helper()
	token, err := claim.AgentToken(r.w.projectID, r.root, claim.Agent(r.definition.Agent))
	if err != nil {
		r.t.Fatal(err)
	}
	machine, unpin, found, err := r.sup.MachineOf(r.ctx, token)
	if err != nil || !found {
		r.t.Fatalf("%s has no worker claim %s: %v", r.root, token, err)
	}
	r.t.Cleanup(unpin)
	return machine
}

// take is the roster pass over the root's task when Dispatch makes it ready: the daemon takes it, and
// Dispatch grants a new attempt.
func (r *readmitTaskRig) take() {
	r.t.Helper()
	r.revision++
	granted := len(r.board.granted())
	if err := r.w.launchSelectedTask(r.ctx, r.snapshot, dispatch.WorkflowTaskSlot{Key: readmitTaskKey, Ready: true, ReadinessRevision: r.revision}); err != nil {
		r.t.Fatalf("take the root's ready task: %v", err)
	}
	grants := r.board.granted()
	if len(grants) != granted+1 {
		r.t.Fatalf("the roster pass over the root's ready task took %d new attempts, want 1", len(grants)-granted)
	}
	team, err := r.st.TaskTeamRun(r.ctx, r.root)
	if err != nil || team == "" {
		r.t.Fatalf("the root's task team = %q, %v", team, err)
	}
	r.attempt = dispatch.WorkflowAttempt{ID: grants[granted], TaskKey: readmitTaskKey, TeamRun: team, Current: true, Definition: r.definition}
	r.snapshot.Attempts = []dispatch.WorkflowAttempt{r.attempt}
}

// launch is the roster pass over the attempt taken last, once Dispatch holds it ready to launch.
func (r *readmitTaskRig) launch() {
	r.t.Helper()
	r.revision++
	err := r.w.launchSelectedTask(r.ctx, r.snapshot, dispatch.WorkflowTaskSlot{Key: readmitTaskKey, TeamRun: r.attempt.TeamRun,
		Attempt: r.attempt.ID, LaunchReady: true, ReadinessRevision: r.revision})
	r.t.Logf("launch of attempt %s returned %v", r.attempt.ID, err)
	machine := r.worker()
	testwait.Returns(r.t, "the worker's decisions in flight to end", machine.Wait)
	c := machine.Claim()
	r.t.Logf("launch of attempt %s: spawns=%d state=%s failures=%d err=%v", r.attempt.ID, len(r.rt.CallsOf("Spawn")), c.State,
		len(c.LaunchFailureTimes), err)
}

// notReady is the roster pass over the root's task while Dispatch holds it: it takes nothing.
func (r *readmitTaskRig) notReady(while string) {
	r.t.Helper()
	r.revision++
	spawns, granted := len(r.rt.CallsOf("Spawn")), len(r.board.granted())
	if err := r.w.launchSelectedTask(r.ctx, r.snapshot, dispatch.WorkflowTaskSlot{Key: readmitTaskKey, ReadinessRevision: r.revision}); err != nil {
		r.t.Fatalf("the roster pass over the root's held task after %s: %v", while, err)
	}
	if len(r.rt.CallsOf("Spawn")) != spawns || len(r.board.granted()) != granted {
		r.t.Fatalf("after %s, the roster pass over the root's held task took or launched it", while)
	}
}

// notLaunchReady is the roster pass over the attempt taken last while Dispatch holds its launch: it
// launches nothing.
func (r *readmitTaskRig) notLaunchReady(while string) {
	r.t.Helper()
	r.revision++
	spawns := len(r.rt.CallsOf("Spawn"))
	if err := r.w.launchSelectedTask(r.ctx, r.snapshot, dispatch.WorkflowTaskSlot{Key: readmitTaskKey, TeamRun: r.attempt.TeamRun,
		Attempt: r.attempt.ID, ReadinessRevision: r.revision}); err != nil {
		r.t.Fatalf("the roster pass over the held attempt after %s: %v", while, err)
	}
	if got := len(r.rt.CallsOf("Spawn")); got != spawns {
		r.t.Fatalf("after %s, the held attempt launched the worker", while)
	}
}

// failedWithinTheHour launches the first attempt's worker twice and has the cluster refuse both: the
// worker fails with its failed-launch hour full.
func (r *readmitTaskRig) failedWithinTheHour() {
	r.t.Helper()
	refused := runtime.NoProcessStarted(errors.New("the cluster refused the Sandbox"))
	r.rt.ScriptSpawn(fake.SpawnResult{Err: refused}, fake.SpawnResult{Err: refused})
	r.take()
	r.launch()
	r.launch()
	if c := r.worker().Claim(); c.State != supervise.StateExhausted || len(c.LaunchFailureTimes) != 2 || len(r.rt.CallsOf("Spawn")) != 2 {
		r.t.Fatalf("%s is %s counting the failed launches %v after %d launches, want exhausted with its hour full after 2",
			c.Token, c.State, c.LaunchFailureTimes, len(r.rt.CallsOf("Spawn")))
	}
}

// stopByPerson is a person's backlog of the root. The lifecycle path stops it; the roster pass then
// releases its task custody (taskgraph.Decide gives a stopped issue's own slot Release) and launches
// nothing for it, even when Dispatch makes its task ready.
func (r *readmitTaskRig) stopByPerson() {
	r.t.Helper()
	applyReadmitTaskMove(r.t, r.queue, r.board, r.root, "backlog")
	if by, err := r.st.IssueStopSource(r.ctx, r.root); err != nil || by != r.root {
		r.t.Fatalf("a person's backlog left %s stopped by %q, want %q: %v", r.root, by, r.root, err)
	}
	if err := r.w.releaseSelectedTask(r.ctx, r.snapshot, dispatch.WorkflowTaskSlot{Key: readmitTaskKey, TeamRun: r.attempt.TeamRun,
		Attempt: r.attempt.ID}); err != nil {
		r.t.Fatalf("release the stopped root's task: %v", err)
	}
	if released := r.board.releasedAttempts(); !slices.Contains(released, r.attempt.ID) {
		r.t.Fatalf("Dispatch released the attempts %v, want %s of the stopped root among them", released, r.attempt.ID)
	}
	launches := r.board.confirmedLaunches(r.attempt.ID)
	if len(launches) == 0 {
		r.t.Fatalf("Dispatch confirmed no launch of %s before the stop", r.attempt.ID)
	}
	for _, launch := range launches {
		if ends := r.queuedEnds(launch.Number); !slices.Equal(ends, []string{report.TaskScopeNotStarted}) {
			r.t.Fatalf("the release queued the ends %v for launch %d of %s, whose process never started, want one %s",
				ends, launch.Number, r.attempt.ID, report.TaskScopeNotStarted)
		}
	}
	r.snapshot.Attempts = nil
	r.revision++
	spawns, granted := len(r.rt.CallsOf("Spawn")), len(r.board.granted())
	if err := r.w.launchSelectedTask(r.ctx, r.snapshot, dispatch.WorkflowTaskSlot{Key: readmitTaskKey, Ready: true, ReadinessRevision: r.revision}); err != nil {
		r.t.Fatalf("the roster pass over the stopped root's ready task: %v", err)
	}
	if len(r.rt.CallsOf("Spawn")) != spawns || len(r.board.granted()) != granted {
		r.t.Fatalf("the stopped root took or launched its ready task")
	}
}

func (r *readmitTaskRig) queuedEnds(launch uint64) []string {
	r.t.Helper()
	rows, err := r.w.pool.Query(r.ctx, `select coalesce(payload->'execution'->'scope_end'->>'kind', payload->'execution'->>'ended_at', '')
		from outbox where kind = $1 and payload->>'attempt' = $2 and (payload->>'launch')::bigint = $3 order by id`,
		string(record.OutboxKindTaskLaunchExecution), r.attempt.ID, int64(launch))
	if err != nil {
		r.t.Fatalf("read the queued ends of launch %d: %v", launch, err)
	}
	ends, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		r.t.Fatalf("read the queued ends of launch %d: %v", launch, err)
	}
	return ends
}

// todoByPerson is a person's todo of the stopped root, which the lifecycle path resumes.
func (r *readmitTaskRig) todoByPerson() {
	r.t.Helper()
	applyReadmitTaskMove(r.t, r.queue, r.board, r.root, "todo")
	if by, err := r.st.IssueStopSource(r.ctx, r.root); err != nil || by != "" {
		r.t.Fatalf("a person's todo left %s stopped by %q, want it resumed: %v", r.root, by, err)
	}
}

// applyReadmitTaskMove has a person move the root to status on the board, and applies the move through the
// task workflow's lifecycle path, as the task receiver does with the move's notification. The path reads
// the move's event, and the history between the root's last applied revision and the move, from Dispatch.
func applyReadmitTaskMove(t *testing.T, queue *taskIssueQueue, board *readmitTaskBoard, key, status string) {
	t.Helper()
	issue := readIssue(t, queue.work.pool, key)
	if issue == nil {
		t.Fatalf("%s is not recorded", key)
	}
	snapshot, hint := board.move(t, *issue, status)
	if _, err := queue.applyLifecycle(t.Context(), snapshot, hint, queue.work.dispatch.IssueEvent); err != nil {
		t.Fatalf("apply a person's move of %s to %s: %v", key, status, err)
	}
}

// readmitTaskBoard is the Dispatch that a person moves roots on. Each move commits an issue.updated event
// at the root's next revision, as Dispatch does. The board serves the reads of the lifecycle path: the
// event, the issue history and the issue row. For a root's task it grants, confirms and releases attempts.
type readmitTaskBoard struct {
	dispatch.Client
	dispatch.TaskWorkflowClient
	dispatch.RunReports
	project   string
	placement report.Placement
	mu        sync.Mutex
	issues    map[string]*readmitTaskBoardIssue
	event     int64
	grants    []string
	released  []string
	confirmed map[string][]dispatch.WorkflowLaunch
}

type readmitTaskBoardIssue struct {
	status string
	// base is the revision the daemon applied before the first event the board holds.
	base   int64
	events []json.RawMessage
}

func (h *readmitTaskBoardIssue) last() int64 { return h.base + int64(len(h.events)) }

func newReadmitTaskBoard(project string) *readmitTaskBoard {
	return &readmitTaskBoard{project: project, issues: make(map[string]*readmitTaskBoardIssue), event: 300}
}

// move commits a person's move of the root to status, after the revision the daemon applied last. It
// returns what Dispatch tells the daemon: the root's workflow snapshot and the move's lifecycle hint.
func (b *readmitTaskBoard) move(t *testing.T, issue record.Issue, status string) (dispatch.WorkflowSnapshot, intake.IssueHint) {
	t.Helper()
	b.mu.Lock()
	defer b.mu.Unlock()
	held := b.issues[issue.Key]
	if held == nil {
		held = &readmitTaskBoardIssue{}
		b.issues[issue.Key] = held
	}
	if held.last() != issue.LastDispatchSeq {
		held.base, held.events = issue.LastDispatchSeq, nil
	}
	seq := held.last() + 1
	b.event++
	raw, err := json.Marshal(map[string]any{"id": b.event, "issue_key": issue.Key, "seq": seq, "type": "issue.updated", "notify": true,
		"created_at": time.Now().UTC(), "actor": map[string]string{"kind": "user", "id": "sami"},
		"payload": map[string]any{"key": issue.Key, "title": issue.Title, "status": status, "rank": issue.Rank,
			"labels": []string{"legion"}, "resolved_repo": issue.Repo, "changed": []string{"status"}}})
	if err != nil {
		t.Fatal(err)
	}
	held.events, held.status = append(held.events, raw), status
	return dispatch.WorkflowSnapshot{Issue: issue.Key, Project: b.project, Revision: seq, Open: true, Labeled: true, Status: status,
			Admission: dispatch.WorkflowAdmission{Eligible: true}},
		intake.IssueHint{Issue: issue.Key, Kind: "issue.updated", Event: b.event, Revision: seq, Lifecycle: true}
}

func (b *readmitTaskBoard) IssueEvent(_ context.Context, key string, id int64) (json.RawMessage, bool, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if held := b.issues[key]; held != nil {
		for _, raw := range held.events {
			var event struct {
				ID int64 `json:"id"`
			}
			if err := json.Unmarshal(raw, &event); err != nil {
				return nil, false, err
			}
			if event.ID == id {
				return raw, true, nil
			}
		}
	}
	return nil, false, nil
}

func (b *readmitTaskBoard) EventsPage(_ context.Context, key string, after int64) (dispatch.EventPage, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	held := b.issues[key]
	if held == nil || after < held.base {
		return dispatch.EventPage{}, fmt.Errorf("the board holds no history of %s after revision %d", key, after)
	}
	if after >= held.last() {
		return dispatch.EventPage{Last: held.last()}, nil
	}
	return dispatch.EventPage{Events: slices.Clone(held.events[after-held.base:]), Last: held.last()}, nil
}

func (b *readmitTaskBoard) IssueRow(_ context.Context, key string) (dispatch.Issue, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	held := b.issues[key]
	if held == nil {
		return dispatch.Issue{}, fmt.Errorf("the board holds no issue %s", key)
	}
	return dispatch.Issue{Key: key, Project: b.project, Status: held.status, Labels: []string{"legion"}, HandedOver: true, LastSeq: held.last()}, nil
}

// ListChildren answers that the moved roots have no children.
func (b *readmitTaskBoard) ListChildren(context.Context, string) ([]dispatch.IssueSummary, error) {
	return nil, nil
}

func (b *readmitTaskBoard) TakeTask(_ context.Context, issue, task string, take dispatch.TaskTake) (dispatch.TaskGrant, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if take.RequestID == "" || take.TeamRun == "" {
		return dispatch.TaskGrant{}, fmt.Errorf("unexpected take of %s task %s: %+v", issue, task, take)
	}
	attempt := fmt.Sprintf("a73401a7-e801-46bd-b838-%012d", len(b.grants)+1)
	b.grants = append(b.grants, attempt)
	return dispatch.TaskGrant{Task: task, Attempt: attempt, TeamRun: take.TeamRun}, nil
}

func (b *readmitTaskBoard) ConfirmTaskLaunch(_ context.Context, issue, attempt string, number uint64, binding report.Binding) (report.Confirmation, error) {
	if binding.BindingID == "" || binding.TeamRun == "" {
		return report.Confirmation{}, fmt.Errorf("unexpected confirmation of %s attempt %s launch %d: %+v", issue, attempt, number, binding)
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.confirmed == nil {
		b.confirmed = map[string][]dispatch.WorkflowLaunch{}
	}
	if !slices.ContainsFunc(b.confirmed[attempt], func(held dispatch.WorkflowLaunch) bool { return held.Number == number }) {
		b.confirmed[attempt] = append(b.confirmed[attempt], dispatch.WorkflowLaunch{Number: number, BindingID: binding.BindingID, Session: binding.Session})
	}
	placement := b.placement
	return report.Confirmation{Placement: &placement}, nil
}

func (b *readmitTaskBoard) WorkflowSnapshot(_ context.Context, issue string) (dispatch.WorkflowSnapshot, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	view := dispatch.WorkflowSnapshot{Issue: issue, Project: b.project, Open: true}
	for _, attempt := range b.grants {
		view.Attempts = append(view.Attempts, dispatch.WorkflowAttempt{ID: attempt, Launches: slices.Clone(b.confirmed[attempt])})
	}
	return view, nil
}

func (b *readmitTaskBoard) confirmedLaunches(attempt string) []dispatch.WorkflowLaunch {
	b.mu.Lock()
	defer b.mu.Unlock()
	return slices.Clone(b.confirmed[attempt])
}

func (b *readmitTaskBoard) CloseTaskRelease(_ context.Context, _, task string, closed dispatch.TaskReleaseClose) (dispatch.TaskRelease, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.released = append(b.released, closed.Attempt)
	at := time.Now()
	return dispatch.TaskRelease{Task: task, ReleaseID: closed.ReleaseID, ClosedAt: &at}, nil
}

func (b *readmitTaskBoard) RetireReportLaunch(context.Context, string, string, uint64) (report.Retirement, error) {
	return report.Retirement{}, nil
}

func (b *readmitTaskBoard) granted() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return slices.Clone(b.grants)
}

func (b *readmitTaskBoard) releasedAttempts() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return slices.Clone(b.released)
}

// readmission is the re-admission a person's todo of the stopped root made: the run it began names the todo's
// revision.
func (r *readmitTaskRig) readmission() supervise.Readmission {
	r.t.Helper()
	root := readIssue(r.t, r.w.pool, r.root)
	readmitted := root.Readmitted()
	if readmitted == nil {
		r.t.Fatalf("a person's todo left %s at generation %d re-admitted at generation %d, want its run re-admitted",
			r.root, root.Generation, root.ReadmittedGeneration)
	}
	return supervise.Readmission{Issue: readmitted.Issue, Seq: readmitted.Seq}
}

// newAttempt is Dispatch closing the attempt taken last and making the task ready again, with no person's
// move between: the roster pass releases the attempt and takes a new one.
func (r *readmitTaskRig) newAttempt() {
	r.t.Helper()
	if err := r.w.releaseSelectedTask(r.ctx, r.snapshot, dispatch.WorkflowTaskSlot{Key: readmitTaskKey, TeamRun: r.attempt.TeamRun,
		Attempt: r.attempt.ID}); err != nil {
		r.t.Fatalf("release the attempt %s: %v", r.attempt.ID, err)
	}
	if released := r.board.releasedAttempts(); !slices.Contains(released, r.attempt.ID) {
		r.t.Fatalf("Dispatch released the attempts %v, want %s among them", released, r.attempt.ID)
	}
	r.snapshot.Attempts = nil
	r.take()
}

// launchNothing is the roster pass over the attempt taken last while the worker's hour is full and no todo
// started it over: the task launch refuses the failed worker and launches nothing.
func (r *readmitTaskRig) launchNothing(while string) {
	r.t.Helper()
	spawns := len(r.rt.CallsOf("Spawn"))
	r.launch()
	if got := len(r.rt.CallsOf("Spawn")); got != spawns {
		r.t.Fatalf("%s launched the worker %d more times, want none while its hour is full", while, got-spawns)
	}
	if c := r.worker().Claim(); c.State != supervise.StateExhausted || len(c.LaunchFailureTimes) != 2 {
		r.t.Fatalf("after %s, %s is %s counting the failed launches %v, want exhausted with its hour full", while, c.Token, c.State, c.LaunchFailureTimes)
	}
}

func wantReadmitTaskLaunched(t *testing.T, machine *supervise.Machine) {
	t.Helper()
	c := machine.Claim()
	if c.State != supervise.StateLaunching || c.Locator == nil || len(c.LaunchFailureTimes) != 0 {
		t.Fatalf("%s is %s over %+v counting the failed launches %v, want launching a process with none counted", c.Token, c.State, c.Locator, c.LaunchFailureTimes)
	}
}

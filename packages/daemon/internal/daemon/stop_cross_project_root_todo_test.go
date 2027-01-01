package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/ghbranch"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

// The shape of the live composed run's tree-stop grandchild: xpRoot is this project's issue and
// the root of its own local tree, a child of xpParent in ACME, which is a child of xpStopped. A
// person's backlog of xpStopped reaches xpRoot only as its own issue.stopped notice (R36), so this
// daemon holds it stopped by xpStopped. A stopped root resumes only on a person's todo of its own,
// so that todo must restart it: queued as a root at its next generation, named by the todo's
// sequence, then admitted. A todo older than the stop notice on xpRoot's own log keeps it held.
const (
	xpRoot          = "LEGION-540"
	xpParent        = "ACME-2"
	xpStopped       = "ACME-1"
	xpBySeq   int64 = 14
)

type xpRig struct {
	t       *testing.T
	pool    *store.Pool
	board   *xpBoard
	w       *workflowRuntime
	queue   *taskIssueQueue
	engine  *workflow.Engine
	passes  int
	stopped *record.Issue
}

// xpShape is what the live run's OTHER-2 may carry beyond a plain local root: a snapshot parent
// that names ACME-2's task binding it, and the task custody of its own local task, whose grant a
// release closed (Dispatch's release/close of local@1 at 07:32:50.043, before the person's todo).
// launchUnended adds Dispatch's launch 1 of that attempt, which no ended local launch proves.
// recordTodo is the record of the live tree-stop run's OTHER-2 (diag-run-ddc3, finding 2): it reads
// Dispatch todo at its cursor, and the daemon's own in_progress write after that cursor is on the
// board but never reached the record.
type xpShape struct {
	unrecorded    bool
	taskParent    bool
	closedGrant   bool
	launchUnended bool
	recordTodo    bool
}

// xpBoard answers xpRoot's snapshot with its task slots and attempts.
type xpBoard struct {
	*gcBoard
	tasks    []dispatch.WorkflowTaskSlot
	attempts []dispatch.WorkflowAttempt
}

func (b *xpBoard) WorkflowSnapshot(ctx context.Context, key string) (dispatch.WorkflowSnapshot, error) {
	snapshot, err := b.gcBoard.WorkflowSnapshot(ctx, key)
	if err == nil && key == xpRoot {
		// The live work view of OTHER-2 before the todo: admission eligible, its local task's attempt.
		snapshot.Admission.Eligible = true
		snapshot.Tasks, snapshot.Attempts = b.tasks, b.attempts
	}
	return snapshot, err
}

func newXPRig(t *testing.T, shape xpShape) *xpRig {
	t.Helper()
	pool, records := isolatedOutboxPool(t), record.NewStore()
	board := &xpBoard{gcBoard: &gcBoard{issues: map[string]*gcBoardIssue{}, events: map[gcEventKey]json.RawMessage{}, nextID: 7000}}
	parent, dispatchStatus := xpParent, "in_progress"
	if shape.recordTodo {
		dispatchStatus = "todo"
	}
	if !shape.unrecorded {
		putOutboxIssue(t, pool, records, record.Issue{Key: xpRoot, Tree: xpRoot, Parent: &parent, Project: "LEGION", Title: xpRoot,
			Repo: gcRepo, DefaultBranch: "main", GitHubRepo: gcRepo, Phase: phase.Implementing, Generation: 1, Status: "in_progress",
			DispatchStatus: dispatchStatus, Rank: "Y", LastDispatchSeq: 1, HandedOver: true})
		if _, err := pool.Exec(t.Context(), `insert into slots (issue, index, admitted_at) values ($1, 0, now())`, xpRoot); err != nil {
			t.Fatalf("seed the admission slot of %s: %v", xpRoot, err)
		}
		gcClaim(t, pool, xpRoot, xpRoot)
	}
	board.put(xpStopped, "in_progress", "", true)
	board.put(xpParent, "in_progress", xpStopped, true)
	board.put(xpRoot, "in_progress", xpParent, true)
	board.issues[xpRoot].taskParent = shape.taskParent
	if shape.recordTodo {
		board.store(xpRoot, "issue.updated", dispatch.Actor{Kind: "session", ID: dispatch.DaemonSession(xpRoot)}, map[string]any{"key": xpRoot,
			"title": xpRoot, "status": "in_progress", "rank": "Y", "labels": []string{dispatch.LegionLabel}, "resolved_repo": gcRepo,
			"changed": []string{"status"}, "parent": xpParent})
	}
	if shape.closedGrant || shape.launchUnended {
		var team string
		if err := pool.QueryRow(t.Context(), `insert into task_issue_custody (issue) values ($1) returning team_run::text`, xpRoot).Scan(&team); err != nil {
			t.Fatalf("seed the task custody of %s: %v", xpRoot, err)
		}
		const attempt = "6f1f6a52-0d43-4a39-9b0c-2f5b8c1d0a01"
		closed := time.Now()
		board.tasks = []dispatch.WorkflowTaskSlot{{ID: "slot-local", Key: "local", Role: "implementer", Attempt: attempt,
			TeamRun: team, ReleaseID: "0b7c1e7e-5c1a-4f0e-8d55-7e2b8f9a3c02", ClosedAt: &closed}}
		if shape.launchUnended {
			board.attempts = []dispatch.WorkflowAttempt{{ID: attempt, TaskKey: "local", TeamRun: team, Current: true,
				Definition: dispatch.WorkflowTask{ID: "local", Role: "implementer"}, Launches: []dispatch.WorkflowLaunch{{Number: 1}}}}
		}
	}

	engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories,
		Steps: config.DesignGateRootIssues.Steps()}, quietLogger(), workflowtest.Core)
	admission := admit.New(records, engine, 2, "LEGION", quietLogger())
	handlers := admit.Handlers(records, "LEGION", engine, admission)
	repos := newRepositories("LEGION", ghrepo.Renames{})
	repos.fill(ghrepo.MustParse(gcRepo))
	branches := newDefaultBranches(roleTokens{}, repos, "", defaultBranchTTL, time.Now)
	branches.read[gcRepo] = defaultBranchRead{repository: ghbranch.Repository{Name: ghrepo.MustParse(gcRepo), DefaultBranch: "main"}, at: time.Now()}
	w := &workflowRuntime{pool: pool, bootStore: openOutboxStore(t, pool), records: records, admission: admission, engine: engine,
		handlers: handlers, repositories: repos, defaultBranches: branches, dispatch: board, dispatchProject: "LEGION", projectID: "legion",
		bootID: "cross-project-root", log: quietLogger(), now: time.Now}
	queue, err := newTaskIssueQueue(w, board, func(context.Context, dispatch.WorkflowSnapshot) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	life, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	queue.life, queue.lifecycleHandlers = life, handlers
	w.taskIssues, w.life = queue, life
	return &xpRig{t: t, pool: pool, board: board, w: w, queue: queue, engine: engine}
}

// read hands a notification to the issue worker as the consumer does and waits for it and for every
// read it woke.
func (r *xpRig) read(hint intake.IssueHint) {
	r.t.Helper()
	done := make(chan error, 1)
	if !r.queue.offer(r.t.Context(), hint, func(err error) { done <- err }) {
		r.t.Fatalf("the issue worker refused the read of %s (kind %q, event %d)", hint.Issue, hint.Kind, hint.Event)
	}
	select {
	case err := <-done:
		if err != nil {
			r.t.Fatalf("the issue worker's read of %s (kind %q, event %d, revision %d): %v", hint.Issue, hint.Kind, hint.Event, hint.Revision, err)
		}
	case <-time.After(time.Minute):
		r.t.Fatalf("the issue worker did not finish its read of %s within a minute", hint.Issue)
	}
	r.settle()
}

func (r *xpRig) pass() {
	r.t.Helper()
	r.passes++
	if _, err := r.w.applyOwedAdmissionPass(r.t.Context(), fmt.Sprintf("cross-project-root-%d", r.passes), intake.OwedPass{Since: time.Now()}); err != nil {
		r.t.Fatalf("admission pass %d: %v", r.passes, err)
	}
}

// notice stores the issue.stopped event Dispatch writes on xpRoot for the person's backlog of
// xpStopped, without delivering it.
func (r *xpRig) notice() intake.IssueHint {
	return r.board.store(xpRoot, intake.StopReachedEventType, gcPerson, map[string]any{"by": xpStopped, "by_seq": xpBySeq, "cause": "backlog"})
}

// todo stores the person's own move of xpRoot back to todo, without delivering it.
func (r *xpRig) todo() intake.IssueHint {
	changed := []string{"status"}
	r.board.mu.Lock()
	if r.board.issues[xpRoot].status == record.DoneStatus {
		changed = append(changed, "closed_at")
	}
	r.board.mu.Unlock()
	r.board.setStatus(xpRoot, "todo")
	return r.board.store(xpRoot, "issue.updated", gcPerson, map[string]any{"key": xpRoot, "title": xpRoot, "status": "todo", "rank": "Y",
		"labels": []string{dispatch.LegionLabel}, "resolved_repo": gcRepo, "changed": changed, "parent": xpParent})
}

// closeLinger delivers the linger's end, as the outbox's linger wake does once its time is past.
func (r *xpRig) closeLinger() {
	r.t.Helper()
	got := r.issue()
	if !got.Lingers() {
		r.t.Fatalf("premise: %s after the stop does not linger: %+v", xpRoot, got)
	}
	if _, err := intake.ApplyFact(r.t.Context(), r.pool, "outbox", workflow.LingerEventID(xpRoot, got.Generation),
		intake.LingerExpired{Issue: xpRoot, Generation: got.Generation}, r.w.handlers...); err != nil {
		r.t.Fatalf("the linger's end of %s: %v", xpRoot, err)
	}
}

func (r *xpRig) issue() record.Issue {
	r.t.Helper()
	got := readIssue(r.t, r.pool, xpRoot)
	if got == nil {
		r.t.Fatalf("%s has no record", xpRoot)
	}
	return *got
}

func (r *xpRig) slotted() bool {
	r.t.Helper()
	var held bool
	if err := r.pool.QueryRow(r.t.Context(), `select exists (select 1 from slots where issue = $1)`, xpRoot).Scan(&held); err != nil {
		r.t.Fatalf("read the slot of %s: %v", xpRoot, err)
	}
	return held
}

// stop delivers the stop notice and holds xpRoot to it as the live run's OTHER daemon logged: stopped
// by xpStopped, out of the workflow, its tree lingering; then the linger closes the tree where
// lingerCloses is set, and an admission pass releases its slot.
func (r *xpRig) stop(notice intake.IssueHint, lingerCloses bool) {
	r.t.Helper()
	r.read(notice)
	got := r.issue()
	if got.StoppedBy != xpStopped || record.InWorkflow(got) || !got.Lingers() {
		r.t.Fatalf("premise: %s after the stop notice of %s stands stopped by %q, in the workflow %t, lingering %t; want it stopped by %s, out of "+
			"the workflow, its tree lingering", xpRoot, xpStopped, got.StoppedBy, record.InWorkflow(got), got.Lingers(), xpStopped)
	}
	if lingerCloses {
		r.closeLinger()
	}
	r.pass()
	if r.slotted() {
		r.t.Fatalf("premise: %s keeps its admission slot after the stop and an admission pass", xpRoot)
	}
	stopped := r.issue()
	r.stopped = &stopped
}

func TestATodoOlderThanTheStopNoticeKeepsTheLocalRootUnderAnotherProjectHeld(t *testing.T) {
	t.Parallel()
	r := newXPRig(t, xpShape{})
	todo := r.todo()
	notice := r.notice()
	r.stop(notice, true)
	r.read(todo)
	got := r.issue()
	if got.StoppedBy != xpStopped || got.Generation != r.stopped.Generation || got.Readmitted() != nil && got.Readmitted().Seq == todo.Revision {
		t.Fatalf("%s after the late delivery of the todo at %d, older than the stop notice at %d, stands at generation %d (stopped at %d), "+
			"stopped by %q, re-admitted by %+v; want it still held by %s", xpRoot, todo.Revision, notice.Revision, got.Generation,
			r.stopped.Generation, got.StoppedBy, got.Readmitted(), xpStopped)
	}
	r.pass()
	if r.slotted() {
		t.Fatalf("%s, still held, took an admission slot after the older todo", xpRoot)
	}
}

func TestASessionTodoCannotClearItsParkOfARootLinkedToAnotherProject(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		lifecycle bool
	}{
		{name: "older Dispatch"},
		{name: "lifecycle snapshot", lifecycle: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newXPRig(t, xpShape{})
			ctx := t.Context()
			session := dispatch.Actor{Kind: "session", ID: "outside-session"}
			move := func(status string) intake.IssueHint {
				r.board.setStatus(xpRoot, status)
				return r.board.store(xpRoot, "issue.updated", session, map[string]any{
					"key": xpRoot, "title": xpRoot, "status": status, "rank": "Y", "labels": []string{dispatch.LegionLabel},
					"resolved_repo": gcRepo, "changed": []string{"status"}, "parent": xpParent,
				})
			}
			park, todo := move("backlog"), move("todo")
			snapshot, err := r.board.WorkflowSnapshot(ctx, xpRoot)
			if err != nil {
				t.Fatal(err)
			}
			if local := r.issue(); snapshot.Parent != nil || local.Tree != xpRoot || intake.ParentKey(local.Parent) != xpParent {
				t.Fatalf("want a root linked to %s with no task binding, got %+v and binding %+v", xpParent, local, snapshot.Parent)
			}
			if tc.lifecycle {
				actor := report.TaskLifecycleActor{Kind: session.Kind, ID: session.ID}
				snapshot.Lifecycle = &report.TaskLifecycle{
					Last: &report.TaskLifecycleEvent{ID: park.Event, Seq: park.Revision, Cause: "backlog", By: xpRoot, BySeq: park.Revision,
						Actor: actor, Status: "backlog", Parent: xpParent, Labeled: true},
					Resumed: &report.TaskLifecycleEvent{ID: todo.Event, Seq: todo.Revision, By: xpRoot, BySeq: park.Revision, ClearsSeq: park.Revision,
						Actor: actor, Status: "todo", Parent: xpParent, Labeled: true},
				}
			}
			hint := intake.IssueHint{Issue: xpRoot, Revision: todo.Revision, Reload: true}
			if err := r.queue.reconcileSnapshot(ctx, hint, snapshot, r.queue.reconcileEventReader(), 0); err != nil {
				t.Fatal(err)
			}
			got := r.issue()
			t.Logf("hold %q at %d, generation %d, readmitted at %d", got.StoppedBy, got.StopSeq, got.Generation, got.ReadmittedSeq)
			if got.StoppedBy != xpRoot || got.StopSeq != park.Revision || got.Generation != 1 || got.ReadmittedSeq != 0 {
				t.Fatalf("the session's Todo at %d must leave the root held by its park at %d", todo.Revision, park.Revision)
			}
		})
	}
}

// TestAStoppedLocalRootWhoseRecordShowsTodoRestartsOnItsOwnTodo is the live tree-stop run's OTHER-2
// (diag-run-ddc3, finding 2). Its record reads Dispatch todo, the stop notice holds it, and its tree
// lingers. The person's todo then carries a status change and no status move sequence, on a record
// that already reads todo. That todo must clear the stop, re-admit xpRoot at its next generation
// named by the todo, and an admission pass must start it.
func TestAStoppedLocalRootWhoseRecordShowsTodoRestartsOnItsOwnTodo(t *testing.T) {
	t.Parallel()
	r := newXPRig(t, xpShape{recordTodo: true})
	r.stop(r.notice(), false)
	if got := r.issue(); got.DispatchStatus != "todo" || got.LastDispatchSeq != 1 {
		t.Fatalf("premise: %s after the stop reads Dispatch %q at its cursor %d; want todo at 1, its own in_progress write unrecorded",
			xpRoot, got.DispatchStatus, got.LastDispatchSeq)
	}
	todo := r.todo()
	r.read(todo)
	got := r.issue()
	readmission := got.Readmitted()
	if got.StoppedBy != "" || readmission == nil || readmission.Seq != todo.Revision || got.Generation != r.stopped.Generation+1 {
		t.Fatalf("%s after the person's own todo at %d stands at generation %d (stopped at %d), stopped by %q, re-admitted by %+v, "+
			"phase %s, cursor %d; want its stop cleared and its re-admission at generation %d named by the todo",
			xpRoot, todo.Revision, got.Generation, r.stopped.Generation, got.StoppedBy, readmission, got.Phase, got.LastDispatchSeq,
			r.stopped.Generation+1)
	}
	// The live OTHER daemon reads a delivery rank that names the queued root; this rig has no rank
	// reader, so it seeds that decision.
	seedFixtureRank(t, r.pool, "LEGION", nil, []string{xpRoot}, nil)
	r.pass()
	if !r.slotted() {
		t.Fatalf("%s after its re-admission and an admission pass holds no admission slot: %+v", xpRoot, r.issue())
	}
}

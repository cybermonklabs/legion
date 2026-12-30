package daemon

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/core/taskgraph"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/ghbranch"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/prompts"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

const parkedRoot, parkedChild = "LEGION-207", "LEGION-208"

type parkedChildBoard struct {
	*readmitTaskBoard
	shown  dispatch.WorkflowSnapshot
	asked  int
	accept int
}

func (b *parkedChildBoard) WorkflowSnapshot(context.Context, string) (dispatch.WorkflowSnapshot, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.shown, nil
}

func (*parkedChildBoard) OutsideTaskGrants(context.Context, string) ([]dispatch.OutsideTaskGrant, error) {
	return nil, nil
}

func (b *parkedChildBoard) EventsAfter(ctx context.Context, key string, after int64) ([]json.RawMessage, error) {
	page, err := b.EventsPage(ctx, key, after)
	return page.Events, err
}

func (b *parkedChildBoard) ConfirmTaskLaunch(ctx context.Context, issue, attempt string, number uint64, binding report.Binding) (report.Confirmation, error) {
	b.mu.Lock()
	b.asked++
	refused := b.asked > b.accept
	b.mu.Unlock()
	if refused {
		return report.Confirmation{}, &dispatch.Error{Status: http.StatusConflict, Code: "RUN_REPORT_STALE"}
	}
	return b.readmitTaskBoard.ConfirmTaskLaunch(ctx, issue, attempt, number, binding)
}

func (b *parkedChildBoard) confirmations() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.asked
}

type parkedChildRig struct {
	*readmitTaskRig
	parked *parkedChildBoard
	passes int
}

func newParkedChildRig(t *testing.T) *parkedChildRig {
	t.Helper()
	ctx, under := t.Context(), parkedRoot
	pool, records := isolatedOutboxPool(t), record.NewStore()
	issue := record.Issue{Key: parkedRoot, Repo: secondDeathRepo, DefaultBranch: "main", GitHubRepo: secondDeathRepo, Project: "LEGION",
		Tree: parkedRoot, Title: "Root", Phase: phase.Implementing, Generation: 1, Status: "in_progress", DispatchStatus: "in_progress",
		Rank: "U", LastDispatchSeq: 5, HandedOver: true}
	putOutboxIssue(t, pool, records, issue)
	issue.Key, issue.Title, issue.Parent, issue.Rank = parkedChild, "Child", &under, "V"
	putOutboxIssue(t, pool, records, issue)
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := records.PutSlot(ctx, tx, record.Slot{Issue: parkedRoot, Index: 0, AdmittedAt: time.Now()}); err != nil {
			return err
		}
		return records.PutSlot(ctx, tx, record.Slot{Issue: parkedChild, Index: 1, AdmittedAt: time.Now()})
	}); err != nil {
		t.Fatalf("put slots: %v", err)
	}
	st := outboxTreeStore(t, pool, parkedRoot)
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
	admission := admit.New(records, engine, 3, "LEGION", quietLogger())
	handlers := admit.Handlers(records, "LEGION", engine, admission)
	repos := newRepositories("LEGION", ghrepo.Renames{})
	repos.fill(ghrepo.MustParse(secondDeathRepo))
	branches := newDefaultBranches(roleTokens{}, repos, "", defaultBranchTTL, time.Now)
	branches.read[secondDeathRepo] = defaultBranchRead{repository: ghbranch.Repository{Name: ghrepo.MustParse(secondDeathRepo), DefaultBranch: "main"}, at: time.Now()}
	workspace := "worktree"
	board := &parkedChildBoard{readmitTaskBoard: newReadmitTaskBoard("LEGION"), accept: 1}
	board.placement = report.Placement{Workspace: workspace, PlaceKey: parkedChild + "/" + readmitTaskKey,
		Repository: secondDeathRepo, PullRequest: secondDeathPull, Revision: secondDeathHead}
	w := &workflowRuntime{pool: pool, bootStore: st, dispatch: board, dispatchProject: "LEGION", projectID: issues.project,
		outbox: &outbox{supervisor: issues.sup}, records: records, engine: engine, admission: admission, handlers: handlers,
		repositories: repos, defaultBranches: branches, bootID: "parked-child", log: quietLogger(), now: time.Now}
	queue, err := newTaskIssueQueue(w, board, func(context.Context, dispatch.WorkflowSnapshot, intake.IssueHint) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	life, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	queue.life, queue.ready, queue.lifecycleHandlers = life, make(chan struct{}), handlers
	w.taskIssues, w.life = queue, life
	r := &parkedChildRig{parked: board, readmitTaskRig: &readmitTaskRig{t: t, ctx: ctx, root: parkedChild, st: st, rt: issues.rt, sup: issues.sup,
		board: board.readmitTaskBoard, w: w, queue: queue,
		snapshot: dispatch.WorkflowSnapshot{Issue: parkedChild, Project: "LEGION", Open: true, Status: "in_progress", Revision: 5,
			Parent:       &dispatch.WorkflowTaskReference{Issue: parkedRoot, TaskKey: "default/child"},
			PullRequests: []dispatch.WorkflowPull{{Repository: secondDeathRepo, Number: secondDeathPull, Head: secondDeathHead}}},
		definition: dispatch.WorkflowTask{ID: readmitTaskKey, Role: "implementer", Agent: "implementer", Workspace: &workspace,
			Repository: secondDeathRepo, PullRequest: secondDeathPull}}}
	board.shown = r.snapshot
	return r
}

func (r *parkedChildRig) shows(status string, revision int64) dispatch.WorkflowSnapshot {
	r.t.Helper()
	launch := r.saved()
	attempt := r.attempt
	attempt.Launches = []dispatch.WorkflowLaunch{{Number: launch.Launch, BindingID: launch.BindingID, Placement: &r.board.placement,
		ReportWriteRoute: report.DurableWriteRoute}}
	slot := dispatch.WorkflowTaskSlot{ID: readmitTaskKey, Key: readmitTaskKey, Role: "implementer", TeamRun: attempt.TeamRun, Attempt: attempt.ID,
		LaunchReady: true, ReadinessRevision: r.revision}
	if slices.Contains(r.board.releasedAttempts(), attempt.ID) {
		at := time.Now()
		slot.ClosedAt, slot.LaunchReady, attempt.Current = &at, false, false
	}
	shown := r.snapshot
	shown.Status, shown.Revision = status, revision
	shown.Admission = dispatch.WorkflowAdmission{Eligible: true}
	shown.Plan = &dispatch.WorkflowPlan{Tasks: []dispatch.WorkflowTask{r.definition}}
	shown.Tasks, shown.Attempts = []dispatch.WorkflowTaskSlot{slot}, []dispatch.WorkflowAttempt{attempt}
	r.parked.mu.Lock()
	r.parked.shown = shown
	r.parked.mu.Unlock()
	return shown
}

func (r *parkedChildRig) saved() store.SavedTaskLaunch {
	r.t.Helper()
	rows, err := r.st.TaskLaunches(r.ctx, parkedChild, readmitTaskKey)
	if err != nil || len(rows) != 1 {
		r.t.Fatalf("launch rows of %s = %+v, %v; want one", parkedChild, rows, err)
	}
	return rows[0]
}

func (r *parkedChildRig) record() record.Issue {
	r.t.Helper()
	return *readIssue(r.t, r.w.pool, parkedChild)
}

func (r *parkedChildRig) decide(status string, revision int64) {
	r.t.Helper()
	shown := r.shows(status, revision)
	local, err := r.w.readLocalTaskIssueFacts(r.ctx, parkedChild)
	if err != nil {
		r.t.Fatal(err)
	}
	facts, slots, _ := taskGraphInputs(shown, local, r.attempt.TeamRun, time.Now())
	for _, action := range taskgraph.Decide(facts) {
		var err error
		switch action.Kind {
		case taskgraph.Launch:
			err = r.w.launchSelectedTask(r.ctx, shown, slots[action.Task])
		case taskgraph.Release:
			err = r.w.releaseSelectedTask(r.ctx, shown, slots[action.Task])
		}
		r.t.Logf("%s at %d: action %d on %s returned %v", status, revision, action.Kind, action.Task, err)
	}
	testwait.Returns(r.t, "the worker's decisions in flight to end", r.worker().Wait)
}

func (r *parkedChildRig) listed(seq int64) {
	r.t.Helper()
	under := parkedRoot
	r.shows("todo", seq)
	summary := dispatch.IssueSummary{Key: parkedChild, ResolvedRepo: secondDeathRepo, Title: "Child", Status: "todo", Rank: "V", Parent: &under, LastSeq: seq}
	if err := r.w.reconcileTaskAdmission(r.ctx, []dispatch.IssueSummary{summary}, true); err != nil {
		r.t.Fatalf("the listing of %s at %d: %v", parkedChild, seq, err)
	}
	r.passes++
	if _, err := r.w.applyOwedAdmissionPass(r.ctx, "parked-child-"+time.Now().Format(time.RFC3339Nano), intake.OwedPass{Since: time.Now()}); err != nil {
		r.t.Fatalf("the admission pass after the listing: %v", err)
	}
}

func (r *parkedChildRig) tell(what string) {
	r.t.Helper()
	got, launch := r.record(), r.saved()
	r.t.Logf("%s: %s at %s/%s, generation %d, re-admitted at %d, sequence %d, stopped by %q; released %v; launch ended %t, claim %s; Dispatch asked %d times",
		what, got.Key, got.Phase, got.Status, got.Generation, got.ReadmittedSeq, got.LastDispatchSeq, got.StoppedBy,
		r.board.releasedAttempts(), launch.EndedAt != nil, r.worker().Claim().State, r.parked.confirmations())
}

func TestAParkedChildListedBackAtTodoLeavesNoLaunchThatDispatchRefusesForGood(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name         string
		listingFirst bool
	}{
		{name: "the listing first", listingFirst: true},
		{name: "control: the events first"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newParkedChildRig(t)
			r.take()
			r.launch()
			r.tell("the launch Dispatch stored, refused before its process starts")
			if asked := r.parked.confirmations(); asked != 2 || r.saved().EndedAt != nil || len(r.rt.CallsOf("Spawn")) != 0 {
				t.Fatalf("premise: Dispatch was asked %d times, the launch ended at %v, %d processes started; want 2, an open launch and none",
					asked, r.saved().EndedAt, len(r.rt.CallsOf("Spawn")))
			}

			at := r.record()
			_, park := r.board.move(t, at, "backlog")
			at.LastDispatchSeq = park.Revision
			_, todo := r.board.move(t, at, "todo")

			events := func() {
				t.Helper()
				for _, hint := range []intake.IssueHint{park, todo} {
					status, revision := "todo", todo.Revision
					if !tc.listingFirst && hint == park {
						status, revision = "backlog", park.Revision
					}
					for try := range 3 {
						r.shows(status, revision)
						err := r.queue.reconcile(r.ctx, hint)
						r.t.Logf("the event at %d, read while Dispatch shows %s at %d, try %d, returned %v", hint.Revision, status, revision, try, err)
						r.tell("after that event")
						r.decide(status, revision)
						if err == nil {
							break
						}
					}
				}
			}
			if tc.listingFirst {
				r.listed(todo.Revision)
				r.tell("after the listing")
				if got := r.record(); got.Generation != 1 {
					t.Errorf("the listing started run %d of %s before the park was taken, want it left to its events", got.Generation, parkedChild)
				}
				events()
			} else {
				events()
				r.listed(todo.Revision)
			}
			r.tell("after the park, the todo and the listing")
			if err := store.Transact(r.ctx, r.w.pool, func(ctx context.Context, tx pgx.Tx) error {
				_, err := tx.Exec(ctx, `update issues set status = 'in_progress', dispatch_status = 'in_progress' where key = $1`, parkedChild)
				return err
			}); err != nil {
				t.Fatal(err)
			}
			before := r.parked.confirmations()
			for range 3 {
				r.decide("in_progress", todo.Revision+1)
			}
			r.tell("after three passes of the new run")

			got := r.record()
			if got.StoppedBy != "" || got.Generation < 2 {
				t.Fatalf("%s stands at generation %d, stopped by %q; want its new run", parkedChild, got.Generation, got.StoppedBy)
			}
			if asked := r.parked.confirmations() - before; asked != 0 || r.saved().EndedAt == nil || len(r.board.releasedAttempts()) == 0 {
				t.Errorf("the new run asked Dispatch %d more times for the launch of the parked run; it ended at %v, released attempts %v; want it released, ended and asked for no more",
					asked, r.saved().EndedAt, r.board.releasedAttempts())
			}
		})
	}
}

package daemon

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/dispatchwire/report"
	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/core/taskgraph"
	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/ghbranch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/ghrepo"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

const parkedLaunchRoot, parkedLaunchChild = "LEGION-207", "LEGION-208"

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
}

func newParkedChildRig(t *testing.T) *parkedChildRig {
	t.Helper()
	under := parkedLaunchRoot
	root := record.Issue{Key: parkedLaunchRoot, Repo: secondDeathRepo, DefaultBranch: "main", GitHubRepo: secondDeathRepo, Project: "LEGION",
		Tree: parkedLaunchRoot, Title: "Root", Phase: phase.Implementing, Generation: 1, Status: "in_progress", DispatchStatus: "in_progress",
		Rank: "U", LastDispatchSeq: 5, HandedOver: true}
	child := root
	child.Key, child.Title, child.Parent, child.Rank = parkedLaunchChild, "Child", &under, "V"
	r := &parkedChildRig{readmitTaskRig: newReadmitTaskRigOf(t, 3, root, child)}
	r.snapshot.Revision, r.snapshot.Labeled = 5, false
	r.snapshot.Parent = &dispatch.WorkflowTaskReference{Issue: parkedLaunchRoot, TaskKey: "default/child"}
	r.parked = &parkedChildBoard{readmitTaskBoard: r.board, shown: r.snapshot, accept: 1}

	repos := newRepositories("LEGION", ghrepo.Renames{})
	repos.fill(ghrepo.MustParse(secondDeathRepo))
	branches := newDefaultBranches(roleTokens{}, repos, "", defaultBranchTTL, time.Now)
	branches.read[secondDeathRepo] = defaultBranchRead{repository: ghbranch.Repository{Name: ghrepo.MustParse(secondDeathRepo), DefaultBranch: "main"}, at: time.Now()}
	r.w.dispatch, r.w.repositories, r.w.defaultBranches, r.w.bootID = r.parked, repos, branches, "parked-child"
	r.w.handlers = r.queue.lifecycleHandlers
	queue, err := newTaskIssueQueue(r.w, r.parked, func(context.Context, dispatch.WorkflowSnapshot) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	life, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	queue.life, queue.ready, queue.lifecycleHandlers = life, make(chan struct{}), r.w.handlers
	r.queue, r.w.taskIssues, r.w.life = queue, queue, life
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
	rows, err := r.st.TaskLaunches(r.ctx, parkedLaunchChild, readmitTaskKey)
	if err != nil || len(rows) != 1 {
		r.t.Fatalf("launch rows of %s = %+v, %v; want one", parkedLaunchChild, rows, err)
	}
	return rows[0]
}

func (r *parkedChildRig) record() record.Issue {
	r.t.Helper()
	return *readIssue(r.t, r.w.pool, parkedLaunchChild)
}

func (r *parkedChildRig) decide(status string, revision int64) {
	r.t.Helper()
	shown := r.shows(status, revision)
	local, err := r.w.readLocalTaskIssueFacts(r.ctx, parkedLaunchChild)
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
	under := parkedLaunchRoot
	r.shows("todo", seq)
	summary := dispatch.IssueSummary{Key: parkedLaunchChild, ResolvedRepo: secondDeathRepo, Title: "Child", Status: "todo", Rank: "V", Parent: &under, LastSeq: seq}
	if err := r.w.reconcileTaskAdmission(r.ctx, []dispatch.IssueSummary{summary}, true); err != nil {
		r.t.Fatalf("the listing of %s at %d: %v", parkedLaunchChild, seq, err)
	}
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
					t.Errorf("the listing started run %d of %s before the park was taken, want it left to its events", got.Generation, parkedLaunchChild)
				}
				events()
			} else {
				events()
				r.listed(todo.Revision)
			}
			r.tell("after the park, the todo and the listing")
			if err := store.Transact(r.ctx, r.w.pool, func(ctx context.Context, tx pgx.Tx) error {
				_, err := tx.Exec(ctx, `update issues set status = 'in_progress', dispatch_status = 'in_progress' where key = $1`, parkedLaunchChild)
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
				t.Fatalf("%s stands at generation %d, stopped by %q; want its new run", parkedLaunchChild, got.Generation, got.StoppedBy)
			}
			if asked := r.parked.confirmations() - before; asked != 0 || r.saved().EndedAt == nil || len(r.board.releasedAttempts()) == 0 {
				t.Errorf("the new run asked Dispatch %d more times for the launch of the parked run; it ended at %v, released attempts %v; want it released, ended and asked for no more",
					asked, r.saved().EndedAt, r.board.releasedAttempts())
			}
		})
	}
}

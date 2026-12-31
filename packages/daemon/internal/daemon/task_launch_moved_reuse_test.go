package daemon

import (
	"cmp"
	"context"
	"errors"
	"io"
	"maps"
	"net/http"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/taskway"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
	"github.com/sjawhar/legion/daemon/internal/wait"
)

// A child's task worker comes back in the tree the child moves to while the task launches. The worker may
// be one that an earlier task of the child left ready, which the launch keeps, or a new one. When the child
// moved before the launch, the launch ends the kept worker in the tree the child left before it confirms
// anything, and its next pass starts the task's first launch in the child's tree. When the child moves while
// Dispatch confirms the launch, the launch starts nothing and gives the kept worker nothing in the tree the
// child left, and it charges no failed launch. The move ends a worker still there (outbox.stopElsewhere), and
// the next passes start the task in the child's tree: for the kept worker, after Dispatch retired its launch.
// An end that comes while Dispatch confirms the kept worker's session, the move's own or another, stops the
// worker at once and leaves the launch the process it saw before the confirmation, so the next passes end that
// launch and start the next one in the child's tree. That is the tree the child left where the child is back in
// it before the move's end has stopped the worker: a stop that waited would find the child at home and stop
// nothing. Where the task needs another model, Dispatch confirms the launch without the kept session, so the
// launch that finds its worker ended stays the task's first and starts at a later pass. A child that moves before
// Dispatch confirms anything, while the daemon saves the launch, takes the launch along: the worker starts in the
// child's new tree in that same pass.
// A kept worker that gets its task by command reads it in Dispatch (`dispatch task start`), where the launch saves
// its text. After the launch that the move refused, Dispatch holds no text of that launch, and the daemon tells the
// worker of no task waiting: the launch judges the child's tree before it saves the text. Where the child moves as
// the launch saves the text, the text stays with the launch until the next passes retire it, and the daemon still
// tells the worker of no task waiting: the notice judges the worker's tree as the launch does. A move's end that
// comes after the launch has read the child's tree (taskTreeHold) and before it hands the task over leaves the task
// with the ended worker and the launch bound to the process that is gone: the next passes end that launch and start
// the next one in the child's tree, and the worker holds no task of the launch that is gone (INFRA-9239 record
// 33f01ad1, gap 6).
func TestAChildsTaskWorkerComesBackInTheTreeItsIssueMovedTo(t *testing.T) {
	t.Parallel()
	const model, otherModel, repo, agent, task, moved = "test-provider/model", "test-provider/other", "acme/widgets", "same-worker", "next", "LEGION-210"
	for _, row := range []struct {
		name       string
		kept       bool
		replaced   bool
		before     bool
		atSave     bool
		moveAt     int
		stopWithin bool
		back       bool
		endWithin  bool
		byCommand  bool
		late       bool
		launch     uint64
	}{
		{name: "a kept worker, the child not moved", kept: true},
		{name: "a kept worker, the child moved before the launch", kept: true, before: true, launch: 1},
		{name: "a kept worker, the child moved during the confirmation", kept: true, moveAt: 1, launch: 2},
		{name: "a kept worker, the move's end tried before the confirmation returns", kept: true, moveAt: 1, stopWithin: true, launch: 2},
		{name: "a kept worker, the child back before the move's end has stopped it", kept: true, moveAt: 1, stopWithin: true, back: true, launch: 2},
		{name: "a kept worker the launch replaces, the move's end before the launch has stopped it", kept: true, replaced: true, moveAt: 1, stopWithin: true, launch: 1},
		{name: "a kept worker, the move's end after the launch read the child's tree", kept: true, moveAt: 1, stopWithin: true, late: true, launch: 2},
		{name: "a kept worker, another end before the confirmation returns", kept: true, moveAt: 1, endWithin: true, launch: 2},
		{name: "a kept worker that gets its task by command, the child moved during the confirmation", kept: true, moveAt: 1, byCommand: true, launch: 2},
		{name: "a kept worker that gets its task by command, the child moved as the launch saves its text", kept: true, moveAt: 2, byCommand: true, launch: 2},
		{name: "a new worker, the child moved at the last confirmation", moveAt: 2, launch: 1},
		{name: "a new worker, the child moved while the daemon saved its launch", atSave: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			st := taskCustodyTestStore(t)
			r := newIssueRig(t)
			r.sup.store, r.sup.deps.Store = st, st
			r.sup.deps.TaskClaim, r.sup.deps.TaskProcessHeld = st.HasTaskClaim, st.TaskProcessHeld
			r.sup.deps.Specs = reuseModelSpecs{specs{models: []string{model, otherModel}}}
			var beforeEnd atomic.Pointer[func()]
			r.sup.deps.BeforeStartCut = func(context.Context, supervise.RequestEnd) {
				if act := beforeEnd.Load(); act != nil {
					(*act)()
				}
			}
			if _, err := st.OpenTreeLifecycle(ctx, r.project, custodyTestIssue, treelifecycle.AuthorityWorkflow); err != nil {
				t.Fatal(err)
			}
			worker, err := claim.AgentToken(r.project, custodyTestIssue, agent)
			if err != nil {
				t.Fatal(err)
			}
			m, _, err := createPinnedForTest(t, r.sup, ctx, supervise.Claim{Token: worker, Project: r.project, Issue: custodyTestIssue,
				Tree: custodyTestIssue, Role: claim.RoleImplementer, State: supervise.StateQueued})
			if err != nil {
				t.Fatal(err)
			}
			conn := fake.NewConn()
			r.conns.Register(worker, conn)
			place := report.Placement{Workspace: "issue", PlaceKey: custodyTestIssue, Repository: repo}
			next := dispatch.WorkflowAttempt{ID: custodyTestAttempt, TaskKey: task, Current: true,
				Definition: dispatch.WorkflowTask{ID: task, Role: "implementer", Type: "implementation", Agent: agent, Model: model, Repository: repo}}
			if row.replaced {
				next.Definition.Model = otherModel
			}
			snapshot := dispatch.WorkflowSnapshot{Issue: custodyTestIssue, Project: "LEGION", Open: true}
			if row.kept {
				prior := dispatch.WorkflowTask{ID: "previous", Role: "implementer", Type: "implementation", Agent: agent, Model: model, Repository: repo}
				if err := m.Handle(withTaskLaunch(ctx, taskLaunchSpec{Definition: prior, Placement: place}), supervise.RequestSpawn{Claim: worker}); err != nil {
					t.Fatal(err)
				}
				r.sayReady(worker, m)
				if err := m.Handle(ctx, supervise.StreamAnswered{Claim: worker, Generation: m.Claim().Generation, Model: model}); err != nil {
					t.Fatal(err)
				}
				snapshot.Attempts = append(snapshot.Attempts, recordReadyTaskLaunch(t, st, m.Claim(), prior, &place))
			}
			if _, err := st.Pool().Exec(ctx, `insert into issues (key, project, tree, title, phase, generation, status, rank, last_dispatch_seq)
				values ($1, 'LEGION', $1, 'Root', 'implementing', 1, 'in_progress', 'AZ', 1)`, moved); err != nil {
				t.Fatal(err)
			}
			take, err := st.ReserveTaskTake(ctx, custodyTestIssue, task, 5)
			if err != nil {
				t.Fatal(err)
			}
			if err := st.RecordTaskTake(ctx, take, custodyTestAttempt); err != nil {
				t.Fatal(err)
			}
			next.TeamRun = take.TeamRun
			snapshot.Attempts = append([]dispatch.WorkflowAttempt{next}, snapshot.Attempts...)
			client := &movedTaskClient{st: st, team: take.TeamRun, revision: 6, sessions: map[uint64]string{}, retired: map[uint64]bool{}}
			if row.before {
				if _, err := st.Pool().Exec(ctx, `update issues set tree = $2, parent = $2 where key = $1`, custodyTestIssue, moved); err != nil {
					t.Fatal(err)
				}
			}
			if row.atSave {
				if _, err := st.Pool().Exec(ctx, `create function move_child_at_its_launch() returns trigger language plpgsql as $$
					begin update issues set tree = '`+moved+`', parent = '`+moved+`' where key = new.issue; return new; end $$;
					create trigger move_child_at_its_launch after insert on task_agent_launches for each row execute function move_child_at_its_launch()`); err != nil {
					t.Fatal(err)
				}
			}
			if row.moveAt > 0 {
				client.moveAt, client.moveTo = row.moveAt, moved
			}
			if row.late {
				// No hook runs between taskTreeHold and the hand-over. The move's end comes at the confirmation and the
				// move's issue row after the launch pass, so taskTreeHold reads the tree the child is still in, as it
				// does just before the move.
				client.moveTo = ""
			}
			slot := dispatch.WorkflowTaskSlot{ID: task, Key: task, TeamRun: take.TeamRun, Attempt: custodyTestAttempt, ReadinessRevision: 6, LaunchReady: true}
			ob := &outbox{supervisor: r.sup, pool: st.Pool(), records: record.NewStore(), trees: st, project: r.project, log: quietLogger(), now: time.Now}
			w := &workflowRuntime{pool: st.Pool(), bootStore: st, dispatch: client, dispatchProject: "LEGION", projectID: r.project, outbox: ob}
			var texts *movedTaskTexts
			var notices *taskwayNotices
			var told []notify.Message
			if row.byCommand {
				registry := taskway.NewRegistry()
				registry.Ordered(worker, taskway.Run{Generation: m.Claim().Generation, PodUID: "pod-by-command"})
				runs := newTaskwayRuns()
				runs.serve(taskway.NewAgents(), registry, func(claim.Token, supervise.Event) bool { return true }, &endRecorder{}, time.Now, quietLogger())
				texts = &movedTaskTexts{movedTaskClient: client, saved: map[uint64]*report.SavedTaskText{}}
				w.agentRuns, w.dispatch = runs, texts
				notices = newTaskwayNotices(registry, taskway.NewAgents(), st, texts, w.taskWorkHold, nobodyWaits,
					func(_ context.Context, msg notify.Message) error {
						told = append(told, msg)
						return nil
					}, "LEGION", time.Now, quietLogger())
			}
			home := moved
			if row.back {
				home = custodyTestIssue
			}
			var within struct {
				err   error
				stops int
				state supervise.ClaimState
			}
			if row.stopWithin {
				client.during = func(ctx context.Context) {
					stops := len(r.rt.CallsOf("Stop"))
					if row.back {
						comeBack := sync.OnceFunc(func() {
							if _, err := st.Pool().Exec(ctx, `update issues set tree = key, parent = null, generation = generation + 2 where key = $1`, custodyTestIssue); err != nil {
								t.Error(err)
							}
						})
						beforeEnd.Store(&comeBack)
						stop := mustOutboxRow(t, custodyTestIssue, record.SuperviseRequest{Op: "end_session", Tree: custodyTestIssue,
							Role: claim.RoleImplementer, Claim: worker, Generation: 1, Reason: "the child moved"}, time.Now())
						within.err = ob.execute(ctx, stop)
						comeBack()
						if errors.Is(within.err, wait.ErrWaiting) {
							within.err = ob.execute(ctx, stop)
						}
					} else {
						within.err = ob.stopElsewhere(ctx, record.Issue{Key: custodyTestIssue, Tree: moved})
					}
					within.stops, within.state = len(r.rt.CallsOf("Stop"))-stops, m.Claim().State
				}
			}
			if row.endWithin {
				client.during = func(ctx context.Context) {
					stops := len(r.rt.CallsOf("Stop"))
					_, within.err = endClaim(ctx, m, supervise.RequestEnd{Claim: worker, Reason: "an end that is not the move's"})
					within.stops, within.state = len(r.rt.CallsOf("Stop"))-stops, m.Claim().State
				}
			}
			held, prompts, earlier := m.Claim(), len(conn.Prompts()), movedTaskMark(r.rt)

			err = w.launchSelectedTask(ctx, snapshot, slot)
			testwait.Returns(t, "the first launch to settle", m.Wait)
			first := movedTaskStarts(r.rt, earlier)
			t.Logf("the first launch answered %v after %d confirmations, started workers in trees %v and gave the worker %d prompts",
				err, client.count(), movedTaskTrees(first), len(conn.Prompts())-prompts)
			if row.atSave {
				if err != nil || !slices.Equal(movedTaskTrees(first), []string{moved}) || m.Claim().Tree != moved || m.Claim().Budgets.LaunchFailures != 0 {
					t.Errorf("with the child moved while the daemon saved the launch, the launch answered %v, started workers in trees %v, left the claim in tree %s and charged %d launch failures, want <nil>, one start in %s, the claim there and no charge",
						err, movedTaskTrees(first), m.Claim().Tree, m.Claim().Budgets.LaunchFailures, moved)
				}
				return
			}
			if !row.before && row.moveAt == 0 {
				testwait.Returns(t, "the kept worker to take the task", m.Wait)
				if got := len(conn.Prompts()) - prompts; err != nil || got != 1 || len(first) != 0 || m.Claim().Tree != custodyTestIssue {
					t.Errorf("with the child in its own tree the launch answered %v, gave the kept worker %d prompts, started workers in trees %v and left it in tree %s, want <nil>, 1, none and %s",
						err, got, movedTaskTrees(first), m.Claim().Tree, custodyTestIssue)
				}
				return
			}
			if row.before && (len(first) != 0 || len(conn.Prompts()) != prompts || len(r.rt.CallsOf("Stop")) != 1) {
				t.Errorf("with the child moved before the launch the first launch started workers in trees %v, gave the kept worker %d prompts and stopped %d processes, want no start, no prompt and the kept worker stopped",
					movedTaskTrees(first), len(conn.Prompts())-prompts, len(r.rt.CallsOf("Stop")))
			}
			if row.kept && row.moveAt == 1 && len(conn.Prompts()) != prompts {
				t.Errorf("with the child moved during the confirmation the kept worker got %d prompts in the tree the child left, want none", len(conn.Prompts())-prompts)
			}
			if row.byCommand {
				saved, _, readErr := st.LatestTaskLaunch(ctx, custodyTestIssue, task, custodyTestAttempt)
				notices.pass(ctx)
				c := m.Claim()
				t.Logf("after the launch that the move refused, the worker in tree %s with session %q is at generation %d; launch %d is at process generation %d with session %q (%v); Dispatch holds task texts %+v and the daemon sent %+v",
					c.Tree, c.Session, c.Generation, saved.Launch, saved.ProcessGeneration, saved.Session, readErr, texts.held(), told)
				want := "no notice"
				if row.moveAt == 1 {
					want = "no text and no notice"
				}
				if readErr != nil || row.moveAt == 1 && len(texts.held()) != 0 || len(told) != 0 {
					t.Errorf("after the launch that the move refused, Dispatch holds task texts for launches %v and the daemon told the worker in the tree the child left %d times that its task waits, want %s",
						texts.held(), len(told), want)
				}
			}
			if row.moveAt == 2 && (len(first) != 0 || m.Claim().Budgets.LaunchFailures != 0) {
				t.Errorf("with the child moved at the last confirmation the first launch started workers in trees %v and charged %d launch failures, want no start and no charge",
					movedTaskTrees(first), m.Claim().Budgets.LaunchFailures)
			}
			if row.stopWithin || row.endWithin {
				if within.err != nil || within.stops != 1 || !supervise.RunsNothingState(within.state) {
					t.Errorf("the end that came while Dispatch confirmed the kept worker's session answered %v, stopped %d processes and left the worker %s, want <nil>, one stop and a worker that runs nothing",
						within.err, within.stops, within.state)
				}
			}
			if row.late {
				// The launch read the tree before the end and handed the task over after it: the task waits with the
				// ended worker, and the launch is bound to the process and session the end let go.
				saved, found, readErr := st.LatestTaskLaunch(ctx, custodyTestIssue, task, custodyTestAttempt)
				c := m.Claim()
				t.Logf("after the hand-over the worker is %s with locator %v and session %q, holding %+v; launch %d is at process generation %d with session %q (found %t, %v)",
					c.State, c.Locator, c.Session, c.Pending, saved.Launch, saved.ProcessGeneration, saved.Session, found, readErr)
				if err != nil || readErr != nil || !found || len(first) != 0 || saved.Launch != 1 || saved.ProcessGeneration != held.Generation ||
					saved.Session != held.Session || c.State != supervise.StateQueued || c.Locator != nil || c.Pending == nil ||
					c.Pending.TaskLaunch == nil || *c.Pending.TaskLaunch != saved.TaskLaunch {
					t.Fatalf("the launch whose worker a move ended after it read the tree answered %v and started workers in trees %v; want <nil>, no start, the task held by the ended worker and launch 1 bound to generation %d and session %q",
						err, movedTaskTrees(first), held.Generation, held.Session)
				}
				if _, err := st.Pool().Exec(ctx, `update issues set tree = $2, parent = $2 where key = $1`, custodyTestIssue, moved); err != nil {
					t.Fatal(err)
				}
			}
			if len(first) > 0 {
				r.sayReady(worker, m)
			}
			r.rt.ScriptProbe(fake.ProbeResult{Kind: runtime.Gone})
			if err := ob.stopElsewhere(ctx, record.Issue{Key: custodyTestIssue, Tree: home}); err != nil {
				t.Logf("the move's stop in the tree the child left: %v", err)
			}
			testwait.Returns(t, "the worker in the tree the child left to end", m.Wait)
			t.Logf("after the move the worker is %s in tree %s, its process ended %t", m.Claim().State, m.Claim().Tree, !m.Claim().ProcessEndedAt().IsZero())
			before := movedTaskMark(r.rt)
			for pass := 1; pass <= 4; pass++ {
				snapshot.Attempts[0].Launches = client.launches(agent, &place)
				r.rt.ScriptProbe(fake.ProbeResult{Kind: runtime.Gone})
				err := w.launchSelectedTask(ctx, snapshot, slot)
				saved, _, readErr := st.LatestTaskLaunch(ctx, custodyTestIssue, task, custodyTestAttempt)
				starts := movedTaskStarts(r.rt, before)
				t.Logf("pass %d answered %v; workers started in trees %v, the claim is %s in tree %s; launch %d at process generation %d with session %q (%v); Dispatch launches %+v",
					pass, err, movedTaskTrees(starts), m.Claim().State, m.Claim().Tree, saved.Launch, saved.ProcessGeneration, saved.Session, readErr, client.launches(agent, nil))
				if len(starts) == 0 {
					continue
				}
				var stored string
				if err := st.Pool().QueryRow(ctx, `select tree from claims where token = $1`, worker).Scan(&stored); err != nil {
					t.Fatal(err)
				}
				if trees := movedTaskTrees(starts); slices.ContainsFunc(trees, func(tree string) bool { return tree != home }) ||
					m.Claim().Tree != home || stored != home {
					t.Errorf("after the move workers started in trees %v and the claim is in tree %s, stored in tree %s, want each in the tree %s that the child is in",
						trees, m.Claim().Tree, stored, home)
				}
				if launches := client.launches(agent, nil); readErr != nil || saved.Launch != row.launch || uint64(len(launches)) != row.launch ||
					launches[0].Retired != (row.launch == 2) || launches[len(launches)-1].Retired {
					t.Errorf("the worker started for launch %d (%v) with Dispatch's launches %+v, want launch %d, with launch 1 retired only when launch 2 starts", saved.Launch, readErr, launches, row.launch)
				}
				if m.Claim().Budgets.LaunchFailures != 0 {
					t.Errorf("the claim has %d launch failures, want none", m.Claim().Budgets.LaunchFailures)
				}
				if p := m.Claim().Pending; row.late && p != nil && (p.TaskLaunch == nil || *p.TaskLaunch != saved.TaskLaunch) {
					t.Errorf("the worker started for launch %d holds the task %+v of another launch, want none but that launch's", saved.Launch, p.TaskLaunch)
				}
				return
			}
			t.Errorf("four passes after the move ended the worker in the tree the child left started no worker for the task")
		})
	}
}

// Dispatch confirms a task launch in the kept worker's session, and the daemon does not record that session: the
// answer is lost on its way back, or the write after it fails. The worker then ends and keeps its session (an end
// lets its process go). Dispatch holds the session on the launch and the saved launch holds none, so each pass
// returned at the check that the binding carries Dispatch's session, started nothing and wrote no line, while the
// worker could resume that session. The pass now resumes it for the launch, as for a launch whose session the
// daemon recorded, and records it (INFRA-9239, review 6579320973 smaller point 1).
func TestALaunchWhoseConfirmedSessionTheDaemonDidNotRecordResumesThatSession(t *testing.T) {
	t.Parallel()
	const model, repo, agent, task = "test-provider/model", "acme/widgets", "same-worker", "next"
	ctx := t.Context()
	st := taskCustodyTestStore(t)
	r := newIssueRig(t)
	r.sup.store, r.sup.deps.Store = st, st
	r.sup.deps.TaskClaim, r.sup.deps.TaskProcessHeld = st.HasTaskClaim, st.TaskProcessHeld
	r.sup.deps.Specs = reuseModelSpecs{specs{models: []string{model}}}
	_, err := st.OpenTreeLifecycle(ctx, r.project, custodyTestIssue, treelifecycle.AuthorityWorkflow)
	if err != nil {
		t.Fatal(err)
	}
	worker, err := claim.AgentToken(r.project, custodyTestIssue, agent)
	if err != nil {
		t.Fatal(err)
	}
	m, _, err := createPinnedForTest(t, r.sup, ctx, supervise.Claim{Token: worker, Project: r.project, Issue: custodyTestIssue,
		Tree: custodyTestIssue, Role: claim.RoleImplementer, State: supervise.StateQueued})
	if err != nil {
		t.Fatal(err)
	}
	conn := fake.NewConn()
	r.conns.Register(worker, conn)
	place := report.Placement{Workspace: "issue", PlaceKey: custodyTestIssue, Repository: repo}
	prior := dispatch.WorkflowTask{ID: "previous", Role: "implementer", Type: "implementation", Agent: agent, Model: model, Repository: repo}
	if err := m.Handle(withTaskLaunch(ctx, taskLaunchSpec{Definition: prior, Placement: place}), supervise.RequestSpawn{Claim: worker}); err != nil {
		t.Fatal(err)
	}
	r.sayReady(worker, m)
	if err := m.Handle(ctx, supervise.StreamAnswered{Claim: worker, Generation: m.Claim().Generation, Model: model}); err != nil {
		t.Fatal(err)
	}
	held := m.Claim()
	previous := recordReadyTaskLaunch(t, st, held, prior, &place)
	take, err := st.ReserveTaskTake(ctx, custodyTestIssue, task, 5)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.RecordTaskTake(ctx, take, custodyTestAttempt); err != nil {
		t.Fatal(err)
	}
	next := dispatch.WorkflowAttempt{ID: custodyTestAttempt, TaskKey: task, TeamRun: take.TeamRun, Current: true,
		Definition: dispatch.WorkflowTask{ID: task, Role: "implementer", Type: "implementation", Agent: agent, Model: model, Repository: repo}}
	snapshot := dispatch.WorkflowSnapshot{Issue: custodyTestIssue, Project: "LEGION", Open: true, Attempts: []dispatch.WorkflowAttempt{next, previous}}
	client := &movedTaskClient{st: st, team: take.TeamRun, revision: 6, sessions: map[uint64]string{}, retired: map[uint64]bool{}, loseAt: 1}
	slot := dispatch.WorkflowTaskSlot{ID: task, Key: task, TeamRun: take.TeamRun, Attempt: custodyTestAttempt, ReadinessRevision: 6, LaunchReady: true}
	ob := &outbox{supervisor: r.sup, pool: st.Pool(), records: record.NewStore(), trees: st, project: r.project, log: quietLogger(), now: time.Now}
	w := &workflowRuntime{pool: st.Pool(), bootStore: st, dispatch: client, dispatchProject: "LEGION", projectID: r.project, outbox: ob, log: quietLogger()}

	prompts := len(conn.Prompts())
	lost := w.launchSelectedTask(ctx, snapshot, slot)
	testwait.Returns(t, "the launch whose answer was lost to settle", m.Wait)
	saved, found, err := st.LatestTaskLaunch(ctx, custodyTestIssue, task, custodyTestAttempt)
	if !errors.Is(lost, io.ErrUnexpectedEOF) || err != nil || !found || saved.Launch != 1 || saved.Session != "" || saved.ProcessGeneration != 0 ||
		client.launches(agent, nil)[0].Session != held.Session || len(conn.Prompts()) != prompts {
		t.Fatalf("setup: the launch whose answer was lost answered %v; launch %d holds session %q at process generation %d (found %t, %v); Dispatch's launches %+v; the worker got %d prompts; want Dispatch alone to hold session %q",
			lost, saved.Launch, saved.Session, saved.ProcessGeneration, found, err, client.launches(agent, nil), len(conn.Prompts())-prompts, held.Session)
	}
	r.rt.ScriptProbe(fake.ProbeResult{Kind: runtime.Gone})
	if _, err := endClaim(ctx, m, supervise.RequestEnd{Claim: worker, Reason: "the worker ends after the lost answer"}); err != nil {
		t.Fatal(err)
	}
	testwait.Returns(t, "the end to settle", m.Wait)
	if c := m.Claim(); c.State != supervise.StateQueued || c.Locator != nil || c.Session != held.Session {
		t.Fatalf("setup: after the end the worker is %s with locator %v and session %q, want it queued with no process and session %q", c.State, c.Locator, c.Session, held.Session)
	}

	before := movedTaskMark(r.rt)
	for pass := 1; pass <= 4; pass++ {
		snapshot.Attempts[0].Launches = client.launches(agent, &place)
		r.rt.ScriptProbe(fake.ProbeResult{Kind: runtime.Gone})
		err := w.launchSelectedTask(ctx, snapshot, slot)
		testwait.Returns(t, "the pass to settle", m.Wait)
		starts := movedTaskStarts(r.rt, before)
		saved, _, readErr := st.LatestTaskLaunch(ctx, custodyTestIssue, task, custodyTestAttempt)
		t.Logf("pass %d answered %v and started %d processes; the worker is %s; launch %d holds session %q at process generation %d (%v)",
			pass, err, len(starts), m.Claim().State, saved.Launch, saved.Session, saved.ProcessGeneration, readErr)
		if len(starts) == 0 {
			continue
		}
		resumed := cmp.Or(starts[0].Spec.ResumeSessionID, starts[0].Spec.ResumeSession)
		if err != nil || len(starts) != 1 || starts[0].Method != "Resume" || resumed != held.Session || readErr != nil || saved.Launch != 1 ||
			saved.Session != held.Session || saved.ProcessGeneration != m.Claim().Generation {
			t.Errorf("pass %d answered %v and started %d processes, the first a %s of session %q; launch %d holds session %q at process generation %d (%v); want one Resume of session %q, recorded on launch 1 with the new process",
				pass, err, len(starts), starts[0].Method, resumed, saved.Launch, saved.Session, saved.ProcessGeneration, readErr, held.Session)
		}
		return
	}
	t.Errorf("four passes after the worker ended started nothing; want one Resume of session %q for launch 1, whose session Dispatch holds", held.Session)
}

// A crash between a task worker's start and its stored locator leaves its claim launching with no process
// recorded and its launch bound to that generation, and a launcher away at the restart leaves it so. When the
// child moves, after the restart or before it, the next launch pass ends the worker in the tree the child left.
// The end must find the process first (settleBeforeMove): it adopts the process it finds, binds the launch to it
// and stops it, so the launch is not left bound to a process that no claim holds. While another launch pass has
// the worker, an end that knows no process of it waits and searches for none.
func TestAMoveDuringAnUnfinishedLaunchFindsItsProcessBeforeItEndsTheWorker(t *testing.T) {
	t.Parallel()
	const model, repo, agent, task, moved = "test-provider/model", "acme/widgets", "same-worker", "next", "LEGION-210"
	for _, row := range []struct {
		name      string
		moveFirst bool
		passHolds bool
	}{
		{name: "the daemon restarts, then the child moves"},
		{name: "the child moves, then the daemon restarts", moveFirst: true},
		{name: "a launch pass has the worker as the move's end comes", passHolds: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			st := taskCustodyTestStore(t)
			r := newIssueRig(t)
			r.sup.store, r.sup.deps.Store = st, st
			r.sup.deps.TaskClaim, r.sup.deps.TaskProcessHeld = st.HasTaskClaim, st.TaskProcessHeld
			if _, err := st.OpenTreeLifecycle(ctx, r.project, custodyTestIssue, treelifecycle.AuthorityWorkflow); err != nil {
				t.Fatal(err)
			}
			worker, err := claim.AgentToken(r.project, custodyTestIssue, agent)
			if err != nil {
				t.Fatal(err)
			}
			take, err := st.ReserveTaskTake(ctx, custodyTestIssue, task, 5)
			if err != nil {
				t.Fatal(err)
			}
			if err := st.RecordTaskTake(ctx, take, custodyTestAttempt); err != nil {
				t.Fatal(err)
			}
			launch, err := st.ReserveTaskLaunch(ctx, claim.TaskLaunch{Issue: custodyTestIssue, Task: task, Attempt: custodyTestAttempt, Launch: 1}, take.TeamRun, worker)
			if err != nil {
				t.Fatal(err)
			}
			const boot = "unfinished-moved-task-boot"
			c := supervise.Claim{Token: worker, Project: r.project, Issue: custodyTestIssue, Tree: custodyTestIssue,
				Role: claim.RoleImplementer, State: supervise.StateLaunching, Generation: 1, BootTokenHash: supervise.HashBootToken(boot)}
			if _, err := st.PutClaim(ctx, c); err != nil {
				t.Fatal(err)
			}
			if err := st.BindTaskProcess(ctx, launch, c.Generation); err != nil {
				t.Fatal(err)
			}
			running, err := r.rt.Spawn(ctx, runtime.SpawnSpec{Claim: worker, Project: r.project, Tree: custodyTestIssue, Issue: custodyTestIssue,
				Role: c.Role, Generation: c.Generation, BootToken: boot})
			if err != nil {
				t.Fatal(err)
			}
			move := func() {
				t.Helper()
				if _, err := st.Pool().Exec(ctx, `insert into issues (key, project, tree, title, phase, generation, status, rank, last_dispatch_seq)
					values ($1, 'LEGION', $1, 'Root', 'implementing', 1, 'in_progress', 'AZ', 1)`, moved); err != nil {
					t.Fatal(err)
				}
				if _, err := st.Pool().Exec(ctx, `update issues set tree = $2, parent = $2 where key = $1`, custodyTestIssue, moved); err != nil {
					t.Fatal(err)
				}
			}
			if row.moveFirst {
				move()
			}
			if unfinished, err := r.sup.restore(ctx, []supervise.Claim{c}); err != nil || len(unfinished) != 1 {
				t.Fatalf("restore the launch with no recorded process: %v, %v", unfinished, err)
			}
			m, found := r.sup.Machine(worker)
			if !found || !m.View().Claim.UnfinishedLaunch() {
				t.Fatalf("the restored claim is found %t, want a launch with no recorded process", found)
			}
			if !row.moveFirst {
				move()
			}
			next := dispatch.WorkflowAttempt{ID: custodyTestAttempt, TaskKey: task, Current: true, TeamRun: take.TeamRun,
				Definition: dispatch.WorkflowTask{ID: task, Role: "implementer", Type: "implementation", Agent: agent, Model: model, Repository: repo}}
			snapshot := dispatch.WorkflowSnapshot{Issue: custodyTestIssue, Project: "LEGION", Open: true, Attempts: []dispatch.WorkflowAttempt{next}}
			client := &movedTaskClient{st: st, team: take.TeamRun, revision: 6, numbers: []uint64{1}, sessions: map[uint64]string{}, retired: map[uint64]bool{}}
			slot := dispatch.WorkflowTaskSlot{ID: task, Key: task, TeamRun: take.TeamRun, Attempt: custodyTestAttempt, ReadinessRevision: 6, LaunchReady: true}
			ob := &outbox{supervisor: r.sup, pool: st.Pool(), records: record.NewStore(), log: quietLogger(), now: time.Now}
			w := &workflowRuntime{pool: st.Pool(), bootStore: st, dispatch: client, dispatchProject: "LEGION", projectID: r.project, outbox: ob}

			if row.passHolds {
				settled, _ := ob.launchSettle.confirm(worker)
				err := ob.stopElsewhere(ctx, record.Issue{Key: custodyTestIssue, Tree: moved})
				if !errors.Is(err, wait.ErrWaiting) || !m.View().Claim.UnfinishedLaunch() || len(r.rt.CallsOf("Stop")) != 0 {
					t.Errorf("the move's end beside a launch pass answered %v, left the worker %s and stopped %d processes, want it waiting, the launch unfinished and none stopped",
						err, m.View().Claim.State, len(r.rt.CallsOf("Stop")))
				}
				settled()
			}
			err = w.launchSelectedTask(ctx, snapshot, slot)
			testwait.Returns(t, "the move's end of the worker to settle", m.Wait)
			saved, readErr := st.ReadTaskLaunch(ctx, launch.TaskLaunch, take.TeamRun)
			stopped := slices.ContainsFunc(r.rt.CallsOf("Stop"), func(call fake.Call) bool { return call.Locator.Incarnation == running.Incarnation })
			t.Logf("the launch pass after the move answered %v; the worker is %s in tree %s; launch 1 is at generation %d with locator %+v, ended %t (%v); the process %s stopped %t",
				err, m.Claim().State, m.Claim().Tree, saved.ProcessGeneration, saved.ProcessLocator, saved.EndedAt != nil, readErr, running.Incarnation, stopped)
			if readErr != nil || saved.ProcessLocator == nil || saved.ProcessLocator.Incarnation != running.Incarnation || !stopped {
				t.Errorf("after the move's end the unfinished launch holds locator %+v (%v) and its process %s was stopped %t; want the launch bound to the process the end found, and that process stopped",
					saved.ProcessLocator, readErr, running.Incarnation, stopped)
			}
		})
	}
}

// A child's architect that exits with nothing open on its issue is started again in the tree where it exited, and that
// restart can wait there: for its timer, or for up to an hour once its launches have failed too often. When the child
// moves meanwhile, the move's end finds no process of the architect and drops the restart that waits, so the child's
// next task starts in the tree the child is in. A restart that is under way is waited for instead: the end stops the
// process it makes.
func TestAMovedChildsNextTaskStartsWhileItsArchitectsRestartWaits(t *testing.T) {
	t.Parallel()
	const model, repo, agent, task, moved = "test-provider/model", "acme/widgets", "same-worker", "next", "LEGION-210"
	for _, row := range []struct {
		name     string
		held     bool
		underWay bool
	}{
		{name: "the restart waits for its timer"},
		{name: "the restart is held after its failed launches", held: true},
		{name: "the restart is under way", underWay: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			st := taskCustodyTestStore(t)
			r := newIssueRig(t)
			r.sup.store, r.sup.deps.Store = st, st
			r.sup.deps.TaskClaim, r.sup.deps.TaskProcessHeld = st.HasTaskClaim, st.TaskProcessHeld
			r.sup.deps.Specs = restartedArchitectSpecs{reuseModelSpecs{specs{models: []string{model}}}}
			r.sup.deps.ExitAwaits = func(context.Context, supervise.Claim) (bool, error) { return false, nil }
			r.sup.deps.Timeouts.Boot, r.sup.deps.Timeouts.Probe = time.Minute, time.Minute
			if row.held || row.underWay {
				r.sup.deps.Clock = supervise.RealClock{}
			}
			if row.held {
				r.sup.deps.Limits.LaunchFailures = 1
			}
			restarting, release := make(chan struct{}, 4), make(chan struct{})
			open := sync.OnceFunc(func() { close(release) })
			t.Cleanup(open)
			var cut atomic.Bool
			if row.underWay {
				r.rt.OnResume = func(ctx context.Context) error {
					restarting <- struct{}{}
					select {
					case <-release:
						return nil
					case <-ctx.Done():
						cut.Store(true)
						return ctx.Err()
					}
				}
			}
			if _, err := st.OpenTreeLifecycle(ctx, r.project, custodyTestIssue, treelifecycle.AuthorityWorkflow); err != nil {
				t.Fatal(err)
			}
			queued := func(token claim.Token, role claim.Role) *supervise.Machine {
				t.Helper()
				m, _, err := createPinnedForTest(t, r.sup, ctx, supervise.Claim{Token: token, Project: r.project, Issue: custodyTestIssue,
					Tree: custodyTestIssue, Role: role, State: supervise.StateQueued})
				if err != nil {
					t.Fatal(err)
				}
				r.conns.Register(token, fake.NewConn())
				return m
			}
			worker, err := claim.AgentToken(r.project, custodyTestIssue, agent)
			if err != nil {
				t.Fatal(err)
			}
			queued(worker, claim.RoleImplementer)
			architect, err := claim.NewToken(r.project, custodyTestIssue, claim.RoleArchitect)
			if err != nil {
				t.Fatal(err)
			}
			m := queued(architect, claim.RoleArchitect)
			if err := m.Handle(ctx, supervise.RequestSpawn{Claim: architect}); err != nil {
				t.Fatal(err)
			}
			r.sayReady(architect, m)
			ready := m.Claim()
			recordReadyTaskLaunch(t, st, ready, dispatch.WorkflowTask{ID: "previous", Role: "architect", Agent: "architect"}, nil)
			if err := m.Handle(ctx, supervise.RequestExit{Claim: architect, Generation: ready.Generation, Session: ready.Session, Reason: "done"}); err != nil {
				t.Fatal(err)
			}
			if row.underWay {
				testwait.Receive(t, "the architect's restart to reach the runtime", restarting)
			} else {
				testwait.Eventually(t, row.name, func() bool {
					wake := m.View().WakeWaiting
					return m.LaunchParkedAt(ready.Generation) && row.held == (wake != nil && wake.Kind == supervise.WakeLaunchHeld)
				})
				if !m.View().Claim.UnfinishedLaunch() || m.LaunchParkedAt(ready.Generation+1) {
					t.Fatalf("the architect whose restart waits is %s at generation %d, want a launch with no process that waits at this generation alone",
						m.View().Claim.State, m.View().Claim.Generation)
				}
			}
			for _, statement := range []string{
				`insert into issues (key, project, tree, title, phase, generation, status, rank, last_dispatch_seq)
					values ($2, 'LEGION', $2, 'Root of ' || $1, 'implementing', 1, 'in_progress', 'AZ', 1)`,
				`update issues set tree = $2, parent = $2 where key = $1`,
			} {
				if _, err := st.Pool().Exec(ctx, statement, custodyTestIssue, moved); err != nil {
					t.Fatal(err)
				}
			}
			take, err := st.ReserveTaskTake(ctx, custodyTestIssue, task, 5)
			if err != nil {
				t.Fatal(err)
			}
			if err := st.RecordTaskTake(ctx, take, custodyTestAttempt); err != nil {
				t.Fatal(err)
			}
			place := report.Placement{Workspace: "issue", PlaceKey: custodyTestIssue, Repository: repo}
			snapshot := dispatch.WorkflowSnapshot{Issue: custodyTestIssue, Project: "LEGION", Open: true, Attempts: []dispatch.WorkflowAttempt{{
				ID: custodyTestAttempt, TaskKey: task, Current: true, TeamRun: take.TeamRun,
				Definition: dispatch.WorkflowTask{ID: task, Role: "implementer", Type: "implementation", Agent: agent, Model: model, Repository: repo},
			}}}
			slot := dispatch.WorkflowTaskSlot{ID: task, Key: task, TeamRun: take.TeamRun, Attempt: custodyTestAttempt, ReadinessRevision: 6, LaunchReady: true}
			client := &movedTaskClient{st: st, team: take.TeamRun, revision: 6, sessions: map[uint64]string{}, retired: map[uint64]bool{}}
			ob := &outbox{supervisor: r.sup, pool: st.Pool(), records: record.NewStore(), trees: st, project: r.project, log: quietLogger(), now: time.Now}
			w := &workflowRuntime{pool: st.Pool(), bootStore: st, dispatch: client, dispatchProject: "LEGION", projectID: r.project, outbox: ob}
			before := movedTaskMark(r.rt)
			if row.underWay {
				passed := make(chan error, 1)
				go func() { passed <- w.launchSelectedTask(ctx, snapshot, slot) }()
				select {
				case err := <-passed:
					t.Fatalf("the pass after the move answered %v while the architect's restart was under way, want it waiting for that start", err)
				case <-time.After(300 * time.Millisecond):
				}
				open()
				err := testwait.Receive(t, "the pass after the move", passed)
				testwait.Returns(t, "the stop of the restarted architect", m.Wait)
				_, runs, findErr := r.rt.FindTaskProcess(ctx, architect, ready.Generation+1)
				if err != nil || cut.Load() || runs || findErr != nil || len(r.rt.CallsOf("Resume")) != 1 {
					t.Fatalf("the pass after the move answered %v, cut the start off %t, and the process of %d restarts runs %t (%v); want the one start left to end and its process stopped",
						err, cut.Load(), len(r.rt.CallsOf("Resume")), runs, findErr)
				}
				before = movedTaskMark(r.rt)
			}
			var starts []fake.Call
			for pass := 1; pass <= 4 && len(starts) == 0; pass++ {
				snapshot.Attempts[0].Launches = client.launches(agent, &place)
				err := w.launchSelectedTask(ctx, snapshot, slot)
				starts = movedTaskStarts(r.rt, before)
				t.Logf("pass %d answered %v; the architect is %s in tree %s; workers started in trees %v", pass, err, m.Claim().State, m.Claim().Tree, movedTaskTrees(starts))
			}
			if len(starts) != 1 || starts[0].Spec.Claim != worker || starts[0].Spec.Tree != moved {
				t.Fatalf("after the move workers started in trees %v, want the one of the child's next task, in the tree %s that the child is in", movedTaskTrees(starts), moved)
			}
			if c := m.Claim(); !c.RunsNothing() || c.Tree != moved || m.LaunchParkedAt(c.Generation) {
				t.Errorf("after the move the architect is %s in tree %s and its restart waits %t, want it queued in tree %s with no restart", c.State, c.Tree, m.LaunchParkedAt(c.Generation), moved)
			}
		})
	}
}

// restartedArchitectSpecs answers for an architect that no task starts, and as reuseModelSpecs for a task's worker.
type restartedArchitectSpecs struct{ reuseModelSpecs }

func (s restartedArchitectSpecs) SpawnSpec(ctx context.Context, c supervise.Claim) (runtime.SpawnSpec, error) {
	if c.Role == claim.RoleArchitect {
		return outboxSpecs{}.SpawnSpec(ctx, c)
	}
	return s.reuseModelSpecs.SpawnSpec(ctx, c)
}

func movedTaskMark(rt *fake.Runtime) [2]int {
	return [2]int{len(rt.CallsOf("Spawn")), len(rt.CallsOf("Resume"))}
}

func movedTaskStarts(rt *fake.Runtime, after [2]int) []fake.Call {
	return slices.Concat(rt.CallsOf("Spawn")[after[0]:], rt.CallsOf("Resume")[after[1]:])
}

func movedTaskTrees(starts []fake.Call) []string {
	trees := make([]string, 0, len(starts))
	for _, start := range starts {
		trees = append(trees, start.Spec.Tree)
	}
	return trees
}

type movedTaskClient struct {
	dispatch.Client
	dispatch.TaskWorkflowClient
	dispatch.TaskLaunchTextClient
	dispatch.RunReports
	st            *store.Store
	team          string
	revision      int64
	moveAt        int
	moveTo        string
	during        func(context.Context)
	mu            sync.Mutex
	confirmations int
	loseAt        int
	numbers       []uint64
	sessions      map[uint64]string
	retired       map[uint64]bool
}

func (*movedTaskClient) WorkflowSnapshot(context.Context, string) (dispatch.WorkflowSnapshot, error) {
	return dispatch.WorkflowSnapshot{}, &dispatch.Error{Status: http.StatusNotFound}
}

// ConfirmTaskLaunch moves the child at the confirmation numbered moveAt, where moveTo names a tree, and then runs
// during, if set, before that confirmation returns.
func (c *movedTaskClient) ConfirmTaskLaunch(ctx context.Context, issue, attempt string, number uint64, binding report.Binding) (report.Confirmation, error) {
	confirmed, at, err := c.confirm(ctx, issue, attempt, number, binding)
	if err == nil && at && c.during != nil {
		c.during(ctx)
	}
	return confirmed, err
}

func (c *movedTaskClient) confirm(ctx context.Context, issue, attempt string, number uint64, binding report.Binding) (report.Confirmation, bool, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	held, bound := c.sessions[number]
	if issue != custodyTestIssue || attempt != custodyTestAttempt || number == 0 || c.retired[number] || binding.TeamRun != c.team ||
		binding.BindingID == "" || binding.ReadinessRevision != c.revision || bound && binding.Session != "" && binding.Session != held {
		return report.Confirmation{}, false, &dispatch.Error{Status: http.StatusConflict}
	}
	for _, earlier := range c.numbers {
		if earlier < number && !c.retired[earlier] {
			return report.Confirmation{}, false, &dispatch.Error{Status: http.StatusConflict}
		}
	}
	if !slices.Contains(c.numbers, number) {
		c.numbers = append(c.numbers, number)
	}
	if binding.Session != "" {
		c.sessions[number] = binding.Session
	}
	c.confirmations++
	if c.confirmations == c.loseAt {
		// Dispatch has bound the launch, and its answer is lost on the way back.
		return report.Confirmation{}, false, io.ErrUnexpectedEOF
	}
	at := c.confirmations == c.moveAt
	if at && c.moveTo != "" {
		if _, err := c.st.Pool().Exec(ctx, `update issues set tree = $2, parent = $2 where key = $1`, issue, c.moveTo); err != nil {
			return report.Confirmation{}, false, err
		}
	}
	return report.Confirmation{ReportWriteRoute: "reports", Placement: &report.Placement{Workspace: "issue", PlaceKey: issue,
		Repository: binding.Repository, PullRequest: binding.PullRequest, Revision: binding.Revision}}, at, nil
}

func (c *movedTaskClient) RetireReportLaunch(_ context.Context, issue, attempt string, number uint64) (report.Retirement, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if issue != custodyTestIssue || attempt != custodyTestAttempt || !slices.Contains(c.numbers, number) {
		return report.Retirement{}, &dispatch.Error{Status: http.StatusConflict}
	}
	c.retired[number] = true
	return report.Retirement{}, nil
}

func (c *movedTaskClient) count() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.confirmations
}

func (c *movedTaskClient) launches(agent string, place *report.Placement) []dispatch.WorkflowLaunch {
	c.mu.Lock()
	defer c.mu.Unlock()
	launches := make([]dispatch.WorkflowLaunch, 0, len(c.numbers))
	for _, number := range c.numbers {
		launches = append(launches, dispatch.WorkflowLaunch{Number: number, Session: c.sessions[number], Agent: agent, Placement: place,
			Retired: c.retired[number]})
	}
	return launches
}

type movedTaskTexts struct {
	*movedTaskClient
	saved map[uint64]*report.SavedTaskText
}

// ConfirmTaskLaunch confirms as movedTaskClient does, and saves the task text that the binding carries, as Dispatch
// does: a launch that has a text keeps it, and each answer gives it.
func (c *movedTaskTexts) ConfirmTaskLaunch(ctx context.Context, issue, attempt string, number uint64, binding report.Binding) (report.Confirmation, error) {
	confirmed, err := c.movedTaskClient.ConfirmTaskLaunch(ctx, issue, attempt, number, binding)
	if err != nil {
		return confirmed, err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if binding.TaskText != nil && c.saved[number] == nil {
		bound := time.Now()
		c.saved[number] = &report.SavedTaskText{Text: binding.TaskText.Text, BoundAt: &bound}
	}
	confirmed.TaskText = c.saved[number]
	return confirmed, nil
}

// TaskLaunchText answers as Dispatch does: a launch that it confirmed in the session may receive work until it is
// retired, with the text it saved.
func (c *movedTaskTexts) TaskLaunchText(_ context.Context, launch claim.TaskLaunch, session string, _ claim.TaskLaunchProof) (dispatch.TaskLaunchWord, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if launch.Issue != custodyTestIssue || launch.Attempt != custodyTestAttempt || session == "" || c.sessions[launch.Launch] != session {
		return dispatch.TaskLaunchWord{}, &dispatch.Error{Status: http.StatusForbidden}
	}
	return dispatch.TaskLaunchWord{Eligible: !c.retired[launch.Launch], TaskText: c.saved[launch.Launch]}, nil
}

func (c *movedTaskTexts) held() []uint64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Sorted(maps.Keys(c.saved))
}

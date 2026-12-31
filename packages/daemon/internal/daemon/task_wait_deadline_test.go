package daemon

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/core/taskgraph"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/prompts"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/wait"
)

const (
	taskWaitDeadlineID        = "4f0c2b7e-9a51-4d2e-8c6b-1e7d3a9f5b20"
	taskWaitDeadlineWaitingOn = "the result of the check run on the assigned pull request"
)

func TestADeadlineEndsTheWaitOfALaunchWhoseProcessEndedAndTheTaskGetsOneNextLaunch(t *testing.T) {
	t.Parallel()
	g := newTaskWaitDeadlineRig(t)
	ctx := t.Context()

	g.clock.advance(time.Second)
	g.r.rt.ScriptProbe(fake.ProbeResult{Kind: runtime.Gone})
	g.handle(supervise.RuntimeObservation{Observation: runtime.Observation{Locator: *g.first.ProcessLocator, Kind: runtime.Gone, At: g.clock.Now()}})
	if c := g.persisted(); c.State != supervise.StateQueued || c.ProcessEndedAt().IsZero() ||
		c.ProcessEnded.Generation != g.first.ProcessGeneration || c.ProcessEnded.Incarnation != g.first.ProcessLocator.Incarnation {
		t.Fatalf("the process of launch 1 died during the wait: state=%s end=%+v, want queued with the observed end of generation %d",
			c.State, c.ProcessEnded, g.first.ProcessGeneration)
	}
	if ended := g.latest(); ended.Launch != 1 || ended.EndedAt != nil {
		t.Fatalf("after its process died, the latest launch is %d (ended %v), want launch 1 with no recorded end: only the reconcile "+
			"records it, and the standing wait holds the reconcile's launch", ended.Launch, ended.EndedAt)
	}
	if launches := g.launchDecisions(); len(launches) != 0 {
		t.Fatalf("while wait %s stands, the reconcile decided %+v, want no launch", taskWaitDeadlineID, launches)
	}

	row := g.deadlineRow()
	g.now = g.deadline.Add(-time.Minute)
	if err := g.runner.run(ctx, row); !errors.Is(err, wait.ErrWaiting) {
		t.Fatalf("a minute before the deadline the row returned %v, want it to wait", err)
	}
	g.now = g.deadline
	if err := g.runner.run(ctx, row); err != nil {
		t.Fatalf("deliver the deadline of wait %s: %v", taskWaitDeadlineID, err)
	}
	if ended := g.client.endedProofs(); !slices.Equal(ended, []report.TaskWaitProof{g.proof()}) || len(g.sent) != 0 {
		t.Fatalf("at the deadline of the wait of ended launch 1, Dispatch ended the wait with %+v and the daemon sent %+v; "+
			"want the wait ended once with the launch's own proof %+v and no message to the dead session", ended, g.sent, g.proof())
	}
	if standing := g.taskWait(); standing.Current || standing.EndedAt == nil {
		t.Fatalf("after the deadline, wait %s is %+v, want it ended", taskWaitDeadlineID, standing)
	}

	if launches := g.reconcile("give the task its next launch after the deadline"); launches != 1 {
		t.Fatalf("after the deadline ended the wait, the reconcile decided %d launches, want one", launches)
	}
	next := g.latest()
	if next.Launch != 2 || next.Claim != g.first.Claim || next.ProcessGeneration != g.first.ProcessGeneration+1 ||
		next.ProcessLocator == nil || g.starts() != 2 || !slices.Equal(g.client.retired, []uint64{1}) {
		t.Fatalf("after the deadline: launch=%d claim=%s generation=%d locator=%v starts=%d retired=%v; "+
			"want launch 2 of %s in one new process, with launch 1 retired once",
			next.Launch, next.Claim, next.ProcessGeneration, next.ProcessLocator, g.starts(), g.client.retired, g.first.Claim)
	}

	if err := g.runner.run(ctx, row); err != nil || len(g.client.endedProofs()) != 1 || len(g.sent) != 0 {
		t.Fatalf("replaying the deadline returned %v, ended %+v and sent %+v; want nothing more", err, g.client.endedProofs(), g.sent)
	}
	t.Logf("wait %s of ended launch 1 ended at its deadline %s, and launch 2 started", taskWaitDeadlineID, g.deadline.Format(time.RFC3339Nano))
}

func TestAWaitWhoseDeadlinePassedWhileItsIssueWasClosedEndsOnceTheIssueReopens(t *testing.T) {
	t.Parallel()
	g := newTaskWaitDeadlineRig(t)
	ctx := t.Context()

	row := g.deadlineRow()
	g.client.edit(func(s *dispatch.WorkflowSnapshot) { s.Open, s.Status = false, "done" })
	if standing := g.taskWait(); standing.Current || standing.EndedAt != nil {
		t.Fatalf("while the issue is closed, wait %s is %+v, want it not current and not ended", taskWaitDeadlineID, standing)
	}
	g.now = g.deadline
	if err := g.runner.run(ctx, row); !errors.Is(err, wait.ErrWaiting) {
		t.Fatalf("the deadline of wait %s, run while its issue is closed and its launch stands, returned %v, want a wait: "+
			"a deadline that finishes here leaves the reopened wait no deadline", taskWaitDeadlineID, err)
	}
	if len(g.sent) != 0 || len(g.client.endedProofs()) != 0 || !g.marked() {
		t.Fatalf("while the issue is closed, the deadline sent %+v and ended %+v, and its mark stands = %t; want neither, and the mark kept",
			g.sent, g.client.endedProofs(), g.marked())
	}

	g.client.edit(func(s *dispatch.WorkflowSnapshot) { s.Open, s.Status = true, "in_progress" })
	if standing := g.taskWait(); !standing.Current {
		t.Fatalf("after the reopen, wait %s is %+v, want it current again", taskWaitDeadlineID, standing)
	}
	if launches := g.launchDecisions(); len(launches) != 0 {
		t.Fatalf("after the reopen, while wait %s stands, the reconcile decided %+v, want no launch", taskWaitDeadlineID, launches)
	}
	if err := g.w.scheduleTaskWaits(ctx, g.client.read(), g.team); err != nil {
		t.Fatalf("read the reopened issue's waits: %v", err)
	}
	if scheduled, _ := g.deadlineRows(); scheduled != 1 {
		t.Fatalf("after the reopen, wait %s, whose deadline %s passed while its issue was closed, has %d deadline rows, want its one row, "+
			"which still stands", taskWaitDeadlineID, g.deadline.Format(time.RFC3339Nano), scheduled)
	}
	g.now = g.deadline.Add(time.Minute)
	if err := g.runner.run(ctx, row); err != nil {
		t.Fatalf("deliver the deadline of wait %s after the reopen: %v", taskWaitDeadlineID, err)
	}
	if ended := g.client.endedProofs(); !slices.Equal(ended, []report.TaskWaitProof{g.proof()}) {
		t.Fatalf("after the reopen, Dispatch ended the wait with %+v, want once with the launch's proof %+v", ended, g.proof())
	}
	if len(g.sent) != 1 || g.sent[0].Target != g.session || !strings.Contains(g.sent[0].Text, taskWaitDeadlineID) || !g.sent[0].LiveOnly {
		t.Fatalf("after the reopen, the deadline sent %+v, want one live message about wait %s to session %s", g.sent, taskWaitDeadlineID, g.session)
	}
	if standing := g.taskWait(); standing.Current || standing.EndedAt == nil {
		t.Fatalf("after the reopened deadline, wait %s is %+v, want it ended", taskWaitDeadlineID, standing)
	}
	t.Logf("wait %s, due %s while its issue was closed, ended after the reopen", taskWaitDeadlineID, g.deadline.Format(time.RFC3339Nano))
}

func TestADeadlineWhoseIssueClosesBetweenItsReadAndItsLaunchCheckWaitsForTheWaitToBeCurrentAgain(t *testing.T) {
	t.Parallel()
	conflict := &dispatch.Error{Status: http.StatusConflict, Message: "the launch may not work on its task any more"}
	for _, tc := range []struct {
		name         string
		refusal      error
		reopenedSoon bool
	}{
		{"Dispatch refuses the launch with a conflict", conflict, false},
		{"Dispatch answers that the launch is not eligible", nil, false},
		{"the issue reopens before the deadline reads the wait again", conflict, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			g := newTaskWaitDeadlineRig(t)
			ctx := t.Context()

			row := g.deadlineRow()
			reopen := func(s *dispatch.WorkflowSnapshot) { s.Open, s.Status = true, "in_progress" }
			g.client.afterRead = func() { g.client.edit(func(s *dispatch.WorkflowSnapshot) { s.Open, s.Status = false, "done" }) }
			g.client.refusal = tc.refusal
			if tc.reopenedSoon {
				g.client.afterRefusal = func() { g.client.edit(reopen) }
			}
			g.now = g.deadline
			if err := g.runner.run(ctx, row); !errors.Is(err, wait.ErrWaiting) {
				t.Fatalf("the deadline of wait %s, whose issue closed after the deadline read the wait, returned %v, want a wait: "+
					"a deadline that finishes here leaves the wait no deadline once it is current again", taskWaitDeadlineID, err)
			}
			if scheduled, _ := g.deadlineRows(); scheduled != 1 || len(g.sent) != 0 || len(g.client.endedProofs()) != 0 || !g.marked() {
				t.Fatalf("after the refused launch, wait %s has %d deadline rows, sent %+v, ended %+v and its mark stands = %t; "+
					"want its one row, nothing sent, nothing ended and the mark kept",
					taskWaitDeadlineID, scheduled, g.sent, g.client.endedProofs(), g.marked())
			}
			if !tc.reopenedSoon {
				g.client.edit(reopen)
				if err := g.w.scheduleTaskWaits(ctx, g.client.read(), g.team); err != nil {
					t.Fatalf("read the reopened issue's waits: %v", err)
				}
				if scheduled, _ := g.deadlineRows(); scheduled != 1 {
					t.Fatalf("after the reopen, wait %s has %d deadline rows, want its one row, which still stands", taskWaitDeadlineID, scheduled)
				}
			}
			g.now = g.deadline.Add(time.Minute)
			if err := g.runner.run(ctx, row); err != nil {
				t.Fatalf("run the deadline of wait %s again once it is current: %v", taskWaitDeadlineID, err)
			}
			if ended := g.client.endedProofs(); !slices.Equal(ended, []report.TaskWaitProof{g.proof()}) || len(g.sent) != 1 || g.sent[0].Target != g.session {
				t.Fatalf("once wait %s is current again, its deadline ended %+v and sent %+v, want the wait ended once with the launch's proof %+v "+
					"and one message to session %s", taskWaitDeadlineID, ended, g.sent, g.proof(), g.session)
			}
		})
	}
}

func TestADeadlineOfAWaitThatCanNeverBeCurrentAgainFinishes(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		change func(*dispatch.WorkflowSnapshot)
	}{
		{"its launch retired", func(s *dispatch.WorkflowSnapshot) { s.Attempts[0].Launches[0].Retired = true }},
		{"its attempt has a later launch in the same session", func(s *dispatch.WorkflowSnapshot) {
			s.Attempts[0].Launches = append(s.Attempts[0].Launches, dispatch.WorkflowLaunch{Number: 2, Session: s.Attempts[0].Launches[0].Session})
		}},
		{"its attempt reported", func(s *dispatch.WorkflowSnapshot) { s.Attempts[0].Report = &report.Receipt{} }},
		{"its slot cancelled, so its attempt is not current", func(s *dispatch.WorkflowSnapshot) {
			s.Tasks[0].Cancelled, s.Attempts[0].Current = true, false
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			g := newTaskWaitDeadlineRig(t)

			row := g.deadlineRow()
			g.client.edit(func(s *dispatch.WorkflowSnapshot) {
				s.Open, s.Status = false, "done"
				tc.change(s)
			})
			if standing := g.taskWait(); standing.Current || standing.EndedAt != nil {
				t.Fatalf("the premise does not stand: wait %s is %+v, want it not current and not ended", taskWaitDeadlineID, standing)
			}
			g.now = g.deadline
			if err := g.runner.run(t.Context(), row); err != nil {
				t.Fatalf("the deadline of wait %s, which can never be current again because %s, returned %v, want nil: "+
					"a deadline that waits here reads Dispatch for ever", taskWaitDeadlineID, tc.name, err)
			}
			if len(g.sent) != 0 || len(g.client.endedProofs()) != 0 {
				t.Fatalf("the deadline of wait %s, which can never be current again, sent %+v and ended %+v, want neither",
					taskWaitDeadlineID, g.sent, g.client.endedProofs())
			}
		})
	}
}

func TestADeadlineEndsACurrentWaitWhoseLaunchDispatchRecordsAsEndedWithoutAMessage(t *testing.T) {
	t.Parallel()
	g := newTaskWaitDeadlineRig(t)
	ctx := t.Context()

	row := g.deadlineRow()
	scopeEnded := g.deadline.Add(-time.Minute)
	g.client.edit(func(s *dispatch.WorkflowSnapshot) { s.Attempts[0].Launches[0].ScopeEndedAt = &scopeEnded })
	if standing := g.taskWait(); !standing.Current {
		t.Fatalf("the premise does not stand: wait %s is %+v, want it current while Dispatch records its launch's scope ended", taskWaitDeadlineID, standing)
	}
	if c, l := g.persisted(), g.latest(); !c.ProcessEndedAt().IsZero() || l.Launch != 1 || l.EndedAt != nil {
		t.Fatalf("the premise does not stand: the claim's process end is %+v and launch %d ended %v, want no end the daemon records of launch 1",
			c.ProcessEnded, l.Launch, l.EndedAt)
	}
	g.now = g.deadline
	if err := g.runner.run(ctx, row); err != nil {
		t.Fatalf("the deadline of wait %s, whose launch Dispatch records as ended, returned %v, want nil: Dispatch refuses that launch "+
			"for ever, so a deadline that waits here never ends, and the standing wait holds the task's next launch", taskWaitDeadlineID, err)
	}
	if ended := g.client.endedProofs(); !slices.Equal(ended, []report.TaskWaitProof{g.proof()}) || len(g.sent) != 0 {
		t.Fatalf("at the deadline of wait %s, whose launch Dispatch records as ended, Dispatch ended the wait with %+v and the daemon sent %+v; "+
			"want the wait ended once with the launch's own proof %+v and no message", taskWaitDeadlineID, ended, g.sent, g.proof())
	}
	if err := g.runner.run(ctx, row); err != nil || len(g.client.endedProofs()) != 1 || len(g.sent) != 0 {
		t.Fatalf("replaying the deadline returned %v, ended %+v and sent %+v; want nothing more", err, g.client.endedProofs(), g.sent)
	}
}

type taskWaitDeadlineRig struct {
	t        *testing.T
	st       *store.Store
	r        *issueRig
	clock    *heldClock
	client   *taskWaitDeadlineDispatch
	w        *workflowRuntime
	runner   *outbox
	machine  *supervise.Machine
	team     string
	first    store.SavedTaskLaunch
	session  string
	deadline time.Time
	now      time.Time
	sent     []notify.Message
}

func newTaskWaitDeadlineRig(t *testing.T) *taskWaitDeadlineRig {
	t.Helper()
	ctx := t.Context()
	st := taskCustodyTestStore(t)
	r := newIssueRig(t)
	composer, err := prompts.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	clock := &heldClock{}
	r.rt.Now = clock.Now
	r.sup.store, r.sup.deps.Store = st, st
	r.sup.deps.Clock, r.sup.deps.TaskClaim, r.sup.deps.TaskProcessHeld = clock, st.HasTaskClaim, st.TaskProcessHeld
	r.sup.deps.Specs = specs{project: r.project, stateDir: t.TempDir(), prompts: composer}

	workspace := "worktree"
	placement := report.Placement{Workspace: workspace, PlaceKey: custodyTestIssue + "/" + secondDeathTask,
		Repository: secondDeathRepo, PullRequest: secondDeathPull, Revision: secondDeathHead}
	client := &taskWaitDeadlineDispatch{
		secondDeathDispatch: &secondDeathDispatch{store: st, placement: placement, confirmed: make(map[uint64]report.Binding)},
		snapshot: dispatch.WorkflowSnapshot{Issue: custodyTestIssue, Project: "LEGION", Open: true,
			PullRequests: []dispatch.WorkflowPull{{Repository: secondDeathRepo, Number: secondDeathPull, Head: secondDeathHead}}},
	}
	g := &taskWaitDeadlineRig{t: t, st: st, r: r, clock: clock, client: client,
		w: &workflowRuntime{pool: st.Pool(), records: record.NewStore(), bootStore: st, dispatch: client, dispatchProject: "LEGION",
			projectID: r.project, outbox: &outbox{supervisor: r.sup}},
		deadline: time.Now().UTC().Add(time.Hour).Truncate(time.Microsecond)}
	g.runner = &outbox{pool: st.Pool(), records: record.NewStore(), now: func() time.Time { return g.now },
		project: "legion", dispatchProject: "LEGION", dispatch: client, log: quietLogger(),
		reportSender: func(_ context.Context, msg notify.Message) error {
			g.sent = append(g.sent, msg)
			return nil
		}}

	g.launch("take the selected task", dispatch.WorkflowTaskSlot{Key: secondDeathTask, Ready: true, ReadinessRevision: 5})
	team, err := st.TaskTeamRun(ctx, custodyTestIssue)
	if err != nil || team == "" || team != client.team {
		t.Fatalf("selected task team = %q, Dispatch team = %q, err = %v", team, client.team, err)
	}
	g.team = team
	definition := dispatch.WorkflowTask{ID: secondDeathTask, Role: "implementer", Workspace: &workspace,
		Repository: secondDeathRepo, PullRequest: secondDeathPull}
	slot := dispatch.WorkflowTaskSlot{ID: secondDeathTask, Key: secondDeathTask, TeamRun: team, Attempt: custodyTestAttempt,
		LaunchReady: true, ReadinessRevision: 6}
	client.edit(func(s *dispatch.WorkflowSnapshot) {
		s.Attempts = []dispatch.WorkflowAttempt{{ID: custodyTestAttempt, TaskKey: secondDeathTask, TeamRun: team, Current: true,
			Definition: definition}}
	})
	g.launch("start the first confirmed process", slot)
	g.first = g.latest()
	if g.first.Launch != 1 || g.first.ProcessGeneration == 0 || g.first.ProcessLocator == nil || g.starts() != 1 {
		t.Fatalf("first launch=%+v starts=%d, want one bound process", g.first, g.starts())
	}
	m, unpin, found, err := r.sup.MachineOf(ctx, g.first.Claim)
	if err != nil || !found {
		t.Fatalf("load the first launch's machine: found=%t err=%v", found, err)
	}
	t.Cleanup(unpin)
	g.machine = m
	r.conns.Register(g.first.Claim, fake.NewConn())
	r.sayReady(g.first.Claim, m)
	client.edit(func(s *dispatch.WorkflowSnapshot) {
		s.Attempts[0].Launches = []dispatch.WorkflowLaunch{{Number: 1, Placement: &placement}}
	})
	g.launch("bind and deliver the first process's task", slot)
	m.Wait()
	active := g.persisted().Pending
	if active == nil || active.TaskLaunch == nil || *active.TaskLaunch != g.first.TaskLaunch || active.ID != g.first.BindingID {
		t.Fatalf("first process pending=%+v, want its bound task", active)
	}
	g.handle(supervise.StreamTurnStart{Claim: g.first.Claim, DeliveryID: active.ID})
	g.session = g.latest().Session
	if g.session == "" {
		t.Fatal("launch 1 recorded no session after its worker registered")
	}

	client.edit(func(s *dispatch.WorkflowSnapshot) {
		s.Labeled, s.Status = true, "in_progress"
		s.Plan = &dispatch.WorkflowPlan{Tasks: []dispatch.WorkflowTask{definition}}
		s.Tasks = []dispatch.WorkflowTaskSlot{slot}
		s.Attempts[0].Launches[0].Session = g.session
		s.People = &dispatch.WorkflowPeople{Waits: []dispatch.WorkflowWait{{ID: taskWaitDeadlineID, TaskWait: &report.TaskWait{
			ID: taskWaitDeadlineID, Task: secondDeathTask, Attempt: custodyTestAttempt, Launch: 1, Session: g.session,
			WaitingOn: taskWaitDeadlineWaitingOn, WakeAt: g.deadline, DeclaredAt: g.deadline.Add(-2 * time.Hour)}}}}
	})
	if standing := g.taskWait(); !standing.Current {
		t.Fatalf("the declared wait is %+v, want it current", standing)
	}
	if err := g.w.scheduleTaskWaits(ctx, client.read(), team); err != nil {
		t.Fatalf("schedule the declared wait's deadline: %v", err)
	}
	return g
}

func (g *taskWaitDeadlineRig) launch(stage string, slot dispatch.WorkflowTaskSlot) {
	g.t.Helper()
	if err := g.w.launchSelectedTask(g.t.Context(), g.client.read(), slot); err != nil {
		g.t.Fatalf("%s: %v", stage, err)
	}
}

func (g *taskWaitDeadlineRig) latest() store.SavedTaskLaunch {
	g.t.Helper()
	l, found, err := g.st.LatestTaskLaunch(g.t.Context(), custodyTestIssue, secondDeathTask, custodyTestAttempt)
	if err != nil || !found {
		g.t.Fatalf("read the task's latest launch: found=%t err=%v", found, err)
	}
	return l
}

func (g *taskWaitDeadlineRig) starts() int {
	return len(g.r.rt.CallsOf("Spawn")) + len(g.r.rt.CallsOf("Resume"))
}

func (g *taskWaitDeadlineRig) persisted() supervise.Claim {
	g.t.Helper()
	c, found, err := g.st.ReadClaim(g.t.Context(), g.first.Claim)
	if err != nil || !found {
		g.t.Fatalf("read the durable claim: found=%t err=%v", found, err)
	}
	return c
}

func (g *taskWaitDeadlineRig) handle(event supervise.Event) {
	g.t.Helper()
	if err := g.machine.Handle(g.t.Context(), event); err != nil {
		g.t.Fatalf("handle %T: %v", event, err)
	}
}

func (g *taskWaitDeadlineRig) proof() report.TaskWaitProof {
	return report.TaskWaitProof{Task: secondDeathTask, Attempt: custodyTestAttempt, Launch: 1, Session: g.session,
		TeamRun: g.team, BindingID: g.first.BindingID}
}

func (g *taskWaitDeadlineRig) taskWait() report.TaskWait {
	g.t.Helper()
	for _, standing := range g.client.read().TaskWaits() {
		if standing.ID == taskWaitDeadlineID {
			return standing
		}
	}
	g.t.Fatalf("Dispatch shows no wait %s", taskWaitDeadlineID)
	return report.TaskWait{}
}

func (g *taskWaitDeadlineRig) deadlineRows() (int, record.OutboxRow) {
	g.t.Helper()
	var count int
	var id int64
	var at *time.Time
	if err := g.st.Pool().QueryRow(g.t.Context(), `select count(*), coalesce(max(id), 0), max(next_at) from outbox
		where issue = $1 and kind = 'wait_due' and payload->>'id' = $2`, custodyTestIssue, taskWaitDeadlineID).Scan(&count, &id, &at); err != nil {
		g.t.Fatal(err)
	}
	if count == 0 {
		return 0, record.OutboxRow{}
	}
	if !at.Equal(g.deadline) {
		g.t.Fatalf("the deadline row of wait %s is due %s, want %s", taskWaitDeadlineID, at, g.deadline)
	}
	row := mustOutboxRow(g.t, custodyTestIssue, record.WaitDue{ID: taskWaitDeadlineID}, *at)
	row.ID, row.CreatedAt = id, g.deadline.Add(-2*time.Hour)
	return count, row
}

func (g *taskWaitDeadlineRig) deadlineRow() record.OutboxRow {
	g.t.Helper()
	count, row := g.deadlineRows()
	if count != 1 {
		g.t.Fatalf("wait %s has %d deadline rows, want one", taskWaitDeadlineID, count)
	}
	return row
}

func (g *taskWaitDeadlineRig) marked() bool {
	g.t.Helper()
	var marked bool
	if err := g.st.Pool().QueryRow(g.t.Context(), `select exists (select 1 from processed_events where source = 'task-wait-deadline' and event_id = $1)`,
		taskWaitDeadlineID).Scan(&marked); err != nil {
		g.t.Fatal(err)
	}
	return marked
}

func (g *taskWaitDeadlineRig) launchDecisions() []taskgraph.Action {
	facts, _, _ := taskGraphInputs(g.client.read(), taskIssueFacts{admitted: true}, g.team, time.Now())
	var launches []taskgraph.Action
	for _, action := range taskgraph.Decide(facts) {
		if action.Kind == taskgraph.Launch {
			launches = append(launches, action)
		}
	}
	return launches
}

func (g *taskWaitDeadlineRig) reconcile(stage string) int {
	g.t.Helper()
	read := g.client.read()
	facts, slots, _ := taskGraphInputs(read, taskIssueFacts{admitted: true}, g.team, time.Now())
	launches := 0
	for _, action := range taskgraph.Decide(facts) {
		if action.Kind != taskgraph.Launch {
			continue
		}
		launches++
		if err := g.w.launchSelectedTask(g.t.Context(), read, slots[action.Task]); err != nil {
			g.t.Fatalf("%s: %v", stage, err)
		}
	}
	return launches
}

type taskWaitDeadlineDispatch struct {
	*secondDeathDispatch
	mu           sync.Mutex
	snapshot     dispatch.WorkflowSnapshot
	ended        []report.TaskWaitProof
	afterRead    func()
	refusal      error
	afterRefusal func()
}

func (d *taskWaitDeadlineDispatch) edit(change func(*dispatch.WorkflowSnapshot)) {
	d.mu.Lock()
	defer d.mu.Unlock()
	change(&d.snapshot)
}

func (d *taskWaitDeadlineDispatch) read() dispatch.WorkflowSnapshot {
	d.mu.Lock()
	defer d.mu.Unlock()
	snapshot := d.snapshot
	snapshot.Tasks = slices.Clone(snapshot.Tasks)
	snapshot.Attempts = slices.Clone(snapshot.Attempts)
	for i := range snapshot.Attempts {
		snapshot.Attempts[i].Launches = slices.Clone(snapshot.Attempts[i].Launches)
	}
	if snapshot.People != nil {
		people := *snapshot.People
		people.Waits = slices.Clone(people.Waits)
		for i := range people.Waits {
			if people.Waits[i].TaskWait == nil {
				continue
			}
			standing := *people.Waits[i].TaskWait
			standing.Current = taskWaitDeadlineCurrent(snapshot, standing)
			people.Waits[i].TaskWait, people.Waits[i].Current = &standing, standing.Current
		}
		snapshot.People = &people
	}
	return snapshot
}

func taskWaitDeadlineCurrent(snapshot dispatch.WorkflowSnapshot, standing report.TaskWait) bool {
	attempt, found := taskAttemptOf(snapshot, standing.Attempt)
	if standing.EndedAt != nil || !found || !snapshot.Open || !attempt.Current || attempt.TaskKey != standing.Task || len(attempt.Launches) == 0 {
		return false
	}
	latest := attempt.Launches[len(attempt.Launches)-1]
	return !latest.Retired && latest.Number == standing.Launch && latest.Session == standing.Session
}

func (d *taskWaitDeadlineDispatch) endedProofs() []report.TaskWaitProof {
	d.mu.Lock()
	defer d.mu.Unlock()
	return slices.Clone(d.ended)
}

func (d *taskWaitDeadlineDispatch) WorkflowSnapshot(_ context.Context, issue string) (dispatch.WorkflowSnapshot, error) {
	if issue != custodyTestIssue {
		return dispatch.WorkflowSnapshot{}, fmt.Errorf("the daemon read the workflow of %s, want %s", issue, custodyTestIssue)
	}
	snapshot := d.read()
	if hook := d.afterRead; hook != nil {
		d.afterRead = nil
		hook()
	}
	return snapshot, nil
}

func (d *taskWaitDeadlineDispatch) TaskLaunchEligible(_ context.Context, launch claim.TaskLaunch, session string, proof claim.TaskLaunchProof) (bool, error) {
	if d.eligible(launch, session, proof) {
		return true, nil
	}
	if hook := d.afterRefusal; hook != nil {
		d.afterRefusal = nil
		hook()
	}
	return false, d.refusal
}

func (d *taskWaitDeadlineDispatch) eligible(launch claim.TaskLaunch, session string, proof claim.TaskLaunchProof) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	attempt, found := taskAttemptOf(d.snapshot, launch.Attempt)
	if launch.Issue != custodyTestIssue || !found || !d.snapshot.Open || !attempt.Current || len(attempt.Launches) == 0 {
		return false
	}
	latest := attempt.Launches[len(attempt.Launches)-1]
	return latest.Number == launch.Launch && !latest.Retired && latest.ScopeEndedAt == nil && latest.Session == session &&
		proof.TeamRun == d.team && proof.BindingID == d.confirmed[launch.Launch].BindingID
}

func (d *taskWaitDeadlineDispatch) DeclareTaskWait(context.Context, string, string, report.TaskWaitDeclaration) (report.TaskWait, error) {
	return report.TaskWait{}, errors.New("no step of this test declares a task wait through the daemon")
}

func (d *taskWaitDeadlineDispatch) EndTaskWait(_ context.Context, issue, id string, proof report.TaskWaitProof) (report.TaskWait, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if issue != custodyTestIssue || d.snapshot.People == nil {
		return report.TaskWait{}, fmt.Errorf("Dispatch holds no wait %s of %s", id, issue)
	}
	attempt, found := taskAttemptOf(d.snapshot, proof.Attempt)
	var launch *dispatch.WorkflowLaunch
	for i := range attempt.Launches {
		if attempt.Launches[i].Number == proof.Launch {
			launch = &attempt.Launches[i]
		}
	}
	for _, held := range d.snapshot.People.Waits {
		standing := held.TaskWait
		if held.ID != id || standing == nil {
			continue
		}
		if standing.Task != proof.Task || standing.Attempt != proof.Attempt || standing.Launch != proof.Launch || standing.Session != proof.Session ||
			!found || launch == nil || launch.Session != proof.Session || proof.TeamRun != d.team || attempt.TeamRun != proof.TeamRun ||
			proof.BindingID == "" || proof.BindingID != d.confirmed[proof.Launch].BindingID {
			return report.TaskWait{}, fmt.Errorf("the proof %+v is not the proof of the launch of wait %s (%+v)", proof, id, *standing)
		}
		d.ended = append(d.ended, proof)
		if standing.EndedAt == nil {
			at := time.Now().UTC()
			standing.EndedAt = &at
		}
		return *standing, nil
	}
	return report.TaskWait{}, fmt.Errorf("Dispatch holds no wait %s of %s", id, issue)
}

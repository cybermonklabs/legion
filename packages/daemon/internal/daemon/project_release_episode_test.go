package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/fake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

// releaseRosterClient is the Dispatch of a task start: it confirms the start's launch and lists no
// issue, so a roster pass reads the project's release and nothing else.
type releaseRosterClient struct {
	*taskConfirmationTestClient
	rosters atomic.Int64
}

func (c *releaseRosterClient) ListIssues(context.Context, string, []string) ([]dispatch.IssueSummary, error) {
	c.rosters.Add(1)
	return nil, nil
}

func (*releaseRosterClient) OutsideTaskGrants(context.Context, string) ([]dispatch.OutsideTaskGrant, error) {
	return nil, &dispatch.Error{Status: http.StatusNotFound}
}

// heldTaskStart is a task start of LEGION-209 that Dispatch has granted and that waits for its
// process; each read of the issue tries the launch again.
type heldTaskStart struct {
	st   *store.Store
	team string
}

func newHeldTaskStart(t *testing.T) heldTaskStart {
	t.Helper()
	st := taskCustodyTestStore(t)
	take, err := st.ReserveTaskTake(t.Context(), custodyTestIssue, "build", 5)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.RecordTaskTake(t.Context(), take, custodyTestAttempt); err != nil {
		t.Fatal(err)
	}
	return heldTaskStart{st: st, team: take.TeamRun}
}

// releaseProcess is one daemon process over the held start's store, with its own runtime and
// release mark, and its task roster running.
type releaseProcess struct {
	t      *testing.T
	rt     *fake.Runtime
	w      *workflowRuntime
	client *releaseRosterClient
	start  heldTaskStart
}

func (s heldTaskStart) process(t *testing.T, mark *projectRelease) *releaseProcess {
	t.Helper()
	r := newIssueRig(t)
	r.sup.store, r.sup.deps.Store = s.st, s.st
	client := &releaseRosterClient{taskConfirmationTestClient: &taskConfirmationTestClient{team: s.team, acceptedRevision: 6}}
	w := &workflowRuntime{pool: s.st.Pool(), bootStore: s.st, dispatch: client, dispatchProject: "LEGION", projectID: "legion",
		outbox: &outbox{supervisor: r.sup}, releaseMark: mark, log: quietLogger(), now: time.Now}
	queue, err := newTaskIssueQueue(w, client, func(context.Context, dispatch.WorkflowSnapshot) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	w.taskIssues = queue
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		queue.runRoster(ctx)
	}()
	t.Cleanup(func() {
		cancel()
		<-done
	})
	return &releaseProcess{t: t, rt: r.rt, w: w, client: client, start: s}
}

// read tries the held start, as a read of its issue does, and answers the processes spawned so far.
func (p *releaseProcess) read() int {
	p.t.Helper()
	snapshot := dispatch.WorkflowSnapshot{Issue: custodyTestIssue, Project: "LEGION", Open: true,
		Attempts: []dispatch.WorkflowAttempt{{ID: custodyTestAttempt, TaskKey: "build", TeamRun: p.start.team,
			Definition: dispatch.WorkflowTask{ID: "build", Role: string(claim.RoleImplementer)},
			Launches:   []dispatch.WorkflowLaunch{{Number: 1}}}}}
	slot := dispatch.WorkflowTaskSlot{Key: "build", TeamRun: p.start.team, Attempt: custodyTestAttempt, LaunchReady: true, ReadinessRevision: 6}
	if err := p.w.launchSelectedTask(p.t.Context(), snapshot, slot); err != nil {
		p.t.Fatalf("read the held start: %v", err)
	}
	return len(p.rt.CallsOf("Spawn"))
}

func (p *releaseProcess) awaitRoster(after int64, why string) {
	p.t.Helper()
	testwait.Eventually(p.t, why, func() bool { return p.client.rosters.Load() > after })
}

func startProjectRelease(t *testing.T, st *store.Store, project string) store.ProjectRelease {
	t.Helper()
	release, _, err := st.StartProjectRelease(t.Context(), project, time.Now, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	return release
}

func markedFor(t *testing.T, id int64) *projectRelease {
	t.Helper()
	mark := releasedMark(t)
	mark.recorded(id)
	return mark
}

var finishedRelease = json.RawMessage(`{"sandboxes":[],"claims":[]}`)

func TestAProjectReleasesFinishStartsWhatItHeldAtOnceAndOnce(t *testing.T) {
	t.Parallel()
	t.Run("another project's release holds no start of this project", func(t *testing.T) {
		start := newHeldTaskStart(t)
		startProjectRelease(t, start.st, "OTHER")
		if spawned := start.process(t, &projectRelease{}).read(); spawned != 1 {
			t.Fatalf("with only another project's release running, the start spawned %d processes, want 1", spawned)
		}
	})

	start := newHeldTaskStart(t)
	release := startProjectRelease(t, start.st, "LEGION")
	mark := markedFor(t, release.ID)
	p := start.process(t, mark)
	if spawned := p.read(); spawned != 0 {
		t.Fatalf("while the project's release runs, the start spawned %d processes, want none", spawned)
	}

	rosters := p.client.rosters.Load()
	releaser := &projectReleaser{mark: mark, store: releasingStore{start.st}, taskWorkflow: p.w, retry: time.Millisecond, log: quietLogger()}
	releaser.writeFinish(t.Context(), &releaseRun{id: release.ID}, finishedRelease, time.Now())
	if mark.held() {
		t.Fatal("the release's stored finish left its pause standing until a boot")
	}
	p.awaitRoster(rosters, "the finish to read the task roster again")
	if spawned := p.read(); spawned != 1 {
		t.Fatalf("after the release finished, the start spawned %d processes, want 1", spawned)
	}
	if spawned := p.read(); spawned != 1 {
		t.Fatalf("a second read after the finish left %d processes spawned, want the one", spawned)
	}
}

func TestAnEarlierReleasesFinishLeavesTheNewerReleasesPause(t *testing.T) {
	t.Parallel()
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	mark := &projectRelease{}
	sup.deps.ProjectReleaseHolds = mark.held
	mark.unmarked = sup.sendHeldTasks
	ctx := t.Context()
	token := launchedClaim(t, sup, "LEGION-208", "LEGION-208", claim.RoleArchitect)
	m, _ := sup.Machine(token)
	registered, _ := sup.deps.Conns.Conn(token)
	conn := registered.(*fake.Conn)
	if err := m.Handle(ctx, supervise.StreamTurnStart{Claim: token}); err != nil {
		t.Fatalf("start the turn: %v", err)
	}
	mark.mark()
	mark.recorded(2)
	if err := m.Handle(ctx, supervise.RequestDeliver{Claim: token, Task: "Carry on with the tree."}); err != nil {
		t.Fatalf("deliver during the turn: %v", err)
	}
	if err := m.Handle(ctx, supervise.StreamTurnEnd{Claim: token}); err != nil {
		t.Fatalf("end the turn: %v", err)
	}
	m.Wait()
	if prompts := conn.Prompts(); len(prompts) != 0 {
		t.Fatalf("release 2 let %d prompts through, want none", len(prompts))
	}

	releaser := &projectReleaser{mark: mark, log: quietLogger()}
	releaser.completed(ctx, 1)
	if !mark.held() {
		t.Fatal("release 1's finish ended release 2's pause")
	}
	if testwait.Holds(200*time.Millisecond, testwait.Poll, func() bool { return len(conn.Prompts()) != 0 }) {
		t.Fatalf("release 1's finish sent %d tasks that release 2 holds, want none", len(conn.Prompts()))
	}

	releaser.completed(ctx, 2)
	releaser.completed(ctx, 2)
	testwait.Eventually(t, "release 2's finish to send the task it held", func() bool { return len(conn.Prompts()) == 1 })
	if prompt := conn.Prompts()[0]; !strings.Contains(prompt.Message, "Carry on with the tree.") {
		t.Fatalf("the role was sent %q, want the task it held", prompt.Message)
	}
	if testwait.Holds(200*time.Millisecond, testwait.Poll, func() bool { return len(conn.Prompts()) != 1 }) {
		t.Fatalf("release 2's finish, told twice, sent %d prompts, want one", len(conn.Prompts()))
	}
}

func TestAMissedReleaseFinishIsSeenAfterAStreamGapAndAfterARestart(t *testing.T) {
	t.Parallel()
	// Each case stores the release's finish but drops its notice (projectReleaser.completed).
	t.Run("a gap in the event stream", func(t *testing.T) {
		start := newHeldTaskStart(t)
		release := startProjectRelease(t, start.st, "LEGION")
		p := start.process(t, markedFor(t, release.ID))
		if spawned := p.read(); spawned != 0 {
			t.Fatalf("while the project's release runs, the start spawned %d processes, want none", spawned)
		}
		if err := start.st.FinishProjectRelease(t.Context(), release.ID, finishedRelease, time.Now()); err != nil {
			t.Fatal(err)
		}
		rosters := p.client.rosters.Load()
		p.w.taskIssues.requestRoster()
		p.awaitRoster(rosters, "the gap's roster pass")
		testwait.Eventually(t, "the gap's roster pass to end the finished release's pause", func() bool { return !p.w.releaseMark.held() })
		if spawned := p.read(); spawned != 1 {
			t.Fatalf("after the gap's roster pass, the start spawned %d processes, want 1", spawned)
		}
		rosters = p.client.rosters.Load()
		p.w.taskIssues.requestRoster()
		p.awaitRoster(rosters, "a second gap's roster pass")
		if spawned := p.read(); spawned != 1 {
			t.Fatalf("after a second gap, %d processes are spawned, want the one", spawned)
		}
	})

	t.Run("a restart", func(t *testing.T) {
		start := newHeldTaskStart(t)
		release := startProjectRelease(t, start.st, "LEGION")
		if spawned := start.process(t, markedFor(t, release.ID)).read(); spawned != 0 {
			t.Fatalf("while the project's release runs, the start spawned %d processes, want none", spawned)
		}
		if err := start.st.FinishProjectRelease(t.Context(), release.ID, finishedRelease, time.Now()); err != nil {
			t.Fatal(err)
		}
		if _, err := start.st.EndProjectReleasesAtBoot(t.Context(), "legion", time.Now()); err != nil {
			t.Fatal(err)
		}
		next := start.process(t, &projectRelease{})
		if spawned := next.read(); spawned != 1 {
			t.Fatalf("after the restart, the start spawned %d processes, want 1", spawned)
		}
		if spawned := next.read(); spawned != 1 {
			t.Fatalf("a second read after the restart left %d processes spawned, want the one", spawned)
		}
	})
}

type lateReleaseRoster struct {
	*pacedLaunchDispatch
	issue string
}

func (r lateReleaseRoster) ListIssues(context.Context, string, []string) ([]dispatch.IssueSummary, error) {
	return []dispatch.IssueSummary{{Key: r.issue, Status: "in_progress", HandedOver: true, LastSeq: pacedLaunchRevision}}, nil
}

type releaseAtTaskPreparation struct {
	pacedPodSpecs
	before func(context.Context) error
	held   chan error
}

func (s releaseAtTaskPreparation) SpawnSpec(ctx context.Context, c supervise.Claim) (runtime.SpawnSpec, error) {
	spec, err := s.pacedPodSpecs.SpawnSpec(ctx, c)
	prepare := spec.PrepareTaskPodStart
	spec.PrepareTaskPodStart = func(ctx context.Context, loc runtime.Locator) error {
		if err := s.before(ctx); err != nil {
			return err
		}
		err := prepare(ctx, loc)
		if errors.Is(err, runtime.ErrProjectReleased) {
			s.held <- err
		}
		return err
	}
	return spec, err
}

func TestAReleaseAtTaskPreparationStartsTheSameTaskWhenItEnds(t *testing.T) {
	t.Parallel()
	task := dispatch.WorkflowTask{ID: "check", Role: "reviewer", Type: "review", Repository: pacedLaunchRepo, PullRequest: pacedLaunchPull}
	p := newPacedLaunchRig(t, task, func(s *dispatch.WorkflowSnapshot) { s.PullRequests = openPullAt(pacedLaunchHead) })
	mark := &projectRelease{}
	p.w.releaseMark, p.w.dispatch = mark, lateReleaseRoster{pacedLaunchDispatch: p.dispatch, issue: p.issue}
	held := make(chan error, 1)
	var release store.ProjectRelease
	p.sup.deps.Runtime = &productionPodRuntime{Runtime: p.rt, startPod: newProductionPod}
	p.sup.deps.Specs = releaseAtTaskPreparation{
		held: held,
		before: func(ctx context.Context) error {
			if release.ID != 0 {
				return nil
			}
			var err error
			release, _, err = p.st.StartProjectRelease(ctx, "LEGION", time.Now, time.Minute)
			return err
		},
	}
	if err := p.deliver(); err != nil && !errors.Is(err, runtime.ErrProjectReleased) {
		t.Fatalf("the late launch check during the release returned %v", err)
	}
	if err := testwait.Receive(t, "the real task check to refuse preparation during the release", held); !errors.Is(err, errTaskLaunchHeld) ||
		!strings.Contains(err.Error(), string(taskWorkReleased)) {
		t.Fatalf("the late launch check returned %v, want the running project release", err)
	}
	before := p.launch()
	c, found, err := p.st.ReadClaim(t.Context(), before.Claim)
	if err != nil || !found || c.State != supervise.StateQueued || c.Budgets != (supervise.Budgets{}) ||
		before.BindingID == "" || before.ProcessGeneration != 0 || before.PreparedPod != nil || len(p.rt.CallsOf("Spawn")) != 0 {
		t.Fatalf("the held launch = %+v, claim = %+v, found %t, %v, want a queued reservation with no process or charge", before, c, found, err)
	}

	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		p.w.taskIssues.runRoster(ctx)
	}()
	t.Cleanup(func() { cancel(); <-done })
	mark.mark()
	mark.recorded(release.ID)
	releaser := &projectReleaser{mark: mark, store: releasingStore{p.st}, taskWorkflow: p.w, retry: time.Millisecond, log: quietLogger()}
	releaser.writeFinish(ctx, &releaseRun{id: release.ID}, finishedRelease, time.Now())
	testwait.Receive(t, "the release finish alone to reconcile the held task", p.applied)
	p.started(pacedLaunchHead)
	after := p.launch()
	c, found, err = p.st.ReadClaim(t.Context(), after.Claim)
	if err != nil || !found || after.BindingID != before.BindingID || after.Launch != before.Launch ||
		after.ProcessLocator == nil || after.ProcessGeneration != c.Generation || c.Budgets != (supervise.Budgets{}) {
		t.Fatalf("after the release launch = %+v, claim = %+v, found %t, %v, want reservation %+v started once without a charge", after, c, found, err, before)
	}
	t.Logf("release %d finished and launch %d binding %s started once at generation %d without a new issue event or budget charge",
		release.ID, after.Launch, after.BindingID, after.ProcessGeneration)
}

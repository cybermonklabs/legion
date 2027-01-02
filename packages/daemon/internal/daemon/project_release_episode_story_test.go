package daemon

import (
	"context"
	"errors"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/consumernames"

	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

const episodeTask = "check"

type episodeStory struct {
	t       *testing.T
	st      *store.Store
	client  *dispatch.HTTPClient
	issue   string
	task    string
	binding string
	attempt string
	older   store.ProjectRelease
	newer   store.ProjectRelease
}

func newEpisodeStory(t *testing.T) *episodeStory {
	t.Helper()
	ctx := t.Context()
	board := startScratchDispatchOn(t, scratchDispatchOptions{github: blockersGitHubWithDelivery(t, true)})
	dispatchCallAs(t, board.base, http.MethodPost, "/api/v2/projects",
		map[string]string{"key": "LEGION", "name": "Release episode proof"}, nil, asPerson)
	var issue scratchIssue
	dispatchCallAs(t, board.base, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": "LEGION", "title": "Held task", "labels": []string{"legion"}}, &issue, asPerson)
	dispatchCallAs(t, board.base, http.MethodPatch, "/api/v1/issues/"+issue.Key, map[string]string{"status": "in_progress"}, nil, asPerson)
	dispatchCallAs(t, board.base, http.MethodPatch, "/api/v1/issues/"+issue.Key, map[string]string{"repo": "acme/widgets"}, nil, asPerson)
	cfg := config.Config{Project: "LEGION", DispatchURL: board.base, DispatchTokenBroker: true}
	identity := sharedScratchBroker().withDaemonIdentity(nil)
	transport, err := settledDispatch(ctx, cfg, func(key string) string {
		value, _ := envValue(identity, key)
		return value
	}, quietLogger())
	if err != nil {
		t.Fatal(err)
	}
	client := daemonDispatchClient(cfg, transport, "")
	st := openOutboxStore(t, isolatedOutboxPool(t))
	if _, err := st.Pool().Exec(ctx, `insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq)
		values ($1, $1, 'LEGION', 'Held task', 'testing', 1, 'in_progress', 'A', 1)`, issue.Key); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Pool().Exec(ctx, `insert into slots (issue, index, admitted_at) values ($1, 0, now())`, issue.Key); err != nil {
		t.Fatal(err)
	}
	tasks := []dispatch.WorkflowTask{{ID: episodeTask, Role: "tester", Type: "testing", Agent: "tester", Needs: []string{}, Merges: new(false)}}
	if plan, err := client.PutTaskPlan(ctx, issue.Key, workflow.PlanID(issue.Key, 1), dispatch.TaskPlanWrite{
		Generation: 1, Source: "default", Group: "owner", Tasks: tasks,
	}); err != nil || len(plan.Tasks) != 1 {
		t.Fatalf("select the plan of %s: %+v, %v", issue.Key, plan, err)
	}
	return &episodeStory{t: t, st: st, client: client, issue: issue.Key}
}

func (s *episodeStory) read() (dispatch.WorkflowSnapshot, dispatch.WorkflowTaskSlot) {
	s.t.Helper()
	snapshot := readTypedPlan(s.t, s.client, s.issue)
	return snapshot, typedPlanSlot(s.t, snapshot, episodeTask)
}

type episodeProcess struct {
	t     *testing.T
	story *episodeStory
	rig   *issueRig
	w     *workflowRuntime
	mark  *projectRelease
	ticks chan time.Time
	reads atomic.Int64
	halt  func()
}

func (s *episodeStory) process(mark *projectRelease) *episodeProcess {
	t := s.t
	t.Helper()
	r := newIssueRig(t)
	r.sup.store, r.sup.deps.Store, r.sup.deps.Specs = s.st, s.st, custodyPlacementSpecs{}
	r.sup.deps.TaskClaim = s.st.HasTaskClaim
	life, stop := context.WithCancel(t.Context())
	p := &episodeProcess{t: t, story: s, rig: r, mark: mark, ticks: make(chan time.Time)}
	p.w = &workflowRuntime{pool: s.st.Pool(), bootStore: s.st, records: record.NewStore(), dispatch: s.client, dispatchProject: "LEGION",
		projectID: r.project, outbox: &outbox{supervisor: r.sup}, releaseMark: mark, log: quietLogger(), now: time.Now, life: life,
		controllerTicks: p.ticks, issueReconcileWake: make(chan struct{}, 1)}
	queue, err := newTaskIssueQueue(p.w, s.client, func(ctx context.Context, read dispatch.WorkflowSnapshot) error {
		defer p.reads.Add(1)
		return p.w.applyTaskSnapshot(ctx, read, s.client, nil)
	})
	if err != nil {
		t.Fatal(err)
	}
	queue.life = life
	p.w.taskIssues = queue
	var loops sync.WaitGroup
	loops.Go(func() { queue.runRoster(life) })
	loops.Go(func() { p.w.tickController(life) })
	p.halt = func() {
		stop()
		loops.Wait()
		r.sup.stop()
	}
	t.Cleanup(p.halt)
	return p
}

func (p *episodeProcess) releaser() *projectReleaser {
	return &projectReleaser{mark: p.mark, store: releasingStore{p.story.st}, taskWorkflow: p.w, retry: time.Millisecond, log: quietLogger()}
}

func (p *episodeProcess) spawns() int {
	return len(p.rig.rt.CallsOf("Spawn"))
}

func (p *episodeProcess) awaitRead(after int64, why string) {
	p.t.Helper()
	testwait.Eventually(p.t, why, func() bool { return p.reads.Load() > after })
}

func (p *episodeProcess) deliver(why string) {
	p.t.Helper()
	snapshot, _ := p.story.read()
	settled := make(chan error, 2)
	hint := intake.IssueHint{Issue: p.story.issue, Revision: snapshot.Revision, Reload: true}
	if !p.w.taskIssues.offer(p.t.Context(), hint, func(err error) { settled <- err }) {
		p.t.Fatalf("%s: the task queue did not take the read of %s", why, p.story.issue)
	}
	if err := testwait.Receive(p.t, why, settled); err != nil {
		p.t.Fatalf("%s: the read of %s settled with %v", why, p.story.issue, err)
	}
}

func (p *episodeProcess) tick(why string) {
	p.t.Helper()
	select {
	case p.ticks <- time.Now():
	case <-testwait.Context(p.t).Done():
		p.t.Fatalf("%s: the controller turn loop took no turn", why)
	}
}

func (p *episodeProcess) quiet(why string) {
	p.t.Helper()
	if testwait.Holds(200*time.Millisecond, testwait.Poll, func() bool { return p.spawns() != 0 }) {
		p.t.Fatalf("%s: %d processes started, want none", why, p.spawns())
	}
}

func (p *episodeProcess) held(why string) {
	p.t.Helper()
	ctx := p.t.Context()
	s := p.story
	if spawned := p.spawns(); spawned != 0 {
		p.t.Fatalf("%s: %d processes started, want none while a release holds the project", why, spawned)
	}
	if err := p.w.taskLaunchHold(ctx, s.issue); !errors.Is(err, errTaskLaunchHeld) || !errors.Is(err, runtime.ErrProjectReleased) {
		p.t.Fatalf("%s: the launch hold of %s is %v, want the project release", why, s.issue, err)
	}
	launch, found, err := s.st.LatestTaskLaunch(ctx, s.issue, s.task, s.attempt)
	if err != nil || found && (launch.Launch != 1 || launch.ProcessGeneration != 0 || launch.ProcessLocator != nil || s.binding != "" && launch.BindingID != s.binding) {
		p.t.Fatalf("%s: the held task has launch %+v (found %t, %v), want at most launch 1 reserved with no process", why, launch, found, err)
	}
	if found {
		s.binding = launch.BindingID
	}
	snapshot, slot := s.read()
	attempt, present := taskAttemptOf(snapshot, s.attempt)
	if slot.Attempt != s.attempt || !present || !attempt.Current || len(attempt.Launches) > 1 ||
		len(attempt.Launches) == 1 && (attempt.Launches[0].Number != 1 || attempt.Launches[0].Session != "" || attempt.Launches[0].Retired) {
		p.t.Fatalf("%s: Dispatch shows the task as %+v with attempt %+v (found %t), want attempt %s granted with no started launch", why, slot, attempt, present, s.attempt)
	}
}

func (p *episodeProcess) startedOnce(why string) {
	p.t.Helper()
	ctx := p.t.Context()
	s := p.story
	testwait.Eventually(p.t, why+": the held task to start", func() bool { return p.spawns() != 0 })
	if testwait.Holds(200*time.Millisecond, testwait.Poll, func() bool { return p.spawns() > 1 }) {
		p.t.Fatalf("%s: the stored finish of the newer release started %d processes, want exactly one", why, p.spawns())
	}
	launch, found, err := s.st.LatestTaskLaunch(ctx, s.issue, s.task, s.attempt)
	if err != nil || !found || launch.Launch != 1 || launch.ProcessGeneration == 0 || launch.ProcessLocator == nil || s.binding != "" && launch.BindingID != s.binding {
		p.t.Fatalf("%s: the launch of attempt %s is %+v (found %t, %v), want launch 1 of the held reservation %q bound to its one process", why, s.attempt, launch, found, err, s.binding)
	}
	calls := p.rig.rt.CallsOf("Spawn")
	if len(calls) != 1 || calls[0].Spec.Issue != s.issue || calls[0].Spec.Claim != launch.Claim {
		p.t.Fatalf("%s: the spawns are %+v, want one process of %s for claim %s", why, calls, s.issue, launch.Claim)
	}
	snapshot, slot := s.read()
	attempt, present := taskAttemptOf(snapshot, s.attempt)
	if slot.Attempt != s.attempt || !present || len(attempt.Launches) != 1 || attempt.Launches[0].Number != 1 || attempt.Launches[0].Retired {
		p.t.Fatalf("%s: Dispatch shows attempt %+v (found %t) of slot %+v, want attempt %s with launch 1 alone", why, attempt, present, slot, s.attempt)
	}
	if p.mark.held() {
		p.t.Fatalf("%s: the process still keeps a release pause", why)
	}
	if err := p.w.taskLaunchHold(ctx, s.issue); err != nil {
		p.t.Fatalf("%s: the launch hold of %s is %v, want none", why, s.issue, err)
	}
}

func (s *episodeStory) heldThroughTheNewerFinish(p *episodeProcess) {
	t := s.t
	t.Helper()
	ctx := t.Context()
	if !p.mark.mark() {
		t.Fatal("the first release could not take the project's pause")
	}
	s.older = startProjectRelease(t, s.st, "LEGION")
	p.mark.recorded(s.older.ID)
	reads := p.reads.Load()
	p.releaser().writeFinish(ctx, &releaseRun{id: s.older.ID}, finishedRelease, time.Now())
	if p.mark.held() {
		t.Fatalf("release %d's told finish left its own pause standing", s.older.ID)
	}
	p.awaitRead(reads, "release 1's finish to read the task roster")
	_, slot := s.read()
	if slot.Attempt == "" {
		t.Fatalf("release 1's roster pass took no run of the ready task: %+v", slot)
	}
	s.task, s.attempt = slot.Key, slot.Attempt
	if spawned := p.spawns(); spawned != 0 {
		t.Fatalf("release 1's roster pass took the task and started %d processes, want the take alone", spawned)
	}

	if !p.mark.mark() {
		t.Fatal("the second release could not take the project's pause")
	}
	s.newer = startProjectRelease(t, s.st, "LEGION")
	p.mark.recorded(s.newer.ID)
	if s.newer.ID == s.older.ID {
		t.Fatalf("both releases have id %d", s.newer.ID)
	}
	p.deliver("a read of the granted task during release 2")
	p.held("the granted task queued during release 2")

	p.releaser().writeFinish(ctx, &releaseRun{id: s.older.ID}, finishedRelease, time.Now())
	p.releaser().completed(ctx, s.older.ID)
	p.quiet("a late finish of release 1 during release 2")
	p.deliver("a read of the task after release 1's late finish")
	p.held("a late finish of release 1 during release 2")

	dropped, drop := context.WithCancel(ctx)
	silent := p.releaser()
	silent.atFinish = func(context.Context) { drop() }
	silent.writeFinish(dropped, &releaseRun{id: s.newer.ID}, finishedRelease, time.Now())
	p.quiet("release 2's stored finish whose notice never ran")
	p.deliver("a read of the task after release 2's finish was stored without its notice")
	if spawned := p.spawns(); spawned != 0 {
		t.Fatalf("release 1's finish ended release 2's pause: a read after release 2's finish was stored, with its notice lost and before any recovery, started %d processes, want none", spawned)
	}
	p.releaser().writeFinish(ctx, &releaseRun{id: s.older.ID}, finishedRelease, time.Now())
	p.deliver("a read of the task after another late finish of release 1")
	if spawned := p.spawns(); spawned != 0 {
		t.Fatalf("release 1's finish ended release 2's pause: another late finish of release 1 started %d processes before any recovery, want none", spawned)
	}
	if id, held := p.mark.episode(); !held || id != s.newer.ID {
		t.Fatalf("release 1's finish ended release 2's pause: the process keeps the pause of release %d (held %t), want release %d", id, held, s.newer.ID)
	}
	p.held("release 2's stored finish before any recovery")
	stored, found, err := s.st.ReadProjectRelease(ctx, "legion")
	if err != nil || !found || stored.ID != s.newer.ID || stored.Runs() {
		t.Fatalf("the newest stored release is %+v (found %t, %v), want release %d finished", stored, found, err, s.newer.ID)
	}
}

func episodeIntake(t *testing.T, p *episodeProcess, js jetstream.JetStream) *intake.Consumers {
	t.Helper()
	client := p.story.client
	spec := intake.ConsumerSpec{Project: "LEGION", AckWait: time.Minute, Logger: quietLogger(),
		ReadDispatchEvent: client.IssueEvent, ReadDispatchProjectEvent: client.ProjectEvent, DispatchGap: p.w.wakeIssueRelist}
	p.w.taskIssues.configureIntake(&spec)
	consumers, err := intake.OpenConsumers(testwait.Context(t), js, p.story.st.Pool(), spec)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(consumers.Close)
	return consumers
}

func TestALateFinishOfAnEndedReleaseStartsNothingAndARecoveredFinishStartsTheHeldTaskOnce(t *testing.T) {
	t.Parallel()
	t.Run("a gap in the event stream", func(t *testing.T) {
		t.Parallel()
		ctx := t.Context()
		s := newEpisodeStory(t)
		p := s.process(&projectRelease{})
		s.heldThroughTheNewerFinish(p)

		js := testnats.InProcessJetStream(t)
		testnats.CreateStream(t, js, jetstream.StreamConfig{Name: "ENVOY_NOTIFICATIONS", Subjects: []string{"notifications.>"}})
		reads := p.reads.Load()
		consumers := episodeIntake(t, p, js)
		p.awaitRead(reads, "the stream gap to read the task roster")
		p.startedOnce("after a gap in the event stream")

		consumers.Close()
		if err := js.DeleteConsumer(ctx, "ENVOY_NOTIFICATIONS", consumernames.DaemonConsumerName("LEGION", consumernames.DaemonDispatch)); err != nil {
			t.Fatal(err)
		}
		reads = p.reads.Load()
		episodeIntake(t, p, js)
		p.awaitRead(reads, "a second stream gap to read the task roster")
		p.startedOnce("after a second gap in the event stream")

		p.releaser().completed(ctx, s.newer.ID)
		p.releaser().writeFinish(ctx, &releaseRun{id: s.older.ID}, finishedRelease, time.Now())
		p.deliver("a read of the task after the late notices of both releases")
		p.startedOnce("after the late notices of both releases and a read")
	})

	t.Run("a reboot", func(t *testing.T) {
		t.Parallel()
		ctx := t.Context()
		s := newEpisodeStory(t)
		first := s.process(&projectRelease{})
		s.heldThroughTheNewerFinish(first)

		first.halt()
		if spawned := first.spawns(); spawned != 0 {
			t.Fatalf("the stopped process started %d processes, want none", spawned)
		}
		if _, err := s.st.EndProjectReleasesAtBoot(ctx, "legion", time.Now()); err != nil {
			t.Fatal(err)
		}
		next := s.process(&projectRelease{})
		reads := next.reads.Load()
		next.tick("the boot's first controller turn")
		next.awaitRead(reads, "the boot's first controller turn to read the task roster")
		next.startedOnce("after a reboot")

		next.releaser().writeFinish(ctx, &releaseRun{id: s.older.ID}, finishedRelease, time.Now())
		next.releaser().writeFinish(ctx, &releaseRun{id: s.newer.ID}, finishedRelease, time.Now())
		reads = next.reads.Load()
		next.tick("a second controller turn")
		next.awaitRead(reads, "a second controller turn to read the task roster")
		next.deliver("a read of the task after the reboot")
		next.startedOnce("after the late finishes of both releases a second turn and a read")
		if spawned := first.spawns(); spawned != 0 {
			t.Fatalf("the stopped process started %d processes after the reboot, want none", spawned)
		}
	})
}

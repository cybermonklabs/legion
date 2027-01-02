package daemon

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/core/taskgraph"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

type launchSearches struct {
	*fake.Runtime
	standing atomic.Bool
	searched []uint64
}

func (r *launchSearches) FindTaskProcess(ctx context.Context, worker claim.Token, generation uint64) (runtime.Locator, bool, error) {
	r.searched = append(r.searched, generation)
	if r.standing.Load() {
		return runtime.Locator{Claim: worker, Incarnation: "standing"}, true, nil
	}
	return r.Runtime.FindTaskProcess(ctx, worker, generation)
}

type launchSearchesInAPod struct {
	*launchSearches
	pod *productionPodRuntime
}

func (r launchSearchesInAPod) TaskPodPlacement(ctx context.Context, issue string, slot claim.Agent, role claim.Role) (string, runtime.PodLack, error) {
	return r.pod.TaskPodPlacement(ctx, issue, slot, role)
}

func (r launchSearchesInAPod) Spawn(ctx context.Context, spec runtime.SpawnSpec) (runtime.Locator, error) {
	return r.pod.Spawn(ctx, spec)
}

func (r launchSearchesInAPod) Resume(ctx context.Context, previous *runtime.Locator, spec runtime.SpawnSpec) (runtime.Locator, error) {
	pod := runtime.Locator{Claim: spec.Claim, Runtime: runtime.RuntimeSandbox, Incarnation: runtime.SandboxIncarnation(newProductionPod, spec.Generation),
		Sandbox: &runtime.SandboxLocator{Namespace: "test", Name: "issue-sandbox", Container: runtime.IssuePodContainer,
			PodUID: newProductionPod, Generation: spec.Generation}}
	if err := spec.PrepareTaskPodStart(ctx, pod); err != nil {
		return runtime.Locator{}, errors.Join(runtime.ErrTaskPreparation, err)
	}
	return r.launchSearches.Resume(ctx, previous, spec)
}

type resumedLaunch struct {
	*pacedLaunchRig
	searches *launchSearches
}

func (p *pacedLaunchRig) afterAnEarlierSession(c supervise.Claim, pod bool) *resumedLaunch {
	p.t.Helper()
	r := &resumedLaunch{pacedLaunchRig: p, searches: &launchSearches{Runtime: p.rt}}
	p.sup.deps.Runtime = r.searches
	if pod {
		p.sup.deps.Runtime = launchSearchesInAPod{launchSearches: r.searches, pod: &productionPodRuntime{Runtime: p.rt, startPod: newProductionPod}}
		p.sup.deps.Specs = pacedPodSpecs{}
	}
	c.Session, c.SessionFile, c.Generation = "earlier-session", "/sessions/earlier-session.jsonl", 3
	c.SessionRun.Backend, c.SessionRun.Role = runtime.BackendOmp, c.Role
	if _, err := p.st.PutClaim(p.ctx, c); err != nil {
		p.t.Fatal(err)
	}
	p.restartFrom(c)
	p.rt.ScriptResume(fake.SpawnResult{Err: runtime.ErrSessionFileMissing})
	return r
}

func newResumedLaunch(t *testing.T, task dispatch.WorkflowTask, pod bool) *resumedLaunch {
	t.Helper()
	p := newPacedLaunchRig(t, task, func(s *dispatch.WorkflowSnapshot) { s.PullRequests = openPullAt(pacedLaunchHead) })
	worker, err := claim.AgentToken(p.project, custodyTestIssue, claim.Agent(taskAgentKey(*p.dispatch.snapshot, p.dispatch.snapshot.Attempts[0])))
	if err != nil {
		t.Fatal(err)
	}
	return p.afterAnEarlierSession(supervise.Claim{Token: worker, Project: p.project, Tree: custodyTestIssue, Issue: custodyTestIssue,
		Role: claim.Role(task.Role), State: supervise.StateQueued}, pod)
}

func newResumedBuild(t *testing.T) *resumedLaunch {
	t.Helper()
	return newResumedLaunch(t, dispatch.WorkflowTask{ID: "build", Role: "implementer", Repository: pacedLaunchRepo, PullRequest: pacedLaunchPull}, false)
}

func (r *resumedLaunch) refuseTheFreshStart(refusal error) {
	r.dispatch.change(func() {
		r.dispatch.refuse = func(report.Binding) error {
			if len(r.dispatch.sent) == 3 {
				return refusal
			}
			return nil
		}
	})
}

func (r *resumedLaunch) boundToNoProcess() store.SavedTaskLaunch {
	r.t.Helper()
	launch := r.launch()
	c, found, err := r.st.ReadClaim(r.t.Context(), launch.Claim)
	if err != nil || !found || c.State != supervise.StateQueued || c.Locator != nil || c.Budgets.LaunchFailures != 0 ||
		launch.ProcessGeneration == 0 || launch.ProcessGeneration != c.Generation || launch.ProcessLocator != nil || launch.EndedAt != nil {
		r.t.Fatalf("after the failed resume the launch = %+v and its claim = %+v (found %t, %v), want the launch bound to the queued claim's generation with no process",
			launch, c, found, err)
	}
	if resumes, spawns := len(r.rt.CallsOf("Resume")), len(r.rt.CallsOf("Spawn")); resumes != 1 || spawns != 0 || len(r.searches.searched) != 0 {
		r.t.Fatalf("the refused start made %d resumes, %d spawns and the searches %v, want one resume alone", resumes, spawns, r.searches.searched)
	}
	return launch
}

func (r *resumedLaunch) startedAfterItsSearch(bound store.SavedTaskLaunch) {
	r.t.Helper()
	r.started(pacedLaunchHead)
	if launch := r.launch(); launch.BindingID != bound.BindingID || launch.ProcessGeneration != bound.ProcessGeneration+1 ||
		!slices.Equal(r.searches.searched, []uint64{bound.ProcessGeneration}) {
		r.t.Fatalf("the launch started as %+v after the searches %v, want the binding of %+v one generation later, after one search of its generation",
			launch, r.searches.searched, bound)
	}
}

func TestAStartRefusedAfterItsFailedResumeStartsFromAPacedRead(t *testing.T) {
	t.Parallel()
	for _, restart := range []bool{false, true} {
		for _, pod := range []bool{false, true} {
			t.Run(map[bool]string{false: "tmux", true: "pod"}[pod]+map[bool]string{false: "", true: ", across a restart"}[restart], func(t *testing.T) {
				t.Parallel()
				r := newResumedLaunch(t, dispatch.WorkflowTask{ID: "check", Role: "reviewer", Type: "review",
					Repository: pacedLaunchRepo, PullRequest: pacedLaunchPull}, pod)
				r.refuseTheFreshStart(staleLaunch)
				r.deliverSettled()
				bound := r.boundToNoProcess()
				r.warned(1, staleLaunch.Code)
				if restart {
					c, _, err := r.st.ReadClaim(r.ctx, bound.Claim)
					if err != nil {
						t.Fatal(err)
					}
					r.restartFrom(c)
				}
				r.nextPacedRead(3)
				r.startedAfterItsSearch(bound)
			})
		}
	}
}

type refusedStartClaimWrite struct {
	supervise.Store
	cut error
	hit atomic.Bool
}

func (s *refusedStartClaimWrite) PutClaim(ctx context.Context, c supervise.Claim) (bool, error) {
	if supervise.RefusedTaskStartBinding(ctx, c.Generation) != "" && s.hit.CompareAndSwap(false, true) {
		return false, s.cut
	}
	return s.Store.PutClaim(ctx, c)
}

func TestARefusedTaskStartKeepsItsReceiptWhenTheQueuedClaimWriteIsRepaired(t *testing.T) {
	t.Parallel()
	r := newResumedBuild(t)
	worker, err := claim.AgentToken(r.project, custodyTestIssue, claim.Agent(taskAgentKey(*r.dispatch.snapshot, r.dispatch.snapshot.Attempts[0])))
	if err != nil {
		t.Fatal(err)
	}
	before, found, err := r.st.ReadClaim(r.ctx, worker)
	if err != nil || !found {
		t.Fatalf("read the worker before launch: found=%t, %v", found, err)
	}
	fault := &refusedStartClaimWrite{Store: r.st, cut: &pgconn.PgError{Code: "57P03", Message: "the database system is starting up"}}
	r.sup.deps.Store = fault
	r.restartFrom(before)
	r.refuseTheFreshStart(staleLaunch)
	if err := r.deliver(); !errors.Is(err, fault.cut) || !fault.hit.Load() || r.w.taskIssues.owesRetry() {
		t.Fatalf("the failed claim write must return its event to the bus: hit=%t, paced retry=%t, error=%v",
			fault.hit.Load(), r.w.taskIssues.owesRetry(), err)
	}
	bound := r.launch()
	if bound.ProcessGeneration == 0 || bound.ProcessLocator != nil || len(r.rt.CallsOf("Spawn")) != 0 {
		t.Fatalf("the launch was not held with its original binding and no process: %+v", bound)
	}
	if err := r.deliver(); err != nil {
		t.Fatalf("redeliver the same event after the store recovers: %v", err)
	}
	var receipts int
	eventID := fmt.Sprintf("%s:%d", bound.BindingID, bound.ProcessGeneration)
	if err := r.st.Pool().QueryRow(r.ctx, `select count(*) from processed_events where source = 'task-start-refusal' and event_id = $1`, eventID).Scan(&receipts); err != nil || receipts != 1 {
		t.Fatalf("the repaired queued claim retained %d exact refusal receipts, error %v, want one", receipts, err)
	}
	r.startedAfterItsSearch(bound)
}

func TestACancelledTaskStartKeepsItsConfirmedRefusalAcrossRestart(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		proof func(error) error
	}{
		{name: "preparation refused the start", proof: func(err error) error { return errors.Join(runtime.ErrTaskPreparation, err) }},
		{name: "runtime sent no start", proof: runtime.NoProcessStarted},
		{name: "unknown after the start was sent"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			task := dispatch.WorkflowTask{ID: "build", Role: "implementer", Repository: pacedLaunchRepo, PullRequest: pacedLaunchPull}
			p := newPacedLaunchRig(t, task, func(s *dispatch.WorkflowSnapshot) { s.PullRequests = openPullAt(pacedLaunchHead) })
			rt := &launchSearches{Runtime: p.rt}
			p.sup.deps.Runtime = rt
			cut, cancel := context.WithCancel(t.Context())
			defer cancel()
			var bound store.SavedTaskLaunch
			p.rt.OnSpawn = func(ctx context.Context) error {
				bound = p.launch()
				cancel()
				if tc.proof != nil {
					return tc.proof(ctx.Err())
				}
				return ctx.Err()
			}
			snapshot, err := p.dispatch.WorkflowSnapshot(t.Context(), p.issue)
			if err != nil {
				t.Fatal(err)
			}
			if err := p.w.launchSelectedTask(cut, snapshot, snapshot.Tasks[0]); !errors.Is(err, context.Canceled) {
				t.Fatalf("the interrupted launch returned %v, want context cancellation", err)
			}
			p.rt.OnSpawn = nil
			if bound.Launch != 1 || bound.BindingID == "" || bound.ProcessGeneration == 0 || bound.ProcessLocator != nil {
				t.Fatalf("the cancellation arrived without an exact unstarted binding: %+v", bound)
			}
			if _, found, err := p.rt.FindTaskProcess(t.Context(), bound.Claim, bound.ProcessGeneration); found || err != nil {
				t.Fatalf("the daemon's runtime reports a process for the cut generation: found=%t error=%v", found, err)
			}
			stored, found, err := p.st.ReadClaim(t.Context(), bound.Claim)
			if err != nil || !found || stored.Generation != bound.ProcessGeneration || stored.Locator != nil {
				t.Fatalf("the cut generation left claim %+v, found=%t error=%v", stored, found, err)
			}
			var receipts int
			eventID := fmt.Sprintf("%s:%d", bound.BindingID, bound.ProcessGeneration)
			if err := p.st.Pool().QueryRow(t.Context(), `select count(*) from processed_events
				where source = 'task-start-refusal' and event_id = $1`, eventID).Scan(&receipts); err != nil {
				t.Fatal(err)
			}
			p.restartFrom(stored)
			retry := p.deliver()
			launches, err := p.st.TaskClaimLaunches(t.Context(), bound.Claim)
			if err != nil || len(launches) != 1 || launches[0].BindingID != bound.BindingID || launches[0].Launch != bound.Launch {
				t.Fatalf("restart changed the reserved launch: %+v, error=%v", launches, err)
			}
			if !slices.Equal(rt.searched, []uint64{bound.ProcessGeneration}) {
				t.Fatalf("restart searched generations %v, want exactly %d", rt.searched, bound.ProcessGeneration)
			}
			current := launches[0]
			spawns := p.rt.CallsOf("Spawn")
			if tc.proof == nil {
				if receipts != 0 || retry == nil || len(spawns) != 1 || current.ProcessGeneration != bound.ProcessGeneration {
					t.Fatalf("the unknown start was treated as a refusal: receipts=%d, retry=%v, spawn calls=%d, launch=%+v",
						receipts, retry, len(spawns), current)
				}
				return
			}
			if receipts != 1 || retry != nil || len(spawns) != 2 || current.ProcessGeneration != bound.ProcessGeneration+1 {
				t.Fatalf("the confirmed refusal stranded or duplicated the launch: receipts=%d, retry=%v, spawn calls=%d, launch=%+v",
					receipts, retry, len(spawns), current)
			}
			if _, found, err := p.rt.FindTaskProcess(t.Context(), current.Claim, current.ProcessGeneration); !found || err != nil {
				t.Fatalf("the only retried generation did not start a process: found=%t error=%v", found, err)
			}
		})
	}
}

func TestAnImportedStartRefusedAfterItsFailedResumeIsDeliveredOnce(t *testing.T) {
	t.Parallel()
	for _, restart := range []bool{false, true} {
		t.Run(map[bool]string{false: "in the same daemon", true: "across a restart"}[restart], func(t *testing.T) {
			t.Parallel()
			p := newImportedStart(t)
			r := p.afterAnEarlierSession(p.stored(), false)
			p.serve()
			r.refuseTheFreshStart(staleLaunch)
			p.deliverSettled()
			bound := r.boundToNoProcess()
			if restart {
				p.restartFrom(p.stored())
				p.serve()
			}
			p.nextPacedRead(3)
			r.startedAfterItsSearch(bound)
			worker := p.readyWorker()
			p.deliverSettled()
			p.told(worker)
		})
	}
}

// newImportedStartKeeping gives the imported task to a worker that no process runs and that kept its session.
func newImportedStartKeeping(t *testing.T, ranModel, taskModel string) *importedStart {
	t.Helper()
	task := dispatch.WorkflowTask{ID: "build", Role: "implementer", Model: taskModel, Repository: pacedLaunchRepo, PullRequest: pacedLaunchPull}
	return newImportedStartOn(t, task, func(s *dispatch.WorkflowSnapshot) { s.PullRequests = openPullAt(pacedLaunchHead) },
		supervise.Claim{State: supervise.StateQueued, Generation: 3, Session: "ses-kept", SessionFile: "/sessions/kept.jsonl",
			SessionRun: supervise.SessionRun{WorkerModel: ranModel, Backend: runtime.BackendOmp, Role: claim.RoleImplementer}})
}

// TestATaskAsksForALaterReadWhereNobodyReportsTheEndOfTheTurn gives the worker in a turn each message that it can hold. The
// machine reports the end of a turn for a message of a launch, for the daemon's own sentence about a relaunch, and for an
// agent that runs by command.
func TestATaskAsksForALaterReadWhereNobodyReportsTheEndOfTheTurn(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		message   taskgraph.Message
		byCommand bool
		reads     bool
	}{
		{name: "no message", message: taskgraph.MessageNone, reads: true},
		{name: "a message of no launch", message: taskgraph.MessageOther, reads: true},
		{name: "the unsent task of an earlier release", message: taskgraph.MessageImported, reads: true},
		{name: "the message of this launch", message: taskgraph.MessageOfLaunch},
		{name: "the message of another launch", message: taskgraph.MessageOfOtherLaunch},
		{name: "the sentence about a relaunch", message: taskgraph.MessageRelaunch},
		{name: "an agent by command", message: taskgraph.MessageNone, byCommand: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			w := &workflowRuntime{issueReconcileWake: make(chan struct{}, 1)}
			w.taskIssues = &taskIssueQueue{work: w, life: t.Context()}
			s := &taskStart{w: w, snapshot: dispatch.WorkflowSnapshot{Issue: custodyTestIssue, Revision: pacedLaunchRevision}}
			s.facts.Worker.State, s.facts.Message, s.facts.RunsByCommand = taskgraph.WorkerInTurn, tc.message, tc.byCommand
			if err := s.wait(t.Context(), taskgraph.StartStep{Do: taskgraph.StartWaits, Missing: taskgraph.MissingTurnEnd}); err != nil {
				t.Fatal(err)
			}
			if reads := w.taskIssues.owesRetry(); reads != tc.reads {
				t.Fatalf("the task that waits for the turn owes a later read: %t, want %t", reads, tc.reads)
			}
		})
	}
}

func TestAnImportedStartOfAWorkerWithAKeptSessionStartsOneProcess(t *testing.T) {
	t.Parallel()
	const own, other = "new-provider/new-model", "old-provider/old-model"
	for _, tc := range []struct{ name, ranModel string }{
		{"the kept session ran the task's model", own},
		{"the kept session ran another model", other},
		{"the kept session has no model recorded", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			p := newImportedStartKeeping(t, tc.ranModel, own)
			first := p.deliver()
			p.machine().Wait()
			spawned, resumed, launch := p.rt.CallsOf("Spawn"), p.rt.CallsOf("Resume"), p.launch()
			if first != nil || len(spawned)+len(resumed) != 1 || launch.ProcessGeneration == 0 {
				second := p.deliver()
				t.Fatalf("the first pass answered %v with %d spawns and %d resumes, launch 1 names process %d, and the next pass answered %v; want one process of launch 1 on the first pass",
					first, len(spawned), len(resumed), launch.ProcessGeneration, second)
			}
		})
	}
}

func TestAnImportedStartOfAWorkerWithAKeptSessionOfAnotherModelIsToldOnceInANewSession(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name         string
		refusedFirst bool
	}{
		{"the first start goes through", false},
		{"the first start is refused before its process", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			p := newImportedStartKeeping(t, "old-provider/old-model", "new-provider/new-model")
			if tc.refusedFirst {
				p.refuseBeforeTheProcess(staleLaunch)
			}
			p.deliverSettled()
			if tc.refusedFirst {
				p.waiting(1, staleLaunch.Code)
				p.dispatch.change(func() { p.dispatch.refuse = func(report.Binding) error { return nil } })
				p.nextPacedRead(2)
			}
			worker := p.readyWorker()
			if spec := p.rt.CallsOf("Spawn")[0].Spec; spec.ResumeSession != "" || spec.ResumeSessionID != "" || worker.Session == "ses-kept" {
				t.Fatalf("the task's process resumes %q (%q) in session %q, want a new session", spec.ResumeSession, spec.ResumeSessionID, worker.Session)
			}
			p.deliverSettled()
			p.told(worker)
		})
	}
}

func TestAnOutageAfterAFailedResumeReturnsItsEventAndTheNextOneStartsTheLaunch(t *testing.T) {
	t.Parallel()
	r := newResumedBuild(t)
	outage := &dispatch.Error{Status: http.StatusServiceUnavailable, Code: "RUN_REPORT_BUSY"}
	r.refuseTheFreshStart(outage)
	if err := r.deliver(); !errors.Is(err, outage) {
		t.Fatalf("the event of a launch Dispatch could not answer settled with %v, want it returned to the bus", err)
	}
	bound := r.boundToNoProcess()
	r.deliverSettled()
	r.startedAfterItsSearch(bound)
}

func TestALaunchStaysBoundWhileItsSearchFindsAProcess(t *testing.T) {
	t.Parallel()
	r := newResumedBuild(t)
	r.refuseTheFreshStart(staleLaunch)
	r.deliverSettled()
	bound := r.boundToNoProcess()
	r.searches.standing.Store(true)
	start := time.Now()
	now := start
	r.w.now = func() time.Time { return now }
	for _, look := range []struct {
		after time.Duration
		told  int
	}{{0, 0}, {10*time.Minute - time.Second, 0}, {10 * time.Minute, 1}, {20 * time.Minute, 1}} {
		now = start.Add(look.after)
		err := r.deliver()
		if launch, spawns := r.launch(), len(r.rt.CallsOf("Spawn")); launch.TaskLaunchProof != bound.TaskLaunchProof ||
			launch.ProcessGeneration != bound.ProcessGeneration || launch.ProcessLocator != nil || launch.EndedAt != nil ||
			r.dispatch.asked() != 3 || spawns != 0 {
			t.Fatalf("search found a standing process, but generation %d became %d with %d confirmations, %d spawns and error %v",
				bound.ProcessGeneration, launch.ProcessGeneration, r.dispatch.asked(), spawns, err)
		}
		if err == nil || !strings.Contains(err.Error(), "its launch stays bound") {
			t.Fatalf("a pass over a launch whose process stands ended with %v, want the launch held", err)
		}
		var told int
		if err := r.st.Pool().QueryRow(r.ctx, `select count(*) from outbox where kind = 'notice' and issue = $1`, r.issue).Scan(&told); err != nil {
			t.Fatal(err)
		}
		if told != look.told {
			t.Errorf("the process stands for %s, and the architect has %d notices, want %d", look.after, told, look.told)
		}
	}
	r.searches.standing.Store(false)
	r.searches.searched = nil
	r.nextPacedRead(3)
	r.startedAfterItsSearch(bound)
}

func TestAReleaseEndsALaunchBoundToNoProcess(t *testing.T) {
	t.Parallel()
	for name, release := range map[string]func(*resumedLaunch, store.SavedTaskLaunch) error{
		"of its task": func(r *resumedLaunch, bound store.SavedTaskLaunch) error {
			return r.w.endReleasedTaskLaunch(r.ctx, bound, true)
		},
		"of its project": func(r *resumedLaunch, bound store.SavedTaskLaunch) error {
			if err := r.w.recoverProjectTaskLocator(r.ctx, bound); err != nil {
				return err
			}
			return r.w.endReleasedTaskLaunch(r.ctx, r.launch(), true)
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newResumedBuild(t)
			r.refuseTheFreshStart(staleLaunch)
			r.deliverSettled()
			bound := r.boundToNoProcess()
			if err := release(r, bound); err != nil {
				t.Fatalf("release a launch that no process serves: %v", err)
			}
			if launch := r.launch(); launch.EndedAt == nil || launch.ProcessGeneration != 0 || !slices.Equal(r.searches.searched, []uint64{bound.ProcessGeneration}) {
				t.Fatalf("the released launch = %+v after the searches %v, want it ended unstarted after one search of generation %d",
					launch, r.searches.searched, bound.ProcessGeneration)
			}
		})
	}
}

func TestAQueuedUncertainTaskStartStaysBoundAfterAFinderMiss(t *testing.T) {
	t.Parallel()
	r := newResumedBuild(t)
	worker, err := claim.AgentToken(r.project, custodyTestIssue, claim.Agent(taskAgentKey(*r.dispatch.snapshot, r.dispatch.snapshot.Attempts[0])))
	if err != nil {
		t.Fatal(err)
	}
	c, found, err := r.st.ReadClaim(r.ctx, worker)
	if err != nil || !found {
		t.Fatalf("read the worker before launch: found=%t, %v", found, err)
	}
	var paused atomic.Bool
	r.sup.deps.Paused = func() (int64, bool) { return 7, paused.Load() }
	r.restartFrom(c)
	lost := errors.New("the launcher accepted the Start frame and the connection closed before its answer")
	r.rt.ScriptSpawn(fake.SpawnResult{Err: lost})
	if err := r.deliver(); !errors.Is(err, lost) {
		t.Fatalf("the start must reach a launcher that loses its reply: %v", err)
	}
	bound := r.launch()
	m, found := r.sup.Machine(worker)
	if !found || bound.ProcessGeneration == 0 || len(r.rt.CallsOf("Spawn")) != 1 || m.View().Claim.Locator != nil {
		t.Fatalf("the fixture must leave an issued generation without a locator: %+v", bound)
	}
	paused.Store(true)
	if err := m.Handle(r.ctx, supervise.RequestEnd{Claim: worker, Pause: 7, Reason: "a pause by the previous daemon"}); err != nil {
		t.Fatal(err)
	}
	queued, found, err := r.st.ReadClaim(r.ctx, worker)
	if err != nil || !found || queued.State != supervise.StateQueued || queued.Locator != nil ||
		queued.Generation != bound.ProcessGeneration || len(r.rt.CallsOf("Stop")) != 0 {
		t.Fatalf("the pause must queue the same generation without observing an end: %+v, %t, %v", queued, found, err)
	}
	paused.Store(false)
	r.restartFrom(queued)
	if err := r.deliver(); err == nil || !strings.Contains(err.Error(), "the launcher has not accounted for bound task launch") {
		t.Fatalf("the finder miss must hold the unaccounted generation: %v", err)
	}
	held := r.launch()
	if held.BindingID != bound.BindingID || held.ProcessGeneration != bound.ProcessGeneration ||
		len(r.rt.CallsOf("Spawn")) != 1 || !slices.Equal(r.searches.searched, []uint64{bound.ProcessGeneration}) {
		t.Fatalf("the miss changed the original process authority: before %+v, after %+v, searched %v", bound, held, r.searches.searched)
	}
}

type deliveryWriteOutage struct {
	supervise.Store
	down atomic.Bool
}

func (s *deliveryWriteOutage) PutDelivery(ctx context.Context, worker claim.Token, d supervise.Delivery) error {
	if s.down.Load() {
		return &pgconn.PgError{Code: "57P03", Message: "the database system is starting up"}
	}
	return s.Store.PutDelivery(ctx, worker, d)
}

func (p *importedStart) restartWith(change func(*supervise.Deps)) {
	p.t.Helper()
	change(&p.sup.deps)
	p.restartFrom(p.stored())
	p.serve()
}

func TestAReadyWorkerIsNeverSentTheTextThatItsConfirmationReplaced(t *testing.T) {
	t.Parallel()
	for _, restart := range []bool{false, true} {
		t.Run(map[bool]string{false: "in the same daemon", true: "across a restart"}[restart], func(t *testing.T) {
			t.Parallel()
			p := newImportedStart(t)
			writes := &deliveryWriteOutage{Store: p.st}
			p.restartWith(func(d *supervise.Deps) { d.Store = writes })
			p.deliverSettled()
			worker := p.readyWorker()
			const later = "Build it with the names of the later plan."
			p.dispatch.change(func() { p.dispatch.snapshot.Attempts[0].Definition.Text = later })
			writes.down.Store(true)
			var unwritten *pgconn.PgError
			if err := p.deliver(); !errors.As(err, &unwritten) {
				t.Fatalf("the event whose task text was not written settled with %v, want the failed write returned to the bus", err)
			}
			writes.down.Store(false)
			p.machine().Wait()
			p.untold()
			if restart {
				p.restart()
				p.untold()
			}
			p.deliverSettled()
			p.told(worker)
			if sent := p.conn.Prompts()[0].Message; !strings.Contains(sent, later) {
				t.Fatalf("the ready worker was sent %q, want the instructions the plan held when its session was confirmed", sent)
			}
		})
	}
}

func TestATaskWaitsWhileItsLaunchCannotBeRead(t *testing.T) {
	t.Parallel()
	p := newImportedStart(t)
	var down atomic.Bool
	p.restartWith(func(d *supervise.Deps) {
		d.TaskSessionOwed = func(ctx context.Context, owed supervise.Delivery) (bool, error) {
			if down.Load() {
				return false, errors.New("the database system is starting up")
			}
			return p.st.TaskSessionOwed(ctx, owed)
		}
	})
	p.deliverSettled()
	down.Store(true)
	worker := p.readyWorker()
	p.deliverSettled()
	p.machine().Wait()
	if launch := p.launch(); launch.Session != worker.Session || len(p.conn.Prompts()) != 0 || p.conn.refused.Load() != 0 {
		t.Fatalf("while its launch %+v could not be read the worker was sent %d tasks and refused %d, want none", launch, len(p.conn.Prompts()), p.conn.refused.Load())
	}
	down.Store(false)
	if err := p.machine().Handle(p.ctx, supervise.RuntimeObservation{Observation: runtime.Observation{
		Locator: *worker.Locator, Kind: runtime.Alive, At: time.Now()}}); err != nil {
		t.Fatal(err)
	}
	p.told(worker)
}

package daemon

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

const (
	podWithoutTheRole   = "pod-without-the-role"
	secondRetro         = "generated/retro/1/default/check"
	secondRetroAttempt  = "5d1c0c3e-8f0f-4a57-9a39-0f6f6f1f2a77"
	runningRetroSession = "ses-running-retro"
)

func (p *pacedLaunchRig) podLacksTheRole() *supervision {
	p.t.Helper()
	p.rt.ScriptIssuePod(p.issue, podWithoutTheRole)
	p.rt.OnSpawn = func(context.Context) error {
		if len(p.rt.CallsOf("ReplacePod")) > 0 {
			return nil
		}
		spawns := p.rt.CallsOf("Spawn")
		token := spawns[len(spawns)-1].Spec.Claim
		p.rt.ScriptPodDrift(token, breaking("the pod was built without this role")...)
		return runtime.NoProcessStarted(&runtime.AwaitingPodRound{Pod: *podUpdateLocator(token, p.issue, podWithoutTheRole), Reason: "the pod was built without this role"})
	}
	return p.supervisionOf(p.sup)
}

func (p *pacedLaunchRig) supervisionOf(sup *supervisor) *supervision {
	clock := &heldClock{}
	return &supervision{cfg: config.Config{Project: "LEGION", Runtime: config.Runtime{Name: "kubernetes"}, PodUpdateGrace: podUpdateGrace},
		log: p.w.log, runtime: p.rt, supervisor: sup, refreshGate: supervise.NewRefreshGate(0), planRole: planRoleOf(p.st),
		plan: plan{clock: clock, project: p.project, orphanSweep: orphanSweepInterval, enqueue: p.w.enqueueOutbox,
			recordedRepository: recordedRepositoryOf(p.w.recordedIssue), stepStands: p.w.stepStands}}
}

func (p *pacedLaunchRig) anotherWorkerIsIdleInThePod() {
	p.t.Helper()
	var tree string
	if err := p.st.Pool().QueryRow(p.ctx, `select tree from issues where key = $1`, p.issue).Scan(&tree); err != nil {
		p.t.Fatal(err)
	}
	token := mustClaimToken(p.t, p.issue, claim.RoleImplementer)
	worker := supervise.Claim{Token: token, Project: p.project, Tree: tree, Issue: p.issue, Role: claim.RoleImplementer, Generation: 1,
		State: supervise.StateIdle, Session: "ses-implementer", SessionFile: "/sessions/implementer.jsonl",
		Locator: podUpdateLocator(token, p.issue, podWithoutTheRole)}
	if _, err := p.st.PutClaim(p.ctx, worker); err != nil {
		p.t.Fatal(err)
	}
	if _, err := p.sup.restore(p.ctx, []supervise.Claim{worker}); err != nil {
		p.t.Fatal(err)
	}
}

func (p *pacedLaunchRig) waitsForItsPodsRound() *supervise.Machine {
	p.t.Helper()
	read := intake.IssueHint{Issue: p.issue, Revision: pacedLaunchRevision, Event: 1, Kind: "task.readiness_changed"}
	p.w.taskIssues.offer(p.ctx, read, p.w.taskIssues.retryAfter(p.ctx, read))
	testwait.Receive(p.t, "the read to reach the launch", p.applied)
	machine := p.closeReachesTheMachine()
	if pod, _ := machine.AwaitsPod(); podOf(pod) != podWithoutTheRole {
		p.t.Fatalf("the refused worker waits on %+v, want its issue's pod", pod)
	}
	return machine
}

func (p *pacedLaunchRig) nextReadFails() {
	p.t.Helper()
	p.firePacedRead(p.dispatch.asked())
	testwait.Eventually(p.t, "the failed read to owe another", func() bool {
		p.mu.Lock()
		defer p.mu.Unlock()
		return p.wait != 0
	})
}

func (p *pacedLaunchRig) replacements() int { return len(p.rt.CallsOf("ReplacePod")) }

func (p *pacedLaunchRig) supervises() bool {
	_, held := p.sup.Machine(p.launch().Claim)
	return held
}

func (p *pacedLaunchRig) sweep(s *supervision) {
	p.t.Helper()
	s.sweepOnce(p.ctx)
	for _, m := range s.supervisor.supervised() {
		decided := make(chan struct{})
		s.supervisor.drained(m.View().Token, decided)
		testwait.Receive(p.t, "the claim to decide what the sweep posted to it", decided)
	}
}

func (p *pacedLaunchRig) runsAfterTheRound(s *supervision) {
	p.t.Helper()
	testwait.Eventually(p.t, "the sweeps to replace the pod the retro waits on", func() bool {
		p.sweep(s)
		return p.replacements() == 1
	})
	p.nextPacedRead(p.dispatch.asked())
	launch := p.launch()
	worker, found, err := p.st.ReadClaim(p.ctx, launch.Claim)
	if err != nil || !found || worker.State != supervise.StateLaunching || worker.Locator == nil || launch.ProcessGeneration != worker.Generation {
		p.t.Fatalf("after its pod's round the retro's claim is %+v with launch %+v, found %t, %v; want its process running", worker, launch, found, err)
	}
}

func TestTheRetroOfAClosedIssueStartsOnceItsPodsRoundIsDone(t *testing.T) {
	t.Parallel()
	for name, root := range map[string]string{"a root": "", "a child": closedRetroRoot} {
		kinds := []closeKind{verifiedClose, listedClose, listedAlone}
		if root == "" {
			kinds = append(kinds, personsClose)
		}
		for _, kind := range kinds {
			t.Run(name+" "+string(kind), func(t *testing.T) {
				t.Parallel()
				p := newRetroRig(t, root)
				s := p.podLacksTheRole()
				p.anotherWorkerIsIdleInThePod()
				p.waitsForItsPodsRound()
				p.takeTheClose(kind)
				p.runTheClosesStops()
				p.runsAfterTheRound(s)
			})
		}
		t.Run(name+", asked for after the daemon came back", func(t *testing.T) {
			t.Parallel()
			p := newRetroRig(t, root)
			p.podLacksTheRole()
			p.waitsForItsPodsRound()
			p.takeTheClose(verifiedClose)
			p.runTheClosesStops()
			p.restartFrom()
			p.nextPacedRead(p.dispatch.asked())
			p.runsAfterTheRound(p.supervisionOf(p.sup))
		})
	}
}

func newTwoRetrosRig(t *testing.T, root string) *pacedLaunchRig {
	t.Helper()
	p := newRetroRig(t, root)
	take, err := p.st.ReserveTaskTake(p.ctx, p.issue, secondRetro, 5)
	if err != nil {
		t.Fatal(err)
	}
	if err := p.st.RecordTaskTake(p.ctx, take, secondRetroAttempt); err != nil {
		t.Fatal(err)
	}
	p.dispatch.change(func() {
		s := p.dispatch.snapshot
		slot, attempt := s.Tasks[0], s.Attempts[0]
		slot.ID, slot.Key, slot.Attempt, slot.Serves = secondRetro, secondRetro, secondRetroAttempt, new("default/check")
		attempt.ID, attempt.TaskKey, attempt.Definition.ID, attempt.Definition.BlockID = secondRetroAttempt, secondRetro, secondRetro, secondRetro
		s.Tasks, s.Attempts = append(s.Tasks, slot), append(s.Attempts, attempt)
	})
	return p
}

func (p *pacedLaunchRig) secondLaunch() store.SavedTaskLaunch {
	p.t.Helper()
	launch, found, err := p.st.LatestTaskLaunch(p.ctx, p.issue, secondRetro, secondRetroAttempt)
	if err != nil || !found {
		p.t.Fatalf("read the second retro's launch: found %t, %v", found, err)
	}
	return launch
}

// podsAreBuiltForTheirLaunch gives each pod the slots that the sandbox runtime gives it: the one of the launch that
// builds it, and the one of each retro whose launch is open then. The issue's first pod has the slot of held alone.
func (p *pacedLaunchRig) podsAreBuiltForTheirLaunch(held func(claim.Token) bool) {
	p.t.Helper()
	p.rt.ScriptIssuePod(p.issue, podWithoutTheRole)
	var mu sync.Mutex
	pod, built := podWithoutTheRole, 0
	enter := func(call string, script func(...fake.SpawnResult)) error {
		mu.Lock()
		defer mu.Unlock()
		calls := p.rt.CallsOf(call)
		token, generation := calls[len(calls)-1].Spec.Claim, calls[len(calls)-1].Spec.Generation
		if n := p.replacements(); n != built {
			retros, err := p.st.OpenRetroClaims(p.ctx, p.issue)
			if err != nil {
				return err
			}
			pod, built = fmt.Sprintf("pod-after-round-%d", n), n
			held = func(slot claim.Token) bool { return slot == token || slices.Contains(retros, slot) }
			p.rt.ScriptIssuePod(p.issue, pod)
		}
		pod, _ = p.rt.IssuePod(p.issue)
		process := podUpdateLocator(token, p.issue, pod)
		process.Incarnation, process.Sandbox.Generation = runtime.SandboxIncarnation(pod, generation), generation
		if held(token) {
			script(fake.SpawnResult{Locator: *process})
			return nil
		}
		p.rt.ScriptPodDrift(token, breaking("the pod was built without this role")...)
		return runtime.NoProcessStarted(&runtime.AwaitingPodRound{Pod: *process, Reason: "the pod was built without this role"})
	}
	p.rt.OnSpawn = func(context.Context) error { return enter("Spawn", p.rt.ScriptSpawn) }
	p.rt.OnResume = func(context.Context) error { return enter("Resume", p.rt.ScriptResume) }
}

type retiringLaunchDispatch struct {
	*pacedLaunchDispatch
	dispatch.RunReports
}

func (d retiringLaunchDispatch) RetireReportLaunch(_ context.Context, issue, attempt string, number uint64) (report.Retirement, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	for _, a := range d.of(issue).Attempts {
		for i := range a.Launches {
			if a.ID == attempt && a.Launches[i].Number == number {
				a.Launches[i].Retired = true
				return report.Retirement{}, nil
			}
		}
	}
	return report.Retirement{}, unknownLaunch
}

func (p *pacedLaunchRig) firstRetroIsAtWork() *supervision {
	p.t.Helper()
	launch := p.launch()
	worker, found, err := p.st.ReadClaim(p.ctx, launch.Claim)
	if err != nil || !found || worker.Locator == nil {
		p.t.Fatalf("the first retro's claim is %+v, found %t, %v; want its process in the issue's pod", worker, found, err)
	}
	worker.State, worker.Session, worker.SessionFile = supervise.StateIdle, runningRetroSession, "/sessions/retro.jsonl"
	if _, err := p.st.PutClaim(p.ctx, worker); err != nil {
		p.t.Fatal(err)
	}
	if _, err := p.st.Pool().Exec(p.ctx, `update task_agent_launches set session = $2, process_locator = (select locator from claims where token = $1)
		where claim_token = $1`, launch.Claim, runningRetroSession); err != nil {
		p.t.Fatal(err)
	}
	p.dispatch.change(func() { p.dispatch.snapshot.Attempts[0].Launches[0].Session = runningRetroSession })
	p.restartFrom(worker)
	return p.supervisionOf(p.sup)
}

func (p *pacedLaunchRig) bothRunAfterOneRound(s *supervision) {
	p.t.Helper()
	const pod = "pod-after-round-1"
	for _, launch := range []store.SavedTaskLaunch{p.launch(), p.secondLaunch()} {
		worker, found, err := p.st.ReadClaim(p.ctx, launch.Claim)
		if err != nil || !found || podOf(worker.Locator) != pod || !worker.ProcessEndedAt().IsZero() {
			p.t.Errorf("after the round the claim of %s is %+v, found %t, %v; want its process in the pod %s", launch.Task, worker, found, err, pod)
		}
	}
	for range 3 {
		p.sweep(s)
	}
	if n := p.replacements(); n != 1 {
		p.t.Errorf("the sweeps replaced the closed issue's pod %d times, want one round for both retros", n)
	}
}

func TestTwoRetrosOfAClosedIssueStartInThePodOfOneRound(t *testing.T) {
	t.Parallel()
	for name, root := range map[string]string{"a root": "", "a child": closedRetroRoot} {
		for _, kind := range []closeKind{verifiedClose, listedClose} {
			t.Run(name+" "+string(kind), func(t *testing.T) {
				t.Parallel()
				p := newTwoRetrosRig(t, root)
				p.podsAreBuiltForTheirLaunch(func(claim.Token) bool { return false })
				s := p.supervisionOf(p.sup)
				p.waitsForItsPodsRound()
				p.takeTheClose(kind)
				p.runTheClosesStops()
				for _, retro := range []claim.Token{p.launch().Claim, p.secondLaunch().Claim} {
					machine, held := p.sup.Machine(retro)
					if !held {
						t.Fatalf("the close let the machine of the waiting retro %s go", retro)
					}
					if pod, _ := machine.AwaitsPod(); podOf(pod) != podWithoutTheRole {
						t.Fatalf("the retro %s waits on %+v, want its issue's pod", retro, pod)
					}
				}
				testwait.Eventually(t, "the sweeps to replace the pod both retros wait on", func() bool {
					p.sweep(s)
					return p.replacements() == 1
				})
				p.nextPacedRead(p.dispatch.asked())
				p.bothRunAfterOneRound(s)
			})
		}
	}
}

func TestARetroAtWorkAndOneThatWaitsRunInThePodOfOneRound(t *testing.T) {
	t.Parallel()
	for name, root := range map[string]string{"a root": "", "a child": closedRetroRoot} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			p := newTwoRetrosRig(t, root)
			p.w.dispatch = retiringLaunchDispatch{pacedLaunchDispatch: p.dispatch}
			p.podsAreBuiltForTheirLaunch(func(slot claim.Token) bool { return slot == p.rt.CallsOf("Spawn")[0].Spec.Claim })
			read := intake.IssueHint{Issue: p.issue, Revision: pacedLaunchRevision, Event: 1, Kind: "task.readiness_changed"}
			p.w.taskIssues.offer(p.ctx, read, p.w.taskIssues.retryAfter(p.ctx, read))
			testwait.Receive(t, "the read to reach both launches", p.applied)
			s := p.firstRetroIsAtWork()
			p.nextPacedRead(p.dispatch.asked())
			p.takeTheClose(verifiedClose)
			p.runTheClosesStops()
			testwait.Eventually(t, "the round to replace the pod at its bound", func() bool {
				p.sweep(s)
				s.plan.clock.(*heldClock).advance(podUpdateGrace)
				return p.replacements() == 1
			})
			working, held := p.sup.Machine(p.launch().Claim)
			if !held {
				t.Fatal("the round let the machine of the retro at work go")
			}
			if err := working.Handle(p.ctx, supervise.RuntimeObservation{Observation: runtime.Observation{
				Locator: *working.Claim().Locator, Kind: runtime.Gone, At: s.plan.clock.Now(), Displaced: true,
			}}); err != nil {
				t.Fatal(err)
			}
			p.nextPacedRead(p.dispatch.asked())
			if resumed := p.rt.CallsOf("Resume"); len(resumed) != 1 || resumed[0].Spec.ResumeSessionID != runningRetroSession {
				t.Fatalf("the retro at work was resumed by %+v, want once in its session %s", resumed, runningRetroSession)
			}
			p.bothRunAfterOneRound(s)
		})
	}
}

type unreadClaim struct {
	supervise.Store
	of     atomic.Pointer[claim.Token]
	failed atomic.Int32
}

func (s *unreadClaim) ReadClaim(ctx context.Context, token claim.Token) (supervise.Claim, bool, error) {
	if of := s.of.Load(); of != nil && *of == token {
		s.failed.Add(1)
		return supervise.Claim{}, false, errors.New("the database did not answer the read of the claim")
	}
	return s.Store.ReadClaim(ctx, token)
}

func TestAWithdrawnRetroHoldsUpNoRoundOfThePodMadeAgain(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		root   string
		unread bool
	}{
		"a root":  {},
		"a child": {root: closedRetroRoot},
		"a root, and neither its close nor the next read of it can read the retro's over mark": {unread: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			p := newTwoRetrosRig(t, tc.root)
			claims := &unreadClaim{Store: p.st}
			p.sup.deps.Store = claims
			p.podsAreBuiltForTheirLaunch(func(claim.Token) bool { return false })
			s := p.supervisionOf(p.sup)
			p.waitsForItsPodsRound()
			p.takeTheClose(verifiedClose)
			p.runTheClosesStops()
			if tc.unread {
				claims.of.Store(new(p.launch().Claim))
				p.sup.takeOverMove(p.ctx, p.issue, true)
				testwait.Until(t, "the close's read of the retro's over mark to fail", func() (int32, bool) {
					failed := claims.failed.Load()
					return failed, failed == 1
				})
			}
			p.dispatch.change(func() { p.dispatch.snapshot.Attempts[0].Current = false })
			p.rt.ScriptIssuePod(p.issue, "pod-made-again")
			if tc.unread {
				p.nextReadFails()
				claims.of.Store(nil)
			}
			p.nextPacedRead(p.dispatch.asked())
			testwait.Eventually(t, "the sweeps to replace the pod the other retro waits on", func() bool {
				s.sweepOnce(p.ctx)
				return p.replacements() == 1
			})
			p.nextPacedRead(p.dispatch.asked())
			launch := p.secondLaunch()
			worker, found, err := p.st.ReadClaim(p.ctx, launch.Claim)
			if err != nil || !found || worker.Locator == nil || launch.ProcessGeneration != worker.Generation {
				t.Fatalf("after the round the other retro's claim is %+v with launch %+v, found %t, %v; want its process running", worker, launch, found, err)
			}
			if p.supervises() {
				t.Fatal("the supervisor still holds the machine of the withdrawn retro")
			}
		})
	}
}

func TestAWorkerThatIsNoRetroWaitsForNoRoundOnceItsIssueCloses(t *testing.T) {
	t.Parallel()
	p := newProducingLaunchRig(t)
	s := p.podLacksTheRole()
	p.waitsForItsPodsRound()
	p.takeTheClose(personsClose)
	p.runTheClosesStops()
	testwait.Until(t, "the supervisor to let the closed issue's worker go", func() (struct{}, bool) { return struct{}{}, !p.supervises() })
	p.sweep(s)
	p.sweep(s)
	if n := p.replacements(); n != 0 {
		t.Fatalf("the sweeps replaced the closed issue's pod %d times for a worker that starts no more, want never", n)
	}
}

func TestATaskRoundWaitReturnsItsPodReadError(t *testing.T) {
	t.Parallel()
	p := newProducingLaunchRig(t)
	p.podLacksTheRole()
	refuse := p.rt.OnSpawn
	readErr := errors.New("the pod read failed")
	p.rt.OnSpawn = func(ctx context.Context) error {
		return errors.Join(refuse(ctx), readErr)
	}
	if err := p.deliver(); !errors.Is(err, readErr) {
		t.Fatalf("a round wait with a pod read error returned %v, want the read error", err)
	}
}

func TestARetroThatWaitsForItsPodsRoundLetsItsMachineGoOnceItIsLost(t *testing.T) {
	t.Parallel()
	for name, root := range map[string]string{"a root": "", "a child": closedRetroRoot} {
		for how, lose := range map[string]func(*pacedLaunchRig) error{
			"its team closed its plan": func(p *pacedLaunchRig) error {
				p.dispatch.change(func() { closeTeamPlan(p.dispatch.snapshot) })
				return nil
			},
			"its attempt is no longer current": func(p *pacedLaunchRig) error {
				p.dispatch.change(func() { p.dispatch.snapshot.Attempts[0].Current = false })
				return nil
			},
			"Dispatch no longer has its issue": func(p *pacedLaunchRig) error {
				p.dispatch.change(func() { p.dispatch.unread = &dispatch.Error{Status: 404, Code: "ISSUE_NOT_FOUND"} })
				return nil
			},
			"the cleanup of its tree has begun": func(p *pacedLaunchRig) error { return p.beginTreeCleanup(false) },
		} {
			t.Run(name+", "+how, func(t *testing.T) {
				t.Parallel()
				p := newRetroRig(t, root)
				s := p.podLacksTheRole()
				p.waitsForItsPodsRound()
				p.takeTheClose(verifiedClose)
				p.runTheClosesStops()
				if !p.supervises() {
					t.Fatal("the close let the waiting retro's machine go")
				}
				if err := lose(p); err != nil {
					t.Fatal(err)
				}
				p.firePacedRead(p.dispatch.asked())
				testwait.Until(t, "the supervisor to let the lost retro's machine go", func() (struct{}, bool) { return struct{}{}, !p.supervises() })
				p.sweep(s)
				p.sweep(s)
				if n := p.replacements(); n != 0 || p.w.taskIssues.owesRetry() {
					t.Fatalf("after the retro was lost its pod was replaced %d times and a paced read is owed: %t; want neither", n, p.w.taskIssues.owesRetry())
				}
			})
		}
	}
}

func TestADispatchThatDoesNotAnswerEndsNoRetrosWait(t *testing.T) {
	t.Parallel()
	p := newRetroRig(t, "")
	s := p.podLacksTheRole()
	p.waitsForItsPodsRound()
	p.takeTheClose(verifiedClose)
	p.runTheClosesStops()
	p.dispatch.change(func() { p.dispatch.unread = errors.New("no answer") })
	p.nextReadFails()
	p.dispatch.change(func() { p.dispatch.unread = nil })
	p.runsAfterTheRound(s)
}

func (p *pacedLaunchRig) holdsTheOpening(of claim.Token) (release func()) {
	p.t.Helper()
	late := make(chan struct{})
	p.sup.beforeDecision = func(token claim.Token, ev supervise.Event) {
		if _, open := ev.(supervise.PodUpdateOpen); open && token == of {
			<-late
		}
	}
	return func() {
		close(late)
		p.decides(of)
	}
}

func (p *pacedLaunchRig) decides(token claim.Token) {
	p.t.Helper()
	decided := make(chan struct{})
	p.sup.drained(token, decided)
	testwait.Receive(p.t, "the claim to decide what was posted to it", decided)
}

func TestARetroThatTakesItsPodRoundsOpeningAfterTheRoundEndedLeavesThatRound(t *testing.T) {
	t.Parallel()
	p := newTwoRetrosRig(t, "")
	p.podsAreBuiltForTheirLaunch(func(claim.Token) bool { return false })
	s := p.supervisionOf(p.sup)
	p.waitsForItsPodsRound()
	p.takeTheClose(verifiedClose)
	p.runTheClosesStops()
	late, other := p.launch().Claim, p.secondLaunch().Claim
	release := p.holdsTheOpening(late)
	testwait.Eventually(t, "the round to replace the pod before one retro takes its opening", func() bool {
		s.sweepOnce(p.ctx)
		p.decides(other)
		s.plan.clock.(*heldClock).advance(podUpdateGrace)
		return p.replacements() == 1
	})
	p.rt.ScriptIssuePod(p.issue, "")
	release()
	for range 3 {
		p.sweep(s)
		s.plan.clock.(*heldClock).advance(podUpdateGrace)
	}
	m, held := p.sup.Machine(late)
	if !held {
		t.Fatalf("the round let the machine of the retro %s go before it took the round's opening", late)
	}
	if c := m.View().Claim; c.UpdateRound != "" {
		t.Fatalf("the retro %s took the opening of update round %q after the round ended, and records that round after three sweeps (state %s, waiting on %+v); want it out of the round, as the retro that took the opening in time is",
			late, c.UpdateRound, c.State, c.AwaitsPod)
	}
	p.nextPacedRead(p.dispatch.asked())
	p.bothRunAfterOneRound(s)
}

func (p *pacedLaunchRig) podsAreReplacedFromOutside() (replace func(pod string, withTheRole bool)) {
	p.t.Helper()
	var mu sync.Mutex
	pod, withRole := podWithoutTheRole, false
	p.rt.ScriptIssuePod(p.issue, pod)
	enter := func(call string, script func(...fake.SpawnResult)) error {
		mu.Lock()
		defer mu.Unlock()
		calls := p.rt.CallsOf(call)
		token, generation := calls[len(calls)-1].Spec.Claim, calls[len(calls)-1].Spec.Generation
		in, runs := pod, withRole
		if p.replacements() > 0 {
			in, runs = "pod-after-round-1", true
			p.rt.ScriptIssuePod(p.issue, in)
		}
		process := podUpdateLocator(token, p.issue, in)
		process.Incarnation, process.Sandbox.Generation = runtime.SandboxIncarnation(in, generation), generation
		if runs {
			p.rt.ScriptPodGone(token, false)
			script(fake.SpawnResult{Locator: *process})
			return nil
		}
		p.rt.ScriptPodDrift(token, breaking("the pod was built without this role")...)
		return runtime.NoProcessStarted(&runtime.AwaitingPodRound{Pod: *process, Reason: "the pod was built without this role"})
	}
	p.rt.OnSpawn = func(context.Context) error { return enter("Spawn", p.rt.ScriptSpawn) }
	p.rt.OnResume = func(context.Context) error { return enter("Resume", p.rt.ScriptResume) }
	return func(next string, withTheRole bool) {
		mu.Lock()
		defer mu.Unlock()
		pod, withRole = next, withTheRole
		p.rt.ScriptIssuePod(p.issue, next)
	}
}

func TestTwoRetrosThatWaitForAPodReplacedFromOutsideStartOnceOneOfThemIsLost(t *testing.T) {
	t.Parallel()
	p := newTwoRetrosRig(t, "")
	replace := p.podsAreReplacedFromOutside()
	s := p.supervisionOf(p.sup)
	p.waitsForItsPodsRound()
	p.takeTheClose(verifiedClose)
	p.runTheClosesStops()
	kept, lost := p.launch().Claim, p.secondLaunch().Claim
	replace("pod-from-outside", false)
	p.rt.ScriptPodGone(lost, true)
	p.dispatch.change(func() { p.dispatch.snapshot.Tasks[1].Cancelled = true })
	p.nextPacedRead(p.dispatch.asked())
	if k, l := p.awaitedPod(kept), p.awaitedPod(lost); k != "pod-from-outside" || l != podWithoutTheRole {
		t.Fatalf("premise: after the pod was replaced from outside, the retro still run waits on %q and the lost retro on %q; want %q and the old pod %q",
			k, l, "pod-from-outside", podWithoutTheRole)
	}
	for range 5 {
		p.sweep(s)
		s.plan.clock.(*heldClock).advance(podUpdateGrace)
	}
	if n := p.replacements(); n != 1 {
		t.Fatalf("five sweeps replaced the closed issue's pod %d times while one retro waits on the pod that replaced the old one from outside and the lost retro's wait names the old pod; want one round over the new pod",
			n)
	}
	p.nextPacedRead(p.dispatch.asked())
	if c, found, err := p.st.ReadClaim(p.ctx, kept); err != nil || !found || podOf(c.Locator) != "pod-after-round-1" {
		t.Fatalf("after the round over the pod from outside the retro's claim is %+v, found %t, %v; want its process in pod-after-round-1", c, found, err)
	}
}

// TestACancelledRetroInTheRoundOfAPodThatIsGoneHoldsNoOtherRetro cancels one of two retros that joined the update round of
// a pod which is then replaced from outside. No read starts the cancelled one again, so the sweep has to end its wait.
func TestACancelledRetroInTheRoundOfAPodThatIsGoneHoldsNoOtherRetro(t *testing.T) {
	t.Parallel()
	const outside, after = "pod-from-outside", "pod-after-round-1"
	p := newTwoRetrosRig(t, "")
	replace := p.podsAreReplacedFromOutside()
	s := p.supervisionOf(p.sup)
	p.sup.deps.TaskStartDue, p.w.life = p.w.taskStartDue, p.ctx
	p.waitsForItsPodsRound()
	p.takeTheClose(verifiedClose)
	p.runTheClosesStops()
	kept, lost, round := p.launch().Claim, p.secondLaunch().Claim, supervise.PodRound(podWithoutTheRole)
	for _, token := range []claim.Token{kept, lost} {
		m, held := p.sup.Machine(token)
		if !held {
			t.Fatalf("premise: the supervisor holds no machine of the waiting retro %s", token)
		}
		if err := m.Handle(p.ctx, supervise.PodUpdateOpen{Claim: token, Round: round, Reasons: "the pod was built without this role"}); err != nil {
			t.Fatal(err)
		}
	}
	replace(outside, false)
	p.rt.ScriptPodGone(lost, true)
	p.dispatch.change(func() { p.dispatch.snapshot.Tasks[1].Cancelled = true })
	p.nextPacedRead(p.dispatch.asked())
	if k, l := p.awaitedPod(kept), p.awaitedPod(lost); k != outside || l != podWithoutTheRole {
		t.Fatalf("premise: after the cancel the retro still to run waits on %q and the cancelled one on %q; want %q and %q", k, l, outside, podWithoutTheRole)
	}
	testwait.Eventually(t, "the retro still to run to start in the pod of a round over the pod from outside", func() bool {
		p.sweep(s)
		s.plan.clock.(*heldClock).advance(podUpdateGrace)
		select {
		case <-p.applied:
		default:
		}
		c, found, err := p.st.ReadClaim(p.ctx, kept)
		return err == nil && found && podOf(c.Locator) == after
	})
	for range 3 {
		p.sweep(s)
		s.plan.clock.(*heldClock).advance(podUpdateGrace)
	}
	if n := p.replacements(); n != 1 {
		t.Fatalf("the sweeps replaced the pod %d times, want one round over the pod from outside", n)
	}
}

func (p *pacedLaunchRig) awaitedPod(token claim.Token) string {
	m, held := p.sup.Machine(token)
	if !held {
		return "no machine"
	}
	pod, _ := m.AwaitsPod()
	return podOf(pod)
}

func (p *pacedLaunchRig) startIsHeldByItsPod() *supervise.Machine {
	p.t.Helper()
	p.sup.deps.TaskStartDue, p.w.life = p.w.taskStartDue, p.ctx
	read := intake.IssueHint{Issue: p.issue, Revision: pacedLaunchRevision, Event: 1, Kind: "task.readiness_changed"}
	p.w.taskIssues.offer(p.ctx, read, p.w.taskIssues.retryAfter(p.ctx, read))
	testwait.Receive(p.t, "the read to reach the launch", p.applied)
	m, held := p.sup.Machine(p.launch().Claim)
	if !held {
		p.t.Fatal("premise: the supervisor let the held start's machine go")
	}
	if pod, _ := m.AwaitsPod(); podOf(pod) != podWithoutTheRole {
		p.t.Fatalf("premise: the held start waits on %+v, want the issue's pod %s", pod, podWithoutTheRole)
	}
	return m
}

// TestAStartInTheRoundOfAPodThatIsGoneWaitsForTheNewPod replaces the pod from outside while the task's start is in the
// update round of that pod, and the new pod has no slot for the task either. The start meets the new pod at its next
// read, so the round of the new pod gives both workers of the issue their places.
func TestAStartInTheRoundOfAPodThatIsGoneWaitsForTheNewPod(t *testing.T) {
	t.Parallel()
	const outside = "pod-from-outside"
	p := newProducingLaunchRig(t)
	replace := p.podsAreReplacedFromOutside()
	s := p.supervisionOf(p.sup)
	m := p.startIsHeldByItsPod()
	round := supervise.PodRound(podWithoutTheRole)
	if err := m.Handle(p.ctx, supervise.PodUpdateOpen{Claim: m.View().Token, Round: round, Reasons: "the pod was built without this role"}); err != nil {
		t.Fatal(err)
	}
	replace(outside, false)
	architect := mustClaimToken(t, p.issue, claim.RoleArchitect)
	if _, err := p.st.OpenTreeLifecycle(p.ctx, p.project, p.issue, treelifecycle.AuthorityWorkflow); err != nil {
		t.Fatal(err)
	}
	other, _, err := createPinnedForTest(t, p.sup, p.ctx, supervise.Claim{Token: architect, Project: p.project, Issue: p.issue, Tree: p.issue,
		Role: claim.RoleArchitect, State: supervise.StateQueued})
	if err != nil {
		t.Fatal(err)
	}
	if err := other.Handle(p.ctx, supervise.RequestSpawn{Claim: architect}); !errors.Is(err, runtime.ErrAwaitingPodRound) {
		t.Fatalf("premise: the architect's start answered %v, want it to wait for its pod's round", err)
	}
	if pod, _ := other.AwaitsPod(); podOf(pod) != outside {
		t.Fatalf("premise: the architect's start waits on %+v, want the new pod %s", pod, outside)
	}
	p.nextPacedRead(p.dispatch.asked())
	if pod, _ := m.AwaitsPod(); m.View().Claim.UpdateRound != round || podOf(pod) != outside {
		t.Fatalf("after its next read the task's start is in round %q and waits on %+v; want it in round %q still, and its start on the issue's live pod %s",
			m.View().Claim.UpdateRound, pod, round, outside)
	}
	const after = "pod-after-round-1"
	testwait.Eventually(t, "both workers of the issue to start in the pod of one round", func() bool {
		p.sweep(s)
		s.plan.clock.(*heldClock).advance(podUpdateGrace)
		select {
		case <-p.applied:
		default:
		}
		return podOf(m.Claim().Locator) == after && podOf(other.Claim().Locator) == after
	})
	for range 3 {
		p.sweep(s)
		s.plan.clock.(*heldClock).advance(podUpdateGrace)
	}
	if n := p.replacements(); n != 1 {
		t.Fatalf("the sweeps replaced the pod %d times, want one round for both workers", n)
	}
}

func TestATaskStartHeldForAPodThatIsReplacedFromOutsideWithNoRoundStartsInTheNewPod(t *testing.T) {
	t.Parallel()
	p := newProducingLaunchRig(t)
	replace := p.podsAreReplacedFromOutside()
	s := p.supervisionOf(p.sup)
	worker := p.startIsHeldByItsPod().View().Token
	replace("pod-from-outside", true)
	p.rt.ScriptPodGone(worker, true)
	p.sweep(s)
	testwait.Receive(t, "the walk to have the held start read again", p.applied)
	if c, found, err := p.st.ReadClaim(p.ctx, worker); err != nil || !found || podOf(c.Locator) != "pod-from-outside" {
		t.Fatalf("after its pod was replaced from outside with no round open, the held start's claim is %+v, found %t, %v; want its process in the new pod", c, found, err)
	}
}

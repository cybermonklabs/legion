package daemon

import (
	"context"
	"errors"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const podWithoutTheRole = "pod-without-the-role"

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
		return &runtime.AwaitingPodRound{Pod: *podUpdateLocator(token, p.issue, podWithoutTheRole), Reason: "the pod was built without this role"}
	}
	return p.supervisionOf(p.sup)
}

func (p *pacedLaunchRig) supervisionOf(sup *supervisor) *supervision {
	clock := &heldClock{at: podUpdateStart}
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

func (p *pacedLaunchRig) runsAfterTheRound(s *supervision) {
	p.t.Helper()
	testwait.Eventually(p.t, "the sweeps to replace the pod the retro waits on", func() bool {
		s.sweepOnce(p.ctx)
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
				p := newRetroRig(t)
				if root != "" {
					p.asChildOf(root)
				}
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
			p := newRetroRig(t)
			if root != "" {
				p.asChildOf(root)
			}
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

func TestAWorkerThatIsNoRetroWaitsForNoRoundOnceItsIssueCloses(t *testing.T) {
	t.Parallel()
	p := newProducingLaunchRig(t)
	s := p.podLacksTheRole()
	p.waitsForItsPodsRound()
	p.takeTheClose(personsClose)
	p.runTheClosesStops()
	testwait.Until(t, "the supervisor to let the closed issue's worker go", func() (struct{}, bool) { return struct{}{}, !p.supervises() })
	s.sweepOnce(p.ctx)
	s.sweepOnce(p.ctx)
	if n := p.replacements(); n != 0 {
		t.Fatalf("the sweeps replaced the closed issue's pod %d times for a worker that starts no more, want never", n)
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
				p := newRetroRig(t)
				if root != "" {
					p.asChildOf(root)
				}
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
				s.sweepOnce(p.ctx)
				s.sweepOnce(p.ctx)
				if n := p.replacements(); n != 0 || p.w.taskIssues.owesRetry() {
					t.Fatalf("after the retro was lost its pod was replaced %d times and a paced read is owed: %t; want neither", n, p.w.taskIssues.owesRetry())
				}
			})
		}
	}
}

func TestADispatchThatDoesNotAnswerEndsNoRetrosWait(t *testing.T) {
	t.Parallel()
	p := newRetroRig(t)
	s := p.podLacksTheRole()
	p.waitsForItsPodsRound()
	p.takeTheClose(verifiedClose)
	p.runTheClosesStops()
	p.dispatch.change(func() { p.dispatch.unread = errors.New("no answer") })
	p.nextReadFails()
	p.dispatch.change(func() { p.dispatch.unread = nil })
	p.runsAfterTheRound(s)
}

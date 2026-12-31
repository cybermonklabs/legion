package daemon

import (
	"context"
	"fmt"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestForcedLateOpeningOfARound(t *testing.T) {
	t.Parallel()
	t.Run("the fake runtime still names the replaced pod", func(t *testing.T) { t.Parallel(); forcedLateOpening(t, false) })
	t.Run("the replaced pod is gone as in a cluster", func(t *testing.T) { t.Parallel(); forcedLateOpening(t, true) })
	t.Run("the only worker of its issue, whose round then runs", func(t *testing.T) { t.Parallel(); forcedOnlyWorker(t, false) })
	t.Run("the only worker of its issue, whose pod goes from outside", func(t *testing.T) { t.Parallel(); forcedOnlyWorker(t, true) })
	t.Run("two that wait, and the late one starts first", forcedLateOneStartsFirst)
}

func (p *pacedLaunchRig) tells(name, when string, token claim.Token) supervise.Claim {
	p.t.Helper()
	m, held := p.sup.Machine(token)
	if !held {
		p.t.Fatalf("FORCED %s, %s: the supervisor let the machine go", name, when)
	}
	c := m.View().Claim
	awaited, _ := m.AwaitsPod()
	live, isRead := p.rt.IssuePod(p.issue)
	p.t.Logf("FORCED %s, %s: state=%s round=%q pod=%q awaits=%q live=%q/%t spawns=%d replaced=%d", name, when, c.State, c.UpdateRound,
		podOf(c.Locator), podOf(awaited), live, isRead, len(p.rt.CallsOf("Spawn")), p.replacements())
	return c
}

func (p *pacedLaunchRig) takes(token claim.Token) {
	p.t.Helper()
	decided := make(chan struct{})
	p.sup.drained(token, decided)
	testwait.Receive(p.t, "the claim to decide", decided)
}

func (p *pacedLaunchRig) holdsTheOpening(of claim.Token) (release func()) {
	late := make(chan struct{})
	p.sup.beforeDecision = func(token claim.Token, ev supervise.Event) {
		if _, open := ev.(supervise.PodUpdateOpen); open && token == of {
			<-late
		}
	}
	return func() { close(late); p.takes(of) }
}

func forcedOnlyWorker(t *testing.T, outside bool) {
	name := fmt.Sprintf("only worker outside=%t", outside)
	p := newRetroRig(t, "")
	s := p.podLacksTheRole()
	p.waitsForItsPodsRound()
	p.takeTheClose(verifiedClose)
	p.runTheClosesStops()
	worker := p.launch().Claim
	release := p.holdsTheOpening(worker)
	for range 5 {
		s.sweepOnce(p.ctx)
		s.plan.clock.(*heldClock).advance(podUpdateGrace)
	}
	p.tells(name, "five sweeps with the opening held", worker)
	if n := p.replacements(); n != 0 {
		t.Fatalf("the pod was replaced %d times before its only worker took the opening of the round, want never", n)
	}
	if outside {
		p.rt.OnSpawn = func(context.Context) error { return nil }
		p.rt.ScriptIssuePod(p.issue, "")
		release()
		p.tells(name, "the pod gone from outside, then the opening taken", worker)
	} else {
		release()
		p.tells(name, "the opening taken", worker)
		testwait.Eventually(t, "the sweeps to replace the pod", func() bool {
			p.sweep(s)
			return p.replacements() == 1
		})
		p.rt.ScriptIssuePod(p.issue, "")
		p.tells(name, "the pod replaced", worker)
	}
	p.nextPacedRead(p.dispatch.asked())
	if c := p.tells(name, "the first paced read", worker); c.State != supervise.StateLaunching || c.Locator == nil {
		t.Fatalf("the only worker of its issue did not start at the first paced read: %+v", c)
	}
	for range 3 {
		p.sweep(s)
		s.plan.clock.(*heldClock).advance(podUpdateGrace)
	}
	p.tells(name, "three sweeps after the start", worker)
}

func forcedLateOneStartsFirst(t *testing.T) {
	t.Parallel()
	const name = "two that wait"
	p := newTwoRetrosRig(t, "")
	p.podsAreBuiltForTheirLaunch(func(claim.Token) bool { return false })
	s := p.supervisionOf(p.sup)
	p.waitsForItsPodsRound()
	p.takeTheClose(verifiedClose)
	p.runTheClosesStops()
	late, other := p.launch().Claim, p.secondLaunch().Claim
	release := p.holdsTheOpening(late)
	testwait.Eventually(t, "the sweeps to replace the pod", func() bool {
		s.sweepOnce(p.ctx)
		p.takes(other)
		s.plan.clock.(*heldClock).advance(podUpdateGrace)
		return p.replacements() == 1
	})
	p.rt.ScriptIssuePod(p.issue, "")
	release()
	for range 5 {
		p.sweep(s)
		s.plan.clock.(*heldClock).advance(podUpdateGrace)
	}
	p.tells(name, "the pod gone, the late opening taken, five sweeps", late)
	before := len(p.rt.CallsOf("Spawn"))
	p.nextPacedRead(p.dispatch.asked())
	c := p.tells(name, "the first paced read", late)
	spawned := p.rt.CallsOf("Spawn")[before:]
	if len(spawned) == 0 || spawned[0].Spec.Claim != late || c.State != supervise.StateLaunching || podOf(c.Locator) != "pod-after-round-1" {
		t.Fatalf("the late claim did not start first at the first paced read: %+v after %d starts", c, len(spawned))
	}
	t.Logf("FORCED %s: the late claim was start 1 of %d of that read, before any worker had built the new pod", name, len(spawned))
}

func forcedLateOpening(t *testing.T, gone bool) {
	p := newTwoRetrosRig(t, "")
	p.w.dispatch = retiringLaunchDispatch{pacedLaunchDispatch: p.dispatch}
	p.podsAreBuiltForTheirLaunch(func(slot claim.Token) bool { return slot == p.rt.CallsOf("Spawn")[0].Spec.Claim })
	read := intake.IssueHint{Issue: p.issue, Revision: pacedLaunchRevision, Event: 1, Kind: "task.readiness_changed"}
	p.w.taskIssues.offer(p.ctx, read, p.w.taskIssues.retryAfter(p.ctx, read))
	testwait.Receive(t, "the read to reach both launches", p.applied)
	s := p.firstRetroIsAtWork()
	p.nextPacedRead(p.dispatch.asked())
	p.takeTheClose(verifiedClose)
	p.runTheClosesStops()
	first, second := p.launch().Claim, p.secondLaunch().Claim
	say := func(when string) {
		for name, token := range map[string]claim.Token{"at work": first, "waiting": second} {
			m, held := p.sup.Machine(token)
			if !held {
				t.Logf("FORCED %s: %s: no machine", when, name)
				continue
			}
			c := m.View().Claim
			awaited, _ := m.AwaitsPod()
			live, isRead := p.rt.IssuePod(p.issue)
			t.Logf("FORCED gone=%t %s: %s: state=%s round=%q left=%q pod=%q ended=%t awaits=%q live=%q/%t spawns=%d resumes=%d replaced=%d", gone, when, name, c.State, c.UpdateRound, c.UpdateLeftRound,
				podOf(c.Locator), !c.ProcessEndedAt().IsZero(), podOf(awaited), live, isRead, len(p.rt.CallsOf("Spawn")), len(p.rt.CallsOf("Resume")), p.replacements())
		}
	}
	taken := func(token claim.Token) {
		decided := make(chan struct{})
		p.sup.drained(token, decided)
		testwait.Receive(t, "the claim to decide", decided)
	}
	late := make(chan struct{})
	p.sup.beforeDecision = func(token claim.Token, ev supervise.Event) {
		if _, open := ev.(supervise.PodUpdateOpen); open && token == second {
			<-late
		}
	}
	say("before the round")
	testwait.Eventually(t, "the round to replace the pod at its bound", func() bool {
		s.sweepOnce(p.ctx)
		taken(first)
		s.plan.clock.(*heldClock).advance(podUpdateGrace)
		return p.replacements() == 1
	})
	if gone {
		p.rt.ScriptIssuePod(p.issue, "")
	}
	say("replaced, the opening still held")
	close(late)
	taken(second)
	say("the late opening taken")
	for i := range 5 {
		p.sweep(s)
		s.plan.clock.(*heldClock).advance(podUpdateGrace)
		if i == 4 {
			say("five more sweeps")
		}
	}
	working, held := p.sup.Machine(first)
	if !held {
		t.Fatal("the round let the machine of the retro at work go")
	}
	if err := working.Handle(p.ctx, supervise.RuntimeObservation{Observation: runtime.Observation{
		Locator: *working.Claim().Locator, Kind: runtime.Gone, At: s.plan.clock.Now(), Displaced: true,
	}}); err != nil {
		t.Fatal(err)
	}
	for i := range 4 {
		p.nextPacedRead(p.dispatch.asked())
		say(fmt.Sprintf("paced read %d", i+1))
		if m, held := p.sup.Machine(second); held && podOf(m.View().Claim.Locator) != "" {
			break
		}
		p.sweep(s)
	}
	for range 3 {
		p.sweep(s)
		s.plan.clock.(*heldClock).advance(podUpdateGrace)
	}
	say("three sweeps after the start")
	p.bothRunAfterOneRound(s)
	rebooted := p.supervisionOf(p.sup)
	for range 3 {
		p.sweep(rebooted)
		rebooted.plan.clock.(*heldClock).advance(podUpdateGrace)
	}
	say("three sweeps of a supervision that remembers no ended round")
	stored := func(token claim.Token) supervise.Claim {
		c, found, err := p.st.ReadClaim(p.ctx, token)
		if err != nil || !found {
			t.Fatalf("read the claim: %t, %v", found, err)
		}
		c.State, c.Session, c.SessionFile = supervise.StateIdle, "ses-"+string(token), "/sessions/x.jsonl"
		if _, err := p.st.PutClaim(p.ctx, c); err != nil {
			t.Fatal(err)
		}
		return c
	}
	p.restartFrom(stored(first), stored(second))
	say("both idle after a restart of the daemon")
	again := p.supervisionOf(p.sup)
	for range 3 {
		p.sweep(again)
		again.plan.clock.(*heldClock).advance(podUpdateGrace)
	}
	say("three sweeps after the restart")
}

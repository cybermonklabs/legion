package daemon

import (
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
}

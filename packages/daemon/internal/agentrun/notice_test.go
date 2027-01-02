package agentrun_test

import (
	"os"
	"path/filepath"
	"slices"
	"syscall"
	"testing"

	acp "github.com/coder/acp-go-sdk"
	"github.com/google/uuid"
	"github.com/sjawhar/envoy/legionacp"
	"github.com/sjawhar/legion/daemon/internal/agentrun/journal"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// TestAnEnvoyNoticeCutOffBeforeItsTurnStartsGetsOneTurnWhenItComesAgain kills envoy-agent and the runner while
// envoy-agent's offer of a notice waits at the runner's socket, and starts both again.
func TestAnEnvoyNoticeCutOffBeforeItsTurnStartsGetsOneTurnWhenItComesAgain(t *testing.T) {
	t.Parallel()
	r := newNoticeRig(t, false)
	r.proxy.holdNextNotice()
	event := r.send("Look at the build.")
	notice := r.proxy.heldNotice(noticeStartBound)
	if notice != event {
		t.Fatalf("envoy-agent offered the runner notice %q, want %q, the event the listener stored", notice, event)
	}
	seq := r.delivered()
	if m := r.message(notice); len(m.Sent) > 0 || m.State != journal.MessageUnknown {
		t.Fatalf("the journal holds notice %s as %+v while its offer waits at the socket, want nothing", notice, m)
	}
	if r.confirmed(seq) {
		t.Errorf("notice %s was confirmed to the broker before the journal began a turn for it", notice)
	}
	r.crash()
	r.startRunner()
	r.startAgent()
	if r.settled(notice, seq) {
		t.Errorf("the broker had notice %s confirmed while the journal held no proof of it", notice)
	}
	if turns := r.turnsOf(notice); len(turns) != 1 {
		t.Errorf("notice %s has %d turns in the journal after it came again, want 1: %v", notice, len(turns), turns)
	}
	if !r.confirmed(seq) {
		t.Errorf("notice %s is not confirmed to the broker after its turn", notice)
	}
}

// TestAnEnvoyNoticeCutOffAfterItsTurnStartedKeepsThatTurnWhenItComesAgain kills envoy-agent and the runner after the
// journal proved a notice in its turn and before envoy-agent heard of that proof, and starts both again.
func TestAnEnvoyNoticeCutOffAfterItsTurnStartedKeepsThatTurnWhenItComesAgain(t *testing.T) {
	t.Parallel()
	r := newNoticeRig(t, false)
	r.proxy.holdFromSaved()
	notice := r.send("Look at the tests.")
	if !r.proxy.holdsSaved(noticeSettleBound) {
		t.Fatalf("the runner never told envoy-agent that it saved notice %s", notice)
	}
	seq := r.delivered()
	var first []noticeTurn
	if !testwait.Holds(noticeSettleBound, noticePoll, func() bool {
		first = r.turnsOf(notice)
		ended := false
		if len(first) == 1 {
			r.journal(func(j *journal.Journal) { _, ended = j.End(first[0].Turn) })
		}
		return ended && r.message(notice).State == journal.MessageStarted
	}) {
		t.Fatalf("the journal holds no ended turn that proves notice %s: %v", notice, first)
	}
	if r.confirmed(seq) {
		t.Errorf("notice %s was confirmed to the broker before envoy-agent heard that the runner saved it", notice)
	}
	r.crash()
	r.startRunner()
	r.startAgent()
	if r.settled(notice, seq) {
		t.Errorf("the broker had notice %s confirmed while the journal held no proof of it", notice)
	}
	if turns := r.turnsOf(notice); len(turns) != 1 || turns[0] != first[0] {
		t.Errorf("notice %s has the turns %v after it came again, want only %v", notice, turns, first)
	}
	if m := r.message(notice); m.Turn != first[0].Turn {
		t.Errorf("the journal names turn %q for notice %s after it came again, want %s", m.Turn, notice, first[0].Turn)
	}
	if !r.confirmed(seq) {
		t.Errorf("notice %s is not confirmed to the broker after it came again", notice)
	}
}

// TestAnEnvoyNoticeToABusyRunnerGoesIntoTheRunningTurn sends a notice while the turn of another one runs.
func TestAnEnvoyNoticeToABusyRunnerGoesIntoTheRunningTurn(t *testing.T) {
	t.Parallel()
	r := newNoticeRig(t, false)
	running := r.holding()
	second := r.send("Look at the logs too.")
	if _, answered := r.proxy.answerTo(second, noticeSettleBound, func(noticeAnswer) bool { return true }); !answered {
		t.Fatalf("the runner did not answer envoy-agent's offer of notice %s", second)
	}
	seq := r.delivered()
	if r.settled(second, seq) {
		t.Errorf("the broker had notice %s confirmed while the journal held no proof of it", second)
	}
	if turns := r.turnsOf(second); len(turns) != 0 {
		t.Errorf("notice %s began the turns %v while turn %s ran, want none", second, turns, running.Turn)
	}
	if m := r.message(second); m.Turn != running.Turn || m.State != journal.MessageStarted {
		t.Errorf("the journal holds notice %s in turn %q as %q, want it proven in the running turn %s", second, m.Turn, m.State, running.Turn)
	}
	var open journal.Turn
	var isOpen bool
	r.journal(func(j *journal.Journal) { open, isOpen = j.OpenTurn() })
	if !isOpen || open.ID != running.Turn {
		t.Errorf("the open turn is %q (open %t), want %s still running", open.ID, isOpen, running.Turn)
	}
	if all := r.started(); len(all) != 1 {
		t.Errorf("the runner began %d turns, want only %s: %v", len(all), running.Turn, all)
	}
}

// TestAnEnvoyNoticeHeldBackByAStopBeginsNoTurnWhenItComesAgain sends a notice into a running turn that a person then
// stops, before the program shows the notice, and starts envoy-agent again so that the broker hands it over again.
func TestAnEnvoyNoticeHeldBackByAStopBeginsNoTurnWhenItComesAgain(t *testing.T) {
	t.Parallel()
	r := newNoticeRig(t, true)
	running := r.holding()
	second := r.send("Look at the logs too.")
	if _, taken := r.proxy.answerTo(second, noticeSettleBound, func(a noticeAnswer) bool { return a.outcome == legionacp.OutcomeInjected }); !taken {
		t.Fatalf("the runner did not take notice %s into the running turn: %v", second, r.proxy.answersOf(second))
	}
	seq := r.delivered()
	if m := r.message(second); m.Turn != running.Turn {
		t.Fatalf("the journal holds notice %s in turn %q, want the running turn %s", second, m.Turn, running.Turn)
	}
	r.stopTurn(running.Turn)
	if !r.proxy.stateOf(second, legionacp.MessageDropped, noticeSettleBound) {
		t.Fatalf("the runner did not let go of notice %s after the stop of turn %s", second, running.Turn)
	}
	before := len(r.proxy.answersOf(second))
	r.agent.kill()
	r.proxy.cut()
	r.startAgent()
	held := false
	testwait.Holds(noticeSettleBound, noticePoll, func() bool {
		for _, answer := range r.proxy.answersOf(second)[before:] {
			held = held || answer.reason == legionacp.ReasonStopped
		}
		return held || len(r.turnsOf(second)) > 0
	})
	testwait.Holds(noticeQuiet, noticePoll, func() bool { return len(r.turnsOf(second)) > 0 })
	if turns := r.turnsOf(second); len(turns) != 0 {
		t.Errorf("notice %s began the turns %v after a person stopped turn %s, which it had gone into, want none", second, turns, running.Turn)
	}
	if !held {
		t.Errorf("the runner did not hold notice %s back when it came again: %v", second, r.proxy.answersOf(second)[before:])
	}
	if m := r.message(second); m.State == journal.MessageStarted {
		t.Errorf("the journal proves notice %s in turn %q after the stop, want no proof", second, m.Turn)
	}
	if r.confirmed(seq) {
		t.Errorf("notice %s was confirmed to the broker after the stop held it back", second)
	}
	if all := r.started(); len(all) != 1 {
		t.Errorf("the runner began %d turns, want only the stopped turn %s: %v", len(all), running.Turn, all)
	}
}

// TestAnEnvoyNoticeAfterAStoppedTurnBeginsATurnOfItsOwn has a person stop the running turn of one notice, and once
// the journal ends that turn, sends the same session a new notice.
func TestAnEnvoyNoticeAfterAStoppedTurnBeginsATurnOfItsOwn(t *testing.T) {
	t.Parallel()
	r := newNoticeRig(t, false)
	stopped := r.holding()
	r.stopTurn(stopped.Turn)
	if !testwait.Holds(noticeSettleBound, noticePoll, func() bool {
		ended := false
		r.journal(func(j *journal.Journal) { _, ended = j.End(stopped.Turn) })
		return ended
	}) {
		t.Fatalf("the journal holds no end of turn %s within %s of the stop", stopped.Turn, noticeSettleBound)
	}
	r.proxy.holdNextNotice()
	event := r.send("Look at the build again.")
	notice := r.proxy.heldNotice(noticeStartBound)
	if notice != event {
		t.Fatalf("envoy-agent offered the runner notice %q after the stop, want %q, the event the listener stored", notice, event)
	}
	seq := r.delivered()
	if m := r.message(notice); len(m.Sent) > 0 || m.State != journal.MessageUnknown {
		t.Fatalf("the journal holds notice %s as %+v while its offer waits at the socket, want nothing", notice, m)
	}
	if r.confirmed(seq) {
		t.Errorf("notice %s was confirmed to the broker while its offer still waited at the socket", notice)
	}
	r.proxy.letGo()
	if r.settled(notice, seq) {
		t.Errorf("the broker had notice %s confirmed while the journal held no proof of it", notice)
	}
	turns := r.turnsOf(notice)
	if len(turns) != 1 || turns[0].Turn == stopped.Turn {
		t.Fatalf("notice %s has the turns %v after a person stopped turn %s, want one turn of its own", notice, turns, stopped.Turn)
	}
	if m := r.message(notice); m.Turn != turns[0].Turn || m.State != journal.MessageStarted {
		t.Errorf("the journal holds notice %s in turn %q as %q, want it proven in its own turn %s", notice, m.Turn, m.State, turns[0].Turn)
	}
	if !r.confirmed(seq) {
		t.Errorf("notice %s is not confirmed to the broker after its turn %s began", notice, turns[0].Turn)
	}
	answer, answered := r.proxy.answerTo(notice, noticeSettleBound, func(a noticeAnswer) bool { return a.method == acp.AgentMethodSessionPrompt })
	if !answered || answer.failed {
		t.Errorf("the runner answered the prompt of notice %s with %v (answered %t), want the end of its turn", notice, answer, answered)
	}
	if all := r.started(); len(all) != 2 {
		t.Errorf("the runner began %d turns, want the stopped turn %s and turn %s of notice %s: %v", len(all), stopped.Turn, turns[0].Turn, notice, all)
	}
}

// TestAnEnvoyNoticeReachingARunnerThatIsEndingWaitsForTheNextRun hands a runner that a stop is ending, in a newer
// run's place, a notice that envoy-agent had fetched before the stop, and then starts the newer run.
func TestAnEnvoyNoticeReachingARunnerThatIsEndingWaitsForTheNextRun(t *testing.T) {
	t.Parallel()
	r := newNoticeRig(t, false)
	r.proxy.holdNextNotice()
	event := r.send("Look at the build.")
	notice := r.proxy.heldNotice(noticeStartBound)
	if notice != event {
		t.Fatalf("envoy-agent offered the runner notice %q, want %q, the event the listener stored", notice, event)
	}
	seq := r.delivered()
	hold := filepath.Join(r.dir, noticeHoldEndFile)
	if err := os.WriteFile(hold, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := r.runner.cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	if !testwait.Holds(noticeStartBound, noticePoll, func() bool {
		_, err := os.Stat(filepath.Join(r.dir, noticeEndingFile))
		return err == nil
	}) {
		t.Fatalf("the runner of run g1 did not begin to end its program within %s of the stop", noticeStartBound)
	}
	r.proxy.letGo()
	if _, answered := r.proxy.answerTo(notice, noticeSettleBound, func(noticeAnswer) bool { return true }); !answered {
		t.Fatalf("the ending runner did not answer envoy-agent's offer of notice %s", notice)
	}
	testwait.Holds(noticeQuiet, noticePoll, func() bool { return len(r.turnsOf(notice)) > 0 })
	if turns := r.turnsOf(notice); len(turns) > 0 {
		t.Errorf("run g1 began the turns %v for notice %s after it began to end, want none", turns, notice)
	}
	if err := os.Remove(hold); err != nil {
		t.Fatal(err)
	}
	if !r.runner.ended(noticeStartBound) {
		t.Fatalf("the runner of run g1 did not end within %s", noticeStartBound)
	}
	r.agent.kill()
	r.proxy.cut()
	r.startRunner()
	r.startAgent()
	if r.settled(notice, seq) {
		t.Errorf("the broker had notice %s confirmed while the journal held no proof of it", notice)
	}
	if turns := r.turnsOf(notice); len(turns) != 1 || turns[0].Run != "g2" {
		t.Errorf("notice %s has the turns %v, want one turn of run g2", notice, turns)
	}
	if !r.confirmed(seq) {
		t.Errorf("notice %s is not confirmed to the broker after the turn of run g2", notice)
	}
}

// TestAnEnvoyRoleNoticeBeginsNoTurnOnASessionThatLostTheRole has envoy-agent fetch a notice to its session's role and
// offer it to the runner, and hands the role to a second session, with an envoy-agent and a runner of its own, while
// that offer waits at the first runner's socket.
func TestAnEnvoyRoleNoticeBeginsNoTurnOnASessionThatLostTheRole(t *testing.T) {
	t.Parallel()
	const role = "infra-lead"
	r := newRoleNoticeRig(t, role)
	first := r.send("Say that you are here.")
	if !testwait.Holds(noticeSettleBound, noticePoll, func() bool { return len(r.turnsOf(first)) == 1 }) {
		t.Fatalf("notice %s has the turns %v, want one", first, r.turnsOf(first))
	}
	if !testwait.Holds(noticeStartBound, noticePoll, func() bool { return r.holder(role) == r.session }) {
		t.Fatalf("the role %s has the holder %q, want the session %s within %s of its first turn", role, r.holder(role), r.session, noticeStartBound)
	}
	next := r.neighbour("next-")
	text := "Review change " + uuid.NewString() + "."
	r.proxy.holdNextNotice()
	event := r.publish(role, text)
	notice := r.proxy.heldNotice(noticeStartBound)
	if notice == "" {
		t.Fatalf("envoy-agent offered the runner no notice of event %s to role %s within %s", event, role, noticeStartBound)
	}
	seq := r.delivered()
	r.claim(next.session, role)
	if holder := r.holder(role); holder != next.session {
		t.Fatalf("the role %s has the holder %q after the claim, want %s", role, holder, next.session)
	}
	r.proxy.letGo()
	if _, answered := r.proxy.answerTo(notice, noticeSettleBound, func(noticeAnswer) bool { return true }); !answered {
		t.Fatalf("the runner did not answer envoy-agent's offer of notice %s", notice)
	}
	var got []noticeCarried
	testwait.Holds(noticeHandOverBound, noticePoll, func() bool {
		got = next.carried(text)
		return slices.ContainsFunc(got, func(c noticeCarried) bool { return c.proven && len(c.turns) > 0 })
	})
	testwait.Holds(noticeQuiet, noticePoll, func() bool { return len(r.turnsOf(notice)) > 0 })
	if turns := r.turnsOf(notice); len(turns) > 0 {
		t.Errorf("the session %s began the turns %v for notice %s of role %s after %s took the role, want none", r.session, turns, notice, role, next.session)
	}
	if m := r.message(notice); m.State == journal.MessageStarted {
		t.Errorf("the journal proves notice %s in turn %q of the session that lost role %s, want no proof", notice, m.Turn, role)
	}
	for _, c := range r.carried(text) {
		if c.notice != notice && (len(c.turns) > 0 || c.proven) {
			t.Errorf("the session %s that lost role %s took event %s again as notice %s: %v", r.session, role, event, c.notice, c)
		}
	}
	testwait.Holds(noticeQuiet, noticePoll, func() bool { confirmed, _ := r.ackState(seq); return confirmed })
	confirmed, state := r.ackState(seq)
	copies := next.copiesOf(text, seq)
	if taken := r.message(notice); confirmed && taken.State == journal.MessageStarted {
		t.Errorf("the session %s that lost role %s confirmed notice %s to the broker as taken in its turn %q (%s; stream copies for %s: %v)", r.session, role, notice, taken.Turn, state, next.session, copies)
	}
	if confirmed && len(copies) == 0 {
		t.Errorf("the session %s that lost role %s confirmed notice %s to the broker (%s), and the stream holds no copy of event %s for %s", r.session, role, notice, state, event, next.session)
	}
	got = next.carried(text)
	if len(got) != 1 || len(got[0].turns) != 1 || !got[0].proven {
		t.Errorf("the new holder %s of role %s has %v for event %s within %s, want one notice proven in one turn (stream copies %v)", next.session, role, got, event, noticeHandOverBound, copies)
	}
}

func (r *noticeRig) holding() noticeTurn {
	r.t.Helper()
	first := r.send("HOLD: work until a person stops you.")
	var turns []noticeTurn
	if !testwait.Holds(noticeSettleBound, noticePoll, func() bool {
		turns = r.turnsOf(first)
		return len(turns) == 1 && r.message(first).State == journal.MessageStarted
	}) {
		r.t.Fatalf("notice %s has the turns %v, want one that proves it", first, turns)
	}
	seq := r.delivered()
	if !testwait.Holds(noticeSettleBound, noticePoll, func() bool { return r.confirmed(seq) }) {
		r.t.Fatalf("notice %s is not confirmed to the broker after its turn began", first)
	}
	return turns[0]
}

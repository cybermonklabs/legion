//go:build natslive

package nativeclient_test

import (
	"crypto/sha256"
	"encoding/hex"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/nativeclient"
)

// go-v-report-before-replacement on real NATS, with the scripted stand-in of the catch-up service
// built on the contracts and the scripted host (session_standin_script_live_test.go), which records
// each gap report with its reload hints, in the log of events the stand-in writes its requests to,
// before it answers. Each case reads that log: the host's record of the report comes before the
// registration that acknowledges the challenge's binding, and no registration replaces the state
// before it. Case 5's run over a missing head, which each host answers new, has no report.

const (
	// reportHostAnswer is the sessions' SessionConfig.HostAnswer.
	reportHostAnswer = 30 * time.Second
	// heldIssue and pendingIssue are issue subjects: the host holds a follow of the first, and the
	// library a pending follow of the second.
	heldIssue    = "notifications.dispatch.issue.INFRA.INFRA-12.>"
	pendingIssue = "notifications.dispatch.issue.INFRA.INFRA-34.>"
)

// heldIssueHints are the reload hints of the follows of heldIssue alone.
var heldIssueHints = []nativeclient.IssueState{{Kind: "issue", Project: "INFRA", Key: "INFRA-12"}}

// reportRig is the live rig with the scripted stand-in and host, a wire tap on the connections of
// each session it starts, and the pair of the position it wrote, the registration at sequence 7
// under the current ENVOY_NOTIFICATIONS identity.
type reportRig struct {
	*liveRig
	s      *scriptedCatchup
	h      *scriptedHost
	events *recorded[string]
	tap    *wireTap
	pair   native.ContextRetirementPair
}

// newReportRig is a reportRig whose context has a position when positioned, and whose stand-in also
// answers for others.
func newReportRig(t *testing.T, positioned bool, others ...string) *reportRig {
	t.Helper()
	r := newLiveRig(t, false)
	events := &recorded[string]{}
	x := &reportRig{liveRig: r, s: startScriptedCatchup(t, r, events, others...), h: newScriptedHost(events), events: events, tap: newWireTap()}
	if positioned {
		r.registration = 7
		r.positionAt()
		x.pair = native.ContextRetirementPair{Seq: 7, Stream: r.writer.RegistrationStream()}
	}
	return x
}

// start starts a session of the rig's context with the scripted host, holding follows topics.
func (x *reportRig) start(t *testing.T, name string, configure func(*nativeclient.SessionConfig), topics ...string) *nativeclient.Session {
	t.Helper()
	return x.startWith(x.cluster.URLs(), "nativeclient-"+name+"-"+t.Name(), func(cfg *nativeclient.SessionConfig) {
		cfg.Host, cfg.Topics, cfg.HostAnswer = x.h, topics, reportHostAnswer
		x.tap.on(cfg)
		if configure != nil {
			configure(cfg)
		}
	})
}

// unregisteredWhileTheHostWaits waits until session s has taken the host's first answer to its
// report, wait (x.h.outcomes), and fails t at once when the session's wire, flushed, then carries a
// registration of the context that acknowledges a binding: one the session sent before its host's
// report succeeded. The wait moves no clock, so the report is not given again meanwhile; it also
// ends on such a registration, which a session that takes wait as success sends where it takes it.
func (x *reportRig) unregisteredWhileTheHostWaits(t *testing.T, s *nativeclient.Session) {
	t.Helper()
	x.view(s, "the host's wait taken, or a registration acknowledging a binding", func(v nativeclient.ContextView) bool {
		return v.HostWaiting || len(acknowledgingRegistrations(t, x.tap, x.ctx)) > 0
	})
	x.flushed(s)
	if regs := acknowledgingRegistrations(t, x.tap, x.ctx); len(regs) != 0 {
		t.Fatalf("the session sent the registration %+v before its host answered its report applied; its first answer was wait", regs)
	}
}

// unpositioned fails t unless g, a context_unknown report, names no position: no gap marker's
// mailbox or sequence, and no retirement.
func unpositioned(t *testing.T, g nativeclient.Gap) {
	t.Helper()
	if g.MailboxSubject != "" || g.MailboxSeq != 0 || g.RetirementSeq != 0 || g.RetirementStream != "" {
		t.Fatalf("the context_unknown report %+v names a position", g)
	}
}

// connect answers the session's next tail check registered at the rig's pair, and waits until its
// connect read has ended.
func (x *reportRig) connect(t *testing.T, s *nativeclient.Session) {
	t.Helper()
	x.s.tailRegistered(t, x.s.next(t, listenerwire.CatchupVerbTail), x.pair, 0, time.Time{})
	x.awaitView(s, "the connect read", func(v nativeclient.ContextView) bool { return v.Held != "" && !v.Reading })
}

// stateOf is a head state the stand-in's challenges bind: the SHA-256 of text.
func stateOf(text string) string {
	sum := sha256.Sum256([]byte(text))
	return hex.EncodeToString(sum[:])
}

// reportedOnce fails t unless the host recorded exactly one report, under binding b's record key,
// of kind, naming the context, with hints, and recorded it before registration change went.
func (x *reportRig) reportedOnce(t *testing.T, b native.ContextBinding, kind string, hints []nativeclient.IssueState, change string) nativeclient.Gap {
	t.Helper()
	gaps := x.h.gaps()
	key := recordKeyOf(t, b)
	if len(gaps) != 1 || gaps[0].Kind != kind || gaps[0].Context != x.ctx || gaps[0].RecordKey != key || !reflect.DeepEqual(gaps[0].ReloadableIssueState, hints) {
		t.Fatalf("the host recorded %+v, want one %s report of %s under %s with hints %+v", gaps, kind, x.ctx, key, hints)
	}
	before(t, x.events, "report "+key+" applied", registerEvent(change, true))
	return gaps[0]
}

// acknowledgesLive fails t unless req acknowledges b as the challenge carried it, under a change id
// none of earlier is.
func acknowledgesLive(t *testing.T, req listenerwire.CatchupRegisterRequest, b native.ContextBinding, earlier ...string) {
	t.Helper()
	if req.Acknowledges == nil || !reflect.DeepEqual(*req.Acknowledges, b) || slices.Contains(earlier, req.Change) {
		t.Fatalf("the registration %+v, want one acknowledging %+v under a change id none of %q", req, b, earlier)
	}
}

// reportsAndRegistrations is each report and registration among events, in order.
func reportsAndRegistrations(events []string) []string {
	return slices.DeleteFunc(events, func(e string) bool { return !strings.HasPrefix(e, "report ") && !strings.HasPrefix(e, "register") })
}

// takeOf takes the first call of verb of context cid the test has not taken yet, and is nil when
// the stand-in holds none.
func (s *scriptedCatchup) takeOf(cid string, verb listenerwire.CatchupVerb) *scriptedCall {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, c := range s.calls.all() {
		if c.ctx == cid && c.verb == verb && !s.taken[c] {
			s.taken[c] = true
			return c
		}
	}
	return nil
}

// sentOfVerbs is how many requests of each of verbs, of context ctx, tap's wire carried from the
// session.
func sentOfVerbs(t *testing.T, tap *wireTap, ctx string, verbs ...listenerwire.CatchupVerb) map[listenerwire.CatchupVerb]int {
	t.Helper()
	all := tap.carried.all()
	sent := map[listenerwire.CatchupVerb]int{}
	for _, verb := range verbs {
		sent[verb] = len(sentOn(all, serviceSubject(t, verb, ctx)))
	}
	return sent
}

// go-v-report-before-replacement, case 1: the host holds an applied follow of one issue subject and
// the library a pending follow of another, which catch-up refuses; the tail check that follows
// answers a retired challenge, and in a second run an unknown challenge over a head that carries
// lost. The host answers the report wait first: until it answers applied, the session's wire
// carries no registration that acknowledges a binding. The host gets one report, context_retired
// from the retirement's pair or context_unknown with no position, naming the context, keyed by the
// binding's record key, with the reload hints of the held follow alone, recorded before the
// registration that acknowledges the binding as the challenge carried it, under a new change id
// with the held follow; then the pending follow goes again and is applied. Catches: a library that
// registers before its host's report succeeds, in the step that gives the report or on its wait;
// one that computes the hints from the pending follow or gives an empty list because no
// registration is in force; one that names a position on the context_unknown report; and one that
// acknowledges another binding.
func TestGoVReportBeforeReplacementCase1ATailChallengeIsReportedBeforeTheAcknowledgedRegistration(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		reason, refusal, state, kind string
	}{
		{native.ContextChallengeRetired, native.ContextRefusalRetired, stateOf("a retirement"), nativeclient.GapContextRetired},
		{native.ContextChallengeUnknown, native.ContextRefusalUnknown, stateOf("a head that carries lost"), nativeclient.GapContextUnknown},
	} {
		t.Run(tc.reason, func(t *testing.T) {
			t.Parallel()
			x := newReportRig(t, true)
			x.h.outcomes = []string{string(nativeclient.HostWait)}
			s := x.start(t, "s", nil, heldIssue)
			x.connect(t, s)
			done := topicCall(func() error { return s.Follow(testwait.Context(t), x.ctx, []string{pendingIssue}) })
			follow := x.s.next(t, listenerwire.CatchupVerbFollow)
			change := follow.change(t)
			x.s.refuse(t, follow, tc.refusal, 0)
			retirement := native.ContextRetirementPair{Seq: 31, Stream: x.pair.Stream}
			b := liveBinding(t, x.liveRig, x.ctx, tc.reason, tc.state, retirement, time.Now())
			x.s.tailChallenge(t, x.s.next(t, listenerwire.CatchupVerbTail), b, time.Time{})
			x.unregisteredWhileTheHostWaits(t, s)
			reg := x.s.next(t, listenerwire.CatchupVerbRegister)
			req := reg.register(t)
			acknowledgesLive(t, req, b, change)
			acknowledgedAnew(t, x.tap, x.ctx)
			if !slices.Equal(req.Topics, []string{heldIssue}) {
				t.Fatalf("the registration names topics %q, want the held follow alone", req.Topics)
			}
			g := x.reportedOnce(t, b, tc.kind, heldIssueHints, req.Change)
			if tc.kind == nativeclient.GapContextRetired && (g.RetirementSeq != retirement.Seq || g.RetirementStream != retirement.Stream) {
				t.Fatalf("the report %+v, want the retirement's pair %+v", g, retirement)
			}
			if tc.kind == nativeclient.GapContextUnknown {
				unpositioned(t, g)
			}
			x.s.registered(t, reg, req.Change, x.pair, 0, time.Time{})
			again := x.s.next(t, listenerwire.CatchupVerbFollow)
			if again.change(t) != change {
				t.Fatalf("the follow went again under change %s, want %s", again.change(t), change)
			}
			x.s.commit(t, again, 40, x.pair)
			if err := x.topicDone("the follow", done); err != nil {
				t.Fatalf("Follow: %v", err)
			}
			if v := x.awaitView(s, "the follow applied", func(v nativeclient.ContextView) bool { return len(v.Topics) == 2 }); !slices.Equal(v.Topics, []string{heldIssue, pendingIssue}) {
				t.Fatalf("the session holds follows %q, want the held and the applied follow", v.Topics)
			}
		})
	}
}

// go-v-report-before-replacement, case 2: a first registration, sent without acknowledges, meets an
// unknown challenge at its step 2, as when a loss mark lands on the head between its first request
// and its step 2; the tail check's challenge of the same state, read later, adds nothing. The
// library reports, and only then sends the registration acknowledging the binding under a new
// change id. The host answers the report wait first, and the tail check is answered only then, so
// the session holds the step-2 challenge when the tail's comes. Catches: a library that commits or
// sends a registration without acknowledges over a challenge, and one that reports one state twice.
func TestGoVReportBeforeReplacementCase2AStepTwoChallengeIsReportedBeforeTheRegistrationAgain(t *testing.T) {
	t.Parallel()
	x := newReportRig(t, false)
	x.h.outcomes = []string{string(nativeclient.HostWait)}
	s := x.start(t, "s", nil, heldIssue)
	first := x.s.next(t, listenerwire.CatchupVerbRegister)
	if req := first.register(t); req.Acknowledges != nil {
		t.Fatalf("the first registration %+v acknowledges a binding", req)
	}
	tail := x.s.next(t, listenerwire.CatchupVerbTail)
	lost := stateOf("a head that carries lost")
	b := liveBinding(t, x.liveRig, x.ctx, native.ContextChallengeUnknown, lost, native.ContextRetirementPair{}, time.Now())
	x.s.challenge(t, first, b, time.Time{})
	x.unregisteredWhileTheHostWaits(t, s)
	x.s.tailChallenge(t, tail, liveBinding(t, x.liveRig, x.ctx, native.ContextChallengeUnknown, lost, native.ContextRetirementPair{}, time.Now().Add(time.Second)), time.Time{})
	reg := x.s.next(t, listenerwire.CatchupVerbRegister)
	req := reg.register(t)
	acknowledgesLive(t, req, b, first.register(t).Change)
	x.reportedOnce(t, b, nativeclient.GapContextUnknown, heldIssueHints, req.Change)
	x.s.registered(t, reg, req.Change, native.ContextRetirementPair{Seq: 12, Stream: x.writer.RegistrationStream()}, 0, time.Time{})
	x.awaitView(s, "the registration in force", func(v nativeclient.ContextView) bool { return v.Registered && v.RegistrationSeq == 12 })
}

// go-v-report-before-replacement, case 3: the context's first registration meets a challenge at its
// step 2, so a change id is already drawn when the challenge comes; the host answers the report
// wait, then an error, then nothing within HostAnswer, then applied. The library sends no
// registration acknowledging a binding before applied, which the session's flushed wire shows while
// the host holds the third report, gives the report again after each other answer, sends the
// acknowledged registration under a change id other than the first registration's, and its retry
// after a lost answer keeps that new change id. The tail check, answered only once the session
// holds the challenge, binds the same state and adds nothing. Catches: a library that takes wait as
// success or waits for ever on a host that does not answer, one that keeps the old change id, and
// one that takes a new one for the retry.
func TestGoVReportBeforeReplacementCase3NoRegistrationBeforeAppliedAndTheRetryKeepsItsChange(t *testing.T) {
	t.Parallel()
	x := newReportRig(t, false)
	x.h.outcomes = []string{string(nativeclient.HostWait), scriptError, scriptSilent}
	s := x.start(t, "s", nil, heldIssue)
	first := x.s.next(t, listenerwire.CatchupVerbRegister)
	tail := x.s.next(t, listenerwire.CatchupVerbTail)
	started := len(x.events.all())
	lost := stateOf("a head that carries lost")
	b := liveBinding(t, x.liveRig, x.ctx, native.ContextChallengeUnknown, lost, native.ContextRetirementPair{}, time.Now())
	x.s.challenge(t, first, b, time.Time{})
	key := recordKeyOf(t, b)
	given := []string{"report " + key + " wait", "report " + key + " error", "report " + key + " silent"}
	// The third report waits for HostAnswer on the session's clock, which only the test moves.
	x.until("the report given with no answer, or a registration acknowledging a binding", func() bool {
		return slices.Contains(x.events.all(), given[2]) || len(acknowledgingRegistrations(t, x.tap, x.ctx)) > 0
	})
	x.flushed(s)
	if regs := acknowledgingRegistrations(t, x.tap, x.ctx); len(regs) != 0 {
		t.Fatalf("the session sent the registration %+v before its host answered its report applied", regs)
	}
	if got := reportsAndRegistrations(x.events.all()[started:]); !slices.Equal(got, given) {
		t.Fatalf("before the host's applied the reports and registrations went as %q, want %q", got, given)
	}
	x.s.tailChallenge(t, tail, liveBinding(t, x.liveRig, x.ctx, native.ContextChallengeUnknown, lost, native.ContextRetirementPair{}, time.Now().Add(time.Second)), time.Time{})
	x.clock.Advance(reportHostAnswer)
	reg := x.s.next(t, listenerwire.CatchupVerbRegister)
	req := reg.register(t)
	acknowledgesLive(t, req, b, first.register(t).Change)
	acknowledgedAnew(t, x.tap, x.ctx)
	want := append(slices.Clone(given), "report "+key+" applied", registerEvent(req.Change, true))
	if got := reportsAndRegistrations(x.events.all()[started:]); !slices.Equal(got, want) {
		t.Fatalf("the reports and registrations went as %q, want %q", got, want)
	}
	reg.lose()
	x.clock.Advance(sessionPeriods.CatchupAnswer)
	retry := x.s.next(t, listenerwire.CatchupVerbRegister)
	if again := retry.register(t); again.Change != req.Change || again.RequestID == req.RequestID || !reflect.DeepEqual(again.Acknowledges, req.Acknowledges) {
		t.Fatalf("the retry went as %+v after %+v, want the same change and binding under a new request id", again, req)
	}
	x.s.registered(t, retry, req.Change, native.ContextRetirementPair{Seq: 12, Stream: x.writer.RegistrationStream()}, 0, time.Time{})
	x.awaitView(s, "the registration in force", func(v nativeclient.ContextView) bool { return v.Registered })
}

// go-v-report-before-replacement, case 4: the library stops and starts again before the report,
// after the host answers success, and after the acknowledged registration commits but before its
// answer; catch-up challenges the started session with the same binding where the state stands.
// After each start the state is replaced once; the report the host already holds is answered
// already_applied; before each acknowledged registration the host holds the report under the key of
// the binding it acknowledges; and the copy stored meanwhile reaches the host only after the
// replacement. Catches: a library that keeps a record of its reports and skips one after a restart,
// and one that hands the host a copy of a state no registration replaced.
func TestGoVReportBeforeReplacementCase4ARestartReportsAgainAndReplacesOnce(t *testing.T) {
	t.Parallel()
	for _, when := range []string{"before the report", "after the host's success", "after the commit"} {
		t.Run(when, func(t *testing.T) {
			t.Parallel()
			x := newReportRig(t, true)
			if when == "before the report" {
				x.h.outcomes = []string{scriptSilent}
			}
			stored := x.store(1)
			b := liveBinding(t, x.liveRig, x.ctx, native.ContextChallengeUnknown, stateOf("a head that carries lost"), native.ContextRetirementPair{}, time.Now())
			key := recordKeyOf(t, b)
			first := x.start(t, "first", nil, heldIssue)
			x.s.tailChallenge(t, x.s.next(t, listenerwire.CatchupVerbTail), b, time.Time{})
			var held *scriptedCall
			if when == "before the report" {
				x.until("the report with the host", func() bool { return slices.Contains(x.events.all(), "report "+key+" silent") })
			} else {
				held = x.s.next(t, listenerwire.CatchupVerbRegister)
			}
			if err := first.Close(); err != nil {
				t.Fatal(err)
			}
			if held != nil {
				held.lose()
			}
			started := len(x.events.all())
			replacements := func() []string {
				return slices.DeleteFunc(x.events.all()[started:], func(e string) bool { return !strings.HasPrefix(e, "register") })
			}
			second := x.start(t, "second", nil, heldIssue)
			tail := x.s.next(t, listenerwire.CatchupVerbTail)
			if when == "after the commit" {
				x.s.tailRegistered(t, tail, x.pair, 0, time.Time{})
				x.awaitView(second, "the copy handled", func(v nativeclient.ContextView) bool { return v.MailboxSeq >= stored })
				if regs := slices.DeleteFunc(x.events.all(), func(e string) bool { return !strings.HasPrefix(e, "register") }); len(regs) != 1 || len(replacements()) != 0 {
					t.Fatalf("the sessions registered %q, want the one acknowledged registration that committed before the start", regs)
				}
				return
			}
			x.s.tailChallenge(t, tail, b, time.Time{})
			reg := x.s.next(t, listenerwire.CatchupVerbRegister)
			req := reg.register(t)
			acknowledgesLive(t, req, b)
			outcome := "applied"
			if when == "after the host's success" {
				outcome = "already_applied"
			}
			before(t, x.events, "report "+key+" "+outcome, registerEvent(req.Change, true))
			x.s.registered(t, reg, req.Change, x.pair, 0, time.Time{})
			// The session took its first tail answer as a challenge, so it holds no mailbox identity
			// yet: the admission sends the connect tail check its read waits for.
			x.s.tailRegistered(t, x.s.next(t, listenerwire.CatchupVerbTail), x.pair, 0, time.Time{})
			x.awaitView(second, "the copy handled, or the state replaced again", func(v nativeclient.ContextView) bool {
				return v.MailboxSeq >= stored || len(replacements()) > 1
			})
			if regs := replacements(); !slices.Equal(regs, []string{registerEvent(req.Change, true)}) {
				t.Fatalf("after the start the session registered %q, want the state replaced once, by %q", regs, registerEvent(req.Change, true))
			}
			before(t, x.events, registerEvent(req.Change, true), "copy "+native.FormatSequence(stored))
			if n := len(slices.DeleteFunc(x.events.all(), func(e string) bool { return !strings.HasPrefix(e, "copy ") })); n != 1 {
				t.Fatalf("the host was shown %d copies, want the one stored", n)
			}
		})
	}
}

// go-v-report-before-replacement, case 5: while the library holds a challenge, another instance of
// the session registers the context first, so the stand-in refuses the library's acknowledged
// registration registration_moved, with a retry interval of 0, as catch-up refuses one that meets a
// registered context. The library sends no retry of that registration: the tail check goes at once,
// its registered answer is taken as the context's registration in force, and the refused follow goes
// again against it under its own change id. In the first run the challenge is of a retirement, and
// the report given before that registration stays the only one. In the second the head is missing,
// and two instances run, each with a host of its own that answers new: the stand-in commits the
// other's registration, at a new pair, while the library holds its challenge, and the library's host
// is asked once and given no report. In the third the head changes instead, so the acknowledged
// registration meets a challenge with another binding: the library reports again and acknowledges
// the new binding under another change id. Catches: in the first two runs a library that takes
// registration_moved as a wait or sends the same registration again, and one that reports on
// registered; in the second also one that asks its host again over the state it answered new; and in
// the third one that acknowledges a binding it did not report.
func TestGoVReportBeforeReplacementCase5AnotherInstanceOrAnotherBinding(t *testing.T) {
	t.Parallel()
	const missingHead = "registered elsewhere over a missing head"
	for _, run := range []string{"registered elsewhere", missingHead, "another binding"} {
		t.Run(run, func(t *testing.T) {
			t.Parallel()
			x := newReportRig(t, true)
			x.h.outcomes = []string{string(nativeclient.HostWait)}
			s := x.start(t, "s", nil, heldIssue)
			x.connect(t, s)
			refusal, inForce, seen := native.ContextRefusalRetired, x.pair, time.Time{}
			b := liveBinding(t, x.liveRig, x.ctx, native.ContextChallengeRetired, stateOf("a retirement"), native.ContextRetirementPair{Seq: 31, Stream: x.pair.Stream}, time.Now())
			registeredElsewhere := func() {}
			if run == missingHead {
				refusal, inForce.Seq, seen = native.ContextRefusalUnknown, 40, time.Now().Add(-5*time.Hour).UTC()
				b = liveBinding(t, x.liveRig, x.ctx, native.ContextChallengeUnknown, emptyState, native.ContextRetirementPair{}, time.Now())
				otherHost := newScriptedHost(x.events)
				for _, h := range []*scriptedHost{x.h, otherHost} {
					h.mintedFor(seen.Add(2*time.Hour), seen.Add(3*time.Hour))
				}
				other := x.start(t, "other", func(cfg *nativeclient.SessionConfig) {
					cfg.Host = otherHost
					newWireTap().on(cfg)
				}, heldIssue)
				x.s.tailChallenge(t, x.s.next(t, listenerwire.CatchupVerbTail), b, seen)
				// The stand-in takes one registration at a time: while the test holds the other
				// instance's, the library's waits behind it.
				otherReg := x.s.next(t, listenerwire.CatchupVerbRegister)
				registeredElsewhere = func() {
					req := otherReg.register(t)
					x.s.registered(t, otherReg, req.Change, inForce, 0, time.Time{})
					x.s.tailRegistered(t, x.s.next(t, listenerwire.CatchupVerbTail), inForce, 0, time.Time{})
					x.awaitView(other, "the other instance's registration in force", func(v nativeclient.ContextView) bool {
						return v.Registered && v.RegistrationSeq == inForce.Seq
					})
					newContextAcknowledged(t, otherHost, req, []native.ContextBinding{b}, seen)
					// The instances share the rig's clock, where a timer the other one arms would
					// read as the library's retry after registration_moved.
					if err := other.Close(); err != nil {
						t.Fatal(err)
					}
				}
			}
			done := topicCall(func() error { return s.Follow(testwait.Context(t), x.ctx, []string{pendingIssue}) })
			follow := x.s.next(t, listenerwire.CatchupVerbFollow)
			change := follow.change(t)
			x.s.refuse(t, follow, refusal, 0)
			x.s.tailChallenge(t, x.s.next(t, listenerwire.CatchupVerbTail), b, seen)
			registeredElsewhere()
			reg := x.s.next(t, listenerwire.CatchupVerbRegister)
			req := reg.register(t)
			acknowledgesLive(t, req, b, change)
			if run != "another binding" {
				armed := x.clock.Armed()
				retry := x.clock.Now().Add(sessionPeriods.Heartbeat)
				x.s.refuse(t, reg, native.ContextRefusalRegistrationMoved, 0)
				x.until("the tail check after registration_moved, or the registration's retry armed", func() bool {
					return x.s.untaken(listenerwire.CatchupVerbTail) > 0 || slices.ContainsFunc(x.clock.Armed(), func(at time.Time) bool {
						return !slices.ContainsFunc(armed, at.Equal) && !at.Before(retry)
					})
				})
				if x.s.untaken(listenerwire.CatchupVerbTail) == 0 {
					t.Fatalf("after registration_moved the session armed a retry at %v and sent no tail check, want the tail check at once and no retry of change %s", x.clock.Armed(), req.Change)
				}
				x.s.tailRegistered(t, x.s.next(t, listenerwire.CatchupVerbTail), inForce, 0, time.Time{})
				// A session that registers again sends its follow only once that registration is
				// answered.
				var again *scriptedCall
				x.until("the follow sent again, or another registration", func() bool {
					again = x.s.takeOf(x.ctx, listenerwire.CatchupVerbFollow)
					return again != nil || x.s.untaken(listenerwire.CatchupVerbRegister) > 0
				})
				if again == nil {
					t.Fatalf("after registration_moved of change %s the session registered again, its host asked %+v and given %+v, want the tail check's registered answer taken as the registration in force", req.Change, x.h.questionsAsked(), x.h.gaps())
				}
				if again.change(t) != change {
					t.Fatalf("the follow went again under change %s, want %s", again.change(t), change)
				}
				x.s.commit(t, again, 41, inForce)
				if err := x.topicDone("the follow", done); err != nil {
					t.Fatalf("Follow: %v", err)
				}
				// The session admits a registration only once its host has answered every report it
				// was given, so a report on the registered answer is recorded by then.
				x.awaitView(s, "the registration in force", func(v nativeclient.ContextView) bool {
					return v.Registered && v.RegistrationSeq == inForce.Seq
				})
				if n := x.s.untaken(listenerwire.CatchupVerbRegister); n != 0 {
					t.Fatalf("the session sent %d more registrations after registration_moved of change %s, want none", n, req.Change)
				}
				if run == missingHead {
					newContextAcknowledged(t, x.h, req, []native.ContextBinding{b}, seen)
					return
				}
				x.reportedOnce(t, b, nativeclient.GapContextRetired, heldIssueHints, req.Change)
				return
			}
			b2 := liveBinding(t, x.liveRig, x.ctx, native.ContextChallengeUnknown, stateOf("a head that carries lost"), native.ContextRetirementPair{}, time.Now())
			x.s.challenge(t, reg, b2, time.Time{})
			reg2 := x.s.next(t, listenerwire.CatchupVerbRegister)
			req2 := reg2.register(t)
			acknowledgesLive(t, req2, b2, change, req.Change)
			before(t, x.events, "report "+recordKeyOf(t, b2)+" applied", registerEvent(req2.Change, true))
			x.s.registered(t, reg2, req2.Change, x.pair, 0, time.Time{})
		})
	}
}

// go-v-report-before-replacement, case 6: the tail check's challenge carries its binding with the
// members in reverse order; the report's record key is that of the binding's canonical encoding, as
// GapChallengeRecordKey gives it, and the registration acknowledges the binding as decoded. Catches:
// a library that computes the record key from the bytes as they arrived.
func TestGoVReportBeforeReplacementCase6TheRecordKeyIsTheCanonicalBindings(t *testing.T) {
	t.Parallel()
	x := newReportRig(t, true)
	s := x.start(t, "s", nil, heldIssue)
	b := liveBinding(t, x.liveRig, x.ctx, native.ContextChallengeRetired, stateOf("a retirement"), native.ContextRetirementPair{Seq: 31, Stream: x.pair.Stream}, time.Now())
	canonical, err := native.EncodeContextBinding(b)
	if err != nil {
		t.Fatal(err)
	}
	tail := x.s.next(t, listenerwire.CatchupVerbTail)
	id := tail.tailID(t)
	tail.answer([]byte(`{"request_id":"` + id + `","challenge":{"v":1,"change":"` + id + `","challenge":` + string(reversedMembers(t, canonical)) + `}}`))
	reg := x.s.next(t, listenerwire.CatchupVerbRegister)
	req := reg.register(t)
	acknowledgesLive(t, req, b)
	x.reportedOnce(t, b, nativeclient.GapContextRetired, heldIssueHints, req.Change)
	x.s.registered(t, reg, req.Change, x.pair, 0, time.Time{})
	x.awaitView(s, "the registration in force", func(v nativeclient.ContextView) bool { return v.Registered })
}

// go-v-report-before-replacement, case 7: a follow and an unfollow, each refused unknown over a
// registration that resolves unknown, and a scope change's own retirement of the old context refused
// unknown, each lead to the tail check, its challenge, one report, the acknowledged registration and
// the change sent again, so the retirement ends the old context retired; a follow refused
// unavailable is asked again under its change id with no report. Once each change ends, the host
// holds one report for each unknown refusal so far, under the key of that refusal's challenge. In a
// second run the session-end operation's retirement is refused unknown, and the library sends no
// registration and no second retirement. Catches: a library that ends a refused change or
// retirement without sending it again, one that reports a refusal twice, one that reports on
// unavailable, and one that recovers at the session's end.
func TestGoVReportBeforeReplacementCase7ARefusedChangeOrRetirementRecovers(t *testing.T) {
	t.Parallel()
	t.Run("running", func(t *testing.T) {
		t.Parallel()
		moved := contextOf(t, "DOCS")
		x := newReportRig(t, true, moved)
		s := x.start(t, "s", nil, heldIssue)
		x.connect(t, s)
		unresolved := stateOf("a registration that resolves unknown")
		var keys []string
		onePerRefusal := func(after string) {
			t.Helper()
			var got []string
			for _, g := range x.h.gaps() {
				got = append(got, g.RecordKey)
			}
			if !slices.Equal(got, keys) {
				t.Fatalf("after %s the host recorded reports under %q, want one under each unknown refusal's challenge %q", after, got, keys)
			}
		}
		recovers := func(c *scriptedCall, verb listenerwire.CatchupVerb) {
			t.Helper()
			change := c.change(t)
			x.s.refuse(t, c, native.ContextRefusalUnknown, 0)
			b := liveBinding(t, x.liveRig, c.ctx, native.ContextChallengeUnknown, unresolved, native.ContextRetirementPair{}, time.Now())
			keys = append(keys, recordKeyOf(t, b))
			x.s.tailChallenge(t, x.s.nextOf(t, c.ctx, listenerwire.CatchupVerbTail), b, time.Time{})
			reg := x.s.nextOf(t, c.ctx, listenerwire.CatchupVerbRegister)
			req := reg.register(t)
			acknowledgesLive(t, req, b, change)
			before(t, x.events, "report "+recordKeyOf(t, b)+" applied", registerEvent(req.Change, true))
			x.s.registered(t, reg, req.Change, x.pair, 0, time.Time{})
			// The step that takes the registration sends the change again; a library that ends the
			// change there instead drops the context, as a retirement's final answer does.
			var again *scriptedCall
			x.until("the "+string(verb)+" sent again, or the context dropped", func() bool {
				if again == nil {
					again = x.s.takeOf(c.ctx, verb)
				}
				_, held := x.views(s)[c.ctx]
				return again != nil || !held
			})
			if again == nil {
				t.Fatalf("the session dropped context %s with no %s again under change %s", c.ctx, verb, change)
			}
			if again.change(t) != change {
				t.Fatalf("the %s went again under change %s, want %s", verb, again.change(t), change)
			}
			x.s.commit(t, again, 50, x.pair)
		}
		done := topicCall(func() error { return s.Follow(testwait.Context(t), x.ctx, []string{pendingIssue}) })
		recovers(x.s.next(t, listenerwire.CatchupVerbFollow), listenerwire.CatchupVerbFollow)
		if err := x.topicDone("the follow", done); err != nil {
			t.Fatalf("Follow: %v", err)
		}
		onePerRefusal("the follow")
		done = topicCall(func() error { return s.Unfollow(testwait.Context(t), x.ctx, []string{pendingIssue}) })
		recovers(x.s.next(t, listenerwire.CatchupVerbUnfollow), listenerwire.CatchupVerbUnfollow)
		if err := x.topicDone("the unfollow", done); err != nil {
			t.Fatalf("Unfollow: %v", err)
		}
		onePerRefusal("the unfollow")
		done = topicCall(func() error { return s.Follow(testwait.Context(t), x.ctx, []string{pendingIssue}) })
		busy := x.s.next(t, listenerwire.CatchupVerbFollow)
		change := busy.change(t)
		x.s.refuse(t, busy, native.ContextRefusalUnavailable, 1000)
		again := x.s.next(t, listenerwire.CatchupVerbFollow)
		if again.change(t) != change {
			t.Fatalf("the unavailable follow went again under change %s, want %s", again.change(t), change)
		}
		x.s.commit(t, again, 51, x.pair)
		if err := x.topicDone("the follow", done); err != nil {
			t.Fatalf("Follow: %v", err)
		}
		onePerRefusal("the follow refused unavailable")
		movedDone := make(chan error, 1)
		go func() {
			_, err := s.ChangeScope(testwait.Context(t), tokenOf("DOCS"), []string{heldIssue})
			movedDone <- err
		}()
		newReg := x.s.nextOf(t, moved, listenerwire.CatchupVerbRegister)
		x.s.registered(t, newReg, newReg.register(t).Change, native.ContextRetirementPair{Seq: 60, Stream: x.pair.Stream}, 0, time.Time{})
		x.s.tailRegistered(t, x.s.nextOf(t, moved, listenerwire.CatchupVerbTail), native.ContextRetirementPair{Seq: 60, Stream: x.pair.Stream}, 0, time.Time{})
		if err := testwait.Receive(t, "the scope change", movedDone); err != nil {
			t.Fatalf("ChangeScope: %v", err)
		}
		retire := x.s.next(t, listenerwire.CatchupVerbRetire)
		recovers(retire, listenerwire.CatchupVerbRetire)
		x.until("the old context retired", func() bool {
			_, still := x.views(s)[x.ctx]
			return !still
		})
		onePerRefusal("the retirement")
	})
	t.Run("ending", func(t *testing.T) {
		t.Parallel()
		x := newReportRig(t, true)
		tap := newWireTap()
		s := x.start(t, "s", tap.on, heldIssue)
		x.connect(t, s)
		verbs := []listenerwire.CatchupVerb{listenerwire.CatchupVerbTail, listenerwire.CatchupVerbRegister, listenerwire.CatchupVerbRetire}
		want := sentOfVerbs(t, tap, x.ctx, verbs...)
		want[listenerwire.CatchupVerbRetire]++
		ended := endOf(t, s)
		retire := x.s.next(t, listenerwire.CatchupVerbRetire)
		x.s.refuse(t, retire, native.ContextRefusalUnknown, 0)
		// EndSession returns once the session has closed its connections, which writes every
		// request it made to the wire; a session that does not end shows its next request there.
		var got endResult
		end := false
		x.until("the session's end, or a request after its refused retirement", func() bool {
			if !end {
				select {
				case got = <-ended:
					end = true
				default:
				}
			}
			sent := sentOfVerbs(t, tap, x.ctx, verbs...)
			return end || slices.ContainsFunc(verbs, func(v listenerwire.CatchupVerb) bool { return sent[v] > want[v] })
		})
		if sent := sentOfVerbs(t, tap, x.ctx, verbs...); !maps.Equal(sent, want) {
			t.Fatalf("the ending session sent requests %v, want %v: its one retirement and nothing after its refusal", sent, want)
		}
		report := endedWell(t, got)
		if len(report.Retirements) != 1 || report.Retirements[0].Refusal == nil || report.Retirements[0].Refusal.Refused != native.ContextRefusalUnknown {
			t.Fatalf("the end reported %+v, want the unknown refusal", report.Retirements)
		}
		if n := x.s.untaken(listenerwire.CatchupVerbRetire) + x.s.untaken(listenerwire.CatchupVerbRegister) + x.s.untaken(listenerwire.CatchupVerbTail); n != 0 {
			t.Fatalf("the ending session sent %d more requests after its refused retirement", n)
		}
	})
}

// go-v-report-before-replacement, case 8: catch-up answers the acknowledged registration as equal
// to the registration in force, with the resolved pair and the in-force change id; the library takes
// it as success and writes no new registration state. Catches: a library that takes the answer as a
// refusal, or writes a registered position of its own.
func TestGoVReportBeforeReplacementCase8AnEqualRegistrationIsSuccessAndWritesNothing(t *testing.T) {
	t.Parallel()
	x := newReportRig(t, true)
	tap := newWireTap()
	s := x.start(t, "s", tap.on, heldIssue)
	b := liveBinding(t, x.liveRig, x.ctx, native.ContextChallengeUnknown, stateOf("a head that carries lost"), native.ContextRetirementPair{}, time.Now())
	x.s.tailChallenge(t, x.s.next(t, listenerwire.CatchupVerbTail), b, time.Time{})
	reg := x.s.next(t, listenerwire.CatchupVerbRegister)
	refusals := len(slices.DeleteFunc(x.counts.all(), func(c nativeclient.Count) bool { return c.Context != x.ctx || c.Reason != nativeclient.CountRefusal }))
	x.s.registered(t, reg, "0f0e0d0c0b0a09080706050403020100", x.pair, 0, time.Time{})
	// The session took its first tail answer as a challenge, so it holds no mailbox identity yet:
	// the admission sends the connect tail check its read waits for, in the step that takes the
	// answer, and an answer taken as no result is counted in its step.
	x.until("the registration's answer taken", func() bool {
		counted := slices.DeleteFunc(x.counts.all(), func(c nativeclient.Count) bool { return c.Context != x.ctx || c.Reason != nativeclient.CountRefusal })
		return x.s.untaken(listenerwire.CatchupVerbTail) > 0 || len(counted) > refusals
	})
	if v, err := s.View(testwait.Context(t)); err != nil || !v.Registered || v.RegistrationSeq != x.pair.Seq || v.RegistrationStream != x.pair.Stream {
		t.Fatalf("the session took the equal registration's answer as %+v (%v), want the registration in force %+v", v, err, x.pair)
	}
	x.s.tailRegistered(t, x.s.next(t, listenerwire.CatchupVerbTail), x.pair, 0, time.Time{})
	v := x.awaitView(s, "the registration in force", func(v nativeclient.ContextView) bool { return v.Registered && !v.Reading })
	if v.RegistrationSeq != x.pair.Seq || v.RegistrationStream != x.pair.Stream {
		t.Fatalf("the session holds %+v, want the pair in force %+v", v, x.pair)
	}
	if writes := registeredWrites(t, tap, x.ctx); len(writes) != 0 {
		t.Fatalf("the session wrote the registration state %+v for an equal registration", writes)
	}
}

// go-v-report-before-replacement, case 9: the session returns after its contexts retired, one
// context's retirement record still held, so catch-up challenges it retired, and another's collected,
// so its head holds no value; the host holds no minting of the session id and answers known to the
// question over the collected head. The host answers each report wait first, and until it answers
// applied the session's wire carries no registration that acknowledges a binding. The host gets
// context_retired for the first and context_unknown for the second, each before that context
// registers again, under a new change id, with the follows the host holds. Catches: a library that
// registers again before it reports, or in the step that gives the report.
func TestGoVReportBeforeReplacementCase9AReturnAfterRetirementReportsEachContextFirst(t *testing.T) {
	t.Parallel()
	for _, run := range []string{"retirement held", "head collected"} {
		t.Run(run, func(t *testing.T) {
			t.Parallel()
			x := newReportRig(t, true)
			x.h.outcomes = []string{string(nativeclient.HostWait)}
			s := x.start(t, "s", nil, heldIssue)
			b := liveBinding(t, x.liveRig, x.ctx, native.ContextChallengeRetired, stateOf("a retirement"), native.ContextRetirementPair{Seq: 31, Stream: x.pair.Stream}, time.Now())
			kind := nativeclient.GapContextRetired
			if run == "head collected" {
				b = liveBinding(t, x.liveRig, x.ctx, native.ContextChallengeUnknown, emptyState, native.ContextRetirementPair{}, time.Now())
				kind = nativeclient.GapContextUnknown
			}
			x.s.tailChallenge(t, x.s.next(t, listenerwire.CatchupVerbTail), b, time.Now().Add(-100*time.Hour))
			x.unregisteredWhileTheHostWaits(t, s)
			reg := x.s.next(t, listenerwire.CatchupVerbRegister)
			req := reg.register(t)
			acknowledgesLive(t, req, b)
			acknowledgedAnew(t, x.tap, x.ctx)
			if !slices.Equal(req.Topics, []string{heldIssue}) {
				t.Fatalf("the registration again names %q, want the follows the host holds", req.Topics)
			}
			x.reportedOnce(t, b, kind, heldIssueHints, req.Change)
			if run == "head collected" {
				before(t, x.events, "question false", "report "+recordKeyOf(t, b)+" wait")
			}
			x.s.registered(t, reg, req.Change, native.ContextRetirementPair{Seq: 40, Stream: x.pair.Stream}, 0, time.Time{})
			x.awaitView(s, "the registration again", func(v nativeclient.ContextView) bool { return v.Registered && v.RegistrationSeq == 40 })
		})
	}
}

// go-v-report-before-replacement, case 10: the acknowledged registration answers unavailable with a
// retry interval of 10 s, as while a collector holds the context, and in a second run the wait until
// the context's byte budget is above 0; the library arms its retry one interval after it takes the
// answer, sends nothing a millisecond short of it, and asks again under the same change id when the
// clock reaches it. In a third run the first attempt's commit lands in the stand-in's record while
// the landing wait answers it unavailable, and the stand-in answers each retry by that record: the
// retry under the landed change finds its own commit, and one under any other change commits
// another registration. The registration commits once in each run. Catches: a library that asks
// again before the interval, and one that asks again under a new change id, which the stand-in
// takes as another registration and, in the third run, commits a second time.
func TestGoVReportBeforeReplacementCase10AnUnavailableRegistrationIsAskedAgainUnderItsChange(t *testing.T) {
	t.Parallel()
	for name, retry := range map[string]uint64{"held": 10000, "budget": 3500, "landing": 1000} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			x := newReportRig(t, true)
			s := x.start(t, "s", nil, heldIssue)
			register := serviceSubject(t, listenerwire.CatchupVerbRegister, x.ctx)
			b := liveBinding(t, x.liveRig, x.ctx, native.ContextChallengeUnknown, stateOf("a head that carries lost"), native.ContextRetirementPair{}, time.Now())
			x.s.tailChallenge(t, x.s.next(t, listenerwire.CatchupVerbTail), b, time.Time{})
			first := x.s.next(t, listenerwire.CatchupVerbRegister)
			req := first.register(t)
			landed := map[string]native.ContextRetirementPair{}
			if name == "landing" {
				landed[req.Change] = native.ContextRetirementPair{Seq: 40, Stream: x.pair.Stream}
			}
			// The session's clock reads the wall clock plus what the test moved it by, so it takes
			// the answer no earlier than before, and arms the retry one interval after a moment
			// between before and the clock's present.
			armed := x.clock.Armed()
			before := x.clock.Now()
			x.s.refuse(t, first, native.ContextRefusalUnavailable, retry)
			interval := time.Duration(retry) * time.Millisecond
			due := testwait.Until(t, "the registration's retry armed, or sent", func() (time.Time, bool) {
				for _, at := range x.clock.Armed() {
					if !slices.ContainsFunc(armed, at.Equal) {
						return at, true
					}
				}
				return time.Time{}, x.s.untaken(listenerwire.CatchupVerbRegister) > 0
			})
			if due.Before(before.Add(interval)) || due.After(x.clock.Now().Add(interval)) {
				t.Fatalf("the registration's retry is armed at %s after an unavailable answer taken from %s on, want it %s after the answer", due.Format(time.RFC3339Nano), before.Format(time.RFC3339Nano), interval)
			}
			x.clock.Set(due.Add(-time.Millisecond))
			x.flushed(s)
			if n := len(sentOn(x.tap.carried.all(), register)); n != 1 || !slices.Contains(x.clock.Armed(), due) {
				t.Fatalf("a millisecond short of its retry at %s the session has sent %d registrations, want the first alone", due.Format(time.RFC3339Nano), n)
			}
			x.clock.Set(due)
			again := x.s.next(t, listenerwire.CatchupVerbRegister)
			got := again.register(t)
			pair, own := landed[got.Change]
			if !own {
				pair = x.pair
				if name == "landing" {
					pair = native.ContextRetirementPair{Seq: 41, Stream: x.pair.Stream}
					landed[got.Change] = pair
				}
			}
			x.s.registered(t, again, got.Change, pair, 0, time.Time{})
			v := x.awaitView(s, "the registration in force", func(v nativeclient.ContextView) bool { return v.Registered })
			if name == "landing" && (len(landed) != 1 || v.RegistrationSeq != 40) {
				t.Fatalf("the stand-in committed the registration as %v and the session holds registration %d, want once, the commit of its first attempt at 40", landed, v.RegistrationSeq)
			}
			if got.Change != req.Change || got.RequestID == req.RequestID {
				t.Fatalf("the registration went again as %+v after %+v, want the same change under a new request id", got, req)
			}
			changes := map[string]bool{}
			for _, e := range x.events.all() {
				if strings.HasPrefix(e, "register ") {
					changes[strings.Fields(e)[1]] = true
				}
			}
			if len(changes) != 1 {
				t.Fatalf("the stand-in took registrations under changes %v, want one, which commits once", changes)
			}
		})
	}
}

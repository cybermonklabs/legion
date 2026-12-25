package nativeclient_test

import (
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/nativeclient"
)

// The tests of a context's follows and unfollows (ChangeTopics) and of the recovery of a retired or
// unknown refusal, of a change and of a running session's retirement of a scope change's old
// context: the tail check's challenge, the host's report and the registration that acknowledges
// it, in that order.

// extraTopic is a topic the rig's contexts do not follow at the start.
const extraTopic = "notifications.topic.INFRA.extra"

// change is the step of a follow or an unfollow of topics by context cid, under ticket.
func (r *rig) change(cid string, ticket uint64, verb listenerwire.CatchupVerb, topics ...string) []nativeclient.Effect {
	r.t.Helper()
	return r.step(nativeclient.ChangeTopics{Now: r.now, Context: cid, Ticket: ticket, Verb: verb, Topics: topics})
}

// follow is the step of a follow of topics by context cid, under ticket.
func (r *rig) follow(cid string, ticket uint64, topics ...string) []nativeclient.Effect {
	r.t.Helper()
	return r.change(cid, ticket, listenerwire.CatchupVerbFollow, topics...)
}

// commitOfChange is the commit answer of change, a follow or an unfollow under positionAt's
// registration in force, whose record landed at seq.
func commitOfChange(change string, seq uint64) *native.ContextCommitAnswer {
	return &native.ContextCommitAnswer{
		Change: change, Seq: seq, RegistrationSeq: registrationSeq, RegistrationStream: registrationStream,
		Watermark: native.ContextWatermark{Seq: 3, At: t0},
	}
}

// followAnswer answers follow req with its commit, or with ref when it is not nil.
func (r *rig) followAnswer(req nativeclient.SendFollow, ref *listenerwire.CatchupRefusal) []nativeclient.Effect {
	r.t.Helper()
	ans := nativeclient.FollowAnswer{Now: r.now, Context: req.Context, RequestID: req.Request.RequestID, Refusal: nativeRefusal(req.Request.Change, ref)}
	if ref == nil {
		ans.Result = commitOfChange(req.Request.Change, registrationSeq+1)
	}
	return r.step(ans)
}

// unfollowAnswer answers unfollow req with its commit, or with ref when it is not nil.
func (r *rig) unfollowAnswer(req nativeclient.SendUnfollow, ref *listenerwire.CatchupRefusal) []nativeclient.Effect {
	r.t.Helper()
	ans := nativeclient.UnfollowAnswer{Now: r.now, Context: req.Context, RequestID: req.Request.RequestID, Refusal: nativeRefusal(req.Request.Change, ref)}
	if ref == nil {
		ans.Result = commitOfChange(req.Request.Change, registrationSeq+1)
	}
	return r.step(ans)
}

// serviceWords are the words catch-up answers as a NATS Services error 400, which no bare
// refusal carries: the session hands them to the machine as an answer's Err.
var serviceWords = []listenerwire.CatchupRefusalCode{listenerwire.CatchupRefusalBadRequest, "private_subject", listenerwire.CatchupRefusalRestrictedLane}

func nativeRefusal(change string, ref *listenerwire.CatchupRefusal) *native.ContextRefusal {
	if ref == nil {
		return nil
	}
	if slices.Contains(serviceWords, ref.Code) {
		panic("nativeclient_test: " + string(ref.Code) + " comes as a NATS Services error 400, never as a bare refusal")
	}
	result := &native.ContextRefusal{Change: change, Refused: string(ref.Code)}
	if ref.RetryAfterMs != nil {
		result.RetryAfterMs = *ref.RetryAfterMs
	}
	return result
}

// refusalOf is catch-up's refusal code; a retired one names the retirement record at 71.
func refusalOf(code listenerwire.CatchupRefusalCode) *listenerwire.CatchupRefusal {
	ref := &listenerwire.CatchupRefusal{Code: code}
	if code == listenerwire.CatchupRefusalRetired {
		seq := uint64(71)
		ref.RetirementSeq = &seq
	}
	return ref
}

// tailChallengedAs answers context cid's tail request id with the challenge of the state ref names:
// retired, naming the retirement record ref names under registrationStream, or unknown over a head
// that carries lost.
func (r *rig) tailChallengedAs(cid, id string, ref *listenerwire.CatchupRefusal) []nativeclient.Effect {
	r.t.Helper()
	reason := native.ContextChallengeUnknown
	if ref.Code == listenerwire.CatchupRefusalRetired {
		reason = native.ContextChallengeRetired
	}
	b := bindingOf(r.t, cid, reason, lostState, r.now)
	if b.Retirement != nil {
		b.Retirement.Seq = *ref.RetirementSeq
	}
	return r.challengeTail(cid, id, b)
}

// registered answers registration req of context cid with its commit, its record at seq.
func (r *rig) registered(cid string, req nativeclient.SendRegistration, seq uint64) []nativeclient.Effect {
	r.t.Helper()
	return r.step(nativeclient.RegistrationAnswer{Now: r.now, Context: cid,
		RequestID: req.Request.RequestID,
		Result:    &listenerwire.CatchupRegisterResult{Commit: commitOf(req.Request, seq, 3, r.now), MailboxStreamID: streamA, AccountedSeq: 3, AccountedAt: r.now},
	})
}

// wantGap requires gap g to be the report of a challenge of the state ref names: context_retired
// from the retirement record's pair, or context_unknown, naming its context and keyed by its
// record key.
func wantGap(t *testing.T, g nativeclient.Gap, ref *listenerwire.CatchupRefusal) {
	t.Helper()
	want := nativeclient.Gap{Kind: nativeclient.GapContextUnknown, MailboxStreamID: streamA}
	if ref.Code == listenerwire.CatchupRefusalRetired {
		want.Kind, want.RetirementSeq, want.RetirementStream = nativeclient.GapContextRetired, *ref.RetirementSeq, registrationStream
	}
	if g.Kind != want.Kind || g.RetirementSeq != want.RetirementSeq || g.RetirementStream != want.RetirementStream || g.MailboxStreamID != want.MailboxStreamID || g.Context == "" || g.RecordKey == "" {
		t.Fatalf("gap %+v, want %+v naming its context and record key", g, want)
	}
}

// acknowledging requires registration s to acknowledge a challenge, under a change id other than
// any of earlier.
func acknowledging(t *testing.T, s nativeclient.SendRegistration, earlier ...string) {
	t.Helper()
	if s.Request.Acknowledges == nil || slices.Contains(earlier, s.Request.Change) {
		t.Fatalf("registration %+v, want one acknowledging a challenge under a new change id, none of %q", s.Request, earlier)
	}
}

// changed requires effects to end the change of ticket with a commit.
func changed(t *testing.T, effects []nativeclient.Effect, ticket uint64) {
	t.Helper()
	got := one[nativeclient.TopicsChanged](t, effects)
	if got.Ticket != ticket || got.Err != nil || got.Commit == nil {
		t.Fatalf("change %d ended as %+v, want its commit", ticket, got)
	}
}

// A follow keeps its change id through every attempt: after an answer lost past R, a send that
// failed, an unavailable answer, a reconnect, and a retired refusal whose tail check found the
// context registered; each attempt has a request id of its own. Catches: a retry that draws a new
// change id, which catch-up stores as a second change, and one under an earlier request id.
func TestATopicChangeKeepsItsChangeIDAcrossEveryAttempt(t *testing.T) {
	t.Parallel()
	r := newRig(t, activatedAt(3))
	r.settle()
	effects := r.follow(r.ctx, 1, extraTopic)
	first := one[nativeclient.SendFollow](t, effects)
	sent := []listenerwire.CatchupFollowRequest{first.Request}
	again := func(after string, effects []nativeclient.Effect) nativeclient.SendFollow {
		t.Helper()
		s := one[nativeclient.SendFollow](t, effects)
		for _, earlier := range sent {
			if s.Request.Change != first.Request.Change || s.Request.RequestID == earlier.RequestID {
				t.Fatalf("after %s the follow went as %+v, want change %s under a new request id; earlier %+v", after, s.Request, first.Request.Change, sent)
			}
		}
		sent = append(sent, s.Request)
		return s
	}

	s := again("no answer within R", r.fire(nativeclient.TimerChange, r.armedAt(effects, nativeclient.TimerChange)))
	effects = r.step(nativeclient.RequestFailed{Now: r.now, Context: r.ctx, Verb: listenerwire.CatchupVerbFollow, RequestID: s.Request.RequestID})
	s = again("a send that failed", r.fire(nativeclient.TimerChange, r.armedAt(effects, nativeclient.TimerChange)))
	wait := uint64(2500)
	effects = r.followAnswer(s, &listenerwire.CatchupRefusal{Code: listenerwire.CatchupRefusalUnavailable, RetryAfterMs: &wait})
	none[nativeclient.SendFollow](t, effects)
	s = again("an unavailable answer", r.fire(nativeclient.TimerChange, r.armedAt(effects, nativeclient.TimerChange)))
	r.step(nativeclient.Disconnected{Now: r.now, Context: r.ctx})
	effects = r.step(nativeclient.Subscribed{Now: r.now, Context: r.ctx})
	s = again("a reconnect", effects)
	tail := one[nativeclient.SendTail](t, effects)
	r.tailOK(tail.Request.RequestID, streamA, 3)
	effects = r.followAnswer(s, refusalOf(listenerwire.CatchupRefusalRetired))
	recheck := one[nativeclient.SendTail](t, effects)
	s = again("a registered recheck", r.tailOK(recheck.Request.RequestID, streamA, 3))
	changed(t, r.followAnswer(s, nil), 1)
}

// A context takes its changes one at a time in the order they came, and each context apart from
// the others; the follows it holds, which its view shows and its next registration sends, take a
// change only at its commit. Catches: an unfollow that overtakes a pending follow, a context that
// waits for another's change, a view or a registration that shows a pending change, and a later
// registration that loses a committed follow.
func TestTopicChangesGoInOrderAndOnlyACommitChangesTheHeldFollows(t *testing.T) {
	t.Parallel()
	r, _ := sessionOf(t, "scope-n")
	first := one[nativeclient.SendFollow](t, r.follow(r.ctx, 1, extraTopic))
	if got := r.view().Topics; !slices.Equal(got, []string{originTopic}) {
		t.Fatalf("with the follow pending the view shows follows %q", got)
	}
	none[nativeclient.SendUnfollow](t, r.change(r.ctx, 2, listenerwire.CatchupVerbUnfollow, originTopic))
	other := one[nativeclient.SendFollow](t, r.follow(r.sibling, 3, "notifications.topic.INFRA.other"))
	if other.Request.Change == first.Request.Change {
		t.Fatal("two contexts' changes share one change id")
	}
	changed(t, r.followAnswer(other, nil), 3)
	effects := r.followAnswer(first, nil)
	changed(t, effects, 1)
	second := one[nativeclient.SendUnfollow](t, effects)
	if got := r.view().Topics; !slices.Equal(got, []string{originTopic, extraTopic}) {
		t.Fatalf("with the unfollow pending the view shows follows %q", got)
	}
	v := r.view()
	v.Topics[0] = "notifications.topic.INFRA.mutated"
	if got := r.view().Topics; got[0] != originTopic {
		t.Fatalf("a caller's change to a view's follows reached the machine: %q", got)
	}
	changed(t, r.unfollowAnswer(second, nil), 2)
	if got := r.view().Topics; !slices.Equal(got, []string{extraTopic}) {
		t.Fatalf("after both commits the view shows follows %q", got)
	}
	r.now = r.now.Add(nativeclient.DefaultHeartbeat)
	tail := one[nativeclient.SendTail](t, r.fire(nativeclient.TimerHeartbeat, r.now))
	gap := one[nativeclient.ReportGap](t, r.gone(r.ctx, tail.Request.RequestID, listenerwire.CatchupRefusalUnknown))
	reg := one[nativeclient.SendRegistration](t, r.host(gap.Ticket, nativeclient.HostApplied))
	if !slices.Equal(reg.Request.Topics, []string{extraTopic}) {
		t.Fatalf("the next registration sent %q, want the committed follows", reg.Request.Topics)
	}
}

// A follow or an unfollow refused retired or unknown checks the tail first, and sends nothing else
// until its answer. Where the tail answers a challenge, the host gets one report, context_retired
// from the retirement record's pair or context_unknown, and only after its success does the context
// register again, acknowledging the challenge, with the follows it held before the change; the
// change goes again under its change id once that registration is in force, and its commit ends
// the change. Catches: a library that takes either word as a final error (the change never
// commits), one that registers before the tail check or before the host's report, and one that
// registers with the pending change's effect.
func TestARetiredOrUnknownRefusalRegistersAgainOnlyAfterTheTailCheck(t *testing.T) {
	t.Parallel()
	for _, verb := range []listenerwire.CatchupVerb{listenerwire.CatchupVerbFollow, listenerwire.CatchupVerbUnfollow} {
		for _, code := range []listenerwire.CatchupRefusalCode{listenerwire.CatchupRefusalRetired, listenerwire.CatchupRefusalUnknown} {
			t.Run(string(verb)+"/"+string(code), func(t *testing.T) {
				t.Parallel()
				r := newRig(t, activatedAt(3))
				r.settle()
				topic := extraTopic
				if verb == listenerwire.CatchupVerbUnfollow {
					topic = originTopic
				}
				ref := refusalOf(code)
				effects := r.change(r.ctx, 1, verb, topic)
				var answer func(*listenerwire.CatchupRefusal) []nativeclient.Effect
				var first string
				if verb == listenerwire.CatchupVerbFollow {
					s := one[nativeclient.SendFollow](t, effects)
					first = s.Request.Change
					answer = func(ref *listenerwire.CatchupRefusal) []nativeclient.Effect { return r.followAnswer(s, ref) }
				} else {
					s := one[nativeclient.SendUnfollow](t, effects)
					first = s.Request.Change
					answer = func(ref *listenerwire.CatchupRefusal) []nativeclient.Effect { return r.unfollowAnswer(s, ref) }
				}
				effects = answer(ref)
				none[nativeclient.TopicsChanged](t, effects)
				none[nativeclient.SendRegistration](t, effects)
				none[nativeclient.ReportGap](t, effects)
				tail := one[nativeclient.SendTail](t, effects)

				effects = r.tailChallengedAs(r.ctx, tail.Request.RequestID, ref)
				none[nativeclient.SendRegistration](t, effects)
				gap := one[nativeclient.ReportGap](t, effects)
				wantGap(t, gap.Gap, ref)
				none[nativeclient.SendFollow](t, effects)
				none[nativeclient.SendUnfollow](t, effects)
				effects = r.host(gap.Ticket, nativeclient.HostApplied)
				reg := one[nativeclient.SendRegistration](t, effects)
				if !slices.Equal(reg.Request.Topics, []string{originTopic}) {
					t.Fatalf("the registration again sent %q, want the follows held before the pending change", reg.Request.Topics)
				}
				acknowledging(t, reg, first)
				none[nativeclient.SendFollow](t, effects)
				none[nativeclient.SendUnfollow](t, effects)
				effects = r.registered(r.ctx, reg, 9)
				gaps := 1 + len(all[nativeclient.ReportGap](effects))
				var commit []nativeclient.Effect
				if verb == listenerwire.CatchupVerbFollow {
					s := one[nativeclient.SendFollow](t, effects)
					if s.Request.Change != first {
						t.Fatalf("the follow went again as %+v, want change %s", s.Request, first)
					}
					commit = r.followAnswer(s, nil)
				} else {
					s := one[nativeclient.SendUnfollow](t, effects)
					if s.Request.Change != first {
						t.Fatalf("the unfollow went again as %+v, want change %s", s.Request, first)
					}
					commit = r.unfollowAnswer(s, nil)
				}
				changed(t, commit, 1)
				if gaps += len(all[nativeclient.ReportGap](commit)); gaps != 1 {
					t.Fatalf("%d gaps reported, want one", gaps)
				}
			})
		}
	}
}

// A refused change whose tail check answers with a result, since another instance of the session
// registered the context again in between, goes again at once under its change id, with no
// registration and no gap. Catches: a library that reports a gap on a registered recheck, which
// reports a second gap beside the other instance's.
func TestARegisteredRecheckSendsTheChangeAgainWithNoGap(t *testing.T) {
	t.Parallel()
	for _, code := range []listenerwire.CatchupRefusalCode{listenerwire.CatchupRefusalRetired, listenerwire.CatchupRefusalUnknown} {
		t.Run(string(code), func(t *testing.T) {
			t.Parallel()
			r := newRig(t, activatedAt(3))
			r.settle()
			first := one[nativeclient.SendFollow](t, r.follow(r.ctx, 1, extraTopic))
			tail := one[nativeclient.SendTail](t, r.followAnswer(first, refusalOf(code)))
			effects := r.tailOK(tail.Request.RequestID, streamA, 3)
			none[nativeclient.SendRegistration](t, effects)
			none[nativeclient.ReportGap](t, effects)
			s := one[nativeclient.SendFollow](t, effects)
			if s.Request.Change != first.Request.Change || s.Request.RequestID == first.Request.RequestID {
				t.Fatalf("the follow went again as %+v after %+v", s.Request, first.Request)
			}
			effects = r.followAnswer(s, nil)
			changed(t, effects, 1)
			none[nativeclient.ReportGap](t, effects)
		})
	}
}

// A tail request in flight when the refusal came went before it, so its result does not decide the
// refusal: the change waits for a tail request sent after that result. Catches: a library that
// retries on a tail answer older than the refusal.
func TestARefusalWaitsForATailRequestSentAfterIt(t *testing.T) {
	t.Parallel()
	r := newRig(t, activatedAt(3))
	r.settle()
	r.now = r.now.Add(nativeclient.DefaultHeartbeat)
	before := one[nativeclient.SendTail](t, r.fire(nativeclient.TimerHeartbeat, r.now))
	first := one[nativeclient.SendFollow](t, r.follow(r.ctx, 1, extraTopic))
	effects := r.followAnswer(first, refusalOf(listenerwire.CatchupRefusalUnknown))
	none[nativeclient.SendTail](t, effects)
	effects = r.tailOK(before.Request.RequestID, streamA, 3)
	none[nativeclient.SendFollow](t, effects)
	after := one[nativeclient.SendTail](t, effects)
	s := one[nativeclient.SendFollow](t, r.tailOK(after.Request.RequestID, streamA, 3))
	if s.Request.Change != first.Request.Change {
		t.Fatalf("the follow went again as %+v, want change %s", s.Request, first.Request.Change)
	}
}

// A refusal that no retry changes, a bare too_many_topics or a NATS Services error 400 of any of
// its three words, ends the change with *TopicsRefused, leaves the held follows as they were, and
// lets the next change go. Catches: a library that retries a final refusal for ever, or applies a
// refused follow.
func TestAFinalRefusalEndsTheChangeAndKeepsTheHeldFollows(t *testing.T) {
	t.Parallel()
	for _, word := range append([]listenerwire.CatchupRefusalCode{native.ContextRefusalTooManyTopics}, serviceWords...) {
		t.Run(string(word), func(t *testing.T) {
			t.Parallel()
			r := newRig(t, activatedAt(3))
			r.settle()
			first := one[nativeclient.SendFollow](t, r.follow(r.ctx, 1, extraTopic))
			none[nativeclient.SendFollow](t, r.follow(r.ctx, 2, "notifications.topic.INFRA.next"))
			ans := nativeclient.FollowAnswer{Now: r.now, Context: r.ctx, RequestID: first.Request.RequestID}
			if slices.Contains(serviceWords, word) {
				ans.Err = &nativeclient.TopicsRefused{Refusal: listenerwire.CatchupRefusal{Code: word}}
			} else {
				ans.Refusal = &native.ContextRefusal{Change: first.Request.Change, Refused: string(word)}
			}
			effects := r.step(ans)
			ended := one[nativeclient.TopicsChanged](t, effects)
			var refused *nativeclient.TopicsRefused
			if ended.Ticket != 1 || !errors.As(ended.Err, &refused) || refused.Refusal.Code != word {
				t.Fatalf("the refused change ended as %+v", ended)
			}
			if got := r.view().Topics; !slices.Equal(got, []string{originTopic}) {
				t.Fatalf("after the refusal the view shows follows %q", got)
			}
			next := one[nativeclient.SendFollow](t, effects)
			if next.Request.Change == first.Request.Change {
				t.Fatal("the next change took the refused change's id")
			}
		})
	}
}

// A retry of a change whose record aged out reaches catch-up as the host's intent now: against a
// registration in force it is committed; against a retired head it is refused retired, and takes
// the tail check, the host's report of its challenge, the registration that acknowledges it and
// the resend under the same change id. Catches: a library that draws a new change id for the retry,
// or takes the retired refusal of an aged-out retry as final.
func TestAnAgedOutChangeIsDecidedOnTheStateInForce(t *testing.T) {
	t.Parallel()
	t.Run("registered", func(t *testing.T) {
		t.Parallel()
		r := newRig(t, activatedAt(3))
		r.settle()
		effects := r.follow(r.ctx, 1, extraTopic)
		first := one[nativeclient.SendFollow](t, effects)
		retry := one[nativeclient.SendFollow](t, r.fire(nativeclient.TimerChange, r.armedAt(effects, nativeclient.TimerChange)))
		if retry.Request.Change != first.Request.Change {
			t.Fatalf("the retry went as %+v, want change %s", retry.Request, first.Request.Change)
		}
		changed(t, r.followAnswer(retry, nil), 1)
	})
	t.Run("retired", func(t *testing.T) {
		t.Parallel()
		r := newRig(t, activatedAt(3))
		r.settle()
		effects := r.follow(r.ctx, 1, extraTopic)
		first := one[nativeclient.SendFollow](t, effects)
		retry := one[nativeclient.SendFollow](t, r.fire(nativeclient.TimerChange, r.armedAt(effects, nativeclient.TimerChange)))
		ref := refusalOf(listenerwire.CatchupRefusalRetired)
		tail := one[nativeclient.SendTail](t, r.followAnswer(retry, ref))
		effects = r.tailChallengedAs(r.ctx, tail.Request.RequestID, ref)
		none[nativeclient.SendRegistration](t, effects)
		gap := one[nativeclient.ReportGap](t, effects)
		wantGap(t, gap.Gap, ref)
		reg := one[nativeclient.SendRegistration](t, r.host(gap.Ticket, nativeclient.HostApplied))
		acknowledging(t, reg, first.Request.Change)
		effects = r.registered(r.ctx, reg, 9)
		s := one[nativeclient.SendFollow](t, effects)
		if s.Request.Change != first.Request.Change {
			t.Fatalf("the resend went as %+v, want change %s", s.Request, first.Request.Change)
		}
		changed(t, r.followAnswer(s, nil), 1)
	})
}

// scopeRetirement is a rig whose context moved to the sibling: the sibling's registration is in
// force, and the old context's retirement has gone. It returns the rig and that retirement.
func scopeRetirement(t *testing.T) (*rig, nativeclient.SendRetirement) {
	t.Helper()
	r := newRig(t, activatedAt(3))
	r.settle()
	r.step(nativeclient.ChangeScope{Now: r.now, From: r.ctx, To: nativeclient.ContextConfig{
		ID: r.sibling, Scope: "scope-n", Projects: []string{"INFRA"}, Topics: []string{originTopic},
	}})
	effects := r.step(nativeclient.Subscribed{Now: r.now, Context: r.sibling})
	reg := one[nativeclient.SendRegistration](t, effects)
	r.step(nativeclient.TailAnswer{Now: r.now, Context: r.sibling, Answer: listenerwire.CatchupTailAnswer{
		RequestID: one[nativeclient.SendTail](t, effects).Request.RequestID,
		Result:    &listenerwire.CatchupTailResult{MailboxStreamID: streamA, TailSeq: 3, TailAt: r.now, Registration: tailRegistration(streamA, r.now)},
	}})
	return r, one[nativeclient.SendRetirement](t, r.registered(r.sibling, reg, 8))
}

// A running session's retirement of a scope change's old context refused retired or unknown checks
// the old context's tail on its own connection; where the tail answers a challenge, the host gets
// one report, and only after its success does the old context register again with its follows,
// acknowledging the challenge, and send the same retirement again once that registration is in
// force, whose result closes it; where the tail answers with a result, the retirement goes again at
// once with no gap. At the session's end the same refusals are final: reported, with no tail check
// and no registration. Catches: a running session that takes either word as final, which leaves the
// old context registered, one that registers before the report, and an end that recovers.
func TestARunningRetirementRecoversFromRetiredAndUnknownButTheEndDoesNot(t *testing.T) {
	t.Parallel()
	for _, code := range []listenerwire.CatchupRefusalCode{listenerwire.CatchupRefusalRetired, listenerwire.CatchupRefusalUnknown} {
		ref := refusalOf(code)
		t.Run(string(code)+"/gone", func(t *testing.T) {
			t.Parallel()
			r, first := scopeRetirement(t)
			effects := r.retirementAnswer(first, ref)
			none[nativeclient.Close](t, effects)
			none[nativeclient.SendRegistration](t, effects)
			tail := one[nativeclient.SendTail](t, effects)
			if tail.Context != first.Context {
				t.Fatalf("the tail check went for %s, want the old context %s", tail.Context, first.Context)
			}
			effects = r.tailChallengedAs(first.Context, tail.Request.RequestID, ref)
			none[nativeclient.SendRegistration](t, effects)
			gap := one[nativeclient.ReportGap](t, effects)
			wantGap(t, gap.Gap, ref)
			effects = r.host(gap.Ticket, nativeclient.HostApplied)
			none[nativeclient.SendRetirement](t, effects)
			reg := one[nativeclient.SendRegistration](t, effects)
			if reg.Context != first.Context || !slices.Equal(reg.Request.Topics, []string{originTopic}) {
				t.Fatalf("the registration again went as %+v, want the old context's with its follows", reg)
			}
			acknowledging(t, reg)
			effects = r.registered(first.Context, reg, 9)
			none[nativeclient.ReportGap](t, effects)
			registered := one[nativeclient.WritePosition](t, effects)
			again := one[nativeclient.SendRetirement](t, effects)
			if again.Context != first.Context || again.Request.Change != first.Request.Change || again.Request.RequestID == first.Request.RequestID {
				t.Fatalf("the retirement went again as %+v after %+v", again, first)
			}
			none[nativeclient.Close](t, r.retirementAnswer(again, nil))
			if c := one[nativeclient.Close](t, r.step(nativeclient.PositionWritten{Now: r.now, Context: first.Context, Write: registered.Write})); c.Context != first.Context {
				t.Fatalf("closed %+v, want the old context's connection once its registration's write is durable", c)
			}
		})
		t.Run(string(code)+"/registered", func(t *testing.T) {
			t.Parallel()
			r, first := scopeRetirement(t)
			tail := one[nativeclient.SendTail](t, r.retirementAnswer(first, ref))
			effects := r.tailOK(tail.Request.RequestID, streamA, 3)
			none[nativeclient.SendRegistration](t, effects)
			none[nativeclient.ReportGap](t, effects)
			if again := one[nativeclient.SendRetirement](t, effects); again.Request.Change != first.Request.Change {
				t.Fatalf("the retirement went again as %+v, want change %s", again, first.Request.Change)
			}
		})
		t.Run(string(code)+"/end", func(t *testing.T) {
			t.Parallel()
			r, ids := sessionOf(t, "scope-n")
			one[nativeclient.SendFollow](t, r.follow(r.ctx, 1, extraTopic))
			effects := r.step(nativeclient.EndSession{Now: r.now})
			if ended := one[nativeclient.TopicsChanged](t, effects); !errors.Is(ended.Err, nativeclient.ErrEnding) {
				t.Fatalf("the pending follow ended as %+v, want ErrEnding", ended)
			}
			rets := all[nativeclient.SendRetirement](effects)
			if len(rets) != len(ids) {
				t.Fatalf("the end sent %d retirements, want %d", len(rets), len(ids))
			}
			for i, s := range rets {
				effects = r.retirementAnswer(s, ref)
				none[nativeclient.SendTail](t, effects)
				none[nativeclient.SendRegistration](t, effects)
				if i == len(rets)-1 {
					if report := wantEnd(t, effects); len(report.Retirements) != len(ids) {
						t.Fatalf("the end reported %+v", report.Retirements)
					}
				}
			}
		})
	}
}

// A whole-store recovery leaves every context of the session lost, so each one's tail answers an
// unknown challenge: each reports one context_unknown gap and then registers again once, with the
// follows it held, its committed follow among them. A second challenge of the same state, read at
// another time, while its report is with the host, reports nothing more. Catches: a recovery that
// loses a committed follow, or reports a context's gap twice.
func TestEveryLostContextRegistersAgainOnceWithItsHeldFollows(t *testing.T) {
	t.Parallel()
	r, ids := sessionOf(t, "scope-n", "scope-x")
	for i, cid := range ids {
		changed(t, r.followAnswer(one[nativeclient.SendFollow](t, r.follow(cid, uint64(i+1), extraTopic)), nil), uint64(i+1))
	}
	r.now = r.now.Add(nativeclient.DefaultHeartbeat)
	tails := map[string]string{}
	for _, cid := range ids {
		tails[cid] = one[nativeclient.SendTail](t, r.step(nativeclient.TimerFired{Now: r.now, Timer: nativeclient.Timer{Kind: nativeclient.TimerHeartbeat, Context: cid}})).Request.RequestID
	}
	for _, cid := range ids {
		effects := r.gone(cid, tails[cid], listenerwire.CatchupRefusalUnknown)
		none[nativeclient.SendRegistration](t, effects)
		gap := one[nativeclient.ReportGap](t, effects)
		if gap.Context != cid || gap.Gap.Context != cid {
			t.Fatalf("context %s reported %+v", cid, gap)
		}
		wantGap(t, gap.Gap, refusalOf(listenerwire.CatchupRefusalUnknown))
		r.now = r.now.Add(time.Second)
		effects = r.step(nativeclient.Subscribed{Now: r.now, Context: cid})
		effects = append(effects, r.gone(cid, one[nativeclient.SendTail](t, effects).Request.RequestID, listenerwire.CatchupRefusalUnknown)...)
		none[nativeclient.ReportGap](t, effects)
		none[nativeclient.SendRegistration](t, effects)
		reg := one[nativeclient.SendRegistration](t, r.hostOf(cid, gap.Ticket, nativeclient.HostApplied))
		if reg.Context != cid || !slices.Equal(reg.Request.Topics, []string{originTopic, extraTopic}) {
			t.Fatalf("context %s registered again as %+v", cid, reg)
		}
	}
}

// A stored part of a registration, a follow or an unfollow renews the answer wait of its pending
// attempt alone: the wait first armed passes with nothing sent, and the attempt goes again only at
// the renewed one; progress that names another attempt arms nothing. Catches: a machine that times
// out a change whose parts are still being stored, or that any request id renews.
func TestMachineContextPartProgressRenewsOnlyItsPendingAttempt(t *testing.T) {
	t.Parallel()
	for _, verb := range []listenerwire.CatchupVerb{listenerwire.CatchupVerbRegister, listenerwire.CatchupVerbFollow, listenerwire.CatchupVerbUnfollow} {
		t.Run(string(verb), func(t *testing.T) {
			t.Parallel()
			var r *rig
			var effects []nativeclient.Effect
			var request string
			var timer nativeclient.TimerKind
			if verb == listenerwire.CatchupVerbRegister {
				r = newRig(t, nil)
				effects = r.step(nativeclient.Subscribed{Now: r.now, Context: r.ctx})
				request = one[nativeclient.SendRegistration](t, effects).Request.RequestID
				timer = nativeclient.TimerRegistration
			} else {
				r = newRig(t, activatedAt(3))
				r.settle()
				effects = r.change(r.ctx, 1, verb, extraTopic)
				if verb == listenerwire.CatchupVerbFollow {
					request = one[nativeclient.SendFollow](t, effects).Request.RequestID
				} else {
					request = one[nativeclient.SendUnfollow](t, effects).Request.RequestID
				}
				timer = nativeclient.TimerChange
			}
			old := r.armedAt(effects, timer)
			r.now = r.now.Add(sessionPeriods.Retry)
			bad := r.step(nativeclient.ContextPartStored{Now: r.now, Context: r.ctx, RequestID: "another-attempt", Verb: verb})
			none[nativeclient.Arm](t, bad)
			progress := r.step(nativeclient.ContextPartStored{Now: r.now, Context: r.ctx, RequestID: request, Verb: verb})
			renewed := r.armedAt(progress, timer)
			if !renewed.After(old) {
				t.Fatalf("part progress left answer wait at %s, originally %s", renewed, old)
			}
			early := r.fire(timer, old)
			none[nativeclient.SendRegistration](t, early)
			none[nativeclient.SendFollow](t, early)
			none[nativeclient.SendUnfollow](t, early)
			retry := r.fire(timer, renewed)
			switch verb {
			case listenerwire.CatchupVerbRegister:
				one[nativeclient.SendRegistration](t, retry)
			case listenerwire.CatchupVerbFollow:
				one[nativeclient.SendFollow](t, retry)
			default:
				one[nativeclient.SendUnfollow](t, retry)
			}
		})
	}
}

// A registration ended by a NATS Services error 400 is never sent again, and it ends the change
// queued behind it and every later change of its context with the same error. Catches: a machine
// that retries a terminal registration, or leaves a change waiting on it.
func TestMachineTerminalRegistrationErrorStopsRetriesAndQueuedChanges(t *testing.T) {
	t.Parallel()
	r := newRig(t, nil)
	initial := r.step(nativeclient.Subscribed{Now: r.now, Context: r.ctx})
	req := one[nativeclient.SendRegistration](t, initial)
	none[nativeclient.SendFollow](t, r.follow(r.ctx, 1, extraTopic))
	refused := &nativeclient.ServiceRefused{Code: "bad_request"}
	effects := r.step(nativeclient.RegistrationAnswer{Now: r.now, Context: r.ctx, RequestID: req.Request.RequestID, Err: refused})
	if got := one[nativeclient.TopicsChanged](t, effects); !errors.Is(got.Err, refused) {
		t.Fatalf("queued change ended %+v, want terminal registration error", got)
	}
	none[nativeclient.SendRegistration](t, r.fire(nativeclient.TimerRegistration, r.armedAt(initial, nativeclient.TimerRegistration)))
	if got := one[nativeclient.TopicsChanged](t, r.follow(r.ctx, 2, extraTopic)); !errors.Is(got.Err, refused) {
		t.Fatalf("later change ended %+v, want terminal registration error", got)
	}
}

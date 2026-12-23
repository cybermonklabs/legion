package ciphertoken_test

import (
	"errors"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/ciphertoken"
)

// TestVerifierCarriesHeld (K3): an introspection answer that is active and held reaches both
// checks as Caller.Held, a held answer being a live one: it is kept in the cache as any live answer
// is, until its deadline (its introspection's send plus the validity it names), so a request and a
// heartbeat before that deadline read it from there, and the broker is asked again once the
// deadline has come, when its answer that the person is no longer held reaches the caller.
//
// Control: callerOf leaving Held false; the held answer reaches Verify not held and the test fails.
func TestVerifierCarriesHeld(t *testing.T) {
	rig := newRig(t)
	caller := newSigner(t)
	const token = "a-token-of-a-person-dispatch-holds"
	held := liveToken(caller.jkt, time.Hour)
	held.Held = true
	rig.broker.Says(token, held)
	validity := time.Duration(*held.ValidFor) * time.Second

	for request := range 2 {
		decided, err := rig.verifier.Verify(t.Context(), caller.at(resourcePath, token))
		if err != nil || !decided.Held || decided.Person != held.Person {
			t.Fatalf("Verify %d of a token the broker answers held = %+v, %v; want a caller for %s with Held set", request, decided, err, held.Person)
		}
	}
	if live, _, err := rig.verifier.LiveUntil(t.Context(), caller.at(resourcePath, token)); err != nil || !live.Held {
		t.Fatalf("LiveUntil of a token the broker answers held = %+v, %v; want Held set", live, err)
	}
	if rig.broker.Count() != 1 {
		t.Fatalf("two requests and a heartbeat cost %d introspections, want 1: the held answer is kept as any live one", rig.broker.Count())
	}

	released := held
	released.Held = false
	rig.broker.Says(token, released)
	rig.clock.advance(validity - time.Millisecond)
	if decided, err := rig.verifier.Verify(t.Context(), caller.at(resourcePath, token)); err != nil || !decided.Held || rig.broker.Count() != 1 {
		t.Fatalf("Verify before the held answer's deadline, after the broker released the person = %+v, %v after %d introspections; want the kept held answer and no new introspection",
			decided, err, rig.broker.Count())
	}
	rig.clock.advance(time.Millisecond)
	if decided, err := rig.verifier.Verify(t.Context(), caller.at(resourcePath, token)); err != nil || decided.Held || rig.broker.Count() != 2 {
		t.Fatalf("Verify at the held answer's deadline = %+v, %v after %d introspections; want the broker asked again and the caller not held",
			decided, err, rig.broker.Count())
	}
}

// TestVerifierKeepsNoNotHeldAnswerPastNotHeldUntil (K11, c-iap-deadline): an introspection answer
// that is live, not held and carries not_held_until reaches both checks as Caller.NotHeldUntil, a
// field that describes the answer and times nothing. The broker counts the answer's validity no
// later than that deadline: the whole seconds left to it. So the verifier keeps it until its own
// deadline, the send of its introspection plus that validity, which comes no later than
// not_held_until: a request a millisecond before, and a heartbeat, read the kept answer, and a
// request at it asks the broker again. The broker then answers the deadline passed
// (oauthwire.NotHeldUntilPassed) with no validity at all, which every check refuses
// ErrStandingLapsed, unavailable and not a refusal of the token, and never remembers. A held
// answer carrying a deadline is kept for its whole validity, past its not_held_until, as every
// held answer is, and is never lapsed: a hold is refused as held. A held answer that holds for no
// time is its token's expiry, never a lapse.
//
// Control: live reading no deadline (timedAnswer.check removed) admits the lapsed answer at the
// deadline, and the test fails naming it.
func TestVerifierKeepsNoNotHeldAnswerPastNotHeldUntil(t *testing.T) {
	rig := newRig(t)
	caller := newSigner(t)
	const token = "a-token-of-a-person-served-until-a-deadline"
	deadline := rig.clock.now().Truncate(time.Second).Add(3 * time.Second)
	served := liveToken(caller.jkt, time.Hour)
	served.NotHeldUntil = deadline.Unix()
	// The whole seconds left to the deadline, as the broker counts the answer's validity.
	left := int64(deadline.Sub(rig.clock.now()) / time.Second)
	served.ValidFor = new(left)
	rig.broker.Says(token, served)

	decided, err := rig.verifier.Verify(t.Context(), caller.at(resourcePath, token))
	if err != nil || decided.Held || !decided.NotHeldUntil.Equal(deadline) {
		t.Fatalf("Verify of a token the broker serves until %v = %+v, %v; want a caller not held, until that deadline", deadline, decided, err)
	}
	rig.clock.advance(time.Duration(left)*time.Second - time.Millisecond)
	decided, err = rig.verifier.Verify(t.Context(), caller.at(resourcePath, token))
	if err != nil || !decided.NotHeldUntil.Equal(deadline) || rig.broker.Count() != 1 {
		t.Fatalf("Verify a millisecond before the answer's deadline = %+v, %v after %d introspections; want the kept answer and 1 introspection",
			decided, err, rig.broker.Count())
	}
	if live, _, err := rig.verifier.LiveUntil(t.Context(), caller.at(resourcePath, token)); err != nil || !live.NotHeldUntil.Equal(deadline) || rig.broker.Count() != 1 {
		t.Fatalf("LiveUntil a millisecond before the answer's deadline = %+v, %v after %d introspections; want the kept answer and 1 introspection", live, err, rig.broker.Count())
	}
	lapsed := served
	lapsed.NotHeldUntil, lapsed.ValidFor = oauthwire.NotHeldUntilPassed, new(int64(0))
	rig.broker.Says(token, lapsed)
	rig.clock.advance(time.Millisecond)
	decided, err = rig.verifier.Verify(t.Context(), caller.at(resourcePath, token))
	if !errors.Is(err, ciphertoken.ErrStandingLapsed) || !errors.Is(err, ciphertoken.ErrBrokerUnreachable) || errors.Is(err, ciphertoken.ErrNotActive) || rig.broker.Count() != 2 {
		t.Fatalf("Verify at the answer's deadline = %+v, %v after %d introspections; want the broker asked again and its lapsed answer ErrStandingLapsed, unavailable and no refusal",
			decided, err, rig.broker.Count())
	}
	if _, _, err := rig.verifier.LiveUntil(t.Context(), caller.at(resourcePath, token)); !errors.Is(err, ciphertoken.ErrStandingLapsed) || rig.broker.Count() != 3 {
		t.Fatalf("LiveUntil of the lapsed answer = %v after %d introspections; want ErrStandingLapsed from an introspection of its own: a lapsed answer is never remembered", err, rig.broker.Count())
	}

	const heldToken = "a-held-token-carrying-a-deadline"
	held := liveToken(caller.jkt, time.Hour)
	held.Held, held.NotHeldUntil = true, rig.clock.now().Add(2*time.Second).Unix()
	rig.broker.Says(heldToken, held)
	if decided, err := rig.verifier.Verify(t.Context(), caller.at(resourcePath, heldToken)); err != nil || !decided.Held || rig.broker.Count() != 4 {
		t.Fatalf("Verify of a held token carrying a deadline = %+v, %v after %d introspections; want held and 4 introspections", decided, err, rig.broker.Count())
	}
	rig.clock.advance(time.Duration(*held.ValidFor)*time.Second - time.Millisecond)
	if decided, err := rig.verifier.Verify(t.Context(), caller.at(resourcePath, heldToken)); err != nil || !decided.Held || rig.broker.Count() != 4 {
		t.Fatalf("Verify of the held token past its not_held_until, before its answer's deadline = %+v, %v after %d introspections; want the kept held answer, never lapsed",
			decided, err, rig.broker.Count())
	}
	const expiringHeldToken = "a-held-token-whose-answer-holds-for-no-time"
	expiring := held
	expiring.ValidFor = new(int64(0))
	rig.broker.Says(expiringHeldToken, expiring)
	if _, err := rig.verifier.Verify(t.Context(), caller.at(resourcePath, expiringHeldToken)); !errors.Is(err, ciphertoken.ErrExpiring) || errors.Is(err, ciphertoken.ErrStandingLapsed) {
		t.Fatalf("Verify of a held answer that holds for no time = %v, want ErrExpiring and no lapse", err)
	}
}

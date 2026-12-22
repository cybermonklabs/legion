package hold_test

import (
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/hold"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess/projectaccesstest"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
)

const lapsedReason = "Dispatch's answer that they are not held has passed its deadline, or Dispatch has never confirmed them"

// wantUncheckable fails t unless err is hold.ErrUncheckable alone, naming person, saying reason in
// hold.Reason's words, and the check answered no deadline.
func wantUncheckable(t *testing.T, until time.Time, err error, person, reason, when string) {
	t.Helper()
	if !errors.Is(err, hold.ErrUncheckable) || errors.Is(err, hold.ErrHeld) || !strings.Contains(err.Error(), person) || hold.Reason(err) != reason || !until.IsZero() {
		t.Fatalf("CheckUntil(%s) %s = %v, %v (reason %q); want hold.ErrUncheckable naming them, saying %q, and no deadline", person, when, until, err, hold.Reason(err), reason)
	}
}

// wantServedUntil fails t unless the check served person and answered deadline.
func wantServedUntil(t *testing.T, until time.Time, err error, person string, deadline time.Time, when string) {
	t.Helper()
	if err != nil || !until.Equal(deadline) {
		t.Fatalf("CheckUntil(%s) %s = %v, %v; want served until %v", person, when, until, err, deadline)
	}
}

// TestHoldGateEnforcesNotHeldUntil: Dispatch's answer that a person is not held,
// with a deadline (not_held_until), serves until the gate's clock reaches that deadline and not at
// it, whether the answer is fresh, cached or kept. Just before it the check serves ada and answers
// the deadline. At it and past it, with the same answer still in the 30-second cache, the check is
// hold.ErrUncheckable, saying the answer passed its deadline, logged as nothing served. A fresh
// answer whose deadline has passed is the same, and so is Dispatch's unavailable answer, whose
// not_held_until is its as_of. Once Dispatch cannot be asked, the answer person_standing keeps,
// deadline included, is the same too. A new active answer with a later deadline serves again.
//
// Controls: the gate renewing a cached answer's deadline (reading it from when the answer was
// asked, not from Dispatch's not_held_until), or serving a kept not-held answer past its deadline;
// either serves ada at or past the deadline, and the test fails naming that step.
func TestHoldGateEnforcesNotHeldUntil(t *testing.T) {
	ctx := t.Context()
	st := storetest.Open(t)
	dispatch := projectaccesstest.NewServer(t, nil, map[string]string{ada: projectaccess.MemberFull})
	r := newRig(dispatch.URL, dispatch.Account, st)
	deadline := r.clock.Now().Add(10 * time.Second)
	dispatch.SetNotHeldUntil(ada, deadline)

	r.clock.Advance(10*time.Second - time.Millisecond)
	until, err := r.gate.CheckUntil(ctx, ada)
	wantServedUntil(t, until, err, ada, deadline, "a millisecond before not_held_until, from Dispatch's answer")
	r.clock.Advance(time.Millisecond)
	until, err = r.gate.CheckUntil(ctx, ada)
	wantUncheckable(t, until, err, ada, lapsedReason, "at not_held_until, the answer still cached")
	r.clock.Advance(time.Second)
	until, err = r.gate.CheckUntil(ctx, ada)
	wantUncheckable(t, until, err, ada, lapsedReason, "a second past not_held_until, the answer still cached")
	if calls := dispatch.Calls(); calls != 1 {
		t.Fatalf("three checks inside the cache's thirty seconds asked Dispatch %d times, want 1: the cached answer is what was judged", calls)
	}
	if _, _, kept, found := standingUntil(t, st, ada); !found || kept == nil || !kept.Equal(deadline) {
		t.Fatalf("person_standing for %s keeps the deadline %v (found %t), want %v", ada, kept, found, deadline)
	}

	r.clock.Advance(projectaccess.CacheTTL)
	until, err = r.gate.CheckUntil(ctx, ada)
	wantUncheckable(t, until, err, ada, lapsedReason, "from a fresh answer whose not_held_until has passed")
	if calls := dispatch.Calls(); calls != 2 {
		t.Fatalf("the check after the cache lapsed asked Dispatch %d times in all, want 2", calls)
	}

	asOf := r.clock.Now().Format(time.RFC3339Nano)
	unavailable := newRig(answering(t, http.StatusOK, `{"person":"`+ada+`","member_kind":"full","member_kind_as_of":"`+asOf+`","held":false,"as_of":"`+asOf+`","not_held_until":"`+asOf+`"}`),
		projectaccesstest.StaticAccount("token"), storetest.Open(t))
	unavailable.clock.Advance(r.clock.Now().Sub(unavailable.clock.Now()))
	until, err = unavailable.gate.CheckUntil(ctx, ada)
	wantUncheckable(t, until, err, ada, lapsedReason, "from Dispatch's unavailable answer, not_held_until equal to as_of")

	dispatch.SetDown(true)
	r.clock.Advance(projectaccess.CacheTTL)
	until, err = r.gate.CheckUntil(ctx, ada)
	wantUncheckable(t, until, err, ada, lapsedReason, "with Dispatch stopped, from the kept answer whose not_held_until has passed")
	if warned := r.logs.at(slog.LevelWarn, servedWarning, ada); len(warned) != 0 {
		t.Fatalf("refusing %s on a kept answer past its deadline logged %+v, want no line saying she was served", ada, warned)
	}

	renewed := r.clock.Now().Add(24 * time.Hour)
	dispatch.SetNotHeldUntil(ada, renewed)
	dispatch.SetDown(false)
	r.clock.Advance(5 * time.Second)
	until, err = r.gate.CheckUntil(ctx, ada)
	wantServedUntil(t, until, err, ada, renewed, "once Dispatch answers a new active answer with a later deadline")
}

// TestHoldGateReadsAnUnavailableAnswerByDispatchsTimes: Dispatch answers a
// person it cannot confirm with
// not_held_until equal to as_of, both its database's time. The gate reads that from the answer's
// two times, whatever its own clock says: with the broker's clock five minutes behind Dispatch's,
// the unavailable answer is hold.ErrUncheckable fresh and, Dispatch stopped, kept. A not-held
// answer whose deadline is ahead of its as_of is still judged by the gate's clock: under the same
// skew it is served until that deadline, which the gate answers.
//
// Control: judge the unavailable answer by the gate's clock alone (as before); the broker behind
// Dispatch serves ada until her as_of, and the test fails naming the fresh answer.
func TestHoldGateReadsAnUnavailableAnswerByDispatchsTimes(t *testing.T) {
	ctx := t.Context()
	databaseURL := storetest.URL(t)
	st := openStore(t, databaseURL)
	// Every rig's clock starts at the same instant: Dispatch's as_of is five minutes after it.
	asOf := newRig("http://127.0.0.1:1", projectaccesstest.StaticAccount("token"), st).clock.Now().Add(5 * time.Minute)
	answer := func(until time.Time) string {
		return `{"person":"` + ada + `","member_kind":"full","member_kind_as_of":"` + asOf.Format(time.RFC3339Nano) + `","held":false,"as_of":"` + asOf.Format(time.RFC3339Nano) +
			`","not_held_until":"` + until.Format(time.RFC3339Nano) + `"}`
	}

	unavailable := newRig(answering(t, http.StatusOK, answer(asOf)), projectaccesstest.StaticAccount("token"), st)
	until, err := unavailable.gate.CheckUntil(ctx, ada)
	wantUncheckable(t, until, err, ada, lapsedReason, "from Dispatch's unavailable answer, the broker's clock five minutes behind its as_of")
	if _, kept, keptUntil, found := standingUntil(t, st, ada); !found || !kept.Equal(asOf) || keptUntil == nil || !keptUntil.Equal(asOf) {
		t.Fatalf("person_standing for %s keeps as_of %v and deadline %v (found %t), want both %v", ada, kept, keptUntil, found, asOf)
	}

	stopped := newRig(answering(t, http.StatusServiceUnavailable, ""), projectaccesstest.StaticAccount("token"), openStore(t, databaseURL))
	until, err = stopped.gate.CheckUntil(ctx, ada)
	wantUncheckable(t, until, err, ada, lapsedReason, "with Dispatch stopped, from the kept unavailable answer, the broker's clock five minutes behind its as_of")

	ahead := asOf.Add(24 * time.Hour)
	served := newRig(answering(t, http.StatusOK, answer(ahead)), projectaccesstest.StaticAccount("token"), storetest.Open(t))
	until, err = served.gate.CheckUntil(ctx, ada)
	wantServedUntil(t, until, err, ada, ahead, "from a not-held answer whose deadline is 24 hours after its as_of, the broker's clock behind")
}

// TestHoldGateKeepsAHeldAnswerPastItsDeadline: a held answer is hold.ErrHeld
// before and after any deadline, fresh or kept, and never hold.ErrUncheckable. Ada, not held until
// T, is then held by Dispatch: her check past T is held from Dispatch's answer and, Dispatch
// stopped, from the answer person_standing keeps, at this gate and at a new one. A held answer that
// carries a not_held_until already past, which Dispatch never sends, and a kept held row with one,
// are held too, and the check answers no deadline for any of them.
//
// Control: the gate judging the deadline before whether the answer is held (a held person answered
// unavailable once a deadline passes); the held answers carrying a past deadline answer
// hold.ErrUncheckable, and the test fails naming them.
func TestHoldGateKeepsAHeldAnswerPastItsDeadline(t *testing.T) {
	ctx := t.Context()
	st := storetest.Open(t)
	dispatch := projectaccesstest.NewServer(t, nil, map[string]string{ada: projectaccess.MemberFull})
	r := newRig(dispatch.URL, dispatch.Account, st)
	deadline := r.clock.Now().Add(10 * time.Second)
	dispatch.SetNotHeldUntil(ada, deadline)
	until, err := r.gate.CheckUntil(ctx, ada)
	wantServedUntil(t, until, err, ada, deadline, "before Dispatch holds her")

	held := func(g *hold.Gate, person, when string) {
		t.Helper()
		until, err := g.CheckUntil(ctx, person)
		if !isHeld(err) || !until.IsZero() {
			t.Fatalf("CheckUntil(%s) %s = %v, %v; want hold.ErrHeld alone and no deadline", person, when, until, err)
		}
	}
	dispatch.SetHeld(ada, true)
	r.clock.Advance(projectaccess.CacheTTL)
	held(r.gate, ada, "past her old not_held_until, from Dispatch's held answer")
	dispatch.SetDown(true)
	r.clock.Advance(projectaccess.CacheTTL)
	held(r.gate, ada, "with Dispatch stopped, from the kept held answer")
	held(newRig(dispatch.URL, dispatch.Account, st).gate, ada, "at a new gate, Dispatch stopped")

	wire := newRig(answering(t, http.StatusOK, `{"person":"`+carol+`","member_kind":"full","member_kind_as_of":"2026-11-15T00:00:00Z","held":true,"as_of":"2026-11-15T00:00:00Z","not_held_until":"2026-11-15T00:00:01Z"}`),
		projectaccesstest.StaticAccount("token"), st)
	held(wire.gate, carol, "from a held answer carrying a not_held_until already past")
	at := time.Date(2026, 11, 15, 0, 0, 0, 0, time.UTC)
	if _, err := st.KeepPersonAnswer(ctx, dave, projectaccess.MemberFull, at, new(true), at, new(at.Add(time.Second))); err != nil {
		t.Fatal(err)
	}
	stopped := newRig(answering(t, http.StatusServiceUnavailable, `{"code":"UNAVAILABLE","error":"down"}`), projectaccesstest.StaticAccount("token"), st)
	held(stopped.gate, dave, "with Dispatch stopped, from a kept held row carrying a not_held_until already past")
}

// TestHoldGateDeadlineSurvivesARestart: the deadline is kept in person_standing with its answer,
// so a new gate over the same database, Dispatch stopped, serves a kept not-held answer until
// its deadline and not at it, and still refuses a kept held answer.
//
// Control: the client writing no deadline to person_standing (KeepPersonAnswer handed none); the
// new gate serves ada past her deadline, and the test fails naming her.
func TestHoldGateDeadlineSurvivesARestart(t *testing.T) {
	ctx := t.Context()
	databaseURL := storetest.URL(t)
	dispatch := projectaccesstest.NewServer(t, nil, map[string]string{ada: projectaccess.MemberFull, bob: projectaccess.MemberFull})
	first := newRig(dispatch.URL, dispatch.Account, openStore(t, databaseURL))
	deadline := first.clock.Now().Add(10 * time.Second)
	dispatch.SetNotHeldUntil(ada, deadline)
	dispatch.SetHeld(bob, true)
	until, err := first.gate.CheckUntil(ctx, ada)
	wantServedUntil(t, until, err, ada, deadline, "at the first gate, from Dispatch's answer")
	if err := first.gate.Check(ctx, bob); !isHeld(err) {
		t.Fatalf("Check(%s) at the first gate = %v, want hold.ErrHeld", bob, err)
	}
	dispatch.SetDown(true)

	second := newRig(dispatch.URL, dispatch.Account, openStore(t, databaseURL))
	second.clock.Advance(10*time.Second - time.Millisecond)
	until, err = second.gate.CheckUntil(ctx, ada)
	wantServedUntil(t, until, err, ada, deadline, "at a new gate, Dispatch stopped, a millisecond before the kept not_held_until")
	second.clock.Advance(time.Millisecond)
	until, err = second.gate.CheckUntil(ctx, ada)
	wantUncheckable(t, until, err, ada, lapsedReason, "at a new gate, Dispatch stopped, at the kept not_held_until")
	if err := second.gate.Check(ctx, bob); !isHeld(err) {
		t.Fatalf("Check(%s) at a new gate, Dispatch stopped = %v, want hold.ErrHeld from the kept answer", bob, err)
	}
	if err := second.gate.Check(ctx, carol); err != nil {
		t.Fatalf("Check(%s) at a new gate with no kept answer = %v, want served unchecked", carol, err)
	}
}

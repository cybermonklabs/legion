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

func wantUncheckable(t *testing.T, until time.Time, err error, person, reason, when string) {
	t.Helper()
	if !errors.Is(err, hold.ErrUncheckable) || errors.Is(err, hold.ErrHeld) || !strings.Contains(err.Error(), person) || hold.Reason(err) != reason || !until.IsZero() {
		t.Fatalf("CheckUntil(%s) %s = %v, %v (reason %q); want hold.ErrUncheckable naming them, saying %q, and no deadline", person, when, until, err, hold.Reason(err), reason)
	}
}

func wantServedUntil(t *testing.T, until time.Time, err error, person string, deadline time.Time, when string) {
	t.Helper()
	if err != nil || !until.Equal(deadline) {
		t.Fatalf("CheckUntil(%s) %s = %v, %v; want served until %v", person, when, until, err, deadline)
	}
}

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
	r.awaitKept(t)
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

func TestHoldGateReadsAnUnavailableAnswerByDispatchsTimes(t *testing.T) {
	ctx := t.Context()
	databaseURL := storetest.URL(t)
	st := openStore(t, databaseURL)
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

func TestHoldGateKeepsALegacyDeadlineWithoutReplacingStanding(t *testing.T) {
	asOf := rigStart
	deadline := asOf.Add(time.Second)
	answer := func(until time.Time) string {
		return `{"person":"` + ada + `","member_kind":"full","held":false,"as_of":"` + asOf.Format(time.RFC3339Nano) +
			`","not_held_until":"` + until.Format(time.RFC3339Nano) + `"}`
	}
	t.Run("an expired answer without saved standing", func(t *testing.T) {
		st := storetest.Open(t)
		r := newRig(answering(t, http.StatusOK, answer(asOf)), projectaccesstest.StaticAccount("token"), st)
		until, err := r.gate.CheckUntil(t.Context(), ada)
		wantUncheckable(t, until, err, ada, lapsedReason, "from a legacy answer that expired at its read")
	})
	t.Run("a live answer without saved standing", func(t *testing.T) {
		st := storetest.Open(t)
		r := newRig(answering(t, http.StatusOK, answer(deadline)), projectaccesstest.StaticAccount("token"), st)
		until, err := r.gate.CheckUntil(t.Context(), ada)
		wantServedUntil(t, until, err, ada, deadline, "from a legacy answer with a live deadline")
		if _, _, _, found := standingUntil(t, st, ada); found {
			t.Fatal("the legacy answer wrote a standing row")
		}
	})
	t.Run("a live answer with a saved hold", func(t *testing.T) {
		st := storetest.Open(t)
		before := asOf.Add(-time.Second)
		if _, err := st.KeepPersonAnswer(t.Context(), ada, projectaccess.MemberFull, before, new(true), before, nil, 0); err != nil {
			t.Fatal(err)
		}
		r := newRig(answering(t, http.StatusOK, answer(deadline)), projectaccesstest.StaticAccount("token"), st)
		if until, err := r.gate.CheckUntil(t.Context(), ada); !isHeld(err) || !until.IsZero() {
			t.Fatalf("a legacy answer against a saved hold returned until=%v and %v; want held with no deadline", until, err)
		}
	})
}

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
	if _, err := st.KeepPersonAnswer(ctx, dave, projectaccess.MemberFull, at, new(true), at, new(at.Add(time.Second)), 0); err != nil {
		t.Fatal(err)
	}
	stopped := newRig(answering(t, http.StatusServiceUnavailable, `{"code":"UNAVAILABLE","error":"down"}`), projectaccesstest.StaticAccount("token"), st)
	held(stopped.gate, dave, "with Dispatch stopped, from a kept held row carrying a not_held_until already past")
}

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
	first.awaitKept(t)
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

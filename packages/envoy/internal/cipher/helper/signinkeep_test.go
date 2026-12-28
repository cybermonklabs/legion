//go:build linux

package helper

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const keepEvery = 20 * time.Millisecond

type keepingSignIns struct {
	fake *clocktest.Fake
	asks func() int
	stop context.CancelFunc
	due  time.Time
}

func startKeeping(t *testing.T, b *Broker, signIns *stubSignIns) *keepingSignIns {
	t.Helper()
	fake, ok := b.Clock.(*clocktest.Fake)
	if !ok {
		t.Fatalf("startKeeping needs a Broker on a clocktest.Fake (machineIdentityBrokerOn), got %T", b.Clock)
	}
	const firstTradeBound = 10 * time.Millisecond
	b.SignIns = signIns
	b.signInKeepEvery = keepEvery
	b.startRefreshBound = firstTradeBound
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	signIns.mu.Lock()
	signIns.calls = 0
	signIns.mu.Unlock()
	t0 := fake.Now()
	started := make(chan error, 1)
	go func() { started <- b.Start(ctx) }()
	due := t0.Add(keepEvery)
	fake.AwaitArmedAt(t, "the keeper's first tick", due)
	fireArmedAt(t, fake, t0.Add(firstTradeBound), "Start's bound on its first identity trade")
	if err := testwait.Receive(t, "Start's return", started); err != nil {
		t.Fatalf("Start: %v", err)
	}
	return &keepingSignIns{
		fake: fake,
		asks: func() int {
			signIns.mu.Lock()
			defer signIns.mu.Unlock()
			return signIns.calls
		},
		stop: cancel,
		due:  due,
	}
}

func (k *keepingSignIns) tick(t *testing.T, n int) {
	t.Helper()
	for range n {
		fireArmedAt(t, k.fake, k.due, "the keeper's tick")
		k.due = k.due.Add(keepEvery)
	}
	k.fake.AwaitArmedAt(t, "the keeper's tick after the pass", k.due)
}

func asksOnTicks(t *testing.T, k *keepingSignIns, n int, why string) {
	t.Helper()
	before := k.asks()
	k.tick(t, n)
	if got := k.asks() - before; got != n {
		t.Fatalf("%s: got %d asks over %d ticks; want %d", why, got, n, n)
	}
}

func asksStop(t *testing.T, k *keepingSignIns, why string) {
	t.Helper()
	settled := k.asks()
	k.tick(t, 10)
	if after := k.asks(); after != settled {
		t.Fatalf("the helper asked for the sign-in %d more times %s; want no ask", after-settled, why)
	}
}

func stopAndHold(t *testing.T, k *keepingSignIns, why string) {
	t.Helper()
	settled := k.asks()
	k.stop()
	testwait.Until(t, "the keeper to stop its next tick "+why, func() ([]time.Time, bool) {
		armed := k.fake.Armed()
		return armed, !slices.ContainsFunc(armed, k.due.Equal)
	})
	if after := k.asks(); after != settled {
		t.Fatalf("the helper asked for the sign-in %d more times %s; want no ask", after-settled, why)
	}
	k.fake.Advance(10 * keepEvery)
	if after := k.asks(); after != settled {
		t.Fatalf("the helper asked for the sign-in %d more times %s; want no ask", after-settled, why)
	}
}

func TestAHelperAsksForItsSignInOnATickAndStopsWithItsContext(t *testing.T) {
	t.Parallel()
	f := newEnrolBroker(t)
	fake := clocktest.New(time.Now())
	b, _, _ := machineIdentityBrokerOn(t, f, fake)
	ada := signedIn(t, f, "ada@example.com", "credential-of-adas-sign-in")
	signIns := &stubSignIns{authority: ada, onBox: ada}
	b.SignIns = signIns
	if _, _, err := b.EnrollIdentity(context.Background(), identity{RuntimeID: "example-host:1234:77", Thumbprint: "thumbprint-of-the-session-key"}); err != nil {
		t.Fatal(err)
	}
	signIns.mu.Lock()
	signIns.authority, signIns.err = nil, errors.New("the broker is not serving")
	signIns.mu.Unlock()
	k := startKeeping(t, b, signIns)
	asksOnTicks(t, k, 3, "three asks for the sign-in, each after a failed one")
	stopAndHold(t, k, "after its context ended")
}

func TestAHelperTradesItsSignInOnlyWhileAnEnrollmentMayStandUnderIt(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	t.Run("nothing enrolled", func(t *testing.T) {
		f := newEnrolBroker(t)
		fake := clocktest.New(time.Now())
		b, _, _ := machineIdentityBrokerOn(t, f, fake)
		k := startKeeping(t, b, &stubSignIns{authority: signedIn(t, f, "ada@example.com", "credential-of-adas-sign-in")})
		asksStop(t, k, "with nothing enrolled")
		if n := k.asks(); n != 0 {
			t.Fatalf("the helper asked for the sign-in %d times with nothing enrolled; want none", n)
		}
	})
	t.Run("a session enrolled under this machine", func(t *testing.T) {
		f := newEnrolBroker(t)
		fake := clocktest.New(time.Now())
		b, _, _ := machineIdentityBrokerOn(t, f, fake)
		signIns := &stubSignIns{}
		b.SignIns = signIns
		if _, _, err := b.EnrollIdentity(ctx, identity{RuntimeID: "example-host:1234:77", Thumbprint: "thumbprint-of-the-session-key"}); err != nil {
			t.Fatal(err)
		}
		signIns.mu.Lock()
		signIns.authority = signedIn(t, f, "ada@example.com", "credential-of-adas-sign-in")
		signIns.mu.Unlock()
		k := startKeeping(t, b, signIns)
		asksStop(t, k, "for a session enrolled under this machine's own credential")
		if n := k.asks(); n != 0 {
			t.Fatalf("the helper asked for the sign-in %d times for a session enrolled under this machine; want none", n)
		}
	})
	t.Run("a session enrolled under the sign-in", func(t *testing.T) {
		f := newEnrolBroker(t)
		fake := clocktest.New(time.Now())
		b, _, _ := machineIdentityBrokerOn(t, f, fake)
		signIns := &stubSignIns{authority: signedIn(t, f, "ada@example.com", "credential-of-adas-sign-in")}
		b.SignIns = signIns
		id, _, err := b.EnrollIdentity(ctx, identity{RuntimeID: "example-host:1234:77", Thumbprint: "thumbprint-of-the-session-key"})
		if err != nil {
			t.Fatal(err)
		}
		k := startKeeping(t, b, signIns)
		asksOnTicks(t, k, 3, "three asks while the session stands under the sign-in")
		if err := b.Revoke(ctx, id); err != nil {
			t.Fatal(err)
		}
		asksStop(t, k, "after the session's enrollment was revoked")
	})
}

func TestSignInHoldsCountWhatMayStandUnderTheSignIn(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 25, 9, 0, 0, 0, time.UTC)
	var holds signInHolds
	if holds.needed(now) {
		t.Fatal("nothing enrolled is needed")
	}
	holds.session("machine-session", now.Add(15*time.Minute), false)
	holds.renewed("machine-session", now.Add(30*time.Minute))
	if holds.needed(now) {
		t.Fatal("a session this helper enrolled under its own machine credential is needed")
	}
	holds.renewed("inherited-session", now.Add(15*time.Minute))
	if !holds.needed(now) {
		t.Fatal("a session this helper renews without having enrolled it is not needed; it may stand under the sign-in")
	}
	if holds.needed(now.Add(20 * time.Minute)) {
		t.Fatal("a session whose lease has run out is needed")
	}
	holds.ended("inherited-session")
	if holds.needed(now) {
		t.Fatal("a session whose enrollment ended is still needed")
	}
}

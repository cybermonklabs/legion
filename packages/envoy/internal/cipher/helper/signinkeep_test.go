// packages/envoy/internal/cipher/helper/signinkeep_test.go
//go:build linux

// A helper that proves an identity of its own, with a person signed in on the box, keeps the
// sign-in's launcher credential live while an enrollment it made or renews may stand under it:
// the broker renews a session enrolled under a sign-in only while that credential is live, and it
// expires an hour after each trade. It trades nothing while nothing may stand under it, so the
// sign-in's "last used" on Dispatch says whether the box is in use. Like enrolauthority_test.go's,
// these drive the Broker directly: no unix socket and no pidfd.

package helper

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/proof"
	"github.com/cybermonklabs/legion/packages/envoy/internal/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

// keepEvery is the tick these tests give keepSignIns.
const keepEvery = 20 * time.Millisecond

// keepingSignIns is a keeper a row started (startKeeping): the fake its Broker's timers run on, a
// reading of how often it has asked its SignIns, the stop of its context, and due, the moment of
// the keeper's next tick on fake.
type keepingSignIns struct {
	fake *clocktest.Fake
	asks func() int
	stop context.CancelFunc
	due  time.Time
}

// startKeeping starts b with a short tick on b's own clock, the clocktest.Fake that
// machineIdentityBrokerOn gave it. Start returns only once startIdentity's bound on its first
// identity trade fires, since the fixture's identity reads a token file no row writes, so
// startKeeping fires that bound on the fake, once the keeper's first tick is armed: keepSignIns
// starts before startIdentity, and its ticker reads t0, since nothing has moved the fake. The
// keeper then waits for its first tick, which the row fires.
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

// tick fires the keeper's next n ticks, one at a time, and returns once the pass of the last one
// has ended: the ticker arms each tick only once the pass before it is done (clock.Ticker), so
// the next tick armed says the last pass ended, whether it asked or not.
func (k *keepingSignIns) tick(t *testing.T, n int) {
	t.Helper()
	for range n {
		fireArmedAt(t, k.fake, k.due, "the keeper's tick")
		k.due = k.due.Add(keepEvery)
	}
	k.fake.AwaitArmedAt(t, "the keeper's tick after the pass", k.due)
}

// asksOnTicks fails t, saying why, unless the keeper asks exactly once a tick over its next n.
func asksOnTicks(t *testing.T, k *keepingSignIns, n int, why string) {
	t.Helper()
	before := k.asks()
	k.tick(t, n)
	if got := k.asks() - before; got != n {
		t.Fatalf("%s: got %d asks over %d ticks; want %d", why, got, n, n)
	}
}

// asksStop fails t unless the keeper, still running, asks nothing over ten ended passes.
func asksStop(t *testing.T, k *keepingSignIns, why string) {
	t.Helper()
	settled := k.asks()
	k.tick(t, 10)
	if after := k.asks(); after != settled {
		t.Fatalf("the helper asked for the sign-in %d more times %s; want no ask", after-settled, why)
	}
}

// stopAndHold stops the keeper and fails t on an ask made while it stops or after. The count is
// read before the stop, after the last tick's pass has ended and with the fake still, so no tick
// can come between the two; the stop is read from the keeper's next tick leaving what is armed
// (its loop returned and stopped its ticker); then ten ticks' time passes on the fake.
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

// TestAHelperAsksForItsSignInOnATickAndStopsWithItsContext: with a box enrolled under the
// sign-in, the helper asks SignIns for the sign-in's credential on every tick, which is what
// trades it again before it lapses, with no enrolment needed; an ask that fails, the sign-in still
// on the box and the broker not serving, is asked again at the next tick, and keeps the box's
// record; and no ask comes once the helper's context has ended.
func TestAHelperAsksForItsSignInOnATickAndStopsWithItsContext(t *testing.T) {
	t.Parallel()
	f := newEnrolBroker(t)
	fake := clocktest.New(time.Now())
	b, _, _ := machineIdentityBrokerOn(t, f, fake)
	ada := signedIn(t, f, "ada@example.com", "credential-of-adas-sign-in")
	signIns := &stubSignIns{authority: ada, onBox: ada}
	b.SignIns = signIns
	if _, _, err := b.EnrollSessionKey(context.Background(), "example-host:1234:77", "thumbprint-of-the-box-key", nil, nil); err != nil {
		t.Fatal(err)
	}
	signIns.mu.Lock()
	signIns.authority, signIns.err = nil, errors.New("the broker is not serving")
	signIns.mu.Unlock()
	k := startKeeping(t, b, signIns)
	asksOnTicks(t, k, 3, "three asks for the sign-in, each after a failed one")
	stopAndHold(t, k, "after its context ended")
}

// TestAHelperTradesItsSignInOnlyWhileAnEnrollmentMayStandUnderIt: each trade of the sign-in moves
// its "last used" on Dispatch's sign-ins page, so the helper asks for it only while an enrollment
// may stand under it. Rows: nothing enrolled, so no ask; a session of the helper's own enrolled
// under this machine's credential before the person signed in, which no trade of a sign-in keeps,
// so no ask; a session enrolled under the sign-in, asked for until its revoke; and a box a
// launcher enrolled under the sign-in, which renews with its own key and tells the helper
// nothing, asked for by the helper started after it, until it is unenrolled.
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
	t.Run("a box enrolled under this machine", func(t *testing.T) {
		f := newEnrolBroker(t)
		fake := clocktest.New(time.Now())
		b, _, _ := machineIdentityBrokerOn(t, f, fake)
		signIns := &stubSignIns{}
		b.SignIns = signIns
		if _, _, err := b.EnrollSessionKey(ctx, "example-host:1234:77", "thumbprint-of-the-box-key", nil, nil); err != nil {
			t.Fatal(err)
		}
		signIns.mu.Lock()
		signIns.authority = signedIn(t, f, "ada@example.com", "credential-of-adas-sign-in")
		signIns.mu.Unlock()
		k := startKeeping(t, b, signIns)
		asksStop(t, k, "for a box enrolled under this machine's own credential")
		if n := k.asks(); n != 0 {
			t.Fatalf("the helper asked for the sign-in %d times for a box enrolled under this machine; want none", n)
		}
	})
	t.Run("a box enrolled under the sign-in, across a restart", func(t *testing.T) {
		f := newEnrolBroker(t)
		file := SignInBoxesPath(filepath.Join(t.TempDir(), "sessions.json"))
		person := signedIn(t, f, "ada@example.com", "credential-of-adas-sign-in")
		// The first helper starts with nobody signed in, so it holds no sign-in for want of a
		// record and starts one; the person signs in, and a launcher enrols a box under them.
		firstClock := clocktest.New(time.Now())
		first, _, _ := machineIdentityBrokerOn(t, f, firstClock)
		first.SignInBoxesFile = file
		signIns := &stubSignIns{}
		firstKeeper := startKeeping(t, first, signIns)
		signIns.mu.Lock()
		signIns.authority = person
		signIns.mu.Unlock()
		id, _, err := first.EnrollSessionKey(ctx, "example-host:1234:77", "thumbprint-of-the-box-key", nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		if info, err := os.Stat(file); err != nil || info.Mode().Perm() != 0o600 {
			t.Fatalf("the record of the box: %v, %v; want a file only its owner reads", info, err)
		}
		firstKeeper.stop()

		againClock := clocktest.New(time.Now())
		again, _, _ := machineIdentityBrokerOn(t, f, againClock)
		again.SignInBoxesFile = file
		againKeeper := startKeeping(t, again, &stubSignIns{authority: person})
		asksOnTicks(t, againKeeper, 3, "three asks for the box the helper before enrolled")
		if err := again.Revoke(ctx, id); err != nil {
			t.Fatal(err)
		}
		asksStop(t, againKeeper, "after the box was unenrolled")
		againKeeper.stop()

		lastClock := clocktest.New(time.Now())
		last, _, _ := machineIdentityBrokerOn(t, f, lastClock)
		last.SignInBoxesFile = file
		lastKeeper := startKeeping(t, last, &stubSignIns{authority: person})
		asksStop(t, lastKeeper, "after a restart that follows the box's unenrolment")
		if n := lastKeeper.asks(); n != 0 {
			t.Fatalf("the helper started after the box was unenrolled asked for the sign-in %d times; want none", n)
		}
	})
	t.Run("a box whose sign-in has left the box", func(t *testing.T) {
		f := newEnrolBroker(t)
		file := SignInBoxesPath(filepath.Join(t.TempDir(), "sessions.json"))
		fake := clocktest.New(time.Now())
		b, _, _ := machineIdentityBrokerOn(t, f, fake)
		b.SignInBoxesFile = file
		signIns := &stubSignIns{}
		k := startKeeping(t, b, signIns)
		ada := signedIn(t, f, "ada@example.com", "credential-of-adas-sign-in")
		signIns.mu.Lock()
		signIns.authority = ada
		signIns.mu.Unlock()
		id, _, err := b.EnrollSessionKey(ctx, "example-host:1234:77", "thumbprint-of-the-box-key", nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		under, err := proof.Thumbprint(&ada.Key.PublicKey)
		if err != nil {
			t.Fatal(err)
		}
		if boxes, _ := recordedHolds(t, file); boxes[id] != under {
			t.Fatalf("the record after the enrolment holds boxes %q; want %s under the thumbprint of the sign-in on the box, %s", boxes, id, under)
		}
		asksOnTicks(t, k, 3, "three asks for the box under the sign-in")
		// The person signs in again, which makes a key of its own: nothing here can trade the
		// sign-in the box stands under any more, so its record goes and no ask comes for it.
		signIns.mu.Lock()
		signIns.authority = signedIn(t, f, "ada@example.com", "credential-of-adas-next-sign-in")
		signIns.mu.Unlock()
		asksStop(t, k, "once the box's sign-in has left the box")
		if boxes, _ := recordedHolds(t, file); len(boxes) != 0 {
			t.Fatalf("the record still holds boxes %q after their sign-in left the box", boxes)
		}
	})
}

// TestSignInHoldsCountWhatMayStandUnderTheSignIn is the rule keepSignIns reads, on a clock of the
// test's own: a session counts while its lease runs unless this helper enrolled it under its own
// machine credential, and one it renews without having enrolled it counts. A box, and a sign-in
// held for want of a record, count whatever the time while the sign-in they name is the one on the
// box, until the box ends or another sign-in takes that one's place, which drops them.
func TestSignInHoldsCountWhatMayStandUnderTheSignIn(t *testing.T) {
	t.Parallel()
	const ada, adaAgain = "thumbprint-of-adas-key", "thumbprint-of-adas-next-key"
	now := time.Date(2026, 11, 25, 9, 0, 0, 0, time.UTC)
	var holds signInHolds
	if holds.needed(now, "") {
		t.Fatal("nothing enrolled is needed")
	}
	holds.session("machine-session", now.Add(15*time.Minute), false)
	holds.renewed("machine-session", now.Add(30*time.Minute))
	if holds.needed(now, "") {
		t.Fatal("a session this helper enrolled under its own machine credential is needed")
	}
	holds.renewed("inherited-session", now.Add(15*time.Minute))
	if !holds.needed(now, "") {
		t.Fatal("a session this helper renews without having enrolled it is not needed; it may stand under the sign-in")
	}
	if holds.needed(now.Add(20*time.Minute), "") {
		t.Fatal("a session whose lease has run out is needed")
	}

	// A day on, no session's lease runs, so only a box or a hold can make the sign-in needed.
	later := now.Add(24 * time.Hour)
	if err := holds.box("signin-box", ada); err != nil {
		t.Fatal(err)
	}
	if !holds.needed(later, ada) {
		t.Fatal("a box enrolled under the sign-in on the box is not needed a day on; it renews with no word to the helper")
	}
	if holds.needed(later, adaAgain) || holds.needed(later, "") {
		t.Fatal("a box is needed while another sign-in is on the box, or none, or while the box was not read")
	}
	if err := holds.ended("signin-box"); err != nil {
		t.Fatal(err)
	}
	if holds.needed(later, ada) {
		t.Fatal("a box unenrolled is still needed")
	}

	if err := holds.decide(ada); err != nil {
		t.Fatal(err)
	}
	if err := holds.box("another-signin-box", ada); err != nil {
		t.Fatal(err)
	}
	if !holds.needed(later, ada) {
		t.Fatal("the sign-in on the box, held for want of a record of its boxes, is not needed")
	}
	if holds.needed(later, adaAgain) || holds.needed(later, "") {
		t.Fatal("a sign-in held for want of a record is needed while another is on the box, or none, or while the box was not read")
	}
	if err := holds.keepSignIn(ada); err != nil {
		t.Fatal(err)
	}
	if holds.boxes["another-signin-box"] != ada || !holds.unrecorded[ada] {
		t.Fatalf("after keepSignIn of the sign-in still on the box, the boxes are %q and the holds %v; want its box and its hold kept", holds.boxes, holds.unrecorded)
	}
	if err := holds.keepSignIn(adaAgain); err != nil {
		t.Fatal(err)
	}
	if holds.namesSignIns() || holds.needed(later, ada) {
		t.Fatal("a box or a hold is still recorded after another sign-in took the place of the one it names")
	}
}

// TestSignInHoldsDecidedTwiceKeepTheirRecord: what a record that was not read holds is decided
// once, but a second decide cannot take the record's path from the helper: a box recorded after
// two decisions is still saved to the record, as is the box recorded before them, which was not
// saved while the decision waited.
func TestSignInHoldsDecidedTwiceKeepTheirRecord(t *testing.T) {
	t.Parallel()
	const ada = "thumbprint-of-adas-key"
	file := SignInBoxesPath(filepath.Join(t.TempDir(), "sessions.json"))
	var holds signInHolds
	if err := holds.load(file); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("load of a record that is not there: %v; want an error wrapping fs.ErrNotExist", err)
	}
	if err := holds.box("box-before-the-decision", ada); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(file); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the record before the decision: %v; want none written", err)
	}
	for range 2 {
		if err := holds.decide(""); err != nil {
			t.Fatal(err)
		}
	}
	if err := holds.box("box-after-the-decisions", ada); err != nil {
		t.Fatal(err)
	}
	if boxes, _ := recordedHolds(t, file); boxes["box-before-the-decision"] != ada || boxes["box-after-the-decisions"] != ada {
		t.Fatalf("the record after two decisions holds boxes %q; want both boxes under %s", boxes, ada)
	}
}

// TestAHelperDecidesWhatAMissingRecordHoldsOnlyOnceItCanTell: a missing record on a machine where
// no helper ran before (FirstOnMachine: the identity key was made at this start) holds nothing,
// though a person signed in before the helper's first start, and starts an empty record; and a
// helper that cannot tell which sign-in is on the box at its start (two people signed in and none
// named) writes no record, so a restart cannot read a record that holds nothing, and holds the
// sign-in on the box at the first tick that can tell.
func TestAHelperDecidesWhatAMissingRecordHoldsOnlyOnceItCanTell(t *testing.T) {
	t.Parallel()
	t.Run("the first start on a new machine", func(t *testing.T) {
		f := newEnrolBroker(t)
		file := SignInBoxesPath(filepath.Join(t.TempDir(), "sessions.json"))
		fake := clocktest.New(time.Now())
		b, _, _ := machineIdentityBrokerOn(t, f, fake)
		b.SignInBoxesFile, b.FirstOnMachine = file, true
		k := startKeeping(t, b, &stubSignIns{authority: signedIn(t, f, "ada@example.com", "credential-of-adas-sign-in")})
		asksStop(t, k, "on a new machine with nothing enrolled")
		if n := k.asks(); n != 0 {
			t.Fatalf("a first helper on a new machine asked for the sign-in %d times with nothing enrolled; want none", n)
		}
		if boxes, held := recordedHolds(t, file); len(boxes) != 0 || len(held) != 0 {
			t.Fatalf("the record a first helper started holds boxes %q and sign-ins %q; want an empty record", boxes, held)
		}
	})
	t.Run("a sign-in it cannot tell at its start", func(t *testing.T) {
		f := newEnrolBroker(t)
		file := SignInBoxesPath(filepath.Join(t.TempDir(), "sessions.json"))
		fake := clocktest.New(time.Now())
		b, _, _ := machineIdentityBrokerOn(t, f, fake)
		b.SignInBoxesFile = file
		signIns := &stubSignIns{onBoxErr: errors.New("2 people are signed in on this machine")}
		k := startKeeping(t, b, signIns)
		// A box enrolled under the sign-in while the helper cannot tell it: its save must write no
		// record, or a helper started again would read one that holds nothing.
		signIns.mu.Lock()
		signIns.authority = signedIn(t, f, "ada@example.com", "credential-of-adas-sign-in")
		signIns.mu.Unlock()
		if _, _, err := b.EnrollSessionKey(context.Background(), "example-host:1234:77", "thumbprint-of-the-box-key", nil, nil); err != nil {
			t.Fatal(err)
		}
		asksStop(t, k, "while it cannot tell which sign-in is on the box")
		if _, err := os.Stat(file); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("the record while the helper cannot tell which sign-in is on the box: %v; want none written", err)
		}
		signIns.mu.Lock()
		signIns.onBoxErr = nil
		signIns.mu.Unlock()
		asksOnTicks(t, k, 3, "three asks once the helper can tell the sign-in on the box")
		if boxes, held := recordedHolds(t, file); len(held) != 1 || len(boxes) != 1 {
			t.Fatalf("the record once the helper could tell holds boxes %q and sign-ins %q; want the box and the sign-in on the box", boxes, held)
		}
	})
}

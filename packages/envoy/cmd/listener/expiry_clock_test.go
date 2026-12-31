//go:build testhooks

package main

import (
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/session"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestAListenerWhoseClockRunsAheadPassesNoYoungMailAndTakesNoWalk(t *testing.T) {
	t.Parallel()
	const fast = 2 * time.Hour
	ctx := testwait.Context(t)
	owner := newExpiryRig(t)
	ahead := unwalkedExpiryRigOn(t, expiryRelay(t))
	began := owner.now()
	storeAt := func(after time.Duration) uint64 {
		t.Helper()
		owner.setClock(began.Add(after))
		return owner.store(t, owner.inbox())
	}
	first, second, young := storeAt(0), storeAt(30*time.Second), storeAt(90*time.Minute)
	due := owner.storedAt(t, first).Add(48 * time.Hour)
	walk := func(rig *expiryRig, after, fast time.Duration) session.ExpiryWalk {
		t.Helper()
		owner.setClock(due.Add(after))
		now := owner.now().Add(fast)
		rig.ahead.set(now)
		if _, err := rig.movePlace(ctx, now); err != nil {
			t.Fatalf("the walk %s after the first message was due: %v", after, err)
		}
		return owner.readPlace(t)
	}

	held := walk(owner, time.Second, 0)
	if held.Through != first {
		t.Fatalf("UNKNOWN: the owner's walk stands at %d, want it at the first message at %d", held.Through, first)
	}
	if place := walk(ahead, 40*time.Second, fast); place != held {
		t.Errorf("under the owner's lease a listener whose clock is %s ahead moved the walk from %+v to %+v", fast, held, place)
	}
	if place := walk(ahead, time.Second+expiryWalkLease+time.Second, fast); place.Through != second {
		t.Errorf("after the lease the listener whose clock is %s ahead walked to %d, want it at %d: the message at %d is 46 hours and a half old", fast, place.Through, second, young)
	}
	if place := walk(ahead, 90*time.Minute+2*time.Second, fast); place.Through != young {
		t.Errorf("once the last message is 48 hours old the walk stands at %d, want it at %d", place.Through, young)
	}
}

func TestAListenerWhoseClockRunsAheadCallsNoFrontOverdueThatStillLives(t *testing.T) {
	t.Parallel()
	rig := newExpiryRig(t)
	ahead := unwalkedExpiryRigOn(t, expiryRelay(t))
	front := rig.storedAt(t, rig.storeBeside(t))
	for _, age := range []time.Duration{71 * time.Hour, 71*time.Hour + expiryFrontPatience + time.Minute} {
		rig.setClock(front.Add(age))
		now := rig.now().Add(2 * time.Hour)
		ahead.ahead.set(now)
		if _, err := ahead.movePlace(testwait.Context(t), now); err != nil {
			t.Fatalf("the walk with a first message %s old: %v", age, err)
		}
	}
	if overdue := ahead.leader().expiryFrontOverdueSeconds(); overdue != 0 {
		t.Errorf("a first message that lives for 72 hours and is 71 hours old counts as overdue for %.0f s", overdue)
	}
	if lines := linesIn(ahead.harness.logs.String(), expiryUnloadableLine, nil); len(lines) != 0 {
		t.Errorf("an ERROR line says that the server cannot load a message that it holds: %v", lines[0])
	}
}

func TestAMessageIsDueOnceItIsOldByTheListenersClockAndTheServers(t *testing.T) {
	t.Parallel()
	const maxAge = 72 * time.Hour
	stored := time.Unix(1_800_000_000, 0)
	young, old := stored.Add(48*time.Hour-time.Millisecond), stored.Add(48*time.Hour)
	for _, row := range []struct {
		name           string
		listener, told time.Time
		due            bool
	}{
		{"old by both", old, old, true},
		{"old by the listener's clock alone", old, young, false},
		{"old by the server's time alone", young, old, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			c := &expiryCycle{now: row.listener, stream: bus.ExpiryStreamState{MaxAge: maxAge, At: row.told}, next: bus.StoredMessage{Sequence: 1, Time: stored}}
			if due := c.due(); due != row.due {
				t.Errorf("the message is due: %t, want %t", due, row.due)
			}
		})
	}
}

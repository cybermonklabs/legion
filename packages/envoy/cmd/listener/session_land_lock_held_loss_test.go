package main

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The landing of a create whose registration answered before it landed (land) repairs the
// session's consumer under the session's lock, and the repair's first call is its read of the
// session's record on the listener's main connection (repairRegistered, registeredTarget). The row
// cuts that connection, refusing every reconnect, holds the session's lock while the landing waits
// for it, and hands it over. The landing arms its bound (createBound) once it holds the lock, on a
// clock nothing moves, and makes the read under the lock's mark (bus.WithLockHeld): the read sends
// nothing and answers the loss at once, and the landing lets the lock go to wait for the connection
// (relockAfterReconnect) while that bound still stands and the connection is still down. So the
// read ended at the drop, not at the bound. Once the hub is back the landing takes the lock again,
// repairs the consumer and tells the relay.
//
// The control is land handing repairRegistered its bound unmarked (ctx in place of locked): the
// read waits for the connection with the lock held, and the row fails at its wait for the lock to
// have no user.
func TestALandingLetsTheSessionLockGoAtTheDropOfTheMainConnection(t *testing.T) {
	t.Parallel()
	rig, hold, client := mainHeldRig(t)
	relay := &recordingRelay{}
	rig.deps.consumers.relay = relay
	const sessionID = "ses_land_lock_held_loss"
	answer := rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
	if answer.Delivery == nil {
		t.Fatalf("the registration answered %s, want its delivery", answer.raw)
	}
	told := relay.snapshot()
	bound := clocktest.New(time.Now())
	rig.deps.consumers.clock = bound
	boundEnds := bound.Now().Add(rig.deps.consumers.createBound())
	cutMainConnection(t, hold, client)
	locks := &rig.deps.consumers.locks
	unlock := locks.lock(sessionID)
	landed := make(chan struct{})
	go func() {
		defer close(landed)
		rig.deps.consumers.land(rig.deps, sessionID, &consumerCreate{landed: bus.SessionConsumerStart{StartSeq: answer.Delivery.ConsumerStart}})
	}()
	awaitLockUsers(t, locks, sessionID, 2)
	unlock()
	bound.AwaitArmedAt(t, "the landing's bound (createBound), armed once it holds the session's lock", boundEnds)
	testwait.Until(t, "the landing to let "+sessionID+"'s lock go with the main connection down (the last read is how many callers hold or wait for the lock)", func() (int, bool) {
		users := lockUsers(locks, sessionID)
		return users, users == 0
	})
	if armed := bound.Armed(); !slices.Contains(armed, boundEnds) {
		t.Fatalf("the landing's bound (createBound, ending %s) was not armed once the landing let the lock go: armed %v", boundEnds, armed)
	}
	if client.Connected() {
		t.Fatal("the main connection read up again while the hold still refused every reconnect, so the row cannot tell a lock let go at the drop from a connection back")
	}
	if !slices.ContainsFunc(linesIn(rig.harness.logs.String(), "listener could not read the record of a session whose consumer it is repairing", map[string]any{"session_id": sessionID}), func(line map[string]any) bool {
		text, _ := line["error"].(string)
		return strings.Contains(text, bus.ErrRequestLostWithConnection.Error())
	}) {
		t.Fatalf("the landing's repair logged no read of %s's record that lost its connection (%v)", sessionID, bus.ErrRequestLostWithConnection)
	}
	hold.Restore()
	testwait.Receive(t, "the landing to return once the main connection was back", landed)
	if got, want := relay.snapshot(), append(told, sessionID+" new epoch"); !slices.Equal(got, want) {
		t.Fatalf("the relay heard %v, want %v: the landing tells it once it has repaired the consumer", got, want)
	}
}

package main

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	dispatchstore "github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/roles"
)

// If this test fails because it is brittle, delete it.
func TestTheTakeoverCopysBoundsHoldTogether(t *testing.T) {
	t.Parallel()
	if want := roleKeepWindow - roleWakeInterval; roles.ForwardFenceAge != want {
		t.Errorf("roles.ForwardFenceAge = %s, want roleKeepWindow less roleWakeInterval, %s", roles.ForwardFenceAge, want)
	}
	if takeoverRecordLife != roleKeepWindow {
		t.Errorf("takeoverRecordLife = %s, want the keep window, %s", takeoverRecordLife, roleKeepWindow)
	}
	if last := takeoverRecordLife + roleWakeInterval; last >= contracts.DeliveryDuplicateWindow {
		t.Errorf("a record's last pass, %s after its claim, is at or past the stream's age limit, %s", last, contracts.DeliveryDuplicateWindow)
	}
	if handoverRecordLife != contracts.DeliveryDuplicateWindow {
		t.Errorf("handoverRecordLife = %s, want the stream's retention, %s", handoverRecordLife, contracts.DeliveryDuplicateWindow)
	}
	if every := takeoverRecordRefresh + roleWakeInterval; every >= contracts.DeliveryDuplicateWindow {
		t.Errorf("a record nothing moves is written every %s at the latest, at or past the stream's age limit, %s", every, contracts.DeliveryDuplicateWindow)
	}
	if sum := roles.ForwardFenceAge + roleForwardTimeout + sendRequestBudget; sum >= takeoverRecordLife {
		t.Errorf("the fence %s, the role lane's forward wait %s and the claim's budget %s come to %s, at or past a takeover record's life, %s",
			roles.ForwardFenceAge, roleForwardTimeout, sendRequestBudget, sum, takeoverRecordLife)
	}
	if sum := lateFrameAge + sendRequestBudget + streamClockAllowance; sum >= takeoverRecordLife {
		t.Errorf("the publish route's late bound %s, the claim's budget %s and the clock allowance %s come to %s, at or past a takeover record's life, %s",
			lateFrameAge, sendRequestBudget, streamClockAllowance, sum, takeoverRecordLife)
	}
	if now := time.Unix(1_800_000_000, 0); roles.ResolutionTooOld(time.Time{}, now) ||
		roles.ResolutionTooOld(now.Add(-roles.ForwardFenceAge+time.Second), now) ||
		!roles.ResolutionTooOld(now.Add(-roles.ForwardFenceAge), now) {
		t.Error("roles.ResolutionTooOld: want false for a zero resolution and one younger than the fence, true at the fence")
	}
}

// If this test fails because it is brittle, delete it.
func TestTheKeptDeliveryRetentionsHourIsTheKeepWindow(t *testing.T) {
	t.Parallel()
	if hour := dispatchstore.KeptDeliveryExpiryRetention - contracts.DeliveryDuplicateWindow; hour != roleKeepWindow {
		t.Errorf("dispatchstore.KeptDeliveryExpiryRetention less contracts.DeliveryDuplicateWindow = %s, want the keep window, %s",
			hour, roleKeepWindow)
	}
}

// TestAKeptCopyIsHandledLongBeforeTheStreamRemovesItByAge holds the bounds on a kept copy's life
// to a timing bound: while listeners run and drains succeed, a copy is handled long before the
// stream removes it by age, so few copies reach a given-up notice. It is a bound on how often the
// notices come, not proof that a stretch holds no copy: a cursor moves past a sequence below the
// stream's first only on the sweep's coverage or after a notice. A copy waits at most the longest
// keep window (bus.KeptRoleWindowMax). A drain's read floor lies at most its age bound back, and a
// floor a drain reuses is at most keptFloorReuse older; the byte bound only moves the floor nearer
// the stream's end (bus.Client.ReadFloor takes the later of the two), so it adds no age. A sweep
// pass, which hands over every lane holding a copy, comes every roleWakeInterval, and a drain holds
// a lane for at most roleKeepDrainWindow and waits at most roleKeepDrainRetryCap before it tries
// again. Their sum must stay within half the stream's max_age as the bus declares it, the age at
// which the stream removes a copy. The control rows put a keep window as long as the stream's age,
// and a 12-hour stream age, through the same check, which must fail.
func TestAKeptCopyIsHandledLongBeforeTheStreamRemovesItByAge(t *testing.T) {
	t.Parallel()
	floorAge, maxAge := listenerDeliveryHandlerConfig{}.keptReadFloorAge(), bus.StreamConfig().MaxAge
	for _, row := range []struct {
		name                    string
		floorAge, window, limit time.Duration
		holds                   bool
	}{
		{name: "the listener's bounds and the stream's age", floorAge: floorAge, window: bus.KeptRoleWindowMax, limit: maxAge, holds: true},
		{name: "control: a keep window as long as the stream's age", floorAge: floorAge, window: maxAge, limit: maxAge},
		{name: "control: a 12-hour stream age", floorAge: floorAge, window: bus.KeptRoleWindowMax, limit: 12 * time.Hour},
	} {
		handled := row.floorAge + keptFloorReuse + row.window + roleWakeInterval + roleKeepDrainWindow + roleKeepDrainRetryCap
		if holds := row.limit > 0 && 2*handled <= row.limit; holds != row.holds {
			t.Errorf("%s: a copy is handled within %s (read floor %s, floor reuse %s, keep window %s, sweep interval %s, drain %s, retry pause %s), and the stream removes it at %s; within half that = %t, want %t",
				row.name, handled, row.floorAge, keptFloorReuse, row.window, roleWakeInterval, roleKeepDrainWindow, roleKeepDrainRetryCap, row.limit, holds, row.holds)
		}
	}
}

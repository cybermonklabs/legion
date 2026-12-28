package main

import (
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	dispatchstore "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/roles"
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

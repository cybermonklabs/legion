package supervise

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
)

const noticeTestFloor = 24

func TestAdmitNoticeKeepsAnOwnerWhosePluginMeetsTheFloor(t *testing.T) {
	t.Parallel()
	h := noticeOwnerHarness(t, noticeTestFloor)
	checked, admitted, err := h.m.AdmitNotice(h.ctx, noticeTestFloor, func(context.Context) (bool, error) {
		return true, nil
	})
	if !admitted || err != nil || checked.Session != h.m.View().Claim.Session || checked.Generation != h.m.View().Claim.Generation {
		t.Fatalf("admit a notice at the owner's contract: admitted=%t, err=%v", admitted, err)
	}
	if wake := h.m.View().WakeWaiting; wake != nil {
		t.Fatalf("the compatible owner queued a wake: %+v", wake)
	}
	h.wantStarts(h.token, 1)
	h.wantCalls("Suspend", 0)
}

func TestAdmitNoticeRechecksTheNoticeAtThePacedTurn(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name                string
		invalidated         bool
		replacementContract int
	}{
		{name: "still owed", replacementContract: noticeTestFloor},
		{name: "no longer owed", invalidated: true},
		{name: "replacement still below floor", replacementContract: noticeTestFloor - 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := noticeOwnerHarness(t, noticeTestFloor-1)
			original := h.locator()
			var owed atomic.Bool
			var reads atomic.Int32
			owed.Store(true)
			stands := func(context.Context) (bool, error) {
				reads.Add(1)
				return owed.Load(), nil
			}

			_, admitted, err := h.m.AdmitNotice(h.ctx, noticeTestFloor, stands)
			if admitted || err != nil {
				t.Fatalf("admit a notice on the older plugin: admitted=%t, err=%v, want it deferred", admitted, err)
			}
			wake := h.wantWaitingWake(WakeLaunch)
			h.wantStarts(h.token, 1)
			h.wantCalls("Suspend", 0)
			before := reads.Load()
			if before == 0 {
				t.Fatal("notice was not checked before queuing the replacement")
			}
			owed.Store(!tc.invalidated)
			h.advance(wake.At.Sub(h.clock.Now()))
			if reads.Load() <= before {
				t.Fatal("the paced turn did not recheck the notice")
			}
			if waiting := h.m.View().WakeWaiting; waiting != nil {
				t.Fatalf("the launch wake is still queued after its turn: %+v", waiting)
			}

			if tc.invalidated {
				h.wantStarts(h.token, 1)
				h.wantCalls("Suspend", 0)
				if got := h.locator(); got != original {
					t.Fatalf("the wake replaced %v with %v after the notice ended", original, got)
				}
				return
			}

			h.wantStarts(h.token, 2)
			if resume := h.wantCalls("Resume", 1)[0]; resume.Previous == nil || *resume.Previous != original {
				t.Fatalf("the wake replaced %+v, want the owner's process %+v", resume.Previous, original)
			}
			h.reach(StateShimConnected)
			registerNoticeOwner(h, tc.replacementContract)
			h.wantState(StateReady)

			_, admitted, err = h.m.AdmitNotice(h.ctx, noticeTestFloor, stands)
			if tc.replacementContract == noticeTestFloor {
				if !admitted || err != nil {
					t.Fatalf("admit after a qualifying registration: admitted=%t, err=%v", admitted, err)
				}
			} else {
				var unavailable *PluginContractUnavailable
				if admitted || !errors.As(err, &unavailable) {
					t.Fatalf("admit after a below-floor replacement: admitted=%t, err=%v, want the notice still blocked without another launch", admitted, err)
				}
			}
			if waiting := h.m.View().WakeWaiting; waiting != nil {
				t.Fatalf("the retry queued a second replacement: %+v", waiting)
			}
			h.wantStarts(h.token, 2)
		})
	}
}

func TestMissingEnvoyLaunchCapabilityReplacesOnlyTheAdmittedRegistrationOnce(t *testing.T) {
	t.Parallel()
	h := noticeOwnerHarness(t, noticeTestFloor)
	run := func(checked NoticeRegistration) {
		t.Helper()
		if err := h.m.RefreshNoticeEnvoy(h.ctx, checked, noticeTestFloor, func(context.Context) (bool, error) {
			return true, nil
		}); err != nil {
			t.Fatalf("refresh the Envoy plugin: %v", err)
		}
	}
	original := h.m.View().Claim
	run(NoticeRegistration{Session: original.Session, Generation: original.Generation + 1})
	if wake := h.m.View().WakeWaiting; wake != nil {
		t.Fatalf("the refusal of a different registration queued a wake: %+v", wake)
	}
	run(NoticeRegistration{Session: original.Session, Generation: original.Generation})
	wake := h.wantWaitingWake(WakeLaunch)
	h.advance(wake.At.Sub(h.clock.Now()))
	h.wantStarts(h.token, 2)
	h.reach(StateShimConnected)
	registerNoticeOwner(h, noticeTestFloor)
	replacement := h.m.View().Claim
	run(NoticeRegistration{Session: replacement.Session, Generation: replacement.Generation})
	if wake := h.m.View().WakeWaiting; wake != nil {
		t.Fatalf("the replacement still lacking the Envoy capability queued a second restart: %+v", wake)
	}
	h.wantStarts(h.token, 2)
}

func noticeOwnerHarness(t *testing.T, contract int) *harness {
	t.Helper()
	h := newBareHarness(t)
	pacedDeps(wakeRate)(&h.deps)
	h.deps.PluginContract = noticeTestFloor + 1
	h.deps.PluginRelaunchable = true
	owner := rootClaim()
	h.token, h.m = owner.Token, h.machineFor(owner)
	h.reach(StateShimConnected)
	registerNoticeOwner(h, contract)
	return h
}

func registerNoticeOwner(h *harness, contract int) {
	h.t.Helper()
	h.must(RequestRegister{Claim: h.token, Generation: h.generation(), Session: session,
		SessionFile: sessionFile, CapabilityHash: []byte("capability"), PluginContract: contract})
	h.ready()
}

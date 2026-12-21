package notice_test

import (
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core/notice"
)

func TestNoticeCarrierFailureContributesToOutage(t *testing.T) {
	for _, carrier := range []notice.Carrier{notice.IssueCarrier, notice.AlertCarrier} {
		t.Run(string(carrier), func(t *testing.T) {
			state, _ := notice.Step(defaultLimits, notice.State{}, ctlUp)
			moved := notice.CarrierStep(defaultLimits, state,
				notice.CarrierNoticeEvent(raise("moved", r1, notice.Plain, 0)))
			if want := effects(issue("moved"), alert("moved")); !slices.Equal(moved.Effects, want) {
				t.Fatalf("ordinary raise: got %+v, want %+v", moved.Effects, want)
			}
			if moved.Outage != (notice.OutageContribution{}) || len(moved.State.Notices) != 0 {
				t.Fatalf("ordinary raise contributed to outage or kept its notice: %+v", moved)
			}

			got := notice.CarrierStep(defaultLimits, moved.State, notice.CarrierFailedEvent("moved", carrier, 1))
			if want := (notice.OutageContribution{ID: "moved", Carrier: carrier}); got.Outage != want {
				t.Errorf("carrier failure contributed %+v, want %+v", got.Outage, want)
			}
			if len(got.Effects) != 0 || len(got.State.Notices) != 0 {
				t.Errorf("failed carrier repeated delivery or brought the notice back: %+v", got)
			}
			if got.State.Now != 1 || got.State.Controller != moved.State.Controller {
				t.Errorf("failure should advance only the clock in this state: %+v", got.State)
			}
		})
	}
}

func TestNoticeCarrierFailureRunsTheNormalSweep(t *testing.T) {
	state, _ := notice.Step(defaultLimits, notice.State{}, role1(up))
	state, _ = notice.Step(defaultLimits, state, raise("waiting", r1, notice.Plain, 0))
	state, _ = notice.Step(defaultLimits, state, result("waiting", 1, kept, 1))

	got := notice.CarrierStep(defaultLimits, state, notice.CarrierFailedEvent("earlier", notice.AlertCarrier, 15))
	if want := effects(issue("waiting"), alert("waiting")); !slices.Equal(got.Effects, want) {
		t.Errorf("unrelated notice due at the bound: got %+v, want %+v", got.Effects, want)
	}
	if want := (notice.OutageContribution{ID: "earlier", Carrier: notice.AlertCarrier}); got.Outage != want {
		t.Errorf("outage contribution: got %+v, want %+v", got.Outage, want)
	}
	if len(got.State.Notices) != 0 || got.State.Now != 15 {
		t.Errorf("sweep should end the waiting notice and advance the clock: %+v", got.State)
	}
}

func TestAProvenUnsentWithdrawalLeavesTheOtherNoticeHeld(t *testing.T) {
	t.Parallel()
	const unsent = "checks-red"
	const waiting = "waiting-for-take"
	state, _ := notice.Step(defaultLimits, notice.State{}, role1(up))
	state, _ = notice.Step(defaultLimits, state, raise(unsent, r1, notice.Plain, 0))
	state, retry := notice.Step(defaultLimits, state, result(unsent, 1, failed, 1))
	if want := effects(deliverLeft(unsent, r1.Role(), 2, 9)); !slices.Equal(retry, want) {
		t.Fatalf("first publish failure requested %+v, want unstarted retry %+v", retry, want)
	}
	state, _ = notice.Step(defaultLimits, state, raise(waiting, r1, notice.Plain, 2))
	state, _ = notice.Step(defaultLimits, state, result(waiting, 1, stored, 3))
	wantHeld := []notice.Notice{
		{ID: unsent, To: r1, Kind: notice.Plain, Attempts: 2, Awaiting: true},
		{ID: waiting, To: r1, Kind: notice.Plain, Created: 2, Sent: 2, Attempts: 1},
	}
	if !slices.Equal(state.Notices, wantHeld) {
		t.Fatalf("before withdrawal held %+v, want %+v", state.Notices, wantHeld)
	}

	control := notice.CarrierStep(defaultLimits, state,
		notice.CarrierNoticeEvent(result(unsent, 2, refused(notice.RefusedMode), 4)))
	if want := onIssuePage(unsent); !slices.Equal(control.Effects, want) || !slices.Equal(control.State.Notices, wantHeld[1:]) {
		t.Fatalf("refusal control held %+v and emitted %+v; want only %q held and %+v", control.State.Notices, control.Effects, waiting, want)
	}

	withdraw := notice.Event{Kind: notice.EventKind("withdraw-unsent"), ID: unsent, At: 4}
	got := notice.CarrierStep(defaultLimits, state, notice.CarrierNoticeEvent(withdraw))
	if len(got.Effects) != 0 || got.Outage != (notice.OutageContribution{}) {
		t.Errorf("withdrawal emitted effects %+v or contributed to outage %+v", got.Effects, got.Outage)
	}
	if !slices.Equal(got.State.Notices, wantHeld[1:]) {
		t.Fatalf("withdraw-unsent held %+v, want only the unchanged %+v", got.State.Notices, wantHeld[1:])
	}
}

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

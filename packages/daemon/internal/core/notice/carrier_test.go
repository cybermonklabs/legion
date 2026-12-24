package notice_test

import (
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core/notice"
)

func TestATickDoesNotReopenANoticeThatLeftForItsIssue(t *testing.T) {
	state, _ := notice.Step(defaultLimits, notice.State{}, ctlUp)
	moved, effects := notice.Step(defaultLimits, state, raise("moved", r1, notice.Plain, 0))
	if want := onIssuePage("moved"); !slices.Equal(effects, want) || len(moved.Notices) != 0 {
		t.Fatalf("raise emitted %+v and held %+v, want %+v and no held notice", effects, moved.Notices, want)
	}

	got, effects := notice.Step(defaultLimits, moved, notice.TickEvent(1))
	if len(effects) != 0 || len(got.Notices) != 0 {
		t.Errorf("tick repeated delivery or brought the notice back: state %+v, effects %+v", got, effects)
	}
	if got.Now != 1 || got.Controller != moved.Controller {
		t.Errorf("tick should advance only the clock in this state: %+v", got)
	}
}

func TestATickEndsANoticeWaitingAtItsBound(t *testing.T) {
	state, _ := notice.Step(defaultLimits, notice.State{}, role1(up))
	state, _ = notice.Step(defaultLimits, state, raise("waiting", r1, notice.Plain, 0))
	state, _ = notice.Step(defaultLimits, state, result("waiting", 1, kept, 1))

	got, effects := notice.Step(defaultLimits, state, notice.TickEvent(15))
	if want := onIssuePage("waiting"); !slices.Equal(effects, want) {
		t.Errorf("notice due at the bound: got %+v, want %+v", effects, want)
	}
	if len(got.Notices) != 0 || got.Now != 15 {
		t.Errorf("tick should end the waiting notice and advance the clock: %+v", got)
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

	control, emitted := notice.Step(defaultLimits, state, result(unsent, 2, refused(notice.RefusedMode), 4))
	if want := onIssuePage(unsent); !slices.Equal(emitted, want) || !slices.Equal(control.Notices, wantHeld[1:]) {
		t.Fatalf("refusal control held %+v and emitted %+v; want only %q held and %+v", control.Notices, emitted, waiting, want)
	}

	got, emitted := notice.Step(defaultLimits, state, notice.WithdrawUnsentEvent(unsent, 4))
	if len(emitted) != 0 {
		t.Errorf("withdrawal emitted effects %+v", emitted)
	}
	if !slices.Equal(got.Notices, wantHeld[1:]) {
		t.Fatalf("withdraw-unsent held %+v, want only the unchanged %+v", got.Notices, wantHeld[1:])
	}
}

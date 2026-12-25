package notice_test

import (
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core/notice"
)

func TestNoticeControllerCannotBeStarted(t *testing.T) {
	for _, eligible := range []bool{true, false} {
		state, got := notice.Step(defaultLimits, notice.State{},
			notice.HolderEvent(ctl, notice.Holder{State: notice.Startable, Eligible: eligible}, 0))
		if want := (notice.Holder{State: notice.NotStartable, Eligible: eligible}); state.Controller != want {
			t.Errorf("controller after holder report: got %+v, want %+v", state.Controller, want)
		}
		if len(got) != 0 {
			t.Errorf("controller holder report emitted %+v, want no effects", got)
		}
		state, got = notice.Step(defaultLimits, state, raise("1", ctl, notice.Plain, 0))
		if want := onIssuePage("1"); !slices.Equal(got, want) {
			t.Errorf("raise after controller holder report: got %+v, want %+v", got, want)
		}
		if len(state.Notices) != 0 {
			t.Errorf("raise held notices %+v, want none", state.Notices)
		}
	}
}

func TestNoticeControllerLoadAndHeldReport(t *testing.T) {
	t.Run("startable controller in input state", func(t *testing.T) {
		state := notice.State{Controller: startable}
		state, got := notice.Step(defaultLimits, state, raise("1", ctl, notice.Plain, 0))
		if want := onIssuePage("1"); !slices.Equal(got, want) {
			t.Errorf("raise with startable controller in input state: got %+v, want %+v", got, want)
		}
		if len(state.Notices) != 0 {
			t.Errorf("raise held notices %+v, want none", state.Notices)
		}
	})
	t.Run("startable controller reported while a publish awaits its answer", func(t *testing.T) {
		state, _ := notice.Step(defaultLimits, notice.State{}, ctlUp)
		state, _ = notice.Step(defaultLimits, state, raise("1", ctl, notice.Plain, 0))
		state, got := notice.Step(defaultLimits, state, notice.HolderEvent(ctl, startable, 1))
		if len(got) != 0 {
			t.Errorf("controller holder report emitted %+v, want no effects", got)
		}
		if len(state.Notices) != 1 || !state.Notices[0].Awaiting {
			t.Fatalf("controller's publish should still await its answer: %+v", state.Notices)
		}
		state, got = notice.Step(defaultLimits, state, result("1", 1, kept, 2))
		if want := onIssuePage("1"); !slices.Equal(got, want) {
			t.Errorf("answer after controller stopped taking notices: got %+v, want %+v", got, want)
		}
		if len(state.Notices) != 0 {
			t.Errorf("answered publish held notices %+v, want none", state.Notices)
		}
	})
}

func TestNoticeLaunchControls(t *testing.T) {
	for _, c := range []struct {
		name   string
		holder notice.Event
		target notice.Target
		want   []notice.Effect
	}{
		{"running controller", ctlUp, ctl, effects(escalate("1", 1))},
		{"startable role", role1(startable), r1, effects(deliver("1", "1", 1), start("1", r1))},
	} {
		t.Run(c.name, func(t *testing.T) {
			state, _ := notice.Step(defaultLimits, notice.State{}, c.holder)
			_, got := notice.Step(defaultLimits, state, raise("1", c.target, notice.Plain, 0))
			if !slices.Equal(got, c.want) {
				t.Errorf("raise: got %+v, want %+v", got, c.want)
			}
		})
	}
}

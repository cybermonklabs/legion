package delivery_test

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core"
	"github.com/sjawhar/legion/daemon/internal/core/delivery"
	"github.com/sjawhar/legion/daemon/internal/core/delivery/leancopy"
)

// The seeds of the ci depth. The deep run on main takes fresh ones.
var seeds = []uint64{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12}

// The copy of delivery.Step agrees with the Go on generated sequences: the whole state and the
// whole effect list after each event.
func TestStepAgreesWithLean(t *testing.T) {
	linked(t)
	l := delivery.Defaults()
	for _, seed := range seeds {
		events := leancopy.Generate(120, seed)
		if err := leancopy.Compare(delivery.Step, l, delivery.State{}, events); err != nil {
			t.Fatalf("seed %d: %v", seed, err)
		}
	}
}

// The deep run fuzzes the same comparison: each seed is another sequence of the same world.
func FuzzStepAgreesWithLean(f *testing.F) {
	for _, seed := range seeds {
		f.Add(seed)
	}
	l := delivery.Defaults()
	f.Fuzz(func(t *testing.T, seed uint64) {
		linked(t)
		if err := leancopy.Compare(delivery.Step, l, delivery.State{}, leancopy.Generate(120, seed)); err != nil {
			t.Fatalf("seed %d: %v", seed, err)
		}
	})
}

// A faulted step the comparison must reject, and the unchanged step it must pass in the same run.
// The fault is the rule of L14: a send held while another agent of the project is in a turn.
func TestStepAgreesWithLean_PlantedFault(t *testing.T) {
	linked(t)
	l := delivery.Defaults()
	held := func(l delivery.Limits, s delivery.State, e delivery.Event) (delivery.State, []delivery.Effect) {
		for _, x := range s.Sessions {
			if x.Activity == delivery.ActivityTurn {
				for i, y := range s.Sessions {
					if y.Agent != x.Agent {
						s.Sessions[i].Facts.Sendable = false
					}
				}
			}
		}
		return delivery.Step(l, s, e)
	}
	events := leancopy.Generate(120, seeds[0])
	err := leancopy.Compare(held, l, delivery.State{}, events)
	if err == nil {
		t.Fatal("the comparison passed a step that holds a send while another agent is in a turn")
	}
	d, ok := err.(*leancopy.Difference)
	if !ok {
		t.Fatalf("the comparison failed as %v, want a difference at an event", err)
	}
	t.Logf("the faulted step first differs at event %d, %s, in the %s", d.Index, d.Event.Kind, d.Field)
	if err := leancopy.Compare(delivery.Step, l, delivery.State{}, events); err != nil {
		t.Fatalf("the unchanged step failed in the same run: %v", err)
	}
}

// The comparison must distinguish both the former notice close and removing all matching rows.
func TestStepAgreesWithLean_NoticeCarriage(t *testing.T) {
	linked(t)
	l := delivery.Defaults()
	s := delivery.State{
		Notices: []delivery.Notice{{
			ID: "N1", Phase: delivery.NoticeAccepted,
			Attempt: delivery.Attempt{N: 1, Recipient: "worker", Launch: 1},
		}},
		Owed: []delivery.Owed{
			{Kind: delivery.KindNotice, Subject: "N1", Episode: 1},
			{Kind: delivery.KindNotice, Subject: "N1", Episode: 2},
			{Kind: delivery.KindNotice, Subject: "N2", Episode: 3},
		},
	}
	events := []delivery.Event{
		delivery.NewNoticeShown(2000, delivery.NoticeShown{Agent: "worker", Launch: 1, Notice: "N1", Attempt: 1}),
		delivery.NewNoticeShown(2100, delivery.NoticeShown{Agent: "worker", Launch: 1, Notice: "N1", Attempt: 1}),
	}
	removeAll := func(l delivery.Limits, s delivery.State, e delivery.Event) (delivery.State, []delivery.Effect) {
		next, effects := delivery.Step(l, s, e)
		if e.Kind == delivery.EventNoticeShown {
			kept := make([]delivery.Owed, 0, len(next.Owed))
			for _, o := range next.Owed {
				if o.Kind != delivery.KindNotice || o.Subject != e.NoticeShown.Notice {
					kept = append(kept, o)
				}
			}
			next.Owed = kept
		}
		return next, effects
	}
	if err := leancopy.Compare(removeAll, l, s, events); err == nil {
		t.Fatal("the comparison accepted a step that removes every matching owed row")
	}
	withClose := func(l delivery.Limits, s delivery.State, e delivery.Event) (delivery.State, []delivery.Effect) {
		next, effects := delivery.Step(l, s, e)
		for _, effect := range effects {
			if effect.Kind == delivery.EffectNoticeCarried {
				effects = append(effects, delivery.Effect{Kind: delivery.EffectClose, Close: core.Close{
					Kind: delivery.KindNotice, Subject: effect.NoticeCarried.Notice, Episode: 1,
					Outcome: core.Outcome("carried"),
				}})
				break
			}
		}
		return next, effects
	}
	if err := leancopy.Compare(withClose, l, s, events); err == nil {
		t.Fatal("the comparison accepted a notice Close on carriage")
	}
	if err := leancopy.Compare(delivery.Step, l, s, events); err != nil {
		t.Fatalf("notice carriage differs: %v", err)
	}
}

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
	// R7: the expiry of a result bound after a turn ends, and of a restart's doubt, owe a started
	// task again, so each opens its deliver obligation (step.go:217-228). A seed run that reaches
	// neither expiry shows nothing about them.
	for rule, reached := range expiriesReached(l) {
		if !reached {
			t.Errorf("no seed reaches the %s, so the comparison shows nothing about what it opens", rule)
		}
	}
}

// expiriesReached runs the seeds through the Go step and says, for each expiry of a started task,
// whether one came: at a deadline the task leaves its running or doubting phase for the queue, where
// the expiry owes it again.
func expiriesReached(l delivery.Limits) map[string]bool {
	reached := map[string]bool{"expiry of a started task's result bound": false, "expiry of a started task's doubt": false}
	for _, seed := range seeds {
		s := delivery.State{}
		for _, e := range leancopy.Generate(120, seed) {
			next, _ := delivery.Step(l, s, e)
			for _, u := range s.Tasks {
				v, found := taskOfSeq(next.Tasks, u.Seq)
				if !found || v.Phase != delivery.TaskQueued || u.Phase == delivery.TaskQueued {
					continue
				}
				if u.Doubt {
					reached["expiry of a started task's doubt"] = true
				} else if u.Phase == delivery.TaskRunning {
					reached["expiry of a started task's result bound"] = true
				}
			}
			s = next
		}
	}
	return reached
}

func taskOfSeq(tasks []delivery.Task, seq int64) (delivery.Task, bool) {
	for _, u := range tasks {
		if u.Seq == seq {
			return u, true
		}
	}
	return delivery.Task{}, false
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

// carrier is the session whose turn shows a notice: the show records it, and this launch's turn end
// carries it (notices.go carryShown).
func carrier(agent string, launch int64) delivery.Session {
	return delivery.Session{Agent: agent, Known: true, Up: true, Launch: launch, Activity: delivery.ActivityTurn,
		Facts: delivery.Facts{Launch: launch, Ready: true, Recipient: true}}
}

// The comparison must distinguish both the former notice close and removing all matching rows.
func TestStepAgreesWithLean_NoticeCarriage(t *testing.T) {
	linked(t)
	l := delivery.Defaults()
	s := delivery.State{
		Sessions: []delivery.Session{carrier("worker", 1)},
		Notices: []delivery.Notice{{
			ID: "N1", To: "owner", Phase: delivery.NoticeAccepted,
			Attempt: delivery.Attempt{N: 1, Recipient: "worker", Launch: 1},
		}},
		Owed: []delivery.Owed{
			{Kind: delivery.KindNotice, Subject: "delivery:owner/N1", Episode: 1},
			{Kind: delivery.KindNotice, Subject: "delivery:owner/N1", Episode: 2},
			{Kind: delivery.KindNotice, Subject: "delivery:other/N1", Episode: 3},
		},
	}
	events := []delivery.Event{
		delivery.NewNoticeShown(2000, delivery.NoticeShown{Agent: "worker", Launch: 1, Notice: "N1", Attempt: 1}),
		delivery.NewNoticeShown(2100, delivery.NoticeShown{Agent: "worker", Launch: 1, Notice: "N1", Attempt: 1}),
		delivery.NewTurnEnded(2200, delivery.Turn{Agent: "worker", Launch: 1, Obs: delivery.Obs{Conn: 1, Frame: 1}}),
	}
	removeAll := func(l delivery.Limits, s delivery.State, e delivery.Event) (delivery.State, []delivery.Effect) {
		next, effects := delivery.Step(l, s, e)
		if e.Kind == delivery.EventTurnEnded {
			kept := make([]delivery.Owed, 0, len(next.Owed))
			for _, o := range next.Owed {
				if o.Kind != delivery.KindNotice || o.Subject != "delivery:owner/N1" {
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
					Kind: delivery.KindNotice, Subject: effect.NoticeCarried.Subject, Episode: 1,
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

func TestStepAgreesWithLean_QualifiedNoticeCarriage(t *testing.T) {
	linked(t)
	for _, tc := range []struct {
		name    string
		telling bool
		owed    []delivery.Owed
		subject string
		episode int64
	}{
		{"rerouted", false, []delivery.Owed{{Kind: delivery.KindNotice, Subject: "delivery:owner/N1", Episode: 7}}, "delivery:owner/N1", 7},
		{"telling", true, nil, "", 0},
		{"other producer", true, []delivery.Owed{{Kind: delivery.KindNotice, Subject: "delivery:other/N1", Episode: 9}}, "", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := delivery.State{
				Sessions: []delivery.Session{carrier("controller", 3)},
				Notices: []delivery.Notice{{ID: "N1", To: "owner", Telling: tc.telling,
					Phase: delivery.NoticeAccepted, Attempt: delivery.Attempt{N: 1, Recipient: "controller", Launch: 3}}},
				Owed: tc.owed,
			}
			events := []delivery.Event{
				delivery.NewNoticeShown(2000, delivery.NoticeShown{Agent: "controller", Launch: 3, Notice: "N1", Attempt: 1}),
				delivery.NewTurnEnded(2100, delivery.Turn{Agent: "controller", Launch: 3, Obs: delivery.Obs{Conn: 1, Frame: 1}}),
			}
			next := s
			var carried []delivery.NoticeCarried
			for _, e := range events {
				var effects []delivery.Effect
				next, effects = delivery.Step(delivery.Defaults(), next, e)
				for _, effect := range effects {
					if effect.Kind == delivery.EffectNoticeCarried {
						carried = append(carried, effect.NoticeCarried)
					}
				}
			}
			want := delivery.NoticeCarried{Notice: "N1", Agent: "controller", Launch: 3, Subject: tc.subject, Episode: tc.episode}
			if len(carried) != 1 || carried[0] != want {
				t.Fatalf("carried = %v, want %v", carried, want)
			}
			if err := leancopy.Compare(delivery.Step, delivery.Defaults(), s, events); err != nil {
				t.Fatal(err)
			}
		})
	}
}

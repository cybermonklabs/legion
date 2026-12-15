package delivery_test

import (
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core"
	"github.com/sjawhar/legion/daemon/internal/core/delivery"
)

// notice_shown names no turn and carries no Obs, so the turn_ended of launch 1 carries whatever a
// turn of launch 1 showed. An earlier turn's turn_ended that comes after a later turn showed N1 is
// refused by the session's Seen watermark, which some frame of the stream moved past it before the
// show: the same end applied once already, the later turn's turn_started, or the connected of the
// newer connection the later turn runs on. N1 stays owed until the later turn ends.
func TestAnEarlierTurnsEndAfterALaterTurnsShowCarriesNothing(t *testing.T) {
	t.Parallel()
	const agent, notice = "arch", "N1"
	subject := core.DeliveryNoticeSubject(agent, notice)
	l := delivery.Defaults()
	play := func(s delivery.State, events ...delivery.Event) (delivery.State, []delivery.Effect) {
		var all []delivery.Effect
		for _, e := range events {
			var fx []delivery.Effect
			s, fx = delivery.Step(l, s, e)
			all = append(all, fx...)
		}
		return s, all
	}
	ofNotice := func(effects []delivery.Effect) []delivery.EffectKind {
		var out []delivery.EffectKind
		for _, x := range effects {
			if (x.Kind == delivery.EffectNoNeed && x.Need.Agent == agent && x.Need.Ref == notice) ||
				(x.Kind == delivery.EffectNoticeCarried && x.NoticeCarried.Notice == notice) ||
				(x.Kind == delivery.EffectPublish && x.Publish.Notice == notice) {
				out = append(out, x.Kind)
			}
		}
		return out
	}
	owed := func(s delivery.State) bool {
		return slices.ContainsFunc(s.Owed, func(o delivery.Owed) bool { return o.Kind == delivery.KindNotice && o.Subject == subject })
	}
	turn := func(conn, frame int64) delivery.Turn {
		return delivery.Turn{Agent: agent, Launch: 1, Obs: delivery.Obs{Conn: conn, Frame: frame}}
	}

	s, fx := play(delivery.State{},
		delivery.NewFacts(1_000, agent, delivery.Facts{Launch: 1, Ready: true, Sendable: true, Recipient: true, Owner: "owner",
			Owners: []string{"owner"}, Role: "architect"}),
		delivery.NewNoticeReady(2_000, delivery.NoticeReady{Notice: notice, To: agent, Issue: "I"}),
		delivery.NewUp(3_000, delivery.Up{Agent: agent, Launch: 1}))
	i := slices.IndexFunc(fx, func(x delivery.Effect) bool {
		return x.Kind == delivery.EffectPublish && x.Publish.Notice == notice && x.Publish.Recipient == agent &&
			x.Publish.Launch == 1 && x.Publish.Attempt == 1
	})
	if i < 0 {
		t.Fatalf("the facts, N1 and launch 1's up emit %v, want attempt 1 of N1 published to launch 1", ofNotice(fx))
	}
	accepted, _ := play(s, delivery.NewPublished(3_500, fx[i].ID, delivery.PublishAccepted))
	show := delivery.NewNoticeShown(5_500, delivery.NoticeShown{Agent: agent, Launch: 1, Notice: notice, Attempt: 1})
	// Every case, the control included, sends this same end after the show.
	earlierEnd := delivery.NewTurnEnded(6_000, turn(1, 2))
	carried := []delivery.EffectKind{delivery.EffectNoNeed, delivery.EffectNoticeCarried}

	t.Run("control: that turn_ended carries N1 when its own turn showed N1", func(t *testing.T) {
		t.Parallel()
		after, fx := play(accepted, delivery.NewTurnStarted(4_000, turn(1, 1)), show, earlierEnd)
		if got := ofNotice(fx); !slices.Equal(got, carried) || owed(after) {
			t.Fatalf("turn 1 started, showed N1 and ended: N1's effects %v, still owed %t; want %v and not owed", got, owed(after), carried)
		}
	})
	for _, c := range []struct {
		name     string
		before   []delivery.Event
		laterEnd delivery.Event
	}{
		{
			name: "a repeat of the earlier turn's end on the same connection",
			before: []delivery.Event{delivery.NewTurnStarted(4_000, turn(1, 1)), delivery.NewTurnEnded(4_500, turn(1, 2)),
				delivery.NewTurnStarted(5_000, turn(1, 3)), show},
			laterEnd: delivery.NewTurnEnded(7_000, turn(1, 4)),
		},
		{
			name:     "the earlier turn's end delivered behind the later turn's start",
			before:   []delivery.Event{delivery.NewTurnStarted(4_000, turn(1, 1)), delivery.NewTurnStarted(5_000, turn(1, 3)), show},
			laterEnd: delivery.NewTurnEnded(7_000, turn(1, 4)),
		},
		{
			name: "the earlier turn's end read late from an older connection",
			before: []delivery.Event{delivery.NewTurnStarted(4_000, turn(1, 1)),
				delivery.NewConnected(4_500, delivery.Connected{Agent: agent, Launch: 1, Conn: 2}),
				delivery.NewTurnStarted(5_000, turn(2, 1)), show},
			laterEnd: delivery.NewTurnEnded(7_000, turn(2, 2)),
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			s, fx := play(accepted, c.before...)
			if got := ofNotice(fx); len(got) != 0 || !owed(s) {
				t.Fatalf("up to the later turn's show: N1's effects %v, owed %t; want none and owed", got, owed(s))
			}
			s, fx = play(s, earlierEnd)
			if got := ofNotice(fx); len(got) != 0 || !owed(s) {
				t.Fatalf("the earlier turn's end after the later turn's show: N1's effects %v, owed %t; want none and owed until the later turn ends",
					got, owed(s))
			}
			s, fx = play(s, c.laterEnd)
			if got := ofNotice(fx); !slices.Equal(got, carried) || owed(s) {
				t.Fatalf("the later turn's end: N1's effects %v, still owed %t; want %v and not owed", got, owed(s), carried)
			}
		})
	}
}

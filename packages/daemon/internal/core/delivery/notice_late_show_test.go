package delivery_test

import (
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core"
	"github.com/sjawhar/legion/daemon/internal/core/delivery"
)

// A show of a launch that is down is not recorded: a notice_shown and a turn_ended of launch 1 read
// after launch 1's pod loss carry nothing, while N1's publish to launch 1 is begun and in flight and
// so still names launch 1's attempt. The notice stays owed and goes to launch 2.
func TestAShowOfALostLaunchReadAfterItsDownCarriesNothing(t *testing.T) {
	t.Parallel()
	const agent, notice = "arch", "N1"
	subject := core.DeliveryNoticeSubject(agent, notice)
	l := delivery.Defaults()
	facts := func(launch int64) delivery.Facts {
		return delivery.Facts{Launch: launch, Ready: true, Sendable: true, Recipient: true, Owner: "owner",
			Owners: []string{"owner"}, Role: "architect"}
	}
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

	s, fx := play(delivery.State{}, delivery.NewFacts(1_000, agent, facts(1)),
		delivery.NewNoticeReady(2_000, delivery.NoticeReady{Notice: notice, To: agent, Issue: "I"}),
		delivery.NewUp(3_000, delivery.Up{Agent: agent, Launch: 1}))
	i := slices.IndexFunc(fx, func(x delivery.Effect) bool {
		return x.Kind == delivery.EffectPublish && x.Publish.Notice == notice && x.Publish.Launch == 1 && x.Publish.Attempt == 1
	})
	if i < 0 {
		t.Fatalf("the facts, N1 and launch 1's up emit %v, want attempt 1 of N1 published to launch 1", ofNotice(fx))
	}
	publish := fx[i].ID
	started, _ := play(s, delivery.NewBegin(3_100, publish),
		delivery.NewTurnStarted(4_000, delivery.Turn{Agent: agent, Launch: 1, Obs: delivery.Obs{Conn: 1, Frame: 1}}))
	show := func(at core.Time) delivery.Event {
		return delivery.NewNoticeShown(at, delivery.NoticeShown{Agent: agent, Launch: 1, Notice: notice, Attempt: 1})
	}
	down := delivery.NewDown(6_000, delivery.Down{Agent: agent, Launch: 1, Cause: "pod gone", Cut: true})
	end := delivery.NewTurnEnded(7_000, delivery.Turn{Agent: agent, Launch: 1, Obs: delivery.Obs{Conn: 1, Frame: 2}})
	accepted := func(at core.Time) delivery.Event { return delivery.NewPublished(at, publish, delivery.PublishAccepted) }

	t.Run("control: with no down, the show and its turn's end carry N1 once", func(t *testing.T) {
		t.Parallel()
		after, fx := play(started, show(5_000), end)
		want := []delivery.EffectKind{delivery.EffectNoNeed, delivery.EffectNoticeCarried}
		if got := ofNotice(fx); !slices.Equal(got, want) || owed(after) {
			t.Fatalf("the show and the turn's end: N1's effects %v, still owed %t; want %v and not owed", got, owed(after), want)
		}
	})
	for _, c := range []struct {
		name   string
		events []delivery.Event
	}{
		{"the show and the turn's end read after the down, before the publish's result",
			[]delivery.Event{down, show(6_200), end, accepted(7_500)}},
		{"the show and the turn's end read after the down and the publish's result",
			[]delivery.Event{down, accepted(6_500), show(6_600), end}},
	} {
		t.Run(c.name+" carry nothing, and N1 goes to launch 2", func(t *testing.T) {
			t.Parallel()
			s, fx := play(started, c.events...)
			if got := ofNotice(fx); len(got) != 0 || !owed(s) {
				t.Fatalf("N1's effects %v, owed %t; want none and owed", got, owed(s))
			}
			s, fx = play(s, delivery.NewUp(8_000, delivery.Up{Agent: agent, Launch: 2}), delivery.NewFacts(8_000, agent, facts(2)))
			again := slices.ContainsFunc(fx, func(x delivery.Effect) bool {
				return x.Kind == delivery.EffectPublish && x.Publish.Notice == notice && x.Publish.Launch == 2
			})
			if !again || !owed(s) {
				t.Fatalf("launch 2's up and facts: N1's effects %v, owed %t; want a publish of N1 to launch 2 and owed", ofNotice(fx), owed(s))
			}
		})
	}
}

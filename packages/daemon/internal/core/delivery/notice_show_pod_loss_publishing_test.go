package delivery_test

import (
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core"
	"github.com/sjawhar/legion/daemon/internal/core/delivery"
)

// A turn of launch 1 shows notice N1 while N1's publish is begun and still in flight, and launch 1's
// pod is lost before that turn ends. A turn that a pod loss cut carries nothing, so a turn_ended of
// launch 1 read after the loss leaves N1 owed, and N1 goes again to launch 2. A begun publish cannot
// be taken back at the down, which is why this case differs from an accepted one.
func TestAPodLossCutsTheShowingTurnWhileItsPublishIsInFlight(t *testing.T) {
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
		return x.Kind == delivery.EffectPublish && x.Publish.Notice == notice && x.Publish.Recipient == agent &&
			x.Publish.Launch == 1 && x.Publish.Attempt == 1
	})
	if i < 0 {
		t.Fatalf("the facts, N1 and launch 1's up emit %v, want attempt 1 of N1 published to launch 1", ofNotice(fx))
	}
	publish := fx[i].ID
	// The executor begins the publish, so the down below cannot cancel it.
	shown, _ := play(s, delivery.NewBegin(3_100, publish),
		delivery.NewTurnStarted(4_000, delivery.Turn{Agent: agent, Launch: 1, Obs: delivery.Obs{Conn: 1, Frame: 1}}),
		delivery.NewNoticeShown(5_000, delivery.NoticeShown{Agent: agent, Launch: 1, Notice: notice, Attempt: 1}))
	lateEnd := delivery.NewTurnEnded(7_000, delivery.Turn{Agent: agent, Launch: 1, Obs: delivery.Obs{Conn: 1, Frame: 2}})

	t.Run("control: with no pod loss, that turn_ended carries N1 once", func(t *testing.T) {
		t.Parallel()
		after, fx := play(shown, lateEnd)
		want := []delivery.EffectKind{delivery.EffectNoNeed, delivery.EffectNoticeCarried}
		if got := ofNotice(fx); !slices.Equal(got, want) || owed(after) {
			t.Fatalf("the showing turn's end: N1's effects %v, still owed %t; want %v and not owed", got, owed(after), want)
		}
	})
	t.Run("a pod loss before the turn's end leaves N1 owed, and it goes to launch 2", func(t *testing.T) {
		t.Parallel()
		s, fx := play(shown, delivery.NewDown(6_000, delivery.Down{Agent: agent, Launch: 1, Cause: "pod gone", Cut: true}), lateEnd)
		if got := ofNotice(fx); len(got) != 0 || !owed(s) {
			t.Fatalf("the pod loss and a turn_ended of the lost launch after it: N1's effects %v, owed %t; want none and owed", got, owed(s))
		}
		s, fx = play(s, delivery.NewPublished(7_500, publish, delivery.PublishAccepted),
			delivery.NewUp(8_000, delivery.Up{Agent: agent, Launch: 2}), delivery.NewFacts(8_000, agent, facts(2)))
		again := slices.ContainsFunc(fx, func(x delivery.Effect) bool {
			return x.Kind == delivery.EffectPublish && x.Publish.Notice == notice && x.Publish.Launch == 2
		})
		if !again || !owed(s) {
			t.Fatalf("the late publish result and launch 2's up and facts: N1's effects %v, owed %t; want a publish of N1 to launch 2 and owed",
				ofNotice(fx), owed(s))
		}
	})
}

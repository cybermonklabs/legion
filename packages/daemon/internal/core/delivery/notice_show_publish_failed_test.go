package delivery_test

import (
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core"
	"github.com/sjawhar/legion/daemon/internal/core/delivery"
)

// A turn of launch 1 shows notice N1 while N1's publish is still in flight, and then that publish's
// result is a failure. Only the end of launch 1 clears a show, so the failed publish keeps it: the
// turn's end carries N1 once (no_need, then notice_carried), and N1 is not published again, also
// once its publish retry time has come.
func TestAFailedPublishAfterTheShowStillCarriesAtTheTurnsEnd(t *testing.T) {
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

	// Facts before the up tell N1's need, which the carriage takes back (no_need).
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
	publish := fx[i].ID
	shown, _ := play(s,
		delivery.NewTurnStarted(4_000, delivery.Turn{Agent: agent, Launch: 1, Obs: delivery.Obs{Conn: 1, Frame: 1}}),
		delivery.NewNoticeShown(5_000, delivery.NoticeShown{Agent: agent, Launch: 1, Notice: notice, Attempt: 1}))
	turnEnded := delivery.NewTurnEnded(7_000, delivery.Turn{Agent: agent, Launch: 1, Obs: delivery.Obs{Conn: 1, Frame: 2}})
	// The failed publish asks for a retry at 6_000 + PublishRetry; this tick comes after it.
	retryDue := delivery.NewTick(6_000 + l.PublishRetry + 1_000)
	carried := []delivery.EffectKind{delivery.EffectNoNeed, delivery.EffectNoticeCarried}
	endAndRetry := func(t *testing.T, s delivery.State) {
		t.Helper()
		s, fx := play(s, turnEnded)
		if got := ofNotice(fx); !slices.Equal(got, carried) || owed(s) {
			t.Errorf("the turn's end: N1's effects %v, still owed %t; want %v and not owed", got, owed(s), carried)
		}
		if _, fx = play(s, retryDue); len(ofNotice(fx)) != 0 {
			t.Errorf("the retry time after the turn's end: N1's effects %v, want none", ofNotice(fx))
		}
	}

	t.Run("control: without the failed publish, the turn's end carries N1 once and it is not published again", func(t *testing.T) {
		t.Parallel()
		endAndRetry(t, shown)
	})
	t.Run("a failed publish after the show keeps it: the turn's end carries N1 once and it is not published again", func(t *testing.T) {
		t.Parallel()
		s, fx := play(shown, delivery.NewPublished(6_000, publish, delivery.PublishFailed))
		if got := ofNotice(fx); len(got) != 0 || !owed(s) {
			t.Errorf("the failed publish: N1's effects %v, owed %t; want none and owed until the turn ends", got, owed(s))
		}
		endAndRetry(t, s)
	})
}

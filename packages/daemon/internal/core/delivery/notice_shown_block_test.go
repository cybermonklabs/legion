package delivery_test

import (
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core"
	"github.com/sjawhar/legion/daemon/internal/core/delivery"
)

// A block, or the loss of Recipient, that comes while the turn that showed notice N1 still runs
// keeps the shown attempt: that turn's end carries N1 (no_need, then notice_carried), and launch 1's
// down before it leaves N1 owed. An attempt not yet shown is voided and N1 routed again, as for any
// notice to an agent that takes none.
func TestAShownNoticeIsCarriedAtItsTurnsEndThoughItsRecipientIsBlocked(t *testing.T) {
	t.Parallel()
	const agent, notice = "arch", "N1"
	subject := core.DeliveryNoticeSubject(agent, notice)
	l := delivery.Defaults()
	facts := delivery.Facts{Launch: 1, Ready: true, Sendable: true, Recipient: true, Owner: "owner",
		Owners: []string{"owner"}, Role: "architect"}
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

	publishing, fx := play(delivery.State{}, delivery.NewFacts(1_000, agent, facts),
		delivery.NewNoticeReady(2_000, delivery.NoticeReady{Notice: notice, To: agent, Issue: "I"}),
		delivery.NewUp(3_000, delivery.Up{Agent: agent, Launch: 1}))
	i := slices.IndexFunc(fx, func(x delivery.Effect) bool {
		return x.Kind == delivery.EffectPublish && x.Publish.Notice == notice && x.Publish.Launch == 1 && x.Publish.Attempt == 1
	})
	if i < 0 {
		t.Fatalf("the facts, N1 and launch 1's up emit %v, want attempt 1 of N1 published to launch 1", ofNotice(fx))
	}
	accepted, _ := play(publishing, delivery.NewPublished(3_500, fx[i].ID, delivery.PublishAccepted))
	started := delivery.NewTurnStarted(4_000, delivery.Turn{Agent: agent, Launch: 1, Obs: delivery.Obs{Conn: 1, Frame: 1}})
	show := delivery.NewNoticeShown(5_000, delivery.NoticeShown{Agent: agent, Launch: 1, Notice: notice, Attempt: 1})
	down := delivery.NewDown(6_000, delivery.Down{Agent: agent, Launch: 1, Cause: "pod gone", Cut: true})
	ended := delivery.NewTurnEnded(7_000, delivery.Turn{Agent: agent, Launch: 1, Obs: delivery.Obs{Conn: 1, Frame: 2}})
	carried := []delivery.EffectKind{delivery.EffectNoNeed, delivery.EffectNoticeCarried}

	blocked, lost := facts, facts
	blocked.Sendable, blocked.Recipient, blocked.Blocked = false, false, delivery.BlockedBacklog
	lost.Sendable, lost.Recipient = false, false
	for _, phase := range []struct {
		name string
		s    delivery.State
	}{
		{"accepted", accepted},
		{"publishing", publishing},
	} {
		for _, change := range []struct {
			name  string
			facts delivery.Facts
		}{
			{"a block", blocked},
			{"a lost Recipient", lost},
		} {
			t.Run(change.name+" after the show of an attempt "+phase.name+" keeps it, and the turn's end carries N1", func(t *testing.T) {
				t.Parallel()
				s, fx := play(phase.s, started, show, delivery.NewFacts(5_500, agent, change.facts))
				if got := ofNotice(fx); len(got) != 0 || !owed(s) {
					t.Fatalf("the show and %s: N1's effects %v, owed %t; want none and owed until the turn ends", change.name, got, owed(s))
				}
				s, fx = play(s, ended)
				if got := ofNotice(fx); !slices.Equal(got, carried) || owed(s) {
					t.Errorf("the turn's end: N1's effects %v, still owed %t; want %v and not owed", got, owed(s), carried)
				}
			})
			t.Run(change.name+" after the show of an attempt "+phase.name+", then launch 1's down, leaves N1 owed", func(t *testing.T) {
				t.Parallel()
				s, fx := play(phase.s, started, show, delivery.NewFacts(5_500, agent, change.facts), down, ended)
				if slices.Contains(ofNotice(fx), delivery.EffectNoticeCarried) || !owed(s) {
					t.Errorf("the show, %s, the down and a late turn_ended: N1's effects %v, owed %t; want no notice_carried and owed",
						change.name, ofNotice(fx), owed(s))
				}
			})
			t.Run("control: "+change.name+" before the show voids the attempt "+phase.name+" and routes N1 again", func(t *testing.T) {
				t.Parallel()
				s, fx := play(phase.s, started, delivery.NewFacts(4_500, agent, change.facts), show, ended)
				if slices.Contains(ofNotice(fx), delivery.EffectNoticeCarried) || !owed(s) ||
					len(s.Notices) != 1 || s.Notices[0].Phase != delivery.NoticeWaiting || s.Notices[0].Route == agent {
					t.Errorf("%s, the show and the turn's end: N1's effects %v, owed %t, notices %+v; want no notice_carried, owed, "+
						"and N1 waiting on another route", change.name, ofNotice(fx), owed(s), s.Notices)
				}
			})
		}
	}
}

package delivery_test

import (
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core"
	"github.com/sjawhar/legion/daemon/internal/core/delivery"
)

// A turn that showed a notice carries it only when that launch's turn ends: notice_shown records the
// show, and the notice obligation closes (no_need, notice_carried, out of Owed) at the turn_ended of
// that launch. A pod loss or a launch end first leaves it owed, so its recipient is still a notice's
// recipient (INFRA-6532 R9 relaunch_only_desired, R14) and the notice goes again to the next launch.
func TestAShownNoticeIsCarriedWhenItsTurnEnds(t *testing.T) {
	t.Parallel()
	const agent, notice = "arch", "N1"
	subject := core.DeliveryNoticeSubject(agent, notice)
	facts := func(launch int64) delivery.Facts {
		return delivery.Facts{Launch: launch, Ready: true, Sendable: true, Recipient: true, Owner: "owner",
			Owners: []string{"owner"}, Role: "architect"}
	}
	type run struct {
		s       delivery.State
		effects [][]delivery.Effect
	}
	play := func(r run, events ...delivery.Event) run {
		for _, e := range events {
			var fx []delivery.Effect
			r.s, fx = delivery.Step(delivery.Defaults(), r.s, e)
			r.effects = append(r.effects, fx)
		}
		return r
	}
	owed := func(s delivery.State) bool {
		return slices.ContainsFunc(s.Owed, func(o delivery.Owed) bool { return o.Kind == delivery.KindNotice && o.Subject == subject })
	}
	count := func(effects [][]delivery.Effect, match func(delivery.Effect) bool) int {
		n := 0
		for _, fx := range effects {
			for _, x := range fx {
				if match(x) {
					n++
				}
			}
		}
		return n
	}
	isCarry := func(x delivery.Effect) bool {
		return x.Kind == delivery.EffectNoticeCarried && x.NoticeCarried.Notice == notice
	}
	isNoNeed := func(x delivery.Effect) bool {
		return x.Kind == delivery.EffectNoNeed && x.Need.Agent == agent && x.Need.Ref == notice
	}
	publishTo := func(launch int64) func(delivery.Effect) bool {
		return func(x delivery.Effect) bool {
			return x.Kind == delivery.EffectPublish && x.Publish.Notice == notice && x.Publish.Recipient == agent &&
				x.Publish.Launch == launch
		}
	}
	kinds := func(effects [][]delivery.Effect) []delivery.EffectKind {
		var out []delivery.EffectKind
		for _, fx := range effects {
			for _, x := range fx {
				out = append(out, x.Kind)
			}
		}
		return out
	}
	// The architect's facts come before its session is up, so notice N1 is told as a need of it; then
	// launch 1 comes up, N1 is published to it and accepted, and a turn of launch 1 starts and shows it.
	shown := func(t *testing.T) run {
		t.Helper()
		r := play(run{}, delivery.NewFacts(1, agent, facts(1)),
			delivery.NewNoticeReady(2, delivery.NoticeReady{Notice: notice, To: agent, Issue: "I"}),
			delivery.NewUp(3, delivery.Up{Agent: agent, Launch: 1}))
		if count(r.effects[1:2], func(x delivery.Effect) bool {
			return x.Kind == delivery.EffectNeed && x.Need.Agent == agent && x.Need.Ref == notice
		}) != 1 {
			t.Fatalf("notice_ready emits %v, want the need of %s", kinds(r.effects[1:2]), notice)
		}
		i := slices.IndexFunc(r.effects[2], publishTo(1))
		if i < 0 {
			t.Fatalf("launch 1's up emits %v, want a publish of %s to launch 1", kinds(r.effects[2:3]), notice)
		}
		r = play(r, delivery.NewPublished(4, r.effects[2][i].ID, delivery.PublishAccepted),
			delivery.NewTurnStarted(5, delivery.Turn{Agent: agent, Launch: 1, Obs: delivery.Obs{Conn: 1, Frame: 1}}),
			delivery.NewNoticeShown(6, delivery.NoticeShown{Agent: agent, Launch: 1, Notice: notice, Attempt: 1}))
		r.effects = r.effects[len(r.effects)-1:]
		return r
	}
	turnEnded := delivery.NewTurnEnded(7, delivery.Turn{Agent: agent, Launch: 1, Obs: delivery.Obs{Conn: 1, Frame: 2}})

	t.Run("control: a show followed by its turn's end carries the notice once", func(t *testing.T) {
		t.Parallel()
		r := play(shown(t), turnEnded)
		if n := count(r.effects, isCarry); n != 1 || owed(r.s) {
			t.Fatalf("over the show and the turn's end: %d notice_carried of %s, still owed %v; want 1 and not owed", n, notice, owed(r.s))
		}
	})
	t.Run("a shown notice stays owed until that launch's turn ends, then closes", func(t *testing.T) {
		t.Parallel()
		r := shown(t)
		if n, m := count(r.effects, isCarry), count(r.effects, isNoNeed); n != 0 || m != 0 || !owed(r.s) {
			t.Errorf("at notice_shown: %d notice_carried, %d no_need, owed %v; want 0, 0 and owed until the turn ends", n, m, owed(r.s))
		}
		r = play(run{s: r.s}, turnEnded)
		if n, m := count(r.effects, isCarry), count(r.effects, isNoNeed); n != 1 || m != 1 || owed(r.s) {
			t.Errorf("at turn_ended: %d notice_carried, %d no_need, owed %v; want 1, 1 and not owed", n, m, owed(r.s))
		}
	})
	for _, c := range []struct {
		name string
		down delivery.Down
	}{
		{"a pod loss", delivery.Down{Agent: agent, Launch: 1, Cause: "pod gone", Cut: true}},
		{"a launch end", delivery.Down{Agent: agent, Launch: 1, Cause: "died"}},
	} {
		t.Run(c.name+" after the show leaves the notice owed, and it goes to the next launch", func(t *testing.T) {
			t.Parallel()
			r := play(shown(t), delivery.NewDown(7, c.down))
			if n, m := count(r.effects, isCarry), count(r.effects, isNoNeed); n != 0 || m != 0 || !owed(r.s) {
				t.Errorf("after the show and the down: %d notice_carried, %d no_need, owed %v; want 0, 0 and owed, its need still told",
					n, m, owed(r.s))
			}
			r = play(run{s: r.s}, delivery.NewUp(8, delivery.Up{Agent: agent, Launch: 2}), delivery.NewFacts(8, agent, facts(2)))
			if count(r.effects, publishTo(2)) != 1 {
				t.Errorf("launch 2's up and facts emit %v, want one publish of %s to launch 2", kinds(r.effects), notice)
			}
		})
	}
}

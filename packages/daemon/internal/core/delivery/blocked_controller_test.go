package delivery_test

import (
	"fmt"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core/delivery"
)

const (
	ctl = "ctl"
	n2  = "N2"
)

// Where a notice to a blocked controller goes is not settled (doc.go, Routing), so neither test
// asserts a route: each holds only what every route keeps.
func TestABlockedControllerIsNotPublishedToAgainAndAgain(t *testing.T) {
	after, effects := controllerFactsStep(t, delivery.BlockedBacklog)
	checkPublishes(t, after, effects)
}

func TestAnUnblockedControllerIsPublishedToOnce(t *testing.T) {
	after, effects := controllerFactsStep(t, "")
	checkPublishes(t, after, effects)
	if got, to := publishesOf(effects, n2); got != 1 {
		t.Errorf("the step published notice %s %d times, to %v; want exactly 1", n2, got, to)
	}
}

// N2's first publish fails before the step so that its next publish falls in the step, where the
// control can count it: a notice still publishing to an agent that is not blocked is not published
// again.
func controllerFactsStep(t *testing.T, blocked string) (delivery.State, []delivery.Effect) {
	t.Helper()
	l := delivery.Defaults()
	facts := delivery.Facts{Launch: 1, Ready: true, Recipient: true, Controller: true}
	var s delivery.State
	var effects []delivery.Effect
	for _, e := range []delivery.Event{
		delivery.NewFacts(1000, ctl, facts),
		delivery.NewUp(1000, delivery.Up{Agent: ctl, Launch: 1}),
		delivery.NewNoticeReady(1000, delivery.NoticeReady{Notice: n2, To: ctl}),
	} {
		s, effects = delivery.Step(l, s, e)
	}
	first := publishEffects(effects)
	if len(first) != 1 || first[0].Publish.Notice != n2 || first[0].Publish.Recipient != ctl {
		t.Fatalf("setup: notice_ready published %+v, want one publish of %s to %s", first, n2, ctl)
	}
	s, _ = delivery.Step(l, s, delivery.NewPublished(2000, first[0].ID, delivery.PublishFailed))
	if len(s.Notices) != 1 || s.Notices[0].ID != n2 || s.Notices[0].Route != ctl || s.Notices[0].Phase != delivery.NoticeWaiting {
		t.Fatalf("setup: notices before the step are %+v, want only %s, waiting and routed to %s", s.Notices, n2, ctl)
	}

	facts.Blocked = blocked
	after, effects := delivery.Step(l, s, delivery.NewFacts(2000+l.PublishRetry, ctl, facts))
	sess, ok := sessionOf(after, ctl)
	if !ok || !sess.Known || !sess.Up || sess.Launch != sess.Facts.Launch || !sess.Facts.Ready || !sess.Facts.Recipient ||
		!sess.Facts.Controller || sess.Facts.Blocked != blocked {
		t.Fatalf("setup: %s after the step is %+v, want it known, up on its facts' launch, ready, a recipient and the "+
			"controller, with Blocked %q", ctl, sess, blocked)
	}
	return after, effects
}

func checkPublishes(t *testing.T, after delivery.State, effects []delivery.Effect) {
	t.Helper()
	type send struct{ notice, recipient string }
	counts := map[send]int{}
	var sends []send
	for _, f := range publishEffects(effects) {
		k := send{f.Publish.Notice, f.Publish.Recipient}
		if counts[k] == 0 {
			sends = append(sends, k)
		}
		counts[k]++
	}
	for _, k := range sends {
		if sess, _ := sessionOf(after, k.recipient); sess.Facts.Blocked != "" {
			t.Errorf("the step published notice %s to %s, whose facts say Blocked %q, %d times; want 0",
				k.notice, k.recipient, sess.Facts.Blocked, counts[k])
		}
	}
	checked := map[string]bool{}
	for _, k := range sends {
		if checked[k.notice] {
			continue
		}
		checked[k.notice] = true
		if got, to := publishesOf(effects, k.notice); got > 1 {
			t.Errorf("the step published notice %s %d times, to %v; want at most 1", k.notice, got, to)
		}
	}
}

func publishEffects(effects []delivery.Effect) []delivery.Effect {
	var pubs []delivery.Effect
	for _, f := range effects {
		if f.Kind == delivery.EffectPublish {
			pubs = append(pubs, f)
		}
	}
	return pubs
}

func publishesOf(effects []delivery.Effect, notice string) (int, []string) {
	total := 0
	counts := map[string]int{}
	var recipients []string
	for _, f := range publishEffects(effects) {
		if f.Publish.Notice != notice {
			continue
		}
		total++
		if counts[f.Publish.Recipient] == 0 {
			recipients = append(recipients, f.Publish.Recipient)
		}
		counts[f.Publish.Recipient]++
	}
	to := make([]string, 0, len(recipients))
	for _, r := range recipients {
		to = append(to, fmt.Sprintf("%s %d times", r, counts[r]))
	}
	return total, to
}

func sessionOf(s delivery.State, agent string) (delivery.Session, bool) {
	for _, sess := range s.Sessions {
		if sess.Agent == agent {
			return sess, true
		}
	}
	return delivery.Session{}, false
}

package agentrun_test

import (
	"testing"
	"testing/synctest"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/agentrun/agentruntest"
	"github.com/cybermonklabs/legion/packages/envoy/launcherwire"
)

func line(t *testing.T, conversation *stream[launcherwire.ConversationAnswer]) launcherwire.ConversationOpen {
	t.Helper()
	open, ok := conversation.next().(launcherwire.ConversationOpen)
	if !ok {
		t.Fatal("the conversation is not open")
	}
	return open
}

func ended(turn string, reason launcherwire.EndReason) launcherwire.EndedTurn {
	return launcherwire.EndedTurn{Turn: turn, Reason: reason}
}

func TestConversationTellsEachTurnAndItsEnd(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		finish := make(chan struct{})
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
			turn.Show()
			turn.Until(finish)
			return agentruntest.Outcome{}
		}
		r.launch()
		conversation := r.follow("")
		if first := line(t, conversation); first.Turn != "" || first.Ended != nil || first.Gap || first.Conversation != r.opened {
			t.Fatalf("got the first line %+v", first)
		}
		turn := r.turn("m1", "Do it.").next().(launcherwire.TurnStarted).Turn
		if running := line(t, conversation); running.Turn != turn || running.Ended != nil {
			t.Fatalf("got the line %+v, want the turn %s", running, turn)
		}
		conversation.silent()
		close(finish)
		if over := line(t, conversation); over.Turn != "" || over.Ended == nil || *over.Ended != ended(turn, launcherwire.EndReasonCompleted) {
			t.Fatalf("got the line %+v, want the end of the turn %s", over, turn)
		}
		conversation.silent()
	})
}

func TestConversationSendsTheEndsThatAPluginMissed(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := start(t)
		var turns []string
		for _, message := range []string{"m1", "m2", "m3"} {
			turns = append(turns, r.turn(message, "Do "+message).next().(launcherwire.TurnStarted).Turn)
			pass(time.Second)
		}
		newest := r.follow("")
		if first := line(t, newest); first.Ended == nil || first.Ended.Turn != turns[2] || first.Gap {
			t.Fatalf("got the first line %+v, want the newest end", first)
		}
		newest.silent()

		missed := r.follow(turns[0])
		for _, turn := range turns[1:] {
			if next := line(t, missed); next.Ended == nil || *next.Ended != ended(turn, launcherwire.EndReasonCompleted) || next.Gap {
				t.Fatalf("got the line %+v, want the end of the turn %s", next, turn)
			}
		}
		missed.silent()

		if first := line(t, r.follow(turns[2])); first.Ended != nil || first.Gap {
			t.Fatalf("got the first line %+v, want one without an end", first)
		}
		if first := line(t, r.follow("a turn of another agent")); !first.Gap || first.Ended == nil || first.Ended.Turn != turns[2] {
			t.Fatalf("got the first line %+v, want a gap and the newest end", first)
		}
	})
}

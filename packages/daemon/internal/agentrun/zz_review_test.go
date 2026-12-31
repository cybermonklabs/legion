package agentrun_test

import (
	"fmt"
	acp "github.com/coder/acp-go-sdk"
	"github.com/sjawhar/envoy/launcherwire"
	"github.com/sjawhar/envoy/legionacp"
	"github.com/sjawhar/legion/daemon/internal/agentrun"
	"github.com/sjawhar/legion/daemon/internal/agentrun/agentruntest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

func TestReviewEqualMessagesNeedDistinctEvidence(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := steered(t)
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
			turn.Show()
			if turn.Text() == "Seed." {
				first := <-turn.Steers()
				<-turn.Steers()
				turn.ShowSteered(first)
			}
			return agentruntest.Outcome{}
		}
		v := r.viewAs(ana, "write")
		r.turn("seed", "Seed.").next()
		pass(time.Second)
		v.steer("different-1", "Yes.", legionacp.OutcomeInjected)
		v.steer("different-2", "Yes.", legionacp.OutcomeInjected)
		pass(time.Minute)
		t.Logf("program prompts: %q; client states: %q", r.prompts(), v.states)
		wantPrompts(t, r, "Seed.", "Yes.")
	})
}

func TestReviewRecoveryMustNotGuessRetryWriter(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := steered(t)
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
			turn.Show()
			turn.ShowSteered(<-turn.Steers())
			return turn.Hold()
		}
		a := r.viewAs(ana, "write")
		r.turn("seed", "Seed.").next()
		pass(time.Second)
		a.steer("same-id", "Original message.", legionacp.OutcomeInjected)
		pass(20 * time.Millisecond)
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome { return turn.Reply("Done.") }
		r.dies()
		pass(time.Minute)
		b := r.viewAs(ben, "write")
		b.steer("same-id", "Original message.", legionacp.OutcomeInjected)
		pass(time.Second)
		r.dies()
		replayed := r.view("watch").messages()
		t.Logf("replayed messages: %q", replayed)
		for _, line := range replayed {
			if strings.Contains(line, "Original message.") && strings.Contains(line, ben) {
				t.Errorf("retrying person was assigned to the original person's message: %s", line)
			}
		}
	})
}

func TestReviewReplayAfterEightDaysDoesNotDeliverAgain(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := steered(t)
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome { return turn.Reply("Done.") }
		v := r.viewAs(ana, "write")
		v.ended(v.prompt("old-id", "Do it once."), `{"stopReason":"end_turn"}`)
		pass(8 * 24 * time.Hour)
		r.dies()
		v = r.viewAs(ana, "write")
		asked := v.asks("old-id", "Do it once.")
		pass(time.Second)
		t.Logf("steering answer after restart: %s", v.answers[asked])
		if string(v.answers[asked]) == `{"outcome":"promptRequired","reason":"noRunningTurn"}` {
			v.ended(v.prompt("old-id", "Do it once."), `{"stopReason":"end_turn"}`)
		}
		t.Logf("program prompts: %q", r.prompts())
		if got := r.prompts(); len(got) != 1 {
			t.Errorf("ID delivered more than once: %s", fmt.Sprint(got))
		}
	})
}

var _ acp.StopReason

func TestReviewRecoveryAfterCompletedTurnMustNotGuessWriter(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := steered(t)
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
			turn.Show()
			turn.ShowSteered(<-turn.Steers())
			return agentruntest.Outcome{}
		}
		a := r.viewAs(ana, "write")
		r.turn("seed", "Seed.").next()
		pass(time.Second)
		a.steer("same-id", "Original message.", legionacp.OutcomeInjected)
		pass(20 * time.Millisecond)
		r.dies()
		b := r.viewAs(ben, "write")
		b.steer("same-id", "Original message.", legionacp.OutcomeInjected)
		pass(time.Second)
		r.dies()
		replayed := r.view("watch").messages()
		t.Logf("replayed messages: %q", replayed)
		for _, line := range replayed {
			if strings.Contains(line, "Original message.") && strings.Contains(line, ben) {
				t.Errorf("retrying person was assigned to the original person's message: %s", line)
			}
		}
	})
}

func TestReviewUnreadMessageAfterCompletedPromptGetsState(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := steered(t)
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
			return agentruntest.Outcome{}
		}
		v := r.viewAs(ana, "write")
		v.ended(v.prompt("unread", "Do it."), `{"stopReason":"end_turn"}`)
		pass(time.Hour)
		t.Logf("program prompts: %q; client states: %q", r.prompts(), v.states)
		for _, state := range v.states {
			if state == "unread is saved" || state == "unread is dropped" || state == "unread is refused" {
				return
			}
		}
		t.Error("completed prompt has no eventual message state")
	})
}

func TestReviewRecoveryWhenWriterWasNotSaved(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := steered(t)
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
			turn.Show()
			turn.ShowSteered(<-turn.Steers())
			return agentruntest.Outcome{}
		}
		a := r.viewAs(ana, "write")
		r.turn("seed", "Seed.").next()
		pass(time.Second)
		a.steer("same-id", "Original message.", legionacp.OutcomeInjected)
		pass(20 * time.Millisecond)
		r.dies()
		if err := r.end(); err != nil {
			t.Fatal(err)
		}
		// A sudden death before keepWriter leaves no writer entry for this message.
		if err := os.Remove(filepath.Join(r.dir, "writers.jsonl")); err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
		r.launch()
		b := r.viewAs(ben, "write")
		b.steer("same-id", "Original message.", legionacp.OutcomeInjected)
		pass(time.Second)
		r.dies()
		replayed := r.view("watch").messages()
		t.Logf("replayed messages: %q", replayed)
		for _, line := range replayed {
			if strings.Contains(line, "Original message.") && strings.Contains(line, ben) {
				t.Errorf("retrying person was assigned to the original person's message: %s", line)
			}
		}
	})
}

func TestReviewJobResultDoesNotReleaseStoppedMessage(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := withJobs(t)
		r.agent.Steering, r.agent.Unshown = true, true
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
			turn.Show()
			if turn.Text() == "Seed." {
				return turn.Hold()
			}
			return agentruntest.Outcome{}
		}
		r.launch()
		v := r.viewAs(ana, "write")
		turn := r.turn("seed", "Seed.").next().(launcherwire.TurnStarted).Turn
		pass(time.Second)
		v.steer("held-id", "Hold this.", legionacp.OutcomeInjected)
		v.stop(turn)
		pass(10 * time.Second)
		v.steer("held-id", "Hold this.", held)
		r.jobEnds("job:1", "Background result.")
		pass(time.Minute)
		t.Logf("program prompts after stop and job result: %q", r.prompts())
		if len(r.prompts()) != 1 {
			t.Error("background result started work after the stop")
		}
	})
}

func TestReviewSavedMessagesReleasePromptMemory(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := steered(t)
		finish := make(chan struct{})
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
			turn.Show()
			if turn.Text() == "HOLD" {
				turn.Until(finish)
			}
			return agentruntest.Outcome{}
		}
		v := r.viewAs(ana, "write")
		owner := reflect.ValueOf(r.daemon.orders()).Elem()
		kept := func() (int, int) {
			entries := owner.FieldByName("messages")
			bytes := 0
			iter := entries.MapRange()
			for iter.Next() {
				blocks := iter.Value().Elem().FieldByName("turn").Elem().FieldByName("blocks")
				for i := 0; i < blocks.Len(); i++ {
					text := blocks.Index(i).FieldByName("Text")
					if !text.IsNil() {
						bytes += len(text.Elem().FieldByName("Text").String())
					}
				}
			}
			return entries.Len(), bytes
		}
		v.prompt("live-control", "HOLD")
		pass(time.Second)
		n, b := kept()
		if n != 1 || b != len("HOLD") {
			t.Fatalf("control could not see the running message: %d entries, %d text bytes", n, b)
		}
		close(finish)
		pass(time.Second)
		const count = 16
		const size = 65536
		for i := 0; i < count; i++ {
			v.ended(v.prompt(fmt.Sprint("saved-", i), fmt.Sprintf("%06d", i)+strings.Repeat("x", size-6)), `{"stopReason":"end_turn"}`)
			pass(time.Second)
		}
		n, b = kept()
		t.Logf("runner messages retains %d entries and %d prompt text bytes after all 17 prompts were saved and completed", n, b)
		if n != 0 || b != 0 {
			t.Error("saved messages retain every full turn/prompt indefinitely")
		}
	})
}

func TestReviewLatePromptPersistenceStillGetsSaved(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		r.wrap = func(p agentrun.Program) agentrun.Program { return namesNoPrompt{p} }
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
			time.AfterFunc(10*time.Second, turn.Show)
			return agentruntest.Outcome{}
		}
		r.launch()
		v := r.viewAs(ana, "write")
		v.ended(v.prompt("late", "Do it."), `{"stopReason":"end_turn"}`)
		pass(time.Minute)
		wantShown(t, r, "Do it.", 1)
		t.Logf("conversation contains Do it.; client states after one minute: %q", v.states)
		for _, state := range v.states {
			if state == "late is saved" {
				return
			}
		}
		t.Error("saved conversation gained the prompt after 10 seconds but no saved state arrived")
	})
}

func TestReviewEqualTextControlWithTwoSavedRows(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := steered(t)
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
			turn.Show()
			first, second := <-turn.Steers(), <-turn.Steers()
			turn.ShowSteered(first)
			turn.ShowSteered(second)
			return agentruntest.Outcome{}
		}
		v := r.viewAs(ana, "write")
		r.turn("seed", "Seed.").next()
		pass(time.Second)
		v.steer("distinct-1", "Yes.", legionacp.OutcomeInjected)
		v.steer("distinct-2", "Yes.", legionacp.OutcomeInjected)
		pass(time.Minute)
		wantShown(t, r, "Yes.", 2)
		wantPrompts(t, r, "Seed.")
	})
}

func TestReviewRefusedDeliveryStaysRefusedForSameID(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		r.wrap = func(p agentrun.Program) agentrun.Program { return withholds{p} }
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome { return turn.Reply("Done.") }
		r.launch()
		v := r.viewAs(ana, "write")
		refused := v.prompt("one-id", "/plan work")
		pass(time.Second)
		if v.refused[refused] == nil {
			t.Fatal("control: /plan was not refused")
		}
		v.prompt("one-id", "Run it now.")
		pass(time.Second)
		t.Logf("same ID was first refused; program prompts: %q; states: %q", r.prompts(), v.states)
		if len(r.prompts()) != 0 {
			t.Error("a delivery marked refused subsequently went in")
		}
	})
}

package agentrun_test

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/envoy/legionacp"
	"github.com/sjawhar/legion/daemon/internal/agentrun/agentruntest"
)

func TestMsgReview3FirstWriterSurvivesUnprovenRestart(t *testing.T) {
	for _, first := range []string{ana, ""} {
		t.Run(fmt.Sprintf("first=%q", first), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := steered(t)
				r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
					turn.Show()
					select {
					case <-turn.Steers():
					case <-turn.Done():
					}
					return turn.Hold()
				}
				r.turn("seed", "Seed.").next()
				pass(time.Second)
				r.viewAs(first, "write").steer("unproven-id", "Use main.", legionacp.OutcomeInjected)
				pass(time.Second)
				r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome { return turn.Reply("Done.") }
				r.dies()
				pass(time.Minute)
				v := r.viewAs(ben, "write")
				v.steer("unproven-id", "Use main.", free)
				v.ended(v.prompt("unproven-id", "Use main."), `{"stopReason":"end_turn"}`)
				pass(time.Minute)
				r.dies()
				lines := strings.Join(r.view("watch").messages(), "\n")
				t.Logf("first=%q replayed messages:\n%s", first, lines)
				if !strings.Contains(lines, fmt.Sprintf("%q: Use main. by %q", "unproven-id", first)) {
					t.Fatalf("the first writer was not retained")
				}
			})
		})
	}
}

func TestMsgReview3UnreadSavedMessageSurvivesRestart(t *testing.T) {
	for _, restart := range []bool{false, true} {
		t.Run(fmt.Sprint(restart), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r, s := scripted(t)
				r.agent.Steering, r.agent.Unshown, s.silent = true, true, true
				s.unseen.Store(true)
				finish := make(chan struct{})
				r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
					turn.Show()
					if turn.Text() == "Seed." {
						turn.ShowSteered(<-turn.Steers())
						<-finish
					}
					return agentruntest.Outcome{}
				}
				r.launch()
				r.turn("seed", "Seed.").next()
				v := r.viewAs(ana, "write")
				v.steer("unread-id", "Read the log.", legionacp.OutcomeInjected)
				pass(200 * time.Millisecond)
				v.wantStates("unread-id", "saved")
				close(finish)
				synctest.Wait()
				if restart {
					r.dies()
				}
				pass(time.Minute)
				r.viewAs(ana, "write").steer("unread-id", "Read the log.", legionacp.OutcomeInjected)
				t.Logf("restart=%v prompts=%q", restart, r.prompts())
				if got := r.prompts(); len(got) != 2 || !strings.Contains(got[1], "at the very end of your turn") {
					t.Fatalf("a saved message with no later model request got no continuation turn")
				}
			})
		})
	}
}

func TestMsgReview3GoodEndSurvivesEightDaysBeforeClaim(t *testing.T) {
	for _, delay := range []time.Duration{0, 8 * 24 * time.Hour} {
		t.Run(delay.String(), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := steered(t)
				r.agent.Play = func(*agentruntest.Turn) agentruntest.Outcome { return agentruntest.Outcome{} }
				v := r.viewAs(ana, "write")
				v.ended(v.prompt("saved-id", "Keep this fact."), `{"stopReason":"end_turn"}`)
				v.wantStates("saved-id", "saved")
				r.dies()
				pass(delay)
				r.dies()
				v = r.viewAs(ana, "write")
				v.ended(v.prompt("saved-id", "Keep this fact."), `{"stopReason":"end_turn"}`)
				pass(time.Minute)
				t.Logf("delay=%s prompts=%q", delay, r.prompts())
				if len(r.prompts()) != 1 {
					t.Fatalf("a client message already reported saved was sent again")
				}
			})
		})
	}
}

func TestMsgReview3SavedGoodEndSurvivesAWriterFileFailure(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := steered(t)
		r.agent.Play = func(*agentruntest.Turn) agentruntest.Outcome { return agentruntest.Outcome{} }
		claims := filepath.Join(r.dir, "writers.jsonl")
		if err := os.Mkdir(claims, 0o700); err != nil {
			t.Fatal(err)
		}
		v := r.viewAs(ana, "write")
		v.ended(v.prompt("saved-id", "Keep this fact."), `{"stopReason":"end_turn"}`)
		v.wantStates("saved-id", "saved")
		pass(time.Minute)
		r.dies()
		if err := os.Remove(claims); err != nil {
			t.Fatal(err)
		}
		pass(8 * 24 * time.Hour)
		r.dies()
		v = r.viewAs(ana, "write")
		v.ended(v.prompt("saved-id", "Keep this fact."), `{"stopReason":"end_turn"}`)
		pass(time.Minute)
		t.Logf("saved before the writer file worked; prompts=%q", r.prompts())
		if len(r.prompts()) != 1 {
			t.Fatal("a message with a saved good-end proof was sent again after writer recovery")
		}
	})
}

func TestMsgReview3UnreadClaimSurvivesAJournalSaveFailure(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r, s := scripted(t)
		r.agent.Steering, r.agent.Unshown, s.silent = true, true, true
		s.unseen.Store(true)
		var seed *agentruntest.Turn
		var steering string
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
			turn.Show()
			if turn.Text() == "Seed." {
				seed, steering = turn, <-turn.Steers()
			}
			return agentruntest.Outcome{}
		}
		r.launch()
		r.turn("seed", "Seed.").next()
		v := r.viewAs(ana, "write")
		v.steer("unread-id", "Read the log.", legionacp.OutcomeInjected)
		back := r.journalAway()
		seed.ShowSteered(steering)
		pass(time.Second)
		if records, err := os.ReadFile(filepath.Join(r.dir, "writers.jsonl")); err != nil || !strings.Contains(string(records), `"delivery":"unread-id"`) {
			t.Fatalf("the proof never reached its writer-file step: %s (%v)", records, err)
		}
		back()
		r.dies()
		pass(time.Minute)
		v = r.viewAs(ana, "write")
		v.steer("unread-id", "Read the log.", legionacp.OutcomeInjected)
		v.wantStates("unread-id", "saved")
		t.Logf("after a writer claim but a failed journal save, prompts=%q", r.prompts())
		if got := r.prompts(); len(got) != 2 || !strings.Contains(got[1], "at the very end of your turn") {
			t.Fatal("the saved unread message got no continuation after the journal recovered")
		}
	})
}

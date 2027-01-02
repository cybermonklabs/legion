package agentrun_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/envoy/launcherwire"
	"github.com/sjawhar/envoy/legionacp"
	"github.com/sjawhar/legion/daemon/internal/agentrun"
	"github.com/sjawhar/legion/daemon/internal/agentrun/agentruntest"
)

const keep = "Keep the task's word."

type compacted struct {
	agentrun.Compaction
	err error
}

func (r *rig) compact() <-chan compacted {
	done := make(chan compacted, 1)
	orders, conversation := r.daemon.orders(), r.opened
	go func() {
		got, err := orders.Compact(context.Background(), conversation, keep)
		done <- compacted{got, err}
	}()
	synctest.Wait()
	return done
}

func (r *rig) wantCompaction(done <-chan compacted, want bool, reason string) {
	r.t.Helper()
	synctest.Wait()
	select {
	case got := <-done:
		if got.err != nil || got.Done != want || !strings.Contains(got.Reason, reason) || (got.Reason == "") != want {
			r.t.Fatalf("the order was answered %+v, want done %v and a reason with %q", got, want, reason)
		}
	default:
		r.t.Fatal("the order has no answer")
	}
}

func compacts(statuses ...string) func(*agentruntest.Turn) agentruntest.Outcome {
	return func(turn *agentruntest.Turn) agentruntest.Outcome {
		if !strings.HasPrefix(turn.Text(), "/compact") {
			return turn.Reply("OK")
		}
		for _, status := range statuses {
			turn.Compaction(status)
		}
		return agentruntest.Outcome{}
	}
}

func TestCompactionIsATurnThatTheProgramConfirms(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		r.agent.Play = compacts("in_progress", "completed", "completed")
		r.launch()
		before := len(r.daemon.all())
		r.wantCompaction(r.compact(), true, "")
		wantPrompts(t, r, "/compact "+keep)
		wantReasons(t, r, launcherwire.EndReasonCompleted)
		synctest.Wait()
		states := r.daemon.all()[before:]
		if len(states) != 4 || states[0].Turn == "" || states[1].Turn != states[0].Turn || states[2].Turn != "" || r.daemon.ends()[0].Turn != states[0].Turn ||
			!states[2].EndsUnsent || states[3].Turn != "" || states[3].EndsUnsent {
			t.Fatalf("the daemon got the states %+v, want the start of the compaction's turn, its request to the model, its end, and then that the end went out", states)
		}
		if !states[0].Compacting || !states[1].Compacting || states[2].Compacting || !r.daemon.ends()[0].Compaction {
			t.Errorf("the daemon got the states %+v and the end %+v, want that both say it is a compaction while it is one", states, r.daemon.ends()[0])
		}
	})
}

// A turn that asked the model nothing does not end a wait that the agent declared, and each other turn does. So the daemon
// hears it while the turn runs, and again at the first request to the model. The end keeps it, beside the stop of a person.
func TestTheDaemonHearsWhetherATurnAskedTheModel(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		text, steered string
		stops, silent bool
		unasked, ends []bool
	}{
		"a command that Claude Code answers itself": {text: "/context", unasked: []bool{true}, ends: []bool{true}},
		"such a command that a person stops":        {text: "/context", stops: true, unasked: []bool{true}, ends: []bool{true}},
		"a message that comes into such a command":  {text: "/context", steered: "Say GULL.", unasked: []bool{true, false}, ends: []bool{true, false}},
		"a message": {text: "Do it.", unasked: []bool{true, false}, ends: []bool{false}},
		"a message to a program that cannot say when it asks": {text: "Do it.", silent: true, unasked: []bool{false}, ends: []bool{false}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r, script := scripted(t)
				script.silent = tc.silent
				r.agent.Steering, r.agent.Commands, r.agent.Local = true, []string{"context"}, []string{"context"}
				r.launch()
				before, v := len(r.daemon.all()), r.view("write")
				v.prompt("m-1", tc.text)
				pass(15 * time.Millisecond)
				if tc.steered != "" {
					v.steer("m-2", tc.steered, legionacp.OutcomeInjected)
				}
				if tc.stops {
					wantStop(t, r.stopTurn(r.running()).next(), launcherwire.StopOutcomeStopped)
				}
				pass(time.Minute)
				var told []bool
				for _, state := range r.daemon.all()[before:] {
					if state.Turn != "" {
						told = append(told, state.Unasked)
					} else if state.Unasked {
						t.Errorf("the daemon got the state %+v, which names no turn and says that it asked the model nothing", state)
					}
				}
				if told = slices.Compact(told); !slices.Equal(told, tc.unasked) {
					t.Errorf("while the turn ran, the daemon heard that it had asked the model nothing: %t, want %t", told, tc.unasked)
				}
				var ends []bool
				for _, end := range r.daemon.ends() {
					ends = append(ends, end.Unasked)
				}
				if !slices.Equal(ends, tc.ends) {
					t.Errorf("the ends of the turns say that they asked the model nothing: %t, want %t", ends, tc.ends)
				}
			})
		})
	}
}

func TestCompactionThatDidNothingSaysWhyAndIsNotTriedAgain(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		play   func(*agentruntest.Turn) agentruntest.Outcome
		reason string
		end    launcherwire.EndReason
	}{
		"nothing to compact": {
			play:   func(turn *agentruntest.Turn) agentruntest.Outcome { return turn.Reply("Error: No messages to compact") },
			reason: "Error: No messages to compact", end: launcherwire.EndReasonCompleted,
		},
		"nothing to compact, and a notice says so": {
			play: func(turn *agentruntest.Turn) agentruntest.Outcome {
				turn.Show()
				turn.Warn("Not enough messages to compact.")
				return agentruntest.Outcome{}
			},
			reason: "Not enough messages to compact.", end: launcherwire.EndReasonCompleted,
		},
		"the model failed": {
			play: compacts("in_progress", "failed"), reason: "the summary failed", end: launcherwire.EndReasonFailed,
		},
		"the prompt failed": {
			play:   func(*agentruntest.Turn) agentruntest.Outcome { return agentruntest.Overloaded() },
			reason: "529 Overloaded", end: launcherwire.EndReasonFailed,
		},
		"the program said nothing": {
			play: compacts(), reason: "the program did not say that it compacted", end: launcherwire.EndReasonCompleted,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t)
				r.agent.Play = tc.play
				r.launch()
				r.wantCompaction(r.compact(), false, tc.reason)
				wantReasons(t, r, tc.end)
				if end := r.daemon.ends()[0]; !end.NextTry.IsZero() {
					t.Fatalf("the end is %+v, want no new try", end)
				}
				pass(time.Hour)
				wantPrompts(t, r, "/compact "+keep)
			})
		})
	}
}

func TestCompactionNeedsAnIdleAgent(t *testing.T) {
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
		r.turn("m1", "Do it.").next()
		if got := <-r.compact(); !errors.Is(got.err, agentrun.ErrBusy) || !strings.Contains(got.err.Error(), r.running()) {
			t.Fatalf("the order was answered %+v, want busy with the turn %s", got, r.running())
		}
		close(finish)
		synctest.Wait()
		wantPrompts(t, r, "Do it.")
	})
}

func TestOrderForAnotherConversationChangesNothing(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
			turn.Show()
			return turn.Hold()
		}
		r.launch()
		r.turn("m1", "Do it.").next()
		orders, turn := r.daemon.orders(), r.running()
		if _, err := orders.CancelTurn(t.Context(), "an older one", turn); !errors.Is(err, agentrun.ErrStale) {
			t.Errorf("a late cancel was answered %v, want stale", err)
		}
		if _, err := orders.Compact(t.Context(), "an older one", keep); !errors.Is(err, agentrun.ErrStale) {
			t.Errorf("a late compaction was answered %v, want stale", err)
		}
		pass(time.Minute)
		if r.running() != turn {
			t.Fatal("a late order ended the turn")
		}
		if err := r.end(); err != nil {
			t.Fatal(err)
		}
		if _, err := orders.CancelTurn(t.Context(), r.opened, turn); !errors.Is(err, agentrun.ErrStale) {
			t.Errorf("a cancel after the end of the run was answered %v, want stale", err)
		}
		if _, err := orders.Compact(t.Context(), r.opened, keep); !errors.Is(err, agentrun.ErrStale) {
			t.Errorf("a compaction after the end of the run was answered %v, want stale", err)
		}
	})
}

func TestCancelEndsTheTurnThatItNames(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
			turn.Show()
			return turn.Hold()
		}
		r.launch()
		r.turn("m1", "Do it.").next()
		orders, turn := r.daemon.orders(), r.running()
		if cancelled, err := orders.CancelTurn(t.Context(), r.opened, "a turn that ended"); cancelled || err != nil {
			t.Fatalf("got %v, %v, want nothing cancelled", cancelled, err)
		}
		if r.running() != turn {
			t.Fatal("the cancel of another turn ended this one")
		}
		if cancelled, err := orders.CancelTurn(t.Context(), r.opened, turn); !cancelled || err != nil {
			t.Fatalf("got %v, %v, want the turn cancelled", cancelled, err)
		}
		pass(time.Hour)
		wantReasons(t, r, launcherwire.EndReasonStopped)
		wantPrompts(t, r, "Do it.")
	})
}

func TestCancelThatTheProgramIgnoresIsNotKnown(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		finish := make(chan struct{})
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
			turn.Show()
			<-finish
			return agentruntest.Outcome{}
		}
		defer close(finish)
		r.launch()
		r.turn("m1", "Do it.").next()
		asked := time.Now()
		if cancelled, err := r.daemon.orders().CancelTurn(t.Context(), r.opened, r.running()); cancelled || !errors.Is(err, agentrun.ErrNotKnown) {
			t.Fatalf("got %v, %v, want not known", cancelled, err)
		}
		if waited := time.Since(asked); waited >= 30*time.Second {
			t.Fatalf("the answer came after %s, when the daemon had stopped waiting", waited)
		}
	})
}

func TestCancelWaitsLongerForTheTurnThanAPersonsStop(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
			turn.Show()
			outcome := turn.Hold()
			time.Sleep(3 * launcherwire.StopTimeout)
			return outcome
		}
		r.launch()
		r.turn("m1", "Do it.").next()
		if cancelled, err := r.daemon.orders().CancelTurn(t.Context(), r.opened, r.running()); !cancelled || err != nil {
			t.Fatalf("got %v, %v, want the turn cancelled", cancelled, err)
		}
		pass(time.Second)
		wantReasons(t, r, launcherwire.EndReasonStopped)
	})
}

func TestCancelledCompactionSaysSo(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
			turn.Compaction("in_progress")
			outcome := turn.Hold()
			turn.Compaction("cancelled")
			return outcome
		}
		r.launch()
		done := r.compact()
		if cancelled, err := r.daemon.orders().CancelTurn(t.Context(), r.opened, r.running()); !cancelled || err != nil {
			t.Fatalf("got %v, %v, want the compaction cancelled", cancelled, err)
		}
		r.wantCompaction(done, false, "cancelled")
		wantReasons(t, r, launcherwire.EndReasonStopped)
	})
}

func TestMessageDuringACompactionGetsTheNextTurn(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		finish := make(chan struct{})
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
			if strings.HasPrefix(turn.Text(), "/compact") {
				turn.Until(finish)
				turn.Compaction("completed")
				return agentruntest.Outcome{}
			}
			return turn.Reply("OK")
		}
		r.launch()
		done := r.compact()
		if busy, ok := r.turn("m1", "Do it.").next().(launcherwire.TurnBusy); !ok || busy.Turn != r.running() {
			t.Fatalf("got %+v, want busy with the compaction", busy)
		}
		close(finish)
		r.wantCompaction(done, true, "")
		if _, started := r.turn("m1", "Do it.").next().(launcherwire.TurnStarted); !started {
			t.Fatal("the message did not start after the compaction")
		}
		wantPrompts(t, r, "/compact", "Do it.")
	})
}

func TestFailedCompactionsLeaveLaterWorkItsNewTries(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		work := 0
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
			if strings.HasPrefix(turn.Text(), "/compact") {
				turn.Compaction("failed")
				return agentruntest.Outcome{}
			}
			work++
			turn.Show()
			return agentruntest.Overloaded()
		}
		r.launch()
		for range r.settings.NewTries + 1 {
			r.wantCompaction(r.compact(), false, "the summary failed")
			pass(time.Hour)
		}
		r.turn("m1", "Do it.").next()
		pass(2 * time.Hour)
		if want := 1 + r.settings.NewTries; work != want {
			t.Fatalf("the work was tried %d times after the failed compactions, want %d", work, want)
		}
	})
}

func TestCompactionLeavesTheNewTryOfFailedWork(t *testing.T) {
	t.Parallel()
	for name, cancelled := range map[string]bool{"a compaction that fails": false, "a compaction that is cancelled": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t)
				failed := false
				r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
					switch {
					case strings.HasPrefix(turn.Text(), "/compact") && cancelled:
						return turn.Hold()
					case strings.HasPrefix(turn.Text(), "/compact"):
						turn.Compaction("failed")
						return agentruntest.Outcome{}
					case !failed:
						failed = true
						turn.Show()
						return agentruntest.Overloaded()
					default:
						return turn.Reply("OK")
					}
				}
				r.launch()
				r.turn("m1", "Do it.").next()
				synctest.Wait()
				due := r.daemon.ends()[0].NextTry
				done := r.compact()
				if cancelled {
					if ok, err := r.daemon.orders().CancelTurn(t.Context(), r.opened, r.running()); !ok || err != nil {
						t.Fatalf("got %v, %v, want the compaction cancelled", ok, err)
					}
				}
				r.wantCompaction(done, false, "")
				pass(time.Until(due) - time.Nanosecond)
				wantPrompts(t, r, "Do it.", "/compact")
				pass(time.Nanosecond)
				wantPrompts(t, r, "Do it.", "/compact", "529 Overloaded")
			})
		})
	}
}

func TestInterruptedCompactionGivesTheAgentNoWork(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
			if strings.HasPrefix(turn.Text(), "/compact") {
				return turn.Hold()
			}
			return turn.Reply("OK")
		}
		r.launch()
		r.turn("m1", "Do it.").next()
		pass(time.Second)
		done := r.compact()
		r.crash()
		r.wantCompaction(done, false, "ended during the compaction")
		r.launch()
		pass(time.Hour)
		wantPrompts(t, r, "Do it.", "/compact")
		wantReasons(t, r, launcherwire.EndReasonCompleted, launcherwire.EndReasonInterrupted)
	})
}

func TestMessageProvedInTheOldConversationIsStartedInTheNewOne(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := start(t)
		turn := r.turn("m1", "Do it.").next().(launcherwire.TurnStarted).Turn
		pass(time.Second)
		if err := r.end(); err != nil {
			t.Fatal(err)
		}
		old := r.opened
		r.opened = ""
		r.launch()
		if r.opened == old || r.opened == "" {
			t.Fatalf("the new conversation is %q, after %q", r.opened, old)
		}
		wantStarted(t, r.turn("m1", "Do it.").next(), turn)
		wantPrompts(t, r, "Do it.")
	})
}

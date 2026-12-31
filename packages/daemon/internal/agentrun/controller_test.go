package agentrun_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/envoy/launcherwire"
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

// compacts plays Claude Code's own command as the real program showed it: the updates, and an answer
// that says end_turn whatever became of the compaction.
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
		states := r.daemon.all()[before:]
		if len(states) != 2 || states[0].Turn == "" || !states[0].Compacting || states[1].Turn != "" || states[1].Compacting || r.daemon.ends()[0].Turn != states[0].Turn {
			t.Fatalf("the daemon got the states %+v, want the start and the end of the compaction's turn", states)
		}
		if states[1].Ended != "" {
			t.Errorf("the launcher names the compaction %s as the last turn that ended, want none", states[1].Ended)
		}
	})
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
		// The daemon waits 30 seconds for the answer.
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

func TestAPersonsCompactionLeavesTheNewTryOfFailedWork(t *testing.T) {
	t.Parallel()
	for _, command := range []string{"/compact", "/compact Keep the task."} {
		t.Run(command, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t)
				failed := false
				r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
					turn.Show()
					switch {
					case strings.HasPrefix(turn.Text(), "/compact"):
						turn.Compaction("completed")
						return agentruntest.Outcome{}
					case !failed:
						failed = true
						return agentruntest.Overloaded()
					default:
						return turn.Reply("OK")
					}
				}
				r.launch()
				r.turn("m1", "Do it.").next()
				synctest.Wait()
				due := r.daemon.ends()[0].NextTry
				r.turn("m2", command).next()
				synctest.Wait()
				pass(time.Until(due) - time.Nanosecond)
				wantPrompts(t, r, "Do it.", command)
				pass(time.Nanosecond)
				wantPrompts(t, r, "Do it.", command, "529 Overloaded")
				if ends := r.daemon.ends(); len(ends) < 2 || !ends[1].Compaction {
					t.Fatalf("the daemon got the ends %+v, want the second to be a compaction", ends)
				}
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

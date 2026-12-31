package agentrun_test

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	acp "github.com/coder/acp-go-sdk"
	"github.com/google/uuid"
	"github.com/sjawhar/envoy/launcherwire"
	"github.com/sjawhar/envoy/legionacp"
	"github.com/sjawhar/legion/daemon/internal/agentrun"
	"github.com/sjawhar/legion/daemon/internal/agentrun/agentruntest"
	"github.com/sjawhar/legion/daemon/internal/agentrun/journal"
)

func TestStopIsSavedBeforeTheProgramHearsIt(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		var saved bool
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
			turn.Show()
			outcome := turn.Hold()
			kept, err := r.readJournal()
			if err != nil {
				t.Error(err)
				return outcome
			}
			open, _ := kept.OpenTurn()
			saved = open.Stopped
			return outcome
		}
		r.launch()
		r.turn("m1", "Do it.").next()
		wantStop(t, r.stopTurn(r.running()).next(), launcherwire.StopOutcomeStopped)
		if !saved {
			t.Fatal("the program was told to stop before the stop was on the disk")
		}
		pass(time.Second)
		wantReasons(t, r, launcherwire.EndReasonStopped)
		wantStarted(t, r.turn("m1", "Do it.").next(), r.daemon.ends()[0].Turn)
	})
}

func TestStopOfATurnThatDoesNotRunDoesNothing(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
			turn.Show()
			return turn.Hold()
		}
		r.launch()
		wantStop(t, r.stopTurn("an old turn").next(), launcherwire.StopOutcomeNothing)
		r.turn("m1", "Do it.").next()
		wantStop(t, r.stopTurn("an old turn").next(), launcherwire.StopOutcomeNothing)
		for _, request := range r.agent.Requests() {
			if request.Method == acp.AgentMethodSessionCancel {
				t.Fatal("the program was told to stop a turn that nobody stopped")
			}
		}
	})
}

func cancels(r *rig) (sent int) {
	for _, request := range r.agent.Requests() {
		if request.Method == acp.AgentMethodSessionCancel {
			sent++
		}
	}
	return sent
}

func promptWaits(t *testing.T) (waits bool) {
	t.Helper()
	buffer := make([]byte, 16<<20)
	stacks := string(buffer[:runtime.Stack(buffer, true)])
	own, _, _ := strings.Cut(stacks, "\n")
	_, bubble, found := strings.Cut(own, "synctest bubble ")
	if !found {
		t.Fatalf("the stack of this test begins with %q, want it to name its synctest bubble", own)
	}
	for stack := range strings.SplitSeq(stacks, "\n\n") {
		state, _, _ := strings.Cut(stack, "\n")
		if !strings.HasSuffix(state, "synctest bubble "+bubble) || !strings.Contains(stack, "agentrun.(*runner).prompt(") {
			continue
		}
		if strings.Contains(stack, "acpclient.(*Session).Prompt(") {
			t.Fatal("a prompt was handed over while the stop of the turn before it was on its way, so that stop can end its turn")
		}
		waits = waits || strings.Contains(state, "sync.Mutex.Lock")
	}
	return waits
}

func TestNoPromptGoesOutWhileAStopIsOnItsWay(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		r.host.stops = make(chan struct{})
		release := sync.OnceFunc(func() { close(r.host.stops) })
		defer release()
		finish := make(chan struct{})
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
			turn.Show()
			if turn.Text() == "Do it." {
				turn.Until(finish)
				return agentruntest.Outcome{}
			}
			began, worked := time.Now(), make(chan struct{})
			time.AfterFunc(time.Minute, func() { close(worked) })
			turn.Until(worked)
			if time.Since(began) < time.Minute {
				return agentruntest.Outcome{Stop: acp.StopReasonCancelled}
			}
			return agentruntest.Outcome{}
		}
		r.launch()
		r.turn("m1", "Do it.").next()
		first := r.running()
		stopped := r.stopTurn(first)
		close(finish)
		wantStop(t, stopped.next(), launcherwire.StopOutcomeStopped)
		if cancels(r) != 0 {
			t.Fatal("the stop reached the program before its turn ended, so this test shows nothing")
		}
		next := send(r, launcherwire.TurnRequest{
			ID: uuid.NewString(), Conversation: r.opened, Message: "m2", Blocks: []acp.ContentBlock{acp.TextBlock("The next work.")},
		}, launcherwire.DecodeTurnAnswer)
		for r.running() == "" || r.running() == first || !promptWaits(t) {
			runtime.Gosched()
		}
		if prompts := r.prompts(); len(prompts) != 1 || cancels(r) != 0 {
			t.Fatalf("the stop is still on its way, and the program got %d stops and the prompts %q", cancels(r), prompts)
		}
		release()
		if answer, started := next.next().(launcherwire.TurnStarted); !started {
			t.Fatalf("the message after the stop got %+v, want a turn", answer)
		}
		pass(time.Hour)
		var sent []string
		for _, request := range r.agent.Requests() {
			if request.Method == acp.AgentMethodSessionPrompt || request.Method == acp.AgentMethodSessionCancel {
				sent = append(sent, request.Method)
			}
		}
		if want := []string{acp.AgentMethodSessionPrompt, acp.AgentMethodSessionCancel, acp.AgentMethodSessionPrompt}; !slices.Equal(sent, want) {
			t.Errorf("a prompt passed the stop of the turn before it, so that stop can end its turn: the program got %q, want %q", sent, want)
		}
		wantReasons(t, r, launcherwire.EndReasonStopped, launcherwire.EndReasonCompleted)
	})
}

func TestStopAnswersForItsOwnTurnOnly(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		r.host.stops = make(chan struct{})
		release := sync.OnceFunc(func() { close(r.host.stops) })
		defer release()
		finish := make(chan struct{})
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
			turn.Show()
			turn.Until(finish)
			return agentruntest.Outcome{Then: func(turn *agentruntest.Turn) agentruntest.Outcome { return turn.Hold() }}
		}
		r.launch()
		r.turn("m1", "Do it.").next()
		first := r.running()
		stopped := r.stopTurn(first)
		stopped.silent()
		close(finish)
		synctest.Wait()
		later := r.running()
		if later == "" || later == first {
			t.Fatalf("the turn %q runs after the turn %q, want one that the program started itself", later, first)
		}
		wantStop(t, stopped.next(), launcherwire.StopOutcomeStopped)
		wantStop(t, r.stopTurn(first).next(), launcherwire.StopOutcomeNothing)
		if running := r.running(); running != later || cancels(r) != 0 {
			t.Fatalf("the turn %q runs and the program got %d stops, want the later turn still at work", running, cancels(r))
		}
		release()
		pass(time.Hour)
		wantReasons(t, r, launcherwire.EndReasonStopped, launcherwire.EndReasonCompleted)
		if ends := r.daemon.ends(); ends[0].Turn != first || ends[1].Turn != later {
			t.Fatalf("got the ends %+v, want the turn %s and then the turn %s", ends, first, later)
		}
		if sent := cancels(r); sent != 1 {
			t.Fatalf("the program got %d stops, want the one for the first turn", sent)
		}
		wantPrompts(t, r, "Do it.")
	})
}

func TestLateResultOfAStoppedTurnBelongsToThatTurn(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		message, work, output bool
		ends                  []launcherwire.EndReason
		prompts               []string
	}{
		"when nobody says anything": {
			ends:    []launcherwire.EndReason{launcherwire.EndReasonStopped},
			prompts: []string{"Do it."},
		},
		"when the next message is on its way": {
			message: true,
			ends:    []launcherwire.EndReason{launcherwire.EndReasonStopped, launcherwire.EndReasonCompleted},
			prompts: []string{"Do it.", "And this."},
		},
		"when the program then works, and says nothing but its output": {
			output:  true,
			ends:    []launcherwire.EndReason{launcherwire.EndReasonStopped},
			prompts: []string{"Do it."},
		},
		"when the program then starts a turn that fails": {
			work:    true,
			ends:    []launcherwire.EndReason{launcherwire.EndReasonStopped, launcherwire.EndReasonFailed, launcherwire.EndReasonCompleted},
			prompts: []string{"Do it.", "failed with an error of the model"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t)
				late := make(chan struct{})
				r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
					if turn.Text() != "Do it." {
						return turn.Reply("OK")
					}
					<-turn.Done()
					turn.Dismiss()
					turn.Show()
					turn.Say("I stop.")
					<-late
					return agentruntest.Outcome{Error: &acp.RequestError{Code: -32603, Message: "interrupted"}, Subagent: tc.output}
				}
				r.launch()
				r.turn("m1", "Do it.").silent()
				wantStop(t, r.stopTurn(r.running()).next(), launcherwire.StopOutcomeStopped)
				var second *stream[launcherwire.TurnAnswer]
				if tc.message {
					second = r.turn("m2", "And this.")
					second.silent()
				}
				close(late)
				pass(time.Second)
				if tc.work {
					r.agent.Work(func(*agentruntest.Turn) agentruntest.Outcome { return agentruntest.Overloaded() })
				}
				if tc.output {
					r.agent.Send(map[string]any{"sessionUpdate": "agent_message_chunk", "content": acp.TextBlock("The subagent is done.")})
					pass(time.Second)
					if r.running() == "" {
						t.Error("the program works, and the daemon sees no turn")
					}
				}
				pass(time.Hour)
				ends := r.daemon.ends()
				var reasons []launcherwire.EndReason
				for _, end := range ends {
					reasons = append(reasons, end.Reason)
				}
				if !slices.Equal(reasons, tc.ends) {
					t.Errorf("a person stopped the turn of m1, its result came later, and the turns ended as %q, want %q", reasons, tc.ends)
				}
				wantPrompts(t, r, tc.prompts...)
				if tc.message {
					wantStarted(t, second.next(), ends[1].Turn)
				}
			})
		})
	}
}

func TestStopThatTheProgramIgnoresIsNotKnown(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
			turn.Show()
			outcome := turn.Hold()
			time.Sleep(10 * time.Second)
			return outcome
		}
		r.launch()
		r.turn("m1", "Do it.").next()
		asked := time.Now()
		wantStop(t, r.stopTurn(r.running()).next(), launcherwire.StopOutcomeNotKnown)
		if waited := time.Since(asked); waited != launcherwire.StopTimeout {
			t.Fatalf("the answer came after %s, want %s", waited, launcherwire.StopTimeout)
		}
		pass(10 * time.Second)
		wantReasons(t, r, launcherwire.EndReasonStopped)
	})
}

func TestStopHoldsBackTheMessagesOfItsTurn(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
			if turn.Text() == "Shown." {
				turn.Show()
			}
			return turn.Hold()
		}
		r.launch()
		first := r.turn("m1", "Not shown.")
		if _, busy := r.turn("m2", "Busy.").next().(launcherwire.TurnBusy); !busy {
			t.Fatal("a second message did not get busy")
		}
		wantStop(t, r.stopTurn(r.running()).next(), launcherwire.StopOutcomeStopped)
		wantRefused(t, first.next(), launcherwire.RefusalStopped)
		wantRefused(t, r.turn("m2", "Busy.").next(), launcherwire.RefusalStopped)

		if _, started := r.turn("m3", "Shown.").next().(launcherwire.TurnStarted); !started {
			t.Fatal("a message after the stop got no turn")
		}
		wantStop(t, r.stopTurn(r.running()).next(), launcherwire.StopOutcomeStopped)
		wantRefused(t, r.turn("m1", "Not shown.").next(), launcherwire.RefusalStopped)
		wantRefused(t, r.turn("m2", "Busy.").next(), launcherwire.RefusalStopped)
		wantPrompts(t, r, "Not shown.", "Shown.")
	})
}

func TestMessageAfterTheStopGetsItsTurnWhenTheStoppedOneEnds(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
			turn.Show()
			if turn.Text() != "Do it." {
				return agentruntest.Outcome{}
			}
			outcome := turn.Hold()
			time.Sleep(10 * time.Second)
			return outcome
		}
		r.launch()
		r.turn("m1", "Do it.").next()
		stopped := r.stopTurn(r.running())
		second := r.turn("m2", "And this.")
		second.silent()
		wantStop(t, stopped.next(), launcherwire.StopOutcomeNotKnown)
		if _, started := second.next().(launcherwire.TurnStarted); !started {
			t.Fatal("a message that came after the stop got no turn")
		}
		wantPrompts(t, r, "Do it.", "And this.")
	})
}

func TestCancelWithoutAStopIsAnInterruption(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		runs := 0
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
			turn.Show()
			if runs++; runs == 1 {
				return agentruntest.Outcome{Stop: acp.StopReasonCancelled}
			}
			return agentruntest.Outcome{}
		}
		r.launch()
		r.turn("m1", "Do it.")
		if err := r.over(); !errors.Is(err, agentrun.ErrProgramEnded) {
			t.Fatalf("the runner returned %v, want ErrProgramEnded", err)
		}
		wantReasons(t, r, launcherwire.EndReasonInterrupted)
		r.launch()
		wantPrompts(t, r, "Do it.", "was interrupted")
	})
}

func TestNoTurnBeginsWhileAStopHasNoAnswer(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
			turn.Show()
			switch turn.Text() {
			case "Fails.":
				return agentruntest.Overloaded()
			case "Do it.":
				<-turn.Done()
				time.Sleep(10 * time.Second)
				return agentruntest.Outcome{Stop: acp.StopReasonCancelled}
			}
			return agentruntest.Outcome{}
		}
		r.launch()
		r.turn("m0", "Fails.").next()
		synctest.Wait()
		if ends := r.daemon.ends(); len(ends) != 1 || ends[0].NextTry.IsZero() {
			t.Fatalf("the daemon got the ends %+v, want one failed turn with a new try", ends)
		}
		r.turn("m1", "Do it.").next()
		first := r.running()
		stopped := r.stopTurn(first)
		person := r.turn("m2", "From a person.")
		daemon := r.turn("m3", "From the daemon.")
		nothingBegan := func(when string) {
			t.Helper()
			person.silent()
			daemon.silent()
			kept, err := r.readJournal()
			if err != nil {
				t.Fatal(err)
			}
			open, _ := kept.OpenTurn()
			if err := kept.Close(); err != nil {
				t.Fatal(err)
			}
			if running, prompts := r.running(), r.prompts(); running != first || open.ID != first || len(prompts) != 2 {
				t.Fatalf("%s, the turn %q runs, the journal has the open turn %q and the program got the prompts %q: a turn began while the stop of the turn %q had no answer", when, running, open.ID, prompts, first)
			}
		}
		nothingBegan("right after the stop")
		wantStop(t, stopped.next(), launcherwire.StopOutcomeNotKnown)
		nothingBegan("after the answer not-known")
		time.Sleep(6 * time.Second)
		if due := r.daemon.ends()[0].NextTry; time.Now().Before(due) {
			t.Fatalf("the new try is due in %s, so this test shows nothing about it", time.Until(due))
		}
		nothingBegan("after the new try was due, while the stopped turn still runs")
		pass(time.Hour)
		_, second := person.next().(launcherwire.TurnStarted)
		_, third := daemon.next().(launcherwire.TurnStarted)
		if !second && !third {
			t.Fatal("no message got a turn after the stopped turn ended")
		}
		if ends := r.daemon.ends(); len(ends) < 3 || ends[1].Turn != first || ends[1].Reason != launcherwire.EndReasonStopped {
			t.Fatalf("the daemon got the ends %+v, want the stopped turn %s second and a turn of a message after it", ends, first)
		}
	})
}

func TestMessageStoppedBeforeItsPromptGoesOutGetsALaterTurn(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		r.host.stops = make(chan struct{})
		release := sync.OnceFunc(func() { close(r.host.stops) })
		defer release()
		finish := make(chan struct{})
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
			turn.Show()
			if turn.Text() == "Do it." {
				turn.Until(finish)
			}
			return agentruntest.Outcome{}
		}
		r.launch()
		r.turn("m1", "Do it.").next()
		first := r.running()
		stopped := r.stopTurn(first)
		close(finish)
		wantStop(t, stopped.next(), launcherwire.StopOutcomeStopped)

		held := send(r, launcherwire.TurnRequest{
			ID: uuid.NewString(), Conversation: r.opened, Message: "m2", Blocks: []acp.ContentBlock{acp.TextBlock("The next work.")},
		}, launcherwire.DecodeTurnAnswer)
		for r.running() == "" || r.running() == first || !promptWaits(t) {
			runtime.Gosched()
		}
		second := r.running()
		stopped = send(r, launcherwire.StopRequest{ID: uuid.NewString(), Conversation: r.opened, Turn: second}, launcherwire.DecodeStopAnswer)
		for saved := false; !saved; runtime.Gosched() {
			if kept, err := r.readJournal(); err == nil {
				open, _ := kept.OpenTurn()
				saved = open.ID == second && open.Stopped
				if err := kept.Close(); err != nil {
					t.Fatal(err)
				}
			}
		}
		release()
		wantStop(t, stopped.next(), launcherwire.StopOutcomeStopped)
		wantRefused(t, held.next(), launcherwire.RefusalStopped)
		wantPrompts(t, r, "Do it.")

		if answer, started := r.turn("m3", "And this.").next().(launcherwire.TurnStarted); !started || answer.Turn == second {
			t.Fatalf("the message after the stop got %+v, want a turn of its own", answer)
		}
		pass(time.Second)
		if answer, started := r.turn("m2", "The next work.").next().(launcherwire.TurnStarted); !started || answer.Turn == second {
			t.Fatalf("the program never got the stopped message, and its repeat got %+v, want a new turn", answer)
		}
		wantPrompts(t, r, "Do it.", "And this.", "The next work.")
	})
}

// said has Claude Code's own messages, with what the end of a job or a prompt with this ID adds to them.
type said struct{ prompt string }

func (s said) with(message map[string]any) map[string]any {
	if s.prompt != "" {
		message["user_message_uuids"] = []string{s.prompt}
	}
	return message
}

func (s said) begins() []map[string]any {
	messages := []map[string]any{{"type": "system", "subtype": "session_state_changed", "state": "running"}}
	if s.prompt != "" {
		messages = append(messages, map[string]any{"type": "command_lifecycle", "command_uuid": s.prompt, "state": "queued"}, s.started())
	}
	return append(messages, s.with(map[string]any{"type": "system", "subtype": "status", "status": "requesting"}))
}

func (s said) started() map[string]any {
	return map[string]any{"type": "command_lifecycle", "command_uuid": s.prompt, "state": "started"}
}

func (s said) ends(cost float64, result map[string]any) map[string]any {
	result["type"], result["total_cost_usd"], result["origin"] = "result", cost, map[string]any{"kind": "human"}
	if s.prompt == "" {
		result["origin"] = map[string]any{"kind": "task-notification"}
	}
	return s.with(result)
}

func (s said) completes(cost float64) map[string]any {
	return s.ends(cost, map[string]any{"subtype": "success", "is_error": false, "result": "Done."})
}

func (s said) aborts(cost float64) map[string]any {
	return s.ends(cost, map[string]any{"subtype": "error_during_execution", "is_error": true, "terminal_reason": "aborted_streaming"})
}

func (s said) fails(cost float64) map[string]any {
	return s.ends(cost, map[string]any{"subtype": "success", "is_error": true, "api_error_status": 529, "result": "API Error: 529 Overloaded"})
}

var claudeRests = map[string]any{"type": "system", "subtype": "session_state_changed", "state": "idle"}

// The adapter answers a stop at once, and Claude Code can still have the end of a job from before the stopped message,
// or that message itself. No order of these starts the agent again.
func TestStoppedWorkOfClaudeCodeDoesNotStartAgain(t *testing.T) {
	t.Parallel()
	const completed, stopped = launcherwire.EndReasonCompleted, launcherwire.EndReasonStopped
	job := said{}
	for name, tc := range map[string]struct {
		before func() []map[string]any
		after  func(message said) []map[string]any
		cancel bool
		ends   []launcherwire.EndReason
	}{
		"the message waited behind the end of a job": {
			before: job.begins,
			after:  func(said) []map[string]any { return []map[string]any{job.aborts(3), claudeRests} },
			ends:   []launcherwire.EndReason{stopped, stopped},
		},
		"the controller cancelled the message that waited": {
			before: job.begins,
			after:  func(said) []map[string]any { return []map[string]any{job.aborts(3), claudeRests} },
			cancel: true,
			ends:   []launcherwire.EndReason{stopped, stopped},
		},
		"the message was stopped right after it was sent": {
			after: func(message said) []map[string]any { return append(message.begins(), message.aborts(3), claudeRests) },
			ends:  []launcherwire.EndReason{stopped, stopped},
		},
		"Claude Code takes the stopped message and asks the model nothing": {
			after: func(message said) []map[string]any { return append(message.begins()[:3], claudeRests) },
			ends:  []launcherwire.EndReason{stopped, stopped},
		},
		"the stopped message ends with an error of the model": {
			after: func(message said) []map[string]any { return append(message.begins(), message.fails(3), claudeRests) },
			ends:  []launcherwire.EndReason{stopped, stopped},
		},
		"the turn with the end of a job completed before the stop": {
			before: func() []map[string]any { return append(job.begins(), job.completes(2)) },
			after:  func(message said) []map[string]any { return append(message.begins(), message.aborts(3), claudeRests) },
			ends:   []launcherwire.EndReason{stopped, completed, stopped},
		},
		"the turn with the end of a job failed before the stop": {
			before: func() []map[string]any { return append(job.begins(), job.fails(2)) },
			after:  func(message said) []map[string]any { return append(message.begins(), message.aborts(3), claudeRests) },
			ends:   []launcherwire.EndReason{stopped, stopped, stopped},
		},
		"the turn with the end of a job completes after the stop": {
			before: job.begins,
			after: func(message said) []map[string]any {
				return slices.Concat([]map[string]any{job.completes(2)}, message.begins(), []map[string]any{message.aborts(3), claudeRests})
			},
			ends: []launcherwire.EndReason{stopped, stopped, stopped},
		},
		"the turn with the end of a job began before the stop came to Claude Code": {
			after: func(message said) []map[string]any {
				return slices.Concat(job.begins(), []map[string]any{job.aborts(2)}, message.begins(), []map[string]any{message.aborts(3), claudeRests})
			},
			ends: []launcherwire.EndReason{stopped, stopped, stopped},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t)
				r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
					turn.Show()
					r.agent.Jobs("local_agent", "first")
					return agentruntest.Outcome{Subagent: true}
				}
				r.launch()
				r.turn("m-1", "Begin.").next()
				pass(time.Second)
				var message said
				var answer func(acp.StopReason)
				r.agent.Aside = func(id string, answers func(acp.StopReason)) { message, answer = said{id}, answers }
				r.agent.Jobs("local_agent")
				r.turn("m-2", "And this.")
				pass(20 * time.Millisecond)
				if tc.before != nil {
					r.agent.Raw(tc.before()...)
				}
				pass(time.Second)
				turn := r.running()
				if tc.cancel {
					go func() { _, _ = r.daemon.orders().CancelTurn(t.Context(), r.opened, turn) }()
				} else {
					r.stopTurn(turn)
				}
				pass(10 * time.Millisecond)
				r.agent.Aside = nil
				answer(acp.StopReasonCancelled)
				synctest.Wait()
				r.agent.Raw(tc.after(message)...)
				pass(time.Hour)
				wantPrompts(t, r, "Begin.", "And this.")
				wantReasons(t, r, append([]launcherwire.EndReason{completed}, tc.ends...)...)
				want := 0
				for _, end := range tc.ends {
					if end == stopped {
						want++
					}
				}
				lines := r.view("watch").earlier()
				if cancelled := strings.Count(strings.Join(lines, "\n")+"\n", " with cancelled\n"); cancelled != want {
					t.Errorf("a client saw %q, want %d turns that were cancelled", lines, want)
				}
				wantRefused(t, r.turn("m-2", "And this.").next(), launcherwire.RefusalStopped)
				r.view("write").steer("m-2", "And this.", held)
				r.turn("m-3", "Go on.").next()
				pass(time.Minute)
				wantPrompts(t, r, "Begin.", "And this.", "Go on.")
			})
		})
	}
}

// The adapter can drop a stopped message before Claude Code gets it, or Claude Code begins it when it has the next one
// already.
func TestAMessageAfterAStopIsNotTakenForTheStoppedOne(t *testing.T) {
	t.Parallel()
	const last = "Claude Code begins the stopped one after the whole turn of the later one"
	for name, works := range map[string]func(first, second said) []map[string]any{
		last: func(_, second said) []map[string]any {
			return append(second.begins(), second.completes(2))
		},
		"Claude Code never got the stopped one": func(_, second said) []map[string]any {
			return append(second.begins(), second.completes(2))
		},
		"Claude Code begins the stopped one": func(first, second said) []map[string]any {
			return slices.Concat(first.begins(), []map[string]any{first.aborts(1)}, second.begins(), []map[string]any{second.completes(2)})
		},
		"the stopped one ends with an error": func(first, second said) []map[string]any {
			return slices.Concat(first.begins(), []map[string]any{first.fails(1)}, second.begins(), []map[string]any{second.completes(2)})
		},
		"Claude Code works for both at once": func(first, second said) []map[string]any {
			return append(second.begins(), first.started(), second.completes(2))
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t)
				var messages []said
				var answers []func(acp.StopReason)
				r.agent.Aside = func(id string, answer func(acp.StopReason)) {
					messages, answers = append(messages, said{id}), append(answers, answer)
				}
				r.launch()
				r.turn("m-1", "Begin.")
				pass(time.Millisecond)
				r.stopTurn(r.running())
				pass(time.Millisecond)
				answers[0](acp.StopReasonCancelled)
				pass(time.Millisecond)
				r.turn("m-2", "Do this instead.")
				pass(time.Millisecond)
				wantPrompts(t, r, "Begin.", "Do this instead.")
				for _, message := range append(works(messages[0], messages[1]), claudeRests) {
					r.agent.Raw(message)
					pass(time.Millisecond)
				}
				answers[1](acp.StopReasonEndTurn)
				ends := []launcherwire.EndReason{launcherwire.EndReasonStopped, launcherwire.EndReasonCompleted}
				if name == last {
					pass(time.Second)
					r.agent.Raw(append(messages[0].begins(), messages[0].fails(3), claudeRests)...)
					ends = append(ends, launcherwire.EndReasonStopped)
				}
				pass(time.Hour)
				wantPrompts(t, r, "Begin.", "Do this instead.")
				wantReasons(t, r, ends...)
			})
		})
	}
}

// Claude Code can begin a message that went into a turn before the adapter has answered the stop of that turn.
func TestAMessageInsideAStoppedTurnDoesNotStartAgain(t *testing.T) {
	t.Parallel()
	for name, dies := range map[string]bool{"it ends with an error": false, "the launcher dies": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r := steered(t)
				sent := func(method string) said {
					var params struct {
						Meta map[string]any `json:"_meta"`
					}
					for _, asked := range slices.Backward(r.agent.Requests()) {
						if asked.Method == method {
							if err := json.Unmarshal(asked.Params, &params); err != nil {
								t.Error(err)
							}
							break
						}
					}
					id, _ := params.Meta[legionacp.KeyMessageID].(string)
					if id == "" {
						t.Errorf("no %s with an ID", method)
					}
					return said{id}
				}
				answered := make(chan struct{})
				r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
					turn.Show()
					<-turn.Steers()
					<-turn.Done()
					r.agent.Raw(append([]map[string]any{sent(acp.AgentMethodSessionPrompt).aborts(1)}, sent(legionacp.MethodSteering).begins()...)...)
					<-answered
					return agentruntest.Outcome{Stop: acp.StopReasonCancelled, Silent: true, Subagent: true}
				}
				r.turn("m-1", "Do it.").next()
				pass(time.Second)
				r.view("write").steer("m-81", "Use main.", legionacp.OutcomeInjected)
				inside := sent(legionacp.MethodSteering)
				r.stopTurn(r.running())
				pass(time.Millisecond)
				close(answered)
				pass(time.Millisecond)
				if r.running() == "" {
					t.Fatal("Claude Code began the message, and the daemon sees no turn")
				}
				if dies {
					r.dies()
				} else {
					r.agent.Raw(inside.fails(2), claudeRests)
				}
				pass(time.Hour)
				wantPrompts(t, r, "Do it.")
				if !dies {
					wantReasons(t, r, launcherwire.EndReasonStopped, launcherwire.EndReasonStopped)
				}
			})
		})
	}
}

func TestStoppedWorkDoesNotStartAgainAfterADeath(t *testing.T) {
	t.Parallel()
	for name, waited := range map[string]bool{
		"in the turn of the stopped message":                           false,
		"after the first save of the turn that waited behind the stop": true,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t)
				var message said
				var answer func(acp.StopReason)
				r.agent.Aside = func(id string, answers func(acp.StopReason)) { message, answer = said{id}, answers }
				state := filepath.Join(r.settings.Journal, "state.json")
				var first atomic.Pointer[[]byte]
				r.watch = func() {
					var saved struct{ Open *journal.Turn }
					data, err := os.ReadFile(state)
					if err == nil && json.Unmarshal(data, &saved) == nil && saved.Open != nil && saved.Open.Kind == journal.KindProgram {
						first.CompareAndSwap(nil, &data)
					}
				}
				r.launch()
				r.turn("m-1", "Begin.")
				pass(time.Millisecond)
				if waited {
					r.agent.Raw(said{}.begins()...)
					pass(time.Millisecond)
				}
				r.stopTurn(r.running())
				pass(time.Millisecond)
				answer(acp.StopReasonCancelled)
				pass(time.Millisecond)
				if !waited {
					r.agent.Raw(message.begins()...)
					pass(time.Millisecond)
				}
				if r.running() == "" {
					t.Fatal("Claude Code works for what was stopped, and the daemon sees no turn")
				}
				if waited {
					if err := os.WriteFile(state, *first.Load(), 0o600); err != nil {
						t.Fatal(err)
					}
				}
				r.dies()
				pass(time.Hour)
				wantPrompts(t, r, "Begin.")
			})
		})
	}
}

package agentrun_test

import (
	"context"
	"errors"
	"fmt"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	acp "github.com/coder/acp-go-sdk"
	"github.com/sjawhar/envoy/acpclient"
	"github.com/sjawhar/envoy/launcherwire"
	"github.com/sjawhar/legion/daemon/internal/agentrun"
	"github.com/sjawhar/legion/daemon/internal/agentrun/agentruntest"
	"github.com/sjawhar/legion/daemon/internal/agentrun/journal"
)

type slowEnd struct {
	agentrun.Program
	over    atomic.Bool
	held    atomic.Bool
	reached chan struct{}
	save    chan struct{}
}

func newSlowEnd(program agentrun.Program) *slowEnd {
	return &slowEnd{Program: program, reached: make(chan struct{}), save: make(chan struct{})}
}

func (p *slowEnd) Ending(response acp.PromptResponse, failure error) journal.Ending {
	defer p.over.Store(true)
	return p.Program.Ending(response, failure)
}

// savesTheEnd says whether the saver of a turn's end asks. The watch for the prompt asks the same with the
// same words, so only the stack tells them apart.
func savesTheEnd() bool {
	callers := make([]uintptr, 32)
	frames := runtime.CallersFrames(callers[:runtime.Callers(1, callers)])
	for {
		frame, more := frames.Next()
		if strings.HasSuffix(frame.Function, ".(*runner).saveNext") {
			return true
		}
		if !more {
			return false
		}
	}
}

func (p *slowEnd) Shows(conversation string, sent []string) (agentrun.Shown, error) {
	if p.over.Load() && savesTheEnd() && p.held.CompareAndSwap(false, true) {
		close(p.reached)
		<-p.save
	}
	return p.Program.Shows(conversation, sent)
}

func TestTurnOfTheProgramBeforeTheLastEndIsSaved(t *testing.T) {
	t.Parallel()
	for name, over := range map[string]bool{"that is over by then": true, "that still runs": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t)
				var program *slowEnd
				r.wrap = func(inner agentrun.Program) agentrun.Program {
					program = newSlowEnd(inner)
					return program
				}
				finish := make(chan struct{})
				r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
					if turn.Text() == "And this." {
						turn.Show()
						return agentruntest.Outcome{CostUSD: 4}
					}
					return agentruntest.Outcome{CostUSD: 1}
				}
				r.launch()
				r.turn("m1", "Do it.")
				<-program.reached
				if over {
					close(finish)
				}
				worked := make(chan struct{})
				go func() {
					defer close(worked)
					r.agent.Work(func(turn *agentruntest.Turn) agentruntest.Outcome {
						turn.Until(finish)
						return agentruntest.Outcome{CostUSD: 2}
					})
				}()
				synctest.Wait()
				close(program.save)
				if !over {
					pass(time.Second)
					turn := r.running()
					if turn == "" {
						t.Fatal("the program works in a turn that it started itself, and the runner says that no turn runs: that turn is lost")
					}
					if busy, ok := r.turn("m2", "And this.").next().(launcherwire.TurnBusy); !ok || busy.Turn != turn {
						t.Fatalf("a message during the turn of the program got %+v, want busy with that turn", busy)
					}
					close(finish)
				}
				<-worked
				pass(time.Second)
				if _, started := r.turn("m2", "And this.").next().(launcherwire.TurnStarted); !started {
					t.Fatal("the message after the turn of the program got no turn")
				}
				pass(time.Second)
				var costs []float64
				for _, end := range r.daemon.ends() {
					costs = append(costs, end.CostUSD)
				}
				if len(costs) != 3 || costs[0] != 1 || costs[1] != 2 || costs[2] != 4 {
					t.Fatalf("three turns ran, which cost 1, 2 and 4 dollars, and the daemon got ends that cost %v: the turn that the program started itself before the end of the first one was saved is lost", costs)
				}
			})
		})
	}
}

// After a person's stop nothing starts by itself. So the launcher does not go on with a turn that Claude Code started since
// then for the end of a job: the model took "go on with your work" for the work that the person had stopped. The conversation
// has the result for the next message.
func TestATurnOfTheProgramAfterAStopGetsNoNewTry(t *testing.T) {
	t.Parallel()
	holds := func(r *rig) {
		go r.agent.Work(func(turn *agentruntest.Turn) agentruntest.Outcome { return turn.Hold() })
		pass(time.Second)
	}
	for name, test := range map[string]struct {
		play   func(r *rig)
		reason launcherwire.EndReason
	}{
		"it fails": {func(r *rig) {
			r.agent.Work(func(*agentruntest.Turn) agentruntest.Outcome { return agentruntest.Overloaded() })
		}, launcherwire.EndReasonFailed},
		"the launcher dies in it": {func(r *rig) { holds(r); r.dies() }, launcherwire.EndReasonInterrupted},
		"a message comes in, and the launcher dies": {func(r *rig) {
			holds(r)
			r.view("write").asks("m-2", "And this.") // The adapter refuses it: no prompt runs.
			pass(time.Second)
			r.dies()
		}, launcherwire.EndReasonInterrupted},
		"the program dies in it": {func(r *rig) { holds(r); r.crash(); r.launch() }, launcherwire.EndReasonInterrupted},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t)
				r.agent.Steering = true
				r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
					turn.Show()
					if turn.Text() == "Do it." {
						return turn.Hold()
					}
					return turn.Reply("OK")
				}
				r.launch()
				r.stopTurn(r.turn("m-1", "Do it.").next().(launcherwire.TurnStarted).Turn)
				pass(time.Second)
				test.play(r)
				pass(time.Hour)
				wantReasons(t, r, launcherwire.EndReasonStopped, test.reason)
				wantPrompts(t, r, "Do it.")
				r.view("write").prompt("m-2", "And this.") // Where the adapter refused it, its client sends it again.
				pass(time.Hour)
				wantPrompts(t, r, "Do it.", "And this.")
			})
		})
	}
}

// After a stop and a later message, the turn for the end of a job gets its new try. Told only to go on with its work, Claude
// Haiku 5.5 then carried out what the person had stopped.
func TestANewTrySaysThatAStoppedRequestIsOver(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
			turn.Show()
			if turn.Text() == "Do it." {
				return turn.Hold()
			}
			return turn.Reply("OK")
		}
		r.launch()
		r.stopTurn(r.turn("m-1", "Do it.").next().(launcherwire.TurnStarted).Turn)
		pass(time.Second)
		r.turn("m-2", "How much is 6 times 7?").next()
		pass(time.Second)
		r.agent.Work(func(*agentruntest.Turn) agentruntest.Outcome { return agentruntest.Overloaded() })
		pass(time.Hour)
		wantPrompts(t, r, "Do it.", "How much is 6 times 7?", "A request that a person stopped is over: do not go on with it.")
	})
}

// A client that got no answer to its stop sends it again. That is the same stop: it does not stop the turn for a job that
// ended after the first one.
func TestARepeatedStopStopsNothingThatCameAfterIt(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		var program *slowEnd
		r.wrap = func(inner agentrun.Program) agentrun.Program {
			program = newSlowEnd(inner)
			return program
		}
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
			if turn.Text() == "Do it." {
				return turn.Hold()
			}
			return turn.Reply("OK")
		}
		r.launch()
		r.turn("m1", "Do it.")
		pass(time.Millisecond)
		stopped := r.running()
		r.stopTurn(stopped)
		<-program.reached
		r.agent.Work(func(*agentruntest.Turn) agentruntest.Outcome { return agentruntest.Overloaded() })
		synctest.Wait()
		r.stopTurn(stopped)
		synctest.Wait()
		close(program.save)
		pass(time.Hour)
		wantReasons(t, r, launcherwire.EndReasonStopped, launcherwire.EndReasonFailed)
	})
}

type worksAtOnce struct {
	agentrun.Program
	work func()
}

func (p worksAtOnce) Open(ctx context.Context, conn *acpclient.Conn, conversation string) (*acpclient.Session, error) {
	session, err := p.Program.Open(ctx, conn, conversation)
	go p.work()
	time.Sleep(time.Millisecond)
	return session, err
}

func TestInterruptedWorkWaitsForATurnOfTheProgram(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		runs := 0
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
			turn.Show()
			if runs++; runs == 1 {
				return turn.Hold()
			}
			return agentruntest.Outcome{CostUSD: 4}
		}
		r.launch()
		r.turn("m1", "Do it.").next()
		r.crash()
		finish := make(chan struct{})
		r.wrap = func(program agentrun.Program) agentrun.Program {
			return worksAtOnce{program, func() {
				r.agent.Work(func(turn *agentruntest.Turn) agentruntest.Outcome {
					turn.Until(finish)
					return agentruntest.Outcome{CostUSD: 2}
				})
			}}
		}
		r.launch()
		pass(time.Second)
		if r.running() == "" {
			t.Fatal("the program works in a turn that it started before its conversation was open, and the runner says that no turn runs")
		}
		wantPrompts(t, r, "Do it.")
		close(finish)
		pass(time.Minute)
		wantPrompts(t, r, "Do it.", "was interrupted")
		wantReasons(t, r, launcherwire.EndReasonInterrupted, launcherwire.EndReasonCompleted, launcherwire.EndReasonCompleted)
		if ends := r.daemon.ends(); ends[1].CostUSD != 2 || ends[2].CostUSD != 4 {
			t.Fatalf("the daemon got the ends %+v, want the turn of the program first, as it ran", ends)
		}
	})
}

func TestTooManyUnsavedTurnsEndTheProgramAndAreSavedLate(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		var program *slowEnd
		r.wrap = func(inner agentrun.Program) agentrun.Program {
			program = newSlowEnd(inner)
			return program
		}
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome { return agentruntest.Outcome{} }
		r.launch()
		r.turn("m1", "Do it.")
		<-program.reached
		for range agentrun.UnsavedTurns {
			r.agent.Work(func(*agentruntest.Turn) agentruntest.Outcome { return agentruntest.Outcome{} })
		}
		synctest.Wait()
		select {
		case err := <-r.ended:
			t.Fatalf("the runner ended with %v at its limit, want it to end after it", err)
		default:
		}
		r.agent.Work(func(turn *agentruntest.Turn) agentruntest.Outcome { return turn.Hold() })
		close(program.save)
		if err := r.over(); !errors.Is(err, agentrun.ErrProgramEnded) {
			t.Fatalf("the runner returned %v, want ErrProgramEnded", err)
		}
		ends := r.daemon.ends()
		if len(ends) != agentrun.UnsavedTurns+2 {
			t.Fatalf("%d turns ran, and the daemon got %d ends", agentrun.UnsavedTurns+2, len(ends))
		}
		if last := ends[len(ends)-1]; last.Reason != launcherwire.EndReasonInterrupted {
			t.Fatalf("the turn that ran at the end of the program ended as %s, so nobody owes its work", last.Reason)
		}
	})
}

func TestRunnerSaysHowManyTurnsTheJournalLacks(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		turns int
		again bool
	}{
		"after an order":                            {turns: 3},
		"after more turns than the runner keeps":    {turns: agentrun.UnsavedTurns + 1},
		"and names none that it saved after all":    {turns: 3, again: true},
		"and names none when it ended at its limit": {turns: agentrun.UnsavedTurns + 1, again: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r := start(t)
				r.turn("m1", "Do it.").next()
				pass(time.Second)
				back := r.journalAway()
				defer back()
				for range tc.turns {
					r.agent.Work(func(*agentruntest.Turn) agentruntest.Outcome { return agentruntest.Outcome{} })
				}
				if tc.again {
					back()
				}
				tooMany := tc.turns > agentrun.UnsavedTurns
				if !tooMany {
					pass(time.Minute)
					r.stop()
				}
				err := r.over()
				if errors.Is(err, agentrun.ErrProgramEnded) != tooMany {
					t.Fatalf("the runner returned %v, want ErrProgramEnded: %t", err, tooMany)
				}
				saved, want := len(r.daemon.ends())-1, 0
				if tc.again {
					want = tc.turns
				}
				if saved != want {
					t.Fatalf("the daemon got the ends of %d turns of the program, want %d", saved, want)
				}
				lacks := fmt.Sprintf("turns whose end the journal lacks: %d", tc.turns)
				if says := err != nil && strings.Contains(err.Error(), lacks); says == tc.again {
					t.Fatalf("the program worked in %d turns, the daemon got the ends of %d of them, and the runner returned %v", tc.turns, saved, err)
				}
			})
		})
	}
}

func TestTurnOfTheProgramThatNeverEndsDoesNotKeepTheRunner(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := start(t)
		go r.agent.Work(func(turn *agentruntest.Turn) agentruntest.Outcome { return turn.Hold() })
		pass(time.Hour)
		began := time.Now()
		if err := r.end(); err != nil {
			t.Fatal(err)
		}
		if took := time.Since(began); took > time.Minute {
			t.Fatalf("the runner ended after %s", took)
		}
		wantReasons(t, r, launcherwire.EndReasonInterrupted)
	})
}

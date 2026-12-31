package agentrun_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	acp "github.com/coder/acp-go-sdk"
	"github.com/sjawhar/envoy/acpclient"
	"github.com/sjawhar/envoy/launcherwire"
	"github.com/sjawhar/envoy/legionacp"
	"github.com/sjawhar/legion/daemon/internal/agentrun"
	"github.com/sjawhar/legion/daemon/internal/agentrun/agentruntest"
)

func wantAdmission(t *testing.T, got, want agentrun.Admission) {
	t.Helper()
	if got != want {
		t.Fatalf("the runner says %+v, want %+v", got, want)
	}
}

func closeAdmission(t *testing.T, r *rig) agentrun.Admission {
	t.Helper()
	got := r.daemon.orders().CloseAdmission()
	if !got.Closed {
		t.Fatalf("the close was answered %+v, want a closed gate", got)
	}
	return got
}

func openAdmission(t *testing.T, r *rig) {
	t.Helper()
	got := r.daemon.orders().OpenAdmission()
	if got.Closed || got.InputSinceClose {
		t.Fatalf("the open was answered %+v, want an open gate with no input", got)
	}
	synctest.Wait()
}

func inputCame(t *testing.T, r *rig) {
	t.Helper()
	got := r.daemon.orders().AdmissionStatus()
	if !got.Closed || !got.InputSinceClose {
		t.Fatalf("the runner says %+v, want a closed gate that input came to", got)
	}
}

func steersOf(r *rig) (steers int) {
	for _, request := range r.agent.Requests() {
		if request.Method == legionacp.MethodSteering {
			steers++
		}
	}
	return steers
}

func isStarted(answer launcherwire.TurnAnswer) bool {
	_, started := answer.(launcherwire.TurnStarted)
	return started
}

// TestATurnWaitsForTheGateToOpen asks for a turn of each kind that the runner starts while turn
// admission is closed: none starts, and each starts after the open.
func TestATurnWaitsForTheGateToOpen(t *testing.T) {
	t.Parallel()
	t.Run("a message", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			r := start(t)
			closeAdmission(t, r)
			answer := r.turn("m1", "Do it.")
			answer.silent()
			pass(10 * time.Second)
			answer.silent()
			wantPrompts(t, r)
			inputCame(t, r)
			openAdmission(t, r)
			if got := answer.next(); !isStarted(got) {
				t.Fatalf("the message got the answer %+v after the open, want started", got)
			}
			wantPrompts(t, r, "Do it.")
		})
	})
	t.Run("the end of a job", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			r := withJobs(t)
			r.launch()
			r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome { return turn.Reply("BGW7A3F") }
			closeAdmission(t, r)
			r.jobEnds("job:call_1", result)
			pass(time.Hour)
			wantPrompts(t, r)
			inputCame(t, r)
			openAdmission(t, r)
			pass(time.Second)
			wantPrompts(t, r, result)
			wantReasons(t, r, launcherwire.EndReasonCompleted)
		})
	})
	t.Run("a new try", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			r := newRig(t)
			r.agent.Refuse = refusesOnce()
			r.launch()
			r.turn("m1", "Do it.")
			wantPrompts(t, r, "Do it.")
			closeAdmission(t, r)
			pass(time.Hour)
			wantPrompts(t, r, "Do it.")
			inputCame(t, r)
			openAdmission(t, r)
			pass(time.Minute)
			wantPrompts(t, r, "Do it.", "Do it.")
		})
	})
	t.Run("interrupted work", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			r := newRig(t)
			runs := 0
			r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
				turn.Show()
				if runs++; runs == 1 {
					return turn.Hold()
				}
				return agentruntest.Outcome{}
			}
			r.launch()
			r.turn("m1", "Do it.").next()
			r.crash()
			finish := make(chan struct{})
			r.worksFirst(finish)
			r.launch()
			pass(time.Second)
			closeAdmission(t, r)
			close(finish)
			pass(time.Minute)
			wantPrompts(t, r, "Do it.")
			inputCame(t, r)
			openAdmission(t, r)
			pass(time.Minute)
			wantPrompts(t, r, "Do it.", "was interrupted")
		})
	})
	t.Run("a compaction", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			r := start(t)
			closeAdmission(t, r)
			if got := <-r.compact(); !errors.Is(got.err, agentrun.ErrBusy) || !errors.Is(got.err, agentrun.ErrAdmissionClosed) {
				t.Fatalf("the compaction was answered %+v, want busy, since admission is closed", got)
			}
			wantPrompts(t, r)
			openAdmission(t, r)
			r.wantCompaction(r.compact(), false, "")
			wantPrompts(t, r, "/compact "+keep)
		})
	})
}

// TestATurnForWhatTheModelDidNotReadWaitsForTheGateToOpen ends a turn while turn admission is closed, after the
// conversation showed a client's message or the end of a job at its very end and the model did not read it. The turn
// that the runner starts for it waits, and starts after the open.
func TestATurnForWhatTheModelDidNotReadWaitsForTheGateToOpen(t *testing.T) {
	t.Parallel()
	const reads = "What came in before this message, at the very end of your turn"
	t.Run("a client's message", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			r, s := scripted(t)
			s.unseen.Store(true)
			r.agent.Steering, r.agent.Unshown = true, true
			r.launch()
			finish := make(chan struct{})
			r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
				turn.Show()
				if turn.Text() != "Do it." {
					return agentruntest.Outcome{}
				}
				turn.ShowSteered(<-turn.Steers())
				turn.Until(finish)
				return agentruntest.Outcome{}
			}
			v := r.viewAs(ana, "write")
			r.turn("m-1", "Do it.").next()
			v.steer("m-81", "Use main.", legionacp.OutcomeInjected)
			pass(time.Minute)
			closeAdmission(t, r)
			close(finish)
			pass(time.Hour)
			wantPrompts(t, r, "Do it.")
			inputCame(t, r)
			openAdmission(t, r)
			pass(time.Hour)
			wantPrompts(t, r, "Do it.", reads)
		})
	})
	t.Run("the end of a job", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			r, s := scripted(t)
			s.unseen.Store(true)
			r.agent.Steering = true
			r.launch()
			finish := make(chan struct{})
			r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
				if turn.Text() != "Do it." {
					s.unseen.Store(false)
					return turn.Reply("BGW7A3F")
				}
				turn.Show()
				<-turn.Steers()
				turn.Until(finish)
				return agentruntest.Outcome{}
			}
			r.turn("m-1", "Do it.").next()
			r.jobEnds("job:call_1", result)
			pass(time.Minute)
			closeAdmission(t, r)
			close(finish)
			pass(time.Hour)
			wantPrompts(t, r, "Do it.")
			inputCame(t, r)
			openAdmission(t, r)
			pass(time.Hour)
			wantPrompts(t, r, "Do it.", reads)
		})
	})
}

func wantAdmissionClosed(t *testing.T, v *viewer, asked string) {
	t.Helper()
	synctest.Wait()
	v.mu.Lock()
	refusal, answer := v.refused[asked], v.answers[asked]
	v.mu.Unlock()
	var data struct{ Reason string }
	if refusal == nil || refusal.Code != legionacp.CodeAdmissionClosed || json.Unmarshal(refusal.Data, &data) != nil || data.Reason != legionacp.ReasonAdmissionClosed {
		t.Fatalf("the message got the answer %s and the error %+v, want the code %d with the reason %s", answer, refusal,
			legionacp.CodeAdmissionClosed, legionacp.ReasonAdmissionClosed)
	}
}

// TestAClientsMessageWhileTheGateIsClosedIsRefusedAndNotSaved sends a client's message while turn
// admission is closed: the hub refuses it with its own error, nothing of it is saved or reaches the
// program, and the same message goes in after the open.
func TestAClientsMessageWhileTheGateIsClosedIsRefusedAndNotSaved(t *testing.T) {
	t.Parallel()
	t.Run("a prompt to an idle agent", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			r := steered(t)
			v := r.viewAs(ana, "write")
			closeAdmission(t, r)
			wantAdmissionClosed(t, v, v.prompt("m-81", "Use main."))
			pass(time.Minute)
			v.saw()
			wantPrompts(t, r)
			inputCame(t, r)
			openAdmission(t, r)
			v.ended(v.prompt("m-81", "Use main."), `{"stopReason":"end_turn"}`)
			wantPrompts(t, r, "Use main.")
		})
	})
	t.Run("a steer into the turn that runs", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			r := steered(t)
			finish := make(chan struct{})
			r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
				turn.Show()
				for {
					select {
					case text := <-turn.Steers():
						turn.ShowSteered(text)
					case <-finish:
						return turn.Reply("Done.")
					case <-turn.Done():
						return agentruntest.Outcome{Stop: acp.StopReasonCancelled}
					}
				}
			}
			v := r.viewAs(ana, "write")
			r.turn("m-1", "Do it.").next()
			pass(time.Second)
			closeAdmission(t, r)
			v.asked++
			v.send(map[string]any{"id": v.asked, "method": legionacp.MethodSteering, "params": written(v, "m-81", "Use main.", nil)})
			wantAdmissionClosed(t, v, fmt.Sprint(v.asked))
			pass(time.Minute)
			v.saw("m-1: Do it., by ", "m-1 is saved")
			if steers := steersOf(r); steers != 0 {
				t.Fatalf("the program got %d steers while admission was closed", steers)
			}
			inputCame(t, r)
			openAdmission(t, r)
			v.steer("m-81", "Use main.", legionacp.OutcomeInjected)
			close(finish)
			pass(time.Minute)
			if steers := steersOf(r); steers != 1 {
				t.Fatalf("the program got %d steers after the open, want the message once", steers)
			}
			wantPrompts(t, r, "Do it.")
		})
	})
}

// TestTheEndOfAJobGoesIntoTheTurnOnlyAfterTheGateOpens ends a job in a turn that runs while turn
// admission is closed: the runner does not steer it into the turn until the open.
func TestTheEndOfAJobGoesIntoTheTurnOnlyAfterTheGateOpens(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := withJobs(t)
		r.agent.Steering = true
		r.launch()
		finish := make(chan struct{})
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
			turn.Show()
			for {
				select {
				case steered := <-turn.Steers():
					turn.Say("got " + steered[len(steered)-7:])
				case <-finish:
					return agentruntest.Outcome{}
				case <-turn.Done():
					return agentruntest.Outcome{Stop: acp.StopReasonCancelled}
				}
			}
		}
		r.turn("m-1", "Do it.").next()
		closeAdmission(t, r)
		r.jobEnds("job:call_1", result)
		pass(time.Minute)
		if steers := steersOf(r); steers != 0 {
			t.Fatalf("the program got %d steers while admission was closed", steers)
		}
		got := r.daemon.orders().AdmissionStatus()
		wantAdmission(t, got, agentrun.Admission{Closed: true, TurnRuns: true, InputSinceClose: true})
		openAdmission(t, r)
		pass(time.Minute)
		if steers := steersOf(r); steers != 1 {
			t.Fatalf("the program got %d steers after the open, want the end of the job once", steers)
		}
		close(finish)
		pass(time.Minute)
		wantPrompts(t, r, "Do it.")
		wantReasons(t, r, launcherwire.EndReasonCompleted)
	})
}

// TestTheGateSaysWhatRunsAndWhatCame reads the runner's Admission through a turn of its own that runs
// at the close, a turn of the program's own, a refused message, the open and the jobs that run.
func TestTheGateSaysWhatRunsAndWhatCame(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := withJobs(t)
		finish := make(chan struct{})
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
			turn.Show()
			turn.Until(finish)
			return agentruntest.Outcome{}
		}
		r.launch()
		r.daemon.set(func(d *daemon) { d.untaken = true })
		gate := r.daemon.orders()
		got := gate.AdmissionStatus()
		wantAdmission(t, got, agentrun.Admission{})

		r.turn("m1", "Do it.").next()
		got = gate.CloseAdmission()
		wantAdmission(t, got, agentrun.Admission{Closed: true, TurnRuns: true})
		close(finish)
		pass(time.Second)
		got = gate.AdmissionStatus()
		wantAdmission(t, got, agentrun.Admission{Closed: true})

		work := make(chan struct{})
		go r.agent.Work(func(turn *agentruntest.Turn) agentruntest.Outcome {
			turn.Until(work)
			return agentruntest.Outcome{}
		})
		pass(time.Second)
		got = gate.AdmissionStatus()
		wantAdmission(t, got, agentrun.Admission{Closed: true, ProgramTurnRuns: true, InputSinceClose: true})
		close(work)
		pass(time.Second)
		got = gate.AdmissionStatus()
		wantAdmission(t, got, agentrun.Admission{Closed: true, InputSinceClose: true})
		got = gate.OpenAdmission()
		wantAdmission(t, got, agentrun.Admission{})

		got = gate.CloseAdmission()
		wantAdmission(t, got, agentrun.Admission{Closed: true})
		v := r.viewAs(ana, "write")
		wantAdmissionClosed(t, v, v.prompt("m-81", "Use main."))
		got = gate.AdmissionStatus()
		wantAdmission(t, got, agentrun.Admission{Closed: true, InputSinceClose: true})
		got = gate.CloseAdmission()
		wantAdmission(t, got, agentrun.Admission{Closed: true, InputSinceClose: true})
		got = gate.OpenAdmission()
		wantAdmission(t, got, agentrun.Admission{})
		if err := gate.CheckAdmission(); err != nil {
			t.Fatalf("an open gate answers a handler's check with %v, want nil", err)
		}
		got = gate.CloseAdmission()
		wantAdmission(t, got, agentrun.Admission{Closed: true})
		if err := gate.CheckAdmission(); !errors.Is(err, agentrun.ErrAdmissionClosed) {
			t.Fatalf("a closed gate answers a handler's check with %v, want %v", err, agentrun.ErrAdmissionClosed)
		}
		got = gate.AdmissionStatus()
		wantAdmission(t, got, agentrun.Admission{Closed: true, InputSinceClose: true})
		got = gate.OpenAdmission()
		wantAdmission(t, got, agentrun.Admission{})

		r.jobsRun("build")
		synctest.Wait()
		got = gate.AdmissionStatus()
		wantAdmission(t, got, agentrun.Admission{BackgroundJobs: 1})
		wantPrompts(t, r, "Do it.")
	})
}

type telling struct {
	agentrun.Program
	armed   *atomic.Bool
	entered chan struct{}
}

func (p telling) Update(update acpclient.Update) agentrun.Signal {
	if p.armed.CompareAndSwap(true, false) {
		p.entered <- struct{}{}
	}
	return p.Program.Update(update)
}

// TestTheGateReadsTheJobsOnlyBetweenTheProgramsUpdates reads the runner's Admission while the program
// reads an update that changes its jobs: the gate waits for the update, and counts the job that it
// started.
func TestTheGateReadsTheJobsOnlyBetweenTheProgramsUpdates(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := withJobs(t)
		armed, entered, inner := new(atomic.Bool), make(chan struct{}), r.wrap
		r.wrap = func(program agentrun.Program) agentrun.Program { return telling{inner(program), armed, entered} }
		r.launch()
		armed.Store(true)
		r.jobsRun("build")
		<-entered
		wantAdmission(t, r.daemon.orders().AdmissionStatus(), agentrun.Admission{BackgroundJobs: 1})
	})
}

// TestTheGateCountsTheBackgroundTasksOfClaudeCode sends Claude Code's lists of its background tasks to the
// runner: the gate counts the tasks of the last list.
func TestTheGateCountsTheBackgroundTasksOfClaudeCode(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := start(t)
		task := func(id, kind string) map[string]any { return map[string]any{"task_id": id, "task_type": kind} }
		for _, tc := range []struct {
			tasks []any
			want  int
		}{
			{[]any{task("b79poa94j", "local_bash")}, 1},
			{[]any{task("b79poa94j", "local_bash"), task("a4c1e2f3b", "local_agent")}, 2},
			{[]any{}, 0},
		} {
			r.agent.SendRaw(map[string]any{"type": "system", "subtype": "background_tasks_changed", "tasks": tc.tasks})
			synctest.Wait()
			wantAdmission(t, r.daemon.orders().AdmissionStatus(), agentrun.Admission{BackgroundJobs: tc.want})
		}
	})
}

// TestAStopEndsTheTurnThatRunsWhileTheGateIsClosed stops the turn that runs at the close, by a client, on the
// agent's socket and by the daemon's cancel: the turn ends, the gate says that nothing runs and that no
// input came, and no turn starts.
func TestAStopEndsTheTurnThatRunsWhileTheGateIsClosed(t *testing.T) {
	t.Parallel()
	for name, stop := range map[string]func(t *testing.T, r *rig, turn string){
		"a client's stop": func(_ *testing.T, r *rig, turn string) { r.viewAs(ana, "write").stop(turn) },
		"a stop on the socket": func(t *testing.T, r *rig, turn string) {
			wantStop(t, r.stopTurn(turn).next(), launcherwire.StopOutcomeStopped)
		},
		"the daemon's cancel": func(t *testing.T, r *rig, turn string) {
			if cancelled, err := r.daemon.orders().CancelTurn(t.Context(), r.opened, turn); !cancelled || err != nil {
				t.Fatalf("the cancel was answered %v, %v, want the turn cancelled", cancelled, err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r := start(t)
				r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
					turn.Show()
					return turn.Hold()
				}
				turn := r.turn("m-1", "Do it.").next().(launcherwire.TurnStarted).Turn
				wantAdmission(t, closeAdmission(t, r), agentrun.Admission{Closed: true, TurnRuns: true})
				stop(t, r, turn)
				pass(time.Second)
				wantAdmission(t, r.daemon.orders().AdmissionStatus(), agentrun.Admission{Closed: true})
				wantReasons(t, r, launcherwire.EndReasonStopped)
				pass(time.Hour)
				wantPrompts(t, r, "Do it.")
			})
		})
	}
}

// TestAMessageThatWentInBeforeTheCloseGetsItsAnswer sends a client's message again while turn admission is
// closed, after it went in while the gate was open: the client gets the answer that it gets while the gate
// is open, and the gate does not count it as input.
func TestAMessageThatWentInBeforeTheCloseGetsItsAnswer(t *testing.T) {
	t.Parallel()
	play := func(finish chan struct{}) func(*agentruntest.Turn) agentruntest.Outcome {
		return func(turn *agentruntest.Turn) agentruntest.Outcome {
			turn.Show()
			for {
				select {
				case text := <-turn.Steers():
					turn.ShowSteered(text)
				case <-finish:
					return turn.Reply("Done.")
				case <-turn.Done():
					return agentruntest.Outcome{Stop: acp.StopReasonCancelled}
				}
			}
		}
	}
	t.Run("a steer", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			r := steered(t)
			finish := make(chan struct{})
			r.agent.Play = play(finish)
			v := r.viewAs(ana, "write")
			r.turn("m-1", "Do it.").next()
			pass(time.Second)
			v.steer("m-81", "Use main.", legionacp.OutcomeInjected)
			closeAdmission(t, r)
			v.steer("m-81", "Use main.", legionacp.OutcomeInjected)
			if steers := steersOf(r); steers != 1 {
				t.Fatalf("the program got %d steers, want the message once", steers)
			}
			wantAdmission(t, r.daemon.orders().AdmissionStatus(), agentrun.Admission{Closed: true, TurnRuns: true})
			close(finish)
			pass(time.Minute)
			wantPrompts(t, r, "Do it.")
		})
	})
	t.Run("a prompt", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			r := steered(t)
			finish := make(chan struct{})
			r.agent.Play = play(finish)
			v := r.viewAs(ana, "write")
			first := v.prompt("m-81", "Use main.")
			pass(time.Second)
			closeAdmission(t, r)
			again := v.prompt("m-81", "Use main.")
			pass(time.Second)
			wantAdmission(t, r.daemon.orders().AdmissionStatus(), agentrun.Admission{Closed: true, TurnRuns: true})
			close(finish)
			pass(time.Minute)
			v.ended(first, `{"stopReason":"end_turn"}`)
			v.ended(again, `{"stopReason":"end_turn"}`)
			wantPrompts(t, r, "Use main.")
		})
	})
}

package agentrun_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	acp "github.com/coder/acp-go-sdk"
	"github.com/sjawhar/envoy/launcherwire"
	"github.com/sjawhar/envoy/legionacp"
	"github.com/sjawhar/legion/daemon/internal/agentrun"
	"github.com/sjawhar/legion/daemon/internal/agentrun/agentruntest"
)

// wantAdmission compares the earliest deadline as an instant, and the rest of the status field by field.
func wantAdmission(t *testing.T, got, want agentrun.Admission) {
	t.Helper()
	deadlines := got.EarliestDeadline.Equal(want.EarliestDeadline)
	got.EarliestDeadline, want.EarliestDeadline = time.Time{}, time.Time{}
	if got != want || !deadlines {
		t.Fatalf("the runner says %+v (deadlines equal: %t), want %+v", got, deadlines, want)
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
			wantAdmission(t, r.daemon.orders().AdmissionStatus(), agentrun.Admission{Closed: true, ResultWaiting: true, InputSinceClose: true})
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
			wantAdmission(t, r.daemon.orders().AdmissionStatus(), agentrun.Admission{Closed: true, WorkOwed: true, InputSinceClose: true})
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
			wantAdmission(t, r.daemon.orders().AdmissionStatus(), agentrun.Admission{Closed: true, WorkOwed: true, InputSinceClose: true})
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

// wantAdmissionClosed checks the refusal of a message while turn admission is closed, in the words that the hub
// sent to the client.
func wantAdmissionClosed(t *testing.T, v *viewer, asked string) {
	t.Helper()
	synctest.Wait()
	v.mu.Lock()
	refusal, answer := v.refused[asked], v.answers[asked]
	v.mu.Unlock()
	if refusal == nil || refusal.Code != -32003 || refusal.Message != "Admission closed" || string(refusal.Data) != `{"reason":"admission_closed"}` {
		t.Fatalf(`the message got the answer %s and the error %+v, want the code -32003, "Admission closed" and the data {"reason":"admission_closed"}`, answer, refusal)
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
		wantAdmission(t, got, agentrun.Admission{Closed: true, TurnOpen: true, ResultWaiting: true, InputSinceClose: true})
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
		gate := r.daemon.orders()
		got := gate.AdmissionStatus()
		wantAdmission(t, got, agentrun.Admission{})

		r.turn("m1", "Do it.").next()
		got = gate.CloseAdmission()
		wantAdmission(t, got, agentrun.Admission{Closed: true, TurnOpen: true})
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
		wantAdmission(t, got, agentrun.Admission{Closed: true, TurnOpen: true, InputSinceClose: true})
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

		r.jobsRun("build")
		synctest.Wait()
		got = gate.AdmissionStatus()
		wantAdmission(t, got, agentrun.Admission{JobsRunning: true})
		wantPrompts(t, r, "Do it.")
	})
}

// TestTheGateDoesNotCountTheJobsThatAPersonsStopEnded stops a turn, and the stop ends the job that ran: what
// the model gets about that job waits for the next prompt, and the gate says that the agent has nothing to do,
// while the gate is open and while it is closed.
func TestTheGateDoesNotCountTheJobsThatAPersonsStopEnded(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := withJobs(t)
		r.launch()
		r.jobsRun("One")
		synctest.Wait()
		wantAdmission(t, r.daemon.orders().AdmissionStatus(), agentrun.Admission{JobsRunning: true})
		r.stoppedTurn()
		pass(time.Hour)
		wantHeld(t, r, "job:One")
		wantAdmission(t, r.daemon.orders().AdmissionStatus(), agentrun.Admission{})
		wantAdmission(t, closeAdmission(t, r), agentrun.Admission{Closed: true})
		pass(time.Hour)
		wantAdmission(t, r.daemon.orders().AdmissionStatus(), agentrun.Admission{Closed: true})
		openAdmission(t, r)
		pass(time.Hour)
		wantPrompts(t, r, "Do it.")
	})
}

// TestTheGateCountsTheBackgroundTasksOfClaudeCode gives the lists of Claude Code's background tasks, which the adapter
// passes on also while no turn runs: while the last one names a task that is not ambient, a job runs, also while the
// gate is closed. Such a list starts no turn. A task that leaves the list still counts until Claude Code asks the
// model, since Claude Code takes up its end in a turn of its own: in each of the 20 recorded orders in
// testdata/claude-code-stops a request comes after the list without the task. Claude Code tells of the end of a task
// before that list, and the end also holds the gate until Claude Code's next state (Busy); an idle with no request
// in between leaves the task owed. Each time, the turn of Claude Code that asks the model frees the gate.
func TestTheGateCountsTheBackgroundTasksOfClaudeCode(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := start(t)
		gate := r.daemon.orders()
		raw := func(message map[string]any) {
			r.agent.Raw(message)
			synctest.Wait()
		}
		list := func(tasks ...map[string]any) {
			raw(map[string]any{"type": "system", "subtype": "background_tasks_changed", "tasks": append([]map[string]any{}, tasks...), "uuid": "u"})
		}
		takesUp := func() {
			go r.agent.Work(func(turn *agentruntest.Turn) agentruntest.Outcome { return turn.Reply("The command ended.") })
			pass(time.Second)
		}
		command := map[string]any{"task_id": "b1", "task_type": "local_bash", "description": "sleep 45"}
		watcher := map[string]any{"task_id": "m1", "task_type": "monitor_mcp", "description": "watch", "ambient": true}
		wantAdmission(t, gate.AdmissionStatus(), agentrun.Admission{})
		list(command)
		wantAdmission(t, gate.AdmissionStatus(), agentrun.Admission{JobsRunning: true})
		wantAdmission(t, closeAdmission(t, r), agentrun.Admission{Closed: true, JobsRunning: true})
		list(watcher)
		wantAdmission(t, gate.AdmissionStatus(), agentrun.Admission{Closed: true, JobsRunning: true})
		openAdmission(t, r)
		takesUp()
		wantAdmission(t, gate.AdmissionStatus(), agentrun.Admission{})
		list(command, watcher)
		wantAdmission(t, gate.AdmissionStatus(), agentrun.Admission{JobsRunning: true})
		list()
		wantAdmission(t, gate.AdmissionStatus(), agentrun.Admission{JobsRunning: true})
		takesUp()
		wantAdmission(t, gate.AdmissionStatus(), agentrun.Admission{})
		list(command)
		raw(map[string]any{"type": "system", "subtype": "task_notification", "task_id": "b1", "status": "completed", "output_file": "/tmp/o", "summary": "done", "uuid": "u"})
		list()
		wantAdmission(t, gate.AdmissionStatus(), agentrun.Admission{JobsRunning: true})
		wantAdmission(t, closeAdmission(t, r), agentrun.Admission{Closed: true, JobsRunning: true})
		raw(map[string]any{"type": "system", "subtype": "session_state_changed", "state": "idle", "uuid": "u"})
		wantAdmission(t, gate.AdmissionStatus(), agentrun.Admission{Closed: true, JobsRunning: true})
		openAdmission(t, r)
		takesUp()
		wantAdmission(t, gate.AdmissionStatus(), agentrun.Admission{})
		wantPrompts(t, r)
	})
}

// lastTold is the state that the runner last told the daemon.
func lastTold(r *rig) agentrun.State {
	r.daemon.mu.Lock()
	defer r.daemon.mu.Unlock()
	if len(r.daemon.states) == 0 {
		return agentrun.State{}
	}
	return r.daemon.states[len(r.daemon.states)-1]
}

// The runner tells the daemon its state again each time its work outside a turn changes, with no turn between: a
// background task of Claude Code that starts, ends, and counts until Claude Code has taken its end into a turn, the
// end of a job that waits behind a closed gate until a turn takes it, and a new try that a closed gate holds back.
// The daemon's quiet period starts when the last of them ends.
//
// Controls (run first): a runner that is not woken by a change of Claude Code's tasks, one that does not tell a change
// of its work, and a state that leaves the work out each fail a case.
func TestTheDaemonIsToldEachChangeOfTheWorkOutsideATurn(t *testing.T) {
	t.Parallel()
	t.Run("a background task of Claude Code", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			r := start(t)
			list := func(tasks ...map[string]any) {
				r.agent.Raw(map[string]any{"type": "system", "subtype": "background_tasks_changed", "tasks": append([]map[string]any{}, tasks...), "uuid": "u"})
				synctest.Wait()
			}
			if told := lastTold(r); told.JobsRunning {
				t.Fatalf("the daemon was told %+v before a task ran, want no job", told)
			}
			list(map[string]any{"task_id": "b1", "task_type": "local_bash", "description": "sleep 45"})
			if told := lastTold(r); !told.JobsRunning || told.Turn != "" {
				t.Fatalf("the daemon was last told %+v after a background task started with no turn, want a job", told)
			}
			list()
			if told := lastTold(r); !told.JobsRunning {
				t.Fatalf("the daemon was last told %+v after the last background task left the list, before Claude Code took its end, want a job", told)
			}
			r.agent.Raw(claudeRuns, map[string]any{"type": "system", "subtype": "status", "status": "requesting"},
				map[string]any{"type": "system", "subtype": "session_state_changed", "state": "idle"})
			synctest.Wait()
			if told := lastTold(r); told.JobsRunning || told.Turn != "" {
				t.Fatalf("the daemon was last told %+v after Claude Code took the end of the last background task, want no job", told)
			}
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
			if told := lastTold(r); !told.ResultWaiting {
				t.Fatalf("the daemon was last told %+v while the end of a job waited behind the closed gate, want a result waiting", told)
			}
			openAdmission(t, r)
			pass(time.Minute)
			wantPrompts(t, r, result)
			if told := lastTold(r); told.ResultWaiting || told.Turn != "" {
				t.Fatalf("the daemon was last told %+v after a turn took the result, want none waiting", told)
			}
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
			if told := lastTold(r); !told.WorkOwed {
				t.Fatalf("the daemon was last told %+v while a new try waited behind the closed gate, want work owed", told)
			}
			openAdmission(t, r)
			pass(time.Minute)
			wantPrompts(t, r, "Do it.", "Do it.")
			if told := lastTold(r); told.WorkOwed || told.Turn != "" {
				t.Fatalf("the daemon was last told %+v after the new try ran, want no work owed", told)
			}
		})
	})
}

// TestTheGateHoldsTheEndOfATaskWhileTheRunnerTakesClaudeCodesTurn reads the gate at each step of the turn that Claude
// Code starts for the end of a task. The runner takes a signal of the program only after the program has read the
// message, and a daemon's read can fall between the two, so the test reads the gate there too. At running the runner
// has not opened the turn yet, so the end itself must still hold the gate. Before the turn says anything, the runner
// has opened it at running, and the end still holds the gate as well. At the turn's result the turn is still open.
// The runner ends the turn at that result, so at idle only the save of its end and its send to the daemon can still
// hold the gate, and the end of the task no longer does.
func TestTheGateHoldsTheEndOfATaskWhileTheRunnerTakesClaudeCodesTurn(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		var mu sync.Mutex
		between := map[string]agentrun.Admission{}
		r.wrap = func(program agentrun.Program) agentrun.Program {
			return readsBetween{program, func(state string) {
				got := r.daemon.orders().AdmissionStatus()
				mu.Lock()
				defer mu.Unlock()
				between[state] = got
			}}
		}
		r.launch()
		gate := r.daemon.orders()
		for _, message := range []map[string]any{
			{"type": "system", "subtype": "background_tasks_changed", "tasks": []map[string]any{{"task_id": "b1", "task_type": "local_bash", "description": "sleep 45"}}, "uuid": "u"},
			{"type": "system", "subtype": "task_notification", "task_id": "b1", "status": "completed", "output_file": "/tmp/o", "summary": "done", "uuid": "u"},
			{"type": "system", "subtype": "background_tasks_changed", "tasks": []map[string]any{}, "uuid": "u"},
		} {
			r.agent.Raw(message)
			synctest.Wait()
		}
		wantAdmission(t, gate.AdmissionStatus(), agentrun.Admission{JobsRunning: true})
		said := make(chan struct{})
		go r.agent.Work(func(turn *agentruntest.Turn) agentruntest.Outcome {
			turn.Until(said)
			return turn.Reply("The job ended.")
		})
		pass(time.Second)
		taken := gate.AdmissionStatus()
		close(said)
		pass(time.Second)
		mu.Lock()
		running, result, idle, read := between["running"], between["result"], between["idle"], len(between)
		mu.Unlock()
		if read != 3 {
			t.Fatalf("the gate was read between the program and the runner at %d messages, want running, the result and idle: %+v", read, between)
		}
		wantAdmission(t, running, agentrun.Admission{JobsRunning: true})
		wantAdmission(t, taken, agentrun.Admission{TurnOpen: true, JobsRunning: true})
		wantAdmission(t, result, agentrun.Admission{TurnOpen: true, JobsRunning: true})
		// The runner ends the turn and saves its end on its catch-up goroutine (saveNext), and the daemon confirms the
		// end on the tell goroutine (tellOnce): a read at idle can come before either, with the turn still open or its
		// end unsent. Neither is the end of the task, and the read after the turn finds both done.
		idle.TurnOpen, idle.EndsUnsent = false, false
		wantAdmission(t, idle, agentrun.Admission{})
		wantAdmission(t, gate.AdmissionStatus(), agentrun.Admission{})
		wantPrompts(t, r)
	})
}

// readsBetween calls read with each state of Claude Code, running or idle, and with its result, when the program has
// read it and the runner has not. It reads the messages themselves: the request of a turn that Claude Code starts
// itself also says that a turn runs, and by then the runner has opened the turn at the state.
type readsBetween struct {
	agentrun.Program
	read func(state string)
}

func (p readsBetween) Extension(method string, params json.RawMessage) agentrun.Signal {
	signal := p.Program.Extension(method, params)
	var raw struct {
		Message struct {
			Type    string `json:"type"`
			Subtype string `json:"subtype"`
			State   string `json:"state"`
		} `json:"message"`
	}
	switch {
	case json.Unmarshal(params, &raw) != nil:
	case raw.Message.Subtype == "session_state_changed" && (raw.Message.State == "running" || raw.Message.State == "idle"):
		p.read(raw.Message.State)
	case raw.Message.Type == "result":
		p.read("result")
	}
	return signal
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
				wantAdmission(t, closeAdmission(t, r), agentrun.Admission{Closed: true, TurnOpen: true})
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
			wantAdmission(t, r.daemon.orders().AdmissionStatus(), agentrun.Admission{Closed: true, TurnOpen: true})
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
			wantAdmission(t, r.daemon.orders().AdmissionStatus(), agentrun.Admission{Closed: true, TurnOpen: true})
			close(finish)
			pass(time.Minute)
			v.ended(first, `{"stopReason":"end_turn"}`)
			v.ended(again, `{"stopReason":"end_turn"}`)
			wantPrompts(t, r, "Use main.")
		})
	})
}

// TestAMessageThatAStopDroppedGetsItsAnswerWhileTheGateIsClosed sends a client's message again while turn
// admission is closed, after a person's stop before the close dropped it: the client gets the answer stopped,
// as while the gate is open, and the gate does not count it as input.
func TestAMessageThatAStopDroppedGetsItsAnswerWhileTheGateIsClosed(t *testing.T) {
	t.Parallel()
	for name, again := range map[string]func(t *testing.T, v *viewer){
		"a steer": func(_ *testing.T, v *viewer) { v.steer("m-81", "Use main.", held) },
		"a prompt": func(t *testing.T, v *viewer) {
			asked := v.prompt("m-81", "Use main.")
			synctest.Wait()
			v.mu.Lock()
			refused := v.refused[asked]
			v.mu.Unlock()
			if refused == nil || refused.Code != -32600 || string(refused.Data) != `{"reason":"stopped"}` {
				t.Fatalf("a prompt with the message that the stop dropped got the error %+v, want -32600 with the reason stopped", refused)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r := steered(t)
				r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
					turn.Show()
					return turn.Hold()
				}
				first := r.viewAs(ana, "write")
				turn := r.turn("m-1", "Do it.").next().(launcherwire.TurnStarted).Turn
				pass(time.Second)
				first.steer("m-81", "Use main.", legionacp.OutcomeInjected)
				first.stop(turn)
				pass(10 * time.Second)
				wantAdmission(t, closeAdmission(t, r), agentrun.Admission{Closed: true})
				again(t, r.viewAs(ana, "write"))
				wantAdmission(t, r.daemon.orders().AdmissionStatus(), agentrun.Admission{Closed: true})
				wantPrompts(t, r, "Do it.")
			})
		})
	}
}

// holdEnds keeps the runner from saving the end of a turn until release: the saved requests are behind a
// symlink, which the runner does not follow, so it cannot count them and tries the end again later.
func holdEnds(t *testing.T, r *rig) (release func()) {
	t.Helper()
	away := r.settings.Saved + ".away"
	if err := os.Rename(r.settings.Saved, away); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(away, r.settings.Saved); err != nil {
		t.Fatal(err)
	}
	return func() {
		t.Helper()
		if err := os.Remove(r.settings.Saved); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(away, r.settings.Saved); err != nil {
			t.Fatal(err)
		}
	}
}

// ownTurns is what the model does in a turn that the runner did not start: it works until first, and then the
// program begins another turn of its own, which works until second.
func ownTurns(first, second chan struct{}) func(*agentruntest.Turn) agentruntest.Outcome {
	return func(turn *agentruntest.Turn) agentruntest.Outcome {
		turn.Until(first)
		return agentruntest.Outcome{Then: func(turn *agentruntest.Turn) agentruntest.Outcome {
			turn.Until(second)
			return agentruntest.Outcome{}
		}}
	}
}

// TestTheGateCountsATurnOfTheProgramBeforeTheJournalHasIt closes turn admission while a turn of the program's own
// runs, and the program begins another turn of its own after it, while the journal does not have the end of the
// first one yet. The second turn waits for the journal, and the gate says that input came already then.
func TestTheGateCountsATurnOfTheProgramBeforeTheJournalHasIt(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := start(t)
		first, second := make(chan struct{}), make(chan struct{})
		go r.agent.Work(ownTurns(first, second))
		pass(time.Second)
		wantAdmission(t, closeAdmission(t, r), agentrun.Admission{Closed: true, TurnOpen: true})
		release := holdEnds(t, r)
		close(first)
		pass(time.Second)
		// holdEnds makes the saved requests unreadable, so the gate says that a wait, a report and a wait for the
		// agent's own job may still wait.
		wantAdmission(t, r.daemon.orders().AdmissionStatus(), agentrun.Admission{Closed: true, TurnOpen: true, InputSinceClose: true,
			WaitsUnsent: true, ReportsUnsent: true, OwnJobWait: true})
		release()
		close(second)
		pass(time.Minute)
		wantAdmission(t, r.daemon.orders().AdmissionStatus(), agentrun.Admission{Closed: true, InputSinceClose: true})
		wantPrompts(t, r)
	})
}

// TestTheGateCountsATurnOfTheProgramAfterATurnOfTheRunner closes turn admission while a turn of the runner runs,
// and the program begins a turn of its own right after it, before the journal has the end of the runner's turn.
// Once the journal has the program's turn, the gate says that input came.
func TestTheGateCountsATurnOfTheProgramAfterATurnOfTheRunner(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := start(t)
		first, second := make(chan struct{}), make(chan struct{})
		own := ownTurns(first, second)
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
			turn.Show()
			return own(turn)
		}
		r.turn("m-1", "Do it.").next()
		wantAdmission(t, closeAdmission(t, r), agentrun.Admission{Closed: true, TurnOpen: true})
		release := holdEnds(t, r)
		close(first)
		pass(time.Second)
		release()
		pass(time.Minute)
		wantAdmission(t, r.daemon.orders().AdmissionStatus(), agentrun.Admission{Closed: true, TurnOpen: true, InputSinceClose: true})
		close(second)
		pass(time.Minute)
		wantAdmission(t, r.daemon.orders().AdmissionStatus(), agentrun.Admission{Closed: true, InputSinceClose: true})
		wantPrompts(t, r, "Do it.")
	})
}

// TestTheGateCountsTheEndOfAJobOnlyWhenItGoesInAsAResult ends jobs while turn admission is closed. The end that a
// person's stop made waits for the next prompt, and an end that the program says again changes nothing, so
// neither is input. The death of the program behind the adapter is input, also when no job ran.
func TestTheGateCountsTheEndOfAJobOnlyWhenItGoesInAsAResult(t *testing.T) {
	t.Parallel()
	t.Run("a job that a person's stop ended", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			r := withJobs(t)
			r.launch()
			r.jobsRun("One")
			r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
				turn.Show()
				outcome := turn.Hold()
				r.stopEnds("One")
				return outcome
			}
			turn := r.turn("m-stopped", "Do it.").next().(launcherwire.TurnStarted).Turn
			wantAdmission(t, closeAdmission(t, r), agentrun.Admission{Closed: true, TurnOpen: true, JobsRunning: true})
			wantStop(t, r.stopTurn(turn).next(), launcherwire.StopOutcomeStopped)
			pass(time.Hour)
			wantHeld(t, r, "job:One")
			wantAdmission(t, r.daemon.orders().AdmissionStatus(), agentrun.Admission{Closed: true})
			wantPrompts(t, r, "Do it.")
		})
	})
	t.Run("an end that the program says again", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			r := withJobs(t)
			r.launch()
			r.jobEnds("job:call_1", result)
			pass(time.Minute)
			wantPrompts(t, r, result)
			wantHeld(t, r)
			wantAdmission(t, closeAdmission(t, r), agentrun.Admission{Closed: true})
			r.jobEnds("job:call_1", result)
			pass(time.Minute)
			wantAdmission(t, r.daemon.orders().AdmissionStatus(), agentrun.Admission{Closed: true})
			wantPrompts(t, r, result)
		})
	})
	t.Run("the death of the program", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			r := withJobs(t)
			r.launch()
			wantAdmission(t, closeAdmission(t, r), agentrun.Admission{Closed: true})
			r.agent.Send(map[string]any{"sessionUpdate": "session_info_update", "_meta": map[string]any{"died": true}})
			pass(time.Minute)
			wantAdmission(t, r.daemon.orders().AdmissionStatus(), agentrun.Admission{Closed: true, InputSinceClose: true})
			wantPrompts(t, r)
		})
	})
}

// untoldNote ends a subagent of Codex, whose result only the program has, on an idle agent: the runner tells the
// model of it in a turn of its own, which runs until finish or a stop.
func untoldNote(t *testing.T) (*rig, chan struct{}) {
	t.Helper()
	r, s := scripted(t)
	s.untold.Store(subagentEnded)
	r.launch()
	finish := make(chan struct{})
	r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
		if turn.Text() != subagentEnded {
			return turn.Reply("Done.")
		}
		turn.Show()
		select {
		case <-finish:
			return agentruntest.Outcome{}
		case <-turn.Done():
			return agentruntest.Outcome{Stop: acp.StopReasonCancelled}
		}
	}
	r.sendJob(map[string]any{"id": "job:One", "name": "subagent One", "untold": true})
	pass(time.Minute)
	wantPrompts(t, r, subagentEnded)
	return r, finish
}

const subagentEnded = "Your background subagent One ended."

// TestAResultThatOnlyTheProgramHasCountsUntilTheModelHasReadItsNote reads the gate while the turn that tells the
// model of a result that only the program has runs, after a person stopped it, and after it or a later turn
// completed. Only a completed turn after the note lets the result go uncounted. The result of a command that the
// subagent left running is an ordinary result: it counts, also when it came while the turn of the note ran.
func TestAResultThatOnlyTheProgramHasCountsUntilTheModelHasReadItsNote(t *testing.T) {
	t.Parallel()
	t.Run("while the turn of the note runs", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			r, finish := untoldNote(t)
			wantAdmission(t, r.daemon.orders().AdmissionStatus(), agentrun.Admission{TurnOpen: true, ResultWaiting: true})
			close(finish)
			pass(time.Minute)
			wantHeld(t, r, "job:One")
			wantAdmission(t, r.daemon.orders().AdmissionStatus(), agentrun.Admission{})
		})
	})
	t.Run("after a person stopped the turn of the note", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			r, _ := untoldNote(t)
			wantStop(t, r.stopTurn(r.running()).next(), launcherwire.StopOutcomeStopped)
			pass(time.Hour)
			wantHeld(t, r, "job:One")
			wantPrompts(t, r, subagentEnded)
			wantAdmission(t, r.daemon.orders().AdmissionStatus(), agentrun.Admission{ResultWaiting: true})
			r.turn("m-2", "Go on.").next()
			pass(time.Minute)
			wantHeld(t, r, "job:One")
			wantAdmission(t, r.daemon.orders().AdmissionStatus(), agentrun.Admission{})
		})
	})
	t.Run("after the turn of the note completed", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			r, finish := untoldNote(t)
			close(finish)
			pass(time.Minute)
			wantHeld(t, r, "job:One")
			wantAdmission(t, closeAdmission(t, r), agentrun.Admission{Closed: true})
			r.sendJob(map[string]any{"id": "job:One/make", "name": "command `make` that subagent One left running", "text": result})
			pass(time.Minute)
			wantAdmission(t, r.daemon.orders().AdmissionStatus(), agentrun.Admission{Closed: true, ResultWaiting: true, InputSinceClose: true})
			wantPrompts(t, r, subagentEnded)
		})
	})
	t.Run("a result that a command of the subagent leaves while the turn of the note runs", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			r, finish := untoldNote(t)
			wantAdmission(t, closeAdmission(t, r), agentrun.Admission{Closed: true, TurnOpen: true, ResultWaiting: true})
			r.sendJob(map[string]any{"id": "job:One/make", "name": "command `make` that subagent One left running", "text": result})
			pass(time.Minute)
			close(finish)
			pass(time.Minute)
			wantHeld(t, r, "job:One", "job:One/make")
			wantAdmission(t, r.daemon.orders().AdmissionStatus(), agentrun.Admission{Closed: true, ResultWaiting: true, InputSinceClose: true})
			wantPrompts(t, r, subagentEnded)
		})
	})
}

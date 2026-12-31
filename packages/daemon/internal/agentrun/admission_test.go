package agentrun_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"testing"
	"testing/synctest"
	"time"

	acp "github.com/coder/acp-go-sdk"
	"github.com/sjawhar/envoy/launcherwire"
	"github.com/sjawhar/envoy/legionacp"
	"github.com/sjawhar/legion/daemon/internal/agentrun"
	"github.com/sjawhar/legion/daemon/internal/agentrun/agentruntest"
)

func wantAdmission(t *testing.T, got agentrun.Admission, err error, want agentrun.Admission) {
	t.Helper()
	if err != nil || got != want {
		t.Fatalf("the runner says %+v (%v), want %+v", got, err, want)
	}
}

func closeAdmission(t *testing.T, r *rig) agentrun.Admission {
	t.Helper()
	got, err := r.daemon.orders().CloseAdmission()
	if err != nil || !got.Closed {
		t.Fatalf("the close was answered %+v (%v), want a closed gate", got, err)
	}
	return got
}

func openAdmission(t *testing.T, r *rig) {
	t.Helper()
	got, err := r.daemon.orders().OpenAdmission()
	if err != nil || got.Closed || got.InputSinceClose {
		t.Fatalf("the open was answered %+v (%v), want an open gate with no input", got, err)
	}
	synctest.Wait()
}

func inputCame(t *testing.T, r *rig) {
	t.Helper()
	got, err := r.daemon.orders().AdmissionStatus()
	if err != nil || !got.Closed || !got.InputSinceClose {
		t.Fatalf("the runner says %+v (%v), want a closed gate that input came to", got, err)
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
		got, err := r.daemon.orders().AdmissionStatus()
		wantAdmission(t, got, err, agentrun.Admission{Closed: true, TurnRuns: true, InputSinceClose: true})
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
// at the close, a turn of the program's own, a refused message, the open, the jobs that run and the
// agent's saved waits.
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
		got, err := gate.AdmissionStatus()
		wantAdmission(t, got, err, agentrun.Admission{})

		r.turn("m1", "Do it.").next()
		got, err = gate.CloseAdmission()
		wantAdmission(t, got, err, agentrun.Admission{Closed: true, TurnRuns: true})
		close(finish)
		pass(time.Second)
		got, err = gate.AdmissionStatus()
		wantAdmission(t, got, err, agentrun.Admission{Closed: true})

		work := make(chan struct{})
		go r.agent.Work(func(turn *agentruntest.Turn) agentruntest.Outcome {
			turn.Until(work)
			return agentruntest.Outcome{}
		})
		pass(time.Second)
		got, err = gate.AdmissionStatus()
		wantAdmission(t, got, err, agentrun.Admission{Closed: true, ProgramTurnRuns: true, InputSinceClose: true})
		close(work)
		pass(time.Second)
		got, err = gate.AdmissionStatus()
		wantAdmission(t, got, err, agentrun.Admission{Closed: true, InputSinceClose: true})
		got, err = gate.OpenAdmission()
		wantAdmission(t, got, err, agentrun.Admission{})

		got, err = gate.CloseAdmission()
		wantAdmission(t, got, err, agentrun.Admission{Closed: true})
		v := r.viewAs(ana, "write")
		wantAdmissionClosed(t, v, v.prompt("m-81", "Use main."))
		got, err = gate.AdmissionStatus()
		wantAdmission(t, got, err, agentrun.Admission{Closed: true, InputSinceClose: true})
		got, err = gate.CloseAdmission()
		wantAdmission(t, got, err, agentrun.Admission{Closed: true, InputSinceClose: true})
		got, err = gate.OpenAdmission()
		wantAdmission(t, got, err, agentrun.Admission{})
		if err := gate.CheckAdmission(); err != nil {
			t.Fatalf("an open gate answers a handler's check with %v, want nil", err)
		}
		got, err = gate.CloseAdmission()
		wantAdmission(t, got, err, agentrun.Admission{Closed: true})
		if err := gate.CheckAdmission(); !errors.Is(err, agentrun.ErrAdmissionClosed) {
			t.Fatalf("a closed gate answers a handler's check with %v, want %v", err, agentrun.ErrAdmissionClosed)
		}
		got, err = gate.AdmissionStatus()
		wantAdmission(t, got, err, agentrun.Admission{Closed: true, InputSinceClose: true})
		got, err = gate.OpenAdmission()
		wantAdmission(t, got, err, agentrun.Admission{})

		r.jobsRun("build")
		synctest.Wait()
		own := wait()
		own.Body = fmt.Sprintf(`{"waiting_on":"the build","wake_at":%q,"own_job":true}`, time.Now().Add(time.Hour).UTC().Format(time.RFC3339))
		r.save(own)
		r.save(wait())
		late := wait()
		late.Body = fmt.Sprintf(`{"waiting_on":"the tests","wake_at":%q,"own_job":true}`, time.Now().Add(-time.Minute).UTC().Format(time.RFC3339))
		r.save(late)
		got, err = gate.AdmissionStatus()
		wantAdmission(t, got, err, agentrun.Admission{BackgroundJobs: 1, DeclaredWaits: 1})
		wantPrompts(t, r, "Do it.")
	})
}

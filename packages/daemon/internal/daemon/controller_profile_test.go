package daemon

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// rowProfile stands in for the claim_launches row of every generation of the controller under a
// runtime that keeps no record of its own (tmux): it names held, "" for a row that names none, and
// counts its reads.
func rowProfile(held string, reads *int) func(context.Context, claim.Token, uint64) (string, error) {
	return func(context.Context, claim.Token, uint64) (string, error) {
		*reads++
		return held, nil
	}
}

// Under tmux the keeper compares the role profile the controller's running generation was launched
// on, as its claim_launches row names it, with the project's setting (compareProfile), a row that
// names none read as legacy. A row that matches relaunches nothing and is read once per generation;
// one that does not relaunches the controller once, resuming its session, and a controller in a
// turn only once that turn ends. The control: a keeper that reads no row (launchProfile nil, as
// before this change) leaves the controller on the profile it was launched on.
func TestTheKeeperRelaunchesAControllerLaunchedOnAnotherProfileAfterItsTurn(t *testing.T) {
	t.Parallel()
	now := time.Now()
	idle := supervise.Claim{State: supervise.StateIdle, Session: "ses_controller", LastTurnStart: now.Add(-2 * time.Hour),
		LastTurnEnd: now.Add(-time.Hour), SessionRun: supervise.SessionRun{TurnFinished: true}}
	working := supervise.Claim{State: supervise.StateWorking, Session: "ses_controller", LastTurnStart: now.Add(-time.Minute),
		LastTurnEnd: now.Add(-time.Hour), SessionRun: supervise.SessionRun{TurnFinished: true}}
	wantResumedOnce := func(t *testing.T, sup *supervisor, rt *fake.Runtime) {
		t.Helper()
		resumes, spawns := rt.CallsOf("Resume"), rt.CallsOf("Spawn")
		if len(resumes) != 1 || len(spawns) != 0 || resumes[0].Spec.ResumeSessionFile != controllerSessionFile {
			t.Fatalf("the switch started %d resumes (%+v) and %d spawns, want the one resume of %s", len(resumes), resumes, len(spawns), controllerSessionFile)
		}
		if c := controllerOf(t, sup); c.Session != "ses_controller" || c.Generation != 2 {
			t.Fatalf("the controller is on %q at generation %d, want ses_controller relaunched at 2", c.Session, c.Generation)
		}
	}
	for _, tc := range []struct {
		row  string
		held string
	}{
		{row: "a rebuilt row", held: "rebuilt"},
	} {
		t.Run(tc.row+": nothing relaunches, and the row is read once", func(t *testing.T) {
			k, sup, rt, _ := keptController(t, idle)
			reads := 0
			k.launchProfile = rowProfile(tc.held, &reads)
			keepOnce(t, k)
			keepOnce(t, k)
			wantUntouched(t, sup, rt, supervise.StateIdle, "ses_controller")
			if reads != 1 {
				t.Fatalf("the row was read %d times, want once for the generation", reads)
			}
		})
	}
	for _, tc := range []struct {
		row  string
		held string
	}{
		{row: "a row from before the profile", held: ""},
		{row: "a legacy row", held: "legacy"},
	} {
		t.Run(tc.row+": an idle controller relaunches once in its session", func(t *testing.T) {
			k, sup, rt, _ := keptController(t, idle)
			reads := 0
			k.launchProfile = rowProfile(tc.held, &reads)
			keepOnce(t, k)
			wantResumedOnce(t, sup, rt)
		})
	}
	t.Run("a legacy row, and rebuilt: a controller in a turn relaunches once the turn ends", func(t *testing.T) {
		k, sup, rt, _ := keptController(t, working)
		reads := 0
		k.launchProfile = rowProfile("legacy", &reads)
		keepOnce(t, k)
		keepOnce(t, k)
		wantUntouched(t, sup, rt, supervise.StateWorking, "ses_controller")
		m, _ := sup.Machine(claim.ControllerToken("legion"))
		if err := m.Handle(context.Background(), supervise.StreamTurnEnd{Claim: m.Claim().Token}); err != nil {
			t.Fatalf("end the turn: %v", err)
		}
		wantResumedOnce(t, sup, rt)
	})
	t.Run("control: a keeper that reads no row leaves the controller on its profile", func(t *testing.T) {
		k, sup, rt, _ := keptController(t, idle)
		keepOnce(t, k)
		wantUntouched(t, sup, rt, supervise.StateIdle, "ses_controller")
	})
}

func TestTheKeeperReadyConfirmsTheLaunchAndDeliversNothing(t *testing.T) {
	t.Parallel()
	k, sup, _, _ := keptController(t, supervise.Claim{State: supervise.StateReady, Session: "ses_controller"})
	m, ok := sup.Machine(claim.ControllerToken("legion"))
	if !ok {
		t.Fatal("the supervisor holds no controller machine")
	}
	before := m.Claim()
	conn := fake.NewConn()
	sup.deps.Conns.(*fake.Conns).Register(before.Token, conn)
	var confirmed []uint64
	k.confirm = func(_ context.Context, c supervise.Claim) error {
		if c.Token != before.Token {
			t.Errorf("confirmed claim %s, want %s", c.Token, before.Token)
		}
		confirmed = append(confirmed, c.Generation)
		return nil
	}

	claimReadyHook(k, nil)(before)
	m.Wait()

	if len(confirmed) != 1 || confirmed[0] != before.Generation {
		t.Fatalf("confirmed generations = %v, want [%d]", confirmed, before.Generation)
	}
	if delivery, queued := storedDelivery(sup); queued {
		t.Errorf("ready queued %q, want no delivery", delivery.Task)
	}
	if after := m.Claim(); after.Pending != nil {
		t.Errorf("ready left an in-memory delivery: %+v", after.Pending)
	}
	if got := conn.Prompts(); len(got) != 0 {
		t.Errorf("ready sent %v, want no prompt", got)
	}
}

// A ready can confirm its own generation, but not a generation that is still launching.
func TestTheKeeperConfirmsTheGenerationWhoseReadyItTook(t *testing.T) {
	t.Parallel()
	k, sup, _, logs := keptController(t, supervise.Claim{State: supervise.StateReady, Session: "ses_controller"})
	var confirmed []uint64
	answer := error(nil)
	k.confirm = func(_ context.Context, c supervise.Claim) error {
		confirmed = append(confirmed, c.Generation)
		return answer
	}
	ready := claimReadyHook(k, nil)
	ready(controllerOf(t, sup))
	if len(confirmed) != 1 || confirmed[0] != 1 {
		t.Fatalf("the ready confirmed the generations %v, want 1 alone", confirmed)
	}

	launching := controllerOf(t, sup)
	launching.State, launching.Generation = supervise.StateLaunching, 2
	ready(launching)
	if len(confirmed) != 1 {
		t.Fatalf("a claim read launching at generation 2 confirmed %v, want nothing more", confirmed)
	}

	answer = fmt.Errorf("sandbox legion-legion-controller records generation 2: %w", runtime.ErrLaunchRecordMovedOn)
	ready(controllerOf(t, sup))
	if lines := linesOf(t, logs, "controller: the launch record names a later generation; the ready confirms nothing"); len(lines) != 1 {
		t.Fatalf("the keeper wrote %d lines for a record a later generation holds, want one", len(lines))
	}
	if lines := linesOf(t, logs, "controller: confirm the launch of the daemon's controller"); len(lines) != 0 {
		t.Fatalf("a record a later generation holds was logged as a failure: %v", lines)
	}
}

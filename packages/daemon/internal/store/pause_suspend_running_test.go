package store

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

const pauseSuspendRunningVersion = 20270101123132

const pauseSuspendRunningRelease = "the release whose pause can suspend the project's running Sandboxes"

func TestThePauseSuspendRunningMigrationAndItsWayBack(t *testing.T) {
	t.Parallel()
	st := emptyStore(t)
	migrateThrough(t, st, pauseSuspendRunningVersion-1)
	if _, err := st.Pool().Exec(context.Background(), `insert into project_pauses (project, began_at, by_kind, by_session, reason)
		values ('LEGION', $1, 'operator', '', 'a pause of the release before')`, pausedAt); err != nil {
		t.Fatalf("record a pause of the release before: %v", err)
	}
	backExtra, backMissing, againExtra, againMissing := roundTrip(t, st, pauseSuspendRunningVersion,
		wayBackOf(t, pauseSuspendRunningVersion, pauseSuspendRunningRelease))
	if len(backExtra)+len(backMissing) != 0 {
		t.Errorf("after the way back the database holds %q it did not before, and lacks %q", backExtra, backMissing)
	}
	if len(againExtra)+len(againMissing) != 0 {
		t.Errorf("after the migration up again the database holds %q it did not after the first, and lacks %q", againExtra, againMissing)
	}
	if _, err := st.Migrate(context.Background()); err != nil {
		t.Fatalf("run the later migrations, which the store's reads need: %v", err)
	}
	open, found, err := st.OpenPause(context.Background(), "LEGION")
	if err != nil || !found {
		t.Fatalf("read the pause of the release before: found %t, %v", found, err)
	}
	if open.SuspendRunning {
		t.Fatalf("the pause of the release before reads %+v, want it read as a pause that suspended nothing", open)
	}
}

func TestAPauseThatSuspendsRunningKeepsItAcrossEveryReadAndHoldsTheController(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	controller := claim.ControllerToken("legion")
	for _, tc := range []struct {
		name           string
		by             PauseActor
		suspendRunning bool
		holds          bool
	}{
		{name: "the controller's own pause", by: PauseActor{Kind: PauseByController, Session: "session-1"}},
		{name: "the controller's own pause that suspends running", by: PauseActor{Kind: PauseByController, Session: "session-1"},
			suspendRunning: true, holds: true},
		{name: "an operator's pause that suspends running", by: PauseActor{Kind: PauseByOperator}, suspendRunning: true, holds: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			st := migratedStore(t)
			seedPauseClaims(t, st)
			pause, stops, err := st.Pause(ctx, PauseRequest{Project: "LEGION", By: tc.by, Reason: "the model provider is down",
				SuspendRunning: tc.suspendRunning, At: pausedAt, StopRow: pauseStopRow})
			if err != nil {
				t.Fatalf("pause LEGION: %v", err)
			}
			open, found, err := st.OpenPause(ctx, "LEGION")
			if err != nil || !found {
				t.Fatalf("OpenPause = %t, %v; want the pause", found, err)
			}
			byID, err := st.PauseByID(ctx, pause.ID)
			if err != nil {
				t.Fatalf("PauseByID(%d): %v", pause.ID, err)
			}
			for what, read := range map[string]Pause{"the pause's write": pause, "OpenPause": open, "PauseByID": byID} {
				if read.SuspendRunning != tc.suspendRunning {
					t.Errorf("%s reads suspend running %t, want %t", what, read.SuspendRunning, tc.suspendRunning)
				}
				if read.HoldsController() != tc.holds {
					t.Errorf("%s holds the controller %t, want %t", what, read.HoldsController(), tc.holds)
				}
			}
			asked := slices.ContainsFunc(stops, func(stop PauseStopClaim) bool { return stop.Claim == controller })
			if asked != tc.holds {
				t.Errorf("the pause asked the controller to stop %t, want %t", asked, tc.holds)
			}
			if _, err := st.Resume(ctx, ResumeRequest{Project: "LEGION", By: tc.by, At: pausedAt.Add(time.Hour)}); err != nil {
				t.Fatalf("resume LEGION: %v", err)
			}
			last, found, err := st.LastEndedPause(ctx, "LEGION")
			if err != nil || !found || last.ID != pause.ID {
				t.Fatalf("LastEndedPause = %+v, %t, %v; want pause %d", last, found, err, pause.ID)
			}
			if last.SuspendRunning != tc.suspendRunning {
				t.Errorf("LastEndedPause reads suspend running %t, want %t", last.SuspendRunning, tc.suspendRunning)
			}
		})
	}
}

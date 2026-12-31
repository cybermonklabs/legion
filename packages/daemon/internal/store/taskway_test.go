package store

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

const taskwayToken claim.Token = "legion-legion-legion-301-implementer"

func taskwayStore(t *testing.T) *Store {
	t.Helper()
	s := migratedStore(t)
	c := tmuxClaim(taskwayToken)
	c.Role = claim.RoleImplementer
	if _, err := s.PutClaim(context.Background(), c); err != nil {
		t.Fatal(err)
	}
	return s
}

func TestAClaimKeepsItsNewestRunWithAnAgentProgram(t *testing.T) {
	t.Parallel()
	ctx, s := context.Background(), taskwayStore(t)
	asked := []claim.Token{taskwayToken, "legion-legion-legion-302-implementer"}
	if runs, err := s.TaskwayRuns(ctx, asked); len(runs) != 0 || err != nil {
		t.Fatalf("claims that never had such a run read %+v, %v; want none", runs, err)
	}
	ordered := TaskwayRun{Claim: taskwayToken, Generation: 3}
	next := TaskwayRun{Claim: taskwayToken, Generation: 4}
	for _, step := range []struct {
		name        string
		write, want TaskwayRun
	}{
		{"the order", ordered, ordered},
		{"the next order", next, next},
		{"a late word of the earlier run", ordered, next},
	} {
		if err := s.RecordTaskwayRun(ctx, step.write, at(1)); err != nil {
			t.Fatalf("%s: %v", step.name, err)
		}
		if got, err := s.TaskwayRuns(ctx, asked); err != nil || len(got) != 1 || got[taskwayToken] != step.want {
			t.Fatalf("after %s the claims read %+v, %v; want only %+v", step.name, got, err, step.want)
		}
	}
}

func TestTheEndOfATurnIsSavedOnceWithAllThatTheLauncherSaid(t *testing.T) {
	t.Parallel()
	ctx, s := context.Background(), taskwayStore(t)
	retryable := true
	ended := shimwire.LauncherTurnEnded{ID: "send-1", Generation: 3, Session: "ses-1", End: shimwire.LauncherTurnEnd{
		Turn: "turn-1", Number: 1, Reason: "failed", At: at(2), Model: "a-model", CostUSD: 0.5, NextTry: at(3),
		Launch: &shimwire.LauncherTaskLaunch{TaskLaunch: claim.TaskLaunch{Issue: "LEGION-301", Task: "build", Attempt: "attempt-1", Launch: 2}, BindingID: "binding-1"},
		Error:  &shimwire.LauncherTurnError{Code: "overloaded", Message: "cut \x00 here", Retryable: &retryable},
	}}
	if saved, err := s.SaveTurnEnd(ctx, taskwayToken, ended, at(4)); err != nil || !saved {
		t.Fatalf("the first send = %t, %v; want it saved", saved, err)
	}
	again := ended
	again.ID, again.End.Model = "send-2", "another-model"
	if saved, err := s.SaveTurnEnd(ctx, taskwayToken, again, at(5)); err != nil || saved {
		t.Fatalf("the second send = %t, %v; want it to change nothing", saved, err)
	}

	var rows int
	var record []byte
	if err := s.pool.QueryRow(ctx, `select count(*) over (), record from taskway_turn_ends where session = 'ses-1'`).Scan(&rows, &record); err != nil {
		t.Fatal(err)
	}
	var got shimwire.LauncherTurnEnd
	if err := json.Unmarshal(record, &got); err != nil {
		t.Fatal(err)
	}
	if rows != 1 || got.Model != "a-model" || !got.NextTry.Equal(at(3)) || got.Launch == nil || *got.Launch != *ended.End.Launch ||
		got.Error == nil || got.Error.Retryable == nil || !*got.Error.Retryable {
		t.Fatalf("%d rows, the first holds %s; want one row with the first send whole", rows, record)
	}
}

func TestTheSavedEndOfATurnReadsBackByItsNameAndTheNewestWithout(t *testing.T) {
	t.Parallel()
	ctx, s := context.Background(), taskwayStore(t)
	if end, found, err := s.TurnEndOf(ctx, "ses-1", ""); err != nil || found {
		t.Fatalf("a session without a turn reads the end %+v, found %t, %v", end, found, err)
	}
	launch := shimwire.LauncherTaskLaunch{TaskLaunch: claim.TaskLaunch{Issue: "LEGION-301", Task: "build", Attempt: "attempt-1", Launch: 2}, BindingID: "binding-1"}
	for i, saved := range []struct {
		session string
		end     shimwire.LauncherTurnEnd
	}{
		{"ses-1", shimwire.LauncherTurnEnd{Turn: "turn-1", Number: 1, Reason: "completed", Launch: &launch}},
		{"ses-1", shimwire.LauncherTurnEnd{Turn: "turn-2", Number: 2, Reason: "stopped"}},
		{"ses-1", shimwire.LauncherTurnEnd{Turn: "turn-4", Number: 3, Reason: "completed", Compaction: true}},
		{"ses-2", shimwire.LauncherTurnEnd{Turn: "turn-3", Number: 9, Reason: "completed"}},
	} {
		ended := shimwire.LauncherTurnEnded{ID: "send", Generation: 3, Session: saved.session, End: saved.end}
		if _, err := s.SaveTurnEnd(ctx, taskwayToken, ended, at(i)); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct{ name, turn, want string }{
		{"a turn by its name", "turn-1", "turn-1"},
		{"the newest that is no compaction", "", "turn-2"},
		{"a compaction by its name", "turn-4", "turn-4"},
		{"a turn of another session", "turn-3", ""},
	} {
		ended, found, err := s.TurnEndOf(ctx, "ses-1", tc.turn)
		end := ended.End
		if err != nil || end.Turn != tc.want || found != (tc.want != "") || found && (ended.Session != "ses-1" || ended.Generation != 3) {
			t.Errorf("%s reads the end %+v, found %t, %v; want %q of the run 3 of ses-1", tc.name, ended, found, err, tc.want)
		}
		if tc.want == "turn-1" && (end.Launch == nil || *end.Launch != launch) {
			t.Errorf("the end reads the launch %+v, want %+v", end.Launch, launch)
		}
	}
}

func TestAnAttemptKeepsTheFirstTurnAfterWhichItsAgentIsAsked(t *testing.T) {
	t.Parallel()
	ctx, s := context.Background(), taskwayStore(t)
	first := claim.TaskLaunch{Issue: "LEGION-301", Task: "build", Attempt: "attempt-1", Launch: 1}
	relaunched, next := first, first
	relaunched.Launch, next.Attempt = 2, "attempt-2"
	for _, step := range []struct {
		name   string
		launch claim.TaskLaunch
		turn   string
		want   bool
	}{
		{"the first end", first, "turn-1", true},
		{"the same end again", first, "turn-1", true},
		{"the next end", first, "turn-2", false},
		{"an end of a second launch", relaunched, "turn-3", false},
		{"the first end once more", first, "turn-1", true},
		{"an end of the next attempt", next, "turn-3", true},
	} {
		over := errors.New("the agent works again")
		if _, err := s.AskedForReport(ctx, step.launch, step.turn, func() error { return over }); !errors.Is(err, over) {
			t.Errorf("%s: an agent that works again gives the error %v, want %v", step.name, err, over)
		}
		if asked, err := s.AskedForReport(ctx, step.launch, step.turn, func() error { return nil }); err != nil || asked != step.want {
			t.Errorf("%s: asked %t, %v; want %t", step.name, asked, err, step.want)
		}
	}
}

func TestTheWaitsThatDispatchTookReadBackWithTheirTurns(t *testing.T) {
	t.Parallel()
	ctx, s := context.Background(), taskwayStore(t)
	for i, ended := range []shimwire.LauncherTurnEnded{
		{Generation: 3, Session: "ses-1", End: shimwire.LauncherTurnEnd{Turn: "turn-1", Number: 1, Reason: "completed", Saved: []string{"report-1", "own-job"}}},
		{Generation: 4, Session: "ses-1", End: shimwire.LauncherTurnEnd{Turn: "turn-2", Number: 2, Reason: "completed", Saved: []string{"event", "refused"}}},
		{Generation: 4, Session: "ses-1", End: shimwire.LauncherTurnEnd{Turn: "turn-3", Number: 3, Reason: "completed"}},
		{Generation: 5, Session: "ses-2", End: shimwire.LauncherTurnEnd{Turn: "turn-4", Number: 1, Reason: "completed", Saved: []string{"another"}}},
	} {
		if _, err := s.SaveTurnEnd(ctx, taskwayToken, ended, at(i)); err != nil {
			t.Fatal(err)
		}
	}
	for _, id := range []string{"own-job", "event", "another", "in-a-turn-that-runs", "own-job"} {
		if err := s.KeepTakenWait(ctx, id, id == "own-job"); err != nil {
			t.Fatal(err)
		}
	}
	want := map[string]TakenWait{
		"own-job": {Turn: 1, OwnJob: true},
		"event":   {Turn: 2},
	}
	if got, err := s.TakenWaits(ctx, "ses-1"); err != nil || !maps.Equal(got, want) {
		t.Errorf("the session reads the waits %+v, %v; want %+v", got, err, want)
	}
	if got, err := s.TakenWaits(ctx, "ses-3"); err != nil || len(got) != 0 {
		t.Errorf("a session without a turn reads the waits %+v, %v; want none", got, err)
	}
}

package store

import (
	"context"
	"encoding/json"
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
	if run, ok, err := s.TaskwayRun(ctx, taskwayToken); ok || err != nil {
		t.Fatalf("a claim that never had such a run reads %+v, %t, %v; want none", run, ok, err)
	}
	ordered := TaskwayRun{Claim: taskwayToken, Generation: 3}
	open := TaskwayRun{Claim: taskwayToken, Generation: 3, Session: "ses-1", Conversation: "conversation-1"}
	next := TaskwayRun{Claim: taskwayToken, Generation: 4, Session: "ses-1", Conversation: "conversation-1"}
	for _, step := range []struct {
		name        string
		write, want TaskwayRun
	}{
		{"the order", ordered, ordered},
		{"the open conversation", open, open},
		{"the next order", next, next},
		{"a late word of the earlier run", ordered, next},
	} {
		if err := s.RecordTaskwayRun(ctx, step.write, at(1)); err != nil {
			t.Fatalf("%s: %v", step.name, err)
		}
		if got, ok, err := s.TaskwayRun(ctx, taskwayToken); err != nil || !ok || got != step.want {
			t.Fatalf("after %s the claim reads %+v, %t, %v; want %+v", step.name, got, ok, err, step.want)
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

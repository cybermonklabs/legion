package store

import (
	"cmp"
	"context"
	"encoding/json"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/workerevent"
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

func TestCapacityReceiptsKeepTheirOriginalScopeAndTime(t *testing.T) {
	t.Parallel()
	ctx, kept := t.Context(), taskwayStore(t)
	first := shimwire.LauncherTurnEnded{ID: "send-1", Generation: 3, Session: "ses-1", End: shimwire.LauncherTurnEnd{
		Turn: "turn-1", Number: 1, Reason: "failed", At: at(2), Error: &shimwire.LauncherTurnError{Code: "529"},
	}}
	committed := 0
	onCommit := func() { committed++ }
	if saved, err := kept.SaveCapacityTurnEnd(ctx, taskwayToken, first, at(3), onCommit); err != nil || !saved {
		t.Fatalf("first qualified receipt = %t, %v, want one new receipt", saved, err)
	}
	first.ID = "send-2"
	if saved, err := kept.SaveCapacityTurnEnd(ctx, taskwayToken, first, at(5), onCommit); err != nil || saved {
		t.Fatalf("replay = %t, %v, want no new receipt", saved, err)
	}
	if committed != 1 {
		t.Fatalf("new receipt and replay ran %d commit callbacks, want one", committed)
	}
	other := first
	other.End.Turn, other.End.Number = "turn-2", 2
	if saved, err := kept.SaveTurnEnd(ctx, taskwayToken, other, at(5)); err != nil || !saved {
		t.Fatalf("ordinary end = %t, %v, want receipt saved without capacity authority", saved, err)
	}
	other.End.Turn, other.End.Number = "turn-3", 3
	previousRecord, err := json.Marshal(other.End)
	if err != nil {
		t.Fatal(err)
	}
	tag, err := kept.Pool().Exec(ctx, `insert into taskway_turn_ends (session, turn, claim_token, generation, number, record, recorded_at)
		values ($1, $2, $3, $4, $5, $6, $7) on conflict (session, turn) do nothing`,
		other.Session, other.End.Turn, string(taskwayToken), int64(other.Generation), int64(other.End.Number), string(previousRecord), at(6))
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("the previous daemon's write on the upgraded schema inserted %d rows, error %v; want one receipt", tag.RowsAffected(), err)
	}
	for _, want := range []struct {
		turn     string
		at       time.Time
		capacity bool
	}{
		{turn: "turn-1", at: at(3), capacity: true},
		{turn: "turn-2", at: at(5)},
		{turn: "turn-3", at: at(6)},
	} {
		var token, code string
		var recorded time.Time
		var capacity, capacityNull bool
		err := kept.Pool().QueryRow(ctx, `select claim_token, record->'error'->>'code', recorded_at, capacity_refusal is true, capacity_refusal is null
			from taskway_turn_ends where session = $1 and turn = $2`, first.Session, want.turn).Scan(&token, &code, &recorded, &capacity, &capacityNull)
		if err != nil || token != string(taskwayToken) || code != "529" || !recorded.Equal(want.at) || capacity != want.capacity || capacityNull == want.capacity {
			t.Fatalf("%s recorded as claim %s code %s at %s capacity %t (null %t), error %v; want claim %s code 529 at %s capacity %t (null %t)",
				want.turn, token, code, recorded, capacity, capacityNull, err, taskwayToken, want.at, want.capacity, !want.capacity)
		}
	}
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

func TestARunKeepsTheTaskThatItsNewestEndNames(t *testing.T) {
	t.Parallel()
	ctx, s := context.Background(), taskwayStore(t)
	launch := func(attempt string) claim.TaskLaunch {
		return claim.TaskLaunch{Issue: "LEGION-301", Task: "build", Attempt: attempt, Launch: 1}
	}
	if err := s.RecordTaskwayRun(ctx, TaskwayRun{Claim: taskwayToken, Generation: 3}, at(1)); err != nil {
		t.Fatal(err)
	}
	for number, step := range []struct {
		turn       string
		generation uint64
		worked     []string
		want       claim.TaskLaunch
	}{
		{"a turn of the run before", 2, []string{"attempt-0"}, claim.TaskLaunch{}},
		{"a turn without a task", 3, nil, claim.TaskLaunch{}},
		{"the first task", 3, []string{"attempt-1"}, launch("attempt-1")},
		{"the next task, with the report of the first", 3, []string{"attempt-2", "attempt-1"}, launch("attempt-2")},
		{"a later turn without a task", 3, nil, launch("attempt-2")},
	} {
		ended := shimwire.LauncherTurnEnded{ID: step.turn, Generation: step.generation, Session: "ses-1",
			End: shimwire.LauncherTurnEnd{Turn: step.turn, Number: uint64(number + 1), At: at(number)}}
		for _, attempt := range step.worked {
			ended.End.Launches = append(ended.End.Launches, shimwire.LauncherTaskLaunch{TaskLaunch: launch(attempt), BindingID: uuid.NewString()})
		}
		if _, err := s.SaveTurnEnd(ctx, taskwayToken, ended, at(number)); err != nil {
			t.Fatal(err)
		}
		if got, err := s.TaskwayRuns(ctx, []claim.Token{taskwayToken}); err != nil || got[taskwayToken].Begun != step.want {
			t.Fatalf("after %s the run has begun %+v, %v; want %+v", step.turn, got[taskwayToken].Begun, err, step.want)
		}
	}
}

func TestTheEndOfATurnIsSavedOnceWithAllThatTheLauncherSaid(t *testing.T) {
	t.Parallel()
	ctx, s := context.Background(), taskwayStore(t)
	retryable := true
	ended := shimwire.LauncherTurnEnded{ID: "send-1", Generation: 3, Session: "ses-1", End: shimwire.LauncherTurnEnd{
		Turn: "turn-1", Number: 1, Reason: "failed", At: at(2), Model: "a-model", CostUSD: 0.5, NextTry: at(3),
		Launches: []shimwire.LauncherTaskLaunch{{TaskLaunch: claim.TaskLaunch{Issue: "LEGION-301", Task: "build", Attempt: "attempt-1", Launch: 2}, BindingID: "binding-1"}},
		Error:    &shimwire.LauncherTurnError{Code: "overloaded", Message: "cut \x00 here", Retryable: &retryable},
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
	if rows != 1 || got.Model != "a-model" || !got.NextTry.Equal(at(3)) || !slices.Equal(got.Launches, ended.End.Launches) ||
		got.Error == nil || got.Error.Retryable == nil || !*got.Error.Retryable {
		t.Fatalf("%d rows, the first holds %s; want one row with the first send whole", rows, record)
	}
}

// A declared wait ends with the next turn of its agent. A compaction is no such turn, and neither is a turn that asked the
// model nothing, such as a command that Claude Code answers itself. A launcher of an earlier release says nothing of it,
// and each of its turns counts.
func TestATurnThatAskedTheModelNothingIsNoLaterTurn(t *testing.T) {
	t.Parallel()
	ctx, s := t.Context(), taskwayStore(t)
	for name, tc := range map[string]struct {
		later   []shimwire.LauncherTurnEnd
		running string
		want    bool
	}{
		"no later turn": {},
		"a later turn, or one of an earlier launcher": {later: []shimwire.LauncherTurnEnd{{Turn: "turn-2"}}, want: true},
		"a compaction":                                      {later: []shimwire.LauncherTurnEnd{{Turn: "turn-2", Compaction: true}}},
		"a turn that asked nothing":                         {later: []shimwire.LauncherTurnEnd{{Turn: "turn-2", Unasked: true}}},
		"a turn that a person stopped":                      {later: []shimwire.LauncherTurnEnd{{Turn: "turn-2", Reason: "stopped"}}, want: true},
		"a turn that asked nothing, and its state is there": {later: []shimwire.LauncherTurnEnd{{Turn: "turn-2", Unasked: true}}, running: "turn-2"},
		"a turn after one that asked nothing":               {later: []shimwire.LauncherTurnEnd{{Turn: "turn-2", Unasked: true}, {Turn: "turn-3"}}, want: true},
		"a turn that runs after one that asked nothing":     {later: []shimwire.LauncherTurnEnd{{Turn: "turn-2", Unasked: true}}, running: "turn-3", want: true},
	} {
		session := "ses of " + name
		for i, end := range append([]shimwire.LauncherTurnEnd{{Turn: "turn-1", Saved: []string{"wait-1"}}}, tc.later...) {
			end.Number, end.Reason, end.At = uint64(i+1), cmp.Or(end.Reason, "completed"), at(i)
			if saved, err := s.SaveTurnEnd(ctx, taskwayToken, shimwire.LauncherTurnEnded{ID: end.Turn, Generation: 3, Session: session, End: end}, at(i)); err != nil || !saved {
				t.Fatalf("%s: the end of %s = %t, %v; want it saved", name, end.Turn, saved, err)
			}
		}
		if got, err := TurnStartedAfterRequest(ctx, s.Pool(), session, "wait-1", tc.running); err != nil || got != tc.want {
			t.Errorf("%s: a turn has started since the wait = %t, %v; want %t", name, got, err, tc.want)
		}
	}
}

// Dispatch shows the model of each launch of a task. An agent that the launcher runs says it with the
// ends of its turns, and the first model that answered in a launch stays the launch's model.
func TestALaunchGetsTheModelOfItsFirstTurnThatNamesOne(t *testing.T) {
	t.Parallel()
	ctx, st := t.Context(), migratedStore(t)
	seedTaskCustodyIssue(t, st)
	worker := tmuxClaim("legion-legion-legion-209-implementer")
	worker.Issue, worker.Tree, worker.Role = "LEGION-209", "LEGION-208", claim.RoleImplementer
	if _, err := st.PutClaim(ctx, worker); err != nil {
		t.Fatal(err)
	}
	launch := func(task string) (shimwire.LauncherTaskLaunch, string) {
		t.Helper()
		take, err := st.ReserveTaskTake(ctx, worker.Issue, task, 1)
		if err != nil {
			t.Fatal(err)
		}
		attempt := uuid.NewString()
		if err := st.RecordTaskTake(ctx, take, attempt); err != nil {
			t.Fatal(err)
		}
		saved, err := st.ReserveTaskLaunch(ctx, claim.TaskLaunch{Issue: worker.Issue, Task: task, Attempt: attempt, Launch: 1}, take.TeamRun, worker.Token)
		if err != nil {
			t.Fatal(err)
		}
		return shimwire.LauncherTaskLaunch{TaskLaunch: saved.TaskLaunch, BindingID: saved.BindingID}, take.TeamRun
	}
	build, team := launch("build")
	review, _ := launch("review")
	foreign := build
	foreign.BindingID = uuid.NewString()
	asTheAgentKnowsIt := review
	asTheAgentKnowsIt.Task = ""

	models := func() [2]string {
		t.Helper()
		var got [2]string
		for i, of := range []shimwire.LauncherTaskLaunch{build, review} {
			if err := st.Pool().QueryRow(ctx, `select coalesce(execution_model, '') from task_agent_launches where binding_id = $1::uuid`, of.BindingID).Scan(&got[i]); err != nil {
				t.Fatal(err)
			}
		}
		return got
	}
	for i, step := range []struct {
		name  string
		end   shimwire.LauncherTurnEnd
		again bool
		want  [2]string
	}{
		{name: "a turn of no task", end: shimwire.LauncherTurnEnd{Turn: "turn-1", Model: "model-of-no-task"}},
		{name: "a turn that failed before a model answered", end: shimwire.LauncherTurnEnd{Turn: "turn-2", Reason: "failed", Launches: []shimwire.LauncherTaskLaunch{build}}},
		{name: "a launch that is not this one", end: shimwire.LauncherTurnEnd{Turn: "turn-3", Model: "model-of-another", Launches: []shimwire.LauncherTaskLaunch{foreign}}},
		{name: "the new try", end: shimwire.LauncherTurnEnd{Turn: "turn-4", Model: "model-a", Launches: []shimwire.LauncherTaskLaunch{build}}, want: [2]string{"model-a"}},
		{name: "the same end after a restart", end: shimwire.LauncherTurnEnd{Turn: "turn-4", Model: "model-a", Launches: []shimwire.LauncherTaskLaunch{build}}, again: true, want: [2]string{"model-a"}},
		{name: "a later turn of the same task", end: shimwire.LauncherTurnEnd{Turn: "turn-5", Model: "model-b", Launches: []shimwire.LauncherTaskLaunch{build}}, want: [2]string{"model-a"}},
		{name: "a turn on both tasks", end: shimwire.LauncherTurnEnd{Turn: "turn-6", Model: "model-b", Launches: []shimwire.LauncherTaskLaunch{build, asTheAgentKnowsIt}}, want: [2]string{"model-a", "model-b"}},
	} {
		step.end.Number, step.end.At = uint64(i+1), at(i+1)
		saved, err := st.SaveTurnEnd(ctx, worker.Token, shimwire.LauncherTurnEnded{ID: "send", Generation: worker.Generation, Session: worker.Session, End: step.end}, at(i+2))
		if err != nil || saved == step.again {
			t.Fatalf("%s: saved = %t, %v; want %t", step.name, saved, err, !step.again)
		}
		if got := models(); got != step.want {
			t.Fatalf("after %s the launches have the models %q, want %q", step.name, got, step.want)
		}
	}

	rows, err := st.Pool().Query(ctx, `select issue, payload from outbox where kind = $1 order by id`, workerevent.TaskLaunchExecutionKind)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var told []string
	for rows.Next() {
		var owner string
		var body []byte
		if err := rows.Scan(&owner, &body); err != nil {
			t.Fatal(err)
		}
		var event workerevent.TaskLaunchExecution
		if err := json.Unmarshal(body, &event); err != nil {
			t.Fatal(err)
		}
		if owner != worker.Issue || event.SourceIssue != worker.Issue || event.Execution.TeamRun != team || event.Execution.ExecutionModel == nil {
			t.Fatalf("Dispatch would hear %s for %s", body, owner)
		}
		told = append(told, event.Attempt+" "+event.Execution.BindingID+" "+*event.Execution.ExecutionModel)
	}
	want := []string{build.Attempt + " " + build.BindingID + " model-a", review.Attempt + " " + review.BindingID + " model-b"}
	if err := rows.Err(); err != nil || !slices.Equal(told, want) {
		t.Fatalf("Dispatch would hear %q, %v; want each launch's model once, %q", told, err, want)
	}
}

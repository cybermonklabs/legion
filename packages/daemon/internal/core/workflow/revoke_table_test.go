package workflow

import (
	"reflect"
	"slices"
	"testing"
)

// The table of the revoke rule, field for field the Lean copy's Witnesses/RevokeInputs and the
// restated Witnesses/DoneInputs, but for a failure that names work on main, which stands (R7, doc.go's
// "To take a failure of work on main"): its want is that rule's.

func inputsIn(aState, cState TaskState, aPull, cPull string) State {
	s := integrationOverDone(TaskDone)
	s.Tasks[0].State, s.Tasks[0].PullState = aState, aPull
	s.Tasks[1].State, s.Tasks[1].PullState = cState, cPull
	return s
}

func failsA() Report {
	return attesterFail("t", cTester, 1, "t1", []Input{{Key: "a", Head: "a1"}, {Key: "c", Head: "c1"}}, []string{"a"})
}

func failsAC() Report {
	return attesterFail("t", cTester, 1, "t1", []Input{{Key: "a", Head: "a1"}, {Key: "c", Head: "c1"}}, []string{"a", "c"})
}

func wantRevoked(t *testing.T, got State, effects []Effect, id string) {
	t.Helper()
	if x := taskIn(t, got, id); x.State != TaskRunning || x.At != 1 || x.Pass != 1 {
		t.Errorf("input %s is %s at place %d, pass %d; want it running at its implementation step, pass 1", id, x.State, x.At, x.Pass)
	}
	if owed, _ := owedAt(effects, id, 1); !owed {
		t.Errorf("no start is owed to input %s at its implementation step", id)
	}
}

func wantWaiting(t *testing.T, got State, effects []Effect, id string, place int64) {
	t.Helper()
	if x := taskIn(t, got, id); x.Wait != WaitAttestation || x.At != place || x.Pass != 0 {
		t.Errorf("attester %s waits for %q at place %d, pass %d; want the attestation wait at place %d, pass 0", id, x.Wait, x.At, x.Pass, place)
	}
	if owed, ended := owedAt(effects, id, place); owed || ended {
		t.Errorf("attester %s is owed a start %t, its run ends returning to its place %t; want neither: it does not run again", id, owed, ended)
	}
}

func TestRevokeTable_DoneInputRevoked(t *testing.T) {
	got, effects := Step(inputsIn(TaskDone, TaskDone, "", ""), NewReport(200, failsA()))
	wantRevoked(t, got, effects, "a")
	wantWaiting(t, got, effects, "t", 1)
	if c := taskIn(t, got, "c"); c.State != TaskDone {
		t.Errorf("input c is %s, want it left done: the failure does not name it", c.State)
	}
	want := []EffectKind{EffectOweTask, EffectOpen, EffectEndStep}
	if k := effectKinds(effects); !slices.Equal(k, want) {
		t.Errorf("effects %v, want %v", k, want)
	}
}

func TestRevokeTable_VerifyingInputRevoked(t *testing.T) {
	got, effects := Step(inputsIn(TaskVerifying, TaskDone, "", ""), NewReport(200, failsA()))
	wantRevoked(t, got, effects, "a")
	wantWaiting(t, got, effects, "t", 1)
}

func TestRevokeTable_OnMainInputSkipped(t *testing.T) {
	start := inputsIn(TaskDone, TaskDone, PullRequestMerged, "")
	got, effects := Step(start, NewReport(200, failsAC()))
	if a := taskIn(t, got, "a"); a.State != TaskDone || a.Pass != 0 {
		t.Errorf("input a is %s, pass %d; want it left done: its own pull request merged, so its work is on main", a.State, a.Pass)
	}
	wantRevoked(t, got, effects, "c")
	wantWaiting(t, got, effects, "t", 1)
}

// t fails a and c, both done and on main: the failure stands, the issue records a defect of each,
// and t goes on as after a pass, past its one step, with no input returned. The fault it catches is
// a failure of work on main that returns that work, holds t, records no defect, or is refused.
func TestRevokeTable_AllOnMainStands(t *testing.T) {
	start := inputsIn(TaskDone, TaskDone, PullRequestMerged, PullRequestMerged)
	got, effects := Step(start, NewReport(200, failsAC()))
	// The step's agent is told once that its fail stands (tellFailStands, spec v135 "Work on main").
	if k, want := effectKinds(effects), []EffectKind{EffectRecordDefect, EffectRecordDefect, EffectRoleMessage, EffectNotice, EffectEndStep, EffectReadInputs}; !slices.Equal(k, want) {
		t.Fatalf("effects %v, want %v", k, want)
	}
	if defects := recordedDefects(effects); len(defects) != 2 || defects[0].Task != "a" || defects[1].Task != "c" {
		t.Errorf("the failure recorded the defects %+v, want one of a, then one of c", defects)
	}
	if x := taskIn(t, got, "t"); x.State != TaskPassed || x.Wait != "" || x.Pass != 0 {
		t.Errorf("attester t is %s, waiting for %q, pass %d; want it passed, waiting for nothing, pass 0", x.State, x.Wait, x.Pass)
	}
	for i := range 2 {
		if !reflect.DeepEqual(got.Tasks[i], start.Tasks[i]) {
			t.Errorf("input %s is %+v, want it as it was: its work is on main", start.Tasks[i].ID, got.Tasks[i])
		}
	}
}

func TestRevokeTable_W1RevokesItsDoneInput(t *testing.T) {
	report := attesterFail("b", cTester, 2, "b1", []Input{{Key: "a", Head: "a1"}}, []string{"a"})
	got, effects := Step(plannerThenTester(), NewReport(200, report))
	wantRevoked(t, got, effects, "a")
	wantWaiting(t, got, effects, "b", 2)
}

func TestRevokeTable_W2RevokesBothDoneInputs(t *testing.T) {
	got, effects := Step(integrationOverDone(TaskDone), NewReport(200, failsAC()))
	wantRevoked(t, got, effects, "a")
	wantRevoked(t, got, effects, "c")
	wantWaiting(t, got, effects, "t", 1)
}

func TestRevokeTable_PassedAndDoneInputsReturn(t *testing.T) {
	got, effects := Step(integrationOverDone(TaskPassed), NewReport(200, failsAC()))
	wantRevoked(t, got, effects, "a")
	wantRevoked(t, got, effects, "c")
	wantWaiting(t, got, effects, "t", 1)
}

func TestRevokeTable_DoneAgainOnlyThroughFinishAttested(t *testing.T) {
	revoked, _ := Step(inputsIn(TaskDone, TaskDone, "", ""), NewReport(200, failsA()))
	pass := Report{Key: "a-pass", Claim: cImplA, Role: Implementer, Task: "a", Generation: 3, Serving: 3, Entry: 2,
		Commit: "a2", Summary: "fixed", Body: `{"head":"a2"}`, Record: "rec-a", Version: 1, Session: "s-impl"}
	got, _ := Step(revoked, NewReport(400, pass))
	if a := taskIn(t, got, "a"); a.State != TaskPassed || a.PassedHead != "a2" {
		t.Errorf("input a is %s at head %s after its pass, want passed at a2, done only once finishAttested finds it attested", a.State, a.PassedHead)
	}
	if x := taskIn(t, got, "t"); x.Wait != WaitJoin || x.JoinAttempt != 2 {
		t.Errorf("attester t waits for %q, join attempt %d; want it rejoined, attempt 2", x.Wait, x.JoinAttempt)
	}
}

// revokeWithD is Main9982.lean's integration: integrationOverDone with a's own pull request in state
// aPull, and d, which implements, needs a, and runs at its implementation step.
func revokeWithD(aPull string) State {
	s := integrationOverDone(TaskDone)
	s.Tasks[0].PullState = aPull
	s.Tasks = []Task{s.Tasks[0], s.Tasks[1], {ID: "d", Line: implementing(cImplD), At: 1, State: TaskRunning, Needs: []string{"a"}},
		s.Tasks[2]}
	s.Runs = []Run{s.Runs[0], s.Runs[1], {Task: "d", Place: 1, Role: Implementer, Claim: cImplD, Entry: 1, Given: true}, s.Runs[2]}
	return s
}

// Main9982.lean merged_input_told_to_nobody, its row 12, with R7's defect: t fails a and c, both
// done; a's own pull request merged to main. a's defect is recorded and a stays; c goes back; d,
// which needs a, is told nothing: merged work failed is told to nobody.
func TestRevokeTable_MergedInputToldToNobody(t *testing.T) {
	start := revokeWithD(PullRequestMerged)
	got, effects := Step(start, NewReport(200, failsAC()))
	if k, want := effectKinds(effects), []EffectKind{EffectRecordDefect, EffectOweTask, EffectOpen, EffectEndStep}; !slices.Equal(k, want) {
		t.Fatalf("effects %v, want %v", k, want)
	}
	if effects[0].Defect.Task != "a" {
		t.Errorf("the failure records a defect of task %s, want a", effects[0].Defect.Task)
	}
	if effects[1].Owe.Task != "c" {
		t.Errorf("the failure owes task %s, want c", effects[1].Owe.Task)
	}
	if !reflect.DeepEqual(got.Tasks[0], start.Tasks[0]) {
		t.Errorf("input a is %+v, want it as it was: its work is on main", got.Tasks[0])
	}
	if c := got.Tasks[1]; c.State != TaskRunning {
		t.Errorf("input c is %s, want it running: it goes back", c.State)
	}
}

// Main9982.lean unmerged_input_told, the control: a's pull request open: d is told a's failed head, and
// both inputs go back.
func TestRevokeTable_UnmergedInputTold(t *testing.T) {
	_, effects := Step(revokeWithD(PullRequestOpen), NewReport(200, failsAC()))
	want := []EffectKind{EffectTell, EffectOweTask, EffectOpen, EffectOweTask, EffectOpen, EffectEndStep}
	if k := effectKinds(effects); !slices.Equal(k, want) {
		t.Fatalf("effects %v, want %v", k, want)
	}
	if tell := effects[0].Tell; tell.Task != "d" || tell.Claim != cImplD {
		t.Errorf("the failure tells task %s's %s, want d's %s", tell.Task, tell.Claim, cImplD)
	}
	if effects[1].Owe.Task != "a" || effects[3].Owe.Task != "c" {
		t.Errorf("the failure owes %s then %s, want a then c", effects[1].Owe.Task, effects[3].Owe.Task)
	}
}

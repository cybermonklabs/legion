package workflow

import (
	"reflect"
	"slices"
	"testing"
)

// The table of the revoke rule (LEGION, 2026-12-16 16:46Z and 16:49Z, INFRA-3570), field for field the Lean
// copy's Witnesses/RevokeInputs and the restated Witnesses/DoneInputs (infra-6532/input-return).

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

// wantWaiting is each row's attester after its failure: it waits for the inputs it returned
// (WaitReturned), at its own place, and runs no step again until they pass.
func wantWaiting(t *testing.T, got State, effects []Effect, id string, place int64) {
	t.Helper()
	if x := taskIn(t, got, id); x.Wait != WaitReturned || x.At != place || x.Pass != 0 {
		t.Errorf("attester %s waits for %q at place %d, pass %d; want the returned wait at place %d, pass 0", id, x.Wait, x.At, x.Pass, place)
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

func TestRevokeTable_AllOnMainRefused(t *testing.T) {
	start := inputsIn(TaskDone, TaskDone, PullRequestMerged, PullRequestMerged)
	got, effects := Step(start, NewReport(200, failsAC()))
	want := start
	want.LastEffect = start.LastEffect + 1
	if !reflect.DeepEqual(got, want) {
		t.Errorf("the refused failure changed the state; want it as it was but for LastEffect")
	}
	if len(effects) != 1 || effects[0].Kind != EffectRefuse || effects[0].Refuse.Status != 409 ||
		effects[0].Refuse.Code != "FAILED_INPUTS_ON_MAIN" {
		t.Errorf("effects %+v, want one refusal 409 FAILED_INPUTS_ON_MAIN", effects)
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
		Commit: "a2", Summary: "fixed", Body: `{"head":"a2"}`, Write: WriteWritten, Record: "rec-a", Version: 1, Session: "s-impl"}
	got, _ := Step(revoked, NewReport(400, pass))
	if a := taskIn(t, got, "a"); a.State != TaskPassed || a.PassedHead != "a2" {
		t.Errorf("input a is %s at head %s after its pass, want passed at a2, done only once finishAttested finds it attested", a.State, a.PassedHead)
	}
	if x := taskIn(t, got, "t"); x.Wait != WaitJoin || x.JoinAttempt != 2 {
		t.Errorf("attester t waits for %q, join attempt %d; want it rejoined, attempt 2", x.Wait, x.JoinAttempt)
	}
}

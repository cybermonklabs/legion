package workflow

import (
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
)

func subOwnerState(t *testing.T) State {
	t.Helper()
	s := State{Issue: "LEG-7", Tree: "LEG-7", Generation: 3, Owner: "root-architect"}
	// Decode the boundary fixture so the same case can run on the core before it reads part fields.
	if err := json.Unmarshal([]byte(`[
		{"ID":"f","At":1,"State":"running","Branch":"group-branch","OwnerClaim":"group-owner","Line":[{"Phase":"step","Role":"sub-owner","Claim":"group-owner"}]},
		{"ID":"f1","PartOf":"f","At":1,"State":"done","Branch":"first-branch","PassedHead":"first-head"},
		{"ID":"f2","PartOf":"f","At":1,"State":"done","Branch":"sink-branch","PassedHead":"sink-head","Needs":["f1"]},
		{"ID":"h","Needs":["f"],"State":"running"}
	]`), &s.Tasks); err != nil {
		t.Fatal(err)
	}
	return s
}

// The accepted report has the same parts and head as the read. Each refusal changes one of those
// facts or a part's standing; accepting without checking that fact would spend the key and move F.
func TestSubOwnerReportChecksAndKeepsItsParts(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, code, read string
		report           string
		change           func(*State)
	}{
		{name: "ready"},
		{name: "ready with handoff", report: `{"summary":"joined"}`},
		{name: "no parts", code: "TASK_HAS_NO_PARTS", change: func(s *State) { s.Tasks = []Task{s.Tasks[0], s.Tasks[3]} }},
		{name: "unfinished non-sink", code: "PARTS_NOT_DONE", change: func(s *State) { s.Tasks[1].State = TaskRunning }},
		{name: "missing sink", code: "PARTS_NOT_JOINED", read: `{"Head":"group-head","Inputs":[{"Task":"f2","Head":"sink-head"}],"Missing":["f2"]}`},
		{name: "wrong head", code: "PARTS_NOT_JOINED", read: `{"Head":"other-head","Inputs":[{"Task":"f2","Head":"sink-head"}]}`},
		{name: "changed sink after compare", code: "REPORT_STALE", change: func(s *State) { s.Tasks[2].PassedHead = "new-sink-head" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := subOwnerState(t)
			if tc.change != nil {
				tc.change(&s)
			}
			r := Report{Key: "report-f", Claim: "group-owner", Role: "sub-owner", Task: "f", Generation: 3, Serving: 3, Commit: "group-head", Verdict: VerdictPass}
			if tc.report != "" {
				r.Body, r.Record = tc.report, "record-f"
			}
			read := tc.read
			if read == "" {
				read = `{"Head":"group-head","Inputs":[{"Task":"f2","Head":"sink-head"}]}`
			}
			if err := json.Unmarshal([]byte(`{"Parts":`+read+`}`), &r); err != nil {
				t.Fatal(err)
			}
			got, effects := Step(s, NewReport(300, r))
			if tc.code != "" {
				s.LastEffect++
				if len(effects) != 1 || effects[0].Refuse.Code != tc.code || effects[0].Refuse.Status != 409 || !reflect.DeepEqual(got, s) {
					t.Fatalf("report: effects %s and tasks %s; want %s and unchanged task state and keys", encoded(effects), encoded(got.Tasks), tc.code)
				}
				return
			}
			f := got.Tasks[0]
			if f.State != TaskDone || f.PassedHead != "group-head" || f.JoinedHead != "group-head" || !slices.Equal(f.JoinedInputs, []Input{{Key: "f2", Head: "sink-head"}}) {
				t.Fatalf("taken report left F at %+v; want both heads and the one sink input", f)
			}
			if row := rowAt(got.Rows, "f", 1, "sub-owner"); row.Report != r.Body || row.Record != r.Record {
				t.Fatalf("recorded report = %+v; want body %q and record %q", row, r.Body, r.Record)
			}
			if inputs, ready := joinInputs(got.Tasks, got.Tasks[3]); !ready || !slices.Equal(inputs, []Input{{Key: "f", Head: "group-head"}}) {
				t.Fatalf("H takes %v (ready %t); want F's reported head", inputs, ready)
			}
		})
	}
}

func partsNotices(effects []Effect) []Notice {
	var found []Notice
	for _, e := range effects {
		if e.Kind == EffectNotice && e.Notice.Kind == "parts-done" {
			found = append(found, e.Notice)
		}
	}
	return found
}

// An unfinished non-sink holds the notice; duplicate settles cannot retell it. A new pass with
// the same head after the sink returns is distinct work and must tell F again.
func TestSubOwnerHearsWhenAllPartsPassAndAgainAfterReturn(t *testing.T) {
	t.Parallel()
	s := subOwnerState(t)
	s.Tasks[1].State = TaskRunning
	s, effects := Step(s, NewSettle(300))
	if len(partsNotices(effects)) != 0 {
		t.Fatal("told the sub-owner while a part was still running")
	}
	s.Tasks[1].State = TaskDone
	for i := range 2 {
		got, effects := Step(s, NewSettle(310))
		notices := partsNotices(effects)
		if len(notices) != 1 || notices[0].To != "group-owner" || !strings.Contains(notices[0].Why, "Branch: group-branch") || !strings.Contains(notices[0].Why, "Part f2: sink-branch @ sink-head") || strings.Contains(notices[0].Why, "first-head") {
			t.Fatalf("pass %d: notices %+v; want only the sink head told to F's owner", i, notices)
		}
		s, effects = Step(got, NewSettle(320))
		if len(partsNotices(effects)) != 0 {
			t.Fatal("a repeated settle told the same pass again")
		}
		s.Tasks[2].Pass++
	}
}

// A phase move of a part is for its group owner, not for the issue architect. A task with no
// group uses the original recipient. The same task owner runs the owner-run retro.
func TestTaskMovesAndRetroUseTheTaskOwner(t *testing.T) {
	t.Parallel()
	s := subOwnerState(t)
	part := s.Tasks[1]
	if err := json.Unmarshal([]byte(`{"OwnerClaim":"group-owner"}`), &part); err != nil {
		t.Fatal(err)
	}
	s.OwnArchitect = "root-architect"
	part.Line = []LineStep{{Phase: StepPhase, Role: Tester, Claim: "tester"}, {Phase: Retro, Role: Architect, Claim: "root-architect"}}
	part.OwnersRetro = true
	if notice, _ := endingOf(s, part, StepPhase, Row{}, Run{}); notice.To != "group-owner" {
		t.Errorf("part's move was told to %q; want its group owner", notice.To)
	}
	if got := claimOf(s, part, 2); got != "group-owner" {
		t.Errorf("part's owner-run retro uses %q; want its group owner", got)
	}
	if notice, _ := endingOf(s, s.Tasks[3], StepPhase, Row{}, Run{}); notice.To != "root-architect" {
		t.Errorf("unrelated task's move was told to %q; want the issue owner", notice.To)
	}
}

// A part returning at the same head invalidates F's report. The single-mark control has only the
// actual report; the other case also carries marks for later visit counters without those reports.
func TestReturningPartReturnsReportedGroup(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name        string
		futureMarks int
	}{
		{name: "current report only"},
		{name: "marks without reports for later visits", futureMarks: 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := subOwnerState(t)
			s.Tasks = []Task{s.Tasks[0], s.Tasks[2]}
			s.Tasks[1].Needs = nil
			r := Report{Key: "report-f", Claim: "group-owner", Role: SubOwner, Task: "f", Generation: 3, Serving: 3,
				Commit: "group-head", Verdict: VerdictPass, Parts: &PartsRead{Head: "group-head", Inputs: []PartInput{{Task: "f2", Head: "sink-head"}}}}
			s, _ = Step(s, NewReport(300, r))
			s, effects := Step(s, NewSettle(310))
			if s.Tasks[0].State != TaskDone || countKind(effects, EffectOweTask) != 0 {
				t.Fatalf("settle without a return left F at %s with %s", s.Tasks[0].State, encoded(effects))
			}
			i := slices.IndexFunc(s.Told, func(m Told) bool { return m.Kind == KeptPartsReport })
			if i == -1 {
				t.Fatal("the accepted report did not persist a report mark")
			}
			mark := s.Told[i]
			suffix, ok := strings.CutPrefix(mark.Key, "LEG-7:3:f:0:")
			if !ok {
				t.Fatalf("report mark %q does not name the first visit", mark.Key)
			}
			for pass := 1; pass <= tc.futureMarks; pass++ {
				s.Told = putTold(s.Told, Told{Kind: mark.Kind, Key: fmt.Sprintf("LEG-7:3:f:%d:%s", pass, suffix)})
			}
			s.Tasks[1].State = TaskRunning
			s.Tasks[1].Pass++
			s, effects = Step(s, NewSettle(320))
			if f := s.Tasks[0]; f.At != 1 || f.State != TaskRunning || f.Pass != 1 || countKind(effects, EffectOweTask) != 1 ||
				!slices.ContainsFunc(effects, func(e Effect) bool {
					return e.Kind == EffectOweTask && e.Owe.Task == "f" && e.Owe.Claim == "group-owner" && e.Owe.MovedBack
				}) {
				t.Errorf("first settle left F at place %d with %d returns and %d effects; want one new sub-owner run, got %s",
					f.At, f.Pass, len(effects), encoded(effects))
			}
			s, effects = Step(s, NewSettle(330))
			if s.Tasks[0].Pass != 1 || len(effects) != 0 {
				t.Errorf("settle without a new change left F with %d returns and %d effects; want one return total and no new effects",
					s.Tasks[0].Pass, len(effects))
			}
			if t.Failed() {
				return
			}
			s.Tasks[1].State = TaskDone
			r.Key = "report-f-again"
			s, effects = Step(s, NewReport(340, r))
			if s.Tasks[0].State != TaskDone || s.Tasks[0].Pass != 1 || countKind(effects, EffectRefuse) != 0 {
				t.Fatalf("F could not report again after its part passed: %+v, %s", s.Tasks[0], encoded(effects))
			}
			s.Tasks[1].Pass++
			s, effects = Step(s, NewSettle(350))
			if s.Tasks[0].Pass != 2 || countKind(effects, EffectOweTask) != 1 {
				t.Fatalf("a changed part attempt left F with %d returns, want two and exactly one new start: %s",
					s.Tasks[0].Pass, encoded(effects))
			}
		})
	}
}

// A return among the listed steps does not replace the stand-in's completed report. Leaving the
// parts alone keeps F at that later step; returning a part sends F all the way to the stand-in.
func TestPartReturnAfterAGroupReturnToALaterStep(t *testing.T) {
	t.Parallel()
	s := subOwnerState(t)
	s.Tasks[0].Line = append(s.Tasks[0].Line,
		LineStep{Phase: StepPhase, Role: "check", Claim: "checker"},
		LineStep{Phase: StepPhase, Role: "finish", Claim: "finisher"})
	for _, event := range []Event{
		NewReport(300, Report{Key: "group", Task: "f", Claim: "group-owner", Role: SubOwner, Generation: 3, Serving: 3, Verdict: VerdictPass,
			Commit: "group-head", Parts: &PartsRead{Head: "group-head", Inputs: []PartInput{{Task: "f2", Head: "sink-head"}}}}),
		NewReport(310, Report{Key: "check", Task: "f", Claim: "checker", Role: "check", Generation: 3, Serving: 3, Verdict: VerdictPass}),
		NewReport(320, Report{Key: "finish", Task: "f", Claim: "finisher", Role: "finish", Generation: 3, Serving: 3, Verdict: VerdictFail, ReturnTo: 2}),
	} {
		var effects []Effect
		s, effects = Step(s, event)
		if countKind(effects, EffectRefuse) != 0 {
			t.Fatalf("report %s refused: %s", event.Report.Role, encoded(effects))
		}
	}
	s, effects := Step(s, NewSettle(330))
	if f := s.Tasks[0]; f.At != 2 || f.Pass != 1 || countKind(effects, EffectOweTask) != 0 {
		t.Fatalf("unchanged parts left F at place %d after %d returns: %s", f.At, f.Pass, encoded(effects))
	}
	s.Tasks[2].State = TaskRunning
	s.Tasks[2].Pass++
	s, effects = Step(s, NewSettle(340))
	if f := s.Tasks[0]; f.At != 1 || f.Pass != 2 || countKind(effects, EffectOweTask) != 1 {
		t.Fatalf("returning a part left F at place %d after %d returns, want place 1 after two returns: %s", f.At, f.Pass, encoded(effects))
	}
}

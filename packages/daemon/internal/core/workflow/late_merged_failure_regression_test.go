package workflow

import (
	"slices"
	"strings"
	"testing"
)

// A failure recorded before its input reached main must still rejoin the attester; only a current
// failure actually taken as a defect may release the attestation wait without that rejoin.
func TestLateMergedFailureStillRejoins(t *testing.T) {
	t.Parallel()
	t.Run("late report after the returned input merged", func(t *testing.T) {
		t.Parallel()
		got, effects := Step(msCaseALate(), NewReport(200, msReviewerReport("c", "c1", "rev-1")))
		if c := taskIn(t, got, "c"); c.State != TaskRunning || c.Wait != "" || c.Pass != 1 || c.JoinAttempt != 2 {
			t.Errorf("c after its late review = %+v, want a rejoin at pass 1, attempt 2", c)
		}
		if k := effectKinds(effects); !slices.Contains(k, EffectReportStep) || !slices.Contains(k, EffectStartCarriedTask) || slices.Contains(k, EffectRecordDefect) {
			t.Errorf("late report effects %v, want report_step and a carried start, with no defect", k)
		}
	})
	t.Run("current failure of input on main", func(t *testing.T) {
		t.Parallel()
		start := onMainFact(mfHeld(false, false), true, "a")
		start.Tasks[2].Wait = ""
		start.Rows = nil
		start.Evidence = nil
		report := msTesterReport("t", "t1", []string{"a"})
		report.Read = AttestationRead{Task: "t", Position: 1, Entry: 1, Attempt: 1, Head: "t1", Inputs: []Input{{Key: "a", Head: "a1"}}}
		got, effects := Step(start, NewReport(200, report))
		if d := recordedDefects(effects); len(d) != 1 || d[0].Task != "a" {
			t.Fatalf("current failure recorded %+v, want a's defect", d)
		}
		if x := taskIn(t, got, "t"); x.Wait != WaitAttestation || x.Pass != 0 || x.JoinAttempt != 1 {
			t.Fatalf("t after current failure = %+v, want its attestation wait, pass 0, attempt 1", x)
		}
		got, effects = Step(got, NewSettle(300))
		if x := taskIn(t, got, "t"); x.Wait != WaitAttestation || x.Pass != 0 || x.JoinAttempt != 1 {
			t.Errorf("t after settle = %+v, want its attestation wait, pass 0, attempt 1", x)
		}
		if slices.Contains(effectKinds(effects), EffectStartCarriedTask) {
			t.Errorf("settle rejoined t after its current failure: %+v", effects)
		}
	})
}

func TestALateFailureOfMergedWorkStandsWithoutMovingSteps(t *testing.T) {
	t.Parallel()
	for _, role := range []string{Tester, Reviewer} {
		t.Run(role, func(t *testing.T) {
			t.Parallel()
			start := doneAttesting(PullRequestMerged, PullRequestOpen)
			report := cFails("a")
			report.Read = AttestationRead{}
			report.Role = role
			from := Testing
			if role == Reviewer {
				from = Reviewing
				report.Verdict = ""
			}
			changeTask(t, &start, "c", func(c *Task) {
				c.Line = []LineStep{{Phase: from, Role: role, Claim: report.Claim, Attests: true},
					{Phase: Accepting, Role: Architect, Owner: true}}
				c.At = 2
			})
			start.Runs = []Run{{Task: "c", Place: 1, Role: role, Claim: report.Claim, Entry: 1, Given: true, Phase: from}}
			got, effects := Step(start, NewReport(200, report))
			if row := rowAt(got.Rows, "c", 1, role); row.Verdict != VerdictFail || row.Report != report.Body || row.Record != report.Record {
				t.Errorf("the late failure's row = %+v, want fail and report %q (%s); effects: %v",
					row, report.Body, report.Record, effectKinds(effects))
			}
			wantStep := StepRecord{Task: "c", Place: 1, Role: role, Claim: report.Claim, Entry: 1, Record: report.Record}
			if !slices.ContainsFunc(effects, func(f Effect) bool {
				return f.Kind == EffectReportStep && f.Step == wantStep
			}) {
				t.Errorf("effects = %+v, want the report on the ended step %+v", effects, wantStep)
			}
			if d := recordedDefects(effects); len(d) != 1 || d[0].Task != "a" || d[0].Role != role ||
				d[0].Head != report.Commit || !strings.Contains(d[0].Why, "Step 1 ("+role+") of task c") ||
				!strings.Contains(d[0].Why, report.Record) || !strings.Contains(d[0].Why, report.Summary) {
				t.Errorf("defects = %+v, want one defect of a with the %s's report %s", d, role, report.Record)
			}
			for i, before := range start.Tasks {
				after := got.Tasks[i]
				if after.At != before.At || after.State != before.State || after.Pass != before.Pass || after.Wait != before.Wait {
					t.Errorf("task %s moved: before %+v, after %+v", before.ID, before, after)
				}
			}
			for _, f := range effects {
				switch f.Kind {
				case EffectEndStep, EffectOweTask, EffectStartCarriedTask:
					t.Errorf("the late report ended or started work: %+v", f)
				}
			}
		})
	}
}

func TestALateReviewNamingMergedWorkRejoinsOnSettle(t *testing.T) {
	t.Parallel()
	start := lateReportState(false, true)
	changeTask(t, &start, "c", func(c *Task) {
		c.Line = []LineStep{c.Line[0], {Phase: Testing, Role: Tester, Claim: "test-c"}, c.Line[1]}
	})
	report := msReviewerReport("c", "c1", "rec-late")
	report.FailedTasks = []string{"a"}
	got, effects := Step(start, NewReport(200, report))
	kinds := slices.DeleteFunc(effectKinds(effects), func(k EffectKind) bool { return k == EffectReadInputs })
	if want := []EffectKind{EffectRecordDefect, EffectReportStep, EffectStartCarriedTask}; !slices.Equal(kinds, want) {
		t.Fatalf("late review effects = %v, want its defect, report and carried start: %v", kinds, want)
	}
	c := taskIn(t, got, "c")
	if c.At != 1 || c.JoinAttempt != 2 || !slices.ContainsFunc(effects, func(e Effect) bool {
		return e.Kind == EffectStartCarriedTask && e.CarriedTask == "c"
	}) {
		t.Fatalf("late review left C at %+v with %v, want a carried start at its first step on attempt 2", c, effects)
	}
	if !slices.Equal(got.Evidence, start.Evidence) {
		t.Errorf("the late review replaced evidence: got %+v, want %+v", got.Evidence, start.Evidence)
	}
	settled, effects := Step(got, NewSettle(300))
	next := taskIn(t, settled, "c")
	if next.At != 1 || next.Wait != "" || next.Pass != 1 || next.JoinAttempt != 2 ||
		slices.Contains(effectKinds(effects), EffectStartCarriedTask) || slices.Contains(effectKinds(effects), EffectOweTask) {
		t.Fatalf("settling the late report left C at %+v; want one rejoin at attempt 2, effects %v", next, effectKinds(effects))
	}
	still, effects := Step(settled, NewSettle(400))
	again := taskIn(t, still, "c")
	if again.At != next.At || again.Wait != next.Wait || again.Pass != next.Pass || again.JoinAttempt != next.JoinAttempt ||
		slices.Contains(effectKinds(effects), EffectStartCarriedTask) || slices.Contains(effectKinds(effects), EffectOweTask) {
		t.Fatalf("second settle moved C from %+v to %+v or started work: %v", next, again, effectKinds(effects))
	}
}

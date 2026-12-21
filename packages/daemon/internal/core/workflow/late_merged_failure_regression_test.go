package workflow

import (
	"slices"
	"testing"
)

// A failure recorded before its input reached main must still rejoin the attester; only a current
// failure actually taken as a defect may release the attestation wait without that rejoin.
func TestLateMergedFailureStillRejoins(t *testing.T) {
	t.Parallel()
	t.Run("late report after the returned input merged", func(t *testing.T) {
		t.Parallel()
		got, effects := Step(msCaseALate(), NewReport(200, msReviewerReport("c", "c1", "rev-1")))
		if c := taskIn(t, got, "c"); c.State != TaskRunning || c.Wait != WaitJoin || c.Pass != 1 || c.JoinAttempt != 2 {
			t.Errorf("c after its late review = %+v, want a rejoin at pass 1, attempt 2", c)
		}
		if k := effectKinds(effects); !slices.Contains(k, EffectReportStep) || !slices.Contains(k, EffectJoin) || slices.Contains(k, EffectRecordDefect) {
			t.Errorf("late report effects %v, want report_step and join, with no defect", k)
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
		if slices.Contains(effectKinds(effects), EffectJoin) {
			t.Errorf("settle rejoined t after its current failure: %+v", effects)
		}
	})
}

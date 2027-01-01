package workflow

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

// A report of the current look after that look ended, on a check a release before SAMI-1 left
// waiting for its next look, closes the check, a pending as not run, and names no wake.
func TestALateReportOfTheCurrentLookClosesTheCheck(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		verdict string
		outcome record.CheckOutcome
	}{
		{name: "a pass after the look ended closes the check as recorded", verdict: "pass", outcome: record.CheckRecorded},
		{name: "a fail after the look ended closes it as a defect", verdict: "fail", outcome: record.CheckDefect},
		{name: "a pending after the look ended closes it as not run", verdict: "pending", outcome: record.CheckNotRun},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := childCheckRig(t)
			waitingLegacyCheck(t, rig)
			if got := refusalCode(rig.apply("late", intake.CheckReport{Issue: "LEGION-209", Look: 1, Verdict: tc.verdict, Summary: "drove it"})); got != "" {
				t.Fatalf("the late %s report = %q, want it recorded", tc.verdict, got)
			}
			after := productionCheck(t, rig.pool, "LEGION-209")
			if after == nil || after.Open() || after.Outcome != tc.outcome {
				t.Fatalf("the check after the late %s = %+v, want it closed as %s", tc.verdict, after, tc.outcome)
			}
			if rows := checkWakeRows(t, rig.pool, "LEGION-209"); len(rows) != 1 {
				t.Fatalf("check_wake rows = %+v, want the earlier release's one alone: the report names no wake", rows)
			}
		})
	}
}

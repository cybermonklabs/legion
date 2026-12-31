package workflow

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

func TestALateReportOfTheCurrentLookIsRecorded(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		verdict string
		outcome record.CheckOutcome
		open    bool
	}{
		{name: "a pass after the look ended closes the check as recorded", verdict: "pass", outcome: record.CheckRecorded},
		{name: "a fail after the look ended closes it as a defect", verdict: "fail", outcome: record.CheckDefect},
		{name: "a pending after the look ended leaves the check open", verdict: "pending", open: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := childCheckRig(t)
			check := productionCheck(t, rig.pool, "LEGION-209")
			if check == nil || !check.LookOpen {
				t.Fatalf("the check before its look ended = %+v, want look 1 open", check)
			}
			rig.apply("tester-failed", failedClaim("LEGION-209", claim.RoleTester))
			if ended := productionCheck(t, rig.pool, "LEGION-209"); ended == nil || ended.LookOpen || !ended.Open() {
				t.Fatalf("the check after its look's tester failed = %+v, want the look ended and the check open", ended)
			}

			if got := refusalCode(rig.apply("late", intake.CheckReport{Issue: "LEGION-209", Look: 1, Verdict: tc.verdict, Summary: "drove it"})); got != "" {
				t.Fatalf("the late %s report = %q, want it recorded", tc.verdict, got)
			}

			after := productionCheck(t, rig.pool, "LEGION-209")
			if after == nil {
				t.Fatal("the check is gone")
			}
			if tc.open {
				if !after.Open() || after.Outcome != "" {
					t.Fatalf("the check after the late pending = %+v, want it still open", after)
				}
				return
			}
			if after.Open() || after.Outcome != tc.outcome {
				t.Fatalf("the check after the late %s = %+v, want it closed as %s", tc.verdict, after, tc.outcome)
			}
		})
	}
}

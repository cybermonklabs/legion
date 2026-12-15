package workflowcore_test

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// The core's record_defect reaches the defects the issue's next change carries, through the write a
// role's report_defect makes: the defect of the issue, for the role of the failed step, at the head
// of the task's pull request where the step's completion names none, with the owning architect
// told. The control applies the same step with no record_defect, and no defect is written.
func TestARecordedDefectReachesTheIssuesDefects(t *testing.T) {
	t.Parallel()
	const head = "0123456789abcdef0123456789abcdef01234567"
	const why = "step 3 (tester) of task default of LEGION-208 failed: tests fail. The step attests no task, so no return takes its work back."
	defects := func(r *rig) int {
		return r.count(`select count(*) from defects where issue = $1 and kind = 'defect' and role = 'tester' and head = $2 and text = $3 and generation = 7`,
			issueKey, head, why)
	}
	seeded := func(t *testing.T) *rig {
		r := newRig(t, phase.Testing, nil)
		r.seedPullRequest(record.PullRequest{State: record.PullRequestOpen, HeadSHA: head})
		return r
	}
	t.Run("the carrier writes the defect and tells the architect", func(t *testing.T) {
		t.Parallel()
		r := seeded(t)
		r.carry("defect", nil, workflow.Effect{Kind: workflow.EffectRecordDefect, Defect: workflow.Defect{Task: "default", Place: 3, Why: why}})
		if n := defects(r); n != 1 {
			t.Fatalf("defects of the tester at %s with the core's words = %d, want 1", head, n)
		}
		notices := payloads[record.Notice](r, "notice")
		if len(notices) != 1 || notices[0].Kind != "defect-reported" {
			t.Fatalf("the notices are %+v, want the one defect-reported notice to the architect", notices)
		}
	})
	t.Run("control: the same step with no record_defect writes no defect", func(t *testing.T) {
		t.Parallel()
		r := seeded(t)
		r.carry("no-defect", nil)
		if n := defects(r); n != 0 {
			t.Fatalf("defects written with no record_defect = %d, want 0", n)
		}
	})
}

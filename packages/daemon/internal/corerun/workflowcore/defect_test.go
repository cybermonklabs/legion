package workflowcore_test

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// The core's record_defect, a failure that names work already on main (R7), reaches the defects the
// issue's next change carries, through the write a role's report_defect makes: the defect of the
// issue at its generation, for the failed step's role at the head its report names, with the core's
// words, and the owning architect told. A second record_defect with the same words, folded, is that
// defect and writes nothing. The control applies the same step with no record_defect, and no defect
// is written.
func TestARecordedDefectReachesTheIssuesDefects(t *testing.T) {
	t.Parallel()
	const head = "0123456789abcdef0123456789abcdef01234567"
	const why = "Step 3 (tester) of task default of LEGION-208 failed task default, whose work is already on main, so no return can take it back. Its report (record rec-test): tests fail"
	defect := workflow.Effect{Kind: workflow.EffectRecordDefect, Defect: workflow.Defect{Task: "default", Role: "tester", Head: head, Why: why}}
	defects := func(r *rig) int {
		return r.count(`select count(*) from defects where issue = $1 and kind = 'defect' and role = 'tester' and head = $2 and text = $3 and generation = 7`,
			issueKey, head, why)
	}
	t.Run("the carrier writes the defect once and tells the architect", func(t *testing.T) {
		t.Parallel()
		r := newRig(t, phase.Testing, nil)
		r.carry("defect", nil, defect)
		if n := defects(r); n != 1 {
			t.Fatalf("defects of the tester at %s with the core's words = %d, want 1", head, n)
		}
		r.carry("defect-again", nil, workflow.Effect{Kind: workflow.EffectRecordDefect, Defect: workflow.Defect{Task: "default", Role: "tester",
			Head: head, Why: "  " + why + "\n"}})
		if n := r.count(`select count(*) from defects where issue = $1`, issueKey); n != 1 {
			t.Fatalf("defects after the same words again = %d, want the one", n)
		}
		notices := payloads[record.Notice](r, "notice")
		if len(notices) != 1 || notices[0].Kind != "defect-reported" {
			t.Fatalf("the notices are %+v, want the one defect-reported notice to the architect", notices)
		}
	})
	t.Run("control: the same step with no record_defect writes no defect", func(t *testing.T) {
		t.Parallel()
		r := newRig(t, phase.Testing, nil)
		r.carry("no-defect", nil)
		if n := defects(r); n != 0 {
			t.Fatalf("defects written with no record_defect = %d, want 0", n)
		}
	})
}

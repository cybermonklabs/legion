package workflow

import (
	"fmt"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// INFRA-8378's rule R1: the daemon sends the architect no phase-finished notice for any move, and
// the next role still gets the handoff of the step before it in its task. This test measures that
// rule on two finished steps of LEGION-208 on the owner's plan `planner implementer tester
// reviewer` (the default line's first four steps; the workflow core of #10082 opens the gate only
// on a run with plan rows): the planner's completion, which moves the issue to implementing and
// starts the implementer, and the implementer's, which moves it to testing and starts the tester.
// For each step it checks (a) where the issue moved, (b) that the newest start of the next role
// names the finished step's handoff record and commit, and (c) that the completion wrote no
// phase-finished notice. The notices of the gate's opening are counted before the first
// completion, so they are not read as a completion's.
func TestAFinishedStepTellsTheArchitectNoPhaseFinishedAndHandsItsHandoffOn(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := stepEngine(nil)
	root := stepRoot(t, pool, phase.Admitted)
	seedStepsPlan(t, pool, root.Key, root.Generation, "planner", "implementer", "tester", "reviewer")
	move(t, pool, engine, root.Key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
	// brief is each notice's kind, role, phase, summary, verdict and reason, the fields a
	// phase-finished notice carries.
	brief := func(notices []record.Notice) []string {
		var lines []string
		for _, n := range notices {
			lines = append(lines, fmt.Sprintf("%s role=%q phase=%q summary=%q verdict=%q reason=%q", n.Kind, n.Role, n.Phase, n.Summary, n.Verdict, n.Reason))
		}
		return lines
	}
	t.Logf("the gate's opening of %s wrote the phase-finished notices %q", root.Key, brief(noticesOf(t, pool, root.Key, "phase-finished")))
	for i, step := range []struct {
		from, to claim.Role
		word     string
		then     phase.Phase
	}{
		{claim.RolePlanner, claim.RoleImplementer, "plan", phase.Implementing},
		{claim.RoleImplementer, claim.RoleTester, "implement", phase.Testing},
	} {
		before := noticesOf(t, pool, root.Key, "phase-finished")
		rowsBefore := issueOutboxOf(t, pool, root.Key, string(record.OutboxKindNotice))
		fact := intake.HandoffComplete{Issue: root.Key, Generation: root.Generation, Role: step.from, Claim: wakeTokenOf(t, root.Key, step.from),
			Summary: step.word + " completed", Commit: "head", HandoffRecord: step.word + "-record", HandoffVersion: 1}
		if result := applyFacts(t, pool, engine)(fmt.Sprintf("completion-%d", i), fact); result.Refusal != nil {
			t.Fatalf("the %s's completion was refused: %+v", step.from, result.Refusal)
		}
		// (a) The finished step moved the issue on.
		if got := issueOf(t, pool, engine, root.Key).Phase; got != step.then {
			t.Fatalf("(a) after the %s's completion %s stands in %s, want %s", step.from, root.Key, got, step.then)
		}
		// (b) The next role's newest start names the finished step's handoff.
		starts := roleStartsOf(t, pool, root.Key, step.to)
		want := []string{
			fmt.Sprintf("Handoff: %[1]s version %[2]d (dispatch handoff-read --issue %[3]s --phase %[1]s --version %[2]d)", step.word, fact.HandoffVersion, root.Key),
			"Handoff commit: " + fact.Commit + ".",
		}
		if len(starts) == 0 {
			t.Errorf("(b) the %s's completion started no %s, want a start naming %q", step.from, step.to, want)
		} else {
			for _, text := range want {
				if task := starts[len(starts)-1].Task; !strings.Contains(task, text) {
					t.Errorf("(b) the %s's newest start after the %s's completion has the task %q, want it to contain %q", step.to, step.from, task, text)
				}
			}
		}
		// (c) The completion wrote no phase-finished notice.
		after := noticesOf(t, pool, root.Key, "phase-finished")
		rowsAfter := issueOutboxOf(t, pool, root.Key, string(record.OutboxKindNotice))
		if len(after) < len(before) || len(rowsAfter) < len(rowsBefore) {
			t.Fatalf("UNKNOWN: %s held %d phase-finished notices (%d notice rows) before the %s's completion and %d (%d) after; the count cannot be read",
				root.Key, len(before), len(rowsBefore), step.from, len(after), len(rowsAfter))
		}
		var written []string
		for _, row := range rowsAfter[len(rowsBefore):] {
			written = append(written, fmt.Sprintf("%d %s", row.id, row.payload))
		}
		t.Logf("the %s's completion wrote the notice rows %q", step.from, written)
		if added := after[len(before):]; len(added) != 0 {
			t.Errorf("(c) the %s's completion, which moved %s to %s, wrote %d phase-finished notices: %q", step.from, root.Key, step.then, len(added), brief(added))
		}
	}
}

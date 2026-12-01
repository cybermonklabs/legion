package writerhold

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/holdrecord"
)

// The minter auditor's Job, which may run for 30 minutes, runs only once the reads that would
// refuse the run anyway have passed: prepare, and set with --workflow, read the row first and
// refuse one that is not released (startHold's check); set with --hold reads the row and the hold's
// journal first and refuses a row that is not prepare or held under that hold (Set's check), or a
// hold whose set is done. Each refusal creates no Job: the fake API server records no create. The
// control is prepare and set as they stood, which ran the Job first and refused after it.
func TestHoldARefusedPrepareOrSetRunsNoMinterAuditor(t *testing.T) {
	h := newHeldStack(t)
	jobs := func() int {
		n := 0
		for _, call := range h.auditor.Calls() {
			if call.Verb == "create" && call.Resource == "jobs" {
				n++
			}
		}
		return n
	}
	id := h.prepared(holdrecord.WorkflowBucketsCreate)
	for _, c := range []struct {
		name string
		args []string
		says string
	}{
		{"prepare over a prepared row", []string{actionPrepare, "--workflow", string(holdrecord.WorkflowBucketsCreate), "--reason", "a second hold"},
			"a second hold is refused"},
		{"set --workflow over a prepared row", []string{actionSet, "--workflow", string(holdrecord.WorkflowBucketsCreate), "--reason", "a second hold"},
			"a second hold is refused"},
		{"set --hold of another hold", []string{actionSet, "--hold", "another-hold", "--reason", "another hold"},
			"not prepared or held under another-hold"},
	} {
		before := jobs()
		code, _, stderr := h.run(c.args...)
		require.Equal(t, 1, code, "%s: %s", c.name, stderr)
		require.Contains(t, stderr, c.says, c.name)
		require.Equal(t, before, jobs(), "%s: the refused run created the minter auditor's Job", c.name)
	}

	h.heldWithoutTheSteps(id)
	before := jobs()
	code, _, stderr := h.run(actionSet, "--hold", id, "--reason", "set again")
	require.Equal(t, 1, code, "set --hold of a hold whose set is done: %s", stderr)
	require.Contains(t, stderr, holdrecord.CommandSet+" is done")
	require.Equal(t, before, jobs(), "set --hold of a hold whose set is done created the minter auditor's Job")
}

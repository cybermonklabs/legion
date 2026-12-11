package writerhold

import "testing"

// TestPlantedSkipForTheRedRun is planted on a CI-only branch that never merges: the linked-2.15.1
// writerhold_test must fail on any skipped test, and this skip must turn that target red.
func TestPlantedSkipForTheRedRun(t *testing.T) {
	t.Parallel()
	t.Skip("planted skip: the linked 2.15.1 writerhold_test fails on a skipped test")
}

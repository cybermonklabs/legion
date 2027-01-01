package waysback

import "testing"

// TestTheExitCodesAreTheNumbersTheStagingGateReads pins the exit codes of legiond ways-back to the
// numbers that agent-infra's staging gate reads from the runner's container. The gate is
// .github/scripts/staging-ways-back-gate.sh of theorem-labs/agent-infra#27158; at 565aca44 its case
// lines read a run's 3 as a refusal that changed nothing (`0 | 3) say` and
// `*:3) reason="N's legiond ways-back refused (exit 3)" proof=1`) and its 4 as a commit whose outcome
// the store could not say (`*:4)`), and read --outcome's 0, 1 and 4 as committed, did not commit and
// still unknown (`0) committed=$xid`, `says that it did not commit` and
// `4) reason="$reason, and $told ended with exit 4`). A changed number is a changed contract with the
// gate: change both together.
func TestTheExitCodesAreTheNumbersTheStagingGateReads(t *testing.T) {
	t.Parallel()
	for _, code := range []struct {
		name      string
		got, want int
	}{
		{"ExitDone", ExitDone, 0},
		{"ExitError", ExitError, 1},
		{"ExitUsage", ExitUsage, 2},
		{"ExitRefused", ExitRefused, 3},
		{"ExitOutcomeUnknown", ExitOutcomeUnknown, 4},
	} {
		if code.got != code.want {
			t.Errorf("%s = %d, want %d: the staging gate reads %d", code.name, code.got, code.want, code.want)
		}
	}
}

package daemon

import (
	"errors"
	"fmt"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// A start row finishes on a launch refused for a role or a model the deployment no longer defines
// only where that refusal is the whole answer and the claim failed for it (roleUnavailableEnds):
// running the row again cannot supply the role or model. The errors here have the shape the
// bring-back answers (the outbox's "start claim" wrapper over supervise's launchTries join of the
// spec's refusal, the stop of the process the launch replaces and the write of the claim's
// failure). A refusal beside an unconfirmed stop or an unwritten failure leaves the row to retry, as
// does a launch that failed for another reason (the control: an ordinary launch failure that spent
// the claim's budget), a claim that records another cause, and a claim that has not failed.
func TestAStartFinishesOnlyOnALoneRoleUnavailableRefusal(t *testing.T) {
	t.Parallel()
	const token = "legion-legion-legion-208-checker"
	refusal := &runtime.RoleUnavailable{Reason: "the deployment no longer defines the role checker"}
	brought := func(joined ...error) error {
		spec := fmt.Errorf("build the launch of %s: %w", token, refusal)
		return fmt.Errorf("start claim %s: %w", token, errors.Join(append([]error{spec}, joined...)...))
	}
	failedFor := func(cause supervise.FailureCause) supervise.Claim {
		return supervise.Claim{State: supervise.StateFailed, FailureCause: cause}
	}
	for _, tc := range []struct {
		name    string
		brought error
		held    supervise.Claim
		ends    bool
	}{
		{"the refusal alone", brought(), failedFor(supervise.CauseRoleUnavailable), true},
		{"the refusal beside an unconfirmed stop of the process the launch replaces",
			brought(errors.New("stop the previous process: the launcher did not answer")), failedFor(supervise.CauseRoleUnavailable), false},
		{"the refusal beside an unwritten failure of the claim",
			brought(errors.New("write the claim's failure: the store did not answer")), failedFor(supervise.CauseRoleUnavailable), false},
		{"the control: an ordinary launch failure that spent the budget",
			fmt.Errorf("start claim %s: %w", token, errors.New("spawn the checker: no node can run the pod")), failedFor(supervise.CauseLaunchRefused), false},
		{"the refusal while the claim records another cause", brought(), failedFor(supervise.CauseLaunchRefused), false},
		{"the refusal while the claim has not failed", brought(), supervise.Claim{State: supervise.StateQueued}, false},
		{"no error", nil, failedFor(supervise.CauseRoleUnavailable), false},
	} {
		if got := roleUnavailableEnds(tc.brought, tc.held); got != tc.ends {
			t.Errorf("%s: roleUnavailableEnds = %t, want %t (the row finishes only when true; otherwise it retries)", tc.name, got, tc.ends)
		}
	}
}

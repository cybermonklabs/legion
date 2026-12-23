package record

import (
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
)

// The testing move's head, wait and checks ride the phase-finished notice of a step of the type
// testing: the tester's notice of testing, and the notice of step of a role the issue's plan
// defines, whose step of that type the check states decide too. A notice of another kind, a plan
// role's notice of another phase, and the notice of a Legion role other than the tester's carry
// none of them.
func TestOnlyATestingStepsPhaseFinishedNoticeCarriesTheTestingMove(t *testing.T) {
	now := time.Now().UTC()
	for _, tc := range []struct {
		name    string
		notice  Notice
		refused bool
	}{
		{name: "the tester's phase-finished notice of testing", notice: Notice{Kind: "phase-finished", Role: claim.RoleTester, Phase: phase.Testing}},
		{name: "a plan role's phase-finished notice of step", notice: Notice{Kind: "phase-finished", Role: "checker", Phase: phase.Step}},
		{name: "a plan role's held notice of step", notice: Notice{Kind: "held", Role: "checker", Phase: phase.Step}, refused: true},
		{name: "a plan role's phase-finished notice of testing", notice: Notice{Kind: "phase-finished", Role: "checker", Phase: phase.Testing}, refused: true},
		{name: "the implementer's phase-finished notice of implementing", notice: Notice{Kind: "phase-finished", Role: claim.RoleImplementer, Phase: phase.Implementing},
			refused: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			notice := tc.notice
			notice.Head, notice.WaitsFor, notice.Waiting = "head", "checks", []string{"k1"}
			notice.Failing = []FailingCheck{{Check: "k2", State: "no", Reason: "fail"}}
			_, err := NewOutboxRow("LEGION-208", notice, now)
			if tc.refused != (err != nil) || err != nil && !strings.Contains(err.Error(), "carries the testing move's head, wait or checks") {
				t.Fatalf("the notice %+v with the testing move = %v, want refused for carrying the testing move: %t", notice, err, tc.refused)
			}
		})
	}
}

package workflow

import (
	"fmt"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func giveDesign(t *testing.T, apply func(string, intake.Fact) intake.Result, key string, generation uint64) {
	t.Helper()
	const summary = "Use the issue plan."
	result := apply(fmt.Sprintf("design-complete-%s-%d", key, generation), intake.DesignCompleted{
		Issue: key, Generation: generation,
		Start: record.WorkStart{
			At: stepClock, Generation: generation, Claim: claim.Token(treeRoleToken(t, key, claim.RoleArchitect)),
			Session: "session-architect", Summary: summary, Report: `{"summary":"Use the issue plan."}`,
		},
	})
	if result.Refusal != nil || result.Unspent || result.Duplicate {
		t.Fatalf("complete design of %s at generation %d = %+v, want it taken", key, generation, result)
	}
}

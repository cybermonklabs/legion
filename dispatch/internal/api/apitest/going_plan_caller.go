//go:build testhooks

package apitest

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/going/agentwire"
)

const PlannerWitness = "planner-witness"

func GoingClose(t *testing.T, issue string) agentwire.PlanChange {
	t.Helper()
	return agentwire.PlanChange{Tool: "dispatch_issue_update", Arguments: CommandJSON(t, map[string]string{"issue": issue, "status": "done"})}
}

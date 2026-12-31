//go:build testhooks

package apitest

import (
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/going/agentwire"
)

const (
	PlannerWitness = "planner-witness"
)

func GoingClose(t *testing.T, issue string) agentwire.PlanChange {
	t.Helper()
	return CommandCall(t, http.MethodPatch, "/api/v2/issues/"+issue, map[string]any{"status": "done"})
}

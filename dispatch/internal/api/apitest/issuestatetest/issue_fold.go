//go:build testhooks

package issuestatetest

import (
	"net/http"
	"testing"

	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest/testserver"
)

func NewFoldParentAtTesting(t *testing.T, rig *testserver.LegionStatusRig, session string) string {
	t.Helper()
	parent := rig.Issue(t, []string{"legion"}, "", "triage")
	rig.PublishRoles(t, parent, testserver.ArchitectOf(session))
	architect := rig.ProvenSession(t, session)
	apitest.RequireTaken(t, "the parent issue's architect sets Testing", architect.Send(t, http.MethodPatch,
		"/api/v1/issues/"+parent, map[string]any{"status": "testing"}), http.StatusOK)
	return parent
}

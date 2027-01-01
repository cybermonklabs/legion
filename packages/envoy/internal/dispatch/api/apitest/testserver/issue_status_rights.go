//go:build testhooks

package testserver

import (
	"net/http"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
)

func ChildStatusRig(t *testing.T) *LegionStatusRig {
	t.Helper()
	return ChildStatusRigOn(t, TestServerOptions{})
}

func ChildStatusRigOn(t *testing.T, serving TestServerOptions) *LegionStatusRig {
	t.Helper()
	serving.ParentStatusRuleProjects = []string{apitest.BrokerTestProject}
	return ProvenSessionsRigOn(t, serving)
}

func ProvenSessionsRigOn(t *testing.T, serving TestServerOptions) *LegionStatusRig {
	t.Helper()
	serving.Settle = time.Hour
	rig := NewLegionStatusRigOn(t, serving)
	apitest.RequireTaken(t, "bind the status controller without granting P0", rig.Credential(t, apitest.LegionDaemonToken).Send(t, http.MethodPut,
		apitest.ControllerAPIPath(apitest.BrokerTestProject), map[string]any{"session": nil, "status_session": apitest.ChildStatusController, "revision": 1}), http.StatusOK)
	apitest.RequireTaken(t, "require proven sessions", rig.AsPerson(t, http.MethodPatch,
		"/api/v2/projects/"+apitest.BrokerTestProject, map[string]any{"proven_sessions": true}), http.StatusOK)
	return rig
}

func SetChildStatusAsPerson(t *testing.T, rig *LegionStatusRig, key, status string) {
	t.Helper()
	apitest.RequireTaken(t, "person sets status to "+status, rig.AsPerson(t, http.MethodPatch, "/api/v2/issues/"+key, map[string]any{"status": status}), http.StatusOK)
}

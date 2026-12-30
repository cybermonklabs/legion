//go:build testhooks

package testserver

import (
	"net/http"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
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
	apitest.RequireTaken(t, "require proven sessions", rig.AsPerson(t, http.MethodPut,
		"/api/v1/projects/"+apitest.BrokerTestProject+"/proven-sessions", map[string]any{}), http.StatusOK)
	return rig
}

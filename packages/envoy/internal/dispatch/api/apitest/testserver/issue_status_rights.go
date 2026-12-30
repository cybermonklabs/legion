//go:build testhooks

package testserver

import (
	"net/http"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
)

func ProvenSessionsRigOn(t *testing.T, serving TestServerOptions) *LegionStatusRig {
	t.Helper()
	serving.Settle = time.Hour
	rig := NewLegionStatusRigOn(t, serving)
	requireProvenSessions(t, rig)
	return rig
}

// UseProvenSessionsRigOn runs use before shutting down the server on the seed store.
func UseProvenSessionsRigOn(t *testing.T, serving TestServerOptions, use func(*LegionStatusRig)) {
	t.Helper()
	serving.Settle = time.Hour
	UseLegionStatusRigOn(t, serving, func(rig *LegionStatusRig) {
		requireProvenSessions(t, rig)
		use(rig)
	})
}

func requireProvenSessions(t *testing.T, rig *LegionStatusRig) {
	t.Helper()
	apitest.RequireTaken(t, "bind the status controller without granting P0", rig.Credential(t, apitest.LegionDaemonToken).Send(t, http.MethodPut,
		apitest.ControllerAPIPath(apitest.BrokerTestProject), map[string]any{"session": nil, "status_session": apitest.ChildStatusController, "revision": 1}), http.StatusOK)
	apitest.RequireTaken(t, "require proven sessions", rig.AsPerson(t, http.MethodPut,
		"/api/v1/projects/"+apitest.BrokerTestProject+"/proven-sessions", map[string]any{}), http.StatusOK)
}

func SetChildStatusAsPerson(t *testing.T, rig *LegionStatusRig, key, status string) {
	t.Helper()
	apitest.RequireTaken(t, "person sets status to "+status, rig.AsPerson(t, http.MethodPatch, "/api/v1/issues/"+key, map[string]any{"status": status}), http.StatusOK)
}

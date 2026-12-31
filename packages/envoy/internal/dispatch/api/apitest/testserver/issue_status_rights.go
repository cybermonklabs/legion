//go:build testhooks

package testserver

import (
	"context"
	"net/http"
	"slices"
	"sync"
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

// StoppableProvenSessionsRigOn serves a managing-stop fixture database. A resumed
// rig issues fresh credentials for the same sessions without writing project setup again.
func StoppableProvenSessionsRigOn(t *testing.T, serving TestServerOptions, issuer *apitest.ServiceTokenIssuer, existing bool, issuesFiled int) (*LegionStatusRig, func()) {
	t.Helper()
	serving.Settle = time.Hour
	serving.LeavesOwedSettlements = true
	lifetime, cancel := context.WithCancel(t.Context())
	serving.seededPeople = existing
	t.Cleanup(cancel)
	serving.Lifetime = lifetime
	var cleanups []func()
	stop := sync.OnceFunc(func() {
		cancel()
		for _, cleanup := range slices.Backward(cleanups) {
			cleanup()
		}
	})
	t.Cleanup(stop)
	rig := legionStatusRigOn(t, serving, issuer, func(cleanup func()) { cleanups = append(cleanups, cleanup) }, existing)
	rig.made = issuesFiled
	if !existing {
		requireProvenSessions(t, rig)
	}
	return rig, stop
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

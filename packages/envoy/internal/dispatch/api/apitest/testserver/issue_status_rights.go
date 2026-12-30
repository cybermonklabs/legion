//go:build testhooks

package testserver

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/google/uuid"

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

type ChildStatusRoute struct {
	Name, Method, Version, Suffix string
	Cascade, Marked, State        bool
}

var ChildStatusRoutes = []ChildStatusRoute{
	{Name: "v1 patch", Method: http.MethodPatch, Version: "v1"},
	{Name: "v2 patch", Method: http.MethodPatch, Version: "v2"},
	{Name: "v1 cascade", Method: http.MethodPost, Version: "v1", Suffix: "/status-change", Cascade: true},
	{Name: "v2 cascade", Method: http.MethodPatch, Version: "v2", Cascade: true},
	{Name: "v1 marked write", Method: http.MethodPost, Version: "v1", Suffix: "/status-writes", Marked: true},
	{Name: "v2 marked write", Method: http.MethodPost, Version: "v2", Suffix: "/status-writes", Marked: true},
	{Name: "v2 state", Method: http.MethodPut, Version: "v2", Suffix: "/state", State: true},
	{Name: "v2 state cascade", Method: http.MethodPut, Version: "v2", Suffix: "/state", State: true, Cascade: true},
}

func (route ChildStatusRoute) Write(t *testing.T, rig *LegionStatusRig, as apitest.LegionCredential, key, status string, dryRun bool) *httptest.ResponseRecorder {
	t.Helper()
	body := map[string]any{"status": status}
	if route.State {
		body = map[string]any{"state": status}
	}
	if route.Cascade {
		body["include_children"] = true
		if dryRun {
			body["dry_run"] = true
		}
	}
	if route.Marked {
		body["expected_sequence"] = apitest.IssueLastSeq(t, rig.Database, key)
		body["write_id"] = uuid.NewString()
	}
	return as.Send(t, route.Method, "/api/"+route.Version+"/issues/"+key+route.Suffix, body)
}

func SetChildStatusAsPerson(t *testing.T, rig *LegionStatusRig, key, status string) {
	t.Helper()
	apitest.RequireTaken(t, "person sets status to "+status, rig.AsPerson(t, http.MethodPatch, "/api/v1/issues/"+key, map[string]any{"status": status}), http.StatusOK)
}

//go:build testhooks

package testserver

import (
	"net/http"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

func ReadRule7(t *testing.T, rig TaskWorkflowRig, issue string) apitest.Rule7Snapshot {
	t.Helper()
	return readRule7As(t, rig, issue, "alice")
}

func readRule7As(t *testing.T, rig TaskWorkflowRig, issue, caller string) apitest.Rule7Snapshot {
	t.Helper()
	path := "/api/v2/issues/" + issue + "/workflow"
	return apitest.DecodeBody[apitest.Rule7Snapshot](t, apitest.WantStatus(t, "read "+path, apitest.DispatchRequest(t, rig.Handler,
		http.MethodGet, path, nil, caller), http.StatusOK))
}

func WriteRule7Issue(t *testing.T, rig TaskWorkflowRig, issue string, body map[string]any) {
	t.Helper()
	apitest.WantStatus(t, "update "+issue, apitest.DispatchRequest(t, rig.Handler, http.MethodPatch, "/api/v2/issues/"+issue, body, "alice"), http.StatusOK)
}

func NewRule7Issue(t *testing.T, rig TaskWorkflowRig, title string) string {
	t.Helper()
	return apitest.DecodeBody[model.Issue](t, apitest.WantStatus(t, "create "+title, apitest.DispatchRequest(t, rig.Handler, http.MethodPost,
		"/api/v2/issues", map[string]any{"project": core.LegionProjectOfForTest(rig.Issue.Key), "title": title, "force": true}, "alice"), http.StatusCreated)).Key
}

//go:build testhooks

package apitest

import (
	"net/http"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

type IssueMapFixture struct {
	Handler  http.Handler
	Database *store.Store
	Keys     map[string]string
}

func (f IssueMapFixture) Create(t *testing.T, name, parent, status string) string {
	t.Helper()
	body := map[string]any{"project": "MAP", "title": name, "force": true}
	if parent != "" {
		body["parent"] = f.Keys[parent]
	}
	response := DispatchRequest(t, f.Handler, http.MethodPost, "/api/v1/issues", body, "alice")
	if response.Code != http.StatusCreated {
		t.Fatalf("create %s: %d %s", name, response.Code, response.Body.String())
	}
	key := DecodeBody[model.Issue](t, response).Key
	f.Keys[name] = key
	if status != "" {
		f.Patch(t, name, map[string]any{"status": status})
	}
	return key
}

func (f IssueMapFixture) Patch(t *testing.T, name string, body map[string]any) {
	t.Helper()
	response := DispatchRequest(t, f.Handler, http.MethodPatch, "/api/v1/issues/"+f.Keys[name], body, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("patch %s: %d %s", name, response.Code, response.Body.String())
	}
}

func (f IssueMapFixture) WaitOn(t *testing.T, name, target string) {
	t.Helper()
	f.Patch(t, name, map[string]any{"blocked_by": []string{f.Keys[target]}})
}

//go:build testhooks

package testserver

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

type RuleRig struct {
	Handler  http.Handler
	Database *store.Store
	Deps     core.Deps
}

func NewRuleRig(t *testing.T, on bool) RuleRig {
	t.Helper()
	options := TestServerOptions{DocumentClock: clocktest.Held()}
	if on {
		options.ParentStatusRuleProjects = []string{apitest.RuleProject}
	}
	handler, database, deps := NewTestServer(t, options)
	apitest.CreateTestProject(t, handler, apitest.RuleProject)
	return RuleRig{Handler: handler, Database: database, Deps: deps}
}

func (rig RuleRig) File(t *testing.T, title, status, parent string) string {
	t.Helper()
	return rig.FileIn(t, apitest.RuleProject, title, status, parent)
}

func (rig RuleRig) Send(t *testing.T, write apitest.RuleWrite) *httptest.ResponseRecorder {
	t.Helper()
	return apitest.DispatchRequest(t, rig.Handler, write.Method, write.Path, write.Body, "alice")
}

func (rig RuleRig) Issue(t *testing.T, key string) (string, *string) {
	t.Helper()
	var status string
	var parent *string
	if err := rig.Database.Pool.QueryRow(context.Background(), `select status, parent_key from issues where key = $1`, key).Scan(&status, &parent); err != nil {
		t.Fatalf("read %s: %v", key, err)
	}
	return status, parent
}

func (rig RuleRig) FileIn(t *testing.T, project, title, status, parent string) string {
	t.Helper()
	body := map[string]any{"project": project, "title": title, "force": true}
	if parent != "" {
		body["parent"] = parent
	}
	created := rig.Send(t, apitest.RuleWrite{Method: http.MethodPost, Path: "/api/v2/issues", Body: body})
	if created.Code != http.StatusCreated {
		t.Fatalf("file %q in %s: status=%d body=%s", title, project, created.Code, created.Body.String())
	}
	key := apitest.DecodeBody[model.Issue](t, created).Key
	if status != model.IssueStatusTriage {
		apitest.SetIssueStatus(t, rig.Handler, key, status)
	}
	return key
}

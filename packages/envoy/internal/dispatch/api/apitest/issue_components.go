//go:build testhooks

package apitest

import (
	"net/http"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

func ComponentTreeFiles() map[string]string {
	return map[string]string{
		"legion.md":    "---\ntitle: Legion\n---\nThe swarm.\n",
		"daemon.md":    "---\ntitle: Daemon\nparent: legion\ndepends_on: {envoy: build}\npaths: [packages/daemon]\n---\nThe daemon.\n",
		"workspace.md": "---\ntitle: Workspace\nparent: daemon\n---\nIssue workspaces.\n",
		"envoy.md":     "---\ntitle: Envoy\nparent: legion\n---\nRouting.\n",
		"listener.md":  "---\ntitle: Listener\nparent: envoy\n---\nThe listener.\n",
		"server.md":    "---\ntitle: Server\nparent: envoy\n---\nThe server.\n",
		"github.md":    "---\ntitle: GitHub\nexternal: true\n---\nGitHub.\n",
	}
}

func CreateComponentIssue(t *testing.T, handler http.Handler, title string, parent *string, components any) model.Issue {
	t.Helper()
	body := map[string]any{"project": "CORE", "title": title, "force": true}
	if parent != nil {
		body["parent"] = *parent
	}
	if components != nil {
		body["components"] = components
	}
	response := DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", body, "alice")
	if response.Code != http.StatusCreated {
		t.Fatalf("create issue %q: status=%d body=%s", title, response.Code, response.Body.String())
	}
	return DecodeBody[model.Issue](t, response)
}

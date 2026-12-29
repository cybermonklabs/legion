//go:build testhooks

package main

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
)

type hookOperation struct{ method, path string }

func documentedHooks(t *testing.T) []hookOperation {
	t.Helper()
	files, err := api.RenderOpenAPI()
	if err != nil {
		t.Fatalf("render the OpenAPI documents: %v", err)
	}
	at := slices.IndexFunc(files, func(file api.OpenAPIFile) bool { return file.Path == api.OpenAPITestHooksDocumentPath })
	if at < 0 {
		t.Fatalf("RenderOpenAPI answers no %s", api.OpenAPITestHooksDocumentPath)
	}
	var document struct {
		Paths map[string]map[string]json.RawMessage `json:"paths"`
	}
	if err := json.Unmarshal(files[at].Bytes, &document); err != nil {
		t.Fatalf("decode %s: %v", files[at].Path, err)
	}
	var hooks []hookOperation
	for path, item := range document.Paths {
		for method := range item {
			switch method {
			case "get", "put", "post", "delete", "patch":
				hooks = append(hooks, hookOperation{strings.ToUpper(method), path})
			}
		}
	}
	if len(hooks) == 0 {
		t.Fatalf("%s documents no operation", files[at].Path)
	}
	return hooks
}

func TestTheProductionServerServesNoHook(t *testing.T) {
	t.Parallel()
	process := startProductionServer(t, nil)
	process.createProject(t, "HOOK", "Hook probe")
	issueKey, artifactID := process.createIssueIn(t, "HOOK", "Hook seed issue", "# Seed\n\nHook probe document.\n")
	placed := strings.NewReplacer("{id}", artifactID, "{key}", issueKey, "{session_id}", "11111111-1111-4111-8111-111111111111", "{point}", "after-commit")
	client := openAPILiveClient(t, "127.0.0.1")
	hooks := documentedHooks(t)
	for _, hook := range hooks {
		path, want := placed.Replace(hook.path), "NOT_FOUND"
		if strings.ContainsAny(path, "{}") {
			t.Errorf("no value for a parameter of %s", hook.path)
			continue
		}
		if strings.HasPrefix(path, "/api/v2/") {
			want = "NO_ROUTE"
		}
		answer := readOpenAPILive(t, client, hook.method, process.url(path), "", asUser(dispatchTestLogin), "{}")
		if answer.status != http.StatusNotFound || errorCodeOf(string(answer.body)) != want {
			t.Errorf("%s %s answered %d %s, want 404 %s, the answer of a path no route serves", hook.method, path, answer.status, answer.body, want)
		}
	}
	for _, root := range []string{"/api/v1", "/api/v2"} {
		index := openAPILiveJSON[struct {
			Total         int
			Routes, Items []struct{ Method, Path string }
		}](t, readOpenAPILive(t, client, http.MethodGet, process.url(root), "", asUser(dispatchTestLogin), ""))
		listed := map[hookOperation]bool{}
		for _, route := range slices.Concat(index.Routes, index.Items) {
			listed[hookOperation{route.Method, route.Path}] = true
		}
		if len(index.Items) != index.Total || !listed[hookOperation{http.MethodGet, root + "/issues/{key}"}] {
			t.Errorf("GET %s lists %d routes, want all of its routes, that of an issue among them", root, len(listed))
		}
		for _, hook := range hooks {
			if listed[hook] {
				t.Errorf("GET %s lists the test hook %s %s", root, hook.method, hook.path)
			}
		}
	}
}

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
	for _, hook := range documentedHooks(t) {
		path, want := placed.Replace(hook.path), "NOT_FOUND"
		if strings.ContainsAny(path, "{}") {
			t.Errorf("no value for a parameter of %s", hook.path)
			continue
		}
		if strings.HasPrefix(path, "/api/v2/") {
			want = "NO_ROUTE"
		}
		if answer := process.send(t, hook.method, path, "{}", asUser(dispatchTestLogin)); answer.status != http.StatusNotFound || answer.code() != want {
			t.Errorf("%s %s answered %s, want 404 %s, the answer of a path no route serves", hook.method, path, answer, want)
		}
	}
}

func TestTheProductionServerNamesNoHookPath(t *testing.T) {
	t.Parallel()
	hooks := documentedHooks(t)
	for _, command := range [][]string{{"mounted-paths"}, {"routes", "--version", "1"}, {"routes", "--version", "2"}} {
		code, out, errOut := runProductionBuild(t, nil, command...)
		if code != 0 || !strings.Contains(out, "/issues/{key}") {
			t.Errorf("%q ended with %d and names no issue route:\n%s%s", command, code, out, errOut)
		}
		for _, hook := range hooks {
			if strings.Contains(out, hook.path) {
				t.Errorf("%q names the test hook %s %s", command, hook.method, hook.path)
			}
		}
	}
}

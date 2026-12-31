//go:build testhooks

package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cmdtest"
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
	placed := strings.NewReplacer("{kind}", "message", "{id}", artifactID, "{key}", issueKey, "{session_id}", "11111111-1111-4111-8111-111111111111", "{point}", "after-commit")
	client := openAPILiveClient(t, "127.0.0.1")
	hooks := documentedHooks(t)
	for _, hook := range hooks {
		path, status, want := placed.Replace(hook.path), http.StatusGone, "API_V1_ENDED"
		if strings.ContainsAny(path, "{}") {
			t.Errorf("no value for a parameter of %s", hook.path)
			continue
		}
		if strings.HasPrefix(path, "/api/v2/") {
			status, want = http.StatusNotFound, "NO_ROUTE"
		}
		answer := readOpenAPILive(t, client, hook.method, process.url(path), "", asUser(dispatchTestLogin), "{}")
		if answer.status != status || errorCodeOf(string(answer.body)) != want {
			t.Errorf("%s %s answered %d %s, want %d %s, the answer of a path no route serves", hook.method, path, answer.status, answer.body, status, want)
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

// The production build mounts no declared hook, so a hook route file that lost its tag changes no
// answer of the server, and one on the approve list keeps it from starting. The path that the file
// declares shows in the binary either way. A pause of the compaction and a fault of the room bus have
// no path of their own, so a text that each writes stands for its code.
func TestTheProductionBinaryHoldsNoHookPath(t *testing.T) {
	t.Parallel()
	var paths []string
	for _, hook := range documentedHooks(t) {
		// The server makes a hook's /api/v2 path out of its /api/v1 path, so no binary holds it.
		if strings.HasPrefix(hook.path, "/api/v1/") {
			paths = append(paths, hook.path)
		}
	}
	if len(paths) == 0 {
		t.Fatal("no documented hook has a path under /api/v1")
	}
	texts := append(paths, "dispatch: test hook", "roombus: a fault", ", which its opening did not lock")
	for _, build := range []struct {
		name  string
		tags  []string
		holds bool
	}{
		{"production build", nil, false},
		{"dispatchd-test", []string{serverTag}, true},
	} {
		binary, err := os.ReadFile(cmdtest.Build(t, "envoy-dispatch", build.tags...))
		if err != nil {
			t.Fatal(err)
		}
		for _, text := range texts {
			if holds := bytes.Contains(binary, []byte(text)); holds != build.holds {
				t.Errorf("the binary of the %s holds %q of a test hook: %t, want %t", build.name, text, holds, build.holds)
			}
		}
	}
}

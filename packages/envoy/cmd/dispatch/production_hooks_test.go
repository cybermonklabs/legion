//go:build testhooks

package main

import (
	"encoding/json"
	"io"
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

func answerWithoutRedirect(t *testing.T, process *dispatchProcess, method, path string) httpAnswer {
	t.Helper()
	request, err := http.NewRequestWithContext(t.Context(), method, process.url(path), strings.NewReader("{}"))
	if err != nil {
		t.Fatal(err)
	}
	request.Header = asUser(dispatchTestLogin)
	request.Header.Set("Content-Type", "application/json")
	client := &http.Client{
		Transport:     dispatchTestClient.Transport,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	response, err := client.Do(request)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatalf("read the answer of %s %s: %v", method, path, err)
	}
	return httpAnswer{status: response.StatusCode, header: response.Header, body: body}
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
		if answer := answerWithoutRedirect(t, process, hook.method, path); answer.status != http.StatusNotFound || answer.code() != want {
			t.Errorf("%s %s answered %s, want 404 %s, the answer of a path no route serves", hook.method, path, answer, want)
		}
	}
}

func TestTheProductionServerNamesNoHookPath(t *testing.T) {
	t.Parallel()
	hooks := documentedHooks(t)
	for _, command := range [][]string{{"routes", "--version", "1"}, {"routes", "--version", "2"}} {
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

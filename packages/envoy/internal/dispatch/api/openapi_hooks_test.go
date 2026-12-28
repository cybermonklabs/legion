//go:build testhooks

package api

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

const openAPIHookDocuments = 1

type openAPIHooksForTest struct {
	described map[string]bool
	unmarked  []string
	codes     map[string]any
}

var parsedOpenAPIHooks = sync.OnceValues(func() (openAPIHooksForTest, error) {
	files, err := renderedOpenAPI()
	if err != nil {
		return openAPIHooksForTest{}, fmt.Errorf("RenderOpenAPI: %w", err)
	}
	for _, file := range files {
		if file.Path != OpenAPITestHooksDocumentPath {
			continue
		}
		var document openAPIDocumentForTest
		if err := json.Unmarshal(file.Bytes, &document); err != nil {
			return openAPIHooksForTest{}, fmt.Errorf("read the emitted %s: %w", file.Path, err)
		}
		hooks := openAPIHooksForTest{described: map[string]bool{}, codes: document.Components.RefusalCodes}
		for pattern, item := range document.Paths {
			for method, operation := range item {
				name := strings.ToUpper(method) + " " + pattern
				hooks.described[name] = true
				if !operation.TestHook {
					hooks.unmarked = append(hooks.unmarked, name)
				}
			}
		}
		return hooks, nil
	}
	return openAPIHooksForTest{}, fmt.Errorf("RenderOpenAPI rendered no %s", OpenAPITestHooksDocumentPath)
})

func readOpenAPIHooks(t *testing.T) openAPIHooksForTest {
	t.Helper()
	hooks, err := parsedOpenAPIHooks()
	if err != nil {
		t.Fatal(err)
	}
	return hooks
}

func openAPIHookRoutes(version apiVersion, routes []apiRoute) map[string]bool {
	hooks := map[string]bool{}
	for _, route := range servedAt(version, routes) {
		hooks[route.Method+" "+route.Pattern] = true
	}
	return hooks
}

// A test hook is a route no deployment serves, so the test hooks' own document describes it and
// marks each of its operations x-test-hook. A hook that lost its mark would read as an ordinary
// route. The hooks' document describes each hook the table mounts with Deps.TestHooks.Enabled
// and not without, and nothing else: each version's hooks of baseHookRoutes, /api/v2's at
// /api/v2/_test/.... TestThePublicDocumentsHoldNoTestHook checks the two public documents.
func TestOpenAPIDocumentMarksEveryTestHookAndNothingElse(t *testing.T) {
	t.Parallel()
	document := readOpenAPIHooks(t)
	for _, name := range document.unmarked {
		t.Errorf("%s describes %s and its operation carries no x-test-hook", OpenAPITestHooksDocumentPath, name)
	}
	routes := openAPIHookDocumentRoutes((&server{deps: Deps{TestHooks: TestHooks{Enabled: true}}}).routes())
	hooks := map[string]bool{}
	eachOpenAPIVersion(t, func(t *testing.T, version apiVersion) {
		mounted := openAPIHookRoutes(version, routes)
		requireRouteNames(t, "the test hooks the table mounts with Deps.TestHooks.Enabled and not without", mounted, testHookNamesAt(version))
		for name := range mounted {
			hooks[name] = true
			if !document.described[name] {
				t.Errorf("%s is a test hook and %s describes no operation for it", name, OpenAPITestHooksDocumentPath)
			}
		}
	})
	for _, name := range slices.Sorted(maps.Keys(document.described)) {
		if !hooks[name] {
			t.Errorf("%s describes %s, which is no test hook", OpenAPITestHooksDocumentPath, name)
		}
	}
}

// The test hooks' document, which dispatchd-test renders, holds each of the 74 hook routes
// (baseHookRoutes), each of the 37 hooks at its /api/v1 path and at its /api/v2/_test path, named
// one by one, so a document that loses a hook and gains another fails naming both where a count of
// its operations would pass. Its components.x-refusal-codes lists each code only a test hook
// answers (apicode.HookCodes) by its /api/v2 name at its status, and no other code.
func TestTheHooksDocumentHoldsEveryHook(t *testing.T) {
	t.Parallel()
	if len(baseHookRoutes) != 74 {
		t.Fatalf("baseHookRoutes holds %d hook routes, want 74", len(baseHookRoutes))
	}
	document := readOpenAPIHooks(t)
	requireRouteNames(t, "the operations of "+OpenAPITestHooksDocumentPath, document.described, baseHookRoutes)

	want := map[string]any{}
	for _, code := range apicode.HookCodes() {
		status := any(float64(code.Status()))
		if code.StatusFromCall() {
			status = "*"
		}
		want[code.Name()] = status
	}
	if len(want) == 0 {
		t.Fatal("apicode.HookCodes declares no code, so the code list was held to nothing")
	}
	got := document.codes
	for _, name := range slices.Sorted(maps.Keys(want)) {
		if listed, named := got[name]; !named || listed != want[name] {
			t.Errorf("%s's components.x-refusal-codes gives %s %v, want %v", OpenAPITestHooksDocumentPath, name, listed, want[name])
		}
	}
	for _, name := range slices.Sorted(maps.Keys(got)) {
		if _, hook := want[name]; !hook {
			t.Errorf("%s's components.x-refusal-codes names %s, which is no code of apicode.HookCodes", OpenAPITestHooksDocumentPath, name)
		}
	}
}

// The committed artifacts are what the clients' types are rendered from, so a tree whose document
// has moved on fails `go test` as well as `envoy-dispatch openapi --check`: nobody has to remember
// to run the command. Each document the testhooks build renders, the two public ones and the test
// hooks' own, is held to its committed entries.
func TestTheCommittedOpenAPIDocumentIsWhatTheEmitterWrites(t *testing.T) {
	t.Parallel()
	files, err := renderedOpenAPI()
	if err != nil {
		t.Fatalf("RenderOpenAPI: %v", err)
	}
	if want := len(openAPIVersions) + openAPIHookDocuments; len(files) != want {
		t.Fatalf("RenderOpenAPI rendered %d documents, want %d", len(files), want)
	}
	for _, file := range files {
		t.Run(filepath.Base(file.Path), func(t *testing.T) {
			if !bytes.Equal(committedOpenAPIAt(t, file.Path), file.Bytes) {
				t.Fatalf("%s is stale: run `go run -tags testhooks ./cmd/dispatch openapi` in packages/envoy and commit the result", file.Path)
			}
		})
	}
}

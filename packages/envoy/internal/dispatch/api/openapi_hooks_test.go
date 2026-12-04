//go:build testhooks

package api

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

// openAPIHookDocuments is how many test hooks' documents RenderOpenAPI renders in this build: the
// one the testhooks build renders after the two public ones (renderOpenAPIHooks).
const openAPIHookDocuments = 1

type openAPIHooksForTest struct {
	described map[string]bool
	unmarked  []string
	codes     map[string]any
}

// parsedOpenAPIHooks reads back the hook operations, their marks and the refusal codes once.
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

// openAPIHookRoutes names the routes of version in the test hooks' document.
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
	routes := openAPIHookDocumentRoutes((&server{}).routes(), (&server{deps: Deps{TestHooks: TestHooks{Enabled: true}}}).routes())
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

// The test hooks' document, which dispatchd-test renders, holds each of the 34 hook routes
// (baseHookRoutes), each of the base's 16 hooks and of the test reset hook at its /api/v1 path and
// at its /api/v2/_test path, named one by one, so a document that loses a hook and gains another
// fails naming both where a count of its operations would pass. Its components.x-refusal-codes
// lists each code only a test hook answers (apicode.HookCodes) by its /api/v2 name at its status,
// and no other code.
func TestTheHooksDocumentHoldsEveryHook(t *testing.T) {
	t.Parallel()
	if len(baseHookRoutes) != 34 {
		t.Fatalf("baseHookRoutes holds %d hook routes, want 34: the base's 32 and the test reset hook's 2", len(baseHookRoutes))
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

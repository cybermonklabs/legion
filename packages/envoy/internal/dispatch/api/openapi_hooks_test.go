//go:build testhooks

package api

import (
	"encoding/json"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

// openAPIHookDocuments is how many test hooks' documents RenderOpenAPI renders in this build: the
// one the testhooks build renders after the two public ones (renderOpenAPIHooks).
const openAPIHookDocuments = 1

// readOpenAPIHooks renders the documents and reads back the test hooks' own, as these tests assert
// on it.
func readOpenAPIHooks(t *testing.T) openAPIDocumentForTest {
	t.Helper()
	var document openAPIDocumentForTest
	if err := json.Unmarshal(renderOpenAPIAt(t, OpenAPITestHooksDocumentPath), &document); err != nil {
		t.Fatalf("read the emitted %s: %v", OpenAPITestHooksDocumentPath, err)
	}
	return document
}

// A test hook is a route no deployment serves, so the test hooks' own document describes it and
// marks each of its operations x-test-hook, and no public document describes it: a client
// generated from the hooks' document can tell each of its operations for a hook, and a hook that
// lost its mark would read as an ordinary route. So every operation of the hooks' document is
// marked and no operation of a public document is, and the hooks' document describes each hook
// the table mounts with Deps.TestHooks.Enabled and not without, and nothing else: each version's
// hooks of baseHookRoutes, /api/v2's at /api/v2/_test/....
func TestOpenAPIDocumentMarksEveryTestHookAndNothingElse(t *testing.T) {
	t.Parallel()
	described := map[string]bool{}
	for pattern, item := range readOpenAPIHooks(t).Paths {
		for method, operation := range item {
			name := strings.ToUpper(method) + " " + pattern
			described[name] = true
			if !operation.TestHook {
				t.Errorf("%s describes %s and its operation carries no x-test-hook", OpenAPITestHooksDocumentPath, name)
			}
		}
	}
	hooks := map[string]bool{}
	eachOpenAPIVersion(t, func(t *testing.T, version apiVersion) {
		_, document := readOpenAPI(t, version)
		for pattern, item := range document.Paths {
			for method, operation := range item {
				if operation.TestHook {
					t.Errorf("%s %s carries x-test-hook in %s, a public document",
						strings.ToUpper(method), pattern, openAPIDocumentPathOf(version))
				}
			}
		}
		mounted := openAPIHookRoutes(version)
		requireRouteNames(t, "the test hooks the table mounts with Deps.TestHooks.Enabled and not without", mounted, testHookNamesAt(version))
		for name := range mounted {
			hooks[name] = true
			if !described[name] {
				t.Errorf("%s is a test hook and %s describes no operation for it", name, OpenAPITestHooksDocumentPath)
			}
		}
	})
	for _, name := range slices.Sorted(maps.Keys(described)) {
		if !hooks[name] {
			t.Errorf("%s describes %s, which is no test hook", OpenAPITestHooksDocumentPath, name)
		}
	}
}

// R2 h of INFRA-7385: the test hooks' document, which dispatchd-test renders, holds each of the
// base's 32 hook routes (baseHookRoutes), each of its 16 hooks at its /api/v1 path and at its
// /api/v2/_test path, named one by one, so a document that loses a hook and gains another fails
// naming both where a count of its operations would pass. Its components.x-refusal-codes lists
// each code only a test hook answers (apicode.HookCodes) by its /api/v2 name at its status, and
// no other code.
func TestTheHooksDocumentHoldsEveryHook(t *testing.T) {
	t.Parallel()
	if len(baseHookRoutes) != 32 {
		t.Fatalf("baseHookRoutes holds %d hook routes, want the base's 32", len(baseHookRoutes))
	}
	document := readOpenAPIHooks(t)
	described := map[string]bool{}
	for pattern, item := range document.Paths {
		for method := range item {
			described[strings.ToUpper(method)+" "+pattern] = true
		}
	}
	requireRouteNames(t, "the operations of "+OpenAPITestHooksDocumentPath, described, baseHookRoutes)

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
	got := document.Components.RefusalCodes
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

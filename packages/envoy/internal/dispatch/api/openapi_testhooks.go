//go:build testhooks

package api

import (
	"fmt"
	"slices"
	"sort"
	"strings"

	"github.com/swaggest/openapi-go/openapi31"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

// openAPIHookRefusalLayer is what the /api/v2 document's description said of the test hooks among
// the layers whose refusal codes no operation lists (beside the router's guards and a server built
// with no store). The public documents hold no hook, so these words left them for the hooks' own
// document's description (openAPIHooksInfo).
const openAPIHookRefusalLayer = "the test hooks (SLOW_WRITE_CUT_OFF)"

// renderOpenAPIHooks renders the test hooks' own document, committed at
// OpenAPITestHooksDocumentPath, which RenderOpenAPI answers after the two public ones: each hook at
// its /api/v1 path and at its /api/v2/_test path (openAPIHookDocumentRoutes), each operation
// marked x-test-hook (markTestHook), the schemas they reference, and the codes only a hook answers
// (apicode.HookCodes) as its components.x-refusal-codes. It reads every answer as the /api/v2
// document does, closed where a Go struct writes it (closeObject): the document is new, so no
// client holds an older reading of it, and a hook answers at /api/v1 what it answers at
// /api/v2/_test.
func renderOpenAPIHooks() ([]OpenAPIFile, error) {
	emitter, spec, err := emitOpenAPIDocument(apiV2, openAPIHookDocumentRoutes(), openAPIHooksInfo(),
		apicode.HookCodes(), markTestHook)
	if err != nil {
		return nil, fmt.Errorf("emit the test hooks' OpenAPI document: %w", err)
	}
	if len(emitter.failures) > 0 {
		failures := slices.Clone(emitter.failures)
		sort.Strings(failures)
		return nil, fmt.Errorf("emit the test hooks' OpenAPI document:\n\t%s", strings.Join(slices.Compact(failures), "\n\t"))
	}
	rendered, err := encodeOpenAPI(spec)
	if err != nil {
		return nil, fmt.Errorf("write the test hooks' document: %w", err)
	}
	return []OpenAPIFile{{Path: OpenAPITestHooksDocumentPath, Bytes: rendered}}, nil
}

// openAPIHooksInfo is what the test hooks' document says of itself: its title, its version and
// how it is made, and the words on the test hooks' codes the /api/v2 document no longer holds
// (openAPIHookRefusalLayer).
func openAPIHooksInfo() openapi31.Info {
	info := openapi31.Info{Title: "Dispatch HTTP API: test hooks"}
	info.WithVersion("test-hooks")
	info.WithDescription(
		"Generated from the route declarations of Dispatch's test hooks (one file per hook in " +
			"internal/dispatch/api, each under the build tag testhooks) and the Go types each names, by " +
			"`dispatchd-test openapi` (`go run -tags testhooks ./cmd/dispatch openapi`). Edit those, never " +
			"this document: it is committed so the end-to-end client's types can be rendered from it, and " +
			"`go run -tags testhooks ./cmd/dispatch openapi --check` refuses a tree where it is stale. " +
			"dispatchd-test, the build with the tag testhooks, serves each hook at its /api/v1 path and at " +
			"its /api/v2/_test path, and no deployment serves any: the production build mounts none, and " +
			"the public documents (dispatch-openapi.json, dispatch-openapi-v2.json) describe none. Every " +
			"operation is marked x-test-hook and lists no x-refusal-codes. components.x-refusal-codes lists " +
			"every code only a test hook answers, once, with its status; the operations of the /api/v2 " +
			"document leave out the codes of " + openAPIHookRefusalLayer + ", which a keyed write the " +
			"slow-write hook delays answers when its context ends during the delay. Every object a Go " +
			"struct answers declares each member it can hold and, unless its type writes its own JSON, " +
			"no other.")
	return info
}

// openAPIHookDocumentRoutes are the routes the test hooks' document describes: every route a
// server with Deps.TestHooks.Enabled mounts and a server with the hooks off does not, which is
// each test hook at its /api/v1 path and at its /api/v2/_test path (testHookRoutes), in the
// table's order. They are read as the difference between the two tables rather than listed, so a
// hook added to routes() is described without this file being touched.
func openAPIHookDocumentRoutes() []apiRoute {
	public := map[string]bool{}
	for _, route := range (&server{}).routes() {
		public[route.Method+" "+route.Pattern] = true
	}
	return slices.DeleteFunc((&server{deps: Deps{TestHooks: TestHooks{Enabled: true}}}).routes(), func(route apiRoute) bool {
		return public[route.Method+" "+route.Pattern]
	})
}

// openAPIHookRoutes names each route of version the test hooks' document describes
// (openAPIHookDocumentRoutes): the hooks that version serves.
func openAPIHookRoutes(version apiVersion) map[string]bool {
	hooks := map[string]bool{}
	for _, route := range servedAt(version, openAPIHookDocumentRoutes()) {
		hooks[route.Method+" "+route.Pattern] = true
	}
	return hooks
}

// markTestHook marks a hook's operation x-test-hook, so a reader of the hooks' document, or of a
// client rendered from it, can tell each of its operations for a hook.
func markTestHook(operation *openapi31.Operation) {
	operation.WithMapOfAnythingItem("x-test-hook", true)
}

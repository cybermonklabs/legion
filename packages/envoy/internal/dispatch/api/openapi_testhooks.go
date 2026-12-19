//go:build testhooks

package api

import (
	"fmt"
	"slices"
	"sync"

	"github.com/swaggest/openapi-go/openapi31"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

// openAPIHookRefusalLayer is the words the hooks' document's description (openAPIHooksInfo) uses
// for the layer whose refusal code (SLOW_WRITE_CUT_OFF) no public operation lists.
const openAPIHookRefusalLayer = "the test hooks (SLOW_WRITE_CUT_OFF)"

// renderOpenAPIHooks renders the test hooks' own document at OpenAPITestHooksDocumentPath,
// whose entries are committed and which RenderOpenAPI answers after the two public ones:
// each hook at its /api/v1 path and at its /api/v2/_test path (openAPIHookDocumentRoutes), each operation
// marked x-test-hook (markTestHook), the schemas they reference, and the codes only a hook answers
// (apicode.HookCodes) as its components.x-refusal-codes. It reads every answer as the /api/v2
// document does, closed where a Go struct writes it (closeObject): the document is new, so no
// client holds an older reading of it, and a hook answers at /api/v1 what it answers at
// /api/v2/_test.
func renderOpenAPIHooks() ([]OpenAPIFile, error) {
	routes := openAPIHookDocumentRoutes((&server{}).routes(), (&server{deps: Deps{TestHooks: TestHooks{Enabled: true}}}).routes())
	emitter, spec, err := emitOpenAPIDocument(apiV2, routes, openAPIHooksInfo(), apicode.HookCodes(), markTestHook)
	if err != nil {
		return nil, fmt.Errorf("emit the test hooks' OpenAPI document: %w", err)
	}
	if len(emitter.failures) > 0 {
		return nil, fmt.Errorf("emit the test hooks' OpenAPI document:\n\t%s", joinOpenAPIFailures(emitter.failures))
	}
	rendered, err := encodeOpenAPI(spec)
	if err != nil {
		return nil, fmt.Errorf("write the test hooks' document: %w", err)
	}
	return []OpenAPIFile{{Path: OpenAPITestHooksDocumentPath, Bytes: rendered}}, nil
}

// openAPIHooksInfo is what the test hooks' document says of itself: its title, its version, how it
// is made, and the layer whose refusal code no public operation lists (openAPIHookRefusalLayer).
func openAPIHooksInfo() openapi31.Info {
	info := openapi31.Info{Title: "Dispatch HTTP API: test hooks"}
	info.WithVersion("test-hooks")
	info.WithDescription(
		"Generated from the route declarations of Dispatch's test hooks (one file per hook in " +
			"internal/dispatch/api, each under the build tag testhooks) and the Go types each names, by " +
			"`dispatchd-test openapi` (`go run -tags testhooks ./cmd/dispatch openapi`). Edit those, never " +
			"this document: the committed entries are assembled into this ignored document so the " +
			"end-to-end client's types can be rendered from it, and " +
			"`go run -tags testhooks ./cmd/dispatch openapi --check` refuses a tree where the entries are stale. " +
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

// routeKeys is the method and pattern of each route, as a set.
func routeKeys(routes []apiRoute) map[string]bool {
	keys := make(map[string]bool, len(routes))
	for _, route := range routes {
		keys[route.Method+" "+route.Pattern] = true
	}
	return keys
}

// hooksOffRouteKeys is routeKeys of a server with the hooks off, built once for the process:
// every server's register reads it (servedOpenAPIRoutes), and the table does not change.
var hooksOffRouteKeys = sync.OnceValue(func() map[string]bool { return routeKeys((&server{}).routes()) })

// openAPIHookDocumentRoutes are the routes the test hooks' document describes: every route a
// server with Deps.TestHooks.Enabled mounts and a server with the hooks off does not, which is
// each test hook at its /api/v1 path and at its /api/v2/_test path (testHookRoutes), in the
// table's order. It filters the hooks-on table in place.
func openAPIHookDocumentRoutes(hooksOff, hooksOn []apiRoute) []apiRoute {
	public := routeKeys(hooksOff)
	return slices.DeleteFunc(hooksOn, func(route apiRoute) bool {
		return public[route.Method+" "+route.Pattern]
	})
}

// servedOpenAPIRoutes are the mounted /api/v2 routes the served document describes (GET
// /api/v2/openapi): routes less every test hook, each route a server with the hooks off does not
// mount. So dispatchd-test serves the public document, which lists no hook, as the production
// build does; the hooks are in the test hooks' own document alone.
func servedOpenAPIRoutes(routes []apiRoute) []apiRoute {
	public := hooksOffRouteKeys()
	return slices.DeleteFunc(slices.Clone(routes), func(route apiRoute) bool {
		return !public[route.Method+" "+route.Pattern]
	})
}

// markTestHook marks a hook's operation x-test-hook, so a reader of the hooks' document, or of a
// client rendered from it, can tell each of its operations for a hook.
func markTestHook(operation *openapi31.Operation) {
	operation.WithMapOfAnythingItem("x-test-hook", true)
}

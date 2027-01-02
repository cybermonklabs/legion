//go:build testhooks

package api

import (
	"fmt"
	"slices"

	"github.com/swaggest/openapi-go/openapi31"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

const openAPIHookRefusalLayer = "the test hooks (SLOW_WRITE_CUT_OFF)"

const testHookExtension = "x-test-hook"

// operationDocumentPath is the document that states route: a test hook is in the hooks' own document
// alone, at each version of the API that serves it.
func operationDocumentPath(route core.ApiRoute) string {
	if route.TestHook.Marked() {
		return OpenAPITestHooksDocumentPath
	}
	return publishedDocumentPath(route)
}

func documentRoutes(file OpenAPIFile, composed []core.Route) []core.ApiRoute {
	if file.Path == OpenAPITestHooksDocumentPath {
		return openAPIHookRoutes(composed)
	}
	return publishedDocumentRoutes(file, composed)
}

func stateTestHook(route core.ApiRoute, extensions map[string]any) {
	if route.TestHook.Marked() {
		extensions[testHookExtension] = true
	}
}

func openAPIHookRoutes(composed []core.Route) []core.ApiRoute {
	deps := EveryRouteDeps()
	deps.Routes = composed
	return slices.DeleteFunc(tableRowsAmong(deps), func(route core.ApiRoute) bool { return !route.TestHook.Marked() })
}

// OpenAPITestHooksDocumentPath is the ignored aggregate output for the test hooks, which this build alone renders.
const OpenAPITestHooksDocumentPath = "packages/contracts/schemas/dispatch-openapi-test-hooks.json"

func withOpenAPIHooks(files []OpenAPIFile, composed []core.Route) ([]OpenAPIFile, error) {
	emitter, spec, err := emitOpenAPIDocument(core.ApiV2, openAPIHookRoutes(composed), operationRoutes(OpenAPITestHooksDocumentPath, composed), openAPIHooksInfo(), apicode.HookCodes())
	if err != nil {
		return nil, fmt.Errorf("emit the test hooks' OpenAPI document: %w", err)
	}
	if len(emitter.failures) > 0 {
		return nil, fmt.Errorf("emit the test hooks' OpenAPI document:\n\t%s", joinOpenAPIFailures(emitter.failures))
	}
	markTestHooks(spec)
	rendered, err := encodeOpenAPI(spec)
	if err != nil {
		return nil, fmt.Errorf("write the test hooks' document: %w", err)
	}
	return append(files, OpenAPIFile{
		Path: OpenAPITestHooksDocumentPath, Bytes: rendered,
		WrittenBy: "`go run -tags testhooks ./cmd/dispatch openapi` in packages/envoy",
	}), nil
}

func openAPIHooksInfo() openapi31.Info {
	info := openapi31.Info{Title: "Dispatch HTTP API: test hooks"}
	info.WithVersion("test-hooks")
	info.WithDescription(
		"Generated from the route declarations of Dispatch's test hooks (one file per hook in " +
			"internal/dispatch/api, each under the build tag testhooks) and the Go types each names, by " +
			"`dispatchd-test openapi` (`go run -tags testhooks ./cmd/dispatch openapi`). Edit those, never " +
			"this document: it is assembled from the entries committed under packages/contracts/schemas " +
			"so the end-to-end client's types can be rendered from it, and " +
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

func (s *server) servedOpenAPIRoutes(routes []core.ApiRoute) []core.ApiRoute {
	return slices.DeleteFunc(slices.Clone(routes), func(route core.ApiRoute) bool { return route.TestHook.Marked() })
}

func markTestHooks(spec *openapi31.Spec) {
	for _, item := range spec.PathsEns().MapOfPathItemValues {
		for _, operation := range []*openapi31.Operation{item.Get, item.Put, item.Post, item.Delete, item.Options, item.Head, item.Patch, item.Trace} {
			if operation != nil {
				operation.WithMapOfAnythingItem(testHookExtension, true)
			}
		}
	}
}

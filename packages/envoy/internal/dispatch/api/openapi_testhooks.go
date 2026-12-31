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

// RenderPublicOpenAPIForTest renders the public documents for tests of their declared routes.
func RenderPublicOpenAPIForTest() ([]OpenAPIFile, error) {
	return renderPublicOpenAPI()
}

// AppendOpenAPIHooksForTest adds the test-hook document to already rendered public documents.
func AppendOpenAPIHooksForTest(public []OpenAPIFile) ([]OpenAPIFile, error) {
	return appendOpenAPIHooks(public)
}

func RenderStockOpenAPIForTest() ([]OpenAPIFile, error) {
	documents, err := openAPIDocuments()
	if err != nil {
		return nil, err
	}
	files := make([]OpenAPIFile, 0, len(documents)+1)
	for _, version := range []core.ApiVersion{core.ApiV1, core.ApiV2} {
		rendered, err := encodeOpenAPISpec(version, documents[version].spec)
		if err != nil {
			return nil, err
		}
		files = append(files, OpenAPIFile{Version: int(version), Path: openAPIDocumentPathOf(version), Bytes: rendered})
	}
	hooks, err := renderOpenAPIHooks()
	if err != nil {
		return nil, err
	}
	return append(files, hooks...), nil
}

func renderOpenAPIHooks() ([]OpenAPIFile, error) {
	hooked := &server{Server: &core.Server{Deps: everyRouteDeps()}}
	routes := slices.DeleteFunc(hooked.routes(), func(route core.ApiRoute) bool { return !route.TestHook })
	emitter, spec, err := emitOpenAPIDocument(core.ApiV2, routes, openAPIHooksInfo(), apicode.HookCodes(), markTestHook)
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
	return slices.DeleteFunc(slices.Clone(routes), func(route core.ApiRoute) bool { return route.TestHook })
}

func markTestHook(operation *openapi31.Operation) {
	operation.WithMapOfAnythingItem("x-test-hook", true)
}

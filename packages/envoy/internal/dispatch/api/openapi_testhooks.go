//go:build testhooks

package api

import (
	"crypto/sha256"
	"fmt"
	"io"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"sync"

	"github.com/swaggest/openapi-go/openapi31"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

const openAPIHookRefusalLayer = "the test hooks (SLOW_WRITE_CUT_OFF)"

func openAPIHookRoutes() []core.ApiRoute {
	hooked := &server{Server: &core.Server{Deps: EveryRouteDeps()}}
	return slices.DeleteFunc(hooked.routes(), func(route core.ApiRoute) bool { return !route.TestHook.Marked() })
}

func withOpenAPIHooks(files []OpenAPIFile) ([]OpenAPIFile, error) {
	emitter, spec, err := emitOpenAPIDocument(core.ApiV2, openAPIHookRoutes(), openAPIHooksInfo(), apicode.HookCodes())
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
	return append(files, OpenAPIFile{Path: OpenAPITestHooksDocumentPath, Bytes: rendered}), nil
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

// servedOpenAPIs holds each OpenAPI document that a server of the test build's process rendered,
// by what the render reads (servedOpenAPIKey). A test server renders each document once for the
// process and not once for each server: each test world that reads /api/v2/openapi paid seconds
// for its own render. A server of another route or declaration renders its own. The join of a
// server's modules' operations (core.Deps.JoinOpenAPI) is a closure of that server, so it runs for
// each server, on the shared render.
var servedOpenAPIs struct {
	mu   sync.Mutex
	made map[[sha256.Size]byte]*servedOpenAPIRender
}

type servedOpenAPIRender struct {
	once        sync.Once
	plain, gzip openAPIRepresentation
	err         error
}

func servedOpenAPIRepresentations(document *ServedOpenAPI) (plain, compressed openAPIRepresentation, err error) {
	key := servedOpenAPIKey(document)
	servedOpenAPIs.mu.Lock()
	if servedOpenAPIs.made == nil {
		servedOpenAPIs.made = map[[sha256.Size]byte]*servedOpenAPIRender{}
	}
	render := servedOpenAPIs.made[key]
	if render == nil {
		render = &servedOpenAPIRender{}
		servedOpenAPIs.made[key] = render
	}
	servedOpenAPIs.mu.Unlock()
	render.once.Do(func() { render.plain, render.gzip, render.err = renderOpenAPIRepresentations(document) })
	if render.err != nil || document.join == nil {
		return render.plain, render.gzip, render.err
	}
	return joinedOpenAPIRepresentations(document, render.plain.body)
}

// servedOpenAPIKey is the digest of the document's root, its render function, its declaration and
// every value its routes hold (writeOpenAPIKey), which are all that the render reads beside the
// package's own tables.
func servedOpenAPIKey(document *ServedOpenAPI) [sha256.Size]byte {
	digest := sha256.New()
	fmt.Fprintf(digest, "root %q\nx-dispatch-invocations %t\n", document.root, document.invocationsDeclared)
	writeOpenAPIKey(digest, reflect.ValueOf(document.render), 0)
	writeOpenAPIKey(digest, reflect.ValueOf(document.routes), 0)
	var key [sha256.Size]byte
	digest.Sum(key[:0])
	return key
}

// writeOpenAPIKey writes v with its type: a func by the name of its code, since a handler is a
// closure of its own server and the render calls none; a pointer or an interface by what it holds;
// a map in the order of its entries' writes; and a channel or an unsafe pointer by its address, so
// that two servers that hold one are never taken for each other. It stops 64 values deep.
func writeOpenAPIKey(w io.Writer, v reflect.Value, depth int) {
	if depth > 64 {
		_, _ = io.WriteString(w, "deeper;")
		return
	}
	if !v.IsValid() {
		_, _ = io.WriteString(w, "invalid;")
		return
	}
	fmt.Fprintf(w, "%s:", v.Type())
	switch v.Kind() {
	case reflect.Func:
		if v.IsNil() {
			_, _ = io.WriteString(w, "nil;")
			return
		}
		fmt.Fprintf(w, "%s;", runtime.FuncForPC(v.Pointer()).Name())
	case reflect.Pointer, reflect.Interface:
		if v.IsNil() {
			_, _ = io.WriteString(w, "nil;")
			return
		}
		writeOpenAPIKey(w, v.Elem(), depth+1)
	case reflect.Struct:
		for i := range v.NumField() {
			fmt.Fprintf(w, "%s=", v.Type().Field(i).Name)
			writeOpenAPIKey(w, v.Field(i), depth+1)
		}
	case reflect.Slice, reflect.Array:
		if v.Kind() == reflect.Slice && v.IsNil() {
			_, _ = io.WriteString(w, "nil;")
			return
		}
		fmt.Fprintf(w, "%d[", v.Len())
		for i := range v.Len() {
			writeOpenAPIKey(w, v.Index(i), depth+1)
		}
		_, _ = io.WriteString(w, "]")
	case reflect.Map:
		if v.IsNil() {
			_, _ = io.WriteString(w, "nil;")
			return
		}
		entries := make([]string, 0, v.Len())
		for entry := v.MapRange(); entry.Next(); {
			var written strings.Builder
			writeOpenAPIKey(&written, entry.Key(), depth+1)
			writeOpenAPIKey(&written, entry.Value(), depth+1)
			entries = append(entries, written.String())
		}
		slices.Sort(entries)
		fmt.Fprintf(w, "%d{%s}", len(entries), strings.Join(entries, ""))
	case reflect.String:
		fmt.Fprintf(w, "%q;", v.String())
	case reflect.Bool:
		fmt.Fprintf(w, "%t;", v.Bool())
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		fmt.Fprintf(w, "%d;", v.Int())
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Uintptr:
		fmt.Fprintf(w, "%d;", v.Uint())
	case reflect.Float32, reflect.Float64:
		fmt.Fprintf(w, "%v;", v.Float())
	case reflect.Complex64, reflect.Complex128:
		fmt.Fprintf(w, "%v;", v.Complex())
	default:
		fmt.Fprintf(w, "%#x;", v.Pointer())
	}
}

// ServerOpenAPIRoutesForTest is the routes the server renders its /api/v2 document from, until it
// loads the document and drops them.
func ServerOpenAPIRoutesForTest(v *server) []core.ApiRoute { return v.openAPI.routes }

// OpenAPIKeyForTest is the key of the /api/v2 document that a server of these routes and this
// declaration renders.
func OpenAPIKeyForTest(routes []core.ApiRoute, invocationsDeclared bool) [sha256.Size]byte {
	return servedOpenAPIKey(&ServedOpenAPI{
		root: core.VersionPrefix(core.ApiV2), render: renderV2OpenAPIDocument, routes: routes, invocationsDeclared: invocationsDeclared,
	})
}

// ServerServedOpenAPIForTest loads the server's /api/v2 document, as its first request for it
// does, and answers the JSON bytes it serves.
func ServerServedOpenAPIForTest(v *server) ([]byte, error) {
	err := v.openAPI.load()
	return v.openAPI.plain.body, err
}

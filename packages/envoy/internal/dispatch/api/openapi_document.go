package api

import (
	"fmt"
	"maps"
	"reflect"
	"slices"
	"sort"
	"strings"

	"github.com/swaggest/openapi-go/openapi31"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"
)

type openAPIEmit struct {
	emit    func() (*openAPIEmitter, *openapi31.Spec, error)
	version int
	root    string
	path    string
	spec    *openapi31.Spec
	emitter *openAPIEmitter
}

func openAPIDocuments(composed []core.Route) ([]openAPIEmit, error) {
	documents := []openAPIEmit{
		{emit: emitVersion(core.ApiV1, composed), version: int(core.ApiV1), root: core.VersionPrefix(core.ApiV1), path: openAPIDocumentPathOf(core.ApiV1)},
		{emit: emitVersion(core.ApiV2, composed), version: int(core.ApiV2), root: core.VersionPrefix(core.ApiV2), path: openAPIDocumentPathOf(core.ApiV2)},
		{emit: emitInternalCalls(composed), root: core.InternalPrefix, path: OpenAPIInternalDocumentPath},
	}
	var failures []string
	for index := range documents {
		document := &documents[index]
		var err error
		document.emitter, document.spec, err = document.emit()
		if err != nil {
			return nil, fmt.Errorf("emit the %s OpenAPI document: %w", document.root, err)
		}
		for _, failure := range document.emitter.failures {
			failures = append(failures, fmt.Sprintf("the %s document: %s", document.root, failure))
		}
	}
	reads := func(holds func(*openAPIEmitter) bool) bool {
		return slices.ContainsFunc(documents, func(document openAPIEmit) bool { return holds(document.emitter) })
	}
	for key := range rawFieldSchemas {
		if !reads(func(e *openAPIEmitter) bool { return e.rawFieldsSeen[key] }) {
			failures = append(failures, fmt.Sprintf("rawFieldSchemas names %s, which is no field of "+
				"any type a document describes: drop the row or name the field it meant", key))
		}
	}
	for goType, name := range schemaNames {
		if !reads(func(e *openAPIEmitter) bool { return e.schemaOwners[name] == goType }) {
			failures = append(failures, fmt.Sprintf("schemaNames gives %s the name %s, and no "+
				"document declares a schema of that type: drop the row or name the type it meant",
				GoTypeName(goType), name))
		}
	}
	for goType := range itemUnions {
		if name := documentSchemaName(goType); !reads(func(e *openAPIEmitter) bool { return e.schemaOwners[name] == goType }) {
			failures = append(failures, fmt.Sprintf("itemUnions names %s, and no document declares "+
				"a schema of that type: drop the row or name the type it meant", GoTypeName(goType)))
		}
	}
	if len(failures) > 0 {
		return nil, fmt.Errorf("emit the OpenAPI documents:\n\t%s", joinOpenAPIFailures(failures))
	}
	return documents, nil
}

func joinOpenAPIFailures(failures []string) string {
	sort.Strings(failures)
	return strings.Join(slices.Compact(failures), "\n\t")
}

func emitVersion(version core.ApiVersion, composed []core.Route) func() (*openAPIEmitter, *openapi31.Spec, error) {
	return func() (*openAPIEmitter, *openapi31.Spec, error) {
		return openAPIDocumentFor(version, openAPIRoutes(version, composed), operationRoutes(openAPIDocumentPathOf(version), composed))
	}
}

func emitInternalCalls(composed []core.Route) func() (*openAPIEmitter, *openapi31.Spec, error) {
	return func() (*openAPIEmitter, *openapi31.Spec, error) {
		return internalOpenAPIDocument(requestkit.ServedInternally(openAPITable(composed)), composed)
	}
}

func renderV2OpenAPIDocument(composed []core.Route) func(routes []core.ApiRoute, invocationsDeclared bool) ([]byte, error) {
	return func(routes []core.ApiRoute, invocationsDeclared bool) ([]byte, error) {
		emitter, spec, err := openAPIDocumentFor(core.ApiV2, routes, operationRoutes(OpenAPIV2DocumentPath, composed))
		if err != nil {
			return nil, err
		}
		return renderServedOpenAPI(emitter, spec, invocationsDeclared)
	}
}

func renderInternalOpenAPIDocument(composed []core.Route) func(routes []core.ApiRoute, invocationsDeclared bool) ([]byte, error) {
	return func(routes []core.ApiRoute, invocationsDeclared bool) ([]byte, error) {
		emitter, spec, err := internalOpenAPIDocument(routes, composed)
		if err != nil {
			return nil, err
		}
		return renderServedOpenAPI(emitter, spec, invocationsDeclared)
	}
}

func renderServedOpenAPI(emitter *openAPIEmitter, spec *openapi31.Spec, invocationsDeclared bool) ([]byte, error) {
	if len(emitter.failures) > 0 {
		return nil, fmt.Errorf("\n\t%s", joinOpenAPIFailures(emitter.failures))
	}
	spec.WithMapOfAnythingItem("x-dispatch-invocations", invocationsDeclared)
	return encodeOpenAPI(spec)
}

func internalOpenAPIDocument(routes []core.ApiRoute, composed []core.Route) (*openAPIEmitter, *openapi31.Spec, error) {
	var codes []apicode.Code
	for _, route := range routes {
		codes = append(codes, operationCodes(mountedPolicy(route), routeFactsOf(route))...)
	}
	for _, mount := range internalMounts() {
		codes = append(codes, mount.Refusals...)
	}
	emitter, spec, err := emitOpenAPIDocument(core.ApiV2, routes, operationRoutes(OpenAPIInternalDocumentPath, composed), internalOpenAPIInfo(), codes)
	if err != nil {
		return nil, nil, err
	}
	for _, mount := range internalMounts() {
		operation, err := mount.operation(emitter)
		if err != nil {
			return nil, nil, fmt.Errorf("%s %s: %w", mount.Method, mount.Pattern, err)
		}
		item := spec.PathsEns().MapOfPathItemValues[mount.Pattern]
		if err := item.SetOperation(strings.ToLower(mount.Method), operation); err != nil {
			return nil, nil, fmt.Errorf("%s %s: %w", mount.Method, mount.Pattern, err)
		}
		spec.PathsEns().WithMapOfPathItemValuesItem(mount.Pattern, item)
	}
	spec.WithMapOfAnythingItem("x-dispatch-invocations", false)
	return emitter, spec, nil
}

func internalOpenAPIInfo() openapi31.Info {
	info := openapi31.Info{Title: "Dispatch HTTP API: the calls of its own programs"}
	info.WithVersion("internal")
	info.WithDescription(
		"The calls under /api/internal, which only Dispatch's own programs make. They change with these " +
			"programs, so build no other client on them: the public API is /api/v2. Each operation names the " +
			"programs that it is for (x-programs). A name gives no right: the operation's x-auth says who may call. " +
			"Requests, answers, refusals and Idempotency-Key work as at /api/v2. " +
			"Generated from the rows of Dispatch's route declarations that state an internal address, and from " +
			"the calls that no row declares (internal_mounts.go), by `envoy-dispatch openapi`. Edit those, never this document: it is assembled from the entries committed " +
			"under packages/contracts/schemas, and `envoy-dispatch openapi --check` refuses a tree where the entries are stale.")
	return info
}

func openAPIDocumentFor(version core.ApiVersion, routes, operations []core.ApiRoute) (*openAPIEmitter, *openapi31.Spec, error) {
	var codes []apicode.Code
	if version == core.ApiV2 {
		codes = slices.DeleteFunc(apicode.All(), apicode.Code.OnlyInternal)
	}
	emitter, spec, err := emitOpenAPIDocument(version, routes, operations, openAPIInfo(version), codes)
	if err != nil {
		return nil, nil, err
	}
	if version == core.ApiV2 {
		spec.WithMapOfAnythingItem("x-dispatch-invocations", false)
	}
	return emitter, spec, nil
}

func openAPIInfo(version core.ApiVersion) openapi31.Info {
	info := openapi31.Info{Title: "Dispatch HTTP API"}
	switch version {
	case core.ApiV2:
		info.WithVersion("2")
		info.WithDescription(
			"Generated from the /api/v2 rows of Dispatch's route declarations (one file per route in " +
				"internal/dispatch/api) and the query, body and answer types each row " +
				"declares, by `envoy-dispatch openapi`. Edit those, never this document: it is assembled " +
				"from the entries committed under packages/contracts/schemas so a client's types can be " +
				"rendered from it, and `envoy-dispatch openapi --check` refuses a tree where the entries are stale. " +
				"Each operation of a /api/v2 row lists " +
				"the refusal codes it can answer with their statuses (x-refusal-codes): its row's own and " +
				"those of the layers the server runs it behind, but the router's origin, host and forwarded-address " +
				"guards in front of every route (ORIGIN_REFUSED, HOST_MISMATCH, FORWARDED_FOR_INVALID) and a " +
				"server built with no store (DATABASE_UNAVAILABLE). " +
				"The delivery and Legion rows of the INFRA-979 tree refuse no query key that they do " +
				"not declare but as_of (AS_OF_NOT_SERVED), and their PUT and DELETE take no Idempotency-Key. " +
				"components.x-refusal-codes lists every code /api/v2 can answer, once; every object a " +
				"Go struct answers declares each member it can hold and, unless its type writes its own " +
				"JSON (such as AskApproval), no other.")
	default:
		info.WithVersion("1")
		info.WithDescription(
			"Generated from Dispatch's route declarations (one file per route in " +
				"internal/dispatch/api) and the Go types they name (routes_shapes.go) by " +
				"`envoy-dispatch openapi`. Edit those, never this document: it is assembled from the " +
				"entries committed under packages/contracts/schemas so a client's types can be rendered " +
				"from it, and `envoy-dispatch openapi --check` refuses a tree where the entries are stale.")
	}
	return info
}

func emitOpenAPIDocument(
	reading core.ApiVersion,
	routes, operations []core.ApiRoute,
	info openapi31.Info,
	codes []apicode.Code,
) (*openAPIEmitter, *openapi31.Spec, error) {
	emitter, bothDirections := newOpenAPIEmitter(reading, routes, operations)
	for _, body := range bothDirections {
		emitter.fail("%s is reflected both as a request body and as a response, and one schema "+
			"cannot answer for both: a request body requires the fields tagged required:\"true\" "+
			"and a response the fields Go's marshaller always writes, so either reading is wrong "+
			"for one of its two directions. Give each direction a Go type of its own.",
			GoTypeName(body))
	}

	spec := emitter.reflector.SpecEns()
	spec.Openapi = "3.1.0"
	spec.Info = info

	if err := emitter.resolveRawFields(routes); err != nil {
		return nil, nil, err
	}

	paths := map[string]*openapi31.PathItem{}
	operationIDs := map[string]string{}
	for _, route := range routes {
		name := route.Method + " " + route.Pattern
		operation, err := emitter.operation(route)
		if err != nil {
			return nil, nil, err
		}
		id := *operation.ID
		if taken, clash := operationIDs[id]; clash {
			emitter.fail("operationId %s is taken by both %s and %s", id, taken, name)
		}
		operationIDs[id] = name
		item := paths[route.Pattern]
		if item == nil {
			item = &openapi31.PathItem{}
			paths[route.Pattern] = item
		}
		if err := item.SetOperation(strings.ToLower(route.Method), operation); err != nil {
			return nil, nil, fmt.Errorf("%s: %w", name, err)
		}
	}
	for pattern, item := range paths {
		spec.PathsEns().WithMapOfPathItemValuesItem(pattern, *item)
	}
	if reading == core.ApiV1 {
		for _, kind := range slices.Sorted(maps.Keys(core.DeliveryLiveKinds)) {
			if _, err := emitter.schema(reflect.New(core.DeliveryLiveKinds[kind].Body).Interface()); err != nil {
				return nil, nil, fmt.Errorf("the body of the %s live view: %w", kind, err)
			}
		}
	}
	if err := emitter.writeItemUnions(); err != nil {
		return nil, nil, err
	}
	if codes != nil {
		emitter.writeCodeList(spec, codes)
	}
	return emitter, spec, nil
}

func openAPIRoutes(version core.ApiVersion, composed []core.Route) []core.ApiRoute {
	return requestkit.ServedAt(version, openAPITable(composed))
}

func openAPITable(composed []core.Route) []core.ApiRoute {
	return tableRowsAmong(core.Deps{Routes: composed})
}

func tableRowsAmong(deps core.Deps) []core.ApiRoute {
	routes := (&server{Server: &core.Server{Deps: deps}}).routes()
	return slices.DeleteFunc(routes, func(route core.ApiRoute) bool { return route.Ref.NamesOperation() })
}

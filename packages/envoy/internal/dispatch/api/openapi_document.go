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
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

type openAPIEmit struct {
	spec    *openapi31.Spec
	emitter *openAPIEmitter
}

func openAPIDocuments() (map[core.ApiVersion]openAPIEmit, error) {
	documents := map[core.ApiVersion]openAPIEmit{}
	var failures []string
	for _, version := range []core.ApiVersion{core.ApiV1, core.ApiV2} {
		emitter, spec, err := openAPIDocument(version)
		if err != nil {
			return nil, fmt.Errorf("emit the /api/v%d OpenAPI document: %w", version, err)
		}
		for _, failure := range emitter.failures {
			failures = append(failures, fmt.Sprintf("the /api/v%d document: %s", version, failure))
		}
		documents[version] = openAPIEmit{spec: spec, emitter: emitter}
	}
	v1, v2 := documents[core.ApiV1].emitter, documents[core.ApiV2].emitter
	for key := range rawFieldSchemas {
		if !v1.rawFieldsSeen[key] && !v2.rawFieldsSeen[key] {
			failures = append(failures, fmt.Sprintf("rawFieldSchemas names %s, which is no field of "+
				"any type either document describes: drop the row or name the field it meant", key))
		}
	}
	for goType, name := range schemaNames {
		if v1.schemaOwners[name] != goType && v2.schemaOwners[name] != goType {
			failures = append(failures, fmt.Sprintf("schemaNames gives %s the name %s, and neither "+
				"document declares a schema of that type: drop the row or name the type it meant",
				routing.GoTypeName(goType), name))
		}
	}
	for goType := range itemUnions {
		if name := documentSchemaName(goType); v1.schemaOwners[name] != goType && v2.schemaOwners[name] != goType {
			failures = append(failures, fmt.Sprintf("itemUnions names %s, and neither document declares "+
				"a schema of that type: drop the row or name the type it meant", routing.GoTypeName(goType)))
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

func openAPIDocument(version core.ApiVersion) (*openAPIEmitter, *openapi31.Spec, error) {
	return openAPIDocumentFor(version, openAPIRoutes(version))
}

func renderV2OpenAPIDocument(routes []core.ApiRoute, invocationsDeclared bool) ([]byte, error) {
	emitter, spec, err := openAPIDocumentFor(core.ApiV2, routes)
	if err != nil {
		return nil, fmt.Errorf("emit the /api/v2 OpenAPI document: %w", err)
	}
	if len(emitter.failures) > 0 {
		return nil, fmt.Errorf("emit the /api/v2 OpenAPI document:\n\t%s", joinOpenAPIFailures(emitter.failures))
	}
	spec.WithMapOfAnythingItem("x-dispatch-invocations", invocationsDeclared)
	return encodeOpenAPISpec(core.ApiV2, spec)
}

func openAPIDocumentFor(version core.ApiVersion, routes []core.ApiRoute) (*openAPIEmitter, *openapi31.Spec, error) {
	var codes []apicode.Code
	if version == core.ApiV2 {
		codes = apicode.All()
	}
	emitter, spec, err := emitOpenAPIDocument(version, routes, openAPIInfo(version), codes, nil)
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
				"The delivery and Legion rows of the INFRA-979 tree are the exception: they keep their " +
				"/api/v1 shape, so their operations list no x-refusal-codes, a query key they do not " +
				"declare is not refused, and their PUT and DELETE take no Idempotency-Key. " +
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
	routes []core.ApiRoute,
	info openapi31.Info,
	codes []apicode.Code,
	mark func(*openapi31.Operation),
) (*openAPIEmitter, *openapi31.Spec, error) {
	emitter, bothDirections := newOpenAPIEmitter(reading, routes)
	for _, body := range bothDirections {
		emitter.fail("%s is reflected both as a request body and as a response, and one schema "+
			"cannot answer for both: a request body requires the fields tagged required:\"true\" "+
			"and a response the fields Go's marshaller always writes, so either reading is wrong "+
			"for one of its two directions. Give each direction a Go type of its own.",
			routing.GoTypeName(body))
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
		if mark != nil {
			mark(operation)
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

func openAPIRoutes(version core.ApiVersion) []core.ApiRoute {
	return servedAt(version, (&server{Server: &core.Server{}}).routes())
}

package api

import (
	"fmt"
	"slices"
	"sort"
	"strings"

	"github.com/swaggest/openapi-go/openapi31"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

// openAPIEmit is one document as the emitter built it, with the emitter that learned what it
// declares (the Go type each schema name took, the rawFieldSchemas rows its fields matched).
type openAPIEmit struct {
	spec    *openapi31.Spec
	emitter *openAPIEmitter
}

// openAPIDocuments builds the document of each version of the API, and refuses the emit, naming
// every fault of both, where either document or the emitter's tables are wrong: a row of
// schemaNames or rawFieldSchemas serves both documents, so it is stale only when neither declares
// what it names.
func openAPIDocuments() (map[apiVersion]openAPIEmit, error) {
	documents := map[apiVersion]openAPIEmit{}
	var failures []string
	for _, version := range []apiVersion{apiV1, apiV2} {
		emitter, spec, err := openAPIDocument(version)
		if err != nil {
			return nil, fmt.Errorf("emit the /api/v%d OpenAPI document: %w", version, err)
		}
		for _, failure := range emitter.failures {
			failures = append(failures, fmt.Sprintf("the /api/v%d document: %s", version, failure))
		}
		documents[version] = openAPIEmit{spec: spec, emitter: emitter}
	}
	v1, v2 := documents[apiV1].emitter, documents[apiV2].emitter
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
				openAPIGoTypeName(goType), name))
		}
	}
	for goType := range itemUnions {
		if name := openAPISchemaName(goType); v1.schemaOwners[name] != goType && v2.schemaOwners[name] != goType {
			failures = append(failures, fmt.Sprintf("itemUnions names %s, and neither document declares "+
				"a schema of that type: drop the row or name the type it meant", openAPIGoTypeName(goType)))
		}
	}
	if len(failures) > 0 {
		return nil, fmt.Errorf("emit the OpenAPI documents:\n\t%s", joinOpenAPIFailures(failures))
	}
	return documents, nil
}

// joinOpenAPIFailures sorts failures in place and lists each distinct failure once.
func joinOpenAPIFailures(failures []string) string {
	sort.Strings(failures)
	return strings.Join(slices.Compact(failures), "\n\t")
}

// openAPIDocument builds the document of one version, and answers the emitter beside it, whose
// failures are the faults of this document alone. It walks the table with no test hook
// (openAPIRoutes): a public document describes the API a deployment serves, which holds none. The
// /api/v2 document lists every code apicode declares (All) under components.x-refusal-codes.
func openAPIDocument(version apiVersion) (*openAPIEmitter, *openapi31.Spec, error) {
	return openAPIDocumentFor(version, openAPIRoutes(version))
}

// renderV2OpenAPIDocument is the /api/v2 document of routes, the /api/v2 routes one server mounts
// (servedOpenAPIRoutes leaves a test hook out of them), written by the emitter RenderOpenAPI
// uses. It fails on the emitter's own failures. The checks over both documents of the tables
// (openAPIDocuments) stay with RenderOpenAPI: they hold the tables, not one server's mounts.
func renderV2OpenAPIDocument(routes []apiRoute) ([]byte, error) {
	emitter, spec, err := openAPIDocumentFor(apiV2, routes)
	if err != nil {
		return nil, fmt.Errorf("emit the /api/v2 OpenAPI document: %w", err)
	}
	if len(emitter.failures) > 0 {
		return nil, fmt.Errorf("emit the /api/v2 OpenAPI document:\n\t%s", joinOpenAPIFailures(emitter.failures))
	}
	return encodeOpenAPISpec(apiV2, spec)
}

// openAPIDocumentFor builds the public document of version from routes: the table for a committed
// file or a server's mounts for the served one. The /api/v2 document lists every code apicode
// declares (All) under components.x-refusal-codes.
func openAPIDocumentFor(version apiVersion, routes []apiRoute) (*openAPIEmitter, *openapi31.Spec, error) {
	var codes []apicode.Code
	if version == apiV2 {
		codes = apicode.All()
	}
	return emitOpenAPIDocument(version, routes, openAPIInfo(version), codes, nil)
}

// openAPIInfo is what the public document of version says of itself: its title, its version and
// how it is made.
func openAPIInfo(version apiVersion) openapi31.Info {
	info := openapi31.Info{Title: "Dispatch HTTP API"}
	switch version {
	case apiV2:
		info.WithVersion("2")
		info.WithDescription(
			"Generated from the /api/v2 rows of Dispatch's route declarations (one file per route in " +
				"internal/dispatch/api) and the query, body and answer types each row " +
				"declares, by `envoy-dispatch openapi`. Edit those, never this document: the committed entries " +
				"are assembled into this ignored document so a client's types can be rendered from it, and " +
				"`envoy-dispatch openapi --check` refuses a tree where the entries are stale. " +
				"Each operation of a /api/v2 row lists " +
				"the refusal codes it can answer with their statuses (x-refusal-codes): its row's own and " +
				"those of the layers the server runs it behind, but the router's origin, host and forwarded-address " +
				"guards in front of every route (ORIGIN_REFUSED, HOST_MISMATCH, FORWARDED_FOR_INVALID) and a " +
				"server built with no store (DATABASE_UNAVAILABLE). " +
				"The delivery and Legion rows of the INFRA-979 tree are the exception: they keep their " +
				"/api/v1 shape, so their write operations list only WRITE_CONFLICT and reads list no " +
				"x-refusal-codes; a query key they do not declare is not refused, and their PUT and DELETE " +
				"take no Idempotency-Key. " +
				"components.x-refusal-codes lists every code /api/v2 can answer, once; every object a " +
				"Go struct answers declares each member it can hold and, unless its type writes its own " +
				"JSON (such as AskApproval), no other.")
	default:
		info.WithVersion("1")
		info.WithDescription(
			"Generated from Dispatch's route declarations (one file per route in " +
				"internal/dispatch/api) and the Go types they name (routes_shapes.go) by " +
				"`envoy-dispatch openapi`. Edit those, never " +
				"this document: the committed entries are assembled into this ignored document so a client's " +
				"types can be rendered from it, and `envoy-dispatch openapi --check` refuses a tree where the " +
				"entries are stale.")
	}
	return info
}

// emitOpenAPIDocument builds one document of routes, and answers the emitter beside it, whose
// failures are the faults of this document alone. reading is the version of the API whose
// reading of a Go type the emitter takes (newOpenAPIEmitter), info is what the document says of
// itself, codes are what its components.x-refusal-codes lists (writeCodeList), none where nil,
// and mark, where it is given, marks each operation beside what its route declares.
func emitOpenAPIDocument(
	reading apiVersion,
	routes []apiRoute,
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
			openAPIGoTypeName(body))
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
	if err := emitter.writeItemUnions(); err != nil {
		return nil, nil, err
	}
	if codes != nil {
		emitter.writeCodeList(spec, codes)
	}
	return emitter, spec, nil
}

// openAPIRoutes are the routes the document of version describes: every route that version
// serves with no test hook, in both builds. The test hooks are dispatchd-test's alone, and a
// client rendered from a public document offers none of them.
func openAPIRoutes(version apiVersion) []apiRoute {
	return servedAt(version, (&server{}).routes())
}

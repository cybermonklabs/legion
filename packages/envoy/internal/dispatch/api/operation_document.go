package api

import (
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/humaserve"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/refusalform"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// StampedOperations is each operation of composed that the document of file states: an operation under
// /api/internal is in that root's document alone, and every other one in its version's. composed is stamped
// (StampRoutes).
func StampedOperations(file OpenAPIFile, composed []core.Route) []humaserve.StampedOperation {
	var operations []humaserve.StampedOperation
	for _, route := range composed {
		if route.Binding == nil {
			continue
		}
		if operationDocumentPath(route.Route) == file.Path {
			operations = append(operations, humaserve.Stamped(route.Binding.Facts(), route.Route))
		}
	}
	return operations
}

func operationRoutes(document string, composed []core.Route) []core.ApiRoute {
	var routes []core.ApiRoute
	for _, operation := range StampedOperations(OpenAPIFile{Path: document}, composed) {
		routes = append(routes, operation.Route())
	}
	return routes
}

func publishedDocumentPath(route core.ApiRoute) string {
	if route.AtInternal() {
		return OpenAPIInternalDocumentPath
	}
	return openAPIDocumentPathOf(route.Version)
}

func publishedDocumentRoutes(file OpenAPIFile, composed []core.Route) []core.ApiRoute {
	if file.Path == OpenAPIInternalDocumentPath {
		return requestkit.ServedInternally(openAPITable(composed))
	}
	return openAPIRoutes(core.ApiVersion(file.Version), composed)
}

// OperationStatement is what the document states of an operation beside its own facts.
type OperationStatement struct {
	Extensions   map[string]any
	Answers      []routing.ResponseEntry
	KeptRefusals map[int][]any
	Form         refusalform.Form
	Keyed        bool
}

// OperationDocument is what the document states of operation, each part derived as a row's is.
func OperationDocument(operation humaserve.StampedOperation) OperationStatement {
	route := operation.Route()
	facts := routeFactsOf(route)
	stated := OperationStatement{Extensions: Extensions(mountedPolicy(route), facts), Form: route.RefusalFormForAPI(), Keyed: facts.V2 && facts.Keyed}
	stateTestHook(route, stated.Extensions)
	if route.AtInternal() {
		stated.Extensions["x-programs"] = route.Internal.Programs
	}
	stated.Answers, stated.KeptRefusals = documentAnswers(route.ShapeForAPI(), facts)
	return stated
}

// SchemaNames are the schema names that a type's own name and name method do not give
// (routing.NewRegistry).
func SchemaNames() map[reflect.Type]string { return maps.Clone(schemaNames) }

// SchemaSets are the schema sets of the document of file, over the rows of the table that it states
// and operations, since a type that one part reads as a request body and the other answers is one
// schema. composed is everything that the server serves, as RenderOpenAPI takes it. It refuses a type
// that an operation or a row both reads and answers.
func SchemaSets(file OpenAPIFile, composed []core.Route, operations []humaserve.StampedOperation) (routing.SchemaSets, error) {
	routes := documentRoutes(file, composed)
	for _, operation := range operations {
		routes = append(routes, operation.Route())
	}
	bodies, bothDirections := openAPIRequestBodyTypes(routes)
	if len(bothDirections) > 0 {
		names := make([]string, len(bothDirections))
		for index, body := range bothDirections {
			names[index] = routing.GoTypeName(body)
		}
		return routing.SchemaSets{}, fmt.Errorf("%s is both a request body and an answer, and one schema cannot state both: give each direction a type of its own", strings.Join(names, ", "))
	}
	requests := slices.SortedFunc(maps.Keys(bodies), func(a, b reflect.Type) int {
		return strings.Compare(routing.GoTypeName(a), routing.GoTypeName(b))
	})
	return routing.SchemaSets{
		Requests: requests, LeftOutAtACut: membersLeftOutAtACut(routes), Closed: closedObjects, WriteRecipients: reflect.TypeFor[model.WriteRecipients](),
	}, nil
}

// InternalRefusalCodes are the codes with their statuses that operations add to the list of the document of
// file: that of /api/internal lists the codes of its own calls alone, and no other lists an
// operation's.
func InternalRefusalCodes(file OpenAPIFile, operations []humaserve.StampedOperation) map[string]any {
	if file.Path != OpenAPIInternalDocumentPath {
		return nil
	}
	var codes []apicode.Code
	for _, operation := range operations {
		route := operation.Route()
		codes = append(codes, operationCodes(mountedPolicy(route), routeFactsOf(route))...)
	}
	return codeStatuses(slices.DeleteFunc(codes, func(code apicode.Code) bool { return !code.InV2() }))
}

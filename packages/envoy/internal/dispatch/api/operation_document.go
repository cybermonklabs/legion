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

const testHookExtension = "x-test-hook"

// StampedOperations is each operation of composed that the document of file states: a test hook is in
// the hooks' own document alone, at each version of the API that serves it, an operation under
// /api/internal in that root's document alone, and every other one in its version's.
func StampedOperations(file OpenAPIFile, composed []core.Route) []humaserve.StampedOperation {
	var operations []humaserve.StampedOperation
	for _, route := range composed {
		if route.Binding == nil {
			continue
		}
		facts := route.Binding.Facts()
		if operationDocumentPath(route.Route, facts.Policy.TestHook) == file.Path {
			operations = append(operations, humaserve.Stamped(facts, route.Route))
		}
	}
	return operations
}

func operationDocumentPath(operation core.ApiRoute, testHook bool) string {
	switch {
	case testHook:
		return OpenAPITestHooksDocumentPath
	case operation.AtInternal():
		return OpenAPIInternalDocumentPath
	}
	return openAPIDocumentPathOf(operation.Version)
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
	if operation.Facts.Policy.TestHook {
		stated.Extensions[testHookExtension] = true
	}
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
	var routes []core.ApiRoute
	switch {
	case file.Path == OpenAPIInternalDocumentPath:
		routes = requestkit.ServedInternally(openAPITable(composed))
	case file.Version == 0:
		routes = openAPIHookRoutes(composed)
	default:
		routes = openAPIRoutes(core.ApiVersion(file.Version), composed)
	}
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
		Requests: requests, LeftOutAtACut: membersLeftOutAtACut(routes), WriteRecipients: reflect.TypeFor[model.WriteRecipients](),
		Unparsed: unparsedSchemas(),
	}, nil
}

func unparsedSchemas() map[routing.SchemaMember]routing.UnparsedSchema {
	schemas := make(map[routing.SchemaMember]routing.UnparsedSchema, len(rawFieldSchemas))
	for field, row := range rawFieldSchemas {
		stated := routing.UnparsedSchema{Fragment: row.Fragment, Nullable: row.Nullable, MapValues: row.MapValues}
		if row.GoType != nil {
			stated.GoType = reflect.TypeOf(row.GoType)
		}
		schemas[routing.SchemaMember{Owner: field.Owner, Name: field.Field}] = stated
	}
	return schemas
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
		codes = append(codes, codesOf(operation.Route(), operationCodes)...)
	}
	return codeStatuses(slices.DeleteFunc(codes, func(code apicode.Code) bool { return !code.InV2() }))
}

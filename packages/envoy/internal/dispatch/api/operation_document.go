package api

import (
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/humaserve"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/refusalform"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

const (
	programsExtension = "x-programs"
	testHookExtension = "x-test-hook"
)

// StampedOperations is each operation of composed that the document of version states, where version
// is an OpenAPIFile's: a test hook is in the hooks' own document alone (0), at each version of the API
// that serves it, and any other operation in its version's. composed is stamped (StampRoutes). The
// document of /api/internal states an operation's address there (StampedInternalOperations).
func StampedOperations(version int, composed []core.Route) []humaserve.StampedOperation {
	var operations []humaserve.StampedOperation
	for _, route := range composed {
		if route.Binding == nil || route.Route.AtInternal() {
			continue
		}
		facts, document := route.Binding.Facts(), int(route.Route.Version)
		if facts.Policy.TestHook {
			document = 0
		}
		if document == version {
			operations = append(operations, humaserve.Stamped(facts, route.Route))
		}
	}
	return operations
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
		stated.Extensions[programsExtension] = route.Internal.Programs
	}
	stated.Answers, stated.KeptRefusals = documentAnswers(route.ShapeForAPI(), facts)
	return stated
}

// SchemaNames are the schema names that a type's own name and name method do not give
// (routing.NewRegistry).
func SchemaNames() map[reflect.Type]string { return maps.Clone(schemaNames) }

// SchemaSets are the schema sets of the document of version, an OpenAPIFile's, over the rows of the
// table that it states and operations, since a type that one part reads as a request body and the
// other answers is one schema. It refuses a type that an operation or a row both reads and answers.
func SchemaSets(version int, operations []humaserve.StampedOperation) (routing.SchemaSets, error) {
	var routes []core.ApiRoute
	if version == 0 {
		routes = openAPIHookRoutes()
	} else {
		routes = openAPIRoutes(core.ApiVersion(version))
	}
	return schemaSetsOf(routes, operations)
}

func schemaSetsOf(routes []core.ApiRoute, operations []humaserve.StampedOperation) (routing.SchemaSets, error) {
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
	}, nil
}

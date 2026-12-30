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
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// StampedOperations is each operation of composed that version serves. composed is stamped
// (StampRoutes).
func StampedOperations(version int, composed []core.Route) []humaserve.StampedOperation {
	var operations []humaserve.StampedOperation
	for _, route := range composed {
		if route.Binding != nil && route.Route.Version == core.ApiVersion(version) {
			operations = append(operations, humaserve.Stamped(route.Binding.Facts(), route.Route))
		}
	}
	return operations
}

// OperationDocument is the extensions and the answers that the document states for operation at
// version, each derived as a row's is, and whether it is an /api/v2 write that keeps its answer
// under a request key.
func OperationDocument(operation humaserve.StampedOperation, version int) (extensions map[string]any, answers []routing.ResponseEntry, keyed bool) {
	route := operation.Route(core.ApiVersion(version))
	facts := routeFactsOf(route, operation.Facts.Policy.TestHook)
	return Extensions(mountedPolicy(route), facts), ResponseSet(answerSetOf(route.ShapeForAPI()), facts), facts.V2 && facts.Keyed
}

// SchemaNames are the schema names that a type's own name and name method do not give
// (routing.NewRegistry).
func SchemaNames() map[reflect.Type]string { return maps.Clone(schemaNames) }

// SchemaSets are the schema sets of version's document over the rows of the table and operations,
// since a type that one part reads as a request body and the other answers is one schema. It
// refuses a type that an operation or a row both reads and answers.
func SchemaSets(version int, operations []humaserve.StampedOperation) (routing.SchemaSets, error) {
	routes := openAPIRoutes(core.ApiVersion(version))
	for _, operation := range operations {
		routes = append(routes, operation.Route(core.ApiVersion(version)))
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
	return routing.SchemaSets{Requests: requests, RequestOnly: requests, WriteRecipients: reflect.TypeFor[model.WriteRecipients]()}, nil
}

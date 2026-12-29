package api

import (
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// StampedOperation is a module's operation at one version of the API with what the declarations of
// the other routes decide for it (StampRoutes). It holds values alone, so what the document states
// is derived with no server and no handler.
type StampedOperation struct {
	Facts         routing.OperationFacts
	ApproveStates []string
}

// StampedOperations is each operation of composed that version serves. composed is stamped.
func StampedOperations(version int, composed []Route) []StampedOperation {
	var operations []StampedOperation
	for _, route := range composed {
		if route.binding == nil || route.route.Version != apiVersion(version) {
			continue
		}
		facts, stamped := route.binding.Facts(), route.route
		facts.Huma.Description = stamped.Description
		facts.Policy.ApproveOnly, facts.Policy.ApproveApprovalAsks = stamped.ApproveOnly, stamped.ApproveApprovalAsks
		facts.Policy.Delegation, facts.Policy.DelegationState = stamped.Delegation, stamped.DelegationState
		operations = append(operations, StampedOperation{Facts: facts, ApproveStates: stamped.ApproveStates})
	}
	return operations
}

func (operation StampedOperation) route(version int) apiRoute {
	facts := operation.Facts
	facts.Huma, _ = facts.Registration(version)
	route := routeFromPolicy(facts)
	route.ApproveOnly, route.ApproveApprovalAsks = facts.Policy.ApproveOnly, facts.Policy.ApproveApprovalAsks
	route.Delegation, route.DelegationState = facts.Policy.Delegation, facts.Policy.DelegationState
	route.ApproveStates = operation.ApproveStates
	return route
}

// Document is the extensions and the answers that the document states for the operation at version,
// each derived as a row's is.
func (operation StampedOperation) Document(version int) (extensions map[string]any, answers []routing.ResponseEntry) {
	route := operation.route(version)
	facts := routeFactsOf(route, operation.Facts.Policy.TestHook)
	return Extensions(mountedPolicy(route), facts), ResponseSet(answerSetOf(route.shape()), facts)
}

// SchemaNames are the schema names that a type's own name and name method do not give
// (routing.NewRegistry).
func SchemaNames() map[reflect.Type]string { return maps.Clone(schemaNames) }

// SchemaSets are the schema sets of version's document over the rows of the table and operations,
// since a type that one part reads as a request body and the other answers is one schema. It
// refuses a type that an operation or a row both reads and answers.
func SchemaSets(version int, operations []StampedOperation) (routing.SchemaSets, error) {
	routes := openAPIRoutes(apiVersion(version))
	for _, operation := range operations {
		routes = append(routes, operation.route(version))
	}
	bodies, bothDirections := openAPIRequestBodyTypes(routes)
	if len(bothDirections) > 0 {
		names := make([]string, len(bothDirections))
		for index, body := range bothDirections {
			names[index] = GoTypeName(body)
		}
		return routing.SchemaSets{}, fmt.Errorf("%s is both a request body and an answer, and one schema cannot state both: give each direction a type of its own", strings.Join(names, ", "))
	}
	requests := slices.SortedFunc(maps.Keys(bodies), func(a, b reflect.Type) int { return strings.Compare(GoTypeName(a), GoTypeName(b)) })
	return routing.SchemaSets{Requests: requests, RequestOnly: requests, WriteRecipients: reflect.TypeFor[model.WriteRecipients]()}, nil
}

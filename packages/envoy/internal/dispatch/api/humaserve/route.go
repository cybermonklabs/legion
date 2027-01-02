package humaserve

import (
	"net/http"
	"strings"

	"github.com/danielgtaylor/huma/v2"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// RouteAt is the route that the server serves the operation of facts as at version, and false where
// the operation is not served there. facts are as the operation's module declares them: Compose
// gives a layer the facts of one version, whose path RouteAt would give a second prefix. The route
// holds what the declaration states: the server adds what the declarations of its other routes
// decide (Stamped) and the module's hooks.
//
// It is mounted as a row of the route table is: a path that names an issue, a project or another
// project's item is held to that project where the operation states no other (ProjectOf). A computation stores nothing, so it reports no
// write's recipients. A /api/v1 route's successor is the same operation at /api/v2.
func RouteAt(facts routing.OperationFacts, version core.ApiVersion) (core.ApiRoute, bool) {
	registered, served := facts.Registration(int(version))
	if !served {
		return core.ApiRoute{}, false
	}
	return routeOf(facts, registered), true
}

func routeOf(facts routing.OperationFacts, registered huma.Operation) core.ApiRoute {
	policy, answers := facts.Policy, facts.Answers
	policy.Undecoded = !facts.Decoded()
	policy.ProjectOf = core.ProjectPathOf(policy.ProjectOf, facts.Huma.Path)
	route := core.RouteFromPolicy(registered.Method, registered.Path, policy, facts.Query, facts.Body)
	route.Shape = core.RouteShape{
		Status: answers.Status, Response: answers.Response, Headers: answers.Headers, Nullable: answers.Nullable,
		Also: answers.Also, Advice: answers.Advice, OtherAdvice: answers.OtherAdvice, Refusals: answers.Refusals,
		Opaque: answers.Opaque, OpaqueContentTypes: answers.OpaqueContentTypes, NoETag: answers.NoETag,
		TaggedAtV1: answers.TaggedAtV1,
	}
	route.Description = registered.Description
	route.WritesContent = facts.Body.WritesContent
	route.Columns, route.StoresNothing = true, policy.Kind == routing.KindComputation
	if route.Version == core.ApiV1 {
		next, _ := facts.Registration(int(core.ApiV2))
		route.Successor = core.Successor{Method: next.Method, Pattern: strings.TrimPrefix(next.Path, core.VersionPrefix(core.ApiV2))}
	}
	return route
}

// NeedsOf is the hooks that the layers of route read. holdsHiddenDocument is whether the server
// holds route to the project of a document that its caller may not see.
func NeedsOf(route core.ApiRoute, holdsHiddenDocument bool) routing.HookNeeds {
	return routing.HookNeeds{
		Project:       route.Method != http.MethodGet && route.Scope == routing.ScopeProject,
		DocumentOwner: holdsHiddenDocument,
		ID:            route.IDs != nil && core.Resolves(*route.IDs),
	}
}

// StampedOperation is a module's operation at one version of the API, or at its Internal address,
// with what the declarations of the other routes decide for it. It holds values alone, so what the
// document states of it is derived with no server and no handler.
type StampedOperation struct {
	Facts         routing.OperationFacts
	Version       core.ApiVersion
	Internal      bool
	ApproveStates []string
}

// Stamped is the operation of facts with what the server stamped on route, one of the operation's
// routes.
func Stamped(facts routing.OperationFacts, route core.ApiRoute) StampedOperation {
	facts.Huma.Description = route.Description
	facts.Policy.ApproveOnly, facts.Policy.ApproveApprovalAsks = route.ApproveOnly, route.ApproveApprovalAsks
	facts.Policy.Delegation, facts.Policy.DelegationState = route.Delegation, route.DelegationState
	return StampedOperation{Facts: facts, Version: route.Version, Internal: route.AtInternal(), ApproveStates: route.ApproveStates}
}

// Route is the operation's stamped route at the address it was stamped at.
func (operation StampedOperation) Route() core.ApiRoute {
	route, _ := RouteAt(operation.Facts, operation.Version)
	if operation.Internal {
		route, _ = InternalRouteOf(operation.Facts)
	}
	policy := operation.Facts.Policy
	route.ApproveOnly, route.ApproveApprovalAsks = policy.ApproveOnly, policy.ApproveApprovalAsks
	route.Delegation, route.DelegationState = policy.Delegation, policy.DelegationState
	route.ApproveStates = operation.ApproveStates
	return route
}

package humaserve

import (
	"net/http"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// humasRefusals are what Huma's reader answers a request with, inside the handler of its route.
var humasRefusals = []apicode.Refusal{core.UndeclaredKeyRefusal, core.ValueInvalidRefusal, core.ValuePastBoundRefusal}

// RouteAt is the route that the server serves the operation of facts as at version, and false where
// the operation is not served there. facts are a binding's: Compose gives a layer the facts of one
// version, whose path RouteAt would give a second prefix. The route
// holds what the declaration states, and the codes of Huma's reader where it reads: the server adds what the declarations of its other routes
// decide (Stamped) and the module's hooks.
//
// It is mounted as a row of the route table is: a path that names an issue, a project or another
// project's item is held to that project where the operation states no other (ProjectOf). A computation stores nothing, so it reports no
// write's recipients. A /api/v1 route's successor is the same operation at /api/v2.
func RouteAt(facts routing.OperationFacts, version core.ApiVersion) (core.ApiRoute, bool) {
	at, served := facts.At(int(version))
	if !served {
		return core.ApiRoute{}, false
	}
	registered := at.Huma
	policy, answers := facts.Policy, facts.Answers
	policy.Undecoded = at.Reader == routing.ReadByModule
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
	if route.HumaReads = at.Reader == routing.ReadByHuma; route.HumaReads {
		route.PassedOver = facts.PassedOver
		for _, refusal := range humasRefusals {
			if !slices.Contains(route.Refusals, refusal) {
				route.Refusals = append(slices.Clip(route.Refusals), refusal)
			}
		}
	}
	if version == core.ApiV1 {
		next, _ := facts.Registration(int(core.ApiV2))
		route.Successor = core.Successor{Method: next.Method, Pattern: strings.TrimPrefix(next.Path, core.VersionPrefix(core.ApiV2))}
	}
	return route, true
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

// StampedOperation is a module's operation at one version of the API with what the declarations of
// the other routes decide for it. It holds values alone, so what the document states of it is
// derived with no server and no handler.
type StampedOperation struct {
	Facts         routing.OperationFacts
	Version       core.ApiVersion
	ApproveStates []string
}

// Stamped is the operation of facts with what the server stamped on route, the operation's route at
// one version.
func Stamped(facts routing.OperationFacts, route core.ApiRoute) StampedOperation {
	facts.Huma.Description = route.Description
	facts.Policy.ApproveOnly, facts.Policy.ApproveApprovalAsks = route.ApproveOnly, route.ApproveApprovalAsks
	facts.Policy.Delegation, facts.Policy.DelegationState = route.Delegation, route.DelegationState
	return StampedOperation{Facts: facts, Version: route.Version, ApproveStates: route.ApproveStates}
}

// Route is the operation's stamped route at the version it was stamped at.
func (operation StampedOperation) Route() core.ApiRoute {
	route, _ := RouteAt(operation.Facts, operation.Version)
	policy := operation.Facts.Policy
	route.ApproveOnly, route.ApproveApprovalAsks = policy.ApproveOnly, policy.ApproveApprovalAsks
	route.Delegation, route.DelegationState = policy.Delegation, policy.DelegationState
	route.ApproveStates = operation.ApproveStates
	return route
}

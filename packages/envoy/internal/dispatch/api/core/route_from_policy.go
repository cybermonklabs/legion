package core

import (
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// RouteFromPolicy is the route that a policy, a query and a request body state for method and pattern,
// at the version that pattern's prefix names.
func RouteFromPolicy(method, pattern string, p routing.Policy, query any, body routing.RequestBody) ApiRoute {
	row := RouteRow{
		Method: method, Pattern: pattern, Caller: p.Caller, Sight: p.Sight, OwnerRules: p.OwnerRules, VariesOnAsks: p.VariesOnAsks,
		Versions: p.Versions, Internal: InternalAddress{Programs: p.Programs}, Undecoded: p.Undecoded, Resource: p.Resource, Kind: p.Kind,
		Key: p.Key, TimeFields: p.TimeFields, Position: p.Position, CrossProject: p.CrossProject,
		Query: query, Body: body, Refusals: p.Refusals, List: p.List, Orders: p.Orders, OwnPage: p.OwnPage,
		AdminsReach: p.AdminsReach, AccessAccountsReach: p.AccessAccountsReach, PrivacyStoresReach: p.PrivacyStoresReach, FullMembersOnly: p.FullMembersOnly, OnRequestPool: p.OnRequestPool,
		Authorities: p.Authorities, CreatesCredential: p.CreatesCredential,
		CreatesCredentialStates: p.CreatesCredentialStates, Scope: p.Scope, ProjectOf: p.ProjectOf,
		SessionPath: p.SessionPath, IDs: p.IDs, HidesRow: p.HidesRow, Read: p.Read, CallerIntrospection: p.CallerIntrospection,
		CLI: p.CLI, NoCommand: p.NoCommand, GoingExempt: p.GoingExempt, DataChecks: p.DataChecks, BodyLimit: p.BodyLimit,
		RefusesClosedOwner: p.RefusesClosedOwner, NoRequestKey: p.NoRequestKey, SessionOwnsKey: p.SessionOwnsKey, NoSession: p.NoSession, Resumes: p.Resumes,
		RequiresRequestKey: p.RequiresRequestKey, SharedKeysOf: p.SharedKeysOf, NoWriteRecipients: p.NoWriteRecipients, KeptAnswer: p.KeptAnswer,
		AnswerHoldsSecret: p.AnswerHoldsSecret, DocumentOwner: p.DocumentOwner, Freshness: p.Freshness,
		Deadline: p.Deadline, StatusChangeForm: p.StatusChangeForm,
		RefusesCut: p.RefusesCut, AbsentFields: p.AbsentFields,
		ApproveOnly: p.ApproveOnly, ApproveStates: p.ApproveStates, ApproveApprovalAsks: p.ApproveApprovalAsks,
		Delegation: p.Delegation, DelegationState: p.DelegationState, DelegationRead: p.DelegationRead, DryRunKey: p.DryRunKey,
		Judge: p.Judge, PublisherReads: p.PublisherReads, DeploysScope: p.DeploysScope, ResultsScope: p.ResultsScope,
		TargetsPathIssue: p.TargetsPathIssue, OutsideTeam: p.OutsideTeam, OwnProjectOnly: p.OwnProjectOnly, CacheControl: p.CacheControl,
		ProjectScopedCallers: p.ProjectScopedCallers,
	}
	row.BodyLimit = row.BodyLimitForAPI()
	route := ApiRoute{RouteRow: row, Version: ApiV1}
	internal := route.AtInternal()
	if internal || strings.HasPrefix(pattern, VersionPrefix(ApiV2)+"/") || pattern == VersionPrefix(ApiV2) {
		route.Version = ApiV2
	}
	if internal {
		route.OfRow = RowAddress{Method: method, Pattern: strings.TrimPrefix(pattern, InternalPrefix)}
	}
	return route
}

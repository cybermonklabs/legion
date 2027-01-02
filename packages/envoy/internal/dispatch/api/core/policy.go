package core

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

func (row RouteRow) policy() routing.Policy {
	return routing.Policy{
		Caller: row.Caller, Sight: row.Sight, OwnerRules: row.OwnerRules, AdminsReach: row.AdminsReach, AccessAccountsReach: row.AccessAccountsReach, PrivacyStoresReach: row.PrivacyStoresReach,
		FullMembersOnly: row.FullMembersOnly, OnRequestPool: row.OnRequestPool,
		Authorities: row.Authorities, Read: row.Read,
		Scope: row.Scope, ProjectOf: ProjectPathOf(row.ProjectOf, row.Pattern), SessionPath: row.SessionPath,
		DocumentOwner: row.DocumentOwner, IDs: row.IDs, HidesRow: row.HidesRow, CallerIntrospection: row.CallerIntrospection,
		CreatesCredential: row.CreatesCredential, CreatesCredentialStates: row.CreatesCredentialStates,
		VariesOnAsks: row.VariesOnAsks, BodyLimit: row.BodyLimit, NoRequestKey: row.NoRequestKey, SessionOwnsKey: row.SessionOwnsKey, NoSession: row.NoSession,
		RequiresRequestKey: row.RequiresRequestKey, SharedKeysOf: row.SharedKeysOf, NoWriteRecipients: row.NoWriteRecipients, KeptAnswer: row.KeptAnswer,
		Resumes: row.Resumes, AnswerHoldsSecret: row.AnswerHoldsSecret, Versions: row.Versions,
		Undecoded: row.Undecoded, Resource: row.Resource, Kind: row.Kind, Key: row.Key,
		TimeFields: row.TimeFields, Position: row.Position, CrossProject: row.CrossProject,
		List: row.List, Orders: row.Orders, OwnPage: row.OwnPage, Refusals: row.Refusals, CLI: row.CLI, NoCommand: row.NoCommand, GoingExempt: row.GoingExempt,
		DataChecks: row.DataChecks, Freshness: row.Freshness, Deadline: row.Deadline,
		StatusChangeForm: row.StatusChangeForm,
		RefusesCut:       row.RefusesCut, RefusesClosedOwner: row.RefusesClosedOwner,
		AbsentFields: row.AbsentFields,
		ApproveOnly:  row.ApproveOnly, ApproveStates: row.ApproveStates, ApproveApprovalAsks: row.ApproveApprovalAsks,
		Delegation: row.Delegation, DelegationState: row.DelegationState, DelegationRead: row.DelegationRead, DryRunKey: row.DryRunKey,
		Judge: row.Judge, PublisherReads: row.PublisherReads, ResultsScope: row.ResultsScope, DeploysScope: row.DeploysScope,
		TargetsPathIssue: row.TargetsPathIssue, OutsideTeam: row.OutsideTeam, OwnProjectOnly: row.OwnProjectOnly, CacheControl: row.CacheControl,
		ProjectScopedCallers: row.ProjectScopedCallers,
	}
}

func AdmitsDelegation(p routing.Policy, method string) bool {
	return p.CallerIntrospection || p.Delegation != "" || p.DelegationRead ||
		(method == http.MethodGet && p.Read.Writes == routing.ReadWritesNothing)
}

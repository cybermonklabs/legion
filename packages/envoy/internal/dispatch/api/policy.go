package api

import (
	"fmt"
	"net/http"
	"reflect"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// Policy is routing.Policy: move 20261228030435-dispatch-route-policy put the declaration there.
//
//go:fix inline
type Policy = routing.Policy

// Freshness is routing.Freshness: move 20261228030435-dispatch-route-policy put the declaration there.
//
//go:fix inline
type Freshness = routing.Freshness

// Deadline is routing.Deadline: move 20261228030435-dispatch-route-policy put the declaration there.
//
//go:fix inline
type Deadline = routing.Deadline

// JudgeAdmission is routing.JudgeAdmission: move 20261228030435-dispatch-route-policy put the declaration there.
//
//go:fix inline
type JudgeAdmission = routing.JudgeAdmission

var operationOnlyFields = []string{
	"Caller", "Sight", "AdminsReach", "AccessAccountsReach", "PrivacyStoresReach", "Read", "Scope", "CallerIntrospection", "ResultsScope",
	"DeploysScope", "Judge", "PublisherReads",
	"ApproveOnly", "ApproveState", "ApproveApprovalAsks", "NoRequestKey",
	"Delegation", "DelegationState", "DelegationRead",
}

func defaultRefusals(module string, defaults Policy) []string {
	value := reflect.ValueOf(defaults)
	var refused []string
	for _, name := range operationOnlyFields {
		if !value.FieldByName(name).IsZero() {
			refused = append(refused, fmt.Sprintf("module %s: its default policy sets %s, which only a route's own declaration states", module, name))
		}
	}
	return refused
}

func (row routeRow) policy() Policy {
	projectOf := row.ProjectOf
	if projectOf == projectPathNone {
		projectOf = projectPathOf(row.Pattern)
	}
	return Policy{
		Caller: row.Caller, Sight: row.Sight, AdminsReach: row.AdminsReach, AccessAccountsReach: row.AccessAccountsReach, PrivacyStoresReach: row.PrivacyStoresReach,
		Authorities: row.Authorities, Read: row.Read,
		Scope: row.Scope, ProjectOf: projectOf, SessionPath: row.SessionPath,
		DocumentOwner: row.DocumentOwner, IDs: row.IDs, CallerIntrospection: row.CallerIntrospection,
		CreatesCredential: row.CreatesCredential, CreatesCredentialStates: row.CreatesCredentialStates,
		VariesOnAsks: row.VariesOnAsks, BodyLimit: row.BodyLimit, NoRequestKey: row.NoRequestKey, NoSession: row.NoSession,
		Resumes: row.Resumes, AnswerHoldsSecret: row.AnswerHoldsSecret, Versions: row.Versions,
		Undecoded: row.OfINFRA979, Resource: row.Resource, Kind: row.Kind, Key: row.Key,
		TimeFields: row.TimeFields, Position: row.Position, CrossProject: row.CrossProject,
		List: row.List, Refusals: row.Refusals, CLI: row.CLI, NoCommand: row.NoCommand,
		DataChecks: row.DataChecks, Freshness: row.Freshness, Deadline: row.Deadline,
		StatusChangeForm: row.StatusChangeForm, AnswersLatency: row.AnswersLatency,
		RefusesCut: row.RefusesCut, RefusesClosedOwner: row.RefusesClosedOwner,
		AbsentFields: row.AbsentFields, DelegationRead: row.DelegationRead,
		Judge: row.Judge, PublisherReads: row.PublisherReads, DeploysScope: row.DeploysScope,
		OwnProjectOnly: row.OwnProjectOnly, CacheControl: row.CacheControl,
	}
}

func (declaration routeDecl) policy() Policy {
	policy := Policy{
		Caller: declaration.Caller, Sight: declaration.Sight, Read: declaration.Read,
		Scope: declaration.WriteClass, ProjectOf: projectPathOf(declaration.Pattern),
		DocumentOwner: documentOwnerOf(declaration.Pattern), IDs: declaration.ID,
		ApproveOnly: declaration.ApproveOnly, ApproveState: declaration.ApproveState,
		ApproveApprovalAsks: declaration.ApproveApprovalAsks, ResultsScope: declaration.ResultsScope,
		Delegation: declaration.Delegation, DelegationState: declaration.DelegationState,
		CreatesCredential: declaration.CreatesCredential, VariesOnAsks: declaration.VariesOnAsks,
		BodyLimit: declaration.bodyLimit(), Resumes: declaration.Resumes,
		AnswerHoldsSecret: declaration.AnswerHoldsSecret, Freshness: declaration.Freshness,
		Deadline: declaration.Deadline, StatusChangeForm: declaration.StatusChangeForm,
		AnswersLatency: declaration.AnswersLatency, RefusesClosedOwner: declaration.RefusesClosedOwner,
		AbsentFields: declaration.AbsentFields, DelegationRead: declaration.DelegationRead,
		Judge: declaration.Judge, DeploysScope: declaration.DeploysScope,
	}
	if strings.Contains(declaration.Pattern, "{session_id}") {
		policy.SessionPath = "session_id"
	}
	if declaration.ResolvesQueryIDPrefix {
		policy.Refusals = []apicode.Refusal{refPrefixAmbiguousRefusal}
	}
	return policy
}

func admitsDelegation(p Policy, method string) bool {
	return p.CallerIntrospection || p.Delegation != "" || p.DelegationRead ||
		(method == http.MethodGet && p.Read.Writes == ReadWritesNothing)
}

// routeFromPolicy is the route a module operation is mounted as, from its facts at one version's
// path (Registration): the route of the row it replaces, mounted as a row is (columns), and
// storing nothing where it is a computation, as routes() marks the row, so it reports no write
// recipients.
func routeFromPolicy(facts routing.OperationFacts) apiRoute {
	method, pattern, p, answers := facts.Huma.Method, facts.Huma.Path, facts.Policy, facts.Answers
	row := routeRow{
		Method: method, Pattern: pattern, Caller: p.Caller, Sight: p.Sight, VariesOnAsks: p.VariesOnAsks,
		Versions: p.Versions, OfINFRA979: !facts.Decoded(), Resource: p.Resource, Kind: p.Kind,
		Key: p.Key, TimeFields: p.TimeFields, Position: p.Position, CrossProject: p.CrossProject,
		Query: facts.Query, Body: facts.Body, Refusals: p.Refusals, List: p.List,
		AdminsReach: p.AdminsReach, AccessAccountsReach: p.AccessAccountsReach, PrivacyStoresReach: p.PrivacyStoresReach,
		Authorities: p.Authorities, CreatesCredential: p.CreatesCredential,
		CreatesCredentialStates: p.CreatesCredentialStates, Scope: p.Scope, ProjectOf: p.ProjectOf,
		SessionPath: p.SessionPath, IDs: p.IDs, Read: p.Read, CallerIntrospection: p.CallerIntrospection,
		CLI: p.CLI, NoCommand: p.NoCommand, DataChecks: p.DataChecks, BodyLimit: p.BodyLimit,
		RefusesClosedOwner: p.RefusesClosedOwner, NoRequestKey: p.NoRequestKey, NoSession: p.NoSession, Resumes: p.Resumes,
		AnswerHoldsSecret: p.AnswerHoldsSecret, DocumentOwner: p.DocumentOwner, Freshness: p.Freshness,
		Deadline: p.Deadline, StatusChangeForm: p.StatusChangeForm, AnswersLatency: p.AnswersLatency,
		RefusesCut: p.RefusesCut, AbsentFields: p.AbsentFields, DelegationRead: p.DelegationRead,
		Judge: p.Judge, PublisherReads: p.PublisherReads, DeploysScope: p.DeploysScope,
		OwnProjectOnly: p.OwnProjectOnly, CacheControl: p.CacheControl,
		Shape: routeShape{
			Status: answers.Status, Response: answers.Response, Headers: answers.Headers, Nullable: answers.Nullable,
			Also: answers.Also, Advice: answers.Advice, OtherAdvice: answers.OtherAdvice, Refusals: answers.Refusals,
			Opaque: answers.Opaque, OpaqueContentTypes: answers.OpaqueContentTypes, NoETag: answers.NoETag,
			TaggedAtV1: answers.TaggedAtV1,
		},
	}
	row.BodyLimit = row.bodyLimit()
	version := apiV1
	if strings.HasPrefix(pattern, versionPrefix(apiV2)+"/") || pattern == versionPrefix(apiV2) {
		version = apiV2
	}
	return apiRoute{routeRow: row, Version: version, ResultsScope: p.ResultsScope, columns: true, storesNothing: p.Kind == kindComputation}
}

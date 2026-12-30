//go:build testhooks

package api

import (
	"reflect"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

func routeFromPolicy(method, pattern string, p core.Policy, query any, body core.RequestBodyForAPI, out reflect.Type) core.ApiRoute {
	row := core.RouteRow{
		Method: method, Pattern: pattern, Caller: p.Caller, Sight: p.Sight, OwnerRules: p.OwnerRules, VariesOnAsks: p.VariesOnAsks,
		Versions: p.Versions, OfINFRA979: p.OfINFRA979, Resource: p.Resource, Kind: p.Kind,
		Key: p.Key, TimeFields: p.TimeFields, Position: p.Position, CrossProject: p.CrossProject,
		Query: query, Body: body, Refusals: p.Refusals, RefusalForm: p.RefusalForm, List: p.List,
		AdminsReach: p.AdminsReach, AccessAccountsReach: p.AccessAccountsReach, PrivacyStoresReach: p.PrivacyStoresReach,
		Authorities: p.Authorities, CreatesCredential: p.CreatesCredential,
		CreatesCredentialStates: p.CreatesCredentialStates, Scope: p.Scope, ProjectOf: p.ProjectOf,
		SessionPath: p.SessionPath, IDs: p.IDs, HidesRow: p.HidesRow, Read: p.Read, CallerIntrospection: p.CallerIntrospection,
		CLI: p.CLI, NoCommand: p.NoCommand, DataChecks: p.DataChecks, BodyLimit: p.BodyLimit,
		RefusesClosedOwner: p.RefusesClosedOwner, NoRequestKey: p.NoRequestKey, NoSession: p.NoSession, Resumes: p.Resumes,
		RequiresRequestKey: p.RequiresRequestKey, NoWriteRecipients: p.NoWriteRecipients,
		AnswerHoldsSecret: p.AnswerHoldsSecret, DocumentOwner: p.DocumentOwner, Freshness: p.Freshness,
		Deadline: p.Deadline, StatusChangeForm: p.StatusChangeForm, AnswersLatency: p.AnswersLatency,
		RefusesCut: p.RefusesCut, AbsentFields: p.AbsentFields, DelegationRead: p.DelegationRead,
		Judge: p.Judge, PublisherReads: p.PublisherReads, DeploysScope: p.DeploysScope,
		TargetsPathIssue: p.TargetsPathIssue, SendsOnLaterPost: p.SendsOnLaterPost, OutsideTeam: p.OutsideTeam, OwnProjectOnly: p.OwnProjectOnly, CacheControl: p.CacheControl,
	}
	if out != nil {
		row.Shape.Response = reflect.New(out).Elem().Interface()
	}
	row.BodyLimit = row.BodyLimitForAPI()
	version := core.ApiV1
	if strings.HasPrefix(pattern, core.VersionPrefix(core.ApiV2)+"/") || pattern == core.VersionPrefix(core.ApiV2) {
		version = core.ApiV2
	}
	return core.ApiRoute{RouteRow: row, Version: version, ResultsScope: p.ResultsScope}
}

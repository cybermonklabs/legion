package api

import (
	"fmt"
	"net/http"
	"reflect"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
)

// Policy is every fact of one route that the chain of layers around its handler reads and that is
// no part of its request and answer types: who may call it, what its write belongs to, what a
// limited credential may do there, how its body is bounded and keyed, its shape columns, its
// refusals and its command bindings. A route file's declaration and a row state these as flat
// fields (policy), and a module's defaults fill each field a declaration leaves at its zero value
// (WithDefaults).
type Policy struct {
	Caller                  Caller
	Authorities             []AuthorityRule
	Sight                   SightClass
	AdminsReach             bool
	AccessAccountsReach     bool
	PrivacyStoresReach      bool
	Read                    Read
	Scope                   WriteScope
	ProjectOf               ProjectPath
	SessionPath             string
	DocumentOwner           DocumentOwnerKind
	IDs                     *IDRoute
	ApproveOnly             bool
	ApproveState            string
	ApproveApprovalAsks     bool
	Delegation              DelegationWrite
	DelegationState         string
	DelegationRead          bool
	ResultsScope            bool
	DeploysScope            bool
	Judge                   *JudgeAdmission
	PublisherReads          bool
	CallerIntrospection     bool
	CreatesCredential       bool
	CreatesCredentialStates []string
	VariesOnAsks            bool
	BodyLimit               BodyLimit
	NoRequestKey            bool
	Resumes                 bool
	AnswerHoldsSecret       bool
	NoSession               bool
	Versions                Versions
	OfINFRA979              bool
	Resource                string
	Kind                    ResourceKind
	Key                     string
	TimeFields              []string
	Position                PositionField
	CrossProject            bool
	OwnProjectOnly          bool
	CacheControl            string
	List                    ListBounds
	Refusals                []apicode.Refusal
	RefusalForm             RefusalForm
	CLI                     []CLIBinding
	NoCommand               string
	DataChecks              []DataCheck
	Freshness               Freshness
	Deadline                Deadline
	StatusChangeForm        bool
	AnswersLatency          bool
	RefusesCut              bool
	RefusesClosedOwner      bool
	AbsentFields            []asof.AbsentField
}

// Freshness is how fresh a route's answer must be. Its zero value is every route's today.
type Freshness int

// Deadline is how long a route's request may run. Its zero value is every route's today.
type Deadline int

// RefusalForm is the form of a route's refusals on /api/v2. Its zero value states none, and the
// route takes its module's default form. On /api/v1 a route answers /api/v1's form whatever it
// states.
type RefusalForm int

const (
	// RefusalPlain answers a refusal as its code and message, {code, error}, beside the members a
	// richer refusal body carries, under application/json.
	RefusalPlain RefusalForm = iota + 1
	// RefusalProblem answers a refusal as an RFC 9457 problem under application/problem+json. Only
	// a row the rules of /api/v2 bind states it, and the route's refusal policy and its document
	// hold each refusal it answers.
	RefusalProblem
)

// JudgeAdmission admits the Dispatch judge's credential to a route: the judge's read-only,
// project-free credential calls only the GET routes that state one, and the limited-token gate
// answers it 401 on every other route.
type JudgeAdmission struct {
	// Slug, when set, admits the judge only where the request's {slug} is Slug.
	Slug string
}

// WithDefaults is p with each field it leaves at its zero value taken from defaults.
func (p Policy) WithDefaults(defaults Policy) Policy {
	filled := reflect.ValueOf(&p).Elem()
	source := reflect.ValueOf(defaults)
	for index := range filled.NumField() {
		if field := filled.Field(index); field.IsZero() {
			field.Set(source.Field(index))
		}
	}
	return p
}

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
		OfINFRA979: row.OfINFRA979, Resource: row.Resource, Kind: row.Kind, Key: row.Key,
		TimeFields: row.TimeFields, Position: row.Position, CrossProject: row.CrossProject,
		List: row.List, Refusals: row.Refusals, RefusalForm: row.RefusalForm, CLI: row.CLI, NoCommand: row.NoCommand,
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

func (p Policy) admitsDelegation(method string) bool {
	return p.CallerIntrospection || p.Delegation != "" || p.DelegationRead ||
		(method == http.MethodGet && p.Read.Writes == ReadWritesNothing)
}

func routeFromPolicy(method, pattern string, p Policy, query any, body requestBody, out reflect.Type) apiRoute {
	row := routeRow{
		Method: method, Pattern: pattern, Caller: p.Caller, Sight: p.Sight, VariesOnAsks: p.VariesOnAsks,
		Versions: p.Versions, OfINFRA979: p.OfINFRA979, Resource: p.Resource, Kind: p.Kind,
		Key: p.Key, TimeFields: p.TimeFields, Position: p.Position, CrossProject: p.CrossProject,
		Query: query, Body: body, Refusals: p.Refusals, RefusalForm: p.RefusalForm, List: p.List,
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
	}
	if out != nil {
		row.Shape.Response = reflect.New(out).Elem().Interface()
	}
	row.BodyLimit = row.bodyLimit()
	version := apiV1
	if strings.HasPrefix(pattern, versionPrefix(apiV2)+"/") || pattern == versionPrefix(apiV2) {
		version = apiV2
	}
	return apiRoute{routeRow: row, Version: version, ResultsScope: p.ResultsScope}
}

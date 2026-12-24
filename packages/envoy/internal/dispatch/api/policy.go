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
	// Auth is who may call the route, as its handler checks it.
	Auth Auth
	// OAuthScopes is the set the route needs of the credential that calls it (gateRouteScopes).
	OAuthScopes Scopes
	// OAuthAlternative is the rule that admits a credential lacking OAuthScopes (ScopeRule).
	OAuthAlternative ScopeRule
	// Authorities are the scopes one value of a request needs beside OAuthScopes (R1.8).
	Authorities []AuthorityRule
	// Sight is what a caller that does not see a row the route reads or writes reaches, which the
	// sight gate holds (holdToSight).
	Sight SightClass
	// AdminsReach and AccessAccountsReach are a sightPath row's reach, past the sight gate, for an
	// administrator and for an access account to a project it does not see (holdToSight).
	AdminsReach         bool
	AccessAccountsReach bool
	// Read is the read class of a GET route (readEntry).
	Read Read
	// Scope is the write class of a mutating route, which the project check decides a caller by.
	Scope WriteScope
	// ProjectOf is the object of the path whose project a scopeProject write belongs to.
	ProjectOf ProjectPath
	// SessionPath is the path value that names the one session a scopeSession write belongs to.
	SessionPath string
	// DocumentOwner is whose documents the path looks a document up among by slug.
	DocumentOwner DocumentOwnerKind
	// IDs is what the path's {id} and {block_id} name, which the prefix layer resolves.
	IDs *IDRoute
	// ApproveOnly, ApproveState and ApproveApprovalAsks are a /api/v1 route's entry of the approve
	// list, which the composition compiles over every route (applyApprovePolicy).
	ApproveOnly         bool
	ApproveState        string
	ApproveApprovalAsks bool
	// Delegation, DelegationState and DelegationRead are a /api/v1 route's grant to a
	// delegation-only token, which the composition compiles over every route (applyDelegationPolicy).
	Delegation      DelegationWrite
	DelegationState string
	DelegationRead  bool
	// ResultsScope is a route a results token may call.
	ResultsScope bool
	// CallerIntrospection marks a route every credential class reaches.
	CallerIntrospection bool
	// CreatesCredential marks a whole route a box sign-in with approve cannot call, and
	// CreatesCredentialStates only the listed states of a route that takes several.
	CreatesCredential       bool
	CreatesCredentialStates []string
	// VariesOnAsks says the route's answer depends on the request's Dispatch-Asks header.
	VariesOnAsks bool
	// BodyLimit is the largest body the route reads, zero for the bound of its body's kind.
	BodyLimit BodyLimit
	// NoRequestKey, Resumes and AnswerHoldsSecret are what the keyed layer reads of the route
	// beside its hooks.
	NoRequestKey      bool
	Resumes           bool
	AnswerHoldsSecret bool
	// NoSession is a route whose query takes no session key, which the decoder refuses and the
	// document does not declare.
	NoSession bool
	// Versions is which versions serve a row, and OfINFRA979 marks a row that neither version
	// decodes (routeRow.OfINFRA979).
	Versions   Versions
	OfINFRA979 bool
	// Resource, Kind, Key, TimeFields, Position and CrossProject are the R1 shape columns.
	Resource     string
	Kind         ResourceKind
	Key          string
	TimeFields   []string
	Position     PositionField
	CrossProject bool
	// List is a list's limit bounds.
	List ListBounds
	// Refusals are the refusals the route answers, each a condition and its code.
	Refusals []apicode.Refusal
	// CLI, NoCommand and DataChecks are the command bindings and the data checks /api/v2
	// publishes.
	CLI        []CLIBinding
	NoCommand  string
	DataChecks []DataCheck
	// Freshness and Deadline are the route's freshness and deadline classes.
	Freshness Freshness
	Deadline  Deadline
	// StatusChangeForm is a route whose refusals name what changed (addChangedToRefusals).
	StatusChangeForm bool
	// AnswersLatency is a read that the keyword fill's pause times (Deps.AnswersLatency).
	AnswersLatency bool
	// RefusesCut is a route that refuses every credential that carries a cut, since it holds no
	// past answer (refuseLimitedToken).
	RefusesCut bool
	// RefusesClosedOwner is an upload the owner's closed state refuses before its body is spooled.
	RefusesClosedOwner bool
	// AbsentFields are the members an answer at a past time can leave out, each a JSON Pointer
	// with its reason, which the as_of layer and the description read.
	AbsentFields []asof.AbsentField
}

// Freshness is how fresh a route's answer must be. Its zero value is every route's today.
type Freshness int

// Deadline is how long a route's request may run. Its zero value is every route's today.
type Deadline int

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

// operationOnlyFields are the fields of a Policy that only a route's own declaration states: no
// module default may set one, since each decides who a route admits or, NoRequestKey, whether
// register keys it, and the approve-only admission comes from the approve list alone.
var operationOnlyFields = []string{
	"Auth", "Sight", "AdminsReach", "AccessAccountsReach", "OAuthScopes", "OAuthAlternative", "Read", "Scope", "CallerIntrospection", "ResultsScope",
	"ApproveOnly", "ApproveState", "ApproveApprovalAsks", "NoRequestKey",
	"Delegation", "DelegationState", "DelegationRead",
}

// defaultRefusals names each field of a module's default Policy that only a route's own
// declaration may state.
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

// policy is the Policy the row states, with the object its pattern names where the row names none
// (projectPathOf), as mountRow mounts it.
func (row routeRow) policy() Policy {
	projectOf := row.ProjectOf
	if projectOf == projectPathNone {
		projectOf = projectPathOf(row.Pattern)
	}
	return Policy{
		Auth: row.Auth, Sight: row.Sight, AdminsReach: row.AdminsReach, AccessAccountsReach: row.AccessAccountsReach,
		OAuthScopes: row.OAuthScopes, OAuthAlternative: row.OAuthAlternative, Authorities: row.Authorities, Read: row.Read,
		Scope: row.Scope, ProjectOf: projectOf, SessionPath: row.SessionPath,
		DocumentOwner: row.DocumentOwner, IDs: row.IDs, CallerIntrospection: row.CallerIntrospection,
		CreatesCredential: row.CreatesCredential, CreatesCredentialStates: row.CreatesCredentialStates,
		VariesOnAsks: row.VariesOnAsks, BodyLimit: row.BodyLimit, NoRequestKey: row.NoRequestKey, NoSession: row.NoSession,
		Resumes: row.Resumes, AnswerHoldsSecret: row.AnswerHoldsSecret, Versions: row.Versions,
		OfINFRA979: row.OfINFRA979, Resource: row.Resource, Kind: row.Kind, Key: row.Key,
		TimeFields: row.TimeFields, Position: row.Position, CrossProject: row.CrossProject,
		List: row.List, Refusals: row.Refusals, CLI: row.CLI, NoCommand: row.NoCommand,
		DataChecks: row.DataChecks, Freshness: row.Freshness, Deadline: row.Deadline,
		StatusChangeForm: row.StatusChangeForm, AnswersLatency: row.AnswersLatency,
		RefusesCut: row.RefusesCut, RefusesClosedOwner: row.RefusesClosedOwner,
		AbsentFields: row.AbsentFields, DelegationRead: row.DelegationRead,
	}
}

// policy is the Policy the route file's declaration states, with the facts its /api/v1 pattern
// decides read off the pattern as v1Route reads them.
func (declaration routeDecl) policy() Policy {
	policy := Policy{
		Auth: declaration.Auth, Sight: declaration.Sight, OAuthScopes: declaration.OAuthScopes, OAuthAlternative: declaration.OAuthAlternative, Read: declaration.Read,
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
	}
	if strings.Contains(declaration.Pattern, "{session_id}") {
		policy.SessionPath = "session_id"
	}
	return policy
}

// admitsDelegation reports whether a delegation-only token gets past the limited-token gate of a
// route under p served at method: a read as its session, a computation read the route grants, or
// a text answer operation, which the delegation checks then hold to its own project and thread.
func (p Policy) admitsDelegation(method string) bool {
	return p.CallerIntrospection || p.Delegation != "" || p.DelegationRead ||
		(method == http.MethodGet && p.Read.Writes == ReadWritesNothing)
}

// routeFromPolicy is the apiRoute of a route served at method and pattern, the whole pattern it is
// mounted at, under policy p, with its query, its body and the Go type of its success answer: every
// fact the chain reads of it, before applyApprovePolicy stamps the approve-only admission and
// applyDelegationPolicy the delegation grant. Its handler, description, successor and keyed hooks
// are the declaration's own and no part of it.
func routeFromPolicy(method, pattern string, p Policy, query any, body requestBody, out reflect.Type) apiRoute {
	row := routeRow{
		Method: method, Pattern: pattern, Auth: p.Auth, Sight: p.Sight, VariesOnAsks: p.VariesOnAsks,
		Versions: p.Versions, OfINFRA979: p.OfINFRA979, Resource: p.Resource, Kind: p.Kind,
		Key: p.Key, TimeFields: p.TimeFields, Position: p.Position, CrossProject: p.CrossProject,
		Query: query, Body: body, Refusals: p.Refusals, List: p.List, OAuthScopes: p.OAuthScopes, OAuthAlternative: p.OAuthAlternative,
		AdminsReach: p.AdminsReach, AccessAccountsReach: p.AccessAccountsReach,
		Authorities: p.Authorities, CreatesCredential: p.CreatesCredential,
		CreatesCredentialStates: p.CreatesCredentialStates, Scope: p.Scope, ProjectOf: p.ProjectOf,
		SessionPath: p.SessionPath, IDs: p.IDs, Read: p.Read, CallerIntrospection: p.CallerIntrospection,
		CLI: p.CLI, NoCommand: p.NoCommand, DataChecks: p.DataChecks, BodyLimit: p.BodyLimit,
		RefusesClosedOwner: p.RefusesClosedOwner, NoRequestKey: p.NoRequestKey, NoSession: p.NoSession, Resumes: p.Resumes,
		AnswerHoldsSecret: p.AnswerHoldsSecret, DocumentOwner: p.DocumentOwner, Freshness: p.Freshness,
		Deadline: p.Deadline, StatusChangeForm: p.StatusChangeForm, AnswersLatency: p.AnswersLatency,
		RefusesCut: p.RefusesCut, AbsentFields: p.AbsentFields, DelegationRead: p.DelegationRead,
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

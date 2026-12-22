package api

import (
	"fmt"
	"net/http"
	"reflect"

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
	// Authorities are the scopes one value of a request needs beside OAuthScopes (R1.8).
	Authorities []AuthorityRule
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
	// SeenTarget is what the route's path names that withinSeenTarget holds to what its caller
	// sees.
	SeenTarget SeenTarget
	// DocumentPath is the document the route's path names that withinSeenDocument holds to the
	// projects its caller reads.
	DocumentPath DocumentPath
	// AbsentFields are the members an answer at a past time can leave out, each a JSON Pointer
	// with its reason, which the as_of layer and the description read.
	AbsentFields []asof.AbsentField
}

// Freshness is how fresh a route's answer must be. Its zero value is every route's today.
type Freshness int

// Deadline is how long a route's request may run. Its zero value is every route's today.
type Deadline int

// SeenTarget is what a route's path names that withinSeenTarget holds to what its caller sees, so
// that one its caller does not see answers as one that does not exist. Its zero value is a route
// the layer does not hold.
type SeenTarget int

const (
	// SeenNothing is a route withinSeenTarget does not hold.
	SeenNothing SeenTarget = iota
	// SeenCommentIssue is the issue a comment's create names by its {key}.
	SeenCommentIssue
	// SeenAsk is the ask its {id} names; a missing one gets the route's IDs answer.
	SeenAsk
	// SeenThread is the thread its {id} names by its root, an ask's id where it names an ask; a
	// missing one gets 204, since the route writes nothing for a thread its caller holds no row of.
	SeenThread
	// SeenMarkedAsk is the ask, or its thread, that a mark names by its {kind} and {id}; a missing
	// one gets the 404 of its kind.
	SeenMarkedAsk
)

// DocumentPath is the document a route's path names that withinSeenDocument holds to the projects
// its caller reads, and what the route answers for one that does not exist. Its zero value is a
// route that names none.
type DocumentPath int

const (
	// DocumentPathNone is a route whose path names no document.
	DocumentPathNone DocumentPath = iota
	// DocumentByID is the stored document its {id} names, which the handler reads by that id; a
	// missing one gets the route's IDs answer.
	DocumentByID
	// DocumentRoom is the live room of the document its {id} names, which a test hook reads in this
	// process's memory; a missing one gets the route's IDs answer.
	DocumentRoom
	// DocumentMark is the document a mark names by its {kind} and {id}, which the handler holds to
	// exist by that id; a missing one gets the route's IDs answer.
	DocumentMark
	// DocumentsOfIssue is the documents of the issue its {key} names; a missing issue gets
	// ISSUE_NOT_FOUND.
	DocumentsOfIssue
	// DocumentsOfProject is the documents of the project its {key} names; a missing project gets
	// PROJECT_NOT_FOUND.
	DocumentsOfProject
	// DocumentOfIssueBySlug is the document its {slug} names among the documents of the issue its
	// {key} names; a missing one gets the refusal of a slug the issue holds no document under.
	DocumentOfIssueBySlug
	// DocumentOfProjectBySlug is the document its {slug} names among the documents of the project
	// its {key} names; a missing one gets the refusal of a slug the project holds no document under.
	DocumentOfProjectBySlug
	// DocumentsOfIssueListed is the documents of the issue its {key} names, listed: an issue that
	// does not exist lists none.
	DocumentsOfIssueListed
	// DocumentOfIssueNotHeld is the document its {slug} names among the documents of the issue its
	// {key} names, refused ARTIFACT_NOT_FOUND naming both where no row holds it.
	DocumentOfIssueNotHeld
)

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
// module default may set one, since each decides who a route admits, SeenTarget and DocumentPath
// what it shows a caller of a private project, or, NoRequestKey, whether register keys it, and the
// approve-only admission comes from the approve list alone.
var operationOnlyFields = []string{
	"Auth", "OAuthScopes", "Read", "Scope", "CallerIntrospection", "ResultsScope",
	"ApproveOnly", "ApproveState", "ApproveApprovalAsks", "NoRequestKey",
	"Delegation", "DelegationState", "DelegationRead", "SeenTarget", "DocumentPath",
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

// policy is the Policy the row states.
func (row routeRow) policy() Policy {
	return Policy{
		Auth: row.Auth, OAuthScopes: row.OAuthScopes, Authorities: row.Authorities, Read: row.Read,
		Scope: row.Scope, ProjectOf: row.ProjectOf, SessionPath: row.SessionPath,
		DocumentOwner: row.DocumentOwner, IDs: row.IDs, CallerIntrospection: row.CallerIntrospection,
		CreatesCredential: row.CreatesCredential, CreatesCredentialStates: row.CreatesCredentialStates,
		VariesOnAsks: row.VariesOnAsks, BodyLimit: row.BodyLimit, NoRequestKey: row.NoRequestKey,
		Resumes: row.Resumes, AnswerHoldsSecret: row.AnswerHoldsSecret, Versions: row.Versions,
		OfINFRA979: row.OfINFRA979, Resource: row.Resource, Kind: row.Kind, Key: row.Key,
		TimeFields: row.TimeFields, Position: row.Position, CrossProject: row.CrossProject,
		List: row.List, Refusals: row.Refusals, CLI: row.CLI, NoCommand: row.NoCommand,
		DataChecks: row.DataChecks, Freshness: row.Freshness, Deadline: row.Deadline,
		StatusChangeForm: row.StatusChangeForm, AnswersLatency: row.AnswersLatency,
		RefusesCut: row.RefusesCut, RefusesClosedOwner: row.RefusesClosedOwner,
		AbsentFields: row.AbsentFields, DelegationRead: row.DelegationRead, SeenTarget: row.SeenTarget,
		DocumentPath: row.DocumentPath,
	}
}

// policy is the Policy the route file's declaration states.
func (declaration routeDecl) policy() Policy {
	return Policy{
		Auth: declaration.Auth, OAuthScopes: declaration.OAuthScopes, Read: declaration.Read,
		Scope: declaration.WriteClass, ProjectOf: declaration.ProjectOf, SessionPath: declaration.SessionPath,
		DocumentOwner: declaration.DocumentOwner, IDs: declaration.ID,
		ApproveOnly: declaration.ApproveOnly, ApproveState: declaration.ApproveState,
		ApproveApprovalAsks: declaration.ApproveApprovalAsks, ResultsScope: declaration.ResultsScope,
		Delegation: declaration.Delegation, DelegationState: declaration.DelegationState,
		CreatesCredential: declaration.CreatesCredential, VariesOnAsks: declaration.VariesOnAsks,
		BodyLimit: declaration.bodyLimit(), Resumes: declaration.Resumes,
		AnswerHoldsSecret: declaration.AnswerHoldsSecret, Freshness: declaration.Freshness,
		Deadline: declaration.Deadline, StatusChangeForm: declaration.StatusChangeForm,
		AnswersLatency: declaration.AnswersLatency, RefusesClosedOwner: declaration.RefusesClosedOwner,
		AbsentFields: declaration.AbsentFields, DelegationRead: declaration.DelegationRead,
		SeenTarget: declaration.SeenTarget, DocumentPath: declaration.DocumentPath,
	}
}

// admitsDelegation reports whether a delegation-only token gets past the limited-token gate of a
// route under p served at method: a read as its session, a computation read the route grants, or
// a text answer operation, which the delegation checks then hold to its own project and thread.
func (p Policy) admitsDelegation(method string) bool {
	return p.CallerIntrospection || p.Delegation != "" || p.DelegationRead ||
		(method == http.MethodGet && p.Read.Writes == ReadWritesNothing)
}

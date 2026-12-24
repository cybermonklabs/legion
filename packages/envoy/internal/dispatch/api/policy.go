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
	Auth                    Auth
	OAuthScopes             Scopes
	OAuthAlternative        ScopeRule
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
	Judge                   *JudgeAdmission
	PublisherReads          bool
	ServiceAccounts         ServiceList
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
	List                    ListBounds
	Refusals                []apicode.Refusal
	CLI                     []CLIBinding
	NoCommand               string
	DataChecks              []DataCheck
	Freshness               Freshness
	Deadline                Deadline
	StatusChangeForm        bool
	AnswersLatency          bool
	RefusesCut              bool
	RefusesClosedOwner      bool
	SeenTarget              SeenTarget
	DocumentPath            DocumentPath
	AbsentFields            []asof.AbsentField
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
// its caller reads. Its zero value is a route whose path names none.
type DocumentPath int

const (
	// DocumentPathNone is a route whose path names no document.
	DocumentPathNone DocumentPath = iota
	// DocumentByID is the stored document its {id} names, which the handler reads by that id.
	DocumentByID
	// DocumentRoom is the live room of the document its {id} names, which a test hook reads in this
	// process's memory rather than by a read of the stored document.
	DocumentRoom
	// DocumentMark is the document a mark names by its {kind} and {id}, which the handler holds to
	// exist by that id.
	DocumentMark
)

// ServiceList names the service-account setting whose subjects a verified service-account token
// may call a route as (servesServiceToken). Its zero value names none, so while any setting names
// a subject, such a token is refused on the route.
type ServiceList int

const (
	// ServiceListNone is a route no service-account setting admits.
	ServiceListNone ServiceList = iota
	// ServiceListProjectRepositoryReaders is DISPATCH_PROJECT_REPOSITORY_READERS.
	ServiceListProjectRepositoryReaders
	// ServiceListAccessAccounts is DISPATCH_ACCESS_ACCOUNTS.
	ServiceListAccessAccounts
	// ServiceListPrivacyStores is DISPATCH_PRIVACY_STORES, whose routes admit only a listed
	// store's token even while no setting names a subject.
	ServiceListPrivacyStores
	// ServiceListSessionMoveConsumers is DISPATCH_SESSION_MOVE_CONSUMERS.
	ServiceListSessionMoveConsumers
	serviceListCount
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
	"Auth", "Sight", "AdminsReach", "AccessAccountsReach", "PrivacyStoresReach", "OAuthScopes", "OAuthAlternative", "Read", "Scope", "CallerIntrospection", "ResultsScope",
	"Judge", "PublisherReads", "ServiceAccounts",
	"ApproveOnly", "ApproveState", "ApproveApprovalAsks", "NoRequestKey",
	"Delegation", "DelegationState", "DelegationRead", "SeenTarget", "DocumentPath",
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
	return Policy{
		Auth: row.Auth, Sight: row.Sight, AdminsReach: row.AdminsReach, AccessAccountsReach: row.AccessAccountsReach, PrivacyStoresReach: row.PrivacyStoresReach,
		OAuthScopes: row.OAuthScopes, OAuthAlternative: row.OAuthAlternative, Authorities: row.Authorities, Read: row.Read,
		Scope: row.Scope, ProjectOf: row.ProjectOf, SessionPath: row.SessionPath,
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
		SeenTarget: row.SeenTarget, DocumentPath: row.DocumentPath,
		Judge: row.Judge, PublisherReads: row.PublisherReads, ServiceAccounts: row.ServiceAccounts,
	}
}

func (declaration routeDecl) policy() Policy {
	return Policy{
		Auth: declaration.Auth, Sight: declaration.Sight, OAuthScopes: declaration.OAuthScopes, OAuthAlternative: declaration.OAuthAlternative, Read: declaration.Read,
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
		Judge: declaration.Judge, SeenTarget: declaration.SeenTarget, DocumentPath: declaration.DocumentPath,
	}
}

func (p Policy) admitsDelegation(method string) bool {
	return p.CallerIntrospection || p.Delegation != "" || p.DelegationRead ||
		(method == http.MethodGet && p.Read.Writes == ReadWritesNothing)
}

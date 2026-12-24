// Package apiroute defines the route declarations and HTTP callbacks that
// Dispatch handlers share with the composition package.
package apiroute

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type Auth string

const (
	AuthPublic  Auth = "public"
	AuthAny     Auth = "any"
	AuthBearer  Auth = "bearer"
	AuthBrowser Auth = "browser"
)

type Sight int

const (
	SightUnset Sight = iota
	SightPath
	SightFiltered
	SightUntilPrivate
	SightOpenOnly
	SightOwn
	SightDeployment
	SightProjectSettings
)

type ReadWrites int

const (
	ReadWritesUnset ReadWrites = iota
	ReadWritesNothing
	ReadWritesState
)

type AsOfKind int

const (
	AsOfUnset AsOfKind = iota
	AsOfAnswers
	AsOfNoHistory
	AsOfCaller
	AsOfMemberReads
)

type ReadEntry struct {
	Writes         ReadWrites
	RefuseReadOnly bool
	WriteNote      string
	AsOf           AsOfKind
	AtACut         string
}

var ReadNoHistory = ReadEntry{Writes: ReadWritesNothing, AsOf: AsOfNoHistory}

type Versions int

const OnlyV2 Versions = 1

type ResourceKind string

const (
	KindCollection  ResourceKind = "collection"
	KindLog         ResourceKind = "log"
	KindItem        ResourceKind = "item"
	KindSingleton   ResourceKind = "singleton"
	KindState       ResourceKind = "state"
	KindReport      ResourceKind = "report"
	KindComputation ResourceKind = "computation"
	KindBytes       ResourceKind = "bytes"
	KindStream      ResourceKind = "stream"
)

type PositionType string

const (
	PositionInteger   PositionType = "integer"
	PositionTimeAndID PositionType = "time,id"
)

type PositionField struct {
	Field string
	Type  PositionType
}

type ListBounds struct {
	Default int
	Max     int
	Whole   bool
	Counts  bool
}

type BodyKind int

const (
	BodyNone BodyKind = iota
	BodyJSON
	BodyUpload
	BodyStateUnion
	BodyKindUnion
	BodyBytes
)

type RequestBody struct {
	Kind        BodyKind
	Type        any
	Arms        map[string]any
	Optional    bool
	Opaque      string
	TextChecked bool
	Sensitive   bool
}

type Answer struct {
	Status      int
	Body        any
	Advice      any
	OtherAdvice []any
}

type Shape struct {
	Status             int
	Response           any
	Headers            map[string]string
	Nullable           bool
	Also               []Answer
	Request            any
	OptionalRequest    bool
	Multipart          bool
	Params             any
	Advice             any
	OtherAdvice        []any
	Refusals           []Answer
	Opaque             string
	OpaqueContentTypes []string
	OpaqueRequest      string
	NoETag             string
	TaggedAtV1         string
}

type ScopeSet []string

type ScopeRule uint8

func (rule ScopeRule) String() string {
	if rule == ControllerRule {
		return "controller"
	}
	return ""
}

const (
	NoScopeRule ScopeRule = iota
	ControllerRule
)

type WriteScope string

const (
	ScopeProject       WriteScope = "project"
	ScopeSession       WriteScope = "session"
	ScopeDeployment    WriteScope = "deployment"
	ScopeProjectInBody WriteScope = "project-in-body"
	ScopeNoWrite       WriteScope = "no-write"
)

type RequestPart string

const (
	PartBody  RequestPart = "body"
	PartPath  RequestPart = "path"
	PartQuery RequestPart = "query"
)

type AuthorityWhere struct {
	In   RequestPart
	Name string
}

type AuthorityRule struct {
	Where       AuthorityWhere
	Value       string
	Absent      bool
	Scopes      ScopeSet
	Alternative ScopeRule
}

// String names what the rule holds a request to, for its refusal: `state answered`, `the member
// asked_of`, `waiting_on=me`.
func (rule AuthorityRule) String() string {
	switch {
	case rule.Where.In == PartQuery && rule.Absent:
		return "a read with no " + rule.Where.Name
	case rule.Where.In == PartQuery && rule.Value != "":
		return rule.Where.Name + "=" + rule.Value
	case rule.Where.In == PartQuery:
		return "the query key " + rule.Where.Name
	case rule.Value != "":
		return rule.Where.Name + " " + rule.Value
	}
	return "the member " + rule.Where.Name
}

type ProjectPath int

const (
	ProjectPathNone ProjectPath = iota
	ProjectPathIssue
	ProjectPathProject
	ProjectPathArtifact
	ProjectPathAsk
	ProjectPathComment
	ProjectPathMessage
	ProjectPathResult
	ProjectPathSession
	ProjectPathMarkedDocument
)

type IDRoute struct {
	Kind            string
	WithinIssue     bool
	Blocks          bool
	NotFound        apicode.Code
	NotFoundMessage string
	NoNotFound      bool
	BlockNotFound   apicode.Code
	Reason          string
}

// Row is a domain's declaration. The composition package adds mount and replay policy.
type Row struct {
	Method       string
	Pattern      string
	Auth         Auth
	Sight        Sight
	Description  string
	Handler      http.HandlerFunc
	VariesOnAsks bool
	Versions     Versions
	OfINFRA979   bool

	Resource     string
	Kind         ResourceKind
	Key          string
	TimeFields   []string
	Position     PositionField
	CrossProject bool

	Query    any
	Body     RequestBody
	Shape    Shape
	Refusals []apicode.Refusal
	List     ListBounds

	OAuthScopes             ScopeSet
	OAuthAlternative        ScopeRule
	Authorities             []AuthorityRule
	CreatesCredential       bool
	CreatesCredentialStates []string
	Scope                   WriteScope
	ProjectOf               ProjectPath
	AdminsReach             bool
	AccessAccountsReach     bool
	SessionPath             string
	IDs                     *IDRoute
	Read                    ReadEntry
	CallerIntrospection     bool
	DelegationRead          bool
	NoRequestKey            bool
	NoSession               bool
	ProjectScopedCallers    bool
}

type RequireAuthenticated func(http.ResponseWriter, *http.Request) bool
type WriteHandlerError func(http.ResponseWriter, *http.Request, error)
type WriteJSON func(http.ResponseWriter, int, any)
type RefusalPair func(*http.Request, apicode.Code) (string, int)
type Errorf func(apicode.Code, string, ...any) error
type LookupActor func(*http.Request) (model.Actor, bool, error)

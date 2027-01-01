package core

import (
	"encoding/json"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/goingtools"
	"github.com/sjawhar/envoy/internal/dispatch/platform/keyset"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type Versions int

const (
	OnlyV2 Versions = iota + 1
	OnlyInternal
)

func VersionPrefix(version ApiVersion) string {
	if version == ApiV2 {
		return "/api/v2"
	}
	return "/api/v1"
}

type Successor struct {
	Method  string
	Pattern string
	Query   string
	Path    map[string]string
	Deleted bool
	None    string
	Threads string
}

func SuccessorIs(method, target string, bindings ...string) Successor {
	pattern, query, _ := strings.Cut(target, "?")
	next := Successor{Method: method, Pattern: pattern, Query: query}
	for _, binding := range bindings {
		name, value, _ := strings.Cut(binding, "=")
		if next.Path == nil {
			next.Path = map[string]string{}
		}
		next.Path[name] = value
	}
	return next
}

func DeletedFor(method, target string, bindings ...string) Successor {
	next := SuccessorIs(method, target, bindings...)
	next.Deleted = true
	return next
}

func (next Successor) WhenNone(pattern string) Successor {
	next.None = pattern
	return next
}

// ThreadsAt names the route that answers ?order=activity of a list whose other forms next answers.
func (next Successor) ThreadsAt(pattern string) Successor {
	next.Threads = pattern
	return next
}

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

func (bounds ListBounds) Limits() (least, fallback, most int) {
	least, fallback, most = 1, bounds.Default, bounds.Max
	if bounds.Counts {
		least = 0
	}
	if bounds == (ListBounds{}) {
		fallback, most = DefaultListLimit, MaxListLimit
	}
	return least, fallback, most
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
	Arms        map[string]reflect.Type
	Optional    bool
	Opaque      string
	TextChecked bool
	Sensitive   bool
}

type BodyLimit struct {
	Bytes   int64
	Code    apicode.Code
	Message string
}

var (
	jsonBodyLimit   = BodyLimitOf(MaxJSONRequestBytes, ErrJSONTooLarge)
	UploadBodyLimit = BodyLimitOf(KeyedBodyMax, ErrUploadTooLarge)
)

func BodyLimitOf(bytes int64, tooLarge *apicode.Refused) BodyLimit {
	return BodyLimit{Bytes: bytes, Code: tooLarge.Code, Message: tooLarge.Message}
}

func BodyLimitRefusal(limit BodyLimit) *apicode.Refused {
	switch {
	case limit.Code.IsZero():
		return nil
	case limit == UploadBodyLimit:
		return ErrUploadTooLarge
	}
	return Errorf(limit.Code, "%s", limit.Message)
}

type RequestPart string

const (
	PartBody RequestPart = "body"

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
	Anyone      bool
	Scopes      Scopes
	Alternative ScopeRule
}

// AnyoneChanges states of each field of a body that a caller whom the row admits may change it,
// whatever the scopes of its token are.
func AnyoneChanges(fields ...string) []AuthorityRule {
	rules := make([]AuthorityRule, 0, len(fields))
	for _, field := range fields {
		rules = append(rules, AuthorityRule{Where: AuthorityWhere{In: PartBody, Name: field}, Anyone: true})
	}
	return rules
}

// resolver the project check calls (withinProjectScope, projectResolver): the project of the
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
)

type DocumentOwnerKind int

const (
	DocumentOwnerNone DocumentOwnerKind = iota
	DocumentOwnerIssue
	DocumentOwnerProject
)

type RouteRow struct {
	Method       string
	Pattern      string
	Caller       CallerRule
	Sight        SightClassForAPI
	OwnerRules   []store.OwnerRule
	Description  string
	Handler      http.HandlerFunc
	VariesOnAsks bool
	Versions     routeVersions
	Internal     InternalAddress
	OfINFRA979   bool

	Resource     string
	Kind         resourceKind
	Key          string
	TimeFields   []string
	Position     PositionFieldForAPI
	CrossProject bool

	Query       any
	Body        RequestBodyForAPI
	Shape       RouteShape
	Refusals    []apicode.Refusal
	RefusalForm RefusalForm
	List        ListBoundsForAPI
	Orders      []keyset.Order
	OwnPage     OwnPage

	Authorities             []AuthorityRuleForAPI
	CreatesCredential       bool
	CreatesCredentialStates []string
	Scope                   writeScope
	WritesContent           bool
	ProjectOf               ProjectPathForAPI
	HidesRow                func(id string) error
	AdminsReach             bool
	AccessAccountsReach     bool
	PrivacyStoresReach      bool
	SessionPath             string
	IDs                     *IdRoute
	Read                    ReadEntry
	CallerIntrospection     bool
	ApproveOnly             bool
	ApproveStates           []string
	ApproveApprovalAsks     bool
	Delegation              DelegationWriteForAPI
	DelegationState         string
	DelegationRead          bool
	Judge                   *JudgeAdmission
	PublisherReads          bool
	ResultsScope            bool
	DeploysScope            bool
	TargetsPathIssue        bool
	SendsOnLaterPost        bool
	OutsideTeam             OutsideTeam

	CLI        []CliBinding
	NoCommand  string
	DataChecks []dataCheck

	BodyLimit              RouteBodyLimit
	RefusesClosedOwner     bool
	NoRequestKey           bool
	RequiresRequestKey     bool
	NoWriteRecipients      bool
	NoSession              bool
	AuthorizeBeforeRun     func(http.ResponseWriter, *http.Request) bool
	AuthorizeRequestKey    func(http.ResponseWriter, *http.Request) bool
	AuthorizeStoredSuccess func(http.ResponseWriter, *http.Request, []byte) bool
	WithholdsStoredSuccess func(*http.Request, []byte) (bool, error)
	ProjectScopedCallers   bool
	OwnProjectOnly         bool
	Replay                 KeyedReplay
	Reread                 keyedReread
	Resumes                bool
	RefuseKey              func(*Server, http.ResponseWriter, *http.Request, error, json.RawMessage)
	KeyedFor               func(*http.Request) (KeyedRoute, bool)
	AnswerHoldsSecret      bool
	CacheControl           string
	DocumentOwner          DocumentOwnerKindForAPI
	StatusChangeForm       bool
	RefusesCut             bool
	AbsentFields           []asof.AbsentField
	Freshness              Freshness
	Deadline               time.Duration
	GoingExempt            string

	By     CaseChoice
	Cases  Cases
	DryRun Cases
}

func (row RouteRow) BodyLimitForAPI() RouteBodyLimit {
	switch {
	case !row.BodyLimit.Code.IsZero():
		return row.BodyLimit
	case row.Body.Kind == BodyUpload:
		return UploadBodyLimit
	default:
		return jsonBodyLimit
	}
}

type ApiRoute struct {
	RouteRow  `dispatch:"private"`
	Version   ApiVersion
	Successor Successor
	TestHook  TestHookMark
	Entries   []CaseEntry `json:"-" dispatch:"private"`

	CaseOf goingtools.Address `json:"-" dispatch:"private"`

	StoresNothing bool       `json:"-" dispatch:"private"`
	Columns       bool       `json:"-" dispatch:"private"`
	OfRow         RowAddress `json:"-" dispatch:"private"`
	Called        RowAddress `json:"-" dispatch:"private"`
	SwitchReads   string     `json:"-" dispatch:"private"`
	Ref           RouteRef   `json:"-" dispatch:"private"`
	HandlerKey    HandlerKey `json:"-" dispatch:"private"`
}

func (route ApiRoute) ShapeForAPI() RouteShape {
	shape := route.Shape
	if ReportsWriteRecipients(route) {
		if shape.Status == http.StatusNoContent {
			shape.Also = append(slices.Clone(shape.Also), RouteAnswer{Status: http.StatusOK, Body: writeEmptyResponse{}})
		}
	}
	if !route.Columns {
		return shape
	}
	shape.Params = route.Query
	switch route.Body.Kind {
	case BodyJSON, BodyUpload:
		shape.Request = route.Body.Type
		shape.Multipart = route.Body.Kind == BodyUpload
	case BodyBytes:
		shape.OpaqueRequest = route.Body.Opaque
	}
	shape.OptionalRequest = route.Body.Optional
	return shape
}

func (declaration RouteDecl) BodyLimitForAPI() RouteBodyLimit {
	if !declaration.BodyLimit.Code.IsZero() {
		return declaration.BodyLimit
	}
	return jsonBodyLimit
}

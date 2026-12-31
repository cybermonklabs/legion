package core

import (
	"encoding/json"
	"net/http"
	"reflect"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type Versions int

const (
	OnlyV2 Versions = iota + 1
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
	UploadBodyLimit = BodyLimitOf(keyedBodyMax, ErrUploadTooLarge)

	MarkdownRoundTripBodyLimit = BodyLimitOf(MarkdownRoundTripLimit, ErrMarkdownRoundTripTooLarge)
	FileRoundTripBodyLimit     = BodyLimitOf(FileRoundTripLimit, ErrFileRoundTripTooLarge)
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
	Scopes      Scopes
	Alternative ScopeRule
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
	ProjectPathMarkedDocument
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
	// the limited-token gate (refuseLimitedToken) lets a results-only, an approve-only, a read-only
	CallerIntrospection bool
	DelegationRead      bool
	Judge               *JudgeAdmission
	PublisherReads      bool
	DeploysScope        bool
	TargetsPathIssue    bool
	SendsOnLaterPost    bool
	OutsideTeam         OutsideTeam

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
	ProjectScopedCallers   bool
	OwnProjectOnly         bool
	Replay                 KeyedReplay
	Reread                 keyedReread
	Resumes                bool
	RefuseKey              func(*Server, http.ResponseWriter, *http.Request, error, json.RawMessage)
	KeyedFor               func(*http.Request) (KeyedRoute, bool)
	AnswerHoldsSecret      bool
	CacheControl           string
	DocumentOwner          documentOwnerKind
	StatusChangeForm       bool
	RefusesCut             bool
	AbsentFields           []asof.AbsentField
	Freshness              Freshness
	Deadline               Deadline
	GoingExempt            string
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
	// /api/v2. The limited-token gate (refuseLimitedToken) refuses it on every route of both
	ResultsScope bool
	// (refuseLimitedToken) refuses an approve-only token on every other route of both versions
	ApproveOnly bool
	// past refuseLimitedToken on such a route and is held to these states once the decoder has
	ApproveStates       []string
	ApproveApprovalAsks bool
	Delegation          DelegationWriteForAPI
	DelegationState     string
	TestHook            bool
	StoresNothing       bool       `json:"-" dispatch:"private"`
	Columns             bool       `json:"-" dispatch:"private"`
	Ref                 RouteRef   `json:"-" dispatch:"private"`
	HandlerKey          HandlerKey `json:"-" dispatch:"private"`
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
	if route.RefusalFormForAPI() == apirefusal.V2Problem && slices.ContainsFunc(route.Refusals, func(refusal apicode.Refusal) bool { return refusal.Code == apicode.ArtifactDeleted }) {
		shape.Refusals = append(slices.Clone(shape.Refusals), RouteAnswer{Status: apicode.ArtifactDeleted.Status(), Body: ArtifactDeletedBody{}})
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

func DocumentOwnerOf(pattern string) documentOwnerKind {
	switch {
	case addresses(pattern, "/api/v1/issues/{key}/artifacts/{slug}"):
		return DocumentOwnerIssue
	case addresses(pattern, "/api/v1/projects/{key}/artifacts/{slug}"):
		return DocumentOwnerProject
	}
	return DocumentOwnerNone
}

func V1Route(s *Server, declaration RouteDecl) ApiRoute {
	row := RouteRow{
		Method: declaration.Method, Pattern: declaration.Pattern, Caller: declaration.Caller, Sight: declaration.Sight, OwnerRules: declaration.OwnerRules,
		Description: declaration.Description,
		Scope:       declaration.WriteClass, WritesContent: declaration.WritesContent, Shape: declaration.Shape,
		IDs: declaration.ID, Read: declaration.Read, CreatesCredential: declaration.CreatesCredential,
		DelegationRead: declaration.DelegationRead, VariesOnAsks: declaration.VariesOnAsks, HidesRow: declaration.HidesRow, BodyLimit: declaration.BodyLimitForAPI(),
		RefusesClosedOwner: declaration.RefusesClosedOwner, Resumes: declaration.Resumes,
		Reread: declaration.Reread, AnswerHoldsSecret: declaration.AnswerHoldsSecret,
		StatusChangeForm: declaration.StatusChangeForm,
		AbsentFields:     declaration.AbsentFields, Freshness: declaration.Freshness, Deadline: declaration.Deadline,
		GoingExempt: declaration.GoingExempt, Judge: declaration.Judge, DeploysScope: declaration.DeploysScope,
		TargetsPathIssue: declaration.TargetsPathIssue, SendsOnLaterPost: declaration.SendsOnLaterPost, ProjectOf: ProjectPathOf(declaration.ProjectOf, declaration.Pattern),
	}
	switch {
	case declaration.HandlerKey != "":
		row.Handler = s.Deps.BoundHandlers[declaration.HandlerKey]
	case declaration.Handler != nil:
		row.Handler = s.bound(declaration.Handler)
	}
	if strings.Contains(row.Pattern, "{session_id}") {
		row.SessionPath = "session_id"
	}
	if declaration.Replay != nil {
		row.Replay = declaration.Replay(s)
	}
	row.RefuseKey = declaration.RefuseKey
	if authorize := declaration.AuthorizeStoredSuccess; authorize != nil {
		row.AuthorizeStoredSuccess = func(w http.ResponseWriter, r *http.Request, stored []byte) bool {
			return authorize(s, w, r, stored)
		}
	}
	row.DocumentOwner = DocumentOwnerOf(row.Pattern)
	if declaration.ResolvesQueryIDPrefix {
		row.Refusals = []apicode.Refusal{RefPrefixAmbiguousRefusal}
	}
	return ApiRoute{
		RouteRow: row, Version: ApiV1, Successor: declaration.Successor, ResultsScope: declaration.ResultsScope,
		HandlerKey: declaration.HandlerKey,
	}
}

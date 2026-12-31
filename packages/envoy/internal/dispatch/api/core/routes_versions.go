package core

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/platform/ownerrule"
	"github.com/sjawhar/envoy/internal/dispatch/platform/refusalform"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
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

var (
	jsonBodyLimit   = BodyLimitOf(MaxJSONRequestBytes, ErrJSONTooLarge)
	UploadBodyLimit = BodyLimitOf(keyedBodyMax, ErrUploadTooLarge)

	MarkdownRoundTripBodyLimit = BodyLimitOf(MarkdownRoundTripLimit, ErrMarkdownRoundTripTooLarge)
	FileRoundTripBodyLimit     = BodyLimitOf(FileRoundTripLimit, ErrFileRoundTripTooLarge)
)

func BodyLimitOf(bytes int64, tooLarge *apicode.Refused) routing.BodyLimit {
	return routing.BodyLimit{Bytes: bytes, Code: tooLarge.Code, Message: tooLarge.Message}
}

func BodyLimitRefusal(limit routing.BodyLimit) *apicode.Refused {
	switch {
	case limit.Code.IsZero():
		return nil
	case limit == UploadBodyLimit:
		return ErrUploadTooLarge
	}
	return Errorf(limit.Code, "%s", limit.Message)
}

type RouteRow struct {
	Method       string
	Pattern      string
	Caller       routing.Caller
	Sight        routing.SightClass
	OwnerRules   []ownerrule.Rule
	Description  string
	Handler      http.HandlerFunc
	VariesOnAsks bool
	Versions     routing.Versions
	Undecoded    bool

	Resource     string
	Kind         routing.ResourceKind
	Key          string
	TimeFields   []string
	Position     routing.PositionField
	CrossProject bool

	Query       any
	Body        routing.RequestBody
	Shape       RouteShape
	Refusals    []apicode.Refusal
	RefusalForm routing.RefusalForm
	List        routing.ListBounds

	Authorities             []routing.AuthorityRule
	CreatesCredential       bool
	CreatesCredentialStates []string
	Scope                   routing.WriteScope
	WritesContent           bool
	ProjectOf               routing.ProjectPath
	HidesRow                func(id string) error
	AdminsReach             bool
	AccessAccountsReach     bool
	PrivacyStoresReach      bool
	SessionPath             string
	IDs                     *routing.IDRoute
	Read                    routing.Read
	CallerIntrospection bool
	DelegationRead      bool
	Judge               *routing.JudgeAdmission
	PublisherReads      bool
	DeploysScope        bool
	TargetsPathIssue    bool
	SendsOnLaterPost    bool
	OutsideTeam         routing.OutsideTeam

	CLI        []routing.CLIBinding
	NoCommand  string
	DataChecks []routing.DataCheck

	BodyLimit              routing.BodyLimit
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
	DocumentOwner          routing.DocumentOwnerKind
	StatusChangeForm       bool
	AnswersLatency         bool
	RefusesCut             bool
	AbsentFields           []asof.AbsentField
	Freshness              routing.Freshness
	Deadline               routing.Deadline
	GoingExempt            string
}

func (row RouteRow) BodyLimitForAPI() routing.BodyLimit {
	switch {
	case !row.BodyLimit.Code.IsZero():
		return row.BodyLimit
	case row.Body.Kind == routing.BodyUpload:
		return UploadBodyLimit
	default:
		return jsonBodyLimit
	}
}

// ApiRoute is one route of the server at one version of the API. Replaces is the reference of the
// row of package api whose route a module's operation serves, and Hooks the lookups that the
// operation's binding gives its layers; a row has neither.
type ApiRoute struct {
	RouteRow  `dispatch:"private"`
	Version   ApiVersion
	Successor Successor
	ResultsScope bool
	ApproveOnly bool
	ApproveStates       []string
	ApproveApprovalAsks bool
	Delegation          routing.DelegationWrite
	DelegationState     string
	TestHook            bool
	StoresNothing       bool          `json:"-" dispatch:"private"`
	Columns             bool          `json:"-" dispatch:"private"`
	Ref                 RouteRef      `json:"-" dispatch:"private"`
	Replaces            RouteRef      `json:"-" dispatch:"private"`
	HandlerKey          HandlerKey    `json:"-" dispatch:"private"`
	Hooks               routing.Hooks `json:"-" dispatch:"private"`
}

func (route ApiRoute) ShapeForAPI() RouteShape {
	shape := route.Shape
	if ReportsWriteRecipients(route) {
		if shape.Status == http.StatusNoContent {
			shape.Also = append(slices.Clone(shape.Also), routing.StatusBody{Status: http.StatusOK, Body: writeEmptyResponse{}})
		}
	}
	if !route.Columns {
		return shape
	}
	if route.RefusalFormForAPI() == refusalform.V2Problem && slices.ContainsFunc(route.Refusals, func(refusal apicode.Refusal) bool { return refusal.Code == apicode.ArtifactDeleted }) {
		shape.Refusals = append(slices.Clone(shape.Refusals), routing.StatusBody{Status: apicode.ArtifactDeleted.Status(), Body: ArtifactDeletedBody{}})
	}
	shape.Params = route.Query
	switch route.Body.Kind {
	case routing.BodyJSON, routing.BodyUpload:
		shape.Request = route.Body.Type
		shape.Multipart = route.Body.Kind == routing.BodyUpload
	case routing.BodyBytes:
		shape.OpaqueRequest = route.Body.Opaque
	}
	shape.OptionalRequest = route.Body.Optional
	return shape
}

func (declaration RouteDecl) BodyLimitForAPI() routing.BodyLimit {
	if !declaration.BodyLimit.Code.IsZero() {
		return declaration.BodyLimit
	}
	return jsonBodyLimit
}

func DocumentOwnerOf(pattern string) routing.DocumentOwnerKind {
	switch {
	case addresses(pattern, "/api/v1/issues/{key}/artifacts/{slug}"):
		return routing.DocumentOwnerIssue
	case addresses(pattern, "/api/v1/projects/{key}/artifacts/{slug}"):
		return routing.DocumentOwnerProject
	}
	return routing.DocumentOwnerNone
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
		StatusChangeForm: declaration.StatusChangeForm, AnswersLatency: declaration.AnswersLatency,
		AbsentFields: declaration.AbsentFields, Freshness: declaration.Freshness, Deadline: declaration.Deadline,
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

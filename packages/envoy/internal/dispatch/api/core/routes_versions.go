package core

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/platform/ownerrule"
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

var (
	jsonBodyLimit   = BodyLimitOf(MaxJSONRequestBytes, ErrJSONTooLarge)
	UploadBodyLimit = BodyLimitOf(KeyedBodyMax, ErrUploadTooLarge)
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
	Internal     InternalAddress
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
	CallerIntrospection     bool
	ApproveOnly             bool
	ApproveStates           []string
	ApproveApprovalAsks     bool
	Delegation              routing.DelegationWrite
	DelegationState         string
	DelegationRead          bool
	Judge                   *routing.JudgeAdmission
	PublisherReads          bool
	ResultsScope            bool
	DeploysScope            bool
	TargetsPathIssue        bool
	SendsOnLaterPost        bool
	OutsideTeam             routing.OutsideTeam

	CLI        []routing.CLIBinding
	NoCommand  string
	DataChecks []routing.DataCheck

	BodyLimit              routing.BodyLimit
	RefusesClosedOwner     bool
	NoRequestKey           bool
	RequiresRequestKey     bool
	NoWriteRecipients      bool
	KeptAnswer             routing.KeptAnswer
	NoSession              bool
	AuthorizeBeforeRun     func(http.ResponseWriter, *http.Request) bool
	AuthorizeRequestKey    func(http.ResponseWriter, *http.Request) bool
	AuthorizeStoredSuccess func(http.ResponseWriter, *http.Request, []byte) ([]byte, bool)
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
	DocumentOwner          routing.DocumentOwnerKind
	StatusChangeForm       bool
	RefusesCut             bool
	AbsentFields           []asof.AbsentField
	Freshness              routing.Freshness
	Deadline               time.Duration
	GoingExempt            string

	By     CaseChoice
	Cases  Cases
	DryRun Cases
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
	TestHook  TestHookMark
	Entries   []CaseEntry `json:"-" dispatch:"private"`

	StoresNothing bool          `json:"-" dispatch:"private"`
	Columns       bool          `json:"-" dispatch:"private"`
	OfRow         RowAddress    `json:"-" dispatch:"private"`
	Called        RowAddress    `json:"-" dispatch:"private"`
	SwitchReads   string        `json:"-" dispatch:"private"`
	Ref           RouteRef      `json:"-" dispatch:"private"`
	Hooks         routing.Hooks `json:"-" dispatch:"private"`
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

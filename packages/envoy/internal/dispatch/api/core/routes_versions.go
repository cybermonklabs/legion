package core

import (
	"net/http"
	"slices"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/platform/keyset"
	"github.com/sjawhar/envoy/internal/dispatch/platform/ownerrule"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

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
	Ended        routing.Ended
	Internal     InternalAddress
	Undecoded    bool

	Resource     string
	Kind         routing.ResourceKind
	Key          string
	TimeFields   []string
	Position     routing.PositionField
	CrossProject bool

	Query    any
	Body     routing.RequestBody
	Shape    RouteShape
	Refusals []apicode.Refusal
	List     routing.ListBounds
	Orders   []keyset.Order
	OwnPage  routing.OwnPage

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
	FullMembersOnly         bool
	OnRequestPool           bool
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
	DryRunKey               string
	Judge                   *routing.JudgeAdmission
	PublisherReads          bool
	ResultsScope            bool
	DeploysScope            bool
	TargetsPathIssue        bool
	OutsideTeam             routing.OutsideTeam

	CLI        []routing.CLIBinding
	NoCommand  string
	DataChecks []routing.DataCheck

	BodyLimit              routing.BodyLimit
	RefusesClosedOwner     bool
	NoRequestKey           bool
	SessionOwnsKey         bool
	RequiresRequestKey     bool
	SharedKeysOf           string
	NoWriteRecipients      bool
	KeptAnswer             routing.KeptAnswer
	NoSession              bool
	AuthorizeBeforeRun     func(http.ResponseWriter, *http.Request) bool
	AuthorizeRequestKey    func(http.ResponseWriter, *http.Request) bool
	AuthorizeStoredSuccess func(http.ResponseWriter, *http.Request, []byte) ([]byte, bool)
	WithholdsStoredSuccess func(*http.Request, []byte) (bool, error)
	KeepsDecision          func(r *http.Request, owner, key string) (bool, error)
	ProjectScopedCallers   bool
	OwnProjectOnly         bool
	Recovery               RecoveryRoute
	Reread                 keyedReread
	Resumes                bool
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

// ApiRoute is one route of the server at one version of the API. Hooks are the lookups that the binding
// of a module's operation gives its layers; a row has none.
type ApiRoute struct {
	RouteRow  `dispatch:"private"`
	Version   ApiVersion
	Successor Successor
	TestHook  TestHookMark
	Entries   []CaseEntry `json:"-" dispatch:"private"`

	// HumaReads says that Huma reads the route's request, behind every layer: the decoder then keeps what
	// the layers look at, and refuses no query.
	HumaReads     bool          `json:"-" dispatch:"private"`
	StoresNothing bool          `json:"-" dispatch:"private"`
	Columns       bool          `json:"-" dispatch:"private"`
	OfRow         RowAddress    `json:"-" dispatch:"private"`
	Called        RowAddress    `json:"-" dispatch:"private"`
	SwitchReads   string        `json:"-" dispatch:"private"`
	Ref           RouteRef      `json:"-" dispatch:"private"`
	Hooks         routing.Hooks `json:"-" dispatch:"private"`
}

// HasEnded reports whether the route has ended at the version it is served at.
func (route *ApiRoute) HasEnded() bool {
	ends := routing.EndedV1
	if route.Version == ApiV2 {
		ends = routing.EndedV2
	}
	return route.Ended&ends != 0 && !route.AtInternal()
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

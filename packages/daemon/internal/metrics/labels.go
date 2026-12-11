package metrics

// Label types distinguish the vocabularies accepted by recorders.
type Consumer string

const (
	ConsumerDispatch Consumer = "dispatch"
	ConsumerGitHub   Consumer = "github"
	ConsumerWake     Consumer = "wake"
)

type IntakeOutcome string

const (
	IntakeDelivered   IntakeOutcome = "delivered"
	IntakeFiltered    IntakeOutcome = "filtered"
	IntakeApplied     IntakeOutcome = "applied"
	IntakeRedelivered IntakeOutcome = "redelivered"
	IntakeGaveUp      IntakeOutcome = "gave_up"
)

type IntakeScope string

const (
	ScopeOwn     IntakeScope = "own"
	ScopeWatched IntakeScope = "watched"
	ScopeOther   IntakeScope = "other"
)

type StartKind string

const (
	StartCreate StartKind = "create"
	StartStart  StartKind = "start"
)

type StreamDirection string

const (
	StreamIn  StreamDirection = "in"
	StreamOut StreamDirection = "out"
)

type StreamKind string

const (
	StreamShim     StreamKind = "shim"
	StreamLauncher StreamKind = "launcher"
)

type (
	FrameClass      string
	SessionSide     string
	OutboxKind      string
	OutboxOutcome   string
	OutboxState     string
	Role            string
	TurnOutcome     string
	WakeOutcome     string
	Phase           string
	PodStage        string
	BootStage       string
	PodOutcome      string
	AdmissionHolder string
	AdmissionReason string
	StrandedReason  string
	RoutePattern    string
	HTTPStatus      string
	KubeVerb        string
	KubeResource    string
	GitHubApp       string
	Installation    string
	GitHubCaller    string
	GitHubBucket    string
)

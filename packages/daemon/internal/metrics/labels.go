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

const (
	SessionAgent    SessionSide = "agent"
	SessionLauncher SessionSide = "launcher"
)

const (
	OutboxDone   OutboxOutcome = "done"
	OutboxRetry  OutboxOutcome = "retry"
	OutboxGaveUp OutboxOutcome = "gave_up"
)

const (
	OutboxDue         OutboxState = "due"
	OutboxLeased      OutboxState = "leased"
	OutboxBackoff     OutboxState = "backoff"
	OutboxHeld        OutboxState = "held"
	OutboxAwaitingPod OutboxState = "awaiting_pod"
)

const (
	TurnEnded     TurnOutcome = "ended"
	TurnRefused   TurnOutcome = "refused"
	TurnPastBound TurnOutcome = "past_bound"
)

const (
	WakeRan   WakeOutcome = "ran"
	WakePaced WakeOutcome = "paced"
	WakeHeld  WakeOutcome = "held"
)

const (
	PodScheduled       PodStage = "scheduled"
	PodInitialized     PodStage = "initialized"
	PodContainersReady PodStage = "containers_ready"
	PodLauncherHello   PodStage = "launcher_hello"
)

const (
	BootPrompts   BootStage = "prompts"
	BootStore     BootStage = "store"
	BootConfig    BootStage = "config"
	BootAppAuth   BootStage = "appauth"
	BootIntake    BootStage = "intake"
	BootLauncher  BootStage = "launcher"
	BootAdmission BootStage = "admission"
	BootOutbox    BootStage = "outbox"
	BootAPI       BootStage = "api"
)

const (
	PodStarted  PodOutcome = "started"
	PodFailed   PodOutcome = "failed"
	PodTimedOut PodOutcome = "timed_out"
)

const (
	HolderWorking AdmissionHolder = "working"
	HolderStopped AdmissionHolder = "stopped"
	HolderPerson  AdmissionHolder = "person"
	HolderIssue   AdmissionHolder = "issue"
	HolderIdle    AdmissionHolder = "idle"
)

const (
	WaitCap          AdmissionReason = "cap"
	WaitWaits        AdmissionReason = "waits"
	WaitHeldKey      AdmissionReason = "held_key"
	WaitTreeCleanup  AdmissionReason = "tree_cleanup"
	WaitNotResumable AdmissionReason = "not_resumable"
	WaitSignal       AdmissionReason = "signal"
	WaitTick         AdmissionReason = "tick"
	WaitP0Bound      AdmissionReason = "p0_bound"
	WaitRank         AdmissionReason = "rank"
)

const (
	StrandedPhaseWorker  StrandedReason = "phase_worker"
	StrandedAdmission    StrandedReason = "admission"
	StrandedReleasedWake StrandedReason = "released_wake"
	StrandedHeld         StrandedReason = "held"
)

const (
	KubeGet    KubeVerb = "get"
	KubeList   KubeVerb = "list"
	KubeWatch  KubeVerb = "watch"
	KubeCreate KubeVerb = "create"
	KubeUpdate KubeVerb = "update"
	KubePatch  KubeVerb = "patch"
	KubeDelete KubeVerb = "delete"
)

const (
	KubePods       KubeResource = "pods"
	KubeSecrets    KubeResource = "secrets"
	KubeSandboxes  KubeResource = "sandboxes"
	KubeServices   KubeResource = "services"
	KubePVCs       KubeResource = "persistentvolumeclaims"
	KubeEvents     KubeResource = "events"
	KubeConfigMaps KubeResource = "configmaps"
	KubeNamespaces KubeResource = "namespaces"
	KubeOther      KubeResource = "other"
)

const (
	GitHubCore    GitHubBucket = "core"
	GitHubGraphQL GitHubBucket = "graphql"
	GitHubOther   GitHubBucket = "other"
)

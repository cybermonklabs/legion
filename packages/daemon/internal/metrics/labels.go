package metrics

// These values name closed label vocabularies. Recorder signatures still take
// strings so existing callers can migrate independently.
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

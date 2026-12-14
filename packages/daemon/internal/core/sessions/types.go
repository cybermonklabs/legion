package sessions

import "github.com/sjawhar/legion/daemon/internal/core"

// Status is an issue's place in the workflow as the sessions core reads it.
type Status string

const (
	Workflow Status = "workflow"
	Backlog  Status = "backlog"
	Closed   Status = "closed"
)

// OpKind names an issue operation on its pod.
type OpKind string

const (
	OpNone    OpKind = ""
	OpPark    OpKind = "park"
	OpReplace OpKind = "replace"
)

// OpPhase is where an issue operation stands.
type OpPhase string

const (
	PhaseNone      OpPhase = ""
	PhaseDraining  OpPhase = "draining"
	PhaseFreezing  OpPhase = "freezing"
	PhaseSaving    OpPhase = "saving"
	PhaseThawing   OpPhase = "thawing"
	PhaseStopping  OpPhase = "stopping"
	PhaseReleasing OpPhase = "releasing"
	PhaseReleased  OpPhase = "released"
	PhaseRestoring OpPhase = "restoring"
	PhaseDropping  OpPhase = "dropping"
)

// Target is the physical pod an operation acts on, fixed when the operation leaves draining, so an
// executor can refuse to act on a pod that was replaced since.
type Target struct {
	Pod    string
	PodUID string
	Volume string
}

// SavedCopy is one working copy saved under a Legion-owned ref.
type SavedCopy struct {
	Copy   string
	Ref    string
	Commit string
}

type Op struct {
	Kind        OpKind
	Phase       OpPhase
	Epoch       int64
	Target      Target
	Admission   int64
	Effect      core.EffectID
	Attempts    int64
	RetryAt     core.Time
	DrainBy     core.Time
	Final       bool
	Frozen      bool
	Back        bool
	Then        OpKind
	Cause       string
	Manifest    []SavedCopy
	SaveTold    bool
	UnsavedTold bool
}

type Issue struct {
	Key          string
	Status       Status
	Admission    int64
	Rank         int64
	Owners       []string
	Pod          string
	PodUID       string
	Volume       string
	Drift        []string
	ReplaceAsked string
	Epoch        int64
	Op           Op
}

// Reasons an agent is wanted.
const (
	ReasonStep       = "step"
	ReasonMerger     = "merger"
	ReasonArchitect  = "architect"
	ReasonRetro      = "retro"
	ReasonCheck      = "check"
	ReasonController = "controller"
	ReasonNotice     = "notice"
)

type Want struct {
	Reason    string
	Ref       string
	PlanAgent string
	Head      string
}

// Proc is the agent's process as the core knows it. The words a person reads (starting, running,
// failed to start) are a projection of it.
type Proc string

const (
	ProcDown       Proc = "down"
	ProcWaiting    Proc = "waiting"
	ProcLaunching  Proc = "launching"
	ProcBooting    Proc = "booting"
	ProcRegistered Proc = "registered"
	ProcReady      Proc = "ready"
	ProcStopping   Proc = "stopping"
	ProcFailed     Proc = "failed"
)

// Launch modes of a start_session effect.
const (
	ModeSpawn   = "spawn"
	ModeFile    = "file"
	ModeByID    = "by_id"
	ModeByAgent = "by_agent"
	ModeFresh   = "fresh"
)

// When a requested replacement of a ready process happens.
const (
	ReplaceNow     = "now"
	ReplaceTurnEnd = "turn_end"
)

type Conversation struct {
	Session   string
	File      string
	PlanAgent string
	Profile   string
	Born      core.Time
}

type Replace struct {
	When   string
	Reason string
}

// Work is what the delivery core last told about an agent's work.
type Work struct {
	Busy   bool
	Owes   bool
	Queued bool
	Quiet  bool
}

// Why an agent is blocked from work and from notices.
const (
	BlockedBacklog     = "backlog"
	BlockedPaused      = "paused"
	BlockedTaskStopped = "task_stopped"
)

// Facts is what the sessions core tells the delivery core about an agent.
type Facts struct {
	Launch     int64
	Ready      bool
	Sendable   bool
	Recipient  bool
	Blocked    string
	Frozen     bool
	Controller bool
	Owner      string
	Owners     []string
	Waiting    bool
	Role       string
}

type Agent struct {
	Key               string
	Issue             string
	Role              string
	Backend           string
	Profile           string
	NoPlugin          bool
	Wants             []Want
	TaskStopped       bool
	Proc              Proc
	Launch            int64
	Pod               string
	Effect            core.EffectID
	Deadline          core.Time
	StopWhy           string
	Line              int64
	Recover           bool
	RetryAt           core.Time
	OwedSince         core.Time
	Failures          []core.Time
	Deaths            int64
	Failure           string
	FailureText       string
	Retries           int64
	Replace           Replace
	Conversation      Conversation
	Abandoned         Conversation
	AbandonedWhy      string
	Fresh             bool
	FreshWhy          string
	Mode              string
	LookupUnavailable bool
	ByAgentLaunch     int64
	InPlaceOfResume   bool
	Plugin            int64
	LaunchHead        string
	Ends              int64
	Work              Work
	Told              Facts
}

// Phases of a pod hold.
const (
	HoldStarting = "starting"
	HoldLoading  = "loading"
	HoldSettling = "settling"
)

type PodHold struct {
	Pod    string
	Agent  string
	Launch int64
	Phase  string
	Until  core.Time
}

// Wait is a worker's declared wait. Until is its obligation's time, which a re-open after a backlog
// or a pause opens with again; Episode is 0 while no obligation of it is open. Due says its time came
// while the agent was not wanted or was blocked: the agent is woken once it is wanted and unblocked.
type Wait struct {
	ID      string
	Agent   string
	Run     string
	Until   core.Time
	Due     bool
	Episode int64
}

// KindWait is the kind of the obligation a declared wait opens.
const KindWait = "wait"

// Pending is an effect whose result the core waits for.
type Pending struct {
	ID     core.EffectID
	Kind   EffectKind
	Begun  bool
	Cancel bool
}

type State struct {
	Now         core.Time
	Alarm       core.Time
	LastEffect  core.EffectID
	LastSeq     int64
	LastEpisode int64
	Paused      bool
	Issues      []Issue
	Agents      []Agent
	Holds       []PodHold
	Waits       []Wait
	RateTAT     core.Time
	ReplaceTAT  core.Time
	Pending     []Pending
}

type Limits struct {
	RegisterBound           core.Time
	ReadyBound              core.Time
	StopBound               core.Time
	StopRetry               core.Time
	ProbeInterval           core.Time
	LaunchFailureLimit      int64
	LaunchWindow            core.Time
	LaunchBackoff           core.Time
	LaunchBackoffDoublings  int64
	LaunchBackoffMax        core.Time
	ControllerRetryFirst    core.Time
	ControllerRetryMax      core.Time
	ControllerSessionMaxAge core.Time
	ControllerSessionEnds   int64
	PluginFloor             int64
	PodLoadBound            core.Time
	PodLoadSettle           core.Time
	RatePerMinute           int64
	RateBurst               int64
	RateExemptAfter         core.Time
	DrainBound              core.Time
	OpRetryFirst            core.Time
	OpRetryMax              core.Time
	ReplaceMaxOpen          int64
	ReplacePerMinute        int64
	BreakingDrift           []string
	StartWaitDrift          []string
}

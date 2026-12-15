package delivery

import "github.com/sjawhar/legion/daemon/internal/core"

// Activity is what the core last saw of a session's stream.
type Activity string

const (
	ActivityUnknown    Activity = "unknown"
	ActivityIdle       Activity = "idle"
	ActivityTurn       Activity = "turn"
	ActivityCompacting Activity = "compacting"
)

// Obs orders the frames of a session's stream: the connection's registration sequence for the
// launch, then the frame's number on that connection. 0 Conn names none.
type Obs struct {
	Conn  int64
	Frame int64
}

type RoleEntry struct {
	Role   string
	Given  int64
	Served int64
}

// Facts is what the sessions core last told about an agent.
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

// The words of Facts.Blocked: why the sessions core holds an agent from new work. "" is no block.
const (
	BlockedBacklog     = "backlog"
	BlockedPaused      = "paused"
	BlockedTaskStopped = "task_stopped"
)

// Work is what the delivery core tells the sessions core about an agent's work.
type Work struct {
	Busy   bool
	Owes   bool
	Queued bool
	Quiet  bool
}

// Session is an agent as the delivery core sees it. Activity and TurnBy live only in memory: a
// restart sets them to unknown and "".
type Session struct {
	Agent          string
	Known          bool
	Facts          Facts
	Launch         int64
	Up             bool
	Activity       Activity
	TurnBy         string
	Turn           int64
	TurnAt         core.Time
	LastStep       core.Time
	Seen           Obs
	Background     bool
	Asked          core.EffectID
	Compact        core.EffectID
	PromptFailures int64
	PromptRetires  int64
	EndToTell      string
	EndOOM         bool
	Abandoned      string
	Entries        []RoleEntry
	Needs          []string
	Told           Work
}

// Assignment is what a task asks of its worker, fixed when the task is ready.
type Assignment struct {
	Phase           string
	Generation      int64
	Entry           int64
	PlanTask        string
	PhaseAssignment bool
	Revision        int64
	StartAt         bool
	Adopts          bool
}

// Invocation is one prompt of a task to Oh My Pi, under one launch; its sends are the numbers from
// ID to LastSend. ID 0 names none open. RefusalTold marks the invocation whose refused start at the
// branch its owner was told of: a refusal again in it tells nothing.
type Invocation struct {
	ID          int64
	LastSend    int64
	Launch      int64
	Rendered    bool
	Digest      string
	Prepared    bool
	Accepted    bool
	SawStart    bool
	RefusalTold bool
}

// TaskPhase is where a task's next send stands.
type TaskPhase string

const (
	TaskQueued    TaskPhase = "queued"
	TaskRendering TaskPhase = "rendering"
	TaskPreparing TaskPhase = "preparing"
	TaskPrompting TaskPhase = "prompting"
	TaskAccepted  TaskPhase = "accepted"
	TaskRunning   TaskPhase = "running"
)

// Task is one task entry owed to an agent. Its ID stays the same across every send and resend.
// Withdrawn is the word its deliver obligations were mooted by, "" while it is owed.
type Task struct {
	ID             string
	Agent          string
	Seq            int64
	Run            string
	Role           string
	Entry          int64
	NewsOnly       bool
	Wait           string
	Assignment     Assignment
	Phase          TaskPhase
	Sends          int64
	Inv            Invocation
	Closed         int64
	Effect         core.EffectID
	Started        bool
	Doubt          bool
	SendAt         core.Time
	Deadline       core.Time
	ProviderErrors int64
	Interrupted    bool
	Note           string
	Withdrawn      core.Withdrawal
}

// NoticePhase is where a notice stands.
type NoticePhase string

const (
	NoticeWaiting    NoticePhase = "waiting"
	NoticePublishing NoticePhase = "publishing"
	NoticeAccepted   NoticePhase = "accepted"
)

// Attempt is one publish of a notice, to one recipient's launch. N 0 names none. Shown marks an
// attempt that a turn of that launch showed: the turn_ended of that launch carries its notice.
type Attempt struct {
	N          int64
	Recipient  string
	Launch     int64
	Effect     core.EffectID
	AcceptedAt core.Time
	Shown      bool
}

// Notice is a message owed to To. Telling marks a notice the composed step made to tell an
// obligation's owner; it is no obligation of its own.
type Notice struct {
	ID       string
	To       string
	Issue    string
	Seq      int64
	Route    string
	Phase    NoticePhase
	Attempt  Attempt
	Attempts int64
	RetryAt  core.Time
	Telling  bool
	Cause    string
}

// Kinds of the obligations the delivery core opens.
const (
	KindDeliver = "deliver"
	KindNotice  = "notice"
)

// Owed is the core's record of an obligation it opened and has not ended. Carrier is the task that
// carries a deliver obligation now, which a later task that supersedes it takes over.
type Owed struct {
	Kind    string
	Subject string
	Episode int64
	Carrier string
}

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
	Sessions    []Session
	Tasks       []Task
	Notices     []Notice
	Owed        []Owed
	Pending     []Pending
}

type RoleBound struct {
	Role  string
	Bound core.Time
}

type Limits struct {
	StartBound          core.Time
	DeliverBound        core.Time
	NoticeBound         core.Time
	TurnBound           core.Time
	ResultBound         core.Time
	ProbeInterval       core.Time
	PublishRetry        core.Time
	PromptFailureLimit  int64
	PromptRetireLimit   int64
	ProviderRetryFirst  core.Time
	ProviderRetryMax    core.Time
	StallBounds         []RoleBound
	ControllerTurnBound core.Time
}

// Work is the duration of the work limit b.
func (l Limits) Work(b core.Bound) core.Time {
	switch b {
	case core.StartBound:
		return l.StartBound
	case core.DeliverBound:
		return l.DeliverBound
	case core.NoticeBound:
		return l.NoticeBound
	}
	return 0
}

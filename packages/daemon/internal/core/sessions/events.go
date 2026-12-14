package sessions

import "github.com/sjawhar/legion/daemon/internal/core"

// EventKind names the kind of an Event; the field of that kind carries its payload.
type EventKind string

const (
	EventDesired         EventKind = "desired"
	EventIssueFacts      EventKind = "issue_facts"
	EventAdmitted        EventKind = "admitted"
	EventPauseSet        EventKind = "pause_set"
	EventReplacePod      EventKind = "replace_pod"
	EventDrift           EventKind = "drift"
	EventPodSeen         EventKind = "pod_seen"
	EventNeed            EventKind = "need"
	EventNoNeed          EventKind = "no_need"
	EventRetry           EventKind = "retry"
	EventWaitDeclared    EventKind = "wait_declared"
	EventWaitEnded       EventKind = "wait_ended"
	EventForget          EventKind = "forget"
	EventStopAsked       EventKind = "stop_asked"
	EventEnded           EventKind = "ended"
	EventPodEnded        EventKind = "pod_ended"
	EventInventory       EventKind = "inventory"
	EventStale           EventKind = "stale"
	EventRegistered      EventKind = "registered"
	EventRegisterRefused EventKind = "register_refused"
	EventReady           EventKind = "ready"
	EventBegin           EventKind = "begin"
	EventSpawned         EventKind = "spawned"
	EventStartRefused    EventKind = "start_refused"
	EventStopped         EventKind = "stopped"
	EventFrozen          EventKind = "frozen"
	EventThawed          EventKind = "thawed"
	EventSaved           EventKind = "saved"
	EventReleased        EventKind = "released"
	EventRestored        EventKind = "restored"
	EventDropped         EventKind = "dropped"
	EventReplace         EventKind = "replace"
	EventFail            EventKind = "fail"
	EventProgress        EventKind = "progress"
	EventWork            EventKind = "work"
	EventTick            EventKind = "tick"
	EventWorkPoint       EventKind = "work_point"
	EventRestart         EventKind = "restart"
	EventReleaseKept     EventKind = "release_kept"
)

type Event struct {
	Kind            EventKind
	At              core.Time
	Effect          core.EffectID
	Agent           string
	Desired         Desired
	IssueFacts      IssueFacts
	Admitted        Admitted
	Paused          bool
	ReplacePod      ReplacePod
	Drift           Drift
	PodSeen         PodSeen
	Need            Need
	Retry           Retry
	WaitDeclared    WaitDeclared
	WaitEnded       WaitEnded
	Asked           Asked
	Ended           Ended
	PodEnded        PodEnded
	Inventory       Inventory
	Stale           Stale
	Registered      Registered
	RegisterRefused RegisterRefused
	Ready           AgentLaunch
	Spawned         Spawned
	StartRefused    StartRefused
	Stopped         Stopped
	Frozen          Frozen
	Thawed          Thawed
	Saved           Saved
	Released        Released
	Restored        Restored
	Replace         ReplaceAsked
	Fail            Fail
	Work            Work
	WorkPoint       WorkPoint
	ReleaseKept     ReleaseKept
}

type Desired struct {
	Agent       string
	Issue       string
	Role        string
	Backend     string
	Profile     string
	NoPlugin    bool
	Wants       []Want
	TaskStopped bool
	Kept        Conversation
}

type IssueFacts struct {
	Issue  string
	Status Status
	Rank   int64
	Owners []string
	Pod    string
}

type Admitted struct {
	Issue     string
	Admission int64
}

type ReplacePod struct {
	Issue  string
	Reason string
}

type Drift struct {
	Issue  string
	PodUID string
	Kinds  []string
}

type PodSeen struct {
	Issue  string
	Pod    string
	PodUID string
	Volume string
}

// Need adds (need) or removes (no_need) the agent's want of kind notice for Ref.
type Need struct {
	Agent string
	Ref   string
}

type Retry struct {
	Agent string
	By    string
	Fresh bool
	Force bool
}

// WaitDeclared is a worker's wait for For milliseconds from the event's time.
type WaitDeclared struct {
	Wait  string
	Agent string
	Run   string
	For   core.Time
}

// Causes of a wait's end.
const (
	WaitEndedTask   = "task"
	WaitEndedNews   = "news"
	WaitEndedFresh  = "fresh"
	WaitEndedRunEnd = "run_end"
)

// WaitEnded ends the agent's wait: the wait named, or the agent's wait when Wait is "".
type WaitEnded struct {
	Agent string
	Wait  string
	Cause string
	Task  string
}

// Asked is a person's or the controller's request about one agent (forget, stop_asked).
type Asked struct {
	Agent string
	By    string
}

type Ended struct {
	Agent   string
	Launch  int64
	Cause   string
	OOM     bool
	Outside bool
}

type PodEnded struct {
	Pod   string
	Ended []Ended
}

type Process struct {
	Agent  string
	Launch int64
	Pod    string
	PodUID string
}

type Inventory struct {
	Complete bool
	Live     []Process
	Gone     []Process
}

// What a stale event says is stale.
const (
	StaleAddress = "address"
	StaleProfile = "profile"
)

type Stale struct {
	Agent  string
	Launch int64
	What   string
}

type Registered struct {
	Agent   string
	Launch  int64
	Session string
	File    string
	Profile string
	Plugin  int64
	Born    core.Time
}

// Causes of a refused registration.
const (
	RefusedAnotherSession = "another_session"
	RefusedNamesHeld      = "names_held"
	RefusedRefused        = "refused"
)

type RegisterRefused struct {
	Agent  string
	Launch int64
	Cause  string
}

type AgentLaunch struct {
	Agent  string
	Launch int64
}

type Spawned struct {
	Effect core.EffectID
	Pod    string
	PodUID string
}

// Facts a refused start reports; the core decides what each means.
const (
	FactSessionMissing         = "session_missing"
	FactResumeDirectoryUnknown = "resume_directory_unknown"
	FactLookupUnavailable      = "lookup_unavailable"
	FactNamesHeld              = "names_held"
	FactPromptTooLarge         = "prompt_too_large"
	FactStoreUnavailable       = "store_unavailable"
	FactLifecycleClosed        = "lifecycle_closed"
	FactPodAwaitsReplacement   = "pod_awaits_replacement"
	FactRefused                = "refused"
)

type StartRefused struct {
	Effect core.EffectID
	Fact   string
	Text   string
}

// Outcomes of a stop_session effect.
const (
	StopStopped = "stopped"
	StopAbsent  = "absent"
	StopRefused = "refused"
)

type Stopped struct {
	Effect  core.EffectID
	Outcome string
}

type Frozen struct {
	Effect core.EffectID
	OK     bool
	Cause  string
	Moved  bool
	Live   Target
}

// Thawed is the result of a thaw_pod; Moved says the executor found another pod than the target,
// the one it found being Live (Pod "" when none).
type Thawed struct {
	Effect core.EffectID
	Moved  bool
	Live   Target
}

type Saved struct {
	Effect   core.EffectID
	OK       bool
	Cause    string
	Manifest []SavedCopy
	Moved    bool
	Live     Target
}

// Outcomes of a release_pod effect.
const (
	ReleaseReleased = "released"
	ReleaseUnsaved  = "unsaved"
	ReleaseFailed   = "failed"
	ReleaseMoved    = "moved"
)

type Released struct {
	Effect  core.EffectID
	Outcome string
	Cause   string
	Live    Target
}

type Restored struct {
	Effect core.EffectID
	OK     bool
	Cause  string
	Pod    string
	PodUID string
	Volume string
}

// ReplaceAsked is the delivery core's request to replace a ready process.
type ReplaceAsked struct {
	Agent  string
	Launch int64
	When   string
	Reason string
}

// Fail is the delivery core's report that an agent failed for good.
type Fail struct {
	Agent  string
	Launch int64
	Cause  string
}

// WorkPoint is the work point of the obligation (Kind, Subject, Episode) this core opened, which the
// composed step sends before it tells any owner of it.
type WorkPoint struct {
	Kind    string
	Subject string
	Episode int64
}

// ReleaseKept is a person's or the controller's word, By, to release the volume issue's operation
// keeps for work no good save covers.
type ReleaseKept struct {
	Issue string
	By    string
}

func NewDesired(at core.Time, d Desired) Event {
	return Event{Kind: EventDesired, At: at, Desired: d}
}

func NewIssueFacts(at core.Time, f IssueFacts) Event {
	return Event{Kind: EventIssueFacts, At: at, IssueFacts: f}
}

func NewAdmitted(at core.Time, issue string, admission int64) Event {
	return Event{Kind: EventAdmitted, At: at, Admitted: Admitted{Issue: issue, Admission: admission}}
}

func NewPauseSet(at core.Time, paused bool) Event {
	return Event{Kind: EventPauseSet, At: at, Paused: paused}
}

func NewReplacePod(at core.Time, issue, reason string) Event {
	return Event{Kind: EventReplacePod, At: at, ReplacePod: ReplacePod{Issue: issue, Reason: reason}}
}

func NewDrift(at core.Time, d Drift) Event {
	return Event{Kind: EventDrift, At: at, Drift: d}
}

func NewPodSeen(at core.Time, p PodSeen) Event {
	return Event{Kind: EventPodSeen, At: at, PodSeen: p}
}

func NewNeed(at core.Time, agent, ref string) Event {
	return Event{Kind: EventNeed, At: at, Need: Need{Agent: agent, Ref: ref}}
}

func NewNoNeed(at core.Time, agent, ref string) Event {
	return Event{Kind: EventNoNeed, At: at, Need: Need{Agent: agent, Ref: ref}}
}

func NewRetry(at core.Time, r Retry) Event {
	return Event{Kind: EventRetry, At: at, Retry: r}
}

func NewWaitDeclared(at core.Time, w WaitDeclared) Event {
	return Event{Kind: EventWaitDeclared, At: at, WaitDeclared: w}
}

func NewWaitEnded(at core.Time, w WaitEnded) Event {
	return Event{Kind: EventWaitEnded, At: at, WaitEnded: w}
}

func NewForget(at core.Time, agent, by string) Event {
	return Event{Kind: EventForget, At: at, Asked: Asked{Agent: agent, By: by}}
}

func NewStopAsked(at core.Time, agent, by string) Event {
	return Event{Kind: EventStopAsked, At: at, Asked: Asked{Agent: agent, By: by}}
}

func NewEnded(at core.Time, e Ended) Event {
	return Event{Kind: EventEnded, At: at, Ended: e}
}

func NewPodEnded(at core.Time, p PodEnded) Event {
	return Event{Kind: EventPodEnded, At: at, PodEnded: p}
}

func NewInventory(at core.Time, i Inventory) Event {
	return Event{Kind: EventInventory, At: at, Inventory: i}
}

func NewStale(at core.Time, s Stale) Event {
	return Event{Kind: EventStale, At: at, Stale: s}
}

func NewRegistered(at core.Time, r Registered) Event {
	return Event{Kind: EventRegistered, At: at, Registered: r}
}

func NewRegisterRefused(at core.Time, r RegisterRefused) Event {
	return Event{Kind: EventRegisterRefused, At: at, RegisterRefused: r}
}

func NewReady(at core.Time, agent string, launch int64) Event {
	return Event{Kind: EventReady, At: at, Ready: AgentLaunch{Agent: agent, Launch: launch}}
}

func NewBegin(at core.Time, effect core.EffectID) Event {
	return Event{Kind: EventBegin, At: at, Effect: effect}
}

func NewSpawned(at core.Time, s Spawned) Event {
	return Event{Kind: EventSpawned, At: at, Spawned: s}
}

func NewStartRefused(at core.Time, r StartRefused) Event {
	return Event{Kind: EventStartRefused, At: at, StartRefused: r}
}

func NewStopped(at core.Time, effect core.EffectID, outcome string) Event {
	return Event{Kind: EventStopped, At: at, Stopped: Stopped{Effect: effect, Outcome: outcome}}
}

func NewFrozen(at core.Time, f Frozen) Event {
	return Event{Kind: EventFrozen, At: at, Frozen: f}
}

func NewThawed(at core.Time, t Thawed) Event {
	return Event{Kind: EventThawed, At: at, Thawed: t}
}

func NewSaved(at core.Time, s Saved) Event {
	return Event{Kind: EventSaved, At: at, Saved: s}
}

func NewReleased(at core.Time, r Released) Event {
	return Event{Kind: EventReleased, At: at, Released: r}
}

func NewRestored(at core.Time, r Restored) Event {
	return Event{Kind: EventRestored, At: at, Restored: r}
}

func NewDropped(at core.Time, effect core.EffectID) Event {
	return Event{Kind: EventDropped, At: at, Effect: effect}
}

func NewReplace(at core.Time, r ReplaceAsked) Event {
	return Event{Kind: EventReplace, At: at, Replace: r}
}

func NewFail(at core.Time, f Fail) Event {
	return Event{Kind: EventFail, At: at, Fail: f}
}

func NewProgress(at core.Time, agent string) Event {
	return Event{Kind: EventProgress, At: at, Agent: agent}
}

func NewWork(at core.Time, agent string, w Work) Event {
	return Event{Kind: EventWork, At: at, Agent: agent, Work: w}
}

func NewWorkPoint(at core.Time, kind, subject string, episode int64) Event {
	return Event{Kind: EventWorkPoint, At: at, WorkPoint: WorkPoint{Kind: kind, Subject: subject, Episode: episode}}
}

func NewTick(at core.Time) Event {
	return Event{Kind: EventTick, At: at}
}

func NewRestart(at core.Time) Event {
	return Event{Kind: EventRestart, At: at}
}

func NewReleaseKept(at core.Time, issue, by string) Event {
	return Event{Kind: EventReleaseKept, At: at, ReleaseKept: ReleaseKept{Issue: issue, By: by}}
}

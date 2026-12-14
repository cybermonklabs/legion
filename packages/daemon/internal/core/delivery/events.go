package delivery

import "github.com/sjawhar/legion/daemon/internal/core"

// EventKind names the kind of an Event; the field of that kind carries its payload.
type EventKind string

const (
	EventTaskReady        EventKind = "task_ready"
	EventTaskWithdrawn    EventKind = "task_withdrawn"
	EventNoticeReady      EventKind = "notice_ready"
	EventNoticeWithdrawn  EventKind = "notice_withdrawn"
	EventCompactAsked     EventKind = "compact_asked"
	EventConnected        EventKind = "connected"
	EventTurnStarted      EventKind = "turn_started"
	EventTurnEnded        EventKind = "turn_ended"
	EventStepSeen         EventKind = "step_seen"
	EventActivityReported EventKind = "activity_reported"
	EventPromptResult     EventKind = "prompt_result"
	EventLateRefusal      EventKind = "late_refusal"
	EventTurnOutcome      EventKind = "turn_outcome"
	EventNoticeShown      EventKind = "notice_shown"
	EventBegin            EventKind = "begin"
	EventRendered         EventKind = "rendered"
	EventPrepared         EventKind = "prepared"
	EventPromptAnswer     EventKind = "prompt_answer"
	EventAgentState       EventKind = "agent_state"
	EventPublished        EventKind = "published"
	EventCompactEnded     EventKind = "compact_ended"
	EventUp               EventKind = "up"
	EventDown             EventKind = "down"
	EventFacts            EventKind = "facts"
	EventTick             EventKind = "tick"
	EventRestart          EventKind = "restart"
	EventWorkPoint        EventKind = "work_point"
)

type Event struct {
	Kind         EventKind
	At           core.Time
	Effect       core.EffectID
	TaskReady    TaskReady
	Withdrawn    Withdrawn
	NoticeReady  NoticeReady
	CompactAsked CompactAsked
	Connected    Connected
	Turn         Turn
	Background   Background
	PromptResult PromptResult
	LateRefusal  LateRefusal
	TurnOutcome  TurnOutcome
	NoticeShown  NoticeShown
	Rendered     Rendered
	Prepared     Prepared
	PromptAnswer PromptAnswer
	AgentState   AgentState
	Published    Published
	CompactOK    bool
	Up           Up
	Down         Down
	Facts        AgentFacts
	WorkPoint    WorkPoint
}

type TaskReady struct {
	Task       string
	Agent      string
	Run        string
	Role       string
	Entry      int64
	Resend     bool
	NewsOnly   bool
	Wait       string
	Assignment Assignment
}

// Withdrawn names the task (task_withdrawn) or the notice (notice_withdrawn) its producer withdrew,
// and why. Agent is the withdrawn task's agent: a task id is unique per agent only. A
// notice_withdrawn leaves it "".
type Withdrawn struct {
	ID    string
	Why   string
	Agent string
}

type NoticeReady struct {
	Notice  string
	To      string
	Issue   string
	Cause   string
	Telling bool
}

type CompactAsked struct {
	Agent   string
	Request string
	By      string
}

type Connected struct {
	Agent  string
	Launch int64
	Conn   int64
}

// Turn is the payload of turn_started, turn_ended and step_seen. Task is named only by a replayed
// start.
type Turn struct {
	Agent  string
	Launch int64
	Obs    Obs
	Replay bool
	Task   string
}

type Background struct {
	Agent   string
	Launch  int64
	Running bool
}

type PromptResult struct {
	Agent        string
	Launch       int64
	Obs          Obs
	Task         string
	Send         int64
	AgentInvoked bool
	Failed       bool
	Completed    bool
	HTTPStatus   int64
	Code         string
}

type LateRefusal struct {
	Agent  string
	Launch int64
	Obs    Obs
	Task   string
	Send   int64
	Code   string
}

type TurnOutcome struct {
	Agent      string
	Launch     int64
	Obs        Obs
	Refused    bool
	HTTPStatus int64
	Code       string
}

type NoticeShown struct {
	Agent   string
	Launch  int64
	Notice  string
	Attempt int64
}

type Rendered struct {
	Effect  core.EffectID
	Nothing bool
	Digest  string
}

// Outcomes of a prepare effect.
const (
	PrepareOK      = "ok"
	PrepareBusy    = "busy"
	PrepareRefused = "refused"
)

type Prepared struct {
	Effect  core.EffectID
	Obs     Obs
	Outcome string
	Moved   bool
}

// Outcomes of a prompt effect's answer.
const (
	AnswerAccepted = "accepted"
	AnswerBusy     = "busy"
	AnswerRefused  = "refused"
	AnswerLost     = "lost"
)

type PromptAnswer struct {
	Effect  core.EffectID
	Obs     Obs
	Outcome string
}

type AgentState struct {
	Effect    core.EffectID
	Obs       Obs
	Streaming bool
}

// Outcomes of a publish effect.
const (
	PublishAccepted = "accepted"
	PublishNoHolder = "no_holder"
	PublishFailed   = "failed"
)

type Published struct {
	Effect  core.EffectID
	Outcome string
}

type Up struct {
	Agent     string
	Launch    int64
	Abandoned string
}

type Down struct {
	Agent  string
	Launch int64
	Cause  string
	OOM    bool
	Cut    bool
}

type AgentFacts struct {
	Agent string
	Facts Facts
}

// WorkPoint is the work point of the obligation (Kind, Subject, Episode) this core opened: the
// composed step sends it before it tells any owner.
type WorkPoint struct {
	Kind    string
	Subject string
	Episode int64
}

func NewTaskReady(at core.Time, t TaskReady) Event {
	return Event{Kind: EventTaskReady, At: at, TaskReady: t}
}

func NewTaskWithdrawn(at core.Time, agent, task, why string) Event {
	return Event{Kind: EventTaskWithdrawn, At: at, Withdrawn: Withdrawn{ID: task, Why: why, Agent: agent}}
}

func NewNoticeReady(at core.Time, n NoticeReady) Event {
	return Event{Kind: EventNoticeReady, At: at, NoticeReady: n}
}

func NewNoticeWithdrawn(at core.Time, notice, why string) Event {
	return Event{Kind: EventNoticeWithdrawn, At: at, Withdrawn: Withdrawn{ID: notice, Why: why}}
}

func NewCompactAsked(at core.Time, c CompactAsked) Event {
	return Event{Kind: EventCompactAsked, At: at, CompactAsked: c}
}

func NewConnected(at core.Time, c Connected) Event {
	return Event{Kind: EventConnected, At: at, Connected: c}
}

func NewTurnStarted(at core.Time, t Turn) Event {
	return Event{Kind: EventTurnStarted, At: at, Turn: t}
}

func NewTurnEnded(at core.Time, t Turn) Event {
	return Event{Kind: EventTurnEnded, At: at, Turn: t}
}

func NewStepSeen(at core.Time, t Turn) Event {
	return Event{Kind: EventStepSeen, At: at, Turn: t}
}

func NewActivityReported(at core.Time, b Background) Event {
	return Event{Kind: EventActivityReported, At: at, Background: b}
}

func NewPromptResult(at core.Time, r PromptResult) Event {
	return Event{Kind: EventPromptResult, At: at, PromptResult: r}
}

func NewLateRefusal(at core.Time, r LateRefusal) Event {
	return Event{Kind: EventLateRefusal, At: at, LateRefusal: r}
}

func NewTurnOutcome(at core.Time, o TurnOutcome) Event {
	return Event{Kind: EventTurnOutcome, At: at, TurnOutcome: o}
}

func NewNoticeShown(at core.Time, n NoticeShown) Event {
	return Event{Kind: EventNoticeShown, At: at, NoticeShown: n}
}

func NewBegin(at core.Time, effect core.EffectID) Event {
	return Event{Kind: EventBegin, At: at, Effect: effect}
}

func NewRendered(at core.Time, r Rendered) Event {
	return Event{Kind: EventRendered, At: at, Rendered: r}
}

func NewPrepared(at core.Time, p Prepared) Event {
	return Event{Kind: EventPrepared, At: at, Prepared: p}
}

func NewPromptAnswer(at core.Time, a PromptAnswer) Event {
	return Event{Kind: EventPromptAnswer, At: at, PromptAnswer: a}
}

func NewAgentState(at core.Time, a AgentState) Event {
	return Event{Kind: EventAgentState, At: at, AgentState: a}
}

func NewPublished(at core.Time, effect core.EffectID, outcome string) Event {
	return Event{Kind: EventPublished, At: at, Published: Published{Effect: effect, Outcome: outcome}}
}

func NewCompactEnded(at core.Time, effect core.EffectID, ok bool) Event {
	return Event{Kind: EventCompactEnded, At: at, Effect: effect, CompactOK: ok}
}

func NewUp(at core.Time, u Up) Event {
	return Event{Kind: EventUp, At: at, Up: u}
}

func NewDown(at core.Time, d Down) Event {
	return Event{Kind: EventDown, At: at, Down: d}
}

func NewFacts(at core.Time, agent string, f Facts) Event {
	return Event{Kind: EventFacts, At: at, Facts: AgentFacts{Agent: agent, Facts: f}}
}

func NewTick(at core.Time) Event {
	return Event{Kind: EventTick, At: at}
}

func NewRestart(at core.Time) Event {
	return Event{Kind: EventRestart, At: at}
}

func NewWorkPoint(at core.Time, kind, subject string, episode int64) Event {
	return Event{Kind: EventWorkPoint, At: at, WorkPoint: WorkPoint{Kind: kind, Subject: subject, Episode: episode}}
}

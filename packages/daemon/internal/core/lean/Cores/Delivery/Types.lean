import Cores.Core

/-!
# `Delivery.Types`: the exact copy of the types of `packages/daemon/internal/core/delivery`

Each Go string type is an abbreviation of `String` with its constants under the Go names, and each Go
struct a structure with its fields in the order the Go declares them, so the codec and the Mark of
each field follow the Go order.
-/

namespace Delivery

abbrev Activity := String
abbrev EffectKind := String
abbrev EventKind := String
abbrev NoticePhase := String
abbrev TaskPhase := String

def ActivityUnknown : Activity := "unknown"
def ActivityIdle : Activity := "idle"
def ActivityTurn : Activity := "turn"
def ActivityCompacting : Activity := "compacting"
def TaskQueued : TaskPhase := "queued"
def TaskRendering : TaskPhase := "rendering"
def TaskPreparing : TaskPhase := "preparing"
def TaskPrompting : TaskPhase := "prompting"
def TaskAccepted : TaskPhase := "accepted"
def TaskRunning : TaskPhase := "running"
def BlockedBacklog : String := "backlog"
def BlockedPaused : String := "paused"
def BlockedTaskStopped : String := "task_stopped"
def NoticeWaiting : NoticePhase := "waiting"
def NoticePublishing : NoticePhase := "publishing"
def NoticeAccepted : NoticePhase := "accepted"
def KindDeliver : String := "deliver"
def KindNotice : String := "notice"
def EventTaskReady : EventKind := "task_ready"
def EventTaskWithdrawn : EventKind := "task_withdrawn"
def EventNoticeReady : EventKind := "notice_ready"
def EventNoticeWithdrawn : EventKind := "notice_withdrawn"
def EventCompactAsked : EventKind := "compact_asked"
def EventConnected : EventKind := "connected"
def EventTurnStarted : EventKind := "turn_started"
def EventTurnEnded : EventKind := "turn_ended"
def EventStepSeen : EventKind := "step_seen"
def EventActivityReported : EventKind := "activity_reported"
def EventPromptResult : EventKind := "prompt_result"
def EventLateRefusal : EventKind := "late_refusal"
def EventTurnOutcome : EventKind := "turn_outcome"
def EventNoticeShown : EventKind := "notice_shown"
def EventBegin : EventKind := "begin"
def EventRendered : EventKind := "rendered"
def EventPrepared : EventKind := "prepared"
def EventPromptAnswer : EventKind := "prompt_answer"
def EventAgentState : EventKind := "agent_state"
def EventPublished : EventKind := "published"
def EventCompactEnded : EventKind := "compact_ended"
def EventUp : EventKind := "up"
def EventDown : EventKind := "down"
def EventFacts : EventKind := "facts"
def EventTick : EventKind := "tick"
def EventRestart : EventKind := "restart"
def EventWorkPoint : EventKind := "work_point"
def PrepareOK : String := "ok"
def PrepareBusy : String := "busy"
def PrepareRefused : String := "refused"
def AnswerAccepted : String := "accepted"
def AnswerBusy : String := "busy"
def AnswerRefused : String := "refused"
def AnswerLost : String := "lost"
def PublishAccepted : String := "accepted"
def PublishNoHolder : String := "no_holder"
def PublishFailed : String := "failed"
def EffectRender : EffectKind := "render"
def EffectPrepare : EffectKind := "prepare"
def EffectPrompt : EffectKind := "prompt"
def EffectAskState : EffectKind := "ask_state"
def EffectCompact : EffectKind := "compact"
def EffectPublish : EffectKind := "publish"
def EffectTaskStarted : EffectKind := "task_started"
def EffectTaskEnded : EffectKind := "task_ended"
def EffectInvalidateWork : EffectKind := "invalidate_work"
def EffectAlarm : EffectKind := "alarm"
def EffectOpen : EffectKind := "open"
def EffectClose : EffectKind := "close"
def EffectMoot : EffectKind := "moot"
def EffectNoticeCarried : EffectKind := "notice_carried"
def EffectNeed : EffectKind := "need"
def EffectNoNeed : EffectKind := "no_need"
def EffectReplace : EffectKind := "replace"
def EffectFail : EffectKind := "fail"
def EffectProgress : EffectKind := "progress"
def EffectWork : EffectKind := "work"
def EffectWaitEnded : EffectKind := "wait_ended"

/-- `delivery.Obs` -/
structure Obs where
  conn : Int64
  frame : Int64
  deriving DecidableEq, Repr, Inhabited

/-- `delivery.RoleEntry` -/
structure RoleEntry where
  role : String
  given : Int64
  served : Int64
  deriving DecidableEq, Repr, Inhabited

/-- `delivery.Facts` -/
structure Facts where
  launch : Int64
  ready : Bool
  sendable : Bool
  recipient : Bool
  blocked : String
  frozen : Bool
  controller : Bool
  owner : String
  owners : List String
  waiting : Bool
  role : String
  deriving DecidableEq, Repr, Inhabited

/-- `delivery.Work` -/
structure Work where
  busy : Bool
  owes : Bool
  queued : Bool
  quiet : Bool
  deriving DecidableEq, Repr, Inhabited

/-- `delivery.Session` -/
structure Session where
  agent : String
  known : Bool
  facts : Facts
  launch : Int64
  up : Bool
  activity : Activity
  turnBy : String
  turn : Int64
  turnAt : Core.Time
  lastStep : Core.Time
  seen : Obs
  background : Bool
  asked : Core.EffectID
  compact : Core.EffectID
  promptFailures : Int64
  promptRetires : Int64
  endToTell : String
  endOOM : Bool
  abandoned : String
  entries : List RoleEntry
  needs : List String
  told : Work
  deriving DecidableEq, Repr, Inhabited

/-- `delivery.Assignment` -/
structure Assignment where
  phase : String
  generation : Int64
  entry : Int64
  planTask : String
  phaseAssignment : Bool
  revision : Int64
  startAt : Bool
  adopts : Bool
  deriving DecidableEq, Repr, Inhabited

/-- `delivery.Invocation` -/
structure Invocation where
  id : Int64
  lastSend : Int64
  launch : Int64
  rendered : Bool
  digest : String
  prepared : Bool
  accepted : Bool
  sawStart : Bool
  refusalTold : Bool
  deriving DecidableEq, Repr, Inhabited

/-- `delivery.Task` -/
structure Task where
  id : String
  agent : String
  seq : Int64
  run : String
  role : String
  entry : Int64
  newsOnly : Bool
  wait : String
  assignment : Assignment
  phase : TaskPhase
  sends : Int64
  inv : Invocation
  closed : Int64
  effect : Core.EffectID
  started : Bool
  doubt : Bool
  sendAt : Core.Time
  deadline : Core.Time
  providerErrors : Int64
  interrupted : Bool
  note : String
  withdrawn : Core.Withdrawal
  deriving DecidableEq, Repr, Inhabited

/-- `delivery.Attempt` -/
structure Attempt where
  n : Int64
  recipient : String
  launch : Int64
  effect : Core.EffectID
  acceptedAt : Core.Time
  shown : Bool := false
  deriving DecidableEq, Repr, Inhabited

/-- `delivery.Notice` -/
structure Notice where
  id : String
  to : String
  issue : String
  seq : Int64
  route : String
  phase : NoticePhase
  attempt : Attempt
  attempts : Int64
  retryAt : Core.Time
  telling : Bool
  cause : String
  deriving DecidableEq, Repr, Inhabited

/-- `delivery.Owed` -/
structure Owed where
  kind : String
  subject : String
  episode : Int64
  carrier : String
  deriving DecidableEq, Repr, Inhabited

/-- `delivery.Pending` -/
structure Pending where
  id : Core.EffectID
  kind : EffectKind
  begun : Bool
  cancel : Bool
  deriving DecidableEq, Repr, Inhabited

/-- `delivery.State` -/
structure State where
  now : Core.Time
  alarm : Core.Time
  lastEffect : Core.EffectID
  lastSeq : Int64
  lastEpisode : Int64
  sessions : List Session
  tasks : List Task
  notices : List Notice
  owed : List Owed
  pending : List Pending
  deriving DecidableEq, Repr, Inhabited

/-- `delivery.RoleBound` -/
structure RoleBound where
  role : String
  bound : Core.Time
  deriving DecidableEq, Repr, Inhabited

/-- `delivery.Limits` -/
structure Limits where
  startBound : Core.Time
  deliverBound : Core.Time
  noticeBound : Core.Time
  turnBound : Core.Time
  resultBound : Core.Time
  probeInterval : Core.Time
  publishRetry : Core.Time
  promptFailureLimit : Int64
  promptRetireLimit : Int64
  providerRetryFirst : Core.Time
  providerRetryMax : Core.Time
  stallBounds : List RoleBound
  controllerTurnBound : Core.Time
  deriving DecidableEq, Repr, Inhabited

/-- `Limits.Work`: the duration of the work limit `b`. -/
def Limits.work (l : Limits) (b : Core.Bound) : Core.Time :=
  if b = Core.StartBound then l.startBound
  else if b = Core.DeliverBound then l.deliverBound
  else if b = Core.NoticeBound then l.noticeBound
  else 0

/-- `delivery.TaskReady` -/
structure TaskReady where
  task : String
  agent : String
  run : String
  role : String
  entry : Int64
  resend : Bool
  newsOnly : Bool
  wait : String
  assignment : Assignment
  deriving DecidableEq, Repr, Inhabited

/-- `delivery.Withdrawn`. `agent` is the withdrawn task's agent, since a task id is unique per agent
only; a `notice_withdrawn` leaves it empty. -/
structure Withdrawn where
  id : String
  why : String
  agent : String
  deriving DecidableEq, Repr, Inhabited

/-- `delivery.NoticeReady` -/
structure NoticeReady where
  notice : String
  to : String
  issue : String
  cause : String
  telling : Bool
  deriving DecidableEq, Repr, Inhabited

/-- `delivery.CompactAsked` -/
structure CompactAsked where
  agent : String
  request : String
  «by» : String
  deriving DecidableEq, Repr, Inhabited

/-- `delivery.Connected` -/
structure Connected where
  agent : String
  launch : Int64
  conn : Int64
  deriving DecidableEq, Repr, Inhabited

/-- `delivery.Turn` -/
structure Turn where
  agent : String
  launch : Int64
  obs : Obs
  replay : Bool
  task : String
  deriving DecidableEq, Repr, Inhabited

/-- `delivery.Background` -/
structure Background where
  agent : String
  launch : Int64
  running : Bool
  deriving DecidableEq, Repr, Inhabited

/-- `delivery.PromptResult` -/
structure PromptResult where
  agent : String
  launch : Int64
  obs : Obs
  task : String
  send : Int64
  agentInvoked : Bool
  failed : Bool
  completed : Bool
  httpStatus : Int64
  code : String
  deriving DecidableEq, Repr, Inhabited

/-- `delivery.LateRefusal` -/
structure LateRefusal where
  agent : String
  launch : Int64
  obs : Obs
  task : String
  send : Int64
  code : String
  deriving DecidableEq, Repr, Inhabited

/-- `delivery.TurnOutcome` -/
structure TurnOutcome where
  agent : String
  launch : Int64
  obs : Obs
  refused : Bool
  httpStatus : Int64
  code : String
  deriving DecidableEq, Repr, Inhabited

/-- `delivery.NoticeShown` -/
structure NoticeShown where
  agent : String
  launch : Int64
  notice : String
  attempt : Int64
  deriving DecidableEq, Repr, Inhabited

/-- `delivery.Rendered` -/
structure Rendered where
  effect : Core.EffectID
  nothing : Bool
  digest : String
  deriving DecidableEq, Repr, Inhabited

/-- `delivery.Prepared` -/
structure Prepared where
  effect : Core.EffectID
  obs : Obs
  outcome : String
  moved : Bool
  deriving DecidableEq, Repr, Inhabited

/-- `delivery.PromptAnswer` -/
structure PromptAnswer where
  effect : Core.EffectID
  obs : Obs
  outcome : String
  deriving DecidableEq, Repr, Inhabited

/-- `delivery.AgentState` -/
structure AgentState where
  effect : Core.EffectID
  obs : Obs
  streaming : Bool
  deriving DecidableEq, Repr, Inhabited

/-- `delivery.Published` -/
structure Published where
  effect : Core.EffectID
  outcome : String
  deriving DecidableEq, Repr, Inhabited

/-- `delivery.Up` -/
structure Up where
  agent : String
  launch : Int64
  abandoned : String
  deriving DecidableEq, Repr, Inhabited

/-- `delivery.Down` -/
structure Down where
  agent : String
  launch : Int64
  cause : String
  oom : Bool
  cut : Bool
  deriving DecidableEq, Repr, Inhabited

/-- `delivery.AgentFacts` -/
structure AgentFacts where
  agent : String
  facts : Facts
  deriving DecidableEq, Repr, Inhabited

/-- `delivery.WorkPoint` -/
structure WorkPoint where
  kind : String
  subject : String
  episode : Int64
  deriving DecidableEq, Repr, Inhabited

/-- `delivery.Event` -/
structure Event where
  kind : EventKind
  «at» : Core.Time
  effect : Core.EffectID
  taskReady : TaskReady
  withdrawn : Withdrawn
  noticeReady : NoticeReady
  compactAsked : CompactAsked
  connected : Connected
  turn : Turn
  background : Background
  promptResult : PromptResult
  lateRefusal : LateRefusal
  turnOutcome : TurnOutcome
  noticeShown : NoticeShown
  rendered : Rendered
  prepared : Prepared
  promptAnswer : PromptAnswer
  agentState : AgentState
  published : Published
  compactOK : Bool
  up : Up
  down : Down
  facts : AgentFacts
  workPoint : WorkPoint
  deriving DecidableEq, Repr, Inhabited

/-- `delivery.TaskInvocation` -/
structure TaskInvocation where
  agent : String
  task : String
  invocation : Int64
  deriving DecidableEq, Repr, Inhabited

/-- `delivery.Prepare` -/
structure Prepare where
  agent : String
  launch : Int64
  task : String
  invocation : Int64
  deriving DecidableEq, Repr, Inhabited

/-- `delivery.Prompt` -/
structure Prompt where
  agent : String
  launch : Int64
  task : String
  invocation : Int64
  send : Int64
  digest : String
  interrupted : Bool
  note : String
  endToTell : String
  endOOM : Bool
  abandoned : String
  deriving DecidableEq, Repr, Inhabited

/-- `delivery.AgentLaunch` -/
structure AgentLaunch where
  agent : String
  launch : Int64
  deriving DecidableEq, Repr, Inhabited

/-- `delivery.Compact` -/
structure Compact where
  agent : String
  launch : Int64
  request : String
  deriving DecidableEq, Repr, Inhabited

/-- `delivery.Publish` -/
structure Publish where
  notice : String
  attempt : Int64
  recipient : String
  launch : Int64
  telling : Bool
  cause : String
  deriving DecidableEq, Repr, Inhabited

/-- `delivery.TaskEnded` -/
structure TaskEnded where
  agent : String
  task : String
  invocation : Int64
  completed : Bool
  assignment : Assignment
  deriving DecidableEq, Repr, Inhabited

/-- `delivery.NoticeCarried` -/
structure NoticeCarried where
  notice : String
  agent : String
  launch : Int64
  subject : String
  episode : Int64
  deriving DecidableEq, Repr, Inhabited

/-- `delivery.Need` -/
structure Need where
  agent : String
  ref : String
  deriving DecidableEq, Repr, Inhabited

/-- `delivery.ReplaceAsked` -/
structure ReplaceAsked where
  agent : String
  launch : Int64
  when : String
  reason : String
  deriving DecidableEq, Repr, Inhabited

/-- `delivery.Fail` -/
structure Fail where
  agent : String
  launch : Int64
  cause : String
  deriving DecidableEq, Repr, Inhabited

/-- `delivery.WaitEnded` -/
structure WaitEnded where
  agent : String
  cause : String
  task : String
  deriving DecidableEq, Repr, Inhabited

/-- `delivery.Effect` -/
structure Effect where
  id : Core.EffectID
  kind : EffectKind
  agent : String
  render : TaskInvocation
  prepare : Prepare
  prompt : Prompt
  askState : AgentLaunch
  compact : Compact
  publish : Publish
  task : TaskInvocation
  taskEnded : TaskEnded
  «at» : Core.Time
  «open» : Core.Open
  close : Core.Close
  moot : Core.Moot
  noticeCarried : NoticeCarried
  need : Need
  replace : ReplaceAsked
  fail : Fail
  work : Work
  waitEnded : WaitEnded
  deriving DecidableEq, Repr, Inhabited

end Delivery

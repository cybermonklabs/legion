import Cores.Core

/-!
# `Sessions.Types`: the exact copy of `internal/core/sessions`'s types

Each Go type is a Lean type of the same width, each Go struct a structure with its fields in
declaration order and Go's zero value as each field's default, and each named string type and its
constants keep their Go names. A structure comes after the structures its fields name.
-/

namespace Sessions

abbrev Status := String
abbrev OpKind := String
abbrev OpPhase := String
abbrev Proc := String
abbrev EventKind := String
abbrev EffectKind := String

abbrev Workflow : Status := "workflow"
abbrev Backlog : Status := "backlog"
abbrev Closed : Status := "closed"
abbrev OpNone : OpKind := ""
abbrev OpPark : OpKind := "park"
abbrev OpReplace : OpKind := "replace"
abbrev PhaseNone : OpPhase := ""
abbrev PhaseDraining : OpPhase := "draining"
abbrev PhaseFreezing : OpPhase := "freezing"
abbrev PhaseSaving : OpPhase := "saving"
abbrev PhaseThawing : OpPhase := "thawing"
abbrev PhaseStopping : OpPhase := "stopping"
abbrev PhaseReleasing : OpPhase := "releasing"
abbrev PhaseReleased : OpPhase := "released"
abbrev PhaseRestoring : OpPhase := "restoring"
abbrev PhaseDropping : OpPhase := "dropping"
abbrev ReasonStep : String := "step"
abbrev ReasonMerger : String := "merger"
abbrev ReasonArchitect : String := "architect"
abbrev ReasonRetro : String := "retro"
abbrev ReasonCheck : String := "check"
abbrev ReasonController : String := "controller"
abbrev ReasonNotice : String := "notice"
abbrev ProcDown : Proc := "down"
abbrev ProcWaiting : Proc := "waiting"
abbrev ProcLaunching : Proc := "launching"
abbrev ProcBooting : Proc := "booting"
abbrev ProcRegistered : Proc := "registered"
abbrev ProcReady : Proc := "ready"
abbrev ProcStopping : Proc := "stopping"
abbrev ProcFailed : Proc := "failed"
abbrev ModeSpawn : String := "spawn"
abbrev ModeFile : String := "file"
abbrev ModeByID : String := "by_id"
abbrev ModeByAgent : String := "by_agent"
abbrev ModeFresh : String := "fresh"
abbrev ReplaceNow : String := "now"
abbrev ReplaceTurnEnd : String := "turn_end"
abbrev BlockedBacklog : String := "backlog"
abbrev BlockedPaused : String := "paused"
abbrev BlockedTaskStopped : String := "task_stopped"
abbrev HoldStarting : String := "starting"
abbrev HoldLoading : String := "loading"
abbrev HoldSettling : String := "settling"
abbrev KindWait : String := "wait"
abbrev EventDesired : EventKind := "desired"
abbrev EventIssueFacts : EventKind := "issue_facts"
abbrev EventAdmitted : EventKind := "admitted"
abbrev EventPauseSet : EventKind := "pause_set"
abbrev EventReplacePod : EventKind := "replace_pod"
abbrev EventDrift : EventKind := "drift"
abbrev EventPodSeen : EventKind := "pod_seen"
abbrev EventNeed : EventKind := "need"
abbrev EventNoNeed : EventKind := "no_need"
abbrev EventRetry : EventKind := "retry"
abbrev EventWaitDeclared : EventKind := "wait_declared"
abbrev EventWaitEnded : EventKind := "wait_ended"
abbrev EventForget : EventKind := "forget"
abbrev EventStopAsked : EventKind := "stop_asked"
abbrev EventEnded : EventKind := "ended"
abbrev EventPodEnded : EventKind := "pod_ended"
abbrev EventInventory : EventKind := "inventory"
abbrev EventStale : EventKind := "stale"
abbrev EventRegistered : EventKind := "registered"
abbrev EventRegisterRefused : EventKind := "register_refused"
abbrev EventReady : EventKind := "ready"
abbrev EventBegin : EventKind := "begin"
abbrev EventSpawned : EventKind := "spawned"
abbrev EventStartRefused : EventKind := "start_refused"
abbrev EventStopped : EventKind := "stopped"
abbrev EventFrozen : EventKind := "frozen"
abbrev EventThawed : EventKind := "thawed"
abbrev EventSaved : EventKind := "saved"
abbrev EventReleased : EventKind := "released"
abbrev EventRestored : EventKind := "restored"
abbrev EventDropped : EventKind := "dropped"
abbrev EventReplace : EventKind := "replace"
abbrev EventFail : EventKind := "fail"
abbrev EventProgress : EventKind := "progress"
abbrev EventWork : EventKind := "work"
abbrev EventTick : EventKind := "tick"
abbrev EventWorkPoint : EventKind := "work_point"
abbrev EventRestart : EventKind := "restart"
abbrev EventReleaseKept : EventKind := "release_kept"
abbrev WaitEndedTask : String := "task"
abbrev WaitEndedNews : String := "news"
abbrev WaitEndedFresh : String := "fresh"
abbrev WaitEndedRunEnd : String := "run_end"
abbrev StaleAddress : String := "address"
abbrev StaleProfile : String := "profile"
abbrev RefusedAnotherSession : String := "another_session"
abbrev RefusedNamesHeld : String := "names_held"
abbrev RefusedRefused : String := "refused"
abbrev FactSessionMissing : String := "session_missing"
abbrev FactResumeDirectoryUnknown : String := "resume_directory_unknown"
abbrev FactLookupUnavailable : String := "lookup_unavailable"
abbrev FactNamesHeld : String := "names_held"
abbrev FactPromptTooLarge : String := "prompt_too_large"
abbrev FactStoreUnavailable : String := "store_unavailable"
abbrev FactLifecycleClosed : String := "lifecycle_closed"
abbrev FactPodAwaitsReplacement : String := "pod_awaits_replacement"
abbrev FactRefused : String := "refused"
abbrev StopStopped : String := "stopped"
abbrev StopAbsent : String := "absent"
abbrev StopRefused : String := "refused"
abbrev ReleaseReleased : String := "released"
abbrev ReleaseUnsaved : String := "unsaved"
abbrev ReleaseFailed : String := "failed"
abbrev ReleaseMoved : String := "moved"
abbrev EffectStartSession : EffectKind := "start_session"
abbrev EffectStopSession : EffectKind := "stop_session"
abbrev EffectFreezePod : EffectKind := "freeze_pod"
abbrev EffectThawPod : EffectKind := "thaw_pod"
abbrev EffectSaveWork : EffectKind := "save_work"
abbrev EffectReleasePod : EffectKind := "release_pod"
abbrev EffectRestoreWork : EffectKind := "restore_work"
abbrev EffectDropSaved : EffectKind := "drop_saved"
abbrev EffectReturnSlot : EffectKind := "return_slot"
abbrev EffectTellReady : EffectKind := "tell_ready"
abbrev EffectAlarm : EffectKind := "alarm"
abbrev EffectOpen : EffectKind := "open"
abbrev EffectClose : EffectKind := "close"
abbrev EffectMoot : EffectKind := "moot"
abbrev EffectRefused : EffectKind := "refused"
/-- The composed step turns each of these into the delivery core's event of the same name (tell
  into notice_ready, wake into task_ready) in the same step. -/
abbrev EffectUp : EffectKind := "up"
abbrev EffectDown : EffectKind := "down"
abbrev EffectFacts : EffectKind := "facts"
abbrev EffectTell : EffectKind := "tell"
abbrev EffectWake : EffectKind := "wake"

/-- Target is the physical pod an operation acts on, fixed when the operation leaves draining, so an
  executor can refuse to act on a pod that was replaced since. -/
structure Target where
  pod : String := ""
  podUID : String := ""
  volume : String := ""
  deriving DecidableEq, Repr, Inhabited

/-- SavedCopy is one working copy saved under a Legion-owned ref. -/
structure SavedCopy where
  copy : String := ""
  ref : String := ""
  commit : String := ""
  deriving DecidableEq, Repr, Inhabited

structure Op where
  kind : OpKind := ""
  phase : OpPhase := ""
  epoch : Int64 := 0
  target : Target := {}
  admission : Int64 := 0
  effect : Core.EffectID := 0
  attempts : Int64 := 0
  retryAt : Core.Time := 0
  drainBy : Core.Time := 0
  final : Bool := false
  frozen : Bool := false
  back : Bool := false
  «then» : OpKind := ""
  cause : String := ""
  manifest : List SavedCopy := []
  saveTold : Bool := false
  unsavedTold : Bool := false
  deriving DecidableEq, Repr, Inhabited

structure Issue where
  key : String := ""
  status : Status := ""
  admission : Int64 := 0
  rank : Int64 := 0
  owners : List String := []
  pod : String := ""
  podUID : String := ""
  volume : String := ""
  drift : List String := []
  replaceAsked : String := ""
  epoch : Int64 := 0
  op : Op := {}
  deriving DecidableEq, Repr, Inhabited

structure Want where
  reason : String := ""
  ref : String := ""
  planAgent : String := ""
  head : String := ""
  deriving DecidableEq, Repr, Inhabited

structure Conversation where
  session : String := ""
  file : String := ""
  planAgent : String := ""
  profile : String := ""
  born : Core.Time := 0
  deriving DecidableEq, Repr, Inhabited

structure Replace where
  when : String := ""
  reason : String := ""
  deriving DecidableEq, Repr, Inhabited

/-- Work is what the delivery core last told about an agent's work. -/
structure Work where
  busy : Bool := false
  owes : Bool := false
  queued : Bool := false
  quiet : Bool := false
  deriving DecidableEq, Repr, Inhabited

/-- Facts is what the sessions core tells the delivery core about an agent. -/
structure Facts where
  launch : Int64 := 0
  ready : Bool := false
  sendable : Bool := false
  recipient : Bool := false
  blocked : String := ""
  frozen : Bool := false
  controller : Bool := false
  owner : String := ""
  owners : List String := []
  waiting : Bool := false
  role : String := ""
  deriving DecidableEq, Repr, Inhabited

structure Agent where
  key : String := ""
  issue : String := ""
  role : String := ""
  backend : String := ""
  profile : String := ""
  noPlugin : Bool := false
  wants : List Want := []
  taskStopped : Bool := false
  proc : Proc := ""
  launch : Int64 := 0
  pod : String := ""
  effect : Core.EffectID := 0
  deadline : Core.Time := 0
  stopWhy : String := ""
  line : Int64 := 0
  recover : Bool := false
  retryAt : Core.Time := 0
  owedSince : Core.Time := 0
  failures : List Core.Time := []
  deaths : Int64 := 0
  failure : String := ""
  failureText : String := ""
  retries : Int64 := 0
  replace : Replace := {}
  conversation : Conversation := {}
  abandoned : Conversation := {}
  abandonedWhy : String := ""
  fresh : Bool := false
  freshWhy : String := ""
  mode : String := ""
  lookupUnavailable : Bool := false
  byAgentLaunch : Int64 := 0
  inPlaceOfResume : Bool := false
  plugin : Int64 := 0
  launchHead : String := ""
  ends : Int64 := 0
  work : Work := {}
  told : Facts := {}
  deriving DecidableEq, Repr, Inhabited

structure PodHold where
  pod : String := ""
  agent : String := ""
  launch : Int64 := 0
  phase : String := ""
  «until» : Core.Time := 0
  deriving DecidableEq, Repr, Inhabited

/-- Wait is a worker's declared wait. Until is its obligation's time, which a re-open after a backlog
  or a pause opens with again; Episode is 0 while no obligation of it is open. Due says its time came
  while the agent was not wanted: the agent is woken once it is wanted again. -/
structure Wait where
  id : String := ""
  agent : String := ""
  run : String := ""
  «until» : Core.Time := 0
  due : Bool := false
  episode : Int64 := 0
  deriving DecidableEq, Repr, Inhabited

/-- Pending is an effect whose result the core waits for. -/
structure Pending where
  id : Core.EffectID := 0
  kind : EffectKind := ""
  begun : Bool := false
  cancel : Bool := false
  deriving DecidableEq, Repr, Inhabited

structure State where
  now : Core.Time := 0
  alarm : Core.Time := 0
  lastEffect : Core.EffectID := 0
  lastSeq : Int64 := 0
  lastEpisode : Int64 := 0
  paused : Bool := false
  issues : List Issue := []
  agents : List Agent := []
  holds : List PodHold := []
  waits : List Wait := []
  rateTAT : Core.Time := 0
  replaceTAT : Core.Time := 0
  pending : List Pending := []
  deriving DecidableEq, Repr, Inhabited

structure Limits where
  registerBound : Core.Time := 0
  readyBound : Core.Time := 0
  stopBound : Core.Time := 0
  stopRetry : Core.Time := 0
  probeInterval : Core.Time := 0
  launchFailureLimit : Int64 := 0
  launchWindow : Core.Time := 0
  launchBackoff : Core.Time := 0
  launchBackoffDoublings : Int64 := 0
  launchBackoffMax : Core.Time := 0
  controllerRetryFirst : Core.Time := 0
  controllerRetryMax : Core.Time := 0
  controllerSessionMaxAge : Core.Time := 0
  controllerSessionEnds : Int64 := 0
  pluginFloor : Int64 := 0
  podLoadBound : Core.Time := 0
  podLoadSettle : Core.Time := 0
  ratePerMinute : Int64 := 0
  rateBurst : Int64 := 0
  rateExemptAfter : Core.Time := 0
  drainBound : Core.Time := 0
  opRetryFirst : Core.Time := 0
  opRetryMax : Core.Time := 0
  replaceMaxOpen : Int64 := 0
  replacePerMinute : Int64 := 0
  breakingDrift : List String := []
  startWaitDrift : List String := []
  deriving DecidableEq, Repr, Inhabited

structure Desired where
  agent : String := ""
  issue : String := ""
  role : String := ""
  backend : String := ""
  profile : String := ""
  noPlugin : Bool := false
  wants : List Want := []
  taskStopped : Bool := false
  kept : Conversation := {}
  deriving DecidableEq, Repr, Inhabited

structure IssueFacts where
  issue : String := ""
  status : Status := ""
  rank : Int64 := 0
  owners : List String := []
  pod : String := ""
  deriving DecidableEq, Repr, Inhabited

structure Admitted where
  issue : String := ""
  admission : Int64 := 0
  deriving DecidableEq, Repr, Inhabited

structure ReplacePod where
  issue : String := ""
  reason : String := ""
  deriving DecidableEq, Repr, Inhabited

structure Drift where
  issue : String := ""
  podUID : String := ""
  kinds : List String := []
  deriving DecidableEq, Repr, Inhabited

structure PodSeen where
  issue : String := ""
  pod : String := ""
  podUID : String := ""
  volume : String := ""
  deriving DecidableEq, Repr, Inhabited

/-- Need adds (need) or removes (no_need) the agent's want of kind notice for Ref. -/
structure Need where
  agent : String := ""
  ref : String := ""
  deriving DecidableEq, Repr, Inhabited

structure Retry where
  agent : String := ""
  «by» : String := ""
  fresh : Bool := false
  force : Bool := false
  deriving DecidableEq, Repr, Inhabited

/-- WaitDeclared is a worker's wait for For milliseconds from the event's time. -/
structure WaitDeclared where
  wait : String := ""
  agent : String := ""
  run : String := ""
  «for» : Core.Time := 0
  deriving DecidableEq, Repr, Inhabited

/-- WaitEnded ends the agent's wait: the wait named, or the agent's wait when Wait is "". -/
structure WaitEnded where
  agent : String := ""
  wait : String := ""
  cause : String := ""
  task : String := ""
  deriving DecidableEq, Repr, Inhabited

/-- Asked is a person's or the controller's request about one agent (forget, stop_asked). -/
structure Asked where
  agent : String := ""
  «by» : String := ""
  deriving DecidableEq, Repr, Inhabited

structure Ended where
  agent : String := ""
  launch : Int64 := 0
  cause : String := ""
  oom : Bool := false
  outside : Bool := false
  deriving DecidableEq, Repr, Inhabited

structure PodEnded where
  pod : String := ""
  ended : List Ended := []
  deriving DecidableEq, Repr, Inhabited

structure Process where
  agent : String := ""
  launch : Int64 := 0
  pod : String := ""
  podUID : String := ""
  deriving DecidableEq, Repr, Inhabited

structure Inventory where
  complete : Bool := false
  live : List Process := []
  gone : List Process := []
  deriving DecidableEq, Repr, Inhabited

structure Stale where
  agent : String := ""
  launch : Int64 := 0
  what : String := ""
  deriving DecidableEq, Repr, Inhabited

structure Registered where
  agent : String := ""
  launch : Int64 := 0
  session : String := ""
  file : String := ""
  profile : String := ""
  plugin : Int64 := 0
  born : Core.Time := 0
  deriving DecidableEq, Repr, Inhabited

structure RegisterRefused where
  agent : String := ""
  launch : Int64 := 0
  cause : String := ""
  deriving DecidableEq, Repr, Inhabited

structure AgentLaunch where
  agent : String := ""
  launch : Int64 := 0
  deriving DecidableEq, Repr, Inhabited

structure Spawned where
  effect : Core.EffectID := 0
  pod : String := ""
  podUID : String := ""
  deriving DecidableEq, Repr, Inhabited

structure StartRefused where
  effect : Core.EffectID := 0
  fact : String := ""
  text : String := ""
  deriving DecidableEq, Repr, Inhabited

structure Stopped where
  effect : Core.EffectID := 0
  outcome : String := ""
  deriving DecidableEq, Repr, Inhabited

structure Frozen where
  effect : Core.EffectID := 0
  ok : Bool := false
  cause : String := ""
  moved : Bool := false
  live : Target := {}
  deriving DecidableEq, Repr, Inhabited

/-- Thawed is the result of a thaw_pod; Moved says the executor found another pod than the target,
  the one it found being Live (Pod "" when none). -/
structure Thawed where
  effect : Core.EffectID := 0
  moved : Bool := false
  live : Target := {}
  deriving DecidableEq, Repr, Inhabited

structure Saved where
  effect : Core.EffectID := 0
  ok : Bool := false
  cause : String := ""
  manifest : List SavedCopy := []
  moved : Bool := false
  live : Target := {}
  deriving DecidableEq, Repr, Inhabited

structure Released where
  effect : Core.EffectID := 0
  outcome : String := ""
  cause : String := ""
  live : Target := {}
  deriving DecidableEq, Repr, Inhabited

structure Restored where
  effect : Core.EffectID := 0
  ok : Bool := false
  cause : String := ""
  pod : String := ""
  podUID : String := ""
  volume : String := ""
  deriving DecidableEq, Repr, Inhabited

/-- ReplaceAsked is the delivery core's request to replace a ready process. -/
structure ReplaceAsked where
  agent : String := ""
  launch : Int64 := 0
  when : String := ""
  reason : String := ""
  deriving DecidableEq, Repr, Inhabited

/-- Fail is the delivery core's report that an agent failed for good. -/
structure Fail where
  agent : String := ""
  launch : Int64 := 0
  cause : String := ""
  deriving DecidableEq, Repr, Inhabited

/-- WorkPoint is the work point of the obligation (Kind, Subject, Episode) this core opened, which the
  composed step sends before it tells any owner of it. -/
structure WorkPoint where
  kind : String := ""
  subject : String := ""
  episode : Int64 := 0
  deriving DecidableEq, Repr, Inhabited

/-- ReleaseKept is a person's or the controller's word, By, to release the volume issue's operation
  keeps for work no good save covers. -/
structure ReleaseKept where
  issue : String := ""
  «by» : String := ""
  deriving DecidableEq, Repr, Inhabited

structure Event where
  kind : EventKind := ""
  «at» : Core.Time := 0
  effect : Core.EffectID := 0
  agent : String := ""
  desired : Desired := {}
  issueFacts : IssueFacts := {}
  admitted : Admitted := {}
  paused : Bool := false
  replacePod : ReplacePod := {}
  drift : Drift := {}
  podSeen : PodSeen := {}
  need : Need := {}
  retry : Retry := {}
  waitDeclared : WaitDeclared := {}
  waitEnded : WaitEnded := {}
  asked : Asked := {}
  ended : Ended := {}
  podEnded : PodEnded := {}
  inventory : Inventory := {}
  stale : Stale := {}
  registered : Registered := {}
  registerRefused : RegisterRefused := {}
  ready : AgentLaunch := {}
  spawned : Spawned := {}
  startRefused : StartRefused := {}
  stopped : Stopped := {}
  frozen : Frozen := {}
  thawed : Thawed := {}
  saved : Saved := {}
  released : Released := {}
  restored : Restored := {}
  replace : ReplaceAsked := {}
  fail : Fail := {}
  work : Work := {}
  workPoint : WorkPoint := {}
  releaseKept : ReleaseKept := {}
  deriving DecidableEq, Repr, Inhabited

structure StartSession where
  agent : String := ""
  launch : Int64 := 0
  issue : String := ""
  role : String := ""
  pod : String := ""
  mode : String := ""
  resume : Conversation := {}
  freshWhy : String := ""
  inPlaceOfResume : Bool := false
  head : String := ""
  deriving DecidableEq, Repr, Inhabited

structure StopSession where
  agent : String := ""
  launch : Int64 := 0
  why : String := ""
  release : Bool := false
  deriving DecidableEq, Repr, Inhabited

/-- PodWork is the payload of freeze_pod, thaw_pod, save_work and release_pod; Final is save_work's. -/
structure PodWork where
  issue : String := ""
  epoch : Int64 := 0
  target : Target := {}
  final : Bool := false
  deriving DecidableEq, Repr, Inhabited

/-- SavedWork is the payload of restore_work and drop_saved. -/
structure SavedWork where
  issue : String := ""
  epoch : Int64 := 0
  manifest : List SavedCopy := []
  deriving DecidableEq, Repr, Inhabited

structure Up where
  agent : String := ""
  launch : Int64 := 0
  abandoned : String := ""
  deriving DecidableEq, Repr, Inhabited

structure Down where
  agent : String := ""
  launch : Int64 := 0
  cause : String := ""
  oom : Bool := false
  cut : Bool := false
  deriving DecidableEq, Repr, Inhabited

structure AgentFacts where
  agent : String := ""
  facts : Facts := {}
  deriving DecidableEq, Repr, Inhabited

/-- Tell asks the delivery core to tell To of Cause: a notice the delivery core owes until a turn of
  its recipient carries it. -/
structure Tell where
  notice : String := ""
  to : String := ""
  issue : String := ""
  cause : String := ""
  deriving DecidableEq, Repr, Inhabited

/-- Wake is a declared wait whose time came: the delivery core owes the agent the task Task. -/
structure Wake where
  task : String := ""
  agent : String := ""
  run : String := ""
  wait : String := ""
  deriving DecidableEq, Repr, Inhabited

/-- Refusal is an event from outside the core that it refused, as received: it changed nothing. -/
structure Refusal where
  event : EventKind := ""
  agent : String := ""
  wait : String := ""
  cause : String := ""
  deriving DecidableEq, Repr, Inhabited

structure Effect where
  id : Core.EffectID := 0
  kind : EffectKind := ""
  startSession : StartSession := {}
  stopSession : StopSession := {}
  podWork : PodWork := {}
  savedWork : SavedWork := {}
  returnSlot : Admitted := {}
  launch : AgentLaunch := {}
  «at» : Core.Time := 0
  «open» : Core.Open := default
  close : Core.Close := default
  moot : Core.Moot := default
  up : Up := {}
  down : Down := {}
  facts : AgentFacts := {}
  tell : Tell := {}
  wake : Wake := {}
  refused : Refusal := {}
  deriving DecidableEq, Repr, Inhabited

end Sessions

/-!
# `AgentSession.Types`: the types of `internal/core/agentsession/types.go`

Each enum is its Go constants in their order; each structure is its Go struct's fields in their
order. An `Event` and an `Effect` are the Go structs of the same name, one constructor each, in the
order `leancopy` numbers them.
-/

namespace AgentSession

inductive Phase where
  | idle | starting | running | ending
deriving DecidableEq, Repr, Inhabited

inductive CancelState where
  | none | cancelling | cancelled
deriving DecidableEq, Repr, Inhabited


inductive CallStatus where
  | planning | planned | started | marking | done
deriving DecidableEq, Repr, Inhabited

inductive Placement where
  | executor | driver
deriving DecidableEq, Repr, Inhabited

inductive ResultStatus where
  | ok | error | cancelled | timeout | mayHaveRun | notStarted
deriving DecidableEq, Repr, Inhabited

inductive TurnCode where
  | done | cancelled | costLimit | contextOverflow | modelRefused | providerError | refusedLoop
  | outputLimit | stepLimit | historyRefused
deriving DecidableEq, Repr, Inhabited

inductive Fault where
  | none | costLimit | contextOverflow | modelRefused | providerError | refusedLoop | outputLimit
  | stepLimit | historyRefused
deriving DecidableEq, Repr, Inhabited

/-- Go's `Fault.Code`: the turn code a failed model call ends its turn with. -/
def Fault.code : Fault → TurnCode
  | .costLimit => .costLimit
  | .contextOverflow => .contextOverflow
  | .modelRefused => .modelRefused
  | .refusedLoop => .refusedLoop
  | .outputLimit => .outputLimit
  | .stepLimit => .stepLimit
  | .historyRefused => .historyRefused
  | _ => .providerError

def Fault.answered : Fault → Bool
  | .none | .outputLimit | .refusedLoop => true
  | _ => false

structure Call where
  id : String
  placement : Placement
  turn : Int64
  status : CallStatus
  opened : Int64
  closed : Int64
  endsTurn : Bool
deriving DecidableEq, Repr, Inhabited

structure ToolCall where
  id : String
  placement : Placement
deriving DecidableEq, Repr, Inhabited

structure Stop where
  seq : Int64
  asked : Bool
  completing : Bool
  settled : List Int64
deriving DecidableEq, Repr, Inhabited

structure ChildAsk where
  child : String
  request : Int64
deriving DecidableEq, Repr, Inhabited

structure Incarnation where
  executor : String
  id : String
deriving DecidableEq, Repr, Inhabited

structure EvidenceWait where
  incarnation : Incarnation
  lastStarted : Int64
  covered : Int64
  lost : Bool
deriving DecidableEq, Repr, Inhabited

inductive EvidenceScope where
  | generation | sessionCgroup
deriving DecidableEq, Repr, Inhabited

structure State where
  seq : Int64
  parent : String
  turn : Int64
  phase : Phase
  code : TurnCode
  endedBy : String
  step : Int64
  calling : Bool
  cancel : CancelState
  started : List Int64
  taken : List Int64
  joined : List Int64
  waiting : List Int64
  calls : List Call
  floor : Int64
  compacting : Bool
  method : String
  coversTo : Int64
  stops : List Stop
  awaiting : List ChildAsk
  held : List String
  awaitingEvidence : List EvidenceWait
  asking : Int64
  evidenceRound : Int64
  lost : Bool
  shown : Int64
deriving DecidableEq, Repr, Inhabited

inductive Event where
  | opened (parent : String)
  | input (seq : Int64) (wake : Bool)
  | turnStarted (seq turn : Int64)
  | reply (seq turn step requestSeq : Int64) (calls : List ToolCall) (final : Bool) (fault : Fault)
  | toolPlanned (seq : Int64) (call : String) (endsTurn : Bool)
  | toolStarted (seq : Int64) (call : String) (incarnation : Incarnation)
  | toolResult (seq : Int64) (call : String) (status : ResultStatus)
  | cancelRequested (seq : Int64)
  | cancelApplied (seq turn : Int64) (code : TurnCode)
  | turnEnded (seq turn : Int64) (code : TurnCode)
  | checkpoint (seq coversTo : Int64)
  | leaseLost
  | recovered (live exited missing : List String)
  | contextFull (method : String)
  | compactFailed (historyRefused stopping : Bool)
  | limitReached (turn : Int64)
  | stopRequested (seq : Int64) (origins : List String)
  | childrenStopping (seq request : Int64) (children : List ChildAsk)
  | childStopped (seq : Int64) (child : String) (request : Int64)
  | stopComplete (seq request : Int64)
  | holdSet (seq : Int64) (origins : List String)
  | holdReleased (seq : Int64) (origin : String)
  | processesEnded (seq : Int64) (incarnation : Incarnation) (generation cutoff : Int64)
      (scope : EvidenceScope)
  | processesLost (seq : Int64) (incarnation : Incarnation)
  | callsFenced (seq : Int64) (incarnation : Incarnation)
  | evidenceAsked (seq request : Int64) (unresolved : List Incarnation)
  | completeRefused (request : Int64)
  | retryStops
deriving DecidableEq, Repr, Inhabited

inductive Effect where
  | startTurn (turn : Int64) (inputs : List Int64)
  | callModel (turn step : Int64)
  | planTool (call : String) (placement : Placement)
  | runTool (call : String)
  | killTool (call : String)
  | applyCancel (turn : Int64) (kill : List String) (code : TurnCode)
  | markMayHaveRun (call : String)
  | attach (call : String)
  | endTurn (code : TurnCode) (inputs : List Int64) (endedBy : String)
  | compact (method : String) (coversTo : Int64)
  | compactSkipped (reason : String)
  | endProcesses (request : Int64) (incarnations : List Incarnation)
  | completeStop (request : Int64) (settled : List Int64)
deriving DecidableEq, Repr, Inhabited

structure Head where
  epoch : Int64
  expiresAt : Int64
deriving DecidableEq, Repr, Inhabited

structure Write where
  epoch : Int64
deriving DecidableEq, Repr, Inhabited

structure Entry where
  seq : Int64
  dup : Bool
deriving DecidableEq, Repr, Inhabited

structure Ack where
  seq : Int64
  dup : Bool
deriving DecidableEq, Repr, Inhabited

end AgentSession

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

/-- Go's `SessionOpen` is `active` here: `open` is a keyword. -/
inductive SessionState where
  | active | closing | ending | publishing | closed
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
  | closed | outputLimit | stepLimit | historyRefused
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

structure RewindReq where
  seq : Int64
  to : Int64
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
  session : SessionState
  endCode : TurnCode
  lost : Bool
  shown : Int64
  oneTurn : Bool := false
  rewinds : List RewindReq := []
  rewindWriting : Bool := false
  reappending : List Int64 := []
deriving DecidableEq, Repr, Inhabited

inductive Event where
  | opened (parent : String) (oneTurn : Bool := false)
  | input (seq : Int64) (wake : Bool)
  | turnStarted (seq turn : Int64)
  | reply (seq turn step requestSeq : Int64) (calls : List ToolCall) (final : Bool) (fault : Fault)
  | toolPlanned (seq : Int64) (call : String) (endsTurn : Bool)
  | toolStarted (seq : Int64) (call : String)
  | toolResult (seq : Int64) (call : String) (status : ResultStatus)
  | cancelRequested (seq : Int64)
  | cancelApplied (seq turn : Int64) (code : TurnCode)
  | turnEnded (seq turn : Int64) (code : TurnCode)
  | checkpoint (seq coversTo : Int64)
  | sessionEnded (seq : Int64) (code : TurnCode)
  | childEndPublished (seq : Int64)
  | leaseLost
  | recovered (live exited missing : List String)
  | contextFull (method : String)
  | compactFailed (historyRefused : Bool)
  | closeRequested (seq : Int64)
  | limitReached (turn : Int64)
  | rewindRequested (seq to : Int64)
  | rewound (seq request coversTo : Int64) (cleared reappended : List Int64)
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
  | endSession (code : TurnCode) (refusedRewinds : List Int64 := [])
  | publishChildEnd (parent : String)
  | compactSkipped (reason : String)
  | rewind (request to : Int64) (cleared : List Int64)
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

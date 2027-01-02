import Cores.AgentSession.Types
import Cores.AgentSessionCodec

/-!
# `AgentSession.Wire`: the byte encoding of the core's types

`Codec.Wire` and `Codec.Mark` instances, as Go's `internal/core/agentsession/leancopy` writes,
reads and marks them, and as `agentsession.EncodeState` writes a checkpoint's `core_state`. An enum
is its Go constant's value as an `Int64`; an `Event` or an `Effect` is its constructor's number as
an `Int64`, then the constructor's fields. An `Int64` rather than a count, as a Go reader holds a
count to the bytes that remain. A mark leaves an enum as it is.
-/

namespace AgentSession

open Codec

/-- An enum's encoding: its value as an `Int64`; a reader refuses any other number. -/
@[instance_reducible]
def enumWire (toInt : α → Int64) (ofInt : Int64 → Option α) (h : ∀ a, ofInt (toInt a) = some a) :
    Wire α where
  put a rest := Wire.put (toInt a) rest
  get bs := match Wire.get (α := Int64) bs with
    | some (i, rest) => (ofInt i).map (·, rest)
    | none => none
  get_put a rest := by simp [h]

instance : Wire Phase := enumWire
  (fun | .idle => 0 | .starting => 1 | .running => 2 | .ending => 3)
  (fun i => if i = 0 then some .idle else if i = 1 then some .starting
    else if i = 2 then some .running else if i = 3 then some .ending else none)
  (by intro a; cases a <;> decide)

instance : Wire CancelState := enumWire
  (fun | .none => 0 | .cancelling => 1 | .cancelled => 2)
  (fun i => if i = 0 then some .none else if i = 1 then some .cancelling
    else if i = 2 then some .cancelled else none)
  (by intro a; cases a <;> decide)

instance : Wire SessionState := enumWire
  (fun | .active => 0 | .closing => 1 | .ending => 2 | .publishing => 3 | .closed => 4)
  (fun i => if i = 0 then some .active else if i = 1 then some .closing
    else if i = 2 then some .ending else if i = 3 then some .publishing
    else if i = 4 then some .closed else none)
  (by intro a; cases a <;> decide)

instance : Wire CallStatus := enumWire
  (fun | .planning => 0 | .planned => 1 | .started => 2 | .marking => 3 | .done => 4)
  (fun i => if i = 0 then some .planning else if i = 1 then some .planned
    else if i = 2 then some .started else if i = 3 then some .marking
    else if i = 4 then some .done else none)
  (by intro a; cases a <;> decide)

instance : Wire Placement := enumWire
  (fun | .executor => 0 | .driver => 1)
  (fun i => if i = 0 then some .executor else if i = 1 then some .driver else none)
  (by intro a; cases a <;> decide)

instance : Wire ResultStatus := enumWire
  (fun s => match s with
    | .ok => 0 | .error => 1 | .cancelled => 2 | .timeout => 3 | .mayHaveRun => 4 | .notStarted => 5)
  (fun i => if i = 0 then some .ok else if i = 1 then some .error
    else if i = 2 then some .cancelled else if i = 3 then some .timeout
    else if i = 4 then some .mayHaveRun else if i = 5 then some .notStarted else none)
  (by intro a; cases a <;> decide)

instance : Wire TurnCode := enumWire
  (fun | .done => 0 | .cancelled => 1 | .costLimit => 3 | .contextOverflow => 4
       | .modelRefused => 5 | .providerError => 6 | .refusedLoop => 7 | .closed => 8 | .outputLimit => 9
       | .stepLimit => 10 | .historyRefused => 11)
  (fun i => if i = 0 then some .done else if i = 1 then some .cancelled
    else if i = 3 then some .costLimit
    else if i = 4 then some .contextOverflow else if i = 5 then some .modelRefused
    else if i = 6 then some .providerError else if i = 7 then some .refusedLoop
    else if i = 8 then some .closed else if i = 9 then some .outputLimit
    else if i = 10 then some .stepLimit else if i = 11 then some .historyRefused else none)
  (by intro a; cases a <;> decide)

instance : Wire Fault := enumWire
  (fun | .none => 0 | .costLimit => 2 | .contextOverflow => 3 | .modelRefused => 4
       | .providerError => 5 | .refusedLoop => 6 | .outputLimit => 7 | .stepLimit => 8
       | .historyRefused => 9)
  (fun i => if i = 0 then some .none
    else if i = 2 then some .costLimit else if i = 3 then some .contextOverflow
    else if i = 4 then some .modelRefused else if i = 5 then some .providerError
    else if i = 6 then some .refusedLoop else if i = 7 then some .outputLimit
    else if i = 8 then some .stepLimit else if i = 9 then some .historyRefused else none)
  (by intro a; cases a <;> decide)

instance : Wire Call where
  put x rest := Wire.put x.id <| Wire.put x.placement <| Wire.put x.turn <| Wire.put x.status <|
    Wire.put x.opened <| Wire.put x.closed <| Wire.put x.endsTurn rest
  get bs := do
    let (id, bs) ← Wire.get (α := String) bs
    let (placement, bs) ← Wire.get bs
    let (turn, bs) ← Wire.get bs
    let (status, bs) ← Wire.get bs
    let (opened, bs) ← Wire.get bs
    let (closed, bs) ← Wire.get bs
    let (endsTurn, bs) ← Wire.get bs
    pure (⟨id, placement, turn, status, opened, closed, endsTurn⟩, bs)
  get_put x rest := by simp [bind, Option.bind]

instance : Wire ToolCall where
  put x rest := Wire.put x.id <| Wire.put x.placement rest
  get bs := do
    let (id, bs) ← Wire.get (α := String) bs
    let (placement, bs) ← Wire.get bs
    pure (⟨id, placement⟩, bs)
  get_put x rest := by simp [bind, Option.bind]

instance : Wire RewindReq where
  put x rest := Wire.put x.seq <| Wire.put x.to rest
  get bs := do
    let (q, bs) ← Wire.get bs
    let (t, bs) ← Wire.get bs
    pure (⟨q, t⟩, bs)
  get_put x rest := by simp [bind, Option.bind]

private def putStatePrefix (x : State) (rest : List UInt8) : List UInt8 :=
  Wire.put x.seq <| Wire.put x.parent <| Wire.put x.turn <| Wire.put x.phase <|
  Wire.put x.code <| Wire.put x.endedBy <| Wire.put x.step <| Wire.put x.calling <|
  Wire.put x.cancel <| Wire.put x.started <| Wire.put x.taken <| Wire.put x.joined <|
  Wire.put x.waiting <| Wire.put x.calls <| Wire.put x.floor <| Wire.put x.compacting <|
  Wire.put x.method <| Wire.put x.coversTo <| Wire.put x.session <| Wire.put x.endCode <|
  Wire.put x.lost rest

private def getStatePrefix [CountReader] (bs : List UInt8) : Option (State × List UInt8) := do
    let (seq, bs) ← Wire.get (α := Int64) bs
    let (parent, bs) ← Wire.get bs
    let (turn, bs) ← Wire.get bs
    let (phase, bs) ← Wire.get bs
    let (code, bs) ← Wire.get bs
    let (endedBy, bs) ← Wire.get bs
    let (step, bs) ← Wire.get bs
    let (calling, bs) ← Wire.get bs
    let (cancel, bs) ← Wire.get bs
    let (started, bs) ← Wire.get bs
    let (taken, bs) ← Wire.get bs
    let (joined, bs) ← Wire.get bs
    let (waiting, bs) ← Wire.get bs
    let (calls, bs) ← Wire.get bs
    let (floor, bs) ← Wire.get bs
    let (compacting, bs) ← Wire.get bs
    let (method, bs) ← Wire.get bs
    let (coversTo, bs) ← Wire.get bs
    let (session, bs) ← Wire.get bs
    let (endCode, bs) ← Wire.get bs
    let (lost, bs) ← Wire.get bs
    pure (⟨seq, parent, turn, phase, code, endedBy, step, calling, cancel, started, taken, joined,
      waiting, calls, floor, compacting, method, coversTo, session, endCode, lost, 0, false, [],
      false, []⟩, bs)

private def getRewindFields [CountReader] (s : State) (bs : List UInt8) : Option (State × List UInt8) := do
  let (oneTurn, bs) ← Wire.get bs
  let (rewinds, bs) ← Wire.get bs
  let (rewindWriting, bs) ← Wire.get bs
  let (reappending, bs) ← Wire.get bs
  pure ({ s with oneTurn, rewinds, rewindWriting, reappending }, bs)

private def getShown [CountReader] (s : State) (bs : List UInt8) : Option (State × List UInt8) := do
  let (shown, bs) ← Wire.get bs
  pure ({ s with shown }, bs)

/-- Decode the checkpoint in the layout named by its record. Layout 0 alone permits the fork's
optional rewind extension. Layout 1 has only `shown`; layout 2 has `shown` and all rewind fields. -/
def getCheckpointState [CountReader] (version : Int64) (bs : List UInt8) : Option (State × List UInt8) := do
  if version < 0 ∨ 2 < version then none
  else if bs.isEmpty then pure (default, bs)
  else
    let (s, bs) ← getStatePrefix bs
    if version = 0 then
      if bs.isEmpty then pure (s, bs) else getRewindFields s bs
    else
      let (s, bs) ← getShown s bs
      if version = 1 then pure (s, bs) else getRewindFields s bs

instance : Wire State where
  put x rest := putStatePrefix x <| Wire.put x.shown <| Wire.put x.oneTurn <| Wire.put x.rewinds <|
    Wire.put x.rewindWriting <| Wire.put x.reappending rest
  get bs := do
    let (s, bs) ← getStatePrefix bs
    let (s, bs) ← getShown s bs
    getRewindFields s bs
  get_put x rest := by
    cases x
    simp [putStatePrefix, getStatePrefix, getShown, getRewindFields, bind, Option.bind]

/-- A constructor's number, written as an `Int64` in front of its fields. -/
def tag (n : Int64) (rest : List UInt8) : List UInt8 := Wire.put n rest

instance : Wire Event where
  put x rest := match x with
    | .opened p o => tag 0 <| Wire.put p <| Wire.put o rest
    | .input q w => tag 1 <| Wire.put q <| Wire.put w rest
    | .turnStarted q t => tag 2 <| Wire.put q <| Wire.put t rest
    | .reply q t k r c f u => tag 3 <| Wire.put q <| Wire.put t <| Wire.put k <| Wire.put r <|
        Wire.put c <| Wire.put f <| Wire.put u rest
    | .toolPlanned q c e => tag 4 <| Wire.put q <| Wire.put c <| Wire.put e rest
    | .toolStarted q c => tag 5 <| Wire.put q <| Wire.put c rest
    | .toolResult q c st => tag 6 <| Wire.put q <| Wire.put c <| Wire.put st rest
    | .cancelRequested q => tag 7 <| Wire.put q rest
    | .cancelApplied q t c => tag 8 <| Wire.put q <| Wire.put t <| Wire.put c rest
    | .turnEnded q t c => tag 9 <| Wire.put q <| Wire.put t <| Wire.put c rest
    | .checkpoint q c => tag 10 <| Wire.put q <| Wire.put c rest
    | .sessionEnded q c => tag 11 <| Wire.put q <| Wire.put c rest
    | .childEndPublished q => tag 12 <| Wire.put q rest
    | .leaseLost => tag 13 rest
    | .recovered l x m => tag 14 <| Wire.put l <| Wire.put x <| Wire.put m rest
    | .contextFull m => tag 15 <| Wire.put m rest
    | .compactFailed r => tag 16 <| Wire.put r rest
    | .closeRequested q => tag 17 <| Wire.put q rest
    | .limitReached t => tag 18 <| Wire.put t rest
    | .rewindRequested q t => tag 19 <| Wire.put q <| Wire.put t rest
    | .rewound q r k c a => tag 20 <| Wire.put q <| Wire.put r <| Wire.put k <|
        Wire.put c <| Wire.put a rest
  get bs := match Wire.get (α := Int64) bs with
    | some (i, bs) =>
      if i = 0 then do
        let (p, bs) ← Wire.get bs
        let (o, bs) ← Wire.get bs
        pure (.opened p o, bs)
      else if i = 1 then do
        let (q, bs) ← Wire.get bs
        let (w, bs) ← Wire.get bs
        pure (.input q w, bs)
      else if i = 2 then do
        let (q, bs) ← Wire.get bs
        let (t, bs) ← Wire.get bs
        pure (.turnStarted q t, bs)
      else if i = 3 then do
        let (q, bs) ← Wire.get bs
        let (t, bs) ← Wire.get bs
        let (k, bs) ← Wire.get bs
        let (r, bs) ← Wire.get bs
        let (c, bs) ← Wire.get bs
        let (f, bs) ← Wire.get bs
        let (u, bs) ← Wire.get bs
        pure (.reply q t k r c f u, bs)
      else if i = 4 then do
        let (q, bs) ← Wire.get bs
        let (c, bs) ← Wire.get bs
        let (e, bs) ← Wire.get bs
        pure (.toolPlanned q c e, bs)
      else if i = 5 then do
        let (q, bs) ← Wire.get bs
        let (c, bs) ← Wire.get bs
        pure (.toolStarted q c, bs)
      else if i = 6 then do
        let (q, bs) ← Wire.get bs
        let (c, bs) ← Wire.get bs
        let (st, bs) ← Wire.get bs
        pure (.toolResult q c st, bs)
      else if i = 7 then do
        let (q, bs) ← Wire.get bs
        pure (.cancelRequested q, bs)
      else if i = 8 then do
        let (q, bs) ← Wire.get bs
        let (t, bs) ← Wire.get bs
        let (c, bs) ← Wire.get bs
        pure (.cancelApplied q t c, bs)
      else if i = 9 then do
        let (q, bs) ← Wire.get bs
        let (t, bs) ← Wire.get bs
        let (c, bs) ← Wire.get bs
        pure (.turnEnded q t c, bs)
      else if i = 10 then do
        let (q, bs) ← Wire.get bs
        let (c, bs) ← Wire.get bs
        pure (.checkpoint q c, bs)
      else if i = 11 then do
        let (q, bs) ← Wire.get bs
        let (c, bs) ← Wire.get bs
        pure (.sessionEnded q c, bs)
      else if i = 12 then do
        let (q, bs) ← Wire.get bs
        pure (.childEndPublished q, bs)
      else if i = 13 then pure (.leaseLost, bs)
      else if i = 14 then do
        let (l, bs) ← Wire.get bs
        let (x, bs) ← Wire.get bs
        let (m, bs) ← Wire.get bs
        pure (.recovered l x m, bs)
      else if i = 15 then do
        let (m, bs) ← Wire.get bs
        pure (.contextFull m, bs)
      else if i = 16 then do
        let (r, bs) ← Wire.get bs
        pure (.compactFailed r, bs)
      else if i = 17 then do
        let (q, bs) ← Wire.get bs
        pure (.closeRequested q, bs)
      else if i = 18 then do
        let (t, bs) ← Wire.get bs
        pure (.limitReached t, bs)
      else if i = 19 then do
        let (q, bs) ← Wire.get bs
        let (t, bs) ← Wire.get bs
        pure (.rewindRequested q t, bs)
      else if i = 20 then do
        let (q, bs) ← Wire.get bs
        let (r, bs) ← Wire.get bs
        let (k, bs) ← Wire.get bs
        let (c, bs) ← Wire.get bs
        let (a, bs) ← Wire.get bs
        pure (.rewound q r k c a, bs)
      else none
    | none => none
  get_put x rest := by cases x <;> simp [tag, bind, Option.bind]

instance : Wire Effect where
  put x rest := match x with
    | .startTurn t i => tag 0 <| Wire.put t <| Wire.put i rest
    | .callModel t k => tag 1 <| Wire.put t <| Wire.put k rest
    | .planTool c p => tag 2 <| Wire.put c <| Wire.put p rest
    | .runTool c => tag 3 <| Wire.put c rest
    | .killTool c => tag 4 <| Wire.put c rest
    | .applyCancel t k c => tag 5 <| Wire.put t <| Wire.put k <| Wire.put c rest
    | .markMayHaveRun c => tag 6 <| Wire.put c rest
    | .attach c => tag 7 <| Wire.put c rest
    | .endTurn c i b => tag 8 <| Wire.put c <| Wire.put i <| Wire.put b rest
    | .compact m b => tag 9 <| Wire.put m <| Wire.put b rest
    | .endSession c r => tag 10 <| Wire.put c <| Wire.put r rest
    | .publishChildEnd p => tag 11 <| Wire.put p rest
    | .compactSkipped r => tag 12 <| Wire.put r rest
    | .rewind r t c => tag 13 <| Wire.put r <| Wire.put t <| Wire.put c rest
  get bs := match Wire.get (α := Int64) bs with
    | some (i, bs) =>
      if i = 0 then do
        let (t, bs) ← Wire.get bs
        let (i, bs) ← Wire.get bs
        pure (.startTurn t i, bs)
      else if i = 1 then do
        let (t, bs) ← Wire.get bs
        let (k, bs) ← Wire.get bs
        pure (.callModel t k, bs)
      else if i = 2 then do
        let (c, bs) ← Wire.get bs
        let (p, bs) ← Wire.get bs
        pure (.planTool c p, bs)
      else if i = 3 then do
        let (c, bs) ← Wire.get bs
        pure (.runTool c, bs)
      else if i = 4 then do
        let (c, bs) ← Wire.get bs
        pure (.killTool c, bs)
      else if i = 5 then do
        let (t, bs) ← Wire.get bs
        let (k, bs) ← Wire.get bs
        let (c, bs) ← Wire.get bs
        pure (.applyCancel t k c, bs)
      else if i = 6 then do
        let (c, bs) ← Wire.get bs
        pure (.markMayHaveRun c, bs)
      else if i = 7 then do
        let (c, bs) ← Wire.get bs
        pure (.attach c, bs)
      else if i = 8 then do
        let (c, bs) ← Wire.get bs
        let (i, bs) ← Wire.get bs
        let (b, bs) ← Wire.get bs
        pure (.endTurn c i b, bs)
      else if i = 9 then do
        let (m, bs) ← Wire.get bs
        let (b, bs) ← Wire.get bs
        pure (.compact m b, bs)
      else if i = 10 then do
        let (c, bs) ← Wire.get bs
        let (r, bs) ← Wire.get bs
        pure (.endSession c r, bs)
      else if i = 11 then do
        let (p, bs) ← Wire.get bs
        pure (.publishChildEnd p, bs)
      else if i = 12 then do
        let (r, bs) ← Wire.get bs
        pure (.compactSkipped r, bs)
      else if i = 13 then do
        let (r, bs) ← Wire.get bs
        let (t, bs) ← Wire.get bs
        let (c, bs) ← Wire.get bs
        pure (.rewind r t c, bs)
      else none
    | none => none
  get_put x rest := by cases x <;> simp [tag, bind, Option.bind]

instance : Wire Head where
  put x rest := Wire.put x.epoch <| Wire.put x.expiresAt rest
  get bs := do
    let (epoch, bs) ← Wire.get (α := Int64) bs
    let (expiresAt, bs) ← Wire.get bs
    pure (⟨epoch, expiresAt⟩, bs)
  get_put x rest := by simp [bind, Option.bind]

instance : Wire Write where
  put x rest := Wire.put x.epoch rest
  get bs := do
    let (epoch, bs) ← Wire.get (α := Int64) bs
    pure (⟨epoch⟩, bs)
  get_put x rest := by simp [bind, Option.bind]

instance : Wire Entry where
  put x rest := Wire.put x.seq <| Wire.put x.dup rest
  get bs := do
    let (seq, bs) ← Wire.get (α := Int64) bs
    let (dup, bs) ← Wire.get bs
    pure (⟨seq, dup⟩, bs)
  get_put x rest := by simp [bind, Option.bind]

instance : Wire Ack where
  put x rest := Wire.put x.seq <| Wire.put x.dup rest
  get bs := do
    let (seq, bs) ← Wire.get (α := Int64) bs
    let (dup, bs) ← Wire.get bs
    pure (⟨seq, dup⟩, bs)
  get_put x rest := by simp [bind, Option.bind]

/-! ## Marks -/

instance : Mark Phase := ⟨fun _ a => a⟩
instance : Mark CancelState := ⟨fun _ a => a⟩
instance : Mark SessionState := ⟨fun _ a => a⟩
instance : Mark CallStatus := ⟨fun _ a => a⟩
instance : Mark Placement := ⟨fun _ a => a⟩
instance : Mark ResultStatus := ⟨fun _ a => a⟩
instance : Mark TurnCode := ⟨fun _ a => a⟩
instance : Mark Fault := ⟨fun _ a => a⟩

instance : Mark Call where
  mark p x := ⟨Mark.mark (p + 1) x.id, Mark.mark (p + 2) x.placement, Mark.mark (p + 3) x.turn,
    Mark.mark (p + 4) x.status, Mark.mark (p + 5) x.opened, Mark.mark (p + 6) x.closed,
    Mark.mark (p + 7) x.endsTurn⟩

instance : Mark ToolCall where
  mark p x := ⟨Mark.mark (p + 1) x.id, Mark.mark (p + 2) x.placement⟩

instance : Mark RewindReq where
  mark p x := ⟨Mark.mark (p + 1) x.seq, Mark.mark (p + 2) x.to⟩

instance : Mark State where
  mark p x := ⟨Mark.mark (p + 1) x.seq, Mark.mark (p + 2) x.parent, Mark.mark (p + 3) x.turn,
    Mark.mark (p + 4) x.phase, Mark.mark (p + 5) x.code, Mark.mark (p + 6) x.endedBy,
    Mark.mark (p + 7) x.step, Mark.mark (p + 8) x.calling, Mark.mark (p + 9) x.cancel,
    Mark.mark (p + 10) x.started, Mark.mark (p + 11) x.taken, Mark.mark (p + 12) x.joined,
    Mark.mark (p + 13) x.waiting, Mark.mark (p + 14) x.calls,
    Mark.mark (p + 15) x.floor, Mark.mark (p + 16) x.compacting, Mark.mark (p + 17) x.method,
    Mark.mark (p + 18) x.coversTo, Mark.mark (p + 19) x.session, Mark.mark (p + 20) x.endCode,
    Mark.mark (p + 21) x.lost, Mark.mark (p + 22) x.shown, Mark.mark (p + 23) x.oneTurn,
    Mark.mark (p + 24) x.rewinds, Mark.mark (p + 25) x.rewindWriting,
    Mark.mark (p + 26) x.reappending⟩

/-- A constructor's fields are marked as a record's: its first field at `p + 1`. -/
instance : Mark Event where
  mark p
    | .opened a o => .opened (Mark.mark (p + 1) a) (Mark.mark (p + 2) o)
    | .input q w => .input (Mark.mark (p + 1) q) (Mark.mark (p + 2) w)
    | .turnStarted q t => .turnStarted (Mark.mark (p + 1) q) (Mark.mark (p + 2) t)
    | .reply q t k r c f u => .reply (Mark.mark (p + 1) q) (Mark.mark (p + 2) t) (Mark.mark (p + 3) k)
        (Mark.mark (p + 4) r) (Mark.mark (p + 5) c) (Mark.mark (p + 6) f) (Mark.mark (p + 7) u)
    | .toolPlanned q c e =>
      .toolPlanned (Mark.mark (p + 1) q) (Mark.mark (p + 2) c) (Mark.mark (p + 3) e)
    | .toolStarted q c => .toolStarted (Mark.mark (p + 1) q) (Mark.mark (p + 2) c)
    | .toolResult q c st => .toolResult (Mark.mark (p + 1) q) (Mark.mark (p + 2) c) (Mark.mark (p + 3) st)
    | .cancelRequested q => .cancelRequested (Mark.mark (p + 1) q)
    | .cancelApplied q t c =>
      .cancelApplied (Mark.mark (p + 1) q) (Mark.mark (p + 2) t) (Mark.mark (p + 3) c)
    | .turnEnded q t c => .turnEnded (Mark.mark (p + 1) q) (Mark.mark (p + 2) t) (Mark.mark (p + 3) c)
    | .checkpoint q c => .checkpoint (Mark.mark (p + 1) q) (Mark.mark (p + 2) c)
    | .sessionEnded q c => .sessionEnded (Mark.mark (p + 1) q) (Mark.mark (p + 2) c)
    | .childEndPublished q => .childEndPublished (Mark.mark (p + 1) q)
    | .leaseLost => .leaseLost
    | .recovered l x m => .recovered (Mark.mark (p + 1) l) (Mark.mark (p + 2) x) (Mark.mark (p + 3) m)
    | .contextFull m => .contextFull (Mark.mark (p + 1) m)
    | .compactFailed r => .compactFailed (Mark.mark (p + 1) r)
    | .closeRequested q => .closeRequested (Mark.mark (p + 1) q)
    | .limitReached t => .limitReached (Mark.mark (p + 1) t)
    | .rewindRequested q t => .rewindRequested (Mark.mark (p + 1) q) (Mark.mark (p + 2) t)
    | .rewound q r k c a => .rewound (Mark.mark (p + 1) q) (Mark.mark (p + 2) r)
        (Mark.mark (p + 3) k) (Mark.mark (p + 4) c) (Mark.mark (p + 5) a)

instance : Mark Effect where
  mark p
    | .startTurn t i => .startTurn (Mark.mark (p + 1) t) (Mark.mark (p + 2) i)
    | .callModel t k => .callModel (Mark.mark (p + 1) t) (Mark.mark (p + 2) k)
    | .planTool c pl => .planTool (Mark.mark (p + 1) c) (Mark.mark (p + 2) pl)
    | .runTool c => .runTool (Mark.mark (p + 1) c)
    | .killTool c => .killTool (Mark.mark (p + 1) c)
    | .applyCancel t k c => .applyCancel (Mark.mark (p + 1) t) (Mark.mark (p + 2) k) (Mark.mark (p + 3) c)
    | .markMayHaveRun c => .markMayHaveRun (Mark.mark (p + 1) c)
    | .attach c => .attach (Mark.mark (p + 1) c)
    | .endTurn c i b => .endTurn (Mark.mark (p + 1) c) (Mark.mark (p + 2) i) (Mark.mark (p + 3) b)
    | .compact m b => .compact (Mark.mark (p + 1) m) (Mark.mark (p + 2) b)
    | .endSession c r => .endSession (Mark.mark (p + 1) c) (Mark.mark (p + 2) r)
    | .publishChildEnd a => .publishChildEnd (Mark.mark (p + 1) a)
    | .compactSkipped r => .compactSkipped (Mark.mark (p + 1) r)
    | .rewind r t c => .rewind (Mark.mark (p + 1) r) (Mark.mark (p + 2) t) (Mark.mark (p + 3) c)

/-! ## Each instance's law, by name -/

theorem state_get_put (v : State) (rest : List UInt8) : Wire.get (Wire.put v rest) = some (v, rest) :=
  Wire.get_put v rest
theorem event_get_put (v : Event) (rest : List UInt8) : Wire.get (Wire.put v rest) = some (v, rest) :=
  Wire.get_put v rest
theorem effect_get_put (v : Effect) (rest : List UInt8) :
    Wire.get (Wire.put v rest) = some (v, rest) :=
  Wire.get_put v rest

/-- info: 'AgentSession.state_get_put' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms state_get_put
/-- info: 'AgentSession.event_get_put' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms event_get_put
/-- info: 'AgentSession.effect_get_put' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms effect_get_put

end AgentSession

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

instance : Wire EvidenceScope := enumWire
  (fun | .generation => 0 | .sessionCgroup => 1)
  (fun i => if i = 0 then some .generation else if i = 1 then some .sessionCgroup else none)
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
       | .modelRefused => 5 | .providerError => 6 | .refusedLoop => 7 | .outputLimit => 9
       | .stepLimit => 10 | .historyRefused => 11)
  (fun i => if i = 0 then some .done else if i = 1 then some .cancelled
    else if i = 3 then some .costLimit
    else if i = 4 then some .contextOverflow else if i = 5 then some .modelRefused
    else if i = 6 then some .providerError else if i = 7 then some .refusedLoop
    else if i = 9 then some .outputLimit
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

instance : Wire Stop where
  put x rest := Wire.put x.seq <| Wire.put x.asked <| Wire.put x.completing <| Wire.put x.settled rest
  get bs := do
    let (seq, bs) ← Wire.get (α := Int64) bs
    let (asked, bs) ← Wire.get bs
    let (completing, bs) ← Wire.get bs
    let (settled, bs) ← Wire.get bs
    pure (⟨seq, asked, completing, settled⟩, bs)
  get_put x rest := by simp [bind, Option.bind]

instance : Wire ChildAsk where
  put x rest := Wire.put x.child <| Wire.put x.request rest
  get bs := do
    let (child, bs) ← Wire.get (α := String) bs
    let (request, bs) ← Wire.get bs
    pure (⟨child, request⟩, bs)
  get_put x rest := by simp [bind, Option.bind]

instance : Wire Incarnation where
  put x rest := Wire.put x.executor <| Wire.put x.id rest
  get bs := do
    let (executor, bs) ← Wire.get (α := String) bs
    let (id, bs) ← Wire.get bs
    pure (⟨executor, id⟩, bs)
  get_put x rest := by simp [bind, Option.bind]

instance : Wire EvidenceWait where
  put x rest := Wire.put x.incarnation <| Wire.put x.lastStarted <| Wire.put x.covered <|
    Wire.put x.lost rest
  get bs := do
    let (incarnation, bs) ← Wire.get (α := Incarnation) bs
    let (lastStarted, bs) ← Wire.get bs
    let (covered, bs) ← Wire.get bs
    let (lost, bs) ← Wire.get bs
    pure (⟨incarnation, lastStarted, covered, lost⟩, bs)
  get_put x rest := by simp [bind, Option.bind]

instance : Mark Stop where
  mark p x := ⟨Mark.mark (p + 1) x.seq, Mark.mark (p + 2) x.asked,
    Mark.mark (p + 3) x.completing, Mark.mark (p + 4) x.settled⟩

instance : Mark ChildAsk where
  mark p x := ⟨Mark.mark (p + 1) x.child, Mark.mark (p + 2) x.request⟩

instance : Mark Incarnation where
  mark p x := ⟨Mark.mark (p + 1) x.executor, Mark.mark (p + 2) x.id⟩

instance : Mark EvidenceWait where
  mark p x := ⟨Mark.mark (p + 1) x.incarnation, Mark.mark (p + 2) x.lastStarted,
    Mark.mark (p + 3) x.covered, Mark.mark (p + 4) x.lost⟩

instance : Wire State where
  put x rest := Wire.put x.seq <| Wire.put x.parent <| Wire.put x.turn <| Wire.put x.phase <|
    Wire.put x.code <| Wire.put x.endedBy <| Wire.put x.step <| Wire.put x.calling <|
    Wire.put x.cancel <|
    Wire.put x.started <| Wire.put x.taken <| Wire.put x.joined <| Wire.put x.waiting <|
    Wire.put x.calls <|
    Wire.put x.floor <|
    Wire.put x.compacting <| Wire.put x.method <| Wire.put x.coversTo <|
    Wire.put x.stops <| Wire.put x.awaiting <| Wire.put x.held <| Wire.put x.awaitingEvidence <|
    Wire.put x.asking <| Wire.put x.evidenceRound <| Wire.put x.lost <| Wire.put x.shown rest
  get bs := do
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
    let (stops, bs) ← Wire.get bs
    let (awaiting, bs) ← Wire.get bs
    let (held, bs) ← Wire.get bs
    let (awaitingEvidence, bs) ← Wire.get bs
    let (asking, bs) ← Wire.get bs
    let (evidenceRound, bs) ← Wire.get bs
    let (lost, bs) ← Wire.get bs
    let (shown, bs) ← Wire.get bs
    pure (⟨seq, parent, turn, phase, code, endedBy, step, calling, cancel, started, taken, joined,
      waiting, calls, floor, compacting, method, coversTo, stops, awaiting, held, awaitingEvidence,
      asking, evidenceRound, lost, shown⟩, bs)
  get_put x rest := by simp [bind, Option.bind]

/-- A constructor's number, written as an `Int64` in front of its fields. -/
def tag (n : Int64) (rest : List UInt8) : List UInt8 := Wire.put n rest

instance : Wire Event where
  put x rest := match x with
    | .opened p => tag 0 <| Wire.put p rest
    | .input q w => tag 1 <| Wire.put q <| Wire.put w rest
    | .turnStarted q t => tag 2 <| Wire.put q <| Wire.put t rest
    | .reply q t k r c f u => tag 3 <| Wire.put q <| Wire.put t <| Wire.put k <| Wire.put r <|
        Wire.put c <| Wire.put f <| Wire.put u rest
    | .toolPlanned q c e => tag 4 <| Wire.put q <| Wire.put c <| Wire.put e rest
    | .toolStarted q c i => tag 5 <| Wire.put q <| Wire.put c <| Wire.put i rest
    | .toolResult q c st => tag 6 <| Wire.put q <| Wire.put c <| Wire.put st rest
    | .cancelRequested q => tag 7 <| Wire.put q rest
    | .cancelApplied q t c => tag 8 <| Wire.put q <| Wire.put t <| Wire.put c rest
    | .turnEnded q t c => tag 9 <| Wire.put q <| Wire.put t <| Wire.put c rest
    | .checkpoint q c => tag 10 <| Wire.put q <| Wire.put c rest
    | .leaseLost => tag 13 rest
    | .recovered l x m => tag 14 <| Wire.put l <| Wire.put x <| Wire.put m rest
    | .contextFull m => tag 15 <| Wire.put m rest
    | .compactFailed r s => tag 16 <| Wire.put r <| Wire.put s rest
    | .limitReached t => tag 18 <| Wire.put t rest
    | .stopRequested q o => tag 19 <| Wire.put q <| Wire.put o rest
    | .childrenStopping q r c => tag 20 <| Wire.put q <| Wire.put r <| Wire.put c rest
    | .childStopped q c r => tag 21 <| Wire.put q <| Wire.put c <| Wire.put r rest
    | .stopComplete q r => tag 22 <| Wire.put q <| Wire.put r rest
    | .holdSet q o => tag 23 <| Wire.put q <| Wire.put o rest
    | .holdReleased q o => tag 24 <| Wire.put q <| Wire.put o rest
    | .processesEnded q i g c sc => tag 25 <| Wire.put q <| Wire.put i <| Wire.put g <|
        Wire.put c <| Wire.put sc rest
    | .processesLost q i => tag 26 <| Wire.put q <| Wire.put i rest
    | .callsFenced q i => tag 27 <| Wire.put q <| Wire.put i rest
    | .evidenceAsked q r u => tag 28 <| Wire.put q <| Wire.put r <| Wire.put u rest
    | .completeRefused r => tag 29 <| Wire.put r rest
    | .retryStops => tag 30 rest
  get bs := match Wire.get (α := Int64) bs with
    | some (i, bs) =>
      if i = 0 then do
        let (p, bs) ← Wire.get bs
        pure (.opened p, bs)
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
        let (n, bs) ← Wire.get bs
        pure (.toolStarted q c n, bs)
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
        let (s, bs) ← Wire.get bs
        pure (.compactFailed r s, bs)
      else if i = 18 then do
        let (t, bs) ← Wire.get bs
        pure (.limitReached t, bs)
      else if i = 19 then do
        let (q, bs) ← Wire.get bs
        let (o, bs) ← Wire.get bs
        pure (.stopRequested q o, bs)
      else if i = 20 then do
        let (q, bs) ← Wire.get bs
        let (r, bs) ← Wire.get bs
        let (c, bs) ← Wire.get bs
        pure (.childrenStopping q r c, bs)
      else if i = 21 then do
        let (q, bs) ← Wire.get bs
        let (c, bs) ← Wire.get bs
        let (r, bs) ← Wire.get bs
        pure (.childStopped q c r, bs)
      else if i = 22 then do
        let (q, bs) ← Wire.get bs
        let (r, bs) ← Wire.get bs
        pure (.stopComplete q r, bs)
      else if i = 23 then do
        let (q, bs) ← Wire.get bs
        let (o, bs) ← Wire.get bs
        pure (.holdSet q o, bs)
      else if i = 24 then do
        let (q, bs) ← Wire.get bs
        let (o, bs) ← Wire.get bs
        pure (.holdReleased q o, bs)
      else if i = 25 then do
        let (q, bs) ← Wire.get bs
        let (n, bs) ← Wire.get bs
        let (g, bs) ← Wire.get bs
        let (c, bs) ← Wire.get bs
        let (sc, bs) ← Wire.get bs
        pure (.processesEnded q n g c sc, bs)
      else if i = 26 then do
        let (q, bs) ← Wire.get bs
        let (n, bs) ← Wire.get bs
        pure (.processesLost q n, bs)
      else if i = 27 then do
        let (q, bs) ← Wire.get bs
        let (n, bs) ← Wire.get bs
        pure (.callsFenced q n, bs)
      else if i = 28 then do
        let (q, bs) ← Wire.get bs
        let (r, bs) ← Wire.get bs
        let (u, bs) ← Wire.get bs
        pure (.evidenceAsked q r u, bs)
      else if i = 29 then do
        let (r, bs) ← Wire.get bs
        pure (.completeRefused r, bs)
      else if i = 30 then pure (.retryStops, bs)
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
    | .compactSkipped r => tag 12 <| Wire.put r rest
    | .endProcesses r i => tag 13 <| Wire.put r <| Wire.put i rest
    | .completeStop r s => tag 14 <| Wire.put r <| Wire.put s rest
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
      else if i = 12 then do
        let (r, bs) ← Wire.get bs
        pure (.compactSkipped r, bs)
      else if i = 13 then do
        let (r, bs) ← Wire.get bs
        let (n, bs) ← Wire.get bs
        pure (.endProcesses r n, bs)
      else if i = 14 then do
        let (r, bs) ← Wire.get bs
        let (s, bs) ← Wire.get bs
        pure (.completeStop r s, bs)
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
instance : Mark CallStatus := ⟨fun _ a => a⟩
instance : Mark Placement := ⟨fun _ a => a⟩
instance : Mark EvidenceScope := ⟨fun _ a => a⟩
instance : Mark ResultStatus := ⟨fun _ a => a⟩
instance : Mark TurnCode := ⟨fun _ a => a⟩
instance : Mark Fault := ⟨fun _ a => a⟩

instance : Mark Call where
  mark p x := ⟨Mark.mark (p + 1) x.id, Mark.mark (p + 2) x.placement, Mark.mark (p + 3) x.turn,
    Mark.mark (p + 4) x.status, Mark.mark (p + 5) x.opened, Mark.mark (p + 6) x.closed,
    Mark.mark (p + 7) x.endsTurn⟩

instance : Mark ToolCall where
  mark p x := ⟨Mark.mark (p + 1) x.id, Mark.mark (p + 2) x.placement⟩

instance : Mark State where
  mark p x := ⟨Mark.mark (p + 1) x.seq, Mark.mark (p + 2) x.parent, Mark.mark (p + 3) x.turn,
    Mark.mark (p + 4) x.phase, Mark.mark (p + 5) x.code, Mark.mark (p + 6) x.endedBy,
    Mark.mark (p + 7) x.step, Mark.mark (p + 8) x.calling, Mark.mark (p + 9) x.cancel,
    Mark.mark (p + 10) x.started, Mark.mark (p + 11) x.taken, Mark.mark (p + 12) x.joined,
    Mark.mark (p + 13) x.waiting, Mark.mark (p + 14) x.calls,
    Mark.mark (p + 15) x.floor, Mark.mark (p + 16) x.compacting, Mark.mark (p + 17) x.method,
    Mark.mark (p + 18) x.coversTo, Mark.mark (p + 19) x.stops, Mark.mark (p + 20) x.awaiting,
    Mark.mark (p + 21) x.held, Mark.mark (p + 22) x.awaitingEvidence, Mark.mark (p + 23) x.asking,
    Mark.mark (p + 24) x.evidenceRound, Mark.mark (p + 25) x.lost, Mark.mark (p + 26) x.shown⟩

/-- A constructor's fields are marked as a record's: its first field at `p + 1`. -/
instance : Mark Event where
  mark p
    | .opened a => .opened (Mark.mark (p + 1) a)
    | .input q w => .input (Mark.mark (p + 1) q) (Mark.mark (p + 2) w)
    | .turnStarted q t => .turnStarted (Mark.mark (p + 1) q) (Mark.mark (p + 2) t)
    | .reply q t k r c f u => .reply (Mark.mark (p + 1) q) (Mark.mark (p + 2) t) (Mark.mark (p + 3) k)
        (Mark.mark (p + 4) r) (Mark.mark (p + 5) c) (Mark.mark (p + 6) f) (Mark.mark (p + 7) u)
    | .toolPlanned q c e =>
      .toolPlanned (Mark.mark (p + 1) q) (Mark.mark (p + 2) c) (Mark.mark (p + 3) e)
    | .toolStarted q c i =>
      .toolStarted (Mark.mark (p + 1) q) (Mark.mark (p + 2) c) (Mark.mark (p + 3) i)
    | .toolResult q c st => .toolResult (Mark.mark (p + 1) q) (Mark.mark (p + 2) c) (Mark.mark (p + 3) st)
    | .cancelRequested q => .cancelRequested (Mark.mark (p + 1) q)
    | .cancelApplied q t c =>
      .cancelApplied (Mark.mark (p + 1) q) (Mark.mark (p + 2) t) (Mark.mark (p + 3) c)
    | .turnEnded q t c => .turnEnded (Mark.mark (p + 1) q) (Mark.mark (p + 2) t) (Mark.mark (p + 3) c)
    | .checkpoint q c => .checkpoint (Mark.mark (p + 1) q) (Mark.mark (p + 2) c)
    | .leaseLost => .leaseLost
    | .recovered l x m => .recovered (Mark.mark (p + 1) l) (Mark.mark (p + 2) x) (Mark.mark (p + 3) m)
    | .contextFull m => .contextFull (Mark.mark (p + 1) m)
    | .compactFailed r s => .compactFailed (Mark.mark (p + 1) r) (Mark.mark (p + 2) s)
    | .limitReached t => .limitReached (Mark.mark (p + 1) t)
    | .stopRequested q o => .stopRequested (Mark.mark (p + 1) q) (Mark.mark (p + 2) o)
    | .childrenStopping q r c =>
      .childrenStopping (Mark.mark (p + 1) q) (Mark.mark (p + 2) r) (Mark.mark (p + 3) c)
    | .childStopped q c r =>
      .childStopped (Mark.mark (p + 1) q) (Mark.mark (p + 2) c) (Mark.mark (p + 3) r)
    | .stopComplete q r => .stopComplete (Mark.mark (p + 1) q) (Mark.mark (p + 2) r)
    | .holdSet q o => .holdSet (Mark.mark (p + 1) q) (Mark.mark (p + 2) o)
    | .holdReleased q o => .holdReleased (Mark.mark (p + 1) q) (Mark.mark (p + 2) o)
    | .processesEnded q i g c sc => .processesEnded (Mark.mark (p + 1) q) (Mark.mark (p + 2) i)
        (Mark.mark (p + 3) g) (Mark.mark (p + 4) c) (Mark.mark (p + 5) sc)
    | .processesLost q i => .processesLost (Mark.mark (p + 1) q) (Mark.mark (p + 2) i)
    | .callsFenced q i => .callsFenced (Mark.mark (p + 1) q) (Mark.mark (p + 2) i)
    | .evidenceAsked q r u =>
      .evidenceAsked (Mark.mark (p + 1) q) (Mark.mark (p + 2) r) (Mark.mark (p + 3) u)
    | .completeRefused r => .completeRefused (Mark.mark (p + 1) r)
    | .retryStops => .retryStops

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
    | .compactSkipped r => .compactSkipped (Mark.mark (p + 1) r)
    | .endProcesses r i => .endProcesses (Mark.mark (p + 1) r) (Mark.mark (p + 2) i)
    | .completeStop r s => .completeStop (Mark.mark (p + 1) r) (Mark.mark (p + 2) s)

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

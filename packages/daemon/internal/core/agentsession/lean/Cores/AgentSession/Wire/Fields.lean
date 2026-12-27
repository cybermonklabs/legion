import Cores.AgentSession.Types
import Cores.AgentSessionCodec

namespace AgentSession

open Codec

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
def tag (n : Int64) (rest : List UInt8) : List UInt8 := Wire.put n rest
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
end AgentSession

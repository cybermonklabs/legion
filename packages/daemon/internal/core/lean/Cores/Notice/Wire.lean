import Cores.Notice.State
import Cores.Codec

/-!
# The byte encoding of the notice core's types

`Codec.Wire` and `Codec.Mark` for the model's types, as Go's `internal/core/notice/leancopy` writes,
reads and marks them. A `Nat` (an id, a role, a time, a count of publishes) is a count: an unsigned
LEB128 varint. A constructor is its index as a count, then its fields in the order the model
declares them; a structure is its fields in that order, and a pair its two halves. Go maps each id
and role string onto a number in the order it first meets them, so the model's numbers are Go's
strings one to one.

A mark leaves each constructor as it is and marks its fields by place, as `Cores/Codec.lean` marks
a record: a `Nat` at place `p` gains `p`. A Go encoding that numbers two constructors otherwise than
this one is left to the step's comparison, where the copy reads each constructor by what it means.
-/

namespace Notice

open Codec

instance : Wire Nat where
  put := putCount
  get := getCount
  get_put := getCount_putCount

instance [Wire α] [Wire β] : Wire (α × β) where
  put x rest := Wire.put x.1 (Wire.put x.2 rest)
  get bs := do
    let (a, bs) ← Wire.get bs
    let (b, bs) ← Wire.get bs
    pure ((a, b), bs)
  get_put x rest := by simp [bind, Option.bind]

instance : Wire Target where
  put
    | .role r, rest => putCount 0 (Wire.put r rest)
    | .controller, rest => putCount 1 rest
  get bs := do
    let (tag, bs) ← getCount bs
    match tag with
    | 0 =>
      let (r, bs) ← Wire.get bs
      pure (.role r, bs)
    | 1 => pure (.controller, bs)
    | _ => none
  get_put x rest := by cases x <;> simp [bind, Option.bind, getCount_putCount]

instance : Wire Kind where
  put
    | .plain, rest => putCount 0 rest
    | .upgrade, rest => putCount 1 rest
    | .livePlain, rest => putCount 2 rest
    | .liveUpgrade, rest => putCount 3 rest
  get bs := do
    let (tag, bs) ← getCount bs
    match tag with
    | 0 => pure (.plain, bs)
    | 1 => pure (.upgrade, bs)
    | 2 => pure (.livePlain, bs)
    | 3 => pure (.liveUpgrade, bs)
    | _ => none
  get_put x rest := by cases x <;> simp [bind, Option.bind, getCount_putCount]

instance : Wire HolderState where
  put
    | .running, rest => putCount 0 rest
    | .startable, rest => putCount 1 rest
    | .notStartable, rest => putCount 2 rest
    | .suspended, rest => putCount 3 rest
    | .notAdmitted, rest => putCount 4 rest
    | .none, rest => putCount 5 rest
  get bs := do
    let (tag, bs) ← getCount bs
    match tag with
    | 0 => pure (.running, bs)
    | 1 => pure (.startable, bs)
    | 2 => pure (.notStartable, bs)
    | 3 => pure (.suspended, bs)
    | 4 => pure (.notAdmitted, bs)
    | 5 => pure (.none, bs)
    | _ => none
  get_put x rest := by cases x <;> simp [bind, Option.bind, getCount_putCount]

instance : Wire Holder where
  put x rest := Wire.put x.state <| Wire.put x.eligible <| Wire.put x.liveEligible rest
  get bs := do
    let (state, bs) ← Wire.get bs
    let (eligible, bs) ← Wire.get bs
    let (liveEligible, bs) ← Wire.get bs
    pure (⟨state, eligible, liveEligible⟩, bs)
  get_put x rest := by simp [bind, Option.bind]

instance : Wire Notice where
  put x rest := Wire.put x.id <| Wire.put x.to <| Wire.put x.kind <| Wire.put x.created <|
    Wire.put x.attempts <| Wire.put x.sent <| Wire.put x.awaiting rest
  get bs := do
    let (id, bs) ← Wire.get bs
    let (to, bs) ← Wire.get bs
    let (kind, bs) ← Wire.get bs
    let (created, bs) ← Wire.get bs
    let (attempts, bs) ← Wire.get bs
    let (sent, bs) ← Wire.get bs
    let (awaiting, bs) ← Wire.get bs
    pure (⟨id, to, kind, created, attempts, sent, awaiting⟩, bs)
  get_put x rest := by simp [bind, Option.bind]

instance : Wire State where
  put x rest := Wire.put x.notices <| Wire.put x.holders <| Wire.put x.controller <|
    Wire.put x.now rest
  get bs := do
    let (notices, bs) ← Wire.get bs
    let (holders, bs) ← Wire.get bs
    let (controller, bs) ← Wire.get bs
    let (now, bs) ← Wire.get bs
    pure (⟨notices, holders, controller, now⟩, bs)
  get_put x rest := by simp [bind, Option.bind]

instance : Wire Refusal where
  put
    | .mode, rest => putCount 0 rest
    | .denied, rest => putCount 1 rest
    | .message, rest => putCount 2 rest
  get bs := do
    let (tag, bs) ← getCount bs
    match tag with
    | 0 => pure (.mode, bs)
    | 1 => pure (.denied, bs)
    | 2 => pure (.message, bs)
    | _ => none
  get_put x rest := by cases x <;> simp [bind, Option.bind, getCount_putCount]

instance : Wire Outcome where
  put
    | .stored, rest => putCount 0 rest
    | .held, rest => putCount 1 rest
    | .refused why, rest => putCount 2 (Wire.put why rest)
    | .failed, rest => putCount 3 rest
  get bs := do
    let (tag, bs) ← getCount bs
    match tag with
    | 0 => pure (.stored, bs)
    | 1 => pure (.held, bs)
    | 2 =>
      let (why, bs) ← Wire.get bs
      pure (.refused why, bs)
    | 3 => pure (.failed, bs)
    | _ => none
  get_put x rest := by cases x <;> simp [bind, Option.bind, getCount_putCount]

instance : Wire Event where
  put
    | .raise n t k at_, rest => putCount 0 (Wire.put n (Wire.put t (Wire.put k (Wire.put at_ rest))))
    | .result n a o at_, rest => putCount 1 (Wire.put n (Wire.put a (Wire.put o (Wire.put at_ rest))))
    | .holder t h at_, rest => putCount 2 (Wire.put t (Wire.put h (Wire.put at_ rest)))
    | .tick at_, rest => putCount 3 (Wire.put at_ rest)
    | .expired n t at_, rest => putCount 4 (Wire.put n (Wire.put t (Wire.put at_ rest)))
    | .taken n t at_, rest => putCount 5 (Wire.put n (Wire.put t (Wire.put at_ rest)))
    | .withdrawUnsent n at_, rest => putCount 6 (Wire.put n (Wire.put at_ rest))
  get bs := do
    let (tag, bs) ← getCount bs
    match tag with
    | 0 =>
      let (n, bs) ← Wire.get bs
      let (t, bs) ← Wire.get bs
      let (k, bs) ← Wire.get bs
      let (at_, bs) ← Wire.get bs
      pure (.raise n t k at_, bs)
    | 1 =>
      let (n, bs) ← Wire.get bs
      let (a, bs) ← Wire.get bs
      let (o, bs) ← Wire.get bs
      let (at_, bs) ← Wire.get bs
      pure (.result n a o at_, bs)
    | 2 =>
      let (t, bs) ← Wire.get bs
      let (h, bs) ← Wire.get bs
      let (at_, bs) ← Wire.get bs
      pure (.holder t h at_, bs)
    | 3 =>
      let (at_, bs) ← Wire.get bs
      pure (.tick at_, bs)
    | 4 =>
      let (n, bs) ← Wire.get bs
      let (t, bs) ← Wire.get bs
      let (at_, bs) ← Wire.get bs
      pure (.expired n t at_, bs)
    | 5 =>
      let (n, bs) ← Wire.get bs
      let (t, bs) ← Wire.get bs
      let (at_, bs) ← Wire.get bs
      pure (.taken n t at_, bs)
    | 6 =>
      let (n, bs) ← Wire.get bs
      let (at_, bs) ← Wire.get bs
      pure (.withdrawUnsent n at_, bs)
    | _ => none
  get_put x rest := by cases x <;> simp [bind, Option.bind, getCount_putCount]

instance : Wire Effect where
  put
    | .deliver n r a kf, rest => putCount 0 (Wire.put n (Wire.put r (Wire.put a (Wire.put kf rest))))
    | .start n t, rest => putCount 1 (Wire.put n (Wire.put t rest))
    | .escalate n a kf, rest => putCount 2 (Wire.put n (Wire.put a (Wire.put kf rest)))
    | .issue n, rest => putCount 3 (Wire.put n rest)
    | .alert n, rest => putCount 4 (Wire.put n rest)
  get bs := do
    let (tag, bs) ← getCount bs
    match tag with
    | 0 =>
      let (n, bs) ← Wire.get bs
      let (r, bs) ← Wire.get bs
      let (a, bs) ← Wire.get bs
      let (kf, bs) ← Wire.get bs
      pure (.deliver n r a kf, bs)
    | 1 =>
      let (n, bs) ← Wire.get bs
      let (t, bs) ← Wire.get bs
      pure (.start n t, bs)
    | 2 =>
      let (n, bs) ← Wire.get bs
      let (a, bs) ← Wire.get bs
      let (kf, bs) ← Wire.get bs
      pure (.escalate n a kf, bs)
    | 3 =>
      let (n, bs) ← Wire.get bs
      pure (.issue n, bs)
    | 4 =>
      let (n, bs) ← Wire.get bs
      pure (.alert n, bs)
    | _ => none
  get_put x rest := by cases x <;> simp [bind, Option.bind, getCount_putCount]

instance : Wire Limits where
  put x rest := Wire.put x.keep <| Wire.put x.lag <| Wire.put x.grain rest
  get bs := do
    let (keep, bs) ← Wire.get bs
    let (lag, bs) ← Wire.get bs
    let (grain, bs) ← Wire.get bs
    pure (⟨keep, lag, grain⟩, bs)
  get_put x rest := by simp [bind, Option.bind]

/-- What the notice core's link holds between events: the limits and the state. -/
structure NoticeRun where
  limits : Limits
  state : State
  deriving DecidableEq, Repr

instance : Wire NoticeRun where
  put x rest := Wire.put x.limits <| Wire.put x.state rest
  get bs := do
    let (limits, bs) ← Wire.get bs
    let (state, bs) ← Wire.get bs
    pure (⟨limits, state⟩, bs)
  get_put x rest := by simp [bind, Option.bind]

/-! ## Marks -/

instance : Mark Nat := ⟨fun p n => n + p⟩

instance [Mark α] [Mark β] : Mark (α × β) := ⟨fun p x => (Mark.mark (p + 1) x.1, Mark.mark (p + 2) x.2)⟩

instance : Mark Target where
  mark p
    | .role r => .role (Mark.mark (p + 1) r)
    | .controller => .controller

instance : Mark Kind := ⟨fun _ k => k⟩
instance : Mark HolderState := ⟨fun _ h => h⟩
instance : Mark Refusal := ⟨fun _ r => r⟩

instance : Mark Holder where
  mark p x := ⟨Mark.mark (p + 1) x.state, Mark.mark (p + 2) x.eligible, Mark.mark (p + 3) x.liveEligible⟩

instance : Mark Notice where
  mark p x := ⟨Mark.mark (p + 1) x.id, Mark.mark (p + 2) x.to, Mark.mark (p + 3) x.kind,
    Mark.mark (p + 4) x.created, Mark.mark (p + 5) x.attempts, Mark.mark (p + 6) x.sent,
    Mark.mark (p + 7) x.awaiting⟩

instance : Mark State where
  mark p x := ⟨Mark.mark (p + 1) x.notices, Mark.mark (p + 2) x.holders,
    Mark.mark (p + 3) x.controller, Mark.mark (p + 4) x.now⟩

instance : Mark Outcome where
  mark p
    | .refused why => .refused (Mark.mark (p + 1) why)
    | o => o

instance : Mark Event where
  mark p
    | .raise n t k at_ => .raise (Mark.mark (p + 1) n) (Mark.mark (p + 2) t) (Mark.mark (p + 3) k)
        (Mark.mark (p + 4) at_)
    | .result n a o at_ => .result (Mark.mark (p + 1) n) (Mark.mark (p + 2) a)
        (Mark.mark (p + 3) o) (Mark.mark (p + 4) at_)
    | .holder t h at_ => .holder (Mark.mark (p + 1) t) (Mark.mark (p + 2) h) (Mark.mark (p + 3) at_)
    | .tick at_ => .tick (Mark.mark (p + 1) at_)
    | .expired n t at_ => .expired (Mark.mark (p + 1) n) (Mark.mark (p + 2) t) (Mark.mark (p + 3) at_)
    | .taken n t at_ => .taken (Mark.mark (p + 1) n) (Mark.mark (p + 2) t) (Mark.mark (p + 3) at_)
    | .withdrawUnsent n at_ => .withdrawUnsent (Mark.mark (p + 1) n) (Mark.mark (p + 2) at_)

instance : Mark Effect where
  mark p
    | .deliver n r a kf => .deliver (Mark.mark (p + 1) n) (Mark.mark (p + 2) r)
        (Mark.mark (p + 3) a) (Mark.mark (p + 4) kf)
    | .start n t => .start (Mark.mark (p + 1) n) (Mark.mark (p + 2) t)
    | .escalate n a kf => .escalate (Mark.mark (p + 1) n) (Mark.mark (p + 2) a)
        (Mark.mark (p + 3) kf)
    | .issue n => .issue (Mark.mark (p + 1) n)
    | .alert n => .alert (Mark.mark (p + 1) n)

instance : Mark Limits where
  mark p x := ⟨Mark.mark (p + 1) x.keep, Mark.mark (p + 2) x.lag, Mark.mark (p + 3) x.grain⟩

/-! ## Each instance's law, by name -/

theorem nat_get_put (v : Nat) (rest : List UInt8) : Wire.get (Wire.put v rest) = some (v, rest) :=
  Wire.get_put v rest
theorem target_get_put (v : Target) (rest : List UInt8) :
    Wire.get (Wire.put v rest) = some (v, rest) := Wire.get_put v rest
theorem holder_get_put (v : Holder) (rest : List UInt8) :
    Wire.get (Wire.put v rest) = some (v, rest) := Wire.get_put v rest
theorem notice_get_put (v : Notice) (rest : List UInt8) :
    Wire.get (Wire.put v rest) = some (v, rest) := Wire.get_put v rest
theorem state_get_put (v : State) (rest : List UInt8) :
    Wire.get (Wire.put v rest) = some (v, rest) := Wire.get_put v rest
theorem event_get_put (v : Event) (rest : List UInt8) :
    Wire.get (Wire.put v rest) = some (v, rest) := Wire.get_put v rest
theorem effect_get_put (v : Effect) (rest : List UInt8) :
    Wire.get (Wire.put v rest) = some (v, rest) := Wire.get_put v rest
theorem noticeRun_get_put (v : NoticeRun) (rest : List UInt8) :
    Wire.get (Wire.put v rest) = some (v, rest) := Wire.get_put v rest

/-- info: 'Notice.nat_get_put' depends on axioms: [propext, Quot.sound] -/
#guard_msgs in #print axioms nat_get_put
/-- info: 'Notice.target_get_put' depends on axioms: [propext, Quot.sound] -/
#guard_msgs in #print axioms target_get_put
/-- info: 'Notice.holder_get_put' depends on axioms: [propext, Quot.sound] -/
#guard_msgs in #print axioms holder_get_put
/-- info: 'Notice.notice_get_put' depends on axioms: [propext, Quot.sound] -/
#guard_msgs in #print axioms notice_get_put
/-- info: 'Notice.state_get_put' depends on axioms: [propext, Quot.sound] -/
#guard_msgs in #print axioms state_get_put
/-- info: 'Notice.event_get_put' depends on axioms: [propext, Quot.sound] -/
#guard_msgs in #print axioms event_get_put
/-- info: 'Notice.effect_get_put' depends on axioms: [propext, Quot.sound] -/
#guard_msgs in #print axioms effect_get_put
/-- info: 'Notice.noticeRun_get_put' depends on axioms: [propext, Quot.sound] -/
#guard_msgs in #print axioms noticeRun_get_put

end Notice

import Cores.Daemon.Table
import Cores.Codec

/-!
The byte encoding of the obligation table's types (`Codec.Wire`), field by field in the order the Go
structs of `internal/core/daemon/table.go` declare them, and the marks of their round trip
(`Codec.Mark`), as Go's `internal/core/daemon/leancopy` writes, reads and marks them.
-/

namespace Daemon

open Codec

instance : Wire Limits where
  put x rest := Wire.put x.runner <| Wire.put x.turn <| Wire.put x.start <| Wire.put x.workStart <|
    Wire.put x.workDeliver rest
  get bs := do
    let (runner, bs) ← Wire.get bs
    let (turn, bs) ← Wire.get bs
    let (start, bs) ← Wire.get bs
    let (workStart, bs) ← Wire.get bs
    let (workDeliver, bs) ← Wire.get bs
    pure (⟨runner, turn, start, workStart, workDeliver⟩, bs)
  get_put x rest := by simp [bind, Option.bind]

instance : Wire ID where
  put x rest := Wire.put x.kind <| Wire.put x.subject <| Wire.put x.episode rest
  get bs := do
    let (kind, bs) ← Wire.get bs
    let (subject, bs) ← Wire.get bs
    let (episode, bs) ← Wire.get bs
    pure (⟨kind, subject, episode⟩, bs)
  get_put x rest := by simp [bind, Option.bind]

instance : Wire Entry where
  put x rest := Wire.put x.id <| Wire.put x.owner <| Wire.put x.created <| Wire.put x.workPoint <|
    Wire.put x.alertPoint <| Wire.put x.outagePoint <| Wire.put x.deadline <|
    Wire.put x.workDue <| Wire.put x.ownerTold <| Wire.put x.alerted <|
    Wire.put x.outage rest
  get bs := do
    let (id, bs) ← Wire.get bs
    let (owner, bs) ← Wire.get bs
    let (created, bs) ← Wire.get bs
    let (workPoint, bs) ← Wire.get bs
    let (alertPoint, bs) ← Wire.get bs
    let (outagePoint, bs) ← Wire.get bs
    let (deadline, bs) ← Wire.get bs
    let (workDue, bs) ← Wire.get bs
    let (ownerTold, bs) ← Wire.get bs
    let (alerted, bs) ← Wire.get bs
    let (outage, bs) ← Wire.get bs
    pure (⟨id, owner, created, workPoint, alertPoint, outagePoint, deadline, workDue,
      ownerTold, alerted, outage⟩, bs)
  get_put x rest := by simp [bind, Option.bind]

instance : Wire Highest where
  put x rest := Wire.put x.kind <| Wire.put x.subject <| Wire.put x.episode rest
  get bs := do
    let (kind, bs) ← Wire.get bs
    let (subject, bs) ← Wire.get bs
    let (episode, bs) ← Wire.get bs
    pure (⟨kind, subject, episode⟩, bs)
  get_put x rest := by simp [bind, Option.bind]

instance : Wire OutageRow where
  put x rest := Wire.put x.item <| Wire.put x.lastItem <| Wire.put x.members <|
    Wire.put x.lastEffect rest
  get bs := do
    let (item, bs) ← Wire.get bs
    let (lastItem, bs) ← Wire.get bs
    let (members, bs) ← Wire.get bs
    let (lastEffect, bs) ← Wire.get bs
    pure (⟨item, lastItem, members, lastEffect⟩, bs)
  get_put x rest := by simp [bind, Option.bind]

instance : Wire Table where
  put x rest := Wire.put x.entries <| Wire.put x.highest <| Wire.put x.lastEffect <|
    Wire.put x.outage rest
  get bs := do
    let (entries, bs) ← Wire.get bs
    let (highest, bs) ← Wire.get bs
    let (lastEffect, bs) ← Wire.get bs
    let (outage, bs) ← Wire.get bs
    pure (⟨entries, highest, lastEffect, outage⟩, bs)
  get_put x rest := by simp [bind, Option.bind]

instance : Wire TableEvent where
  put x rest := Wire.put x.kind <| Wire.put x.at_ <| Wire.put x.open_ <| Wire.put x.close <|
    Wire.put x.moot <| Wire.put x.ref <| Wire.put x.point rest
  get bs := do
    let (kind, bs) ← Wire.get bs
    let (at_, bs) ← Wire.get bs
    let (open_, bs) ← Wire.get bs
    let (close, bs) ← Wire.get bs
    let (moot, bs) ← Wire.get bs
    let (ref, bs) ← Wire.get bs
    let (point, bs) ← Wire.get bs
    pure (⟨kind, at_, open_, close, moot, ref, point⟩, bs)
  get_put x rest := by simp [bind, Option.bind]

instance : Wire TableEffect where
  put x rest := Wire.put x.id <| Wire.put x.kind <| Wire.put x.ref <| Wire.put x.point <|
    Wire.put x.at_ <| Wire.put x.to <| Wire.put x.item rest
  get bs := do
    let (id, bs) ← Wire.get bs
    let (kind, bs) ← Wire.get bs
    let (ref, bs) ← Wire.get bs
    let (point, bs) ← Wire.get bs
    let (at_, bs) ← Wire.get bs
    let (to, bs) ← Wire.get bs
    let (item, bs) ← Wire.get bs
    pure (⟨id, kind, ref, point, at_, to, item⟩, bs)
  get_put x rest := by simp [bind, Option.bind]

instance : Mark Limits where
  mark p x := ⟨Mark.mark (p + 1) x.runner, Mark.mark (p + 2) x.turn, Mark.mark (p + 3) x.start,
    Mark.mark (p + 4) x.workStart, Mark.mark (p + 5) x.workDeliver⟩

instance : Mark ID where
  mark p x := ⟨Mark.mark (p + 1) x.kind, Mark.mark (p + 2) x.subject, Mark.mark (p + 3) x.episode⟩

instance : Mark Entry where
  mark p x := ⟨Mark.mark (p + 1) x.id, Mark.mark (p + 2) x.owner, Mark.mark (p + 3) x.created,
    Mark.mark (p + 4) x.workPoint, Mark.mark (p + 5) x.alertPoint,
    Mark.mark (p + 6) x.outagePoint, Mark.mark (p + 7) x.deadline, Mark.mark (p + 8) x.workDue,
    Mark.mark (p + 9) x.ownerTold, Mark.mark (p + 10) x.alerted, Mark.mark (p + 11) x.outage⟩

instance : Mark Highest where
  mark p x := ⟨Mark.mark (p + 1) x.kind, Mark.mark (p + 2) x.subject, Mark.mark (p + 3) x.episode⟩

instance : Mark OutageRow where
  mark p x := ⟨Mark.mark (p + 1) x.item, Mark.mark (p + 2) x.lastItem, Mark.mark (p + 3) x.members,
    Mark.mark (p + 4) x.lastEffect⟩

instance : Mark Table where
  mark p x := ⟨Mark.mark (p + 1) x.entries, Mark.mark (p + 2) x.highest,
    Mark.mark (p + 3) x.lastEffect, Mark.mark (p + 4) x.outage⟩

instance : Mark TableEvent where
  mark p x := ⟨Mark.mark (p + 1) x.kind, Mark.mark (p + 2) x.at_, Mark.mark (p + 3) x.open_,
    Mark.mark (p + 4) x.close, Mark.mark (p + 5) x.moot, Mark.mark (p + 6) x.ref,
    Mark.mark (p + 7) x.point⟩

instance : Mark TableEffect where
  mark p x := ⟨Mark.mark (p + 1) x.id, Mark.mark (p + 2) x.kind, Mark.mark (p + 3) x.ref,
    Mark.mark (p + 4) x.point, Mark.mark (p + 5) x.at_, Mark.mark (p + 6) x.to,
    Mark.mark (p + 7) x.item⟩

/-- What the table's link holds between events: the composed step's limits and the table. -/
structure TableRun where
  limits : Limits
  table : Table
deriving DecidableEq, Repr, Inhabited

instance : Wire TableRun where
  put x rest := Wire.put x.limits <| Wire.put x.table rest
  get bs := do
    let (limits, bs) ← Wire.get bs
    let (table, bs) ← Wire.get bs
    pure (⟨limits, table⟩, bs)
  get_put x rest := by simp [bind, Option.bind]

theorem limits_get_put (v : Limits) (rest : List UInt8) :
    Wire.get (Wire.put v rest) = some (v, rest) := Wire.get_put v rest
theorem id_get_put (v : ID) (rest : List UInt8) :
    Wire.get (Wire.put v rest) = some (v, rest) := Wire.get_put v rest
theorem entry_get_put (v : Entry) (rest : List UInt8) :
    Wire.get (Wire.put v rest) = some (v, rest) := Wire.get_put v rest
theorem highest_get_put (v : Highest) (rest : List UInt8) :
    Wire.get (Wire.put v rest) = some (v, rest) := Wire.get_put v rest
theorem outageRow_get_put (v : OutageRow) (rest : List UInt8) :
    Wire.get (Wire.put v rest) = some (v, rest) := Wire.get_put v rest
theorem table_get_put (v : Table) (rest : List UInt8) :
    Wire.get (Wire.put v rest) = some (v, rest) := Wire.get_put v rest
theorem tableEvent_get_put (v : TableEvent) (rest : List UInt8) :
    Wire.get (Wire.put v rest) = some (v, rest) := Wire.get_put v rest
theorem tableEffect_get_put (v : TableEffect) (rest : List UInt8) :
    Wire.get (Wire.put v rest) = some (v, rest) := Wire.get_put v rest
theorem tableRun_get_put (v : TableRun) (rest : List UInt8) :
    Wire.get (Wire.put v rest) = some (v, rest) := Wire.get_put v rest

/-- info: 'Daemon.limits_get_put' depends on axioms: [propext, Quot.sound] -/
#guard_msgs in #print axioms limits_get_put
/-- info: 'Daemon.id_get_put' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms id_get_put
/-- info: 'Daemon.entry_get_put' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms entry_get_put
/-- info: 'Daemon.highest_get_put' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms highest_get_put
/-- info: 'Daemon.outageRow_get_put' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms outageRow_get_put
/-- info: 'Daemon.table_get_put' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms table_get_put
/-- info: 'Daemon.tableEvent_get_put' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms tableEvent_get_put
/-- info: 'Daemon.tableEffect_get_put' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms tableEffect_get_put
/-- info: 'Daemon.tableRun_get_put' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms tableRun_get_put

end Daemon

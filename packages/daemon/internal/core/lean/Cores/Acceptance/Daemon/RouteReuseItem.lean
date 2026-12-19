import Cores.Daemon.WorkflowWitnesses
import Cores.Daemon.TableWitnesses

/-! The acceptance review at 4426a10b6bae (F2, `RouteReuseItem.lean` on `infra-6532/accept-core`):
`WorkflowOutageHolds` lacked R14's "The outage ends when no obligation of it is open. The next
outage point after that opens a new item", which the table's `OutageHolds` states (clause (g)).
`reuseRoute` is `stepWorkflow`, except that when a join opens an item while none is open and an item
was opened before, the entry joins the last item opened again, the one that ended, and the
`outage_join` names it: the item's executor would write the new outage into the Dispatch item it
closed. On the start fault's issue, `a`'s obligation joins item 1, `a`'s report ends item 1, and at
`b`'s outage point the copy opens item 2 where `reuseRoute` puts `b` in item 1 again
(`reuse_control`). `WorkflowOutageHolds` now refuses it (`reuse_rejected`); `tableReuse`, the same
change in the table step, is refused by the table's own statement (`table_reuse_rejected`, with
`table_reuse_control`). -/

namespace AcceptDaemon.RouteReuseItem

open Daemon Core Daemon.WorkflowWitness

def renameEntry (n old : Int64) (x : Entry) : Entry :=
  if x.outage = n then { x with outage := old } else x

def renameJoin (old : Int64) (f : WorkflowEffect) : WorkflowEffect :=
  if f.part = partTable ∧ f.table.kind = "outage_join" then { f with table := { f.table with item := old } }
  else f

/-- Whether the step opens an item while none is open, after an item was opened before. -/
def reopens (s : WorkflowState) (r : WorkflowState × List WorkflowEffect) : Prop :=
  s.table.outage.item = 0 ∧ s.table.outage.lastItem ≠ 0 ∧ r.1.table.outage.item ≠ 0

instance (s : WorkflowState) (r : WorkflowState × List WorkflowEffect) : Decidable (reopens s r) := by
  unfold reopens; infer_instance

/-- The table `t` with its open item renamed to `old`, which is also the last item. -/
def renameTable (old : Int64) (t : Table) : Table :=
  { t with
    outage := { t.outage with item := old, lastItem := old }
    entries := t.entries.map (renameEntry t.outage.item old) }

def reuseRoute (l : Limits) (s : WorkflowState) (e : WorkflowEvent) : WorkflowState × List WorkflowEffect :=
  let r := stepWorkflow l s e
  if reopens s r then
    ({ r.1 with table := renameTable s.table.outage.lastItem r.1.table },
      r.2.map (renameJoin s.table.outage.lastItem))
  else r

/-- Control: item 1 opens for `a` and ends at `a`'s report; at `b`'s outage point the copy opens item
2, and `reuseRoute` joins `b` to item 1 again; before that, `reuseRoute` is the copy. -/
theorem reuse_control :
    reuseRoute defaultLimits Faults.WorkflowStart.initial outageA =
      stepWorkflow defaultLimits Faults.WorkflowStart.initial outageA ∧
    joinItems (stepWorkflow defaultLimits Faults.WorkflowStart.initial outageA).2 = [("outage_join", taskA, 1)] ∧
    reuseRoute defaultLimits afterA reportA = stepWorkflow defaultLimits afterA reportA ∧
    joinItems (stepWorkflow defaultLimits afterA reportA).2 = [("outage_end", default, 1)] ∧
    (ended.table.outage.item, ended.table.outage.lastItem) = (0, 1) ∧
    joinItems (stepWorkflow defaultLimits ended outageB).2 = [("outage_join", taskB, 2)] ∧
    joinItems (reuseRoute defaultLimits ended outageB).2 = [("outage_join", taskB, 1)] ∧
    (find? taskB (reuseRoute defaultLimits ended outageB).1.table.entries).map (·.outage) = some 1 ∧
    (reuseRoute defaultLimits ended outageB).1.table.outage.item = 1 := by
  decide +kernel

/-- `WorkflowOutageHolds` refuses `reuseRoute`: after item 1 ended, `b` joins while no item is open,
into item 1, the last item opened. -/
theorem reuse_rejected : ¬ WorkflowOutageHolds reuseRoute := by
  intro h
  have hinv : Inv ended.table :=
    workflow_keeps_inv _ _ _ (workflow_keeps_inv _ _ _ (inv_step _ _ _ (inv_step _ _ _ inv_empty)))
  have hoinv : OutageInv ended.table := by unfold OutageInv; decide +kernel
  have hx : find? taskB ended.table.entries ≠ none := by decide +kernel
  obtain ⟨x, hx⟩ := Option.ne_none_iff_exists'.mp hx
  have hx' : find? taskB (reuseRoute defaultLimits ended outageB).1.table.entries ≠ none := by
    decide +kernel
  obtain ⟨x', hx'⟩ := Option.ne_none_iff_exists'.mp hx'
  have hx0 : x.outage = 0 := by
    have hm : (find? taskB ended.table.entries).map (·.outage) = some 0 := by decide +kernel
    rw [hx] at hm
    exact Option.some.inj hm
  have hx1 : x'.outage = 1 := by
    have hm := (reuse_control.2.2.2.2.2.2.2.1)
    rw [hx'] at hm
    exact Option.some.inj hm
  have hended : ended.table.outage.item = 0 ∧ ended.table.outage.lastItem = 1 := by
    have := reuse_control.2.2.2.2.1
    simp only [Prod.mk.injEq] at this
    exact this
  obtain ⟨hne, -⟩ := (h defaultLimits ended outageB hinv hoinv).2.2.2.2.2.1 taskB x x' hended.1 hx hx0
    hx' (by rw [hx1]; decide)
  exact hne (by rw [hx1, hended.2])

/-! ## The same change in the table, against the table's own statement -/

def tableReuse (l : Limits) (t : Table) (e : TableEvent) : Table × List TableEffect :=
  let r := stepTable l t e
  if t.outage.item = 0 ∧ t.outage.lastItem ≠ 0 ∧ r.1.outage.item ≠ 0 then
    (renameTable t.outage.lastItem r.1,
     r.2.map fun a => if a.kind = "outage_join" then { a with item := t.outage.lastItem } else a)
  else r

open Daemon.Witness in
/-- Control: on the table's run where item 1 ends and `other` reaches its outage point, each event
beside the outage row the step before it wrote, the table opens item 2 and `tableReuse` item 1. -/
theorem table_reuse_control :
    (effectsAt stepTable defaultLimits (alone stepTable defaultLimits itemThenNew) 4).map
        (fun f => (f.kind, f.item)) = [("outage_join", 2)] ∧
    (effectsAt tableReuse defaultLimits (alone tableReuse defaultLimits itemThenNew) 4).map
        (fun f => (f.kind, f.item)) = [("outage_join", 1)] := by
  decide

open Daemon.Witness in
theorem table_reuse_rejected : ¬ OutageHolds tableReuse := by
  rintro ⟨-, -, -, hg, -⟩
  have h := hg defaultLimits
    (stateAt tableReuse defaultLimits (alone tableReuse defaultLimits itemThenNew) 4)
    (itemThenNew.getD 4 default) other { newEntry defaultLimits 2000 122000 (deliver other) with outage := 0 }
    { newEntry defaultLimits 2000 122000 (deliver other) with outage := 1 }
    (by decide) (by decide) rfl (by decide) (by decide)
  exact h.1 (by decide)

/-- info: 'AcceptDaemon.RouteReuseItem.reuse_control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms reuse_control
/-- info: 'AcceptDaemon.RouteReuseItem.reuse_rejected' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms reuse_rejected
/-- info: 'AcceptDaemon.RouteReuseItem.table_reuse_control' depends on axioms: [propext] -/
#guard_msgs in #print axioms table_reuse_control
/-- info: 'AcceptDaemon.RouteReuseItem.table_reuse_rejected' depends on axioms: [propext] -/
#guard_msgs in #print axioms table_reuse_rejected

end AcceptDaemon.RouteReuseItem

import Cores.Daemon.Faults.WorkflowStart
import Cores.Daemon.TableWitnesses

/-!
# Acceptance defect: the composed outage statement does not say the next outage opens a new item

R14: "The outage ends when no obligation of it is open. The next outage point after that opens a
new item." The table's `OutageHolds` states it (clause (g), `TableSpec.lean:225-226`: a join when
no item is open opens an item "that is not 0 and not the last item opened"). The composed step's
`WorkflowOutageHolds` (`WorkflowProofs.lean:292-316`) has no such clause: its join clauses ask only
that the item is not 0 and is the item open after the step.

`reuseRoute` is `stepWorkflow`, except that when a join opens an item while none is open and an
item was opened before, the entry joins the last item opened again, the one that ended, and the
`outage_join` names it. It satisfies `WorkflowOutageHolds` (`reuse_outage_holds`). On a run of the
start fault's issue (`Faults/WorkflowStart.lean`'s `initial`), task `a`'s obligation joins item 1,
`a`'s report closes it and item 1 ends with `outage_end 1`; task `b`'s obligation then reaches its
outage point: the copy opens item 2, `reuseRoute` puts it in item 1 again (`reuse_control`), so the
item's executor writes the new outage into the Dispatch item it closed.

`tableReuse`, the same change in the table step, is rejected by the table's own `OutageHolds`
(`table_reuse_rejected`, clause (g)): the rule is stated for the table, and not carried to the
composed step.
-/

namespace AccCore.RouteReuseItem

open Daemon Core

/-! ## The composed route -/

def renameEntry (n old : Int64) (x : Entry) : Entry :=
  if x.outage = n then { x with outage := old } else x

def renameJoin (old : Int64) (f : WorkflowEffect) : WorkflowEffect :=
  if f.part = partTable ∧ f.table.kind = "outage_join" then { f with table := { f.table with item := old } }
  else f

/-- Whether the step opens an item while none is open, after an item was opened before. -/
def reopens (s : WorkflowState) (r : WorkflowState × List WorkflowEffect) : Prop :=
  s.table.outage = 0 ∧ s.table.lastOutage ≠ 0 ∧ r.1.table.outage ≠ 0

instance (s : WorkflowState) (r : WorkflowState × List WorkflowEffect) : Decidable (reopens s r) := by
  unfold reopens; infer_instance

/-- The table `t` with its open item `t.outage` renamed to `old`, which is also the last item. -/
def renameTable (old : Int64) (t : Table) : Table :=
  { t with
    outage := old
    lastOutage := old
    entries := t.entries.map (renameEntry t.outage old) }

def reuseRoute (l : Limits) (s : WorkflowState) (e : WorkflowEvent) : WorkflowState × List WorkflowEffect :=
  let r := stepWorkflow l s e
  if reopens s r then
    ({ r.1 with table := renameTable s.table.lastOutage r.1.table }, r.2.map (renameJoin s.table.lastOutage))
  else r

theorem renameEntry_id (n old : Int64) (x : Entry) : (renameEntry n old x).id = x.id := by
  unfold renameEntry; split <;> rfl

theorem renameEntry_fixed (n old : Int64) (x : Entry) : (renameEntry n old x).fixed = x.fixed := by
  unfold renameEntry; split <;> rfl

theorem find?_map (g : Entry → Entry) (hg : ∀ x, (g x).id = x.id) (id : ID) :
    ∀ es : List Entry, find? id (es.map g) = (find? id es).map g
  | [] => rfl
  | e :: es => by
    simp only [List.map_cons, find?, hg]
    split
    · rfl
    · exact find?_map g hg id es

@[simp] theorem renameJoin_part (old : Int64) (f : WorkflowEffect) : (renameJoin old f).part = f.part := by
  unfold renameJoin; split <;> rfl
@[simp] theorem renameJoin_kind (old : Int64) (f : WorkflowEffect) :
    (renameJoin old f).table.kind = f.table.kind := by
  unfold renameJoin; split <;> rfl
@[simp] theorem renameJoin_ref (old : Int64) (f : WorkflowEffect) :
    (renameJoin old f).table.ref = f.table.ref := by
  unfold renameJoin; split <;> rfl

theorem renameJoin_item (old : Int64) (f : WorkflowEffect) (hp : f.part = partTable)
    (hk : f.table.kind = "outage_join") : (renameJoin old f).table.item = old := by
  simp [renameJoin, hp, hk]

theorem renameJoin_other (old : Int64) (f : WorkflowEffect) (hk : f.table.kind ≠ "outage_join") :
    renameJoin old f = f := by
  simp [renameJoin, hk]

theorem reuse_outage_holds : WorkflowOutageHolds reuseRoute := by
  intro l s e hinv hoinv
  obtain ⟨h1, h2, h3, h4, h5, h6⟩ := workflow_outage_item_holds l s e hinv hoinv
  by_cases hc : reopens s (stepWorkflow l s e)
  · have ht : (reuseRoute l s e).1.table = renameTable s.table.lastOutage (stepWorkflow l s e).1.table := by
      simp only [reuseRoute, hc, ↓reduceIte]
    have hf : (reuseRoute l s e).2 = (stepWorkflow l s e).2.map (renameJoin s.table.lastOutage) := by
      simp only [reuseRoute, hc, ↓reduceIte]
    rw [ht, hf]
    simp only [renameTable]
    obtain ⟨hs0, hold, hn⟩ := hc
    -- in `s` no entry is in an item: none is open
    have hnone : ∀ y ∈ s.table.entries, y.outage = 0 := by
      intro y hy
      by_cases h0 : y.outage = 0
      · exact h0
      · exact absurd ((hoinv y hy h0).trans hs0) h0
    refine ⟨?_, ?_, ?_, ?_, ?_, ?_⟩
    · intro y hy hy0
      simp only [List.mem_map] at hy
      obtain ⟨x, hx, rfl⟩ := hy
      unfold renameEntry at hy0 ⊢
      split
      · rfl
      · rename_i hxn
        simp only [hxn, ↓reduceIte] at hy0
        exact absurd (h1 x hx hy0) hxn
    · intro x hp hk hpo hx hat
      obtain ⟨⟨x', hx', hfix, hx0, hxo⟩, hjoin⟩ := h2 x hp hk hpo hx hat
      refine ⟨⟨renameEntry (stepWorkflow l s e).1.table.outage s.table.lastOutage x', ?_, ?_, ?_, ?_⟩,
        fun hz => ?_⟩
      · rw [find?_map _ (renameEntry_id _ _), hx']; rfl
      · rw [renameEntry_fixed]; exact hfix
      · simp only [renameEntry, hxo, ↓reduceIte]; exact hold
      · simp only [renameEntry, hxo, ↓reduceIte]
      · obtain ⟨f, hf, hfp, hfk, hfr, -⟩ := hjoin hz
        exact ⟨renameJoin s.table.lastOutage f, List.mem_map.mpr ⟨f, hf, rfl⟩, by simpa using hfp,
          by simpa using hfk, by simpa using hfr, renameJoin_item _ f hfp hfk⟩
    · intro f hf hfp hfk
      simp only [List.mem_map] at hf
      obtain ⟨g, hg, rfl⟩ := hf
      simp only [renameJoin_part, renameJoin_kind, renameJoin_ref] at hfp hfk ⊢
      obtain ⟨he1, he2, he3, he4, -, -, hx⟩ := h3 g hg hfp hfk
      exact ⟨he1, he2, he3, he4, by rw [renameJoin_item _ g hfp hfk]; exact hold,
        renameJoin_item _ g hfp hfk, hx⟩
    · intro id x hx hx0
      exact absurd (hnone x (find?_mem hx)) hx0
    · intro f hf hfp hfk
      simp only [List.mem_map] at hf
      obtain ⟨g, hg, rfl⟩ := hf
      have hgk : g.table.kind = "outage_end" := by simpa using hfk
      obtain ⟨hne, heq, -⟩ := h5 g hg (by simpa using hfp) hgk
      exact absurd (heq.trans hs0) hne
    · intro h0
      exact absurd hs0 h0
  · have heq : reuseRoute l s e = stepWorkflow l s e := by simp only [reuseRoute, hc, ↓reduceIte]
    rw [heq]
    exact ⟨h1, h2, h3, h4, h5, h6⟩

/-! ## The run: item 1 ends, the next outage point reuses it -/

open Daemon.Faults.WorkflowStart in
def taskA : ID := ⟨Workflow.ObligationStep, "LEG-7/a/1/implementer/1", 2⟩
def taskB : ID := ⟨Workflow.ObligationStep, "LEG-7/b/1/tester/1", 1⟩

/-- `a`'s obligation, opened at 900, reaches its outage point 3880900 and joins item 1. -/
def outageA : WorkflowEvent := workflowTableEvent (pointEvent 3880900 taskA pointOutage)

open Daemon.Faults.WorkflowStart Workflow in
/-- `a`'s implementer reports after it: its obligation closes `advanced`, item 1 ends. -/
def reportA : WorkflowEvent := workflowCoreEvent issueKey
  (NewReport 3881000 (report "implementer-" Implementer "a" "LEG-7/implementer" "" "{\"head\":\"h2\"}"))

/-- `b`'s obligation reaches its outage point. -/
def outageB : WorkflowEvent := workflowTableEvent (pointEvent 3881100 taskB pointOutage)

open Daemon.Faults.WorkflowStart in
def afterA : WorkflowState := (stepWorkflow defaultLimits initial outageA).1

def ended : WorkflowState := (stepWorkflow defaultLimits afterA reportA).1

def joinItems (fs : List WorkflowEffect) : List (String × ID × Int64) :=
  (fs.filter fun f => f.part == partTable &&
      (f.table.kind == "outage_join" || f.table.kind == "outage_end")).map
    fun f => (f.table.kind, f.table.ref, f.table.item)

open Daemon.Faults.WorkflowStart in
/-- Control: item 1 opens for `a` and ends at `a`'s report; at `b`'s outage point the copy opens item
2, and `reuseRoute` joins `b` to item 1 again; before that, `reuseRoute` is the copy. -/
theorem reuse_control :
    reuseRoute defaultLimits initial outageA = stepWorkflow defaultLimits initial outageA ∧
    joinItems (stepWorkflow defaultLimits initial outageA).2 = [("outage_join", taskA, 1)] ∧
    reuseRoute defaultLimits afterA reportA = stepWorkflow defaultLimits afterA reportA ∧
    joinItems (stepWorkflow defaultLimits afterA reportA).2 = [("outage_end", default, 1)] ∧
    (ended.table.outage, ended.table.lastOutage) = (0, 1) ∧
    joinItems (stepWorkflow defaultLimits ended outageB).2 = [("outage_join", taskB, 2)] ∧
    joinItems (reuseRoute defaultLimits ended outageB).2 = [("outage_join", taskB, 1)] ∧
    (find? taskB (reuseRoute defaultLimits ended outageB).1.table.entries).map (·.outage) = some 1 ∧
    (reuseRoute defaultLimits ended outageB).1.table.outage = 1 := by
  decide +kernel

/-! ## The same change in the table, against the table's own statement -/

def tableReuse (l : Limits) (t : Table) (e : TableEvent) : Table × List TableEffect :=
  let r := stepTable l t e
  if t.outage = 0 ∧ t.lastOutage ≠ 0 ∧ r.1.outage ≠ 0 then
    (renameTable t.lastOutage r.1,
     r.2.map fun a => if a.kind = "outage_join" then { a with item := t.lastOutage } else a)
  else r

open Daemon.Witness in
theorem table_reuse_rejected : ¬ OutageHolds tableReuse := by
  rintro ⟨-, -, -, -, -, -, -, hg⟩
  have h := hg defaultLimits (stateAt tableReuse defaultLimits itemThenNew 4) (itemThenNew.getD 4 default)
    other { newEntry defaultLimits 2000 122000 (deliver other) with outage := 0 }
    { newEntry defaultLimits 2000 122000 (deliver other) with outage := 1 }
    (by decide) (by decide) rfl (by decide) (by decide)
  exact h.1 (by decide)

/-- info: 'AccCore.RouteReuseItem.reuse_outage_holds' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms reuse_outage_holds
/-- info: 'AccCore.RouteReuseItem.reuse_control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms reuse_control
/-- info: 'AccCore.RouteReuseItem.table_reuse_rejected' depends on axioms: [propext] -/
#guard_msgs in #print axioms table_reuse_rejected

end AccCore.RouteReuseItem

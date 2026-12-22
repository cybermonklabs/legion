import Cores.Daemon.WorkflowRun

/-!
# Each effect's identity and each act, once, over runs of the routed step

`WorkflowEffectIds` states R8's effect identity for the table's effects of the routed step: each
step gives the issue's effects the next identities of the issue's counter and the outage item's the
next of the outage row's; over an issue's run no two of the issue's share one and none is 0, and
over a project's run no two outage effects share one and none is 0. `WorkflowActsOnce` states R7's
"tells its owner, once" and the issue alert's and the outage item's acts the same way: a step
answers each at most once, and no two steps of an issue's run answer the same act of the same
entry. Both read the effects a run answers, not the flags a step writes, so a route cannot meet
them by resetting its own flags or identities. `workflow_effect_ids` and `workflow_acts_once` prove
them for `stepWorkflow`.
-/

namespace Daemon

open Core

/-! ## The statements -/

/-- The identities of the table-part effects of `fs` but the outage item's, in order: those the
issue's counter mints. -/
def tableIds (fs : List WorkflowEffect) : List EffectID :=
  ((fs.filter (·.part == partTable)).filter (fun f => !isOutageEffect f.table)).map (·.table.id)

/-- The identities of the outage item's effects of `fs`, in order: those the outage row mints. -/
def outageIds (fs : List WorkflowEffect) : List EffectID :=
  ((fs.filter (·.part == partTable)).filter (fun f => isOutageEffect f.table)).map (·.table.id)

/-- Whether the route of `e` acts on the work point a runner's point event reaches: the table
answers `work_point`, which the step gives the core instead of answering it (`workflow.go:60-62`). -/
def workPointActed (s : WorkflowState) (e : WorkflowEvent) : Bool :=
  e.part == partTable && reachesWork s.table e.table

/-- Whether the step of event `i` of a run acts on a work point. -/
def actedAt (R : RouteFn) (l : Limits) (s0 : WorkflowState) (evs : List (OutageRow × WorkflowEvent))
    (i : Nat) : Bool :=
  match evs[i]? with
  | some (_, e) => workPointActed (wfStateAt R l s0 evs i) e
  | none => false

/-- The identities of an issue's run's effects that its counter mints, step by step, in order. -/
def wfTableIds (R : RouteFn) (l : Limits) (s0 : WorkflowState) (evs : List (OutageRow × WorkflowEvent)) :
    List EffectID :=
  (List.range evs.length).flatMap fun i => tableIds (wfEffectsAt R l s0 evs i)

/-- How many identities the issue's counter mints in a run: one for each of its effects and one for
each work point a step acts on. -/
def wfMinted (R : RouteFn) (l : Limits) (s0 : WorkflowState) (evs : List (OutageRow × WorkflowEvent)) :
    Nat :=
  (wfTableIds R l s0 evs).length + (List.range evs.length).countP (actedAt R l s0 evs)

/-- A project's routed state: every issue's row and the outage row, and the issues' states. -/
structure ProjectState where
  tables : Project
  issues : List Workflow.State

/-- One event of the project under `R`, applied to the table of the issue `key` gives it, beside the
outage row. Go's `key` is the event's issue (`WorkflowEvent.issue`, or the issue of the obligation a
table event names). -/
def projectRoute (R : RouteFn) (l : Limits) (key : WorkflowEvent → String) (p : ProjectState)
    (e : WorkflowEvent) : ProjectState × List WorkflowEffect :=
  let k := key e
  let r := R l { table := p.tables.table k, issues := p.issues } e
  ({ tables := { issues := fun k' => if k' = k then r.1.table.issuePart else p.tables.issues k',
                 outage := r.1.table.outage },
     issues := r.1.issues }, r.2)

def pwRunOf (R : RouteFn) (l : Limits) (key : WorkflowEvent → String) :
    ProjectState → List WorkflowEvent → ProjectState
  | p, [] => p
  | p, e :: es => pwRunOf R l key (projectRoute R l key p e).1 es

def pwStateAt (R : RouteFn) (l : Limits) (key : WorkflowEvent → String) (s0 : ProjectState)
    (evs : List WorkflowEvent) (k : Nat) : ProjectState :=
  pwRunOf R l key s0 (evs.take k)

def pwEffectsAt (R : RouteFn) (l : Limits) (key : WorkflowEvent → String) (s0 : ProjectState)
    (evs : List WorkflowEvent) (i : Nat) : List WorkflowEffect :=
  match evs[i]? with
  | some e => (projectRoute R l key (pwStateAt R l key s0 evs i) e).2
  | none => []

/-- The outage effects' identities of a project's run, step by step. -/
def pwOutageIds (R : RouteFn) (l : Limits) (key : WorkflowEvent → String) (s0 : ProjectState)
    (evs : List WorkflowEvent) : List EffectID :=
  (List.range evs.length).flatMap fun i => outageIds (pwEffectsAt R l key s0 evs i)

/-- R8, "Effect result": "Each effect has an identity. Its result ... comes back as an event that
names it. After a restart, the runner repeats each effect with an unknown result under the same
identity, and its receiver ignores a repeat." The table mints the identities: "an effect's ID is
minted from the table: the next effect takes LastEffect+1" (`table.go:37-39`), and "EffectID names
one effect; 0 names none" (`core.go:14`). Each effect of the routed step "keeps the identity its
own part minted", and "Every effect of the table is an effect of the step, but AtWorkPoint", which
the step gives the core (`workflow.go:44-45`, `:60-62`).

1. The issue's effects of a step carry, in their order, the next identities of the issue's
   counter: the first is the counter plus 1, or plus 2 where the step acts on a work point, whose
   `work_point` took the identity between (`workPointActed`); each next one is the one before plus
   1; and the counter after the step is the last of them, or, where the step answers none, the
   counter plus the work point it acted on (`nextIds`).
2. The outage item's effects of a step carry, in their order, the next identities of the outage
   row's counter, and the row's counter after the step is the last of them.
3. Over an issue's run from a table with no entry, no Highest and a counter of 0, beside any outage
   rows, that mints at most the largest `Int64` identities (`wfMinted`), each identity of the
   issue's the run answers is above every one before it, so no two share one, and above 0. The
   runner queues each point request under its identity as a `core_point` outbox row, whose check
   refuses an `id` that is not above 0 (`record/outbox_core_point.go`, `CorePoint.validate`).
4. Over a project's run from the empty project, every route, with at most the largest `Int64`
   outage effects, each outage identity the run answers, of any issue, is above every one before it
   and above 0: Dispatch keeps each outage write once by (project, item, effect).

The issue's identities repeat across issues; no reader needs them distinct across issues (the point
key names the obligation, `ProjectPointKeys`). A table made by the migration that split the
project's table starts each counter at the project's `LastEffect`; no clause covers that start.
And the bounds: past them Go's `LastEffect+1`, an `int64`, wraps as the copy's `Int64` does
(`Table.lean`, "the same `Int64` arithmetic"). Test: the comparison `TestWorkflowStepAgreesWithLean`
compares each effect's identity with the copy's. -/
def WorkflowEffectIds (R : RouteFn) : Prop :=
  (∀ l s e, nextIds (s.table.lastEffect + (if workPointActed s e = true then 1 else 0))
      (tableIds (R l s e).2) = some (R l s e).1.table.lastEffect) ∧
  (∀ l s e, nextIds s.table.outage.lastEffect (outageIds (R l s e).2) =
      some (R l s e).1.table.outage.lastEffect) ∧
  (∀ l s0 evs, s0.table.issuePart = Table.empty.issuePart →
      (wfMinted R l s0 evs : Int) ≤ Int64.maxValue.toInt →
      (wfTableIds R l s0 evs).Pairwise (· < ·) ∧ ∀ id ∈ wfTableIds R l s0 evs, 0 < id) ∧
  (∀ l key s0 evs, s0.tables.outage = OutageRow.empty →
      ((pwOutageIds R l key s0 evs).length : Int) ≤ Int64.maxValue.toInt →
      (pwOutageIds R l key s0 evs).Pairwise (· < ·) ∧ ∀ id ∈ pwOutageIds R l key s0 evs, 0 < id)

/-- The acts R7 gives an obligation once: its owner told after its work point, its issue alerted at
its alert point, its join to the outage item at its outage point. -/
def OnceAct (k : String) : Prop := k = "owner_notice" ∨ k = "issue_alert" ∨ k = "outage_join"

instance (k : String) : Decidable (OnceAct k) := by unfold OnceAct; infer_instance

/-- A table-part effect of act `k`. -/
def isAct (k : String) (f : WorkflowEffect) : Bool := f.part == partTable && f.table.kind == k

/-- R7's acts on an obligation, once: "an owner check of an entry whose work point came tells its
owner, once" (`table.go:23-25`); "If the obligation is still open, the step writes it on its issue
as a Dispatch message and posts once in #fleet-alerts"; "If the obligation is open, it joins the
project's outage item"; "A point event at or after its point, of an entry, acts once"
(`table.go:20-21`). A step answers each of these acts at most once, and from the empty table no two
steps of a run answer the same act of the same entry, whatever the runner repeats (R8: "A retry of
an applied event changes nothing"). The table states the same of its own steps (`EffectsEmitted`,
clauses 6-7; test
`TestStepTable` "the work point goes to the core first, and its owner check tells the owner once",
`table_test.go`, and "the alert point alerts the issue once, and tells no agent").

Hypothesis of clause 2: the run starts from a table with no entry, no Highest and a counter of 0,
beside any outage rows, as `WorkflowDeadlineMet`'s. -/
def WorkflowActsOnce (R : RouteFn) : Prop :=
  (∀ l s e k, OnceAct k → ((R l s e).2.filter (isAct k)).length ≤ 1) ∧
  (∀ l s0 evs i j f g, s0.table.issuePart = Table.empty.issuePart → i < j →
    f ∈ wfEffectsAt R l s0 evs i → g ∈ wfEffectsAt R l s0 evs j →
    f.part = partTable → g.part = partTable → OnceAct f.table.kind → g.table.kind = f.table.kind →
    g.table.ref ≠ f.table.ref)

/-! ## Identities: each step -/

theorem tableIds_append (xs ys : List WorkflowEffect) :
    tableIds (xs ++ ys) = tableIds xs ++ tableIds ys := by
  simp [tableIds, List.filter_append]

theorem outageIds_append (xs ys : List WorkflowEffect) :
    outageIds (xs ++ ys) = outageIds xs ++ outageIds ys := by
  simp [outageIds, List.filter_append]

/-- Every effect of the table, as an effect of the step, is a table-part effect. -/
theorem filter_part_ofTable (fs : List TableEffect) :
    (fs.map ofTable).filter (·.part == partTable) = fs.map ofTable := by
  rw [List.filter_eq_self]
  intro f hf
  obtain ⟨a, -, rfl⟩ := List.mem_map.mp hf
  rfl

theorem tableIds_ofTable (fs : List TableEffect) :
    tableIds (fs.map ofTable) = (fs.filter (fun a => !isOutageEffect a)).map (·.id) := by
  rw [tableIds, filter_part_ofTable, List.filter_map, List.map_map]
  rfl

theorem outageIds_ofTable (fs : List TableEffect) :
    outageIds (fs.map ofTable) = (fs.filter isOutageEffect).map (·.id) := by
  rw [outageIds, filter_part_ofTable, List.filter_map, List.map_map]
  rfl

/-- The routing's effects that `ids` reads carry, in order, the identities after `L`, the last of
them the counter `cnt` of its table. -/
def RChain (ids : List WorkflowEffect → List EffectID) (cnt : Table → EffectID) (L : EffectID)
    (st : WorkflowRouting) : Prop :=
  nextIds L (ids st.effects) = some (cnt st.s.table)

/-- A counter of the table: each step of the table mints, in order, from `cnt` the identities `ids`
reads of its effects; `ids` reads a list piece by piece and reads no workflow-part effect. -/
structure Mints (ids : List WorkflowEffect → List EffectID) (cnt : Table → EffectID) : Prop where
  append : ∀ xs ys, ids (xs ++ ys) = ids xs ++ ids ys
  step : ∀ l t e, nextIds (cnt t) (ids ((stepTable l t e).2.map ofTable)) = some (cnt (stepTable l t e).1)
  workflow : ∀ f : WorkflowEffect, f.part = partWorkflow → ids [f] = []

/-- The issue's counter mints the identities of its effects but the outage item's
(`EffectIds`, clause 1). -/
theorem issue_mints : Mints tableIds (·.lastEffect) :=
  ⟨tableIds_append, fun l t e => by rw [tableIds_ofTable]; exact effect_ids.1 l t e,
    fun f hf => by simp [tableIds, hf, partWorkflow, partTable]⟩

/-- The outage row's counter mints the identities of the outage item's effects (`EffectIds`,
clause 2). -/
theorem outage_mints : Mints outageIds (·.outage.lastEffect) :=
  ⟨outageIds_append, fun l t e => by rw [outageIds_ofTable]; exact effect_ids.2.1 l t e,
    fun f hf => by simp [outageIds, hf, partWorkflow, partTable]⟩

theorem give_chain {ids : List WorkflowEffect → List EffectID} {cnt : Table → EffectID}
    (hm : Mints ids cnt) (l : Limits) (L : EffectID) (st : WorkflowRouting) (e : TableEvent)
    (h : RChain ids cnt L st) : RChain ids cnt L (give l st e) := by
  unfold RChain at h ⊢
  simp only [give, hm.append, nextIds_append, h, Option.bind_some]
  exact hm.step l st.s.table e

theorem coreEffect_chain {ids : List WorkflowEffect → List EffectID} {cnt : Table → EffectID}
    (hm : Mints ids cnt) (l : Limits) (L : EffectID) (issue : String) (at_ : Time)
    (st : WorkflowRouting) (f : Workflow.Effect) (h : RChain ids cnt L st) :
    RChain ids cnt L (coreEffect l issue at_ st f) := by
  unfold coreEffect
  split
  · exact give_chain hm l L st _ h
  · split
    · exact give_chain hm l L st _ h
    · split
      · exact give_chain hm l L st _ h
      · unfold RChain at h ⊢
        rw [hm.append, hm.workflow _ rfl, List.append_nil]
        exact h

theorem fold_chain {ids : List WorkflowEffect → List EffectID} {cnt : Table → EffectID}
    (hm : Mints ids cnt) (l : Limits) (L : EffectID) (issue : String) (at_ : Time) :
    ∀ (fs : List Workflow.Effect) (st : WorkflowRouting), RChain ids cnt L st →
      RChain ids cnt L (fs.foldl (coreEffect l issue at_) st)
  | [], _, h => h
  | f :: fs, st, h => fold_chain hm l L issue at_ fs _ (coreEffect_chain hm l L issue at_ st f h)

theorem core_chain {ids : List WorkflowEffect → List EffectID} {cnt : Table → EffectID}
    (hm : Mints ids cnt) (l : Limits) (L : EffectID) (st : WorkflowRouting) (issue : String)
    (ev : Workflow.Event) (h : RChain ids cnt L st) : RChain ids cnt L (core l st issue ev) := by
  unfold core
  split
  split
  · exact h
  · exact fold_chain hm l L issue _ _ _ h

theorem pointRoute_chain {ids : List WorkflowEffect → List EffectID} {cnt : Table → EffectID}
    (hm : Mints ids cnt) (l : Limits) (L : EffectID) (st : WorkflowRouting) (at_ : Time) (ref : ID)
    (h : RChain ids cnt L st) : RChain ids cnt L (pointRoute l st at_ ref) := by
  unfold pointRoute
  split
  · exact core_chain hm l L st _ _ h
  · exact h

/-- The routed step's effects but the outage item's carry, in order, the issue's next identities
after its counter and the work point it acts on; the last of them is the counter after the step. -/
theorem route_chain (l : Limits) (s : WorkflowState) (e : WorkflowEvent) :
    nextIds (s.table.lastEffect + (if workPointActed s e = true then 1 else 0))
      (tableIds (stepWorkflow l s e).2) = some (stepWorkflow l s e).1.table.lastEffect := by
  have h0 : RChain tableIds (·.lastEffect) s.table.lastEffect ⟨s, []⟩ := rfl
  by_cases hw : e.part = partWorkflow
  · have hn : workPointActed s e = false := by
      simp [workPointActed, hw, partWorkflow, partTable]
    rw [hn]
    simp only [Bool.false_eq_true, ↓reduceIte, Int64.add_zero]
    have hc := core_chain issue_mints l _ ⟨s, []⟩ e.issue e.workflow h0
    simp only [stepWorkflow, hw, ↓reduceIte]
    exact hc
  by_cases ht : e.part = partTable
  · rw [route_table l s e ht]
    rcases table_cases l ⟨s, []⟩ e.table with ⟨hn, h⟩ | ⟨-, hnw, h⟩ |
        ⟨x, hkp, hpw, hx, hat, hdue, heq, h⟩
    · have hr : workPointActed s e = false := by
        simp only [workPointActed, Bool.and_eq_false_iff]
        right
        cases hrw : reachesWork s.table e.table
        · rfl
        · exact absurd ((reachesWork_iff _ _).1 hrw).1 hn
      rw [hr, h]
      simp only [Bool.false_eq_true, ↓reduceIte, Int64.add_zero]
      exact h0
    · have hr : workPointActed s e = false := by
        simp only [workPointActed, Bool.and_eq_false_iff]
        right
        cases hrw : reachesWork s.table e.table
        · rfl
        · obtain ⟨a, ha, hk⟩ := reaches_work_point l s.table e.table hrw
          exact absurd hk (hnw a ha)
      rw [hr, h]
      simp only [Bool.false_eq_true, ↓reduceIte, Int64.add_zero, List.nil_append, tableIds_ofTable]
      exact effect_ids.1 l s.table e.table
    · have hr : workPointActed s e = true := by
        simp only [workPointActed, ht, beq_self_eq_true, Bool.true_and]
        exact (reachesWork_iff _ _).2 ⟨hkp, hpw, x, hx, hat, hdue⟩
      rw [hr, h]
      simp only [↓reduceIte]
      apply give_chain issue_mints
      apply pointRoute_chain issue_mints
      show nextIds _ [] = some _
      simp only [nextIds, heq, emit]
  · have hn : workPointActed s e = false := by simp [workPointActed, ht]
    rw [hn, route_other l s e hw ht]
    simp only [Bool.false_eq_true, ↓reduceIte, Int64.add_zero]
    rfl

/-- The routed step's outage effects carry, in order, the outage row's next identities after its
counter; the last of them is the row's counter after the step. -/
theorem route_outage_chain (l : Limits) (s : WorkflowState) (e : WorkflowEvent) :
    nextIds s.table.outage.lastEffect (outageIds (stepWorkflow l s e).2) =
      some (stepWorkflow l s e).1.table.outage.lastEffect := by
  have h0 : RChain outageIds (·.outage.lastEffect) s.table.outage.lastEffect ⟨s, []⟩ := rfl
  by_cases hw : e.part = partWorkflow
  · have hc := core_chain outage_mints l _ ⟨s, []⟩ e.issue e.workflow h0
    simp only [stepWorkflow, hw, ↓reduceIte]
    exact hc
  by_cases ht : e.part = partTable
  · rw [route_table l s e ht]
    rcases table_cases l ⟨s, []⟩ e.table with ⟨-, h⟩ | ⟨-, -, h⟩ | ⟨x, -, -, -, -, -, heq, h⟩
    · rw [h]; exact h0
    · rw [h]
      simp only [List.nil_append, outageIds_ofTable]
      exact effect_ids.2.1 l s.table e.table
    · rw [h]
      apply give_chain outage_mints
      apply pointRoute_chain outage_mints
      show nextIds _ [] = some _
      simp only [nextIds, heq, emit]
  · rw [route_other l s e hw ht]
    rfl

/-! ## Identities: runs -/

theorem wfEffectsAt_some (R : RouteFn) (l : Limits) (s0 : WorkflowState)
    (evs : List (OutageRow × WorkflowEvent)) (k : Nat) (o : OutageRow) (e : WorkflowEvent)
    (h : evs[k]? = some (o, e)) :
    wfEffectsAt R l s0 evs k = (R l ((wfStateAt R l s0 evs k).withOutage o) e).2 := by
  simp [wfEffectsAt, h]

/-- Whether a step acts on a work point reads no outage row. -/
theorem workPointActed_withOutage (s : WorkflowState) (o : OutageRow) (e : WorkflowEvent) :
    workPointActed (s.withOutage o) e = workPointActed s e := rfl

/-- Over the first `k` steps of an issue's run from a table whose counter is 0, of a route whose
steps take the issue's next identities, while the issue mints at most the largest `Int64`
identities: the counter is the count minted, and each identity is above the ones before it and
above 0. -/
theorem ids_run (R : RouteFn)
    (hstep : ∀ l s e, nextIds (s.table.lastEffect + (if workPointActed s e = true then 1 else 0))
      (tableIds (R l s e).2) = some (R l s e).1.table.lastEffect)
    (l : Limits) (s0 : WorkflowState) (evs : List (OutageRow × WorkflowEvent))
    (h0 : s0.table.issuePart = Table.empty.issuePart) :
    ∀ k, k ≤ evs.length →
      (((List.range k).flatMap fun i => tableIds (wfEffectsAt R l s0 evs i)).length +
        (List.range k).countP (actedAt R l s0 evs) : Int) ≤ Int64.maxValue.toInt →
      (wfStateAt R l s0 evs k).table.lastEffect.toInt =
          ((List.range k).flatMap fun i => tableIds (wfEffectsAt R l s0 evs i)).length +
            (List.range k).countP (actedAt R l s0 evs) ∧
        ((List.range k).flatMap fun i => tableIds (wfEffectsAt R l s0 evs i)).Pairwise (· < ·) ∧
        ∀ id ∈ (List.range k).flatMap (fun i => tableIds (wfEffectsAt R l s0 evs i)),
          0 < id.toInt ∧ id.toInt ≤
            ((List.range k).flatMap fun i => tableIds (wfEffectsAt R l s0 evs i)).length +
              (List.range k).countP (actedAt R l s0 evs)
  | 0, _, _ => by
    refine ⟨?_, by simp, by simp⟩
    simp only [List.range_zero, List.flatMap_nil, List.length_nil, List.countP_nil]
    show s0.table.lastEffect.toInt = _
    rw [show s0.table.lastEffect = 0 from congrArg IssueTable.lastEffect h0]
    rfl
  | k + 1, hk, hb => by
    have hlt : k < evs.length := by omega
    obtain ⟨⟨o, e⟩, he⟩ : ∃ p, evs[k]? = some p := ⟨evs[k], List.getElem?_eq_getElem hlt⟩
    have ih := ids_run R hstep l s0 evs h0 k (by omega)
    have hc : nextIds ((wfStateAt R l s0 evs k).table.lastEffect +
        (if workPointActed (wfStateAt R l s0 evs k) e = true then 1 else 0))
        (tableIds (R l ((wfStateAt R l s0 evs k).withOutage o) e).2) =
        some (R l ((wfStateAt R l s0 evs k).withOutage o) e).1.table.lastEffect :=
      hstep l ((wfStateAt R l s0 evs k).withOutage o) e
    have hacted : actedAt R l s0 evs k = workPointActed (wfStateAt R l s0 evs k) e := by
      simp [actedAt, he]
    rw [List.range_succ, List.flatMap_append, List.countP_append] at hb ⊢
    simp only [List.flatMap_cons, List.flatMap_nil, List.append_nil, List.countP_cons,
      List.countP_nil, Nat.zero_add, List.length_append, hacted,
      wfEffectsAt_some R l s0 evs k o e he] at hb ⊢
    rw [wfStateAt_succ R l s0 evs k o e he]
    generalize (List.range k).flatMap (fun i => tableIds (wfEffectsAt R l s0 evs i)) = A at hb ih ⊢
    generalize (List.range k).countP (actedAt R l s0 evs) = W at hb ih ⊢
    generalize tableIds (R l ((wfStateAt R l s0 evs k).withOutage o) e).2 = ids at hb hc ⊢
    generalize (R l ((wfStateAt R l s0 evs k).withOutage o) e).1.table.lastEffect = L' at hc ⊢
    generalize (wfStateAt R l s0 evs k).table.lastEffect = L at hc ih ⊢
    have common : ∀ (c : Int64) (cn : Nat), (L + c).toInt = L.toInt + cn →
        nextIds (L + c) ids = some L' → (A.length + ids.length + (W + cn) : Int) ≤ Int64.maxValue.toInt →
        L'.toInt = (A.length + ids.length : Nat) + (W + cn : Nat) ∧ (A ++ ids).Pairwise (· < ·) ∧
          ∀ id ∈ A ++ ids, 0 < id.toInt ∧ id.toInt ≤ (A.length + ids.length : Nat) + (W + cn : Nat) := by
      intro c cn hLc hn hb'
      obtain ⟨hL, hP, hB⟩ := ih (by omega)
      obtain ⟨hL', hP', hB'⟩ := nextIds_toInt ids (L + c) L' hn (by rw [hLc, hL]; omega)
      rw [hLc, hL] at hL'
      refine ⟨by rw [hL']; push_cast; omega, List.pairwise_append.mpr ⟨hP, hP', ?_⟩, ?_⟩
      · intro a ha b hb''
        have h1 := (hB a ha).2
        have h2 := (hB' b hb'').1
        rw [hLc, hL] at h2
        exact Int64.lt_iff_toInt_lt.mpr (by omega)
      · intro id hid
        rcases List.mem_append.mp hid with hid | hid
        · obtain ⟨h1, h2⟩ := hB id hid
          exact ⟨h1, by push_cast; omega⟩
        · obtain ⟨h1, h2⟩ := hB' id hid
          rw [hLc, hL] at h1
          rw [hL'] at h2
          exact ⟨by omega, by push_cast; omega⟩
    cases hw : workPointActed (wfStateAt R l s0 evs k) e
    · simp only [hw, Bool.false_eq_true, ↓reduceIte, Int64.add_zero] at hb hc ⊢
      have := common 0 0 (by simp) (by simpa using hc) (by push_cast at hb ⊢; omega)
      simpa using this
    · simp only [hw, ↓reduceIte] at hb hc ⊢
      obtain ⟨hL, -, -⟩ := ih (by push_cast at hb ⊢; omega)
      have hL1 : (L + 1).toInt = L.toInt + (1 : Nat) := by
        have h1 : (1 : Int64).toInt = 1 := by decide
        rw [toInt_add_small L 1 (by decide) (by rw [hL, h1]; push_cast at hb ⊢; omega), h1]
        rfl
      exact common 1 1 hL1 hc (by push_cast at hb ⊢; omega)

/-- Clause 3 of `WorkflowEffectIds` follows from clause 1. -/
theorem effect_ids_run (R : RouteFn)
    (hstep : ∀ l s e, nextIds (s.table.lastEffect + (if workPointActed s e = true then 1 else 0))
      (tableIds (R l s e).2) = some (R l s e).1.table.lastEffect)
    (l : Limits) (s0 : WorkflowState) (evs : List (OutageRow × WorkflowEvent))
    (h0 : s0.table.issuePart = Table.empty.issuePart)
    (hb : (wfMinted R l s0 evs : Int) ≤ Int64.maxValue.toInt) :
    (wfTableIds R l s0 evs).Pairwise (· < ·) ∧ ∀ id ∈ wfTableIds R l s0 evs, 0 < id := by
  obtain ⟨-, hP, hB⟩ := ids_run R hstep l s0 evs h0 evs.length (Nat.le_refl _) (by
    unfold wfMinted wfTableIds at hb
    exact_mod_cast hb)
  refine ⟨hP, fun id hid => Int64.lt_iff_toInt_lt.mpr ?_⟩
  have h0' : (0 : Int64).toInt = 0 := by decide
  rw [h0']
  exact (hB id hid).1

theorem pwRunOf_append_single (R : RouteFn) (l : Limits) (key : WorkflowEvent → String)
    (e : WorkflowEvent) : ∀ (xs : List WorkflowEvent) (p : ProjectState),
      pwRunOf R l key p (xs ++ [e]) = (projectRoute R l key (pwRunOf R l key p xs) e).1
  | [], _ => rfl
  | _ :: xs, _ => pwRunOf_append_single R l key e xs _

theorem pwStateAt_succ (R : RouteFn) (l : Limits) (key : WorkflowEvent → String) (s0 : ProjectState)
    (evs : List WorkflowEvent) (k : Nat) (e : WorkflowEvent) (h : evs[k]? = some e) :
    pwStateAt R l key s0 evs (k + 1) = (projectRoute R l key (pwStateAt R l key s0 evs k) e).1 := by
  simp only [pwStateAt, List.take_add_one, h, Option.toList_some, pwRunOf_append_single]

theorem pwEffectsAt_some (R : RouteFn) (l : Limits) (key : WorkflowEvent → String)
    (s0 : ProjectState) (evs : List WorkflowEvent) (k : Nat) (e : WorkflowEvent)
    (h : evs[k]? = some e) :
    pwEffectsAt R l key s0 evs k = (projectRoute R l key (pwStateAt R l key s0 evs k) e).2 := by
  simp [pwEffectsAt, h]

/-- Over the first `k` steps of a project's run from an outage row whose counter is 0, of a route
whose steps take the outage row's next identities for the outage effects, while the run answers at
most the largest `Int64` outage effects: the row's counter is their count, and each outage
identity, of any issue, is above the ones before it and above 0. -/
theorem outage_ids_run (R : RouteFn)
    (hstep : ∀ l s e, nextIds s.table.outage.lastEffect (outageIds (R l s e).2) =
      some (R l s e).1.table.outage.lastEffect)
    (l : Limits) (key : WorkflowEvent → String) (s0 : ProjectState) (evs : List WorkflowEvent)
    (h0 : s0.tables.outage = OutageRow.empty) :
    ∀ k, k ≤ evs.length →
      (((List.range k).flatMap fun i => outageIds (pwEffectsAt R l key s0 evs i)).length : Int) ≤
          Int64.maxValue.toInt →
      (pwStateAt R l key s0 evs k).tables.outage.lastEffect.toInt =
          ((List.range k).flatMap fun i => outageIds (pwEffectsAt R l key s0 evs i)).length ∧
        ((List.range k).flatMap fun i => outageIds (pwEffectsAt R l key s0 evs i)).Pairwise (· < ·) ∧
        ∀ id ∈ (List.range k).flatMap (fun i => outageIds (pwEffectsAt R l key s0 evs i)),
          0 < id.toInt ∧
            id.toInt ≤ ((List.range k).flatMap fun i => outageIds (pwEffectsAt R l key s0 evs i)).length
  | 0, _, _ => by
    refine ⟨?_, by simp, by simp⟩
    simp only [List.range_zero, List.flatMap_nil, List.length_nil]
    show s0.tables.outage.lastEffect.toInt = _
    rw [h0]
    rfl
  | k + 1, hk, hb => by
    have hlt : k < evs.length := by omega
    obtain ⟨e, he⟩ : ∃ e, evs[k]? = some e := ⟨evs[k], List.getElem?_eq_getElem hlt⟩
    have ih := outage_ids_run R hstep l key s0 evs h0 k (by omega)
    have hc : nextIds (pwStateAt R l key s0 evs k).tables.outage.lastEffect
        (outageIds (pwEffectsAt R l key s0 evs k)) =
        some (pwStateAt R l key s0 evs (k + 1)).tables.outage.lastEffect := by
      rw [pwEffectsAt_some R l key s0 evs k e he, pwStateAt_succ R l key s0 evs k e he]
      exact hstep l ⟨(pwStateAt R l key s0 evs k).tables.table (key e),
        (pwStateAt R l key s0 evs k).issues⟩ e
    rw [List.range_succ, List.flatMap_append] at hb ⊢
    simp only [List.flatMap_cons, List.flatMap_nil, List.append_nil, List.length_append] at hb ⊢
    generalize (List.range k).flatMap (fun i => outageIds (pwEffectsAt R l key s0 evs i)) = A at hb ih ⊢
    generalize outageIds (pwEffectsAt R l key s0 evs k) = ids at hb hc ⊢
    generalize (pwStateAt R l key s0 evs (k + 1)).tables.outage.lastEffect = L' at hc ⊢
    generalize (pwStateAt R l key s0 evs k).tables.outage.lastEffect = L at hc ih
    obtain ⟨hL, hP, hB⟩ := ih (by push_cast at hb ⊢; omega)
    obtain ⟨hL', hP', hB'⟩ := nextIds_toInt ids L L' hc (by rw [hL]; push_cast at hb ⊢; omega)
    rw [hL] at hL'
    refine ⟨by rw [hL']; push_cast; omega, List.pairwise_append.mpr ⟨hP, hP', ?_⟩, ?_⟩
    · intro a ha b hb''
      have h1 := (hB a ha).2
      have h2 := (hB' b hb'').1
      rw [hL] at h2
      exact Int64.lt_iff_toInt_lt.mpr (by omega)
    · intro id hid
      rcases List.mem_append.mp hid with hid | hid
      · obtain ⟨h1, h2⟩ := hB id hid
        exact ⟨h1, by push_cast; omega⟩
      · obtain ⟨h1, h2⟩ := hB' id hid
        rw [hL] at h1
        rw [hL'] at h2
        exact ⟨by omega, by push_cast; omega⟩

/-- Clause 4 of `WorkflowEffectIds` follows from clause 2. -/
theorem effect_ids_outage (R : RouteFn)
    (hstep : ∀ l s e, nextIds s.table.outage.lastEffect (outageIds (R l s e).2) =
      some (R l s e).1.table.outage.lastEffect)
    (l : Limits) (key : WorkflowEvent → String) (s0 : ProjectState) (evs : List WorkflowEvent)
    (h0 : s0.tables.outage = OutageRow.empty)
    (hb : ((pwOutageIds R l key s0 evs).length : Int) ≤ Int64.maxValue.toInt) :
    (pwOutageIds R l key s0 evs).Pairwise (· < ·) ∧ ∀ id ∈ pwOutageIds R l key s0 evs, 0 < id := by
  obtain ⟨-, hP, hB⟩ := outage_ids_run R hstep l key s0 evs h0 evs.length (Nat.le_refl _) hb
  refine ⟨hP, fun id hid => Int64.lt_iff_toInt_lt.mpr ?_⟩
  have h0' : (0 : Int64).toInt = 0 := by decide
  rw [h0']
  exact (hB id hid).1

theorem workflow_effect_ids : WorkflowEffectIds stepWorkflow :=
  ⟨route_chain, route_outage_chain, effect_ids_run stepWorkflow route_chain,
    effect_ids_outage stepWorkflow route_outage_chain⟩

/-! ## Acts once -/

theorem onceAct_actKind {k : String} (h : OnceAct k) : ActKind k := by
  rcases h with h | h | h <;> rw [h] <;> decide

theorem onceAct_not_c5 {k : String} (h : OnceAct k) : ¬ C5Answer k := by
  rcases h with h | h | h <;> rw [h] <;> decide

/-- The entry of `r` is gone, or marked by act `k`. -/
def ActOrGone (k : String) (r : ID) (t : Table) : Prop :=
  Gone t r ∨ ∃ x, find? r t.entries = some x ∧ ActDone k x

theorem step_actOrGone (l : Limits) (t : Table) (e : TableEvent) (k : String) (r : ID) (hinv : Inv t)
    (h : ActOrGone k r t) : ActOrGone k r (stepTable l t e).1 :=
  actDone_or_gone_step l t e k r hinv h

theorem run_actOrGone (l : Limits) (k : String) (r : ID) : ∀ (evs : List TableEvent) (t : Table),
    Inv t → ActOrGone k r t → ActOrGone k r (routeRun l t evs)
  | [], _, _, h => h
  | e :: es, t, hinv, h =>
    run_actOrGone l k r es _ (inv_step l t e hinv) (step_actOrGone l t e k r hinv h)

theorem route_actOrGone (l : Limits) (s : WorkflowState) (e : WorkflowEvent) (k : String) (r : ID)
    (hinv : Inv s.table) (h : ActOrGone k r s.table) : ActOrGone k r (stepWorkflow l s e).1.table := by
  obtain ⟨evs, hF, -⟩ := route_follows l s e
  have ht := hF.1
  simp only at ht
  rw [ht]
  exact run_actOrGone l k r evs _ hinv h

/-- An act a routed step answers marks its entry, which it was not before the step. -/
theorem route_act_marks (l : Limits) (s : WorkflowState) (e : WorkflowEvent) (f : WorkflowEffect)
    (hinv : Inv s.table) (hf : f ∈ (stepWorkflow l s e).2) (hp : f.part = partTable)
    (hk : ActKind f.table.kind) :
    ActOrGone f.table.kind f.table.ref (stepWorkflow l s e).1.table ∧
      ¬ ActOrGone f.table.kind f.table.ref s.table := by
  obtain ⟨pre, post, hT, -, -, -⟩ := route_traced l s e
  rcases hT.2.2.1 f hf with h | h | ⟨-, k, ev, hk', ha⟩
  · simp at h
  · rw [h] at hp; exact absurd hp.symm partTable_ne
  · have hinvk := run_inv l ((pre ++ (answer s e).filterMap (c5Event (answerAt e)) ++ post).take k) _ hinv
    obtain ⟨x, x', hx, hx', hnd, hd⟩ := act_step l _ ev f.table ha hk
    refine ⟨?_, fun hbefore => ?_⟩
    · have ht := hT.1
      simp only at ht
      rw [ht, routeRun_split l s.table _ k ev hk']
      exact run_actOrGone l _ _ _ _ (inv_step l _ ev hinvk) (Or.inr ⟨x', hx', hd⟩)
    · rcases run_actOrGone l _ _ _ _ hinv hbefore with ⟨hn, -⟩ | ⟨y, hy, hyd⟩
      · rw [hn] at hx; cases hx
      · rw [hy] at hx
        cases hx
        exact hnd hyd

theorem wf_actOrGone (l : Limits) (s0 : WorkflowState) (h0 : s0.table.issuePart = Table.empty.issuePart)
    (evs : List (OutageRow × WorkflowEvent)) (k : String) (r : ID) (m : Nat)
    (h : ActOrGone k r (wfStateAt stepWorkflow l s0 evs m).table) :
    ∀ n, ActOrGone k r (wfStateAt stepWorkflow l s0 evs (m + n)).table
  | 0 => h
  | n + 1 => by
    rw [← Nat.add_assoc]
    cases hk : evs[m + n]? with
    | none => rw [wfStateAt_none _ _ _ _ _ hk]; exact wf_actOrGone l s0 h0 evs k r m h n
    | some p =>
      obtain ⟨o, e⟩ := p
      rw [wfStateAt_succ _ _ _ _ _ o e hk]
      exact route_actOrGone l ((wfStateAt stepWorkflow l s0 evs (m + n)).withOutage o) e k r
        (inv_withOutage o (wf_inv l s0 h0 evs (m + n))) (wf_actOrGone l s0 h0 evs k r m h n)

/-- From a table with no entry, no two steps of an issue's run answer the same act of the same
entry, whatever outage rows the run gives its steps. -/
theorem acts_once_run (l : Limits) (s0 : WorkflowState) (evs : List (OutageRow × WorkflowEvent))
    (i j : Nat) (f g : WorkflowEffect) (h0 : s0.table.issuePart = Table.empty.issuePart)
    (hij : i < j)
    (hf : f ∈ wfEffectsAt stepWorkflow l s0 evs i) (hg : g ∈ wfEffectsAt stepWorkflow l s0 evs j)
    (hfp : f.part = partTable) (hgp : g.part = partTable) (hk : OnceAct f.table.kind)
    (hkg : g.table.kind = f.table.kind) : g.table.ref ≠ f.table.ref := by
  intro href
  have hka := onceAct_actKind hk
  unfold wfEffectsAt at hf hg
  split at hf
  · rename_i oi ei hei
    split at hg
    · rename_i oj ej hej
      have hafter := (route_act_marks l ((wfStateAt stepWorkflow l s0 evs i).withOutage oi) ei f
        (inv_withOutage oi (wf_inv l s0 h0 evs i)) hf hfp hka).1
      rw [← wfStateAt_succ _ _ _ _ _ oi ei hei] at hafter
      have hj := wf_actOrGone l s0 h0 evs _ _ (i + 1) hafter (j - (i + 1))
      rw [show i + 1 + (j - (i + 1)) = j by omega] at hj
      have hnot := (route_act_marks l ((wfStateAt stepWorkflow l s0 evs j).withOutage oj) ej g
        (inv_withOutage oj (wf_inv l s0 h0 evs j)) hg hgp (by rw [hkg]; exact hka)).2
      rw [hkg, href] at hnot
      exact hnot hj
    · simp at hg
  · simp at hf

theorem filter_isAct_ofTable (k : String) : ∀ (fs : List TableEffect),
    ((fs.map ofTable).filter (isAct k)).length = fs.countP (fun a => a.kind == k)
  | [] => rfl
  | a :: as => by
    simp only [List.map_cons, List.filter_cons, List.countP_cons]
    have h := filter_isAct_ofTable k as
    by_cases hk : a.kind = k
    · simp [isAct, ofTable, hk, h]
    · simp [isAct, ofTable, hk, h]

/-- What the route adds for the C5 events of a core's answer holds no act. -/
theorem c5_effects_no_act (l : Limits) (k : String) (hk : OnceAct k) (effs : List WorkflowEffect)
    (evs : List TableEvent) (hevs : ∀ ev ∈ evs, ev.kind = "open" ∨ ev.kind = "close" ∨ ev.kind = "moot")
    (h : ∀ f ∈ effs, f ∈ ([] : List WorkflowEffect) ∨ f.part = partWorkflow ∨
      f.part = partTable ∧ ∃ t, ∃ ev ∈ evs, f.table ∈ (stepTable l t ev).2) :
    (effs.filter (isAct k)).length = 0 := by
  rw [List.length_eq_zero_iff, List.filter_eq_nil_iff]
  intro f hf hact
  simp only [isAct, Bool.and_eq_true, beq_iff_eq] at hact
  rcases h f hf with h | h | ⟨-, t, ev, hev, ha⟩
  · simp at h
  · rw [h] at hact; exact partTable_ne hact.1.symm
  · exact onceAct_not_c5 hk (hact.2 ▸ c5_answer_kind l t ev f.table (hevs ev hev) ha)

/-- A routed step answers each act at most once. -/
theorem route_act_count (l : Limits) (s : WorkflowState) (e : WorkflowEvent) (k : String)
    (hk : OnceAct k) : ((stepWorkflow l s e).2.filter (isAct k)).length ≤ 1 := by
  by_cases hw : e.part = partWorkflow
  · have hF := route_workflow l s e hw
    rw [c5_effects_no_act l k hk _ _ c5Events_kind hF.2]
    exact Nat.zero_le 1
  by_cases ht : e.part = partTable
  · rw [route_table l s e ht]
    rcases table_cases l ⟨s, []⟩ e.table with ⟨-, h⟩ | ⟨-, -, h⟩ | ⟨x, -, -, -, -, -, -, h⟩
    · rw [h]; simp
    · rw [h]
      simp only [List.nil_append, filter_isAct_ofTable]
      exact act_count l s.table e.table k (onceAct_actKind hk)
    · rw [h]
      simp only [give, List.filter_append, List.length_append, filter_isAct_ofTable]
      have hPF := pointRoute_follows l ⟨{ s with table := (stepTable l s.table e.table).1 }, []⟩
        e.table.at_ e.table.ref
      rw [c5_effects_no_act l k hk _ _ c5Events_kind hPF.2, Nat.zero_add]
      exact act_count l _ _ k (onceAct_actKind hk)
  · rw [route_other l s e hw ht]; simp

theorem workflow_acts_once : WorkflowActsOnce stepWorkflow :=
  ⟨fun l s e k hk => route_act_count l s e k hk,
   fun l s0 evs i j f g h0 hij hf hg hfp hgp hk hkg =>
     acts_once_run l s0 evs i j f g h0 hij hf hg hfp hgp hk hkg⟩

/-! ## Witnesses -/

namespace WorkflowWitness

/-- The planner's pass asks for its three points as effects 1 to 3. The implementer's work point
then takes identity 4, which the step gives the core, and its owner notice 5. At R10's largest
delays the run answers the issue's identities 1, 2, 3, 5 and 6, and the issue mints 6, far below
the bound; the join to the outage item takes identity 1 of the outage row's counter. -/
theorem workflow_effect_ids_coverage :
    tableIds (stepWorkflow defaultLimits opening passed).2 = [1, 2, 3] ∧
    (stepWorkflow defaultLimits opening passed).1.table.lastEffect = 3 ∧
    workPointActed delivering workDue = true ∧ delivering.table.lastEffect = 3 ∧
    tableIds (stepWorkflow defaultLimits delivering workDue).2 = [5] ∧
    (stepWorkflow defaultLimits delivering workDue).1.table.lastEffect = 5 ∧
    wfTableIds stepWorkflow defaultLimits opening latestDelays = [1, 2, 3, 5, 6] ∧
    wfMinted stepWorkflow defaultLimits opening latestDelays = 6 ∧
    outageIds (wfEffectsAt stepWorkflow defaultLimits opening latestDelays 3) = [1] := by
  decide

/-- Go's key of a routed event: the issue of a core's event, or the issue of the obligation a
runner's event names (`obligationIssue`, the text of the subject before its first `/`). -/
def eventIssue (e : WorkflowEvent) : String :=
  if e.part = partWorkflow then e.issue else (cut e.table.ref.subject).1

/-- Issue L-9 at planning, as L-7 is. -/
def otherIssue : Workflow.State := { issueAt 1 with issue := "L-9" }

/-- The planner's pass of L-9. -/
def passedOther : WorkflowEvent := workflowCoreEvent "L-9" passed.workflow

/-- The implementer's obligation L-9's planner's pass opens. -/
def otherRef : ID :=
  ((stepWorkflow defaultLimits ⟨Table.empty, [otherIssue]⟩ passedOther).1.table.entries.headD default).id

/-- A project of issues L-7 and L-9, both at planning, from the empty project. -/
def twoProject : ProjectState := { tables := Project.empty, issues := [issueAt 1, otherIssue] }

/-- Both planner's passes, then the outage point event of each implementer's obligation. -/
def twoJoins : List WorkflowEvent :=
  [passed, passedOther, workflowTableEvent (pointEvent 2010200 passedRef pointOutage),
   workflowTableEvent (pointEvent 2010200 otherRef pointOutage)]

/-- Each issue asks for its points as its own effects 1 to 3, so the issues' identities repeat;
both obligations join outage item 1, and their joins take the outage row's identities 1 and 2. -/
theorem workflow_outage_ids_coverage :
    tableIds (pwEffectsAt stepWorkflow defaultLimits eventIssue twoProject twoJoins 0) = [1, 2, 3] ∧
    tableIds (pwEffectsAt stepWorkflow defaultLimits eventIssue twoProject twoJoins 1) = [1, 2, 3] ∧
    pwOutageIds stepWorkflow defaultLimits eventIssue twoProject twoJoins = [1, 2] ∧
    (pwStateAt stepWorkflow defaultLimits eventIssue twoProject twoJoins 4).tables.outage.members =
      [passedRef, otherRef] := by
  decide

/-- The planner's pass, then the runner's point event of each of the implementer's three points
twice, the second 100 ms after the first; each event beside the outage row the step before it
wrote. -/
def repeatedPoints : List (OutageRow × WorkflowEvent) :=
  wfThreaded stepWorkflow defaultLimits opening
    [passed,
     workflowTableEvent (pointEvent 120200 passedRef pointWork),
     workflowTableEvent (pointEvent 120300 passedRef pointWork),
     workflowTableEvent (pointEvent 2000200 passedRef pointAlert),
     workflowTableEvent (pointEvent 2000300 passedRef pointAlert),
     workflowTableEvent (pointEvent 2010200 passedRef pointOutage),
     workflowTableEvent (pointEvent 2010300 passedRef pointOutage)]

/-- Each point's first event acts: the owner is told, then the issue alerted, then the entry joins the
outage item; each point's second event answers nothing. -/
theorem workflow_acts_once_coverage :
    (List.range 7).map (fun i => ((wfEffectsAt stepWorkflow defaultLimits opening repeatedPoints i).filter
        (·.part == partTable)).map (fun f => (f.table.kind, f.table.ref))) =
      [[("ask_point", passedRef), ("ask_point", passedRef), ("ask_point", passedRef)],
       [("owner_notice", passedRef)], [], [("issue_alert", passedRef)], [],
       [("outage_join", passedRef)], []] := by
  decide

end WorkflowWitness

/-- info: 'Daemon.workflow_effect_ids' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms workflow_effect_ids
/-- info: 'Daemon.workflow_acts_once' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms workflow_acts_once
/--
info: 'Daemon.WorkflowWitness.workflow_effect_ids_coverage' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms WorkflowWitness.workflow_effect_ids_coverage
/--
info: 'Daemon.WorkflowWitness.workflow_acts_once_coverage' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms WorkflowWitness.workflow_acts_once_coverage
/--
info: 'Daemon.WorkflowWitness.workflow_outage_ids_coverage' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms WorkflowWitness.workflow_outage_ids_coverage
/-- info: 'Daemon.coreEffect_chain' depends on axioms: [propext] -/
#guard_msgs in #print axioms coreEffect_chain
/-- info: 'Daemon.route_outage_chain' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms route_outage_chain
/-- info: 'Daemon.effect_ids_outage' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms effect_ids_outage

end Daemon

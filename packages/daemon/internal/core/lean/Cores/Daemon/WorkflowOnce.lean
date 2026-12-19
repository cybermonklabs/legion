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

theorem nextIds_append (L : EffectID) : ∀ (xs ys : List EffectID),
    nextIds L (xs ++ ys) = (nextIds L xs).bind fun m => nextIds m ys
  | [], _ => rfl
  | x :: xs, ys => by
    simp only [List.cons_append, nextIds]
    split
    · rename_i h; subst h; exact nextIds_append _ xs ys
    · rfl

theorem emit_chain (L : EffectID) (t : Table) (effs : List TableEffect) (a : TableEffect)
    (h : nextIds L (effs.map (·.id)) = some t.lastEffect) :
    nextIds L ((emit t effs a).2.map (·.id)) = some (emit t effs a).1.lastEffect := by
  simp only [emit, List.map_append, List.map_cons, List.map_nil, nextIds_append, h, Option.bind_some,
    nextIds, ↓reduceIte]

theorem emit_chain0 (t : Table) (a : TableEffect) :
    nextIds t.lastEffect ((emit t [] a).2.map (·.id)) = some (emit t [] a).1.lastEffect :=
  emit_chain _ t [] a rfl

/-- The table's step gives its effects the next identities of its counter, in order. -/
theorem stepTable_chain (l : Limits) (t : Table) (e : TableEvent) :
    nextIds t.lastEffect ((stepTable l t e).2.map (·.id)) = some (stepTable l t e).1.lastEffect := by
  rcases step_cases l t e with h | ⟨-, h⟩ | ⟨id, -, -, -, h⟩ | ⟨id, -, -, h⟩ | ⟨-, h⟩ | ⟨-, h⟩ |
      ⟨-, -, h⟩ | ⟨-, -, h⟩ <;> rw [h]
  · rfl
  · unfold stepOpen
    by_cases ha : above t.highest (openID e.open_) = true
    · by_cases hc : e.open_.until = 0 ∧ (l.work e.open_.workLimit).snd = false
      · simp only [ha, hc, ↓reduceIte, and_self]
        simp [emit, nextIds]
      · simp only [ha, hc, ↓reduceIte]
        simp [emit, nextIds]
    · simp only [ha, Bool.false_eq_true, ↓reduceIte]
      rfl
  · unfold prune
    dsimp only
    split
    · rfl
    · exact emit_chain0 _ _
  · unfold stepUnheld
    split
    · exact emit_chain0 _ _
    · rfl
  · unfold stepPoint
    split
    · repeat' split
      all_goals simp [emit, nextIds, nextOutage_lastEffect]
    · rfl
  · unfold stepOwnerCheck
    split
    · split
      · exact emit_chain0 _ _
      · rfl
    · rfl
  · exact emit_chain0 _ _
  · exact emit_chain0 _ _

theorem tableIds_append (xs ys : List WorkflowEffect) :
    tableIds (xs ++ ys) = tableIds xs ++ tableIds ys := by
  simp [tableIds, List.filter_append]

theorem tableIds_ofTable (fs : List TableEffect) : tableIds (fs.map ofTable) = fs.map (·.id) := by
  induction fs with
  | nil => rfl
  | cons a as ih =>
    simp only [tableIds, List.map_cons, List.filter_cons, ofTable] at ih ⊢
    simp [ih]

/-- The routing's table-part effects carry, in order, the identities after `L`, the last of them its
table's counter. -/
def RChain (L : EffectID) (st : WorkflowRouting) : Prop :=
  nextIds L (tableIds st.effects) = some st.s.table.lastEffect

theorem give_chain (l : Limits) (L : EffectID) (st : WorkflowRouting) (e : TableEvent)
    (h : RChain L st) : RChain L (give l st e) := by
  unfold RChain at h ⊢
  simp only [give, tableIds_append, tableIds_ofTable, nextIds_append, h, Option.bind_some]
  exact stepTable_chain l st.s.table e

theorem coreEffect_chain (l : Limits) (L : EffectID) (issue : String) (at_ : Time) (st : WorkflowRouting)
    (f : Workflow.Effect) (h : RChain L st) : RChain L (coreEffect l issue at_ st f) := by
  unfold coreEffect
  split
  · exact give_chain l L st _ h
  · split
    · exact give_chain l L st _ h
    · split
      · exact give_chain l L st _ h
      · unfold RChain at h ⊢
        simp only [tableIds_append]
        rw [show tableIds [{ part := partWorkflow, issue, workflow := f, table := default }] = [] by
          simp [tableIds, partWorkflow, partTable], List.append_nil]
        exact h

theorem fold_chain (l : Limits) (L : EffectID) (issue : String) (at_ : Time) :
    ∀ (fs : List Workflow.Effect) (st : WorkflowRouting), RChain L st →
      RChain L (fs.foldl (coreEffect l issue at_) st)
  | [], _, h => h
  | f :: fs, st, h => fold_chain l L issue at_ fs _ (coreEffect_chain l L issue at_ st f h)

theorem core_chain (l : Limits) (L : EffectID) (st : WorkflowRouting) (issue : String)
    (ev : Workflow.Event) (h : RChain L st) : RChain L (core l st issue ev) := by
  unfold core
  split
  split
  · exact h
  · exact fold_chain l L issue _ _ _ h

theorem pointRoute_chain (l : Limits) (L : EffectID) (st : WorkflowRouting) (at_ : Time) (ref : ID)
    (h : RChain L st) : RChain L (pointRoute l st at_ ref) := by
  unfold pointRoute
  split
  · exact core_chain l L st _ _ h
  · exact h

/-- The routed step's table-part effects carry, in order, the table's next identities after its
counter and the work point it acts on; the last of them is the counter after the step. -/
theorem route_chain (l : Limits) (s : WorkflowState) (e : WorkflowEvent) :
    nextIds (s.table.lastEffect + (if workPointActed s e = true then 1 else 0))
      (tableIds (stepWorkflow l s e).2) = some (stepWorkflow l s e).1.table.lastEffect := by
  have h0 : RChain s.table.lastEffect ⟨s, []⟩ := rfl
  by_cases hw : e.part = partWorkflow
  · have hn : workPointActed s e = false := by
      simp [workPointActed, hw, partWorkflow, partTable]
    rw [hn]
    simp only [Bool.false_eq_true, ↓reduceIte, Int64.add_zero]
    have hc := core_chain l _ ⟨s, []⟩ e.issue e.workflow h0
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
      exact stepTable_chain l s.table e.table
    · have hr : workPointActed s e = true := by
        simp only [workPointActed, ht, beq_self_eq_true, Bool.true_and]
        exact (reachesWork_iff _ _).2 ⟨hkp, hpw, x, hx, hat, hdue⟩
      rw [hr, h]
      simp only [↓reduceIte]
      apply give_chain
      apply pointRoute_chain
      show nextIds _ [] = some _
      simp only [nextIds, heq, emit]
  · have hn : workPointActed s e = false := by simp [workPointActed, ht]
    rw [hn, route_other l s e hw ht]
    simp only [Bool.false_eq_true, ↓reduceIte, Int64.add_zero]
    rfl

/-! ## Identities: runs -/

theorem toInt_add_small (a b : Int64) (hb0 : 0 ≤ b.toInt)
    (h : a.toInt + b.toInt ≤ Int64.maxValue.toInt) : (a + b).toInt = a.toInt + b.toInt := by
  rw [Int64.toInt_add]
  have ha := Int64.le_toInt a
  rw [Int64.toInt_maxValue] at h
  apply Int.bmod_eq_of_le <;> omega

/-- Below the largest `Int64`, a chain from `L` counts up over the integers. -/
theorem nextIds_toInt : ∀ (ids : List EffectID) (L L' : EffectID), nextIds L ids = some L' →
    L.toInt + ids.length ≤ Int64.maxValue.toInt →
    L'.toInt = L.toInt + ids.length ∧ ids.Pairwise (· < ·) ∧
      ∀ id ∈ ids, L.toInt < id.toInt ∧ id.toInt ≤ L'.toInt
  | [], L, L', h, _ => by
    simp only [nextIds, Option.some.injEq] at h
    subst h
    simp
  | id :: ids, L, L', h, hb => by
    simp only [nextIds] at h
    split at h
    · rename_i hid
      subst hid
      have hm : L.toInt + 1 ≤ Int64.maxValue.toInt := by simp only [List.length_cons] at hb; omega
      have h1 : (L + 1).toInt = L.toInt + 1 := toInt_add_small L 1 (by decide) (by simpa using hm)
      obtain ⟨hL', hp, hall⟩ := nextIds_toInt ids (L + 1) L' h
        (by rw [h1]; simp only [List.length_cons] at hb; omega)
      refine ⟨by rw [hL', h1]; simp only [List.length_cons]; omega,
        List.pairwise_cons.mpr ⟨fun b hb' => Int64.lt_iff_toInt_lt.mpr (hall b hb').1, hp⟩, ?_⟩
      intro b hb'
      rcases List.mem_cons.mp hb' with rfl | hb'
      · rw [h1, hL', h1]; omega
      · obtain ⟨h2, h3⟩ := hall b hb'
        rw [h1] at h2
        exact ⟨by omega, h3⟩
    · cases h

theorem wfEffectsAt_some (R : RouteFn) (l : Limits) (s0 : WorkflowState) (evs : List WorkflowEvent)
    (k : Nat) (e : WorkflowEvent) (h : evs[k]? = some e) :
    wfEffectsAt R l s0 evs k = (R l (wfStateAt R l s0 evs k) e).2 := by
  simp [wfEffectsAt, h]

/-- Over the first `k` steps of a run from the empty table of a route whose steps take the table's
next identities, while the table mints at most the largest `Int64` identities: the counter is the
count minted, and each identity is above the ones before it and above 0. -/
theorem ids_run (R : RouteFn)
    (hstep : ∀ l s e, nextIds (s.table.lastEffect + (if workPointActed s e = true then 1 else 0))
      (tableIds (R l s e).2) = some (R l s e).1.table.lastEffect)
    (l : Limits) (s0 : WorkflowState) (evs : List WorkflowEvent) (h0 : s0.table = Table.empty) :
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
    rw [h0]; rfl
  | k + 1, hk, hb => by
    have hlt : k < evs.length := by omega
    obtain ⟨e, he⟩ : ∃ e, evs[k]? = some e := ⟨evs[k], List.getElem?_eq_getElem hlt⟩
    have ih := ids_run R hstep l s0 evs h0 k (by omega)
    have hc := hstep l (wfStateAt R l s0 evs k) e
    have hacted : actedAt R l s0 evs k = workPointActed (wfStateAt R l s0 evs k) e := by
      simp [actedAt, he]
    rw [List.range_succ, List.flatMap_append, List.countP_append] at hb ⊢
    simp only [List.flatMap_cons, List.flatMap_nil, List.append_nil, List.countP_cons,
      List.countP_nil, Nat.zero_add, List.length_append, hacted,
      wfEffectsAt_some R l s0 evs k e he] at hb ⊢
    rw [wfStateAt_succ R l s0 evs k e he]
    generalize (List.range k).flatMap (fun i => tableIds (wfEffectsAt R l s0 evs i)) = A at hb ih ⊢
    generalize (List.range k).countP (actedAt R l s0 evs) = W at hb ih ⊢
    generalize tableIds (R l (wfStateAt R l s0 evs k) e).2 = ids at hb hc ⊢
    generalize (R l (wfStateAt R l s0 evs k) e).1.table.lastEffect = L' at hc ⊢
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

/-- Clause 2 of `WorkflowEffectIds` follows from clause 1. -/
theorem effect_ids_run (R : RouteFn)
    (hstep : ∀ l s e, nextIds (s.table.lastEffect + (if workPointActed s e = true then 1 else 0))
      (tableIds (R l s e).2) = some (R l s e).1.table.lastEffect)
    (l : Limits) (s0 : WorkflowState) (evs : List WorkflowEvent) (h0 : s0.table = Table.empty)
    (hb : (wfMinted R l s0 evs : Int) ≤ Int64.maxValue.toInt) :
    (wfTableIds R l s0 evs).Pairwise (· < ·) ∧ ∀ id ∈ wfTableIds R l s0 evs, 0 < id := by
  obtain ⟨-, hP, hB⟩ := ids_run R hstep l s0 evs h0 evs.length (Nat.le_refl _) (by
    unfold wfMinted wfTableIds at hb
    exact_mod_cast hb)
  refine ⟨hP, fun id hid => Int64.lt_iff_toInt_lt.mpr ?_⟩
  have h0' : (0 : Int64).toInt = 0 := by decide
  rw [h0']
  exact (hB id hid).1

theorem workflow_effect_ids : WorkflowEffectIds stepWorkflow :=
  ⟨route_chain, effect_ids_run stepWorkflow route_chain⟩

/-! ## Acts once -/

theorem onceAct_actKind {k : String} (h : OnceAct k) : ActKind k := by
  rcases h with h | h | h <;> rw [h] <;> decide

theorem onceAct_not_c5 {k : String} (h : OnceAct k) : ¬ C5Answer k := by
  rcases h with h | h | h <;> rw [h] <;> decide

/-- The entry of `r` is gone, or marked by act `k`. -/
def ActOrGone (k : String) (r : ID) (t : Table) : Prop :=
  Gone t r ∨ ∃ x, find? r t.entries = some x ∧ ActDone k x

theorem step_actOrGone (l : Limits) (t : Table) (e : TableEvent) (k : String) (r : ID) (hinv : Inv t)
    (h : ActOrGone k r t) : ActOrGone k r (stepTable l t e).1 := by
  rcases h with hg | ⟨x, hx, hd⟩
  · exact Or.inl (gone_step l t e r hg)
  · cases hy : find? r (stepTable l t e).1.entries with
    | some y => exact Or.inr ⟨y, hy, actDone_step l t e r k x y hx hy hd⟩
    | none =>
      left
      refine ⟨hy, ?_⟩
      obtain ⟨h, hh, hle⟩ := hinv.2 x (find?_mem hx)
      rw [find?_id hx] at hh hle
      obtain ⟨h', hh', hle'⟩ := step_highestKept l t e _ _ h hh
      exact ⟨h', hh', Int64.le_trans hle hle'⟩

theorem run_actOrGone (l : Limits) (k : String) (r : ID) : ∀ (evs : List TableEvent) (t : Table),
    Inv t → ActOrGone k r t → ActOrGone k r (runOf stepTable l t evs)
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
      rw [ht, runOf_split l s.table _ k ev hk']
      exact run_actOrGone l _ _ _ _ (inv_step l _ ev hinvk) (Or.inr ⟨x', hx', hd⟩)
    · rcases run_actOrGone l _ _ _ _ hinv hbefore with ⟨hn, -⟩ | ⟨y, hy, hyd⟩
      · rw [hn] at hx; cases hx
      · rw [hy] at hx
        cases hx
        exact hnd hyd

theorem wf_actOrGone (l : Limits) (s0 : WorkflowState) (h0 : s0.table = Table.empty)
    (evs : List WorkflowEvent) (k : String) (r : ID) (m : Nat)
    (h : ActOrGone k r (wfStateAt stepWorkflow l s0 evs m).table) :
    ∀ n, ActOrGone k r (wfStateAt stepWorkflow l s0 evs (m + n)).table
  | 0 => h
  | n + 1 => by
    rw [← Nat.add_assoc]
    cases hk : evs[m + n]? with
    | none => rw [wfStateAt_none _ _ _ _ _ hk]; exact wf_actOrGone l s0 h0 evs k r m h n
    | some e =>
      rw [wfStateAt_succ _ _ _ _ _ e hk]
      exact route_actOrGone l _ e k r (wf_inv l s0 h0 evs (m + n)) (wf_actOrGone l s0 h0 evs k r m h n)

/-- From the empty table, no two steps of a run answer the same act of the same entry. -/
theorem acts_once_run (l : Limits) (s0 : WorkflowState) (evs : List WorkflowEvent) (i j : Nat)
    (f g : WorkflowEffect) (h0 : s0.table = Table.empty) (hij : i < j)
    (hf : f ∈ wfEffectsAt stepWorkflow l s0 evs i) (hg : g ∈ wfEffectsAt stepWorkflow l s0 evs j)
    (hfp : f.part = partTable) (hgp : g.part = partTable) (hk : OnceAct f.table.kind)
    (hkg : g.table.kind = f.table.kind) : g.table.ref ≠ f.table.ref := by
  intro href
  have hka := onceAct_actKind hk
  unfold wfEffectsAt at hf hg
  split at hf
  · rename_i ei hei
    split at hg
    · rename_i ej hej
      have hafter := (route_act_marks l _ ei f (wf_inv l s0 h0 evs i) hf hfp hka).1
      rw [← wfStateAt_succ _ _ _ _ _ ei hei] at hafter
      have hj := wf_actOrGone l s0 h0 evs _ _ (i + 1) hafter (j - (i + 1))
      rw [show i + 1 + (j - (i + 1)) = j by omega] at hj
      have hnot := (route_act_marks l _ ej g (wf_inv l s0 h0 evs j) hg hgp (by rw [hkg]; exact hka)).2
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
delays the run answers 1, 2, 3, 5, 6 and 7, and the table mints 7, far below the bound. -/
theorem workflow_effect_ids_coverage :
    tableIds (stepWorkflow defaultLimits opening passed).2 = [1, 2, 3] ∧
    (stepWorkflow defaultLimits opening passed).1.table.lastEffect = 3 ∧
    workPointActed delivering workDue = true ∧ delivering.table.lastEffect = 3 ∧
    tableIds (stepWorkflow defaultLimits delivering workDue).2 = [5] ∧
    (stepWorkflow defaultLimits delivering workDue).1.table.lastEffect = 5 ∧
    wfTableIds stepWorkflow defaultLimits opening latestDelays = [1, 2, 3, 5, 6, 7] ∧
    wfMinted stepWorkflow defaultLimits opening latestDelays = 7 := by
  decide

/-- The planner's pass, then the runner's point event of each of the implementer's three points
twice, the second 100 ms after the first. -/
def repeatedPoints : List WorkflowEvent :=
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
/-- info: 'Daemon.coreEffect_chain' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms coreEffect_chain

end Daemon

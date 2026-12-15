import Cores.Daemon.WorkflowRun

/-!
# Acceptance defect: no routed statement names an effect's identity

`table.go:37-39`: "an effect's ID is minted from the table: the next effect takes LastEffect+1";
`core.go:14`: "EffectID names one effect; 0 names none"; R8: "Each effect has an identity. Its
result ... comes back as an event that names it. After a restart, the runner repeats each effect
with an unknown result under the same identity, and its receiver ignores a repeat."

The table's statements state the identity of each effect `stepTable` answers (`Created`'s point
requests take `lastEffect + 1` to `+ 3`; `EffectsEmitted`'s acts take `lastEffect + 1`). The eight
statements over the composed step (`WorkflowCreated`, `WorkflowKept`, `WorkflowOwnerTold`,
`WorkflowControllerTold`, `WorkflowOutageHolds`, `WorkflowForwards`, `WorkflowNoNotice`,
`WorkflowDeadlineMet`) read a table effect's kind, ref, point, time, recipient and item, never its
`id`, and no statement says the route's table effects are the table's answers.

`zeroIds` is `stepWorkflow` with every table effect's identity cleared to 0, the value a Go route
gives when it rebuilds a `TableEffect` and forgets its `ID`. It satisfies all eight
(`zeroIds_satisfies_all`). On the planner's pass the copy asks for its three points as effects 1,
2 and 3; `zeroIds` asks for all three as effect 0 (`zeroIds_control`). In production the runner
stores each `ask_point` under its identity (`corerun/workflowcore/composed.go:280-282`, `insert into
core_obligation_points (..., id, ...)`), whose table holds `id bigint not null check (id > 0)` and
`primary key (core, project, id)` (`store/migrations/20261214221811_core_obligations.up.sql:59-71`):
the commit of every step that opens an obligation is refused, and the runner retries it forever.
-/

namespace AccCore.RouteEffectIds

open Daemon Core

def clearId (f : WorkflowEffect) : WorkflowEffect :=
  if f.part = partTable then { f with table := { f.table with id := 0 } } else f

/-- `stepWorkflow`, every table effect's identity 0. -/
def zeroIds (l : Limits) (s : WorkflowState) (e : WorkflowEvent) : WorkflowState × List WorkflowEffect :=
  ((stepWorkflow l s e).1, (stepWorkflow l s e).2.map clearId)

@[simp] theorem clearId_part (f : WorkflowEffect) : (clearId f).part = f.part := by
  unfold clearId; split <;> rfl
@[simp] theorem clearId_kind (f : WorkflowEffect) : (clearId f).table.kind = f.table.kind := by
  unfold clearId; split <;> rfl
@[simp] theorem clearId_ref (f : WorkflowEffect) : (clearId f).table.ref = f.table.ref := by
  unfold clearId; split <;> rfl
@[simp] theorem clearId_point (f : WorkflowEffect) : (clearId f).table.point = f.table.point := by
  unfold clearId; split <;> rfl
@[simp] theorem clearId_at (f : WorkflowEffect) : (clearId f).table.at_ = f.table.at_ := by
  unfold clearId; split <;> rfl
@[simp] theorem clearId_to (f : WorkflowEffect) : (clearId f).table.to = f.table.to := by
  unfold clearId; split <;> rfl
@[simp] theorem clearId_item (f : WorkflowEffect) : (clearId f).table.item = f.table.item := by
  unfold clearId; split <;> rfl

theorem clearId_other (f : WorkflowEffect) (h : f.part ≠ partTable) : clearId f = f := by
  simp [clearId, h]

theorem mem_zero {l : Limits} {s : WorkflowState} {e : WorkflowEvent} {f : WorkflowEffect}
    (h : f ∈ (zeroIds l s e).2) : ∃ g ∈ (stepWorkflow l s e).2, f = clearId g := by
  simp only [zeroIds, List.mem_map] at h
  obtain ⟨g, hg, rfl⟩ := h
  exact ⟨g, hg, rfl⟩

theorem mem_zero' {l : Limits} {s : WorkflowState} {e : WorkflowEvent} {g : WorkflowEffect}
    (h : g ∈ (stepWorkflow l s e).2) : clearId g ∈ (zeroIds l s e).2 :=
  List.mem_map.mpr ⟨g, h, rfl⟩

theorem zeroIds_fst (l : Limits) (s : WorkflowState) (e : WorkflowEvent) :
    (zeroIds l s e).1 = (stepWorkflow l s e).1 := rfl

/-! ## Each routed statement holds of `zeroIds` -/

theorem zeroIds_created : WorkflowCreated zeroIds := by
  intro l s e
  obtain ⟨c1, c2, c3, c4, c5, c6⟩ := workflow_obligation_created l s e
  rw [zeroIds_fst]
  refine ⟨?_, c2, ?_, c4, ?_, c6⟩
  · intro f hf hp
    obtain ⟨g, hg, rfl⟩ := mem_zero hf
    simp only [clearId_part, clearId_kind] at hp ⊢
    exact c1 g hg hp
  · intro hinv id x hx hn
    obtain ⟨hm, ha⟩ := c3 hinv id x hx hn
    refine ⟨hm, fun p hp => ?_⟩
    obtain ⟨g, hg, h1, h2, h3, h4, h5⟩ := ha p hp
    exact ⟨clearId g, mem_zero' hg, by simpa using h1, by simpa using h2, by simpa using h3,
      by simpa using h4, by simpa using h5⟩
  · intro f hf hp hk
    obtain ⟨g, hg, rfl⟩ := mem_zero hf
    simp only [clearId_part, clearId_kind, clearId_ref, clearId_point, clearId_at] at hp hk ⊢
    exact c5 g hg hp hk

theorem zeroIds_kept : WorkflowKept zeroIds := by
  intro l s e hinv id x hx
  rw [zeroIds_fst]
  exact workflow_obligation_kept l s e hinv id x hx

theorem zeroIds_owner_told : WorkflowOwnerTold zeroIds := by
  intro l s e hinv
  obtain ⟨o1, o2⟩ := workflow_owner_told_at_check l s e hinv
  refine ⟨fun x hp hk hpw hx hat hdue htold => ?_, fun f hf hfp hfk => ?_⟩
  · rw [← o1 x hp hk hpw hx hat hdue htold]
    constructor
    · rintro ⟨f, hf, h1, h2, h3, h4⟩
      obtain ⟨g, hg, rfl⟩ := mem_zero hf
      exact ⟨g, hg, by simpa using h1, by simpa using h2, by simpa using h3, by simpa using h4⟩
    · rintro ⟨g, hg, h1, h2, h3, h4⟩
      exact ⟨clearId g, mem_zero' hg, by simpa using h1, by simpa using h2, by simpa using h3,
        by simpa using h4⟩
  · obtain ⟨g, hg, rfl⟩ := mem_zero hf
    simp only [clearId_part, clearId_kind, clearId_ref, clearId_to] at hfp hfk ⊢
    exact o2 g hg hfp hfk

theorem zeroIds_controller_told : WorkflowControllerTold zeroIds := by
  intro l s e
  obtain ⟨c1, c2⟩ := workflow_controller_told l s e
  refine ⟨fun x hp hk hpc hx hat htold => ?_, fun f hf hfp hfk => ?_⟩
  · obtain ⟨g, hg, h1, h2, h3⟩ := c1 x hp hk hpc hx hat htold
    exact ⟨clearId g, mem_zero' hg, by simpa using h1, by simpa using h2, by simpa using h3⟩
  · obtain ⟨g, hg, rfl⟩ := mem_zero hf
    simp only [clearId_part, clearId_kind, clearId_ref] at hfp hfk ⊢
    exact c2 g hg hfp hfk

theorem zeroIds_outage_holds : WorkflowOutageHolds zeroIds := by
  intro l s e hinv hoinv
  obtain ⟨h1, h2, h3, h4, h5, h6⟩ := workflow_outage_item_holds l s e hinv hoinv
  rw [zeroIds_fst]
  refine ⟨h1, fun x hp hk hpo hx hat => ?_, fun f hf hfp hfk => ?_, h4, fun f hf hfp hfk => ?_,
    fun h0 hin hout => ?_⟩
  · obtain ⟨hin, hjoin⟩ := h2 x hp hk hpo hx hat
    refine ⟨hin, fun h0 => ?_⟩
    obtain ⟨g, hg, g1, g2, g3, g4⟩ := hjoin h0
    exact ⟨clearId g, mem_zero' hg, by simpa using g1, by simpa using g2, by simpa using g3,
      by simpa using g4⟩
  · obtain ⟨g, hg, rfl⟩ := mem_zero hf
    simp only [clearId_part, clearId_kind, clearId_ref, clearId_item] at hfp hfk ⊢
    exact h3 g hg hfp hfk
  · obtain ⟨g, hg, rfl⟩ := mem_zero hf
    simp only [clearId_part, clearId_kind, clearId_item] at hfp hfk ⊢
    exact h5 g hg hfp hfk
  · obtain ⟨g, hg, g1, g2, g3⟩ := h6 h0 hin hout
    exact ⟨clearId g, mem_zero' hg, by simpa using g1, by simpa using g2, by simpa using g3⟩

theorem filter_clearId : ∀ fs : List WorkflowEffect,
    (fs.map clearId).filter (·.part == partWorkflow) = fs.filter (·.part == partWorkflow)
  | [] => rfl
  | f :: fs => by
    simp only [List.map_cons, List.filter_cons, clearId_part]
    by_cases h : f.part = partTable
    · have hw : (f.part == partWorkflow) = false := by rw [h]; decide
      simp only [hw]
      exact filter_clearId fs
    · rw [clearId_other f h, filter_clearId fs]

theorem zeroIds_forwards : WorkflowForwards zeroIds := by
  intro l s e
  show ((stepWorkflow l s e).2.map clearId).filter (·.part == partWorkflow) = _
  rw [filter_clearId]
  exact workflow_forwards l s e

theorem zeroIds_no_notice : WorkflowNoNotice zeroIds := by
  intro l s e
  rw [zeroIds_fst]
  exact workflow_opens_no_notice l s e

theorem wfRunOf_zero (l : Limits) : ∀ (s : WorkflowState) (evs : List WorkflowEvent),
    wfRunOf zeroIds l s evs = wfRunOf stepWorkflow l s evs
  | _, [] => rfl
  | s, e :: es => wfRunOf_zero l (stepWorkflow l s e).1 es

theorem wfStateAt_zero (l : Limits) (s0 : WorkflowState) (evs : List WorkflowEvent) (k : Nat) :
    wfStateAt zeroIds l s0 evs k = wfStateAt stepWorkflow l s0 evs k := wfRunOf_zero l _ _

theorem wfEffectsAt_zero (l : Limits) (s0 : WorkflowState) (evs : List WorkflowEvent) (i : Nat)
    (a : WorkflowEffect) (ha : a ∈ wfEffectsAt zeroIds l s0 evs i) :
    ∃ g ∈ wfEffectsAt stepWorkflow l s0 evs i, a = clearId g := by
  unfold wfEffectsAt at ha ⊢
  split at ha
  · rw [wfStateAt_zero] at ha
    exact mem_zero ha
  · simp at ha

theorem zeroIds_deadline_met : WorkflowDeadlineMet zeroIds := by
  intro l s0 evs i j a ev h0 ha hp hk hpt hij hj hevp hevk hevref hevpt hlo hhi
  obtain ⟨g, hg, rfl⟩ := wfEffectsAt_zero l s0 evs i a ha
  simp only [clearId_part, clearId_kind, clearId_point, clearId_ref, clearId_at] at hp hk hpt hevref hlo hhi ⊢
  simp only [wfStateAt_zero]
  exact workflow_deadline_met l s0 evs i j g ev h0 hg hp hk hpt hij hj hevp hevk hevref hevpt hlo hhi

theorem zeroIds_satisfies_all :
    WorkflowCreated zeroIds ∧ WorkflowKept zeroIds ∧ WorkflowOwnerTold zeroIds ∧
      WorkflowControllerTold zeroIds ∧ WorkflowOutageHolds zeroIds ∧ WorkflowForwards zeroIds ∧
      WorkflowNoNotice zeroIds ∧ WorkflowDeadlineMet zeroIds :=
  ⟨zeroIds_created, zeroIds_kept, zeroIds_owner_told, zeroIds_controller_told, zeroIds_outage_holds,
   zeroIds_forwards, zeroIds_no_notice, zeroIds_deadline_met⟩

open WorkflowWitness in
/-- Control: on the planner's pass the copy asks for the implementer's three points as effects 1,
2 and 3 (the table's `lastEffect + 1` to `+ 3`), and `zeroIds` asks for all three as effect 0. -/
theorem zeroIds_control :
    ((stepWorkflow defaultLimits opening passed).2.filter (·.part == partTable)).map
        (fun f => (f.table.kind, f.table.id)) =
      [("ask_point", 1), ("ask_point", 2), ("ask_point", 3)] ∧
    ((zeroIds defaultLimits opening passed).2.filter (·.part == partTable)).map
        (fun f => (f.table.kind, f.table.id)) =
      [("ask_point", 0), ("ask_point", 0), ("ask_point", 0)] := by
  decide

/-- info: 'AccCore.RouteEffectIds.zeroIds_satisfies_all' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms zeroIds_satisfies_all
/-- info: 'AccCore.RouteEffectIds.zeroIds_control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms zeroIds_control

end AccCore.RouteEffectIds

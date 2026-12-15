import Cores.Acceptance.Daemon.RouteEffectsUnconstrained
import Cores.Daemon.Faults.WorkflowStart
import Cores.Daemon.Faults.WorkflowNoOwnerCheck
import Cores.Daemon.Faults.WorkflowDropsOpen

/-!
# Acceptance: the registered fault `workflow-start-close-without-owe` satisfies every routed statement

The entry registered `dropOwe` (`Faults/WorkflowStart.lean`: at a work point the start closes and
the step's owe is dropped) as refuting `start_cases`, which is `startChecks stepWorkflow = true`, a
Boolean check of two fixed runs. No statement of R9 rejected it: its states are `stepWorkflow`'s and
it drops only workflow-part effects, so `routed_effects_free` gave all six routed statements
(`dropOwe_satisfies_all`). The owed step after a free start is then never sent, and only the fixed
runs of `startCases` saw it.

Control: `SameButEffects` is not a condition every route meets. The registered faults
`stepNoOwnerCheck` and `stepDropsOpen`, which the routed statements reject, fail it
(`no_owner_check_not_same`, `drops_open_not_same`).

`routed_effects_free` no longer holds (`RouteEffectsUnconstrained.routed_effects_not_free`).
`dropOwe_satisfies_all` still holds, now through `table_effects_suffice`: the six statements read
the step's state and its table-part effects, and dropping a forwarded effect changes neither. R8's
forwarding is stated apart, by `WorkflowForwards`, which rejects `dropOwe` (`dropOwe_rejected`, the
fault's registered witness `close_without_owe_refuted`).
-/

namespace AcceptDaemon.StartFault

open Daemon Core AcceptDaemon.RouteEffects Daemon.Faults.WorkflowStart

theorem dropOwe_same : SameButEffects dropOwe := by
  intro l s e
  unfold dropOwe
  split
  · rename_i hp
    refine ⟨rfl, ?_, ?_, ?_⟩
    · intro f hf hfp
      exact (workflow_obligation_created l s e).1 f (List.mem_filter.mp hf).1 hfp
    · intro f hf _ _
      exact (List.mem_filter.mp hf).1
    · intro f hf hfp _
      refine List.mem_filter.mpr ⟨hf, ?_⟩
      simp [startOwe, hfp, partTable, partWorkflow]
  · refine ⟨rfl, ?_, fun f hf _ _ => hf, fun f hf _ _ => hf⟩
    exact (workflow_obligation_created l s e).1

/-- `R`'s states and table-part effects are `stepWorkflow`'s. -/
def SameTablePart (R : RouteFn) : Prop :=
  ∀ l s e, (R l s e).1 = (stepWorkflow l s e).1 ∧
    ∀ f, f.part = partTable → (f ∈ (R l s e).2 ↔ f ∈ (stepWorkflow l s e).2)

/-- The six routed statements read only the step's state and its table-part effects. -/
theorem table_effects_suffice (R : RouteFn) (h : SameTablePart R) :
    WorkflowCreated R ∧ WorkflowKept R ∧ WorkflowOwnerTold R ∧ WorkflowOutageHolds R ∧
      WorkflowNoticeKept R ∧ WorkflowNoticeCarried R := by
  refine ⟨?_, ?_, ?_, ?_, ?_, ?_⟩
  · intro l s e
    obtain ⟨hs, hf⟩ := h l s e
    obtain ⟨c1, c2, c3, c4, c5⟩ := workflow_obligation_created l s e
    rw [hs]
    refine ⟨fun f hf' hp => c1 f ((hf f hp).1 hf') hp, c2, fun hinv id x hx hn => ?_, c4,
      fun f hf' hp hk => c5 f ((hf f hp).1 hf') hp hk⟩
    obtain ⟨hm, hask⟩ := c3 hinv id x hx hn
    refine ⟨hm, fun p hp => ?_⟩
    obtain ⟨f, hf', hrest⟩ := hask p hp
    exact ⟨f, (hf f hrest.1).2 hf', hrest⟩
  · intro l s e hinv id x hx
    rw [(h l s e).1]
    exact workflow_obligation_kept l s e hinv id x hx
  · intro l s e hinv
    obtain ⟨-, hf⟩ := h l s e
    obtain ⟨o1, o2⟩ := workflow_owner_told_at_check l s e hinv
    refine ⟨fun x hp hk hpw hx hat hdue htold => ⟨fun ⟨f, hf', hfp, hrest⟩ => ?_, fun hn => ?_⟩,
      fun f hf' hp hk => o2 f ((hf f hp).1 hf') hp hk⟩
    · exact (o1 x hp hk hpw hx hat hdue htold).1 ⟨f, (hf f hfp).1 hf', hfp, hrest⟩
    · obtain ⟨f, hf', hfp, hrest⟩ := (o1 x hp hk hpw hx hat hdue htold).2 hn
      exact ⟨f, (hf f hfp).2 hf', hfp, hrest⟩
  · intro l s e hinv hoinv
    obtain ⟨hs, hf⟩ := h l s e
    obtain ⟨o1, o2, o3, o4, o5, o6⟩ := workflow_outage_item_holds l s e hinv hoinv
    rw [hs]
    refine ⟨o1, fun x hp hk hpo hx hat => ?_, fun f hf' hp hk => o3 f ((hf f hp).1 hf') hp hk, o4,
      fun f hf' hp hk => o5 f ((hf f hp).1 hf') hp hk, fun h0 hin hnone => ?_⟩
    · obtain ⟨hl, hj⟩ := o2 x hp hk hpo hx hat
      refine ⟨hl, fun hx0 => ?_⟩
      obtain ⟨f, hf', hfp, hrest⟩ := hj hx0
      exact ⟨f, (hf f hfp).2 hf', hfp, hrest⟩
    · obtain ⟨f, hf', hfp, hrest⟩ := o6 h0 hin hnone
      exact ⟨f, (hf f hfp).2 hf', hfp, hrest⟩
  · intro l s e id x hinv hn hx
    rw [(h l s e).1]
    exact workflow_notice_kept l s e id x hinv hn hx
  · intro l s at_ id x hn hx
    rw [(h l s _).1]
    exact workflow_notice_carried l s at_ id x hn hx

theorem dropOwe_same_table : SameTablePart dropOwe := by
  intro l s e
  unfold dropOwe
  split
  · refine ⟨rfl, fun f hfp => ⟨fun hf => (List.mem_filter.mp hf).1, fun hf => ?_⟩⟩
    refine List.mem_filter.mpr ⟨hf, ?_⟩
    simp [startOwe, hfp, partTable, partWorkflow]
  · exact ⟨rfl, fun _ _ => Iff.rfl⟩

theorem dropOwe_satisfies_all :
    WorkflowCreated dropOwe ∧ WorkflowKept dropOwe ∧ WorkflowOwnerTold dropOwe ∧
      WorkflowOutageHolds dropOwe ∧ WorkflowNoticeKept dropOwe ∧ WorkflowNoticeCarried dropOwe :=
  table_effects_suffice dropOwe dropOwe_same_table

/-- R8's forwarding statement rejects `dropOwe`. -/
theorem dropOwe_rejected : ¬ WorkflowForwards dropOwe := close_without_owe_refuted

theorem no_owner_check_not_same : ¬ SameButEffects Daemon.Faults.WorkflowCompare.stepNoOwnerCheck := by
  intro h
  have hf : ∃ f ∈ (stepWorkflow defaultLimits WorkflowWitness.delivering WorkflowWitness.workDue).2,
      f.part = partTable ∧ f.table.kind = "owner_notice" := by decide
  obtain ⟨f, hf, hp, hk⟩ := hf
  have hin := (h defaultLimits WorkflowWitness.delivering WorkflowWitness.workDue).2.2.2 f hf hp hk
  have hnone : (Daemon.Faults.WorkflowCompare.stepNoOwnerCheck defaultLimits WorkflowWitness.delivering
      WorkflowWitness.workDue).2.all (fun f => f.table.kind != "owner_notice") = true := by decide
  have := List.all_eq_true.mp hnone f hin
  rw [hk] at this
  exact absurd this (by decide)

theorem drops_open_not_same : ¬ SameButEffects Daemon.Faults.stepDropsOpen := by
  intro h
  exact absurd (h defaultLimits Daemon.Faults.dropOpening Daemon.Faults.dropPassed).1 (by decide)

/--
info: 'AcceptDaemon.StartFault.dropOwe_satisfies_all' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms dropOwe_satisfies_all
/-- info: 'AcceptDaemon.StartFault.dropOwe_rejected' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms dropOwe_rejected
/--
info: 'AcceptDaemon.StartFault.no_owner_check_not_same' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms no_owner_check_not_same
/--
info: 'AcceptDaemon.StartFault.drops_open_not_same' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms drops_open_not_same
/--
info: 'AcceptDaemon.StartFault.dropOwe_same' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms dropOwe_same
/--
info: 'AcceptDaemon.StartFault.table_effects_suffice' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms table_effects_suffice
/--
info: 'AcceptDaemon.StartFault.dropOwe_same_table' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms dropOwe_same_table

end AcceptDaemon.StartFault

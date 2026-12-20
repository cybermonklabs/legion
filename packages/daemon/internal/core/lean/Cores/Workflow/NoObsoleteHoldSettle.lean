import Cores.Workflow.NoObsoleteHoldSettleFrame

/-!
# No obsolete hold: what a `Settle` leaves (`SettleLeaves`)

`settle_leaves` proves `NoObsoleteHold.SettleLeaves` (`NoObsoleteHoldCompose.lean`): after a `Settle` from a state
that meets the loader's contract, to a state that meets it, every task the core holds but one waiting for its agent has
a reason the spec names, or the settle's next pass would act on it (`Unsettled`, the exclusion that stands until
t-g1-sf merges, `infra-6532/g1-sf-main` 8e555a8bef3d, the fix in copy and Go; Go backing: Go's settle makes the same
single pass, `core/workflow/settle.go:34-42` at dd2687611432).

The settle's state is its last pass's, `returnLacking` (`Step.lean` `settle`). The proof reads each held task `t` in
that state, by the contract's states and waits there:

- verifying or done: `t` is finished, so not held;
- running and waiting for nothing: not held; waiting for its agent: set aside by the statement;
- running and waiting for its join: `JoinPending`, its place on its line by the contract's `joins`;
- running and waiting for its attestation: `NeedsUnpassed` where its join is not ready, `ApprovalPending` where its
  review does not let it, `MoveMissed` where no shut gate holds it, else `GateShut`, which reads that the pass would not
  return it (`returnsLacking` false);
- passed: `FinishMissed` where its attestation is complete, `RejoinMissed` where its join is idle, else
  `AttestationPending`, which reads that the pass would neither return nor rejoin it.

The two readings of the pass are `pass_leaves`: the pass decides each task from the state it begins with
(`LackingRules.returnLacking_spec`). A task it returns runs, waiting for nothing or its agent; one it rejoins runs,
waiting for its join (its first attesting place is on its line, `SettleLeave.firstAttesting_ok`); so a task passed or
waiting for its attestation after the pass is one it left as it was, which it named neither to return nor to rejoin.
The pass moves tasks only to running and keeps the rest of what those answers read (`SettleLeave.returnLacking_kept`),
so neither answer can turn true for a task it left (`SettleLeave.returnsLacking_moved`,
`SettleLeave.rejoinsUnread_moved`).
-/

namespace Workflow.NoObsoleteHold

open SettleAttest

namespace SettleLeave

/-- A task the pass began with stands, with its line, among the tasks it leaves. -/
theorem line_of {c z : List Task} (hm : z.map erase = c.map erase) {u : Task} (hu : u ∈ c) :
    ∃ v ∈ z, v.line = u.line := by
  have hmem : erase u ∈ z.map erase := by rw [hm]; exact List.mem_map_of_mem hu
  obtain ⟨v, hv, hve⟩ := List.mem_map.mp hmem
  exact ⟨v, hv, by have := congrArg Task.line hve; exact this⟩

/-- The rows' contract of the state the pass begins with, from the loader's contract of the state it leaves: the pass
keeps every task's id and line. -/
theorem contract_of {c z : State} (hz : HoldContract z) (hm : z.tasks.map erase = c.tasks.map erase) :
    Rows.Contract c := by
  refine ⟨by rw [← ids_of_erase hm]; exact hz.ids, fun u hu => ?_, fun u hu => ?_⟩
  · obtain ⟨v, hv, hl⟩ := line_of hm hu
    have himp := (hz.lines v hv).2.2
    unfold Rows.ImplementsAtSteps at himp ⊢
    rw [← hl]
    exact himp
  · obtain ⟨v, hv, hl⟩ := line_of hm hu
    rw [← hl]
    exact (hz.lines v hv).2.1

theorem length_kept (C : Stepping) : (returnLacking C).s.tasks.length = C.s.tasks.length := by
  have := congrArg List.length (returnLacking_kept C).tasks
  simpa using this

/-- What the settle's last pass leaves of the task at each index: as it was, the pass naming it neither to return nor
to rejoin; or running, waiting for nothing, its agent or its join. -/
theorem pass_cases (C : Stepping) (hz : HoldContract (returnLacking C).s) (j : Nat) (hj : j < C.s.tasks.length) :
    ((returnLacking C).s.tasks.getD j default = C.s.tasks.getD j default ∧
      returnsLacking C.s (C.s.tasks.getD j default) = false ∧
      rejoinsUnread C.s (C.s.tasks.getD j default) = false) ∨
    (((returnLacking C).s.tasks.getD j default).state = TaskRunning ∧
      (((returnLacking C).s.tasks.getD j default).wait = "" ∨
        ((returnLacking C).s.tasks.getD j default).wait = WaitAgent ∨
        ((returnLacking C).s.tasks.getD j default).wait = WaitJoin)) := by
  have hK := returnLacking_kept C
  have hc : Rows.Contract C.s := contract_of hz hK.tasks
  obtain ⟨h1, h2, h3⟩ := (LackingRules.returnLacking_spec C hc).2.1 j hj
  cases hr : returnsLacking C.s (C.s.tasks.getD j default)
  · cases hu : rejoinsUnread C.s (C.s.tasks.getD j default)
    · exact Or.inl ⟨h3 hr hu, rfl, rfl⟩
    · have hX : C.s.tasks.getD j default ∈ C.s.tasks := Rows.getD_mem hj
      obtain ⟨v, hv, hl⟩ := line_of hK.tasks hX
      have hok := firstAttesting_ok _ (hl ▸ (hz.lines v hv).1) (hc.2.2 _ hX)
      rw [(h2 hu).1 hok]
      exact Or.inr ⟨rfl, Or.inr (Or.inr rfl)⟩
  · obtain ⟨-, -, -, hst, hw⟩ := h1 hr
    exact Or.inr ⟨hst, hw.elim Or.inl (fun h => Or.inr (Or.inl h))⟩

/-- The pass moves tasks only to running, keeping the rest of what the readers read. -/
theorem pass_moved (C : Stepping) (hz : HoldContract (returnLacking C).s) : Moved C.s (returnLacking C).s := by
  have hK := returnLacking_kept C
  refine ⟨hK.attests, hK.evidence, hK.runs, hK.tasks, fun j => ?_⟩
  by_cases hj : j < C.s.tasks.length
  · rcases pass_cases C hz j hj with ⟨e, -, -⟩ | ⟨hs, -⟩
    · exact Or.inl e
    · exact Or.inr hs
  · left
    have hl := length_kept C
    have e : ∀ l : List Task, l.length ≤ j → l.getD j default = default := fun l hl => by
      rw [List.getD_eq_getElem?_getD, List.getElem?_eq_none_iff.mpr hl, Option.getD_none]
    rw [e _ (by omega), e _ (by omega)]

/-- After the settle's last pass, the pass would neither return nor rejoin a task that passed or waits for its
attestation. -/
theorem pass_leaves (C : Stepping) (hz : HoldContract (returnLacking C).s) (t : Task)
    (ht : t ∈ (returnLacking C).s.tasks)
    (hs : t.state = TaskPassed ∨ t.state = TaskRunning ∧ t.wait = WaitAttestation) :
    returnsLacking (returnLacking C).s t = false ∧ rejoinsUnread (returnLacking C).s t = false := by
  obtain ⟨j, hj, hjt⟩ := List.getElem_of_mem ht
  have hget : (returnLacking C).s.tasks.getD j default = t := by
    simp [List.getD_eq_getElem?_getD, hj, hjt]
  have hjC : j < C.s.tasks.length := by rw [← length_kept C]; exact hj
  rcases pass_cases C hz j hjC with ⟨e, hr, hu⟩ | ⟨hst, hw⟩
  · rw [hget] at e
    rw [← e] at hr hu
    have hM := pass_moved C hz
    constructor
    · cases h : returnsLacking (returnLacking C).s t
      · rfl
      · rw [returnsLacking_moved hM t h] at hr
        exact absurd hr (by decide)
    · cases h : rejoinsUnread (returnLacking C).s t
      · rfl
      · rw [rejoinsUnread_moved hM t h] at hu
        exact absurd hu (by decide)
  · rw [hget] at hst hw
    exfalso
    rcases hs with hp | ⟨-, hwa⟩
    · rw [hst] at hp
      exact absurd hp (by decide)
    · rcases hw with h | h | h <;> rw [h] at hwa <;> exact absurd hwa (by decide)

/-- A `Settle`'s state is its last pass's. -/
theorem settle_state (x : State) (at_ : Core.Time) :
    (step x (NewSettle at_)).1 =
      (returnLacking (joinCarried (endOverRuns
        (settleAttestations { s := x, effects := [], «at» := at_ }) none))).s := by
  rw [step_settle_at]
  rfl

/-- info: 'Workflow.NoObsoleteHold.SettleLeave.line_of' depends on axioms: [propext, Quot.sound] -/
#guard_msgs in #print axioms line_of
/--
info: 'Workflow.NoObsoleteHold.SettleLeave.contract_of' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms contract_of
/--
info: 'Workflow.NoObsoleteHold.SettleLeave.length_kept' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms length_kept
/-- info: 'Workflow.NoObsoleteHold.SettleLeave.pass_cases' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms pass_cases
/-- info: 'Workflow.NoObsoleteHold.SettleLeave.pass_moved' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms pass_moved
/--
info: 'Workflow.NoObsoleteHold.SettleLeave.pass_leaves' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms pass_leaves
/--
info: 'Workflow.NoObsoleteHold.SettleLeave.settle_state' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms settle_state

end SettleLeave

/-- After a `Settle`, every task the core holds, but one waiting for its agent, has a reason the spec names, or the
settle's next pass would act on it. -/
theorem settle_leaves : SettleLeaves := by
  intro x at_ _ _ hz t ht hh hnw
  rw [SettleLeave.settle_state] at hz ht hh ⊢
  generalize joinCarried (endOverRuns (settleAttestations { s := x, effects := [], «at» := at_ }) none) = C
    at hz ht hh ⊢
  have hleft := SettleLeave.pass_leaves C hz t ht
  generalize (returnLacking C).s = z at hz ht hh hleft ⊢
  obtain ⟨-, hnf, hrw⟩ := hh
  rcases hz.states t ht with hs | hs | hs | hs | hs
  · rcases hz.waits t ht hs with hw | hw | hw | hw
    · exact absurd hrw (by rw [hs, hw]; simp)
    · exact absurd ⟨hs, hw⟩ hnw
    · exact Or.inl (Or.inr (Or.inl ⟨hs, hw, hz.joins t ht hs hw⟩))
    · by_cases hj : JoinReady z t
      · by_cases hl : ReviewLets z t
        · by_cases hg : ¬ GateRead t ∨ GateOpen z t
          · exact Or.inr (Or.inr (Or.inr ⟨hs, hw, hj, hl, hg⟩))
          · obtain ⟨hg1, hg2⟩ := not_or.mp hg
            exact Or.inl (Or.inr (Or.inr (Or.inr (Or.inr (Or.inl
              ⟨hs, hw, hj, hl, Classical.not_not.mp hg1, hg2, (hleft (Or.inr ⟨hs, hw⟩)).1⟩)))))
        · exact Or.inl (Or.inr (Or.inr (Or.inr (Or.inl ⟨hs, hw, hj, hl⟩))))
      · exact Or.inl (Or.inr (Or.inr (Or.inl ⟨hs, hw, hj⟩)))
  · by_cases hc : AttestationComplete z t
    · exact Or.inr (Or.inl ⟨hs, hc⟩)
    · by_cases hi : RejoinsIdle z t
      · exact Or.inr (Or.inr (Or.inl ⟨hs, hi⟩))
      · obtain ⟨h1, h2⟩ := hleft (Or.inl hs)
        refine Or.inl (Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inl ⟨hs, hc, ?_⟩))))))
        rintro (h | h | h)
        · rw [h1] at h
          exact absurd h (by decide)
        · rw [h2] at h
          exact absurd h (by decide)
        · exact hi h
  · exact absurd (show Finished t from Or.inl (by unfold isDone; rw [hs]; decide)) hnf
  · exact absurd (show Finished t from Or.inl (by unfold isDone; rw [hs]; decide)) hnf
  · rcases hz.stopped t ht hs with hc | hc | hc
    · exact Or.inl (Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inl ⟨hs, hc⟩)))))))
    · exact Or.inl (Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inl ⟨hs, hc⟩))))))))
    · exact Or.inl (Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inr ⟨hs, hc⟩))))))))

/-- info: 'Workflow.NoObsoleteHold.settle_leaves' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms settle_leaves

end Workflow.NoObsoleteHold

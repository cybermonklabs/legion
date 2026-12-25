import Cores.Acceptance.Settle.MoveOnUnconstrained
import Cores.Workflow.Faults.SettleLeavesComplete

/-!
# What the new statement does reject, each with the unchanged copy accepted at the same input

These are the negative controls of the acceptance witnesses: `AttestationsSettled` (each pass of the attestations
settle of the registered `settle_passes`) and `settle_moves`' statement can fail, and fail for the clause named.

- (a) The identity: `identity_does_not_settle` gives `¬ SettleMovesFor id` and `¬ SettlePassesFor (settleWith id)`,
  the registered statements for the identity.
- (b) `completeCase`'s task made done at the wrong place: the first clause of `AttestRule` pins the output task.
- (c) `twoCase` with only the first task moved and nothing emitted for the second: the move clause asks an
  `end_step` of the second.
- (e) `enterCase`'s task moved with no effect: the move clause asks its `end_step`; `rejoinCase`'s task sent back with
  no join: the rejoin clause asks the join.
- The planted fault `SettleLeavesComplete`: its witness gives `¬ SettleMovesFor` of the faulted pass.
-/

namespace Workflow.Acceptance.Settle.Rejections

open Workflow SettleFrame SettleAttest SettleRules SettleKeeps SettlePasses Acceptance.Settle
open Acceptance.Settle.MoveOnUnconstrained

/-! ## (a) The identity -/

theorem identity_not_settle_moves : ¬ SettleMovesFor id := fun h =>
  identity_does_not_settle ⟨SettleKeeps.Kept.refl _, h completeCase (by decide)⟩

theorem joinedTask_state (t : Task) : (joinedTask t).state = t.state := by
  unfold joinedTask
  split <;> rfl

theorem identity_not_settle_passes : ¬ SettlePassesFor (settleWith id) := by
  intro h
  obtain ⟨R, A, B, C, D, hR0, hA, hB, hC, hD, hS⟩ := h completeCase.s 0 (by decide)
  rw [show R = releaseVerifying { s := completeCase.s, effects := [], «at» := 0 } from hR0,
    releaseVerifying_of_none _ (by decide +kernel)] at hA
  have hK := hA.kept
  have hid := hA.ids
  have hAc := hA.is_the_copy (by decide)
  have hA0 : A.s.tasks.getD 0 default = { completeCase.s.tasks.getD 0 default with state := TaskDone, wait := "" } := by
    rw [hAc]
    decide +kernel
  have hlen : A.s.tasks.length = 1 := by
    have := congrArg List.length hid
    simp only [List.length_map] at this
    exact this
  obtain ⟨a, ha⟩ := List.length_eq_one_iff.mp hlen
  have haS : a.state = TaskDone := by
    have := congrArg Task.state hA0
    rw [ha] at this
    simpa using this
  have hB' : B = _ := hB
  have hBt : B.s.tasks = A.s.tasks := by rw [hB']
  have hBo : B.s.outOfWorkflow = false := by rw [hB']; exact hK.2.2.2.2.2.1
  have hBl : B.s.lingers = false := by rw [hB']; exact hK.2.2.2.1
  have hBw : B.s.treeWaits = false := by rw [hB']; exact hK.2.2.2.2.2.2
  obtain ⟨-, -, hC3⟩ := hC
  obtain ⟨X, hX0, hXn, hXr⟩ := hC3 hBo hBl hBw
  have hBlen : B.s.tasks.length = 1 := by rw [hBt, hlen]
  rw [hBlen] at hXn
  have hR0 := hXr 0 (by rw [hBlen]; decide)
  have hnot : ¬ HeldAtRetro ((X 0).s.tasks.getD 0 default) := by
    rw [hX0, hBt, ha]
    intro hh
    have h2 := hh.2.1
    simp only [List.getD_cons_zero] at h2
    rw [haS] at h2
    exact absurd h2 (by decide)
  have hX1 : X 1 = X 0 := hR0.1 hnot
  have hCB : C = B := by rw [← hXn, hX1, hX0]
  have hCl : C.s.lingers = false := by rw [hCB]; exact hBl
  have hD' := hD.2 hCl
  have hDt : (D.s.tasks.getD 0 default).state = TaskDone := by
    rw [hD']
    show ((C.s.tasks.map joinedTask).getD 0 default).state = TaskDone
    rw [hCB, hBt, ha]
    simp [joinedTask_state, haS]
  have hts : ∀ t ∈ D.s.tasks, t.state = TaskDone := by
    intro t ht
    rw [hD'] at ht
    change t ∈ C.s.tasks.map joinedTask at ht
    rw [hCB, hBt, ha] at ht
    simp only [List.map_cons, List.map_nil, List.mem_singleton] at ht
    rw [ht, joinedTask_state, haS]
  have hD0 : returnLacking D = D :=
    returnLacking_none fun t ht => returnsLacking_state (by rw [hts t ht]; decide) (by rw [hts t ht]; decide)
  have hT : ((settleWith id completeCase.s 0).1.tasks.getD 0 default).state = TaskPassed := by decide +kernel
  rw [hS, hD0] at hT
  have := hDt.symm.trans hT
  exact absurd this (by decide)

/-! ## (b) A complete task made done at the wrong place -/

def wrongPlace : Stepping :=
  { completeCase with
    s.tasks := [{ completeCase.s.tasks.getD 0 default with state := TaskDone, wait := "", «at» := 2 }] }

theorem wrongPlace_rejected : ¬ AttestationsSettled completeCase wrongPlace := by
  rintro ⟨-, -, -, -, -, m, -, -, hr⟩
  have h := congrArg Task.«at» (((hr rfl rfl).1 0 (by decide)).1 rfl (by decide +kernel))
  exact absurd h (by decide +kernel)

theorem complete_copy_accepted : AttestationsSettled completeCase (settleAttestations completeCase) :=
  copy_settled completeCase (by decide)

/-! ## (c) Only the first of two tasks moved, nothing emitted for the second -/

def noSecondOut : Stepping :=
  { twoCase with
    s.tasks := [(settleAttestations twoCase).s.tasks.getD 0 default, twoCase.s.tasks.getD 1 default],
    effects := (settleAttestations twoCase).effects.filter (fun e => e.step.task != "y" && e.notice.task != "y") }

theorem noSecond_facts : noSecondOut.effects.map (·.kind) = [EffectNotice, EffectEndStep] := by decide +kernel

theorem noSecond_rejected : ¬ AttestationsSettled twoCase noSecondOut := by
  rintro ⟨-, -, -, -, -, m, hm, -, hr⟩
  have hm' : noSecondOut.effects = m := hm
  subst hm'
  have h3 := (((hr rfl rfl).1 1 (by decide)).2.2.1 (by decide +kernel) (Or.inl (by decide +kernel))).1
  exact absurd h3 (by decide +kernel)

theorem two_copy_accepted : AttestationsSettled twoCase (settleAttestations twoCase) :=
  copy_settled twoCase (by decide)

/-! ## (e) A move with no effect; a rejoin with no join -/

def noEffectOut : Stepping := { enterCase with s.tasks := (settleAttestations enterCase).s.tasks, effects := [] }

theorem noEffect_rejected : ¬ AttestationsSettled enterCase noEffectOut := by
  rintro ⟨-, -, -, -, -, m, hm, -, hr⟩
  have hm' : noEffectOut.effects = m := hm
  subst hm'
  exact absurd (((hr rfl rfl).1 0 (by decide)).2.2.1 (by decide +kernel) (Or.inl (by decide +kernel))).1
    (by decide +kernel)

theorem enter_copy_accepted : AttestationsSettled enterCase (settleAttestations enterCase) :=
  copy_settled enterCase (by decide)

def noJoinOut : Stepping := { rejoinCase with s.tasks := (settleAttestations rejoinCase).s.tasks, effects := [] }

theorem noJoin_rejected : ¬ AttestationsSettled rejoinCase noJoinOut := by
  rintro ⟨-, -, -, -, -, m, hm, -, hr⟩
  have hm' : noJoinOut.effects = m := hm
  subst hm'
  have h2 := ((hr rfl rfl).1 1 (by decide)).2.1 (Or.inl (by decide +kernel)) (by decide +kernel)
  -- no task of `rejoinCase` verifies, so the clause asks the rejoin and its join
  exact absurd (h2.1 (by decide +kernel)).2 (by decide +kernel)

<<<<<<< HEAD
private theorem rejoinCase_ids : (rejoinCase.s.tasks.map (·.id)).Nodup := by
  change (["i", "a"] : List String).Nodup
  decide

private theorem rejoinCase_no_move : SettleStill.NoMove rejoinCase := by
  intro k hk hm
  change k < 2 at hk
  have hk' : k = 0 ∨ k = 1 := by omega
  have hw : (rejoinCase.s.tasks.getD k default).wait = "" := by
    rcases hk' with rfl | rfl <;> rfl
  exact False.elim ((by decide : "" ≠ WaitAttestation) (hw.symm.trans hm.1.2.1))

private theorem fixed_rounds {x : Stepping} (h : settlePass x = x) (fuel : Nat) : settleRounds fuel x = x := by
  cases fuel with
  | zero => rfl
  | succ n =>
    unfold settleRounds
    dsimp only
    rw [h]
    simp

private theorem settle_eq_first_at_fixpoint {x : Stepping} (h : settlePass (settlePass x) = settlePass x) :
    settleAttestations x = settlePass x := by
  unfold settleAttestations settleRounds
  dsimp only
  rw [fixed_rounds h] <;> split <;> rfl

theorem rejoin_copy_accepted : AttestationsSettled rejoinCase (settleAttestations rejoinCase) := by
  have hfixed := SettleStill.pass_after_still rejoinCase rejoinCase_ids rfl rfl rejoinCase_no_move
  rw [settle_eq_first_at_fixpoint hfixed]
  exact copy_settled rejoinCase rejoinCase_ids
||||||| parent of 1bf5146b19f66 (proof(daemon): compose gate progress with sg5)
theorem rejoin_copy_accepted : AttestationsSettled rejoinCase (settleAttestations rejoinCase) :=
  copy_settled rejoinCase (by decide)
=======
/-- The copy's settle on `rejoinCase` is its first pass. The pass from that pass's output is quiet
(`SettleRepeat.PassQuiet`: three counts), so it changes nothing (`SettleFixpoint.settle_pass_quiet`), and the loop
returns the first quiet pass's output (`SettleRepeat.settleRounds_stop`). So the kernel computes those counts and
never compares the settle with the pass as unreduced terms, which recursed past any depth. -/
theorem rejoin_copy_accepted : AttestationsSettled rejoinCase (settleAttestations rejoinCase) := by
  have hN : (rejoinCase.s.tasks.map (·.id)).Nodup := by decide
  have hq : SettleRepeat.PassQuiet (settlePass rejoinCase) := by decide +kernel
  have hfix : settlePass (settlePass rejoinCase) = settlePass rejoinCase :=
    SettleFixpoint.settle_pass_quiet _ (by rw [(copy_settled rejoinCase hN).2.2.2.2.1]; exact hN) hq
  have hset : settleAttestations rejoinCase = settlePass rejoinCase := by
    unfold settleAttestations
    rcases SettleRepeat.settleRounds_stop (rejoinCase.s.tasks.length + 1) rejoinCase with
      ⟨hnq, -⟩ | ⟨k, -, -, hfirst, h⟩
    · exact absurd hq (hnq 1 (by decide))
    · rw [h]
      clear h
      match k, hfirst with
      | 0, _ => rfl
      | 1, _ => exact hfix
      | _ + 2, hfirst => exact absurd hq (hfirst 1 (by omega))
  rw [hset]
  exact copy_settled rejoinCase hN
>>>>>>> 1bf5146b19f66 (proof(daemon): compose gate progress with sg5)

/-! ## Work that stands, and the old guard

doc.go "To settle the attestations": "a step's work stands once its row completed, or on a reviewer's own approval".
Before LEGION's `81211bb4` the copy's guard (`WorkStands`) held for every row whose role is not the reviewer's,
completed or not, so a task with no row at its place was moved on. `old_guard_moved_without_row` keeps that record on
`noRowCase`, `soloCase` without its row: the old guard held, doc.go "To settle the attestations" does not, and the rule
now leaves the task waiting. In `soloCase`, whose row is completed, the work stands and the task moves on, so a pass
that leaves it waiting is rejected. -/

def noRowCase : Stepping := { soloCase with s.rows := [] }

theorem old_guard_moved_without_row :
    (stepRow noRowCase.s (noRowCase.s.tasks.getD 0 default)).completed = 0 ∧
    WorkStands noRowCase.s (noRowCase.s.tasks.getD 0 default) ∧
    ¬ WorkStandsDoc noRowCase.s (noRowCase.s.tasks.getD 0 default) ∧
    ¬ SettleAttest.MovesOn noRowCase.s (noRowCase.s.tasks.getD 0 default) ∧
    (settleAttestations noRowCase).s.tasks = noRowCase.s.tasks := by
  decide +kernel

theorem solo_wait_rejected : ¬ AttestationsSettled soloCase soloCase := by
  rintro ⟨-, -, -, -, -, m, hm, -, hr⟩
  have hm' : soloCase.effects = m := hm
  subst hm'
  exact absurd (((hr rfl rfl).1 0 (by decide)).2.2.1 (by decide +kernel) (Or.inl (by decide +kernel))).1
    (by decide +kernel)

/-! ## The planted fault `SettleLeavesComplete` -/

/-- The fault's witness gives the negation of the registered statement for the faulted pass. -/
theorem fault_negates_registered : ¬ SettleMovesFor Faults.SettleLeavesComplete.settleAttestations := by
  intro h
  apply Faults.SettleLeavesComplete.refutes
  intro st hN ha hl
  obtain ⟨-, -, -, -, m, hm, -, hr⟩ := h st hN
  exact ⟨m, hm, (hr ha hl).1⟩

/-- On `completeCase` the faulted pass is the identity, which the old frame accepts. -/
theorem fault_identity_at_complete :
    (Faults.SettleLeavesComplete.settleAttestations completeCase).s = completeCase.s ∧
    (Faults.SettleLeavesComplete.settleAttestations completeCase).effects = completeCase.effects := by
  decide +kernel

#print axioms old_guard_moved_without_row
#print axioms solo_wait_rejected
#print axioms identity_not_settle_moves
#print axioms identity_not_settle_passes
#print axioms wrongPlace_rejected
#print axioms complete_copy_accepted
#print axioms noSecond_facts
#print axioms noSecond_rejected
#print axioms two_copy_accepted
#print axioms noEffect_rejected
#print axioms enter_copy_accepted
#print axioms noJoin_rejected
#print axioms rejoin_copy_accepted
#print axioms fault_negates_registered
#print axioms fault_identity_at_complete

end Workflow.Acceptance.Settle.Rejections

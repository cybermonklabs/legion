import Cores.Acceptance.Settle.Common
import Cores.Acceptance.Workflow.SettleSkipsAttest

/-!
# The planted settles of 2d2fd4e2 and 9b25c3f5 at their own inputs, at the head

The head's negations of `MoveOnUnconstrained` (2d2fd4e2) and of Sol's B6 (`ReviewStationaryMove`, 9b25c3f5) use inputs
the head changed: `enterCase`, `twoCase` and `SettleFrame.soloCase` gained a completed row at the waiting task's place,
since doc.go:653 ("a step's work stands once its row completed") now decides whether the task moves on, and at the
original inputs no row was completed. This module reads the original planted outputs at the original inputs, at the
head:

- `enterCase0` (2d2fd4e2's `enterCase`, no completed row), `twoCase0` (its `twoCase`) and `soloCase0` (e6eeae09's
  `soloCase`, the head's `soloCase` without its row): no task rejoins or moves on by the rule, and the copy leaves every
  task as it was and emits nothing (`inputs_facts`).
- `stayOut0` (`x` where it stood, with the move's `end_step`), `stopOut0` (`x` stopped at place 9, with that
  `end_step`), `firstOnlyOut0` (the first task moved past its last place, the second left waiting, with `end_step`s)
  and `stationary0` (Sol's output: `x` left, its `end_step` written) each fail `AttestationsSettled` and the registered
  `settle_moves` statement (`left_rejects`: where nothing moves by the rule the chain keeps the rounds' tasks and adds
  only tells and reads).
- At `enterCase0` the original `stayOut`, as 2d2fd4e2 defines it (its `end_step`s are the copy's, now none), is the
  copy's own output, and at `soloCase0` W3's `skipAttest` gives the copy's `settle` (`original_now_copy`): at the
  original inputs those planted steps are no longer wrong, since the rule they were measured against changed.
-/

namespace AccCoreWf.SettleOriginals

open Workflow SettleFrame SettleAttest SettlePasses Acceptance.Settle

/-- Where no task of `st` rejoins or moves on by the rule, an output whose tasks are not the rounds' or that adds an
effect other than a tell or an ancestry read fails `AttestationsSettled` and `settle_moves`' statement. -/
theorem left_rejects (st A : Stepping) (ha : st.s.attests = true) (hl : st.s.lingers = false) (he : st.effects = [])
    (hN : (st.s.tasks.map (·.id)).Nodup)
    (hL : ∀ k, k < (finishedTasks st.s).length →
      ¬ (RejoinsIdle st.s (st.s.tasks.getD k default) ∨ RejoinsWaiting st.s (st.s.tasks.getD k default)) ∧
        ¬ SettleAttest.MovesOn st.s (st.s.tasks.getD k default))
    (hA : A.s.tasks ≠ finishedTasks st.s ∨ ∃ f ∈ A.effects, f.kind ≠ EffectTell ∧ f.kind ≠ EffectReadInputs) :
    ¬ AttestationsSettled st A ∧ ¬ SettleMovesFor (patched st A) := by
  have key : SettleChain st A → False := by
    intro hc
    obtain ⟨ht, hF⟩ := chain_left hc hL
    rcases hA with h | ⟨f, hf, hk1, hk2⟩
    · exact h ht
    · obtain ⟨-, -, -, -, -, l, hl', hall⟩ := hF
      rw [he, List.nil_append] at hl'
      rw [hl'] at hf
      rcases hall f hf with h | h
      · exact hk1 h
      · exact hk2 h
  refine ⟨?_, fun h => ?_⟩
  · rintro ⟨-, -, -, -, -, m, -, -, hr⟩
    exact key (hr ha hl).2
  · have hb := h st hN
    rw [patched_bad] at hb
    obtain ⟨-, -, -, -, m, -, -, hr⟩ := hb
    exact key (hr ha hl).2

/-- 2d2fd4e2's `enterCase`: `x` waits for attestation at its implementing place 1, no row there completed; place 2
is a testing place with a row of its claim. -/
def enterCase0 : Stepping :=
  { s := { (default : State) with
      attests := true, issue := "L-1", owner := "L-1/architect",
      tasks := [
        { (default : Task) with
          id := "x", «at» := 1, state := TaskRunning, wait := WaitAttestation,
          line := [dupStep, { (default : LineStep) with phase := Testing, role := Tester }] }],
      rows := [{ (default : Row) with task := "x", place := 2, role := Tester, claim := "L-1/tester" }] },
    effects := [], «at» := 0 }

/-- e6eeae09's `soloCase`: the head's `soloCase` without its completed row. -/
def soloCase0 : Stepping := { soloCase with s.rows := [] }

/-- 2d2fd4e2's `twoCase`: two tasks waiting for attestation at their last place, on e6eeae09's `soloCase`. -/
def twoCase0 : Stepping :=
  { soloCase0 with
    s.tasks := [{ dupTask with wait := WaitAttestation }, { dupTask with id := "y", wait := WaitAttestation }] }

/-- The `end_step` of a move of `x` from its place 1, passed. -/
def endX : Effect :=
  { (default : Effect) with
    kind := EffectEndStep
    step := { (default : StepRecord) with task := "x", place := 1, role := Implementer, result := ResultPassed } }

/-- The `end_step` of a move of `y` from its place 1, passed. -/
def endY : Effect :=
  { (default : Effect) with
    kind := EffectEndStep
    step := { (default : StepRecord) with task := "y", place := 1, role := Implementer, result := ResultPassed } }

/-- 2d2fd4e2's `stayOut` with e6eeae09's `end_step`: `x` where it stood. -/
def stayOut0 : Stepping := { enterCase0 with effects := [endX] }

/-- 2d2fd4e2's `stopOut`: `x` stopped at place 9, with the `end_step`. -/
def stopOut0 : Stepping :=
  { enterCase0 with
    s.tasks := [{ enterCase0.s.tasks.getD 0 default with state := TaskStopped, «at» := 9, wait := "" }],
    effects := [endX] }

/-- 2d2fd4e2's `firstOnlyOut`: the first task moved past its last place, as e6eeae09's copy moved it; the second left
waiting; both `end_step`s. -/
def firstOnlyOut0 : Stepping :=
  { twoCase0 with
    s.tasks := [{ dupTask with state := TaskPassed }, twoCase0.s.tasks.getD 1 default],
    effects := [endX, endY] }

/-- Sol's `endOnly` (9b25c3f5) at e6eeae09's `soloCase`: the correctly shaped `end_step` of `x`'s step. -/
def endOnly0 : Effect :=
  { (default : Effect) with
    id := 1, kind := EffectEndStep,
    step := { (default : StepRecord) with
      task := (soloCase0.s.tasks.getD 0 default).id, place := (soloCase0.s.tasks.getD 0 default).«at»,
      role := (stepAt (soloCase0.s.tasks.getD 0 default) (soloCase0.s.tasks.getD 0 default).«at»).1.role,
      claim := (stepRow soloCase0.s (soloCase0.s.tasks.getD 0 default)).claim,
      record := (stepRow soloCase0.s (soloCase0.s.tasks.getD 0 default)).record, result := ResultPassed } }

/-- Sol's `stationary` (9b25c3f5) at e6eeae09's `soloCase`: `x` left, its `end_step` written. -/
def stationary0 : Stepping := { soloCase0 with s.lastEffect := 1, effects := [endOnly0] }

/-- Controls: at the three original inputs no task rejoins or moves on by the rule (no row is completed, so no work
stands), and the copy leaves the tasks as they were and emits nothing. -/
theorem inputs_facts :
    (∀ k, k < (finishedTasks enterCase0.s).length →
      ¬ (RejoinsIdle enterCase0.s (enterCase0.s.tasks.getD k default) ∨
        RejoinsWaiting enterCase0.s (enterCase0.s.tasks.getD k default)) ∧
        ¬ SettleAttest.MovesOn enterCase0.s (enterCase0.s.tasks.getD k default)) ∧
    (∀ k, k < (finishedTasks twoCase0.s).length →
      ¬ (RejoinsIdle twoCase0.s (twoCase0.s.tasks.getD k default) ∨
        RejoinsWaiting twoCase0.s (twoCase0.s.tasks.getD k default)) ∧
        ¬ SettleAttest.MovesOn twoCase0.s (twoCase0.s.tasks.getD k default)) ∧
    (∀ k, k < (finishedTasks soloCase0.s).length →
      ¬ (RejoinsIdle soloCase0.s (soloCase0.s.tasks.getD k default) ∨
        RejoinsWaiting soloCase0.s (soloCase0.s.tasks.getD k default)) ∧
        ¬ SettleAttest.MovesOn soloCase0.s (soloCase0.s.tasks.getD k default)) ∧
    ¬ WorkStandsDoc enterCase0.s (enterCase0.s.tasks.getD 0 default) ∧
    (settleAttestations enterCase0).s.tasks = enterCase0.s.tasks ∧ (settleAttestations enterCase0).effects = [] ∧
    (settleAttestations twoCase0).s.tasks = twoCase0.s.tasks ∧ (settleAttestations twoCase0).effects = [] ∧
    (settleAttestations soloCase0).s.tasks = soloCase0.s.tasks ∧ (settleAttestations soloCase0).effects = [] := by
  decide +kernel

theorem stayOut0_rejected : ¬ AttestationsSettled enterCase0 stayOut0 ∧ ¬ SettleMovesFor (patched enterCase0 stayOut0) :=
  left_rejects _ _ rfl rfl rfl (by decide) inputs_facts.1 (Or.inr ⟨endX, by simp [stayOut0], by decide, by decide⟩)

theorem stopOut0_rejected : ¬ AttestationsSettled enterCase0 stopOut0 ∧ ¬ SettleMovesFor (patched enterCase0 stopOut0) :=
  left_rejects _ _ rfl rfl rfl (by decide) inputs_facts.1 (Or.inl (by decide +kernel))

theorem firstOnlyOut0_rejected :
    ¬ AttestationsSettled twoCase0 firstOnlyOut0 ∧ ¬ SettleMovesFor (patched twoCase0 firstOnlyOut0) :=
  left_rejects _ _ rfl rfl rfl (by decide) inputs_facts.2.1 (Or.inl (by decide +kernel))

theorem stationary0_rejected :
    ¬ AttestationsSettled soloCase0 stationary0 ∧ ¬ SettleMovesFor (patched soloCase0 stationary0) :=
  left_rejects _ _ rfl rfl rfl (by decide) inputs_facts.2.2.1
    (Or.inr ⟨endOnly0, by simp [stationary0], by decide, by decide⟩)

/-- 2d2fd4e2's `runCase` (DoneUnattested) on e6eeae09's `soloCase`: one task that runs and waits for nothing. -/
def runCase0 : Stepping := { soloCase0 with s.tasks := [dupTask] }

/-- 2d2fd4e2's `runOut`: that task made done. -/
def runOut0 : Stepping := { runCase0 with s.tasks := [{ dupTask with state := TaskDone, wait := "" }] }

/-- 2d2fd4e2's `notReadyCase` (StayMoved) on e6eeae09's `soloCase`: `x` waits for attestation and needs `z`, which
has not passed, so `x`'s join is not ready. -/
def notReadyCase0 : Stepping :=
  { soloCase0 with s.tasks := [{ dupTask with wait := WaitAttestation, needs := ["z"] }, { dupTask with id := "z" }] }

/-- 2d2fd4e2's `notReadyOut`: `x` moved on, passed, with its `end_step`. -/
def notReadyOut0 : Stepping :=
  { notReadyCase0 with
    s.tasks := [{ notReadyCase0.s.tasks.getD 0 default with state := TaskPassed, wait := "" },
                notReadyCase0.s.tasks.getD 1 default],
    effects := [endX] }

/-- The other two inputs the head's `soloCase` row changed fail the same way at their e6eeae09 form. -/
theorem runOut0_rejected : ¬ AttestationsSettled runCase0 runOut0 ∧ ¬ SettleMovesFor (patched runCase0 runOut0) :=
  left_rejects _ _ rfl rfl rfl (by decide) (by decide +kernel) (Or.inl (by decide +kernel))

theorem notReadyOut0_rejected :
    ¬ AttestationsSettled notReadyCase0 notReadyOut0 ∧ ¬ SettleMovesFor (patched notReadyCase0 notReadyOut0) :=
  left_rejects _ _ rfl rfl rfl (by decide) (by decide +kernel) (Or.inl (by decide +kernel))

/-- At the original inputs the original `stayOut`, as 2d2fd4e2 defines it from the copy's effects, is the copy's
output, and W3's `skipAttest` is the copy's `settle`. -/
theorem original_now_copy :
    ({ enterCase0 with effects := (settleAttestations enterCase0).effects.filter (·.kind == EffectEndStep) } :
      Stepping).s = (settleAttestations enterCase0).s ∧
    (settleAttestations enterCase0).effects.filter (·.kind == EffectEndStep) = (settleAttestations enterCase0).effects ∧
    AccWf.SettleSkipsAttest.skipAttest soloCase0.s 300 = settle soloCase0.s 300 := by
  decide +kernel

/-- info: 'AccCoreWf.SettleOriginals.left_rejects' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms left_rejects
/-- info: 'AccCoreWf.SettleOriginals.inputs_facts' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms inputs_facts
/-- info: 'AccCoreWf.SettleOriginals.stayOut0_rejected' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms stayOut0_rejected
/-- info: 'AccCoreWf.SettleOriginals.stopOut0_rejected' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms stopOut0_rejected
/--
info: 'AccCoreWf.SettleOriginals.firstOnlyOut0_rejected' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms firstOnlyOut0_rejected
/--
info: 'AccCoreWf.SettleOriginals.stationary0_rejected' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms stationary0_rejected
/-- info: 'AccCoreWf.SettleOriginals.runOut0_rejected' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms runOut0_rejected
/--
info: 'AccCoreWf.SettleOriginals.notReadyOut0_rejected' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms notReadyOut0_rejected
/-- info: 'AccCoreWf.SettleOriginals.original_now_copy' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms original_now_copy

end AccCoreWf.SettleOriginals

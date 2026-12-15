import Cores.Acceptance.Settle.Common

/-!
# A move on stated as an `end_step` only is no settle

doc.go:658-660: "Any other task that waits for attestation at a step whose work stands moves on, carrying its row's
report"; doc.go:553-557 (to move on): past the last place the task is done or passed, otherwise it stands at the next
place, which is entered (owe_task and its open, doc.go:613-614); either way notice (phase-finished) tells Owner. At
`e6eeae09` `AttestRule`'s move clause asked only `EndsStep`, and the frame let a task that waited for attestation be
anything once such an effect named it, so each planted output below met `settle_moves` and `settle_passes`. The pass is
now the chain of its tasks' steps (`SettleAttest.SettleChain`): a task that moves on leaves its place as `MovesFrom`
says, and a pass where nothing moves emits only the rounds' tells and reads.

In `enterCase` task `x` waits for attestation at its implementing place, its row there completed, before a testing
place; the copy moves it to place 2 and emits owe_task, open, the phase-finished notice and end_step. `stayOut` leaves
`x` where it stood and `stopOut` holds it at place 9 (no task stops since NoStop, so the planted output that put `x`
out of the way stopped now holds it). In `twoCase` both tasks wait at their last place with
their rows completed and both move; `firstOnlyOut` leaves the second waiting. `junkOut` makes `completeCase`'s task
done, as the rule says, and adds an open the copy never emits. The `*_facts` theorems are the controls.
-/

namespace Workflow.Acceptance.Settle.MoveOnUnconstrained

open Workflow SettleFrame SettleAttest SettlePasses Acceptance.Settle

/-- `x` waits for attestation at its implementing place 1, its row there completed; place 2 is a testing place with a
row of its claim. -/
def enterCase : Stepping :=
  { s := { (default : State) with
      attests := true, issue := "L-1", owner := "L-1/architect",
      tasks := [
        { (default : Task) with
          id := "x", «at» := 1, state := TaskRunning, wait := WaitAttestation,
          line := [dupStep, { (default : LineStep) with phase := Testing, role := Tester }] }],
      rows := [{ (default : Row) with task := "x", place := 1, role := Implementer, completed := 1 },
               { (default : Row) with task := "x", place := 2, role := Tester, claim := "L-1/tester" }] },
    effects := [], «at» := 0 }

/-- The end_step the copy emits for `x`. -/
def copyEnd : List Effect := (settleAttestations enterCase).effects.filter (·.kind == EffectEndStep)

/-- The rule's move clause binds `x`, no gate is read, and the copy enters place 2 with owe_task, open, the
phase-finished notice and end_step. -/
theorem enter_facts :
    SettleAttest.MovesOn enterCase.s (enterCase.s.tasks.getD 0 default) ∧
    ¬ GateRead (enterCase.s.tasks.getD 0 default) ∧
    ((settleAttestations enterCase).s.tasks.getD 0 default).«at» = 2 ∧
    (settleAttestations enterCase).effects.map (·.kind) = [EffectOweTask, EffectOpen, EffectNotice, EffectEndStep] ∧
    copyEnd.length = 1 := by
  decide +kernel

/-- `x` left where it stood, still waiting for attestation, with only the end_step. -/
def stayOut : Stepping := { enterCase with effects := copyEnd }

/-- `x` held at place 9, with the end_step. -/
def stopOut : Stepping :=
  { enterCase with
    s.tasks := [{ enterCase.s.tasks.getD 0 default with state := TaskHeld, «at» := 9, wait := "" }],
    effects := copyEnd }

/-- Along any chain from `enterCase`, `x` moves on to place 2. -/
theorem chain_enters (A : Stepping) (h : SettleChain enterCase A) : (A.s.tasks.getD 0 default).«at» = 2 := by
  obtain ⟨X, -, hAF, ht, hend, hs, -⟩ := h
  have hlen : (finishedTasks enterCase.s).length = 1 := by decide +kernel
  rw [hlen] at hend hs
  have h0 := hs 0 (by decide)
  unfold SettleStep at h0
  dsimp only at h0
  have hm := h0.2.1 enter_facts.1
  unfold MovedStep at hm
  dsimp only at hm
  obtain ⟨B, hBF, hB, hMF⟩ := hm.1 (Or.inl enter_facts.2.1)
  have hk : 0 < B.s.tasks.length := by
    rw [length_of_frame hBF, length_of_frame hAF]; decide
  have := (movesFrom_task hMF hB hk).2 (by decide +kernel)
  rw [← hend, this]
  decide

theorem not_entered (A : Stepping) (hA : (A.s.tasks.getD 0 default).«at» ≠ 2) :
    ¬ AttestationsSettled enterCase A ∧ ¬ SettleMovesFor (patched enterCase A) := by
  refine ⟨?_, fun h => ?_⟩
  · rintro ⟨-, -, -, -, -, m, -, -, hr⟩
    exact hA (chain_enters A (hr rfl rfl).2)
  · have hb := h enterCase (by decide)
    rw [patched_bad] at hb
    obtain ⟨-, -, -, -, m, -, -, hr⟩ := hb
    exact hA (chain_enters A (hr rfl rfl).2)

/-- `stayOut`, which leaves `x` at place 1, is no settle. -/
theorem stayOut_is_not_a_settle :
    ¬ AttestationsSettled enterCase stayOut ∧ ¬ SettleMovesFor (patched enterCase stayOut) :=
  not_entered stayOut (by decide +kernel)

/-- `stopOut`, which holds `x` at place 9, is no settle. -/
theorem stopOut_is_not_a_settle :
    ¬ AttestationsSettled enterCase stopOut ∧ ¬ SettleMovesFor (patched enterCase stopOut) :=
  not_entered stopOut (by decide +kernel)

/-- Two tasks waiting for attestation at their last place, their rows completed, each moved on by the rule. -/
def twoCase : Stepping :=
  { soloCase with
    s.tasks := [{ dupTask with wait := WaitAttestation }, { dupTask with id := "y", wait := WaitAttestation }],
    s.rows := [{ (default : Row) with task := "x", place := 1, role := Implementer, completed := 1 },
               { (default : Row) with task := "y", place := 1, role := Implementer, completed := 1 }] }

/-- The first task moved as the copy moves it; of the second, its end_step only, and it stays waiting. -/
def firstOnlyOut : Stepping :=
  { twoCase with
    s.tasks := [(settleAttestations twoCase).s.tasks.getD 0 default, twoCase.s.tasks.getD 1 default],
    effects := (settleAttestations twoCase).effects.filter (fun e => e.kind == EffectEndStep || e.notice.task != "y") }

theorem firstOnly_facts :
    SettleAttest.MovesOn twoCase.s (twoCase.s.tasks.getD 1 default) ∧
    ¬ GateRead (twoCase.s.tasks.getD 1 default) ∧
    ((settleAttestations twoCase).s.tasks.getD 1 default).state = TaskPassed ∧
    (firstOnlyOut.s.tasks.getD 1 default).wait = WaitAttestation ∧
    firstOnlyOut.effects.map (·.kind) = [EffectNotice, EffectEndStep, EffectEndStep] ∧
    (firstOnlyOut.effects.getD 0 default).notice.task = "x" := by
  decide +kernel

/-- Along any chain from `twoCase`, `y` moves past its last place and waits for nothing. -/
theorem chain_moves_second (A : Stepping) (h : SettleChain twoCase A) : (A.s.tasks.getD 1 default).wait = "" := by
  obtain ⟨X, -, -, ht, hend, hs, -⟩ := h
  have hlen : (finishedTasks twoCase.s).length = 2 := by decide +kernel
  rw [hlen] at hend hs
  have h1 := hs 1 (by decide)
  unfold SettleStep at h1
  dsimp only at h1
  have hm := h1.2.1 firstOnly_facts.1
  unfold MovedStep at hm
  dsimp only at hm
  obtain ⟨B, hBF, hB, hMF⟩ := hm.1 (Or.inl firstOnly_facts.2.1)
  have hX1 : (X 1).s.tasks.length = 2 := by
    have h0 := hs 0 (by decide)
    unfold SettleStep at h0
    dsimp only at h0
    have hm0 := h0.2.1 (by decide +kernel)
    unfold MovedStep at hm0
    dsimp only at hm0
    obtain ⟨B0, hB0F, hB0, hMF0⟩ := hm0.1 (Or.inl (by decide +kernel))
    have hk0 : 0 < B0.s.tasks.length := by
      rw [length_of_frame hB0F, ht]; decide +kernel
    unfold MovesFrom at hMF0
    dsimp only at hMF0
    rw [hB0] at hMF0
    rw [(hMF0.1 (by decide +kernel)).1, List.length_set, length_of_frame hB0F, ht]
    decide +kernel
  have hk : 1 < B.s.tasks.length := by rw [length_of_frame hBF, hX1]; decide
  rw [← hend]
  exact (movesFrom_task hMF hB hk).1 (by decide +kernel)

/-- `firstOnlyOut`, which leaves `y` waiting, is no settle. -/
theorem firstOnlyOut_is_not_a_settle :
    ¬ AttestationsSettled twoCase firstOnlyOut ∧ ¬ SettleMovesFor (patched twoCase firstOnlyOut) := by
  have hw : (firstOnlyOut.s.tasks.getD 1 default).wait ≠ "" := by decide +kernel
  refine ⟨?_, fun h => ?_⟩
  · rintro ⟨-, -, -, -, -, m, -, -, hr⟩
    exact hw (chain_moves_second _ (hr rfl rfl).2)
  · have hb := h twoCase (by decide)
    rw [patched_bad] at hb
    obtain ⟨-, -, -, -, m, -, -, hr⟩ := hb
    exact hw (chain_moves_second _ (hr rfl rfl).2)

/-- `completeCase`'s task made done, as the rule says, with an open of an obligation the copy never emits. -/
def junkOut : Stepping :=
  { completeCase with
    s.tasks := [{ completeCase.s.tasks.getD 0 default with state := TaskDone, wait := "" }],
    effects := [{ (default : Effect) with
      kind := EffectOpen, «open» := { (default : Core.Open) with subject := "L-9/ghost/1/tester/1" } }] }

theorem junk_facts : (settleAttestations completeCase).effects = [] := by decide +kernel

/-- In `completeCase` no task rejoins or moves on, so the pass emits only the rounds' tells and reads; `junkOut`'s open
is neither. -/
theorem junkOut_is_not_a_settle :
    ¬ AttestationsSettled completeCase junkOut ∧ ¬ SettleMovesFor (patched completeCase junkOut) := by
  have hlen : (finishedTasks completeCase.s).length = 1 := by decide +kernel
  have hL : ∀ k, k < 1 →
      ¬ (RejoinsIdle completeCase.s (completeCase.s.tasks.getD k default) ∨
        RejoinsWaiting completeCase.s (completeCase.s.tasks.getD k default)) ∧
      ¬ SettleAttest.MovesOn completeCase.s (completeCase.s.tasks.getD k default) := by decide +kernel
  have key : SettleChain completeCase junkOut → False := by
    intro hc
    obtain ⟨-, -, -, -, -, l, hl, hf⟩ := (chain_left hc (fun k hk => hL k (by rw [hlen] at hk; exact hk))).2
    have hl' : l = junkOut.effects := by simpa [completeCase] using hl.symm
    rcases hf _ (by rw [hl']; exact List.mem_singleton_self _) with h | h <;> exact absurd h (by decide)
  refine ⟨?_, fun h => ?_⟩
  · rintro ⟨-, -, -, -, -, m, -, -, hr⟩
    exact key (hr rfl rfl).2
  · have hb := h completeCase (by decide)
    rw [patched_bad] at hb
    obtain ⟨-, -, -, -, m, -, -, hr⟩ := hb
    exact key (hr rfl rfl).2

/--
info: 'Workflow.Acceptance.Settle.MoveOnUnconstrained.stayOut_is_not_a_settle' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms stayOut_is_not_a_settle
/--
info: 'Workflow.Acceptance.Settle.MoveOnUnconstrained.stopOut_is_not_a_settle' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms stopOut_is_not_a_settle
/--
info: 'Workflow.Acceptance.Settle.MoveOnUnconstrained.firstOnlyOut_is_not_a_settle' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms firstOnlyOut_is_not_a_settle
/--
info: 'Workflow.Acceptance.Settle.MoveOnUnconstrained.junkOut_is_not_a_settle' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms junkOut_is_not_a_settle

end Workflow.Acceptance.Settle.MoveOnUnconstrained

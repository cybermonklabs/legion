import Cores.Acceptance.Settle.Common

/-!
# A settle that moves a task the rule leaves waiting is no settle

doc.go "To settle the attestations": only "each task whose join is ready (each input it joins passed at a recorded head)
is settled", and a task waiting at reviewing moves "only on an approval of its pull request's head". At `e6eeae09`
`AttestRule` stated nothing about a task its clauses did not name, and the frame let a task that waited for attestation
become anything once an `end_step` named it, so `notReadyOut` and `reviewOut` met `settle_moves` and `settle_passes`.
The pass is now the chain of its tasks' steps (`SettleAttest.SettleStep`), in which a task that neither rejoins nor
moves on by the rule is left (`chain_left`).

`notReadyCase`: `x` waits for attestation and needs `z`, which still runs, so `x`'s join is not ready and the copy
leaves it waiting. `reviewCase`: `r` waits for attestation at reviewing on a completed review approving head `old`,
its pull request at `p`; the copy leaves it waiting. `notReady_facts` and `review_facts` are the controls; the two
theorems below state that moving either task fails the pass.
-/

namespace Workflow.Acceptance.Settle.StayMoved

open Workflow SettleFrame SettleAttest SettlePasses Acceptance.Settle

def notReadyCase : Stepping :=
  { soloCase with s.tasks := [{ dupTask with wait := WaitAttestation, needs := ["z"] }, { dupTask with id := "z" }] }

def endOf (id : String) (place : Int64) (role : String) : Effect :=
  { (default : Effect) with
    kind := EffectEndStep,
    step := { (default : StepRecord) with task := id, place := place, role := role, result := ResultPassed } }

def notReadyOut : Stepping :=
  { notReadyCase with
    s.tasks := [{ notReadyCase.s.tasks.getD 0 default with state := TaskPassed, wait := "" },
                notReadyCase.s.tasks.getD 1 default],
    effects := [endOf "x" 1 Implementer] }

theorem notReady_facts :
    ¬ JoinReady notReadyCase.s (notReadyCase.s.tasks.getD 0 default) ∧
    ¬ SettleAttest.MovesOn notReadyCase.s (notReadyCase.s.tasks.getD 0 default) ∧
    (settleAttestations notReadyCase).s.tasks = notReadyCase.s.tasks ∧
    (settleAttestations notReadyCase).effects = [] ∧
    ((settleAttestations soloCase).s.tasks.getD 0 default).state = TaskPassed := by
  decide +kernel

def reviewStep : LineStep := { (default : LineStep) with phase := Reviewing, role := Reviewer }

def reviewCase : Stepping :=
  { s := { (default : State) with
      attests := true,
      tasks := [{ (default : Task) with
        id := "r", «at» := 2, state := TaskRunning, wait := WaitAttestation, pullHead := "p",
        line := [dupStep, reviewStep] }],
      rows := [{ (default : Row) with
        task := "r", place := 2, role := Reviewer, completed := 1,
        decision := { (default : ReviewDecision) with state := DecisionApproved, head := "old" } }] },
    effects := [], «at» := 0 }

def reviewOut : Stepping :=
  { reviewCase with
    s.tasks := [{ reviewCase.s.tasks.getD 0 default with state := TaskPassed, wait := "" }],
    effects := [endOf "r" 2 Reviewer] }

theorem review_facts :
    WaitsSettled reviewCase.s (reviewCase.s.tasks.getD 0 default) ∧
    ¬ ReviewLets reviewCase.s (reviewCase.s.tasks.getD 0 default) ∧
    (settleAttestations reviewCase).s.tasks = reviewCase.s.tasks ∧
    (settleAttestations reviewCase).effects = [] := by
  decide +kernel

/-- `notReadyOut` moves `x`, which neither rejoins nor moves on by the rule, so the chain refuses it. -/
theorem notReadyOut_is_not_a_settle :
    ¬ AttestationsSettled notReadyCase notReadyOut ∧ ¬ SettleMovesFor (patched notReadyCase notReadyOut) := by
  have hlen : (finishedTasks notReadyCase.s).length = 2 := by decide +kernel
  have hL2 : ∀ k, k < 2 →
      ¬ Rejoins notReadyCase.s (notReadyCase.s.tasks.getD k default) ∧
      ¬ SettleAttest.MovesOn notReadyCase.s (notReadyCase.s.tasks.getD k default) := by decide +kernel
  have hW : ∀ k, k < 2 →
      ¬ TellsUnreadStalled notReadyCase.s (notReadyCase.s.tasks.getD k default) ∧
        ¬ TellsWorkStalled notReadyCase.s (notReadyCase.s.tasks.getD k default) := by decide +kernel
  have hV : aTaskVerifies (finishedTasks notReadyCase.s) = false := by decide +kernel
  have hne : notReadyOut.s.tasks ≠ finishedTasks notReadyCase.s := by decide +kernel
  have key : ∀ A : Stepping, A = notReadyOut → (notReadyCase.s.attests = true → notReadyCase.s.lingers = false →
      SettleChain notReadyCase A) → False := by
    intro A hA hc
    subst hA
    exact hne (chain_left (hc rfl rfl) (fun k hk => hL2 k (by rw [hlen] at hk; exact hk))
      (fun k hk => hW k (by rw [hlen] at hk; exact hk)) (fun _ _ _ _ => hV)).1
  refine ⟨?_, fun h => ?_⟩
  · rintro ⟨-, -, -, -, -, m, -, -, hr⟩
    exact key _ rfl (fun h1 h2 => (hr h1 h2).2)
  · have hb := h notReadyCase (by decide)
    rw [patched_bad] at hb
    obtain ⟨-, -, -, -, m, -, -, hr⟩ := hb
    exact key _ rfl (fun h1 h2 => (hr h1 h2).2)

/-- `reviewOut` moves `r`, which the rule leaves waiting at reviewing, so the chain refuses it. -/
theorem reviewOut_is_not_a_settle :
    ¬ AttestationsSettled reviewCase reviewOut ∧ ¬ SettleMovesFor (patched reviewCase reviewOut) := by
  have hlen : (finishedTasks reviewCase.s).length = 1 := by decide +kernel
  have hL1 : ∀ k, k < 1 →
      ¬ Rejoins reviewCase.s (reviewCase.s.tasks.getD k default) ∧
      ¬ SettleAttest.MovesOn reviewCase.s (reviewCase.s.tasks.getD k default) := by decide +kernel
  have hW : ∀ k, k < 1 →
      ¬ TellsUnreadStalled reviewCase.s (reviewCase.s.tasks.getD k default) ∧
        ¬ TellsWorkStalled reviewCase.s (reviewCase.s.tasks.getD k default) := by decide +kernel
  have hV : aTaskVerifies (finishedTasks reviewCase.s) = false := by decide +kernel
  have hne : reviewOut.s.tasks ≠ finishedTasks reviewCase.s := by decide +kernel
  have key : ∀ A : Stepping, A = reviewOut → (reviewCase.s.attests = true → reviewCase.s.lingers = false →
      SettleChain reviewCase A) → False := by
    intro A hA hc
    subst hA
    exact hne (chain_left (hc rfl rfl) (fun k hk => hL1 k (by rw [hlen] at hk; exact hk))
      (fun k hk => hW k (by rw [hlen] at hk; exact hk)) (fun _ _ _ _ => hV)).1
  refine ⟨?_, fun h => ?_⟩
  · rintro ⟨-, -, -, -, -, m, -, -, hr⟩
    exact key _ rfl (fun h1 h2 => (hr h1 h2).2)
  · have hb := h reviewCase (by decide)
    rw [patched_bad] at hb
    obtain ⟨-, -, -, -, m, -, -, hr⟩ := hb
    exact key _ rfl (fun h1 h2 => (hr h1 h2).2)

/--
info: 'Workflow.Acceptance.Settle.StayMoved.notReadyOut_is_not_a_settle' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms notReadyOut_is_not_a_settle
/--
info: 'Workflow.Acceptance.Settle.StayMoved.reviewOut_is_not_a_settle' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms reviewOut_is_not_a_settle

end Workflow.Acceptance.Settle.StayMoved

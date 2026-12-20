import Cores.Acceptance.Settle.Common

/-!
# A settle that moves a task the rule leaves waiting is no settle

doc.go:652: only "each task whose join is ready (each input it joins passed at a recorded head) is settled";
doc.go:659-660: a task waiting at reviewing moves "only on an approval of its pull request's head". At `e6eeae09`
`AttestRule` stated nothing about a task its clauses did not name, and the frame let a task that waited for attestation
become anything once an `end_step` named it, so `notReadyOut` and `reviewOut` met `settle_moves` and `settle_passes`.
The pass is now the chain of its tasks' steps (`SettleAttest.SettleStep`), in which a task that neither rejoins, moves
on nor enters its review again by the rule is left (`chain_left`), and a task that enters its review again is entered
there (`ReenteredStep`: R13's stale-pass rerun, LEGION 2026-12-18 08:34Z).

`notReadyCase`: `x` waits for attestation and needs `z`, which still runs, so `x`'s join is not ready and the copy
leaves it waiting. `reviewCase`: `r` waits for attestation at reviewing on a completed review approving head `old`,
its pull request at `p`; the copy enters its review again, its wait ended. `notReady_facts` and `review_facts` are the
controls; the two theorems below state that moving either task to passed, its step ended, fails the pass.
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
    ReentersReview reviewCase.s (reviewCase.s.tasks.getD 0 default) ∧
    ((settleAttestations reviewCase).s.tasks.getD 0 default).state = TaskRunning ∧
    ((settleAttestations reviewCase).s.tasks.getD 0 default).wait = "" := by
  decide +kernel

/-- `notReadyOut` moves `x`, which neither rejoins nor moves on by the rule, so the chain refuses it. -/
theorem notReadyOut_is_not_a_settle :
    ¬ AttestationsSettled notReadyCase notReadyOut ∧ ¬ SettleMovesFor (patched notReadyCase notReadyOut) := by
  have hlen : (finishedTasks notReadyCase.s).length = 2 := by decide +kernel
  have hL2 : ∀ k, k < 2 →
      ¬ (RejoinsIdle notReadyCase.s (notReadyCase.s.tasks.getD k default) ∨
        RejoinsWaiting notReadyCase.s (notReadyCase.s.tasks.getD k default)) ∧
      ¬ SettleAttest.MovesOn notReadyCase.s (notReadyCase.s.tasks.getD k default) ∧
      ¬ ReentersReview notReadyCase.s (notReadyCase.s.tasks.getD k default) := by decide +kernel
  have hne : notReadyOut.s.tasks ≠ finishedTasks notReadyCase.s := by decide +kernel
  have key : ∀ A : Stepping, A = notReadyOut → (notReadyCase.s.attests = true → notReadyCase.s.lingers = false →
      SettleChain notReadyCase A) → False := by
    intro A hA hc
    subst hA
    exact hne (chain_left (hc rfl rfl) (fun k hk => hL2 k (by rw [hlen] at hk; exact hk))).1
  refine ⟨?_, fun h => ?_⟩
  · rintro ⟨-, -, -, -, -, m, -, -, hr⟩
    exact key _ rfl (fun h1 h2 => (hr h1 h2).2)
  · have hb := h notReadyCase (by decide)
    rw [patched_bad] at hb
    obtain ⟨-, -, -, -, m, -, -, hr⟩ := hb
    exact key _ rfl (fun h1 h2 => (hr h1 h2).2)

/-- `reviewOut` moves `r` to passed, its step ended, where the rule enters its review again, so the chain refuses it:
the entry at a review leaves the task running or waiting for its children. -/
theorem reviewOut_is_not_a_settle :
    ¬ AttestationsSettled reviewCase reviewOut ∧ ¬ SettleMovesFor (patched reviewCase reviewOut) := by
  have hlen : (finishedTasks reviewCase.s).length = 1 := by decide +kernel
  have hR : ReentersReview reviewCase.s (reviewCase.s.tasks.getD 0 default) := by decide +kernel
  have hp : (stepAt (reviewCase.s.tasks.getD 0 default) (reviewCase.s.tasks.getD 0 default).«at»).1.phase =
      Reviewing := by decide +kernel
  have hacc : (stepAt (reviewCase.s.tasks.getD 0 default) (reviewCase.s.tasks.getD 0 default).«at»).1.phase ≠
      Accepting := by rw [hp]; decide
  have hmer : (stepAt (reviewCase.s.tasks.getD 0 default) (reviewCase.s.tasks.getD 0 default).«at»).1.phase ≠
      Merging := by rw [hp]; decide
  have key : ∀ A : Stepping, A = reviewOut → (reviewCase.s.attests = true → reviewCase.s.lingers = false →
      SettleChain reviewCase A) → False := by
    intro A hA hc
    subst hA
    obtain ⟨X, -, -, h0, hend, hs, -⟩ := hc rfl rfl
    rw [hlen] at hend hs
    have hs0 := hs 0 (by decide)
    unfold SettleStep at hs0
    dsimp only at hs0
    obtain ⟨-, entered, hE, hstate⟩ := hs0.2.2.1 hR
    have hl0 : 0 < (X 0).s.tasks.length := by rw [h0]; decide +kernel
    obtain ⟨-, -, hst⟩ := entry_review hE hl0 (noHold_review hp) hacc hmer
    have ht : entered.tasks = reviewOut.s.tasks := by
      have ht := congrArg State.tasks hstate
      rw [hend] at ht
      exact ht.symm
    rw [ht] at hst
    rcases hst with hst | hst <;> exact absurd hst (by decide +kernel)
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

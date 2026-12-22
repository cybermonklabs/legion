import Cores.Acceptance.Workflow.SettleForgedCauses

/-!
# Acceptance at 97d60f6a9098: an `AwaitAgent` the copy refuses, answered by a forged held start

A fresh reader planted `holdsStale`: the copy everywhere but at one (state, `AwaitAgent`) input, `staleAwait` on
`retroState`, an `AwaitAgent` for `z`'s retro start at place 1 on the claim `old`, which `z`'s step no longer has (its
claim is `r`). The copy's `awaitAgent` guard fails on the claim, so the copy changes nothing and keeps `z`'s retro run
owed. The plant moots that run beside an `await_agent` of `z` at place 1, role `retro`, and its start `Open`. It met all
twenty-two statements of `AccWf.Transport.AllC5` at 97d60f6a9098: `C5Frames.AwaitEntry` asked only that the task run at
the place, and `AwaitAgentHoldsStart` speaks only where the guard passes.

`AwaitEntry` now asks the copy's guard: a step of the task's line at the place, of the start's role, phase and claim
(where a valid held start stands, `AwaitAgentHeldChangesNothing` already fixes the answer as nothing). `refutes` proves
`MootOnlyAtWithdrawal` refuses `holdsStale`; `holdsStale_withdraws` is its control: the copy keeps the run the plant
withdraws, and the guard fails on the claim alone.
-/

namespace AccWf.AwaitForgedStart

open Workflow C5Witness AccWf.SettleForgedCauses

/-- An `AwaitAgent` for `z`'s retro start at place 1, on a claim `z`'s step no longer has. -/
def staleAwait : Event :=
  NewAwaitAgent 300 { (default : Owe) with task := "z", place := 1, role := "retro", phase := Retro, claim := "old" }

def zAwait : Effect := { (default : Effect) with
  id := 101, kind := EffectAwaitAgent,
  owe := { (default : Owe) with claim := "r", task := "z", place := 1, role := "retro", phase := Retro } }
def zStartOpen : Effect :=
  { (default : Effect) with id := 102, kind := EffectOpen, «open» := (expects retroState zAwait).getD default }

def holdsStale : StepFn :=
  plant retroState staleAwait (retroState.owed.filter (· != zRetroOwed)) [zRetroMoot, zAwait, zStartOpen]

/-- The control: the copy answers the stale `AwaitAgent` with nothing and keeps `z`'s retro run owed; its guard fails
on the claim alone (task found, running at the place, role and phase match); the plant withdraws the run beside a
forged held start. -/
theorem holdsStale_withdraws :
    step retroState staleAwait = (retroState, []) ∧ zRetroOwed ∈ retroState.owed ∧
    zRetroOwed ∉ (holdsStale retroState staleAwait).1.owed ∧
    (holdsStale retroState staleAwait).2 = [zRetroMoot, zAwait, zStartOpen] ∧
    (stepAt zRetroTask 1).1.role = staleAwait.agentStart.role ∧
    (stepAt zRetroTask 1).1.phase = staleAwait.agentStart.phase ∧
    claimOf retroState zRetroTask 1 ≠ staleAwait.agentStart.claim := by
  refine ⟨by decide +kernel, by decide +kernel, ?_, ?_, by decide +kernel, by decide +kernel, by decide +kernel⟩
  · unfold holdsStale; rw [planted]; decide +kernel
  · unfold holdsStale; rw [planted]; decide +kernel

/-- `staleAwait` enters `z` at place 1 at no step: the guard fails on the claim. -/
theorem not_entered : ¬ C5Frames.EnteredByEvent retroState staleAwait "z" 1 := by
  rintro (⟨hk, -⟩ | ⟨hk, -⟩ | ⟨hk, -⟩ | ⟨-, ⟨-, -, t, ht, hid, -, -, -, -, -, hcl⟩⟩ | ⟨hk, -⟩ | ⟨hk, -⟩ | ⟨hk, -⟩ |
    ⟨hk, -⟩)
  · exact absurd hk (by decide)
  · exact absurd hk (by decide)
  · rcases hk with hk | ⟨hk, -⟩ <;> exact absurd hk (by decide)
  · exact (by decide +kernel : ∀ t ∈ retroState.tasks, t.id = "z" → claimOf retroState t 1 ≠ "old") t ht hid hcl
  · exact absurd hk (by decide)
  · exact absurd hk (by decide)
  · exact absurd hk (by decide)
  · exact absurd hk (by decide)

/-- Nor at the place after the retro run's: no attestation wait answers for the moot. -/
theorem not_entered_after : ¬ C5Frames.EnteredByEvent retroState staleAwait zRetroOwed.task (zRetroOwed.place + 1) := by
  rintro (⟨hk, -⟩ | ⟨hk, -⟩ | ⟨hk, -⟩ | ⟨-, ⟨-, hp, -⟩⟩ | ⟨hk, -⟩ | ⟨hk, -⟩ | ⟨hk, -⟩ | ⟨hk, -⟩)
  · exact absurd hk (by decide)
  · exact absurd hk (by decide)
  · rcases hk with hk | ⟨hk, -⟩ <;> exact absurd hk (by decide)
  · exact absurd hp (by decide +kernel)
  · exact absurd hk (by decide)
  · exact absurd hk (by decide)
  · exact absurd hk (by decide)
  · exact absurd hk (by decide)

theorem refutes : ¬ MootOnlyAtWithdrawal holdsStale := by
  intro h
  have hf : zRetroMoot ∈ (holdsStale retroState staleAwait).2 := by rw [holdsStale_withdraws.2.2.2.1]; decide
  obtain ⟨-, ⟨o, ho, hm, hc⟩ | ⟨hs, -⟩⟩ := h retroState staleAwait _ hf (by decide)
  · have hep : o.effect = 9 := (congrArg Core.Moot.episode hm).symm
    rw [holdsStale_withdraws.2.2.2.1] at ho hc
    have hoz : o = zRetroOwed := by
      rcases ho with ho | ⟨g, hg, hk, -⟩
      · exact (by decide +kernel : ∀ x ∈ retroState.owed, x.effect = 9 → x = zRetroOwed) o ho hep
      · exact absurd hk ((by decide : ∀ g ∈ [zRetroMoot, zAwait, zStartOpen],
          ¬ (g.kind = EffectOweTask ∨ g.kind = EffectOweEntry)) g hg)
    subst hoz
    rcases hc with ⟨-, he⟩ | ⟨he, -⟩ | ⟨he, -⟩
    · rcases he with ⟨g, -, ⟨-, -, -, -, hent, -⟩ | ⟨-, -, ⟨⟨hk, -⟩ | hk | hk, -⟩⟩⟩ |
        ⟨⟨⟨g, hg, hk, -⟩, -⟩, -⟩ | ⟨⟨t, ht, -, hb, -⟩, -⟩ | ⟨hen, -⟩
      · exact not_entered (C5Frames.entered_of_no_joins (by decide +kernel)
          (hent (by unfold C5Frames.DistinctTasks; decide +kernel)))
      · exact absurd hk (by decide)
      · exact absurd hk (by decide)
      · exact absurd hk (by decide)
      · exact absurd hk ((by decide : ∀ g ∈ [zRetroMoot, zAwait, zStartOpen], g.kind ≠ EffectTakeMerge) g hg)
      · exact (by decide +kernel : ∀ t ∈ retroState.tasks, t.pullState ≠ PullRequestMerged) t ht hb
      · exact not_entered_after (C5Frames.entered_of_no_joins (by decide +kernel)
          (hen (by unfold C5Frames.DistinctTasks; decide +kernel)))
    · exact absurd he (by decide)
    · exact absurd he (by decide)
  · exact absurd hs (by decide)

/--
info: 'AccWf.AwaitForgedStart.holdsStale_withdraws' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms holdsStale_withdraws
/-- info: 'AccWf.AwaitForgedStart.not_entered' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms not_entered
/--
info: 'AccWf.AwaitForgedStart.not_entered_after' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms not_entered_after
/-- info: 'AccWf.AwaitForgedStart.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes

end AccWf.AwaitForgedStart

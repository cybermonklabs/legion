import Cores.Workflow.VerifyingDoneInputs
import Cores.Workflow.Witnesses.VerifyingWait

/-!
# VerifyingWaitFacts: G1SE's two verifying facts under (B')

The two facts `VerifyingDoneInputs.lean` restates to the Go line shape, each a whole fact (`FactActs`), read under
LEGION's (B') (Envoy 2026-12-20 00:57:40Z): the guard records the reason of a passed task it holds, and every open task
of the fact's result has a next move.

- `fact_finish_unread` (`cx6`, no acts, the close's settle at 400): the close finishes `x`, and `t`, a passed attester
  with no run, is held: it waits for `m`'s verifying (`unread_fact_waits`). Every open task of the result has a next
  move (`unread_fact_progressing`); with the reason unrecorded `t` has none (`unread_fact_unrecorded_stalls`); when the
  verifying ends the next settle rejoins `t` (`unread_fact_ends`).
- `fact_pull_then_merge` (`cx5`, `x`'s own pull request event, then a person's merge of `m`'s, then the close at 500):
  the task the guard holds is `k`, a done attester whose rerun is skipped. `k` is finished and records no wait; every
  task of the result is finished, so the result is progressing (`pull_fact_progressing`); when the verifying ends the
  next settle reruns `k` (`pull_fact_ends`).
-/

namespace Workflow.Witnesses.VerifyingWaitFacts

open Workflow Workflow.Progress Workflow.VerifyingStill Workflow.VerifyingDoneInputs
open Workflow.Witnesses

set_option maxRecDepth 8192
set_option maxHeartbeats 4000000

/-! ## `fact_finish_unread` -/

theorem unread_fact_waits :
    (fact6.tasks.getD 1 default).state = TaskPassed ∧ (fact6.tasks.getD 1 default).wait = WaitVerifying ∧
      (fact6.tasks.getD 2 default).state = TaskVerifying ∧ OpenTask fact6 (fact6.tasks.getD 1 default) ∧
      (∀ u ∈ fact6.tasks, Finished u = false → u = fact6.tasks.getD 1 default) ∧ fact6.outOfWorkflow = false :=
  ⟨by decide +kernel, by decide +kernel, by decide +kernel, ⟨by decide +kernel, by decide +kernel⟩, by decide +kernel,
    by decide +kernel⟩

/-- Every open task of the fact's result has a next move: the one open task, `t`, waits for `m`'s verifying. -/
theorem unread_fact_progressing (reaches : Notice → Prop) : Progressing reaches fact6 := by
  obtain ⟨-, hw, hv, ho, hone, -⟩ := unread_fact_waits
  intro _ u hu
  rw [hone u hu.1 hu.2]
  exact NextMove.waitsVerifying (v := fact6.tasks.getD 2 default) ho.1 (Or.inl hw) (by decide +kernel) hv

/-- The planted fault: the same result with `t`'s reason unrecorded, as the copy left it before (B'), has no next move
for `t`. -/
theorem unread_fact_unrecorded_stalls (reaches : Notice → Prop) :
    ¬ NextMove reaches (VerifyingWait.unrecorded fact6 1) ((VerifyingWait.unrecorded fact6 1).tasks.getD 1 default) :=
  not_nextMove (by decide +kernel) (by decide +kernel) (by decide +kernel) (by decide +kernel) (by decide +kernel)
    (by decide +kernel)

theorem unread_fact_ends :
    ((step (VerifyingWait.ended fact6 2) settleEv).1.tasks.getD 1 default).state = TaskRunning ∧
      ((step (VerifyingWait.ended fact6 2) settleEv).1.tasks.getD 1 default).wait = WaitJoin := by
  refine ⟨?_, ?_⟩ <;> decide +kernel

/-! ## `fact_pull_then_merge` -/

/-- `k`, the done attester whose rerun the guard skips, records no wait; every task of the result is finished. -/
theorem pull_fact_finished :
    (fact5.tasks.getD 1 default).state = TaskDone ∧ (fact5.tasks.getD 1 default).wait = "" ∧
      (fact5.tasks.getD 2 default).state = TaskVerifying ∧ (∀ u ∈ fact5.tasks, Finished u = true) := by
  refine ⟨?_, ?_, ?_, ?_⟩ <;> decide +kernel

theorem pull_fact_progressing (reaches : Notice → Prop) : Progressing reaches fact5 := by
  intro _ u hu
  exact absurd (pull_fact_finished.2.2.2 u hu.1) (by rw [hu.2]; decide)

theorem pull_fact_ends :
    ((step (VerifyingWait.ended fact5 2) settleEv).1.tasks.getD 1 default).state = TaskRunning ∧
      ((step (VerifyingWait.ended fact5 2) settleEv).1.tasks.getD 1 default).wait = WaitJoin := by
  refine ⟨?_, ?_⟩ <;> decide +kernel

/--
info: 'Workflow.Witnesses.VerifyingWaitFacts.unread_fact_progressing' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms unread_fact_progressing
/--
info: 'Workflow.Witnesses.VerifyingWaitFacts.pull_fact_progressing' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms pull_fact_progressing

end Workflow.Witnesses.VerifyingWaitFacts

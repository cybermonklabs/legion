import Cores.Acceptance.Settle.Common
import Cores.Acceptance.Workflow.SettleForgedCauses

/-!
# Acceptance: a `Settle` that runs no attestation settle fails `settle_passes`

At `e6eeae09` `AttestationsSettled st A` held for `A = st` for every stepping, so `skipAttest`, a `Settle` that runs no
attestation settle at all, satisfied the shape `settle_passes` states for `settle`. `AttestationsSettled` now carries
the chain of the pass's steps (`SettleAttest.SettleChain`), which is the copy's settle (`chain_is_the_copy`). On the
attesting `soloCase` its one task waits for attestation at its last place, its row completed, so the rule moves it
past its last place and it waits for nothing; the later passes keep its wait. `skipAttest` leaves it waiting
(`skip_differs`, the control), so `skip_fails_settle_passes` states that it fails the statement. `soloCase` holds no
run of the task, so once it passed the settle's last pass returns it to its implementation step, as a passed task no
run of which stands in the current generation (LEGION's decision of 2026-12-17 06:33Z).
-/

namespace AccWf.SettleSkipsAttest

open Workflow SettleKeeps SettlePasses Workflow.Acceptance.Settle

/-- `settle` with only the attestation and sign-off rounds skipped. -/
def skipAttest (s : State) (at_ : Core.Time) : State × List Effect := settleWith id s at_

/-- On the attesting `soloCase` (one task waiting for its attestation, its row completed), the copy's `settle` moves
the task on (its `end_step`), and, as no run of it stands, returns it to its implementation step, running, its count of
returns raised, waiting for nothing (LEGION's decision of 2026-12-17 06:33Z); `skipAttest` leaves it waiting and emits
nothing. -/
theorem skip_differs :
    SettleFrame.soloCase.s.attests = true ∧
    ((settle SettleFrame.soloCase.s 300).1.tasks.getD 0 default).state = TaskRunning ∧
    ((settle SettleFrame.soloCase.s 300).1.tasks.getD 0 default).pass = 1 ∧
    ((settle SettleFrame.soloCase.s 300).1.tasks.getD 0 default).wait = "" ∧
    (settle SettleFrame.soloCase.s 300).2.any (fun f => f.kind == EffectEndStep) = true ∧
    ((skipAttest SettleFrame.soloCase.s 300).1.tasks.getD 0 default).wait = WaitAttestation ∧
    (skipAttest SettleFrame.soloCase.s 300).2 = [] := by
  decide +kernel

theorem joinedTask_wait (t : Task) : (joinedTask t).wait = t.wait := by
  unfold joinedTask
  split <;> rfl

/-- `settle_passes`' statement, with `skipAttest` for `settle`, fails on `soloCase`. -/
theorem skip_fails_settle_passes : ¬ SettlePassesFor skipAttest := by
  intro h
  have hAt : SettlePassesAt (fun s e => skipAttest s e.«at») := fun s e _ hN => h s e.«at» hN
  have he := AccWf.SettleForgedCauses.settle_fixed hAt SettleFrame.soloCase.s (NewSettle 300) rfl (by decide)
  have hw := congrArg (fun out : State × List Effect => (out.1.tasks.getD 0 default).wait) he
  rw [step_settle_at] at hw
  have hSkip := skip_differs.2.2.2.2.2.1
  have hReal := skip_differs.2.2.2.1
  change ((skipAttest SettleFrame.soloCase.s 300).1.tasks.getD 0 default).wait =
    ((settle SettleFrame.soloCase.s 300).1.tasks.getD 0 default).wait at hw
  rw [hSkip, hReal] at hw
  exact absurd hw (by decide)

/--
info: 'AccWf.SettleSkipsAttest.skip_fails_settle_passes' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms skip_fails_settle_passes

end AccWf.SettleSkipsAttest

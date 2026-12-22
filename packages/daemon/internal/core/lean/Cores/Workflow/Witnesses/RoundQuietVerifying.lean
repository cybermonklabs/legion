import Cores.Workflow.SettleRepeat

/-!
# A round the two-part stop test calls quiet, which still moves a task (INFRA-3570 S6 on INFRA-6532 S4)

The settle of the attestations repeats its round (`attestRound`: the owner's sign-off pass, then the pass of the
attestation settle) until a round is quiet (`settleRounds`). Before S6's verifying guard, a round was quiet where it
emitted no effect and made no task done (`RoundQuietTwo`, the old `SettleRepeat.RoundQuiet`). With the guard, the pass
holds a task it would rejoin while another task verifies (`rejoinAttester`, `waitVerifying`): it writes only that
task's wait, `WaitVerifying`, and emits nothing. So `SettleRepeat.RoundQuiet` takes a third conjunct, the count of tasks
waiting for a verifying (`verifyingWaits`) left as it was, and Go's loop in `settleAttestations` tests the same.

`w`, decided by the kernel: task `x` implements nothing, waits for its attestation at its review, whose row failed,
so the pass would rejoin it; task `other` verifies, so the pass holds `x` instead. The round from `w` emits no effect
and makes no task done (`roundQuietTwo_holds`), yet it moves `x` to `WaitVerifying` (`round_moves`, `waits_rise`): a
settle stopping on the two-part test stops where the round still moves a task. The three-part test refuses to call
that round quiet (`roundQuiet_rejects`).
-/

namespace Workflow.Witnesses.RoundQuietVerifying

open SettleRepeat

/-- **The planted stop test**, `SettleRepeat.RoundQuiet` before the fold: the round from `x` emitted no effect and made
no task done. -/
def RoundQuietTwo (x : Stepping) : Prop :=
  (attestRound x).effects.length = x.effects.length ∧ doneTasks (attestRound x).s.tasks = doneTasks x.s.tasks

instance (x : Stepping) : Decidable (RoundQuietTwo x) := by unfold RoundQuietTwo; infer_instance

/-- The one step of `x`: a review, which attests and implements nothing. -/
def review : LineStep := { (default : LineStep) with phase := Reviewing, role := Reviewer, attests := true }

/-- An attesting plan: `x` runs at its review, waiting for its attestation, its reviewer's row completed and failed;
`other` verifies. -/
def w : Stepping :=
  { s := { (default : State) with
      attests := true,
      tasks := [
        { (default : Task) with id := "x", line := [review], «at» := 1, state := TaskRunning, wait := WaitAttestation },
        { (default : Task) with id := "other", state := TaskVerifying }],
      rows := [
        { (default : Row) with task := "x", place := 1, role := Reviewer, completed := 1, verdict := VerdictFail }] },
    effects := [], «at» := 0 }

/-- The two-part stop test calls the round from `w` quiet: it emits no effect and makes no task done. -/
theorem roundQuietTwo_holds : RoundQuietTwo w := by decide +kernel

/-- The round from `w` holds `x` for the verifying of `other`: `x` waits for that verifying, and the count of tasks
waiting for a verifying rises from 0 to 1. -/
theorem waits_rise :
    ((attestRound w).s.tasks.getD 0 default).wait = WaitVerifying ∧
      verifyingWaits w.s.tasks = 0 ∧ verifyingWaits (attestRound w).s.tasks = 1 := by
  decide +kernel

/-- The round from `w` moves a task: `w` is no fixpoint of the round, where the two-part test calls it quiet. -/
theorem round_moves : attestRound w ≠ w := fun h =>
  absurd (congrArg (fun st : Stepping => st.s.tasks) h) (by decide +kernel)

/-- **The fold's stop test refuses it**: the round from `w` changes the count of tasks waiting for a verifying, so
`SettleRepeat.RoundQuiet` does not hold. -/
theorem roundQuiet_rejects : ¬ RoundQuiet w := by decide +kernel

end Workflow.Witnesses.RoundQuietVerifying

/--
info: 'Workflow.Witnesses.RoundQuietVerifying.roundQuietTwo_holds' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms Workflow.Witnesses.RoundQuietVerifying.roundQuietTwo_holds
/--
info: 'Workflow.Witnesses.RoundQuietVerifying.waits_rise' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms Workflow.Witnesses.RoundQuietVerifying.waits_rise
/--
info: 'Workflow.Witnesses.RoundQuietVerifying.round_moves' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms Workflow.Witnesses.RoundQuietVerifying.round_moves
/--
info: 'Workflow.Witnesses.RoundQuietVerifying.roundQuiet_rejects' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms Workflow.Witnesses.RoundQuietVerifying.roundQuiet_rejects

import Cores.ProgressLine.Workflow.ProofsSettle
import Cores.ProgressLine.Workflow.Rows.EnterFields

namespace ProgressLine
open _root_.Workflow

/-!
# A task the settle leaves waiting for its attestation is one it found so (INFRA-6532)

The settle of the attestations repeats its pass until a pass changes nothing (LEGION, 2026-12-18 01:41Z). A later pass
moves on only a task that runs and waits for its attestation where it stands, and every such task is one the settle's
input held so, unchanged (`waits_settle`): a pass leaves each task as it was, made done from passed, rejoined (waiting
for its join), moved on (passed, done, or at its next place waiting for nothing or for its agent, `enter_wait`), or
held at the merge's gate, unchanged (`passAttested_held_task`). So what holds of each task the input's settle can move
on, such as the event's entry of the place after it (`C5.SettleOK`), holds of each task any pass moves on.
-/

namespace Workflow

namespace SettleWaits

open SettleFrame

set_option linter.unusedSimpArgs false

/-- `x` leaves each task it holds running and waiting for its attestation as `st0` holds it. -/
def Waits (st0 x : Stepping) : Prop :=
  ∀ j, (x.s.tasks.getD j default).state = TaskRunning → (x.s.tasks.getD j default).wait = WaitAttestation →
    x.s.tasks.getD j default = st0.s.tasks.getD j default

theorem Waits.refl (a : Stepping) : Waits a a := by sorry

theorem Waits.trans {a b c : Stepping} (h1 : Waits a b) (h2 : Waits b c) : Waits a c := by sorry

/-- A task made done from passed runs no more. -/
theorem DoneOrSame.running {x y : Task} (h : DoneOrSame x y) (hs : y.state = TaskRunning) : y = x := by sorry

theorem Waits.frame {a b c : Stepping} {j : Nat} (h1 : Waits a b) (h2 : Frame j b c)
    (hj : (c.s.tasks.getD j default).state = TaskRunning → (c.s.tasks.getD j default).wait = WaitAttestation →
      c.s.tasks.getD j default = b.s.tasks.getD j default) : Waits a c := by sorry

theorem Waits.whole {a b c : Stepping} (h1 : Waits a b) (h2 : Whole b c) : Waits a c := by sorry

/-! ## An entry leaves the entered task's wait, or makes it wait for its agent -/

theorem putTask_getD {l : List Task} {k : Nat} {u : Task} (h : k < l.length) : (putTask l k u).getD k default = u := by sorry

theorem holdsStart_wait (st : Stepping) (t : Task) (mb : Bool) (c : Handoff) (ended : Notice) (k : Nat)
    (hkk : (taskIndex st.s.tasks t.id).1 = k) (hkl : k < st.s.tasks.length) (hget : st.s.tasks.getD k default = t) :
    ((holdsStart st t mb c ended).2.s.tasks.getD k default).wait = t.wait := by sorry

/-- `enterReady` leaves the task it enters, at its index, waiting as it did. -/
theorem enterReady_wait (st : Stepping) (t : Task) (step : LineStep) (claim : String) (mb : Bool) (c : Handoff)
    (reason : String) (ended : Notice) (fromAgent : Bool) (failed : FailedInput) (k : Nat)
    (hkk : (taskIndex st.s.tasks t.id).1 = k) (hkl : k < st.s.tasks.length) (hget : st.s.tasks.getD k default = t) :
    ((enterReady st t step claim mb c reason ended fromAgent failed).s.tasks.getD k default).wait = t.wait := by sorry

/-- `enter` leaves the task it enters, at its index, waiting as it did, or for its agent. -/
theorem enter_wait (st : Stepping) (t : Task) (mb : Bool) (c : Handoff) (reason : String) (ended : Notice) (k : Nat)
    (hkk : (taskIndex st.s.tasks t.id).1 = k) (hkl : k < st.s.tasks.length) (hget : st.s.tasks.getD k default = t) :
    ((enter st t mb c reason ended).s.tasks.getD k default).wait = t.wait ∨
      ((enter st t mb c reason ended).s.tasks.getD k default).wait = WaitAgent := by sorry

/-! ## A pass's moves -/

/-- The pass recorded of a task that already waits for its attestation is that task, its wait changed. -/
theorem passRecorded_waits (st : Stepping) (j : Nat) (hw : (st.s.tasks.getD j default).wait = WaitAttestation) :
    passRecorded st j = (st.s.tasks.getD j default, true) := by sorry

/-- A move held at the merge's gate leaves the task, which waited for its attestation and had not passed, as it was. -/
theorem passAttested_held_task (st : Stepping) (j : Nat) (hj : j < st.s.tasks.length)
    (hw : (st.s.tasks.getD j default).wait = WaitAttestation) (hs : (st.s.tasks.getD j default).state ≠ TaskPassed)
    (h : (passAttested st j).1 = true) : (passAttested st j).2.s.tasks.getD j default = st.s.tasks.getD j default := by sorry

/-- A move the merge's gate lets through leaves the task, which waited for its attestation, waiting for nothing. -/
theorem passAttested_through_wait (st : Stepping) (j : Nat) (hj : j < st.s.tasks.length)
    (hw : (st.s.tasks.getD j default).wait = WaitAttestation) (h : (passAttested st j).1 = false) :
    ((passAttested st j).2.s.tasks.getD j default).wait = "" := by sorry

/-- A move on leaves the task it moves waiting for its attestation only where the gate held it, as it was. -/
theorem moveOn_waits (x : Stepping) (j : Nat) (c : Handoff) (n : Notice) (w : StepRecord)
    (hj : j < x.s.tasks.length) (hN : (x.s.tasks.map (·.id)).Nodup)
    (hw : (x.s.tasks.getD j default).wait = WaitAttestation) (hs : (x.s.tasks.getD j default).state ≠ TaskPassed) :
    (((moveOn x j c n w).s.tasks.getD j default).state = TaskRunning →
      ((moveOn x j c n w).s.tasks.getD j default).wait = WaitAttestation →
      (moveOn x j c n w).s.tasks.getD j default = x.s.tasks.getD j default) := by sorry

/-- A rejoin leaves the task at its index as it was, or waiting for its join. -/
theorem rejoin_task (st : Stepping) (j : Nat) (hj : j < st.s.tasks.length) :
    (rejoinAttester st j).s.tasks.getD j default = st.s.tasks.getD j default ∨
      ((rejoinAttester st j).s.tasks.getD j default).wait = WaitJoin := by sorry

/-- A review entered again leaves the task at its index waiting for nothing or for its agent, not for its
attestation. -/
theorem reenter_wait (x : Stepping) (n : Nat) (hn : n < x.s.tasks.length) (hN : (x.s.tasks.map (·.id)).Nodup)
    (hp : (stepAt (x.s.tasks.getD n default) (x.s.tasks.getD n default).«at»).1.phase = Reviewing) :
    ((reenterReview x n).s.tasks.getD n default).wait ≠ WaitAttestation := by sorry

/-- One pass of the settle leaves each task it holds running and waiting for its attestation as it found it. -/
theorem waits_pass (st : Stepping) (hN : (st.s.tasks.map (·.id)).Nodup) : Waits st (settlePass st) := by sorry

/-- A rejoin leaves each task running and waiting for its attestation as it found it. -/
theorem waits_rejoin (x : Stepping) (n : Nat) : Waits x (rejoinAttester x n) := by sorry

/-- The rerun of the done attesters leaves each task running and waiting for its attestation as it found it. -/
theorem waits_rerun (st : Stepping) : Waits st (rerunDone st) := by sorry

/-- One pass of the settle, the rerun then `settlePass`, leaves each task running and waiting for its attestation as
it found it. -/
theorem waits_passDone (st : Stepping) (hN : (st.s.tasks.map (·.id)).Nodup) : Waits st (settlePassDone st) := by sorry

/-- The settle, its pass repeated until a pass changes nothing, leaves each task it holds running and waiting for its
attestation as its input held it. -/
theorem waits_settle (st : Stepping) (hN : (st.s.tasks.map (·.id)).Nodup) : Waits st (settleAttestations st) := by sorry

/-! ## A task that waits for its join stays so -/

/-- `x` keeps each task `st0` holds running and waiting for its join. -/
def Joins (st0 x : Stepping) : Prop :=
  ∀ j, (st0.s.tasks.getD j default).state = TaskRunning → (st0.s.tasks.getD j default).wait = WaitJoin →
    x.s.tasks.getD j default = st0.s.tasks.getD j default

theorem Joins.refl (a : Stepping) : Joins a a := by sorry

theorem Joins.trans {a b c : Stepping} (h1 : Joins a b) (h2 : Joins b c) : Joins a c := by sorry

theorem Joins.frame {a b c : Stepping} {j : Nat} (h1 : Joins a b) (h2 : Frame j b c)
    (hj : (a.s.tasks.getD j default).state = TaskRunning → (a.s.tasks.getD j default).wait = WaitJoin →
      c.s.tasks.getD j default = b.s.tasks.getD j default) : Joins a c := by sorry

/-- The finish keeps `Inv` at its start and each task that runs and waits for its join: it makes done only passed tasks. -/
theorem joins_finish (st : Stepping) :
    Inv st (finishAttested st).s.tasks 0 (finishAttested st) ∧ Joins st (finishAttested st) := by sorry

/-- **One pass of the settle keeps each task that runs and waits for its join**: the finish makes done only passed
tasks, the rejoins take only passed, idle or waiting-for-attestation tasks, and the moves and the reviews entered again
only tasks waiting for their attestation. -/
theorem joins_pass (st : Stepping) (hN : (st.s.tasks.map (·.id)).Nodup) : Joins st (settlePass st) := by sorry

end SettleWaits

end Workflow

end ProgressLine

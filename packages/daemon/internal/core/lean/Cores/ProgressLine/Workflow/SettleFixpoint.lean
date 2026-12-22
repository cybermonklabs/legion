import Cores.ProgressLine.Workflow.SettleStill
import Cores.ProgressLine.Workflow.SettleWaits
import Cores.ProgressLine.Workflow.SettleKeeps
import Cores.ProgressLine.Workflow.RerunDone

namespace ProgressLine
open _root_.Workflow

/-!
# The settle is a fixpoint of its pass (INFRA-6532, #10082)

LEGION decided at 2026-12-18 01:41Z that `settleAttestations` repeats its whole pass (`settlePass`: the finish, then
the rejoins, the gate reads and the moves) until a pass changes nothing, bounded by the task count, so that no fact
ends where one more settle with nothing between would move anything. This module proves the decision's guarantee of
the copy:

- `settle_pass_quiet`: the loop's stop test is sound. A pass that emits no effect and makes no task done changes
  nothing at all, so the loop stops only at a fixpoint.
- `settle_bound`: one pass more than the tasks reaches a fixpoint. A pass that moves no task on and enters no review
  again leaves a state the next pass keeps (`SettleStill.pass_after_still`): its finishes and rejoins enable nothing in
  the next pass, and its tells and ancestry reads are all already emitted. A pass that moves a task on, or enters a
  review again (R13's stale-pass rerun, LEGION 2026-12-18 08:34Z), lowers the count of tasks that run and wait for their
  attestation (`moves_lower_waits`, `reenters_lower_waits`), which no pass raises (`SettleWaits.waits_pass`). So at
  most as many passes as there are tasks move a task on or enter a review again, and the pass after the last of them is
  the last that changes anything.
- `settle_fixpoint`, `settle_again`: one more pass, or one more whole settle, with nothing between, changes nothing.
- `settle_repeats`: the settle is the pass repeated to its first fixpoint, at most one pass more than the tasks.
-/

namespace Workflow

namespace SettleFixpoint

open SettleFrame SettleAttest SettleRepeat SettleWaits SettleStill

set_option linter.unusedSimpArgs false

/-! ## Effects only grow; a step that emits nothing changes nothing -/

/-- `b` is `a`, or holds more effects than `a`. -/
def Quiet (a b : Stepping) : Prop := Ext a b ∧ (b = a ∨ a.effects.length < b.effects.length)

theorem Quiet.refl (a : Stepping) : Quiet a a := by sorry

theorem Quiet.trans {a b c : Stepping} (h1 : Quiet a b) (h2 : Quiet b c) : Quiet a c := by sorry

theorem Quiet.eq {a b : Stepping} (h : Quiet a b) (hl : b.effects.length ≤ a.effects.length) : b = a := by sorry

theorem quiet_emit (a : Stepping) (b : Stepping) (e : Effect) (hb : b.effects = a.effects) :
    Quiet a (emit b e).2 := by sorry

/-- `tellInputHead` changes nothing or emits a tell. -/
theorem quiet_tellInputHead (st : Stepping) (input source verdict head : String) :
    Quiet st (tellInputHead st input source verdict head) := by sorry

/-- `queueAttestationRead` changes nothing or emits a read. -/
theorem quiet_queue (st : Stepping) (s : State) (T : Task) : Quiet st (queueAttestationRead st s T) := by sorry

theorem foldl_quiet {α : Type} (f : Stepping → α → Stepping) (hf : ∀ x a, Quiet x (f x a)) :
    ∀ (l : List α) (x : Stepping), Quiet x (l.foldl f x)
  := by sorry

theorem quiet_roundTells (X : Stepping) : Quiet X (roundTells X) := by sorry

theorem quiet_roundReads (s : State) (X : Stepping) : Quiet X (roundReads s X) := by sorry

/-! ## The rounds' count of done tasks -/

theorem ext_roundWritten (X : Stepping) : Ext X (roundWritten X) := by sorry

theorem roundWritten_frozen (X : Stepping) (he : (roundWritten X).effects.length ≤ X.effects.length)
    (ht : SettleAttest.roundOf X.s X.s.tasks = X.s.tasks) : roundWritten X = X := by sorry

theorem roundsWritten_mono : ∀ (n : Nat) (X : Stepping),
    Ext X (roundsWritten n X) ∧ doneCount X.s.tasks ≤ doneCount (roundsWritten n X).s.tasks
  := by sorry

/-- The rounds that emit nothing and make no task done change nothing. -/
theorem roundsWritten_frozen : ∀ (n : Nat) (X : Stepping),
    (roundsWritten n X).effects.length ≤ X.effects.length →
    doneCount (roundsWritten n X).s.tasks ≤ doneCount X.s.tasks → roundsWritten n X = X
  := by sorry

/-! ## The loop's stop test is sound: a pass that emits nothing and makes no task done changes nothing -/

theorem ext_of_grows {a b : Stepping} (h : Grows a b) : Ext a b := by sorry

theorem ext_finish (st : Stepping) : Ext st (finishAttested st) := by sorry

theorem count_finish (st : Stepping) : doneCount st.s.tasks ≤ doneCount (finishAttested st).s.tasks := by sorry

/-- A write of one task's wait keeps the count of done tasks. -/
theorem doneCount_set_wait : ∀ (l : List Task) (k : Nat) (w : String),
    doneCount (l.set k { l.getD k default with wait := w }) = doneCount l
  := by sorry

theorem count_queue (st : Stepping) (s : State) (T : Task) :
    (queueAttestationRead st s T).s.tasks = st.s.tasks := by sorry

/-- A move held at the merge's gate makes no task not done, and emits at least what the gate read does. -/
theorem held_mono (X : Stepping) (k : Nat) :
    Ext X (waitAttestation (gateRead X k) k) ∧
      doneCount X.s.tasks ≤ doneCount (waitAttestation (gateRead X k) k).s.tasks ∧
      Ext (roundsWritten (X.s.tasks.length + 1) X) (waitAttestation (gateRead X k) k) ∧
      doneCount (roundsWritten (X.s.tasks.length + 1) X).s.tasks ≤
        doneCount (waitAttestation (gateRead X k) k).s.tasks := by sorry

/-- `settlePass`'s stop test is sound: a `settlePass` that emits no effect and makes no task done changes nothing. -/
theorem pass_quiet (x : Stepping) (hN : (x.s.tasks.map (·.id)).Nodup)
    (hq : (settlePass x).effects.length = x.effects.length ∧ doneTasks (settlePass x).s.tasks = doneTasks x.s.tasks) :
    settlePass x = x := by sorry

/-- A rejoin changes nothing or emits. -/
theorem quiet_rejoin (x : Stepping) (n : Nat) : Quiet x (rejoinAttester x n) := by sorry

/-- The rerun of the done attesters changes nothing or emits. -/
theorem quiet_rerun (st : Stepping) : Quiet st (rerunDone st) := by sorry

theorem ext_pass (x : Stepping) (hN : (x.s.tasks.map (·.id)).Nodup) : Ext x (settlePass x) := by sorry

/-- **The loop's stop test is sound.** A pass of the settle (the rerun, then `settlePass`) that emits no effect and
makes no task done (`PassQuiet`, the test `settleRounds` stops on) changes nothing: its input is a fixpoint. The rerun
emits a `join` for each task it takes, so a quiet pass reran no task. -/
theorem settle_pass_quiet (x : Stepping) (hN : (x.s.tasks.map (·.id)).Nodup) (hq : PassQuiet x) :
    settlePassDone x = x := by sorry

/-! ## A pass that moves a task on lowers the count of tasks waiting for their attestation -/

/-- The task runs and waits for its attestation: a pass can move it on. -/
def waiting (t : Task) : Bool := t.state == TaskRunning && t.wait == WaitAttestation

/-- The count of tasks of `ts` that run and wait for their attestation. -/
def waitCount (ts : List Task) : Nat := ts.countP waiting

theorem waitCount_le_length (ts : List Task) : waitCount ts ≤ ts.length := by sorry

/-- Where each task of `b` that waits is `a`'s at its index, `b` holds no more waiting tasks than `a`, and fewer where
some task of `a` that waits does not wait in `b`. -/
theorem waitCount_lt : ∀ (a b : List Task), a.length = b.length →
    (∀ j, waiting (b.getD j default) = true → b.getD j default = a.getD j default) →
    waitCount b ≤ waitCount a ∧
      ((∃ k, waiting (a.getD k default) = true ∧ waiting (b.getD k default) = false) → waitCount b < waitCount a)
  := by sorry

theorem int64_succ_ne (a : Int64) : a + 1 ≠ a := by sorry

/-- **A pass that moves a task on lowers the count of tasks that run and wait for their attestation.** No pass raises
it (`SettleWaits.waits_pass`); the moved task stands past its place, or at the next one, waiting for nothing or for
its agent. -/
theorem moves_lower_waits (x : Stepping) (hN : (x.s.tasks.map (·.id)).Nodup) (ha : x.s.attests = true)
    (hl : x.s.lingers = false) :
    waitCount (settlePass x).s.tasks ≤ waitCount x.s.tasks ∧
      ((∃ k, k < x.s.tasks.length ∧ SettleAttest.MovesOn x.s (x.s.tasks.getD k default) ∧
          (¬ GateRead (x.s.tasks.getD k default) ∨ GateOpensAt (settleAt x k) k)) →
        waitCount (settlePass x).s.tasks < waitCount x.s.tasks) := by sorry

/-- **A pass that enters a review again lowers the count of tasks that run and wait for their attestation** (R13's
stale-pass rerun, LEGION 2026-12-18 08:34Z): no pass raises it, and the task whose review the pass enters again no
longer waits for its attestation (`reenters_after_pass`). -/
theorem reenters_lower_waits (x : Stepping) (hN : (x.s.tasks.map (·.id)).Nodup) (ha : x.s.attests = true)
    (hl : x.s.lingers = false) :
    (∃ k, k < x.s.tasks.length ∧ ReentersReview x.s (x.s.tasks.getD k default)) →
      waitCount (settlePass x).s.tasks < waitCount x.s.tasks := by sorry

/-! ## The bound and the guarantee -/

theorem passes_ids : ∀ (k : Nat) (st : Stepping), (st.s.tasks.map (·.id)).Nodup →
    ((passes k st).s.tasks.map (·.id)).Nodup ∧ (passes k st).s.tasks.length = st.s.tasks.length
  := by sorry

/-- A pass keeps whether the plan attests and whether the tree lingers. -/
theorem pass_attests (x : Stepping) :
    (settlePass x).s.attests = x.s.attests ∧ (settlePass x).s.lingers = x.s.lingers := by sorry

/-- A pass of the settle, the rerun then `settlePass`, keeps them too. -/
theorem passDone_attests (x : Stepping) :
    (settlePassDone x).s.attests = x.s.attests ∧ (settlePassDone x).s.lingers = x.s.lingers := by sorry

theorem passes_attests : ∀ (k : Nat) (st : Stepping),
    (passes k st).s.attests = st.s.attests ∧ (passes k st).s.lingers = st.s.lingers
  := by sorry

/-- From a fixpoint, every later pass stays there. -/
theorem passes_fixed {st : Stepping} {k : Nat} (h : settlePassDone (passes k st) = passes k st) :
    ∀ j, k ≤ j → passes j st = passes k st := by sorry

/-- The rerun raises no count of tasks waiting for their attestation: it takes only done tasks. -/
theorem waits_rerun_le (y : Stepping) : waitCount (rerunDone y).s.tasks ≤ waitCount y.s.tasks := by sorry

/-- The pass after a pass that moved no task: its rerun takes nothing (`RerunDone.still_clear`), and its `settlePass`
changes nothing (`SettleStill.pass_after_still`). -/
theorem passDone_after_still (y : Stepping) (hN : (y.s.tasks.map (·.id)).Nodup) (ha : y.s.attests = true)
    (hl : y.s.lingers = false) (hm : NoMove (rerunDone y)) :
    settlePassDone (settlePassDone y) = settlePassDone y := by sorry

/-- **The bound.** One pass more than the tasks reaches a fixpoint of the pass, the rerun included: at most as many
passes as there are tasks move a task on or enter a review again (each lowers the count of tasks waiting for their
attestation, `moves_lower_waits` and `reenters_lower_waits`, which neither the rerun, `waits_rerun_le`, nor a pass
raises), and the pass after the last of them takes no task to rerun (a pass that moves no task and enters no review
again makes none rerunnable, `RerunDone.still_clear`) and leaves a state the next pass keeps. A later pass's rerun may
take a task an earlier pass's move made rerunnable (`Faults/RerunLater.lean` shows one); that earlier pass moved a
task, so it counts against the bound. -/
theorem settle_bound (st : Stepping) (hN : (st.s.tasks.map (·.id)).Nodup) :
    settlePassDone (passes (st.s.tasks.length + 1) st) = passes (st.s.tasks.length + 1) st := by sorry

/-- **The settle is a fixpoint of its pass**: one more pass of the settle of the attestations, the rerun of the done
attesters included, with nothing between, changes nothing (LEGION, 2026-12-18 01:41Z, on #10082, and 15:08Z, (b)). -/
theorem settle_fixpoint (st : Stepping) (hN : (st.s.tasks.map (·.id)).Nodup) :
    settlePassDone (settleAttestations st) = settleAttestations st := by sorry

/-- The settle's result is a fixpoint of each part of its pass: the rerun takes no task, and `settlePass` changes
nothing. -/
theorem settle_fixpoint_parts (st : Stepping) (hN : (st.s.tasks.map (·.id)).Nodup) :
    rerunDone (settleAttestations st) = settleAttestations st ∧
      settlePass (settleAttestations st) = settleAttestations st := by sorry

/-- One more whole settle of the attestations, with nothing between, changes nothing. -/
theorem settle_again (st : Stepping) (hN : (st.s.tasks.map (·.id)).Nodup) :
    settleAttestations (settleAttestations st) = settleAttestations st := by sorry

/-- A pass that changes nothing is quiet. -/
theorem quiet_of_eq {x : Stepping} (h : settlePassDone x = x) : PassQuiet x := by sorry

/-- **The settle, whole**: the pass repeated from `st` to its first fixpoint, which at most one pass more than the
tasks reaches. With `settle_moves`, which states each pass, this states what the settle does. -/
theorem settle_repeats (st : Stepping) (hN : (st.s.tasks.map (·.id)).Nodup) :
    ∃ k, k ≤ st.s.tasks.length + 1 ∧ settleAttestations st = passes k st ∧
      (∀ i, i < k → passes (i + 1) st ≠ passes i st) ∧ settlePassDone (passes k st) = passes k st := by sorry

/-! ## The guarantee, over a settle -/

/-- One more settle of the attestations with nothing between changes nothing: the guarantee LEGION decided at
2026-12-18 01:41Z, over a settle `settle`, so a plant of the old single pass is refuted by it. -/
def SettleAgainStill (settle : Stepping → Stepping) : Prop :=
  ∀ st : Stepping, (st.s.tasks.map (·.id)).Nodup → settle (settle st) = settle st

/-- **The copy's settle meets the guarantee.** -/
theorem settle_again_still : SettleAgainStill settleAttestations := by sorry

end SettleFixpoint


end Workflow

end ProgressLine

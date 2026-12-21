import Cores.ProgressLine.Workflow.OwnHeadRead
import Cores.ProgressLine.Workflow.Rows.Inputs

namespace ProgressLine
open _root_.Workflow

/-!
# A head whose read lacks an input: its task returns, or stands as on main

LEGION's decisions of 2026-12-16 (INFRA-3570), after cybermonklabs/legion#9982: coverage is only what the read of a
task's own current head found, and a head cannot change, so a read that lacks an input says what that head will always
lack. At 22:36Z: a passed task whose own head's read lacks an input is not done; it returns to its last implementation
step by the return of a failed input, so its implementer brings the input in. At 22:53Z: a task that merges and waits
at the merge's gate with such a read has not merged; it returns the same way, and the gate opens only after a read of
its new head finds every input. At 22:42Z: a task whose own pull request merged outside Legion cannot be returned
(its work is on main), so the settle does not return it, and it holds no task that needs it nor the gate: it stands as
on main (`standsOnMain`), the issue reaches verifying, and the checks there raise the defect; the shell refuses such a
read's answer (tested in Go). On 2026-12-17 (the spec's R7 and R24 at v104 and v105): a task that merges and whose own
pull request merged to main stands as merged at its gate (`MergedGate.lean`), and a merge into another issue's branch
is no merge of the task's work, so such a task returns as one whose pull request did not merge. At 06:33Z: a passed
task that cannot be read, because its place has no run in the current generation, returns the same way through the
ordinary start (`unreadable`). At 08:05Z: so does such a task that merges and waits for attestation at the merge's
gate, and such a passed task that implements nothing is rejoined (`rejoinsUnread`, `rejoinAttester`), a second action
of the pass. On 2026-12-18 at 08:34Z (#10082): so is such a task that implements nothing, merges, and waits for
attestation at the merge's gate. `UnreadRules.lean` and `GateUnreadRules.lean` state those cases and that the pass is
otherwise as before.

- `returnLacking_spec`: the settle's last pass (`returnLacking`) returns each task `returnsLacking` names to its last
  implementation step, its count of returns raised, entered with its start owed or held; rejoins each task
  `rejoinsUnread` names (`RejoinedBy`); and leaves every other task as it was. `returnLacking_returns` is the
  statement over a pass (`ReturnsLacking`), which the copy's meets.
- `gate_shut_on_lacking`: the merge's gate never opens on a read that lacks an input for a task whose own pull request
  did not merge to main: where it opens, the task's own head's read found every input (`gate_opens_on_own_head_read`).
  A task that merges and waits there is returned by `returnLacking_spec`; it reaches the gate again only at the head of
  a new pass, whose read is new. A task whose own pull request merged to main stands as merged at its gate (LEGION's
  decision of 2026-12-17 04:13Z, the spec's R7 and R24 at v104 and v105; `MergedGate.lean`).
- `merged_outside_stands`: a passed task whose own pull request merged and whose own head's read lacks an input is not
  returned by the settle, is not made done by its finish, and holds no task (`inputsDone_holds_no_dependent`: every
  task that needs it reads its inputs as if it were done, and the gate's other tasks clause reads it as done).
-/

namespace Workflow

namespace LackingRules

open Rows OwnHeadRead SettleAttest

set_option linter.unusedSimpArgs false

/-! ## A read that found every input lacks none -/

/-- A loop whose every pass from `(none, ())` leaves with `some false` where `bad` names its element, and goes on with
`(none, ())` where it does not, ends with `(none, ())` where no element is bad. -/
theorem forIn_good {α : Type} (l : List α) (f : α → Option Bool × Unit → Id (ForInStep (Option Bool × Unit)))
    (bad : α → Bool)
    (hf : ∀ a ∈ l, f a (none, ()) =
      if bad a = true then pure (ForInStep.done (some false, ())) else pure (ForInStep.yield (none, ())))
    (hg : ∀ a ∈ l, bad a = false) :
    Id.run (forIn l ((none : Option Bool), ()) f) = (none, ()) := by sorry

theorem joinedCurrent_of {tasks : List Task} {t : Task} (hr : (joinInputs tasks t).2 = true)
    (hi : ∀ i ∈ (joinInputs tasks t).1, t.joinedHead = i.head ∨ headOf t.joinedInputs i.key = i.head) :
    joinedCurrent tasks t = true := by sorry

theorem heldAttestationHeads_of {s : State} {t : Task}
    (h : ∀ a ∈ s.evidence, a.task ∈ implementationInputs s.tasks t → a.verdict = VerdictPass →
      reads s.tasks a.attester t.id = false → (taskOf s.tasks a.task).2 = true →
      (taskOf s.tasks a.task).1.passedHead = a.sourceHead →
      t.joinedHead = a.readHead ∨ headOf t.joinedInputs (attestationKey a) = a.readHead) :
    heldAttestationHeads s t = true := by sorry

theorem containsAttestationHeads_of {s : State} {t : Task}
    (h : ∀ a ∈ s.evidence, a.task ∈ implementationInputs s.tasks t → a.verdict = VerdictPass →
      reads s.tasks a.attester t.id = false → (taskOf s.tasks a.task).2 = true →
      (taskOf s.tasks a.task).1.passedHead = a.sourceHead →
      t.joinedHead = a.readHead ∨ headOf t.joinedInputs (attestationKey a) = a.readHead) :
    containsAttestationHeads s t = true := by sorry

/-- A task whose own head's read found every input its attesters need lacks none. -/
theorem readFound_not_lacking {s : State} {T : Task} (h : ReadFound s T) : readLacksInput s T = false := by sorry

/-! ## What the finish keeps -/

/-- The finish keeps the evidence, the tasks' views, and each task's id, needs and record. -/
theorem finishAttested_keeps_read (st : Stepping) :
    (finishAttested st).s.evidence = st.s.evidence ∧ (finishAttested st).s.tasks.map view = st.s.tasks.map view ∧
    ∀ j, ((finishAttested st).s.tasks.getD j default).id = (st.s.tasks.getD j default).id ∧
      ((finishAttested st).s.tasks.getD j default).needs = (st.s.tasks.getD j default).needs ∧
      ((finishAttested st).s.tasks.getD j default).joinedHead = (st.s.tasks.getD j default).joinedHead ∧
      ((finishAttested st).s.tasks.getD j default).joinedInputs = (st.s.tasks.getD j default).joinedInputs := by sorry

/-- The finish keeps each task's line. -/
theorem finishAttested_line (st : Stepping) (j : Nat) :
    ((finishAttested st).s.tasks.getD j default).line = (st.s.tasks.getD j default).line := by sorry

/-- The settle's finish makes no task done whose own head's read lacks an input. -/
theorem finishAttested_not_lacking (st : Stepping) (j : Nat)
    (hp : (st.s.tasks.getD j default).state ≠ TaskDone)
    (hl : readLacksInput st.s (st.s.tasks.getD j default) = true) :
    ((finishAttested st).s.tasks.getD j default).state ≠ TaskDone := by sorry

/-! ## The merge's gate -/

/-- The merge's gate never opens on a read that lacks an input for a task whose own pull request did not merge to
main: where the copy's `mergeAttested` lets such a task at `ti` through, its own head's read, as the gate reads it after
the finish, lacks none. A task whose own pull request merged to main stands as merged at its gate whatever its read
says (LEGION's decision of 2026-12-17 04:13Z, the spec's R7 and R24 at v104 and v105). -/
theorem gate_shut_on_lacking (st : Stepping) (ti : Nat) (h : (mergeAttested st ti).1 = true)
    (hm : onMain ((finishAttested st).s.tasks.getD ti default) = false) :
    readLacksInput (finishAttested st).s ((finishAttested st).s.tasks.getD ti default) = false := by sorry

/-! ## The settle's last pass -/

/-- `Contract` reads each task's id and line alone. -/
theorem contract_congr {a b : State} (hc : Contract a) (hl : b.tasks.length = a.tasks.length)
    (h : ∀ j < a.tasks.length, (b.tasks.getD j default).id = (a.tasks.getD j default).id ∧
      (b.tasks.getD j default).line = (a.tasks.getD j default).line) :
    Contract b ∧ b.tasks.map (·.id) = a.tasks.map (·.id) := by sorry

/-- Each task the settle's last pass returns implements: each of its cases reads it (`readLacksInput`, and `implements`
beside `unreadable`). -/
theorem implements_of_returnsLacking {s : State} {t : Task} (h : returnsLacking s t = true) : implements t = true := by sorry

/-- Each task the settle's last pass rejoins implements nothing. -/
theorem not_implements_of_rejoinsUnread {s : State} {t : Task} (h : rejoinsUnread s t = true) :
    implements t = false := by sorry

/-- `Y` is `X` returned by the settle's last pass: at its last implementation step, its count of returns raised, on
its line (`Returned`), entered there with its passed head (`InputEntered`), its start owed or held. -/
def ReturnedBy (st out : Stepping) (X Y : Task) : Prop :=
  Returned X Y ∧ Rows.starts X.id st < Rows.starts X.id out ∧ InputEntered X Y

/-- `Y` is `X` rejoined by the settle's last pass (`rejoinAttester`, LEGION's decision of 2026-12-17 08:05Z): where its
first attesting place is on its line, back there, running, waiting for the join of its next attempt, its Pass and
JoinAttempt raised (`Rejoined`); else as it was. -/
def RejoinedBy (X Y : Task) : Prop :=
  ((stepAt X (firstAttesting X)).2 = true → Y = Rejoined X) ∧ ((stepAt X (firstAttesting X)).2 = false → Y = X)

/-- The rejoin of the task at `n`, which implements nothing: only index `n` written (`RejoinedBy`), no start
removed. -/
theorem rejoinAttester_spec (x : Stepping) (n : Nat) (hn : n < x.s.tasks.length)
    (hi : implements (x.s.tasks.getD n default) = false) :
    (rejoinAttester x n).s.tasks.length = x.s.tasks.length ∧
    (∀ j, j ≠ n → (rejoinAttester x n).s.tasks.getD j default = x.s.tasks.getD j default) ∧
    RejoinedBy (x.s.tasks.getD n default) ((rejoinAttester x n).s.tasks.getD n default) ∧
    ∀ i, Rows.starts i x ≤ Rows.starts i (rejoinAttester x n) := by sorry

/-- What the settle's last pass leaves, for a state whose tasks keep the rows' contract: each task it returns
(`returnsLacking`: its own head's read lacks an input, or it implements and cannot be read in the current generation,
passed or at the merge's gate) stands returned to its last implementation step, its start owed or held; each task it
rejoins (`rejoinsUnread`: a task that implements nothing and cannot be read, passed, LEGION's decision of 2026-12-17
08:05Z, or waiting for attestation at the merge's gate, 2026-12-18 08:34Z) stands rejoined (`RejoinedBy`); every other
task is as it was; no start is removed. -/
theorem returnLacking_spec (st : Stepping) (hc : Contract st.s) :
    let out := returnLacking st
    out.s.tasks.length = st.s.tasks.length ∧
    (∀ j < st.s.tasks.length,
      (returnsLacking st.s (st.s.tasks.getD j default) = true →
        ReturnedBy st out (st.s.tasks.getD j default) (out.s.tasks.getD j default)) ∧
      (rejoinsUnread st.s (st.s.tasks.getD j default) = true →
        RejoinedBy (st.s.tasks.getD j default) (out.s.tasks.getD j default)) ∧
      (returnsLacking st.s (st.s.tasks.getD j default) = false →
        rejoinsUnread st.s (st.s.tasks.getD j default) = false →
        out.s.tasks.getD j default = st.s.tasks.getD j default)) ∧
    ∀ i, Rows.starts i st ≤ Rows.starts i out := by sorry

/-- The statement over a settle pass `pass` (the copy's `returnLacking`, or a planted one): from every stepping whose
tasks keep the rows' contract, each task the pass's return cases name (`returnsLacking`: its own pull request did not
merge to main, it passed or waits for attestation at the merge's gate, and its own head's read lacks an input, or it
implements and no run of it at its place stands in the current generation, LEGION's decisions of 2026-12-17 06:33Z
and 08:05Z) is returned to its last implementation step, its start owed or held: no such task is left neither done
nor returned. -/
def ReturnsLacking (pass : Stepping → Stepping) : Prop :=
  ∀ st : Stepping, Contract st.s → ∀ j < st.s.tasks.length, returnsLacking st.s (st.s.tasks.getD j default) = true →
    ReturnedBy st (pass st) (st.s.tasks.getD j default) ((pass st).s.tasks.getD j default)

/-- The copy's settle returns each task whose own head's read lacks an input, and each task that implements and that
it cannot read, passed or at the merge's gate. -/
theorem returnLacking_returns : ReturnsLacking returnLacking := by sorry

/-! ## A task whose own pull request merged -/

/-- A task that stands as on main holds no task that needs it nor the merge's gate. -/
theorem inputDone_of_standsOnMain {X : Task} (h : standsOnMain X = true) : inputDone X = true := by sorry

/-- The statement over a reading of a task's inputs `fn` (the copy's `inputsDone`, or a planted one): a task that stands
as on main holds no task: each task reads its inputs as if it were done. -/
def HoldsNoDependent (fn : List Task → Task → Bool) : Prop :=
  ∀ (ts : List Task) (j : Nat) (u : Task), j < ts.length → standsOnMain (ts.getD j default) = true →
    fn (ts.set j { ts.getD j default with state := TaskDone }) u = fn ts u

theorem inputsDone_holds_no_dependent : HoldsNoDependent inputsDone := by sorry

/-- A passed task whose own pull request merged to main, outside Legion or not, and whose own head's read lacks an
input: the settle does not return it, its finish does not make it done, and it holds no task (LEGION's decision of
2026-12-16 22:42Z): it counts for the merge's gate as done (`inputDone`), and every task reads its inputs as if it were
done. The issue reaches verifying, whose checks raise the defect. -/
theorem merged_outside_stands (st : Stepping) (hc : Contract st.s) (j : Nat) (hj : j < st.s.tasks.length)
    (hp : (st.s.tasks.getD j default).state = TaskPassed)
    (hm : onMain (st.s.tasks.getD j default) = true)
    (hl : readLacksInput st.s (st.s.tasks.getD j default) = true) :
    (returnLacking st).s.tasks.getD j default = st.s.tasks.getD j default ∧
    ((finishAttested st).s.tasks.getD j default).state ≠ TaskDone ∧
    inputDone (st.s.tasks.getD j default) = true ∧
    ∀ u, inputsDone (st.s.tasks.set j { st.s.tasks.getD j default with state := TaskDone }) u =
      inputsDone st.s.tasks u := by sorry

end LackingRules

end Workflow

end ProgressLine

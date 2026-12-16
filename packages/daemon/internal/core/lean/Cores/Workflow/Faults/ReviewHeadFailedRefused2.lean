import Cores.Workflow.Faults.ReviewHeadFailedRefused
import Cores.Workflow.Faults.ReviewHeadInputFrameSol

/-!
# The rule-2 re-check's witnesses of row 1, refused by the strengthened `HeadFailedWhole`

`Faults/ReviewHeadWholeSol.lean` and `Faults/ReviewHeadInputFrameSol.lean` keep the re-check's step functions that met
the statement it read (`ReviewedWhole`). Each is refused here by `HeadFailedWhole`, which `head_failed_whole` proves of
the copy:

- `wrong_input_starts_refused` (H1): an input's start at the wrong place and claim; its start must carry the spec of
  its return;
- `invented_hold_refused`, `invented_wait_refused` (H2): an implementing task held for children, or waiting for an
  agent that is not busy; its state and wait follow the cause;
- `forget_input_frame_refused` (the input frame): a returned input's Needs rewritten; every field the return does not
  name is kept;
- `copy_cancel_ends_listed_run` (H3): on the re-check's state, whose open run has entry 0 and no entry run, the copy now
  ends that run by name, removes it from the open runs, and the defect's next change may start.

`second_failure_records_no_defect` runs the defect's record once (LEGION, 22:33Z): a second failure of the same head,
while that defect waits for its next change, records no second defect.
-/

namespace Workflow.Faults.ReviewHeadFailedRefused2

open Workflow Workflow.Rows Workflow.Rows.HeadFailed Workflow.Rows.ChangeGuard Workflow.Faults.HeadFailedIgnored
open Workflow.Faults.ReviewHeadFailedRefused Workflow.Faults.ReviewHeadWholeSol Workflow.Faults.ReviewHeadInputFrameSol
open Workflow.Rows.EnterExact

/-- H1: the returned input's start names place 99 and the wrong claim; the start must carry the spec of its return
(its place, the last implementation step of `a`, is 1). -/
theorem wrong_input_starts_refused : ¬ HeadFailedWhole wrongInputStarts := by
  intro h
  obtain ⟨-, -, -, -, -, -, -, hwait⟩ := (h (integration aThroughF) 200 (ciAt "f" "f1") source_contract).2.1 (by decide) (by decide)
  obtain ⟨-, -, -, hj, -⟩ := hwait (by decide) (by decide)
  obtain ⟨-, -, -, -, -, -, hB, hN⟩ := (hj 0 (by decide) (by decide)).2 (by decide)
  have hbad : ∀ e ∈ (wrongInputStarts (integration aThroughF) (NewHeadFailed 200 (ciAt "f" "f1"))).2,
      isStart ((integration aThroughF).tasks.getD 0 default).id e = true →
      goodStart (specOf (inputStart (integration aThroughF) 200 (ciAt "f" "f1")
          ((integration aThroughF).tasks.getD 0 default)).s
        (inputCounted (integration aThroughF) 200 (ciAt "f" "f1") ((integration aThroughF).tasks.getD 0 default))
        default (headFailedWords (integration aThroughF).issue (named (integration aThroughF) (ciAt "f" "f1")).id
          (ciAt "f" "f1"))) e = false := by
    decide
  by_cases hb : Busy (inputStart (integration aThroughF) 200 (ciAt "f" "f1")
      ((integration aThroughF).tasks.getD 0 default)).s
    (inputCounted (integration aThroughF) 200 (ciAt "f" "f1") ((integration aThroughF).tasks.getD 0 default))
  · obtain ⟨-, e, he, hst, -, hgs, -⟩ := hB hb
    rw [hbad e he hst] at hgs
    exact Bool.false_ne_true hgs
  · obtain ⟨-, e, he, hst, -, hgs, -⟩ := hN hb
    rw [hbad e he hst] at hgs
    exact Bool.false_ne_true hgs

/-- H2: the implementing task held for its children, with no children open. -/
theorem invented_hold_refused : ¬ HeadFailedWhole inventedHold := by
  intro h
  obtain ⟨-, -, -, -, -, himpl, -, -⟩ := (h implementing 200 (ciAt "a" "a1") implementing_contract).2.1 (by decide) (by decide)
  exact absurd (himpl (by decide)).2.2.1 (by decide)

/-- Wrong: the implementing task waits for an agent, whatever the agents do. -/
def inventedWait : StepFn := fun s ev =>
  let out := step s ev
  if CurrentHead s ev.headFailed ∧ implements (named s ev.headFailed) = true then
    let ti := (taskIndex s.tasks ev.headFailed.task).1
    let t := out.1.tasks.getD ti default
    ({ out.1 with tasks := putTask out.1.tasks ti { t with wait := WaitAgent } }, out.2)
  else out

/-- H2: an agent wait with no busy agent; the wait follows the cause. -/
theorem invented_wait_refused : ¬ HeadFailedWhole inventedWait := by
  intro h
  obtain ⟨-, -, -, -, -, himpl, -, -⟩ := (h implementing 200 (ciAt "a" "a1") implementing_contract).2.1 (by decide) (by decide)
  have hnb : ¬ Busy implementing { named implementing (ciAt "a" "a1") with
      «at» := (returnPlace (named implementing (ciAt "a" "a1")) 0).1 } := by
    rw [busy_iff]
    decide
  exact absurd ((himpl (by decide)).2.2.2.2.2.2.2.2.2.1 hnb).1 (by decide)

/-- The input frame: the returned input's Needs rewritten. -/
theorem forget_input_frame_refused : ¬ HeadFailedWhole forgetInputFrame := by
  intro h
  obtain ⟨-, -, -, -, -, -, -, hwait⟩ := (h source 200 failure source_contract).2.1 (by decide) (by decide)
  obtain ⟨-, -, -, hj, -⟩ := hwait (by decide) (by decide)
  obtain ⟨hfr, -⟩ := (hj 0 (by decide) (by decide)).2 (by decide)
  rw [show forgetInputFrame source (NewHeadFailed 200 failure) = bad from selected_case] at hfr
  exact absurd (congrArg Task.needs hfr) (by decide)

/-- H3: on the re-check's state, whose open run of `f` has entry 0 and no entry run, the cancel ends that run by
name, it leaves the open runs, and the defect's next change may start. -/
theorem copy_cancel_ends_listed_run :
    let out := step unindexedOpen (NewHeadFailed 200 (ciAt "f" "f1"))
    (out.1.tasks.getD 1 default).state = TaskCancelled ∧ endSteps out.2 = [runEnd 1 0 uncountedRun] ∧
      out.1.openRuns = [] ∧ changeMayStart out.1 = true := by
  decide

/-- The state the runner loads where the first failure's defect is recorded and waits for its next change, and the
same failure of `f`'s head arrives again before the cancel is applied. -/
def recordedOnce : State :=
  { integration aOnMain with
    openDefects := (step (integration aOnMain) (NewHeadFailed 200 (ciAt "f" "f1"))).1.openDefects }

/-- The defect is recorded once: the first failure records it, and the second, while it waits, records none and
cancels with the same defect. -/
theorem second_failure_records_no_defect :
    countDefects (step (integration aOnMain) (NewHeadFailed 200 (ciAt "f" "f1"))).2 = 1 ∧
      recordedOnce.openDefects ≠ [] ∧
      let out := step recordedOnce (NewHeadFailed 200 (ciAt "f" "f1"))
      countDefects out.2 = 0 ∧ out.1.openDefects = recordedOnce.openDefects ∧
        (out.2.filter (fun e => e.kind = EffectCancelTask)).map (·.defect) = recordedOnce.openDefects := by
  decide

/--
info: 'Workflow.Faults.ReviewHeadFailedRefused2.wrong_input_starts_refused' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms wrong_input_starts_refused
/--
info: 'Workflow.Faults.ReviewHeadFailedRefused2.invented_hold_refused' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms invented_hold_refused
/--
info: 'Workflow.Faults.ReviewHeadFailedRefused2.invented_wait_refused' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms invented_wait_refused
/--
info: 'Workflow.Faults.ReviewHeadFailedRefused2.forget_input_frame_refused' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms forget_input_frame_refused
/--
info: 'Workflow.Faults.ReviewHeadFailedRefused2.copy_cancel_ends_listed_run' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms copy_cancel_ends_listed_run
/--
info: 'Workflow.Faults.ReviewHeadFailedRefused2.second_failure_records_no_defect' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms second_failure_records_no_defect

end Workflow.Faults.ReviewHeadFailedRefused2

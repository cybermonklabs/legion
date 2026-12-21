import Cores.Close.RulesGuarantee

/-!
# `Close.Doors`: every door that writes done for a merged issue goes through the close's judge

The doors of an issue whose work merged and whose close waits (in verifying, or on a next change),
as the engine must decide them: a status written in Dispatch, by its writer; the merge of its pull
request; and the close's judge (`judgeClose`). `decide` is the decision; `writesDone` is the done
an action writes, from the facts the close's judge (`Rules.closeWaitOf`) reads. This module states
the decision the engine makes; the faults under `Faults/` plant the doors that did not
(`ArchitectsPark`, `OutsideSessionPerson`, `ControllerPark`, `MergeCloses`), each refuted with a
control.

- A person's move out of the workflow (done, backlog, icebox or triage, a Dispatch user's own
  event or the operator's) ends the wait as a person's close.
- An authorized controller's backlog or icebox parks the issue without ending the wait. An
  authorized todo resumes verifying in the same generation, or restarts a parked next change in a
  new generation carrying the reasons that still stand.
- Other non-person moves out of the workflow, including a controller's done, are set back and
  judged. The judge closes on the checks only where its wait is done.
- A person's todo on an active wait is a request for new work; every other status is set back.
- The merge enters verifying, where the judge decides, in a tree that lingers too.

`doors_sound`: a door writes done for a merged issue only as the close on its checks of a done
wait, or as a person's close. `doors_done_means`: with guarantee 7b's first statement, a done
written by any door but a person's close means `DoneMeans` of the facts.
-/

namespace Close.Doors

open Close

/-- Who writes a status in Dispatch. `person` is a Dispatch user's own event or the operator's;
`owningArchitect` a session that holds the architect claim that owns the issue; `treeSession`
another session that holds a claim of the issue's tree; `outsideSession` a session that holds none;
`controller` the controller session's `set_status`. -/
inductive Writer where
  | person
  | owningArchitect
  | treeSession
  | outsideSession
  | controller
  deriving DecidableEq, Repr

/-- A door to the close of a merged issue whose close waits. -/
inductive Door where
  /-- A status `status` written in Dispatch by `writer`. -/
  | status (writer : Writer) (status : String)
  /-- The merge of the issue's pull request, in a tree that lingers or not. -/
  | merge (lingers : Bool)
  /-- The close's judge (`judgeClose`), which every event that changes an input of the wait calls. -/
  | judge
  /-- An authorized todo that resumes a controller's park, after validating the parked issue. -/
  | resumeParked
  deriving DecidableEq, Repr

/-- What a door does. -/
inductive Action where
  /-- The status is set back and the close judged. -/
  | setBackAndJudge
  /-- A person's move out of the workflow: the wait ends as a person's act. -/
  | personsClose
  /-- A request for new work, which starts a next change. -/
  | request
  /-- The daemon sets its own status back, and nothing else. -/
  | setBack
  /-- The merge enters verifying. -/
  | enterVerifying
  /-- The close's judge. -/
  | judgeClose
  /-- The merge's own row into done, guarded on the wait read at the merge. -/
  | closeAtMerge
  /-- Park without ending the stored wait. -/
  | parkWait
  /-- Leave the park using the rule for the place that was paused. -/
  | resumeWait
  deriving DecidableEq, Repr

/-- How a door wrote done. -/
inductive DoneBy where
  | closeOnChecks
  | personsClose
  | atMerge
  deriving DecidableEq, Repr

/-- `record.OutOfWorkflow`'s statuses. -/
def outOfWorkflow (status : String) : Bool :=
  status == "done" || status == "backlog" || status == "icebox" || status == "triage"

/-- The engine's decision of each door. -/
def decide : Door → Action
  | .status .person s => if outOfWorkflow s then .personsClose else if s == "todo" then .request else .setBack
  | .status .controller s =>
    if s == "backlog" || s == "icebox" then .parkWait
    else if outOfWorkflow s then .setBackAndJudge else .setBack
  | .status _ s => if outOfWorkflow s then .setBackAndJudge else .setBack
  | .merge _ => .enterVerifying
  | .judge => .judgeClose
  | .resumeParked => .resumeWait

/-- The done an action writes for the issue whose close reads `f`: the judge closes on the checks
of a done wait (`closeOnChecks`), a person's close ends the wait, and the merge's own row closes on
a done wait read at the merge; nothing else writes done. -/
def writesDone (a : Action) (f : Rules.Facts) : Option DoneBy :=
  match a with
  | .setBackAndJudge | .judgeClose => if (Rules.closeWaitOf f).done then some .closeOnChecks else none
  | .personsClose => some .personsClose
  | .closeAtMerge => if (Rules.closeWaitOf f).done then some .atMerge else none
  | .request | .setBack | .enterVerifying | .parkWait | .resumeWait => none

/-- The place the issue paused, which determines how it returns from the park. -/
inductive WaitPlace where
  | verifying
  | nextChange
  deriving DecidableEq, Repr

/-- The phase, clock and terms the controller's park must keep. -/
structure WaitRecord where
  place : WaitPlace
  generation : UInt64
  entered : Time
  enteredGeneration : UInt64
  terms : Rules.Wait
  /-- The still-open reason IDs that a restarted next change carries. -/
  openReasons : List Int64
  deriving DecidableEq, Repr

inductive WaitState where
  | active (wait : WaitRecord)
  | parked (wait : WaitRecord)
  | restartingChange (generation : UInt64) (openReasons : List Int64)
  | ended
  deriving DecidableEq, Repr

/-- The park and resume effects on the stored record. The close judge's effects are separate. -/
def waitAfter : Action → WaitState → WaitState
  | .parkWait, .active w => .parked w
  | .resumeWait, .parked w =>
    match w.place with
    | .verifying => .active w
    | .nextChange => .restartingChange (w.generation + 1) w.openReasons
  | .personsClose, _ => .ended
  | _, state => state

theorem controller_park_keeps_wait (w : WaitRecord) (s : String)
    (h : (s == "backlog" || s == "icebox") = true) :
    waitAfter (decide (.status .controller s)) (.active w) = .parked w := by
  simp [decide, waitAfter, h]

theorem controller_resume_keeps_wait (w : WaitRecord) (h : w.place = .verifying) :
    waitAfter (decide .resumeParked) (.parked w) = .active w := by
  simp [decide, waitAfter, h]

theorem controller_resume_restarts_change (w : WaitRecord) (h : w.place = .nextChange) :
    waitAfter (decide .resumeParked) (.parked w) =
      .restartingChange (w.generation + 1) w.openReasons := by
  simp [decide, waitAfter, h]

theorem controller_done_goes_to_judge :
    decide (.status .controller "done") = .setBackAndJudge := rfl

/-- The statement of a decision: a door writes done for a merged issue only as the close on its
checks of a done wait, or as a person's close. -/
def DoorsSound (decide : Door → Action) : Prop :=
  ∀ d f by_, writesDone (decide d) f = some by_ →
    (by_ = .closeOnChecks ∧ (Rules.closeWaitOf f).done = true) ∨ (by_ = .personsClose ∧ ∃ s, d = .status .person s)

theorem doors_sound : DoorsSound decide := by
  intro d f by_ h
  cases d with
  | status w s =>
    cases w <;> simp only [decide] at h <;> split at h <;> (try split at h) <;>
      simp_all [writesDone] <;> (split at h <;> simp_all)
  | merge l => simp [decide, writesDone] at h
  | judge =>
    simp only [decide, writesDone] at h
    split at h <;> simp_all
  | resumeParked => simp [decide, writesDone] at h

/-- A done written by any door but a person's close means guarantee 7b's `DoneMeans`. -/
theorem doors_done_means (d : Door) (f : Rules.Facts) (by_ : DoneBy) (h : writesDone (decide d) f = some by_) :
    Rules.DoneMeans f ∨ ∃ s, d = .status .person s := by
  rcases doors_sound d f by_ h with ⟨-, hdone⟩ | ⟨-, hperson⟩
  · exact Or.inl (Rules.ruled_sound f hdone)
  · exact Or.inr hperson

/-- info: 'Close.Doors.doors_sound' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms doors_sound
/-- info: 'Close.Doors.doors_done_means' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms doors_done_means

end Close.Doors

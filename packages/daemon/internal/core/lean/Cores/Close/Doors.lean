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
- A task completion that would write done leaves an active next change to its judge. Otherwise,
  if this generation's own pull request merged in its run, it enters verifying and starts the wait.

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

/-- The standing and merge facts read by `putScopeAt` after a task's move. -/
structure TaskCompletion where
  wouldStandDone : Bool
  inWorkflow : Bool
  phase : String
  worksOpenChange : Bool
  ownPullRequestMergedInRun : Bool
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
  /-- The common standing writer after a task completion, including the core adapter's move. -/
  | taskCompletion (completion : TaskCompletion)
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
  /-- Start the close's wait when writing the last task's derived standing. -/
  | enterVerifyingAndWait
  /-- Leave an active next change to `judgeOpenChange`; only `endChange` clears it. -/
  | judgeOpenChange
  /-- No close-specific diversion; the standing writer keeps its ordinary decision. -/
  | writeTaskStanding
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
  | .taskCompletion c =>
    if c.wouldStandDone && c.inWorkflow && c.phase != "verifying" then
      if c.worksOpenChange then .judgeOpenChange
      else if c.ownPullRequestMergedInRun then .enterVerifyingAndWait
      else .writeTaskStanding
    else .writeTaskStanding

/-- The done an action writes for the issue whose close reads `f`: the judge closes on the checks
of a done wait (`closeOnChecks`), a person's close ends the wait, and the merge's own row closes on
a done wait read at the merge; nothing else writes done. -/
def writesDone (a : Action) (f : Rules.Facts) : Option DoneBy :=
  match a with
  | .setBackAndJudge | .judgeClose => if (Rules.closeWaitOf f).done then some .closeOnChecks else none
  | .personsClose => some .personsClose
  | .closeAtMerge => if (Rules.closeWaitOf f).done then some .atMerge else none
  | .request | .setBack | .enterVerifying | .parkWait | .resumeWait
  | .enterVerifyingAndWait | .judgeOpenChange | .writeTaskStanding => none

/-- The part of a task completion's standing changed by the close: its phase, whether its
change is open, and whether this action enters a fresh verification wait. -/
structure CompletionStanding where
  phase : String
  openChange : Bool
  enteredWait : Bool
  deriving DecidableEq, Repr

/-- `endsChange` is the open-change judge's verdict that calls `endChange`: no own pull request
opened and all carried reasons are resolved. An unresolved change keeps its earlier phase. -/
def completionAfter (a : Action) (c : TaskCompletion) (endsChange : Bool) : CompletionStanding :=
  match a with
  | .enterVerifyingAndWait => ⟨"verifying", c.worksOpenChange, true⟩
  | .judgeOpenChange =>
    if endsChange then ⟨"verifying", false, true⟩ else ⟨c.phase, c.worksOpenChange, false⟩
  | _ => ⟨c.phase, c.worksOpenChange, false⟩

def LeavesChangeToJudge (route : Door → Action) : Prop :=
  ∀ c : TaskCompletion, c.wouldStandDone = true → c.inWorkflow = true → c.phase ≠ "verifying" →
    c.worksOpenChange = true →
    route (.taskCompletion c) = .judgeOpenChange ∧
      completionAfter (route (.taskCompletion c)) c false = ⟨c.phase, true, false⟩ ∧
      completionAfter (route (.taskCompletion c)) c true = ⟨"verifying", false, true⟩

theorem task_completion_leaves_change_to_judge : LeavesChangeToJudge decide := by
  intro c hd hi hp ho
  simp [decide, completionAfter, hd, hi, hp, ho]

theorem task_completion_enters_wait (c : TaskCompletion)
    (hd : c.wouldStandDone = true) (hi : c.inWorkflow = true) (hp : c.phase ≠ "verifying")
    (ho : c.worksOpenChange = false) (hm : c.ownPullRequestMergedInRun = true) :
    decide (.taskCompletion c) = .enterVerifyingAndWait ∧
      completionAfter (decide (.taskCompletion c)) c false = ⟨"verifying", false, true⟩ := by
  simp [decide, completionAfter, hd, hi, hp, ho, hm]

/-- What the write did before `judgeOpenChange`. As in `workflow/engine_transition.go`'s `arrive`,
an engine arrival checks whether the task's steps passed before and after the move. The core
does the same for each written task; a deferred return suppresses its finish signal. An ancestry
read or an attestation join alone supplies no finish. -/
inductive FinishWrite where
  | noFinish
  | engineMove (beforePassed afterPassed : Bool)
  | coreTasks (beforeAfterPassed : List (Bool × Bool)) (returnDeferred : Bool)

def FinishWrite.isFinish : FinishWrite → Bool
  | .noFinish => false
  | .engineMove beforePassed afterPassed => !beforePassed && afterPassed
  | .coreTasks writes returnDeferred => !returnDeferred && writes.any (fun w => w.2 && !w.1)

/-- A move to a non-final step or a write of an already-passed task cannot finish it. -/
def EngineFinishIsFirstPass (finishes : FinishWrite → Bool) : Prop :=
  ∀ beforePassed afterPassed,
    finishes (.engineMove beforePassed afterPassed) = (!beforePassed && afterPassed)

/-- Pins the Lean finish-input definition only. On the Go side,
`TestTheLastNonMergingTaskLeavesTheNextChangeWithItsJudge` checks for one notice on a
first pass, including the ancestry read and later attestation settlement. The close
comparison does not exercise this input: the Go workflow computes it before the judge,
and the comparison's codec carries no task moves. -/
theorem isFinish_engineMove_eq_firstPass : EngineFinishIsFirstPass FinishWrite.isFinish := by
  intro beforePassed afterPassed
  rfl

/-- The evidence that decides whether `judgeOpenChange` ends or reports finished work. -/
structure OpenChangeEvidence where
  noOwnPullRequest : Bool
  reasonsResolved : Bool
  write : FinishWrite

/-- A write can ask for more work only when it finishes the task's steps. A later write of an
already-passed task is not another finish. -/
def tellsFinishedWork (e : OpenChangeEvidence) : Bool :=
  e.noOwnPullRequest && !e.reasonsResolved && e.write.isFinish

structure CompletionEffects where
  standing : CompletionStanding
  hasRunningSteps : Bool
  tellsArchitect : Bool
  deriving DecidableEq, Repr

/-- The last task clears running steps before the open-change judgment. That judgment either ends
the change or keeps its phase and, if finished work with no pull request left reasons unresolved,
asks the architect to give it more work. -/
def completionEffects (a : Action) (c : TaskCompletion) (e : OpenChangeEvidence)
    (hasRunningSteps : Bool) : CompletionEffects :=
  let standing := completionAfter a c (e.noOwnPullRequest && e.reasonsResolved)
  if a == .judgeOpenChange then ⟨standing, false, tellsFinishedWork e⟩
  else ⟨standing, hasRunningSteps, false⟩

def FinishesOpenChange (effects : Action → TaskCompletion → OpenChangeEvidence → Bool → CompletionEffects) : Prop :=
  ∀ (c : TaskCompletion) (write : FinishWrite),
    c.wouldStandDone = true → c.inWorkflow = true → c.phase ≠ "verifying" →
    c.worksOpenChange = true → write.isFinish = true →
    effects (decide (.taskCompletion c)) c ⟨true, false, write⟩ true =
      ⟨⟨c.phase, true, false⟩, false, true⟩

theorem finished_open_change_writes_standing_and_tells : FinishesOpenChange completionEffects := by
  intro c write hd hi hp ho hf
  have h := (task_completion_leaves_change_to_judge c hd hi hp ho).1
  simp [completionEffects, completionAfter, tellsFinishedWork, h, ho, hf]

theorem no_finished_notice_on_later_read (e : OpenChangeEvidence) :
    tellsFinishedWork { e with write := .noFinish } = false := by
  simp [tellsFinishedWork, FinishWrite.isFinish]

def NoNoticeForAlreadyPassedWrite (tell : OpenChangeEvidence → Bool) : Prop :=
  ∀ noOwnPullRequest reasonsResolved afterPassed,
    tell ⟨noOwnPullRequest, reasonsResolved, .coreTasks [(true, afterPassed)] false⟩ = false

theorem no_finished_notice_for_already_passed_write : NoNoticeForAlreadyPassedWrite tellsFinishedWork := by
  intro noOwnPullRequest reasonsResolved afterPassed
  simp [tellsFinishedWork, FinishWrite.isFinish]

theorem no_finished_notice_with_deferred_return (noOwnPullRequest reasonsResolved : Bool)
    (writes : List (Bool × Bool)) :
    tellsFinishedWork ⟨noOwnPullRequest, reasonsResolved, .coreTasks writes true⟩ = false := by
  simp [tellsFinishedWork, FinishWrite.isFinish]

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
  | taskCompletion c =>
    simp only [decide] at h
    split at h <;> (try split at h) <;> (try split at h) <;> simp [writesDone] at h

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

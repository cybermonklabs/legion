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

- A Dispatch user's status move, or a session's status move carrying Dispatch's proof of a
  person's credential, counts as a person's move. The stream and event-log readers use the same
  rule. A session owner without that proof is not the writer.
- Done while a wait names the initiating person must come from that person. Dispatch refuses
  other writers at the status guard; if a different person's done arrives before Dispatch
  learns of the wait, the daemon sets it back. A wait with no name lets any person close.
  Other moves out of the workflow do not ask for this match.
- A next change may keep waiting before it opens its own pull request, even while held.
  Where only an older carried person request holds the wait, it does not name that person.
- An authorized controller's backlog or icebox parks the issue without ending the wait. An
  authorized todo resumes verifying in the same generation, or restarts a parked next change in a
  new generation carrying the reasons that still stand.
- Other non-person moves out of the workflow, including a controller's done, are set back and
  judged. The judge closes on the checks only where its wait is done.
- A person's todo goes to the request or reentry path; it need not start another change.
- The merge enters verifying, where the judge decides, in a tree that lingers too.
- A child held because its task stopped can take its own merge as soon as it is ready. A live
  merge, boot sweep, task completion, attestation settlement, or link release can take it.
  The owning architect's done only goes to set-back and judgment; it never takes the merge.
  A board park is not a stopped-task hold and the automatic entry leaves it alone.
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

/-- A non-daemon Dispatch status move, delivered live or recovered from the event log.
`personCredential` is the server's `status_by_person` stamp, or `closed_by_person` for an
older close. `login` is the user's ID or the session credential owner's login. -/
structure StatusEvent where
  actor : Writer
  login : String
  personCredential : Bool
  status : String
  deriving DecidableEq, Repr

/-- The close wait published to Dispatch, including the initiator if their own pull request
has not opened. `none` at the call site means there is no published wait. -/
inductive CloseWait where
  | unnamed
  | named (initiator : String)
  deriving DecidableEq, Repr

/-- `record.OutOfWorkflow`'s statuses. -/
def outOfWorkflow (status : String) : Bool :=
  status == "done" || status == "backlog" || status == "icebox" || status == "triage"

inductive OwnPullRequest where
  | open
  | merged
  | closed

/-- Inputs to `workflow.closeWaits` after the merge and request reads. Only requests by
people, still open and carried by this generation, are in `carriedPersonRequests`. A
pull request carried from an earlier merge is not this change's own pull request. -/
structure CloseWaitInput where
  phase : String
  status : String
  ownPullRequestMergedInRun : Bool
  onNextChange : Bool
  ownPullRequest : Option OwnPullRequest
  initiatingRequestID : Int64
  carriedPersonRequests : List (Int64 × String)

/-- The daemon and Dispatch use the same wait decision. A matching initiating request
names its author; any older carried person request yields an unnamed wait. Which older
request the database returns first does not change this result. -/
def CloseWaitInput.published (w : CloseWaitInput) : Option CloseWait :=
  if w.phase == "done" then none
  else if w.phase == "verifying" || w.ownPullRequestMergedInRun then some .unnamed
  else if !w.onNextChange then none
  else match w.ownPullRequest with
    | some .open | some .merged => some .unnamed
    | some .closed => none
    | none =>
      if outOfWorkflow w.status then none
      else match w.carriedPersonRequests.find? (fun request => request.1 == w.initiatingRequestID) with
        | some (_, login) => some (if login == "" then .unnamed else .named login)
        | none => if w.carriedPersonRequests.isEmpty then none else some .unnamed

/-- Dispatch's login comparison trims Go whitespace and folds only ASCII uppercase. -/
private def foldLogin (login : String) : List Char :=
  let trimmed := (login.toList.dropWhile Close.isSpace).reverse.dropWhile Close.isSpace
  trimmed.reverse.map Char.toLower

def CloseWait.permits (w : CloseWait) (login : String) : Bool :=
  match w with
  | .unnamed => true
  | .named initiator => foldLogin initiator == foldLogin login

/-- The scope check and the daemon and repair exemptions have already run. Dispatch
uses the credential, not the recorded actor kind, to refuse a status change to done. -/
def refusesWaitingDone (event : StatusEvent) (wait : Option CloseWait) : Bool :=
  event.status == "done" && wait.any (fun w => !(event.personCredential && w.permits event.login))

/-- The person identity used by the daemon's workflow, for the same event on either intake path. -/
def StatusEvent.person (event : StatusEvent) : Option String :=
  if event.login != "" && (event.actor == .person || event.personCredential ||
      (event.actor == .outsideSession && event.login == "requester-owner")) then some event.login
  else none

def StatusEvent.closingPerson (event : StatusEvent) (wait : CloseWait) : Bool :=
  event.person.any fun login => event.status != "done" || wait.permits login

/-- The standing and merge facts read by `putScopeAt` after a task's move. -/
structure TaskCompletion where
  wouldStandDone : Bool
  inWorkflow : Bool
  phase : String
  worksOpenChange : Bool
  ownPullRequestMergedInRun : Bool
  deriving DecidableEq, Repr

/-- Where the engine rechecks the recorded merge of a stopped child. The task and attestation
cues are after the writes that can resolve another task; the boot and link cues are after
the corresponding link reads. Each cue uses the same merge decision. -/
inductive StoppedMergeCue where
  | liveMerge
  | bootSweep
  | taskCompletion
  | attestationSettlement
  | linkRelease
  deriving DecidableEq, Repr

/-- A pull request identity after the repository's case and configured renames have
been resolved (`engine_pull_requests.go:20–27`). The base is not part of the key. -/
abbrev RecordedPullRequestKey := String × Nat

structure RecordedStoppedMerge where
  key : RecordedPullRequestKey
  merged : Bool
  base : Option String
  deriving DecidableEq, Repr

/-- Other tasks' recorded standing. A passed task with a merged pull request has
not necessarily been written done. -/
inductive StoppedOtherTask where
  | openTask
  | passedWithMergedPullRequest
  | done
  | left
  deriving DecidableEq, Repr

/-- Inputs of `takeRecordedMerge` (`pullrequest.go:2137–2159`) and
`takeStoppedMerge` (`pullrequest.go:2176–2191`). The selected key is the merging
task's own recorded pull request, not another pull request of the issue's set.
A retained predecessor is history only. `otherTasks` excludes the merging task. -/
structure StoppedMergeEvidence where
  isChild : Bool
  heldForStoppedTask : Bool
  boardStatus : String
  ownPullRequest : Option RecordedPullRequestKey
  predecessor : Option RecordedPullRequestKey
  mergeRow : Option RecordedStoppedMerge
  otherTasks : List StoppedOtherTask
  hasMergingPlace : Bool
  linksRead : Bool
  pullRequestHolds : Bool
  rowEntersVerifying : Bool
  deriving DecidableEq, Repr

private def StoppedMergeEvidence.hasCurrentOwnMerge (f : StoppedMergeEvidence) : Bool :=
  f.mergeRow.any fun pr =>
    pr.merged && f.ownPullRequest == some pr.key && f.predecessor != some pr.key

private def StoppedOtherTask.settled : StoppedOtherTask → Bool
  | .done | .left => true
  | .openTask | .passedWithMergedPullRequest => false

/-- A door to the close of a merged issue whose close waits. -/
inductive Door where
  /-- A status `status` written in Dispatch by `writer`. -/
  | status (writer : Writer) (status : String)
  /-- An arriving or recovered Dispatch event for an issue whose close waits. -/
  | statusEvent (event : StatusEvent) (wait : CloseWait)
  /-- The merge of the issue's pull request, in a tree that lingers or not. -/
  | merge (lingers : Bool)
  /-- A stopped child's recorded merge, rechecked by one of its actual Go entry points. -/
  | stoppedMerge (cue : StoppedMergeCue) (evidence : StoppedMergeEvidence)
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
  /-- The person's todo goes to the request or reentry path. -/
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
  /-- The stopped merge does not move the issue or change its board status. -/
  | keepStanding
  /-- The merging task has no merging place in its walk. -/
  | invalidMergeWalk
  /-- The daemon has not read the running issues' pull request links. -/
  | waitForBootLinks
  /-- Pull requests of the child's set still hold the merge. -/
  | waitForPullRequestLinks
  deriving DecidableEq, Repr

/-- How a door wrote done. -/
inductive DoneBy where
  | closeOnChecks
  | personsClose
  | atMerge
  deriving DecidableEq, Repr

private def decideStatus (writer : Writer) (s : String) (personMayClose : Bool) : Action :=
  if outOfWorkflow s then
    if personMayClose then .personsClose
    else if writer == .controller && (s == "backlog" || s == "icebox") then .parkWait
    else .setBackAndJudge
  else if writer == .person && s == "todo" then .request else .setBack

private def decideStoppedMerge (f : StoppedMergeEvidence) : Action :=
  if !f.isChild || !f.heldForStoppedTask || outOfWorkflow f.boardStatus ||
      !f.hasCurrentOwnMerge || !(f.otherTasks.all StoppedOtherTask.settled) then .keepStanding
  else if !f.hasMergingPlace then .invalidMergeWalk
  else if f.pullRequestHolds then .waitForPullRequestLinks
  else if !f.linksRead then .waitForBootLinks
  else if !f.rowEntersVerifying then .keepStanding
  else .enterVerifying

/-- The engine's decision of each door. -/
def decide : Door → Action
  | .status writer s => decideStatus writer s (writer == .person)
  | .statusEvent event wait =>
    match event.person with
    | some login => decideStatus .person event.status (event.status != "done" || wait.permits login)
    | none =>
      let writer := if event.actor == .person then .outsideSession else event.actor
      decideStatus writer event.status false
  | .merge _ => .enterVerifying
  | .stoppedMerge _ evidence => decideStoppedMerge evidence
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
  | .enterVerifyingAndWait | .judgeOpenChange | .writeTaskStanding | .keepStanding
  | .invalidMergeWalk | .waitForBootLinks | .waitForPullRequestLinks => none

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
  have hs : outOfWorkflow s = true := by
    simp only [Bool.or_eq_true] at h
    rcases h with hs | hs <;> simp [outOfWorkflow, hs]
  simp [decide, decideStatus, waitAfter, h, hs]

theorem controller_resume_keeps_wait (w : WaitRecord) (h : w.place = .verifying) :
    waitAfter (decide .resumeParked) (.parked w) = .active w := by
  simp [decide, waitAfter, h]

theorem controller_resume_restarts_change (w : WaitRecord) (h : w.place = .nextChange) :
    waitAfter (decide .resumeParked) (.parked w) =
      .restartingChange (w.generation + 1) w.openReasons := by
  simp [decide, waitAfter, h]

theorem controller_done_goes_to_judge :
    decide (.status .controller "done") = .setBackAndJudge := rfl

/-- A status door permitted to end the wait as a person's act. A raw event must carry
an accepted person identity, and a named wait restricts only done. -/
@[simp] def Door.authorizedPersonClose : Door → Bool
  | .status writer _ => writer == .person
  | .statusEvent event wait => event.closingPerson wait
  | _ => false

private theorem decideStatus_sound (writer : Writer) (s : String) (person : Bool)
    (f : Rules.Facts) (by_ : DoneBy) (h : writesDone (decideStatus writer s person) f = some by_) :
    (by_ = .closeOnChecks ∧ (Rules.closeWaitOf f).done = true) ∨
      (by_ = .personsClose ∧ person = true) := by
  unfold decideStatus at h
  split at h
  · split at h
    · simp_all [writesDone]
    · split at h
      · simp [writesDone] at h
      · simp only [writesDone] at h
        split at h <;> simp_all
  · split at h <;> simp [writesDone] at h

/-- The statement of a decision: a door writes done for a merged issue only as the close on its
checks of a done wait, or as a person's close. -/
def DoorsSound (decide : Door → Action) : Prop :=
  ∀ d f by_, writesDone (decide d) f = some by_ →
    (by_ = .closeOnChecks ∧ (Rules.closeWaitOf f).done = true) ∨
      (by_ = .personsClose ∧ d.authorizedPersonClose = true)

theorem doors_sound : DoorsSound decide := by
  intro d f by_ h
  cases d with
  | status w s => exact decideStatus_sound _ _ _ _ _ h
  | statusEvent event wait =>
    cases hp : event.person with
    | some login =>
      have hs := decideStatus_sound .person event.status (event.status != "done" || wait.permits login)
        f by_ (by simpa only [decide, hp] using h)
      simpa only [Door.authorizedPersonClose, StatusEvent.closingPerson, hp, Option.any] using hs
    | none =>
      let writer := if event.actor == .person then .outsideSession else event.actor
      have hs := decideStatus_sound writer event.status false f by_ (by simpa only [decide, hp] using h)
      simpa only [Door.authorizedPersonClose, StatusEvent.closingPerson, hp, Option.any] using hs
  | merge l => simp [decide, writesDone] at h
  | stoppedMerge _ evidence =>
    simp only [decide, decideStoppedMerge] at h
    split at h <;> (try split at h) <;> (try split at h) <;>
      (try split at h) <;> (try split at h) <;> simp [writesDone] at h
  | judge =>
    simp only [decide, writesDone] at h
    split at h <;> simp_all
  | resumeParked => simp [decide, writesDone] at h
  | taskCompletion c =>
    simp only [decide] at h
    split at h <;> (try split at h) <;> (try split at h) <;> simp [writesDone] at h

/-- A done written by any door but a person's close means guarantee 7b's `DoneMeans`. -/
theorem doors_done_means (d : Door) (f : Rules.Facts) (by_ : DoneBy) (h : writesDone (decide d) f = some by_) :
    Rules.DoneMeans f ∨ d.authorizedPersonClose = true := by
  rcases doors_sound d f by_ h with ⟨-, hdone⟩ | ⟨-, hperson⟩
  · exact Or.inl (Rules.ruled_sound f hdone)
  · exact Or.inr hperson

namespace Cases

private def bearerDone : StatusEvent := ⟨.outsideSession, "requester", true, "done"⟩

private def unready : Rules.Facts :=
  ⟨"o/r", ⟨1, "h1", "m1", "main", "o/r", Time.zero⟩, [], [], Time.zero, 0, [], [], [], none, 1,
    [], false, [], false, 0, "", [], []⟩

/-- The same recorded session and login can make a person move only with the credential
stamp. Live and recovered status events use this same door. -/
theorem stamp_changes_status_writer :
    writesDone (decide (.statusEvent bearerDone .unnamed)) unready = some .personsClose ∧
    writesDone (decide (.statusEvent { bearerDone with personCredential := false } .unnamed))
      unready = none := by
  decide

/-- A named wait refuses someone else's done at Dispatch; an early event that reached the
daemon instead is set back. The initiating person's done goes through both doors. -/
theorem named_done_needs_initiator :
    let wait := CloseWait.named " REQUESTER\t"
    let other := { bearerDone with login := "other-person" }
    refusesWaitingDone bearerDone (some wait) = false ∧
      writesDone (decide (.statusEvent bearerDone wait)) unready = some .personsClose ∧
      refusesWaitingDone other (some wait) = true ∧
      decide (.statusEvent other wait) = .setBackAndJudge ∧
      writesDone (decide (.statusEvent other wait)) unready = none ∧
      (CloseWait.named "K").permits "k" = false := by
  decide +kernel

private def runningRequest : CloseWaitInput :=
  ⟨"implementing", "in_progress", false, true, none, 5, [(2, "older-person"), (5, "requester")]⟩

/-- An older carried request can hold the wait without owning the right to close. -/
theorem unnamed_done_allows_any_person :
    let other := { bearerDone with login := "other-person" }
    (CloseWaitInput.published { runningRequest with initiatingRequestID := 9 }) = some .unnamed ∧
      (CloseWaitInput.published { runningRequest with carriedPersonRequests := [] }) = none ∧
      refusesWaitingDone other (some .unnamed) = false ∧
      writesDone (decide (.statusEvent other .unnamed)) unready = some .personsClose := by
  decide

/-- Named authorization is for done only: the stamp still identifies the person who
wrote a todo, and a person's backlog move still takes the person door. -/
theorem named_wait_does_not_restrict_other_statuses :
    let wait := CloseWait.named "requester"
    let todo := { bearerDone with login := "other-person", status := "todo" }
    let backlog := { todo with status := "backlog" }
    refusesWaitingDone todo (some wait) = false ∧
      todo.person = some "other-person" ∧
      decide (.statusEvent backlog wait) = .personsClose := by
  decide

/-- Held changes keep the pre-pull-request wait. An own open pull request waits without
a name; a closed pull request or a done issue does not publish this wait. -/
theorem held_change_keeps_request_wait :
    runningRequest.published = some (.named "requester") ∧
    (CloseWaitInput.published { runningRequest with phase := "held" }) = some (.named "requester") ∧
    (CloseWaitInput.published { runningRequest with ownPullRequest := some .open }) = some .unnamed ∧
    (CloseWaitInput.published { runningRequest with ownPullRequest := some .closed }) = none ∧
    (CloseWaitInput.published { runningRequest with phase := "done" }) = none := by
  decide

end Cases

/-- info: 'Close.Doors.doors_sound' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms doors_sound
/-- info: 'Close.Doors.doors_done_means' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms doors_done_means

end Close.Doors

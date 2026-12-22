import Cores.Workflow.ApprovalBool
import Cores.Workflow.Witnesses.Round

/-!
# ApprovalBool: six planted faults of the yes/no approval, each refuted, each with a control

Each gate fault replaces one part of `pullRequestEvent` and leaves every other event to `step`.
`copy_is_pullRequestEvent` identifies the unmodified gate. The merger fault replaces only
`tellMerger`'s decision to merge. Each property has a proof about the unmodified function
and a concrete witness refuting the fault.

- `reset`: the gate takes the pull request as the event carries it, approval included (S1's gate before this change):
  a new commit that is no merge of main leaves yes. `ResetLeavesNo` refuses it.
- `yes`: the same gate sets yes from a snapshot, with neither a review completion nor a prior approved completion.
  `YesOnlyByApprovingReview` refuses it.
- `mainMerge`: the reset reads any new head, new work or not: a merge of main resets. `MergeOfMainKeeps` refuses it.
- `base`: the reset reads a change of base (the comparison design's list): a change of base resets. `BaseChangeKeeps`
  refuses it.
- `merge`: the merger is told merge without approval even when its task has a reviewer.
  `MergesOnlyOnYes` refuses it.
- `earlier`: the old "reads an earlier approval at another commit": the reset reads whether the head is the head the
  round's decision approved, so a merge of main away from that head resets. `MergeOfMainKeeps` refuses it.
-/

namespace Workflow.Faults.ApprovalBool

open Workflow Workflow.ApprovalBool Workflow.Witnesses.Round

/-- `gatePull` with the reset list `reset`, which may read the state. -/
def gatePullWith (reset : State → OwnEvent → Option (String × Bool)) (s : State) (p : PullRequestEvent) :
    PullRequest :=
  let old := s.pullRequest
  let pr := { p.pullRequest with approval := old.approval, resetWhy := old.resetWhy, mergerTold := old.mergerTold,
                                 seenAt := old.seenAt, seenId := old.seenId }
  match reset s (.change old pr p.newWork) with
  | some (why, _) => if old.approval.yes then { pr with approval := default, resetWhy := why } else pr
  | none => pr

/-- The copy's `pullRequestEvent`, the pull request it writes `gate`'s and the merger told by `tell`. -/
def pullRequestEventWith (gate : State → PullRequestEvent → PullRequest) (tell : Stepping → Nat → Stepping)
    (s : State) («at» : Core.Time) (p : PullRequestEvent) : State × List Effect := Id.run do
  if !s.ownsPullRequest p.pullRequest then
    return (s, [])
  let mut st : Stepping := { s, effects := [], «at» }
  st := { st with s.pullRequest := gate s p }
  let (ti, found) := taskIndex s.tasks p.task
  if !found then
    return (st.s, [])
  if standing (s.tasks.getD ti default) != Implementing then
    st := tell st ti
    return (st.s, st.effects)
  let t := s.tasks.getD ti default
  if stepsPassed t then
    return (st.s, [])
  let row := rowAt s.rows t.id (rolePlace t Implementer) Implementer
  if row.commit == "" && row.record == "" then
    return (st.s, [])
  let pr := p.pullRequest
  if pr.state == PullRequestClosed || pr.state == PullRequestMerged && row.commit != pr.head then
    if !s.lingers then
      if onMain t || mergedToMain pr then
        let (word, _) := handoffOf Implementing
        let (ended, worked) := endingOf s t Implementing row (entryRun s.runs t.id row.place Implementer).1
        st := applyOnMain st «at» ti { word, version := row.version, role := row.role, session := row.session,
                                       head := row.commit, verdict := row.verdict, summary := row.summary,
                                       body := row.report } ended worked (mainHead t pr)
      else
        st := endHold st ti (settledPullRequestWords t.id row.commit pr)
          (endingOf s t Implementing row (entryRun s.runs t.id row.place Implementer).1).2
  else if row.commit == pr.head then
    if !s.lingers && appliesImplementation pr then
      let (word, _) := handoffOf Implementing
      st := { st with s.movedAt := «at» }
      let (entry, _) := entryRun s.runs t.id row.place Implementer
      let (ended, worked) := endingOf s t Implementing row entry
      st := moveOn st ti { word, version := row.version, role := row.role, session := row.session, head := row.commit,
                           verdict := row.verdict, summary := row.summary, body := row.report } ended worked
  else if p.tells && pr.state == PullRequestOpen then
    st := tellPullRequestAtAnotherHead st t row.commit pr
  return (st.s, st.effects)

/-- The unbroken copy is the copy's own event. -/
theorem copy_is_pullRequestEvent :
    pullRequestEventWith (gatePullWith fun _ => resetBy) tellMerger = pullRequestEvent := by
  funext s at_ p
  rfl

/-- The step with the gate's own event `pullRequestEventWith gate tell`; every other event is the copy's. -/
def stepWith (gate : State → PullRequestEvent → PullRequest) (tell : Stepping → Nat → Stepping) (s : State)
    (e : Event) : State × List Effect :=
  if e.kind == EventPullRequest && e.pullRequest.cause == "" then pullRequestEventWith gate tell s e.«at» e.pullRequest
  else step s e

/-! ## The properties, over a step function -/

def ResetLeavesNo (stepFn : State → Event → State × List Effect) : Prop :=
  ∀ s e, ResetEvent s e → (stepFn s e).1.pullRequest.approval.yes = false

def YesOnlyByApprovingReview (stepFn : State → Event → State × List Effect) : Prop :=
  ∀ s e, s.pullRequest.approval.yes = false → (stepFn s e).1.pullRequest.approval.yes = true →
    ApprovalSource s e (stepFn s e).1.pullRequest.approval

def MergeOfMainKeeps (stepFn : State → Event → State × List Effect) : Prop :=
  ∀ s e, e.kind = EventPullRequest → e.pullRequest.cause ≠ CauseReview → e.pullRequest.newWork = false →
    (stepFn s e).1.pullRequest.approval = s.pullRequest.approval ∨
      ForwardApproval s e.pullRequest (stepFn s e).1.pullRequest.approval

def BaseChangeKeeps (stepFn : State → Event → State × List Effect) : Prop :=
  ∀ s e, e.kind = EventPullRequest → e.pullRequest.cause ≠ CauseReview →
    e.pullRequest.pullRequest.head = s.pullRequest.head →
    (stepFn s e).1.pullRequest.approval = s.pullRequest.approval

def MergesOnlyOnYes (tell : Stepping → Nat → Stepping) : Prop :=
  ∀ st ti, rolePlace (st.s.tasks.getD ti default) Reviewer ≠ 0 →
    (tell st ti).s.pullRequest.mergerTold ≠ st.s.pullRequest.mergerTold →
    (tell st ti).s.pullRequest.mergerTold = "merge@" ++ st.s.pullRequest.head →
    (tell st ti).s.pullRequest.approval.yes = true

theorem control_reset : ResetLeavesNo step := step_reset_reads_no
theorem control_yes : YesOnlyByApprovingReview step := step_yes_only_by_approving_review
theorem control_mainMerge : MergeOfMainKeeps step := step_merge_of_main_keeps
theorem control_base : BaseChangeKeeps step := step_base_change_keeps
theorem control_merge : MergesOnlyOnYes tellMerger := tellMerger_requires_approval

/-! ## The states and events -/

/-- The gate's own event of task `a`'s own pull request at `head` on `base`, carrying `approval` and `newWork`. -/
def gateEvent (head base : String) (approval : Approval) (newWork : Bool) : Event :=
  NewPullRequest 300 { task := "a", pullRequest := { pull head MergeStateClean with approval, base }, tells := false,
                       cause := "", newWork }

/-- Task `a` at its merge, its approval reading `yes`, the reviewer's decision approving `h2`. -/
def merging (yes : Bool) : State :=
  { atMerge (approval yes) with
    rows := [reviewRow { (default : ReviewDecision) with state := DecisionApproved, head := "h2" }] }

/-- The event of a new commit that is no merge of main: `h3`, carrying the yes the record holds. -/
def newWork : Event := gateEvent "h3" "main" (approval true) true

/-- A merge of main: `h3`, no new work. -/
def mainMerge : Event := gateEvent "h3" "main" (approval true) false

/-- A change of base: the head stays `h2`, the base becomes `release`. -/
def baseChange : Event := gateEvent "h2" "release" (approval true) false

theorem newWork_resets : ResetEvent (merging true) newWork :=
  ⟨rfl, by decide, by decide, by decide, by decide, by decide⟩

/-! ## `reset`: the gate takes the pull request as the event carries it -/

def wholesale : State → PullRequestEvent → PullRequest := fun _ p => p.pullRequest

/-- The gate before this change also told the merger nothing off implementing. -/
def tellNothing : Stepping → Nat → Stepping := fun st _ => st

theorem fires_reset :
    (stepWith wholesale tellNothing (merging true) newWork).1.pullRequest.approval.yes = true := by
  decide +kernel

theorem refutes_reset : ¬ ResetLeavesNo (stepWith wholesale tellNothing) := fun h => by
  have e := h _ _ newWork_resets
  rw [fires_reset] at e
  cases e

theorem control_reset_here : (step (merging true) newWork).1.pullRequest.approval.yes = false := by
  decide +kernel

/-! ## `yes`: the same gate sets yes with no review -/

theorem fires_yes :
    (merging false).pullRequest.approval.yes = false ∧
      (stepWith wholesale tellNothing (merging false) mainMerge).1.pullRequest.approval.yes = true := by
  decide +kernel

theorem refutes_yes : ¬ YesOnlyByApprovingReview (stepWith wholesale tellNothing) := fun h => by
  rcases h _ _ fires_yes.1 fires_yes.2 with he | hf
  · exact absurd he.1 (by decide)
  · have hcompleted := hf.2.2.2.2.2.2.1
    exact absurd hcompleted (by decide +kernel)

theorem control_yes_here : (step (merging false) mainMerge).1.pullRequest.approval.yes = false := by
  decide +kernel

/-! ## `mainMerge`: the reset reads any new head -/

/-- The reset list with a new head alone for a change: new work or not. -/
def anyHead : State → OwnEvent → Option (String × Bool)
  | _, .change old new _ =>
    if new.head != old.head then some ("a new head", true) else none
  | _, x => resetBy x

theorem fires_mainMerge :
    (stepWith (gatePullWith anyHead) tellMerger (merging true) mainMerge).1.pullRequest.approval.yes = false := by
  decide +kernel

theorem refutes_mainMerge : ¬ MergeOfMainKeeps (stepWith (gatePullWith anyHead) tellMerger) := fun h => by
  have e := h (merging true) mainMerge rfl (by decide) rfl
  have f := fires_mainMerge
  rcases e with e | e
  · rw [e] at f
    cases f
  · exact absurd e.2.2.1 (by decide)

theorem control_mainMerge_here : (step (merging true) mainMerge).1.pullRequest.approval = (merging true).pullRequest.approval := by
  decide +kernel

/-! ## `base`: the reset reads a change of base -/

/-- The comparison design's reset list: a change of the base branch resets too. -/
def withBase : State → OwnEvent → Option (String × Bool)
  | _, .change old new work =>
    if old.base != "" && new.base != "" && new.base != old.base then some ("the pull request's base changed", false)
    else resetBy (.change old new work)
  | _, x => resetBy x

theorem fires_base :
    (stepWith (gatePullWith withBase) tellMerger (merging true) baseChange).1.pullRequest.approval.yes = false := by
  decide +kernel

theorem refutes_base : ¬ BaseChangeKeeps (stepWith (gatePullWith withBase) tellMerger) := fun h => by
  have e := h (merging true) baseChange rfl (by decide) rfl
  have f := fires_base
  rw [e] at f
  cases f

theorem control_base_here :
    (step (merging true) baseChange).1.pullRequest.approval = (merging true).pullRequest.approval := by
  decide +kernel

/-! ## `merge`: the merger is told merge on no -/

/-- The copy's writer without the approval requirement on its merge branch. -/
def tellMergerOnNo (st : Stepping) (ti : Nat) : Stepping := Id.run do
  let t := st.s.tasks.getD ti default
  let pr := st.s.pullRequest
  if standing t != Merging || pr.state != PullRequestOpen then return st
  let needsReview := rolePlace t Reviewer != 0
  if needsReview && !pr.approval.yes && pr.resetWhy == "" && t.reruns.isEmpty then return st
  let merges := t.reruns.isEmpty
  let status := if merges then "merge" else "hold"
  let told := status ++ "@" ++ pr.head
  if pr.mergerTold == told then return st
  let st := { st with s.pullRequest.mergerTold := told }
  let merger := claimOf st.s t t.«at»
  if merger == "" then return st
  let words :=
    if merges then
      if needsReview then mergeMayWords pr pr.head
      else s!"No stale step remains for pull request {prName pr.repo pr.number}: merge head {pr.head} only."
    else mergeHoldWords pr (holdWhy pr t)
  return (emit st { (default : Effect) with
    kind := EffectRoleMessage, message := { «to» := merger, role := Merger, body := words } }).2

def resetAtMerge : State := { merging false with pullRequest.resetWhy := "the reviewer requested changes" }

def mergerInput : Stepping :=
  stepping { resetAtMerge with pullRequest := gatePull resetAtMerge.pullRequest mainMerge.pullRequest }

theorem fires_merge :
    let out := tellMergerOnNo mergerInput 0
    out.s.pullRequest.mergerTold ≠ mergerInput.s.pullRequest.mergerTold ∧
      out.s.pullRequest.mergerTold = "merge@" ++ mergerInput.s.pullRequest.head ∧
      out.s.pullRequest.approval.yes = false := by
  decide +kernel

theorem refutes_merge : ¬ MergesOnlyOnYes tellMergerOnNo := fun h => by
  obtain ⟨h1, h2, h3⟩ := fires_merge
  have e := h mergerInput 0 (by decide) h1 h2
  rw [h3] at e
  cases e

/-- The control on the same state and event: the copy tells the merger to hold `h3`. -/
theorem control_merge_here :
    (step resetAtMerge mainMerge).1.pullRequest.mergerTold = "hold@h3" ∧
      (step resetAtMerge mainMerge).1.pullRequest.approval.yes = false := by
  decide +kernel

/-! ## `earlier`: the reset reads the head the round's decision approved -/

/-- The head the reviewer's decision approved, as the round's row holds it. -/
def approvedHead (s : State) : String := (s.rows.find? (·.role == Reviewer)).elim "" (·.decision.head)

/-- The comparison design's "reads an earlier approval at another commit": a change resets where its head is not the
head the round's decision approved. -/
def earlierApproval : State → OwnEvent → Option (String × Bool)
  | s, .change _ new _ =>
    if new.head != approvedHead s then some ("the head is not the head the round's decision approved", true)
    else none
  | _, x => resetBy x

theorem fires_earlier :
    approvedHead (merging true) = "h2" ∧
      (stepWith (gatePullWith earlierApproval) tellMerger (merging true) mainMerge).1.pullRequest.approval.yes =
        false := by
  decide +kernel

theorem refutes_earlier : ¬ MergeOfMainKeeps (stepWith (gatePullWith earlierApproval) tellMerger) := fun h => by
  have e := h (merging true) mainMerge rfl (by decide) rfl
  have f := fires_earlier.2
  rcases e with e | e
  · rw [e] at f
    cases f
  · exact absurd e.2.2.1 (by decide)

/-- The control on the same state and event: a merge of main away from the approved head keeps yes. -/
theorem control_earlier_here :
    (step (merging true) mainMerge).1.pullRequest.approval.yes = true := by
  decide +kernel

/-- info: 'Workflow.Faults.ApprovalBool.refutes_reset' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes_reset

end Workflow.Faults.ApprovalBool

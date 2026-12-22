import Cores.Workflow.ApprovalBool
import Cores.Workflow.Witnesses.Round

/-!
# ApprovalBool: six planted faults of the yes/no approval, each refuted, each with a control

INFRA-3570 spec v117, R13, with the owner's answer to D7, as S3's Go c2101c3a reads it. Each fault is a copy of the
implementing gate's own event (`pullRequestEvent`) with one rule broken, run as the whole step on that event
(`stepWith`); every other event is the copy's. `copy_is_pullRequestEvent` shows the unbroken copy is the copy's own
event, so each fault differs from the copy by the rule it breaks alone. Each property is the statement
`ApprovalBool.lean` proves of the copy's `step` (the `control`), refuted for the fault on a state and event the copy
passes (`control_*_here`, `decide +kernel`).

- `reset`: the gate takes the pull request as the event carries it, approval included (S1's gate before this change):
  a new commit that is no merge of main leaves yes. `ResetLeavesNo` refuses it.
- `yes`: the same gate sets yes from an event that carries yes, with no review. `YesOnlyByApprovingReview` refuses it.
- `mainMerge`: the reset reads any new head, new work or not: a merge of main resets. `MergeOfMainKeeps` refuses it.
- `base`: the reset reads a change of base (the comparison design's list): a change of base resets. `BaseChangeKeeps`
  refuses it.
- `merge`: the merger is told merge whatever the approval reads (it drops `approval.yes` from `merges`), on a line with
  a reviewer's step: a merge on no. `MergesOnlyOnYes` refuses it.
- `earlier`: the old "reads an earlier approval at another commit": the reset reads whether the head is the head the
  round's decision approved, so a merge of main away from that head resets. `MergeOfMainKeeps` refuses it.

c2101c3a made four of the old statements false, each restated in `ApprovalBool.lean` and shown false here on the copy's
`step` in its old text (`*Old`, `*_old_false`): a line with no reviewer's step merges on no
(`merges_only_on_yes_old_false`, Go `core/workflow/approval.go:150` and `:156`); a forward move at the merge carries a
pre-upgrade approval (`yes_only_by_review_old_false`, `merge_of_main_keeps_old_false`, `approval.go:531-550`, called at
`:512-514`); and a review where no round stands or is held, or the expiry of a deferred read, resets nothing
(`reset_reads_no_old_false`, `reset_reads_no_expiry_old_false`, `approval.go:609-623`). The plants that put back the
old behaviour are `Faults/MergerHoldsWithoutReviewer.lean`, `Faults/LegacyApprovalDropped.lean` and
`Faults/ReviewOutsideRoundDecides.lean`; the plants the restated exceptions must still refuse are
`Faults/LegacyCarryNewWork.lean` and `Faults/LegacyCarryUnread.lean`.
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
  | some (why, _) => if old.approval.yes then { pr with approval := { yes := false, head := "" }, resetWhy := why }
    else pr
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

/-- Restated for S3's Go c2101c3a (old form: `YesOnlyByApprovingReviewOld`): or the legacy carry (`LegacyCarry`). -/
def YesOnlyByApprovingReview (stepFn : State → Event → State × List Effect) : Prop :=
  ∀ s e, s.pullRequest.approval.yes = false → (stepFn s e).1.pullRequest.approval.yes = true →
    e.kind = EventPullRequest ∧ e.pullRequest.cause = CauseReview ∧
      e.pullRequest.review.state = DecisionApproved ∧ e.pullRequest.review.head ≠ "" ∧
      e.pullRequest.review.head = s.pullRequest.head ∨ LegacyCarry s e

/-- Restated for S3's Go c2101c3a (old form: `MergeOfMainKeepsOld`): or the legacy carry to yes at the head the move
starts from. -/
def MergeOfMainKeeps (stepFn : State → Event → State × List Effect) : Prop :=
  ∀ s e, e.kind = EventPullRequest → e.pullRequest.cause ≠ CauseReview → e.pullRequest.newWork = false →
    (stepFn s e).1.pullRequest.approval = s.pullRequest.approval ∨
      LegacyCarry s e ∧ (stepFn s e).1.pullRequest.approval = { yes := true, head := s.pullRequest.head }

def BaseChangeKeeps (stepFn : State → Event → State × List Effect) : Prop :=
  ∀ s e, e.kind = EventPullRequest → e.pullRequest.cause ≠ CauseReview →
    e.pullRequest.pullRequest.head = s.pullRequest.head →
    (stepFn s e).1.pullRequest.approval = s.pullRequest.approval

/-- Restated for S3's Go c2101c3a (old form: `MergesOnlyOnYesOld`): or a task of the input stands on a line with no
reviewer's step. -/
def MergesOnlyOnYes (stepFn : State → Event → State × List Effect) : Prop :=
  ∀ s e, (stepFn s e).1.pullRequest.mergerTold ≠ s.pullRequest.mergerTold →
    (stepFn s e).1.pullRequest.mergerTold = "merge@" ++ (stepFn s e).1.pullRequest.head →
    (stepFn s e).1.pullRequest.approval.yes = true ∨ ∃ t ∈ s.tasks, noReviewerStep t.line

/-! ### The old texts c2101c3a made false -/

def YesOnlyByApprovingReviewOld (stepFn : State → Event → State × List Effect) : Prop :=
  ∀ s e, s.pullRequest.approval.yes = false → (stepFn s e).1.pullRequest.approval.yes = true →
    e.kind = EventPullRequest ∧ e.pullRequest.cause = CauseReview ∧
      e.pullRequest.review.state = DecisionApproved ∧ e.pullRequest.review.head ≠ "" ∧
      e.pullRequest.review.head = s.pullRequest.head

def MergeOfMainKeepsOld (stepFn : State → Event → State × List Effect) : Prop :=
  ∀ s e, e.kind = EventPullRequest → e.pullRequest.cause ≠ CauseReview → e.pullRequest.newWork = false →
    (stepFn s e).1.pullRequest.approval = s.pullRequest.approval

def MergesOnlyOnYesOld (stepFn : State → Event → State × List Effect) : Prop :=
  ∀ s e, (stepFn s e).1.pullRequest.mergerTold ≠ s.pullRequest.mergerTold →
    (stepFn s e).1.pullRequest.mergerTold = "merge@" ++ (stepFn s e).1.pullRequest.head →
    (stepFn s e).1.pullRequest.approval.yes = true

/-- `ResetEvent` before c2101c3a: no conjunct on the expiry of a deferred read, and a review reset where no round stands
or is held. -/
def ResetEventOld (s : State) (e : Event) : Prop :=
  e.kind = EventPullRequest ∧ (taskIndex s.tasks e.pullRequest.task).2 = true ∧
  ((e.pullRequest.cause ≠ CauseReview ∧ State.ownsPullRequest s e.pullRequest.pullRequest = true ∧
      (resetBy (.change s.pullRequest e.pullRequest.pullRequest e.pullRequest.newWork)).isSome = true ∧
      roundSkips s e.pullRequest = false) ∨
    (e.pullRequest.cause = CauseReview ∧ OwnReview s e.pullRequest.review ∧
      (e.pullRequest.review.state = "dismissed" ∧ e.pullRequest.review.id ≠ 0 ∨
        e.pullRequest.review.state = DecisionChangesRequested ∧
          Decides s (taskIndex s.tasks e.pullRequest.task).1 e.pullRequest.review)))

def ResetLeavesNoOld (stepFn : State → Event → State × List Effect) : Prop :=
  ∀ s e, ResetEventOld s e → (stepFn s e).1.pullRequest.approval.yes = false

theorem control_reset : ResetLeavesNo step := step_reset_reads_no
theorem control_yes : YesOnlyByApprovingReview step := step_yes_only_by_approving_review
theorem control_mainMerge : MergeOfMainKeeps step := step_merge_of_main_keeps
theorem control_base : BaseChangeKeeps step := step_base_change_keeps
theorem control_merge : MergesOnlyOnYes step := step_merges_only_on_yes

/-! ## The states and events -/

/-- The gate's own event of task `a`'s own pull request at `head` on `base`, carrying `approval` and `newWork`. -/
def gateEvent (head base : String) (approval : Approval) (newWork : Bool) : Event :=
  NewPullRequest 300 { task := "a", pullRequest := { pull head MergeStateClean with approval, base }, tells := false,
                       cause := "", newWork }

/-- Task `a` at its merge, its approval reading `yes`, the reviewer's decision approving `h2`; an approval that reads no
reset by a dismissal (`resetWhy`), so that the copy tells its merger to hold rather than nothing (since c2101c3a a
never-reset no tells nothing, Go `core/workflow/approval.go:151-155`). -/
def merging (yes : Bool) : State :=
  { atMerge (approval yes) with
    pullRequest := { (atMerge (approval yes)).pullRequest with
                     resetWhy := if yes then "" else "a review was dismissed" },
    rows := [reviewRow { (default : ReviewDecision) with state := DecisionApproved, head := "h2" }] }

/-- Task `a`'s line has a reviewer's step, at place 2: no line of the state reads `noReviewerStep`. -/
theorem merging_reviewed (yes : Bool) :
    ∀ t ∈ (merging yes).tasks, rolePlace { (default : Task) with line := t.line } Reviewer ≠ 0 := by
  cases yes <;> decide +kernel

/-- The event of a new commit that is no merge of main: `h3`, carrying the yes the record holds. -/
def newWork : Event := gateEvent "h3" "main" (approval true) true

/-- A merge of main: `h3`, no new work. -/
def mainMerge : Event := gateEvent "h3" "main" (approval true) false

/-- A change of base: the head stays `h2`, the base becomes `release`. -/
def baseChange : Event := gateEvent "h2" "release" (approval true) false

theorem newWork_resets : ResetEvent (merging true) newWork :=
  ⟨rfl, by decide, Or.inl ⟨by decide, by decide, by decide, by decide, by decide⟩⟩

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
  rcases h _ _ fires_yes.1 fires_yes.2 with ⟨-, e, -⟩ | ⟨-, -, e, -⟩
  · exact absurd e (by decide)
  · exact e rfl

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
  rcases h (merging true) mainMerge rfl (by decide) rfl with e | ⟨⟨-, -, e, -⟩, -⟩
  · have f := fires_mainMerge
    rw [e] at f
    cases f
  · exact e rfl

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

/-- The copy's `tellMerger`, telling merge whatever the approval reads. -/
def tellMergerOnNo (st : Stepping) (ti : Nat) : Stepping := Id.run do
  let t := st.s.tasks.getD ti default
  let pr := st.s.pullRequest
  if standing t != Merging || pr.state != PullRequestOpen then return st
  let merges := t.reruns.isEmpty
  let status := if merges then "merge" else "hold"
  let told := status ++ "@" ++ pr.head
  if pr.mergerTold == told then return st
  let st := { st with s.pullRequest.mergerTold := told }
  let merger := claimOf st.s t t.«at»
  if merger == "" then return st
  let words := if merges then mergeMayWords pr pr.head else mergeHoldWords pr (holdWhy pr t)
  return (emit st { (default : Effect) with
    kind := EffectRoleMessage, message := { «to» := merger, role := Merger, body := words } }).2

theorem fires_merge :
    let out := stepWith (gatePullWith fun _ => resetBy) tellMergerOnNo (merging false) mainMerge
    out.1.pullRequest.mergerTold ≠ (merging false).pullRequest.mergerTold ∧
      out.1.pullRequest.mergerTold = "merge@" ++ out.1.pullRequest.head ∧ out.1.pullRequest.approval.yes = false := by
  decide +kernel

theorem refutes_merge : ¬ MergesOnlyOnYes (stepWith (gatePullWith fun _ => resetBy) tellMergerOnNo) := fun h => by
  obtain ⟨h1, h2, h3⟩ := fires_merge
  rcases h _ _ h1 h2 with e | ⟨t, ht, hn⟩
  · rw [h3] at e
    cases e
  · exact merging_reviewed false t ht (noReviewerStep_zero hn)

/-- The control on the same state and event: the copy tells the merger to hold `h3`. -/
theorem control_merge_here :
    (step (merging false) mainMerge).1.pullRequest.mergerTold = "hold@h3" ∧
      (step (merging false) mainMerge).1.pullRequest.approval.yes = false := by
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
  rcases h (merging true) mainMerge rfl (by decide) rfl with e | ⟨⟨-, -, e, -⟩, -⟩
  · have f := fires_earlier.2
    rw [e] at f
    cases f
  · exact e rfl

/-- The control on the same state and event: a merge of main away from the approved head keeps yes. -/
theorem control_earlier_here :
    (step (merging true) mainMerge).1.pullRequest.approval.yes = true := by
  decide +kernel

/-! ## The old texts c2101c3a made false, on the copy's `step` -/

open Workflow.Rows.Fixtures (task issue run implementer)

/-- Implement (1) and merge (2): no reviewer's step. -/
def unreviewedLine : List LineStep := [implementer, merger]

/-- Task `a` at its merge on `unreviewedLine`, its own pull request open at `h2`, the approval reading no. -/
def unreviewed : State :=
  { issue [task "a" unreviewedLine 2] [run "a" 1 Implementer 1] with pullRequest := pull "h2" MergeStateClean }

/-- A reopen of task `a`'s own pull request at `head`, no new work: a change only `changeOn` reads (no review, no fact
only the round reads, not the gate's own event). -/
def reopened (head : String) : Event :=
  NewPullRequest 300 { task := "a", pullRequest := { pull head MergeStateClean with base := "main" }, tells := false,
                       cause := "reopened" }

/-- (1) c2101c3a (Go `core/workflow/approval.go:150` and `:156`): at a merge whose line has no reviewer's step the
merger is told merge with the approval reading no. -/
theorem merges_only_on_yes_old_false : ¬ MergesOnlyOnYesOld step := fun h => by
  have hx : (step unreviewed (reopened "h2")).1.pullRequest.mergerTold ≠ unreviewed.pullRequest.mergerTold ∧
      (step unreviewed (reopened "h2")).1.pullRequest.mergerTold =
        "merge@" ++ (step unreviewed (reopened "h2")).1.pullRequest.head ∧
      (step unreviewed (reopened "h2")).1.pullRequest.approval.yes = false := by
    decide +kernel
  have e := h _ _ hx.1 hx.2.1
  rw [hx.2.2] at e
  cases e

/-! ### The replacement's reset, which 08819779 put before every pull-request event

PENDING the owner's answer on the third disjunct of (3a) and of the base change: `pullRequestStep` runs
`resetForReplacement` first, whatever the event's cause (Go `core/workflow/approval.go:752-772` at 08819779), so a
task whose merge stood on a pull request a replacement replaced has its approval cleared by an event that carries no
new work and moves no head. The witnesses below show the two old texts false on that task; the restated forms are
`MergeOfMainKeeps` and `BaseChangeKeeps` with "or the event's task holds a replacement at its merge, and the approval
then reads no". -/

/-- Task `a` at its merge (place 3 of `Witnesses/Round.line`), the approval reading yes, its own pull request
`acme/app#7` the replacement of `acme/app#5`, which its merge stood on. -/
def replaced : State :=
  { atMerge (approval true) with
    tasks := [{ task "a" line 3 with pullRepo := "acme/app", pullNumber := 7, pullState := PullRequestOpen,
                pullHead := "h2", mergePull := 5, mergePullHead := "h1" }] }

/-- A reopen of the replacement at the head it stands at: no new work, no head move. -/
def reopenedSame : Event :=
  NewPullRequest 300 { task := "a", pullRequest := { pull "h2" MergeStateClean with base := "main" }, tells := false,
                       cause := "reopened" }

/-- (3a) PENDING: the old text is false of the copy at 08819779: the replacement's reset clears the approval of an
event that carries no new work. -/
theorem merge_of_main_keeps_replaced_false : ¬ MergeOfMainKeepsOld step := fun h => by
  have e := h replaced reopenedSame rfl (by decide) rfl
  have f : (step replaced reopenedSame).1.pullRequest.approval ≠ replaced.pullRequest.approval := by
    decide +kernel
  exact f e

/-- The base change's old text, false on the same task: the head stands and the approval still clears. -/
theorem base_change_keeps_replaced_false :
    ¬ ∀ s e, e.kind = EventPullRequest → e.pullRequest.cause ≠ CauseReview →
      e.pullRequest.pullRequest.head = s.pullRequest.head →
      (step s e).1.pullRequest.approval = s.pullRequest.approval := fun h => by
  have e := h replaced reopenedSame rfl (by decide) rfl
  have f : (step replaced reopenedSame).1.pullRequest.approval ≠ replaced.pullRequest.approval := by
    decide +kernel
  exact f e

/-- The control on that state: the copy's reset clears the approval and names why. -/
theorem control_replaced_here :
    (step replaced reopenedSame).1.pullRequest.approval = { yes := false, head := "" } ∧
      (step replaced reopenedSame).1.pullRequest.resetWhy = replacedWhy (replaced.tasks.getD 0 default) := by
  decide +kernel

/-- PENDING with the same ruling: the settle resets a replacement at the task's merge too (`oweCarriedReruns`, Go
`core/workflow/approval.go:296-340` at 08819779), so an event that is no pull-request event no longer keeps the
approval. This is the case of `ApprovalKept.step_kept_off_pull`'s and `step_approval_kept_off_pull`'s restatement. -/
theorem settle_keeps_replaced_false :
    ¬ ∀ s e, e.kind ≠ EventPullRequest → (step s e).1.pullRequest.approval = s.pullRequest.approval := fun h => by
  have e := h replaced (NewSettle 300) (by decide)
  have f : (step replaced (NewSettle 300)).1.pullRequest.approval ≠ replaced.pullRequest.approval := by
    decide +kernel
  exact f e

/-- The control: the copy's settle clears that approval, and keeps one of a task with no replacement. -/
theorem control_settle_replaced_here :
    (step replaced (NewSettle 300)).1.pullRequest.approval = { yes := false, head := "" } ∧
      (step (merging true) (NewSettle 300)).1.pullRequest.approval = (merging true).pullRequest.approval := by
  decide +kernel

/-- A person's approval of `head` on the reviewer's row. -/
def approvedAt (head : String) : ReviewDecision :=
  { (default : ReviewDecision) with state := DecisionApproved, head, person := true }

/-- Task `a` at its merge with no saved approval (a pre-upgrade task), the reviewer's row approving `h2`. -/
def legacy : State := withRow (atMerge (approval false)) (approvedAt "h2")

/-- (2b) c2101c3a (Go `core/workflow/approval.go:531-550`, called at `:512-514`): a forward move at the merge carries
the pre-upgrade approval to yes, with no review. -/
theorem yes_only_by_review_old_false : ¬ YesOnlyByApprovingReviewOld step := fun h => by
  have hx : legacy.pullRequest.approval.yes = false ∧
      (step legacy (reopened "h3")).1.pullRequest.approval.yes = true := by
    decide +kernel
  exact absurd (h _ _ hx.1 hx.2).2.1 (by decide)

/-- (3a) c2101c3a: the same forward move, no new work, changes the approval. -/
theorem merge_of_main_keeps_old_false : ¬ MergeOfMainKeepsOld step := fun h => by
  have e := h legacy (reopened "h3") rfl (by decide) rfl
  have f : (step legacy (reopened "h3")).1.pullRequest.approval ≠ legacy.pullRequest.approval := by
    decide +kernel
  exact f e

/-- The control on that state and event: the copy's move is the legacy carry, and it reads yes at `h2`. -/
theorem control_carry_here :
    LegacyCarry legacy (reopened "h3") ∧
      (step legacy (reopened "h3")).1.pullRequest.approval = { yes := true, head := "h2" } := by
  refine ⟨?_, by decide +kernel⟩
  unfold LegacyCarry
  decide +kernel

/-- A dismissal of the review App's review 11 of task `a`'s own pull request. -/
def dismissal : Event := reviewEvent (appReview "dismissed" 1) MergeStateClean

/-- (2) c2101c3a (Go `core/workflow/approval.go:621-623`): a dismissal where no round stands or is held (task `a` at its
merge) resets nothing. -/
theorem reset_reads_no_old_false : ¬ ResetLeavesNoOld step := fun h => by
  have hR : ResetEventOld (merging true) dismissal :=
    ⟨rfl, by decide, Or.inr ⟨rfl, ⟨by decide, rfl, rfl⟩, Or.inl ⟨rfl, by decide⟩⟩⟩
  have hx : (step (merging true) dismissal).1.pullRequest.approval.yes = true := by
    decide +kernel
  have e := h _ _ hR
  rw [hx] at e
  cases e

/-- The expiry of a deferred merge-state read of task `a`'s own pull request, carrying new work at `h3`. -/
def expiry : Event :=
  NewPullRequest 300 { task := "a", pullRequest := { pull "h3" MergeStateClean with base := "main" }, tells := false,
                       cause := CauseDeferredReviewExpired, newWork := true }

/-- (2) c2101c3a (Go `core/workflow/approval.go:609-616`): the expiry of a deferred read resets nothing, whatever the
pull request it carries. -/
theorem reset_reads_no_expiry_old_false : ¬ ResetLeavesNoOld step := fun h => by
  have hR : ResetEventOld (merging true) expiry :=
    ⟨rfl, by decide, Or.inl ⟨by decide, by decide, by decide, by decide⟩⟩
  have hx : (step (merging true) expiry).1.pullRequest.approval.yes = true := by
    decide +kernel
  have e := h _ _ hR
  rw [hx] at e
  cases e

/-- info: 'Workflow.Faults.ApprovalBool.refutes_reset' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes_reset
/-- info: 'Workflow.Faults.ApprovalBool.refutes_merge' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes_merge
/--
info: 'Workflow.Faults.ApprovalBool.merges_only_on_yes_old_false' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms merges_only_on_yes_old_false
/--
info: 'Workflow.Faults.ApprovalBool.yes_only_by_review_old_false' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms yes_only_by_review_old_false
/--
info: 'Workflow.Faults.ApprovalBool.merge_of_main_keeps_old_false' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms merge_of_main_keeps_old_false
/-- info: 'Workflow.Faults.ApprovalBool.control_carry_here' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control_carry_here
/-- info: 'Workflow.Faults.ApprovalBool.reset_reads_no_old_false' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms reset_reads_no_old_false
/--
info: 'Workflow.Faults.ApprovalBool.reset_reads_no_expiry_old_false' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms reset_reads_no_expiry_old_false
/--
info: 'Workflow.Faults.ApprovalBool.merge_of_main_keeps_replaced_false' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms merge_of_main_keeps_replaced_false
/--
info: 'Workflow.Faults.ApprovalBool.base_change_keeps_replaced_false' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms base_change_keeps_replaced_false
/--
info: 'Workflow.Faults.ApprovalBool.control_replaced_here' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms control_replaced_here
/--
info: 'Workflow.Faults.ApprovalBool.settle_keeps_replaced_false' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms settle_keeps_replaced_false
/--
info: 'Workflow.Faults.ApprovalBool.control_settle_replaced_here' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms control_settle_replaced_here

end Workflow.Faults.ApprovalBool

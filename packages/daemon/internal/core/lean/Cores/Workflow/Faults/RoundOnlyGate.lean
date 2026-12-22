import Cores.Workflow.HeldCompletion
import Cores.Workflow.Witnesses.Round

/-!
# RoundOnlyGate: every fact but a review is the implementing gate's, and every fact reaches the round

The planted fault of `roundEvent` before CoreDeletions-2's 9025f0e6, 8b3e3a2f and bd5c72a4 (Go `roundEvent`,
`core/workflow/approval.go:699` at fa84a527): at implementing every cause but a review went to the implementing gate
(`pullRequestEvent`), and elsewhere every cause reached `changeOn` and the round. S3 raises the widened event at every
fact, so GitHub's merge-state answer of the daemon's start read moved a held implementer on to testing (Go
`TestTheReadRecordsAnOpenPullRequestWhoseOpenedHasNotArrived`, `daemon/pull_request_reads_test.go:358` at 1d26d7c0), and
a merge-state read of a merging head told the merger the head it may merge (Go
`TestABasePushOrAStartReadReadsAMergingHeadOnce`, `daemon/merge_state_reads_test.go:702`). Main's engine raised the core
no event of a merge-state answer, a failed read, a draft flag alone or a push: its round read them where it stood
(`roundOnly`).

- `fires`: task `a` held at implementing with its implementer's completion at `h2`, its own pull request o/r#42 open at
  `h2` (`HeldCompletion.Cases`); at GitHub's merge-state answer (`CauseMergeState`) and at a push (`CausePush`) the old
  rule moves `a` on to testing (3) and owes the tester; and task `a` at its merge with the approval yes
  (`Witnesses.Round.atMerge`): at a merge-state read the old rule tells the merger it may merge `h2`.
- `refutes`, `refutes_push`, `refutes_merging`: the old rule breaks `HeldCompletion.RoundOnlyKeeps` at each.
- `control`: the copy meets it (`HeldCompletion.round_only_keeps`); `control_here`: on the same states and facts the
  copy keeps the state and emits nothing, and at the implementing gate's own fact (a `synchronize` at `h2`) it still
  moves `a` on to testing.
-/

namespace Workflow.Faults.RoundOnlyGate

open Workflow Workflow.HeldCompletion

/-- The copy's `roundEvent` before 9025f0e6: no fact only the round reads is told apart (`roundOnly`); the rest as the
merged copy's (the expiry of a deferred merge-state read through `deferredReviewExpired`, 08819779, and a review outside
a standing or held round changing nothing). -/
def roundEventOld (s : State) («at» : Core.Time) (p : PullRequestEvent) : State × List Effect := Id.run do
  let (ti, found) := taskIndex s.tasks p.task
  if !found then return (s, [])
  let t := s.tasks.getD ti default
  if p.cause == CauseDeferredReviewExpired then
    let st := deferredReviewExpired { s, effects := [], «at» } t p.pullRequest «at»
    return (st.s, st.effects)
  if p.cause == CauseReview && !roundStands t && !roundHeld t then return (s, [])
  if standing t == Implementing && p.cause != CauseReview then
    return pullRequestEvent s «at» p
  let row := rowAt s.rows t.id (rolePlace t Reviewer) Reviewer
  let answered := p.cause == CauseReview && p.review.byApp && !s.pullRequest.commentReviews &&
    p.review.claim == Workflow.reviewerClaim s t && p.review.claim != "" && p.review.submitted != 0 &&
    (row.completed == 0 || p.review.submitted > row.completed + answerSkew)
  let st : Stepping := { s, effects := [], «at» }
  let st := if p.cause == CauseReview then reviewOn st ti p.review else changeOn st ti p
  let by_ := if p.cause == CauseReview then (if answered then byAnswer else byOtherReview) else p.cause
  let st := if onMain t && stepsPassed t then st else roundAfter st ti by_
  return (st.s, st.effects)

/-- The copy's `step`, with each widened pull request event through the planted `roundEventOld`. -/
def stepOld (s : State) (e : Event) : State × List Effect :=
  if e.kind == EventPullRequest && e.pullRequest.cause != "" then
    let selected := taskIndex s.tasks e.pullRequest.task
    let st : Stepping := { s, effects := [], «at» := e.«at» }
    let st := if selected.2 then resetForReplacement st selected.1 else st
    let out := roundEventOld st.s e.«at» e.pullRequest
    (out.1, st.effects ++ out.2)
  else Workflow.step s e

/-- Task `a` held at implementing (2) with its implementer's completion at `h2`, its own pull request o/r#42 open at
`h2`. -/
def heldOpen : State := Cases.atPullRequest Cases.held (Cases.openAt "h2")

/-- The fact `cause` of `a`'s own pull request o/r#42, open at `h2`. -/
def heldFact (cause : String) : PullRequestEvent :=
  { task := "a", tells := false, pullRequest := Cases.openAt "h2", cause }

/-- Task `a` at its merge (3), its own pull request acme/app#7 open at `h2` on `main` with the approval yes. -/
def merging : State := Witnesses.Round.atMerge (Witnesses.Round.approval true)

/-- Acme/app#7 open at `h2` on `main` with the approval yes, as `merging` holds it. -/
def mergingPull : PullRequest := (Witnesses.Round.atMerge (Witnesses.Round.approval true)).pullRequest

/-- GitHub's merge-state answer for acme/app#7 at `h2`. -/
def mergeRead : PullRequestEvent :=
  { task := "a", tells := false, cause := CauseMergeState, pullRequest := mergingPull }

/-- What the old rule does at the fact `p` of the task at index 0 of `s`: `p` names it, its cause is one only the round
reads, its round neither stands nor is held, and the old rule changes the state or emits an effect. -/
def Fires (s : State) (p : PullRequestEvent) : Prop :=
  PullRequestRules.namedTask s p = some 0 ∧ roundOnly p.cause = true ∧
    roundStands (s.tasks.getD 0 default) = false ∧ roundHeld (s.tasks.getD 0 default) = false ∧
    stepOld s (NewPullRequest 300 p) ≠ (s, [])

instance (s : State) (p : PullRequestEvent) : Decidable (Fires s p) := by unfold Fires; infer_instance

/-- The fault fires: at implementing the old rule takes GitHub's merge-state answer and a push for the gate's event and
moves the held `a` on to testing, owing the tester; at the merge it tells the merger it may merge `h2`. In each case
`a` is the task the event names, the cause is one only the round reads, and `a`'s round neither stands nor is held. -/
theorem fires :
    Fires heldOpen (heldFact CauseMergeState) ∧
    (stepOld heldOpen (NewPullRequest 300 (heldFact CauseMergeState))).1.tasks.map (·.«at») = [3] ∧
    Cases.owedPlaces (stepOld heldOpen (NewPullRequest 300 (heldFact CauseMergeState))) = [("a", 3)] ∧
    Fires heldOpen (heldFact CausePush) ∧
    (stepOld heldOpen (NewPullRequest 300 (heldFact CausePush))).1.tasks.map (·.«at») = [3] ∧
    Fires merging mergeRead ∧
    (stepOld merging (NewPullRequest 300 mergeRead)).2.map (fun f => (f.kind, f.message.role)) =
      [(EffectRoleMessage, Merger)] := by
  decide +kernel

/-- A plant that fires at some state and fact breaks `RoundOnlyKeeps`, where the fact's task holds no replacement at
its merge (`RoundOnlyKeeps`' premise since 08819779). -/
theorem refutes_of {s : State} {p : PullRequestEvent} (h : Fires s p)
    (hr : replacedAtMerge (s.tasks.getD 0 default) = false) : ¬ RoundOnlyKeeps stepOld :=
  fun hk => h.2.2.2.2 (hk s 300 p 0 h.1 h.2.1 h.2.2.1 h.2.2.2.1 hr)

/-- CLOSED: at GitHub's merge-state answer the old rule moves the held implementer on (Go 9025f0e6). -/
theorem refutes : ¬ RoundOnlyKeeps stepOld := refutes_of fires.1 (by decide +kernel)

/-- CLOSED: at a push the old rule moves the held implementer on (Go bd5c72a4). -/
theorem refutes_push : ¬ RoundOnlyKeeps stepOld := refutes_of fires.2.2.2.1 (by decide +kernel)

/-- CLOSED: at a merge-state read of a merging head the old rule tells the merger (Go 8b3e3a2f). -/
theorem refutes_merging : ¬ RoundOnlyKeeps stepOld := refutes_of fires.2.2.2.2.2.1 (by decide +kernel)

/-- The control: the copy meets `RoundOnlyKeeps` (`round_only_keeps`). -/
theorem control : RoundOnlyKeeps step := round_only_keeps

/-- The control on the same states and facts: the copy keeps each state and emits nothing; the implementing gate's own
fact, a `synchronize` at `h2`, still moves `a` on to testing and owes the tester. -/
theorem control_here :
    step heldOpen (NewPullRequest 300 (heldFact CauseMergeState)) = (heldOpen, []) ∧
    step heldOpen (NewPullRequest 300 (heldFact CausePush)) = (heldOpen, []) ∧
    step heldOpen (NewPullRequest 300 (heldFact CauseMergeStateUnread)) = (heldOpen, []) ∧
    step heldOpen (NewPullRequest 300 (heldFact CauseDraft)) = (heldOpen, []) ∧
    step merging (NewPullRequest 300 mergeRead) = (merging, []) ∧
    (step heldOpen (NewPullRequest 300 (heldFact "synchronize"))).1.tasks.map (·.«at») = [3] ∧
    Cases.owedPlaces (step heldOpen (NewPullRequest 300 (heldFact "synchronize"))) = [("a", 3)] := by
  decide +kernel

/-- info: 'Workflow.Faults.RoundOnlyGate.fires' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms fires
/-- info: 'Workflow.Faults.RoundOnlyGate.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes
/-- info: 'Workflow.Faults.RoundOnlyGate.refutes_push' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes_push
/-- info: 'Workflow.Faults.RoundOnlyGate.refutes_merging' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes_merging
/-- info: 'Workflow.Faults.RoundOnlyGate.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control
/-- info: 'Workflow.Faults.RoundOnlyGate.control_here' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control_here

end Workflow.Faults.RoundOnlyGate

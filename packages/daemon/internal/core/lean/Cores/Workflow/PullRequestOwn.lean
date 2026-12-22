import Cores.Workflow.PullRequestRules

/-!
# S1: the core derives whether a pull request event is the task's own

Before INFRA-6532's slice S1 the engine decided Own (`ownOfTask`, `workflow/pullrequest.go`) and the core trusted the
flag the event carried (`held.go`, `if !p.Own`). Now the event carries no Own, and the core derives it from
`State.PullRequest`, the pull request the loader reads for the event's task by the engine's rule (the pull request of
the task's applicable run, else the task's own row): `State.ownsPullRequest` (`Held.lean`; Go's
`State.OwnsPullRequest`), stated from doc.go as `PullRequestRules.Own`. The comparison is identity, Repo and Number of a
held PullRequest; head, base, branch and state take no part. The event carries the row the record holds for its pull
request (workflowcore's `Events.PullRequest`), so it and `State.PullRequest` name the repository as the record does.

`OwnOnly stepFn`: a pull request event moves or tells only for the task's own pull request; at every state, an event
whose pull request is not the task's own changes nothing, the state and the effects alike. `own_only` proves that the
copy meets it, at every state and every pull request event, from `pull_request_event_rule`; `changes_only_own` is its
contrapositive. `Faults.PullRequestTrustsOwn` plants today's trust of the flag and is refuted by it.

The table cases are the Go note's (`one-decider-s1-for-go.md`), each kernel-checked on `ownHeld`: task `a` held in
implementing with its implementer's completion at `h9`, its own pull request `acme/widgets#7` open at `h2`.
-/

namespace Workflow.PullRequestOwn

open PullRequestRules

def linkedAfter (linked : List PullRequest) (pr : PullRequest) : List PullRequest :=
  let (li, found) := linkedIndex linked pr.repo pr.number
  if !found then linked
  else
    let old := linked.getD li default
    let pr := { pr with decision := old.decision, seenAt := old.seenAt, seenId := old.seenId }
    let pr := if pr.decision.state != "" && !approvalStands pr false pr.decision.head then
      { pr with decision := takenBack pr.decision } else pr
    linked.set li pr

/-- A foreign observation can only update its linked pull request (`core/workflow/approval.go:514` onward). -/
theorem changeOn_foreign (st : Stepping) (ti : Nat) (p : PullRequestEvent)
    (hn : State.ownsPullRequest st.s p.pullRequest = false) :
    changeOn st ti p = { st with s := { st.s with linked := linkedAfter st.s.linked p.pullRequest } } := by
  unfold changeOn linkedAfter
  simp only [hn, Bool.and_false, Bool.false_eq_true, ↓reduceIte]
  cases linkedIndex st.s.linked p.pullRequest.repo p.pullRequest.number with
  | mk li found => cases found <;> rfl

/-- A non-review pull request event first checks for a replacement already loaded for the task. -/
def replacementPrefix (s : State) («at» : Core.Time) (p : PullRequestEvent) : Stepping :=
  let st : Stepping := { s, effects := [], «at» }
  match taskIndex s.tasks p.task with
  | (ti, true) => (resetForReplacement st ti).2
  | (_, false) => st

/-- A foreign event cannot move the implementing gate. It can first reset the loaded own replacement.
Named observations then run the round's expiry, verification and linked-read paths. A raw review does neither
(`core/workflow/approval.go:692–709`). -/
def OwnOnly (stepFn : State → Event → State × List Effect) : Prop :=
  ∀ (s : State) (e : Event), e.kind = EventPullRequest → ¬ Own s e.pullRequest →
    let p := e.pullRequest
    let base := replacementPrefix s e.«at» p
    (p.cause = CauseReview → stepFn s e = (s, [])) ∧
    (p.cause = "" → stepFn s e = (base.s, base.effects)) ∧
    (p.cause ≠ CauseReview → p.cause ≠ "" →
      let next := roundEvent base.s e.«at» p
      stepFn s e = (next.1, base.effects ++ next.2))

theorem own_only : OwnOnly step := fun s e hk hn => by
  have hstep : step s e = pullRequestStep s e.«at» e.pullRequest := by
    simp [step, hk, EventPullRequest, EventReport, EventDelivered]
  have hb : s.ownsPullRequest e.pullRequest.pullRequest = false := by
    cases he : s.ownsPullRequest e.pullRequest.pullRequest
    · rfl
    · exact (hn ((own_iff _ _).mpr he)).elim
  refine ⟨fun hr => ?_, fun hg => ?_, fun hr hg => ?_⟩
  · simp [hstep, pullRequestStep, hr]
  · have hOwn : (replacementPrefix s e.«at» e.pullRequest).s.ownsPullRequest e.pullRequest.pullRequest = false := by
      unfold replacementPrefix
      split
      · -- The explicit bound replacement can change approval, never the stored pull identity.
        rename_i ti ht
        unfold resetForReplacement
        simp only [Id.run_pure, Id.run_bind]
        repeat' split <;> simp_all only [State.ownsPullRequest]
      · exact hb
    rw [hstep]
    simp only [pullRequestStep, hg, beq_self_eq_true, ↓reduceIte]
    change ((pullRequestEvent (replacementPrefix s e.«at» e.pullRequest).s e.«at» e.pullRequest).1,
      (replacementPrefix s e.«at» e.pullRequest).effects ++
        (pullRequestEvent (replacementPrefix s e.«at» e.pullRequest).s e.«at» e.pullRequest).2) = _
    unfold pullRequestEvent
    simp [hOwn]
  · rw [hstep]
    simp only [pullRequestStep, show (e.pullRequest.cause == CauseReview) = false by simpa using hr,
      show (e.pullRequest.cause == "") = false by simpa using hg, Bool.false_eq_true, ↓reduceIte]
    rfl

theorem changes_only_own (s : State) (e : Event) (hk : e.kind = EventPullRequest)
    (foreign : ¬ Own s e.pullRequest) (gate : e.pullRequest.cause = "") :
    step s e = ((replacementPrefix s e.«at» e.pullRequest).s, (replacementPrefix s e.«at» e.pullRequest).effects) :=
  (own_only s e hk foreign).2.1 gate

/-! ## The table: the Go note's cases -/

/-- `held` with its own pull request named: `acme/widgets#7`, open at `h2`. -/
def ownHeld : State := { held with pullRequest := { held.pullRequest with repo := "acme/widgets", number := 7 } }

/-- Task `a`'s pull request event of `pr`. -/
def pullOf (pr : PullRequest) (tells : Bool) : Event := NewPullRequest 300 { task := "a", tells, pullRequest := pr }

/-- Task `a`'s own pull request at `head`. -/
def ownAt (head : String) : PullRequest := { ownHeld.pullRequest with head }

/-- Another number of the same repository, `acme/widgets#8`, at the completion's head. -/
def foreignNumber : Event := pullOf { ownAt "h9" with number := 8 } true

/-- The same number of another repository, `other/widgets#7`, at the completion's head. -/
def foreignRepo : Event := pullOf { ownAt "h9" with repo := "other/widgets" } true

/-- Own, at the completion's head: task `a` moves from implementing (2) to testing (3), the tester is owed with its
open, Owner is told phase-finished, the implementer's run ends, and PullRequest becomes the event's. -/
theorem case_own :
    Own ownHeld (pullOf (ownAt "h9") false).pullRequest ∧
    (step ownHeld (pullOf (ownAt "h9") false)).1.tasks.map (·.«at») = [3] ∧
    (step ownHeld (pullOf (ownAt "h9") false)).2.map (·.kind) =
      [EffectOweTask, EffectOpen, EffectNotice, EffectEndStep] ∧
    (step ownHeld (pullOf (ownAt "h9") false)).1.pullRequest = ownAt "h9" := by
  decide +kernel

/-- Foreign number: another pull request of the repository, at the completion's head and told, is not Own and
changes nothing; today's trust of a wrong flag moves the task (`Faults.PullRequestTrustsOwn`). -/
theorem case_foreign_number :
    ¬ Own ownHeld foreignNumber.pullRequest ∧ step ownHeld foreignNumber = (ownHeld, []) := by
  decide +kernel

/-- Foreign repository: the same number in another repository (a linked pull request) is not Own and changes nothing.
The core compares the spelling it is given, so a renamed repository's own pull request is Own because the event carries
the record's row and so the record's spelling (workflowcore's `Events.PullRequest`, the Go note's rename case). -/
theorem case_foreign_repo :
    ¬ Own ownHeld foreignRepo.pullRequest ∧ step ownHeld foreignRepo = (ownHeld, []) := by
  decide +kernel

/-- Stale head, told: the task's own pull request at another head than the completion's is Own; task `a` stays at
implementing (2), Owner is told the pull request is missing, and PullRequest becomes the event's. -/
theorem case_stale_head :
    Own ownHeld (pullOf (ownAt "h7") true).pullRequest ∧
    (step ownHeld (pullOf (ownAt "h7") true)).1.tasks.map (·.«at») = [2] ∧
    (step ownHeld (pullOf (ownAt "h7") true)).2.map (fun f => (f.kind, f.notice.kind)) =
      [(EffectNotice, NoticePullRequestMissing)] ∧
    (step ownHeld (pullOf (ownAt "h7") true)).1.pullRequest = ownAt "h7" := by
  decide +kernel

/-- Stale head, not told: Own; PullRequest becomes the event's and nothing more changes. -/
theorem case_stale_head_untold :
    Own ownHeld (pullOf (ownAt "h7") false).pullRequest ∧
    step ownHeld (pullOf (ownAt "h7") false) = ({ ownHeld with pullRequest := ownAt "h7" }, []) := by
  decide +kernel

/-- Closed: the task's own pull request closed at the completion's head is Own; it can change no more, so it ends the
hold as the refusal the completion would have had (LEGION 2026-12-18 17:48Z, `PullRequestRules.refused`): the
implementer is owed again with its start opened, and the held run ends. -/
theorem case_closed :
    Own ownHeld (pullOf { ownAt "h9" with state := PullRequestClosed } true).pullRequest ∧
    step ownHeld (pullOf { ownAt "h9" with state := PullRequestClosed } true) =
      refused ownHeld 300 (pullOf { ownAt "h9" with state := PullRequestClosed } true).pullRequest 0
        (ownHeld.tasks.getD 0 default) (stepRow ownHeld (ownHeld.tasks.getD 0 default)) ∧
    (step ownHeld (pullOf { ownAt "h9" with state := PullRequestClosed } true)).2.map (·.kind) =
      [EffectOweTask, EffectOpen, EffectEndStep] := by
  decide +kernel

/-- None recorded: where the state holds no pull request of the task (PullRequest's State empty), no event is Own, not
even one with PullRequest's zero Repo and Number; it changes nothing (the engine's `ownOfTask` answers false where the
task has no pull request). -/
theorem case_none_recorded :
    ¬ Own { ownHeld with pullRequest := default }
      (pullOf { (default : PullRequest) with state := PullRequestOpen, head := "h9" } true).pullRequest ∧
    step { ownHeld with pullRequest := default }
        (pullOf { (default : PullRequest) with state := PullRequestOpen, head := "h9" } true) =
      ({ ownHeld with pullRequest := default }, []) := by
  decide +kernel

/-- info: 'Workflow.PullRequestOwn.own_only' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms own_only
/-- info: 'Workflow.PullRequestOwn.changes_only_own' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms changes_only_own
/-- info: 'Workflow.PullRequestOwn.case_own' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms case_own
/-- info: 'Workflow.PullRequestOwn.case_foreign_number' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms case_foreign_number
/-- info: 'Workflow.PullRequestOwn.case_foreign_repo' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms case_foreign_repo
/-- info: 'Workflow.PullRequestOwn.case_stale_head' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms case_stale_head
/--
info: 'Workflow.PullRequestOwn.case_stale_head_untold' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms case_stale_head_untold
/-- info: 'Workflow.PullRequestOwn.case_closed' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms case_closed
/-- info: 'Workflow.PullRequestOwn.case_none_recorded' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms case_none_recorded

end Workflow.PullRequestOwn

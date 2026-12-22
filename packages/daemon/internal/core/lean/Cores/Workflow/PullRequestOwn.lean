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

`OwnOnly stepFn`: a pull request event of a pull request that is not the task's own changes nothing, the state and the
effects alike, but what the decided rules of S3 make of it, each named: on S1's own domain, the implementing gate's own
event (no `cause`), it changes nothing, as S1 stated; a change of a linked pull request (a `cause` other than `review`)
writes only `Linked` (`linkedAfter`, N5), then the round settles (`roundAfter`, INFRA-3570 spec v109, R27: "a pull
request of task T changed as the round reads it"), and changes nothing at all while the task stands at implementing; a
review is the round's review cause (`roundEvent`'s `reviewOn`, LEGION's Q5), whose guarantees `Round.lean` states. Since
INFRA-3570 spec v117, R13, with the owner's answer to D7, no read of new commits answers: the forward cause is gone with
the comparison. `own_only` proves that the copy meets it, at every state and every pull request event;
`changes_only_own` is its contrapositive on S1's domain. `Faults.PullRequestTrustsOwn` plants today's trust of the flag
and is refuted by it.

The table cases are the Go note's (`one-decider-s1-for-go.md`), each kernel-checked on `ownHeld`: task `a` held in
implementing with its implementer's completion at `h9`, its own pull request `acme/widgets#7` open at `h2`.
-/

namespace Workflow.PullRequestOwn

open PullRequestRules

/-- N5 (LEGION, 2026-12-17 23:05Z; INFRA-3570 spec v109, R27, "Linked pull requests"): a change of a linked pull
request takes its place among `Linked`, its decision and the reviews the core consumed kept, and its decision taken back
where it no longer stands at the head; a pull request `Linked` does not hold changes nothing. -/
def linkedAfter (linked : List PullRequest) (pr : PullRequest) : List PullRequest :=
  let (li, found) := linkedIndex linked pr.repo pr.number
  if !found then linked
  else
    let old := linked.getD li default
    let pr := { pr with decision := old.decision, seenAt := old.seenAt, seenId := old.seenId }
    let pr := if pr.decision.state != "" && !approvalStands pr false pr.decision.head then
      { pr with decision := takenBack pr.decision } else pr
    linked.set li pr

/-- The round of the task at `ti` settles after the fact `by_`, from the stepping `st` (`roundAfter`), except for a
passed task whose work is on main, which nothing moves (S1's guard, LEGION 2026-12-17 22:52Z). -/
def settled (st : Stepping) (ti : Nat) (by_ : String) : State × List Effect :=
  let t := st.s.tasks.getD ti default
  let st := if onMain t && stepsPassed t then st else roundAfter st ti by_
  (st.s, st.effects)

/-- The expiry at `at` of the deferred merge-state read `t`'s reviewer's row holds on `pr` (Go `deferredReviewExpired`,
`core/workflow/review.go:461-480` at 08819779; `roundEvent`, `approval.go:718-722`): where the tree does not linger and
the row holds that wait (`deferredFor`), the expiry ends it (`withoutDeferred`, a write of that row alone), wherever the
task stands, and tells the owner why the round stands stuck where it does (`tellStuck`); else nothing changes. -/
def expired (s : State) («at» : Core.Time) (t : Task) (pr : PullRequest) : State × List Effect :=
  let st := deferredReviewExpired { s, effects := [], «at» } t pr «at»
  (st.s, st.effects)

/-- A pull request event of a pull request that is not the task's own (`¬ PullRequestRules.Own`) changes nothing but
what S3's decided rules make of it:
- S1's rule on its own domain, the implementing gate's own event (`cause = ""`): nothing changes (S1, unchanged);
- a change of another pull request (a `cause` other than `review` and other than the expiry of a deferred merge-state
  read): nothing changes where the task is not found, where the change is one only the round reads and the task's round
  neither stands nor is held (`roundSkips`, Go 8b3e3a2f), or where the task stands at implementing (S1's gate); else the
  state's one write is `Linked` (`linkedAfter`, N5), and then the round settles (`settled`, R27), except for a passed
  task whose work is on main (S1's guard);
- a review (`cause = review`): the round's review cause (`roundEvent`, whose `reviewOn` LEGION's Q5 decides);
- the expiry of a deferred merge-state read (`cause = deferred_review_expired`): where the task is found, the expiry of
  the wait its reviewer's row holds on the event's pull request (`expired`: the row's wait ends and the owner is told
  why a stuck round stands stuck, no task moves); else nothing changes.
Restated from S3's, whose forward cause (`cause = forward`, the comparison's answer) is gone with the comparison
(INFRA-3570 spec v117, R13; the owner's answer to D7): every word but `review` is now a change, a stronger statement.
Restated for Go 8b3e3a2f (old form: the change clause's condition without `roundSkips`). Restated for S3's Go c2101c3a
(old form: the change clause without its premise `cause ≠ CauseDeferredReviewExpired`, and no expiry clause): c2101c3a
makes the old form false, since the expiry tells the owner and settles no round (`Faults/ExpiryActsAsChange.lean`
plants the expiry read as a change). Restated for Go 08819779 (old form of the expiry clause: where the tree does not
linger and the task's round stands, the owner told on the row as it is, `tellDeferredReviewExpired`, and the row kept):
08819779 makes that form false, since the expiry ends the row's wait wherever the task stands
(`Faults/ExpiryKeepsWait.lean` plants the kept wait). Restated for Go 08819779 (old form: no premise on a replacement):
every pull request event first applies the replacement rule to its task (`PullRequestRules.replacedPrefix`), which
reads the state's pull request and the task and none of the event's, and so changes a task that holds a replacement at
its merge whatever pull request the event names; the guarantee is stated where the event's task holds none
(`Faults/ReplacementInherits.lean`). -/
def OwnOnly (stepFn : State → Event → State × List Effect) : Prop :=
  ∀ (s : State) (e : Event), e.kind = EventPullRequest → ¬ Own s e.pullRequest →
    replacedAtMerge (s.tasks.getD (taskIndex s.tasks e.pullRequest.task).1 default) = false →
    (e.pullRequest.cause = "" → stepFn s e = (s, [])) ∧
    (e.pullRequest.cause ≠ "" → e.pullRequest.cause ≠ CauseReview →
      e.pullRequest.cause ≠ CauseDeferredReviewExpired →
      stepFn s e =
        if !(taskIndex s.tasks e.pullRequest.task).2 || roundSkips s e.pullRequest ||
            standing (s.tasks.getD (taskIndex s.tasks e.pullRequest.task).1 default) == Implementing then (s, [])
        else settled { s := { s with linked := linkedAfter s.linked e.pullRequest.pullRequest }, effects := [],
                       «at» := e.«at» } (taskIndex s.tasks e.pullRequest.task).1 e.pullRequest.cause) ∧
    (e.pullRequest.cause = CauseReview → stepFn s e = roundEvent s e.«at» e.pullRequest) ∧
    (e.pullRequest.cause = CauseDeferredReviewExpired →
      stepFn s e =
        if !(taskIndex s.tasks e.pullRequest.task).2 then (s, [])
        else expired s e.«at» (s.tasks.getD (taskIndex s.tasks e.pullRequest.task).1 default)
          e.pullRequest.pullRequest)

/-- `changeOn` on a pull request that is not the task's own writes only `Linked` (N5). -/
theorem changeOn_foreign (st : Stepping) (ti : Nat) (p : PullRequestEvent)
    (hn : State.ownsPullRequest st.s p.pullRequest = false) :
    changeOn st ti p = { st with s := { st.s with linked := linkedAfter st.s.linked p.pullRequest } } := by
  unfold changeOn linkedAfter
  simp only [hn, Bool.false_eq_true, ↓reduceIte]
  cases linkedIndex st.s.linked p.pullRequest.repo p.pullRequest.number with
  | mk li found => cases found <;> rfl

/-- The copy meets `OwnOnly`. -/
theorem own_only : OwnOnly step := fun s e hk hn hr0 => by
  have hb : State.ownsPullRequest s e.pullRequest.pullRequest = false := by
    simpa [PullRequestRules.own_iff] using hn
  refine ⟨fun hc => ?_, fun hc hr hx => ?_, fun hrv => ?_, fun hx => ?_⟩
  · rw [pull_request_event_rule_unreplaced s e hk hc hr0]
    unfold outcome
    simp only [hn, not_false_eq_true, ↓reduceIte]
  · rw [pull_request_round_event_unreplaced s e hk hc hr0]
    unfold roundEvent settled roundSkips
    have hrb : (e.pullRequest.cause == CauseReview) = false := by simpa using hr
    have hxb : (e.pullRequest.cause == CauseDeferredReviewExpired) = false := by simpa using hx
    simp only [hrb, hxb, Bool.false_eq_true, ↓reduceIte, Bool.false_or]
    cases ht : (taskIndex s.tasks e.pullRequest.task) with
    | mk ti found =>
      cases found
      · rfl
      · simp only [Bool.not_true, Bool.false_eq_true, ↓reduceIte, Bool.false_or]
        by_cases hg : (roundOnly e.pullRequest.cause && !roundStands (s.tasks.getD ti default) &&
            !roundHeld (s.tasks.getD ti default)) = true
        · simp only [hg, Bool.true_or, ↓reduceIte, Id.run_pure]
        · have hg' : (roundOnly e.pullRequest.cause && !roundStands (s.tasks.getD ti default) &&
              !roundHeld (s.tasks.getD ti default)) = false := by simpa using hg
          simp only [hg', Bool.false_or, Bool.false_eq_true, ↓reduceIte]
          by_cases hi : (standing (s.tasks.getD ti default) == Implementing) = true
          · simp only [hi, bne, hrb, Bool.not_false, Bool.and_true, ↓reduceIte, Id.run_pure]
            try rw [PullRequestRules.pullRequestEvent_eq]
            try unfold outcome
            try simp only [hn, not_false_eq_true, ↓reduceIte]
          · simp only [hi, bne, hrb, Bool.not_false, Bool.and_true, Bool.false_eq_true,
              ↓reduceIte, Id.run_pure]
            rw [changeOn_foreign _ _ _ hb]
  · have hc : e.pullRequest.cause ≠ "" := by
      rw [hrv]; decide
    exact pull_request_round_event_unreplaced s e hk hc hr0
  · have hc : e.pullRequest.cause ≠ "" := by
      rw [hx]; decide
    rw [pull_request_round_event_unreplaced s e hk hc hr0]
    unfold roundEvent expired
    have hxb : (e.pullRequest.cause == CauseDeferredReviewExpired) = true := by simpa using hx
    simp only [hxb, ↓reduceIte]
    cases ht : (taskIndex s.tasks e.pullRequest.task) with
    | mk ti found =>
      cases found
      · rfl
      · simp only [Bool.not_true, Bool.false_eq_true, ↓reduceIte]
        rfl

/-- An implementing gate's own pull request event (no `cause`) that changes anything, the state or the effects, is of
the task's own pull request, where the event's task holds no replacement at its merge (restated for Go 08819779, as
`OwnOnly` is). -/
theorem changes_only_own (s : State) (e : Event) (hk : e.kind = EventPullRequest) (hc0 : e.pullRequest.cause = "")
    (hr : replacedAtMerge (s.tasks.getD (taskIndex s.tasks e.pullRequest.task).1 default) = false)
    (hc : step s e ≠ (s, [])) : Own s e.pullRequest :=
  if h : Own s e.pullRequest then h else absurd ((own_only s e hk h hr).1 hc0) hc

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

/-- info: 'Workflow.PullRequestOwn.changeOn_foreign' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms changeOn_foreign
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

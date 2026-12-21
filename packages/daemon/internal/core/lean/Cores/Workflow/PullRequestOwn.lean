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
effects alike, but what the decided rules of S3 make of it, each named, and then what S3b adds, each named: on S1's
own domain, the implementing gate's own event (no `cause`), its own output is nothing, as S1 stated; a change of a
linked pull request (a `cause` other than `review`) writes only `Linked` (`linkedAfter`, N5), then the round settles
(`roundAfter`, INFRA-3570 spec v109, R27: "a pull request of task T changed as the round reads it"), and changes
nothing at all while the task stands at implementing; a review is the round's review cause (`roundEvent`'s `reviewOn`,
LEGION's Q5), whose guarantees `Round.lean` states. Since INFRA-3570 spec v117, R13, with the owner's answer to D7, no
read of new commits answers: the forward cause is gone with the comparison. S3b (Go ee3ef0f9) adds, after that normal
output, the read of GitHub's merge state the fact owes (`readAsked`) and the technical suffix (`technicalAfter`, the
reconciliation of the technical reads); it sends an observation only a technical read reads (`technicalOnly`) and one
the implementing gate takes (`gateRead`) to no output of its own; and at a read of GitHub's merge state the read first
answers the deferred technical reads it decides (`answeredBy`), so S3's rule runs from the stepping that answer leaves
(`changedAfterRead`). `own_only` proves that the copy meets it, at every state and every pull request event;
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

/-- S3's rule of a change of a pull request that is not the task's own, at a read of GitHub's merge state (S3b, Go
`roundEvent`): the read's answer of the deferred technical reads it decides comes first (`answeredBy`), then S3's rule
from the stepping that answer leaves: nothing where the task is not found or stands at implementing, the answer alone
where the round skips the fact (`roundSkips`), else the one write `Linked` (`linkedAfter`, N5) and the round settles
(`settled`). -/
def changedAfterRead (s : State) («at» : Core.Time) (p : PullRequestEvent) : State × List Effect :=
  if !(taskIndex s.tasks p.task).2 then (s, [])
  else if roundSkips s p then ((answeredBy s «at» p).s, (answeredBy s «at» p).effects)
  else if standing (s.tasks.getD (taskIndex s.tasks p.task).1 default) == Implementing then (s, [])
  else settled { answeredBy s «at» p with s.linked := linkedAfter (answeredBy s «at» p).s.linked p.pullRequest }
    (taskIndex s.tasks p.task).1 p.cause

/-- A pull request event of a pull request that is not the task's own (`¬ PullRequestRules.Own`) changes nothing but
what S3's decided rules make of it, then S3b's read and technical suffix (`readAsked`, `technicalAfter`):
- S1's rule on its own domain, the implementing gate's own event (`cause = ""`): its own output is nothing (S1,
  unchanged); it owes no read (`readMergeState_gate`), so only the technical suffix follows;
- S3b's observations of no output of their own (`technicalOnly`: CI settlement, review requests, a draft observation)
  and the implementing gate's (`gateRead`: a draft observation of a synchronize, a synchronize at the head the record
  held before the fact): nothing, then the read and the suffix;
- a change of another pull request (a `cause` other than `review` and `merge_state`, word for word S3's rule): nothing
  changes where the task is not found, where the change is one only the round reads and the task's round neither
  stands nor is held (`roundSkips`, Go 8b3e3a2f), or where the task stands at implementing (S1's gate); else the state's
  one write is `Linked` (`linkedAfter`, N5), and then the round settles (`settled`, R27), except for a passed task whose
  work is on main (S1's guard); then the read and the suffix;
- a read of GitHub's merge state (`merge_state`): the same rule from the stepping the read's answer of a deferred
  technical read leaves (`changedAfterRead`, S3b), then the read and the suffix;
- a review (`cause = review`): the round's review cause (`roundEvent`, whose `reviewOn` LEGION's Q5 decides), then the
  read and the suffix.
Restated from S3's, whose forward cause (`cause = forward`, the comparison's answer) is gone with the comparison
(INFRA-3570 spec v117, R13; the owner's answer to D7). Restated for Go 8b3e3a2f (old form: the change clause's
condition without `roundSkips`). Restated for S3b (old form: `(cause = "" → stepFn s e = (s, [])) ∧ (cause ≠ "" →
cause ≠ review → stepFn s e = <the change clause's output>) ∧ (cause = review → stepFn s e = roundEvent s e.at p)`): the
old outputs are the normal projections here, the dispatch, read, answer and suffix S3b's. -/
def OwnOnly (stepFn : State → Event → State × List Effect) : Prop :=
  ∀ (s : State) (e : Event), e.kind = EventPullRequest → ¬ Own s e.pullRequest →
    (e.pullRequest.cause = "" → stepFn s e = technicalAfter s e (s, [])) ∧
    (e.pullRequest.cause ≠ "" → (technicalOnly e.pullRequest.cause || gateRead s e.pullRequest) = true →
      stepFn s e = technicalAfter s e (readAsked e.«at» e.pullRequest (s, []))) ∧
    (e.pullRequest.cause ≠ CauseReview → e.pullRequest.cause ≠ CauseMergeState →
      (technicalOnly e.pullRequest.cause || gateRead s e.pullRequest) = false →
      stepFn s e = technicalAfter s e (readAsked e.«at» e.pullRequest
        (if !(taskIndex s.tasks e.pullRequest.task).2 || roundSkips s e.pullRequest ||
            standing (s.tasks.getD (taskIndex s.tasks e.pullRequest.task).1 default) == Implementing then (s, [])
        else settled { s := { s with linked := linkedAfter s.linked e.pullRequest.pullRequest }, effects := [],
                       «at» := e.«at» } (taskIndex s.tasks e.pullRequest.task).1 e.pullRequest.cause))) ∧
    (e.pullRequest.cause = CauseMergeState →
      stepFn s e = technicalAfter s e (readAsked e.«at» e.pullRequest (changedAfterRead s e.«at» e.pullRequest))) ∧
    (e.pullRequest.cause = CauseReview →
      stepFn s e = technicalAfter s e (readAsked e.«at» e.pullRequest (roundEvent s e.«at» e.pullRequest)))

/-- `changeOn` on a pull request that is not the task's own writes only `Linked` (N5). -/
theorem changeOn_foreign (st : Stepping) (ti : Nat) (p : PullRequestEvent)
    (hn : State.ownsPullRequest st.s p.pullRequest = false) :
    changeOn st ti p = { st with s := { st.s with linked := linkedAfter st.s.linked p.pullRequest } } := by
  unfold changeOn linkedAfter
  simp only [hn, Bool.false_eq_true, ↓reduceIte]
  cases linkedIndex st.s.linked p.pullRequest.repo p.pullRequest.number with
  | mk li found => cases found <;> rfl

/-- The copy's round at a pull request that is not the task's own, of any cause but a review: `changedAfterRead`. -/
theorem roundEvent_foreign (s : State) (t : Core.Time) (p : PullRequestEvent)
    (hb : s.ownsPullRequest p.pullRequest = false) (hr : p.cause ≠ CauseReview) :
    roundEvent s t p = changedAfterRead s t p := by
  have hrb : (p.cause == CauseReview) = false := by simpa using hr
  have hev : pullRequestEvent s t p = (s, []) := pullRequestEvent_foreign hb
  have hown : (answeredBy s t p).s.ownsPullRequest p.pullRequest = false := by
    unfold State.ownsPullRequest at hb ⊢
    rw [answeredBy_pullRequest]
    exact hb
  unfold roundEvent changedAfterRead roundSkips
  cases ht : taskIndex s.tasks p.task with
  | mk ti found =>
    cases found
    · rfl
    · have hA : (if (p.cause == CauseMergeState) = true then
          answerTechnicalRead { s, effects := [], «at» := t } (s.tasks.getD ti default).id p.pullRequest
          else { s, effects := [], «at» := t }) = answeredBy s t p := by
        unfold answeredBy
        rw [ht]
        simp only [Bool.true_and]
      simp only [Bool.not_true, Bool.false_eq_true, ↓reduceIte]
      simp only [hA]
      by_cases hg : (roundOnly p.cause && !roundStands (s.tasks.getD ti default) &&
          !roundHeld (s.tasks.getD ti default)) = true
      · simp only [hg, eq_self_iff_true, ↓reduceIte, Id.run_pure]
      · have hg' : (roundOnly p.cause && !roundStands (s.tasks.getD ti default) &&
            !roundHeld (s.tasks.getD ti default)) = false := by simpa using hg
        simp only [hg', Bool.false_eq_true, ↓reduceIte]
        by_cases hi : (standing (s.tasks.getD ti default) == Implementing) = true
        · simp only [hi, bne, hrb, Bool.not_false, Bool.and_true, eq_self_iff_true, ↓reduceIte, Id.run_pure, hev]
        · have hi' : (standing (s.tasks.getD ti default) == Implementing) = false := by simpa using hi
          simp only [hi', Bool.false_and, Bool.false_eq_true, ↓reduceIte, hrb, Id.run_pure]
          rw [changeOn_foreign _ _ _ hown]
          unfold settled
          simp only [answeredBy_tasks]

/-- Off a read of GitHub's merge state, `changedAfterRead` is S3's rule of a change word for word. -/
theorem changedAfterRead_other {s : State} {t : Core.Time} {p : PullRequestEvent} (hm : p.cause ≠ CauseMergeState) :
    changedAfterRead s t p =
      if !(taskIndex s.tasks p.task).2 || roundSkips s p ||
          standing (s.tasks.getD (taskIndex s.tasks p.task).1 default) == Implementing then (s, [])
      else settled { s := { s with linked := linkedAfter s.linked p.pullRequest }, effects := [], «at» := t }
        (taskIndex s.tasks p.task).1 p.cause := by
  unfold changedAfterRead
  rw [answeredBy_other hm]
  cases (taskIndex s.tasks p.task).2 <;> cases roundSkips s p <;>
    cases (standing (s.tasks.getD (taskIndex s.tasks p.task).1 default) == Implementing) <;> rfl

/-- The copy meets `OwnOnly`. -/
theorem own_only : OwnOnly step := fun s e hk hn => by
  have hb : State.ownsPullRequest s e.pullRequest.pullRequest = false := by
    simpa [PullRequestRules.own_iff] using hn
  have hev : pullRequestEvent s e.«at» e.pullRequest = (s, []) := pullRequestEvent_foreign hb
  refine ⟨fun hc => ?_, fun hc hg => ?_, fun hr hm hg => ?_, fun hm => ?_, fun hrv => ?_⟩
  · rw [step_pull_request s e hk, routed_gate (technicalOnly_empty hc) (gateRead_empty s hc), hev,
      readAsked_gate hc]
  · rw [step_pull_request s e hk]
    by_cases htc : technicalOnly e.pullRequest.cause = true
    · rw [routed_technical htc]
    · have htc' : technicalOnly e.pullRequest.cause = false := by simpa using htc
      have hgr : gateRead s e.pullRequest = true := by simpa [htc'] using hg
      rw [routed_gate htc' hgr, hev]
  · have htc : technicalOnly e.pullRequest.cause = false := by
      by_cases h : technicalOnly e.pullRequest.cause = true
      · simp [h] at hg
      · simpa using h
    have hgr : gateRead s e.pullRequest = false := by simpa [htc] using hg
    rw [step_pull_request s e hk, routed_round htc hgr, roundEvent_foreign s e.«at» e.pullRequest hb hr,
      changedAfterRead_other hm]
  · have hr : e.pullRequest.cause ≠ CauseReview := by rw [hm]; decide
    have htc : technicalOnly e.pullRequest.cause = false := by rw [hm]; decide
    have hgr : gateRead s e.pullRequest = false := by
      unfold gateRead
      rw [hm]
      simp [CauseMergeState, CauseSynchronizedDraftObserved, CauseSynchronized]
    rw [step_pull_request s e hk, routed_round htc hgr, roundEvent_foreign s e.«at» e.pullRequest hb hr]
  · have htc : technicalOnly e.pullRequest.cause = false := by rw [hrv]; decide
    have hgr : gateRead s e.pullRequest = false := by
      unfold gateRead
      rw [hrv]
      simp [CauseReview, CauseSynchronizedDraftObserved, CauseSynchronized]
    rw [step_pull_request s e hk, routed_round htc hgr]

/-- An implementing gate's own pull request event (no `cause`) that changes anything beyond S3b's technical suffix
(`technicalAfter s e (s, [])`), the state or the effects, is of the task's own pull request. Restated for S3b (old form:
`(hc : step s e ≠ (s, []))`, which a fact that finds a stale technical read meets at another pull request). -/
theorem changes_only_own (s : State) (e : Event) (hk : e.kind = EventPullRequest) (hc0 : e.pullRequest.cause = "")
    (hc : step s e ≠ technicalAfter s e (s, [])) : Own s e.pullRequest :=
  if h : Own s e.pullRequest then h else absurd ((own_only s e hk h).1 hc0) hc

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
        (ownHeld.tasks.getD 0 default) (implementerRow ownHeld (ownHeld.tasks.getD 0 default)) ∧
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

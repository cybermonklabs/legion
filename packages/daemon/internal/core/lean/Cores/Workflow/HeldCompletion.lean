import Cores.Workflow.Proofs
import Cores.Workflow.PullRequestRules

/-!
# A completion is held only while its pull request can still change

LEGION's rulings of 2026-12-18 09:36Z, 15:40Z and 16:29Z on INFRA-3570, on its progress decision of 2026-12-17 23:07Z:
an implementer's completion with no pull request known yet is held as on main, where it waits for a pull request at
its own head and then applies. A completion is held only while its pull request can still change: on a pull request
closed without merging, or merged, into any branch, at another head than its commit, it is refused
HANDOFF_NO_PULL_REQUEST with its reason, naming the merged head, and the issue stays in implementing; at a merged
pull request's head it applies, whichever branch the pull request merged into. A held completion whose pull request
then merges ends at the merge: at its own head it applies, and at another head the merge ends the hold as the refusal
it would have had, worded the same, and the implementer's start is owed again, so the task's next move is in
implementing.

The copy holds the completion as a core state, as main's engine does (`internal/workflow/engine_handoff.go:531-545`,
the implementing case, and `review.go:1819-1830`, `heldImplementationReady`): `report` takes it and records the
implementer's row while the task stands at implementing and no pull request applies it (`appliesImplementation`), and
`pullRequestEvent` moves the task on once a pull request of the task that applies it stands at the commit that row
holds. The copy's one source of HANDOFF_NO_PULL_REQUEST is rule 14c (`attestationOf`).

- `SettledRefusalRule` states rule 14c's refusal over an attestation function: its code is HANDOFF_NO_PULL_REQUEST
  exactly where the report is a current implementation completion (built-in, or a passing custom implementation step)
  and the task's pull request is settled against it (`AttestRules.Settled`: closed, or merged at another head).
  `attestationOf_rule` proves it of the copy, so a completion with no known pull request is never refused for it.
- `held_valid`: on a plan that does not attest, such a completion is refused by no rule but those that read nothing of
  a pull request (rules 1 to 14a, 15 and 16, and a failed task named).
- `HeldRule` states the hold over a step function: a valid current completion at implementing that no pull request
  applies and whose pull request is not open is taken, records the implementer's row, moves no task and emits no
  refusal. `held_rule` proves it of the copy from `valid_report_advances`.
- `merged_head_passing`: a valid completion at a merged pull request's head, whichever branch it merged into, passes,
  so clause 7 of `valid_report_advances` moves its task on.
<<<<<<< HEAD
- `AppliesAtOwnHead` states the release over a step function: where the task stands at implementing with its
  implementer's row holding a completion at the commit an own pull request event names, the event no review (S3 sends
  a review event to the round wherever the task stands) and no fact only the round reads (`roundOnly`, Go 9025f0e6:
  main raised the gate's event only at opened, reopened, synchronize, merge and close), and that pull request applies
||||||| merged common ancestors
- `AppliesAtOwnHead` states the release over a step function: where the task stands at implementing with its step's
  row holding a completion at the commit an own pull request event names, and that pull request applies
=======
- `AppliesAtOwnHead` states the release over a step function: where the task's current step row holds an implementation
  completion at the commit an own pull request event names, and that pull request applies
>>>>>>> 547127feac86971aed9b1fa7562948293e53745d
  it (open, or merged into any branch), the task moves on as a report's move does. `applies_at_own_head` proves it of
  the copy from `step_implementing`: at implementing every other event, of no cause or S3's widened one, is the
  implementing gate's (`pull_request_event_rule`). `round_only_keeps` (`RoundOnlyKeeps`) is the companion: a fact only
  the round reads changes nothing where the task's round neither stands nor is held, at implementing among them.
- `SettledRefusedRule` states the refusal over a step function: a current completion at implementing that rules 1 to
  14a pass, while its task's pull request is settled against it, is refused 409 HANDOFF_NO_PULL_REQUEST, and the state
  changes in nothing but the effect allocator. `settled_refused_rule` proves it of the copy.
- `HoldEndsRule` states the end of every hold at a merge or a close over a step function: where an own pull request
  event, no review, names a held task, the tree not lingering, and the pull request is merged or closed, the task is
  refused where the pull request is settled against the held completion's commit (`PullRequestRules.SettledAt`:
  closed, or merged at another head; `PullRequestRules.refused`) and moves on otherwise (`PullRequestRules.moved`).
  `hold_ends_rule`
  proves it of the copy. `refused_entry` states that refusal whole as an entry of the task's place (`Entry`, from
  `Proofs.lean`), and `refused_next_move`, through `enter_nextMove`, that the task then has a next move there
  (`HasNextMove`: its start owed, or held for its agent) with the refusal's words as that start's reason.
  `NextMoveAfterEnd` states that over a step function, and `ended_hold_next_move` proves it of the copy.
- `Cases`: the table cases, kernel-checked on the copy's `step`.

`Faults/NoPullRefused.lean` plants the refusal of a completion with no pull request known yet,
`Faults/MergedHeld.lean` the hold of a completion at another head than its merged pull request's, and
`Faults/HeldForever.lean` a held completion its pull request's merge at another head, or its close, leaves held; each
refutes the statements it breaks.
-/

namespace Workflow.HeldCompletion

open Workflow

/-! ## Rule 14c's refusal for a pull request -/

/-- Rule 14c's refusal of an implementation for its pull request, over an attestation function `att` (the copy's
`attestationOf`): its code is HANDOFF_NO_PULL_REQUEST exactly where the report is a current implementation completion
and the state's pull request of `t` is closed without merging, or merged at another head than the report's commit. -/
def SettledRefusalRule
    (att : State → Task → Row → Run → Report → Bool → Bool → List Attestation × String × String) : Prop :=
  ∀ s t row entry r current late, (att s t row entry r current late).2.1 = "HANDOFF_NO_PULL_REQUEST" ↔
    current = true ∧ implementationCompletion t (standing t) r.verdict = true ∧
      AttestRules.Settled s.pullRequest r

/-- A task at implementing has no report that would send it back, so `OwnOnMain` never refuses its report. -/
theorem own_off {t : Task} {row : Row} {r : Report} {current : Bool} (hI : standing t = Implementing) :
    ¬ (current = true ∧ AttestRules.OwnOnMain t row r) := by
  rintro ⟨-, -, ⟨h | h, -⟩ | ⟨h, -⟩⟩ <;> rw [hI] at h <;> exact absurd h (by decide)

/-- A built-in implementation is not a returning phase, and a custom implementation completion passes, not fails. -/
private theorem completion_own_off {t : Task} {row : Row} {r : Report} {current : Bool}
    (hI : implementationCompletion t (standing t) r.verdict = true) :
    ¬ (current = true ∧ AttestRules.OwnOnMain t row r) := by
  simp only [implementationCompletion, Bool.or_eq_true, Bool.and_eq_true, beq_iff_eq, and_assoc] at hI
  rcases hI with hI | ⟨hStep, hPass, -⟩
  · exact own_off hI
  · rintro ⟨-, -, ⟨-, hFail⟩ | ⟨hReview, -⟩⟩
    · exact absurd (hPass.symm.trans hFail) (by decide)
    · exact absurd (hStep.symm.trans hReview) (by decide)

/-- The refusals of the failed tasks a report names are never HANDOFF_NO_PULL_REQUEST. -/
theorem namedCode_ne (inputs : List String) (row : Row) (r : Report) :
    AttestRules.namedCode inputs row r ≠ "HANDOFF_NO_PULL_REQUEST" := by
  unfold AttestRules.namedCode
  repeat' split
  all_goals decide

/-- Rule 14c's code is HANDOFF_NO_PULL_REQUEST exactly at a current implementation on a settled pull request. -/
theorem attestCode_settled_iff (s : State) (t : Task) (row : Row) (entry : Run) (r : Report) (current late : Bool) :
    AttestRules.attestCode s t row entry r current late = "HANDOFF_NO_PULL_REQUEST" ↔
      current = true ∧ implementationCompletion t (standing t) r.verdict = true ∧
        AttestRules.Settled s.pullRequest r := by
  constructor
  · intro h
    by_cases hO : current = true ∧ AttestRules.OwnOnMain t row r
    · unfold AttestRules.attestCode at h
      rw [RoundRules.ite_t hO] at h
      exact absurd h (by decide)
    by_cases hP : current = true ∧ implementationCompletion t (standing t) r.verdict = true ∧
        AttestRules.Settled s.pullRequest r
    · exact hP
    exfalso
    unfold AttestRules.attestCode at h
    rw [RoundRules.ite_f hO, RoundRules.ite_f hP] at h
    revert h
    repeat' split
    all_goals first | decide | exact namedCode_ne _ _ _
  · rintro ⟨hc, hI, hp⟩
    unfold AttestRules.attestCode
    have hO : ¬ (current = true ∧ AttestRules.OwnOnMain t row r) := completion_own_off hI
    have hP : current = true ∧ implementationCompletion t (standing t) r.verdict = true ∧
        AttestRules.Settled s.pullRequest r := ⟨hc, hI, hp⟩
    rw [RoundRules.ite_f hO, RoundRules.ite_t hP]

/-- The copy's rule 14c meets `SettledRefusalRule`. -/
theorem attestationOf_rule : SettledRefusalRule attestationOf := by
  intro s t row entry r current late
  rw [AttestRules.attestationOf_code]
  exact attestCode_settled_iff s t row entry r current late

/-! ## The hold -/

/-- Rule 14c refuses nothing of a current implementation, on a plan that does not attest, whose pull request is not
settled against it and that names no failed task. -/
theorem attestCode_plain {s : State} {r : Report} (hI : Case.stands s r = Implementing)
    (hp : ¬ AttestRules.Settled s.pullRequest r) (ha : s.attests = false) (hf : r.failedTasks = []) :
    AttestRules.attestCode s (Case.task s r) (Case.row s r) (Case.entry s r) r (Case.current s r) (Case.late s r) =
      "" := by
  have hO : ¬ (Case.current s r = true ∧ AttestRules.OwnOnMain (Case.task s r) (Case.row s r) r) := own_off hI
  have hP : ¬ (Case.current s r = true ∧
      implementationCompletion (Case.task s r) (standing (Case.task s r)) r.verdict = true ∧
      AttestRules.Settled s.pullRequest r) := fun h => hp h.2.2
  have hA : ¬ (Case.current s r = true ∧ s.attests = true ∧ isStepPlace (Case.task s r) (Case.task s r).«at» = true) :=
    fun h => by rw [ha] at h; exact absurd h.2.1 (by decide)
  have hF : ¬ (r.failedTasks ≠ []) := fun h => h hf
  unfold AttestRules.attestCode
  rw [RoundRules.ite_f hO, RoundRules.ite_f hP, RoundRules.ite_t hA, RoundRules.ite_f hF]

/-- On a plan that does not attest, an implementer's completion while its task's pull request is not settled against
it is refused by no rule that reads a pull request: given rules 1 to 14a, 15 and 16, and no failed task named, it is
valid. Its row is its task's at implementing, so the acceptance report guard passes it (`not_writesAcceptance`). -/
theorem held_valid {s : State} {r : Report} (hJ : Judged s r) (hC : Current s r) (hl : s.lingers = false)
    (hR : ¬ ReturnRefused s r) (hF : ¬ ForwardFenced s r) (hB : ¬ BodyMismatch s r) (hRt : ¬ RatingMismatch s r)
    (ha : s.attests = false) (hf : r.failedTasks = []) (hI : Case.stands s r = Implementing)
    (hp : ¬ AttestRules.Settled s.pullRequest r) : Valid s r := by
  have hst := stands_step hI (by decide) (by decide) (by decide) (by decide) (by decide)
  unfold Valid Taken
  refine ⟨⟨hJ, fun h => ?_⟩, hC⟩
  unfold RefusedLater at h
  rcases h with ⟨hnc, -⟩ | h | h | h | h | h | h | h
  · exact hnc hC
  · exact not_writesAcceptance hJ hC hst.1 (by rw [hst.2]; decide) h
  · rw [hl] at h; exact absurd h (by decide)
  · exact hR h
  · exact hF h
  · exact h (attestCode_plain hI hp ha hf)
  · exact hB h
  · exact hRt h

/-- LEGION's rulings of 2026-12-18 09:36Z and 15:40Z over a step function: a valid completion at implementing that no
pull request applies (`appliesImplementation`), its pull request not open (none known yet), is held as on main. On a
plan that does not attest the step takes it (the key applied, `movedAt` the time), records the implementer's row
(`takenRows`), moves no task, run or owed task, and emits only the closes of its run's owed waits and the round and
merge-state reads clause 16 names, so no refusal; on an attesting plan, the attesting form of the same
(`StaysAttest`), or the late review's outcome. -/
def HeldRule (stepFn : State → Event → State × List Effect) : Prop :=
  ∀ (s : State) (t : Core.Time) (r : Report), Valid s r → Case.stands s r = Implementing →
    appliesImplementation s.pullRequest = false → s.pullRequest.state ≠ PullRequestOpen →
    PlanCases s
      (TakenBase s t r (stepFn s (NewReport t r)).1 ∧
        Stays s t r (stepFn s (NewReport t r)).1 (stepFn s (NewReport t r)).2 (roundOf s t r))
      (LateReviewOutcome s t r (stepFn s (NewReport t r)) ∨
        StaysAttest s t r (stepFn s (NewReport t r)) (roundOf s t r))

/-- A completion at implementing that no pull request applies, its pull request not open, moves no task: it is
`Still`. -/
theorem still_of {s : State} {t : Core.Time} {r : Report} (hI : Case.stands s r = Implementing)
    (hm : appliesImplementation s.pullRequest = false) (ho : s.pullRequest.state ≠ PullRequestOpen) :
    Still s t r := by
<<<<<<< HEAD
  refine ⟨?_, ?_, ?_, ?_, ?_, ?_⟩
  · rintro (h | h | ⟨-, h, -⟩ | ⟨h | h, -⟩ | ⟨h, -⟩)
||||||| merged common ancestors
  refine ⟨?_, ?_, ?_, ?_, ?_⟩
  · rintro (h | h | ⟨-, h, -⟩ | ⟨h | h, -⟩ | ⟨h, -⟩)
=======
  have hi : reportImplements s r = true := by simp [reportImplements, implementationCompletion, hI]
  refine ⟨?_, ?_, ?_, ?_, ?_⟩
  · rintro (h | h | ⟨-, h, -⟩ | ⟨-, -, h⟩ | ⟨h, -⟩)
>>>>>>> 547127feac86971aed9b1fa7562948293e53745d
    · exact absurd (hI.symm.trans h) (by decide)
    · exact absurd (hI.symm.trans h) (by decide)
    · rw [hm] at h; exact absurd h (by decide)
    · rw [hi] at h; exact absurd h (by decide)
    · exact absurd (hI.symm.trans h) (by decide)
  · rintro (⟨h | h, -⟩ | ⟨h, -⟩) <;> exact absurd (hI.symm.trans h) (by decide)
  · rintro ⟨-, -, h, -⟩
    exact ho h
  · rintro ⟨h, -⟩
    exact absurd (hI.symm.trans h) (by decide)
  · rintro ⟨h, -⟩
    exact absurd (hI.symm.trans h) (by decide)
  · have hm : (Implementing == Merging) = false := by decide
    simp only [Case.rerun, hI, hm, Bool.false_and]

/-- The copy holds the completion (clause 16 of `valid_report_advances`). -/
theorem held_rule : HeldRule step := by
  intro s t r hv hI hm ho
  obtain ⟨-, -, -, -, -, -, -, -, -, -, -, -, -, -, -, h16, -⟩ := valid_report_advances.at s t r
  exact h16 hv (still_of hI hm ho)

/-! ## A merged pull request's head -/

/-- LEGION's ruling of 2026-12-18 15:40Z: a completion at implementing on a pull request merged, into any branch, at
the completion's commit passes, so clause 7 of `valid_report_advances` moves its task on. -/
theorem merged_head_passing {s : State} {t : Core.Time} {r : Report} (hI : Case.stands s r = Implementing)
    (hm : s.pullRequest.state = PullRequestMerged) : Passing s t r := by
  have hi : reportImplements s r = true := by simp [reportImplements, implementationCompletion, hI]
  refine Or.inr (Or.inr (Or.inl ⟨hi, ?_, ?_⟩))
  · unfold appliesImplementation
    simp [hm]
  · rintro ⟨-, ho, -⟩
    rw [hm] at ho
    exact absurd ho (by decide)

/-! ## The release at the completion's own head -/

/-- A pull request event whose named task stands at implementing, of any cause but a review or a fact only the round
reads (`roundOnly`), has the rule's whole output (`PullRequestRules.outcome`): the implementing gate's own event (no
cause) by `pull_request_event_rule`, and S3's widened event by `roundEvent`, which hands a change of the pull request of
a task at implementing to the implementing gate (`pullRequestEvent`, `PullRequestRules.pullRequestEvent_eq`). A review
event goes to the round (`reviewOn`) wherever the task stands, and a fact only the round reads changes nothing there
(`round_only_keeps`). Restated for Go 9025f0e6 (old form: no premise `hro`). -/
theorem step_implementing (s : State) (t : Core.Time) (p : PullRequestEvent) (ti : Nat)
    (hn : PullRequestRules.namedTask s p = some ti) (hI : standing (s.tasks.getD ti default) = Implementing)
    (hc : p.cause ≠ CauseReview) (hro : roundOnly p.cause = false) :
    step s (NewPullRequest t p) = PullRequestRules.outcome s t p := by
  by_cases he : p.cause = ""
  · exact pull_request_event_rule s (NewPullRequest t p) rfl he
  · rw [pull_request_round_event s (NewPullRequest t p) rfl he, ← PullRequestRules.pullRequestEvent_eq]
    show roundEvent s t p = pullRequestEvent s t p
    have hT : taskIndex s.tasks p.task = (ti, true) := by
      rw [PullRequestRules.taskIndex_eq]
      unfold PullRequestRules.namedTask at hn
      rw [hn]
    have hb : (p.cause != CauseReview) = true := by simpa using hc
    unfold roundEvent
    simp only [hT, hI, hb, hro, Bool.false_and, beq_self_eq_true, Bool.and_self, Bool.not_true, Bool.false_eq_true,
      ↓reduceIte, Id.run_pure]

/-- The held completion applies once a pull request stands at its own head, over a step function: where `T`, the
task an own pull request event names (`PullRequestRules.Own`: its pull request is the one the state holds, INFRA-6532's
<<<<<<< HEAD
slice S1), the event no review (S3's review event goes to the round, `reviewOn`; 878283a5's events had no cause, so
each is such an event), is judged (`PullRequestRules.Judged`: it stands at implementing, its steps not passed, and its
current step's row holds a completion) at the event's head, the tree does not linger and the pull request applies it
(open, or merged, into any branch), `T` moves on as a report's move does, carrying that row's report, telling the owner
phase-finished and ending the row's run (`PullRequestRules.moved`). Restated for Go 9025f0e6 (old form: no premise
`roundOnly p.cause = false`): a fact only the round reads is no gate event (`round_only_keeps`). -/
||||||| merged common ancestors
slice S1), is judged (`PullRequestRules.Judged`: it stands at implementing, its steps not passed, and its step's row
holds a completion) at the event's head, the tree does not linger and the pull request applies it (open, or
merged, into any branch), `T` moves on as a report's move does, carrying that row's report, telling the owner
phase-finished and ending the row's run (`PullRequestRules.moved`). -/
=======
slice S1), is judged (`PullRequestRules.Judged`: its steps have not passed and its current step row holds an
implementation completion) at the event's head, the tree does not linger and the pull request applies it (open, or
merged, into any branch), `T` moves on as a report's move does, carrying that row's report, telling the owner
phase-finished and ending the row's run (`PullRequestRules.moved`). -/
>>>>>>> 547127feac86971aed9b1fa7562948293e53745d
def AppliesAtOwnHead (stepFn : State → Event → State × List Effect) : Prop :=
  ∀ (s : State) (t : Core.Time) (p : PullRequestEvent) (ti : Nat), PullRequestRules.Own s p → p.cause ≠ CauseReview →
    roundOnly p.cause = false →
    PullRequestRules.namedTask s p = some ti →
    PullRequestRules.Judged (s.tasks.getD ti default)
      (stepRow s (s.tasks.getD ti default)) →
    (stepRow s (s.tasks.getD ti default)).commit = p.pullRequest.head →
    s.lingers = false → PullRequestRules.Applies p.pullRequest →
    stepFn s (NewPullRequest t p) =
      PullRequestRules.moved s t p ti (s.tasks.getD ti default)
        (stepRow s (s.tasks.getD ti default))

/-- The copy releases the held completion at its own head (`step_implementing`, `pull_request_event_rule`). -/
theorem applies_at_own_head : AppliesAtOwnHead step := by
  intro s t p ti ho hc hro hn hJ hh hl hL
  have hI : standing (s.tasks.getD ti default) = Implementing := by
    rw [CaseRules.standing_rule]; exact hJ.1
  rw [step_implementing s t p ti hn hI hc hro]
  show PullRequestRules.outcome s t p = _
  unfold PullRequestRules.outcome
  have hown : ¬ ¬ PullRequestRules.Own s p := fun h => h ho
  have hm : s.lingers = false ∧ PullRequestRules.Applies p.pullRequest := ⟨hl, hL⟩
  have hS : ¬ PullRequestRules.SettledAt p.pullRequest
      (stepRow s (s.tasks.getD ti default)).commit := by
    rintro (hc | ⟨-, hne⟩)
    · rcases hL with ⟨ho', -⟩ | hmg
      · rcases ho' with h | h <;> rw [hc] at h <;> exact absurd h (by decide)
      · rw [hc] at hmg; exact absurd hmg (by decide)
    · exact hne hh.symm
  rw [RoundRules.ite_f hown]
  simp only [hn]
  rw [RoundRules.ite_f (fun h => h hJ.1), RoundRules.ite_t hJ, RoundRules.ite_f hS, RoundRules.ite_t hh,
    RoundRules.ite_t hm]

/-! ## A task whose steps passed holds no completion -/

/-- A passed task holds no completion, on main or not (LEGION's ruling on the review of cybermonklabs/legion#11055, F1
and D1, 2026-12-20): where an own pull request event, no review, names `T` whose steps passed (`stepsPassed`: passed,
verifying or done, whatever role its last step has) and which stands at implementing, nothing changes but the pull
request recorded: no move, no end of a hold and no notice. Restated for S3 (old form: any own event, wherever `T`
stands), as CoreDeletions-2 confirmed at 2026-12-20 12:00Z: a review event goes to the round (`reviewOn`), where a
step whose pass went stale while the task waits at its merge runs again there and the merger merges once it passes
again (INFRA-3570 spec R13; `passed_review_on_main`, `passed_review_off_main`); off implementing the merger is told
what the pull request now reads before the passed task is read (A8; Go `core/workflow/held.go:43-52` at
CoreDeletions-2's fa84a527; `off_implementing_told`, `change_off_implementing`), and only a task at its merge with a
merger is told (`tellMerger_told`). Restated for Go 9025f0e6 (old form: no premise `roundOnly p.cause = false`): a fact
only the round reads changes nothing at implementing, not even the pull request recorded (`round_only_keeps`). -/
def PassedHolds (stepFn : State → Event → State × List Effect) : Prop :=
  ∀ (s : State) (t : Core.Time) (p : PullRequestEvent) (ti : Nat), PullRequestRules.Own s p → p.cause ≠ CauseReview →
    roundOnly p.cause = false →
    PullRequestRules.namedTask s p = some ti → standing (s.tasks.getD ti default) = Implementing →
    stepsPassed (s.tasks.getD ti default) = true →
    stepFn s (NewPullRequest t p) = (PullRequestRules.recorded s p, [])

/-- The copy holds every passed task at implementing (`step_implementing`: a passed task is not judged). -/
theorem passed_holds : PassedHolds step := by
  intro s t p ti ho hc hro hn hI hp
  rw [step_implementing s t p ti hn hI hc hro]
  show PullRequestRules.outcome s t p = _
  unfold PullRequestRules.outcome
  have hown : ¬ ¬ PullRequestRules.Own s p := fun h => h ho
<<<<<<< HEAD
  have hJ : ¬ PullRequestRules.Judged (s.tasks.getD ti default)
      (stepRow s (s.tasks.getD ti default)) := fun h => by
    rw [h.2.1] at hp; exact absurd hp (by decide)
  have hI' : CaseRules.phaseOf (s.tasks.getD ti default) = Implementing := by
    rw [← CaseRules.standing_rule]; exact hI
||||||| merged common ancestors
  have hJ : ¬ PullRequestRules.Judged (s.tasks.getD ti default) (stepRow s (s.tasks.getD ti default)) := fun h => by
    rw [h.2.1] at hp; exact absurd hp (by decide)
=======
  have hJ : ¬ PullRequestRules.Judged (s.tasks.getD ti default) (stepRow s (s.tasks.getD ti default)) := by
    intro hj
    exact Bool.noConfusion (hp.symm.trans hj.2.1)
>>>>>>> 547127feac86971aed9b1fa7562948293e53745d
  rw [RoundRules.ite_f hown]
  simp only [hn]
  rw [RoundRules.ite_f (fun h => h hI'), RoundRules.ite_f hJ]

/-! ## What an own event does where `PassedHolds` does not read it (S3)

INFRA-3570 spec R13 and A8 (Go `core/workflow/held.go:43-52` at CoreDeletions-2's fa84a527; the S3 plan line of
`reports/core-deletions.md:22`, the round rule and the approval lifecycle): a task off implementing has its merger
told what the pull request now reads, and a review event goes to the round. -/

/-- **The merger is told only at its merge, with a merger** (A8, R13; Go `core/workflow/approval.go:174-199` at
CoreDeletions-2's fa84a527). `tellMerger` adds an effect only where the task at `ti` stands at its merge, the pull
request is open and the task's step there has a claim (`claimOf`, its merger); it adds one role message, to that merger,
as the merger. -/
theorem tellMerger_told (st : Stepping) (ti : Nat) :
    (tellMerger st ti).effects = st.effects ∨
      (standing (st.s.tasks.getD ti default) = Merging ∧ st.s.pullRequest.state = PullRequestOpen ∧
        claimOf st.s (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at» ≠ "" ∧
        ∃ f, (tellMerger st ti).effects = st.effects ++ [f] ∧ f.kind = EffectRoleMessage ∧ f.message.role = Merger ∧
          f.message.«to» = claimOf st.s (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at») := by
  unfold tellMerger
  simp only [Id.run]
  repeat' split
  all_goals first
    | exact Or.inl rfl
    | (refine Or.inr ⟨?_, ?_, ?_, _, rfl, rfl, rfl, rfl⟩ <;> simp_all [claimOf])

/-- The implementing gate's own event (no cause) is the copy's `pullRequestEvent`. -/
theorem step_gate (s : State) (t : Core.Time) (p : PullRequestEvent) (he : p.cause = "") :
    step s (NewPullRequest t p) = pullRequestEvent s t p :=
  (pull_request_event_rule s (NewPullRequest t p) rfl he).trans (PullRequestRules.pullRequestEvent_eq s t p).symm

theorem taskIndex_named {s : State} {p : PullRequestEvent} {ti : Nat}
    (hn : PullRequestRules.namedTask s p = some ti) : taskIndex s.tasks p.task = (ti, true) := by
  rw [PullRequestRules.taskIndex_eq]
  unfold PullRequestRules.namedTask at hn
  rw [hn]

/-- **Off implementing, the gate's own event tells the merger** (A8; Go `core/workflow/held.go:43-46` at
CoreDeletions-2's fa84a527, before the passed guard of lines 50-52): the pull request is recorded (`gatePull`) and
`tellMerger` runs on it, so a passed task off implementing gets a message only at its merge, from its merger
(`tellMerger_told`), and keeps its tasks. -/
theorem off_implementing_told (s : State) (t : Core.Time) (p : PullRequestEvent) (ti : Nat)
    (ho : PullRequestRules.Own s p) (he : p.cause = "") (hn : PullRequestRules.namedTask s p = some ti)
    (hI : standing (s.tasks.getD ti default) ≠ Implementing) :
    step s (NewPullRequest t p) =
      ((tellMerger { s := { s with pullRequest := gatePull s.pullRequest p }, effects := [], «at» := t } ti).s,
        (tellMerger { s := { s with pullRequest := gatePull s.pullRequest p }, effects := [], «at» := t } ti).effects) := by
  rw [step_gate s t p he]
  have hown : s.ownsPullRequest p.pullRequest = true := (PullRequestRules.own_iff s p).1 ho
  have hb : (standing (s.tasks.getD ti default) != Implementing) = true := by simpa using hI
  unfold pullRequestEvent
  simp only [Id.run, hown, taskIndex_named hn, hb, Bool.not_true, Bool.false_eq_true, ↓reduceIte]
  rfl

/-- What `off_implementing_told` gives a passed task off implementing (the question of CoreDeletions-2, 2026-12-20
12:00Z): its tasks stand as they stood, and it gets no effect, or one role message from its merger where it stands at
its merge, the recorded pull request is open and its merge step has a claim. -/
theorem passed_off_implementing (s : State) (t : Core.Time) (p : PullRequestEvent) (ti : Nat)
    (ho : PullRequestRules.Own s p) (he : p.cause = "") (hn : PullRequestRules.namedTask s p = some ti)
    (hI : standing (s.tasks.getD ti default) ≠ Implementing) (_hp : stepsPassed (s.tasks.getD ti default) = true) :
    (step s (NewPullRequest t p)).1.tasks = s.tasks ∧
      ((step s (NewPullRequest t p)).2 = [] ∨
        standing (s.tasks.getD ti default) = Merging ∧ (gatePull s.pullRequest p).state = PullRequestOpen ∧
          claimOf s (s.tasks.getD ti default) (s.tasks.getD ti default).«at» ≠ "" ∧
          ∃ f, (step s (NewPullRequest t p)).2 = [f] ∧ f.kind = EffectRoleMessage ∧ f.message.role = Merger ∧
            f.message.«to» = claimOf s (s.tasks.getD ti default) (s.tasks.getD ti default).«at») := by
  rw [off_implementing_told s t p ti ho he hn hI]
  refine ⟨Rows.tellMerger_tasks _ ti, ?_⟩
  exact tellMerger_told { s := { s with pullRequest := gatePull s.pullRequest p }, effects := [], «at» := t } ti

/-- **Off implementing, S3's widened event applies the change and settles the round** (R13; `roundEvent`,
`Step.lean`): a change of the pull request (`changeOn`, which tells the merger as `tellMerger` does), then the round
(`roundAfter`), except for a passed task on main, whose pass is kept (LEGION 2026-12-17 22:52Z). Restated for Go
8b3e3a2f (old form: no premise `hk`): a fact only the round reads where the task's round neither stands nor is held
changes nothing (`roundSkips`, `round_only_keeps`). -/
theorem change_off_implementing (s : State) (t : Core.Time) (p : PullRequestEvent) (ti : Nat)
    (he : p.cause ≠ "") (hc : p.cause ≠ CauseReview) (hn : PullRequestRules.namedTask s p = some ti)
    (hI : standing (s.tasks.getD ti default) ≠ Implementing) (hk : roundSkips s p = false) :
    step s (NewPullRequest t p) =
      let st := changeOn { s, effects := [], «at» := t } ti p
      let st := if onMain (s.tasks.getD ti default) && stepsPassed (s.tasks.getD ti default) then st
        else roundAfter st ti p.cause
      (st.s, st.effects) := by
  rw [pull_request_round_event s (NewPullRequest t p) rfl he]
  show roundEvent s t p = _
  have hb : (standing (s.tasks.getD ti default) == Implementing) = false := by simpa using hI
  have hr : (p.cause == CauseReview) = false := by simpa using hc
  unfold roundSkips at hk
  simp only [taskIndex_named hn] at hk
  unfold roundEvent
  simp only [Id.run, taskIndex_named hn, hk, hb, hr, Bool.not_true, Bool.false_and, Bool.false_eq_true, ↓reduceIte]
  all_goals rfl

/-- **A review event of a passed task on main is its review alone** (R13; `roundEvent`): the review applies
(`reviewOn`), and the round does not settle, so the pass is kept (LEGION 2026-12-17 22:52Z). -/
theorem passed_review_on_main (s : State) (t : Core.Time) (p : PullRequestEvent) (ti : Nat)
    (hc : p.cause = CauseReview) (hn : PullRequestRules.namedTask s p = some ti)
    (hm : onMain (s.tasks.getD ti default) = true) (hp : stepsPassed (s.tasks.getD ti default) = true) :
    step s (NewPullRequest t p) =
      ((reviewOn { s, effects := [], «at» := t } ti p.review).s,
        (reviewOn { s, effects := [], «at» := t } ti p.review).effects) := by
  have hs : step s (NewPullRequest t p) = roundEvent s t p :=
    pull_request_round_event s (NewPullRequest t p) rfl (show p.cause ≠ "" by rw [hc]; decide)
  rw [hs]
  unfold roundEvent
  simp only [Id.run, taskIndex_named hn, hc, hm, hp, roundOnly_review, bne_self_eq_false, beq_self_eq_true,
    Bool.and_false, Bool.false_and, Bool.and_self, Bool.not_true, Bool.false_eq_true, ↓reduceIte]
  all_goals rfl

/-- **A review event of a passed task not on main goes to the round** (R13: a step whose pass went stale while the task
waits at its merge runs again there; `roundEvent`): the review applies (`reviewOn`, which sets or resets the approval
and runs the stale steps again), then the round settles (`roundAfter`) by the reviewer's answer or another review. -/
theorem passed_review_off_main (s : State) (t : Core.Time) (p : PullRequestEvent) (ti : Nat)
    (hc : p.cause = CauseReview) (hn : PullRequestRules.namedTask s p = some ti)
    (hm : onMain (s.tasks.getD ti default) = false) (_hp : stepsPassed (s.tasks.getD ti default) = true) :
    ∃ by_, (by_ = byAnswer ∨ by_ = byOtherReview) ∧
      step s (NewPullRequest t p) =
        ((roundAfter (reviewOn { s, effects := [], «at» := t } ti p.review) ti by_).s,
          (roundAfter (reviewOn { s, effects := [], «at» := t } ti p.review) ti by_).effects) := by
  have hs : step s (NewPullRequest t p) = roundEvent s t p :=
    pull_request_round_event s (NewPullRequest t p) rfl (show p.cause ≠ "" by rw [hc]; decide)
  rw [hs]
  unfold roundEvent
  simp only [Id.run, taskIndex_named hn, hc, hm, roundOnly_review, bne_self_eq_false, beq_self_eq_true, Bool.and_false,
    Bool.false_and, Bool.true_and, Bool.not_true, Bool.false_eq_true, ↓reduceIte]
  split
  · exact ⟨_, Or.inl rfl, rfl⟩
  · exact ⟨_, Or.inr rfl, rfl⟩

/-! ## A pull request that can change no more ends every hold -/

/-- LEGION's rulings of 2026-12-18 16:29Z, 17:48Z and 20:12Z over a step function: a pull request that can change no
<<<<<<< HEAD
more ends every hold. Where an own pull request event, no review (as in `AppliesAtOwnHead`), names `T`, which is held
(`PullRequestRules.Judged`: it stands at implementing, its steps not passed, and its implementer's row holds a
completion; a passed task holds none, `PassedHolds`), the tree does not linger, and the pull request is merged (into any
branch) or closed without merging: where it is settled against the row's commit (`SettledAt`: closed, or merged at
another head) and `T`'s work is on main (`WorkOnMain`: `T` on main, or the pull request merged to main), the hold ends
by applying `T`'s step as work on main (`PullRequestRules.onMainApplied`: `T` moves on, its passed head the head on
main, the held commit kept in the row); settled and not on main, it ends as the refusal the completion would have had
at its own time (`PullRequestRules.refused`: closed without merging, or naming the merged head; `T` enters its place
again moved back, its start owed with those words, and the held run ends failed); otherwise, merged at the row's
commit, `T` moves on as a report's move does (`PullRequestRules.moved`). Restated for Go 9025f0e6 (old form: no premise
`roundOnly p.cause = false`): a fact only the round reads is no gate event (`round_only_keeps`). -/
||||||| merged common ancestors
more ends every hold. Where an own pull request event names `T`, which is held (`PullRequestRules.Judged`: it stands at
implementing, its steps not passed, and its step's row holds a completion; a passed task holds none,
`PassedHolds`), the tree does not linger, and the pull request is merged (into any branch) or closed without merging:
where it is settled against the row's commit (`SettledAt`: closed, or merged at another head) and `T`'s work is on main
(`WorkOnMain`: `T` on main, or the pull request merged to main), the hold ends by applying `T`'s step as work on main
(`PullRequestRules.onMainApplied`: `T` moves on, its passed head the head on main, the held commit kept in the row);
settled and not on main, it ends as the refusal the completion would have had at its own time
(`PullRequestRules.refused`: closed without merging, or naming the merged head; `T` enters its place again moved back,
its start owed with those words, and the held run ends failed); otherwise, merged at the row's commit, `T` moves on as
a report's move does (`PullRequestRules.moved`). -/
=======
more ends every hold. Where an own pull request event names `T`, which is held (`PullRequestRules.Judged`: its steps
have not passed and its current step row holds an implementation completion; a passed task holds none, `PassedHolds`),
the tree does not linger, and the pull request is merged (into any branch) or closed without merging:
where it is settled against the row's commit (`SettledAt`: closed, or merged at another head) and `T`'s work is on main
(`WorkOnMain`: `T` on main, or the pull request merged to main), the hold ends by applying `T`'s step as work on main
(`PullRequestRules.onMainApplied`: `T` moves on, its passed head the head on main, the held commit kept in the row);
settled and not on main, it ends as the refusal the completion would have had at its own time
(`PullRequestRules.refused`: closed without merging, or naming the merged head; `T` enters its place again moved back,
its start owed with those words, and the held run ends failed); otherwise, merged at the row's commit, `T` moves on as
a report's move does (`PullRequestRules.moved`). -/
>>>>>>> 547127feac86971aed9b1fa7562948293e53745d
def HoldEndsRule (stepFn : State → Event → State × List Effect) : Prop :=
  ∀ (s : State) (t : Core.Time) (p : PullRequestEvent) (ti : Nat), PullRequestRules.Own s p → p.cause ≠ CauseReview →
    roundOnly p.cause = false →
    PullRequestRules.namedTask s p = some ti →
    PullRequestRules.Judged (s.tasks.getD ti default)
      (stepRow s (s.tasks.getD ti default)) →
    s.lingers = false →
    (p.pullRequest.state = PullRequestMerged ∨ p.pullRequest.state = PullRequestClosed) →
    stepFn s (NewPullRequest t p) =
      if PullRequestRules.SettledAt p.pullRequest (stepRow s (s.tasks.getD ti default)).commit
      then
        if PullRequestRules.WorkOnMain (s.tasks.getD ti default) p then
          PullRequestRules.onMainApplied s t p ti (s.tasks.getD ti default)
            (stepRow s (s.tasks.getD ti default))
        else PullRequestRules.refused s t p ti (s.tasks.getD ti default)
          (stepRow s (s.tasks.getD ti default))
      else PullRequestRules.moved s t p ti (s.tasks.getD ti default)
        (stepRow s (s.tasks.getD ti default))

/-- The copy ends every hold at a merge or a close (`step_implementing`, `pull_request_event_rule`). -/
theorem hold_ends_rule : HoldEndsRule step := by
  intro s t p ti ho hc hro hn hJ hl hm
  have hI : standing (s.tasks.getD ti default) = Implementing := by
    rw [CaseRules.standing_rule]; exact hJ.1
  rw [step_implementing s t p ti hn hI hc hro]
  show PullRequestRules.outcome s t p = _
  unfold PullRequestRules.outcome
  have hown : ¬ ¬ PullRequestRules.Own s p := fun h => h ho
  rw [RoundRules.ite_f hown]
  simp only [hn]
  rw [RoundRules.ite_f (fun h => h hJ.1), RoundRules.ite_t hJ]
  by_cases hS : PullRequestRules.SettledAt p.pullRequest
      (stepRow s (s.tasks.getD ti default)).commit
  · rw [RoundRules.ite_t hS, RoundRules.ite_t hS, RoundRules.ite_t hl]
  · have hmg : p.pullRequest.state = PullRequestMerged := by
      rcases hm with h | h
      · exact h
      · exact absurd (Or.inl h) hS
    have hh : (stepRow s (s.tasks.getD ti default)).commit = p.pullRequest.head :=
      Classical.byContradiction fun hne => hS (Or.inr ⟨hmg, fun h => hne h.symm⟩)
    have hA : s.lingers = false ∧ PullRequestRules.Applies p.pullRequest := ⟨hl, Or.inr hmg⟩
    rw [RoundRules.ite_f hS, RoundRules.ite_f hS, RoundRules.ite_t hh, RoundRules.ite_t hA]

/-- The task `id` has a next move at `place`: a start of it there is owed, or held for its agent. -/
def HasNextMove (s : State) (id : String) (place : Int64) : Prop :=
  (∃ o ∈ s.owed, o.task = id ∧ o.place = place) ∨ (∃ w ∈ s.agentWaiters, w.task = id ∧ w.place = place)

instance (s : State) (id : String) (place : Int64) : Decidable (HasNextMove s id place) := by
  unfold HasNextMove; infer_instance

/-- The effect a start's entry emits for it: the owed or held start of `id` at `place`, with `reason`. -/
def StartOf (id : String) (place : Int64) (reason : String) (g : Effect) : Prop :=
  (g.kind = EffectOweTask ∨ g.kind = EffectAwaitAgent) ∧ g.owe.task = id ∧ g.owe.place = place ∧ g.owe.reason = reason

theorem rememberRunningAgent_owed (q : Stepping) (t : Task) (step : LineStep) (claim : String) :
    (rememberRunningAgent q t step claim).s.owed = q.s.owed := by
  obtain ⟨ra, h⟩ := rememberRunningAgent_eq q t step claim
  rw [h]

theorem rememberRunningAgent_effects (q : Stepping) (t : Task) (step : LineStep) (claim : String) :
    (rememberRunningAgent q t step claim).effects = q.effects := by
  obtain ⟨ra, h⟩ := rememberRunningAgent_eq q t step claim
  rw [h]

/-- An entry of `T'` at its place, where `T'` stands at index `i` and no hold applies (its step neither a retro's nor a
merge's, and no children's hold from a notice of no phase), at a step that neither accepts nor merges, leaves `T'` a
next move there and emits the owed or held start of it there with the entry's reason (`enter_eq`, `holdsStart_none`,
`enterRest_ready` with `enterReady_owe`, `enterRest_busy` with `waitAgent_agentWaiters`, `Proofs.lean`). -/
theorem enter_nextMove (X : Stepping) (i : Nat) (T' : Task) (mb : Bool) (c : Handoff) (reason : String)
    (hti : (taskIndex X.s.tasks T'.id).1 = i) (hget : X.s.tasks.getD i default = T')
    (hhb : (heldBefore T').2 = false) (hacc : (stepAt T' T'.«at»).1.phase ≠ Accepting)
    (hmerge : (stepAt T' T'.«at»).1.phase ≠ Merging) :
    HasNextMove (enter X T' mb c reason default).s T'.id T'.«at» ∧
      ∃ g ∈ (enter X T' mb c reason default).effects, StartOf T'.id T'.«at» reason g := by
  have hF : (forgetRunningAgent X T'.id).s.tasks = X.s.tasks := by rw [forgetRunningAgent_spec]
  have hr : (retroHoldOf (forgetRunningAgent X T'.id).s T').2 = false := by
    unfold retroHoldOf
    cases h : heldBefore T' with
    | mk b a =>
      rw [h] at hhb
      dsimp only at hhb ⊢
      subst hhb
      rfl
  have hdp : (default : Notice).phase = "" := rfl
  have hc : childrenHold (forgetRunningAgent X T'.id) T' (default : Notice).phase = false := by
    unfold childrenHold openChildHolds
    simp [hdp, Planning, Implementing, Testing, Reviewing, StepPhase, Accepting]
  have hti' : (taskIndex (forgetRunningAgent X T'.id).s.tasks T'.id).1 = i := by rw [hF]; exact hti
  rw [enter_eq]
  dsimp only
  rw [clearSignOff_of_ne _ T' hacc, holdsStart_none hti' hr hc]
  simp only [hhb, Bool.false_and, Bool.false_eq_true, ↓reduceIte]
  rw [hti', hF, hget]
  have ha : ((stepAt T' T'.«at»).1.phase == Accepting) = false := by simpa using hacc
  unfold HasNextMove StartOf
  cases hb : agentBusy (forgetRunningAgent X T'.id).s T' (stepAt T' T'.«at»).1
      (claimOf (forgetRunningAgent X T'.id).s T' T'.«at»)
  · have hae : ((stepAt T' T'.«at»).1.phase == Merging && !T'.reruns.isEmpty) = false := by
      simp [hmerge]
    rw [enterRest_ready _ _ _ _ _ _ ha hb, afterEntry_of_ne hae]
    have ht : ((stepAt T' T'.«at»).1.phase == Merging && takesMergeNow (forgetRunningAgent X T'.id).s T') = false := by
      simp [hmerge]
    have hmb : ((stepAt T' T'.«at»).1.phase == Merging && T'.pullState == PullRequestMerged &&
        T'.pullMergedIntoIssueBase) = false := by
      simp [hmerge]
    rw [enterReady_owe _ _ _ _ _ _ _ _ ht hmb]
    have hcm : ¬ (((stepAt T' T'.«at»).1.phase == Merging && onMainByOwnPullRequest T') = true) := by
      simp [hmerge]
    dsimp only
    rw [if_neg hcm, tellEnded_spec]
    dsimp only
    rw [rememberRunningAgent_owed, rememberRunningAgent_effects]
    refine ⟨Or.inl ?_, ?_⟩
    · simp
    · simp [owedEffects, or_and_right, exists_or]
  · rw [enterRest_busy _ _ _ _ _ _ ha hb]
    dsimp only
    rw [tellEnded_spec]
    dsimp only
    refine ⟨Or.inr ?_, ?_⟩
    · rw [waitAgent_agentWaiters]
      exact ⟨_, mem_put_self _ _ _, rfl, rfl⟩
    · rw [waitAgent_eq]
      simp [or_and_right, exists_or]

/-- A next move and a start's effect are kept by an `emit` after them. -/
theorem nextMove_emit {E : Stepping} {f : Effect} {id : String} {place : Int64} {P : Effect → Prop}
    (h : HasNextMove E.s id place ∧ ∃ g ∈ E.effects, P g) :
    HasNextMove (emit E f).2.s id place ∧ ∃ g ∈ (emit E f).2.effects, P g := by
  rw [emit_eq]
  obtain ⟨hn, g, hg, hP⟩ := h
  exact ⟨hn, g, List.mem_append_left _ hg, hP⟩

private theorem phase_at_implementation_standing {T : Task} {p : Phase}
    (h : standing T = p) (hp : p = Implementing ∨ p = StepPhase) :
    (stepAt T T.«at»).1.phase = p := by
  unfold standing at h
  rcases hs : stepAt T T.«at» with ⟨step, ok⟩
  rw [hs] at h
  simp only [] at h ⊢
  split at h
  · split at h
    · exact h
    · rcases hp with rfl | rfl <;> exact absurd h (by decide)
  · rcases hp with rfl | rfl <;> repeat' (first | exact absurd h (by decide) | split at h)

/-- A held built-in implementation is at an implementing step. -/
theorem phase_of_standing {T : Task} (h : standing T = Implementing) :
    (stepAt T T.«at»).1.phase = Implementing :=
  phase_at_implementation_standing h (Or.inl rfl)

/-- The task the merge's refusal enters, as `endHold` puts it: its wait cleared and its pass count raised. -/
def reentered (T : Task) : Task := { T with wait := "", pass := T.pass + 1 }

/-- The merge's refusal of a held completion, whole: from the stepping where the pull request is p's, `T` is put at its
index as `reentered` and enters its place again moved back, carrying no report, since the merge refused the one it
held, the start it owes with the words the completion would have been refused with, naming the merged head, and no
phase told (`Entry`); then the held run ends failed, returned to `T`'s place. -/
theorem refused_entry (s : State) (t : Core.Time) (p : PullRequestEvent) (ti : Nat)
    (hn : PullRequestRules.namedTask s p = some ti) :
    Entry { s := PullRequestRules.recorded s p, effects := [], «at» := t } ti (reentered (s.tasks.getD ti default)) true
      default
      (settledPullRequestWords (s.tasks.getD ti default).id
        (stepRow s (s.tasks.getD ti default)).commit p.pullRequest) default
      [{ (default : Effect) with
        kind := EffectEndStep,
        step := { PullRequestRules.rowRun s (s.tasks.getD ti default)
          (stepRow s (s.tasks.getD ti default)) with
            result := ResultFailed, returnedTo := (s.tasks.getD ti default).«at» } }]
      (PullRequestRules.refused s t p ti (s.tasks.getD ti default)
        (stepRow s (s.tasks.getD ti default))).1
      (PullRequestRules.refused s t p ti (s.tasks.getD ti default)
        (stepRow s (s.tasks.getD ti default))).2 := by
  have hT : taskIndex s.tasks p.task = (ti, true) := by
    rw [PullRequestRules.taskIndex_eq]
    unfold PullRequestRules.namedTask at hn
    rw [hn]
  obtain ⟨hlt, hid⟩ := taskIndex_found_proof (l := s.tasks) (id := p.task) (by rw [hT])
  rw [hT] at hlt hid
  have hti : (taskIndex s.tasks (reentered (s.tasks.getD ti default)).id).1 = ti := by
    show (taskIndex s.tasks (s.tasks.getD ti default).id).1 = ti
    rw [hid, hT]
  obtain ⟨-, -, -, hE⟩ := enters (B := { s := PullRequestRules.recorded s p, effects := [], «at» := t })
    (T' := reentered (s.tasks.getD ti default)) rfl hti hlt true default
    (settledPullRequestWords (s.tasks.getD ti default).id
      (stepRow s (s.tasks.getD ti default)).commit p.pullRequest) default
  have h := enters_extend [{ (default : Effect) with
    kind := EffectEndStep,
    step := { PullRequestRules.rowRun s (s.tasks.getD ti default)
      (stepRow s (s.tasks.getD ti default)) with
        result := ResultFailed, returnedTo := (s.tasks.getD ti default).«at» } }] hE
  unfold PullRequestRules.refused endHold
  dsimp only [Id.run, pure, bind]
  rw [show ∀ (E : Stepping) (f : Effect), (emit E f).2 = emitAll E [f] from fun _ _ => rfl, emitAll_stamped]
  exact h

<<<<<<< HEAD
/-- A task the merge's refusal enters has a next move in implementing: its start at its place, whose step is of the
implementing phase, is owed or held for its agent, and the refusal's words, naming the merged head, are that start's
reason. -/
theorem refused_next_move (s : State) (t : Core.Time) (p : PullRequestEvent) (ti : Nat)
    (hn : PullRequestRules.namedTask s p = some ti)
    (hI : standing (s.tasks.getD ti default) = Implementing) :
    (stepAt (s.tasks.getD ti default) (s.tasks.getD ti default).«at»).1.phase = Implementing ∧
      HasNextMove (PullRequestRules.refused s t p ti (s.tasks.getD ti default)
        (stepRow s (s.tasks.getD ti default))).1
||||||| merged common ancestors
/-- A task the merge's refusal enters has a next move in implementing: its start at its place, whose step is of the
implementing phase, is owed or held for its agent, and the refusal's words, naming the merged head, are that start's
reason. -/
theorem refused_next_move (s : State) (t : Core.Time) (p : PullRequestEvent) (ti : Nat)
    (hn : PullRequestRules.namedTask s p = some ti)
    (hI : standing (s.tasks.getD ti default) = Implementing) :
    (stepAt (s.tasks.getD ti default) (s.tasks.getD ti default).«at»).1.phase = Implementing ∧
      HasNextMove (PullRequestRules.refused s t p ti (s.tasks.getD ti default) (stepRow s (s.tasks.getD ti default))).1
=======
/-- Ending a hold by refusal owes or holds a start of the same step, carrying the refusal's words. -/
private theorem refused_next_move_at (s : State) (t : Core.Time) (p : PullRequestEvent) (ti : Nat)
    (hn : PullRequestRules.namedTask s p = some ti) {phase : Phase}
    (hs : standing (s.tasks.getD ti default) = phase) (hI : phase = Implementing ∨ phase = StepPhase) :
    (stepAt (s.tasks.getD ti default) (s.tasks.getD ti default).«at»).1.phase = phase ∧
      HasNextMove (PullRequestRules.refused s t p ti (s.tasks.getD ti default) (stepRow s (s.tasks.getD ti default))).1
>>>>>>> 547127feac86971aed9b1fa7562948293e53745d
        (s.tasks.getD ti default).id (s.tasks.getD ti default).«at» ∧
      ∃ g ∈ (PullRequestRules.refused s t p ti (s.tasks.getD ti default)
          (stepRow s (s.tasks.getD ti default))).2,
        StartOf (s.tasks.getD ti default).id (s.tasks.getD ti default).«at»
<<<<<<< HEAD
          (settledPullRequestWords (s.tasks.getD ti default).id
            (stepRow s (s.tasks.getD ti default)).commit p.pullRequest) g := by
  have hp : (stepAt (s.tasks.getD ti default) (s.tasks.getD ti default).«at»).1.phase = Implementing :=
    phase_of_standing hI
||||||| merged common ancestors
          (settledPullRequestWords (s.tasks.getD ti default).id (stepRow s (s.tasks.getD ti default)).commit
            p.pullRequest) g := by
  have hp : (stepAt (s.tasks.getD ti default) (s.tasks.getD ti default).«at»).1.phase = Implementing :=
    phase_of_standing hI
=======
          (settledPullRequestWords (s.tasks.getD ti default).id (stepRow s (s.tasks.getD ti default)).commit
            p.pullRequest) g := by
  have hp := phase_at_implementation_standing hs hI
>>>>>>> 547127feac86971aed9b1fa7562948293e53745d
  have hp' : (stepAt (reentered (s.tasks.getD ti default)) (reentered (s.tasks.getD ti default)).«at»).1.phase =
      phase := hp
  have hT : taskIndex s.tasks p.task = (ti, true) := by
    rw [PullRequestRules.taskIndex_eq]
    unfold PullRequestRules.namedTask at hn
    rw [hn]
  obtain ⟨hlt, hid⟩ := taskIndex_found_proof (l := s.tasks) (id := p.task) (by rw [hT])
  rw [hT] at hlt hid
  have hhb : (heldBefore (reentered (s.tasks.getD ti default))).2 = false := by
    unfold heldBefore
    rw [hp']
    rcases hI with rfl | rfl <;> simp [Implementing, StepPhase, Retro, Merging]
  have hacc : (stepAt (reentered (s.tasks.getD ti default)) (reentered (s.tasks.getD ti default)).«at»).1.phase ≠
      Accepting := by
    rw [hp']
    rcases hI with rfl | rfl <;> decide
  have hmerge : (stepAt (reentered (s.tasks.getD ti default)) (reentered (s.tasks.getD ti default)).«at»).1.phase ≠
      Merging := by
    rw [hp']
    rcases hI with rfl | rfl <;> decide
  have hti : (taskIndex (s.tasks.set ti (reentered (s.tasks.getD ti default)))
      (reentered (s.tasks.getD ti default)).id).1 = ti := by
    rw [taskIndex_set (l := s.tasks) (i := ti) (x := reentered (s.tasks.getD ti default)) rfl]
    show (taskIndex s.tasks (s.tasks.getD ti default).id).1 = ti
    rw [hid, hT]
  have hget : (s.tasks.set ti (reentered (s.tasks.getD ti default))).getD ti default =
      reentered (s.tasks.getD ti default) := getD_set_self_proof hlt
  have hE := enter_nextMove
    { s := { PullRequestRules.recorded s p with tasks := putTask s.tasks ti (reentered (s.tasks.getD ti default)) },
      effects := [], «at» := t } ti (reentered (s.tasks.getD ti default)) true default
    (settledPullRequestWords (s.tasks.getD ti default).id
      (stepRow s (s.tasks.getD ti default)).commit p.pullRequest) hti hget hhb hacc hmerge
  refine ⟨hp, ?_⟩
  unfold PullRequestRules.refused endHold
  dsimp only [Id.run, pure, bind]
  exact nextMove_emit hE

/-- The built-in implementation has a next move at its implementing step, with the refusal as its reason. -/
theorem refused_next_move (s : State) (t : Core.Time) (p : PullRequestEvent) (ti : Nat)
    (hn : PullRequestRules.namedTask s p = some ti)
    (hI : standing (s.tasks.getD ti default) = Implementing) :
    (stepAt (s.tasks.getD ti default) (s.tasks.getD ti default).«at»).1.phase = Implementing ∧
      HasNextMove (PullRequestRules.refused s t p ti (s.tasks.getD ti default) (stepRow s (s.tasks.getD ti default))).1
        (s.tasks.getD ti default).id (s.tasks.getD ti default).«at» ∧
      ∃ g ∈ (PullRequestRules.refused s t p ti (s.tasks.getD ti default) (stepRow s (s.tasks.getD ti default))).2,
        StartOf (s.tasks.getD ti default).id (s.tasks.getD ti default).«at»
          (settledPullRequestWords (s.tasks.getD ti default).id (stepRow s (s.tasks.getD ti default)).commit
            p.pullRequest) g :=
  refused_next_move_at s t p ti hn hI (Or.inl rfl)

/-- LEGION's rulings of 2026-12-18 16:29Z and 17:48Z over a step function: a held task whose hold a merge or a close ends
<<<<<<< HEAD
as a refusal has a next move. Where an own pull request event, no review (as in `AppliesAtOwnHead`), names `T`, which
is held (`PullRequestRules.Judged`: it stands at implementing, its steps not passed, since a passed task holds no
completion, `PassedHolds`), the tree not lingering, the pull request settled against the held completion's commit
(closed without merging, or merged, into any branch, at another head), and `T`'s work not on main (LEGION 20:12Z: a
task whose work is on main moves on instead), `T`'s start at its place is owed after the event, or held for its
agent. Restated for Go 9025f0e6 (old form: no premise `roundOnly p.cause = false`): a fact only the round reads is no
gate event (`round_only_keeps`). -/
||||||| merged common ancestors
as a refusal has a next move. Where an own pull request event names `T`, which is held (`PullRequestRules.Judged`: it
stands at implementing, its steps not passed, since a passed task holds no completion, `PassedHolds`), the tree not
lingering, the pull request settled against the held completion's commit (closed without merging, or merged, into any
branch, at another head), and `T`'s work not on main (LEGION 20:12Z: a task whose work is on main moves on instead),
`T`'s start at its place is owed after the event, or held for its agent. -/
=======
as a refusal has a next move. Where an own pull request event names `T`, whose current step row holds an
implementation completion and whose steps have not passed (`PullRequestRules.Judged`), the tree not lingering,
the pull request settled against the held completion's commit (closed without merging, or merged, into any
branch, at another head), and `T`'s work not on main (LEGION 20:12Z: a task whose work is on main moves on instead),
`T`'s start at its place is owed after the event, or held for its agent. -/
>>>>>>> 547127feac86971aed9b1fa7562948293e53745d
def NextMoveAfterEnd (stepFn : State → Event → State × List Effect) : Prop :=
  ∀ (s : State) (t : Core.Time) (p : PullRequestEvent) (ti : Nat), PullRequestRules.Own s p → p.cause ≠ CauseReview →
    roundOnly p.cause = false →
    PullRequestRules.namedTask s p = some ti →
    PullRequestRules.Judged (s.tasks.getD ti default)
      (stepRow s (s.tasks.getD ti default)) →
    s.lingers = false →
    PullRequestRules.SettledAt p.pullRequest (stepRow s (s.tasks.getD ti default)).commit →
    ¬ PullRequestRules.WorkOnMain (s.tasks.getD ti default) p →
    HasNextMove (stepFn s (NewPullRequest t p)).1 (s.tasks.getD ti default).id (s.tasks.getD ti default).«at»

/-- The copy leaves such a task a next move at the same step. -/
theorem ended_hold_next_move : NextMoveAfterEnd step := by
  intro s t p ti ho hc hro hn hJ hl hS hW
  have hm : p.pullRequest.state = PullRequestMerged ∨ p.pullRequest.state = PullRequestClosed := by
    rcases hS with h | ⟨h, -⟩
    · exact Or.inr h
    · exact Or.inl h
<<<<<<< HEAD
  rw [hold_ends_rule s t p ti ho hc hro hn hJ hl hm, RoundRules.ite_t hS, RoundRules.ite_f hW]
  have hI : standing (s.tasks.getD ti default) = Implementing := by
    rw [CaseRules.standing_rule]; exact hJ.1
  exact (refused_next_move s t p ti hn hI).2.1
||||||| merged common ancestors
  rw [hold_ends_rule s t p ti ho hn hJ hl hm, RoundRules.ite_t hS, RoundRules.ite_f hW]
  have hI : standing (s.tasks.getD ti default) = Implementing := by
    rw [CaseRules.standing_rule]; exact hJ.1
  exact (refused_next_move s t p ti hn hI).2.1
=======
  rw [hold_ends_rule s t p ti ho hn hJ hl hm, RoundRules.ite_t hS, RoundRules.ite_f hW]
  let T := s.tasks.getD ti default
  change PullRequestRules.Judged T (stepRow s T) at hJ
  simp only [PullRequestRules.Judged, ← CaseRules.standing_rule] at hJ
  have hI : implementationCompletion T (standing T) (stepRow s T).verdict = true := by
    first | exact hJ.1 | exact hJ.2.1 | exact hJ.2.2.1
  simp only [implementationCompletion, Bool.or_eq_true, Bool.and_eq_true, beq_iff_eq, and_assoc] at hI
  have hPhase : standing T = Implementing ∨ standing T = StepPhase :=
    hI.elim Or.inl (fun h => Or.inr h.1)
  exact (refused_next_move_at s t p ti hn rfl hPhase).2.1
>>>>>>> 547127feac86971aed9b1fa7562948293e53745d

/-- LEGION's ruling of 2026-12-18 20:12Z: where the hold of a task whose work is on main ends as work on main, the
task's passed head is the head on main (`mainHead`: the merged head where its own pull request merged to main). -/
theorem onMainApplied_passedHead (s : State) (t : Core.Time) (p : PullRequestEvent) (ti : Nat) (T : Task) (row : Row)
    (hti : ti < s.tasks.length) (hN : (s.tasks.map (·.id)).Nodup) :
    ((PullRequestRules.onMainApplied s t p ti T row).1.tasks.getD ti default).passedHead =
      mainHead T p.pullRequest := by
  unfold PullRequestRules.onMainApplied applyOnMain
  have hids := (SettleFrame.moveOn_frame
    { s := { PullRequestRules.recorded s p with movedAt := t }, effects := [], «at» := t } ti
    (PullRequestRules.carried T row) (PullRequestRules.phaseFinished s T row)
    (PullRequestRules.rowRun s T row) hti hN).1.1.2.2.1
  have hlen := congrArg List.length hids
  simp only [List.length_map] at hlen
  simp only [putTask]
  rw [getD_set_self_proof (by rw [hlen]; exact hti)]

/-! ## The refusal on a settled pull request -/

/-- LEGION's rulings of 2026-12-18 09:36Z and 15:40Z over a step function: a current completion at implementing that
rules 1 to 14a pass, while its task's own pull request is closed without merging, or merged, into any branch, at
another head than its commit, is refused 409 HANDOFF_NO_PULL_REQUEST: the answer is that one refusal, and the state is
as it was but for the effect allocator, so the task stays at implementing and nothing is recorded. -/
def SettledRefusedRule (stepFn : State → Event → State × List Effect) : Prop :=
  ∀ (s : State) (t : Core.Time) (r : Report), Judged s r → Current s r → s.lingers = false →
    ¬ ReturnRefused s r → ¬ ForwardFenced s r → Case.stands s r = Implementing →
    AttestRules.Settled s.pullRequest r → Refused s 409 "HANDOFF_NO_PULL_REQUEST" (stepFn s (NewReport t r))

/-- The copy refuses the completion on a settled pull request (clause 12 of `valid_report_advances`). -/
theorem settled_refused_rule : SettledRefusedRule step := by
  intro s t r hJ hC hl hR hF hI hp
  have hcode : AttestRules.attestCode s (Case.task s r) (Case.row s r) (Case.entry s r) r (Case.current s r)
      (Case.late s r) = "HANDOFF_NO_PULL_REQUEST" :=
<<<<<<< HEAD
    (attestCode_settled_iff _ _ _ _ _ _ _).mpr ⟨hC, hI, hp⟩
  have hst := stands_step hI (by decide) (by decide) (by decide) (by decide) (by decide)
  have hnw := not_writesAcceptance hJ hC hst.1 (by rw [hst.2]; decide)
||||||| merged common ancestors
    (attestCode_settled_iff _ _ _ _ _ _ _).mpr ⟨hC, hI, hp⟩
=======
    (attestCode_settled_iff _ _ _ _ _ _ _).mpr ⟨hC, by
      change implementationCompletion (Case.task s r) (Case.stands s r) r.verdict = true
      rw [hI]
      rfl, hp⟩
>>>>>>> 547127feac86971aed9b1fa7562948293e53745d
  have hA : AttestRefused s r := by
    unfold AttestRefused
    exact ⟨hJ, Or.inl hC, hnw, hl, hR, hF, by unfold AttestationRefused; rw [hcode]; decide⟩
  obtain ⟨-, -, -, -, -, -, -, -, -, -, -, h12, -⟩ := valid_report_advances.at s t r
  have h := h12 hA
  rwa [hcode] at h

/-! ## A review event at implementing -/

namespace ReviewAtImplementing

/-- The implementer's row of `T` in `rows`, where one is kept: `PullRequestRules.implementerRow` reads it. -/
def implRow (rows : List Row) (T : Task) : Option Row :=
  rows.find? fun w => w.task == T.id && w.place == CaseRules.rolePlaceOf T Implementer && w.role == Implementer

/-- What a review event of `T`, standing at implementing at index `ti`, keeps of the stepping `Y`: `T` stands at `ti`
but for its reruns and its round, and `T`'s implementer's row is the one `rows` hold. -/
def Kept (rows : List Row) (ti : Nat) (T : Task) (Y : Stepping) : Prop :=
  ti < Y.s.tasks.length ∧ (∃ reruns round, Y.s.tasks.getD ti default = { T with reruns, round }) ∧
    implRow Y.s.rows T = implRow rows T

variable {rows : List Row} {ti : Nat} {T : Task}

theorem kept_upd {Y Y' : Stepping} (h : Kept rows ti T Y) (ht : Y'.s.tasks = Y.s.tasks)
    (hr : Y'.s.rows = Y.s.rows) : Kept rows ti T Y' := by
  obtain ⟨h1, h2, h3⟩ := h
  refine ⟨?_, ?_, ?_⟩
  · rw [ht]; exact h1
  · rw [ht]; exact h2
  · rw [hr]; exact h3

theorem kept_ite {c : Prop} [Decidable c] {a b : Id Stepping} (ha : Kept rows ti T a) (hb : Kept rows ti T b) :
    Kept rows ti T (@ite (Id Stepping) c _ a b) := by
  split
  · exact ha
  · exact hb

theorem kept_ite' {c : Prop} [Decidable c] {a b : Stepping} (ha : Kept rows ti T a) (hb : Kept rows ti T b) :
    Kept rows ti T (if c then a else b) := by
  split
  · exact ha
  · exact hb

/-- The task at `ti` stands where `T` stands: `standing` reads neither the reruns nor the round. -/
theorem standing_of_kept {Y : Stepping} (h : Kept rows ti T Y) :
    standing (Y.s.tasks.getD ti default) = standing T := by
  obtain ⟨-, ⟨rr, rd, hg⟩, -⟩ := h
  rw [hg]
  rfl

theorem find_set_of_false {α : Type} (p : α → Bool) {v : α} (hv : p v = false) :
    ∀ (l : List α) (i : Nat), (∀ h : i < l.length, p l[i] = false) → (l.set i v).find? p = l.find? p
  | [], _, _ => rfl
  | a :: l, 0, h => by
    have ha : p a = false := h (by simp)
    simp [ha, hv]
  | a :: l, i + 1, h => by
    simp only [List.set_cons_succ, List.find?_cons]
    rw [find_set_of_false p hv l i fun hi => h (by simp; omega)]

/-- A row written of another role than the implementer's leaves every implementer's row as it was. -/
theorem implRow_putRow (rs : List Row) {w : Row} (U : Task) (hw : w.role ≠ Implementer) :
    implRow (putRow rs w) U = implRow rs U := by
  have hp : (w.task == U.id && w.place == CaseRules.rolePlaceOf U Implementer && w.role == Implementer) = false := by
    simp [hw]
  unfold implRow putRow put
  have hf := @binarySearchFunc_found _ _ _ rs w
    (fun x y => (compare x.task y.task).then <| (compare x.place y.place).then (compare x.role y.role))
  generalize binarySearchFunc rs w
    (fun x y => (compare x.task y.task).then <| (compare x.place y.place).then (compare x.role y.role)) = q at hf
  obtain ⟨i, found⟩ := q
  cases found
  · simp only [Bool.false_eq_true, ↓reduceIte, List.find?_append, List.find?_cons, hp]
    rw [← List.find?_append, List.take_append_drop]
  · obtain ⟨hi, hc⟩ := hf rfl
    simp only [↓reduceIte]
    refine find_set_of_false (fun x : Row =>
      x.task == U.id && x.place == CaseRules.rolePlaceOf U Implementer && x.role == Implementer) hp rs i fun hi' => ?_
    have hk := (rowOrder_eq hc).2.2
    simp only [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hi', Option.getD_some] at hk
    simp [hk, hw]

theorem kept_putRow {Y Y' : Stepping} (h : Kept rows ti T Y) (w : Row) (ht : Y'.s.tasks = Y.s.tasks)
    (hr : Y'.s.rows = putRow Y.s.rows w) (hw : w.role ≠ Implementer) : Kept rows ti T Y' := by
  obtain ⟨h1, h2, h3⟩ := h
  refine ⟨?_, ?_, ?_⟩
  · rw [ht]; exact h1
  · rw [ht]; exact h2
  · rw [hr, implRow_putRow _ _ hw]; exact h3

/-- The reviewer's row is no implementer's row. -/
theorem reviewerRow_ne (rs : List Row) (id : String) (place : Int64) :
    (rowAt rs id place Reviewer).role ≠ Implementer := by
  rw [(rowAt_key rs id place Reviewer).2.2]
  decide

/-- A write of the task at `ti` that keeps it but for its reruns or its round keeps it. -/
theorem kept_putTask {Y Y' : Stepping} (h : Kept rows ti T Y) (f : Task → Task)
    (hf : ∀ rr rd, ∃ rr' rd', f { T with reruns := rr, round := rd } = { T with reruns := rr', round := rd' })
    (ht : Y'.s.tasks = putTask Y.s.tasks ti (f (Y.s.tasks.getD ti default))) (hr : Y'.s.rows = Y.s.rows) :
    Kept rows ti T Y' := by
  obtain ⟨h1, ⟨rr, rd, hg⟩, h3⟩ := h
  obtain ⟨rr', rd', hf'⟩ := hf rr rd
  refine ⟨?_, ⟨rr', rd', ?_⟩, ?_⟩
  · rw [ht]; simp only [putTask, List.length_set]; exact h1
  · rw [ht]; simp only [putTask]; rw [getD_set_self_proof h1, hg, hf']
  · rw [hr]; exact h3

theorem oweRerun_off {Y : Stepping} {why : String} (h : standing (Y.s.tasks.getD ti default) ≠ Merging) :
    oweRerun Y ti why = Y := by
  have hb : (standing (Y.s.tasks.getD ti default) == Merging) = false := by simpa using h
  unfold oweRerun
  dsimp only
  split
  · rfl
  · simp only [hb, Bool.and_false, Bool.false_eq_true, ↓reduceIte]

theorem tellMerger_off {Y : Stepping} (h : standing (Y.s.tasks.getD ti default) ≠ Merging) :
    tellMerger Y ti = Y := by
  have hb : (standing (Y.s.tasks.getD ti default) != Merging) = true := by simpa using h
  unfold tellMerger
  simp only [id_pure, id_run, hb, Bool.true_or, ↓reduceIte]

theorem kept_oweRerun {Y : Stepping} {why : String} (hM : standing T ≠ Merging) (h : Kept rows ti T Y) :
    Kept rows ti T (oweRerun Y ti why) := by
  rw [oweRerun_off fun he => hM ((standing_of_kept h).symm.trans he)]
  exact h

theorem kept_tellMerger {Y : Stepping} (hM : standing T ≠ Merging) (h : Kept rows ti T Y) :
    Kept rows ti T (tellMerger Y ti) := by
  rw [tellMerger_off fun he => hM ((standing_of_kept h).symm.trans he)]
  exact h

theorem kept_rerunAgain {Y : Stepping} {why : String} {stale : List Int64} {newCommit : Bool}
    (hM : standing T ≠ Merging) (h : Kept rows ti T Y) : Kept rows ti T (rerunAgain Y ti why stale newCommit) := by
  have hP : ∀ (Y' : Stepping), Y'.s.tasks = putTask Y.s.tasks ti
      { Y.s.tasks.getD ti default with reruns := joinReruns (Y.s.tasks.getD ti default) stale } →
      Y'.s.rows = Y.s.rows → Kept rows ti T Y' := fun Y' ht hr =>
    kept_putTask h (fun u => { u with reruns := joinReruns u stale }) (fun _ rd => ⟨_, rd, rfl⟩) ht hr
  unfold rerunAgain
  obtain ⟨ow, L, ws, E, -, hs⟩ := supersedeReruns_eq Y (Y.s.tasks.getD ti default)
  simp only [hs]
  have key : ∀ (c : Bool) (X : Stepping), Kept rows ti T X →
      Kept rows ti T (if c = true then oweRerun X ti why else X) := by
    intro c X hX
    split
    · exact kept_oweRerun hM hX
    · exact hX
  exact kept_tellMerger hM (key _ _ (hP _ rfl rfl))

theorem kept_resetApproval {Y : Stepping} {why : String} {stale : List Int64} {newCommit : Bool}
    (hM : standing T ≠ Merging) (h : Kept rows ti T Y) : Kept rows ti T (resetApproval Y ti why stale newCommit) := by
  unfold resetApproval
  split
  · exact h
  · dsimp only
    split
    · exact kept_rerunAgain hM (kept_upd h rfl rfl)
    · exact kept_upd h rfl rfl

theorem kept_resetOn {Y : Stepping} {x : OwnEvent} (hM : standing T ≠ Merging) (h : Kept rows ti T Y) :
    Kept rows ti T (resetOn Y ti x) := by
  unfold resetOn
  split
  · dsimp only
    split
    · exact kept_resetApproval hM h
    · split
      · exact kept_rerunAgain hM h
      · exact h
  · exact h

theorem kept_loop {α : Type} (l : List α) (init : Stepping × Nat)
    (f : α → Stepping × Nat → Id (ForInStep (Stepping × Nat))) (h0 : Kept rows ti T init.1)
    (hf : ∀ a b, Kept rows ti T b.1 → Kept rows ti T (ForInStep.run (f a b)).1) :
    Kept rows ti T (forIn l init f).1 :=
  forIn_invariant l init f (fun b => Kept rows ti T b.1) h0 hf

/-- A task at implementing stands in no review round: neither at its review step nor at its review step's rerun at its
merge. -/
theorem roundStands_off {u : Task} (h : standing u = Implementing) : roundStands u = false := by
  have h1 : (Implementing == Reviewing) = false := by decide
  have h2 : (Implementing == Merging) = false := by decide
  simp only [roundStands, reviewRerun, h, h1, h2, Bool.false_and, Bool.false_or]

/-- A task at implementing runs (or passed), so it is not held from its round's place: `roundHeld` is false. -/
theorem roundHeld_off {u : Task} (h : standing u = Implementing) : roundHeld u = false := by
  have hs : (u.state == TaskHeld) = false := by
    cases hb : (u.state == TaskHeld)
    · rfl
    · have he : u.state = TaskHeld := by simpa using hb
      have c1 : (TaskHeld == TaskRunning || TaskHeld == TaskPassed) = false := by decide
      have c2 : (TaskHeld == TaskHeldForChildren || TaskHeld == TaskHeld) = true := by decide
      have hH : standing u = Held := by
        unfold standing
        rw [he]
        simp only [c1, c2, Bool.false_eq_true, ↓reduceIte]
      rw [hH] at h
      exact absurd h (by decide)
  simp only [roundHeld, hs, Bool.false_and]

/-- The review of a task at implementing: it records the review, may reset the approval, which joins stale steps to
the task's reruns, and moves nothing. -/
theorem reviewOn_kept (X : Stepping) (rv : Review) (hI : standing T = Implementing) (hX : Kept rows ti T X) :
    Kept rows ti T (reviewOn X ti rv) := by
  have hst : standing (X.s.tasks.getD ti default) = Implementing := (standing_of_kept hX).trans hI
  have hrs : roundStands (X.s.tasks.getD ti default) = false := roundStands_off hst
  have hrh : roundHeld (X.s.tasks.getD ti default) = false := roundHeld_off hst
  have hsm : (standing (X.s.tasks.getD ti default) != Merging) = true := by rw [hst]; decide
  have hM : standing T ≠ Merging := by rw [hI]; decide
  unfold reviewOn
  by_cases ho : (X.s.pullRequest.state != "" && rv.repo == X.s.pullRequest.repo &&
      rv.number == X.s.pullRequest.number) = true
  · simp only [ho, hrs, hrh, hsm, Id.run, id_pure, id_bind, Bool.not_true, Bool.not_false, Bool.and_self,
      Bool.false_and, Bool.false_eq_true, ↓reduceIte]
    repeat' (first | with_reducible apply kept_ite | with_reducible apply kept_ite')
    all_goals first
      | exact hX
      | exact kept_upd hX rfl rfl
      | exact kept_putRow (kept_upd hX rfl rfl) _ rfl rfl (reviewerRow_ne _ _ _)
      | exact kept_putRow hX _ rfl rfl (reviewerRow_ne _ _ _)
      | exact kept_resetOn hM (kept_upd hX rfl rfl)
      | exact kept_resetOn hM hX
      | (refine kept_resetOn hM (kept_loop _ _ _ ?_ fun a b hb => ?_)
         · first | exact hX | exact kept_putRow hX _ rfl rfl (reviewerRow_ne _ _ _)
         · split <;> first | exact hb | exact kept_upd hb rfl rfl)
  · have hf : (X.s.pullRequest.state != "" && rv.repo == X.s.pullRequest.repo &&
        rv.number == X.s.pullRequest.number) = false := by simpa using ho
    simp only [hf, hrs, hrh, Id.run, id_pure, id_bind, Bool.not_false, Bool.and_self, Bool.true_and, Bool.false_and,
      Bool.false_eq_true, ↓reduceIte]
    repeat' (first | with_reducible apply kept_ite | with_reducible apply kept_ite')
    all_goals first
      | exact hX
      | exact kept_upd hX rfl rfl
      | (refine kept_loop _ _ _ ?_ fun a b hb => ?_
         · first | exact hX | exact kept_putRow hX _ rfl rfl (reviewerRow_ne _ _ _)
         · split <;> first | exact hb | exact kept_upd hb rfl rfl)

theorem kept_emit {Y : Stepping} (f : Effect) (h : Kept rows ti T Y) : Kept rows ti T (emit Y f).2 := by
  rw [emit_eq]
  exact kept_upd h rfl rfl

/-- The round obligation ended (`endRound`): the task alike but for its round. -/
theorem kept_endRound {Y : Stepping} (h : Kept rows ti T Y) : Kept rows ti T (endRound Y ti) := by
  unfold endRound
  dsimp only
  split
  · exact kept_putTask (kept_emit _ h) (fun u => { u with round := 0 }) (fun rr _ => ⟨rr, 0, rfl⟩) rfl rfl
  · exact h

/-- The round after the review, at a task in no round: the end of its obligation alone (`endRound`), which clears at
most the task's round. -/
theorem roundAfter_kept (X : Stepping) (by_ : String) (hI : standing T = Implementing) (hX : Kept rows ti T X) :
    Kept rows ti T (roundAfter X ti by_) := by
  have hrs : roundStands (X.s.tasks.getD ti default) = false :=
    roundStands_off ((standing_of_kept hX).trans hI)
  unfold roundAfter
  simp only [hrs, Bool.false_and, Bool.false_eq_true, ↓reduceIte, Id.run, id_pure]
  exact kept_endRound hX

end ReviewAtImplementing

open ReviewAtImplementing in
/-- The companion of the premise `p.cause ≠ CauseReview` of `AppliesAtOwnHead`, `HoldEndsRule` and `NextMoveAfterEnd`: a
review event (`cause` `review`) whose named task `T` stands at implementing, with or without a held completion, moves
nothing of `T`. S3's widened event hands a change of the pull request of a task at implementing to the implementing
gate (`Step.lean:1134`, `standing t == Implementing && p.cause != CauseReview`), so a review event takes the round's
path instead (`reviewOn`, then `roundAfter`). At implementing `T` stands in no round (`roundStands` is false), so
`reviewOn` only records the review, or resets the approval, and `roundAfter` settles nothing; what follows is the
round's wait on GitHub. After the event the task at `T`'s index stands where `T` stood (`«at»`, `state` and `wait`),
differs from `T` at most in its reruns and its round, and its implementer's row, the held completion
(`PullRequestRules.implementerRow`), is unchanged. The reruns and the round are not claimed kept, though a person's
request for changes while the approval reads yes resets the approval and, since Go 095e77b9, joins no stale steps to
the reruns of a task off its merge (`resetApproval`); the wait on GitHub may end the round obligation (`endRound`). -/
theorem review_at_implementing_keeps (s : State) (t : Core.Time) (p : PullRequestEvent) (ti : Nat)
    (hc : p.cause = CauseReview) (hn : PullRequestRules.namedTask s p = some ti)
    (hI : standing (s.tasks.getD ti default) = Implementing) :
    let T := s.tasks.getD ti default
    let T' := (step s (NewPullRequest t p)).1.tasks.getD ti default
    T'.«at» = T.«at» ∧ T'.state = T.state ∧ T'.wait = T.wait ∧ (∃ reruns round, T' = { T with reruns, round }) ∧
      PullRequestRules.implementerRow (step s (NewPullRequest t p)).1 T' = PullRequestRules.implementerRow s T := by
  intro T T'
  have hT : taskIndex s.tasks p.task = (ti, true) := by
    rw [PullRequestRules.taskIndex_eq]
    unfold PullRequestRules.namedTask at hn
    rw [hn]
  obtain ⟨hlt, -⟩ := taskIndex_found_proof (l := s.tasks) (id := p.task) (by rw [hT])
  rw [hT] at hlt
  have hne : (NewPullRequest t p).pullRequest.cause ≠ "" := by
    show p.cause ≠ ""
    rw [hc]; decide
  have h0 : ReviewAtImplementing.Kept s.rows ti T ({ s, effects := [], «at» := t } : Stepping) :=
    ⟨hlt, ⟨T.reruns, T.round, rfl⟩, rfl⟩
  have hZ : ∃ Z : Stepping, (step s (NewPullRequest t p)).1 = Z.s ∧ ReviewAtImplementing.Kept s.rows ti T Z := by
    rw [pull_request_round_event s (NewPullRequest t p) rfl hne]
    show ∃ Z : Stepping, (roundEvent s t p).1 = Z.s ∧ _
    unfold roundEvent
    rw [hT]
    simp only [Bool.not_true, Bool.false_eq_true, ↓reduceIte, Id.run, id_pure, hc, roundOnly_review, Bool.false_and,
      bne_self_eq_false, Bool.and_false, beq_self_eq_true]
    refine ⟨_, rfl, ?_⟩
    have h1 := reviewOn_kept _ p.review hI h0
    split
    · exact h1
    · exact roundAfter_kept _ _ hI h1
  obtain ⟨Z, hZs, -, ⟨rr, rd, hg⟩, hr⟩ := hZ
  have hT' : T' = { T with reruns := rr, round := rd } := by
    show (step s (NewPullRequest t p)).1.tasks.getD ti default = _
    rw [hZs]; exact hg
  refine ⟨by rw [hT'], by rw [hT'], by rw [hT'], ⟨rr, rd, hT'⟩, ?_⟩
  rw [hT']
  show (ReviewAtImplementing.implRow (step s (NewPullRequest t p)).1.rows T).getD default =
    (ReviewAtImplementing.implRow s.rows T).getD default
  rw [hZs, hr]

/-! ## A fact only the round reads (Go 9025f0e6, 8b3e3a2f and bd5c72a4) -/

/-- Go 8b3e3a2f over a step function: a widened pull request event of a fact only the review round reads (`roundOnly`:
GitHub's merge-state answer, a failed read of it, a change of the draft flag alone, a push to the branch), naming a task
whose round neither stands nor is held from its place, changes nothing: the state is kept and no effect is emitted.
Main's engine raised the core no event of these: its round read them where it stood, and the implementing gate's event
was raised only at opened, reopened, synchronize, merge and close (Go `roundOnly`, `core/workflow/approval.go:666-673`
at CoreDeletions-2's 1d26d7c0). -/
def RoundOnlyKeeps (stepFn : State → Event → State × List Effect) : Prop :=
  ∀ (s : State) (t : Core.Time) (p : PullRequestEvent) (ti : Nat), PullRequestRules.namedTask s p = some ti →
    roundOnly p.cause = true → roundStands (s.tasks.getD ti default) = false →
    roundHeld (s.tasks.getD ti default) = false → stepFn s (NewPullRequest t p) = (s, [])

/-- The copy meets `RoundOnlyKeeps` (`roundEvent`'s first guard, `roundEvent_skips`). -/
theorem round_only_keeps : RoundOnlyKeeps step := by
  intro s t p ti hn hro hs hh
  have he : (NewPullRequest t p).pullRequest.cause ≠ "" := by
    show p.cause ≠ ""
    intro h
    rw [h, roundOnly_gate] at hro
    exact Bool.noConfusion hro
  rw [pull_request_round_event s (NewPullRequest t p) rfl he]
  show roundEvent s t p = (s, [])
  apply roundEvent_skips
  unfold roundSkips
  simp only [taskIndex_named hn, hro, hs, hh, Bool.not_false, Bool.and_self]

/-- The companion of the premise `roundOnly p.cause = false` of `AppliesAtOwnHead`, `PassedHolds`, `HoldEndsRule` and
`NextMoveAfterEnd`: at implementing a fact only the round reads is no gate event and changes nothing (Go 9025f0e6;
the task stands in no round there, `roundStands_off`, and is not held from it, `roundHeld_off`). -/
theorem round_only_at_implementing (s : State) (t : Core.Time) (p : PullRequestEvent) (ti : Nat)
    (hn : PullRequestRules.namedTask s p = some ti) (hro : roundOnly p.cause = true)
    (hI : standing (s.tasks.getD ti default) = Implementing) : step s (NewPullRequest t p) = (s, []) :=
  round_only_keeps s t p ti hn hro (ReviewAtImplementing.roundStands_off hI) (ReviewAtImplementing.roundHeld_off hI)

/-! ## The table cases -/

namespace Cases

open Workflow.Witness

/-- Task `a` at its implementing step, the state holding no pull request of it: none is known yet. -/
def noPull : State := { at_ 2 with pullRequest := default }

/-- The state the implementer's completion at `h2` leaves at `noPull`. -/
def held : State := (step noPull (NewReport 200 implementer)).1

/-- `a`'s own pull request #42, open at `head`. -/
def openAt (head : String) : PullRequest :=
  { (default : PullRequest) with
    state := PullRequestOpen, head := head, repo := "o/r", number := 42, branch := "legion/L-7", task := "a" }

/-- `a`'s own pull request #42, merged at `head`, into another issue's branch where `intoIssue`. -/
def mergedAt (head : String) (intoIssue : Bool) : PullRequest :=
  { openAt head with state := PullRequestMerged, mergedIntoIssueBase := intoIssue }

/-- The webhook of `a`'s pull request #42, open at `head`. -/
def opened (head : String) : Event :=
  NewPullRequest 300 { task := "a", tells := true, pullRequest := openAt head }

/-- The webhook of `a`'s pull request #42, merged at `head`. -/
def merged (head : String) (intoIssue : Bool) : Event :=
  NewPullRequest 300 { task := "a", tells := true, pullRequest := mergedAt head intoIssue }

/-- `a`'s own pull request #42, closed without merging at `head`. -/
def closedAt (head : String) : PullRequest := { openAt head with state := PullRequestClosed }

/-- The webhook of `a`'s pull request #42, closed without merging at `head`. -/
def closed (head : String) : Event :=
  NewPullRequest 300 { task := "a", tells := true, pullRequest := closedAt head }

/-- `s` as the loader reads it at the webhook of `pr`, a pull request of task `a`: the webhook's handler wrote `pr`, and
the loader reads the task's pull request into State.PullRequest, so the core derives that the webhook's pull request
is `a`'s own (`PullRequestRules.Own`, INFRA-6532's slice S1). Each webhook above is `a`'s own only at such a state:
where the state holds no pull request (`noPull`, `held`), it changes nothing (`held_then_applied`'s last conjunct). -/
def atPullRequest (s : State) (pr : PullRequest) : State := { s with pullRequest := pr }

/-- `owe_task` effects of the answer `out`, as task and place. -/
def owedPlaces (out : State × List Effect) : List (String × Int64) :=
  (out.2.filter (·.kind == EffectOweTask)).map fun f => (f.owe.task, f.owe.place)

/-- No pull request known yet (main's `TestImplementationReachesTestingWhenHandoffAndPullRequestArriveInEitherOrder`,
the completion first): the completion is taken with no refusal, the implementer's row holds it at `h2`, and task `a`
stays at its implementing step with nothing owed; the pull request's webhook at `h2`, which the loader reads as `a`'s
pull request, then moves `a` to testing and owes its tester. The same report with the pull request opened first moves
`a` at once. The webhook at a state that holds no pull request is no task's own and changes nothing (S1). -/
theorem held_then_applied :
    ((step noPull (NewReport 200 implementer)).2.all fun f => f.kind != EffectRefuse) = true ∧
    held.tasks.map (·.«at») = [2] ∧ owedPlaces (step noPull (NewReport 200 implementer)) = [] ∧
    (rowAt held.rows "a" 2 Implementer).commit = "h2" ∧ (rowAt held.rows "a" 2 Implementer).completed = 200 ∧
    (step (atPullRequest held (openAt "h2")) (opened "h2")).1.tasks.map (·.«at») = [3] ∧
    owedPlaces (step (atPullRequest held (openAt "h2")) (opened "h2")) = [("a", 3)] ∧
    (step (step (atPullRequest noPull (openAt "h2")) (opened "h2")).1 (NewReport 400 implementer)).1.tasks.map
      (·.«at») = [3] ∧
    step held (opened "h2") = (held, []) := by
  decide +kernel

/-- `pull-request-missing` notices of the answer `out`. -/
def missingTold (out : State × List Effect) : Nat :=
  (out.2.filter fun f => f.kind == EffectNotice && f.notice.kind == NoticePullRequestMissing).length

/-- A pull request at another head (main's `TestAHeldCompletionIsToldWhenItsPullRequestStandsAtAnotherHead`): the
held completion at `h2` stays held while #42 opens at `h7` (which the loader reads as `a`'s pull request) and moves to
`h8`, the owner told each time with both heads named; #42's move to `h2` moves `a` to testing and tells nothing more.
A completion the route applied with GitHub unread while the record holds the pull request open at another head is held
and told too. -/
theorem another_head_held_and_told :
    missingTold (step (atPullRequest held (openAt "h7")) (opened "h7")) = 1 ∧
    (step (atPullRequest held (openAt "h7")) (opened "h7")).1.tasks.map (·.«at») = [2] ∧
    ((step (atPullRequest held (openAt "h7")) (opened "h7")).2.map (·.notice.why)) =
      [pullRequestAtAnotherHeadWords "L-7" "h2" (openAt "h7") ""] ∧
    missingTold (step (step (atPullRequest held (openAt "h7")) (opened "h7")).1 (opened "h8")) = 1 ∧
    (step (step (atPullRequest held (openAt "h7")) (opened "h7")).1 (opened "h8")).1.tasks.map (·.«at») = [2] ∧
    missingTold
      (step (step (step (atPullRequest held (openAt "h7")) (opened "h7")).1 (opened "h8")).1 (opened "h2")) = 0 ∧
    (step (step (step (atPullRequest held (openAt "h7")) (opened "h7")).1 (opened "h8")).1 (opened "h2")).1.tasks.map
      (·.«at») = [3] ∧
    missingTold (step (at_ 2) (NewReport 200 { implementer with gitHubUnread := true, commit := "h9" })) = 1 ∧
    (step (at_ 2) (NewReport 200 { implementer with gitHubUnread := true, commit := "h9" })).1.tasks.map (·.«at») =
      [2] := by
  decide +kernel

/-- Task `a` at its implementing step, its own pull request #42 closed without merging. -/
def closedPull : State :=
  { at_ 2 with pullRequest := { (at_ 2).pullRequest with state := PullRequestClosed, repo := "o/r", number := 42 } }

/-- Closed without merging (main's `TestAnImplementerHandoffOnAPullRequestClosedWithoutMergingLeavesTheIssueInImplementing`
restated to the refusal): the completion is refused 409 HANDOFF_NO_PULL_REQUEST with its reason, the state is as it
was but for the effect allocator, so `a` stays at its implementing step and its row records nothing. -/
theorem closed_refused :
    (step closedPull (NewReport 200 implementer)).1 = { closedPull with lastEffect := closedPull.lastEffect + 1 } ∧
    ((step closedPull (NewReport 200 implementer)).2.map fun f =>
      (f.id, f.kind, f.refuse.status, f.refuse.code, f.refuse.words)) =
      [(closedPull.lastEffect + 1, EffectRefuse, 409, "HANDOFF_NO_PULL_REQUEST",
        "pull request o/r#42 of task a is closed without merging, so this completion cannot move the task; nothing was recorded. " ++
          "Your architect was told of the close and decides this issue's phase. Open a pull request of the task's branch to its base and complete again.")] ∧
    closedPull.tasks.map (·.«at») = [2] := by
  decide +kernel

/-- Task `a` at its implementing step, its own pull request #42 merged at `head`. -/
def mergedPull (head : String) (intoIssue : Bool) : State := { at_ 2 with pullRequest := mergedAt head intoIssue }

/-- Merged at the completion's own head (LEGION 2026-12-18 15:40Z): into the issue's base or into another issue's
branch, the completion at `h2` applies, moving `a` to testing and owing its tester; and a completion held with no pull
request known yet applies when #42 merges at its commit into another issue's branch (which the loader reads as `a`'s
pull request). -/
theorem merged_own_head_applies :
    (step (mergedPull "h2" false) (NewReport 200 implementer)).1.tasks.map (·.«at») = [3] ∧
    owedPlaces (step (mergedPull "h2" false) (NewReport 200 implementer)) = [("a", 3)] ∧
    (step (mergedPull "h2" true) (NewReport 200 implementer)).1.tasks.map (·.«at») = [3] ∧
    owedPlaces (step (mergedPull "h2" true) (NewReport 200 implementer)) = [("a", 3)] ∧
    (step (atPullRequest held (mergedAt "h2" true)) (merged "h2" true)).1.tasks.map (·.«at») = [3] ∧
    owedPlaces (step (atPullRequest held (mergedAt "h2" true)) (merged "h2" true)) = [("a", 3)] := by
  decide +kernel

/-- The refusal's words at a pull request merged at `h7` into another issue's branch: the route that works is a new
pull request of the task's branch to its base. -/
def mergedIntoIssueWords : String :=
  "pull request o/r#42 of task a is merged at head h7, not at this completion's commit h2, so this completion cannot move the task; nothing was recorded. " ++
    "If h7 holds your work, complete again with a report whose head is h7; otherwise open a pull request of the task's branch to its base and complete again."

/-- The refusal's words at a pull request merged at `h7` to main: the implementer tells its architect what `h7` lacks,
which stops the task with stop_task and gives a plan version with a new task in its place. -/
def mergedToMainWords : String :=
  "pull request o/r#42 of task a is merged at head h7, not at this completion's commit h2, so this completion cannot move the task; nothing was recorded. " ++
    "If h7 holds your work, complete again with a report whose head is h7; otherwise tell your architect what h7 lacks: it stops task a with stop_task, then gives a plan version with a new task in its place for that work."

/-- Merged at another head (LEGION 2026-12-18 15:40Z): into another issue's branch or into the issue's base, the
completion at `h2` is refused 409 HANDOFF_NO_PULL_REQUEST with words that name the merged head `h7` and the route that
works; the state is as it was but for the effect allocator, so `a` stays at its implementing step. -/
theorem merged_other_head_refused :
    (step (mergedPull "h7" true) (NewReport 200 implementer)).1 =
      { mergedPull "h7" true with lastEffect := (mergedPull "h7" true).lastEffect + 1 } ∧
    ((step (mergedPull "h7" true) (NewReport 200 implementer)).2.map fun f =>
      (f.kind, f.refuse.status, f.refuse.code, f.refuse.words)) =
      [(EffectRefuse, 409, "HANDOFF_NO_PULL_REQUEST", mergedIntoIssueWords)] ∧
    (step (mergedPull "h7" false) (NewReport 200 implementer)).1 =
      { mergedPull "h7" false with lastEffect := (mergedPull "h7" false).lastEffect + 1 } ∧
    ((step (mergedPull "h7" false) (NewReport 200 implementer)).2.map fun f =>
      (f.kind, f.refuse.status, f.refuse.code, f.refuse.words)) =
      [(EffectRefuse, 409, "HANDOFF_NO_PULL_REQUEST", mergedToMainWords)] ∧
    (mergedPull "h7" true).tasks.map (·.«at») = [2] := by
  decide +kernel

/-- Merged into another issue's branch at another head while held (LEGION 2026-12-18 16:29Z): the completion held at
`h2` with no pull request known yet. Pull request 42 is recorded as merged at `h7` into another issue's branch.
The hold ends with `mergedIntoIssueWords`: the implementer is owed a new start at place 2, the held run ends
failed, the task stays at place 2 with its pass count raised, and the completion is cleared from its row. -/
theorem merged_other_head_ends_hold :
    ((step (atPullRequest held (mergedAt "h7" true)) (merged "h7" true)).2.map (·.kind)) =
      [EffectOweTask, EffectOpen, EffectEndStep] ∧
    owedPlaces (step (atPullRequest held (mergedAt "h7" true)) (merged "h7" true)) = [("a", 2)] ∧
    ((step (atPullRequest held (mergedAt "h7" true)) (merged "h7" true)).2.getD 0 default).owe.role = Implementer ∧
    ((step (atPullRequest held (mergedAt "h7" true)) (merged "h7" true)).2.getD 0 default).owe.reason = mergedIntoIssueWords ∧
    ((step (atPullRequest held (mergedAt "h7" true)) (merged "h7" true)).2.getD 2 default).step.result =
      ResultFailed ∧
    ((step (atPullRequest held (mergedAt "h7" true)) (merged "h7" true)).2.getD 2 default).step.returnedTo = 2 ∧
    (step (atPullRequest held (mergedAt "h7" true)) (merged "h7" true)).1.tasks.map (fun u => (u.«at», u.pass)) =
      held.tasks.map (fun u => (u.«at», u.pass + 1)) ∧
    (rowAt (step (atPullRequest held (mergedAt "h7" true)) (merged "h7" true)).1.rows "a" 2 Implementer).commit =
      "" ∧
    HasNextMove (step (atPullRequest held (mergedAt "h7" true)) (merged "h7" true)).1 "a" 2 ∧
    ¬ HasNextMove held "a" 2 := by
  decide +kernel

/-- Task `a` held at `h2` as `held` holds it, its own pull request #42 recorded merged to main at `h7`: a person merged
it outside Legion's merge, so `a` is on main (`onMain`, LEGION 2026-12-18 00:51Z) while it stands at implementing. The
loader reads #42 as `a`'s pull request (State.PullRequest, INFRA-6532's slice S1). -/
def onMainHeld : State :=
  { held with pullRequest := mergedAt "h7" false,
              tasks := held.tasks.map fun u => { u with pullState := PullRequestMerged, pullHead := "h7" } }

/-- Merged to main at another head while held (LEGION 2026-12-18 20:12Z): #42 merges to main at `h7` (which the loader
reads as `a`'s pull request), which is not the completion's commit `h2`. The hold ends by applying `a`'s step as work
on main: `a` moves on to place 3, its tester owed there, its pass count kept and its passed head `h7`; the run ends
passed; no refusal; and the implementer's row still holds the completion at `h2`, the commit no merged head holds,
which the close's unmerged heads read. The same where the record already holds `a` on main (`onMainHeld`,
CutoverCopy's conflict). While the tree lingers, nothing more changes. -/
theorem merged_to_main_applies :
    (step (atPullRequest held (mergedAt "h7" false)) (merged "h7" false)).1.tasks.map
        (fun u => (u.«at», u.pass, u.passedHead)) =
      held.tasks.map (fun u => (u.«at» + 1, u.pass, "h7")) ∧
    owedPlaces (step (atPullRequest held (mergedAt "h7" false)) (merged "h7" false)) = [("a", 3)] ∧
    ((step (atPullRequest held (mergedAt "h7" false)) (merged "h7" false)).2.all fun f => f.kind != EffectRefuse) =
      true ∧
    (rowAt (step (atPullRequest held (mergedAt "h7" false)) (merged "h7" false)).1.rows "a" 2 Implementer).commit =
      "h2" ∧
    (step onMainHeld (merged "h7" false)).1.tasks.map (fun u => (u.«at», u.pass, u.passedHead)) =
      held.tasks.map (fun u => (u.«at» + 1, u.pass, "h7")) ∧
    owedPlaces (step onMainHeld (merged "h7" false)) = [("a", 3)] ∧
    (rowAt (step onMainHeld (merged "h7" false)).1.rows "a" 2 Implementer).commit = "h2" ∧
    (step { atPullRequest held (mergedAt "h7" false) with lingers := true } (merged "h7" false)).2 = [] := by
  decide +kernel

/-- Closed without merging while held, the record already holding the task on main (LEGION 2026-12-18 20:12Z): a task
whose work is on main is never sent back, so the close ends the hold as work on main too, its passed head the head of
its own pull request on main (`h7`). -/
theorem closed_on_main_applies :
    (step onMainHeld (closed "h8")).1.tasks.map (fun u => (u.«at», u.pass, u.passedHead)) =
      held.tasks.map (fun u => (u.«at» + 1, u.pass, "h7")) ∧
    ((step onMainHeld (closed "h8")).2.all fun f => f.kind != EffectRefuse) = true := by
  decide +kernel

/-- Closed without merging while held (LEGION 2026-12-18 17:48Z): the completion held at `h2` with no pull request known
yet; #42 closes without merging (which the loader reads as `a`'s pull request), at another head (`h7`) or at the
completion's own (`h2`). The hold ends as the refusal the completion would have had, closed without merging: the
implementer is owed again at place 2 with those words, its start opened; the held run ends failed, returned to place
2; and `a` has a next move at place 2. While the tree lingers, the close ends nothing. -/
theorem closed_after_hold_ends_hold :
    ((step (atPullRequest held (closedAt "h7")) (closed "h7")).2.map (·.kind)) =
      [EffectOweTask, EffectOpen, EffectEndStep] ∧
    owedPlaces (step (atPullRequest held (closedAt "h7")) (closed "h7")) = [("a", 2)] ∧
    ((step (atPullRequest held (closedAt "h7")) (closed "h7")).2.getD 0 default).owe.reason =
      closedPullRequestWords "a" (closedAt "h7") ∧
    ((step (atPullRequest held (closedAt "h7")) (closed "h7")).2.getD 2 default).step.result = ResultFailed ∧
    ((step (atPullRequest held (closedAt "h7")) (closed "h7")).2.getD 2 default).step.returnedTo = 2 ∧
    HasNextMove (step (atPullRequest held (closedAt "h7")) (closed "h7")).1 "a" 2 ∧
    ((step (atPullRequest held (closedAt "h2")) (closed "h2")).2.map (·.kind)) =
      [EffectOweTask, EffectOpen, EffectEndStep] ∧
    ((step (atPullRequest held (closedAt "h2")) (closed "h2")).2.getD 0 default).owe.reason =
      closedPullRequestWords "a" (closedAt "h2") ∧
    (step { atPullRequest held (closedAt "h7") with lingers := true } (closed "h7")).2 = [] := by
  decide +kernel

end Cases

/-- info: 'Workflow.HeldCompletion.attestationOf_rule' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms attestationOf_rule
/-- info: 'Workflow.HeldCompletion.held_valid' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms held_valid
/-- info: 'Workflow.HeldCompletion.held_rule' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms held_rule
/-- info: 'Workflow.HeldCompletion.merged_head_passing' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms merged_head_passing
/-- info: 'Workflow.HeldCompletion.applies_at_own_head' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms applies_at_own_head
/-- info: 'Workflow.HeldCompletion.settled_refused_rule' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms settled_refused_rule
/-- info: 'Workflow.HeldCompletion.Cases.held_then_applied' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Cases.held_then_applied
/-- info: 'Workflow.HeldCompletion.Cases.another_head_held_and_told' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Cases.another_head_held_and_told
/-- info: 'Workflow.HeldCompletion.Cases.closed_refused' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Cases.closed_refused
/-- info: 'Workflow.HeldCompletion.Cases.merged_own_head_applies' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Cases.merged_own_head_applies
/-- info: 'Workflow.HeldCompletion.Cases.merged_other_head_refused' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Cases.merged_other_head_refused
/-- info: 'Workflow.HeldCompletion.Cases.merged_other_head_ends_hold' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Cases.merged_other_head_ends_hold
/-- info: 'Workflow.HeldCompletion.Cases.closed_after_hold_ends_hold' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Cases.closed_after_hold_ends_hold
/-- info: 'Workflow.HeldCompletion.Cases.merged_to_main_applies' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Cases.merged_to_main_applies
/-- info: 'Workflow.HeldCompletion.Cases.closed_on_main_applies' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Cases.closed_on_main_applies
/-- info: 'Workflow.HeldCompletion.onMainApplied_passedHead' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms onMainApplied_passedHead
/-- info: 'Workflow.HeldCompletion.hold_ends_rule' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms hold_ends_rule
/-- info: 'Workflow.HeldCompletion.passed_holds' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms passed_holds
/-- info: 'Workflow.HeldCompletion.tellMerger_told' depends on axioms: [propext, Quot.sound] -/
#guard_msgs in #print axioms tellMerger_told
/--
info: 'Workflow.HeldCompletion.passed_off_implementing' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms passed_off_implementing
/--
info: 'Workflow.HeldCompletion.change_off_implementing' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms change_off_implementing
/-- info: 'Workflow.HeldCompletion.passed_review_on_main' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms passed_review_on_main
/-- info: 'Workflow.HeldCompletion.passed_review_off_main' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms passed_review_off_main
/-- info: 'Workflow.HeldCompletion.enter_nextMove' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms enter_nextMove
/-- info: 'Workflow.HeldCompletion.refused_entry' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refused_entry
/-- info: 'Workflow.HeldCompletion.refused_next_move' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refused_next_move
/-- info: 'Workflow.HeldCompletion.ended_hold_next_move' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms ended_hold_next_move
/-- info: 'Workflow.HeldCompletion.review_at_implementing_keeps' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms review_at_implementing_keeps
/-- info: 'Workflow.HeldCompletion.round_only_keeps' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms round_only_keeps
/--
info: 'Workflow.HeldCompletion.round_only_at_implementing' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms round_only_at_implementing

end Workflow.HeldCompletion

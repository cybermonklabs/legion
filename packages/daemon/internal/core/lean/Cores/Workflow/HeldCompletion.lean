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
  a pull request (rules 1 to 14a and 15, and a failed task named).
- `HeldRule` states the hold over a step function: a valid current completion at implementing that no pull request
  applies and whose pull request is not open is taken, records the implementer's row, moves no task and emits no
  refusal. `held_rule` proves it of the copy from `valid_report_advances`.
- `merged_head_passing`: a valid completion at a merged pull request's head, whichever branch it merged into, passes,
  so clause 7 of `valid_report_advances` moves its task on.
- `AppliesAtOwnHead` states the release over a step function: where the task's current step row holds an implementation
  completion at the commit an own pull request event names, and that pull request applies
  it (open, or merged into any branch), the task moves on as a report's move does. `applies_at_own_head` proves it of
  the copy from `pull_request_event_rule`.
- `SettledRefusedRule` states the refusal over a step function: a current completion at implementing that rules 1 to
  14a pass, while its task's pull request is settled against it, is refused 409 HANDOFF_NO_PULL_REQUEST, and the state
  changes in nothing but the effect allocator. `settled_refused_rule` proves it of the copy.
- `HoldEndsRule` states the end of every hold at a merge or a close over a step function: where an own pull request
  event names a held task, the tree not lingering, and the pull request is merged or closed, the task is refused where
  the pull request is settled against the held completion's commit (`PullRequestRules.SettledAt`: closed, or merged
  at another head; `PullRequestRules.refused`) and moves on otherwise (`PullRequestRules.moved`). `hold_ends_rule`
  proves it of the copy. `refused_entry` states that refusal whole as an entry of the task's place (`Entry`, from
  `Proofs.lean`), and `refused_next_move`, through `enter_nextMove`, that the task then has a next move there
  (`HasNextMove`: its start owed, or held for its agent) with the refusal's words as that start's reason.
  `NextMoveAfterEnd` states that over a step function, and `ended_hold_next_move` proves it of the copy.
- The rules over a pull request event (`AppliesAtOwnHead`, `PassedHolds`, `HoldEndsRule`, `NextMoveAfterEnd`) read a
  task whose work is not an existing pull request (INFRA-3570): such a task's own event reads only its reported review
  (`PullRequestRules.existingReviewOutcome`). A held completion is the implementer's or a passing custom step that
  implements (`implementationCompletion`); `refused_next_move_at` gives the next move at either.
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
it is refused by no rule that reads a pull request: given rules 1 to 14a and 15, and no failed task named, it is
valid. -/
theorem held_valid {s : State} {r : Report} (hJ : Judged s r) (hC : Current s r) (hl : s.lingers = false)
    (hR : ¬ ReturnRefused s r) (hF : ¬ ForwardFenced s r) (hB : ¬ BodyMismatch s r)
    (ha : s.attests = false) (hf : r.failedTasks = []) (hI : Case.stands s r = Implementing)
    (hp : ¬ AttestRules.Settled s.pullRequest r) : Valid s r := by
  unfold Valid Taken
  refine ⟨⟨hJ, fun h => ?_⟩, hC⟩
  unfold RefusedLater at h
  rcases h with ⟨hnc, -⟩ | h | h | h | h | h
  · exact hnc hC
  · rw [hl] at h; exact absurd h (by decide)
  · exact hR h
  · exact hF h
  · exact h (attestCode_plain hI hp ha hf)
  · exact hB h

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
  have hi : reportImplements s r = true := by simp [reportImplements, implementationCompletion, hI]
  refine ⟨?_, ?_, ?_, ?_, ?_⟩
  · rintro (h | h | ⟨-, h, -⟩ | ⟨-, -, h⟩ | ⟨h, -⟩)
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

/-- The held completion applies once a pull request stands at its own head, over a step function: where `T`, the
task an own pull request event names (`PullRequestRules.Own`: its pull request is the one the state holds, INFRA-6532's
slice S1), whose work is not an existing pull request (INFRA-3570: such a task's event reads only its reported review,
`PullRequestRules.existingReviewOutcome`), is judged (`PullRequestRules.Judged`: its step's row holds an
implementation completion and its steps did not pass) at the event's head, the tree does not linger and the pull
request applies it (open, or merged, into any branch), `T` moves on as a report's move does, carrying that row's
report, telling the owner phase-finished and ending the row's run (`PullRequestRules.moved`). -/
def AppliesAtOwnHead (stepFn : State → Event → State × List Effect) : Prop :=
  ∀ (s : State) (t : Core.Time) (p : PullRequestEvent) (ti : Nat), PullRequestRules.Own s p →
    PullRequestRules.namedTask s p = some ti → (s.tasks.getD ti default).pullRequestWork = false →
    PullRequestRules.Judged (s.tasks.getD ti default) (stepRow s (s.tasks.getD ti default)) →
    (stepRow s (s.tasks.getD ti default)).commit = p.pullRequest.head →
    s.lingers = false → PullRequestRules.Applies p.pullRequest →
    stepFn s (NewPullRequest t p) =
      PullRequestRules.moved s t p ti (s.tasks.getD ti default) (stepRow s (s.tasks.getD ti default))

/-- The copy releases the held completion at its own head (`pull_request_event_rule`). -/
theorem applies_at_own_head : AppliesAtOwnHead step := by
  intro s t p ti ho hn hPR hJ hh hl hL
  rw [pull_request_event_rule s (NewPullRequest t p) rfl]
  show PullRequestRules.outcome s t p = _
  unfold PullRequestRules.outcome
  have hown : ¬ ¬ PullRequestRules.Own s p := fun h => h ho
  have hPR' : ¬ (s.tasks.getD ti default).pullRequestWork = true := by simp [hPR]
  have hm : s.lingers = false ∧ PullRequestRules.Applies p.pullRequest := ⟨hl, hL⟩
  have hS : ¬ PullRequestRules.SettledAt p.pullRequest (stepRow s (s.tasks.getD ti default)).commit := by
    rintro (hc | ⟨-, hne⟩)
    · rcases hL with ⟨ho', -⟩ | hmg
      · rcases ho' with h | h <;> rw [hc] at h <;> exact absurd h (by decide)
      · rw [hc] at hmg; exact absurd hmg (by decide)
    · exact hne hh.symm
  rw [RoundRules.ite_f hown]
  simp only [hn]
  rw [RoundRules.ite_f hPR']
  rw [RoundRules.ite_t hJ, RoundRules.ite_f hS, RoundRules.ite_t hh, RoundRules.ite_t hm]

/-! ## A task whose steps passed holds no completion -/

/-- A passed task holds no completion, on main or not (LEGION's ruling on the review of cybermonklabs/legion#11055, F1
and D1, 2026-12-20): where an own pull request event names `T` whose steps passed (`stepsPassed`: passed, verifying or
done, whatever role its last step has) and whose work is not an existing pull request (INFRA-3570: such a task's event
reads only its reported review), nothing changes but the pull request recorded: no move, no end of a hold and no
notice. -/
def PassedHolds (stepFn : State → Event → State × List Effect) : Prop :=
  ∀ (s : State) (t : Core.Time) (p : PullRequestEvent) (ti : Nat), PullRequestRules.Own s p →
    PullRequestRules.namedTask s p = some ti → (s.tasks.getD ti default).pullRequestWork = false →
    stepsPassed (s.tasks.getD ti default) = true →
    stepFn s (NewPullRequest t p) = (PullRequestRules.recorded s p, [])

/-- The copy holds every passed task (`pull_request_event_rule`: a passed task is not judged). -/
theorem passed_holds : PassedHolds step := by
  intro s t p ti ho hn hPR hp
  rw [pull_request_event_rule s (NewPullRequest t p) rfl]
  show PullRequestRules.outcome s t p = _
  unfold PullRequestRules.outcome
  have hown : ¬ ¬ PullRequestRules.Own s p := fun h => h ho
  have hPR' : ¬ (s.tasks.getD ti default).pullRequestWork = true := by simp [hPR]
  have hJ : ¬ PullRequestRules.Judged (s.tasks.getD ti default) (stepRow s (s.tasks.getD ti default)) := fun h => by
    rw [h.2.1] at hp; exact absurd hp (by decide)
  rw [RoundRules.ite_f hown]
  simp only [hn]
  rw [RoundRules.ite_f hPR']
  rw [RoundRules.ite_f hJ]

/-! ## A pull request that can change no more ends every hold -/

/-- LEGION's rulings of 2026-12-18 16:29Z, 17:48Z and 20:12Z over a step function: a pull request that can change no
more ends every hold. Where an own pull request event names `T`, whose work is not an existing pull request
(INFRA-3570: such a task's event reads only its reported review) and which is held (`PullRequestRules.Judged`: its
step's row holds an implementation completion and its steps did not pass; a passed task holds none, `PassedHolds`), the
tree does not linger, and the pull request is merged (into any branch) or closed without merging:
where it is settled against the row's commit (`SettledAt`: closed, or merged at another head) and `T`'s work is on main
(`WorkOnMain`: `T` on main, or the pull request merged to main), the hold ends by applying `T`'s step as work on main
(`PullRequestRules.onMainApplied`: `T` moves on, its passed head the head on main, the held commit kept in the row);
settled and not on main, it ends as the refusal the completion would have had at its own time
(`PullRequestRules.refused`: closed without merging, or naming the merged head; `T` enters its place again moved back,
its start owed with those words, and the held run ends failed); otherwise, merged at the row's commit, `T` moves on as
a report's move does (`PullRequestRules.moved`). -/
def HoldEndsRule (stepFn : State → Event → State × List Effect) : Prop :=
  ∀ (s : State) (t : Core.Time) (p : PullRequestEvent) (ti : Nat), PullRequestRules.Own s p →
    PullRequestRules.namedTask s p = some ti → (s.tasks.getD ti default).pullRequestWork = false →
    PullRequestRules.Judged (s.tasks.getD ti default) (stepRow s (s.tasks.getD ti default)) →
    s.lingers = false →
    (p.pullRequest.state = PullRequestMerged ∨ p.pullRequest.state = PullRequestClosed) →
    stepFn s (NewPullRequest t p) =
      if PullRequestRules.SettledAt p.pullRequest (stepRow s (s.tasks.getD ti default)).commit
      then
        if PullRequestRules.WorkOnMain (s.tasks.getD ti default) p then
          PullRequestRules.onMainApplied s t p ti (s.tasks.getD ti default) (stepRow s (s.tasks.getD ti default))
        else PullRequestRules.refused s t p ti (s.tasks.getD ti default) (stepRow s (s.tasks.getD ti default))
      else PullRequestRules.moved s t p ti (s.tasks.getD ti default) (stepRow s (s.tasks.getD ti default))

/-- The copy ends every hold at a merge or a close (`pull_request_event_rule`). -/
theorem hold_ends_rule : HoldEndsRule step := by
  intro s t p ti ho hn hPR hJ hl hm
  rw [pull_request_event_rule s (NewPullRequest t p) rfl]
  show PullRequestRules.outcome s t p = _
  unfold PullRequestRules.outcome
  have hown : ¬ ¬ PullRequestRules.Own s p := fun h => h ho
  have hPR' : ¬ (s.tasks.getD ti default).pullRequestWork = true := by simp [hPR]
  rw [RoundRules.ite_f hown]
  simp only [hn]
  rw [RoundRules.ite_f hPR']
  rw [RoundRules.ite_t hJ]
  by_cases hS : PullRequestRules.SettledAt p.pullRequest (stepRow s (s.tasks.getD ti default)).commit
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
  rw [holdsStart_none hti' hr hc]
  simp only [hhb, Bool.false_and, Bool.false_eq_true, ↓reduceIte]
  rw [hti', hF, hget]
  have ha : ((stepAt T' T'.«at»).1.phase == Accepting) = false := by simpa using hacc
  unfold HasNextMove StartOf
  cases hb : agentBusy (forgetRunningAgent X T'.id).s T' (stepAt T' T'.«at»).1
      (claimOf (forgetRunningAgent X T'.id).s T' T'.«at»)
  · rw [enterRest_ready _ _ _ _ _ _ ha hb]
    have ht : ((stepAt T' T'.«at»).1.phase == Merging && takesMergeAtMove (forgetRunningAgent X T'.id).s T') = false := by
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

/-- A custom implementation's completion stands at a step of the step phase (`implementationCompletion`). -/
theorem phase_of_standing_step {T : Task} (h : standing T = StepPhase) :
    (stepAt T T.«at»).1.phase = StepPhase := by
  unfold standing at h
  rcases hs : stepAt T T.«at» with ⟨step, ok⟩
  rw [hs] at h
  simp only [] at h ⊢
  split at h
  · split at h
    · exact h
    · exact absurd h (by decide)
  · repeat' (first | exact absurd h (by decide) | split at h)

/-- A held completion, built-in or custom (`implementationCompletion`), stands at a step of the implementing phase or of
the step phase. -/
theorem phase_of_completion {T : Task} {v : String} (h : implementationCompletion T (standing T) v = true) :
    (stepAt T T.«at»).1.phase = Implementing ∨ (stepAt T T.«at»).1.phase = StepPhase := by
  unfold implementationCompletion at h
  simp only [Bool.or_eq_true, Bool.and_eq_true, beq_iff_eq] at h
  rcases h with h | ⟨⟨h, -⟩, -⟩
  · exact Or.inl (phase_of_standing h)
  · exact Or.inr (phase_of_standing_step h)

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
      (settledPullRequestWords (s.tasks.getD ti default).id (stepRow s (s.tasks.getD ti default)).commit p.pullRequest)
      default
      [{ (default : Effect) with
        kind := EffectEndStep,
        step := { PullRequestRules.rowRun s (s.tasks.getD ti default) (stepRow s (s.tasks.getD ti default)) with
            result := ResultFailed, returnedTo := (s.tasks.getD ti default).«at» } }]
      (PullRequestRules.refused s t p ti (s.tasks.getD ti default) (stepRow s (s.tasks.getD ti default))).1
      (PullRequestRules.refused s t p ti (s.tasks.getD ti default) (stepRow s (s.tasks.getD ti default))).2 := by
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
    (settledPullRequestWords (s.tasks.getD ti default).id (stepRow s (s.tasks.getD ti default)).commit p.pullRequest)
    default
  have h := enters_extend [{ (default : Effect) with
    kind := EffectEndStep,
    step := { PullRequestRules.rowRun s (s.tasks.getD ti default) (stepRow s (s.tasks.getD ti default)) with
        result := ResultFailed, returnedTo := (s.tasks.getD ti default).«at» } }] hE
  unfold PullRequestRules.refused endHold
  dsimp only [Id.run, pure, bind]
  rw [show ∀ (E : Stepping) (f : Effect), (emit E f).2 = emitAll E [f] from fun _ _ => rfl, emitAll_stamped]
  exact h

/-- Ending a hold by refusal owes or holds a start of the same step, carrying the refusal's words. -/
private theorem refused_next_move_at (s : State) (t : Core.Time) (p : PullRequestEvent) (ti : Nat)
    (hn : PullRequestRules.namedTask s p = some ti) {phase : Phase}
    (hs : standing (s.tasks.getD ti default) = phase) (hI : phase = Implementing ∨ phase = StepPhase) :
    (stepAt (s.tasks.getD ti default) (s.tasks.getD ti default).«at»).1.phase = phase ∧
      HasNextMove (PullRequestRules.refused s t p ti (s.tasks.getD ti default) (stepRow s (s.tasks.getD ti default))).1
        (s.tasks.getD ti default).id (s.tasks.getD ti default).«at» ∧
      ∃ g ∈ (PullRequestRules.refused s t p ti (s.tasks.getD ti default) (stepRow s (s.tasks.getD ti default))).2,
        StartOf (s.tasks.getD ti default).id (s.tasks.getD ti default).«at»
          (settledPullRequestWords (s.tasks.getD ti default).id (stepRow s (s.tasks.getD ti default)).commit
            p.pullRequest) g := by
  have hp := phase_at_implementation_standing hs hI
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
    (settledPullRequestWords (s.tasks.getD ti default).id (stepRow s (s.tasks.getD ti default)).commit p.pullRequest)
    hti hget hhb hacc hmerge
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
as a refusal has a next move. Where an own pull request event names `T`, whose work is not an existing pull request
(INFRA-3570: such a task's event reads only its reported review) and which is held (`PullRequestRules.Judged`: its
step's row holds an implementation completion, built-in or custom, and its steps did not pass, since a passed task
holds no completion, `PassedHolds`), the tree not lingering, the pull request settled against the held completion's
commit (closed without merging, or merged, into any branch, at another head), and `T`'s work not on main (LEGION
20:12Z: a task whose work is on main moves on instead), `T`'s start at its place is owed after the event, or held for
its agent. -/
def NextMoveAfterEnd (stepFn : State → Event → State × List Effect) : Prop :=
  ∀ (s : State) (t : Core.Time) (p : PullRequestEvent) (ti : Nat), PullRequestRules.Own s p →
    PullRequestRules.namedTask s p = some ti → (s.tasks.getD ti default).pullRequestWork = false →
    PullRequestRules.Judged (s.tasks.getD ti default) (stepRow s (s.tasks.getD ti default)) →
    s.lingers = false →
    PullRequestRules.SettledAt p.pullRequest (stepRow s (s.tasks.getD ti default)).commit →
    ¬ PullRequestRules.WorkOnMain (s.tasks.getD ti default) p →
    HasNextMove (stepFn s (NewPullRequest t p)).1 (s.tasks.getD ti default).id (s.tasks.getD ti default).«at»

/-- The copy leaves such a task a next move at the same step. -/
theorem ended_hold_next_move : NextMoveAfterEnd step := by
  intro s t p ti ho hn hPR hJ hl hS hW
  have hm : p.pullRequest.state = PullRequestMerged ∨ p.pullRequest.state = PullRequestClosed := by
    rcases hS with h | ⟨h, -⟩
    · exact Or.inr h
    · exact Or.inl h
  rw [hold_ends_rule s t p ti ho hn hPR hJ hl hm, RoundRules.ite_t hS, RoundRules.ite_f hW]
  let T := s.tasks.getD ti default
  have hI : implementationCompletion T (standing T) (stepRow s T).verdict = true := by
    simpa only [CaseRules.standing_rule] using hJ.1
  simp only [implementationCompletion, Bool.or_eq_true, Bool.and_eq_true, beq_iff_eq, and_assoc] at hI
  have hPhase : standing T = Implementing ∨ standing T = StepPhase :=
    hI.elim Or.inl (fun h => Or.inr h.1)
  exact (refused_next_move_at s t p ti hn rfl hPhase).2.1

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
    (attestCode_settled_iff _ _ _ _ _ _ _).mpr ⟨hC, by
      change implementationCompletion (Case.task s r) (Case.stands s r) r.verdict = true
      rw [hI]
      rfl, hp⟩
  have hA : AttestRefused s r := by
    unfold AttestRefused
    exact ⟨hJ, Or.inl hC, hl, hR, hF, by unfold AttestationRefused; rw [hcode]; decide⟩
  obtain ⟨-, -, -, -, -, -, -, -, -, -, -, h12, -⟩ := valid_report_advances.at s t r
  have h := h12 hA
  rwa [hcode] at h

/-! ## The table cases -/

namespace Cases

open Workflow.Witness

/-- Task `a` at its implementing step, the state holding no pull request of it: none is known yet. -/
def noPull : State := { at_ 2 with pullRequest := default }

/-- The state the implementer's completion at `h2` leaves at `noPull`. -/
def held : State := (step noPull (NewReport 200 implementer)).1

/- An implementation with no pull request is still held when the report supplies a rating.
The old rule 16 would refuse this current, non-retro report instead. -/
set_option maxRecDepth 4096 in
set_option maxHeartbeats 1000000 in
example :
    Valid noPull { implementer with rating := 4, reason := "fit" } := by
  decide +kernel

set_option maxRecDepth 4096 in
set_option maxHeartbeats 1000000 in
example :
    (let out := step noPull (NewReport 200 { implementer with rating := 4, reason := "fit" })
     let row := rowAt out.1.rows "a" 2 Implementer
     out.2.all (fun f => f.kind != EffectRefuse) &&
       out.1.tasks.map (·.«at») == [2] &&
       row.commit == "h2" && row.completed == 200 && row.rating == 0 && row.reason == "") = true := by
  decide +kernel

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
      [heldHeadWords held (held.tasks.getD 0 default) (rowAt held.rows "a" 2 Implementer) (openAt "h7")] ∧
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
`h2` with no pull request known yet; #42 merges at `h7` into another issue's branch (which the loader reads as `a`'s
pull request). The hold ends as the refusal the completion would have had (`mergedIntoIssueWords`, naming `h7`): the
implementer is owed again at place 2 with those words, its start opened; the held run ends failed, returned to place
2; `a` stays at place 2, its pass count raised; and its implementer's row no longer holds the completion. `a` has a
next move at place 2. (Merged to main at `h7`, the hold ends as work on main instead: `merged_to_main_applies`.) -/
theorem merged_other_head_ends_hold :
    ((step (atPullRequest held (mergedAt "h7" true)) (merged "h7" true)).2.map (·.kind)) =
      [EffectOweTask, EffectOpen, EffectEndStep] ∧
    owedPlaces (step (atPullRequest held (mergedAt "h7" true)) (merged "h7" true)) = [("a", 2)] ∧
    ((step (atPullRequest held (mergedAt "h7" true)) (merged "h7" true)).2.getD 0 default).owe.role = Implementer ∧
    ((step (atPullRequest held (mergedAt "h7" true)) (merged "h7" true)).2.getD 0 default).owe.reason =
      mergedIntoIssueWords ∧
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
/-- info: 'Workflow.HeldCompletion.enter_nextMove' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms enter_nextMove
/-- info: 'Workflow.HeldCompletion.refused_entry' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refused_entry
/-- info: 'Workflow.HeldCompletion.refused_next_move' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refused_next_move
/-- info: 'Workflow.HeldCompletion.ended_hold_next_move' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms ended_hold_next_move

end Workflow.HeldCompletion

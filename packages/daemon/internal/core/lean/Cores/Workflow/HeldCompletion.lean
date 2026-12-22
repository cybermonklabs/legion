import Cores.Workflow.Fact
import Cores.Workflow.Proofs
import Cores.Workflow.PullRequestRules
import Cores.Workflow.SettleAttest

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
  exactly where the report is current, its task stands at implementing and the state's pull request of the task is
  settled against the report (`AttestRules.Settled`: closed, or merged at another head). `attestationOf_rule` proves it
  of the copy, so a completion with no pull request known yet is never refused for it.
- `held_valid`: on a plan that does not attest, such a completion is refused by no rule but those that read nothing of
  a pull request (rules 1 to 14a, 15 and 16, and a failed task named).
- `HeldRule` states the hold over a step function: a valid current completion at implementing that no pull request
  applies and whose pull request is not open is taken, records the implementer's row, moves no task and emits no
  refusal. `held_rule` proves it of the copy from `valid_report_advances`.
- `merged_head_passing`: a valid completion at a merged pull request's head, whichever branch it merged into, passes,
  so clause 7 of `valid_report_advances` moves its task on.
- `AppliesAtOwnHead` states the release of a running task outside a group: when its implementing step's row holds a
  completion at the head of its own open or merged pull request and the tree does not linger, the task moves on.
  `applies_at_own_head` proves it of the copy from `pull_request_event_rule`.
- `SettledRefusedRule` states the refusal over a step function: a current completion at implementing that rules 1 to
  14a pass, while its task's pull request is settled against it, is refused 409 HANDOFF_NO_PULL_REQUEST, and the state
  changes in nothing but the effect allocator. `settled_refused_rule` proves it of the copy.
- `HoldEndsRule` states the result of a merge or a close outside a group. Only a running task can move on or be
  refused; for another task the event only records the pull request. `hold_ends_rule` proves it of the copy.
  `refused_entry` states the refusal whole as an entry of the task's place (`Entry`, from
  `Proofs.lean`), and `refused_next_move`, through `enter_nextMove`, that the task then has a next move there
  (`HasNextMove`: its start owed, or held for its agent) with the refusal's words as that start's reason; where the
  task's place is a step of a group of joined steps, that holds where the refusal mints ids above 0 (CHECK 2026-12-21
  03:16Z, the episode wrap: `SettleAttest.enterGroup_head`). `NextMoveAfterEnd` states that over a step function, and
  `ended_hold_next_move` proves it of the copy.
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
`attestationOf`): its code is HANDOFF_NO_PULL_REQUEST exactly where the report is current, `t` stands at
implementing and the state's pull request of `t` is closed without merging, or merged at another head than the
report's commit. -/
def SettledRefusalRule
    (att : State → Task → Row → Run → Report → Bool → Bool → List Attestation × String × String) : Prop :=
  ∀ s t row entry r current late, (att s t row entry r current late).2.1 = "HANDOFF_NO_PULL_REQUEST" ↔
    current = true ∧ standing t = Implementing ∧ AttestRules.Settled s.pullRequest r

/-- A task at implementing has no report that would send it back, so `OwnOnMain` never refuses its report. -/
theorem own_off {t : Task} {row : Row} {r : Report} {current : Bool} (hI : standing t = Implementing) :
    ¬ (current = true ∧ AttestRules.OwnOnMain t row r) := by
  rintro ⟨-, -, ⟨h | h, -⟩ | ⟨h, -⟩⟩ <;> rw [hI] at h <;> exact absurd h (by decide)

/-- The refusals of the failed tasks a report names are never HANDOFF_NO_PULL_REQUEST. -/
theorem namedCode_ne (inputs : List String) (row : Row) (r : Report) :
    AttestRules.namedCode inputs row r ≠ "HANDOFF_NO_PULL_REQUEST" := by
  unfold AttestRules.namedCode
  repeat' split
  all_goals decide

/-- Rule 14c's code is HANDOFF_NO_PULL_REQUEST exactly at a current implementation on a settled pull request. -/
theorem attestCode_settled_iff (s : State) (t : Task) (row : Row) (entry : Run) (r : Report) (current late : Bool) :
    AttestRules.attestCode s t row entry r current late = "HANDOFF_NO_PULL_REQUEST" ↔
      current = true ∧ standing t = Implementing ∧ AttestRules.Settled s.pullRequest r := by
  constructor
  · intro h
    by_cases hO : current = true ∧ AttestRules.OwnOnMain t row r
    · unfold AttestRules.attestCode at h
      rw [RoundRules.ite_t hO] at h
      exact absurd h (by decide)
    by_cases hP : current = true ∧ standing t = Implementing ∧ AttestRules.Settled s.pullRequest r
    · exact hP
    exfalso
    unfold AttestRules.attestCode at h
    rw [RoundRules.ite_f hO, RoundRules.ite_f hP] at h
    revert h
    repeat' split
    all_goals first | decide | exact namedCode_ne _ _ _
  · rintro ⟨hc, hI, hp⟩
    unfold AttestRules.attestCode
    have hO : ¬ (current = true ∧ AttestRules.OwnOnMain t row r) := own_off hI
    have hP : current = true ∧ standing t = Implementing ∧ AttestRules.Settled s.pullRequest r := ⟨hc, hI, hp⟩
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
  have hP : ¬ (Case.current s r = true ∧ standing (Case.task s r) = Implementing ∧
      AttestRules.Settled s.pullRequest r) := fun h => hp h.2.2
  have hA : ¬ (Case.current s r = true ∧ s.attests = true ∧ isStepPlace (Case.task s r) (Case.task s r).«at» = true) :=
    fun h => by rw [ha] at h; exact absurd h.2.1 (by decide)
  have hF : ¬ (r.failedTasks ≠ []) := fun h => h hf
  unfold AttestRules.attestCode
  rw [RoundRules.ite_f hO, RoundRules.ite_f hP, RoundRules.ite_t hA, RoundRules.ite_f hF]

/-- On a plan that does not attest, an implementer's completion while its task's pull request is not settled against
it is refused by no rule that reads a pull request: given rules 1 to 14a, 15 and 16, and no failed task named, it is
valid. -/
theorem held_valid {s : State} {r : Report} (hJ : Judged s r) (hC : Current s r) (hl : s.lingers = false)
    (hR : ¬ ReturnRefused s r) (hF : ¬ ForwardFenced s r) (hB : ¬ BodyMismatch s r) (hRt : ¬ RatingMismatch s r)
    (ha : s.attests = false) (hf : r.failedTasks = []) (hI : Case.stands s r = Implementing)
    (hp : ¬ AttestRules.Settled s.pullRequest r) : Valid s r := by
  unfold Valid Taken
  refine ⟨⟨hJ, fun h => ?_⟩, hC⟩
  unfold RefusedLater at h
  rcases h with ⟨hnc, -⟩ | h | h | h | h | h | h
  · exact hnc hC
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
  ∀ (s : State) (t : Core.Time) (r : Report), grouped (Case.task s r) = false →
    Valid s r → Case.stands s r = Implementing →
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
  refine ⟨?_, ?_, ?_, ?_, ?_⟩
  · rintro (h | h | ⟨-, h, -⟩ | ⟨h | h, -⟩ | ⟨h, -⟩)
    · exact absurd (hI.symm.trans h) (by decide)
    · exact absurd (hI.symm.trans h) (by decide)
    · rw [hm] at h; exact absurd h (by decide)
    · exact absurd (hI.symm.trans h) (by decide)
    · exact absurd (hI.symm.trans h) (by decide)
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
  intro s t r hg hv hI hm ho
  obtain ⟨-, -, -, -, -, -, -, -, -, -, -, -, -, -, -, h16, -⟩ := valid_report_advances.at s t r hg
  exact h16 hv (still_of hI hm ho)

/-! ## A merged pull request's head -/

/-- LEGION's ruling of 2026-12-18 15:40Z: a completion at implementing on a pull request merged, into any branch, at
the completion's commit passes, so clause 7 of `valid_report_advances` moves its task on. -/
theorem merged_head_passing {s : State} {t : Core.Time} {r : Report} (hI : Case.stands s r = Implementing)
    (hm : s.pullRequest.state = PullRequestMerged) : Passing s t r := by
  refine Or.inr (Or.inr (Or.inl ⟨hI, ?_, ?_⟩))
  · unfold appliesImplementation
    simp [hm]
  · rintro ⟨-, ho, -⟩
    rw [hm] at ho
    exact absurd ho (by decide)

/-! ## The release at the completion's own head -/

/-- When a running task holds a completion in its implementing step's row at the head of its own open or merged
pull request and the tree does not linger, its report supplies the next step. The move carries the report, tells
the owner, and ends the held run (`PullRequestRules.moved`). -/
def AppliesAtOwnHead (stepFn : State → Event → State × List Effect) : Prop :=
  ∀ (s : State) (t : Core.Time) (p : PullRequestEvent) (ti : Nat), PullRequestRules.NamesNoGroup s p →
    p.own = true →
    PullRequestRules.namedTask s p = some ti →
    (s.tasks.getD ti default).state = TaskRunning →
    ¬ PullRequestRules.StandsOnMain (s.tasks.getD ti default) →
    PullRequestRules.Judged (s.tasks.getD ti default) (stepRow s (s.tasks.getD ti default)) →
    (stepRow s (s.tasks.getD ti default)).commit = p.pullRequest.head →
    s.lingers = false → PullRequestRules.Applies p.pullRequest →
    stepFn s (NewPullRequest t p) =
      PullRequestRules.moved s t p ti (s.tasks.getD ti default) (stepRow s (s.tasks.getD ti default))

/-- The copy releases the held completion at its own head (`pull_request_event_rule`). -/
theorem applies_at_own_head : AppliesAtOwnHead step := by
  intro s t p ti hg ho hn hrun _ hJ hh hl hL
  rw [pull_request_event_rule s (NewPullRequest t p) rfl hg]
  show PullRequestRules.outcome s t p = _
  unfold PullRequestRules.outcome
  have hown : ¬ (p.own = false) := by rw [ho]; decide
  have hm : s.lingers = false ∧ PullRequestRules.Applies p.pullRequest := ⟨hl, hL⟩
  have hS : ¬ PullRequestRules.SettledAt p.pullRequest (stepRow s (s.tasks.getD ti default)).commit := by
    rintro (hc | ⟨-, hne⟩)
    · rcases hL with ⟨ho', -⟩ | hmg
      · rcases ho' with h | h <;> rw [hc] at h <;> exact absurd h (by decide)
      · rw [hc] at hmg; exact absurd hmg (by decide)
    · exact hne hh.symm
  rw [RoundRules.ite_f hown]
  simp only [hn]
  rw [RoundRules.ite_f (not_not_intro hrun), RoundRules.ite_t hJ, RoundRules.ite_f hS, RoundRules.ite_t hh,
    RoundRules.ite_t hm]

/-! ## A pull request that can change no more ends every hold -/

/-- LEGION's rulings of 2026-12-18 16:29Z, 17:48Z and 20:12Z over a step function: a pull request that can change no
more ends every hold. Where an own pull request event names `T`, which does not stand as on main and whose
implementing step's row holds a completion, the tree does not linger, and the pull request is merged or closed:
if `T` is not running, the event only records the pull request. Otherwise, where it is settled against the row's
commit (`SettledAt`: closed, or merged at another head) and `T`'s steps passed, only the pull request is recorded;
settled, not passed, and `T`'s work on main (`WorkOnMain`: `T` on main, or the pull
request merged to main), the hold ends by applying `T`'s step as work on main (`PullRequestRules.onMainApplied`: `T`
moves on, its passed head the head on main, the held commit kept in the row); settled, not passed and not on main, it
ends as the refusal the completion would have had at its own time (`PullRequestRules.refused`: closed without merging,
or naming the merged head; `T` enters its place again moved back, its start owed with those words, and the held run
ends failed); otherwise, merged at the row's commit, `T` moves on as a report's move does
(`PullRequestRules.moved`). -/
def HoldEndsRule (stepFn : State → Event → State × List Effect) : Prop :=
  ∀ (s : State) (t : Core.Time) (p : PullRequestEvent) (ti : Nat), PullRequestRules.NamesNoGroup s p →
    p.own = true →
    PullRequestRules.namedTask s p = some ti →
    ¬ PullRequestRules.StandsOnMain (s.tasks.getD ti default) →
    PullRequestRules.Judged (s.tasks.getD ti default) (stepRow s (s.tasks.getD ti default)) →
    s.lingers = false →
    (p.pullRequest.state = PullRequestMerged ∨ p.pullRequest.state = PullRequestClosed) →
    stepFn s (NewPullRequest t p) =
      if (s.tasks.getD ti default).state ≠ TaskRunning then (PullRequestRules.recorded s p, [])
      else if PullRequestRules.SettledAt p.pullRequest (stepRow s (s.tasks.getD ti default)).commit then
        if stepsPassed (s.tasks.getD ti default) = true then (PullRequestRules.recorded s p, [])
        else if PullRequestRules.WorkOnMain (s.tasks.getD ti default) p then
          PullRequestRules.onMainApplied s t p ti (s.tasks.getD ti default) (stepRow s (s.tasks.getD ti default))
        else PullRequestRules.refused s t p ti (s.tasks.getD ti default) (stepRow s (s.tasks.getD ti default))
      else PullRequestRules.moved s t p ti (s.tasks.getD ti default) (stepRow s (s.tasks.getD ti default))

/-- The copy ends every hold at a merge or a close, and ends none of a passed task (`pull_request_event_rule`). -/
theorem hold_ends_rule : HoldEndsRule step := by
  intro s t p ti hg ho hn _ hJ hl hm
  rw [pull_request_event_rule s (NewPullRequest t p) rfl hg]
  show PullRequestRules.outcome s t p = _
  unfold PullRequestRules.outcome
  have hown : ¬ (p.own = false) := by rw [ho]; decide
  rw [RoundRules.ite_f hown]
  simp only [hn]
  by_cases hrun : (s.tasks.getD ti default).state ≠ TaskRunning
  · simp only [hrun, ↓reduceIte]
  simp only [hrun, hJ, ↓reduceIte]
  by_cases hS : PullRequestRules.SettledAt p.pullRequest (stepRow s (s.tasks.getD ti default)).commit
  · rw [RoundRules.ite_t hS, RoundRules.ite_t hS]
    by_cases hp : stepsPassed (s.tasks.getD ti default) = true
    · have hnl : ¬ (s.lingers = false ∧ stepsPassed (s.tasks.getD ti default) = false) := by
        rintro ⟨-, h⟩; rw [hp] at h; exact absurd h (by decide)
      rw [RoundRules.ite_f hnl, RoundRules.ite_t hp]
    · have hpf : stepsPassed (s.tasks.getD ti default) = false := by
        cases h : stepsPassed (s.tasks.getD ti default)
        · rfl
        · exact absurd h hp
      rw [RoundRules.ite_t ⟨hl, hpf⟩, RoundRules.ite_f hp]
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
merge's, and no children's hold from a notice of no phase), at a step that neither accepts nor merges, every effect it
appends with an id above 0, leaves `T'` a next move there and emits the owed or held start of it there with the
entry's reason (`enter_eq`, `holdsStart_none`, `enterRest_ready` with `enterReady_owe`, `enterRest_busy` with
`waitAgent_agentWaiters`, `Proofs.lean`; a group's entry, `enterRest_group` with `SettleAttest.enterGroup_head`). -/
theorem enter_nextMove (X : Stepping) (i : Nat) (T' : Task) (mb : Bool) (c : Handoff) (reason : String)
    (hti : (taskIndex X.s.tasks T'.id).1 = i) (hget : X.s.tasks.getD i default = T')
    (hhb : (heldBefore T').2 = false) (hacc : (stepAt T' T'.«at»).1.phase ≠ Accepting)
    (hmerge : (stepAt T' T'.«at»).1.phase ≠ Merging)
    (hp : ∀ e ∈ (enter X T' mb c reason default).effects.drop X.effects.length, 0 < e.id) :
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
  rw [enter_eq] at hp ⊢
  dsimp only at hp ⊢
  rw [holdsStart_none hti' hr hc] at hp ⊢
  simp only [hhb, Bool.false_and, Bool.false_eq_true, ↓reduceIte] at hp ⊢
  rw [hti', hF, hget] at hp ⊢
  have ha : ((stepAt T' T'.«at»).1.phase == Accepting) = false := by simpa using hacc
  cases hg : (grouped T' && isStepPlace T' T'.«at»)
  · unfold HasNextMove StartOf
    cases hb : agentBusy (forgetRunningAgent X T'.id).s T' (stepAt T' T'.«at»).1
        (claimOf (forgetRunningAgent X T'.id).s T' T'.«at»)
    · rw [enterRest_ready _ _ _ _ _ _ ha hb hg]
      have ht : ((stepAt T' T'.«at»).1.phase == Merging && takesMergeAtMove (forgetRunningAgent X T'.id).s T') =
          false := by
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
    · rw [enterRest_busy _ _ _ _ _ _ ha hb hg]
      dsimp only
      rw [tellEnded_spec]
      dsimp only
      refine ⟨Or.inr ?_, ?_⟩
      · rw [waitAgent_agentWaiters]
        exact ⟨_, mem_put_self _ _ _, rfl, rfl⟩
      · rw [waitAgent_eq]
        simp [or_and_right, exists_or]
  · -- The group's entry: its first member's start, at the task's place, owed or held (`enterGroup_head`).
    rw [enterRest_group _ _ _ _ _ _ hg] at hp ⊢
    exact SettleAttest.enterGroup_head X _ T' mb c reason default (Rows.EnterExact.mints_forget X T'.id) hg hacc hp

/-- A next move and a start's effect are kept by an `emit` after them. -/
theorem nextMove_emit {E : Stepping} {f : Effect} {id : String} {place : Int64} {P : Effect → Prop}
    (h : HasNextMove E.s id place ∧ ∃ g ∈ E.effects, P g) :
    HasNextMove (emit E f).2.s id place ∧ ∃ g ∈ (emit E f).2.effects, P g := by
  rw [emit_eq]
  obtain ⟨hn, g, hg, hP⟩ := h
  exact ⟨hn, g, List.mem_append_left _ hg, hP⟩

/-- A held completion's step is of the implementing phase. -/
theorem phase_of_standing {T : Task} (h : standing T = Implementing) :
    (stepAt T T.«at»).1.phase = Implementing := by
  unfold standing at h
  rcases hs : stepAt T T.«at» with ⟨step, ok⟩
  rw [hs] at h
  simp only [] at h ⊢
  split at h
  · split at h
    · exact h
    · exact absurd h (by decide)
  · repeat' (first | exact absurd h (by decide) | split at h)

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

/-- A task the merge's refusal enters has a next move in implementing: its start at its place, whose step is of the
implementing phase, is owed or held for its agent, and the refusal's words, naming the merged head, are that start's
reason, where every effect the refusal emits has an id above 0. -/
theorem refused_next_move (s : State) (t : Core.Time) (p : PullRequestEvent) (ti : Nat)
    (hn : PullRequestRules.namedTask s p = some ti)
    (hI : standing (s.tasks.getD ti default) = Implementing)
    (hids : Progress.IdsPositive (PullRequestRules.refused s t p ti (s.tasks.getD ti default)
      (stepRow s (s.tasks.getD ti default))).2) :
    (stepAt (s.tasks.getD ti default) (s.tasks.getD ti default).«at»).1.phase = Implementing ∧
      HasNextMove (PullRequestRules.refused s t p ti (s.tasks.getD ti default) (stepRow s (s.tasks.getD ti default))).1
        (s.tasks.getD ti default).id (s.tasks.getD ti default).«at» ∧
      ∃ g ∈ (PullRequestRules.refused s t p ti (s.tasks.getD ti default) (stepRow s (s.tasks.getD ti default))).2,
        StartOf (s.tasks.getD ti default).id (s.tasks.getD ti default).«at»
          (settledPullRequestWords (s.tasks.getD ti default).id (stepRow s (s.tasks.getD ti default)).commit
            p.pullRequest) g := by
  have hp : (stepAt (s.tasks.getD ti default) (s.tasks.getD ti default).«at»).1.phase = Implementing :=
    phase_of_standing hI
  have hp' : (stepAt (reentered (s.tasks.getD ti default)) (reentered (s.tasks.getD ti default)).«at»).1.phase =
      Implementing := hp
  have hT : taskIndex s.tasks p.task = (ti, true) := by
    rw [PullRequestRules.taskIndex_eq]
    unfold PullRequestRules.namedTask at hn
    rw [hn]
  obtain ⟨hlt, hid⟩ := taskIndex_found_proof (l := s.tasks) (id := p.task) (by rw [hT])
  rw [hT] at hlt hid
  have hhb : (heldBefore (reentered (s.tasks.getD ti default))).2 = false := by
    unfold heldBefore
    rw [hp']
    simp [Implementing, Retro, Merging]
  have hacc : (stepAt (reentered (s.tasks.getD ti default)) (reentered (s.tasks.getD ti default)).«at»).1.phase ≠
      Accepting := by
    rw [hp']; decide
  have hmerge : (stepAt (reentered (s.tasks.getD ti default)) (reentered (s.tasks.getD ti default)).«at»).1.phase ≠
      Merging := by
    rw [hp']; decide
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
    (fun e he => hids e (by
      unfold PullRequestRules.refused endHold
      dsimp only [Id.run, pure, bind]
      rw [emit_eq]
      exact List.mem_append_left _ he))
  refine ⟨hp, ?_⟩
  unfold PullRequestRules.refused endHold
  dsimp only [Id.run, pure, bind]
  exact nextMove_emit hE

/-- LEGION's rulings of 2026-12-18 16:29Z and 17:48Z over a step function: a held task whose hold a merge or a close ends
as a refusal has a next move. Where an own pull request event names `T`, which does not stand as on main and is held,
the tree not lingering, `T`'s steps not passed (a passed task holds no completion, so no hold of it ends:
`HoldEndsRule`, G1On10082's witness of 2026-12-19), the pull request settled against the held completion's commit
(closed without merging, or merged, into any branch, at another head), and `T`'s work not on main (LEGION 20:12Z: a
task whose work is on main moves on instead), and where the step's effects have ids above 0 from a last id at or above 0
(CHECK 2026-12-21 03:16Z, the episode wrap), `T`'s start at its place is owed after the event, or held for its
agent. -/
def NextMoveAfterEnd (stepFn : State → Event → State × List Effect) : Prop :=
  ∀ (s : State) (t : Core.Time) (p : PullRequestEvent) (ti : Nat), PullRequestRules.NamesNoGroup s p →
    p.own = true →
    PullRequestRules.namedTask s p = some ti → ¬ PullRequestRules.StandsOnMain (s.tasks.getD ti default) →
    PullRequestRules.Judged (s.tasks.getD ti default) (stepRow s (s.tasks.getD ti default)) →
    s.lingers = false → stepsPassed (s.tasks.getD ti default) = false →
    PullRequestRules.SettledAt p.pullRequest (stepRow s (s.tasks.getD ti default)).commit →
    ¬ PullRequestRules.WorkOnMain (s.tasks.getD ti default) p →
    Progress.IdsPositive (stepFn s (NewPullRequest t p)).2 → 0 ≤ s.lastEffect.toInt →
    HasNextMove (stepFn s (NewPullRequest t p)).1 (s.tasks.getD ti default).id (s.tasks.getD ti default).«at»

private theorem running_implementing_of_not_passed {T : Task}
    (hI : standing T = Implementing) (hp : stepsPassed T = false) : T.state = TaskRunning := by
  have hNotPassed : T.state ≠ TaskPassed := by
    intro h
    simp [stepsPassed, h] at hp
  by_contra hNotRunning
  unfold standing at hI
  have hs : (T.state == TaskRunning || T.state == TaskPassed) = false := by
    simp [beq_iff_eq, hNotRunning, hNotPassed]
  simp only [hs, Bool.false_eq_true, ↓reduceIte] at hI
  split at hI
  · contradiction
  split at hI
  · contradiction
  split at hI <;> contradiction

/-- The copy leaves such a task a next move (`hold_ends_rule`, `refused_next_move`). -/
theorem ended_hold_next_move : NextMoveAfterEnd step := by
  intro s t p ti hg ho hn hM hJ hl hp hS hW hids _
  have hm : p.pullRequest.state = PullRequestMerged ∨ p.pullRequest.state = PullRequestClosed := by
    rcases hS with h | ⟨h, -⟩
    · exact Or.inr h
    · exact Or.inl h
  have hnp : ¬ (stepsPassed (s.tasks.getD ti default) = true) := by rw [hp]; decide
  have hI : standing (s.tasks.getD ti default) = Implementing := by
    rw [CaseRules.standing_rule]; exact hJ.1
  have hrun : ¬ ((s.tasks.getD ti default).state ≠ TaskRunning) :=
    not_not_intro (running_implementing_of_not_passed hI hp)
  rw [hold_ends_rule s t p ti hg ho hn hM hJ hl hm, RoundRules.ite_f hrun, RoundRules.ite_t hS,
    RoundRules.ite_f hnp, RoundRules.ite_f hW] at hids ⊢
  exact (refused_next_move s t p ti hn hI hids).2.1

/-- LEGION's ruling of 2026-12-18 20:12Z: where the hold of a task whose work is on main ends as work on main, the
task's passed head is the head on main (`mainHead`: the merged head where its own pull request merged to main). -/
theorem onMainApplied_passedHead (s : State) (t : Core.Time) (p : PullRequestEvent) (ti : Nat) (T : Task) (row : Row)
    (hti : ti < s.tasks.length) (hN : (s.tasks.map (·.id)).Nodup) :
    ((PullRequestRules.onMainApplied s t p ti T row).1.tasks.getD ti default).passedHead =
      mainHead T p.pullRequest := by
  unfold PullRequestRules.onMainApplied applyOnMain
  have hids := (SettleFrame.moveOn_frame
    { s := { PullRequestRules.recorded s p with movedAt := t }, effects := [], «at» := t } ti
    (PullRequestRules.carried row) (PullRequestRules.phaseFinished s T row)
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
  ∀ (s : State) (t : Core.Time) (r : Report), grouped (Case.task s r) = false →
    Judged s r → Current s r → s.lingers = false →
    ¬ ReturnRefused s r → ¬ ForwardFenced s r → Case.stands s r = Implementing →
    AttestRules.Settled s.pullRequest r → Refused s 409 "HANDOFF_NO_PULL_REQUEST" (stepFn s (NewReport t r))

/-- The copy refuses the completion on a settled pull request (clause 12 of `valid_report_advances`). -/
theorem settled_refused_rule : SettledRefusedRule step := by
  intro s t r hg hJ hC hl hR hF hI hp
  have hcode : AttestRules.attestCode s (Case.task s r) (Case.row s r) (Case.entry s r) r (Case.current s r)
      (Case.late s r) = "HANDOFF_NO_PULL_REQUEST" :=
    (attestCode_settled_iff _ _ _ _ _ _ _).mpr ⟨hC, hI, hp⟩
  have hA : AttestRefused s r := by
    unfold AttestRefused
    exact ⟨hJ, Or.inl hC, hl, hR, hF, by unfold AttestationRefused; rw [hcode]; decide⟩
  obtain ⟨-, -, -, -, -, -, -, -, -, -, -, h12, -⟩ := valid_report_advances.at s t r hg
  have h := h12 hA
  rwa [hcode] at h

/-! ## A selected member's report -/

/-- The dispatcher reads a standing member, or a late review that passes the early report checks, in its own view. -/
def ReadsMember (s : State) (r : Report) (ti : Nat) (m : Int64) : Prop :=
  memberStanding (s.tasks.getD ti default) m = true ∨
    ¬ C5Frames.LateRead s r ∧ lateMemberReview s (s.tasks.getD ti default) m r = true

private theorem lateChecks_clear {s : State} {r : Report} (h : ¬ C5Frames.LateRead s r) :
    (decide (r.returnTo < 0) || r.serving == 0 || r.serving != s.generation ||
      r.generation != s.generation) = false := by
  refine Bool.eq_false_iff.mpr fun he => h ?_
  simpa only [C5Frames.LateRead, Bool.or_eq_true, decide_eq_true_eq, beq_iff_eq, bne_iff_ne, or_assoc] using he

private theorem report_of_member_read {s : State} {t : Core.Time} {r : Report} {ti : Nat} {m : Int64}
    (hm : reportMember s r = (ti, m)) (hm0 : m ≠ 0) (hr : ReadsMember s r ti m) :
    report s t r =
      (afterMemberReport (reportOn (memberStart s t ti m) r) ti (s.tasks.getD ti default).«at» s.agentWaiters).out := by
  cases hst : memberStanding (s.tasks.getD ti default) m
  · rcases hr with h | ⟨hgen, hlate⟩
    · rw [hst] at h
      contradiction
    · rw [report_late hm hm0 hst, lateMember_review hm hm0 (lateChecks_clear hgen) hlate]
  · exact report_member hm hm0 hst

/-- Both 409 replies of an implementation member leave the input state and key intact, with only
`lastEffect := s.lastEffect + 1`. A late report may never reach the member's view. -/
def MemberSettledRefusedRule (stepFn : State → Event → State × List Effect) : Prop :=
  ∀ (s : State) (t : Core.Time) (r : Report) (ti : Nat) (m : Int64),
    reportMember s r = (ti, m) → m ≠ 0 →
    (ReadsMember s r ti m →
      let v := (memberStart s t ti m).s
      Judged v r → Current v r → v.lingers = false → ¬ ReturnRefused v r → ¬ ForwardFenced v r →
      Case.stands v r = Implementing → AttestRules.Settled v.pullRequest r →
      Refused s 409 "HANDOFF_NO_PULL_REQUEST" (stepFn s (NewReport t r))) ∧
    (memberStanding (s.tasks.getD ti default) m = false → ¬ C5Frames.LateRead s r →
      lateMemberReview s (s.tasks.getD ti default) m r = false →
      Refused s 409 "HANDOFF_NO_RUN" (stepFn s (NewReport t r)))

theorem member_settled_refused_rule : MemberSettledRefusedRule step := by
  intro s t r ti m hm hm0
  change _ ∧ _
  constructor
  · intro hread v hJ hC hl hRet hF hI hp
    let B := memberStart s t ti m
    have hc : Case.current v r = true := hC
    have ht : Case.late v r = lateReviewReport v (Case.task v r) (Case.row v r) (Case.entry v r) r := by
      simp only [Case.late, hc, Bool.true_and]
    let att := attestationOf v (Case.task v r) (Case.row v r) (Case.entry v r) r true (Case.late v r)
    have hcode : att.2.1 = "HANDOFF_NO_PULL_REQUEST" := by
      unfold att
      rw [AttestRules.attestationOf_code]
      exact (attestCode_settled_iff _ _ _ _ _ _ _).mpr ⟨rfl, hI, hp⟩
    have hne : (att.2.1 != "") = true := by rw [hcode]; decide
    have f0 := Fresh.bools hJ.1.1.1.1
    obtain ⟨g1, g2, g3⟩ := OfTask.bools hJ.1.1
    have fwk := OfTheWorker.bool hJ.1
    simp only [Case.worker] at fwk
    have hw := returnBool_not hRet
    rw [show site v r = (Case.task v r).«at» by simp only [site, hc, ↓reduceIte]] at hw
    have hF' : (mergedForwardRefusal v (Case.task v r) r (Case.reported v r) true).2 = false := by
      simpa only [ForwardFenced, hc, Bool.not_eq_true] using hF
    have hB : reportOn B r = reportOn.fin B (refuse B 409 att.2.1 att.2.2) := by
      change reportOn { s := v, effects := [], «at» := t, group := some { place := m } } r = _
      have hAt' : ((attestationOf v (Case.task v r) (Case.row v r) (Case.entry v r) r true
          (lateReviewReport v (Case.task v r) (Case.row v r) (Case.entry v r) r)).2.1 != "") = true := by
        simpa only [att, ht] using hne
      navigate [↓ite_serves hJ.1.1.1, ↓ite_entry hJ.entry_bools, ↓ite_return hw,
        f0, g1, g2, g3, fwk, hc, hl, hF', hAt']
      all_goals simp only [B, att, ht] <;> rfl
    rw [step_report_eq (e := NewReport t r) rfl]
    change Refused s _ _ (report s t r)
    rw [report_of_member_read hm hm0 hread, hB, afterMember_refuse, hcode]
    exact refused_refuse s t _ _ _
  · intro hst hgen hlate
    rw [step_report_eq (e := NewReport t r) rfl]
    change Refused s _ _ (report s t r)
    rw [report_late hm hm0 hst,
      lateMember_refuse (lateChecks_clear hgen) (by rw [reportMember_place hm hm0]; exact hlate)]
    exact refused_refuse s t _ _ _

/-- info: 'Workflow.HeldCompletion.member_settled_refused_rule' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms member_settled_refused_rule

private theorem group_yields {α : Type} (xs : List α) (x : Stepping) (g : Option GroupTake)
    (f : α → Stepping → Id (ForInStep Stepping))
    (hf : ∀ a b, ∃ y, f a b = .yield y ∧ f a { b with group := g } = .yield { y with group := g }) :
    (forIn xs { x with group := g } f).run = { (forIn xs x f).run with group := g } := by
  induction xs generalizing x with
  | nil => rfl
  | cons a xs ih =>
    obtain ⟨y, hy, hg⟩ := hf a x
    simp only [List.forIn_cons, hy, hg, Id.run_bind]
    exact ih y

-- Match the literal stepping in the expanded report body, not a record update with an unknown base.
private theorem keepAttestations_some (s : State) (es : List Effect) (at_ : Core.Time) (g : GroupTake)
    (carry : List GroupReport) (i : Nat) (r : Report) (as_ : List Attestation) :
    keepAttestations ⟨s, es, at_, some g, carry⟩ i r as_ =
      { keepAttestations ⟨s, es, at_, none, carry⟩ i r as_ with group := some g } := by
  let x : Stepping := ⟨s, es, at_, none, carry⟩
  change keepAttestations { x with group := some g } i r as_ =
    { keepAttestations x i r as_ with group := some g }
  have he : keepEvidence { x with group := some g } as_ = { keepEvidence x as_ with group := some g } := by
    unfold keepEvidence
    exact group_yields as_ x (some g) _ fun _ _ => ⟨_, rfl, rfl⟩
  simp only [keepAttestations_eq, he]
  split <;> rfl

private theorem tellLateReview_some (s : State) (es : List Effect) (at_ : Core.Time) (g : GroupTake)
    (carry : List GroupReport) (i : Nat) (entry : Int64) (c : Handoff) (row : Row) :
    tellLateReview ⟨s, es, at_, some g, carry⟩ i entry c row =
      { tellLateReview ⟨s, es, at_, none, carry⟩ i entry c row with group := some g } := by
  let x : Stepping := ⟨s, es, at_, none, carry⟩
  change tellLateReview { x with group := some g } i entry c row =
    { tellLateReview x i entry c row with group := some g }
  unfold tellLateReview
  simp only [Id.run_bind, Id.run_pure]
  refine group_yields _ x (some g) _ fun _ _ => ?_
  dsimp only [Id.run, pure, bind]
  repeat' split
  all_goals exact ⟨_, rfl, rfl⟩

private theorem closeOwed_some (s : State) (es : List Effect) (at_ : Core.Time) (g : GroupTake)
    (carry : List GroupReport) (p : Owed → Bool) (o : Core.Outcome) :
    closeOwed ⟨s, es, at_, some g, carry⟩ p o =
      { closeOwed ⟨s, es, at_, none, carry⟩ p o with group := some g } := by
  rw [closeOwed_eq, closeOwed_eq]

private theorem emit_some (s : State) (es : List Effect) (at_ : Core.Time) (g : GroupTake)
    (carry : List GroupReport) (e : Effect) :
    (emit ⟨s, es, at_, some g, carry⟩ e).2 =
      { (emit ⟨s, es, at_, none, carry⟩ e).2 with group := some g } := rfl

private theorem completedRow_record (s : State) (at_ : Core.Time) (r : Report) :
    (completedRow s at_ r).record = r.record := by
  unfold completedRow
  split <;> change (ratedRow s at_ r).record = r.record <;> unfold ratedRow <;> dsimp only <;> split <;> rfl

/-- The held implementation does not move, and a late review only emits its tells and run record. -/
def HeldInMemberView (v : State) (r : Report) : Prop :=
  (Case.stands v r = Implementing ∧ appliesImplementation v.pullRequest = false ∧
    v.pullRequest.state ≠ PullRequestOpen) ∨ LateReviewed v r

private theorem held_afterTaken {s : State} {t : Core.Time} {r : Report}
    (hc : Case.current s r = true)
    (hl : lateReviewReport s (Case.task s r) (Case.row s r) (Case.entry s r) r = false)
    (hI : Case.stands s r = Implementing) (hm : appliesImplementation s.pullRequest = false)
    (ho : s.pullRequest.state ≠ PullRequestOpen) :
    afterTaken s t r = readStep s t r (rateStep s t r (takenSt s t r)) := by
  rw [afterTaken_implementing hc hl (by rw [stands_beq hI, stands_beq hI]; decide)
    (by rw [stands_beq hI]; decide)]
  have ho' : (s.pullRequest.state == PullRequestOpen) = false := by simpa using ho
  simp only [ho', Bool.and_false, Bool.false_and, Bool.false_eq_true, ↓reduceIte, hm]

private theorem setGroup_ite (c : Prop) [Decidable c] (x y : Stepping) (g : Option GroupTake) :
    { (if c then x else y) with group := g } =
      if c then { x with group := g } else { y with group := g } := by
  split <;> rfl

local macro "member_report_checks" h:ident s:ident r:ident : tactic => `(tactic| (
  obtain ⟨⟨hJ, hR⟩, hc⟩ := $h
  have fc : Case.current $s $r = true := hc
  have f0 := Fresh.bools hJ.1.1.1.1
  obtain ⟨g1, g2, g3⟩ := OfTask.bools hJ.1.1
  have fwk := OfTheWorker.bool hJ.1
  simp only [Case.worker] at fwk
  obtain ⟨l1, l2, l3, l4, l5, l6, l7, l8⟩ := RefusedLater.bools hR
  have hsite : site $s $r = (Case.task $s $r).«at» := by simp only [site, fc, ↓reduceIte]
  rw [hsite] at l2
  simp only [Case.late, fc, Bool.true_and] at l3 l4 l7 l8
  navigate [↓ite_serves hJ.1.1.1, ↓ite_entry hJ.entry_bools, ↓ite_return l2,
    f0, g1, g2, g3, fc, l1, l3, l4, l5, l6, l7, l8, fwk]))

set_option maxHeartbeats 1000000 in
private theorem reportOn_held_implementer {s : State} {t : Core.Time} {r : Report} (m : Int64)
    (hv : Valid s r) (hl : lateReviewReport s (Case.task s r) (Case.row s r) (Case.entry s r) r = false)
    (hI : Case.stands s r = Implementing) (hm : appliesImplementation s.pullRequest = false)
    (ho : s.pullRequest.state ≠ PullRequestOpen) (P : Stepping → Prop)
    (expected : P { afterTaken s t r with group := some { place := m, settle := true } }) :
    P (reportOn { s, effects := [], «at» := t, group := some { place := m } } r) := by
  have hc : Case.current s r = true := hv.2
  have ho' : (s.pullRequest.state == PullRequestOpen) = false := by simpa using ho
  rw [held_afterTaken hc hl hI hm ho] at expected
  member_report_checks hv s r
  simp (config := { zeta := false, zetaHave := false }) only [↓zetaData, ite_app, ite_app2,
    takenSt, readStep, rateStep, keptOf, worked, ended, carried, completedRow, deferredRead, ratedRow,
    Case.late] at expected ⊢
  simp only [hc, hl, hI, hm, ho', show (Implementing == Planning) = false from rfl,
    show (Implementing == Retro) = false from rfl, beq_self_eq_true,
    Bool.false_eq_true, ↓reduceIte, Bool.not_true, Bool.not_false, Bool.true_and, Bool.and_true, Bool.false_and,
    Bool.and_false, Bool.true_or, Bool.or_true, Bool.false_or, Bool.or_false, Id.run_pure] at expected ⊢
  simp only [apply_ite Id.run, Id.run_pure, setGroup_ite, apply_ite reportOn.settleOwed] at expected ⊢
  simp only [reportOn.settleOwed, Option.isSome_some, Option.isNone_some, Option.map_some,
    spend, closeOwed_some, keepAttestations_some, emit_some,
    Case.row, Case.entry, Case.entryOf, Case.place,
    Case.task, Case.index, deferredRead, hc, Bool.true_and, Bool.and_true] at expected ⊢
  repeat' (first | exact expected | (split <;> simp_all only [Bool.true_and, Bool.and_true, ↓reduceIte]))

private theorem late_review_attests {s : State} {r : Report}
    (hl : lateReviewReport s (Case.task s r) (Case.row s r) (Case.entry s r) r = true) :
    s.attests = true := by
  cases ha : s.attests
  · exact Bool.noConfusion ((lateReview_off (r := r) ha).symm.trans hl)
  · rfl

set_option maxHeartbeats 1000000 in
private theorem reportOn_held_late_review {s : State} {t : Core.Time} {r : Report} (m : Int64)
    (hv : Valid s r) (hl : lateReviewReport s (Case.task s r) (Case.row s r) (Case.entry s r) r = true)
    (P : Stepping → Prop) (expected : P { afterTaken s t r with group := some { place := m, settle := true } }) :
    P (reportOn { s, effects := [], «at» := t, group := some { place := m } } r) := by
  have hc : Case.current s r = true := hv.2
  have ha := late_review_attests hl
  rw [afterTaken_late hc hl, completedRow_record] at expected
  member_report_checks hv s r
  simp (config := { zeta := false, zetaHave := false }) only [↓zetaData, ite_app, ite_app2,
    takenSt, keptOf, carried, completedRow, ratedRow, deferredRead, reportStepEffect, Case.late] at expected ⊢
  simp only [hc, hl, ha, Bool.not_true, Bool.false_eq_true, ↓reduceIte, Bool.true_and, Bool.and_true, Bool.false_and,
    Bool.and_false, Id.run_pure] at expected ⊢
  simp only [apply_ite Id.run, Id.run_pure, setGroup_ite, apply_ite reportOn.settleOwed] at expected ⊢
  simp only [reportOn.settleOwed, Option.isSome_some, Option.isNone_some, Option.map_some,
    spend, closeOwed_some, keepAttestations_some, tellLateReview_some, emit_some,
    Case.row, Case.entry, Case.entryOf, Case.place,
    Case.task, Case.index, deferredRead, hc, Bool.true_and, Bool.and_true] at expected ⊢
  repeat' (first | exact expected | (split <;> simp_all only [Bool.true_and, Bool.and_true, ↓reduceIte]))

private theorem reportOn_held_member {s : State} {t : Core.Time} {r : Report} (m : Int64)
    (hv : Valid s r) (hs : HeldInMemberView s r) :
    reportOn { s, effects := [], «at» := t, group := some { place := m } } r =
      { afterTaken s t r with group := some { place := m, settle := true } } := by
  let result := { afterTaken s t r with group := some { place := m, settle := true } }
  cases hl : lateReviewReport s (Case.task s r) (Case.row s r) (Case.entry s r) r
  · obtain ⟨hI, hm, ho⟩ := hs.resolve_right (fun h => Bool.noConfusion (hl.symm.trans h.2))
    exact reportOn_held_implementer m hv hl hI hm ho (· = result) rfl
  · exact reportOn_held_late_review m hv hl (· = result) rfl

private theorem held_member_plain {s : State} {t : Core.Time} {r : Report}
    (hv : Valid s r) (hs : HeldInMemberView s r) (ha : s.attests = false) :
    TakenBase s t r (afterTaken s t r).s ∧
      Stays s t r (afterTaken s t r).s (afterTaken s t r).effects (roundOf s t r) := by
  have hl := lateReview_off (r := r) ha
  obtain ⟨hI, hm, ho⟩ := hs.resolve_right (fun h => Bool.noConfusion (hl.symm.trans h.2))
  have hret : (Case.stands s r == Retro) = false := by rw [stands_beq hI]; decide
  have hstep : (Case.stands s r == StepPhase) = false := by rw [stands_beq hI]; decide
  rw [held_afterTaken hv.2 hl hI hm ho, takenSt_off ha hstep, roundOf_nil (by rw [hI]; decide)]
  obtain ⟨⟨L, hL⟩, -, -⟩ := tail_eq (s := s) (t := t) (r := r) (taken0 s t r)
  obtain ⟨l, hl1, hl2⟩ := tail_app (s := s) (t := t) (r := r) (taken0 s t r)
  refine ⟨?_, ?_, ?_, ?_, ?_, ?_, L, ?_⟩
  · rw [hL]; exact ⟨rfl, rfl⟩
  · rw [hL]; rfl
  · rw [hL]; rfl
  · rw [hL]; rfl
  · rw [hL]; rfl
  · unfold Same
    rw [hl1, List.map_append, hl2, rated_nil (t := t) hret]
    simp only [List.map_append, List.append_assoc, taken0]
  · rw [hL]; rfl

private theorem held_member_attesting {s : State} {t : Core.Time} {r : Report}
    (hv : Valid s r) (ha : s.attests = true)
    (hl : lateReviewReport s (Case.task s r) (Case.row s r) (Case.entry s r) r = false)
    (hI : Case.stands s r = Implementing) (hm : appliesImplementation s.pullRequest = false)
    (ho : s.pullRequest.state ≠ PullRequestOpen) :
    StaysAttestWith (fun q out => out = q.out) s t r (afterTaken s t r).out (roundOf s t r) := by
  have hret : (Case.stands s r == Retro) = false := by rw [stands_beq hI]; decide
  have hstep : (Case.stands s r == StepPhase) = false := by rw [stands_beq hI]; decide
  obtain ⟨k1, k2, -, k4, k5, k6⟩ := takenSt_frame (t := t) hv.2 ha
  have k3 := takenSt_attestTaken (t := t) hv.2 ha hstep
  rw [held_afterTaken hv.2 hl hI hm ho, roundOf_nil (by rw [hI]; decide)]
  obtain ⟨⟨L, hL⟩, -, -⟩ := tail_eq (s := s) (t := t) (r := r) (takenSt s t r)
  obtain ⟨l, hl1, hl2⟩ := tail_app (s := s) (t := t) (r := r) (takenSt s t r)
  refine ⟨_, rfl, ?_, ?_, ?_, ?_, ?_, ?_, fun _ => ⟨rfl, [], by simp [Stepping.out], fun _ => Or.inl rfl⟩⟩
  · rw [hL]; exact k3.last _
  · rw [hL]; exact k4
  · rw [hL]; exact k1
  · rw [hL]; exact k2
  · rw [hL]; exact k6
  · unfold Same
    rw [hl1, k5, List.map_append, hl2, rated_nil (t := t) hret]
    simp only [List.map_append, List.append_assoc]

private theorem late_member_before_restore {s : State} {t : Core.Time} {r : Report} (hL : LateReviewed s r) :
    LateReviewOutcomeWith (fun q out => out = q.out) s t r (afterTaken s t r).out := by
  obtain ⟨hc, hl⟩ := hL
  have ha := late_review_attests hl
  rw [afterTaken_late hc hl, takenSt_attests hc ha]
  let initial := keepAttestations (taken1 s t r) (Case.index s r) r (keptOf s r)
  let pre := tellLateReview initial (Case.index s r) (reportedRun s r).1.entry (carried s t r) (completedRow s t r)
  obtain ⟨k1, k2, k3, _, k5, k6⟩ := keepAttestations_frame (taken1 s t r) (Case.index s r) r (keptOf s r)
  obtain ⟨l1, l2, l3, _, l5, l, hl1, hall⟩ := tellLateReview_tells initial (Case.index s r)
    (reportedRun s r).1.entry (carried s t r) (completedRow s t r)
  have hid := getD_id_of_noTaskMoves k1 (Case.index s r)
  have hall' : ∀ f ∈ l, LateTell s t r f := by
    intro f hf
    obtain ⟨f1, f2, f3, f4, f5⟩ := hall f hf
    exact ⟨f1, f2.trans hid, f3, f4, f5⟩
  have hp : pre.effects = closes s r ++ l := by
    change (tellLateReview initial _ _ _ _).effects = _
    rw [hl1, k6]
    rfl
  obtain ⟨L, hL⟩ := tellLateReview_state initial (Case.index s r) (reportedRun s r).1.entry
    (carried s t r) (completedRow s t r)
  obtain ⟨ev, hE⟩ := keepAttestations_taken1 s t r
  by_cases hrec : ((completedRow s t r).record != "") = true
  · simp only [hrec, ↓reduceIte, emit_eq]
    refine ⟨_, rfl, ⟨pre.s.lastEffect + 1, ev, ?_⟩, l5.trans k5, ?_, l2.trans k2, l3.trans k3,
      l, [{ reportStepEffect s t r with id := pre.s.lastEffect + 1 }], ?_, hall', ?_⟩
    · dsimp only [pre, initial] at hL ⊢
      rw [hL, hE]
      rfl
    · rw [l1]; exact k1
    · change pre.effects ++ [_] = _
      rw [hp, List.append_assoc]
    · simp [Same, reportStep, hrec, unId]
  · simp only [hrec, Bool.false_eq_true, ↓reduceIte]
    refine ⟨_, rfl, ⟨L, ev, ?_⟩, l5.trans k5, ?_, l2.trans k2, l3.trans k3, l, [], ?_, hall', ?_⟩
    · dsimp only [initial] at hL
      rw [hL, hE]
      rfl
    · rw [l1]; exact k1
    · simpa using hp
    · simp [Same, reportStep, hrec]

/-- At the selected member, the completion is held or read as a late review before the lead is restored. The
event's output includes the settle the member's report owed; the pre-restore clauses compare the member's view. -/
def MemberHeldRule (stepFn : State → Event → State × List Effect) : Prop :=
  ∀ (s : State) (t : Core.Time) (r : Report) (ti : Nat) (m : Int64),
    reportMember s r = (ti, m) → m ≠ 0 → ReadsMember s r ti m →
    let v := (memberStart s t ti m).s
    Valid v r → HeldInMemberView v r →
    ∃ q : Stepping, q.group = some { place := m, settle := true } ∧
      stepFn s (NewReport t r) = (afterMemberReport q ti (s.tasks.getD ti default).«at» s.agentWaiters).out ∧
      PlanCases v
        (TakenBase v t r q.s ∧ Stays v t r q.s q.effects (roundOf v t r))
        (LateReviewOutcomeWith (fun pre out => out = pre.out) v t r q.out ∨
          StaysAttestWith (fun pre out => out = pre.out) v t r q.out (roundOf v t r))

theorem member_held_rule : MemberHeldRule step := by
  intro s t r ti m hm hm0 hread v hv hs
  let q : Stepping := { afterTaken v t r with group := some { place := m, settle := true } }
  refine ⟨q, rfl, ?_, ?_⟩
  · rw [step_report_eq (e := NewReport t r) rfl]
    change report s t r = _
    rw [report_of_member_read hm hm0 hread]
    change (afterMemberReport (reportOn { s := v, effects := [], «at» := t, group := some { place := m } } r) ti
      (s.tasks.getD ti default).«at» s.agentWaiters).out = _
    rw [reportOn_held_member m hv hs]
  · refine ⟨fun ha => held_member_plain hv hs ha, fun ha => ?_⟩
    by_cases hL : LateReviewed v r
    · exact Or.inl (late_member_before_restore hL)
    · have hl : lateReviewReport v (Case.task v r) (Case.row v r) (Case.entry v r) r = false :=
        Bool.eq_false_iff.mpr fun he => hL ⟨hv.2, he⟩
      obtain ⟨hI, hm', ho⟩ := hs.resolve_right hL
      exact Or.inr (held_member_attesting hv ha hl hI hm' ho)

/-- info: 'Workflow.HeldCompletion.member_held_rule' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms member_held_rule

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

/-- The webhook of `a`'s own pull request #42, open at `head`. -/
def opened (head : String) : Event :=
  NewPullRequest 300 { task := "a", own := true, tells := true, pullRequest := openAt head }

/-- The webhook of `a`'s own pull request #42, merged at `head`. -/
def merged (head : String) (intoIssue : Bool) : Event :=
  NewPullRequest 300 { task := "a", own := true, tells := true, pullRequest := mergedAt head intoIssue }

/-- `a`'s own pull request #42, closed without merging at `head`. -/
def closedAt (head : String) : PullRequest := { openAt head with state := PullRequestClosed }

/-- The webhook of `a`'s own pull request #42, closed without merging at `head`. -/
def closed (head : String) : Event :=
  NewPullRequest 300 { task := "a", own := true, tells := true, pullRequest := closedAt head }

/-- `owe_task` effects of the answer `out`, as task and place. -/
def owedPlaces (out : State × List Effect) : List (String × Int64) :=
  (out.2.filter (·.kind == EffectOweTask)).map fun f => (f.owe.task, f.owe.place)

/-- An unfinished implementing run has a commit in its row. Its tester is joined at place 3; neither start is
held or owed. -/
def groupHeld (completed : Core.Time) : State :=
  { held with
    tasks := held.tasks.map fun task => { task with line := task.line.modify 2 fun step => { step with together := true } },
    rows := held.rows.map fun row =>
      if row.task == "a" && row.place == 2 && row.role == Implementer then { row with completed } else row,
    openRuns := [
      { (default : OpenRun) with
        task := "a", place := 2, role := Implementer,
        claim := implementer.claim, generation := held.generation, entry := implementer.entry },
      { (default : OpenRun) with
        task := "a", place := 3, role := Tester,
        claim := "t", generation := held.generation, entry := 1 }] }

/-- Behind the attestation wait the lead-view premises still hold, but intake refuses before reading the member. -/
theorem grouped_intake_reads_its_member :
    let s := { groupHeld 0 with tasks := (groupHeld 0).tasks.map fun task => { task with wait := WaitAttestation } }
    let stoppedPull := { s with pullRequest := closedAt "h2" }
    let r := { implementer with key := "implementer-waiting-group" }
    grouped (Case.task s r) = true ∧ Case.stands s r = Implementing ∧
    Valid s r ∧ appliesImplementation s.pullRequest = false ∧ s.pullRequest.state ≠ PullRequestOpen ∧
    Judged stoppedPull r ∧ Current stoppedPull r ∧ stoppedPull.lingers = false ∧
    ¬ ReturnRefused stoppedPull r ∧ ¬ ForwardFenced stoppedPull r ∧
    Case.stands stoppedPull r = Implementing ∧ AttestRules.Settled stoppedPull.pullRequest r ∧
    ((step s (NewReport 400 r)).2.map (·.refuse.code)) = ["HANDOFF_NO_RUN"] ∧
    ((step stoppedPull (NewReport 400 r)).2.map (·.refuse.code)) = ["HANDOFF_NO_RUN"] := by
  decide +kernel

/-- The late intake refusal neither records the report nor spends its key, with or without the closed pull. -/
theorem grouped_intake_refuses_once :
    let s := { groupHeld 0 with tasks := (groupHeld 0).tasks.map fun task => { task with wait := WaitAttestation } }
    let stoppedPull := { s with pullRequest := closedAt "h2" }
    let r := { implementer with key := "implementer-waiting-group" }
    Refused s 409 "HANDOFF_NO_RUN" (step s (NewReport 400 r)) ∧
      Refused stoppedPull 409 "HANDOFF_NO_RUN" (step stoppedPull (NewReport 400 r)) := by
  dsimp only
  constructor
  all_goals
    refine (member_settled_refused_rule _ 400 _ 0 2 ?_ (by decide)).2 ?_ ?_ ?_
    all_goals decide +kernel

/-- No pull request known yet (main's `TestImplementationReachesTestingWhenHandoffAndPullRequestArriveInEitherOrder`,
the completion first): the completion is taken with no refusal, the implementer's row holds it at `h2`, and task `a`
stays at its implementing step with nothing owed; the pull request's webhook at `h2` then moves `a` to testing and owes
its tester. The same report with the pull request opened first moves `a` at once. -/
theorem held_then_applied :
    ((step noPull (NewReport 200 implementer)).2.all fun f => f.kind != EffectRefuse) = true ∧
    held.tasks.map (·.«at») = [2] ∧ owedPlaces (step noPull (NewReport 200 implementer)) = [] ∧
    (rowAt held.rows "a" 2 Implementer).commit = "h2" ∧ (rowAt held.rows "a" 2 Implementer).completed = 200 ∧
    (step held (opened "h2")).1.tasks.map (·.«at») = [3] ∧ owedPlaces (step held (opened "h2")) = [("a", 3)] ∧
    (step (step noPull (opened "h2")).1 (NewReport 400 implementer)).1.tasks.map (·.«at») = [3] := by
  decide +kernel

/-- `pull-request-missing` notices of the answer `out`. -/
def missingTold (out : State × List Effect) : Nat :=
  (out.2.filter fun f => f.kind == EffectNotice && f.notice.kind == NoticePullRequestMissing).length

/-- A pull request at another head (main's `TestAHeldCompletionIsToldWhenItsPullRequestStandsAtAnotherHead`): the
held completion at `h2` stays held while #42 opens at `h7` and moves to `h8`, the owner told each time with both heads
named; #42's move to `h2` moves `a` to testing and tells nothing more. A completion the route applied with GitHub unread
while the record holds the pull request open at another head is held and told too. -/
theorem another_head_held_and_told :
    missingTold (step held (opened "h7")) = 1 ∧ (step held (opened "h7")).1.tasks.map (·.«at») = [2] ∧
    ((step held (opened "h7")).2.map (·.notice.why)) = [pullRequestAtAnotherHeadWords "L-7" "h2" (openAt "h7") ""] ∧
    missingTold (step (step held (opened "h7")).1 (opened "h8")) = 1 ∧
    (step (step held (opened "h7")).1 (opened "h8")).1.tasks.map (·.«at») = [2] ∧
    missingTold (step (step (step held (opened "h7")).1 (opened "h8")).1 (opened "h2")) = 0 ∧
    (step (step (step held (opened "h7")).1 (opened "h8")).1 (opened "h2")).1.tasks.map (·.«at») = [3] ∧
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
request known yet applies when #42 merges at its commit into another issue's branch. -/
theorem merged_own_head_applies :
    (step (mergedPull "h2" false) (NewReport 200 implementer)).1.tasks.map (·.«at») = [3] ∧
    owedPlaces (step (mergedPull "h2" false) (NewReport 200 implementer)) = [("a", 3)] ∧
    (step (mergedPull "h2" true) (NewReport 200 implementer)).1.tasks.map (·.«at») = [3] ∧
    owedPlaces (step (mergedPull "h2" true) (NewReport 200 implementer)) = [("a", 3)] ∧
    (step held (merged "h2" true)).1.tasks.map (·.«at») = [3] ∧ owedPlaces (step held (merged "h2" true)) = [("a", 3)] := by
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
`h2` with no pull request known yet; #42 merges at `h7` into another issue's branch. The hold ends as the refusal the
completion would have had (`mergedIntoIssueWords`, naming `h7`): the implementer is owed again at place 2 with those
words, its start opened; the held run ends failed, returned to place 2; `a` stays at place 2, its pass count raised;
and its implementer's row no longer holds the completion. `a` has a next move at place 2. (Merged to main at `h7`, the
hold ends as work on main instead: `merged_to_main_applies`.) -/
theorem merged_other_head_ends_hold :
    ((step held (merged "h7" true)).2.map (·.kind)) = [EffectOweTask, EffectOpen, EffectEndStep] ∧
    owedPlaces (step held (merged "h7" true)) = [("a", 2)] ∧
    ((step held (merged "h7" true)).2.getD 0 default).owe.role = Implementer ∧
    ((step held (merged "h7" true)).2.getD 0 default).owe.reason = mergedIntoIssueWords ∧
    ((step held (merged "h7" true)).2.getD 2 default).step.result = ResultFailed ∧
    ((step held (merged "h7" true)).2.getD 2 default).step.returnedTo = 2 ∧
    (step held (merged "h7" true)).1.tasks.map (fun u => (u.«at», u.pass)) =
      held.tasks.map (fun u => (u.«at», u.pass + 1)) ∧
    (rowAt (step held (merged "h7" true)).1.rows "a" 2 Implementer).commit = "" ∧
    HasNextMove (step held (merged "h7" true)).1 "a" 2 ∧ ¬ HasNextMove held "a" 2 := by
  decide +kernel

/-- Task `a` held at `h2` as `held` holds it, its own pull request #42 recorded merged to main at `h7`: a person merged
it outside Legion's merge, so `a` is on main (`onMain`, LEGION 2026-12-18 00:51Z) while it stands at implementing. -/
def onMainHeld : State :=
  { held with tasks := held.tasks.map fun u => { u with pullState := PullRequestMerged, pullHead := "h7" } }

/-- Merged to main at another head while held (LEGION 2026-12-18 20:12Z): #42 merges to main at `h7`, which is not the
completion's commit `h2`. The hold ends by applying `a`'s step as work on main: `a` moves on to place 3, its tester owed
there, its pass count kept and its passed head `h7`; the run ends passed; no refusal; and the implementer's row still
holds the completion at `h2`, the commit no merged head holds, which the close's unmerged heads read. The same where
the record already holds `a` on main (`onMainHeld`, CutoverCopy's conflict). While the tree lingers, nothing more
changes. -/
theorem merged_to_main_applies :
    (step held (merged "h7" false)).1.tasks.map (fun u => (u.«at», u.pass, u.passedHead)) =
      held.tasks.map (fun u => (u.«at» + 1, u.pass, "h7")) ∧
    owedPlaces (step held (merged "h7" false)) = [("a", 3)] ∧
    ((step held (merged "h7" false)).2.all fun f => f.kind != EffectRefuse) = true ∧
    (rowAt (step held (merged "h7" false)).1.rows "a" 2 Implementer).commit = "h2" ∧
    (step onMainHeld (merged "h7" false)).1.tasks.map (fun u => (u.«at», u.pass, u.passedHead)) =
      held.tasks.map (fun u => (u.«at» + 1, u.pass, "h7")) ∧
    owedPlaces (step onMainHeld (merged "h7" false)) = [("a", 3)] ∧
    (rowAt (step onMainHeld (merged "h7" false)).1.rows "a" 2 Implementer).commit = "h2" ∧
    (step { held with lingers := true } (merged "h7" false)).2 = [] := by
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
yet; #42 closes without merging, at another head (`h7`) or at the completion's own (`h2`). The hold ends as the refusal
the completion would have had, closed without merging: the implementer is owed again at place 2 with those words, its
start opened; the held run ends failed, returned to place 2; and `a` has a next move at place 2. While the tree
lingers, the close ends nothing. -/
theorem closed_after_hold_ends_hold :
    ((step held (closed "h7")).2.map (·.kind)) = [EffectOweTask, EffectOpen, EffectEndStep] ∧
    owedPlaces (step held (closed "h7")) = [("a", 2)] ∧
    ((step held (closed "h7")).2.getD 0 default).owe.reason = closedPullRequestWords "a" (closedAt "h7") ∧
    ((step held (closed "h7")).2.getD 2 default).step.result = ResultFailed ∧
    ((step held (closed "h7")).2.getD 2 default).step.returnedTo = 2 ∧
    HasNextMove (step held (closed "h7")).1 "a" 2 ∧
    ((step held (closed "h2")).2.map (·.kind)) = [EffectOweTask, EffectOpen, EffectEndStep] ∧
    ((step held (closed "h2")).2.getD 0 default).owe.reason = closedPullRequestWords "a" (closedAt "h2") ∧
    (step { held with lingers := true } (closed "h7")).2 = [] := by
  decide +kernel

/-- A passed task at its own matching head does not release a hold. The running task still advances. -/
theorem passed_matching_head :
    let b := { held with tasks := held.tasks.map fun t => { t with state := TaskPassed } }
    let e := merged "h2" false
    let task := b.tasks.getD 0 default
    let row := stepRow b task
    task.state = TaskPassed ∧ ¬ PullRequestRules.StandsOnMain task ∧
      PullRequestRules.Judged task row ∧ row.commit = e.pullRequest.pullRequest.head ∧
      ¬ PullRequestRules.SettledAt e.pullRequest.pullRequest row.commit ∧
      step b e = (PullRequestRules.recorded b e.pullRequest, []) ∧
      step b e ≠ PullRequestRules.moved b 300 e.pullRequest 0 task row ∧
      (step held e).1.tasks.map (·.«at») = [3] := by
  decide +kernel


/-! A current, recorded implementer run does not serve a member of a group that already waits. -/

namespace LateImplementer

def before (joined : Bool) (pr : PullRequest) : State :=
  let s := Workflow.Witness.at_ 2
  let t := s.tasks.getD 0 default
  let tester := t.line.getD 2 default
  { s with
    pullRequest := pr,
    tasks := [{ t with line := t.line.set 2 { tester with together := joined }, wait := WaitAttestation }] }

def completion : Report := Workflow.Witness.implementer

def codes (s : State) : List String :=
  ((step s (NewReport 200 completion)).2.filter (·.kind == EffectRefuse)).map (·.refuse.code)

/-- The active-place predicates read an implementer at its own place, but the outer member dispatch refuses its report. -/
theorem held_witness :
    let s := before true default
    Valid s completion ∧ Case.stands s completion = Implementing ∧
      appliesImplementation s.pullRequest = false ∧ s.pullRequest.state ≠ PullRequestOpen ∧
      s.attests = false ∧ codes s = ["HANDOFF_NO_RUN"] ∧
      (step s (NewReport 200 completion)).1.rows ≠ takenRows s 200 completion := by
  decide +kernel

/-- Removing the join leaves the same report taken and the completion held for its pull request. -/
theorem held_control :
    let s := before false default
    Valid s completion ∧ codes s = [] ∧
      (step s (NewReport 200 completion)).1.rows = takenRows s 200 completion ∧
      (step s (NewReport 200 completion)).1.tasks = s.tasks := by
  decide +kernel

theorem held_refutes :
    ¬ (∀ (s : State) (t : Core.Time) (r : Report), Valid s r → Case.stands s r = Implementing →
      appliesImplementation s.pullRequest = false → s.pullRequest.state ≠ PullRequestOpen →
      PlanCases s
        (TakenBase s t r (step s (NewReport t r)).1 ∧
          Stays s t r (step s (NewReport t r)).1 (step s (NewReport t r)).2 (roundOf s t r))
        (LateReviewOutcome s t r (step s (NewReport t r)) ∨
          StaysAttest s t r (step s (NewReport t r)) (roundOf s t r))) := by
  intro keep
  obtain ⟨hv, hi, ha, ho, hp, -, hrows⟩ := held_witness
  exact hrows ((keep (before true default) 200 completion hv hi ha ho).1 hp).2.2.2.1

/-- The late member's refusal precedes the settled pull request's check. -/
theorem settled_witness :
    let s := before true (closedAt "h7")
    Judged s completion ∧ Current s completion ∧ s.lingers = false ∧
      ¬ ReturnRefused s completion ∧ ¬ ForwardFenced s completion ∧ Case.stands s completion = Implementing ∧
      AttestRules.Settled s.pullRequest completion ∧ codes s = ["HANDOFF_NO_RUN"] := by
  decide +kernel

/-- The otherwise identical serial report reaches the settled pull request's refusal. -/
theorem settled_control : codes (before false (closedAt "h7")) = ["HANDOFF_NO_PULL_REQUEST"] := by
  decide +kernel

theorem settled_refutes :
    ¬ (∀ (s : State) (t : Core.Time) (r : Report), Judged s r → Current s r → s.lingers = false →
      ¬ ReturnRefused s r → ¬ ForwardFenced s r → Case.stands s r = Implementing →
      AttestRules.Settled s.pullRequest r → Refused s 409 "HANDOFF_NO_PULL_REQUEST" (step s (NewReport t r))) := by
  intro keep
  obtain ⟨hj, hc, hl, hr, hf, hi, hp, hcode⟩ := settled_witness
  obtain ⟨-, f, he, _, hk, _, hmsg⟩ :=
    keep (before true (closedAt "h7")) 200 completion hj hc hl hr hf hi hp
  unfold codes at hcode
  simp [he, hk, hmsg] at hcode

end LateImplementer

namespace SelectedImplementer

private def before (pr : PullRequest) : State :=
  let s := Workflow.Witness.at_ 2
  let t := s.tasks.getD 0 default
  let member := t.line.getD 1 default
  { s with
    pullRequest := pr,
    tasks := [{ t with «at» := 1, line := t.line.set 1 { member with together := true } }] }

private def completion : Report := Workflow.Witness.implementer

private def heldOutcome (s : State) (out : State × List Effect) : Prop :=
  (out.1.rows.any fun row => row.task == "a" && row.place == 2 && row.role == Implementer && row.commit == "h2") =
    true ∧ out.1.tasks = s.tasks ∧ (out.2.any (·.kind == EffectRefuse)) = false

private def refusedOutcome (s : State) (out : State × List Effect) : Prop :=
  out.1 = { s with lastEffect := s.lastEffect + 1 } ∧
    out.2.map (fun f => (f.kind, f.refuse.status, f.refuse.code)) =
      [(EffectRefuse, 409, "HANDOFF_NO_PULL_REQUEST")]

private def leadReport (s : State) : State × List Effect :=
  (afterMemberReport (reportOn { s, effects := [], «at» := 200, group := some { place := 2 } } completion)
    0 1 s.agentWaiters).out

/-- The recorded implementation is selected beside the planner and held without moving the lead. -/
theorem held_witness :
    let s := before default
    let v := (memberStart s 200 0 2).s
    reportMember s completion = (0, 2) ∧ memberStanding (s.tasks.getD 0 default) 2 = true ∧
      Case.stands s completion = Planning ∧ Case.stands v completion = Implementing ∧
      Valid v completion ∧ heldOutcome s (step s (NewReport 200 completion)) := by
  unfold heldOutcome
  decide +kernel

/-- The same selected member gets the settled pull request's single refusal without recording a report. -/
theorem refused_witness :
    let s := before (closedAt "h7")
    let v := (memberStart s 200 0 2).s
    reportMember s completion = (0, 2) ∧ memberStanding (s.tasks.getD 0 default) 2 = true ∧
      Judged v completion ∧ Current v completion ∧ Case.stands v completion = Implementing ∧
      AttestRules.Settled v.pullRequest completion ∧ refusedOutcome s (step s (NewReport 200 completion)) := by
  unfold refusedOutcome
  decide +kernel

/-- The lead fails the current-report check used by the held rule and does not give the member's settled refusal. -/
theorem lead_plant :
    ¬ Valid (before default) completion ∧
      ¬ refusedOutcome (before (closedAt "h7")) (leadReport (before (closedAt "h7"))) := by
  constructor
  · decide +kernel
  · unfold refusedOutcome
    decide +kernel

end SelectedImplementer

namespace JoinedPullRequest

def before (joined : Bool) (wait : String := "") : State :=
  let t := held.tasks.getD 0 default
  let tester := t.line.getD 2 default
  { held with tasks := [{ t with line := t.line.set 2 { tester with together := joined }, wait }] }

def memberCase (joined : Bool) (e : Event) (wait : String := "") : Prop :=
  let s := before joined wait
  let p := e.pullRequest
  let T := s.tasks.getD 0 default
  let row := stepRow s T
  p.own = true ∧ PullRequestRules.namedTask s p = some 0 ∧ ¬ PullRequestRules.StandsOnMain T ∧
    PullRequestRules.Judged T row ∧ s.lingers = false

/-- The own merged head releases the implementer, but the task still waits for the grouped tester's report. -/
theorem same_head_witness :
    let s := before true
    let e := merged "h2" false
    let pr := e.pullRequest.pullRequest
    let T := s.tasks.getD 0 default
    let row := stepRow s T
    memberCase true e ∧ row.commit = pr.head ∧ PullRequestRules.Applies pr ∧
      pr.state = PullRequestMerged ∧ ¬ PullRequestRules.SettledAt pr row.commit ∧
      (step s e).1.tasks.map (·.«at») = [2] ∧
      (PullRequestRules.moved s 300 e.pullRequest 0 T row).1.tasks.map (·.«at») = [3] := by
  unfold memberCase
  decide +kernel

theorem same_head_control :
    let s := before false
    let e := merged "h2" false
    (step s e).1.tasks.map (·.«at») = [3] ∧ owedPlaces (step s e) = [("a", 3)] := by
  decide +kernel

/-- A group that already waits does not reenter when the pull request closes. -/
theorem waiting_close_witness :
    let s := before true WaitAttestation
    let e := closed "h7"
    let T := s.tasks.getD 0 default
    memberCase true e WaitAttestation ∧ stepsPassed T = false ∧
      PullRequestRules.SettledAt e.pullRequest.pullRequest (stepRow s T).commit ∧
      ¬ PullRequestRules.WorkOnMain T e.pullRequest ∧ Progress.IdsPositive (step s e).2 ∧
      0 ≤ s.lastEffect.toInt ∧ ¬ HasNextMove (step s e).1 "a" 2 := by
  unfold memberCase Progress.IdsPositive
  decide +kernel

theorem waiting_close_control : HasNextMove (step (before false WaitAttestation) (closed "h7")).1 "a" 2 := by
  decide +kernel

end JoinedPullRequest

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
/-- info: 'Workflow.HeldCompletion.Cases.LateImplementer.held_witness' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Cases.LateImplementer.held_witness
/-- info: 'Workflow.HeldCompletion.Cases.LateImplementer.held_control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Cases.LateImplementer.held_control
/-- info: 'Workflow.HeldCompletion.Cases.LateImplementer.held_refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Cases.LateImplementer.held_refutes
/--
info: 'Workflow.HeldCompletion.Cases.LateImplementer.settled_witness' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms Cases.LateImplementer.settled_witness
/--
info: 'Workflow.HeldCompletion.Cases.LateImplementer.settled_control' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms Cases.LateImplementer.settled_control
/--
info: 'Workflow.HeldCompletion.Cases.LateImplementer.settled_refutes' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms Cases.LateImplementer.settled_refutes
/--
info: 'Workflow.HeldCompletion.Cases.SelectedImplementer.held_witness' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms Cases.SelectedImplementer.held_witness
/--
info: 'Workflow.HeldCompletion.Cases.SelectedImplementer.refused_witness' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms Cases.SelectedImplementer.refused_witness
/--
info: 'Workflow.HeldCompletion.Cases.SelectedImplementer.lead_plant' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms Cases.SelectedImplementer.lead_plant
/--
info: 'Workflow.HeldCompletion.Cases.grouped_intake_reads_its_member' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms Cases.grouped_intake_reads_its_member
/-- info: 'Workflow.HeldCompletion.Cases.grouped_intake_refuses_once' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Cases.grouped_intake_refuses_once
/--
info: 'Workflow.HeldCompletion.Cases.JoinedPullRequest.same_head_witness' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms Cases.JoinedPullRequest.same_head_witness
/--
info: 'Workflow.HeldCompletion.Cases.JoinedPullRequest.same_head_control' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms Cases.JoinedPullRequest.same_head_control
/--
info: 'Workflow.HeldCompletion.Cases.JoinedPullRequest.waiting_close_witness' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms Cases.JoinedPullRequest.waiting_close_witness
/--
info: 'Workflow.HeldCompletion.Cases.JoinedPullRequest.waiting_close_control' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms Cases.JoinedPullRequest.waiting_close_control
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
/-- info: 'Workflow.HeldCompletion.Cases.passed_matching_head' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Cases.passed_matching_head
/-- info: 'Workflow.HeldCompletion.Cases.merged_to_main_applies' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Cases.merged_to_main_applies
/-- info: 'Workflow.HeldCompletion.Cases.closed_on_main_applies' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Cases.closed_on_main_applies
/-- info: 'Workflow.HeldCompletion.onMainApplied_passedHead' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms onMainApplied_passedHead
/-- info: 'Workflow.HeldCompletion.hold_ends_rule' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms hold_ends_rule
/-- info: 'Workflow.HeldCompletion.enter_nextMove' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms enter_nextMove
/-- info: 'Workflow.HeldCompletion.refused_entry' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refused_entry
/-- info: 'Workflow.HeldCompletion.refused_next_move' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refused_next_move
/-- info: 'Workflow.HeldCompletion.ended_hold_next_move' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms ended_hold_next_move

end Workflow.HeldCompletion

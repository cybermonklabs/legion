import Cores.Workflow.Proofs
import Cores.Workflow.PullRequestRules

/-!
# A completion with no pull request known yet is held; one on a closed pull request is refused

LEGION's ruling of 2026-12-18 09:36Z on INFRA-3570, on its progress decision of 2026-12-17 23:07Z: an implementer's
completion with no pull request known yet is held as on main, where it waits for a pull request at its own head and
then applies; only a completion whose task's own pull request is closed without merging is refused
HANDOFF_NO_PULL_REQUEST, with its reason, and the issue stays in implementing.

The copy holds that completion as a core state, as main's engine does (`internal/workflow/engine_handoff.go:531-545`,
the implementing case, and `review.go:1819-1830`, `heldImplementationReady`): `report` takes it and records the
implementer's row while the task stands at implementing and its pull request lets no implementation move, and
`pullRequestEvent` moves the task on once a pull request of the task stands at the commit that row holds. The copy's
one source of HANDOFF_NO_PULL_REQUEST is rule 14c (`attestationOf`).

- `ClosedRefusalRule` states rule 14c's refusal over an attestation function: its code is HANDOFF_NO_PULL_REQUEST
  exactly where the report is current, its task stands at implementing and the state's pull request of the task is
  closed. `attestationOf_rule` proves it of the copy, so a completion with no pull request known yet is never refused
  for it.
- `held_valid`: on a plan that does not attest, such a completion is refused by no rule but those that read nothing of
  a pull request (rules 1 to 14a, 15 and 16, and a failed task named).
- `HeldRule` states the hold over a step function: a valid current completion at implementing whose pull request lets
  no implementation move and is not open (none known yet, or merged into another issue's branch) is taken, records the
  implementer's row, moves no task and emits no refusal. `held_rule` proves it of the copy from `valid_report_advances`.
- `AppliesAtOwnHead` states the release over a step function: where the task stands at implementing with its
  implementer's row holding a completion at the commit an own pull request event names, and that pull request lets an
  implementation move, the task moves on as a report's move does. `applies_at_own_head` proves it of the copy from
  `pull_request_event_rule`.
- `ClosedRefusedRule` states the refusal over a step function: a current completion at implementing that rules 1 to
  14a pass, while its task's pull request is closed, is refused 409 HANDOFF_NO_PULL_REQUEST, and the state changes in
  nothing but the effect allocator. `closed_refused_rule` proves it of the copy.
- `Cases`: the table cases, kernel-checked on the copy's `step`.

`Faults/NoPullRefused.lean` plants today's refusal of a completion with no pull request known yet and refutes
`HeldRule`, `valid_report_advances` and `ClosedRefusalRule` with it.
-/

namespace Workflow.HeldCompletion

open Workflow

/-! ## Rule 14c's refusal for a pull request -/

/-- Rule 14c's refusal of an implementation for its pull request, over an attestation function `att` (the copy's
`attestationOf`): its code is HANDOFF_NO_PULL_REQUEST exactly where the report is current, `t` stands at
implementing and the state's pull request of `t` is closed without merging. -/
def ClosedRefusalRule
    (att : State → Task → Row → Run → Report → Bool → Bool → List Attestation × String × String) : Prop :=
  ∀ s t row entry r current late, (att s t row entry r current late).2.1 = "HANDOFF_NO_PULL_REQUEST" ↔
    current = true ∧ standing t = Implementing ∧ s.pullRequest.state = PullRequestClosed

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

/-- Rule 14c's code is HANDOFF_NO_PULL_REQUEST exactly at a current implementation on a closed pull request. -/
theorem attestCode_closed_iff (s : State) (t : Task) (row : Row) (entry : Run) (r : Report) (current late : Bool) :
    AttestRules.attestCode s t row entry r current late = "HANDOFF_NO_PULL_REQUEST" ↔
      current = true ∧ standing t = Implementing ∧ s.pullRequest.state = PullRequestClosed := by
  constructor
  · intro h
    by_cases hO : current = true ∧ AttestRules.OwnOnMain t row r
    · unfold AttestRules.attestCode at h
      rw [RoundRules.ite_t hO] at h
      exact absurd h (by decide)
    by_cases hP : current = true ∧ standing t = Implementing ∧ s.pullRequest.state = PullRequestClosed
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
    have hP : current = true ∧ standing t = Implementing ∧ s.pullRequest.state = PullRequestClosed := ⟨hc, hI, hp⟩
    rw [RoundRules.ite_f hO, RoundRules.ite_t hP]

/-- The copy's rule 14c meets `ClosedRefusalRule`. -/
theorem attestationOf_rule : ClosedRefusalRule attestationOf := by
  intro s t row entry r current late
  rw [AttestRules.attestationOf_code]
  exact attestCode_closed_iff s t row entry r current late

/-! ## The hold -/

/-- Rule 14c refuses nothing of a current implementation, on a plan that does not attest, whose pull request is not
closed and that names no failed task. -/
theorem attestCode_plain {s : State} {r : Report} (hI : Case.stands s r = Implementing)
    (hp : s.pullRequest.state ≠ PullRequestClosed) (ha : s.attests = false) (hf : r.failedTasks = []) :
    AttestRules.attestCode s (Case.task s r) (Case.row s r) (Case.entry s r) r (Case.current s r) (Case.late s r) =
      "" := by
  have hO : ¬ (Case.current s r = true ∧ AttestRules.OwnOnMain (Case.task s r) (Case.row s r) r) := own_off hI
  have hP : ¬ (Case.current s r = true ∧ standing (Case.task s r) = Implementing ∧
      s.pullRequest.state = PullRequestClosed) := fun h => hp h.2.2
  have hA : ¬ (Case.current s r = true ∧ s.attests = true ∧ isStepPlace (Case.task s r) (Case.task s r).«at» = true) :=
    fun h => by rw [ha] at h; exact absurd h.2.1 (by decide)
  have hF : ¬ (r.failedTasks ≠ []) := fun h => h hf
  unfold AttestRules.attestCode
  rw [RoundRules.ite_f hO, RoundRules.ite_f hP, RoundRules.ite_t hA, RoundRules.ite_f hF]

/-- On a plan that does not attest, an implementer's completion while its task's pull request is not closed is
refused by no rule that reads a pull request: given rules 1 to 14a, 15 and 16, and no failed task named, it is
valid. -/
theorem held_valid {s : State} {r : Report} (hJ : Judged s r) (hC : Current s r) (hl : s.lingers = false)
    (hR : ¬ ReturnRefused s r) (hF : ¬ ForwardFenced s r) (hB : ¬ BodyMismatch s r) (hRt : ¬ RatingMismatch s r)
    (ha : s.attests = false) (hf : r.failedTasks = []) (hI : Case.stands s r = Implementing)
    (hp : s.pullRequest.state ≠ PullRequestClosed) : Valid s r := by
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

/-- LEGION's ruling of 2026-12-18 09:36Z over a step function: a valid completion at implementing while its task's
pull request lets no implementation move and is not open (no pull request known yet, or one merged into another
issue's branch) is held as on main. On a plan that does not attest the step takes it (the key applied, `movedAt` the
time), records the implementer's row (`takenRows`), moves no task, run or owed task, and emits only the closes of its
run's owed waits and the round and merge-state reads clause 16 names, so no refusal; on an attesting plan, the
attesting form of the same (`StaysAttest`), or the late review's outcome. -/
def HeldRule (stepFn : State → Event → State × List Effect) : Prop :=
  ∀ (s : State) (t : Core.Time) (r : Report), Valid s r → Case.stands s r = Implementing →
    letsImplementationMove s.pullRequest = false → s.pullRequest.state ≠ PullRequestOpen →
    PlanCases s
      (TakenBase s t r (stepFn s (NewReport t r)).1 ∧
        Stays s t r (stepFn s (NewReport t r)).1 (stepFn s (NewReport t r)).2 (roundOf s t r))
      (LateReviewOutcome s t r (stepFn s (NewReport t r)) ∨
        StaysAttest s t r (stepFn s (NewReport t r)) (roundOf s t r))

/-- A completion at implementing whose pull request lets no implementation move and is not open moves no task: it
is `Still`. -/
theorem still_of {s : State} {t : Core.Time} {r : Report} (hI : Case.stands s r = Implementing)
    (hm : letsImplementationMove s.pullRequest = false) (ho : s.pullRequest.state ≠ PullRequestOpen) :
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
  intro s t r hv hI hm ho
  obtain ⟨-, -, -, -, -, -, -, -, -, -, -, -, -, -, -, h16, -⟩ := valid_report_advances.at s t r
  exact h16 hv (still_of hI hm ho)

/-! ## The release at the completion's own head -/

/-- The held completion applies once a pull request stands at its own head, over a step function: where `T`, the
task an own pull request event names, does not stand as on main, stands at implementing with its implementer's row
holding a completion at the event's head, the tree does not linger and the pull request lets an implementation move
(open, or merged other than into another issue's branch), `T` moves on as a report's move does, carrying that row's
report, telling the owner phase-finished and ending the row's run (`PullRequestRules.moved`). -/
def AppliesAtOwnHead (stepFn : State → Event → State × List Effect) : Prop :=
  ∀ (s : State) (t : Core.Time) (p : PullRequestEvent) (ti : Nat), p.own = true →
    PullRequestRules.namedTask s p = some ti →
    ¬ PullRequestRules.StandsOnMain (s.tasks.getD ti default) →
    PullRequestRules.Judged (s.tasks.getD ti default)
      (PullRequestRules.implementerRow s (s.tasks.getD ti default)) →
    (PullRequestRules.implementerRow s (s.tasks.getD ti default)).commit = p.pullRequest.head →
    s.lingers = false → PullRequestRules.LetsMove p.pullRequest →
    stepFn s (NewPullRequest t p) =
      PullRequestRules.moved s t p ti (s.tasks.getD ti default)
        (PullRequestRules.implementerRow s (s.tasks.getD ti default))

/-- The copy releases the held completion at its own head (`pull_request_event_rule`). -/
theorem applies_at_own_head : AppliesAtOwnHead step := by
  intro s t p ti ho hn hM hJ hh hl hL
  rw [pull_request_event_rule s (NewPullRequest t p) rfl]
  show PullRequestRules.outcome s t p = _
  unfold PullRequestRules.outcome
  have hown : ¬ (p.own = false) := by rw [ho]; decide
  have hm : s.lingers = false ∧ PullRequestRules.LetsMove p.pullRequest := ⟨hl, hL⟩
  rw [RoundRules.ite_f hown]
  simp only [hn]
  rw [RoundRules.ite_f hM, RoundRules.ite_t hJ, RoundRules.ite_t hh, RoundRules.ite_t hm]

/-! ## The refusal on a closed pull request -/

/-- LEGION's ruling of 2026-12-18 09:36Z over a step function: a current completion at implementing that rules 1 to
14a pass, while its task's own pull request is closed without merging, is refused 409 HANDOFF_NO_PULL_REQUEST: the
answer is that one refusal, and the state is as it was but for the effect allocator, so the task stays at
implementing and nothing is recorded. -/
def ClosedRefusedRule (stepFn : State → Event → State × List Effect) : Prop :=
  ∀ (s : State) (t : Core.Time) (r : Report), Judged s r → Current s r → s.lingers = false →
    ¬ ReturnRefused s r → ¬ ForwardFenced s r → Case.stands s r = Implementing →
    s.pullRequest.state = PullRequestClosed → Refused s 409 "HANDOFF_NO_PULL_REQUEST" (stepFn s (NewReport t r))

/-- The copy refuses the completion on a closed pull request (clause 12 of `valid_report_advances`). -/
theorem closed_refused_rule : ClosedRefusedRule step := by
  intro s t r hJ hC hl hR hF hI hp
  have hcode : AttestRules.attestCode s (Case.task s r) (Case.row s r) (Case.entry s r) r (Case.current s r)
      (Case.late s r) = "HANDOFF_NO_PULL_REQUEST" :=
    (attestCode_closed_iff _ _ _ _ _ _ _).mpr ⟨hC, hI, hp⟩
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

/-- `a`'s own pull request #42, open at `head`. -/
def openAt (head : String) : PullRequest :=
  { (default : PullRequest) with
    state := PullRequestOpen, head := head, repo := "o/r", number := 42, branch := "legion/L-7", task := "a" }

/-- The webhook of `a`'s own pull request #42, open at `head`. -/
def opened (head : String) : Event :=
  NewPullRequest 300 { task := "a", own := true, tells := true, pullRequest := openAt head }

/-- `owe_task` effects of the answer `out`, as task and place. -/
def owedPlaces (out : State × List Effect) : List (String × Int64) :=
  (out.2.filter (·.kind == EffectOweTask)).map fun f => (f.owe.task, f.owe.place)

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

end Cases

/-- info: 'Workflow.HeldCompletion.attestationOf_rule' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms attestationOf_rule
/-- info: 'Workflow.HeldCompletion.held_valid' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms held_valid
/-- info: 'Workflow.HeldCompletion.held_rule' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms held_rule
/-- info: 'Workflow.HeldCompletion.applies_at_own_head' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms applies_at_own_head
/-- info: 'Workflow.HeldCompletion.closed_refused_rule' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms closed_refused_rule
/-- info: 'Workflow.HeldCompletion.Cases.held_then_applied' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Cases.held_then_applied
/-- info: 'Workflow.HeldCompletion.Cases.another_head_held_and_told' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Cases.another_head_held_and_told
/-- info: 'Workflow.HeldCompletion.Cases.closed_refused' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Cases.closed_refused

end Workflow.HeldCompletion

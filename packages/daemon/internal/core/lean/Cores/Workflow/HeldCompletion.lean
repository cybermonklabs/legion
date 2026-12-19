import Cores.Workflow.Proofs
import Cores.Workflow.PullRequestRules
import Cores.Workflow.JoinWaitingRules

/-!
# A completion is held only while its pull request can still change

LEGION's rulings of 2026-12-18 09:36Z and 15:40Z on INFRA-3570, on its progress decision of 2026-12-17 23:07Z: an
implementer's completion with no pull request known yet is held as on main, where it waits for a pull request at its
own head and then applies. A completion is held only while its pull request can still change: on a pull request
closed without merging, or merged, into any branch, at another head than its commit, it is refused
HANDOFF_NO_PULL_REQUEST with its reason, naming the merged head, and the issue stays in implementing; at a merged
pull request's head it applies, whichever branch the pull request merged into.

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
  a pull request (rules 1 to 14a, 15 and 16, and a failed task named) and rule 9a (`JoinWaiting`, LEGION 2026-12-19
  18:27:35Z), which reads its task's join wait; without that premise it is false (`Cases.held_valid_cx`).
- `HeldRule` states the hold over a step function: a valid current completion at implementing that no pull request
  applies and whose pull request is not open is taken, records the implementer's row, moves no task and emits no
  refusal. `held_rule` proves it of the copy from `valid_report_advances`.
- `merged_head_passing`: a valid completion at a merged pull request's head, whichever branch it merged into, passes,
  so clause 7 of `valid_report_advances` moves its task on.
- `AppliesAtOwnHead` states the release over a step function: where the task stands at implementing with its
  implementer's row holding a completion at the commit an own pull request event names, and that pull request applies
  it (open, or merged into any branch), the task moves on as a report's move does. `applies_at_own_head` proves it of
  the copy from `pull_request_event_rule`.
- `SettledRefusedRule` states the refusal over a step function: a current completion at implementing that rules 1 to
  14a pass, rule 9a among them (its task does not wait for its join), while its task's pull request is settled against
  it, is refused 409 HANDOFF_NO_PULL_REQUEST, and the state changes in nothing but the effect allocator.
  `settled_refused_rule` proves it of the copy; without rule 9a's premise it is false (`Cases.settled_refused_cx`).
- `Cases`: the table cases, kernel-checked on the copy's `step`.

`Faults/NoPullRefused.lean` plants the refusal of a completion with no pull request known yet, and
`Faults/MergedHeld.lean` the hold of a completion at another head than its merged pull request's; each refutes the
statements it breaks.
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
it is refused by no rule that reads a pull request: given rules 1 to 14a, 15 and 16, rule 9a (its task does not wait
for its join), and no failed task named, it is valid. The excluded case is exactly `JoinWaiting`, the guard of
`Step.lean:720-725` at da1894cd: it yields 409 `HANDOFF_JOIN_WAITING`, key unspent, state unchanged except for the
effect allocator (`JoinWaitingRules.join_waiting_refused`). `Cases.held_valid_cx` refutes the old statement. -/
theorem held_valid {s : State} {r : Report} (hJ : Judged s r) (hC : Current s r) (hW : ¬ JoinWaiting s r)
    (hl : s.lingers = false)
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
  · -- rule 16b (LEGION 2026-12-18 08:34Z, item (8)) records no head on a plan that does not attest
    rcases h with h | h | h | h
    · exact hRt h
    · obtain ⟨-, h⟩ := h
      unfold passesHeadless passRecordsHead at h
      simp [ha] at h
    · -- rule 16a (LEGION 2026-12-18 23:26Z) reads a merger's report at the merge
      exact absurd (h.2.1.symm.trans hI) (by decide)
    · exact hW h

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

/-- The held completion applies once a pull request stands at its own head, over a step function: where `T`, the
task an own pull request event names, does not stand as on main, stands at implementing with its implementer's row
holding a completion at the event's head, the tree does not linger and the pull request applies it (open, or merged,
into any branch), `T` moves on as a report's move does, carrying that row's report, telling the owner phase-finished
and ending the row's run (`PullRequestRules.moved`). -/
def AppliesAtOwnHead (stepFn : State → Event → State × List Effect) : Prop :=
  ∀ (s : State) (t : Core.Time) (p : PullRequestEvent) (ti : Nat), p.own = true →
    PullRequestRules.namedTask s p = some ti →
    ¬ PullRequestRules.StandsOnMain (s.tasks.getD ti default) →
    PullRequestRules.Judged (s.tasks.getD ti default)
      (PullRequestRules.implementerRow s (s.tasks.getD ti default)) →
    (PullRequestRules.implementerRow s (s.tasks.getD ti default)).commit = p.pullRequest.head →
    s.lingers = false → PullRequestRules.Applies p.pullRequest →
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
  have hm : s.lingers = false ∧ PullRequestRules.Applies p.pullRequest := ⟨hl, hL⟩
  rw [RoundRules.ite_f hown]
  simp only [hn]
  -- rule 2 (LEGION 2026-12-18 23:44Z) reads a task at its merge; this task stands at implementing
  have hMg : ¬ CaseRules.phaseOf (s.tasks.getD ti default) = Merging := by rw [hJ.1]; decide
  rw [RoundRules.ite_f hMg]
  rw [RoundRules.ite_f hM, RoundRules.ite_t hJ, RoundRules.ite_t hh, RoundRules.ite_t hm]

/-! ## The refusal on a settled pull request -/

/-- LEGION's rulings of 2026-12-18 09:36Z and 15:40Z over a step function: a current completion at implementing that
rules 1 to 14a pass, rule 9a among them (LEGION 2026-12-19 18:27:35Z: its task does not wait for its join), while its
task's own pull request is closed without merging, or merged, into any branch, at another head than its commit, is
refused 409 HANDOFF_NO_PULL_REQUEST, changing only the effect allocator. The excluded case is exactly `JoinWaiting`, the
guard at `Step.lean:720-725` at da1894cd: it yields 409 `HANDOFF_JOIN_WAITING`, key unspent, state unchanged except
for the effect allocator (`JoinWaitingRules.join_waiting_refused`). `Cases.settled_refused_cx` refutes the old rule. -/
def SettledRefusedRule (stepFn : State → Event → State × List Effect) : Prop :=
  ∀ (s : State) (t : Core.Time) (r : Report), Judged s r → Current s r → ¬ JoinWaiting s r → s.lingers = false →
    ¬ ReturnRefused s r → ¬ ForwardFenced s r → Case.stands s r = Implementing →
    AttestRules.Settled s.pullRequest r → Refused s 409 "HANDOFF_NO_PULL_REQUEST" (stepFn s (NewReport t r))

/-- The copy refuses the completion on a settled pull request (clause 12 of `valid_report_advances`). -/
theorem settled_refused_rule : SettledRefusedRule step := by
  intro s t r hJ hC hW hl hR hF hI hp
  have hcode : AttestRules.attestCode s (Case.task s r) (Case.row s r) (Case.entry s r) r (Case.current s r)
      (Case.late s r) = "HANDOFF_NO_PULL_REQUEST" :=
    (attestCode_settled_iff _ _ _ _ _ _ _).mpr ⟨hC, hI, hp⟩
  have hA : AttestRefused s r := by
    unfold AttestRefused
    exact ⟨hJ, Or.inl hC, hW, hl, hR, hF, by unfold AttestationRefused; rw [hcode]; decide⟩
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

/-- `a`'s own pull request #42, merged at `head`, into another issue's branch where `intoIssue`. -/
def mergedAt (head : String) (intoIssue : Bool) : PullRequest :=
  { openAt head with state := PullRequestMerged, mergedIntoIssueBase := intoIssue }

/-- The webhook of `a`'s own pull request #42, open at `head`. -/
def opened (head : String) : Event :=
  NewPullRequest 300 { task := "a", own := true, tells := true, pullRequest := openAt head }

/-- The webhook of `a`'s own pull request #42, merged at `head`. -/
def merged (head : String) (intoIssue : Bool) : Event :=
  NewPullRequest 300 { task := "a", own := true, tells := true, pullRequest := mergedAt head intoIssue }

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

/-- The refusal's words at a pull request merged at `h7`: they name the merged head. -/
def mergedWords : String :=
  "pull request o/r#42 of task a is merged at head h7, not at this completion's commit h2, so this completion cannot move the task; nothing was recorded. " ++
    "If h7 holds your work, complete again with a report whose head is h7; otherwise your architect decides this issue's phase."

/-- Merged at another head (LEGION 2026-12-18 15:40Z): into another issue's branch or into the issue's base, the
completion at `h2` is refused 409 HANDOFF_NO_PULL_REQUEST with words that name the merged head `h7`; the state is as it
was but for the effect allocator, so `a` stays at its implementing step. -/
theorem merged_other_head_refused :
    (step (mergedPull "h7" true) (NewReport 200 implementer)).1 =
      { mergedPull "h7" true with lastEffect := (mergedPull "h7" true).lastEffect + 1 } ∧
    ((step (mergedPull "h7" true) (NewReport 200 implementer)).2.map fun f =>
      (f.kind, f.refuse.status, f.refuse.code, f.refuse.words)) =
      [(EffectRefuse, 409, "HANDOFF_NO_PULL_REQUEST", mergedWords)] ∧
    (step (mergedPull "h7" false) (NewReport 200 implementer)).1 =
      { mergedPull "h7" false with lastEffect := (mergedPull "h7" false).lastEffect + 1 } ∧
    ((step (mergedPull "h7" false) (NewReport 200 implementer)).2.map fun f =>
      (f.kind, f.refuse.status, f.refuse.code, f.refuse.words)) =
      [(EffectRefuse, 409, "HANDOFF_NO_PULL_REQUEST", mergedWords)] ∧
    (mergedPull "h7" true).tasks.map (·.«at») = [2] := by
  decide +kernel

/-! ## The statements before rule 9a, refuted -/

/-- `noPull` with task `a` waiting for its join (rule 9a's case for the implementer's completion). -/
def joinNoPull : State := { noPull with tasks := noPull.tasks.map fun t => { t with wait := WaitJoin } }

/-- `closedPull` with task `a` waiting for its join. -/
def joinClosed : State := { closedPull with tasks := closedPull.tasks.map fun t => { t with wait := WaitJoin } }

/-- `held_valid` as it stood before rule 9a: its premises without `¬ JoinWaiting`. -/
def HeldValidBefore9a : Prop :=
  ∀ (s : State) (r : Report), Judged s r → Current s r → s.lingers = false → ¬ ReturnRefused s r →
    ¬ ForwardFenced s r → ¬ BodyMismatch s r → ¬ RatingMismatch s r → s.attests = false → r.failedTasks = [] →
    Case.stands s r = Implementing → ¬ AttestRules.Settled s.pullRequest r → Valid s r

/-- **`held_valid` before rule 9a is false** (the kernel's counterexample): at `joinNoPull` the implementer's
completion meets every premise of the old statement, and it is not valid: rule 9a refuses it, 409
HANDOFF_JOIN_WAITING. -/
theorem held_valid_cx :
    JoinWaiting joinNoPull implementer ∧
      ((step joinNoPull (NewReport 200 implementer)).2.map fun f => (f.kind, f.refuse.status, f.refuse.code)) =
        [(EffectRefuse, 409, "HANDOFF_JOIN_WAITING")] ∧
      ¬ HeldValidBefore9a := by
  have hW : JoinWaiting joinNoPull implementer := by decide +kernel
  refine ⟨hW, by decide +kernel, fun h => ?_⟩
  have hV := h joinNoPull implementer (by decide +kernel) hW.1 (by decide +kernel) (by decide +kernel)
    (by decide +kernel) (by decide +kernel) (by decide +kernel) (by decide +kernel) (by decide +kernel)
    (by decide +kernel) (by decide +kernel)
  exact hV.1.2 (by unfold RefusedLater; right; right; right; right; right; right; right; right; right; exact hW)

/-- `SettledRefusedRule` as it stood before rule 9a: its premises without `¬ JoinWaiting`. -/
def SettledRefusedBefore9a (stepFn : State → Event → State × List Effect) : Prop :=
  ∀ (s : State) (t : Core.Time) (r : Report), Judged s r → Current s r → s.lingers = false →
    ¬ ReturnRefused s r → ¬ ForwardFenced s r → Case.stands s r = Implementing →
    AttestRules.Settled s.pullRequest r → Refused s 409 "HANDOFF_NO_PULL_REQUEST" (stepFn s (NewReport t r))

/-- **`SettledRefusedRule` before rule 9a is false of the copy** (the kernel's counterexample): at `joinClosed` the
implementer's completion meets every premise of the old rule, and the copy refuses it 409 HANDOFF_JOIN_WAITING, not
409 HANDOFF_NO_PULL_REQUEST. -/
theorem settled_refused_cx :
    JoinWaiting joinClosed implementer ∧
      ((step joinClosed (NewReport 200 implementer)).2.map fun f => (f.kind, f.refuse.status, f.refuse.code)) =
        [(EffectRefuse, 409, "HANDOFF_JOIN_WAITING")] ∧
      ¬ SettledRefusedBefore9a step := by
  have hW : JoinWaiting joinClosed implementer := by decide +kernel
  have he : ((step joinClosed (NewReport 200 implementer)).2.map fun f => (f.kind, f.refuse.status, f.refuse.code)) =
      [(EffectRefuse, 409, "HANDOFF_JOIN_WAITING")] := by decide +kernel
  refine ⟨hW, he, fun h => ?_⟩
  obtain ⟨-, f, hf, -, -, -, hc⟩ := h joinClosed 200 implementer (by decide +kernel) hW.1 (by decide +kernel)
    (by decide +kernel) (by decide +kernel) (by decide +kernel) (by decide +kernel)
  rw [hf] at he
  simp only [List.map_cons, List.map_nil, List.cons.injEq, Prod.mk.injEq, and_true] at he
  rw [hc] at he
  exact absurd he.2.2 (by decide)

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
/-- info: 'Workflow.HeldCompletion.Cases.held_valid_cx' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Cases.held_valid_cx
/-- info: 'Workflow.HeldCompletion.Cases.settled_refused_cx' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Cases.settled_refused_cx

end Workflow.HeldCompletion

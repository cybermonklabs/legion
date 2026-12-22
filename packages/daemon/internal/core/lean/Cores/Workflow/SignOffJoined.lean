import Cores.Workflow.ProofsSettle
import Cores.Workflow.SettleAttest

/-!
# The owner's sign-off of a task that implements nothing

The older sign-off rule could not move a task on two lines plan validation takes for a sink
with no implementer (ClassifyB's `TestTheOwnersSignOffOfATaskThatImplementsNothingMovesIt`,
`workflow/signoff_implements_nothing_test.go`; ClassifyJoinedNoHead's
`TestTheOwnersSignOffOfATaskThatImplementsNothingFallsBackOnItsJoinedHead`, `workflow/joined_head_signoff_test.go`):

- `planner acceptance:owner`, no pull request: its need's pull request merged to main before its join, so the outbox
  opens none (`daemon/outbox_task_branch.go`'s `openTaskPullRequest`); the planner names no commit (`api/handoff.go`).
  The sign-off's head is the accepted step's commit, else an approved review's head, else the pull request's head
  (`workflow/engine_transition.go`'s head block): empty, and the fact fails "record the passed head of task b: no
  commit" (`record/attestations.go`'s `SetPassedHead`).
- `acceptance:owner` alone: the fact fails "has no step before its acceptance" (`workflow/engine_acceptance.go`'s
  `acceptedRoleOn`).

LEGION's rule (2026-12-19 06:55:33Z, its order fixed at 2026-12-20 04:37:26Z): no new plan refusal; the owner's sign-off
of a task that implements nothing passes, in order, the head the accepted step names (its commit, or the reviewer's
approved head), else the head of the task's own pull request, else, last, what the task joined: its needs' merged work
at its join, else the base head at its start; never empty. An acceptance-only task's sign-off is taken on the same
order instead of refusing. The joined head never replaces a head the step or the pull request names: after the engine
merges the base forward into the task's pull request, the reviewer approves the pull request's new head, not the joined
one (S4OnMain's case).

## The copy's sign-off

The workflow core checks the commit the owner names (`signOffReadJudged`) and records it in the acceptance's row
(`signedOffRow`). The loader also restores recorded sign-offs as completed rows, with no commit for a sign-off
recorded before the request named one. `settleSignOffs` moves a signed-off task with `moveOn` (`Step.lean`), which
calls `passAttested` (`Attest.lean`): at a task's last implementation step or its last step, `passHead` of the step
and its row supplies the head. The pass writes the passed head only at the last implementation step or for a task
that implements nothing.

The rule is `passHead` (`Attest.lean`): at an acceptance (`Accepting`, the owner's step) whose row records a commit,
that commit, the head the owner's sign-off named (`signedOffRow`; a row persisted before the sign-off named one records
none); else the head the pass names (`namedHead`), and, last, at an acceptance of a task that implements nothing where
`namedHead` names none, the task's joined head (`Task.joinedHead`). At an acceptance the named head is `acceptedHead`,
read as the engine's sign-off reads it: from the row of the step the acceptance accepts (the step before it, the
engine's `acceptedRoleOn`), its commit or, at a review, the approved head, else the task's own pull request's head. At
every other step it is `stepHead` of the step's own row, as before. The copy knows what the task joined from one field:
the loader reads it from `plan_tasks.joined_head`, which the end of the task's join writes (`workflow/task_copy.go`'s
`taskJoined`, from the head the join's row read of the task's branch, `daemon/outbox_task_branch.go`): the needs'
merged work, or the base head the branch started at where the join merged nothing in, as when every need's work is
already on main. A task with no implementer must need a task (`plan/validate_steps.go`'s `noImplementer`), so it always
joins, and on a plan that attests a join that read no head joins again (`taskJoined`): the loader's contract is that the
joined head of a task that implements nothing is known at its sign-off, the hypothesis `joinedHead ≠ ""` below. The copy
has no refusal at an acceptance with no step before it: there `acceptedHead` reads the pull request's head alone.

## Theorems

- `passHead_recorded`, `passHead_signOff`, `passHead_named`, `namedHead_accepting`, `passHead_implements`,
  `passHead_other`: the acceptance row's recorded commit first, the rule's fallback where the row records none, a named
  head kept, the accepted step's head named at an acceptance, and every other pass as before.
- `pass_records_passHead`: `passAttested`'s one write of a passed head, restated with the new head: the passed head a
  pass records is `passHead`'s, exactly where the pass records one.
- `signOff_records`: the sign-off's record writes `signOffHead`, the acceptance row's recorded commit, else the accepted
  step's head, else the pull request's, else the joined head, as the passed and the joined head.
- `sign_off_moves` (`SignOffMoves`): a sign-off of a task that implements nothing always moves it, with `signOffHead`,
  never empty, as its passed head: the merge's gate holds it at its acceptance, waiting for its attestation, its
  acceptance's run ended, or lets it through and it moves on (`SettleAttest.MovesFrom`).
- `record_before_implements` (`passRecordedBefore`): for a task that implements, and at every step that is no
  acceptance, the record is the one with no joined-head fallback (`headBefore`).

## A task that waits for its join (LEGION, 2026-12-19 11:10:53Z)

ClassifyJoinWait: with a sign-off that takes every acceptance-first task, on a plan that does not attest, the owner's
sign-off of such a task that still waits for the join of its needs moves it to merging with joined head "", and the
merger and the retro start on a branch that never took its needs' work. LEGION ruled: `signOffRefusal` refuses the
sign-off while the task waits for the join of its needs, with the reason "the task waits for the join of its needs",
writing no sign-off mark; the owner signs off once the join lands. `signOff` is the sign-off as the engine judges and
the copy moves it: that refusal, changing nothing, else `moveOn`. `SignOffRule` states both parts over a sign-off;
`join_wait_refused` and `sign_off_rule` hold of `signOff`, which states the engine's refusal in the copy's terms (the
engine's own refusal is tested in Go, `workflow/signoff_join_wait_test.go`). `SignsOff`'s premise that the task stands
with no wait holds the rule's premise, not waiting for its join (`signsOff_not_joining`), so `sign_off_moves` and
`passHead_signOff` need no other. `Faults/SignOffBeforeJoin.lean` plants that sign-off, which keeps the core's check of
the head the owner read and moves the waiting task with an empty joined head, refuted, with the control after the join.

`Faults/SignOffRefused.lean` plants the two refusals, refuted, with the control on a task that implements;
`Faults/SignOffJoinedReplaces.lean` plants the joined head replacing the head the sign-off names, keeping the
acceptance row's recorded commit first, refuted on S4OnMain's merge-forward line, with the control where the pass names
none.
-/

namespace Workflow.SignOffJoined

open Workflow

/-- The owner's sign-off of the task `t` at its last step, as the copy runs it: on a plan that attests, `t` stands
running with no wait at its acceptance (`Accepting`), the last step place of its line, and implements nothing. Standing
with no wait, it does not wait for the join of its needs (`signsOff_not_joining`), the premise of LEGION's rule of
11:10:53Z: a sign-off of a task that waits for its join is refused (`signOff`, `SignOffRule`). -/
def SignsOff (s : State) (t : Task) : Prop :=
  s.attests = true ∧ isStepPlace t t.«at» = true ∧ isStepPlace t (t.«at» + 1) = false ∧
    (stepAt t t.«at»).1.phase = Accepting ∧ implements t = false ∧ t.state = TaskRunning ∧ t.wait = ""

instance (s : State) (t : Task) : Decidable (SignsOff s t) := by unfold SignsOff; infer_instance

/-! ## The rule -/

/-- An acceptance whose row records a commit passes that commit: the head the owner's sign-off named
(`signedOffRow`), whatever the accepted step, the pull request or the join name since. -/
theorem passHead_recorded (rows : List Row) (t : Task) {step : LineStep} (row : Row) (hp : step.phase = Accepting)
    (hr : row.commit ≠ "") : passHead rows t step row = row.commit := by
  simp [passHead, hp, hr]

/-- The owner's sign-off of a task that implements nothing, where its acceptance's row records no commit and neither
the step it accepts nor the task's pull request names a head, passes its joined head. -/
theorem passHead_signOff (rows : List Row) (t : Task) {step : LineStep} (row : Row) (hp : step.phase = Accepting)
    (hr : row.commit = "") (hi : implements t = false) (hs : acceptedHead rows t = "") :
    passHead rows t step row = t.joinedHead := by
  simp [passHead, namedHead, hp, hr, hi, hs]

/-- A head the pass names is the head passed, where the step is no acceptance or its row records no commit: the
joined head never replaces it. -/
theorem passHead_named (rows : List Row) (t : Task) (step : LineStep) (row : Row)
    (hr : row.commit = "" ∨ step.phase ≠ Accepting) (hs : namedHead rows t step row ≠ "") :
    passHead rows t step row = namedHead rows t step row := by
  rcases hr with hr | hr
  · simp [passHead, hs, hr]
  · simp [passHead, hs, hr]

/-- At an acceptance the head a pass names is the accepted step's (`acceptedHead`), as the engine's sign-off reads the
report of the step it accepts. -/
theorem namedHead_accepting (rows : List Row) (t : Task) {step : LineStep} (row : Row) (hp : step.phase = Accepting) :
    namedHead rows t step row = acceptedHead rows t := by
  simp [namedHead, hp]

/-- A task that implements passes the head the pass names, never its joined head, where the step is no acceptance or
its row records no commit. -/
theorem passHead_implements {rows : List Row} {t : Task} (step : LineStep) (row : Row)
    (hr : row.commit = "" ∨ step.phase ≠ Accepting) (hi : implements t = true) :
    passHead rows t step row = namedHead rows t step row := by
  rcases hr with hr | hr
  · simp [passHead, hi, hr]
  · simp [passHead, hi, hr]

/-- A step that is no acceptance passes the head it names, as before the rule. -/
theorem passHead_other (rows : List Row) (t : Task) {step : LineStep} (row : Row) (hp : step.phase ≠ Accepting) :
    passHead rows t step row = stepHead t step row := by
  simp [passHead, namedHead, hp]

/-! ## The record of a pass -/

/-- Where a pass records a head (`passAttested`'s first part): on a plan that attests, at a step place the task does not
wait for its attestation at, its last implementation step or its last step. -/
def Records (s : State) (t : Task) : Bool :=
  s.attests && isStepPlace t t.«at» && t.wait != WaitAttestation &&
    (t.«at» == lastImplementation t || (isStepPlace t t.«at» && !isStepPlace t (t.«at» + 1)))

/-- `passAttested`'s one write of a passed head, read with the new head: the passed head a pass records is `passHead`'s
of the task's step and its row, where it records one and the step is the task's last implementation step or the task
implements nothing; else the task keeps its head. -/
theorem pass_records_passHead (x : Stepping) (j : Nat) :
    let T := x.s.tasks.getD j default
    let step := (stepAt T T.«at»).1
    (SettleFrame.passRecorded x j).1.passedHead =
      if Records x.s T = true ∧ (T.«at» == lastImplementation T || !implements T) = true then
        passHead x.s.rows T step (rowAt x.s.rows T.id T.«at» step.role)
      else T.passedHead := by
  intro T step
  unfold SettleFrame.passRecorded
  dsimp only
  split
  · rename_i hc
    split
    · rename_i hi
      rw [if_pos ⟨hc, hi⟩]; rfl
    · rename_i hi
      rw [if_neg (fun h => hi h.2)]; rfl
  · rename_i hc
    rw [if_neg (fun h => hc h.1)]; rfl

/-- The head the owner's sign-off of the task at index `j` of `x` passes: the commit its acceptance's row records (the
head the sign-off named), else, in LEGION's order, the head the step it accepts names, else its pull request's
(`acceptedHead`), else, last, its joined head. -/
def signOffHead (x : Stepping) (j : Nat) : String :=
  let T := x.s.tasks.getD j default
  let recorded := (rowAt x.s.rows T.id T.«at» (stepAt T T.«at»).1.role).commit
  let named := acceptedHead x.s.rows T
  if recorded != "" then recorded else if named == "" then T.joinedHead else named

/-- The sign-off's head is never empty where the task's joined head is known. -/
theorem signOffHead_ne (x : Stepping) (j : Nat) (hJ : (x.s.tasks.getD j default).joinedHead ≠ "") :
    signOffHead x j ≠ "" := by
  unfold signOffHead
  dsimp only
  split
  · rename_i h
    simpa using h
  · split
    · exact hJ
    · rename_i h
      intro he
      exact h (by rw [he]; rfl)

/-- The sign-off's record: `signOffHead`, written as the task's passed and its joined head. -/
theorem signOff_records (x : Stepping) (j : Nat) (hT : SignsOff x.s (x.s.tasks.getD j default)) :
    (SettleFrame.passRecorded x j).1.passedHead = signOffHead x j ∧
      (SettleFrame.passRecorded x j).1.joinedHead = signOffHead x j ∧
      (SettleFrame.passRecorded x j).2 = true := by
  obtain ⟨ha, hs, hl, hp, hi, -, hw⟩ := hT
  unfold SettleFrame.passRecorded signOffHead
  generalize x.s.tasks.getD j default = T at ha hs hl hp hi hw ⊢
  dsimp only
  have hc : (x.s.attests && isStepPlace T T.«at» && T.wait != WaitAttestation &&
      (T.«at» == lastImplementation T || (isStepPlace T T.«at» && !isStepPlace T (T.«at» + 1)))) = true := by
    simp [ha, hs, hl, hw, WaitAttestation]
  rw [if_pos hc]
  have hi' : (T.«at» == lastImplementation T || !implements T) = true := by simp [hi]
  have hh : passHead x.s.rows T (stepAt T T.«at»).1 (rowAt x.s.rows T.id T.«at» (stepAt T T.«at»).1.role) =
      if (rowAt x.s.rows T.id T.«at» (stepAt T T.«at»).1.role).commit != "" then
        (rowAt x.s.rows T.id T.«at» (stepAt T T.«at»).1.role).commit
      else if acceptedHead x.s.rows T == "" then T.joinedHead else acceptedHead x.s.rows T := by
    unfold passHead namedHead
    rw [hp, hi]
    simp only [beq_self_eq_true, Bool.true_and, Bool.not_false, Bool.and_true, ↓reduceIte]
  rw [if_pos hi', hh]
  exact ⟨rfl, rfl, rfl⟩

/-! ## The sign-off moves the task -/

/-- The wait for attestation writes no passed head. -/
theorem waitAttestation_head (st : Stepping) (j : Nat) (hj : j < st.s.tasks.length) :
    ((waitAttestation st j).s.tasks.getD j default).passedHead = (st.s.tasks.getD j default).passedHead := by
  unfold waitAttestation
  dsimp only
  split
  · simp only [putTask, SettleFrame.forgetRunningAgent_tasks, SettleFrame.mootOwed_tasks, SettleFrame.getD_set_self hj]
  · rfl

/-- The gate of a pass that recorded `t`, a task not passed, at index `j` (`passGate` with its wait changed) leaves `t`'s
passed head at `j`: the gate's read leaves a task that is not passed as it is (`SettleFrame.whole_mergeAttested`), and
the wait for attestation and the wait left behind write no passed head. -/
theorem passGate_head (x : Stepping) (j : Nat) (ls : Bool) (t : Task) (hj : j < x.s.tasks.length)
    (hp : t.state ≠ TaskPassed) :
    ((SettleFrame.passGate x j ls t true).2.s.tasks.getD j default).passedHead = t.passedHead := by
  have hta : (putTask x.s.tasks j t).getD j default = t := by
    rw [putTask, SettleFrame.getD_set_self hj]
  have hW := SettleFrame.whole_mergeAttested { x with s.tasks := putTask x.s.tasks j t } j
  rw [SettleFrame.passGate_eq]
  generalize mergeAttested { x with s.tasks := putTask x.s.tasks j t } j = R at hW ⊢
  have hR : R.2.s.tasks.getD j default = t :=
    ((hW.2 j).of_ne (show ((putTask x.s.tasks j t).getD j default).state ≠ TaskPassed by rw [hta]; exact hp)).trans hta
  have hRl : j < R.2.s.tasks.length := by
    rw [hW.1.length]; show j < (putTask x.s.tasks j t).length; rw [putTask, List.length_set]; exact hj
  split
  · split
    · rw [waitAttestation_head R.2 j hRl, hR]
    · split
      · show ((putTask R.2.s.tasks j _).getD j default).passedHead = _
        rw [putTask, SettleFrame.getD_set_self hRl]
        show (R.2.s.tasks.getD j default).passedHead = _
        rw [hR]
      · rw [hR]
  · show ((putTask x.s.tasks j _).getD j default).passedHead = _
    rw [putTask, SettleFrame.getD_set_self hj]

/-- The pass of the sign-off leaves `signOffHead` as the task's passed head. -/
theorem signOff_pass_head (x : Stepping) (j : Nat) (hj : j < x.s.tasks.length)
    (hT : SignsOff x.s (x.s.tasks.getD j default)) :
    ((passAttested x j).2.s.tasks.getD j default).passedHead = signOffHead x j := by
  obtain ⟨h1, -, h3⟩ := signOff_records x j hT
  have hp : (SettleFrame.passRecorded x j).1.state ≠ TaskPassed := by
    rw [SettleFrame.passRecorded_state, hT.2.2.2.2.2.1]; decide
  rw [SettleFrame.passAttested_eq, SettleFrame.recordThen_eq, h3, passGate_head x j _ _ hj hp, h1]

/-- What the owner's sign-off of the task at index `j` of `x` does, by the pass `pass` and the move `move`: the pass
leaves as the task's passed head `signOffHead`, the head its step names else its joined head, which is not empty; then
the merge's gate holds the task at its acceptance, waiting for its attestation, the move ending its acceptance's run
(`end_step`), or lets it through, and the task moves on from the stepping the pass left (`SettleAttest.MovesFrom`:
done, or passed where the plan attests and its line holds no merge, past its last place; else its next place
entered). -/
def SignOffMovedAt (pass : Stepping → Nat → Bool × Stepping)
    (move : Stepping → Nat → Handoff → Notice → StepRecord → Stepping) (x : Stepping) (j : Nat) (c : Handoff)
    (n : Notice) (w : StepRecord) : Prop :=
  ((pass x j).2.s.tasks.getD j default).passedHead = signOffHead x j ∧
    ((pass x j).2.s.tasks.getD j default).passedHead ≠ "" ∧
    ((pass x j).1 = true ∧ ((pass x j).2.s.tasks.getD j default).wait = WaitAttestation ∧
        move x j c n w = (emit (pass x j).2 { (default : Effect) with kind := EffectEndStep, step := workedEnd w }).2 ∨
      (pass x j).1 = false ∧
        SettleAttest.MovesFrom (pass x j).2.s (pass x j).2 j c n w (move x j c n w).s (move x j c n w).effects)

/-- LEGION's rule over a pass and a move: every owner's sign-off of a task that implements nothing, its joined head known
(the loader's contract), moves it with `signOffHead` as its passed head. -/
def SignOffMoves (pass : Stepping → Nat → Bool × Stepping)
    (move : Stepping → Nat → Handoff → Notice → StepRecord → Stepping) : Prop :=
  ∀ (x : Stepping) (j : Nat) (c : Handoff) (n : Notice) (w : StepRecord), j < x.s.tasks.length →
    (x.s.tasks.map (·.id)).Nodup → SignsOff x.s (x.s.tasks.getD j default) →
    (x.s.tasks.getD j default).joinedHead ≠ "" → SignOffMovedAt pass move x j c n w

/-- The copy meets the rule: a sign-off of a task that implements nothing always moves it, with the head its step names,
else its joined head, as its passed head, never empty. -/
theorem sign_off_moves : SignOffMoves passAttested moveOn := by
  intro x j c n w hj hN hT hJ
  have hH := signOff_pass_head x j hj hT
  refine ⟨hH, hH ▸ signOffHead_ne x j hJ, ?_⟩
  cases hb : (passAttested x j).1
  · exact Or.inr ⟨rfl, SettleAttest.moveOn_moves x j c n w rfl hj hN hb⟩
  · refine Or.inl ⟨rfl, passAttested_held_wait hj hb, ?_⟩
    have hw : ((x.s.tasks.getD j default).wait == WaitAttestation) = false := by
      rw [hT.2.2.2.2.2.2]; decide
    rw [moveOn_held hb, hw]
    rfl

/-! ## A task that implements keeps the record before the rule -/

/-- The head a pass names before the joined-head rule: the acceptance row's recorded commit, else `namedHead`, with no
fallback on the joined head. -/
def headBefore (rows : List Row) (t : Task) (step : LineStep) (row : Row) : String :=
  if step.phase == Accepting && row.commit != "" then row.commit else namedHead rows t step row

/-- The pass's record when `headOf` supplies its head. A planted fault can replace the head rule without replacing the
rest of the pass. -/
def passRecordedWith (headOf : List Row → Task → LineStep → Row → String) (st : Stepping) (ti : Nat) :
    Task × Bool := Id.run do
  let mut t := st.s.tasks.getD ti default
  let lastStep := isStepPlace t t.«at» && !isStepPlace t (t.«at» + 1)
  let implemented := t.«at» == lastImplementation t
  let mut changed := t.wait != ""
  if st.s.attests && isStepPlace t t.«at» && t.wait != WaitAttestation && (implemented || lastStep) then
    let step := (stepAt t t.«at»).1
    let row := rowAt st.s.rows t.id t.«at» step.role
    let head := headOf st.s.rows t step row
    if implemented || !implements t then
      t := { t with passedHead := head, passedHeadOnMain := t.passedHeadOnMain && head == t.passedHead }
    t := { t with joinedHead := head }
    changed := true
  return (t, changed)

/-- The copy's record is `passRecordedWith passHead`. -/
theorem passRecorded_with (x : Stepping) (j : Nat) : SettleFrame.passRecorded x j = passRecordedWith passHead x j := by
  unfold SettleFrame.passRecorded passRecordedWith
  rfl

/-- Two records whose head functions agree on the task's step and its row are one record. -/
theorem passRecordedWith_congr {h₁ h₂ : List Row → Task → LineStep → Row → String} (x : Stepping) (j : Nat)
    (h : h₁ x.s.rows (x.s.tasks.getD j default) (stepAt (x.s.tasks.getD j default) (x.s.tasks.getD j default).«at»).1
        (rowAt x.s.rows (x.s.tasks.getD j default).id (x.s.tasks.getD j default).«at»
          (stepAt (x.s.tasks.getD j default) (x.s.tasks.getD j default).«at»).1.role) =
      h₂ x.s.rows (x.s.tasks.getD j default) (stepAt (x.s.tasks.getD j default) (x.s.tasks.getD j default).«at»).1
        (rowAt x.s.rows (x.s.tasks.getD j default).id (x.s.tasks.getD j default).«at»
          (stepAt (x.s.tasks.getD j default) (x.s.tasks.getD j default).«at»).1.role)) :
    passRecordedWith h₁ x j = passRecordedWith h₂ x j := by
  unfold passRecordedWith
  generalize x.s.tasks.getD j default = T at h ⊢
  dsimp only
  rw [h]

/-- The record without the joined-head fallback. -/
def passRecordedBefore : Stepping → Nat → Task × Bool := passRecordedWith headBefore

/-- A task that implements, or a pass at a step that is no acceptance, records what it recorded before the rule. -/
theorem record_before_implements (x : Stepping) (j : Nat)
    (h : implements (x.s.tasks.getD j default) = true ∨
      ((stepAt (x.s.tasks.getD j default) (x.s.tasks.getD j default).«at»).1.phase ≠ Accepting)) :
    SettleFrame.passRecorded x j = passRecordedBefore x j := by
  rw [passRecorded_with]
  apply passRecordedWith_congr
  generalize x.s.tasks.getD j default = T at h ⊢
  rcases h with h | h
  · simp [passHead, headBefore, h]
  · simp [passHead, headBefore, namedHead, h]

/-! ## A task that waits for its join (LEGION, 2026-12-19 11:10:53Z) -/

/-- The code of the engine's refusal of a sign-off while the task waits for the join of its needs (`signOffRefusal`). -/
def signOffJoinWaiting : String := "SIGNOFF_JOIN_WAITING"

/-- The reason that refusal names. -/
def joinWaitReason : String := "the task waits for the join of its needs"

/-- What the owner's sign-off answers: its refusal, a code and its reason, where it refuses, and the stepping it
leaves. -/
structure SignOffAnswer where
  refusal : Option (String × String)
  st : Stepping

/-- The owner's sign-off of the task at index `j`, as the engine judges it (`signOffRefusal`) and the copy moves it:
while the task waits for the join of its needs, refused with that reason, changing nothing (no sign-off mark, no move);
else the move on from its acceptance (`moveOn`). -/
def signOff (x : Stepping) (j : Nat) (c : Handoff) (n : Notice) (w : StepRecord) : SignOffAnswer :=
  if (x.s.tasks.getD j default).wait == WaitJoin then
    { refusal := some (signOffJoinWaiting, joinWaitReason), st := x }
  else { refusal := none, st := moveOn x j c n w }

/-- LEGION's rule over a sign-off: a sign-off of a task that waits for the join of its needs is refused with that
reason and changes nothing; a sign-off of a task that implements nothing (`SignsOff`), its joined head known, is taken:
it is the copy's move, which moves the task with `signOffHead` as its passed head (`SignOffMovedAt`). -/
def SignOffRule (signOff : Stepping → Nat → Handoff → Notice → StepRecord → SignOffAnswer) : Prop :=
  (∀ (x : Stepping) (j : Nat) (c : Handoff) (n : Notice) (w : StepRecord),
      (x.s.tasks.getD j default).wait = WaitJoin →
      (signOff x j c n w).refusal = some (signOffJoinWaiting, joinWaitReason) ∧ (signOff x j c n w).st = x) ∧
    (∀ (x : Stepping) (j : Nat) (c : Handoff) (n : Notice) (w : StepRecord), j < x.s.tasks.length →
      (x.s.tasks.map (·.id)).Nodup → SignsOff x.s (x.s.tasks.getD j default) →
      (x.s.tasks.getD j default).joinedHead ≠ "" →
      (signOff x j c n w).refusal = none ∧ (signOff x j c n w).st = moveOn x j c n w ∧
        SignOffMovedAt passAttested moveOn x j c n w)

/-- `SignsOff`'s task stands with no wait, so it does not wait for the join of its needs: the rule's premise. -/
theorem signsOff_not_joining {s : State} {t : Task} (h : SignsOff s t) : t.wait ≠ WaitJoin := by
  rw [h.2.2.2.2.2.2]; decide

/-- A sign-off of a task that waits for the join of its needs is refused with that reason, and changes nothing. -/
theorem join_wait_refused (x : Stepping) (j : Nat) (c : Handoff) (n : Notice) (w : StepRecord)
    (h : (x.s.tasks.getD j default).wait = WaitJoin) :
    (signOff x j c n w).refusal = some (signOffJoinWaiting, joinWaitReason) ∧ (signOff x j c n w).st = x := by
  have hc : ((x.s.tasks.getD j default).wait == WaitJoin) = true := by rw [h]; rfl
  unfold signOff
  rw [if_pos hc]
  exact ⟨rfl, rfl⟩

/-- The copy's sign-off meets the rule. -/
theorem sign_off_rule : SignOffRule signOff := by
  refine ⟨fun x j c n w h => join_wait_refused x j c n w h, fun x j c n w hj hN hT hJ => ?_⟩
  have hc : ((x.s.tasks.getD j default).wait == WaitJoin) = false := by
    rw [hT.2.2.2.2.2.2]; rfl
  unfold signOff
  rw [if_neg (by rw [hc]; exact Bool.false_ne_true)]
  exact ⟨rfl, rfl, sign_off_moves x j c n w hj hN hT hJ⟩

/-- info: 'Workflow.SignOffJoined.passHead_recorded' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms passHead_recorded
/-- info: 'Workflow.SignOffJoined.passHead_signOff' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms passHead_signOff
/-- info: 'Workflow.SignOffJoined.passHead_named' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms passHead_named
/-- info: 'Workflow.SignOffJoined.passHead_implements' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms passHead_implements
/-- info: 'Workflow.SignOffJoined.passHead_other' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms passHead_other
/-- info: 'Workflow.SignOffJoined.pass_records_passHead' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms pass_records_passHead
/-- info: 'Workflow.SignOffJoined.signOff_records' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms signOff_records
/-- info: 'Workflow.SignOffJoined.sign_off_moves' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms sign_off_moves
/-- info: 'Workflow.SignOffJoined.record_before_implements' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms record_before_implements
/-- info: 'Workflow.SignOffJoined.signsOff_not_joining' depends on axioms: [propext] -/
#guard_msgs in #print axioms signsOff_not_joining
/-- info: 'Workflow.SignOffJoined.join_wait_refused' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms join_wait_refused
/-- info: 'Workflow.SignOffJoined.sign_off_rule' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms sign_off_rule

end Workflow.SignOffJoined

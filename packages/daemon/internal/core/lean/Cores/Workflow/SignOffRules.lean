import Cores.Workflow.HeadsWalk

/-!
# The owner's sign-off of a task that implements nothing (LEGION, 2026-12-19 06:55:33Z; INFRA-6532, #10082)

ClassifyB's `TestTheOwnersSignOffOfATaskThatImplementsNothingMovesIt` (origin/infra-6532/classify-signoff-head
21ff3a8e, `workflow/signoff_implements_nothing_test.go`) fails on #10082 1b239bf6 and main f7f1fd03: the owner's
sign-off of a task that implements nothing never moves it, on two lines plan validation takes for a sink with no
implementer.

- `planner acceptance:owner`, no pull request: its need's pull request merged to main before its join, so the outbox
  opens none (`daemon/outbox_task_branch.go:149`, `:219`); the planner names no commit (`api/handoff.go:351`,
  `planner.md:35`). The sign-off's head is the accepted step's commit, else an approved review's head, else the pull
  request's head (`workflow/engine_transition.go:141-149`): empty, and the fact fails "record the passed head of task b:
  no commit" (`engine_transition.go:151`, `record/attestations.go:248`).
- `acceptance:owner` alone: the fact fails "has no step before its acceptance" (`workflow/engine_acceptance.go:327-330`).

LEGION ruled at 06:55:33Z (SHARED, its own after-cutover pull request): no new plan refusal; the owner's sign-off of a
task that implements nothing writes as its passed head what the task joined, its needs' merged work at its join, else
the base head at its start, never empty; and an acceptance-only task's sign-off takes that same head instead of
refusing.

## The copy's sign-off

The copy's move of a task on from its acceptance is `moveOn` (`Step.lean`): the settle runs it once the acceptance's
row stands (`settlePass`; the loader writes the owner's sign-off as that row, completed at the sign-off's moment and
naming no commit: `corerun/workflowcore/load.go`'s `signOffRows`), and it is the counterpart of the engine's
`TriggerSignOff` transition (`engine_acceptance.go`'s `signOff`, `:320`). Its pass records the passed head
(`passAttested`, `Attest.lean`), the counterpart of the engine's head block (`engine_transition.go:136-163`, its
`lastPassed` at `:140`): at a task's last implementation step or its last step, `passHead` of the step and its row,
the passed head written only where the step is the last implementation step or the task implements nothing.

The rule is `passHead` (`Attest.lean`): at an acceptance (`Accepting`, the owner's step) of a task that implements
nothing, the head is the task's joined head (`Task.joinedHead`); every other pass reads `stepHead`, the head it read
before the rule. The copy knows what the task joined from that one field: the loader reads it from
`plan_tasks.joined_head`, which the end of the task's join writes (`workflow/task_copy.go`'s `taskJoined`, `:116`, the
head the join's row read of the task's branch, `daemon/outbox_task_branch.go:158-165`): the needs' merged work, or the
base head the branch started at where the join merged nothing in, as when every need's work is already on main. A
task with no implementer must need a task (`plan/validate_steps.go`'s `noImplementer`), so it always joins, and on a
plan that attests a join that read no head joins again (`taskJoined`, `:108-110`): the loader's contract is that the
joined head of a task that implements nothing is known at its sign-off, the hypothesis `joinedHead ≠ ""` below. The
copy has no refusal at an acceptance with no step before it: the move carries the acceptance's own row.

## Theorems

- `passHead_signOff`, `passHead_implements`, `passHead_other`: the rule, and the head of every other pass unchanged.
- `pass_records_passHead`: the heads walk's one write (`HeadsWalk.lean`, `KeepsHeads`), restated with the new head:
  the passed head a pass records is `passHead`'s, exactly where the pass records one, and every other task keeps its
  head (`KeepsHeadsBut.passAttested`).
- `signOff_records`: the sign-off's record writes the joined head as the passed and the joined head.
- `sign_off_moves` (`SignOffMoves`): a sign-off of a task that implements nothing always moves it, with a passed head
  equal to its joined head and not empty: the merge's gate holds it at its acceptance, waiting for its attestation, its
  acceptance's run ended, or lets it through and it moves on (`SettleAttest.MovesFrom`).
- `record_before_implements` (`passRecordedBefore`): for a task that implements, and at every step that is no
  acceptance, the record is the one before the rule.

## A task that waits for its join (LEGION, 2026-12-19 11:10:53Z)

ClassifyJoinWait (origin/infra-6532/classify-join-wait 949fac16, `local/classify-join-wait.md`): with the Go of this
rule (infra-6532/signoff-joined-head-go a83289d2), on a plan that does not attest, the owner's sign-off of an
acceptance-first task that still waits for the join of its needs moves it to merging with joined head "", and the merger
and the retro start on a branch that never took its needs' work. LEGION ruled: `signOffRefusal` refuses the sign-off
while the task waits for the join of its needs, with the reason "the task waits for the join of its needs", writing no
sign-off mark; the owner signs off once the join lands. `signOff` is the sign-off as the engine judges and the copy moves
it: that refusal, changing nothing, else `moveOn`. `SignOffRule` states both parts over a sign-off; `join_wait_refused`
and `sign_off_rule` prove them of `signOff`. `SignsOff`'s premise that the task stands with no wait holds the rule's
premise, not waiting for its join (`signsOff_not_joining`), so `sign_off_moves` and `passHead_signOff` stand as they
were. `Faults/SignOffBeforeJoin.lean` plants a83289d2's sign-off, which moves the waiting task with an empty joined
head, refuted, with the control after the join.

`Faults/SignOffRefused.lean` plants today's two refusals, refuted, with the control on a task that implements.
-/

namespace Workflow.SignOffRules

open Workflow HeadsWalk

/-- The owner's sign-off of the task `t` at its last step, as the copy runs it: on a plan that attests, `t` stands
running with no wait at its acceptance (`Accepting`), the last step place of its line, and implements nothing. Standing
with no wait, it does not wait for the join of its needs (`signsOff_not_joining`), the premise of LEGION's rule of
11:10:53Z: a sign-off of a task that waits for its join is refused (`signOff`, `SignOffRule`). -/
def SignsOff (s : State) (t : Task) : Prop :=
  s.attests = true ∧ isStepPlace t t.«at» = true ∧ isStepPlace t (t.«at» + 1) = false ∧
    (stepAt t t.«at»).1.phase = Accepting ∧ implements t = false ∧ t.state = TaskRunning ∧ t.wait = ""

instance (s : State) (t : Task) : Decidable (SignsOff s t) := by unfold SignsOff; infer_instance

/-! ## The rule -/

/-- The owner's sign-off of a task that implements nothing passes its joined head. -/
theorem passHead_signOff (t : Task) {step : LineStep} (row : Row) (hp : step.phase = Accepting)
    (hi : implements t = false) : passHead t step row = t.joinedHead := by
  simp [passHead, hp, hi]

/-- A task that implements passes the head its step names, as before the rule. -/
theorem passHead_implements {t : Task} (step : LineStep) (row : Row) (hi : implements t = true) :
    passHead t step row = stepHead t step row := by
  simp [passHead, hi]

/-- A step that is no acceptance passes the head it names, as before the rule. -/
theorem passHead_other (t : Task) {step : LineStep} (row : Row) (hp : step.phase ≠ Accepting) :
    passHead t step row = stepHead t step row := by
  simp [passHead, hp]

/-! ## The record of a pass -/

/-- Where a pass records a head (`passAttested`'s first part): on a plan that attests, at a step place the task does not
wait for its attestation at, its last implementation step or its last step. -/
def Records (s : State) (t : Task) : Bool :=
  s.attests && isStepPlace t t.«at» && t.wait != WaitAttestation &&
    (t.«at» == lastImplementation t || (isStepPlace t t.«at» && !isStepPlace t (t.«at» + 1)))

/-- The heads walk's one write, read with the new head: the passed head a pass records is `passHead`'s of the task's
step and its row, where it records one and the step is the task's last implementation step or the task implements
nothing; else the task keeps its head. -/
theorem pass_records_passHead (x : Stepping) (j : Nat) :
    let T := x.s.tasks.getD j default
    let step := (stepAt T T.«at»).1
    (SettleFrame.passRecorded x j).1.passedHead =
      if Records x.s T = true ∧ (T.«at» == lastImplementation T || !implements T) = true then
        passHead T step (rowAt x.s.rows T.id T.«at» step.role)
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

/-- The sign-off's record: the joined head of the task, written as its passed and its joined head. -/
theorem signOff_records (x : Stepping) (j : Nat) (hT : SignsOff x.s (x.s.tasks.getD j default)) :
    (SettleFrame.passRecorded x j).1.passedHead = (x.s.tasks.getD j default).joinedHead ∧
      (SettleFrame.passRecorded x j).1.joinedHead = (x.s.tasks.getD j default).joinedHead ∧
      (SettleFrame.passRecorded x j).2 = true := by
  obtain ⟨ha, hs, hl, hp, hi, -, hw⟩ := hT
  unfold SettleFrame.passRecorded
  generalize x.s.tasks.getD j default = T at ha hs hl hp hi hw ⊢
  dsimp only
  have hc : (x.s.attests && isStepPlace T T.«at» && T.wait != WaitAttestation &&
      (T.«at» == lastImplementation T || (isStepPlace T T.«at» && !isStepPlace T (T.«at» + 1)))) = true := by
    simp [ha, hs, hl, hw, WaitAttestation]
  rw [if_pos hc]
  have hi' : (T.«at» == lastImplementation T || !implements T) = true := by simp [hi]
  rw [if_pos hi', passHead_signOff T _ hp hi]
  exact ⟨rfl, rfl, rfl⟩

/-! ## The sign-off moves the task -/

/-- The gate of a pass that recorded `t` at index `j` (`passGate` with its wait changed) leaves `t`'s passed head at `j`:
the gate's read, the wait for attestation and the wait left behind write no passed head. -/
theorem passGate_head (x : Stepping) (j : Nat) (ls : Bool) (t : Task) (hj : j < x.s.tasks.length)
    (hN : (x.s.tasks.map (·.id)).Nodup) (hid : (x.s.tasks.getD j default).id = t.id) :
    ((SettleFrame.passGate x j ls t true).2.s.tasks.getD j default).passedHead = t.passedHead := by
  have hNa : ((putTask x.s.tasks j t).map (·.id)).Nodup := by
    rw [putTask, SettleFrame.map_id_set hid]; exact hN
  have hK : KeepsHeads { x with s.tasks := putTask x.s.tasks j t } { x with s.tasks := putTask x.s.tasks j t } :=
    KeepsHeads.refl _ hNa
  have hta : ((putTask x.s.tasks j t).getD j default).passedHead = t.passedHead := by
    rw [putTask, SettleFrame.getD_set_self hj]
  have hM := KeepsHeads.mergeAttested (ti := j) hK
  rw [SettleFrame.passGate_eq]
  generalize mergeAttested { x with s.tasks := putTask x.s.tasks j t } j = R at hM ⊢
  have hR : (R.2.s.tasks.getD j default).passedHead = t.passedHead := (KeepsHeads.head hM j).trans hta
  have hRl : j < R.2.s.tasks.length := by
    rw [hM.2.1]; show j < (putTask x.s.tasks j t).length; rw [putTask, List.length_set]; exact hj
  split
  · split
    · exact (KeepsHeads.head (KeepsHeads.waitAttestation (ti := j) hM) j).trans hta
    · split
      · show ((putTask R.2.s.tasks j _).getD j default).passedHead = _
        rw [putTask, SettleFrame.getD_set_self hRl]; exact hR
      · exact hR
  · show ((putTask x.s.tasks j _).getD j default).passedHead = _
    rw [putTask, SettleFrame.getD_set_self hj]

/-- The pass of the sign-off leaves the task's joined head as its passed head. -/
theorem signOff_pass_head (x : Stepping) (j : Nat) (hj : j < x.s.tasks.length) (hN : (x.s.tasks.map (·.id)).Nodup)
    (hT : SignsOff x.s (x.s.tasks.getD j default)) :
    ((passAttested x j).2.s.tasks.getD j default).passedHead = (x.s.tasks.getD j default).joinedHead := by
  obtain ⟨h1, -, h3⟩ := signOff_records x j hT
  rw [SettleFrame.passAttested_eq, SettleFrame.recordThen_eq, h3,
    passGate_head x j _ _ hj hN (SettleFrame.passRecorded_id x j).symm, h1]

/-- What the owner's sign-off of the task at index `j` of `x` does, by the pass `pass` and the move `move`: the pass
leaves as the task's passed head its joined head, which is not empty; then the merge's gate holds the task at its
acceptance, waiting for its attestation, the move ending its acceptance's run (`end_step`), or lets it through, and the
task moves on from the stepping the pass left (`SettleAttest.MovesFrom`: done, or passed where the plan attests and its
line holds no merge, past its last place; else its next place entered). -/
def SignOffMovedAt (pass : Stepping → Nat → Bool × Stepping)
    (move : Stepping → Nat → Handoff → Notice → StepRecord → Stepping) (x : Stepping) (j : Nat) (c : Handoff)
    (n : Notice) (w : StepRecord) : Prop :=
  ((pass x j).2.s.tasks.getD j default).passedHead = (x.s.tasks.getD j default).joinedHead ∧
    ((pass x j).2.s.tasks.getD j default).passedHead ≠ "" ∧
    ((pass x j).1 = true ∧ ((pass x j).2.s.tasks.getD j default).wait = WaitAttestation ∧
        move x j c n w = (emit (pass x j).2 { (default : Effect) with kind := EffectEndStep, step := workedEnd w }).2 ∨
      (pass x j).1 = false ∧
        SettleAttest.MovesFrom (pass x j).2.s (pass x j).2 j c n w (move x j c n w).s (move x j c n w).effects)

/-- LEGION's rule of 2026-12-19 06:55:33Z over a pass and a move: every owner's sign-off of a task that implements
nothing, its joined head known (the loader's contract), moves it with that head as its passed head. -/
def SignOffMoves (pass : Stepping → Nat → Bool × Stepping)
    (move : Stepping → Nat → Handoff → Notice → StepRecord → Stepping) : Prop :=
  ∀ (x : Stepping) (j : Nat) (c : Handoff) (n : Notice) (w : StepRecord), j < x.s.tasks.length →
    (x.s.tasks.map (·.id)).Nodup → SignsOff x.s (x.s.tasks.getD j default) →
    (x.s.tasks.getD j default).joinedHead ≠ "" → SignOffMovedAt pass move x j c n w

/-- The copy meets the rule: a sign-off of a task that implements nothing always moves it, with a passed head equal to
its joined head, never empty. -/
theorem sign_off_moves : SignOffMoves passAttested moveOn := by
  intro x j c n w hj hN hT hJ
  have hH := signOff_pass_head x j hj hN hT
  refine ⟨hH, hH ▸ hJ, ?_⟩
  cases hb : (passAttested x j).1
  · exact Or.inr ⟨rfl, SettleAttest.moveOn_moves x j c n w rfl hj hN hb⟩
  · refine Or.inl ⟨rfl, passAttested_held_wait hj hb, ?_⟩
    have hw : ((x.s.tasks.getD j default).wait == WaitAttestation) = false := by
      rw [hT.2.2.2.2.2.2]; decide
    rw [moveOn_held hb, hw]
    rfl

/-! ## A task that implements keeps the record before the rule -/

/-- `passAttested`'s record before the rule: the head every pass names, `stepHead`; a new passed head drops the
loader's ancestry fact, as `passAttested` does (WF-OM1, ProgressProof's `control_flag_outlives_head`). -/
def passRecordedBefore (st : Stepping) (ti : Nat) : Task × Bool := Id.run do
  let mut t := st.s.tasks.getD ti default
  let lastStep := isStepPlace t t.«at» && !isStepPlace t (t.«at» + 1)
  let implemented := t.«at» == lastImplementation t
  let mut changed := t.wait != ""
  if st.s.attests && isStepPlace t t.«at» && t.wait != WaitAttestation && (implemented || lastStep) then
    let step := (stepAt t t.«at»).1
    let row := rowAt st.s.rows t.id t.«at» step.role
    let head := stepHead t step row
    if implemented || !implements t then
      t := { t with passedHead := head, passedHeadOnMain := t.passedHeadOnMain && head == t.passedHead }
    t := { t with joinedHead := head }
    changed := true
  return (t, changed)

/-- A task that implements, or a pass at a step that is no acceptance, records what it recorded before the rule. -/
theorem record_before_implements (x : Stepping) (j : Nat)
    (h : implements (x.s.tasks.getD j default) = true ∨
      ((stepAt (x.s.tasks.getD j default) (x.s.tasks.getD j default).«at»).1.phase ≠ Accepting)) :
    SettleFrame.passRecorded x j = passRecordedBefore x j := by
  unfold SettleFrame.passRecorded passRecordedBefore
  generalize x.s.tasks.getD j default = T at h ⊢
  have hh : passHead T (stepAt T T.«at»).1 (rowAt x.s.rows T.id T.«at» (stepAt T T.«at»).1.role) =
      stepHead T (stepAt T T.«at»).1 (rowAt x.s.rows T.id T.«at» (stepAt T T.«at»).1.role) := by
    rcases h with h | h
    · exact passHead_implements _ _ h
    · exact passHead_other T _ h
  dsimp only
  rw [hh]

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
it is the copy's move, which moves the task with that head as its passed head (`SignOffMovedAt`). -/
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

/-- info: 'Workflow.SignOffRules.passHead_signOff' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms passHead_signOff
/-- info: 'Workflow.SignOffRules.passHead_implements' depends on axioms: [propext] -/
#guard_msgs in #print axioms passHead_implements
/-- info: 'Workflow.SignOffRules.passHead_other' depends on axioms: [propext] -/
#guard_msgs in #print axioms passHead_other
/-- info: 'Workflow.SignOffRules.pass_records_passHead' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms pass_records_passHead
/-- info: 'Workflow.SignOffRules.signOff_records' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms signOff_records
/-- info: 'Workflow.SignOffRules.sign_off_moves' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms sign_off_moves
/-- info: 'Workflow.SignOffRules.record_before_implements' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms record_before_implements
/-- info: 'Workflow.SignOffRules.signsOff_not_joining' depends on axioms: [propext] -/
#guard_msgs in #print axioms signsOff_not_joining
/-- info: 'Workflow.SignOffRules.join_wait_refused' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms join_wait_refused
/-- info: 'Workflow.SignOffRules.sign_off_rule' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms sign_off_rule

end Workflow.SignOffRules

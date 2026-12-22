import Cores.Workflow.SignOffJoined

/-!
# SignOffRefused: the two refusals of the owner's sign-off of a task that implements nothing

Without LEGION's rule of 2026-12-19 06:55:33Z the engine fails the whole fact of such a sign-off on two lines plan
validation takes (ClassifyB's `TestTheOwnersSignOffOfATaskThatImplementsNothingMovesIt`), and B stays at its acceptance:

- 'no commit' (`refusesNoCommit`): where the sign-off writes the passed head of a task that implements nothing (its
  last step) and the head the pass names (`namedHead`: the accepted step's commit, an approved review's head, else the
  pull request's head) is empty, `record.Store.SetPassedHead` refuses it ("record the passed head of task b: no
  commit", `record/attestations.go`, through the head block of `workflow/engine_transition.go`). ClassifyB's line
  `planner acceptance:owner`, no pull request.
- 'no step before its acceptance' (`refusesNoStepBefore`): the accepted-step lookup fails the sign-off of a task whose
  acceptance is its first place (`workflow/engine_acceptance.go`'s `acceptedRoleOn`). ClassifyB's line
  `acceptance:owner`.

Each plant is the copy with no fallback (`passAttestedBefore`, `moveOnBefore`: `passAttestedWith` and `moveOnWith` of
the record with `namedHead`, then the copy's own gate and move) with one refusal: where it refuses, nothing changes.
`SignOffMoves` refuses each plant on its line (`refutes`, `refutes_alone`): the copy's sign-off writes `b`'s joined
head `jb` as its passed head and holds `b` at its merge's gate, waiting for its attestation (`copy_planner_line`,
`copy_acceptance_alone`); the plant leaves `b` running at its acceptance with no passed head (`plant_planner_line`,
`plant_acceptance_alone`). `control`: at a task that implements and stands past its first place, both plants are the
copy (`with_eq`), and on `implAccept` its sign-off keeps its implementation's head.
-/

namespace Workflow.Faults.SignOffRefused

open Workflow Workflow.SignOffJoined

/-! ## The copy with one part changed -/

/-- `passAttested` with `record` in place of its record, as `SettleFrame.passAttested_eq` splits it: the record, then
the copy's gate. -/
def passAttestedWith (record : Stepping → Nat → Task × Bool) (st : Stepping) (ti : Nat) : Bool × Stepping :=
  let ls := SettleFrame.lastStepOf (st.s.tasks.getD ti default)
  let (t, changed) := record st ti
  let retry := SettleFrame.passRetry st ti ls t
  if retry.1 then retry else SettleFrame.passGate st ti ls t changed

/-- `moveOn` with `pass` in place of `passAttested`: `moveOnWith passAttested` is `moveOn`, and a plant changes only
the pass. -/
def moveOnWith (pass : Stepping → Nat → Bool × Stepping) (st : Stepping) (ti : Nat) (carried : Handoff) (ended : Notice)
    (worked : StepRecord) : Stepping := Id.run do
  let worked := if worked.result == "" then { worked with result := ResultPassed } else worked
  let waited := (st.s.tasks.getD ti default).wait == WaitAttestation
  let (held, st) := pass st ti
  if held then
    if !waited then
      return (emit st { (default : Effect) with kind := EffectEndStep, step := worked }).2
    return st
  let mut st := st
  let mut t := st.s.tasks.getD ti default
  st := mootOwed st (fun o => o.task == t.id && o.place == t.«at») Core.NoLongerWanted
  if t.«at» + 1 > Int64.ofNat t.line.length then
    t := { t with state := doneState st.s t }
    st := forgetRunningAgent st t.id
    st := { st with s.tasks := putTask st.s.tasks ti t }
    st := tellEnded st ended
  else
    t := { t with «at» := t.«at» + 1 }
    st := { st with s.tasks := putTask st.s.tasks ti t }
    st := enter st t false carried "" ended
  st := (emit st { (default : Effect) with kind := EffectEndStep, step := worked }).2
  return st

/-- Where `record` is the copy's record at `x` and `j`, the copy with it is the copy there: its pass and its move. -/
theorem with_eq {record : Stepping → Nat → Task × Bool} (x : Stepping) (j : Nat)
    (h : record x j = SettleFrame.passRecorded x j) :
    passAttestedWith record x j = passAttested x j ∧
      ∀ c n w, moveOnWith (passAttestedWith record) x j c n w = moveOn x j c n w := by
  have hp : passAttestedWith record x j = passAttested x j := by
    rw [SettleFrame.passAttested_eq, SettleFrame.recordThen_eq, ← h]
    rfl
  refine ⟨hp, fun c n w => ?_⟩
  unfold moveOnWith moveOn
  rw [hp]

/-! ## The copy before the rule -/

/-- `passAttested` with no fallback: the record with `namedHead`, then the copy's gate. -/
def passAttestedBefore : Stepping → Nat → Bool × Stepping := passAttestedWith (passRecordedWith namedHead)

/-- `moveOn` before the rule: the copy's move with `passAttestedBefore`. -/
def moveOnBefore : Stepping → Nat → Handoff → Notice → StepRecord → Stepping := moveOnWith passAttestedBefore

/-! ## The plants -/

/-- 'no commit': at an acceptance whose pass writes the passed head of a task that implements nothing, the head the
pass names (`namedHead`: the accepted step's commit or approved head, else the pull request's) is empty. -/
def refusesNoCommit (s : State) (t : Task) : Bool :=
  let step := (stepAt t t.«at»).1
  step.phase == Accepting && Records s t && !implements t &&
    namedHead s.rows t step (rowAt s.rows t.id t.«at» step.role) == ""

/-- 'no step before its acceptance': the acceptance is the task's first place. -/
def refusesNoStepBefore (t : Task) : Bool :=
  (stepAt t t.«at»).1.phase == Accepting && t.«at» ≤ 1

def passNoCommit (x : Stepping) (j : Nat) : Bool × Stepping :=
  if refusesNoCommit x.s (x.s.tasks.getD j default) then (false, x) else passAttestedBefore x j

def moveNoCommit (x : Stepping) (j : Nat) (c : Handoff) (n : Notice) (w : StepRecord) : Stepping :=
  if refusesNoCommit x.s (x.s.tasks.getD j default) then x else moveOnBefore x j c n w

def passNoStepBefore (x : Stepping) (j : Nat) : Bool × Stepping :=
  if refusesNoStepBefore (x.s.tasks.getD j default) then (false, x) else passAttestedBefore x j

def moveNoStepBefore (x : Stepping) (j : Nat) (c : Handoff) (n : Notice) (w : StepRecord) : Stepping :=
  if refusesNoStepBefore (x.s.tasks.getD j default) then x else moveOnBefore x j c n w

/-! ## The witnesses: ClassifyB's two lines -/

def implStep : LineStep :=
  { (default : LineStep) with phase := Implementing, role := Implementer, claim := "i", implements := true }
def plannerStep : LineStep := { (default : LineStep) with phase := Planning, role := Planner, claim := "p" }
def acceptStep : LineStep :=
  { (default : LineStep) with phase := Accepting, role := Architect, claim := "L-1/architect", type := "acceptance",
                              owner := true }
def mergeStep : LineStep := { (default : LineStep) with phase := Merging, role := Merger, claim := "m" }

/-- `a`, the input, done at `ha`. -/
def taskA : Task :=
  { (default : Task) with id := "a", line := [implStep], «at» := 1, state := TaskDone, passedHead := "ha",
                          joinedHead := "ha", joinedInputs := [{ key := "head:a", head := "ha" }] }

/-- `b` needs `a` and implements nothing, on `line`, running at `place`, its acceptance, with no wait; its join
recorded `jb`; it has no pull request. -/
def taskB (line : List LineStep) (place : Int64) : Task :=
  { (default : Task) with id := "b", line, «at» := place, state := TaskRunning, needs := ["a"], joinedHead := "jb",
                          joinedInputs := [{ key := "a", head := "ha" }] }

/-- ClassifyB's lines at the sign-off: the planner's row names no commit, and the sign-off's row (`signOffRows`)
names none. -/
def atSignOff (line : List LineStep) (place : Int64) (rows : List Row) : Stepping :=
  { s := { (default : State) with
      issue := "L-208", generation := 1, owner := "L-1/architect", attests := true,
      tasks := [taskA, taskB line place],
      rows := rows ++ [{ (default : Row) with task := "b", place, role := Architect, completed := 300 }] },
    effects := [], «at» := 300 }

/-- `planner acceptance:owner`: `b` at its acceptance, place 2, its planner's row completed with no commit. -/
def plannerLine : Stepping :=
  atSignOff [plannerStep, acceptStep, mergeStep] 2
    [{ (default : Row) with task := "b", place := 1, role := Planner, completed := 200, record := "b-plan" }]

/-- `acceptance:owner` alone: `b` at its acceptance, place 1. -/
def acceptanceAlone : Stepping := atSignOff [acceptStep, mergeStep] 1 []

theorem planner_signs_off : SignsOff plannerLine.s (plannerLine.s.tasks.getD 1 default) := by decide +kernel
theorem alone_signs_off : SignsOff acceptanceAlone.s (acceptanceAlone.s.tasks.getD 1 default) := by decide +kernel

/-- The copy on `planner acceptance:owner`: `b`'s passed head is its joined head `jb`, and the merge's gate holds it at
its acceptance, waiting for its attestation (its own head not read yet). -/
theorem copy_planner_line :
    ((passAttested plannerLine 1).2.s.tasks.getD 1 default).passedHead = "jb" ∧
      (passAttested plannerLine 1).1 = true ∧
      ((passAttested plannerLine 1).2.s.tasks.getD 1 default).wait = WaitAttestation := by
  refine ⟨?_, ?_, ?_⟩ <;> decide +kernel

/-- The copy on `acceptance:owner` alone: the same. -/
theorem copy_acceptance_alone :
    ((passAttested acceptanceAlone 1).2.s.tasks.getD 1 default).passedHead = "jb" ∧
      (passAttested acceptanceAlone 1).1 = true ∧
      ((passAttested acceptanceAlone 1).2.s.tasks.getD 1 default).wait = WaitAttestation := by
  refine ⟨?_, ?_, ?_⟩ <;> decide +kernel

/-- 'no commit' on `planner acceptance:owner`: nothing changes; `b` stays running at its acceptance with no passed head. -/
theorem plant_planner_line :
    passNoCommit plannerLine 1 = (false, plannerLine) ∧
      (∀ c n w, moveNoCommit plannerLine 1 c n w = plannerLine) ∧
      (plannerLine.s.tasks.getD 1 default).passedHead = "" := by
  refine ⟨?_, fun c n w => ?_, by decide +kernel⟩
  · unfold passNoCommit
    rw [if_pos (by decide +kernel)]
  · unfold moveNoCommit
    rw [if_pos (by decide +kernel)]

/-- 'no step before its acceptance' on `acceptance:owner` alone: nothing changes. -/
theorem plant_acceptance_alone :
    passNoStepBefore acceptanceAlone 1 = (false, acceptanceAlone) ∧
      (∀ c n w, moveNoStepBefore acceptanceAlone 1 c n w = acceptanceAlone) ∧
      (acceptanceAlone.s.tasks.getD 1 default).passedHead = "" := by
  refine ⟨?_, fun c n w => ?_, by decide +kernel⟩
  · unfold passNoStepBefore
    rw [if_pos (by decide +kernel)]
  · unfold moveNoStepBefore
    rw [if_pos (by decide +kernel)]

/-- The rule refuses 'no commit': on `planner acceptance:owner` it asks `jb` as `b`'s passed head, and the plant writes
none. -/
theorem refutes : ¬ SignOffMoves passNoCommit moveNoCommit := by
  intro h
  have hr := h plannerLine 1 default default default (by decide +kernel) (by decide +kernel) planner_signs_off
  have hp : (plannerLine.s.tasks.getD 1 default).pullRequestWork = false := by decide +kernel
  simp only [hp, Bool.false_eq_true, ↓reduceIte] at hr
  have h1 := (hr (by decide +kernel)).1
  rw [plant_planner_line.1] at h1
  exact absurd h1 (by decide +kernel)

/-- The rule refuses 'no step before its acceptance': on `acceptance:owner` alone it asks `jb`, and the plant writes
none. -/
theorem refutes_alone : ¬ SignOffMoves passNoStepBefore moveNoStepBefore := by
  intro h
  have hr := h acceptanceAlone 1 default default default (by decide +kernel) (by decide +kernel) alone_signs_off
  have hp : (acceptanceAlone.s.tasks.getD 1 default).pullRequestWork = false := by decide +kernel
  simp only [hp, Bool.false_eq_true, ↓reduceIte] at hr
  have h1 := (hr (by decide +kernel)).1
  rw [plant_acceptance_alone.1] at h1
  exact absurd h1 (by decide +kernel)

/-! ## The control: a task that implements -/

/-- `c` implements and needs `a`: its implementer completed at `hc`, and the owner signs it off at place 2. -/
def taskC : Task :=
  { (default : Task) with id := "c", line := [implStep, acceptStep, mergeStep], «at» := 2, state := TaskRunning,
                          needs := ["a"], passedHead := "hc", joinedHead := "hc",
                          joinedInputs := [{ key := "a", head := "ha" }] }

def implAccept : Stepping :=
  { s := { (default : State) with
      issue := "L-208", generation := 1, owner := "L-1/architect", attests := true, tasks := [taskA, taskC],
      rows := [{ (default : Row) with task := "c", place := 1, role := Implementer, completed := 200, commit := "hc" },
               { (default : Row) with task := "c", place := 2, role := Architect, completed := 300 }] },
    effects := [], «at» := 300 }

/-- **Control**: at every task that implements and stands past its first place, both plants are the copy (pass and
move); on `implAccept` the copy's sign-off of `c` keeps its implementation's head `hc` as its passed head. -/
theorem control :
    (∀ (x : Stepping) (j : Nat) (c : Handoff) (n : Notice) (w : StepRecord),
      implements (x.s.tasks.getD j default) = true → 1 < (x.s.tasks.getD j default).«at» →
      passNoCommit x j = passAttested x j ∧ moveNoCommit x j c n w = moveOn x j c n w ∧
        passNoStepBefore x j = passAttested x j ∧ moveNoStepBefore x j c n w = moveOn x j c n w) ∧
      ((passAttested implAccept 1).2.s.tasks.getD 1 default).passedHead = "hc" := by
  refine ⟨fun x j c n w hi hat => ?_, by decide +kernel⟩
  obtain ⟨hp, hm⟩ := with_eq x j (record_before_implements x j (Or.inl hi)).symm
  have h1 : refusesNoCommit x.s (x.s.tasks.getD j default) = false := by
    unfold refusesNoCommit
    dsimp only
    rw [hi]
    simp only [Bool.not_true, Bool.and_false, Bool.false_and]
  have h2 : refusesNoStepBefore (x.s.tasks.getD j default) = false := by
    have hd : decide ((x.s.tasks.getD j default).«at» ≤ 1) = false :=
      decide_eq_false (fun hle => Int64.lt_irrefl (Int64.lt_of_lt_of_le hat hle))
    unfold refusesNoStepBefore
    rw [hd, Bool.and_false]
  unfold passNoCommit moveNoCommit passNoStepBefore moveNoStepBefore
  rw [h1, h2]
  simp only [Bool.false_eq_true, ↓reduceIte]
  exact ⟨hp, hm c n w, hp, hm c n w⟩

/-- info: 'Workflow.Faults.SignOffRefused.copy_planner_line' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms copy_planner_line
/-- info: 'Workflow.Faults.SignOffRefused.copy_acceptance_alone' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms copy_acceptance_alone
/-- info: 'Workflow.Faults.SignOffRefused.plant_planner_line' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms plant_planner_line
/-- info: 'Workflow.Faults.SignOffRefused.plant_acceptance_alone' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms plant_acceptance_alone
/-- info: 'Workflow.Faults.SignOffRefused.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes
/-- info: 'Workflow.Faults.SignOffRefused.refutes_alone' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes_alone
/-- info: 'Workflow.Faults.SignOffRefused.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control

end Workflow.Faults.SignOffRefused

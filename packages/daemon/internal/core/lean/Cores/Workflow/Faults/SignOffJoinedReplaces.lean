import Cores.Workflow.Faults.SignOffRefused

/-!
# SignOffJoinedReplaces: the joined head replacing the head the sign-off names

S4OnMain's case (INFRA-6532 S4): `b` implements nothing, needs `a`, and walks `reviewer acceptance:owner` then its
merge, on a plan that attests. Its join recorded `h1`, and its own pull request opened at `h1`. The engine merged the
base forward into that pull request, now at `h2`, which writes no joined head; the reviewer approved `h2` (the review
moves only on a decision at the pull request's head), and the owner signs `b` off. A sign-off whose head is the joined
head at every acceptance of a task that implements nothing (`passHeadJoined`) passes `h1`, which the reviewer never
approved and which is not what merges. LEGION ruled at 2026-12-20 04:37:26Z that the joined head is the last fallback:
the approved head (or the accepted step's commit), else the pull request's head, else the joined head (`passHead`).
The plant keeps the copy's first clause, the commit an acceptance's row records (the head the owner's sign-off named,
`signedOffRow`), so it differs from the copy only where the joined head replaces a head the pass names.

- `passAttestedJoined`, `moveOnJoined`: the plant, the copy with `passHeadJoined` in place of `passHead`.
- `forward`: `b` at its acceptance on that line, the sign-off's row naming no commit.
- `copy_forward`: the copy's sign-off of `b` passes `h2`. `plant_forward`: the plant's passes `h1`.
- `copy_approved_over_pull`: with the pull request moved on to `h3` after the approval, the copy still passes the
  approved head `h2`: the head comes from the accepted review's row, not from the pull request.
- `refutes`: `SignOffMoves` refuses the plant: it asks `h2`, the approved head, as `b`'s passed head.
- `control`: wherever the pass names no head, or the task implements, or the step is no acceptance, the plant is the
  copy (pass and move); on ClassifyB's planner line with no pull request (`plannerLine`), both pass the joined head
  `jb`.
-/

namespace Workflow.Faults.SignOffJoinedReplaces

open Workflow Workflow.SignOffJoined Workflow.Faults.SignOffRefused

/-! ## The plant -/

/-- The plant's head: at an acceptance whose row records a commit, that commit, as the copy's; else, at every
acceptance of a task that implements nothing, its joined head, whatever the pass names. -/
def passHeadJoined (rows : List Row) (t : Task) (step : LineStep) (row : Row) : String :=
  if step.phase == Accepting && row.commit != "" then row.commit
  else if step.phase == Accepting && !implements t then t.joinedHead else namedHead rows t step row

/-- `passAttested`'s record with the plant's head. -/
def passRecordedJoined (st : Stepping) (ti : Nat) : Task × Bool := Id.run do
  let mut t := st.s.tasks.getD ti default
  let lastStep := isStepPlace t t.«at» && !isStepPlace t (t.«at» + 1)
  let implemented := t.«at» == lastImplementation t
  let mut changed := t.wait != ""
  if st.s.attests && isStepPlace t t.«at» && t.wait != WaitAttestation && (implemented || lastStep) then
    let step := (stepAt t t.«at»).1
    let row := rowAt st.s.rows t.id t.«at» step.role
    let head := passHeadJoined st.s.rows t step row
    if implemented || !implements t then
      t := { t with passedHead := head, passedHeadOnMain := t.passedHeadOnMain && head == t.passedHead }
    t := { t with joinedHead := head }
    changed := true
  return (t, changed)

/-- `passAttested` with the plant's record, then the copy's gate. -/
def passAttestedJoined (st : Stepping) (ti : Nat) : Bool × Stepping :=
  SettleFrame.passGate st ti (SettleFrame.lastStepOf (st.s.tasks.getD ti default)) (passRecordedJoined st ti).1
    (passRecordedJoined st ti).2

/-- `moveOn` with `passAttestedJoined`. -/
def moveOnJoined (st : Stepping) (ti : Nat) (carried : Handoff) (ended : Notice) (worked : StepRecord) : Stepping :=
    Id.run do
  let worked := if worked.result == "" then { worked with result := ResultPassed } else worked
  let waited := (st.s.tasks.getD ti default).wait == WaitAttestation
  let (held, st) := passAttestedJoined st ti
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

/-! ## The witness: S4OnMain's merge-forward line -/

def reviewStep : LineStep := { (default : LineStep) with phase := Reviewing, role := Reviewer, claim := "r" }

/-- `b` needs `a` and implements nothing, on `reviewer acceptance:owner` then its merge, running at its acceptance with
no wait; its join recorded `h1`, and its own pull request stands at `h2`, the base merged forward into it. -/
def taskB : Task :=
  { (default : Task) with id := "b", line := [reviewStep, acceptStep, mergeStep], «at» := 2, state := TaskRunning,
                          needs := ["a"], joinedHead := "h1", joinedInputs := [{ key := "a", head := "ha" }],
                          pullState := PullRequestOpen, pullHead := "h2" }

/-- `b` at the sign-off: its reviewer's row completed and approved at `h2`, and the sign-off's row (`signOffRows`)
naming no commit. -/
def forward : Stepping :=
  { s := { (default : State) with
      issue := "L-208", generation := 1, owner := "L-1/architect", attests := true, tasks := [taskA, taskB],
      rows := [{ (default : Row) with
                 task := "b", place := 1, role := Reviewer, completed := 200, record := "b-review", commit := "h1",
                 decision := { (default : ReviewDecision) with state := DecisionApproved, head := "h2" } },
               { (default : Row) with task := "b", place := 2, role := Architect, completed := 300 }] },
    effects := [], «at» := 300 }

theorem forward_signs_off : SignsOff forward.s (forward.s.tasks.getD 1 default) := by decide +kernel

/-- The copy passes `h2`, the head the accepted review approved. -/
theorem copy_forward : ((passAttested forward 1).2.s.tasks.getD 1 default).passedHead = "h2" := by
  decide +kernel

/-- The plant passes the joined head `h1`. -/
theorem plant_forward : ((passAttestedJoined forward 1).2.s.tasks.getD 1 default).passedHead = "h1" := by
  decide +kernel

/-- `forward` with `b`'s pull request moved on to `h3` after the approval of `h2`. -/
def forwardMoved : Stepping :=
  { forward with s.tasks := [taskA, { taskB with pullHead := "h3" }] }

/-- The copy passes the approved head `h2`, not the pull request's `h3`, as the engine's sign-off reads the accepted
review's approval first. -/
theorem copy_approved_over_pull : ((passAttested forwardMoved 1).2.s.tasks.getD 1 default).passedHead = "h2" := by
  decide +kernel

/-- The rule refuses the plant: on S4OnMain's line it asks `h2` as `b`'s passed head, and the plant passes `h1`. -/
theorem refutes : ¬ SignOffMoves passAttestedJoined moveOnJoined := by
  intro h
  have h1 := (h forward 1 default default default (by decide +kernel) (by decide +kernel) forward_signs_off
    (by decide +kernel)).1
  rw [plant_forward] at h1
  exact absurd h1 (by decide +kernel)

/-! ## The control: the pass names no head -/

/-- Where the pass names no head, or the task implements, or the step is no acceptance, the plant's head is the copy's. -/
theorem passHeadJoined_eq (rows : List Row) (t : Task) (step : LineStep) (row : Row)
    (h : namedHead rows t step row = "" ∨ implements t = true ∨ step.phase ≠ Accepting) :
    passHeadJoined rows t step row = passHead rows t step row := by
  rcases h with h | h | h
  · simp [passHeadJoined, passHead, h]
  · simp [passHeadJoined, passHead, h]
  · simp [passHeadJoined, passHead, h]

/-- **Control**: where the pass of the task names no head, or the task implements, or its step is no acceptance, the
plant is the copy (pass and move); on ClassifyB's planner line with no pull request both pass the joined head `jb`. -/
theorem control :
    (∀ (x : Stepping) (j : Nat) (c : Handoff) (n : Notice) (w : StepRecord),
      (let T := x.s.tasks.getD j default
       let step := (stepAt T T.«at»).1
       namedHead x.s.rows T step (rowAt x.s.rows T.id T.«at» step.role) = "" ∨ implements T = true ∨
         step.phase ≠ Accepting) →
      passAttestedJoined x j = passAttested x j ∧ moveOnJoined x j c n w = moveOn x j c n w) ∧
      ((passAttestedJoined plannerLine 1).2.s.tasks.getD 1 default).passedHead = "jb" ∧
      ((passAttested plannerLine 1).2.s.tasks.getD 1 default).passedHead = "jb" := by
  refine ⟨fun x j c n w h => ?_, by decide +kernel, by decide +kernel⟩
  have hr : passRecordedJoined x j = SettleFrame.passRecorded x j := by
    unfold passRecordedJoined SettleFrame.passRecorded
    generalize x.s.tasks.getD j default = T at h ⊢
    dsimp only at h ⊢
    rw [passHeadJoined_eq _ _ _ _ h]
  have hp : passAttestedJoined x j = passAttested x j := by
    rw [SettleFrame.passAttested_eq, SettleFrame.recordThen_eq]
    unfold passAttestedJoined
    rw [hr]
  refine ⟨hp, ?_⟩
  unfold moveOnJoined moveOn
  rw [hp]

/-- info: 'Workflow.Faults.SignOffJoinedReplaces.copy_forward' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms copy_forward
/-- info: 'Workflow.Faults.SignOffJoinedReplaces.plant_forward' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms plant_forward
/-- info: 'Workflow.Faults.SignOffJoinedReplaces.copy_approved_over_pull' depends on axioms: [propext,
 Classical.choice,
 Quot.sound] -/
#guard_msgs in #print axioms copy_approved_over_pull
/-- info: 'Workflow.Faults.SignOffJoinedReplaces.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes
/-- info: 'Workflow.Faults.SignOffJoinedReplaces.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control

end Workflow.Faults.SignOffJoinedReplaces

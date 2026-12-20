import Cores.Workflow.Main9982Rules

/-!
# MovedStartsUnready: a moved-pull return starts before the task's join is ready

LEGION's ruling of 2026-12-20 01:54:16Z: a task whose own pull request moved after its pass is returned (it implements)
or rejoined (it implements nothing), and its next start waits for its join to be ready, as #9982 requires of any read:
no work starts on an input that has not passed. The plant is the copy's last pass before that ruling (`oldReturnLacking`):
it returns every task in `returnsLacking` through `returnInput`, whose entry owes the task's start at once, whatever its
join. On `unreadyCase` (`n` implements and runs again; `a` implements, needs `n`, passed at `h1` with its read standing,
and its own pull request moved to `h2`) the plant owes `a`'s implementer a start while `n` runs.

`refutes` reads `MovedWaitsForJoin` (`Main9982Rules.moved_waits_for_join`). `control`: on `unreadyCase` the copy leaves
`a` running and waiting for its join with nothing owed, and the plant owes `a` a start; on `readyCase` (the same `a`
with no input) the copy owes `a`'s implementer its start at once, as before the ruling.
-/

namespace Workflow.Faults.MovedStartsUnready

open Workflow Workflow.Main9982Rules Workflow.UnreadRules Workflow.Rows

/-- The copy's last pass before LEGION's ruling of 2026-12-20 01:54:16Z: every return through `returnInput`. -/
def oldReturnLacking (st : Stepping) : Stepping := Id.run do
  if !st.s.attests || st.s.lingers then
    return st
  let s0 := st.s
  let mut st := st
  for t in s0.tasks do
    let u := st.s.tasks.getD (taskIndex st.s.tasks t.id).1 default
    if returnsLacking s0 t && lastImplementation u != 0 then
      st := returnInput st t.id (lastImplementation u) (lackingWhy s0 t u) default
    else if rejoinsUnread s0 t then
      st := rejoinAttester st (taskIndex st.s.tasks t.id).1
  return st

def implStep : LineStep :=
  { (default : LineStep) with phase := Implementing, role := Implementer, claim := "i", implements := true }

/-- `a` implements, passed at `h1`, the read of its own head stands, and its own pull request is open at `h2`. -/
def aTask : Task :=
  { (default : Task) with
    id := "a", line := [implStep], «at» := 1, state := TaskPassed, passedHead := "h1", joinedHead := "h1",
    joinedInputs := [{ key := "head:a", head := "h1" }], readComparedKnown := true, pullState := PullRequestOpen,
    pullHead := "h2" }

def aRun : Run :=
  { (default : Run) with
    task := "a", place := 1, role := Implementer, claim := "i", entry := 1, given := true, phase := Implementing }

/-- The control's state: `a` alone, its join ready. -/
def readyCase : Stepping :=
  { s := { (default : State) with attests := true, runningAgentsKnown := true, tasks := [aTask], runs := [aRun] },
    effects := [], «at» := 300 }

/-- `n` implements and runs again. -/
def nTask : Task :=
  { (default : Task) with
    id := "n", line := [implStep], «at» := 1, state := TaskRunning, pass := 1, passedHead := "hn", joinedHead := "hn" }

/-- The Go table's `pullHeadMovedUnready`: `a` also needs `n`, which runs, so `a`'s join is not ready. -/
def unreadyCase : Stepping :=
  { s := { readyCase.s with
      tasks := [nTask, { aTask with
        needs := ["n"], joinedInputs := [{ key := "head:a", head := "h1" }, { key := "n", head := "hn" }] }],
      runs := [aRun, { (default : Run) with
        task := "n", place := 1, role := Implementer, claim := "i-n", entry := 2, given := true,
        phase := Implementing }] },
    effects := [], «at» := 300 }

theorem unreadyCase_contract : Contract unreadyCase.s := by
  unfold Contract ImplementsAtSteps
  decide +kernel

theorem control :
    (readInputs unreadyCase.s (unreadyCase.s.tasks.getD 1 default)).2 = false ∧
    movedCase unreadyCase.s (unreadyCase.s.tasks.getD 1 default) = true ∧
    lastImplementation (unreadyCase.s.tasks.getD 1 default) ≠ 0 ∧
    ((returnLacking unreadyCase).s.tasks.getD 1 default).state = TaskRunning ∧
    ((returnLacking unreadyCase).s.tasks.getD 1 default).wait = WaitJoin ∧
    (returnLacking unreadyCase).s.owed.all (fun o => o.task != "a") = true ∧
    (oldReturnLacking unreadyCase).s.owed.any (fun o => o.task == "a") = true ∧
    (readInputs readyCase.s (readyCase.s.tasks.getD 0 default)).2 = true ∧
    (returnLacking readyCase).s.owed.any (fun o => o.task == "a" && o.role == Implementer) = true := by
  decide +kernel

/-- `moved_waits_for_join` refuses the plant. -/
theorem refutes : ¬ MovedWaitsForJoin oldReturnLacking := by
  intro h
  obtain ⟨hr, hm, hl, -, -, -, hp, -, -⟩ := control
  have hno := (h unreadyCase unreadyCase_contract (by decide +kernel) 1 (by decide) hr (Or.inl ⟨hm, hl⟩)).2.2.1
  have hid : (unreadyCase.s.tasks.getD 1 default).id = "a" := by decide +kernel
  obtain ⟨o, ho, hoa⟩ := List.any_eq_true.mp hp
  exact hno o ho (by rw [hid]; exact beq_iff_eq.mp hoa)

/-- info: 'Workflow.Faults.MovedStartsUnready.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control
/-- info: 'Workflow.Faults.MovedStartsUnready.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes

end Workflow.Faults.MovedStartsUnready

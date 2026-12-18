import Cores.Workflow.StartRules

/-!
# OwingStart: a core start that enters the task's first place owes an entry the engine never raises

LEGION's rule of 2026-12-18, agreed with the coordinator (INFRA-3570, p-several-merges): the engine cannot start a task
with needs before its join. `moveTask` (`workflow/line.go:531-545`), on a start from waiting with `joinsNeeds`
(`line.go:616`), calls `WaitForJoin`, and `Engine.start` waits for the join (`effects_starts.go:138`) and raises no
entry. LEGION's Go lane measured it: `TestACoreMovePastATasksLastStepStartsTheTasksItMadeReady` failed with "the core
owes entry 2, and the engine's start left that place's run at entry 0". So a core start owes no entry. It asks the
task's join (`StartRules.AsksJoin`, proved of the copy as `StartRules.start_asks_join`), and the join's end starts the
step, as for every join.

`oldStartOne` is the start as the copy had it before the rule: the `start_task`, then the entry of the task's first
place (`enter`), which owes the step. The plant is that start alone.

- `copy_asks_join`: in `caseB`, where `d` needs `a`, which is done, the copy's start of `d` meets `AsksJoin`.
- `owes`: the plant's start of `d` in the same case emits an `owe_task` of `d` and leaves `d` waiting for nothing.
- `refutes`: the plant fails the statement `StartsAskJoin` that the copy meets (`holds`).
- `control`: in `idleB`, where `a` is not done, so `d` may not start, the plant and the copy leave the same stepping.
  The plant differs from the copy only in how a start that fires goes.
-/

namespace Workflow.Faults.OwingStart

open Workflow Workflow.StartRules

/-- The copy's start before LEGION's rule of 2026-12-18: the `start_task`, then the entry of the task's first place. -/
def oldStartOne (s0 : State) (st : Stepping) (t : Task) : Stepping :=
  if !startsReady s0 t || !(taskIndex st.s.tasks t.id).2 then st
  else
    let ti := (taskIndex st.s.tasks t.id).1
    let u := { st.s.tasks.getD ti default with «at» := 1 }
    let st := (emit st (startEffect s0 t)).2
    enter { st with s.tasks := putTask st.s.tasks ti u } u false default "" default

/-- The statement: every start of a task that may start and whose id is found owes no entry and asks the task's
join. -/
def StartsAskJoin (start : State → Stepping → Task → Stepping) : Prop :=
  ∀ (s0 : State) (b : Stepping) (t : Task), startsReady s0 t = true → (taskIndex b.s.tasks t.id).2 = true →
    AsksJoin start s0 b t

theorem holds : StartsAskJoin startOne := start_asks_join

def implStep : LineStep :=
  { (default : LineStep) with phase := Implementing, role := Implementer, claim := "ia", implements := true }

def reviewStep : LineStep := { (default : LineStep) with phase := Reviewing, role := Reviewer, claim := "v" }

/-- `a` in `aState`; `d` needs `a`, reviews, and waits before its first step. -/
def caseState (aState : String) : State :=
  { (default : State) with
    issue := "L-14", generation := 3
    tasks := [
      { (default : Task) with id := "a", «at» := 1, state := aState, line := [implStep] },
      { (default : Task) with id := "d", state := TaskRunning, needs := ["a"], line := [reviewStep] }]
    lastEffect := 10 }

def caseB : Stepping := { s := caseState TaskDone, effects := [], «at» := 100 }

def idleB : Stepping := { s := caseState TaskRunning, effects := [], «at» := 100 }

def dTask : Task := (caseState TaskDone).tasks.getD 1 default

def dIdle : Task := (caseState TaskRunning).tasks.getD 1 default

theorem copy_asks_join : AsksJoin startOne caseB.s caseB dTask :=
  start_asks_join _ _ _ (by decide +kernel) (by decide +kernel)

/-- `caseB` with a stale owed start of `d` at place 1, which no state the daemon writes holds but the comparison's
generator may. -/
def staleB : Stepping :=
  { s := { caseState TaskDone with
      owed := [{ (default : Owed) with effect := 5, claim := "v", task := "d", place := 1, role := Reviewer }] }
    effects := [], «at» := 100 }

/-- The copy's start withdraws that owed start: `start_task`, its moot (superseded), then the join, in that order, and
nothing stays owed. -/
theorem copy_withdraws_stale :
    (startOne staleB.s staleB dTask).effects.map (·.kind) = [EffectStartTask, EffectMoot, EffectJoin] ∧
      ((startOne staleB.s staleB dTask).effects.getD 1 default).moot.by_ = Core.EntrySuperseded ∧
      (startOne staleB.s staleB dTask).s.owed = [] := by
  decide +kernel

theorem owes :
    ((oldStartOne caseB.s caseB dTask).effects.any fun f => f.kind == EffectOweTask && f.owe.task == "d") = true ∧
      ((oldStartOne caseB.s caseB dTask).s.tasks.getD 1 default).wait = "" := by
  decide +kernel

theorem refutes : ¬ StartsAskJoin oldStartOne := by
  intro h
  obtain ⟨-, -, l, hl, -, -, hall⟩ := h caseB.s caseB dTask (by decide +kernel) (by decide +kernel)
  have hl' : (oldStartOne caseB.s caseB dTask).effects = l := by rw [hl]; rfl
  obtain ⟨f, hf, hk⟩ : ∃ f ∈ (oldStartOne caseB.s caseB dTask).effects, f.kind = EffectOweTask := by
    obtain ⟨f, hf, hk⟩ := List.any_eq_true.mp owes.1
    simp only [Bool.and_eq_true, beq_iff_eq] at hk
    exact ⟨f, hf, hk.1⟩
  rw [hl'] at hf
  rcases hall f hf with h1 | h1 | h1 <;> rw [hk] at h1 <;> exact absurd h1 (by decide)

theorem control :
    (oldStartOne idleB.s idleB dIdle).s = (startOne idleB.s idleB dIdle).s ∧
      (oldStartOne idleB.s idleB dIdle).effects = (startOne idleB.s idleB dIdle).effects := by
  decide +kernel

/-- `caseB` with `d` a task that ran before: back before its first step with Pass 1 (a restart). -/
def restartB : Stepping :=
  { s := { caseState TaskDone with
      tasks := (caseState TaskDone).tasks.map fun t => if t.id == "d" then { t with pass := 1 } else t }
    effects := [], «at» := 100 }

def dRestart : Task := restartB.s.tasks.getD 1 default

/-- A restart asks its join moved back and keeps its Pass; a first start asks its join not moved back (LEGION's rule of
2026-12-18 on the restart). -/
theorem restart_moves_back :
    ((startOne restartB.s restartB dRestart).effects.any fun f =>
        f.kind == EffectJoin && f.join.task == "d" && f.join.movedBack) = true ∧
      ((startOne restartB.s restartB dRestart).s.tasks.getD 1 default).pass = 1 ∧
      ((startOne caseB.s caseB dTask).effects.any fun f => f.kind == EffectJoin && f.join.movedBack) = false := by
  decide +kernel

/-- info: 'Workflow.Faults.OwingStart.holds' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms holds
/-- info: 'Workflow.Faults.OwingStart.copy_asks_join' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms copy_asks_join
/-- info: 'Workflow.Faults.OwingStart.copy_withdraws_stale' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms copy_withdraws_stale
/-- info: 'Workflow.Faults.OwingStart.owes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms owes
/-- info: 'Workflow.Faults.OwingStart.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes
/-- info: 'Workflow.Faults.OwingStart.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control
/-- info: 'Workflow.Faults.OwingStart.restart_moves_back' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms restart_moves_back

end Workflow.Faults.OwingStart

import Cores.Workflow.ProgressCloseWhole
import Cores.Workflow.ProgressStalls

/-!
# The engine's acts inside the close change the release of the agents (INFRA-6532)

A control for the close's shape (`closeFact stepFn s at mid post`, `Fact.lean`), in the order #10082's engine runs it:
the engine's acts `mid` at the end of the `Settle`'s apply decide which held starts the `AgentAvailable` gives, and a
ready task's start, which `mid` only hands off, is given to the core after it (`post`).

`s0` is `C5Witness.freed` with its task `b` replaced by `u`, and the record's running steps known and empty. Task `a`
(index 0) holds its implementer start (episode 1) for agent `x`. Task `u` (index 1) has not started: place 0, running,
waiting for nothing, with no needs. Its one step, an implementer's step under claim `j`, runs as the same agent `x`.

* With no acts (`mid = post = []`), no running step holds `x`, so the release starts `a`: its wait ends and its start is
  owed (`no_acts_release`).
* With the acts Go makes (`midU`, `postU`; the close's contract holds of them, `closeU_ok`): the engine starts `u`, which
  needs no task, at its first step (`CloseAct.readyMove`, `startReady`, `workflow/tasks.go:185`) and queues its hand-off,
  and the `AgentAvailable`'s load reads the running steps, which list `u` under `x` (`CloseAct.snapshot`,
  `pods/pods.go:389-391`). Between these acts and `u`'s hand-off `u` stands idle at its step with no run and nothing
  owed (its start is owed to the fact), and holds `x` (`between_acts`), so the release keeps `a` held. Then the
  hand-off (`giveStarts`, `workflow/run_end.go:346-352`: a `SettleStart`, then `AwaitAgent`) finds `x` waited for by
  `a`'s earlier held start, so the core holds `u`'s start behind it and forgets `u`'s running step (`acts_hold`). Both
  tasks have a next move, M2: no running step holds `x`, and `u`'s earlier held start is `a`'s (`acts_progress`).
-/

namespace Workflow
namespace Progress
namespace Close
namespace ActsControl

open Workflow.C5Witness (freed)

/-- Task `u`: not started, no needs, one implementer's step under claim `j`, as planned agent `x`. -/
def uTask : Task :=
  { (default : Task) with
    id := "u", «at» := 0, state := TaskRunning,
    line := [{ (default : LineStep) with
      phase := Implementing, role := Implementer, claim := "j", implements := true, agent := "x" }] }

/-- `C5Witness.freed` with task `b` replaced by `u`, the running steps known and empty. -/
def s0 : State :=
  { freed with tasks := [freed.tasks.getD 0 default, uTask], runningAgentsKnown := true, runningAgents := [] }

/-- The state the close's `Settle` leaves. -/
def s1 : State := (step s0 (NewSettle 300)).1

/-- The record's running step of `u`, under agent `x`. -/
def occU : AgentOccupant := { task := "u", place := 1, agent := "x", claimAgent := "j", childrenHeld := false }

/-- The engine's start of `u` at its first step (`CloseAct.readyMove`). -/
def x1 : State := withTask s1 1 { s1.tasks.getD 1 default with «at» := 1 }

/-- The running steps the `AgentAvailable`'s load reads, which list `u` (`CloseAct.snapshot`). -/
def x2 : State := { x1 with runningAgents := [occU] }

/-- The engine's acts at the end of the `Settle`'s apply: `u` started, its hand-off queued, the running steps read. -/
def midU : List Act := [.write x1, .write x2]

/-- The state the `AgentAvailable` leaves. -/
def y0 : State := (step x2 (NewAgentAvailable 300 s1.generation)).1

/-- `u`'s start, as the hand-off gives it to the core (`Events.Start`, `corerun/workflowcore/events.go:156-192`). -/
def startU : Owe :=
  { (default : Owe) with claim := "j", role := Implementer, task := "u", place := 1, phase := Implementing }

/-- The `SettleStart` before `u`'s hand-off (`workflow/run_end.go:348`). -/
def settleU : Event := NewSettleStartAgain 300 "u" 1 0 ""

/-- `u`'s hand-off (`workflow/run_end.go:352`). -/
def handU : Event := NewAwaitAgent 300 startU

/-- The engine's acts after the `AgentAvailable`: `u`'s hand-off. -/
def postU : List Act := [.event settleU, .event handU]

/-- Each act of `midU` is one the close admits (`CloseAct`). -/
theorem midU_acts : CloseActs step s1 midU := by
  refine ⟨CloseAct.readyMove s1 1 (by decide +kernel) (by decide +kernel) (by decide +kernel), ?_⟩
  exact ⟨CloseAct.snapshot x1 [occU], trivial⟩

/-- Each act of `postU` is one the close admits (`CloseAct`). -/
theorem postU_acts : CloseActs step y0 postU :=
  ⟨CloseAct.settleStart y0 300 { task := "u", place := 1 }, CloseAct.handOff _ 300 startU, trivial⟩

instance (s : State) (ra : List AgentOccupant) : Decidable (SnapshotOf s ra) := by unfold SnapshotOf; infer_instance

/-- **The close meets its contract with these acts** (`CloseOK`): `u`'s start, owed to the fact from its move in `midU`,
runs through the `AgentAvailable` and is given by its hand-off in `postU`; every write leaves the loader's contract, no
hold and the running steps; each event meets its contract and mints ids above 0. -/
theorem closeU_ok : CloseOK step 300 midU postU s0 := by
  refine ⟨by decide +kernel, CloseAct.readyMove s1 1 (by decide +kernel) (by decide +kernel) (by decide +kernel),
    _, _, EngineWrite.engineMove s1 1 _ (by decide +kernel) rfl rfl
      (Or.inr ⟨by decide +kernel, by decide +kernel, by decide +kernel⟩),
    by contract_dec (fun _ => 0), by decide +kernel, by decide +kernel,
    CloseAct.snapshot x1 [occU], [], [], EngineWrite.snapshot x1 [occU] (by decide +kernel),
    by contract_dec (fun _ => 0), by decide +kernel, by decide +kernel, by decide +kernel,
    CloseAct.settleStart y0 300 { task := "u", place := 1 }, by decide +kernel, by decide +kernel,
    CloseAct.handOff _ 300 startU, by decide +kernel, by decide +kernel, by decide +kernel, trivial⟩

/-- **With no acts the release starts `a`**: its wait ends and its start is owed. -/
theorem no_acts_release :
    (s0.tasks.getD 0 default).wait = WaitAgent ∧ HeldStart s1 (s1.tasks.getD 0 default) 0 ∧
      ((closeFact step s0 300 [] []).tasks.getD 0 default).wait = "" ∧
      StartOwed (closeFact step s0 300 [] []) ((closeFact step s0 300 [] []).tasks.getD 0 default) := by
  decide +kernel

/-- **The state between `midU` and `u`'s hand-off** (the close's own state `CloseOK` names): `u` stands idle at its first
step with no run and nothing owed, its start owed to the fact, and holds the agent `a`'s held start waits for; the
`AgentAvailable` keeps `a` held. -/
theorem between_acts :
    Idle (x2.tasks.getD 1 default) ∧ ¬ OpenRunAt x2 (x2.tasks.getD 1 default) ∧
      ¬ StartOwed x2 (x2.tasks.getD 1 default) ∧ HeldStart x2 (x2.tasks.getD 0 default) 0 ∧
      OccupantHolds x2 0 occU ∧ (y0.tasks.getD 0 default).wait = WaitAgent ∧
      HeldStart y0 (y0.tasks.getD 0 default) 0 ∧ ¬ StartOwed y0 (y0.tasks.getD 0 default) := by
  decide +kernel

/-- **With the acts the release keeps `a` held**, and `u`'s hand-off holds `u`'s start behind `a`'s: both wait for
their agent on held starts of the generation, `a`'s the earlier, and no running step holds it. -/
theorem acts_hold :
    closeFact step s0 300 midU postU = (step (step y0 settleU).1 handU).1 ∧
      ((closeFact step s0 300 midU postU).tasks.map (·.id)) = ["a", "u"] ∧
      ((closeFact step s0 300 midU postU).tasks.map (·.id)).Nodup ∧
      (closeFact step s0 300 midU postU).outOfWorkflow = false ∧
      (closeFact step s0 300 midU postU).runningAgents = [] ∧
      ((closeFact step s0 300 midU postU).tasks.getD 0 default).state = TaskRunning ∧
      ((closeFact step s0 300 midU postU).tasks.getD 0 default).wait = WaitAgent ∧
      HeldStart (closeFact step s0 300 midU postU) ((closeFact step s0 300 midU postU).tasks.getD 0 default) 0 ∧
      ((closeFact step s0 300 midU postU).tasks.getD 1 default).state = TaskRunning ∧
      ((closeFact step s0 300 midU postU).tasks.getD 1 default).wait = WaitAgent ∧
      HeldStart (closeFact step s0 300 midU postU) ((closeFact step s0 300 midU postU).tasks.getD 1 default) 1 ∧
      EarlierHolds (closeFact step s0 300 midU postU) 1 0 := by
  refine ⟨rfl, ?_⟩
  decide +kernel

/-- No running step holds an agent after the acts. -/
theorem acts_unoccupied (i : Nat) (a : AgentOccupant) : ¬ OccupantHolds (closeFact step s0 300 midU postU) i a :=
  fun h => by
    have hm := h.1
    rw [acts_hold.2.2.2.2.1] at hm
    cases hm

/-- **`a`'s next move after the acts is M2**: no running step holds its agent, and no held start precedes it. -/
theorem acts_held_move (reaches : Notice → Prop) :
    NextMove reaches (closeFact step s0 300 midU postU) ((closeFact step s0 300 midU postU).tasks.getD 0 default) := by
  obtain ⟨-, -, -, -, -, hs0, hw0, hh0, -⟩ := acts_hold
  exact NextMove.held 0 hs0 hw0 hh0 (fun a h => absurd h (acts_unoccupied 0 a))
    (fun a h => absurd h (acts_unoccupied 0 a)) (fun j hj => absurd hj.1 (Nat.not_lt_zero j))

/-- **Every open task has a next move after the acts**: `a`'s is M2 (`acts_held_move`), and `u`'s is M2 behind `a`'s. -/
theorem acts_progress (reaches : Notice → Prop) : Progressing reaches (closeFact step s0 300 midU postU) := by
  have ha := acts_held_move reaches
  obtain ⟨-, hids, hN, -, -, -, -, hh0, hs1, hw1, hh1, -⟩ := acts_hold
  have hu : NextMove reaches (closeFact step s0 300 midU postU)
      ((closeFact step s0 300 midU postU).tasks.getD 1 default) := by
    refine NextMove.held 1 hs1 hw1 hh1 (fun a h => absurd h (acts_unoccupied 1 a))
      (fun a h => absurd h (acts_unoccupied 1 a)) (fun j hj v hv hvj => ?_)
    have hj0 : j = 0 := by have := hj.1; omega
    subst hj0
    have hlen : (closeFact step s0 300 midU postU).tasks.length = 2 := by
      have := congrArg List.length hids
      simpa using this
    have hv0 : v = (closeFact step s0 300 midU postU).tasks.getD 0 default :=
      C5Frames.eq_of_ids_nodup hN hv (Rows.getD_mem (by omega)) (by rw [hvj]; exact hh0.2.1)
    rw [hv0]
    exact ha
  generalize hS : closeFact step s0 300 midU postU = S at ha hu hids
  have hlen : S.tasks.length = 2 := by
    have := congrArg List.length hids
    simpa using this
  intro _ t ⟨ht, _⟩
  obtain ⟨k, hk, rfl⟩ := List.getElem_of_mem ht
  have hget : S.tasks[k] = S.tasks.getD k default := by simp [List.getD_eq_getElem?_getD, hk]
  rw [hget]
  rcases (by omega : k = 0 ∨ k = 1) with rfl | rfl
  · exact ha
  · exact hu

/-- info: 'Workflow.Progress.Close.ActsControl.midU_acts' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms midU_acts
/-- info: 'Workflow.Progress.Close.ActsControl.postU_acts' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms postU_acts
/-- info: 'Workflow.Progress.Close.ActsControl.closeU_ok' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms closeU_ok
/-- info: 'Workflow.Progress.Close.ActsControl.no_acts_release' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms no_acts_release
/-- info: 'Workflow.Progress.Close.ActsControl.between_acts' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms between_acts
/-- info: 'Workflow.Progress.Close.ActsControl.acts_hold' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms acts_hold
/-- info: 'Workflow.Progress.Close.ActsControl.acts_unoccupied' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms acts_unoccupied
/-- info: 'Workflow.Progress.Close.ActsControl.acts_held_move' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms acts_held_move
/-- info: 'Workflow.Progress.Close.ActsControl.acts_progress' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms acts_progress

end ActsControl
end Close
end Progress
end Workflow

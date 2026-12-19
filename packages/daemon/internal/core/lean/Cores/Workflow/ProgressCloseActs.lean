import Cores.Workflow.ProgressCloseWhole
import Cores.Workflow.ProgressStalls

/-!
# The engine's acts inside the close change the release of the agents (INFRA-6532)

A control for the close's shape (`closeFact stepFn s at mid post`, `Fact.lean`), in the order Go runs it with LEGION's
fix of the held start (HeldReleaseFix on `infra-6532/g2-on-head`; main's order, `workflow/run_end.go:125-144` at main
6ad3bb3e, `handOnAgents` after the settle's starts): the engine's acts at the end of the `Settle`'s apply and the
hand-offs they queue (`mid`), then `AgentAvailable`, then that apply's own acts (`post`).

`s0` is `C5Witness.freed` with its task `b` replaced by `u`, and the record's running steps known and empty. Task `a`
(index 0) holds its implementer start (episode 1) for agent `x`. Task `u` (index 1) has not started: place 0, running,
waiting for nothing, with no needs. Its one step, an implementer's step under claim `j`, runs as the same agent `x`.
This is the engine test's case (`workflow/held_release_test.go`: #10082's side `origin/infra-6532/held-release-test-10082`
31b64a10, main's `origin/infra-6532/held-release-test-main` 29a37362): `a` waits for `x`, which is free, and the
fact's settle starts `u`, also of `x`.

* With no acts (`mid = post = []`), no running step holds `x`, so the release starts `a`: its wait ends and its start is
  owed (`no_acts_release`).
* With the acts Go makes (`midU`, `postU`; the close's contract holds of them, `closeU_ok`): the engine starts `u`, which
  needs no task, at its first step (`CloseAct.readyMove`, `startReady`, `workflow/tasks.go:185`) and queues its
  hand-off; the hand-off's load reads the running steps, which list `u` under `x` (`CloseAct.snapshot`,
  `pods/pods.go:389-391`). Between these acts and `u`'s hand-off `u` stands idle at its step with no run and nothing
  owed (its start is owed to the fact), and holds `x` (`between_acts`). The hand-off (`giveStarts`,
  `workflow/run_end.go:346-352`: a `SettleStart`, then `AwaitAgent`) finds `x` waited for by `a`'s earlier held start,
  so the core holds `u`'s start behind it and forgets `u`'s running step: no running step holds `x` (`acts_hold`,
  `acts_unoccupied`). Then the close's `AgentAvailable` releases `a`: its wait ends, its start is owed and its
  running step put, and the apply's start of it (a `SettleStart`, then its run's start, `workflow/steps.go:342-369`)
  opens its run; `u` waits behind `a`'s running step (`acts_release`), as on main ("the same settle starts a, and u
  waits behind it"). Both tasks have a next move: `a` M1 and M3, `u` M2 behind `a` (`acts_held_move`,
  `acts_progress`).
* The order #10082 ran before the fix (`regressionMid`, `regressionPost`: `u`'s hand-off after the `AgentAvailable`)
  still meets the close's contract (`regression_ok`), and leaves the REGRESSION the engine test found: the release
  runs while `u` holds `x`, so `a` stays held, and `u`'s hand-off then queues `u` behind `a` with no running step
  holding `x`, so no act of the fact starts either (`regression_hold`). The guarantee holds there too (M2 with no
  running step), and `CloseAct` admits both orders.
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

/-- The running steps the next load reads, which list `u` (`CloseAct.snapshot`). -/
def x2 : State := { x1 with runningAgents := [occU] }

/-- `u`'s start, as the hand-off gives it to the core (`Events.Start`, `corerun/workflowcore/events.go:156-192`). -/
def startU : Owe :=
  { (default : Owe) with claim := "j", role := Implementer, task := "u", place := 1, phase := Implementing }

/-- The `SettleStart` before `u`'s hand-off (`workflow/run_end.go:348`). -/
def settleU : Event := NewSettleStartAgain 300 "u" 1 0 ""

/-- `u`'s hand-off (`workflow/run_end.go:352`). -/
def handU : Event := NewAwaitAgent 300 startU

/-- The state `u`'s `SettleStart` leaves. -/
def h1 : State := (step x2 settleU).1

/-- The state `u`'s hand-off leaves. -/
def h2 : State := (step h1 handU).1

/-- The engine's acts before the `AgentAvailable`: `u` started, the running steps read, `u`'s hand-off. -/
def midU : List Act := [.write x1, .write x2, .event settleU, .event handU]

/-- The state the `AgentAvailable` leaves. -/
def y0 : State := (step h2 (NewAgentAvailable 300 s1.generation)).1

/-- The `SettleStart` before the start of `a`'s owed step, at its entry (`workflow/steps.go:344`). -/
def settleA : Event := NewSettleStartAgain 300 "a" 2 1 Implementer

/-- The state `a`'s `SettleStart` leaves. -/
def y1 : State := (step y0 settleA).1

/-- `a`'s run at its implementation step, in the generation (`record.StartRun`, `workflow/steps.go:369`). -/
def runA : OpenRun :=
  { (default : OpenRun) with generation := 3, task := "a", place := 2, role := Implementer, claim := "i", entry := 1 }

/-- The state `a`'s run's start leaves. -/
def y2 : State := { y1 with openRuns := y1.openRuns ++ [runA] }

/-- The engine's acts after the `AgentAvailable`: the start of `a`'s owed step. -/
def postU : List Act := [.event settleA, .write y2]

/-- The record's running step of `a`, under agent `x`, as the release puts it. -/
def occA : AgentOccupant := { task := "a", place := 2, agent := "x", claimAgent := "i", childrenHeld := false }

instance (s : State) (ra : List AgentOccupant) : Decidable (SnapshotOf s ra) := by unfold SnapshotOf; infer_instance

/-- Each act of `midU` is one the close admits (`CloseAct`). -/
theorem midU_acts : CloseActs step s1 midU := by
  refine ⟨CloseAct.readyMove s1 1 (by decide +kernel) (by decide +kernel) (by decide +kernel), ?_⟩
  exact ⟨CloseAct.snapshot x1 [occU], CloseAct.settleStart x2 300 { task := "u", place := 1 },
    CloseAct.handOff _ 300 startU, trivial⟩

/-- Each act of `postU` is one the close admits (`CloseAct`). -/
theorem postU_acts : CloseActs step y0 postU :=
  ⟨CloseAct.settleStart y0 300 { task := "a", place := 2, entry := 1, role := Implementer },
    CloseAct.startRun y1 runA, trivial⟩

/-- **The close meets its contract with these acts** (`CloseOK`): `u`'s start, owed to the fact from its move, is given
by its hand-off before the `AgentAvailable`; the start of `a`, which the release owes, is owed to the fact from its
`SettleStart` and given by its run's start; every write leaves the loader's contract, no hold and the running steps;
each event meets its contract and mints ids above 0. -/
theorem closeU_ok : CloseOK step 300 midU postU s0 := by
  refine ⟨by decide +kernel, CloseAct.readyMove s1 1 (by decide +kernel) (by decide +kernel) (by decide +kernel),
    _, _, EngineWrite.engineMove s1 1 _ (by decide +kernel) rfl rfl
      (Or.inr ⟨by decide +kernel, by decide +kernel, by decide +kernel⟩),
    by contract_dec (fun _ => 0), by decide +kernel, by decide +kernel,
    CloseAct.snapshot x1 [occU], [], [], EngineWrite.snapshot x1 [occU] (by decide +kernel),
    by contract_dec (fun _ => 0), by decide +kernel, by decide +kernel,
    CloseAct.settleStart x2 300 { task := "u", place := 1 }, by decide +kernel, by decide +kernel,
    CloseAct.handOff _ 300 startU, by decide +kernel, by decide +kernel, by decide +kernel,
    CloseAct.settleStart y0 300 { task := "a", place := 2, entry := 1, role := Implementer }, by decide +kernel,
      by decide +kernel,
    CloseAct.startRun y1 runA, _, _, EngineWrite.startRun y1 runA (by decide +kernel) (by decide +kernel),
    by contract_dec (fun _ => 0), by decide +kernel, by decide +kernel, by decide +kernel, trivial⟩

/-- **With no acts the release starts `a`**: its wait ends and its start is owed. -/
theorem no_acts_release :
    (s0.tasks.getD 0 default).wait = WaitAgent ∧ HeldStart s1 (s1.tasks.getD 0 default) 0 ∧
      ((closeFact step s0 300 [] []).tasks.getD 0 default).wait = "" ∧
      StartOwed (closeFact step s0 300 [] []) ((closeFact step s0 300 [] []).tasks.getD 0 default) := by
  decide +kernel

/-- **The state between `u`'s start and its hand-off** (the close's own state `CloseOK` names): `u` stands idle at its
first step with no run and nothing owed, its start owed to the fact, and holds the agent `a`'s held start waits for. -/
theorem between_acts :
    Idle (x2.tasks.getD 1 default) ∧ ¬ OpenRunAt x2 (x2.tasks.getD 1 default) ∧
      ¬ StartOwed x2 (x2.tasks.getD 1 default) ∧ HeldStart x2 (x2.tasks.getD 0 default) 0 ∧
      OccupantHolds x2 0 occU := by
  decide +kernel

/-- **`u`'s hand-off holds `u`'s start behind `a`'s**: both wait for their agent on held starts of the generation,
`a`'s the earlier, and no running step holds it, before the `AgentAvailable`. -/
theorem acts_hold :
    h2.runningAgents = [] ∧ (h2.tasks.getD 0 default).wait = WaitAgent ∧ HeldStart h2 (h2.tasks.getD 0 default) 0 ∧
      (h2.tasks.getD 1 default).state = TaskRunning ∧ (h2.tasks.getD 1 default).wait = WaitAgent ∧
      HeldStart h2 (h2.tasks.getD 1 default) 1 ∧ EarlierHolds h2 1 0 := by
  decide +kernel

/-- No running step holds an agent when the `AgentAvailable` reads the state. -/
theorem acts_unoccupied (i : Nat) (a : AgentOccupant) : ¬ OccupantHolds h2 i a :=
  fun h => by
    have hm := h.1
    rw [acts_hold.1] at hm
    cases hm

/-- **The close's `AgentAvailable` releases `a`**, as main does: its wait ends, its start is owed, its running step is
put and the start of its step opens its run (M1, M3); `u` waits for its agent behind `a`'s running step. -/
theorem acts_release :
    closeFact step s0 300 midU postU = y2 ∧
      (y2.tasks.map (·.id)) = ["a", "u"] ∧ (y2.tasks.map (·.id)).Nodup ∧ y2.outOfWorkflow = false ∧
      Idle (y2.tasks.getD 0 default) ∧ StartOwed y2 (y2.tasks.getD 0 default) ∧
      OpenRunAt y2 (y2.tasks.getD 0 default) ∧ ReportOwed y2 (y2.tasks.getD 0 default) ∧
      y2.runningAgents = [occA] ∧
      (y2.tasks.getD 1 default).state = TaskRunning ∧ (y2.tasks.getD 1 default).wait = WaitAgent ∧
      HeldStart y2 (y2.tasks.getD 1 default) 0 ∧ OccupantHolds y2 0 occA ∧ y2.agentWaiters.length = 1 := by
  refine ⟨rfl, ?_⟩
  decide +kernel

/-- **`u`'s next move after the close is M2**: the one running step that holds its agent is `a`'s, whose next move is
M1 (its start owed), and no held start precedes `u`'s. -/
theorem acts_held_move (reaches : Notice → Prop) :
    NextMove reaches (closeFact step s0 300 midU postU) ((closeFact step s0 300 midU postU).tasks.getD 1 default) := by
  obtain ⟨he, -, hN, -, hi, ho, -, -, hra, hs1, hw1, hh1, -, hlen⟩ := acts_release
  rw [he]
  have ha : y2.tasks.getD 0 default ∈ y2.tasks := Rows.getD_mem (by decide +kernel)
  have hid : (y2.tasks.getD 0 default).id = occA.task := by decide +kernel
  refine NextMove.held 0 hs1 hw1 hh1 (fun a h => ?_) (fun a h v hv hva => ?_)
    (fun j hj => absurd hj.1 (Nat.not_lt_zero j))
  · have hm := h.1
    rw [hra, List.mem_singleton] at hm
    subst hm
    exact ⟨_, ha, hid⟩
  · have hm := h.1
    rw [hra, List.mem_singleton] at hm
    subst hm
    have : v = y2.tasks.getD 0 default := C5Frames.eq_of_ids_nodup hN hv ha (hva.trans hid.symm)
    subst this
    exact NextMove.owed hi ho

/-- **Every open task has a next move after the close**: `a`'s is M1 (and M3), `u`'s is M2 behind `a`. -/
theorem acts_progress (reaches : Notice → Prop) : Progressing reaches (closeFact step s0 300 midU postU) := by
  have hu := acts_held_move reaches
  obtain ⟨he, hids, -, -, hi, ho, -⟩ := acts_release
  rw [he] at hu ⊢
  have ha : NextMove reaches y2 (y2.tasks.getD 0 default) := NextMove.owed hi ho
  have hlen : y2.tasks.length = 2 := by
    have := congrArg List.length hids
    simpa using this
  intro _ t ⟨ht, _⟩
  obtain ⟨k, hk, rfl⟩ := List.getElem_of_mem ht
  have hget : y2.tasks[k] = y2.tasks.getD k default := by simp [List.getD_eq_getElem?_getD, hk]
  rw [hget]
  rcases (by omega : k = 0 ∨ k = 1) with rfl | rfl
  · exact ha
  · exact hu

/-! ## The order before the fix: the REGRESSION -/

/-- The state the `AgentAvailable` leaves where `u`'s hand-off comes after it, #10082's order before the fix. -/
def r0 : State := (step x2 (NewAgentAvailable 300 s1.generation)).1

/-- The engine's acts before the `AgentAvailable` in that order: `u` started, the running steps read. -/
def regressionMid : List Act := [.write x1, .write x2]

/-- The engine's acts after the `AgentAvailable` in that order: `u`'s hand-off. -/
def regressionPost : List Act := [.event settleU, .event handU]

/-- **The order before the fix meets the close's contract** (`CloseAct` admits it). -/
theorem regression_ok : CloseOK step 300 regressionMid regressionPost s0 := by
  refine ⟨by decide +kernel, CloseAct.readyMove s1 1 (by decide +kernel) (by decide +kernel) (by decide +kernel),
    _, _, EngineWrite.engineMove s1 1 _ (by decide +kernel) rfl rfl
      (Or.inr ⟨by decide +kernel, by decide +kernel, by decide +kernel⟩),
    by contract_dec (fun _ => 0), by decide +kernel, by decide +kernel,
    CloseAct.snapshot x1 [occU], [], [], EngineWrite.snapshot x1 [occU] (by decide +kernel),
    by contract_dec (fun _ => 0), by decide +kernel, by decide +kernel, by decide +kernel,
    CloseAct.settleStart r0 300 { task := "u", place := 1 }, by decide +kernel, by decide +kernel,
    CloseAct.handOff _ 300 startU, by decide +kernel, by decide +kernel, by decide +kernel, trivial⟩

/-- **The REGRESSION the fix removes** (the engine test's case, `origin/infra-6532/held-release-test-10082` 31b64a10):
in the order before the fix the release reads `u` holding `x` and keeps `a` held, then `u`'s hand-off queues `u` behind
`a` and forgets `u`'s running step: at the close's end both wait for `x`, which no running step holds, and no act of
the fact starts either. -/
theorem regression_hold :
    (r0.tasks.getD 0 default).wait = WaitAgent ∧ HeldStart r0 (r0.tasks.getD 0 default) 0 ∧
      (closeFact step s0 300 regressionMid regressionPost).runningAgents = [] ∧
      ((closeFact step s0 300 regressionMid regressionPost).tasks.getD 0 default).wait = WaitAgent ∧
      HeldStart (closeFact step s0 300 regressionMid regressionPost)
        ((closeFact step s0 300 regressionMid regressionPost).tasks.getD 0 default) 0 ∧
      ((closeFact step s0 300 regressionMid regressionPost).tasks.getD 1 default).wait = WaitAgent ∧
      HeldStart (closeFact step s0 300 regressionMid regressionPost)
        ((closeFact step s0 300 regressionMid regressionPost).tasks.getD 1 default) 1 ∧
      EarlierHolds (closeFact step s0 300 regressionMid regressionPost) 1 0 ∧
      ¬ StartOwed (closeFact step s0 300 regressionMid regressionPost)
        ((closeFact step s0 300 regressionMid regressionPost).tasks.getD 0 default) := by
  decide +kernel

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
/-- info: 'Workflow.Progress.Close.ActsControl.acts_release' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms acts_release
/-- info: 'Workflow.Progress.Close.ActsControl.acts_held_move' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms acts_held_move
/-- info: 'Workflow.Progress.Close.ActsControl.acts_progress' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms acts_progress
/-- info: 'Workflow.Progress.Close.ActsControl.regression_ok' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms regression_ok
/-- info: 'Workflow.Progress.Close.ActsControl.regression_hold' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms regression_hold

end ActsControl
end Close
end Progress
end Workflow

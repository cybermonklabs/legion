import Cores.Workflow.ProgressCloseWhole

/-!
# The engine's acts inside the close change the release of the agents (INFRA-6532)

A control for the close's shape (`closeFact stepFn s at mid`, `Fact.lean`): the engine's acts `mid` between the
`Settle` and the `AgentAvailable` decide which held starts the release gives.

`s0` is `C5Witness.freed` with its task `b` replaced by `u`, and the record's running steps known and empty. Task `a`
(index 0) holds its implementer start (episode 1) for agent `x`. Task `u` (index 1) has not started: place 0, running,
waiting for nothing, with no needs. Its one step, an implementer's step under claim `j`, runs as the same agent `x`.

* With no acts (`mid = []`, the close's old shape: `Settle`, then `AgentAvailable`), no running step holds `x`, so the
  release starts `a`: its wait ends and its start is owed (`no_acts_release`).
* With the acts the engine makes between them (`midU`: the move of `u` to its first step, the start of its run there,
  and the snapshot of the running steps that lists `u` under agent `x`; each a `CloseAct`, `midU_acts`), `u` holds `x`,
  so the release keeps `a` held (`acts_hold`). `a`'s next move is M2: its blocker `u` stands idle at its step with its
  run open and its report owed (M3) (`acts_held_move`).
-/

namespace Workflow
namespace Progress
namespace Close
namespace ActsControl

open Workflow.C5Witness (freed)

instance (s : State) (i : Nat) : Decidable (ReadyAt s i) := by unfold ReadyAt; infer_instance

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

/-- `u`'s run at its first step, in the generation. -/
def runU : OpenRun :=
  { (default : OpenRun) with generation := 3, task := "u", place := 1, role := Implementer, claim := "j", entry := 1 }

/-- The run the loader reads of `u`'s start. -/
def runURow : Run :=
  { (default : Run) with task := "u", place := 1, role := Implementer, claim := "j", entry := 1, given := true }

/-- The record's running step of `u`, under agent `x`. -/
def occU : AgentOccupant := { task := "u", place := 1, agent := "x", claimAgent := "j", childrenHeld := false }

/-- The move of `u` to its first step (`readyWrite`). -/
def x1 : State := readyWrite s1 1

/-- The start of `u`'s run there (`startWrite`: the open run, the run, the role's entry, no sign-off to clear). -/
def x2 : State := startWrite x1 runU runURow (withoutSignOffAt x1 runU.task runU.place)

/-- The snapshot of the running steps that lists `u`. -/
def x3 : State := { x2 with runningAgents := [occU] }

/-- The engine's acts inside the close: `u` made ready, its run started, the running steps written. -/
def midU : List Act := [.write x1, .write x2, .write x3]

/-- Each act of `midU` is one the close admits (`CloseAct`). -/
theorem midU_acts : CloseActs step s1 midU := by
  refine ⟨CloseAct.readyMove s1 1 (by decide +kernel) (by decide +kernel), ?_⟩
  refine ⟨CloseAct.startRun x1 runU runURow _ (by decide +kernel) (by decide +kernel) (by decide +kernel)
    (by decide +kernel) (by decide +kernel) (by decide +kernel) (by decide +kernel) (by decide +kernel)
    (by decide +kernel) (Or.inl rfl) (by unfold StartsStep; decide +kernel), ?_⟩
  exact ⟨CloseAct.snapshot x2 [occU], trivial⟩

/-- **With no acts the release starts `a`**: its wait ends and its start is owed. -/
theorem no_acts_release :
    (s0.tasks.getD 0 default).wait = WaitAgent ∧ HeldStart s1 (s1.tasks.getD 0 default) 0 ∧
      ((closeFact step s0 300 []).tasks.getD 0 default).wait = "" ∧
      StartOwed (closeFact step s0 300 []) ((closeFact step s0 300 []).tasks.getD 0 default) := by
  decide +kernel

/-- **With the acts the release keeps `a` held**: `u` stands idle at its first step, its run open and its report owed,
and the running steps list it under the agent `a`'s held start waits for. -/
theorem acts_hold :
    ((closeFact step s0 300 midU).tasks.getD 0 default).wait = WaitAgent ∧
      ((closeFact step s0 300 midU).tasks.getD 0 default).state = TaskRunning ∧
      HeldStart (closeFact step s0 300 midU) ((closeFact step s0 300 midU).tasks.getD 0 default) 0 ∧
      ¬ StartOwed (closeFact step s0 300 midU) ((closeFact step s0 300 midU).tasks.getD 0 default) ∧
      (closeFact step s0 300 midU).runningAgents = [occU] ∧
      OccupantHolds (closeFact step s0 300 midU) 0 occU ∧
      ((closeFact step s0 300 midU).tasks.map (·.id)) = ["a", "u"] ∧
      ((closeFact step s0 300 midU).tasks.map (·.id)).Nodup ∧ (closeFact step s0 300 midU).tasks.length = 2 ∧
      ((closeFact step s0 300 midU).tasks.getD 1 default).id = "u" ∧
      Idle ((closeFact step s0 300 midU).tasks.getD 1 default) ∧
      OpenRunAt (closeFact step s0 300 midU) ((closeFact step s0 300 midU).tasks.getD 1 default) ∧
      ReportOwed (closeFact step s0 300 midU) ((closeFact step s0 300 midU).tasks.getD 1 default) := by
  decide +kernel

/-- **`a`'s next move after the acts is M2**: the one occupant that holds its agent is `u`, whose next move is M3; no
earlier held start precedes it. -/
theorem acts_held_move :
    NextMove (fun _ => True) (closeFact step s0 300 midU) ((closeFact step s0 300 midU).tasks.getD 0 default) := by
  obtain ⟨hw, hs, hh, -, hra, -, -, hN, hlen, huid, hi, -, hr⟩ := acts_hold
  generalize hS : closeFact step s0 300 midU = S at hw hs hh hra hN hlen huid hi hr ⊢
  have hu : S.tasks.getD 1 default ∈ S.tasks := Rows.getD_mem (by omega)
  refine NextMove.held 0 hs hw hh (fun a ha => ?_) (fun a ha v hv hva => ?_) (fun j hj => absurd hj.1 (Nat.not_lt_zero j))
  · have hm := ha.1
    rw [hra, List.mem_singleton] at hm
    subst hm
    exact ⟨_, hu, huid⟩
  · have hm := ha.1
    rw [hra, List.mem_singleton] at hm
    subst hm
    have : v = S.tasks.getD 1 default := C5Frames.eq_of_ids_nodup hN hv hu (hva.trans huid.symm)
    subst this
    exact NextMove.report hi hr

/-- info: 'Workflow.Progress.Close.ActsControl.midU_acts' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms midU_acts
/-- info: 'Workflow.Progress.Close.ActsControl.no_acts_release' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms no_acts_release
/-- info: 'Workflow.Progress.Close.ActsControl.acts_hold' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms acts_hold
/-- info: 'Workflow.Progress.Close.ActsControl.acts_held_move' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms acts_held_move

end ActsControl
end Close
end Progress
end Workflow

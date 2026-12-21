import Cores.Workflow.C5
import Cores.Workflow.Fact
set_option maxErrors 100000

namespace Workflow
def WaitsAt (s : State) (t : Task) : Prop :=
  ∃ w ∈ s.agentWaiters, w.task = t.id ∧ w.place = t.«at» ∧ invalidAgentWait s w = ""

instance (s : State) (t : Task) : Decidable (WaitsAt s t) := by unfold WaitsAt; infer_instance

def LiveTask (s : State) (t : Task) : Prop :=
  t.state = TaskRunning ∧ t.agentHeldByChildren = false ∧
    (grouped t = true → tookReport t t.«at» = false) ∧
    ((t.wait = "" ∧ ¬ WaitsAt s t) ∨ ∃ o ∈ s.owed, o.task = t.id ∧ o.place = t.«at» ∧ o.role = (stepAt t t.«at»).1.role)

instance (s : State) (t : Task) : Decidable (LiveTask s t) := by unfold LiveTask; infer_instance

def Reserves (s : State) (t : Task) : Prop :=
  t.id ≠ "" ∧ (stepAt t t.«at»).2 = true ∧ claimOf s t t.«at» ≠ "" ∧ (stepAt t t.«at»).1.owner = false ∧
    (stepAt t t.«at»).1.phase ≠ Merging ∧ (stepAt t t.«at»).1.phase ≠ Accepting

instance (s : State) (t : Task) : Decidable (Reserves s t) := by unfold Reserves; infer_instance

def agentOf (s : State) (t : Task) : AgentIdentity :=
  startIdentity s t (stepAt t t.«at»).1 (claimOf s t t.«at»)

def Occupies (a : AgentOccupant) (i : AgentIdentity) : Prop := a.agent = i.planned ∧ a.claimAgent = i.claim

instance (a : AgentOccupant) (i : AgentIdentity) : Decidable (Occupies a i) := by unfold Occupies; infer_instance

def RunningSnapshot (s : State) : Prop :=
  s.runningAgentsKnown = true ∧ s.runningAgents.Pairwise OccBefore ∧
    ∀ t ∈ s.tasks, LiveTask s t → Reserves s t →
      ∃ a ∈ s.runningAgents, a.task = t.id ∧ a.place = t.«at» ∧ a.childrenHeld = false ∧ Occupies a (agentOf s t)

instance (s : State) : Decidable (RunningSnapshot s) := by unfold RunningSnapshot; infer_instance

def LiveId (s : State) (id : String) (place : Int64) : Prop :=
  ∃ t ∈ s.tasks, t.id = id ∧ t.«at» = place ∧ LiveTask s t ∧ Reserves s t

instance (s : State) (id : String) (place : Int64) : Decidable (LiveId s id place) := by
  unfold LiveId; infer_instance

def OccupantsApart (s : State) : Prop :=
  ∀ a ∈ s.runningAgents, ∀ b ∈ s.runningAgents, a.task ≠ b.task → a.childrenHeld = false →
    b.childrenHeld = false → LiveId s a.task a.place → LiveId s b.task b.place →
      agentsMatch ⟨a.agent, a.claimAgent⟩ ⟨b.agent, b.claimAgent⟩ = false

instance (s : State) : Decidable (OccupantsApart s) := by unfold OccupantsApart; infer_instance

def AgentInv (s : State) : Prop := RunningSnapshot s ∧ OccupantsApart s ∧ C5Frames.DistinctTasks s

def StartReady (s : State) (j : Nat) : Prop :=
  (s.agentWaiters.getD j default).episode ≠ 0 ∧ (s.agentWaiters.getD j default).generation = s.generation ∧
    staleWait s (s.agentWaiters.getD j default) = "" ∧ WaitReady s j

instance (s : State) (j : Nat) : Decidable (StartReady s j) := by unfold StartReady; infer_instance


namespace ReportedGroupHead

open C5Witness

def before : State :=
  { turnHeld with
    runningAgentsKnown := true
    runningAgents := [{ task := "a", place := 2, agent := "x", claimAgent := "t", childrenHeld := false }] }

def event : Event := NewReport 200 testerPass

def SnapshotBefore (s : State) : Prop :=
  s.runningAgentsKnown = true ∧ s.runningAgents.Pairwise OccBefore ∧
    ∀ t ∈ s.tasks, t.state = TaskRunning → t.agentHeldByChildren = false →
      ((t.wait = "" ∧ ¬ WaitsAt s t) ∨
        ∃ o ∈ s.owed, o.task = t.id ∧ o.place = t.«at» ∧ o.role = (stepAt t t.«at»).1.role) →
      Reserves s t → ∃ a ∈ s.runningAgents, a.task = t.id ∧ a.place = t.«at» ∧
        a.childrenHeld = false ∧ Occupies a (agentOf s t)

instance (s : State) : Decidable (SnapshotBefore s) := by unfold SnapshotBefore; infer_instance

/- The first place's report frees its agent even when the next member has not reported yet. -/

theorem witness :
    AgentInv before ∧ 0 ≤ before.lastEffect.toInt ∧ IdsPositive (step before event).2 ∧
    tookReport ((step before event).1.tasks.getD 0 default) 2 = true ∧
    ((step before event).1.runningAgents.map (·.place)) = [3] ∧
    SnapshotBefore before ∧ ¬ SnapshotBefore (step before event).1 ∧ AgentInv (step before event).1 := by
  unfold AgentInv C5Frames.DistinctTasks IdsPositive
  decide +kernel

def solo : State :=
  { before with
    tasks := [{ before.tasks.getD 0 default with line := turnLine.take 2 }]
    agentWaiters := [] }

theorem control :
    grouped (solo.tasks.getD 0 default) = false ∧ AgentInv solo ∧ SnapshotBefore solo ∧
    AgentInv (step solo event).1 ∧ SnapshotBefore (step solo event).1 := by
  unfold AgentInv C5Frames.DistinctTasks
  decide +kernel

/-- The reachability claim belongs to the proof of progress after each fact, not to `AgentInv`. It states that in
every state `s` reached by a run with the engine's writes, for `t ∈ s.tasks` with `grouped t = true` and
`tookReport t t.«at» = true`, every `p ∈ groupOf t` with `tookReport t p = false` has one of:

* `∃ o ∈ s.owed, o.task = t.id ∧ o.place = p`
* `∃ a ∈ s.runningAgents, a.task = t.id ∧ a.place = p ∧ a.childrenHeld = false`
* `∃ w ∈ s.agentWaiters, w.task = t.id ∧ w.place = p ∧ invalidAgentWait s w = ""`
* `(stepAt t p).1.phase = Accepting ∧ ∃ r ∈ s.runs, r.task = t.id ∧ r.place = p ∧
  r.role = (stepAt t p).1.role`

The held-start case is necessary even when the hand-off did start or queue every member (`blocked_member`).
Without reachability, the snapshot and distinct-task invariant admits a member never started (`missing_member`). -/
def busy : State :=
  { turnBusy with
    runningAgentsKnown := true
    runningAgents := before.runningAgents ++
      [{ task := "z", place := 1, agent := "y", claimAgent := "j", childrenHeld := false }] }

def blocked : Stepping := { s := (step busy event).1, effects := [], «at» := 200 }

theorem blocked_member :
    AgentInv busy ∧ AgentInv blocked.s ∧ grouped (blocked.s.tasks.getD 0 default) = true ∧
    tookReport (blocked.s.tasks.getD 0 default) 2 = true ∧
    blocked.s.runningAgents.all (·.task != "a") = true ∧ blocked.s.owed.all (·.task != "a") = true ∧
    blocked.s.agentWaiters.any (fun w => w.task == "a" && w.place == 3 && invalidAgentWait blocked.s w == "") =
      true := by
  unfold AgentInv C5Frames.DistinctTasks
  decide +kernel

theorem blocked_no_settle : settleGroup blocked 0 busy.agentWaiters = blocked := rfl

def unstarted : State := { before with agentWaiters := [] }

def stranded : Stepping := { s := (step unstarted event).1, effects := [], «at» := 200 }

theorem missing_member :
    AgentInv unstarted ∧ AgentInv stranded.s ∧
    groupOf (stranded.s.tasks.getD 0 default) = [2, 3] ∧
    tookReport (stranded.s.tasks.getD 0 default) 2 = true ∧
    tookReport (stranded.s.tasks.getD 0 default) 3 = false ∧
    memberStarted stranded.s (stranded.s.tasks.getD 0 default) 3 = false ∧
    stranded.s.runningAgents.isEmpty = true ∧ stranded.s.owed.isEmpty = true ∧
    stranded.s.agentWaiters.isEmpty = true := by
  unfold AgentInv C5Frames.DistinctTasks
  decide +kernel

theorem missing_no_settle : settleGroup stranded 0 unstarted.agentWaiters = stranded := rfl

end ReportedGroupHead

/-- info: 'Workflow.ReportedGroupHead.witness' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms ReportedGroupHead.witness
/-- info: 'Workflow.ReportedGroupHead.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms ReportedGroupHead.control
/-- info: 'Workflow.ReportedGroupHead.blocked_member' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms ReportedGroupHead.blocked_member
/-- info: 'Workflow.ReportedGroupHead.blocked_no_settle' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms ReportedGroupHead.blocked_no_settle
/-- info: 'Workflow.ReportedGroupHead.missing_member' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms ReportedGroupHead.missing_member
/-- info: 'Workflow.ReportedGroupHead.missing_no_settle' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms ReportedGroupHead.missing_no_settle

namespace HeldRelease

def HeldStartsOwned (s : State) : Prop := ∀ w ∈ s.agentWaiters, w.episode ≠ 0

instance (s : State) : Decidable (HeldStartsOwned s) := by unfold HeldStartsOwned; infer_instance

def WaitersRunNothing (s : State) : Prop :=
  ∀ o ∈ s.runningAgents, (taskWithId s o.task).all (fun t => t.wait != WaitAgent) = true

instance (s : State) : Decidable (WaitersRunNothing s) := by unfold WaitersRunNothing; infer_instance

def OrderedOccupants (s : State) : Prop := s.runningAgents.Pairwise OccBefore

instance (s : State) : Decidable (OrderedOccupants s) := by unfold OrderedOccupants; infer_instance

def LoadContract (s : State) : Prop :=
  WaitersRunNothing s ∧ HeldStartsOwned s ∧ MemberAgentsMatch s ∧ MemberWaitsUnowed s ∧ OrderedOccupants s ∧
    MemberWaitsUnique s ∧ NoGroupedTaskAgentWait s

instance (s : State) : Decidable (LoadContract s) := by unfold LoadContract; infer_instance

def xLine (claim : String) : List LineStep :=
  [{ (default : LineStep) with phase := Implementing, role := Implementer, claim, implements := true, agent := "x" }]

def xTask (id claim : String) (state : TaskState) («at» : Int64) : Task :=
  { (default : Task) with id, line := xLine claim, «at», state }

def startOf (task claim : String) : Owe :=
  { (default : Owe) with claim, role := Implementer, task, place := 1, phase := Implementing }


namespace GroupOccupantReplaced

def earlier : AgentWaiter :=
  { (default : AgentWaiter) with
    generation := 3, task := "a", place := 1, role := Implementer, claim := "ia", agent := "x", claimAgent := "ia",
    episode := 1, start := startOf "a" "ia" }

def later : AgentWaiter :=
  { C5Witness.checkerWait "y" with task := "b", start := { (C5Witness.checkerWait "y").start with task := "b" } }

def before : State :=
  { (default : State) with
    issue := "L-7", generation := 3, lastEffect := 5, runningAgentsKnown := true,
    tasks := [{ xTask "a" "ia" TaskRunning 1 with wait := WaitAgent },
      { (default : Task) with id := "b", line := C5Witness.turnLineY, «at» := 2, state := TaskRunning }],
    runningAgents := [{ task := "b", place := 3, agent := "x", claimAgent := "c", childrenHeld := false }],
    agentWaiters := [earlier, later] }

theorem witness :
    before.lingers = false ∧ WaitersRunNothing before ∧ HeldStartsOwned before ∧ ¬ LoadContract before ∧
    ¬ StartReady before 0 ∧ StartReady before 1 ∧
    ((step before (NewAgentAvailable 200 3)).1.agentWaiters.map (·.episode)) = [1] ∧
    StartReady (step before (NewAgentAvailable 200 3)).1 0 := by
  decide +kernel

def solo : State :=
  { before with
    tasks := [before.tasks.getD 0 default,
      { (default : Task) with
        id := "b", line := [(C5Witness.turnLineY.getD 2 default)], «at» := 1, state := TaskRunning, wait := WaitAgent }],
    runningAgents := [],
    agentWaiters := [earlier, { later with place := 1, start := { later.start with place := 1 } }] }

theorem control :
    LoadContract solo ∧ grouped (solo.tasks.getD 1 default) = false ∧
    (step solo (NewAgentAvailable 200 3)).1.agentWaiters.length = 0 := by
  decide +kernel

end GroupOccupantReplaced

/-- info: 'Workflow.HeldRelease.GroupOccupantReplaced.witness' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms GroupOccupantReplaced.witness
/-- info: 'Workflow.HeldRelease.GroupOccupantReplaced.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms GroupOccupantReplaced.control

namespace UnsortedMemberOccupants

open GroupOccupantReplaced

def front : AgentOccupant :=
  { task := "b", place := 3, agent := "y", claimAgent := "c", childrenHeld := false }

def steady : State :=
  { before with
    tasks := [{ xTask "a" "x" TaskRunning 1 with wait := WaitAgent }, before.tasks.getD 1 default],
    agentWaiters := [{ earlier with claim := "x", claimAgent := "x", start := startOf "a" "x" }, later],
    runningAgents := [front] }

def unsorted : State :=
  { steady with runningAgents := [front,
    { task := "ab", place := 1, agent := "other", claimAgent := "other", childrenHeld := false },
    { front with claimAgent := "x" }] }

theorem witness :
    WaitersRunNothing unsorted ∧ HeldStartsOwned unsorted ∧ MemberAgentsMatch unsorted ∧
    MemberWaitsUnowed unsorted ∧ ¬ LoadContract unsorted ∧
    unsorted.lingers = false ∧ ¬ StartReady unsorted 0 ∧ StartReady unsorted 1 ∧
    (step unsorted (NewAgentAvailable 200 3)).1.agentWaiters.map (·.episode) = [1] ∧
    StartReady (step unsorted (NewAgentAvailable 200 3)).1 0 := by
  decide +kernel

theorem control :
    LoadContract steady ∧ (step steady (NewAgentAvailable 200 3)).1.agentWaiters.isEmpty = true := by
  decide +kernel

end UnsortedMemberOccupants

/-- info: 'Workflow.HeldRelease.UnsortedMemberOccupants.witness' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms UnsortedMemberOccupants.witness
/-- info: 'Workflow.HeldRelease.UnsortedMemberOccupants.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms UnsortedMemberOccupants.control

namespace MemberOwedAndWaiting

def member (role claim : String) (together : Bool) : LineStep :=
  { (default : LineStep) with phase := StepPhase, role, claim, together }

def wait (role claim : String) (place episode : Int64) : AgentWaiter :=
  { (default : AgentWaiter) with
    generation := 3, task := "a", place, role, claim, claimAgent := claim, episode,
    start := { (default : Owe) with task := "a", place, role, claim, phase := StepPhase } }

def before : State :=
  { (default : State) with
    issue := "L-7", generation := 3, lastEffect := 3, runningAgentsKnown := true,
    tasks := [{ (default : Task) with
      id := "a", «at» := 1, state := TaskRunning, line := [member "first" "x" false, member "second" "y" true] }],
    agentWaiters := [wait "first" "x" 1 1, wait "second" "y" 2 2],
    owed := [{ (default : Owed) with task := "a", place := 2, role := "second", claim := "x", effect := 3, entry := 1 }] }

theorem witness :
    WaitersRunNothing before ∧ HeldStartsOwned before ∧ MemberAgentsMatch before ∧ ¬ LoadContract before ∧
    before.lingers = false ∧ ¬ StartReady before 0 ∧ StartReady before 1 ∧
    (step before (NewAgentAvailable 200 3)).1.agentWaiters.map (·.episode) = [1] ∧
    StartReady (step before (NewAgentAvailable 200 3)).1 0 := by
  decide +kernel

def startAlone : State := { before with owed := [] }

theorem control :
    LoadContract startAlone ∧ (step startAlone (NewAgentAvailable 200 3)).1.agentWaiters.isEmpty = true := by
  decide +kernel

end MemberOwedAndWaiting

/-- info: 'Workflow.HeldRelease.MemberOwedAndWaiting.witness' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms MemberOwedAndWaiting.witness
/-- info: 'Workflow.HeldRelease.MemberOwedAndWaiting.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms MemberOwedAndWaiting.control


end HeldRelease
end Workflow

import Cores.Workflow.Step
set_option maxErrors 100000

namespace Workflow
def OccBefore (a b : AgentOccupant) : Prop := a.task < b.task ∨ a.task = b.task ∧ a.place < b.place

instance (a b : AgentOccupant) : Decidable (OccBefore a b) := by unfold OccBefore; infer_instance

def IdsPositive (effects : List Effect) : Prop := ∀ f ∈ effects, 0 < f.id

namespace C5Frames
def DistinctTasks (s : State) : Prop := (s.tasks.map (·.id)).Nodup

end C5Frames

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


namespace ReleaseMemberEpisode

def tester : LineStep := { (default : LineStep) with phase := Testing, role := Tester, claim := "t", agent := "x" }

def implementer : LineStep :=
  { (default : LineStep) with
    phase := Implementing, role := Implementer, claim := "i", agent := "x", implements := true, together := true }

def waiting : AgentWaiter :=
  { (default : AgentWaiter) with
    generation := 3, task := "a", place := 1, role := Tester, agent := "x", claim := "t", claimAgent := "t",
    episode := 2, since := 200,
    start := { (default : Owe) with task := "a", place := 1, role := Tester, phase := Testing, claim := "t" } }

def before : State :=
  { (default : State) with
    issue := "L-7", generation := 3, runningAgentsKnown := true, lastEffect := 0,
    tasks := [{ (default : Task) with id := "a", state := TaskRunning, «at» := 1, line := [tester, implementer] },
      { (default : Task) with
        id := "z", state := TaskRunning, «at» := 1,
        line := [{ implementer with claim := "z", together := false }] }],
    rows := [{ (default : Row) with task := "a", place := 2, role := Implementer, completed := 10, commit := "old" }],
    runningAgents := [{ task := "z", place := 1, agent := "x", claimAgent := "z", childrenHeld := false }],
    agentWaiters := [waiting] }

def event : PullRequestEvent :=
  { (default : PullRequestEvent) with
    task := "a", own := true, pullRequest := { (default : PullRequest) with state := PullRequestClosed, head := "old" } }

theorem witness :
    AgentInv before ∧ 0 ≤ before.lastEffect.toInt ∧ IdsPositive (pullRequestEvent before 200 event).2 ∧
    ((pullRequestEvent before 200 event).1.agentWaiters.map fun w => (w.place, w.episode)) = [(2, 2)] ∧
    ¬ AgentInv (pullRequestEvent before 200 event).1 := by
  unfold AgentInv C5Frames.DistinctTasks IdsPositive
  decide +kernel

def unjoined : State :=
  { before with
    tasks := [{ before.tasks.getD 0 default with
      wait := WaitAgent, line := [tester, { implementer with together := false }] }, before.tasks.getD 1 default] }

theorem control :
    AgentInv unjoined ∧ (pullRequestEvent unjoined 200 event).2 = [] ∧
    AgentInv (pullRequestEvent unjoined 200 event).1 := by
  unfold AgentInv C5Frames.DistinctTasks
  decide +kernel

def minted : State := { before with lastEffect := waiting.episode }

theorem minted_control :
    AgentInv minted ∧
    ((pullRequestEvent minted 200 event).1.agentWaiters.map fun w => (w.place, w.episode)) = [(1, 2), (2, 4)] ∧
    AgentInv (pullRequestEvent minted 200 event).1 := by
  unfold AgentInv C5Frames.DistinctTasks
  decide +kernel


#eval [before, unjoined, minted].map fun s =>
  let out := pullRequestEvent s 200 event
  (out.1.agentWaiters.map (fun w => (w.task, w.place, w.episode)), out.2.map (·.id))

end ReleaseMemberEpisode

/-- info: 'Workflow.ReleaseMemberEpisode.witness' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms ReleaseMemberEpisode.witness
/-- info: 'Workflow.ReleaseMemberEpisode.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms ReleaseMemberEpisode.control
/-- info: 'Workflow.ReleaseMemberEpisode.minted_control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms ReleaseMemberEpisode.minted_control

end Workflow

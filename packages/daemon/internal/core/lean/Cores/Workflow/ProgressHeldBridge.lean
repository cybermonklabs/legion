import Cores.Workflow.HeldRelease
import Cores.Workflow.ProgressCloseWhole
import Cores.Workflow.ProgressHeldChain

/-!
# Guarantee 1's close is HeldReleaseFix's close (INFRA-6532)

HeldReleaseFix 216cc20f models the close of a fact as `HeldRelease.closeFact s at mid hs` (`HeldRelease.lean:58-77`):
the core's `Settle`, the engine's writes `mid : State → State`, each start the fact handed the core given
(`SettleStartAgain` of its place with entry 0 and no role, then `AwaitAgent`), then the hand-on (`AgentAvailable` at
the generation the hand-offs leave). Guarantee 1's close (`Progress.closeFact step s at mid post`, `Fact.lean`) is the
same up to its `AgentAvailable`, then that apply's own end (`AvailAct`: the start of each held start it released, which
Go writes in that apply, `corerun/workflowcore/carry.go:1051-1079` and `:341-372` at 216cc20f). Its contract
(`CloseOK`) asks Go's order of the acts before the `AgentAvailable` (`HandOrder`: the engine's writes, then the
hand-offs, none interleaved).

- `close_eq_heldRelease`: under `CloseOK`, the acts before the `AgentAvailable` are writes, then the hand-offs `hs`,
  and the close is `HeldRelease.closeFact` with those writes (`fun x => runActs step x writes`) and those hand-offs,
  then the acts `post`.
- `loadContract_of_inv` supplies the held release contract from `Inv`. The Go writers keep each joined occupant on its
  own step's logical agent and do not keep a valid wait beside an owed start at the same place and role.
  None of these clauses says the tasks of two held starts differ: `Inv` admits
  a task with two held starts of its generation, neither stale, and HeldReleaseFix's close still releases every held
  start there (`Twin.inv_two_held_starts`), since two held starts of one task record one agent and the later never
  starts while the earlier stands (`HeldRelease.waitAgentOf_twin`, `not_ready_of_twin`; the same argument
  `agentAvailable_blocked` makes in `ProgressHeldBlocked.lean`).
-/

namespace Workflow
namespace Progress
namespace HeldBridge

open Close

/-- `HeldRelease.gives` leaves the state the hand-off acts leave. -/
theorem gives_fst («at» : Core.Time) : ∀ (o : State × List Effect) (hs : List Owe),
    (HeldRelease.gives o «at» hs).1 = runActs step o.1 (handActs «at» hs)
  | o, [] => rfl
  | o, h :: hs => by
    rw [HeldRelease.gives, gives_fst «at» _ hs]
    simp only [handActs, List.flatMap_cons, runActs, List.foldl_append]
    rfl

/-- **Guarantee 1's close is HeldReleaseFix's close, then the `AgentAvailable` apply's own end.** Under the close's
contract the acts before the `AgentAvailable` are the engine's writes, with no hand-off among them, then the hand-offs
`hs`; the state the close leaves before `post` is `HeldRelease.closeFact` of the same writes and hand-offs (the
generation the hand-on reads is the settle's: the acts keep it, `MidKeeps.generation`). -/
theorem close_eq_heldRelease (s : State) («at» : Core.Time) (mid post : List Act)
    (hM : CloseOK step «at» mid post s) :
    ∃ writes hs, mid = writes ++ handActs «at» hs ∧ (∀ a ∈ writes, NotHandOff a) ∧
      closeFact step s «at» mid post =
        runActs step (HeldRelease.closeFact s «at» (fun x => runActs step x writes) hs).1 post := by
  have h2 := hM.2
  obtain ⟨-, hpost⟩ := acts_final mid _ [] h2
  have hO : HandOrder «at» mid := acts_final post _ [] hpost
  obtain ⟨writes, hs, he, hw⟩ := hO.split
  refine ⟨writes, hs, he, hw, ?_⟩
  have hgen := (mid_keeps (fun _ _ h => h) _ mid _ [] h2).generation
  have hg : (HeldRelease.gives (HeldRelease.settled s «at» fun x => runActs step x writes) «at» hs).1 =
      runActs step (step s (NewSettle «at»)).1 mid := by
    rw [gives_fst, he]
    simp only [HeldRelease.settled, runActs, List.foldl_append]
  simp only [HeldRelease.closeFact, HeldRelease.handOn, HeldRelease.handed]
  rw [hg, hgen]
  rfl

/-- **`WaitersRunNothing` holds in every state `Inv` admits**: each running step names a task that waits for nothing at
a step or for its join (`Occupants`), and the first task of that id is it (the ids are distinct). -/
theorem waitersRunNothing_of_inv {s : State} (hI : Inv s) : HeldRelease.WaitersRunNothing s :=
  Progress.waitersRunNothing_of_inv hI

/-- The progress invariant supplies the held release contract on states produced by the Go writers and their
projection, not by loader refusals. `rememberRunningAgent` (`core/workflow/agent_wait.go`) and `PlaceAgents`
(`record/record_running.go`) read the planned agent at the member's place. `enterMember`, `waitMember`, `startMemberWait`, and
`handGroup` (`core/workflow/group.go`) keep one wait per member, separate that wait from an owed start, and use no
task-wide agent wait for the group. `RunningColumn` and `stepsColumn` (`pods/pods.go`) order occupants by task and place. -/
theorem loadContract_of_inv {s : State} (hI : Inv s) : HeldRelease.LoadContract s :=
  Progress.loadContract_of_inv hI

namespace Twin

open HeldChain.EH

/-- `EH.s` with a second held start of `t` (episode 3), at the same place: neither stale. -/
def s2 : State := { s with agentWaiters := s.agentWaiters ++ [waitOf t stepT 3] }

/-- **The premise really dropped**: `Inv` admits a task with two held starts of its generation, neither stale, and the
restated `close_releases_held` still applies there: `Inv` supplies the ownership and wait clauses, and the only
occupant is of a task in no group. At the close of a fact over `s2` no held start is left that may start. -/
theorem inv_two_held_starts :
    Inv s2 ∧ (∃ w ∈ s2.agentWaiters, ∃ u ∈ s2.agentWaiters, w ≠ u ∧ w.task = u.task ∧
      Workflow.staleWait s2 w = "" ∧ Workflow.staleWait s2 u = "") ∧
      HeldRelease.LoadContract s2 ∧
      ∀ («at» : Core.Time) (mid : State → State) (hs : List Owe),
        (HeldRelease.handed s2 «at» mid hs).1.lingers = false →
        HeldRelease.LoadContract (HeldRelease.handed s2 «at» mid hs).1 →
        ∀ j, ¬ StartReady (HeldRelease.closeFact s2 «at» mid hs).1 j := by
  have hI : Inv s2 := by inv_dec (fun _ => 0)
  exact ⟨hI, ⟨s2.agentWaiters.getD 1 default, by decide +kernel, s2.agentWaiters.getD 2 default, by decide +kernel,
      by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel⟩,
    loadContract_of_inv hI, fun «at» mid hs => HeldRelease.close_releases_held s2 «at» mid hs⟩

end Twin

namespace ReplacedMemberBlocker

open HeldRelease.GroupOccupantReplaced

def base (agent : String) : State :=
  { before with
    runningAgents := [{ task := "b", place := 3, agent, claimAgent := "c", childrenHeld := false }],
    runs := [{ (default : Run) with task := "b", place := 2, role := Tester, claim := "t", entry := 1, given := true }],
    openRuns := [
      { generation := 3, task := "b", place := 2, role := Tester, claim := "t", entry := 1, retroOpen := false }] }

def available : Event := NewAgentAvailable 200 3

/-- Replacing a member's incorrect logical agent removes the only blocker after the hand-on passes that wait. -/
theorem witness :
    InvAt [] (base "x") ∧ ¬ HeldRelease.MemberAgentsMatch (base "x") ∧
    ¬ StartReady (base "x") 0 ∧ StartReady (base "x") 1 ∧
    ((step (base "x") available).1.agentWaiters.map (·.episode)) = [1] ∧
    StartReady (step (base "x") available).1 0 := by
  have hc : ContractBase (base "x") := by
    unfold ContractBase
    refine ⟨?_, ?_, ?_, ⟨fun _ => 0, ?_⟩, ?_⟩ <;> decide +kernel
  exact ⟨⟨hc, by decide +kernel, by decide +kernel, by decide +kernel⟩, by decide +kernel,
    by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel⟩

/-- Correcting only the occupant's logical agent lets the first wait start at its turn. -/
theorem control :
    Inv (base "y") ∧ HeldRelease.LoadContract (base "y") ∧ StartReady (base "y") 0 ∧
    (step (base "y") available).1.agentWaiters = [] := by
  exact ⟨by inv_dec (fun _ => 0), by decide +kernel, by decide +kernel, by decide +kernel⟩

theorem refutes : ¬ (∀ s, InvAt [] s → ∀ j, ¬ StartReady (step s available).1 j) := by
  intro keep
  exact keep (base "x") witness.1 0 witness.2.2.2.2.2

end ReplacedMemberBlocker

namespace HeldMemberOccupant

def targetStep : LineStep :=
  { (default : LineStep) with phase := Implementing, role := Implementer, claim := "legacy", implements := true }

def target : Task :=
  { (default : Task) with id := "a", state := TaskRunning, «at» := 1, wait := WaitAgent, line := [targetStep] }

def targetWait : AgentWaiter :=
  { (default : AgentWaiter) with
    task := "a", generation := 3, place := 1, role := Implementer, claim := "legacy",
    claimAgent := "legacy", episode := 6, start := HeldRelease.Witness.startOf "a" "legacy" }

/-- The joined member's occupant has the right planned agent but its old claim is marked held by children. -/
def before (held : Bool) : State :=
  let s := ReplacedMemberBlocker.base "y"
  { s with
    lastEffect := 6,
    tasks := [target, s.tasks.getD 1 default],
    runningAgents := if held then
      [{ task := "b", place := 3, agent := "y", claimAgent := "legacy", childrenHeld := true }] else [],
    agentWaiters := [HeldRelease.GroupOccupantReplaced.later, targetWait] }

def result (held : Bool) : State := (step (before held) ReplacedMemberBlocker.available).1

/-- Starting the earlier member exposes its saved claim, despite the later wait having no initial blocker. -/
theorem witness :
    Contract (before true) ∧ NoHolds { before true with runningAgents := [] } ∧
    Ledger [] (before true) ∧ Occupants (before true) ∧ ¬ NoHolds (before true) ∧
    HeldRelease.LoadContract (before true) ∧ HeldStart (before true) target 1 ∧
    (∀ a, ¬ OccupantHolds (before true) 1 a) ∧ (∀ j, ¬ EarlierHolds (before true) 1 j) ∧
    ((result true).tasks.getD 0 default).wait = WaitAgent := by
  refine ⟨by contract_dec (fun _ => 0), by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel,
    by decide +kernel, by decide +kernel, ?_, ?_, by decide +kernel⟩
  · intro a ha
    have he : a = { task := "b", place := 3, agent := "y", claimAgent := "legacy", childrenHeld := true } := by
      simpa [before] using ha.1
    subst a
    exact (by decide : true ≠ false) ha.2.2.1
  · intro j hj
    have he : j = 0 := by have h := hj.1; omega
    subst j
    exact absurd hj (by decide +kernel)

/-- Removing the held occupant restores the match between the earlier wait's saved names and its release. -/
theorem control :
    Inv (before false) ∧ HeldRelease.LoadContract (before false) ∧
    ((result false).tasks.getD 0 default).wait = "" := by
  exact ⟨by inv_dec (fun _ => 0), by decide +kernel, by decide +kernel⟩

end HeldMemberOccupant

/-- info: 'Workflow.Progress.HeldBridge.close_eq_heldRelease' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms close_eq_heldRelease
/-- info: 'Workflow.Progress.HeldBridge.waitersRunNothing_of_inv' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms waitersRunNothing_of_inv
/-- info: 'Workflow.Progress.HeldBridge.Twin.inv_two_held_starts' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Twin.inv_two_held_starts
/-- info: 'Workflow.Progress.HeldBridge.loadContract_of_inv' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms loadContract_of_inv
/--
info: 'Workflow.Progress.HeldBridge.ReplacedMemberBlocker.witness' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms ReplacedMemberBlocker.witness
/--
info: 'Workflow.Progress.HeldBridge.ReplacedMemberBlocker.control' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms ReplacedMemberBlocker.control
/--
info: 'Workflow.Progress.HeldBridge.ReplacedMemberBlocker.refutes' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms ReplacedMemberBlocker.refutes
/--
info: 'Workflow.Progress.HeldBridge.HeldMemberOccupant.witness' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms HeldMemberOccupant.witness
/--
info: 'Workflow.Progress.HeldBridge.HeldMemberOccupant.control' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms HeldMemberOccupant.control

end HeldBridge
end Progress
end Workflow

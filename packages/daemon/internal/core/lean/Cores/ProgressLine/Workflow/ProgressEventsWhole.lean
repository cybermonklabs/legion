import Cores.ProgressLine.Workflow.ProgressAvailable
import Cores.ProgressLine.Workflow.ProgressEntryMoves
import Cores.ProgressLine.Workflow.ProgressAttestPass

namespace ProgressLine
open _root_.Workflow

/-!
# An agent's hand-on, a work point and a hand-off keep the invariant within a fact

INFRA-6532. The parts of `ProgressEvents.lean`, `ProgressSettle.lean` and `ProgressAvailable.lean`, each reduced to
what a move keeps, instantiated with `ProgressEntry`'s move lemmas (and `ProgressReport`'s settle of the attestations):
a pull request (`moveOn_keeps`), a `Settle` (`settleAttestations_keeps`, `returnInput_keeps`, `rejoinAttester_keeps`), an agent's hand-on and a work point (the release enters the start as
the release of a wait enters it, `enterReady_agent_keeps`), and a hand-off (the free branch ends the task's wait,
`putTask_keeps`, then `enterReady_agent_keeps`; or `waitAgent_keeps` after the withdrawal of the owes and of the
occupant).
-/

namespace Workflow.ProgressEventsWhole

open Workflow Progress ProgressEntry ProgressSettle ProgressEvents ProgressAvailable

/-! ## An agent's hand-on -/

theorem releaseFree_keeps {P : List (String × Int64)} {st : Stepping} {i : Nat} (hb : ProgressEntry.Keeps P st)
    (hval : invalidAgentWait st.s (heldW st i) = "") (hready : agentWaitReady st.s i = true)
    (_hh : (heldHold st i).1 = false) : ProgressEntry.Keeps P (releaseFree st i) := by sorry

theorem releasesKeep : ReleasesKeep := by sorry

theorem eventKeeps_agentAvailable : EventKeeps step EventAgentAvailable := by sorry

theorem eventKeeps_workPoint : EventKeeps step EventWorkPoint := by sorry

/-! ## A hand-off -/

theorem filter_keeps {P : List (String × Int64)} {start : Owe} {t : Task} (hid : t.id = start.task)
    {x : String × Int64} (hx : x ∈ (t.id, t.«at») :: P) (hne : x.1 ≠ t.id) :
    x ∈ P.filter fun p => !(p.1 == start.task && p.2 == start.place) := by sorry

theorem eventKeeps_awaitAgent : EventKeeps step EventAwaitAgent := by sorry

/-! ## A pull request -/

theorem eventKeeps_pullRequest : EventKeeps step EventPullRequest := by sorry

/-! ## `Settle` -/

theorem eventKeeps_settle : EventKeeps step EventSettle := by sorry

end Workflow.ProgressEventsWhole

end ProgressLine

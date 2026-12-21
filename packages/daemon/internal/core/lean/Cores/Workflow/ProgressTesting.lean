import Cores.Workflow.ProgressReport
import Cores.Workflow.TestingFrame

/-!
# The `testing` event keeps the invariant within a fact (`eventKeeps_testing`)

The `testing` event (`testingEvent`) decides each tester's report that waits on the check states, settles the
attestations where a decision moved a task, and drops a wait's pending bound. Each write of a decision keeps the
invariant as a report's do (`ProgressReport.testingKeeps_of`), so the event keeps it
(`TestingFrame.testingEvent_keeps`).
-/

namespace Workflow.ProgressTesting

open Workflow Progress

theorem step_testing {s : State} {e : Event} (hk : e.kind = EventTesting) :
    step s e = testingEvent s e.«at» e.testing := by
  simp [step, hk, EventReport, EventDelivered, EventPullRequest, EventAgentAvailable, EventAwaitAgent, EventSettle,
    EventSettleStart, EventWorkPoint, EventTesting]

/-- **A `testing` event keeps the invariant within a fact.** -/
theorem eventKeeps_testing : EventKeeps step EventTesting := by
  intro e s P hk h _ hid
  rw [step_testing hk] at hid ⊢
  have hpend : pendAfter P e = P := by simp [pendAfter, hk, EventAwaitAgent, EventSettleStart, EventTesting]
  rw [hpend]
  exact TestingFrame.testingEvent_keeps (ProgressEntry.Keeps P) (fun out => IdsPositive out.2 → InvAt P out.1) s
    e.«at» e.testing (ProgressEntry.Keeps.start h)
    (fun st ti _ => ProgressReport.testingKeeps_of ProgressReport.parts P st ti)
    (fun st hK => ProgressReport.settleAttestations_keeps st hK)
    (fun _ _ hK => hK.frame (by constructor <;> rfl) (ProgressEntry.grows_of_eq rfl rfl))
    (fun _ hK hp => ProgressEntry.Keeps.invAt hK hp) hid

end Workflow.ProgressTesting

/-- info: 'Workflow.ProgressTesting.eventKeeps_testing' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.ProgressTesting.eventKeeps_testing

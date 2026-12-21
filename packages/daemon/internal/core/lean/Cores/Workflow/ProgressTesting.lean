import Cores.Workflow.ProgressReport
import Cores.Workflow.TestingFrame

/-!
# The `testing` event keeps the invariant within a fact (`eventKeeps_testing`)

The `testing` event (`testingEvent`) decides each tester's report that waits on the check states, settles the
attestations where a decision moved a task, and drops a wait's pending bound. Each write of a decision keeps every
field the invariant reads but the moved task's (`testing_keeps`: the notices and asks it emits, its told marks, its
pending bounds, the tester's evidence and the time a task moved), and its move on or back is `moveOn` or `returnWork`
of a task that runs at a step (`TestingRules.Waits`), whose return goes to a place before its own that the walk takes
(`namedReturn`), as a report's (`ProgressReport.parts`). So the event keeps the invariant (`TestingFrame.testingEvent_keeps`).
-/

namespace Workflow.ProgressTesting

open Workflow Progress TestingRules

/-- Each write of the testing decision of the task at `ti` keeps the invariant within a fact. -/
theorem testing_keeps (P : List (String × Int64)) (st : Stepping) (ti : Nat) :
    TestingFrame.Keeps (ProgressEntry.Keeps P) st ti where
  emit := fun _ f _ h => ProgressReport.keeps_emit h f
  told := fun _ _ h => h.frame (by constructor <;> rfl) (ProgressEntry.grows_of_eq rfl rfl)
  bounds := fun _ _ h => h.frame (by constructor <;> rfl) (ProgressEntry.grows_of_eq rfl rfl)
  evidence := fun q row entry fails _ h => by
    obtain ⟨E, hE⟩ := TestingFrame.settleTesterEvidence_eq q ti row entry fails
    rw [hE]
    exact h.frame (by constructor <;> rfl) (ProgressEntry.grows_of_eq rfl rfl)
  movedAt := fun _ _ h => h.frame (by constructor <;> rfl) (ProgressEntry.grows_of_eq rfl rfl)
  moveOn := fun q c n w hq hW h => by
    have hlt := TestingFrame.waits_lt hW
    obtain ⟨hok, hrun, -⟩ := hW
    rw [← hq] at hlt hok hrun
    exact ProgressReport.parts.moveOn P q ti c n w h hlt hrun hok
  returnWork := fun q rt c reason n w hq hW hr h => by
    have hlt := TestingFrame.waits_lt hW
    obtain ⟨hok, hrun, -⟩ := hW
    rw [← hq] at hlt hok hrun
    exact ProgressReport.parts.returnWork P q ti rt c reason n w h hlt hrun hok
      (fun hp => ProgressReport.stepAt_before hok hp (ProgressReport.returnRefusal_lt _ _ _ _ _ (hr hp)))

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
    e.«at» e.testing (ProgressEntry.Keeps.start h) (fun st ti _ => testing_keeps P st ti)
    (fun st hK => ProgressReport.settleAttestations_keeps st hK)
    (fun _ _ hK => hK.frame (by constructor <;> rfl) (ProgressEntry.grows_of_eq rfl rfl))
    (fun _ hK hp => ProgressEntry.Keeps.invAt hK hp) hid

end Workflow.ProgressTesting

/-- info: 'Workflow.ProgressTesting.eventKeeps_testing' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.ProgressTesting.eventKeeps_testing

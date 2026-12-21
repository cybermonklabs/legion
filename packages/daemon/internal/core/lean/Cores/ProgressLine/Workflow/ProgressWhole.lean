import Cores.ProgressLine.Workflow.Progress

namespace ProgressLine
open _root_.Workflow

/-!
# Progress over every fact and every run, from its three parts

`fact_keeps_progress_of` puts the parts of `Progress.lean` together for any step function: every event keeps the
invariant within a fact (`AllEventsKeep`), every write of the engine does (`WriteKeeps`), and the close leaves a next
move for each open task (`CloseProgress`). The close (`closeFact`, `Fact.lean`) is the `Settle`, the engine's acts at
the end of its apply and the hand-offs they queued, `AgentAvailable` (the order of LEGION's fix of the held start), then
that apply's own end (`AvailAct`); its acts meet the same contract as a fact's. `run_keeps_progress_of` carries it over
a run of facts.
-/

namespace Workflow
namespace Progress

/-- Every event keeps the invariant within a fact, wherever its contract holds. -/
def AllEventsKeep (stepFn : State → Event → State × List Effect) : Prop :=
  ∀ (e : Event) (s : State) (P : List (String × Int64)), InvAt P s → EventOK s e →
    IdsPositive (stepFn s e).2 → InvAt (pendAfter P e) (stepFn s e).1

/-- The close leaves a next move for each open task of an issue that wants agents, from a state that keeps the
invariant to one that keeps it. -/
def CloseProgress (stepFn : State → Event → State × List Effect) : Prop :=
  ∀ (reaches : Notice → Prop) (s : State) («at» : Core.Time) (mid post : List Act), Inv s →
    Inv (closeFact stepFn s «at» mid post) → CloseOK stepFn «at» mid post s →
    (∀ t ∈ (closeFact stepFn s «at» mid post).tasks, ∀ n,
      NoticeOwed (closeFact stepFn s «at» mid post) t n → reaches n) →
    Progressing reaches (closeFact stepFn s «at» mid post)

theorem inv_iff_invAt (s : State) : Inv s ↔ InvAt [] s := by sorry

theorem eventOK_settle (s : State) («at» : Core.Time) : EventOK s (NewSettle «at») := by sorry

theorem eventOK_agentAvailable (s : State) («at» : Core.Time) (g : Int64) : EventOK s (NewAgentAvailable «at» g) := by sorry

theorem pendAfter_settle («at» : Core.Time) : pendAfter [] (NewSettle «at») = [] := by sorry

theorem pendAfter_agentAvailable («at» : Core.Time) (g : Int64) : pendAfter [] (NewAgentAvailable «at» g) = [] := by sorry

/-- Acts that meet the contract on acts keep the invariant, and end with no start owed and `final` of their result. -/
theorem acts_keep {stepFn : State → Event → State × List Effect} (hE : AllEventsKeep stepFn) (hW : WriteKeeps)
    {guard : State → Act → Prop} {final : State → Prop} :
    ∀ (acts : List Act) (s : State) (P : List (String × Int64)), InvAt P s → ActsOK stepFn guard final s P acts →
      Inv (runActs stepFn s acts) ∧ final (runActs stepFn s acts)
  := by sorry

/-- The close keeps the invariant before the acts after its `AgentAvailable`: its `Settle`, the engine's acts inside it,
and its `AgentAvailable`. -/
theorem avail_inv {stepFn : State → Event → State × List Effect} (hE : AllEventsKeep stepFn) (hW : WriteKeeps)
    (s : State) («at» : Core.Time) (mid post : List Act) (h : Inv s) (hC : CloseOK stepFn «at» mid post s) :
    Inv (availOf stepFn s «at» mid) ∧
      ActsOK stepFn AvailAct (fun _ => True) (availOf stepFn s «at» mid) [] post := by sorry

/-- The close keeps the invariant: its `Settle`, the engine's acts inside it, its `AgentAvailable`, and the acts after
it (`AvailAct`). -/
theorem close_inv {stepFn : State → Event → State × List Effect} (hE : AllEventsKeep stepFn) (hW : WriteKeeps)
    (s : State) («at» : Core.Time) (mid post : List Act) (h : Inv s) (hC : CloseOK stepFn «at» mid post s) :
    Inv (closeFact stepFn s «at» mid post) := by sorry

/-- **Progress over a fact**, from its three parts, for any step function. -/
theorem fact_keeps_progress_of {stepFn : State → Event → State × List Effect} (hE : AllEventsKeep stepFn)
    (hW : WriteKeeps) (hC : CloseProgress stepFn) : FactKeepsProgress stepFn := by sorry

/-- **Progress over a run**, from progress over a fact. -/
theorem run_keeps_progress_of {stepFn : State → Event → State × List Effect} (hF : FactKeepsProgress stepFn) :
    RunKeepsProgress stepFn := by sorry

/-- The copy's `step` keeps the invariant at every event where it keeps it at each kind the step reads; any other event
changes nothing (`Step.lean:928-939`). -/
theorem allEventsKeep_step (hR : EventKeeps step EventReport) (hD : EventKeeps step EventDelivered)
    (hP : EventKeeps step EventPullRequest) (hA : EventKeeps step EventAgentAvailable)
    (hW : EventKeeps step EventAwaitAgent) (hS : EventKeeps step EventSettle)
    (hT : EventKeeps step EventSettleStart) (hO : EventKeeps step EventWorkPoint) : AllEventsKeep step := by sorry

end Progress
end Workflow


end ProgressLine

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

theorem inv_iff_invAt (s : State) : Inv s ↔ InvAt [] s := Iff.rfl

theorem eventOK_settle (s : State) («at» : Core.Time) : EventOK s (NewSettle «at») := by
  unfold EventOK
  simp [NewSettle, EventSettle, EventAwaitAgent, EventDelivered, EventReport, EventPullRequest]

theorem eventOK_agentAvailable (s : State) («at» : Core.Time) (g : Int64) : EventOK s (NewAgentAvailable «at» g) := by
  unfold EventOK
  simp [NewAgentAvailable, EventAgentAvailable, EventAwaitAgent, EventDelivered, EventReport, EventPullRequest]

theorem pendAfter_settle («at» : Core.Time) : pendAfter [] (NewSettle «at») = [] := by
  simp [pendAfter, NewSettle, EventSettle, EventAwaitAgent, EventSettleStart]

theorem pendAfter_agentAvailable («at» : Core.Time) (g : Int64) : pendAfter [] (NewAgentAvailable «at» g) = [] := by
  simp [pendAfter, NewAgentAvailable, EventAgentAvailable, EventAwaitAgent, EventSettleStart]

/-- Acts that meet the contract on acts keep the invariant, and end with no start owed and `final` of their result. -/
theorem acts_keep {stepFn : State → Event → State × List Effect} (hE : AllEventsKeep stepFn) (hW : WriteKeeps)
    {guard : State → Act → Prop} {final : State → Prop} :
    ∀ (acts : List Act) (s : State) (P : List (String × Int64)), InvAt P s → ActsOK stepFn guard final s P acts →
      Inv (runActs stepFn s acts) ∧ final (runActs stepFn s acts)
  | [], s, P, h, hF => by
    obtain ⟨hP, hf⟩ := hF
    subst hP
    exact ⟨h, hf⟩
  | .event e :: acts, s, P, h, hF => by
    obtain ⟨-, hok, hid, hF⟩ := hF
    exact acts_keep hE hW acts (stepFn s e).1 (pendAfter P e) (hE e s P h hok hid) hF
  | .write s' :: acts, s, P, h, hF => by
    obtain ⟨-, Q, R, hw, hc, hn, ho, hF⟩ := hF
    exact acts_keep hE hW acts s' ((P ++ Q).filter fun p => p ∉ R) (hW s s' P Q R h hw hc hn ho) hF

/-- The close keeps the invariant before the acts after its `AgentAvailable`: its `Settle`, the engine's acts inside it,
and its `AgentAvailable`. -/
theorem avail_inv {stepFn : State → Event → State × List Effect} (hE : AllEventsKeep stepFn) (hW : WriteKeeps)
    (s : State) («at» : Core.Time) (mid post : List Act) (h : Inv s) (hC : CloseOK stepFn «at» mid post s) :
    Inv (availOf stepFn s «at» mid) ∧
      ActsOK stepFn AvailAct (fun _ => True) (availOf stepFn s «at» mid) [] post := by
  obtain ⟨h1, hM⟩ := hC
  have a1 := hE (NewSettle «at») s [] h (eventOK_settle s «at») h1
  rw [pendAfter_settle] at a1
  obtain ⟨a2, h2, hpost⟩ := acts_keep hE hW mid _ [] a1 hM
  have a3 := hE (NewAgentAvailable «at» (stepFn s (NewSettle «at»)).1.generation) _ [] a2
    (eventOK_agentAvailable _ _ _) h2
  rw [pendAfter_agentAvailable] at a3
  exact ⟨a3, hpost⟩

/-- The close keeps the invariant: its `Settle`, the engine's acts inside it, its `AgentAvailable`, and the acts after
it (`AvailAct`). -/
theorem close_inv {stepFn : State → Event → State × List Effect} (hE : AllEventsKeep stepFn) (hW : WriteKeeps)
    (s : State) («at» : Core.Time) (mid post : List Act) (h : Inv s) (hC : CloseOK stepFn «at» mid post s) :
    Inv (closeFact stepFn s «at» mid post) := by
  obtain ⟨a3, hpost⟩ := avail_inv hE hW s «at» mid post h hC
  exact (acts_keep hE hW post _ [] a3 hpost).1

/-- **Progress over a fact**, from its three parts, for any step function. -/
theorem fact_keeps_progress_of {stepFn : State → Event → State × List Effect} (hE : AllEventsKeep stepFn)
    (hW : WriteKeeps) (hC : CloseProgress stepFn) : FactKeepsProgress stepFn := by
  intro reaches s acts «at» mid post h hF hR
  obtain ⟨h', hc⟩ := acts_keep hE hW acts s [] h hF
  have hI := close_inv hE hW (runActs stepFn s acts) «at» mid post h' hc
  exact ⟨hI, hC reaches (runActs stepFn s acts) «at» mid post h' hI hc hR⟩

/-- **Progress over a run**, from progress over a fact. -/
theorem run_keeps_progress_of {stepFn : State → Event → State × List Effect} (hF : FactKeepsProgress stepFn) :
    RunKeepsProgress stepFn := by
  have keep : ∀ (reaches : Notice → Prop) (facts : List (List Act × Core.Time × List Act × List Act)) (s : State),
      Inv s →
      FactsOK stepFn s facts → ∀ k, k ≤ facts.length →
        Inv (runFacts stepFn s (facts.take k)) ∧
          (0 < k → (∀ t ∈ (runFacts stepFn s (facts.take k)).tasks, ∀ n,
            NoticeOwed (runFacts stepFn s (facts.take k)) t n → reaches n) →
            Progressing reaches (runFacts stepFn s (facts.take k))) := by
    intro reaches facts
    induction facts with
    | nil =>
      intro s h _ k hk
      have : k = 0 := by simpa using hk
      subst this
      exact ⟨h, fun h0 => absurd h0 (Nat.lt_irrefl 0)⟩
    | cons f facts ih =>
      intro s h hok k hk
      obtain ⟨acts, «at», mid, post⟩ := f
      obtain ⟨hF1, hrest⟩ := hok
      cases k with
      | zero => exact ⟨h, fun h0 => absurd h0 (Nat.lt_irrefl 0)⟩
      | succ k =>
        have hk' : k ≤ facts.length := by simpa using hk
        have step1 : Inv (factOf stepFn s acts «at» mid post) :=
          (hF (fun _ => True) s acts «at» mid post h hF1 (fun _ _ _ _ => trivial)).1
        obtain ⟨hI, hP⟩ := ih (factOf stepFn s acts «at» mid post) step1 hrest k hk'
        refine ⟨by simpa [runFacts] using hI, fun _ hR => ?_⟩
        cases k with
        | zero =>
          have := (hF reaches s acts «at» mid post h hF1 (by simpa [runFacts] using hR)).2
          simpa [runFacts] using this
        | succ k =>
          simpa [runFacts] using hP (Nat.succ_pos k) (by simpa [runFacts] using hR)
  intro reaches s facts h hok k hk hle hR
  exact ((keep reaches facts s h hok k hle).2 hk hR)

/-- The copy's `step` keeps the invariant at every event where it keeps it at each kind the step reads; any other event
changes nothing (`Step.lean:928-939`). -/
theorem allEventsKeep_step (hR : EventKeeps step EventReport) (hD : EventKeeps step EventDelivered)
    (hP : EventKeeps step EventPullRequest) (hA : EventKeeps step EventAgentAvailable)
    (hW : EventKeeps step EventAwaitAgent) (hS : EventKeeps step EventSettle)
    (hT : EventKeeps step EventSettleStart) (hO : EventKeeps step EventWorkPoint) : AllEventsKeep step := by
  intro e s P h hok hid
  by_cases k1 : e.kind = EventReport
  · exact hR e s P k1 h hok hid
  by_cases k2 : e.kind = EventDelivered
  · exact hD e s P k2 h hok hid
  by_cases k3 : e.kind = EventPullRequest
  · exact hP e s P k3 h hok hid
  by_cases k4 : e.kind = EventAgentAvailable
  · exact hA e s P k4 h hok hid
  by_cases k5 : e.kind = EventAwaitAgent
  · exact hW e s P k5 h hok hid
  by_cases k6 : e.kind = EventSettle
  · exact hS e s P k6 h hok hid
  by_cases k7 : e.kind = EventSettleStart
  · exact hT e s P k7 h hok hid
  by_cases k8 : e.kind = EventWorkPoint
  · exact hO e s P k8 h hok hid
  have hstep : step s e = (s, []) := by
    unfold step
    simp [k1, k2, k3, k4, k5, k6, k7, k8]
  have hpend : pendAfter P e = P := by simp [pendAfter, k5, k7]
  rw [hstep, hpend]
  exact h

end Progress
end Workflow

/-- info: 'ProgressLine.Workflow.Progress.fact_keeps_progress_of' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms _root_.ProgressLine.Workflow.Progress.fact_keeps_progress_of
/-- info: 'ProgressLine.Workflow.Progress.run_keeps_progress_of' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms _root_.ProgressLine.Workflow.Progress.run_keeps_progress_of
/-- info: 'ProgressLine.Workflow.Progress.allEventsKeep_step' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms _root_.ProgressLine.Workflow.Progress.allEventsKeep_step

end ProgressLine

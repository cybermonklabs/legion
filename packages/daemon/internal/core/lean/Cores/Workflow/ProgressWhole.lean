import Cores.Workflow.Progress

/-!
# The invariant over a fact's acts and its close, for any step function

The parts of guarantee 1 (`ProgressStated.lean`) that read no `Kept`: every event keeps the invariant within a fact
(`AllEventsKeep`, and `allEventsKeep_step` for the copy's `step` from each kind it reads), so with every write of the
engine (`WriteKeeps`) a fact's acts keep it (`acts_keep`), and so does its close (`close_inv`): the `Settle`, the
engine's acts at the end of its apply and every hand-off they queued (`mid`), `AgentAvailable` with no start owed, then
the engine's acts after it (`post`; `closeFact`, `Fact.lean`), whose acts meet the same contract as a fact's.
`CloseProgress` is the close's next move without `Kept`, which `ProgressCloseCx` refutes; the guarantee's close part is
`Close.CloseProgressKept` (`ProgressCloseWhole.lean`), and `ProgressFact.lean` puts the parts together.
-/

namespace Workflow
namespace Progress

/-- Every event keeps the invariant within a fact, wherever its contract holds. -/
def AllEventsKeep (stepFn : State → Event → State × List Effect) : Prop :=
  ∀ (e : Event) (s : State) (P : List (String × Int64)), InvAt P s → EventOK s e →
    IdsPositive (stepFn s e).2 → InvAt (pendAfter P e) (stepFn s e).1

/-- An event keeps the joined-start and children-wait-owner conditions alongside the event-local invariant. -/
def MemberEventsKeep (stepFn : State → Event → State × List Effect) : Prop :=
  ∀ (e : Event) (s : State) (P : List (String × Int64)), InvAt P s →
    (MemberContract s ∧ HeldRelease.ChildrenWaitOwnerAwaits s) →
    IdsPositive (stepFn s e).2 →
    MemberContract (stepFn s e).1 ∧ HeldRelease.ChildrenWaitOwnerAwaits (stepFn s e).1

/-- The close leaves a next move for each open task of an issue that wants agents, from a state that keeps the
invariant to one that keeps it, where the state its `AgentAvailable` reads keeps it too (`close_inv_mid`). -/
def CloseProgress (stepFn : State → Event → State × List Effect) : Prop :=
  ∀ (reaches : Notice → Prop) (s : State) («at» : Core.Time) (mid post : List Act), Inv s →
    Inv (runActs stepFn (stepFn s (NewSettle «at»)).1 mid) →
    Inv (closeFact stepFn s «at» mid post) → CloseOK stepFn «at» mid post s →
    (∀ t n, NoticeOwed (closeFact stepFn s «at» mid post) t n → reaches n) →
    Progressing reaches (closeFact stepFn s «at» mid post)

theorem eventOK_settle (s : State) («at» : Core.Time) : EventOK s (NewSettle «at») := by
  unfold EventOK
  simp [NewSettle, EventSettle, EventAwaitAgent, EventDelivered, EventReport, EventPullRequest]

theorem eventOK_agentAvailable (s : State) («at» : Core.Time) (g : Int64) : EventOK s (NewAgentAvailable «at» g) := by
  unfold EventOK
  simp [NewAgentAvailable, EventAgentAvailable, EventAwaitAgent, EventDelivered, EventReport, EventPullRequest]

theorem pendAfter_settle («at» : Core.Time) : pendAfter [] (NewSettle «at») = [] := by
  simp [pendAfter, NewSettle, EventSettle, EventAwaitAgent, EventSettleStart]

theorem pendAfter_agentAvailable (P : List (String × Int64)) («at» : Core.Time) (g : Int64) :
    pendAfter P (NewAgentAvailable «at» g) = P := by
  simp [pendAfter, NewAgentAvailable, EventAgentAvailable, EventAwaitAgent, EventSettleStart]

/-- Acts that meet the contract on acts keep the invariant, and end with no start owed and `final` of their result. -/
theorem acts_keep {stepFn : State → Event → State × List Effect} (hE : AllEventsKeep stepFn)
    (hME : MemberEventsKeep stepFn) (hW : WriteKeeps) {guard : State → Act → Prop} {final : State → Prop} :
    ∀ (acts : List Act) (s : State) (P : List (String × Int64)), InvAt P s →
      (MemberContract s ∧ HeldRelease.ChildrenWaitOwnerAwaits s) →
      ActsOK stepFn guard final s P acts → Inv (runActs stepFn s acts) ∧ final (runActs stepFn s acts)
  | [], s, P, h, hm, hF => by
    obtain ⟨hP, hf⟩ := hF
    subst hP
    exact ⟨h.withMembers hm.1 hm.2, hf⟩
  | .event e :: acts, s, P, h, hm, hF => by
    obtain ⟨-, hok, hid, hF⟩ := hF
    exact acts_keep hE hME hW acts (stepFn s e).1 (pendAfter P e) (hE e s P h hok hid) (hME e s P h hm hid) hF
  | .write s' :: acts, s, P, h, _, hF => by
    obtain ⟨-, Q, R, hw, hc, hn, ho, hF⟩ := hF
    exact acts_keep hE hME hW acts s' ((P ++ Q).filter fun p => p ∉ R) (hW s s' P Q R h hw hc.base hn ho)
      ⟨hc.members, hc.loadTasks.2.2⟩ hF

/-- The state the close's `AgentAvailable` reads keeps the invariant: the `Settle`, then the engine's acts before it,
which give every start they owe. -/
theorem close_inv_mid {stepFn : State → Event → State × List Effect} (hE : AllEventsKeep stepFn)
    (hME : MemberEventsKeep stepFn) (hW : WriteKeeps)
    (s : State) («at» : Core.Time) (mid post : List Act) (h : Inv s) (hC : CloseOK stepFn «at» mid post s) :
    Inv (runActs stepFn (stepFn s (NewSettle «at»)).1 mid) := by
  obtain ⟨h1, hM⟩ := hC
  have a1 := hE (NewSettle «at») s [] h.base (eventOK_settle s «at») h1
  have am := hME (NewSettle «at») s [] h.base ⟨h.1.members, h.1.loadTasks.2.2⟩ h1
  rw [pendAfter_settle] at a1
  exact (acts_keep hE hME hW mid _ [] a1 am hM).1

/-- The close keeps the invariant: its `Settle`, the engine's acts before its `AgentAvailable`, which give every start they
owe (`InvAt` between them, `Inv` at their end), the `AgentAvailable`, and the engine's acts after it. -/
theorem close_inv {stepFn : State → Event → State × List Effect} (hE : AllEventsKeep stepFn)
    (hME : MemberEventsKeep stepFn) (hW : WriteKeeps)
    (s : State) («at» : Core.Time) (mid post : List Act) (h : Inv s) (hC : CloseOK stepFn «at» mid post s) :
    Inv (closeFact stepFn s «at» mid post) := by
  obtain ⟨h1, hM⟩ := hC
  have a1 := hE (NewSettle «at») s [] h.base (eventOK_settle s «at») h1
  have am := hME (NewSettle «at») s [] h.base ⟨h.1.members, h.1.loadTasks.2.2⟩ h1
  rw [pendAfter_settle] at a1
  obtain ⟨a2, h2, hpost⟩ := acts_keep hE hME hW mid _ [] a1 am hM
  let avail := NewAgentAvailable «at» (stepFn s (NewSettle «at»)).1.generation
  have a3 := hE avail _ [] a2.base (eventOK_agentAvailable _ _ _) h2
  have am' := hME avail _ [] a2.base ⟨a2.1.members, a2.1.loadTasks.2.2⟩ h2
  rw [show pendAfter [] avail = [] from pendAfter_agentAvailable _ _ _] at a3
  exact (acts_keep hE hME hW post _ [] a3 am' hpost).1

private theorem allEventsKeep_under {scope : State → Prop}
    (hcase : ∀ (kind : EventKind), kind ∈
      [EventReport, EventDelivered, EventPullRequest, EventAgentAvailable, EventAwaitAgent, EventSettle,
        EventSettleStart, EventWorkPoint, EventSignOff, EventBackward, EventRetry, EventWorkerLost] →
      ∀ e s P, e.kind = kind → scope s → InvAt P s → EventOK s e →
        IdsPositive (step s e).2 → InvAt (pendAfter P e) (step s e).1) :
    ∀ e s P, scope s → InvAt P s → EventOK s e →
      IdsPositive (step s e).2 → InvAt (pendAfter P e) (step s e).1 := by
  intro e s P hj h hok hid
  by_cases k1 : e.kind = EventReport
  · exact hcase _ (by simp) e s P k1 hj h hok hid
  by_cases k2 : e.kind = EventDelivered
  · exact hcase _ (by simp) e s P k2 hj h hok hid
  by_cases k3 : e.kind = EventPullRequest
  · exact hcase _ (by simp) e s P k3 hj h hok hid
  by_cases k4 : e.kind = EventAgentAvailable
  · exact hcase _ (by simp) e s P k4 hj h hok hid
  by_cases k5 : e.kind = EventAwaitAgent
  · exact hcase _ (by simp) e s P k5 hj h hok hid
  by_cases k6 : e.kind = EventSettle
  · exact hcase _ (by simp) e s P k6 hj h hok hid
  by_cases k7 : e.kind = EventSettleStart
  · exact hcase _ (by simp) e s P k7 hj h hok hid
  by_cases k8 : e.kind = EventWorkPoint
  · exact hcase _ (by simp) e s P k8 hj h hok hid
  by_cases k9 : e.kind = EventSignOff
  · exact hcase _ (by simp) e s P k9 hj h hok hid
  by_cases k10 : e.kind = EventBackward
  · exact hcase _ (by simp) e s P k10 hj h hok hid
  by_cases k11 : e.kind = EventRetry
  · exact hcase _ (by simp) e s P k11 hj h hok hid
  by_cases k12 : e.kind = EventWorkerLost
  · exact hcase _ (by simp) e s P k12 hj h hok hid
  have hstep : step s e = (s, []) := by
    unfold step
    simp [k1, k2, k3, k4, k5, k6, k7, k8, k9, k10, k11, k12]
  have hpend : pendAfter P e = P := by simp [pendAfter, k5, k7]
  rw [hstep, hpend]
  exact h

/-- The copy's dispatcher uses the matching event proof on a plan with no joined steps. -/
theorem allEventsKeepJoinFree_step (hR : EventKeepsJoinFree step EventReport)
    (hD : EventKeepsJoinFree step EventDelivered) (hP : EventKeepsJoinFree step EventPullRequest)
    (hA : EventKeepsJoinFree step EventAgentAvailable) (hW : EventKeepsJoinFree step EventAwaitAgent)
    (hS : EventKeepsJoinFree step EventSettle) (hT : EventKeepsJoinFree step EventSettleStart)
    (hO : EventKeepsJoinFree step EventWorkPoint) (hF : EventKeepsJoinFree step EventSignOff)
    (hB : EventKeepsJoinFree step EventBackward) (hY : EventKeepsJoinFree step EventRetry)
    (hL : EventKeepsJoinFree step EventWorkerLost) :
    ∀ e s P, JoinFree s → InvAt P s → EventOK s e →
      IdsPositive (step s e).2 → InvAt (pendAfter P e) (step s e).1 := by
  apply allEventsKeep_under
  intro kind hk
  simp only [List.mem_cons, List.not_mem_nil, or_false] at hk
  rcases hk with rfl | rfl | rfl | rfl | rfl | rfl | rfl | rfl | rfl | rfl | rfl | rfl
  all_goals assumption

/-- The copy's dispatcher uses the matching event proof without a line premise when every case is unrestricted. -/
theorem allEventsKeep_step (hR : EventKeeps step EventReport) (hD : EventKeeps step EventDelivered)
    (hP : EventKeeps step EventPullRequest) (hA : EventKeeps step EventAgentAvailable)
    (hW : EventKeeps step EventAwaitAgent) (hS : EventKeeps step EventSettle)
    (hT : EventKeeps step EventSettleStart) (hO : EventKeeps step EventWorkPoint)
    (hF : EventKeeps step EventSignOff) (hB : EventKeeps step EventBackward) (hY : EventKeeps step EventRetry)
    (hL : EventKeeps step EventWorkerLost) : AllEventsKeep step := by
  intro e s P h hok hid
  refine allEventsKeep_under (scope := fun _ => True) ?_ e s P trivial h hok hid
  intro kind hk e s P he _ h hok hid
  simp only [List.mem_cons, List.not_mem_nil, or_false] at hk
  rcases hk with rfl | rfl | rfl | rfl | rfl | rfl | rfl | rfl | rfl | rfl | rfl | rfl
  all_goals first
    | exact hR e s P he h hok hid
    | exact hD e s P he h hok hid
    | exact hP e s P he h hok hid
    | exact hA e s P he h hok hid
    | exact hW e s P he h hok hid
    | exact hS e s P he h hok hid
    | exact hT e s P he h hok hid
    | exact hO e s P he h hok hid
    | exact hF e s P he h hok hid
    | exact hB e s P he h hok hid
    | exact hY e s P he h hok hid
    | exact hL e s P he h hok hid

end Progress
end Workflow

/-- info: 'Workflow.Progress.allEventsKeep_step' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.Progress.allEventsKeep_step

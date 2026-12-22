import Cores.Workflow.HeldRelease
import Cores.Workflow.ProgressCloseAvail

/-!
# The close's `AgentAvailable` leaves every ordinary held start blocked

`HeldRelease.agent_available_none_ready` proves that the hand-on leaves no valid start it can release. For a task
waiting for its agent (`WaitAgent`), such a start cannot be a standing member's own wait: a standing member's task
waits for nothing. With no tree hold, the remaining reasons it cannot start are an occupant or an earlier held start
holding its agent (`Blocked`). The close's frame keeps the running snapshot known and keeps every task that still
waits for its agent unchanged, so none acquires a hold for children during the hand-on.
-/

namespace Workflow.Progress

open Workflow Close

private theorem mem_take_index {α : Type} [Inhabited α] {l : List α} {i : Nat} {w : α} (hw : w ∈ l.take i) :
    ∃ j < i, l.getD j default = w := by
  obtain ⟨j, hj, he⟩ := List.mem_iff_getElem.mp hw
  have hb := hj
  simp only [List.length_take] at hb
  have hl : j < l.length := by omega
  refine ⟨j, by omega, ?_⟩
  rw [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hl, Option.getD_some]
  simpa only [List.getElem_take] using he

private theorem ready_of_no_blocker {s : State} {i : Nat} {t : Task} (hH : HeldStart s t i)
    (hf : (taskIndex s.tasks (s.agentWaiters.getD i default).task).2 = true)
    (ht : s.tasks.getD (taskIndex s.tasks (s.agentWaiters.getD i default).task).1 default = t)
    (hk : s.runningAgentsKnown = true) (hr : t.state = TaskRunning) (hw : t.wait = WaitAgent)
    (hc : t.agentHeldByChildren = false) (hN : ¬ Blocked s i) : StartReady s i := by
  have hm : memberStanding t (s.agentWaiters.getD i default).place = false := by
    simp [memberStanding, hw, WaitAgent]
  have hid : WaitAgentOf s (s.agentWaiters.getD i default) = heldIdentity s i := by
    unfold WaitAgentOf heldIdentity waitView
    rw [taskWithId_eq]
    simp only [hf, ↓reduceIte, ht, hm, Bool.false_eq_true]
  obtain ⟨-, -, -, hg, hep, hv, hch⟩ := hH
  obtain ⟨hO, hE⟩ := not_or.mp hN
  refine ⟨hep, hg, (staleWait_eq _ _).trans hv, ?_, hch, ?_, ?_, ?_⟩
  · rw [taskWithId_any, hf, ht]
    simp [hr, hc]
  · unfold RunsUnder
    simp only [hk, ↓reduceIte]
    rintro ⟨o, ho, hne, hcho, hsame⟩
    rw [hid, sameAgent_iff] at hsame
    exact hO ⟨o, ho, hne, hcho, hsame⟩
  · unfold MemberHolds
    rw [taskWithId_eq]
    simp only [hf, ↓reduceIte, ht, hm, Bool.false_eq_true, false_and, not_false_eq_true]
  · intro e he hge hche hste hany hsame
    obtain ⟨j, hj, rfl⟩ := mem_take_index he
    rw [taskWithId_any] at hany
    simp only [Bool.and_eq_true, beq_iff_eq, Bool.not_eq_true'] at hany
    rw [hid, sameAgent_iff] at hsame
    rw [staleWait_eq] at hste
    exact hE ⟨j, hj, hge, hche, hste, hany.1, hany.2.1, hany.2.2, hsame⟩

/-- The held release theorem, read as a statement about progress blockers. -/
private theorem agentAvailable_blocked_with (x : State) (at_ : Core.Time) (hI : Inv x)
    (hC : HeldRelease.LoadContract x) : HeldBlocked (agentAvailable x at_ x.generation none).1 := by
  have hb := hI.2.1.2.1
  have hr := hI.2.1.2.2.1
  have hc := hI.2.1.2.2.2.1
  obtain ⟨st, he, _, hids, hT, _, hK⟩ := agentAvailable_inv x at_ x.generation hb hr hc
  have he' : step x (NewAgentAvailable at_ x.generation) = (st.s, st.effects) := by
    simpa [step, NewAgentAvailable, EventReport, EventDelivered, EventPullRequest, EventAgentAvailable] using he
  have hNo := HeldRelease.agent_available_none_ready x at_ hI.2.1.1 hC
  rw [he'] at hNo
  rw [he]
  intro t ht hrs hw i hHeld
  have hf := invalidAgentWait_found hHeld.2.2.2.2.2.1
  obtain ⟨hlt, hFound, hid⟩ := C5Frames.taskIndex_found hf
  have hn : (st.s.tasks.map (·.id)).Nodup := by rw [hids]; exact hI.1.1.1
  have hget := C5Frames.eq_of_ids_nodup hn hFound ht (hid.trans hHeld.2.1.symm)
  have hix : (taskIndex st.s.tasks (st.s.agentWaiters.getD i default).task).1 < x.tasks.length := by
    rw [← SettleFrame.length_of_ids hids]
    exact hlt
  have hOld : t ∈ x.tasks := by
    rcases hT (taskIndex st.s.tasks (st.s.agentWaiters.getD i default).task).1 with heq | hrel
    · rw [← hget, heq]
      exact Rows.getD_mem hix
    · rw [hget] at hrel
      have hn : "" ≠ WaitAgent := by decide
      rcases hrel.2.2 with ⟨_, heq⟩ | ⟨_, heq, -⟩ <;> rw [heq] at hw <;> exact (hn hw).elim
  exact Classical.byContradiction fun hNot => hNo i (ready_of_no_blocker hHeld hf hget
    (hK.trans hI.1.2.1) hrs hw (hI.2.1.2.2.2.2.1 t hOld).2.2.2 hNot)

theorem waitersRunNothing_of_inv {s : State} (hs : Inv s) : HeldRelease.WaitersRunNothing s := by
  intro o ho
  unfold taskWithId
  cases hf : s.tasks.find? (fun t => t.id == o.task) with
  | none => rfl
  | some t =>
    have ht : t ∈ s.tasks := List.mem_of_find?_eq_some hf
    have hid : t.id = o.task := beq_iff_eq.mp
      (_root_.List.find?_some (p := fun (u : Task) => u.id == o.task) (a := t) hf)
    obtain ⟨u, hu, he, hst⟩ := hs.2.2.2.2 o ho
    have htu := C5Frames.eq_of_ids_nodup hs.1.1.1 ht hu (hid.trans he.symm)
    subst u
    have hw : t.wait ≠ WaitAgent := fun he => (by decide : "" ≠ WaitAgent) (hst.1.2.symm.trans he)
    simp [Option.all, hw]

theorem loadContract_of_inv {s : State} (h : Inv s) : HeldRelease.LoadContract s :=
  ⟨⟨waitersRunNothing_of_inv h, h.1.2.2.2.2.2.1, h.1.members.1, h.1.members.2.1, h.2.2.2.1,
    h.1.members.2.2.1, h.1.members.2.2.2.1⟩, h.1.loadTasks⟩

theorem agentAvailable_blocked (x : State) (at_ : Core.Time) (hI : Inv x) :
    HeldBlocked (agentAvailable x at_ x.generation none).1 :=
  agentAvailable_blocked_with x at_ hI (loadContract_of_inv hI)

/--
info: 'Workflow.Progress.agentAvailable_blocked' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms agentAvailable_blocked

end Workflow.Progress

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
    (_hh : (heldHold st i).1 = false) : ProgressEntry.Keeps P (releaseFree st i) := by
  rcases hb with hb | hi
  · refine Or.inl (hb.grows ?_)
    exact ((grows_released st i).trans (ProgressEntry.grows_holdsStart _ _ _ _ _)).trans (grows_enterReady_agent _ _ _ _ _ _ _ _ _)
  have hF := releaseFacts hi hval hready
  have K1 : ProgressEntry.Keeps (((heldT st i).id, (heldT st i).«at») :: P) _ :=
    (emit_keeps (ProgressEntry.Keeps.start hi) { (default : Effect) with
      kind := EffectClose
      close := { kind := "start", subject := agentWaitSubject st.s.issue (heldW st i), episode := (heldW st i).episode,
                 outcome := Core.Started } }).mono fun x hx => List.mem_cons_of_mem _ hx
  have K2 := removeAgentWait_keeps K1 i fun u hu hu' _ _ => by
    rw [hF.alone u hu (hu'.trans hF.id.symm)]
    exact List.mem_cons_self
  have K3 : ProgressEntry.Keeps (((heldT st i).id, (heldT st i).«at») :: P) (released st i) :=
    putTask_keeps K2 hF.lt (releasedT st i) rfl rfl rfl (fun _ => hF.unheld)
      (fun hp => absurd (hF.running.symm.trans hp) (by decide)) (fun _ _ _ _ => Or.inl ⟨⟨hF.running, rfl⟩, hF.step⟩)
      (fun x hx _ => hx) (Or.inl List.mem_cons_self)
  obtain ⟨-, hFr, hv, hlen⟩ := heldHold_task hi hF.lt
  have K4 : ProgressEntry.Keeps (((heldT st i).id, (heldT st i).«at») :: P) (heldHold st i).2 := K3.fr hFr
  have hra : (heldHold st i).2.s.runningAgents = st.s.runningAgents := hFr.1.running
  obtain ⟨hid, hl, -, hat, hst, hw, -⟩ := view_eq hv
  refine enterReady_agent_keeps K4 (by rw [hlen]; exact hF.lt) rfl (by rw [hst]; exact hF.running) (by rw [hw])
    (by rw [Rows.stepAt_congr hl, hat]; exact hF.step) (by rw [Rows.stepAt_congr hl, hat]; rfl)
    (by rw [hid, hat]; exact List.mem_cons_self)
    (fun _ _ o ho => by rw [hra] at ho; rw [hid]; exact hF.noOccupant o ho) (fun x hx hne => ?_) _ _ _ _ _ _
  rcases List.mem_cons.mp hx with rfl | hx
  · exact absurd (by rw [hid]) hne
  · exact hx

theorem releasesKeep : ReleasesKeep := fun _ _ _ hb hval hready hh => releaseFree_keeps hb hval hready hh

theorem eventKeeps_agentAvailable : EventKeeps step EventAgentAvailable := eventKeeps_agentAvailable_of releasesKeep

theorem eventKeeps_workPoint : EventKeeps step EventWorkPoint := eventKeeps_workPoint_of releasesKeep

/-! ## A hand-off -/

theorem filter_keeps {P : List (String × Int64)} {start : Owe} {t : Task} (hid : t.id = start.task)
    {x : String × Int64} (hx : x ∈ (t.id, t.«at») :: P) (hne : x.1 ≠ t.id) :
    x ∈ P.filter fun p => !(p.1 == start.task && p.2 == start.place) := by
  rcases List.mem_cons.mp hx with rfl | hx
  · exact absurd rfl hne
  · refine List.mem_filter.mpr ⟨hx, ?_⟩
    have : x.1 ≠ start.task := hid ▸ hne
    simp [this]

theorem eventKeeps_awaitAgent : EventKeeps step EventAwaitAgent := by
  intro e s P hk h hok hid
  rw [step_awaitAgent_eq hk] at hid ⊢
  have hpend : pendAfter P e = P.filter fun p => !(p.1 == e.agentStart.task && p.2 == e.agentStart.place) := by
    simp [pendAfter, hk]
  rw [hpend]
  have h0 : ProgressEntry.Keeps P { s, effects := [], «at» := e.«at» } := ProgressEntry.Keeps.start h
  obtain ⟨st, heq, hK⟩ := awaitAgent_keeps_of (at_ := e.«at») h (hok.1 hk)
    (fun ti step hlt hid' hat hrun hst hcl hnm => by
      have hstep : stepAt (s.tasks.getD ti default) (s.tasks.getD ti default).«at» = (step, true) := by
        rw [hat]; exact hst
      -- the hand-off ends the task's wait, its start still exempt; then it enters the start
      have hstepU : stepAt { s.tasks.getD ti default with wait := "" }
          { s.tasks.getD ti default with wait := "" }.«at» = (step, true) := hstep
      have K1 := putTask_keeps (Q := ((s.tasks.getD ti default).id, (s.tasks.getD ti default).«at») :: P) h0 hlt
        { s.tasks.getD ti default with wait := "" } rfl rfl rfl
        (fun hI => hI.2.1.2.2.2.2.1 (s.tasks.getD ti default) (getD_mem hlt))
        (fun hp => absurd (hrun.symm.trans hp) running_ne_passed)
        (fun _ _ _ _ => Or.inl ⟨⟨hrun, rfl⟩, by rw [hstepU]⟩) (fun x hx _ => List.mem_cons_of_mem _ hx)
        (Or.inl List.mem_cons_self)
      exact enterReady_agent_keeps K1 (by unfold putTask; rw [List.length_set]; exact hlt) (getD_putTask_self hlt _)
        hrun rfl (by rw [hstepU]) (by rw [hstepU]) List.mem_cons_self (fun hm _ => absurd hm hnm)
        (fun x hx hne => filter_keeps hid' hx hne) _ _ _ _ _ _)
    (fun ti step since hlt hid' hat hrun hst hcl hnm => by
      have hstep : stepAt (s.tasks.getD ti default) (s.tasks.getD ti default).«at» = (step, true) := by
        rw [hat]; exact hst
      have K1 := mootOwed_keeps (h0.mono fun x hx => List.mem_cons_of_mem
        ((s.tasks.getD ti default).id, (s.tasks.getD ti default).«at») hx)
        (fun o => o.task == (s.tasks.getD ti default).id && o.place == (s.tasks.getD ti default).«at» &&
          o.role == step.role) Core.EntrySuperseded fun o _ hm u _ hu1 hu2 _ => by
          simp only [Bool.and_eq_true, beq_iff_eq] at hm
          left
          rw [hu1, hu2, hm.1.1, hm.1.2]
          exact List.mem_cons_self
      have K2 := forgetRunningAgent_keeps K1 (s.tasks.getD ti default).id
      obtain ⟨hT, hown, hra, hkn⟩ := moot_forget_fields { s, effects := [], «at» := e.«at» }
        (fun o => o.task == (s.tasks.getD ti default).id && o.place == (s.tasks.getD ti default).«at» &&
          o.role == step.role) Core.EntrySuperseded (s.tasks.getD ti default).id
      refine waitAgent_keeps K2 (by rw [hT]; exact hlt) (by rw [hT]) hrun (by rw [hstep]) (by rw [hstep])
        ?_ List.mem_cons_self ?_ (fun x hx hne => filter_keeps hid' hx hne) _
      · have hc : claimOf (forgetRunningAgent (mootOwed { s, effects := [], «at» := e.«at» }
            (fun o => o.task == (s.tasks.getD ti default).id && o.place == (s.tasks.getD ti default).«at» &&
              o.role == step.role) Core.EntrySuperseded) (s.tasks.getD ti default).id).s
            (s.tasks.getD ti default) (s.tasks.getD ti default).«at» =
            claimOf s (s.tasks.getD ti default) (s.tasks.getD ti default).«at» := by
          unfold claimOf; rw [hown]
        rw [hc, hat, hcl]
      · intro _ o ho
        exact forgetRunningAgent_gone _ _ (by rw [hkn]; exact h.1.2.1) (by rw [hra]; exact h.2.2.2.1) o ho)
  rw [heq] at hid ⊢
  exact hK.invAt hid


/-! ## A pull request -/

theorem eventKeeps_pullRequest : EventKeeps step EventPullRequest := by
  refine eventKeeps_pullRequest_of fun P st ti c n w hK hlt hst => ?_
  rcases hK with hb | hi
  · exact Or.inl (hb.grows (ProgressEntry.grows_moveOn st ti c n w))
  · obtain ⟨hs, hok⟩ := standing_implementing hst
    refine moveOn_keeps (ProgressEntry.Keeps.start hi) hlt ?_ (fun x hx _ => hx) c n w
    rcases hs with hs | hs
    · exact Or.inl ⟨hs, hok⟩
    · exact Or.inr ⟨hs, (hi.2.2.1 _ (getD_mem hlt)).1 hs⟩


/-! ## `Settle` -/

theorem eventKeeps_settle : EventKeeps step EventSettle := by
  refine eventKeeps_settle_of (fun _ st h => ProgressReport.settleAttestations_keeps st h) ProgressEntry.grows_enter
    (fun Q st id why hK hlt h0 => ?_) (fun _ _ ti hK _ => rejoinAttester_keeps hK ti)
  rw [← returnInput_moved]
  rcases hK with hb | hi
  · exact Or.inl (hb.grows (ProgressEntry.grows_returnInput _ _ _ _ _))
  · exact returnInput_keeps (ProgressEntry.Keeps.start hi) _ _ _ _ hlt (lastImplementation_step hi hlt h0)
      fun x hx _ => hx

/--
info: 'ProgressLine.Workflow.ProgressEventsWhole.eventKeeps_agentAvailable' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms eventKeeps_agentAvailable
/--
info: 'ProgressLine.Workflow.ProgressEventsWhole.eventKeeps_workPoint' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms eventKeeps_workPoint
/--
info: 'ProgressLine.Workflow.ProgressEventsWhole.eventKeeps_awaitAgent' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms eventKeeps_awaitAgent
/--
info: 'ProgressLine.Workflow.ProgressEventsWhole.eventKeeps_pullRequest' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms eventKeeps_pullRequest
/-- info: 'ProgressLine.Workflow.ProgressEventsWhole.eventKeeps_settle' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms eventKeeps_settle

end Workflow.ProgressEventsWhole

end ProgressLine

import Cores.Workflow.ProgressAvailable
import Cores.Workflow.ProgressEntryMoves
import Cores.Workflow.ProgressAttestPass
import Cores.Workflow.DoneKept
set_option maxErrors 100000

/-!
# An agent's hand-on, a work point and a hand-off keep the invariant within a fact

INFRA-6532. The parts of `ProgressEvents.lean`, `ProgressSettle.lean` and `ProgressAvailable.lean`, each reduced to
what a move keeps, instantiated with `ProgressEntry`'s move lemmas (and `ProgressReport`'s settle of the attestations):
a pull request (`moveOn_keeps`), a `Settle` (`settleAttestations_keeps`, `returnInput_keeps`, `rejoinAttester_keeps`),
an agent's hand-on and a work point (the released task's wait ends before its held start is withdrawn, then the
release enters the start as the release of a wait enters it, `enterReady_agent_keeps`), and a hand-off (the free
branch enters the start of a task waiting for nothing, `enterReady_agent_keeps`; or `waitAgent_keeps` after the
withdrawal of the owes and of the occupant).
-/

namespace Workflow.ProgressEventsWhole

open Workflow Progress ProgressEntry ProgressSettle ProgressEvents ProgressAvailable

/-- Every event preserves the absence of joined steps. -/
theorem step_keeps_no_joined_lines (s : State) (e : Event) (hN : (s.tasks.map (·.id)).Nodup)
    (hj : NoJoinedLines s) : NoJoinedLines (step s e).1 := by
  apply hj.of_map
  have hf := congrArg (List.map Prod.snd) (DoneKept.step_keeps_tasks s e hN)
  simpa only [DoneKept.idsLines, List.map_map, Function.comp_def] using hf

/--
info: 'Workflow.ProgressEventsWhole.step_keeps_no_joined_lines' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms step_keeps_no_joined_lines

/-! ## An agent's hand-on -/

theorem releaseFree_keeps {P : List (String × Int64)} {st : Stepping} {i : Nat} (hb : ProgressEntry.Keeps P st)
    (hval : invalidAgentWait st.s (heldW st i) = "") (hready : agentWaitReady st.s i = true)
    (hm : memberStanding (heldT st i) (heldW st i).place = false)
    (_hh : (heldHold st i).1 = false) : ProgressEntry.Keeps P (releaseFree st i) := by
  rcases hb with hb | hi
  · refine Or.inl (hb.grows ?_)
    exact ((grows_released st i).trans (ProgressEntry.grows_holdsStart _ _ _ _ _ _)).trans (grows_enterReady_agent _ _ _ _ _ _ _ _ _)
  have hF := releaseFacts hi hval hready hm
  have K1 : ProgressEntry.Keeps (((heldT st i).id, (heldT st i).«at») :: P) _ :=
    (emit_keeps (ProgressEntry.Keeps.start hi) { (default : Effect) with
      kind := EffectClose
      close := { kind := "start", subject := agentWaitSubject st.s.issue (heldW st i), episode := (heldW st i).episode,
                 outcome := Core.Started } }).mono fun x hx => List.mem_cons_of_mem _ hx
  -- the released task's wait ends first, so withdrawing its held start leaves no task waiting on nothing (the
  -- release writes both; neither reads the other)
  have K2 := putTask_keeps K1 hF.lt (releasedT st i) rfl rfl rfl (fun _ => hF.unheld)
    (fun hp => absurd (hF.running.symm.trans hp) (by decide)) (fun _ _ _ _ => Or.inl ⟨⟨hF.running, rfl⟩, hF.step⟩)
    (fun x hx _ => hx) (Or.inl ⟨List.mem_cons_self, by dsimp only; decide⟩)
  have hN : ((putTask st.s.tasks (heldIdx st i) (releasedT st i)).map (·.id)).Nodup := by
    rw [putTask, map_id_set' (l := st.s.tasks) (i := heldIdx st i) (x := releasedT st i) rfl]; exact hi.1.1.1
  have K3' := removeAgentWait_keeps K2 i fun u hu hu' _ => by
    have hu2 : u ∈ putTask st.s.tasks (heldIdx st i) (releasedT st i) := hu
    rw [C5Frames.eq_of_ids_nodup hN hu2 (putTask_mem hF.lt _) (hu'.trans hF.id.symm)]
    dsimp only; decide
  have K3 : ProgressEntry.Keeps (((heldT st i).id, (heldT st i).«at») :: P) (released st i) := K3'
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

theorem releasesKeep : ReleasesKeep := fun _ _ _ hb hval hready hm hh => releaseFree_keeps hb hval hready hm hh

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

private theorem wait_busy_keeps {s : State} {P : List (String × Int64)} {at_ : Core.Time} {start : Owe}
    (h : InvAt P s) (ti : Nat) (step : LineStep) (since : Core.Time)
    (hlt : ti < s.tasks.length) (hid' : (s.tasks.getD ti default).id = start.task)
    (hat : (s.tasks.getD ti default).«at» = start.place)
    (hrun : (s.tasks.getD ti default).state = TaskRunning) (hw : (s.tasks.getD ti default).wait = "")
    (hst : stepAt (s.tasks.getD ti default) start.place = (step, true))
    (hcl : claimOf s (s.tasks.getD ti default) start.place = start.claim) (hnm : step.phase ≠ Merging) :
    ProgressEntry.Keeps (P.filter fun p => !(p.1 == start.task && p.2 == start.place))
      (waitAgent (forgetRunningAgent (mootOwed { s, effects := [], «at» := at_ }
          (fun o => o.task == (s.tasks.getD ti default).id && o.place == (s.tasks.getD ti default).«at» &&
            o.role == step.role) Core.EntrySuperseded) (s.tasks.getD ti default).id)
        (s.tasks.getD ti default) step start since) := by
  have h0 : ProgressEntry.Keeps P { s, effects := [], «at» := at_ } := ProgressEntry.Keeps.start h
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
  obtain ⟨hT, hown, hra, hkn⟩ := moot_forget_fields { s, effects := [], «at» := at_ }
    (fun o => o.task == (s.tasks.getD ti default).id && o.place == (s.tasks.getD ti default).«at» &&
      o.role == step.role) Core.EntrySuperseded (s.tasks.getD ti default).id
  refine waitAgent_keeps K2 (by rw [hT]; exact hlt) (by rw [hT]) hrun (by rw [hstep]) (by rw [hstep])
    ?_ (by rw [hw]; decide) ?_ (fun x hx hne => filter_keeps hid' hx hne) _ hnm
  · have hc : claimOf (forgetRunningAgent (mootOwed { s, effects := [], «at» := at_ }
        (fun o => o.task == (s.tasks.getD ti default).id && o.place == (s.tasks.getD ti default).«at» &&
          o.role == step.role) Core.EntrySuperseded) (s.tasks.getD ti default).id).s
        (s.tasks.getD ti default) (s.tasks.getD ti default).«at» =
        claimOf s (s.tasks.getD ti default) (s.tasks.getD ti default).«at» := by
      unfold claimOf; rw [hown]
    rw [hc, hat, hcl]
  · intro _ o ho
    exact forgetRunningAgent_gone _ _ (by rw [hkn]; exact h.1.2.1) o ho

theorem eventKeeps_awaitAgent : EventKeeps step EventAwaitAgent := by
  intro e s P hk h hok hid
  rw [step_awaitAgent_eq hk] at hid ⊢
  have hpend : pendAfter P e = P.filter fun p => !(p.1 == e.agentStart.task && p.2 == e.agentStart.place) := by
    simp [pendAfter, hk]
  rw [hpend]
  have h0 : ProgressEntry.Keeps P { s, effects := [], «at» := e.«at» } := ProgressEntry.Keeps.start h
  obtain ⟨st, heq, hK⟩ := awaitAgent_keeps_of (at_ := e.«at») h (hok.1 hk)
    (fun ti step hlt hid' hat hrun hw hst hcl hnm => by
      have hstep : stepAt (s.tasks.getD ti default) (s.tasks.getD ti default).«at» = (step, true) := by
        rw [hat]; exact hst
      -- the task waits for nothing, its start exempt; it enters the start as the release of a wait enters it
      exact enterReady_agent_keeps (h0.mono fun x hx => List.mem_cons_of_mem
          ((s.tasks.getD ti default).id, (s.tasks.getD ti default).«at») hx) hlt rfl
        hrun hw (by rw [hstep]) (by rw [hstep]) List.mem_cons_self (fun hm _ => absurd hm hnm)
        (fun x hx hne => filter_keeps hid' hx hne) _ _ _ _ _ _)
    (wait_busy_keeps h)
  rw [heq] at hid ⊢
  exact hK.invAt hid

/-- A hand-off on a plan with no joined steps keeps the progress invariant. -/
theorem eventKeeps_awaitAgent_no_joins : EventKeepsNoJoins step EventAwaitAgent := by
  intro e s P hk hj h hok hid
  rw [step_awaitAgent_eq hk] at hid ⊢
  have hpend : pendAfter P e = P.filter fun p => !(p.1 == e.agentStart.task && p.2 == e.agentStart.place) := by
    simp [pendAfter, hk]
  rw [hpend]
  obtain ⟨st, heq, hK⟩ := awaitAgent_keeps_with (at_ := e.«at») h (hok.1 hk) (wait_busy_keeps h)
    (fun ti _ _ hg => by rw [grouped_no_joins _ (hj.getD ti)] at hg; cases hg)
  rw [heq] at hid ⊢
  exact hK.invAt hid

/--
info: 'Workflow.ProgressEventsWhole.eventKeeps_awaitAgent_no_joins' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms eventKeeps_awaitAgent_no_joins


/-! ## A pull request -/

private theorem moveImplementing_keeps (P : List (String × Int64)) (st : Stepping) (ti : Nat)
    (c : Handoff) (n : Notice) (w : StepRecord) (hK : ProgressEntry.Keeps P st) (hlt : ti < st.s.tasks.length)
    (hst : standing (st.s.tasks.getD ti default) = Implementing)
    (hline : EntryLine (st.s.tasks.getD ti default).line) : ProgressEntry.Keeps P (moveOn st ti c n w) := by
  rcases hK with hb | hi
  · exact Or.inl (hb.grows (ProgressEntry.grows_moveOn st ti c n w))
  · obtain ⟨hs, hok⟩ := standing_implementing hst
    have hh : (st.s.tasks.getD ti default).state = TaskRunning ∧
        (stepAt (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at»).2 = true ∨
      (st.s.tasks.getD ti default).state = TaskPassed ∧
        Int64.ofNat (st.s.tasks.getD ti default).line.length < (st.s.tasks.getD ti default).«at» + 1 ∧
        0 < (st.s.tasks.getD ti default).line.length := by
      rcases hs with hs | hs
      · exact Or.inl ⟨hs, hok⟩
      · exact Or.inr ⟨hs, (hi.2.2.1 _ (getD_mem hlt)).1 hs⟩
    simpa only [ite_self] using
      moveOn_keeps_with (ProgressEntry.Keeps.start hi) hlt hh (fun x hx _ => hx) c n w hline

theorem eventKeeps_pullRequest : EventKeeps step EventPullRequest :=
  eventKeeps_pullRequest_of (fun P st ti c n w hK hlt hst =>
    moveImplementing_keeps P st ti c n w hK hlt hst (Or.inr groupEntry_keeps))

/-- A pull request on a plan with no joined steps keeps the progress invariant. -/
theorem eventKeeps_pullRequest_no_joins : EventKeepsNoJoins step EventPullRequest := by
  intro e s P hk hj h hok hid
  refine eventKeeps_pullRequest_with e s P hk h hok hid ?_ (Or.inl hj) ?_
  · intro st ti c n w ht hK hlt hst
    exact moveImplementing_keeps P st ti c n w hK hlt hst (Or.inl (by rw [ht]; exact hj.getD ti))
  · intro hg
    obtain ⟨lineStep, hm, he⟩ := groupEvent_has_join hg
    rw [hj.getD _ lineStep hm] at he
    cases he

/--
info: 'Workflow.ProgressEventsWhole.eventKeeps_pullRequest_no_joins' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms eventKeeps_pullRequest_no_joins


/-! ## `Settle` -/

theorem eventKeeps_settle : EventKeeps step EventSettle := by
  refine eventKeeps_settle_of (fun _ st h => ProgressReport.settleAttestations_keeps st h) ProgressEntry.grows_enter
    (fun Q st id why hK hlt h0 => ?_) (fun _ _ ti hK _ => rejoinAttester_keeps hK ti)
  rw [← returnInput_moved]
  rcases hK with hb | hi
  · exact Or.inl (hb.grows (ProgressEntry.grows_returnInput _ _ _ _ _))
  · exact returnInput_keeps (ProgressEntry.Keeps.start hi) _ _ _ _ hlt (lastImplementation_step hi hlt h0)
      fun x hx _ => hx

/-- info: 'Workflow.ProgressEventsWhole.eventKeeps_agentAvailable' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms eventKeeps_agentAvailable
/-- info: 'Workflow.ProgressEventsWhole.eventKeeps_workPoint' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms eventKeeps_workPoint
/--
info: 'Workflow.ProgressEventsWhole.eventKeeps_awaitAgent' depends on axioms: [propext, sorryAx, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms eventKeeps_awaitAgent
/--
info: 'Workflow.ProgressEventsWhole.eventKeeps_pullRequest' depends on axioms: [propext, sorryAx, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms eventKeeps_pullRequest
/--
info: 'Workflow.ProgressEventsWhole.eventKeeps_settle' depends on axioms: [propext, sorryAx, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms eventKeeps_settle

end Workflow.ProgressEventsWhole

import Cores.Workflow.ProgressAvailable
import Cores.Workflow.ProgressEntryMoves
import Cores.Workflow.ProgressAttestPass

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

/-! ## An agent's hand-on -/

theorem releaseFree_keeps {P : List (String × Int64)} {st : Stepping} {i : Nat} (hb : ProgressEntry.Keeps P st)
    (hval : invalidAgentWait st.s (heldW st i) = "") (hready : agentWaitReady st.s i = true) :
    ProgressEntry.Keeps P (releaseFree st i) := by
  rcases hb with hb | hi
  · refine Or.inl (hb.grows ?_)
    exact (grows_released st i).trans (grows_enterReady_agent _ _ _ _ _ _ _ _ _)
  have hF := releaseFacts hi hval hready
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
  have hget : (released st i).s.tasks.getD (heldIdx st i) default = releasedT st i := by
    rw [released_tasks]; exact getD_putTask_self hF.lt _
  have hlen : (released st i).s.tasks.length = st.s.tasks.length := by
    rw [released_tasks, putTask, List.length_set]
  unfold releaseFree
  rw [hget]
  refine enterReady_agent_keeps K3 (by rw [hlen]; exact hF.lt) hget hF.running rfl hF.step rfl
    List.mem_cons_self (fun _ _ o ho => hF.noOccupant o ho) (fun x hx hne => ?_) _ _ _ _ _ _
  rcases List.mem_cons.mp hx with rfl | hx
  · exact absurd rfl hne
  · exact hx

theorem releasesKeep : ReleasesKeep := fun _ _ _ hb hval hready => releaseFree_keeps hb hval hready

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
    (fun ti step hlt hid' hat hrun hw hst hcl hnm => by
      have hstep : stepAt (s.tasks.getD ti default) (s.tasks.getD ti default).«at» = (step, true) := by
        rw [hat]; exact hst
      -- the task waits for nothing, its start exempt; it enters the start as the release of a wait enters it
      exact enterReady_agent_keeps (h0.mono fun x hx => List.mem_cons_of_mem
          ((s.tasks.getD ti default).id, (s.tasks.getD ti default).«at») hx) hlt rfl
        hrun hw (by rw [hstep]) (by rw [hstep]) List.mem_cons_self (fun hm _ => absurd hm hnm)
        (fun x hx hne => filter_keeps hid' hx hne) _ _ _ _ _ _)
    (fun ti step since hlt hid' hat hrun hw hst hcl hnm => by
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
        ?_ (by rw [hw]; decide) ?_ (fun x hx hne => filter_keeps hid' hx hne) _ hnm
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
  refine eventKeeps_settle_of (fun _ st h => ProgressReport.settleAttestations_keeps st h)
    (fun Q st id why hK hlt h0 => ?_) (fun _ _ ti hK _ => rejoinAttester_keeps hK ti)
  rw [← returnInput_moved]
  rcases hK with hb | hi
  · exact Or.inl (hb.grows (ProgressEntry.grows_returnInput _ _ _ _ _))
  · exact returnInput_keeps (ProgressEntry.Keeps.start hi) _ _ _ _ hlt (lastImplementation_step hi hlt h0)
      fun x hx _ => hx

/-! ## The boot's conversion of a legacy merge -/

theorem step_convertLegacyMerge {s : State} {e : Event} (hk : e.kind = EventConvertLegacyMerge) :
    step s e = convertLegacyMerge s e.«at» e.starting := by
  simp [step, hk, EventReport, EventDelivered, EventPullRequest, EventAgentAvailable, EventAwaitAgent, EventSettle,
    EventSettleStart, EventWorkPoint]

/-- What the conversion's guard reads (`convertsLegacyMerge`, `Step.lean`): the task of the event's id is found, its
line has a step at the event's place, it stands there, runs and waits for nothing. -/
theorem convertsLegacyMerge_parts {s : State} {p : StartPlace} (h : convertsLegacyMerge s p = true) :
    (taskIndex s.tasks p.task).2 = true ∧
      (stepAt (s.tasks.getD (taskIndex s.tasks p.task).1 default) p.place).2 = true ∧
      (s.tasks.getD (taskIndex s.tasks p.task).1 default).«at» = p.place ∧
      (s.tasks.getD (taskIndex s.tasks p.task).1 default).state = TaskRunning ∧
      (s.tasks.getD (taskIndex s.tasks p.task).1 default).wait = "" := by
  unfold convertsLegacyMerge at h
  simp only [Bool.and_eq_true, beq_iff_eq] at h
  obtain ⟨⟨⟨⟨⟨⟨⟨hA, hB⟩, -⟩, hD⟩, hE⟩, hF⟩, -⟩, -⟩ := h
  exact ⟨hA, hB, hD, hE, hF⟩

/-- **The boot's conversion of a legacy merge keeps the invariant within a fact.** Where the conversion applies, the
task enters its merge as a live move into it does (`enter`, `enter_keeps`), and the start the fact owes it leaves the
list. Elsewhere nothing changes, and each task at the event's task and place carries what it must (`EventOK`), so
dropping that start from the list keeps the ledger. -/
theorem eventKeeps_convertLegacyMerge : EventKeeps step EventConvertLegacyMerge := by
  intro e s P hk h hok hid
  rw [step_convertLegacyMerge hk] at hid ⊢
  have hpend : pendAfter P e = P.filter fun p => !(p.1 == e.starting.task && p.2 == e.starting.place) := by
    simp [pendAfter, hk, EventAwaitAgent, EventSettleStart]
  rw [hpend]
  unfold convertLegacyMerge at hid ⊢
  by_cases hc : convertsLegacyMerge s e.starting = true
  · rw [if_pos hc] at hid ⊢
    obtain ⟨hf, hstep, hat, hrun, hw⟩ := convertsLegacyMerge_parts hc
    obtain ⟨hlt, -, hid'⟩ := C5Frames.taskIndex_found hf
    generalize hT : s.tasks.getD (taskIndex s.tasks e.starting.task).1 default = T at hstep hat hrun hw hid' hid ⊢
    have hPQ : ∀ x ∈ (T.id, T.«at») :: P, x.1 ≠ T.id →
        x ∈ P.filter fun p => !(p.1 == e.starting.task && p.2 == e.starting.place) := by
      intro x hx hne
      rcases List.mem_cons.mp hx with rfl | hx
      · exact absurd rfl hne
      · refine List.mem_filter.mpr ⟨hx, ?_⟩
        have hne' : x.1 ≠ e.starting.task := hid' ▸ hne
        simp [hne']
    have K0 : ProgressEntry.Keeps ((T.id, T.«at») :: P) { s, effects := [], «at» := e.«at» } :=
      (ProgressEntry.Keeps.start h).mono fun x hx => List.mem_cons_of_mem _ hx
    exact (enter_keeps K0 hlt hT hrun hw (by rw [hat]; exact hstep) List.mem_cons_self hPQ false default ""
      default).invAt hid
  · rw [if_neg hc] at hid ⊢
    have hc' : convertsLegacyMerge s e.starting = false := by simpa using hc
    have hcar := hok.2.2.2.2.2 hk hc'
    show InvAt _ s
    obtain ⟨hC, hN, hL, hO⟩ := h
    refine ⟨hC, hN, ProgressEntry.ledger_mk (ProgressEntry.Ledger.always hL)
      (fun t ht _ => ProgressEntry.Ledger.waits hL t ht) fun t ht hq => ?_, hO⟩
    by_cases hp : (t.id, t.«at») ∈ P
    · have hf : (t.id == e.starting.task && t.«at» == e.starting.place) = true := by
        cases hb : (t.id == e.starting.task && t.«at» == e.starting.place)
        · refine absurd (List.mem_filter.mpr ⟨hp, ?_⟩) hq
          show (!(t.id == e.starting.task && t.«at» == e.starting.place)) = true
          simp only [hb, Bool.not_false]
        · rfl
      simp only [Bool.and_eq_true, beq_iff_eq] at hf
      exact hcar t ht hf.1 hf.2
    · exact ProgressEntry.Ledger.carried hL t ht hp

/-- info: 'Workflow.ProgressEventsWhole.eventKeeps_convertLegacyMerge' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms eventKeeps_convertLegacyMerge
/-- info: 'Workflow.ProgressEventsWhole.eventKeeps_agentAvailable' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms eventKeeps_agentAvailable
/-- info: 'Workflow.ProgressEventsWhole.eventKeeps_workPoint' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms eventKeeps_workPoint
/-- info: 'Workflow.ProgressEventsWhole.eventKeeps_awaitAgent' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms eventKeeps_awaitAgent
/-- info: 'Workflow.ProgressEventsWhole.eventKeeps_pullRequest' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms eventKeeps_pullRequest
/-- info: 'Workflow.ProgressEventsWhole.eventKeeps_settle' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms eventKeeps_settle

end Workflow.ProgressEventsWhole

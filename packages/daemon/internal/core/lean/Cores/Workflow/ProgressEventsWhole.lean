import Cores.Workflow.ProgressAvailable
import Cores.Workflow.ProgressEntryMoves
import Cores.Workflow.ProgressAttestPass
import Cores.Workflow.ProgressSignOff

/-!
# An agent's hand-on, a work point and a hand-off keep the invariant within a fact

INFRA-6532. The parts of `ProgressEvents.lean`, `ProgressSettle.lean` and `ProgressAvailable.lean`, each reduced to
what a move keeps, instantiated with `ProgressEntry`'s move lemmas (and `ProgressReport`'s settle of the attestations):
The free release and the hand-off enter the held start with its original reason and Fresh flag. The settle first
settles sign-offs and attestations and later starts carried reruns; the pull-request event resets a replacement
before dispatching the implementing gate or the round.
-/

namespace Workflow.ProgressEventsWhole

open Workflow Progress ProgressEntry ProgressSettle ProgressEvents ProgressAvailable

/-! ## An agent's hand-on -/

theorem releaseFree_keeps {P : List (String × Int64)} {st : Stepping} {i : Nat} (hb : ProgressEntry.Keeps P st)
    (hval : invalidAgentWait st.s (heldW st i) = "") (hready : agentWaitReady st.s i = true)
    (hrr : rerunWaits (heldT st i) (heldW st i).place = false)
    (_hh : (heldHold st i).1 = false) : ProgressEntry.Keeps P (releaseFree st i) := by
  rcases hb with hb | hi
  · refine Or.inl (hb.grows ?_)
    exact ((grows_released st i).trans
      (ProgressEntry.grows_holdsStart _ _ _ _ _ (reason := (heldW st i).start.reason))).trans
      (grows_enterReady_agent _ _ _ _ _ _ _ _ _)
  have hF := releaseFacts hi hval hready hrr
  have K1 : ProgressEntry.Keeps (((heldT st i).id, (heldT st i).«at») :: P) _ :=
    (emit_keeps (ProgressEntry.Keeps.start hi) { (default : Effect) with
      kind := EffectClose
      close := { kind := "start", subject := agentWaitSubject st.s.issue (heldW st i), episode := (heldW st i).episode,
                 outcome := Core.Started } }).mono fun x hx => List.mem_cons_of_mem _ hx
  -- the released task's wait ends first, so withdrawing its held start leaves no task waiting on nothing (the
  -- release writes both; neither reads the other)
  have K2 := putTask_keeps K1 hF.lt (releasedT st i) rfl rfl rfl (fun _ => hF.unheld)
    (fun hp => absurd (hF.running.symm.trans hp) (by decide))
    (fun _ o ho he => (hF.noOccupant o ho he).elim)
    (fun x hx _ => hx) (Or.inl ⟨List.mem_cons_self, by dsimp only; decide⟩)
  have hN : ((putTask st.s.tasks (heldIdx st i) (releasedT st i)).map (·.id)).Nodup := by
    rw [putTask, map_id_set' (l := st.s.tasks) (i := heldIdx st i) (x := releasedT st i) rfl]; exact hi.1.1.1
  have hsame : ∀ u ∈ putTask st.s.tasks (heldIdx st i) (releasedT st i),
      u.id = (heldW st i).task → u = releasedT st i := fun u hu hid =>
    C5Frames.eq_of_ids_nodup hN hu (putTask_mem hF.lt _) (hid.trans hF.id.symm)
  have K3' := removeAgentWait_keeps K2 i
    (fun u hu hid _ => by rw [hsame u hu hid]; decide)
    (fun u hu p hra => by
      right
      intro hW
      have he := hsame u hu hW.1.symm
      exact hF.nonMerge (he ▸ hra.2.1))
  have K3 : ProgressEntry.Keeps (((heldT st i).id, (heldT st i).«at») :: P) (released st i) := K3'
  obtain ⟨-, hFr, hv, hlen⟩ := heldHold_task hi hF.lt
  have K4 : ProgressEntry.Keeps (((heldT st i).id, (heldT st i).«at») :: P) (heldHold st i).2 := K3.fr hFr
  have hra : (heldHold st i).2.s.runningAgents = st.s.runningAgents := hFr.1.running
  obtain ⟨hid, hl, -, hat, hst, hw, -⟩ := view_eq hv
  refine enterReady_agent_keeps K4 (by rw [hlen]; exact hF.lt) rfl (by rw [hst]; exact hF.running) (by rw [hw])
    (by rw [Rows.stepAt_congr hl, hat]; exact hF.step) (by rw [Rows.stepAt_congr hl, hat]; rfl)
    (by rw [hid, hat]; exact List.mem_cons_self)
    (fun _ _ o ho => by rw [hra] at ho; rw [hid]; exact hF.noOccupant o ho)
    (fun hm _ => (hF.nonMerge hm).elim) (fun x hx hne => ?_) _ _ _ _ _ _ hF.nonMerge
  rcases List.mem_cons.mp hx with rfl | hx
  · exact absurd (by rw [hid]) hne
  · exact hx

theorem releasesKeep : ReleasesKeep :=
  fun _ _ _ hb hval hready hrr hh => releaseFree_keeps hb hval hready hrr hh

theorem eventKeeps_agentAvailable : EventKeeps step EventAgentAvailable := by
  apply eventKeeps_agentAvailable_of releasesKeep

theorem eventKeeps_workPoint : EventKeeps step EventWorkPoint := by
  apply eventKeeps_workPoint_of releasesKeep

/-! ## A hand-off -/

theorem filter_keeps {P : List (String × Int64)} {start : Owe} {t : Task} (hid : t.id = start.task)
    {x : String × Int64} (hx : x ∈ (t.id, t.«at») :: P) (hne : x.1 ≠ t.id) :
    x ∈ P.filter fun p => !(p.1 == start.task && p.2 == start.place) := by
  rcases List.mem_cons.mp hx with rfl | hx
  · exact absurd rfl hne
  · refine List.mem_filter.mpr ⟨hx, ?_⟩
    have : x.1 ≠ start.task := hid ▸ hne
    simp [this]

/-- A hand-off keeps the invariant within a fact, given site D's named premise (`ProgressEvents.SiteD`: the refused
hand-off of a rerun's owed start at a place its task does not stand at; pending LEGION, S3 one decider, Go test by
CoreDeletions-2). -/
theorem eventKeeps_awaitAgent_of_handoff (hD : SiteD) : EventKeeps step EventAwaitAgent := by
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
        (fun hm _ => absurd hm hnm) (fun x hx hne => filter_keeps hid' hx hne) _ _ _ _ _ _ hnm)
    (fun ti step since hlt hid' hat hrun hw hst hcl hnm => by
      have hstep : stepAt (s.tasks.getD ti default) (s.tasks.getD ti default).«at» = (step, true) := by
        rw [hat]; exact hst
      have K1 := mootOwed_keeps (h0.mono fun x hx => List.mem_cons_of_mem
        ((s.tasks.getD ti default).id, (s.tasks.getD ti default).«at») hx)
        (fun o => o.task == (s.tasks.getD ti default).id && o.place == (s.tasks.getD ti default).«at» &&
          o.role == step.role) Core.EntrySuperseded
        (fun o _ hm u _ hu1 hu2 _ => by
          simp only [Bool.and_eq_true, beq_iff_eq] at hm
          left
          rw [hu1, hu2, hm.1.1, hm.1.2]
          exact List.mem_cons_self)
        (fun o _ hm u hu hu1 _ => by
          simp only [Bool.and_eq_true, beq_iff_eq] at hm
          left
          rw [task_of_id h.1.1.1
            (C5Frames.taskIndex_nodup h.1.1.1 hlt) hu (hu1.trans hm.1.1)]
          exact List.mem_cons_self)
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
    (hD e s P hk h hok)
  rw [heq] at hid ⊢
  exact hK.invAt hid

theorem eventKeeps_awaitAgent : EventKeeps step EventAwaitAgent := by
  apply eventKeeps_awaitAgent_of_handoff


/-! ## A pull request -/

/-- The pull-request composition uses the replacement reset and the widened round's preservation proofs, as well
as the implementing gate's move. -/
theorem eventKeeps_pullRequest_of_replacement
    (hround : ∀ (P : List (String × Int64)) (s : State) (at_ : Core.Time) (p : PullRequestEvent), InvAt P s →
      (s.ownsPullRequest p.pullRequest = true → p.pullRequest.state = s.pullRequest.state ∧
        p.pullRequest.mergedIntoIssueBase = s.pullRequest.mergedIntoIssueBase) →
      ∃ st : Stepping, roundEvent s at_ p = (st.s, st.effects) ∧ ProgressEntry.Keeps P st)
    (hreset : ∀ (P : List (String × Int64)) (st : Stepping) (ti : Nat), ProgressEntry.Keeps P st →
      ProgressEntry.Keeps P (resetForReplacement st ti).2)
    (hfields : ∀ (st : Stepping) (ti : Nat) (pr : PullRequest),
      let s' := (resetForReplacement st ti).2.s
      s'.ownsPullRequest pr = st.s.ownsPullRequest pr ∧ s'.pullRequest.state = st.s.pullRequest.state ∧
        s'.pullRequest.mergedIntoIssueBase = st.s.pullRequest.mergedIntoIssueBase) :
    EventKeeps step EventPullRequest := by
  refine eventKeeps_pullRequest_of_reset ?_ hround hreset hfields
  intro P st ti c n w hK hlt hst
  rcases hK with hb | hi
  · exact Or.inl (hb.grows (ProgressEntry.grows_moveOn st ti c n w))
<<<<<<< HEAD
  · obtain ⟨hs, hok⟩ := standing_implementing hst
    refine moveOn_keeps (ProgressEntry.Keeps.start hi) hlt ?_
      (fun hm => absurd (hst.symm.trans hm) (by decide)) (fun _ hx _ => hx) c n w
||||||| merged common ancestors
  · obtain ⟨hs, hok⟩ := standing_implementing hst
    refine moveOn_keeps (ProgressEntry.Keeps.start hi) hlt ?_ (fun x hx _ => hx) c n w
=======
  · obtain ⟨hs, hok⟩ := standing_step hst
    refine moveOn_keeps (ProgressEntry.Keeps.start hi) hlt ?_ (fun x hx _ => hx) c n w
>>>>>>> 547127feac86971aed9b1fa7562948293e53745d
    rcases hs with hs | hs
    · exact Or.inl ⟨hs, hok⟩
    · exact Or.inr ⟨hs, (hi.2.2.1 _ (getD_mem hlt)).1 hs⟩

theorem eventKeeps_pullRequest : EventKeeps step EventPullRequest := by
  apply eventKeeps_pullRequest_of_replacement


/-! ## `Settle` -/

theorem eventKeeps_settle_of_reruns
    (hCarried : ∀ (P : List (String × Int64)) (st : Stepping), ProgressEntry.Keeps P st →
      ProgressEntry.Keeps P (oweCarriedReruns st)) : EventKeeps step EventSettle := by
  refine ProgressSettle.eventKeeps_settle_of_reruns (fun _ st h => ProgressReport.settleAttestations_keeps st h)
    (fun st t mb c reason n => ProgressEntry.grows_enter st t mb c reason n)
    (fun Q st id why hK hlt h0 => ?_) (fun _ _ ti hK _ => rejoinAttester_keeps hK ti) hCarried
  rw [← returnInput_moved]
  rcases hK with hb | hi
  · exact Or.inl (hb.grows (ProgressEntry.grows_returnInput _ _ _ _ _))
  · exact returnInput_keeps (ProgressEntry.Keeps.start hi) _ _ _ _ hlt (lastImplementation_step hi hlt h0)
      fun x hx _ => hx

theorem eventKeeps_settle : EventKeeps step EventSettle := by
  apply eventKeeps_settle_of_reruns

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

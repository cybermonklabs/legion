import Engine.Contracts

namespace Engine.V7.Contracts.Proofs.R9BSilent

open Engine.V6 TimedFleet

private theorem appliedDecisionHasCurrentRow {f g : World} {owed : Nat} {d : AuthoredDecision}
    (move : Move f .dispatch (.workCommitted owed d) g) :
    ∃ row, f.dispatch.issues d.key.issue = some row ∧ d.key = row.key d.key.issue ∧ row.active := by
  cases move
  expose_names
  rw [answers] at current
  exact ⟨_, current, authority.1, authority.2.2.2.2.1⟩

private theorem capturedAnswerHadCurrentKey {s t : WorkState} {transport owed : Nat} {who : Part}
    {d : AuthoredDecision} (move : WorkStep s who (.answer transport) t)
    (request : s.requests transport = some (.commit owed d))
    (fresh : s.engine.world.dispatch.decided owed = none) (done : t.engine.world.dispatch.decided owed = some d.work) :
    ∃ row, s.engine.world.dispatch.issues d.key.issue = some row ∧ d.key = row.key d.key.issue ∧ row.active := by
  cases move with
  | execute s duty next sent _ applied =>
    have same := Option.some.inj (sent.symm.trans request)
    subst duty
    exact appliedDecisionHasCurrentRow applied
  | replay =>
    change s.engine.world.dispatch.decided owed = some d.work at done
    rw [fresh] at done
    cases done
  | refuse s duty sent _ _ _ =>
    have same := Option.some.inj (sent.symm.trans request)
    subst duty
    simp [WorkState.refuse, fresh] at done

private theorem exactWorkAnswerFleet {s t : Fleet.State} {p transport}
    (move : Fleet.Step s p (.work (.answer transport)) t) :
    WorkStep s.work p (.answer transport) t.work := by
  cases move
  assumption

private theorem capturedNativeAnswerHadCurrentKey {s t : TimedFleet.State} {p transport owed} {d : AuthoredDecision}
    (move : TimedFleet.Step s p (.base (.work (.answer transport))) t)
    (request : s.fleet.workRequests transport = some (.commit owed d))
    (commit : NativeDrain.captureCommit s t (.base (.work (.answer transport))) d.key.issue (.workDecision, owed) = true) :
    s.current d.key := by
  have actual := TimedFleet.projectsFleet move
  have wrote : (NativeDrain.world s).dispatch.decided owed = none ∧
      (NativeDrain.world t).dispatch.decided owed = some d.work := by
    have observed : decide (owed = owed ∧ d.key.issue = d.key.issue ∧
        (NativeDrain.world s).agents.decisions owed = some d ∧
        (NativeDrain.world s).dispatch.decided owed = none ∧
        (NativeDrain.world t).dispatch.decided owed = some d.work) = true := by
      simpa only [NativeDrain.captureCommit, request] using commit
    exact (of_decide_eq_true observed).2.2.2
  exact capturedAnswerHadCurrentKey (exactWorkAnswerFleet actual) request wrote.1 wrote.2

private theorem newWorkerCapture {s : NativeDrain.State} {f g : TimedFleet.State} {p event}
    (move : ∀ id, event = .base (.work (.answer id)) → TimedFleet.Step f p (.base (.work (.answer id))) g)
    (w : NativeDrain.CommittedWorker)
    (present : w ∈ (s.afterFleet f event g).committedWorkers) :
    w ∈ s.committedWorkers ∨ f.current w.decision.key := by
  cases event <;> try exact Or.inl present
  case base event =>
    cases event <;> try exact Or.inl present
    case work action =>
      cases action <;> try exact Or.inl present
      case answer id =>
        let fresh := match f.fleet.workRequests id with
          | some (.commit owed decision) =>
            if NativeDrain.captureCommit f g (.base (.work (.answer id))) decision.key.issue (.workDecision, owed) &&
                decide ((s.rows decision.key.issue).effects (.workDecision, owed) =
                  some (⟨owed, .workDecision, .a2, decision.modeEpoch⟩ : OpaqueModeDrain.Effect)) then
              ((NativeDrain.world f).dispatch.obligations owed).map
                (fun clock => (⟨owed, decision, clock, (NativeDrain.world f).daemon.nudged owed⟩ : NativeDrain.CommittedWorker))
            else none
          | _ => none
        change w ∈ (match fresh with | some worker => worker :: s.committedWorkers | none => s.committedWorkers) at present
        cases request : f.fleet.workRequests id with
        | none => exact Or.inl (by simpa [fresh, request] using present)
        | some duty =>
          cases duty with
          | deliver _ => exact Or.inl (by simpa [fresh, request] using present)
          | commit owed decision =>
            by_cases commit : NativeDrain.captureCommit f g (.base (.work (.answer id))) decision.key.issue (.workDecision, owed) = true
            · by_cases stamp : (s.rows decision.key.issue).effects (.workDecision, owed) =
                  some ⟨owed, .workDecision, .a2, decision.modeEpoch⟩
              · cases stored : (NativeDrain.world f).dispatch.obligations owed with
                | none => exact Or.inl (by simpa [fresh, request, commit, stamp, stored] using present)
                | some clock =>
                  have member : w ∈ (⟨owed, decision, clock, (NativeDrain.world f).daemon.nudged owed⟩ :
                      NativeDrain.CommittedWorker) :: s.committedWorkers := by
                    simpa [fresh, request, commit, stamp, stored] using present
                  rcases List.mem_cons.mp member with rfl | old
                  · exact Or.inr (capturedNativeAnswerHadCurrentKey (move id rfl) request commit)
                  · exact Or.inl old
              · exact Or.inl (by simpa [fresh, request, stamp, commit] using present)
            · exact Or.inl (by simpa [fresh, request, commit] using present)

private theorem capturedWorkAnswer {s t : RuleRunner.State} {p e transport}
    (move : RuleRunner.Step Original s p e t)
    (captured : e.capturedFleet = some (.base (.work (.answer transport)))) :
    TimedFleet.Step s.fleet p (.base (.work (.answer transport))) t.fleet := by
  cases move <;> simp [RuleRunner.Event.capturedFleet, RuleRunner.EligibilityVerdict.event,
    ParentCapacityControls.enqueueEvent] at captured
  case fleet =>
    subst_vars
    exact Audit.originalStep (by assumption)
  case admission =>
    subst_vars
    cases ‹AdmissionControls.MoveWith _ _ _ _ _› <;> first | assumption |
      (cases ‹AdmissionControls.DispatchObservation _ _ _›) | contradiction
  case parent =>
    subst_vars
    rcases ParentCapacityControls.originalMoves (by assumption) with actual | ⟨_, observation⟩
    · exact actual
    · cases observation
  case gap =>
    cases ‹GapControls.Event› <;> simp at captured
    subst_vars
    cases ‹GapControls.Step _ _ _ _ _›
    assumption

private theorem attachedDoesNotAddCommittedWorker (s : RuleRunner.NativeState) (f : TimedFleet.State)
    (i : Nat) (next : OpaqueModeDrain.State) (e : OpaqueModeDrain.Event) :
    (s.afterAttachedMode f i next e).drain.committedWorkers = s.drain.committedWorkers := by
  unfold RuleRunner.NativeState.afterAttachedMode
  split
  · unfold NativeDrain.State.followAttached
    split <;> cases e <;> try rfl
    all_goals unfold NativeDrain.State.switchAttachedGrants; cases next.phase <;> rfl
  · rfl

private theorem stepWorkerCapture {s t : RuleRunner.State} {p e}
    (move : RuleRunner.Step Original s p e t) (limits : Limits)
    (configured : s.native.limits = some limits) (worker : NativeDrain.CommittedWorker)
    (present : worker ∈ t.native.drain.committedWorkers) :
    worker ∈ s.native.drain.committedWorkers ∨ s.fleet.current worker.decision.key := by
  cases captured : e.capturedFleet with
  | some e' =>
    have enabled : s.native.limits.isSome = true := by rw [configured]; rfl
    have after := move.captureEdge enabled captured
    rw [after.2.1] at present
    exact newWorkerCapture (fun _ label => capturedWorkAnswer move (captured.trans (congrArg some label))) worker present
  | none =>
    apply Or.inl
    cases move <;> try solve | exact present | cases captured
    case mode => exact attachedDoesNotAddCommittedWorker _ _ _ _ _ ▸ present
    case gap =>
      cases ‹GapControls.Event› <;> try solve | cases captured
      all_goals simpa only [RuleRunner.NativeState.captureGap, configured, RuleRunner.NativeState.afterFleet] using present
    case drain =>
      expose_names
      cases move <;> try solve | exact present | cases identified
    case releaseEndInput => unfold RuleRunner.NativeState.recordReleaseEnd at present; split at present <;> exact present
    case ingress => cases ‹RuleRunner.Ingress› <;> exact present

/-- Every captured committed worker has an actual work answer authorized on
its exact active run, not just a transport reply or a replay. -/
theorem committedWorkerHasCurrentOrigin (r : Runner Original) (boot : Boots r) (limits : Limits)
    (configured : ∀ n, (r.state n).native.limits = some limits) (n : Nat) (worker : NativeDrain.CommittedWorker)
    (present : worker ∈ (r.state n).native.drain.committedWorkers) :
    ∃ m < n, (timed (r.state m)).current worker.decision.key := by
  induction n with
  | zero =>
    obtain ⟨_, _, _, _, _, blank⟩ := boot
    rw [blank] at present
    cases present
  | succ n prior =>
    cases sender : r.senderEvent n with
    | some a =>
      rw [((r.senderMoveAt n a).mp sender).2.1] at present
      obtain ⟨m, earlier, current⟩ := prior present
      exact ⟨m, Nat.lt_trans earlier (Nat.lt_succ_self _), current⟩
    | none =>
      have valid := r.valid n
      rw [sender] at valid
      have actual : RuleRunner.Step Original (r.state n) (r.owner n) (r.event n) (r.state (n+1)) :=
        by simpa only [Runner.policy, ite_self] using valid.1
      rcases stepWorkerCapture actual limits (configured n) worker present with old | current
      · obtain ⟨m, earlier, source⟩ := prior old
        exact ⟨m, Nat.lt_trans earlier (Nat.lt_succ_self _), source⟩
      · exact ⟨n, Nat.lt_succ_self _, current⟩

#print axioms committedWorkerHasCurrentOrigin

end Engine.V7.Contracts.Proofs.R9BSilent

import Engine.Proofs.R9A.DutyClockFrame
import Engine.Proofs.Outbox.DrainPhase

namespace Engine.V7.Contracts.Proofs.R9ARecovery

open Engine.V6 TimedFleet

private theorem foreignDutyControlKeepsNudge (rules : Rules) (s : RuleRunner.State)
    (owner issue id epoch : Nat) (phase : OpaqueModeDrain.Phase) (action : Option (Option OpaqueModeDrain.Mode))
    (foreign : issue ≠ owner) :
    (rules.afterDutyDrain s owner phase epoch action).workerNudges (issue, id) = s.native.dutyDrain.workerNudges (issue, id) := by
  unfold RuleRunner.Rules.afterDutyDrain
  split
  · rfl
  · cases phase with
    | active old =>
      cases action with
      | none => rfl
      | some result => cases result <;> cases old <;> rfl
    | draining old target =>
      cases action with
      | none => rfl
      | some result =>
        cases result <;> simp [NativeDutyDrain.State.installWorkerNudges, foreign]

private theorem fenceDutyControlKeepsNudge (rules : Rules) (s : RuleRunner.State)
    (owner issue id epoch : Nat) (mode : OpaqueModeDrain.Mode) :
    (rules.afterDutyDrain s owner (.active mode) epoch (some none)).workerNudges (issue, id) =
      s.native.dutyDrain.workerNudges (issue, id) := by
  unfold RuleRunner.Rules.afterDutyDrain
  split
  · rfl
  · cases mode <;> rfl

private theorem seededDifferentKeepsNudge (s : NativeDutyDrain.State) (owner attempt allocated fence issue id : Nat)
    (worker : NativeDrain.CommittedWorker) (different : id ≠ allocated) :
    (s.seedWorkerNudge owner attempt allocated fence worker).workerNudges (issue, id) = s.workerNudges (issue, id) := by
  have notAddress : (issue, id) ≠ (owner, allocated) := fun equal => different (congrArg Prod.snd equal)
  cases nudge : worker.nudge with
  | none => simp [NativeDutyDrain.State.seedWorkerNudge, nudge]
  | some stamp => simp [NativeDutyDrain.State.seedWorkerNudge, nudge, put, notAddress]

private theorem attachedKeepsExistingNudge {s t : RuleRunner.State} {p event}
    (move : RuleRunner.Step Original s p (.mode event) t) (query id : Nat)
    (noExit : ¬ Outbox.DrainExitLabel s (.mode event) query) :
    t.native.dutyDrain.workerNudges (query, id) = s.native.dutyDrain.workerNudges (query, id) := by
  cases move
  expose_names
  cases move <;> try rfl
  case fence =>
    expose_names
    simp only [RuleRunner.Rules.afterAttachedDutyDrain, active]
    exact fenceDutyControlKeepsNudge _ _ _ _ _ _ _
  case finishSwitch =>
    expose_names
    have foreign : query ≠ issue := fun same => noExit (Or.inr (Or.inr ⟨same.symm ▸ bound, Or.inl ⟨_, _, rfl⟩⟩))
    simp only [RuleRunner.Rules.afterAttachedDutyDrain]
    exact foreignDutyControlKeepsNudge _ _ _ _ _ _ _ _ foreign
  case abortSwitch =>
    expose_names
    have foreign : query ≠ issue := fun same => noExit (Or.inr (Or.inr ⟨same.symm ▸ bound, Or.inr ⟨_, rfl⟩⟩))
    simp only [RuleRunner.Rules.afterAttachedDutyDrain]
    exact foreignDutyControlKeepsNudge _ _ _ _ _ _ _ _ foreign

private theorem nativeKeepsExistingNudge {s t : RuleRunner.State} {p event}
    (move : RuleRunner.Step Original s p (.drain event) t) (query id : Nat)
    (owed : (NativeDrain.world s.fleet).dispatch.obligations id ≠ none)
    (noExit : ¬ Outbox.DrainExitLabel s (.drain event) query) :
    t.native.dutyDrain.workerNudges (query, id) = s.native.dutyDrain.workerNudges (query, id) := by
  cases move
  expose_names
  cases move <;> try rfl
  case fence =>
    expose_names
    cases identified
    simp only [RuleRunner.Rules.afterNativeDutyDrain, active]
    exact fenceDutyControlKeepsNudge _ _ _ _ _ _ _
  case finishSwitch =>
    expose_names
    cases identified
    have foreign : query ≠ issue := by
      intro same
      subst query
      exact noExit (Or.inl ⟨_, _, rfl⟩)
    simp only [RuleRunner.Rules.afterNativeDutyDrain]
    exact foreignDutyControlKeepsNudge _ _ _ _ _ _ _ _ foreign
  case abortSwitch =>
    expose_names
    cases identified
    have foreign : query ≠ issue := by
      intro same
      subst query
      exact noExit (Or.inr (Or.inl ⟨_, rfl⟩))
    simp only [RuleRunner.Rules.afterNativeDutyDrain]
    exact foreignDutyControlKeepsNudge _ _ _ _ _ _ _ _ foreign
  case transfer =>
    expose_names
    simp only [RuleRunner.Rules.afterNativeDutyDrain]
    split <;> rfl
  case cancelWorkerReservation =>
    expose_names
    cases identified
    cases successor with
    | none => rfl
    | some allocated =>
      obtain ⟨_, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, fresh, _, _⟩ := allowed
      have different : id ≠ allocated := fun same => owed (by simpa only [same] using fresh)
      let fence := (s.native.drain.ledger s.fleet issue).epoch
      change (if s.native.limits.isNone || Original.dropsDutyHandover then s.native.dutyDrain else
        (s.native.dutyDrain.inherit (NativeDrain.writeWorkerRedecision s.fleet source (some allocated))
          issue (fence-1) allocated (.workDecision, source.obligation)).seedWorkerNudge issue attempt allocated fence source
        ).workerNudges (query, id) = _
      split
      · rfl
      · exact seededDifferentKeepsNudge _ _ _ _ _ _ _ source different

private theorem keepsExistingNudge {s t : RuleRunner.State} {p event}
    (move : RuleRunner.Step Original s p event t) (issue id : Nat)
    (owed : (world s).dispatch.obligations id ≠ none)
    (noExit : ¬ Outbox.DrainExitLabel s event issue) :
    t.native.dutyDrain.workerNudges (issue, id) = s.native.dutyDrain.workerNudges (issue, id) := by
  by_cases native : ∃ e, event = .drain e
  · obtain ⟨e, rfl⟩ := native
    exact nativeKeepsExistingNudge move issue id owed noExit
  by_cases attached : ∃ e, event = .mode e
  · obtain ⟨e, rfl⟩ := attached
    exact attachedKeepsExistingNudge move issue id noExit
  cases move <;> first
  | rfl
  | cases ‹RuleRunner.Ingress› <;> rfl
  | unfold RuleRunner.NativeState.recordReleaseEnd; split <;> rfl
  | unfold RuleRunner.NativeState.captureFleet; split <;> rfl
  | unfold RuleRunner.NativeState.captureGap; split <;> first | rfl | (split <;> rfl)
  | unfold NativeDutyDrain.State.record; split <;> rfl
  | skip
  case mode => exact (attached ⟨_, rfl⟩).elim
  case drain => exact (native ⟨_, rfl⟩).elim

/-- An installed nudge cannot be replaced before its own cutover. Another
issue's compare-and-set is out of scope; new cancellations require fresh IDs. -/
theorem installedNudgeStaysBeforeExactExit (r : Runner Original) (start finish issue id : Nat)
    (later : start ≤ finish) (clock : OwedRecord)
    (saved : (world (r.state start)).dispatch.obligations id = some clock)
    (noExit : ∀ n, start ≤ n → n < finish → ¬ Outbox.DrainExitLabel (r.state n) (r.event n) issue) :
    (world (r.state finish)).dispatch.obligations id = some clock ∧
    (r.state finish).native.dutyDrain.workerNudges (issue, id) = (r.state start).native.dutyDrain.workerNudges (issue, id) := by
  obtain ⟨k, rfl⟩ := Nat.exists_eq_add_of_le later
  clear later
  revert noExit
  induction k with
  | zero => intro _; exact ⟨saved, rfl⟩
  | succ k previous =>
    intro noExit
    have old := previous (fun m after before => noExit m after (by omega))
    refine ⟨R9A.workDeadlineStable r (start+k) id clock old.1, ?_⟩
    cases sender : r.senderEvent (start+k) with
    | some action =>
      rw [← Nat.add_assoc, ((r.senderMoveAt (start+k) action).mp sender).2.1]
      exact old.2
    | none =>
      have step := r.valid (start+k)
      rw [sender] at step
      exact (keepsExistingNudge (by simpa [Runner.policy, Nat.add_assoc] using step.1) issue id (by simp [old.1])
        (noExit (start+k) (by omega) (by omega))).trans old.2

#print axioms installedNudgeStaysBeforeExactExit

end Engine.V7.Contracts.Proofs.R9ARecovery

import Engine.Proofs.R9A.DutyClockFrame

namespace Engine.V7.Contracts.Proofs.R9ARecovery

open Engine.V6 TimedFleet

private theorem afterDutyDrainKeepsInheritance (rules : Rules) (s : RuleRunner.State)
    (issue : Nat) (phase : OpaqueModeDrain.Phase) (epoch : Nat)
    (action : Option (Option OpaqueModeDrain.Mode)) :
    (rules.afterDutyDrain s issue phase epoch action).inherited = s.native.dutyDrain.inherited := by
  unfold RuleRunner.Rules.afterDutyDrain
  split
  · rfl
  · cases phase with
    | active old =>
      cases action with
      | none => rfl
      | some target => cases target <;> cases old <;> rfl
    | draining old target =>
      cases action with
      | none => rfl
      | some action => cases action <;> rfl

private theorem afterAttachedDutyDrainKeepsInheritance (rules : Rules) (s : RuleRunner.State)
    (issue : Nat) (event : OpaqueModeDrain.Event) :
    (rules.afterAttachedDutyDrain s issue event).inherited = s.native.dutyDrain.inherited := by
  cases event <;> first | rfl | exact afterDutyDrainKeepsInheritance _ _ _ _ _ _

private theorem inheritDifferent (s : NativeDutyDrain.State) (f : TimedFleet.State)
    (issue epoch allocated : Nat) (address : NativeDrain.Addr) (query generation id : Nat)
    (different : id ≠ allocated) :
    (s.inherit f issue epoch allocated address).inherited (query, generation, .work id) =
      s.inherited (query, generation, .work id) := by
  have notAddress : ((query, generation, .work id) : NativeDutyDrain.Address) ≠ (issue, epoch, .work allocated) :=
    fun equal => different (NativeDuties.Duty.work.inj (congrArg (fun a : NativeDutyDrain.Address => a.2.2) equal))
  simp [NativeDutyDrain.State.inherit, put, notAddress]

private theorem seedWorkerKeepsInheritance (s : NativeDutyDrain.State) (issue attempt owed fence : Nat)
    (source : NativeDrain.CommittedWorker) :
    (s.seedWorkerNudge issue attempt owed fence source).inherited = s.inherited := by
  unfold NativeDutyDrain.State.seedWorkerNudge
  split <;> rfl

private theorem afterNativeDutyDrainKeepsExistingInheritance {rules : Rules} {s : RuleRunner.State}
    {i : IssueId} {f g : TimedFleet.State} {p e next}
    (move : NativeDrain.Step s.native.drain f p e next g) (issue epoch id : Nat)
    (present : (NativeDrain.world f).dispatch.obligations id ≠ none) :
    (rules.afterNativeDutyDrain s i g e).inherited (issue, epoch, .work id) =
      s.native.dutyDrain.inherited (issue, epoch, .work id) := by
  let ledger := s.native.drain.ledger s.fleet i
  cases move <;> simp only [RuleRunner.Rules.afterNativeDutyDrain] <;> try rfl
  case fence | abortSwitch =>
    exact congrFun (afterDutyDrainKeepsInheritance rules s i ledger.phase ledger.epoch (some none))
      (issue, epoch, .work id)
  case finishSwitch =>
    expose_names
    exact congrFun (afterDutyDrainKeepsInheritance rules s i ledger.phase ledger.epoch (some (some target)))
      (issue, epoch, .work id)
  case transfer =>
    expose_names
    have different : id ≠ id_1 := fun equal => present (by simpa only [equal] using fresh)
    split
    · rfl
    · exact inheritDifferent _ _ _ _ _ _ issue epoch id different
  case cancelWorkerReservation =>
    expose_names
    cases successor with
    | none => rfl
    | some allocated =>
      obtain ⟨_, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, fresh, _, _⟩ := allowed
      have different : id ≠ allocated := fun equal => present (by simpa only [equal] using fresh)
      change (if s.native.limits.isNone || rules.dropsDutyHandover then s.native.dutyDrain else
          (s.native.dutyDrain.inherit (NativeDrain.writeWorkerRedecision f source (some allocated))
            i (ledger.epoch - 1) allocated (.workDecision, source.obligation)).seedWorkerNudge
            i attempt allocated ledger.epoch source).inherited (issue, epoch, .work id) = _
      split
      · rfl
      · rw [seedWorkerKeepsInheritance]
        exact inheritDifferent _ _ _ _ _ _ issue epoch id different

private theorem stepKeepsExistingInheritance {s t : RuleRunner.State} {p e}
    (move : RuleRunner.Step Original s p e t) (issue epoch id : Nat)
    (present : (world s).dispatch.obligations id ≠ none) :
    t.native.dutyDrain.inherited (issue, epoch, .work id) =
      s.native.dutyDrain.inherited (issue, epoch, .work id) := by
  cases move <;> first
  | rfl
  | exact congrFun (afterAttachedDutyDrainKeepsInheritance _ _ _ _) _
  | exact afterNativeDutyDrainKeepsExistingInheritance (by assumption) _ _ _ present
  | cases ‹RuleRunner.Ingress› <;> rfl
  | unfold RuleRunner.NativeState.recordReleaseEnd; split <;> rfl
  | unfold RuleRunner.NativeState.captureFleet; split <;> rfl
  | unfold RuleRunner.NativeState.captureGap; split <;> first | rfl | (split <;> rfl)
  | unfold NativeDutyDrain.State.record; split <;> rfl

/-- A transfer's successor cannot acquire a different lineage: every new
inheritance write must allocate a fresh obligation ID. -/
theorem inheritedWorkClockPersists (r : Runner Original) (n m issue epoch id : Nat)
    (later : n ≤ m) (owed : OwedRecord) (stored : (world (r.state n)).dispatch.obligations id = some owed) :
    (world (r.state m)).dispatch.obligations id = some owed ∧
    (r.state m).native.dutyDrain.inherited (issue, epoch, .work id) =
      (r.state n).native.dutyDrain.inherited (issue, epoch, .work id) := by
  obtain ⟨k, rfl⟩ := Nat.exists_eq_add_of_le later
  clear later
  induction k with
  | zero => exact ⟨stored, rfl⟩
  | succ k previous =>
    have keepsOwed := R9A.workDeadlineStable r (n+k) id owed previous.1
    refine ⟨keepsOwed, ?_⟩
    cases sender : r.senderEvent (n+k) with
    | some action =>
      rw [show n + (k+1) = (n+k)+1 by omega, ((r.senderMoveAt (n+k) action).mp sender).2.1]
      exact previous.2
    | none =>
      have valid := r.valid (n+k)
      rw [sender] at valid
      have move : RuleRunner.Step Original (r.state (n+k)) (r.owner (n+k)) (r.event (n+k))
          (r.state ((n+k)+1)) := by simpa [Runner.policy] using valid.1
      exact (stepKeepsExistingInheritance move issue epoch id (by simp [previous.1])).trans previous.2

#print axioms inheritedWorkClockPersists

end Engine.V7.Contracts.Proofs.R9ARecovery

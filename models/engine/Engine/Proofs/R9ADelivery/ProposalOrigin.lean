import Engine.Proofs.R9ADelivery.DrainAlignment
import Engine.Proofs.R9ADelivery.InitialDrain

namespace Engine.V7.Contracts.Proofs.R9ADelivery

open Engine.V6 TimedFleet

private theorem modeActionKeepsProposals (rules : Rules) (s : RuleRunner.State) (i epoch : Nat)
    (phase : OpaqueModeDrain.Phase) (action : Option (Option OpaqueModeDrain.Mode)) :
    (rules.afterDutyDrain s i phase epoch action).proposals = s.native.dutyDrain.proposals := by
  unfold RuleRunner.Rules.afterDutyDrain
  split
  · rfl
  · split <;> first | rfl | (cases ‹OpaqueModeDrain.Mode› <;> rfl)

private theorem attachedKeepsProposals (rules : Rules) (s : RuleRunner.State) (i : Nat) (event : OpaqueModeDrain.Event) :
    (rules.afterAttachedDutyDrain s i event).proposals = s.native.dutyDrain.proposals := by
  cases event <;> first | rfl | exact modeActionKeepsProposals _ _ _ _ _ _

private theorem drainKeepsProposals (rules : Rules) (s : RuleRunner.State) (i : Nat) (f : TimedFleet.State)
    (event : NativeDrain.Event) :
    (rules.afterNativeDutyDrain s i f event).proposals = s.native.dutyDrain.proposals := by
  cases event <;> try first | rfl | exact modeActionKeepsProposals _ _ _ _ _ _
  case transfer owner addr obligation =>
    change (if s.native.limits.isNone || rules.dropsDutyHandover then s.native.dutyDrain else
      s.native.dutyDrain.inherit f i ((s.native.drain.ledger s.fleet i).epoch - 1) obligation addr).proposals =
        s.native.dutyDrain.proposals
    split <;> rfl
  case cancelWorkerReservation owner attempt source successor =>
    cases successor with
    | none => rfl
    | some id =>
      let epoch := (s.native.drain.ledger s.fleet i).epoch
      change (if s.native.limits.isNone || rules.dropsDutyHandover then s.native.dutyDrain else
        (s.native.dutyDrain.inherit f i (epoch - 1) id (.workDecision, source.obligation)).seedWorkerNudge
          i attempt id epoch source).proposals = s.native.dutyDrain.proposals
      split
      · rfl
      · unfold NativeDutyDrain.State.seedWorkerNudge
        split <;> rfl

private theorem capturedFleetKeepsProposals (s : RuleRunner.NativeState) (f g : TimedFleet.State) (e : TimedFleet.Event) :
    (s.captureFleet f e g).dutyDrain.proposals = s.dutyDrain.proposals := by
  unfold RuleRunner.NativeState.captureFleet
  split <;> rfl

private theorem capturedGapKeepsProposals (s : RuleRunner.NativeState) (f g : TimedFleet.State) (e : GapControls.Event) :
    (s.captureGap f e g).dutyDrain.proposals = s.dutyDrain.proposals := by
  cases h : s.limits <;> cases e <;> simp only [RuleRunner.NativeState.captureGap, h] <;>
    first | rfl | exact capturedFleetKeepsProposals _ _ _ _

private theorem proposalFrame {rules : Rules} {s t : RuleRunner.State} {p e} (step : RuleRunner.Step rules s p e t)
    (issue old : Nat) (duty : NativeDuties.Duty) (record : NativeDutyDrain.Disposition)
    (written : t.native.dutyDrain.proposals (issue, old, duty) = some record) :
    s.native.dutyDrain.proposals (issue, old, duty) = some record ∨
      (e = .dutyDrain issue old duty record ∧ record.conclusion = .carry ∧
       s.dutyDrainMayRecord issue old duty record ∧ s.native.dutyDrain.proposals (issue, old, duty) = none) := by
  cases step <;> try exact Or.inl written
  case gap =>
    apply Or.inl
    rw [capturedGapKeepsProposals] at written
    exact written
  case mode =>
    apply Or.inl
    rw [attachedKeepsProposals] at written
    exact written
  case drain =>
    apply Or.inl
    rw [drainKeepsProposals] at written
    exact written
  case ingress =>
    cases ‹RuleRunner.Ingress› <;> exact Or.inl written
  case releaseEndInput =>
    expose_names
    have stable : (s.native.recordReleaseEnd s.fleet.fleet.release episode).dutyDrain.proposals =
        s.native.dutyDrain.proposals := by
      unfold RuleRunner.NativeState.recordReleaseEnd
      split <;> rfl
    apply Or.inl
    rw [stable] at written
    exact written
  case dutyDrain =>
    expose_names
    cases h : disposition.conclusion
    case handled => exact Or.inl (by simpa only [NativeDutyDrain.State.record, h] using written)
    case cancelled => exact Or.inl (by simpa only [NativeDutyDrain.State.record, h] using written)
    case carry =>
      change ((s.native.dutyDrain.record i epoch duty_1 disposition).proposals (issue, old, duty)) = some record at written
      by_cases same : (issue, old, duty) = (i, epoch, duty_1)
      · obtain ⟨sameIssue, rest⟩ := Prod.mk.inj same
        obtain ⟨sameEpoch, sameDuty⟩ := Prod.mk.inj rest
        subst issue
        subst old
        subst duty
        have exactRecord : disposition = record := by
          simpa [NativeDutyDrain.State.record, h, put] using written
        subst record
        refine Or.inr ⟨rfl, h, allowed, ?_⟩
        rcases allowed.2.2.2.2 with ⟨_, _, ⟨empty, _⟩ | ⟨_, _, _, notCarry, _⟩⟩
        · exact empty
        · exact (notCarry h).elim
      · exact Or.inl (by simpa [NativeDutyDrain.State.record, h, put, same] using written)
  all_goals apply Or.inl; rw [capturedFleetKeepsProposals] at written; exact written

/-- The exact stored carry was proposed by Dispatch once. Fence, switch,
transport, and worker transfer do not author a typed proposal. -/
theorem carryProposalHasExactOrigin {rules : Rules} (r : Runner rules) (boot : Boots r)
    (n issue old : Nat) (duty : NativeDuties.Duty) (record : NativeDutyDrain.Disposition)
    (saved : (r.state n).native.dutyDrain.proposals (issue, old, duty) = some record) :
    ∃ m < n, r.event m = .dutyDrain issue old duty record ∧ record.conclusion = .carry ∧
      (r.state m).dutyDrainMayRecord issue old duty record ∧
      (r.state m).native.dutyDrain.proposals (issue, old, duty) = none ∧
      (r.state (m + 1)).native.dutyDrain.proposals (issue, old, duty) = some record := by
  induction n with
  | zero =>
    rw [boot.2.2.2.2.2] at saved
    cases saved
  | succ n ih =>
    cases sender : r.senderEvent n with
    | some action =>
      rw [((r.senderMoveAt n action).mp sender).2.1] at saved
      obtain ⟨m, earlier, facts⟩ := ih saved
      exact ⟨m, Nat.lt_succ_of_lt earlier, facts⟩
    | none =>
      have valid := r.valid n
      rw [sender] at valid
      rcases proposalFrame valid.1 issue old duty record saved with prior | exactWrite
      · obtain ⟨m, earlier, facts⟩ := ih prior
        exact ⟨m, Nat.lt_succ_of_lt earlier, facts⟩
      · exact ⟨n, Nat.lt_succ_self _, exactWrite.1, exactWrite.2.1, exactWrite.2.2.1, exactWrite.2.2.2, saved⟩

#print axioms carryProposalHasExactOrigin

/-- The actual proposal must belong to the same fence whose epoch
addresses the debt. An earlier drain cannot author this proposal. -/
theorem carryProposalBelongsToFence (r : Runner Original) (boot : Boots r) {limits : Limits}
    (configured : (r.state 0).native.limits = some limits) {n issue old fence : Nat}
    {duty : NativeDuties.Duty} {record : NativeDutyDrain.Disposition}
    (fenced : DutyFenceAt r issue old fence)
    (saved : (r.state n).native.dutyDrain.proposals (issue, old, duty) = some record) :
    ∃ m, fence < m ∧ m < n ∧ DutyDrainAt (r.state m) issue old ∧
      r.event m = .dutyDrain issue old duty record ∧ record.conclusion = .carry ∧
      (r.state m).native.dutyDrain.proposals (issue, old, duty) = none ∧
      (r.state (m + 1)).native.dutyDrain.proposals (issue, old, duty) = some record := by
  obtain ⟨m, before, event, carry, allowed, fresh, recorded⟩ :=
    carryProposalHasExactOrigin r boot n issue old duty record saved
  obtain ⟨_, _, stamp, _, target, phase, _⟩ := allowed
  obtain ⟨prior, generation, earlier, real, history⟩ :=
    initialDrainingCutHasExactFence r boot configured m issue .a2 target phase
  have aligned := (history m earlier (Nat.le_refl _)).2
  have declared : ((r.state m).native.drain.ledger (timed (r.state m)) issue).epoch = old + 1 := stamp
  have sameEpoch : generation = old := Nat.add_right_cancel (aligned.symm.trans declared)
  subst generation
  obtain ⟨active, modeEpoch, next, label⟩ := fenced
  have same := uniqueIssueFenceAtEpoch r configured
    (show IssueFenceAt r issue old fence .a2 next from ⟨active, modeEpoch, label⟩) real
  exact ⟨m, same.symm ▸ earlier, before, ⟨stamp, target, phase⟩, event, carry, fresh, recorded⟩

#print axioms carryProposalBelongsToFence

end Engine.V7.Contracts.Proofs.R9ADelivery

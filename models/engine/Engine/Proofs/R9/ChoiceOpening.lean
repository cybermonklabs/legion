import Engine.Contracts

namespace Engine.V7.Contracts.Proofs.R9

open Engine.V6 TimedFleet

private theorem opensCandidate {rules : Rules} {s t : RuleRunner.State} {owner key owed}
    (selected : RuleRunner.Step rules s owner (.openChoice key owed) t) :
    ∃ since limits, s.native.limits = some limits ∧ s.native.choice.candidate key since ∧
      (world s).dispatch.obligations owed = none ∧ t.native.choice.opened key = some owed ∧
      (world t).dispatch.obligations owed = some ⟨key, since, since + limits.choice key.issue⟩ := by
  cases selected
  expose_names
  refine ⟨since, limits, configured, candidate, fresh.2, ?_, ?_⟩
  · simp [NativeChoice.State.openChoice, put]
  · exact NativeChoice.openOwedRecordsChoice s.fleet key owed since (limits.choice key.issue)

/-- Choosing an actual opening handler uses the original source timestamp,
not the later selection time or the process that happens to be live. -/
theorem selectedChoiceOpensExactDebt (r : Runner Original) (n : Nat) (key : EscalationKey) (owed : Nat)
    (selected : r.event n = .openChoice key owed) :
    ∃ since, (r.state n).native.choice.candidate key since ∧
      (world (r.state n)).dispatch.obligations owed = none ∧
      (r.state (n + 1)).native.choice.opened key = some owed ∧
      (world (r.state (n + 1))).dispatch.obligations owed = some ⟨key, since, since + r.limits.choice key.issue⟩ := by
  have step := r.nativeStepAt n _ selected (by intro a impossible; cases impossible)
  obtain ⟨since, limits, configured, origin, fresh, id, actual⟩ := opensCandidate step
  have initial : (r.state 0).native.limits = some limits := (r.configurationIsImmutable n).symm.trans configured
  have same : r.limits = limits := by simp [Runner.limits, initial]
  exact ⟨since, origin, fresh, id, by rw [same]; exact actual⟩

private def UniqueCandidate (s : NativeChoice.State) : Prop :=
  ∀ key a b, s.candidate key a → s.candidate key b → a = b

private theorem captureChoiceUnique (s : RuleRunner.NativeState) (f t : TimedFleet.State)
    (prior : UniqueCandidate s.choice) : UniqueCandidate (s.captureChoice f t) := by
  unfold RuleRunner.NativeState.captureChoice
  split
  · exact fun key => NativeChoice.State.captureKeepsUnique key (prior key)
  · exact prior

private theorem captureFleetUnique (s : RuleRunner.NativeState) (f : TimedFleet.State) (e : TimedFleet.Event)
    (t : TimedFleet.State) (prior : UniqueCandidate s.choice) : UniqueCandidate (s.captureFleet f e t).choice := by
  change UniqueCandidate (if s.limits.isSome && NativeChoice.observesFleet e then s.choice.capture f t else s.choice)
  split
  · exact fun key => NativeChoice.State.captureKeepsUnique key (prior key)
  · exact prior

private theorem captureGapUnique (s : RuleRunner.NativeState) (f : TimedFleet.State) (e : GapControls.Event)
    (t : TimedFleet.State) (prior : UniqueCandidate s.choice) : UniqueCandidate (s.captureGap f e t).choice := by
  unfold RuleRunner.NativeState.captureGap
  cases s.limits with
  | none => exact prior
  | some limits => cases e <;> first | exact prior | exact captureFleetUnique _ _ _ _ prior

private theorem stepChoiceUnique {rules : Rules} {s t : RuleRunner.State} {owner label}
    (move : RuleRunner.Step rules s owner label t) (prior : UniqueCandidate s.native.choice) :
    UniqueCandidate t.native.choice := by
  cases move <;> first
  | exact prior
  | exact captureFleetUnique _ _ _ _ prior
  | exact captureGapUnique _ _ _ _ prior
  | exact captureChoiceUnique _ _ _ prior
  | exact fun key a b ha hb => prior key a b ha.2 hb.2
  | expose_names; cases event <;> exact prior
  | unfold RuleRunner.NativeState.recordReleaseEnd; split <;> exact prior
  | expose_names; cases e <;> first | exact prior | exact captureChoiceUnique _ _ _ prior

/-- The choice clock of a current candidate is unambiguous in every booted
composed run. Transport, retry and replay cannot introduce a second onset. -/
theorem choiceCandidateHasOneOnset (r : Runner Original) (boot : Boots r) (n : Nat)
    (key : EscalationKey) (a b : Nat) (first : (r.state n).native.choice.candidate key a)
    (second : (r.state n).native.choice.candidate key b) : a = b := by
  have distinct (k : Nat) : UniqueCandidate (r.state k).native.choice := by
    induction k with
    | zero =>
      rw [boot.2.2.2.2.2]
      exact fun _ _ _ impossible _ => impossible.elim
    | succ k prior =>
      have valid := r.valid k
      cases tagged : r.senderEvent k with
      | none =>
        rw [tagged] at valid
        exact stepChoiceUnique valid.1 prior
      | some a =>
        have same := ((r.senderMoveAt k a).mp tagged).2.1
        rw [same]
        exact prior
  exact distinct n key a b first second

#print axioms choiceCandidateHasOneOnset

#print axioms selectedChoiceOpensExactDebt

end Engine.V7.Contracts.Proofs.R9

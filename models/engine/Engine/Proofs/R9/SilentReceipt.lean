import Engine.Contracts

namespace Engine.V7.Contracts.Proofs.R9

open Engine.V6 TimedFleet

/-- The installed architect's open work duty offers a new intake at a
quiet sample. Transport replay is not a guard of this typed receipt. -/
theorem workDutyDeliveryOffered (r : Runner Original) (n id : Nat) (key : EscalationKey) (attempt : SessionId)
    (opened : DutyOpen (r.state n) key (.work id)) (current : (timed (r.state n)).current key)
    (reader : NativeSilentArchitect (r.state n) key attempt)
    (unread : (r.state n).native.duties.reads (.work id, attempt) = none)
    (quiet : (r.state n).native.pendingInput = none) (mode : (r.state n).keepsMode (timed (r.state n))) :
    DutyDeliveryEnabled r n (.work id) attempt := by
  let s := r.state n
  let next := { s.native.duties with reads := put s.native.duties.reads (.work id, attempt) (some key) }
  obtain ⟨live, owns, stamp⟩ := reader
  have act : NativeDuties.Step s.native.duties s.fleet s.native.finalization .daemon
      (.delivery (.work id) attempt) next s.fleet s.native.finalization :=
    .delivery _ _ _ _ _ key opened current live ⟨unread, trivial⟩
  refine ⟨⟨next, s.fleet, s.native.finalization, act, mode, ?_⟩, ?_⟩
  · intro actual recorded
    have same : key = actual := Option.some.inj (by simpa [next, put] using recorded)
    subst actual
    exact Or.inr ⟨owns, Or.inl stamp⟩
  · have original : r.policy n = Original := by simp [Runner.policy]
    rw [original]
    exact Or.inr (Or.inl (by simp [RuleRunner.Rules.allowsNormal, quiet]))

private theorem matchingIntakeWritesWork {s t : RuleRunner.State} {id : Nat} {attempt : SessionId}
    (actual : RuleRunner.Step Original s .daemon (.dutyInput (.work id) attempt) t)
    (enabled : ∃ next fleet z, NativeDuties.Step s.native.duties s.fleet s.native.finalization
      .daemon (.delivery (.work id) attempt) next fleet z) :
    NativeDuties.Step s.native.duties s.fleet s.native.finalization .daemon (.delivery (.work id) attempt)
      t.native.duties t.fleet t.native.finalization := by
  have intake := actual.dutyInputEffect
  cases intake
  · assumption
  · exact (‹¬ ∃ next t z, NativeDuties.Step _ _ _ _ _ next t z› enabled).elim
  · contradiction

private theorem deliveryClockRecorded {s t : RuleRunner.State} {p id attempt key}
    (actual : RuleRunner.Step Original s p (.dutyInput (.work id) attempt) t)
    (fresh : s.native.duties.reads (.work id, attempt) = none)
    (receipt : t.native.duties.reads (.work id, attempt) = some key) :
    ∃ stamp, t.native.firstDeliveryAt (.work id, attempt) = some stamp := by
  cases actual with
  | dutyInput s move keeps allowed =>
    expose_names
    change next.reads (.work id, attempt) = some key at receipt
    change ∃ stamp, (s.native.captureDutyInput next finalization (.work id) attempt s.fleet.now).firstDeliveryAt
      (.work id, attempt) = some stamp
    cases before : s.native.firstDeliveryAt (.work id, attempt) with
    | none => exact ⟨s.fleet.now, by simp [RuleRunner.NativeState.captureDutyInput, fresh, receipt, before, put]⟩
    | some stamp => exact ⟨stamp, by simp [RuleRunner.NativeState.captureDutyInput, fresh, receipt, before]⟩

/-- The selected lawfully offered input records the exact work receipt and
its first delivery clock. A passive old-mode receipt is not an offer. -/
theorem selectedWorkDeliveryRecordsClock (r : Runner Original) (n id : Nat) (key : EscalationKey)
    (attempt : SessionId) (owner : r.owner n = .daemon)
    (selected : r.event n = .dutyInput (.work id) attempt)
    (enabled : DutyDeliveryEnabled r n (.work id) attempt)
    (owed : DutyOpen (r.state n) key (.work id)) :
    (r.state (n + 1)).native.duties.reads (.work id, attempt) = some key ∧
      ∃ clock, (r.state (n + 1)).native.firstDeliveryAt (.work id, attempt) = some clock := by
  obtain ⟨⟨next, f, z, legal, _, _⟩, _⟩ := enabled
  have actual := r.nativeStepAt n _ selected (by intro action impossible; cases impossible)
  have original : r.policy n = Original := by simp [Runner.policy]
  rw [owner, original] at actual
  have consumed := matchingIntakeWritesWork actual ⟨next, f, z, legal⟩
  obtain ⟨_, _, realKey, exactOpen, _, _, fresh, reads, _, _⟩ := consumed.deliveryExactly
  obtain ⟨a, first, aKey, _⟩ := exactOpen
  obtain ⟨b, second, bKey, _⟩ := owed
  have same := Option.some.inj (first.symm.trans second)
  subst b
  have keyEq := aKey.symm.trans bKey
  subst realKey
  have written : (r.state (n + 1)).native.duties.reads (.work id, attempt) = some key := by
    rw [reads]
    simp [put]
  exact ⟨written, deliveryClockRecorded actual fresh.1 written⟩

#print axioms workDutyDeliveryOffered
#print axioms selectedWorkDeliveryRecordsClock

end Engine.V7.Contracts.Proofs.R9

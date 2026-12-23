import Engine.Proofs.Outbox.QueueEpoch
import Engine.Proofs.Outbox.DispositionHistory

namespace Engine.V7.Contracts.Proofs.Outbox

open Engine.V6 TimedFleet

private theorem capturedGrantOrigin {r : Runner Original} {n i gen id : Nat} {label : TimedFleet.Event}
    (step : RuleRunner.Step Original (r.state n) (r.owner n) (r.event n) (r.state (n+1)))
    (enabled : (r.state n).native.limits.isSome = true)
    (tag : (r.event n).capturedFleet = some label) {effect}
    (seen : ((r.state (n+1)).native.drain.rows i).effects (.admissionGrant gen, id) = some effect) :
    ((r.state n).native.drain.rows i).effects (.admissionGrant gen, id) = some effect ∨
      ((fleet (r.state n)).grants id = none ∧ (fleet (r.state (n+1))).grants id ≠ none ∧
        ∀ row, (world (r.state n)).dispatch.issues i = some row → row.modeEpoch = gen) := by
  rw [(step.captureEdge enabled tag).2.1] at seen
  change (NativeDrain.captureQueue (r.state n).native.drain (timed (r.state n)) (timed (r.state (n+1))) label i
    (.admissionGrant gen, id)).orElse (fun _ => ((r.state n).native.drain.rows i).effects (.admissionGrant gen, id)) = some effect at seen
  cases wrote : NativeDrain.captureQueue (r.state n).native.drain (timed (r.state n)) (timed (r.state (n+1))) label i
      (.admissionGrant gen, id) with
  | none => rw [wrote] at seen; exact Or.inl seen
  | some _ =>
    obtain ⟨fresh, someGrant, generationAtRow⟩ := capturedGrantWasFresh wrote
    have granted : (fleet (r.state (n+1))).grants id ≠ none := by
      intro blank
      change ((fleet (r.state (n+1))).grants id).isSome = true at someGrant
      rw [blank] at someGrant
      cases someGrant
    exact Or.inr ⟨fresh, granted, generationAtRow⟩

private theorem grantOriginNoExit (r : Runner Original) (limits : Limits)
    (config : (r.state 0).native.limits = some limits) (n i gen id : Nat)
    (noExit : ¬ DrainExitLabel (r.state n) (r.event n) i) {effect}
    (seen : ((r.state (n+1)).native.drain.rows i).effects (.admissionGrant gen, id) = some effect) :
    ((r.state n).native.drain.rows i).effects (.admissionGrant gen, id) = some effect ∨
      ((fleet (r.state n)).grants id = none ∧ (fleet (r.state (n+1))).grants id ≠ none ∧
        ∀ row, (world (r.state n)).dispatch.issues i = some row → row.modeEpoch = gen) := by
  cases sender : r.senderEvent n with
  | some action => rw [((r.senderMoveAt n action).mp sender).2.1] at seen; exact Or.inl seen
  | none =>
    have valid := r.valid n
    rw [sender] at valid
    have step : RuleRunner.Step Original (r.state n) (r.owner n) (r.event n) (r.state (n+1)) :=
      by simpa only [Runner.policy, ite_self] using valid.1
    cases tag : (r.event n).capturedFleet with
    | none => rw [withoutCaptureFreezesQueue step tag noExit] at seen; exact Or.inl seen
    | some label => exact capturedGrantOrigin step (by rw [r.configurationIsImmutable, config]; rfl) tag seen

private theorem grantRecordPersistsSome (r : Runner Original) (n id : Nat) (checked : (fleet (r.state n)).grants id ≠ none) :
    ∀ m ≥ n, (fleet (r.state m)).grants id ≠ none := by
  intro m later blank
  cases known : (fleet (r.state n)).grants id with
  | none => exact checked known
  | some res =>
    have still := (R9.canonicalRequestsPersist r n).1 id res known m later
    rw [blank] at still
    cases still

theorem grantQueueNeedsReservation (r : Runner Original) (boot : Boots r) (limits : Limits)
    (config : (r.state 0).native.limits = some limits) (n i gen id : Nat) :
    ∀ e, ((r.state n).native.drain.rows i).effects (.admissionGrant gen, id) = some e →
      (fleet (r.state n)).grants id ≠ none := by
  induction n with
  | zero =>
    obtain ⟨_, _, _, _, _, blank⟩ := boot
    intro e impossible
    rw [blank] at impossible
    cases impossible
  | succ n ih =>
    intro effect seen
    by_cases exit : DrainExitLabel (r.state n) (r.event n) i
    · obtain ⟨generation, label⟩ := exitHasInstalledEpoch exit
      have cfg : (r.state n).native.limits = some limits := (r.configurationIsImmutable n).trans config
      obtain ⟨mode, actual⟩ := Ownership.certifiedConclusionAt r n i generation cfg label
      rw [actual.rows] at seen
      rcases handoverRead seen with old | ⟨_, _, eligible⟩
      · exact grantRecordPersistsSome r n id (ih effect old) (n+1) (Nat.le_succ n)
      · obtain ⟨res, _, _, _, _, saved, _⟩ := eligible.1
        rw [actual.durable.1, saved]
        intro impossible
        cases impossible
    · rcases grantOriginNoExit r limits config n i gen id exit seen with old | ⟨_, wrote, _⟩
      · exact grantRecordPersistsSome r n id (ih effect old) (n+1) (Nat.le_succ n)
      · exact wrote

/-- After allocation, keeping the grant row and avoiding an issue conclusion
precludes a new address for this same reservation. -/
theorem existingGrantAddressNoNewWrite (r : Runner Original) (limits : Limits)
    (config : (r.state 0).native.limits = some limits) (n i gen id : Nat)
    (noExit : ¬ DrainExitLabel (r.state n) (r.event n) i)
    (allocated : (fleet (r.state n)).grants id ≠ none) {effect}
    (seen : ((r.state (n+1)).native.drain.rows i).effects (.admissionGrant gen, id) = some effect) :
    ((r.state n).native.drain.rows i).effects (.admissionGrant gen, id) = some effect := by
  rcases grantOriginNoExit r limits config n i gen id noExit seen with old | ⟨fresh, _⟩
  · exact old
  · exact (allocated fresh).elim

private theorem grantAddressAlreadyPresent (r : Runner Original) (limits : Limits)
    (config : (r.state 0).native.limits = some limits) (start n i gen id : Nat)
    (later : start ≤ n) (known : (fleet (r.state start)).grants id ≠ none)
    (noExit : ∀ j, start ≤ j → j < n → ¬ DrainExitLabel (r.state j) (r.event j) i) {effect}
    (seen : ((r.state n).native.drain.rows i).effects (.admissionGrant gen, id) = some effect) :
    ((r.state start).native.drain.rows i).effects (.admissionGrant gen, id) = some effect := by
  obtain ⟨steps, rfl⟩ := Nat.exists_eq_add_of_le later
  clear later
  revert noExit seen
  induction steps with
  | zero => intro _ seen; exact seen
  | succ j ih =>
    intro noExit seen
    have pre := existingGrantAddressNoNewWrite r limits config (start+j) i gen id
      (noExit _ (by omega) (by omega)) (grantRecordPersistsSome r start id known _ (by omega)) seen
    exact ih (fun k lo hi => noExit k lo (by omega)) pre

private theorem capturedEventNotExit {s : RuleRunner.State} {event : RuleRunner.Event} {i : Nat}
    {label : TimedFleet.Event} (captured : event.capturedFleet = some label) : ¬ DrainExitLabel s event i := by
  intro exit
  rcases exit with ⟨_, _, tag⟩ | ⟨_, tag⟩ | ⟨_, ⟨_, _, tag⟩ | ⟨_, tag⟩⟩ <;>
    (rw [tag] at captured; cases captured)

private theorem conclusionSettlesPreviousGrant (r : Runner Original) (limits : Limits)
    (config : (r.state 0).native.limits = some limits) (n i gen id installed : Nat)
    (selected : Ownership.Concludes (r.state n) (r.event n) i installed)
    (historical : gen ≠ installed) {effect}
    (seen : ((r.state (n+1)).native.drain.rows i).effects (.admissionGrant gen, id) = some effect) :
    ∃ d, ((r.state (n+1)).native.drain.rows i).dispositions (.admissionGrant gen, id) = some d := by
  have cfg : (r.state n).native.limits = some limits := (r.configurationIsImmutable n).trans config
  obtain ⟨mode, cert⟩ := Ownership.certifiedConclusionAt r n i installed cfg selected
  rw [cert.rows] at seen
  rcases handoverRead seen with saved | ⟨stamp, epoch, _⟩
  · rcases cert.cover.2 _ _ saved with ⟨existing, disposed⟩ | ⟨old, address, eligible⟩
    · exact ⟨existing, nativeDispositionPersists r n i _ existing disposed (n+1) (Nat.le_succ n)⟩
    · have key : id = old := congrArg Prod.snd address
      subst old
      refine ⟨.grantHandedOver installed, ?_⟩
      rw [cert.rows]
      have taken : (OpaqueModeDrain.Kind.admissionGrant gen, id) =
          (r.state n).native.drain.oldGrantAddr (r.state n).fleet i id ∧
          (r.state n).native.drain.canHandoverGrant (r.state n).fleet i installed id := ⟨address, eligible⟩
      simp [NativeDrain.State.handoverGrants, NativeDrain.State.setRows, taken]
  · exact (historical ((stamp.grantEpoch gen rfl).symm.trans epoch)).elim

theorem otherGrantGenerationSettled (r : Runner Original) (boot : Boots r) (limits : Limits)
    (config : (r.state 0).native.limits = some limits) (n id : Nat) (res : Admission.Reservation)
    (source : Nat) (earlier : source < n) (original : Issue)
    (label : (r.event source).capturedFleet = some (.base (.admission (.reserve id))))
    (fresh : (fleet (r.state source)).grants id = none)
    (allocated : (fleet (r.state (source+1))).grants id = some res)
    (found : (world (r.state source)).dispatch.issues res.key.issue = some original)
    (held : ∀ j, source+1 ≤ j → j ≤ n → NativeDrain.HeldPendingGrant (timed (r.state j)) res.key.issue id)
    (active : ∃ mode, ((r.state n).native.drain.ledger (timed (r.state n)) res.key.issue).phase = .active mode)
    (row : Issue) (current : (world (r.state n)).dispatch.issues res.key.issue = some row)
    (gen : Nat) (historical : gen ≠ row.modeEpoch) {effect}
    (seen : ((r.state n).native.drain.rows res.key.issue).effects (.admissionGrant gen, id) = some effect) :
    ∃ d, ((r.state n).native.drain.rows res.key.issue).dispositions (.admissionGrant gen, id) = some d := by
  have known : (fleet (r.state (source+1))).grants id ≠ none := by rw [allocated]; intro impossible; cases impossible
  rcases lastBefore (fun j => DrainExitLabel (r.state j) (r.event j) res.key.issue) (source+1) n with noExit | recent
  · obtain ⟨first, stored, initial⟩ := reserveOpensGrantWindow r boot limits config source res.key.issue id original res
      label found fresh allocated rfl
    obtain ⟨last, lastFound, window⟩ := grantWindowThroughActive r boot limits config (source+1) n res.key.issue
      id original.modeEpoch (NativeDrain.issueMode original) (by omega) first stored initial held noExit active
    have equal := Option.some.inj (lastFound.symm.trans current)
    subst last
    have firstSaved := grantAddressAlreadyPresent r limits config (source+1) n res.key.issue gen id (by omega) known noExit seen
    rcases grantOriginNoExit r limits config source res.key.issue gen id (capturedEventNotExit label) firstSaved with before | ⟨_, _, auth⟩
    · exact (grantQueueNeedsReservation r boot limits config source res.key.issue gen id effect before fresh).elim
    · exact (historical ((auth original found).symm.trans window.rowEpoch.symm)).elim
  · obtain ⟨j, lower, upper, ended, latest⟩ := recent
    obtain ⟨installed, selected⟩ := exitHasInstalledEpoch ended
    obtain ⟨mode, first, stored, initial⟩ := conclusionOpensGrantWindow r boot limits config j res.key.issue id installed
      selected (held j lower (Nat.le_of_lt upper))
    have noExit : ∀ k, j+1 ≤ k → k < n → ¬ DrainExitLabel (r.state k) (r.event k) res.key.issue :=
      fun k lo hi => latest k (by omega) hi
    obtain ⟨last, lastFound, window⟩ := grantWindowThroughActive r boot limits config (j+1) n res.key.issue
      id installed mode (by omega) first stored initial (fun k lo hi => held k (by omega) hi) noExit active
    have equal := Option.some.inj (lastFound.symm.trans current)
    subst last
    have remembered := grantAddressAlreadyPresent r limits config (j+1) n res.key.issue gen id (by omega)
      (grantRecordPersistsSome r (source+1) id known (j+1) (by omega)) noExit seen
    obtain ⟨d, saved⟩ := conclusionSettlesPreviousGrant r limits config j res.key.issue gen id installed selected
      (fun same => historical (same.trans window.rowEpoch.symm)) remembered
    exact ⟨d, nativeDispositionPersists r (j+1) res.key.issue _ d saved n (by omega)⟩

#print axioms otherGrantGenerationSettled
#print axioms grantQueueNeedsReservation
#print axioms existingGrantAddressNoNewWrite

end Engine.V7.Contracts.Proofs.Outbox

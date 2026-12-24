import Engine.Proofs.R9BSilent.NudgeLineageAcrossSwitches
import Engine.Proofs.R9BSilent.PastTerminalKeys
import Engine.Proofs.R9BSilent.InstalledReaderService

namespace Engine.V7.Contracts.Proofs.R9BSilent

open Engine.V6 TimedFleet

private theorem cancellationSourceIsCurrent {d d' : NativeDrain.State} {f g : TimedFleet.State}
    {p issue worker source owed} (move : NativeDrain.Step d f p (.cancelWorkerReservation issue worker source (some owed)) d' g) :
    f.current source.clock.key := by
  cases move
  obtain ⟨_, _, _, _, _, _, _, _, _, _, _, _, same, _, _, actual, _, _, _, _⟩ :=
    ‹d.workerCancellationEnabled f issue worker source (some owed)›
  exact same.symm ▸ actual

/-- A current native reader of open, unnudged work sees the exact nudge
entry installed by the first CAS and restamped by every later CAS. -/
theorem currentReaderHasInstalledInheritedNudge (r : Runner Original) (boot : Boots r) (limits : Limits)
    (config : ∀ k, (r.state k).native.limits = some limits)
    (n owedId : Nat) (owed : OwedRecord) (reader : SessionId)
    (stored : (world (r.state n)).dispatch.obligations owedId = some owed)
    (pending : (world (r.state n)).dispatch.decided owedId = none)
    (active : (timed (r.state n)).current owed.key) (running : NativeSilentArchitect (r.state n) owed.key reader)
    (attempt stamp : Nat) (record : NativeDrain.WorkerCancellation)
    (saved : (r.state n).native.drain.workerCancellations attempt = some record)
    (successor : record.successor = some owedId) (nudged : record.source.nudge = some stamp)
    (unwritten : (world (r.state n)).daemon.nudged owedId = none) :
    let era := ((r.state n).native.drain.ledger (timed (r.state n)) owed.key.issue).epoch
    (r.state n).native.dutyDrain.workerNudges (owed.key.issue, owedId) =
        some ⟨attempt, record.source, record.fence, some era⟩ ∧ record.fence ≤ era := by
  obtain ⟨_, _, _, clock⟩ := workerCancellationKeepsSourceSample r boot n attempt record saved
  have sameClock := Option.some.inj (stored.symm.trans (clock owedId successor))
  subst owed
  let key := record.source.clock.key
  let issue := key.issue
  obtain ⟨row, foundRow, _, _, activeA2, aligned⟩ := running.2.1
  obtain ⟨seed, install, old, target, abort, afterSeed, before, actualSeed, conclusion, installed⟩ :=
    firstInheritedNudgeInstallationIsExact r boot limits config n attempt owedId stamp record saved successor nudged
      pending unwritten ⟨.a2, activeA2⟩
  have seeded := (r.nativeStepAt seed _ actualSeed (by intro _ nope; cases nope)).drainEffect
  have originCurrent := cancellationSourceIsCurrent seeded
  have stays := R9.sameCurrentAcross r seed n key originCurrent active
  let generation := if abort then record.fence+1 else record.fence
  have selected := R9ADelivery.cutoverHasConclusionLabel r conclusion
  obtain ⟨mode, cert⟩ := Ownership.certifiedConclusionAt r install issue generation (config install) selected
  obtain ⟨initial, visible, era, _⟩ := cert.reflection
  have boundary : ∀ k, install+1 ≤ k → k ≤ n → (timed (r.state k)).current key :=
    fun k lower upper => stays k (by omega) upper
  have staysOpen (k : Nat) (lower : install+1 ≤ k) (upper : k ≤ n) : (world (r.state k)).dispatch.decided owedId = none := by
    cases known : (world (r.state k)).dispatch.decided owedId with
    | none => rfl
    | some decision =>
      have same := R9.recordedDecisionPersists r k n owedId upper decision known
      rw [pending] at same
      cases same
  have staysUnnudged (k : Nat) (lower : install+1 ≤ k) (upper : k ≤ n) : (world (r.state k)).daemon.nudged owedId = none := by
    cases known : (world (r.state k)).daemon.nudged owedId with
    | none => rfl
    | some time =>
      have same := R9.recordedNudgePersists r k owedId time known n upper
      rw [unwritten] at same
      cases same
  have exactEntry := inheritedNudgeInstalledThroughRun r boot limits config (install+1) n owedId generation
    ⟨attempt, record.source, record.fence, none⟩ (Nat.succ_le_of_lt before) installed ⟨initial, visible, era⟩
    ⟨mode, cert.installed.1⟩ ⟨.a2, row, foundRow, activeA2, aligned⟩ boundary
    (fun k lo hi => currentIssueCannotAlreadyBeReplaced r boot k key (boundary k lo hi)) staysOpen staysUnnudged
  obtain ⟨last, visibleAt, laterEpoch⟩ := R9.issueModeEpochNeverBackwards r limits (config 0) (install+1) issue initial visible n
    (Nat.succ_le_of_lt before)
  have same := Option.some.inj (visibleAt.symm.trans foundRow)
  subst last
  have earlier : record.fence ≤ generation := by cases abort <;> simp [generation]
  exact ⟨exactEntry, Nat.le_trans earlier (Nat.le_trans (Nat.le_of_eq era.symm) (aligned.symm ▸ laterEpoch))⟩

/-- Fair inherited nudge service for an uninterrupted native reader no
longer takes an installation or recurrence callback. -/
theorem uninterruptedReaderOffersInheritedNudges (r : Runner Original) (boot : Boots r) (limits : Limits)
    (config : ∀ k, (r.state k).native.limits = some limits) (n id : Nat) (owed : OwedRecord) (reader : SessionId)
    (stays : ∀ m ≥ n, (world (r.state m)).dispatch.obligations id = some owed ∧
      (world (r.state m)).dispatch.decided id = none ∧ (timed (r.state m)).current owed.key ∧
      NativeSilentArchitect (r.state m) owed.key reader) : InheritedNudgeOffers r n id := by
  apply stableReaderOffersInstalledNudge r boot limits config n id owed reader stays
  intro m later attempt record stamp saved successor nudged unwritten
  obtain ⟨stored, pending, current, running⟩ := stays m later
  exact currentReaderHasInstalledInheritedNudge r boot limits config m id owed reader stored pending current running
    attempt stamp record saved successor nudged unwritten

#print axioms currentReaderHasInstalledInheritedNudge
#print axioms uninterruptedReaderOffersInheritedNudges

end Engine.V7.Contracts.Proofs.R9BSilent

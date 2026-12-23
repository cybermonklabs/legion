import Engine.Proofs.R9ARecovery.AskOrigin
import Engine.Proofs.R9ARecovery.FenceSettlement

namespace Engine.V7.Contracts.Proofs.R9ARecovery

open Engine.V6 TimedFleet

/-- The ask's exact authoring cut determines its outcome: publication,
real run replacement, or a typed write on its first actual fence. A
transferred ask uses the installing compare-and-set, not the proposal. -/
theorem askIntentRecordsOutcome (r : Runner Original) (input : InputTrace) (boot : Boots r) (service : DispatchService r)
    (limits : Limits) (configured : (r.state 0).native.limits = some limits) (covers : AdmittedFenceCoverage r)
    (n issue id : Nat) (intent : (project r input).actionIntent n issue (.ask id)) :
    ∃ m ≥ n, ∃ result, DispositionAt r (project r input) (n+1) m issue (.ask id) result := by
  obtain ⟨ask, row, stamp, authored, scope, known, named, marked, initial, queued, fresh, current, admitted⟩ :=
    askOpensExactActiveWindow r input boot limits configured n issue id intent
  subst issue
  by_cases published : ∃ m, (world (r.state m)).dispatch.personAsks id ≠ none
  · obtain ⟨sample, retained⟩ := published
    obtain ⟨m, later, _, receipt⟩ := publishedAskHasExactReceipt r input boot n sample ask.key.issue id intent retained
    exact ⟨m, Nat.le_of_lt later, .committed, receipt⟩
  by_cases replaced : ∃ m ≥ n+1, IssueReplaced r m ask.key
  · obtain ⟨m, later, actual⟩ := replaced
    exact ⟨m, by omega, .obsolete, ask.key, ⟨ask, authored, rfl, rfl⟩, actual⟩
  have survival (m : Nat) (after : n+1 ≤ m) : (timed (r.state m)).current ask.key := by
    rcases currentRunHasCurrentOrReplacement r (n+1) m ask.key after current with stays | moved
    · exact stays
    · exact (replaced ⟨m, after, moved⟩).elim
  have unpublished (m : Nat) : (world (r.state m)).dispatch.personAsks id = none :=
    Classical.byContradiction fun written => published ⟨m, written⟩
  have address : NativeDrain.address stamp = (.personAsk, id) := by rw [marked]; rfl
  have notGrant : ∀ gen, stamp.kind ≠ .admissionGrant gen := by rw [marked]; intro gen impossible; cases impossible
  have notStart : stamp.kind ≠ .start := by rw [marked]; intro impossible; cases impossible
  rcases activeWindowPersistsOrFirstFence r limits configured (n+1) ask.key.issue stamp.epoch stamp.mode initial with
    stays | ⟨fence, later, target, fenced, active⟩
  · obtain ⟨m, after, receipt⟩ := survivingAskWindowHasDisposition r input boot service limits configured
      n ask.key.issue id ask stamp intent authored (by
        intro j after
        obtain ⟨phase, epoch, row, present, rowMode, mode⟩ := stays j after
        obtain ⟨actual, found, same, _⟩ := survival j after
        have exactRow := Option.some.inj (found.symm.trans present)
        subst actual
        have undisposed := activeWindowKeepsDisposition r limits configured (n+1) j ask.key.issue stamp.epoch stamp.mode
          (.personAsk, id) (by intro gen impossible; cases impossible) after (fun k later _ => stays k later)
        exact ⟨R9.queuedEffectPersists r (n+1) ask.key.issue (.personAsk, id) stamp queued j after,
          undisposed.trans fresh, row, present, same, phase, epoch, rowMode, mode⟩)
    exact ⟨m, after, .committed, receipt⟩
  · obtain ⟨install, afterFence, ⟨abort, concluded⟩, noEarlier⟩ := coveredAdmittedFenceReachesExactConclusion
      r boot service limits configured covers fence stamp.epoch ask.key stamp.mode target
      (active fence later (Nat.le_refl _)) fenced (by
        intro j past
        have after := Nat.le_trans later past
        exact ⟨survival j after, survivingRunRetainsAdmittedSlot r boot (n+1) j ask.key after admitted
          (fun m since _ => survival m since)⟩)
    obtain ⟨write, result, past, beforeInstall, recorded, settled⟩ := firstFenceConclusionSettlesOriginalEffect
      r boot limits configured (n+1) fence install ask.key stamp target abort later afterFence
      (by rwa [address]) (by rwa [address]) notGrant notStart active fenced concluded noEarlier survival
    have origin : RecoveryActionStamp (r.state (n+1)) (r.state write) ask.key.issue (.ask id) ask.key stamp :=
      ⟨rfl, ask, row, authored, authoredAskPersists r (n+1) write id past ask authored, rfl, known, named, marked, queued⟩
    cases result with
    | cancelled =>
      exact ⟨write, by omega, .drained, write, ask.key, stamp, .cancelled, past, Nat.le_refl _, origin,
        trivial, recorded, rfl, (by intro impossible; cases impossible), (fun _ => unpublished write)⟩
    | completed =>
      have noReceipt := unpublishedAskHasNoReceipt r boot write ask.key.issue id configured (fun j _ => unpublished j)
      obtain ⟨_, _, _, _, _, _, _, _, _, _, _, _, _, _, receipt, written, _⟩ := recorded.2
      change ((r.state write).native.drain.rows ask.key.issue).receipts (NativeDrain.address stamp) = some receipt at written
      rw [address, noReceipt] at written
      cases written
    | transferred deadline =>
      obtain ⟨atCAS, _, exactInstall⟩ := settled
      have afterWrite : write < atCAS := exactInstall.choose_spec.choose_spec.choose_spec.choose_spec.choose_spec.1
      exact ⟨atCAS, by omega, .drained, write, ask.key, stamp, .transferred deadline, past, Nat.le_of_lt afterWrite, origin,
        trivial, recorded, exactInstall, (by intro impossible; cases impossible), (fun _ => unpublished write)⟩
    | grantHandedOver => exact False.elim recorded.1

#print axioms askIntentRecordsOutcome

end Engine.V7.Contracts.Proofs.R9ARecovery

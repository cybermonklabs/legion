import Engine.Proofs.Ownership.AppliedOrigins
import Engine.Proofs.Ownership.AskOrigin
import Engine.Proofs.Ownership.AuthorHistory
import Engine.Proofs.Ownership.ModeLineage
import Engine.Proofs.Ownership.ModePhase
import Engine.Proofs.Ownership.ReservationOrigin
import Engine.Proofs.R9A.FreshStart

namespace Engine.V7.Contracts.Ownership

open Engine.V6 TimedFleet

private theorem uncontrolledEpoch (r : Runner Original) (configured : (r.state 0).native.limits = some limits)
    (n issue k : Nat) (uncontrolled : (r.state n).native.drain.control issue = none)
    (old : Issue) (known : (world (r.state k)).dispatch.issues issue = some old) :
    ∀ m, k ≤ m → m ≤ n → ∀ x, (world (r.state m)).dispatch.issues issue = some x → old.modeEpoch = x.modeEpoch := by
  intro m
  induction m with
  | zero =>
    intro order _ x stored
    have eq : k = 0 := by omega
    subst k
    cases Option.some.inj (known.symm.trans stored)
    rfl
  | succ m ih =>
    intro order bound x stored
    by_cases equal : k = m+1
    · subst k
      cases Option.some.inj (known.symm.trans stored)
      rfl
    · have after : k ≤ m := by omega
      obtain ⟨previous, existsRow, _⟩ := Proofs.R9.issueModeEpochNeverBackwards r limits configured k issue old known m after
      have cfg : (r.state m).native.limits = some limits := by rwa [r.configurationIsImmutable]
      exact (ih after (by omega) previous existsRow).trans
        (noControlStampStep r m issue previous x cfg (noControlEarlier r issue n uncontrolled (m+1) bound) existsRow stored)

private theorem capturedAtAddress (r : Runner Original) (input : InputTrace) (n issue id : Nat)
    (kind : OpaqueModeDrain.Kind) (configured : (r.state n).native.limits = some limits)
    (applied : AppliedFleetEffect r n issue id kind)
    (effect : OpaqueModeDrain.Effect) (address : NativeDrain.address effect = (kind, id))
    (queued : ((r.state n).native.drain.rows issue).effects (kind, id) = some effect) :
    ∃ effect, (project r input).effectAt n issue effect ∧ effect.id = id ∧ effect.kind = kind := by
  obtain ⟨event, label, consumed⟩ := appliedFleetEffectHasCapture r n issue id kind configured applied
  have enabled : (r.state n).native.limits.isSome = true := by rw [configured]; rfl
  exact ⟨effect, capturedFromQueue r input n issue event effect enabled label
    (address.symm ▸ consumed) (address.symm ▸ queued), congrArg Prod.snd address, congrArg Prod.fst address⟩

theorem fleetReceiptComplete (r : Runner Original) (input : InputTrace) (boot : Boots r)
    (configured : (r.state 0).native.limits = some limits) (n issue id : Nat) (kind : OpaqueModeDrain.Kind)
    (applied : AppliedFleetEffect r n issue id kind) :
    ∃ effect, (project r input).effectAt n issue effect ∧ effect.id = id ∧ effect.kind = kind := by
  have cfg (m : Nat) : (r.state m).native.limits = some limits := by rwa [r.configurationIsImmutable]
  have enabled (m : Nat) : (r.state m).native.limits.isSome = true := by rw [cfg m]; rfl
  by_cases uncontrolled : (r.state n).native.drain.control issue = none
  · cases kind with
    | start =>
      have h := applied
      simp only [AppliedFleetEffect, reduceCtorEq, false_and, true_and, or_false, exists_false] at h
      obtain ⟨a, known, rfl, sent⟩ := h
      exact (sendHasAuthorMode r input boot enabled n id a known sent).2
    | executionGrant =>
      have h := applied
      simp only [AppliedFleetEffect, reduceCtorEq, false_and, true_and, false_or, or_false, exists_false] at h
      obtain ⟨a, known, rfl, ready⟩ := h
      exact (readyHasAuthorMode r input boot cfg n id a known ready).2
    | terminalRequest => exact typedTerminalReceiptComplete r input boot enabled n issue id applied
    | reportAcceptance =>
      obtain ⟨report, intent, inIssue⟩ := appliedReportHasAuthor r n issue id applied
      obtain ⟨k, earlier, row, label, appeared, fresh, authored⟩ := reportHistory r boot n id report intent
      rw [inIssue] at appeared
      let effect : OpaqueModeDrain.Effect := ⟨id, .reportAcceptance, NativeDrain.issueMode row, report.modeEpoch⟩
      have written := reportAuthorQueues r k issue id row report (enabled k) label appeared fresh authored inIssue
      exact capturedAtAddress r input n issue id _ (cfg n) applied effect rfl
        (Proofs.R9.queuedEffectPersists r (k+1) issue _ effect written n (by omega))
    | workDecision =>
      have h := applied
      simp only [AppliedFleetEffect, reduceCtorEq, false_and, true_and, false_or, or_false, exists_false] at h
      obtain ⟨decision, _, intent, inIssue, _⟩ := h
      obtain ⟨k, earlier, row, label, appeared, fresh, authored⟩ := workDecisionHistory r boot n id decision intent
      rw [inIssue] at appeared
      let effect : OpaqueModeDrain.Effect := ⟨id, .workDecision, NativeDrain.issueMode row, decision.modeEpoch⟩
      have written := workAuthorQueues r k issue id row decision (enabled k) label appeared fresh authored inIssue
      exact capturedAtAddress r input n issue id _ (cfg n) applied effect rfl
        (Proofs.R9.queuedEffectPersists r (k+1) issue _ effect written n (by omega))
    | personAsk =>
      obtain ⟨ask, intent, inIssue⟩ := appliedAskHasAuthor r n issue id applied
      obtain ⟨k, earlier, actor, row, label, appeared, fresh, authored⟩ := askHistory r boot n id ask intent
      rw [inIssue] at appeared
      let effect : OpaqueModeDrain.Effect := ⟨id, .personAsk, NativeDrain.issueMode row, row.modeEpoch⟩
      have written := askAuthorQueues r k issue id actor row ask (enabled k) label appeared fresh authored inIssue
      exact capturedAtAddress r input n issue id _ (cfg n) applied effect rfl
        (Proofs.R9.queuedEffectPersists r (k+1) issue _ effect written n (by omega))
    | wait deadline =>
      obtain ⟨wait, intent, exactId, inIssue, exactDeadline⟩ := appliedWaitHasAuthor r n issue id deadline applied
      obtain ⟨k, earlier, label, fresh, authored, a, attempt, found, key⟩ := waitHistory r boot n issue wait intent
      obtain ⟨ticket, stored, sameKey, _⟩ := Proofs.R9A.attemptTicketMatches r boot k attempt a found
      obtain ⟨j, prior, wrote⟩ := Proofs.R9A.startTicketOrigin r boot k attempt ticket stored
      obtain ⟨old, issued, _⟩ := writtenStartHasStamp r j attempt ticket (enabled j) wrote
        (Proofs.R9A.startWrittenHasLabel r j attempt ticket wrote)
      rw [sameKey, key, inIssue] at issued
      obtain ⟨row, appeared, _⟩ := Proofs.R9.issueModeEpochNeverBackwards r limits configured j issue old issued k (by omega)
      let effect : OpaqueModeDrain.Effect := ⟨id, .wait deadline, NativeDrain.issueMode row, row.modeEpoch⟩
      have written : ((r.state (k+1)).native.drain.rows issue).effects (.wait deadline, id) = some effect := by
        simpa only [effect, exactId, exactDeadline] using waitAuthorQueues r k issue row wait (enabled k) label appeared fresh authored inIssue
      exact capturedAtAddress r input n issue id _ (cfg n) applied effect rfl
        (Proofs.R9.queuedEffectPersists r (k+1) issue _ effect written n (by omega))
    | admissionGrant generation =>
      have h := applied
      simp only [AppliedFleetEffect, reduceCtorEq, false_and, false_or, or_false, exists_false] at h
      obtain ⟨_, address, res, _, current, known, inIssue, currentRow, epoch, _⟩ := h
      obtain ⟨k, earlier, row, _, issued, written⟩ := reservationStampedAtOrigin r boot n id res known enabled
      have old : (world (r.state k)).dispatch.issues issue = some row := by simpa only [inIssue] using issued
      have currentEpoch := epoch.trans (OpaqueModeDrain.Kind.admissionGrant.inj address).symm
      have exactEpoch := (uncontrolledEpoch r configured n issue k uncontrolled row old n (by omega) (by omega) current currentRow).trans currentEpoch
      let effect : OpaqueModeDrain.Effect := ⟨id, .admissionGrant generation, NativeDrain.issueMode row, generation⟩
      have recorded : ((r.state (k+1)).native.drain.rows issue).effects (.admissionGrant generation, id) = some effect := by
        simpa only [inIssue, exactEpoch, effect] using written
      exact capturedAtAddress r input n issue id _ (cfg n) applied effect rfl
        (Proofs.R9.queuedEffectPersists r (k+1) issue _ effect recorded n (by omega))
    | request | mergeAuthorization =>
      simp only [AppliedFleetEffect, reduceCtorEq, false_and, or_false, exists_false] at applied
  · exact appliedFleetReceiptOnControlledIssue r input boot n issue id kind (cfg n) uncontrolled applied

#print axioms fleetReceiptComplete

end Engine.V7.Contracts.Ownership

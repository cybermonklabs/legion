import Engine.Proofs.Outbox.DrainPhase
import Engine.Proofs.Outbox.LiveQuiet
import Engine.Proofs.R9.DrainEnable

namespace Engine.V7.Contracts.Proofs.Outbox

open Engine.V6 TimedFleet
open OpaqueModeDrain (Mode)

private theorem coveredDrainOffersAbort (r : Runner Original) (boot : Boots r) (limits : Limits)
    (initial : (r.state 0).native.limits = some limits) (m issue epoch : Nat) (old target : Mode)
    (phase : ((r.state m).native.drain.ledger (timed (r.state m)) issue).phase = .draining old target)
    (generation : ((r.state m).native.drain.ledger (timed (r.state m)) issue).epoch = epoch)
    (seen : ∃ row, (world (r.state m)).dispatch.issues issue = some row ∧ row.modeEpoch = epoch)
    (covered : (r.state m).native.drain.coveredAtSwitch (timed (r.state m)) issue (epoch+1))
    (duties : (r.state m).native.dutyDrain.covered (timed (r.state m)) issue old (epoch-1))
    (mode : (r.state m).keepsMode (r.state m).fleet) (quiet : (r.state m).native.pendingInput = none)
    (live : ((r.state m).native.drain.ledger (timed (r.state m)) issue).process ≠ .crashed) :
    ∃ e t, (e = .drain (.abortSwitch issue epoch) ∨ ((r.state 0).modeIssue = some issue ∧ e = .mode (.abortSwitch epoch))) ∧
      RuleRunner.Step (r.policy m) (r.state m) .dispatch e t ∧ RuleRunner.NativeUrgency.permits (r.policy m) (r.state m) e := by
  have policy : r.policy m = Original := by simp [Runner.policy]
  rw [policy]
  by_cases attached : (r.state 0).modeIssue = some issue
  · have bound := (R9.modeAttachmentFixed r m).trans attached
    have configuration : (r.state m).native.limits = some limits := (r.configurationIsImmutable m).trans initial
    have aligned := R9.bootedAttachmentCoherent r boot limits initial m issue bound (mode issue bound)
    obtain ⟨t, move, urgency⟩ := R9.attachedDrainConclusionEnabled (r.state m) issue epoch limits old target true
      bound configuration aligned (mode issue bound) live phase generation covered duties (by intro impossible; cases impossible) quiet
    exact ⟨_, t, Or.inr ⟨attached, rfl⟩, move, urgency⟩
  · have unattached : (r.state m).modeIssue ≠ some issue := fun taken => attached ((R9.modeAttachmentFixed r m).symm.trans taken)
    obtain ⟨row, found, rowEpoch⟩ := seen
    obtain ⟨t, move, urgency⟩ := R9.nativeDrainConclusionEnabled (r.state m) issue epoch row old target true
      unattached found rowEpoch live phase generation covered duties quiet mode
    exact ⟨_, t, Or.inl rfl, move, urgency⟩

/-- If a drain remains at one epoch and its rows have become covered,
Dispatch service must choose a real same-issue finish or abort. Abort can
be offered without assuming a separate opaque-ledger finish obligation. -/
theorem coveredDrainGetsConclusion (r : Runner Original) (boot : Boots r) (service : DispatchService r)
    (limits : Limits) (configured : ∀ n, (r.state n).native.limits = some limits)
    (k issue epoch : Nat) (old target : Mode)
    (stays : ∀ m ≥ k, ((r.state m).native.drain.ledger (timed (r.state m)) issue).phase = .draining old target ∧
      ((r.state m).native.drain.ledger (timed (r.state m)) issue).epoch = epoch)
    (current : ∀ m ≥ k, ∃ row, (world (r.state m)).dispatch.issues issue = some row ∧ row.modeEpoch = epoch)
    (covered : ∀ m ≥ k, (r.state m).native.drain.coveredAtSwitch (timed (r.state m)) issue (epoch+1))
    (duties : ∀ m ≥ k, (r.state m).native.dutyDrain.covered (timed (r.state m)) issue old (epoch-1))
    (keeps : ∀ m ≥ k, (r.state m).keepsMode (r.state m).fleet) :
    ∃ m ≥ k, r.owner m = .dispatch ∧ DrainExitLabel (r.state m) (r.event m) issue := by
  have fullService := service
  obtain ⟨_, _, _, _, _, _, _, _, _, _, conclusions, _⟩ := service
  obtain ⟨m, later, owner, selected⟩ := conclusions issue epoch k (by
    intro n prior
    obtain ⟨j, after, quiet, live⟩ := quietLiveIssueRecurs r boot fullService limits configured n issue
      (fun j past => keeps j (Nat.le_trans prior past))
    have far := Nat.le_trans prior after
    obtain ⟨event, next, selection, step, urgency⟩ := coveredDrainOffersAbort r boot limits (configured 0) j issue epoch
      old target (stays j far).1 (stays j far).2 (current j far) (covered j far) (duties j far) (keeps j far) quiet live
    refine ⟨j, after, event, next, ?_, step, urgency⟩
    rcases selection with taken | ⟨attached, taken⟩
    · exact Or.inr (Or.inl taken)
    · exact Or.inr (Or.inr ⟨attached, Or.inr taken⟩))
  refine ⟨m, later, owner, ?_⟩
  rcases selected with ⟨next, taken⟩ | taken | ⟨attached, ⟨next, taken⟩ | taken⟩
  · exact Or.inl ⟨epoch, next, taken⟩
  · exact Or.inr (Or.inl ⟨epoch, taken⟩)
  · exact Or.inr (Or.inr ⟨(R9.modeAttachmentFixed r m).trans attached, Or.inl ⟨epoch, next, taken⟩⟩)
  · exact Or.inr (Or.inr ⟨(R9.modeAttachmentFixed r m).trans attached, Or.inr ⟨epoch, taken⟩⟩)

#print axioms coveredDrainGetsConclusion

end Engine.V7.Contracts.Proofs.Outbox

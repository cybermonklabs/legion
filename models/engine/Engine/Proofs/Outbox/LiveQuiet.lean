import Engine.Proofs.R9.TerminalEnable

namespace Engine.V7.Contracts.Proofs.Outbox

open Engine.V6 TimedFleet

private theorem noBufferedBoot (r : Runner Original) (n : Nat) (limits : Limits)
    (configured : (r.state n).native.limits = some limits)
    (notUrgent : ∀ buf, ¬ RuleRunner.NativeUrgency.handles buf (r.event n)) :
    (r.state n).native.pendingInput = none := by
  cases buffered : (r.state n).native.pendingInput with
  | none => rfl
  | some buf => exact (notUrgent buf (r.originalHandlesBuffered n configured buffered)).elim

private theorem nativeBootKeepsBuffer {s t : RuleRunner.State} {p issue}
    (step : RuleRunner.Step Original s p (.drain (.boot issue)) t) :
    t.native.pendingInput = s.native.pendingInput := by cases step; rfl

/-- One issue cannot remain crashed on every quiet Dispatch sample. Both
routing choices preserve the quiet buffer at an actual recovery edge. -/
theorem quietLiveIssueRecurs (r : Runner Original) (boot : Boots r) (service : DispatchService r)
    (limits : Limits) (configured : ∀ n, (r.state n).native.limits = some limits)
    (k issue : Nat) (keeps : ∀ n ≥ k, (r.state n).keepsMode (r.state n).fleet) :
    ∃ n ≥ k, (r.state n).native.pendingInput = none ∧
      ((r.state n).native.drain.ledger (timed (r.state n)) issue).process ≠ .crashed := by
  apply Classical.byContradiction
  intro absent
  have crashed (n : Nat) (later : k ≤ n) (quiet : (r.state n).native.pendingInput = none) :
      ((r.state n).native.drain.ledger (timed (r.state n)) issue).process = .crashed := by
    apply Classical.byContradiction
    intro live
    exact absent ⟨n, later, quiet, live⟩
  have offered (h : Nat) (past : k ≤ h) :
      ∃ m ≥ h, ((r.state m).native.drain.ledger (timed (r.state m)) issue).process = .crashed ∧
        (r.state m).keepsMode (r.state m).fleet ∧ (r.state m).native.pendingInput = none := by
    obtain ⟨m, after, quiet⟩ := R9.nextQuietSample r limits h configured
    have lower := Nat.le_trans past after
    exact ⟨m, after, crashed m lower quiet, keeps m lower, quiet⟩
  by_cases attached : (r.state 0).modeIssue = some issue
  · have aligned (h : Nat) (past : k ≤ h) :
        ∃ m ≥ h, ((r.state m).native.drain.ledger (timed (r.state m)) issue).process = .crashed ∧
          (r.state m).attachedControlAgrees issue ∧ (r.state m).keepsMode (r.state m).fleet ∧
          (r.state m).native.pendingInput = none := by
      obtain ⟨m, after, down, mode, quiet⟩ := offered h past
      have exactIssue := (R9.modeAttachmentFixed r m).trans attached
      exact ⟨m, after, down, R9.bootedAttachmentCoherent r boot limits (configured 0) m issue exactIssue
        (mode _ exactIssue), mode, quiet⟩
    obtain ⟨m, later, label, _, buffer, _, recovered⟩ :=
      R9.fairAttachedBoot r issue k limits attached (service.2.2.2.2.2.2.2.1 _ attached) configured aligned
    have quiet := noBufferedBoot r m limits (configured m) (fun buf => by
      rw [label]
      cases buf <;> simp [RuleRunner.NativeUrgency.handles])
    have impossible := crashed (m+1) (Nat.le_trans later (Nat.le_succ m)) (buffer.trans quiet)
    rw [recovered] at impossible
    cases impossible
  · obtain ⟨m, later, label, _, _, recovered⟩ := R9.fairDrainBoot r service k issue attached offered
    have quiet := noBufferedBoot r m limits (configured m) (fun buf => by
      rw [label]
      cases buf <;> simp [RuleRunner.NativeUrgency.handles])
    have step := r.nativeStepAt m _ label (by intro a bad; cases bad)
    have policy : r.policy m = Original := by simp [Runner.policy]
    rw [policy] at step
    have impossible := crashed (m+1) (Nat.le_trans later (Nat.le_succ m)) ((nativeBootKeepsBuffer step).trans quiet)
    rw [recovered] at impossible
    cases impossible

#print axioms quietLiveIssueRecurs

end Engine.V7.Contracts.Proofs.Outbox

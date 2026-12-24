import Engine.Proofs.R9.TerminalLifetime

namespace Engine.V7.Contracts.Proofs.Outbox

open Engine.V6 TimedFleet

private theorem issueModeBetween (r : Runner Original) (limits : Limits)
    (configured : (r.state 0).native.limits = some limits) {n m k issue : Nat}
    (lower : n ≤ k) (upper : k ≤ m) {first last : Issue}
    (opened : (world (r.state n)).dispatch.issues issue = some first)
    (current : (world (r.state m)).dispatch.issues issue = some last)
    (sameEpoch : last.modeEpoch = first.modeEpoch) :
    ∃ row, (world (r.state k)).dispatch.issues issue = some row ∧ row.modeEpoch = first.modeEpoch := by
  obtain ⟨row, found, advanced⟩ := R9.issueModeEpochNeverBackwards r limits configured n issue first opened k lower
  obtain ⟨endRow, saved, noReverse⟩ := R9.issueModeEpochNeverBackwards r limits configured k issue row found m upper
  have equal := Option.some.inj (saved.symm.trans current)
  subst endRow
  exact ⟨row, found, by omega⟩

/-- An addressed non-grant effect keeps its active window and disposition
until the issue's actual Dispatch mode epoch advances. This does not assume
that a process stays up during the window. -/
theorem activeWorkWindowPersists (r : Runner Original) (limits : Limits)
    (configured : (r.state 0).native.limits = some limits) {n m issue : Nat}
    (address : NativeDrain.Addr) (notGrant : ∀ generation, address.1 ≠ .admissionGrant generation)
    (mode : OpaqueModeDrain.Mode) (later : n ≤ m) {first last : Issue}
    (opened : (world (r.state n)).dispatch.issues issue = some first)
    (current : (world (r.state m)).dispatch.issues issue = some last)
    (sameEpoch : last.modeEpoch = first.modeEpoch)
    (active : ((r.state n).native.drain.ledger (timed (r.state n)) issue).phase = .active mode) :
    R9.SameTerminalWindow (r.state n).native.drain (r.state m).native.drain
      (timed (r.state n)) (timed (r.state m)) issue address ∧
      NativeDrain.issueMode last = NativeDrain.issueMode first := by
  induction m generalizing last with
  | zero =>
    have start : n = 0 := by omega
    subst n
    have equal := Option.some.inj (current.symm.trans opened)
    subst last
    exact ⟨⟨rfl, rfl, rfl⟩, rfl⟩
  | succ k previous =>
    by_cases firstCut : n = k+1
    · subst n
      have equal := Option.some.inj (current.symm.trans opened)
      subst last
      exact ⟨⟨rfl, rfl, rfl⟩, rfl⟩
    · have prior : n ≤ k := by omega
      obtain ⟨row, found, epoch⟩ := issueModeBetween r limits configured prior (Nat.le_succ k) opened current sameEpoch
      obtain ⟨history, modeBefore⟩ := previous prior found epoch
      obtain ⟨step, modeAfter⟩ := R9.composedWindow configured address mode notGrant
        (history.1.trans active) found current (sameEpoch.trans epoch.symm)
      exact ⟨⟨step.1.trans history.1, step.2.1.trans history.2.1, step.2.2.trans history.2.2⟩,
        modeAfter.trans modeBefore⟩

#print axioms activeWorkWindowPersists

end Engine.V7.Contracts.Proofs.Outbox

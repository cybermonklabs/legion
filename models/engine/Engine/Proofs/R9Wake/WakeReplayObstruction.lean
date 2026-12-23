import Engine.Proofs.R9Wake.WakeReplayRound

namespace Engine.V7.Contracts.Proofs.R9

open Engine.V6 TimedFleet

/-- The same answered ask does not make progress on a suffix that never
replaces its run, never hands it to A1, and never offers a jointly eligible
wake. This lemma identifies the failed disjunction, not a fairness witness. -/
theorem disjointWakeCutsRefuteProgress (r : Runner Original) (n : Nat) (key : EscalationKey) (ask : Nat)
    (limits : Limits) (configured : ∀ m ≥ n, (r.state m).native.limits = some limits)
    (wait : ∀ m ≥ n, CurrentWait (r.state m) key ask)
    (sameRun : ∀ m ≥ n, ∃ row, (world (r.state m)).dispatch.issues key.issue = some row ∧
      row.key key.issue = key ∧ row.closed ≠ some key ∧
      (∀ stop, row.stopped = some stop → stop.stopped ≠ key))
    (notLegacy : ∀ m ≥ n, ((r.state m).native.drain.ledger (timed (r.state m)) key.issue).phase ≠ .active .a1)
    (disjoint : ∀ m ≥ n, (∃ c, (r.state m).gap = some c ∧ c.connected = false) ∨
      ∃ epoch, DutyDrainAt (r.state m) key.issue epoch) :
    ¬ ∃ m ≥ n, IssueReplaced r m key ∨ LegacyWakeHandoff r n m key ask ∨
      Seen r m (.base (.engine (.engine (.wakePersonWait key.issue)))) := by
  rintro ⟨m, later, replaced | handoff | label⟩
  · obtain ⟨row, found, same, notClosed, notStopped⟩ := sameRun m later
    obtain ⟨other, atCut, ended⟩ := replaced
    have eq := Option.some.inj (found.symm.trans atCut)
    subst other
    rcases ended with closed | ⟨stop, stopped, belongs⟩ | different
    · exact notClosed closed
    · exact notStopped stop stopped belongs
    · exact different same.symm
  · obtain ⟨switched, switchedBefore, nativeSwitch, nativeBefore, fence, epoch, old, target, abort,
      reservation, payload, owed, record, conclusion, installed, run, legacy, _⟩ := handoff
    exact notLegacy m later legacy
  · obtain ⟨_, _, _, _, registration, _, _⟩ := wait m later
    obtain ⟨daemon, _, _⟩ := selectedWakeFrame r m key.issue ask label registration
    have notSender : ∀ action, r.event m ≠ .sender action := by
      intro action equal
      change timedEvent (r.event m) = _ at label
      rw [equal] at label
      cases label
    have actual := r.nativeStepAt m (r.event m) rfl notSender
    have policy : r.policy m = Original := by simp [Runner.policy]
    rw [policy, daemon] at actual
    exact disconnectedOrDrainingRejectsWake (r.state m) limits (configured m later) key ask (wait m later)
      (disjoint m later) (r.event m) (r.state (m + 1)) label actual

#print axioms disjointWakeCutsRefuteProgress

end Engine.V7.Contracts.Proofs.R9

import Engine.Proofs.R9.PersonWake
import Engine.Proofs.R9.WakeSelected
import Engine.Proofs.R9.Terminal

namespace Engine.V7.Contracts.Proofs.R9

open Engine.V6 TimedFleet

private abbrev wakeEvent (issue : IssueId) : TimedFleet.Event := .base (.engine (.engine (.wakePersonWait issue)))

/-- When the same answered registration is retained and its actual joint
opportunities recur, the existing daemon service selects its real wake.
This is a service lemma, not a new premise of the runner contract. -/
theorem recurringJointWakeSelects (r : Runner Original) (service : DaemonService r)
    (n : Nat) (key : EscalationKey) (ask : Nat)
    (waiting : ∀ m ≥ n, CurrentWait (r.state m) key ask)
    (answered : ∀ m ≥ n, (world (r.state m)).dispatch.personAnswers ask = some ())
    (held : ∀ m ≥ n, (fleet (r.state m)).hasAdmittedSlot key)
    (mode : (r.state n).keepsMode (timed (r.state n)))
    (opportunities : ∀ k ≥ n, ∃ m ≥ k,
      (r.state m).native.pendingInput = none ∧
      RuleRunner.nativeDeciderOwns (r.state m).native.drain (timed (r.state m)) key ∧
      (∀ cursor, (r.state m).gap = some cursor → cursor.connected = true)) :
    ∃ m ≥ n, Seen r m (wakeEvent key.issue) ∧
      (world (r.state m)).daemon.personWaits key.issue = some ask ∧
      (world (r.state (m + 1))).daemon.personWaits key.issue = none ∧
      (fleet (r.state (m + 1))).occupied = (fleet (r.state m)).occupied ∧
      (fleet (r.state (m + 1))).grantReplies = (fleet (r.state m)).grantReplies := by
  obtain ⟨m, later, _, saw⟩ := service.1 (wakeEvent key.issue) trivial n (by
    intro k lower
    obtain ⟨m, after, quiet, owns, connected⟩ := opportunities k lower
    have retained := Nat.le_trans lower after
    have pinned : r.policy m = Original := by simp [Runner.policy]
    obtain ⟨e, t, label, step, priority, _⟩ := wakeEnabledAtAnsweredWait (r.state m) key ask
      (waiting m retained) (answered m retained) (held m retained) owns quiet
      (modeFramePersists r n mode m retained) connected
    exact ⟨m, after, e, t, label, pinned.symm ▸ step, pinned.symm ▸ priority⟩)
  obtain ⟨_, _, _, _, registered, _, _⟩ := waiting m later
  obtain ⟨_, _, cleared, occupied, replies⟩ := selectedWakeFrame r m key.issue ask saw registered
  exact ⟨m, later, saw, registered, cleared, occupied, replies⟩

#print axioms recurringJointWakeSelects

end Engine.V7.Contracts.Proofs.R9

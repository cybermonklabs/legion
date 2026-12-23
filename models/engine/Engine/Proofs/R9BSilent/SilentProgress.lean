import Engine.Proofs.R9.SilentReceipt
import Engine.Proofs.R9.SilentService
import Engine.Proofs.R9BSilent.WorkDrainResolution
import Engine.Proofs.FairContinuation.ClockFrame
import Engine.Proofs.R9BSilent.DrainProgress
import Engine.Proofs.R9BSilent.TypedConclusion
import Engine.Proofs.R9BSilent.RetainedSilence
import Engine.Proofs.R9BSilent.ArchitectSlot
import Engine.Proofs.R9BSilent.ReceiptHistory
import Engine.Proofs.R9BSilent.NudgeRecords
import Engine.Proofs.R9BSilent.ReplacementDebt
import Engine.Proofs.R9BSilent.WorkWait
import Engine.Proofs.R9BSilent.ConclusionSlot
import Engine.Proofs.R9BSilent.DrainSlot
import Engine.Proofs.R9BSilent.OrdinaryCoverage
import Engine.Proofs.R9BSilent.TerminalRelease
import Engine.Proofs.R9BSilent.DrainNudgeFrame

namespace Engine.V7.Contracts.Proofs.R9BSilent

open Engine.V6 TimedFleet

/-- A continuously current native reader with the exact open duty cannot
remain unread. The scheduled intake itself sets its receipt and clock. -/
theorem persistentUnreadWorkGetsReceipt (r : Runner Original) (n id : Nat) (key : EscalationKey)
    (attempt : SessionId) (limits : Limits) (daemon : DaemonService r)
    (configured : ∀ k, (r.state k).native.limits = some limits)
    (mode : (r.state n).keepsMode (timed (r.state n)))
    (persists : ∀ k ≥ n, DutyOpen (r.state k) key (.work id) ∧
      (timed (r.state k)).current key ∧ NativeSilentArchitect (r.state k) key attempt)
    (receiptOrUnread : ∀ k ≥ n, (r.state k).native.duties.reads (.work id, attempt) = none ∨
      ((r.state k).native.duties.reads (.work id, attempt) = some key ∧
        ∃ clock, (r.state k).native.firstDeliveryAt (.work id, attempt) = some clock)) :
    ∃ k ≥ n, (r.state k).native.duties.reads (.work id, attempt) = some key ∧
      ∃ clock, (r.state k).native.firstDeliveryAt (.work id, attempt) = some clock := by
  classical
  apply Classical.byContradiction
  intro missing
  obtain ⟨_, _, _, _, _, _, _, _, _, service, _⟩ := daemon
  have always : ∀ j ≥ n, ∃ k ≥ j, DutyDeliveryEnabled r k (.work id) attempt := by
    intro j lower
    obtain ⟨k, later, quiet⟩ := R9.nextQuietSample r limits j configured
    have after := Nat.le_trans lower later
    obtain ⟨opened, current, reader⟩ := persists k after
    have unread := (receiptOrUnread k after).resolve_right (fun receipt => missing ⟨k, after, receipt⟩)
    exact ⟨k, later, R9.workDutyDeliveryOffered r k id key attempt opened current reader unread quiet
      (R9.modeFramePersists r n mode k after)⟩
  obtain ⟨k, later, owner, selected, enabled⟩ := service id attempt n always
  exact missing ⟨k + 1, Nat.le_trans later (Nat.le_succ _),
    R9.selectedWorkDeliveryRecordsClock r k id key attempt owner selected enabled (persists k later).1⟩

private theorem clockMonotone (r : Runner Original) (n : Nat) :
    ∀ m ≥ n, (timed (r.state n)).now ≤ (timed (r.state m)).now := by
  intro m
  induction m with
  | zero =>
    intro h
    have eq : n = 0 := by omega
    subst n
    exact Nat.le_refl _
  | succ m ih =>
    intro later
    by_cases before : n ≤ m
    · exact Nat.le_trans (ih before) (FairContinuation.composedClockMonotone (r.valid m))
    · have eq : n = m + 1 := by omega
      rw [eq] <;> exact Nat.le_refl _

private theorem replacementFrame {rules : Rules} {s t : RuleRunner.State} {p id attempt}
    (step : RuleRunner.Step rules s p (.replaceSilent id attempt) t) :
    p = .daemon ∧ ∃ d nudge, (world s).dispatch.obligations id = some d ∧
      (world t).dispatch.obligations id = some d ∧
      (world s).daemon.nudged id = some nudge ∧ (world t).daemon.nudged id = some nudge ∧
      (fleet t).occupied = (fleet s).occupied ∧
      (world t).daemon.attempts attempt = some ⟨d.key, .architect, .ended⟩ := by
  cases step with
  | replaceSilent _ _ d _ nudge _ stored _ _ _ nudged _ _ _ _ =>
    refine ⟨rfl, d, nudge, stored, stored, nudged, nudged, rfl, ?_⟩
    change put _ attempt (some (⟨d.key, .architect, .ended⟩ : Attempt)) attempt = _
    simp [put]

/-- Once both clocks exist, replacement service waits for the later clock
and selects the exact old attempt, not some other architect's handler. -/
theorem persistentDeliveredDutySelectsReplacement (r : Runner Original) (n id : Nat)
    (d : OwedRecord) (attempt : SessionId) (nudge delivery : Nat) (limits : Limits)
    (daemon : DaemonService r) (clock : ClockRuns r)
    (configured : ∀ k, (r.state k).native.limits = some limits)
    (persists : ∀ k ≥ n, (∀ j, n ≤ j → j < k → r.event j ≠ .replaceSilent id attempt) →
      (world (r.state k)).dispatch.obligations id = some d ∧
      (world (r.state k)).dispatch.decided id = none ∧ (timed (r.state k)).current d.key ∧
      NativeSilentArchitect (r.state k) d.key attempt ∧
      (world (r.state k)).daemon.nudged id = some nudge ∧
      ¬ (world (r.state k)).openPersonWait d.key ∧
      (r.state k).native.duties.reads (.work id, attempt) = some d.key ∧
      (r.state k).native.firstDeliveryAt (.work id, attempt) = some delivery ∧
      (r.state k).native.workers.retained (id, d.deadline) = none) :
    ∃ k ≥ n, r.owner k = .daemon ∧ r.event k = .replaceSilent id attempt := by
  classical
  apply Classical.byContradiction
  intro missing
  have notTaken : ∀ j ≥ n, r.event j ≠ .replaceSilent id attempt := by
    intro j later selected
    have edge := r.nativeStepAt j _ selected (by intro _ impossible; cases impossible)
    exact missing ⟨j, later, (replacementFrame edge).1, selected⟩
  obtain ⟨atDue, lower, elapsed⟩ := clock n (max nudge delivery + limits.replace d.key.issue)
  obtain ⟨_, _, _, _, _, _, _, _, service, _⟩ := daemon
  have recur : ∀ j ≥ atDue,
      ∃ k ≥ j, ∃ e t, e = .replaceSilent id attempt ∧
        RuleRunner.Step (r.policy k) (r.state k) .daemon e t ∧
        RuleRunner.NativeUrgency.permits (r.policy k) (r.state k) e := by
    intro j afterDue
    obtain ⟨k, later, quiet⟩ := R9.nextQuietSample r limits j configured
    have enough := Nat.le_trans afterDue later
    obtain ⟨stored, openDuty, current, reader, nudged, wait, received, sampled, retained⟩ :=
      persists k (Nat.le_trans lower enough) fun j after _ => notTaken j after
    obtain ⟨t, edge, priority, _⟩ :=
      R9.deliveredSilentReplacementOffered (r.state k) limits id d attempt nudge delivery
        (configured k) quiet stored openDuty current reader nudged wait received sampled
        (Nat.le_trans elapsed (clockMonotone r atDue k enough)) retained
    have pinned : r.policy k = Original := by simp [Runner.policy]
    exact ⟨k, later, _, t, rfl, pinned.symm ▸ edge, pinned.symm ▸ priority⟩
  obtain ⟨k, later, owner, selected⟩ := service id attempt atDue recur
  exact missing ⟨k, Nat.le_trans lower later, owner, selected⟩

/-- An actual selected replacement leaves the same debt, nudge and slot;
it ends the exact attempt named by the handler. -/
theorem selectedReplacementEndsAttempt (r : Runner Original) (k id : Nat) (attempt : SessionId)
    (selected : r.event k = .replaceSilent id attempt) :
    ∃ d nudge, (world (r.state k)).dispatch.obligations id = some d ∧
      (world (r.state (k + 1))).dispatch.obligations id = some d ∧
      (world (r.state k)).daemon.nudged id = some nudge ∧
      (world (r.state (k + 1))).daemon.nudged id = some nudge ∧
      (fleet (r.state (k + 1))).occupied = (fleet (r.state k)).occupied ∧
      (world (r.state (k + 1))).daemon.attempts attempt = some ⟨d.key, .architect, .ended⟩ := by
  have actual := r.nativeStepAt k _ selected (by intro _ impossible; cases impossible)
  exact (replacementFrame actual).2

#print axioms selectedReplacementEndsAttempt
#print axioms persistentDeliveredDutySelectsReplacement
#print axioms persistentUnreadWorkGetsReceipt

end Engine.V7.Contracts.Proofs.R9BSilent

import Engine.Contracts

namespace Engine.V7.Proofs.R12b2

open Engine.V6 Contracts

theorem changedObligationRefutesDeadlines {rules : Rules} {r : Runner rules} {b : Boundary}
    {n id : Nat} {owed next : OwedRecord}
    (prior : (world (r.state n)).dispatch.obligations id = some owed)
    (later : (world (r.state (n + 1))).dispatch.obligations id = some next)
    (moved : owed.deadline < next.deadline) : ¬ Deadlines r b := by
  intro safe
  have eq := Option.some.inj ((safe.2.2.1 n id owed prior).symm.trans later)
  exact (Nat.ne_of_lt moved) (congrArg OwedRecord.deadline eq)

theorem doubleReceiptRefutesWorkRecord {rules : Rules} {r : Runner rules} {b : Boundary}
    {n m issue action} (distinct : n < m) (first : b.actionReceipt n issue action)
    (second : b.actionReceipt m issue action) : ¬ WorkRecord r b :=
  fun safe => (Nat.ne_of_lt distinct) (safe.2.2.1 n m issue action first second)

theorem unapprovedEndedReportRefutesWorkRecord {rules : Rules} {r : Runner rules} {b : Boundary}
    {n id report} (fresh : (world (r.state n)).dispatch.recordedReports id = none)
    (recorded : (world (r.state (n + 1))).dispatch.recordedReports id = some report)
    (ended : (world (r.state n)).daemon.attempts report.attempt = some ⟨report.key, .worker, .ended⟩)
    (unapproved : (world (r.state n)).dispatch.acceptedLate id ≠ some report) : ¬ WorkRecord r b := by
  intro safe
  obtain ⟨_, _, _, _, _, _, _, _, prompt | approved⟩ := safe.2.2.2 n id report fresh recorded
  · rw [ended] at prompt
    cases prompt
  · exact unapproved approved

theorem misroutedNoticeRefutesRule {rules : Rules} {r : Runner rules} {b : Boundary}
    {n key} (notice : NoticeAt r n key .controller none) : ¬ (r9B r b ∧ RouteNotice r) := by
  intro safe
  have bad := (safe.2 n key .controller none notice).1
  cases bad

theorem untouchedChildRefutesCascade {rules : Rules} {r : Runner rules} {b : Boundary}
    {n} {w : CascadeProbe}
    (different : w.child ≠ w.stop.stopped.issue)
    (linked : (world (r.state n)).dispatch.parents w.child = some w.stop.stopped.issue)
    (child : (world (r.state n)).dispatch.issues w.child = some w.row)
    (openChild : w.row.row.status ≠ .done)
    (stop : NewStop r n w.stop)
    (epoch : w.stop.newEpoch = w.stop.stopped.epoch + 1)
    (unchanged : (world (r.state (n + 1))).dispatch.issues w.child = some w.row) :
    ¬ (singleOwnership r ∧ r9B r b ∧ ParentStop r ∧ Retirement r b) := by
  intro safe
  obtain ⟨_, before, after, found, next, key, fresh, wrote, _⟩ := stop
  have receipt : after.stopped = some ⟨before.key w.stop.stopped.issue, w.stop.actor,
      (before.key w.stop.stopped.issue).epoch + 1⟩ := by
    rw [wrote, key, ← epoch]
  have updated := safe.2.2.1 n _ _ _ found next (fun h => fresh (h.symm.trans wrote)) w.child w.row w.stop.actor
    different (.child linked) child openChild receipt
  have contradiction := congrArg (fun row : Issue => row.row.basis.epoch)
    (Option.some.inj (unchanged.symm.trans updated))
  change w.row.row.basis.epoch = w.row.row.basis.epoch + 1 at contradiction
  omega

theorem lateChildRefutesRetirement {rules : Rules} {r : Runner rules} {b : Boundary}
    {n arrival} {w : CascadeProbe}
    (fed : StopFeedWithinBound r b n w.childStop arrival)
    (live : (world (r.state (n + 1))).daemon.attempts w.attempt = some ⟨w.row.key w.child, .architect, .running⟩)
    (late : ∀ m > n, (timed (r.state m)).now ≤ (timed (r.state (n + 1))).now + b.stopLimit w.child →
      (world (r.state m)).daemon.attempts w.attempt ≠ some ⟨w.row.key w.child, .architect, .ended⟩) :
    ¬ (ParentStop r ∧ Retirement r b) := by
  intro safe
  obtain ⟨m, later, bound, ended⟩ := safe.2.2 n w.childStop arrival w.attempt
    ⟨w.row.key w.child, .architect, .running⟩ fed live rfl (Nat.lt_succ_self _)
      (by decide : AttemptPhase.running ≠ .ended)
  exact late m later bound ended

theorem unstampedReceiptRefutesModeFence {rules : Rules} {r : Runner rules} {b : Boundary}
    {n issue effect row}
    (stamp : (world (r.state n)).dispatch.issues issue = some row)
    (old : effect.epoch < row.modeEpoch) (start : effect.kind = .start)
    (receipt : b.effectAt n issue effect) : ¬ ModeFence r b := by
  intro safe
  obtain ⟨current, found, _, equal, _, _⟩ := safe.2.2.2.2.1 n issue effect receipt (by rw [start]; decide)
  have same := Option.some.inj (found.symm.trans stamp)
  exact (Nat.ne_of_lt old) (same ▸ equal)

theorem unfinishedOpaqueDrainRefutesModeFence {rules : Rules} {r : Runner rules} {b : Boundary}
    {n epoch target effect}
    (switch : r.event n = .mode (.finishSwitch epoch target))
    (queued : (r.state n).mode.effects effect.id = some effect) (localEffect : effect.kind ≠ .mergeAuthorization)
    (missing : (r.state (n + 1)).mode.dispositions effect.id = none) : ¬ ModeFence r b := by
  intro safe
  obtain ⟨_, _, retained⟩ := safe.2.1 n epoch target switch effect.id effect queued localEffect
  rw [missing] at retained
  cases retained

#print axioms changedObligationRefutesDeadlines
#print axioms doubleReceiptRefutesWorkRecord
#print axioms unapprovedEndedReportRefutesWorkRecord
#print axioms misroutedNoticeRefutesRule
#print axioms untouchedChildRefutesCascade
#print axioms lateChildRefutesRetirement
#print axioms unstampedReceiptRefutesModeFence
#print axioms unfinishedOpaqueDrainRefutesModeFence

end Engine.V7.Proofs.R12b2

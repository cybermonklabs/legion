import Engine.Contracts

namespace Engine.V7.Proofs.R12b

open Engine.V6 Contracts

/-- A launch edge without committed worker work violates the row-14 property. -/
theorem unrequestedWorkerRefutesRule {rules : Rules} {r : Runner rules} {b : Boundary}
    {n key id} (start : Seen r n (.worker key id))
    (unrequested : ∀ (req : V3.RequestKey) (work : V3.WorkRequest), req.runEpoch = key.epoch →
      (world (r.state n)).dispatch.work key.issue req = some work → work.worker ≠ id) :
    ¬ (r9B r b ∧ WorkerRequested r) := by
  intro safe
  obtain ⟨req, work, found, epoch, chosen⟩ := safe.2 n key id (Or.inl start)
  exact unrequested req work epoch found chosen

/-- A retry after a known refusal is not a lawful recovery of a lost answer. -/
theorem replayedRefusalRefutesRequests {rules : Rules} {r : Runner rules} {b : Boundary}
    {n id cursor} (found : (r.state n).request = some cursor)
    (refusal : cursor.receipt = some .preconditionFailed) (taken : r.event n = .request (.retry id)) :
    ¬ Requests r b := by
  intro safe
  obtain ⟨actual, atCut, _, unseen, _⟩ := safe.2.2.1 n id taken
  have same := Option.some.inj (found.symm.trans atCut)
  subst actual
  rw [refusal] at unseen
  cases unseen

/-- Committing a fresh report without its obligation violates the original
atomic source-and-obligation clause, not just a field of the after-state. -/
theorem orphanReportRefutesDurableLife {rules : Rules} {r : Runner rules} {b : Boundary}
    {n id report} (first : (world (r.state n)).dispatch.recordedReports id = none)
    (stored : (world (r.state (n + 1))).dispatch.recordedReports id = some report)
    (missing : (world (r.state (n + 1))).dispatch.obligations report.obligation = none) :
    ¬ DurableLife r b := by
  intro safe
  obtain ⟨_, duty, _⟩ := safe.1.2.2.2.2.2.2.1 n id report first stored
  rw [missing] at duty
  cases duty

/-- Two receipts for the same stable action contradict the work-record rule. -/
theorem doubleReceiptRefutesWorkRecord {rules : Rules} {r : Runner rules} {b : Boundary}
    {n m i action} (distinct : n < m) (first : b.actionReceipt n i action)
    (second : b.actionReceipt m i action) : ¬ WorkRecord r b :=
  fun safe => (Nat.ne_of_lt distinct) (safe.2.2.1 n m i action first second)

/-- A controller notice is not a notice to the parent architect. -/
theorem misroutedNoticeRefutesRule {rules : Rules} {r : Runner rules} {b : Boundary}
    {n key} (notice : NoticeAt r n key .controller none) : ¬ (r9B r b ∧ RouteNotice r) := by
  intro safe
  have bad := (safe.2 n key .controller none notice).1
  cases bad

#print axioms unrequestedWorkerRefutesRule
#print axioms replayedRefusalRefutesRequests
#print axioms orphanReportRefutesDurableLife
#print axioms doubleReceiptRefutesWorkRecord
#print axioms misroutedNoticeRefutesRule

end Engine.V7.Proofs.R12b

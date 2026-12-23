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

theorem spentBudgetRefutesDeadlines {rules : Rules} {r : Runner rules} {b : Boundary}
    {n id key} (running : (world (r.state n)).daemon.attempts id = some ⟨key, .worker, .running⟩)
    (spent : b.workerBudget key.issue ≤ b.workerSpent n id)
    (ignored : ∀ m ≥ n, ¬ IssueReplaced r m key ∧ ¬ b.workerExhausted m id) : ¬ Deadlines r b := by
  intro safe
  obtain ⟨m, later, replaced | ⟨exhausted, _⟩⟩ := safe.2.2.2.2.1 n id key running spent
  · exact (ignored m later).1 replaced
  · exact (ignored m later).2 exhausted

theorem repeatedRetentionRefutesDeadlines {rules : Rules} {r : Runner rules} {b : Boundary}
    {n m id record} (later : n < m) (first : b.retained n id = some record)
    (second : b.retained m id = some record) : ¬ Deadlines r b := by
  intro safe
  have retention : WorkerRetention r b := safe.2.1.2.2.2.2.2
  exact (Nat.ne_of_lt later) ((retention.1 n id record first).2 m record second rfl)

theorem repeatedNudgeRefutesWorkerRetention {rules : Rules} {r : Runner rules} {b : Boundary}
    {n m id owed} (later : n < m)
    (early : (world (r.state n)).dispatch.obligations id = some owed)
    (late : (world (r.state m)).dispatch.obligations id = some owed)
    (nudged : Nudged r n id) (again : Nudged r m id) : ¬ WorkerRetention r b := by
  intro retention
  exact (Nat.ne_of_lt later) (retention.2 n m id owed owed early late rfl nudged again)

theorem repeatedNudgeRefutesDeadlines {rules : Rules} {r : Runner rules} {b : Boundary}
    {n m id owed} (later : n < m)
    (early : (world (r.state n)).dispatch.obligations id = some owed)
    (late : (world (r.state m)).dispatch.obligations id = some owed)
    (nudged : Nudged r n id) (again : Nudged r m id) : ¬ Deadlines r b :=
  fun safe => repeatedNudgeRefutesWorkerRetention later early late nudged again safe.2.1.2.2.2.2.2

theorem unendingSilenceRefutesReplacement {rules : Rules} {r : Runner rules} {b : Boundary}
    {n id owed attempt} (found : (world (r.state n)).dispatch.obligations id = some owed)
    (due : owed.deadline ≤ (timed (r.state n)).now) (notRetained : ¬ AlreadyRetained r b n id owed)
    (stuck : ∀ m ≥ n, NativeSilentArchitect (r.state m) owed.key attempt ∧
      (world (r.state m)).dispatch.decided id = none ∧ ¬ IssueReplaced r m owed.key ∧
      ¬ RetainedOn r b m id owed attempt ∧ ¬ PermittedSilentWait r b m owed.key id owed) : ¬ SilentReplacement r b := by
  intro silence
  have staysLive (m : Nat) (late : n ≤ m) :
      (world (r.state m)).daemon.attempts attempt ≠ some ⟨owed.key, .architect, .ended⟩ := by
    intro ended
    have live := (stuck m late).1.1.2
    rw [ended] at live
    cases live
  have noCutover (m : Nat) (late : n ≤ m) : ¬ SilentDutyCutover r m owed.key id owed := by
    rintro ⟨fence, cutAfter, epoch, res, debt, _, _, _, _, _, _, _, endCut, endAfter, during, _⟩
    have draining := (during (fence + 1) (Nat.lt_succ_self _) (Nat.succ_le_of_lt endAfter)).2.1
    obtain ⟨_, _, _, _, active, _⟩ := (stuck (fence + 1) (by omega)).1.2.1
    rw [draining] at active
    cases active
  obtain previous | ⟨m, later, decided | replaced | waiting | departed | cutover | ⟨_, _, _, k, after, resolved⟩⟩ :=
    silence n owed.key id owed attempt found rfl (stuck n (Nat.le_refl _)).2.1
      (stuck n (Nat.le_refl _)).1 due
  · exact notRetained previous
  · exact decided (stuck (m + 1) (by omega)).2.1
  · exact (stuck m later).2.2.1 replaced
  · exact (stuck m later).2.2.2.2 waiting
  · exact staysLive (m + 1) (by omega) departed.2.2.2.1
  · exact noCutover m later cutover
  · rcases resolved with decided | replaced | retained | waiting | departed | cutover | ⟨_, ended, _⟩
    · exact decided (stuck (k + 1) (by omega)).2.1
    · exact (stuck k (by omega)).2.2.1 replaced
    · exact (stuck k (by omega)).2.2.2.1 retained
    · exact (stuck k (by omega)).2.2.2.2 waiting
    · exact staysLive (k + 1) (by omega) departed.2.2.2.1
    · exact noCutover k (by omega) cutover
    · exact staysLive (k + 1) (by omega) ended

theorem unendingSilenceRefutesDeadlines {rules : Rules} {r : Runner rules} {b : Boundary}
    {n id owed attempt} (found : (world (r.state n)).dispatch.obligations id = some owed)
    (due : owed.deadline ≤ (timed (r.state n)).now) (notRetained : ¬ AlreadyRetained r b n id owed)
    (stuck : ∀ m ≥ n, NativeSilentArchitect (r.state m) owed.key attempt ∧
      (world (r.state m)).dispatch.decided id = none ∧ ¬ IssueReplaced r m owed.key ∧
      ¬ RetainedOn r b m id owed attempt ∧ ¬ PermittedSilentWait r b m owed.key id owed) : ¬ Deadlines r b :=
  fun safe => unendingSilenceRefutesReplacement found due notRetained stuck safe.2.1.2.2.2.2.1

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

theorem staleOpaqueCommitRefutesModeFence {rules : Rules} {r : Runner rules} {b : Boundary}
    {n issue effect row}
    (attached : (r.state n).modeIssue = some issue)
    (commits : r.event n = .mode (.commit effect))
    (found : (world (r.state n)).dispatch.issues issue = some row)
    (old : effect.epoch < row.modeEpoch) (localEffect : effect.kind ≠ .mergeAuthorization) :
    ¬ ModeFence r b := by
  intro safe
  obtain ⟨i, current, attach, saved, eq, _, _⟩ := safe.1 n effect commits localEffect
  have same : i = issue := Option.some.inj (attach.symm.trans attached)
  subst i
  have sameRow := Option.some.inj (saved.symm.trans found)
  exact (Nat.ne_of_lt old) (sameRow ▸ eq)

theorem unfinishedNativeAttachedDrainRefutesModeFence {rules : Rules} {r : Runner rules} {b : Boundary}
    {n issue epoch target before after addr effect}
    (attached : (r.state n).modeIssue = some issue)
    (switches : r.event n = .mode (.finishSwitch epoch target))
    (oldRow : (world (r.state n)).dispatch.issues issue = some before)
    (newRow : (world (r.state (n + 1))).dispatch.issues issue = some after)
    (active : (b.modeLedger (n + 1) issue).phase = .active target)
    (queued : (b.modeLedger n issue).effects addr = some effect)
    (localEffect : effect.kind ≠ .mergeAuthorization)
    (notGrant : ∀ old, addr ≠ (.admissionGrant old, effect.id))
    (missing : (b.modeLedger (n + 1) issue).nativeDispositions addr = none) :
    ¬ ModeFence r b := by
  intro safe
  have coverage := safe.2.2.2.2.2.2.1 n issue before after oldRow newRow
    (Or.inr (Or.inr ⟨attached, epoch, target, switches⟩))
    (fun _ _ h => by rw [active] at h; cases h) addr effect queued localEffect
  rcases coverage with ⟨_, _, recorded⟩ | ⟨old, _, addrEq, _⟩
  · rw [missing] at recorded
    cases recorded
  · exact notGrant old addrEq

#print axioms changedObligationRefutesDeadlines
#print axioms spentBudgetRefutesDeadlines
#print axioms repeatedRetentionRefutesDeadlines
#print axioms repeatedNudgeRefutesWorkerRetention
#print axioms repeatedNudgeRefutesDeadlines
#print axioms unendingSilenceRefutesReplacement
#print axioms unendingSilenceRefutesDeadlines
#print axioms doubleReceiptRefutesWorkRecord
#print axioms unapprovedEndedReportRefutesWorkRecord
#print axioms misroutedNoticeRefutesRule
#print axioms untouchedChildRefutesCascade
#print axioms lateChildRefutesRetirement
#print axioms unstampedReceiptRefutesModeFence
#print axioms unfinishedOpaqueDrainRefutesModeFence
#print axioms staleOpaqueCommitRefutesModeFence
#print axioms unfinishedNativeAttachedDrainRefutesModeFence

end Engine.V7.Proofs.R12b2

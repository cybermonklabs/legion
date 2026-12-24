import Engine.Proofs.Outbox.WorkAuthorStamp
import Engine.Proofs.Outbox.WorkCapture
import Engine.Proofs.Outbox.WorkReceipts
import Engine.Proofs.Outbox.LiveQuiet
import Engine.Proofs.R9.OutboxQuiet

namespace Engine.V7.Contracts.Proofs.Outbox

open Engine.V6 TimedFleet

private def ReplyIssue (s : World) : DispatchDuty → IssueId → Prop
  | .deliver id, issue => ∃ report, s.agents.reports id = some report ∧ report.key.issue = issue
  | .commit _ decision, issue => decision.key.issue = issue

private theorem fixedReplyIssue (r : Runner Original) (n : Nat) (duty : DispatchDuty)
    (ready : duty.effect.ready (world (r.state n))) :
    ∃ issue, ∀ m ≥ n, ReplyIssue (world (r.state m)) duty issue := by
  cases duty with
  | deliver id =>
    obtain ⟨report, _, known, _⟩ := ready
    exact ⟨report.key.issue, fun m later => ⟨report, authoredReportPersists r n id report known m later, rfl⟩⟩
  | commit _ decision => exact ⟨decision.key.issue, fun _ _ => rfl⟩

private theorem windowEnablesCapture {s : RuleRunner.State} {issue addr row effect}
    (known : (world s).dispatch.issues issue = some row) (epoch : row.modeEpoch = effect.epoch)
    (parked : WorkWindowAt s issue addr row effect)
    (live : (s.native.drain.ledger s.fleet issue).process ≠ .crashed)
    (unused : (s.native.drain.rows issue).receipts addr = none) :
    (∀ e, (s.native.drain.rows issue).effects addr = some e →
      ∃ x, (world s).dispatch.issues issue = some x ∧ (s.native.drain.ledger s.fleet issue).activeAt x e ∧
        (s.native.drain.rows issue).receipts addr = none ∧ (s.native.drain.rows issue).dispositions addr = none) ∧
    ((s.native.drain.rows issue).effects addr = none → s.native.drain.control issue = none) := by
  refine ⟨?_, fun absent => by rw [parked.queued] at absent; cases absent⟩
  intro e saved
  have equal := Option.some.inj (saved.symm.trans parked.queued)
  subst e
  exact ⟨row, known, ⟨live, parked.active, parked.epoch, epoch, parked.mode⟩, unused, parked.undisposed⟩

private theorem workReadyOnQuietIssue (r : Runner Original) (boot : Boots r) (limits : Limits)
    (configured : (r.state 0).native.limits = some limits) (m id issue : Nat) (duty : DispatchDuty)
    (sent : (fleet (r.state m)).workRequests id = some duty) (unanswered : (fleet (r.state m)).workReplies id = none)
    (mode : (r.state m).keepsMode (r.state m).fleet) (quiet : (r.state m).native.pendingInput = none)
    (scope : ReplyIssue (world (r.state m)) duty issue)
    (live : ((r.state m).native.drain.ledger (timed (r.state m)) issue).process ≠ .crashed) :
    ∃ event next, timedEvent event = some (.base (.work (.answer id))) ∧
      RuleRunner.Step (r.policy m) (r.state m) .dispatch event next ∧
      RuleRunner.NativeUrgency.permits (r.policy m) (r.state m) event := by
  have policy : r.policy m = Original := by simp [Runner.policy]
  rw [policy]
  obtain ⟨event, next, label, step, urgency, _⟩ := R9.workReplyEnabledAtOwnedStamp _ id duty sent unanswered quiet mode (by
    intro after actual target addr captured
    have author := workCaptureHasAuthor sent actual captured
    cases author with
    | report reportId report row signed current stamp unanswered =>
      obtain ⟨named, observed, belongs⟩ := scope
      have equal := Option.some.inj (observed.symm.trans signed)
      subst named
      obtain ⟨effect, parked⟩ := reportKeepsWorkWindow r boot limits configured m report.key.issue reportId report row
        signed rfl current stamp
      exact windowEnablesCapture current parked.rowEpoch parked (belongs.symm ▸ live)
        (reportReceiptAbsent r boot limits configured m _ reportId unanswered)
    | decision obligation record row signed current stamp unanswered =>
      have belongs : record.key.issue = issue := scope
      obtain ⟨effect, parked⟩ := decisionKeepsWorkWindow r boot limits configured m record.key.issue obligation record row
        signed rfl current stamp
      exact windowEnablesCapture current parked.rowEpoch parked (belongs.symm ▸ live)
        (decisionReceiptAbsent r boot limits configured m _ obligation unanswered))
  exact ⟨event, next, label, step, urgency⟩

private theorem recurringWorkReply (r : Runner Original) (boot : Boots r) (service : DispatchService r)
    (limits : Limits) (configured : ∀ n, (r.state n).native.limits = some limits)
    (n id : Nat) (duty : DispatchDuty) (sent : (fleet (r.state n)).workRequests id = some duty)
    (k : Nat) (later : n ≤ k) (unanswered : ∀ m ≥ k, (fleet (r.state m)).workReplies id = none) :
    ∃ m ≥ k, ∃ event next, timedEvent event = some (.base (.work (.answer id))) ∧
      RuleRunner.Step (r.policy m) (r.state m) .dispatch event next ∧
      RuleRunner.NativeUrgency.permits (r.policy m) (r.state m) event := by
  have stored := (R9.canonicalRequestsPersist r n).2 id duty sent
  have mode := R9.bootedOutboxMode r boot (.work id duty) n sent
  have keeps : ∀ m ≥ n, (r.state m).keepsMode (r.state m).fleet := R9.modeFramePersists r n mode
  obtain ⟨tail, starts, ready⟩ := R9.quietWorkMustNeedFreshCommit r boot service k id duty (stored k later) unanswered
  obtain ⟨j, after, quiet⟩ := R9.nextQuietSample r limits tail configured
  obtain ⟨issue, scope⟩ := fixedReplyIssue r j duty (ready j after quiet).1
  obtain ⟨m, bound, unbuffered, live⟩ := quietLiveIssueRecurs r boot service limits configured j issue (by
    intro m bound
    exact keeps m (by omega))
  have past : k ≤ m := by omega
  have lower := Nat.le_trans later past
  exact ⟨m, past, workReadyOnQuietIssue r boot limits (configured 0) m id issue duty (stored m lower)
    (unanswered m past) (keeps m lower) unbuffered (scope m bound) live⟩

theorem workRepliesProgress (r : Runner Original) (boot : Boots r) (service : DispatchService r)
    (limits : Limits) (configured : ∀ n, (r.state n).native.limits = some limits)
    (n id : Nat) (duty : DispatchDuty) (sent : (fleet (r.state n)).workRequests id = some duty)
    (pending : (fleet (r.state n)).workReplies id = none) :
    ∃ m ≥ n, ∃ reply, (fleet (r.state m)).workRequests id = some duty ∧
      (fleet (r.state m)).workReplies id = none ∧ (fleet (r.state (m+1))).workReplies id = some reply ∧
      WorkReplyValid (world (r.state m)) (world (r.state (m+1))) duty reply := by
  obtain ⟨m, later, _, saved, waiting, reply, response, valid⟩ :=
    R9.fairPendingWorkReply r service n id duty sent pending (recurringWorkReply r boot service limits configured n id duty sent)
  exact ⟨m, later, reply, saved, waiting, response, valid⟩

#print axioms workRepliesProgress

/-- The unchanged reply progress proof also identifies the actual matching
handler edge, which is needed to read its atomic refusal duty. -/
theorem workReplyAnswerEdge (r : Runner Original) (boot : Boots r) (service : DispatchService r)
    (limits : Limits) (configured : ∀ n, (r.state n).native.limits = some limits)
    (n id : Nat) (duty : DispatchDuty) (sent : (fleet (r.state n)).workRequests id = some duty)
    (pending : (fleet (r.state n)).workReplies id = none) :
    ∃ m ≥ n, Seen r m (.base (.work (.answer id))) ∧ (fleet (r.state m)).workRequests id = some duty ∧
      (fleet (r.state m)).workReplies id = none ∧ ∃ reply,
      (fleet (r.state (m+1))).workReplies id = some reply ∧
      WorkReplyValid (world (r.state m)) (world (r.state (m+1))) duty reply :=
  R9.fairPendingWorkReply r service n id duty sent pending
    (recurringWorkReply r boot service limits configured n id duty sent)

#print axioms workReplyAnswerEdge

end Engine.V7.Contracts.Proofs.Outbox

import Engine.Proofs.R12b.ReportWorker
import Engine.Proofs.R12b.RetrySettlement

namespace Engine.V7.Proofs.R12b.ReportTrace

open Engine.V6 Contracts FairContinuation

private abbrev rules (faulty : Bool) : Rules := if faulty then orphanReportRules else Original

private theorem shutdown (merge : OpaqueMerge.State) (faulty : Bool) :
    RetryTrace.Shutdown (rules faulty) (recordedReport merge faulty) := by
  constructor
  · cases faulty <;> constructor <;> first
    | rfl
    | exact (fun h => by cases h)
    | exact ⟨(by intro h; cases h), rfl, rfl, rfl, rfl⟩
  · cases faulty <;> exact List.mem_cons_self ..
  · cases faulty <;> rfl
  · cases faulty <;> rfl
  · cases faulty <;> intro h <;> cases h
  · cases faulty <;> intro h <;> cases h
  · intro n before notApply
    cases faulty <;> rcases n with _ | _ | _ | _ | _ | later <;>
      first | exact (show True from trivial) | omega
  · cases faulty <;> exact Or.inr (Or.inr ⟨_, rfl, rfl⟩)

/-- The report fork does not settle by dropping a live worker or its slot.
Both finite histories consume an actual stop and its corresponding receipts. -/
noncomputable def configuredReportShutdown (merge : OpaqueMerge.State) (faulty : Bool) : Prefix (rules faulty) 39 :=
  appendPrefix (configuredReportPrefix merge faulty) (RetryTrace.suffix (shutdown merge faulty))
    (configuredReportPrefixEnds merge faulty).symm (by cases faulty <;> rfl)

theorem configuredReportShutdownEnds (merge : OpaqueMerge.State) (faulty : Bool) :
    (configuredReportShutdown merge faulty).state 39 = RootShutdown.released (recordedReport merge faulty) :=
  (appendPrefixEnd (configuredReportPrefix merge faulty) (RetryTrace.suffix (shutdown merge faulty)) _ _).1.trans
    (RetryTrace.suffixEnds (shutdown merge faulty))

private noncomputable def final (merge : OpaqueMerge.State) (faulty : Bool) : RuleRunner.State :=
  RootShutdown.released (recordedReport merge faulty)

private noncomputable def finalMail (merge : OpaqueMerge.State) (faulty : Bool) : RuleRunner.SenderState :=
  (configuredReportShutdown merge faulty).sender 39

private theorem onlyAt {α : Type} {id stored : Nat} {expected actual : α}
    (found : put (fun _ => (none : Option α)) stored (some expected) id = some actual) : id = stored := by
  by_cases same : id = stored
  · exact same
  · simp [put, same] at found

private theorem noCandidate (merge : OpaqueMerge.State) (faulty : Bool) (i : IssueId) (row : Issue)
    (route : Admission.Route) : ¬ (fleet (final merge faulty)).admission.candidate i row route := by
  intro candidate
  have atRoot : i = 0 := by cases faulty <;> exact onlyAt candidate.1.2.2
  subst i
  have parked : (world (final merge faulty)).dispatch.issues 0 = some RootShutdown.parked :=
    RootShutdown.stoppedRow (recordedReport merge faulty)
  have same := Option.some.inj (candidate.1.1.symm.trans parked)
  subst row
  have obsolete := candidate.1.2.2
  cases faulty <;> cases obsolete

private theorem ended (merge : OpaqueMerge.State) (faulty : Bool) (id : SessionId) (attempt : Attempt)
    (found : (world (final merge faulty)).daemon.attempts id = some attempt) : attempt.phase = .ended := by
  by_cases architect : id = 3
  · subst id
    have observed : some (⟨RootShutdown.key, .architect, .ended⟩ : Attempt) = some attempt := by
      cases faulty <;> exact found
    rw [← Option.some.inj observed]
  · by_cases worker : id = 9
    · subst id
      have observed : some (⟨RootShutdown.key, .worker, .ended⟩ : Attempt) = some attempt := by
        cases faulty <;> exact found
      rw [← Option.some.inj observed]
    · cases faulty <;>
        change (put (put (put (put (fun _ : SessionId => none) 3
          (some (⟨RootShutdown.key, .architect, .pending⟩ : Attempt))) 3
          (some (⟨RootShutdown.key, .architect, .running⟩ : Attempt))) 9
          (some (⟨RootShutdown.key, .worker, .pending⟩ : Attempt))) 9
          (some (⟨RootShutdown.key, .worker, .running⟩ : Attempt)) id).map _ = some attempt at found
      all_goals simp [put, architect, worker] at found

private theorem completedMail (merge : OpaqueMerge.State) (faulty : Bool) (req : RuleRunner.RequestRef)
    (nonWork : ∀ id, req ≠ .work id) (durable : RuleRunner.DurableReply (final merge faulty) req ≠ none) :
    (finalMail merge faulty).reply req ≠ none := by
  cases req with
  | work id => exact (nonWork id rfl).elim
  | parent key => cases faulty <;> exact (durable rfl).elim
  | grant id =>
    by_cases same : id = 3
    · subst id; cases faulty <;> intro absent <;> cases absent
    · have missing : RuleRunner.DurableReply (final merge faulty) (.grant id) = none := by
        cases faulty <;> change (put (fun _ : Nat => (none : Option Admission.Reply)) 3
          (some (.committed ⟨0, 2⟩)) id).map RuleRunner.ReplyPayload.grant = none
        all_goals simp [put, same]
      exact (durable missing).elim
  | terminal id =>
    by_cases same : id = 4
    · subst id; cases faulty <;> intro absent <;> cases absent
    · have missing : RuleRunner.DurableReply (final merge faulty) (.terminal id) = none := by
        cases faulty <;> change (put (fun _ : Nat => (none : Option TerminalReply)) 4
          (some .committed) id).map RuleRunner.ReplyPayload.terminal = none
        all_goals simp [put, same]
      exact (durable missing).elim

private theorem cutQuiet (merge : OpaqueMerge.State) (faulty : Bool) :
    Settled.CutQuiet (final merge faulty) (finalMail merge faulty) := by
  let s := final merge faulty
  have ledger (issue : IssueId) :
      (∃ mode, (s.native.drain.ledger s.fleet issue).phase = .active mode) ∧
      (s.native.drain.ledger s.fleet issue).process = .running := by
    have untracked : s.native.drain.control issue = none := by cases faulty <;> rfl
    unfold NativeDrain.State.ledger
    rw [untracked]
    cases (NativeDrain.world s.fleet).dispatch.issues issue <;> exact ⟨⟨_, rfl⟩, rfl⟩
  refine {
    unattached := ?_, ungapped := ?_, unbuffered := ?_, unqueued := ?_,
    ready := ?_, noReleaseActor := ?_, ended := ended merge faulty,
    noCandidate := noCandidate merge faulty, noAdmitted := Settled.noAdmittedOfEmpty (by cases faulty <;> rfl),
    noAge := ?_, noRetry := ?_, noWake := (fun _ _ found => by cases faulty <;> cases found),
    askCommitted := ?_, reportClosed := ?_, decisionClosed := ?_, workAnswered := ?_,
    noParentPending := ?_, noParentOwed := ?_, noParentChoice := ?_, noParentDecision := ?_,
    noFailure := ?_, noWorkerDue := ?_, noSavedReady := ?_, noWorkerCancellation := ?_,
    outcomeRecorded := (fun _ _ found => by cases faulty <;> cases found),
    recordPublished := (fun _ _ found => by cases faulty <;> cases found),
    ledgerActive := fun i => (ledger i).1, ledgerRunning := fun i => (ledger i).2,
    grantAnswered := ?_, terminalAnswered := ?_, mailReceived := completedMail merge faulty,
    notOffered := Contracts.Proofs.R12a2.CloseMail.receivedClearsOffers
      (Contracts.Proofs.R12a2.CloseMail.receivedClearsOffers (fun _ => rfl)),
    notExpired := Contracts.Proofs.R12a2.CloseMail.receivedClearsExpirations
      (Contracts.Proofs.R12a2.CloseMail.receivedClearsExpirations (fun _ => rfl)) }
  all_goals try (cases faulty <;> first | rfl | exact ⟨0, rfl⟩ | exact (fun _ => rfl) | exact (fun _ _ => rfl))
  · intro id ask found
    have same : id = 2 := by cases faulty <;> exact onlyAt found
    subst id; cases faulty <;> intro absent <;> cases absent
  · intro id report found
    have same : id = 7 := by cases faulty <;> exact onlyAt found
    subst id; cases faulty <;> intro absent <;> cases absent
  · intro id decision found
    have same : id = 4 := by cases faulty <;> exact onlyAt found
    subst id; left; cases faulty <;> intro absent <;> cases absent
  · intro id req found
    by_cases report : id = 6
    · subst id; cases faulty <;> intro absent <;> cases absent
    · by_cases work : id = 5
      · subst id; cases faulty <;> intro absent <;> cases absent
      · cases faulty <;> change put (put (fun _ : Nat => (none : Option DispatchDuty)) 5
          (some RetryTrace.duty)) 6 (some (.deliver 7)) id = some req at found
        all_goals simp [put, report, work] at found
  · intro id res found
    have same : id = 3 := by cases faulty <;> exact onlyAt found
    subst id; cases faulty <;> intro absent <;> cases absent
  · intro id req found
    have same : id = 4 := by cases faulty <;> exact onlyAt found
    subst id; cases faulty <;> intro absent <;> cases absent

noncomputable def reportPolicy (merge : OpaqueMerge.State) (faulty : Bool) : Policy (rules faulty) Nat Unit := by
  cases faulty
  · exact Settled.policyWithRelease (cutQuiet merge false) .original
      (fun _ => Settled.emptyReleaseQuiet rfl _) (fun _ => RetryTrace.committedCursorOffersExcluded (id := 5) rfl)
  · exact Settled.policyWithRelease (cutQuiet merge true) .orphanReport
      (fun _ => Settled.emptyReleaseQuiet rfl _) (fun _ => RetryTrace.committedCursorOffersExcluded (id := 5) rfl)

private theorem shutdownAfterEnd (merge : OpaqueMerge.State) (faulty : Bool) :
    RetryTrace.Shutdown (rules faulty) (recordedAfterArchitectEnd merge faulty) := by
  constructor
  · cases faulty <;> constructor <;> first
    | rfl
    | exact (fun h => by cases h)
    | exact ⟨(by intro h; cases h), rfl, rfl, rfl, rfl⟩
  · cases faulty <;> exact List.mem_cons_self ..
  · cases faulty <;> rfl
  · cases faulty <;> rfl
  · cases faulty <;> intro h <;> cases h
  · cases faulty <;> intro h <;> cases h
  · intro n before notApply
    cases faulty <;> rcases n with _ | _ | _ | _ | _ | later <;>
      first | exact (show True from trivial) | omega
  · cases faulty <;> exact Or.inr (Or.inr ⟨_, rfl, rfl⟩)

/-- Both report-after-end arms subsequently consume a real issue stop and
settle the grant and stop replies. The architect end is not that stop. -/
noncomputable def configuredReportAfterEndShutdown (merge : OpaqueMerge.State) (faulty : Bool) :
    Prefix (rules faulty) 40 :=
  appendPrefix (reportAfterEndPrefix merge faulty) (RetryTrace.suffix (shutdownAfterEnd merge faulty))
    (reportAfterEndPrefixEnds merge faulty).symm (by cases faulty <;> rfl)

theorem configuredReportAfterEndShutdownEnds (merge : OpaqueMerge.State) (faulty : Bool) :
    (configuredReportAfterEndShutdown merge faulty).state 40 =
      RootShutdown.released (recordedAfterArchitectEnd merge faulty) :=
  (appendPrefixEnd (reportAfterEndPrefix merge faulty) (RetryTrace.suffix (shutdownAfterEnd merge faulty)) _ _).1.trans
    (RetryTrace.suffixEnds (shutdownAfterEnd merge faulty))

noncomputable def afterEndFinal (merge : OpaqueMerge.State) (faulty : Bool) : RuleRunner.State :=
  RootShutdown.released (recordedAfterArchitectEnd merge faulty)

private theorem afterEndAttempts (merge : OpaqueMerge.State) (faulty : Bool) :
    (world (afterEndFinal merge faulty)).daemon.attempts = (world (final merge faulty)).daemon.attempts := by
  funext id
  by_cases architect : id = 3
  · subst id; cases faulty <;> rfl
  · cases faulty <;>
      change (put (world (afterReboot merge)).daemon.attempts
        3 (some (⟨RootShutdown.key, .architect, .ended⟩ : Attempt)) id).map _ =
          ((world (afterReboot merge)).daemon.attempts id).map _
    all_goals rw [put, ite_eq_right architect]

private theorem afterEndMail (merge : OpaqueMerge.State) (faulty : Bool) :
    (configuredReportAfterEndShutdown merge faulty).sender 40 = finalMail merge faulty := by
  cases faulty <;> rfl

private theorem afterEndCompletedMail (merge : OpaqueMerge.State) (faulty : Bool) (req : RuleRunner.RequestRef)
    (nonWork : ∀ id, req ≠ .work id) (durable : RuleRunner.DurableReply (afterEndFinal merge faulty) req ≠ none) :
    (finalMail merge faulty).reply req ≠ none := by
  cases req with
  | work id => exact (nonWork id rfl).elim
  | parent key => cases faulty <;> exact (durable rfl).elim
  | grant id =>
    by_cases same : id = 3
    · subst id; cases faulty <;> intro absent <;> cases absent
    · have missing : RuleRunner.DurableReply (afterEndFinal merge faulty) (.grant id) = none := by
        cases faulty <;> change (put (fun _ : Nat => (none : Option Admission.Reply)) 3
          (some (.committed ⟨0, 2⟩)) id).map RuleRunner.ReplyPayload.grant = none
        all_goals simp [put, same]
      exact (durable missing).elim
  | terminal id =>
    by_cases same : id = 4
    · subst id; cases faulty <;> intro absent <;> cases absent
    · have missing : RuleRunner.DurableReply (afterEndFinal merge faulty) (.terminal id) = none := by
        cases faulty <;> change (put (fun _ : Nat => (none : Option TerminalReply)) 4
          (some .committed) id).map RuleRunner.ReplyPayload.terminal = none
        all_goals simp [put, same]
      exact (durable missing).elim

private theorem afterEndLedger (merge : OpaqueMerge.State) (faulty : Bool) (i : IssueId) :
    let s := afterEndFinal merge faulty
    (∃ mode, (s.native.drain.ledger s.fleet i).phase = .active mode) ∧
    (s.native.drain.ledger s.fleet i).process = .running := by
  let s := afterEndFinal merge faulty
  change (∃ mode, (s.native.drain.ledger s.fleet i).phase = .active mode) ∧
    (s.native.drain.ledger s.fleet i).process = .running
  have untracked : s.native.drain.control i = none := by cases faulty <;> rfl
  unfold NativeDrain.State.ledger
  rw [untracked]
  cases (NativeDrain.world s.fleet).dispatch.issues i <;> exact ⟨⟨_, rfl⟩, rfl⟩

set_option maxHeartbeats 3000000 in
private theorem afterEndCutQuiet (merge : OpaqueMerge.State) (faulty : Bool) :
    Settled.CutQuiet (afterEndFinal merge faulty) ((configuredReportAfterEndShutdown merge faulty).sender 40) := by
  let s := afterEndFinal merge faulty
  have observed := cutQuiet merge faulty
  refine {
    unattached := ?_, ungapped := ?_, unbuffered := ?_, unqueued := ?_, ready := ?_, noReleaseActor := ?_,
    ended := fun id a found => observed.ended id a ((congrFun (afterEndAttempts merge faulty) id).symm.trans found)
    noCandidate := ?_, noAdmitted := Settled.noAdmittedOfEmpty (by cases faulty <;> rfl),
    noAge := ?_, noRetry := ?_, noWake := (fun _ _ found => by cases faulty <;> cases found),
    askCommitted := ?_, reportClosed := ?_, decisionClosed := ?_, workAnswered := ?_,
    noParentPending := ?_, noParentOwed := ?_, noParentChoice := ?_, noParentDecision := ?_,
    noFailure := ?_, noWorkerDue := ?_, noSavedReady := ?_, noWorkerCancellation := ?_,
    outcomeRecorded := (fun _ _ found => by cases faulty <;> cases found),
    recordPublished := (fun _ _ found => by cases faulty <;> cases found),
    ledgerActive := fun i => (afterEndLedger merge faulty i).1,
    ledgerRunning := fun i => (afterEndLedger merge faulty i).2,
    grantAnswered := ?_, terminalAnswered := ?_, mailReceived := ?_,
    notOffered := by rw [afterEndMail]; exact observed.notOffered,
    notExpired := by rw [afterEndMail]; exact observed.notExpired }
  all_goals try (cases faulty <;> first | rfl | exact ⟨0, rfl⟩ | exact (fun _ => rfl) | exact (fun _ _ => rfl))
  · intro i row route candidate
    have atRoot : i = 0 := by cases faulty <;> exact onlyAt candidate.1.2.2
    subst i
    have parked : (world s).dispatch.issues 0 = some RootShutdown.parked :=
      RootShutdown.stoppedRow (recordedAfterArchitectEnd merge faulty)
    have same := Option.some.inj (candidate.1.1.symm.trans parked)
    subst row
    have obsolete := candidate.1.2.2
    cases faulty <;> cases obsolete
  · intro id ask found
    have same : id = 2 := by cases faulty <;> exact onlyAt found
    subst id; cases faulty <;> intro absent <;> cases absent
  · intro id report found
    have same : id = 7 := by cases faulty <;> exact onlyAt found
    subst id; cases faulty <;> intro absent <;> cases absent
  · intro id decision found
    have same : id = 4 := by cases faulty <;> exact onlyAt found
    subst id; left; cases faulty <;> intro absent <;> cases absent
  · intro id req found
    by_cases report : id = 6
    · subst id; cases faulty <;> intro absent <;> cases absent
    · by_cases work : id = 5
      · subst id; cases faulty <;> intro absent <;> cases absent
      · cases faulty <;> change put (put (fun _ : Nat => (none : Option DispatchDuty)) 5
          (some RetryTrace.duty)) 6 (some (.deliver 7)) id = some req at found
        all_goals simp [put, report, work] at found
  · intro id res found
    have same : id = 3 := by cases faulty <;> exact onlyAt found
    subst id; cases faulty <;> intro absent <;> cases absent
  · intro id req found
    have same : id = 4 := by cases faulty <;> exact onlyAt found
    subst id; cases faulty <;> intro absent <;> cases absent
  · rw [afterEndMail]
    exact afterEndCompletedMail merge faulty

noncomputable def reportAfterEndPolicy (merge : OpaqueMerge.State) (faulty : Bool) : Policy (rules faulty) Nat Unit := by
  cases faulty
  · exact Settled.policyWithRelease (afterEndCutQuiet merge false) .original
      (fun _ => Settled.emptyReleaseQuiet rfl _) (fun _ => RetryTrace.committedCursorOffersExcluded (id := 5) rfl)
  · exact Settled.policyWithRelease (afterEndCutQuiet merge true) .orphanReport
      (fun _ => Settled.emptyReleaseQuiet rfl _) (fun _ => RetryTrace.committedCursorOffersExcluded (id := 5) rfl)

#print axioms afterEndFinal
#print axioms afterEndAttempts
#print axioms afterEndCutQuiet
#print axioms reportAfterEndPolicy

#print axioms configuredReportAfterEndShutdown
#print axioms configuredReportAfterEndShutdownEnds

#print axioms cutQuiet
#print axioms reportPolicy

#print axioms configuredReportShutdown
#print axioms configuredReportShutdownEnds

end Engine.V7.Proofs.R12b.ReportTrace

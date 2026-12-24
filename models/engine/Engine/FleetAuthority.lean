import Engine.FleetNoStranding

namespace Engine.V7.TimedFleet

open Engine.V6

inductive FleetFact where
  | core (fact : Fact)
  | eligibility | occupied | grantRequests | grantReplies
  | workRequests | workReplies | finalRequests | finalReplies | refusalActs
  | release | parentPending | parentOwed | parentRefused | parentDecisions | parentChoices | cancelledParentChoices
  | parentEffects | fencedParentChoices
  | retry | workerRetries | failures | failureRecords | capacity
  | time | limits | starts | startOutbox | startResults | releaseActor | deliveries | releasePolicy
  | refusalDuties | refusalDecisions

def FleetFact.owner : FleetFact → Part
  | .core f => f.owner
  | .eligibility | .grantReplies | .workReplies | .finalReplies | .refusalActs
  | .parentOwed | .parentRefused | .parentDecisions | .cancelledParentChoices | .parentEffects | .fencedParentChoices
  | .refusalDuties | .failureRecords => .dispatch
  | .finalRequests | .parentChoices | .refusalDecisions => .agent
  | _ => .daemon

def FleetFact.Value : FleetFact → Type
  | .core f => f.Value
  | .eligibility => Table IssueId Admission.Eligibility
  | .occupied => List Admission.Reservation
  | .grantRequests => Table Nat Admission.Reservation
  | .grantReplies => Table Nat Admission.Reply
  | .workRequests => Table Nat DispatchDuty
  | .workReplies => Table Nat WorkReply
  | .finalRequests => Table Nat TerminalRequest
  | .finalReplies => Table Nat TerminalReply
  | .refusalActs => Table Nat IssueId
  | .release => Fleet.Release
  | .parentPending | .parentOwed => Table ParentDutyKey ParentDuty
  | .parentRefused => Table ParentDutyKey Unit
  | .parentDecisions => Table ParentDutyKey ParentDecision
  | .retry => Table EscalationKey Retry
  | .workerRetries => Table (IssueId × V3.RequestKey) Retry
  | .failures => Table SessionId FailureCause
  | .failureRecords => Table SessionId FailureRecord
  | .capacity | .time => Nat
  | .limits => Nat × Nat × Nat
  | .starts => Table SessionId StartClock
  | .startOutbox => Table SessionId Unit
  | .startResults => Table SessionId StartResult
  | .releaseActor => Option ReleaseActor
  | .deliveries => Table (ParentDutyKey × SessionId) Unit
  | .refusalDuties => Table RefusalAddress RefusalDuty
  | .refusalDecisions => Table RefusalAddress RecordedRefusal
  | .releasePolicy => Bool
  | .parentChoices | .fencedParentChoices => Table ParentDutyKey ParentChoice
  | .cancelledParentChoices => Table ParentDutyKey ParentCancellation
  | .parentEffects => Table ParentDutyKey ParentDecision

def State.read (s : State) : (f : FleetFact) → f.Value
  | .core f => s.fleet.engine.world.read f
  | .eligibility => s.fleet.eligibility
  | .occupied => s.fleet.occupied
  | .grantRequests => s.fleet.grants
  | .grantReplies => s.fleet.grantReplies
  | .workRequests => s.fleet.workRequests
  | .workReplies => s.fleet.workReplies
  | .finalRequests => s.fleet.finalRequests
  | .finalReplies => s.fleet.finalReplies
  | .refusalActs => s.fleet.refusalActs
  | .release => s.fleet.release
  | .parentPending => s.fleet.engine.pending
  | .parentOwed => s.fleet.engine.owed
  | .parentRefused => s.fleet.engine.refused
  | .parentDecisions => s.fleet.engine.decisions
  | .retry => s.fleet.engine.retries
  | .workerRetries => s.fleet.engine.workerRetries
  | .failures => s.fleet.engine.failures
  | .failureRecords => s.fleet.engine.failureRecords
  | .capacity => s.fleet.engine.capacity
  | .time => s.now
  | .limits => (s.startLimit, s.backoffCap, s.workerBudget)
  | .starts => s.starts
  | .startOutbox => s.sent
  | .startResults => s.results
  | .releaseActor => s.releaseActor
  | .deliveries => s.deliveries
  | .refusalDuties => s.refusalDuties
  | .refusalDecisions => s.refusalDecisions
  | .releasePolicy => s.drainReleaseStarts
  | .parentChoices => s.fleet.engine.parentChoices
  | .cancelledParentChoices => s.fleet.engine.cancelledChoices
  | .parentEffects => s.fleet.engine.parentEffects
  | .fencedParentChoices => s.fleet.engine.fencedChoices

private theorem baseRefusalDutyFrame {s : State} {p : Part} {e : Fleet.Action} {next : Fleet.State}
    (move : Fleet.Step s.fleet p e next) (other : p ≠ .dispatch) :
    (s.afterBase e next).refusalDuties = s.refusalDuties := by
  have handler {s t : TerminalState} {p : Part} {id : Nat}
      (step : TerminalStep s p (.answer id) t) : p = .dispatch := by
    cases step <;> rfl
  cases move
  case terminal =>
    rename_i e _ _ _
    cases e <;> try rfl
    exact (other (handler ‹TerminalStep _ _ _ _›)).elim
  case work =>
    rename_i e _ _ _
    cases e <;> try rfl
    all_goals cases ‹WorkStep _ _ _ _› <;> exact (other rfl).elim
  all_goals rfl

private theorem afterBaseRead {s : State} {e : Fleet.Action} {next : Fleet.State}
    (f : FleetFact) (notRefusal : match f with | .refusalDuties => False | _ => True) :
    (s.afterBase e next).read f = ({ s with fleet := next } : State).read f := by
  unfold State.afterBase
  split <;> cases f <;> first | rfl | contradiction

private theorem admissionFrame {s t : Fleet.State} {p : Part} {e : Admission.Action}
    (move : Admission.Step s.admission p e t.admission) :
    ∀ f : Fact, p ≠ f.owner → t.engine.world.read f = s.engine.world.read f :=
  (Admission.admissionPreservesOtherOwners move).1

private theorem coreInFleetFrame {s t : Fleet.State} {p : Part} {e : Fleet.Action}
    (move : Fleet.Step s p e t) (f : Fact) (other : p ≠ f.owner) :
    t.engine.world.read f = s.engine.world.read f :=
  admissionFrame (Fleet.stepProjectsAdmission move) f other

private theorem fleetFrame {s : State} {t : Fleet.State} {p : Part} {e : Fleet.Action}
    (move : Fleet.Step s.fleet p e t) (f : FleetFact) (other : p ≠ f.owner) :
    ({ s with fleet := t } : State).read f = s.read f := by
  cases f
  case core fact => exact coreInFleetFrame move fact other
  all_goals
    cases move
    all_goals try solve | rfl | exact (other rfl).elim
    all_goals
      first
      | (cases ‹V7.Step _ _ _ _› <;> first | rfl | exact (other rfl).elim)
      | (cases ‹Admission.Step _ _ _ _› <;> first | rfl | exact (other rfl).elim | contradiction)
      | (cases ‹WorkStep _ _ _ _› <;> first | rfl | exact (other rfl).elim | contradiction)
      | (cases ‹TerminalStep _ _ _ _› <;> first | rfl | exact (other rfl).elim | contradiction)

theorem writesOnlyOwnedFacts {s t : State} {p : Part} {e : Event} (step : Step s p e t)
    (f : FleetFact) (other : p ≠ f.owner) : t.read f = s.read f := by
  have projection := projectsFleet step
  cases step
  case base =>
    cases f
    case refusalDuties => exact baseRefusalDutyFrame ‹Fleet.Step _ _ _ _› other
    all_goals exact (afterBaseRead _ trivial).trans (fleetFrame ‹Fleet.Step _ _ _ _› _ other)
  all_goals
    cases f <;> first
    | rfl
    | exact (other rfl).elim
    | exact fleetFrame projection _ other

theorem runWritesOnlyOwnedFacts (run : Run) (n : Nat) (fact : FleetFact)
    (other : run.owner n ≠ fact.owner) :
    (run.state (n + 1)).read fact = (run.state n).read fact :=
  writesOnlyOwnedFacts (run.valid n) fact other

theorem reportCommitUsesCurrentEvidence {s t : World} {p : Part} {id : Nat}
    (step : Move s p (.reportRecorded id) t) :
    ∃ report issue, s.agents.reports id = some report ∧
      s.dispatch.issues report.key.issue = some issue ∧ report.key = issue.key report.key.issue ∧
      s.reportMayCommit id report issue ∧ t.dispatch.recordedReports id = some report := by
  cases step
  exact ⟨_, _, by assumption, by assumption, by assumption, by assumption, by simp [put]⟩

theorem workCommitUsesAuthoredDecision {s t : World} {p : Part} {id : Nat} {decision : AuthoredDecision}
    (step : Move s p (.workCommitted id decision) t) :
    ∃ issue owed, s.agents.decisions id = some decision ∧
      s.dispatch.obligations id = some owed ∧ owed.key = decision.key ∧
      s.dispatch.issues decision.key.issue = some issue ∧ s.workDecisionMayApply id decision issue ∧
      t.dispatch.decided id = some decision.work := by
  cases step
  expose_names
  have same : owed.key = decision.key := by assumption
  exact ⟨_, _, by assumption, by assumption, same, by simpa only [← same] using current,
    by assumption, by simp [put]⟩

theorem closeCommitChecksCustodyAndEpoch {s t : World} {key : EscalationKey} {actor mode authority : Nat}
    (commit : TerminalCommit (.close key actor mode authority) s t) :
    ∃ issue, s.dispatch.issues key.issue = some issue ∧ key = issue.key key.issue ∧
      actor = issue.custody.architect ∧ issue.stepless = true ∧
      mode = issue.modeEpoch ∧ s.currentArchitect key authority := by
  cases commit
  exact ⟨_, by assumption, by assumption, by assumption, by assumption, by assumption, by assumption⟩

theorem modeFenceChangesOnlyModeAndEpoch {s t : World} {p : Part} {i : IssueId}
    (move : Move s p (.modeFenced i) t) :
    ∃ x stepless, s.dispatch.issues i = some x ∧
      t.dispatch.issues i = some { x with modeEpoch := x.modeEpoch + 1, stepless } := by
  cases move
  rename_i x stepless found
  exact ⟨x, stepless, found, by simp [put]⟩

end Engine.V7.TimedFleet

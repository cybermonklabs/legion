import Engine.Contracts

namespace Engine.V7.Contracts.Proofs.Outbox

open Engine.V6 TimedFleet

inductive CapturedWorkAuthor (w : World) : DispatchDuty → IssueId → NativeDrain.Addr → Prop where
  | report (id : Nat) (report : AuthoredReport) (row : Issue)
      (signed : w.agents.reports id = some report)
      (current : w.dispatch.issues report.key.issue = some row)
      (stamp : report.modeEpoch = row.modeEpoch)
      (unread : w.dispatch.recordedReports id = none) :
      CapturedWorkAuthor w (.deliver id) report.key.issue (.reportAcceptance, id)
  | decision (id : Nat) (decision : AuthoredDecision) (row : Issue)
      (signed : w.agents.decisions id = some decision)
      (current : w.dispatch.issues decision.key.issue = some row)
      (stamp : decision.modeEpoch = row.modeEpoch)
      (unread : w.dispatch.decided id = none) :
      CapturedWorkAuthor w (.commit id decision) decision.key.issue (.workDecision, id)

private abbrev workAfter (f : TimedFleet.State) (id : Nat) (w : WorkState) :=
  f.afterBase (.work (.answer id)) (f.fleet.applyWork w)

private theorem unchangedWorkCannotCapture (f : TimedFleet.State) (id issue : Nat) (addr : NativeDrain.Addr)
    (next : WorkState)
    (reports : next.engine.world.dispatch.recordedReports = (NativeDrain.world f).dispatch.recordedReports)
    (decisions : next.engine.world.dispatch.decided = (NativeDrain.world f).dispatch.decided) :
    NativeDrain.captureCommit f (workAfter f id next) (.base (.work (.answer id))) issue addr = false := by
  obtain ⟨kind, key⟩ := addr
  have reportsFrame : (NativeDrain.world (workAfter f id next)).dispatch.recordedReports =
      (NativeDrain.world f).dispatch.recordedReports := by
    unfold NativeDrain.world
    rw [TimedFleet.afterBaseFleet]
    exact reports
  have decisionsFrame : (NativeDrain.world (workAfter f id next)).dispatch.decided =
      (NativeDrain.world f).dispatch.decided := by
    unfold NativeDrain.world
    rw [TimedFleet.afterBaseFleet]
    exact decisions
  cases kind <;> try rfl
  case reportAcceptance =>
    cases row : (NativeDrain.world f).dispatch.recordedReports key <;>
      simp [NativeDrain.captureCommit, reportsFrame, row]
  case workDecision =>
    simp only [NativeDrain.captureCommit, decisionsFrame]
    cases sent : f.fleet.workRequests id <;> try rfl
    case some duty =>
      cases duty <;> try rfl
      case commit =>
        cases result : (NativeDrain.world f).dispatch.decided key <;> simp_all

/-- A native consumer receipt is indexed by the authored report or work
obligation, not by the transport request id. A replay and refusal do not
consume an authored stamp. -/
theorem workCaptureHasAuthor {f : TimedFleet.State} {id issue : Nat} {addr : NativeDrain.Addr}
    {requested : DispatchDuty} {next : WorkState} (sent : f.fleet.workRequests id = some requested)
    (edge : WorkStep f.fleet.work .dispatch (.answer id) next)
    (observed : NativeDrain.captureCommit f (workAfter f id next) (.base (.work (.answer id))) issue addr = true) :
    CapturedWorkAuthor (NativeDrain.world f) requested issue addr := by
  cases edge
  case replay =>
    rw [unchangedWorkCannotCapture _ _ _ _ _ rfl rfl] at observed
    cases observed
  case refuse =>
    rw [unchangedWorkCannotCapture _ _ _ _ _ rfl rfl] at observed
    cases observed
  case execute =>
    expose_names
    have equal : duty = requested := Option.some.inj (sent_1.symm.trans sent)
    subst requested
    obtain ⟨kind, addressId⟩ := addr
    cases duty
    case deliver reportId =>
      cases commit
      expose_names
      cases kind <;> try (solve | simp [NativeDrain.captureCommit, sent] at observed)
      case reportAcceptance =>
        have exactId : addressId = reportId := by
          apply Classical.byContradiction
          intro different
          have reversed : reportId ≠ addressId := Ne.symm different
          simp [NativeDrain.captureCommit, sent, reversed] at observed
        subst addressId
        change f.fleet.engine.world.dispatch.recordedReports reportId = none at fresh
        have belongs : r.key.issue = issue := by
          simpa [NativeDrain.captureCommit, sent, NativeDrain.world, TimedFleet.afterBaseFleet,
            Fleet.State.applyWork, fresh, put] using observed
        subst issue
        exact .report _ _ _ authored found allowed.2.1 fresh
    case commit obligation author =>
      cases commit
      expose_names
      cases kind <;> try (solve | simp [NativeDrain.captureCommit, sent] at observed)
      case workDecision =>
        simp only [NativeDrain.captureCommit, sent, decide_eq_true_eq] at observed
        obtain ⟨rfl, scope, signed, waiting, _⟩ := observed
        subst issue
        rw [answers] at current
        exact .decision _ _ _ signed current authority.2.2.2.1 waiting

#print axioms workCaptureHasAuthor

end Engine.V7.Contracts.Proofs.Outbox

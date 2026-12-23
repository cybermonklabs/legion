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
      CapturedWorkAuthor w (.commit decision.key.issue decision.request) decision.key.issue (.workDecision, id)

private abbrev workAfter (f : TimedFleet.State) (id : Nat) (w : WorkState) :=
  f.afterBase (.work (.answer id)) (f.fleet.applyWork w)

private theorem unchangedWorkCannotCapture (f : TimedFleet.State) (id issue : Nat) (addr : NativeDrain.Addr)
    (next : WorkState) (same : next.engine.world = NativeDrain.world f) :
    NativeDrain.captureCommit f (workAfter f id next) (.base (.work (.answer id))) issue addr = false := by
  obtain ⟨kind, key⟩ := addr
  have worldFrame : NativeDrain.world (workAfter f id next) = NativeDrain.world f := by
    unfold NativeDrain.world
    rw [TimedFleet.afterBaseFleet]
    exact same
  cases kind <;> try rfl
  case reportAcceptance =>
    cases row : (NativeDrain.world f).dispatch.recordedReports key <;>
      simp [NativeDrain.captureCommit, worldFrame, row]
  case workDecision =>
    simp only [NativeDrain.captureCommit, worldFrame]
    cases sent : f.fleet.workRequests id <;> try rfl
    case some duty =>
      cases duty <;> try rfl
      case commit =>
        cases authored : (NativeDrain.world f).agents.decisions key <;> try rfl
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
  case replay => rw [unchangedWorkCannotCapture _ _ _ _ _ rfl] at observed; cases observed
  case refuse => rw [unchangedWorkCannotCapture _ _ _ _ _ rfl] at observed; cases observed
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
    case commit requestIssue requestKey =>
      cases commit
      expose_names
      cases kind <;> try (solve | simp [NativeDrain.captureCommit, sent] at observed)
      case workDecision =>
        change f.fleet.engine.world.agents.decisions id_1 = some d at decision
        change f.fleet.engine.world.dispatch.decided id_1 = none at uncommitted
        have exactId : addressId = id_1 := by
          apply Classical.byContradiction
          intro different
          cases prior : f.fleet.engine.world.agents.decisions addressId <;>
            simp [NativeDrain.captureCommit, sent, prior, NativeDrain.world,
              TimedFleet.afterBaseFleet, Fleet.State.applyWork, Fleet.State.work, put, different] at observed
          have impossible := observed.2.2.2.1.symm.trans observed.2.2.2.2
          cases impossible
        subst addressId
        have scope : owed.key.issue = issue := by
          have read := observed
          simp [NativeDrain.captureCommit, sent, NativeDrain.world, decision, uncommitted,
            TimedFleet.afterBaseFleet, Fleet.State.applyWork, Fleet.State.work, put] at read
          exact read.1
        subst issue
        rw [answers] at current ⊢
        exact .decision _ _ _ decision current authority.2.2.2.1 uncommitted

#print axioms workCaptureHasAuthor

end Engine.V7.Contracts.Proofs.Outbox

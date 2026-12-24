import Engine.FleetAuthority

namespace Engine.V7.TimedFleet.Audit

open Engine.V6
open Fleet.AdmissionFixture

inductive Variant where
  | original | refusesReadyClose | writesForeignRank | startsBeforeGrant | releasesSlotOnWait
  | replacesPersonWait | dropsWake | dropsDeadlineWake | dropsEventWake | releasesSlotOnRank
  | ignoresBlockerVerdict | oversubscribes | losesStopRelease
  | staleReleaseCompletion
  | staleParentChoice
  | skipsMovedParentReconciliation (old new : ParentDutyKey)
  | acceptsUndelivered | creditsOldCheck
  | startsUnrequestedWorker
  | stopsParentOnly
  | sendsIssueNoticeToController
  | skipsArchitectRecovery
  | dropsReportObligation | acceptsUnapprovedLateReport
  | redeliversWorkerFirstTurn
  | ignoresReadyPriority | delaysStopIntake
  | dropsDutyReceipt
  | acceptsSelfPass
  | releasesSlotOnRegisteredWait
  | skipsReleaseDrain
  | staleParentEffect
  | creditsRejectedDelivery | creditsOutsideDelivery | creditsOldDelivery | dropsFinalizationRecord
  | dropsRecoveredDecision (request : Nat)
  | splitsRecoveredDecision (request : Nat)
  | dropsRecoveredTerminalReceipt (request : Nat)
  deriving DecidableEq, Repr

inductive CloseEvidenceWith : Variant → CloseBasis → CloseBasis → Prop where
  | ignoresDelivery (basis : CloseBasis) (pr : Nat) (observed : DeliveryResult)
      (recorded : basis.deliveryResults pr = some observed) (notDelivered : observed ≠ .mergedIntoProtectedBase) :
      CloseEvidenceWith .acceptsUndelivered basis
        { basis with deliveryResults := put basis.deliveryResults pr (some .mergedIntoProtectedBase) }
  | creditsOldSubject (basis : CloseBasis) (old current : CheckSubject)
      (sameCheck : old.check = current.check) (differentSubject : old.subject ≠ current.subject)
      (recorded : basis.results old = some .holds) (absent : basis.results current = none) :
      CloseEvidenceWith .creditsOldCheck basis { basis with results := put basis.results current (some .holds) }

/-- Only the injected approval bit differs; it does not persist in the mutant. -/
def withLateApproval (s : State) (approvals : Table Nat AuthoredReport) : State :=
  { s with fleet := { s.fleet with engine := { s.fleet.engine with world := {
    s.fleet.engine.world with dispatch := { s.fleet.engine.world.dispatch with acceptedLate := approvals } } } } }

def restoreObligations (before after : State) : State :=
  { after with fleet := { after.fleet with engine := { after.fleet.engine with world := {
    after.fleet.engine.world with dispatch := { after.fleet.engine.world.dispatch with
      obligations := before.fleet.engine.world.dispatch.obligations } } } } }

def releaseRegisteredSlot (s : State) (reservation : Admission.Reservation) : State :=
  let w := s.fleet.engine.world
  { s with fleet := { s.fleet with
    occupied := s.fleet.occupied.filter (fun held => held != reservation)
    engine := { s.fleet.engine with world := { w with daemon := { w.daemon with
      slots := w.daemon.slots.filter (· != reservation.key.issue) } } } } }

theorem releasedRegisteredSlotNotAdmitted (s : State) (reservation : Admission.Reservation)
    (unique : ∀ other ∈ s.fleet.occupied, other.key.issue = reservation.key.issue →
      other = reservation) :
    ¬ (releaseRegisteredSlot s reservation).fleet.hasAdmittedSlot reservation.key := by
  rintro ⟨other, held, key, _⟩
  have kept := List.mem_filter.mp held
  have same := unique other kept.1 (congrArg EscalationKey.issue key)
  subst other
  simpa using kept.2

structure PendingRecoveryDecision (s : Fleet.State) (request obligation : Nat) (d : AuthoredDecision) : Prop where
  queued : s.workRequests request = some (.commit obligation d)
  unanswered : s.workReplies request = none
  owed : ∃ clock, s.engine.world.dispatch.obligations obligation = some clock ∧ clock.key = d.key
  authored : s.engine.world.agents.decisions obligation = some d
  undecided : s.engine.world.dispatch.decided obligation = none
  freshWork : s.engine.world.dispatch.work d.key.issue d.request = none

def omitWorkIntent (before after : State) (d : AuthoredDecision) : State :=
  let w := after.fleet.engine.world
  let old := before.fleet.engine.world.dispatch.work d.key.issue d.request
  let work := fun issue => if issue = d.key.issue then
    put (w.dispatch.work issue) d.request old else w.dispatch.work issue
  { after with fleet := { after.fleet with engine := { after.fleet.engine with
    world := { w with dispatch := { w.dispatch with work } } } } }

theorem omitWorkIntentExact (before after : State) (d : AuthoredDecision) :
    let result := omitWorkIntent before after d
    result.fleet.workReplies = after.fleet.workReplies ∧
    result.fleet.engine.world.dispatch.decided = after.fleet.engine.world.dispatch.decided ∧
    result.fleet.engine.world.dispatch.work d.key.issue d.request =
      before.fleet.engine.world.dispatch.work d.key.issue d.request ∧
    (∀ i request, i ≠ d.key.issue ∨ request ≠ d.request →
      result.fleet.engine.world.dispatch.work i request = after.fleet.engine.world.dispatch.work i request) := by
  refine ⟨rfl, rfl, by simp [omitWorkIntent, put], ?_⟩
  intro i request distinct
  by_cases same : i = d.key.issue
  · subst i
    simp [omitWorkIntent, put, distinct.resolve_left (fun h => h rfl)]
  · simp [omitWorkIntent, same]

#print axioms omitWorkIntentExact

/-- Leaving one old choice unresolved strands both halves of the same child
move. The selected fault takes the real reconciliation labels but writes
neither the old cancellation nor the new parent's outbox entry. -/
def MovedParentReconciliation (s : State) (old new : ParentDutyKey) : Prop :=
  old.child = new.child ∧ old.parent.issue ≠ new.parent.issue ∧
    ¬ old.current s.fleet.engine.world ∧ new.current s.fleet.engine.world ∧
    (s.fleet.engine.owed old).isSome ∧ s.fleet.engine.cancelledChoices old = none ∧
    s.fleet.engine.parentEffects old = none ∧
    ∃ next, Step s .daemon (.base (.engine (.enqueue new))) next

inductive MovedParentEvent (old new : ParentDutyKey) : Part → Event → Prop where
  | cancel : MovedParentEvent old new .dispatch (.base (.engine (.cancelParentChoice old)))
  | enqueue : MovedParentEvent old new .daemon (.base (.engine (.enqueue new)))

-- Original and mutant schedules use the same fleet states and events. Each
-- alternative below replaces one rule at the point of the real event.
inductive MoveWith (variant : Variant) : State → Part → Event → State → Prop where
  | native {s t p e} : Step s p e t → MoveWith variant s p e t
  | refusesReadyClose (s : State) (id : Nat) (req : TerminalRequest)
      (mutant : variant = .refusesReadyClose)
      (sent : s.fleet.finalRequests id = some req) (pending : s.fleet.finalReplies id = none)
      (ready : req.ready s.fleet.engine.world) :
      MoveWith variant s .dispatch (.base (.terminal (.answer id))) (s.afterBase (.terminal (.answer id))
        { s.fleet with
          finalReplies := put s.fleet.finalReplies id (some .refused)
          refusalActs := put s.fleet.refusalActs id (some req.key.issue) })
  | writesForeignRank (s : State) (i rank : Nat) (mutant : variant = .writesForeignRank)
      (proposed : s.fleet.engine.world.controller.proposedRank i = some rank) :
      MoveWith variant s .daemon (.base (.engine (.engine (.rankCommitted i)))) { s with fleet := {
        s.fleet with engine := { s.fleet.engine with world := { s.fleet.engine.world with dispatch := {
          s.fleet.engine.world.dispatch with rank := put s.fleet.engine.world.dispatch.rank i (some rank) } } } } }
  | startsBeforeGrant (s : State) (key : EscalationKey) (id : SessionId)
      (mutant : variant = .startsBeforeGrant) (occupied : s.grantInFlight key)
      (release : s.fleet.startsOpen) (slot : key.issue ∈ s.fleet.engine.world.daemon.slots)
      (retryDue : ((s.fleet.engine.retries key).getD {}).nextAt ≤ s.now)
      (unique : ¬ LiveOrReplacing s.fleet.engine.world key)
      (noWait : ¬ s.fleet.engine.world.openPersonWait key)
      (fresh : s.fleet.engine.world.daemon.attempts id = none)
      (ticket : s.starts id = none) (outbox : s.sent id = none) (result : s.results id = none) :
      MoveWith variant s .daemon (.start key id) { s with
        fleet := { s.fleet with engine := { s.fleet.engine with world := { s.fleet.engine.world with daemon := {
          s.fleet.engine.world.daemon with
          attempts := put s.fleet.engine.world.daemon.attempts id (some ⟨key, .architect, .pending⟩) } } } }
        starts := put s.starts id (some ⟨key, .architect, s.now + s.startLimit⟩) }
  | releasesSlotOnWait (s t : State) (i : IssueId) (mutant : variant = .releasesSlotOnWait)
      (actual : Step s .daemon (.base (.engine (.engine (.acceptPersonWait i)))) t) :
      MoveWith variant s .daemon (.base (.engine (.engine (.acceptPersonWait i)))) { t with
        fleet := { t.fleet with
          occupied := t.fleet.occupied.filter (fun r => r.key.issue != i)
          engine := { t.fleet.engine with world := { t.fleet.engine.world with daemon := {
            t.fleet.engine.world.daemon with slots := t.fleet.engine.world.daemon.slots.filter (· != i) } } } } }
  | releasesSlotOnRank (s t : State) (i : IssueId) (freed : Admission.Reservation)
      (mutant : variant = .releasesSlotOnRank)
      (actual : Step s .dispatch (.base (.engine (.engine (.rankCommitted i)))) t)
      (held : freed ∈ t.fleet.occupied) :
      MoveWith variant s .dispatch (.base (.engine (.engine (.rankCommitted i)))) (releaseRegisteredSlot t freed)
  | replacesPersonWait (s : State) (key : EscalationKey) (id : SessionId)
      (mutant : variant = .replacesPersonWait) (wait : s.fleet.engine.world.openPersonWait key)
      (current : s.current key) (held : s.fleet.hasAdmittedSlot key) (openRelease : s.fleet.startsOpen)
      (notLive : ¬ LiveOrReplacing s.fleet.engine.world key) (unused : s.fleet.engine.world.daemon.attempts id = none)
      (due : ((s.fleet.engine.retries key).getD {}).nextAt ≤ s.now)
      (fresh : s.starts id = none) (unanswered : s.results id = none) :
      MoveWith variant s .daemon (.start key id) { s with
        fleet := { s.fleet with engine := { s.fleet.engine with world := { s.fleet.engine.world with daemon := {
          s.fleet.engine.world.daemon with
          attempts := put s.fleet.engine.world.daemon.attempts id (some ⟨key, .architect, .pending⟩) } } } }
        starts := put s.starts id (some ⟨key, .architect, s.now + s.startLimit⟩) }
  | dropsWake (s t : State) (i : IssueId) (mutant : variant = .dropsWake)
      (actual : Step s .daemon (.base (.engine (.engine (.wakePersonWait i)))) t) :
      MoveWith variant s .daemon (.base (.engine (.engine (.wakePersonWait i)))) s
  | dropsDeadlineWake (s t : State) (i : IssueId) (mutant : variant = .dropsDeadlineWake)
      (actual : Step s .daemon (.base (.engine (.engine (.wakeDeclaredWait i)))) t) :
      MoveWith variant s .daemon (.base (.engine (.engine (.wakeDeclaredWait i)))) s
  | dropsEventWake (s t : State) (i : IssueId) (waitId kind : Nat) (mutant : variant = .dropsEventWake)
      (actual : Step s .daemon (.base (.engine (.engine (.waitEvent i waitId kind)))) t) :
      MoveWith variant s .daemon (.base (.engine (.engine (.waitEvent i waitId kind)))) s
  | staleVerdict (s : State) (i id : Nat) (x : Issue) (mutant : variant = .ignoresBlockerVerdict)
      (found : s.fleet.engine.world.dispatch.issues i = some x)
      (blocked : s.fleet.eligibility i = some ⟨x.row.basis, false⟩)
      (todo : x.row.status = .todo) (managed : x.row.managed = true)
      (unheld : ∀ r ∈ s.fleet.occupied, r.key.issue ≠ i)
      (free : s.fleet.occupied.length < s.fleet.engine.capacity) (fresh : s.fleet.grants id = none) :
      MoveWith variant s .daemon (.base (.admission (.reserve id))) { s with fleet := {
        s.fleet with
        occupied := ⟨id, x.key i, x.row.basis, .needsGrant⟩ :: s.fleet.occupied
        grants := put s.fleet.grants id (some ⟨id, x.key i, x.row.basis, .needsGrant⟩)
        engine := { s.fleet.engine with world := { s.fleet.engine.world with daemon := {
          s.fleet.engine.world.daemon with slots := i :: s.fleet.engine.world.daemon.slots } } } } }
  | oversubscribes (s : State) (i id : Nat) (x : Issue) (mutant : variant = .oversubscribes)
      (eligible : s.fleet.admission.candidate i x .needsGrant) (fresh : s.fleet.grants id = none)
      (rank : ∀ j y route, s.fleet.admission.candidate j y route → s.fleet.admission.precedesOrTies i .needsGrant j route) :
      MoveWith variant s .daemon (.base (.admission (.reserve id))) { s with fleet := {
        s.fleet with
        occupied := ⟨id, x.key i, x.row.basis, .needsGrant⟩ :: s.fleet.occupied
        grants := put s.fleet.grants id (some ⟨id, x.key i, x.row.basis, .needsGrant⟩)
        engine := { s.fleet.engine with world := { s.fleet.engine.world with daemon := {
          s.fleet.engine.world.daemon with slots := i :: s.fleet.engine.world.daemon.slots } } } } }
  | losesStopRelease (s t : State) (id : Nat) (mutant : variant = .losesStopRelease)
      (actual : Step s .daemon (.base (.admission (.release id))) t) :
      MoveWith variant s .daemon (.base (.admission (.release id))) s
  | releasesSlotOnRegisteredWait (s : State) (reservation : Admission.Reservation)
      (mutant : variant = .releasesSlotOnRegisteredWait)
      (registered : s.fleet.engine.world.openPersonWait reservation.key)
      (authored : ∃ id ask, s.fleet.engine.world.daemon.personWaits reservation.key.issue = some id ∧
        s.fleet.engine.world.agents.personWaitIntents reservation.key.issue = some id ∧
        s.fleet.engine.world.dispatch.personAsks id = some ask ∧
        s.fleet.engine.world.agents.personAskIntents id = some ask)
      (current : s.current reservation.key) (held : reservation ∈ s.fleet.occupied)
      (admitted : reservation.route = .alreadyWorking ∨
        ∃ grant, s.fleet.grantReplies reservation.id = some (.committed grant))
      (unique : ∀ other ∈ s.fleet.occupied, other.key.issue = reservation.key.issue → other = reservation) :
      MoveWith variant s .daemon (.base (.admission (.release reservation.id)))
        (releaseRegisteredSlot s reservation)
  | skipsReleaseDrain (s : State) (episode : Nat) (actor : ReleaseActor) (next : Fleet.State)
      (mutant : variant = .skipsReleaseDrain)
      (move : Fleet.Step s.fleet .daemon (.releaseBegan episode) next) :
      MoveWith variant s .daemon (.beginRelease episode) { s with fleet := next, releaseActor := some actor }
  | staleReleaseCompletion (s : State) (old current : Nat) (actor : ReleaseActor)
      (mutant : variant = .staleReleaseCompletion) (release : s.fleet.release = .active current)
      (recorded : s.releaseActor = some actor) (stale : old < current) :
      MoveWith variant s .daemon (.finishRelease old) { s with
        fleet := { s.fleet with release := .ready old }, releaseActor := none }

  | staleParentChoice (s : State) (key : ParentDutyKey) (choice : ParentChoice) (parent : Issue)
      (mutant : variant = .staleParentChoice)
      (sent : s.fleet.engine.parentChoices key = some choice)
      (found : s.fleet.engine.world.dispatch.issues key.parent.issue = some parent)
      (custody : choice.actor = parent.custody.architect) (mode : choice.mode = parent.modeEpoch)
      (session : s.fleet.engine.world.currentArchitect key.parent choice.authority)
      (fresh : s.fleet.engine.decisions key = none) (notCancelled : s.fleet.engine.cancelledChoices key = none) :
      MoveWith variant s .dispatch (.base (.engine (.commitParentChoice key))) { s with fleet := {
        s.fleet with engine := { s.fleet.engine with decisions := put s.fleet.engine.decisions key (some choice.choice) } } }
  | skipMovedParentReconciliation (s t : State) (old new : ParentDutyKey) (p : Part) (e : Event)
      (mutant : variant = .skipsMovedParentReconciliation old new)
      (stale : MovedParentReconciliation s old new) (picked : MovedParentEvent old new p e)
      (actual : Step s p e t) :
      MoveWith variant s p e s
  | staleParentEffect (s : State) (key : ParentDutyKey) (choice : ParentChoice) (parent child : Issue)
      (mutant : variant = .staleParentEffect)
      (sent : s.fleet.engine.parentChoices key = some choice)
      (decided : s.fleet.engine.decisions key = some choice.choice)
      (moved : ∃ newParent, s.fleet.engine.world.dispatch.parents key.child.issue = some newParent ∧
        newParent ≠ key.parent.issue)
      (foundParent : s.fleet.engine.world.dispatch.issues key.parent.issue = some parent)
      (foundChild : s.fleet.engine.world.dispatch.issues key.child.issue = some child)
      (parentEpoch : parent.key key.parent.issue = key.parent)
      (childEpoch : child.key key.child.issue = key.child)
      (active : parent.active)
      (custody : choice.actor = parent.custody.architect) (mode : choice.mode = parent.modeEpoch)
      (session : s.fleet.engine.world.currentArchitect key.parent choice.authority)
      (unapplied : s.fleet.engine.parentEffects key = none)
      (notCancelled : s.fleet.engine.cancelledChoices key = none) :
      MoveWith variant s .dispatch (.base (.engine (.commitParentEffect key choice.choice))) { s with fleet := {
        s.fleet with engine := { s.fleet.engine with
          world := match choice.choice with
            | .stopChild => s.fleet.engine.world.stopFamily key.child child (.managingArchitect choice.actor)
            | .letRetry => s.fleet.engine.world
          parentEffects := put s.fleet.engine.parentEffects key (some choice.choice) } } }
  | acceptsWrongCloseEvidence (s : State) (id actor mode : Nat) (key : EscalationKey) (session : SessionId)
      (row : Issue) (credited : CloseBasis)
      (sent : s.fleet.finalRequests id = some (.close key actor mode session))
      (pending : s.fleet.finalReplies id = none)
      (found : s.fleet.engine.world.dispatch.issues key.issue = some row) (epoch : key = row.key key.issue)
      (custody : actor = row.custody.architect) (active : row.active) (stepless : row.stepless = true)
      (currentMode : mode = row.modeEpoch) (currentArchitect : s.fleet.engine.world.currentArchitect key session)
      (changedEvidence : CloseEvidenceWith variant row.closeBasis credited)
      (acceptedBasis : credited.holds row.row.basis.revision) :
      MoveWith variant s .dispatch (.base (.terminal (.answer id))) { s with fleet := {
        s.fleet with
          finalReplies := put s.fleet.finalReplies id (some .committed)
          engine := { s.fleet.engine with world := { s.fleet.engine.world with dispatch := {
            s.fleet.engine.world.dispatch with
              issues := put s.fleet.engine.world.dispatch.issues key.issue (some { row with
                row := row.row.edit .done true
                closed := some key }) } } } } }
  | startsUnrequestedWorker (s : State) (key : EscalationKey) (id : SessionId) (issue : Issue)
      (mutant : variant = .startsUnrequestedWorker)
      (found : s.fleet.engine.world.dispatch.issues key.issue = some issue)
      (current : key = issue.key key.issue) (active : issue.active)
      (held : key.issue ∈ s.fleet.engine.world.daemon.slots) (slot : s.fleet.hasAdmittedSlot key)
      (release : s.fleet.startsOpen) (unused : s.fleet.engine.world.daemon.attempts id = none)
      (fresh : s.starts id = none) (unanswered : s.results id = none) :
      MoveWith variant s .daemon (.worker key id) { s with
        starts := put s.starts id (some ⟨key, .worker, s.now + s.startLimit⟩)
        fleet := { s.fleet with engine := { s.fleet.engine with world := { s.fleet.engine.world with
          daemon := { s.fleet.engine.world.daemon with
            attempts := put s.fleet.engine.world.daemon.attempts id (some ⟨key, .worker, .pending⟩) } } } } }
  | stopsParentOnly (s t : State) (id : Nat) (key : EscalationKey) (actor : StopActor) (mode session : Nat)
      (mutant : variant = .stopsParentOnly)
      (sent : s.fleet.finalRequests id = some (.stop key actor mode session)) (pending : s.fleet.finalReplies id = none)
      (actual : Step s .dispatch (.base (.terminal (.answer id))) t) (accepted : t.fleet.finalReplies id = some .committed) :
      MoveWith variant s .dispatch (.base (.terminal (.answer id))) { t with fleet := {
        t.fleet with engine := { t.fleet.engine with world := { t.fleet.engine.world with
          dispatch := { t.fleet.engine.world.dispatch with
            issues := put s.fleet.engine.world.dispatch.issues key.issue (t.fleet.engine.world.dispatch.issues key.issue) } } } } }
  | sendsIssueNoticeToController (s t : State) (key : ParentDutyKey)
      (mutant : variant = .sendsIssueNoticeToController)
      (actual : Step s .daemon (.base (.engine (.enqueue key))) t) :
      MoveWith variant s .daemon (.base (.engine (.enqueue key))) { s with fleet := {
        s.fleet with engine := { s.fleet.engine with world := { s.fleet.engine.world with
          daemon := { s.fleet.engine.world.daemon with exhausted := key.child :: s.fleet.engine.world.daemon.exhausted }
        } } } }

  | skipsArchitectRecovery (s t : State) (key : EscalationKey) (id : SessionId)
      (mutant : variant = .skipsArchitectRecovery)
      (actual : Step s .daemon (.start key id) t) :
      MoveWith variant s .daemon (.start key id) s

  | dropsReportObligation (s t : State) (id reportId : Nat) (report : AuthoredReport)
      (mutant : variant = .dropsReportObligation)
      (request : s.fleet.workRequests id = some (.deliver reportId))
      (fresh : s.fleet.engine.world.dispatch.obligations report.obligation = none)
      (recorded : t.fleet.engine.world.dispatch.recordedReports reportId = some report)
      (actual : Step s .dispatch (.base (.work (.answer id))) t) :
      MoveWith variant s .dispatch (.base (.work (.answer id))) (restoreObligations s t)
  | acceptsUnapprovedLateReport (s t : State) (id reportId : Nat) (report : AuthoredReport)
      (mutant : variant = .acceptsUnapprovedLateReport)
      (request : s.fleet.workRequests id = some (.deliver reportId))
      (unapproved : s.fleet.engine.world.dispatch.acceptedLate reportId = none)
      (recorded : t.fleet.engine.world.dispatch.recordedReports reportId = some report)
      (actual : Step (withLateApproval s (put s.fleet.engine.world.dispatch.acceptedLate reportId (some report)))
        .dispatch (.base (.work (.answer id))) t) :
      MoveWith variant s .dispatch (.base (.work (.answer id)))
        (withLateApproval t s.fleet.engine.world.dispatch.acceptedLate)

  | dropsRecoveredDecision (s t : State) (request obligation : Nat) (d : AuthoredDecision)
      (selected : variant = .dropsRecoveredDecision request)
      (snapshot : Fleet.State) (observed : s.recoverySnapshot = some snapshot)
      (atReboot : PendingRecoveryDecision snapshot request obligation d)
      (pending : PendingRecoveryDecision s.fleet request obligation d)
      (sameClock : snapshot.engine.world.dispatch.obligations obligation =
        s.fleet.engine.world.dispatch.obligations obligation)
      (actual : Step s .dispatch (.base (.work (.answer request))) t)
      (committed : t.fleet.workReplies request = some .committed)
      (decided : t.fleet.engine.world.dispatch.decided obligation = some d.work) :
      MoveWith variant s .dispatch (.base (.work (.answer request))) s
  | splitsRecoveredDecision (s t : State) (request obligation : Nat) (d : AuthoredDecision)
      (selected : variant = .splitsRecoveredDecision request)
      (snapshot : Fleet.State) (observed : s.recoverySnapshot = some snapshot)
      (atReboot : PendingRecoveryDecision snapshot request obligation d)
      (pending : PendingRecoveryDecision s.fleet request obligation d)
      (sameClock : snapshot.engine.world.dispatch.obligations obligation =
        s.fleet.engine.world.dispatch.obligations obligation)
      (actual : Step s .dispatch (.base (.work (.answer request))) t)
      (committed : t.fleet.workReplies request = some .committed)
      (decided : t.fleet.engine.world.dispatch.decided obligation = some d.work)
      (intent : t.fleet.engine.world.dispatch.work d.key.issue d.request = some d.work) :
      MoveWith variant s .dispatch (.base (.work (.answer request))) (omitWorkIntent s t d)
  | dropsRecoveredTerminalReceipt (s t : State) (request : Nat) (intent : TerminalRequest)
      (selected : variant = .dropsRecoveredTerminalReceipt request)
      (snapshot : Fleet.State) (observed : s.recoverySnapshot = some snapshot)
      (atReboot : snapshot.finalRequests request = some intent)
      (missingAtReboot : snapshot.finalReplies request = none)
      (queued : s.fleet.finalRequests request = some intent) (unanswered : s.fleet.finalReplies request = none)
      (actual : Step s .dispatch (.base (.terminal (.answer request))) t)
      (committed : t.fleet.finalReplies request = some .committed) :
      MoveWith variant s .dispatch (.base (.terminal (.answer request))) s

theorem originalStep {s t : State} {p : Part} {e : Event} (move : MoveWith .original s p e t) : Step s p e t := by
  cases move <;> first
  | assumption
  | contradiction
  | cases ‹CloseEvidenceWith .original _ _›

/-- The same lawful reboot edge records the same prestate on every
profile; none of the fault selectors participates in this step. -/
theorem sharedRecoveryReboot (v : Variant) (s : State) (next : Fleet.State)
    (edge : Fleet.Step s.fleet .daemon (.engine (.engine .reboot)) next) :
    let t := s.afterBase (.engine (.engine .reboot)) next
    MoveWith .original s .daemon (.base (.engine (.engine .reboot))) t ∧
      MoveWith v s .daemon (.base (.engine (.engine .reboot))) t ∧
      t.recoverySnapshot = some s.fleet ∧ t.fleet = next :=
  ⟨.native (.base _ _ _ _ edge trivial trivial), .native (.base _ _ _ _ edge trivial trivial), rfl, rfl⟩

#print axioms sharedRecoveryReboot

structure Run (variant : Variant) where
  state : Nat → State
  owner : Nat → Part
  event : Nat → Event
  valid : ∀ n, MoveWith variant (state n) (owner n) (event n) (state (n + 1))

def Run.terminalFair {variant : Variant} (run : Run variant) : Prop :=
  ∀ id n, (∀ m ≥ n, ∃ t, MoveWith variant (run.state m) .dispatch (.base (.terminal (.answer id))) t) →
    ∃ m ≥ n, run.event m = .base (.terminal (.answer id))

private def start (fleet : Fleet.State) : State := { fleet }
private def root : EscalationKey := ⟨0, 0⟩
private def active : Issue := { row := ⟨.in_progress, true, ⟨2, 0⟩⟩ }

private theorem reachedReserved : Reachable (start reserved) :=
  .next (.next (.next (.initial 1)
    (Step.base (start empty) .dispatch _ created createStep trivial trivial))
    (Step.base (start created) .dispatch _ eligible eligibilityStep trivial trivial))
    (Step.base (start eligible) .daemon _ reserved reserveStep trivial trivial)

private theorem reachedGranted : Reachable (start granted) :=
  .next reachedReserved (Step.base (start reserved) .dispatch _ granted grantStep trivial trivial)

private theorem reservedGrantInFlight : (start reserved).grantInFlight root :=
  ⟨_, List.mem_cons_self .., rfl, rfl, rfl, rfl, _, rfl, rfl⟩

private theorem reservedNotGranted : ¬ reserved.hasAdmittedSlot root := by
  rintro ⟨r, member, _, route⟩
  change r ∈ [_] at member
  simp only [List.mem_singleton] at member
  subst r
  rcases route with route | ⟨_, committed⟩
  · cases route
  · cases committed

/-- Removing the route-1 grant check creates a pending intent, not a running
receipt. The normal daemon send must still put that attempt into the outbox. -/
theorem uncommittedGrantSendControl :
    ∃ fork pending sent : State, ∃ ticket : StartClock, ∃ next : World,
      Reachable fork ∧ fork.grantInFlight root ∧
      MoveWith .startsBeforeGrant fork .daemon (.start root 8) pending ∧
      Step pending .daemon (.send 8) sent ∧
      sent.pending 8 ticket ∧ sent.sent 8 = some () ∧ sent.now < ticket.dueAt ∧
      ticket.key = root ∧ ticket.role = .architect ∧
      sent.fleet.engine.world.daemon.runtimeOutbox 8 = some root ∧
      sent.grantInFlight root ∧ sent.fleet.grantReplies 3 = none ∧
      Move sent.fleet.engine.world .daemon (.receiveRunning 8) next ∧
      next.daemon.attempts 8 = some ⟨root, .architect, .running⟩ ∧
      pending.grantInFlight ticket.key ∧
      (∃ x, pending.fleet.engine.world.dispatch.issues ticket.key.issue = some x ∧ x.row.status = .todo) ∧
      (∃ x, sent.fleet.engine.world.dispatch.issues ticket.key.issue = some x ∧ x.row.status = .todo) := by
  let fork := start reserved
  let w := reserved.engine.world
  let pendingWorld := { w with daemon := { w.daemon with
    attempts := put w.daemon.attempts 8 (some ⟨root, .architect, .pending⟩) } }
  let pendingFleet := { reserved with engine := { reserved.engine with world := pendingWorld } }
  let ticket : StartClock := ⟨root, .architect, 1⟩
  let pending := { fork with fleet := pendingFleet, starts := put fork.starts 8 (some ticket) }
  let sentWorld := { pendingWorld with daemon := { pendingWorld.daemon with
    runtimeOutbox := put pendingWorld.daemon.runtimeOutbox 8 (some root) } }
  let sentFleet := { pendingFleet with engine := { pendingFleet.engine with world := sentWorld } }
  let sent := { pending with fleet := sentFleet, sent := put pending.sent 8 (some ()) }
  obtain ⟨reservation, held, key, route, found, unanswered, row, exactRow, epoch⟩ := reservedGrantInFlight
  have noLive : ¬ LiveOrReplacing reserved.engine.world root := by
    rintro ⟨_, _, stored, _⟩
    cases stored
  have noWait : ¬ reserved.engine.world.openPersonWait root := by
    rintro ⟨_, _, registered, _⟩
    cases registered
  have launch : MoveWith .startsBeforeGrant fork .daemon (.start root 8) pending :=
    .startsBeforeGrant _ _ _ rfl reservedGrantInFlight ⟨0, rfl⟩ (List.mem_cons_self ..)
      (Nat.le_refl 0) noLive noWait rfl rfl rfl rfl
  have launchSend : Step pending .daemon (.send 8) sent :=
    .send _ _ ticket _ ⟨rfl, rfl, rfl⟩ (.engine _ _ _ _ (.engine _ _ _ _
      (.sendStart _ 8 ⟨root, .architect, .pending⟩ row rfl rfl exactRow epoch.symm) rfl) trivial ⟨0, rfl⟩)
  have receives := Move.receiveRunning sentWorld 8 ⟨root, .architect, .pending⟩ row
    rfl rfl rfl exactRow epoch.symm
  exact ⟨fork, pending, sent, ticket, _, reachedReserved, reservedGrantInFlight, launch, launchSend,
    ⟨rfl, rfl, rfl⟩, rfl, by decide, rfl, rfl, rfl,
    ⟨reservation, held, key, route, found, unanswered, row, exactRow, epoch⟩, rfl, receives, rfl,
    ⟨reservation, held, key, route, found, unanswered, row, exactRow, epoch⟩, ⟨_, rfl, rfl⟩, ⟨_, rfl, rfl⟩⟩

theorem uncommittedGrantCannotReceiveWithoutSend :
    ∀ t, ¬ MoveWith .original (start reserved) .daemon (.connected 8) t := by
  intro t mutation
  have step := originalStep mutation
  cases step
  have impossible : ∃ clock, (start reserved).pending 8 clock := ⟨_, by assumption⟩
  obtain ⟨_, absent, _⟩ := impossible
  cases absent

theorem uncommittedGrantCannotLaunchOriginally (id : SessionId) :
    ∀ t, ¬ MoveWith .original (start reserved) .daemon (.start root id) t := by
  intro t mutant
  have launch := originalStep mutant
  cases launch
  obtain ⟨_, action⟩ : ∃ next, Fleet.Step reserved .daemon (.engine (.retryArchitect root id)) next :=
    ⟨_, by assumption⟩
  cases action
  have gate : reserved.engineGate (.retryArchitect root id) := by assumption
  exact reservedNotGranted gate.2

/-- An owner-label mutation really changes a Dispatch-owned field, from the
    same reachable original state where a correct Dispatch commit changes it. -/
theorem foreignRankWriteControl :
    ∃ before original mutant : State, Reachable before ∧
      MoveWith .original before .dispatch (.base (.engine (.engine (.rankCommitted 0)))) original ∧
      MoveWith .writesForeignRank before .daemon (.base (.engine (.engine (.rankCommitted 0)))) mutant ∧
      mutant.read (.core .committedRank) ≠ before.read (.core .committedRank) := by
  let w := granted.engine.world
  let proposed := { w with controller := { w.controller with proposedRank := put w.controller.proposedRank 0 (some 1) } }
  let before := start { granted with engine := { granted.engine with world := proposed } }
  have step : Step (start granted) .controller (.base (.engine (.engine (.rankProposed 0)))) before :=
    .base _ _ _ _ (.engine _ _ _ _ (.engine _ _ _ _ (.proposeRank w 0 1) rfl) trivial trivial) trivial trivial
  refine ⟨before, _, _, .next reachedGranted step,
    .native (.base _ _ _ _ (.engine _ _ _ _ (.engine _ _ _ _ (.commitRank proposed 0 1 rfl) rfl) trivial trivial)
      trivial trivial), .writesForeignRank before 0 1 rfl rfl, ?_⟩
  intro same
  have changed := congrFun same 0
  cases changed

/-- R58: ranking cannot free a slot. The original commits the rank and keeps
    the held reservation; the mutant's rank commit gives it up. -/
theorem rankFreesHeldSlotControl :
    ∃ before original mutant : State, ∃ held : Admission.Reservation, Reachable before ∧
      held ∈ before.fleet.occupied ∧
      MoveWith .original before .dispatch (.base (.engine (.engine (.rankCommitted 0)))) original ∧
      held ∈ original.fleet.occupied ∧
      MoveWith .releasesSlotOnRank before .dispatch (.base (.engine (.engine (.rankCommitted 0)))) mutant ∧
      held ∉ mutant.fleet.occupied := by
  let w := granted.engine.world
  let proposed := { w with controller := { w.controller with proposedRank := put w.controller.proposedRank 0 (some 1) } }
  let before := start { granted with engine := { granted.engine with world := proposed } }
  have propose : Step (start granted) .controller (.base (.engine (.engine (.rankProposed 0)))) before :=
    .base _ _ _ _ (.engine _ _ _ _ (.engine _ _ _ _ (.proposeRank w 0 1) rfl) trivial trivial) trivial trivial
  have commit := Step.base before .dispatch (.engine (.engine (.rankCommitted 0))) _
    (.engine _ _ _ _ (.engine _ _ _ _ (.commitRank proposed 0 1 rfl) rfl) trivial trivial) trivial trivial
  obtain ⟨_, held, member, _⟩ := grantWanted
  exact ⟨before, _, _, held, .next reachedGranted propose, member, .native commit, member,
    .releasesSlotOnRank _ _ 0 held rfl commit member, by simp [releaseRegisteredSlot, List.mem_filter]⟩

#print axioms rankFreesHeldSlotControl

private def pendingFleet : Fleet.State := { granted with engine := { granted.engine with world := {
  granted.engine.world with daemon := { granted.engine.world.daemon with
    attempts := put granted.engine.world.daemon.attempts 8 (some ⟨root, .architect, .pending⟩) } } } }
private def clock : StartClock := ⟨root, .architect, 1⟩
private def pending : State := { start pendingFleet with starts := put (fun _ => none) 8 (some clock) }
private def sentFleet : Fleet.State := { pendingFleet with engine := { pendingFleet.engine with world := {
  pendingFleet.engine.world with daemon := { pendingFleet.engine.world.daemon with
    runtimeOutbox := put pendingFleet.engine.world.daemon.runtimeOutbox 8 (some root) } } } }
private def sent : State := { pending with fleet := sentFleet, sent := put pending.sent 8 (some ()) }
private def runningFleet : Fleet.State := { sentFleet with engine := { sentFleet.engine with world := {
  sentFleet.engine.world with daemon := { sentFleet.engine.world.daemon with
    attempts := put sentFleet.engine.world.daemon.attempts 8 (some ⟨root, .architect, .running⟩)
    architectAuthority := put sentFleet.engine.world.daemon.architectAuthority root (some 8) } } } }
private def running : State := { sent with
  fleet := runningFleet
  results := put sent.results 8 (some (.running 0))
  deliveries := fun (key, reader) =>
    if reader = 8 ∧ clock.role = .architect ∧ key.parent = clock.key ∧
        (sent.fleet.engine.owed key).isSome then some () else sent.deliveries (key, reader) }
private theorem nativeStart : Step (start granted) .daemon (.start root 8) pending := by
  have noLive : ¬ LiveOrReplacing granted.engine.world root := by
    rintro ⟨_, _, h, _⟩
    cases h
  obtain ⟨_, reservation, held, same, _, _, _, noWait, grant⟩ := grantWanted
  have openSlot : granted.hasAdmittedSlot root := ⟨reservation, held, same, grant⟩
  exact .start _ _ _ _ (.engine _ _ _ _ (.retryArchitect _ root 8 active 0 rfl rfl (Or.inl rfl)
    (List.mem_cons_self ..) rfl noWait (Nat.le_refl 0)) trivial ⟨⟨0, rfl⟩, openSlot⟩)
    (Nat.le_refl 0) noLive rfl rfl

private theorem nativeSend : Step pending .daemon (.send 8) sent :=
  .send _ _ clock _ ⟨rfl, rfl, rfl⟩ (.engine _ _ _ _ (.engine _ _ _ _
    (.sendStart _ 8 ⟨root, .architect, .pending⟩ active rfl rfl rfl rfl) rfl) trivial ⟨0, rfl⟩)

theorem sentReceiptFixture :
    ∃ before after : TimedFleet.State, ∃ ticket : StartClock, ∃ next : World,
      Reachable before ∧ TimedFleet.Step before .daemon (.send 8) after ∧
      after.pending 8 ticket ∧ after.sent 8 = some () ∧ after.current ticket.key ∧
      after.now + 1 = ticket.dueAt ∧ ticket.role = .architect ∧ ticket.key.epoch = 0 ∧
      Move after.fleet.engine.world .daemon (.receiveRunning 8) next := by
  exact ⟨pending, sent, clock, runningFleet.engine.world, .next reachedGranted nativeStart,
    nativeSend, ⟨rfl, rfl, rfl⟩, rfl, ⟨active, rfl, rfl, Or.inl rfl⟩, rfl, rfl, rfl,
    .receiveRunning _ 8 ⟨root, .architect, .pending⟩ active rfl rfl rfl rfl rfl⟩

private theorem reachedRunning : Reachable running := by
  have connected : Step sent .daemon (.connected 8) running := by
    exact Step.connected sent 8 clock runningFleet ⟨rfl, rfl, rfl⟩ rfl
      (.engine _ _ _ _ (.engine _ _ _ _ (.receiveRunning _ 8 ⟨root, .architect, .pending⟩ active
        rfl rfl rfl rfl rfl) rfl) trivial trivial)
  exact .next (.next (.next reachedGranted nativeStart) nativeSend) connected

theorem skipArchitectStartControl :
    ∃ before okay : State, Reachable before ∧ before.fleet.admission.wanted root ∧
      Fleet.Path (MoveWith .original) before okay ∧ okay.sent 8 = some () ∧
      ∃ bad : Run .skipsArchitectRecovery, bad.state 0 = before ∧
        ∀ n, bad.event n = .start root 8 ∧
          (∀ id, (bad.state n).fleet.engine.world.daemon.attempts id = none) ∧
          (∀ id, (bad.state n).sent id = none) := by
  let before := start granted
  let snapshot := some before.fleet
  let after := { before with recoverySnapshot := snapshot }
  have reboot : Step before .daemon (.base (.engine (.engine .reboot))) after :=
    .base _ _ _ _ (.engine _ _ _ _ (.engine _ _ _ _ (.reboot _) rfl) trivial trivial) trivial trivial
  obtain ⟨issued, startAfter, sameIssue⟩ := nativeStart.rebaseRecovery snapshot
  obtain ⟨sent, sendAfter, sameSent⟩ := nativeSend.rebaseRecovery issued.recoverySnapshot
  have startsAtIssued : { issued.eraseRecovery with recoverySnapshot := issued.recoverySnapshot } = issued := by
    cases issued
    rfl
  have sendFromIssued : Step issued .daemon (.send 8) sent := by
    rwa [← startsAtIssued, sameIssue]
  let bad : Run .skipsArchitectRecovery := {
    state _ := start granted
    owner _ := .daemon
    event _ := .start root 8
    valid _ := .skipsArchitectRecovery _ _ _ _ rfl nativeStart }
  refine ⟨_, _, reachedGranted, grantWanted,
    .next (.next (.next .initial (.native reboot)) (.native startAfter)) (.native sendFromIssued),
    (congrArg (fun t : State => t.sent 8) sameSent).trans rfl, ?_⟩
  exact ⟨bad, rfl, fun _ => ⟨rfl, fun _ => rfl, fun _ => rfl⟩⟩

theorem workerIntentUsesRequestedWork {s t : State} {key : EscalationKey} {id : SessionId}
    (step : Step s .daemon (.worker key id) t) :
    ∃ request work, s.fleet.engine.world.dispatch.work key.issue request = some work ∧
      request.runEpoch = key.epoch ∧ work.worker = id := by
  cases step
  cases ‹Fleet.Step _ _ _ _›
  cases ‹V7.Step _ _ _ _›
  exact ⟨_, _, by assumption, by assumption, by assumption⟩

theorem unsolicitedWorkerControl :
    Reachable running ∧
    (∀ request, running.fleet.engine.world.dispatch.work 0 request = none) ∧
    (∀ t, ¬ MoveWith .original running .daemon (.worker root 9) t) ∧
    ∃ after, Fleet.Path (MoveWith .startsUnrequestedWorker) running after ∧
      after.fleet.engine.world.daemon.attempts 9 = some ⟨root, .worker, .running⟩ ∧
      (∀ request, after.fleet.engine.world.dispatch.work 0 request = none) := by
  have held : running.fleet.hasAdmittedSlot root := by
    obtain ⟨_, reservation, member, key, _, _, _, _, committed⟩ := grantWanted
    exact ⟨reservation, member, key, committed⟩
  let ticket : StartClock := ⟨root, .worker, 1⟩
  let world := running.fleet.engine.world
  let stagedWorld : World := { world with daemon := { world.daemon with
    attempts := put world.daemon.attempts 9 (some ⟨root, .worker, .pending⟩) } }
  let staged : State := { running with
    starts := put running.starts 9 (some ticket)
    fleet := { running.fleet with engine := { running.fleet.engine with world := stagedWorld } } }
  let sentWorld : World := { stagedWorld with daemon := { stagedWorld.daemon with
    runtimeOutbox := put stagedWorld.daemon.runtimeOutbox 9 (some root) } }
  let dispatched : State := { staged with
    sent := put staged.sent 9 (some ())
    fleet := { staged.fleet with engine := { staged.fleet.engine with world := sentWorld } } }
  let nextWorld : World := { sentWorld with daemon := { sentWorld.daemon with
    attempts := put sentWorld.daemon.attempts 9 (some ⟨root, .worker, .running⟩) } }
  let next : Fleet.State := { dispatched.fleet with engine := { dispatched.fleet.engine with world := nextWorld } }
  have intent : MoveWith .startsUnrequestedWorker running .daemon (.worker root 9) staged :=
    .startsUnrequestedWorker _ root 9 active rfl rfl rfl (Or.inl rfl) (List.mem_cons_self ..) held
      ⟨0, rfl⟩ rfl rfl rfl
  have send : Step staged .daemon (.send 9) dispatched :=
    .send _ _ ticket _ ⟨rfl, rfl, rfl⟩ (.engine _ _ _ _ (.engine _ _ _ _
      (.sendStart _ 9 ⟨root, .worker, .pending⟩ active rfl rfl rfl rfl) rfl) trivial ⟨0, rfl⟩)
  have turn := Step.connected dispatched 9 ticket next ⟨rfl, rfl, rfl⟩ rfl
    (.engine _ _ _ _ (.engine _ _ _ _ (.receiveRunning _ 9 ⟨root, .worker, .pending⟩ active
      rfl rfl rfl rfl rfl) rfl) trivial trivial)
  refine ⟨reachedRunning, fun _ => rfl, ?_,
    ⟨_, .next (.next (.next .initial intent) (.native send)) (.native turn), rfl, fun _ => rfl⟩⟩
  intro _ move
  obtain ⟨_, _, work, _, _⟩ := workerIntentUsesRequestedWork (originalStep move)
  cases work

private def deliveryCheck : CheckSubject := ⟨1, 1⟩
private def basis : CloseBasis := {
  issueRevision := 2
  verification := some ⟨0, [], .noRepository deliveryCheck⟩
  results := put (fun _ => none) deliveryCheck (some .holds) }
private def workDone : Issue := { active with closeBasis := basis }
private def verified : State := { running with fleet := { running.fleet with engine := {
  running.fleet.engine with world := { running.fleet.engine.world with dispatch := {
    running.fleet.engine.world.dispatch with issues := put running.fleet.engine.world.dispatch.issues 0 (some workDone) } } } } }
private def closeReq : TerminalRequest := .close root 0 0 8
private def submitted : State := { verified with fleet := { verified.fleet with
  finalRequests := put verified.fleet.finalRequests 2 (some closeReq) } }
private theorem reachedSubmitted : Reachable submitted := by
  have verify : Step running .dispatch (.base (.engine (.engine (.basisRecorded 0)))) verified :=
    .base _ _ _ _ (.engine _ _ _ _ (.engine _ _ _ _ (.recordBasis _ 0 active basis rfl rfl) rfl) trivial trivial)
      trivial trivial
  have submit : Step verified .agent (.base (.terminal (.submit 2))) submitted :=
    .base _ _ _ _ (.terminal _ _ _ _
      (.submit _ 2 closeReq rfl ⟨workDone, rfl, rfl, rfl, rfl, ⟨rfl, rfl⟩⟩) trivial) trivial trivial
  exact .next (.next reachedRunning verify) submit

private theorem closeReady : closeReq.ready submitted.fleet.engine.world := by
  refine ⟨workDone, rfl, rfl, Or.inl rfl, rfl, ⟨rfl, _, rfl, ?_, rfl, rfl, rfl⟩, rfl, rfl, rfl, rfl⟩
  intro _ h
  cases h

private def afterAnswer {variant : Variant} (before after : State)
    (answer : MoveWith variant before .dispatch (.base (.terminal (.answer 2))) after) : Run variant where
  state | 0 => before | n + 1 => { after with now := after.now + n }
  owner | 0 => .dispatch | n + 1 => .daemon
  event | 0 => .base (.terminal (.answer 2)) | n + 1 => .tick
  valid n := by
    cases n with
    | zero => exact answer
    | succ k => exact .native (.tick { after with now := after.now + k })

private theorem fairAfterReply {variant : Variant} (before after : State)
    (answer : MoveWith variant before .dispatch (.base (.terminal (.answer 2))) after)
    (outbox : after.fleet.finalRequests = put (fun _ => none) 2 (some closeReq))
    (reply : ∃ r, after.fleet.finalReplies 2 = some r) : (afterAnswer before after answer).terminalFair := by
  intro id n enabled
  obtain ⟨t, step⟩ := enabled (n + 1) (Nat.le_succ n)
  have needs {s t : State} (step : MoveWith variant s .dispatch (.base (.terminal (.answer id))) t) :
      (∃ req, s.fleet.finalRequests id = some req) ∧ s.fleet.finalReplies id = none := by
    cases step
    case native actual =>
      have premise {a b : TerminalState} {p : Part} (h : TerminalStep a p (.answer id) b) :
          (∃ req, a.outbox id = some req) ∧ a.replies id = none := by
        cases h <;> exact ⟨⟨_, by assumption⟩, by assumption⟩
      exact premise (Fleet.stepProjectsTerminal (projectsFleet actual))
    case refusesReadyClose => exact ⟨⟨_, by assumption⟩, by assumption⟩
    case acceptsWrongCloseEvidence => exact ⟨⟨_, by assumption⟩, by assumption⟩
    case stopsParentOnly => exact ⟨⟨_, by assumption⟩, by assumption⟩
    case dropsRecoveredTerminalReceipt => exact ⟨⟨_, by assumption⟩, by assumption⟩
    case skipMovedParentReconciliation => cases ‹MovedParentEvent _ _ _ _›
  obtain ⟨⟨req, sent⟩, pending⟩ := needs step
  change after.fleet.finalRequests id = some req at sent
  change after.fleet.finalReplies id = none at pending
  by_cases same : id = 2
  · subst id
    obtain ⟨_, written⟩ := reply
    rw [written] at pending
    cases pending
  · rw [outbox] at sent
    simp [put, same] at sent

/-- Both infinite runs handle the authorized request immediately and satisfy
    the same scheduling fairness; only the planted refusal fails termination. -/
theorem refusesAuthorizedCloseControl :
    ∃ original : Run .original, ∃ mutant : Run .refusesReadyClose,
      Reachable (original.state 0) ∧ mutant.state 0 = original.state 0 ∧
      original.terminalFair ∧ mutant.terminalFair ∧ closeReq.ready (mutant.state 0).fleet.engine.world ∧
      original.event 0 = mutant.event 0 ∧ closeReq.completed (original.state 1).fleet.engine.world ∧
      ∀ n, ¬ closeReq.completed (mutant.state n).fleet.engine.world := by
  obtain ⟨world, commit⟩ := readyTerminalCommit closeReq submitted.fleet.engine.world closeReady
  let positive : TerminalState := { submitted.fleet.terminal with
    engine := { submitted.fleet.engine with world }
    replies := put submitted.fleet.finalReplies 2 (some .committed) }
  let okay := submitted.afterBase (.terminal (.answer 2)) (submitted.fleet.applyTerminal positive)
  have accept : MoveWith .original submitted .dispatch (.base (.terminal (.answer 2))) okay :=
    .native (.base _ _ _ _ (.terminal _ _ _ positive (.accept _ 2 closeReq world rfl rfl commit) trivial) trivial trivial)
  let bad := submitted.afterBase (.terminal (.answer 2)) { submitted.fleet with
    finalReplies := put submitted.fleet.finalReplies 2 (some .refused)
    refusalActs := put submitted.fleet.refusalActs 2 (some 0) }
  have refuse : MoveWith .refusesReadyClose submitted .dispatch (.base (.terminal (.answer 2))) bad :=
    .refusesReadyClose _ 2 closeReq rfl rfl rfl closeReady
  refine ⟨afterAnswer submitted okay accept, afterAnswer submitted bad refuse, reachedSubmitted, rfl,
    fairAfterReply _ _ accept rfl ⟨.committed, rfl⟩, fairAfterReply _ _ refuse rfl ⟨.refused, rfl⟩,
    closeReady, rfl, ?_, ?_⟩
  · exact commit.completed
  · have unfinished : ¬ closeReq.completed submitted.fleet.engine.world := by
      rintro ⟨x, found, closed | stopped⟩
      · have same : workDone = x := Option.some.inj found
        subst x
        cases closed
      · obtain ⟨_, receipt, _⟩ := stopped
        have same : workDone = x := Option.some.inj found
        subst x
        cases receipt
    intro n
    cases n <;> exact unfinished

def WrongCloseControl (v : Variant) (basis : CloseBasis) : Prop :=
  ∃ original : Run .original, ∃ mutant : Run v,
    Reachable (original.state 0) ∧ mutant.state 0 = original.state 0 ∧
    (∃ row, (original.state 0).fleet.engine.world.dispatch.issues 0 = some row ∧ row.closeBasis = basis) ∧
    original.terminalFair ∧ mutant.terminalFair ∧
    original.event 0 = mutant.event 0 ∧
    ¬ closeReq.ready (mutant.state 0).fleet.engine.world ∧
    (original.state 1).fleet.finalReplies 2 = some .refused ∧
    (mutant.state 1).fleet.finalReplies 2 = some .committed ∧ closeReq.completed (mutant.state 1).fleet.engine.world

private theorem wrongCloseControl {v : Variant} (basis credited : CloseBasis)
    (revision : basis.issueRevision = 2) (changed : CloseEvidenceWith v basis credited)
    (bad : ¬ basis.holds 2) (good : credited.holds 2) : WrongCloseControl v basis := by
  let row := { active with closeBasis := basis }
  let verification : State := { running with fleet := { running.fleet with engine := {
    running.fleet.engine with world := { running.fleet.engine.world with dispatch := {
      running.fleet.engine.world.dispatch with issues := put running.fleet.engine.world.dispatch.issues 0 (some row)
    } } } } }
  let before : State := { verification with fleet := { verification.fleet with
    finalRequests := put verification.fleet.finalRequests 2 (some closeReq) } }
  have verify : Step running .dispatch (.base (.engine (.engine (.basisRecorded 0)))) verification :=
    .base _ _ _ _ (.engine _ _ _ _ (.engine _ _ _ _ (.recordBasis _ 0 active basis rfl revision) rfl)
      trivial trivial) trivial trivial
  have submit : Step verification .agent (.base (.terminal (.submit 2))) before :=
    .base _ _ _ _ (.terminal _ _ _ _
      (.submit _ 2 closeReq rfl ⟨row, rfl, rfl, rfl, rfl, ⟨rfl, rfl⟩⟩) trivial) trivial trivial
  have notReady : ¬ closeReq.ready before.fleet.engine.world := by
    rintro ⟨x, found, _, _, _, holds, _⟩
    have same : row = x := Option.some.inj found
    subst x
    exact bad holds
  let refuseTarget : TerminalState := { before.fleet.terminal with
    replies := put before.fleet.finalReplies 2 (some .refused)
    architectNext := put before.fleet.refusalActs 2 (some 0) }
  let okay := before.afterBase (.terminal (.answer 2)) (before.fleet.applyTerminal refuseTarget)
  have refuse : MoveWith .original before .dispatch (.base (.terminal (.answer 2))) okay :=
    .native (.base _ _ _ _ (.terminal _ _ _ refuseTarget (.refuse _ 2 closeReq rfl rfl notReady) trivial)
      trivial trivial)
  have commit := MoveWith.acceptsWrongCloseEvidence before 2 0 0 root 8 row credited
    rfl rfl rfl rfl rfl (Or.inl rfl) rfl rfl ⟨rfl, rfl⟩ changed good
  exact ⟨afterAnswer before okay refuse, afterAnswer before _ commit,
    .next (.next reachedRunning verify) submit, rfl, ⟨row, rfl, rfl⟩, fairAfterReply _ _ refuse rfl ⟨.refused, rfl⟩,
    fairAfterReply _ _ commit rfl ⟨.committed, rfl⟩, rfl, notReady, rfl, rfl, ⟨_, rfl, Or.inl rfl⟩⟩

private def request : DeliveryRequest := ⟨7, false, none⟩
private def deliveryBasis (observed : DeliveryResult) : CloseBasis :=
  { basis with
    verification := some ⟨0, [deliveryCheck], .repository [request]⟩
    deliveryResults := put (fun _ => none) request.id (some observed) }

theorem undeliveredCloseControls :
    WrongCloseControl .acceptsUndelivered (deliveryBasis .open) ∧
    WrongCloseControl .acceptsUndelivered (deliveryBasis .mergedOutsideProtectedBase) := by
  have control (observed : DeliveryResult) (wrong : observed ≠ .mergedIntoProtectedBase) :
      WrongCloseControl .acceptsUndelivered (deliveryBasis observed) := by
    let evidence := deliveryBasis observed
    let credited := { evidence with deliveryResults := put evidence.deliveryResults 7 (some .mergedIntoProtectedBase) }
    refine wrongCloseControl evidence credited rfl (.ignoresDelivery evidence 7 observed rfl wrong) ?_ ?_
    · rintro ⟨_, proof, found, _, delivery, _, _⟩
      have same : (⟨0, [deliveryCheck], .repository [request]⟩ : ApprovedVerification) = proof :=
        Option.some.inj found
      subst proof
      have delivered := delivery.2 request (List.mem_cons_self ..)
      exact wrong (Option.some.inj delivered.1)
    · refine ⟨rfl, _, rfl, ?_, ⟨List.cons_ne_nil _ _, ?_⟩, rfl, rfl⟩
      · intro c member
        simp only [List.mem_singleton] at member
        subst c
        rfl
      · intro pr member
        simp only [List.mem_singleton] at member
        subst pr
        exact ⟨rfl, by intro impossible; cases impossible⟩
  exact ⟨control .open (by decide), control .mergedOutsideProtectedBase (by decide)⟩

theorem olderCheckCannotAuthorizeCloseControl :
    let old : CheckSubject := ⟨1, 0⟩
    WrongCloseControl .creditsOldCheck { basis with results := put (fun _ => none) old (some .holds) } := by
  let old : CheckSubject := ⟨1, 0⟩
  let evidence : CloseBasis := { basis with results := put (fun _ => none) old (some .holds) }
  let credited := { evidence with results := put evidence.results deliveryCheck (some .holds) }
  refine wrongCloseControl evidence credited rfl
    (.creditsOldSubject evidence old deliveryCheck rfl (by decide) rfl rfl) ?_ ?_
  · rintro ⟨_, proof, found, _, delivery, _, _⟩
    cases Option.some.inj found
    cases delivery
  · refine ⟨rfl, _, rfl, ?_, rfl, rfl, rfl⟩
    intro _ h
    cases h

private theorem liftWorld {s : State} {p : Part} {e : V6.Event} {w : World}
    (move : Move s.fleet.engine.world p e w) (current : V7.Event.currentV7 e = true)
    (allowed : Fleet.allowCore (V7.Action.engine e))
    (gate : s.fleet.engineGate (V7.Action.engine e)) (ordinary : regular (.engine (.engine e)))
    (guard : s.baseGuard (.engine (.engine e))) (notReboot : e ≠ .reboot := by intro h; cases h) :
    Step s p (.base (.engine (.engine e))) { s with fleet := { s.fleet with engine := { s.fleet.engine with world := w } } } := by
  cases e <;> first
  | exact .base _ _ _ _ (.engine _ _ _ _ (.engine _ _ _ _ move current) allowed gate) ordinary guard
  | exact (notReboot rfl).elim

private def humanAsk : PersonAsk := ⟨root, 4, .workDecision 7⟩
private def withWorld (s : State) (world : World) : State :=
  { s with fleet := { s.fleet with engine := { s.fleet.engine with world } } }

private def askedIntent : State := withWorld running { running.fleet.engine.world with
  agents := { running.fleet.engine.world.agents with personAskIntents := put (fun _ => none) 3 (some humanAsk) } }
private def asked : State := withWorld askedIntent { askedIntent.fleet.engine.world with
  dispatch := { askedIntent.fleet.engine.world.dispatch with personAsks := put (fun _ => none) 3 (some humanAsk) } }
private def declared : State := withWorld asked { asked.fleet.engine.world with
  agents := { asked.fleet.engine.world.agents with personWaitIntents := put (fun _ => none) 0 (some 3) } }
private def waits : State := withWorld declared { declared.fleet.engine.world with
  daemon := { declared.fleet.engine.world.daemon with personWaits := put (fun _ => none) 0 (some 3) } }
private def alone : State := withWorld waits { waits.fleet.engine.world with
  daemon := { waits.fleet.engine.world.daemon with
    attempts := put waits.fleet.engine.world.daemon.attempts 8 (some ⟨root, .architect, .ended⟩) } }
private def answered : State := withWorld alone { alone.fleet.engine.world with
  dispatch := { alone.fleet.engine.world.dispatch with
    personAnswers := put (fun _ => none) 3 (some ())
    obligations := put (fun _ => none) 7 (some ⟨root, 0, none⟩) } }

private theorem reachedDeclared : Reachable declared := by
  have author : Step running .agent (.base (.engine (.engine (.authorAsk 3 8)))) askedIntent :=
    liftWorld (.authorAsk _ 3 0 8 humanAsk active rfl rfl rfl rfl ⟨rfl, rfl⟩ (by decide))
      rfl trivial trivial trivial trivial
  have commit : Step askedIntent .dispatch (.base (.engine (.engine (.commitAsk 3)))) asked :=
    liftWorld (.commitAsk _ 3 humanAsk active rfl rfl rfl rfl) rfl trivial trivial trivial trivial
  have declare : Step asked .agent (.base (.engine (.engine (.declarePersonWait 0 3 8)))) declared :=
    liftWorld (.declarePersonWait _ 3 0 8 humanAsk active rfl rfl rfl rfl ⟨rfl, rfl⟩ (by decide))
      rfl trivial trivial trivial trivial
  exact .next (.next (.next reachedRunning author) commit) declare

private theorem waitStep : Step declared .daemon (.base (.engine (.engine (.acceptPersonWait 0)))) waits :=
  liftWorld (.acceptPersonWait _ 0 3 rfl rfl) rfl trivial trivial trivial trivial

/-- Attempt 8's open person ask with its declared wait is its recorded act (R50). -/
private theorem openAskActs (s : State) (ask : s.fleet.engine.world.agents.personWaitIntents 0 = some 3)
    (asked : s.fleet.engine.world.dispatch.personAsks 3 = some humanAsk)
    (unanswered : s.fleet.engine.world.dispatch.personAnswers 3 = none) : s.actedBy 8 root :=
  Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inr ⟨3, humanAsk, ask, asked, rfl, unanswered⟩)))))

private theorem aloneStep : Step waits .daemon (.base (.engine (.engine (.attemptEnded 8)))) alone :=
  liftWorld (.endAttempt _ 8 ⟨root, .architect, .running⟩ rfl (by decide)) rfl trivial trivial trivial
    ⟨_, rfl, rfl, fun _ _ => openAskActs waits rfl rfl rfl, fun _ h => by cases h⟩

private theorem answerStep : Step alone .dispatch (.base (.engine (.engine (.answerAsk 3)))) answered :=
  liftWorld (.answerAsk _ 3 7 0 humanAsk rfl rfl rfl) rfl trivial trivial trivial trivial

/-! ### R49 from a configured boot

The timed fleet starts at the record `Boots` fixes, configured with a budget
of two (`BootedAt 2`), and only real steps follow: the architect starts and
connects, asks a person, the answer opens an obligation, the architect decides
work, Dispatch commits it, the worker's first turn times out, the capped
backoff passes, a fresh attempt of the same request starts and is sent, and its
own timeout exhausts the run. -/

private def two (s : State) : State := { s with workerBudget := 2 }

private theorem lift2 {s t : State} {p : Part} {e : Event} (step : Step s p e t)
    (budget : s.workerBudget = 1)
    (noPause : ∀ episode, e ≠ .beginRelease episode := by intro _ h; cases h) :
    Step (two s) p e (two t) :=
  step.rebudget 2 (by rw [budget]; decide) noPause

private theorem connectStep : Step sent .daemon (.connected 8) running :=
  Step.connected sent 8 clock runningFleet ⟨rfl, rfl, rfl⟩ rfl
    (.engine _ _ _ _ (.engine _ _ _ _ (.receiveRunning _ 8 ⟨root, .architect, .pending⟩ active
      rfl rfl rfl rfl rfl) rfl) trivial trivial)

private def workReq : V3.RequestKey := ⟨0, 5⟩
private def workBody : V3.WorkRequest := ⟨5, 9⟩
private def workDecision : AuthoredDecision := ⟨0, 8, root, 0, workReq, workBody⟩
private def liveOwed : OwedRecord := ⟨root, 0, none⟩

private def liveAnswered : State :=
  let w := asked.fleet.engine.world
  withWorld asked { w with dispatch := { w.dispatch with
    personAnswers := put w.dispatch.personAnswers 3 (some ())
    obligations := put w.dispatch.obligations 7 (some ⟨humanAsk.key, 0, none⟩) } }
private def workDecided : State :=
  let w := liveAnswered.fleet.engine.world
  withWorld liveAnswered { w with agents := { w.agents with decisions := put w.agents.decisions 7 (some workDecision) } }
private def workRecord : V3.WorkRecord := put (workDecided.fleet.engine.world.dispatch.work 0) workReq (some workBody)
private def workQueued : State :=
  { workDecided with fleet := { workDecided.fleet with
    workRequests := put workDecided.fleet.workRequests 1 (some (.commit 7 workDecision)) } }
private def workCommitted : State :=
  let w := workQueued.fleet.engine.world
  { workQueued with fleet := { workQueued.fleet with
    workReplies := put workQueued.fleet.workReplies 1 (some .committed)
    engine := { workQueued.fleet.engine with world := { w with dispatch := { w.dispatch with
      work := fun i => if i = liveOwed.key.issue then workRecord else w.dispatch.work i
      decided := put w.dispatch.decided 7 (some workDecision.work) } } } } }

private def startWorker (s : State) (id : SessionId) : State :=
  { s with
    fleet := { s.fleet with engine := { s.fleet.engine with world := { s.fleet.engine.world with
      daemon := { s.fleet.engine.world.daemon with
        attempts := put s.fleet.engine.world.daemon.attempts id (some ⟨root, .worker, .pending⟩)
        workerTickets := put s.fleet.engine.world.daemon.workerTickets id
          (some ⟨root, workReq, workBody, id, active.modeEpoch⟩) } } } }
    starts := put s.starts id (some ⟨root, .worker, s.now + s.startLimit⟩) }
private def sendWorker (s : State) (id : SessionId) : State :=
  { s with
    fleet := { s.fleet with engine := { s.fleet.engine with world := { s.fleet.engine.world with
      daemon := { s.fleet.engine.world.daemon with
        runtimeOutbox := put s.fleet.engine.world.daemon.runtimeOutbox id (some root) } } } }
    sent := put s.sent id (some ()) }
private def tickOnce (s : State) : State := { s with now := s.now + 1 }
private def timeOut (s : State) (id : SessionId) (ticket : StartClock) : State :=
  { s with
    fleet := s.afterFailure id ticket .firstTurnTimedOut
    results := put s.results id (some (.timedOut s.now)) }

private def firstFailed : State :=
  timeOut (tickOnce (sendWorker (startWorker (two workCommitted) 9) 9)) 9 ⟨root, .worker, 1⟩
private def retried : State := startWorker (tickOnce firstFailed) 10
private def secondFailed : State := timeOut (tickOnce (sendWorker retried 10)) 10 ⟨root, .worker, 3⟩

/-- The configured boot run with a budget of two, up to the worker's first
start: real steps from the boot record (admission, the architect's start,
send and connection, a person ask and its answer, a work decision, its
transport and Dispatch's commit, the worker intent). -/
private theorem bootWorkerStarted : BootedAt 2 (startWorker (two workCommitted) 9) := by
  have granted2 : BootedAt 2 (two (start granted)) :=
    ((((BootedAt.initial (budget := 2) 1 1 1).next
      (lift2 (Step.base (start empty) .dispatch _ created createStep trivial trivial) rfl)).next
      (lift2 (Step.base (start created) .dispatch _ eligible eligibilityStep trivial trivial) rfl)).next
      (lift2 (Step.base (start eligible) .daemon _ reserved reserveStep trivial trivial) rfl)).next
      (lift2 (Step.base (start reserved) .dispatch _ granted grantStep trivial trivial) rfl)
  have running2 : BootedAt 2 (two running) :=
    ((granted2.next (lift2 nativeStart rfl)).next (lift2 nativeSend rfl)).next (lift2 connectStep rfl)
  have author : Step running .agent (.base (.engine (.engine (.authorAsk 3 8)))) askedIntent :=
    liftWorld (.authorAsk _ 3 0 8 humanAsk active rfl rfl rfl rfl ⟨rfl, rfl⟩ (by decide))
      rfl trivial trivial trivial trivial
  have commitAsk : Step askedIntent .dispatch (.base (.engine (.engine (.commitAsk 3)))) asked :=
    liftWorld (.commitAsk _ 3 humanAsk active rfl rfl rfl rfl) rfl trivial trivial trivial trivial
  have answer : Step asked .dispatch (.base (.engine (.engine (.answerAsk 3)))) liveAnswered :=
    liftWorld (.answerAsk _ 3 7 0 humanAsk rfl rfl rfl) rfl trivial trivial trivial trivial
  have decideStep : Step liveAnswered .agent (.base (.engine (.engine (.workDecided 7)))) workDecided :=
    liftWorld (.decideWork _ 7 liveOwed active workDecision rfl rfl rfl ⟨rfl, rfl, rfl, rfl, rfl, rfl⟩ rfl)
      rfl trivial trivial trivial trivial
  have enqueueWork :
      Step workDecided .daemon (.base (.work (.enqueue 1 (.commit 7 workDecision)))) workQueued :=
    .base _ .daemon _ _ (.work _ .daemon _ _ (.enqueue workDecided.fleet.work 1 (.commit 7 workDecision)
      ⟨liveOwed, active, workRecord, rfl, rfl, rfl, rfl,
        ⟨rfl, rfl, rfl, rfl, Or.inl rfl, rfl, rfl, rfl, fun _ _ _ found => by cases found⟩, rfl, rfl⟩
      rfl rfl (fun _ found => by cases found)) trivial) trivial trivial
  have commitWork : Step workQueued .dispatch (.base (.work (.answer 1))) workCommitted :=
    .base _ .dispatch _ _ (.work _ .dispatch _ _ (.execute workQueued.fleet.work 1 (.commit 7 workDecision) _
      rfl rfl (.commitWork _ 7 workDecision liveOwed active workRecord rfl rfl rfl rfl
        ⟨rfl, rfl, rfl, rfl, Or.inl rfl, rfl, rfl, rfl, fun _ _ _ found => by cases found⟩ rfl rfl)) trivial)
      trivial trivial
  have committed2 : BootedAt 2 (two workCommitted) :=
    (((((running2.next (lift2 author rfl)).next (lift2 commitAsk rfl)).next (lift2 answer rfl)).next
      (lift2 decideStep rfl)).next (lift2 enqueueWork rfl)).next (lift2 commitWork rfl)
  obtain ⟨_, reservation, held, same, _, _, _, _, grant⟩ := grantWanted
  have intent : Step (two workCommitted) .daemon (.worker root 9) (startWorker (two workCommitted) 9) :=
    .worker _ root 9 _ (.engine _ _ _ _ (.workerIntent _ root 9 active workReq workBody rfl rfl (Or.inl rfl)
      (List.mem_cons_self ..) rfl rfl rfl rfl) trivial ⟨⟨0, rfl⟩, reservation, held, same, grant⟩) rfl rfl
  exact committed2.next intent

/-- R49: from the configured boot with a budget of two, the worker's first
failure leaves its run unexhausted, a fresh attempt of the same request is
issued after the backoff, and its failure exhausts the run. -/
theorem configuredBootWorkerRetry :
    BootedAt 2 firstFailed ∧ firstFailed.fleet.engine.failures 9 = some .firstTurnTimedOut ∧
    ¬ firstFailed.workerRunExhausted (0, workReq) ∧
    BootedAt 2 retried ∧
    retried.fleet.engine.world.daemon.workerTickets 10 = some ⟨root, workReq, workBody, 10, 0⟩ ∧
    BootedAt 2 secondFailed ∧ secondFailed.fleet.engine.failures 10 = some .firstTurnTimedOut ∧
    secondFailed.workerRunExhausted (0, workReq) := by
  obtain ⟨_, reservation, held, same, _, _, _, _, grant⟩ := grantWanted
  have send1 : Step (startWorker (two workCommitted) 9) .daemon (.send 9)
      (sendWorker (startWorker (two workCommitted) 9) 9) :=
    .send _ 9 ⟨root, .worker, 1⟩ _ ⟨rfl, rfl, rfl⟩ (.engine _ _ _ _ (.engine _ _ _ _
      (.sendStart _ 9 ⟨root, .worker, .pending⟩ active rfl rfl rfl rfl) rfl) trivial ⟨0, rfl⟩)
  have fail1 : Step (tickOnce (sendWorker (startWorker (two workCommitted) 9) 9)) .daemon (.timeout 9) firstFailed :=
    .timeout _ 9 ⟨root, .worker, 1⟩ ⟨rfl, rfl, rfl⟩ (by decide)
  have first : BootedAt 2 firstFailed :=
    ((bootWorkerStarted.next send1).next (.tick _)).next fail1
  have tickets : (tickOnce firstFailed).fleet.engine.world.daemon.workerTickets =
      put (fun _ => none) 9 (some ⟨root, workReq, workBody, 9, 0⟩) := rfl
  have settled : ∀ other turn, (tickOnce firstFailed).fleet.engine.world.daemon.workerTickets other = some turn →
      turn.key = root → turn.request = workReq → (tickOnce firstFailed).fleet.engine.failures other ≠ none := by
    intro other turn found _ _
    by_cases nine : other = 9
    · subst nine
      exact fun h => absurd h (by decide)
    · rw [tickets] at found
      simp [put, nine] at found
  have v7 : V7.Step (tickOnce firstFailed).fleet.engine .daemon (.retryWorker root workReq 10) _ :=
    .retryWorker _ root workReq 10 active workBody rfl rfl (Or.inl rfl) (List.mem_cons_self ..) rfl rfl
      ⟨9, ⟨root, workReq, workBody, 9, 0⟩, rfl, rfl, rfl, rfl⟩ settled rfl
  have retryStep : Step (tickOnce firstFailed) .daemon (.retryWorker root workReq 10) retried :=
    .retryWorker _ root workReq 10 _ (.engine _ _ _ _ v7 trivial ⟨⟨0, rfl⟩, reservation, held, same, grant⟩)
      ⟨⟨⟨root, workReq, workBody, 10, 0⟩, rfl, rfl, rfl⟩, by unfold State.workerRunExhausted; decide,
        by decide⟩ rfl rfl
  have retried2 : BootedAt 2 retried := (first.next (.tick _)).next retryStep
  have send2 : Step retried .daemon (.send 10) (sendWorker retried 10) :=
    .send _ 10 ⟨root, .worker, 3⟩ _ ⟨rfl, rfl, rfl⟩ (.engine _ _ _ _ (.engine _ _ _ _
      (.sendStart _ 10 ⟨root, .worker, .pending⟩ active rfl rfl rfl rfl) rfl) trivial ⟨0, rfl⟩)
  have fail2 : Step (tickOnce (sendWorker retried 10)) .daemon (.timeout 10) secondFailed :=
    .timeout _ 10 ⟨root, .worker, 3⟩ ⟨rfl, rfl, rfl⟩ (by decide)
  have second : BootedAt 2 secondFailed := ((retried2.next send2).next (.tick _)).next fail2
  exact ⟨first, rfl, by unfold State.workerRunExhausted; decide, retried2, rfl, second, rfl,
    by unfold State.workerRunExhausted; decide⟩

#print axioms configuredBootWorkerRetry

/-- R50: "A failed or unproductive exit is recorded in Dispatch", with no
launch availability. On the configured boot run, Dispatch records the worker's
first failure, before its budget runs out, with its run, role, cause and
request; the run stays unexhausted and no world fact or obligation changes.
A root architect's first turn times out and Dispatch records that failure
the same way. -/
theorem failureRecordedWithoutLaunch :
    (∃ recorded, Step firstFailed .dispatch (.base (.engine (.recordFailure 9))) recorded ∧
      recorded.fleet.engine.failureRecords 9 = some ⟨root, .worker, .firstTurnTimedOut, some workReq⟩ ∧
      ¬ recorded.workerRunExhausted (0, workReq) ∧
      recorded.fleet.engine.world = firstFailed.fleet.engine.world ∧
      recorded.fleet.engine.owed = firstFailed.fleet.engine.owed) ∧
    ∃ timedOut recorded, Reachable timedOut ∧
      timedOut.fleet.engine.failures 8 = some .firstTurnTimedOut ∧
      Step timedOut .dispatch (.base (.engine (.recordFailure 8))) recorded ∧
      recorded.fleet.engine.failureRecords 8 = some ⟨root, .architect, .firstTurnTimedOut, none⟩ := by
  refine ⟨⟨_, .base _ .dispatch _ _ (.engine _ _ _ _ (.recordFailure _ 9 ⟨root, .worker, .ended⟩
      .firstTurnTimedOut rfl rfl rfl) trivial trivial) trivial trivial, rfl,
      by unfold State.workerRunExhausted; decide, rfl, rfl⟩, ?_⟩
  refine ⟨timeOut (tickOnce sent) 8 clock, _, ?_, rfl,
    .base _ .dispatch _ _ (.engine _ _ _ _ (.recordFailure _ 8 ⟨root, .architect, .ended⟩
      .firstTurnTimedOut rfl rfl rfl) trivial trivial) trivial trivial, rfl⟩
  exact .next (.next (.next (.next reachedGranted nativeStart) nativeSend) (.tick _))
    (.timeout _ 8 clock ⟨rfl, rfl, rfl⟩ (by decide))

#print axioms failureRecordedWithoutLaunch

/-- The state after the daemon receives a worker attempt's ready frame: the
attempt runs and its first turn is dispatched. -/
private def connectWorker (s : State) (id : SessionId) (ticket : StartClock) : State :=
  let w := s.fleet.engine.world
  let a : Attempt := ⟨root, .worker, .pending⟩
  { s with
    fleet := { s.fleet with engine := { s.fleet.engine with world := { w with daemon := { w.daemon with
      attempts := put w.daemon.attempts id (some { a with phase := .running })
      architectAuthority := if a.role = .architect then put w.daemon.architectAuthority a.key (some id)
        else w.daemon.architectAuthority
      workerOutbox := w.daemon.emitWorkerTurn id a.role } } } }
    results := put s.results id (some (.running s.now))
    deliveries := fun (key, reader) =>
      if reader = id ∧ ticket.role = .architect ∧ key.parent = ticket.key ∧
          (s.fleet.engine.owed key).isSome then some () else s.deliveries (key, reader) }

private def lostSent : State := sendWorker (startWorker (two workCommitted) 9) 9
private def lostConnected : State := connectWorker lostSent 9 ⟨root, .worker, 1⟩
private def lostReported : State := { lostConnected with exits := put lostConnected.exits 9 (some .lost) }
private def lostFailed : State :=
  { lostReported with fleet := lostReported.afterFailure 9 ⟨root, .worker, lostReported.now⟩ .processLost }
private def lostRetried : State := startWorker (tickOnce lostFailed) 10
private def lostRetrySent : State := sendWorker lostRetried 10
private def lostRetryConnected : State := connectWorker lostRetrySent 10 ⟨root, .worker, 2⟩

/-- R49 and `OncePerAction`: from the configured boot, worker 9 connects (its
request's one logical execution), its process is lost after that receipt and
fails, and after the backoff a fresh attempt 10 of the same request connects.
Attempt 10's first turn is its own exact receipt, but not a second execution
of the request. -/
theorem retryAfterLostProcessIsNotSecondExecution :
    BootedAt 2 lostRetryConnected ∧
    lostSent.fleet.engine.world.requestExecutedAt lostConnected.fleet.engine.world 0 workReq ∧
    lostSent.fleet.engine.world.attemptDispatchAt lostConnected.fleet.engine.world 0 workReq 9 ∧
    lostFailed.fleet.engine.failures 9 = some .processLost ∧
    lostRetrySent.fleet.engine.world.attemptDispatchAt lostRetryConnected.fleet.engine.world 0 workReq 10 ∧
    ¬ lostRetrySent.fleet.engine.world.requestExecutedAt lostRetryConnected.fleet.engine.world 0 workReq := by
  obtain ⟨_, reservation, held, same, _, _, _, _, grant⟩ := grantWanted
  have send1 : Step (startWorker (two workCommitted) 9) .daemon (.send 9) lostSent :=
    .send _ 9 ⟨root, .worker, 1⟩ _ ⟨rfl, rfl, rfl⟩ (.engine _ _ _ _ (.engine _ _ _ _
      (.sendStart _ 9 ⟨root, .worker, .pending⟩ active rfl rfl rfl rfl) rfl) trivial ⟨0, rfl⟩)
  have connect9 : Step lostSent .daemon (.connected 9) lostConnected :=
    .connected _ 9 ⟨root, .worker, 1⟩ _ ⟨rfl, rfl, rfl⟩ rfl (.engine _ _ _ _ (.engine _ _ _ _
      (.receiveRunning _ 9 ⟨root, .worker, .pending⟩ active rfl rfl rfl rfl rfl) rfl) trivial trivial)
  have exit9 : Step lostConnected .daemon (.processExit 9 .lost) lostReported :=
    .processExit _ 9 .lost ⟨root, .worker, .running⟩ rfl rfl rfl
  have lost9 : Step lostReported .daemon (.processLost 9) lostFailed :=
    .processLost _ 9 ⟨root, .worker, .running⟩ rfl rfl rfl
  have tickets : (tickOnce lostFailed).fleet.engine.world.daemon.workerTickets =
      put (fun _ => none) 9 (some ⟨root, workReq, workBody, 9, 0⟩) := rfl
  have settled : ∀ other turn, (tickOnce lostFailed).fleet.engine.world.daemon.workerTickets other = some turn →
      turn.key = root → turn.request = workReq → (tickOnce lostFailed).fleet.engine.failures other ≠ none := by
    intro other turn found _ _
    by_cases nine : other = 9
    · subst nine
      exact fun h => absurd h (by decide)
    · rw [tickets] at found
      simp [put, nine] at found
  have v7 : V7.Step (tickOnce lostFailed).fleet.engine .daemon (.retryWorker root workReq 10) _ :=
    .retryWorker _ root workReq 10 active workBody rfl rfl (Or.inl rfl) (List.mem_cons_self ..) rfl rfl
      ⟨9, ⟨root, workReq, workBody, 9, 0⟩, rfl, rfl, rfl, rfl⟩ settled rfl
  have retry : Step (tickOnce lostFailed) .daemon (.retryWorker root workReq 10) lostRetried :=
    .retryWorker _ root workReq 10 _ (.engine _ _ _ _ v7 trivial ⟨⟨0, rfl⟩, reservation, held, same, grant⟩)
      ⟨⟨⟨root, workReq, workBody, 10, 0⟩, rfl, rfl, rfl⟩, by unfold State.workerRunExhausted; decide,
        by decide⟩ rfl rfl
  have send2 : Step lostRetried .daemon (.send 10) lostRetrySent :=
    .send _ 10 ⟨root, .worker, 2⟩ _ ⟨rfl, rfl, rfl⟩ (.engine _ _ _ _ (.engine _ _ _ _
      (.sendStart _ 10 ⟨root, .worker, .pending⟩ active rfl rfl rfl rfl) rfl) trivial ⟨0, rfl⟩)
  have connect10 : Step lostRetrySent .daemon (.connected 10) lostRetryConnected :=
    .connected _ 10 ⟨root, .worker, 2⟩ _ ⟨rfl, rfl, rfl⟩ rfl (.engine _ _ _ _ (.engine _ _ _ _
      (.receiveRunning _ 10 ⟨root, .worker, .pending⟩ active rfl rfl rfl rfl rfl) rfl) trivial trivial)
  refine ⟨(((((((bootWorkerStarted.next send1).next connect9).next exit9).next lost9).next (.tick _)).next
      retry).next send2).next connect10,
    ⟨⟨⟨root, workReq, workBody, 9, 0⟩, rfl, rfl, rfl⟩, fun _ member => by cases member⟩,
    ⟨⟨root, workReq, workBody, 9, 0⟩, rfl, rfl, rfl, rfl⟩, rfl,
    ⟨⟨root, workReq, workBody, 10, 0⟩, rfl, rfl, rfl, rfl⟩, ?_⟩
  rintro ⟨_, never⟩
  exact never ⟨root, workReq, workBody, 9, 0⟩ (List.mem_cons_self ..) ⟨rfl, rfl⟩

#print axioms retryAfterLostProcessIsNotSecondExecution

theorem waitSlotRetentionControl :
    Reachable declared ∧
    MoveWith .original declared .daemon (.base (.engine (.engine (.acceptPersonWait 0)))) waits ∧
    waits.fleet.engine.world.daemon.slots = [0] ∧
    ∃ t, MoveWith .releasesSlotOnWait declared .daemon (.base (.engine (.engine (.acceptPersonWait 0)))) t ∧
      t.fleet.engine.world.openPersonWait root ∧ t.fleet.engine.world.daemon.slots = [] :=
  ⟨reachedDeclared, .native waitStep, rfl, _, .releasesSlotOnWait _ _ 0 rfl waitStep,
    ⟨3, humanAsk, rfl, rfl, rfl, rfl⟩, rfl⟩

private theorem aloneNoArchitect : ¬ LiveOrReplacing alone.fleet.engine.world root := by
  rintro ⟨id, a, found, _, _, phase⟩
  change (if id = 8 then some (⟨root, .architect, .ended⟩ : Attempt)
    else if id = 8 then some ⟨root, .architect, .running⟩
    else if id = 8 then some ⟨root, .architect, .pending⟩ else none) = some a at found
  by_cases same : id = 8
  · have eq : (⟨root, .architect, .ended⟩ : Attempt) = a := Option.some.inj (by simpa [same] using found)
    subst a
    rcases phase with h | h <;> cases h
  · simp [same] at found

theorem replacementDuringPersonSilenceControl :
    Reachable alone ∧ (∀ t, ¬ MoveWith .original alone .daemon (.start root 9) t) ∧
    ∃ t, MoveWith .replacesPersonWait alone .daemon (.start root 9) t ∧
      t.fleet.engine.world.openPersonWait root ∧
      t.fleet.engine.world.daemon.attempts 9 = some ⟨root, .architect, .pending⟩ := by
  have openAsk : alone.fleet.engine.world.openPersonWait root := ⟨3, humanAsk, rfl, rfl, rfl, rfl⟩
  have reservedSlot : alone.fleet.hasAdmittedSlot root :=
    ⟨_, List.mem_cons_self .., rfl, Or.inr ⟨⟨0, 2⟩, rfl⟩⟩
  exact ⟨.next (.next reachedDeclared waitStep) aloneStep,
    fun _ moved => personWaitSuppressesArchitectStart openAsk (originalStep moved),
    _, .replacesPersonWait _ root 9 rfl openAsk ⟨active, rfl, rfl, Or.inl rfl⟩ reservedSlot
      ⟨0, rfl⟩ aloneNoArchitect rfl (Nat.le_refl 0) rfl rfl, openAsk, rfl⟩

private def wakeEvent : Event := .base (.engine (.engine (.wakePersonWait 0)))

def Run.wakeFair {variant : Variant} (run : Run variant) : Prop :=
  ∀ n, (∀ m ≥ n, ∃ t, MoveWith variant (run.state m) .daemon wakeEvent t) →
    ∃ m ≥ n, run.event m = wakeEvent

theorem answeredWaitWithoutArchitectControl :
    Reachable answered ∧ ¬ LiveOrReplacing answered.fleet.engine.world root ∧
    (∃ awake, MoveWith .original answered .daemon wakeEvent awake ∧
      awake.fleet.admission.wanted root) ∧
    ∃ mutant : Run .dropsWake, mutant.state 0 = answered ∧ mutant.wakeFair ∧
      ∀ n, (mutant.state n).fleet.engine.world.daemon.personWaits 0 = some 3 := by
  have reached := Reachable.next (.next (.next reachedDeclared waitStep) aloneStep) answerStep
  have ready : answered.wakeReady 0 := ⟨3, humanAsk, active, rfl, rfl, rfl, rfl, rfl, Or.inl rfl⟩
  have held : answered.fleet.hasAdmittedSlot root :=
    ⟨_, List.mem_cons_self .., rfl, Or.inr ⟨⟨0, 2⟩, rfl⟩⟩
  obtain ⟨awake, woke, wanted, _⟩ := answeredWaitWithNoArchitectEnablesRestart answered root ready
    ⟨active, rfl, rfl, Or.inl rfl⟩ held aloneNoArchitect
  let broken : Run .dropsWake := {
    state _ := answered
    owner _ := .daemon
    event _ := wakeEvent
    valid _ := .dropsWake _ _ 0 rfl woke }
  exact ⟨reached, aloneNoArchitect, ⟨awake, .native woke, wanted⟩, broken, rfl,
    fun n _ => ⟨n, Nat.le_refl _, rfl⟩, fun _ => rfl⟩

/-- The architect leaves while its ask is open, then the answer precedes the
wait's registration. -/
private def departedDeclared : State := withWorld declared { declared.fleet.engine.world with
  daemon := { declared.fleet.engine.world.daemon with
    attempts := put declared.fleet.engine.world.daemon.attempts 8 (some ⟨root, .architect, .ended⟩) } }
private def earlyAnswer := withWorld departedDeclared { departedDeclared.fleet.engine.world with
  dispatch := answered.fleet.engine.world.dispatch }

theorem earlyPersonAnswerIsReconciled :
    Fleet.Path (MoveWith .original) declared answered ∧
    Step departedDeclared .dispatch (.base (.engine (.engine (.answerAsk 3)))) earlyAnswer ∧
    earlyAnswer.fleet.engine.world.daemon.personWaits 0 = none ∧
    Step earlyAnswer .daemon (.base (.engine (.engine (.acceptPersonWait 0)))) answered ∧
    (∃ awake, MoveWith .original answered .daemon wakeEvent awake ∧ awake.fleet.admission.wanted root) ∧
    ∃ mutant : Run .dropsWake, Fleet.Path (MoveWith .dropsWake) declared (mutant.state 0) ∧
      mutant.wakeFair ∧ ∀ n, (mutant.state n).fleet.engine.world.daemon.personWaits 0 = some 3 := by
  have depart : Step declared .daemon (.base (.engine (.engine (.attemptEnded 8)))) departedDeclared :=
    liftWorld (.endAttempt _ 8 ⟨root, .architect, .running⟩ rfl (by decide)) rfl trivial trivial trivial
      ⟨_, rfl, rfl, fun _ _ => openAskActs declared rfl rfl rfl, fun _ h => by cases h⟩
  have answer : Step departedDeclared .dispatch (.base (.engine (.engine (.answerAsk 3)))) earlyAnswer :=
    liftWorld (.answerAsk _ 3 7 0 humanAsk rfl rfl rfl) rfl trivial trivial trivial trivial
  have register : Step earlyAnswer .daemon (.base (.engine (.engine (.acceptPersonWait 0)))) answered :=
    liftWorld (.acceptPersonWait _ 0 3 rfl rfl) rfl trivial trivial trivial trivial
  have path (v : Variant) : Fleet.Path (MoveWith v) declared answered :=
    .next (.next (.next .initial (.native depart)) (.native answer)) (.native register)
  obtain ⟨_, _, awake, mutant, initial, fair, stuck⟩ := answeredWaitWithoutArchitectControl
  exact ⟨path _, answer, rfl, register, awake, mutant, initial.symm ▸ path _, fair, stuck⟩

/-- R54: the running architect declares a wait whose deadline has already
come; the daemon accepts it. -/
private def declaredWait : WaitDeclaration := ⟨1, 8, root, 1, 0, [7]⟩
private def waitDeclaredState : State := withWorld running { running.fleet.engine.world with
  agents := { running.fleet.engine.world.agents with
    waitRequests := put running.fleet.engine.world.agents.waitRequests 0 (some declaredWait) } }
private def waitAcceptedState : State := withWorld waitDeclaredState { waitDeclaredState.fleet.engine.world with
  daemon := { waitDeclaredState.fleet.engine.world.daemon with
    acceptedWaits := put waitDeclaredState.fleet.engine.world.daemon.acceptedWaits 0 (some declaredWait) } }
private def waitWokenState : State := withWorld waitAcceptedState { waitAcceptedState.fleet.engine.world with
  daemon := { waitAcceptedState.fleet.engine.world.daemon with
    acceptedWaits := put waitAcceptedState.fleet.engine.world.daemon.acceptedWaits 0 none } }
private def deadlineEvent : Event := .base (.engine (.engine (.wakeDeclaredWait 0)))

private theorem reachedAcceptedWait : Reachable waitAcceptedState := by
  have declare : Step running .agent (.base (.engine (.engine (.waitDeclared 0)))) waitDeclaredState :=
    liftWorld (.declareWait _ declaredWait ⟨_, rfl, rfl, rfl⟩) rfl trivial trivial trivial trivial
  have accept : Step waitDeclaredState .daemon (.base (.engine (.engine (.waitAccepted 0)))) waitAcceptedState :=
    liftWorld (.acceptWait _ declaredWait active rfl rfl rfl (by decide : none ≠ some declaredWait))
      rfl trivial trivial trivial trivial
  exact .next (.next reachedRunning declare) accept

private theorem deadlineWakeStep : Step waitAcceptedState .daemon deadlineEvent waitWokenState :=
  liftWorld (.wakeDeclaredWait _ 0 declaredWait rfl) rfl trivial trivial trivial
    ⟨declaredWait, active, rfl, Nat.le_refl 0, rfl, rfl, Or.inl rfl⟩

def Run.deadlineWakeFair {variant : Variant} (run : Run variant) : Prop :=
  ∀ n, (∀ m ≥ n, ∃ t, MoveWith variant (run.state m) .daemon deadlineEvent t) →
    ∃ m ≥ n, run.event m = deadlineEvent

/-- R54: the original wakes the due declared wait and ends its registration
while the slot stays held; the mutant takes the same wake at every step and
keeps the registration forever. -/
theorem deadlineWakeControl :
    Reachable waitAcceptedState ∧ waitAcceptedState.declaredWakeDue 0 ∧
    MoveWith .original waitAcceptedState .daemon deadlineEvent waitWokenState ∧
    waitWokenState.fleet.engine.world.daemon.acceptedWaits 0 = none ∧
    waitWokenState.fleet.hasAdmittedSlot root ∧
    ∃ mutant : Run .dropsDeadlineWake, mutant.state 0 = waitAcceptedState ∧ mutant.deadlineWakeFair ∧
      ∀ n, (mutant.state n).fleet.engine.world.daemon.acceptedWaits 0 ≠ none := by
  let broken : Run .dropsDeadlineWake := {
    state _ := waitAcceptedState
    owner _ := .daemon
    event _ := deadlineEvent
    valid _ := .dropsDeadlineWake _ _ 0 rfl deadlineWakeStep }
  exact ⟨reachedAcceptedWait, ⟨declaredWait, active, rfl, Nat.le_refl 0, rfl, rfl, Or.inl rfl⟩,
    .native deadlineWakeStep, rfl, ⟨_, List.mem_cons_self .., rfl, Or.inr ⟨⟨0, 2⟩, rfl⟩⟩,
    broken, rfl, fun n _ => ⟨n, Nat.le_refl _, rfl⟩, fun _ cleared => by cases cleared⟩

#print axioms deadlineWakeControl

private def eventEvent : Event := .base (.engine (.engine (.waitEvent 0 1 7)))

/-- The typed event of kind 7 arrives after the wait is accepted. -/
private def factState : State := { waitAcceptedState with waitFacts := put (fun _ => none) (0, 7) (some ()) }
private def factWokenState : State := { waitWokenState with waitFacts := put (fun _ => none) (0, 7) (some ()) }

private theorem eventWakeStep : Step factState .daemon eventEvent factWokenState :=
  liftWorld (.wakeOnWaitEvent _ 0 1 7 declaredWait rfl rfl (List.mem_cons_self ..)) rfl trivial trivial trivial
    ⟨declaredWait, active, rfl, rfl, List.mem_cons_self .., rfl, rfl, rfl, Or.inl rfl⟩

/-- R54: after the wait is accepted, an event of a kind it names arrives and
wakes that exact wait in the original; the mutant takes the same wake and
keeps the registration. -/
theorem eventWakeControl :
    Reachable factState ∧ factState.declaredWaitNames 0 1 7 ∧
    MoveWith .original factState .daemon eventEvent factWokenState ∧
    factWokenState.fleet.engine.world.daemon.acceptedWaits 0 = none ∧
    MoveWith .dropsEventWake factState .daemon eventEvent factState ∧
    factState.fleet.engine.world.daemon.acceptedWaits 0 ≠ none :=
  ⟨.next reachedAcceptedWait (.waitFact _ 0 7),
    ⟨declaredWait, active, rfl, rfl, List.mem_cons_self .., rfl, rfl, rfl, Or.inl rfl⟩,
    .native eventWakeStep, rfl, .dropsEventWake _ _ 0 1 7 rfl eventWakeStep, fun cleared => by cases cleared⟩

#print axioms eventWakeControl

/-- The fact of kind 7 is already present when the wait is declared. -/
private def earlyFactState : State := { waitDeclaredState with waitFacts := put (fun _ => none) (0, 7) (some ()) }
private def earlyAcceptedState : State := { waitAcceptedState with waitFacts := put (fun _ => none) (0, 7) (some ()) }

/-- A newer wait (identifier 2) supersedes identifier 1 on the same issue. -/
private def newerWait : WaitDeclaration := ⟨2, 8, root, 1, 0, [7]⟩
private def supersededState : State := withWorld factState { factState.fleet.engine.world with
  daemon := { factState.fleet.engine.world.daemon with
    acceptedWaits := put factState.fleet.engine.world.daemon.acceptedWaits 0 (some newerWait) } }

/-- R54: "The daemon registers that wait before testing current state": a
fact that arrived before the wait was accepted wakes it once it is accepted.
"A wake for a superseded identifier changes nothing": once a newer wait is
accepted, no step wakes the old identifier, while the newer one can wake. -/
theorem declaredWaitWakeCases :
    Step waitDeclaredState .daemon (.waitFact 0 7) earlyFactState ∧
    Step earlyFactState .daemon (.base (.engine (.engine (.waitAccepted 0)))) earlyAcceptedState ∧
    (∃ t, Step earlyAcceptedState .daemon eventEvent t) ∧
    (∀ t, ¬ Step supersededState .daemon (.base (.engine (.engine (.waitEvent 0 1 7)))) t) ∧
    (∃ t, Step supersededState .daemon (.base (.engine (.engine (.waitEvent 0 2 7)))) t) := by
  refine ⟨.waitFact _ 0 7, ?_, ⟨_, liftWorld (.wakeOnWaitEvent _ 0 1 7 declaredWait rfl rfl
      (List.mem_cons_self ..)) rfl trivial trivial trivial
      ⟨declaredWait, active, rfl, rfl, List.mem_cons_self .., rfl, rfl, rfl, Or.inl rfl⟩⟩, ?_,
    ⟨_, liftWorld (.wakeOnWaitEvent _ 0 2 7 newerWait rfl rfl (List.mem_cons_self ..)) rfl trivial trivial trivial
      ⟨newerWait, active, rfl, rfl, List.mem_cons_self .., rfl, rfl, rfl, Or.inl rfl⟩⟩⟩
  · exact liftWorld (.acceptWait _ declaredWait active rfl rfl rfl (by decide : none ≠ some declaredWait))
      rfl trivial trivial trivial trivial
  · intro t step
    cases step with
    | base _ _ _ _ _ guard =>
      obtain ⟨w, _, accepted, same, _⟩ := guard
      have current : supersededState.fleet.engine.world.daemon.acceptedWaits 0 = some newerWait := rfl
      rw [current] at accepted
      cases accepted
      exact absurd same (by decide)

#print axioms declaredWaitWakeCases

private def releasing : State :=
  { pending with fleet := { pending.fleet with release := .active 1 }, releaseActor := some (.operator 4) }
private def completedRelease : State :=
  { pending with fleet := { pending.fleet with release := .ready 1 } }
private def releaseSent : State :=
  { sent with fleet := { sent.fleet with release := .ready 1 } }

theorem releaseDrainControl :
    Step pending .daemon (.beginRelease 1) releasing ∧
    Step releasing .daemon (.finishRelease 1) completedRelease ∧
    (∀ t, ¬ Step completedRelease .daemon (.beginRelease 2) t) ∧
    Step completedRelease .daemon (.send 8) releaseSent ∧
    ∃ t, Step releaseSent .daemon (.beginRelease 2) t := by
  have begin : Step pending .daemon (.beginRelease 1) releasing :=
    .beginRelease _ _ (.operator 4) _ (Or.inr (Or.inl rfl)) (.releaseBegan _ 0 1 rfl (by decide))
  have complete : Step releasing .daemon (.finishRelease 1) completedRelease :=
    .finishRelease _ _ (.operator 4) _ rfl (.releaseFinished _ _ rfl)
  have owed : completedRelease.unsentStartOwed :=
    Or.inl ⟨8, clock, ⟨rfl, rfl, rfl⟩, rfl, active, rfl, rfl, Or.inl rfl⟩
  have send : Step completedRelease .daemon (.send 8) releaseSent :=
    .send _ _ clock _ ⟨rfl, rfl, rfl⟩ (.engine _ _ _ _
      (.engine _ _ _ _ (.sendStart _ 8 ⟨root, .architect, .pending⟩ active rfl rfl rfl rfl) rfl)
      trivial ⟨1, rfl⟩)
  refine ⟨begin, complete, fun _ => releaseCanPauseOnlyAfterOwedStartsAreSent rfl (by decide : 0 < 1) rfl owed,
    send, daemonCanPauseAfterDraining releaseSent 1 2 (.operator 4) rfl (by decide) ?_⟩
  intro unpaid
  rcases unpaid with pending | architect | worker | retry
  · obtain ⟨id, ticket, known, notSent, _⟩ := pending
    have registered := known.1
    change (if id = 8 then some clock else none) = some ticket at registered
    by_cases same : id = 8
    · subst id
      cases notSent
    · simp [same] at registered
  · obtain ⟨key, _, wanted, notStarted, _⟩ := architect
    obtain ⟨_, r, member, same, _⟩ := wanted
    change r ∈ [_] at member
    simp only [List.mem_singleton] at member
    subst r
    have eq : root = key := same
    subst key
    exact notStarted ⟨8, ⟨root, .architect, .pending⟩, rfl, rfl, rfl, Or.inr rfl⟩
  · obtain ⟨_, _, _, _, _, _, impossible, _⟩ := worker
    cases impossible
  · obtain ⟨_, _, _, _, _, _, ⟨_, _, found, _⟩, _⟩ := retry
    cases found

private theorem reserveGuard {s t : State} {id : Nat}
    (step : Step s .daemon (.base (.admission (.reserve id))) t) :
    s.fleet.occupied.length < s.fleet.engine.capacity ∧
      ∃ i x route, s.fleet.admission.candidate i x route := by
  have move := Fleet.stepProjectsAdmission (projectsFleet step)
  have readGuard {a b : Admission.State} {p : Part}
      (m : Admission.Step a p (.reserve id) b) :
      a.occupied.length < a.capacity ∧ ∃ i x route, a.candidate i x route := by
    cases m
    exact ⟨by assumption, _, _, _, by assumption⟩
  exact readGuard move

private def todoIssue : Issue := { row := ⟨.todo, true, ⟨1, 0⟩⟩ }
private def eligibilityBlocked : State := { start eligible with fleet := {
  eligible with eligibility := put eligible.eligibility 0 (some ⟨todoIssue.row.basis, false⟩) } }

theorem staleBlockerVerdictControl :
    Reachable eligibilityBlocked ∧
    (∀ t, ¬ MoveWith .original eligibilityBlocked .daemon (.base (.admission (.reserve 3))) t) ∧
    ∃ t, MoveWith .ignoresBlockerVerdict eligibilityBlocked .daemon (.base (.admission (.reserve 3))) t ∧
      t.fleet.engine.world.daemon.slots = [0] ∧
      t.fleet.eligibility 0 = some ⟨todoIssue.row.basis, false⟩ := by
  have ready := Reachable.next (Reachable.next (.initial 1)
    (Step.base (start empty) .dispatch _ created createStep trivial trivial))
    (Step.base (start created) .dispatch _ eligible eligibilityStep trivial trivial)
  have invalidate : Step (start eligible) .dispatch (.base (.admission (.eligibility 0))) eligibilityBlocked :=
    .base _ _ _ _ (.admission _ _ _ _ (.eligibility _ 0 todoIssue false rfl) trivial) trivial trivial
  refine ⟨.next ready invalidate, ?_, _, .staleVerdict _ 0 3 todoIssue rfl rfl rfl rfl rfl
    (by simp [eligibilityBlocked, start, eligible, created, empty]) (by decide : 0 < 1) rfl, rfl, rfl⟩
  intro t step
  obtain ⟨_, i, x, route, candidate⟩ := reserveGuard (originalStep step)
  obtain ⟨found, _, verdict⟩ := candidate.1
  change (if i = 0 then some todoIssue else none) = some x at found
  by_cases same : i = 0
  · subst i
    have equal : todoIssue = x := Option.some.inj found
    subst x
    cases verdict
  · simp [same] at found

private def secondTodo : State := withWorld (start reserved) { reserved.engine.world with
  dispatch := reserved.engine.world.dispatch.createIssue 1 none todoIssue.row }
private def secondEligible : State := { secondTodo with fleet := { secondTodo.fleet with
  eligibility := put secondTodo.fleet.eligibility 1 (some ⟨todoIssue.row.basis, true⟩) } }

theorem lastSlotCannotBeSpentTwiceControl :
    Reachable secondEligible ∧
    (∀ t, ¬ MoveWith .original secondEligible .daemon (.base (.admission (.reserve 4))) t) ∧
    (∃ t, MoveWith .original secondEligible .dispatch (.base (.admission (.reply 3))) t ∧
      t.fleet.grantReplies 3 = some (.committed ⟨0, 2⟩) ∧ t.fleet.occupied.length = 1) ∧
    ∃ t answered, MoveWith .oversubscribes secondEligible .daemon (.base (.admission (.reserve 4))) t ∧
      Fleet.Path (MoveWith .oversubscribes) t answered ∧
      answered.fleet.grantReplies 3 = some (.committed ⟨0, 2⟩) ∧
      answered.fleet.grantReplies 4 = some (.committed ⟨0, 2⟩) ∧
      answered.fleet.engine.capacity < answered.fleet.occupied.length := by
  have createSecond : Step (start reserved) .dispatch (.base (.engine (.engine (.create 1)))) secondTodo :=
    liftWorld (.create _ 1 none todoIssue.row rfl rfl) rfl trivial trivial trivial trivial
  have publish : Step secondTodo .dispatch (.base (.admission (.eligibility 1))) secondEligible :=
    .base _ _ _ _ (.admission _ _ _ _ (.eligibility _ 1 todoIssue true rfl) trivial) trivial trivial
  have candidate : secondEligible.fleet.admission.candidate 1 todoIssue .needsGrant := by
    refine ⟨⟨rfl, rfl, rfl⟩, rfl, ?_⟩
    intro r held
    change r ∈ [_] at held
    simp only [List.mem_singleton] at held
    subst r
    decide
  have first : ∀ j x route, secondEligible.fleet.admission.candidate j x route →
      secondEligible.fleet.admission.precedesOrTies 1 .needsGrant j route := by
    intro j x route competing
    have found := competing.1.1
    change (if j = 1 then some todoIssue else if j = 0 then some todoIssue else none) = some x at found
    by_cases one : j = 1
    · subst j
      have same : todoIssue = x := Option.some.inj found
      subst x
      cases route
      · exact Admission.State.precedesSelf _ _ _
      · rcases competing.2.1 with h | h | h | h <;> cases h
    · by_cases zero : j = 0
      · subst j
        exact ((competing.2.2 _ (List.mem_cons_self ..)) rfl).elim
      · simp [one, zero] at found
  let left : Admission.Reservation := ⟨3, root, todoIssue.row.basis, .needsGrant⟩
  let right : Admission.Reservation := ⟨4, ⟨1, 0⟩, todoIssue.row.basis, .needsGrant⟩
  let occupied : State := { secondEligible with fleet := { secondEligible.fleet with
    occupied := right :: secondEligible.fleet.occupied
    grants := put secondEligible.fleet.grants 4 (some right)
    engine := { secondEligible.fleet.engine with world := { secondEligible.fleet.engine.world with daemon := {
      secondEligible.fleet.engine.world.daemon with slots := 1 :: secondEligible.fleet.engine.world.daemon.slots } } } } }
  let reply := fun (a : State) (r : Admission.Reservation) =>
    a.afterBase (.admission (.reply r.id)) (a.fleet.applyAdmission { a.fleet.admission with
      world := (a.fleet.admission.answer r).2
      replies := put a.fleet.grantReplies r.id (some (a.fleet.admission.answer r).1) })
  have grant (a : State) (r : Admission.Reservation) (sent : a.fleet.grants r.id = some r)
      (route : r.route = .needsGrant) (unanswered : a.fleet.grantReplies r.id = none) :
      Step a .dispatch (.base (.admission (.reply r.id))) (reply a r) :=
    .base _ _ _ _ (.admission _ _ _ _ (.answer _ r.id r sent route unanswered) trivial) trivial trivial
  have oversell : MoveWith .oversubscribes secondEligible .daemon (.base (.admission (.reserve 4))) occupied :=
    .oversubscribes _ 1 4 todoIssue rfl candidate rfl first
  exact ⟨.next (.next reachedReserved createSecond) publish,
    fun _ step => (by decide : ¬ 1 < 1) (reserveGuard (originalStep step)).1,
    ⟨_, .native (grant secondEligible left rfl rfl rfl), rfl, rfl⟩, _, _, oversell,
    .next (.next .initial (.native (grant occupied left rfl rfl rfl)))
      (.native (grant (reply occupied left) right rfl rfl rfl)), rfl, rfl, by decide⟩

private def parkedRow : Issue := { todoIssue with
  row := todoIssue.row.edit .backlog true
  stopped := some ⟨root, .controller, 1⟩ }
private noncomputable def stoppedReserved : State :=
  withWorld (start reserved) (reserved.engine.world.stopFamily root todoIssue .controller)

theorem stopRacingReservationControl :
    Reachable stoppedReserved ∧
    (∃ free, MoveWith .original stoppedReserved .daemon (.base (.admission (.release 3))) free ∧
      free.fleet.occupied = []) ∧
    MoveWith .losesStopRelease stoppedReserved .daemon (.base (.admission (.release 3))) stoppedReserved ∧
    stoppedReserved.fleet.occupied.length = 1 := by
  have stop : Step (start reserved) .dispatch (.base (.admission (.stopWaiting 0))) stoppedReserved :=
    .base _ _ _ _ (.admission _ _ _ _ (.stopWaiting _ 0 todoIssue .controller rfl rfl trivial)
      trivial) trivial trivial
  let held : Admission.Reservation := ⟨3, root, todoIssue.row.basis, .needsGrant⟩
  have release := Admission.Step.release stoppedReserved.fleet.admission held (List.mem_cons_self ..)
    (Or.inr ⟨parkedRow, rfl, Or.inr (Or.inr (Or.inl rfl))⟩)
  have actual := Step.base stoppedReserved .daemon (.admission (.release 3)) _
    (.admission _ _ _ _ release trivial) trivial trivial
  exact ⟨.next reachedReserved stop, ⟨_, .native actual, rfl⟩,
    .losesStopRelease _ _ _ rfl actual, rfl⟩

private theorem pauseRecordsActor {s t : State} {episode : Nat}
    (step : Step s .daemon (.beginRelease episode) t) :
    t.fleet.release = .active episode ∧ ∃ actor, t.releaseActor = some actor := by
  cases step
  have phase {s t : Fleet.State} (step : Fleet.Step s .daemon (.releaseBegan episode) t) :
      t.release = .active episode := by cases step; rfl
  exact ⟨phase (by assumption), _, rfl⟩

theorem staleReleaseReopenControl :
    ∃ s, Step releaseSent .daemon (.beginRelease 2) s ∧
      (∀ t, ¬ MoveWith .original s .daemon (.finishRelease 1) t) ∧
      (∃ okay, MoveWith .original s .daemon (.finishRelease 2) okay ∧ okay.fleet.release = .ready 2) ∧
      ∃ faulty, MoveWith .staleReleaseCompletion s .daemon (.finishRelease 1) faulty ∧
        faulty.fleet.release = .ready 1 := by
  obtain ⟨s, pause⟩ := releaseDrainControl.2.2.2.2
  obtain ⟨phase, actor, recorded⟩ := pauseRecordsActor pause
  refine ⟨s, pause, ?_, ⟨_, .native (.finishRelease _ 2 actor _ recorded (.releaseFinished _ _ phase)), rfl⟩,
    _, .staleReleaseCompletion _ 1 2 actor rfl phase recorded (by decide), rfl⟩
  intro t faulty
  have step := originalStep faulty
  cases step
  exact Fleet.staleReleaseCannotReopen phase (by decide : 1 ≠ 2) (by assumption)

end Engine.V7.TimedFleet.Audit

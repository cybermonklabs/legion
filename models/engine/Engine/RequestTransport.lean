import Engine.FleetRuleControls

namespace Engine.V7.RequestTransport

open Engine.V6

inductive Variant where
  | original | removesRetryContract | dropsTimedOutRetry
  deriving DecidableEq

inductive Event where
  | publish (id : Nat) | lose (id : Nat) | receive (id : Nat) | retry (id : Nat)
  | silence (id : Nat)
  | replay (id : Nat) (reply : WorkReply)

/-- One request already submitted in the shared work outbox. The sender's
    receipt is separate from Dispatch's durable answer and from the wire. -/
structure Cursor where
  id : Nat
  wire : Option WorkReply := none
  receipt : Option WorkReply := none
  timedOut : Bool := false
  retained : Option WorkReply := none

def Cursor.retryValid (c : Cursor) (id : Nat) : Prop :=
  c.receipt = none ∧ c.timedOut = true ∧ id = c.id

inductive Step (v : Variant) (fleet : TimedFleet.State) : Cursor → Part → Event → Cursor → Prop where
  | publish (c : Cursor) (duty : DispatchDuty) (reply : WorkReply)
      (pending : fleet.fleet.workRequests c.id = some duty)
      (durable : fleet.fleet.workReplies c.id = some reply) (quiet : c.wire = none)
      (unseen : c.receipt = none) (outstanding : c.timedOut = false) :
      Step v fleet c .dispatch (.publish c.id) { c with wire := some reply }
  | replay (c : Cursor) (duty : DispatchDuty) (reply : WorkReply)
      (pending : fleet.fleet.workRequests c.id = some duty)
      (durable : fleet.fleet.workReplies c.id = some reply) (retained : c.retained = some reply)
      (quiet : c.wire = none) (unseen : c.receipt = none) (expired : c.timedOut = true) :
      Step v fleet c .dispatch (.replay c.id reply) { c with wire := some reply }
  | lose (c : Cursor) (reply : WorkReply) (sent : c.wire = some reply) (unseen : c.receipt = none) :
      Step v fleet c .daemon (.lose c.id) { c with wire := none, timedOut := true, retained := some reply }
  | silence (c : Cursor) (duty : DispatchDuty) (pending : fleet.fleet.workRequests c.id = some duty)
      (quiet : c.wire = none) (unseen : c.receipt = none) (notExpired : c.timedOut = false) :
      Step v fleet c .daemon (.silence c.id) { c with timedOut := true }
  | receive (c : Cursor) (reply : WorkReply) (sent : c.wire = some reply) (unseen : c.receipt = none) :
      Step v fleet c .daemon (.receive c.id) {
        c with wire := none, receipt := some reply, timedOut := false, retained := none }
  | retry (c : Cursor) (id : Nat) (duty : DispatchDuty) (pending : fleet.fleet.workRequests c.id = some duty)
      (allowed : (c.retryValid id ∧ v ≠ .dropsTimedOutRetry) ∨ v = .removesRetryContract ∧
        (c.receipt = some .preconditionFailed ∧ id = c.id ∨ c.timedOut = true ∧ id ≠ c.id)) :
      Step v fleet c .daemon (.retry id) { c with timedOut := false }

theorem originalRetryUsesUnansweredSameId {fleet c next id p}
    (move : Step .original fleet c p (.retry id) next) : c.retryValid id := by
  cases move with
  | retry _ _ _ allowed => exact (allowed.resolve_right (by simp)).1

private def issue : Issue := { row := ⟨.in_progress, true, ⟨2, 0⟩⟩ }
private def report : AuthoredReport := ⟨⟨0, 0⟩, 2, 3, .workReady, 0, ⟨0, 1⟩, 9⟩
private def source : TimedFleet.State := { fleet := { engine := { world := {
  dispatch := {
    issues := put (fun _ => none) 0 (some issue)
    work := fun i => if i = 0 then put (fun _ => none) ⟨0, 1⟩ (some ⟨1, 2⟩) else fun _ => none }
  daemon := { attempts := put (fun _ => none) 2 (some ⟨⟨0, 0⟩, .worker, .running⟩) }
  agents := { reports := put (fun _ => none) 4 (some report) } } } } }
private def submitted : TimedFleet.State := { source with fleet := { source.fleet with
  workRequests := put source.fleet.workRequests 5 (some (.deliver 4)) } }
private def committed : World := { source.fleet.engine.world with dispatch := {
  source.fleet.engine.world.dispatch with
  recordedReports := put source.fleet.engine.world.dispatch.recordedReports 4 (some report)
  obligations := put source.fleet.engine.world.dispatch.obligations 3 (some ⟨⟨0, 0⟩, 0, 1⟩) } }
def accepted : TimedFleet.State := { submitted with fleet := { submitted.fleet with
  workReplies := put submitted.fleet.workReplies 5 (some .committed)
  engine := { submitted.fleet.engine with world := committed } } }

theorem reportCommitWithNoArchitect :
    TimedFleet.Step source .daemon (.base (.work (.enqueue 5 (.deliver 4)))) submitted ∧
    TimedFleet.Step submitted .dispatch (.base (.work (.answer 5))) accepted ∧
    ¬ LiveOrReplacing submitted.fleet.engine.world ⟨0, 0⟩ ∧
    accepted.fleet.engine.world.dispatch.obligations 3 = some ⟨⟨0, 0⟩, 0, 1⟩ := by
  have allowed : source.fleet.engine.world.reportMayCommit 4 report issue :=
    ⟨rfl, rfl, rfl, rfl, Or.inl rfl⟩
  refine ⟨.base source .daemon _ _ (.work source.fleet .daemon _ _ (.enqueue source.fleet.work 5 (.deliver 4)
    ⟨report, issue, rfl, rfl, rfl, rfl, rfl, allowed⟩ rfl) trivial) trivial trivial,
    .base submitted .dispatch _ _ (.work submitted.fleet .dispatch _ _ (.execute submitted.fleet.work 5 (.deliver 4)
      committed rfl rfl (.recordReport _ 4 0 1 report issue rfl rfl rfl rfl rfl allowed)) trivial) trivial trivial,
    ?_, rfl⟩
  rintro ⟨id, attempt, present, _, architect, _⟩
  by_cases same : id = 2
  · subst id
    cases Option.some.inj present
    cases architect
  · simp [submitted, source, put, same] at present

theorem unrelatedActivityDeadlineControl :
    ∃ first original mutant : TimedFleet.State,
      Fleet.Path (TimedFleet.Audit.MoveWith .original) first original ∧
      Fleet.Path (TimedFleet.Audit.MoveWith .restartsDeadlineOnActivity) first mutant ∧
      original.now = mutant.now ∧
      (original.fleet.engine.world.dispatch.obligations 3).map (·.deadline) = some original.now ∧
      (mutant.fleet.engine.world.dispatch.obligations 3).map (·.deadline) = some (mutant.now + 1) := by
  obtain ⟨enqueue, commit, _, _⟩ := reportCommitWithNoArchitect
  let due : TimedFleet.State := { accepted with now := 1 }
  have advance : TimedFleet.Step accepted .daemon .tick due := .tick accepted
  have activity := TimedFleet.Step.base due .dispatch (.admission (.eligibility 0)) _
    (.admission due.fleet .dispatch _ _ (.eligibility due.fleet.admission 0 issue true rfl) trivial trivial)
    trivial trivial
  have moved := TimedFleet.Audit.MoveWith.restartsDeadlineOnActivity due _ 3 ⟨⟨0, 0⟩, 0, 1⟩
    rfl rfl (Nat.le_refl _) activity
  have prelude (v : TimedFleet.Audit.Variant) : Fleet.Path (TimedFleet.Audit.MoveWith v) source due :=
    .next (.next (.next .initial (.native enqueue)) (.native commit)) (.native advance)
  exact ⟨_, _, _, .next (prelude _) (.native activity), .next (prelude _) moved, rfl, rfl, rfl⟩

theorem reportObligationControl :
    ∃ first good bad : TimedFleet.State,
      Fleet.Path (TimedFleet.Audit.MoveWith .original) first good ∧
      Fleet.Path (TimedFleet.Audit.MoveWith .dropsReportObligation) first bad ∧
      good.fleet.engine.world.dispatch.recordedReports 4 = some report ∧
      bad.fleet.engine.world.dispatch.recordedReports 4 = some report ∧
      good.fleet.engine.world.dispatch.obligations 3 = some ⟨⟨0, 0⟩, 0, 1⟩ ∧
      bad.fleet.engine.world.dispatch.obligations 3 = none := by
  obtain ⟨enqueue, commit, _, owed⟩ := reportCommitWithNoArchitect
  let recovered := { submitted with recoverySnapshot := some submitted.fleet }
  have reboot : TimedFleet.Step submitted .daemon (.base (.engine (.engine .reboot))) recovered :=
    .base _ _ _ _ (.engine _ _ _ _ (.engine _ _ _ _ (.reboot _) rfl) trivial trivial) trivial trivial
  obtain ⟨answered, actual, same⟩ := commit.rebaseRecovery (some submitted.fleet)
  have fleetSame := congrArg TimedFleet.State.fleet same
  change answered.fleet = accepted.fleet at fleetSame
  have written : answered.fleet.engine.world.dispatch.recordedReports 4 = some report := by
    rw [fleetSame]
    rfl
  have mutant := TimedFleet.Audit.MoveWith.dropsReportObligation recovered answered 5 4 report
     rfl rfl rfl written actual
  refine ⟨_, _, _, .next (.next (.next .initial (.native enqueue)) (.native reboot)) (.native actual),
    .next (.next (.next .initial (.native enqueue)) (.native reboot)) mutant, written, written, ?_, rfl⟩
  rw [fleetSame]
  exact owed

private def workerEnded : TimedFleet.State :=
  let world := submitted.fleet.engine.world
  let daemon := { world.daemon with attempts := put world.daemon.attempts 2 (some ⟨⟨0, 0⟩, .worker, .ended⟩) }
  { submitted with fleet := { submitted.fleet with
    engine := { submitted.fleet.engine with world := { world with daemon } } } }
private def expresslyApproved := TimedFleet.Audit.withLateApproval workerEnded
  (put workerEnded.fleet.engine.world.dispatch.acceptedLate 4 (some report))

theorem lateReportControl :
    ∃ start good bad : TimedFleet.State,
      Fleet.Path (TimedFleet.Audit.MoveWith .original) start good ∧
      Fleet.Path (TimedFleet.Audit.MoveWith .acceptsUnapprovedLateReport) start bad ∧
      (∃ approved, TimedFleet.Step expresslyApproved .dispatch (.base (.work (.answer 5))) approved ∧
        approved.fleet.engine.world.dispatch.recordedReports 4 = some report) ∧
      good.fleet.workReplies 5 = some .preconditionFailed ∧
      bad.fleet.engine.world.dispatch.recordedReports 4 = some report ∧
      ¬ bad.fleet.engine.world.reportMayCommit 4 report issue := by
  have stale : ¬ workerEnded.fleet.engine.world.reportMayCommit 4 report issue := by
    rintro ⟨_, _, _, _, running | approved⟩
    · cases running
    · cases approved
  have notReady : ¬ (DispatchDuty.deliver 4).effect.ready workerEnded.fleet.engine.world := by
    rintro ⟨r, x, authored, found, _, _, _, allowed⟩
    have sameReport : report = r := Option.some.inj authored
    subst r
    change some issue = some x at found
    have sameIssue := Option.some.inj found
    subst x
    exact stale allowed
  have notDone : ¬ (DispatchDuty.deliver 4).effect.completed workerEnded.fleet.engine.world := by
    rintro ⟨_, _, absent, _⟩
    cases absent
  have refused := WorkStep.refuse workerEnded.fleet.work 5 (.deliver 4) rfl rfl notReady notDone
  have allowed : expresslyApproved.fleet.engine.world.reportMayCommit 4 report issue :=
    ⟨rfl, rfl, rfl, rfl, Or.inr rfl⟩
  have record := Move.recordReport expresslyApproved.fleet.engine.world 4 0 1 report issue rfl rfl
    rfl rfl rfl allowed
  have yes := WorkStep.execute expresslyApproved.fleet.work 5 (.deliver 4) _ rfl rfl record
  have accept := TimedFleet.Step.base expresslyApproved .dispatch (.work (.answer 5)) _
    (.work _ _ _ _ yes trivial) trivial trivial
  have deny := TimedFleet.Step.base workerEnded .dispatch (.work (.answer 5)) _
    (.work _ _ _ _ refused trivial) trivial trivial
  have bad := TimedFleet.Audit.MoveWith.acceptsUnapprovedLateReport workerEnded _ 5 4 report
    rfl rfl rfl rfl accept
  exact ⟨_, _, _, .next .initial (.native deny), .next .initial bad, ⟨_, accept, rfl⟩, rfl, rfl, stale⟩

private def refusedInput : TimedFleet.State := { submitted with fleet := { submitted.fleet with
  engine := { world := {} } } }
def refused : TimedFleet.State := { refusedInput with fleet := { refusedInput.fleet with
  workReplies := put refusedInput.fleet.workReplies 5 (some .preconditionFailed) } }
def pending : Cursor := { id := 5 }
def onWire (reply : WorkReply) : Cursor := { pending with wire := some reply }
def lost : Cursor := { pending with timedOut := true, retained := some .committed }
def retried : Cursor := { lost with timedOut := false }
def resent : Cursor := { retried with wire := some .committed }
def replayed : Cursor := { lost with wire := some .committed }
def seen (reply : WorkReply) : Cursor := { pending with receipt := some reply }

theorem lostAnswerRetriesSameId :
    Step .original accepted pending .dispatch (.publish 5) (onWire .committed) ∧
    Step .original accepted (onWire .committed) .daemon (.lose 5) lost ∧
    Step .original accepted lost .daemon (.retry 5) retried ∧
    Step .original accepted retried .dispatch (.publish 5) resent ∧
    Step .original accepted resent .daemon (.receive 5) (seen .committed) ∧
    Step .removesRetryContract accepted pending .dispatch (.publish 5) (onWire .committed) ∧
    Step .removesRetryContract accepted (onWire .committed) .daemon (.lose 5) lost ∧
    Step .removesRetryContract accepted lost .daemon (.retry 6) retried ∧
    ¬ lost.retryValid 6 := by
  exact ⟨.publish _ (.deliver 4) .committed rfl rfl rfl rfl rfl, .lose _ _ rfl rfl,
    .retry _ _ (.deliver 4) rfl (Or.inl ⟨⟨rfl, rfl, rfl⟩, by decide⟩),
    .publish _ (.deliver 4) .committed rfl rfl rfl rfl rfl, .receive _ _ rfl rfl,
    .publish _ (.deliver 4) .committed rfl rfl rfl rfl rfl, .lose _ _ rfl rfl,
    .retry _ _ (.deliver 4) rfl (Or.inr ⟨rfl, Or.inr ⟨rfl, by decide⟩⟩),
    fun bad => (by decide : 6 ≠ 5) bad.2.2⟩

theorem refusalIsNotReplayed :
    Step .original refused pending .dispatch (.publish 5) (onWire .preconditionFailed) ∧
    Step .original refused (onWire .preconditionFailed) .daemon (.receive 5) (seen .preconditionFailed) ∧
    Step .removesRetryContract refused pending .dispatch (.publish 5) (onWire .preconditionFailed) ∧
    Step .removesRetryContract refused (onWire .preconditionFailed) .daemon (.receive 5) (seen .preconditionFailed) ∧
    Step .removesRetryContract refused (seen .preconditionFailed) .daemon (.retry 5) (seen .preconditionFailed) ∧
    ¬ (seen .preconditionFailed).retryValid 5 := by
  exact ⟨.publish _ (.deliver 4) .preconditionFailed rfl rfl rfl rfl rfl, .receive _ _ rfl rfl,
    .publish _ (.deliver 4) .preconditionFailed rfl rfl rfl rfl rfl, .receive _ _ rfl rfl,
    .retry _ _ (.deliver 4) rfl (Or.inr ⟨rfl, Or.inl ⟨rfl, rfl⟩⟩), fun bad => by cases bad.1⟩

-- A submitted request whose sender has not seen any publication can expire.
theorem unansweredWorkExpiresWithoutPublication :
    let silent := { pending with timedOut := true }
    Step .original submitted pending .daemon (.silence 5) silent ∧
    Step .original submitted silent .daemon (.retry 5) pending ∧
    submitted.fleet.workReplies 5 = none := by
  exact ⟨.silence pending (.deliver 4) rfl rfl rfl rfl,
    .retry _ _ (.deliver 4) rfl (Or.inl ⟨⟨rfl, rfl, rfl⟩, by decide⟩), rfl⟩

/-- A replay offers the exact retained answer before a sender retries. It
does not clear the timeout or repeat a work effect. -/
theorem lostAnswerReplaysRetained :
    Step .original accepted (onWire .committed) .daemon (.lose 5) lost ∧
    Step .original accepted lost .dispatch (.replay 5 .committed) replayed ∧
    Step .original accepted replayed .daemon (.receive 5) (seen .committed) := by
  exact ⟨.lose _ _ rfl rfl, .replay _ (.deliver 4) .committed rfl rfl rfl rfl rfl rfl,
    .receive _ _ rfl rfl⟩

#print axioms lostAnswerReplaysRetained

/-- The selected fault alone removes a lawful expired-request retry. -/
theorem droppedRetryExcludesSend {fleet c next id p}
    (move : Step .dropsTimedOutRetry fleet c p (.retry id) next) : False := by
  cases move with
  | retry _ _ _ allowed => exact allowed.elim (fun h => h.2 rfl) (fun h => by cases h.1)

#print axioms droppedRetryExcludesSend

end Engine.V7.RequestTransport

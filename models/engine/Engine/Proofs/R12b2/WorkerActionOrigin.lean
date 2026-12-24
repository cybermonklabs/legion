import Engine.Contracts

namespace Engine.V7.Proofs.R12b2

open Engine.V6 Contracts TimedFleet

private theorem writeWorkKeepsEarlier {row authority writer key req old next}
    (written : V3.writeWork row authority writer key req old = some next) :
    ∀ k work, old k = some work → next k = some work := by
  intro k work known
  unfold V3.writeWork at written
  split at written
  · split at written
    · rename_i absent
      cases Option.some.inj written
      by_cases same : k = key
      · subst k
        rw [absent] at known
        cases known
      · rw [put, ite_eq_right same]
        exact known
    · split at written
      · cases Option.some.inj written
        exact known
      · cases written
  · cases written

/-- Committing new work never changes the payload at a previously written
request key: in particular that key cannot be assigned to a second worker. -/
theorem worldOriginalWorkAssignmentPersists {before after : World} {p e}
    (step : Move before p e after) (issue : IssueId) (key : V3.RequestKey) (work : V3.WorkRequest)
    (known : before.dispatch.work issue key = some work) : after.dispatch.work issue key = some work := by
  cases step <;> try exact known
  case commitWork =>
    expose_names
    change (if issue = owed.key.issue then record else before.dispatch.work issue) key = some work
    by_cases same : issue = owed.key.issue
    · subst issue
      rw [ite_eq_left rfl]
      exact writeWorkKeepsEarlier check _ _ known
    · rw [ite_eq_right same]
      exact known

def ExactWorkerTickets (w : World) : Prop :=
  ∀ id turn, w.daemon.workerTickets id = some turn → turn.attempt = id ∧
    turn.work.worker = id ∧ turn.request.runEpoch = turn.key.epoch ∧
    w.dispatch.work turn.key.issue turn.request = some turn.work

/-- The only core writer of a ticket stamps the exact already committed
request. Other core moves preserve that ticket's original assignment. -/
theorem coreKeepsExactWorkerTickets {before after : World} {p e}
    (step : Move before p e after) (precise : ExactWorkerTickets before) : ExactWorkerTickets after := by
  have assignment := worldOriginalWorkAssignmentPersists step
  cases step <;> try
    (intro id turn stored
     have old : before.daemon.workerTickets id = some turn := stored
     obtain ⟨a, b, c, work⟩ := precise id turn old
     exact ⟨a, b, c, assignment _ _ _ work⟩)
  case intentWorker =>
    expose_names
    intro i turn stored
    change put before.daemon.workerTickets id (some ⟨key, request, work, id, x.modeEpoch⟩) i = some turn at stored
    by_cases same : i = id
    · subst i
      rw [put, ite_eq_left rfl] at stored
      cases Option.some.inj stored
      exact ⟨rfl, attemptId, runEpoch, committed⟩
    · rw [put, ite_eq_right same] at stored
      obtain ⟨a, b, c, work⟩ := precise i turn stored
      exact ⟨a, b, c, assignment _ _ _ work⟩

/-- A core worker receipt is a real first turn, with the same committed
request and worker who made its pending-to-running transition. -/
theorem coreDispatchUsesPendingWorker {before after : World} {p e issue request}
    (step : Move before p e after) (precise : ExactWorkerTickets before)
    (receipt : before.workerDispatchAt after issue request) :
    ∃ a : Attempt, ∃ turn : WorkerTurn, e = .receiveRunning turn.attempt ∧
      turn.key = ⟨issue, request.runEpoch⟩ ∧ turn.request = request ∧
      before.dispatch.work issue request = some turn.work ∧ turn.work.worker = turn.attempt ∧
      before.daemon.attempts turn.attempt = some a ∧ a.role = .worker ∧ a.phase = .pending ∧
      after.daemon.attempts turn.attempt = some { a with phase := .running } := by
  obtain ⟨turn, atScope, req, wrote⟩ := receipt
  cases step <;> try
    (change before.daemon.workerOutbox = turn :: before.daemon.workerOutbox at wrote
     have lengthEq := congrArg List.length wrote
     simp only [List.length_cons] at lengthEq
     omega)
  case receiveRunning =>
    expose_names
    cases role : a.role with
    | architect =>
      simp [Daemon.emitWorkerTurn, role] at wrote
    | worker =>
      cases found : before.daemon.workerTickets id with
      | none => simp [Daemon.emitWorkerTurn, role, found] at wrote
      | some stamped =>
        have consEq : stamped :: before.daemon.workerOutbox = turn :: before.daemon.workerOutbox := by
          simpa [Daemon.emitWorkerTurn, role, found] using wrote
        have same : stamped = turn := (List.cons.inj consEq).1
        subst stamped
        obtain ⟨idEq, workerEq, _, assigned⟩ := precise id turn found
        have sameIssue : turn.key.issue = issue := congrArg EscalationKey.issue atScope
        refine ⟨a, turn, congrArg V6.Event.receiveRunning idEq.symm, atScope, req, ?_, workerEq.trans idEq.symm,
          ?_, role, pending, ?_⟩
        · simpa only [sameIssue, req] using assigned
        · simpa only [idEq] using intent
        · rw [idEq]
          simp [put]
          exact role.symm

private def NonPending (s t : Table SessionId Attempt) : Prop :=
  ∀ id a, s id = some a → a.phase ≠ .pending →
    ∃ next, t id = some next ∧ next.phase ≠ .pending

private theorem noPhaseChange {s t : Table SessionId Attempt} (same : t = s) : NonPending s t := by
  subst t
  exact fun _ a found consumed => ⟨a, found, consumed⟩

private theorem noReuseAtFresh {s : Table SessionId Attempt} {selected : SessionId}
    (fresh : s selected = none) (next : Attempt) : NonPending s (put s selected (some next)) := by
  intro id a found consumed
  by_cases hit : id = selected
  · subst id
    cases fresh.symm.trans found
  · exact ⟨a, by simpa only [put, ite_eq_right hit] using found, consumed⟩

private theorem writeConsumed {s : Table SessionId Attempt} {selected : SessionId} {next : Attempt}
    (settled : next.phase ≠ .pending) : NonPending s (put s selected (some next)) := by
  intro id a found consumed
  by_cases hit : id = selected
  · subst id
    exact ⟨next, by simp [put], settled⟩
  · exact ⟨a, by simpa only [put, ite_eq_right hit] using found, consumed⟩

private def WorkerReceipt (s t : World) (i : IssueId) (req : V3.RequestKey) : Prop :=
  ∃ w a, s.dispatch.work i req = some w ∧
    s.daemon.attempts w.worker = some a ∧ a.phase = .pending ∧
    t.daemon.attempts w.worker = some { a with phase := .running }

private structure WorkerFrame (s t : World) : Prop where
  work : ∀ i req w, s.dispatch.work i req = some w → t.dispatch.work i req = some w
  tickets : ExactWorkerTickets s → ExactWorkerTickets t
  consumed : NonPending s.daemon.attempts t.daemon.attempts
  receipt : ∀ i req, ExactWorkerTickets s → s.workerDispatchAt t i req → WorkerReceipt s t i req

private theorem frameWithoutReceipt {s t : World}
    (work : t.dispatch.work = s.dispatch.work) (tickets : t.daemon.workerTickets = s.daemon.workerTickets)
    (consumed : NonPending s.daemon.attempts t.daemon.attempts)
    (outbox : t.daemon.workerOutbox = s.daemon.workerOutbox) : WorkerFrame s t := by
  refine ⟨?_, ?_, consumed, ?_⟩
  · intro i req payload found
    rw [work]
    exact found
  · intro stable id turn stored
    rw [tickets] at stored
    rw [work]
    exact stable id turn stored
  · rintro _ _ _ ⟨_, _, _, wrote⟩
    rw [outbox] at wrote
    have impossible := congrArg List.length wrote
    simp only [List.length_cons] at impossible
    omega

private theorem coreWorkerFrame {s t : World} {p e} (move : Move s p e t) : WorkerFrame s t := by
  refine ⟨worldOriginalWorkAssignmentPersists move, coreKeepsExactWorkerTickets move, ?_, ?_⟩
  · cases move <;> first
    | exact noPhaseChange rfl
    | exact noReuseAtFresh (by assumption) _
    | exact writeConsumed (by intro h; cases h)
  · intro issue req exactTickets positioned
    obtain ⟨a, turn, _, _, _, assignment, worker, pending, _, phase, running⟩ :=
      coreDispatchUsesPendingWorker move exactTickets positioned
    exact ⟨turn.work, a, assignment, (by rw [worker]; exact pending), phase, (by rw [worker]; exact running)⟩

private theorem lowerWorkerFrame {s t : Engine.V7.State} {p e} (move : Engine.V7.Step s p e t) :
    WorkerFrame s.world t.world := by
  cases move <;> try
    (first | exact coreWorkerFrame (by assumption)
           | exact frameWithoutReceipt rfl rfl (noPhaseChange rfl) rfl
           | exact frameWithoutReceipt rfl rfl (noReuseAtFresh (by assumption) _) rfl
           | exact frameWithoutReceipt rfl rfl (writeConsumed (by intro h; cases h)) rfl)
  case workerIntent =>
    exact coreWorkerFrame (Move.intentWorker _ _ _ _ _ _ (by assumption) (by assumption)
      (by assumption) (by assumption) (by assumption) (by assumption) (by assumption) (by assumption))

private theorem admissionWorkerFrame {s t : Admission.State} {p e} (move : Admission.Step s p e t)
    (allowed : Fleet.allowAdmission e) : WorkerFrame s.world t.world := by
  cases move <;> try (first | exact frameWithoutReceipt rfl rfl (noPhaseChange rfl) rfl | contradiction)
  case answer =>
    unfold Admission.State.answer
    split <;> try exact frameWithoutReceipt rfl rfl (noPhaseChange rfl) rfl
    split <;> try exact frameWithoutReceipt rfl rfl (noPhaseChange rfl) rfl
    split <;> exact frameWithoutReceipt rfl rfl (noPhaseChange rfl) rfl

private theorem fleetWorkerFrame {s t : Fleet.State} {p e} (move : Fleet.Step s p e t) :
    WorkerFrame s.engine.world t.engine.world := by
  cases move <;> try exact frameWithoutReceipt rfl rfl (noPhaseChange rfl) rfl
  case engine => exact lowerWorkerFrame (by assumption)
  case admission => exact admissionWorkerFrame (by assumption) (by assumption)
  case work => cases ‹WorkStep _ _ _ _› <;> first
    | exact frameWithoutReceipt rfl rfl (noPhaseChange rfl) rfl
    | exact coreWorkerFrame (by assumption)
    | contradiction
  case terminal => cases ‹TerminalStep _ _ _ _› <;> first
    | exact frameWithoutReceipt rfl rfl (noPhaseChange rfl) rfl
    | exact coreWorkerFrame ((‹TerminalCommit _ _ _›).worldMove)
    | contradiction

private theorem timedWorkerFrame {s t : TimedFleet.State} {p e} (move : TimedFleet.Step s p e t) :
    WorkerFrame s.fleet.engine.world t.fleet.engine.world := fleetWorkerFrame (TimedFleet.projectsFleet move)

private theorem observedWorkerFrame {s t : TimedFleet.State} {e}
    (move : AdmissionControls.DispatchObservation s e t) :
    WorkerFrame s.fleet.engine.world t.fleet.engine.world := by
  cases move <;> exact frameWithoutReceipt rfl rfl (noPhaseChange rfl) rfl

private theorem trainWorkerFrame {allowed : Bool} {s t f next p e}
    (move : NativeFinalization.StepWith allowed s f p e t next) :
    WorkerFrame f.fleet.engine.world next.fleet.engine.world := by
  cases move <;> try exact frameWithoutReceipt rfl rfl (noPhaseChange rfl) rfl
  case observeOpen =>
    unfold NativeFinalization.observeOpenFleet
    split <;> exact frameWithoutReceipt rfl rfl (noPhaseChange rfl) rfl
  case record =>
    unfold NativeFinalization.recordFleet
    split <;> exact frameWithoutReceipt rfl rfl (noPhaseChange rfl) rfl

private theorem dutyWorkerFrame {s t f next z z' p e} (move : NativeDuties.Step s f z p e t next z') :
    WorkerFrame f.fleet.engine.world next.fleet.engine.world := by
  cases move <;> try exact frameWithoutReceipt rfl rfl (noPhaseChange rfl) rfl
  case delivery =>
    cases ‹NativeDuties.Duty› <;> exact frameWithoutReceipt rfl rfl (noPhaseChange rfl) rfl
  case finalized =>
    have frame := trainWorkerFrame (‹NativeFinalization.Step _ _ _ _ _ _›)
    exact ⟨frame.work, frame.tickets, frame.consumed, frame.receipt⟩

private theorem originalWorkerFrame {s t : RuleRunner.State} {p e}
    (move : RuleRunner.Step Original s p e t) : WorkerFrame (world s) (world t) := by
  cases move <;> try exact frameWithoutReceipt rfl rfl (noPhaseChange rfl) rfl
  case fleet => exact timedWorkerFrame (Audit.originalStep (by assumption))
  case admission => cases ‹AdmissionControls.MoveWith _ _ _ _ _› <;> first
    | exact timedWorkerFrame (by assumption)
    | exact observedWorkerFrame (by assumption)
    | contradiction
  case gap => cases ‹GapControls.Step _ _ _ _ _› <;> first
    | exact frameWithoutReceipt rfl rfl (noPhaseChange rfl) rfl
    | exact timedWorkerFrame (by assumption)
  case parent =>
    rcases ParentCapacityControls.originalMoves (by assumption) with native | ⟨_, observed⟩
    · exact timedWorkerFrame native
    · exact observedWorkerFrame observed
  case acceptReady | recoverReady =>
    have frame := coreWorkerFrame (‹Move _ _ (.receiveRunning _) _›)
    unfold NativeTiming.acceptReady
    split <;> exact ⟨frame.work, frame.tickets, frame.consumed, frame.receipt⟩
  case redeliverReady =>
    have impossible := ‹Original.fleet = .redeliversWorkerFirstTurn›
    cases impossible
  case applyStop stop buffered =>
    refine frameWithoutReceipt rfl rfl ?_ rfl
    intro id a found used
    by_cases older : NativeTiming.retires (Original.stopFromView s stop) a
    · refine ⟨{ a with phase := .ended }, ?_, by intro h; cases h⟩
      rw [NativeTiming.applyStopExactly _ _ _ _ found, ite_eq_left older]
    · exact ⟨a, by rw [NativeTiming.applyStopExactly _ _ _ _ found, ite_eq_right older], used⟩
  case expireQueue => exact frameWithoutReceipt rfl rfl (writeConsumed (by intro h; cases h)) rfl
  case workerClock => cases ‹NativeWorker.Step _ _ _ _ _ _ _ _ _› <;> first
    | exact frameWithoutReceipt rfl rfl (noPhaseChange rfl) rfl
    | exact frameWithoutReceipt rfl rfl (writeConsumed (by intro h; cases h)) rfl
  case workerDueSource =>
    cases ‹WorkerDueSource.Step _ _ _ _ _ _ _›
    exact frameWithoutReceipt rfl rfl (noPhaseChange rfl) rfl
  case replaceSilent => exact frameWithoutReceipt rfl rfl (writeConsumed (by intro h; cases h)) rfl
  case drain =>
    cases ‹NativeDrain.Step _ _ _ _ _ _› <;> try
      (first | exact frameWithoutReceipt rfl rfl (noPhaseChange rfl) rfl
             | exact timedWorkerFrame (by assumption)
             | exact frameWithoutReceipt rfl rfl (writeConsumed (by intro h; cases h)) rfl)
    case cancelWorkerReservation =>
      expose_names
      cases successor <;> exact frameWithoutReceipt rfl rfl (noPhaseChange rfl) rfl
  case dutyInput =>
    cases ‹NativeDuties.DutyIntake _ _ _ _ _ _ _ _ _ _› <;> first
    | exact frameWithoutReceipt rfl rfl (noPhaseChange rfl) rfl
    | exact dutyWorkerFrame (by assumption)
  case trainInput =>
    cases ‹NativeFinalization.Intake _ _ _ _ _ _› <;> first
    | exact frameWithoutReceipt rfl rfl (noPhaseChange rfl) rfl
    | exact trainWorkerFrame (‹NativeFinalization.Step _ _ _ _ _ _›)
  case duties => exact dutyWorkerFrame (by assumption)
  case finalization => exact trainWorkerFrame (by assumption)
  case eligibility =>
    rcases ‹(_ ∧ _ = _) ∨ (_ ∧ _ = _)› with ⟨_, rfl⟩ | ⟨_, rfl⟩
    · exact timedWorkerFrame (Audit.originalStep (by assumption))
    · exact frameWithoutReceipt rfl rfl (noPhaseChange rfl) rfl
  case creditWrongDelivery => simp [RuleRunner.Rules.creditsWrongDelivery] at *
  case retireOlder => exact frameWithoutReceipt rfl rfl (writeConsumed (by intro h; cases h)) rfl

private theorem workerFrameAt (r : Runner Original) (n : Nat) :
    WorkerFrame (world (r.state n)) (world (r.state (n + 1))) := by
  have valid := r.valid n
  cases sender : r.senderEvent n with
  | none =>
    rw [sender] at valid
    have profile : r.policy n = Original := by simp [Runner.policy]
    have edge : RuleRunner.Step (r.policy n) (r.state n) (r.owner n) (r.event n) (r.state (n + 1)) := valid.1
    rw [profile] at edge
    exact originalWorkerFrame edge
  | some _ =>
    rw [sender] at valid
    rw [valid.2.1.1]
    exact frameWithoutReceipt rfl rfl (noPhaseChange rfl) rfl

private theorem exactTicketsFromBoot (r : Runner Original) (boot : Boots r) (n : Nat) :
    ExactWorkerTickets (world (r.state n)) := by
  induction n with
  | zero =>
    obtain ⟨_, _, _, fleetBoot⟩ := boot.1
    intro id turn found
    change (r.state 0).fleet.fleet.engine.world.daemon.workerTickets id = some turn at found
    rw [fleetBoot] at found
    cases found
  | succ n precise => exact (workerFrameAt r n).tickets precise

private theorem workPersists (r : Runner Original) {n m i req w} (later : n ≤ m)
    (assignment : (world (r.state n)).dispatch.work i req = some w) :
    (world (r.state m)).dispatch.work i req = some w := by
  obtain ⟨offset, rfl⟩ := Nat.exists_eq_add_of_le later
  clear later
  induction offset with
  | zero => exact assignment
  | succ offset prior => exact (workerFrameAt r (n + offset)).work i req w prior

private theorem consumedPersists (r : Runner Original) {n m id a} (later : n ≤ m)
    (found : (world (r.state n)).daemon.attempts id = some a) (used : a.phase ≠ .pending) :
    ∃ next, (world (r.state m)).daemon.attempts id = some next ∧ next.phase ≠ .pending := by
  obtain ⟨offset, rfl⟩ := Nat.exists_eq_add_of_le later
  clear later
  induction offset with
  | zero => exact ⟨a, found, used⟩
  | succ offset prior =>
    obtain ⟨next, exactAttempt, noPending⟩ := prior
    exact (workerFrameAt r (n + offset)).consumed id next exactAttempt noPending

/-- An action receipt consumes its original pending worker. A later receipt
for the same durable request would require that same worker to be pending again. -/
theorem originalWorkerActionOnce (r : Runner Original) (input : InputTrace) (boot : Boots r)
    {n m i req} (one : (project r input).actionReceipt n i (.worker req))
    (two : (project r input).actionReceipt m i (.worker req)) : n = m := by
  have cannotRepeat {a b} (prior : a < b)
      (first : ActualCommit r a i (.worker req)) (second : ActualCommit r b i (.worker req)) : False := by
    obtain ⟨w, attempt, assignment, _, _, running⟩ :=
      (workerFrameAt r a).receipt i req (exactTicketsFromBoot r boot a) first
    obtain ⟨w', pending, assignment', found', phase', _⟩ :=
      (workerFrameAt r b).receipt i req (exactTicketsFromBoot r boot b) second
    have same := Option.some.inj ((workPersists r (Nat.le_of_lt prior) assignment).symm.trans assignment')
    subst w'
    obtain ⟨next, found, notPending⟩ :=
      consumedPersists r (Nat.succ_le_of_lt prior) running (by intro h; cases h)
    have eq := Option.some.inj (found.symm.trans found')
    exact notPending ((congrArg Attempt.phase eq).trans phase')
  rcases Nat.lt_trichotomy n m with prior | same | later
  · exact (cannotRepeat prior one two).elim
  · exact same
  · exact (cannotRepeat later two one).elim

#print axioms originalWorkerActionOnce
#print axioms worldOriginalWorkAssignmentPersists
#print axioms coreKeepsExactWorkerTickets
#print axioms coreDispatchUsesPendingWorker

end Engine.V7.Proofs.R12b2

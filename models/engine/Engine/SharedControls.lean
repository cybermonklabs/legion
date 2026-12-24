import Engine.RuleRunner

namespace Engine.V7.RuleRunner

open Engine.V6
open TimedFleet (FleetFact)

private def fixtureMerge := OpaqueMerge.initial ⟨⟨0⟩, ⟨0⟩⟩ ⟨⟨0⟩, []⟩
private def fixtureMode := OpaqueModeDrain.initial .a2

def fleetState (s : TimedFleet.State) : State := ⟨s, fixtureMerge, fixtureMode, none, none, none, {}⟩

theorem fleetMove {v : TimedFleet.Audit.Variant} {s t : TimedFleet.State} {owner e}
    (move : TimedFleet.Audit.MoveWith v s owner e t) :
    Step { fleet := v } (fleetState s) owner (.fleet e) (fleetState t) :=
  .fleet _ move (by intro _ noneIsSome; cases noneIsSome) rfl
    (originalPermitsFleetEvent (rules := { fleet := v }) rfl _ _) (Or.inl rfl)
    (by simp [Rules.permitsNativeFleet, fleetState])

private theorem fleetNativeMove (v : TimedFleet.Audit.Variant) {s t : TimedFleet.State} {owner e}
    (move : TimedFleet.Step s owner e t) : Step { fleet := v } (fleetState s) owner (.fleet e) (fleetState t) :=
  .fleet _ (.native move) (by intro i h; cases h) rfl (originalPermitsFleetEvent rfl _ _) (Or.inl rfl)
    (by simp [Rules.permitsNativeFleet, fleetState])

theorem fleetPrefix {s : TimedFleet.State} (reach : TimedFleet.Reachable s) :
    ∃ start, ∀ v : TimedFleet.Audit.Variant, Path { fleet := v } start (fleetState s) := by
  induction reach with
  | initial => exact ⟨_, fun _ => .initial⟩
  | next _ move ih =>
    obtain ⟨start, prelude⟩ := ih
    exact ⟨start, fun v => .next (prelude v) (fleetNativeMove v move)⟩

private theorem appendPath {rules a b c} (first : Path rules a b) (rest : Path rules b c) :
    Path rules a c := by
  induction rest with
  | initial => exact first
  | next _ move ih => exact .next ih move

/-- The same rank proposal is committed by Dispatch in the original and by
    the daemon in the mutant. The owning fact is not just an event label. -/
theorem foreignRankRunnerControl :
    ∃ before good bad : State, Path {} before good ∧ Path { fleet := .writesForeignRank } before bad ∧
      Step { fleet := .writesForeignRank } before .daemon (.fleet (.base (.engine (.engine (.rankCommitted 0))))) bad ∧
      bad.fleet.read (.core .committedRank) ≠ before.fleet.read (.core .committedRank) := by
  obtain ⟨_, g, b, _, good, bad, changed⟩ := TimedFleet.Audit.foreignRankWriteControl
  exact ⟨_, fleetState g, fleetState b, .next .initial (fleetMove good),
    .next .initial (fleetMove bad), fleetMove bad, changed⟩

/-- R58: a rank commit must not free a held slot. The original keeps the
    reservation; the mutant's rank commit gives it up. -/
theorem rankFreesSlotRunnerControl :
    ∃ before good bad : State, ∃ held : Admission.Reservation, Path {} before good ∧
      Path { fleet := .releasesSlotOnRank } before bad ∧
      held ∈ before.fleet.fleet.occupied ∧ held ∈ good.fleet.fleet.occupied ∧
      held ∉ bad.fleet.fleet.occupied := by
  obtain ⟨_, g, b, held, _, member, good, kept, bad, dropped⟩ := TimedFleet.Audit.rankFreesHeldSlotControl
  exact ⟨_, fleetState g, fleetState b, held, .next .initial (fleetMove good), .next .initial (fleetMove bad),
    member, kept, dropped⟩

#print axioms rankFreesSlotRunnerControl

private theorem admissionCapacityPreserved {s t : Admission.State} {p e}
    (move : Admission.Step s p e t) (bounded : s.occupied.length ≤ s.capacity) :
    t.occupied.length ≤ t.capacity := by
  cases move <;> try exact bounded
  · exact Nat.succ_le_of_lt (by assumption)
  · exact Nat.le_trans (List.length_filter_le _ _) bounded

theorem reachableReservationCapacity {s : TimedFleet.State} (reach : TimedFleet.Reachable s) :
    s.fleet.occupied.length ≤ s.fleet.engine.capacity := by
  induction reach with
  | initial => exact Nat.zero_le _
  | next _ move ih =>
    exact admissionCapacityPreserved (Fleet.stepProjectsAdmission (TimedFleet.projectsFleet move)) ih

theorem lastSlotRunnerControl :
    ∃ before good bad : State, Path {} before good ∧ Path { fleet := .oversubscribes } before bad ∧
      good.fleet.fleet.grantReplies 3 = some (.committed ⟨0, 2⟩) ∧ good.fleet.fleet.occupied.length = 1 ∧
      bad.fleet.fleet.grantReplies 3 = some (.committed ⟨0, 2⟩) ∧
      bad.fleet.fleet.grantReplies 4 = some (.committed ⟨0, 2⟩) ∧
      bad.fleet.fleet.engine.capacity < bad.fleet.fleet.occupied.length := by
  obtain ⟨_, _, ⟨good, accepted, reply, one⟩, stage, bad, planted, answered, left, right, overspent⟩ :=
    TimedFleet.Audit.lastSlotCannotBeSpentTwiceControl
  have trace := Fleet.Path.next Fleet.Path.initial (fleetMove planted)
  have tail := fleetTraceEmbeds (rules := { fleet := .oversubscribes }) answered fixtureMerge fixtureMode
  exact ⟨_, fleetState good, fleetState bad, .next .initial (fleetMove accepted), appendPath trace tail,
    reply, one, left, right, overspent⟩

theorem unsolicitedWorkerRunnerControl :
    ∃ first before bad : State, Path {} first before ∧ Path { fleet := .startsUnrequestedWorker } first bad ∧
      (∀ request, before.fleet.fleet.engine.world.dispatch.work 0 request = none) ∧
      bad.fleet.fleet.engine.world.daemon.attempts 9 = some ⟨⟨0, 0⟩, .worker, .running⟩ ∧
      (∀ request, bad.fleet.fleet.engine.world.dispatch.work 0 request = none) := by
  obtain ⟨reachable, empty, _, b, bad, running, stillEmpty⟩ := TimedFleet.Audit.unsolicitedWorkerControl
  obtain ⟨first, prelude⟩ := fleetPrefix reachable
  exact ⟨first, _, fleetState b, prelude .original,
    appendPath (prelude .startsUnrequestedWorker) (fleetTraceEmbeds bad fixtureMerge fixtureMode),
    empty, running, stillEmpty⟩

theorem answeredWaitRunnerControl :
    ∃ before good : State, ∃ bad : Run { fleet := .dropsWake },
      Path {} before good ∧ bad.state 0 = before ∧ good.fleet.fleet.admission.wanted ⟨0, 0⟩ ∧
      ∀ n, (bad.state n).fleet.fleet.engine.world.daemon.personWaits 0 = some 3 := by
  obtain ⟨_, _, ⟨good, wake, wanted⟩, bad, start, _, stuck⟩ := TimedFleet.Audit.answeredWaitWithoutArchitectControl
  exact ⟨_, fleetState good, embedFleetRun bad fixtureMerge fixtureMode, .next .initial (fleetMove wake),
    congrArg fleetState start, wanted, stuck⟩

/-- R54: the original's deadline wake ends the declared wait; the mutant's
fair run takes the same wake forever and the wait never ends. -/
theorem deadlineWakeRunnerControl :
    ∃ before good : State, ∃ bad : Run { fleet := .dropsDeadlineWake },
      Path {} before good ∧ bad.state 0 = before ∧
      good.fleet.fleet.engine.world.daemon.acceptedWaits 0 = none ∧
      ∀ n, (bad.state n).fleet.fleet.engine.world.daemon.acceptedWaits 0 ≠ none := by
  obtain ⟨_, _, wake, cleared, _, bad, start, _, stuck⟩ := TimedFleet.Audit.deadlineWakeControl
  exact ⟨_, fleetState _, embedFleetRun bad fixtureMerge fixtureMode, .next .initial (fleetMove wake),
    congrArg fleetState start, cleared, stuck⟩

#print axioms deadlineWakeRunnerControl

/-- R54: an event of a kind the accepted wait names ends it in the original;
the mutant takes the same event and keeps the registration. -/
theorem eventWakeRunnerControl :
    ∃ before good bad : State, Path {} before good ∧ Path { fleet := .dropsEventWake } before bad ∧
      good.fleet.fleet.engine.world.daemon.acceptedWaits 0 = none ∧
      bad.fleet.fleet.engine.world.daemon.acceptedWaits 0 ≠ none := by
  obtain ⟨_, _, good, cleared, bad, kept⟩ := TimedFleet.Audit.eventWakeControl
  exact ⟨_, fleetState _, fleetState _, .next .initial (fleetMove good), .next .initial (fleetMove bad),
    cleared, kept⟩

#print axioms eventWakeRunnerControl

theorem staleReleaseRunnerControl :
    ∃ before good bad : State, Path {} before good ∧ Path { fleet := .staleReleaseCompletion } before bad ∧
      good.fleet.fleet.release = .ready 2 ∧ bad.fleet.fleet.release = .ready 1 := by
  obtain ⟨_, begin, _, ⟨g, good, gReady⟩, b, bad, bReady⟩ := TimedFleet.Audit.staleReleaseReopenControl
  exact ⟨_, fleetState g, fleetState b, .next (.next .initial (fleetMove (.native begin))) (fleetMove good),
    .next (.next .initial (fleetMove (.native begin))) (fleetMove bad), gReady, bReady⟩

theorem refusesAuthorizedCloseRunnerControl :
    ∃ good : Run {}, ∃ bad : Run { fleet := .refusesReadyClose }, ∃ req : TerminalRequest,
      good.state 0 = bad.state 0 ∧ req.ready (bad.state 0).fleet.fleet.engine.world ∧
      good.event 0 = bad.event 0 ∧
      req.completed (good.state 1).fleet.fleet.engine.world ∧
      ∀ n, ¬ req.completed (bad.state n).fleet.fleet.engine.world := by
  obtain ⟨good, bad, _, same, _, _, ready, eq, completed, never⟩ := TimedFleet.Audit.refusesAuthorizedCloseControl
  exact ⟨embedFleetRun good fixtureMerge fixtureMode, embedFleetRun bad fixtureMerge fixtureMode,
    _, (congrArg fleetState same).symm, ready, congrArg Event.fleet eq, completed, never⟩

def WrongCloseRunnerControl (rules : Rules) : Prop :=
  ∃ good : Run {}, ∃ bad : Run rules, ∃ req : TerminalRequest,
    good.state 0 = bad.state 0 ∧ good.event 0 = bad.event 0 ∧
    ¬ req.ready (bad.state 0).fleet.fleet.engine.world ∧
    (good.state 1).fleet.fleet.finalReplies 2 = some .refused ∧
    (bad.state 1).fleet.fleet.finalReplies 2 = some .committed ∧
    req.completed (bad.state 1).fleet.fleet.engine.world

private theorem embedWrongClose {v : TimedFleet.Audit.Variant} {basis : CloseBasis}
    (witness : TimedFleet.Audit.WrongCloseControl v basis) : WrongCloseRunnerControl { fleet := v } := by
  obtain ⟨good, bad, _, same, _, _, _, eq, unready, denied, approved, done⟩ := witness
  exact ⟨embedFleetRun good fixtureMerge fixtureMode, embedFleetRun bad fixtureMerge fixtureMode,
    _, (congrArg fleetState same).symm, congrArg Event.fleet eq, unready, denied, approved, done⟩

theorem undeliveredCloseRunnerControl : WrongCloseRunnerControl { fleet := .acceptsUndelivered } :=
  embedWrongClose TimedFleet.Audit.undeliveredCloseControls.1

theorem olderCheckRunnerControl : WrongCloseRunnerControl { fleet := .creditsOldCheck } :=
  embedWrongClose TimedFleet.Audit.olderCheckCannotAuthorizeCloseControl

end Engine.V7.RuleRunner

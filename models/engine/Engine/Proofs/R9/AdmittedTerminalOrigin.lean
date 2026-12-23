import Engine.Proofs.R9.TerminalMarkerAge

namespace Engine.V7.Contracts.Proofs.R9

open Engine.V6 TimedFleet

private theorem stopFamilyCurrentRow (w : World) (root key : EscalationKey) (parent row : Issue)
    (actor : StopActor)
    (rootSeen : w.dispatch.issues root.issue = some parent) (rootKey : root = parent.key root.issue)
    (known : w.dispatch.issues key.issue = some row) (exactKey : key = row.key key.issue)
    (active : row.active) :
    (w.stopFamily root parent actor).dispatch.issues key.issue = some row ∨
      (w.stopFamily root parent actor).dispatch.issues key.issue = some (row.withStop key actor) := by
  by_cases own : key.issue = root.issue
  · right
    have rowEq : row = parent := Option.some.inj ((own ▸ known).symm.trans rootSeen)
    subst parent
    have sameKey : root = key := rootKey.trans (by rw [← own]; exact exactKey.symm)
    simp [World.stopFamily, put, own, sameKey]
  · by_cases descendant : w.stopDescendant root.issue key.issue
    · right
      have notDone : row.row.status ≠ .done := by
        intro equal
        simp [Issue.active, equal] at active
      simp [World.stopFamily, put, own, descendant, known, notDone, ← exactKey]
    · left
      simp [World.stopFamily, put, own, descendant]

private theorem exactStopFamilyEndsCurrent (r : Runner Original) (boot : Boots r) (n : Nat)
    (root key : EscalationKey) (parent : Issue) (actor : StopActor)
    (current : (timed (r.state n)).current key) (lost : ¬ (timed (r.state (n+1))).current key)
    (rootSeen : (world (r.state n)).dispatch.issues root.issue = some parent)
    (rootKey : root = parent.key root.issue)
    (owner : r.owner n = .dispatch)
    (written : (world (r.state (n+1))).dispatch.issues =
      ((world (r.state n)).stopFamily root parent actor).dispatch.issues) :
    ∃ before after stop,
      (world (r.state n)).dispatch.issues key.issue = some before ∧
      (world (r.state (n+1))).dispatch.issues key.issue = some after ∧
      after.modeEpoch = before.modeEpoch ∧ after.row.status = .backlog ∧
      stop.stopped = key ∧ stop.newEpoch = key.epoch+1 ∧ after.stopped = some stop ∧ NewStop r n stop := by
  have notOld := currentRunIsNotReplaced r boot n key current
  obtain ⟨row, before, same, active⟩ := current
  rcases stopFamilyCurrentRow (world (r.state n)) root key parent row actor rootSeen rootKey before same active with stable | stopped
  · exact (lost ⟨row, by rw [written]; exact stable, same, active⟩).elim
  · let stop : StopReceipt := ⟨key, actor, key.epoch+1⟩
    have after : (world (r.state (n+1))).dispatch.issues key.issue = some (row.withStop key actor) := by
      rw [written]
      exact stopped
    have fresh : row.stopped ≠ some stop := fun stale => notOld ⟨row, before, Or.inr (Or.inl ⟨stop, stale, rfl⟩)⟩
    have epoch : (row.withStop key actor).row.basis.epoch = stop.newEpoch := by
      have stamp : key.epoch = row.row.basis.epoch := congrArg EscalationKey.epoch same
      simpa [Issue.withStop, V3.IssueRow.edit, stop] using congrArg (· + 1) stamp.symm
    exact ⟨row, row.withStop key actor, stop, before, after, rfl, rfl, rfl, rfl, rfl,
      owner, row, row.withStop key actor, before, after, same.symm, fresh, rfl, epoch⟩

private def ActiveRun (w : World) (key : EscalationKey) : Prop :=
  ∃ row, w.dispatch.issues key.issue = some row ∧ key = row.key key.issue ∧ row.active

private def FamilyStop (before after : World) (p : Part) : Prop :=
  p = .dispatch ∧ ∃ root row actor,
    before.dispatch.issues root.issue = some row ∧ root = row.key root.issue ∧
    after.dispatch.issues = (before.stopFamily root row actor).dispatch.issues

private def RunClose (s t : Fleet.State) (p : Part) (event : Fleet.Action) (key : EscalationKey) : Prop :=
  p = .dispatch ∧ ∃ before after id actor authority,
    s.engine.world.dispatch.issues key.issue = some before ∧
    t.engine.world.dispatch.issues key.issue = some after ∧
    after.modeEpoch = before.modeEpoch ∧ after.row.status = .done ∧ after.closed = some key ∧
    event = .terminal (.answer id) ∧ s.finalRequests id = some (.close key actor before.modeEpoch authority) ∧
    s.finalReplies id = none ∧ t.finalReplies id = some .committed

private def EndingWriter (s t : Fleet.State) (p : Part) (e : Fleet.Action) : Prop :=
  ∀ key, ActiveRun s.engine.world key →
    ActiveRun t.engine.world key ∨ FamilyStop s.engine.world t.engine.world p ∨ RunClose s t p e key

private theorem frameActive {s t : World} (same : t.dispatch.issues = s.dispatch.issues)
    {key : EscalationKey} (current : ActiveRun s key) : ActiveRun t key := by
  rwa [ActiveRun, same]

private theorem editKeepsOperationalRow {s t : World} {i : IssueId} {before after : Issue}
    (known : s.dispatch.issues i = some before)
    (write : t.dispatch.issues = put s.dispatch.issues i (some after))
    (sameKey : before.key i = after.key i) (sameActive : before.active → after.active)
    {key : EscalationKey} (current : ActiveRun s key) : ActiveRun t key := by
  obtain ⟨row, seen, exactKey, active⟩ := current
  by_cases owns : key.issue = i
  · rw [owns] at seen exactKey
    have eq := Option.some.inj (seen.symm.trans known)
    subst row
    refine ⟨after, ?_, ?_, sameActive active⟩
    · simp [write, owns, put]
    · rw [owns]; exact exactKey.trans sameKey
  · exact ⟨row, by simpa [write, put, owns] using seen, exactKey, active⟩

private theorem inactiveRowChangeKeepsOtherRuns {s t : World} {i : IssueId} {before : Option Issue} {after : Issue}
    (known : s.dispatch.issues i = before)
    (write : t.dispatch.issues = put s.dispatch.issues i (some after))
    (inactive : ∀ row, before = some row → ¬ row.active)
    {key : EscalationKey} (current : ActiveRun s key) : ActiveRun t key := by
  obtain ⟨row, seen, exactKey, active⟩ := current
  have different : key.issue ≠ i := by
    intro same
    rw [same, known] at seen
    exact inactive row seen active
  exact ⟨row, by simpa [write, put, different] using seen, exactKey, active⟩

private theorem someInactive {row : Issue} (off : ¬ row.active) : ∀ a, some row = some a → ¬ a.active := by
  intro a same
  cases Option.some.inj same
  exact off

private theorem todoOff {row : Issue} (status : row.row.status = .todo) : ¬ row.active := by
  simp [Issue.active, status]

private theorem admissionAnswerNeedsTodo {row next : V3.IssueRow} {basis : V3.Basis} {grant : V3.Grant}
    (applied : V3.grantAdmission row basis true = some (next, grant)) : row.status = .todo := by
  unfold V3.grantAdmission at applied
  split at applied
  · exact (by assumption : _ ∧ _ ∧ _).2.1
  · cases applied

private theorem worldNonterminalWriter {s t : World} {p e}
    (move : Move s p e t) (allowed : Fleet.allowCore (.engine e)) :
    ∀ key, ActiveRun s key → ActiveRun t key := by
  cases move <;> first
  | exact fun _ old => frameActive rfl old
  | contradiction
  | skip
  case create =>
    exact fun _ live => inactiveRowChangeKeepsOtherRuns (by assumption) rfl (by intro _ impossible; cases impossible) live
  case resume =>
    expose_names
    exact fun _ live => inactiveRowChangeKeepsOtherRuns found rfl (someInactive (by simp [Issue.active, stopped])) live
  case reparent =>
    expose_names
    exact fun _ live => editKeepsOperationalRow found rfl
      (by simp [Issue.key, V3.IssueRow.edit]) (by simpa [Issue.active, V3.IssueRow.edit]) live
  case recordBasis =>
    exact fun _ live => editKeepsOperationalRow (by assumption) rfl rfl (fun h => h) live
  case fenceMode =>
    exact fun _ live => editKeepsOperationalRow (by assumption) rfl rfl (fun h => h) live

private theorem fleetEndingWriter {s t : Fleet.State} {p e} (move : Fleet.Step s p e t) :
    EndingWriter s t p e := by
  cases move <;> try solve | exact fun _ live => Or.inl (frameActive rfl live)
  case engine =>
    cases ‹V7.Step _ _ _ _› <;> try solve | exact fun _ live => Or.inl (frameActive rfl live)
    case engine => exact fun key live => Or.inl (worldNonterminalWriter (by assumption) (by assumption) key live)
    case stopForChild =>
      expose_names
      exact fun _ _ => Or.inr (Or.inl ⟨rfl, _, _, _, found, epoch, rfl⟩)
  case work =>
    cases ‹WorkStep _ _ _ _› <;> first | exact fun _ live => Or.inl (frameActive rfl live) | contradiction
  case admission =>
    cases ‹Admission.Step _ _ _ _› <;> first
    | exact fun _ live => Or.inl (frameActive rfl live)
    | contradiction
    | skip
    case stopWaiting =>
      expose_names
      exact fun _ _ => Or.inr (Or.inl ⟨rfl, _, _, _, found, rfl, rfl⟩)
    case answer =>
      unfold Admission.State.answer
      split <;> try solve | exact fun _ live => Or.inl (frameActive rfl live)
      split <;> try solve | exact fun _ live => Or.inl (frameActive rfl live)
      split <;> try solve | exact fun _ live => Or.inl (frameActive rfl live)
      exact fun _ live => Or.inl (inactiveRowChangeKeepsOtherRuns (by assumption) rfl
        (someInactive (todoOff (admissionAnswerNeedsTodo (by assumption)))) live)
  case terminal =>
    cases ‹TerminalStep _ _ _ _› <;> first
    | exact fun _ live => Or.inl (frameActive rfl live)
    | contradiction
    | skip
    case accept =>
      cases ‹TerminalCommit _ _ _›
      case stop => expose_names; exact fun _ _ => Or.inr (Or.inl ⟨rfl, _, _, _, found, epoch, rfl⟩)
      case close =>
        expose_names
        intro key live
        obtain ⟨before, known, keyed, active⟩ := live
        by_cases owns : key.issue = key_1.issue
        · rw [owns] at known keyed
          have sameRow := Option.some.inj (known.symm.trans found)
          subst before
          have sameKey := keyed.trans epoch.symm
          subst key
          exact Or.inr (Or.inr ⟨rfl, x, { x with row := x.row.edit .done true, closed := some key_1 },
            id, actor, authority, found, by simp [put], rfl, rfl, rfl, rfl,
            by rw [← currentMode]; exact sent, pending, by simp [put]⟩)
        · exact Or.inl ⟨before, by simpa [put, owns] using known, keyed, active⟩

private def TimedEndingWriter (s t : TimedFleet.State) (p : Part) (e : Option TimedFleet.Event) : Prop :=
  ∀ key, ActiveRun s.fleet.engine.world key →
    ActiveRun t.fleet.engine.world key ∨ FamilyStop s.fleet.engine.world t.fleet.engine.world p ∨
      ∃ id, e = some (.base (.terminal (.answer id))) ∧
        RunClose s.fleet t.fleet p (.terminal (.answer id)) key

private theorem timedEndingWriter {s t : TimedFleet.State} {p e} (move : TimedFleet.Step s p e t) :
    TimedEndingWriter s t p (some e) := by
  intro key live
  rcases fleetEndingWriter (TimedFleet.projectsFleet move) key live with active | stop | close
  · exact Or.inl active
  · cases e <;> try exact Or.inr (Or.inl stop)
    change Part.daemon = .dispatch ∧ _ at stop
    cases stop.1
  · obtain ⟨owner, before, after, id, actor, authority, known, found, mode, status, closed, label, req, fresh, wrote⟩ := close
    cases e <;> try cases label
    exact Or.inr (Or.inr ⟨id, rfl, owner, before, after, id, actor, authority, known, found,
      mode, status, closed, rfl, req, fresh, wrote⟩)

private theorem timedTableStable {s t : TimedFleet.State} {p e}
    (same : t.fleet.engine.world.dispatch.issues = s.fleet.engine.world.dispatch.issues) :
    TimedEndingWriter s t p e :=
  fun _ prior => Or.inl (frameActive same prior)

private theorem observedEndingWriter {s t : TimedFleet.State} {p e label}
    (move : AdmissionControls.DispatchObservation s e t) :
    TimedEndingWriter s t p label := by
  cases move <;> try solve | exact timedTableStable rfl
  intro _ live
  exact Or.inl (inactiveRowChangeKeepsOtherRuns (by assumption) rfl (someInactive (todoOff (by assumption))) live)

private theorem trainEndingWriter {flag z s p e next t part label}
    (move : NativeFinalization.StepWith flag z s p e next t) :
    TimedEndingWriter s t part label := by
  cases move <;> try solve | exact timedTableStable rfl
  case observeOpen => unfold NativeFinalization.observeOpenFleet; split <;> try solve | exact timedTableStable rfl
  case record => unfold NativeFinalization.recordFleet; split <;> try solve | exact timedTableStable rfl
  all_goals
    intro _ live
    exact Or.inl (editKeepsOperationalRow (by assumption) rfl rfl (fun active => active) live)

private theorem attachedEndingWriter (s : TimedFleet.State) (issue : IssueId) (next old : OpaqueModeDrain.State)
    (observes : RuleRunner.observeMode s issue old) {p e} :
    TimedEndingWriter s (RuleRunner.reflectMode s issue next) p e := by
  obtain ⟨row, found, _, _⟩ := observes
  change s.fleet.engine.world.dispatch.issues issue = some row at found
  intro _ live
  apply Or.inl
  apply editKeepsOperationalRow (after := { row with modeEpoch := next.epoch, stepless := RuleRunner.modeIsA2 next })
    found _ rfl (fun active => active) live
  change put s.fleet.engine.world.dispatch.issues issue
    (s.fleet.engine.world.dispatch.issues issue |>.map _) = _
  rw [found]
  rfl

private theorem drainEndingWriter {s t : NativeDrain.State} {f g p e issue label}
    (move : NativeDrain.Step s f p e t g) (scope : e.cutoverIssue = some issue) :
    TimedEndingWriter f g p label := by
  cases move <;> try solve | exact timedTableStable rfl
  case fleet => cases scope
  case cancelWorkerReservation =>
    unfold NativeDrain.writeWorkerRedecision
    split <;> exact timedTableStable rfl
  all_goals
    intro _ live
    exact Or.inl (editKeepsOperationalRow (by assumption) rfl rfl (fun active => active) live)

private theorem readyEndingWriter {s : TimedFleet.State} {id ticket w p label}
    (ready : Move (NativeDrain.world s) .daemon (.receiveRunning id) w) :
    TimedEndingWriter s (NativeTiming.acceptReady s id ticket w) p label := by
  cases ready
  unfold NativeTiming.acceptReady
  split <;> exact timedTableStable rfl

private theorem nativeEndingWriter {s t : RuleRunner.State} {p e} (move : RuleRunner.Step Original s p e t) :
    TimedEndingWriter s.fleet t.fleet p (timedEvent e) := by
  cases move <;> try solve | exact timedTableStable rfl
  case fleet => exact timedEndingWriter (Audit.originalStep (by assumption))
  case mode => exact attachedEndingWriter _ _ _ _ (by assumption)
  case admission =>
    cases ‹AdmissionControls.MoveWith _ _ _ _ _› <;> first
    | exact timedEndingWriter (by assumption)
    | exact observedEndingWriter (by assumption)
    | contradiction
  case gap =>
    cases ‹GapControls.Step _ _ _ _ _› <;> first
    | exact timedTableStable rfl
    | exact timedEndingWriter (by assumption)
    | contradiction
  case parent =>
    rcases ParentCapacityControls.originalMoves (by assumption) with actual | ⟨_, observed⟩
    · exact timedEndingWriter actual
    · exact observedEndingWriter observed
  case acceptReady => exact readyEndingWriter (by assumption)
  case recoverReady => exact readyEndingWriter (by assumption)
  case workerClock =>
    cases ‹NativeWorker.Step _ _ _ _ _ _ _ _ _› <;> exact timedTableStable rfl
  case workerDueSource =>
    cases ‹WorkerDueSource.Step _ _ _ _ _ _ _› <;> exact timedTableStable rfl
  case drain => exact drainEndingWriter (by assumption) (by assumption)
  case dutyInput =>
    cases ‹NativeDuties.DutyIntake _ _ _ _ _ _ _ _ _ _› <;> try solve | exact timedTableStable rfl
    cases ‹NativeDuties.Step _ _ _ _ _ _ _ _›
    cases ‹NativeDuties.Duty› <;> exact timedTableStable rfl
  case trainInput =>
    rcases (‹NativeFinalization.Intake _ _ _ _ _ _›).effectOrUnchanged with actual | ⟨_, rfl⟩
    · exact trainEndingWriter actual
    · exact timedTableStable rfl
  case duties =>
    cases ‹NativeDuties.Step _ _ _ _ _ _ _ _› <;> try solve | exact timedTableStable rfl
    case delivery => contradiction
    case check =>
      intro _ live
      exact Or.inl (editKeepsOperationalRow (by assumption) rfl rfl (fun active => active) live)
    case finalized =>
      have frame := trainEndingWriter ‹NativeFinalization.Step _ _ _ _ _ _›
      intro key live
      exact frame key live
  case finalization => exact trainEndingWriter (by assumption)
  case creditWrongDelivery => simp [RuleRunner.Rules.creditsWrongDelivery] at *
  case eligibility =>
    expose_names
    rcases applied with ⟨_, rfl⟩ | ⟨_, rfl⟩
    · exact timedEndingWriter (Audit.originalStep publish)
    · exact timedTableStable rfl

/-- The first edge ending an admitted run is the actual family stop or
committed close. The edge keeps that row's mode epoch. -/
theorem actualTerminalRunExit (r : Runner Original) (boot : Boots r) (n : Nat) (key : EscalationKey)
    (current : (timed (r.state n)).current key) (lost : ¬ (timed (r.state (n+1))).current key) :
    r.owner n = .dispatch ∧ ∃ before after,
      (world (r.state n)).dispatch.issues key.issue = some before ∧
      (world (r.state (n+1))).dispatch.issues key.issue = some after ∧
      after.modeEpoch = before.modeEpoch ∧
      ((after.row.status = .backlog ∧ ∃ stop, stop.stopped = key ∧ stop.newEpoch = key.epoch + 1 ∧
        after.stopped = some stop ∧ NewStop r n stop) ∨
      (after.row.status = .done ∧ after.closed = some key ∧
        ∃ id actor authority, (fleet (r.state n)).finalRequests id = some (.close key actor before.modeEpoch authority) ∧
          Seen r n (.base (.terminal (.answer id))) ∧ (fleet (r.state n)).finalReplies id = none ∧
          (fleet (r.state (n+1))).finalReplies id = some .committed)) := by
  have frame : TimedEndingWriter (timed (r.state n)) (timed (r.state (n+1))) (r.owner n) (timedEvent (r.event n)) := by
    cases sender : r.senderEvent n with
    | some action => rw [((r.senderMoveAt n action).mp sender).2.1]; exact timedTableStable rfl
    | none =>
      have actual := r.valid n
      rw [sender] at actual
      exact nativeEndingWriter (by simpa only [Runner.policy, ite_self] using actual.1)
  rcases frame key current with still | ⟨owner, root, parent, actor, known, exactKey, written⟩ | ⟨id, label, close⟩
  · exact (lost still).elim
  · obtain ⟨before, after, stop, read, wrote, mode, status, scope, epoch, saved, proof⟩ :=
      exactStopFamilyEndsCurrent r boot n root key parent actor current lost known exactKey owner written
    exact ⟨owner, before, after, read, wrote, mode, Or.inl ⟨status, stop, scope, epoch, saved, proof⟩⟩
  · obtain ⟨owner, before, after, reply, actor, authority, read, wrote, mode, status, closed, chosen, req, fresh, committed⟩ := close
    have same : id = reply := TerminalAction.answer.inj (Fleet.Action.terminal.inj chosen)
    subst reply
    exact ⟨owner, before, after, read, wrote, mode, Or.inr ⟨status, closed, id, actor, authority, req, label, fresh, committed⟩⟩

#print axioms actualTerminalRunExit

end Engine.V7.Contracts.Proofs.R9

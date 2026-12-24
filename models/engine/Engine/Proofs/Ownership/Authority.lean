import Engine.Contracts

namespace Engine.V7.Contracts.Ownership

open Engine.V6 TimedFleet

private theorem observationFrame {s t : TimedFleet.State} {e}
    (move : AdmissionControls.DispatchObservation s e t) (f : FleetFact)
    (other : Part.dispatch ≠ f.owner) : t.read f = s.read f := by
  cases move <;> cases f <;> first | rfl | exact (other rfl).elim | next fact =>
    cases fact <;> first | rfl | exact (other rfl).elim

private theorem drainFleetFrame {s t f next p e} (move : NativeDrain.Step s f p e t next)
    (fact : FleetFact) (other : p ≠ fact.owner) : next.read fact = f.read fact := by
  cases move <;> try solve
  | exact writesOnlyOwnedFacts (by assumption) fact other
  | rfl
  case cancelWorkerReservation =>
    expose_names
    cases successor <;> try rfl
    cases fact <;> first | rfl | exact (other rfl).elim | next field =>
      cases field <;> first | rfl | exact (other rfl).elim
  all_goals
    cases fact <;> first | rfl | exact (other rfl).elim | next field =>
      cases field <;> first | rfl | exact (other rfl).elim

private theorem trainFleetFrame {s t f next p e} (move : NativeFinalization.Step s f p e t next)
    (fact : FleetFact) (other : p ≠ fact.owner) : next.read fact = f.read fact := by
  cases move <;> try rfl
  case observeOpen =>
    unfold NativeFinalization.observeOpenFleet
    split
    · cases fact <;> first | rfl | exact (other rfl).elim | next field =>
        cases field <;> first | rfl | exact (other rfl).elim
    · rfl
  case record key result x found outcome fresh =>
    by_cases selected : s.selected (key.issue, key.pr) = some key.revision
    · simp only [NativeFinalization.recordFleet, ite_eq_left selected]
      cases fact <;> first | rfl | exact (other rfl).elim | next field =>
        cases field <;> first | rfl | exact (other rfl).elim
    · simp [NativeFinalization.recordFleet, selected]
  all_goals first
  | rfl
  | (cases fact <;> first | rfl | exact (other rfl).elim | next field =>
      cases field <;> first | rfl | exact (other rfl).elim)

private theorem dutyFleetFrame {s t f next z z' p e} (move : NativeDuties.Step s f z p e t next z')
    (fact : FleetFact) (other : p ≠ fact.owner) : next.read fact = f.read fact := by
  cases move
  case delivery =>
    cases ‹NativeDuties.Duty› <;>
      (cases fact <;> first | rfl | exact (other rfl).elim)
  case finalized =>
    refine Eq.trans ?_ (trainFleetFrame (by assumption) fact other)
    cases fact <;> first | rfl | exact (other rfl).elim | next field =>
      cases field <;> first | rfl | exact (other rfl).elim
  all_goals
    cases fact <;> first | rfl | exact (other rfl).elim | next field =>
      cases field <;> first | rfl | exact (other rfl).elim

private theorem modeControlFrame {s t p e} (move : OpaqueModeDrain.Step .original s p e t)
    (other : p ≠ .dispatch) :
    t.phase = s.phase ∧ t.epoch = s.epoch ∧ t.dispositions = s.dispositions ∧ t.process = s.process := by
  cases move <;> first | exact ⟨rfl, rfl, rfl, rfl⟩ | exact (other rfl).elim

private theorem modeFleetFrame (s : RuleRunner.State) (i : IssueId) {t p e}
    (move : OpaqueModeDrain.Step .original s.mode p e t) (before : RuleRunner.observeMode s.fleet i s.mode)
    (fact : FleetFact) (other : p ≠ fact.owner) : (RuleRunner.reflectMode s.fleet i t).read fact = s.fleet.read fact := by
  cases fact <;> try rfl
  case core f =>
    cases f <;> try rfl
    case issue =>
      obtain ⟨phase, epoch, _, _⟩ := modeControlFrame move other
      obtain ⟨row, rowAt, stamp, mode⟩ := before
      change (fun j => if j = i then
        (s.fleet.fleet.engine.world.dispatch.issues i).map
          (fun x => { x with modeEpoch := t.epoch, stepless := RuleRunner.modeIsA2 t })
        else s.fleet.fleet.engine.world.dispatch.issues j) = s.fleet.fleet.engine.world.dispatch.issues
      funext j
      by_cases h : j = i
      · subst j
        simp only [rowAt, Option.map_some, epoch, ← stamp,
          show RuleRunner.modeIsA2 t = RuleRunner.modeIsA2 s.mode by unfold RuleRunner.modeIsA2; rw [phase], ← mode]
        rfl
      · exact ite_eq_right h

private theorem readyFleetFrame {s : TimedFleet.State} {id : SessionId} {ticket : StartClock} {next : World}
    (move : Move s.fleet.engine.world .daemon (.receiveRunning id) next) (fact : FleetFact)
    (other : Part.daemon ≠ fact.owner) :
    (NativeTiming.acceptReady s id ticket next).read fact = s.read fact := by
  cases fact
  case core f =>
    have owned := everyWriteUsesFactOwner move f other
    unfold TimedFleet.State.read NativeTiming.acceptReady
    split
    · cases f <;> first | exact (other rfl).elim | exact owned
    · exact owned
  all_goals first | rfl | exact (other rfl).elim

private theorem fleetOwnership {s t : RuleRunner.State} {p e} (move : RuleRunner.Step Original s p e t)
    (fact : FleetFact) (other : p ≠ fact.owner) : t.fleet.read fact = s.fleet.read fact := by
  cases move <;> try rfl
  case fleet => exact writesOnlyOwnedFacts (Audit.originalStep (by assumption)) fact other
  case mode => exact modeFleetFrame _ _ (by assumption) (by assumption) fact other
  case admission =>
    cases ‹AdmissionControls.MoveWith _ _ _ _ _›
    · exact writesOnlyOwnedFacts (by assumption) fact other
    · exact observationFrame (by assumption) fact other
    all_goals contradiction
  case gap =>
    cases ‹GapControls.Step _ _ _ _ _› <;> first
    | rfl
    | exact writesOnlyOwnedFacts (by assumption) fact other
  case parent =>
    rcases ParentCapacityControls.originalMoves (by assumption) with actual | ⟨rfl, observed⟩
    · exact writesOnlyOwnedFacts actual fact other
    · exact observationFrame observed fact other
  case acceptReady => exact readyFleetFrame (by assumption) fact other
  case recoverReady => exact readyFleetFrame (by assumption) fact other
  case redeliverReady => cases ‹Original.fleet = .redeliversWorkerFirstTurn›
  case applyStop =>
    cases fact <;> first | rfl | exact (other rfl).elim | next f =>
      cases f <;> first | rfl | exact (other rfl).elim
  case expireQueue =>
    cases fact <;> first | rfl | exact (other rfl).elim | next f =>
      cases f <;> first | rfl | exact (other rfl).elim
  case workerClock =>
    cases ‹NativeWorker.Step _ _ _ _ _ _ _ _ _› <;> try rfl
    cases fact <;> first | rfl | exact (other rfl).elim | next f =>
      cases f <;> first | rfl | exact (other rfl).elim
  case workerDueSource =>
    cases ‹WorkerDueSource.Step _ _ _ _ _ _ _› <;>
      (cases fact <;> first | rfl | exact (other rfl).elim | next f =>
        cases f <;> first | rfl | exact (other rfl).elim)
  case applyCarriedWorkerNudge =>
    unfold RuleRunner.State.applyCarriedWorkerNudge
    cases fact <;> first | rfl | exact (other rfl).elim | next f =>
      cases f <;> first | rfl | exact (other rfl).elim
  case replaceSilent =>
    cases fact <;> first | rfl | exact (other rfl).elim | next f =>
      cases f <;> first | rfl | exact (other rfl).elim
  case drain => exact drainFleetFrame (by assumption) fact other
  case dutyInput =>
    cases ‹NativeDuties.DutyIntake _ _ _ _ _ _ _ _ _ _› <;>
      first | rfl | exact dutyFleetFrame (by assumption) fact other
  case trainInput =>
    cases ‹NativeFinalization.Intake _ _ _ _ _ _› <;>
      first | rfl | exact trainFleetFrame (by assumption) fact other
  case duties => exact dutyFleetFrame (by assumption) fact other
  case finalization => exact trainFleetFrame (by assumption) fact other
  case eligibility =>
    expose_names
    rcases applied with ⟨_, rfl⟩ | ⟨_, rfl⟩
    · exact writesOnlyOwnedFacts (Audit.originalStep publish) fact other
    · rfl
  case openChoice =>
    cases fact <;> first | rfl | exact (other rfl).elim | next f =>
      cases f <;> first | rfl | exact (other rfl).elim
  case creditWrongDelivery => expose_names; simp [RuleRunner.Rules.creditsWrongDelivery] at fault
  case retireOlder =>
    cases fact <;> first | rfl | exact (other rfl).elim | next f =>
      cases f <;> first | rfl | exact (other rfl).elim

private def LaneFrames (s t : RuleRunner.State) (p : Part) (e : RuleRunner.Event) : Prop :=
    (p ≠ .dispatch → t.mode.phase = s.mode.phase ∧ t.mode.epoch = s.mode.epoch ∧
      t.mode.dispositions = s.mode.dispositions ∧ t.mode.process = s.mode.process) ∧
    (∀ id effect, t.mode.effects id = some effect → s.mode.effects id ≠ some effect →
      p = effect.kind.producer) ∧
    (∀ id effect, s.mode.effects id = some effect → t.mode.receipts id ≠ s.mode.receipts id →
      p = effect.kind.consumer) ∧
    (p ≠ .daemon → (t.gap.map fun c => (c.observed, c.connected, c.acknowledged)) =
      (s.gap.map fun c => (c.observed, c.connected, c.acknowledged)) ∧
      (t.request.map RequestTransport.Cursor.receipt) = (s.request.map RequestTransport.Cursor.receipt) ∧
      (t.request.map RequestTransport.Cursor.timedOut) = (s.request.map RequestTransport.Cursor.timedOut)) ∧
    (p ≠ .dispatch → (t.gap.map GapControls.Cursor.published) = (s.gap.map GapControls.Cursor.published)) ∧
    (∀ c d, s.request = some c → t.request = some d → c.wire ≠ d.wire →
      ((e = .request (.publish c.id) ∨ ∃ reply, e = .request (.replay c.id reply) ∧ d.wire = some reply) ∧
        p = .dispatch ∧ d.wire = (fleet s).workReplies c.id) ∨
      ((e = .request (.receive c.id) ∨ e = .request (.lose c.id)) ∧
        p = .daemon ∧ d.wire = none ∧ (fleet t).workReplies = (fleet s).workReplies)) ∧
    (t.mode.landed ≠ s.mode.landed → ∃ id, e = .mode (.landAuthorizedMerge id) ∧ p = .agent) ∧
    (t.merge ≠ s.merge → ∃ event, e = .merge event) ∧
    (∀ event, e = .merge event → t.fleet = s.fleet ∧ t.mode = s.mode ∧
      t.gap = s.gap ∧ t.request = s.request) ∧
    t.modeIssue = s.modeIssue ∧ (t.request.map RequestTransport.Cursor.id) = (s.request.map RequestTransport.Cursor.id)

private theorem modeEffectOwner {s t p e} (move : OpaqueModeDrain.Step .original s p e t) :
    (∀ id effect, t.effects id = some effect → s.effects id ≠ some effect → p = effect.kind.producer) ∧
    (∀ id effect, s.effects id = some effect → t.receipts id ≠ s.receipts id → p = effect.kind.consumer) := by
  constructor
  · intro id effect found changed
    cases move <;> try exact (changed found).elim
    case queue queued _ _ _ _ =>
      by_cases eq : id = queued.id
      · have same := Option.some.inj (by simpa [OpaqueModeDrain.State.enqueue, put, eq] using found)
        subst effect
        rfl
      · exact (changed (by simpa [OpaqueModeDrain.State.enqueue, put, eq] using found)).elim
  · intro id effect found changed
    cases move <;> try exact (changed rfl).elim
    case commit queued _ sent _ _ =>
      by_cases eq : id = queued.id
      · subst id
        have same := Option.some.inj (sent.symm.trans found)
        subst effect
        rfl
      · exact (changed (by simp [OpaqueModeDrain.State.recordCommit, put, eq])).elim

private theorem laneFrames {s t p e} (move : RuleRunner.Step Original s p e t) : LaneFrames s t p e := by
  cases move
  case mode =>
    expose_names
    obtain ⟨queue, commit⟩ := modeEffectOwner move
    have control := modeControlFrame move
    have landing : t.landed ≠ s.mode.landed → ∃ id, e = .landAuthorizedMerge id ∧ p = .agent := by
      cases move <;> first | exact fun bad => (bad rfl).elim | exact fun _ => ⟨_, rfl, rfl⟩
    cases gap : s.gap <;> simp [LaneFrames, gap] <;> grind
  case gap =>
    expose_names
    cases move <;> simp [LaneFrames, tracked, GapControls.State.afterFleet, GapControls.State.reconcile,
      GapControls.State.cursor, GapControls.Cursor.withFleet] <;> grind
  case request =>
    expose_names
    cases move <;> simp [LaneFrames, tracked] <;> grind
  case drain =>
    expose_names
    cases marked : s.gap <;> simp [LaneFrames, marked] <;> grind
  case expireQueue =>
    refine ⟨fun _ => ⟨rfl, rfl, rfl, rfl⟩, fun _ _ h notSame => (notSame h).elim,
      fun _ _ _ changed => (changed rfl).elim, fun _ => ⟨rfl, rfl, rfl⟩, fun _ => rfl,
      ?_, fun changed => (changed rfl).elim, fun changed => (changed rfl).elim, ?_, rfl, rfl⟩
    · intro a b actual next changed
      have same := Option.some.inj (actual.symm.trans next)
      exact (changed (congrArg RequestTransport.Cursor.wire same)).elim
    · intro event impossible
      cases impossible
  case eligibility =>
    cases marked : s.gap <;> simp [LaneFrames, marked] <;> grind
  case applyStop =>
    cases marked : s.gap <;>
      simp [LaneFrames, RuleRunner.Rules.stopGap, marked, GapControls.State.reconcile, GapControls.State.cursor,
        GapControls.Cursor.withFleet] <;> grind
  case applyCarriedWorkerNudge =>
    simp [LaneFrames, RuleRunner.State.applyCarriedWorkerNudge] <;> grind
  all_goals simp [LaneFrames] <;> grind

theorem singleOwner (r : Runner Original) : singleOwnership r := by
  intro n
  cases tag : r.senderEvent n with
  | none =>
    have move := r.valid n
    rw [tag] at move
    have valid : RuleRunner.Step Original (r.state n) (r.owner n) (r.event n) (r.state (n+1)) := by
      simpa [Runner.policy] using (move.1 : RuleRunner.Step (r.policy n) _ _ _ _)
    exact ⟨fleetOwnership valid, laneFrames valid⟩
  | some action =>
    obtain ⟨label, same, _⟩ := (r.senderMoveAt n action).mp tag
    rw [same, label]
    simp <;> grind

theorem r9Ownership : R9Ownership := fun r _ _ _ _ => singleOwner r

#print axioms singleOwner
#print axioms r9Ownership

end Engine.V7.Contracts.Ownership

import Engine.Contracts

namespace Engine.V7.Contracts.Ownership

open Engine.V6 TimedFleet

private def ReleaseEvent : TimedFleet.Event → Prop
  | .finishRelease _ | .send _ | .start .. | .worker .. | .base (.engine (.enqueue _)) => True
  | _ => False

private theorem releaseRoute {s t : RuleRunner.State} {p event e}
    (move : RuleRunner.Step Original s p event t) (seen : timedEvent event = some e)
    (release : ReleaseEvent e) : TimedFleet.Step s.fleet p e t.fleet := by
  cases move <;> simp [timedEvent, RuleRunner.Event.capturedFleet] at seen
  case fleet =>
    subst e
    exact Audit.originalStep (by assumption)
  case admission =>
    subst e
    cases ‹AdmissionControls.MoveWith _ _ _ _ _›
    · assumption
    · cases ‹AdmissionControls.DispatchObservation _ _ _› <;> contradiction
    all_goals contradiction
  case gap =>
    cases ‹GapControls.Step _ _ _ _ _› <;> simp at seen
    subst e
    assumption
  case parent =>
    subst e
    rcases ParentCapacityControls.originalMoves (by assumption) with actual | ⟨_, observed⟩
    · exact actual
    · cases observed <;> contradiction
  case acceptReady => subst e; contradiction
  case recoverReady => subst e; contradiction
  case dutyInput =>
    cases ‹NativeDuties.Duty› <;> simp at seen
    subst e
    contradiction
  case duties =>
    cases ‹NativeDuties.Event› <;> simp [NativeDuties.Event.timedEvent] at seen
    · cases ‹NativeDuties.Duty› <;> simp at seen
      subst e
      contradiction
    all_goals subst e; contradiction
  case eligibility =>
    simp [RuleRunner.EligibilityVerdict.event] at seen
    subst e
    contradiction
  case creditWrongDelivery => expose_names; simp [RuleRunner.Rules.creditsWrongDelivery] at fault
  case dropFinalization => simp [NativeDuties.Event.timedEvent] at seen
  case dropChildFailureDuty | gapDropChildFailureDuty =>
    cases (‹RuleRunner.ChildFailureDrop Original _ _ _ _›).fault

private theorem releaseAt (r : Runner Original) (n : Nat) (e : TimedFleet.Event) (seen : Seen r n e)
    (release : ReleaseEvent e) : TimedFleet.Step (timed (r.state n)) (r.owner n) e (timed (r.state (n+1))) := by
  have step := r.nativeStepAt n _ rfl (by
    intro a bad
    unfold Seen at seen
    rw [bad] at seen
    cases seen)
  have plain : r.policy n = Original := by simp [Runner.policy]
  rw [plain] at step
  exact releaseRoute step seen release

private theorem releaseFinishes {s t : TimedFleet.State} {p episode}
    (step : TimedFleet.Step s p (.finishRelease episode) t) :
    s.fleet.release = .active episode ∧ (∃ actor, s.releaseActor = some actor) ∧ t.fleet.release = .ready episode := by
  cases step
  cases ‹Fleet.Step _ _ _ _›
  exact ⟨by assumption, ⟨_, by assumption⟩, rfl⟩

private theorem cannotStartDuringRelease {s t : TimedFleet.State} {p e episode}
    (step : TimedFleet.Step s p e t) (paused : s.fleet.release = .active episode)
    (starts : match e with | .send _ | .start .. | .worker .. => True | _ => False) : False := by
  cases step <;> try contradiction
  all_goals
    cases ‹Fleet.Step _ _ _ _›
    have openGate : s.fleet.startsOpen := by
      first | exact (by assumption : s.fleet.startsOpen ∧ _).1 | assumption
    obtain ⟨last, running⟩ := openGate
    cases paused.symm.trans running

theorem releaseSafe (r : Runner Original) : ReleaseSafe r := by
  refine ⟨fun n e seen => releaseFinishes (releaseAt r n _ seen trivial), ?_⟩
  intro n episode paused
  constructor
  · rintro ⟨id, seen⟩
    exact cannotStartDuringRelease (releaseAt r n _ seen trivial) paused trivial
  · rintro ⟨key, id, seen | seen⟩
    all_goals exact cannotStartDuringRelease (releaseAt r n _ seen trivial) paused trivial

private theorem enqueueFrame {s t : TimedFleet.State} {p k}
    (step : TimedFleet.Step s p (.base (.engine (.enqueue k))) t) :
    k.current s.fleet.engine.world ∧
      t.fleet.engine.world.daemon.exhausted = s.fleet.engine.world.daemon.exhausted := by
  cases step
  cases ‹Fleet.Step _ _ _ _›
  cases ‹V7.Step _ _ _ _› <;> exact ⟨by assumption, rfl⟩

theorem routeNotice (r : Runner Original) : RouteNotice r := by
  intro n key owner target notice
  have ⟨current, stable⟩ := enqueueFrame (releaseAt r n _ notice.1 trivial)
  rcases notice.2 with ⟨actor, issue, _, _⟩ | ⟨_, _, fabricated⟩
  · exact ⟨actor, issue, current⟩
  · have sizes := congrArg List.length (stable.symm.trans fabricated)
    simp at sizes

private def OlderEnded (s : RuleRunner.State) (key : EscalationKey) : Prop :=
  ∀ id a, (world s).daemon.attempts id = some a → a.key.issue = key.issue →
    a.key.epoch < key.epoch → a.phase = .ended

private def EpochGuard (s : RuleRunner.State) : TimedFleet.Event → Prop
  | .start key _ | .worker key _ => OlderEnded s key
  | .send id | .connected id =>
    ∀ a, (world s).daemon.attempts id = some a → s.fleet.current a.key ∧ OlderEnded s a.key
  | _ => True

private theorem originalEndsOlder {s : RuleRunner.State} {key : EscalationKey}
    (allowed : Original.permitsEpoch s.fleet key) : OlderEnded s key :=
  allowed.resolve_right (by intro mutant; cases mutant)

private theorem directEpochGuard {s : RuleRunner.State} {t : TimedFleet.State} {limits : Limits}
    {e : TimedFleet.Event} (configured : s.native.limits = some limits)
    (guard : Original.permitsNativeFleet s e t) : EpochGuard s e := by
  simp only [RuleRunner.Rules.permitsNativeFleet, configured] at guard
  cases e <;> try exact trivial
  case start => exact originalEndsOlder guard.2.2.1
  case worker => exact originalEndsOlder guard.2.2.1
  case send =>
    intro a found
    obtain ⟨current, older⟩ := guard.2.2 a found
    exact ⟨current.resolve_right (by intro mutant; cases mutant.1), originalEndsOlder older⟩
  case connected => exact guard.2.elim

private theorem composedEpochGuard {s t : RuleRunner.State} {p e event limits}
    (edge : RuleRunner.Step Original s p event t) (seen : timedEvent event = some e)
    (configured : s.native.limits = some limits) : EpochGuard s e := by
  cases edge <;> simp [timedEvent, RuleRunner.Event.capturedFleet] at seen
  case acceptReady =>
    subst e
    expose_names
    intro a found
    obtain rfl := Option.some.inj (found.symm.trans pending.2.2)
    exact ⟨current.1.resolve_right (by intro mutant; cases mutant.1),
      originalEndsOlder (current.2.resolve_left (by intro no; rw [configured] at no; cases no))⟩
  case recoverReady =>
    subst e
    expose_names
    intro a found
    obtain rfl := Option.some.inj (found.symm.trans live.1.2.2)
    exact ⟨current.1.resolve_right (by intro mutant; cases mutant.1),
      originalEndsOlder (current.2.resolve_left (by intro no; rw [configured] at no; cases no))⟩
  case gap =>
    cases ‹GapControls.Event› <;> simp at seen
    subst e
    exact directEpochGuard configured
      (by simpa only [RuleRunner.Rules.permitsNativeGap, configured] using
        (‹Original.permitsNativeGap s _ _›))
  case eligibility =>
    simp [RuleRunner.EligibilityVerdict.event] at seen
    subst e
    trivial
  case dutyInput =>
    cases ‹NativeDuties.Duty› <;> simp at seen
    subst e
    trivial
  case duties =>
    cases ‹NativeDuties.Event› <;> simp [NativeDuties.Event.timedEvent] at seen
    case delivery =>
      cases ‹NativeDuties.Duty› <;> simp at seen
      subst e
      trivial
    all_goals subst e; trivial
  case creditWrongDelivery => simp [NativeDuties.Event.timedEvent] at seen
  case dropFinalization => simp [NativeDuties.Event.timedEvent] at seen
  case dropChildFailureDuty | gapDropChildFailureDuty =>
    cases (‹RuleRunner.ChildFailureDrop Original _ _ _ _›).fault
  all_goals subst e; exact directEpochGuard configured (by assumption)

private theorem epochGuardAt (r : Runner Original) (n : Nat) (e : TimedFleet.Event)
    (seen : Seen r n e) (configured : (r.state n).native.limits = some limits) :
    EpochGuard (r.state n) e := by
  have step := r.nativeStepAt n _ rfl (by intro a bad; unfold Seen at seen; rw [bad] at seen; cases seen)
  have plain : r.policy n = Original := by simp [Runner.policy]
  rw [plain] at step
  exact composedEpochGuard step seen configured

private theorem architectCurrent {s t : TimedFleet.State} {p key id}
    (edge : TimedFleet.Step s p (.start key id) t) : s.current key := by
  cases edge
  cases ‹Fleet.Step _ _ _ _›
  cases ‹V7.Step _ _ _ _›
  exact ⟨_, by assumption, by assumption, by assumption⟩

private theorem workerCurrent {s t : TimedFleet.State} {p key id}
    (edge : TimedFleet.Step s p (.worker key id) t) : s.current key := by
  cases edge
  cases ‹Fleet.Step _ _ _ _›
  cases ‹V7.Step _ _ _ _›
  exact ⟨_, by assumption, by assumption, by assumption⟩

theorem epochSafe (r : Runner Original) (limits : Limits)
    (configured : ∀ n, (r.state n).native.limits = some limits) : EpochSafe r := by
  intro n key id reason
  rcases reason with start | worker | ⟨⟨a, found, rfl⟩, send | receive⟩
  · exact ⟨architectCurrent (releaseAt r n _ start trivial), epochGuardAt r n _ start (configured n)⟩
  · exact ⟨workerCurrent (releaseAt r n _ worker trivial), epochGuardAt r n _ worker (configured n)⟩
  · exact epochGuardAt r n _ send (configured n) a found
  · exact epochGuardAt r n _ receive (configured n) a found

theorem startIntentCurrent (r : Runner Original) (n : Nat) (id : SessionId) (key : EscalationKey)
    (selected : Seen r n (.start key id) ∨ Seen r n (.worker key id)) :
    (timed (r.state n)).current key :=
  selected.elim (fun h => architectCurrent (releaseAt r n _ h trivial))
    (fun h => workerCurrent (releaseAt r n _ h trivial))

private theorem outboxWritten {w next : World} {id : SessionId}
    (step : Move w .daemon (.sendStart id) next) :
    ∃ a, w.daemon.attempts id = some a ∧ next.daemon.runtimeOutbox id = some a.key := by
  cases step
  exact ⟨_, by assumption, by simp [put]⟩

private theorem timedSendWrites {s t : TimedFleet.State} {p id}
    (step : TimedFleet.Step s p (.send id) t) :
    ∃ ticket, s.pending id ticket ∧ t.sent id = some () ∧
      t.fleet.engine.world.daemon.runtimeOutbox id = some ticket.key := by
  cases step
  expose_names
  have raw : Move s.fleet.engine.world .daemon (.sendStart id) next.engine.world := by
    cases move
    exact V7.projectsWorldStep (by assumption)
  have posted := outboxWritten raw
  obtain ⟨a, exactAttempt, posted⟩ := posted
  cases Option.some.inj (exactAttempt.symm.trans pending.2.2)
  exact ⟨ticket, pending, by simp [put], posted⟩

theorem sendWrites (r : Runner Original) (n : Nat) (id : SessionId)
    (seen : Seen r n (.send id)) :
    ∃ ticket, (timed (r.state n)).pending id ticket ∧ (timed (r.state (n+1))).sent id = some () ∧
      (world (r.state (n+1))).daemon.runtimeOutbox id = some ticket.key :=
  timedSendWrites (releaseAt r n _ seen trivial)

#print axioms startIntentCurrent
#print axioms sendWrites
#print axioms epochSafe
#print axioms routeNotice
#print axioms releaseSafe

end Engine.V7.Contracts.Ownership

import Engine.Proofs.R9.Release

namespace Engine.V7.Contracts.Proofs.R9A

open Engine.V6 TimedFleet

private def SameRelease (s t : TimedFleet.State) : Prop :=
  t.fleet.release = s.fleet.release ∧ t.releaseActor = s.releaseActor

private def ReleaseMove (s t : TimedFleet.State) (event : Option TimedFleet.Event) : Prop :=
  SameRelease s t ∨
  (∃ old episode actor, event = some (.beginRelease episode) ∧
    s.fleet.release = .ready old ∧ old < episode ∧ t.fleet.release = .active episode ∧
    t.releaseActor = some actor) ∨
  ∃ episode, event = some (.finishRelease episode) ∧ s.fleet.release = .active episode ∧
    t.fleet.release = .ready episode

private theorem liftTimedRelease {s t : TimedFleet.State} {p event}
    (step : TimedFleet.Step s p event t) : ReleaseMove s t (some event) := by
  cases step <;> try exact Or.inl ⟨rfl, rfl⟩
  case base =>
    apply Or.inl
    constructor
    · rw [afterBaseFleet]
      cases ‹Fleet.Step _ _ _ _› <;> first | rfl | contradiction
    · expose_names
      unfold TimedFleet.State.afterBase
      split <;> rfl
  case start => cases ‹Fleet.Step _ _ _ _›; exact Or.inl ⟨rfl, rfl⟩
  case worker => cases ‹Fleet.Step _ _ _ _›; exact Or.inl ⟨rfl, rfl⟩
  case send => cases ‹Fleet.Step _ _ _ _›; exact Or.inl ⟨rfl, rfl⟩
  case connected => cases ‹Fleet.Step _ _ _ _›; exact Or.inl ⟨rfl, rfl⟩
  case retire => cases ‹Fleet.Step _ _ _ _›; exact Or.inl ⟨rfl, rfl⟩
  case beginRelease =>
    cases ‹Fleet.Step _ _ _ _›
    exact Or.inr (Or.inl ⟨_, _, _, rfl, by assumption, by assumption, rfl, rfl⟩)
  case finishRelease =>
    cases ‹Fleet.Step _ _ _ _›
    exact Or.inr (Or.inr ⟨_, rfl, by assumption, rfl⟩)

private theorem finalizationKeepsRelease {flag s t f next p event}
    (step : NativeFinalization.StepWith flag s f p event t next) : SameRelease f next := by
  cases step <;> try exact ⟨rfl, rfl⟩
  · unfold NativeFinalization.observeOpenFleet
    split <;> exact ⟨rfl, rfl⟩
  · unfold NativeFinalization.recordFleet
    split <;> exact ⟨rfl, rfl⟩

private theorem observationKeepsRelease {s t : TimedFleet.State} {event}
    (step : AdmissionControls.DispatchObservation s event t) : SameRelease s t := by
  cases step <;> exact ⟨rfl, rfl⟩

private theorem nativeRelease {s t : RuleRunner.State} {p event}
    (move : RuleRunner.Step Original s p event t) : ReleaseMove s.fleet t.fleet (timedEvent event) := by
  cases move <;> try exact Or.inl ⟨rfl, rfl⟩
  case fleet => exact liftTimedRelease (Audit.originalStep (by assumption))
  case admission =>
    cases ‹AdmissionControls.MoveWith _ _ _ _ _› <;> first
    | exact liftTimedRelease (by assumption)
    | exact Or.inl (observationKeepsRelease (by assumption))
    | contradiction
  case gap =>
    cases ‹GapControls.Step _ _ _ _ _› <;> first
    | exact Or.inl ⟨rfl, rfl⟩
    | exact liftTimedRelease (by assumption)
    | contradiction
    | skip
    case retire =>
      obtain same | shift := liftTimedRelease (‹TimedFleet.Step _ _ (.base (.engine (.engine (.attemptEnded _)))) _›)
      · exact Or.inl same
      · rcases shift with ⟨_, _, _, impossible, _⟩ | ⟨_, impossible, _⟩ <;> cases impossible
  case parent =>
    rcases ParentCapacityControls.originalMoves ‹ParentCapacityControls.MoveWith _ _ _ _ _› with next | ⟨_, seen⟩
    · exact liftTimedRelease next
    · exact Or.inl (observationKeepsRelease seen)
  case workerClock =>
    cases ‹NativeWorker.Step _ _ _ _ _ _ _ _ _› <;>
      simp only [RuleRunner.Rules.afterWorkerClock] <;> exact Or.inl ⟨rfl, rfl⟩
  case workerDueSource => cases ‹WorkerDueSource.Step _ _ _ _ _ _ _›; exact Or.inl ⟨rfl, rfl⟩
  case drain =>
    cases ‹NativeDrain.Step _ _ _ _ _ _› <;> try solve | exact Or.inl ⟨rfl, rfl⟩ | contradiction
    case cancelWorkerReservation =>
      cases ‹Option Nat› <;> exact Or.inl ⟨rfl, rfl⟩
  case dutyInput =>
    cases ‹NativeDuties.DutyIntake _ _ _ _ _ _ _ _ _ _› <;> try exact Or.inl ⟨rfl, rfl⟩
    cases ‹NativeDuties.Step _ _ _ _ _ _ _ _›
    cases ‹NativeDuties.Duty› <;> exact Or.inl ⟨rfl, rfl⟩
  case trainInput =>
    rcases (‹NativeFinalization.Intake _ _ _ _ _ _›).effectOrUnchanged with accepted | ⟨_, rfl⟩
    · exact Or.inl (finalizationKeepsRelease accepted)
    · exact Or.inl ⟨rfl, rfl⟩
  case duties =>
    cases ‹NativeDuties.Step _ _ _ _ _ _ _ _› <;> try exact Or.inl ⟨rfl, rfl⟩
    case delivery => contradiction
    case finalized =>
      have frame := finalizationKeepsRelease (‹NativeFinalization.Step _ _ _ _ _ _›)
      exact Or.inl frame
  case finalization => exact Or.inl (finalizationKeepsRelease (by assumption))
  case eligibility =>
    rcases ‹(_ ∧ _) ∨ (_ ∧ _)› with ⟨_, rfl⟩ | ⟨_, rfl⟩
    · exact liftTimedRelease (Audit.originalStep (by assumption))
    · exact Or.inl ⟨rfl, rfl⟩
  case creditWrongDelivery => simp [RuleRunner.Rules.creditsWrongDelivery] at *

private theorem releaseAt (r : Runner Original) (n : Nat) :
    ReleaseMove (timed (r.state n)) (timed (r.state (n + 1))) (timedEvent (r.event n)) := by
  have step := r.valid n
  cases tag : r.senderEvent n with
  | none =>
    rw [tag] at step
    have original : r.policy n = Original := by simp [Runner.policy]
    have move : RuleRunner.Step (r.policy n) (r.state n) (r.owner n) (r.event n) (r.state (n + 1)) := step.1
    rw [original] at move
    exact nativeRelease move
  | some action =>
    have same := ((r.senderMoveAt n action).mp tag).2.1
    exact Or.inl ⟨congrArg (fun s => (fleet s).release) same, congrArg (fun s => (timed s).releaseActor) same⟩

/-- The same release gap stays open until the actual next pause. No
other transition can rewrite its episode number. -/
theorem readyReleasePersistsUntilPause (r : Runner Original) (n episode : Nat)
    (ready : (fleet (r.state n)).release = .ready episode)
    (noPause : ∀ next, ¬ Seen r n (.beginRelease next)) :
    (fleet (r.state (n + 1))).release = .ready episode := by
  rcases releaseAt r n with same | ⟨_, next, _, begins, _⟩ | ⟨_, _, wasActive, _⟩
  · exact same.1.trans ready
  · exact (noPause next begins).elim
  · cases ready.symm.trans wasActive

theorem readyReleaseInterval (r : Runner Original) (n m episode : Nat)
    (after : n ≤ m) (ready : (fleet (r.state n)).release = .ready episode)
    (noPause : ∀ k, n ≤ k → k < m → ∀ next, ¬ Seen r k (.beginRelease next)) :
    (fleet (r.state m)).release = .ready episode := by
  have persist (offset : Nat)
      (noEdge : ∀ k, n ≤ k → k < n + offset → ∀ next, ¬ Seen r k (.beginRelease next)) :
      (fleet (r.state (n + offset))).release = .ready episode := by
    induction offset with
    | zero => exact ready
    | succ d earlier =>
      have previous := earlier (fun k lo hi => noEdge k lo (by omega))
      exact readyReleasePersistsUntilPause r (n + d) episode previous
        (noEdge (n + d) (by omega) (by omega))
  obtain ⟨offset, rfl⟩ := Nat.exists_eq_add_of_le after
  exact persist offset noPause

#print axioms readyReleasePersistsUntilPause
#print axioms readyReleaseInterval

/-- While the exact episode is active, its actor and phase persist unless the
runner takes that episode's finish edge. No other edge can reopen starts. -/
theorem activeReleasePersistsUntilFinish (r : Runner Original) (n episode : Nat)
    (active : (fleet (r.state n)).release = .active episode)
    (noFinish : ¬ Seen r n (.finishRelease episode)) :
    (fleet (r.state (n + 1))).release = .active episode ∧
      (timed (r.state (n + 1))).releaseActor = (timed (r.state n)).releaseActor := by
  rcases releaseAt r n with same | ⟨_, _, _, _, wasOpen, _⟩ | ⟨_, finish, wasActive, _⟩
  · exact ⟨same.1.trans active, same.2⟩
  · cases active.symm.trans wasOpen
  · cases Fleet.Release.active.inj (wasActive.symm.trans active)
    exact (noFinish finish).elim

/-- The active episode always has the actor who opened it, including after reboot. -/
theorem activeReleaseHasActor (r : Runner Original) (boot : Boots r) (n episode : Nat)
    (active : (fleet (r.state n)).release = .active episode) :
    ∃ actor, (timed (r.state n)).releaseActor = some actor := by
  induction n with
  | zero =>
    obtain ⟨⟨_, _, _, empty⟩, _⟩ := boot
    change (r.state 0).fleet.fleet.release = .active episode at active
    rw [empty] at active
    cases active
  | succ n earlier =>
    rcases releaseAt r n with same | ⟨_, _, actor, _, _, _, _, held⟩ | ⟨ep, _, _, ready⟩
    · obtain ⟨actor, held⟩ := earlier (same.1.symm.trans active)
      exact ⟨actor, same.2.trans held⟩
    · exact ⟨actor, held⟩
    · cases active.symm.trans ready

private theorem changedReleaseKeepsMode {rules : Rules} {s t : RuleRunner.State} {p event}
    (move : RuleRunner.Step rules s p event t) (changed : (fleet t).release ≠ (fleet s).release) :
    t.keepsMode t.fleet := by
  cases move <;> first | assumption | exact (changed rfl).elim | skip
  case fleet =>
    expose_names
    cases e <;> try exact keepsMode
    cases move <;> first
    | (cases ‹TimedFleet.Step _ _ .tick _›; exact (changed rfl).elim)
    | cases ‹Audit.MovedParentEvent _ _ _ _›
  case gap =>
    expose_names
    cases e <;> try exact keepsMode
    cases ‹TimedFleet.Event› <;> try exact keepsMode
    cases move
    cases ‹TimedFleet.Step _ _ .tick _›
    exact (changed rfl).elim

/-- The actual begin edge establishes the mode frame used by subsequent handlers. -/
theorem activeReleaseKeepsMode (r : Runner Original) (boot : Boots r) (n episode : Nat)
    (active : (fleet (r.state n)).release = .active episode) :
    (r.state n).keepsMode (r.state n).fleet := by
  induction n with
  | zero =>
    obtain ⟨⟨_, _, _, empty⟩, _⟩ := boot
    change (r.state 0).fleet.fleet.release = .active episode at active
    rw [empty] at active
    cases active
  | succ n earlier =>
    have valid := r.valid n
    cases tag : r.senderEvent n with
    | some action =>
      have same := ((r.senderMoveAt n action).mp tag).2.1
      have old : (fleet (r.state n)).release = .active episode := by rw [← same]; exact active
      rw [same]
      exact earlier old
    | none =>
      rw [tag] at valid
      by_cases old : (fleet (r.state n)).release = .active episode
      · exact (RuleRunner.Step.preservesModeAttachment valid.1).2 (earlier old)
      · exact changedReleaseKeepsMode valid.1 (fun same => old (same.symm.trans active))

#print axioms activeReleaseKeepsMode

#print axioms activeReleasePersistsUntilFinish
#print axioms activeReleaseHasActor

/-- The active episode was actually opened by its recorded actor and has
remained active at every sample since that begin edge. -/
theorem activeReleaseHasBegin (r : Runner Original) (boot : Boots r) (n episode : Nat)
    (active : (fleet (r.state n)).release = .active episode) :
    ∃ m < n, ∃ actor, Seen r m (.beginRelease episode) ∧
      (timed (r.state n)).releaseActor = some actor ∧
      (∀ k, m < k → k ≤ n → (fleet (r.state k)).release = .active episode) := by
  induction n with
  | zero =>
    obtain ⟨⟨_, _, _, empty⟩, _⟩ := boot
    change (r.state 0).fleet.fleet.release = .active episode at active
    rw [empty] at active
    cases active
  | succ n prior =>
    rcases releaseAt r n with same | ⟨_, opened, actor, begin, _, _, running, owner⟩ | ⟨_, _, _, ready⟩
    · obtain ⟨m, earlier, actor, begin, owner, kept⟩ := prior (same.1.symm.trans active)
      refine ⟨m, by omega, actor, begin, same.2.trans owner, ?_⟩
      intro k after through
      by_cases before : k ≤ n
      · exact kept k after before
      · have last : k = n + 1 := by omega
        subst k
        exact active
    · have exactEpisode := Fleet.Release.active.inj (running.symm.trans active)
      subst opened
      refine ⟨n, Nat.lt_succ_self _, actor, begin, owner, ?_⟩
      intro k hi lo
      have first : k = n + 1 := by omega
      subst k
      exact active
    · cases active.symm.trans ready

#print axioms activeReleaseHasBegin

private def releaseNumber : Fleet.Release → Nat
  | .active episode | .ready episode => episode

private theorem releaseNumberStep (r : Runner Original) (n : Nat) :
    releaseNumber (fleet (r.state n)).release ≤ releaseNumber (fleet (r.state (n+1))).release := by
  rcases releaseAt r n with same | ⟨last, episode, _, _, ready, fresh, active, _⟩ | ⟨episode, _, active, ready⟩
  · exact Nat.le_of_eq (congrArg releaseNumber same.1.symm)
  · change (fleet (r.state n)).release = .ready last at ready
    change (fleet (r.state (n+1))).release = .active episode at active
    rw [ready, active]
    exact Nat.le_of_lt fresh
  · have beforeNumber : releaseNumber (fleet (r.state n)).release = episode := congrArg releaseNumber active
    have afterNumber : releaseNumber (fleet (r.state (n+1))).release = episode := congrArg releaseNumber ready
    exact Nat.le_of_eq (beforeNumber.trans afterNumber.symm)

theorem laterReadyEpisodePositive (r : Runner Original) (n m first episode : Nat) (after : n ≤ m)
    (initial : (fleet (r.state n)).release = .ready first) (positive : 0 < first)
    (ready : (fleet (r.state m)).release = .ready episode) : 0 < episode := by
  have monotone (d : Nat) :
      releaseNumber (fleet (r.state n)).release ≤ releaseNumber (fleet (r.state (n+d))).release := by
    induction d with
    | zero => exact Nat.le_refl _
    | succ d earlier => exact Nat.le_trans earlier (releaseNumberStep r (n+d))
  obtain ⟨d, rfl⟩ := Nat.exists_eq_add_of_le after
  have between := monotone d
  rw [initial, ready] at between
  exact Nat.lt_of_lt_of_le positive between

theorem activeEpisodePositive (r : Runner Original) (boot : Boots r) (n episode : Nat)
    (active : (fleet (r.state n)).release = .active episode) : 0 < episode := by
  induction n with
  | zero =>
    obtain ⟨⟨_, _, _, empty⟩, _⟩ := boot
    change (r.state 0).fleet.fleet.release = .active episode at active
    rw [empty] at active
    cases active
  | succ n prior =>
    rcases releaseAt r n with same | ⟨last, opened, _, _, _, fresh, running, _⟩ | ⟨_, _, _, ready⟩
    · exact prior (same.1.symm.trans active)
    · cases Fleet.Release.active.inj (running.symm.trans active)
      exact Nat.zero_lt_of_lt fresh
    · cases active.symm.trans ready

#print axioms laterReadyEpisodePositive
#print axioms activeEpisodePositive

/-- Every subsequent ready cut belongs to an actual finish, and the
current ready interval contains every cut after that finish. -/
theorem readyGapHasFinish (r : Runner Original) (n first m episode : Nat)
    (finished : Seen r n (.finishRelease first)) (opened : (fleet (r.state (n+1))).release = .ready first)
    (after : n+1 ≤ m) (ready : (fleet (r.state m)).release = .ready episode) :
    ∃ q, n ≤ q ∧ q < m ∧ Seen r q (.finishRelease episode) ∧
      ∀ k, q < k → k ≤ m → (fleet (r.state k)).release = .ready episode := by
  obtain ⟨d, rfl⟩ := Nat.exists_eq_add_of_le after
  clear after
  induction d generalizing episode with
  | zero =>
    have same : first = episode := Fleet.Release.ready.inj (opened.symm.trans ready)
    subst episode
    refine ⟨n, Nat.le_refl _, by omega, finished, ?_⟩
    intro k lower upper
    have atOpen : k = n+1 := by omega
    rwa [atOpen]
  | succ d prior =>
    rw [← Nat.add_assoc] at ready ⊢
    rcases releaseAt r (n+1+d) with stable | ⟨_, _, _, _, _, _, active, _⟩ | ⟨last, seen, _, reopened⟩
    · have also : (fleet (r.state (n+1+d))).release = .ready episode := stable.1.symm.trans ready
      obtain ⟨q, lower, before, source, continuous⟩ := prior episode also
      refine ⟨q, lower, by omega, source, ?_⟩
      intro k past within
      by_cases latest : k = n+1+d+1
      · rwa [latest]
      · exact continuous k past (by omega)
    · cases active.symm.trans ready
    · have same : last = episode := Fleet.Release.ready.inj (reopened.symm.trans ready)
      subst episode
      refine ⟨n+1+d, by omega, by omega, seen, ?_⟩
      intro k past within
      have lastCut : k = n+1+d+1 := by omega
      rwa [lastCut]

#print axioms readyGapHasFinish

end Engine.V7.Contracts.Proofs.R9A

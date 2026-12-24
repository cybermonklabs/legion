import Engine.Contracts
import Engine.Proofs.R9.WakeCurrentFrame
import Engine.Proofs.R9.WakeLedgerFrame
import Engine.Proofs.R9.HeldWorkingSlot
import Engine.Proofs.Outbox.IssueBasis
import Engine.Proofs.R9.WaitAnswerFrame
import Engine.Proofs.R9.WaitRetentionFrame

namespace Engine.V7.Contracts.Proofs.R9

open Engine.V6 TimedFleet

private abbrev accepts (issue : IssueId) : TimedFleet.Event := .base (.engine (.engine (.acceptPersonWait issue)))

private def RegistrationOrigin (s t : World) (issue ask : Nat) (registrationEvent : Prop) : Prop :=
  t.daemon.personWaits issue = some ask → s.daemon.personWaits issue = some ask ∨ registrationEvent

private theorem originSame {s t : World} {issue ask : Nat} {event : Prop}
    (same : t.daemon.personWaits issue = s.daemon.personWaits issue) : RegistrationOrigin s t issue ask event :=
  fun wrote => Or.inl (same.symm.trans wrote)

private theorem originRoutes {s t : World} {i a : Nat} {e f : Prop}
    (origin : RegistrationOrigin s t i a e) (route : e → f) : RegistrationOrigin s t i a f :=
  fun wrote => (origin wrote).imp id route

private theorem worldOrigin {s t : World} {p e} (move : Move s p e t) (i ask : Nat) :
    RegistrationOrigin s t i ask (e = .acceptPersonWait i) := by
  intro stored
  cases move <;> try exact Or.inl stored
  case acceptPersonWait issue id intent empty =>
    by_cases same : i = issue
    · subst issue; exact Or.inr rfl
    · exact Or.inl (by simpa only [put, ite_eq_right same] using stored)
  case wakePersonWait issue id waiting answered =>
    by_cases same : i = issue
    · subst issue
      simp [put] at stored
    · exact Or.inl (by simpa only [put, ite_eq_right same] using stored)

private theorem engineLabel {a : V7.Action} {i : Nat} (label : a.worldEvent = .acceptPersonWait i) :
    a = .engine (.acceptPersonWait i) := by
  cases a <;> cases label <;> rfl

private theorem fleetOrigin {s t : Fleet.State} {p e} (move : Fleet.Step s p e t) (i ask : Nat) :
    RegistrationOrigin s.engine.world t.engine.world i ask (e = .engine (.engine (.acceptPersonWait i))) := by
  cases move <;> try exact originSame rfl
  case engine =>
    exact originRoutes (worldOrigin (V7.projectsWorldStep (by assumption)) i ask)
      (fun seen => congrArg Fleet.Action.engine (engineLabel seen))
  case work =>
    cases ‹WorkStep _ _ _ _› <;> first | exact originSame rfl | contradiction |
      (expose_names; cases duty <;> cases commit <;> exact originSame rfl)
  case terminal =>
    cases ‹TerminalStep _ _ _ _› <;> first | exact originSame rfl | contradiction |
      (cases ‹TerminalCommit _ _ _› <;> exact originSame rfl)
  case admission =>
    cases ‹Admission.Step _ _ _ _› <;> first | exact originSame rfl | contradiction | skip
    case answer =>
      unfold Admission.State.answer
      split <;> try exact originSame rfl
      split <;> try exact originSame rfl
      split <;> exact originSame rfl

private theorem timedOrigin {s t : TimedFleet.State} {p e} (move : TimedFleet.Step s p e t) (i ask : Nat) :
    RegistrationOrigin (NativeDuties.world s) (NativeDuties.world t) i ask (e = accepts i) := by
  apply originRoutes (fleetOrigin (TimedFleet.projectsFleet move) i ask)
  intro label
  cases e <;> cases label <;> rfl

private theorem observedOrigin {s t : TimedFleet.State} {event label}
    (move : AdmissionControls.DispatchObservation s event t) (i ask : Nat) :
    RegistrationOrigin (NativeDuties.world s) (NativeDuties.world t) i ask label := by
  cases move <;> exact originSame rfl

private theorem finalizationOrigin {flag s t f g p e label}
    (move : NativeFinalization.StepWith flag s f p e t g) (i ask : Nat) :
    RegistrationOrigin (NativeDuties.world f) (NativeDuties.world g) i ask label := by
  cases move <;> try exact originSame rfl
  case observeOpen => unfold NativeFinalization.observeOpenFleet; split <;> exact originSame rfl
  case record => unfold NativeFinalization.recordFleet; split <;> exact originSame rfl

private theorem typedOrigin {s t f g z z' p e label} (move : NativeDuties.Step s f z p e t g z') (i ask : Nat) :
    RegistrationOrigin (NativeDuties.world f) (NativeDuties.world g) i ask label := by
  cases move <;> try exact originSame rfl
  case delivery => expose_names; cases duty <;> exact originSame rfl
  case finalized => expose_names; exact finalizationOrigin recorded i ask

private theorem nativeOrigin {s t : RuleRunner.State} {p e} (move : RuleRunner.Step Original s p e t) (i ask : Nat) :
    RegistrationOrigin (world s) (world t) i ask (timedEvent e = some (accepts i)) := by
  cases move <;> try exact originSame rfl
  case fleet =>
    exact originRoutes (timedOrigin (Audit.originalStep (by assumption)) i ask)
      (congrArg fun event => timedEvent (.fleet event))
  case admission =>
    cases ‹AdmissionControls.MoveWith _ _ _ _ _› <;> first
      | exact originRoutes (timedOrigin (by assumption) i ask) (congrArg fun event => timedEvent (.fleet event))
      | exact observedOrigin (by assumption) i ask
      | (expose_names; cases mutant)
  case gap =>
    expose_names
    cases move with
    | native actual _ _ =>
      exact originRoutes (timedOrigin actual i ask) (congrArg fun event => timedEvent (.gap (.fleet event)))
    | retire other id t online old actual =>
      exact originRoutes (timedOrigin actual i ask) (by intro impossible; cases impossible)
    | _ => exact originSame rfl
  case parent =>
    rcases ParentCapacityControls.originalMoves (by assumption) with actual | ⟨_, observed⟩
    · exact originRoutes (timedOrigin actual i ask) (congrArg fun event => timedEvent (.fleet event))
    · exact observedOrigin observed i ask
  case workerClock => expose_names; cases move <;> exact originSame rfl
  case workerDueSource => expose_names; cases move <;> exact originSame rfl
  case drain =>
    expose_names
    cases move <;> first | exact originSame rfl | contradiction | skip
    case cancelWorkerReservation =>
      unfold NativeDrain.writeWorkerRedecision
      split <;> exact originSame rfl
  case acceptReady | recoverReady =>
    expose_names
    cases receives
    intro found
    change (NativeDuties.world (NativeTiming.acceptReady s.fleet _ _ _)).daemon.personWaits i = some ask at found
    unfold NativeDuties.world NativeTiming.acceptReady at found
    split at found <;> exact Or.inl found
  case dutyInput => expose_names; cases move <;> first | exact originSame rfl | exact typedOrigin (by assumption) i ask
  case trainInput => expose_names; cases move <;> first | exact originSame rfl | exact finalizationOrigin (by assumption) i ask
  case duties => exact typedOrigin (by assumption) i ask
  case finalization => exact finalizationOrigin (by assumption) i ask
  case eligibility =>
    expose_names
    rcases applied with ⟨_, rfl⟩ | ⟨_, rfl⟩
    · exact originRoutes (timedOrigin (Audit.originalStep publish) i ask) (by intro impossible; cases impossible)
    · exact originSame rfl
  case creditWrongDelivery => expose_names; simp [RuleRunner.Rules.creditsWrongDelivery] at fault

/-- There was a real acceptance of the exact incumbent ask. Neither a new
intent nor a replay reconnect can manufacture a registered wait. -/
theorem acceptedWaitHasWriter (r : Runner Original) (boot : Boots r) (n issue ask : Nat)
    (registered : (world (r.state n)).daemon.personWaits issue = some ask) :
    ∃ m < n, Seen r m (accepts issue) ∧ (world (r.state (m + 1))).daemon.personWaits issue = some ask := by
  induction n with
  | zero =>
    obtain ⟨⟨_, _, _, empty⟩, _⟩ := boot
    change (NativeDuties.world (r.state 0).fleet).daemon.personWaits issue = _ at registered
    rw [empty] at registered
    cases registered
  | succ n prior =>
    cases sender : r.senderEvent n with
    | some action =>
      rw [((r.senderMoveAt n action).mp sender).2.1] at registered
      obtain ⟨m, before, recorded, exactAsk⟩ := prior registered
      exact ⟨m, by omega, recorded, exactAsk⟩
    | none =>
      have valid := r.valid n
      rw [sender] at valid
      have edge : RuleRunner.Step Original (r.state n) (r.owner n) (r.event n) (r.state (n + 1)) := by
        simpa only [Runner.policy, ite_self] using (valid.1 : RuleRunner.Step (r.policy n) _ _ _ _)
      rcases nativeOrigin edge issue ask registered with old | wrote
      · obtain ⟨m, before, recorded, exactAsk⟩ := prior old
        exact ⟨m, by omega, recorded, exactAsk⟩
      · exact ⟨n, Nat.lt_succ_self _, wrote, registered⟩

private theorem registrationRouting {e : RuleRunner.Event} {i : Nat}
    (seen : timedEvent e = some (accepts i)) : e = .fleet (accepts i) ∨ e = .gap (.fleet (accepts i)) := by
  cases e <;> try contradiction
  case fleet e => exact Or.inl (congrArg RuleRunner.Event.fleet (Option.some.inj seen))
  case gap e =>
    cases e <;> try contradiction
    exact Or.inr (congrArg (fun a => RuleRunner.Event.gap (.fleet a)) (Option.some.inj seen))
  case duties e =>
    cases e with
    | delivery duty id => cases duty <;> cases seen
    | _ => cases seen
  case dutyInput duty id => cases duty <;> cases seen
  all_goals cases seen

private def AcceptedSlotAt (s t : RuleRunner.State) (i : Nat) : Prop :=
  ∃ id ask, (world s).dispatch.personAsks id = some ask ∧ ask.key.issue = i ∧
    (world t).daemon.personWaits i = some id ∧ (timed s).current ask.key ∧ (fleet s).hasAdmittedSlot ask.key ∧
    (world s).agents.personWaitIntents i = some id

private theorem acceptedSlotAt {s t : RuleRunner.State} {p e i} (edge : RuleRunner.Step Original s p e t)
    (seen : timedEvent e = some (accepts i)) (limits : Limits) (configured : s.native.limits = some limits) :
    AcceptedSlotAt s t i := by
  have fromGuard (guard : Original.permitsNativeFleet s (accepts i) t.fleet) : AcceptedSlotAt s t i := by
    unfold RuleRunner.Rules.permitsNativeFleet at guard
    rw [configured] at guard
    obtain ⟨_, id, ask, intent, known, which, accepted, current, held⟩ := guard
    exact ⟨id, ask, known, which, accepted, current, held, intent⟩
  rcases registrationRouting seen with rfl | rfl
  · cases edge <;> exact fromGuard (by assumption)
  · cases edge
    apply fromGuard
    have guard := ‹Original.permitsNativeGap s (.fleet (accepts i)) _›
    unfold RuleRunner.Rules.permitsNativeGap at guard
    rw [configured] at guard
    exact guard

theorem currentAcrossSameRun (r : Runner Original) (n m : Nat) (key : EscalationKey)
    (start : (timed (r.state n)).current key) (rowAtEnd : Issue)
    (currentFound : (world (r.state m)).dispatch.issues key.issue = some rowAtEnd)
    (keyAtEnd : key = rowAtEnd.key key.issue) :
    ∀ k, n ≤ k → k ≤ m → (timed (r.state k)).current key := by
  intro k lower
  obtain ⟨d, rfl⟩ := Nat.exists_eq_add_of_le lower
  clear lower
  induction d with
  | zero => intro _; exact start
  | succ d ih =>
    intro upper
    have before : n + d ≤ m := by omega
    rcases currentOrLaterRunEpoch r (n + d) key (ih before) with still | ⟨row, found, advanced⟩
    · exact still
    · obtain ⟨last, lastFound, monotone⟩ :=
        Outbox.issueRunEpochAdvances r (n + d + 1) key.issue row found m upper
      have same := Option.some.inj (lastFound.symm.trans currentFound)
      subst rowAtEnd
      have epoch : key.epoch = (last.key key.issue).epoch := congrArg EscalationKey.epoch keyAtEnd
      change row.row.basis.epoch ≤ last.row.basis.epoch at monotone
      change key.epoch < row.row.basis.epoch at advanced
      change key.epoch = last.row.basis.epoch at epoch
      omega

theorem sameCurrentAcross (r : Runner Original) (n m : Nat) (key : EscalationKey)
    (start : (timed (r.state n)).current key) (finish : (timed (r.state m)).current key) :
    ∀ k, n ≤ k → k ≤ m → (timed (r.state k)).current key := by
  obtain ⟨row, known, belongs, _⟩ := finish
  exact currentAcrossSameRun r n m key start row known belongs

#print axioms currentAcrossSameRun

/-- A later sample that has not replaced the exact run cannot reuse its
key after a terminal transition. All cuts in between stay current. -/
theorem currentAcrossUnreplacedRun (r : Runner Original) (n m : Nat) (key : EscalationKey)
    (later : n ≤ m) (start : (timed (r.state n)).current key) (notReplaced : ¬ IssueReplaced r m key) :
    ∀ j, n ≤ j → j ≤ m → (timed (r.state j)).current key := by
  have witness := start
  obtain ⟨first, present, _, _⟩ := witness
  obtain ⟨last, known, _⟩ := Outbox.issueRunEpochAdvances r n key.issue first present m later
  have same : key = last.key key.issue := by
    apply Classical.byContradiction
    intro different
    exact notReplaced ⟨last, known, Or.inr (Or.inr different)⟩
  exact currentAcrossSameRun r n m key start last known same

#print axioms currentAcrossUnreplacedRun

/-- The current durable wait keeps a real admitted slot. Its writer
authorizes that slot, and no later stop/resume can revive the same run key. -/
theorem registeredWaitHasAdmittedSlot (r : Runner Original) (boot : Boots r) (limits : Limits)
    (configured : ∀ j, (r.state j).native.limits = some limits) (n : Nat) (key : EscalationKey) (ask : Nat)
    (wait : RegisteredWait (r.state n) key ask) : (fleet (r.state n)).hasAdmittedSlot key := by
  obtain ⟨payload, known, belongs, _, accepted, current⟩ := wait
  obtain ⟨m, past, seen, named⟩ := acceptedWaitHasWriter r boot n key.issue ask accepted
  change timedEvent (r.event m) = some (accepts key.issue) at seen
  have actual := r.nativeStepAt m (r.event m) rfl (by intro a bad; rw [bad] at seen; cases seen)
  have policy : r.policy m = Original := by simp [Runner.policy]
  rw [policy] at actual
  obtain ⟨id, original, recorded, _, chosen, priorCurrent, held, _⟩ := acceptedSlotAt actual seen limits (configured m)
  have same := Option.some.inj (chosen.symm.trans named)
  subst id
  have kept := (recordedWakeRowsPersist r m n (Nat.le_of_lt past)).1 ask original recorded
  have payloadEq := Option.some.inj (kept.symm.trans known)
  subst original
  rw [belongs] at priorCurrent held
  have stays := sameCurrentAcross r m n key priorCurrent current
  have later : m ≤ n := Nat.le_of_lt past
  obtain ⟨offset, h⟩ := Nat.exists_eq_add_of_le later
  have replay (j : Nat) (within : m + j ≤ n) : (fleet (r.state (m + j))).hasAdmittedSlot key := by
    induction j with
    | zero => exact held
    | succ j prior =>
      have before : m + j ≤ n := by omega
      exact currentAdmittedSlotStays r boot (m + j) key
        (stays (m + j) (Nat.le_add_right ..) before) (prior before)
  rw [h]
  exact replay offset (by omega)

private theorem fleetAcceptanceKeepsIntent {s t : Fleet.State} {p i}
    (selected : Fleet.Step s p (.engine (.engine (.acceptPersonWait i))) t) :
    t.engine.world.agents.personWaitIntents = s.engine.world.agents.personWaitIntents := by
  cases selected
  cases ‹V7.Step _ _ _ _›
  cases ‹Move _ _ _ _›
  rfl

private theorem timedAcceptanceKeepsIntent {s t : TimedFleet.State} {p i}
    (selected : TimedFleet.Step s p (accepts i) t) :
    (NativeDuties.world t).agents.personWaitIntents = (NativeDuties.world s).agents.personWaitIntents :=
  fleetAcceptanceKeepsIntent (TimedFleet.projectsFleet selected)

private theorem acceptanceKeepsIntent {s t : RuleRunner.State} {p e i}
    (selected : RuleRunner.Step Original s p e t) (seen : timedEvent e = some (accepts i)) :
    (world t).agents.personWaitIntents = (world s).agents.personWaitIntents := by
  rcases registrationRouting seen with rfl | rfl
  · cases selected with
    | fleet => exact timedAcceptanceKeepsIntent (Audit.originalStep (by assumption))
    | admission =>
      cases ‹AdmissionControls.MoveWith _ _ _ _ _› <;> first
        | exact timedAcceptanceKeepsIntent (by assumption)
        | (cases ‹AdmissionControls.DispatchObservation _ _ _›)
        | (expose_names; cases mutant)
    | parent =>
      rcases ParentCapacityControls.originalMoves (by assumption) with actual | ⟨_, observed⟩
      · exact timedAcceptanceKeepsIntent actual
      · cases observed
  · cases selected
    cases ‹GapControls.Step _ _ _ _ _›
    exact timedAcceptanceKeepsIntent (by assumption)

/-- A changed accepted pointer names the actual daemon acceptance. At
that cut, its latest intent still matches; the answer bit need not be read. -/
theorem newAcceptedWaitHasCurrentIntent (r : Runner Original) (boot : Boots r) {limits : Limits}
    (configured : (r.state n).native.limits = some limits)
    (key : EscalationKey) (id : Nat) (payload : PersonAsk)
    (current : (timed (r.state (n + 1))).current key)
    (fresh : (world (r.state n)).daemon.personWaits key.issue ≠ some id)
    (registered : (world (r.state (n + 1))).daemon.personWaits key.issue = some id)
    (stored : (world (r.state (n + 1))).dispatch.personAsks id = some payload) (belongs : payload.key = key) :
    CurrentWait (r.state (n + 1)) key id := by
  cases sender : r.senderEvent n with
  | some action =>
    rw [((r.senderMoveAt n action).mp sender).2.1] at registered
    exact (fresh registered).elim
  | none =>
    have valid := r.valid n
    rw [sender] at valid
    have step : RuleRunner.Step Original (r.state n) (r.owner n) (r.event n) (r.state (n + 1)) := by
      simpa only [Runner.policy, ite_self] using (valid.1 : RuleRunner.Step (r.policy n) _ _ _ _)
    have selected := (nativeOrigin step key.issue id registered).resolve_left fresh
    obtain ⟨actual, _, _, _, after, _, _, intent⟩ := acceptedSlotAt step selected limits configured
    have exactId := Option.some.inj (registered.symm.trans after)
    subst actual
    have same := congrFun (acceptanceKeepsIntent step selected) key.issue
    exact ⟨payload, stored, belongs, committedAskIsAuthored r boot (n + 1) id payload stored,
      registered, same.trans intent, current⟩

#print axioms newAcceptedWaitHasCurrentIntent

/-- An established accepted pointer has its already committed payload.
The payload cannot first appear after the pointer was written. -/
theorem acceptedWaitHasCommittedPayload (r : Runner Original) (boot : Boots r) {limits : Limits}
    (configured : ∀ j, (r.state j).native.limits = some limits) (n issue id : Nat)
    (accepted : (world (r.state n)).daemon.personWaits issue = some id) :
    ∃ payload, (world (r.state n)).dispatch.personAsks id = some payload := by
  obtain ⟨author, earlier, seen, written⟩ := acceptedWaitHasWriter r boot n issue id accepted
  change timedEvent (r.event author) = some (accepts issue) at seen
  have actual := r.nativeStepAt author _ rfl (by intro a bad; rw [bad] at seen; cases seen)
  have pinned : r.policy author = Original := by simp [Runner.policy]
  rw [pinned] at actual
  obtain ⟨oldId, payload, committed, _, after, _, _, _⟩ := acceptedSlotAt actual seen limits (configured author)
  have sameId := Option.some.inj (written.symm.trans after)
  subst oldId
  exact ⟨payload, (recordedWakeRowsPersist r author n (Nat.le_of_lt earlier)).1 id payload committed⟩

#print axioms acceptedWaitHasCommittedPayload

/-- At the first cut of a new open wait the actual acceptance has just
recorded the intent. A historical, already-answered registration cannot
be mistaken for this new wait. -/
theorem firstOpenWaitHasCurrentIntent (r : Runner Original) (boot : Boots r) {limits : Limits}
    (configured : ∀ j, (r.state j).native.limits = some limits) (n : Nat) (key : EscalationKey)
    (current : (timed (r.state (n + 1))).current key)
    (noWait : ¬ (world (r.state n)).openPersonWait key)
    (waiting : (world (r.state (n + 1))).openPersonWait key) :
    ∃ ask, CurrentWait (r.state (n + 1)) key ask ∧ (world (r.state (n + 1))).dispatch.personAnswers ask = none := by
  obtain ⟨id, payload, registered, stored, belongs, unanswered⟩ := waiting
  have fresh : (world (r.state n)).daemon.personWaits key.issue ≠ some id := by
    intro incumbent
    obtain ⟨original, oldPayload⟩ :=
      acceptedWaitHasCommittedPayload r boot configured n key.issue id incumbent
    have newPayload := (recordedWakeRowsPersist r n (n + 1) (Nat.le_succ _)).1 id original oldPayload
    have agrees := Option.some.inj (stored.symm.trans newPayload)
    subst original
    have notAnswered : (world (r.state n)).dispatch.personAnswers id = none := by
      cases shown : (world (r.state n)).dispatch.personAnswers id with
      | none => rfl
      | some mark =>
        cases mark
        cases unanswered.symm.trans (configuredAnswerPersists r n id limits configured shown (n + 1) (Nat.le_succ _))
    exact noWait ⟨id, payload, incumbent, oldPayload, belongs, notAnswered⟩
  exact ⟨id, newAcceptedWaitHasCurrentIntent r boot (configured n) key id payload current fresh registered stored belongs,
    unanswered⟩

#print axioms firstOpenWaitHasCurrentIntent

#print axioms registeredWaitHasAdmittedSlot
#print axioms acceptedWaitHasWriter
#print axioms sameCurrentAcross

/-- A new value in the accepted wait table comes from the selected
acceptance of that issue, not from a declaration or a cutover. -/
theorem changedRegistrationHasAcceptance (r : Runner Original) (n issue ask : Nat)
    (changed : (world (r.state n)).daemon.personWaits issue ≠ some ask)
    (saved : (world (r.state (n + 1))).daemon.personWaits issue = some ask) :
    Seen r n (accepts issue) ∧ (world (r.state n)).daemon.personWaits issue = none := by
  have selected : Seen r n (accepts issue) := by
    cases sender : r.senderEvent n with
    | some action =>
      rw [((r.senderMoveAt n action).mp sender).2.1] at saved
      exact (changed saved).elim
    | none =>
      have valid := r.valid n
      rw [sender] at valid
      have actual : RuleRunner.Step Original (r.state n) (r.owner n) (r.event n) (r.state (n + 1)) :=
        by simpa only [Runner.policy, ite_self] using valid.1
      exact (nativeOrigin actual issue ask saved).resolve_left changed
  refine ⟨selected, ?_⟩
  cases pre : (world (r.state n)).daemon.personWaits issue with
  | none => rfl
  | some earlier =>
    have retained := registrationStaysWithoutWake r n issue earlier pre (fun wake => by
      have labels := Option.some.inj (selected.symm.trans wake)
      cases labels)
    have same := Option.some.inj (retained.symm.trans saved)
    exact (changed (same ▸ pre)).elim

#print axioms changedRegistrationHasAcceptance

end Engine.V7.Contracts.Proofs.R9

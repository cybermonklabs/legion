import Engine.Proofs.R9.Terminal
import Engine.Proofs.R9.QuietSample

namespace Engine.V7.Contracts.Proofs.R9

open Engine.V6 TimedFleet

private abbrev commitEvent (key : ParentDutyKey) : TimedFleet.Event := .base (.engine (.commit key))
private abbrev refuseEvent (key : ParentDutyKey) : TimedFleet.Event := .base (.engine (.refuseStaleDuty key))
private abbrev rearmEvent (key : ParentDutyKey) : TimedFleet.Event := .base (.engine (.rearmDuty key))

private inductive ParentHandler : TimedFleet.Event → Prop where
  | commit (key) : ParentHandler (commitEvent key)
  | refuse (key) : ParentHandler (refuseEvent key)
  | rearm (key : ParentDutyKey) : ParentHandler (rearmEvent key)

private theorem liftParentAnswer (s : RuleRunner.State) (t : TimedFleet.State) (event : TimedFleet.Event)
    (kind : ParentHandler event) (move : TimedFleet.Step s.fleet .dispatch event t)
    (quiet : s.native.pendingInput = none) (mode : s.keepsMode t)
    (rows : (NativeDrain.world t).dispatch.issues = (world s).dispatch.issues) :
    ∃ routed after, timedEvent routed = some event ∧ RuleRunner.Step Original s .dispatch routed after ∧
      RuleRunner.NativeUrgency.permits Original s routed ∧ after.fleet = t := by
  have normal : Original.allowsNormal s.native := by simp [RuleRunner.Rules.allowsNormal, quiet]
  have native : Original.permitsNativeFleet s event t := by
    unfold RuleRunner.Rules.permitsNativeFleet
    split
    · trivial
    · cases kind <;> exact ⟨normal, trivial⟩
  have drain : Original.permitsDrainFleet s event t := by
    unfold RuleRunner.Rules.permitsDrainFleet
    split
    · trivial
    · refine ⟨fun i row found => ⟨row, (congrFun rows i).trans found, rfl, rfl⟩, ?_, ?_⟩
      · rintro i ⟨addr, id⟩ effect queued
        cases kind <;> cases addr <;> cases queued
      · rintro i ⟨addr, id⟩ committed
        cases kind <;> cases addr <;> cases committed
  cases gap : s.gap with
  | none =>
    exact ⟨.fleet _, _, rfl, .fleet s (.native move) (RuleRunner.State.keepsModeAtOfKeepsMode mode) gap
      (by cases kind <;> trivial) (Or.inl rfl) native drain, Or.inr (Or.inl normal), rfl⟩
  | some cursor =>
    have routed : GapControls.Step .original (cursor.withFleet s.fleet) .dispatch (.fleet event)
        ((cursor.withFleet s.fleet).afterFleet .dispatch t) :=
      .native _ move (Or.inl (by decide)) (Or.inl (by cases kind <;> trivial))
    have nativeGap : Original.permitsNativeGap s (.fleet event) t := by
      unfold RuleRunner.Rules.permitsNativeGap
      split
      · trivial
      · exact native
    have drainGap : Original.permitsDrainGap s (.fleet event) t := by
      unfold RuleRunner.Rules.permitsDrainGap
      split
      · trivial
      · exact drain
    exact ⟨.gap (.fleet _), _, rfl, .gap s gap routed (RuleRunner.State.keepsModeAtOfKeepsMode mode) (Or.inl rfl)
      nativeGap drainGap, Or.inr (Or.inl normal), rfl⟩

/-- A quiet sample can process the exact durable parent request even if the
owning drain has crashed or the Envoy replay cursor is disconnected. -/
theorem exactParentHandlerEnabled (s : RuleRunner.State) (key : ParentDutyKey) (duty : ParentDuty)
    (pending : (fleet s).engine.pending key = some duty) (fresh : (fleet s).engine.owed key = none)
    (unanswered : (fleet s).engine.refused key = none) (quiet : s.native.pendingInput = none)
    (mode : s.keepsMode s.fleet) :
    ∃ e t, RuleRunner.Step Original s .dispatch e t ∧ RuleRunner.NativeUrgency.permits Original s e ∧
      ((timedEvent e = some (commitEvent key) ∧ (fleet t).engine.owed key = some duty) ∨
       (timedEvent e = some (refuseEvent key) ∧ (fleet t).engine.refused key = some () ∧
         ¬ key.current (world s))) := by
  by_cases current : key.current (world s)
  · let next := { (fleet s).engine with owed := put (fleet s).engine.owed key (some duty) }
    let t := s.fleet.afterBase (.engine (.commit key)) { (fleet s) with engine := next }
    have move : TimedFleet.Step s.fleet .dispatch (commitEvent key) t :=
      .base _ _ _ _ (.engine _ _ _ _ (.commitDuty _ key duty pending current fresh unanswered) trivial trivial)
        trivial trivial
    have keeps : s.keepsMode t := mode
    obtain ⟨routed, after, event, actual, urgency, frame⟩ := liftParentAnswer s t _ (.commit key) move quiet keeps rfl
    refine ⟨routed, after, actual, urgency, Or.inl ⟨event, ?_⟩⟩
    change after.fleet.fleet.engine.owed key = some duty
    rw [frame, TimedFleet.afterBaseFleet]
    simp [put, next]
  · let next := { (fleet s).engine with refused := put (fleet s).engine.refused key (some ()) }
    let t := s.fleet.afterBase (.engine (.refuseStaleDuty key)) { (fleet s) with engine := next }
    have move : TimedFleet.Step s.fleet .dispatch (refuseEvent key) t :=
      .base _ _ _ _ (.engine _ _ _ _ (.refuseStaleDuty _ key duty pending current fresh unanswered) trivial trivial)
        trivial trivial
    have keeps : s.keepsMode t := mode
    obtain ⟨routed, after, event, actual, urgency, frame⟩ := liftParentAnswer s t _ (.refuse key) move quiet keeps rfl
    refine ⟨routed, after, actual, urgency, Or.inr ⟨event, ?_, current⟩⟩
    change after.fleet.fleet.engine.refused key = some ()
    rw [frame, TimedFleet.afterBaseFleet]
    simp [put, next]

/-- Dispatch can open the same-clock duty from a refused envelope that is
current again, without changing the old wire reply. -/
theorem exactParentRearmEnabled (s : RuleRunner.State) (key : ParentDutyKey) (duty : ParentDuty)
    (pending : (fleet s).engine.pending key = some duty) (fresh : (fleet s).engine.owed key = none)
    (refused : (fleet s).engine.refused key = some ()) (current : key.current (world s))
    (quiet : s.native.pendingInput = none) (mode : s.keepsMode s.fleet) :
    ∃ e t, timedEvent e = some (rearmEvent key) ∧ RuleRunner.Step Original s .dispatch e t ∧
      RuleRunner.NativeUrgency.permits Original s e ∧ (fleet t).engine.owed key = some duty ∧
      RuleRunner.DurableReply t (.parent key) = some .parentRefused := by
  let next := { (fleet s).engine with owed := put (fleet s).engine.owed key (some duty) }
  let t := s.fleet.afterBase (.engine (.rearmDuty key)) { (fleet s) with engine := next }
  have move : TimedFleet.Step s.fleet .dispatch (rearmEvent key) t :=
    .base _ _ _ _ (.engine _ _ _ _ (.rearmDuty _ key duty pending refused current fresh) trivial trivial)
      trivial trivial
  obtain ⟨event, after, same, actual, urgency, frame⟩ :=
    liftParentAnswer s t _ (.rearm key) move quiet mode rfl
  refine ⟨event, after, same, actual, urgency, ?_, ?_⟩
  · change after.fleet.fleet.engine.owed key = some duty
    rw [frame, TimedFleet.afterBaseFleet]
    simp [put, next]
  · change (match after.fleet.fleet.engine.refused key with
      | some () => some RuleRunner.ReplyPayload.parentRefused
      | none => (after.fleet.fleet.engine.owed key).map RuleRunner.ReplyPayload.parentCommitted) = some .parentRefused
    rw [frame, TimedFleet.afterBaseFleet]
    change (match (fleet s).engine.refused key with
      | some () => some RuleRunner.ReplyPayload.parentRefused
      | none => (put (fleet s).engine.owed key (some duty) key).map RuleRunner.ReplyPayload.parentCommitted) =
        some .parentRefused
    rw [refused]

private def OpenEnvelope (s : Fleet.State) (key : ParentDutyKey) (duty : ParentDuty) : Prop :=
  s.engine.pending key = some duty ∧ s.engine.owed key = none ∧ s.engine.refused key = none

private def AnsweredEnvelope (s t : Fleet.State) (key : ParentDutyKey) (duty : ParentDuty) : Prop :=
  t.engine.owed key = some duty ∨ (t.engine.refused key = some () ∧ ¬ key.current s.engine.world)

private theorem coreFrame {s t : V7.State} {p e}
    (step : V7.Step s p e t) (key : ParentDutyKey) (duty : ParentDuty)
    (sent : s.pending key = some duty) (fresh : s.owed key = none) (waiting : s.refused key = none) :
    (t.pending key = some duty ∧ t.owed key = none ∧ t.refused key = none ∧ e ≠ .commit key ∧ e ≠ .refuseStaleDuty key) ∨
      (t.owed key = some duty ∨ (t.refused key = some () ∧ ¬ key.current s.world)) := by
  cases step <;> try exact Or.inl ⟨sent, fresh, waiting, (by intro h; cases h), (by intro h; cases h)⟩
  case overdueChild =>
    expose_names
    have other : key ≠ key_1 := by
      intro h
      subst key_1
      rw [new] at sent
      cases sent
    exact Or.inl ⟨(by simpa [put, other] using sent), fresh, waiting,
      (by intro h; cases h), (by intro h; cases h)⟩
  case reportRepeatedFailure =>
    expose_names
    have other : key ≠ key_1 := by
      intro h
      subst key_1
      rw [new] at sent
      cases sent
    exact Or.inl ⟨(by simpa [put, other] using sent), fresh, waiting,
      (by intro h; cases h), (by intro h; cases h)⟩
  case commitDuty =>
    expose_names
    by_cases same : key = key_1
    · subst key_1
      have exactId := Option.some.inj (sent.symm.trans sent_1)
      subst duty_1
      exact Or.inr (Or.inl (by simp [put]))
    · exact Or.inl ⟨sent, (by simpa [put, same] using fresh), waiting,
        (fun h => same (V7.Action.commit.inj h).symm), (by intro h; cases h)⟩
  case refuseStaleDuty =>
    expose_names
    by_cases same : key = key_1
    · subst key_1
      exact Or.inr (Or.inr ⟨by simp [put], stale⟩)
    · exact Or.inl ⟨sent, fresh, (by simpa [put, same] using waiting), (by intro h; cases h),
        (fun h => same (V7.Action.refuseStaleDuty.inj h).symm)⟩
  case rearmDuty k _ _ refused _ _ =>
    by_cases same : key = k
    · subst k
      rw [waiting] at refused
      cases refused
    · exact Or.inl ⟨sent, (by simpa [put, same] using fresh), waiting,
        (by intro h; cases h), (by intro h; cases h)⟩

private def FleetParentFrame (s t : Fleet.State) (label : Fleet.Action) (key : ParentDutyKey)
    (duty : ParentDuty) : Prop :=
  OpenEnvelope s key duty →
    (OpenEnvelope t key duty ∧ label ≠ .engine (.commit key) ∧ label ≠ .engine (.refuseStaleDuty key)) ∨
      AnsweredEnvelope s t key duty

private theorem fleetParentFrame {s t : Fleet.State} {part label}
    (move : Fleet.Step s part label t) (key : ParentDutyKey) (duty : ParentDuty) :
    FleetParentFrame s t label key duty := by
  intro old
  cases move <;> try exact Or.inl ⟨old, (by intro h; cases h), (by intro h; cases h)⟩
  case engine =>
    expose_names
    rcases coreFrame move key duty old.1 old.2.1 old.2.2 with ⟨sent, fresh, no, notCommit, notRefuse⟩ | done
    · exact Or.inl ⟨⟨sent, fresh, no⟩, fun h => notCommit (Fleet.Action.engine.inj h),
        fun h => notRefuse (Fleet.Action.engine.inj h)⟩
    · exact Or.inr done
  case work =>
    cases ‹WorkStep _ _ _ _› <;>
      first | exact Or.inl ⟨old, (by intro h; cases h), (by intro h; cases h)⟩ | contradiction
  case terminal =>
    cases ‹TerminalStep _ _ _ _› <;>
      first | exact Or.inl ⟨old, (by intro h; cases h), (by intro h; cases h)⟩ | contradiction

private def ParentFrame (s t : Fleet.State) (commits refuses : Prop)
    (key : ParentDutyKey) (duty : ParentDuty) : Prop :=
  OpenEnvelope s key duty → (OpenEnvelope t key duty ∧ ¬ commits ∧ ¬ refuses) ∨ AnsweredEnvelope s t key duty

private theorem ParentFrame.lift {s t : Fleet.State} {a b c d : Prop} {key duty}
    (frame : ParentFrame s t a b key duty) (commits : c → a) (refuses : d → b) :
    ParentFrame s t c d key duty := fun openAt =>
  (frame openAt).imp (fun ⟨saved, noCommit, noRefuse⟩ =>
    ⟨saved, fun chose => noCommit (commits chose), fun chose => noRefuse (refuses chose)⟩) (fun h => h)

private theorem timedParentFrame {s t : TimedFleet.State} {part label}
    (move : TimedFleet.Step s part label t) (key : ParentDutyKey) (duty : ParentDuty) :
    ParentFrame s.fleet t.fleet (label = commitEvent key) (label = refuseEvent key) key duty := by
  have original := fleetParentFrame (TimedFleet.projectsFleet move) key duty
  exact ParentFrame.lift original (congrArg TimedFleet.Event.project) (congrArg TimedFleet.Event.project)

private theorem observationParentFrame {s t : TimedFleet.State} {label}
    (move : AdmissionControls.DispatchObservation s label t) (key : ParentDutyKey) (duty : ParentDuty) :
    ParentFrame s.fleet t.fleet (label = commitEvent key) (label = refuseEvent key) key duty := by
  intro old
  cases move <;> exact Or.inl ⟨old, (by intro h; cases h), (by intro h; cases h)⟩

private theorem admissionParentFrame {s t : TimedFleet.State} {part label}
    (move : AdmissionControls.MoveWith .original s part label t) (key : ParentDutyKey) (duty : ParentDuty) :
    ParentFrame s.fleet t.fleet (label = commitEvent key) (label = refuseEvent key) key duty := by
  cases move <;> first
  | exact timedParentFrame (by assumption) key duty
  | exact observationParentFrame (by assumption) key duty
  | contradiction

private theorem gapParentFrame {s t : GapControls.State} {part label}
    (move : GapControls.Step .original s part label t) (key : ParentDutyKey) (duty : ParentDuty) :
    ParentFrame s.fleet.fleet t.fleet.fleet (label = .fleet (commitEvent key)) (label = .fleet (refuseEvent key))
      key duty := by
  cases move with
  | native =>
    exact (timedParentFrame ‹TimedFleet.Step _ _ _ _› key duty).lift GapControls.Event.fleet.inj GapControls.Event.fleet.inj
  | retire =>
    exact (timedParentFrame ‹TimedFleet.Step _ _ _ _› key duty).lift (by intro h; cases h) (by intro h; cases h)
  | _ => exact fun old => Or.inl ⟨old, (by intro h; cases h), (by intro h; cases h)⟩

private theorem quietParentFrame {s t : Fleet.State} {c f : Prop} {key duty}
    (frame : OpenEnvelope s key duty → OpenEnvelope t key duty) (noCommit : ¬ c) (noRefuse : ¬ f) :
    ParentFrame s t c f key duty := fun known => Or.inl ⟨frame known, noCommit, noRefuse⟩

private theorem finalizationKeepsEnvelope {allow} {s next : NativeFinalization.State} {f t part label}
    (move : NativeFinalization.StepWith allow s f part label next t) {key duty}
    (pending : OpenEnvelope f.fleet key duty) : OpenEnvelope t.fleet key duty := by
  cases move <;> try exact pending
  case observeOpen =>
    unfold NativeFinalization.observeOpenFleet
    split <;> exact pending
  case record =>
    unfold NativeFinalization.recordFleet
    split <;> exact pending

private theorem dutyKeepsEnvelope {s next : NativeDuties.State} {z z' : NativeFinalization.State}
    {f t part label} (move : NativeDuties.Step s f z part label next t z') {key duty}
    (pending : OpenEnvelope f.fleet key duty) : OpenEnvelope t.fleet key duty := by
  cases move <;> try exact pending
  case delivery =>
    expose_names
    cases duty_1 <;> exact pending
  case finalized =>
    expose_names
    exact finalizationKeepsEnvelope recorded pending
private theorem gapParentLabel {e : GapControls.Event} {event : TimedFleet.Event}
    (h : timedEvent (.gap e) = some event) : e = .fleet event := by
  cases e with
  | fleet label => exact congrArg GapControls.Event.fleet (Option.some.inj h)
  | _ => cases h


private theorem nativeParentFrame {s t : RuleRunner.State} {part label}
    (move : RuleRunner.Step Original s part label t) (key : ParentDutyKey) (duty : ParentDuty) :
    ParentFrame s.fleet.fleet t.fleet.fleet
      (timedEvent label = some (commitEvent key)) (timedEvent label = some (refuseEvent key)) key duty := by
  cases move <;> try exact quietParentFrame (fun old => old) (by intro h; cases h) (by intro h; cases h)
  case fleet =>
    expose_names
    exact (timedParentFrame (Audit.originalStep move) key duty).lift Option.some.inj Option.some.inj
  case admission =>
    expose_names
    exact (admissionParentFrame move key duty).lift Option.some.inj Option.some.inj
  case parent =>
    expose_names
    rcases ParentCapacityControls.originalMoves move with moved | ⟨_, observed⟩
    · exact (timedParentFrame moved key duty).lift Option.some.inj Option.some.inj
    · exact (observationParentFrame observed key duty).lift Option.some.inj Option.some.inj
  case gap =>
    expose_names
    exact (gapParentFrame move key duty).lift gapParentLabel gapParentLabel
  case eligibility =>
    expose_names
    rcases applied with ⟨_, rfl⟩ | ⟨_, rfl⟩
    · exact (timedParentFrame (Audit.originalStep publish) key duty).lift Option.some.inj Option.some.inj
    · exact quietParentFrame (fun h => h) (by intro h; cases h) (by intro h; cases h)
  case drain =>
    expose_names
    apply quietParentFrame _ (by intro h; cases h) (by intro h; cases h)
    intro old
    cases move <;> first | exact old | contradiction | skip
    case cancelWorkerReservation =>
      unfold NativeDrain.writeWorkerRedecision
      split <;> exact old
  case workerClock =>
    expose_names
    apply quietParentFrame _ (by intro h; cases h) (by intro h; cases h)
    intro old
    cases move <;> exact old
  case workerDueSource =>
    expose_names
    apply quietParentFrame _ (by intro h; cases h) (by intro h; cases h)
    intro old
    cases move <;> exact old
  case dutyInput =>
    expose_names
    cases duty_1 <;>
      apply quietParentFrame _ (by intro h; cases h) (by intro h; cases h)
    all_goals
      intro old
      cases move <;> first | exact old | exact dutyKeepsEnvelope (by assumption) old
  case trainInput =>
    expose_names
    apply quietParentFrame _ (by intro h; cases h) (by intro h; cases h)
    intro old
    cases move <;> first | exact old | exact finalizationKeepsEnvelope (by assumption) old
  case duties =>
    expose_names
    apply quietParentFrame (dutyKeepsEnvelope move)
    all_goals
      cases ‹NativeDuties.Event› with
      | delivery duty id => cases duty <;> intro h <;> cases h
      | _ => intro h; cases h
  case finalization =>
    expose_names
    exact quietParentFrame (finalizationKeepsEnvelope move) (by intro h; cases h) (by intro h; cases h)
  case creditWrongDelivery =>
    expose_names
    simp [RuleRunner.Rules.creditsWrongDelivery] at fault

private theorem parentFrameAt (r : Runner Original) (n : Nat) (key : ParentDutyKey) (duty : ParentDuty) :
    ParentFrame (fleet (r.state n)) (fleet (r.state (n + 1))) (Seen r n (commitEvent key))
      (Seen r n (refuseEvent key)) key duty := by
  have actual := r.valid n
  cases sent : r.senderEvent n with
  | none =>
    rw [sent] at actual
    have policy : r.policy n = Original := by simp [Runner.policy]
    have step := actual.1
    change RuleRunner.Step (r.policy n) _ _ _ _ at step
    rw [policy] at step
    exact nativeParentFrame step key duty
  | some sender =>
    have retained := ((r.senderMoveAt n sender).mp sent)
    rw [retained.2.1]
    have label : r.event n = .sender sender := retained.1
    refine quietParentFrame (fun old => old) ?_ ?_ <;>
      intro h <;> change timedEvent (r.event n) = some _ at h <;> rw [label] at h <;> cases h

private theorem recurringEither {a b : Nat → Prop} (n : Nat)
    (offered : ∀ k ≥ n, ∃ m ≥ k, a m ∨ b m) :
    (∀ k ≥ n, ∃ m ≥ k, a m) ∨ ∀ k ≥ n, ∃ m ≥ k, b m := by
  classical
  by_cases recur : ∀ k ≥ n, ∃ m ≥ k, a m
  · exact Or.inl recur
  · have blocker : ∃ start ≥ n, ∀ m ≥ start, ¬ a m := by
      apply Classical.byContradiction
      intro absent
      apply recur
      intro k later
      apply Classical.byContradiction
      intro missing
      exact absent ⟨k, later, fun m after offer => missing ⟨m, after, offer⟩⟩
    obtain ⟨start, atLeast, noA⟩ := blocker
    right
    intro k later
    obtain ⟨m, after, act⟩ := offered (max k start) (by omega)
    exact ⟨m, by omega, act.resolve_left (noA m (by omega))⟩

/-- A booted composed request continues to owe either its recorded parent
duty or its stale-instance refusal. Event-only Dispatch service supplies
the exact real handler at a recurring quiet opportunity. -/
theorem parentOutboxEventuallySettles (r : Runner Original) (limits : Limits)
    (configured : ∀ n, (r.state n).native.limits = some limits) (dispatch : DispatchService r)
    (n : Nat) (key : ParentDutyKey) (duty : ParentDuty)
    (openAt : OpenEnvelope (fleet (r.state n)) key duty)
    (mode : (r.state n).keepsMode (r.state n).fleet) :
    ∃ m ≥ n, AnsweredEnvelope (fleet (r.state m)) (fleet (r.state (m + 1))) key duty := by
  apply Classical.byContradiction
  intro notAnswered
  have openForever (k : Nat) : OpenEnvelope (fleet (r.state (n + k))) key duty := by
    induction k with
    | zero => exact openAt
    | succ k prior =>
      exact ((parentFrameAt r (n + k) key duty prior).resolve_right (fun done =>
        notAnswered ⟨n + k, by omega, done⟩)).1
  have stays (m : Nat) (later : n ≤ m) : OpenEnvelope (fleet (r.state m)) key duty := by
    obtain ⟨k, rfl⟩ := Nat.exists_eq_add_of_le later
    exact openForever k
  let selectable := fun m label => ∃ e t, timedEvent e = some label ∧
    RuleRunner.Step (r.policy m) (r.state m) .dispatch e t ∧
    RuleRunner.NativeUrgency.permits (r.policy m) (r.state m) e
  have recur : ∀ k ≥ n, ∃ m ≥ k, selectable m (commitEvent key) ∨ selectable m (refuseEvent key) := by
    intro k later
    obtain ⟨m, atLeast, quiet⟩ := nextQuietSample r limits k configured
    have actual := stays m (Nat.le_trans later atLeast)
    have pinned : r.policy m = Original := by simp [Runner.policy]
    have reflected := modeFramePersists r n mode m (Nat.le_trans later atLeast)
    obtain ⟨e, t, taken, permits, result⟩ := exactParentHandlerEnabled (r.state m) key duty actual.1
      actual.2.1 actual.2.2 quiet reflected
    refine ⟨m, atLeast, ?_⟩
    exact result.imp (fun h => ⟨e, t, h.1, pinned.symm ▸ taken, pinned.symm ▸ permits⟩)
      (fun h => ⟨e, t, h.1, pinned.symm ▸ taken, pinned.symm ▸ permits⟩)
  rcases recurringEither n recur with commit | refuse
  · obtain ⟨m, atLeast, _, label⟩ := dispatch.1 (commitEvent key) trivial n commit
    have frame := parentFrameAt r m key duty (stays m atLeast)
    exact notAnswered ⟨m, atLeast, frame.resolve_left (fun unchanged => unchanged.2.1 label)⟩
  · obtain ⟨m, atLeast, _, label⟩ := dispatch.1 (refuseEvent key) trivial n refuse
    have frame := parentFrameAt r m key duty (stays m atLeast)
    exact notAnswered ⟨m, atLeast, frame.resolve_left (fun unchanged => unchanged.2.2 label)⟩

private theorem pendingEstablishesMode {s t : RuleRunner.State} {p event key duty}
    (step : RuleRunner.Step Original s p event t)
    (prior : (fleet s).engine.pending key = some duty → s.keepsMode s.fleet)
    (pending : (fleet t).engine.pending key = some duty) :
    t.keepsMode t.fleet := by
  have carried := step.preservesModeAttachment.2
  cases step <;> first | assumption | exact carried (prior pending) | skip
  case fleet =>
    expose_names
    cases e <;> try exact keepsMode
    cases Audit.originalStep move
    exact carried (prior pending)
  case gap =>
    expose_names
    cases e <;> try exact keepsMode
    rename_i label
    cases label <;> try exact keepsMode
    cases move
    cases ‹TimedFleet.Step _ _ _ _›
    exact carried (prior pending)

theorem bootedParentMode (r : Runner Original) (boot : Boots r) (key : ParentDutyKey)
    (duty : ParentDuty) (n : Nat) :
    (fleet (r.state n)).engine.pending key = some duty → (r.state n).keepsMode (r.state n).fleet := by
  induction n with
  | zero =>
    intro impossible
    obtain ⟨⟨_, _, _, initial⟩, _⟩ := boot
    change (r.state 0).fleet.fleet.engine.pending key = some duty at impossible
    rw [initial] at impossible
    cases impossible
  | succ n prior =>
    intro pending
    cases tagged : r.senderEvent n with
    | none =>
      have move := r.valid n
      rw [tagged] at move
      have pinned : r.policy n = Original := by simp [Runner.policy]
      have step := move.1
      change RuleRunner.Step (r.policy n) _ _ _ _ at step
      rw [pinned] at step
      exact pendingEstablishesMode step prior pending
    | some action =>
      have same := ((r.senderMoveAt n action).mp tagged).2.1
      rw [same] at pending ⊢
      exact prior pending

/-- An exact parent outbox envelope settles in the original composed run.
Only the real handler writes either the original payload or the stale refusal. -/
theorem parentOutboxProgress (r : Runner Original) (input : InputTrace) (boot : Boots r)
    (causal : CausalInputs r input) (dispatch : DispatchService r)
    (n : Nat) (key : ParentDutyKey) (duty : ParentDuty)
    (sent : (fleet (r.state n)).engine.pending key = some duty)
    (unanswered : (fleet (r.state n)).engine.owed key = none)
    (unrefused : (fleet (r.state n)).engine.refused key = none) :
    ∃ m ≥ n, (fleet (r.state (m + 1))).engine.owed key = some duty ∨
      ((fleet (r.state (m + 1))).engine.refused key = some () ∧ ¬ key.current (world (r.state m))) := by
  have initial : (r.state 0).native.limits = some input.limits := by
    obtain ⟨_, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, configured⟩ := causal.1
    exact configured
  exact parentOutboxEventuallySettles r input.limits
    (fun m => (r.configurationIsImmutable m).trans initial) dispatch n key duty
    ⟨sent, unanswered, unrefused⟩ (bootedParentMode r boot key duty n sent)

#print axioms parentOutboxProgress

#print axioms parentOutboxEventuallySettles

#print axioms exactParentHandlerEnabled
#print axioms bootedParentMode
#print axioms exactParentRearmEnabled

end Engine.V7.Contracts.Proofs.R9

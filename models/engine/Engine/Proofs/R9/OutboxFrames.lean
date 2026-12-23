import Engine.Proofs.R9.TerminalProgress

namespace Engine.V7.Contracts.Proofs.R9

open Engine.V6 TimedFleet

private abbrev grantAnswer (id : Nat) : TimedFleet.Event := .base (.admission (.reply id))
private abbrev workAnswer (id : Nat) : TimedFleet.Event := .base (.work (.answer id))

private theorem putFresh {α : Type} {rows : Table Nat α} {id other : Nat} {stored new : α}
    (known : rows id = some stored) (fresh : rows other = none) : put rows other (some new) id = some stored := by
  by_cases same : id = other
  · subst other
    rw [fresh] at known
    cases known
  · simpa [put, same] using known

private theorem workCommitFinishes {duty : DispatchDuty} {s t : World}
    (act : Move s .dispatch duty.effect.action t) : duty.effect.completed t := by
  cases duty with
  | deliver id =>
    cases act
    expose_names
    exact ⟨r, ⟨r.key, now, deadline⟩, by simp [put], by simp [put], rfl⟩
  | commit obligation decision =>
    cases act
    exact ⟨by assumption, by simp [put]⟩

private structure ReplyFrame (s t : Fleet.State) (grantLabel workLabel : Nat → Prop) : Prop where
  grantSticks : ∀ id res, s.grants id = some res → t.grants id = some res
  workSticks : ∀ id duty, s.workRequests id = some duty → t.workRequests id = some duty
  grantWrite : ∀ id res, s.grants id = some res → s.grantReplies id = none →
    t.grantReplies id = none ∨ (grantLabel id ∧ t.grantReplies id = some (s.admission.answer res).1)
  workWrite : ∀ id duty, s.workRequests id = some duty → s.workReplies id = none →
    t.workReplies id = none ∨ (workLabel id ∧ ∃ reply, t.workReplies id = some reply ∧
      WorkReplyValid s.engine.world t.engine.world duty reply)

private theorem frameOfEqualTables {s t : Fleet.State} {g w : Nat → Prop}
    (greq : t.grants = s.grants) (greply : t.grantReplies = s.grantReplies)
    (wreq : t.workRequests = s.workRequests) (wreply : t.workReplies = s.workReplies) : ReplyFrame s t g w :=
  ⟨fun id _ stored => (congrFun greq id).trans stored, fun id _ stored => (congrFun wreq id).trans stored,
    fun id _ _ absent => Or.inl ((congrFun greply id).trans absent),
    fun id _ _ absent => Or.inl ((congrFun wreply id).trans absent)⟩

private theorem ReplyFrame.liftLabels {s t : Fleet.State} {oldG oldW g w : Nat → Prop}
    (frame : ReplyFrame s t oldG oldW) (moveG : ∀ id, oldG id → g id) (moveW : ∀ id, oldW id → w id) :
    ReplyFrame s t g w :=
  ⟨frame.grantSticks, frame.workSticks,
    fun id res sent pending => (frame.grantWrite id res sent pending).imp (fun h => h)
      (fun result => ⟨moveG id result.1, result.2⟩),
    fun id duty sent pending => (frame.workWrite id duty sent pending).imp (fun h => h)
      (fun result => ⟨moveW id result.1, result.2⟩)⟩

private theorem admissionReplyFrame {s : Fleet.State} {t : Admission.State} {p a}
    (move : Admission.Step s.admission p a t) :
    ReplyFrame s (s.applyAdmission t) (fun id => a = .reply id) (fun _ => False) := by
  cases move <;> try exact frameOfEqualTables rfl rfl rfl rfl
  case reserve =>
    refine ⟨?_, fun _ _ h => h, fun _ _ _ h => Or.inl h, fun _ _ _ h => Or.inl h⟩
    intro id res known
    exact putFresh known (by assumption)
  case answer =>
    expose_names
    refine ⟨fun _ _ h => h, fun _ _ h => h, ?_, fun _ _ _ h => Or.inl h⟩
    intro asked payload known openReq
    by_cases same : asked = id
    · subst asked
      have linked := Option.some.inj (known.symm.trans sent)
      subst payload
      exact Or.inr ⟨rfl, by simp [Fleet.State.applyAdmission, put]⟩
    · exact Or.inl (by simpa [Fleet.State.applyAdmission, Fleet.State.admission, put, same] using openReq)

private theorem workReplyFrame {s : Fleet.State} {t : WorkState} {p a}
    (move : WorkStep s.work p a t) :
    ReplyFrame s (s.applyWork t) (fun _ => False) (fun id => a = .answer id) := by
  cases move <;> try exact frameOfEqualTables rfl rfl rfl rfl
  case enqueue =>
    refine ⟨fun _ _ h => h, ?_, fun _ _ _ h => Or.inl h, fun _ _ _ h => Or.inl h⟩
    intro id duty known
    exact putFresh known (by assumption)
  case rejectDecision =>
    expose_names
    refine ⟨fun _ _ h => h, fun _ _ h => h, fun _ _ _ h => Or.inl h, ?_⟩
    intro asked payload known openReq
    by_cases same : asked = transport
    · change s.work.requests asked = some payload at known
      rw [same, fresh] at known
      cases known
    · apply Or.inl
      change put s.workReplies transport (some .preconditionFailed) asked = none
      rw [put, ite_eq_right same]
      exact openReq
  all_goals
    expose_names
    refine ⟨fun _ _ h => h, fun _ _ h => h, fun _ _ _ h => Or.inl h, ?_⟩
    intro asked payload known openReq
    by_cases same : asked = id
    · subst asked
      have linked := Option.some.inj (known.symm.trans sent)
      subst payload
      first
      | exact Or.inr ⟨rfl, .committed, by simp [Fleet.State.applyWork, put], workCommitFinishes commit⟩
      | exact Or.inr ⟨rfl, .committed, by simp [Fleet.State.applyWork, put], completed⟩
      | exact Or.inr ⟨rfl, .preconditionFailed, by simp [Fleet.State.applyWork, WorkState.refuse, put], ⟨notReady, notCommitted⟩⟩
    · exact Or.inl (by simpa [Fleet.State.applyWork, WorkState.refuse, Fleet.State.work, put, same] using openReq)

private theorem fleetReplyFrame {s t : Fleet.State} {p a} (step : Fleet.Step s p a t) :
    ReplyFrame s t (fun id => a = .admission (.reply id)) (fun id => a = .work (.answer id)) := by
  cases step <;> try exact frameOfEqualTables rfl rfl rfl rfl
  case admission =>
    expose_names
    exact (admissionReplyFrame move).liftLabels (fun _ => congrArg Fleet.Action.admission) (fun _ => False.elim)
  case work =>
    expose_names
    exact (workReplyFrame move).liftLabels (fun _ => False.elim) (fun _ => congrArg Fleet.Action.work)

private theorem timedReplyFrame {s t : TimedFleet.State} {p e} (step : TimedFleet.Step s p e t) :
    ReplyFrame s.fleet t.fleet (fun id => e = grantAnswer id) (fun id => e = workAnswer id) := by
  refine (fleetReplyFrame (TimedFleet.projectsFleet step)).liftLabels ?_ ?_
  all_goals cases e <;> intro _ found <;> cases found <;> rfl

private theorem admissionObservedFrame {s t : TimedFleet.State} {e}
    (obs : AdmissionControls.DispatchObservation s e t) :
    ReplyFrame s.fleet t.fleet (fun id => e = grantAnswer id) (fun id => e = workAnswer id) := by
  cases obs <;> exact frameOfEqualTables rfl rfl rfl rfl

private theorem admissionRouterFrame {s t : TimedFleet.State} {p e}
    (move : AdmissionControls.MoveWith .original s p e t) :
    ReplyFrame s.fleet t.fleet (fun id => e = grantAnswer id) (fun id => e = workAnswer id) := by
  cases move <;> first
  | exact timedReplyFrame (by assumption)
  | exact admissionObservedFrame (by assumption)
  | contradiction

private theorem gapReplyFrame {s t : GapControls.State} {p e} (move : GapControls.Step .original s p e t) :
    ReplyFrame s.fleet.fleet t.fleet.fleet (fun id => e = .fleet (grantAnswer id)) (fun id => e = .fleet (workAnswer id)) := by
  cases move <;> try exact frameOfEqualTables rfl rfl rfl rfl
  case native =>
    exact (timedReplyFrame ‹TimedFleet.Step _ _ _ _›).liftLabels (fun _ => congrArg GapControls.Event.fleet)
      (fun _ => congrArg GapControls.Event.fleet)
  case retire =>
    exact (timedReplyFrame ‹TimedFleet.Step _ _ _ _›).liftLabels
      (fun _ h => by cases h) (fun _ h => by cases h)

private theorem finalizationReplyFrame {allow} {s next : NativeFinalization.State} {f t p e}
    (move : NativeFinalization.StepWith allow s f p e next t) : ReplyFrame f.fleet t.fleet (fun _ => False) (fun _ => False) := by
  cases move <;> try exact frameOfEqualTables rfl rfl rfl rfl
  case observeOpen =>
    unfold NativeFinalization.observeOpenFleet
    split <;> exact frameOfEqualTables rfl rfl rfl rfl
  case record =>
    unfold NativeFinalization.recordFleet
    split <;> exact frameOfEqualTables rfl rfl rfl rfl

private theorem dutyReplyFrame {s next : NativeDuties.State} {z z' : NativeFinalization.State} {f t p e}
    (move : NativeDuties.Step s f z p e next t z') : ReplyFrame f.fleet t.fleet (fun _ => False) (fun _ => False) := by
  cases move <;> try exact frameOfEqualTables rfl rfl rfl rfl
  case delivery =>
    expose_names
    cases duty <;> exact frameOfEqualTables rfl rfl rfl rfl
  case finalized =>
    expose_names
    have frame := finalizationReplyFrame recorded
    exact ⟨frame.grantSticks, frame.workSticks,
      fun id res known pending => Or.inl ((frame.grantWrite id res known pending).resolve_right (fun h => h.1)),
      fun id duty known pending => Or.inl ((frame.workWrite id duty known pending).resolve_right (fun h => h.1))⟩

private theorem nativeReplyFrame {s t : RuleRunner.State} {p e}
    (move : RuleRunner.Step Original s p e t) : ReplyFrame s.fleet.fleet t.fleet.fleet
      (fun id => timedEvent e = some (grantAnswer id)) (fun id => timedEvent e = some (workAnswer id)) := by
  cases move <;> try exact frameOfEqualTables rfl rfl rfl rfl
  case fleet =>
    expose_names
    exact (timedReplyFrame (Audit.originalStep move)).liftLabels (fun _ => congrArg some) (fun _ => congrArg some)
  case admission =>
    expose_names
    exact (admissionRouterFrame move).liftLabels (fun _ => congrArg some) (fun _ => congrArg some)
  case parent =>
    expose_names
    rcases ParentCapacityControls.originalMoves move with native | ⟨_, observed⟩
    · exact (timedReplyFrame native).liftLabels (fun _ => congrArg some) (fun _ => congrArg some)
    · exact (admissionObservedFrame observed).liftLabels (fun _ => congrArg some) (fun _ => congrArg some)
  case gap =>
    expose_names
    exact (gapReplyFrame move).liftLabels (fun _ h => by cases h; rfl) (fun _ h => by cases h; rfl)
  case eligibility =>
    expose_names
    rcases applied with ⟨_, rfl⟩ | ⟨_, rfl⟩
    · exact (timedReplyFrame (Audit.originalStep publish)).liftLabels (fun _ => congrArg some) (fun _ => congrArg some)
    · exact frameOfEqualTables rfl rfl rfl rfl
  case workerClock =>
    expose_names
    cases move <;> exact frameOfEqualTables rfl rfl rfl rfl
  case workerDueSource =>
    expose_names
    cases move <;> exact frameOfEqualTables rfl rfl rfl rfl
  case drain =>
    expose_names
    cases move <;> first | exact frameOfEqualTables rfl rfl rfl rfl | contradiction | skip
    case cancelWorkerReservation =>
      unfold NativeDrain.writeWorkerRedecision
      split <;> exact frameOfEqualTables rfl rfl rfl rfl
  case dutyInput =>
    expose_names
    cases move <;> first
    | exact frameOfEqualTables rfl rfl rfl rfl
    | exact (dutyReplyFrame (by assumption)).liftLabels (fun _ => False.elim) (fun _ => False.elim)
  case trainInput =>
    expose_names
    cases move <;> first
    | exact frameOfEqualTables rfl rfl rfl rfl
    | exact (finalizationReplyFrame (by assumption)).liftLabels (fun _ => False.elim) (fun _ => False.elim)
  case duties =>
    expose_names
    exact (dutyReplyFrame move).liftLabels (fun _ => False.elim) (fun _ => False.elim)
  case finalization =>
    expose_names
    exact (finalizationReplyFrame move).liftLabels (fun _ => False.elim) (fun _ => False.elim)
  case creditWrongDelivery =>
    expose_names
    simp [RuleRunner.Rules.creditsWrongDelivery] at fault

private theorem replyFrameAt (r : Runner Original) (n : Nat) : ReplyFrame (fleet (r.state n)) (fleet (r.state (n + 1)))
    (fun id => Seen r n (grantAnswer id)) (fun id => Seen r n (workAnswer id)) := by
  have valid := r.valid n
  cases chosen : r.senderEvent n with
  | none =>
    rw [chosen] at valid
    have policy : r.policy n = Original := by simp [Runner.policy]
    have step := valid.1
    change RuleRunner.Step (r.policy n) _ _ _ _ at step
    rw [policy] at step
    exact nativeReplyFrame step
  | some sender =>
    have same := ((r.senderMoveAt n sender).mp chosen).2.1
    rw [same]
    exact frameOfEqualTables rfl rfl rfl rfl

/-- A grant reply write cannot be fabricated by reordering transport, or by
changing the mode generation of an unresolved reservation. -/
theorem grantReplyHasExactHandler (r : Runner Original) (n id : Nat) (res : Admission.Reservation)
    (sent : (fleet (r.state n)).grants id = some res) (pending : (fleet (r.state n)).grantReplies id = none)
    (written : (fleet (r.state (n + 1))).grantReplies id ≠ none) :
    Seen r n (grantAnswer id) ∧
      (fleet (r.state (n + 1))).grantReplies id = some ((fleet (r.state n)).admission.answer res).1 :=
  ((replyFrameAt r n).grantWrite id res sent pending).resolve_left written

/-- A work reply comes from its own handler and validates its own payload. -/
theorem workReplyHasExactHandler (r : Runner Original) (n id : Nat) (duty : DispatchDuty)
    (sent : (fleet (r.state n)).workRequests id = some duty) (pending : (fleet (r.state n)).workReplies id = none)
    (written : (fleet (r.state (n + 1))).workReplies id ≠ none) :
    Seen r n (workAnswer id) ∧ ∃ reply, (fleet (r.state (n + 1))).workReplies id = some reply ∧
      WorkReplyValid (world (r.state n)) (world (r.state (n + 1))) duty reply :=
  ((replyFrameAt r n).workWrite id duty sent pending).resolve_left written

/-- Once submitted, the canonical admission and work requests cannot be
rewritten by a handler, by the wire, or by a grant mode handover. -/
theorem canonicalRequestsPersist (r : Runner Original) (n : Nat) :
    (∀ id res, (fleet (r.state n)).grants id = some res →
      ∀ m ≥ n, (fleet (r.state m)).grants id = some res) ∧
    (∀ id duty, (fleet (r.state n)).workRequests id = some duty →
      ∀ m ≥ n, (fleet (r.state m)).workRequests id = some duty) := by
  constructor
  · intro id res known m later
    have runs (k : Nat) : (fleet (r.state (n + k))).grants id = some res := by
      induction k with
      | zero => exact known
      | succ k old => exact (replyFrameAt r (n + k)).grantSticks id res old
    obtain ⟨k, rfl⟩ := Nat.exists_eq_add_of_le later
    exact runs k
  · intro id duty known m later
    have runs (k : Nat) : (fleet (r.state (n + k))).workRequests id = some duty := by
      induction k with
      | zero => exact known
      | succ k old => exact (replyFrameAt r (n + k)).workSticks id duty old
    obtain ⟨k, rfl⟩ := Nat.exists_eq_add_of_le later
    exact runs k

private inductive ReplyLabel : TimedFleet.Event → Prop where
  | grant (id : Nat) : ReplyLabel (grantAnswer id)
  | work (id : Nat) : ReplyLabel (workAnswer id)

private theorem replyRouting {e : RuleRunner.Event} {label : TimedFleet.Event}
    (kind : ReplyLabel label) (seen : timedEvent e = some label) :
    e = .fleet label ∨ e = .gap (.fleet label) := by
  cases e <;> try contradiction
  case fleet e => exact Or.inl (congrArg RuleRunner.Event.fleet (Option.some.inj seen))
  case gap e =>
    cases e <;> try contradiction
    exact Or.inr (congrArg (fun a => RuleRunner.Event.gap (.fleet a)) (Option.some.inj seen))
  case duties e =>
    cases e with
    | delivery duty id => cases duty <;> cases kind <;> cases seen
    | _ => cases kind <;> cases seen
  case dutyInput duty attempt => cases duty <;> cases kind <;> cases seen
  all_goals cases kind <;> cases seen

private theorem replyObservationImpossible {s t : TimedFleet.State} {label : TimedFleet.Event}
    (kind : ReplyLabel label) (observed : AdmissionControls.DispatchObservation s label t) : False := by
  cases kind <;> cases observed

private theorem replyTimedStep {s t : RuleRunner.State} {part event label}
    (move : RuleRunner.Step Original s part event t) (kind : ReplyLabel label)
    (seen : timedEvent event = some label) : TimedFleet.Step s.fleet part label t.fleet := by
  rcases replyRouting kind seen with rfl | rfl
  · cases move with
    | fleet => exact Audit.originalStep (by assumption)
    | admission =>
      cases ‹AdmissionControls.MoveWith _ _ _ _ _› <;>
        first | assumption | exact (replyObservationImpossible kind (by assumption)).elim |
          (expose_names; cases mutant)
    | parent =>
      rcases ParentCapacityControls.originalMoves ‹ParentCapacityControls.MoveWith _ _ _ _ _› with step | ⟨_, obs⟩
      · exact step
      · exact (replyObservationImpossible kind obs).elim
    | dropChildFailureDuty => cases (‹RuleRunner.ChildFailureDrop _ _ _ _ _›).fault
  · cases move with
    | gap =>
      cases ‹GapControls.Step _ _ _ _ _›
      assumption
    | gapDropChildFailureDuty => cases (‹RuleRunner.ChildFailureDrop _ _ _ _ _›).fault

private theorem selectedReplyTimed (r : Runner Original) (n : Nat) {label : TimedFleet.Event}
    (kind : ReplyLabel label) (seen : Seen r n label) :
    TimedFleet.Step (timed (r.state n)) (r.owner n) label (timed (r.state (n + 1))) := by
  change timedEvent (r.event n) = some label at seen
  have actual := r.nativeStepAt n (r.event n) rfl (by
    intro a wrong
    rw [wrong] at seen
    cases seen)
  have original : r.policy n = Original := by simp [Runner.policy]
  rw [original] at actual
  exact replyTimedStep actual kind seen

/-- A seen grant reply is the actual timed admission handler, including
when routed through the replay cursor. -/
theorem selectedGrantReplyTimed (r : Runner Original) (n id : Nat) (seen : Seen r n (grantAnswer id)) :
    TimedFleet.Step (timed (r.state n)) (r.owner n) (grantAnswer id) (timed (r.state (n + 1))) :=
  selectedReplyTimed r n (.grant id) seen

#print axioms selectedGrantReplyTimed

private theorem grantHandlerWrites {s t : Fleet.State} {p id}
    (move : Fleet.Step s p (.admission (.reply id)) t) : t.grantReplies id ≠ none := by
  cases move
  cases ‹Admission.Step _ _ _ _›
  simp [Fleet.State.applyAdmission, put]

private theorem workHandlerWrites {s t : Fleet.State} {p id}
    (move : Fleet.Step s p (.work (.answer id)) t) : t.workReplies id ≠ none := by
  cases move
  cases ‹WorkStep _ _ _ _› <;> simp [Fleet.State.applyWork, WorkState.refuse, put]

theorem selectedGrantReplyWrites (r : Runner Original) (n id : Nat) (seen : Seen r n (grantAnswer id)) :
    (fleet (r.state (n + 1))).grantReplies id ≠ none :=
  grantHandlerWrites (TimedFleet.projectsFleet (selectedReplyTimed r n (.grant id) seen))

theorem selectedWorkReplyWrites (r : Runner Original) (n id : Nat) (seen : Seen r n (workAnswer id)) :
    (fleet (r.state (n + 1))).workReplies id ≠ none :=
  workHandlerWrites (TimedFleet.projectsFleet (selectedReplyTimed r n (.work id) seen))

/-- Use actual recurring legality of an exact pending Dispatch handler. The
canonical row remains intact until the first reply, which is validated by the
real writing edge, not by fairness. -/
theorem fairPendingWorkReply (r : Runner Original) (dispatch : DispatchService r) (n id : Nat)
    (duty : DispatchDuty) (sent : (fleet (r.state n)).workRequests id = some duty)
    (pending : (fleet (r.state n)).workReplies id = none)
    (available : ∀ k ≥ n,
      (∀ m ≥ k, (fleet (r.state m)).workReplies id = none) →
      ∃ m ≥ k, ∃ e t, timedEvent e = some (workAnswer id) ∧
        RuleRunner.Step (r.policy m) (r.state m) .dispatch e t ∧
        RuleRunner.NativeUrgency.permits (r.policy m) (r.state m) e) :
    ∃ m ≥ n, Seen r m (workAnswer id) ∧ (fleet (r.state m)).workRequests id = some duty ∧
      (fleet (r.state m)).workReplies id = none ∧
      ∃ reply, (fleet (r.state (m + 1))).workReplies id = some reply ∧
        WorkReplyValid (world (r.state m)) (world (r.state (m + 1))) duty reply := by
  apply Classical.byContradiction
  intro noReply
  have saved (m : Nat) (later : n ≤ m) : (fleet (r.state m)).workRequests id = some duty :=
    (canonicalRequestsPersist r n).2 id duty sent m later
  have excludes (m : Nat) (later : n ≤ m) (openAt : (fleet (r.state m)).workReplies id = none) :
      (fleet (r.state (m + 1))).workReplies id = none := by
    apply Classical.byContradiction
    intro written
    have h := workReplyHasExactHandler r m id duty (saved m later) openAt written
    exact noReply ⟨m, later, h.1, saved m later, openAt, h.2⟩
  have openAlways (k : Nat) : (fleet (r.state (n + k))).workReplies id = none := by
    induction k with
    | zero => exact pending
    | succ k prior => exact excludes (n + k) (by omega) prior
  have still (m : Nat) (later : n ≤ m) : (fleet (r.state m)).workReplies id = none := by
    obtain ⟨k, rfl⟩ := Nat.exists_eq_add_of_le later
    exact openAlways k
  obtain ⟨m, later, _, chosen⟩ := dispatch.1 (workAnswer id) trivial n (fun k after =>
    available k after fun m past => still m (Nat.le_trans after past))
  exact selectedWorkReplyWrites r m id chosen (excludes m later (still m later))

theorem fairPendingGrantReply (r : Runner Original) (dispatch : DispatchService r) (n id : Nat)
    (res : Admission.Reservation) (sent : (fleet (r.state n)).grants id = some res)
    (pending : (fleet (r.state n)).grantReplies id = none)
    (available : ∀ k ≥ n,
      (∀ m ≥ k, (fleet (r.state m)).grantReplies id = none) →
      ∃ m ≥ k, ∃ e t, timedEvent e = some (grantAnswer id) ∧
        RuleRunner.Step (r.policy m) (r.state m) .dispatch e t ∧
        RuleRunner.NativeUrgency.permits (r.policy m) (r.state m) e) :
    ∃ m ≥ n, Seen r m (grantAnswer id) ∧ (fleet (r.state m)).grants id = some res ∧
      (fleet (r.state m)).grantReplies id = none ∧
      (fleet (r.state (m + 1))).grantReplies id = some ((fleet (r.state m)).admission.answer res).1 := by
  apply Classical.byContradiction
  intro noReply
  have saved (m : Nat) (later : n ≤ m) : (fleet (r.state m)).grants id = some res :=
    (canonicalRequestsPersist r n).1 id res sent m later
  have excludes (m : Nat) (later : n ≤ m) (openAt : (fleet (r.state m)).grantReplies id = none) :
      (fleet (r.state (m + 1))).grantReplies id = none := by
    apply Classical.byContradiction
    intro written
    have h := grantReplyHasExactHandler r m id res (saved m later) openAt written
    exact noReply ⟨m, later, h.1, saved m later, openAt, h.2⟩
  have openAlways (k : Nat) : (fleet (r.state (n + k))).grantReplies id = none := by
    induction k with
    | zero => exact pending
    | succ k prior => exact excludes (n + k) (by omega) prior
  have still (m : Nat) (later : n ≤ m) : (fleet (r.state m)).grantReplies id = none := by
    obtain ⟨k, rfl⟩ := Nat.exists_eq_add_of_le later
    exact openAlways k
  obtain ⟨m, later, _, chosen⟩ := dispatch.1 (grantAnswer id) trivial n (fun k after =>
    available k after fun m past => still m (Nat.le_trans after past))
  exact selectedGrantReplyWrites r m id chosen (excludes m later (still m later))

#print axioms selectedGrantReplyWrites
#print axioms selectedWorkReplyWrites
#print axioms fairPendingWorkReply
#print axioms fairPendingGrantReply

#print axioms grantReplyHasExactHandler
#print axioms workReplyHasExactHandler
#print axioms canonicalRequestsPersist

end Engine.V7.Contracts.Proofs.R9

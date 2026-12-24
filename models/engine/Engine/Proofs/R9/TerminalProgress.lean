import Engine.Proofs.R9.Terminal

namespace Engine.V7.Contracts.Proofs.R9

open Engine.V6 TimedFleet

private abbrev answer (id : Nat) : TimedFleet.Event := .base (.terminal (.answer id))

private def TerminalFrame (s t : Fleet.State) (id : Nat) (req : TerminalRequest) (answers : Prop) : Prop :=
  s.finalRequests id = some req → t.finalRequests id = some req ∧
    (t.finalReplies id = s.finalReplies id ∨ answers)

private theorem putFreshKeeps {rows : Table Nat TerminalRequest} {i j : Nat} {old next : TerminalRequest}
    (known : rows i = some old) (fresh : rows j = none) : put rows j (some next) i = some old := by
  by_cases same : i = j
  · subst j
    rw [fresh] at known
    contradiction
  · simpa [put, same] using known

private theorem replyFrame {rows : Table Nat TerminalReply} {i j : Nat} {next : TerminalReply} :
    put rows j (some next) i = rows i ∨ TerminalAction.answer j = .answer i := by
  by_cases same : i = j
  · exact Or.inr (congrArg TerminalAction.answer same.symm)
  · exact Or.inl (by simp [put, same])

private theorem terminalFrame {s t : TerminalState} {p a} (step : TerminalStep s p a t)
    (allowed : Fleet.allowTerminal a) (id : Nat) (req : TerminalRequest) (known : s.outbox id = some req) :
    t.outbox id = some req ∧ (t.replies id = s.replies id ∨ a = .answer id) := by
  cases step <;> first
  | contradiction
  | exact ⟨putFreshKeeps known (by assumption), Or.inl rfl⟩
  | exact ⟨known, replyFrame⟩

private theorem fleetFrame {s t : Fleet.State} {p a} (step : Fleet.Step s p a t) (id : Nat)
    (req : TerminalRequest) : TerminalFrame s t id req (a = .terminal (.answer id)) := by
  intro known
  cases step <;> try exact ⟨known, Or.inl rfl⟩
  have f := terminalFrame ‹TerminalStep _ _ _ _› ‹Fleet.allowTerminal _› id req known
  exact ⟨f.1, f.2.imp (fun h => h) (congrArg Fleet.Action.terminal)⟩

private theorem timedFrame {s t : TimedFleet.State} {p e} (step : TimedFleet.Step s p e t) (id : Nat)
    (req : TerminalRequest) : TerminalFrame s.fleet t.fleet id req (e = answer id) := by
  intro known
  have f := fleetFrame (TimedFleet.projectsFleet step) id req known
  refine ⟨f.1, f.2.imp (fun h => h) ?_⟩
  cases e <;> intro label <;> cases label <;> rfl

private theorem observedFrame {s t : TimedFleet.State} {e}
    (move : AdmissionControls.DispatchObservation s e t) (id : Nat) (req : TerminalRequest) :
    TerminalFrame s.fleet t.fleet id req (e = answer id) := by
  intro known
  cases move <;> exact ⟨known, Or.inl rfl⟩

private theorem admissionFrame {s t : TimedFleet.State} {p e}
    (move : AdmissionControls.MoveWith .original s p e t) (id : Nat) (req : TerminalRequest) :
    TerminalFrame s.fleet t.fleet id req (e = answer id) := by
  cases move <;> first
  | exact timedFrame (by assumption) id req
  | exact observedFrame (by assumption) id req
  | contradiction

private theorem gapFrame {s t : GapControls.State} {p e}
    (move : GapControls.Step .original s p e t) (id : Nat) (req : TerminalRequest) :
    TerminalFrame s.fleet.fleet t.fleet.fleet id req (e = .fleet (answer id)) := by
  intro known
  cases move with
  | native =>
    have f := timedFrame ‹TimedFleet.Step _ _ _ _› id req known
    exact ⟨f.1, f.2.imp (fun h => h) (congrArg GapControls.Event.fleet)⟩
  | retire =>
    have f := timedFrame ‹TimedFleet.Step _ _ _ _› id req known
    exact ⟨f.1, Or.inl (f.2.resolve_right (by intro h; cases h))⟩
  | _ => exact ⟨known, Or.inl rfl⟩

private theorem quietDrainFrame {s next : NativeDrain.State} {f t : TimedFleet.State} {p e i}
    (move : NativeDrain.Step s f p e next t) (cutover : e.cutoverIssue = some i)
    (id : Nat) (req : TerminalRequest) : TerminalFrame f.fleet t.fleet id req False := by
  intro known
  cases move <;> try exact ⟨known, Or.inl rfl⟩
  case fleet => contradiction
  case cancelWorkerReservation =>
    unfold NativeDrain.writeWorkerRedecision
    split <;> exact ⟨known, Or.inl rfl⟩

private theorem quietFinalizationFrame {allow} {s next : NativeFinalization.State} {f t : TimedFleet.State} {p e}
    (move : NativeFinalization.StepWith allow s f p e next t) (id : Nat) (req : TerminalRequest) :
    TerminalFrame f.fleet t.fleet id req False := by
  intro known
  cases move <;> try exact ⟨known, Or.inl rfl⟩
  case observeOpen =>
    unfold NativeFinalization.observeOpenFleet
    split <;> exact ⟨known, Or.inl rfl⟩
  case record =>
    unfold NativeFinalization.recordFleet
    split <;> exact ⟨known, Or.inl rfl⟩

private theorem quietTrainIntakeFrame {s next : NativeFinalization.State} {f t : TimedFleet.State} {p e}
    (move : NativeFinalization.Intake s f p e next t) (id : Nat) (req : TerminalRequest) :
    TerminalFrame f.fleet t.fleet id req False := by
  cases move <;> first
  | exact quietFinalizationFrame (by assumption) id req
  | exact fun known => ⟨known, Or.inl rfl⟩

private theorem quietDutyFrame {s next : NativeDuties.State} {z z' : NativeFinalization.State}
    {f t : TimedFleet.State} {p e} (move : NativeDuties.Step s f z p e next t z')
    (id : Nat) (req : TerminalRequest) : TerminalFrame f.fleet t.fleet id req False := by
  intro known
  cases move with
  | delivery =>
    rename_i duty _ _ _ _ _ _
    cases duty <;> exact ⟨known, Or.inl rfl⟩
  | finalized =>
    expose_names
    have frame := quietFinalizationFrame recorded id req known
    exact frame
  | _ => exact ⟨known, Or.inl rfl⟩

private theorem quietDutyIntakeFrame {drop} {s next : NativeDuties.State} {z z' : NativeFinalization.State}
    {f t : TimedFleet.State} {p duty attempt} (move : NativeDuties.DutyIntake drop s f z p duty attempt next t z')
    (id : Nat) (req : TerminalRequest) : TerminalFrame f.fleet t.fleet id req False := by
  cases move <;> first
  | exact quietDutyFrame (by assumption) id req
  | exact fun known => ⟨known, Or.inl rfl⟩

private theorem quietWorkerClockFrame {limits spent sourceFor workers next f t p e}
    (move : NativeWorker.Step limits spent sourceFor workers f p e next t) (id : Nat) (req : TerminalRequest) :
    TerminalFrame f.fleet t.fleet id req False := by
  intro known
  cases move <;> exact ⟨known, Or.inl rfl⟩

theorem afterWorkerClockTerminalRows (rules : Rules) (s : TimedFleet.State) (event : NativeWorker.Event) :
    (rules.afterWorkerClock s event).fleet.finalRequests = s.fleet.finalRequests ∧
      (rules.afterWorkerClock s event).fleet.finalReplies = s.fleet.finalReplies := by
  cases event <;> try exact ⟨rfl, rfl⟩
  by_cases heartbeat : rules.fleet = .restartsWorkerProgressOnHeartbeat
  · rw [RuleRunner.Rules.afterWorkerClock, ite_eq_left heartbeat]
    exact ⟨rfl, rfl⟩
  · rw [RuleRunner.Rules.afterWorkerClock, ite_eq_right heartbeat]
    exact ⟨rfl, rfl⟩

private theorem quietWorkerDueFrame {workers sources next f t p e}
    (move : WorkerDueSource.Step workers sources f p e next t) (id : Nat) (req : TerminalRequest) :
    TerminalFrame f.fleet t.fleet id req False := by
  intro known
  cases move <;> exact ⟨known, Or.inl rfl⟩

private theorem frameImp {s t id req} {a b : Prop} (f : TerminalFrame s t id req a) (imp : a → b) :
    TerminalFrame s t id req b := fun known => ⟨(f known).1, (f known).2.imp (fun h => h) imp⟩

private theorem stepFrame {s t : RuleRunner.State} {p e} (move : RuleRunner.Step Original s p e t)
    (id : Nat) (req : TerminalRequest) : TerminalFrame s.fleet.fleet t.fleet.fleet id req
      (timedEvent e = some (answer id)) := by
  cases move <;> try exact fun known => ⟨known, Or.inl rfl⟩
  case fleet =>
    expose_names
    exact frameImp (timedFrame (Audit.originalStep move) id req) (fun eq => by cases eq; rfl)
  case admission =>
    expose_names
    exact frameImp (admissionFrame move id req) (fun eq => by cases eq; rfl)
  case parent =>
    expose_names
    rcases ParentCapacityControls.originalMoves move with step | ⟨_, observed⟩
    · exact frameImp (timedFrame step id req) (fun eq => by cases eq; rfl)
    · exact frameImp (observedFrame observed id req) (fun eq => by cases eq; rfl)
  case gap =>
    expose_names
    exact frameImp (gapFrame move id req) (fun eq => by cases eq; rfl)
  case workerClock =>
    expose_names
    have rows := afterWorkerClockTerminalRows Original next event
    intro known
    obtain ⟨saved, result⟩ := quietWorkerClockFrame move id req known
    exact ⟨(congrFun rows.1 id).trans saved, Or.inl ((congrFun rows.2 id).trans (result.resolve_right False.elim))⟩
  case eligibility =>
    expose_names
    rcases applied with ⟨_, rfl⟩ | ⟨_, rfl⟩
    · exact frameImp (timedFrame (Audit.originalStep publish) id req) (congrArg some)
    · exact fun known => ⟨known, Or.inl rfl⟩
  case workerDueSource => exact frameImp (quietWorkerDueFrame (by assumption) id req) False.elim
  case drain => exact frameImp (quietDrainFrame (by assumption) (by assumption) id req) False.elim
  case dutyInput => exact frameImp (quietDutyIntakeFrame (by assumption) id req) False.elim
  case trainInput => exact frameImp (quietTrainIntakeFrame (by assumption) id req) False.elim
  case duties => exact frameImp (quietDutyFrame (by assumption) id req) False.elim
  case finalization => exact frameImp (quietFinalizationFrame (by assumption) id req) False.elim
  case creditWrongDelivery =>
    expose_names
    simp [RuleRunner.Rules.creditsWrongDelivery] at fault

private theorem composedTerminalFrame (r : Runner Original) (n id : Nat) (req : TerminalRequest) :
    TerminalFrame (fleet (r.state n)) (fleet (r.state (n + 1))) id req (Seen r n (answer id)) := by
  have valid := r.valid n
  cases tag : r.senderEvent n with
  | none =>
    rw [tag] at valid
    have policy : r.policy n = Original := by simp [Runner.policy]
    have step := valid.1
    change RuleRunner.Step (r.policy n) _ _ _ _ at step
    rw [policy] at step
    exact stepFrame step id req
  | some action =>
    have same := ((r.senderMoveAt n action).mp tag).2.1
    rw [same]
    exact fun known => ⟨known, Or.inl rfl⟩

/-- Only the matching handler can change a submitted request's reply. -/
theorem terminalPendingPersistsUnlessAnswered (r : Runner Original) (n id : Nat) (req : TerminalRequest)
    (known : (fleet (r.state n)).finalRequests id = some req)
    (pending : (fleet (r.state n)).finalReplies id = none)
    (other : ¬ Seen r n (answer id)) :
    (fleet (r.state (n + 1))).finalRequests id = some req ∧ (fleet (r.state (n + 1))).finalReplies id = none := by
  obtain ⟨saved, frame⟩ := composedTerminalFrame r n id req known
  exact ⟨saved, (frame.resolve_right other).trans pending⟩

private theorem terminalHandlerNeedsPending {s t : TerminalState} {p id}
    (move : TerminalStep s p (.answer id) t) : s.replies id = none := by
  cases move <;> assumption

private theorem selectedAnswerNeedsPending (r : Runner Original) (n id : Nat)
    (selected : Seen r n (answer id)) : (fleet (r.state n)).finalReplies id = none := by
  change timedEvent (r.event n) = some (answer id) at selected
  have core := r.nativeStepAt n (r.event n) rfl (by
    intro a impossible
    rw [impossible] at selected
    cases selected)
  have policy : r.policy n = Original := by simp [Runner.policy]
  rw [policy] at core
  obtain ⟨_, move, _⟩ := dispatchTerminalStep core selected
  exact terminalHandlerNeedsPending move

theorem terminalRequestPersists (r : Runner Original) (n id : Nat) (req : TerminalRequest)
    (sent : (fleet (r.state n)).finalRequests id = some req) :
    ∀ m ≥ n, (fleet (r.state m)).finalRequests id = some req := by
  have frame (k : Nat) : (fleet (r.state (n + k))).finalRequests id = some req := by
    induction k with
    | zero => exact sent
    | succ k prior => exact (composedTerminalFrame r (n + k) id req prior).1
  intro m later
  obtain ⟨k, rfl⟩ := Nat.exists_eq_add_of_le later
  exact frame k

theorem terminalReplyPersists (r : Runner Original) (n id : Nat) (req : TerminalRequest)
    (reply : TerminalReply) (sent : (fleet (r.state n)).finalRequests id = some req)
    (saved : (fleet (r.state n)).finalReplies id = some reply) :
    ∀ m ≥ n, (fleet (r.state m)).finalReplies id = some reply := by
  have frame (k : Nat) : (fleet (r.state (n + k))).finalReplies id = some reply := by
    induction k with
    | zero => exact saved
    | succ k prior =>
      have known := terminalRequestPersists r n id req sent (n + k) (by omega)
      obtain ⟨_, changeOnly⟩ := composedTerminalFrame r (n + k) id req known
      refine (changeOnly.resolve_right (fun handled => ?_)).trans prior
      have pending := selectedAnswerNeedsPending r (n + k) id handled
      rw [prior] at pending
      cases pending
  intro m later
  obtain ⟨k, rfl⟩ := Nat.exists_eq_add_of_le later
  exact frame k

theorem pendingTerminalWasPending (r : Runner Original) (start finish id : Nat) (req : TerminalRequest)
    (sent : (fleet (r.state start)).finalRequests id = some req)
    (waiting : (fleet (r.state finish)).finalReplies id = none) :
    ∀ m, start ≤ m → m ≤ finish → (fleet (r.state m)).finalReplies id = none := by
  intro m issued earlier
  cases previous : (fleet (r.state m)).finalReplies id with
  | none => rfl
  | some reply =>
    have known := terminalRequestPersists r start id req sent m issued
    have preserved := terminalReplyPersists r m id req reply known previous finish earlier
    rw [waiting] at preserved
    cases preserved

#print axioms terminalRequestPersists
#print axioms terminalReplyPersists
#print axioms pendingTerminalWasPending

/-- The real recorded terminal commit requires the exact ready payload. -/
theorem terminalSafety : ∀ r : Runner Original, TerminalSafety r := by
  intro r n id req sent pending committed
  obtain ⟨_, frame⟩ := composedTerminalFrame r n id req sent
  have taken : Seen r n (answer id) := frame.resolve_left (fun same => by rw [committed, pending] at same; cases same)
  obtain ⟨accept, refuse⟩ := terminalAnswer r n id req taken sent
  by_cases ready : req.ready (world (r.state n))
  · exact ⟨ready, (accept ready).2⟩
  · have refused := (refuse ready).1
    rw [committed] at refused
    cases refused

/-- The queue may interleave other requests. Until this exact handler runs, its
payload and unanswered status remain durable, and any scheduled answer is
therefore correlated to the very same request. -/
theorem fairSameTerminalRequest (r : Runner Original) (dispatch : DispatchService r)
    (n id : Nat) (req : TerminalRequest) (sent : (fleet (r.state n)).finalRequests id = some req)
    (pending : (fleet (r.state n)).finalReplies id = none)
    (available : ∀ k ≥ n,
      (∀ j ≥ k, (fleet (r.state j)).finalRequests id = some req ∧ (fleet (r.state j)).finalReplies id = none) →
      ∃ m ≥ k, ∃ e after, timedEvent e = some (answer id) ∧
        RuleRunner.Step (r.policy m) (r.state m) .dispatch e after ∧
        RuleRunner.NativeUrgency.permits (r.policy m) (r.state m) e) :
    ∃ m ≥ n, Seen r m (answer id) ∧
      (fleet (r.state m)).finalRequests id = some req ∧ (fleet (r.state m)).finalReplies id = none ∧
      ((req.ready (world (r.state m)) → (fleet (r.state (m + 1))).finalReplies id = some .committed ∧
         TerminalEffect req (world (r.state (m + 1)))) ∧
       (¬ req.ready (world (r.state m)) → (fleet (r.state (m + 1))).finalReplies id = some .refused ∧
         (fleet (r.state (m + 1))).refusalActs id = some req.key.issue ∧
         ((timed (r.state (m + 1))).current req.key →
          ∃ duty, (timed (r.state (m + 1))).refusalDuties (.terminal id) = some duty ∧ duty.key = req.key))) := by
  apply Classical.byContradiction
  intro missing
  have held (k : Nat) : (fleet (r.state (n + k))).finalRequests id = some req ∧
      (fleet (r.state (n + k))).finalReplies id = none := by
    induction k with
    | zero => exact ⟨sent, pending⟩
    | succ k before =>
      exact terminalPendingPersistsUnlessAnswered r (n + k) id req before.1 before.2 (fun taken =>
        missing ⟨n + k, by omega, taken, before.1, before.2, terminalAnswer r (n + k) id req taken before.1⟩)
  have stays (m : Nat) (later : n ≤ m) :
      (fleet (r.state m)).finalRequests id = some req ∧ (fleet (r.state m)).finalReplies id = none := by
    obtain ⟨k, rfl⟩ := Nat.exists_eq_add_of_le later
    exact held k
  obtain ⟨m, later, _, selected⟩ := dispatch.1 (answer id) trivial n (fun k after =>
    available k after fun j atLeast => stays j (Nat.le_trans after atLeast))
  exact missing ⟨m, later, selected, (stays m later).1, (stays m later).2,
    terminalAnswer r m id req selected (stays m later).1⟩

#print axioms fairSameTerminalRequest
#print axioms terminalPendingPersistsUnlessAnswered
#print axioms terminalSafety

end Engine.V7.Contracts.Proofs.R9

import Engine.Proofs.R9.TerminalProgress

namespace Engine.V7.Contracts.Proofs.R9

open Engine.V6 TimedFleet

private abbrev submitEvent (id : Nat) : TimedFleet.Event := .base (.terminal (.submit id))

private def OriginFrame (s t : Fleet.State) (id : Nat) (submits : Prop) : Prop :=
  t.finalRequests id = s.finalRequests id ∨ submits

private theorem OriginFrame.imp {s t id a b} (frame : OriginFrame s t id a) (h : a → b) :
    OriginFrame s t id b := Or.imp (fun h => h) h frame

private theorem terminalOutboxFrame {s t : TerminalState} {p a}
    (step : TerminalStep s p a t) (id : Nat) : t.outbox id = s.outbox id ∨ a = .submit id := by
  cases step <;> try exact Or.inl rfl
  case submit j req unused auth =>
    by_cases same : id = j
    · exact Or.inr (congrArg TerminalAction.submit same.symm)
    · exact Or.inl (by simp [put, same])

private theorem fleetOriginFrame {s t : Fleet.State} {p a} (step : Fleet.Step s p a t) (id : Nat) :
    OriginFrame s t id (a = .terminal (.submit id)) := by
  cases step <;> try exact Or.inl rfl
  case terminal =>
    expose_names
    exact (terminalOutboxFrame move id).imp (fun h => h) (congrArg Fleet.Action.terminal)

private theorem timedOriginFrame {s t : TimedFleet.State} {p e} (step : TimedFleet.Step s p e t) (id : Nat) :
    OriginFrame s.fleet t.fleet id (e = submitEvent id) := by
  refine (fleetOriginFrame (TimedFleet.projectsFleet step) id).imp ?_
  cases e <;> intro label <;> cases label <;> rfl

private theorem observedOriginFrame {s t : TimedFleet.State} {e}
    (move : AdmissionControls.DispatchObservation s e t) (id : Nat) :
    OriginFrame s.fleet t.fleet id (e = submitEvent id) := by
  cases move <;> exact Or.inl rfl

private theorem admissionOriginFrame {s t : TimedFleet.State} {p e}
    (move : AdmissionControls.MoveWith .original s p e t) (id : Nat) :
    OriginFrame s.fleet t.fleet id (e = submitEvent id) := by
  cases move <;> first
  | exact timedOriginFrame (by assumption) id
  | exact observedOriginFrame (by assumption) id
  | contradiction

private theorem gapOriginFrame {s t : GapControls.State} {p e}
    (move : GapControls.Step .original s p e t) (id : Nat) :
    OriginFrame s.fleet.fleet t.fleet.fleet id (e = .fleet (submitEvent id)) := by
  cases move with
  | native => exact (timedOriginFrame ‹TimedFleet.Step _ _ _ _› id).imp (congrArg GapControls.Event.fleet)
  | retire => exact (timedOriginFrame ‹TimedFleet.Step _ _ _ _› id).imp (by intro nope; cases nope)
  | _ => exact Or.inl rfl

private theorem nativeOriginFrame {s next : NativeDrain.State} {f t : TimedFleet.State} {p e i}
    (move : NativeDrain.Step s f p e next t) (owner : e.cutoverIssue = some i) (id : Nat) :
    OriginFrame f.fleet t.fleet id False := by
  cases move <;> first | exact Or.inl rfl | contradiction | skip
  case cancelWorkerReservation =>
    unfold NativeDrain.writeWorkerRedecision
    split <;> exact Or.inl rfl

private theorem finalizationOriginFrame {allow} {s next : NativeFinalization.State} {f t p e}
    (move : NativeFinalization.StepWith allow s f p e next t) (id : Nat) : OriginFrame f.fleet t.fleet id False := by
  cases move <;> try exact Or.inl rfl
  case observeOpen =>
    unfold NativeFinalization.observeOpenFleet
    split <;> exact Or.inl rfl
  case record =>
    unfold NativeFinalization.recordFleet
    split <;> exact Or.inl rfl

private theorem trainOriginFrame {s next : NativeFinalization.State} {f t : TimedFleet.State} {p e}
    (move : NativeFinalization.Intake s f p e next t) (id : Nat) : OriginFrame f.fleet t.fleet id False := by
  cases move <;> first
  | exact Or.inl rfl
  | expose_names; exact finalizationOriginFrame move id

private theorem nativeDutyOriginFrame {s next : NativeDuties.State} {z z' : NativeFinalization.State}
    {f t : TimedFleet.State} {p e} (move : NativeDuties.Step s f z p e next t z') (id : Nat) :
    OriginFrame f.fleet t.fleet id False := by
  cases move <;> try exact Or.inl rfl
  case delivery =>
    expose_names
    cases duty <;> exact Or.inl rfl
  case finalized =>
    expose_names
    exact finalizationOriginFrame recorded id

private theorem dutyIntakeOriginFrame {drop} {s next : NativeDuties.State} {z z' : NativeFinalization.State}
    {f t : TimedFleet.State} {p duty attempt} (move : NativeDuties.DutyIntake drop s f z p duty attempt next t z')
    (id : Nat) : OriginFrame f.fleet t.fleet id False := by
  cases move <;> first
  | exact Or.inl rfl
  | expose_names; exact nativeDutyOriginFrame move id

private theorem workerOriginFrame {limits spent sourceFor workers next f t p e}
    (move : NativeWorker.Step limits spent sourceFor workers f p e next t) (id : Nat) :
    OriginFrame f.fleet t.fleet id False := by cases move <;> exact Or.inl rfl

private theorem workerSourceOriginFrame {workers sources next f t p e}
    (move : WorkerDueSource.Step workers sources f p e next t) (id : Nat) : OriginFrame f.fleet t.fleet id False := by
  cases move <;> exact Or.inl rfl

private theorem stepOriginFrame {s t : RuleRunner.State} {p e} (move : RuleRunner.Step Original s p e t)
    (id : Nat) : OriginFrame s.fleet.fleet t.fleet.fleet id (timedEvent e = some (submitEvent id)) := by
  cases move <;> try exact Or.inl rfl
  case fleet =>
    expose_names
    exact (timedOriginFrame (Audit.originalStep move) id).imp (fun h => by cases h; rfl)
  case admission =>
    expose_names
    exact (admissionOriginFrame move id).imp (fun h => by cases h; rfl)
  case parent =>
    expose_names
    rcases ParentCapacityControls.originalMoves move with step | ⟨_, observed⟩
    · exact (timedOriginFrame step id).imp (fun h => by cases h; rfl)
    · exact (observedOriginFrame observed id).imp (fun h => by cases h; rfl)
  case gap =>
    expose_names
    exact (gapOriginFrame move id).imp (fun h => by cases h; rfl)
  case workerClock =>
    expose_names
    have rows := afterWorkerClockTerminalRows Original next event
    exact Or.inl ((congrFun rows.1 id).trans ((workerOriginFrame move id).resolve_right False.elim))
  case eligibility =>
    expose_names
    rcases applied with ⟨_, rfl⟩ | ⟨_, rfl⟩
    · exact (timedOriginFrame (Audit.originalStep publish) id).imp (congrArg some)
    · exact Or.inl rfl
  case workerDueSource => exact (workerSourceOriginFrame (by assumption) id).imp False.elim
  case drain => exact (nativeOriginFrame (by assumption) (by assumption) id).imp False.elim
  case dutyInput => exact (dutyIntakeOriginFrame (by assumption) id).imp False.elim
  case trainInput => exact (trainOriginFrame (by assumption) id).imp False.elim
  case duties => exact (nativeDutyOriginFrame (by assumption) id).imp False.elim
  case finalization => exact (finalizationOriginFrame (by assumption) id).imp False.elim
  case creditWrongDelivery =>
    expose_names
    simp [RuleRunner.Rules.creditsWrongDelivery] at fault

private theorem composedOriginFrame (r : Runner Original) (n id : Nat) :
    OriginFrame (fleet (r.state n)) (fleet (r.state (n + 1))) id (Seen r n (submitEvent id)) := by
  have valid := r.valid n
  cases tag : r.senderEvent n with
  | none =>
    rw [tag] at valid
    have policy : r.policy n = Original := by simp [Runner.policy]
    have step := valid.1
    change RuleRunner.Step (r.policy n) _ _ _ _ at step
    rw [policy] at step
    exact stepOriginFrame step id
  | some action =>
    have same := ((r.senderMoveAt n action).mp tag).2.1
    rw [same]
    exact Or.inl rfl

/-- A request found in the composed runner's canonical outbox must come from a
real submission of that exact payload. Empty boot cannot seed a request. -/
theorem terminalRequestHasActualOrigin (r : Runner Original) (boot : Boots r) (n id : Nat)
    (req : TerminalRequest) (found : (fleet (r.state n)).finalRequests id = some req) :
    ∃ author < n, Seen r author (submitEvent id) ∧
      (fleet (r.state (author + 1))).finalRequests id = some req := by
  induction n with
  | zero =>
    obtain ⟨_, _, _, initial⟩ := boot.1
    change (r.state 0).fleet.fleet.finalRequests id = some req at found
    rw [initial] at found
    cases found
  | succ n prior =>
    rcases composedOriginFrame r n id with frame | submitted
    · have earlier := frame.symm.trans found
      obtain ⟨m, before, selected, written⟩ := prior earlier
      exact ⟨m, Nat.lt_trans before (Nat.lt_succ_self n), selected, written⟩
    · exact ⟨n, Nat.lt_succ_self n, submitted, found⟩

#print axioms terminalRequestHasActualOrigin

end Engine.V7.Contracts.Proofs.R9

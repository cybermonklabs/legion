import Engine.Contracts

namespace Engine.V7.Contracts.Proofs.R9A

open Engine.V6 TimedFleet

private def TicketFrame (s t : TimedFleet.State) (label : Option TimedFleet.Event) : Prop :=
  ∀ id, t.starts id = s.starts id ∨
    ∃ ticket, s.starts id = none ∧ t.starts id = some ticket ∧
      t.fleet.engine.world.daemon.attempts id = some ⟨ticket.key, ticket.role, .pending⟩ ∧
      (label = some (.start ticket.key id) ∨ label = some (.worker ticket.key id))

private theorem sameTable {s t : TimedFleet.State} {label} (same : t.starts = s.starts) : TicketFrame s t label :=
  fun id => Or.inl (congrFun same id)

private theorem opensArchitect {s t : Fleet.State} {k id}
    (launch : Fleet.Step s .daemon (.engine (.retryArchitect k id)) t) :
    t.engine.world.daemon.attempts id = some ⟨k, .architect, .pending⟩ := by
  cases launch
  cases ‹Engine.V7.Step _ _ (.retryArchitect k id) _›
  simp [put]

private theorem opensWorker {s t : Fleet.State} {k id}
    (launch : Fleet.Step s .daemon (.engine (.workerIntent k id)) t) :
    t.engine.world.daemon.attempts id = some ⟨k, .worker, .pending⟩ := by
  cases launch
  cases ‹Engine.V7.Step _ _ (.workerIntent k id) _›
  simp [put]

private theorem timedFrame {s t : TimedFleet.State} {p e} (move : TimedFleet.Step s p e t) :
    TicketFrame s t (some e) := by
  cases move <;> try exact sameTable rfl
  case base => exact sameTable (afterBaseClockAndStarts _ _ _).2
  case start =>
    expose_names
    intro j
    by_cases equal : j = id
    · subst j
      exact Or.inr ⟨⟨key, .architect, s.now + s.startLimit⟩, fresh, by simp [put], opensArchitect move, Or.inl rfl⟩
    · exact Or.inl (by simp [put, equal])
  case worker =>
    expose_names
    intro j
    by_cases equal : j = id
    · subst j
      exact Or.inr ⟨⟨key, .worker, s.now + s.startLimit⟩, fresh, by simp [put], opensWorker move, Or.inr rfl⟩
    · exact Or.inl (by simp [put, equal])

private theorem finalizationFrame {flag s t f next p event}
    (step : NativeFinalization.StepWith flag s f p event t next) : next.starts = f.starts := by
  cases step <;> try rfl
  · unfold NativeFinalization.observeOpenFleet
    split <;> rfl
  · unfold NativeFinalization.recordFleet
    split <;> rfl

private theorem observedFrame {s t : TimedFleet.State} {e} (o : AdmissionControls.DispatchObservation s e t) :
    TicketFrame s t (some e) := by
  cases o <;> exact sameTable rfl

private theorem nativeFrame {s t : RuleRunner.State} {p e} (move : RuleRunner.Step Original s p e t) :
    TicketFrame s.fleet t.fleet (timedEvent e) := by
  cases move <;> try exact sameTable rfl
  case fleet => exact timedFrame (Audit.originalStep (by assumption))
  case admission =>
    cases ‹AdmissionControls.MoveWith _ _ _ _ _› <;> first
    | exact timedFrame (by assumption)
    | exact observedFrame (by assumption)
    | contradiction
  case gap =>
    cases ‹GapControls.Step _ _ _ _ _› <;> first
    | exact sameTable rfl
    | exact timedFrame (by assumption)
    | contradiction
    | skip
    case retire =>
      intro id
      rcases timedFrame (‹TimedFleet.Step _ _ (.base (.engine (.engine (.attemptEnded _)))) _›) id with same | new
      · exact Or.inl same
      · obtain ⟨_, _, _, _, impossible | impossible⟩ := new <;> cases impossible
  case parent =>
    rcases ParentCapacityControls.originalMoves ‹ParentCapacityControls.MoveWith _ _ _ _ _› with m | ⟨_, o⟩
    · exact timedFrame m
    · exact observedFrame o
  case workerClock =>
    cases ‹NativeWorker.Step _ _ _ _ _ _ _ _ _› <;> simp only [RuleRunner.Rules.afterWorkerClock] <;> exact sameTable rfl
  case workerDueSource =>
    cases ‹WorkerDueSource.Step _ _ _ _ _ _ _› <;> exact sameTable rfl
  case drain =>
    cases ‹NativeDrain.Step _ _ _ _ _ _› <;> first
    | exact sameTable rfl
    | contradiction
    | (expose_names; cases successor <;> exact sameTable rfl)
  case dutyInput =>
    cases ‹NativeDuties.DutyIntake _ _ _ _ _ _ _ _ _ _› <;> try exact sameTable rfl
    cases ‹NativeDuties.Step _ _ _ _ _ _ _ _›
    apply sameTable
    cases ‹NativeDuties.Duty› <;> rfl
  case trainInput =>
    rcases (‹NativeFinalization.Intake _ _ _ _ _ _›).effectOrUnchanged with accepted | ⟨_, rfl⟩
    · exact sameTable (finalizationFrame accepted)
    · exact sameTable rfl
  case duties =>
    cases ‹NativeDuties.Step _ _ _ _ _ _ _ _› <;> try exact sameTable rfl
    case delivery => contradiction
    case finalized =>
      have frame := finalizationFrame (‹NativeFinalization.Step _ _ _ _ _ _›)
      exact sameTable frame
  case finalization => exact sameTable (finalizationFrame (by assumption))
  case eligibility =>
    rcases ‹(_ ∧ _) ∨ (_ ∧ _)› with ⟨_, rfl⟩ | ⟨_, rfl⟩
    · exact timedFrame (Audit.originalStep (by assumption))
    · exact sameTable rfl
  case creditWrongDelivery => simp [RuleRunner.Rules.creditsWrongDelivery] at *

private theorem ticketFrameAt (r : Runner Original) (n : Nat) :
    TicketFrame (timed (r.state n)) (timed (r.state (n + 1))) (timedEvent (r.event n)) := by
  have step := r.valid n
  cases tag : r.senderEvent n with
  | none =>
    rw [tag] at step
    have original : r.policy n = Original := by simp [Runner.policy]
    have move : RuleRunner.Step (r.policy n) (r.state n) (r.owner n) (r.event n) (r.state (n + 1)) := step.1
    rw [original] at move
    exact nativeFrame move
  | some action =>
    have same := ((r.senderMoveAt n action).mp tag).2.1
    exact sameTable (congrArg (fun s : RuleRunner.State => s.fleet.starts) same)

/-- A recorded start ticket never changes, even when its attempt ends. -/
theorem startTicketPersists (r : Runner Original) (n id : Nat) (ticket : StartClock)
    (known : (timed (r.state n)).starts id = some ticket) :
    ∀ m ≥ n, (timed (r.state m)).starts id = some ticket := by
  have persist (offset : Nat) : (timed (r.state (n + offset))).starts id = some ticket := by
    induction offset with
    | zero => exact known
    | succ offset ih =>
      rcases ticketFrameAt r (n + offset) id with same | ⟨_, absent, _⟩
      · exact same.trans ih
      · cases absent.symm.trans ih
  intro m later
  obtain ⟨offset, rfl⟩ := Nat.exists_eq_add_of_le later
  exact persist offset

/-- From empty boot, every stored ticket came from an actual pending-attempt write. -/
theorem startTicketOrigin (r : Runner Original) (boot : Boots r) (n id : Nat) (ticket : StartClock)
    (known : (timed (r.state n)).starts id = some ticket) :
    ∃ before < n, StartWritten r before id ticket := by
  induction n with
  | zero =>
    obtain ⟨⟨capacity, limit, cap, empty⟩, _⟩ := boot
    change (r.state 0).fleet.starts id = some ticket at known
    rw [empty] at known
    cases known
  | succ n earlier =>
    rcases ticketFrameAt r n id with same | ⟨newTicket, absent, found, pending, _⟩
    · obtain ⟨before, older, write⟩ := earlier (same.symm.trans known)
      exact ⟨before, Nat.lt_succ_of_lt older, write⟩
    · have exactTicket := Option.some.inj (found.symm.trans known)
      subst newTicket
      exact ⟨n, Nat.lt_succ_self _, absent, known, pending⟩

/-- One attempt ID has only one start-write edge, including after retirement. -/
theorem startWrittenUnique (r : Runner Original) (n m id : Nat) (a b : StartClock)
    (left : StartWritten r n id a) (right : StartWritten r m id b) : n = m ∧ a = b := by
  have ordered (i j : Nat) (x y : StartClock) (first : StartWritten r i id x)
      (second : StartWritten r j id y) (before : i < j) : False := by
    have prev := startTicketPersists r (i + 1) id x first.2.1 j (Nat.succ_le_of_lt before)
    cases second.1.symm.trans prev
  have same : n = m := Nat.le_antisymm
    (Nat.le_of_not_gt (ordered m n b a right left))
    (Nat.le_of_not_gt (ordered n m a b left right))
  subst m
  exact ⟨rfl, Option.some.inj (left.2.1.symm.trans right.2.1)⟩

/-- Only an exact architect or worker start edge may write a new ticket. -/
theorem startWrittenHasLabel (r : Runner Original) (n id : Nat) (ticket : StartClock)
    (written : StartWritten r n id ticket) :
    Seen r n (.start ticket.key id) ∨ Seen r n (.worker ticket.key id) := by
  rcases ticketFrameAt r n id with same | ⟨actual, _, found, _, label⟩
  · have impossible : none = some ticket := written.1.symm.trans (same.symm.trans written.2.1)
    cases impossible
  · have eq := Option.some.inj (found.symm.trans written.2.1)
    subst actual
    exact label

private def writtenId : Option TimedFleet.Event → Nat
  | some (.start _ id) | some (.worker _ id) => id
  | _ => 0

/-- At a finite sample there are always unused start IDs. Each edge adds
at most the ID it actually names and boot starts with an empty table. -/
theorem startTicketsBounded (r : Runner Original) (boot : Boots r) (n : Nat) :
    ∃ cutoff, ∀ id ≥ cutoff, (timed (r.state n)).starts id = none := by
  induction n with
  | zero =>
    obtain ⟨⟨_, _, _, empty⟩, _⟩ := boot
    refine ⟨0, fun id _ => ?_⟩
    change (r.state 0).fleet.starts id = none
    rw [empty]
  | succ n earlier =>
    obtain ⟨cutoff, beyond⟩ := earlier
    let emitted := writtenId (timedEvent (r.event n))
    refine ⟨max cutoff (emitted + 1), fun id after => ?_⟩
    rcases ticketFrameAt r n id with same | ⟨ticket, _, _, _, label⟩
    · exact same.trans (beyond id (Nat.le_trans (Nat.le_max_left _ _) after))
    · have eq : emitted = id := by
        rcases label with launch | launch <;> simp [emitted, writtenId, launch]
      have larger := Nat.le_trans (Nat.le_max_right cutoff (emitted + 1)) after
      omega

#print axioms startTicketsBounded
#print axioms startTicketPersists
#print axioms startTicketOrigin
#print axioms startWrittenUnique
#print axioms startWrittenHasLabel

end Engine.V7.Contracts.Proofs.R9A

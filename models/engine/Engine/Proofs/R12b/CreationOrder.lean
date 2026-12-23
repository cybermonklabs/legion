import Engine.Proofs.R12b.IssueRows

namespace Engine.V7.Proofs.R12b

open Engine.V6 Contracts TimedFleet

private def worldBirth : Engine.V6.Event → Option IssueId
  | .create i => some i
  | _ => none

private def coreBirth : V7.Action → Option IssueId
  | .engine e => worldBirth e
  | _ => none

private def fleetBirth : Fleet.Action → Option IssueId
  | .engine e => coreBirth e
  | _ => none

private def timedBirth : TimedFleet.Event → Option IssueId
  | .base e => fleetBirth e
  | _ => none

private def BirthFrame (s t : Dispatch) (birth : Option IssueId) : Prop :=
  ∀ i,
    (birth = some i → s.issues i = none ∧ (∃ row, t.issues i = some row) ∧ t.creationOrdinals i = some s.nextCreationOrdinal) ∧
    (birth ≠ some i → t.creationOrdinals i = s.creationOrdinals i ∧ (s.issues i = none → t.issues i = none))

private theorem stableBirth {s t : Dispatch} (ordinals : t.creationOrdinals = s.creationOrdinals)
    (noNew : ∀ i, s.issues i = none → t.issues i = none) : BirthFrame s t none := by
  intro i
  exact ⟨(fun impossible => by cases impossible), fun _ => ⟨congrFun ordinals i, noNew i⟩⟩

private theorem stableRows {s t : Dispatch} (ordinals : t.creationOrdinals = s.creationOrdinals)
    (issues : t.issues = s.issues) : BirthFrame s t none :=
  stableBirth ordinals (fun i missing => (congrFun issues i).trans missing)

private theorem existingRow {s t : Dispatch} {i x y} (known : s.issues i = some x)
    (ordinals : t.creationOrdinals = s.creationOrdinals) (write : t.issues = put s.issues i (some y)) :
    BirthFrame s t none := by
  apply stableBirth ordinals
  intro j fresh
  by_cases atWrite : j = i
  · subst j; rw [known] at fresh; cases fresh
  · rw [write]; simpa [put, atWrite] using fresh

private theorem stopBirth {s : World} {i row actor} (found : s.dispatch.issues i = some row) :
    BirthFrame s.dispatch (s.stopFamily (row.key i) row actor).dispatch none := by
  classical
  refine stableBirth ?_ ?_
  · rfl
  intro j fresh
  by_cases root : j = i
  · subst j; rw [found] at fresh; cases fresh
  · by_cases child : s.stopDescendant i j <;> simp [World.stopFamily, Issue.key, put, root, child, fresh]

private theorem worldBirthFrame {s t : World} {p e} (edge : Move s p e t) :
    BirthFrame s.dispatch t.dispatch (worldBirth e) := by
  cases edge <;> try exact stableRows rfl rfl
  case create =>
    expose_names
    intro j
    by_cases target : j = i
    · subst j
      refine ⟨(fun _ => ⟨new, ?_, ?_⟩), fun impossible => (impossible rfl).elim⟩
      · exact ⟨{ row := row }, by simp [Dispatch.createIssue, put]⟩
      · simp [Dispatch.createIssue, put]
    · refine ⟨fun impossible => (target (Option.some.inj impossible).symm).elim, fun _ => ⟨?_, ?_⟩⟩
      · simp [Dispatch.createIssue, put, target]
      · intro missing; simpa [Dispatch.createIssue, put, target] using missing
  case admit => expose_names; exact existingRow current rfl rfl
  case resume => expose_names; exact existingRow found rfl rfl
  case reparent => expose_names; exact existingRow found rfl rfl
  case recordBasis => expose_names; exact existingRow existing rfl rfl
  case fenceMode => expose_names; exact existingRow found rfl rfl
  case close => expose_names; exact existingRow current rfl rfl
  case stop => expose_names; subst key; exact stopBirth current

private theorem coreBirthFrame {s t : V7.State} {p e} (edge : V7.Step s p e t) :
    BirthFrame s.world.dispatch t.world.dispatch (coreBirth e) := by
  have frame := worldBirthFrame (V7.projectsWorldStep edge)
  cases e <;> exact frame

private theorem grantAnswerBirth (s : Admission.State) (res : Admission.Reservation) :
    BirthFrame s.world.dispatch (s.answer res).2.dispatch none := by
  unfold Admission.State.answer
  split
  · exact stableRows rfl rfl
  · rename_i row found
    split
    · split
      · exact stableRows rfl rfl
      · exact existingRow found rfl rfl
    · exact stableRows rfl rfl

private theorem fleetBirthFrame {s t : Fleet.State} {p e} (edge : Fleet.Step s p e t) :
    BirthFrame s.engine.world.dispatch t.engine.world.dispatch (fleetBirth e) := by
  cases edge <;> try exact stableRows rfl rfl
  case engine => exact coreBirthFrame (by assumption)
  case admission =>
    cases ‹Admission.Step _ _ _ _› <;> try exact stableRows rfl rfl
    case external => exact (show False from ‹Fleet.allowAdmission .external›).elim
    case worldEvent => exact (show False from ‹Fleet.allowAdmission (.world _)›).elim
    case answer => expose_names; exact grantAnswerBirth s.admission r
    case stopWaiting => expose_names; exact stopBirth found
  case work =>
    cases ‹WorkStep _ _ _ _› <;> try exact stableRows rfl rfl
    case engine => exact (show False from ‹Fleet.allowWork (.engine _)›).elim
    case external => exact (show False from ‹Fleet.allowWork .external›).elim
    case execute =>
      expose_names
      have raw := worldBirthFrame commit
      cases duty <;> exact raw
  case terminal =>
    cases ‹TerminalStep _ _ _ _› <;> try exact stableRows rfl rfl
    case engine => exact (show False from ‹Fleet.allowTerminal (.engine _)›).elim
    case external => exact (show False from ‹Fleet.allowTerminal .external›).elim
    case accept =>
      cases ‹TerminalCommit _ _ _›
      case close => expose_names; exact existingRow found rfl rfl
      case stop =>
        expose_names
        change BirthFrame s.engine.world.dispatch (s.engine.world.stopFamily key x actor).dispatch none
        rw [epoch]
        exact stopBirth found

private theorem timedBirthFrame {s t : TimedFleet.State} {p e} (edge : TimedFleet.Step s p e t) :
    BirthFrame s.fleet.engine.world.dispatch t.fleet.engine.world.dispatch (timedBirth e) := by
  have frame := fleetBirthFrame (TimedFleet.projectsFleet edge)
  cases e <;> exact frame

private theorem observedBirth {s t : TimedFleet.State} {e} (edge : AdmissionControls.DispatchObservation s e t) :
    BirthFrame s.fleet.engine.world.dispatch t.fleet.engine.world.dispatch (timedBirth e) := by
  cases edge <;> first
    | exact stableRows rfl rfl
    | (expose_names; exact existingRow found rfl rfl)

private theorem trainBirth {flag s f p e next t} (edge : NativeFinalization.StepWith flag s f p e next t) :
    BirthFrame f.fleet.engine.world.dispatch t.fleet.engine.world.dispatch none := by
  cases edge <;> try exact stableRows rfl rfl
  case select => expose_names; exact existingRow found rfl rfl
  case approve => expose_names; exact existingRow found rfl rfl
  case observeOpen =>
    expose_names
    unfold NativeFinalization.observeOpenFleet
    split <;> first | exact existingRow found rfl rfl | exact stableRows rfl rfl
  case record =>
    expose_names
    unfold NativeFinalization.recordFleet
    split <;> first | exact existingRow found rfl rfl | exact stableRows rfl rfl

private theorem dutyBirth {s f z p e next t z'} (edge : NativeDuties.Step s f z p e next t z') :
    BirthFrame f.fleet.engine.world.dispatch t.fleet.engine.world.dispatch (e.timedEvent.bind timedBirth) := by
  cases edge <;> try exact stableRows rfl rfl
  case delivery => cases ‹NativeDuties.Duty› <;> exact stableRows rfl rfl
  case check => expose_names; exact existingRow found rfl rfl
  case finalized =>
    have recorded := ‹NativeFinalization.Step _ _ _ _ _ _›
    have frame := trainBirth recorded
    exact frame

private theorem attachedBirth (s : TimedFleet.State) (i : IssueId) (mode : OpaqueModeDrain.State) :
    BirthFrame s.fleet.engine.world.dispatch (RuleRunner.reflectMode s i mode).fleet.engine.world.dispatch none := by
  refine stableBirth ?_ ?_
  · rfl
  intro j fresh
  change put s.fleet.engine.world.dispatch.issues i ((s.fleet.engine.world.dispatch.issues i).map _) j = none
  by_cases target : j = i
  · subst j; simp [put, fresh]
  · simp [put, target, fresh]

private theorem runnerBirth {s t : RuleRunner.State} {p e} (edge : RuleRunner.Step Original s p e t) :
    BirthFrame (world s).dispatch (world t).dispatch ((timedEvent e).bind timedBirth) := by
  cases edge <;> try exact stableRows rfl rfl
  case fleet => exact timedBirthFrame (Audit.originalStep (by assumption))
  case admission =>
    cases ‹AdmissionControls.MoveWith _ _ _ _ _› <;> first
      | exact timedBirthFrame (by assumption)
      | exact observedBirth (by assumption)
      | contradiction
  case parent =>
    rcases ParentCapacityControls.originalMoves (by assumption) with raw | ⟨_, observed⟩
    · exact timedBirthFrame raw
    · exact observedBirth observed
  case gap => cases ‹GapControls.Step _ _ _ _ _› <;> first | exact stableRows rfl rfl | exact timedBirthFrame (by assumption)
  case mode => exact attachedBirth _ _ _
  case acceptReady | recoverReady =>
    have received := ‹Move _ _ (.receiveRunning _) _›
    have frame := worldBirthFrame received
    unfold NativeTiming.acceptReady
    split <;> exact frame
  case workerClock => cases ‹NativeWorker.Step _ _ _ _ _ _ _ _ _› <;> exact stableRows rfl rfl
  case workerDueSource => cases ‹WorkerDueSource.Step _ _ _ _ _ _ _›; exact stableRows rfl rfl
  case drain =>
    cases ‹NativeDrain.Step _ _ _ _ _ _› <;> try exact stableRows rfl rfl
    case fleet => cases ‹(NativeDrain.Event.fleet _).cutoverIssue = some _›
    case cancelWorkerReservation => cases ‹Option Nat› <;> exact stableRows rfl rfl
    case fence | finishSwitch | abortSwitch => expose_names; exact existingRow found rfl rfl
  case dutyInput =>
    cases ‹NativeDuties.DutyIntake _ _ _ _ _ _ _ _ _ _› <;> first
      | (cases ‹NativeDuties.Duty› <;> exact stableRows rfl rfl)
      | (have delivered := ‹NativeDuties.Step _ _ _ _ _ _ _ _›
         have frame := dutyBirth delivered
         cases ‹NativeDuties.Duty› <;> exact frame)
  case trainInput =>
    cases ‹NativeFinalization.Intake _ _ _ _ _ _› <;> first
      | exact stableRows rfl rfl
      | exact trainBirth ‹NativeFinalization.Step _ _ _ _ _ _›
  case duties => exact dutyBirth (by assumption)
  case finalization => exact trainBirth (by assumption)
  case eligibility =>
    rcases ‹(_ ∧ _ = _) ∨ (_ ∧ _ = _)› with ⟨_, rfl⟩ | ⟨_, rfl⟩
    · exact timedBirthFrame (Audit.originalStep (by assumption))
    · exact stableRows rfl rfl
  case creditWrongDelivery =>
    have wrong := ‹Original.creditsWrongDelivery _ _ _›
    simp [RuleRunner.Rules.creditsWrongDelivery] at wrong

private theorem birthAt (r : Runner Original) (n : Nat) :
    BirthFrame (world (r.state n)).dispatch (world (r.state (n + 1))).dispatch ((timedEvent (r.event n)).bind timedBirth) := by
  have step := r.valid n
  cases sender : r.senderEvent n with
  | none =>
    rw [sender] at step
    have original : r.policy n = Original := by simp [Runner.policy]
    have edge : RuleRunner.Step (r.policy n) (r.state n) (r.owner n) (r.event n) (r.state (n + 1)) := step.1
    rw [original] at edge
    exact runnerBirth edge
  | some a =>
    rw [sender] at step
    rw [step.1, step.2.1.1]
    exact stableRows rfl rfl

private theorem tagIsBirth (e : Option TimedFleet.Event) (i : IssueId) :
    e.bind timedBirth = some i ↔ e = some (.base (.engine (.engine (.create i)))) := by
  cases e with
  | none => constructor <;> intro h <;> cases h
  | some timed =>
    cases timed
    case base action =>
      cases action
      case engine act =>
        cases act
        case engine event =>
          cases event <;> constructor <;> intro h <;> cases h <;> rfl
        all_goals constructor <;> intro h <;> cases h
      all_goals constructor <;> intro h <;> cases h
    all_goals constructor <;> intro h <;> cases h

private theorem ordinalPersists (r : Runner Original) {n m i ord x} (later : n ≤ m)
    (known : (world (r.state n)).dispatch.issues i = some x)
    (ordered : (world (r.state n)).dispatch.creationOrdinals i = some ord) :
    (world (r.state m)).dispatch.creationOrdinals i = some ord := by
  obtain ⟨k, rfl⟩ := Nat.exists_eq_add_of_le later
  clear later
  induction k with
  | zero => exact ordered
  | succ k prior =>
    obtain ⟨_, stored, _⟩ := IssueRows.originalIssueRowAdvances r (show n ≤ n + k by omega) known
    have ordinary : (timedEvent (r.event (n + k))).bind timedBirth ≠ some i := by
      intro birth
      have fresh := ((birthAt r (n + k) i).1 birth).1
      rw [stored] at fresh
      cases fresh
    exact ((birthAt r (n + k) i).2 ordinary).1.trans prior

private theorem createdBefore (r : Runner Original) (boot : Boots r) (n i : Nat) (x : Issue)
    (known : (world (r.state n)).dispatch.issues i = some x) :
    ∃ m < n, Seen r m (.base (.engine (.engine (.create i)))) := by
  induction n generalizing x with
  | zero =>
    obtain ⟨⟨_, _, _, empty⟩, _⟩ := boot
    change (r.state 0).fleet.fleet.engine.world.dispatch.issues i = some x at known
    rw [empty] at known
    cases known
  | succ n prior =>
    by_cases created : (timedEvent (r.event n)).bind timedBirth = some i
    · exact ⟨n, Nat.lt_succ_self _, (tagIsBirth _ _).mp created⟩
    · cases earlier : (world (r.state n)).dispatch.issues i with
      | none =>
        have missing := ((birthAt r n i).2 created).2 earlier
        rw [known] at missing
        cases missing
      | some old =>
        obtain ⟨m, early, seen⟩ := prior old earlier
        exact ⟨m, Nat.lt_succ_of_lt early, seen⟩

/-- The rank tie-break's projected creation ordinal is the ordinal of the
one actual creation edge for the issue. It is never reallocated on resume. -/
theorem originalCreationOrdinal (r : Runner Original) (boot : Boots r) (input : InputTrace)
    (n i : Nat) (x : Issue) (known : (world (r.state n)).dispatch.issues i = some x) :
    (project r input).creationOrder i = (world (r.state n)).dispatch.creationOrdinal i := by
  obtain ⟨m, _, creation⟩ := createdBefore r boot n i x known
  have ordinalAfter := ((birthAt r m i).1 ((tagIsBirth _ _).mpr creation)).2.2
  let observed := fun ord => ∃ k,
    Seen r k (.base (.engine (.engine (.create i)))) ∧ (world (r.state (k + 1))).dispatch.creationOrdinals i = some ord
  have existsOrdinal : ∃ ord, observed ord := ⟨_, m, creation, ordinalAfter⟩
  classical
  change (if has : ∃ ord, observed ord then some (Classical.choose has) else none).getD 0 = _
  rw [dite_eq_left existsOrdinal]
  obtain ⟨k, atK, recorded⟩ := Classical.choose_spec existsOrdinal
  have before : k < n := by
    by_cases early : k < n
    · exact early
    · obtain ⟨_, present, _⟩ := IssueRows.originalIssueRowAdvances r (Nat.le_of_not_gt early) known
      have fresh := ((birthAt r k i).1 ((tagIsBirth _ _).mpr atK)).1
      rw [present] at fresh
      cases fresh
  obtain ⟨_, ⟨_, foundNew⟩, _⟩ := (birthAt r k i).1 ((tagIsBirth _ _).mpr atK)
  have kept := ordinalPersists r (Nat.succ_le_of_lt before) foundNew recorded
  change Classical.choose existsOrdinal = ((world (r.state n)).dispatch.creationOrdinals i).getD 0
  rw [kept]
  rfl

#print axioms originalCreationOrdinal

end Engine.V7.Proofs.R12b

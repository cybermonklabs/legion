import Engine.Contracts

namespace Engine.V7.Contracts.Proofs.Outbox

open Engine.V6 TimedFleet

structure KeepsWorkRows (s t : World) : Prop where
  reports : ∀ id report, s.dispatch.recordedReports id = some report → t.dispatch.recordedReports id = some report
  decisions : ∀ id decision, s.dispatch.decided id = some decision → t.dispatch.decided id = some decision
  authors : ∀ id report, s.agents.reports id = some report → t.agents.reports id = some report

private theorem sameRows {s t : World}
    (reports : t.dispatch.recordedReports = s.dispatch.recordedReports)
    (decisions : t.dispatch.decided = s.dispatch.decided)
    (authors : t.agents.reports = s.agents.reports := by rfl) : KeepsWorkRows s t :=
  ⟨fun i _ saved => (congrFun reports i).trans saved,
    fun i _ saved => (congrFun decisions i).trans saved, fun i _ saved => (congrFun authors i).trans saved⟩

private theorem insertFresh {α : Type} {table : Table Nat α} {i j : Nat} {old new : α}
    (fresh : table i = none) (saved : table j = some old) :
    put table i (some new) j = some old := by
  by_cases same : j = i
  · subst j
    rw [fresh] at saved
    cases saved
  · simpa only [put, ite_eq_right same] using saved

private theorem worldRows {s t : World} {p e} (move : Move s p e t) : KeepsWorkRows s t := by
  cases move
  case authorReport => exact ⟨fun _ _ saved => saved, fun _ _ saved => saved, fun _ _ saved => insertFresh (by assumption) saved⟩
  case recordReport => exact ⟨fun _ _ saved => insertFresh (by assumption) saved, fun _ _ saved => saved, fun _ _ saved => saved⟩
  case commitWork => exact ⟨fun _ _ saved => saved, fun _ _ saved => insertFresh (by assumption) saved, fun _ _ saved => saved⟩
  all_goals exact sameRows rfl rfl

private theorem engineRows {s t : V7.State} {p e} (move : V7.Step s p e t) : KeepsWorkRows s.world t.world := by
  cases move <;> first | exact sameRows rfl rfl | exact worldRows (by assumption)

private theorem admissionRows {s t : Admission.State} {p e} (move : Admission.Step s p e t)
    (allowed : Fleet.allowAdmission e) : KeepsWorkRows s.world t.world := by
  cases move <;> try exact sameRows rfl rfl
  case answer =>
    unfold Admission.State.answer
    split <;> try exact sameRows rfl rfl
    split <;> try exact sameRows rfl rfl
    split <;> exact sameRows rfl rfl
  all_goals exact allowed.elim

private theorem fleetRows {s t : Fleet.State} {p e} (move : Fleet.Step s p e t) :
    KeepsWorkRows s.engine.world t.engine.world := by
  cases move <;> try exact sameRows rfl rfl
  case engine => exact engineRows (by assumption)
  case admission => exact admissionRows (by assumption) (by assumption)
  case work =>
    cases ‹WorkStep _ _ _ _› <;> first
    | exact sameRows rfl rfl
    | exact worldRows (by assumption)
    | contradiction
    all_goals expose_names; exact (show False from allowed).elim
  case terminal =>
    cases ‹TerminalStep _ _ _ _› <;> try exact sameRows rfl rfl
    case accept => cases ‹TerminalCommit _ _ _› <;> exact sameRows rfl rfl
    all_goals expose_names; exact (show False from allowed).elim

private theorem timedRows {s t : TimedFleet.State} {p e} (move : TimedFleet.Step s p e t) :
    KeepsWorkRows (NativeDrain.world s) (NativeDrain.world t) :=
  fleetRows (TimedFleet.projectsFleet move)

private theorem observationRows {s t : TimedFleet.State} {e}
    (move : AdmissionControls.DispatchObservation s e t) : KeepsWorkRows (NativeDrain.world s) (NativeDrain.world t) := by
  cases move <;> exact sameRows rfl rfl

private theorem trainRows {flag s t f next p e} (move : NativeFinalization.StepWith flag s f p e t next) :
    KeepsWorkRows (NativeDrain.world f) (NativeDrain.world next) := by
  cases move <;> try exact sameRows rfl rfl
  case record => unfold NativeFinalization.recordFleet; split <;> exact sameRows rfl rfl
  case observeOpen => unfold NativeFinalization.observeOpenFleet; split <;> exact sameRows rfl rfl

private theorem readyRows {s : TimedFleet.State} {id ticket w}
    (move : Move (NativeDrain.world s) .daemon (.receiveRunning id) w) :
    KeepsWorkRows (NativeDrain.world s) (NativeDrain.world (NativeTiming.acceptReady s id ticket w)) := by
  cases move
  unfold NativeTiming.acceptReady
  split <;> exact sameRows rfl rfl

theorem stepKeepsWorkRows {s t : RuleRunner.State} {p e} (move : RuleRunner.Step Original s p e t) :
    KeepsWorkRows (world s) (world t) := by
  cases move <;> try exact sameRows rfl rfl
  case fleet => exact timedRows (Audit.originalStep (by assumption))
  case admission =>
    cases ‹AdmissionControls.MoveWith _ _ _ _ _› <;> first
    | exact timedRows (by assumption)
    | exact observationRows (by assumption)
    | contradiction
  case gap =>
    cases ‹GapControls.Step _ _ _ _ _› <;> first | exact sameRows rfl rfl | exact timedRows (by assumption) | contradiction
  case parent =>
    rcases ParentCapacityControls.originalMoves (by assumption) with actual | ⟨_, observed⟩
    · exact timedRows actual
    · exact observationRows observed
  case acceptReady => exact readyRows (by assumption)
  case recoverReady => exact readyRows (by assumption)
  case workerClock => cases ‹NativeWorker.Step _ _ _ _ _ _ _ _ _› <;> exact sameRows rfl rfl
  case workerDueSource => cases ‹WorkerDueSource.Step _ _ _ _ _ _ _› <;> exact sameRows rfl rfl
  case drain =>
    have address := ‹NativeDrain.Event.cutoverIssue _ = _›
    cases ‹NativeDrain.Step _ _ _ _ _ _› <;> try solve | exact sameRows rfl rfl | cases address
    case cancelWorkerReservation =>
      expose_names
      cases successor <;> exact sameRows rfl rfl
  case dutyInput =>
    cases ‹NativeDuties.DutyIntake _ _ _ _ _ _ _ _ _ _› <;> try exact sameRows rfl rfl
    cases ‹NativeDuties.Step _ _ _ _ _ _ _ _›
    cases ‹NativeDuties.Duty› <;> exact sameRows rfl rfl
  case trainInput =>
    rcases (‹NativeFinalization.Intake _ _ _ _ _ _›).effectOrUnchanged with actual | ⟨_, rfl⟩
    · exact trainRows actual
    · exact sameRows rfl rfl
  case duties =>
    cases ‹NativeDuties.Step _ _ _ _ _ _ _ _› <;> try exact sameRows rfl rfl
    case delivery => contradiction
    case finalized =>
      expose_names
      have frame := trainRows recorded
      exact ⟨frame.reports, frame.decisions, frame.authors⟩
  case finalization => exact trainRows (by assumption)
  case creditWrongDelivery => expose_names; simp [RuleRunner.Rules.creditsWrongDelivery] at fault
  case eligibility =>
    expose_names
    rcases applied with ⟨_, rfl⟩ | ⟨_, rfl⟩
    · exact timedRows (Audit.originalStep publish)
    · exact sameRows rfl rfl

theorem keepWorkRowsAt (r : Runner Original) (n : Nat) : KeepsWorkRows (world (r.state n)) (world (r.state (n+1))) := by
  cases tag : r.senderEvent n with
  | some a => rw [((r.senderMoveAt n a).mp tag).2.1]; exact sameRows rfl rfl
  | none =>
    have valid := r.valid n
    rw [tag] at valid
    exact stepKeepsWorkRows (by simpa only [Runner.policy, ite_self] using valid.1)

theorem authoredReportPersists (r : Runner Original) (n id : Nat) (report : AuthoredReport)
    (stored : (world (r.state n)).agents.reports id = some report) :
    ∀ m ≥ n, (world (r.state m)).agents.reports id = some report := by
  intro m later
  obtain ⟨k, rfl⟩ := Nat.exists_eq_add_of_le later
  clear later
  induction k with
  | zero => exact stored
  | succ k ih => exact (keepWorkRowsAt r (n+k)).authors id report ih

#print axioms authoredReportPersists
#print axioms stepKeepsWorkRows
#print axioms keepWorkRowsAt

end Engine.V7.Contracts.Proofs.Outbox

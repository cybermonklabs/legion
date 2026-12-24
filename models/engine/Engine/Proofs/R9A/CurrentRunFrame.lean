import Engine.Contracts

namespace Engine.V7.Contracts.Proofs.R9A

open Engine.V6 TimedFleet

def CurrentRows (before after : Table IssueId Issue) : Prop :=
  ∀ i old, before i = some old →
    ∃ row, after i = some row ∧ old.row.basis.epoch ≤ row.row.basis.epoch ∧
      old.modeEpoch ≤ row.modeEpoch ∧
      (old.active → row.row.basis.epoch = old.row.basis.epoch → row.active)

private theorem sameRows (rows : Table IssueId Issue) : CurrentRows rows rows :=
  fun _ old found => ⟨old, found, Nat.le_refl _, Nat.le_refl _, fun live _ => live⟩

private theorem freshRow {rows : Table IssueId Issue} {i : IssueId} {row : Issue}
    (new : rows i = none) : CurrentRows rows (put rows i (some row)) := by
  intro issue old found
  by_cases same : issue = i
  · subst issue
    rw [new] at found
    cases found
  · exact ⟨old, by simpa [put, same] using found, Nat.le_refl _, Nat.le_refl _, fun live _ => live⟩

private theorem editRow {rows : Table IssueId Issue} {i : IssueId} {original row : Issue}
    (known : rows i = some original)
    (nondecreasing : original.row.basis.epoch ≤ row.row.basis.epoch)
    (sameModeOrNewer : original.modeEpoch ≤ row.modeEpoch)
    (preserve : original.active → row.row.basis.epoch = original.row.basis.epoch → row.active) :
    CurrentRows rows (put rows i (some row)) := by
  intro issue old found
  by_cases same : issue = i
  · subst issue
    have exactRow := Option.some.inj (found.symm.trans known)
    subst old
    exact ⟨row, by simp [put], nondecreasing, sameModeOrNewer, preserve⟩
  · exact ⟨old, by simpa [put, same] using found, Nat.le_refl _, Nat.le_refl _, fun live _ => live⟩

private theorem editedStatus {rows : Table IssueId Issue} {i : IssueId} {original row : Issue}
    (known : rows i = some original) (same : row.row.status = original.row.status)
    (epoch : row.row.basis.epoch = original.row.basis.epoch) (mode : original.modeEpoch ≤ row.modeEpoch) :
    CurrentRows rows (put rows i (some row)) :=
  editRow known (Nat.le_of_eq epoch.symm) mode (fun live _ => by simpa only [Issue.active, same] using live)

private theorem grantedRowActive {original row : V3.IssueRow} {basis : V3.Basis} {grant : V3.Grant}
    (granted : V3.grantAdmission original basis true = some (row, grant)) :
    original.basis.epoch ≤ row.basis.epoch ∧ ({ row := row } : Issue).active := by
  unfold V3.grantAdmission at granted
  split at granted
  · have exactRow : original.edit .in_progress false = row := congrArg Prod.fst (Option.some.inj granted)
    rw [← exactRow]
    exact ⟨Nat.le_refl _, Or.inl rfl⟩
  · cases granted

private theorem stopRows (s : World) (key : EscalationKey) (root : Issue) (actor : StopActor)
    (known : s.dispatch.issues key.issue = some root) :
    CurrentRows s.dispatch.issues (s.stopFamily key root actor).dispatch.issues := by
  intro i old present
  by_cases same : i = key.issue
  · subst i
    have exactRow := Option.some.inj (present.symm.trans known)
    subst old
    refine ⟨root.withStop key actor, by simp [World.stopFamily, put], Nat.le_succ _, Nat.le_refl _, ?_⟩
    intro _ impossible
    change root.row.basis.epoch + 1 = root.row.basis.epoch at impossible
    omega
  · by_cases child : s.stopDescendant key.issue i = true
    · by_cases closed : old.row.status = .done
      · exact ⟨old, by simp [World.stopFamily, put, same, child, present, closed], Nat.le_refl _, Nat.le_refl _, fun live _ => live⟩
      · refine ⟨old.withStop (old.key i) actor, by simp [World.stopFamily, put, same, child, present, closed],
          Nat.le_succ _, Nat.le_refl _, ?_⟩
        intro _ impossible
        change old.row.basis.epoch + 1 = old.row.basis.epoch at impossible
        omega
    · exact ⟨old, by simp [World.stopFamily, put, same, child, present], Nat.le_refl _, Nat.le_refl _, fun live _ => live⟩

private theorem moveCurrent {s t : World} {p e} (move : Move s p e t) :
    CurrentRows s.dispatch.issues t.dispatch.issues := by
  cases move <;> try exact sameRows _
  case create => exact freshRow (by assumption)
  case admit =>
    expose_names
    obtain ⟨later, active⟩ := grantedRowActive committed
    exact editRow current later (Nat.le_refl _) (fun _ _ => active)
  case resume =>
    expose_names
    exact editRow found (Nat.le_refl _) (Nat.le_refl _) (fun live _ => by simp [Issue.active, stopped] at live)
  case reparent => expose_names; exact editedStatus found rfl rfl (Nat.le_refl _)
  case recordBasis => expose_names; exact editedStatus existing rfl rfl (Nat.le_refl _)
  case close =>
    expose_names
    refine editRow current (Nat.le_succ _) (Nat.le_refl _) (fun _ impossible => ?_)
    change x.row.basis.epoch + 1 = x.row.basis.epoch at impossible
    omega
  case stop =>
    expose_names
    have scope : key.issue = i := congrArg EscalationKey.issue epoch
    exact stopRows s key x actor (by simpa only [scope] using current)
  case fenceMode => expose_names; exact editedStatus found rfl rfl (Nat.le_succ _)

private theorem admissionAnswerCurrent (s : Admission.State) (r : Admission.Reservation) :
    CurrentRows s.world.dispatch.issues (s.answer r).2.dispatch.issues := by
  cases found : s.world.dispatch.issues r.key.issue with
  | none => simpa only [Admission.State.answer, found] using (sameRows s.world.dispatch.issues)
  | some x =>
    by_cases eligible : s.eligibility r.key.issue = some ⟨x.row.basis, true⟩
    · cases granted : V3.grantAdmission x.row r.basis true with
      | none => simpa only [Admission.State.answer, found, ite_eq_left eligible, granted] using (sameRows s.world.dispatch.issues)
      | some pair =>
        obtain ⟨row, grant⟩ := pair
        simp only [Admission.State.answer, found, ite_eq_left eligible, granted]
        obtain ⟨epoch, active⟩ := grantedRowActive granted
        exact editRow (row := { x with row }) found epoch (Nat.le_refl _) (fun _ _ => active)
    · simpa only [Admission.State.answer, found, ite_eq_right eligible] using (sameRows s.world.dispatch.issues)

private theorem fleetCurrent {s t : Fleet.State} {p e} (move : Fleet.Step s p e t) :
    CurrentRows s.engine.world.dispatch.issues t.engine.world.dispatch.issues := by
  cases move <;> try exact sameRows _
  case engine => exact moveCurrent (Engine.V7.projectsWorldStep (by assumption))
  case admission =>
    cases ‹Admission.Step _ _ _ _› <;> try exact sameRows _
    case answer => expose_names; exact admissionAnswerCurrent s.admission r
    case stopWaiting => exact stopRows _ _ _ _ (by assumption)
    case worldEvent => exact moveCurrent (by assumption)
    case external => contradiction
  case work =>
    cases ‹WorkStep _ _ _ _› <;> first
    | exact sameRows _
    | contradiction
    | exact moveCurrent (Engine.V7.projectsWorldStep (by assumption))
    | exact moveCurrent (by assumption)
  case terminal =>
    cases ‹TerminalStep _ _ _ _› <;> first
    | exact sameRows _
    | contradiction
    | exact moveCurrent (Engine.V7.projectsWorldStep (by assumption))
    | exact moveCurrent (TerminalCommit.worldMove (by assumption))

private theorem timedCurrent {s t : TimedFleet.State} {p e} (move : TimedFleet.Step s p e t) :
    CurrentRows (NativeDrain.world s).dispatch.issues (NativeDrain.world t).dispatch.issues :=
  fleetCurrent (TimedFleet.projectsFleet move)

private theorem observedCurrent {s t : TimedFleet.State} {e} (move : AdmissionControls.DispatchObservation s e t) :
    CurrentRows (NativeDrain.world s).dispatch.issues (NativeDrain.world t).dispatch.issues := by
  cases move <;> try exact sameRows _
  case directWorking =>
    expose_names
    exact editRow found (Nat.le_refl _) (Nat.le_refl _) (fun _ _ => Or.inl rfl)

private theorem finalizationCurrent {flag s t f next p event}
    (move : NativeFinalization.StepWith flag s f p event t next) :
    CurrentRows (NativeDrain.world f).dispatch.issues (NativeDrain.world next).dispatch.issues := by
  cases move <;> try exact sameRows _
  case select =>
    expose_names
    exact editedStatus found rfl rfl (Nat.le_refl _)
  case observeOpen =>
    expose_names
    unfold NativeFinalization.observeOpenFleet
    split <;> first | exact sameRows _ | exact editedStatus found rfl rfl (Nat.le_refl _)
  case approve =>
    expose_names
    exact editedStatus found rfl rfl (Nat.le_refl _)
  case record =>
    expose_names
    unfold NativeFinalization.recordFleet
    split <;> first | exact sameRows _ | exact editedStatus found rfl rfl (Nat.le_refl _)

private theorem opaqueModeEpochMonotone {s t : OpaqueModeDrain.State} {p e}
    (move : OpaqueModeDrain.Step .original s p e t) : s.epoch ≤ t.epoch := by
  cases move <;> first | exact Nat.le_refl _ | exact Nat.le_succ _

private theorem nativeCurrent {s t : RuleRunner.State} {p e} (move : RuleRunner.Step Original s p e t) :
    CurrentRows (world s).dispatch.issues (world t).dispatch.issues := by
  cases move <;> try exact sameRows _
  case fleet => exact timedCurrent (Audit.originalStep (by assumption))
  case admission =>
    cases ‹AdmissionControls.MoveWith _ _ _ _ _› <;> first
    | exact timedCurrent (by assumption)
    | exact observedCurrent (by assumption)
    | contradiction
  case gap =>
    cases ‹GapControls.Step _ _ _ _ _› <;> first
    | exact sameRows _
    | exact timedCurrent (by assumption)
    | contradiction
  case parent =>
    rcases ParentCapacityControls.originalMoves ‹ParentCapacityControls.MoveWith _ _ _ _ _› with actual | ⟨_, observed⟩
    · exact timedCurrent actual
    · exact observedCurrent observed
  case mode =>
    expose_names
    obtain ⟨row, stored, epoch, _⟩ := observes
    change CurrentRows _ (put _ issue (((world s).dispatch.issues issue).map _))
    have found : (world s).dispatch.issues issue = some row := stored
    rw [found]
    exact editedStatus found rfl rfl (Nat.le_trans (Nat.le_of_eq epoch) (opaqueModeEpochMonotone move))
  case acceptReady =>
    cases ‹Move _ .daemon (.receiveRunning _) _›
    unfold NativeTiming.acceptReady
    split <;> exact sameRows _
  case recoverReady =>
    cases ‹Move _ .daemon (.receiveRunning _) _›
    unfold NativeTiming.acceptReady
    split <;> exact sameRows _
  case workerClock =>
    cases ‹NativeWorker.Step _ _ _ _ _ _ _ _ _› <;> simp only [RuleRunner.Rules.afterWorkerClock] <;> exact sameRows _
  case workerDueSource => cases ‹WorkerDueSource.Step _ _ _ _ _ _ _›; exact sameRows _
  case drain =>
    cases ‹NativeDrain.Step _ _ _ _ _ _› <;> first
    | exact sameRows _
    | exact timedCurrent (by assumption)
    | contradiction
    | skip
    case fence => expose_names; exact editedStatus found rfl rfl (Nat.le_succ _)
    case finishSwitch => expose_names; exact editedStatus found rfl rfl (Nat.le_of_eq sameEpoch)
    case abortSwitch =>
      expose_names
      exact editedStatus found rfl rfl (Nat.le_trans (Nat.le_of_eq sameEpoch) (Nat.le_succ _))
    case cancelWorkerReservation => expose_names; cases successor <;> exact sameRows _
  case dutyInput =>
    cases ‹NativeDuties.DutyIntake _ _ _ _ _ _ _ _ _ _› <;> try exact sameRows _
    cases ‹NativeDuties.Step _ _ _ _ _ _ _ _›
    cases ‹NativeDuties.Duty› <;> exact sameRows _
  case trainInput =>
    rcases (‹NativeFinalization.Intake _ _ _ _ _ _›).effectOrUnchanged with actual | ⟨_, rfl⟩
    · exact finalizationCurrent actual
    · exact sameRows _
  case duties =>
    cases ‹NativeDuties.Step _ _ _ _ _ _ _ _› <;> try exact sameRows _
    case delivery => contradiction
    case check =>
      expose_names
      exact editedStatus found rfl rfl (Nat.le_refl _)
    case finalized =>
      expose_names
      have preserves := finalizationCurrent recorded
      exact preserves
  case finalization => exact finalizationCurrent (by assumption)
  case eligibility =>
    rcases ‹(_ ∧ _) ∨ (_ ∧ _)› with ⟨_, rfl⟩ | ⟨_, rfl⟩
    · exact timedCurrent (Audit.originalStep (by assumption))
    · exact sameRows _
  case creditWrongDelivery => simp [RuleRunner.Rules.creditsWrongDelivery] at *

theorem currentRowsAt (r : Runner Original) (n : Nat) :
    CurrentRows (world (r.state n)).dispatch.issues (world (r.state (n + 1))).dispatch.issues := by
  cases tag : r.senderEvent n with
  | some action => rw [((r.senderMoveAt n action).mp tag).2.1]; exact sameRows _
  | none =>
    have valid := r.valid n
    rw [tag] at valid
    exact nativeCurrent (by simpa only [Runner.policy, ite_self] using valid.1)

/-- A currently active run either stays current on the next edge or the
actual Dispatch row records the run-key replacement. -/
theorem currentOrIssueReplacement (r : Runner Original) (n : Nat) (key : EscalationKey)
    (current : (timed (r.state n)).current key) :
    (timed (r.state (n + 1))).current key ∨ IssueReplaced r (n + 1) key := by
  obtain ⟨old, found, original, live⟩ := current
  obtain ⟨row, after, _, _, stays⟩ := currentRowsAt r n key.issue old found
  by_cases same : key = row.key key.issue
  · exact Or.inl ⟨row, after, same, stays live (congrArg EscalationKey.epoch (same.symm.trans original))⟩
  · exact Or.inr ⟨row, after, Or.inr (Or.inr same)⟩

theorem noReplacementKeepsCurrent (r : Runner Original) (n : Nat) (key : EscalationKey)
    (current : (timed (r.state n)).current key) (notReplaced : ∀ m ≥ n, ¬ IssueReplaced r m key) :
    ∀ m ≥ n, (timed (r.state m)).current key := by
  intro m later
  obtain ⟨d, rfl⟩ := Nat.exists_eq_add_of_le later
  clear later
  induction d with
  | zero => exact current
  | succ d prior => exact (currentOrIssueReplacement r (n + d) key prior).resolve_right (notReplaced _ (by omega))

/-- An issue row never vanishes or moves backwards after an authorized
stop. This includes descendant rows changed by a family stop. -/
theorem issueEpochsNeverDecrease (r : Runner Original) (n issue : Nat) (old : Issue)
    (found : (world (r.state n)).dispatch.issues issue = some old) :
    ∀ m ≥ n, ∃ row, (world (r.state m)).dispatch.issues issue = some row ∧
      old.row.basis.epoch ≤ row.row.basis.epoch ∧ old.modeEpoch ≤ row.modeEpoch := by
  intro m later
  obtain ⟨d, rfl⟩ := Nat.exists_eq_add_of_le later
  clear later
  induction d with
  | zero => exact ⟨old, found, Nat.le_refl _, Nat.le_refl _⟩
  | succ d prior =>
    obtain ⟨row, known, earlier, mode⟩ := prior
    obtain ⟨next, recorded, larger, nextMode, _⟩ := currentRowsAt r (n + d) issue row known
    exact ⟨next, recorded, Nat.le_trans earlier larger, Nat.le_trans mode nextMode⟩

theorem issueRunEpochNeverDecreases (r : Runner Original) (n issue : Nat) (old : Issue)
    (found : (world (r.state n)).dispatch.issues issue = some old) :
    ∀ m ≥ n, ∃ row, (world (r.state m)).dispatch.issues issue = some row ∧ old.row.basis.epoch ≤ row.row.basis.epoch := by
  intro m later
  obtain ⟨row, read, epoch, _⟩ := issueEpochsNeverDecrease r n issue old found m later
  exact ⟨row, read, epoch⟩

/-- An active issue cannot become inactive without leaving its run epoch. -/
theorem currentWhileRunEpochAgrees (r : Runner Original) (n : Nat) (key : EscalationKey)
    (initial : (timed (r.state n)).current key)
    (epoch : ∀ m ≥ n, ∀ row, (world (r.state m)).dispatch.issues key.issue = some row →
      row.row.basis.epoch = key.epoch) :
    ∀ m ≥ n, (timed (r.state m)).current key := by
  intro m later
  obtain ⟨d, rfl⟩ := Nat.exists_eq_add_of_le later
  clear later
  induction d with
  | zero => exact initial
  | succ d before =>
    obtain ⟨old, known, _, active⟩ := before
    obtain ⟨row, found, _, _, remains⟩ := currentRowsAt r (n+d) key.issue old known
    have beforeEpoch := epoch (n+d) (by omega) old known
    have afterEpoch := epoch (n+d+1) (by omega) row found
    refine ⟨row, found, ?_, remains active (afterEpoch.trans beforeEpoch.symm)⟩
    exact congrArg (EscalationKey.mk key.issue) afterEpoch.symm

#print axioms CurrentRows
#print axioms currentRowsAt
#print axioms currentWhileRunEpochAgrees
#print axioms issueEpochsNeverDecrease
#print axioms issueRunEpochNeverDecreases
#print axioms currentOrIssueReplacement
#print axioms noReplacementKeepsCurrent

end Engine.V7.Contracts.Proofs.R9A

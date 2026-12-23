import Engine.Contracts

namespace Engine.V7.Contracts.Proofs.R9A

open Engine.V6 TimedFleet

private def CurrentRows (before after : Table IssueId Issue) : Prop :=
  ∀ i old, before i = some old → old.active →
    ∃ row, after i = some row ∧ (row.row.basis.epoch = old.row.basis.epoch → row.active)

private theorem sameRows (rows : Table IssueId Issue) : CurrentRows rows rows :=
  fun _ old found live => ⟨old, found, fun _ => live⟩

private theorem freshRow {rows : Table IssueId Issue} {i : IssueId} {row : Issue}
    (new : rows i = none) : CurrentRows rows (put rows i (some row)) := by
  intro issue old found active
  by_cases same : issue = i
  · subst issue
    rw [new] at found
    cases found
  · exact ⟨old, by simpa [put, same] using found, fun _ => active⟩

private theorem editRow {rows : Table IssueId Issue} {i : IssueId} {original row : Issue}
    (known : rows i = some original)
    (preserve : original.active → row.row.basis.epoch = original.row.basis.epoch → row.active) :
    CurrentRows rows (put rows i (some row)) := by
  intro issue old found active
  by_cases same : issue = i
  · subst issue
    have exactRow := Option.some.inj (found.symm.trans known)
    subst old
    exact ⟨row, by simp [put], preserve active⟩
  · exact ⟨old, by simpa [put, same] using found, fun _ => active⟩

private theorem editedStatus {rows : Table IssueId Issue} {i : IssueId} {original row : Issue}
    (known : rows i = some original) (same : row.row.status = original.row.status) :
    CurrentRows rows (put rows i (some row)) :=
  editRow known (fun live _ => by simpa only [Issue.active, same] using live)

private theorem grantedRowActive {original row : V3.IssueRow} {basis : V3.Basis} {grant : V3.Grant}
    (granted : V3.grantAdmission original basis true = some (row, grant)) : ({ row := row } : Issue).active := by
  unfold V3.grantAdmission at granted
  split at granted
  · have exactRow : original.edit .in_progress false = row := congrArg Prod.fst (Option.some.inj granted)
    rw [← exactRow]
    exact Or.inl rfl
  · cases granted

private theorem stopRows (s : World) (key : EscalationKey) (root : Issue) (actor : StopActor)
    (known : s.dispatch.issues key.issue = some root) :
    CurrentRows s.dispatch.issues (s.stopFamily key root actor).dispatch.issues := by
  intro i old present live
  by_cases same : i = key.issue
  · subst i
    have exactRow := Option.some.inj (present.symm.trans known)
    subst old
    refine ⟨root.withStop key actor, by simp [World.stopFamily, put], ?_⟩
    intro impossible
    change root.row.basis.epoch + 1 = root.row.basis.epoch at impossible
    omega
  · by_cases child : s.stopDescendant key.issue i = true
    · by_cases closed : old.row.status = .done
      · exact ⟨old, by simp [World.stopFamily, put, same, child, present, closed], fun _ => live⟩
      · refine ⟨old.withStop (old.key i) actor, by simp [World.stopFamily, put, same, child, present, closed], ?_⟩
        intro impossible
        change old.row.basis.epoch + 1 = old.row.basis.epoch at impossible
        omega
    · exact ⟨old, by simp [World.stopFamily, put, same, child, present], fun _ => live⟩

private theorem moveCurrent {s t : World} {p e} (move : Move s p e t) :
    CurrentRows s.dispatch.issues t.dispatch.issues := by
  cases move <;> try exact sameRows _
  case create => exact freshRow (by assumption)
  case admit =>
    expose_names
    exact editRow current (fun _ _ => grantedRowActive committed)
  case resume =>
    expose_names
    exact editRow found (fun live _ => by simp [Issue.active, stopped] at live)
  case reparent => expose_names; exact editedStatus found rfl
  case recordBasis => expose_names; exact editedStatus existing rfl
  case close =>
    expose_names
    refine editRow current (fun _ impossible => ?_)
    change x.row.basis.epoch + 1 = x.row.basis.epoch at impossible
    omega
  case stop =>
    expose_names
    have scope : key.issue = i := congrArg EscalationKey.issue epoch
    exact stopRows s key x actor (by simpa only [scope] using current)
  case fenceMode => expose_names; exact editedStatus found rfl

private theorem admissionAnswerCurrent (s : Admission.State) (r : Admission.Reservation) :
    CurrentRows s.world.dispatch.issues (s.answer r).2.dispatch.issues := by
  unfold Admission.State.answer
  split
  · exact sameRows _
  · split
    · split
      · exact sameRows _
      · exact editRow (by assumption) (fun _ _ => grantedRowActive (by assumption))
    · exact sameRows _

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
    exact editRow found (fun _ _ => Or.inl rfl)

private theorem finalizationCurrent {flag s t f next p event}
    (move : NativeFinalization.StepWith flag s f p event t next) :
    CurrentRows (NativeDrain.world f).dispatch.issues (NativeDrain.world next).dispatch.issues := by
  cases move <;> try exact sameRows _
  case select =>
    expose_names
    exact editedStatus found rfl
  case observeOpen =>
    expose_names
    unfold NativeFinalization.observeOpenFleet
    split <;> first | exact sameRows _ | exact editedStatus found rfl
  case approve =>
    expose_names
    exact editedStatus found rfl
  case record =>
    expose_names
    unfold NativeFinalization.recordFleet
    split <;> first | exact sameRows _ | exact editedStatus found rfl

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
    obtain ⟨row, stored, _⟩ := observes
    change CurrentRows _ (put _ issue (((world s).dispatch.issues issue).map _))
    have found : (world s).dispatch.issues issue = some row := stored
    rw [found]
    exact editedStatus found rfl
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
    all_goals
      expose_names
      exact editedStatus found rfl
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
      exact editedStatus found rfl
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

private theorem currentRowsAt (r : Runner Original) (n : Nat) :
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
  obtain ⟨row, after, stays⟩ := currentRowsAt r n key.issue old found live
  by_cases same : key = row.key key.issue
  · exact Or.inl ⟨row, after, same, stays (congrArg EscalationKey.epoch (same.symm.trans original))⟩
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

#print axioms currentOrIssueReplacement
#print axioms noReplacementKeepsCurrent

end Engine.V7.Contracts.Proofs.R9A

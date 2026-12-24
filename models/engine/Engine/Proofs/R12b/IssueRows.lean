import Engine.Contracts
import Engine.Proofs.R9.ModeEpoch

namespace Engine.V7.Proofs.R12b.IssueRows

open Engine.V6 Contracts TimedFleet

def AdmissibleStatus (r : V3.IssueRow) : Prop :=
  r.status = .todo ∨ r.status = .in_progress ∨ r.status = .testing ∨ r.status = .needs_review ∨ r.status = .retro

/-- These are run epochs and row revisions, not the independent mode epoch. -/
structure Advances (x y : V3.IssueRow) : Prop where
  revision : x.basis.revision ≤ y.basis.revision
  epoch : x.basis.epoch ≤ y.basis.epoch
  sameRevision : x.basis.revision = y.basis.revision → x.basis.epoch = y.basis.epoch
  keepsStatus : x.basis.epoch = y.basis.epoch → AdmissibleStatus x → AdmissibleStatus y

private theorem fixedRow (r : V3.IssueRow) : Advances r r :=
  ⟨Nat.le_refl _, Nat.le_refl _, fun _ => rfl, fun _ status => status⟩

private theorem advancesTrans {x y z : V3.IssueRow} (first : Advances x y) (second : Advances y z) : Advances x z := by
  refine ⟨Nat.le_trans first.revision second.revision, Nat.le_trans first.epoch second.epoch, ?_, ?_⟩
  · intro same
    have firstRevision := first.revision
    have secondRevision := second.revision
    have left : x.basis.revision = y.basis.revision := by omega
    have right : y.basis.revision = z.basis.revision := by omega
    exact (first.sameRevision left).trans (second.sameRevision right)
  · intro same status
    have firstEpoch := first.epoch
    have secondEpoch := second.epoch
    have left : x.basis.epoch = y.basis.epoch := by omega
    have right : y.basis.epoch = z.basis.epoch := by omega
    exact second.keepsStatus right (first.keepsStatus left status)

private theorem ordinaryEdit (x : V3.IssueRow) (status : IssueStatus)
    (legal : AdmissibleStatus x → AdmissibleStatus (x.edit status false)) : Advances x (x.edit status false) :=
  ⟨Nat.le_succ _, Nat.le_refl _, fun _ => rfl, fun _ => legal⟩

private theorem epochEdit (x : V3.IssueRow) (status : IssueStatus) : Advances x (x.edit status true) := by
  refine ⟨Nat.le_succ _, Nat.le_succ _, ?_, ?_⟩
  · intro same; change x.basis.revision = x.basis.revision + 1 at same; omega
  · intro same; change x.basis.epoch = x.basis.epoch + 1 at same; omega

private def StopFrame (x y : Issue) : Prop :=
  x.stopped ≠ y.stopped → x.row.basis.epoch < y.row.basis.epoch

private theorem unchangedStop {x y : Issue} (same : x.stopped = y.stopped) : StopFrame x y :=
  fun changed => (changed same).elim

private def TableAdvances (s t : Table IssueId Issue) : Prop :=
  ∀ i x, s i = some x → ∃ y, t i = some y ∧ Advances x.row y.row ∧ StopFrame x y

private theorem equalTable {s t : Table IssueId Issue} (same : t = s) : TableAdvances s t :=
  fun i x found => ⟨x, (congrFun same i).trans found, fixedRow _, unchangedStop rfl⟩

private theorem putRow {s : Table IssueId Issue} {i x y} (known : s i = some x) (forward : Advances x.row y.row)
    (stop : StopFrame x y := by exact unchangedStop rfl) :
    TableAdvances s (put s i (some y)) := by
  intro j old present
  by_cases edited : j = i
  · subst j
    have same := Option.some.inj (present.symm.trans known)
    subst old
    exact ⟨y, by simp [put], forward, stop⟩
  · exact ⟨old, by simpa [put, edited] using present, fixedRow _, unchangedStop rfl⟩

private theorem createRow {s : Table IssueId Issue} {i y} (fresh : s i = none) :
    TableAdvances s (put s i (some y)) := by
  intro j old found
  by_cases edited : j = i
  · subst j; rw [fresh] at found; cases found
  · exact ⟨old, by simpa [put, edited] using found, fixedRow _, unchangedStop rfl⟩

private theorem stopRows {s : World} {i x actor} (found : s.dispatch.issues i = some x) :
    TableAdvances s.dispatch.issues (s.stopFamily (x.key i) x actor).dispatch.issues := by
  classical
  intro j y present
  by_cases root : j = i
  · subst j
    have same := Option.some.inj (present.symm.trans found)
    subst y
    exact ⟨x.withStop (x.key i) actor, by simp [World.stopFamily, Issue.key, put], epochEdit _ _, fun _ => Nat.lt_succ_self _⟩
  · by_cases descendant : s.stopDescendant i j
    · by_cases done : y.row.status = .done
      · exact ⟨y, by simp [World.stopFamily, Issue.key, put, root, descendant, present, done], fixedRow _, unchangedStop rfl⟩
      · exact ⟨y.withStop (y.key j) actor, by simp [World.stopFamily, Issue.key, put, root, descendant, present, done],
          epochEdit _ _, fun _ => Nat.lt_succ_self _⟩
    · exact ⟨y, by simp [World.stopFamily, Issue.key, put, root, descendant, present], fixedRow _, unchangedStop rfl⟩

private theorem grantEditsBasis {old next : V3.IssueRow} {read slot grant}
    (committed : V3.grantAdmission old read slot = some (next, grant)) : next = old.edit .in_progress false := by
  unfold V3.grantAdmission at committed
  split at committed
  · exact (congrArg Prod.fst (Option.some.inj committed)).symm
  · cases committed

private theorem worldRows {s t : World} {p e} (edge : Move s p e t) :
    TableAdvances s.dispatch.issues t.dispatch.issues := by
  cases edge <;> try exact equalTable rfl
  case create => exact createRow (by assumption)
  case admit =>
    expose_names
    exact putRow current ((grantEditsBasis committed).symm ▸ ordinaryEdit x.row .in_progress (fun _ => Or.inr (Or.inl rfl)))
  case resume => exact putRow (by assumption) (ordinaryEdit _ .todo (fun _ => Or.inl rfl))
  case reparent => exact putRow (by assumption) (ordinaryEdit _ _ id)
  case recordBasis =>
    expose_names
    exact putRow existing (fixedRow x.row)
  case fenceMode =>
    expose_names
    exact putRow found (fixedRow x.row)
  case close => exact putRow (by assumption) (epochEdit _ .done)
  case stop =>
    expose_names
    subst key
    exact stopRows current

private theorem grantAnswerRows (s : Admission.State) (res : Admission.Reservation) :
    TableAdvances s.world.dispatch.issues (s.answer res).2.dispatch.issues := by
  unfold Admission.State.answer
  split
  · exact equalTable rfl
  · rename_i x found
    split
    · split
      · exact equalTable rfl
      · rename_i row grant actual
        have updated := grantEditsBasis actual
        exact putRow found (updated.symm ▸ ordinaryEdit x.row .in_progress (fun _ => Or.inr (Or.inl rfl)))
    · exact equalTable rfl

private theorem fleetRows {s t : Fleet.State} {p e} (edge : Fleet.Step s p e t) :
    TableAdvances s.engine.world.dispatch.issues t.engine.world.dispatch.issues := by
  cases edge <;> try exact equalTable rfl
  case engine => exact worldRows (V7.projectsWorldStep (by assumption))
  case admission =>
    cases ‹Admission.Step _ _ _ _› <;> try exact equalTable rfl
    case external => exact (show False from ‹Fleet.allowAdmission .external›).elim
    case worldEvent => exact (show False from ‹Fleet.allowAdmission (.world _)›).elim
    case answer =>
      expose_names
      exact grantAnswerRows s.admission r
    case stopWaiting =>
      expose_names
      exact stopRows found
  case work =>
    cases ‹WorkStep _ _ _ _› <;> first | exact equalTable rfl | contradiction | exact worldRows (by assumption)
  case terminal =>
    cases ‹TerminalStep _ _ _ _› <;> first
      | exact equalTable rfl
      | contradiction
      | exact worldRows (‹TerminalCommit _ _ _›).worldMove

private theorem timedRows {s t : TimedFleet.State} {p e} (step : TimedFleet.Step s p e t) :
    TableAdvances s.fleet.engine.world.dispatch.issues t.fleet.engine.world.dispatch.issues :=
  fleetRows (TimedFleet.projectsFleet step)

private theorem observedRows {s t : TimedFleet.State} {e} (edge : AdmissionControls.DispatchObservation s e t) :
    TableAdvances s.fleet.engine.world.dispatch.issues t.fleet.engine.world.dispatch.issues := by
  cases edge <;> first | exact equalTable rfl | exact putRow (by assumption) (ordinaryEdit _ .in_progress (fun _ => Or.inr (Or.inl rfl)))

private theorem trainRows {allow s f p e next t} (edge : NativeFinalization.StepWith allow s f p e next t) :
    TableAdvances f.fleet.engine.world.dispatch.issues t.fleet.engine.world.dispatch.issues := by
  cases edge <;> try exact equalTable rfl
  case select =>
    expose_names
    exact putRow found (fixedRow x.row)
  case approve =>
    expose_names
    exact putRow found (fixedRow x.row)
  case observeOpen =>
    expose_names
    unfold NativeFinalization.observeOpenFleet
    split
    · exact putRow found (fixedRow x.row)
    · exact equalTable rfl
  case record =>
    expose_names
    unfold NativeFinalization.recordFleet
    split
    · exact putRow found (fixedRow x.row)
    · exact equalTable rfl

private theorem dutyRows {s f z p e next t z'} (edge : NativeDuties.Step s f z p e next t z') :
    TableAdvances f.fleet.engine.world.dispatch.issues t.fleet.engine.world.dispatch.issues := by
  cases edge <;> try exact equalTable rfl
  case delivery => cases ‹NativeDuties.Duty› <;> exact equalTable rfl
  case check =>
    expose_names
    exact putRow found (fixedRow x.row)
  case finalized =>
    have recorded := ‹NativeFinalization.Step _ _ _ _ _ _›
    have frame := trainRows recorded
    exact frame

private theorem attachedRows (s : TimedFleet.State) (i : IssueId) (mode : OpaqueModeDrain.State) :
    TableAdvances s.fleet.engine.world.dispatch.issues
      (RuleRunner.reflectMode s i mode).fleet.engine.world.dispatch.issues := by
  intro j x found
  change ∃ y, put s.fleet.engine.world.dispatch.issues i
      ((s.fleet.engine.world.dispatch.issues i).map _) j = some y ∧ Advances x.row y.row ∧ StopFrame x y
  by_cases same : j = i
  · subst j
    rw [found]
    let next : Issue := { x with modeEpoch := mode.epoch, stepless := RuleRunner.modeIsA2 mode }
    exact ⟨next, by simp [put, next], fixedRow _, unchangedStop rfl⟩
  · exact ⟨x, by simpa [put, same] using found, fixedRow _, unchangedStop rfl⟩

private theorem nativeRows {s t : RuleRunner.State} {p e} (edge : RuleRunner.Step Original s p e t) :
    TableAdvances (world s).dispatch.issues (world t).dispatch.issues := by
  cases edge <;> try exact equalTable rfl
  case fleet => exact timedRows (Audit.originalStep (by assumption))
  case admission =>
    cases ‹AdmissionControls.MoveWith _ _ _ _ _› <;> first
      | exact timedRows (by assumption)
      | exact observedRows (by assumption)
      | contradiction
  case parent =>
    rcases ParentCapacityControls.originalMoves (by assumption) with native | ⟨_, obs⟩
    · exact timedRows native
    · exact observedRows obs
  case gap => cases ‹GapControls.Step _ _ _ _ _› <;> first | exact equalTable rfl | exact timedRows (by assumption)
  case acceptReady | recoverReady =>
    have receive := ‹Move _ _ (.receiveRunning _) _›
    have rows := worldRows receive
    unfold NativeTiming.acceptReady
    split <;> exact rows
  case mode => exact attachedRows _ _ _
  case workerClock =>
    expose_names
    have after := Contracts.Proofs.R9.afterWorkerClockIssueRows Original next event
    change TableAdvances _ (Original.afterWorkerClock next event).fleet.engine.world.dispatch.issues
    rw [after]
    cases move <;> exact equalTable rfl
  case workerDueSource => cases ‹WorkerDueSource.Step _ _ _ _ _ _ _›; exact equalTable rfl
  case drain =>
    cases ‹NativeDrain.Step _ _ _ _ _ _› <;> try exact equalTable rfl
    case fleet => exact timedRows (by assumption)
    case cancelWorkerReservation => cases ‹Option Nat› <;> exact equalTable rfl
    case fence | finishSwitch | abortSwitch =>
      expose_names
      exact putRow found (fixedRow x.row)
  case dutyInput =>
    cases ‹NativeDuties.DutyIntake _ _ _ _ _ _ _ _ _ _› <;> first | exact equalTable rfl | exact dutyRows (by assumption)
  case trainInput =>
    cases ‹NativeFinalization.Intake _ _ _ _ _ _› <;> first | exact equalTable rfl | exact trainRows ‹NativeFinalization.Step _ _ _ _ _ _›
  case duties => exact dutyRows (by assumption)
  case finalization => exact trainRows (by assumption)
  case eligibility =>
    rcases ‹(_ ∧ _ = _) ∨ (_ ∧ _ = _)› with ⟨_, rfl⟩ | ⟨_, rfl⟩
    · exact timedRows (Audit.originalStep (by assumption))
    · exact equalTable rfl
  case creditWrongDelivery =>
    have wrong := ‹Original.creditsWrongDelivery _ _ _›
    simp [RuleRunner.Rules.creditsWrongDelivery] at wrong

private theorem rowsAt (r : Runner Original) (n : Nat) :
    TableAdvances (world (r.state n)).dispatch.issues (world (r.state (n + 1))).dispatch.issues := by
  have valid := r.valid n
  cases sender : r.senderEvent n with
  | none =>
    rw [sender] at valid
    have rule : r.policy n = Original := by simp [Runner.policy]
    have actual : RuleRunner.Step (r.policy n) (r.state n) (r.owner n) (r.event n) (r.state (n + 1)) := valid.1
    rw [rule] at actual
    exact nativeRows actual
  | some _ =>
    rw [sender] at valid
    rw [valid.2.1.1]
    exact equalTable rfl

/-- An existing issue row cannot disappear or go back to a prior run epoch
or revision. Leaving the admission statuses takes a different run epoch. -/
theorem originalIssueRowAdvances (r : Runner Original) {n m i x} (later : n ≤ m)
    (found : (world (r.state n)).dispatch.issues i = some x) :
    ∃ y, (world (r.state m)).dispatch.issues i = some y ∧ Advances x.row y.row := by
  obtain ⟨k, rfl⟩ := Nat.exists_eq_add_of_le later
  clear later
  induction k with
  | zero => exact ⟨x, found, fixedRow _⟩
  | succ k prior =>
    obtain ⟨y, stored, progress⟩ := prior
    obtain ⟨z, current, edited, _⟩ := rowsAt r (n + k) i y stored
    exact ⟨z, current, advancesTrans progress edited⟩

theorem originalFreshStopAdvancesEpoch (r : Runner Original) (n i : Nat) {x y : Issue}
    (before : (world (r.state n)).dispatch.issues i = some x)
    (after : (world (r.state (n + 1))).dispatch.issues i = some y)
    (changed : x.stopped ≠ y.stopped) : x.row.basis.epoch < y.row.basis.epoch := by
  obtain ⟨next, seen, _, stop⟩ := rowsAt r n i x before
  have same := Option.some.inj (seen.symm.trans after)
  subst next
  exact stop changed

#print axioms originalFreshStopAdvancesEpoch
#print axioms originalIssueRowAdvances

end Engine.V7.Proofs.R12b.IssueRows

import Engine.Contracts

namespace Engine.V7.Contracts.Proofs.Outbox

open Engine.V6 TimedFleet

/-- Keeping a revision keeps the entire operational row; an edit advances it
strictly. Close evidence and native-mode metadata are not part of this row. -/
def RowAdvance (old new : Issue) : Prop :=
  old.row = new.row ∨ old.row.basis.revision < new.row.basis.revision

def IssueBasisFrame (s t : World) : Prop :=
  ∀ i old, s.dispatch.issues i = some old → ∃ new, t.dispatch.issues i = some new ∧ RowAdvance old new

theorem RowAdvance.trans {a b c : Issue} (ab : RowAdvance a b) (bc : RowAdvance b c) : RowAdvance a c := by
  rcases ab with sameAB | newerAB <;> rcases bc with sameBC | newerBC
  · exact Or.inl (sameAB.trans sameBC)
  · exact Or.inr (by rwa [sameAB])
  · exact Or.inr (by rwa [← sameBC])
  · exact Or.inr (Nat.lt_trans newerAB newerBC)

private def IssueClockFrame (s t : World) : Prop :=
  ∀ i old, s.dispatch.issues i = some old →
    ∃ new, t.dispatch.issues i = some new ∧ RowAdvance old new ∧ old.row.basis.epoch ≤ new.row.basis.epoch

private theorem IssueClockFrame.revisions {s t : World} (frame : IssueClockFrame s t) : IssueBasisFrame s t := by
  intro i old found
  obtain ⟨new, stored, revision, _⟩ := frame i old found
  exact ⟨new, stored, revision⟩

private theorem issueTableUnchanged {s t : World} (same : t.dispatch.issues = s.dispatch.issues) : IssueClockFrame s t :=
  fun i old found => ⟨old, (congrFun same i).trans found, Or.inl rfl, Nat.le_refl _⟩

private theorem issuePutAdvances {s t : World} {i : IssueId} {before after : Issue}
    (found : s.dispatch.issues i = some before)
    (putRow : t.dispatch.issues = put s.dispatch.issues i (some after))
    (advances : RowAdvance before after)
    (epoch : before.row.basis.epoch ≤ after.row.basis.epoch := by
      first | exact Nat.le_refl _ | exact Nat.le_succ _) : IssueClockFrame s t := by
  intro j old stored
  rw [putRow]
  by_cases owns : j = i
  · subst j
    have equal := Option.some.inj (found.symm.trans stored)
    subst old
    exact ⟨after, by simp [put], advances, epoch⟩
  · exact ⟨old, by simpa only [put, ite_eq_right owns] using stored, Or.inl rfl, Nat.le_refl _⟩

private theorem issueCreateKeepsOtherRows {s t : World} {i : IssueId} {after : Issue}
    (absent : s.dispatch.issues i = none)
    (putRow : t.dispatch.issues = put s.dispatch.issues i (some after)) : IssueClockFrame s t := by
  intro j old stored
  have other : j ≠ i := by
    rintro rfl
    rw [absent] at stored
    cases stored
  exact ⟨old, by rwa [putRow, put, ite_eq_right other], Or.inl rfl, Nat.le_refl _⟩

private theorem grantAdvancesRow {row after : V3.IssueRow} {read : V3.Basis} {grant : V3.Grant}
    (granted : V3.grantAdmission row read true = some (after, grant)) :
    row.basis.revision < after.basis.revision ∧ row.basis.epoch ≤ after.basis.epoch := by
  unfold V3.grantAdmission at granted
  split at granted
  · cases granted
    exact ⟨Nat.lt_succ_self _, Nat.le_refl _⟩
  · cases granted

private theorem stopFamilyAdvancesClocks (s : World) (key : EscalationKey) (row : Issue) (actor : StopActor)
    (parent : s.dispatch.issues key.issue = some row) : IssueClockFrame s (s.stopFamily key row actor) := by
  intro i old found
  by_cases root : i = key.issue
  · subst i
    have equal := Option.some.inj (parent.symm.trans found)
    subst old
    exact ⟨row.withStop key actor, by simp [World.stopFamily, put], Or.inr (Nat.lt_succ_self _), Nat.le_succ _⟩
  · by_cases affected : s.stopDescendant key.issue i
    · by_cases done : old.row.status = .done
      · exact ⟨old, by simp [World.stopFamily, put, root, affected, found, done], Or.inl rfl, Nat.le_refl _⟩
      · exact ⟨old.withStop (old.key i) actor, by simp [World.stopFamily, put, root, affected, found, done],
          Or.inr (Nat.lt_succ_self _), Nat.le_succ _⟩
    · exact ⟨old, by simp [World.stopFamily, put, root, affected, found], Or.inl rfl, Nat.le_refl _⟩

theorem stopFamilyAdvancesBasis (s : World) (key : EscalationKey) (row : Issue) (actor : StopActor)
    (parent : s.dispatch.issues key.issue = some row) : IssueBasisFrame s (s.stopFamily key row actor) :=
  (stopFamilyAdvancesClocks s key row actor parent).revisions

private theorem worldStepAdvancesClocks {s t : World} {p e} (move : Move s p e t) : IssueClockFrame s t := by
  cases move <;> try exact issueTableUnchanged rfl
  case create => exact issueCreateKeepsOtherRows (by assumption) rfl
  case admit =>
    have clocks := grantAdvancesRow ‹V3.grantAdmission _ _ true = some _›
    exact issuePutAdvances (by assumption) rfl (Or.inr clocks.1) clocks.2
  case resume => exact issuePutAdvances (by assumption) rfl (Or.inr (Nat.lt_succ_self _))
  case reparent => exact issuePutAdvances (by assumption) rfl (Or.inr (Nat.lt_succ_self _))
  case recordBasis =>
    expose_names
    exact issuePutAdvances existing rfl (Or.inl rfl)
  case close => exact issuePutAdvances (by assumption) rfl (Or.inr (Nat.lt_succ_self _))
  case stop =>
    expose_names
    have seen : s.dispatch.issues key.issue = some x := by rw [epoch]; exact current
    exact stopFamilyAdvancesClocks s key x actor seen
  case fenceMode =>
    expose_names
    exact issuePutAdvances found rfl (Or.inl rfl)

theorem worldStepAdvancesBasis {s t : World} {p e} (move : Move s p e t) : IssueBasisFrame s t :=
  (worldStepAdvancesClocks move).revisions

private theorem engineStepAdvancesBasis {s t : V7.State} {p e} (move : V7.Step s p e t) :
    IssueClockFrame s.world t.world := by
  cases move <;> try exact issueTableUnchanged rfl
  case engine => exact worldStepAdvancesClocks (by assumption)
  case stopForChild =>
    expose_names
    exact stopFamilyAdvancesClocks _ _ _ _ found

private theorem admissionStepAdvancesBasis {s t : Admission.State} {p e}
    (move : Admission.Step s p e t) (allowed : Fleet.allowAdmission e) : IssueClockFrame s.world t.world := by
  cases move <;> try exact issueTableUnchanged rfl
  case stopWaiting => exact stopFamilyAdvancesClocks _ _ _ _ (by assumption)
  case answer =>
    unfold Admission.State.answer
    split <;> try exact issueTableUnchanged rfl
    split <;> try exact issueTableUnchanged rfl
    split <;> try exact issueTableUnchanged rfl
    have clocks := grantAdvancesRow ‹V3.grantAdmission _ _ true = some _›
    exact issuePutAdvances (by assumption) rfl (Or.inr clocks.1) clocks.2
  all_goals exact allowed.elim

private theorem terminalCommitAdvancesBasis {s t : World} {req : TerminalRequest} (commit : TerminalCommit req s t) :
    IssueClockFrame s t := by
  cases commit
  case close => exact issuePutAdvances (by assumption) rfl (Or.inr (Nat.lt_succ_self _))
  case stop => exact stopFamilyAdvancesClocks _ _ _ _ (by assumption)

private theorem fleetStepAdvancesBasis {s t : Fleet.State} {p e} (move : Fleet.Step s p e t) :
    IssueClockFrame s.engine.world t.engine.world := by
  cases move <;> try exact issueTableUnchanged rfl
  case engine => exact engineStepAdvancesBasis (by assumption)
  case admission => exact admissionStepAdvancesBasis (by assumption) (by assumption)
  case work =>
    cases ‹WorkStep _ _ _ _› <;> try exact issueTableUnchanged rfl
    case execute => exact worldStepAdvancesClocks (by assumption)
    all_goals expose_names; exact (show False from allowed).elim
  case terminal =>
    cases ‹TerminalStep _ _ _ _› <;> try exact issueTableUnchanged rfl
    case accept => exact terminalCommitAdvancesBasis (by assumption)
    all_goals expose_names; exact (show False from allowed).elim

private theorem timedStepAdvancesBasis {s t : TimedFleet.State} {p event} (move : TimedFleet.Step s p event t) :
    IssueClockFrame (NativeDrain.world s) (NativeDrain.world t) :=
  fleetStepAdvancesBasis (TimedFleet.projectsFleet move)

private theorem observedBasis {s t : TimedFleet.State} {event}
    (move : AdmissionControls.DispatchObservation s event t) :
    IssueClockFrame (NativeDrain.world s) (NativeDrain.world t) := by
  cases move <;> try exact issueTableUnchanged rfl
  exact issuePutAdvances (by assumption) rfl (Or.inr (Nat.lt_succ_self _))

private theorem readyBasis {s : TimedFleet.State} {id ticket w}
    (ready : Move (NativeDrain.world s) .daemon (.receiveRunning id) w) :
    IssueClockFrame (NativeDrain.world s) (NativeDrain.world (NativeTiming.acceptReady s id ticket w)) := by
  cases ready
  unfold NativeTiming.acceptReady
  split <;> exact issueTableUnchanged rfl

private theorem trainBasis {flag s t f next p e} (move : NativeFinalization.StepWith flag s f p e t next) :
    IssueClockFrame (NativeDrain.world f) (NativeDrain.world next) := by
  cases move <;> try exact issueTableUnchanged rfl
  case select =>
    expose_names
    exact issuePutAdvances found rfl (Or.inl rfl)
  case approve =>
    expose_names
    exact issuePutAdvances found rfl (Or.inl rfl)
  case observeOpen =>
    unfold NativeFinalization.observeOpenFleet
    split
    · expose_names
      exact issuePutAdvances found rfl (Or.inl rfl)
    · exact issueTableUnchanged rfl
  case record =>
    unfold NativeFinalization.recordFleet
    split
    · expose_names
      exact issuePutAdvances found rfl (Or.inl rfl)
    · exact issueTableUnchanged rfl

private theorem attachedBasis (f : TimedFleet.State) (issue : IssueId) (next : OpaqueModeDrain.State)
    (old : OpaqueModeDrain.State) (observes : RuleRunner.observeMode f issue old) :
    IssueClockFrame (NativeDrain.world f) (NativeDrain.world (RuleRunner.reflectMode f issue next)) := by
  obtain ⟨row, found, _, _⟩ := observes
  change (NativeDrain.world f).dispatch.issues issue = some row at found
  apply issuePutAdvances (after := { row with modeEpoch := next.epoch, stepless := RuleRunner.modeIsA2 next })
    found _ (Or.inl rfl)
  change put (NativeDrain.world f).dispatch.issues issue ((NativeDrain.world f).dispatch.issues issue |>.map _) = _
  rw [found]
  rfl

private theorem drainBasis {s t : NativeDrain.State} {f g p e owner}
    (move : NativeDrain.Step s f p e t g) (scopedIssue : e.cutoverIssue = some owner) :
    IssueClockFrame (NativeDrain.world f) (NativeDrain.world g) := by
  cases move <;> try exact issueTableUnchanged rfl
  case fleet => cases scopedIssue
  case cancelWorkerReservation =>
    expose_names
    cases successor <;> exact issueTableUnchanged rfl
  all_goals
    expose_names
    exact issuePutAdvances found rfl (Or.inl rfl)

private theorem nativeStepAdvancesClocks {s t : RuleRunner.State} {p e} (move : RuleRunner.Step Original s p e t) :
    IssueClockFrame (world s) (world t) := by
  cases move <;> try exact issueTableUnchanged rfl
  case fleet => exact timedStepAdvancesBasis (Audit.originalStep (by assumption))
  case mode => exact attachedBasis _ _ _ _ (by assumption)
  case admission =>
    cases ‹AdmissionControls.MoveWith _ _ _ _ _› <;> first
    | exact timedStepAdvancesBasis (by assumption)
    | exact observedBasis (by assumption)
    | contradiction
  case gap =>
    cases ‹GapControls.Step _ _ _ _ _› <;> first
    | exact issueTableUnchanged rfl
    | exact timedStepAdvancesBasis (by assumption)
    | contradiction
  case parent =>
    rcases ParentCapacityControls.originalMoves (by assumption) with actual | ⟨_, observed⟩
    · exact timedStepAdvancesBasis actual
    · exact observedBasis observed
  case acceptReady => exact readyBasis (by assumption)
  case recoverReady => exact readyBasis (by assumption)
  case workerClock =>
    cases ‹NativeWorker.Step _ _ _ _ _ _ _ _ _› <;> exact issueTableUnchanged rfl
  case workerDueSource =>
    cases ‹WorkerDueSource.Step _ _ _ _ _ _ _› <;> exact issueTableUnchanged rfl
  case drain => exact drainBasis (by assumption) (by assumption)
  case dutyInput =>
    cases ‹NativeDuties.DutyIntake _ _ _ _ _ _ _ _ _ _› <;> try exact issueTableUnchanged rfl
    cases ‹NativeDuties.Step _ _ _ _ _ _ _ _›
    cases ‹NativeDuties.Duty› <;> exact issueTableUnchanged rfl
  case trainInput =>
    rcases (‹NativeFinalization.Intake _ _ _ _ _ _›).effectOrUnchanged with actual | ⟨_, rfl⟩
    · exact trainBasis actual
    · exact issueTableUnchanged rfl
  case duties =>
    cases ‹NativeDuties.Step _ _ _ _ _ _ _ _› <;> try exact issueTableUnchanged rfl
    case delivery => contradiction
    case check =>
      expose_names
      exact issuePutAdvances found rfl (Or.inl rfl)
    case finalized =>
      expose_names
      intro i x found
      exact trainBasis recorded i x found
  case finalization => exact trainBasis (by assumption)
  case creditWrongDelivery => expose_names; simp [RuleRunner.Rules.creditsWrongDelivery] at fault
  case eligibility =>
    expose_names
    rcases applied with ⟨_, rfl⟩ | ⟨_, rfl⟩
    · exact timedStepAdvancesBasis (Audit.originalStep publish)
    · exact issueTableUnchanged rfl

theorem nativeStepAdvancesBasis {s t : RuleRunner.State} {p e} (move : RuleRunner.Step Original s p e t) :
    IssueBasisFrame (world s) (world t) :=
  (nativeStepAdvancesClocks move).revisions

private theorem stepAdvancesClocks (r : Runner Original) (n : Nat) : IssueClockFrame (world (r.state n)) (world (r.state (n+1))) := by
  cases sender : r.senderEvent n with
  | some action => rw [((r.senderMoveAt n action).mp sender).2.1]; exact issueTableUnchanged rfl
  | none =>
    have actual := r.valid n
    rw [sender] at actual
    exact nativeStepAdvancesClocks (by simpa only [Runner.policy, ite_self] using actual.1)

theorem stepAdvancesBasis (r : Runner Original) (n : Nat) : IssueBasisFrame (world (r.state n)) (world (r.state (n+1))) :=
  (stepAdvancesClocks r n).revisions

/-- Later cuts retain the issue row and never reuse an older run epoch.
This is distinct from the mode epoch and the issue revision. -/
theorem issueRunEpochAdvances (r : Runner Original) (n i : Nat) (x : Issue)
    (found : (world (r.state n)).dispatch.issues i = some x) :
    ∀ m ≥ n, ∃ y, (world (r.state m)).dispatch.issues i = some y ∧ x.row.basis.epoch ≤ y.row.basis.epoch := by
  intro m later
  obtain ⟨k, rfl⟩ := Nat.exists_eq_add_of_le later
  clear later
  induction k with
  | zero => exact ⟨x, found, Nat.le_refl _⟩
  | succ k prior =>
    obtain ⟨y, known, first⟩ := prior
    obtain ⟨z, stored, _, next⟩ := stepAdvancesClocks r (n+k) i y known
    exact ⟨z, stored, Nat.le_trans first next⟩

#print axioms issueRunEpochAdvances

theorem issueBasisAdvances (r : Runner Original) (n i : Nat) (x : Issue)
    (found : (world (r.state n)).dispatch.issues i = some x) :
    ∀ m ≥ n, ∃ y, (world (r.state m)).dispatch.issues i = some y ∧ RowAdvance x y := by
  intro m later
  obtain ⟨k, rfl⟩ := Nat.exists_eq_add_of_le later
  clear later
  induction k with
  | zero => exact ⟨x, found, Or.inl rfl⟩
  | succ k prior =>
    obtain ⟨y, known, first⟩ := prior
    obtain ⟨z, stored, next⟩ := stepAdvancesBasis r (n+k) i y known
    exact ⟨z, stored, first.trans next⟩

theorem issueRowWasFrozen (r : Runner Original) {n m k i : Nat} {x y : Issue}
    (old : (world (r.state n)).dispatch.issues i = some x)
    (current : (world (r.state m)).dispatch.issues i = some y)
    (same : y.row.basis.revision = x.row.basis.revision) (afterOld : n ≤ k) (beforeCurrent : k ≤ m) :
    ∃ middle, (world (r.state k)).dispatch.issues i = some middle ∧ middle.row = x.row := by
  obtain ⟨middle, found, before⟩ := issueBasisAdvances r n i x old k afterOld
  obtain ⟨last, stored, after⟩ := issueBasisAdvances r k i middle found m beforeCurrent
  have equal := Option.some.inj (current.symm.trans stored)
  subst last
  rcases before with stable | advanced
  · exact ⟨middle, found, stable.symm⟩
  · rcases after with stable | advancedAgain
    · rw [← stable] at same
      omega
    · omega

#print axioms nativeStepAdvancesBasis
#print axioms issueBasisAdvances
#print axioms issueRowWasFrozen
#print axioms stopFamilyAdvancesBasis
#print axioms worldStepAdvancesBasis

end Engine.V7.Contracts.Proofs.Outbox

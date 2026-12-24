import Engine.Contracts

namespace Engine.V7.Contracts.Proofs.R9ARecovery

open Engine.V6 TimedFleet

private def Footprint (epoch : Nat) (row : Issue) : Prop :=
  epoch < row.row.basis.epoch ∨ epoch = row.row.basis.epoch ∧ row.active

private def RetainsRun (before after : World) : Prop :=
  ∀ issue epoch row, before.dispatch.issues issue = some row → Footprint epoch row →
    ∃ next, after.dispatch.issues issue = some next ∧ Footprint epoch next ∧ next.custody = row.custody

private theorem unchanged {before after : World} (same : after.dispatch.issues = before.dispatch.issues) :
    RetainsRun before after := fun issue _ row found footprint => ⟨row, (congrFun same issue).trans found, footprint, rfl⟩

private theorem updated {s t : World} {i : IssueId} {old new : Issue}
    (known : s.dispatch.issues i = some old)
    (table : t.dispatch.issues = put s.dispatch.issues i (some new))
    (safe : ∀ epoch, Footprint epoch old → Footprint epoch new)
    (custody : new.custody = old.custody := by rfl) : RetainsRun s t := by
  intro issue epoch row found footprint
  by_cases same : issue = i
  · subst issue
    have exactRow := Option.some.inj (found.symm.trans known)
    subst row
    exact ⟨new, by simp [table, put], safe epoch footprint, custody⟩
  · exact ⟨row, by simp [table, put, same, found], footprint, rfl⟩

private theorem sameShape {old new : Issue} {epoch : Nat}
    (sameEpoch : new.row.basis.epoch = old.row.basis.epoch) (sameStatus : new.row.status = old.row.status)
    (known : Footprint epoch old) : Footprint epoch new := by
  simpa only [Footprint, Issue.active, sameEpoch, sameStatus] using known

private theorem advance {old new : Issue} {epoch : Nat}
    (later : old.row.basis.epoch < new.row.basis.epoch) (known : Footprint epoch old) : Footprint epoch new := by
  refine Or.inl (Nat.lt_of_le_of_lt ?_ later)
  rcases known with old | ⟨same, _⟩
  · exact Nat.le_of_lt old
  · exact Nat.le_of_eq same

private theorem grantPreserves {row : Issue} {after : V3.IssueRow} {read : V3.Basis} {grant : V3.Grant}
    (granted : V3.grantAdmission row.row read true = some (after, grant)) :
    ∀ epoch, Footprint epoch row → Footprint epoch { row with row := after } := by
  unfold V3.grantAdmission at granted
  split at granted
  · cases granted
    intro epoch old
    rcases old with past | ⟨same, _⟩
    · exact Or.inl past
    · exact Or.inr ⟨same, Or.inl rfl⟩
  · cases granted

private theorem stopPreserves {s : World} {key : EscalationKey} {row : Issue} {actor : StopActor}
    (foundRoot : s.dispatch.issues key.issue = some row) : RetainsRun s (s.stopFamily key row actor) := by
  intro i epoch x found prior
  by_cases root : i = key.issue
  · subst i
    have same := Option.some.inj (found.symm.trans foundRoot)
    subst x
    refine ⟨row.withStop key actor, by simp [World.stopFamily, put], ?_, rfl⟩
    exact advance (Nat.lt_succ_self _) prior
  · by_cases child : s.stopDescendant key.issue i = true
    · by_cases done : x.row.status = .done
      · exact ⟨x, by simp [World.stopFamily, put, root, child, found, done], prior, rfl⟩
      · exact ⟨x.withStop (x.key i) actor, by simp [World.stopFamily, put, root, child, found, done],
          advance (Nat.lt_succ_self _) prior, rfl⟩
    · exact ⟨x, by simp [World.stopFamily, put, root, child, found], prior, rfl⟩

private theorem coreRetains {s t : World} {p event} (move : Move s p event t) : RetainsRun s t := by
  cases move <;> try exact unchanged rfl
  case create =>
    expose_names
    intro j epoch x found prior
    by_cases same : j = i
    · subst j
      rw [new] at found
      cases found
    · exact ⟨x, by simp [Dispatch.createIssue, put, same, found], prior, rfl⟩
  case admit => exact updated (by assumption) rfl (grantPreserves (by assumption))
  case resume =>
    expose_names
    refine updated found rfl ?_
    intro epoch prior
    rcases prior with older | ⟨_, live⟩
    · exact Or.inl older
    · simp [Issue.active, stopped] at live
  case reparent => expose_names; exact updated (old := x) found rfl (fun _ => sameShape rfl rfl)
  case recordBasis => expose_names; exact updated (old := x) existing rfl (fun _ => sameShape rfl rfl)
  case close => exact updated (by assumption) rfl (fun _ => advance (Nat.lt_succ_self _))
  case stop =>
    expose_names
    exact stopPreserves (epoch.symm ▸ current)
  case fenceMode => expose_names; exact updated (old := x) found rfl (fun _ => sameShape rfl rfl)

private theorem engineRetains {s t : Engine.V7.State} {p event} (move : Engine.V7.Step s p event t) :
    RetainsRun s.world t.world := by
  cases move <;> try exact unchanged rfl
  case engine => exact coreRetains (by assumption)
  case stopForChild => exact stopPreserves (by assumption)

private theorem admissionAnswerRetains (s : Admission.State) (req : Admission.Reservation) :
    RetainsRun s.world (s.answer req).2 := by
  unfold Admission.State.answer
  split <;> try exact unchanged rfl
  split <;> try exact unchanged rfl
  split <;> first | exact unchanged rfl | exact updated (by assumption) rfl (grantPreserves (by assumption))

private theorem fleetRetains {s t : Fleet.State} {p event} (move : Fleet.Step s p event t) :
    RetainsRun s.engine.world t.engine.world := by
  cases move <;> try exact unchanged rfl
  case engine => exact engineRetains (by assumption)
  case admission =>
    cases ‹Admission.Step _ _ _ _› <;> first
    | exact unchanged rfl
    | (expose_names; exact admissionAnswerRetains s.admission r)
    | exact coreRetains (by assumption)
    | exact stopPreserves (by assumption)
    | contradiction
  case work =>
    cases ‹WorkStep _ _ _ _› <;> first
    | exact unchanged rfl
    | exact coreRetains (by assumption)
    | exact engineRetains (by assumption)
    | contradiction
  case terminal =>
    cases ‹TerminalStep _ _ _ _› <;> first
    | exact unchanged rfl
    | exact coreRetains (TerminalCommit.worldMove (by assumption))
    | exact engineRetains (by assumption)
    | contradiction

private theorem timedRetains {s t : TimedFleet.State} {p event} (move : TimedFleet.Step s p event t) :
    RetainsRun (NativeDuties.world s) (NativeDuties.world t) := fleetRetains (projectsFleet move)

private theorem observedRetains {s t : TimedFleet.State} {event}
    (move : AdmissionControls.DispatchObservation s event t) : RetainsRun (NativeDuties.world s) (NativeDuties.world t) := by
  cases move <;> try exact unchanged rfl
  expose_names
  exact updated (old := x) found rfl (fun _ before => before.imp id fun ⟨same, _⟩ => ⟨same, Or.inl rfl⟩)

private theorem finalizedRetains {flag s t f g p event}
    (move : NativeFinalization.StepWith flag s f p event t g) : RetainsRun (NativeDuties.world f) (NativeDuties.world g) := by
  cases move <;> try exact unchanged rfl
  case select => expose_names; exact updated (old := x) found rfl (fun _ => sameShape rfl rfl)
  case approve => expose_names; exact updated (old := x) found rfl (fun _ => sameShape rfl rfl)
  case observeOpen =>
    unfold NativeFinalization.observeOpenFleet
    split
    · expose_names; exact updated (old := x) found rfl (fun _ => sameShape rfl rfl)
    · exact unchanged rfl
  case record =>
    unfold NativeFinalization.recordFleet
    split
    · expose_names; exact updated (old := x) found rfl (fun _ => sameShape rfl rfl)
    · exact unchanged rfl

private theorem dutyRetains {s t f g z z' p event}
    (move : NativeDuties.Step s f z p event t g z') : RetainsRun (NativeDuties.world f) (NativeDuties.world g) := by
  cases move <;> try exact unchanged rfl
  case delivery => cases ‹NativeDuties.Duty› <;> exact unchanged rfl
  case check => expose_names; exact updated (old := x) found rfl (fun _ => sameShape rfl rfl)
  case finalized =>
    have original := finalizedRetains (‹NativeFinalization.Step _ _ _ _ _ _›)
    exact original

private theorem intakeRetains {fault s t f g z z' p duty attempt}
    (move : NativeDuties.DutyIntake fault s f z p duty attempt t g z') :
    RetainsRun (NativeDuties.world f) (NativeDuties.world g) := by
  cases move <;> first | exact unchanged rfl | exact dutyRetains (by assumption)

private theorem trainRetains {s t f g p event}
    (move : NativeFinalization.Intake s f p event t g) : RetainsRun (NativeDuties.world f) (NativeDuties.world g) := by
  rcases move.effectOrUnchanged with accepted | ⟨_, same⟩
  · exact finalizedRetains accepted
  · rw [same]
    exact unchanged rfl

private theorem attachedRetains (f : TimedFleet.State) (i : IssueId) (mode : OpaqueModeDrain.State) :
    RetainsRun (NativeDuties.world f) (NativeDuties.world (RuleRunner.reflectMode f i mode)) := by
  intro issue epoch row found known
  change ∃ x, put (NativeDuties.world f).dispatch.issues i
    (((NativeDuties.world f).dispatch.issues i).map (fun row =>
      { row with modeEpoch := mode.epoch, stepless := RuleRunner.modeIsA2 mode })) issue = some x ∧
        Footprint epoch x ∧ x.custody = row.custody
  by_cases same : issue = i
  · subst issue
    exact ⟨{ row with modeEpoch := mode.epoch, stepless := RuleRunner.modeIsA2 mode },
      by simp [put, found], sameShape rfl rfl known, rfl⟩
  · exact ⟨row, by simp [put, same, found], known, rfl⟩

private theorem drainRetains {s t f g p event} (move : NativeDrain.Step s f p event t g) :
    RetainsRun (NativeDuties.world f) (NativeDuties.world g) := by
  cases move <;> first
  | exact unchanged rfl
  | exact timedRetains (by assumption)
  | (cases ‹Option Nat› <;> exact unchanged rfl)
  | (expose_names; exact updated (old := x) found rfl (fun _ => sameShape rfl rfl))

private theorem runnerRetains {s t : RuleRunner.State} {p event}
    (move : RuleRunner.Step Original s p event t) : RetainsRun (world s) (world t) := by
  cases move <;> try exact unchanged rfl
  case fleet => exact timedRetains (Audit.originalStep (by assumption))
  case admission =>
    cases ‹AdmissionControls.MoveWith _ _ _ _ _› <;> first
    | exact timedRetains (by assumption)
    | exact observedRetains (by assumption)
    | contradiction
  case gap =>
    cases ‹GapControls.Step _ _ _ _ _› <;> first
    | exact unchanged rfl
    | exact timedRetains (by assumption)
    | contradiction
  case parent =>
    rcases ParentCapacityControls.originalMoves ‹ParentCapacityControls.MoveWith _ _ _ _ _› with native | ⟨_, observed⟩
    · exact timedRetains native
    · exact observedRetains observed
  case mode => exact attachedRetains _ _ _
  case acceptReady =>
    cases ‹Move _ .daemon (.receiveRunning _) _›
    simp only [world, NativeTiming.acceptReady]
    split <;> exact unchanged rfl
  case recoverReady =>
    cases ‹Move _ .daemon (.receiveRunning _) _›
    simp only [world, NativeTiming.acceptReady]
    split <;> exact unchanged rfl
  case workerClock =>
    cases ‹NativeWorker.Step _ _ _ _ _ _ _ _ _› <;>
      simp only [RuleRunner.Rules.afterWorkerClock] <;> exact unchanged rfl
  case workerDueSource => cases ‹WorkerDueSource.Step _ _ _ _ _ _ _› <;> exact unchanged rfl
  case drain => exact drainRetains (by assumption)
  case dutyInput => exact intakeRetains (by assumption)
  case trainInput => exact trainRetains (by assumption)
  case duties => exact dutyRetains (by assumption)
  case finalization => exact finalizedRetains (by assumption)
  case eligibility =>
    rcases ‹(_ ∧ _) ∨ (_ ∧ _)› with ⟨_, rfl⟩ | ⟨_, rfl⟩
    · exact timedRetains (Audit.originalStep (by assumption))
    · exact unchanged rfl
  case creditWrongDelivery => simp [RuleRunner.Rules.creditsWrongDelivery] at *

private theorem retainsAt (r : Runner Original) (n : Nat) : RetainsRun (world (r.state n)) (world (r.state (n+1))) := by
  have valid := r.valid n
  cases tag : r.senderEvent n with
  | none =>
    rw [tag] at valid
    have step : RuleRunner.Step (r.policy n) (r.state n) (r.owner n) (r.event n) (r.state (n+1)) := valid.1
    have original : r.policy n = Original := by simp [Runner.policy]
    rw [original] at step
    exact runnerRetains step
  | some action =>
    rw [((r.senderMoveAt n action).mp tag).2.1]
    exact unchanged rfl

private theorem issueFootprintPersists (r : Runner Original) (n m issue epoch : Nat)
    (later : n ≤ m) (initial : Issue)
    (known : (world (r.state n)).dispatch.issues issue = some initial) (valid : Footprint epoch initial) :
    ∃ row, (world (r.state m)).dispatch.issues issue = some row ∧ Footprint epoch row ∧ row.custody = initial.custody := by
  obtain ⟨k, rfl⟩ := Nat.exists_eq_add_of_le later
  clear later
  induction k with
  | zero => exact ⟨initial, known, valid, rfl⟩
  | succ k previous =>
    obtain ⟨row, before, footprint, custody⟩ := previous
    obtain ⟨next, after, still, kept⟩ := retainsAt r (n+k) issue epoch row before footprint
    exact ⟨next, after, still, kept.trans custody⟩

/-- Issue lifecycle and mode writes preserve the issue's custody. -/
theorem currentIssueCustodyPersists (r : Runner Original) (n m issue : Nat) (later : n ≤ m) (initial : Issue)
    (known : (world (r.state n)).dispatch.issues issue = some initial) (active : initial.active) :
    ∃ row, (world (r.state m)).dispatch.issues issue = some row ∧ row.custody = initial.custody := by
  obtain ⟨row, found, _, custody⟩ :=
    issueFootprintPersists r n m issue initial.row.basis.epoch later initial known (Or.inr ⟨rfl, active⟩)
  exact ⟨row, found, custody⟩

#print axioms currentIssueCustodyPersists

/-- A previously current run remains current until a real epoch change. Row
or mode edits alone do not cause a spurious run replacement. -/
theorem currentRunHasCurrentOrReplacement (r : Runner Original) (n m : Nat) (key : EscalationKey)
    (later : n ≤ m) (current : (timed (r.state n)).current key) :
    (timed (r.state m)).current key ∨ IssueReplaced r m key := by
  obtain ⟨x, found, same, active⟩ := current
  have exactEpoch : key.epoch = x.row.basis.epoch := congrArg EscalationKey.epoch same
  have initial : Footprint key.epoch x := Or.inr ⟨exactEpoch, active⟩
  obtain ⟨row, stored, footprint, _⟩ := issueFootprintPersists r n m key.issue key.epoch later x found initial
  rcases footprint with old | ⟨epoch, live⟩
  · exact Or.inr ⟨row, stored, Or.inr (Or.inr fun keys => (Nat.ne_of_lt old) (congrArg EscalationKey.epoch keys))⟩
  · have same : key = row.key key.issue := by cases key; cases epoch; rfl
    exact Or.inl ⟨row, stored, same, live⟩

#print axioms currentRunHasCurrentOrReplacement

/-- Reading the same run epoch after an actual active sample proves the
run still has an active issue, not merely that its numeric row exists. -/
theorem currentAtSameLaterKey (r : Runner Original) (n m : Nat) (key : EscalationKey)
    (later : n ≤ m) (current : (timed (r.state n)).current key) (observed : Issue)
    (present : (world (r.state m)).dispatch.issues key.issue = some observed)
    (scope : observed.key key.issue = key) : (timed (r.state m)).current key := by
  obtain ⟨initial, known, initialKey, active⟩ := current
  obtain ⟨row, found, footprint, _⟩ := issueFootprintPersists r n m key.issue key.epoch later initial known
    (Or.inr ⟨congrArg EscalationKey.epoch initialKey, active⟩)
  have same := Option.some.inj (found.symm.trans present)
  subst row
  rcases footprint with newer | ⟨_, live⟩
  · exact (Nat.ne_of_lt newer (congrArg EscalationKey.epoch scope).symm).elim
  · exact ⟨observed, present, scope.symm, live⟩

#print axioms currentAtSameLaterKey

end Engine.V7.Contracts.Proofs.R9ARecovery

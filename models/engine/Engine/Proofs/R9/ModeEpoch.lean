import Engine.Contracts

namespace Engine.V7.Contracts.Proofs.R9

open Engine.V6 TimedFleet

private def EpochFrame (s t : TimedFleet.State) : Prop :=
  ∀ issue x, s.fleet.engine.world.dispatch.issues issue = some x →
    ∃ y, t.fleet.engine.world.dispatch.issues issue = some y ∧ x.modeEpoch ≤ y.modeEpoch

private theorem epochFrameEq {s t : TimedFleet.State}
    (same : t.fleet.engine.world.dispatch.issues = s.fleet.engine.world.dispatch.issues) : EpochFrame s t :=
  fun i x found => ⟨x, (congrFun same i).trans found, Nat.le_refl _⟩

private theorem putAdvances {s t : TimedFleet.State} {i : IssueId} {x y : Issue}
    (old : s.fleet.engine.world.dispatch.issues i = some x)
    (updated : t.fleet.engine.world.dispatch.issues = put s.fleet.engine.world.dispatch.issues i (some y))
    (later : x.modeEpoch ≤ y.modeEpoch) : EpochFrame s t := by
  intro j before known
  rw [updated]
  by_cases same : j = i
  · subst j
    have eq := Option.some.inj (known.symm.trans old)
    subst before
    exact ⟨y, by simp [put], later⟩
  · exact ⟨before, by simpa [put, same] using known, Nat.le_refl _⟩

private theorem opaqueEpochNeverBackwards {v s t p e} (move : OpaqueModeDrain.Step v s p e t) :
    s.epoch ≤ t.epoch := by
  cases move <;> first | exact Nat.le_refl _ | exact Nat.le_succ _

private theorem reflectAttachedEpoch {s : TimedFleet.State} {a b : OpaqueModeDrain.State} {i : IssueId}
    (observed : RuleRunner.observeMode s i a) (later : a.epoch ≤ b.epoch) :
    EpochFrame s (RuleRunner.reflectMode s i b) := by
  obtain ⟨x, found, epoch, mode⟩ := observed
  let y := { x with modeEpoch := b.epoch, stepless := RuleRunner.modeIsA2 b }
  apply putAdvances (x := x) (y := y) found
  · change put s.fleet.engine.world.dispatch.issues i
        ((s.fleet.engine.world.dispatch.issues i).map _) = _
    rw [found]
    rfl
  · exact Nat.le_trans (Nat.le_of_eq epoch) later

private theorem nativeReflectEpoch {s : TimedFleet.State} {i x target epoch}
    (found : s.fleet.engine.world.dispatch.issues i = some x) (later : x.modeEpoch ≤ epoch) :
    EpochFrame s (NativeDrain.reflect s i x target epoch) :=
  putAdvances found rfl later

private theorem nativeFinalizationEpoch {allow} {s next : NativeFinalization.State} {f t p e}
    (move : NativeFinalization.StepWith allow s f p e next t) : EpochFrame f t := by
  cases move <;> try exact epochFrameEq rfl
  case select =>
    expose_names
    exact putAdvances (x := x) found rfl (Nat.le_refl _)
  case approve =>
    expose_names
    exact putAdvances (x := x) found rfl (Nat.le_refl _)
  case observeOpen =>
    expose_names
    unfold NativeFinalization.observeOpenFleet
    split
    · exact putAdvances (x := x) found rfl (Nat.le_refl _)
    · exact epochFrameEq rfl
  case record =>
    expose_names
    unfold NativeFinalization.recordFleet
    split
    · exact putAdvances (x := x) found rfl (Nat.le_refl _)
    · exact epochFrameEq rfl

private theorem nativeTrainEpoch {s next : NativeFinalization.State} {f t p e}
    (move : NativeFinalization.Intake s f p e next t) : EpochFrame f t := by
  cases move <;> first | exact epochFrameEq rfl | exact nativeFinalizationEpoch (by assumption)

private theorem nativeDutiesEpoch {s next : NativeDuties.State} {z z' : NativeFinalization.State} {f t p e}
    (move : NativeDuties.Step s f z p e next t z') : EpochFrame f t := by
  cases move <;> try exact epochFrameEq rfl
  case delivery =>
    rename_i duty _ _ _ _ _ _
    cases duty <;> exact epochFrameEq rfl
  case check =>
    expose_names
    exact putAdvances (x := x) found rfl (Nat.le_refl _)
  case finalized =>
    expose_names
    have frames := nativeFinalizationEpoch recorded
    exact fun i x known => frames i x known

private theorem nativeIntakeEpoch {drop} {s next : NativeDuties.State} {z z' : NativeFinalization.State}
    {f t p duty attempt} (move : NativeDuties.DutyIntake drop s f z p duty attempt next t z') : EpochFrame f t := by
  cases move <;> first | exact epochFrameEq rfl | exact nativeDutiesEpoch (by assumption)

private theorem nativeDrainEpoch {s next : NativeDrain.State} {f t p e i}
    (move : NativeDrain.Step s f p e next t) (owned : e.cutoverIssue = some i) : EpochFrame f t := by
  cases move <;> try exact epochFrameEq rfl
  case fleet => contradiction
  case fence => exact nativeReflectEpoch (by assumption) (Nat.le_succ _)
  case finishSwitch => exact nativeReflectEpoch (by assumption) (Nat.le_of_eq (by assumption))
  case abortSwitch => exact nativeReflectEpoch (by assumption) (by omega)
  case cancelWorkerReservation =>
    unfold NativeDrain.writeWorkerRedecision
    split <;> exact epochFrameEq rfl

private theorem nativeWorkerEpoch {limits spent sourceFor workers next f t p e}
    (move : NativeWorker.Step limits spent sourceFor workers f p e next t) : EpochFrame f t := by
  cases move <;> exact epochFrameEq rfl

private theorem nativeWorkerSourceEpoch {workers sources next f t p e}
    (move : WorkerDueSource.Step workers sources f p e next t) : EpochFrame f t := by
  cases move <;> exact epochFrameEq rfl

private theorem permittedEpoch {rules : Rules} {s : RuleRunner.State} {t e limits}
    (configured : s.native.limits = some limits) (permits : rules.permitsDrainFleet s e t) : EpochFrame s.fleet t := by
  have gate : s.native.drain.permitsFleet s.fleet e t rules.mode := by
    simpa only [RuleRunner.Rules.permitsDrainFleet, configured] using permits
  intro i x found
  obtain ⟨y, after, epoch, _⟩ := gate.1 i x found
  exact ⟨y, after, Nat.le_of_eq epoch.symm⟩

private theorem gapEpoch {rules : Rules} {s : RuleRunner.State} {cursor : GapControls.Cursor}
    {t : GapControls.State} {e : GapControls.Event} {p : Part} {limits : Limits}
    (configured : s.native.limits = some limits)
    (move : GapControls.Step rules.gap (cursor.withFleet s.fleet) p e t)
    (permits : rules.permitsDrainGap s e t.fleet) : EpochFrame s.fleet t.fleet := by
  have frame : EpochFrame (cursor.withFleet s.fleet).fleet t.fleet := by
    cases move <;> try exact epochFrameEq rfl
    case native =>
      expose_names
      have gate : rules.permitsDrainFleet s e ((cursor.withFleet s.fleet).afterFleet p t).fleet := by
        simpa only [RuleRunner.Rules.permitsDrainGap, RuleRunner.Rules.permitsDrainFleet, configured] using permits
      exact permittedEpoch configured gate
    case retire =>
      exact epochFrameEq (TimedFleet.writesOnlyOwnedFacts ‹TimedFleet.Step _ _ _ _›
        (.core .issue) (by decide : Part.daemon ≠ .dispatch))
  exact frame
theorem afterWorkerClockIssueRows (rules : Rules) (f : TimedFleet.State) (event : NativeWorker.Event) :
    (rules.afterWorkerClock f event).fleet.engine.world.dispatch.issues = f.fleet.engine.world.dispatch.issues := by
  cases event <;> try rfl
  by_cases heartbeat : rules.fleet = .restartsWorkerProgressOnHeartbeat
  · simp only [RuleRunner.Rules.afterWorkerClock, ite_eq_left heartbeat] <;> rfl
  · simp only [RuleRunner.Rules.afterWorkerClock, ite_eq_right heartbeat]


private theorem stepEpoch {rules : Rules} {s t : RuleRunner.State} {p e limits}
    (configured : s.native.limits = some limits) (step : RuleRunner.Step rules s p e t) : EpochFrame s.fleet t.fleet := by
  cases step <;> try exact epochFrameEq rfl
  case fleet => exact permittedEpoch configured (by assumption)
  case admission => exact permittedEpoch configured (by assumption)
  case parent => exact permittedEpoch configured (by assumption)
  case gap => exact gapEpoch configured (by assumption) (by assumption)
  case eligibility => exact permittedEpoch configured (by assumption)
  case acceptReady => exact permittedEpoch configured (by assumption)
  case recoverReady => exact permittedEpoch configured (by assumption)
  case mode => exact reflectAttachedEpoch (by assumption) (opaqueEpochNeverBackwards (by assumption))
  case workerClock =>
    expose_names
    have frame := nativeWorkerEpoch move
    intro i x known
    obtain ⟨y, saved, later⟩ := frame i x known
    exact ⟨y, (congrFun (afterWorkerClockIssueRows rules next event) i).trans saved, later⟩
  case workerDueSource => exact nativeWorkerSourceEpoch (by assumption)
  case drain => exact nativeDrainEpoch (by assumption) (by assumption)
  case dutyInput => exact nativeIntakeEpoch (by assumption)
  case trainInput => exact nativeTrainEpoch (by assumption)
  case duties => exact nativeDutiesEpoch (by assumption)
  case finalization => exact nativeFinalizationEpoch (by assumption)
  case creditWrongDelivery =>
    expose_names
    have prior := nativeDutiesEpoch move
    have credited : EpochFrame fleet (NativeFinalization.withDelivery fleet key issue (some .landedProtected)) :=
      putAdvances (x := issue) found rfl (Nat.le_refl issue.modeEpoch)
    intro i x old
    obtain ⟨y, seen, advanced⟩ := prior i x old
    obtain ⟨z, written, onward⟩ := credited i y seen
    exact ⟨z, written, Nat.le_trans advanced onward⟩

/-- Once an issue has a mode epoch, no original engine edge can forget the
issue or reuse an earlier mode epoch. -/
theorem issueModeEpochNeverBackwards {rules : Rules} (r : Runner rules) (limits : Limits)
    (configured : (r.state 0).native.limits = some limits) (n i : Nat) (x : Issue)
    (known : (world (r.state n)).dispatch.issues i = some x) :
    ∀ m ≥ n, ∃ y, (world (r.state m)).dispatch.issues i = some y ∧ x.modeEpoch ≤ y.modeEpoch := by
  have step (k : Nat) : EpochFrame (r.state k).fleet (r.state (k + 1)).fleet := by
    cases selected : r.senderEvent k with
    | none =>
      have valid := r.valid k
      rw [selected] at valid
      exact stepEpoch ((r.configurationIsImmutable k).trans configured) valid.1
    | some act =>
      have same := ((r.senderMoveAt k act).mp selected).2.1
      rw [same]
      exact epochFrameEq rfl
  have frame (k : Nat) : ∃ y, (world (r.state (n + k))).dispatch.issues i = some y ∧ x.modeEpoch ≤ y.modeEpoch := by
    induction k with
    | zero => exact ⟨x, known, Nat.le_refl _⟩
    | succ k prior =>
      obtain ⟨y, stored, le⟩ := prior
      obtain ⟨z, later, ge⟩ := step (n + k) i y stored
      exact ⟨z, later, Nat.le_trans le ge⟩
  intro m later
  obtain ⟨k, rfl⟩ := Nat.exists_eq_add_of_le later
  exact frame k

#print axioms issueModeEpochNeverBackwards

end Engine.V7.Contracts.Proofs.R9

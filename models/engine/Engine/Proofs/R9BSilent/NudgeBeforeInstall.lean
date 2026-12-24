import Engine.Proofs.Outbox.DrainPhase
import Engine.Proofs.R9.WakeLedgerFrame

namespace Engine.V7.Contracts.Proofs.R9BSilent

open Engine.V6 TimedFleet

private theorem phaseActionKeepsEntry (s : RuleRunner.State) (owner issue owed epoch : Nat)
    (phase : OpaqueModeDrain.Phase) (action : Option (Option OpaqueModeDrain.Mode))
    (notInstalling : owner ≠ issue ∨ (∀ old target, phase ≠ .draining old target) ∨ action = none) :
    (Original.afterDutyDrain s owner phase epoch action).workerNudges (issue, owed) =
      s.native.dutyDrain.workerNudges (issue, owed) := by
  unfold RuleRunner.Rules.afterDutyDrain
  split
  · rfl
  · cases phase with
    | active old => cases old <;> cases action <;> first | rfl | (rename_i a; cases a <;> rfl)
    | draining old target =>
      rcases notInstalling with other | impossible | rfl
      · cases action <;> first | rfl | (rename_i a; cases a <;> simp [NativeDutyDrain.State.installWorkerNudges, Ne.symm other])
      · exact (impossible old target rfl).elim
      · rfl

private theorem seedDifferentSuccessor {d d' : NativeDrain.State} {f g : TimedFleet.State} {p issue attempt source next}
    (move : NativeDrain.Step d f p (.cancelWorkerReservation issue attempt source (some next)) d' g)
    (owed : Nat) (known : (NativeDrain.world f).dispatch.obligations owed ≠ none) : owed ≠ next := by
  intro same
  subst next
  cases move
  have valid := ‹d.workerCancellationEnabled f issue attempt source (some owed)›
  obtain ⟨_, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, fresh, _, _⟩ := valid
  exact known fresh

private theorem nativeKeepsEntry {s t : RuleRunner.State} {p e}
    (move : RuleRunner.Step Original s p (.drain e) t) (query owed : Nat)
    (known : (world s).dispatch.obligations owed ≠ none)
    (noExit : ¬ Outbox.DrainExitLabel s (.drain e) query) :
    t.native.dutyDrain.workerNudges (query, owed) = s.native.dutyDrain.workerNudges (query, owed) := by
  cases move
  expose_names
  cases e <;> try rfl
  case fence fencedIssue target =>
    have scope : fencedIssue = issue := Option.some.inj identified
    have notDraining : ∀ old target, (s.native.drain.ledger s.fleet issue).phase ≠ .draining old target := by
      rw [← scope]
      cases move
      expose_names
      intro previous target bad
      exact OpaqueModeDrain.Phase.noConfusion (active.symm.trans bad)
    exact phaseActionKeepsEntry _ _ _ _ _ _ _ (Or.inr (Or.inl notDraining))
  case finishSwitch i epoch target =>
    have other : issue ≠ query := by intro same; subst issue; cases identified; exact noExit (Or.inl ⟨epoch, target, rfl⟩)
    exact phaseActionKeepsEntry _ _ _ _ _ _ _ (Or.inl other)
  case abortSwitch i epoch =>
    have other : issue ≠ query := by intro same; subst issue; cases identified; exact noExit (Or.inr (Or.inl ⟨epoch, rfl⟩))
    exact phaseActionKeepsEntry _ _ _ _ _ _ _ (Or.inl other)
  case transfer =>
    cases move
    cases identified
    simp [RuleRunner.Rules.afterNativeDutyDrain, NativeDutyDrain.State.inherit] <;> split <;> rfl
  case cancelWorkerReservation owner attempt source successor =>
    cases identified
    cases successor with
    | none => rfl
    | some next =>
      have different := seedDifferentSuccessor move owed known
      simp only [RuleRunner.Rules.afterNativeDutyDrain]
      split
      · rfl
      · cases noted : source.nudge with
        | none => simp [NativeDutyDrain.State.seedWorkerNudge, NativeDutyDrain.State.inherit, noted]
        | some stamp => simp [NativeDutyDrain.State.seedWorkerNudge, NativeDutyDrain.State.inherit, noted, put, different]

private theorem attachedKeepsEntry {s t : RuleRunner.State} {p e}
    (step : RuleRunner.Step Original s p (.mode e) t)
    (query owed : Nat) (noExit : ¬ Outbox.DrainExitLabel s (.mode e) query) :
    t.native.dutyDrain.workerNudges (query, owed) = s.native.dutyDrain.workerNudges (query, owed) := by
  cases step
  expose_names
  cases e <;> try rfl
  case fence =>
    have active : ∀ old target, s.mode.phase ≠ .draining old target := by
      cases move
      expose_names
      intro previous target bad
      exact OpaqueModeDrain.Phase.noConfusion (active.symm.trans bad)
    exact phaseActionKeepsEntry _ _ _ _ _ _ _ (Or.inr (Or.inl active))
  case finishSwitch epoch target =>
    have other : issue ≠ query := by intro same; subst issue; exact noExit (Or.inr (Or.inr ⟨bound, Or.inl ⟨epoch, target, rfl⟩⟩))
    exact phaseActionKeepsEntry _ _ _ _ _ _ _ (Or.inl other)
  case abortSwitch epoch =>
    have other : issue ≠ query := by intro same; subst issue; exact noExit (Or.inr (Or.inr ⟨bound, Or.inr ⟨epoch, rfl⟩⟩))
    exact phaseActionKeepsEntry _ _ _ _ _ _ _ (Or.inl other)

private theorem stepKeepsEntry {s t : RuleRunner.State} {p e}
    (step : RuleRunner.Step Original s p e t)
    (issue owed : Nat) (known : (world s).dispatch.obligations owed ≠ none)
    (noExit : ¬ Outbox.DrainExitLabel s e issue) :
    t.native.dutyDrain.workerNudges (issue, owed) = s.native.dutyDrain.workerNudges (issue, owed) := by
  by_cases native : ∃ event, e = .drain event
  · obtain ⟨event, rfl⟩ := native
    exact nativeKeepsEntry step issue owed known noExit
  by_cases attached : ∃ event, e = .mode event
  · obtain ⟨event, rfl⟩ := attached
    exact attachedKeepsEntry step issue owed noExit
  cases step <;> try rfl
  case drain => exact (native ⟨_, rfl⟩).elim
  case mode => exact (attached ⟨_, rfl⟩).elim
  case dutyDrain => expose_names; cases kind : disposition.conclusion <;> simp [NativeDutyDrain.State.record, kind]
  case gap => unfold RuleRunner.NativeState.captureGap; split <;> first | rfl | (cases ‹GapControls.Event› <;> rfl)
  case ingress => cases ‹RuleRunner.Ingress› <;> rfl
  case releaseEndInput => unfold RuleRunner.NativeState.recordReleaseEnd; split <;> rfl

/-- Once the exact successor exists, no handler can recycle its identifier.
Until the issue's own installing CAS, the same inherited entry stays put. -/
theorem inheritedNudgeKeepsEntryBeforeInstall (r : Runner Original)
    (start finish issue owed : Nat) (debt : OwedRecord)
    (known : (world (r.state start)).dispatch.obligations owed = some debt) (past : start ≤ finish)
    (noExit : ∀ m, start ≤ m → m < finish → ¬ Outbox.DrainExitLabel (r.state m) (r.event m) issue) :
    (r.state finish).native.dutyDrain.workerNudges (issue, owed) =
      (r.state start).native.dutyDrain.workerNudges (issue, owed) := by
  obtain ⟨k, rfl⟩ := Nat.exists_eq_add_of_le past
  clear past
  induction k with
  | zero => rfl
  | succ k prior =>
    let m := start+k
    have after : start ≤ m := Nat.le_add_right ..
    have before : m < start+(k+1) := by dsimp [m]; omega
    have same := prior (fun j lower upper => noExit j lower (Nat.lt_trans upper before))
    change (r.state (m+1)).native.dutyDrain.workerNudges (issue, owed) = _
    cases sender : r.senderEvent m with
    | some action => rwa [((r.senderMoveAt m action).mp sender).2.1]
    | none =>
      have actual := r.valid m
      rw [sender] at actual
      have step : RuleRunner.Step Original (r.state m) (r.owner m) (r.event m) (r.state (m+1)) :=
        by simpa only [Runner.policy, ite_self] using actual.1
      have keep := (R9.recordedWakeRowsPersist r start m after).2.2 owed debt known
      exact (stepKeepsEntry step issue owed (by rw [keep]; intro bad; cases bad)
        (noExit m after before)).trans same

#print axioms inheritedNudgeKeepsEntryBeforeInstall

end Engine.V7.Contracts.Proofs.R9BSilent

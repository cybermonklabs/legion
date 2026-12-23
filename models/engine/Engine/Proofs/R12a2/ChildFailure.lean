import Engine.Proofs.R9.ParentEnqueue

namespace Engine.V7.Contracts.Proofs.R12a2.ChildFailure

open Engine.V6 TimedFleet RuleRunner

abbrev fault : Rules := { parent := .dropsChildFailureDuty }
abbrev enqueue (key : ParentDutyKey) : TimedFleet.Event := ParentCapacityControls.enqueueEvent key

private theorem enqueueRouting {e : RuleRunner.Event} {key : ParentDutyKey}
    (seen : timedEvent e = some (enqueue key)) :
    e = .fleet (enqueue key) ∨ e = .gap (.fleet (enqueue key)) := by
  cases e <;> simp [timedEvent, RuleRunner.Event.capturedFleet, NativeDuties.Event.timedEvent,
    RuleRunner.EligibilityVerdict.event, ParentCapacityControls.enqueueEvent] at seen
  case fleet => exact .inl (congrArg RuleRunner.Event.fleet seen)
  case gap event =>
    cases event <;> simp at seen
    exact .inr (congrArg (fun x => RuleRunner.Event.gap (.fleet x)) seen)
  case dutyInput => cases ‹NativeDuties.Duty› <;> cases seen
  case duties =>
    cases ‹NativeDuties.Event› <;> try (cases ‹NativeDuties.Duty›) <;> cases seen

private theorem plainDrop {s good : RuleRunner.State} {key : ParentDutyKey}
    (cause : key.cause = .childArchitectFailed) (configured : s.native.limits.isSome = true)
    (move : RuleRunner.Step Original s .daemon (.fleet (enqueue key)) good) :
    RuleRunner.Step fault s .daemon (.fleet (enqueue key)) s := by
  cases move with
  | fleet actual mode gap permits parent native drain =>
    exact .dropChildFailureDuty s key gap (Audit.originalStep actual)
      ⟨rfl, cause, configured, mode, permits, native, drain⟩
  | admission actual mode gap permits parent native drain =>
    cases actual with
    | native raw => exact .dropChildFailureDuty s key gap raw
        ⟨rfl, cause, configured, State.keepsModeAtOfKeepsMode mode, permits, native, drain⟩
    | _ => contradiction
  | parent actual mode gap permits native drain =>
    cases actual with
    | native raw _ => exact .dropChildFailureDuty s key gap raw
        ⟨rfl, cause, configured, State.keepsModeAtOfKeepsMode mode, permits, native, drain⟩
    | _ => contradiction
  | dropChildFailureDuty => cases (‹RuleRunner.ChildFailureDrop _ _ _ _ _›).fault

/-- Take exactly the same eligible daemon event in both arms. The mutant
checks the real original successor, but leaves the precise debt unqueued. -/
theorem configuredChildFailureFork (s : RuleRunner.State) (limits : Limits) (key : ParentDutyKey)
    (cause : key.cause = .childArchitectFailed) (configured : s.native.limits = some limits)
    (due : NativeTiming.parentDue limits s.fleet key)
    (unwritten : (fleet s).engine.pending key = none) (quiet : s.native.pendingInput = none)
    (detached : s.modeIssue = none) (untracked : s.gap = none) :
    ∃ good, RuleRunner.Step Original s .daemon (.fleet (enqueue key)) good ∧
      RuleRunner.Step fault s .daemon (.fleet (enqueue key)) s ∧
      (fleet good).engine.pending key = some ⟨s.fleet.now, s.fleet.now + limits.replace key.parent.issue⟩ := by
  have mode : s.keepsMode s.fleet := by
    intro issue attached
    rw [detached] at attached
    cases attached
  have replay : ∀ cursor, s.gap = some cursor → (cursor.withFleet s.fleet).connected = true := by
    intro cursor attached
    rw [untracked] at attached
    cases attached
  obtain ⟨event, good, selected, step, _, pending⟩ :=
    R9.dueParentEnqueueEnabled s limits key configured due unwritten quiet mode replay
  rcases enqueueRouting selected with rfl | rfl
  · exact ⟨good, step, plainDrop cause (by simp [configured]) step, pending⟩
  · cases step <;> expose_names <;> rw [untracked] at tracked <;> cases tracked

/-- A trace can repeatedly choose the exact enqueue and still fail. The
refutation uses the unchanged current keys and missing owed row, not the
absence of a particular event label. -/
theorem missedChildDebtRefutesRecovery {rules : Rules} {r : Runner rules} {b : Boundary} {n : Nat}
    {key : ParentDutyKey} (due : ParentDue (r.state n) b key)
    (misses : ∀ m ≥ n, key.current (world (r.state m)) ∧ (fleet (r.state m)).engine.owed key = none) :
    ¬ SessionRecovery r b := by
  intro recovery
  obtain ⟨m, after, written | stale⟩ := recovery.2.2.2.1 n key due (misses n (Nat.le_refl _)).2
  · obtain ⟨record, found⟩ := written
    have missing := (misses (m + 1) (Nat.le_trans after (Nat.le_succ _))).2
    rw [missing] at found
    cases found
  · exact stale (misses m after).1

#print axioms configuredChildFailureFork
#print axioms missedChildDebtRefutesRecovery

end Engine.V7.Contracts.Proofs.R12a2.ChildFailure

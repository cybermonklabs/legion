import Engine.Proofs.FairContinuation.ClockFrame
import Engine.Proofs.Outbox.GrantHeld
import Engine.Proofs.R9.HeldWorkingSlot
import Engine.Proofs.R9.OutboxMode
import Engine.Proofs.R9.ParentEnqueue
import Engine.Proofs.R9.ParentRearmProgress
import Engine.Proofs.R9.ParentTimerFrame
import Engine.Proofs.R9.QuietReplay

namespace Engine.V7.Contracts.Proofs.R9

open Engine.V6 TimedFleet

private abbrev parentEnqueueLabel (key : ParentDutyKey) : TimedFleet.Event := .base (.engine (.enqueue key))

private theorem enqueueRouting {e : RuleRunner.Event} {key : ParentDutyKey}
    (seen : timedEvent e = some (parentEnqueueLabel key)) :
    e = .fleet (parentEnqueueLabel key) ∨ e = .gap (.fleet (parentEnqueueLabel key)) := by
  cases e <;> try contradiction
  case fleet e => exact Or.inl (congrArg RuleRunner.Event.fleet (Option.some.inj seen))
  case gap e =>
    cases e <;> try contradiction
    exact Or.inr (congrArg (fun a => RuleRunner.Event.gap (.fleet a)) (Option.some.inj seen))
  case duties e =>
    cases e with
    | delivery duty id => cases duty <;> cases seen
    | _ => cases seen
  case dutyInput duty _ => cases duty <;> cases seen
  all_goals cases seen

private theorem actualEnqueueTimed {s t : RuleRunner.State} {p e key}
    (step : RuleRunner.Step Original s p e t) (seen : timedEvent e = some (parentEnqueueLabel key)) :
    TimedFleet.Step s.fleet p (parentEnqueueLabel key) t.fleet := by
  rcases enqueueRouting seen with rfl | rfl
  · cases step with
    | fleet => exact Audit.originalStep (by assumption)
    | admission =>
      cases ‹AdmissionControls.MoveWith _ _ _ _ _› <;> first | assumption |
        (cases ‹AdmissionControls.DispatchObservation _ _ _›) | (expose_names; cases mutant)
    | parent =>
      rcases ParentCapacityControls.originalMoves ‹ParentCapacityControls.MoveWith _ _ _ _ _› with move | ⟨_, obs⟩
      · exact move
      · cases obs
    | dropChildFailureDuty => cases (‹RuleRunner.ChildFailureDrop _ _ _ _ _›).fault
  · cases step with
    | gap =>
      cases ‹GapControls.Step _ _ _ _ _›
      assumption
    | gapDropChildFailureDuty => cases (‹RuleRunner.ChildFailureDrop _ _ _ _ _›).fault

private theorem enqueueWrites {s t : Fleet.State} {p key}
    (step : Fleet.Step s p (.engine (.enqueue key)) t) : t.engine.pending key ≠ none := by
  cases step
  cases ‹V7.Step _ _ _ _› <;> simp [put]

private theorem admittedParentMode (r : Runner Original) (boot : Boots r) (n : Nat) (key : ParentDutyKey)
    (held : (fleet (r.state n)).hasAdmittedSlot key.parent) : (r.state n).keepsMode (timed (r.state n)) := by
  obtain ⟨res, occupies, _, _⟩ := held
  exact bootedOutboxMode r boot (.grant res.id res) n (Outbox.heldReservationHasCanonicalGrant r boot n res occupies)

/-- An unowed due parent episode either ceases to match its exact
parent/child premise or the daemon enqueues the retained episode and
Dispatch records its debt. Replay and enqueue are real scheduler events;
the durable source clock, threshold and held slot persist until then. -/
theorem certifiedParentProgress (r : Runner Original) (input : InputTrace) (boot : Boots r)
    (causal : CausalInputs r input) (fair : Temporal r) : ParentProgress r (project r input) := by
  intro n key due unowed
  apply Classical.byContradiction
  intro failed
  let b := project r input
  have alive (m : Nat) (later : n ≤ m) : key.current (world (r.state m)) := by
    apply Classical.byContradiction
    exact fun stale => failed ⟨m, later, Or.inr stale⟩
  have fresh (m : Nat) (later : n ≤ m) : (fleet (r.state m)).engine.owed key = none := by
    rcases Nat.eq_or_lt_of_le later with rfl | greater
    · exact unowed
    · cases m with
      | zero => omega
      | succ prior =>
        cases answer : (fleet (r.state (prior + 1))).engine.owed key with
        | none => rfl
        | some duty => exact (failed ⟨prior, by omega, Or.inl ⟨duty, answer⟩⟩).elim
  have unsubmitted (m : Nat) (later : n ≤ m) : (fleet (r.state m)).engine.pending key = none := by
    cases recorded : (fleet (r.state m)).engine.pending key with
    | none => rfl
    | some duty =>
      obtain ⟨j, past, written | stale⟩ := submittedParentEnvelopeProgress r input boot causal fair.2.1 m key duty
        recorded (fresh m later)
      · exact (failed ⟨j, Nat.le_trans later past, Or.inl ⟨duty, written⟩⟩).elim
      · exact (failed ⟨j, Nat.le_trans later past, Or.inr stale⟩).elim
  have initial : (r.state 0).native.limits = some input.limits := by
    obtain ⟨_, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, configured⟩ := causal.1
    exact configured
  have configured (m : Nat) := (r.configurationIsImmutable m).trans initial
  have mode := admittedParentMode r boot n key due.2.1
  have frames (k : Nat) : ParentDue (r.state (n + k)) b key := by
    induction k with
    | zero => exact due
    | succ k prev =>
      let now := n + k
      have parentCurrent : (timed (r.state now)).current key.parent := by
        obtain ⟨_, parent, _, found, _, same, _, active, _⟩ := prev.1
        exact ⟨parent, found, same.symm, active⟩
      have kept := currentAdmittedSlotStays r boot now key.parent parentCurrent prev.2.1
      exact parentDueFrame r now b key prev (alive _ (by omega)) kept
        (FairContinuation.composedClockMonotone (r.valid now))
  have dueAt (m : Nat) (later : n ≤ m) : NativeTiming.parentDue input.limits (timed (r.state m)) key := by
    obtain ⟨offset, rfl⟩ := Nat.exists_eq_add_of_le later
    have limits : r.limits = input.limits := by simp [Runner.limits, initial]
    rw [← limits]
    exact frames offset
  have service := fair.1.1 (parentEnqueueLabel key) trivial
  obtain ⟨m, later, _, seen⟩ := service n (by
    intro k lower
    obtain ⟨m, later, quiet, online⟩ := nextQuietReplaySample r input.limits fair.2.2.1 configured n k lower mode
    have past := Nat.le_trans lower later
    obtain ⟨e, t, selected, step, urgency, _⟩ := dueParentEnqueueEnabled (r.state m) input.limits key
      (configured m) (dueAt m past) (unsubmitted m past) quiet (modeFramePersists r n mode m past) online
    have pinned : r.policy m = Original := by simp [Runner.policy]
    exact ⟨m, later, e, t, selected, pinned.symm ▸ step, pinned.symm ▸ urgency⟩)
  change timedEvent (r.event m) = some (parentEnqueueLabel key) at seen
  have move := r.nativeStepAt m (r.event m) rfl (by intro a bad; rw [bad] at seen; cases seen)
  have pinned : r.policy m = Original := by simp [Runner.policy]
  rw [pinned] at move
  exact enqueueWrites (TimedFleet.projectsFleet (actualEnqueueTimed move seen))
    (unsubmitted (m + 1) (Nat.le_trans later (Nat.le_succ _)))

#print axioms certifiedParentProgress

end Engine.V7.Contracts.Proofs.R9

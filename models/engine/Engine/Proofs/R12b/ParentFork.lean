import Engine.Contracts

namespace Engine.V7.Proofs.R12b

open Engine.V6 Contracts TimedFleet

private def droppedRules : Rules := { parent := .dropsOverdueChildDuty }

private def enqueue (key : ParentDutyKey) : TimedFleet.Event := .base (.engine (.enqueue key))

def parentEnqueueState (s : RuleRunner.State) (key : ParentDutyKey) (t : TimedFleet.State) : RuleRunner.State :=
  { s with
    fleet := t
    native := s.native.captureFleet s.fleet (enqueue key) t }

/-- The exact native envelope establishes eligibility before the original
opens the request. The mutant takes that same edge without opening it. -/
theorem nativeParentEnqueueExact {s : RuleRunner.State} {t : TimedFleet.State}
    (key : ParentDutyKey) (cause : key.cause = .childOverdue)
    (ungapped : s.gap = none) (unattached : s.modeIssue = none)
    (unbuffered : s.native.pendingInput = none) (limits : NativeTiming.Limits)
    (configured : s.native.limits = some limits)
    (actual : TimedFleet.Step s.fleet .daemon (enqueue key) t)
    (envelope : NativeTiming.parentEnvelope s.fleet t key limits)
    (drain : Original.permitsDrainFleet s (enqueue key) t) :
    RuleRunner.Step Original s .daemon (.fleet (enqueue key)) (parentEnqueueState s key t) ∧
    RuleRunner.Step droppedRules s .daemon (.fleet (enqueue key)) (parentEnqueueState s key s.fleet) ∧
    t.fleet.engine.pending key ≠ none := by
  have mode (f : TimedFleet.State) : s.keepsMode f := by
    intro _ h
    rw [unattached] at h
    cases h
  have noQueue : droppedRules.permitsDrainFleet s (enqueue key) s.fleet := by
    simp only [RuleRunner.Rules.permitsDrainFleet, configured]
    refine ⟨fun i row found => ⟨row, found, rfl, rfl⟩, ?_, ?_⟩
    · rintro i ⟨kind, id⟩ effect recorded
      cases kind <;> cases recorded
    · rintro i ⟨kind, id⟩ recorded
      cases kind <;> cases recorded
  have kept : ParentCapacityControls.MoveWith .original s.fleet .daemon (enqueue key) t :=
    .native actual (Or.inl rfl)
  have dropped : ParentCapacityControls.MoveWith .dropsOverdueChildDuty s.fleet .daemon (enqueue key) s.fleet :=
    .dropsOverdueChildDuty _ _ _ rfl cause actual
  have enabled : Original.permitsNativeFleet s (enqueue key) t := by
    simpa [RuleRunner.Rules.permitsNativeFleet, configured, enqueue, RuleRunner.Rules.allowsNormal, unbuffered] using envelope
  have skipped : droppedRules.permitsNativeFleet s (enqueue key) s.fleet := by
    simp [RuleRunner.Rules.permitsNativeFleet, configured, enqueue, RuleRunner.Rules.allowsNormal, unbuffered]
    intro entry absent present
    rw [absent] at present
    cases present
  have opened : t.fleet.engine.pending key ≠ none := by
    intro absent
    cases actual
    cases ‹Fleet.Step _ _ _ _›
    cases ‹V7.Step _ _ _ _› <;>
      (change put _ key (some (_ : ParentDuty)) key = none at absent
       simp [put] at absent)
  exact ⟨.parent s kept (mode _) ungapped trivial enabled drain,
    .parent s dropped (mode _) ungapped trivial skipped noQueue, opened⟩

theorem nativeParentEnqueueFork {s : RuleRunner.State} {t : TimedFleet.State}
    (key : ParentDutyKey) (cause : key.cause = .childOverdue)
    (ungapped : s.gap = none) (unattached : s.modeIssue = none)
    (unbuffered : s.native.pendingInput = none) (limits : NativeTiming.Limits)
    (configured : s.native.limits = some limits)
    (missing : (fleet s).engine.pending key = none)
    (actual : TimedFleet.Step s.fleet .daemon (enqueue key) t)
    (envelope : NativeTiming.parentEnvelope s.fleet t key limits)
    (drain : Original.permitsDrainFleet s (enqueue key) t) :
    ∃ good bad,
      RuleRunner.Step Original s .daemon (.fleet (enqueue key)) good ∧
      RuleRunner.Step droppedRules s .daemon (.fleet (enqueue key)) bad ∧
      (fleet good).engine.pending key ≠ none ∧ (fleet bad).engine.pending key = none := by
  obtain ⟨good, bad, pending⟩ := nativeParentEnqueueExact key cause ungapped unattached unbuffered
    limits configured actual envelope drain
  exact ⟨_, _, good, bad, pending, missing⟩

#print axioms nativeParentEnqueueExact

/-- A continually current overdue key with no committed duty refutes the
actual parent reconciliation conjunct without using any R9B assumption. -/
theorem overdueWithoutDutyRefutesParentRemedy {rules : Rules} {r : Runner rules}
    {b : Boundary} {n : Nat} {key : ParentDutyKey} (due : ParentDue (r.state n) b key)
    (omits : ∀ m ≥ n, key.current (world (r.state m)) ∧ (fleet (r.state m)).engine.owed key = none) :
    ¬ ParentRemedy r b := by
  intro safe
  obtain ⟨m, later, outcome⟩ := safe.2.2.1.1 n key due (omits n (Nat.le_refl _)).2
  rcases outcome with ⟨duty, wrote⟩ | stale
  · rw [(omits (m + 1) (Nat.le_trans later (Nat.le_succ _))).2] at wrote
    cases wrote
  · exact stale (omits m later).1

#print axioms nativeParentEnqueueFork
#print axioms overdueWithoutDutyRefutesParentRemedy

theorem nativeEnvelopeProjectsDue {rules : Rules} (r : Runner rules) (input : InputTrace)
    (n : Nat) (key : ParentDutyKey) (entry : ParentDuty)
    (envelope : NativeTiming.parentEnvelope (r.state n).fleet (r.state (n + 1)).fleet key r.limits)
    (before : (fleet (r.state n)).engine.pending key = none)
    (after : (fleet (r.state (n + 1))).engine.pending key = some entry) :
    ParentDue (r.state n) (project r input) key ∧
      entry.owedSince = (timed (r.state n)).now ∧
      entry.deadline = (timed (r.state n)).now + r.limits.replace key.parent.issue :=
  envelope entry before after

#print axioms nativeEnvelopeProjectsDue

end Engine.V7.Proofs.R12b

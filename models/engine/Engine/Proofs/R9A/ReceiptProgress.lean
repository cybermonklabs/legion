import Engine.Proofs.R9A.AccountableReceipt
import Engine.Proofs.R9.QuietSample

namespace Engine.V7.Contracts.Proofs.R9A

open Engine.V6 TimedFleet

private def HasIssue (s : RuleRunner.State) : Prop := ∃ id x, (world s).dispatch.issues id = some x

private theorem modeFromAnyIssue {rules : Rules} {s t : RuleRunner.State} {p e}
    (step : RuleRunner.Step rules s p e t) (before : HasIssue s → s.keepsMode s.fleet) :
    HasIssue t → t.keepsMode t.fleet := by
  have preserved := (RuleRunner.Step.preservesModeAttachment step).2
  cases step <;> first
  | exact fun _ => by assumption
  | exact fun existsIssue => preserved (before existsIssue)
  | skip
  case fleet =>
    expose_names
    by_cases tick : e = .tick
    · subst e
      have same : t.fleet = s.fleet.fleet := by
        cases move <;> first
        | (cases ‹TimedFleet.Step _ _ .tick _›; rfl)
        | cases ‹Audit.MovedParentEvent _ _ _ _›
      intro found
      apply preserved
      apply before
      change ∃ i x, t.fleet.engine.world.dispatch.issues i = some x at found
      rw [same] at found
      exact found
    · intro _
      intro i attached
      have checked := keepsMode i attached
      have notTick : (RuleRunner.Event.fleet e).isFleetTick = false := by
        cases e <;> first | rfl | contradiction
      simpa only [notTick, Bool.false_eq_true, ite_false] using checked
  case gap =>
    expose_names
    by_cases tick : e = .fleet .tick
    · subst e
      have same : t.fleet.fleet = s.fleet.fleet := by
        cases move
        cases ‹TimedFleet.Step _ _ .tick _›
        rfl
      intro found
      apply preserved
      apply before
      change ∃ i x, t.fleet.fleet.engine.world.dispatch.issues i = some x at found
      rw [same] at found
      exact found
    · intro _
      intro i attached
      have checked := keepsMode i attached
      have notTick : (RuleRunner.Event.gap e).isFleetTick = false := by
        cases e <;> try rfl
        cases ‹TimedFleet.Event› <;> first | rfl | contradiction
      simpa only [notTick, Bool.false_eq_true, ite_false] using checked
  case mode =>
    expose_names
    intro _
    apply preserved
    intro j attached
    have exactIssue := Option.some.inj (attached.symm.trans bound)
    subst j
    exact observes

private theorem keepsAtIssue (r : Runner Original) (boot : Boots r) (n : Nat) :
    HasIssue (r.state n) → (r.state n).keepsMode (r.state n).fleet := by
  induction n with
  | zero =>
    obtain ⟨⟨_, _, _, empty⟩, _⟩ := boot
    rintro ⟨id, row, found⟩
    change (r.state 0).fleet.fleet.engine.world.dispatch.issues id = some row at found
    rw [empty] at found
    cases found
  | succ n prior =>
    have valid := r.valid n
    cases event : r.senderEvent n with
    | none =>
      rw [event] at valid
      exact modeFromAnyIssue valid.1 prior
    | some action =>
      have same := ((r.senderMoveAt n action).mp event).2.1
      rw [same]
      exact prior

private theorem dutyDeliveryKeepsModes (s : RuleRunner.State) (duty : NativeDuties.Duty) (attempt : SessionId)
    (mode : s.keepsMode s.fleet) : s.keepsMode (NativeDuties.deliver s.fleet duty attempt) := by
  cases duty <;> exact mode

private theorem opportunityEnabled (r : Runner Original) (boot : Boots r) (n : Nat) (key : EscalationKey)
    (duty : DutyId) (attempt : SessionId) (present : DeliveryOpportunity r n key duty attempt) :
    DutyDeliveryEnabled r n duty.native attempt := by
  obtain ⟨⟨openDuty, current, _, _, _⟩, reader, fresh, accountable, urgent⟩ := present
  have openNative : NativeDuties.Open (timed (r.state n)) key duty.native := by cases duty <;> exact openDuty
  have existsIssue : HasIssue (r.state n) := by
    obtain ⟨row, found, _⟩ := current
    exact ⟨key.issue, row, found⟩
  refine ⟨⟨_, _, _, .delivery _ _ _ _ _ key openNative current reader fresh,
    dutyDeliveryKeepsModes _ _ _ (keepsAtIssue r boot n existsIssue), ?_⟩, urgent⟩
  intro observed recorded
  have exactKey : key = observed := Option.some.inj (by simpa [put] using recorded)
  subst observed
  exact accountable

private theorem serviceFor (r : Runner Original) (daemon : DaemonService r) (duty : DutyId) (attempt : SessionId) :
    DutyService r duty.native attempt := by
  obtain ⟨_, _, _, _, _, _, _, _, _, work, refusal, _, parent, _⟩ := daemon
  cases duty with
  | work id => exact work id attempt
  | refusal id => exact refusal id attempt
  | parent id => exact parent id attempt

/-- Recurring lawful turns for one exact current recipient discharge this duty:
original intake cannot use a different duty, a dead recipient, or an ignored input. -/
theorem recurringDeliveryOpportunitySettles (r : Runner Original) (input : InputTrace) (boot : Boots r)
    (daemon : DaemonService r) (n : Nat) (key : EscalationKey) (duty : DutyId) (attempt : SessionId)
    (recurs : ∀ k ≥ n, ∃ m ≥ k, DeliveryOpportunity r m key duty attempt) :
    DeliveryOutcome r (project r input) n key duty := by
  apply recurringAccountableDutyDelivered r input n key duty attempt (serviceFor r daemon duty attempt)
  intro k later
  obtain ⟨m, after, present⟩ := recurs k later
  exact ⟨m, after, opportunityEnabled r boot m key duty attempt present⟩

/-- A duty with a continuously available, accountable reader cannot wait
forever for intake. An earlier urgent input consumes at most one sample. -/
theorem continuousAccountableReaderGetsDuty (r : Runner Original) (input : InputTrace)
    (boot : Boots r) (daemon : DaemonService r) (limits : Limits)
    (configured : (r.state 0).native.limits = some limits)
    (n : Nat) (key : EscalationKey) (duty : DutyId) (attempt : SessionId)
    (remains : ∀ m ≥ n, DutyExecutable (r.state m) key duty ∧
      (world (r.state m)).currentArchitect key attempt ∧
      NativeDuties.Intake (r.state m).native.duties (timed (r.state m)) duty.native attempt ∧
      ActiveDeliveryReader (r.state m) key attempt) :
    DeliveryOutcome r (project r input) n key duty := by
  apply recurringDeliveryOpportunitySettles r input boot daemon n key duty attempt
  intro k later
  obtain ⟨m, after, quiet⟩ := Proofs.R9.nextQuietSample r limits k
    (fun j => (r.configurationIsImmutable j).trans configured)
  obtain ⟨owed, live, fresh, reader⟩ := remains m (Nat.le_trans later after)
  refine ⟨m, after, owed, live, fresh, reader, ?_⟩
  have original : r.policy m = Original := by simp [Runner.policy]
  rw [original]
  exact Or.inr (Or.inl (by simp [RuleRunner.Rules.allowsNormal, quiet]))

#print axioms continuousAccountableReaderGetsDuty

/-- A reachable issue row implies any attached mode view is coherent. -/
theorem existingIssueKeepsMode (r : Runner Original) (boot : Boots r) (n issue : Nat) (row : Issue)
    (found : (world (r.state n)).dispatch.issues issue = some row) :
    (r.state n).keepsMode (r.state n).fleet :=
  keepsAtIssue r boot n ⟨issue, row, found⟩

#print axioms existingIssueKeepsMode
#print axioms recurringDeliveryOpportunitySettles

end Engine.V7.Contracts.Proofs.R9A

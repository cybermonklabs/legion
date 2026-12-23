import Engine.Proofs.R9A.ComposedPendingExit
import Engine.Proofs.R9A.FailureFrame
import Engine.Proofs.R9A.SendOrigin
import Engine.Proofs.R9A.StartService
import Engine.Proofs.R9A.StartSettlement
import Engine.Proofs.R9A.StopCausality

namespace Engine.V7.Contracts.Proofs.R9A

open Engine.V6 TimedFleet

private theorem configuredConnectedLabel {s t : RuleRunner.State} {p e id limits}
    (cfg : s.native.limits = some limits) (move : RuleRunner.Step Original s p e t)
    (label : timedEvent e = some (.connected id)) : e = .acceptReady id ∨ e = .recoverReady id := by
  have noPlain {next : RuleRunner.State} {owner : Part} (taken : RuleRunner.Step Original s owner (.fleet (.connected id)) next) :
      False := by
    cases taken <;>
      obtain ⟨t, gate⟩ : ∃ t, Original.permitsNativeFleet s (.connected id) t := ⟨_, by assumption⟩ <;>
      exact (show Original.allowsNormal s.native ∧ False by
        simpa only [RuleRunner.Rules.permitsNativeFleet, cfg] using gate).2
  have noGap {next : RuleRunner.State} {owner : Part} (taken : RuleRunner.Step Original s owner (.gap (.fleet (.connected id))) next) :
      False := by
    cases taken
    obtain ⟨t, gate⟩ : ∃ t, Original.permitsNativeGap s (.fleet (.connected id)) t := ⟨_, by assumption⟩
    exact (show Original.allowsNormal s.native ∧ False by
      simpa only [RuleRunner.Rules.permitsNativeGap, RuleRunner.Rules.permitsNativeFleet, cfg] using gate).2
  cases e <;> try contradiction
  case fleet e =>
    cases Option.some.inj label
    exact (noPlain move).elim
  case gap e =>
    cases e <;> try contradiction
    cases Option.some.inj label
    exact (noGap move).elim
  case acceptReady other => exact Or.inl (congrArg RuleRunner.Event.acceptReady (TimedFleet.Event.connected.inj (Option.some.inj label)))
  case recoverReady other => exact Or.inr (congrArg RuleRunner.Event.recoverReady (TimedFleet.Event.connected.inj (Option.some.inj label)))
  case dutyInput duty attempt => cases duty <;> cases label
  case duties e =>
    cases e with
    | delivery duty attempt => cases duty <;> cases label
    | _ => cases label
  case eligibility => simp [timedEvent, RuleRunner.Event.capturedFleet, RuleRunner.EligibilityVerdict.event] at label

theorem timeoutRequiresSent {s t : RuleRunner.State} {p e id limits}
    (cfg : s.native.limits = some limits) (move : RuleRunner.Step Original s p e t)
    (label : timedEvent e = some (.timeout id)) : s.fleet.sent id = some () := by
  have sent {next} (gate : Original.permitsNativeFleet s (.timeout id) next) : s.fleet.sent id = some () := by
    have allowed : Original.allowsNormal s.native ∧ s.fleet.sent id = some () ∧ ¬ s.protectedReady id := by
      simpa only [RuleRunner.Rules.permitsNativeFleet, cfg] using gate
    exact allowed.2.1
  cases e <;> try contradiction
  case fleet e =>
    cases Option.some.inj label
    cases move <;> first | exact sent (by assumption) | cases (‹RuleRunner.ChildFailureDrop Original _ _ _ _›).fault
  case gap e =>
    cases e <;> try contradiction
    cases Option.some.inj label
    cases move
    case gap =>
      obtain ⟨next, gate⟩ : ∃ next, Original.permitsNativeGap s (.fleet (.timeout id)) next := ⟨_, by assumption⟩
      exact sent (by simpa only [RuleRunner.Rules.permitsNativeGap, cfg] using gate)
  case acceptReady => cases label
  case recoverReady => cases label
  case dutyInput duty attempt => cases duty <;> cases label
  case duties e =>
    cases e with
    | delivery duty attempt => cases duty <;> cases label
    | _ => cases label
  case eligibility => simp [timedEvent, RuleRunner.Event.capturedFleet, RuleRunner.EligibilityVerdict.event] at label

#print axioms timeoutRequiresSent

private theorem readyHandlerHasSent {rules : Rules} {s t : RuleRunner.State} {p e id}
    (step : RuleRunner.Step rules s p e t) (exact : e = .acceptReady id ∨ e = .recoverReady id) :
    s.fleet.sent id = some () := by
  rcases exact with rfl | rfl
  · cases step
    assumption
  · cases step
    expose_names
    exact live.2.1

private theorem originalStepForTimedLabel (r : Runner Original) (n : Nat) {label : TimedFleet.Event}
    (seen : Seen r n label) : RuleRunner.Step Original (r.state n) (r.owner n) (r.event n) (r.state (n + 1)) := by
  have step := r.nativeStepAt n (r.event n) rfl (by
    intro action no
    change timedEvent (r.event n) = some label at seen
    rw [no] at seen
    cases seen)
  simpa only [Runner.policy, ite_self] using step

/-- If an unsent ticket leaves pending before its send, the exact exit
both disposes and settles it. The native deadline cannot fire the sent
timer until the runtime send is recorded. -/
theorem unsentPendingExactExitSettles (r : Runner Original) (input : InputTrace) (boot : Boots r)
    (causal : CausalInputs r input) {limits : Limits} (cfg : (r.state 0).native.limits = some limits)
    (n id : Nat) (ticket : StartClock) (still : PendingStart (r.state n) id ticket)
    (exit : PendingExit id ticket (r.event n)) :
    StartDisposition r (project r input) n id ticket ∧ StartSettled r (project r input) n id ticket := by
  have pending : (timed (r.state n)).pending id ticket := ⟨still.1, still.2.2⟩
  have neverSent := still.2.1
  have settles : StartSettled r (project r input) n id ticket := by
    rcases exit with ⟨e, label, exact⟩ | expired | older | ⟨stop, applied, retires⟩ | ⟨issue, cancelled⟩
    · rcases exact with rfl | rfl | rfl | rfl
      · have handler := configuredConnectedLabel ((r.configurationIsImmutable n).trans cfg) (originalStepForTimedLabel r n label) label
        cases neverSent.symm.trans (readyHandlerHasSent (originalStepForTimedLabel r n label) handler)
      · cases neverSent.symm.trans (timeoutRequiresSent ((r.configurationIsImmutable n).trans cfg)
          (originalStepForTimedLabel r n label) label)
      · cases neverSent.symm.trans (runtimeRefusalWasSent r n id label)
      · exact ordinaryRetirementSettlesExactTicket r input n id ticket still.1 label
    · obtain ⟨actual, before, settled⟩ := queueExpirySettlesUnsent r input n id ((projectedQueueExpiry r input n id).2
        ⟨expired, by
          have step := r.nativeStepAt n _ expired (by intro _ no; cases no)
          simpa only [Runner.policy, ite_self] using step⟩)
      cases Option.some.inj (before.1.symm.trans still.1)
      exact settled
    · exact olderRetirementSettlesExactTicket r input n id ticket pending older
    · exact stopReceiptSettlesExactTicket r input n id ticket stop pending retires
        (Or.inl (appliedStopAlreadyInvalidates r input boot causal n stop _ applied retires)) applied
    · obtain ⟨actual, before, settled⟩ := cancellationSettlesUnsent r input n id ⟨issue, cancelled⟩
      cases Option.some.inj (before.1.symm.trans still.1)
      exact settled
  refine ⟨?_, settles⟩
  rcases settles with read | ⟨disposition, _⟩ | ⟨_, _, failed | refused⟩
  · cases neverSent.symm.trans read.2.1
  · exact disposition
  · cases neverSent.symm.trans failed.2.1
  · cases neverSent.symm.trans refused.2.1

#print axioms unsentPendingExactExitSettles

theorem exactSentExit (r : Runner Original) (input : InputTrace) (boot : Boots r) (causal : CausalInputs r input)
    {limits : Limits} (cfg : (r.state 0).native.limits = some limits) (n id : Nat) (ticket : StartClock)
    (pending : (timed (r.state n)).pending id ticket) (sent : (timed (r.state n)).sent id = some ())
    (exit : PendingExit id ticket (r.event n)) : StartSettled r (project r input) n id ticket := by
  have fresh := pendingHasNoEarlierFailure r boot n id ticket pending
  rcases exit with ⟨e, label, exact⟩ | expired | older | ⟨stop, applied, retires⟩ | ⟨issue, cancelled⟩
  · rcases exact with rfl | rfl | rfl | rfl
    · have step := r.nativeStepAt n (r.event n) rfl (by intro action no; rw [no] at label; cases label)
      have plain : r.policy n = Original := by simp [Runner.policy]
      rw [plain] at step
      have handler := configuredConnectedLabel ((r.configurationIsImmutable n).trans cfg) step label
      obtain ⟨actual, before, settled⟩ := handler.elim (readyReceiptSettlesSent r input n id) (recoveredReadySettlesSent r input n id)
      cases Option.some.inj (before.1.symm.trans pending.1)
      exact settled
    · exact timeoutSettlesExactTicket r input n id ticket pending.1 sent fresh label
    · exact refusalSettlesExactTicket r input n id ticket pending.1 sent fresh label
    · exact ordinaryRetirementSettlesExactTicket r input n id ticket pending.1 label
  · obtain ⟨actual, before, _⟩ := queueExpirySettlesUnsent r input n id ((projectedQueueExpiry r input n id).2
      ⟨expired, by
        have step := r.nativeStepAt n _ expired (by intro action no; cases no)
        simpa only [Runner.policy, ite_self] using step⟩)
    cases sent.symm.trans before.2.1
  · exact olderRetirementSettlesExactTicket r input n id ticket pending older
  · exact stopReceiptSettlesExactTicket r input n id ticket stop pending retires
      (Or.inl (appliedStopAlreadyInvalidates r input boot causal n stop _ applied retires)) applied
  · obtain ⟨actual, before, _⟩ := cancellationSettlesUnsent r input n id ⟨issue, cancelled⟩
    cases sent.symm.trans before.2.1

/-- If a sent ticket ever stops being pending, its first departure was
one of the exact settlement transitions. Late input cannot substitute an
ordinary end or a different attempt's result. -/
theorem sentPendingExactExitCut (r : Runner Original) (input : InputTrace) (boot : Boots r) (causal : CausalInputs r input)
    {limits : Limits} (cfg : (r.state 0).native.limits = some limits) (n id : Nat) (ticket : StartClock)
    (pending : (timed (r.state n)).pending id ticket) (sent : (timed (r.state n)).sent id = some ())
    (leaves : ∃ j ≥ n, ¬ (timed (r.state j)).pending id ticket) :
    ∃ m ≥ n, (timed (r.state m)).pending id ticket ∧ StartSettled r (project r input) m id ticket := by
  apply Classical.byContradiction
  intro no
  obtain ⟨j, later, ended⟩ := leaves
  have stays (d : Nat) : (timed (r.state (n + d))).pending id ticket := by
    induction d with
    | zero => exact pending
    | succ d prior =>
      rcases pendingOrExactExit r (n+d) id ticket prior with still | lost
      · exact still
      · exact (no ⟨n+d, Nat.le_add_right _ _, prior, exactSentExit r input boot causal cfg _ _ ticket prior
          (sentBitPersists r n id sent _ (Nat.le_add_right _ _)) lost⟩).elim
  obtain ⟨d, rfl⟩ := Nat.exists_eq_add_of_le later
  exact ended (stays d)

theorem sentPendingExitSettles (r : Runner Original) (input : InputTrace) (boot : Boots r) (causal : CausalInputs r input)
    {limits : Limits} (cfg : (r.state 0).native.limits = some limits) (n id : Nat) (ticket : StartClock)
    (pending : (timed (r.state n)).pending id ticket) (sent : (timed (r.state n)).sent id = some ())
    (leaves : ∃ j ≥ n, ¬ (timed (r.state j)).pending id ticket) : ∃ m ≥ n, StartSettled r (project r input) m id ticket := by
  obtain ⟨m, later, _, settled⟩ := sentPendingExactExitCut r input boot causal cfg n id ticket pending sent leaves
  exact ⟨m, later, settled⟩

#print axioms exactSentExit
#print axioms sentPendingExactExitCut
#print axioms sentPendingExitSettles

end Engine.V7.Contracts.Proofs.R9A

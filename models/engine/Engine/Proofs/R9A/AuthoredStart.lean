import Engine.Proofs.R9A.LaunchFrame

namespace Engine.V7.Contracts.Proofs.R9A

open Engine.V6 TimedFleet

private inductive StartEvent : TimedFleet.Event → EscalationKey → SessionId → Role → Prop where
  | architect key id : StartEvent (.start key id) key id .architect
  | worker key id : StartEvent (.worker key id) key id .worker

private def OwnsLaunch (s : RuleRunner.State) (key : EscalationKey) (id : SessionId) (role : Role) : Prop :=
  RuleRunner.nativeDeciderOwns s.native.drain s.fleet key ∧
    (role = .worker → RuleRunner.currentWorkerAuthorization s.native.drain s.fleet key id)

private theorem nativeOwns {s : RuleRunner.State} {t : TimedFleet.State} {e key id role limits}
    (configured : s.native.limits = some limits) (launch : StartEvent e key id role)
    (permits : Original.permitsNativeFleet s e t) : OwnsLaunch s key id role := by
  cases launch with
  | architect =>
    have native : Original.allowsNormal s.native ∧ Original.permitsCompetingStart s ∧
        Original.permitsEpoch s.fleet key ∧
        (RuleRunner.nativeDeciderOwns s.native.drain s.fleet key ∨ Original.authorsForeignStart = true) ∧
        (world s).workerIdUnclaimed id := by
      simpa only [RuleRunner.Rules.permitsNativeFleet, configured] using permits
    obtain owner | disabled := native.2.2.2.1
    · exact ⟨owner, fun wrong => by cases wrong⟩
    · cases disabled
  | worker =>
    have native : Original.allowsNormal s.native ∧ Original.permitsCompetingStart s ∧
        Original.permitsEpoch s.fleet key ∧
        (RuleRunner.nativeDeciderOwns s.native.drain s.fleet key ∨ Original.authorsForeignStart = true) ∧
        (RuleRunner.currentWorkerAuthorization s.native.drain s.fleet key id ∨ Original.fleet = .startsUnrequestedWorker) := by
      simpa only [RuleRunner.Rules.permitsNativeFleet, configured] using permits
    obtain owner | disabled := native.2.2.2.1
    · obtain receipt | disabled := native.2.2.2.2
      · exact ⟨owner, fun _ => receipt⟩
      · cases disabled
    · cases disabled

private theorem authoringRoute {e : RuleRunner.Event} {label key id role}
    (seen : timedEvent e = some label) (launch : StartEvent label key id role) :
    e = .fleet label ∨ e = .gap (.fleet label) := by
  cases e <;> try contradiction
  case fleet e => exact Or.inl (congrArg RuleRunner.Event.fleet (Option.some.inj seen))
  case gap e =>
    cases e <;> try contradiction
    exact Or.inr (congrArg (fun t => RuleRunner.Event.gap (.fleet t)) (Option.some.inj seen))
  case acceptReady => cases launch <;> cases seen
  case recoverReady => cases launch <;> cases seen
  case dutyInput duty attempt => cases duty <;> cases launch <;> cases seen
  case duties e =>
    cases e with
    | delivery duty attempt => cases duty <;> cases launch <;> cases seen
    | _ => cases launch <;> cases seen
  case eligibility =>
    cases launch <;> simp [timedEvent, RuleRunner.Event.capturedFleet, RuleRunner.EligibilityVerdict.event] at seen

theorem architectStartRoute {e : RuleRunner.Event} {key : EscalationKey} {id : SessionId}
    (seen : timedEvent e = some (.start key id)) :
    e = .fleet (.start key id) ∨ e = .gap (.fleet (.start key id)) :=
  authoringRoute seen (.architect key id)

#print axioms architectStartRoute

theorem architectLabelHasUnclaimedId (r : Runner Original) (n : Nat) {key : EscalationKey} {id : SessionId}
    {limits : Limits} (cfg : (r.state n).native.limits = some limits) (label : Seen r n (.start key id)) :
    (world (r.state n)).workerIdUnclaimed id := by
  let s := r.state n
  have configured : s.native.limits = some limits := cfg
  have unclaimed {t} (allowed : Original.permitsNativeFleet s (.start key id) t) :
      (world s).workerIdUnclaimed id := by
    have gate : Original.allowsNormal s.native ∧ Original.permitsCompetingStart s ∧
        Original.permitsEpoch s.fleet key ∧
        (RuleRunner.nativeDeciderOwns s.native.drain s.fleet key ∨ Original.authorsForeignStart = true) ∧
        (world s).workerIdUnclaimed id := by simpa only [RuleRunner.Rules.permitsNativeFleet, configured] using allowed
    exact gate.2.2.2.2
  have original : r.policy n = Original := by simp [Runner.policy]
  rcases architectStartRoute label with plain | tracked
  · have move := r.nativeStepAt n _ plain (by intro a bad; cases bad)
    rw [original] at move
    cases move <;> first | exact unclaimed (by assumption) | cases (‹RuleRunner.ChildFailureDrop Original _ _ _ _›).fault
  · have move := r.nativeStepAt n _ tracked (by intro a bad; cases bad)
    rw [original] at move
    cases move
    case gap =>
      obtain ⟨t, gate⟩ : ∃ t, Original.permitsNativeGap s (.fleet (.start key id)) t := ⟨_, by assumption⟩
      exact unclaimed (by simpa only [RuleRunner.Rules.permitsNativeGap, configured] using gate)
    case gapDropChildFailureDuty => cases (‹RuleRunner.ChildFailureDrop Original _ _ _ _›).fault

#print axioms architectLabelHasUnclaimedId

private theorem ownsPlain {s t : RuleRunner.State} {p label key id role limits}
    (configured : s.native.limits = some limits) (launch : StartEvent label key id role)
    (step : RuleRunner.Step Original s p (.fleet label) t) : OwnsLaunch s key id role := by
  cases step <;> first
  | exact nativeOwns configured launch (by assumption)
  | cases (‹RuleRunner.ChildFailureDrop Original _ _ _ _›).fault

private theorem ownsGap {s t : RuleRunner.State} {p label key id role limits}
    (configured : s.native.limits = some limits) (launch : StartEvent label key id role)
    (step : RuleRunner.Step Original s p (.gap (.fleet label)) t) : OwnsLaunch s key id role := by
  cases step
  case gap =>
    obtain ⟨next, allowed⟩ : ∃ next, Original.permitsNativeGap s (.fleet label) next := ⟨_, by assumption⟩
    apply nativeOwns (t := next) configured launch
    simpa only [RuleRunner.Rules.permitsNativeGap, configured] using allowed
  case gapDropChildFailureDuty => cases (‹RuleRunner.ChildFailureDrop Original _ _ _ _›).fault

private theorem ownedAtLabel (r : Runner Original) (n : Nat) {label key id role limits}
    (configured : (r.state n).native.limits = some limits)
    (seen : Seen r n label) (launch : StartEvent label key id role) : OwnsLaunch (r.state n) key id role := by
  have original : r.policy n = Original := by simp [Runner.policy]
  rcases authoringRoute seen launch with plain | gap
  · have step := r.nativeStepAt n _ plain (by intro a impossible; cases impossible)
    rw [original] at step
    exact ownsPlain configured launch step
  · have step := r.nativeStepAt n _ gap (by intro a impossible; cases impossible)
    rw [original] at step
    exact ownsGap configured launch step

/-- Every newly written ticket was authored by the exact mode owner, and a
worker ticket has current-mode durable authorization for its own worker ID. -/
theorem writtenStartWasSubmitted (r : Runner Original) (b : Boundary) (limits : Limits)
    (configured : (r.state 0).native.limits = some limits) (n id : Nat) (ticket : StartClock)
    (written : StartWritten r n id ticket) : SubmittedStart r b n id ticket := by
  have current := (r.configurationIsImmutable n).trans configured
  refine ⟨written, ?_⟩
  rcases startWrittenHasLabel r n id ticket written with label | label
  · obtain ⟨found, wanted, noLive, openGate, due⟩ := architectLaunchWrites r n id ticket.key label
    have role := congrArg StartClock.role (Option.some.inj (written.2.1.symm.trans found))
    have owner := (ownedAtLabel r n current label (.architect ticket.key id)).1
    have identified := owner
    obtain ⟨row, rowAt, _, stepless, _⟩ := identified
    refine Or.inl ⟨role, ⟨wanted, noLive, owner⟩, openGate, due, row, rowAt, stepless, ?_⟩
    intro attempt a present same live _ isArchitect
    apply noLive
    refine ⟨attempt, a, present, same, isArchitect, ?_⟩
    cases phase : a.phase with
    | running => exact Or.inl rfl
    | pending => exact Or.inr rfl
    | ended => exact (live phase).elim
  · obtain ⟨found, slot, _⟩ := workerLaunchWrites r n id ticket.key label
    have role := congrArg StartClock.role (Option.some.inj (written.2.1.symm.trans found))
    have owner := ownedAtLabel r n current label (.worker ticket.key id)
    exact Or.inr ⟨role, slot, owner.1, owner.2 rfl⟩

#print axioms writtenStartWasSubmitted

end Engine.V7.Contracts.Proofs.R9A

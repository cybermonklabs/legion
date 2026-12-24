import Engine.Contracts

namespace Engine.V7.Contracts.Proofs.R9

open Engine.V6 TimedFleet

private abbrev enqueue (key : ParentDutyKey) : TimedFleet.Event := .base (.engine (.enqueue key))

private theorem parentEnqueueLabel {e : RuleRunner.Event} {key : ParentDutyKey}
    (label : timedEvent e = some (enqueue key)) :
    e = .fleet (enqueue key) ∨ e = .gap (.fleet (enqueue key)) := by
  cases e <;> try contradiction
  case fleet e => exact Or.inl (congrArg RuleRunner.Event.fleet (Option.some.inj label))
  case gap e =>
    cases e <;> try contradiction
    exact Or.inr (congrArg (fun event => RuleRunner.Event.gap (.fleet event)) (Option.some.inj label))
  case acceptReady => cases label
  case recoverReady => cases label
  case eligibility => cases label
  case dutyInput duty attempt => cases duty <;> cases label
  case duties e =>
    cases e with
    | delivery duty attempt => cases duty <;> cases label
    | _ => cases label

private theorem parentEnvelopeAtStep {s t : RuleRunner.State} {p e key limits}
    (step : RuleRunner.Step Original s p e t) (config : s.native.limits = some limits)
    (event : timedEvent e = some (enqueue key)) :
    NativeTiming.parentEnvelope s.fleet t.fleet key limits := by
  have envelope {out : TimedFleet.State} (allowed : Original.permitsNativeFleet s (enqueue key) out) :
      NativeTiming.parentEnvelope s.fleet out key limits := by
    have fine : Original.allowsNormal s.native ∧ NativeTiming.parentEnvelope s.fleet out key limits := by
      simpa only [RuleRunner.Rules.permitsNativeFleet, config, enqueue] using allowed
    exact fine.2
  rcases parentEnqueueLabel event with rfl | rfl
  · cases step <;> first
      | exact envelope (by assumption)
      | cases (‹RuleRunner.ChildFailureDrop _ _ _ _ _›).fault
  · cases step with
    | gap =>
      exact envelope (by simpa only [RuleRunner.Rules.permitsNativeGap, config] using
        (‹Original.permitsNativeGap s (.fleet (enqueue key)) _›))
    | gapDropChildFailureDuty => cases (‹RuleRunner.ChildFailureDrop _ _ _ _ _›).fault

/-- A recorded parent admission timer uses the boot limits, current relation,
held slot, and the runner's sampled clock, including at an enqueue across a gap. -/
theorem certifiedParentTimerSafe (r : Runner Original) (input : InputTrace)
    (configured : (r.state 0).native.limits = some input.limits) : ParentTimerSafe r (project r input) := by
  intro n key seen fresh written
  change timedEvent (r.event n) = some (enqueue key) at seen
  have actual := r.nativeStepAt n (r.event n) rfl (by
    intro sender wrong
    rw [wrong] at seen
    cases seen)
  have policy : r.policy n = Original := by simp [Runner.policy]
  rw [policy] at actual
  have native := parentEnvelopeAtStep actual ((r.configurationIsImmutable n).trans configured) seen
  cases stored : (fleet (r.state (n + 1))).engine.pending key with
  | none => exact (written stored).elim
  | some entry =>
    change NativeTiming.parentDue r.limits (timed (r.state n)) key
    have same : r.limits = input.limits := by simp [Runner.limits, configured]
    rw [same]
    exact (native entry fresh stored).1

/-- Correlated terminal progress is a no-stranding witness even during a
process crash; this never needs same-sample eligibility of the handler. -/
theorem pendingTerminalCoversWorkingIssue (r : Runner Original) (b : Boundary)
    (terminal : r9C r) (n id : Nat) (req : TerminalRequest) (key : EscalationKey)
    (sent : (fleet (r.state n)).finalRequests id = some req) (same : req.key = key)
    (pending : (fleet (r.state n)).finalReplies id = none) : ExecutableDuty r b n key := by
  obtain ⟨m, later, act, saved, openReq, commit, refuse⟩ := terminal.2 n id req sent pending
  refine Or.inr (Or.inr (Or.inr (Or.inr (Or.inl ⟨id, req, sent, same, pending, m, later, act, saved, openReq, ?_⟩))))
  by_cases ready : req.ready (world (r.state m))
  · rw [(commit ready).1]
    intro impossible
    cases impossible
  · rw [(refuse ready).1]
    intro impossible
    cases impossible

#print axioms certifiedParentTimerSafe
#print axioms pendingTerminalCoversWorkingIssue

end Engine.V7.Contracts.Proofs.R9

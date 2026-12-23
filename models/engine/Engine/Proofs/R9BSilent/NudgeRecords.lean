import Engine.Proofs.R9.SilentService

namespace Engine.V7.Contracts.Proofs.R9BSilent

open Engine.V6 TimedFleet

private abbrev nudgeLabel (id : Nat) : TimedFleet.Event := .base (.engine (.engine (.nudgeArchitect id)))

private theorem nudgeRoute {event : RuleRunner.Event} {id : Nat}
    (label : timedEvent event = some (nudgeLabel id)) :
    event = .fleet (nudgeLabel id) ∨ event = .gap (.fleet (nudgeLabel id)) := by
  cases event <;> try contradiction
  case fleet e => exact Or.inl (congrArg RuleRunner.Event.fleet (Option.some.inj label))
  case gap e =>
    cases e <;> try contradiction
    exact Or.inr (congrArg (fun a => RuleRunner.Event.gap (.fleet a)) (Option.some.inj label))
  case duties e =>
    cases e with
    | delivery duty id => cases duty <;> cases label
    | _ => cases label
  case dutyInput duty _ => cases duty <;> cases label
  all_goals cases label

private theorem exactNudgeGuard {s t : RuleRunner.State} {p event limits id}
    (configured : s.native.limits = some limits) (step : RuleRunner.Step Original s p event t)
    (label : timedEvent event = some (nudgeLabel id)) :
    Original.permitsNativeFleet s (nudgeLabel id) t.fleet := by
  rcases nudgeRoute label with rfl | rfl
  · cases step <;> assumption
  · cases step
    expose_names
    simpa only [RuleRunner.Rules.permitsNativeGap, configured] using native

/-- The actual routed nudge identifies this exact open duty, its installed
reader, and the daemon's pre-step clock; service alone provides none of these. -/
theorem selectedNudgeUsesSample (r : Runner Original) (n id : Nat) (limits : Limits)
    (configured : (r.state n).native.limits = some limits) (selected : Nudged r n id) :
    (world (r.state (n + 1))).daemon.nudged id = some (timed (r.state n)).now ∧
    ∃ owed attempt, (world (r.state n)).dispatch.obligations id = some owed ∧
      (world (r.state n)).dispatch.decided id = none ∧ (timed (r.state n)).current owed.key ∧
      NativeSilentArchitect (r.state n) owed.key attempt := by
  have label : timedEvent (r.event n) = some (nudgeLabel id) := selected
  have actual := r.nativeStepAt n (r.event n) rfl (by intro a bad; rw [bad] at label; cases label)
  have pinned : r.policy n = Original := by simp [Runner.policy]
  rw [pinned] at actual
  have gate := exactNudgeGuard configured actual label
  rw [RuleRunner.Rules.permitsNativeFleet, configured] at gate
  obtain ⟨_, ⟨owed, attempt, stored, pending, current, reader, owned⟩, stamp, _⟩ := gate
  exact ⟨stamp, owed, attempt, stored, pending, current, reader, owned⟩

#print axioms selectedNudgeUsesSample

end Engine.V7.Contracts.Proofs.R9BSilent

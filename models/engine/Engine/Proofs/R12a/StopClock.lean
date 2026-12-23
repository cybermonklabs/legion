import Engine.Proofs.R12a.CloseFork

namespace Engine.V7.Contracts.Proofs.R12a.StopContinuation

open Engine.V6 TimedFleet

def clockSample (s : RuleRunner.State) (now : Nat) : RuleRunner.State := { s with fleet := { s.fleet with now } }

theorem unstampedClockTick (rules : Rules) (s : RuleRunner.State) (now : Nat)
    (unattached : s.modeIssue = none) (untracked : s.gap = none) (parent : rules.parent = .original)
    (limits : NativeTiming.Limits) (configured : s.native.limits = some limits)
    (unbuffered : s.native.pendingInput = none) (uncharged : s.native.pendingRelease = none)
    (noWorker : ∀ id a, (world s).daemon.attempts id = some a → a.role = .worker → a.phase = .running → False)
    (sender : RuleRunner.SenderState) :
    ComposedStep rules (clockSample s now) sender .daemon (.fleet .tick) none (clockSample s (now + 1)) sender := by
  let a := clockSample s now
  let b := clockSample s (now + 1)
  have charge : NativeTiming.meters a.fleet a.native.spent b.fleet.now = a.native.spent := by
    funext id
    unfold NativeTiming.meters
    split
    · rename_i _ key active
      exact (noWorker id ⟨key, .worker, .running⟩ active rfl rfl).elim
    · simp
  have unchanged : a.native.captureFleet a.fleet .tick b.fleet = a.native :=
    ReadyClose.nativeTick _ _ _
      (by change s.native.limits.isSome = true; rw [configured]; rfl) uncharged charge
  have permitted : rules.permitsDrainFleet a .tick b.fleet := by
    have cfg : a.native.limits = some limits := configured
    simp only [RuleRunner.Rules.permitsDrainFleet, cfg]
    refine ⟨fun _ x h => ⟨x, h, rfl, rfl⟩, ?_, ?_⟩
    · rintro _ ⟨kind, _⟩ _ absent
      cases kind <;> cases absent
    · rintro _ ⟨kind, _⟩ absent
      cases kind <;> cases absent
  have normal : rules.allowsNormal a.native := by
    change rules.allowsNormal s.native
    simp [RuleRunner.Rules.allowsNormal, unbuffered]
  have native : rules.permitsNativeFleet a .tick b.fleet := by
    have cfg : a.native.limits = some limits := configured
    simpa [RuleRunner.Rules.permitsNativeFleet, cfg] using normal
  have step : RuleRunner.Step rules a .daemon (.fleet .tick)
      { a with fleet := b.fleet, native := a.native.captureFleet a.fleet .tick b.fleet } :=
    .fleet a (.native (.tick _)) (by intro _ attached; change s.modeIssue = _ at attached; rw [unattached] at attached; cases attached)
      untracked trivial (Or.inl parent) native permitted
  rw [unchanged] at step
  refine ⟨step, rfl, ?_⟩
  unfold RuleRunner.NativeUrgency.permits
  split <;> exact Or.inr (Or.inl normal)

#print axioms unstampedClockTick

end Engine.V7.Contracts.Proofs.R12a.StopContinuation

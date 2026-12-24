import Engine.Proofs.R12a.GrantReady

namespace Engine.V7.Contracts.Proofs.R12a

open Engine.V6 TimedFleet

inductive LaunchProfile where
  | original | staleParent | lateReport | forcedClose | skippedRecovery
  | droppedWake | replacedWait | releasedWait

def LaunchProfile.fleet : LaunchProfile → Audit.Variant
  | .original => .original
  | .staleParent => .staleParentEffect
  | .lateReport => .acceptsUnapprovedLateReport
  | .forcedClose => .refusesReadyClose
  | .skippedRecovery => .skipsArchitectRecovery
  | .droppedWake => .dropsWake
  | .replacedWait => .replacesPersonWait
  | .releasedWait => .releasesSlotOnRegisteredWait

def LaunchProfile.rules (profile : LaunchProfile) : Rules := { fleet := profile.fleet }

private inductive GrantFleetLabel : TimedFleet.Event → Prop where
  | create : GrantFleetLabel (.base (.engine (.engine (.create 0))))
  | reserve : GrantFleetLabel (.base (.admission (.reserve 3)))
  | grant : GrantFleetLabel (.base (.admission (.reply 3)))
  | start : GrantFleetLabel (.start ⟨0, 0⟩ 3)
  | send : GrantFleetLabel (.send 3)

private def OnLaunch : RuleRunner.Event → Prop
  | .fleet e => GrantFleetLabel e
  | .eligibility _ | .ingress (.ready _) | .acceptReady _ => True
  | _ => False

private theorem launchAuthority (profile : LaunchProfile) {s : TimedFleet.State} {k role}
    (authority : Original.authorizesStartAction s k role) : profile.rules.authorizesStartAction s k role := by
  rcases authority with current | ⟨impossible, _⟩
  · exact Or.inl current
  · cases impossible

private theorem launchFleetGate (profile : LaunchProfile) {s : RuleRunner.State} {f : TimedFleet.State}
    {e : TimedFleet.Event} (label : GrantFleetLabel e) (empty : s.native.pendingInput = none)
    (authority : Original.permitsNativeFleet s e f) : profile.rules.permitsNativeFleet s e f := by
  have normal : profile.rules.allowsNormal s.native := by simp [RuleRunner.Rules.allowsNormal, empty]
  have competing : profile.rules.permitsCompetingStart s := by
    cases profile <;> trivial
  cases cfg : s.native.limits with
  | none => cases profile <;> simp [RuleRunner.Rules.permitsNativeFleet, cfg, LaunchProfile.rules, LaunchProfile.fleet]
  | some limits =>
    simp only [RuleRunner.Rules.permitsNativeFleet, cfg] at authority ⊢
    obtain ⟨_, allowed⟩ := authority
    refine ⟨normal, ?_⟩
    cases label
    · trivial
    · trivial
    · trivial
    · exact ⟨competing, allowed.2.1, allowed.2.2.1, allowed.2.2.2⟩
    · exact ⟨competing, fun a seen => ⟨launchAuthority profile (allowed.2 a seen).1, (allowed.2 a seen).2⟩⟩

private theorem launchLift (profile : LaunchProfile) {s t : RuleRunner.State} {p e}
    (step : RuleRunner.Step Original s p e t) (event : OnLaunch e)
    (unbuffered : e = .acceptReady 3 ∨ s.native.pendingInput = none) :
    RuleRunner.Step profile.rules s p e t := by
  cases step <;> try exact event.elim
  case fleet =>
    have native := Audit.originalStep ‹Audit.MoveWith .original _ _ _ _›
    have empty := unbuffered.resolve_left (by intro bad; cases bad)
    exact .fleet _ (.native native) (by assumption) (by assumption) (by assumption) (by assumption)
      (launchFleetGate profile event empty (by assumption)) (by assumption)
  case admission =>
    have empty := unbuffered.resolve_left (by intro bad; cases bad)
    exact .admission _ (by assumption) (by assumption) (by assumption) (by assumption) (by assumption)
      (launchFleetGate profile event empty (by assumption)) (by assumption)
  case parent =>
    have empty := unbuffered.resolve_left (by intro bad; cases bad)
    exact .parent _ (by assumption) (by assumption) (by assumption) (by assumption)
      (launchFleetGate profile event empty (by assumption)) (by assumption)
  case dropChildFailureDuty =>
    cases (‹RuleRunner.ChildFailureDrop _ _ _ _ _›).fault
  case ingress => exact .ingress _ _ (by assumption)
  case acceptReady id ticket next buffered pending sent current timely receives mode drain =>
    exact .acceptReady _ id ticket next buffered pending sent ⟨launchAuthority profile current.1, current.2⟩
      timely receives mode drain
  case eligibility =>
    have native := Audit.originalStep ‹Audit.MoveWith .original _ _ _ _›
    exact .eligibility _ _ (by assumption) (.native native) (by assumption) (by assumption) (by assumption) (by assumption)

def architectTapeState (merge : OpaqueMerge.State) (n : Nat) : RuleRunner.State :=
  if n ≤ 6 then RuleRunner.grantLaunchState merge n else
    if n = 7 then architectBuffered merge else architectRunning merge

def architectTapeEvent (n : Nat) : RuleRunner.Event :=
  if n < 6 then RuleRunner.grantLaunchEvent n else
    if n = 6 then .ingress (.ready 3) else .acceptReady 3

def architectTapeOwner (n : Nat) : Part :=
  if n < 6 then RuleRunner.grantLaunchOwner n else .daemon

/-- The same real configured launch from empty boot remains executable under
these selected faults, before any of them is exercised. -/
theorem architectTapeStep (merge : OpaqueMerge.State) (profile : LaunchProfile) (n : Nat) (within : n < 8) :
    ComposedStep profile.rules (architectTapeState merge n) {} (architectTapeOwner n) (architectTapeEvent n)
      none (architectTapeState merge (n + 1)) {} := by
  have known := stopResumePrefixStep merge n (by omega)
  have same : ComposedStep Original (architectTapeState merge n) {} (architectTapeOwner n) (architectTapeEvent n)
      none (architectTapeState merge (n + 1)) {} := by
    by_cases early : n < 6
    · have src : n ≤ 6 := by omega
      have dst : n + 1 ≤ 6 := by omega
      simpa only [architectTapeState, architectTapeEvent, architectTapeOwner, stopResumeState, stopResumeEvent,
        stopResumeOwner, early, src, dst, ite_true] using known
    · have remaining : n = 6 ∨ n = 7 := by omega
      rcases remaining with h | h <;> subst n <;> exact known
  have label : OnLaunch (architectTapeEvent n) := by
    rcases n with _ | (_ | (_ | (_ | (_ | (_ | (_ | (_ | n)))))))
    · exact .create
    · trivial
    · exact .reserve
    · exact .grant
    · exact .start
    · exact .send
    · trivial
    · trivial
    · omega
  have buffer : architectTapeEvent n = .acceptReady 3 ∨ (architectTapeState merge n).native.pendingInput = none := by
    by_cases handling : n = 7
    · subst n
      exact Or.inl rfl
    · right
      rcases n with _ | (_ | (_ | (_ | (_ | (_ | (_ | (_ | n))))))) <;> first | rfl | omega
  refine ⟨launchLift profile same.1 label buffer, rfl, ?_⟩
  rcases buffer with handling | empty
  · have index : n = 7 := by
      rcases n with _ | (_ | (_ | (_ | (_ | (_ | (_ | (_ | n))))))) <;>
        first | rfl | omega | cases handling
    subst n
    cases profile <;> exact Or.inr (Or.inr ⟨.ready 3, rfl, Or.inl rfl⟩)
  · cases profile <;> exact Or.inr (Or.inl (by simp [RuleRunner.Rules.allowsNormal, empty]))

#print axioms architectTapeStep

end Engine.V7.Contracts.Proofs.R12a

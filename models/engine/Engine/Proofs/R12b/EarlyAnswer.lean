import Engine.Contracts

namespace Engine.V7.Proofs.R12b

open Engine.V6 Contracts TimedFleet

def dropsWakeRules : Rules := { fleet := .dropsWake }

private def wake (i : IssueId) : TimedFleet.Event := .base (.engine (.engine (.wakePersonWait i)))
private def wakeFleet (s : RuleRunner.State) (i : IssueId) : TimedFleet.State :=
  { s.fleet with fleet := { (fleet s) with engine := { (fleet s).engine with world := {
    (world s) with daemon := { (world s).daemon with personWaits := put (world s).daemon.personWaits i none } } } } }
private def captured (s : RuleRunner.State) (i : IssueId) (t : TimedFleet.State) : RuleRunner.State :=
  { s with fleet := t, native := s.native.captureFleet s.fleet (wake i) t }

/-- Concrete wake end state, including the native capture in each arm. -/
def wakeResult (s : RuleRunner.State) (i : IssueId) (drops : Bool) : RuleRunner.State :=
  captured s i (if drops then s.fleet else wakeFleet s i)

/-- The registered wait has a real answer, so the original wake clears it
and keeps the admitted slot. The selected fault takes the exact same label
and leaves the wait present; servicing a label alone cannot certify a wake. -/
theorem registeredWaitWakeResults (s : RuleRunner.State) (key : EscalationKey) (id : Nat)
    (registered : RegisteredWait s key id) (answered : (world s).dispatch.personAnswers id = some ())
    (held : (fleet s).hasAdmittedSlot key) (unattached : s.modeIssue = none)
    (unguarded : s.gap = none) (unbuffered : s.native.pendingInput = none)
    (owns : RuleRunner.nativeDeciderOwns s.native.drain s.fleet key) :
    RuleRunner.Step Original s .daemon (.fleet (wake key.issue)) (wakeResult s key.issue false) ∧
    RuleRunner.Step dropsWakeRules s .daemon (.fleet (wake key.issue)) (wakeResult s key.issue true) ∧
    (world (wakeResult s key.issue false)).daemon.personWaits key.issue = none ∧
    (fleet (wakeResult s key.issue false)).hasAdmittedSlot key ∧
    (world (wakeResult s key.issue true)).daemon.personWaits key.issue = some id ∧
    (fleet (wakeResult s key.issue true)).hasAdmittedSlot key := by
  obtain ⟨ask, asked, askKey, _, waitAt, row, found, current, active⟩ := registered
  have actual : TimedFleet.Step s.fleet .daemon (wake key.issue) (wakeFleet s key.issue) :=
    .base _ _ _ _ (.engine _ _ _ _ (.engine _ _ _ _ (.wakePersonWait _ key.issue id waitAt answered) rfl)
      trivial trivial) trivial ⟨id, ask, row, waitAt, answered, asked, found, askKey.trans current, active⟩
  have mode (f : TimedFleet.State) : s.keepsMode f := by
    intro _ present
    rw [unattached] at present
    cases present
  have native (rules : Rules) (f : TimedFleet.State) : rules.permitsNativeFleet s (wake key.issue) f := by
    cases limits : s.native.limits with
    | none => simp [RuleRunner.Rules.permitsNativeFleet, limits, wake]
    | some limit =>
      simp only [RuleRunner.Rules.permitsNativeFleet, limits, wake, RuleRunner.Rules.allowsNormal, unbuffered]
      have heldAsk : (fleet s).hasAdmittedSlot ask.key := by rw [askKey]; exact held
      have ownedAsk : RuleRunner.nativeDeciderOwns s.native.drain s.fleet ask.key := by rw [askKey]; exact owns
      exact ⟨trivial, id, ask, waitAt, asked, answered, congrArg EscalationKey.issue askKey, heldAsk, Or.inl ownedAsk⟩
  have permit (rules : Rules) (f : TimedFleet.State)
      (rows : (NativeDrain.world f).dispatch.issues = (world s).dispatch.issues) :
      rules.permitsDrainFleet s (wake key.issue) f := by
    cases limits : s.native.limits with
    | none => simp [RuleRunner.Rules.permitsDrainFleet, limits]
    | some bound =>
      simp only [RuleRunner.Rules.permitsDrainFleet, limits]
      refine ⟨fun i x found => ⟨x, (congrFun rows i).trans found, rfl, rfl⟩, ?_, ?_⟩
      · rintro i ⟨kind, index⟩ effect captured
        cases kind <;> cases captured
      · rintro i ⟨kind, index⟩ committed
        cases kind <;> cases committed
  refine ⟨?_, ?_, ?_, held, waitAt, held⟩
  · exact .fleet s (.native actual) (RuleRunner.State.keepsModeAtOfKeepsMode (mode _))
      unguarded trivial (Or.inl rfl) (native _ _) (permit _ _ rfl)
  · exact .fleet s (.dropsWake _ _ _ rfl actual) (RuleRunner.State.keepsModeAtOfKeepsMode (mode _))
      unguarded trivial (Or.inl rfl) (native _ _) (permit _ _ rfl)
  · change put (world s).daemon.personWaits key.issue none key.issue = none
    simp [put]

theorem answeredWaitWakeResults (s : RuleRunner.State) (key : EscalationKey) (id : Nat)
    (registered : CurrentWait s key id) (answered : (world s).dispatch.personAnswers id = some ())
    (held : (fleet s).hasAdmittedSlot key) (unattached : s.modeIssue = none)
    (unguarded : s.gap = none) (unbuffered : s.native.pendingInput = none)
    (owns : RuleRunner.nativeDeciderOwns s.native.drain s.fleet key) :
    RuleRunner.Step Original s .daemon (.fleet (wake key.issue)) (wakeResult s key.issue false) ∧
    RuleRunner.Step dropsWakeRules s .daemon (.fleet (wake key.issue)) (wakeResult s key.issue true) ∧
    (world (wakeResult s key.issue false)).daemon.personWaits key.issue = none ∧
    (fleet (wakeResult s key.issue false)).hasAdmittedSlot key ∧
    (world (wakeResult s key.issue true)).daemon.personWaits key.issue = some id ∧
    (fleet (wakeResult s key.issue true)).hasAdmittedSlot key := by
  obtain ⟨ask, asked, askKey, authored, waitAt, _, current⟩ := registered
  exact registeredWaitWakeResults s key id ⟨ask, asked, askKey, authored, waitAt, current⟩
    answered held unattached unguarded unbuffered owns

#print axioms registeredWaitWakeResults

theorem answeredWaitWakeFork (s : RuleRunner.State) (key : EscalationKey) (id : Nat)
    (registered : CurrentWait s key id) (answered : (world s).dispatch.personAnswers id = some ())
    (held : (fleet s).hasAdmittedSlot key) (unattached : s.modeIssue = none)
    (unguarded : s.gap = none) (unbuffered : s.native.pendingInput = none)
    (owns : RuleRunner.nativeDeciderOwns s.native.drain s.fleet key) :
    ∃ good bad,
      RuleRunner.Step Original s .daemon (.fleet (wake key.issue)) good ∧
      RuleRunner.Step dropsWakeRules s .daemon (.fleet (wake key.issue)) bad ∧
      (world good).daemon.personWaits key.issue = none ∧ (fleet good).hasAdmittedSlot key ∧
      (world bad).daemon.personWaits key.issue = some id ∧ (fleet bad).hasAdmittedSlot key :=
  ⟨_, _, answeredWaitWakeResults s key id registered answered held unattached unguarded unbuffered owns⟩

/-- Leaving an actual answered wait unwoken refutes the row's wake-progress
claim, even if the mutant takes the wake label indefinitely. -/
theorem earlyAnswerWithoutWakeRefutesReplay {rules : Rules} {r : Runner rules} {b : Boundary}
    {n : Nat} {w : EscalationKey × Nat} (registered : PersonCase r n w true)
    (stuck : ∀ m ≥ n, ¬ IssueReplaced r m w.1 ∧ ¬ WakeOn r m w)
    (noLegacy : ∀ m ≥ n, ¬ LegacyWakeHandoff r n m w.1 w.2)
    (joint : JointWakeAvailability r n w.1 w.2) : ¬ replay r b := by
  intro safe
  have atRegistration : RegisteredWait (r.state n) w.1 w.2 := by
    obtain ⟨ask, asked, key, authored, accepted, _, current⟩ := registered.1
    exact ⟨ask, asked, key, authored, accepted, current⟩
  rcases safe.1.2.2.1 n w.1 w.2 atRegistration registered.2.2 with responsibilityEnded | native
  · obtain ⟨m, later, replaced | handedOff⟩ := responsibilityEnded
    · exact (stuck m later).1 replaced
    · exact noLegacy m later handedOff
  · obtain ⟨m, later, ⟨seen, wait, _, removed, held, _⟩, _⟩ := native joint
    obtain ⟨_, _, _, _, pending, _⟩ := wait
    exact (stuck m later).2 ⟨pending, seen, removed, held⟩

#print axioms wakeResult
#print axioms answeredWaitWakeResults
#print axioms answeredWaitWakeFork
#print axioms earlyAnswerWithoutWakeRefutesReplay

end Engine.V7.Proofs.R12b

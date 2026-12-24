import Engine.Contracts

namespace Engine.V7.Proofs.R12b.AttemptEnd

open Engine.V6 Contracts TimedFleet

def label (id : SessionId) : TimedFleet.Event := .base (.engine (.engine (.attemptEnded id)))

private def endedFleet (s : RuleRunner.State) (id : SessionId) (a : Attempt) : TimedFleet.State :=
  let w := world s
  { s.fleet with fleet := { (fleet s) with engine := { (fleet s).engine with world :=
    { w with daemon := { w.daemon with attempts := put w.daemon.attempts id (some { a with phase := .ended }) } } } } }

def state (s : RuleRunner.State) (id : SessionId) (a : Attempt) : RuleRunner.State :=
  let f := endedFleet s id a
  { s with fleet := f, native := s.native.captureFleet s.fleet (label id) f }

/-- Actual process end. The underlying issue and all Dispatch rows are
unchanged; this does not authorize an issue stop or a new architect. -/
theorem step {rules : Rules} {s : RuleRunner.State} {id : SessionId} {a : Attempt}
    (found : (world s).daemon.attempts id = some a) (running : a.phase = .running)
    (unattached : s.modeIssue = none) (ungapped : s.gap = none)
    (unbuffered : s.native.pendingInput = none) (parent : rules.parent.keeps (label id)) :
    RuleRunner.Step rules s .daemon (.fleet (label id)) (state s id a) := by
  let f := endedFleet s id a
  have move : TimedFleet.Step s.fleet .daemon (label id) f :=
    .base _ _ _ _ (.engine _ _ _ _ (.engine _ _ _ _
      (.endAttempt _ id a found (by rw [running]; decide)) rfl) trivial trivial)
      trivial ⟨a, found, running⟩
  have native : rules.permitsNativeFleet s (label id) f := by
    cases cfg : s.native.limits with
    | none => simp only [RuleRunner.Rules.permitsNativeFleet, cfg, label, ite_self]
    | some limits =>
      simp only [RuleRunner.Rules.permitsNativeFleet, cfg, label, RuleRunner.Rules.allowsNormal, unbuffered]
      exact ⟨trivial, trivial⟩
  have drain : rules.permitsDrainFleet s (label id) f := by
    cases cfg : s.native.limits with
    | none => simp only [RuleRunner.Rules.permitsDrainFleet, cfg]
    | some limits =>
      simp only [RuleRunner.Rules.permitsDrainFleet, cfg]
      refine ⟨fun _ row observed => ⟨row, observed, rfl, rfl⟩, ?_, ?_⟩
      · rintro _ ⟨kind, _⟩ _ queued; cases kind <;> cases queued
      · rintro _ ⟨kind, _⟩ committed; cases kind <;> cases committed
  exact .fleet _ (.native move) (by intro _ attached; rw [unattached] at attached; cases attached)
    ungapped trivial parent native drain

theorem replacesAttemptOnly (s : RuleRunner.State) (id : SessionId) (a : Attempt) :
    (world (state s id a)).dispatch = (world s).dispatch ∧
    (world (state s id a)).daemon.personWaits = (world s).daemon.personWaits ∧
    (fleet (state s id a)).engine.owed = (fleet s).engine.owed ∧
    (world (state s id a)).daemon.attempts id = some { a with phase := .ended } := by
  refine ⟨rfl, rfl, rfl, ?_⟩
  change put (world s).daemon.attempts id (some { a with phase := .ended }) id = _
  simp [put]

#print axioms label
#print axioms state
#print axioms step
#print axioms replacesAttemptOnly

end Engine.V7.Proofs.R12b.AttemptEnd

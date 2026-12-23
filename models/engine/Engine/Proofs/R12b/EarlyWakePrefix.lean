import Engine.Proofs.R12b.EarlyAnswerHistory

namespace Engine.V7.Proofs.R12b.EarlyAnswerTrace

open Engine.V6 Contracts FairContinuation

private def wake : RuleRunner.Event := .fleet (.base (.engine (.engine (.wakePersonWait 0))))

private def withWake {rules : Rules} (p : Prefix rules 13) (next : RuleRunner.State)
    (move : RuleRunner.Step rules (p.state 13) .daemon wake next)
    (mail : p.sender 13 = {}) (normal : RuleRunner.NativeUrgency.permits rules (p.state 13) wake) : Prefix rules 14 where
  state n := if n = 14 then next else p.state n
  sender n := if n = 14 then {} else p.sender n
  owner n := if n = 13 then .daemon else p.owner n
  event n := if n = 13 then wake else p.event n
  senderEvent n := if n = 13 then none else p.senderEvent n
  valid n prior := by
    by_cases earlier : n < 13
    · have notFork : n ≠ 13 := by omega
      have notAfter : n ≠ 14 := by omega
      have beforeAfter : n + 1 ≠ 14 := by omega
      simpa only [ite_eq_right notFork, ite_eq_right notAfter, ite_eq_right beforeAfter] using p.valid n earlier
    · have fork : n = 13 := by omega
      subst n
      change ComposedStep rules (p.state 13) (p.sender 13) .daemon wake none next {}
      rw [mail]
      exact ⟨move, rfl, normal⟩

def wakeCut (merge : OpaqueMerge.State) (drops : Bool) : RuleRunner.State :=
  wakeResult ((earlyPrefix merge drops).state 13) 0 drops

private theorem wakeEdge (merge : OpaqueMerge.State) (drops : Bool) :
    RuleRunner.Step (rules drops) ((earlyPrefix merge drops).state 13) .daemon wake (wakeCut merge drops) := by
  obtain ⟨_, _, _, _, _, _, _, _, _, _, _, wait, answered, held⟩ :=
    authoredAnswerBeforeRegistration merge false
  have edges := answeredWaitWakeResults ((earlyPrefix merge false).state 13) ⟨0, 0⟩ 2 wait answered held
    rfl rfl rfl ⟨_, rfl, rfl, rfl, rfl, rfl⟩
  cases drops
  · exact edges.1
  · exact edges.2.1

def wakePrefix (merge : OpaqueMerge.State) (drops : Bool) : Prefix (rules drops) 14 :=
  withWake (earlyPrefix merge drops) (wakeCut merge drops) (wakeEdge merge drops) rfl
    (by cases drops <;> exact Or.inr (Or.inl trivial))

theorem wakePrefixEnds (merge : OpaqueMerge.State) (drops : Bool) :
    (wakePrefix merge drops).state 14 = wakeCut merge drops ∧ (wakePrefix merge drops).sender 14 = {} := by
  constructor <;> rfl

#print axioms wakeCut
#print axioms wakePrefix
#print axioms wakePrefixEnds

/-- The first common edge after the answered wait is a real wake in both
variants. The original clears the registered wait and the mutant does not. -/
theorem wakePrefixComparison (merge : OpaqueMerge.State) :
    let good := wakePrefix merge false
    let bad := wakePrefix merge true
    (∀ n ≤ 13, good.state n = bad.state n ∧ good.sender n = bad.sender n) ∧
    (∀ n < 13, good.owner n = bad.owner n ∧ good.event n = bad.event n ∧ good.senderEvent n = bad.senderEvent n) ∧
    good.event 13 = wake ∧ bad.event 13 = wake ∧
    (world (good.state 12)).dispatch.personAnswers 2 = some () ∧
    (world (good.state 12)).agents.personWaitIntents 0 = some 2 ∧
    (world (good.state 12)).daemon.personWaits 0 = none ∧
    CurrentWait (good.state 13) ⟨0, 0⟩ 2 ∧ CurrentWait (bad.state 13) ⟨0, 0⟩ 2 ∧
    (world (good.state 14)).daemon.personWaits 0 = none ∧ (fleet (good.state 14)).hasAdmittedSlot ⟨0, 0⟩ ∧
    (world (bad.state 14)).daemon.personWaits 0 = some 2 ∧ (fleet (bad.state 14)).hasAdmittedSlot ⟨0, 0⟩ := by
  obtain ⟨_, _, _, _, _, _, _, answered, written, absent, _, registered, answerAtWait, held⟩ :=
    authoredAnswerBeforeRegistration merge false
  obtain ⟨_, _, removed, goodSlot, waiting, badSlot⟩ :=
    answeredWaitWakeResults ((earlyPrefix merge false).state 13) ⟨0, 0⟩ 2 registered answerAtWait held
      rfl rfl rfl ⟨_, rfl, rfl, rfl, rfl, rfl⟩
  refine ⟨?_, ?_, rfl, rfl, answered, written, absent, registered, registered,
    removed, goodSlot, waiting, badSlot⟩
  · intro n early
    have notAfter : n ≠ 14 := by omega
    exact ⟨by simpa only [wakePrefix, withWake, ite_eq_right notAfter] using (earlyPrefixSameHistory merge n).1,
      by simp only [wakePrefix, withWake, ite_eq_right notAfter] <;> rfl⟩
  · intro n early
    have notFork : n ≠ 13 := by omega
    obtain ⟨_, sameOwner, sameEvent⟩ := earlyPrefixSameHistory merge n
    exact ⟨by simpa only [wakePrefix, withWake, ite_eq_right notFork] using sameOwner,
      by simpa only [wakePrefix, withWake, ite_eq_right notFork] using sameEvent,
      by simp only [wakePrefix, withWake, ite_eq_right notFork] <;> rfl⟩

theorem authoredWakeComparisonPrefix (merge : OpaqueMerge.State) :
    ∃ (good : Prefix Original 14) (bad : Prefix dropsWakeRules 14),
      (∀ n ≤ 13, good.state n = bad.state n ∧ good.sender n = bad.sender n) ∧
      (∀ n < 13, good.owner n = bad.owner n ∧ good.event n = bad.event n ∧ good.senderEvent n = bad.senderEvent n) ∧
      good.event 13 = wake ∧ bad.event 13 = wake ∧
      (world (good.state 12)).dispatch.personAnswers 2 = some () ∧
      (world (good.state 12)).agents.personWaitIntents 0 = some 2 ∧
      (world (good.state 12)).daemon.personWaits 0 = none ∧
      CurrentWait (good.state 13) ⟨0, 0⟩ 2 ∧ CurrentWait (bad.state 13) ⟨0, 0⟩ 2 ∧
      (world (good.state 14)).daemon.personWaits 0 = none ∧ (fleet (good.state 14)).hasAdmittedSlot ⟨0, 0⟩ ∧
      (world (bad.state 14)).daemon.personWaits 0 = some 2 ∧ (fleet (bad.state 14)).hasAdmittedSlot ⟨0, 0⟩ :=
  ⟨wakePrefix merge false, wakePrefix merge true, wakePrefixComparison merge⟩

#print axioms authoredWakeComparisonPrefix
#print axioms wakePrefixComparison

end Engine.V7.Proofs.R12b.EarlyAnswerTrace

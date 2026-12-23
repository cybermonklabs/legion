import Engine.Proofs.R12a.StartFair

namespace Engine.V7.Contracts.Proofs.R12a.StartFork

open Engine.V6 TimedFleet FairContinuation

private def sampleBeforeReboot (n : Nat) : Nat := if n ≤ 4 then n else n - 1

/-- Keep every original edge, adding one composed reboot edge after the
   durable grant has been written and before either launch arm runs. -/
private def insertReboot {rules : Rules} {length : Nat} (p : Prefix rules length) (afterGrant : 4 ≤ length)
    (reboot : ComposedStep rules (p.state 4) (p.sender 4) .daemon
      (.fleet (.base (.engine (.engine .reboot)))) none (p.state 4) (p.sender 4)) : Prefix rules (length + 1) where
  state n := p.state (sampleBeforeReboot n)
  sender n := p.sender (sampleBeforeReboot n)
  owner n := if n = 4 then .daemon else p.owner (sampleBeforeReboot n)
  event n := if n = 4 then .fleet (.base (.engine (.engine .reboot))) else p.event (sampleBeforeReboot n)
  senderEvent n := if n = 4 then none else p.senderEvent (sampleBeforeReboot n)
  valid n within := by
    by_cases early : n < 4
    · simpa only [sampleBeforeReboot, show n ≤ 4 by omega, show n + 1 ≤ 4 by omega,
        show n ≠ 4 by omega, ite_true, ite_false] using p.valid n (by omega)
    by_cases rebootNow : n = 4
    · subst n
      exact reboot
    have past : 4 < n := by omega
    simpa only [sampleBeforeReboot, rebootNow, show ¬ n ≤ 4 by omega, show ¬ n + 1 ≤ 4 by omega,
      ite_false, show n + 1 - 1 = (n - 1) + 1 by omega] using p.valid (n - 1) (by omega)

noncomputable def recoveringCrashPrefix (merge : OpaqueMerge.State) : Prefix Original 20 :=
  insertReboot (recoveringPrefix merge) (by decide)
    ⟨rebootPreservesGrant merge Original rfl, rfl, Or.inr (Or.inl trivial)⟩

noncomputable def missedCrashPrefix (merge : OpaqueMerge.State) : Prefix fault 17 :=
  insertReboot (missedPrefix merge) (by decide)
    ⟨rebootPreservesGrant merge fault rfl, rfl, Or.inr (Or.inl trivial)⟩

noncomputable def recoveringCrashRun (merge : OpaqueMerge.State) : Runner Original :=
  (recoveringCrashPrefix merge).join (recoveringTail merge) rfl rfl rfl

noncomputable def missedCrashRun (merge : OpaqueMerge.State) : Runner fault :=
  (missedCrashPrefix merge).join (missedTail merge) rfl rfl rfl

#print axioms recoveringCrashRun
#print axioms missedCrashRun

theorem recoveringCrashTemporal (merge : OpaqueMerge.State) : Temporal (recoveringCrashRun merge) := by
  apply (recoveringCrashPrefix merge).temporalJoin (recoveringTail merge) rfl rfl rfl ?_
    (recoveringTailTemporal merge)
  intro n _ episode active _
  exact (recoveringNeverReleasing merge (sampleBeforeReboot n) episode active).elim

theorem missedCrashTemporal (merge : OpaqueMerge.State) : Temporal (missedCrashRun merge) := by
  apply (missedCrashPrefix merge).temporalJoin (missedTail merge) rfl rfl rfl ?_
    (missedTailTemporal merge)
  intro n _ episode active _
  exact (missedNeverReleasing merge (sampleBeforeReboot n) episode active).elim

private def GrantCrashAt {rules : Rules} (r : Runner rules) (b : Boundary) : Prop :=
  Seen r 4 (.base (.engine (.engine .reboot))) ∧
    startSlot ∈ (fleet (r.state 4)).occupied ∧ startSlot.route = .needsGrant ∧
    OfferedStart r b 4 startSlot.key ∧
    ∃ grant, (fleet (r.state 4)).grantReplies startSlot.id = some (.committed grant)

theorem recoveringCrashTrigger (merge : OpaqueMerge.State) (b : Boundary) :
    GrantCrashAt (recoveringCrashRun merge) b :=
  ⟨rfl, List.mem_cons_self .., rfl, recoveringOffered merge b, _, rfl⟩

theorem missedCrashTrigger (merge : OpaqueMerge.State) (b : Boundary) :
    GrantCrashAt (missedCrashRun merge) b :=
  ⟨rfl, List.mem_cons_self .., rfl, missedOffered merge b, _, rfl⟩

#print axioms recoveringCrashTemporal
#print axioms missedCrashTemporal
#print axioms recoveringCrashTrigger
#print axioms missedCrashTrigger

private theorem missedCrashFrame (merge : OpaqueMerge.State) (n : Nat) (after : 4 ≤ n) :
    ∃ clock, (missedCrashRun merge).state n = idleAt merge clock := by
  by_cases early : n ≤ 17
  · have atLeast : 4 ≤ sampleBeforeReboot n := by
      unfold sampleBeforeReboot
      split <;> omega
    have atMost : sampleBeforeReboot n ≤ 16 := by
      unfold sampleBeforeReboot
      split <;> omega
    obtain ⟨clock, old⟩ := missedClockFrame merge (sampleBeforeReboot n) atLeast
    have beforeOriginal :=
      (((missedPrefix merge).joinBefore (missedTail merge) rfl rfl rfl).1 _ atMost).1
    have beforeReboot :=
      (((missedCrashPrefix merge).joinBefore (missedTail merge) rfl rfl rfl).1 n early).1
    exact ⟨clock, beforeReboot.trans (beforeOriginal.symm.trans old)⟩
  · have index : n = 17 + (n - 17) := by omega
    rw [index]
    exact ⟨4 + (n - 17) / 2, by simp [missedCrashRun, missedTail]⟩

theorem recoveringCrashOutcome (merge : OpaqueMerge.State) (b : Boundary) :
    SentArchitect (recoveringCrashRun merge) b 4 key := by
  refine ⟨5, by decide, 3, ⟨key, .architect, 1⟩, rfl, rfl,
    ⟨⟨rfl, rfl, rfl⟩, Or.inl ⟨rfl, recoveringOffered merge b⟩⟩,
    6, by decide, rfl, rfl, rfl⟩

theorem missedCrashOutcome (merge : OpaqueMerge.State) (b : Boundary) :
    MissedOwedStart (missedCrashRun merge) b 4 key :=
  missedOutcomeOfFrame merge b rfl (missedCrashFrame merge)

theorem missedCrashBreaksR9A (merge : OpaqueMerge.State) (b : Boundary) : ¬ r9A (missedCrashRun merge) b :=
  missedBreaksR9AOfFrame merge b rfl (missedCrashFrame merge)

theorem crashPrefixMatches (merge : OpaqueMerge.State) :
    (∀ n ≤ 4, (recoveringCrashRun merge).state n = (missedCrashRun merge).state n ∧
      (recoveringCrashRun merge).sender n = (missedCrashRun merge).sender n) ∧
    (∀ n < 4, (recoveringCrashRun merge).owner n = (missedCrashRun merge).owner n ∧
      (recoveringCrashRun merge).event n = (missedCrashRun merge).event n ∧
      (recoveringCrashRun merge).senderEvent n = (missedCrashRun merge).senderEvent n) := by
  constructor
  · intro n before
    rcases n with _ | _ | _ | _ | _ | n <;> first | exact ⟨rfl, rfl⟩ | omega
  · intro n before
    rcases n with _ | _ | _ | _ | n <;> first | exact ⟨rfl, rfl, rfl⟩ | omega

#print axioms recoveringCrashOutcome
#print axioms missedCrashOutcome
#print axioms missedCrashBreaksR9A
#print axioms crashPrefixMatches

end Engine.V7.Contracts.Proofs.R12a.StartFork

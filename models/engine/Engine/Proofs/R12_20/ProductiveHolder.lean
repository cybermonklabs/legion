import Engine.Proofs.R12_20.ProductiveBoot
import Engine.Proofs.R12_20.ProductiveCycle
import Engine.Proofs.R12_20.ProductiveQuietDaemon
import Engine.Proofs.R12_20.ProductiveQuietDispatch
import Engine.Proofs.R12_20.ProductiveScript
import Engine.Proofs.R12_20.ProductiveTemporal
import Engine.Proofs.R12_20.ProductiveTrigger

/-! # R12 row 20, `productiveHolder`

Two slots. The parent waits on its overdue child, and a different admitted
holder keeps the other slot forever while Dispatch commits one of its
decisions in every cycle. The Original pays the child's parent duty; the
mutant that drops it never does. Both runs boot from empty, share every
outside input and every state up to the cut, are causal and fair. -/

namespace Engine.V7.Proofs.R12_20.Productive

open Engine.V6 Contracts TimedFleet FairContinuation R12b

def tailRunner (m : OpaqueMerge.State) (faulty : Bool) : Runner (rulesOf faulty) where
  state := tailAt m faulty
  owner n := tailOwner (n % 10)
  event n := tailEvent faulty (n / 10) (n % 10)
  sender _ := tailMail faulty
  senderEvent _ := none
  valid n := by
    simp only [Nat.not_lt_zero, ite_false]
    exact tailValid m faulty n

theorem tailServed (m : OpaqueMerge.State) (faulty : Bool) (k : Nat) :
    ServedAt (rulesOf faulty) (tailRunner m faulty).state (tailRunner m faulty).sender
      (tailRunner m faulty).owner (tailRunner m faulty).event k :=
  have shape := fun c p hp => nativeShape m faulty c p hp
  ⟨tailDaemonServed m faulty k shape, tailDispatchServed m faulty k shape,
    tailTransportQuiet m faulty k shape, tailDutyServed m faulty k shape, tailScopedQuiet m faulty k shape⟩

theorem tailClock (m : OpaqueMerge.State) (faulty : Bool) : ClockRuns (tailRunner m faulty) := by
  intro n deadline
  refine ⟨10 * (n + deadline), by omega, ?_⟩
  have later := tailNow m faulty (10 * (n + deadline) / 10) (10 * (n + deadline) % 10)
  change deadline ≤ (timed (tailState m faulty (10 * (n + deadline) / 10) (10 * (n + deadline) % 10))).now
  omega

theorem tailReleases (m : OpaqueMerge.State) (faulty : Bool) : ReleaseOperatorService (tailRunner m faulty) := by
  intro n episode active _
  change (fleet (tailState m faulty (n / 10) (n % 10))).release = .active episode at active
  rw [tailRelease] at active
  cases active

theorem tailTemporal (m : OpaqueMerge.State) (faulty : Bool) : Temporal (tailRunner m faulty) :=
  temporalFromServed (tailRunner m faulty) rfl (finish := 0) (fun k _ => tailServed m faulty k)
    (tailClock m faulty) (tailReleases m faulty) rfl

def productiveRun (m : OpaqueMerge.State) (faulty : Bool) : Runner (rulesOf faulty) :=
  (productivePrefix m faulty).join (tailRunner m faulty) rfl (prefixEnds m faulty).1.symm
    (prefixEnds m faulty).2.symm

theorem runStates (m : OpaqueMerge.State) (faulty : Bool) (n : Nat) :
    (productiveRun m faulty).state n = fullState m faulty n := rfl

theorem runSenders (m : OpaqueMerge.State) (faulty : Bool) (n : Nat) :
    (productiveRun m faulty).sender n = fullSender faulty n := rfl

theorem runOwners (m : OpaqueMerge.State) (faulty : Bool) (n : Nat) :
    (productiveRun m faulty).owner n = fullOwner faulty n := rfl

theorem runEvents (m : OpaqueMerge.State) (faulty : Bool) (n : Nat) :
    (productiveRun m faulty).event n = fullEvent faulty n := rfl

theorem runSenderEvents (m : OpaqueMerge.State) (faulty : Bool) (n : Nat) :
    (productiveRun m faulty).senderEvent n = fullSenderEvent faulty n := rfl

theorem runTemporal (m : OpaqueMerge.State) (faulty : Bool) : Temporal (productiveRun m faulty) :=
  (productivePrefix m faulty).temporalJoin (tailRunner m faulty) rfl _ _ (productivePrefixCarry m faulty)
    (tailTemporal m faulty)

theorem runBoots (m : OpaqueMerge.State) (faulty : Bool) : Boots (productiveRun m faulty) :=
  ⟨⟨2, 1, 1, rfl⟩, ⟨.a2, rfl⟩, (by intro _ h; cases h), (by intro _ h; cases h), rfl, rfl⟩

/-- The two runs coincide through the cut. -/
theorem runsAgreeToCut (m : OpaqueMerge.State) :
    (∀ n ≤ 38, (productiveRun m false).state n = (productiveRun m true).state n ∧
      (productiveRun m false).sender n = (productiveRun m true).sender n) ∧
    ∀ n < 38, (productiveRun m false).owner n = (productiveRun m true).owner n ∧
      (productiveRun m false).event n = (productiveRun m true).event n ∧
      (productiveRun m false).senderEvent n = (productiveRun m true).senderEvent n :=
  fullAgreeToCut m

private theorem onlyParentFault : SingleFault { parent := .dropsOverdueChildDuty } := by
  unfold SingleFault
  refine Or.inr ⟨fun h => h rfl, ?_⟩
  refine Or.inr ⟨fun h => h rfl, ?_⟩
  refine Or.inr ⟨fun h => h rfl, ?_⟩
  refine Or.inr ⟨fun h => h rfl, ?_⟩
  refine Or.inr ⟨fun h => h rfl, ?_⟩
  refine Or.inr ⟨fun h => h rfl, ?_⟩
  refine Or.inr ⟨fun h => h rfl, ?_⟩
  refine Or.inl ⟨by decide, ?_⟩
  intro q member
  simp at member
  exact member

private theorem runHolderStays (m : OpaqueMerge.State) (faulty : Bool) (n : Nat) (late : 38 ≤ n) :
    holderSlot ∈ (fleet ((productiveRun m faulty).state n)).occupied :=
  holderStays m faulty n late

private theorem runHolderDecides (m : OpaqueMerge.State) (faulty : Bool) (k : Nat) :
    ∃ n ≥ k, ∃ id d, (world ((productiveRun m faulty).state n)).dispatch.obligations id = some d ∧
      d.key = holderSlot.key ∧ (world ((productiveRun m faulty).state n)).dispatch.decided id = none ∧
      (world ((productiveRun m faulty).state (n + 1))).dispatch.decided id ≠ none :=
  holderDecides m faulty k

/-- The mutant never owes the overdue child's parent duty from the cut on. -/
private theorem mutantOmits (m : OpaqueMerge.State) (n : Nat) (late : 38 ≤ n) :
    duty.current (world ((productiveRun m true).state n)) ∧
      (fleet ((productiveRun m true).state n)).engine.owed duty = none := by
  rw [runStates]
  by_cases early : n ≤ 44
  · have before := (forkFacts m).2 n late early
    by_cases strict : n < 44
    · simpa only [fullState, strict, ite_true] using before
    · have equal : n = 44 := by omega
      subst n
      simp only [fullState, show ¬ (44 < 44) from by decide, ite_false]
      exact tailUnpaid m 0 0
  · simp only [fullState, show ¬ n < 44 by omega, ite_false, tailAt]
    exact tailUnpaid m _ _

theorem productiveHolderOfParentRemedy (original : CertifiedOriginal Temporal ParentRemedy) :
    r12_20_productiveHolder := by
  let merge := OpaqueMerge.initial ⟨⟨0⟩, ⟨0⟩⟩ ⟨⟨0⟩, []⟩
  let good : Runner Original := productiveRun merge false
  let bad : Runner { parent := .dropsOverdueChildDuty } := productiveRun merge true
  let i := productiveTape false
  let j := productiveTape true
  have aBoot : Boots good := runBoots merge false
  have bBoot : Boots bad := runBoots merge true
  have aFit : CausalInputs good i :=
    productiveCausalInputs good (runStates merge false) (runOwners merge false) (runEvents merge false)
      (runSenderEvents merge false)
  have bFit : CausalInputs bad j :=
    productiveCausalInputs bad (runStates merge true) (runOwners merge true) (runEvents merge true)
      (runSenderEvents merge true)
  have aFair : Temporal good := runTemporal merge false
  have bFair : Temporal bad := runTemporal merge true
  have ⟨sameStates, sameMoves⟩ := runsAgreeToCut merge
  have cutState (faulty : Bool) : (productiveRun merge faulty).state 38 = cut merge := rfl
  have trigger (faulty : Bool) (b : Boundary) (limit : b.admissionLimit duty.child.issue = 1) :
      let r := productiveRun merge faulty
      (fleet (r.state 38)).engine.capacity = 2 ∧ parentSlot.key = duty.parent ∧
      holderSlot.key ≠ duty.parent ∧ parentSlot ∈ (fleet (r.state 38)).occupied ∧
      holderSlot ∈ (fleet (r.state 38)).occupied ∧ (fleet (r.state 38)).occupied.length = 2 ∧
      duty.cause = .childOverdue ∧ ParentDue (r.state 38) b duty ∧ (fleet (r.state 38)).engine.owed duty = none ∧
      (∀ n ≥ 38, holderSlot ∈ (fleet (r.state n)).occupied) ∧
      (∀ k ≥ 38, ∃ n ≥ k, ∃ id d, (world (r.state n)).dispatch.obligations id = some d ∧
        d.key = holderSlot.key ∧ (world (r.state n)).dispatch.decided id = none ∧
        (world (r.state (n + 1))).dispatch.decided id ≠ none) := by
    intro r
    have occupied : (fleet (r.state 38)).occupied = [holderSlot, parentSlot] := by
      rw [cutState]; rfl
    obtain ⟨due, unowed⟩ := cutFacts merge faulty b limit
    refine ⟨by rw [cutState]; rfl, rfl, by decide, ?_, ?_, by rw [occupied]; rfl, rfl, ?_, ?_,
      fun n late => holderStays merge faulty n late, fun k _ => holderDecides merge faulty k⟩
    · rw [occupied]; exact List.mem_cons_of_mem _ (List.mem_cons_self ..)
    · rw [occupied]; exact List.mem_cons_self ..
    · exact (runStates merge faulty 38).symm ▸ due
    · exact (runStates merge faulty 38).symm ▸ unowed
  refine ⟨onlyParentFault, original, good, bad, i, j, 38, (duty, parentSlot, holderSlot), aBoot, bBoot,
    aFit, bFit, rfl, productiveMatched, productiveCausalArrivals good bad (runStates merge false) (runStates merge true),
    sameStates, sameMoves, aFair, bFair,
    trigger false (project good i) rfl, trigger true (project bad j) rfl,
    ⟨40, by decide, ?_⟩, fun n late => mutantOmits merge n late, original good i aBoot aFit aFair, ?_⟩
  · rw [runStates]
    simp only [fullState, show (40 < 44) from by decide, ite_true]
    rw [(forkFacts merge).1]
    intro impossible
    cases impossible
  · obtain ⟨due, _⟩ := cutFacts merge true (project bad j) rfl
    exact overdueWithoutDutyRefutesParentRemedy ((runStates merge true 38).symm ▸ due)
      (fun n late => mutantOmits merge n late)

#print axioms tailRunner
#print axioms tailServed
#print axioms tailClock
#print axioms tailReleases
#print axioms tailTemporal
#print axioms productiveRun
#print axioms runsAgreeToCut
#print axioms productiveHolderOfParentRemedy

end Engine.V7.Proofs.R12_20.Productive

import Engine.Proofs.R12b.ParentHistory
import Engine.Proofs.FairContinuation.Script

namespace Engine.V7.Proofs.R12b.ParentTrace

open Engine.V6 Contracts TimedFleet FairContinuation

private def root : EscalationKey := ⟨0, 0⟩
private def child : EscalationKey := ⟨1, 0⟩
private def grant : RuleRunner.RequestRef := .grant 3
private def childVerdict : RuleRunner.EligibilityVerdict :=
  { issue := 1, eligibility := ⟨⟨1, 0⟩, true⟩, source := .other, ordinal := 1 }

private def entries : Nat → Option Input
  | 0 => some (.dispatch (.base (.engine (.engine (.create 0)))))
  | 1 => some (.eligibility RuleRunner.grantLaunchVerdict)
  | 6 => some (.ready 3)
  | 8 => some (.dispatch (.base (.engine (.engine (.create 1)))))
  | 9 => some (.eligibility childVerdict)
  | 10 => some (.agent (.base (.engine (.engine (.waitDeclared 0)))))
  | 14 => some (.agent (.base (.engine (.engine (.authorAsk 2 3)))))
  | 16 => some (.agent (.base (.engine (.engine (.declarePersonWait 0 2 3)))))
  | 20 => some (.dutyTaken (.parent duty) 3)
  | 22 => some (.senderAccepted grant)
  | 25 => some (.senderAccepted (.parent duty))
  | _ => none

private def takes (faulty : Bool) (n : Nat) : Bool := !faulty || n != 25

def parentInputTape (faulty : Bool) : InputTrace := sampleScript entries (takes faulty) {}

@[local simp] private theorem parentInputAt (faulty : Bool) (n : Nat) :
    (parentInputTape faulty).at n = if takes faulty n then entries n else none := by
  simp [parentInputTape]

private def owner (faulty : Bool) : Nat → Part
  | 0 | 1 | 3 | 8 | 9 | 15 | 21 => .dispatch
  | 10 | 14 | 16 => .agent
  | 19 => if faulty then .daemon else .dispatch
  | 24 => if faulty then .daemon else .dispatch
  | _ => .daemon

private def event (faulty : Bool) : Nat → RuleRunner.Event
  | 0 => .fleet (.base (.engine (.engine (.create 0))))
  | 1 => .eligibility RuleRunner.grantLaunchVerdict
  | 2 => .fleet (.base (.admission (.reserve 3)))
  | 3 => .fleet (.base (.admission (.reply 3)))
  | 4 => .fleet (.start root 3)
  | 5 => .fleet (.send 3)
  | 6 => .ingress (.ready 3)
  | 7 => .acceptReady 3
  | 8 => .fleet (.base (.engine (.engine (.create 1))))
  | 9 => .eligibility childVerdict
  | 10 => .fleet (.base (.engine (.engine (.waitDeclared 0))))
  | 11 => .fleet (.base (.engine (.engine (.waitAccepted 0))))
  | 12 => .fleet (.base (.engine (.eligibleChild child)))
  | 13 => .fleet .tick
  | 14 => .fleet (.base (.engine (.engine (.authorAsk 2 3))))
  | 15 => .fleet (.base (.engine (.engine (.commitAsk 2))))
  | 16 => .fleet (.base (.engine (.engine (.declarePersonWait 0 2 3))))
  | 17 => .fleet (.base (.engine (.engine (.acceptPersonWait 0))))
  | 18 => .fleet (.base (.engine (.enqueue duty)))
  | 19 => .fleet (.base (.engine (if faulty then .enqueue duty else .commit duty)))
  | 20 => .dutyInput (.parent duty) 3
  | 21 => .sender (.offer grant)
  | 22 => .sender (.arrive grant)
  | 23 => .sender (.receive grant)
  | 24 => if faulty then .fleet (.base (.engine (.enqueue duty))) else .sender (.offer (.parent duty))
  | 25 => if faulty then .fleet (.base (.engine (.enqueue duty))) else .sender (.arrive (.parent duty))
  | 26 => if faulty then .fleet (.base (.engine (.enqueue duty))) else .sender (.receive (.parent duty))
  | n => parentAfterPrefixEvent faulty (n - 27)

private def signal (faulty : Bool) : Nat → Option RuleRunner.SenderAction
  | 21 => some (.offer grant)
  | 22 => some (.arrive grant)
  | 23 => some (.receive grant)
  | 24 => if faulty then none else some (.offer (.parent duty))
  | 25 => if faulty then none else some (.arrive (.parent duty))
  | 26 => if faulty then none else some (.receive (.parent duty))
  | _ => none

local macro "parent_cases " n:Lean.Parser.Tactic.elimTarget : tactic =>
  `(tactic| rcases $n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _
    | _ | _ | _ | _ | _ | _ | _ | _ | _ | later)

set_option maxHeartbeats 900000 in
private theorem labels (merge : OpaqueMerge.State) (faulty : Bool) (n : Nat) :
    (parentRun merge faulty).owner n = owner faulty n ∧ (parentRun merge faulty).event n = event faulty n ∧
      (parentRun merge faulty).senderEvent n = signal faulty n := by
  by_cases earlier : n < 27
  · obtain ⟨own, observed, sig⟩ := (parentRunBefore merge faulty).2 n earlier
    rw [own, observed, sig]
    cases faulty <;> parent_cases n <;> first | exact ⟨rfl, rfl, rfl⟩ | omega
  · obtain ⟨k, rfl⟩ := Nat.exists_eq_add_of_le (show 27 ≤ n by omega)
    obtain ⟨own, performed, sig⟩ := parentRunAfter merge faulty k
    rw [own, performed, sig, Nat.add_comm 27 k]
    change Part.daemon = .daemon ∧ parentAfterPrefixEvent faulty k = parentAfterPrefixEvent faulty (k + 27 - 27) ∧
      (none : Option RuleRunner.SenderAction) = none
    rw [Nat.add_sub_cancel] <;> exact ⟨rfl, rfl, rfl⟩

attribute [local simp] entries takes event owner signal grant nativeInputAt Input.isNativeIntake
attribute [local simp] DispatchCommand timedEvent RuleRunner.Event.capturedFleet NativeDuties.Event.timedEvent
attribute [local simp] RuleRunner.EligibilityVerdict.event

private theorem tailNative (faulty : Bool) (n : Nat) : nativeInputAt (parentAfterPrefixEvent faulty n) = none := by
  unfold parentAfterPrefixEvent
  cases faulty <;> split <;> rfl

private theorem tailTimed (faulty : Bool) (n : Nat) :
    timedEvent (parentAfterPrefixEvent faulty n) = some
      (if faulty && decide (n % 2 = 0) then .base (.engine (.enqueue duty)) else .tick) := by
  unfold parentAfterPrefixEvent
  split <;> rfl

private theorem startsSent (merge : OpaqueMerge.State) (faulty : Bool) : StartSent (parentRun merge faulty) 5 3 root := by
  have cut := (parentRunBefore merge faulty).1 6 (by decide)
  refine ⟨?_, ?_, ?_⟩
  · change timedEvent ((parentRun merge faulty).event 5) = _
    rw [(labels merge faulty 5).2.1]; rfl
  · change (timed ((parentRun merge faulty).state 6)).sent 3 = _
    rw [cut.1]; cases faulty <;> rfl
  · change (world ((parentRun merge faulty).state 6)).daemon.runtimeOutbox 3 = _
    rw [cut.1]; cases faulty <;> rfl

set_option maxHeartbeats 1800000 in
theorem parentRunCausalInputs (merge : OpaqueMerge.State) (faulty : Bool) :
    CausalInputs (parentRun merge faulty) (parentInputTape faulty) := by
  let r := parentRun merge faulty
  have atOwner (n : Nat) := (labels merge faulty n).1
  have atEvent (n : Nat) := (labels merge faulty n).2.1
  have atSender (n : Nat) := (labels merge faulty n).2.2
  have native : NativeInputsFit r (parentInputTape faulty) := by
    constructor
    · intro n e; rw [atEvent]; cases faulty <;> parent_cases n <;> simp only [event, tailNative] <;> simp
    · intro n e specific received; rw [atEvent]
      cases faulty <;> parent_cases n <;> simp at received ⊢
      all_goals first | (cases received; rfl) | (cases received; cases specific)
  refine ⟨⟨native, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_,
    ?_, sampleScriptListed, sampleScriptOrdered, ?_⟩, ?_, ?_, ?_⟩
  · intro n id; rw [atEvent]; cases faulty <;> parent_cases n <;> simp [parentAfterPrefixEvent] <;> split <;> simp
  · intro n stop; rw [atEvent]; cases faulty <;> parent_cases n <;> simp [parentAfterPrefixEvent] <;> split <;> simp
  · intro n id seen
    simp only [Seen, atEvent] at seen
    cases faulty <;> parent_cases n <;> simp only [event, tailTimed] at seen <;> simp at seen
    all_goals first | (subst id; exact ⟨6, by decide, rfl⟩) | (split at seen <;> cases seen)
  · intro n ask seen
    simp only [Seen, atEvent] at seen
    cases faulty <;> parent_cases n <;> simp only [event, tailTimed] at seen <;> simp at seen <;> split at seen <;> cases seen
  · intro n episode
    simp only [Seen, atEvent]
    cases faulty <;> parent_cases n <;> simp only [event, tailTimed] <;> simp <;> split <;> simp
  · intro n episode; rw [atEvent]; cases faulty <;> parent_cases n <;> simp [parentAfterPrefixEvent] <;> split <;> simp
  · intro n id; rw [atEvent]; cases faulty <;> parent_cases n <;> simp [parentAfterPrefixEvent] <;> split <;> simp
  · intro n; rw [atEvent]; cases faulty <;> parent_cases n <;> simp [parentAfterPrefixEvent] <;> split <;> simp
  · intro n e; rw [atSender, atOwner, atEvent]; cases faulty <;> parent_cases n <;> simp
  · intro n req; rw [atSender]; cases faulty <;> parent_cases n <;> simp
  · intro n req; rw [atSender]; cases faulty <;> parent_cases n <;> simp
  · intro n req; rw [atSender]; cases faulty <;> parent_cases n <;> simp
  · intro n e; rw [atOwner, atEvent]; cases faulty <;> parent_cases n <;> simp
  · intro n e; simp only [Seen, atOwner, atEvent]
    cases faulty <;> parent_cases n <;> simp <;> first | (intro h; cases h; simp) | trivial
  · apply sampleScriptDelivers
    intro n entry listed mandatory
    by_cases optional : n = 25
    · subst n
      have same : Input.senderAccepted (.parent duty) = entry := Option.some.inj listed
      subst entry
      exact (mandatory trivial).elim
    · simp [takes, optional]
  · rw [((parentRunBefore merge faulty).1 0 (by decide)).1]; cases faulty <;> rfl
  · intro n id seen
    rw [atEvent] at seen
    have arriving : n = 6 ∧ id = 3 := by
      cases faulty <;> parent_cases n <;> simp [parentAfterPrefixEvent] at seen
      all_goals first | exact ⟨rfl, seen.symm⟩ | (split at seen <;> cases seen)
    obtain ⟨rfl, rfl⟩ := arriving
    exact ⟨5, by decide, root, startsSent merge faulty⟩
  · intro n stop seen
    rw [atEvent] at seen
    cases faulty <;> parent_cases n <;> simp [parentAfterPrefixEvent] at seen <;> split at seen <;> cases seen
  · intro n req accepted
    have arriving : (n = 22 ∧ req = grant) ∨ (n = 25 ∧ req = .parent duty ∧ faulty = false) := by
      cases faulty <;> parent_cases n <;> simp at accepted
      all_goals first | exact Or.inl ⟨rfl, accepted.symm⟩ | exact Or.inr ⟨rfl, accepted.symm, rfl⟩
    rcases arriving with ⟨rfl, rfl⟩ | ⟨rfl, rfl, rfl⟩
    · refine ⟨22, Nat.le_refl _, ?_⟩
      rw [((parentRunBefore merge faulty).1 22 (by decide)).1]
      cases faulty <;> intro absent <;> cases absent
    · refine ⟨25, Nat.le_refl _, ?_⟩
      rw [((parentRunBefore merge false).1 25 (by decide)).1]
      intro absent; cases absent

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

/-- Package the configured pair with its real outside arrivals. The two
temporal premises are exactly the service coverage for these fixed runs. -/
theorem oneSlotOfMatchedTemporal (original : CertifiedOriginal Temporal ParentRemedy)
    (merge : OpaqueMerge.State) (aFair : Temporal (parentOriginalRun merge))
    (bFair : Temporal (parentMutantRun merge)) : r12_20_oneSlot := by
  let good := parentOriginalRun merge
  let bad := parentMutantRun merge
  let aInput := parentInputTape false
  let bInput := parentInputTape true
  have aBoot := (parentPairBoots merge).1
  have bBoot := (parentPairBoots merge).2
  have aFit := parentRunCausalInputs merge false
  have bFit := parentRunCausalInputs merge true
  have aCapacity := (parentPairAtCapacity merge aInput).1
  have bCapacity := (parentPairAtCapacity merge bInput).2
  have ⟨sameStates, sameMoves⟩ := parentCutRunsMatch merge
  have ⟨paid, omits⟩ := parentPairDistinguishesDuty merge
  have pairMatches : MatchedArrivals aInput bInput 18 true := by
    apply sampleScriptMatches
    · intro n earlier
      have different : n ≠ 25 := by omega
      simp [takes, different]
    · intro n entry present mandatory
      by_cases equal : n = 25
      · subst n; cases present; exact (mandatory trivial).elim
      · simp [takes, equal]
  have causal : CausalArrivals good bad aInput bInput := by
    have equalAt (n : Nat) (different : n ≠ 25) : aInput.at n = bInput.at n := by
      change (parentInputTape false).at n = (parentInputTape true).at n
      simp [takes, different]
    and_intros
    · intro n id present _
      by_cases equal : n = 25
      · subst n; cases present
      · exact (equalAt n equal).symm
    · intro n id present _
      by_cases equal : n = 25
      · subst n; cases present
      · exact equalAt n equal
    · intro n req present available
      by_cases equal : n = 25
      · subst n
        have exactReq : req = .parent duty := by
          change some (Input.senderAccepted (.parent duty)) = some (.senderAccepted req) at present
          cases present
          rfl
        subst req
        obtain ⟨m, earlier, durable⟩ := available
        have state := ((parentRunBefore merge true).1 m (by omega)).1
        change RuleRunner.DurableReply ((parentRun merge true).state m) (.parent duty) ≠ none at durable
        rw [state] at durable
        parent_cases m <;> first | exact (durable rfl).elim | omega
      · exact (equalAt n equal).symm
    · intro n req present _
      by_cases equal : n = 25
      · subst n; change none = some (Input.senderAccepted req) at present; cases present
      · exact equalAt n equal
    · intro n receipt present _
      by_cases equal : n = 25
      · subst n; change some (Input.senderAccepted (.parent duty)) = some (Input.stopFeed receipt) at present; cases present
      · exact (equalAt n equal).symm
    · intro n receipt present _
      by_cases equal : n = 25
      · subst n; change none = some (Input.stopFeed receipt) at present; cases present
      · exact equalAt n equal
    · intro n duty attempt present _
      by_cases equal : n = 25
      · subst n; change some (Input.senderAccepted (.parent ParentTrace.duty)) = some (Input.dutyTaken duty attempt) at present; cases present
      · exact (equalAt n equal).symm
    · intro n duty attempt present _
      by_cases equal : n = 25
      · subst n; change none = some (Input.dutyTaken duty attempt) at present; cases present
      · exact equalAt n equal
  refine ⟨onlyParentFault, original, good, bad, aInput, bInput, 18, duty, aBoot, bBoot, aFit, bFit, rfl,
    pairMatches, causal, sameStates, sameMoves, aFair, bFair,
    ⟨aCapacity, parentCutAcceptedChild merge false⟩, ⟨bCapacity, parentCutAcceptedChild merge true⟩,
    ⟨20, by decide, ?_⟩, omits, original good aInput aBoot aFit aFair,
    overdueWithoutDutyRefutesParentRemedy bCapacity.2.2.2.1 omits⟩
  change (fleet ((parentOriginalRun merge).state 20)).engine.owed duty ≠ none
  rw [paid]
  intro impossible
  cases impossible

theorem oneSlotOfParentRemedy (original : CertifiedOriginal Temporal ParentRemedy) : r12_20_oneSlot := by
  let merge := OpaqueMerge.initial ⟨⟨0⟩, ⟨0⟩⟩ ⟨⟨0⟩, []⟩
  exact oneSlotOfMatchedTemporal original merge (parentPairTemporal merge).1 (parentPairTemporal merge).2

#print axioms oneSlotOfParentRemedy

#print axioms oneSlotOfMatchedTemporal

#print axioms parentInputTape
#print axioms parentRunCausalInputs

end Engine.V7.Proofs.R12b.ParentTrace

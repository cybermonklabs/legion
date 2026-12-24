import Engine.Proofs.R12b.EarlyDebt
import Engine.Proofs.FairContinuation.Script

namespace Engine.V7.Proofs.R12b.EarlyAnswerTrace

open Engine.V6 Contracts TimedFleet FairContinuation

private def root : EscalationKey := ⟨0, 0⟩
private def grant : RuleRunner.RequestRef := .grant 3
private def entries : Nat → Option Input
  | 0 => some (.dispatch (.base (.engine (.engine (.create 0)))))
  | 1 => some (.eligibility RuleRunner.grantLaunchVerdict)
  | 6 => some (.ready 3)
  | 8 => some (.agent (.base (.engine (.engine (.authorAsk 2 3)))))
  | 10 => some (.agent (.base (.engine (.engine (.declarePersonWait 0 2 3)))))
  | 11 => some (.personAnswer 2 0)
  | 14 => some (.agent (.base (.engine (.engine (.workDecided 4)))))
  | 19 => some (.ready 9)
  | 22 => some (.agent (.base (.engine (.engine (.authorAsk 7 3)))))
  | 24 => some (.agent (.base (.engine (.engine (.declarePersonWait 0 7 3)))))
  | 27 => some (.senderAccepted grant)
  | _ => none

def wakeOutside : InputTrace := sampleScript entries (fun _ => true) {}

@[local simp] private theorem wakeOutsideAt (n : Nat) : wakeOutside.at n = entries n := by simp [wakeOutside]

private def labelsOwner : Nat → Part
  | 0 | 1 | 3 | 9 | 11 | 16 | 23 | 26 => .dispatch
  | 8 | 10 | 14 | 22 | 24 => .agent
  | _ => .daemon

private def labelsEvent (faulty : Bool) : Nat → RuleRunner.Event
  | 0 => RuleRunner.grantLaunchEvent 0
  | 1 => RuleRunner.grantLaunchEvent 1
  | 2 => .fleet (.base (.admission (.reserve 3)))
  | 3 => .fleet (.base (.admission (.reply 3)))
  | 4 => RuleRunner.grantLaunchEvent 4
  | 5 => RuleRunner.grantLaunchEvent 5
  | 6 => .ingress (.ready 3)
  | 7 => .acceptReady 3
  | 8 => .fleet authorEvent
  | 9 => .fleet commitEvent
  | 10 => .fleet declareEvent
  | 11 => .duties (.answer 2 4)
  | 12 => .fleet registerEvent
  | 13 => .fleet (.base (.engine (.engine (.wakePersonWait 0))))
  | 14 => .fleet (.base (.engine (.engine (.workDecided 4))))
  | 15 => .fleet (.base (.work (.enqueue 5 (.commit 4 ⟨0, 3, root, 0, ⟨0, 1⟩, ⟨1, 9⟩⟩))))
  | 16 => .fleet (.base (.work (.answer 5)))
  | 17 => .fleet (.worker root 9)
  | 18 => .fleet (.send 9)
  | 19 => .ingress (.ready 9)
  | 20 => .acceptReady 9
  | 21 => .fleet (AttemptEnd.label 9)
  | 22 => .fleet (.base (.engine (.engine (.authorAsk 7 3))))
  | 23 => .fleet (.base (.engine (.engine (.commitAsk 7))))
  | 24 => .fleet (.base (.engine (.engine (.declarePersonWait 0 7 3))))
  | 25 => if faulty then .fleet .tick else .fleet registerEvent
  | 26 => .sender (.offer grant)
  | 27 => .sender (.arrive grant)
  | 28 => .sender (.receive grant)
  | n => wakeTailLabel faulty (n - 29)

private def labelsSender : Nat → Option RuleRunner.SenderAction
  | 26 => some (.offer grant)
  | 27 => some (.arrive grant)
  | 28 => some (.receive grant)
  | _ => none

local macro "wake_cases " n:Lean.Parser.Tactic.elimTarget : tactic =>
  `(tactic| rcases $n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _
    | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | later)

private theorem labels (merge : OpaqueMerge.State) (faulty : Bool) (n : Nat) :
    (wakeRun merge faulty).owner n = labelsOwner n ∧ (wakeRun merge faulty).event n = labelsEvent faulty n ∧
      (wakeRun merge faulty).senderEvent n = labelsSender n := by
  by_cases before : n < 29
  · obtain ⟨part, event, sender⟩ := (wakeRunBefore merge faulty).2 n before
    rw [part, event, sender]
    cases faulty <;> wake_cases n <;> first | exact ⟨rfl, rfl, rfl⟩ | omega
  · obtain ⟨k, rfl⟩ := Nat.exists_eq_add_of_le (show 29 ≤ n by omega)
    obtain ⟨part, event, sender⟩ := wakeRunAfter merge faulty k
    rw [part, event, sender, Nat.add_comm 29 k]
    change Part.daemon = .daemon ∧ wakeTailLabel faulty k = wakeTailLabel faulty (k + 29 - 29) ∧
      (none : Option RuleRunner.SenderAction) = none
    rw [Nat.add_sub_cancel] <;> exact ⟨rfl, rfl, rfl⟩

attribute [local simp] entries labelsOwner labelsEvent labelsSender grant authorEvent commitEvent declareEvent registerEvent
attribute [local simp] nativeInputAt Input.isNativeIntake timedEvent RuleRunner.Event.capturedFleet
attribute [local simp] RuleRunner.grantLaunchEvent RuleRunner.EligibilityVerdict.event NativeDuties.Event.timedEvent
attribute [local simp] DispatchCommand AttemptEnd.label

private theorem tailNative (faulty : Bool) (n : Nat) : nativeInputAt (wakeTailLabel faulty n) = none := by
  unfold wakeTailLabel
  split <;> rfl

private theorem tailTimed (faulty : Bool) (n : Nat) : timedEvent (wakeTailLabel faulty n) = some
    (if faulty && decide (n % 2 = 0) then .base (.engine (.engine (.wakePersonWait 0))) else .tick) := by
  unfold wakeTailLabel
  split <;> rfl

private theorem tailNoReady (faulty : Bool) (n id : Nat) :
    wakeTailLabel faulty n ≠ .ingress (.ready id) := by
  unfold wakeTailLabel
  split <;> intro h <;> cases h

private theorem tailNoStop (faulty : Bool) (n : Nat) (receipt : StopReceipt) :
    wakeTailLabel faulty n ≠ .ingress (.stopFeed receipt) := by
  unfold wakeTailLabel
  split <;> intro h <;> cases h

private theorem tailNotConnected (faulty : Bool) (n id : Nat) :
    timedEvent (wakeTailLabel faulty n) ≠ some (.connected id) := by
  rw [tailTimed]
  split <;> intro h <;> cases h

private theorem tailNoEnd (faulty : Bool) (n episode : Nat) :
    wakeTailLabel faulty n ≠ .releaseEndInput episode := by
  unfold wakeTailLabel
  split <;> intro h <;> cases h

private theorem tailNoLoss (faulty : Bool) (n id : Nat) :
    wakeTailLabel faulty n ≠ .request (.lose id) := by
  unfold wakeTailLabel
  split <;> intro h <;> cases h

private theorem tailNoDisconnect (faulty : Bool) (n : Nat) :
    wakeTailLabel faulty n ≠ .gap .disconnect := by
  unfold wakeTailLabel
  split <;> intro h <;> cases h

private theorem tailNoBegin (faulty : Bool) (n episode : Nat) :
    timedEvent (wakeTailLabel faulty n) ≠ some (.beginRelease episode) := by
  rw [tailTimed]
  split <;> intro h <;> cases h


private theorem startThree (merge : OpaqueMerge.State) (faulty : Bool) : StartSent (wakeRun merge faulty) 5 3 root := by
  have cut := ((wakeRunBefore merge faulty).1 6 (by decide)).1
  refine ⟨?_, ?_, ?_⟩
  · change timedEvent ((wakeRun merge faulty).event 5) = _; rw [(labels merge faulty 5).2.1]; rfl
  · change (timed ((wakeRun merge faulty).state 6)).sent 3 = _; rw [cut]; cases faulty <;> rfl
  · change (world ((wakeRun merge faulty).state 6)).daemon.runtimeOutbox 3 = _; rw [cut]; cases faulty <;> rfl

private theorem startNine (merge : OpaqueMerge.State) (faulty : Bool) : StartSent (wakeRun merge faulty) 18 9 root := by
  have cut := ((wakeRunBefore merge faulty).1 19 (by decide)).1
  refine ⟨?_, ?_, ?_⟩
  · change timedEvent ((wakeRun merge faulty).event 18) = _; rw [(labels merge faulty 18).2.1]; rfl
  · change (timed ((wakeRun merge faulty).state 19)).sent 9 = _; rw [cut]; cases faulty <;> rfl
  · change (world ((wakeRun merge faulty).state 19)).daemon.runtimeOutbox 9 = _; rw [cut]; cases faulty <;> rfl

set_option maxHeartbeats 2000000 in
theorem wakeFitsInputs (merge : OpaqueMerge.State) (faulty : Bool) : CausalInputs (wakeRun merge faulty) wakeOutside := by
  let r := wakeRun merge faulty
  have atOwner (n : Nat) := (labels merge faulty n).1
  have atEvent (n : Nat) := (labels merge faulty n).2.1
  have atSender (n : Nat) := (labels merge faulty n).2.2
  have native : NativeInputsFit r wakeOutside := by
    constructor
    · intro n e; rw [atEvent]; cases faulty <;> wake_cases n <;> simp only [labelsEvent, tailNative] <;> simp
    · intro n e intake arrives; rw [atEvent]
      cases faulty <;> wake_cases n <;> simp at arrives ⊢
      all_goals first | (cases arrives; rfl) | (cases arrives; cases intake)
  refine ⟨⟨native, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_,
    sampleScriptDelivers (fun _ _ _ _ => rfl), sampleScriptListed, sampleScriptOrdered, ?_⟩, ?_, ?_, ?_⟩
  · intro n id; rw [atEvent]; cases faulty <;> wake_cases n <;> simp [tailNoReady]
  · intro n stop; rw [atEvent]; cases faulty <;> wake_cases n <;> simp [tailNoStop]
  · intro n id seen
    simp only [Seen, atEvent] at seen
    cases faulty <;> wake_cases n <;> simp only [labelsEvent] at seen
    all_goals first
      | exact (tailNotConnected _ _ _ seen).elim
      | (simp at seen <;> subst id <;> first | exact ⟨6, by decide, rfl⟩ | exact ⟨19, by decide, rfl⟩)
  · intro n ask seen
    simp only [Seen, atEvent] at seen
    cases faulty <;> wake_cases n <;> simp only [labelsEvent, tailTimed] at seen <;> simp at seen
    all_goals first
      | (subst ask; rw [((wakeRunBefore merge _).1 11 (by decide)).1]; exact ⟨_, rfl, rfl⟩)
      | (split at seen <;> cases seen) | cases seen
  · intro n episode; simp only [Seen, atEvent]; cases faulty <;> wake_cases n <;>
      simp only [labelsEvent, tailTimed] <;> simp <;> first | exact tailNoBegin .. | try (split <;> simp)
  · intro n episode; rw [atEvent]; cases faulty <;> wake_cases n <;> simp [tailNoEnd]
  · intro n id; rw [atEvent]; cases faulty <;> wake_cases n <;> simp [tailNoLoss]
  · intro n; rw [atEvent]; cases faulty <;> wake_cases n <;> simp [tailNoDisconnect]
  · intro n e; rw [atSender, atOwner, atEvent]; cases faulty <;> wake_cases n <;> simp
  · intro n req; rw [atSender]; wake_cases n <;> simp
  · intro n req; rw [atSender]; wake_cases n <;> simp
  · intro n req; rw [atSender]; wake_cases n <;> simp
  · intro n e; rw [atOwner, atEvent]; wake_cases n <;> simp
  · intro n e; simp only [Seen, atOwner, atEvent]
    cases faulty <;> wake_cases n <;> simp [wakeTailLabel] <;> try (intro h; cases h; simp)
  · rw [((wakeRunBefore merge faulty).1 0 (by decide)).1]; cases faulty <;> rfl
  · intro n id arrives
    rw [atEvent] at arrives
    have exactArrival : (n = 6 ∧ id = 3) ∨ (n = 19 ∧ id = 9) := by
      cases faulty <;> wake_cases n <;> simp [wakeTailLabel] at arrives
      all_goals first | exact Or.inl ⟨rfl, arrives.symm⟩ | exact Or.inr ⟨rfl, arrives.symm⟩ |
        (split at arrives <;> cases arrives)
    rcases exactArrival with ⟨rfl, rfl⟩ | ⟨rfl, rfl⟩
    · exact ⟨5, by decide, root, startThree merge faulty⟩
    · exact ⟨18, by decide, root, startNine merge faulty⟩
  · intro n stop seen; rw [atEvent] at seen
    cases faulty <;> wake_cases n <;> simp [wakeTailLabel] at seen <;> split at seen <;> cases seen
  · intro n req seen
    have arrive : n = 27 ∧ req = grant := by
      wake_cases n <;> simp at seen
      exact ⟨rfl, seen.symm⟩
    obtain ⟨rfl, rfl⟩ := arrive
    refine ⟨27, Nat.le_refl _, ?_⟩
    rw [((wakeRunBefore merge faulty).1 27 (by decide)).1]
    cases faulty <;> intro impossible <;> cases impossible

#print axioms wakeOutside
#print axioms wakeFitsInputs

private theorem onlyWakeFault : SingleFault dropsWakeRules := by
  unfold SingleFault
  refine Or.inl ⟨by decide, ?_⟩
  intro q member
  simp [dropsWakeRules] at member
  exact member

set_option maxHeartbeats 1200000 in
theorem wakeComparisonOfTemporal (original : CertifiedOriginal Temporal replay)
    (merge : OpaqueMerge.State) (aFair : Temporal (wakeOriginalRun merge))
    (bFair : Temporal (wakeMutantRun merge)) : r12_18_earlyAnswer dropsWakeRules := by
  let good := wakeOriginalRun merge
  let bad := wakeMutantRun merge
  have aBoot : Boots good := by
    exact ⟨⟨1, 1, _, rfl⟩, ⟨.a2, rfl⟩, (by intro _ h; cases h), (by intro _ h; cases h), rfl, rfl⟩
  have bBoot : Boots bad := by
    exact ⟨⟨1, 1, _, rfl⟩, ⟨.a2, rfl⟩, (by intro _ h; cases h), (by intro _ h; cases h), rfl, rfl⟩
  have aFit := wakeFitsInputs merge false
  have bFit := wakeFitsInputs merge true
  have pairMatches : MatchedArrivals wakeOutside wakeOutside 12 true :=
    sampleScriptMatches (fun _ _ => rfl) (fun _ _ _ _ => rfl)
  have causal : CausalArrivals good bad wakeOutside wakeOutside := by and_intros <;> intros <;> rfl
  refine ⟨onlyWakeFault, original, good, bad, wakeOutside, wakeOutside, 12, (root, 2),
    aBoot, bBoot, aFit, bFit, rfl, pairMatches, causal, ?_, ?_, aFair, bFair,
    ⟨rfl, rfl, rfl⟩, ⟨rfl, rfl, rfl⟩, ⟨13, by decide, rfl, rfl, rfl, ?_⟩,
    ⟨⟨13, by decide, ?_⟩, wakeMutantNeverWakes merge⟩,
    original good wakeOutside aBoot aFit aFair, wakeMutantRefutesReplay merge wakeOutside⟩
  · intro n earlier
    wake_cases n <;> first | exact ⟨rfl, rfl⟩ | omega
  · intro n earlier
    wake_cases n <;> first | exact ⟨rfl, rfl, rfl⟩ | omega
  · exact ⟨_, List.mem_cons_self .., rfl, Or.inr ⟨⟨0, 2⟩, rfl⟩⟩
  · exact ⟨⟨_, rfl, rfl, rfl, rfl, rfl, _, rfl, rfl, Or.inl rfl⟩,
      ⟨_, List.mem_cons_self .., rfl, Or.inr ⟨⟨0, 2⟩, rfl⟩⟩, rfl⟩

#print axioms wakeComparisonOfTemporal

theorem earlyAnswerOfReplay (original : CertifiedOriginal Temporal replay) : r12_18_earlyAnswer dropsWakeRules := by
  let merge := OpaqueMerge.initial ⟨⟨0⟩, ⟨0⟩⟩ ⟨⟨0⟩, []⟩
  exact wakeComparisonOfTemporal original merge (wakePairTemporal merge).1 (wakePairTemporal merge).2

#print axioms earlyAnswerOfReplay

end Engine.V7.Proofs.R12b.EarlyAnswerTrace

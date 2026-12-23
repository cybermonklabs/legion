import Engine.Proofs.R12b.RecoveryTerminalHistory

namespace Engine.V7.Proofs.R12b.RecoveredDecision

open Engine.V6 Contracts TimedFleet FairContinuation

private def grant : RuleRunner.RequestRef := .grant 3
private def stop : RuleRunner.RequestRef := .terminal 4
private abbrev root := RootShutdown.key

noncomputable def terminalOriginalRun (merge : OpaqueMerge.State) : Runner Original :=
  (terminalMatchedPrefix merge false).join (terminalAnsweredRunTail merge) rfl
    (terminalMatchedPrefixEnds merge false).1.symm (terminalMatchedPrefixEnds merge false).2.symm

noncomputable def terminalMutantRun (merge : OpaqueMerge.State) : Runner (terminalRules true) :=
  (terminalMatchedPrefix merge true).join (terminalUnansweredRunTail merge) rfl
    (terminalMatchedPrefixEnds merge true).1.symm (terminalMatchedPrefixEnds merge true).2.symm

noncomputable def terminalRun (merge : OpaqueMerge.State) (faulty : Bool) : Runner (terminalRules faulty) :=
  match faulty with
  | false => terminalOriginalRun merge
  | true => terminalMutantRun merge

private theorem terminalBefore (merge : OpaqueMerge.State) (faulty : Bool) :
    let r := terminalRun merge faulty
    let p := terminalMatchedPrefix merge faulty
    (∀ n ≤ 37, r.state n = p.state n ∧ r.sender n = p.sender n) ∧
    ∀ n < 37, r.owner n = p.owner n ∧ r.event n = p.event n ∧ r.senderEvent n = p.senderEvent n := by
  cases faulty
  · exact (terminalMatchedPrefix merge false).joinBefore (terminalAnsweredRunTail merge) rfl
      (terminalMatchedPrefixEnds merge false).1.symm (terminalMatchedPrefixEnds merge false).2.symm
  · exact (terminalMatchedPrefix merge true).joinBefore (terminalUnansweredRunTail merge) rfl
      (terminalMatchedPrefixEnds merge true).1.symm (terminalMatchedPrefixEnds merge true).2.symm

private def entries : Nat → Option Input
  | 0 => some (.dispatch (.base (.engine (.engine (.create 0)))))
  | 1 => some (.eligibility RuleRunner.grantLaunchVerdict)
  | 6 => some (.ready 3)
  | 8 => some (.agent (.base (.engine (.engine (.authorAsk 2 3)))))
  | 10 => some (.agent (.base (.engine (.engine (.declarePersonWait 0 2 3)))))
  | 11 => some (.personAnswer 2 0)
  | 12 => some (.agent (.base (.engine (.engine (.workDecided 4)))))
  | 16 => some (.wireLoss 5)
  | 22 => some (.ready 9)
  | 25 => some (.agent RootShutdown.submit)
  | 28 => some (.stopFeed RootShutdown.receipt)
  | 32 => some (.senderAccepted grant)
  | 35 => some (.senderAccepted stop)
  | _ => none

private def takes (faulty : Bool) (n : Nat) : Bool := !faulty || (n != 28 && n != 35)

def terminalOutside (faulty : Bool) : InputTrace := sampleScript entries (takes faulty) {}

@[local simp] private theorem inputAt (faulty : Bool) (n : Nat) :
    (terminalOutside faulty).at n = if takes faulty n then entries n else none := by simp [terminalOutside]

private def terminalPulseAt (faulty : Bool) (n : Nat) : Bool := faulty && decide (n % 2 = 0)

private def owner (faulty : Bool) : Nat → Part
  | 0 | 1 | 3 | 9 | 11 | 14 | 15 | 18 | 27 | 31 | 34 => .dispatch
  | 8 | 10 | 12 | 25 => .agent
  | 28 | 29 | 30 => if faulty then .dispatch else .daemon
  | 35 | 36 => if faulty then .dispatch else .agent
  | n => if n ≥ 37 ∧ terminalPulseAt faulty (n - 37) then .dispatch else .daemon

private def event (faulty : Bool) : Nat → RuleRunner.Event
  | 0 => .fleet (.base (.engine (.engine (.create 0))))
  | 1 => .eligibility RuleRunner.grantLaunchVerdict
  | 2 => .fleet (.base (.admission (.reserve 3)))
  | 3 => .fleet (.base (.admission (.reply 3)))
  | 4 => .fleet (.start root 3)
  | 5 => .fleet (.send 3)
  | 6 => .ingress (.ready 3)
  | 7 => .acceptReady 3
  | 8 => .fleet (.base (.engine (.engine (.authorAsk 2 3))))
  | 9 => .fleet (.base (.engine (.engine (.commitAsk 2))))
  | 10 => .fleet (.base (.engine (.engine (.declarePersonWait 0 2 3))))
  | 11 => .duties (.answer 2 4)
  | 12 => .fleet (.base (.engine (.engine (.workDecided 4))))
  | 13 => .fleet RetryTrace.enqueueEvent
  | 14 => .fleet (.base (.work (.answer 5)))
  | 15 => .request (.publish 5)
  | 16 => .request (.lose 5)
  | 17 => .request (.retry 5)
  | 18 => .request (.publish 5)
  | 19 => .request (.receive 5)
  | 20 => .fleet (.worker root 9)
  | 21 => .fleet (.send 9)
  | 22 => .ingress (.ready 9)
  | 23 => .acceptReady 9
  | 24 => .fleet (AttemptEnd.label 9)
  | 25 => .fleet RootShutdown.submit
  | 26 => .fleet (.base (.engine (.engine .reboot)))
  | 27 => .fleet RootShutdown.answer
  | 28 => if faulty then .fleet RootShutdown.answer else .ingress (.stopFeed RootShutdown.receipt)
  | 29 => if faulty then .fleet RootShutdown.answer else .applyStop RootShutdown.receipt
  | 30 => if faulty then .fleet RootShutdown.answer else .fleet RootShutdown.release
  | 31 => .sender (.offer grant)
  | 32 => .sender (.arrive grant)
  | 33 => .sender (.receive grant)
  | 34 => if faulty then .fleet RootShutdown.answer else .sender (.offer stop)
  | 35 => if faulty then .fleet RootShutdown.answer else .sender (.arrive stop)
  | 36 => if faulty then .fleet RootShutdown.answer else .sender (.receive stop)
  | n => if terminalPulseAt faulty (n - 37) then .fleet RootShutdown.answer else .fleet .tick

private def signal (faulty : Bool) : Nat → Option RuleRunner.SenderAction
  | 31 => some (.offer grant)
  | 32 => some (.arrive grant)
  | 33 => some (.receive grant)
  | 34 => if faulty then none else some (.offer stop)
  | 35 => if faulty then none else some (.arrive stop)
  | 36 => if faulty then none else some (.receive stop)
  | _ => none

local macro "terminal_cases " n:Lean.Parser.Tactic.elimTarget : tactic =>
  `(tactic| rcases $n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _
    | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | later)

private theorem terminalTailLabels (merge : OpaqueMerge.State) (faulty : Bool) (n : Nat) :
    (terminalRun merge faulty).owner (37 + n) = (if terminalPulseAt faulty n then .dispatch else .daemon) ∧
    (terminalRun merge faulty).event (37 + n) = (if terminalPulseAt faulty n then .fleet RootShutdown.answer else .fleet .tick) ∧
    (terminalRun merge faulty).senderEvent (37 + n) = none := by
  cases faulty
  · let p := terminalMatchedPrefix merge false
    let t := terminalAnsweredRunTail merge
    have start := (terminalMatchedPrefixEnds merge false).1.symm
    have mail := (terminalMatchedPrefixEnds merge false).2.symm
    exact ⟨(p.joinOwnerAtTail t rfl start mail n).trans rfl, (p.joinEventAtTail t rfl start mail n).trans rfl,
      p.joinSenderEventAtTail t rfl start mail n⟩
  · let p := terminalMatchedPrefix merge true
    let t := terminalUnansweredRunTail merge
    have start := (terminalMatchedPrefixEnds merge true).1.symm
    have mail := (terminalMatchedPrefixEnds merge true).2.symm
    refine ⟨(p.joinOwnerAtTail t rfl start mail n).trans ?_, (p.joinEventAtTail t rfl start mail n).trans ?_,
      p.joinSenderEventAtTail t rfl start mail n⟩ <;>
      by_cases hit : n % 2 = 0 <;> simp [terminalPulseAt, terminalUnansweredRunTail, pulseTailWithOwner, hit]

set_option maxHeartbeats 1400000 in
private theorem labels (merge : OpaqueMerge.State) (faulty : Bool) (n : Nat) :
    (terminalRun merge faulty).owner n = owner faulty n ∧ (terminalRun merge faulty).event n = event faulty n ∧
      (terminalRun merge faulty).senderEvent n = signal faulty n := by
  by_cases before : n < 37
  · obtain ⟨part, event, sender⟩ := (terminalBefore merge faulty).2 n before
    rw [part, event, sender]
    cases faulty <;> terminal_cases n <;> first | exact ⟨rfl, rfl, rfl⟩ | omega
  · obtain ⟨k, rfl⟩ := Nat.exists_eq_add_of_le (show 37 ≤ n by omega)
    obtain ⟨part, runEvent, sender⟩ := terminalTailLabels merge faulty k
    rw [part, runEvent, sender, Nat.add_comm 37 k]
    have shift : k + 37 - 37 = k := Nat.add_sub_cancel ..
    have later : k + 37 ≥ 37 := by omega
    change (if terminalPulseAt faulty k then Part.dispatch else .daemon) =
        (if k + 37 ≥ 37 ∧ terminalPulseAt faulty (k + 37 - 37) then .dispatch else .daemon) ∧
      (if terminalPulseAt faulty k then RuleRunner.Event.fleet RootShutdown.answer else .fleet .tick) =
        (if terminalPulseAt faulty (k + 37 - 37) then .fleet RootShutdown.answer else .fleet .tick) ∧
      (none : Option RuleRunner.SenderAction) = none
    simp [shift, later]

private theorem tailNative (flag : Bool) : nativeInputAt
    (if flag then .fleet RootShutdown.answer else .fleet .tick) = none := by cases flag <;> rfl

private theorem tailTimed (flag : Bool) : timedEvent
    (if flag then .fleet RootShutdown.answer else .fleet .tick) =
    some (if flag then RootShutdown.answer else .tick) := by cases flag <;> rfl

private theorem terminalScriptMatches : MatchedArrivals (terminalOutside false) (terminalOutside true) 26 true := by
  apply sampleScriptMatches
  · intro n before; have h : n ≠ 28 ∧ n ≠ 35 := by omega
    simp [takes, h.1, h.2]
  · intro n response entry mandatory
    by_cases h : n = 28 ∨ n = 35
    · rcases h with rfl | rfl <;> cases entry <;> exact (mandatory trivial).elim
    · have notStop : n ≠ 28 := fun equal => h (Or.inl equal)
      have notReply : n ≠ 35 := fun equal => h (Or.inr equal)
      simp [takes, notStop, notReply]

#print axioms terminalOriginalRun
#print axioms terminalMutantRun
#print axioms terminalRun
#print axioms terminalOutside
#print axioms terminalScriptMatches

attribute [local simp] entries takes owner event signal grant stop nativeInputAt Input.isNativeIntake
attribute [local simp] timedEvent RuleRunner.Event.capturedFleet NativeDuties.Event.timedEvent DispatchCommand
attribute [local simp] RuleRunner.EligibilityVerdict.event AttemptEnd.label RootShutdown.submit RootShutdown.answer

private theorem terminalStartsSent (merge : OpaqueMerge.State) (faulty : Bool) :
    StartSent (terminalRun merge faulty) 5 3 root ∧ StartSent (terminalRun merge faulty) 21 9 root := by
  have a := ((terminalBefore merge faulty).1 6 (by decide)).1
  have b := ((terminalBefore merge faulty).1 22 (by decide)).1
  refine ⟨⟨?_, ?_, ?_⟩, ⟨?_, ?_, ?_⟩⟩
  · change timedEvent ((terminalRun merge faulty).event 5) = _; rw [(labels merge faulty 5).2.1]; rfl
  · change (timed ((terminalRun merge faulty).state 6)).sent 3 = _; rw [a]; cases faulty <;> rfl
  · change (world ((terminalRun merge faulty).state 6)).daemon.runtimeOutbox 3 = _; rw [a]; cases faulty <;> rfl
  · change timedEvent ((terminalRun merge faulty).event 21) = _; rw [(labels merge faulty 21).2.1]; rfl
  · change (timed ((terminalRun merge faulty).state 22)).sent 9 = _; rw [b]; cases faulty <;> rfl
  · change (world ((terminalRun merge faulty).state 22)).daemon.runtimeOutbox 9 = _; rw [b]; cases faulty <;> rfl

private theorem originalStop (merge : OpaqueMerge.State) : NewStop (terminalRun merge false) 27 RootShutdown.receipt := by
  have before := terminalBefore merge false
  change (terminalRun merge false).owner 27 = _ ∧ _
  rw [(before.2 27 (by decide)).1]
  refine ⟨rfl, RootShutdown.working, RootShutdown.parked, ?_, ?_, rfl, (by intro h; cases h), rfl, rfl⟩
  · rw [(before.1 27 (by decide)).1]; rfl
  · rw [(before.1 28 (by decide)).1]; rfl

set_option maxHeartbeats 2500000 in
theorem terminalCausalInputs (merge : OpaqueMerge.State) (faulty : Bool) :
    CausalInputs (terminalRun merge faulty) (terminalOutside faulty) := by
  let r := terminalRun merge faulty
  have atOwner (n : Nat) := (labels merge faulty n).1
  have atEvent (n : Nat) := (labels merge faulty n).2.1
  have atSender (n : Nat) := (labels merge faulty n).2.2
  have before := terminalBefore merge faulty
  have native : NativeInputsFit r (terminalOutside faulty) := by
    constructor
    · intro n e; rw [atEvent]; cases faulty <;> terminal_cases n <;> simp only [event, tailNative] <;> simp
    · intro n e intake arrived; rw [atEvent]; cases faulty <;> terminal_cases n <;> simp at arrived ⊢
      all_goals first | (cases arrived; rfl) | (cases arrived; cases intake)
  refine ⟨⟨native, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_,
    sampleScriptListed, sampleScriptOrdered, ?_⟩, ?_, ?_, ?_⟩
  · intro n id; rw [atEvent]; cases faulty <;> terminal_cases n <;> simp [terminalPulseAt] <;> split <;> simp
  · intro n stop; rw [atEvent]; cases faulty <;> terminal_cases n <;> simp [terminalPulseAt] <;> split <;> simp
  · intro n id seen
    simp only [Seen, atEvent] at seen
    cases faulty <;> terminal_cases n <;> simp only [event, tailTimed] at seen <;> simp at seen
    all_goals first | (cases seen; exact ⟨6, by decide, rfl⟩) | (cases seen; exact ⟨22, by decide, rfl⟩) |
      (split at seen <;> cases seen)
  · intro n ask seen
    simp only [Seen, atEvent] at seen
    cases faulty <;> terminal_cases n <;> simp only [event, tailTimed] at seen <;> simp at seen
    all_goals first
      | (cases seen; rw [(before.1 11 (by decide)).1]; exact ⟨_, rfl, rfl⟩)
      | (split at seen <;> cases seen)
  · intro n episode; simp only [Seen, atEvent]; cases faulty <;> terminal_cases n <;>
      simp only [event, tailTimed] <;> simp <;> split <;> simp
  · intro n ep; rw [atEvent]; cases faulty <;> terminal_cases n <;> simp [terminalPulseAt] <;> split <;> simp
  · intro n id; rw [atEvent]; cases faulty <;> terminal_cases n <;> simp [terminalPulseAt] <;> split <;> simp
  · intro n; rw [atEvent]; cases faulty <;> terminal_cases n <;> simp [terminalPulseAt] <;> split <;> simp
  · intro n e; rw [atSender, atOwner, atEvent]; cases faulty <;> terminal_cases n <;>
      simp [terminalPulseAt] <;> split <;> simp
  · intro n req; rw [atSender]; cases faulty <;> terminal_cases n <;> simp
  · intro n req; rw [atSender]; cases faulty <;> terminal_cases n <;> simp
  · intro n req; rw [atSender]; cases faulty <;> terminal_cases n <;> simp
  · intro n e; rw [atOwner, atEvent]; cases faulty <;> terminal_cases n <;> simp [terminalPulseAt] <;> split <;> simp
  · intro n e; simp only [Seen, atOwner, atEvent]
    cases faulty <;> terminal_cases n <;> simp [terminalPulseAt] <;>
      first | (intro h; cases h; simp) | (split <;> simp)
  · apply sampleScriptDelivers
    intro n command entry mandatory
    by_cases optional : n = 28 ∨ n = 35
    · rcases optional with rfl | rfl <;> cases entry <;> exact (mandatory trivial).elim
    · have noStop : n ≠ 28 := fun h => optional (Or.inl h)
      have noReply : n ≠ 35 := fun h => optional (Or.inr h)
      simp [takes, noStop, noReply]
  · rw [(before.1 0 (by decide)).1]; cases faulty <;> rfl
  · intro n id seen
    rw [atEvent] at seen
    have exactReady : (n = 6 ∧ id = 3) ∨ (n = 22 ∧ id = 9) := by
      cases faulty <;> terminal_cases n <;> simp [terminalPulseAt] at seen
      all_goals first | exact Or.inl ⟨rfl, seen.symm⟩ | exact Or.inr ⟨rfl, seen.symm⟩ | (split at seen <;> cases seen)
    rcases exactReady with ⟨rfl, rfl⟩ | ⟨rfl, rfl⟩
    · exact ⟨5, by decide, root, (terminalStartsSent merge faulty).1⟩
    · exact ⟨21, by decide, root, (terminalStartsSent merge faulty).2⟩
  · intro n stop seen
    rw [atEvent] at seen
    have exactArrival : n = 28 ∧ stop = RootShutdown.receipt ∧ faulty = false := by
      cases faulty <;> terminal_cases n <;> simp [terminalPulseAt] at seen
      all_goals first | exact ⟨rfl, seen.symm, rfl⟩ | (split at seen <;> cases seen)
    obtain ⟨rfl, rfl, rfl⟩ := exactArrival
    exact ⟨27, by decide, originalStop merge⟩
  · intro n req seen
    have response : (n = 32 ∧ req = grant) ∨ (n = 35 ∧ req = stop ∧ faulty = false) := by
      cases faulty <;> terminal_cases n <;> simp at seen
      all_goals first | exact Or.inl ⟨rfl, seen.symm⟩ | exact Or.inr ⟨rfl, seen.symm, rfl⟩
    rcases response with ⟨rfl, rfl⟩ | ⟨rfl, rfl, rfl⟩
    · refine ⟨32, Nat.le_refl _, ?_⟩
      rw [(before.1 32 (by decide)).1]; cases faulty <;> intro missing <;> cases missing
    · refine ⟨35, Nat.le_refl _, ?_⟩
      rw [((terminalBefore merge false).1 35 (by decide)).1]; intro missing; cases missing

#print axioms terminalCausalInputs

end Engine.V7.Proofs.R12b.RecoveredDecision

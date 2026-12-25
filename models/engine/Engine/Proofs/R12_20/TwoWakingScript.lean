import Engine.Proofs.R12_20.TwoWakingFork
import Engine.Proofs.FairContinuation.Script

/-! Row 20 `twoWakingParents`, part 5: the matched causal input tape and the
exact control, given the temporal premises of the two fixed runs. -/

namespace Engine.V7.Proofs.R12_20.TwoWaking

open Engine.V6 Contracts TimedFleet FairContinuation
open Engine.V7.Contracts.Proofs.R12a2
open Engine.V7.Proofs.R12b (atClock appendPrefix appendPrefixEnd overdueWithoutDutyRefutesParentRemedy)

noncomputable section

/-! ### The two runs and their labels -/

def twoRun (faulty : Bool) : Runner (rules (arm faulty)) :=
  match faulty with
  | false => originalRun
  | true => mutantRun

theorem twoRunBefore (faulty : Bool) :
    (∀ n ≤ 57, (twoRun faulty).state n = (fullPrefix faulty).state n ∧
      (twoRun faulty).sender n = (fullPrefix faulty).sender n) ∧
    ∀ n < 57, (twoRun faulty).owner n = (fullPrefix faulty).owner n ∧
      (twoRun faulty).event n = (fullPrefix faulty).event n ∧
      (twoRun faulty).senderEvent n = (fullPrefix faulty).senderEvent n := by
  cases faulty
  · exact (fullPrefix false).joinBefore originalTail rfl originalTailStarts (fullPrefixEnds false).2.symm
  · exact (fullPrefix true).joinBefore mutantTail rfl mutantTailStarts (fullPrefixEnds true).2.symm

def tailEvent (faulty : Bool) (n : Nat) : RuleRunner.Event :=
  if faulty && decide (n % 2 = 0) then .fleet enqueueLabel else .fleet .tick

theorem twoRunAfter (faulty : Bool) (n : Nat) :
    (twoRun faulty).owner (57 + n) = .daemon ∧
    (twoRun faulty).event (57 + n) = tailEvent faulty n ∧
    (twoRun faulty).senderEvent (57 + n) = none := by
  cases faulty
  · let p := fullPrefix false
    have start := originalTailStarts
    have mail := (fullPrefixEnds false).2.symm
    exact ⟨(p.joinOwnerAtTail originalTail rfl start mail n).trans rfl,
      (p.joinEventAtTail originalTail rfl start mail n).trans rfl, p.joinSenderEventAtTail originalTail rfl start mail n⟩
  · let p := fullPrefix true
    have start := mutantTailStarts
    have mail := (fullPrefixEnds true).2.symm
    exact ⟨(p.joinOwnerAtTail mutantTail rfl start mail n).trans
        (by change (if n % 2 = 0 then Part.daemon else .daemon) = _; split <;> rfl),
      (p.joinEventAtTail mutantTail rfl start mail n).trans (by
        change (if n % 2 = 0 then .fleet enqueueLabel else .fleet .tick) = tailEvent true n
        by_cases pulse : n % 2 = 0 <;> simp [tailEvent, pulse]),
      p.joinSenderEventAtTail mutantTail rfl start mail n⟩

def runOwner (faulty : Bool) : Nat → Part
  | 0 | 1 | 3 | 9 | 11 | 15 | 19 | 20 | 22 | 28 | 30 | 34 | 38 | 42 | 45 | 48 => .dispatch
  | 8 | 10 | 14 | 27 | 29 | 33 | 35 | 46 | 47 => .agent
  | 52 => if faulty then .daemon else .dispatch
  | 54 => if faulty then .daemon else .dispatch
  | _ => .daemon

def runEvent (faulty : Bool) : Nat → RuleRunner.Event
  | 0 => .fleet (.base (.engine (.engine (.create 0))))
  | 1 => .eligibility RuleRunner.grantLaunchVerdict
  | 2 => .fleet (.base (.admission (.reserve 3)))
  | 3 => .fleet (.base (.admission (.reply 3)))
  | 4 => .fleet (.start rootKey 3)
  | 5 => .fleet (.send 3)
  | 6 => .ingress (.ready 3)
  | 7 => .acceptReady 3
  | 8 => .fleet R12b.EarlyAnswerTrace.authorEvent
  | 9 => .fleet R12b.EarlyAnswerTrace.commitEvent
  | 10 => .fleet R12b.EarlyAnswerTrace.declareEvent
  | 11 => .duties (.answer 2 4)
  | 12 => .fleet R12b.EarlyAnswerTrace.registerEvent
  | 13 => .fleet (wakeLabel 0)
  | 14 => .fleet R12b.RootShutdown.submit
  | 15 => .fleet R12b.RootShutdown.answer
  | 16 => .ingress (.stopFeed R12b.RootShutdown.receipt)
  | 17 => .applyStop R12b.RootShutdown.receipt
  | 18 => .fleet R12b.RootShutdown.release
  | 19 => .fleet createPLabel
  | 20 => .eligibility pVerdict
  | 21 => .fleet reservePLabel
  | 22 => .fleet replyPLabel
  | 23 => .fleet (.start pKey 5)
  | 24 => .fleet (.send 5)
  | 25 => .ingress (.ready 5)
  | 26 => .acceptReady 5
  | 27 => .fleet (authorLabel 6)
  | 28 => .fleet (commitLabel 6)
  | 29 => .fleet (declareLabel 6)
  | 30 => .duties (.answer 6 7)
  | 31 => .fleet registerLabel
  | 32 => .fleet (wakeLabel 1)
  | 33 => .fleet (authorLabel 8)
  | 34 => .fleet (commitLabel 8)
  | 35 => .fleet (declareLabel 8)
  | 36 => .fleet registerLabel
  | 37 => .dutyInput (.work 7) 5
  | 38 => .fleet createChildLabel
  | 39 => .fleet eligibleChildLabel
  | 40 => .fleet .tick
  | 41 => .fleet nudgeLabel
  | 42 => .sender (.offer grant3)
  | 43 => .sender (.arrive grant3)
  | 44 => .sender (.receive grant3)
  | 45 => .sender (.offer stop4)
  | 46 => .sender (.arrive stop4)
  | 47 => .sender (.receive stop4)
  | 48 => .sender (.offer grant5)
  | 49 => .sender (.arrive grant5)
  | 50 => .sender (.receive grant5)
  | 51 => .fleet enqueueLabel
  | 52 => .fleet (if faulty then enqueueLabel else commitDutyLabel)
  | 53 => .dutyInput (.parent duty) 5
  | 54 => if faulty then .fleet enqueueLabel else .sender (.offer parentRef)
  | 55 => if faulty then .fleet enqueueLabel else .sender (.arrive parentRef)
  | 56 => if faulty then .fleet enqueueLabel else .sender (.receive parentRef)
  | n => tailEvent faulty (n - 57)

def runSignal (faulty : Bool) : Nat → Option RuleRunner.SenderAction
  | 42 => some (.offer grant3)
  | 43 => some (.arrive grant3)
  | 44 => some (.receive grant3)
  | 45 => some (.offer stop4)
  | 46 => some (.arrive stop4)
  | 47 => some (.receive stop4)
  | 48 => some (.offer grant5)
  | 49 => some (.arrive grant5)
  | 50 => some (.receive grant5)
  | 54 => if faulty then none else some (.offer parentRef)
  | 55 => if faulty then none else some (.arrive parentRef)
  | 56 => if faulty then none else some (.receive parentRef)
  | _ => none

local macro "run_cases " n:Lean.Parser.Tactic.elimTarget : tactic =>
  `(tactic| rcases $n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ |
    _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ |
    _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | later)

set_option maxHeartbeats 4000000 in
theorem twoLabels (faulty : Bool) (n : Nat) :
    (twoRun faulty).owner n = runOwner faulty n ∧ (twoRun faulty).event n = runEvent faulty n ∧
      (twoRun faulty).senderEvent n = runSignal faulty n := by
  by_cases earlier : n < 57
  · obtain ⟨own, observed, sig⟩ := (twoRunBefore faulty).2 n earlier
    rw [own, observed, sig]
    cases faulty <;> run_cases n <;> first | exact ⟨rfl, rfl, rfl⟩ | omega
  · obtain ⟨k, rfl⟩ := Nat.exists_eq_add_of_le (show 57 ≤ n by omega)
    obtain ⟨own, performed, sig⟩ := twoRunAfter faulty k
    rw [own, performed, sig, Nat.add_comm 57 k]
    change Part.daemon = .daemon ∧ tailEvent faulty k = tailEvent faulty (k + 57 - 57) ∧
      (none : Option RuleRunner.SenderAction) = none
    rw [Nat.add_sub_cancel] <;> exact ⟨rfl, rfl, rfl⟩

/-! ### The matched input tape -/

def entries : Nat → Option Input
  | 0 => some (.dispatch (.base (.engine (.engine (.create 0)))))
  | 1 => some (.eligibility RuleRunner.grantLaunchVerdict)
  | 6 => some (.ready 3)
  | 8 => some (.agent R12b.EarlyAnswerTrace.authorEvent)
  | 10 => some (.agent R12b.EarlyAnswerTrace.declareEvent)
  | 11 => some (.personAnswer 2 0)
  | 14 => some (.agent R12b.RootShutdown.submit)
  | 16 => some (.stopFeed R12b.RootShutdown.receipt)
  | 19 => some (.dispatch createPLabel)
  | 20 => some (.eligibility pVerdict)
  | 25 => some (.ready 5)
  | 27 => some (.agent (authorLabel 6))
  | 29 => some (.agent (declareLabel 6))
  | 30 => some (.personAnswer 6 0)
  | 33 => some (.agent (authorLabel 8))
  | 35 => some (.agent (declareLabel 8))
  | 37 => some (.dutyTaken (.work 7) 5)
  | 38 => some (.dispatch createChildLabel)
  | 43 => some (.senderAccepted grant3)
  | 46 => some (.senderAccepted stop4)
  | 49 => some (.senderAccepted grant5)
  | 53 => some (.dutyTaken (.parent duty) 5)
  | 55 => some (.senderAccepted parentRef)
  | _ => none

def takes (faulty : Bool) (n : Nat) : Bool := !faulty || n != 55

def inputTape (faulty : Bool) : InputTrace := sampleScript entries (takes faulty) {}

@[local simp] theorem inputTapeAt (faulty : Bool) (n : Nat) :
    (inputTape faulty).at n = if takes faulty n then entries n else none := by
  simp [inputTape]

attribute [local simp] entries takes runEvent runOwner runSignal tailEvent nativeInputAt Input.isNativeIntake
attribute [local simp] DispatchCommand timedEvent RuleRunner.Event.capturedFleet NativeDuties.Event.timedEvent
attribute [local simp] RuleRunner.EligibilityVerdict.event R12b.EarlyAnswerTrace.authorEvent
attribute [local simp] R12b.EarlyAnswerTrace.declareEvent R12b.EarlyAnswerTrace.commitEvent
attribute [local simp] R12b.EarlyAnswerTrace.registerEvent R12b.RootShutdown.submit R12b.RootShutdown.answer
attribute [local simp] R12b.RootShutdown.release wakeLabel createPLabel reservePLabel replyPLabel authorLabel
attribute [local simp] commitLabel declareLabel registerLabel createChildLabel eligibleChildLabel nudgeLabel
attribute [local simp] enqueueLabel commitDutyLabel grant3 stop4 grant5 parentRef

private theorem tailNative (faulty : Bool) (n : Nat) : nativeInputAt (tailEvent faulty n) = none := by
  unfold tailEvent
  split <;> rfl

private theorem tailTimed (faulty : Bool) (n : Nat) :
    timedEvent (tailEvent faulty n) = some (if faulty && decide (n % 2 = 0) then .base (.engine (.enqueue duty)) else .tick) := by
  unfold tailEvent
  split <;> rfl

private theorem sentAt (faulty : Bool) (n id : Nat) (key : EscalationKey) (labelled : runEvent faulty n = .fleet (.send id))
    (sent : (timed ((twoRun faulty).state (n + 1))).sent id = some ())
    (outbox : (world ((twoRun faulty).state (n + 1))).daemon.runtimeOutbox id = some key) :
    StartSent (twoRun faulty) n id key := by
  refine ⟨?_, sent, outbox⟩
  change timedEvent ((twoRun faulty).event n) = _
  rw [(twoLabels faulty n).2.1, labelled]
  rfl

theorem rootStartSent (faulty : Bool) : StartSent (twoRun faulty) 5 3 rootKey := by
  have cut := ((twoRunBefore faulty).1 6 (by decide)).1
  refine sentAt faulty 5 3 rootKey rfl ?_ ?_
  · rw [cut]; cases faulty <;> rfl
  · rw [cut]; cases faulty <;> rfl

theorem targetStartSent (faulty : Bool) : StartSent (twoRun faulty) 24 5 pKey := by
  have cut := ((twoRunBefore faulty).1 25 (by decide)).1
  refine sentAt faulty 24 5 pKey rfl ?_ ?_
  · rw [cut]; cases faulty <;> rfl
  · rw [cut]; cases faulty <;> rfl

theorem rootNewStop (faulty : Bool) : NewStop (twoRun faulty) 15 R12b.RootShutdown.receipt := by
  have before := ((twoRunBefore faulty).1 15 (by decide)).1
  have after := ((twoRunBefore faulty).1 16 (by decide)).1
  change (twoRun faulty).owner 15 = _ ∧ _
  rw [(twoLabels faulty 15).1]
  refine ⟨rfl, R12b.RootShutdown.working, R12b.RootShutdown.parked, ?_, ?_, rfl, (by intro h; cases h), rfl, rfl⟩
  · rw [before]; cases faulty <;> rfl
  · rw [after]; cases faulty <;> exact R12b.RootShutdown.stoppedRow _

set_option maxHeartbeats 8000000 in
theorem twoRunCausalInputs (faulty : Bool) : CausalInputs (twoRun faulty) (inputTape faulty) := by
  let r := twoRun faulty
  have atOwner (n : Nat) := (twoLabels faulty n).1
  have atEvent (n : Nat) := (twoLabels faulty n).2.1
  have atSender (n : Nat) := (twoLabels faulty n).2.2
  have native : NativeInputsFit r (inputTape faulty) := by
    constructor
    · intro n e; rw [atEvent]; cases faulty <;> run_cases n <;> simp only [runEvent, tailNative] <;> simp
    · intro n e specific received; rw [atEvent]
      cases faulty <;> run_cases n <;> simp at received ⊢
      all_goals first | (cases received; rfl) | (cases received; cases specific) | simp [tailNative]
  refine ⟨⟨native, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_,
    ?_, sampleScriptListed, sampleScriptOrdered, ?_⟩, ?_, ?_, ?_⟩
  · intro n id; rw [atEvent]; cases faulty <;> run_cases n <;> simp <;> split <;> simp
  · intro n stop; rw [atEvent]; cases faulty <;> run_cases n <;> simp <;> split <;> simp
  · intro n id seen
    simp only [Seen, atEvent] at seen
    cases faulty <;> run_cases n <;> simp only [runEvent, tailTimed] at seen <;> simp at seen
    all_goals first
      | (subst id; exact ⟨6, by decide, rfl⟩)
      | (subst id; exact ⟨25, by decide, rfl⟩)
      | (split at seen <;> cases seen)
  · intro n ask seen
    simp only [Seen, atEvent] at seen
    cases faulty <;> run_cases n <;> simp only [runEvent, tailTimed] at seen <;> simp at seen
    all_goals first
      | (subst ask; rw [((twoRunBefore _).1 11 (by decide)).1]; exact ⟨_, rfl, rfl⟩)
      | (subst ask; rw [((twoRunBefore _).1 30 (by decide)).1]; exact ⟨_, rfl, rfl⟩)
      | (split at seen <;> cases seen)
  · intro n episode
    simp only [Seen, atEvent]
    cases faulty <;> run_cases n <;> simp only [runEvent, tailTimed] <;> simp <;> split <;> simp
  · intro n episode; rw [atEvent]; cases faulty <;> run_cases n <;> simp <;> split <;> simp
  · intro n id; rw [atEvent]; cases faulty <;> run_cases n <;> simp <;> split <;> simp
  · intro n; rw [atEvent]; cases faulty <;> run_cases n <;> simp <;> split <;> simp
  · intro n e; rw [atSender, atOwner, atEvent]; cases faulty <;> run_cases n <;> simp
  · intro n req; rw [atSender]; cases faulty <;> run_cases n <;> simp
  · intro n req; rw [atSender]; cases faulty <;> run_cases n <;> simp
  · intro n req; rw [atSender]; cases faulty <;> run_cases n <;> simp
  · intro n e; rw [atOwner, atEvent]; cases faulty <;> run_cases n <;> simp
  · intro n e; simp only [Seen, atOwner, atEvent]
    cases faulty <;> run_cases n <;> simp <;> first | (intro h; cases h; simp) | trivial
  · apply sampleScriptDelivers
    intro n entry listed mandatory
    by_cases optional : n = 55
    · subst n
      have same : Input.senderAccepted parentRef = entry := Option.some.inj listed
      subst entry
      exact (mandatory trivial).elim
    · simp [takes, optional]
  · rw [((twoRunBefore faulty).1 0 (by decide)).1]; cases faulty <;> rfl
  · intro n id seen
    rw [atEvent] at seen
    have arriving : (n = 6 ∧ id = 3) ∨ (n = 25 ∧ id = 5) := by
      cases faulty <;> run_cases n <;> simp at seen
      all_goals first | exact Or.inl ⟨rfl, seen.symm⟩ | exact Or.inr ⟨rfl, seen.symm⟩ |
        (split at seen <;> cases seen)
    rcases arriving with ⟨rfl, rfl⟩ | ⟨rfl, rfl⟩
    · exact ⟨5, by decide, rootKey, rootStartSent faulty⟩
    · exact ⟨24, by decide, pKey, targetStartSent faulty⟩
  · intro n stop seen
    rw [atEvent] at seen
    have arriving : n = 16 ∧ stop = R12b.RootShutdown.receipt := by
      cases faulty <;> run_cases n <;> simp at seen
      all_goals first | exact ⟨rfl, seen.symm⟩ | (split at seen <;> cases seen)
    obtain ⟨rfl, rfl⟩ := arriving
    exact ⟨15, by decide, rootNewStop faulty⟩
  · intro n req accepted
    have arriving : (n = 43 ∧ req = grant3) ∨ (n = 46 ∧ req = stop4) ∨ (n = 49 ∧ req = grant5) ∨
        (n = 55 ∧ req = parentRef ∧ faulty = false) := by
      cases faulty <;> run_cases n <;> simp at accepted
      all_goals first
        | exact Or.inl ⟨rfl, accepted.symm⟩
        | exact Or.inr (Or.inl ⟨rfl, accepted.symm⟩)
        | exact Or.inr (Or.inr (Or.inl ⟨rfl, accepted.symm⟩))
        | exact Or.inr (Or.inr (Or.inr ⟨rfl, accepted.symm, rfl⟩))
    rcases arriving with ⟨rfl, rfl⟩ | ⟨rfl, rfl⟩ | ⟨rfl, rfl⟩ | ⟨rfl, rfl, rfl⟩
    · refine ⟨43, Nat.le_refl _, ?_⟩
      rw [((twoRunBefore faulty).1 43 (by decide)).1]
      cases faulty <;> intro absent <;> cases absent
    · refine ⟨46, Nat.le_refl _, ?_⟩
      rw [((twoRunBefore faulty).1 46 (by decide)).1]
      cases faulty <;> intro absent <;> cases absent
    · refine ⟨49, Nat.le_refl _, ?_⟩
      rw [((twoRunBefore faulty).1 49 (by decide)).1]
      cases faulty <;> intro absent <;> cases absent
    · refine ⟨55, Nat.le_refl _, ?_⟩
      rw [((twoRunBefore false).1 55 (by decide)).1]
      intro absent; cases absent

#print axioms inputTape
#print axioms twoLabels
#print axioms rootStartSent
#print axioms targetStartSent
#print axioms rootNewStop
#print axioms twoRunCausalInputs

/-! ### The control -/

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

theorem twoRunBoots (faulty : Bool) : Boots (twoRun faulty) := by
  unfold Boots
  rw [((twoRunBefore faulty).1 0 (by decide)).1, ((twoRunBefore faulty).1 0 (by decide)).2]
  cases faulty <;>
    exact ⟨⟨1, 1, _, rfl⟩, ⟨.a2, rfl⟩, (by intro _ h; cases h), (by intro _ h; cases h), rfl, rfl⟩

set_option maxHeartbeats 2000000 in
theorem twoRunsMatch :
    (∀ n ≤ 51, originalRun.state n = mutantRun.state n ∧ originalRun.sender n = mutantRun.sender n) ∧
    ∀ n < 51, originalRun.owner n = mutantRun.owner n ∧ originalRun.event n = mutantRun.event n ∧
      originalRun.senderEvent n = mutantRun.senderEvent n := by
  constructor
  · intro n before
    have a := (twoRunBefore false).1 n (by omega)
    have b := (twoRunBefore true).1 n (by omega)
    run_cases n <;> first | exact ⟨a.1.trans b.1.symm, a.2.trans b.2.symm⟩ | omega
  · intro n before
    have a := (twoLabels false n)
    have b := (twoLabels true n)
    run_cases n <;> first | exact ⟨a.1.trans b.1.symm, a.2.1.trans b.2.1.symm, a.2.2.trans b.2.2.symm⟩ | omega

theorem cutDue (b : Boundary) (limit : b.admissionLimit duty.child.issue = 1) :
    ParentDue pNudged b duty := by
  refine ⟨cutCurrent, cutSlot, Or.inl rfl, ?_⟩
  change ∃ t, (fleet pNudged).engine.eligibleSince duty.child = some t ∧
    t + b.admissionLimit duty.child.issue ≤ (timed pNudged).now
  rw [limit]
  exact ⟨0, rfl, Nat.le_refl 1⟩

theorem twoAtCapacity (faulty : Bool) (input : InputTrace) :
    AtCapacity (twoRun faulty) (project (twoRun faulty) input) 51 duty := by
  unfold AtCapacity
  rw [((twoRunBefore faulty).1 51 (by decide)).1]
  have due := cutDue (project (twoRun faulty) input) rfl
  cases faulty <;> exact ⟨rfl, rfl, rfl, due, rfl⟩

theorem twoWakes (faulty : Bool) :
    (0 : IssueId) ≠ duty.parent.issue ∧
    ∃ m k, m < k ∧ k < 51 ∧ WakeOn (twoRun faulty) m (rootKey, 2) ∧
      WakeOn (twoRun faulty) k (duty.parent, 6) ∧
      (world ((twoRun faulty).state m)).dispatch.issues duty.child.issue = none := by
  have s13 := ((twoRunBefore faulty).1 13 (by decide)).1
  have s14 := ((twoRunBefore faulty).1 14 (by decide)).1
  have s32 := ((twoRunBefore faulty).1 32 (by decide)).1
  have s33 := ((twoRunBefore faulty).1 33 (by decide)).1
  refine ⟨by decide, 13, 32, by decide, by decide, ⟨?_, ?_, ?_, ?_⟩, ⟨?_, ?_, ?_, ?_⟩, ?_⟩
  · rw [s13]; cases faulty <;> exact rootWakeFacts.1
  · change timedEvent ((twoRun faulty).event 13) = _
    rw [(twoLabels faulty 13).2.1]; rfl
  · rw [s14]; cases faulty <;> exact rootWakeFacts.2.1
  · rw [s14]; cases faulty <;> exact rootWakeFacts.2.2.1
  · rw [s32]; cases faulty <;> exact targetWakeFacts.1
  · change timedEvent ((twoRun faulty).event 32) = _
    rw [(twoLabels faulty 32).2.1]; rfl
  · rw [s33]; cases faulty <;> exact targetWakeFacts.2.1
  · rw [s33]; cases faulty <;> exact targetWakeFacts.2.2
  · rw [s13]; cases faulty <;> exact rootWakeFacts.2.2.2

theorem originalPaysDuty : (fleet (originalRun.state 53)).engine.owed duty = some ⟨1, 2⟩ := by
  change (fleet ((twoRun false).state 53)).engine.owed duty = some ⟨1, 2⟩
  rw [((twoRunBefore false).1 53 (by decide)).1]
  rfl

set_option maxHeartbeats 2000000 in
theorem mutantOmitsDuty (n : Nat) (later : 51 ≤ n) :
    duty.current (world (mutantRun.state n)) ∧ (fleet (mutantRun.state n)).engine.owed duty = none := by
  by_cases earlier : n < 57
  · have observed := ((twoRunBefore true).1 n (by omega)).1
    change duty.current (world ((twoRun true).state n)) ∧ (fleet ((twoRun true).state n)).engine.owed duty = none
    rw [observed]
    have cases : n = 51 ∨ n = 52 ∨ n = 53 ∨ n = 54 ∨ n = 55 ∨ n = 56 := by omega
    rcases cases with rfl | rfl | rfl | rfl | rfl | rfl <;> exact ⟨cutCurrent, rfl⟩
  · obtain ⟨k, rfl⟩ := Nat.exists_eq_add_of_le (show 57 ≤ n by omega)
    unfold mutantRun
    rw [(fullPrefix true).joinStateAtTail mutantTail rfl mutantTailStarts (fullPrefixEnds true).2.symm k]
    exact ⟨cutCurrent, rfl⟩

/-- The exact control from the two runs' temporal premises. -/
theorem twoWakingOfMatchedTemporal (original : CertifiedOriginal Temporal ParentRemedy)
    (aFair : Temporal originalRun) (bFair : Temporal mutantRun) : r12_20_twoWakingParents := by
  let good := originalRun
  let bad := mutantRun
  let aInput := inputTape false
  let bInput := inputTape true
  have aBoot : Boots good := twoRunBoots false
  have bBoot : Boots bad := twoRunBoots true
  have aFit : CausalInputs good aInput := twoRunCausalInputs false
  have bFit : CausalInputs bad bInput := twoRunCausalInputs true
  have aCapacity := twoAtCapacity false aInput
  have bCapacity := twoAtCapacity true bInput
  have ⟨sameStates, sameMoves⟩ := twoRunsMatch
  have pairMatches : MatchedArrivals aInput bInput 51 true := by
    apply sampleScriptMatches
    · intro n earlier
      have different : n ≠ 55 := by omega
      simp [takes, different]
    · intro n entry present mandatory
      by_cases equal : n = 55
      · subst n; cases present; exact (mandatory trivial).elim
      · simp [takes, equal]
  have causal : CausalArrivals good bad aInput bInput := by
    have equalAt (n : Nat) (different : n ≠ 55) : aInput.at n = bInput.at n := by
      change (inputTape false).at n = (inputTape true).at n
      simp [takes, different]
    and_intros
    · intro n id present _
      by_cases equal : n = 55
      · subst n; cases present
      · exact (equalAt n equal).symm
    · intro n id present _
      by_cases equal : n = 55
      · subst n; cases present
      · exact equalAt n equal
    · intro n req present available
      by_cases equal : n = 55
      · subst n
        have exactReq : req = parentRef := by
          change some (Input.senderAccepted parentRef) = some (.senderAccepted req) at present
          cases present
          rfl
        subst req
        obtain ⟨m, earlier, durable⟩ := available
        have state := ((twoRunBefore true).1 m (by omega)).1
        change RuleRunner.DurableReply ((twoRun true).state m) parentRef ≠ none at durable
        rw [state] at durable
        run_cases m <;> first | exact (durable rfl).elim | omega
      · exact (equalAt n equal).symm
    · intro n req present _
      by_cases equal : n = 55
      · subst n; change none = some (Input.senderAccepted req) at present; cases present
      · exact equalAt n equal
    · intro n receipt present _
      by_cases equal : n = 55
      · subst n; change some (Input.senderAccepted parentRef) = some (Input.stopFeed receipt) at present; cases present
      · exact (equalAt n equal).symm
    · intro n receipt present _
      by_cases equal : n = 55
      · subst n; change none = some (Input.stopFeed receipt) at present; cases present
      · exact equalAt n equal
    · intro n which attempt present _
      by_cases equal : n = 55
      · subst n; change some (Input.senderAccepted parentRef) = some (Input.dutyTaken which attempt) at present
        cases present
      · exact (equalAt n equal).symm
    · intro n which attempt present _
      by_cases equal : n = 55
      · subst n; change none = some (Input.dutyTaken which attempt) at present; cases present
      · exact equalAt n equal
  have aWakes := twoWakes false
  have bWakes := twoWakes true
  refine ⟨onlyParentFault, original, good, bad, aInput, bInput, 51, (duty, (rootKey, 2), 6), aBoot, bBoot,
    aFit, bFit, rfl, pairMatches, causal, sameStates, sameMoves, aFair, bFair,
    ⟨aCapacity, aWakes⟩, ⟨bCapacity, bWakes⟩,
    ⟨53, by decide, ?_⟩, mutantOmitsDuty, original good aInput aBoot aFit aFair,
    overdueWithoutDutyRefutesParentRemedy bCapacity.2.2.2.1 mutantOmitsDuty⟩
  change (fleet (originalRun.state 53)).engine.owed duty ≠ none
  rw [originalPaysDuty]
  intro impossible
  cases impossible

#print axioms twoRunBoots
#print axioms twoRunsMatch
#print axioms cutDue
#print axioms twoAtCapacity
#print axioms twoWakes
#print axioms originalPaysDuty
#print axioms mutantOmitsDuty
#print axioms twoWakingOfMatchedTemporal

end

end Engine.V7.Proofs.R12_20.TwoWaking

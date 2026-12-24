import Engine.Proofs.R12_20.RearmQuiet
import Engine.Proofs.FairContinuation.Script

/-!
# R12 row 20, rearm: outside inputs and the exact control

Both tapes share one script and every non-response arrival. Only the Original
arm takes the two response inputs of episode 1: its duty intake (sample 33)
and the sender's acceptance of its Dispatch reply (sample 35). Neither input
is available to the mutant, which never offers that duty or reply.
-/

namespace Engine.V7.Proofs.R12_20.Rearm

open Engine.V6 Contracts TimedFleet
open Engine.V7.Proofs.R12b.ParentTrace Engine.V7.Proofs.R12b.ReplayTrace
open Engine.V7.Contracts.FairContinuation Engine.V7.Contracts.Proofs.R12a2

private def rootEscalation : EscalationKey := ⟨0, 0⟩
private def childEscalation : EscalationKey := ⟨1, 0⟩
private def grantRef : RuleRunner.RequestRef := .grant 3
private def childVerdict : RuleRunner.EligibilityVerdict :=
  { issue := 1, eligibility := ⟨⟨1, 0⟩, true⟩, source := .other, ordinal := 1 }

def rearmEntries : Nat → Option Input
  | 0 => some (.dispatch (.base (.engine (.engine (.create 0)))))
  | 1 => some (.eligibility RuleRunner.grantLaunchVerdict)
  | 6 => some (.ready 3)
  | 8 => some (.dispatch (.base (.engine (.engine (.create 1)))))
  | 9 => some (.eligibility childVerdict)
  | 10 => some (.agent (.base (.engine (.engine (.waitDeclared 0)))))
  | 14 => some (.agent (.base (.engine (.engine (.authorAsk 2 3)))))
  | 16 => some (.agent (.base (.engine (.engine (.declarePersonWait 0 2 3)))))
  | 20 => some (.dutyTaken (.parent duty) 3)
  | 22 => some (.senderAccepted grantRef)
  | 25 => some (.senderAccepted (.parent duty))
  | 27 => some (.agent (coreEvent (.decide duty)))
  | 33 => some (.dutyTaken (.parent rearmKey) 3)
  | 35 => some (.senderAccepted rearmRequest)
  | _ => none

def rearmTakes (faulty : Bool) (n : Nat) : Bool := !faulty || (n != 33 && n != 35)

def rearmTape (faulty : Bool) : InputTrace := sampleScript rearmEntries (rearmTakes faulty) {}

@[local simp] private theorem rearmInputAt (faulty : Bool) (n : Nat) :
    (rearmTape faulty).at n = if rearmTakes faulty n then rearmEntries n else none := by
  simp [rearmTape]

def rearmRun (merge : OpaqueMerge.State) : (faulty : Bool) → Runner (armRules faulty)
  | false => goodRun merge
  | true => badRun merge

def tailEvent (faulty : Bool) (n : Nat) : RuleRunner.Event :=
  if faulty && decide (n % 2 = 0) then .fleet rearmEnqueue else .fleet .tick

private def rearmOwner (faulty : Bool) : Nat → Part
  | 0 | 1 | 3 | 8 | 9 | 15 | 19 | 21 | 24 | 28 | 29 => .dispatch
  | 10 | 14 | 16 | 27 => .agent
  | 32 | 34 => if faulty then .daemon else .dispatch
  | _ => .daemon

private def rearmEvent (faulty : Bool) : Nat → RuleRunner.Event
  | 0 => .fleet (.base (.engine (.engine (.create 0))))
  | 1 => .eligibility RuleRunner.grantLaunchVerdict
  | 2 => .fleet (.base (.admission (.reserve 3)))
  | 3 => .fleet (.base (.admission (.reply 3)))
  | 4 => .fleet (.start rootEscalation 3)
  | 5 => .fleet (.send 3)
  | 6 => .ingress (.ready 3)
  | 7 => .acceptReady 3
  | 8 => .fleet (.base (.engine (.engine (.create 1))))
  | 9 => .eligibility childVerdict
  | 10 => .fleet (.base (.engine (.engine (.waitDeclared 0))))
  | 11 => .fleet (.base (.engine (.engine (.waitAccepted 0))))
  | 12 => .fleet (.base (.engine (.eligibleChild childEscalation)))
  | 13 => .fleet .tick
  | 14 => .fleet (.base (.engine (.engine (.authorAsk 2 3))))
  | 15 => .fleet (.base (.engine (.engine (.commitAsk 2))))
  | 16 => .fleet (.base (.engine (.engine (.declarePersonWait 0 2 3))))
  | 17 => .fleet (.base (.engine (.engine (.acceptPersonWait 0))))
  | 18 => .fleet (.base (.engine (.enqueue duty)))
  | 19 => .fleet (.base (.engine (.commit duty)))
  | 20 => .dutyInput (.parent duty) 3
  | 21 => .sender (.offer grantRef)
  | 22 => .sender (.arrive grantRef)
  | 23 => .sender (.receive grantRef)
  | 24 => .sender (.offer (.parent duty))
  | 25 => .sender (.arrive (.parent duty))
  | 26 => .sender (.receive (.parent duty))
  | 27 => .fleet (coreEvent (.decide duty))
  | 28 => .fleet (coreEvent (.commitParentChoice duty))
  | 29 => .fleet (coreEvent (.commitParentEffect duty))
  | 30 => .fleet .tick
  | 31 => .fleet rearmEnqueue
  | 32 => if faulty then .fleet .tick else .fleet rearmCommit
  | 33 => if faulty then .fleet rearmEnqueue else .dutyInput (.parent rearmKey) 3
  | 34 => if faulty then .fleet .tick else .sender (.offer rearmRequest)
  | 35 => if faulty then .fleet rearmEnqueue else .sender (.arrive rearmRequest)
  | 36 => if faulty then .fleet .tick else .sender (.receive rearmRequest)
  | n => tailEvent faulty (n - 37)

private def rearmSignal (faulty : Bool) : Nat → Option RuleRunner.SenderAction
  | 21 => some (.offer grantRef)
  | 22 => some (.arrive grantRef)
  | 23 => some (.receive grantRef)
  | 24 => some (.offer (.parent duty))
  | 25 => some (.arrive (.parent duty))
  | 26 => some (.receive (.parent duty))
  | 34 => if faulty then none else some (.offer rearmRequest)
  | 35 => if faulty then none else some (.arrive rearmRequest)
  | 36 => if faulty then none else some (.receive rearmRequest)
  | _ => none

local macro "rearm_cases " n:Lean.Parser.Tactic.elimTarget : tactic =>
  `(tactic| rcases $n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _
    | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | later)

theorem rearmRunAfter (merge : OpaqueMerge.State) (faulty : Bool) (k : Nat) :
    (rearmRun merge faulty).owner (37 + k) = .daemon ∧
    (rearmRun merge faulty).event (37 + k) = tailEvent faulty k ∧
    (rearmRun merge faulty).senderEvent (37 + k) = none := by
  cases faulty
  · obtain ⟨_, _, own, ev, sig, _⟩ := goodRunAfter merge k
    exact ⟨own, ev, sig⟩
  · show (badRun merge).owner (37 + k) = .daemon ∧ (badRun merge).event (37 + k) = tailEvent true k ∧
      (badRun merge).senderEvent (37 + k) = none
    rw [show 37 + k = 31 + (6 + k) by omega]
    obtain ⟨_, _, own, ev, sig, _⟩ := badRunAfter merge (6 + k)
    rw [own, ev, sig]
    refine ⟨rfl, ?_, rfl⟩
    by_cases even : k % 2 = 0
    · rw [ite_eq_left (show (6 + k) % 2 = 0 by omega)]
      simp [tailEvent, even]
    · rw [ite_eq_right (show ¬ (6 + k) % 2 = 0 by omega)]
      simp [tailEvent, even]

#print axioms rearmRunAfter

set_option maxHeartbeats 4000000 in
theorem rearmLabels (merge : OpaqueMerge.State) (faulty : Bool) (n : Nat) :
    (rearmRun merge faulty).owner n = rearmOwner faulty n ∧ (rearmRun merge faulty).event n = rearmEvent faulty n ∧
      (rearmRun merge faulty).senderEvent n = rearmSignal faulty n := by
  by_cases earlier : n < 37
  · cases faulty <;> rearm_cases n <;> first | omega | exact ⟨rfl, rfl, rfl⟩
  · obtain ⟨k, rfl⟩ := Nat.exists_eq_add_of_le (Nat.not_lt.mp earlier)
    obtain ⟨own, performed, sig⟩ := rearmRunAfter merge faulty k
    rw [own, performed, sig, Nat.add_comm 37 k]
    change Part.daemon = .daemon ∧ tailEvent faulty k = tailEvent faulty (k + 37 - 37) ∧
      (none : Option RuleRunner.SenderAction) = none
    rw [Nat.add_sub_cancel] <;> exact ⟨rfl, rfl, rfl⟩

#print axioms rearmLabels

attribute [local simp] rearmEntries rearmTakes rearmEvent rearmOwner rearmSignal grantRef nativeInputAt
  Input.isNativeIntake
attribute [local simp] DispatchCommand timedEvent RuleRunner.Event.capturedFleet NativeDuties.Event.timedEvent
attribute [local simp] RuleRunner.EligibilityVerdict.event

private theorem tailNative (faulty : Bool) (n : Nat) : nativeInputAt (tailEvent faulty n) = none := by
  unfold tailEvent
  cases faulty <;> split <;> rfl

private theorem tailTimed (faulty : Bool) (n : Nat) :
    timedEvent (tailEvent faulty n) = some (if faulty && decide (n % 2 = 0) then rearmEnqueue else .tick) := by
  unfold tailEvent
  split <;> rfl

private theorem startsSent (merge : OpaqueMerge.State) (faulty : Bool) :
    StartSent (rearmRun merge faulty) 5 3 rootEscalation := by
  refine ⟨?_, ?_, ?_⟩
  · change timedEvent ((rearmRun merge faulty).event 5) = _
    rw [(rearmLabels merge faulty 5).2.1]; rfl
  · change (timed ((rearmRun merge faulty).state 6)).sent 3 = _
    cases faulty <;> rfl
  · change (world ((rearmRun merge faulty).state 6)).daemon.runtimeOutbox 3 = _
    cases faulty <;> rfl

set_option maxHeartbeats 8000000 in
theorem rearmCausalInputs (merge : OpaqueMerge.State) (faulty : Bool) :
    CausalInputs (rearmRun merge faulty) (rearmTape faulty) := by
  have atOwner (n : Nat) := (rearmLabels merge faulty n).1
  have atEvent (n : Nat) := (rearmLabels merge faulty n).2.1
  have atSender (n : Nat) := (rearmLabels merge faulty n).2.2
  have native : NativeInputsFit (rearmRun merge faulty) (rearmTape faulty) := by
    constructor
    · intro n e; rw [atEvent]; cases faulty <;> rearm_cases n <;> simp only [rearmEvent, tailNative] <;> simp
    · intro n e specific received; rw [atEvent]
      cases faulty <;> rearm_cases n <;> simp at received ⊢
      all_goals first | (cases received; rfl) | (cases received; cases specific)
  refine ⟨⟨native, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_,
    ?_, sampleScriptListed, sampleScriptOrdered, ?_⟩, ?_, ?_, ?_⟩
  · intro n id; rw [atEvent]; cases faulty <;> rearm_cases n <;> simp [tailEvent] <;> split <;> simp
  · intro n stop; rw [atEvent]; cases faulty <;> rearm_cases n <;> simp [tailEvent] <;> split <;> simp
  · intro n id seen
    simp only [Seen, atEvent] at seen
    cases faulty <;> rearm_cases n <;> simp only [rearmEvent, tailTimed] at seen <;> simp at seen
    all_goals first | (subst id; exact ⟨6, by decide, rfl⟩) | (split at seen <;> cases seen)
  · intro n ask seen
    simp only [Seen, atEvent] at seen
    cases faulty <;> rearm_cases n <;> simp only [rearmEvent, tailTimed] at seen <;> simp at seen <;>
      split at seen <;> cases seen
  · intro n episode
    simp only [Seen, atEvent]
    cases faulty <;> rearm_cases n <;> simp only [rearmEvent, tailTimed] <;> simp <;> split <;> simp
  · intro n episode; rw [atEvent]; cases faulty <;> rearm_cases n <;> simp [tailEvent] <;> split <;> simp
  · intro n id; rw [atEvent]; cases faulty <;> rearm_cases n <;> simp [tailEvent] <;> split <;> simp
  · intro n; rw [atEvent]; cases faulty <;> rearm_cases n <;> simp [tailEvent] <;> split <;> simp
  · intro n e; rw [atSender, atOwner, atEvent]; cases faulty <;> rearm_cases n <;> simp
  · intro n req; rw [atSender]; cases faulty <;> rearm_cases n <;> simp
  · intro n req; rw [atSender]; cases faulty <;> rearm_cases n <;> simp
  · intro n req; rw [atSender]; cases faulty <;> rearm_cases n <;> simp
  · intro n e; rw [atOwner, atEvent]; cases faulty <;> rearm_cases n <;> simp
  · intro n e; simp only [Seen, atOwner, atEvent]
    cases faulty <;> rearm_cases n <;> simp <;> first | (intro h; cases h; simp) | trivial
  · apply sampleScriptDelivers
    intro n entry listed mandatory
    by_cases first : n = 33
    · subst first
      have same : Input.dutyTaken (.parent rearmKey) 3 = entry := Option.some.inj listed
      subst entry
      exact (mandatory trivial).elim
    · by_cases second : n = 35
      · subst second
        have same : Input.senderAccepted rearmRequest = entry := Option.some.inj listed
        subst entry
        exact (mandatory trivial).elim
      · simp [rearmTakes, first, second]
  · cases faulty <;> rfl
  · intro n id seen
    rw [atEvent] at seen
    have arriving : n = 6 ∧ id = 3 := by
      cases faulty <;> rearm_cases n <;> simp [tailEvent] at seen
      all_goals first | exact ⟨rfl, seen.symm⟩ | (split at seen <;> cases seen)
    obtain ⟨rfl, rfl⟩ := arriving
    exact ⟨5, by decide, rootEscalation, startsSent merge faulty⟩
  · intro n stop seen
    rw [atEvent] at seen
    cases faulty <;> rearm_cases n <;> simp [tailEvent] at seen <;> split at seen <;> cases seen
  · intro n req accepted
    have arriving : (n = 22 ∧ req = grantRef) ∨ (n = 25 ∧ req = .parent duty) ∨
        (n = 35 ∧ req = rearmRequest ∧ faulty = false) := by
      cases faulty <;> rearm_cases n <;> simp at accepted
      all_goals first
        | exact Or.inl ⟨rfl, accepted.symm⟩
        | exact Or.inr (Or.inl ⟨rfl, accepted.symm⟩)
        | exact Or.inr (Or.inr ⟨rfl, accepted.symm, rfl⟩)
    rcases arriving with ⟨rfl, rfl⟩ | ⟨rfl, rfl⟩ | ⟨rfl, rfl, rfl⟩
    · refine ⟨22, Nat.le_refl _, ?_⟩
      cases faulty <;> intro absent <;> cases absent
    · refine ⟨25, Nat.le_refl _, ?_⟩
      cases faulty <;> intro absent <;> cases absent
    · refine ⟨33, by decide, ?_⟩
      intro absent
      cases absent

#print axioms rearmTape
#print axioms rearmCausalInputs

theorem goodCausalInputs (merge : OpaqueMerge.State) : CausalInputs (goodRun merge) (rearmTape false) :=
  rearmCausalInputs merge false

theorem badCausalInputs (merge : OpaqueMerge.State) : CausalInputs (badRun merge) (rearmTape true) :=
  rearmCausalInputs merge true

#print axioms goodCausalInputs
#print axioms badCausalInputs

private theorem tapesAgree (n : Nat) (first : n ≠ 33) (second : n ≠ 35) :
    (rearmTape false).at n = (rearmTape true).at n := by
  simp [rearmTakes, first, second]

theorem rearmMatched : MatchedArrivals (rearmTape false) (rearmTape true) 31 true := by
  apply sampleScriptMatches
  · intro n early
    have first : n ≠ 33 := by omega
    have second : n ≠ 35 := by omega
    simp [rearmTakes, first, second]
  · intro n entry present mandatory
    by_cases first : n = 33
    · subst first; cases present; exact (mandatory trivial).elim
    · by_cases second : n = 35
      · subst second; cases present; exact (mandatory trivial).elim
      · simp [rearmTakes, first, second]

#print axioms rearmMatched

set_option maxHeartbeats 4000000 in
/-- The mutant never has a durable reply to the episode 1 request. -/
private theorem badNoRearmReply (merge : OpaqueMerge.State) (m : Nat) (early : m ≤ 35) :
    RuleRunner.DurableReply ((badRun merge).state m) rearmRequest = none := by
  rearm_cases m <;> first | rfl | omega

set_option maxHeartbeats 2000000 in
theorem rearmCausalArrivals (merge : OpaqueMerge.State) :
    CausalArrivals (goodRun merge) (badRun merge) (rearmTape false) (rearmTape true) := by
  and_intros
  · intro n id present _
    by_cases first : n = 33
    · subst first; cases present
    · by_cases second : n = 35
      · subst second; cases present
      · exact (tapesAgree n first second).symm
  · intro n id present _
    by_cases first : n = 33
    · subst first; cases present
    · by_cases second : n = 35
      · subst second; cases present
      · exact tapesAgree n first second
  · intro n req present available
    by_cases first : n = 33
    · subst first; cases present
    · by_cases second : n = 35
      · subst second
        have exactReq : req = rearmRequest := by cases present; rfl
        subst req
        obtain ⟨m, earlier, durable⟩ := available
        exact (durable (badNoRearmReply merge m earlier)).elim
      · exact (tapesAgree n first second).symm
  · intro n req present _
    by_cases first : n = 33
    · subst first; cases present
    · by_cases second : n = 35
      · subst second; cases present
      · exact tapesAgree n first second
  · intro n receipt present _
    by_cases first : n = 33
    · subst first; cases present
    · by_cases second : n = 35
      · subst second; cases present
      · exact (tapesAgree n first second).symm
  · intro n receipt present _
    by_cases first : n = 33
    · subst first; cases present
    · by_cases second : n = 35
      · subst second; cases present
      · exact tapesAgree n first second
  · intro n dutyId id present offered
    by_cases first : n = 33
    · subst first
      have exactDuty : dutyId = .parent rearmKey ∧ id = 3 := by cases present; exact ⟨rfl, rfl⟩
      obtain ⟨rfl, rfl⟩ := exactDuty
      obtain ⟨k, _, _, _, _, ⟨d, owed⟩, _⟩ := offered
      cases owed
    · by_cases second : n = 35
      · subst second; cases present
      · exact (tapesAgree n first second).symm
  · intro n dutyId id present _
    by_cases first : n = 33
    · subst first; cases present
    · by_cases second : n = 35
      · subst second; cases present
      · exact tapesAgree n first second

#print axioms badNoRearmReply
#print axioms rearmCausalArrivals

/-- The mutant leaves a due, current episode unowed forever. -/
theorem badNoParentProgress (merge : OpaqueMerge.State) (b : Boundary)
    (due : ParentDue ((badRun merge).state 31) b rearmKey) : ¬ ParentProgress (badRun merge) b := by
  intro progress
  have omits := badOmitsRearm merge
  obtain ⟨m, later, outcome⟩ := progress 31 rearmKey due (omits 31 (Nat.le_refl _)).2
  rcases outcome with ⟨d, wrote⟩ | stale
  · rw [(omits (m + 1) (by omega)).2] at wrote
    cases wrote
  · exact stale (omits m later).1

#print axioms badNoParentProgress

/-- Row 20, rearm: the exact matched pair, under the parent's aggregate
Original certificate. -/
theorem rearmOfParentRemedy (original : CertifiedOriginal Temporal ParentRemedy) : r12_20_rearm := by
  let merge := OpaqueMerge.initial ⟨⟨0⟩, ⟨0⟩⟩ ⟨⟨0⟩, []⟩
  refine ⟨original, goodRun merge, badRun merge, rearmTape false, rearmTape true, 31, rearmKey, 2,
    goodBoots merge, badBoots merge, goodTemporal merge, badTemporal merge, goodCausalInputs merge,
    badCausalInputs merge, rearmMatched, rearmCausalArrivals merge, rfl, (runsMatch merge).1, (runsMatch merge).2,
    rfl, rfl, rfl, Nat.le_refl 2, rearmDue merge 0 (project (goodRun merge) (rearmTape false)) rfl,
    rearmDue merge 0 (project (badRun merge) (rearmTape true)) rfl, ?_, ⟨33, by decide, ?_⟩, badOmitsRearm merge,
    badNoParentProgress merge (project (badRun merge) (rearmTape true))
      (rearmDue merge 0 (project (badRun merge) (rearmTape true)) rfl)⟩
  · intro m later
    obtain ⟨j, rfl⟩ := Nat.exists_eq_add_of_le later
    obtain ⟨state, _, owner, event, signal, _⟩ := badRunAfter merge j
    obtain ⟨state', _, _, _, _, _⟩ := badRunAfter merge (j + 1)
    have nextIndex : 31 + j + 1 = 31 + (j + 1) := by omega
    by_cases even : j % 2 = 0
    · right
      refine ⟨signal, owner, ?_, ?_⟩
      · exact (congrArg timedEvent (event.trans (ite_eq_left even))).trans rfl
      · have half : (j + 1) / 2 = j / 2 := by omega
        rw [nextIndex, state', state, half]
    · left
      rw [signal]
      show RuleRunner.Step Original ((badRun merge).state (31 + j)) ((badRun merge).owner (31 + j))
        ((badRun merge).event (31 + j)) ((badRun merge).state (31 + j + 1))
      have half : (j + 1) / 2 = j / 2 + 1 := by omega
      rw [nextIndex, state', state, owner, event, ite_eq_right even, half]
      exact R12b.settledClockStep (rules := Original) (applied merge) (2 + j / 2) rfl rfl rfl rfl
        (noRunningWorker merge)
  · rw [goodOwesRearm merge]
    intro absent
    cases absent

#print axioms rearmOfParentRemedy

end Engine.V7.Proofs.R12_20.Rearm

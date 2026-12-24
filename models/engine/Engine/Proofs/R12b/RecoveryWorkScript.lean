import Engine.Proofs.R12b.RecoveryHistory
import Engine.Proofs.FairContinuation.Script

namespace Engine.V7.Proofs.R12b.RecoveredDecision

open Engine.V6 Contracts TimedFleet FairContinuation

private def root : EscalationKey := ⟨0, 0⟩
private def grant : RuleRunner.RequestRef := .grant 3

private def workInputs : Nat → Option Input
  | 0 => some (.dispatch (.base (.engine (.engine (.create 0)))))
  | 1 => some (.eligibility RuleRunner.grantLaunchVerdict)
  | 6 => some (.ready 3)
  | 8 => some (.agent (.base (.engine (.engine (.authorAsk 2 3)))))
  | 10 => some (.agent (.base (.engine (.engine (.declarePersonWait 0 2 3)))))
  | 11 => some (.personAnswer 2 0)
  | 12 => some (.agent (.base (.engine (.engine (.workDecided 4)))))
  | 16 => some (.agent (.base (.engine (.engine (.authorAsk 7 3)))))
  | 18 => some (.agent (.base (.engine (.engine (.declarePersonWait 0 7 3)))))
  | 20 => some (.dutyTaken (.work 4) 3)
  | 24 => some (.ready 9)
  | 28 => some (.senderAccepted grant)
  | _ => none

private def takes (arm : WorkArm) (n : Nat) : Bool :=
  if n = 20 then decide (arm = .dropsDecision) else if n = 24 then decide (arm = .original) else true

def workRecoveryOutside (arm : WorkArm) : InputTrace := sampleScript workInputs (takes arm) {}

@[local simp] private theorem inputAt (arm : WorkArm) (n : Nat) : (workRecoveryOutside arm).at n =
    if takes arm n then workInputs n else none := by simp [workRecoveryOutside]

private def owner (arm : WorkArm) : Nat → Part
  | 0 | 1 | 3 | 9 | 11 | 15 | 17 | 27 => .dispatch
  | 8 | 10 | 12 | 16 | 18 => .agent
  | 20 => if arm = .dropsDecision then .daemon else .dispatch
  | 23 | 24 | 25 | 26 => if arm = .dropsDecision then .dispatch else .daemon
  | n => if n ≥ 30 ∧ workRecoveryPulse arm (n - 30) then .dispatch else .daemon

private def event (arm : WorkArm) : Nat → RuleRunner.Event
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
  | 14 => .fleet (.base (.engine (.engine .reboot)))
  | 15 => .fleet (.base (.work (.answer 5)))
  | 16 => .fleet (.base (.engine (.engine (.authorAsk 7 3))))
  | 17 => .fleet (.base (.engine (.engine (.commitAsk 7))))
  | 18 => .fleet (.base (.engine (.engine (.declarePersonWait 0 7 3))))
  | 19 => .fleet (.base (.engine (.engine (.acceptPersonWait 0))))
  | 20 => if arm = .dropsDecision then .dutyInput (.work 4) 3 else .request (.publish 5)
  | 21 => if arm = .dropsDecision then .fleet .tick else .request (.receive 5)
  | 22 => match arm with
    | .original => .fleet (.worker root 9)
    | .dropsDecision => .fleet (.base (.engine (.engine (.nudgeArchitect 4))))
    | .splitsIntent => .fleet .tick
  | 23 => match arm with
    | .original => .fleet (.send 9)
    | .dropsDecision => .fleet (.base (.work (.answer 5)))
    | .splitsIntent => .fleet .tick
  | 24 => match arm with
    | .original => .ingress (.ready 9)
    | .dropsDecision => .fleet (.base (.work (.answer 5)))
    | .splitsIntent => .fleet .tick
  | 25 => match arm with
    | .original => .acceptReady 9
    | .dropsDecision => .fleet (.base (.work (.answer 5)))
    | .splitsIntent => .fleet .tick
  | 26 => match arm with
    | .original => .fleet (AttemptEnd.label 9)
    | .dropsDecision => .fleet (.base (.work (.answer 5)))
    | .splitsIntent => .fleet .tick
  | 27 => .sender (.offer grant)
  | 28 => .sender (.arrive grant)
  | 29 => .sender (.receive grant)
  | n => if workRecoveryPulse arm (n - 30) then .fleet (.base (.work (.answer 5))) else .fleet .tick

private def signal : Nat → Option RuleRunner.SenderAction
  | 27 => some (.offer grant)
  | 28 => some (.arrive grant)
  | 29 => some (.receive grant)
  | _ => none

local macro "work_cases " n:Lean.Parser.Tactic.elimTarget : tactic =>
  `(tactic| rcases $n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _
    | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | later)

set_option maxHeartbeats 1600000 in
private theorem labels (merge : OpaqueMerge.State) (arm : WorkArm) (n : Nat) :
    (workRecoveryRun merge arm).owner n = owner arm n ∧ (workRecoveryRun merge arm).event n = event arm n ∧
      (workRecoveryRun merge arm).senderEvent n = signal n := by
  by_cases before : n < 30
  · obtain ⟨part, move, sender⟩ := (workRecoveryBefore merge arm).2 n before
    rw [part, move, sender]
    cases arm <;> work_cases n <;> first | exact ⟨rfl, rfl, rfl⟩ | omega
  · obtain ⟨k, rfl⟩ := Nat.exists_eq_add_of_le (show 30 ≤ n by omega)
    obtain ⟨part, move, sender⟩ := workRecoveryTailLabels merge arm k
    rw [part, move, sender, Nat.add_comm 30 k]
    change (if workRecoveryPulse arm k then Part.dispatch else .daemon) =
        (if k + 30 ≥ 30 ∧ workRecoveryPulse arm (k + 30 - 30) then .dispatch else .daemon) ∧
      (if workRecoveryPulse arm k then RuleRunner.Event.fleet (.base (.work (.answer 5))) else .fleet .tick) =
        (if workRecoveryPulse arm (k + 30 - 30) then .fleet (.base (.work (.answer 5))) else .fleet .tick) ∧
      (none : Option RuleRunner.SenderAction) = none
    simp [Nat.add_sub_cancel, show k + 30 ≥ 30 by omega]

private theorem tailNative {p : Prop} [Decidable p] :
    nativeInputAt (if p then .fleet (.base (.work (.answer 5))) else .fleet .tick) = none := by
  split <;> rfl

private theorem tailTimed {p : Prop} [Decidable p] :
    timedEvent (if p then .fleet (.base (.work (.answer 5))) else .fleet .tick) =
      some (if p then .base (.work (.answer 5)) else .tick) := by
  split <;> rfl

private theorem mandatoryTaken (arm : WorkArm) (n : Nat) (entry : Input)
    (present : workInputs n = some entry) (mandatory : ¬ ResponseInput entry) : takes arm n = true := by
  by_cases duty : n = 20
  · subst n; cases present; exact (mandatory trivial).elim
  · by_cases ready : n = 24
    · subst n; cases present; exact (mandatory trivial).elim
    · simp [takes, duty, ready]

private theorem workTapeMatches (arm : WorkArm) (cut : Nat) (before : cut < 20) :
    MatchedArrivals (workRecoveryOutside .original) (workRecoveryOutside arm) cut true := by
  apply sampleScriptMatches
  · intro n early
    simp [takes, show n ≠ 20 by omega, show n ≠ 24 by omega]
  · intro n entry present mandatory
    rw [mandatoryTaken .original n entry present mandatory, mandatoryTaken arm n entry present mandatory]

attribute [local simp] workInputs takes owner event signal grant nativeInputAt Input.isNativeIntake
attribute [local simp] timedEvent RuleRunner.Event.capturedFleet NativeDuties.Event.timedEvent DispatchCommand
attribute [local simp] RuleRunner.EligibilityVerdict.event AttemptEnd.label RetryTrace.enqueueEvent

private theorem asReady {p : Prop} [Decidable p] (id : SessionId) :
    (if p then RuleRunner.Event.fleet (.base (.work (.answer 5))) else .fleet .tick) ≠ .ingress (.ready id) := by
  split <;> intro h <;> cases h

private theorem asStop {p : Prop} [Decidable p] (receipt : StopReceipt) :
    (if p then RuleRunner.Event.fleet (.base (.work (.answer 5))) else .fleet .tick) ≠ .ingress (.stopFeed receipt) := by
  split <;> intro h <;> cases h

private theorem asConnected {p : Prop} [Decidable p] (id : SessionId) :
    timedEvent (if p then .fleet (.base (.work (.answer 5))) else .fleet .tick) ≠ some (.connected id) := by
  rw [tailTimed]
  split <;> intro h <;> cases h

private theorem workStartThree (merge : OpaqueMerge.State) (arm : WorkArm) :
    StartSent (workRecoveryRun merge arm) 5 3 root := by
  have cut := ((workRecoveryBefore merge arm).1 6 (by decide)).1
  refine ⟨?_, ?_, ?_⟩
  · change timedEvent ((workRecoveryRun merge arm).event 5) = _; rw [(labels merge arm 5).2.1]; rfl
  · change (timed ((workRecoveryRun merge arm).state 6)).sent 3 = _; rw [cut]; cases arm <;> rfl
  · change (world ((workRecoveryRun merge arm).state 6)).daemon.runtimeOutbox 3 = _; rw [cut]; cases arm <;> rfl

private theorem workStartNine (merge : OpaqueMerge.State) :
    StartSent (workRecoveryRun merge .original) 23 9 root := by
  have cut := ((workRecoveryBefore merge .original).1 24 (by decide)).1
  refine ⟨?_, ?_, ?_⟩
  · change timedEvent ((workRecoveryRun merge .original).event 23) = _; rw [(labels merge .original 23).2.1]; rfl
  · change (timed ((workRecoveryRun merge .original).state 24)).sent 9 = _; rw [cut]; rfl
  · change (world ((workRecoveryRun merge .original).state 24)).daemon.runtimeOutbox 9 = _; rw [cut]; rfl

set_option maxHeartbeats 2600000 in
theorem workRecoveryFitsInputs (merge : OpaqueMerge.State) (arm : WorkArm) :
    CausalInputs (workRecoveryRun merge arm) (workRecoveryOutside arm) := by
  let r := workRecoveryRun merge arm
  have atOwner (n : Nat) := (labels merge arm n).1
  have atEvent (n : Nat) := (labels merge arm n).2.1
  have atSender (n : Nat) := (labels merge arm n).2.2
  have before := workRecoveryBefore merge arm
  have native : NativeInputsFit r (workRecoveryOutside arm) := by
    constructor
    · intro n e; rw [atEvent]; cases arm <;> work_cases n <;> simp only [event, tailNative] <;> simp
    · intro n e native arrived; rw [atEvent]
      cases arm <;> work_cases n <;> simp at arrived ⊢
      all_goals first | (cases arrived; rfl) | (cases arrived; cases native)
  refine ⟨⟨native, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_,
    sampleScriptDelivers (mandatoryTaken arm), sampleScriptListed, sampleScriptOrdered, ?_⟩, ?_, ?_, ?_⟩
  · intro n id; rw [atEvent]; cases arm <;> work_cases n <;> simp [asReady]
  · intro n stop; rw [atEvent]; cases arm <;> work_cases n <;> simp [asStop]
  · intro n id seen
    simp only [Seen, atEvent] at seen
    cases arm <;> work_cases n <;> simp only [event] at seen
    all_goals first | exact (asConnected id seen).elim |
      (simp at seen <;> subst id <;> first | exact ⟨6, by decide, rfl⟩ | exact ⟨24, by decide, rfl⟩)
  · intro n ask seen
    simp only [Seen, atEvent] at seen
    cases arm <;> work_cases n <;> simp only [event, tailTimed] at seen <;> simp at seen
    all_goals first
      | (subst ask; rw [(before.1 11 (by decide)).1]; exact ⟨_, rfl, rfl⟩)
      | (split at seen <;> cases seen) | cases seen
  · intro n episode; simp only [Seen, atEvent]; cases arm <;> work_cases n <;>
      simp only [event, tailTimed] <;> simp <;> try (split <;> simp)
  · intro n episode; rw [atEvent]; cases arm <;> work_cases n <;> simp <;> try (split <;> simp)
  · intro n id; rw [atEvent]; cases arm <;> work_cases n <;> simp <;> try (split <;> simp)
  · intro n; rw [atEvent]; cases arm <;> work_cases n <;> simp <;> try (split <;> simp)
  · intro n e; rw [atSender, atOwner, atEvent]; cases arm <;> work_cases n <;>
      simp [workRecoveryPulse] <;> split <;> simp
  · intro n req; rw [atSender]; work_cases n <;> simp
  · intro n req; rw [atSender]; work_cases n <;> simp
  · intro n req; rw [atSender]; work_cases n <;> simp
  · intro n e; rw [atOwner, atEvent]; cases arm <;> work_cases n <;>
      simp [workRecoveryPulse] <;> split <;> simp
  · intro n e isDispatch selected command
    by_cases early : n < 30
    · rw [atOwner] at isDispatch
      simp only [Seen, atEvent] at selected
      cases arm <;> work_cases n <;> first | omega |
        (simp at isDispatch selected <;> subst e <;> first | rfl | cases command)
    · obtain ⟨k, rfl⟩ := Nat.exists_eq_add_of_le (show 30 ≤ n by omega)
      unfold Seen at selected
      rw [(workRecoveryTailLabels merge arm k).2.1, tailTimed] at selected
      split at selected <;> cases selected <;> cases command
  · rw [(before.1 0 (by decide)).1]; cases arm <;> rfl
  · intro n id seen
    rw [atEvent] at seen
    have arriving : (n = 6 ∧ id = 3) ∨ (n = 24 ∧ id = 9 ∧ arm = .original) := by
      cases arm <;> work_cases n <;> simp at seen
      all_goals first | exact Or.inl ⟨rfl, seen.symm⟩ | exact Or.inr ⟨rfl, seen.symm, rfl⟩ |
        (split at seen <;> cases seen)
    rcases arriving with ⟨rfl, rfl⟩ | ⟨rfl, rfl, rfl⟩
    · exact ⟨5, by decide, root, workStartThree merge arm⟩
    · exact ⟨23, by decide, root, workStartNine merge⟩
  · intro n stop seen
    rw [atEvent] at seen
    cases arm <;> work_cases n <;> simp at seen <;> split at seen <;> cases seen
  · intro n req seen
    have arriving : n = 28 ∧ req = grant := by
      cases arm <;> work_cases n <;> simp at seen
      all_goals exact ⟨rfl, seen.symm⟩
    obtain ⟨rfl, rfl⟩ := arriving
    refine ⟨28, Nat.le_refl _, ?_⟩
    rw [(before.1 28 (by decide)).1]; cases arm <;> intro absent <;> cases absent

#print axioms workRecoveryFitsInputs

private theorem mutantDoesNotSendNine (merge : OpaqueMerge.State) (arm : WorkArm) (fault : arm ≠ .original)
    (m : Nat) (before : m < 24) :
    ¬ ∃ key, StartSent (workRecoveryRun merge arm) m 9 key := by
  rintro ⟨key, sent⟩
  have selected := sent.1
  change timedEvent ((workRecoveryRun merge arm).event m) = some (.send 9) at selected
  rw [(labels merge arm m).2.1] at selected
  cases arm
  · exact fault rfl
  · work_cases m <;> first | omega | cases selected
  · work_cases m <;> first | omega | cases selected

private theorem originalDoesNotOfferClosedDuty (merge : OpaqueMerge.State) :
    ¬ DutyIntakeOffered (workRecoveryRun merge .original) 20 (.work 4) 3 := by
  rintro ⟨key, _, _, opened⟩
  have state := ((workRecoveryBefore merge .original).1 20 (by decide)).1
  rw [state] at opened
  obtain ⟨_, _, _, missing⟩ := opened
  cases missing

private theorem workCausalArrivals (merge : OpaqueMerge.State) (arm : WorkArm) (fault : arm ≠ .original) :
    CausalArrivals (workRecoveryRun merge .original) (workRecoveryRun merge arm)
      (workRecoveryOutside .original) (workRecoveryOutside arm) := by
  have same (n : Nat) (noDuty : n ≠ 20) (noReady : n ≠ 24) :
      (workRecoveryOutside .original).at n = (workRecoveryOutside arm).at n := by simp [noDuty, noReady]
  and_intros
  · intro n id received sent
    by_cases atDuty : n = 20
    · subst n; cases received
    by_cases atReady : n = 24
    · subst n
      have isNine : id = 9 := by cases received; rfl
      subst id
      obtain ⟨m, before, sent⟩ := sent
      exact (mutantDoesNotSendNine merge arm fault m before sent).elim
    exact (same n atDuty atReady).symm
  · intro n id received _
    by_cases atDuty : n = 20
    · subst n; cases arm <;> cases received
    by_cases atReady : n = 24
    · subst n; cases arm <;> first | exact (fault rfl).elim | cases received
    exact same n atDuty atReady
  · intro n req received _
    by_cases atDuty : n = 20
    · subst n; cases received
    by_cases atReady : n = 24
    · subst n; cases received
    exact (same n atDuty atReady).symm
  · intro n req received _
    by_cases atDuty : n = 20
    · subst n; cases arm <;> cases received
    by_cases atReady : n = 24
    · subst n; cases arm <;> cases received
    exact same n atDuty atReady
  · intro n stop received _
    by_cases atDuty : n = 20
    · subst n; cases received
    by_cases atReady : n = 24
    · subst n; cases received
    exact (same n atDuty atReady).symm
  · intro n stop received _
    by_cases atDuty : n = 20
    · subst n; cases arm <;> cases received
    by_cases atReady : n = 24
    · subst n; cases arm <;> cases received
    exact same n atDuty atReady
  · intro n duty id received _
    by_cases atDuty : n = 20
    · subst n; cases received
    by_cases atReady : n = 24
    · subst n; cases received
    exact (same n atDuty atReady).symm
  · intro n duty id received offered
    by_cases atDuty : n = 20
    · subst n
      cases arm
      · exact (fault rfl).elim
      · have h : some (Input.dutyTaken (.work 4) 3) = some (.dutyTaken duty id) := received
        cases h
        exact (originalDoesNotOfferClosedDuty merge offered).elim
      · cases received
    by_cases atReady : n = 24
    · subst n; cases arm <;> cases received
    exact same n atDuty atReady

#print axioms workCausalArrivals

#print axioms workRecoveryOutside
#print axioms workTapeMatches

private theorem workBoots (merge : OpaqueMerge.State) (arm : WorkArm) : Boots (workRecoveryRun merge arm) := by
  cases arm <;>
    exact ⟨⟨1, 1, _, rfl⟩, ⟨.a2, rfl⟩, (by intro _ h; cases h), (by intro _ h; cases h; rfl), rfl, rfl⟩

set_option maxHeartbeats 3300000 in
private theorem workSharedCut (merge : OpaqueMerge.State) (arm : WorkArm) :
    let a := workRecoveryRun merge .original
    let b := workRecoveryRun merge arm
    (∀ n ≤ 15, a.state n = b.state n ∧ a.sender n = b.sender n) ∧
    ∀ n < 15, a.owner n = b.owner n ∧ a.event n = b.event n ∧ a.senderEvent n = b.senderEvent n := by
  refine ⟨?_, ?_⟩
  · intro n before
    obtain ⟨a, am⟩ := (workRecoveryBefore merge .original).1 n (by omega)
    obtain ⟨b, bm⟩ := (workRecoveryBefore merge arm).1 n (by omega)
    cases arm <;> work_cases n <;> first | exact ⟨a.trans b.symm, am.trans bm.symm⟩ | omega
  · intro n before
    obtain ⟨p, e, s⟩ := labels merge .original n
    obtain ⟨q, f, t⟩ := labels merge arm n
    cases arm <;> work_cases n <;> first | exact ⟨p.trans q.symm, e.trans f.symm, s.trans t.symm⟩ | omega

private theorem mutantNoEpochExit (merge : OpaqueMerge.State) (arm : WorkArm) (faulty : arm ≠ .original) (m : Nat)
    (later : 14 ≤ m) : ¬ IssueReplaced (workRecoveryRun merge arm) m root := by
  intro replaced
  obtain ⟨row, found, exit⟩ := replaced
  have original := workMutantStillCurrent merge arm faulty m later
  have same := Option.some.inj (original.symm.trans found)
  subst row
  rcases exit with closed | ⟨stop, stopped, _⟩ | changed
  · cases closed
  · cases stopped
  · exact changed rfl

private theorem splitNoWorkRow (merge : OpaqueMerge.State) (n : Nat) :
    (world ((workRecoveryRun merge .splitsIntent).state n)).dispatch.work 0 probe.decision.request = none := by
  by_cases before : n < 30
  · rw [((workRecoveryBefore merge .splitsIntent).1 n (by omega)).1]
    work_cases n <;> first | omega | rfl
  · obtain ⟨k, rfl⟩ := Nat.exists_eq_add_of_le (show 30 ≤ n by omega)
    rw [workRecoveryAfterState]
    rfl

private theorem splitNoWorkIntent (merge : OpaqueMerge.State) (n : Nat) :
    ¬ (project (workRecoveryRun merge .splitsIntent) (workRecoveryOutside .splitsIntent)).actionIntent
      n 0 (.worker probe.decision.request) := by
  rintro ⟨_, written⟩
  exact written (splitNoWorkRow merge (n + 1))

private theorem splitHasProvenance (merge : OpaqueMerge.State) :
    (project (workRecoveryRun merge .splitsIntent) (workRecoveryOutside .splitsIntent)).actionOf
      0 4 (.worker probe.decision.request) :=
  ⟨16, probe.decision, rfl, rfl, rfl⟩

private theorem splitFaultOnly : SingleFault WorkArm.splitsIntent.rules := by
  unfold SingleFault
  refine Or.inl ⟨by decide, ?_⟩
  intro q member
  simp [WorkArm.rules] at member
  exact member

theorem splitIntentOfMatchedTemporal (original : CertifiedOriginal Temporal DurableLife) (merge : OpaqueMerge.State)
    (goodFair : Temporal (workRecoveryRun merge .original)) (badFair : Temporal (workRecoveryRun merge .splitsIntent)) :
    r12_19_decisionIntent WorkArm.splitsIntent.rules := by
  let good := workRecoveryRun merge .original
  let bad := workRecoveryRun merge .splitsIntent
  let i := workRecoveryOutside .original
  let j := workRecoveryOutside .splitsIntent
  have goodInput := workRecoveryFitsInputs merge .original
  have badInput := workRecoveryFitsInputs merge .splitsIntent
  have same := workSharedCut merge .splitsIntent
  have trigger (arm : WorkArm) :
      (∃ reboot < 15, AtReboot (workRecoveryRun merge arm) reboot ∧
        ∀ m, reboot ≤ m → m ≤ 15 → probe.pending ((workRecoveryRun merge arm).state m)) ∧
      (DispatchDuty.commit probe.obligation probe.decision).effect.ready (world ((workRecoveryRun merge arm).state 15)) := by
    refine ⟨⟨14, by decide, ?_, ?_⟩, ?_⟩
    · unfold AtReboot Seen
      rw [(labels merge arm 14).2.1]
      rfl
    · intro m lo hi
      have atCut : m = 14 ∨ m = 15 := by omega
      rcases atCut with rfl | rfl <;> cases arm <;>
        exact ⟨rfl, rfl, rfl, rfl, rfl, rfl, rfl⟩
    · cases arm <;> exact ⟨probe.clock, _, _, rfl, rfl, rfl, rfl,
        ⟨rfl, rfl, rfl, rfl, Or.inl rfl, rfl, rfl, rfl, fun _ _ _ absent => by cases absent⟩, rfl, rfl⟩
  refine ⟨splitFaultOnly, original, good, bad, i, j, 15, probe, workBoots merge .original, workBoots merge .splitsIntent,
    goodInput, badInput, rfl, workTapeMatches .splitsIntent 15 (by decide), workCausalArrivals merge .splitsIntent (by decide),
    same.1, same.2, goodFair, badFair, ⟨(trigger .original).1, (trigger .original).2, ?_⟩,
    ⟨(trigger .splitsIntent).1, (trigger .splitsIntent).2, fun m _ => splitNoWorkIntent merge m⟩,
    ⟨rfl, rfl, rfl, rfl, by intro absent; cases absent⟩,
    ⟨rfl, rfl, rfl, rfl, splitHasProvenance merge, ?_⟩,
    original good i (workBoots merge .original) goodInput goodFair, ?_⟩
  · intro m before intent
    work_cases m <;> first | omega | exact intent.2 rfl
  · intro m after
    exact ⟨mutantNoEpochExit merge .splitsIntent (by decide) m (by omega), splitNoWorkIntent merge m⟩
  · intro claims
    have reaches := claims.2.2.2.2.1
    rcases reaches 16 0 4 probe.clock (.worker probe.decision.request)
      rfl rfl (by intro missing; cases missing) (splitHasProvenance merge) with prior | future
    · obtain ⟨m, _, intent⟩ := prior
      exact splitNoWorkIntent merge m intent
    · obtain ⟨m, after, intent | replaced⟩ := future
      · exact splitNoWorkIntent merge m intent
      · exact mutantNoEpochExit merge .splitsIntent (by decide) m (by omega) replaced

#print axioms splitIntentOfMatchedTemporal

private theorem droppedDecisionNone (merge : OpaqueMerge.State) (n : Nat) :
    (world ((workRecoveryRun merge .dropsDecision).state n)).dispatch.decided 4 = none := by
  by_cases before : n < 30
  · rw [((workRecoveryBefore merge .dropsDecision).1 n (by omega)).1]
    work_cases n <;> first | omega | rfl
  · obtain ⟨k, rfl⟩ := Nat.exists_eq_add_of_le (show 30 ≤ n by omega)
    rw [workRecoveryAfterState]
    exact (recoveryDecisionTailKeepsPending merge k).1.2.2.2.2.2.1

private theorem droppedNoWorkReply (merge : OpaqueMerge.State) (n req : Nat) :
    (fleet ((workRecoveryRun merge .dropsDecision).state n)).workReplies req = none := by
  by_cases before : n < 30
  · rw [((workRecoveryBefore merge .dropsDecision).1 n (by omega)).1]
    work_cases n <;> first | omega | rfl
  · obtain ⟨k, rfl⟩ := Nat.exists_eq_add_of_le (show 30 ≤ n by omega)
    rw [workRecoveryAfterState]
    rfl

private theorem droppedNoDrain (merge : OpaqueMerge.State) (n : Nat) (d : AuthoredDecision) :
    ¬ WorkDecisionDrainedBy (workRecoveryRun merge .dropsDecision) n 4 d := by
  rintro ⟨origin, k, stamp, result, _, drain, _, _⟩
  have selected := drain.2.2.2.2.2.2.1.1
  have atEvent := (labels merge .dropsDecision k).2.1
  have noDrain (action : NativeDrain.Event) : event .dropsDecision k ≠ .drain action := by
    work_cases k <;> simp <;> split <;> simp
  cases result
  · exact noDrain _ (atEvent.symm.trans selected.2)
  · rcases selected with h | h
    · exact noDrain _ (atEvent.symm.trans h.2)
    · exact noDrain _ (atEvent.symm.trans h.2.2)
  · obtain ⟨_, _, move, _⟩ := selected
    exact noDrain _ (atEvent.symm.trans move)
  · exact selected

theorem droppedDecisionOfMatchedTemporal (original : CertifiedOriginal Temporal DurableLife)
    (merge : OpaqueMerge.State) (goodFair : Temporal (workRecoveryRun merge .original))
    (badFair : Temporal (workRecoveryRun merge .dropsDecision)) :
    r12_19_obligationDecision WorkArm.dropsDecision.rules := by
  let good := workRecoveryRun merge .original
  let bad := workRecoveryRun merge .dropsDecision
  let i := workRecoveryOutside .original
  let j := workRecoveryOutside .dropsDecision
  have goodInput := workRecoveryFitsInputs merge .original
  have badInput := workRecoveryFitsInputs merge .dropsDecision
  have same := workSharedCut merge .dropsDecision
  have fault : SingleFault WorkArm.dropsDecision.rules := by
    unfold SingleFault
    refine Or.inl ⟨by decide, ?_⟩
    intro q member
    simpa [WorkArm.rules] using member
  have trigger (arm : WorkArm) : AtReboot (workRecoveryRun merge arm) 14 := by
    unfold AtReboot Seen
    rw [(labels merge arm 14).2.1]
    rfl
  refine ⟨fault, original, good, bad, i, j, 14, ⟨4, probe.clock, probe.decision⟩,
    workBoots merge .original, workBoots merge .dropsDecision, goodInput, badInput, rfl,
    workTapeMatches .dropsDecision 14 (by decide), workCausalArrivals merge .dropsDecision (by decide),
    fun m before => same.1 m (by omega), fun m before => same.2 m (by omega), goodFair, badFair,
    ⟨trigger .original, rfl, rfl, rfl, rfl⟩, ⟨trigger .dropsDecision, rfl, rfl, rfl, rfl⟩,
    ⟨16, by decide, rfl⟩, ?_, original good i (workBoots merge .original) goodInput goodFair, ?_⟩
  · intro m later
    refine ⟨mutantNoEpochExit merge .dropsDecision (by decide) m later, droppedDecisionNone merge m, ?_⟩
    intro req _ reply
    cases (droppedNoWorkReply merge m req).symm.trans reply
  · intro claim
    have reaches := claim.2.2.2.1
    obtain ⟨m, later, committed | replaced | refused | drained⟩ := reaches 14 4 root probe.clock
      rfl rfl ⟨14, Nat.le_refl _, by intro absent; cases absent⟩
    · exact committed (droppedDecisionNone merge m)
    · exact mutantNoEpochExit merge .dropsDecision (by decide) m later replaced
    · obtain ⟨_, _, req, _, reply, _⟩ := refused
      cases (droppedNoWorkReply merge m req).symm.trans reply
    · obtain ⟨d, _, drained⟩ := drained
      exact droppedNoDrain merge m d drained

#print axioms droppedDecisionOfMatchedTemporal

theorem workRecoveryControlsOfDurableLife (original : CertifiedOriginal Temporal DurableLife) :
    r12_19_obligationDecision WorkArm.dropsDecision.rules ∧
    r12_19_decisionIntent WorkArm.splitsIntent.rules := by
  let merge := OpaqueMerge.initial ⟨⟨0⟩, ⟨0⟩⟩ ⟨⟨0⟩, []⟩
  exact ⟨droppedDecisionOfMatchedTemporal original merge (workRecoveryTemporal merge .original)
      (workRecoveryTemporal merge .dropsDecision),
    splitIntentOfMatchedTemporal original merge (workRecoveryTemporal merge .original)
      (workRecoveryTemporal merge .splitsIntent)⟩

#print axioms workRecoveryControlsOfDurableLife

end Engine.V7.Proofs.R12b.RecoveredDecision

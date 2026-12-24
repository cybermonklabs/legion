import Engine.Proofs.R12b.RecoveredDecisionFork
import Engine.Proofs.R12b.RetryHistory
import Engine.Proofs.R12b.PrefixSplice
import Engine.Proofs.R12b.PulseTail
import Engine.Proofs.R12a2.CloseMail
import Engine.Proofs.R12b.AttemptEnd
import Engine.Proofs.R12b.RetryServices

namespace Engine.V7.Proofs.R12b.RecoveredDecision

open Engine.V6 Contracts TimedFleet FairContinuation RetryTrace

inductive WorkArm where
  | original | dropsDecision | splitsIntent
  deriving DecidableEq

def WorkArm.rules : WorkArm → Rules
  | .original => Original
  | .dropsDecision => { fleet := .dropsRecoveredDecision 5 }
  | .splitsIntent => { fleet := .splitsRecoveredDecision 5 }

private def key : EscalationKey := ⟨0, 0⟩
private def row : Issue := { row := ⟨.in_progress, true, ⟨2, 0⟩⟩ }
def probe : DecisionIntentProbe := ⟨5, 4, ⟨key, 0, 1⟩, ⟨0, 3, key, 0, ⟨0, 1⟩, ⟨1, 9⟩⟩⟩
private def rebootLabel : TimedFleet.Event := .base (.engine (.engine .reboot))

private theorem liftFleet (arm : WorkArm) {s t : RuleRunner.State} {p e}
    (step : RuleRunner.Step Original s p (.fleet e) t)
    (native : arm.rules.permitsNativeFleet s e t.fleet) : RuleRunner.Step arm.rules s p (.fleet e) t := by
  cases step with
  | fleet move mode gap route parent _ drain =>
    cases arm <;> exact .fleet _ (.native (Audit.originalStep move)) mode gap route parent native drain
  | admission move mode gap route parent _ drain =>
    cases arm <;> exact .admission _ move mode gap route parent native drain
  | parent move mode gap route _ drain =>
    cases arm <;> exact .parent _ move mode gap route native drain
  | dropChildFailureDuty => cases (‹RuleRunner.ChildFailureDrop _ _ _ _ _›).fault

private theorem liftEligibility (arm : WorkArm) {s t : RuleRunner.State} {v : RuleRunner.EligibilityVerdict}
    (step : RuleRunner.Step Original s .dispatch (.eligibility v) t) :
    RuleRunner.Step arm.rules s .dispatch (.eligibility v) t := by
  cases step
  cases arm <;> exact .eligibility _ _ (by assumption) (.native (Audit.originalStep (by assumption)))
    (by assumption) (by assumption) (by assumption) (by assumption)

private theorem liftReady (arm : WorkArm) {s t : RuleRunner.State} {p id}
    (step : RuleRunner.Step Original s p (.acceptReady id) t) :
    RuleRunner.Step arm.rules s p (.acceptReady id) t := by
  cases step
  expose_names
  have legal := ‹Original.authorizesReady _ _›
  have kept : arm.rules.authorizesReady s ticket := by
    cases arm <;> exact ⟨Or.inl (legal.1.resolve_right (fun fault => by cases fault.1)), legal.2⟩
  cases arm <;> exact .acceptReady _ _ _ _ (by assumption) (by assumption) (by assumption) kept
    (by assumption) (by assumption) (by assumption) (by assumption)

private theorem originalUntilQueued (merge : OpaqueMerge.State) (arm : WorkArm) (n : Nat) (early : n < 14) :
    let p := lostPrefix merge .original
    RuleRunner.Step arm.rules (p.state n) (p.owner n) (p.event n) (p.state (n + 1)) := by
  let p := lostPrefix merge .original
  have atStep := (p.valid n (by omega)).1
  rcases n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | later
  · cases arm <;> exact liftFleet _ atStep ⟨trivial, trivial⟩
  · exact liftEligibility arm atStep
  · cases arm <;> exact liftFleet _ atStep ⟨trivial, trivial⟩
  · cases arm <;> exact liftFleet _ atStep ⟨trivial, trivial⟩
  · cases arm <;> exact liftFleet _ atStep ⟨trivial, trivial, (WorkArm.rules _).permitsEpochZero _ _ rfl,
      Or.inl ⟨row, rfl, rfl, rfl, rfl, rfl⟩, fun _ _ _ absent => by cases absent⟩
  · cases arm <;> apply liftFleet _ atStep
    all_goals
      refine ⟨trivial, trivial, ?_⟩
      intro a present
      have same : (⟨key, .architect, .pending⟩ : Attempt) = a := Option.some.inj present
      subst a
      exact ⟨Or.inl ⟨row, rfl, rfl, Or.inl rfl⟩, (WorkArm.rules _).permitsEpochZero _ _ rfl⟩
  · cases arm <;> exact .ingress _ _ rfl
  · exact liftReady arm atStep
  · cases arm <;> exact liftFleet _ atStep ⟨trivial, _, rfl, ⟨row, rfl, rfl, Or.inl rfl⟩,
      ⟨_, List.mem_cons_self .., rfl, Or.inr ⟨⟨0, 2⟩, rfl⟩⟩, ⟨rfl, rfl⟩,
      Or.inl ⟨⟨row, rfl, rfl, rfl, rfl, rfl⟩, rfl⟩⟩
  · cases arm <;> exact liftFleet _ atStep ⟨trivial, trivial⟩
  · cases arm <;> exact liftFleet _ atStep ⟨trivial, _, rfl, rfl, ⟨row, rfl, rfl, Or.inl rfl⟩,
      ⟨_, List.mem_cons_self .., rfl, Or.inr ⟨⟨0, 2⟩, rfl⟩⟩, ⟨rfl, rfl⟩,
      Or.inl ⟨⟨row, rfl, rfl, rfl, rfl, rfl⟩, rfl⟩⟩
  · cases atStep
    cases arm <;> exact .duties _ trivial (by assumption) (by assumption)
  · cases arm <;> exact liftFleet _ atStep ⟨trivial, trivial⟩
  · cases arm <;> exact liftFleet _ atStep ⟨trivial, trivial⟩
  · omega

/-- The two work faults and the original have the same actual configured
history through the queued, but not yet answered, architect decision. -/
def queuedRecoveryPrefix (merge : OpaqueMerge.State) (arm : WorkArm) : Prefix arm.rules 14 :=
  let p := lostPrefix merge .original
  { state := p.state, owner := p.owner, event := p.event, sender := p.sender, senderEvent := p.senderEvent
    valid n early := by
      have native := (p.valid n (by omega)).2.2
      refine ⟨originalUntilQueued merge arm n early, rfl, ?_⟩
      change RuleRunner.NativeUrgency.permits Original (p.state n) (p.event n) at native
      cases pending : (p.state n).native.pendingInput with
      | none =>
        cases arm <;> exact Or.inr (Or.inl (by simp [RuleRunner.Rules.allowsNormal, pending]))
      | some incoming =>
        cases arm <;> cases incoming <;>
          simpa [RuleRunner.NativeUrgency.permits, RuleRunner.Rules.allowsNormal, WorkArm.rules, Original, pending] using native }

private theorem pendingDecision (merge : OpaqueMerge.State) :
    Audit.PendingRecoveryDecision (fleet (requested merge)) probe.transport probe.obligation probe.decision :=
  ⟨rfl, rfl, ⟨probe.clock, rfl, rfl⟩, rfl, rfl, rfl⟩

private def rebootFleet (merge : OpaqueMerge.State) : TimedFleet.State :=
  let s := (requested merge).fleet
  s.afterBase (.engine (.engine .reboot)) s.fleet

def queuedRecoveryCut (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := requested merge
  let t := rebootFleet merge
  { s with fleet := t, native := s.native.captureFleet s.fleet rebootLabel t }

private theorem rebootStep (merge : OpaqueMerge.State) (arm : WorkArm) :
    RuleRunner.Step arm.rules (requested merge) .daemon (.fleet rebootLabel) (queuedRecoveryCut merge) := by
  let s := requested merge
  have core : Fleet.Step s.fleet.fleet .daemon (.engine (.engine .reboot)) s.fleet.fleet :=
    .engine _ _ _ _ (.engine _ _ _ _ (.reboot _) rfl) trivial trivial
  have edge := (Audit.sharedRecoveryReboot arm.rules.fleet s.fleet s.fleet.fleet core).2.1
  have drain : arm.rules.permitsDrainFleet s rebootLabel (rebootFleet merge) := by
    cases arm <;> refine ⟨fun _ row found => ⟨row, found, rfl, rfl⟩, ?_, ?_⟩
    all_goals first
      | (rintro _ ⟨kind, _⟩ _ queued; cases kind <;> cases queued)
      | (rintro _ ⟨kind, _⟩ committed; cases kind <;> cases committed)
  cases arm <;> exact .fleet _ edge (by intro _ h; cases h) rfl trivial (Or.inl rfl) ⟨trivial, trivial⟩ drain

private def queuedReboot (merge : OpaqueMerge.State) (arm : WorkArm) : Prefix arm.rules 1 where
  state n := if n = 0 then requested merge else queuedRecoveryCut merge
  sender _ := {}
  owner _ := .daemon
  event _ := .fleet rebootLabel
  senderEvent _ := none
  valid n early := by
    have first : n = 0 := by omega
    subst n
    cases arm <;> exact ⟨rebootStep merge _, rfl, Or.inr (Or.inl trivial)⟩

def workRecoveryPrefix (merge : OpaqueMerge.State) (arm : WorkArm) : Prefix arm.rules 15 :=
  appendPrefix (queuedRecoveryPrefix merge arm) (queuedReboot merge arm) rfl rfl

theorem workRecoveryPrefixEnds (merge : OpaqueMerge.State) (arm : WorkArm) :
    (workRecoveryPrefix merge arm).state 15 = queuedRecoveryCut merge ∧
      (workRecoveryPrefix merge arm).sender 15 = {} :=
  appendPrefixEnd (queuedRecoveryPrefix merge arm) (queuedReboot merge arm) rfl rfl

#print axioms WorkArm.rules
#print axioms queuedRecoveryPrefix
#print axioms queuedRecoveryCut
#print axioms workRecoveryPrefix
#print axioms workRecoveryPrefixEnds

private def answerLabel : TimedFleet.Event := .base (.work (.answer 5))
private def decisionStamp : OpaqueModeDrain.Effect := ⟨4, .workDecision, .a2, 0⟩

private def nativeAnswerFleet (merge : OpaqueMerge.State) : TimedFleet.State :=
  { (accepted merge).fleet with recoverySnapshot := (queuedRecoveryCut merge).fleet.recoverySnapshot }

private def observedAnswerFleet (merge : OpaqueMerge.State) (arm : WorkArm) : TimedFleet.State :=
  match arm with
  | .original => nativeAnswerFleet merge
  | .dropsDecision => (queuedRecoveryCut merge).fleet
  | .splitsIntent => Audit.omitWorkIntent (queuedRecoveryCut merge).fleet (nativeAnswerFleet merge) probe.decision

def recoveredWorkAnswer (merge : OpaqueMerge.State) (arm : WorkArm) : RuleRunner.State :=
  let s := queuedRecoveryCut merge
  let t := observedAnswerFleet merge arm
  { s with fleet := t, native := s.native.captureFleet s.fleet answerLabel t }

set_option maxHeartbeats 1200000 in
private theorem typedAnswerAfterRecovery (merge : OpaqueMerge.State) :
    TimedFleet.Step (queuedRecoveryCut merge).fleet .dispatch answerLabel (nativeAnswerFleet merge) := by
  let s := queuedRecoveryCut merge
  let t := nativeAnswerFleet merge
  have authorized : (world s).workDecisionMayApply 4 probe.decision row := by
    exact ⟨rfl, rfl, rfl, rfl, Or.inl rfl, rfl, rfl, rfl, fun _ _ _ absent => by cases absent⟩
  have commit : Move (world s) .dispatch (.workCommitted 4 probe.decision) (NativeDrain.world t) := by
    exact .commitWork _ 4 probe.decision probe.clock row _ rfl rfl rfl rfl authorized rfl rfl
  exact .base s.fleet .dispatch (.work (.answer 5)) t.fleet
    (.work (fleet s) .dispatch (.answer 5) _
      (.execute (fleet s).work 5 RetryTrace.duty (NativeDrain.world t) rfl rfl commit) trivial) trivial trivial

private theorem auditAnswerAfterRecovery (merge : OpaqueMerge.State) (arm : WorkArm) :
    Audit.MoveWith arm.rules.fleet (queuedRecoveryCut merge).fleet .dispatch answerLabel
      (observedAnswerFleet merge arm) := by
  have actual := typedAnswerAfterRecovery merge
  cases arm
  · exact .native actual
  · exact .dropsRecoveredDecision _ _ 5 4 probe.decision rfl _ rfl
      (pendingDecision merge) (pendingDecision merge) rfl actual rfl rfl
  · exact .splitsRecoveredDecision _ _ 5 4 probe.decision rfl _ rfl
      (pendingDecision merge) (pendingDecision merge) rfl actual rfl rfl rfl

private theorem nativeAnswerAfterRecovery (merge : OpaqueMerge.State) (arm : WorkArm) :
    RuleRunner.Step arm.rules (queuedRecoveryCut merge) .dispatch (.fleet answerLabel)
      (recoveredWorkAnswer merge arm) := by
  let s := queuedRecoveryCut merge
  let t := observedAnswerFleet merge arm
  have drains : arm.rules.permitsDrainFleet s answerLabel t := by
    cases arm <;> refine ⟨fun _ x found => ⟨x, found, rfl, rfl⟩, ?_, ?_⟩
    all_goals rintro i ⟨kind, id⟩
    all_goals first
      | (intro effect written
         change NativeDrain.captureQueue s.native.drain s.fleet t answerLabel i (kind, id) = some effect at written
         cases kind <;> cases written)
      | (intro wrote; cases kind <;> try cases wrote
         by_cases hi : i = 0 <;> by_cases hd : id = 4
         · subst i; subst id
           refine ⟨?_, fun _ => rfl⟩
           intro effect found
           have same : decisionStamp = effect := Option.some.inj found
           subst effect
           exact ⟨row, rfl, Or.inl ⟨(by intro h; cases h), rfl, rfl, rfl, rfl⟩, rfl, rfl, trivial⟩
         all_goals
           change decide (4 = id ∧ 0 = i ∧ _ ∧ _ ∧ _) = true at wrote
           obtain ⟨equalId, equalIssue, _⟩ := of_decide_eq_true wrote
           first | exact (hd equalId.symm).elim | exact (hi equalIssue.symm).elim)
  cases arm <;> exact .fleet _ (auditAnswerAfterRecovery merge _) (by intro _ h; cases h)
    rfl trivial (Or.inl rfl) ⟨trivial, trivial⟩ drains

private def recoveryAnswerPrefix (merge : OpaqueMerge.State) (arm : WorkArm) : Prefix arm.rules 1 where
  state n := if n = 0 then queuedRecoveryCut merge else recoveredWorkAnswer merge arm
  sender _ := {}
  owner _ := .dispatch
  event _ := .fleet answerLabel
  senderEvent _ := none
  valid n early := by
    have first : n = 0 := by omega
    subst n
    cases arm <;> exact ⟨nativeAnswerAfterRecovery merge _, rfl, Or.inr (Or.inl trivial)⟩

def workRecoveryAnswerPrefix (merge : OpaqueMerge.State) (arm : WorkArm) : Prefix arm.rules 16 :=
  appendPrefix (workRecoveryPrefix merge arm) (recoveryAnswerPrefix merge arm)
    (workRecoveryPrefixEnds merge arm).1.symm (workRecoveryPrefixEnds merge arm).2.symm

theorem workRecoveryAnswerPrefixEnds (merge : OpaqueMerge.State) (arm : WorkArm) :
    (workRecoveryAnswerPrefix merge arm).state 16 = recoveredWorkAnswer merge arm ∧
      (workRecoveryAnswerPrefix merge arm).sender 16 = {} :=
  appendPrefixEnd (workRecoveryPrefix merge arm) (recoveryAnswerPrefix merge arm) _ _

/-- These are equal as full runner states, including the reboot snapshot.
Both arms see the actual pending request before and after reboot. -/
theorem workRecoverySharesDecisionCut (merge : OpaqueMerge.State) (arm : WorkArm) :
    let good := workRecoveryAnswerPrefix merge .original
    let bad := workRecoveryAnswerPrefix merge arm
    (∀ n ≤ 15, good.state n = bad.state n ∧ good.sender n = bad.sender n) ∧
    (∀ n < 15, good.owner n = bad.owner n ∧ good.event n = bad.event n ∧ good.senderEvent n = bad.senderEvent n) ∧
    (good.state 15).fleet.recoverySnapshot = some (fleet (good.state 14)) ∧
    probe.pending (good.state 14) ∧ probe.pending (good.state 15) ∧
    good.event 14 = .fleet rebootLabel :=
  by
    have before (v : WorkArm) := appendPrefixBefore (workRecoveryPrefix merge v) (recoveryAnswerPrefix merge v)
      (workRecoveryPrefixEnds merge v).1.symm (workRecoveryPrefixEnds merge v).2.symm
    refine ⟨?_, ?_, rfl, ⟨rfl, rfl, rfl, rfl, rfl, rfl, rfl⟩, ⟨rfl, rfl, rfl, rfl, rfl, rfl, rfl⟩, rfl⟩
    · intro n early
      have a := (before .original).1 n early
      have b := (before arm).1 n early
      cases arm <;> exact ⟨a.1.trans b.1.symm, a.2.trans b.2.symm⟩
    · intro n early
      have a := (before .original).2 n early
      have b := (before arm).2 n early
      cases arm <;> exact ⟨a.1.trans b.1.symm, a.2.1.trans b.2.1.symm, a.2.2.trans b.2.2.symm⟩

/-- The selected handlers differ on the exact records written by the
same Dispatch answer, not on its request ID or on the issue epoch. -/
theorem workRecoverySeparatesRecords (merge : OpaqueMerge.State) :
    let good := recoveredWorkAnswer merge .original
    let dropped := recoveredWorkAnswer merge .dropsDecision
    let split := recoveredWorkAnswer merge .splitsIntent
    (world good).dispatch.decided probe.obligation = some probe.decision.work ∧
    (world good).dispatch.work probe.decision.key.issue probe.decision.request = some probe.decision.work ∧
    (fleet good).workReplies probe.transport = some .committed ∧
    (world dropped).dispatch.decided probe.obligation = none ∧
    (fleet dropped).workReplies probe.transport = none ∧
    (world split).dispatch.decided probe.obligation = some probe.decision.work ∧
    (fleet split).workReplies probe.transport = some .committed ∧
    (world split).dispatch.work probe.decision.key.issue probe.decision.request = none ∧
    (world split).agents.decisions probe.obligation = some probe.decision ∧
    good.fleet.recoverySnapshot = dropped.fleet.recoverySnapshot ∧
    good.fleet.recoverySnapshot = split.fleet.recoverySnapshot := by
  exact ⟨rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl⟩

#print axioms workRecoverySeparatesRecords

#print axioms workRecoverySharesDecisionCut

#print axioms recoveredWorkAnswer
#print axioms workRecoveryAnswerPrefix
#print axioms workRecoveryAnswerPrefixEnds

private def recoveryAsk : PersonAsk := ⟨key, 0, .issueProgress⟩
private def recoveryAskStamp : OpaqueModeDrain.Effect := ⟨7, .personAsk, .a2, 0⟩
private def authorRecoveryAsk : TimedFleet.Event := .base (.engine (.engine (.authorAsk 7 3)))
private def commitRecoveryAsk : TimedFleet.Event := .base (.engine (.engine (.commitAsk 7)))
private def declareRecoveryWait : TimedFleet.Event := .base (.engine (.engine (.declarePersonWait 0 7 3)))
private def registerRecoveryWait : TimedFleet.Event := .base (.engine (.engine (.acceptPersonWait 0)))

private def writeRecoveryWorld (s : RuleRunner.State) (event : TimedFleet.Event) (w : World) : RuleRunner.State :=
  let f := { s.fleet with fleet := { (fleet s) with engine := { (fleet s).engine with world := w } } }
  { s with fleet := f, native := s.native.captureFleet s.fleet event f }

private def recoveryAskAuthored (merge : OpaqueMerge.State) (arm : WorkArm) :=
  let s := recoveredWorkAnswer merge arm
  writeRecoveryWorld s authorRecoveryAsk { (world s) with agents := { (world s).agents with
    personAskIntents := put (world s).agents.personAskIntents 7 (some recoveryAsk) } }

private def recoveryAskCommitted (merge : OpaqueMerge.State) (arm : WorkArm) :=
  let s := recoveryAskAuthored merge arm
  writeRecoveryWorld s commitRecoveryAsk { (world s) with dispatch := { (world s).dispatch with
    personAsks := put (world s).dispatch.personAsks 7 (some recoveryAsk) } }

private def recoveryWaitDeclared (merge : OpaqueMerge.State) (arm : WorkArm) :=
  let s := recoveryAskCommitted merge arm
  writeRecoveryWorld s declareRecoveryWait { (world s) with agents := { (world s).agents with
    personWaitIntents := put (world s).agents.personWaitIntents 0 (some 7) } }

def recoveryWaiting (merge : OpaqueMerge.State) (arm : WorkArm) :=
  let s := recoveryWaitDeclared merge arm
  writeRecoveryWorld s registerRecoveryWait { (world s) with daemon := { (world s).daemon with
    personWaits := put (world s).daemon.personWaits 0 (some 7) } }

set_option maxHeartbeats 1200000 in
private theorem recoveryAuthorsAsk (merge : OpaqueMerge.State) (arm : WorkArm) :
    RuleRunner.Step arm.rules (recoveredWorkAnswer merge arm) .agent (.fleet authorRecoveryAsk)
      (recoveryAskAuthored merge arm) := by
  let s := recoveredWorkAnswer merge arm
  let t := (recoveryAskAuthored merge arm).fleet
  have actual : TimedFleet.Step s.fleet .agent authorRecoveryAsk t := by
    cases arm <;> exact .base _ _ _ _ (.engine _ _ _ _ (.engine _ _ _ _
      (.authorAsk _ 7 0 3 recoveryAsk row rfl rfl rfl rfl ⟨rfl, rfl⟩ (List.mem_cons_self ..)) rfl)
      trivial trivial) trivial trivial
  have drain : arm.rules.permitsDrainFleet s authorRecoveryAsk t := by
    cases arm <;> refine ⟨fun _ item found => ⟨item, found, rfl, rfl⟩, ?_, ?_⟩
    all_goals rintro i ⟨kind, id⟩
    all_goals first
      | (intro fired
         change NativeDrain.captureCommit s.fleet t authorRecoveryAsk i (kind, id) = true at fired
         cases kind <;> cases fired)
      | (intro effect queued; cases kind <;> try cases queued
         change (if decide (7 = id ∧ (world s).agents.personAskIntents id = none) &&
           (t.fleet.engine.world.agents.personAskIntents id).any (fun a => decide (a.key.issue = i))
           then _ else none) = some effect at queued
         by_cases atId : id = 7
         · subst id
           by_cases atIssue : i = 0
           · subst i
             have same : recoveryAskStamp = effect := Option.some.inj queued
             subst effect
             exact ⟨rfl, rfl, row, rfl, (by intro h; cases h), rfl, rfl, rfl, rfl⟩
           · have wrote : t.fleet.engine.world.agents.personAskIntents 7 = some recoveryAsk := rfl
             rw [wrote] at queued
             have unequal : decide (0 = i) = false := decide_eq_false (Ne.symm atIssue)
             change (if _ && decide (0 = i) then _ else none) = some effect at queued
             simp [unequal] at queued
         · simp [Ne.symm atId] at queued)
  cases arm <;> exact .fleet _ (.native actual) (by intro _ h; cases h) rfl trivial (Or.inl rfl)
    ⟨trivial, recoveryAsk, rfl, ⟨row, rfl, rfl, Or.inl rfl⟩,
      ⟨_, List.mem_cons_self .., rfl, Or.inr ⟨⟨0, 2⟩, rfl⟩⟩,
      ⟨rfl, rfl⟩, Or.inl ⟨⟨row, rfl, rfl, rfl, rfl, rfl⟩, rfl⟩⟩ drain

set_option maxHeartbeats 1200000 in
private theorem recoveryCommitsAsk (merge : OpaqueMerge.State) (arm : WorkArm) :
    RuleRunner.Step arm.rules (recoveryAskAuthored merge arm) .dispatch (.fleet commitRecoveryAsk)
      (recoveryAskCommitted merge arm) := by
  let s := recoveryAskAuthored merge arm
  let t := (recoveryAskCommitted merge arm).fleet
  have actual : TimedFleet.Step s.fleet .dispatch commitRecoveryAsk t := by
    cases arm <;> exact .base _ _ _ _ (.engine _ _ _ _ (.engine _ _ _ _
      (.commitAsk _ 7 recoveryAsk row rfl rfl rfl rfl) rfl) trivial trivial) trivial trivial
  have drain : arm.rules.permitsDrainFleet s commitRecoveryAsk t := by
    cases arm <;> refine ⟨fun _ item found => ⟨item, found, rfl, rfl⟩, ?_, ?_⟩
    all_goals rintro i ⟨kind, id⟩
    all_goals first
      | (intro effect queued
         change NativeDrain.captureQueue s.native.drain s.fleet t commitRecoveryAsk i (kind, id) = some effect at queued
         cases kind <;> cases queued)
      | (intro wrote; cases kind <;> try cases wrote
         change (decide (7 = id ∧ (world s).dispatch.personAsks id = none) &&
           (t.fleet.engine.world.dispatch.personAsks id).any (fun a => decide (a.key.issue = i))) = true at wrote
         by_cases atId : id = 7
         · subst id
           have atIssue : i = 0 := by
             change decide (0 = i) = true at wrote
             exact (of_decide_eq_true wrote).symm
           subst i
           refine ⟨?_, fun _ => rfl⟩
           intro effect found
           have same : recoveryAskStamp = effect := Option.some.inj found
           subst effect
           exact ⟨row, rfl, Or.inl ⟨(by intro h; cases h), rfl, rfl, rfl, rfl⟩, rfl, rfl, trivial⟩
         · simp [Ne.symm atId] at wrote)
  cases arm <;> exact .fleet _ (.native actual) (by intro _ h; cases h) rfl trivial (Or.inl rfl) ⟨trivial, trivial⟩ drain

private theorem recoveryDeclaresWait (merge : OpaqueMerge.State) (arm : WorkArm) :
    RuleRunner.Step arm.rules (recoveryAskCommitted merge arm) .agent (.fleet declareRecoveryWait)
      (recoveryWaitDeclared merge arm) := by
  let s := recoveryAskCommitted merge arm
  let t := (recoveryWaitDeclared merge arm).fleet
  have actual : TimedFleet.Step s.fleet .agent declareRecoveryWait t := by
    cases arm <;> exact .base _ _ _ _ (.engine _ _ _ _ (.engine _ _ _ _
      (.declarePersonWait _ 7 0 3 recoveryAsk row rfl rfl rfl rfl ⟨rfl, rfl⟩ (List.mem_cons_self ..)) rfl)
      trivial trivial) trivial trivial
  have drain : arm.rules.permitsDrainFleet s declareRecoveryWait t := by
    cases arm <;> refine ⟨fun _ item found => ⟨item, found, rfl, rfl⟩, ?_, ?_⟩
    all_goals first
      | (rintro _ ⟨kind, _⟩ _ queued; cases kind <;> cases queued)
      | (rintro _ ⟨kind, _⟩ committed; cases kind <;> cases committed)
  cases arm <;> exact .fleet _ (.native actual) (by intro _ h; cases h) rfl trivial (Or.inl rfl)
    ⟨trivial, recoveryAsk, rfl, rfl, ⟨row, rfl, rfl, Or.inl rfl⟩,
      ⟨_, List.mem_cons_self .., rfl, Or.inr ⟨⟨0, 2⟩, rfl⟩⟩,
      ⟨rfl, rfl⟩, Or.inl ⟨⟨row, rfl, rfl, rfl, rfl, rfl⟩, rfl⟩⟩ drain

private theorem recoveryRegistersWait (merge : OpaqueMerge.State) (arm : WorkArm) :
    RuleRunner.Step arm.rules (recoveryWaitDeclared merge arm) .daemon (.fleet registerRecoveryWait)
      (recoveryWaiting merge arm) := by
  let s := recoveryWaitDeclared merge arm
  let t := (recoveryWaiting merge arm).fleet
  have actual : TimedFleet.Step s.fleet .daemon registerRecoveryWait t := by
    cases arm <;> exact .base _ _ _ _ (.engine _ _ _ _ (.engine _ _ _ _
      (.acceptPersonWait _ 0 7 rfl rfl) rfl) trivial trivial) trivial trivial
  have drain : arm.rules.permitsDrainFleet s registerRecoveryWait t := by
    cases arm <;> refine ⟨fun _ item found => ⟨item, found, rfl, rfl⟩, ?_, ?_⟩
    all_goals first
      | (rintro _ ⟨kind, _⟩ _ queued; cases kind <;> cases queued)
      | (rintro _ ⟨kind, _⟩ committed; cases kind <;> cases committed)
  cases arm <;> exact .fleet _ (.native actual) (by intro _ h; cases h) rfl trivial (Or.inl rfl)
    ⟨trivial, 7, recoveryAsk, rfl, rfl, rfl, rfl, ⟨row, rfl, rfl, Or.inl rfl⟩,
      ⟨_, List.mem_cons_self .., rfl, Or.inr ⟨⟨0, 2⟩, rfl⟩⟩⟩ drain

private def recoveryWaitSuffix (merge : OpaqueMerge.State) (arm : WorkArm) : Prefix arm.rules 4 where
  state
    | 0 => recoveredWorkAnswer merge arm
    | 1 => recoveryAskAuthored merge arm
    | 2 => recoveryAskCommitted merge arm
    | 3 => recoveryWaitDeclared merge arm
    | _ => recoveryWaiting merge arm
  owner
    | 0 | 2 => .agent
    | 1 => .dispatch
    | _ => .daemon
  event
    | 0 => .fleet authorRecoveryAsk
    | 1 => .fleet commitRecoveryAsk
    | 2 => .fleet declareRecoveryWait
    | _ => .fleet registerRecoveryWait
  sender _ := {}
  senderEvent _ := none
  valid n before := by
    rcases n with _ | _ | _ | _ | later
    · cases arm <;> exact ⟨recoveryAuthorsAsk merge _, rfl, Or.inr (Or.inl trivial)⟩
    · cases arm <;> exact ⟨recoveryCommitsAsk merge _, rfl, Or.inr (Or.inl trivial)⟩
    · cases arm <;> exact ⟨recoveryDeclaresWait merge _, rfl, Or.inr (Or.inl trivial)⟩
    · cases arm <;> exact ⟨recoveryRegistersWait merge _, rfl, Or.inr (Or.inl trivial)⟩
    · omega

def workRecoveryWaitingPrefix (merge : OpaqueMerge.State) (arm : WorkArm) : Prefix arm.rules 20 :=
  appendPrefix (workRecoveryAnswerPrefix merge arm) (recoveryWaitSuffix merge arm)
    (workRecoveryAnswerPrefixEnds merge arm).1.symm (workRecoveryAnswerPrefixEnds merge arm).2.symm

theorem workRecoveryWaitConfigured (merge : OpaqueMerge.State) (arm : WorkArm) :
    (workRecoveryWaitingPrefix merge arm).state 20 = recoveryWaiting merge arm ∧
      (world (recoveryWaiting merge arm)).openPersonWait key := by
  refine ⟨(appendPrefixEnd (workRecoveryAnswerPrefix merge arm) (recoveryWaitSuffix merge arm) _ _).1, ?_⟩
  cases arm <;> exact ⟨7, recoveryAsk, rfl, rfl, rfl, rfl⟩

#print axioms recoveryWaiting
#print axioms workRecoveryWaitingPrefix
#print axioms workRecoveryWaitConfigured

private def decisionDuty : NativeDuties.Duty := .work 4

private def droppedReads (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := recoveryWaiting merge .dropsDecision
  let read := { s.native.duties with reads := put s.native.duties.reads (decisionDuty, 3) (some key) }
  { s with
    fleet := NativeDuties.deliver s.fleet decisionDuty 3
    native := s.native.captureDutyInput read s.native.finalization decisionDuty 3 s.fleet.now }

set_option maxHeartbeats 2500000 in
theorem waitingDropTakesWorkDuty (merge : OpaqueMerge.State) :
    RuleRunner.Step WorkArm.dropsDecision.rules (recoveryWaiting merge .dropsDecision) .daemon
      (.dutyInput decisionDuty 3) (droppedReads merge) := by
  let s := recoveryWaiting merge .dropsDecision
  let read := { s.native.duties with reads := put s.native.duties.reads (decisionDuty, 3) (some key) }
  have delivery : NativeDuties.Step s.native.duties s.fleet s.native.finalization .daemon
      (.delivery decisionDuty 3) read (NativeDuties.deliver s.fleet decisionDuty 3) s.native.finalization :=
    .delivery _ _ _ _ _ key ⟨probe.clock, rfl, rfl, rfl⟩
      ⟨row, rfl, rfl, Or.inl rfl⟩ ⟨rfl, rfl⟩ ⟨rfl, trivial⟩
  have reader : s.nativeDutyReader key decisionDuty 3 :=
    Or.inl ⟨⟨row, rfl, rfl, rfl, rfl, rfl⟩, Or.inl rfl⟩
  exact RuleRunner.Step.dutyInput (rules := WorkArm.dropsDecision.rules) s
    (.deliver delivery) (by intro _ h; cases h) (s.intakeOfReader _ _ _ reader)

private theorem droppedReadsNoWorker (merge : OpaqueMerge.State) (id : Nat) (k : EscalationKey) :
    (world (droppedReads merge)).daemon.attempts id ≠ some ⟨k, .worker, .running⟩ := by
  intro running
  by_cases exactId : id = 3
  · subst id; cases running
  · change put (put (fun _ : Nat => (none : Option Attempt)) 3 (some ⟨key, .architect, .pending⟩))
      3 (some ⟨key, .architect, .running⟩) id = some _ at running
    simp [put, exactId] at running

private def waitingNudgeLabel : TimedFleet.Event := .base (.engine (.engine (.nudgeArchitect 4)))

def waitingDropNudged (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := atClock (droppedReads merge) 1
  writeRecoveryWorld s waitingNudgeLabel { (world s) with daemon := { (world s).daemon with
    nudged := put (world s).daemon.nudged 4 (some 1) } }

theorem waitingDropTakesNudge (merge : OpaqueMerge.State) :
    RuleRunner.Step WorkArm.dropsDecision.rules (droppedReads merge) .daemon (.fleet .tick)
      (atClock (droppedReads merge) 1) ∧
    RuleRunner.Step WorkArm.dropsDecision.rules (atClock (droppedReads merge) 1) .daemon (.fleet waitingNudgeLabel)
      (waitingDropNudged merge) := by
  let s := atClock (droppedReads merge) 1
  let t := (waitingDropNudged merge).fleet
  have actual : TimedFleet.Step s.fleet .daemon waitingNudgeLabel t :=
    .base _ _ _ _ (.engine _ _ _ _ (.engine _ _ _ _
      (.nudgeArchitect _ 4 1 probe.clock 3 rfl rfl (by decide) rfl rfl) rfl) trivial trivial) trivial trivial
  have drain : WorkArm.dropsDecision.rules.permitsDrainFleet s waitingNudgeLabel t := by
    refine ⟨fun _ item found => ⟨item, found, rfl, rfl⟩, ?_, ?_⟩
    · rintro _ ⟨kind, _⟩ _ queued; cases kind <;> cases queued
    · rintro _ ⟨kind, _⟩ committed; cases kind <;> cases committed
  exact ⟨settledClockStep (droppedReads merge) 0 rfl rfl rfl rfl (droppedReadsNoWorker merge),
    .fleet _ (.native actual) (by intro _ h; cases h) rfl trivial (Or.inl rfl)
      ⟨trivial, ⟨probe.clock, 3, rfl, rfl, ⟨row, rfl, rfl, Or.inl rfl⟩,
        ⟨rfl, rfl⟩, ⟨⟨row, rfl, rfl, rfl, rfl, rfl⟩, rfl⟩⟩,
        rfl, (by rintro ⟨_, _, _, found, _⟩; cases found), trivial⟩ drain⟩

#print axioms waitingDropTakesWorkDuty
#print axioms waitingDropNudged
#print axioms waitingDropTakesNudge

private def droppedAt (merge : OpaqueMerge.State) (n : Nat) : RuleRunner.State :=
  atClock (waitingDropNudged merge) n

private theorem droppedWaitBlocksIdle (merge : OpaqueMerge.State) (n : Nat) (k : EscalationKey) :
    ¬ NativeChoice.idleScope (droppedAt merge n).fleet k := by
  intro idle
  obtain ⟨res, member, belongs, _⟩ := idle.2.1
  change res ∈ [⟨3, key, ⟨1, 0⟩, .needsGrant⟩] at member
  have only := List.mem_singleton.mp member
  subst res
  have same : k = key := belongs.symm
  subst k
  exact idle.2.2.1 7 recoveryAsk rfl rfl rfl

private theorem droppedChoiceFrame (merge : OpaqueMerge.State) (n : Nat) :
    let s := droppedAt merge n
    s.native.choice.capture s.fleet s.fleet = s.native.choice := by
  let s := droppedAt merge n
  let choice := s.native.choice
  have noCandidate (k stamp) (candidate : choice.candidate k stamp) : False := by
    rcases candidate with ⟨_, scope⟩ | ⟨ready, _⟩
    · exact droppedWaitBlocksIdle merge n k scope
    · exact droppedWaitBlocksIdle merge n k ready.1
  have candidates : (choice.capture s.fleet s.fleet).candidate = choice.candidate := by
    funext k stamp
    apply propext
    constructor
    · rintro (⟨_, scope⟩ | ⟨ready, _⟩)
      · exact (droppedWaitBlocksIdle merge n k scope).elim
      · exact (droppedWaitBlocksIdle merge n k ready.1).elim
    · exact fun candidate => (noCandidate k stamp candidate).elim
  have superseded : (choice.capture s.fleet s.fleet).superseded = choice.superseded := by
    funext k stamp
    apply propext
    constructor
    · rintro (prior | ⟨candidate, _⟩)
      · exact prior
      · exact (noCandidate k stamp candidate).elim
    · exact Or.inl
  change { choice with
    candidate := (choice.capture s.fleet s.fleet).candidate
    superseded := (choice.capture s.fleet s.fleet).superseded } = choice
  rw [candidates, superseded]

set_option maxHeartbeats 2000000 in
theorem recoveryDecisionStuttersWhileWaiting (merge : OpaqueMerge.State) (n : Nat) :
    RuleRunner.Step WorkArm.dropsDecision.rules (droppedAt merge n) .dispatch (.fleet answerLabel) (droppedAt merge n) := by
  let s := droppedAt merge n
  have pending : Audit.PendingRecoveryDecision s.fleet.fleet 5 4 probe.decision :=
    ⟨rfl, rfl, ⟨probe.clock, rfl, rfl⟩, rfl, rfl, rfl⟩
  have ready : (DispatchDuty.commit 4 probe.decision).effect.ready (world s) := by
    exact ⟨probe.clock, row, _, rfl, rfl, rfl, rfl,
      ⟨rfl, rfl, rfl, rfl, Or.inl rfl, rfl, rfl, rfl, fun _ _ _ impossible => by cases impossible⟩, rfl, rfl⟩
  obtain ⟨_, _, _, dropped, _⟩ :=
    pairedDecisionFaultEdges s.fleet probe pending ready _ rfl (pendingDecision merge) rfl
  have queue (i) (address : NativeDrain.Addr) :
      NativeDrain.captureQueue s.native.drain s.fleet s.fleet answerLabel i address = none := by
    obtain ⟨kind, id⟩ := address
    cases kind <;> rfl
  have commit (i) (address : NativeDrain.Addr) :
      NativeDrain.captureCommit s.fleet s.fleet answerLabel i address = false := by
    obtain ⟨kind, id⟩ := address
    cases kind <;> try rfl
    change decide (4 = id ∧ 0 = i ∧ (world s).agents.decisions id = some probe.decision ∧
      (none : Option V3.WorkRequest) = none ∧ (none : Option V3.WorkRequest) = some probe.decision.work) = false
    simp
  have drain : WorkArm.dropsDecision.rules.permitsDrainFleet s answerLabel s.fleet := by
    refine ⟨fun _ item found => ⟨item, found, rfl, rfl⟩, ?_, ?_⟩
    · intro i addr _ found; rw [queue] at found; cases found
    · intro i addr found; rw [commit] at found; cases found
  have drainFrame := NativeDrain.afterFleetUnchanged (fun i addr => ⟨queue i addr, commit i addr⟩)
  have meter : NativeTiming.meters s.fleet s.native.spent s.fleet.now = s.native.spent := by
    funext id
    unfold NativeTiming.meters
    split <;> simp
  have configured : s.native.limits = some {} := rfl
  have noRelease : s.native.pendingRelease = none := rfl
  have frame : s.native.captureFleet s.fleet answerLabel s.fleet = s.native := by
    have choice : s.native.choice.capture s.fleet s.fleet = s.native.choice := droppedChoiceFrame merge n
    have observes : NativeChoice.observesFleet answerLabel = true := rfl
    have duties : s.native.duties.captureFleet s.fleet s.fleet answerLabel = s.native.duties := rfl
    simp only [RuleRunner.NativeState.captureFleet, RuleRunner.NativeState.afterFleet, configured, Option.isSome,
      ite_true, meter, drainFrame, noRelease, observes, Bool.and_true, duties, choice, Option.bind]
    generalize s.native = previous at configured noRelease ⊢
    cases previous
    cases configured
    cases noRelease
    rfl
  have edge := RuleRunner.Step.fleet (rules := WorkArm.dropsDecision.rules) s dropped
    (by intro _ h; cases h) rfl trivial (Or.inl rfl) ⟨trivial, trivial⟩ drain
  change RuleRunner.Step WorkArm.dropsDecision.rules s .dispatch (.fleet answerLabel)
    { s with native := s.native.captureFleet s.fleet answerLabel s.fleet } at edge
  rw [frame] at edge
  exact edge

#print axioms recoveryDecisionStuttersWhileWaiting

private def recoveryGrant : RuleRunner.RequestRef := .grant 3
private def recoveryGrantReply : RuleRunner.ReplyPayload := .grant (.committed ⟨0, 2⟩)
private def recoveryMail :=
  Contracts.Proofs.R12a2.CloseMail.received {} recoveryGrant recoveryGrantReply

private theorem nudgedNoWorker (merge : OpaqueMerge.State) (id : Nat) (k : EscalationKey) :
    (world (waitingDropNudged merge)).daemon.attempts id ≠ some ⟨k, .worker, .running⟩ :=
  droppedReadsNoWorker merge id k

def recoveryDecisionTail (merge : OpaqueMerge.State) : Runner WorkArm.dropsDecision.rules :=
  pulseTailWithOwner (waitingDropNudged merge) recoveryMail 1 .dispatch (.fleet answerLabel)
    (fun n => ⟨recoveryDecisionStuttersWhileWaiting merge (1 + n), rfl, Or.inr (Or.inl trivial)⟩)
    (fun n => ⟨settledClockStep (waitingDropNudged merge) (1 + n) rfl rfl rfl rfl (nudgedNoWorker merge),
      rfl, Or.inr (Or.inl trivial)⟩)

theorem recoveryDecisionTailKeepsPending (merge : OpaqueMerge.State) (n : Nat) :
    let s := (recoveryDecisionTail merge).state n
    probe.pending s ∧ (world s).openPersonWait key ∧
      s.native.duties.reads (decisionDuty, 3) = some key ∧
      (world s).daemon.nudged 4 = some 1 :=
  ⟨⟨rfl, rfl, rfl, rfl, rfl, rfl, rfl⟩, ⟨7, recoveryAsk, rfl, rfl, rfl, rfl⟩, rfl, rfl⟩

#print axioms recoveryDecisionTail
#print axioms recoveryDecisionTailKeepsPending

open Contracts.Proofs.R12a2

private def droppedDischargesHandlers (merge : OpaqueMerge.State) :
    Prefix WorkArm.dropsDecision.rules 10 where
  state
    | 0 => recoveryWaiting merge .dropsDecision
    | 1 => droppedReads merge
    | 2 => atClock (droppedReads merge) 1
    | _ => waitingDropNudged merge
  sender
    | 0 | 1 | 2 | 3 | 4 | 5 | 6 | 7 => {}
    | 8 => CloseMail.offered {} recoveryGrant
    | 9 => CloseMail.arrived {} recoveryGrant
    | _ => recoveryMail
  owner
    | 3 | 4 | 5 | 6 | 7 => .dispatch
    | _ => .daemon
  event
    | 0 => .dutyInput decisionDuty 3
    | 1 => .fleet .tick
    | 2 => .fleet waitingNudgeLabel
    | 3 | 4 | 5 | 6 => .fleet answerLabel
    | 7 => .sender (.offer recoveryGrant)
    | 8 => .sender (.arrive recoveryGrant)
    | _ => .sender (.receive recoveryGrant)
  senderEvent
    | 7 => some (.offer recoveryGrant)
    | 8 => some (.arrive recoveryGrant)
    | 9 => some (.receive recoveryGrant)
    | _ => none
  valid n before := by
    obtain ⟨offer, arrive, receive⟩ := CloseMail.exchange (rules := WorkArm.dropsDecision.rules)
      (s := waitingDropNudged merge) (reply := recoveryGrantReply) (fun _ h => by cases h)
      (by intro h; cases h) rfl (CloseMail.vacantEmpty recoveryGrant) rfl
    have recurs := recoveryDecisionStuttersWhileWaiting merge 1
    rcases n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | later
    · exact CloseMail.normalLocalStep (waitingDropTakesWorkDuty merge) trivial
    · exact CloseMail.normalLocalStep (waitingDropTakesNudge merge).1 trivial
    · exact CloseMail.normalLocalStep (waitingDropTakesNudge merge).2 trivial
    · exact CloseMail.normalLocalStep recurs trivial
    · exact CloseMail.normalLocalStep recurs trivial
    · exact CloseMail.normalLocalStep recurs trivial
    · exact CloseMail.normalLocalStep recurs trivial
    · exact offer
    · exact arrive
    · exact receive
    · omega

private theorem recoveryWaitingAtCut (merge : OpaqueMerge.State) (arm : WorkArm) :
    (workRecoveryWaitingPrefix merge arm).sender 20 = {} :=
  (appendPrefixEnd (workRecoveryAnswerPrefix merge arm) (recoveryWaitSuffix merge arm) _ _).2

def recoveryDecisionPrefix (merge : OpaqueMerge.State) : Prefix WorkArm.dropsDecision.rules 30 :=
  appendPrefix (workRecoveryWaitingPrefix merge .dropsDecision) (droppedDischargesHandlers merge)
    (workRecoveryWaitConfigured merge .dropsDecision).1.symm (recoveryWaitingAtCut merge .dropsDecision).symm

theorem recoveryDecisionPrefixEnds (merge : OpaqueMerge.State) :
    (recoveryDecisionPrefix merge).state 30 = (recoveryDecisionTail merge).state 0 ∧
      (recoveryDecisionPrefix merge).sender 30 = recoveryMail :=
  appendPrefixEnd (workRecoveryWaitingPrefix merge .dropsDecision) (droppedDischargesHandlers merge) _ _

def recoveryDecisionBadRun (merge : OpaqueMerge.State) : Runner WorkArm.dropsDecision.rules :=
  (recoveryDecisionPrefix merge).join (recoveryDecisionTail merge) rfl
    (recoveryDecisionPrefixEnds merge).1.symm (recoveryDecisionPrefixEnds merge).2.symm

#print axioms recoveryDecisionPrefix
#print axioms recoveryDecisionPrefixEnds
#print axioms recoveryDecisionBadRun
private def repliedArm (faulty : Bool) : WorkArm := if faulty then .splitsIntent else .original

private def recoveryReplyOnWire (merge : OpaqueMerge.State) (faulty : Bool) : RuleRunner.State :=
  { recoveryWaiting merge (repliedArm faulty) with request := some { id := 5, wire := some .committed } }

def recoveryReplyRead (merge : OpaqueMerge.State) (faulty : Bool) : RuleRunner.State :=
  { recoveryWaiting merge (repliedArm faulty) with request := some { id := 5, receipt := some .committed } }

private def recoveryReadWorkSuffix (merge : OpaqueMerge.State) (faulty : Bool) :
    Prefix (repliedArm faulty).rules 2 where
  state
    | 0 => recoveryWaiting merge (repliedArm faulty)
    | 1 => recoveryReplyOnWire merge faulty
    | _ => recoveryReplyRead merge faulty
  sender _ := {}
  owner
    | 0 => .dispatch
    | _ => .daemon
  event
    | 0 => .request (.publish 5)
    | _ => .request (.receive 5)
  senderEvent _ := none
  valid n before := by
    rcases n with _ | _ | later
    · cases faulty <;> exact CloseMail.normalLocalStep
        (.request _ rfl (.publish _ RetryTrace.duty .committed rfl rfl rfl rfl rfl)) trivial
    · cases faulty <;> exact CloseMail.normalLocalStep
        (.request _ rfl (.receive _ .committed rfl rfl)) trivial
    · omega

def recoveryReadWorkPrefix (merge : OpaqueMerge.State) (faulty : Bool) : Prefix (repliedArm faulty).rules 22 :=
  appendPrefix (workRecoveryWaitingPrefix merge (repliedArm faulty)) (recoveryReadWorkSuffix merge faulty)
    (workRecoveryWaitConfigured merge (repliedArm faulty)).1.symm (recoveryWaitingAtCut merge (repliedArm faulty)).symm

theorem recoveryReadWorkPrefixEnds (merge : OpaqueMerge.State) (faulty : Bool) :
    (recoveryReadWorkPrefix merge faulty).state 22 = recoveryReplyRead merge faulty ∧
      (recoveryReadWorkPrefix merge faulty).sender 22 = {} :=
  appendPrefixEnd (workRecoveryWaitingPrefix merge (repliedArm faulty)) (recoveryReadWorkSuffix merge faulty) _ _

theorem splitKeepsReplyButHasNoWorkerIntent (merge : OpaqueMerge.State) :
    (recoveryReplyRead merge true).request = some { id := 5, receipt := some .committed } ∧
    (world (recoveryReplyRead merge true)).dispatch.decided 4 = some probe.decision.work ∧
    (world (recoveryReplyRead merge true)).dispatch.work 0 probe.decision.request = none ∧
    (world (recoveryReplyRead merge true)).daemon.attempts 9 = none :=
  ⟨rfl, rfl, rfl, rfl⟩

#print axioms recoveryReplyRead
#print axioms recoveryReadWorkPrefix
#print axioms recoveryReadWorkPrefixEnds
#print axioms splitKeepsReplyButHasNoWorkerIntent


private def acceptedWorker := (⟨key, .worker, .pending⟩ : Attempt)
private def runningAttempt := (⟨key, .worker, .running⟩ : Attempt)
private def recoveredTicket : StartClock := ⟨key, .worker, 1⟩
private def workerLabel : TimedFleet.Event := .worker key 9

private def recoveryWorkerStaged (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := recoveryReplyRead merge false
  let w := world s
  let next := { w with daemon := { w.daemon with
    attempts := put w.daemon.attempts 9 (some acceptedWorker)
    workerTickets := put w.daemon.workerTickets 9
      (some ⟨key, probe.decision.request, probe.decision.work, 9, row.modeEpoch⟩) } }
  let f := { s.fleet with
    fleet := { (fleet s) with engine := { (fleet s).engine with world := next } }
    starts := put s.fleet.starts 9 (some recoveredTicket) }
  { s with fleet := f, native := s.native.captureFleet s.fleet workerLabel f }

set_option maxHeartbeats 1500000 in
private theorem stagesRecoveryWorker (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (recoveryReplyRead merge false) .daemon (.fleet workerLabel)
      (recoveryWorkerStaged merge) := by
  let s := recoveryReplyRead merge false
  let t := (recoveryWorkerStaged merge).fleet
  have actual : TimedFleet.Step s.fleet .daemon workerLabel t :=
    .worker _ key 9 _ (.engine _ _ _ _ (.workerIntent _ key 9 row probe.decision.request probe.decision.work
      rfl rfl (Or.inl rfl) (List.mem_cons_self ..) rfl rfl rfl rfl) trivial
      ⟨⟨0, rfl⟩, ⟨_, List.mem_cons_self .., rfl, Or.inr ⟨⟨0, 2⟩, rfl⟩⟩⟩) rfl rfl
  have authorized : RuleRunner.currentWorkerAuthorization s.native.drain s.fleet key 9 :=
    ⟨probe.decision.request, probe.decision.work, rfl, rfl, rfl, row, 4, probe.decision,
      rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl⟩
  have drain : Original.permitsDrainFleet s workerLabel t := by
    refine ⟨fun _ item found => ⟨item, found, rfl, rfl⟩, ?_, ?_⟩
    · rintro i ⟨kind, id⟩ effect queued
      cases kind <;> try cases queued
      change (if decide (9 = id ∧ 0 = i ∧ s.fleet.starts id = none) &&
        (t.starts id).any (fun ticket => decide (ticket.key = key)) then _ else none) = some effect at queued
      by_cases exactId : id = 9
      · subst id
        by_cases exactIssue : i = 0
        · subst i
          have identical : (⟨9, .start, .a2, 0⟩ : OpaqueModeDrain.Effect) = effect := Option.some.inj queued
          subst effect
          exact ⟨rfl, rfl, row, rfl, (by intro h; cases h), rfl, rfl, rfl, rfl⟩
        · simp [Ne.symm exactIssue] at queued
      · simp [Ne.symm exactId] at queued
    · rintro _ ⟨kind, _⟩ wrote; cases kind <;> cases wrote
  exact .fleet _ (.native actual) (by intro _ h; cases h) rfl trivial (Or.inl rfl)
    ⟨trivial, trivial, Original.permitsEpochZero _ _ rfl, Or.inl ⟨row, rfl, rfl, rfl, rfl, rfl⟩, Or.inl authorized⟩ drain

private def recoveryWorkerSent (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := recoveryWorkerStaged merge
  let w := world s
  let next := { w with daemon := { w.daemon with runtimeOutbox := put w.daemon.runtimeOutbox 9 (some key) } }
  let f := { s.fleet with
    fleet := { (fleet s) with engine := { (fleet s).engine with world := next } }
    sent := put s.fleet.sent 9 (some ()) }
  { s with fleet := f, native := s.native.captureFleet s.fleet (.send 9) f }

set_option maxHeartbeats 1500000 in
private theorem sendsRecoveryWorker (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (recoveryWorkerStaged merge) .daemon (.fleet (.send 9)) (recoveryWorkerSent merge) := by
  let s := recoveryWorkerStaged merge
  let t := (recoveryWorkerSent merge).fleet
  have actual : TimedFleet.Step s.fleet .daemon (.send 9) t :=
    .send _ _ recoveredTicket _ ⟨rfl, rfl, rfl⟩
      (.engine _ _ _ _ (.engine _ _ _ _ (.sendStart _ 9 acceptedWorker row rfl rfl rfl rfl) rfl)
        trivial ⟨0, rfl⟩)
  have drain : Original.permitsDrainFleet s (.send 9) t := by
    refine ⟨fun _ item found => ⟨item, found, rfl, rfl⟩, ?_, ?_⟩
    · rintro i ⟨kind, id⟩ effect queued
      cases kind <;> try cases queued
      by_cases exactId : id = 9
      · subst id
        by_cases exactIssue : i = 0
        · subst i
          have identical : (⟨9, .executionGrant, .a2, 0⟩ : OpaqueModeDrain.Effect) = effect := Option.some.inj queued
          subst effect
          exact ⟨rfl, rfl, row, rfl, (by intro h; cases h), rfl, rfl, rfl, rfl⟩
        · have pending : (NativeDrain.world s.fleet).daemon.attempts 9 = some acceptedWorker := rfl
          simp only [NativeDrain.captureQueue, pending] at queued
          cases old : (s.native.drain.rows i).effects (.start, 9) <;>
            simp [old, key, acceptedWorker, Ne.symm exactIssue] at queued
      · simp [NativeDrain.captureQueue, exactId] at queued
    · rintro i ⟨kind, id⟩ wrote
      cases kind <;> try cases wrote
      by_cases exactId : id = 9
      · subst id
        have exactIssue : i = 0 := by
          change decide (0 = i ∧ some key = some key) = true at wrote
          simpa [eq_comm] using wrote
        subst i
        refine ⟨?_, fun _ => rfl⟩
        intro effect found
        have identical : (⟨9, .start, .a2, 0⟩ : OpaqueModeDrain.Effect) = effect := Option.some.inj found
        subst effect
        exact ⟨row, rfl, Or.inl ⟨(by intro h; cases h), rfl, rfl, rfl, rfl⟩, rfl, rfl, rfl⟩
      · simp [NativeDrain.captureCommit, Ne.symm exactId] at wrote
  refine .fleet _ (.native actual) (by intro _ h; cases h) rfl (Or.inl rfl) (Or.inl rfl)
    ⟨trivial, trivial, ?_⟩ drain
  intro a found
  have same : acceptedWorker = a := Option.some.inj found
  subst a
  exact ⟨Or.inl ⟨row, rfl, rfl, Or.inl rfl⟩, Original.permitsEpochZero _ _ rfl⟩

private def recoveryWorkerBuffered (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := recoveryWorkerSent merge
  { s with native := s.native.ingest s.fleet.now (.ready 9) }

private def recoveryWorkerWorld (merge : OpaqueMerge.State) : World :=
  let w := world (recoveryWorkerBuffered merge)
  { w with daemon := { w.daemon with
    attempts := put w.daemon.attempts 9 (some runningAttempt)
    workerOutbox := w.daemon.emitWorkerTurn 9 .worker } }

private def recoveryWorkerRunning (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := recoveryWorkerBuffered merge
  let f := NativeTiming.acceptReady s.fleet 9 recoveredTicket (recoveryWorkerWorld merge)
  { s with fleet := f, native := { s.native.captureFleet s.fleet (.connected 9) f with pendingInput := none } }

set_option maxHeartbeats 1500000 in
private theorem receivesRecoveryWorker (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (recoveryWorkerBuffered merge) .daemon (.acceptReady 9) (recoveryWorkerRunning merge) := by
  let s := recoveryWorkerBuffered merge
  let f := (recoveryWorkerRunning merge).fleet
  have actual : Move (world s) .daemon (.receiveRunning 9) (recoveryWorkerWorld merge) :=
    .receiveRunning _ _ acceptedWorker row rfl rfl rfl rfl rfl
  have drain : Original.permitsDrainFleet s (.connected 9) f := by
    refine ⟨fun _ item found => ⟨item, found, rfl, rfl⟩, ?_, ?_⟩
    · rintro _ ⟨kind, _⟩ _ queued; cases kind <;> cases queued
    · rintro i ⟨kind, id⟩ wrote
      cases kind <;> try cases wrote
      by_cases exactId : id = 9
      · subst id
        have exactIssue : i = 0 := by
          change decide (0 = i ∧ some runningAttempt = some runningAttempt) = true at wrote
          simpa [eq_comm] using wrote
        subst i
        refine ⟨?_, fun _ => rfl⟩
        intro effect found
        have identical : (⟨9, .executionGrant, .a2, 0⟩ : OpaqueModeDrain.Effect) = effect := Option.some.inj found
        subst effect
        exact ⟨row, rfl, Or.inl ⟨(by intro h; cases h), rfl, rfl, rfl, rfl⟩, rfl, rfl, rfl⟩
      · simp [NativeDrain.captureCommit, Ne.symm exactId] at wrote
  exact .acceptReady _ _ _ _ rfl ⟨rfl, rfl, rfl⟩ rfl
    ⟨Or.inl ⟨row, rfl, rfl, Or.inl rfl⟩, Or.inr (Original.permitsEpochZero _ _ rfl)⟩
    (by change 0 < 1; decide) actual (by intro _ h; cases h) drain

def recoveryWorkerEnded (merge : OpaqueMerge.State) : RuleRunner.State :=
  AttemptEnd.state (recoveryWorkerRunning merge) 9 runningAttempt

private def recoveryWorkerSuffix (merge : OpaqueMerge.State) : Prefix Original 5 where
  state
    | 0 => recoveryReplyRead merge false
    | 1 => recoveryWorkerStaged merge
    | 2 => recoveryWorkerSent merge
    | 3 => recoveryWorkerBuffered merge
    | 4 => recoveryWorkerRunning merge
    | _ => recoveryWorkerEnded merge
  owner _ := .daemon
  event
    | 0 => .fleet workerLabel
    | 1 => .fleet (.send 9)
    | 2 => .ingress (.ready 9)
    | 3 => .acceptReady 9
    | _ => .fleet (AttemptEnd.label 9)
  sender _ := {}
  senderEvent _ := none
  valid n before := by
    rcases n with _ | _ | _ | _ | _ | later
    · exact CloseMail.normalLocalStep (stagesRecoveryWorker merge) trivial
    · exact CloseMail.normalLocalStep (sendsRecoveryWorker merge) trivial
    · exact CloseMail.normalLocalStep (.ingress _ _ rfl) trivial
    · exact ⟨receivesRecoveryWorker merge, rfl, Or.inr (Or.inr ⟨.ready 9, rfl, Or.inl rfl⟩)⟩
    · exact CloseMail.normalLocalStep (AttemptEnd.step rfl rfl rfl rfl rfl (Or.inl rfl)) trivial
    · omega

def recoveryWorkOriginalPrefix (merge : OpaqueMerge.State) : Prefix Original 27 :=
  appendPrefix (recoveryReadWorkPrefix merge false) (recoveryWorkerSuffix merge)
    (recoveryReadWorkPrefixEnds merge false).1.symm (recoveryReadWorkPrefixEnds merge false).2.symm

#print axioms recoveryWorkerEnded
#print axioms recoveryWorkOriginalPrefix

private theorem recoveryOriginalWorkerEnd (merge : OpaqueMerge.State) :
    (recoveryWorkOriginalPrefix merge).state 27 = recoveryWorkerEnded merge ∧
      (recoveryWorkOriginalPrefix merge).sender 27 = {} :=
  appendPrefixEnd (recoveryReadWorkPrefix merge false) (recoveryWorkerSuffix merge) _ _

private def committedEnd (merge : OpaqueMerge.State) (faulty : Bool) : RuleRunner.State :=
  if faulty then atClock (recoveryReplyRead merge true) 5 else recoveryWorkerEnded merge

private theorem committedEndNoWorker (merge : OpaqueMerge.State) (faulty : Bool) (id : Nat) (k : EscalationKey) :
    (world (committedEnd merge faulty)).daemon.attempts id ≠ some ⟨k, .worker, .running⟩ := by
  intro found
  by_cases architect : id = 3
  · subst id; cases faulty <;> cases found
  by_cases worker : id = 9
  · subst id; cases faulty <;> cases found
  cases faulty
  · change put (put (put (put (put (fun _ : Nat => (none : Option Attempt))
        3 (some ⟨key, .architect, .pending⟩)) 3 (some ⟨key, .architect, .running⟩))
        9 (some acceptedWorker)) 9 (some runningAttempt)) 9 (some { runningAttempt with phase := .ended })
        id = some _ at found
    simp [put, worker, architect] at found
  · change put (put (fun _ : Nat => (none : Option Attempt)) 3 (some ⟨key, .architect, .pending⟩))
        3 (some ⟨key, .architect, .running⟩) id = some _ at found
    simp [put, architect] at found

private def committedTakesGrant (merge : OpaqueMerge.State) (faulty : Bool) :
    Prefix (repliedArm faulty).rules 3 where
  state _ := committedEnd merge faulty
  sender
    | 0 => {}
    | 1 => CloseMail.offered {} recoveryGrant
    | 2 => CloseMail.arrived {} recoveryGrant
    | _ => recoveryMail
  owner
    | 0 => .dispatch
    | _ => .daemon
  event
    | 0 => .sender (.offer recoveryGrant)
    | 1 => .sender (.arrive recoveryGrant)
    | _ => .sender (.receive recoveryGrant)
  senderEvent
    | 0 => some (.offer recoveryGrant)
    | 1 => some (.arrive recoveryGrant)
    | _ => some (.receive recoveryGrant)
  valid n before := by
    have recorded : RuleRunner.RequestRecorded (committedEnd merge faulty) recoveryGrant := by
      cases faulty <;> intro impossible <;> cases impossible
    have actual : RuleRunner.DurableReply (committedEnd merge faulty) recoveryGrant = some recoveryGrantReply := by
      cases faulty <;> rfl
    have unbuffered : (committedEnd merge faulty).native.pendingInput = none := by cases faulty <;> rfl
    obtain ⟨offer, arrives, receive⟩ := CloseMail.exchange (rules := (repliedArm faulty).rules)
      (fun _ h => by cases h) recorded actual (CloseMail.vacantEmpty recoveryGrant) unbuffered
    rcases n with _ | _ | _ | later
    · exact offer
    · exact arrives
    · exact receive
    · omega

private def splitTicks (merge : OpaqueMerge.State) : Prefix WorkArm.splitsIntent.rules 5 where
  state := atClock (recoveryReplyRead merge true)
  sender _ := {}
  owner _ := .daemon
  event _ := .fleet .tick
  senderEvent _ := none
  valid n _ := CloseMail.normalLocalStep
    (settledClockStep (recoveryReplyRead merge true) n rfl rfl rfl rfl (committedEndNoWorker merge true)) trivial

private def splitBeforeGrant (merge : OpaqueMerge.State) : Prefix WorkArm.splitsIntent.rules 27 :=
  appendPrefix (recoveryReadWorkPrefix merge true) (splitTicks merge)
    (recoveryReadWorkPrefixEnds merge true).1.symm (recoveryReadWorkPrefixEnds merge true).2.symm

private theorem splitBeforeGrantEnds (merge : OpaqueMerge.State) :
    (splitBeforeGrant merge).state 27 = committedEnd merge true ∧ (splitBeforeGrant merge).sender 27 = {} :=
  appendPrefixEnd (recoveryReadWorkPrefix merge true) (splitTicks merge) _ _

def recoverySplitPrefix (merge : OpaqueMerge.State) : Prefix WorkArm.splitsIntent.rules 30 :=
  appendPrefix (splitBeforeGrant merge) (committedTakesGrant merge true)
    (splitBeforeGrantEnds merge).1.symm (splitBeforeGrantEnds merge).2.symm

def recoveryGoodPrefix (merge : OpaqueMerge.State) : Prefix Original 30 :=
  appendPrefix (recoveryWorkOriginalPrefix merge) (committedTakesGrant merge false)
    (recoveryOriginalWorkerEnd merge).1.symm (recoveryOriginalWorkerEnd merge).2.symm

private def committedClockTail (merge : OpaqueMerge.State) (faulty : Bool) : Runner (repliedArm faulty).rules where
  state n := atClock (committedEnd merge faulty) ((committedEnd merge faulty).fleet.now + n)
  sender _ := recoveryMail
  owner _ := .daemon
  event _ := .fleet .tick
  senderEvent _ := none
  valid n := by
    simp only [Nat.not_lt_zero, ite_false]
    cases faulty <;> exact CloseMail.normalLocalStep
      (settledClockStep (committedEnd merge _) ((committedEnd merge _).fleet.now + n)
        rfl rfl rfl rfl (committedEndNoWorker merge _)) trivial

private theorem recoverySplitPrefixEnds (merge : OpaqueMerge.State) :
    (recoverySplitPrefix merge).state 30 = committedEnd merge true ∧
      (recoverySplitPrefix merge).sender 30 = recoveryMail :=
  appendPrefixEnd (splitBeforeGrant merge) (committedTakesGrant merge true) _ _

private theorem recoveryGoodPrefixEnds (merge : OpaqueMerge.State) :
    (recoveryGoodPrefix merge).state 30 = committedEnd merge false ∧
      (recoveryGoodPrefix merge).sender 30 = recoveryMail :=
  appendPrefixEnd (recoveryWorkOriginalPrefix merge) (committedTakesGrant merge false) _ _

def recoverySplitBadRun (merge : OpaqueMerge.State) : Runner WorkArm.splitsIntent.rules :=
  (recoverySplitPrefix merge).join (committedClockTail merge true) rfl
    (recoverySplitPrefixEnds merge).1.symm (recoverySplitPrefixEnds merge).2.symm

def recoveryWorkGoodRun (merge : OpaqueMerge.State) : Runner Original :=
  (recoveryGoodPrefix merge).join (committedClockTail merge false) rfl
    (recoveryGoodPrefixEnds merge).1.symm (recoveryGoodPrefixEnds merge).2.symm

#print axioms recoverySplitPrefix
#print axioms recoveryGoodPrefix
#print axioms recoverySplitBadRun
#print axioms recoveryWorkGoodRun

def workRecoveryRun (merge : OpaqueMerge.State) : (arm : WorkArm) → Runner arm.rules
  | .original => recoveryWorkGoodRun merge
  | .dropsDecision => recoveryDecisionBadRun merge
  | .splitsIntent => recoverySplitBadRun merge

def workRecoveryPrefix30 (merge : OpaqueMerge.State) : (arm : WorkArm) → Prefix arm.rules 30
  | .original => recoveryGoodPrefix merge
  | .dropsDecision => recoveryDecisionPrefix merge
  | .splitsIntent => recoverySplitPrefix merge

theorem workRecoveryBefore (merge : OpaqueMerge.State) (arm : WorkArm) :
    let r := workRecoveryRun merge arm
    let p := workRecoveryPrefix30 merge arm
    (∀ n ≤ 30, r.state n = p.state n ∧ r.sender n = p.sender n) ∧
    ∀ n < 30, r.owner n = p.owner n ∧ r.event n = p.event n ∧ r.senderEvent n = p.senderEvent n := by
  cases arm
  · exact (recoveryGoodPrefix merge).joinBefore (committedClockTail merge false) rfl
      (recoveryGoodPrefixEnds merge).1.symm (recoveryGoodPrefixEnds merge).2.symm
  · exact (recoveryDecisionPrefix merge).joinBefore (recoveryDecisionTail merge) rfl
      (recoveryDecisionPrefixEnds merge).1.symm (recoveryDecisionPrefixEnds merge).2.symm
  · exact (recoverySplitPrefix merge).joinBefore (committedClockTail merge true) rfl
      (recoverySplitPrefixEnds merge).1.symm (recoverySplitPrefixEnds merge).2.symm

def workRecoveryPulse (arm : WorkArm) (n : Nat) : Prop := arm = .dropsDecision ∧ n % 2 = 0

instance (arm : WorkArm) (n : Nat) : Decidable (workRecoveryPulse arm n) := inferInstanceAs (Decidable (_ ∧ _))

theorem workRecoveryTailLabels (merge : OpaqueMerge.State) (arm : WorkArm) (n : Nat) :
    (workRecoveryRun merge arm).owner (30 + n) = (if workRecoveryPulse arm n then .dispatch else .daemon) ∧
    (workRecoveryRun merge arm).event (30 + n) = (if workRecoveryPulse arm n then .fleet (.base (.work (.answer 5))) else .fleet .tick) ∧
    (workRecoveryRun merge arm).senderEvent (30 + n) = none := by
  cases arm
  · let p := recoveryGoodPrefix merge
    let tail := committedClockTail merge false
    have start := (recoveryGoodPrefixEnds merge).1.symm
    have mail := (recoveryGoodPrefixEnds merge).2.symm
    refine ⟨(p.joinOwnerAtTail tail rfl start mail n).trans ?_, (p.joinEventAtTail tail rfl start mail n).trans ?_,
      p.joinSenderEventAtTail tail rfl start mail n⟩ <;> simp [tail, committedClockTail, workRecoveryPulse]
  · let p := recoveryDecisionPrefix merge
    let tail := recoveryDecisionTail merge
    have start := (recoveryDecisionPrefixEnds merge).1.symm
    have mail := (recoveryDecisionPrefixEnds merge).2.symm
    refine ⟨(p.joinOwnerAtTail tail rfl start mail n).trans ?_, (p.joinEventAtTail tail rfl start mail n).trans ?_,
      p.joinSenderEventAtTail tail rfl start mail n⟩ <;>
      simp [tail, recoveryDecisionTail, pulseTailWithOwner, workRecoveryPulse, answerLabel]
  · let p := recoverySplitPrefix merge
    let tail := committedClockTail merge true
    have start := (recoverySplitPrefixEnds merge).1.symm
    have mail := (recoverySplitPrefixEnds merge).2.symm
    refine ⟨(p.joinOwnerAtTail tail rfl start mail n).trans ?_, (p.joinEventAtTail tail rfl start mail n).trans ?_,
      p.joinSenderEventAtTail tail rfl start mail n⟩ <;> simp [tail, committedClockTail, workRecoveryPulse]

#print axioms workRecoveryRun
#print axioms workRecoveryBefore
#print axioms workRecoveryTailLabels

theorem workRecoveryAfterState (merge : OpaqueMerge.State) (arm : WorkArm) (n : Nat) :
    (workRecoveryRun merge arm).state (30 + n) =
      match arm with
      | .original => (committedClockTail merge false).state n
      | .dropsDecision => (recoveryDecisionTail merge).state n
      | .splitsIntent => (committedClockTail merge true).state n := by
  cases arm
  · exact (recoveryGoodPrefix merge).joinStateAtTail (committedClockTail merge false) rfl
      (recoveryGoodPrefixEnds merge).1.symm (recoveryGoodPrefixEnds merge).2.symm n
  · exact (recoveryDecisionPrefix merge).joinStateAtTail (recoveryDecisionTail merge) rfl
      (recoveryDecisionPrefixEnds merge).1.symm (recoveryDecisionPrefixEnds merge).2.symm n
  · exact (recoverySplitPrefix merge).joinStateAtTail (committedClockTail merge true) rfl
      (recoverySplitPrefixEnds merge).1.symm (recoverySplitPrefixEnds merge).2.symm n

theorem workMutantStillCurrent (merge : OpaqueMerge.State) (arm : WorkArm) (mutant : arm ≠ .original)
    (n : Nat) (later : 14 ≤ n) :
    (world ((workRecoveryRun merge arm).state n)).dispatch.issues 0 = some row := by
  by_cases early : n < 30
  · rw [((workRecoveryBefore merge arm).1 n (by omega)).1]
    cases arm
    · exact (mutant rfl).elim
    all_goals rcases n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _
      | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | rest <;> first | omega | rfl
  · obtain ⟨k, rfl⟩ := Nat.exists_eq_add_of_le (show 30 ≤ n by omega)
    rw [workRecoveryAfterState]
    cases arm
    · exact (mutant rfl).elim
    · rfl
    · rfl

#print axioms probe
#print axioms workRecoveryAfterState
#print axioms workMutantStillCurrent

private def workTailPoint (merge : OpaqueMerge.State) (arm : WorkArm) (n : Nat) : RuleRunner.State :=
  match arm with
  | .original => atClock (committedEnd merge false) n
  | .dropsDecision => droppedAt merge n
  | .splitsIntent => atClock (committedEnd merge true) n

private theorem onlyRecoveryCell {α : Type} {id atId : Nat} {value found : α}
    (read : put (fun _ => none) atId (some value) id = some found) : id = atId := by
  by_cases same : id = atId
  · exact same
  · simp [put, same] at read

private theorem workTailNoFreshDuty (merge : OpaqueMerge.State) (arm : WorkArm) (n : Nat)
    (duty : NativeDuties.Duty) (attempt : SessionId) {next fleet finalization} :
    ¬ NativeDuties.Step (workTailPoint merge arm n).native.duties (workTailPoint merge arm n).fleet
      (workTailPoint merge arm n).native.finalization .daemon (.delivery duty attempt) next fleet finalization := by
  intro edge
  obtain ⟨_, _, k, opened, _, reader, fresh, _, rfl, _⟩ := edge.deliveryExactly
  cases duty with
  | work id =>
    obtain ⟨clock, found, scope, undecided⟩ := opened
    cases arm
    · have exactId : id = 4 := onlyRecoveryCell found
      subst id; cases undecided
    · have exactId : id = 4 := onlyRecoveryCell found
      subst id
      have exactScope : k = key := by
        have shape : clock = probe.clock := (Option.some.inj (show some probe.clock = some clock from found)).symm
        exact scope.symm.trans (congrArg OwedRecord.key shape)
      rw [exactScope] at reader
      have authority : some 3 = some attempt := reader.1
      have actor := (Option.some.inj authority).symm
      subst attempt
      cases fresh.1
    · have exactId : id = 4 := onlyRecoveryCell found
      subst id; cases undecided
  | refusal id =>
    obtain ⟨clock, found, _⟩ := opened
    cases arm <;> cases found
  | parent duty =>
    obtain ⟨_, _, ⟨clock, found⟩, _⟩ := opened
    cases arm <;> cases found

private theorem workTailSlotKey {merge arm n k}
    (held : (fleet (workTailPoint merge arm n)).hasAdmittedSlot k) : k = key := by
  obtain ⟨res, member, same, _⟩ := held
  have only : res ∈ [⟨3, key, ⟨1, 0⟩, .needsGrant⟩] := by cases arm <;> exact member
  have sameRes := List.mem_singleton.mp only
  subst res
  exact same.symm

private theorem workTailNoIdle (merge : OpaqueMerge.State) (arm : WorkArm) (n : Nat) (k : EscalationKey) :
    ¬ NativeChoice.idleScope (workTailPoint merge arm n).fleet k := by
  intro idle
  have same := workTailSlotKey idle.2.1
  subst k
  cases arm <;> exact idle.2.2.1 7 recoveryAsk rfl rfl rfl

theorem workRecoveryPulseScheduled (merge : OpaqueMerge.State) (n : Nat) :
    ∃ m ≥ n, (workRecoveryRun merge .dropsDecision).owner m = .dispatch ∧
      (workRecoveryRun merge .dropsDecision).event m = .fleet answerLabel := by
  refine ⟨30 + 2 * n, by omega, ?_, ?_⟩
  all_goals have pulse : workRecoveryPulse .dropsDecision (2 * n) := ⟨rfl, by omega⟩
  · rw [(workRecoveryTailLabels merge .dropsDecision (2 * n)).1, ite_eq_left pulse]
  · rw [(workRecoveryTailLabels merge .dropsDecision (2 * n)).2.1, ite_eq_left pulse] <;> rfl

theorem workRecoveryClockRuns (merge : OpaqueMerge.State) (arm : WorkArm) :
    ClockRuns (workRecoveryRun merge arm) := by
  intro n deadline
  refine ⟨30 + 2 * (n + deadline), by omega, ?_⟩
  change deadline ≤ ((workRecoveryRun merge arm).state (30 + 2 * (n + deadline))).fleet.now
  rw [workRecoveryAfterState]
  cases arm
  · change deadline ≤ (committedEnd merge false).fleet.now + 2 * (n + deadline)
    omega
  · change deadline ≤ 1 + 2 * (n + deadline) / 2
    omega
  · change deadline ≤ (committedEnd merge true).fleet.now + 2 * (n + deadline)
    omega

#print axioms workRecoveryClockRuns
#print axioms workRecoveryPulseScheduled

private theorem workTailStillWaiting (merge : OpaqueMerge.State) (arm : WorkArm) (n : Nat) :
    (world (workTailPoint merge arm n)).openPersonWait key := by
  cases arm <;> exact ⟨7, recoveryAsk, rfl, rfl, rfl, rfl⟩

private theorem workTailNoSilent (merge : OpaqueMerge.State) (arm : WorkArm) (n id attempt : Nat) {next} :
    ¬ RuleRunner.Step arm.rules (workTailPoint merge arm n) .daemon (.replaceSilent id attempt) next := by
  intro edge
  cases edge
  expose_names
  cases arm
  · have same : id = 4 := onlyRecoveryCell duty
    subst id; cases openDuty
  · have same : id = 4 := onlyRecoveryCell duty
    subst id
    have shape : owed = probe.clock := (Option.some.inj (show some probe.clock = some owed from duty)).symm
    subst owed
    exact noPersonWait (workTailStillWaiting merge .dropsDecision n)
  · have same : id = 4 := onlyRecoveryCell duty
    subst id; cases openDuty

private theorem workTailLedger (merge : OpaqueMerge.State) (arm : WorkArm) (n issue : Nat) :
    let s := workTailPoint merge arm n
    (∃ mode, (s.native.drain.ledger s.fleet issue).phase = .active mode) ∧
    (s.native.drain.ledger s.fleet issue).process = .running := by
  let s := workTailPoint merge arm n
  change (∃ mode, (s.native.drain.ledger s.fleet issue).phase = .active mode) ∧
    (s.native.drain.ledger s.fleet issue).process = .running
  have untracked : s.native.drain.control issue = none := by cases arm <;> rfl
  unfold NativeDrain.State.ledger
  rw [untracked]
  cases (NativeDrain.world s.fleet).dispatch.issues issue <;> exact ⟨⟨_, rfl⟩, rfl⟩

private theorem workTailNotDraining {merge arm n issue old target}
    (draining : ((workTailPoint merge arm n).native.drain.ledger
      (workTailPoint merge arm n).fleet issue).phase = .draining old target) : False := by
  obtain ⟨_, active⟩ := (workTailLedger merge arm n issue).1
  cases active.symm.trans draining

private theorem workTailTransport (merge : OpaqueMerge.State) (arm : WorkArm) (n : Nat)
    {part action next}
    (step : RuleRunner.SenderStep (workTailPoint merge arm n) recoveryMail part action next) :
    ¬ senderSelected action := by
  intro selected
  cases step <;> try cases selected
  case offer =>
    expose_names
    cases req with
    | work id => exact nonWork id rfl
    | parent key => exact durable (by cases arm <;> rfl)
    | terminal id => exact durable (by cases arm <;> rfl)
    | grant id =>
      by_cases same : id = 3
      · subst id; cases fresh
      · apply False.elim
        apply durable
        cases arm <;>
          change (put (fun _ : Nat => (none : Option Admission.Reply)) 3
            (some (.committed ⟨0, 2⟩)) id).map RuleRunner.ReplyPayload.grant = none
        all_goals simp [put, same]
  case arrive =>
    expose_names
    cases (CloseMail.receivedClearsOffers (fun _ => rfl) req).symm.trans offered
  case receive =>
    expose_names
    cases (CloseMail.receivedClearsOffers (fun _ => rfl) req).symm.trans offered
  case retry =>
    expose_names
    cases (CloseMail.receivedClearsExpirations (fun _ => rfl) req).symm.trans expired

private theorem workTailNoDuplicateEnqueue {merge arm n id duty next}
    (move : WorkStep (fleet (workTailPoint merge arm n)).work .daemon (.enqueue id duty) next) : False := by
  cases move
  expose_names
  cases duty with
  | deliver report =>
    obtain ⟨_, _, found, _⟩ := ready
    cases arm <;> cases found
  | commit obligation decision =>
    obtain ⟨_, _, _, found, _, _, authored, _, fresh, _⟩ := ready
    cases arm
    · have same : obligation = 4 := onlyRecoveryCell found
      subst obligation; cases fresh
    · have same : obligation = 4 := onlyRecoveryCell found
      subst obligation
      have decisionAt : some probe.decision = some decision := authored
      have exactDecision := Option.some.inj decisionAt
      subst decision
      exact unique 5 rfl
    · have same : obligation = 4 := onlyRecoveryCell found
      subst obligation; cases fresh

private theorem workTailNoRelease {merge arm n res}
    (held : res ∈ (fleet (workTailPoint merge arm n)).occupied)
    (reason : (∃ why, (fleet (workTailPoint merge arm n)).grantReplies res.id = some (.refused why)) ∨
      ∃ issue, (world (workTailPoint merge arm n)).dispatch.issues res.key.issue = some issue ∧
        (issue.key res.key.issue ≠ res.key ∨ issue.row.status = .done ∨ issue.row.status = .backlog ∨
          issue.row.status = .icebox ∨ issue.row.status = .triage)) : False := by
  have only : res ∈ [⟨3, key, ⟨1, 0⟩, .needsGrant⟩] := by cases arm <;> exact held
  have sameRes := List.mem_singleton.mp only
  subst res
  rcases reason with ⟨_, refused⟩ | ⟨issue, found, obsolete⟩
  · cases arm <;> cases refused
  · have same : row = issue := by cases arm <;> exact Option.some.inj found
    subst issue
    rcases obsolete with changed | done | backlog | icebox | triage
    · exact changed rfl
    · cases done
    · cases backlog
    · cases icebox
    · cases triage

private theorem workTailOnlyRecurringAnswer {merge arm n id next}
    (step : WorkStep (fleet (workTailPoint merge arm n)).work .dispatch (.answer id) next) :
    arm = .dropsDecision ∧ id = 5 := by
  cases step <;> expose_names
  all_goals cases arm
  all_goals have same : id = 5 := onlyRecoveryCell sent
  all_goals subst id
  all_goals first | exact ⟨rfl, rfl⟩ | cases pending

private theorem workTailOnlyAttempt {merge arm n id a}
    (found : (world (workTailPoint merge arm n)).daemon.attempts id = some a) :
    (id = 3 ∧ a = ⟨key, .architect, .running⟩) ∨
      (id = 9 ∧ a = ⟨key, .worker, .ended⟩) := by
  by_cases architect : id = 3
  · subst id
    cases arm <;> exact Or.inl ⟨rfl, (Option.some.inj found).symm⟩
  · by_cases worker : id = 9
    · subst id
      cases arm
      · exact Or.inr ⟨rfl, (Option.some.inj found).symm⟩
      · cases found
      · cases found
    · cases arm
      · change put (put (put (put (put (fun _ : Nat => (none : Option Attempt))
          3 (some ⟨key, .architect, .pending⟩)) 3 (some ⟨key, .architect, .running⟩))
          9 (some acceptedWorker)) 9 (some runningAttempt)) 9 (some { runningAttempt with phase := .ended })
          id = some a at found
        simp [put, architect, worker] at found
      · change put (put (fun _ : Nat => (none : Option Attempt)) 3 (some ⟨key, .architect, .pending⟩))
          3 (some ⟨key, .architect, .running⟩) id = some a at found
        simp [put, architect] at found
      · change put (put (fun _ : Nat => (none : Option Attempt)) 3 (some ⟨key, .architect, .pending⟩))
          3 (some ⟨key, .architect, .running⟩) id = some a at found
        simp [put, architect] at found

private theorem workTailNoPending {merge arm n id ticket}
    (pending : (workTailPoint merge arm n).fleet.pending id ticket) : False := by
  rcases workTailOnlyAttempt pending.2.2 with ⟨_, shape⟩ | ⟨_, shape⟩ <;>
    cases congrArg Attempt.phase shape

private theorem workTailNoFreshWorker {merge arm n} {k : EscalationKey} {req : V3.RequestKey}
    {payload : V3.WorkRequest} {id : SessionId}
    (committed : (world (workTailPoint merge arm n)).dispatch.work k.issue req = some payload)
    (chosen : payload.worker = id) (fresh : (world (workTailPoint merge arm n)).daemon.attempts id = none) :
    False := by
  cases arm
  · change (if k.issue = 0 then put (fun _ => (none : Option V3.WorkRequest)) ⟨0, 1⟩ (some ⟨1, 9⟩)
      else fun _ => none) req = some payload at committed
    by_cases atRoot : k.issue = 0
    · rw [ite_eq_left atRoot] at committed
      by_cases same : req = ⟨0, 1⟩
      · subst req
        have shape : (⟨1, 9⟩ : V3.WorkRequest) = payload := Option.some.inj committed
        subst payload
        change 9 = id at chosen
        subst id
        cases fresh
      · simp [put, same] at committed
    · simp [atRoot] at committed
  · cases committed
  · let split := Audit.omitWorkIntent (queuedRecoveryCut merge).fleet (nativeAnswerFleet merge) probe.decision
    change split.fleet.engine.world.dispatch.work k.issue req = some payload at committed
    have exactIntent := Audit.omitWorkIntentExact (queuedRecoveryCut merge).fleet
      (nativeAnswerFleet merge) probe.decision
    by_cases atRoot : k.issue = probe.decision.key.issue
    · by_cases same : req = probe.decision.request
      · rw [atRoot, same, exactIntent.2.2.1] at committed
        cases committed
      · rw [exactIntent.2.2.2 _ _ (Or.inr same)] at committed
        change (if k.issue = 0 then put (fun _ => (none : Option V3.WorkRequest)) ⟨0, 1⟩ (some ⟨1, 9⟩)
          else fun _ => none) req = some payload at committed
        simp [put, show k.issue = 0 from atRoot, show req ≠ (⟨0, 1⟩ : V3.RequestKey) from same] at committed
    · rw [exactIntent.2.2.2 _ _ (Or.inl atRoot)] at committed
      change (if k.issue = 0 then put (fun _ => (none : Option V3.WorkRequest)) ⟨0, 1⟩ (some ⟨1, 9⟩)
        else fun _ => none) req = some payload at committed
      simp [show k.issue ≠ 0 from atRoot] at committed

private def workDaemonTimed : TimedFleet.Event → Prop
  | .start .. => True
  | .base action => DaemonHandler (.base action) ∨ ∃ id duty, action = .work (.enqueue id duty)
  | event => DaemonHandler event

private theorem workTailDaemonBase {merge arm n action next}
    (step : Fleet.Step (fleet (workTailPoint merge arm n)) .daemon action next)
    (guard : (workTailPoint merge arm n).fleet.baseGuard action)
    (selected : DaemonHandler (.base action) ∨ ∃ id duty, action = .work (.enqueue id duty)) : False := by
  rcases selected with handler | ⟨_, _, rfl⟩
  · cases action <;> try cases handler
    case admission event =>
      cases event <;> try cases handler
      case reserve =>
        cases step
        cases ‹Admission.Step _ _ _ _›
        have room : (fleet (workTailPoint merge arm n)).occupied.length <
          (fleet (workTailPoint merge arm n)).engine.capacity := by assumption
        cases arm <;> exact Nat.lt_irrefl 1 room
      case release =>
        cases step
        cases ‹Admission.Step _ _ _ _›
        exact workTailNoRelease (by assumption) (by assumption)
    case engine action =>
      cases action <;> try cases handler
      case enqueue =>
        cases step
        cases ‹V7.Step _ _ _ _› <;> expose_names
        · obtain ⟨linked, _, _, _, _, _, _, _, _⟩ := current
          cases arm <;>
            change put (fun _ : IssueId => (none : Option IssueId)) 0 none _ = some _ at linked <;>
            simp [put] at linked
        · cases arm <;> cases recorded
      case engine event =>
        cases event <;> try cases handler
        case wakePersonWait issue =>
          obtain ⟨id, ask, item, registration, answer, _, _, _⟩ := guard
          cases arm <;>
            have same : issue = 0 := onlyRecoveryCell registration
          all_goals subst issue
          all_goals have same := (Option.some.inj (show some 7 = some id from registration)).symm
          all_goals subst id
          all_goals cases answer
        case nudgeArchitect =>
          cases step
          cases ‹V7.Step _ _ _ _›
          cases ‹Move _ _ _ _›
          expose_names
          cases arm <;> have same : _ = 4 := onlyRecoveryCell recorded
          all_goals subst_vars
          all_goals first | (have impossible : (some 1 : Option Nat) = none := once; cases impossible) | cases openAct
  · cases step
    exact workTailNoDuplicateEnqueue (by assumption)

private theorem workTailDaemonFromTimed {merge arm n e t}
    (step : TimedFleet.Step (workTailPoint merge arm n).fleet .daemon e t)
    (selected : workDaemonTimed e) : False := by
  cases step
  case base => exact workTailDaemonBase (by assumption) (by assumption) selected
  case start =>
    cases ‹Fleet.Step _ _ _ _›
    expose_names
    have held := (‹_ ∧ (fleet (workTailPoint merge arm n)).hasAdmittedSlot _›).2
    have same := workTailSlotKey held
    subst_vars
    apply unique
    cases arm <;> exact ⟨3, ⟨key, .architect, .running⟩, rfl, rfl, rfl, Or.inl rfl⟩
  case worker =>
    cases ‹Fleet.Step _ _ _ _›
    cases ‹V7.Step _ _ _ _›
    exact workTailNoFreshWorker (by assumption) (by assumption) (by assumption)
  case send => exact workTailNoPending (by assumption)
  case timeout => exact workTailNoPending (by assumption)
  case retire => exact workTailNoPending (by assumption)
  case finishRelease =>
    obtain ⟨who, actor⟩ : ∃ who, (workTailPoint merge arm n).fleet.releaseActor = some who := ⟨_, by assumption⟩
    cases arm <;> cases actor
  all_goals cases selected

private theorem workTailDaemonTimedOffer {merge arm n e t label}
    (step : RuleRunner.Step arm.rules (workTailPoint merge arm n) .daemon e t)
    (asTimed : timedEvent e = some label) (selected : workDaemonTimed label) : False := by
  cases step <;> try dsimp [timedEvent, RuleRunner.Event.capturedFleet, NativeDuties.Event.timedEvent] at asTimed <;>
    try contradiction
  case fleet =>
    cases asTimed
    cases ‹Audit.MoveWith _ _ _ _ _› <;> first
      | exact workTailDaemonFromTimed (by assumption) selected
      | (cases arm <;> contradiction)
  case admission =>
    cases asTimed
    cases ‹AdmissionControls.MoveWith _ _ _ _ _› <;> first
      | exact workTailDaemonFromTimed (by assumption) selected
      | (cases arm <;> contradiction)
  case parent =>
    cases asTimed
    cases ‹ParentCapacityControls.MoveWith _ _ _ _ _› <;> first
      | exact workTailDaemonFromTimed (by assumption) selected
      | (cases arm <;> contradiction)
  case dutyInput =>
    cases ‹NativeDuties.Duty› <;> cases asTimed
    exact selected
  case duties =>
    cases ‹NativeDuties.Event› <;> try dsimp [timedEvent, NativeDuties.Event.timedEvent] at asTimed
    all_goals try (cases ‹NativeDuties.Duty› <;> dsimp [timedEvent, NativeDuties.Event.timedEvent] at asTimed)
    all_goals cases asTimed
    all_goals first | exact selected | exact selected.elim (fun h => h) (by rintro ⟨_, _, h⟩; cases h)
  case gap =>
    obtain ⟨_, tracked⟩ : ∃ cursor, (workTailPoint merge arm n).gap = some cursor := ⟨_, by assumption⟩
    cases arm <;> cases tracked
  case dropChildFailureDuty =>
    cases asTimed
    exact workTailDaemonFromTimed (by assumption) selected
  case gapDropChildFailureDuty =>
    obtain ⟨_, tracked⟩ : ∃ cursor, (workTailPoint merge arm n).gap = some cursor := ⟨_, by assumption⟩
    cases arm <;> cases tracked
  case acceptReady => cases asTimed; exact selected
  case recoverReady => cases asTimed; exact selected

private theorem workTailNoRetirement {merge arm n id a issue}
    (found : (world (workTailPoint merge arm n)).daemon.attempts id = some a)
    (recorded : (world (workTailPoint merge arm n)).dispatch.issues a.key.issue = some issue)
    (stale : a.key.epoch < issue.row.basis.epoch ∨ (workTailPoint merge arm n).staleNativeIncumbent id a) :
    False := by
  rcases workTailOnlyAttempt found with ⟨rfl, rfl⟩ | ⟨rfl, rfl⟩
  all_goals have same : row = issue := by cases arm <;> exact Option.some.inj recorded
  all_goals subst issue
  all_goals rcases stale with old | stale
  all_goals try exact Nat.lt_irrefl 0 old
  · obtain ⟨_, _, _, ticket, epoch, _, _, _, stamp, below⟩ := stale
    have exactEpoch : epoch = 0 := by
      cases arm <;> exact congrArg OpaqueModeDrain.Effect.epoch (Option.some.inj stamp).symm
    subst epoch
    cases arm <;> exact Nat.lt_irrefl 0 below
  · cases stale.2.1

private theorem workTailRequestQuiet (merge : OpaqueMerge.State) (arm : WorkArm) (n : Nat) :
    NoAutomaticRequest arm.rules (workTailPoint merge arm n) := by
  cases arm
  · exact committedCursorOffersExcluded (id := 5) rfl
  · refine ⟨?_, ?_, ?_⟩
    · intro id t step
      cases step
      cases ‹RequestTransport.Step _ _ _ _ _ _›
      obtain ⟨id, reply, blank⟩ : ∃ id reply, (droppedAt merge n).fleet.fleet.workReplies id = some reply :=
        ⟨_, _, by assumption⟩
      cases blank
    · intro id t step
      cases step
      expose_names
      cases (show some ({ id := 5 } : RequestTransport.Cursor) = some cursor from tracked)
      cases ‹RequestTransport.Step _ _ _ _ _ _›
      obtain ⟨_, impossible⟩ : ∃ reply, (none : Option WorkReply) = some reply := ⟨_, by assumption⟩
      cases impossible
    · intro id t step
      cases step
      expose_names
      cases (show some ({ id := 5 } : RequestTransport.Cursor) = some cursor from tracked)
      cases ‹RequestTransport.Step _ _ _ _ _ _›
      expose_names
      rcases allowed with legal | fault
      · cases legal.1.2.1
      · cases fault.1
  · exact committedCursorOffersExcluded (id := 5) rfl

private theorem workTailDaemon {merge arm n e t}
    (step : RuleRunner.Step arm.rules (workTailPoint merge arm n) .daemon e t)
    (selected : daemonSelected e) : False := by
  rcases selected with ⟨event, label, handler⟩ | ⟨k, id, label⟩ | ⟨id, duty, label⟩ | localEvent
  · exact workTailDaemonTimedOffer step label (by cases event <;> first | exact handler | exact Or.inl handler | trivial)
  · exact workTailDaemonTimedOffer step label trivial
  · exact workTailDaemonTimedOffer step label (Or.inr ⟨id, duty, rfl⟩)
  cases e <;> try (change False at localEvent; contradiction)
  case gap event =>
    cases event <;> try (change False at localEvent; contradiction)
    all_goals cases step
    all_goals obtain ⟨_, tracked⟩ : ∃ cursor, (workTailPoint merge arm n).gap = some cursor := ⟨_, by assumption⟩
    all_goals cases arm <;> cases tracked
  case request event =>
    have settled := workTailRequestQuiet merge arm n
    cases event <;> try (change False at localEvent; contradiction)
    all_goals first | exact settled.2.1 _ _ step | exact settled.2.2 _ _ step
  case queueExpired => cases step; exact workTailNoPending (by assumption)
  case workerClock event =>
    cases event <;> try (change False at localEvent; contradiction)
    all_goals cases step
    all_goals cases ‹NativeWorker.Step _ _ _ _ _ _ _ _ _›
    all_goals have running : ∃ id k, ((world (workTailPoint merge arm n)).daemon.attempts id =
          some ⟨k, .worker, .running⟩) := ⟨_, _, by assumption⟩
    all_goals obtain ⟨_, _, found⟩ := running
    all_goals rcases workTailOnlyAttempt found with ⟨_, same⟩ | ⟨_, same⟩
    all_goals cases same
  case replaceSilent => exact workTailNoSilent _ _ _ _ _ step
  case drain event =>
    cases event <;> try (change False at localEvent; contradiction)
    cases step
    cases ‹NativeDrain.Step _ _ _ _ _ _›
    obtain ⟨_, old, target, phase⟩ := (‹NativeDrain.InDrain _ _ _›)
    exact workTailNotDraining phase
  case retireOlder =>
    cases step
    exact workTailNoRetirement (by assumption) (by assumption) (by assumption)
  case recoverReady =>
    cases step
    obtain ⟨id, frame, found⟩ : ∃ id frame, (workTailPoint merge arm n).native.savedReady id = some frame :=
      ⟨_, _, by assumption⟩
    cases arm <;> cases found
  case retireReady =>
    cases step
    obtain ⟨id, frame, found⟩ : ∃ id frame, (workTailPoint merge arm n).native.savedReady id = some frame :=
      ⟨_, _, by assumption⟩
    cases arm <;> cases found
  case applyCarriedWorkerNudge =>
    cases step
    obtain ⟨attempt, owed, stamp, enabled⟩ : ∃ attempt owed stamp,
      (workTailPoint merge arm n).carriedWorkerNudgeEnabled attempt owed stamp := ⟨_, _, _, by assumption⟩
    obtain ⟨_, tracked, _⟩ := enabled
    cases arm <;> cases tracked

private def workPulse (arm : WorkArm) (p : Part) (event : RuleRunner.Event) : Prop :=
  arm = .dropsDecision ∧ p = .dispatch ∧ event = .fleet answerLabel

private def workDispatchTimed : TimedFleet.Event → Prop
  | .base action => DispatchHandler (.base action) ∨ ∃ id, action = .engine (.engine (.commitAsk id))
  | event => DispatchHandler event

private theorem workTailDispatchBase {merge arm n action next}
    (step : Fleet.Step (fleet (workTailPoint merge arm n)) .dispatch action next)
    (selected : workDispatchTimed (.base action)) : workPulse arm .dispatch (.fleet (.base action)) := by
  rcases selected with handler | ⟨id, rfl⟩
  · cases action <;> try cases handler
    case admission event =>
      cases event <;> try cases handler
      cases step
      cases ‹Admission.Step _ _ _ _›
      expose_names
      cases arm <;> have same : _ = 3 := onlyRecoveryCell sent
      all_goals subst_vars
      all_goals contradiction
    case work event =>
      cases event <;> try cases handler
      cases step
      obtain ⟨rfl, rfl⟩ := workTailOnlyRecurringAnswer (‹WorkStep _ _ _ _›)
      exact ⟨rfl, rfl, rfl⟩
    case terminal event =>
      cases event <;> try cases handler
      cases step
      cases ‹TerminalStep _ _ _ _› <;> expose_names
      all_goals cases arm <;> cases sent
    case engine event =>
      cases event <;> try cases handler
      all_goals cases step
      all_goals cases ‹V7.Step _ _ _ _›
      all_goals expose_names
      all_goals cases arm
      all_goals first | cases sent | cases refused | cases decided |
        (obtain ⟨key, present⟩ : ∃ key, ((fleet (workTailPoint merge _ n)).engine.owed key).isSome = true :=
          ⟨_, by assumption⟩
         cases present)
  · cases step
    cases ‹V7.Step _ _ _ _›
    cases ‹Move _ _ _ _›
    expose_names
    by_cases newAsk : id = 7
    · subst id; cases arm <;> cases fresh
    by_cases oldAsk : id = 2
    · subst id; cases arm <;> cases fresh
    cases arm <;>
      change put (put (fun _ : Nat => (none : Option PersonAsk)) 2 (some _)) 7 (some _) id = some _ at authored
    all_goals simp [put, newAsk, oldAsk] at authored

private theorem workTailDispatchFromTimed {merge arm n event t}
    (edge : TimedFleet.Step (workTailPoint merge arm n).fleet .dispatch event t)
    (selected : workDispatchTimed event) : workPulse arm .dispatch (.fleet event) := by
  cases edge
  exact workTailDispatchBase (by assumption) selected

private theorem workTailDispatchTimedOffer {merge arm n e t event}
    (edge : RuleRunner.Step arm.rules (workTailPoint merge arm n) .dispatch e t)
    (label : timedEvent e = some event) (selected : workDispatchTimed event) :
    workPulse arm .dispatch e := by
  cases edge <;> try dsimp [timedEvent, RuleRunner.Event.capturedFleet, NativeDuties.Event.timedEvent] at label <;>
    try contradiction
  case fleet =>
    cases label
    cases ‹Audit.MoveWith _ _ _ _ _› <;> first
      | exact workTailDispatchFromTimed (by assumption) selected
      | contradiction
      | (cases arm <;> contradiction)
  case admission =>
    cases label
    cases ‹AdmissionControls.MoveWith _ _ _ _ _› <;> first
      | exact workTailDispatchFromTimed (by assumption) selected
      | (cases ‹AdmissionControls.DispatchObservation _ _ _› <;>
         exact False.elim (selected.elim (fun h => h) (by rintro ⟨_, h⟩; cases h)))
      | (cases arm <;> contradiction)
  case parent =>
    cases label
    cases ‹ParentCapacityControls.MoveWith _ _ _ _ _› <;> first
      | exact workTailDispatchFromTimed (by assumption) selected
      | (cases ‹AdmissionControls.DispatchObservation _ _ _› <;>
         exact False.elim (selected.elim (fun h => h) (by rintro ⟨_, h⟩; cases h)))
      | contradiction
  case eligibility =>
    cases label
    exact False.elim (selected.elim (fun h => h) (by rintro ⟨_, h⟩; cases h))
  case duties =>
    cases ‹NativeDuties.Event› <;> try dsimp [timedEvent, NativeDuties.Event.timedEvent] at label
    all_goals try (cases ‹NativeDuties.Duty› <;> dsimp [timedEvent, NativeDuties.Event.timedEvent] at label)
    all_goals cases label
    all_goals first | exact False.elim selected |
      exact False.elim (selected.elim (fun h => h) (by rintro ⟨_, h⟩; cases h))
  case gap =>
    obtain ⟨_, tracked⟩ : ∃ cursor, (workTailPoint merge arm n).gap = some cursor := ⟨_, by assumption⟩
    cases arm <;> cases tracked

private theorem workTailDispatch {merge arm n e t}
    (edge : RuleRunner.Step arm.rules (workTailPoint merge arm n) .dispatch e t)
    (selected : dispatchSelected e) : workPulse arm .dispatch e := by
  rcases selected with ⟨event, label, handler⟩ | ⟨id, label⟩ | localEvent
  · exact workTailDispatchTimedOffer edge label (by cases event <;> first | exact handler | exact Or.inl handler)
  · exact workTailDispatchTimedOffer edge label (Or.inr ⟨id, rfl⟩)
  cases e <;> try (change False at localEvent; contradiction)
  case request event =>
    have settled := workTailRequestQuiet merge arm n
    cases event <;> try (change False at localEvent; contradiction)
    exact (settled.1 _ _ edge).elim
  case duties event =>
    cases event <;> try (change False at localEvent; contradiction)
    case session =>
      cases edge
      cases ‹NativeDuties.Step _ _ _ _ _ _ _ _›
      obtain ⟨attempt, failure, found⟩ : ∃ attempt failure,
        (workTailPoint merge arm n).native.duties.failures attempt = some failure := ⟨_, _, by assumption⟩
      cases arm <;> cases found
    case finalized =>
      cases edge
      · cases ‹NativeDuties.Step _ _ _ _ _ _ _ _›
        cases ‹NativeFinalization.Step _ _ _ _ _ _›
        obtain ⟨_, found⟩ : ∃ outcome, (workTailPoint merge arm n).native.finalization.outcomes _ = some outcome :=
          ⟨_, by assumption⟩
        cases arm <;> cases found
      · expose_names
        cases arm <;> simp [WorkArm.rules, RuleRunner.Rules.creditsWrongDelivery] at fault
      · cases arm <;> contradiction
  case finalization event =>
    cases event <;> try (change False at localEvent; contradiction)
    cases edge
    cases ‹NativeFinalization.StepWith _ _ _ _ _ _ _›
    obtain ⟨_, found⟩ : ∃ outcome, (workTailPoint merge arm n).native.finalization.recorded _ = some outcome :=
      ⟨_, by assumption⟩
    cases arm <;> cases found
  case workerDueSource event =>
    cases event <;> try (change False at localEvent; contradiction)
    cases edge
    cases ‹WorkerDueSource.Step _ _ _ _ _ _ _›
    obtain ⟨attempt, since, due, found⟩ : ∃ attempt since due,
      (workTailPoint merge arm n).native.workers.due (attempt, since) = some due := ⟨_, _, _, by assumption⟩
    cases arm <;> cases found
  case openChoice => cases edge; exact (workTailNoIdle merge arm n _ (by assumption)).elim
  case drain event =>
    cases event <;> try (change False at localEvent; contradiction)
    all_goals cases edge
    all_goals cases ‹NativeDrain.Step _ _ _ _ _ _›
    all_goals expose_names
    case boot => cases (workTailLedger merge arm n _).2.symm.trans down
    all_goals first
      | exact (workTailNotDraining draining).elim
      | (obtain ⟨_, old, target, phase⟩ := (‹NativeDrain.InDrain _ _ _›)
         exact (workTailNotDraining phase).elim)

private theorem workTailNoScoped (merge : OpaqueMerge.State) (arm : WorkArm) (n : Nat) (event : RuleRunner.Event) :
    ¬ scopedDispatchSelected (workTailPoint merge arm n) event := by
  rintro (⟨i, epoch, address, source, ⟨old, target, phase⟩, _⟩ |
    ⟨i, epoch, source, attached, _⟩ | ⟨i, epoch, duty, disp, _, record⟩ |
    ⟨id, decision, rejected, _⟩ | ⟨i, attempt, source, successor, _, cancellation⟩)
  · exact workTailNotDraining phase
  · cases arm <;> cases attached
  · obtain ⟨_, _, _, _, target, phase, _⟩ := record
    exact workTailNotDraining phase
  · obtain ⟨_, found, undecided, _, noRequest⟩ := rejected
    cases arm
    · have same : id = 4 := onlyRecoveryCell found
      subst id; cases undecided
    · have same : id = 4 := onlyRecoveryCell found
      subst id
      have sameDecision : probe.decision = decision := Option.some.inj found
      subst decision
      exact noRequest 5 rfl
    · have same : id = 4 := onlyRecoveryCell found
      subst id; cases undecided
  · obtain ⟨_, ⟨old, target, phase⟩⟩ := cancellation.1
    exact workTailNotDraining phase

private theorem workTailQuiet (merge : OpaqueMerge.State) (arm : WorkArm) (n : Nat) :
    QuietAtWith arm.rules (workTailPoint merge arm n) recoveryMail (workPulse arm) where
  daemon _ _ edge selected := (workTailDaemon edge selected).elim
  dispatch _ _ edge selected := workTailDispatch edge selected
  transport _ _ _ edge := workTailTransport merge arm n edge
  duty duty attempt _ _ _ := workTailNoFreshDuty merge arm n duty attempt
  scopedOffers e _ _ := workTailNoScoped merge arm n e

private theorem workRecoveryTailMail (merge : OpaqueMerge.State) (arm : WorkArm) (n : Nat) :
    (workRecoveryRun merge arm).sender (30 + n) = recoveryMail := by
  cases arm
  · exact (recoveryGoodPrefix merge).joinSenderAtTail (committedClockTail merge false) rfl
      (recoveryGoodPrefixEnds merge).1.symm (recoveryGoodPrefixEnds merge).2.symm n
  · exact (recoveryDecisionPrefix merge).joinSenderAtTail (recoveryDecisionTail merge) rfl
      (recoveryDecisionPrefixEnds merge).1.symm (recoveryDecisionPrefixEnds merge).2.symm n
  · exact (recoverySplitPrefix merge).joinSenderAtTail (committedClockTail merge true) rfl
      (recoverySplitPrefixEnds merge).1.symm (recoverySplitPrefixEnds merge).2.symm n

private theorem workRecoveryReleaseReady (merge : OpaqueMerge.State) (arm : WorkArm) (n : Nat) :
    (fleet ((workRecoveryRun merge arm).state n)).release = .ready 0 := by
  by_cases before : n < 30
  · rw [((workRecoveryBefore merge arm).1 n (by omega)).1]
    cases arm <;> rcases n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _
      | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | rest <;> first | omega | rfl
  · obtain ⟨k, rfl⟩ := Nat.exists_eq_add_of_le (show 30 ≤ n by omega)
    rw [workRecoveryAfterState]
    cases arm <;> rfl

theorem workRecoveryTemporal (merge : OpaqueMerge.State) (arm : WorkArm) :
    Temporal (workRecoveryRun merge arm) := by
  apply temporalFromScheduledTail (finish := 30) (pulse := workPulse arm)
  · intro sample after
    obtain ⟨n, rfl⟩ := Nat.exists_eq_add_of_le after
    rw [workRecoveryAfterState, workRecoveryTailMail]
    cases arm
    · exact workTailQuiet merge .original ((committedEnd merge false).fleet.now + n)
    · exact workTailQuiet merge .dropsDecision (1 + n / 2)
    · exact workTailQuiet merge .splitsIntent ((committedEnd merge true).fleet.now + n)
  · rintro p e ⟨rfl, rfl, rfl⟩
    exact workRecoveryPulseScheduled merge
  · exact workRecoveryClockRuns merge arm
  · intro n episode active
    change (fleet ((workRecoveryRun merge arm).state n)).release = .active episode at active
    cases (workRecoveryReleaseReady merge arm n).symm.trans active
  · cases arm <;> rfl

#print axioms workRecoveryTemporal

end Engine.V7.Proofs.R12b.RecoveredDecision

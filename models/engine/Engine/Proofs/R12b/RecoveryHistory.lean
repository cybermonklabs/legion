import Engine.Proofs.R12b.RecoveredDecisionFork
import Engine.Proofs.R12b.RetryHistory
import Engine.Proofs.R12b.PrefixSplice
import Engine.Proofs.R12b.PulseTail
import Engine.Proofs.R12a2.CloseMail

namespace Engine.V7.Proofs.R12b.RecoveredDecision

open Engine.V6 Contracts TimedFleet FairContinuation RetryTrace

inductive WorkArm where
  | original | dropsDecision | splitsIntent

def WorkArm.rules : WorkArm → Rules
  | .original => Original
  | .dropsDecision => { fleet := .dropsRecoveredDecision 5 }
  | .splitsIntent => { fleet := .splitsRecoveredDecision 5 }

private def key : EscalationKey := ⟨0, 0⟩
private def row : Issue := { row := ⟨.in_progress, true, ⟨2, 0⟩⟩ }
private def probe : DecisionIntentProbe := ⟨5, 4, ⟨key, 0, 1⟩, ⟨0, 3, key, 0, ⟨0, 1⟩, ⟨1, 9⟩⟩⟩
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
    Prefix WorkArm.dropsDecision.rules 6 where
  state
    | 0 => recoveryWaiting merge .dropsDecision
    | 1 => droppedReads merge
    | 2 => atClock (droppedReads merge) 1
    | _ => waitingDropNudged merge
  sender
    | 0 | 1 | 2 | 3 => {}
    | 4 => CloseMail.offered {} recoveryGrant
    | 5 => CloseMail.arrived {} recoveryGrant
    | _ => recoveryMail
  owner
    | 3 => .dispatch
    | _ => .daemon
  event
    | 0 => .dutyInput decisionDuty 3
    | 1 => .fleet .tick
    | 2 => .fleet waitingNudgeLabel
    | 3 => .sender (.offer recoveryGrant)
    | 4 => .sender (.arrive recoveryGrant)
    | _ => .sender (.receive recoveryGrant)
  senderEvent
    | 3 => some (.offer recoveryGrant)
    | 4 => some (.arrive recoveryGrant)
    | 5 => some (.receive recoveryGrant)
    | _ => none
  valid n before := by
    obtain ⟨offer, arrive, receive⟩ := CloseMail.exchange (rules := WorkArm.dropsDecision.rules)
      (s := waitingDropNudged merge) (reply := recoveryGrantReply) (fun _ h => by cases h)
      (by intro h; cases h) rfl (CloseMail.vacantEmpty recoveryGrant) rfl
    rcases n with _ | _ | _ | _ | _ | _ | later
    · exact CloseMail.normalLocalStep (waitingDropTakesWorkDuty merge) trivial
    · exact CloseMail.normalLocalStep (waitingDropTakesNudge merge).1 trivial
    · exact CloseMail.normalLocalStep (waitingDropTakesNudge merge).2 trivial
    · exact offer
    · exact arrive
    · exact receive
    · omega

private theorem recoveryWaitingAtCut (merge : OpaqueMerge.State) (arm : WorkArm) :
    (workRecoveryWaitingPrefix merge arm).sender 20 = {} :=
  (appendPrefixEnd (workRecoveryAnswerPrefix merge arm) (recoveryWaitSuffix merge arm) _ _).2

def recoveryDecisionPrefix (merge : OpaqueMerge.State) : Prefix WorkArm.dropsDecision.rules 26 :=
  appendPrefix (workRecoveryWaitingPrefix merge .dropsDecision) (droppedDischargesHandlers merge)
    (workRecoveryWaitConfigured merge .dropsDecision).1.symm (recoveryWaitingAtCut merge .dropsDecision).symm

theorem recoveryDecisionPrefixEnds (merge : OpaqueMerge.State) :
    (recoveryDecisionPrefix merge).state 26 = (recoveryDecisionTail merge).state 0 ∧
      (recoveryDecisionPrefix merge).sender 26 = recoveryMail :=
  appendPrefixEnd (workRecoveryWaitingPrefix merge .dropsDecision) (droppedDischargesHandlers merge) _ _

def recoveryDecisionBadRun (merge : OpaqueMerge.State) : Runner WorkArm.dropsDecision.rules :=
  (recoveryDecisionPrefix merge).join (recoveryDecisionTail merge) rfl
    (recoveryDecisionPrefixEnds merge).1.symm (recoveryDecisionPrefixEnds merge).2.symm

#print axioms recoveryDecisionPrefix
#print axioms recoveryDecisionPrefixEnds
#print axioms recoveryDecisionBadRun

end Engine.V7.Proofs.R12b.RecoveredDecision

import Engine.Proofs.R12b.RecoveredDecisionFork
import Engine.Proofs.R12b.RetryHistory
import Engine.Proofs.R12b.PrefixSplice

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

end Engine.V7.Proofs.R12b.RecoveredDecision

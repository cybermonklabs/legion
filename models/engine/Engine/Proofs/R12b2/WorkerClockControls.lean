import Engine.Proofs.R12b2.WorkerLaunch

namespace Engine.V7.Proofs.R12b2.WorkerClockControls

open Engine.V6 Contracts TimedFleet FairContinuation
open Contracts.Proofs.R12b2 (appendNative)

private def key : EscalationKey := ⟨0, 0⟩
private def heartbeatFault : Rules := { fleet := .restartsWorkerProgressOnHeartbeat }
private def budgetFault : Rules := { fleet := .ignoresSpentWorkerBudget }

private def ticked (s : RuleRunner.State) : RuleRunner.State :=
  let t := { s.fleet with now := s.fleet.now + 1 }
  { s with fleet := t, native := s.native.captureFleet s.fleet .tick t }

private theorem clockStep (rules : Rules) {s : RuleRunner.State}
    (configured : s.native.limits = some {}) (gap : s.gap = none) (unattached : s.modeIssue = none)
    (empty : s.native.pendingInput = none) :
    RuleRunner.Step rules s .daemon (.fleet .tick) (ticked s) := by
  have timing : rules.permitsNativeFleet s .tick (ticked s).fleet := by
    simp [RuleRunner.Rules.permitsNativeFleet, RuleRunner.Rules.allowsNormal, configured, empty]
  have drain : rules.permitsDrainFleet s .tick (ticked s).fleet := by
    unfold RuleRunner.Rules.permitsDrainFleet
    rw [configured]
    refine ⟨fun _ x found => ⟨x, found, rfl, rfl⟩, ?_, ?_⟩
    · rintro _ ⟨kind, _⟩ _ no; cases kind <;> cases no
    · rintro _ ⟨kind, _⟩ no; cases kind <;> cases no
  have kept : s.keepsMode (ticked s).fleet := by
    intro i atIssue
    rw [unattached] at atIssue
    cases atIssue
  exact .fleet _ (.native (.tick _)) (RuleRunner.State.keepsModeAtOfKeepsMode kept) gap trivial
    (Or.inr (by cases rules.parent <;> simp [TimedFleet.ParentCapacityControls.removedRule])) timing drain

private def dueSample (merge : OpaqueMerge.State) : RuleRunner.State := ticked (WorkerLaunch.runningState merge)

private theorem heartbeat {s : RuleRunner.State} {limits : NativeTiming.Limits}
    (configured : s.native.limits = some limits)
    (notAttached : s.modeIssue = none)
    (running : (world s).daemon.attempts 7 = some ⟨key, .worker, .running⟩) :
    RuleRunner.Step Original s .agent (.workerClock (.heartbeat 7)) s ∧
    RuleRunner.Step heartbeatFault s .agent (.workerClock (.heartbeat 7))
      { s with fleet := heartbeatFault.afterWorkerClock s.fleet (.heartbeat 7) } := by
  have worker : NativeWorker.Step limits s.native.spent s.native.sessionProvenance s.native.workers s.fleet .agent
    (.heartbeat 7) s.native.workers s.fleet := .heartbeat _ _ 7 key running
  have keeps (f : TimedFleet.State) : s.keepsMode f := by
    intro i attached
    rw [notAttached] at attached
    cases attached
  exact ⟨.workerClock s limits configured worker (keeps _),
    .workerClock s limits configured worker (keeps _)⟩

set_option maxHeartbeats 1200000 in
/-- The worker came from an empty boot and a real activation of its durable
work. A genuine heartbeat at a later clock sample changes only the mutant. -/
theorem bootedHeartbeatFork (merge : OpaqueMerge.State) :
    ∃ before bad : RuleRunner.State,
      RuleRunner.Path Original (RuleRunner.grantLaunchState merge 0) before ∧
      (world before).daemon.attempts 7 = some ⟨key, .worker, .running⟩ ∧
      (world before).daemon.clocks 7 = some 0 ∧
      RuleRunner.Step Original before .agent (.workerClock (.heartbeat 7)) before ∧
      RuleRunner.Step heartbeatFault before .agent (.workerClock (.heartbeat 7)) bad ∧
      (world bad).daemon.clocks 7 = some 1 ∧ bad.native.spent = before.native.spent := by
  obtain ⟨boot, _, _, _, _⟩ := WorkerLaunch.runningWorkerFromBoot merge
  have fork := heartbeat (s := dueSample merge) (limits := {}) rfl rfl rfl
  exact ⟨dueSample merge, _, .next boot (clockStep Original rfl rfl rfl rfl), rfl, rfl, fork.1, fork.2, rfl, rfl⟩

/-- Both arms reach the budget after metering a real worker turn. The selected
fault removes exhaustion but keeps the clock and metering; its first tick
past the bound has the same live worker and an even larger debit. -/
theorem bootedBudgetFork (merge : OpaqueMerge.State) :
    ∃ before ended later : RuleRunner.State,
      RuleRunner.Path Original (RuleRunner.grantLaunchState merge 0) before ∧
      (world before).daemon.attempts 7 = some ⟨key, .worker, .running⟩ ∧
      before.native.spent 7 = 1 ∧
      RuleRunner.Step Original before .daemon (.workerClock (.exhaust 7)) ended ∧
      (world ended).daemon.attempts 7 = some ⟨key, .worker, .ended⟩ ∧
      (∀ p t, ¬ RuleRunner.Step budgetFault before p (.workerClock (.exhaust 7)) t) ∧
      RuleRunner.Step budgetFault before .daemon (.fleet .tick) later ∧
      later.native.spent 7 = 2 ∧ (world later).daemon.attempts 7 = some ⟨key, .worker, .running⟩ := by
  obtain ⟨boot, _, _, _, _⟩ := WorkerLaunch.runningWorkerFromBoot merge
  have exhaust : RuleRunner.Step Original (dueSample merge) .daemon (.workerClock (.exhaust 7)) _ :=
    .workerClock _ {} rfl (.exhaust _ _ 7 key rfl (Nat.le_refl 1)) (by intro i h; cases h)
  refine ⟨dueSample merge, _, ticked (dueSample merge), .next boot (clockStep Original rfl rfl rfl rfl),
    rfl, rfl, exhaust, rfl, ?_, clockStep budgetFault rfl rfl rfl rfl, rfl, rfl⟩
  intro p t step
  cases step
  exact (by assumption : False)

private def ordinaryEnd : TimedFleet.Event := .base (.engine (.engine (.attemptEnded 7)))

private def naturallyEnded (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := dueSample merge
  let f := NativeTiming.mapDaemon s.fleet fun d => {
    d with attempts := put d.attempts 7 (some ⟨key, .worker, .ended⟩) }
  { s with fleet := f, native := s.native.captureFleet s.fleet ordinaryEnd f }

set_option maxHeartbeats 1200000 in
/-- A correctly classified natural end after one real metered worker turn
writes the same durable result as exhaustion and ends the exact attempt. -/
theorem naturalEndClassifiesSpentWorker (merge : OpaqueMerge.State) :
    ∃ before after : RuleRunner.State,
      RuleRunner.Path Original (RuleRunner.grantLaunchState merge 0) before ∧
      (world before).daemon.attempts 7 = some ⟨key, .worker, .running⟩ ∧
      ({} : NativeTiming.Limits).workerBudget key.issue ≤ before.native.spent 7 ∧
      RuleRunner.Step Original before .daemon (.fleet ordinaryEnd) after ∧
      (world after).daemon.attempts 7 = some ⟨key, .worker, .ended⟩ ∧
      after.native.workers.exhausted 7 = some key ∧
      (world after).dispatch.issues key.issue = (world before).dispatch.issues key.issue ∧
      ∀ p next, ¬ RuleRunner.Step Original after p (.workerClock (.exhaust 7)) next := by
  let s := dueSample merge
  let t := (naturallyEnded merge).fleet
  let attempt : Attempt := ⟨key, .worker, .running⟩
  have endMove : TimedFleet.Step s.fleet .daemon ordinaryEnd t :=
    .base s.fleet .daemon (.engine (.engine (.attemptEnded 7))) _
      (.engine s.fleet.fleet .daemon (.engine (.attemptEnded 7)) _
        (.engine _ _ _ _ (.endAttempt _ 7 attempt rfl (by decide)) rfl) trivial trivial)
      trivial ⟨attempt, rfl, rfl⟩
  have drain : Original.permitsDrainFleet s ordinaryEnd t := by
    refine ⟨fun _ x found => ⟨x, found, rfl, rfl⟩, ?_, ?_⟩
    · rintro _ ⟨kind, _⟩ _ no; cases kind <;> cases no
    · rintro _ ⟨kind, _⟩ no; cases kind <;> cases no
  have step : RuleRunner.Step Original s .daemon (.fleet ordinaryEnd) (naturallyEnded merge) :=
    .fleet s (.native endMove) (by intro i h; cases h) rfl trivial (Or.inl rfl) ⟨trivial, trivial⟩ drain
  obtain ⟨boot, _, _, _, _⟩ := WorkerLaunch.runningWorkerFromBoot merge
  refine ⟨s, naturallyEnded merge, .next boot (clockStep Original rfl rfl rfl rfl), rfl, Nat.le_refl 1,
    step, rfl, rfl, rfl, ?_⟩
  intro p next move
  obtain ⟨_, _, _, exhaust, _⟩ := move.workerClockEffect
  obtain ⟨_, exhaustedKey, running, _⟩ := exhaust.exhaustExactly
  have impossible : some ⟨key, .worker, .ended⟩ = (some ⟨exhaustedKey, .worker, .running⟩ : Option Attempt) := running
  cases impossible

#print axioms naturalEndClassifiesSpentWorker

#print axioms bootedHeartbeatFork
#print axioms bootedBudgetFork

private def meteredOriginal (merge : OpaqueMerge.State) : Prefix Original 17 :=
  appendNative (WorkerLaunch.runningPrefix merge) .daemon (.fleet .tick) (dueSample merge)
    (clockStep Original rfl rfl rfl rfl) (Or.inr (Or.inl trivial))

def heartbeatOriginalPrefix (merge : OpaqueMerge.State) : Prefix Original 18 :=
  appendNative (meteredOriginal merge) .agent (.workerClock (.heartbeat 7)) (dueSample merge)
    (heartbeat (limits := {}) rfl rfl rfl).1 (Or.inr (Or.inl trivial))

private def meteredFault (merge : OpaqueMerge.State) : Prefix heartbeatFault 17 :=
  appendNative (WorkerLaunch.replayRunningPrefix .heartbeat merge) .daemon (.fleet .tick)
    (dueSample merge) (clockStep heartbeatFault rfl rfl rfl rfl) (Or.inr (Or.inl trivial))

def heartbeatFaultPrefix (merge : OpaqueMerge.State) : Prefix heartbeatFault 18 :=
  let s := dueSample merge
  appendNative (meteredFault merge) .agent (.workerClock (.heartbeat 7))
    { s with fleet := heartbeatFault.afterWorkerClock s.fleet (.heartbeat 7) }
    (heartbeat (limits := {}) rfl rfl rfl).2 (Or.inr (Or.inl trivial))

def heartbeatEnd (fault : Bool) (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := dueSample merge
  if fault then { s with fleet := heartbeatFault.afterWorkerClock s.fleet (.heartbeat 7) } else s

private theorem heartbeatCanStop (fault : Bool) (merge : OpaqueMerge.State) :
    WorkStop.CanSubmit (heartbeatEnd fault merge) := by
  cases fault <;> exact ⟨rfl, rfl, rfl, rfl, rfl, rfl, rfl, ⟨(by intro h; cases h), rfl, rfl, rfl, rfl⟩⟩

private theorem heartbeatCanAnswer (fault : Bool) (merge : OpaqueMerge.State) :
    WorkStop.CanAnswer (WorkStop.submitted (heartbeatEnd fault merge)) := by
  cases fault <;> exact ⟨rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl,
    ⟨(by intro h; cases h), rfl, rfl, rfl, rfl⟩⟩

noncomputable def heartbeatOriginalRetiredPrefix (merge : OpaqueMerge.State) : Prefix Original 22 :=
  WorkStop.appendStop .original (heartbeatOriginalPrefix merge)
    (heartbeatCanStop false merge) (heartbeatCanAnswer false merge)

noncomputable def heartbeatFaultRetiredPrefix (merge : OpaqueMerge.State) : Prefix heartbeatFault 22 :=
  WorkStop.appendStop .restartsWorkerProgressOnHeartbeat (heartbeatFaultPrefix merge)
    (heartbeatCanStop true merge) (heartbeatCanAnswer true merge)

noncomputable def heartbeatOriginalSettledPrefix (merge : OpaqueMerge.State) : Prefix Original 29 :=
  WorkStop.appendExit .original (heartbeatOriginalRetiredPrefix merge) 21
    ⟨rfl, rfl, rfl, rfl, List.mem_cons_self .., ⟨_, rfl, rfl⟩⟩
    ⟨(by intro h; cases h), rfl, (by intro h; cases h), rfl⟩ rfl

noncomputable def heartbeatFaultSettledPrefix (merge : OpaqueMerge.State) : Prefix heartbeatFault 29 :=
  WorkStop.appendExit .restartsWorkerProgressOnHeartbeat (heartbeatFaultRetiredPrefix merge) 21
    ⟨rfl, rfl, rfl, rfl, List.mem_cons_self .., ⟨_, rfl, rfl⟩⟩
    ⟨(by intro h; cases h), rfl, (by intro h; cases h), rfl⟩ rfl

private theorem originalHeartbeatFrame (merge : OpaqueMerge.State) {n : Nat} (early : n ≤ 17) :
    (heartbeatOriginalSettledPrefix merge).state n = (meteredOriginal merge).state n ∧
    (heartbeatOriginalSettledPrefix merge).sender n = (meteredOriginal merge).sender n := by
  have exit := WorkStop.appendExitFrame .original (heartbeatOriginalRetiredPrefix merge) 21
    ⟨rfl, rfl, rfl, rfl, List.mem_cons_self .., ⟨_, rfl, rfl⟩⟩
    ⟨(by intro h; cases h), rfl, (by intro h; cases h), rfl⟩ rfl
    (Nat.le_trans early (by decide : 17 ≤ 22))
  have stop := WorkStop.appendStopFrame .original (heartbeatOriginalPrefix merge)
    (heartbeatCanStop false merge) (heartbeatCanAnswer false merge) (Nat.le_succ_of_le early)
  have beat := (heartbeat (s := dueSample merge) (limits := {}) rfl rfl rfl).1
  have beatState := Contracts.Proofs.R12b2.appendNativeState (meteredOriginal merge) beat
    (Or.inr (Or.inl True.intro)) early
  have beatSender := Contracts.Proofs.R12b2.appendNativeSender (meteredOriginal merge) beat
    (Or.inr (Or.inl True.intro)) early
  exact ⟨exit.1.trans (stop.1.trans beatState), exit.2.trans (stop.2.trans beatSender)⟩

private theorem faultHeartbeatFrame (merge : OpaqueMerge.State) {n : Nat} (early : n ≤ 17) :
    (heartbeatFaultSettledPrefix merge).state n = (meteredFault merge).state n ∧
    (heartbeatFaultSettledPrefix merge).sender n = (meteredFault merge).sender n := by
  have exit := WorkStop.appendExitFrame .restartsWorkerProgressOnHeartbeat (heartbeatFaultRetiredPrefix merge) 21
    ⟨rfl, rfl, rfl, rfl, List.mem_cons_self .., ⟨_, rfl, rfl⟩⟩
    ⟨(by intro h; cases h), rfl, (by intro h; cases h), rfl⟩ rfl
    (Nat.le_trans early (by decide : 17 ≤ 22))
  have stop := WorkStop.appendStopFrame .restartsWorkerProgressOnHeartbeat (heartbeatFaultPrefix merge)
    (heartbeatCanStop true merge) (heartbeatCanAnswer true merge) (Nat.le_succ_of_le early)
  have beat := (heartbeat (s := dueSample merge) (limits := {}) rfl rfl rfl).2
  have beatState := Contracts.Proofs.R12b2.appendNativeState (meteredFault merge) beat
    (Or.inr (Or.inl True.intro)) early
  have beatSender := Contracts.Proofs.R12b2.appendNativeSender (meteredFault merge) beat
    (Or.inr (Or.inl True.intro)) early
  exact ⟨exit.1.trans (stop.1.trans beatState), exit.2.trans (stop.2.trans beatSender)⟩

theorem heartbeatSharedCut (merge : OpaqueMerge.State) {n : Nat} (early : n ≤ 17) :
    (heartbeatOriginalSettledPrefix merge).state n = (heartbeatFaultSettledPrefix merge).state n ∧
    (heartbeatOriginalSettledPrefix merge).sender n = (heartbeatFaultSettledPrefix merge).sender n := by
  obtain ⟨good, sendGood⟩ := originalHeartbeatFrame merge early
  obtain ⟨bad, sendBad⟩ := faultHeartbeatFrame merge early
  exact ⟨good.trans bad.symm, sendGood.trans sendBad.symm⟩

#print axioms heartbeatSharedCut

#print axioms heartbeatOriginalPrefix
#print axioms heartbeatFaultPrefix
#print axioms heartbeatOriginalRetiredPrefix
#print axioms heartbeatFaultRetiredPrefix
#print axioms heartbeatOriginalSettledPrefix
#print axioms heartbeatFaultSettledPrefix

end Engine.V7.Proofs.R12b2.WorkerClockControls

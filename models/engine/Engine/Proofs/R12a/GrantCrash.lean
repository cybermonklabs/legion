import Engine.Proofs.R12a.StartFair

namespace Engine.V7.Contracts.Proofs.R12a.StartFork

open Engine.V6 TimedFleet FairContinuation

private def sampleBeforeReboot (n : Nat) : Nat := if n ≤ 4 then n else n - 1

/-- Keep every original edge, adding one composed reboot edge after the
   durable grant has been written and before either launch arm runs. -/
private def insertReboot {rules : Rules} {length : Nat} (p : Prefix rules length) (afterGrant : 4 ≤ length)
    (reboot : ComposedStep rules (p.state 4) (p.sender 4) .daemon
      (.fleet (.base (.engine (.engine .reboot)))) none (p.state 4) (p.sender 4)) : Prefix rules (length + 1) where
  state n := p.state (sampleBeforeReboot n)
  sender n := p.sender (sampleBeforeReboot n)
  owner n := if n = 4 then .daemon else p.owner (sampleBeforeReboot n)
  event n := if n = 4 then .fleet (.base (.engine (.engine .reboot))) else p.event (sampleBeforeReboot n)
  senderEvent n := if n = 4 then none else p.senderEvent (sampleBeforeReboot n)
  valid n within := by
    by_cases early : n < 4
    · simpa only [sampleBeforeReboot, show n ≤ 4 by omega, show n + 1 ≤ 4 by omega,
        show n ≠ 4 by omega, ite_true, ite_false] using p.valid n (by omega)
    by_cases rebootNow : n = 4
    · subst n
      exact reboot
    have past : 4 < n := by omega
    simpa only [sampleBeforeReboot, rebootNow, show ¬ n ≤ 4 by omega, show ¬ n + 1 ≤ 4 by omega,
      ite_false, show n + 1 - 1 = (n - 1) + 1 by omega] using p.valid (n - 1) (by omega)

noncomputable def recoveringCrashPrefix (merge : OpaqueMerge.State) : Prefix Original 20 :=
  insertReboot (recoveringPrefix merge) (by decide)
    ⟨rebootPreservesGrant merge Original rfl, rfl, Or.inr (Or.inl trivial)⟩

noncomputable def missedCrashPrefix (merge : OpaqueMerge.State) : Prefix fault 17 :=
  insertReboot (missedPrefix merge) (by decide)
    ⟨rebootPreservesGrant merge fault rfl, rfl, Or.inr (Or.inl trivial)⟩

noncomputable def recoveringCrashRun (merge : OpaqueMerge.State) : Runner Original :=
  (recoveringCrashPrefix merge).join (recoveringTail merge) rfl rfl rfl

noncomputable def missedCrashRun (merge : OpaqueMerge.State) : Runner fault :=
  (missedCrashPrefix merge).join (missedTail merge) rfl rfl rfl

#print axioms recoveringCrashRun
#print axioms missedCrashRun

theorem recoveringCrashTemporal (merge : OpaqueMerge.State) : Temporal (recoveringCrashRun merge) := by
  apply (recoveringCrashPrefix merge).temporalJoin (recoveringTail merge) rfl rfl rfl ?_
    (recoveringTailTemporal merge)
  intro n _ episode active _
  exact (recoveringNeverReleasing merge (sampleBeforeReboot n) episode active).elim

theorem missedCrashTemporal (merge : OpaqueMerge.State) : Temporal (missedCrashRun merge) := by
  apply (missedCrashPrefix merge).temporalJoin (missedTail merge) rfl rfl rfl ?_
    (missedTailTemporal merge)
  intro n _ episode active _
  exact (missedNeverReleasing merge (sampleBeforeReboot n) episode active).elim

private def GrantCrashAt {rules : Rules} (r : Runner rules) (b : Boundary) : Prop :=
  Seen r 4 (.base (.engine (.engine .reboot))) ∧
    startSlot ∈ (fleet (r.state 4)).occupied ∧ startSlot.route = .needsGrant ∧
    OfferedStart r b 4 startSlot.key ∧
    ∃ grant, (fleet (r.state 4)).grantReplies startSlot.id = some (.committed grant)

theorem recoveringCrashTrigger (merge : OpaqueMerge.State) (b : Boundary) :
    GrantCrashAt (recoveringCrashRun merge) b :=
  ⟨rfl, List.mem_cons_self .., rfl, recoveringOffered merge b, _, rfl⟩

theorem missedCrashTrigger (merge : OpaqueMerge.State) (b : Boundary) :
    GrantCrashAt (missedCrashRun merge) b :=
  ⟨rfl, List.mem_cons_self .., rfl, missedOffered merge b, _, rfl⟩

#print axioms recoveringCrashTemporal
#print axioms missedCrashTemporal
#print axioms recoveringCrashTrigger
#print axioms missedCrashTrigger

private theorem missedCrashFrame (merge : OpaqueMerge.State) (n : Nat) (after : 4 ≤ n) :
    ∃ clock, (missedCrashRun merge).state n = idleAt merge clock := by
  by_cases early : n ≤ 17
  · have atLeast : 4 ≤ sampleBeforeReboot n := by
      unfold sampleBeforeReboot
      split <;> omega
    have atMost : sampleBeforeReboot n ≤ 16 := by
      unfold sampleBeforeReboot
      split <;> omega
    obtain ⟨clock, old⟩ := missedClockFrame merge (sampleBeforeReboot n) atLeast
    have beforeOriginal :=
      (((missedPrefix merge).joinBefore (missedTail merge) rfl rfl rfl).1 _ atMost).1
    have beforeReboot :=
      (((missedCrashPrefix merge).joinBefore (missedTail merge) rfl rfl rfl).1 n early).1
    exact ⟨clock, beforeReboot.trans (beforeOriginal.symm.trans old)⟩
  · have index : n = 17 + (n - 17) := by omega
    rw [index]
    exact ⟨4 + (n - 17) / 2, by simp [missedCrashRun, missedTail]⟩

theorem recoveringCrashOutcome (merge : OpaqueMerge.State) (b : Boundary) :
    SentArchitect (recoveringCrashRun merge) b 4 key := by
  refine ⟨5, by decide, 3, ⟨key, .architect, 1⟩, rfl, rfl,
    ⟨⟨rfl, rfl, rfl⟩, Or.inl ⟨rfl, recoveringOffered merge b⟩⟩,
    6, by decide, rfl, rfl, rfl⟩

theorem missedCrashOutcome (merge : OpaqueMerge.State) (b : Boundary) :
    MissedOwedStart (missedCrashRun merge) b 4 key :=
  missedOutcomeOfFrame merge b rfl (missedCrashFrame merge)

theorem missedCrashBreaksR9A (merge : OpaqueMerge.State) (b : Boundary) : ¬ r9A (missedCrashRun merge) b :=
  missedBreaksR9AOfFrame merge b rfl (missedCrashFrame merge)

theorem crashPrefixMatches (merge : OpaqueMerge.State) :
    (∀ n ≤ 4, (recoveringCrashRun merge).state n = (missedCrashRun merge).state n ∧
      (recoveringCrashRun merge).sender n = (missedCrashRun merge).sender n) ∧
    (∀ n < 4, (recoveringCrashRun merge).owner n = (missedCrashRun merge).owner n ∧
      (recoveringCrashRun merge).event n = (missedCrashRun merge).event n ∧
      (recoveringCrashRun merge).senderEvent n = (missedCrashRun merge).senderEvent n) := by
  constructor
  · intro n before
    rcases n with _ | _ | _ | _ | _ | n <;> first | exact ⟨rfl, rfl⟩ | omega
  · intro n before
    rcases n with _ | _ | _ | _ | n <;> first | exact ⟨rfl, rfl, rfl⟩ | omega

#print axioms recoveringCrashOutcome
#print axioms missedCrashOutcome
#print axioms missedCrashBreaksR9A
#print axioms crashPrefixMatches

private def delayScript (script : Nat → Option Input) (n : Nat) : Option Input :=
  if n = 4 then none else script (sampleBeforeReboot n)

private def afterInsertedReboot (n : Nat) : Nat := if n < 4 then n else n + 1

private theorem delayScriptAtOwnSample (script : Nat → Option Input) (n : Nat) :
    delayScript script (afterInsertedReboot n) = script n := by
  by_cases early : n < 4
  · simp [delayScript, afterInsertedReboot, sampleBeforeReboot, early,
      show n ≠ 4 by omega, show n ≤ 4 by omega]
  · simp [delayScript, afterInsertedReboot, sampleBeforeReboot, early,
      show n + 1 ≠ 4 by omega, show ¬ n + 1 ≤ 4 by omega]

private theorem liftSampleOrder {old n : Nat} (ordinary : n ≠ 4) (atMost : old ≤ sampleBeforeReboot n) :
    afterInsertedReboot old ≤ n := by
  unfold afterInsertedReboot
  unfold sampleBeforeReboot at atMost
  split <;> split at atMost <;> omega

private theorem delayWirePoint {script : Nat → Option Input} {n part event tag}
    (ordinary : n ≠ 4) (point : FiniteInputs.WirePoint script (sampleBeforeReboot n) part event tag) :
    FiniteInputs.WirePoint (delayScript script) n part event tag := by
  have atN : delayScript script n = script (sampleBeforeReboot n) := by
    simp only [delayScript, ordinary, ite_false]
  refine {
    intake := by simpa only [atN] using point.intake
    raw := by simpa only [atN] using point.raw
    ready := by simpa only [atN] using point.ready
    stop := by simpa only [atN] using point.stop
    connected := ?_
    noPerson := point.noPerson
    noBegin := point.noBegin
    releaseEnd := by simpa only [atN] using point.releaseEnd
    workLoss := by simpa only [atN] using point.workLoss
    disconnect := by simpa only [atN] using point.disconnect
    agent := by simpa only [atN] using point.agent
    arrival := by simpa only [atN] using point.arrival
    replyLoss := by simpa only [atN] using point.replyLoss
    silence := by simpa only [atN] using point.silence
    controller := by simpa only [atN] using point.controller
    dispatch := by simpa only [atN] using point.dispatch }
  intro id seen
  obtain ⟨sample, earlier, ready⟩ := point.connected id seen
  exact ⟨afterInsertedReboot sample, liftSampleOrder ordinary earlier,
    (delayScriptAtOwnSample script sample).trans ready⟩

private theorem rebootWirePoint (script : Nat → Option Input) :
    FiniteInputs.WirePoint (delayScript script) 4 .daemon (.fleet (.base (.engine (.engine .reboot)))) none := by
  constructor <;> simp [delayScript, nativeInputAt, timedEvent, RuleRunner.Event.capturedFleet]

private def crashMissedTakes (n : Nat) : Bool :=
  if n = 4 then true else missedTakes (sampleBeforeReboot n)

def recoveringCrashInput : InputTrace := FiniteInputs.input (delayScript recoveryScript) {}
def missedCrashInput : InputTrace := sampleScript (delayScript recoveryScript) crashMissedTakes {}

private theorem crashKeepsMandatory (n : Nat) (entry : Input)
    (listed : delayScript recoveryScript n = some entry) (mandatory : ¬ ResponseInput entry) :
    crashMissedTakes n = true := by
  by_cases here : n = 4
  · simp [crashMissedTakes, here]
  · have old : recoveryScript (sampleBeforeReboot n) = some entry := by
      simpa only [delayScript, here, ite_false] using listed
    simpa only [crashMissedTakes, here, ite_false] using keepsMandatory _ entry old mandatory

theorem crashMatchedArrivals : MatchedArrivals recoveringCrashInput missedCrashInput 4 true := by
  apply sampleScriptMatches
  · intro n early
    simp [crashMissedTakes, sampleBeforeReboot, early, missedTakes,
      show n ≠ 6 by omega, show n ≠ 10 by omega, show n ≠ 17 by omega]
  · intro n entry listed mandatory
    exact (crashKeepsMandatory n entry listed mandatory).symm

#print axioms crashMatchedArrivals

private theorem shiftedLabels {rules : Rules} {length : Nat} (p : Prefix rules length)
    (afterGrant : 4 < length)
    (reboot : ComposedStep rules (p.state 4) (p.sender 4) .daemon
      (.fleet (.base (.engine (.engine .reboot)))) none (p.state 4) (p.sender 4))
    (tail : Runner rules) (uniform : tail.originalUntil = 0)
    (oldState : tail.state 0 = p.state length) (oldSender : tail.sender 0 = p.sender length)
    (newState : tail.state 0 = (insertReboot p (Nat.le_of_lt afterGrant) reboot).state (length + 1))
    (newSender : tail.sender 0 = (insertReboot p (Nat.le_of_lt afterGrant) reboot).sender (length + 1))
    (n : Nat) (ordinary : n ≠ 4) :
    let old := p.join tail uniform oldState oldSender
    let shifted := (insertReboot p (Nat.le_of_lt afterGrant) reboot).join tail uniform newState newSender
    shifted.owner n = old.owner (sampleBeforeReboot n) ∧
      shifted.event n = old.event (sampleBeforeReboot n) ∧
      shifted.senderEvent n = old.senderEvent (sampleBeforeReboot n) := by
  dsimp only
  by_cases early : n < length + 1
  · have earlier : sampleBeforeReboot n < length := by unfold sampleBeforeReboot; split <;> omega
    obtain ⟨lp, le, ls⟩ :=
      ((insertReboot p (Nat.le_of_lt afterGrant) reboot).joinBefore tail uniform newState newSender).2 n early
    obtain ⟨rp, re, rs⟩ := (p.joinBefore tail uniform oldState oldSender).2 _ earlier
    rw [lp, le, ls, rp, re, rs]
    simp only [insertReboot, ordinary, ite_false, and_self]
  · let k := n - (length + 1)
    have here : n = length + 1 + k := by dsimp [k]; omega
    have oldHere : sampleBeforeReboot (length + 1 + k) = length + k := by
      unfold sampleBeforeReboot
      split <;> omega
    rw [here, oldHere]
    simp

private theorem recoveringCrashLabels (merge : OpaqueMerge.State) (n : Nat) (ordinary : n ≠ 4) :
    (recoveringCrashRun merge).owner n = (recoveringRun merge).owner (sampleBeforeReboot n) ∧
    (recoveringCrashRun merge).event n = (recoveringRun merge).event (sampleBeforeReboot n) ∧
    (recoveringCrashRun merge).senderEvent n = (recoveringRun merge).senderEvent (sampleBeforeReboot n) :=
  shiftedLabels (recoveringPrefix merge) (by decide)
    ⟨rebootPreservesGrant merge Original rfl, rfl, Or.inr (Or.inl trivial)⟩
    (recoveringTail merge) rfl rfl rfl rfl rfl n ordinary

private theorem missedCrashLabels (merge : OpaqueMerge.State) (n : Nat) (ordinary : n ≠ 4) :
    (missedCrashRun merge).owner n = (missedRun merge).owner (sampleBeforeReboot n) ∧
    (missedCrashRun merge).event n = (missedRun merge).event (sampleBeforeReboot n) ∧
    (missedCrashRun merge).senderEvent n = (missedRun merge).senderEvent (sampleBeforeReboot n) :=
  shiftedLabels (missedPrefix merge) (by decide)
    ⟨rebootPreservesGrant merge fault rfl, rfl, Or.inr (Or.inl trivial)⟩
    (missedTail merge) rfl rfl rfl rfl rfl n ordinary

theorem recoveringCrashFits (merge : OpaqueMerge.State) : FitsInputs (recoveringCrashRun merge) recoveringCrashInput := by
  apply FiniteInputs.wireFits _ _ _ rfl
  intro n
  by_cases here : n = 4
  · subst n
    exact rebootWirePoint recoveryScript
  · obtain ⟨part, event, tag⟩ := recoveringCrashLabels merge n here
    rw [part, event, tag]
    exact delayWirePoint here (recoveringWirePoint merge _)

private theorem crashMask :
    (fun n => if crashMissedTakes n then delayScript recoveryScript n else none) = delayScript missedAt := by
  funext n
  by_cases here : n = 4
  · simp [crashMissedTakes, delayScript, here]
  · simp only [crashMissedTakes, delayScript, here, ite_false, missedAt]

theorem missedCrashFits (merge : OpaqueMerge.State) : FitsInputs (missedCrashRun merge) missedCrashInput := by
  apply FiniteInputs.maskedWireFits _ _ _ _ rfl crashKeepsMandatory
  intro n
  rw [crashMask]
  by_cases here : n = 4
  · subst n
    exact rebootWirePoint missedAt
  · obtain ⟨part, event, tag⟩ := missedCrashLabels merge n here
    rw [part, event, tag]
    exact delayWirePoint here (missedWirePoint merge _)

#print axioms recoveringCrashFits
#print axioms missedCrashFits

private theorem readsOld {script : Nat → Option Input} {n : Nat} {entry : Input}
    (arrived : delayScript script n = some entry) :
    script (sampleBeforeReboot n) = some entry ∧ afterInsertedReboot (sampleBeforeReboot n) = n := by
  unfold delayScript at arrived
  split at arrived
  · cases arrived
  · rename_i ordinary
    refine ⟨arrived, ?_⟩
    by_cases early : n < 4
    · rw [sampleBeforeReboot, ite_eq_left (Nat.le_of_lt early), afterInsertedReboot, ite_eq_left early]
    · rw [sampleBeforeReboot, ite_eq_right (show ¬ n ≤ 4 by omega),
        afterInsertedReboot, ite_eq_right (show ¬ n - 1 < 4 by omega)]
      omega

private theorem recoveringCrashAt (n : Nat) : recoveringCrashInput.at n = delayScript recoveryScript n :=
  FiniteInputs.atInput _ _ _

private theorem missedCrashAt (n : Nat) : missedCrashInput.at n = delayScript missedAt n :=
  (atSampleScript _ _ _ _).trans (congrFun crashMask n)

private theorem missedReadOld {n : Nat} {entry : Input} (arrived : missedCrashInput.at n = some entry) :
    recoveryScript (sampleBeforeReboot n) = some entry ∧ afterInsertedReboot (sampleBeforeReboot n) = n := by
  obtain ⟨old, index⟩ := readsOld ((missedCrashAt n).symm.trans arrived)
  unfold missedAt at old
  split at old
  · exact ⟨old, index⟩
  · cases old

private theorem crashReadyIndex {n id : Nat} (arrived : recoveringCrashInput.at n = some (.ready id)) :
    n = 7 ∧ id = 3 := by
  obtain ⟨old, index⟩ := readsOld ((recoveringCrashAt n).symm.trans arrived)
  obtain ⟨ready, id⟩ := recoveryReadyIndex old
  rw [ready] at index
  exact ⟨index.symm, id⟩

private theorem crashStopIndex {n : Nat} {stop : StopReceipt} (arrived : recoveringCrashInput.at n = some (.stopFeed stop)) :
    n = 11 ∧ recoveryScript 10 = some (.stopFeed stop) := by
  obtain ⟨old, index⟩ := readsOld ((recoveringCrashAt n).symm.trans arrived)
  have stopped := (recoveryStopIndex old).1
  rw [stopped] at index old
  exact ⟨index.symm, old⟩

private theorem crashReplyIndex {n : Nat} {req : RuleRunner.RequestRef}
    (old : recoveryScript (sampleBeforeReboot n) = some (.senderAccepted req))
    (shifted : afterInsertedReboot (sampleBeforeReboot n) = n) :
    (n = 15 ∧ req = .grant 3) ∨ (n = 18 ∧ req = .terminal 2) := by
  rcases recoveryReplyIndex old with ⟨atGrant, rfl⟩ | ⟨atTerminal, rfl⟩
  · rw [atGrant] at shifted; exact Or.inl ⟨shifted.symm, rfl⟩
  · rw [atTerminal] at shifted; exact Or.inr ⟨shifted.symm, rfl⟩

theorem recoveringCrashCausal (merge : OpaqueMerge.State) : CausalInputs (recoveringCrashRun merge) recoveringCrashInput := by
  have fit := recoveringCrashFits merge
  refine ⟨fit, ?_, ?_, ?_⟩
  · intro n id received
    obtain ⟨rfl, rfl⟩ := crashReadyIndex ((fit.2.1 n id).mpr received)
    exact ⟨6, by decide, key, rfl, rfl, rfl⟩
  · intro n stop received
    obtain ⟨rfl, old⟩ := crashStopIndex ((fit.2.2.1 n stop).mpr received)
    cases old
    exact ⟨10, by decide, rfl, issue, issue.withStop key (.architect 0),
      rfl, rfl, rfl, (by intro impossible; cases impossible), rfl, rfl⟩
  · intro n req arrived
    obtain ⟨old, shifted⟩ := readsOld ((recoveringCrashAt n).symm.trans arrived)
    rcases crashReplyIndex old shifted with ⟨rfl, rfl⟩ | ⟨rfl, rfl⟩
    · exact ⟨4, by decide, by intro absent; cases absent⟩
    · exact ⟨11, by decide, by intro absent; cases absent⟩

theorem missedCrashCausal (merge : OpaqueMerge.State) : CausalInputs (missedCrashRun merge) missedCrashInput := by
  have fit := missedCrashFits merge
  refine ⟨fit, ?_, ?_, ?_⟩
  · intro n id received
    have arrived := (fit.2.1 n id).mpr received
    obtain ⟨old, shifted⟩ := missedReadOld arrived
    obtain ⟨six, rfl⟩ := recoveryReadyIndex old
    rw [six] at shifted
    have seven : n = 7 := shifted.symm
    subst n
    cases arrived
  · intro n stop received
    have arrived := (fit.2.2.1 n stop).mpr received
    obtain ⟨old, shifted⟩ := missedReadOld arrived
    rw [(recoveryStopIndex old).1] at shifted
    have eleven : n = 11 := shifted.symm
    subst n
    cases arrived
  · intro n req arrived
    obtain ⟨old, shifted⟩ := missedReadOld arrived
    rcases crashReplyIndex old shifted with ⟨rfl, rfl⟩ | ⟨rfl, rfl⟩
    · exact ⟨4, by decide, by intro absent; cases absent⟩
    · cases arrived

#print axioms recoveringCrashCausal
#print axioms missedCrashCausal

private theorem crashBack {n : Nat} {entry : Input} (arrived : missedCrashInput.at n = some entry) :
    recoveringCrashInput.at n = missedCrashInput.at n := by
  have ordinary : n ≠ 4 := by
    intro here
    subst n
    cases arrived
  have old := (missedReadOld arrived).1
  rw [recoveringCrashAt, arrived]
  simpa only [delayScript, ordinary, ite_false] using old

private theorem noCrashSend (merge : OpaqueMerge.State) {n id : Nat} {k : EscalationKey}
    (sent : StartSent (missedCrashRun merge) n id k) : False := by
  have receipt := sent.2.1
  by_cases after : 4 ≤ n + 1
  · obtain ⟨_, frame⟩ := missedCrashFrame merge (n + 1) after
    rw [frame] at receipt
    cases receipt
  · rcases n with _ | _ | _ | n
    all_goals first | cases receipt | omega

private theorem noCrashStop (merge : OpaqueMerge.State) {n : Nat} {stop : StopReceipt}
    (listed : recoveryScript 10 = some (.stopFeed stop)) (recorded : NewStop (missedCrashRun merge) n stop) :
    False := by
  cases listed
  obtain ⟨_, _, row, _, found, _, _, stopped, _⟩ := recorded
  by_cases after : 4 ≤ n + 1
  · obtain ⟨_, frame⟩ := missedCrashFrame merge (n + 1) after
    rw [frame] at found
    cases Option.some.inj (show some issue = some row from found)
    cases stopped
  · rcases n with _ | _ | _ | n
    all_goals first | omega | (cases Option.some.inj found; cases stopped)

private theorem noCrashTerminalReply (merge : OpaqueMerge.State) (n : Nat) :
    RuleRunner.DurableReply ((missedCrashRun merge).state n) (.terminal 2) = none := by
  by_cases after : 4 ≤ n
  · obtain ⟨_, frame⟩ := missedCrashFrame merge n after
    rw [frame]
    rfl
  · rcases n with _ | _ | _ | _ | n <;> first | rfl | omega

theorem crashCausalArrivals (merge : OpaqueMerge.State) :
    CausalArrivals (recoveringCrashRun merge) (missedCrashRun merge) recoveringCrashInput missedCrashInput := by
  refine ⟨?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_⟩
  · rintro n id _ ⟨m, _, k, sent⟩
    exact (noCrashSend merge sent).elim
  · exact fun _ _ arrived _ => crashBack arrived
  · rintro n req arrived ⟨m, _, recorded⟩
    obtain ⟨old, shifted⟩ := readsOld ((recoveringCrashAt n).symm.trans arrived)
    rcases crashReplyIndex old shifted with ⟨rfl, rfl⟩ | ⟨rfl, rfl⟩
    · rfl
    · exact (recorded (noCrashTerminalReply merge m)).elim
  · exact fun _ _ arrived _ => crashBack arrived
  · rintro n stop arrived ⟨m, _, recorded⟩
    exact (noCrashStop merge (crashStopIndex arrived).2 recorded).elim
  · exact fun _ _ arrived _ => crashBack arrived
  · exact fun n _ _ arrived _ => (recoveryNoDuty (readsOld ((recoveringCrashAt n).symm.trans arrived)).1).elim
  · exact fun _ _ _ arrived _ => crashBack arrived

theorem grantCrashOfR9A (original : R9A) : r12_01_grantCrash := by
  let merge := OpaqueMerge.initial ⟨⟨0⟩, ⟨0⟩⟩ ⟨⟨0⟩, []⟩
  let good := recoveringCrashRun merge
  let bad := missedCrashRun merge
  let g := project good recoveringCrashInput
  let b := project bad missedCrashInput
  have bootGood : Boots good := recoveringBoots merge
  have bootBad : Boots bad := missedBoots merge
  have causalGood := recoveringCrashCausal merge
  have fairGood := recoveringCrashTemporal merge
  have same := crashPrefixMatches merge
  unfold r12_01_grantCrash ExactControl
  exact ⟨onlySkippedRecovery, certifiedLaunchOfR9A original, good, bad, recoveringCrashInput, missedCrashInput, 4, startSlot,
    bootGood, bootBad, causalGood, missedCrashCausal merge, rfl, crashMatchedArrivals, crashCausalArrivals merge,
    same.1, same.2, fairGood, missedCrashTemporal merge, recoveringCrashTrigger merge g,
    missedCrashTrigger merge b, recoveringCrashOutcome merge g, missedCrashOutcome merge b,
    (original good recoveringCrashInput bootGood causalGood fairGood).1, missedCrashBreaksR9A merge b⟩

#print axioms crashCausalArrivals
#print axioms grantCrashOfR9A

theorem row01OfR9A (original : R9A) : R9A ∧ r12_01_startOwed ∧ r12_01_grantCrash :=
  ⟨original, startOwedOfR9A original, grantCrashOfR9A original⟩

#print axioms row01OfR9A

end Engine.V7.Contracts.Proofs.R12a.StartFork

import Engine.Proofs.R9BControl.QuietOffers
import Engine.Proofs.R9.LateDrainGrantPrefix
import Engine.Proofs.FairContinuation.Script

namespace Engine.V7.Contracts.Proofs.R9

open Engine.V6 TimedFleet
open FairContinuation R9BControl

private def entries : Nat → Option Input
  | 0 => some (.dispatch (.base (.engine (.engine (.create 0)))))
  | 1 => some (.eligibility RuleRunner.grantLaunchVerdict)
  | 9 => some (.senderAccepted (.grant 3))
  | _ => none

def frozenLateInputs : InputTrace := sampleScript entries (fun _ => true) {}

private def prefixOwner (n : Nat) : Part :=
  if n < 8 then growingPrefixOwner n else if n = 8 then .dispatch else .daemon
private def prefixEvent (n : Nat) : RuleRunner.Event :=
  if n < 8 then growingPrefixEvent n else
    if n = 8 then .sender (.offer (.grant 3)) else
    if n = 9 then .sender (.arrive (.grant 3)) else .sender (.receive (.grant 3))
private def prefixSender (n : Nat) : Option RuleRunner.SenderAction :=
  if n < 8 then none else
    if n = 8 then some (.offer (.grant 3)) else
    if n = 9 then some (.arrive (.grant 3)) else some (.receive (.grant 3))

private structure FitsSample (n : Nat) (owner : Part) (event : RuleRunner.Event)
    (sender : Option RuleRunner.SenderAction) : Prop where
  native : ∀ item, nativeInputAt event = some item → entries n = some item
  nativeConverse : ∀ item, item.isNativeIntake → entries n = some item → nativeInputAt event = some item
  noReady : ∀ id, entries n ≠ some (.ready id) ∧ event ≠ .ingress (.ready id)
  noStop : ∀ stop, entries n ≠ some (.stopFeed stop) ∧ event ≠ .ingress (.stopFeed stop)
  noConnected : ∀ id, timedEvent event ≠ some (.connected id)
  noAnswer : ∀ id, timedEvent event ≠ some (.base (.engine (.engine (.answerAsk id))))
  noBeginRelease : ∀ episode, timedEvent event ≠ some (.beginRelease episode)
  noEndRelease : ∀ episode, entries n ≠ some (.releaseEnd episode) ∧ event ≠ .releaseEndInput episode
  noWireLoss : ∀ id, event ≠ .request (.lose id)
  noDisconnect : event ≠ .gap .disconnect
  noAgent : owner ≠ .agent
  arrive : ∀ request, sender = some (.arrive request) → entries n = some (.senderAccepted request)
  noLoss : ∀ request, sender ≠ some (.lose request)
  noSilence : ∀ request, sender ≠ some (.silence request)
  noController : owner ≠ .controller
  command : ∀ action, owner = .dispatch → timedEvent event = some action → DispatchCommand action →
    entries n = some (.dispatch action)

private theorem prefixFitsSample (n : Nat) (before : n < 11) :
    FitsSample n (prefixOwner n) (prefixEvent n) (prefixSender n) := by
  rcases n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | later
  all_goals try omega
  all_goals constructor <;> simp [entries, prefixOwner, prefixEvent, prefixSender, growingPrefixOwner,
    growingPrefixEvent, RuleRunner.grantLaunchOwner, RuleRunner.grantLaunchEvent, nativeInputAt,
    Input.isNativeIntake, DispatchCommand, timedEvent, RuleRunner.Event.capturedFleet,
    NativeDuties.Event.timedEvent, RuleRunner.EligibilityVerdict.event]
  all_goals first
  | (intro item native same; subst item; exact native)
  | (intro _ impossible; cases impossible)
  | (intro impossible; exact impossible)

private theorem tailFitsSample (merge : OpaqueMerge.State) (sender : RuleRunner.SenderState) (k : Nat) :
    let r := growingLateTail merge sender
    FitsSample (11 + k) (r.owner k) (r.event k) (r.senderEvent k) := by
  obtain ⟨owner, noSender, step⟩ := growingLateTailEventCases merge sender k
  dsimp only
  have empty : entries (11 + k) = none := by
    have hn : 11 + k ≠ 0 ∧ 11 + k ≠ 1 ∧ 11 + k ≠ 9 := by omega
    unfold entries
    split <;> simp_all
  rcases owner with dispatch | daemon <;> rcases step with ⟨key, subject, value, owed, check⟩ | ⟨duty, accepted, carry⟩ | tick
  all_goals
    constructor <;> simp [*, nativeInputAt, timedEvent, RuleRunner.Event.capturedFleet,
      NativeDuties.Event.timedEvent, DispatchCommand]

private theorem causalOfSamples {rules : Rules} (r : Runner rules) (merge : OpaqueMerge.State)
    (start : r.state 0 = RuleRunner.grantLaunchState merge 0) (startSender : r.sender 0 = {})
    (durable : RuleRunner.DurableReply (r.state 9) (.grant 3) ≠ none)
    (audit : ∀ n, FitsSample n (r.owner n) (r.event n) (r.senderEvent n)) :
    Boots r ∧ CausalInputs r frozenLateInputs := by
  have entry (n : Nat) : frozenLateInputs.at n = entries n := by simp [frozenLateInputs]
  refine ⟨?_, ⟨?_, ?_, ?_, ?_⟩⟩
  · unfold Boots
    rw [start, startSender]
    exact ⟨⟨_, _, _, rfl⟩, ⟨_, rfl⟩, (by intro c absent; cases absent), (by intro c absent; cases absent), rfl, rfl⟩
  · refine ⟨⟨?_, ?_⟩, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_,
      sampleScriptDelivers (by intros; rfl), sampleScriptListed, sampleScriptOrdered, ?_⟩
    · intro n item eventFound
      rw [entry]
      exact (audit n).native item eventFound
    · intro n item native itemFound
      rw [entry] at itemFound
      exact (audit n).nativeConverse item native itemFound
    · intro n id
      rw [entry]
      exact ⟨fun h => ((audit n).noReady id).1 h |>.elim, fun h => ((audit n).noReady id).2 h |>.elim⟩
    · intro n stop
      rw [entry]
      exact ⟨fun h => ((audit n).noStop stop).1 h |>.elim, fun h => ((audit n).noStop stop).2 h |>.elim⟩
    · intro n id seen
      exact ((audit n).noConnected id seen).elim
    · intro n ask seen
      exact ((audit n).noAnswer ask seen).elim
    · intro n episode seen
      exact ((audit n).noBeginRelease episode seen).elim
    · intro n episode
      rw [entry]
      exact ⟨fun h => ((audit n).noEndRelease episode).1 h |>.elim, fun h => ((audit n).noEndRelease episode).2 h |>.elim⟩
    · intro n id seen
      exact ((audit n).noWireLoss id seen).elim
    · intro n seen
      exact ((audit n).noDisconnect seen).elim
    · intro n e _ owner _
      exact ((audit n).noAgent owner).elim
    · intro n req arrival
      rw [entry]
      exact (audit n).arrive req arrival
    · intro n req lost
      exact ((audit n).noLoss req lost).elim
    · intro n req missed
      exact ((audit n).noSilence req missed).elim
    · intro n e owner _
      exact ((audit n).noController owner).elim
    · intro n e owner seen command
      rw [entry]
      exact (audit n).command e owner seen command
    · rw [start]
      rfl
  · intro n id received
    exact ((audit n).noReady id).2 received |>.elim
  · intro n stop received
    exact ((audit n).noStop stop).2 received |>.elim
  · intro n req received
    rw [entry] at received
    have identity : n = 9 ∧ req = .grant 3 := by
      unfold entries at received
      split at received <;> try cases received
      exact ⟨rfl, rfl⟩
    obtain ⟨rfl, rfl⟩ := identity
    exact ⟨9, Nat.le_refl _, durable⟩

private theorem fixedTailFitsSample (merge : OpaqueMerge.State) (sender : RuleRunner.SenderState) (k : Nat) :
    let r := fixedLateTail merge sender
    FitsSample (11 + k) (r.owner k) (r.event k) (r.senderEvent k) := by
  have empty : entries (11 + k) = none := by
    have hn : 11 + k ≠ 0 ∧ 11 + k ≠ 1 ∧ 11 + k ≠ 9 := by omega
    unfold entries
    split <;> simp_all
  have atFirst : entries 11 = none := rfl
  by_cases first : k = 0 <;>
    constructor <;> simp [fixedLateTail, *, nativeInputAt, timedEvent,
      RuleRunner.Event.capturedFleet, DispatchCommand]

private theorem joinedCausal {rules : Rules} (merge : OpaqueMerge.State) (p : Prefix rules 11) (tail : Runner rules)
    (uniform : tail.originalUntil = 0) (joinState : tail.state 0 = p.state 11) (joinSender : tail.sender 0 = p.sender 11)
    (boot : p.state 0 = RuleRunner.grantLaunchState merge 0) (bootSender : p.sender 0 = {})
    (owner : ∀ n, p.owner n = prefixOwner n) (event : ∀ n, p.event n = prefixEvent n)
    (sends : ∀ n, p.senderEvent n = prefixSender n) (durable : RuleRunner.DurableReply (p.state 9) (.grant 3) ≠ none)
    (suffix : ∀ k, FitsSample (11 + k) (tail.owner k) (tail.event k) (tail.senderEvent k)) :
    Boots (p.join tail uniform joinState joinSender) ∧ CausalInputs (p.join tail uniform joinState joinSender) frozenLateInputs := by
  let r := p.join tail uniform joinState joinSender
  have beforeJoin := p.joinBefore tail uniform joinState joinSender
  have receipt : RuleRunner.DurableReply (r.state 9) (.grant 3) ≠ none := by
    rw [(beforeJoin.1 9 (by decide)).1]
    exact durable
  refine causalOfSamples r merge ((beforeJoin.1 0 (by decide)).1.trans boot)
    ((beforeJoin.1 0 (by decide)).2.trans bootSender) receipt ?_
  intro n
  by_cases early : n < 11
  · obtain ⟨who, label, send⟩ := beforeJoin.2 n early
    rw [who, label, send, owner, event, sends]
    exact prefixFitsSample n early
  · obtain ⟨k, rfl⟩ := Nat.exists_eq_add_of_le (Nat.ge_of_not_lt early)
    simpa only [r, Prefix.joinOwnerAtTail, Prefix.joinEventAtTail, Prefix.joinSenderEventAtTail] using suffix k

/-- The only inputs on either tape are creation, eligibility, and the real
grant reply. The late checks and Original's conclusion are internal. -/
theorem growingLateBootedCausal (merge : OpaqueMerge.State) :
    ∃ r : Runner growing, ∃ sender : RuleRunner.SenderState,
      Boots r ∧ CausalInputs r frozenLateInputs ∧
      (∀ n, r.state (11 + n) = (growingLateTail merge sender).state n ∧
        r.event (11 + n) = (growingLateTail merge sender).event n) ∧
      sender.reply (.grant 3) ≠ none ∧
      ∀ req, sender.offered req = none ∧ sender.arrived req = none ∧ sender.expired req = none := by
  obtain ⟨p, sender, joinState, joinSender, boot, bootSender, _, _, owner, event, sends, _, durable, stored, wires⟩ :=
    growingLateReceiptPrefix merge
  let tail := growingLateTail merge sender
  let r := p.join tail rfl joinState.symm joinSender.symm
  have ⟨booted, causal⟩ := joinedCausal merge p tail rfl joinState.symm joinSender.symm boot bootSender
    owner event sends durable (tailFitsSample merge sender)
  exact ⟨r, sender, booted, causal, fun n =>
    ⟨p.joinStateAtTail tail rfl joinState.symm joinSender.symm n,
      p.joinEventAtTail tail rfl joinState.symm joinSender.symm n⟩, stored, wires⟩

theorem fixedLateBootedCausal (merge : OpaqueMerge.State) :
    ∃ r : Runner Original, ∃ sender : RuleRunner.SenderState,
      Boots r ∧ CausalInputs r frozenLateInputs ∧
      (∀ n, r.state (11 + n) = (fixedLateTail merge sender).state n ∧
        r.event (11 + n) = (fixedLateTail merge sender).event n) ∧
      sender.reply (.grant 3) ≠ none ∧
      ∀ req, sender.offered req = none ∧ sender.arrived req = none ∧ sender.expired req = none := by
  obtain ⟨p, sender, joinState, joinSender, boot, bootSender, _, _, owner, event, sends, durable, stored, wires⟩ :=
    fixedLateReceiptPrefix merge
  let tail := fixedLateTail merge sender
  let r := p.join tail rfl joinState.symm joinSender.symm
  have ⟨booted, causal⟩ := joinedCausal merge p tail rfl joinState.symm joinSender.symm boot bootSender
    owner event sends durable (fixedTailFitsSample merge sender)
  exact ⟨r, sender, booted, causal, fun n =>
    ⟨p.joinStateAtTail tail rfl joinState.symm joinSender.symm n,
      p.joinEventAtTail tail rfl joinState.symm joinSender.symm n⟩, stored, wires⟩

#print axioms growingLateBootedCausal
#print axioms fixedLateBootedCausal

private theorem latePrefixCarriesRelease {rules side : Rules} (p : Prefix rules 11) (q : Prefix side 8)
    (state : ∀ n, p.state n = q.state (min n 8))
    (ready : ∀ n ≤ 8, (fleet (q.state n)).release = .ready 0) : p.ReleaseCarry := by
  intro n _ ep active _
  rw [state, ready _ (Nat.min_le_right ..)] at active
  cases active

theorem growingIsSingleFault : SingleFault growing := by
  unfold SingleFault
  repeat (first | (apply Or.inr; refine ⟨fun h => h rfl, ?_⟩))
  refine Or.inl ⟨by decide, ?_⟩
  intro q member
  simp only [List.mem_cons, List.not_mem_nil, or_false] at member
  rcases member with rfl | rfl <;> intro h <;> exact h rfl

/-- The first different write is the fence's growing marker. Both legal runs
take the same external input, match through the triggering sample, and are
fair on the common recurrence-level schedule. The late duty cannot strand
the Original's held reservation, but strands the very same issue in the
single-fault arm. -/
def FrozenLateDutyPair (mutant : Rules) : Prop :=
    SingleFault mutant ∧ ∃ (good : Runner Original) (bad : Runner mutant),
      Boots good ∧ Boots bad ∧ CausalInputs good frozenLateInputs ∧ CausalInputs bad frozenLateInputs ∧
      bad.originalUntil = 0 ∧ MatchedArrivals frozenLateInputs frozenLateInputs 4 true ∧
      CausalArrivals good bad frozenLateInputs frozenLateInputs ∧
      (∀ m ≤ 4, good.state m = bad.state m ∧ good.sender m = bad.sender m) ∧
      (∀ m < 4, good.owner m = bad.owner m ∧ good.event m = bad.event m ∧ good.senderEvent m = bad.senderEvent m) ∧
      Temporal good ∧ Temporal bad ∧
      good.event 4 = .drain (.fence 0 .a1) ∧ bad.event 4 = .drain (.fence 0 .a1) ∧
      CutoverOwed good 11 ⟨0, 0⟩ ∧ ¬ r9B bad (project bad frozenLateInputs)

theorem pairedFrozenLateDutyControl (merge : OpaqueMerge.State) : FrozenLateDutyPair growing := by
  obtain ⟨p, senderGood, stateGood, senderJoinGood, bootGood, blankGood, prefixStateGood, prefixSenderGood,
      ownerGood, eventGood, sendsGood, durableGood, storedGood, wiresGood⟩ := fixedLateReceiptPrefix merge
  obtain ⟨q, senderBad, stateBad, senderJoinBad, bootBad, blankBad, prefixStateBad, prefixSenderBad,
      ownerBad, eventBad, sendsBad, _, durableBad, storedBad, wiresBad⟩ := growingLateReceiptPrefix merge
  let g := fixedLateTail merge senderGood
  let b := growingLateTail merge senderBad
  let good := p.join g rfl stateGood.symm senderJoinGood.symm
  let bad := q.join b rfl stateBad.symm senderJoinBad.symm
  have ⟨goodBoot, goodCausal⟩ := joinedCausal merge p g rfl stateGood.symm senderJoinGood.symm
    bootGood blankGood ownerGood eventGood sendsGood durableGood (fixedTailFitsSample merge senderGood)
  have ⟨badBoot, badCausal⟩ := joinedCausal merge q b rfl stateBad.symm senderJoinBad.symm
    bootBad blankBad ownerBad eventBad sendsBad durableBad (tailFitsSample merge senderBad)
  have ⟨goodTailFair, badTailFair⟩ := pairTapes g b rfl rfl
    (fixedLateTailDrainsQuietly merge senderGood storedGood wiresGood)
    (growingLateTailDrainsQuietly merge senderBad storedBad wiresBad)
  have positiveCarry : p.ReleaseCarry := latePrefixCarriesRelease p (fixedLatePrefix merge) prefixStateGood (by
    intro n before
    rcases n with _ | _ | _ | _ | _ | _ | _ | _ | _ | extra <;> first | rfl | omega)
  have negativeCarry : q.ReleaseCarry := latePrefixCarriesRelease q (growingLatePrefix merge) prefixStateBad (by
    intro n before
    rcases n with _ | _ | _ | _ | _ | _ | _ | _ | _ | extra <;> first | rfl | omega)
  have positivePrefix := p.joinBefore g rfl stateGood.symm senderJoinGood.symm
  have negativePrefix := q.joinBefore b rfl stateBad.symm senderJoinBad.symm
  have sameInputs : CausalArrivals good bad frozenLateInputs frozenLateInputs :=
    ⟨fun _ _ _ _ => rfl, fun _ _ _ _ => rfl, fun _ _ _ _ => rfl, fun _ _ _ _ => rfl,
      fun _ _ _ _ => rfl, fun _ _ _ _ => rfl, fun _ _ _ _ _ => rfl, fun _ _ _ _ _ => rfl⟩
  have matchInputs : MatchedArrivals frozenLateInputs frozenLateInputs 4 true :=
    sampleScriptMatches (fun _ _ => rfl) (fun _ _ _ _ => rfl)
  refine ⟨growingIsSingleFault, good, bad, goodBoot, badBoot, goodCausal, badCausal, rfl, matchInputs,
    sameInputs, ?_, ?_, p.temporalJoin g rfl stateGood.symm senderJoinGood.symm positiveCarry goodTailFair,
    q.temporalJoin b rfl stateBad.symm senderJoinBad.symm negativeCarry badTailFair, ?_, ?_, ?_, ?_⟩
  · intro m before
    have inside : m ≤ 11 := by omega
    obtain ⟨positiveState, positiveSender⟩ := positivePrefix.1 m inside
    obtain ⟨negativeState, negativeSender⟩ := negativePrefix.1 m inside
    have early : m ≤ 8 := by omega
    refine ⟨?_, positiveSender.trans ((prefixSenderGood m early).trans ((prefixSenderBad m early).symm.trans negativeSender.symm))⟩
    rw [positiveState, negativeState, prefixStateGood, prefixStateBad, Nat.min_eq_left early]
    rcases m with _ | _ | _ | _ | _ | extra <;> first | rfl | omega
  · intro m before
    have inside : m < 11 := by omega
    obtain ⟨positiveOwner, positiveLabel, positiveSend⟩ := positivePrefix.2 m inside
    obtain ⟨negativeOwner, negativeLabel, negativeSend⟩ := negativePrefix.2 m inside
    exact ⟨(positiveOwner.trans (ownerGood m)).trans (negativeOwner.trans (ownerBad m)).symm,
      (positiveLabel.trans (eventGood m)).trans (negativeLabel.trans (eventBad m)).symm,
      (positiveSend.trans (sendsGood m)).trans (negativeSend.trans (sendsBad m)).symm⟩
  · exact (positivePrefix.2 4 (by decide)).2.1.trans (eventGood 4)
  · exact (negativePrefix.2 4 (by decide)).2.1.trans (eventBad 4)
  · apply fixedLateCutoverOwed merge good 11
    · exact p.joinStateAtTail g rfl stateGood.symm senderJoinGood.symm 0
    · exact p.joinStateAtTail g rfl stateGood.symm senderJoinGood.symm 1
    · exact p.joinOwnerAtTail g rfl stateGood.symm senderJoinGood.symm 0
    · exact p.joinEventAtTail g rfl stateGood.symm senderJoinGood.symm 0
  · apply growingLateFailsR9B merge senderBad bad _ 11
    · exact q.joinStateAtTail b rfl stateBad.symm senderJoinBad.symm
    · exact q.joinEventAtTail b rfl stateBad.symm senderJoinBad.symm

#print axioms pairedFrozenLateDutyControl

/-- The pre-fence issue was outside both switch arms at its own cut. This
trace isolates the old classifier gap from the actual frozen-cut repair. -/
theorem originalFrozenTapeRefutesOldR9B (merge : OpaqueMerge.State) :
    ∃ r : Runner Original, Boots r ∧ CausalInputs r frozenLateInputs ∧
      r.event 4 = .drain (.fence 0 .a1) ∧ CutoverOwed r 11 ⟨0, 0⟩ ∧
      ¬ r9B r (project r frozenLateInputs) := by
  obtain ⟨p, sender, joinState, joinSender, boot, blank, prefixState, _, owner, event, sends, durable, _, _⟩ :=
    fixedLateReceiptPrefix merge
  let tail := fixedLateTail merge sender
  let r := p.join tail rfl joinState.symm joinSender.symm
  have beforeJoin := p.joinBefore tail rfl joinState.symm joinSender.symm
  have ⟨booted, causal⟩ := joinedCausal merge p tail rfl joinState.symm joinSender.symm boot blank
    owner event sends durable (fixedTailFitsSample merge sender)
  have stateFour : r.state 4 = RuleRunner.grantLaunchState merge 4 :=
    (beforeJoin.1 4 (by decide)).1.trans (prefixState 4)
  have facts (m : Nat) (later : 4 ≤ m) :
      (∃ x, (world (r.state m)).dispatch.issues 0 = some x ∧ x.key 0 = ⟨0, 0⟩ ∧
        x.closed = none ∧ x.stopped = none) ∧
      (∀ id, (r.state m).fleet.starts id = none) ∧ (world (r.state m)).daemon.personWaits 0 = none ∧
      (∀ ep, (fleet (r.state m)).release ≠ .active ep) ∧ (r.state m).gap = none ∧
      ((r.state m).native.drain.ledger (r.state m).fleet 0).process ≠ .crashed := by
    by_cases early : m < 11
    · rw [(beforeJoin.1 m (by omega)).1, prefixState]
      rcases m with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | extra <;> try omega
      all_goals exact ⟨⟨_, rfl, rfl, rfl, rfl⟩, (fun _ => rfl), rfl, (fun _ h => by cases h), rfl, (fun h => by cases h)⟩
    · obtain ⟨k, rfl⟩ := Nat.exists_eq_add_of_le (Nat.ge_of_not_lt early)
      rw [p.joinStateAtTail tail rfl joinState.symm joinSender.symm]
      exact fixedTailNoArchitectExit merge sender k
  have joint : JointLaunchAvailability r (project r frozenLateInputs) (.architect ⟨0, 0⟩) := by
    intro n recurring k later
    obtain ⟨m, past, runnable⟩ := recurring (max k 4) (by omega)
    have reached := facts m (by omega)
    exact ⟨m, by omega, runnable, (fun cursor found => by rw [reached.2.2.2.2.1] at found; cases found),
      reached.2.2.2.2.2⟩
  refine ⟨r, booted, causal, (beforeJoin.2 4 (by decide)).2.1.trans (event 4), ?_, ?_⟩
  · exact fixedLateCutoverOwed merge r 11 (p.joinStateAtTail tail rfl joinState.symm joinSender.symm 0)
      (p.joinStateAtTail tail rfl joinState.symm joinSender.symm 1)
      (p.joinOwnerAtTail tail rfl joinState.symm joinSender.symm 0)
      (p.joinEventAtTail tail rfl joinState.symm joinSender.symm 0)
  · apply originalPreFenceMisclassified merge r (project r frozenLateInputs) stateFour joint
    · intro m later replaced
      obtain ⟨x, found, key, closed, stopped⟩ := (facts m later).1
      obtain ⟨other, present, why⟩ := replaced
      have identity := Option.some.inj (found.symm.trans present)
      subst other
      rcases why with completed | ⟨_, ended, _⟩ | changed
      · rw [closed] at completed
        cases completed
      · rw [stopped] at ended
        cases ended
      · exact changed key.symm
    · exact fun m later => (facts m later).2.2.2.1
    · exact fun m later => (facts m later).2.2.1
    · exact fun m later => (facts m later).2.1

#print axioms originalFrozenTapeRefutesOldR9B

end Engine.V7.Contracts.Proofs.R9

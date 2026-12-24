import Engine.Proofs.R12a.CloseFork

namespace Engine.V7.Contracts.Proofs.R12a.ReadyClose

open Engine.V6 TimedFleet

private structure InputPoint (n : Nat) (part : Part) (label : RuleRunner.Event)
    (sender : Option RuleRunner.SenderAction) (input : Option Input) : Prop where
  intake : ∀ entry, nativeInputAt label = some entry → input = some entry
  raw : ∀ entry, entry.isNativeIntake → input = some entry → nativeInputAt label = some entry
  ready : ∀ id, input = some (.ready id) ↔ label = .ingress (.ready id)
  stop : ∀ stop, input = some (.stopFeed stop) ↔ label = .ingress (.stopFeed stop)
  connected : ∀ id, timedEvent label = some (.connected id) → n = 7 ∧ id = 3
  noPerson : ∀ ask, timedEvent label ≠ some (.base (.engine (.engine (.answerAsk ask))))
  noBegin : ∀ episode, timedEvent label ≠ some (.beginRelease episode)
  releaseEnd : ∀ episode, input = some (.releaseEnd episode) ↔ label = .releaseEndInput episode
  noWorkLoss : ∀ id, label ≠ .request (.lose id)
  noDisconnect : label ≠ .gap .disconnect
  agent : ∀ e, sender = none → part = .agent → timedEvent label = some e → input = some (.agent e)
  arrival : ∀ req, sender = some (.arrive req) → input = some (.senderAccepted req)
  noReplyLoss : ∀ req, sender ≠ some (.lose req)
  noSilence : ∀ req, sender ≠ some (.silence req)
  controller : ∀ e, part = .controller → timedEvent label = some e → input = some (.controller e)
  dispatch : ∀ e, part = .dispatch → timedEvent label = some e → DispatchCommand e → input = some (.dispatch e)

private def TapePoint (bad : Bool) (n : Nat) : Prop :=
  InputPoint n (closeWireOwner n) (closeWireEvent bad n) (closeWireSenderEvent n)
    (if closeTakes bad n then closeServiceScript n else none)

private theorem launchEvents (n : Nat) : RuleRunner.grantLaunchEvent n =
    match n with
    | 0 => .fleet (.base (.engine (.engine (.create 0))))
    | 1 => .eligibility RuleRunner.grantLaunchVerdict
    | 2 => .fleet (.base (.admission (.reserve 3)))
    | 3 => .fleet (.base (.admission (.reply 3)))
    | 4 => .fleet (.start ⟨0, 0⟩ 3)
    | _ => .fleet (.send 3) := by
  rcases n with _ | _ | _ | _ | _ | n <;> rfl

private theorem launchEligibilityEvent :
    RuleRunner.grantLaunchVerdict.event = .base (.admission (.eligibility 0)) := rfl

local macro "normalize_wire_labels" : tactic =>
  `(tactic| simp [TapePoint, closeWireOwner, closeWireEvent, closeWireSenderEvent, closeTakes, closeServiceScript,
    closeTapeInput, closeServiceEvent, closeLastEvent, settledOwner, settledEvent, settledSenderEvent, closeTapeOwner,
    closeTapeEvent, architectTapeOwner, architectTapeEvent, RuleRunner.grantLaunchOwner, launchEvents, delivery])

local macro "check_wire_fields" : tactic =>
  `(tactic| simp [timedEvent, RuleRunner.Event.capturedFleet, NativeDuties.Event.timedEvent,
    launchEligibilityEvent, nativeInputAt, Input.isNativeIntake, DispatchCommand])

set_option linter.unusedSimpArgs false in
set_option maxHeartbeats 450000 in
private theorem tapeInputLaunch (bad : Bool) (n : Nat) (before : n < 8) : TapePoint bad n := by
  rcases n with _ | _ | _ | _ | _ | _ | _ | _ | n
  all_goals try omega
  all_goals
    cases bad <;> normalize_wire_labels <;> constructor <;> check_wire_fields
  all_goals first | rfl | (rintro entry native rfl; exact native)

set_option linter.unusedSimpArgs false in
set_option maxHeartbeats 450000 in
private theorem tapeInputClose (bad : Bool) (n : Nat) (before : n < 8) : TapePoint bad (n + 8) := by
  rcases n with _ | _ | _ | _ | _ | _ | _ | _ | n
  all_goals try omega
  all_goals
    cases bad <;> normalize_wire_labels <;> constructor <;> check_wire_fields
  all_goals first | rfl | (rintro entry native rfl; exact native)

set_option linter.unusedSimpArgs false in
set_option maxHeartbeats 450000 in
private theorem tapeInputReceipts (bad : Bool) (n : Nat) (before : n < 7) : TapePoint bad (n + 16) := by
  rcases n with _ | _ | _ | _ | _ | _ | _ | n
  all_goals try omega
  all_goals
    cases bad <;> normalize_wire_labels <;> constructor <;> check_wire_fields
  all_goals first | rfl | (rintro entry native rfl; exact native)

private theorem prefixInputPoint (bad : Bool) (n : Nat) (before : n < 23) : TapePoint bad n := by
  if early : n < 8 then exact tapeInputLaunch bad n early
  else if middle : n < 16 then
    have sample : n - 8 + 8 = n := by omega
    rw [← sample]
    exact tapeInputClose bad (n - 8) (by omega)
  else
    have sample : n - 16 + 16 = n := by omega
    rw [← sample]
    exact tapeInputReceipts bad (n - 16) (by omega)

private theorem inputPoint (merge : OpaqueMerge.State) (bad : Bool) (n : Nat) :
    InputPoint n ((closeRun merge bad).owner n) ((closeRun merge bad).event n)
      ((closeRun merge bad).senderEvent n) ((closeInput bad).at n) := by
  rw [closeAt]
  by_cases early : n < 23
  · obtain ⟨part, label, sender⟩ := closePrefixLabel merge bad n early
    rw [part, label, sender]
    exact prefixInputPoint bad n early
  · obtain ⟨part, label, sender⟩ := closeSuffixLabel merge bad n (by omega)
    rw [part, label, sender]
    simp only [closeServiceScript, show ¬ n < 22 by omega, ite_false, ite_self]
    constructor <;> simp [nativeInputAt, timedEvent, RuleRunner.Event.capturedFleet]

private theorem closeFits (merge : OpaqueMerge.State) (bad : Bool) :
    FitsInputs (closeRun merge bad) (closeInput bad) := by
  let point := inputPoint merge bad
  refine ⟨⟨fun n => (point n).intake, fun n => (point n).raw⟩,
    fun n => (point n).ready, fun n => (point n).stop, ?_,
    fun n id seen => ((point n).noPerson id seen).elim, fun n ep seen => ((point n).noBegin ep seen).elim,
    fun n => (point n).releaseEnd, fun n id seen => ((point n).noWorkLoss id seen).elim,
    fun n seen => ((point n).noDisconnect seen).elim, fun n => (point n).agent,
    fun n => (point n).arrival, fun n req seen => ((point n).noReplyLoss req seen).elim,
    fun n req seen => ((point n).noSilence req seen).elim, fun n => (point n).controller,
    fun n => (point n).dispatch, ?_, FairContinuation.sampleScriptListed, FairContinuation.sampleScriptOrdered, rfl⟩
  · intro n id connected
    obtain ⟨rfl, rfl⟩ := (point n).connected id connected
    exact ⟨6, by decide, rfl⟩
  · apply FairContinuation.sampleScriptDelivers
    intro n entry listed required
    by_cases atDuty : n = 21
    · subst n
      cases listed
      exact (required trivial).elim
    · simp [closeTakes, atDuty]

theorem closeCausal (merge : OpaqueMerge.State) (bad : Bool) :
    CausalInputs (closeRun merge bad) (closeInput bad) := by
  refine ⟨closeFits merge bad, ?_, ?_, ?_⟩
  · intro n id arrives
    by_cases before : n < 23
    · rw [(closePrefixLabel merge bad n before).2.1] at arrives
      rcases n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | n
      all_goals try omega
      all_goals try (solve | cases bad <;> cases arrives)
      cases arrives
      exact ⟨5, by decide, root, rfl, rfl, rfl⟩
    · rw [(closeSuffixLabel merge bad n (by omega)).2.1] at arrives
      cases arrives
  · intro n stop arrives
    by_cases before : n < 23
    · rw [(closePrefixLabel merge bad n before).2.1] at arrives
      rcases n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | n
      all_goals try omega
      all_goals cases bad <;> cases arrives
    · rw [(closeSuffixLabel merge bad n (by omega)).2.1] at arrives
      cases arrives
  · intro n req arrives
    rw [closeAt] at arrives
    by_cases before : n < 22
    · rcases n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | n
      all_goals try omega
      all_goals try (solve | cases bad <;> cases arrives)
      · cases arrives
        exact ⟨4, by decide, by cases bad <;> intro absent <;> cases absent⟩
      · cases arrives
        exact ⟨15, by decide, by cases bad <;> intro absent <;> cases absent⟩
    · simp [closeServiceScript, before] at arrives

theorem closeMatching (merge : OpaqueMerge.State) :
    MatchedArrivals (closeInput false) (closeInput true) 14 true ∧
      CausalArrivals (closeRun merge false) (closeRun merge true) (closeInput false) (closeInput true) := by
  constructor
  · apply FairContinuation.sampleScriptMatches
    · intro n before
      simp [closeTakes, show n ≠ 21 by omega]
    · intro n entry listed necessary
      by_cases sample : n = 21
      · subst n; cases listed
        exact (necessary trivial).elim
      · simp [closeTakes, sample]
  · have same (n : Nat) (other : n ≠ 21) : (closeInput false).at n = (closeInput true).at n := by
      simp only [closeAt, closeTakes, other, ite_false, ite_true]
    refine ⟨?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_⟩
    · intro n id arrived _
      by_cases sample : n = 21
      · subst n; cases arrived
      · exact (same n sample).symm
    · intro n id arrived _
      by_cases sample : n = 21
      · subst n; cases arrived
      · exact same n sample
    · intro n req arrived _
      by_cases sample : n = 21
      · subst n; cases arrived
      · exact (same n sample).symm
    · intro n req arrived _
      by_cases sample : n = 21
      · subst n; cases arrived
      · exact same n sample
    · intro n stop arrived _
      by_cases sample : n = 21
      · subst n; cases arrived
      · exact (same n sample).symm
    · intro n stop arrived _
      by_cases sample : n = 21
      · subst n; cases arrived
      · exact same n sample
    · intro n duty attempt arrived _
      by_cases sample : n = 21
      · subst n; cases arrived
      · exact (same n sample).symm
    · intro n duty attempt arrived offered
      by_cases sample : n = 21
      · subst n
        cases arrived
        obtain ⟨key, _, _, witness, impossible, _, _⟩ := offered
        cases impossible
      · exact same n sample

#print axioms closeMatching

end Engine.V7.Contracts.Proofs.R12a.ReadyClose

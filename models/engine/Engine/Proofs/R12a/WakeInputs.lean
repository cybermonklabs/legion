import Engine.Proofs.R12a.WakeRound

namespace Engine.V7.Contracts.Proofs.R12a.PersonWaitTape

open Engine.V6 TimedFleet RuleRunner FairContinuation

private def answerScript (n : Nat) : Option Input :=
  if n < 13 then unansweredScript n else
    if n = 13 then some (.personAnswer 3 ask.recipient) else
      if n = 16 then some (.senderAccepted (.grant 3)) else none

def wakeInput : InputTrace := FiniteInputs.input answerScript {}

private def answerAt (merge : OpaqueMerge.State) (bad : Bool) (n id : Nat) : Prop :=
  ∃ q, (world ((wakeRetryPrefix merge bad).state n)).dispatch.personAsks id = some q ∧
    answerScript n = some (.personAnswer id q.recipient)

private def AnswerPoint (merge : OpaqueMerge.State) (bad : Bool) (n : Nat) : Prop :=
  let p := wakeRetryPrefix merge bad
  FiniteInputs.WirePoint answerScript n (p.owner n) (p.event n) (p.senderEvent n) (answerAt merge bad n)

local macro "normalize_answer_wire" : tactic =>
  `(tactic| simp [AnswerPoint, wakeRetryPrefix, waitOwner, waitEvent, architectTapeOwner, architectTapeEvent,
    grantLaunchOwner, FiniteInputs.launchEventEq, settleOneEvent, settleOnePart, settleOneTag, SenderOwner])

local macro "prove_answer_wire" : tactic =>
  `(tactic| (normalize_answer_wire; constructor <;>
    simp [nativeInputAt, Input.isNativeIntake, timedEvent, NativeDuties.Event.timedEvent,
      RuleRunner.Event.capturedFleet, DispatchCommand, answerScript, unansweredScript, waitCoreEvent,
      FiniteInputs.launchVerdictLabel] <;>
    first
    | (intro typedIntake typed same; subst typedIntake <;> exact typed)
    | (refine ⟨6, ?_, ?_⟩ <;> first | omega | rfl)
    | (subst_vars; exact ⟨ask, rfl, rfl⟩)))

set_option linter.unusedSimpArgs false in
private theorem launchPoint (merge : OpaqueMerge.State) (bad : Bool) (n : Nat) (before : n < 8) :
    AnswerPoint merge bad n := by
  rcases n with _ | _ | _ | _ | _ | _ | _ | _ | n
  all_goals try omega
  all_goals prove_answer_wire

set_option linter.unusedSimpArgs false in
private theorem registrationPoint (merge : OpaqueMerge.State) (bad : Bool) (n : Nat) (before : n < 5) :
    AnswerPoint merge bad (n + 8) := by
  rcases n with _ | _ | _ | _ | _ | n
  all_goals try omega
  all_goals prove_answer_wire

set_option linter.unusedSimpArgs false in
private theorem answerPoint (merge : OpaqueMerge.State) (bad : Bool) (n : Nat) (before : n < 5) :
    AnswerPoint merge bad (n + 13) := by
  rcases n with _ | _ | _ | _ | _ | n
  all_goals try omega
  all_goals cases bad <;> prove_answer_wire

private theorem wirePrefix (merge : OpaqueMerge.State) (bad : Bool) (n : Nat) (before : n < 18) :
    AnswerPoint merge bad n := by
  by_cases launch : n < 8
  · exact launchPoint merge bad n launch
  by_cases register : n < 13
  · rw [show n = n - 8 + 8 by omega]
    exact registrationPoint merge bad _ (by omega)
  · rw [show n = n - 13 + 13 by omega]
    exact answerPoint merge bad _ (by omega)

private theorem wireRun (merge : OpaqueMerge.State) (bad : Bool) : FitsInputs (wakeRetryRun merge bad) wakeInput := by
  unfold wakeInput FiniteInputs.input
  apply FiniteInputs.maskedWireFitsWithPerson _ _ _ _ (by cases bad <;> rfl) (by intros; rfl)
  intro n
  simp only [ite_true]
  have fence : (wakeRetryTail merge bad).state 0 = (wakeRetryPrefix merge bad).state 18 := by cases bad <;> rfl
  by_cases prefixEdge : n < 18
  · have joined := (wakeRetryPrefix merge bad).joinBefore (wakeRetryTail merge bad) rfl fence rfl
    obtain ⟨part, event, sender⟩ := joined.2 n prefixEdge
    have state := (joined.1 n (by omega)).1
    unfold wakeRetryRun
    rw [part, event, sender, state]
    exact wirePrefix merge bad n prefixEdge
  · obtain ⟨k, rfl⟩ : ∃ k, n = 18 + k := ⟨n - 18, by omega⟩
    have quiet : answerScript (18 + k) = none := by
      simp [answerScript, show ¬ 18 + k < 13 by omega, show 18 + k ≠ 13 by omega, show 18 + k ≠ 16 by omega]
    have ownerEq : (wakeRetryRun merge bad).owner (18 + k) = (wakeRetryTail merge bad).owner k :=
      Prefix.joinOwnerAtTail _ _ rfl fence rfl k
    have eventEq : (wakeRetryRun merge bad).event (18 + k) = (wakeRetryTail merge bad).event k :=
      Prefix.joinEventAtTail _ _ rfl fence rfl k
    have senderEq : (wakeRetryRun merge bad).senderEvent (18 + k) = (wakeRetryTail merge bad).senderEvent k :=
      Prefix.joinSenderEventAtTail _ _ rfl fence rfl k
    rw [ownerEq, eventEq, senderEq]
    exact wakeTailWire merge bad answerScript k (18 + k) quiet _

private theorem readyAt {n id : Nat} (arrived : answerScript n = some (.ready id)) : n = 6 ∧ id = 3 := by
  unfold answerScript at arrived
  by_cases early : n < 13
  · simp only [early, ite_true] at arrived
    rcases n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | n <;>
      first | omega | (cases arrived <;> exact ⟨rfl, rfl⟩)
  · simp only [early, ite_false] at arrived
    split at arrived
    · cases arrived
    · split at arrived <;> cases arrived

private theorem noStopAt {n : Nat} {receipt : StopReceipt} : answerScript n ≠ some (.stopFeed receipt) := by
  intro arrived
  unfold answerScript at arrived
  by_cases early : n < 13
  · simp only [early, ite_true] at arrived
    rcases n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | n <;> first | omega | cases arrived
  · simp only [early, ite_false] at arrived
    split at arrived
    · cases arrived
    · split at arrived <;> cases arrived

private theorem replyAt {n : Nat} {req : RequestRef} (arrived : answerScript n = some (.senderAccepted req)) :
    n = 16 ∧ req = .grant 3 := by
  unfold answerScript at arrived
  by_cases early : n < 13
  · simp only [early, ite_true] at arrived
    rcases n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | n <;> first | omega | cases arrived
  · simp only [early, ite_false] at arrived
    split at arrived
    · cases arrived
    · split at arrived
      · rename_i here; exact ⟨here, by cases arrived; rfl⟩
      · cases arrived

theorem wakeCausal (merge : OpaqueMerge.State) (bad : Bool) : CausalInputs (wakeRetryRun merge bad) wakeInput := by
  have fit := wireRun merge bad
  have sample (n : Nat) : wakeInput.at n = answerScript n := FiniteInputs.atInput _ _ _
  refine ⟨fit, ?_, ?_, ?_⟩
  · intro n id intake
    obtain ⟨rfl, rfl⟩ := readyAt ((sample n).symm.trans ((fit.2.1 n id).mpr intake))
    cases bad <;> exact ⟨5, by decide, key, rfl, rfl, rfl⟩
  · intro n receipt intake
    exact (noStopAt ((sample n).symm.trans ((fit.2.2.1 n receipt).mpr intake))).elim
  · intro n req arrived
    obtain ⟨rfl, rfl⟩ := replyAt ((sample n).symm.trans arrived)
    cases bad <;> exact ⟨4, by decide, by intro missing; cases missing⟩

theorem wakeCausalArrivals (merge : OpaqueMerge.State) :
    MatchedArrivals wakeInput wakeInput 14 true ∧
      CausalArrivals (wakeRetryRun merge false) (wakeRetryRun merge true) wakeInput wakeInput :=
  FiniteInputs.sameWireArrivals (wakeRetryRun merge false) (wakeRetryRun merge true) answerScript {} 14 true

#print axioms wakeCausal
#print axioms wakeCausalArrivals

end Engine.V7.Contracts.Proofs.R12a.PersonWaitTape

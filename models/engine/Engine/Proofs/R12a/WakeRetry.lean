import Engine.Proofs.R12a.PersonWaitTape

namespace Engine.V7.Contracts.Proofs.R12a.PersonWaitTape

open Engine.V6 TimedFleet RuleRunner FairContinuation

private def afterWake (merge : OpaqueMerge.State) (bad : Bool) : RuleRunner.State :=
  (answeredPrefix merge bad).state 15

private def afterGrantState (merge : OpaqueMerge.State) (bad : Bool) (n : Nat) : RuleRunner.State :=
  if n < 15 then (answeredPrefix merge bad).state n else afterWake merge bad

/-- Receive the grant reply after the wake fork and before retrying the architect. -/
def wakeRetryPrefix (merge : OpaqueMerge.State) (bad : Bool) : Prefix (answeredProfile bad).rules 18 where
  state := afterGrantState merge bad
  sender n := settleOne {} (.grant 3) waitGrantReply (n - 15)
  owner n := if n < 15 then waitOwner n else settleOnePart (.grant 3) (n - 15)
  event n := if n < 15 then waitEvent n else settleOneEvent (.grant 3) (n - 15)
  senderEvent n := if n < 15 then none else settleOneTag (.grant 3) (n - 15)
  valid n within := by
    by_cases early : n < 15
    · have successor : afterGrantState merge bad (n + 1) = (answeredPrefix merge bad).state (n + 1) := by
        by_cases last : n + 1 = 15
        · rw [last] <;> rfl
        · simp only [afterGrantState, show n + 1 < 15 by omega, ite_true]
      rw [successor]
      have original : ComposedStep (answeredProfile bad).rules ((answeredPrefix merge bad).state n) {}
          (waitOwner n) (waitEvent n) none ((answeredPrefix merge bad).state (n + 1)) {} :=
        (answeredPrefix merge bad).valid n early
      simpa only [afterGrantState, early, ite_true, show n - 15 = 0 by omega,
        show n + 1 - 15 = 0 by omega, settleOne] using original
    · let s := afterWake merge bad
      have recorded : RequestRecorded s (.grant 3) := by intro absent; cases bad <;> cases absent
      have durable : DurableReply s (.grant 3) = some waitGrantReply := by cases bad <;> rfl
      have actual := settleOneEdge (answeredProfile bad).rules s {} (.grant 3) waitGrantReply
        (by cases bad <;> rfl) (by intro _ impossible; cases impossible)
        recorded durable rfl rfl rfl (n - 15) (by omega)
      simpa only [afterGrantState, early, show ¬ n + 1 < 15 by omega, ite_false,
        show n + 1 - 15 = n - 15 + 1 by omega] using actual

theorem wakeRetryGrantSettled (merge : OpaqueMerge.State) (bad : Bool) :
    (wakeRetryPrefix merge bad).sender 18 = sentGrantReceipt ∧
    (wakeRetryPrefix merge bad).state 18 = (answeredPrefix merge bad).state 15 :=
  ⟨rfl, rfl⟩

theorem wakeRetryPreFork (merge : OpaqueMerge.State) (n : Nat) (early : n ≤ 14) :
    (wakeRetryPrefix merge false).state n = (wakeRetryPrefix merge true).state n := by
  have beforeGrant : n < 15 := by omega
  change afterGrantState merge false n = afterGrantState merge true n
  simp only [afterGrantState, beforeGrant, ite_true]
  exact (answeredPrefixMatched merge).1 n early

#print axioms wakeRetryPreFork

#print axioms wakeRetryPrefix
#print axioms wakeRetryGrantSettled

end Engine.V7.Contracts.Proofs.R12a.PersonWaitTape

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

#print axioms wakeRetryPrefix
#print axioms wakeRetryGrantSettled


private def firstRetryTicket : StartClock := ⟨key, .architect, 1⟩

private def firstRetryClock (merge : OpaqueMerge.State) (bad : Bool) : RuleRunner.State :=
  StopContinuation.clockSample (answeredRelaunch merge bad) 1

theorem wakeRetryFirstStart (merge : OpaqueMerge.State) (bad : Bool) :
    ComposedStep (answeredProfile bad).rules ((wakeRetryPrefix merge bad).state 18) sentGrantReceipt .daemon
      (.fleet (.start key (answeredRelaunchId bad))) none (answeredRelaunch merge bad) sentGrantReceipt := by
  cases bad
  · exact ⟨answeredRelaunchStep merge false, rfl, Or.inr (Or.inl trivial)⟩
  · exact ⟨answeredRelaunchStep merge true, rfl, Or.inr (Or.inl trivial)⟩

private theorem launchHasNoWorker (merge : OpaqueMerge.State) (bad : Bool) (id : Nat) (a : Attempt)
    (found : (world (answeredRelaunch merge bad)).daemon.attempts id = some a) : a.role ≠ .worker := by
  have old (prior : (world (afterWake merge bad)).daemon.attempts id = some a) : a.role ≠ .worker := by
    cases bad <;> change (if id = 3 then some (⟨key, .architect, .ended⟩ : Attempt)
      else if id = 3 then some ⟨key, .architect, .running⟩
      else if id = 3 then some ⟨key, .architect, .pending⟩ else none) = some a at prior
    all_goals by_cases same : id = 3
    all_goals first
      | (have equal := Option.some.inj (by simpa only [same, ite_true] using prior :
              some (⟨key, .architect, .ended⟩ : Attempt) = some a)
         subst a
         decide)
      | simp [same] at prior
  change put (world (afterWake merge bad)).daemon.attempts (answeredRelaunchId bad)
    (some ⟨key, .architect, .pending⟩) id = some a at found
  by_cases same : id = answeredRelaunchId bad
  · cases Option.some.inj (show some (⟨key, .architect, .pending⟩ : Attempt) = some a from
      by simpa only [put, same, ite_true] using found)
    decide
  · exact old (by simpa only [put, ite_eq_right same] using found)

theorem wakeRetryFirstTick (merge : OpaqueMerge.State) (bad : Bool) :
    ComposedStep (answeredProfile bad).rules (answeredRelaunch merge bad) sentGrantReceipt .daemon
      (.fleet .tick) none (firstRetryClock merge bad) sentGrantReceipt :=
  StopContinuation.unstampedClockTick (answeredProfile bad).rules (answeredRelaunch merge bad) 0
    (by cases bad <;> rfl) (by cases bad <;> rfl) rfl {} (by cases bad <;> rfl)
    (by cases bad <;> rfl) (by cases bad <;> rfl)
    (fun id a found role _ => launchHasNoWorker merge bad id a found role) sentGrantReceipt

private def firstRetryExpired (merge : OpaqueMerge.State) (bad : Bool) : RuleRunner.State :=
  let s := firstRetryClock merge bad
  let id := answeredRelaunchId bad
  let next := NativeTiming.expireQueue s.fleet id firstRetryTicket
  { s with fleet := next, native := {
    s.native with duties := s.native.duties.captureFailedWorker s.fleet next .queueExpiry id } }

theorem wakeRetryFirstExpiry (merge : OpaqueMerge.State) (bad : Bool) :
    ComposedStep (answeredProfile bad).rules (firstRetryClock merge bad) sentGrantReceipt .daemon
      (.queueExpired (answeredRelaunchId bad)) none (firstRetryExpired merge bad) sentGrantReceipt := by
  cases bad <;>
    refine ⟨.expireQueue _ _ firstRetryTicket trivial ⟨0, rfl⟩ ⟨rfl, rfl, rfl⟩ rfl
      ⟨rfl, ?_⟩ ⟨row, rfl, rfl, Or.inl rfl⟩ (by decide), rfl, Or.inr (Or.inl trivial)⟩
  all_goals rintro (impossible | ⟨_, _, _, impossible⟩)
  all_goals cases impossible

#print axioms wakeRetryFirstStart
#print axioms wakeRetryFirstTick
#print axioms wakeRetryFirstExpiry
end Engine.V7.Contracts.Proofs.R12a.PersonWaitTape

import Engine.Proofs.R12b.GitPolicy
import Engine.Proofs.R12b.GitShutdown
import Engine.Proofs.R12b.Quiet

noncomputable section

namespace Engine.V7.Proofs.R12b.GitTrace

open Engine.V6 Contracts
open RuleRunner (grantLaunchState grantLaunchEvent grantLaunchOwner grantLaunchStep)
open RuleRunner (SenderState SenderAction SenderStep)

def stateAt (n : Nat) : RuleRunner.State :=
  if n < 7 then grantLaunchState baseZero n else
  match n with
  | 7 => submitted
  | 8 => stopped
  | 9 => buffered
  | 10 => retired
  | _ => atClock settled (n - 17)

def senderAt (n : Nat) : SenderState :=
  if n < 12 then {} else
  match n with
  | 12 => grantOffered
  | 13 => grantArrived
  | 14 => grantReceived
  | 15 => terminalOffered
  | 16 => terminalArrived
  | _ => settledSender

theorem stateAtTail (n : Nat) : stateAt (n + 17) = atClock settled n := by
  unfold stateAt
  rw [ite_eq_right (by omega : ¬ n + 17 < 7)] <;> first | rfl | (congr 1; omega)

theorem senderAtTail (n : Nat) : senderAt (n + 17) = settledSender := by
  unfold senderAt
  rw [ite_eq_right (by omega : ¬ n + 17 < 12)] <;> rfl

def senderEventAt : Nat → Option SenderAction
  | 11 => some (.offer grantRef)
  | 12 => some (.arrive grantRef)
  | 13 => some (.receive grantRef)
  | 14 => some (.offer terminalRef)
  | 15 => some (.arrive terminalRef)
  | 16 => some (.receive terminalRef)
  | _ => none

def ownerAt (n : Nat) : Part :=
  if n < 6 then grantLaunchOwner n else
  match n with
  | 6 | 15 | 16 => .agent
  | 7 | 11 | 14 => .dispatch
  | _ => .daemon

def eventAt (n : Nat) : RuleRunner.Event :=
  if n < 6 then grantLaunchEvent n else
  match senderEventAt n with
  | some action => .sender action
  | none =>
    match n with
    | 6 => .fleet (.base (.terminal (.submit 4)))
    | 7 => .fleet (.base (.terminal (.answer 4)))
    | 8 => .ingress (.stopFeed stopReceipt)
    | 9 => .applyStop stopReceipt
    | 10 => .fleet (.base (.admission (.release 3)))
    | _ => .fleet .tick

private theorem noWorker (id : SessionId) (key : EscalationKey) :
    (world settled).daemon.attempts id ≠ some ⟨key, .worker, .running⟩ := by
  rw [settledAttempt]
  by_cases same : id = 3
  · rw [ite_eq_left same]
    intro h
    have different := congrArg Attempt.role (Option.some.inj h)
    cases different
  · rw [ite_eq_right same]
    intro h
    cases h

private theorem nativeComposed {reads : Bool} {s t : RuleRunner.State} {sender : SenderState}
    {owner event} (revision : s.merge.base.revision = ⟨0⟩)
    (move : RuleRunner.Step Original s owner event t)
    (permitted : RuleRunner.NativeUrgency.permits (gitRules reads) s event) :
    ComposedStep (gitRules reads) s sender owner event none t sender :=
  ⟨gitPolicyAtZero reads revision move, rfl, permitted⟩

private theorem mailboxComposed {reads : Bool} {s : RuleRunner.State} {before after : SenderState}
    {owner action} (move : SenderStep s before owner action after)
    (unbuffered : s.native.pendingInput = none) :
    ComposedStep (gitRules reads) s before owner (.sender action) (some action) s after :=
  ⟨rfl, ⟨rfl, move⟩, Or.inr (Or.inl (by simp [RuleRunner.Rules.allowsNormal, unbuffered]))⟩

private theorem traceStep (reads : Bool) (n : Nat) :
    ComposedStep (gitRules reads) (stateAt n) (senderAt n) (ownerAt n) (eventAt n) (senderEventAt n)
      (stateAt (n + 1)) (senderAt (n + 1)) := by
  rcases n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | n
  · exact nativeComposed rfl (grantLaunchStep baseZero 0 (by decide)) (Or.inr (Or.inl trivial))
  · exact nativeComposed rfl (grantLaunchStep baseZero 1 (by decide)) (Or.inr (Or.inl trivial))
  · exact nativeComposed rfl (grantLaunchStep baseZero 2 (by decide)) (Or.inr (Or.inl trivial))
  · exact nativeComposed rfl (grantLaunchStep baseZero 3 (by decide)) (Or.inr (Or.inl trivial))
  · exact nativeComposed rfl (grantLaunchStep baseZero 4 (by decide)) (Or.inr (Or.inl trivial))
  · exact nativeComposed rfl (grantLaunchStep baseZero 5 (by decide)) (Or.inr (Or.inl trivial))
  · exact nativeComposed rfl submitStop (Or.inr (Or.inl trivial))
  · exact nativeComposed rfl answerStop (Or.inr (Or.inl trivial))
  · exact nativeComposed rfl intakeStop (Or.inr (Or.inl trivial))
  · exact nativeComposed rfl applyStop (Or.inr (Or.inr ⟨.stopFeed stopReceipt, rfl, rfl⟩))
  · exact nativeComposed rfl releaseSlot (Or.inr (Or.inl trivial))
  · exact mailboxComposed grantOfferStep rfl
  · exact mailboxComposed grantArriveStep rfl
  · exact mailboxComposed grantReceiveStep rfl
  · exact mailboxComposed terminalOfferStep rfl
  · exact mailboxComposed terminalArriveStep rfl
  · exact mailboxComposed terminalReceiveStep rfl
  · change ComposedStep (gitRules reads) (atClock settled n) settledSender .daemon (.fleet .tick) none
      (atClock settled (n + 1)) settledSender
    exact ⟨settledClockStep settled n rfl rfl rfl rfl noWorker, rfl, Or.inr (Or.inl trivial)⟩

/-- Only the Git rule differs; both policies follow the same boot, send, stop,
retirement, release, and durable receipt history at revision zero. -/
def run (reads : Bool) : Runner (gitRules reads) where
  state := stateAt
  owner := ownerAt
  event := eventAt
  sender := senderAt
  senderEvent := senderEventAt
  originalUntil := 0
  valid n := by
    rw [ite_eq_right (Nat.not_lt_zero n)]
    exact traceStep reads n

theorem runBoots (reads : Bool) : Boots (run reads) := by
  refine ⟨⟨1, 1, _, rfl⟩, ⟨.a2, rfl⟩, ?_, ?_, rfl, rfl⟩
  · intro _ h
    cases h
  · intro _ h
    cases h

theorem runClock (reads : Bool) : ClockRuns (run reads) := by
  intro n deadline
  let m := max n deadline
  refine ⟨m + 17, ?_, ?_⟩
  · have before := Nat.le_max_left n deadline
    omega
  · change deadline ≤ (stateAt (m + 17)).fleet.now
    rw [stateAtTail]
    exact Nat.le_max_right n deadline

theorem releaseStaysReady (n : Nat) : (fleet (stateAt n)).release = .ready 0 := by
  rcases n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | n <;> rfl

#print axioms releaseStaysReady
#print axioms stateAtTail
#print axioms senderAtTail
#print axioms runBoots
#print axioms runClock

end Engine.V7.Proofs.R12b.GitTrace

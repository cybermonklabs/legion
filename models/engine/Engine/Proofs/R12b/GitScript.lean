import Engine.Proofs.R12b.GitRun

namespace Engine.V7.Proofs.R12b.GitTrace

open Engine.V6 Contracts
open RuleRunner (grantLaunchEvent grantLaunchOwner grantLaunchVerdict)

private def script : Nat → Option Input
  | 0 => some (.dispatch (.base (.engine (.engine (.create 0)))))
  | 1 => some (.eligibility grantLaunchVerdict)
  | 6 => some (.agent (.base (.terminal (.submit 4))))
  | 8 => some (.stopFeed stopReceipt)
  | 12 => some (.senderAccepted (.grant 3))
  | 15 => some (.senderAccepted (.terminal 4))
  | _ => none

def sharedInput : InputTrace := ⟨script, fun n => if (script n).isSome then some n else none, {}⟩

@[simp] private theorem inputAt (n : Nat) : sharedInput.at n = script n := by
  cases known : script n <;> simp [InputTrace.at, sharedInput, known]

private theorem arrivalIndex (n i : Nat) (arrived : sharedInput.arrival n = some i) : n = i ∧ script i ≠ none := by
  change (if (script n).isSome then some n else none) = some i at arrived
  cases known : script n <;> simp_all

private theorem arrives (n : Nat) (entry : Input) (known : script n = some entry) :
    sharedInput.arrival n = some n := by
  simp [sharedInput, known]

local macro "trace_index " n:Lean.Parser.Tactic.elimTarget : tactic =>
  `(tactic| rcases $n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | tail)

@[simp] private theorem launchCreate :
    grantLaunchEvent 0 = .fleet (.base (.engine (.engine (.create 0)))) := rfl
@[simp] private theorem launchEligibility :
    grantLaunchEvent 1 = .eligibility grantLaunchVerdict := rfl
@[simp] private theorem launchReserve :
    grantLaunchEvent 2 = .fleet (.base (.admission (.reserve 3))) := rfl
@[simp] private theorem launchGrant :
    grantLaunchEvent 3 = .fleet (.base (.admission (.reply 3))) := rfl
@[simp] private theorem launchIntent :
    grantLaunchEvent 4 = .fleet (.start startKey 3) := rfl
@[simp] private theorem launchSend :
    grantLaunchEvent 5 = .fleet (.send 3) := rfl

@[simp] private theorem tailNotLaunch (n : Nat) :
    ¬ n + 1 + 1 + 1 + 1 + 1 + 1 + 1 + 1 + 1 + 1 + 1 + 1 + 1 + 1 + 1 + 1 + 1 < 6 := by
  omega

attribute [local simp] run eventAt ownerAt senderEventAt grantLaunchOwner grantRef terminalRef
attribute [local simp] timedEvent RuleRunner.Event.capturedFleet RuleRunner.EligibilityVerdict.event
attribute [local simp] nativeInputAt Input.isNativeIntake DispatchCommand script

private theorem fitScript (reads : Bool) : FitsInputs (run reads) sharedInput := by
  unfold FitsInputs NativeInputsFit
  refine ⟨⟨?_, ?_⟩, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, rfl⟩
  · intro n entry
    trace_index n <;> simp (disch := omega)
  · intro n entry
    trace_index n <;> simp (disch := omega) <;>
      (intro _ equal; cases equal <;> simp_all)
  · intro n id
    trace_index n <;> simp (disch := omega)
  · intro n stop
    trace_index n <;> simp (disch := omega)
  · intro n id
    trace_index n <;> simp (disch := omega) [Seen]
  · intro n ask
    trace_index n <;> simp (disch := omega) [Seen]
  · intro n episode
    trace_index n <;> simp (disch := omega) [Seen]
  · intro n episode
    trace_index n <;> simp (disch := omega)
  · intro n id
    trace_index n <;> simp (disch := omega)
  · intro n
    trace_index n <;> simp (disch := omega)
  · intro n e
    trace_index n <;> simp (disch := omega)
  · intro n req
    trace_index n <;> simp_all
  · intro n req
    trace_index n <;> simp_all
  · intro n req
    trace_index n <;> simp_all
  · intro n e
    trace_index n <;> simp_all
  · intro n e
    trace_index n <;> simp (disch := omega) [Seen] <;>
      (intro equal; cases equal; trivial)
  · intro index command entered _
    exact ⟨index, arrives index command entered⟩
  · intro n index observed
    exact (arrivalIndex n index observed).2
  · intro n m i j later first second
    have equalFirst := (arrivalIndex n i first).1
    have equalSecond := (arrivalIndex m j second).1
    omega

private theorem committedStop (reads : Bool) : NewStop (run reads) 7 stopReceipt :=
  ⟨rfl, activeIssue, stoppedIssue, rfl, rfl, rfl, (by intro h; cases h), rfl, rfl⟩

theorem runCausal (reads : Bool) : CausalInputs (run reads) sharedInput := by
  refine ⟨fitScript reads, ?_, ?_, ?_⟩
  · intro n id
    trace_index n <;> simp (disch := omega)
  · intro n stop
    trace_index n <;> simp (disch := omega)
    intro same
    subst stop
    exact ⟨7, by decide, committedStop reads⟩
  · intro n req
    trace_index n <;> simp_all
    · intro same
      subst req
      exact ⟨12, Nat.le_refl _, by intro h; cases h⟩
    · intro same
      subst req
      exact ⟨15, Nat.le_refl _, by intro h; cases h⟩

#print axioms runCausal

end Engine.V7.Proofs.R12b.GitTrace

import Engine.Proofs.R12a2.DirectWorking

namespace Engine.V7.Contracts.Proofs.R12a2.AllReplyTransport
open Engine.V6 TimedFleet RuleRunner

private def merge : OpaqueMerge.State := OpaqueMerge.initial ⟨⟨0⟩, ⟨0⟩⟩ ⟨⟨0⟩, []⟩
private abbrev base := turnPrefix merge false
private abbrev sc := clearedTurn merge false
private abbrev req : RequestRef := .grant 9
private def expire : SenderState := { turnMail with expired := put turnMail.expired req (some ()) }
private def retried : SenderState := { turnMail with retryCount := fun i => if i = req then turnMail.retryCount i + 1 else turnMail.retryCount i }

private theorem silenceStep : SenderStep sc turnMail .daemon (.silence req) expire :=
  .silence _ _ (by intro _ h; cases h) (by intro h; cases h) rfl rfl

private theorem retryStep : SenderStep sc expire .daemon (.retry req) retried := by
  have empty : put expire.expired req none = turnMail.expired := by
    funext i
    change put (put turnMail.expired req (some ())) req none i = turnMail.expired i
    by_cases same : i = req
    · subst i; rfl
    · simp [put, same]
  have edge := SenderStep.retry sc expire req (by intro _ h; cases h) (by intro h; cases h) rfl rfl
  simpa only [expire, empty] using edge

private noncomputable def mail (n : Nat) : SenderState :=
  if n ≤ 15 then base.sender n else if n = 16 then expire else retried
private def label (n : Nat) : RuleRunner.Event := if n < 15 then turnEvent false n else
  if n = 15 then .sender (.silence req) else if n = 16 then .sender (.retry req) else .fleet .tick
private def wire (n : Nat) : Option SenderAction := if n < 15 then turnSenderEvent n else
  if n = 15 then some (.silence req) else if n = 16 then some (.retry req) else none
private def owner (n : Nat) : Part := if n < 15 then turnOwner n else .daemon
private noncomputable def sample (n : Nat) := if n < 15 then base.state n else sc

private noncomputable def «prefix» : FairContinuation.Prefix Original 17 where
  state := sample
  sender := mail
  owner := owner
  event := label
  senderEvent := wire
  valid n inside := by
    by_cases early : n < 15
    · have next (k : Nat) (h : k ≤ 15) : sample k = base.state k := by
        by_cases first : k < 15
        · simp [sample, first]
        · have : k = 15 := by omega
          subst k; rfl
      rw [next n (by omega), next (n + 1) (by omega)]
      simpa only [mail, show n ≤ 15 by omega, show n + 1 ≤ 15 by omega, ite_true,
        owner, label, wire, early] using base.valid n early
    · have late : n = 15 ∨ n = 16 := by omega
      rcases late with rfl | rfl
      · exact ⟨rfl, ⟨rfl, silenceStep⟩, .inr (.inl trivial)⟩
      · exact ⟨rfl, ⟨rfl, retryStep⟩, .inr (.inl trivial)⟩

private theorem settled : SettledTail.Settled sc retried := by
  have h := turnSettled merge false
  exact { h with mailReceived := h.mailReceived, mailNotOffered := h.mailNotOffered, mailNotExpired := h.mailNotExpired }

private abbrev tail := SettledTail.quietRun settled .original
noncomputable def run : Runner Original := «prefix».join tail rfl rfl rfl

private theorem carries : «prefix».ReleaseCarry := by
  intro n h episode active unused
  by_cases early : n < 15
  · have atBase : (fleet (base.state n)).release = .active episode := by simpa [sample, early] using active
    have missing : (base.state n).native.releaseEnds episode = none := by simpa [sample, early] using unused
    rcases turnCarry merge false n early episode atBase missing with ⟨m, later, inside, release, event⟩ | rest
    · exact .inl ⟨m, later, by omega, by simpa [sample, inside] using release, by simpa [label, inside] using event⟩
    · exact .inr rest
  · have done : (fleet sc).release = .active episode := by simpa [sample, early] using active
    cases done

theorem fair : Temporal run :=
  «prefix».temporalJoin tail rfl rfl rfl carries (SettledTail.quietRunTemporal settled .original)

private theorem before := «prefix».joinBefore tail rfl rfl rfl

@[local simp] private theorem labelAt (n : Nat) : run.event n = label n := by
  by_cases first : n < 17
  · exact (before.2 n first).2.1
  · have later : n = 17 + (n - 17) := by omega
    have e : run.event (17 + (n - 17)) = .fleet .tick := «prefix».joinEventAtTail tail rfl rfl rfl _
    rw [← later] at e
    simpa [label, show ¬ n < 15 by omega, show n ≠ 15 by omega, show n ≠ 16 by omega] using e

@[local simp] private theorem wireAt (n : Nat) : run.senderEvent n = wire n := by
  by_cases first : n < 17
  · exact (before.2 n first).2.2
  · have later : n = 17 + (n - 17) := by omega
    have e : run.senderEvent (17 + (n - 17)) = none := «prefix».joinSenderEventAtTail tail rfl rfl rfl _
    rw [← later] at e
    simpa [wire, show ¬ n < 15 by omega, show n ≠ 15 by omega, show n ≠ 16 by omega] using e

@[local simp] private theorem ownerAt (n : Nat) : run.owner n = owner n := by
  by_cases first : n < 17
  · exact (before.2 n first).1
  · have later : n = 17 + (n - 17) := by omega
    have e : run.owner (17 + (n - 17)) = .daemon := «prefix».joinOwnerAtTail tail rfl rfl rfl _
    rw [← later] at e
    simpa [owner, show ¬ n < 15 by omega] using e

private def script (n : Nat) : Option Input := if n = 15 then some (.silence req) else turnCommands n
def input : InputTrace := FairContinuation.sampleScript script (fun _ => true) {}
@[local simp] private theorem inputAt (n : Nat) : input.at n = script n := by simp [input]

attribute [local simp] label wire owner script turnCommands turnEvent turnSenderEvent turnOwner directEvent reserveDirect
attribute [local simp] timedEvent RuleRunner.Event.capturedFleet NativeDuties.Event.timedEvent turnReleaseEvent turnRequest
attribute [local simp] nativeInputAt Input.isNativeIntake DispatchCommand Seen Nat.add_assoc
attribute [local simp] RuleRunner.EligibilityVerdict.event StopCleanup.submit StopCleanup.answer

local macro "samples " n:Lean.Parser.Tactic.elimTarget : tactic =>
  `(tactic| rcases $n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | later <;> simp (disch := omega))

set_option maxHeartbeats 1200000 in
private theorem fits : FitsInputs run input := by
  unfold FitsInputs NativeInputsFit
  refine ⟨⟨?_, ?_⟩, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_,
    FairContinuation.sampleScriptDelivers (fun _ _ _ _ => rfl), FairContinuation.sampleScriptListed,
    FairContinuation.sampleScriptOrdered, rfl⟩
  · intro n e; samples n
  · intro n e; samples n <;> (intro _ h; cases h <;> simp_all)
  · intro n id; samples n
  · intro n stop; samples n
  · intro n id; samples n
    intro same; subst id
    exact ⟨6, by decide, rfl⟩
  · intro n ask; samples n
  · intro n episode; samples n
  · intro n episode; samples n
  · intro n id; samples n
  · intro n; samples n
  · intro n e; samples n
  · intro n ref; samples n
  · intro n ref; samples n
  · intro n ref; samples n
  · intro n e; samples n
  · intro n e; samples n <;> (intro same; cases same; trivial)

theorem causal : CausalInputs run input := by
  refine ⟨fits, ?_, ?_, ?_⟩
  · intro n id; samples n
    intro same; subst id
    exact ⟨5, by decide, _, rfl, rfl, rfl⟩
  · intro n stop; samples n
  · intro n ref; samples n
    intro same; subst ref
    exact ⟨13, Nat.le_refl _, by intro impossible; cases impossible⟩

theorem boots : Boots run :=
  ⟨⟨1, 1, 1, rfl⟩, ⟨.a2, rfl⟩, (by intro _ h; cases h), (by intro _ h; cases h), rfl, rfl⟩

/-- An already-working reservation has a durable request row but owes no reply.
An actual silence and retry cannot turn that reservation into a grant request. -/
theorem counterexample : Boots run ∧ CausalInputs run input ∧ Temporal run ∧
    ¬ Contracts.AllReplyTransport run (project run input) := by
  refine ⟨boots, causal, fair, ?_⟩
  intro transport
  have noneReceived (n : Nat) : (project run input).senderReceipt n req = none := by
    have tagged : run.senderEvent n ≠ some (.receive req) := by samples n
    change (if run.senderEvent n = some (.receive req) then (run.sender (n + 1)).reply req else none) = _
    rw [ite_eq_right tagged]
  obtain ⟨k, _, reply, seen, _⟩ := transport.2.2 15 req (.inr (.inl rfl)) (by intro h; cases h)
    (fun m _ => noneReceived m)
  rw [noneReceived] at seen
  cases seen

#print axioms run
#print axioms input
#print axioms boots
#print axioms causal
#print axioms fair
#print axioms counterexample

end Engine.V7.Contracts.Proofs.R12a2.AllReplyTransport

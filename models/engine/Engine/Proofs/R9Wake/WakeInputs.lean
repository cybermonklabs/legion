import Engine.Proofs.R9Wake.WakeRun

namespace Engine.V7.Contracts.Proofs.R9.WakeInputs

open Engine.V6 TimedFleet WakeRun

private def prefixInputs : Nat → Option Input
  | 0 => some (.dispatch (.base (.engine (.engine (.create 0)))))
  | 1 => some (.eligibility RuleRunner.grantLaunchVerdict)
  | 7 => some (.ready 3)
  | 9 => some (.agent (.base (.engine (.engine (.authorAsk 2 3)))))
  | 11 => some (.agent (.base (.engine (.engine (.declarePersonWait 0 2 3)))))
  | 12 => some (.personAnswer 2 0)
  | 15 => some .disconnect
  | 17 => some (.senderAccepted (.grant 3))
  | _ => none

private def script (n : Nat) : Option Input :=
  if n < 24 then prefixInputs n else if (n - 24) % 6 = 3 then some .disconnect else none

def inputs : InputTrace := FairContinuation.sampleScript script (fun _ => true) {}

@[local simp] private theorem inputAt (n : Nat) : inputs.at n = script n := by simp [inputs]

private theorem answerPerson (merge : OpaqueMerge.State) :
    ∃ a, (world ((run merge).state 12)).dispatch.personAsks 2 = some a ∧ a.recipient = 0 := by
  rw [(prefixStates merge 12 (by decide)).1]
  exact ⟨_, rfl, rfl⟩

private theorem readyOrigin (merge : OpaqueMerge.State) : StartSent (run merge) 6 3 WakeFirstDrain.key := by
  refine ⟨?_, ?_, ?_⟩
  · change timedEvent ((run merge).event 6) = some (.send 3)
    rw [(prefixLabels merge 6 (by decide)).2.1] <;> rfl
  · rw [(prefixStates merge 7 (by decide)).1] <;> rfl
  · rw [(prefixStates merge 7 (by decide)).1] <;> rfl

private theorem grantOrigin (merge : OpaqueMerge.State) :
    RuleRunner.DurableReply ((run merge).state 17) (.grant 3) ≠ none := by
  rw [(prefixStates merge 17 (by decide)).1]
  intro absent
  cases absent

private def SampleFits (r : Runner Original) (n : Nat) : Prop :=
  (∀ entry, nativeInputAt (r.event n) = some entry → inputs.at n = some entry) ∧
  (∀ entry, entry.isNativeIntake → inputs.at n = some entry → nativeInputAt (r.event n) = some entry) ∧
  (∀ id, inputs.at n = some (.ready id) ↔ r.event n = .ingress (.ready id)) ∧
  (∀ stop, inputs.at n = some (.stopFeed stop) ↔ r.event n = .ingress (.stopFeed stop)) ∧
  (∀ id, Seen r n (.connected id) → ∃ k ≤ n, inputs.at k = some (.ready id)) ∧
  (∀ ask, Seen r n (.base (.engine (.engine (.answerAsk ask)))) →
    ∃ a, (world (r.state n)).dispatch.personAsks ask = some a ∧ inputs.at n = some (.personAnswer ask a.recipient)) ∧
  (∀ e, Seen r n (.beginRelease e) → inputs.at n = some (.releaseBegin e) ∨
    ∃ m < n, ∃ actor, inputs.at m = some (.releaseQueued e actor) ∧
      (r.state n).native.pendingRelease = some (e, actor) ∧ (timed (r.state (n + 1))).releaseActor = some actor) ∧
  (∀ e, inputs.at n = some (.releaseEnd e) ↔ r.event n = .releaseEndInput e) ∧
  (∀ id, r.event n = .request (.lose id) → inputs.at n = some (.wireLoss id)) ∧
  (r.event n = .gap .disconnect → inputs.at n = some .disconnect) ∧
  (∀ e, r.senderEvent n = none → r.owner n = .agent → Seen r n e → inputs.at n = some (.agent e)) ∧
  (∀ req, r.senderEvent n = some (.arrive req) → inputs.at n = some (.senderAccepted req)) ∧
  (∀ req, r.senderEvent n = some (.lose req) → inputs.at n = some (.replyLoss req)) ∧
  (∀ req, r.senderEvent n = some (.silence req) → inputs.at n = some (.silence req)) ∧
  (∀ e, r.owner n = .controller → Seen r n e → inputs.at n = some (.controller e)) ∧
  (∀ e, r.owner n = .dispatch → Seen r n e → DispatchCommand e → inputs.at n = some (.dispatch e)) ∧
  (∀ id, r.event n = .ingress (.ready id) → ∃ m < n, ∃ key, StartSent r m id key) ∧
  (∀ stop, r.event n = .ingress (.stopFeed stop) → ∃ m < n, NewStop r m stop) ∧
  (∀ req, inputs.at n = some (.senderAccepted req) → ∃ m ≤ n, RuleRunner.DurableReply (r.state m) req ≠ none)

local macro "tape_index " n:Lean.Parser.Tactic.elimTarget : tactic =>
  `(tactic| rcases $n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ |
    _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | later)

attribute [local simp] nativeInputAt Input.isNativeIntake Seen timedEvent RuleRunner.Event.capturedFleet
attribute [local simp] NativeDuties.Event.timedEvent DispatchCommand RuleRunner.EligibilityVerdict.event
attribute [local simp] tapeEvent tapeOwner tapeTag prefixInputs WakeCycle.owner

private theorem readyInputBeforeConnected : ∃ k ≤ 8, inputs.at k = some (.ready 3) :=
  ⟨7, by decide, rfl⟩

private theorem readyInputHasSend (merge : OpaqueMerge.State) :
    ∃ k < 7, ∃ key, StartSent (run merge) k 3 key :=
  ⟨6, by decide, _, readyOrigin merge⟩

private theorem grantInputHasReply (merge : OpaqueMerge.State) :
    ∃ m ≤ 17, RuleRunner.DurableReply ((run merge).state m) (.grant 3) ≠ none :=
  ⟨17, by decide, grantOrigin merge⟩

private theorem answerInputAtTwelve (merge : OpaqueMerge.State) :
    ∃ a, (world ((run merge).state 12)).dispatch.personAsks 2 = some a ∧
      0 = a.recipient := by
  obtain ⟨ask, found, recipient⟩ := answerPerson merge
  exact ⟨ask, found, recipient.symm⟩

private theorem prefixFits (merge : OpaqueMerge.State) (n : Nat) (early : n < 24) : SampleFits (run merge) n := by
  obtain ⟨own, ev, tag⟩ := prefixLabels merge n early
  unfold SampleFits Seen
  rw [own, ev, tag]
  simp only [inputAt, script, ite_eq_left early]
  tape_index n
  all_goals try omega
  all_goals simp
  all_goals try apply And.intro
  all_goals
    first
    | exact readyInputBeforeConnected
    | exact readyInputHasSend merge
    | exact answerInputAtTwelve merge
    | exact grantInputHasReply merge
    | (intro entry intake equal; cases equal; cases intake)

private theorem suffixFits (merge : OpaqueMerge.State) (n : Nat) : SampleFits (run merge) (24 + n) := by
  obtain ⟨own, ev, tag⟩ := suffixLabels merge n
  obtain ⟨mark, named⟩ := WakeTail.tailEvent merge n
  unfold SampleFits Seen
  rw [own, ev, tag, named]
  have beyond : ¬ 24 + n < 24 := by omega
  simp only [inputAt, script, ite_eq_right beyond, Nat.add_sub_cancel_left]
  generalize rem : n % 6 = phase
  rcases phase with _ | _ | _ | _ | _ | _ | later <;> simp
  all_goals try (intro entry intake equal; subst_vars; cases intake)

private theorem samplesFit (merge : OpaqueMerge.State) (n : Nat) : SampleFits (run merge) n := by
  by_cases early : n < 24
  · exact prefixFits merge n early
  · have shift : n = 24 + (n - 24) := by omega
    rw [shift]; exact suffixFits merge _

theorem causalInputs (merge : OpaqueMerge.State) : CausalInputs (run merge) inputs := by
  refine ⟨?_, ?_, ?_, ?_⟩
  · unfold FitsInputs NativeInputsFit
    refine ⟨⟨?_, ?_⟩, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_,
      FairContinuation.sampleScriptDelivers (fun _ _ _ _ => rfl),
      FairContinuation.sampleScriptListed, FairContinuation.sampleScriptOrdered, rfl⟩
    all_goals
      intro n
      obtain ⟨a, b, c, d, e, f, g, h, i, j, k, l, m, o, p, q, _⟩ := samplesFit merge n
      first
      | exact a | exact b | exact c | exact d | exact e | exact f | exact g | exact h
      | exact i | exact j | exact k | exact l | exact m | exact o | exact p | exact q
  · intro n
    obtain ⟨_, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, ready, _, _⟩ := samplesFit merge n
    exact ready
  · intro n
    obtain ⟨_, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, stopped, _⟩ := samplesFit merge n
    exact stopped
  · intro n
    obtain ⟨_, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, granted⟩ := samplesFit merge n
    exact granted

#print axioms inputs
#print axioms causalInputs

end Engine.V7.Contracts.Proofs.R9.WakeInputs

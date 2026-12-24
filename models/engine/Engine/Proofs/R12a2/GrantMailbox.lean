import Engine.Contracts
import Engine.NativeDrainControls

namespace Engine.V7.Contracts.Proofs.R12a2.GrantMailbox

open Engine.V6 TimedFleet RuleRunner

def offered (id : Nat) : SenderState :=
  { offered := put (fun _ => none) (.grant id) (some ()) }

def arrived (id : Nat) : SenderState :=
  { offered id with arrived := put (fun _ => none) (.grant id) (some ()) }

def received (id : Nat) (reply : Admission.Reply) : SenderState :=
  { arrived id with
    reply := put (fun _ => none) (.grant id) (some (.grant reply))
    offered := put (offered id).offered (.grant id) none
    arrived := put (arrived id).arrived (.grant id) none
    expired := put (fun _ => none) (.grant id) none }

/-- Dispatch offers its durable answer; the raw sender-acceptance input and
its consumption are separate edges. No edge changes the fleet or its clock. -/
theorem settle {rules : Rules} {s : RuleRunner.State} {id : Nat} {reply : Admission.Reply}
    (recorded : RequestRecorded s (.grant id)) (durable : DurableReply s (.grant id) = some (.grant reply))
    (quiet : s.native.pendingInput = none) :
    ComposedStep rules s {} .dispatch (.sender (.offer (.grant id))) (some (.offer (.grant id))) s (offered id) ∧
    ComposedStep rules s (offered id) .daemon (.sender (.arrive (.grant id))) (some (.arrive (.grant id))) s
      (arrived id) ∧
    ComposedStep rules s (arrived id) .daemon (.sender (.receive (.grant id))) (some (.receive (.grant id))) s
      (received id reply) := by
  have allowed (action : SenderAction) : NativeUrgency.permits rules s (.sender action) := by
    unfold NativeUrgency.permits
    split <;> exact .inr (.inl (by simp [Rules.allowsNormal, quiet]))
  have nonWork : ∀ key, RequestRef.grant id ≠ .work key := by
    intro _ impossible
    cases impossible
  have hasReply : DurableReply s (.grant id) ≠ none := by
    rw [durable]
    intro impossible
    cases impossible
  exact ⟨⟨rfl, ⟨rfl, .offer {} (.grant id) nonWork recorded hasReply rfl rfl⟩, allowed _⟩,
    ⟨rfl, ⟨rfl, .arrive (offered id) (.grant id) nonWork (by simp [offered, put]) rfl rfl⟩, allowed _⟩,
    ⟨rfl, ⟨rfl, .receive (arrived id) (.grant id) (.grant reply) nonWork recorded durable rfl
      (by simp [arrived, offered, put]) (by simp [arrived, put])⟩, allowed _⟩⟩

/-- The standard configured prefix is sufficient to consume the actual
committed grant without waiting for a launch, timeout, or operator pause. -/
theorem settleConfiguredGrant (merge : OpaqueMerge.State) (rules : Rules) :
    let s := grantLaunchState merge 5
    let reply : Admission.Reply := .committed ⟨0, 2⟩
    ComposedStep rules s {} .dispatch (.sender (.offer (.grant 3))) (some (.offer (.grant 3))) s (offered 3) ∧
    ComposedStep rules s (offered 3) .daemon (.sender (.arrive (.grant 3))) (some (.arrive (.grant 3))) s
      (arrived 3) ∧
    ComposedStep rules s (arrived 3) .daemon (.sender (.receive (.grant 3))) (some (.receive (.grant 3))) s
      (received 3 reply) := by
  exact settle (by intro absent; cases absent) rfl rfl

private theorem offerGuard {s before next p req} (move : SenderStep s before p (.offer req) next) :
    DurableReply s req ≠ none ∧ before.reply req = none := by
  cases move
  exact ⟨by assumption, by assumption⟩

private theorem arriveGuard {s before next p req} (move : SenderStep s before p (.arrive req) next) :
    before.offered req = some () := by
  cases move
  assumption

private theorem receiveGuard {s before next p req} (move : SenderStep s before p (.receive req) next) :
    before.offered req = some () := by
  cases move
  assumption

/-- Once a suffix has consumed the only durable non-work reply, retained
receipt history does not keep any Envoy service opportunity enabled. -/
theorem settledEnvoy {rules : Rules} (r : Runner rules)
    (untracked : ∀ n, (r.state n).request = none)
    (ungapped : ∀ n, (r.state n).gap = none)
    (received : ∀ n req, DurableReply (r.state n) req ≠ none → (r.sender n).reply req ≠ none)
    (unoffered : ∀ n req, (r.sender n).offered req = none) : EnvoyService r := by
  have noRequest {n p event t} (move : RuleRunner.Step (r.policy n) (r.state n) p (.request event) t) : False := by
    cases move
    have tracked := ‹(r.state n).request = some _›
    rw [untracked n] at tracked
    cases tracked
  have noGap {n p event t} (move : RuleRunner.Step (r.policy n) (r.state n) p (.gap event) t) : False := by
    cases move <;>
      obtain ⟨_, tracked⟩ : ∃ cursor, (r.state n).gap = some cursor := ⟨_, by assumption⟩ <;>
      rw [ungapped n] at tracked <;> cases tracked
  refine ⟨?_, ?_, ?_, ?_⟩
  · intro id n recurrent
    obtain ⟨m, _, e, _, rfl, step, _⟩ := recurrent n (Nat.le_refl _)
    exact (noRequest step).elim
  · intro id n recurrent
    obtain ⟨m, _, e, _, rfl, step, _⟩ := recurrent n (Nat.le_refl _)
    exact (noRequest step).elim
  · intro n recurrent
    obtain ⟨m, _, e, _, ⟨mark, rfl⟩, step, _⟩ := recurrent n (Nat.le_refl _)
    exact (noGap step).elim
  · intro req
    refine ⟨?_, ?_, ?_⟩
    · intro n recurrent
      obtain ⟨m, _, _, move, _⟩ := recurrent n (Nat.le_refl _)
      have valid := offerGuard move
      exact (received m req valid.1 valid.2).elim
    · intro n recurrent
      obtain ⟨m, _, _, move, _⟩ := recurrent n (Nat.le_refl _)
      have offer := arriveGuard move
      rw [unoffered m req] at offer
      cases offer
    · intro n recurrent
      obtain ⟨m, _, _, move, _⟩ := recurrent n (Nat.le_refl _)
      have offer := receiveGuard move
      rw [unoffered m req] at offer
      cases offer

#print axioms settledEnvoy
#print axioms offered
#print axioms arrived
#print axioms received
#print axioms settle
#print axioms settleConfiguredGrant

end Engine.V7.Contracts.Proofs.R12a2.GrantMailbox

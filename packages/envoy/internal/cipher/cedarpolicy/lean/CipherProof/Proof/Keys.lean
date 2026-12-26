/-
The keys of the views, as the two setup loops of `compile` build them. No two rows make one key: within
a loop the names differ, and between the loops the entity types do.
-/

module

public import CipherProof.Proof.Compile

@[expose] public section

namespace Perennial.CipherBridge

section keys
variable [GooseExts] [GoGlobalContext]

/-- The view key a credential row makes (`snapshot.go:50`), with `wp_uid`'s entity. -/
def credKey (name : GoString) : GoResourceKey :=
  ⟨github_com.cedar_policy.cedar_go.types.EntityUID.mk go!"Action" go!"use",
    github_com.cedar_policy.cedar_go.types.EntityUID.mk go!"Credential" name⟩

/-- The view key a profile row makes (`snapshot.go:66`): the action is `use` or
`app-operation`. -/
def profKey (action name : GoString) : GoResourceKey :=
  ⟨github_com.cedar_policy.cedar_go.types.EntityUID.mk go!"Action" action,
    github_com.cedar_policy.cedar_go.types.EntityUID.mk go!"Profile" name⟩

/-- Two credential rows make one key only if they have one name. With the duplicate-name check
at `snapshot.go:45`, this is what makes each key of the credential loop written at most once. -/
theorem credKey_inj {n₁ n₂ : GoString} (h : credKey n₁ = credKey n₂) : n₁ = n₂ := by
  unfold credKey at h
  injection h with _ h₂
  injection h₂

theorem credential_ne_profile : (go!"Credential" : GoString) ≠ go!"Profile" := by decide

/-- A credential's key is never a profile's: the entity type differs. This is what makes the two
loops' key sets disjoint, so the second loop extends the first's `ownViews` rather than
overwriting one of its maps. -/
theorem credKey_ne_profKey (n a m : GoString) : credKey n ≠ profKey a m := by
  unfold credKey profKey
  intro h
  injection h with _ h₂
  injection h₂ with h₃ _
  exact credential_ne_profile h₃

/-- Two profile rows make one key only if they have one name; the action does not separate
them, and does not need to. -/
theorem profKey_inj {a₁ a₂ n₁ n₂ : GoString} (h : profKey a₁ n₁ = profKey a₂ n₂) : n₁ = n₂ := by
  unfold profKey at h
  injection h with _ h₂
  injection h₂

end keys

end Perennial.CipherBridge


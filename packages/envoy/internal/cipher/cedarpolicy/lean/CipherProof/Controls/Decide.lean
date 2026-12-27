/-
Controls of the obligations in `CipherProof/Statements/Decide.lean`, which are not proved of the Go. Each obligation
holds of a small decision that does what it asks, so it is not a statement that nothing meets, and is false of one
with the fault that it is there to refuse.
-/
module

public import CipherProof.Statements.Decide

@[expose] public section

namespace CipherProof.Controls
open CipherProof.Statements

def denied : Granted := ⟨"deny", "", "", "", [], none⟩
def permitted : Granted := ⟨"automatic", "automatic", "", "", ["p"], none⟩

theorem secondQuery_can_hold :
    SecondQueryOnlyExplains (Input := Unit) (Answer := Bool)
      (fun _ named g r => g = denied ∧ r = if named then "the project" else "no policy") := by
  intro _ _ _ _ _ _ _ h h'
  rw [h.1, h'.1]

/-- The fault: the open policies' answer becomes the outcome, so a requester whom no scope admits is let in. -/
theorem secondQuery_refuses_a_grant :
    ¬ SecondQueryOnlyExplains (Input := Unit) (Answer := Bool)
      (fun _ named g _ => g = if named then permitted else denied) := by
  intro h
  have := h () true false _ _ "" "" rfl rfl
  simp [permitted, denied] at this

theorem snapshot_can_hold :
    DecideLeavesTheSnapshot (Memory := Bool) (Input := Unit) (fun σ _ σ' => σ' = σ) :=
  fun _ _ _ h => h

/-- The fault: a stored policy's scope is opened through its pointer and not on a copy. `true` is an open scope. -/
theorem snapshot_refuses_a_write :
    ¬ DecideLeavesTheSnapshot (Memory := Bool) (Input := Unit) (fun _ _ σ' => σ' = true) := by
  intro h
  have := h false () true rfl
  simp at this

theorem tier_can_hold :
    ProfileTierIsItsOwn (fun profile credential p c =>
      p = (if profile = "" then credential else profile) ∧ c = credential) :=
  fun _ _ _ _ h => h

/-- The fault: the profile's tier is written before the attributes are copied, so the credential gets it too. -/
theorem tier_refuses_a_shared_one :
    ¬ ProfileTierIsItsOwn (fun profile credential p c =>
      p = (if profile = "" then credential else profile) ∧ c = p) := by
  intro h
  have := (h "high" "low" "high" "high" (by simp)).2
  simp at this

/-- What the Go did before: the profile's own tier is not read. -/
theorem tier_refuses_the_credentials :
    ¬ ProfileTierIsItsOwn (fun _ credential p c => p = credential ∧ c = credential) := by
  intro h
  have := (h "high" "low" "low" "low" (by simp)).1
  simp at this

theorem groups_can_hold :
    UnreadGroupsAreStale (Group := Nat) (fun reader groups fresh stale =>
      fresh = groups.filter (fun g => decide (standing reader g = .member)) ∧
        stale = groups.filter (fun g => decide (standing reader g = .unread))) :=
  fun _ _ _ _ h => h

/-- What the Go did before: with no reader, no group is stale. A `forbid` on a group is then silent. -/
theorem groups_refuses_no_reader_as_none :
    ¬ UnreadGroupsAreStale (Group := Nat) (fun reader _ fresh stale =>
      reader = none ∧ fresh = [] ∧ stale = []) := by
  intro h
  have := (h none [0] [] [] ⟨rfl, rfl, rfl⟩).2
  simp [standing] at this

end CipherProof.Controls

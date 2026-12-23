import Engine.Proofs.R12b.AdmissionEligibility
import Engine.Proofs.R12b.AdmissionOrigin
import Engine.Proofs.R12b.CreationOrder

namespace Engine.V7.Proofs.R12b

open Engine.V6 Contracts

private theorem publicationDoesNotReserve {s t : RuleRunner.State} {p q}
    (edge : RuleRunner.Step Original s p (.eligibility q) t) (res : Admission.Reservation)
    (added : res ∈ (fleet t).occupied) (previous : res ∉ (fleet s).occupied) : False := by
  cases edge
  expose_names
  rcases applied with ⟨_, rfl⟩ | ⟨_, rfl⟩
  · have owner := (nativeReservationOrigin (TimedFleet.Audit.originalStep publish) res added previous).1
    cases owner
  · exact previous added

private theorem noPublicationReserves (r : Runner Original) (n : Nat) (res : Admission.Reservation)
    (new : NewReservation r n res) (q : RuleRunner.EligibilityVerdict) : r.event n ≠ .eligibility q := by
  intro taken
  have edge := r.nativeStepAt n _ taken (by intro _ impossible; cases impossible)
  have original : r.policy n = Original := by simp [Runner.policy]
  rw [original] at edge
  exact publicationDoesNotReserve edge res new.1 new.2

/-- A new slot follows the current authoritative verdict, never the cached
pre-edit verdict, and outranks every actual competitor for that slot. -/
theorem originalReserveSafe (r : Runner Original) (boot : Boots r) (input : InputTrace)
    (fits : FitsInputs r input) : ReserveSafe r (project r input) := by
  intro n res added
  have ordinary := noPublicationReserves r n res added
  obtain ⟨capacity, issued, row, native, key, basis, first⟩ :=
    nativeReserveUsesCandidate (originalReservationUsesNativeReserve r n res added) added.1 added.2
  have decided := (originalNativeCandidateIff r boot input fits n res.key.issue row res.route native.1.1 ordinary).mp native
  refine ⟨capacity, issued, row, decided, native.1.2.2, key, basis, ?_⟩
  intro other competitor route candidate
  have eligible := (originalNativeCandidateIff r boot input fits n other competitor route candidate.1.1 ordinary).mpr candidate
  have preferred := first other competitor route eligible
  have winnerOrdinal := originalCreationOrdinal r boot input n res.key.issue row native.1.1
  have otherOrdinal := originalCreationOrdinal r boot input n other competitor candidate.1.1
  exact (reserveOrderProjectsWins (r.state n) (project r input) res.key.issue other res.route route
    winnerOrdinal otherOrdinal).mp preferred

#print axioms originalReserveSafe

end Engine.V7.Proofs.R12b

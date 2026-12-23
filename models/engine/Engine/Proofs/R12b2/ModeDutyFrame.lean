import Engine.Contracts

namespace Engine.V7.Proofs.R12b2

open Engine.V6 Contracts OpaqueModeDrain

private theorem noEligibleFromNoSource {fleet : TimedFleet.State} {issue : IssueId} {duty : NativeDuties.Duty}
    (absent : NativeDutyDrain.source fleet duty = none) : NativeDutyDrain.eligible fleet issue duty = none := by
  unfold NativeDutyDrain.eligible
  rw [absent]
  rfl

/-- A fixture without any work/refusal/parent source at the fence carries no
new typed debt. This proof concerns every address, not a sampled duty. -/
theorem emptyDutyFence (fleet : TimedFleet.State) (issue epoch : Nat)
    (absent : ∀ duty, NativeDutyDrain.source fleet duty = none) :
    ({} : NativeDutyDrain.State).fence fleet issue .a2 epoch = {} := by
  have candidates : ∀ duty, NativeDutyDrain.eligible fleet issue duty = none := fun duty =>
    noEligibleFromNoSource (absent duty)
  have snapshots : (({} : NativeDutyDrain.State).fence fleet issue .a2 epoch).snapshots = fun _ => none := by
    funext addr
    obtain ⟨id, stamp, duty⟩ := addr
    simp [NativeDutyDrain.State.fence, candidates]
  have readers : (({} : NativeDutyDrain.State).fence fleet issue .a2 epoch).readers = fun _ => none := by
    funext addr
    obtain ⟨id, stamp, duty⟩ := addr
    simp [NativeDutyDrain.State.fence, candidates]
  exact (congrArg (fun rows => ({ snapshots := rows,
    readers := (({} : NativeDutyDrain.State).fence fleet issue .a2 epoch).readers } : NativeDutyDrain.State))
    snapshots).trans (congrArg (fun rows => ({ readers := rows } : NativeDutyDrain.State)) readers)

/-- Both frozen and late typed sources must be absent to use this empty
fixture. The ordinary typed coverage gate remains unchanged. -/
theorem emptyDutyCoverage (fleet : TimedFleet.State) (issue epoch : Nat)
    (absent : ∀ duty, NativeDutyDrain.source fleet duty = none) :
    ({} : NativeDutyDrain.State).covered fleet issue .a2 epoch := by
  constructor
  · intro duty debt found
    have no := noEligibleFromNoSource (issue := issue) (absent duty)
    simp [NativeDutyDrain.State.cut, no] at found
  · intro duty record found
    cases found

/-- Empty carries make a phase conclusion change no typed-duty field. -/
theorem emptyDutyConclusion (fleet : TimedFleet.State) (issue epoch installed : Nat) (target : Mode) :
    ({} : NativeDutyDrain.State).conclude fleet issue .a2 epoch target installed = {} := by
  have resolves (i stamp : Nat) (duty : NativeDuties.Duty) :
      ({} : NativeDutyDrain.State).resolve fleet i stamp duty = none :=
    NativeDutyDrain.State.resolveWithoutProposal rfl rfl
  have dispositions : (({} : NativeDutyDrain.State).conclude fleet issue .a2 epoch target installed).dispositions =
      fun _ => none := by
    funext addr
    obtain ⟨id, stamp, duty⟩ := addr
    simp [NativeDutyDrain.State.conclude, resolves]
  have successors : (({} : NativeDutyDrain.State).conclude fleet issue .a2 epoch target installed).successors =
      fun _ => none := by
    funext addr
    obtain ⟨id, stamp, duty⟩ := addr
    simp [NativeDutyDrain.State.conclude, resolves]
  exact (congrArg (fun rows => ({ dispositions := rows,
    successors := (({} : NativeDutyDrain.State).conclude fleet issue .a2 epoch target installed).successors } :
    NativeDutyDrain.State)) dispositions).trans
    (congrArg (fun rows => ({ successors := rows } : NativeDutyDrain.State)) successors)

#print axioms emptyDutyFence
#print axioms emptyDutyCoverage
#print axioms emptyDutyConclusion

end Engine.V7.Proofs.R12b2

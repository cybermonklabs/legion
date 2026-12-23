import Engine.Proofs.R9Wake.WakeFirstDrain

namespace Engine.V7.Contracts.Proofs.R9.WakeBody

open Engine.V6 TimedFleet WakeFirstDrain

/-- The only changes to the fleet in the recurrence are its clock and the
issue's cutover epoch. The run key, reservation and authored inputs stay put. -/
noncomputable def body (merge : OpaqueMerge.State) (clock epoch : Nat) : TimedFleet.State :=
  { (NativeDrain.reflect (before merge).fleet 0 row .a2 epoch) with now := clock }

def rowAt (epoch : Nat) : Issue := { row with modeEpoch := epoch }

def answerDebt : NativeDutyDrain.Debt := ⟨key, 0, 1, none⟩

theorem bodyRow (merge : OpaqueMerge.State) (clock epoch : Nat) :
    (NativeDrain.world (body merge clock epoch)).dispatch.issues 0 = some (rowAt epoch) := rfl

theorem otherIssueAbsent (merge : OpaqueMerge.State) (clock epoch i : Nat) (other : i ≠ 0) :
    (NativeDrain.world (body merge clock epoch)).dispatch.issues i = none := by
  change put (put (put (fun _ => none) 0 (some _)) 0 (some row)) 0 (some (rowAt epoch)) i = none
  simp [put, other]

theorem bodyCurrent (merge : OpaqueMerge.State) (clock epoch : Nat) : (body merge clock epoch).current key :=
  ⟨rowAt epoch, bodyRow merge clock epoch, rfl, Or.inl rfl⟩

private def replaceIssueTable (f : TimedFleet.State) (issues : Table IssueId Issue) : TimedFleet.State :=
  let w := NativeDrain.world f
  { f with fleet := { f.fleet with engine := { f.fleet.engine with
    world := { w with dispatch := { w.dispatch with issues } } } } }

theorem bodyAtZero (merge : OpaqueMerge.State) : body merge 0 0 = (before merge).fleet := by
  have already : (NativeDrain.world (before merge).fleet).dispatch.issues 0 = some row := rfl
  have unchanged : put (NativeDrain.world (before merge).fleet).dispatch.issues 0 (some row) =
      (NativeDrain.world (before merge).fleet).dispatch.issues := by
    funext i
    by_cases same : i = 0
    · subst i
      exact already.symm
    · simp [put, same]
  change replaceIssueTable (before merge).fleet
    (put (NativeDrain.world (before merge).fleet).dispatch.issues 0 (some row)) = (before merge).fleet
  rw [unchanged] <;> rfl

private theorem reflectOverwrite (f : TimedFleet.State) (clock epoch next : Nat) :
    NativeDrain.reflect { (NativeDrain.reflect f 0 row .a2 epoch) with now := clock }
      0 (rowAt epoch) .a2 next = { (NativeDrain.reflect f 0 row .a2 next) with now := clock } := by
  have overlay : put (put (NativeDrain.world f).dispatch.issues 0 (some (rowAt epoch)))
      0 (some (rowAt next)) = put (NativeDrain.world f).dispatch.issues 0 (some (rowAt next)) := by
    funext i
    by_cases same : i = 0 <;> simp [put, same]
  change replaceIssueTable { f with now := clock }
    (put (put (NativeDrain.world f).dispatch.issues 0 (some (rowAt epoch))) 0 (some (rowAt next))) =
    replaceIssueTable { f with now := clock }
      (put (NativeDrain.world f).dispatch.issues 0 (some (rowAt next)))
  rw [overlay]

theorem bodyReflect (merge : OpaqueMerge.State) (clock epoch next : Nat) :
    NativeDrain.reflect (body merge clock epoch) 0 (rowAt epoch) .a2 next = body merge clock next :=
  reflectOverwrite (before merge).fleet clock epoch next

theorem bodyWait {s : RuleRunner.State} {merge : OpaqueMerge.State} {clock epoch : Nat}
    (shape : s.fleet = body merge clock epoch) :
    CurrentWait s key 2 ∧ (world s).dispatch.personAnswers 2 = some () ∧ (fleet s).hasAdmittedSlot key ∧
      (world s).dispatch.obligations 4 = some ⟨key, 0, 1⟩ := by
  obtain ⟨wait, answered, held, _, _⟩ := trackedAnsweredBootCut merge
  obtain ⟨ask, committed, belongs, author, registered, intent, _⟩ := wait
  unfold CurrentWait
  simp only [world, timed, fleet, shape]
  exact ⟨⟨ask, committed, belongs, author, registered, intent, bodyCurrent merge clock epoch⟩,
    answered, held, rfl⟩

theorem noHeldGrant (merge : OpaqueMerge.State) (clock epoch id : Nat) :
    ¬ NativeDrain.HeldPendingGrant (body merge clock epoch) 0 id := by
  intro held
  obtain ⟨res, member, rfl, _, _, _, unanswered, _⟩ := held
  have only : res = _ := List.mem_singleton.mp member
  subst res
  cases unanswered

theorem notInvalidated (merge : OpaqueMerge.State) (clock epoch : Nat) :
    ¬ ∃ x, (NativeDrain.world (body merge clock epoch)).dispatch.issues 0 = some x ∧
      (answerDebt.key ≠ x.key 0 ∨ x.closed = some key ∨ ∃ stop, x.stopped = some stop ∧ stop.stopped = key) := by
  rintro ⟨x, found, invalid⟩
  rw [bodyRow] at found
  cases found
  rcases invalid with wrong | closed | ⟨_, stopped, _⟩
  · exact wrong rfl
  · cases closed
  · cases stopped

theorem onlyAnswer (merge : OpaqueMerge.State) (clock epoch : Nat) (duty : NativeDuties.Duty) :
    NativeDutyDrain.eligible (body merge clock epoch) 0 duty =
      if duty = .work 4 then some answerDebt else none := by
  classical
  by_cases same : duty = .work 4
  · subst duty
    rw [ite_eq_left rfl]
    exact NativeDutyDrain.eligibleOfSource rfl rfl (bodyCurrent merge clock epoch) ⟨_, rfl, rfl, rfl⟩
  · rw [ite_eq_right same]
    cases found : NativeDutyDrain.eligible (body merge clock epoch) 0 duty with
    | none => rfl
    | some debt =>
      have source := (NativeDutyDrain.eligibleSource found).1
      cases duty with
      | refusal id => cases source
      | parent id => cases source
      | work id =>
        have different : id ≠ 4 := fun h => same (congrArg NativeDuties.Duty.work h)
        change ((put (fun _ => none) 4 (some (⟨key, 0, 1⟩ : OwedRecord)) id).map _) = some debt at source
        simp [put, different] at source

#print axioms body
#print axioms rowAt
#print axioms answerDebt
#print axioms bodyRow
#print axioms otherIssueAbsent
#print axioms bodyCurrent
#print axioms bodyAtZero
#print axioms bodyReflect
#print axioms bodyWait
#print axioms noHeldGrant
#print axioms notInvalidated
#print axioms onlyAnswer

end Engine.V7.Contracts.Proofs.R9.WakeBody

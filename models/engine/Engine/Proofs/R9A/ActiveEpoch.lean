import Engine.Contracts

namespace Engine.V7.Contracts.Proofs.R9A

open Engine.V6 TimedFleet

/-- A new epoch can become visible in one dispatch publication, but that
publication cannot also make that new epoch active. -/
def ActiveEpochBack (before after : Table IssueId Issue) : Prop :=
  ∀ i x, after i = some x → x.active → ∃ old, before i = some old ∧ old.row.basis.epoch = x.row.basis.epoch

private theorem unchangedEpoch (rows : Table IssueId Issue) : ActiveEpochBack rows rows :=
  fun _ x found _ => ⟨x, found, rfl⟩

private theorem updatedEpoch {rows : Table IssueId Issue} {issue : IssueId} {x : Issue}
    (back : x.active → ∃ old, rows issue = some old ∧ old.row.basis.epoch = x.row.basis.epoch) :
    ActiveEpochBack rows (put rows issue (some x)) := by
  intro i row found active
  by_cases same : i = issue
  · subst i
    have sameRow : x = row := Option.some.inj (by simpa [put] using found)
    subst row
    exact back active
  · exact ⟨row, by simpa [put, same] using found, rfl⟩

private theorem grantKeepsEpoch {x row : V3.IssueRow} {basis : V3.Basis} {grant : V3.Grant}
    (committed : V3.grantAdmission x basis true = some (row, grant)) :
    x.basis.epoch = row.basis.epoch := by
  unfold V3.grantAdmission at committed
  split at committed
  · have same : x.edit .in_progress false = row := congrArg Prod.fst (Option.some.inj committed)
    rw [← same]
    simp [V3.IssueRow.edit]
  · cases committed

private theorem stopFamilyEpoch (s : World) (key : EscalationKey) (row : Issue) (actor : StopActor) :
    ActiveEpochBack s.dispatch.issues (s.stopFamily key row actor).dispatch.issues := by
  intro i x found active
  by_cases root : i = key.issue
  · subst i
    have stopped : row.withStop key actor = x := Option.some.inj (by simpa [World.stopFamily, put] using found)
    subst x
    simp [Issue.withStop, Issue.active, V3.IssueRow.edit] at active
  · by_cases child : s.stopDescendant key.issue i = true
    · cases prior : s.dispatch.issues i with
      | none => simp [World.stopFamily, put, root, child, prior] at found
      | some old =>
        by_cases closed : old.row.status = .done
        · have same : old = x := Option.some.inj (by simpa [World.stopFamily, put, root, child, prior, closed] using found)
          subst x
          exact ⟨old, rfl, rfl⟩
        · have stopped : old.withStop (old.key i) actor = x :=
            Option.some.inj (by simpa [World.stopFamily, put, root, child, prior, closed] using found)
          subst x
          simp [Issue.withStop, Issue.active, V3.IssueRow.edit] at active
    · exact ⟨x, by simpa [World.stopFamily, put, root, child] using found, rfl⟩

private theorem moveEpoch {s t : World} {p e} (move : Move s p e t) :
    ActiveEpochBack s.dispatch.issues t.dispatch.issues := by
  cases move <;> try exact unchangedEpoch _
  case create =>
    expose_names
    apply updatedEpoch
    simp [Issue.active, todo]
  case admit =>
    expose_names
    exact updatedEpoch (fun _ => ⟨x, current, grantKeepsEpoch committed⟩)
  case resume =>
    expose_names
    exact updatedEpoch (fun _ => ⟨x, found, by simp [V3.IssueRow.edit]⟩)
  case reparent =>
    expose_names
    exact updatedEpoch (fun _ => ⟨x, found, by simp [V3.IssueRow.edit]⟩)
  case recordBasis =>
    expose_names
    exact updatedEpoch (fun _ => ⟨x, existing, rfl⟩)
  case close =>
    apply updatedEpoch
    simp [Issue.active, V3.IssueRow.edit]
  case stop => exact stopFamilyEpoch _ _ _ _
  case fenceMode =>
    expose_names
    exact updatedEpoch (fun _ => ⟨x, found, rfl⟩)

private theorem answerEpoch (s : Admission.State) (r : Admission.Reservation) :
    ActiveEpochBack s.world.dispatch.issues (s.answer r).2.dispatch.issues := by
  unfold Admission.State.answer
  split
  · exact unchangedEpoch _
  · split
    · split
      · exact unchangedEpoch _
      · expose_names
        exact updatedEpoch (fun _ => ⟨_, by assumption, grantKeepsEpoch (by assumption)⟩)
    · exact unchangedEpoch _

private theorem fleetEpoch {s t : Fleet.State} {p e} (step : Fleet.Step s p e t) :
    ActiveEpochBack s.engine.world.dispatch.issues t.engine.world.dispatch.issues := by
  cases step <;> try exact unchangedEpoch _
  case engine => exact moveEpoch (Engine.V7.projectsWorldStep (by assumption))
  case admission =>
    cases ‹Admission.Step _ _ _ _› <;> try exact unchangedEpoch _
    case answer => exact answerEpoch _ _
    case stopWaiting => exact stopFamilyEpoch _ _ _ _
    case worldEvent => exact moveEpoch (by assumption)
    case external => contradiction
  case work =>
    cases ‹WorkStep _ _ _ _› <;> first
    | exact unchangedEpoch _
    | contradiction
    | exact moveEpoch (Engine.V7.projectsWorldStep (by assumption))
    | exact moveEpoch (by assumption)
  case terminal =>
    cases ‹TerminalStep _ _ _ _› <;> first
    | exact unchangedEpoch _
    | contradiction
    | exact moveEpoch (Engine.V7.projectsWorldStep (by assumption))
    | exact moveEpoch (TerminalCommit.worldMove (by assumption))

theorem timedActiveEpochBack {s t : TimedFleet.State} {p e} (step : TimedFleet.Step s p e t) :
    ActiveEpochBack (NativeDrain.world s).dispatch.issues (NativeDrain.world t).dispatch.issues :=
  fleetEpoch (TimedFleet.projectsFleet step)

#print axioms ActiveEpochBack
#print axioms timedActiveEpochBack

end Engine.V7.Contracts.Proofs.R9A

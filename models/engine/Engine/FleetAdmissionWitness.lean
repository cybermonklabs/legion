import Engine.FleetV19

namespace Engine.V7.Fleet

open Engine.V6

namespace AdmissionFixture

def empty : State := { engine := { world := {}, capacity := 1 } }
private def todo : Issue := { row := ⟨.todo, true, ⟨1, 0⟩⟩ }
private def key : EscalationKey := ⟨0, 0⟩
private def slot : Admission.Reservation := ⟨3, key, todo.row.basis, .needsGrant⟩
def created : State := { empty with engine := { empty.engine with world := {
  dispatch := {
    issues := put empty.engine.world.dispatch.issues 0 (some todo)
    parents := put empty.engine.world.dispatch.parents 0 none } } } }
def eligible : State := { created with eligibility := put created.eligibility 0 (some ⟨todo.row.basis, true⟩) }
def reserved : State := { eligible with
  engine := { eligible.engine with world := { eligible.engine.world with daemon := { slots := [0] } } }
  occupied := [slot]
  grants := put eligible.grants 3 (some slot) }
def granted : State := { reserved with
  engine := { reserved.engine with world := (reserved.admission.answer slot).2 }
  grantReplies := put reserved.grantReplies 3 (some (reserved.admission.answer slot).1) }

theorem createStep : Step empty .dispatch (.engine (.engine (.create 0))) created :=
  .engine _ _ _ _ (.engine _ _ _ _ (.create _ 0 none todo.row rfl rfl) rfl) trivial trivial

theorem eligibilityStep : Step created .dispatch (.admission (.eligibility 0)) eligible :=
  .admission _ _ _ _ (.eligibility _ 0 todo true rfl) trivial trivial

private theorem rankIsFirst : ∀ j x route, eligible.admission.candidate j x route →
    eligible.admission.precedesOrTies 0 .needsGrant j route := by
  intro j x route found
  have identified := found.1.1
  change (if j = 0 then some todo else none) = some x at identified
  by_cases same : j = 0
  · subst j
    have xIsTodo : todo = x := Option.some.inj identified
    subst x
    cases route with
    | needsGrant => exact Or.inr ⟨rfl, Or.inr ⟨rfl, Nat.le_refl _⟩⟩
    | alreadyWorking =>
      have impossible := found.2.1
      rcases impossible with active | active | active | active <;> cases active
  · simp [same] at identified

theorem reserveStep : Step eligible .daemon (.admission (.reserve 3)) reserved :=
  .admission _ _ _ _ (.reserve _ 0 3 todo .needsGrant
    ⟨⟨rfl, rfl, rfl⟩, rfl, by simp [eligible, created, empty, State.admission]⟩
    (by decide) rfl rankIsFirst) trivial ⟨0, rfl⟩

theorem grantStep : Step reserved .dispatch (.admission (.reply 3)) granted :=
  .admission _ _ _ _ (.answer _ 3 slot rfl rfl rfl) trivial trivial

theorem grantWanted : granted.admission.wanted ⟨0, 0⟩ := by
  refine ⟨{ todo with row := todo.row.edit .in_progress false }, slot, ?_, rfl, rfl, rfl, Or.inl rfl,
    ?_, Or.inr ⟨⟨0, 2⟩, rfl⟩⟩
  · exact List.mem_cons_self ..
  · rintro ⟨_, _, impossible, _⟩
    cases impossible

end AdmissionFixture

open AdmissionFixture

private def key : EscalationKey := ⟨0, 0⟩

/-- From the empty fleet, create, publish eligibility, reserve, answer the grant,
    then record the first architect intent in that same execution. -/
theorem admissionReachesArchitectAttempt :
    Step empty .dispatch (.engine (.engine (.create 0))) created ∧
    Step created .dispatch (.admission (.eligibility 0)) eligible ∧
    Step eligible .daemon (.admission (.reserve 3)) reserved ∧
    Step reserved .dispatch (.admission (.reply 3)) granted ∧
    ∃ t, Reachable t ∧ Step granted .daemon (.engine (.retryArchitect key 8)) t ∧
      t.engine.world.daemon.attempts 8 = some ⟨key, .architect, .pending⟩ := by
  have reached := Reachable.next (Reachable.next (Reachable.next (Reachable.next
    (.initial 1) createStep) eligibilityStep) reserveStep) grantStep
  obtain ⟨t, intent, written⟩ := admittedArchitectCanRecordAttempt granted key 8 reached grantWanted ⟨0, rfl⟩ rfl
  exact ⟨createStep, eligibilityStep, reserveStep, grantStep, t, .next reached intent, intent, written⟩

theorem reachableGrantWithoutAttempt :
    ∃ state, Reachable state ∧ state.admission.wanted ⟨0, 0⟩ ∧
      state.startsOpen ∧ state.engine.world.daemon.attempts = (fun _ => none) ∧
      state.engine.retries = (fun _ => none) := by
  have reached := Reachable.next (Reachable.next (Reachable.next (Reachable.next
    (.initial 1) createStep) eligibilityStep) reserveStep) grantStep
  exact ⟨granted, reached, grantWanted, ⟨0, rfl⟩, rfl, rfl⟩

end Engine.V7.Fleet

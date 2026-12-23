import Engine.Contracts

namespace Engine.V7.Contracts.Proofs.R9

open Engine.V6 TimedFleet

private def dispatchKey : EscalationKey := ⟨0, 0⟩
private def dispatchIssue : Issue := { row := ⟨.in_progress, true, ⟨2, 0⟩⟩ }
private def report (obligation : Nat) : AuthoredReport :=
  ⟨dispatchKey, 2, obligation, .workReady, 0, ⟨0, 1⟩, obligation⟩

private def twoReports (merge : OpaqueMerge.State) : RuleRunner.State := {
  fleet := { fleet := { engine := { world := {
    dispatch := {
      issues := put (fun _ => none) 0 (some dispatchIssue)
      work := fun i => if i = 0 then put (fun _ => none) ⟨0, 1⟩ (some ⟨1, 2⟩) else fun _ => none }
    daemon := { attempts := put (fun _ => none) 2 (some ⟨dispatchKey, .worker, .running⟩) }
    agents := { reports := put (put (fun _ => none) 4 (some (report 3))) 6 (some (report 7)) } } } } }
  merge
  mode := OpaqueModeDrain.initial .a2
  native := { limits := some {} } }

private abbrev workEnqueue (id : Nat) (duty : DispatchDuty) : TimedFleet.Event := .base (.work (.enqueue id duty))

private def oldEnqueueId : RuleRunner.Event → Option Nat
  | .fleet (.base (.work (.enqueue id _))) => some id
  | _ => none

private theorem enqueueEither (merge : OpaqueMerge.State) (duty : DispatchDuty)
    (ready : duty.effect.ready (world (twoReports merge))) :
    ∃ next, RuleRunner.Step Original (twoReports merge) .daemon (.fleet (workEnqueue 5 duty)) next ∧
      (fleet next).workRequests 5 = some duty ∧ world next = world (twoReports merge) := by
  let s := twoReports merge
  let nextWork := { s.fleet.fleet.work with requests := put s.fleet.fleet.workRequests 5 (some duty) }
  let nextFleet := s.fleet.afterBase (.work (.enqueue 5 duty)) (s.fleet.fleet.applyWork nextWork)
  have move : TimedFleet.Step s.fleet .daemon (workEnqueue 5 duty) nextFleet :=
    .base _ _ _ _ (.work _ _ _ _ (.enqueue _ 5 duty ready rfl (unique := by
      cases duty <;> first | trivial | exact fun _ absent => by cases absent)) trivial) trivial trivial
  have drain : Original.permitsDrainFleet s (workEnqueue 5 duty) nextFleet := by
    refine ⟨fun _ x found => ⟨x, found, rfl, rfl⟩, ?_, ?_⟩
    · rintro _ ⟨kind, id⟩ effect impossible
      cases kind <;> contradiction
    · rintro _ ⟨kind, id⟩ impossible
      cases kind <;> contradiction
  exact ⟨_, .fleet s (.native move) (by intro _ impossible; cases impossible)
    rfl trivial (Or.inl rfl) ⟨trivial, trivial⟩ drain, rfl, rfl⟩

/-- Both ready payloads can use the same fresh ID. On the competing edge,
only the old ID selector passes: the other obligation stays ready and absent
from the request table. The positive edge writes the exact target payload. -/
theorem twoReadyDutyEnqueueWitness (merge : OpaqueMerge.State) :
    ∃ before target competing : RuleRunner.State,
      RuleRunner.Step Original before .daemon (.fleet (workEnqueue 5 (.deliver 4))) target ∧
      RuleRunner.Step Original before .daemon (.fleet (workEnqueue 5 (.deliver 6))) competing ∧
      oldEnqueueId (.fleet (workEnqueue 5 (.deliver 4))) = oldEnqueueId (.fleet (workEnqueue 5 (.deliver 6))) ∧
      ¬ (∃ id, timedEvent (.fleet (workEnqueue 5 (.deliver 6))) = some (workEnqueue id (.deliver 4))) ∧
      (fleet target).workRequests 5 = some (.deliver 4) ∧
      (fleet competing).workRequests 5 = some (.deliver 6) ∧
      (DispatchDuty.deliver 4).effect.ready (world competing) := by
  have ready4 : (DispatchDuty.deliver 4).effect.ready (world (twoReports merge)) :=
    ⟨report 3, dispatchIssue, rfl, rfl, rfl, rfl, rfl, ⟨rfl, rfl, rfl, rfl, Or.inl rfl⟩⟩
  have ready6 : (DispatchDuty.deliver 6).effect.ready (world (twoReports merge)) :=
    ⟨report 7, dispatchIssue, rfl, rfl, rfl, rfl, rfl, ⟨rfl, rfl, rfl, rfl, Or.inl rfl⟩⟩
  obtain ⟨target, enacted, targetFound, _⟩ := enqueueEither merge (.deliver 4) ready4
  obtain ⟨competing, other, otherFound, frame⟩ := enqueueEither merge (.deliver 6) ready6
  refine ⟨_, target, competing, enacted, other, rfl, ?_, targetFound, otherFound, ?_⟩
  · rintro ⟨id, impossible⟩
    cases impossible
  · rw [frame]
    exact ready4

#print axioms twoReadyDutyEnqueueWitness

end Engine.V7.Contracts.Proofs.R9

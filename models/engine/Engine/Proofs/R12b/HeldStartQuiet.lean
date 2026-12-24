import Engine.Contracts

namespace Engine.V7.Proofs.R12b

open Engine.V6 Contracts TimedFleet

/-- A retained slot can coexist with a quiet start service. The native
architect guard excludes a second live architect; the worker guard requires
an actual committed request. -/
theorem noNewTimedStartsAtHeldArchitect {s t : TimedFleet.State}
    (live : ∀ key, s.fleet.hasAdmittedSlot key → LiveOrReplacing s.fleet.engine.world key)
    (noWork : ∀ key req, s.fleet.hasAdmittedSlot key → s.fleet.engine.world.dispatch.work key.issue req = none) :
    (∀ key id, ¬ TimedFleet.Step s .daemon (.start key id) t) ∧
    (∀ key id, ¬ TimedFleet.Step s .daemon (.worker key id) t) := by
  constructor
  · intro key id step
    cases step
    have unique : ¬ LiveOrReplacing s.fleet.engine.world key := by assumption
    cases ‹Fleet.Step _ _ _ _›
    exact unique (live key (by assumption : s.fleet.startsOpen ∧ s.fleet.hasAdmittedSlot key).2)
  · intro key id step
    cases step
    cases ‹Fleet.Step _ _ _ _›
    have slot : s.fleet.hasAdmittedSlot key := (by assumption : s.fleet.startsOpen ∧ s.fleet.hasAdmittedSlot key).2
    cases ‹V7.Step _ _ _ _›
    obtain ⟨req, work, found⟩ :
        ∃ req work, s.fleet.engine.world.dispatch.work key.issue req = some work := ⟨_, _, by assumption⟩
    cases (noWork key req slot).symm.trans found

#print axioms noNewTimedStartsAtHeldArchitect

end Engine.V7.Proofs.R12b

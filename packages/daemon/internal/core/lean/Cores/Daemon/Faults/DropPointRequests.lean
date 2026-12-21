import Cores.Daemon.TableWitnesses

/-! Planted fault: an Open makes its entry and asks the runner for none of its points, so no point
event ever comes. -/

namespace Daemon.Faults

open Daemon.Witness

def stepDropPointRequests (l : Limits) (t : Table) (e : TableEvent) : Table × List TableEffect :=
  let r := stepTable l t e
  (r.1, r.2.filter (·.kind ≠ "ask_point"))

theorem drop_point_requests_breaks_obligation_created : ¬ Created stepDropPointRequests := by
  rintro ⟨hmade, -⟩
  obtain ⟨x, -, -, -, -, -, -, -, -, -, -, -, -, -, heff⟩ :=
    hmade defaultLimits Table.empty (openEvent 1000 (deliver task)) rfl (by decide)
      (by simp only [OpenValid]; decide) (by decide)
  have hnone : (stepDropPointRequests defaultLimits Table.empty
      (openEvent 1000 (deliver task))).2 = [] := by decide
  rw [hnone] at heff
  cases heff

/-- info: 'Daemon.Faults.drop_point_requests_breaks_obligation_created' depends on axioms: [propext] -/
#guard_msgs in #print axioms drop_point_requests_breaks_obligation_created

end Daemon.Faults

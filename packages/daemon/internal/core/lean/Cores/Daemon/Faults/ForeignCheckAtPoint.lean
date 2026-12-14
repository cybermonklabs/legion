import Cores.Daemon.SessionsRoutes
import Cores.Daemon.SessionsRuns

/-!
# Planted fault: the step runs the owner check of another core's work point

The routing owes an owner check for the work point of an obligation no core of the step opens, which
the runner checks. The table holds a `review` obligation until 2000; at its work point the faulted
step checks its owner, so it refutes `routed_work_points`. The unchanged routing passes the work point
out with no owner check.
-/

namespace Daemon.Faults.ForeignCheckAtPoint

open Core Runs SessionsRoutes

def atPointF (req : Req) (at_ : Time) (tc : Traced × List (Time × ID)) (g : TableEffect) :
    Traced × List (Time × ID) :=
  if g.kind = "work_point" ∧ sessionsKind g.ref.kind = false then (tc.1.passTable g, tc.2 ++ [(at_, g.ref)])
  else Traced.atPoint req at_ tc g

def rules : Rules := { Rules.exact with atPoint := atPointF }

def stepF : TracedStep := stepSessionsTracedBy rules

/-- A `review` obligation, which no core of the step opens, until 2000. -/
def review : Core.Open := ⟨"review", "r1", 1, "op", "", 2000⟩

/-- The table holding it, opened at 1000. -/
def holding : SessionsState :=
  { (default : SessionsState) with
    delivery := { (default : DeliveryState) with table := (stepOpen lim.delivery.table default 1000 review).1 } }

/-- Its work point. -/
def reviewPoint : SessionsEvent := sessionsPointEvent 2000 ⟨"review", "r1", 1⟩ pointWork

set_option maxRecDepth 100000 in
theorem refutes : ¬ RoutedWorkPoints stepF := by
  intro h
  have hrun : (stepF lim holding reviewPoint).1.2 ≠ [overflowEffect lim holding] ∧
      ∃ g ∈ (stepTable lim.delivery.table holding.delivery.table reviewPoint.point).2, g.kind = "work_point" ∧
        sessionsKind g.ref.kind = false ∧ (stepF lim holding reviewPoint).2.countP (isCheckOf g.ref) = 1 := by
    decide +kernel
  obtain ⟨hnr, g, hg, hk, hs, h1⟩ := hrun
  have := ((((h lim holding reviewPoint).2 hnr rfl).1 rfl g hg hk).2.2 hs).2
  omega

set_option maxRecDepth 100000 in
theorem valid :
    let r := stepSessionsTraced lim holding reviewPoint
    LogReplays stepSessionsTraced lim holding reviewPoint ∧
      ∃ g ∈ (stepTable lim.delivery.table holding.delivery.table reviewPoint.point).2, g.kind = "work_point" ∧
        sessionsKind g.ref.kind = false ∧ (⟨"table", {}, default, g, 0⟩ : SessionsEffect) ∈ r.1.2 ∧
        r.2.countP (isCheckOf g.ref) = 0 := by
  decide +kernel

/-- info: 'Daemon.Faults.ForeignCheckAtPoint.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes
/-- info: 'Daemon.Faults.ForeignCheckAtPoint.valid' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms valid

end Daemon.Faults.ForeignCheckAtPoint

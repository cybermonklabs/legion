import Cores.ReviewDeliveryContracts
import Cores.Delivery.Faults.C5Common

/-! Executable controls for the universally proved wrong-step contracts in ReviewDeliveryContracts.
The closed runs are evaluated, not promoted to proof axioms or discharged with native_decide. -/
namespace ReviewJoin
open Delivery

def victimState : State := runOf step Witness.defaults default Faults.C5.oneTask

def unrelatedTurn : Event := Witness.turnStartedOf 3001 Witness.other 2

def unrelatedWithdrawal : Event :=
  { (default : Event) with
    kind := EventTaskWithdrawn
    «at» := 3001
    withdrawn := ⟨"not-T1", Core.TaskWithdrawn, Witness.other⟩ }

/-- The unchanged covered step renders once; dropping its render preserves its whole next state. -/
def render_control : Nat × Nat × Bool :=
  let good := step Witness.defaults Witness.busyState Witness.firstTask
  let bad := dropRender Witness.defaults Witness.busyState Witness.firstTask
  ((good.2.filter (·.kind == EffectRender)).length,
    (bad.2.filter (·.kind == EffectRender)).length, decide (good.1 = bad.1))

/-- T1 is really held; the turn is of another agent; only the wrong step emits the freshly numbered Close. -/
def close_control : Bool × Bool × Bool × Bool :=
  let good := step Witness.defaults victimState unrelatedTurn
  let bad := closeOnUnrelatedTurn Witness.defaults victimState unrelatedTurn
  (victimState.owed.contains victim,
    decide (unrelatedTurn.turn.agent ≠ Witness.worker),
    good.2.all (fun x => x.kind != EffectClose),
    bad.2.any (fun x => x.kind == EffectClose && x.close.subject == victim.subject &&
      x.id == good.1.lastEffect + 1))

/-- A different agent withdraws a different task; only the wrong step emits T1's fresh Moot. -/
def moot_control : Bool × Bool × Bool × Bool :=
  let good := step Witness.defaults victimState unrelatedWithdrawal
  let bad := mootOnUnrelatedWithdrawal Witness.defaults victimState unrelatedWithdrawal
  (decide (unrelatedWithdrawal.withdrawn.id ≠ "T1"),
    decide (unrelatedWithdrawal.withdrawn.agent ≠ Witness.worker),
    good.2.all (fun x => x.kind != EffectMoot),
    bad.2.any (fun x => x.kind == EffectMoot && x.moot.subject == victim.subject &&
      x.id == good.1.lastEffect + 1))

/-- info: (1, 0, true) -/
#guard_msgs in #eval render_control
/-- info: (true, true, true, true) -/
#guard_msgs in #eval close_control
/-- info: (true, true, true, true) -/
#guard_msgs in #eval moot_control
end ReviewJoin

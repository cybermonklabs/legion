import Cores.Notice.Cases

/-!
# A raise of an id the core holds makes a second notice

The core holds at most one notice with a given ID. The faulty step also accepts a raise of an ID
it already holds, so it publishes a replayed raise twice and violates `IdsUnique`.

`refutes` proves that the plant breaks `IdsUnique` in a run that raises notice 1 twice, and
`control` that the model holds one notice 1 there.
-/

namespace Notice.Faults.RaiseTwice

open Notice Notice.Cases

def step : StepFn := fun l s e =>
  match e with
  | .raise n t k _ =>
    let s₁ := clocked s e
    let p := publish l s₁ (fresh s₁ n t k)
    let s₂ := { s₁ with notices := s₁.notices ++ p.1.toList }
    ({ s₂ with notices := sweepNotices (settle l s₂) s₂.notices },
      p.2 ++ sweepEffects (settle l s₂) s₂.notices)
  | _ => Notice.step l s e

def evs : List Event := [ctlUp, role1 up, .raise 1 r1 .plain 0, .raise 1 r1 .plain 1]

theorem refutes : ¬ IdsUnique step := by
  intro h
  exact absurd (h l evs) (by unfold Unique; decide)

/--
info: 'Notice.Faults.RaiseTwice.refutes' depends on axioms: [propext]
-/
#guard_msgs in #print axioms refutes

theorem control : ((runOf Notice.step l State.init evs).notices.map (·.id)) = [1] ∧
    ((runOf step l State.init evs).notices.map (·.id)) = [1, 1] := by
  decide

/--
info: 'Notice.Faults.RaiseTwice.control' depends on axioms: [propext]
-/
#guard_msgs in #print axioms control

end Notice.Faults.RaiseTwice

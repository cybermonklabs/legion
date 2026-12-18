import Cores.Notice.Cases

/-!
# E4: the controller stage on the core's own clock: the outage item at the publish's time plus the keep

Before LEGION's decision of 2026-12-18 08:25Z, the controller stage kept the core's own timer: a
notice at the controller went into the outage item at its publish there plus Envoy's keep, while
Envoy kept the controller's copy on its own clock, to its keep's end and then to the walk that drops
it (`packages/envoy/cmd/listener/role_keep.go:69-84` on #10289's head `2d385593`). So a controller
session could take Envoy's kept copy after the outage item got the notice: the two clocks LEGION's
rule removes at the recipient, at the controller stage. LEGION decided that the controller stage
follows the dead-letter rule too, with the core's timer only as the bound there.

The plant: the model with its bound at the controller put back to the keep. It breaks
`ExactlyOneAtController` (`refutes`): the notice goes to the controller on role 1's dead letter at
12, Envoy keeps it there at 13, the plant writes it into the outage item at 22, 12 plus the keep,
and at 24, before the controller's copy ends at 27 (12 plus the keep plus the lag), Envoy's receipt
tells that a controller session took it; the controller took the notice throughout, so the outage
write was no at-once move. `control` proves that the model meets the same instance: it writes
nothing at 22, and the receipt at 24 ends the notice with no outage write.
-/

namespace Notice.Faults.E4ControllerKeepClock

open Notice Notice.Cases

/-- The plant's bound: the keep plus the lag at a role, the keep alone at the controller. -/
def plantBound (l : Limits) : Target → Time
  | .role _ => l.keep + l.lag
  | .controller => l.keep

def rules : Rules :=
  { Rules.model with
    settle := fun l s x =>
      if !x.awaiting && (!canSend s x || decide (x.sent + plantBound l x.target ≤ s.now)) then
        moveOn l s x
      else (some x, []) }

def step : StepFn := rules.step

def evs : List Event :=
  [ctlUp, role1 up, .raise 1 r1 .plain 0, .result 1 1 .held 1, .expired 1 r1 12,
    .result 1 2 .held 13, .tick 22, .taken 1 .controller 24]

/-- `ExactlyOneAtController` fails for the plant in `evs`: under Envoy's contract for the
controller's copy with its end at 27, the plant's first outage write after the publish to the
controller (event 4, at 12) comes at event 6, at 22, after which the controller still takes the
notice, and at event 7 a controller session takes the controller's copy. -/
theorem refutes : ¬ ExactlyOneAtController step := by
  intro h
  have htimes : ∀ e ∈ evs, e.time < 27 := by decide
  have hkeeps : EnvoyKeeps step l evs 4 1 .controller 12 27 := by
    refine ⟨fun j e _ _ he => htimes e (List.mem_of_getElem? he), fun j te _ he => ?_,
      fun j a w te _ he => ?_, Or.inl (by decide)⟩
    · have := List.mem_of_getElem? he
      simp [evs, ctlUp, role1, r1] at this
    · have := List.mem_of_getElem? he
      simp [evs, ctlUp, role1, r1] at this
  have hfirst : ∀ k', 2 ≤ k' → k' < 4 → ¬ (∃ f ∈ effectsAt step l evs k', f.escalates 1 = true) ∧
      Effect.outage 1 ∉ effectsAt step l evs k' ∧ ¬ ReachedAt step l evs k' 1 := by
    intro k' h2 h4
    obtain rfl | rfl : k' = 2 ∨ k' = 3 := by omega
    all_goals decide
  have hfirst2 : ∀ m', 4 ≤ m' → m' < 6 → Effect.outage 1 ∉ effectsAt step l evs m' ∧
      ¬ ReachedAt step l evs m' 1 := by
    intro m' h4 h6
    obtain rfl | rfl : m' = 4 ∨ m' = 5 := by omega
    all_goals decide
  exact (h l evs 2 1 1 0 4 2 10 (.expired 1 r1 12) 27 6 (.tick 22) 7
    (monotone_of_pairwise (by decide)) (by decide) (by decide) (by decide) (by decide) (by decide)
    hfirst hkeeps (by decide) (by decide) (by decide) hfirst2 (by decide)
    (Or.inr ⟨24, by decide⟩)).2.2 (by decide)

/--
info: 'Notice.Faults.E4ControllerKeepClock.refutes' depends on axioms: [propext, Quot.sound]
-/
#guard_msgs in #print axioms refutes

/-- The model meets the same instance: it writes nothing at event 6, the receipt at event 7 ends the
notice, and no event of the run writes it into the outage item. The plant writes it there at 22. -/
theorem control : effectsAt Notice.step l evs 6 = [] ∧ (stateAt Notice.step l evs 8).notices = [] ∧
    (∀ k ∈ List.range 8, ∀ f ∈ effectsAt Notice.step l evs k, f ≠ .outage 1) ∧
    effectsAt step l evs 6 = [.outage 1] := by
  decide

/--
info: 'Notice.Faults.E4ControllerKeepClock.control' depends on axioms: [propext]
-/
#guard_msgs in #print axioms control

end Notice.Faults.E4ControllerKeepClock

import Cores.Notice.Cases

/-!
# E4: the controller on the core's own clock: a notice moves on at its publish's time plus the keep

Before LEGION's decision of 2026-12-18 08:25Z, the controller kept the core's own timer: a notice at
the controller moved on at its publish there plus Envoy's keep, while Envoy kept the controller's
copy on its own clock, to its keep's end and then to the walk that drops it
(`packages/envoy/cmd/listener/role_keep.go:69-84` on #10289's head `2d385593`). So a controller
session could take Envoy's kept copy after the notice moved on: the two clocks LEGION's rule removes
at the recipient, at the controller. LEGION decided that the controller follows the dead-letter rule
too, with the core's timer only as the bound there.

The plant: the model with its bound at the controller put back to the keep. It breaks
`ExactlyOneOnExpiry` at the controller (`refutes`): a notice addressed to the controller is published
to it at 0, Envoy keeps it at 1, the plant writes it on its issue with one alert at 10, its publish's
time plus the keep, and at 12, before the controller's copy ends at 15 (the keep plus the lag),
Envoy's receipt tells that a controller session took it. The controller took the notice throughout,
so the plant's move was no at-once move, and it came at no dead letter and before the bound: the
notice reached both its recipient and its issue page. `control` proves that the model meets the same
instance: it moves nothing at 10, and the receipt at 12 ends the notice with no issue write and no
alert.

Restated from `ExactlyOneAtController`, which the owner's answer of 2026-12-19
(dispatch://INFRA-3570/ask/fb707f6b-8ac2-4358-a1b5-74b32d43ce39; LEGION's rulings of 00:49Z and
00:52-00:59Z) deleted with the controller stage. The earlier witness published a notice raised to
role 1 to the controller on role 1's dead letter, and the plant wrote it into the outage item at the
controller's keep. No notice raised to a role reaches the controller now (`ControllerNeverCarries`),
and the core writes no outage item, so the same fault is the controller's own clock for a notice
addressed to it, which `ExactlyOneOnExpiry` covers now that it states the pair over every recipient.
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

/-- Addressed to the controller and published to it at 0, kept by Envoy at 1, the plant's keep ends
at 10, and a controller session takes the kept copy at 12. -/
def evs : List Event :=
  [ctlUp, .raise 1 .controller .plain 0, .result 1 1 .held 1, .tick 10, .taken 1 .controller 12]

/-- `ExactlyOneOnExpiry` fails for the plant in `evs`: under Envoy's contract for the controller's
copy with its end at 15, the plant's first move of the notice onto its issue page comes at event 3,
at 10, after which the controller still takes the notice, and at event 4 Envoy's receipt tells that
a controller session took the kept copy. -/
theorem refutes : ¬ ExactlyOneOnExpiry step := by
  intro h
  have htimes : ∀ e ∈ evs, e.time < 15 := by decide
  have hkeeps : EnvoyKeeps step l evs 1 1 .controller 0 15 := by
    refine ⟨fun j e _ _ he => htimes e (List.mem_of_getElem? he), fun j te _ he => ?_,
      fun j a w te _ he => ?_, Or.inl (by decide)⟩
    · have := List.mem_of_getElem? he
      simp [evs, ctlUp] at this
    · have := List.mem_of_getElem? he
      simp [evs, ctlUp] at this
  have first : ∀ m', 1 ≤ m' → m' < 3 →
      ¬ MovesOn 1 (effectsAt step l evs m') ∧ ¬ ReachedAt step l evs m' 1 := by
    intro m' h1 h3
    obtain rfl | rfl : m' = 1 ∨ m' = 2 := by omega
    all_goals decide
  exact (h l evs 1 1 .controller .plain 0 15 3 (.tick 10) 4 (monotone_of_pairwise (by decide))
    (by decide) (by decide) hkeeps (by decide) (by decide) (by decide) first (by decide)
    (Or.inr ⟨12, by decide⟩)).2.2 (by decide)

/--
info: 'Notice.Faults.E4ControllerKeepClock.refutes' depends on axioms: [propext, Quot.sound]
-/
#guard_msgs in #print axioms refutes

/-- The model meets the same instance: it moves nothing at event 3, the notice still waits at the
controller after it, the receipt at event 4 ends the notice, and no event of the run writes it on its
issue or alerts it. The plant writes it on its issue with one alert at 10. -/
theorem control : effectsAt Notice.step l evs 3 = [] ∧
    MayWait (stateAt Notice.step l evs 4) .controller .plain ∧
    (stateAt Notice.step l evs 5).notices = [] ∧
    (∀ k ∈ List.range 5, ∀ f ∈ effectsAt Notice.step l evs k, f ≠ .issue 1 ∧ f ≠ .alert 1) ∧
    effectsAt step l evs 3 = [.issue 1, .alert 1] := by
  decide

/--
info: 'Notice.Faults.E4ControllerKeepClock.control' depends on axioms: [propext]
-/
#guard_msgs in #print axioms control

end Notice.Faults.E4ControllerKeepClock

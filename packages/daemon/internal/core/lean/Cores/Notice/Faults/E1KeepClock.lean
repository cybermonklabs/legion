import Cores.Notice.Cases

/-!
# E1: the core's own clock: a notice goes to the controller at its publish's time plus the keep

Today (`Cores/Notice/Step.lean` on `infra-6532/notice-9473-rows` `1ec38a9a`, `mustMove`): the core
sends a notice on from its recipient on its own timer, at its publish's time plus Envoy's keep, while
Envoy keeps its copy on its own clock, from its store time to its keep's end and then to the walk that
drops it (`packages/envoy/cmd/listener/role_keep.go:69-84` on #10289's head `2d385593`). So a session
of the recipient's role can take Envoy's kept copy after the controller got the notice: ledger row
NT-16, the two clocks LEGION's rule of 2026-12-18 04:39Z removes.

The plant: the model with its settle's bound put back to the keep, as before LEGION's rule. It breaks
`ControllerOnlyWhenDue` clause 1 (`refutes`): at 10 the recipient takes the notice, nothing refused
it and no dead letter came, before the bound at 15, and the plant sends it to the controller. It
breaks `ExactlyOneOnExpiry` (`refutes_taken`): under Envoy's contract with the drop at 15, the
raise's time plus the keep plus the lag, a session of role 1 takes the kept copy at 12, after the
plant's move at 10, which left a recipient that still takes the notice, so it was no at-once move.
`control` and `control_taken` prove that the model meets the same instances: it moves nothing on at
10, and the take at 12 ends the notice with no publish to the controller and no outage write.
-/

namespace Notice.Faults.E1KeepClock

open Notice Notice.Cases

def rules : Rules :=
  { Rules.model with
    settle := fun l s x =>
      if !x.awaiting && (!canSend s x || decide (x.sent + l.keep ≤ s.now)) then moveOn l s x
      else (some x, []) }

def step : StepFn := rules.step

/-- Published to role 1 at 0, kept by Envoy at 1, the plant's keep ends at 10, and a session of
role 1 takes the kept copy at 12. -/
def evs : List Event :=
  [ctlUp, role1 up, .raise 1 r1 .plain 0, .result 1 1 .held 1, .tick 10, .result 1 1 .reached 12]

/-- Clause 1 fails for the plant in `evs`: its first move of the notice on from its recipient comes
at event 4, at 10, after which the recipient still takes it, with no refusal and no dead letter, and
before the raise's time plus the bound, 15. -/
theorem refutes : ¬ ControllerOnlyWhenDue step := by
  intro h
  have first : ∀ m', 2 ≤ m' → m' < 4 →
      ¬ MovesOn 1 r1 .plain (effectsAt step l evs m') ∧ ¬ ReachedAt step l evs m' 1 := by
    intro m' h2 h4
    obtain rfl | rfl : m' = 2 ∨ m' = 3 := by omega
    all_goals decide
  exact absurd (h.1 l evs 2 1 r1 .plain 0 4 (.tick 10)
    (monotone_of_pairwise (by decide)) (by decide) (by decide) (by decide) (by decide) (by decide)
    first) (by decide)

/--
info: 'Notice.Faults.E1KeepClock.refutes' depends on axioms: [propext, Quot.sound]
-/
#guard_msgs in #print axioms refutes

/-- The model meets the same instance of clause 1: it does not move the notice on at event 4, and
the notice still waits at its recipient after it. The plant sends it to the controller there. -/
theorem control : ¬ MovesOn 1 r1 .plain (effectsAt Notice.step l evs 4) ∧
    MayWait (stateAt Notice.step l evs 5) r1 .plain ∧ effectsAt Notice.step l evs 4 = [] ∧
    effectsAt step l evs 4 = [.escalate 1 2] := by
  decide

/--
info: 'Notice.Faults.E1KeepClock.control' depends on axioms: [propext]
-/
#guard_msgs in #print axioms control

/-- `ExactlyOneOnExpiry` fails for the plant in `evs`: under Envoy's contract with the drop at 15,
the plant's first move of the notice on from its recipient comes at event 4, at 10, after which
role 1 still takes the notice, and at event 5 a session of role 1 takes attempt 1, which the plant
delivered at event 2. -/
theorem refutes_taken : ¬ ExactlyOneOnExpiry step := by
  intro h
  have htimes : ∀ e ∈ evs, e.time < 15 := by decide
  have hkeeps : EnvoyKeeps step l evs 2 1 r1 0 15 := by
    refine ⟨fun j e _ _ he => htimes e (List.mem_of_getElem? he), fun j te _ he => ?_,
      fun j a w te _ he => ?_, by decide⟩
    · have := List.mem_of_getElem? he
      simp [evs, ctlUp, role1] at this
    · have := List.mem_of_getElem? he
      simp [evs, ctlUp, role1] at this
  have first : ∀ m', 2 ≤ m' → m' < 4 →
      ¬ MovesOn 1 r1 .plain (effectsAt step l evs m') ∧ ¬ ReachedAt step l evs m' 1 := by
    intro m' h2 h4
    obtain rfl | rfl : m' = 2 ∨ m' = 3 := by omega
    all_goals decide
  have h2 : effectsAt step l evs 2 = [.deliver 1 1 1] := by decide
  exact (h l evs 2 1 1 .plain 0 15 4 (.tick 10) 5 (monotone_of_pairwise (by decide)) (by decide)
    (by decide) hkeeps (by decide) (by decide) (by decide) first (by decide)
    (Or.inl ⟨1, 12, 2, by decide, by decide, by decide, by rw [h2]; decide⟩)).2.2 (by decide)

/--
info: 'Notice.Faults.E1KeepClock.refutes_taken' depends on axioms: [propext, Quot.sound]
-/
#guard_msgs in #print axioms refutes_taken

/-- The model meets the same instance: in `evs` it never publishes notice 1 to the controller nor
writes it into the outage item, and the take at event 5 ends it. -/
theorem control_taken : (∀ k ∈ List.range 6, ∀ f ∈ effectsAt Notice.step l evs k,
      f.escalates 1 = false ∧ f ≠ .outage 1) ∧
    (stateAt Notice.step l evs 6).notices = [] ∧ effectsAt step l evs 5 = [] := by
  decide

/--
info: 'Notice.Faults.E1KeepClock.control_taken' depends on axioms: [propext]
-/
#guard_msgs in #print axioms control_taken

end Notice.Faults.E1KeepClock

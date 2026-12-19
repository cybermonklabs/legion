import Cores.Notice.Cases

/-!
# F3: a notice to an architect whose start is coming waits as long as that start does

Today: an architect whose claim ended, with a start that brings it work queued or its claim made
since (`architectComing`, `notice_routing.go:466-491`), holds the notice (`notice_exceptions.go:268-275`)
for as long as that start takes; a start that waits in the admission line without end makes this
wait without end too [INFERENCE in `notices-read.md`].

The plant: a notice to a startable holder is published and a start asked, and it then waits there
with no keep while the holder stays startable. It breaks `NoticeReachesSomeone` clause 6: in a run
whose every publish is answered within 1 ms (`AnswersWithin`, `R` = 1), at 16, its raise's time plus
the bound at its recipient plus `R`, the plant has not moved it on, where the model writes it on its
issue with one alert. Restated from "sends it to the controller": no agent carries a notice, so a
notice that reached no session within the bound goes onto its issue page (the owner's answer of
2026-12-19, dispatch://INFRA-3570/ask/fb707f6b-8ac2-4358-a1b5-74b32d43ce39). `refutes` proves that
the plant breaks clause 6 in this run, and `control` that the model meets the same instance of it.
-/

namespace Notice.Faults.F3ComingWaits

open Notice Notice.Cases

def rules : Rules :=
  { Rules.model with
    settle := fun l s x =>
      if (holderOf s x.target).startable then
        if canSend s x then (some x, []) else moveOn l s x
      else settle l s x }

def step : StepFn := rules.step

def evs : List Event := [ctlUp, role1 startable, .raise 1 r1 .plain 0, .result 1 1 .held 1, .tick 16]

/-- Clause 6 fails for the plant in `evs`, whose every publish is answered within 1 ms: from the
raise (event 2, at 0) to event 4 (at 16, the raise's time plus the bound plus 1), no session takes
the notice and the plant does not move it on. -/
theorem refutes : ¬ NoticeReachesSomeone step := by
  intro h
  obtain ⟨m, hi, hj, hm⟩ := h.2.2.2.2.2.1 l evs 1 2 1 r1 .plain 0 4 (.tick 16)
    (monotone_of_pairwise (by decide)) (by decide) (by decide) (by decide) (by decide) (by decide)
    (by decide)
  obtain rfl | rfl | rfl : m = 2 ∨ m = 3 ∨ m = 4 := by omega
  all_goals exact absurd hm (by decide)

/--
info: 'Notice.Faults.F3ComingWaits.refutes' depends on axioms: [propext, Quot.sound]
-/
#guard_msgs in #print axioms refutes

/-- The model meets the same instance of clause 6: it writes the notice on its issue with one alert
at event 4. The plant delivers it and asks a start at its raise, then does nothing at 16. -/
theorem control : heldAt Notice.step l evs 2 1 = none ∧
    MovesOn 1 (effectsAt Notice.step l evs 4) ∧
    effectsAt step l evs 2 = [.deliver 1 1 1 10, .start 1 r1] ∧ effectsAt step l evs 4 = [] ∧
    effectsAt Notice.step l evs 4 = [.issue 1, .alert 1] := by
  decide

/--
info: 'Notice.Faults.F3ComingWaits.control' depends on axioms: [propext]
-/
#guard_msgs in #print axioms control

end Notice.Faults.F3ComingWaits

import Cores.Notice.Cases

/-!
# F2: the fence: each later notice to an architect waits behind the oldest unfinished one

Today: a notice to an architect is not published while an older notice to the same architect is
unfinished (`notice_routing.go:315-354`, `outbox.go:3046-3072`), so F1 holds every later notice too.
Prod: 8 rows behind BET-661's for 15 hours (`prod-triage.md:162`, `:214`).

The plant: a notice raised while another notice to its target is held waits unpublished; it is
published, with its keep starting then, once no earlier held notice waits at that target. It breaks
`NoticeReachesSomeone` clause 6: notice 2, raised at 1 behind notice 1, is published at 16 and has
not moved on at 16, its raise's time plus the bound at its recipient, where the model sends it to
the controller then.
`refutes` proves that the plant breaks clause 6 in this run, and `control` that the model meets the
same instance of it.
-/

namespace Notice.Faults.F2Fence

open Notice Notice.Cases

/-- An earlier notice the core holds waits at `x`'s target. -/
def fenced (s : State) (x : Notice) : Bool :=
  (s.notices.takeWhile (fun y => y.id != x.id)).any fun y => y.target == x.target

def rules : Rules :=
  { Rules.model with
    raise := fun l s x => if fenced s x then (some x, []) else publish l s x
    settle := fun l s x =>
      if x.attempts = 0 then
        if fenced s x then (some x, []) else publish l s { x with sent := s.now }
      else settle l s x }

def step : StepFn := rules.step

def evs : List Event := [ctlUp, role1 up, .raise 1 r1 .plain 0, .raise 2 r1 .plain 1, .tick 15, .tick 16]

/-- Clause 6 fails for the plant in `evs`: from the raise of notice 2 (event 3, at 1) to event 5 (at
16, the raise's time plus the bound), no session takes notice 2 and the plant does not move it on. -/
theorem refutes : ¬ NoticeReachesSomeone step := by
  intro h
  obtain ⟨m, hi, hj, hm⟩ := h.2.2.2.2.2.1 l evs 3 2 r1 .plain 1 5 (.tick 16)
    (monotone_of_pairwise (by decide)) (by decide) (by decide) (by decide) (by decide) (by decide)
  obtain rfl | rfl | rfl : m = 3 ∨ m = 4 ∨ m = 5 := by omega
  all_goals exact absurd hm (by decide)

/--
info: 'Notice.Faults.F2Fence.refutes' depends on axioms: [propext, Quot.sound]
-/
#guard_msgs in #print axioms refutes

/-- The model meets the same instance of clause 6: it sends notice 2 to the controller at event 5.
The plant takes no act on notice 2 until it delivers it at event 5. -/
theorem control : heldAt Notice.step l evs 3 2 = none ∧
    MovesOn 2 r1 .plain (effectsAt Notice.step l evs 5) ∧
    effectsAt step l evs 3 = [] ∧ effectsAt step l evs 4 = [.escalate 1 2] ∧
    effectsAt step l evs 5 = [.deliver 2 1 1] ∧ effectsAt Notice.step l evs 5 = [.escalate 2 2] := by
  decide

/--
info: 'Notice.Faults.F2Fence.control' depends on axioms: [propext]
-/
#guard_msgs in #print axioms control

end Notice.Faults.F2Fence

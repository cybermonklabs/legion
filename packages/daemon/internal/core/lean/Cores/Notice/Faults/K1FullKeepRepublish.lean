import Cores.Notice.Cases

/-!
# K1: each publish asks Envoy for the whole keep again

Before LEGION's fix of 2026-12-18, each publish asked Envoy to keep the notice for the whole keep,
counted from that publish, while the core's bound ran from the first publish at the target. A failed
publish went again until that bound, so a copy of a late republish outlived it: ProtocolModels'
Quint model found this as `core-bound-from-sent` (#10368), and the controller could get the notice
while a session of the role could still take the copy.

The plant: the model with each publish asking for the whole keep, and a failed answer publishing
again whenever the bound has not ended. It breaks `KeptWithinBound` (`refutes`): the publish of
attempt 2 at 9, one millisecond before the keep from the first publish at 0 ends, asks for 10 ms,
so Envoy's copy ends at 19, four past the notice's bound at 15. `control` proves that the model
meets the same instance: its republish asks for 1 ms, the time left, so the copy ends at 10, within
the bound; and `control_no_publish` that the model publishes nothing once that time is gone, where
the plant publishes again at 10 and asks for a keep that ends at 20.
-/

namespace Notice.Faults.K1FullKeepRepublish

open Notice Notice.Cases

/-- The plant's publish: the whole keep again, counted from now. -/
def fullKeep (l : Limits) (_s : State) (x : Notice) : List Effect :=
  match x.target with
  | .role r => [.deliver x.id r x.attempts l.keep]
  | .controller => [.escalate x.id x.attempts]

def plantPublish (l : Limits) (s : State) (x : Notice) : Option Notice × List Effect :=
  if canSend s x then (some (bump x), fullKeep l s (bump x) ++ startFor s (bump x))
  else moveOn l s x

def rules : Rules :=
  { Rules.model with
    raise := plantPublish
    result := fun l s x o =>
      match o with
      | .refused _ => moveOn l s x
      | .failed => if mustMove l s (answered x) then moveOn l s x else plantPublish l s x
      | _ => onResult l s x o }

def step : StepFn := rules.step

/-- Published to role 1 at 0, its answer `failed` at 9: one millisecond of the keep is left. -/
def evs : List Event := [ctlUp, role1 up, .raise 1 r1 .plain 0, .result 1 1 .failed 9]

/-- Published to role 1 at 0, its answer `failed` at 10: no keep is left, and the bound at 15 has
not ended. -/
def evsNone : List Event := [ctlUp, role1 up, .raise 1 r1 .plain 0, .result 1 1 .failed 10]

/-- `KeptWithinBound` fails for the plant in `evs`: its republish at 9 asks Envoy for the whole keep
of 10 ms, so the copy ends at 19, where the notice's first publish at 0 bounds it to 10. -/
theorem refutes : ¬ KeptWithinBound step := by
  intro h
  have h3 : effectsAt step l evs 3 = [.deliver 1 1 2 10] := by decide
  obtain ⟨y, hy, ht, hs, hb⟩ := h.2 l evs 3 1 1 2 10 (.result 1 1 .failed 9)
    (monotone_of_pairwise (by decide)) (by rw [h3]; simp) (by decide)
  have hy4 : heldAt step l evs (3 + 1) 1 = some ⟨1, r1, .plain, 0, 2, false, 0, true⟩ := by decide
  rw [hy4] at hy
  obtain rfl := (Option.some.inj hy).symm
  exact absurd hb (by decide)

/--
info: 'Notice.Faults.K1FullKeepRepublish.refutes' depends on axioms: [propext, Quot.sound]
-/
#guard_msgs in #print axioms refutes

/-- The model meets the same instance: its republish at 9 asks for 1 ms, the time left of the keep
from the first publish at 0, so Envoy's copy ends at 10, within the notice's bound at 15. -/
theorem control : effectsAt Notice.step l evs 3 = [.deliver 1 1 2 1] ∧
    effectsAt step l evs 3 = [.deliver 1 1 2 10] := by
  decide

/--
info: 'Notice.Faults.K1FullKeepRepublish.control' depends on axioms: [propext]
-/
#guard_msgs in #print axioms control

/-- With no keep left, at 10, the model publishes nothing and the notice waits at role 1 for its
bound; the plant publishes again and asks for a keep that ends at 20. -/
theorem control_no_publish : effectsAt Notice.step l evsNone 3 = [] ∧
    ((stateAt Notice.step l evsNone 4).notices.map (fun x => (x.id, x.target, x.sent))) =
      [(1, r1, 0)] ∧
    effectsAt step l evsNone 3 = [.deliver 1 1 2 10] := by
  decide

/--
info: 'Notice.Faults.K1FullKeepRepublish.control_no_publish' depends on axioms: [propext]
-/
#guard_msgs in #print axioms control_no_publish

end Notice.Faults.K1FullKeepRepublish

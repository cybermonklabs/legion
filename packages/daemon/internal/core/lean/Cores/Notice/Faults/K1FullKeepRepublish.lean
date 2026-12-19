import Cores.Notice.Cases

/-!
# K1: each publish asks Envoy for the whole keep again

Before LEGION's fix of 2026-12-18, each publish asked Envoy to keep the notice for the whole keep,
counted from that publish, while the core's bound ran from the notice's first publish. A failed
publish went again until that bound, so a copy of a late republish outlived it: ProtocolModels'
Quint model found this as `core-bound-from-sent` (#10368), and the notice could move on while a
session of its recipient could still take the copy. LEGION's rule (2) covers the controller too: a
republish to the controller asks for the time left as well.

The plant: the model with each publish, to a role or to the controller, asking for the whole keep,
and a failed answer publishing again whenever the bound has not ended. It breaks `KeptWithinBound`
at both kinds of recipient:

- at a role (`refutes`): the publish of attempt 2 at 9, one millisecond before the keep from the
  first publish at 0 ends, asks for 10 ms, so Envoy's copy ends at 19, four past the notice's
  bound at 15. `control`: the model's republish asks for 1 ms, so the copy ends at 10;
  `control_no_publish`: the model publishes nothing once that time is gone, where the plant
  publishes again at 10 and asks for a keep that ends at 20.
- at the controller (`refutes_ctl`): a notice addressed to the controller is published there at 0,
  its publish fails at 9, one millisecond before the keep from 0 ends, and the plant's republish
  asks for 10 ms, so Envoy's controller copy ends at 19, four past the notice's bound at 15.
  `control_ctl`: the model's republish asks for 1 ms, so the copy ends at 10; and with the failure
  at 10, no keep left, the model publishes nothing and writes the notice on its issue with one
  alert at the bound, 15, where the plant publishes again and asks for a keep that ends at 20.

Restated for the owner's answer of 2026-12-19
(dispatch://INFRA-3570/ask/fb707f6b-8ac2-4358-a1b5-74b32d43ce39, with LEGION's rulings of 00:49Z
and 00:52-00:59Z): no agent carries a notice, the controller included, so a notice raised to a role
no longer goes on to the controller at its bound. `refutes_ctl` and `control_ctl` used such a notice,
sent to the controller at 15, and the outage write at the controller's bound; they now use a notice
addressed to the controller, the one notice the controller still gets, and the model's move at its
bound is now the issue write with its alert. `refutes` and its controls are as before; the
witness's notice lost its `escalated` field with the controller stage.
-/

namespace Notice.Faults.K1FullKeepRepublish

open Notice Notice.Cases

/-- The plant's publish: the whole keep again, counted from now, at either target. -/
def fullKeep (l : Limits) (_s : State) (x : Notice) : List Effect :=
  match x.target with
  | .role r => [.deliver x.id r x.attempts l.keep]
  | .controller => [.escalate x.id x.attempts l.keep]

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

/-- A notice addressed to the controller, published there at 0; its publish fails at 9, one
millisecond before the keep from 0 ends. -/
def evsCtl : List Event := [ctlUp, .raise 1 .controller .plain 0, .result 1 1 .failed 9]

/-- The same, its publish failing at 10: no keep left; then its bound, 15. -/
def evsCtlNone : List Event :=
  [ctlUp, .raise 1 .controller .plain 0, .result 1 1 .failed 10, .tick 15]

/-- `KeptWithinBound` fails for the plant in `evs`: its republish at 9 asks Envoy for the whole keep
of 10 ms, so the copy ends at 19, where the notice's first publish at 0 bounds it to 10. -/
theorem refutes : ¬ KeptWithinBound step := by
  intro h
  have h3 : effectsAt step l evs 3 = [.deliver 1 1 2 10] := by decide
  obtain ⟨y, hy, ht, hs, hb⟩ := h.2 l evs 3 1 r1 (.deliver 1 1 2 10) 10 (.result 1 1 .failed 9)
    (monotone_of_pairwise (by decide)) (by rw [h3]; simp) (by decide) (by decide)
  have hy4 : heldAt step l evs (3 + 1) 1 = some ⟨1, r1, .plain, 0, 2, 0, true⟩ := by decide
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

/-- `KeptWithinBound` fails for the plant at the controller in `evsCtl`: its republish there at 9
asks Envoy for the whole keep of 10 ms, so the controller's copy ends at 19, where the notice's first
publish at 0 bounds it to 10. -/
theorem refutes_ctl : ¬ KeptWithinBound step := by
  intro h
  have h2 : effectsAt step l evsCtl 2 = [.escalate 1 2 10] := by decide
  obtain ⟨y, hy, ht, hs, hb⟩ := h.2 l evsCtl 2 1 .controller (.escalate 1 2 10) 10
    (.result 1 1 .failed 9) (monotone_of_pairwise (by decide)) (by rw [h2]; simp) (by decide)
    (by decide)
  have hy3 : heldAt step l evsCtl (2 + 1) 1 = some ⟨1, .controller, .plain, 0, 2, 0, true⟩ := by
    decide
  rw [hy3] at hy
  obtain rfl := (Option.some.inj hy).symm
  exact absurd hb (by decide)

/--
info: 'Notice.Faults.K1FullKeepRepublish.refutes_ctl' depends on axioms: [propext, Quot.sound]
-/
#guard_msgs in #print axioms refutes_ctl

/-- The model meets the same instance at the controller: its republish at 9 asks for 1 ms, the time
left of the keep from the first publish at 0, so the controller's copy ends at 10, within the
notice's bound at 15. With the failure at 10, no keep left, it publishes nothing and the notice
waits at the controller, and its bound at 15 writes it on its issue with one alert; the plant
publishes again at 10 and asks for a keep that ends at 20. -/
theorem control_ctl : effectsAt Notice.step l evsCtl 2 = [.escalate 1 2 1] ∧
    effectsAt step l evsCtl 2 = [.escalate 1 2 10] ∧
    effectsAt Notice.step l evsCtlNone 2 = [] ∧
    ((stateAt Notice.step l evsCtlNone 3).notices.map (fun x => (x.id, x.target, x.sent))) =
      [(1, .controller, 0)] ∧
    effectsAt Notice.step l evsCtlNone 3 = [.issue 1, .alert 1] ∧
    effectsAt step l evsCtlNone 2 = [.escalate 1 2 10] := by
  decide

/--
info: 'Notice.Faults.K1FullKeepRepublish.control_ctl' depends on axioms: [propext]
-/
#guard_msgs in #print axioms control_ctl

end Notice.Faults.K1FullKeepRepublish

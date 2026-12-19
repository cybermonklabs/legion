import Cores.Notice.Cases

/-!
# G1: a publish asks Envoy for a keep that is not a whole number of grains

Envoy takes `keep_for` only in whole minutes, from one minute up (`ParseKeepFor`,
`packages/envoy/internal/bus/kept_expiry.go:69-81` on `origin/main` `6ad3bb3e`), and keys its kept
lanes by those minutes (`keptRoleForSubject`, `stream.go:566-570`). The rule of `d8179a35` asked for
the keep left in milliseconds, and published again while any of it was left, so a republish could
ask for a part of a minute, or for less than one, which Envoy refuses or cannot key.

The plant: the model with each publish asking for the keep left unfloored, and a failed answer
publishing again while any keep is left (the rule of `d8179a35`). Under limits with a grain of 2
(`lg`: keep 10, a whole number of grains; lag 5), it breaks `KeepInGrains` (`refutes`): its
republish at 9 asks for 1, less than one grain. `control` proves that the model meets the same
instance: at 9 less than one grain is left, so it publishes nothing and the notice waits at role 1
for its bound or its dead letter. `control_floor`: at 3 the model asks for 6, seven floored to the
grain, where the plant asks for 7, a part of a grain.
-/

namespace Notice.Faults.G1SubGrainKeep

open Notice Notice.Cases

/-- Limits with a grain of 2: a keep of 10, five grains, and a lag of 5. -/
def lg : Limits := ⟨10, 5, 2⟩

/-- The plant's publish: the keep left, unfloored. -/
def rawSendTo (l : Limits) (s : State) (x : Notice) : List Effect :=
  match x.target with
  | .role r => [.deliver x.id r x.attempts (x.sent + l.keep - s.now)]
  | .controller => [.escalate x.id x.attempts (x.sent + l.keep - s.now)]

def plantPublish (l : Limits) (s : State) (x : Notice) : Option Notice × List Effect :=
  if canSend s x then (some (bump x), rawSendTo l s (bump x) ++ startFor s (bump x))
  else moveOn l s x

def rules : Rules :=
  { Rules.model with
    raise := plantPublish
    result := fun l s x o =>
      match o with
      | .failed =>
        if mustMove l s (answered x) then moveOn l s x
        else if decide (s.now < x.sent + l.keep) then plantPublish l s x
        else (some (answered x), [])
      | _ => onResult l s x o }

def step : StepFn := rules.step

/-- Published to role 1 at 0 with a keep of 10; its answer `failed` at 9: 1 left, under one grain. -/
def evs : List Event := [ctlUp, role1 up, .raise 1 r1 .plain 0, .result 1 1 .failed 9]

/-- The same, its answer `failed` at 3: 7 left, three grains and a part. -/
def evsPart : List Event := [ctlUp, role1 up, .raise 1 r1 .plain 0, .result 1 1 .failed 3]

/-- `KeepInGrains` fails for the plant in `evs` under `lg`: its republish at 9 asks Envoy for 1, less
than one grain of 2. -/
theorem refutes : ¬ KeepInGrains step := by
  intro h
  have h3 : effectsAt step lg evs 3 = [.deliver 1 1 2 1] := by decide
  exact absurd (h.2 lg evs 3 1 r1 (.deliver 1 1 2 1) 1 (by decide) (by rw [h3]; simp) (by decide))
    (by decide)

/--
info: 'Notice.Faults.G1SubGrainKeep.refutes' depends on axioms: [propext]
-/
#guard_msgs in #print axioms refutes

/-- The model meets the same instance: at 9, under one grain left, it publishes nothing, and the
notice waits at role 1 under its first publish's keep; the plant asks for 1. -/
theorem control : effectsAt Notice.step lg evs 3 = [] ∧
    ((stateAt Notice.step lg evs 4).notices.map (fun x => (x.id, x.target, x.sent))) =
      [(1, r1, 0)] ∧
    effectsAt step lg evs 3 = [.deliver 1 1 2 1] := by
  decide

/--
info: 'Notice.Faults.G1SubGrainKeep.control' depends on axioms: [propext]
-/
#guard_msgs in #print axioms control

/-- At 3 the model asks for 6, the keep left floored to the grain, a whole number of grains; the
plant asks for 7. -/
theorem control_floor : effectsAt Notice.step lg evsPart 3 = [.deliver 1 1 2 6] ∧
    effectsAt step lg evsPart 3 = [.deliver 1 1 2 7] := by
  decide

/--
info: 'Notice.Faults.G1SubGrainKeep.control_floor' depends on axioms: [propext]
-/
#guard_msgs in #print axioms control_floor

end Notice.Faults.G1SubGrainKeep

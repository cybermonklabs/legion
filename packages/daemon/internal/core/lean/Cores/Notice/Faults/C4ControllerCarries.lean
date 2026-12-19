import Cores.Notice.Cases

/-!
# C4: a notice its recipient cannot take is published to the controller

Before the owner's answer of 2026-12-19, a plain notice addressed to a role that had to leave its
recipient went to the project's controller when the controller took it: the model's move published
it there as the next stage, under the controller's keep from now (`toController` and `moveOn`,
`Cores/Notice/Step.lean:84-86` and `:98-105` at `8da56c1b`), and NoticeCore's runner carries that
publish out to the controller's role topic (`case notice.Escalate`,
`packages/daemon/internal/daemon/notice_core.go:293-296`, and `escalate`, `:783-789`, on
`origin/infra-3570/notice-core` `d9ea37c8`). The owner's answer
(dispatch://INFRA-3570/ask/fb707f6b-8ac2-4358-a1b5-74b32d43ce39) and LEGION's restatement of 00:49Z
removed the controller as a carrier: such a notice now goes onto its issue page with one alert, and
the controller gets only a notice addressed to it.

The plant: where a plain notice addressed to a role must move and the controller takes it, the move
publishes it to the controller with the effect the earlier move gave (attempt one past the notice's,
asking Envoy for the whole keep floored to the grain, since that move started the controller's keep
now). The notice then leaves the core, since no field holds it at the controller any more. Every
other move is the model's, and the plant moves a notice wherever the model does: at its raise, at a
refusal or a failed answer, at Envoy's dead letter, and at a settle. It breaks
`ControllerNeverCarries` clause 1: at the raise of a notice to a suspended owner while the controller
runs, the step publishes the notice to the controller, though its recipient is role 1.

- `refutes`: clause 1 fails for the plant at that raise.
- `control`: the model meets the same instance of clause 1: at that raise it writes the notice on
  its issue with its alert, publishes nothing to the controller and holds nothing; the plant
  publishes it to the controller and holds nothing either.
- `control_delivered`: a notice its recipient takes is delivered by both, so the plant differs from
  the model only at the move.
- `control_upgrade`: an upgrade notice its recipient cannot take goes onto its issue page with one
  alert under both: the plant, as the earlier model did, never sends an upgrade notice to the
  controller.
-/

namespace Notice.Faults.C4ControllerCarries

open Notice Notice.Cases

/-- The plant's move: a plain notice addressed to a role goes to the controller when the controller
takes it, published there under the whole keep floored to the grain, as the earlier model's
`toController` asked, and is held no more; every other notice moves as the model moves it. -/
def carry (l : Limits) (s : State) (x : Notice) : Option Notice × List Effect :=
  match x.kind, x.to with
  | .plain, .role _ =>
    if s.controller.takes then (none, [.escalate x.id (x.attempts + 1) (l.floor l.keep)])
    else moveOn l s x
  | _, _ => moveOn l s x

/-- The model with each move made by `carry`. -/
def rules : Rules :=
  { Rules.model with
    raise := fun l s x => if canSend s x then publish l s x else carry l s x
    result := fun l s x o =>
      match o with
      | .refused _ => carry l s x
      | .failed => if mustMove l s (answered x) then carry l s x else onResult l s x .failed
      | _ => onResult l s x o
    expire := fun l s x t =>
      if x.target = t ∧ x.awaiting = false then carry l s x else (some x, [])
    settle := fun l s x => if mustMove l s x then carry l s x else (some x, []) }

def step : StepFn := rules.step

/-- Role 1's owner is suspended, and the controller runs. -/
def before : State := after [ctlUp, role1 (held .suspended)]
def raise : Event := .raise 1 r1 .plain 0

/-- Clause 1 fails for the plant at the raise of a notice to a suspended owner while the controller
runs: the step publishes the notice to the controller, whose recipient is role 1. -/
theorem refutes : ¬ ControllerNeverCarries step := by
  intro h
  exact absurd (h.1 l before raise 1 1 10 (by unfold Unique; decide) (by decide)).1 (by decide)

/--
info: 'Notice.Faults.C4ControllerCarries.refutes' depends on axioms: [propext]
-/
#guard_msgs in #print axioms refutes

/-- The model meets the same instance of clause 1: the notice's recipient is role 1, and the step
writes it on its issue with its alert, publishes nothing to the controller, and holds nothing. The
plant publishes it to the controller and holds nothing. -/
theorem control : recipientOf before raise 1 = some r1 ∧
    (Notice.step l before raise).2 = [.issue 1, .alert 1] ∧
    ¬ (∃ f ∈ (Notice.step l before raise).2, f.escalates 1 = true) ∧
    (Notice.step l before raise).1.notices = [] ∧
    (step l before raise).2 = [.escalate 1 1 10] ∧ (step l before raise).1.notices = [] := by
  decide

/--
info: 'Notice.Faults.C4ControllerCarries.control' depends on axioms: [propext]
-/
#guard_msgs in #print axioms control

/-- Role 1 runs, and the controller runs. -/
def beforeUp : State := after [ctlUp, role1 up]

/-- A notice its recipient takes: the plant delivers it as the model does. -/
theorem control_delivered : (Notice.step l beforeUp raise).2 = [.deliver 1 1 1 10] ∧
    (step l beforeUp raise).2 = [.deliver 1 1 1 10] := by
  decide

/--
info: 'Notice.Faults.C4ControllerCarries.control_delivered' depends on axioms: [propext]
-/
#guard_msgs in #print axioms control_delivered

/-- Role 1's start failed, and the controller runs. -/
def beforeFailed : State := after [ctlUp, role1 (held .notStartable)]
def raiseUpgrade : Event := .raise 1 r1 .upgrade 0

/-- An upgrade notice its recipient cannot take: the plant writes it on its issue with one alert, as
the model does, and publishes nothing to the controller. -/
theorem control_upgrade : (Notice.step l beforeFailed raiseUpgrade).2 = [.issue 1, .alert 1] ∧
    (step l beforeFailed raiseUpgrade).2 = [.issue 1, .alert 1] := by
  decide

/--
info: 'Notice.Faults.C4ControllerCarries.control_upgrade' depends on axioms: [propext]
-/
#guard_msgs in #print axioms control_upgrade

end Notice.Faults.C4ControllerCarries

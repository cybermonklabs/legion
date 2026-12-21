import Cores.Notice.Frame

/-!
# Notice carrier failures

Envoy and the issue/alert carriers answer different operations. By the time the runner tries to
write an issue message or send its alert, the notice has left the Envoy lifecycle. Failure of either
write contributes to the same project outage; it cannot reopen the notice or route it to a session.
The project outage collector combines contributions. The notice step does not start a controller.
-/

namespace Notice

inductive Carrier where
  | issue
  | alert
  deriving DecidableEq, Repr

inductive CarrierEvent where
  | notice (e : Event)
  | failed (n : Id) (carrier : Carrier) (at_ : Time)
  deriving DecidableEq, Repr

/-- A contribution names the failed operation, not a new notice or a destination role. -/
structure OutageContribution where
  id : Id
  carrier : Carrier
  deriving DecidableEq, Repr

structure CarrierResult where
  state : State
  effects : List Effect
  outage : Option OutageContribution
  deriving DecidableEq, Repr

abbrev CarrierStep := Limits → State → CarrierEvent → CarrierResult

/-- A carrier answer advances the clock like a tick. The outage contribution is separate from
Envoy effects, so failure of a write is not a second fallback, receipt, or publish answer. -/
def carrierStep : CarrierStep
  | l, s, .notice e =>
    let r := step l s e
    ⟨r.1, r.2, none⟩
  | l, s, .failed n c t =>
    let r := step l s (.tick t)
    ⟨r.1, r.2, some ⟨n, c⟩⟩

/-- Each failed write contributes once. All other inputs contribute nothing. The existing notice
step is unchanged on its own events, and the only lifecycle activity allowed on a carrier failure
is the normal sweep at that time. -/
def CarrierFailureFeedsOutage (run : CarrierStep) : Prop :=
  ∀ l s e,
    let r := run l s e
    match e with
    | .notice e => (r.state, r.effects) = step l s e ∧ r.outage = none
    | .failed n c t => (r.state, r.effects) = step l s (.tick t) ∧ r.outage = some ⟨n, c⟩

/-- R42's shared-outage rule for every input, including both failed carriers. -/
theorem carrier_failure_feeds_outage : CarrierFailureFeedsOutage carrierStep := by
  intro l s e
  cases e <;> exact ⟨rfl, rfl⟩

/-- A notice cannot start a controller, even if a report or an input state says it is startable. -/
def ControllerNotStartable (run : StepFn) : Prop :=
  (∀ l s e, (holderOf (run l s e).1 .controller).state ≠ .startable) ∧
  (∀ l s e n, Effect.start n .controller ∉ (run l s e).2) ∧
  (∀ l s h t, (run l s (.holder .controller h t)).1.controller.state ≠ .startable)

theorem controller_not_startable : ControllerNotStartable step := by
  have reported (h : Holder) : h.forController.state ≠ .startable := by
    cases h with
    | mk st el live => cases st <;> cases el <;> cases live <;> decide
  refine ⟨fun l s e => reported (step l s e).1.controller, ?_, ?_⟩
  · intro l s e n hs
    have hh : (holderOf (step l s e).1 .controller).startable = true := step_effOk l s e _ hs
    simp [holderOf] at hh
  · intro l s h t
    exact reported h

/--
info: 'Notice.carrier_failure_feeds_outage' does not depend on any axioms
-/
#guard_msgs in #print axioms carrier_failure_feeds_outage

end Notice

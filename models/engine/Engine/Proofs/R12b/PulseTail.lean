import Engine.Proofs.R12b.Quiet

namespace Engine.V7.Proofs.R12b

open Engine.V6 Contracts

/-- A tail that runs an actual clock-preserving handler at every even
sample and advances the clock at every odd sample. Its callers still prove
which other offers are disabled; the alternating schedule alone is not fair. -/
def pulseTail {rules : Rules} (s : RuleRunner.State) (sender : RuleRunner.SenderState)
    (begin : Nat) (pulse : RuleRunner.Event)
    (takes : ∀ n, ComposedStep rules (atClock s (begin + n)) sender .daemon pulse none
      (atClock s (begin + n)) sender)
    (ticks : ∀ n, ComposedStep rules (atClock s (begin + n)) sender .daemon (.fleet .tick) none
      (atClock s (begin + n + 1)) sender) :
    Runner rules where
  state n := atClock s (begin + n / 2)
  sender _ := sender
  owner _ := .daemon
  event n := if n % 2 = 0 then pulse else .fleet .tick
  senderEvent _ := none
  valid n := by
    have noPrefix : ¬ n < 0 := by omega
    simp only [ite_eq_right noPrefix]
    by_cases pulseAt : n % 2 = 0
    · have same : (n + 1) / 2 = n / 2 := by omega
      rw [ite_eq_left pulseAt, same]
      exact takes (n / 2)
    · have next : begin + (n + 1) / 2 = begin + n / 2 + 1 := by omega
      rw [ite_eq_right pulseAt, next]
      exact ticks (n / 2)

theorem pulseTailScheduled {rules : Rules} (s : RuleRunner.State) (sender : RuleRunner.SenderState)
    (begin : Nat) (pulse : RuleRunner.Event) (takes ticks) :
    ∀ n, ∃ m ≥ n, (pulseTail (rules := rules) s sender begin pulse takes ticks).owner m = .daemon ∧
      (pulseTail (rules := rules) s sender begin pulse takes ticks).event m = pulse := by
  intro n
  refine ⟨2 * n, by omega, rfl, ?_⟩
  change (if 2 * n % 2 = 0 then pulse else .fleet .tick) = pulse
  rw [ite_eq_left (show 2 * n % 2 = 0 by omega)]

theorem pulseTailClock {rules : Rules} (s : RuleRunner.State) (sender : RuleRunner.SenderState)
    (begin : Nat) (pulse : RuleRunner.Event) (takes ticks) :
    ClockRuns (pulseTail (rules := rules) s sender begin pulse takes ticks) := by
  intro n deadline
  refine ⟨2 * (deadline + n), by omega, ?_⟩
  change deadline ≤ begin + (2 * (deadline + n)) / 2
  omega

#print axioms pulseTail
#print axioms pulseTailScheduled
#print axioms pulseTailClock

end Engine.V7.Proofs.R12b

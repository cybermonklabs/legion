import Engine.Recovery

namespace Engine.Charged

structure IssueState where
  window : Window := {}
  status : IssueStatus := .in_progress
  openToldAsk : Bool := false
  recordedStop : Bool := false

def IssueState.resolved (s : IssueState) : Prop :=
  s.status = .done ∨ s.openToldAsk = true ∨ s.recordedStop = true

def IssueState.due (s : IssueState) (budget deadline : Nat) : Prop :=
  budget ≤ s.window.charged.length ∨ deadline ≤ s.window.quietAge

-- This transition relation is the issue-level abstraction. An observation is
-- one elapsed logical tick. Closing and stops are accepted authority events.
-- The monitor starts at the issue's admission, so `recordedStop` is scoped to it.
inductive IssueStep (budget deadline : Nat) : IssueState → IssueState → Prop where
  | observe (s : IssueState) (epoch : Nat) (event : Activity) :
      IssueStep budget deadline s { s with window := s.window.observe epoch event }
  | finish (s : IssueState) : IssueStep budget deadline s { s with status := .done }
  | stop (s : IssueState) : IssueStep budget deadline s { s with recordedStop := true }
  | openAsk (s : IssueState) (trigger : s.due budget deadline) (noAsk : s.openToldAsk = false) :
      IssueStep budget deadline s { s with openToldAsk := true }
  | answerAsk (s : IssueState) (openAsk : s.openToldAsk = true) :
      IssueStep budget deadline s { s with window := s.window.personAnswered, openToldAsk := false }

structure IssueRun (budget deadline : Nat) where
  state : Nat → IssueState
  valid : ∀ n, IssueStep budget deadline (state n) (state (n + 1))

def IssueRun.monitor {budget deadline : Nat} (run : IssueRun budget deadline) : Monitor :=
  ⟨fun n => (run.state n).window, fun n => (run.state n).status,
    fun n => (run.state n).openToldAsk, fun n => (run.state n).recordedStop⟩

private theorem observationOrOutcome {budget deadline : Nat} {before after : IssueState}
    (step : IssueStep budget deadline before after) (beforeOpen : ¬ before.resolved)
    (afterOpen : ¬ after.resolved) :
    ∃ epoch event, after.window = before.window.observe epoch event := by
  cases step with
  | observe s epoch event => exact ⟨epoch, event, rfl⟩
  | finish => exact (afterOpen (Or.inl rfl)).elim
  | stop => exact (afterOpen (Or.inr (Or.inr rfl))).elim
  | openAsk => exact (afterOpen (Or.inr (Or.inl rfl))).elim
  | answerAsk s openAsk => exact (beforeOpen (Or.inr (Or.inl openAsk))).elim

theorem unresolvedRunUsesChargedCounter {budget deadline : Nat} (run : IssueRun budget deadline) :
    ObservedBeforeResolution run.monitor := by
  intro n unresolved
  exact observationOrOutcome (run.valid n) (unresolved n (Nat.le_succ _))
    (unresolved (n + 1) (Nat.le_refl _))

/-- Every infinite run from admission resolves if due escalation is delivered.
    Charging on unresolved ticks is a theorem of `IssueStep`, not a premise. -/
theorem p1ForIssueRun {budget deadline : Nat} (run : IssueRun budget deadline)
    (service : DueEscalationDelivered run.monitor budget deadline) : P1 run.monitor :=
  p1ForObservedWindow run.monitor budget deadline (unresolvedRunUsesChargedCounter run) service

private def initial : IssueState := {}
private def doneState : IssueState := { initial with status := .done }

private def doneRun : IssueRun 1 1 where
  state
    | 0 => initial
    | n + 1 => { doneState with window := { doneState.window with quietAge := n } }
  valid n := by
    cases n with
    | zero => exact .finish initial
    | succ k => exact .observe { doneState with window := { doneState.window with quietAge := k } } 0 .tick

private theorem doneService : DueEscalationDelivered doneRun.monitor 1 1 := by
  intro n _
  exact ⟨n + 1, Nat.le_succ _, Or.inl rfl⟩

theorem doneWitness : ∃ run : IssueRun 1 1,
    DueEscalationDelivered run.monitor 1 1 ∧ P1 run.monitor ∧ (run.state 1).status = .done :=
  ⟨doneRun, doneService, p1ForIssueRun doneRun doneService, rfl⟩

private def charged : IssueState :=
  { initial with window := initial.window.observe 0 (.acceptedWait 7) }
private def told : IssueState := { charged with openToldAsk := true }

private def askRun : IssueRun 1 3 where
  state
    | 0 => initial
    | 1 => charged
    | n + 2 => { told with window := { told.window with quietAge := n } }
  valid n := by
    match n with
    | 0 => exact .observe initial 0 (.acceptedWait 7)
    | 1 => exact .openAsk charged (Or.inl (by decide)) rfl
    | k + 2 => exact .observe { told with window := { told.window with quietAge := k } } 0 .tick

private theorem askService : DueEscalationDelivered askRun.monitor 1 3 := by
  intro n _
  exact ⟨n + 2, by omega, Or.inr (Or.inl rfl)⟩

theorem askWitness : ∃ run : IssueRun 1 3,
    DueEscalationDelivered run.monitor 1 3 ∧ P1 run.monitor ∧
      (run.state 1).window.charged.length = 1 ∧ (run.state 2).openToldAsk = true :=
  ⟨askRun, askService, p1ForIssueRun askRun askService, rfl, rfl⟩

private def quietAt (n : Nat) : IssueState := { initial with window := { quietAge := n } }
private def quietAskAt (n : Nat) : IssueState := { quietAt (n + 1) with openToldAsk := true }

private def quietRun : IssueRun 1 1 where
  state | 0 => initial | 1 => quietAt 1 | n + 2 => quietAskAt n
  valid n := by
    match n with
    | 0 => exact .observe initial 0 .tick
    | 1 => exact .openAsk (quietAt 1) (Or.inr (by decide)) rfl
    | k + 2 => exact .observe (quietAskAt k) 0 .tick

private theorem quietService : DueEscalationDelivered quietRun.monitor 1 1 := by
  intro n _
  exact ⟨n + 2, by omega, Or.inr (Or.inl rfl)⟩

theorem quietAskWitness : ∃ run : IssueRun 1 1,
    DueEscalationDelivered run.monitor 1 1 ∧ P1 run.monitor ∧
      (run.state 1).window.charged = [] ∧ (run.state 2).openToldAsk = true :=
  ⟨quietRun, quietService, p1ForIssueRun quietRun quietService, rfl, rfl⟩

end Engine.Charged

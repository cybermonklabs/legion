import Engine.Recovery

namespace Engine.Charged

structure EscalationKey where
  issue : IssueId
  epoch : Nat
  deriving DecidableEq, Repr

inductive Escalation where
  | dormant
  | owed (key : EscalationKey)
  | sent (key : EscalationKey) (observedEpoch : Nat)
  | refused (key : EscalationKey)
  | repaired (key : EscalationKey)
  deriving DecidableEq, Repr

def Escalation.rank : Escalation → Nat
  | .dormant => 0 | .owed _ => 1 | .sent .. => 2 | .refused _ => 3 | .repaired _ => 4

structure IssueState where
  issue : IssueId := 0
  cachedEpoch : Nat := 0
  window : Window := {}
  status : IssueStatus := .in_progress
  ask : Option EscalationKey := none
  recordedStop : Bool := false
  escalation : Escalation := .dormant

def IssueState.openToldAsk (s : IssueState) : Bool := s.ask.isSome

def IssueState.resolved (s : IssueState) : Prop :=
  s.status = .done ∨ s.openToldAsk = true ∨ s.recordedStop = true

def IssueState.due (s : IssueState) (budget deadline : Nat) : Prop :=
  budget ≤ s.window.charged.length ∨ deadline ≤ s.window.quietAge

def IssueState.tick (s : IssueState) : IssueState :=
  { s with window := s.window.observe s.window.epoch .tick }

inductive IssueAction where
  | observe | finish | stop | answerAsk | daemonTimer | dispatchAnswer | transportRetry
  deriving DecidableEq, Repr

-- The obligation survives observations and transport retries. The first send
-- may use a stale daemon observation. Its refusal requires a fresh read; the
-- repaired send uses the same issue obligation and a new request attempt.
inductive IssueStep (budget deadline : Nat) : IssueState → IssueAction → IssueState → Prop where
  | observe (s : IssueState) (epoch : Nat) (event : Activity) :
      IssueStep budget deadline s .observe { s with window := s.window.observe epoch event }
  | finish (s : IssueState) : IssueStep budget deadline s .finish { s with status := .done }
  | stop (s : IssueState) : IssueStep budget deadline s .stop { s with recordedStop := true }
  | answerAsk (s : IssueState) (openAsk : s.openToldAsk = true) :
      IssueStep budget deadline s .answerAsk { s with window := s.window.personAnswered, ask := none }
  | arm (s : IssueState) (stage : s.escalation = .dormant)
      (due : s.due budget deadline) (openIssue : ¬ s.resolved) :
      IssueStep budget deadline s .daemonTimer
        { s.tick with escalation := .owed ⟨s.issue, s.window.epoch⟩ }
  | send (s : IssueState) (key : EscalationKey) (stage : s.escalation = .owed key)
      (openIssue : ¬ s.resolved) :
      IssueStep budget deadline s .daemonTimer { s.tick with escalation := .sent key s.cachedEpoch }
  | refuse (s : IssueState) (key : EscalationKey) (seen : Nat)
      (stage : s.escalation = .sent key seen) (stale : seen ≠ s.window.epoch)
      (openIssue : ¬ s.resolved) :
      IssueStep budget deadline s .dispatchAnswer { s.tick with escalation := .refused key }
  | commit (s : IssueState) (key : EscalationKey)
      (stage : s.escalation = .sent key s.window.epoch ∨ s.escalation = .repaired key)
      (openIssue : ¬ s.resolved) :
      IssueStep budget deadline s .dispatchAnswer { s.tick with ask := some key }
  | repair (s : IssueState) (key : EscalationKey) (stage : s.escalation = .refused key)
      (openIssue : ¬ s.resolved) :
      IssueStep budget deadline s .daemonTimer
        { s.tick with cachedEpoch := s.window.epoch, escalation := .repaired key }
  | transportRetry (s : IssueState) (key : EscalationKey) (seen : Nat)
      (stage : s.escalation = .sent key seen ∨ s.escalation = .repaired key) :
      IssueStep budget deadline s .transportRetry s.tick

structure IssueRun (budget deadline : Nat) where
  state : Nat → IssueState
  action : Nat → IssueAction
  valid : ∀ n, IssueStep budget deadline (state n) (action n) (state (n + 1))

def IssueRun.monitor {budget deadline : Nat} (run : IssueRun budget deadline) : Monitor :=
  ⟨fun n => (run.state n).window, fun n => (run.state n).status,
    fun n => (run.state n).openToldAsk, fun n => (run.state n).recordedStop⟩

def IssueRun.weakFair {budget deadline : Nat} (run : IssueRun budget deadline) (action : IssueAction) : Prop :=
  ∀ n, (∀ m ≥ n, ∃ after, IssueStep budget deadline (run.state m) action after) →
    ∃ m ≥ n, run.action m = action

private theorem observationOrOutcome {budget deadline : Nat} {before after : IssueState}
    {action : IssueAction} (step : IssueStep budget deadline before action after)
    (beforeOpen : ¬ before.resolved) (afterOpen : ¬ after.resolved) :
    ∃ epoch event, after.window = before.window.observe epoch event := by
  cases step with
  | observe epoch event => exact ⟨epoch, event, rfl⟩
  | finish => exact (afterOpen (Or.inl rfl)).elim
  | stop => exact (afterOpen (Or.inr (Or.inr rfl))).elim
  | commit => exact (afterOpen (Or.inr (Or.inl rfl))).elim
  | answerAsk openAsk => exact (beforeOpen (Or.inr (Or.inl openAsk))).elim
  | _ => exact ⟨before.window.epoch, .tick, rfl⟩

theorem unresolvedRunUsesChargedCounter {budget deadline : Nat} (run : IssueRun budget deadline) :
    Charging run.monitor := by
  intro n unresolved
  obtain ⟨epoch, event, updated⟩ := observationOrOutcome (run.valid n)
    (unresolved n (Nat.le_succ _)) (unresolved (n + 1) (Nat.le_refl _))
  rw [show run.monitor.window (n + 1) = (run.state n).window.observe epoch event from updated]
  exact observationPreservesCharging _ _ _

private theorem rankStep {budget deadline : Nat} {s t : IssueState} {a : IssueAction}
    (step : IssueStep budget deadline s a t) : s.escalation.rank ≤ t.escalation.rank := by
  cases step <;> simp_all [Escalation.rank, IssueState.tick]

private theorem equalRankKeepsPhase {budget deadline : Nat} {s t : IssueState} {a : IssueAction}
    (step : IssueStep budget deadline s a t) (equal : s.escalation.rank = t.escalation.rank) :
    s.escalation = t.escalation := by
  cases step <;> simp_all [Escalation.rank, IssueState.tick]

private theorem serviceAdvances {budget deadline : Nat} {s t : IssueState} {a : IssueAction}
    (step : IssueStep budget deadline s a t) (service : a = .daemonTimer ∨ a = .dispatchAnswer)
    (openIssue : ¬ t.resolved) : s.escalation.rank < t.escalation.rank := by
  cases step <;> simp_all [Escalation.rank, IssueState.tick, IssueState.resolved, IssueState.openToldAsk]

private def serviceAction : Escalation → IssueAction
  | .sent .. | .repaired _ => .dispatchAnswer
  | _ => .daemonTimer

private theorem enabled {budget deadline : Nat} (s : IssueState)
    (due : s.due budget deadline) (openIssue : ¬ s.resolved) :
    ∃ after, IssueStep budget deadline s (serviceAction s.escalation) after := by
  cases phase : s.escalation with
  | dormant => exact ⟨_, .arm s phase due openIssue⟩
  | owed key => exact ⟨_, .send s key phase openIssue⟩
  | sent key seen =>
    by_cases same : seen = s.window.epoch
    · subst seen
      exact ⟨_, .commit s key (Or.inl phase) openIssue⟩
    · exact ⟨_, .refuse s key seen phase same openIssue⟩
  | refused key => exact ⟨_, .repair s key phase openIssue⟩
  | repaired key => exact ⟨_, .commit s key (Or.inr phase) openIssue⟩

/-- P1 uses scheduling fairness for two enabled actions only. The request's
    correlated reply is computed by the transition, not asserted by fairness. -/
theorem p1ForIssueRun {budget deadline : Nat} (run : IssueRun budget deadline)
    (daemonTimerFair : run.weakFair .daemonTimer) (dispatchAnswerFair : run.weakFair .dispatchAnswer) :
    P1 run.monitor := by
  apply Classical.byContradiction
  intro noResolution
  have never (n : Nat) : ¬ (run.state n).resolved := fun h => noResolution ⟨n, h⟩
  obtain ⟨dueAt, dueAfter⟩ := unresolvedEventuallyDue run.monitor budget deadline
    (unresolvedRunUsesChargedCounter run) noResolution
  let rank := fun n => (run.state n).escalation.rank
  have bounded (n : Nat) : rank n < 5 := by
    change (run.state n).escalation.rank < 5
    cases (run.state n).escalation <;> simp [Escalation.rank]
  obtain ⟨settledAt, stable⟩ := boundedMonotoneSettles rank 5 (fun n => rankStep (run.valid n)) bounded
  let start := max dueAt settledAt
  have samePhase {n : Nat} (later : start ≤ n) :
      (run.state n).escalation = (run.state start).escalation := by
    obtain ⟨k, rfl⟩ := Nat.exists_eq_add_of_le later
    clear later
    induction k with
    | zero => rfl
    | succ k ih =>
      have first : settledAt ≤ start + k := by dsimp [start]; omega
      have second : settledAt ≤ start + k + 1 := by omega
      exact (equalRankKeepsPhase (run.valid (start + k))
        ((stable (start + k) first).trans (stable (start + k + 1) second).symm)).symm.trans ih
  have liveAction (m : Nat) (later : start ≤ m) :
      ∃ after, IssueStep budget deadline (run.state m) (serviceAction (run.state start).escalation) after := by
    rw [← samePhase later]
    exact enabled _ (dueAfter m (by dsimp [start] at later; omega)) (never m)
  have eventually : ∃ m ≥ start, run.action m = serviceAction (run.state start).escalation := by
    cases h : (run.state start).escalation <;> simp only [h, serviceAction] at liveAction ⊢
    · exact daemonTimerFair start liveAction
    · exact daemonTimerFair start liveAction
    · exact dispatchAnswerFair start liveAction
    · exact daemonTimerFair start liveAction
    · exact dispatchAnswerFair start liveAction
  obtain ⟨m, later, fired⟩ := eventually
  have service : run.action m = .daemonTimer ∨ run.action m = .dispatchAnswer := by
    rw [fired]
    cases (run.state start).escalation <;> simp [serviceAction]
  have advanced := serviceAdvances (run.valid m) service (never (m + 1))
  have same := (samePhase (by omega : start ≤ m + 1)).trans (samePhase later).symm
  exact (Nat.ne_of_lt advanced) (congrArg Escalation.rank same.symm)

private def quiet : IssueRun 1 1 where
  state n := { window := { quietAge := n } }
  action _ := .observe
  valid n := .observe { window := { quietAge := n } } 0 .tick

theorem quietForeverControl : Due quiet.monitor 1 1 1 ∧ ¬ P1 quiet.monitor ∧
    ¬ quiet.weakFair .daemonTimer := by
  have never (n : Nat) : ¬ (quiet.state n).resolved := by
    intro h
    rcases h with done | ask | stop <;> contradiction
  refine ⟨Or.inr (by decide), fun ⟨n, h⟩ => never n h, ?_⟩
  intro fair
  have always (n : Nat) (later : 1 ≤ n) :=
    IssueStep.arm (budget := 1) (deadline := 1) (quiet.state n) rfl (Or.inr later) (never n)
  obtain ⟨_, _, impossible⟩ := fair 1 (fun n later => ⟨_, always n later⟩)
  cases impossible

private def startState : IssueState := { issue := 9, cachedEpoch := 0, window := { epoch := 1 } }
private def askKey : EscalationKey := ⟨9, 1⟩
private def beforeArm (charged : Bool) : IssueState :=
  { startState with window := {
      epoch := 1
      quietAge := if charged then 0 else 1
      charged := if charged then [.wait 7] else [] } }
private def owedState (charged : Bool) : IssueState :=
  { (beforeArm charged).tick with escalation := .owed askKey }
private def sentState (charged : Bool) : IssueState :=
  { (owedState charged).tick with escalation := .sent askKey 0 }
private def retriedState (charged : Bool) : IssueState := (sentState charged).tick
private def refusedState (charged : Bool) : IssueState :=
  { (retriedState charged).tick with escalation := .refused askKey }
private def repairedState (charged : Bool) : IssueState :=
  { (refusedState charged).tick with cachedEpoch := 1, escalation := .repaired askKey }
private def committedState (charged : Bool) : IssueState :=
  { (repairedState charged).tick with ask := some askKey }

private def liveStates (charged : Bool) : Nat → IssueState
  | 0 => startState
  | 1 => beforeArm charged
  | 2 => owedState charged
  | 3 => sentState charged
  | 4 => retriedState charged
  | 5 => refusedState charged
  | 6 => repairedState charged
  | n + 7 =>
    let s := committedState charged
    { s with window := { s.window with quietAge := s.window.quietAge + n } }

private def askRun (charged : Bool) (budget deadline : Nat)
    (due : (beforeArm charged).due budget deadline) : IssueRun budget deadline where
  state := liveStates charged
  action
    | 1 | 2 | 5 => .daemonTimer
    | 3 => .transportRetry
    | 4 | 6 => .dispatchAnswer
    | _ => .observe
  valid n := by
    have unresolved (s : IssueState) (status : s.status = .in_progress) (ask : s.ask = none)
        (stop : s.recordedStop = false) : ¬ s.resolved := by
      simp [IssueState.resolved, IssueState.openToldAsk, status, ask, stop]
    match n with
    | 0 =>
      cases charged
      · exact .observe startState 1 .tick
      · exact .observe startState 1 (.acceptedWait 7)
    | 1 => exact .arm (beforeArm charged) rfl due (unresolved (beforeArm charged) rfl rfl rfl)
    | 2 => exact .send (owedState charged) askKey rfl (unresolved (owedState charged) rfl rfl rfl)
    | 3 => exact .transportRetry (sentState charged) askKey 0 (Or.inl rfl)
    | 4 => exact .refuse (retriedState charged) askKey 0 rfl (by decide : 0 ≠ 1)
            (unresolved (retriedState charged) rfl rfl rfl)
    | 5 => exact .repair (refusedState charged) askKey rfl (unresolved (refusedState charged) rfl rfl rfl)
    | 6 => exact .commit (repairedState charged) askKey (Or.inr rfl) (unresolved (repairedState charged) rfl rfl rfl)
    | k + 7 =>
      let s := committedState charged
      exact .observe { s with window := { s.window with quietAge := s.window.quietAge + k } } 1 .tick

private theorem serviceRequiresOpen {budget deadline : Nat} {s t : IssueState} {a : IssueAction}
    (step : IssueStep budget deadline s a t) (service : a = .daemonTimer ∨ a = .dispatchAnswer) :
    ¬ s.resolved := by
  cases step <;> simp_all

private theorem fairAfterResolution {budget deadline : Nat} (run : IssueRun budget deadline)
    {a : IssueAction} (service : a = .daemonTimer ∨ a = .dispatchAnswer)
    (permanent : ∃ doneAt, ∀ n ≥ doneAt, (run.state n).resolved) : run.weakFair a := by
  intro n enabled
  obtain ⟨doneAt, doneAfter⟩ := permanent
  let m := max n doneAt
  obtain ⟨t, step⟩ := enabled m (Nat.le_max_left ..)
  exact (serviceRequiresOpen step service (doneAfter m (Nat.le_max_right ..))).elim

private theorem askRunFair (charged : Bool) (budget deadline : Nat)
    (due : (beforeArm charged).due budget deadline) :
    (askRun charged budget deadline due).weakFair .daemonTimer ∧
    (askRun charged budget deadline due).weakFair .dispatchAnswer := by
  have permanent : ∃ doneAt, ∀ n ≥ doneAt, ((askRun charged budget deadline due).state n).resolved := by
    refine ⟨7, fun n later => ?_⟩
    obtain ⟨k, rfl⟩ := Nat.exists_eq_add_of_le later
    rw [Nat.add_comm 7 k]
    exact Or.inr (Or.inl rfl)
  exact ⟨fairAfterResolution _ (Or.inl rfl) permanent, fairAfterResolution _ (Or.inr rfl) permanent⟩

theorem quietAskWitness : ∃ run : IssueRun 1 1,
    run.weakFair .daemonTimer ∧ run.weakFair .dispatchAnswer ∧
    (run.state 5).escalation = .refused ⟨9, 1⟩ ∧ (run.state 7).ask = some ⟨9, 1⟩ := by
  let due : (beforeArm false).due 1 1 := Or.inr (by decide : 1 ≤ 1)
  exact ⟨askRun false 1 1 due, (askRunFair false 1 1 due).1, (askRunFair false 1 1 due).2, rfl, rfl⟩

theorem askWitness : ∃ run : IssueRun 1 3,
    run.weakFair .daemonTimer ∧ run.weakFair .dispatchAnswer ∧
    (run.state 1).window.charged.length = 1 ∧ (run.state 7).ask = some ⟨9, 1⟩ := by
  let due : (beforeArm true).due 1 3 := Or.inl (by decide : 1 ≤ 1)
  exact ⟨askRun true 1 3 due, (askRunFair true 1 3 due).1, (askRunFair true 1 3 due).2, rfl, rfl⟩

private def doneRun : IssueRun 1 1 where
  state
    | 0 => startState
    | n + 1 => { startState with status := .done, window := { epoch := 1, quietAge := n } }
  action | 0 => .finish | _ + 1 => .observe
  valid n := by
    cases n with
    | zero => exact .finish startState
    | succ k =>
      exact .observe { startState with status := .done, window := { epoch := 1, quietAge := k } } 1 .tick

theorem doneWitness : ∃ run : IssueRun 1 1,
    run.weakFair .daemonTimer ∧ run.weakFair .dispatchAnswer ∧ (run.state 1).status = .done := by
  have permanent : ∃ doneAt, ∀ n ≥ doneAt, (doneRun.state n).resolved := by
    refine ⟨1, ?_⟩
    intro n later
    cases n with
    | zero => omega
    | succ => exact Or.inl rfl
  exact ⟨doneRun, fairAfterResolution _ (Or.inl rfl) permanent,
    fairAfterResolution _ (Or.inr rfl) permanent, rfl⟩

end Engine.Charged

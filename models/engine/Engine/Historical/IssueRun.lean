import Engine.Historical.Recovery
import Engine.Outcomes

namespace Engine.Charged


inductive Escalation where
  | dormant
  | owed (key : EscalationKey)
  | sent (key : EscalationKey) (observedEpoch : Nat)
  | refused (key : EscalationKey)
  | repaired (key : EscalationKey)
  deriving DecidableEq, Repr

def Escalation.rank : Escalation → Nat
  | .dormant => 0 | .owed _ => 1 | .sent .. => 2 | .refused _ => 3 | .repaired _ => 4

def Escalation.key : Escalation → Option EscalationKey
  | .dormant => none
  | .owed k | .sent k _ | .refused k | .repaired k => some k

structure IssueState where
  admission : AdmissionReceipt := ⟨⟨0, 0⟩, 1⟩
  revision : Nat := 1
  custody : IssueCustody := {}
  closeBasis : CloseBasis := {}
  cachedEpoch : Nat := 0
  window : Window := {}
  status : IssueStatus := .in_progress
  closed : Option EscalationKey := none
  humanAsk : Option PersonAsk := none
  stopReceipt : Option StopReceipt := none
  escalation : Escalation := .dormant

def IssueState.ask (s : IssueState) : Option EscalationKey := s.humanAsk.map (·.key)

def IssueState.openToldAsk (s : IssueState) : Bool := decide (s.ask = some s.admission.key)

def IssueState.recordedStop (s : IssueState) : Bool :=
  decide (s.stopReceipt.map (·.stopped) = some s.admission.key)

def IssueState.closedStatus (s : IssueState) : IssueStatus :=
  if s.closed = some s.admission.key then .done else .in_progress

def IssueState.resolved (s : IssueState) : Prop :=
  s.closedStatus = .done ∨ s.openToldAsk = true ∨ s.recordedStop = true

def IssueState.admitted (s : IssueState) : Prop :=
  s.admission.committed ∧ s.revision = s.admission.revision ∧
    s.window.epoch = s.admission.key.epoch ∧ s.status = .in_progress ∧
    s.closed = none ∧ s.humanAsk = none ∧ s.stopReceipt = none ∧ s.escalation = .dormant

def IssueState.due (s : IssueState) (budget deadline : Nat) : Prop :=
  budget ≤ s.window.charged.length ∨ deadline ≤ s.window.quietAge

def IssueState.tick (s : IssueState) : IssueState :=
  { s with window := s.window.observe s.window.epoch .tick }

inductive IssueAction where
  | observe | finish | stop | architectAsk | answerAsk | daemonTimer | dispatchAnswer | transportRetry
  deriving DecidableEq, Repr

-- The obligation survives observations and transport retries. The first send
-- may use a stale daemon observation. Its refusal requires a fresh read; the
-- repaired send uses the same issue obligation and a new request attempt.
inductive IssueStep (budget deadline : Nat) : IssueState → IssueAction → IssueState → Prop where
  | observe (s : IssueState) (epoch : Nat) (event : Activity) :
      IssueStep budget deadline s .observe { s with window := s.window.observe epoch event }
  | finish (s : IssueState) (actor : Nat) (custody : actor = s.custody.architect)
      (epoch : s.window.epoch = s.admission.key.epoch)
      (basis : s.closeBasis.holds s.revision) (openIssue : ¬ s.resolved) :
      IssueStep budget deadline s .finish { s with
        status := .done, closed := some s.admission.key, revision := s.revision + 1
        window := { s.window with epoch := s.window.epoch + 1 } }
  | stop (s : IssueState) (actor : StopActor) (authority : s.custody.authorizesStop actor)
      (epoch : s.window.epoch = s.admission.key.epoch) (openIssue : ¬ s.resolved) :
      IssueStep budget deadline s .stop { s with
        status := .backlog, revision := s.revision + 1
        stopReceipt := some ⟨s.admission.key, actor, s.window.epoch + 1⟩
        window := { s.window with epoch := s.window.epoch + 1 } }
  | architectAsk (s : IssueState) (actor : Nat) (obligation : Nat)
      (custody : actor = s.custody.architect) (epoch : s.window.epoch = s.admission.key.epoch)
      (openIssue : ¬ s.resolved) :
      IssueStep budget deadline s .architectAsk { s.tick with
        humanAsk := some ⟨s.admission.key, s.custody.person, .workDecision obligation⟩ }
  | answerAsk (s : IssueState) (openAsk : s.openToldAsk = true) :
      IssueStep budget deadline s .answerAsk { s with window := s.window.personAnswered, humanAsk := none }
  | arm (s : IssueState) (stage : s.escalation = .dormant)
      (due : s.due budget deadline) (openIssue : ¬ s.resolved) :
      IssueStep budget deadline s .daemonTimer
        { s.tick with escalation := .owed s.admission.key }
  | send (s : IssueState) (key : EscalationKey) (stage : s.escalation = .owed key)
      (openIssue : ¬ s.resolved) :
      IssueStep budget deadline s .daemonTimer { s.tick with escalation := .sent key s.cachedEpoch }
  | refuse (s : IssueState) (key : EscalationKey) (seen : Nat)
      (stage : s.escalation = .sent key seen) (stale : seen ≠ s.window.epoch)
      (openIssue : ¬ s.resolved) :
      IssueStep budget deadline s .dispatchAnswer { s.tick with escalation := .refused key }
  | commit (s : IssueState) (key : EscalationKey) (current : key = s.admission.key)
      (stage : s.escalation = .sent key s.window.epoch ∨ s.escalation = .repaired key)
      (openIssue : ¬ s.resolved) :
      IssueStep budget deadline s .dispatchAnswer { s.tick with
        humanAsk := some ⟨key, s.custody.person, .issueProgress⟩, revision := s.revision + 1 }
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
  started : (state 0).admitted
  valid : ∀ n, IssueStep budget deadline (state n) (action n) (state (n + 1))

def IssueRun.monitor {budget deadline : Nat} (run : IssueRun budget deadline) : Monitor :=
  ⟨fun n => (run.state n).window, fun n => (run.state n).closedStatus,
    fun n => (run.state n).openToldAsk, fun n => (run.state n).recordedStop⟩

private theorem admissionStep {b d : Nat} {s t : IssueState} {a : IssueAction}
    (step : IssueStep b d s a t) : t.admission = s.admission := by
  cases step <;> rfl

theorem IssueRun.admissionStable {budget deadline : Nat} (run : IssueRun budget deadline) (n : Nat) :
    (run.state n).admission = (run.state 0).admission := by
  induction n with
  | zero => rfl
  | succ n ih => exact (admissionStep (run.valid n)).trans ih

private theorem scopedStep {b d : Nat} {s t : IssueState} {a : IssueAction}
    (step : IssueStep b d s a t)
    (matching : ∀ k, s.escalation.key = some k → k = s.admission.key) :
    ∀ k, t.escalation.key = some k → k = t.admission.key := by
  cases step <;> simp_all [Escalation.key, IssueState.tick]

private theorem scopedRun {b d : Nat} (run : IssueRun b d) (n : Nat) :
    ∀ k, (run.state n).escalation.key = some k → k = (run.state n).admission.key := by
  induction n with
  | zero =>
    have dormant := run.started.2.2.2.2.2.2.2
    simp [dormant, Escalation.key]
  | succ n ih => exact scopedStep (run.valid n) ih

def IssueRun.weakFair {budget deadline : Nat} (run : IssueRun budget deadline) (action : IssueAction) : Prop :=
  ∀ n, (∀ m ≥ n, ∃ after, IssueStep budget deadline (run.state m) action after) →
    ∃ m ≥ n, run.action m = action

private theorem observationOrOutcome {budget deadline : Nat} {before after : IssueState}
    {action : IssueAction} (step : IssueStep budget deadline before action after)
    (beforeOpen : ¬ before.resolved) (afterOpen : ¬ after.resolved) :
    ∃ epoch event, after.window = before.window.observe epoch event := by
  cases step with
  | observe epoch event => exact ⟨epoch, event, rfl⟩
  | finish => exact (afterOpen (Or.inl (by simp [IssueState.closedStatus]))).elim
  | stop => exact (afterOpen (Or.inr (Or.inr (by simp [IssueState.recordedStop])))).elim
  | architectAsk => exact (afterOpen (Or.inr (Or.inl (by
      simp [IssueState.openToldAsk, IssueState.ask, IssueState.tick])))).elim
  | commit key current _ _ =>
    exact (afterOpen (Or.inr (Or.inl (by simp [IssueState.openToldAsk, IssueState.ask, current, IssueState.tick])))).elim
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
  cases step <;> simp_all [Escalation.rank, IssueState.tick, IssueState.resolved,
    IssueState.openToldAsk, IssueState.ask]

private def serviceAction : Escalation → IssueAction
  | .sent .. | .repaired _ => .dispatchAnswer
  | _ => .daemonTimer

private theorem enabled {budget deadline : Nat} (s : IssueState)
    (due : s.due budget deadline) (openIssue : ¬ s.resolved)
    (matching : ∀ k, s.escalation.key = some k → k = s.admission.key) :
    ∃ after, IssueStep budget deadline s (serviceAction s.escalation) after := by
  cases phase : s.escalation with
  | dormant => exact ⟨_, .arm s phase due openIssue⟩
  | owed key => exact ⟨_, .send s key phase openIssue⟩
  | sent key seen =>
    by_cases same : seen = s.window.epoch
    · subst seen
      exact ⟨_, .commit s key (matching key (by simp [phase, Escalation.key])) (Or.inl phase) openIssue⟩
    · exact ⟨_, .refuse s key seen phase same openIssue⟩
  | refused key => exact ⟨_, .repair s key phase openIssue⟩
  | repaired key =>
    exact ⟨_, .commit s key (matching key (by simp [phase, Escalation.key])) (Or.inr phase) openIssue⟩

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
    exact enabled _ (dueAfter m (by dsimp [start] at later; omega)) (never m) (scopedRun run m)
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

private theorem fixtureAdmission (i epoch : Nat) : (AdmissionReceipt.mk ⟨i, epoch⟩ 1).committed := by
  let before : V3.IssueRow := ⟨.todo, true, ⟨0, epoch⟩⟩
  exact ⟨before, before.edit .in_progress false, ⟨epoch, 1⟩,
    by simp [V3.grantAdmission, before, V3.IssueRow.edit], rfl, rfl⟩

private def quiet : IssueRun 1 1 where
  state n := { window := { quietAge := n } }
  action _ := .observe
  started := ⟨fixtureAdmission 0 0, rfl, rfl, rfl, rfl, rfl, rfl, rfl⟩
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

private def askKey : EscalationKey := ⟨9, 1⟩
private def deliveryCheck : CheckSubject := ⟨0, 0⟩
private def startState : IssueState := {
  admission := ⟨askKey, 1⟩
  cachedEpoch := 0
  window := { epoch := 1 }
  closeBasis := {
    issueRevision := 1
    verification := some ⟨0, [], .noRepository deliveryCheck⟩
    results := put (fun _ => none) deliveryCheck (some .holds) } }

private theorem fixtureClose : startState.closeBasis.holds startState.revision := by
  refine ⟨rfl, ⟨0, [], .noRepository deliveryCheck⟩, rfl, ?_, rfl, rfl, rfl⟩
  intro _ member
  cases member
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
  { (repairedState charged).tick with humanAsk := some ⟨askKey, 0, .issueProgress⟩, revision := 2 }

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
  started := ⟨fixtureAdmission 9 1, rfl, rfl, rfl, rfl, rfl, rfl, rfl⟩
  valid n := by
    have unresolved (s : IssueState) (closed : s.closed = none) (ask : s.ask = none)
        (stop : s.recordedStop = false) : ¬ s.resolved := by
      simp [IssueState.resolved, IssueState.closedStatus, IssueState.openToldAsk, closed, ask, stop]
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
    | 6 => exact .commit (repairedState charged) askKey rfl (Or.inr rfl) (unresolved (repairedState charged) rfl rfl rfl)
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

private def finishedState : IssueState := { startState with
  status := .done, closed := some askKey, revision := 2, window := { epoch := 2 } }

private def doneRun : IssueRun 1 1 where
  state
    | 0 => startState
    | n + 1 => { finishedState with window := { finishedState.window with quietAge := n } }
  action | 0 => .finish | _ + 1 => .observe
  started := ⟨fixtureAdmission 9 1, rfl, rfl, rfl, rfl, rfl, rfl, rfl⟩
  valid n := by
    cases n with
    | zero =>
      exact .finish startState 0 rfl rfl fixtureClose (by
        simp [IssueState.resolved, IssueState.closedStatus, IssueState.openToldAsk, IssueState.ask,
          IssueState.recordedStop, startState])
    | succ k =>
      exact .observe { finishedState with window := { finishedState.window with quietAge := k } } 2 .tick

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

/-- The outcome is evidence for the admitted issue and epoch, not a Boolean
    that can be carried from some other start. `PersonAsk` stores its recipient
    and the owed act; a `StopReceipt` records the authorized actor and new epoch. -/
def OutcomeFor (s : IssueState) (admitted : AdmissionReceipt) : Prop :=
  s.closed = some admitted.key ∨
  s.humanAsk.map (·.key) = some admitted.key ∨
  s.stopReceipt.map (·.stopped) = some admitted.key

theorem p1ForAdmission {budget deadline : Nat} (run : IssueRun budget deadline)
    (daemonTimerFair : run.weakFair .daemonTimer) (dispatchAnswerFair : run.weakFair .dispatchAnswer) :
    ∃ n, OutcomeFor (run.state n) (run.state 0).admission := by
  obtain ⟨n, result⟩ := p1ForIssueRun run daemonTimerFair dispatchAnswerFair
  refine ⟨n, ?_⟩
  rw [← run.admissionStable n]
  change (run.state n).resolved at result
  simpa [IssueState.resolved, IssueState.closedStatus, IssueState.openToldAsk,
    IssueState.recordedStop, IssueState.ask, OutcomeFor] using result

theorem stopWritesAuthorizedReceipt {b d : Nat} {s t : IssueState}
    (step : IssueStep b d s .stop t) :
    ∃ receipt, t.stopReceipt = some receipt ∧ receipt.stopped = s.admission.key ∧
      s.custody.authorizesStop receipt.actor ∧ t.window.epoch = s.window.epoch + 1 := by
  cases step with
  | stop actor authority _ _ =>
    exact ⟨⟨s.admission.key, actor, s.window.epoch + 1⟩, rfl, rfl, authority, rfl⟩

theorem namedPersonAskWitness : ∃ run : IssueRun 1 3,
    run.weakFair .daemonTimer ∧ run.weakFair .dispatchAnswer ∧
    (run.state 7).humanAsk = some ⟨⟨9, 1⟩, 0, .issueProgress⟩ := by
  let due : (beforeArm true).due 1 3 := Or.inl (by decide : 1 ≤ 1)
  exact ⟨askRun true 1 3 due, (askRunFair true 1 3 due).1, (askRunFair true 1 3 due).2, rfl⟩

theorem earlierEpochOutcomesDoNotCount :
    ¬ OutcomeFor { startState with
      closed := some ⟨9, 0⟩
      humanAsk := some ⟨⟨9, 0⟩, 0, .issueProgress⟩
      stopReceipt := some ⟨⟨9, 0⟩, .controller, 1⟩ } startState.admission := by
  intro result
  rcases result with close | ask | stop <;> contradiction

end Engine.Charged

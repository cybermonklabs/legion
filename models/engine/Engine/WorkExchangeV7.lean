import Engine.ProgressV7

namespace Engine.V7

open Engine.V6

inductive DispatchDuty where
  | deliver (id : Nat) | commit (issue : IssueId) (key : V3.RequestKey)

def DispatchDuty.effect : DispatchDuty → EngineDuty
  | .deliver id => .deliverReport id
  | .commit issue key => .commitWork issue key

inductive WorkReply where
  | committed | preconditionFailed
  deriving DecidableEq, Repr

structure WorkState where
  engine : State
  requests : Table Nat DispatchDuty := fun _ => none
  replies : Table Nat WorkReply := fun _ => none

inductive WorkAction where
  | engine (action : Action) | enqueue (id : Nat) | answer (id : Nat)
  deriving DecidableEq, Repr

-- Request ID is a durable sender identity. A transport retry cannot overwrite
-- the request, consume the first answer, or manufacture a new action.
inductive WorkStep : WorkState → Part → WorkAction → WorkState → Prop where
  | engine (s : WorkState) (p : Part) (e : Action) (t : State) (step : Step s.engine p e t) :
      WorkStep s p (.engine e) { s with engine := t }
  | enqueue (s : WorkState) (id : Nat) (duty : DispatchDuty)
      (ready : duty.effect.ready s.engine.world) (unused : s.requests id = none) :
      WorkStep s .daemon (.enqueue id) { s with requests := put s.requests id (some duty) }
  | execute (s : WorkState) (id : Nat) (duty : DispatchDuty) (after : World)
      (sent : s.requests id = some duty) (pending : s.replies id = none)
      (commit : Move s.engine.world .dispatch duty.effect.action after) :
      WorkStep s .dispatch (.answer id) { s with
        engine := { s.engine with world := after }, replies := put s.replies id (some .committed) }
  | replay (s : WorkState) (id : Nat) (duty : DispatchDuty)
      (sent : s.requests id = some duty) (pending : s.replies id = none)
      (completed : duty.effect.completed s.engine.world) :
      WorkStep s .dispatch (.answer id) { s with replies := put s.replies id (some .committed) }
  | refuse (s : WorkState) (id : Nat) (duty : DispatchDuty)
      (sent : s.requests id = some duty) (pending : s.replies id = none)
      (notReady : ¬ duty.effect.ready s.engine.world) (notCommitted : ¬ duty.effect.completed s.engine.world) :
      WorkStep s .dispatch (.answer id) { s with replies := put s.replies id (some .preconditionFailed) }

structure WorkRun where
  state : Nat → WorkState
  owner : Nat → Part
  action : Nat → WorkAction
  valid : ∀ n, WorkStep (state n) (owner n) (action n) (state (n + 1))

def WorkRun.dispatchAvailable (run : WorkRun) : Prop :=
  ∀ id n, (∀ m ≥ n, ∃ t, WorkStep (run.state m) .dispatch (.answer id) t) →
    ∃ m ≥ n, run.action m = .answer id

private theorem requestSticks {s t : WorkState} {p : Part} {e : WorkAction} {id : Nat} {duty : DispatchDuty}
    (step : WorkStep s p e t) (sent : s.requests id = some duty) : t.requests id = some duty := by
  cases step <;> try exact sent
  case enqueue other d ready fresh =>
    by_cases same : id = other
    · subst other
      rw [fresh] at sent
      cases sent
    · simpa [put, same] using sent

private theorem dispatchMoveIsEnabled (s : WorkState) (duty : DispatchDuty) (ready : duty.effect.ready s.engine.world) :
    ∃ t, Move s.engine.world .dispatch duty.effect.action t := by
  obtain ⟨p, t, step⟩ := engineDutyReadyEnablesAction duty.effect s.engine.world ready
  have actor : p = .dispatch := by
    cases duty <;> cases step <;> rfl
  exact ⟨t, actor ▸ step⟩

theorem durableWorkRequestIsReadyForAnswer (s : WorkState) (id : Nat) (duty : DispatchDuty)
    (sent : s.requests id = some duty) (pending : s.replies id = none) :
    ∃ t, WorkStep s .dispatch (.answer id) t := by
  by_cases done : duty.effect.completed s.engine.world
  · exact ⟨_, .replay s id duty sent pending done⟩
  · by_cases ready : duty.effect.ready s.engine.world
    · obtain ⟨t, commit⟩ := dispatchMoveIsEnabled s duty ready
      exact ⟨_, .execute s id duty t sent pending commit⟩
    · exact ⟨_, .refuse s id duty sent pending ready done⟩

private theorem answerRegistersReply {s t : WorkState} {p : Part} {id : Nat}
    (step : WorkStep s p (.answer id) t) : ∃ reply, t.replies id = some reply := by
  cases step <;> simp [put]

/-- Each registered report/commit has a ready handler on every unanswered tick.
    Dispatch availability schedules that handler. Valid requests really commit;
    an invalid one produces a refusal, not an invented success. -/
theorem r9A_durableWorkRequestAnswered (run : WorkRun) (id n : Nat) (duty : DispatchDuty)
    (sent : (run.state n).requests id = some duty) (pending : (run.state n).replies id = none)
    (dispatch : run.dispatchAvailable) : ∃ m > n, ∃ reply, (run.state m).replies id = some reply := by
  apply Classical.byContradiction
  intro never
  have stored (k : Nat) : (run.state (n + k)).requests id = some duty := by
    induction k with
    | zero => exact sent
    | succ k ih => exact requestSticks (run.valid (n + k)) ih
  obtain ⟨m, later, answered⟩ := dispatch id n (fun t later => by
    obtain ⟨k, rfl⟩ := Nat.exists_eq_add_of_le later
    apply durableWorkRequestIsReadyForAnswer _ id duty (stored k)
    cases k with
    | zero => exact pending
    | succ k =>
      cases h : (run.state (n + (k + 1))).replies id with
      | none => rfl
      | some reply => exact (never ⟨_, by omega, reply, h⟩).elim)
  have step := run.valid m
  rw [answered] at step
  exact never ⟨m + 1, by omega, answerRegistersReply step⟩

end Engine.V7

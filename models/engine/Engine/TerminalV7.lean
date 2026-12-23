import Engine.ProgressV7

namespace Engine.V7

open Engine.V6

inductive TerminalReply where
  | committed | refused
  deriving DecidableEq, Repr

structure TerminalState where
  engine : State
  outbox : Table Nat TerminalRequest := fun _ => none
  replies : Table Nat TerminalReply := fun _ => none
  architectNext : Table Nat IssueId := fun _ => none

inductive TerminalAction where
  | engine (action : Action) | external | submit (id : Nat) | answer (id : Nat)
  deriving DecidableEq, Repr

inductive TerminalStep : TerminalState → Part → TerminalAction → TerminalState → Prop where
  | engine (s : TerminalState) (owner : Part) (action : Action) (next : State)
      (step : Step s.engine owner action next) :
      TerminalStep s owner (.engine action) { s with engine := next }
  | external (s : TerminalState) (p : Part) (next : State) :
      TerminalStep s p .external { s with engine := next }
  | submit (s : TerminalState) (id : Nat) (req : TerminalRequest) (fresh : s.outbox id = none) :
      TerminalStep s .agent (.submit id) { s with outbox := put s.outbox id (some req) }
  | accept (s : TerminalState) (id : Nat) (req : TerminalRequest) (after : World)
      (sent : s.outbox id = some req) (pending : s.replies id = none)
      (ready : req.ready s.engine.world) (commit : Move s.engine.world .dispatch req.action after) :
      TerminalStep s .dispatch (.answer id) { s with
        engine := { s.engine with world := after }, replies := put s.replies id (some .committed) }
  | refuse (s : TerminalState) (id : Nat) (req : TerminalRequest)
      (sent : s.outbox id = some req) (pending : s.replies id = none) (notReady : ¬ req.ready s.engine.world) :
      TerminalStep s .dispatch (.answer id) { s with
        replies := put s.replies id (some .refused), architectNext := put s.architectNext id (some req.key.issue) }

structure TerminalRun where
  state : Nat → TerminalState
  owner : Nat → Part
  action : Nat → TerminalAction
  valid : ∀ n, TerminalStep (state n) (owner n) (action n) (state (n + 1))

/-- This is scheduling of an enabled Dispatch handler, not eventual `done`. -/
def TerminalRun.dispatchAvailable (run : TerminalRun) : Prop :=
  ∀ id n, (∀ m ≥ n, ∃ t, TerminalStep (run.state m) .dispatch (.answer id) t) →
    ∃ m ≥ n, run.action m = .answer id

private theorem outboxPersists {s t : TerminalState} {p : Part} {a : TerminalAction}
    (step : TerminalStep s p a t) {id : Nat} {req : TerminalRequest}
    (sent : s.outbox id = some req) : t.outbox id = some req := by
  cases step <;> try exact sent
  case submit other next fresh =>
    by_cases eq : id = other
    · subst other
      rw [fresh] at sent
      cases sent
    · simpa [put, eq] using sent

private theorem answerEnabled (s : TerminalState) (id : Nat) (req : TerminalRequest)
    (sent : s.outbox id = some req) (pending : s.replies id = none) :
    ∃ t, TerminalStep s .dispatch (.answer id) t := by
  by_cases ready : req.ready s.engine.world
  · obtain ⟨after, commit⟩ := readyFinalMoves req _ ready
    exact ⟨_, .accept s id req after sent pending ready commit⟩
  · exact ⟨_, .refuse s id req sent pending ready⟩

private theorem answerRecordsResult {s t : TerminalState} {p : Part} {id : Nat} {req : TerminalRequest}
    (step : TerminalStep s p (.answer id) t) (sent : s.outbox id = some req) :
    (t.replies id = some .committed ∧ req.completed t.engine.world) ∨
      (t.replies id = some .refused ∧ t.architectNext id = some req.key.issue ∧ ¬ req.ready s.engine.world) := by
  cases step
  case accept =>
    apply Or.inl
    refine ⟨by simp [put], ?_⟩
    rename_i payload _ _ _ _ _
    have found : s.outbox id = some payload := by assumption
    have same : payload = req := Option.some.inj (found.symm.trans sent)
    subst req
    exact finalMoveWritesReceipt payload (by assumption) (by assumption)
  case refuse =>
    apply Or.inr
    rename_i payload _ _ _
    have found : s.outbox id = some payload := by assumption
    have same : payload = req := Option.some.inj (found.symm.trans sent)
    subst req
    exact ⟨by simp [put], by simp [put], by assumption⟩

/-- The receiver chooses commit or refusal from canonical state. Even a close
    that is refused discharges the engine's reply and posts the architect's act. -/
theorem r9A_terminalRequestAnswered (run : TerminalRun) (id n : Nat) (req : TerminalRequest)
    (sent : (run.state n).outbox id = some req) (pending : (run.state n).replies id = none)
    (dispatch : run.dispatchAvailable) : ∃ m > n, ∃ reply, (run.state m).replies id = some reply := by
  apply Classical.byContradiction
  intro unanswered
  have stillSent (k : Nat) : (run.state (n + k)).outbox id = some req := by
    induction k with
    | zero => exact sent
    | succ k ih => exact outboxPersists (run.valid (n + k)) ih
  obtain ⟨m, later, answered⟩ := dispatch id n (fun m later => by
    obtain ⟨k, rfl⟩ := Nat.exists_eq_add_of_le later
    apply answerEnabled _ id req (stillSent k)
    cases k with
    | zero => exact pending
    | succ k =>
      cases h : (run.state (n + (k + 1))).replies id with
      | none => rfl
      | some reply => exact (unanswered ⟨_, by omega, reply, h⟩).elim)
  have sentAtAnswer : (run.state m).outbox id = some req := by
    obtain ⟨k, rfl⟩ := Nat.exists_eq_add_of_le later
    exact stillSent k
  have step := run.valid m
  rw [answered] at step
  rcases answerRecordsResult step sentAtAnswer with ⟨commit, _⟩ | ⟨refuse, _⟩
  · exact unanswered ⟨m + 1, by omega, .committed, commit⟩
  · exact unanswered ⟨m + 1, by omega, .refused, refuse⟩

theorem r9B_refusedTerminalRequestLeavesArchitect {s t : TerminalState} {p : Part} {id : Nat}
    {req : TerminalRequest} (answer : TerminalStep s p (.answer id) t)
    (sent : s.outbox id = some req) (refused : t.replies id = some .refused) :
    t.architectNext id = some req.key.issue := by
  rcases answerRecordsResult answer sent with ⟨commit, _⟩ | ⟨_, next, _⟩
  · have bad := Option.some.inj (commit.symm.trans refused)
    cases bad
  · exact next

private theorem otherStepKeepsReply {s t : TerminalState} {p : Part} {e : TerminalAction}
    (step : TerminalStep s p e t) {id : Nat} (other : e ≠ .answer id) :
    t.replies id = s.replies id := by
  cases step <;> try rfl
  all_goals
    simp only [put]
    split
    · rename_i same
      subst id
      exact (other rfl).elim
    · rfl

theorem r9C_durableFinalRequestTerminates (run : TerminalRun) (id n : Nat) (req : TerminalRequest)
    (sent : (run.state n).outbox id = some req) (pending : (run.state n).replies id = none)
    (stillReady : ∀ m ≥ n, (run.state m).replies id = none → req.ready (run.state m).engine.world)
    (dispatch : run.dispatchAvailable) : ∃ m > n, req.completed (run.state m).engine.world := by
  apply Classical.byContradiction
  intro never
  have unchanged (k : Nat) : (run.state (n + k)).outbox id = some req ∧
      (run.state (n + k)).replies id = none := by
    induction k with
    | zero => exact ⟨sent, pending⟩
    | succ k ih =>
      refine ⟨outboxPersists (run.valid (n + k)) ih.1, ?_⟩
      by_cases handles : run.action (n + k) = .answer id
      · have step := run.valid (n + k)
        rw [handles] at step
        rcases answerRecordsResult step ih.1 with ⟨_, completed⟩ | ⟨_, _, refused⟩
        · exact (never ⟨n + k + 1, by omega, completed⟩).elim
        · exact (refused (stillReady (n + k) (by omega) ih.2)).elim
      · exact (otherStepKeepsReply (run.valid (n + k)) handles).trans ih.2
  obtain ⟨m, later, reply, received⟩ := r9A_terminalRequestAnswered run id n req sent pending dispatch
  obtain ⟨k, rfl⟩ := Nat.exists_eq_add_of_le (Nat.le_of_lt later)
  have impossible := received.symm.trans (unchanged k).2
  cases impossible

end Engine.V7

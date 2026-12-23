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

/-- The result is indexed by the submitted payload, including its actor.
    The event label alone carries only the issue ID and cannot supply this fence. -/
inductive TerminalCommit : TerminalRequest → World → World → Prop where
  | close (s : World) (key : EscalationKey) (actor mode : Nat) (authority : SessionId) (x : Issue)
      (found : s.dispatch.issues key.issue = some x) (epoch : key = x.key key.issue)
      (active : x.active) (custody : actor = x.custody.architect)
      (basis : x.closeBasis.holds x.row.basis.revision) (stepless : x.stepless = true)
      (currentMode : mode = x.modeEpoch) (currentAuthority : s.currentArchitect key authority) :
      TerminalCommit (.close key actor mode authority) s { s with dispatch := { s.dispatch with
        issues := put s.dispatch.issues key.issue (some { x with
          row := x.row.edit .done true
          closed := some key }) } }
  | stop (s : World) (key : EscalationKey) (actor : StopActor) (mode : Nat) (session : SessionId) (x : Issue)
      (found : s.dispatch.issues key.issue = some x) (epoch : key = x.key key.issue)
      (active : x.active) (authority : x.custody.authorizesStop actor) (currentMode : mode = x.modeEpoch)
      (currentAuthority : ∀ a, actor = .architect a → s.currentArchitect key session) :
      TerminalCommit (.stop key actor mode session) s (s.stopFamily key x actor)

theorem TerminalCommit.worldMove {req : TerminalRequest} {s t : World}
    (commit : TerminalCommit req s t) : Move s .dispatch req.action t := by
  cases commit
  · exact .close _ _ _ _ _ (by assumption) (by assumption) (by assumption) (by assumption) (by assumption)
  · exact .stop _ _ _ _ _ (by assumption) (by assumption) (by assumption) (by assumption)

theorem TerminalCommit.completed {req : TerminalRequest} {s t : World}
    (commit : TerminalCommit req s t) : req.completed t := by
  cases commit
  · simp [TerminalRequest.completed, TerminalRequest.key, put]
  · simp [TerminalRequest.completed, TerminalRequest.key, World.stopFamily, Issue.withStop, put]

theorem TerminalCommit.wasReady {req : TerminalRequest} {s t : World}
    (commit : TerminalCommit req s t) : req.ready s := by
  cases commit
  · exact ⟨_, by assumption, by assumption, by assumption, by assumption, by assumption,
      by assumption, by assumption, by assumption⟩
  · exact ⟨_, by assumption, by assumption, by assumption, by assumption, by assumption, by assumption⟩

theorem TerminalCommit.stopKeepsActor {s t : World} {key : EscalationKey} {actor : StopActor}
    {mode session : Nat} (commit : TerminalCommit (.stop key actor mode session) s t) :
    ∃ x, t.dispatch.issues key.issue = some x ∧ x.stopped = some ⟨key, actor, key.epoch + 1⟩ := by
  cases commit
  simp [World.stopFamily, Issue.withStop, put]

theorem TerminalCommit.stopAlsoStopsDescendant {s t : World} {key : EscalationKey} {actor : StopActor}
    {mode session : Nat} (commit : TerminalCommit (.stop key actor mode session) s t)
    (i : IssueId) (child : Issue) (different : i ≠ key.issue)
    (linked : Descendant s.dispatch.parents i key.issue)
    (found : s.dispatch.issues i = some child) (openChild : child.row.status ≠ .done) :
    t.dispatch.issues i = some (child.withStop (child.key i) actor) := by
  cases commit
  exact World.stopFamilyCommitsDescendant _ _ _ _ _ _ different linked found openChild

theorem TerminalCommit.stopAlsoStopsChild {s t : World} {key : EscalationKey} {actor : StopActor}
    {mode session : Nat} (commit : TerminalCommit (.stop key actor mode session) s t)
    (i : IssueId) (child : Issue) (different : i ≠ key.issue) (linked : s.dispatch.parents i = some key.issue)
    (found : s.dispatch.issues i = some child) (openChild : child.row.status ≠ .done) :
    t.dispatch.issues i = some (child.withStop (child.key i) actor) :=
  commit.stopAlsoStopsDescendant i child different (.child linked) found openChild

theorem readyTerminalCommit (req : TerminalRequest) (s : World) (ready : req.ready s) :
    ∃ t, TerminalCommit req s t := by
  cases req with
  | close key actor mode authority =>
    obtain ⟨x, found, epoch, active, custody, basis, stepless, currentMode, currentAuthority⟩ := ready
    exact ⟨_, .close s key actor mode authority x found epoch active custody basis stepless currentMode currentAuthority⟩
  | stop key actor mode session =>
    obtain ⟨x, found, epoch, active, allowed, currentMode, currentAuthority⟩ := ready
    exact ⟨_, .stop s key actor mode session x found epoch active allowed currentMode currentAuthority⟩

/-- The authenticated request envelope has to name an extant issue and its
current epoch. Passing the close basis is a separate check at receipt. -/
def TerminalRequest.submittable (req : TerminalRequest) (w : World) : Prop :=
  match req with
  | .close key actor mode attempt =>
    ∃ x, w.dispatch.issues key.issue = some x ∧ key = x.key key.issue ∧
      actor = x.custody.architect ∧ mode = x.modeEpoch ∧ w.currentArchitect key attempt
  | .stop key actor mode attempt =>
    ∃ x, w.dispatch.issues key.issue = some x ∧ key = x.key key.issue ∧
      x.custody.authorizesStop actor ∧ mode = x.modeEpoch ∧
      (∀ a, actor = .architect a → w.currentArchitect key attempt)

theorem TerminalRequest.readySubmittable {req : TerminalRequest} {w : World}
    (ready : req.ready w) : req.submittable w := by
  cases req with
  | close key actor mode attempt =>
    obtain ⟨x, found, epoch, _, custody, _, _, stamp, live⟩ := ready
    exact ⟨x, found, epoch, custody, stamp, live⟩
  | stop key actor mode attempt =>
    obtain ⟨x, found, epoch, _, custody, stamp, authority⟩ := ready
    exact ⟨x, found, epoch, custody, stamp, authority⟩

inductive TerminalStep : TerminalState → Part → TerminalAction → TerminalState → Prop where
  | engine (s : TerminalState) (owner : Part) (action : Action) (next : State)
      (step : Step s.engine owner action next) :
      TerminalStep s owner (.engine action) { s with engine := next }
  | external (s : TerminalState) (p : Part) (next : State) :
      TerminalStep s p .external { s with engine := next }
  | submit (s : TerminalState) (id : Nat) (req : TerminalRequest) (fresh : s.outbox id = none)
      (authorized : req.submittable s.engine.world) :
      TerminalStep s .agent (.submit id) { s with outbox := put s.outbox id (some req) }
  | accept (s : TerminalState) (id : Nat) (req : TerminalRequest) (after : World)
      (sent : s.outbox id = some req) (pending : s.replies id = none)
      (commit : TerminalCommit req s.engine.world after) :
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
  case submit other next fresh _ =>
    by_cases eq : id = other
    · subst other
      rw [fresh] at sent
      cases sent
    · simpa [put, eq] using sent

private theorem answerEnabled (s : TerminalState) (id : Nat) (req : TerminalRequest)
    (sent : s.outbox id = some req) (pending : s.replies id = none) :
    ∃ t, TerminalStep s .dispatch (.answer id) t := by
  by_cases ready : req.ready s.engine.world
  · obtain ⟨after, commit⟩ := readyTerminalCommit req _ ready
    exact ⟨_, .accept s id req after sent pending commit⟩
  · exact ⟨_, .refuse s id req sent pending ready⟩

private theorem answerRecordsResult {s t : TerminalState} {p : Part} {id : Nat} {req : TerminalRequest}
    (step : TerminalStep s p (.answer id) t) (sent : s.outbox id = some req) :
    (t.replies id = some .committed ∧ req.completed t.engine.world) ∨
      (t.replies id = some .refused ∧ t.architectNext id = some req.key.issue ∧ ¬ req.ready s.engine.world) := by
  cases step
  case accept =>
    apply Or.inl
    refine ⟨by simp [put], ?_⟩
    rename_i payload _ _ _ _
    have found : s.outbox id = some payload := by assumption
    have same : payload = req := Option.some.inj (found.symm.trans sent)
    subst req
    exact TerminalCommit.completed (by assumption)
  case refuse =>
    apply Or.inr
    rename_i payload _ _ _
    have found : s.outbox id = some payload := by assumption
    have same : payload = req := Option.some.inj (found.symm.trans sent)
    subst req
    exact ⟨by simp [put], by simp [put], by assumption⟩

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

/-- The receiver chooses commit or refusal from canonical state. Even a close
    that is refused discharges the engine's reply and posts the architect's act. -/
theorem r9C_correlatedTerminalAnswer (run : TerminalRun) (id n : Nat) (req : TerminalRequest)
    (sent : (run.state n).outbox id = some req) (pending : (run.state n).replies id = none)
    (dispatch : run.dispatchAvailable) :
    ∃ m ≥ n, run.action m = .answer id ∧ (run.state m).outbox id = some req := by
  apply Classical.byContradiction
  intro unanswered
  have stays (k : Nat) : (run.state (n + k)).outbox id = some req ∧
      (run.state (n + k)).replies id = none := by
    induction k with
    | zero => exact ⟨sent, pending⟩
    | succ k ih =>
      have notAnswer : run.action (n + k) ≠ .answer id :=
        fun eq => unanswered ⟨_, by omega, eq, ih.1⟩
      exact ⟨outboxPersists (run.valid (n + k)) ih.1,
        (otherStepKeepsReply (run.valid (n + k)) notAnswer).trans ih.2⟩
  obtain ⟨m, later, answered⟩ := dispatch id n (fun m later => by
    obtain ⟨k, rfl⟩ := Nat.exists_eq_add_of_le later
    exact answerEnabled _ id req (stays k).1 (stays k).2)
  obtain ⟨k, rfl⟩ := Nat.exists_eq_add_of_le later
  exact unanswered ⟨_, by omega, answered, (stays k).1⟩

theorem authorizedTerminalAnswerCommitsExactPayload {s t : TerminalState} {p : Part} {id : Nat}
    {req : TerminalRequest} (answer : TerminalStep s p (.answer id) t)
    (sent : s.outbox id = some req) (ready : req.ready s.engine.world) :
    t.replies id = some .committed ∧ TerminalCommit req s.engine.world t.engine.world := by
  cases answer
  case accept =>
    rename_i payload _ _ _ _
    have found : s.outbox id = some payload := by assumption
    have same : payload = req := Option.some.inj (found.symm.trans sent)
    subst payload
    exact ⟨by simp [put], by assumption⟩
  case refuse =>
    rename_i payload _ _ _
    have found : s.outbox id = some payload := by assumption
    have same : payload = req := Option.some.inj (found.symm.trans sent)
    subst payload
    exact (show ¬ req.ready s.engine.world from by assumption) ready |>.elim

theorem committedTerminalAnswerWasAuthorized {s t : TerminalState} {p : Part} {id : Nat}
    {req : TerminalRequest} (answer : TerminalStep s p (.answer id) t)
    (sent : s.outbox id = some req) (committed : t.replies id = some .committed) :
    req.ready s.engine.world := by
  cases answer
  case accept =>
    rename_i payload _ _ _ _
    have found : s.outbox id = some payload := by assumption
    have same : payload = req := Option.some.inj (found.symm.trans sent)
    subst payload
    exact TerminalCommit.wasReady (by assumption)
  case refuse =>
    simp [put] at committed

theorem r9A_terminalRequestAnswered (run : TerminalRun) (id n : Nat) (req : TerminalRequest)
    (sent : (run.state n).outbox id = some req) (pending : (run.state n).replies id = none)
    (dispatch : run.dispatchAvailable) : ∃ m > n, ∃ reply, (run.state m).replies id = some reply := by
  obtain ⟨m, later, event, payload⟩ := r9C_correlatedTerminalAnswer run id n req sent pending dispatch
  have step := run.valid m
  rw [event] at step
  rcases answerRecordsResult step payload with ⟨written, _⟩ | ⟨written, _⟩
  · exact ⟨m + 1, by omega, .committed, written⟩
  · exact ⟨m + 1, by omega, .refused, written⟩

theorem r9B_refusedTerminalRequestLeavesArchitect {s t : TerminalState} {p : Part} {id : Nat}
    {req : TerminalRequest} (answer : TerminalStep s p (.answer id) t)
    (sent : s.outbox id = some req) (refused : t.replies id = some .refused) :
    t.architectNext id = some req.key.issue := by
  rcases answerRecordsResult answer sent with ⟨commit, _⟩ | ⟨_, next, _⟩
  · have bad := Option.some.inj (commit.symm.trans refused)
    cases bad
  · exact next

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

section DescendantStop

private def stopRoot : Issue := { row := ⟨.in_progress, true, ⟨31, 2⟩⟩ }
private def stopMiddle (closed : Bool) : Issue :=
  { row := ⟨if closed then .done else .in_progress, true, ⟨47, 7⟩⟩ }
private def stopLeaf : Issue := { row := ⟨.in_progress, true, ⟨61, 11⟩⟩ }
private def stopUnrelated : Issue := { row := ⟨.in_progress, true, ⟨77, 13⟩⟩ }
private def stopClosed : Issue := { row := ⟨.done, true, ⟨83, 17⟩⟩ }

private def stopTree (closedMiddle : Bool) : World :=
  { dispatch := {
    issues := fun
      | 0 => some stopRoot
      | 1 => some (stopMiddle closedMiddle)
      | 2 => some stopLeaf
      | 3 => some stopUnrelated
      | 4 => some stopClosed
      | _ => none
    parents := fun
      | 1 | 4 => some 0
      | 2 => some 1
      | _ => none } }

/-- Dispatch stops the root, middle and leaf with their own old epochs and
one actor. A done middle row does not hide the open leaf. -/
theorem terminalStopCascadesAllLayers (closedMiddle : Bool) :
    ∃ after : World, TerminalCommit (.stop ⟨0, 2⟩ (.person 0) 0 0) (stopTree closedMiddle) after ∧
      after.dispatch.issues 0 = some (stopRoot.withStop ⟨0, 2⟩ (.person 0)) ∧
      after.dispatch.issues 1 =
        some (if closedMiddle then stopMiddle true else (stopMiddle false).withStop ⟨1, 7⟩ (.person 0)) ∧
      after.dispatch.issues 2 = some (stopLeaf.withStop ⟨2, 11⟩ (.person 0)) ∧
      after.dispatch.issues 3 = some stopUnrelated ∧ after.dispatch.issues 4 = some stopClosed ∧
      after.dispatch.parents = (stopTree closedMiddle).dispatch.parents := by
  have commit : TerminalCommit (.stop ⟨0, 2⟩ (.person 0) 0 0) (stopTree closedMiddle)
      ((stopTree closedMiddle).stopFamily ⟨0, 2⟩ stopRoot (.person 0)) :=
    .stop _ _ _ _ _ _ rfl rfl (Or.inl rfl) rfl rfl (by intro who actor; cases actor)
  refine ⟨_, commit, rfl, ?_, ?_, rfl, rfl, rfl⟩
  · cases closedMiddle <;> rfl
  · exact (stopTree closedMiddle).stopFamilyCommitsDescendant _ _ _ _ 2 (by decide)
      (.through (p := 1) rfl (.child rfl)) rfl (by decide)

#print axioms terminalStopCascadesAllLayers

end DescendantStop

end Engine.V7

import Engine.ProgressV7

namespace Engine.V7

open Engine.V6

inductive DispatchDuty where
  | deliver (id : Nat) | commit (obligation : Nat) (decision : AuthoredDecision)
  deriving DecidableEq, Repr

def DispatchDuty.effect : DispatchDuty → EngineDuty
  | .deliver id => .deliverReport id
  | .commit id decision => .commitWork id decision

inductive WorkReply where
  | committed | preconditionFailed
  deriving DecidableEq, Repr

structure WorkState where
  engine : State
  requests : Table Nat DispatchDuty := fun _ => none
  replies : Table Nat WorkReply := fun _ => none

inductive WorkAction where
  | engine (action : Action) | external | enqueue (id : Nat) (duty : DispatchDuty) | answer (id : Nat)
  | rejectDecision (obligation transport : Nat)
  deriving DecidableEq, Repr

/-- Dispatch may reject the durable authored decision directly only before an
ordinary work request exists. The sender's outbox remains untouched. -/
def WorkState.mayRejectDecision (s : WorkState) (obligation : Nat) (d : AuthoredDecision) : Prop :=
  let w := s.engine.world
  (∃ owed row, w.dispatch.obligations obligation = some owed ∧ owed.key = d.key ∧
    w.dispatch.issues d.key.issue = some row ∧ d.key = row.key d.key.issue ∧ row.active ∧
    row.stepless = true ∧ w.workDecisionInvalid d row) ∧
    w.agents.decisions obligation = some d ∧ w.dispatch.decided obligation = none ∧
    w.dispatch.workRejections obligation = none ∧
    ∀ transport, s.requests transport ≠ some (.commit obligation d)

def WorkState.rejectDecision (s : WorkState) (obligation transport : Nat) (d : AuthoredDecision) : WorkState :=
  let w := s.engine.world
  { s with
    engine := { s.engine with world := { w with dispatch := { w.dispatch with
      workRejections := put w.dispatch.workRejections obligation (some ⟨transport, d⟩) } } }
    replies := put s.replies transport (some .preconditionFailed) }

def WorkState.refuse (s : WorkState) (transport : Nat) (duty : DispatchDuty) : WorkState :=
  let w := s.engine.world
  let rejections := w.dispatch.workRejections
  let next := match duty with
    | .deliver _ => rejections
    | .commit id d =>
      if w.agents.decisions id = some d ∧ rejections id = none then
        put rejections id (some ⟨transport, d⟩)
      else rejections
  { s with
    engine := { s.engine with world := { w with dispatch := { w.dispatch with workRejections := next } } }
    replies := put s.replies transport (some .preconditionFailed) }

def WorkState.uniqueDecisionTransport (s : WorkState) : DispatchDuty → Prop
  | .deliver _ => True
  | .commit id d => ∀ transport, s.requests transport ≠ some (.commit id d)

-- Request ID is a durable sender identity. A transport retry cannot overwrite
-- the request, consume the first answer, or manufacture a new action.
inductive WorkStep : WorkState → Part → WorkAction → WorkState → Prop where
  | engine (s : WorkState) (p : Part) (e : Action) (t : State) (step : Step s.engine p e t) :
      WorkStep s p (.engine e) { s with engine := t }
  | external (s : WorkState) (p : Part) (next : State) :
      WorkStep s p .external { s with engine := next }
  | enqueue (s : WorkState) (id : Nat) (duty : DispatchDuty)
      (ready : duty.effect.ready s.engine.world) (unused : s.requests id = none)
      (unanswered : s.replies id = none := by rfl)
      (unique : s.uniqueDecisionTransport duty := by trivial) :
      WorkStep s .daemon (.enqueue id duty) { s with requests := put s.requests id (some duty) }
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
      WorkStep s .dispatch (.answer id) (s.refuse id duty)
  | rejectDecision (s : WorkState) (obligation transport : Nat) (d : AuthoredDecision)
      (invalid : s.mayRejectDecision obligation d)
      (fresh : s.requests transport = none) (pending : s.replies transport = none) :
      WorkStep s .dispatch (.rejectDecision obligation transport) (s.rejectDecision obligation transport d)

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
  case enqueue other d ready fresh _ _ =>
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

/-- An unanswered colliding request takes the ordinary refusal edge. The
handler records its own envelope and does not alter the accepted work. -/
theorem collidingWorkIsRefused (s : WorkState) (transport obligation : Nat) (d : AuthoredDecision)
    (sent : s.requests transport = some (.commit obligation d)) (pending : s.replies transport = none)
    (authored : s.engine.world.agents.decisions obligation = some d)
    (notCommitted : s.engine.world.dispatch.decided obligation = none)
    (notRejected : s.engine.world.dispatch.workRejections obligation = none)
    (collision : ¬ s.engine.world.canClaimWorker d) :
    let t := s.refuse transport (.commit obligation d)
    WorkStep s .dispatch (.answer transport) t ∧
      t.engine.world.dispatch.workRejections obligation = some ⟨transport, d⟩ ∧
      t.replies transport = some .preconditionFailed ∧ t.engine.world.dispatch.work = s.engine.world.dispatch.work := by
  have notReady : ¬ (DispatchDuty.commit obligation d).effect.ready s.engine.world := by
    rintro ⟨_, _, _, _, _, _, _, ⟨_, _, _, _, _, _, claim⟩, _, _⟩
    exact collision claim
  have notDone : ¬ (DispatchDuty.commit obligation d).effect.completed s.engine.world := by
    intro done
    cases notCommitted.symm.trans done.2
  refine ⟨.refuse _ _ _ sent pending notReady notDone, ?_, ?_, rfl⟩
  · simp [WorkState.refuse, authored, notRejected, put]
  · simp [WorkState.refuse, put]

/-- A completed exact request replays without taking another claim. -/
theorem completedWorkReplaysWithoutClaim (s : WorkState) (transport obligation : Nat) (d : AuthoredDecision)
    (sent : s.requests transport = some (.commit obligation d)) (pending : s.replies transport = none)
    (completed : (DispatchDuty.commit obligation d).effect.completed s.engine.world) :
    WorkStep s .dispatch (.answer transport) { s with replies := put s.replies transport (some .committed) } :=
  .replay _ _ _ sent pending completed

#print axioms collidingWorkIsRefused
#print axioms completedWorkReplaysWithoutClaim

private theorem answerRegistersReply {s t : WorkState} {p : Part} {id : Nat}
    (step : WorkStep s p (.answer id) t) : ∃ reply, t.replies id = some reply := by
  cases step <;> simp [WorkState.refuse, put]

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

private def reportIssue : Issue := { row := ⟨.in_progress, true, ⟨2, 0⟩⟩ }
private def report : AuthoredReport := ⟨⟨0, 0⟩, 2, 3, .workReady, 0, ⟨0, 1⟩, 9⟩
private def source : WorkState := { engine := { world := {
  dispatch := {
    issues := put (fun _ => none) 0 (some reportIssue)
    work := fun i => if i = 0 then put (fun _ => none) ⟨0, 1⟩ (some ⟨1, 2⟩) else fun _ => none }
  daemon := { attempts := put (fun _ => none) 2 (some ⟨⟨0, 0⟩, .worker, .running⟩) }
  agents := { reports := put (fun _ => none) 4 (some report) } } } }
private def sentReport : WorkState := { source with
  requests := put source.requests 5 (some (.deliver 4)) }
private def recordedReport : World := { source.engine.world with
  dispatch := { source.engine.world.dispatch with
    recordedReports := put source.engine.world.dispatch.recordedReports 4 (some report)
    obligations := put source.engine.world.dispatch.obligations 3 (some ⟨⟨0, 0⟩, 0, none⟩) } }
private def recorded : WorkState := { sentReport with
  engine := { sentReport.engine with world := recordedReport }
  replies := put sentReport.replies 5 (some .committed) }

private def reportRun : WorkRun where
  state | 0 => source | 1 => sentReport | _ + 2 => recorded
  owner | 0 => .daemon | 1 => .dispatch | _ + 2 => .daemon
  action | 0 => .enqueue 5 (.deliver 4) | 1 => .answer 5 | _ + 2 => .engine (.engine .reboot)
  valid n := by
    match n with
    | 0 =>
      exact .enqueue source 5 (.deliver 4)
        ⟨report, reportIssue, rfl, rfl, rfl, rfl, rfl, ⟨rfl, rfl, rfl, ⟨_, rfl, Or.inl rfl⟩, Or.inl rfl⟩⟩ rfl
    | 1 =>
      exact .execute sentReport 5 (.deliver 4) recordedReport rfl rfl
        (.recordReport source.engine.world 4 0 report reportIssue rfl rfl rfl rfl rfl
          ⟨rfl, rfl, rfl, ⟨_, rfl, Or.inl rfl⟩, Or.inl rfl⟩)
    | _ + 2 =>
      exact .engine recorded .daemon (.engine .reboot) recorded.engine
        (.engine recorded.engine .daemon .reboot recordedReport (.reboot _) rfl)

private theorem answerNeedsRequest {s t : WorkState} {p : Part} {id : Nat}
    (step : WorkStep s p (.answer id) t) : (∃ duty, s.requests id = some duty) ∧ s.replies id = none := by
  cases step <;> exact ⟨⟨_, by assumption⟩, by assumption⟩

/-- Fairness is inhabited at an unanswered durable report; the actual handler
    writes the report and its obligation, so readiness is false afterwards. -/
theorem fairRecordedReportWitness : ∃ run : WorkRun,
    (run.state 1).requests 5 = some (.deliver 4) ∧ (run.state 1).replies 5 = none ∧
    run.dispatchAvailable ∧ run.action 1 = .answer 5 ∧
    (run.state 2).replies 5 = some .committed ∧
    (EngineDuty.deliverReport 4).completed (run.state 2).engine.world ∧
    ¬ (EngineDuty.deliverReport 4).ready (run.state 2).engine.world := by
  refine ⟨reportRun, rfl, rfl, ?_, rfl, rfl, ⟨report, ⟨⟨0, 0⟩, 0, none⟩, rfl, rfl, rfl⟩, ?_⟩
  · intro id n always
    obtain ⟨t, step⟩ := always (n + 2) (by omega)
    obtain ⟨⟨duty, sent⟩, pending⟩ := answerNeedsRequest step
    change (if id = 5 then some (DispatchDuty.deliver 4) else none) = some duty at sent
    change (if id = 5 then some WorkReply.committed else none) = none at pending
    by_cases same : id = 5
    · simp [same] at pending
    · simp [same] at sent
  · rintro ⟨_, _, _, _, _, absent, _⟩
    cases absent

end Engine.V7

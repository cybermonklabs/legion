import Engine.Contracts

namespace Engine.V7.Contracts.Proofs.R9

open Engine.V6 TimedFleet

/-! One composed step keeps an issue's current run unless it replaces that
run. Every original native route, the tracked gap route and every sender move
is inverted below. Dispatch's close and stop record a receipt for the exact
run they end; a resume, an admission and a direct start need a row that is not
current; every other writer keeps the operational row. -/

private abbrev LiveRun (w : World) (key : EscalationKey) : Prop :=
  ∃ x, w.dispatch.issues key.issue = some x ∧ key = x.key key.issue ∧ x.active

private abbrev RolledRun (w : World) (key : EscalationKey) : Prop :=
  ∃ x, w.dispatch.issues key.issue = some x ∧ key.epoch < (x.key key.issue).epoch

private def RunFrame (s t : World) : Prop :=
  ∀ key, LiveRun s key → LiveRun t key ∨ RolledRun t key

/-- What one rewritten row does to the run it held. -/
private def RowRun (i : IssueId) (before after : Issue) : Prop :=
  ∀ key : EscalationKey, key = before.key i → before.active →
    (key = after.key i ∧ after.active) ∨ key.epoch < (after.key i).epoch

private theorem runTableUnchanged {s t : World} (same : t.dispatch.issues = s.dispatch.issues) :
    RunFrame s t := by
  intro key live
  obtain ⟨x, found, current, active⟩ := live
  exact Or.inl ⟨x, (congrFun same key.issue).trans found, current, active⟩

private theorem runPut {s t : World} {i : IssueId} {before after : Issue}
    (found : s.dispatch.issues i = some before)
    (putRow : t.dispatch.issues = put s.dispatch.issues i (some after))
    (row : RowRun i before after) : RunFrame s t := by
  intro key live
  obtain ⟨x, stored, current, active⟩ := live
  by_cases owns : key.issue = i
  · rw [owns] at stored current
    have equal : x = before := Option.some.inj (stored.symm.trans found)
    rw [equal] at current active
    have written : t.dispatch.issues key.issue = some after := by
      rw [putRow, owns]
      simp [put]
    rcases row key current active with ⟨now, alive⟩ | rolled
    · exact Or.inl ⟨after, written, by rw [owns]; exact now, alive⟩
    · exact Or.inr ⟨after, written, by rw [owns]; exact rolled⟩
  · exact Or.inl ⟨x, by rw [putRow]; simpa [put, owns] using stored, current, active⟩

private theorem runCreate {s t : World} {i : IssueId} {after : Issue}
    (absent : s.dispatch.issues i = none)
    (putRow : t.dispatch.issues = put s.dispatch.issues i (some after)) : RunFrame s t := by
  intro key live
  obtain ⟨x, stored, current, active⟩ := live
  have other : key.issue ≠ i := by
    intro same
    rw [same, absent] at stored
    cases stored
  exact Or.inl ⟨x, by rw [putRow]; simpa [put, other] using stored, current, active⟩

private theorem sameRowRun {i : IssueId} {before after : Issue} (same : before.row = after.row) :
    RowRun i before after := by
  intro key current active
  left
  constructor
  · rw [current]
    simp only [Issue.key, same]
  · unfold Issue.active at active ⊢
    rw [← same]
    exact active

/-- A reparent edits the row without changing its status or run epoch. -/
private theorem keptStatusEditRun {i : IssueId} {before after : Issue}
    (edited : after.row = before.row.edit before.row.status false) : RowRun i before after := by
  intro key current active
  left
  constructor
  · rw [current]
    simp [Issue.key, edited, V3.IssueRow.edit]
  · unfold Issue.active at active ⊢
    rw [edited]
    exact active

/-- Close retires the exact active run by advancing its run epoch. -/
private theorem closedRun {i : IssueId} {before after : Issue}
    (edited : after.row = before.row.edit .done true) : RowRun i before after := by
  intro key current _
  rw [current]
  simp [Issue.key, edited, V3.IssueRow.edit]

private theorem inactiveRun {i : IssueId} {before after : Issue} (inactive : ¬ before.active) :
    RowRun i before after := by
  intro _ _ active
  exact absurd active inactive

private theorem todoInactive {x : Issue} (todo : x.row.status = .todo) : ¬ x.active := by
  intro active
  unfold Issue.active at active
  rw [todo] at active
  rcases active with h | h | h | h <;> cases h

private theorem backlogInactive {x : Issue} (backlog : x.row.status = .backlog) : ¬ x.active := by
  intro active
  unfold Issue.active at active
  rw [backlog] at active
  rcases active with h | h | h | h <;> cases h

private theorem grantNeedsTodo {row after : V3.IssueRow} {read : V3.Basis} {grant : V3.Grant}
    (granted : V3.grantAdmission row read true = some (after, grant)) : row.status = .todo := by
  unfold V3.grantAdmission at granted
  split at granted
  · rename_i ready
    exact ready.2.1
  · cases granted

/-- A stop commits, on the stopped run and on each open descendant run, a
receipt naming that exact run. Every other row is untouched. -/
private theorem stopFamilyRolls {s : World} {key : EscalationKey} {row : Issue} {actor : StopActor}
    {i : IssueId} (parent : s.dispatch.issues i = some row) (epoch : key = row.key i) :
    RunFrame s (s.stopFamily key row actor) := by
  have scope : key.issue = i := congrArg EscalationKey.issue epoch
  intro k live
  obtain ⟨x, found, current, active⟩ := live
  by_cases root : k.issue = key.issue
  · rw [root, scope] at found
    have equal : x = row := Option.some.inj (found.symm.trans parent)
    rw [equal] at current
    refine Or.inr ⟨row.withStop key actor, ?_, ?_⟩
    · simp [World.stopFamily, put, root]
    · rw [current]
      simp [Issue.key, Issue.withStop, V3.IssueRow.edit]
  · by_cases affected : s.stopDescendant key.issue k.issue
    · by_cases done : x.row.status = .done
      · exact Or.inl ⟨x, by simp [World.stopFamily, put, root, affected, found, done], current, active⟩
      · exact Or.inr ⟨x.withStop (x.key k.issue) actor,
          by simp [World.stopFamily, put, root, affected, found, done],
          by rw [current]; simp [Issue.key, Issue.withStop, V3.IssueRow.edit]⟩
    · exact Or.inl ⟨x, by simp [World.stopFamily, put, root, affected, found], current, active⟩

private theorem worldStepRun {s t : World} {p e} (move : Move s p e t) : RunFrame s t := by
  cases move <;> try exact runTableUnchanged rfl
  case create => exact runCreate (by assumption) rfl
  case admit =>
    expose_names
    exact runPut current rfl (inactiveRun (todoInactive (grantNeedsTodo committed)))
  case resume =>
    expose_names
    exact runPut found rfl (inactiveRun (backlogInactive stopped))
  case reparent =>
    expose_names
    exact runPut found rfl (keptStatusEditRun rfl)
  case recordBasis =>
    expose_names
    exact runPut existing rfl (sameRowRun rfl)
  case close =>
    expose_names
    exact runPut current rfl (closedRun rfl)
  case stop =>
    expose_names
    exact stopFamilyRolls current epoch
  case fenceMode =>
    expose_names
    exact runPut found rfl (sameRowRun rfl)

private theorem engineStepRun {s t : V7.State} {p e} (move : V7.Step s p e t) :
    RunFrame s.world t.world := by
  cases move <;> try exact runTableUnchanged rfl
  case engine => exact worldStepRun (by assumption)
  case stopForChild =>
    expose_names
    exact stopFamilyRolls found epoch

private theorem admissionStepRun {s t : Admission.State} {p e}
    (move : Admission.Step s p e t) (allowed : Fleet.allowAdmission e) : RunFrame s.world t.world := by
  cases move <;> try exact runTableUnchanged rfl
  case stopWaiting =>
    expose_names
    exact stopFamilyRolls found rfl
  case answer =>
    unfold Admission.State.answer
    split <;> try exact runTableUnchanged rfl
    split <;> try exact runTableUnchanged rfl
    split <;> try exact runTableUnchanged rfl
    exact runPut (by assumption) rfl (inactiveRun (todoInactive (grantNeedsTodo (by assumption))))
  all_goals exact allowed.elim

private theorem terminalCommitRun {s t : World} {req : TerminalRequest} (commit : TerminalCommit req s t) :
    RunFrame s t := by
  cases commit
  case close =>
    expose_names
    exact runPut found rfl (closedRun rfl)
  case stop =>
    expose_names
    exact stopFamilyRolls found epoch

private theorem fleetStepRun {s t : Fleet.State} {p e} (move : Fleet.Step s p e t) :
    RunFrame s.engine.world t.engine.world := by
  cases move <;> try exact runTableUnchanged rfl
  case engine => exact engineStepRun (by assumption)
  case admission => exact admissionStepRun (by assumption) (by assumption)
  case work =>
    cases ‹WorkStep _ _ _ _› <;> try exact runTableUnchanged rfl
    case execute => exact worldStepRun (by assumption)
    all_goals expose_names; exact (show False from allowed).elim
  case terminal =>
    cases ‹TerminalStep _ _ _ _› <;> try exact runTableUnchanged rfl
    case accept => exact terminalCommitRun (by assumption)
    all_goals expose_names; exact (show False from allowed).elim

private theorem timedStepRun {s t : TimedFleet.State} {p event} (move : TimedFleet.Step s p event t) :
    RunFrame (NativeDrain.world s) (NativeDrain.world t) :=
  fleetStepRun (TimedFleet.projectsFleet move)

private theorem observedRun {s t : TimedFleet.State} {event}
    (move : AdmissionControls.DispatchObservation s event t) :
    RunFrame (NativeDrain.world s) (NativeDrain.world t) := by
  cases move <;> try exact runTableUnchanged rfl
  exact runPut (by assumption) rfl (inactiveRun (todoInactive (by assumption)))

private theorem readyRun {s : TimedFleet.State} {id ticket w}
    (ready : Move (NativeDrain.world s) .daemon (.receiveRunning id) w) :
    RunFrame (NativeDrain.world s) (NativeDrain.world (NativeTiming.acceptReady s id ticket w)) := by
  cases ready
  unfold NativeTiming.acceptReady
  split <;> exact runTableUnchanged rfl

private theorem trainRun {flag s t f next p e} (move : NativeFinalization.StepWith flag s f p e t next) :
    RunFrame (NativeDrain.world f) (NativeDrain.world next) := by
  cases move <;> try exact runTableUnchanged rfl
  case select =>
    expose_names
    exact runPut found rfl (sameRowRun rfl)
  case approve =>
    expose_names
    exact runPut found rfl (sameRowRun rfl)
  case observeOpen =>
    unfold NativeFinalization.observeOpenFleet
    split
    · expose_names
      exact runPut found rfl (sameRowRun rfl)
    · exact runTableUnchanged rfl
  case record =>
    unfold NativeFinalization.recordFleet
    split
    · expose_names
      exact runPut found rfl (sameRowRun rfl)
    · exact runTableUnchanged rfl

private theorem attachedRun (f : TimedFleet.State) (issue : IssueId) (next : OpaqueModeDrain.State)
    (old : OpaqueModeDrain.State) (observes : RuleRunner.observeMode f issue old) :
    RunFrame (NativeDrain.world f) (NativeDrain.world (RuleRunner.reflectMode f issue next)) := by
  obtain ⟨row, found, _, _⟩ := observes
  change (NativeDrain.world f).dispatch.issues issue = some row at found
  apply runPut (after := { row with modeEpoch := next.epoch, stepless := RuleRunner.modeIsA2 next })
    found _ (sameRowRun rfl)
  change put (NativeDrain.world f).dispatch.issues issue ((NativeDrain.world f).dispatch.issues issue |>.map _) = _
  rw [found]
  rfl

private theorem drainRun {s t : NativeDrain.State} {f g p e owner}
    (move : NativeDrain.Step s f p e t g) (scopedIssue : e.cutoverIssue = some owner) :
    RunFrame (NativeDrain.world f) (NativeDrain.world g) := by
  cases move <;> try exact runTableUnchanged rfl
  case fleet => cases scopedIssue
  case cancelWorkerReservation =>
    unfold NativeDrain.writeWorkerRedecision
    split <;> exact runTableUnchanged rfl
  all_goals
    expose_names
    exact runPut found rfl (sameRowRun rfl)

private theorem nativeStepRun {s t : RuleRunner.State} {p e} (move : RuleRunner.Step Original s p e t) :
    RunFrame (world s) (world t) := by
  cases move <;> try exact runTableUnchanged rfl
  case fleet => exact timedStepRun (Audit.originalStep (by assumption))
  case mode => exact attachedRun _ _ _ _ (by assumption)
  case admission =>
    cases ‹AdmissionControls.MoveWith _ _ _ _ _› <;> first
    | exact timedStepRun (by assumption)
    | exact observedRun (by assumption)
    | contradiction
  case gap =>
    cases ‹GapControls.Step _ _ _ _ _› <;> first
    | exact runTableUnchanged rfl
    | exact timedStepRun (by assumption)
    | contradiction
  case parent =>
    rcases ParentCapacityControls.originalMoves (by assumption) with actual | ⟨_, observed⟩
    · exact timedStepRun actual
    · exact observedRun observed
  case acceptReady => exact readyRun (by assumption)
  case recoverReady => exact readyRun (by assumption)
  case workerClock =>
    cases ‹NativeWorker.Step _ _ _ _ _ _ _ _ _› <;> exact runTableUnchanged rfl
  case workerDueSource =>
    cases ‹WorkerDueSource.Step _ _ _ _ _ _ _› <;> exact runTableUnchanged rfl
  case drain => exact drainRun (by assumption) (by assumption)
  case dutyInput =>
    cases ‹NativeDuties.DutyIntake _ _ _ _ _ _ _ _ _ _› <;> try exact runTableUnchanged rfl
    cases ‹NativeDuties.Step _ _ _ _ _ _ _ _›
    cases ‹NativeDuties.Duty› <;> exact runTableUnchanged rfl
  case trainInput =>
    rcases (‹NativeFinalization.Intake _ _ _ _ _ _›).effectOrUnchanged with actual | ⟨_, rfl⟩
    · exact trainRun actual
    · exact runTableUnchanged rfl
  case duties =>
    cases ‹NativeDuties.Step _ _ _ _ _ _ _ _› <;> try exact runTableUnchanged rfl
    case delivery => contradiction
    case check =>
      expose_names
      exact runPut found rfl (sameRowRun rfl)
    case finalized =>
      expose_names
      intro run live
      exact trainRun recorded run live
  case finalization => exact trainRun (by assumption)
  case creditWrongDelivery => expose_names; simp [RuleRunner.Rules.creditsWrongDelivery] at fault
  case eligibility =>
    expose_names
    rcases applied with ⟨_, rfl⟩ | ⟨_, rfl⟩
    · exact timedStepRun (Audit.originalStep publish)
    · exact runTableUnchanged rfl

private theorem stepRunFrame (r : Runner Original) (n : Nat) :
    RunFrame (world (r.state n)) (world (r.state (n + 1))) := by
  cases sender : r.senderEvent n with
  | some action => rw [((r.senderMoveAt n action).mp sender).2.1]; exact runTableUnchanged rfl
  | none =>
    have actual := r.valid n
    rw [sender] at actual
    exact nativeStepRun (by simpa only [Runner.policy, ite_self] using actual.1)

/-- An issue's current run stays current across the next actual step unless
that step's target state replaces it: Dispatch closed or stopped that exact
run, or the issue row now names a later run. -/
theorem currentPersistsUnlessReplaced (r : Runner Original) (n : Nat) (key : EscalationKey)
    (current : (timed (r.state n)).current key) (notReplaced : ¬ IssueReplaced r (n + 1) key) :
    (timed (r.state (n + 1))).current key := by
  rcases stepRunFrame r n key current with live | rolled
  · exact live
  · obtain ⟨row, found, strict⟩ := rolled
    exact (notReplaced ⟨row, found, Or.inr (Or.inr fun same =>
      Nat.ne_of_lt strict (congrArg EscalationKey.epoch same))⟩).elim

/-- Once a current run is not active after an original step, that step
advanced its epoch. Later states cannot revive that key by activity alone. -/
theorem currentOrLaterRunEpoch (r : Runner Original) (n : Nat) (key : EscalationKey)
    (current : (timed (r.state n)).current key) :
    (timed (r.state (n + 1))).current key ∨
      ∃ row, (world (r.state (n + 1))).dispatch.issues key.issue = some row ∧ key.epoch < (row.key key.issue).epoch :=
  stepRunFrame r n key current

#print axioms currentOrLaterRunEpoch
#print axioms currentPersistsUnlessReplaced

end Engine.V7.Contracts.Proofs.R9

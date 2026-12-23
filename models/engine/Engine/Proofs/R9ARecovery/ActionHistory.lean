import Engine.Contracts

namespace Engine.V7.Contracts.Proofs.R9ARecovery

open Engine.V6 TimedFleet

private def RowPersists {α : Type} (s t : Table Nat α) : Prop :=
  ∀ id value, s id = some value → t id = some value

private def DecisionBirth (s t : World) : Prop :=
  ∀ id, s.dispatch.decided id = none → t.dispatch.decided id ≠ none →
    ∃ d debt, s.agents.decisions id = some d ∧ t.dispatch.decided id = some d.work ∧
      t.dispatch.work d.key.issue d.request = some d.work ∧ s.canClaimWorker d ∧
      s.dispatch.obligations id = some debt ∧ debt.key = d.key

private def WorkBirth (s t : World) : Prop :=
  ∀ issue req, s.dispatch.work issue req = none → t.dispatch.work issue req ≠ none →
    ∃ row, t.dispatch.issues issue = some row ∧ (⟨issue, req.runEpoch⟩ : EscalationKey) = row.key issue ∧ row.active ∧
      ∃ id d, s.agents.decisions id = some d ∧ t.agents.decisions id = some d ∧
        d.key = ⟨issue, req.runEpoch⟩ ∧ d.request = req ∧
        s.canClaimWorker d ∧ t.dispatch.decided id = some d.work ∧
        t.dispatch.work issue req = some d.work ∧ t.daemon.attempts d.work.worker = none ∧
        s.dispatch.decided id = none ∧ ∃ owed, s.dispatch.obligations id = some owed ∧ owed.key = d.key

private def AuthoredBirth (s t : World) : Prop :=
  ∀ id d, s.agents.decisions id = none → t.agents.decisions id = some d →
    ∃ owed row, s.dispatch.obligations id = some owed ∧ owed.key = d.key ∧
      s.dispatch.issues d.key.issue = some row ∧ s.decisionMayCommit d row

private def AskPublicationBirth (s t : World) : Prop :=
  ∀ id ask, s.dispatch.personAsks id = none → t.dispatch.personAsks id = some ask →
    s.agents.personAskIntents id = some ask

private def ActionHistory (s t : World) : Prop :=
  RowPersists s.agents.decisions t.agents.decisions ∧
  RowPersists s.agents.personAskIntents t.agents.personAskIntents ∧
  RowPersists s.dispatch.decided t.dispatch.decided ∧ DecisionBirth s t ∧ WorkBirth s t ∧
    AuthoredBirth s t ∧ AskPublicationBirth s t

private theorem noDecisionBirth {s t : World} (same : t.dispatch.decided = s.dispatch.decided) :
    DecisionBirth s t := fun id absent wrote => False.elim (wrote ((congrFun same id).trans absent))

private theorem noWorkBirth {s t : World} (same : t.dispatch.work = s.dispatch.work) :
    WorkBirth s t := fun issue req absent wrote => False.elim (wrote ((congrFun (congrFun same issue) req).trans absent))

private theorem noAuthoredBirth {s t : World} (same : t.agents.decisions = s.agents.decisions) :
    AuthoredBirth s t := by
  intro id d absent wrote
  rw [(congrFun same id).trans absent] at wrote
  cases wrote

private theorem noAskPublicationBirth {s t : World} (same : t.dispatch.personAsks = s.dispatch.personAsks) :
    AskPublicationBirth s t := by
  intro id ask absent wrote
  rw [(congrFun same id).trans absent] at wrote
  cases wrote

private theorem unchanged {s t : World} (decisions : t.agents.decisions = s.agents.decisions)
    (asks : t.agents.personAskIntents = s.agents.personAskIntents) (decided : t.dispatch.decided = s.dispatch.decided)
    (work : t.dispatch.work = s.dispatch.work := by rfl)
    (published : t.dispatch.personAsks = s.dispatch.personAsks := by rfl) :
    ActionHistory s t :=
  ⟨fun id _ found => (congrFun decisions id).trans found,
    fun id _ found => (congrFun asks id).trans found,
    fun id _ found => (congrFun decided id).trans found, noDecisionBirth decided, noWorkBirth work,
    noAuthoredBirth decisions, noAskPublicationBirth published⟩

private theorem freshInsertKeeps {α : Type} {s : Table Nat α} {id : Nat} {value : α}
    (empty : s id = none) : RowPersists s (put s id (some value)) := by
  intro other old found
  by_cases same : other = id
  · subst other
    rw [empty] at found
    cases found
  · simpa [put, same] using found

private theorem writtenWorkExists {row : V3.IssueRow} {current writer : Nat} {request : V3.RequestKey}
    {work : V3.WorkRequest} {before after : V3.WorkRecord}
    (written : V3.writeWork row current writer request work before = some after) : after request = some work := by
  unfold V3.writeWork at written
  split at written
  · split at written
    · cases written
      simp [put]
    · rename_i prior found
      split at written
      · rename_i same
        cases written
        simpa only [← same] using found
      · cases written
  · cases written

private theorem writtenWorkOutside {row : V3.IssueRow} {current writer : Nat} {request query : V3.RequestKey}
    {work : V3.WorkRequest} {before after : V3.WorkRecord}
    (written : V3.writeWork row current writer request work before = some after)
    (other : query ≠ request) : after query = before query := by
  unfold V3.writeWork at written
  split at written
  · split at written
    · cases written
      simp [put, other]
    · split at written
      · cases written
        rfl
      · cases written
  · cases written

private theorem writtenWorkEpoch {row : V3.IssueRow} {current writer : Nat} {request : V3.RequestKey}
    {work : V3.WorkRequest} {before after : V3.WorkRecord}
    (written : V3.writeWork row current writer request work before = some after) :
    row.basis.epoch = request.runEpoch := by
  unfold V3.writeWork at written
  split at written
  · rename_i permitted
    exact permitted.1
  · cases written

private theorem coreHistory {s t : World} {p e} (move : Move s p e t) : ActionHistory s t := by
  cases move <;> try exact unchanged rfl rfl rfl
  case decideWork =>
    expose_names
    refine ⟨freshInsertKeeps fresh, fun _ _ h => h, fun _ _ h => h, noDecisionBirth rfl, noWorkBirth rfl,
      ?_, noAskPublicationBirth rfl⟩
    intro query authored absent wrote
    by_cases sameId : query = id
    · subst query
      have exactDecision : d = authored := Option.some.inj (by simpa [put] using wrote)
      subst authored
      exact ⟨owed, x, found, answers, current, custody⟩
    · simp [put, sameId, absent] at wrote
  case authorAsk =>
    exact ⟨fun _ _ h => h, freshInsertKeeps (by assumption), fun _ _ h => h, noDecisionBirth rfl,
      noWorkBirth rfl, noAuthoredBirth rfl, noAskPublicationBirth rfl⟩
  case commitAsk =>
    expose_names
    refine ⟨fun _ _ h => h, fun _ _ h => h, fun _ _ h => h, noDecisionBirth rfl,
      noWorkBirth rfl, noAuthoredBirth rfl, ?_⟩
    intro query published absent wrote
    by_cases sameId : query = id
    · subst query
      have exactAsk : ask = published := Option.some.inj (by simpa [put] using wrote)
      subst published
      exact authored
    · simp [put, sameId, absent] at wrote
  case commitWork =>
    expose_names
    refine ⟨fun _ _ h => h, fun _ _ h => h, freshInsertKeeps (by assumption), ?_, ?_, noAuthoredBirth rfl,
      noAskPublicationBirth rfl⟩
    · intro query absent wrote
      have same : query = id := by
        by_cases other : query = id
        · exact other
        · simp [put, other, absent] at wrote
      subst query
      have bound : record d.request = some d.work := writtenWorkExists check
      have scope := congrArg EscalationKey.issue answers
      refine ⟨d, owed, decision, by simp [put], ?_, authority.2.2.2.2.2.2, obligation, answers⟩
      change (if d.key.issue = owed.key.issue then record else s.dispatch.work d.key.issue) d.request = some d.work
      rw [ite_eq_left scope.symm, bound]
    · intro issue req absent wrote
      change (if issue = owed.key.issue then record else s.dispatch.work issue) req ≠ none at wrote
      by_cases sameIssue : issue = owed.key.issue
      · subst issue
        rw [ite_eq_left rfl] at wrote
        have exactReq : req = d.request := by
          by_cases different : req = d.request
          · exact different
          · exact (wrote ((writtenWorkOutside check different).trans absent)).elim
        subst req
        have requestKey := congrArg (EscalationKey.mk owed.key.issue) (writtenWorkEpoch check).symm
        have sameIssue := congrArg EscalationKey.issue answers
        have scope : d.key = ⟨owed.key.issue, d.request.runEpoch⟩ := by
          have anchored := authority.1
          rw [← sameIssue] at anchored
          exact anchored.trans requestKey.symm
        have available := authority.2.2.2.2.2.2
        refine ⟨x, current, requestKey, authority.2.2.2.2.1, id, d, decision, decision, scope, rfl,
          available, by simp [put], ?_, available.2.1, uncommitted, owed, obligation, answers⟩
        change (if owed.key.issue = owed.key.issue then record else s.dispatch.work owed.key.issue) d.request = _
        rw [ite_eq_left rfl]
        exact writtenWorkExists check
      · rw [ite_eq_right sameIssue, absent] at wrote
        exact (wrote rfl).elim

private theorem engineHistory {s t : Engine.V7.State} {p e} (step : Engine.V7.Step s p e t) :
    ActionHistory s.world t.world := by
  cases step <;> first | exact unchanged rfl rfl rfl | exact coreHistory (by assumption)

private theorem fleetHistory {s t : Fleet.State} {p e} (step : Fleet.Step s p e t) :
    ActionHistory s.engine.world t.engine.world := by
  cases step <;> try exact unchanged rfl rfl rfl
  case engine => exact engineHistory (by assumption)
  case admission =>
    cases ‹Admission.Step _ _ _ _› <;> try exact unchanged rfl rfl rfl
    case answer =>
      simp only [Fleet.State.applyAdmission, Admission.State.answer]
      split <;> try exact unchanged rfl rfl rfl
      split <;> try exact unchanged rfl rfl rfl
      split <;> exact unchanged rfl rfl rfl
    case worldEvent => exact coreHistory (by assumption)
    case external => contradiction
  case work =>
    cases ‹WorkStep _ _ _ _› <;> first
    | exact unchanged rfl rfl rfl
    | contradiction
    | exact engineHistory (by assumption)
    | exact coreHistory (by assumption)
  case terminal =>
    cases ‹TerminalStep _ _ _ _› <;> first
    | exact unchanged rfl rfl rfl
    | contradiction
    | exact engineHistory (by assumption)
    | exact coreHistory (TerminalCommit.worldMove (by assumption))

private theorem timedHistory {s t : TimedFleet.State} {p e} (step : TimedFleet.Step s p e t) :
    ActionHistory s.fleet.engine.world t.fleet.engine.world := fleetHistory (projectsFleet step)

private theorem observedHistory {s t : TimedFleet.State} {e} (move : AdmissionControls.DispatchObservation s e t) :
    ActionHistory s.fleet.engine.world t.fleet.engine.world := by
  cases move <;> exact unchanged rfl rfl rfl

private theorem finalHistory {flag s t f next p event}
    (move : NativeFinalization.StepWith flag s f p event t next) :
    ActionHistory (NativeDuties.world f) (NativeDuties.world next) := by
  cases move <;> try exact unchanged rfl rfl rfl
  · unfold NativeFinalization.observeOpenFleet
    split <;> exact unchanged rfl rfl rfl
  · unfold NativeFinalization.recordFleet
    split <;> exact unchanged rfl rfl rfl

private theorem runnerHistory {s t : RuleRunner.State} {p e} (move : RuleRunner.Step Original s p e t) :
    ActionHistory (world s) (world t) := by
  cases move <;> try exact unchanged rfl rfl rfl
  case fleet => exact timedHistory (Audit.originalStep (by assumption))
  case admission =>
    cases ‹AdmissionControls.MoveWith _ _ _ _ _› <;> first
    | exact timedHistory (by assumption)
    | exact observedHistory (by assumption)
    | contradiction
  case gap =>
    cases ‹GapControls.Step _ _ _ _ _› <;> first
    | exact unchanged rfl rfl rfl
    | exact timedHistory (by assumption)
    | contradiction
  case parent =>
    rcases ParentCapacityControls.originalMoves ‹ParentCapacityControls.MoveWith _ _ _ _ _› with actual | ⟨_, o⟩
    · exact timedHistory actual
    · exact observedHistory o
  case acceptReady =>
    cases ‹Move _ .daemon (.receiveRunning _) _›
    simp only [world, NativeTiming.acceptReady]
    split <;> exact unchanged rfl rfl rfl
  case recoverReady =>
    cases ‹Move _ .daemon (.receiveRunning _) _›
    simp only [world, NativeTiming.acceptReady]
    split <;> exact unchanged rfl rfl rfl
  case workerClock =>
    cases ‹NativeWorker.Step _ _ _ _ _ _ _ _ _› <;>
      simp only [RuleRunner.Rules.afterWorkerClock] <;> exact unchanged rfl rfl rfl
  case workerDueSource => cases ‹WorkerDueSource.Step _ _ _ _ _ _ _› <;> exact unchanged rfl rfl rfl
  case drain =>
    cases ‹NativeDrain.Step _ _ _ _ _ _› <;> first
    | exact timedHistory (by assumption)
    | exact unchanged rfl rfl rfl
    | (cases ‹Option Nat› <;> exact unchanged rfl rfl rfl)
  case dutyInput =>
    cases ‹NativeDuties.DutyIntake _ _ _ _ _ _ _ _ _ _› <;> try exact unchanged rfl rfl rfl
    cases ‹NativeDuties.Step _ _ _ _ _ _ _ _›
    cases ‹NativeDuties.Duty› <;> exact unchanged rfl rfl rfl
  case trainInput =>
    rcases (‹NativeFinalization.Intake _ _ _ _ _ _›).effectOrUnchanged with accepted | ⟨_, same⟩
    · exact finalHistory accepted
    · rw [same]
      exact unchanged rfl rfl rfl
  case duties =>
    cases ‹NativeDuties.Step _ _ _ _ _ _ _ _› <;> try exact unchanged rfl rfl rfl
    case delivery => contradiction
    case finalized =>
      have remembered := finalHistory (‹NativeFinalization.Step _ _ _ _ _ _›)
      exact remembered
  case finalization => exact finalHistory (by assumption)
  case eligibility =>
    rcases ‹(_ ∧ _) ∨ (_ ∧ _)› with ⟨_, rfl⟩ | ⟨_, rfl⟩
    · exact timedHistory (Audit.originalStep (by assumption))
    · exact unchanged rfl rfl rfl
  case creditWrongDelivery => simp [RuleRunner.Rules.creditsWrongDelivery] at *

private theorem historyAt (r : Runner Original) (n : Nat) : ActionHistory (world (r.state n)) (world (r.state (n+1))) := by
  have step := r.valid n
  cases tag : r.senderEvent n with
  | none =>
    rw [tag] at step
    have original : r.policy n = Original := by simp [Runner.policy]
    have raw : RuleRunner.Step (r.policy n) (r.state n) (r.owner n) (r.event n) (r.state (n+1)) := step.1
    rw [original] at raw
    exact runnerHistory raw
  | some a =>
    rw [((r.senderMoveAt n a).mp tag).2.1]
    exact unchanged rfl rfl rfl

private theorem rowPersistsBetween {α : Type} {table : Nat → Table Nat α}
    (history : ∀ n, RowPersists (table n) (table (n+1))) (n m id : Nat)
    (order : n ≤ m) (value : α) (stored : table n id = some value) : table m id = some value := by
  obtain ⟨k, rfl⟩ := Nat.exists_eq_add_of_le order
  clear order
  induction k with
  | zero => simpa only [Nat.add_zero] using stored
  | succ k ih => exact history (n+k) id value ih

/-- A drain consumes the typed action, not the exact authored payload. -/
theorem authoredDecisionPersists (r : Runner Original) (n m id : Nat) (later : n ≤ m)
    (decision : AuthoredDecision) (saved : (world (r.state n)).agents.decisions id = some decision) :
    (world (r.state m)).agents.decisions id = some decision :=
  rowPersistsBetween (fun k => (historyAt r k).1) n m id later decision saved

theorem authoredAskPersists (r : Runner Original) (n m id : Nat) (later : n ≤ m)
    (ask : PersonAsk) (saved : (world (r.state n)).agents.personAskIntents id = some ask) :
    (world (r.state m)).agents.personAskIntents id = some ask :=
  rowPersistsBetween (fun k => (historyAt r k).2.1) n m id later ask saved

#print axioms authoredDecisionPersists
#print axioms authoredAskPersists

theorem recordedDecisionPersists (r : Runner Original) (n m id : Nat) (later : n ≤ m)
    (work : V3.WorkRequest) (saved : (world (r.state n)).dispatch.decided id = some work) :
    (world (r.state m)).dispatch.decided id = some work :=
  rowPersistsBetween (fun k => (historyAt r k).2.2.1) n m id later work saved

#print axioms recordedDecisionPersists

private theorem authoredAtBoth {α : Type} {table : Nat → Table Nat α}
    (history : ∀ n, RowPersists (table n) (table (n+1))) (n m id : Nat) {a b : α}
    (first : table n id = some a) (second : table m id = some b) : a = b := by
  rcases Nat.le_total n m with order | order
  · exact Option.some.inj ((rowPersistsBetween history n m id order a first).symm.trans second)
  · exact Option.some.inj (first.symm.trans (rowPersistsBetween history m n id order b second))

/-- Replay and unrelated engine work preserve both the exact authored payload
and the Dispatch record of its accepted decision. -/
theorem authoredDecidedPersists (r : Runner Original) (id n : Nat) (d : AuthoredDecision)
    (authored : (world (r.state n)).agents.decisions id = some d)
    (decided : (world (r.state n)).dispatch.decided id = some d.work) :
    ∀ m ≥ n, (world (r.state m)).agents.decisions id = some d ∧
      (world (r.state m)).dispatch.decided id = some d.work := by
  intro m later
  obtain ⟨k, rfl⟩ := Nat.exists_eq_add_of_le later
  clear later
  induction k with
  | zero => simpa only [Nat.add_zero] using And.intro authored decided
  | succ k ih =>
    have step := historyAt r (n+k)
    exact ⟨step.1 id d ih.1, step.2.2.1 id d.work ih.2⟩

#print axioms authoredDecidedPersists

private theorem presentHasBirth {α : Type} (table : Nat → Option α) (n : Nat)
    (empty : table 0 = none) (present : table n ≠ none) :
    ∃ m < n, table m = none ∧ table (m+1) ≠ none := by
  induction n with
  | zero => exact (present empty).elim
  | succ n ih =>
    by_cases already : table n = none
    · exact ⟨n, Nat.lt_succ_self n, already, present⟩
    · obtain ⟨m, before, absent, appeared⟩ := ih already
      exact ⟨m, Nat.lt_trans before (Nat.lt_succ_self n), absent, appeared⟩

/-- A durable decided action has a real intent edge. The proof finds the
first stored row; an already recorded or replayed row is not a new intent. -/
theorem decidedActionHasIntent (r : Runner Original) (input : InputTrace) (boot : Boots r)
    (n issue id : Nat) (action : ActionId)
    (decided : (world (r.state n)).dispatch.decided id ≠ none)
    (belongs : (project r input).actionOf issue id action) :
    ∃ m, (project r input).actionIntent m issue action := by
  obtain ⟨capacity, start, backoff, initial⟩ := boot.1
  have initialWorld : world (r.state 0) = {} := congrArg (fun f : TimedFleet.State => f.fleet.engine.world) initial
  change ∃ j, NativeDuties.ActionOf (timed (r.state j)) issue id action.native at belongs
  obtain ⟨j, belongs⟩ := belongs
  cases action with
  | terminal => cases belongs
  | cancel => cases belongs
  | worker request =>
    obtain ⟨d, authored, scope, label⟩ := belongs
    have empty : (world (r.state 0)).dispatch.decided id = none := by rw [initialWorld]
    obtain ⟨j', _, absent, appeared⟩ :=
      presentHasBirth (fun k => (world (r.state k)).dispatch.decided id) n empty decided
    obtain ⟨d', _, signed, _, written, _⟩ := (historyAt r j').2.2.2.1 id absent appeared
    have work : (world (r.state (j'+1))).dispatch.work d'.key.issue d'.request ≠ none := by
      rw [written]; intro impossible; cases impossible
    have same : d = d' := authoredAtBoth (fun k => (historyAt r k).1) j j' id authored signed
    subst d'
    rw [scope, label] at work
    have noWork : (world (r.state 0)).dispatch.work issue request = none := by rw [initialWorld]
    obtain ⟨m, _, absent, born⟩ := presentHasBirth
      (fun k => (world (r.state k)).dispatch.work issue request) (j'+1) noWork work
    exact ⟨m, absent, born⟩
  | ask askId =>
    obtain ⟨ask, authored, scope, _⟩ := belongs
    have empty : (world (r.state 0)).agents.personAskIntents askId = none := by rw [initialWorld]
    obtain ⟨m, _, absent, born⟩ := presentHasBirth
      (fun k => (world (r.state k)).agents.personAskIntents askId) j empty
      (by intro missing; rw [missing] at authored; cases authored)
    cases row : (world (r.state (m+1))).agents.personAskIntents askId with
    | none => exact (born row).elim
    | some actual =>
      have same : ask = actual := authoredAtBoth (fun k => (historyAt r k).2.1) j (m+1) askId authored row
      subst actual
      exact ⟨m, absent, ask, row, scope⟩

#print axioms decidedActionHasIntent

/-- A new worker action record is accepted only for an active issue at the
run epoch named by that request. -/
theorem writtenWorkerRequestStartsCurrent (r : Runner Original) (input : InputTrace)
    (n issue : Nat) (req : V3.RequestKey)
    (written : (project r input).actionIntent n issue (.worker req)) :
    (timed (r.state (n+1))).current ⟨issue, req.runEpoch⟩ := by
  change (world (r.state n)).dispatch.work issue req = none ∧
    (world (r.state (n+1))).dispatch.work issue req ≠ none at written
  obtain ⟨row, known, same, active, _⟩ := (historyAt r n).2.2.2.2.1 issue req written.1 written.2
  exact ⟨row, known, same, active⟩

#print axioms writtenWorkerRequestStartsCurrent

/-- The projected intent itself supplies the exact committed worker row.
Availability of its reserved attempt is a different question. -/
theorem workerIntentHasExactCommittedRequest (r : Runner Original) (input : InputTrace)
    (n issue : Nat) (req : V3.RequestKey)
    (intent : (project r input).actionIntent n issue (.worker req)) :
    ∃ work, (world (r.state (n+1))).dispatch.work issue req = some work := by
  change _ ∧ (world (r.state (n+1))).dispatch.work issue req ≠ none at intent
  cases stored : (world (r.state (n+1))).dispatch.work issue req with
  | none => exact (intent.2 (by first | rfl | exact stored)).elim
  | some work => exact ⟨work, by first | rfl | exact stored⟩

#print axioms workerIntentHasExactCommittedRequest

/-- The first worker record is the commit of this exact authored decision,
while its reserved attempt is still unallocated. -/
theorem workerIntentHasExactDecision (r : Runner Original) (input : InputTrace)
    (n issue : Nat) (req : V3.RequestKey)
    (intent : (project r input).actionIntent n issue (.worker req)) :
    let s := world (r.state n)
    let t := world (r.state (n+1))
    ∃ id d, s.agents.decisions id = some d ∧ t.agents.decisions id = some d ∧
      d.key = ⟨issue, req.runEpoch⟩ ∧ d.request = req ∧
      s.canClaimWorker d ∧ t.dispatch.decided id = some d.work ∧
      t.dispatch.work issue req = some d.work ∧ t.daemon.attempts d.work.worker = none := by
  change (world (r.state n)).dispatch.work issue req = none ∧
    (world (r.state (n+1))).dispatch.work issue req ≠ none at intent
  obtain ⟨_, _, _, _, id, d, signed, kept, scope, request, claim, committed, worker, vacant, _, _⟩ :=
    (historyAt r n).2.2.2.2.1 issue req intent.1 intent.2
  exact ⟨id, d, signed, kept, scope, request, claim, committed, worker, vacant⟩

/-- A fresh decision record identifies its original exclusive worker claim
and the exact obligation consumed by that commit. -/
theorem firstDecisionCommitsExactWorker (r : Runner Original) (n id : Nat) (d : AuthoredDecision)
    (authored : (world (r.state n)).agents.decisions id = some d)
    (pending : (world (r.state n)).dispatch.decided id = none)
    (recorded : (world (r.state (n+1))).dispatch.decided id = some d.work) :
    (world (r.state (n+1))).dispatch.work d.key.issue d.request = some d.work ∧
    (world (r.state n)).canClaimWorker d ∧
    ∃ debt, (world (r.state n)).dispatch.obligations id = some debt ∧ debt.key = d.key := by
  obtain ⟨actual, debt, stored, _, work, free, known, scope⟩ := (historyAt r n).2.2.2.1 id pending
    (by rw [recorded]; intro impossible; cases impossible)
  have same := Option.some.inj (stored.symm.trans authored)
  subst actual
  exact ⟨work, free, debt, known, scope⟩

#print axioms firstDecisionCommitsExactWorker

#print axioms workerIntentHasExactDecision

/-- The accepted worker intent is the first commit of its exact authored
decision and reads the very obligation that commit consumes. -/
theorem workerIntentHasFreshDecisionCapture (r : Runner Original) (input : InputTrace)
    (n issue : Nat) (req : V3.RequestKey)
    (intent : (project r input).actionIntent n issue (.worker req)) :
    let s := world (r.state n)
    let t := world (r.state (n+1))
    ∃ id d, s.agents.decisions id = some d ∧ t.agents.decisions id = some d ∧
      d.key = ⟨issue, req.runEpoch⟩ ∧ d.request = req ∧
      s.canClaimWorker d ∧ t.dispatch.decided id = some d.work ∧
      t.dispatch.work issue req = some d.work ∧ t.daemon.attempts d.work.worker = none ∧
      s.dispatch.decided id = none ∧ ∃ owed, s.dispatch.obligations id = some owed ∧ owed.key = d.key := by
  change (world (r.state n)).dispatch.work issue req = none ∧
    (world (r.state (n+1))).dispatch.work issue req ≠ none at intent
  exact ((historyAt r n).2.2.2.2.1 issue req intent.1 intent.2).choose_spec.2.2.2

#print axioms workerIntentHasFreshDecisionCapture

/-- Before authoring, the exact obligation already belonged to this
decision's run. A different action with the same report key cannot supply
the obligation or authority. -/
theorem storedDecisionHasExactAuthoredDebt (r : Runner Original) (boot : Boots r) (n id : Nat)
    (d : AuthoredDecision) (stored : (world (r.state n)).agents.decisions id = some d) :
    ∃ k < n, ∃ debt row, (world (r.state k)).agents.decisions id = none ∧
      (world (r.state (k+1))).agents.decisions id = some d ∧
      (world (r.state k)).dispatch.obligations id = some debt ∧ debt.key = d.key ∧
      (world (r.state k)).dispatch.issues d.key.issue = some row ∧ (world (r.state k)).decisionMayCommit d row := by
  obtain ⟨_, _, _, initial⟩ := boot.1
  have empty : (world (r.state 0)).agents.decisions id = none :=
    congrArg (fun f : TimedFleet.State => f.fleet.engine.world.agents.decisions id) initial
  obtain ⟨m, before, absent, born⟩ := presentHasBirth
    (fun k => (world (r.state k)).agents.decisions id) n empty (by intro missing; rw [stored] at missing; cases missing)
  cases written : (world (r.state (m+1))).agents.decisions id with
  | none => exact (born written).elim
  | some actual =>
    have same := authoredAtBoth (fun k => (historyAt r k).1) (m+1) n id written stored
    subst actual
    obtain ⟨debt, row, bound, scope, current, owner⟩ := (historyAt r m).2.2.2.2.2.1 id d absent written
    exact ⟨m, before, debt, row, absent, written, bound, scope, current, owner⟩

/-- Every publication present in the run has an actual write edge after
its own authoring edge. A restart cannot publish another ask under this ID. -/
theorem publishedAskHasExactReceipt (r : Runner Original) (input : InputTrace) (boot : Boots r)
    (origin m issue id : Nat) (intent : (project r input).actionIntent origin issue (.ask id))
    (published : (world (r.state m)).dispatch.personAsks id ≠ none) :
    ∃ k, origin < k ∧ k < m ∧ (project r input).actionReceipt k issue (.ask id) := by
  change (world (r.state origin)).agents.personAskIntents id = none ∧
    ∃ ask, (world (r.state (origin+1))).agents.personAskIntents id = some ask ∧ ask.key.issue = issue at intent
  obtain ⟨unwritten, ask, authored, scope⟩ := intent
  obtain ⟨_, _, _, initial⟩ := boot.1
  have empty : (world (r.state 0)).dispatch.personAsks id = none :=
    congrArg (fun f : TimedFleet.State => f.fleet.engine.world.dispatch.personAsks id) initial
  obtain ⟨k, before, absent, appeared⟩ := presentHasBirth
    (fun n => (world (r.state n)).dispatch.personAsks id) m empty published
  cases recorded : (world (r.state (k+1))).dispatch.personAsks id with
  | none => exact (appeared recorded).elim
  | some actual =>
    have signed := (historyAt r k).2.2.2.2.2.2 id actual absent recorded
    have after : origin < k := by
      apply Classical.byContradiction
      intro tooEarly
      have early := authoredAskPersists r k origin id (by omega) actual signed
      rw [unwritten] at early
      cases early
    have same := Option.some.inj
      ((authoredAskPersists r (origin+1) k id (by omega) ask authored).symm.trans signed)
    subst actual
    exact ⟨k, after, before, ask, absent, recorded, scope⟩

#print axioms publishedAskHasExactReceipt

#print axioms storedDecisionHasExactAuthoredDebt

end Engine.V7.Contracts.Proofs.R9ARecovery

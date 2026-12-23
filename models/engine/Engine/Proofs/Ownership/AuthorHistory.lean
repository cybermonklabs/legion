import Engine.Proofs.Ownership.QueueOrigins

namespace Engine.V7.Contracts.Ownership

open Engine.V6 TimedFleet

private inductive Family where
  | report | decision | ask | wait

private def Family.Payload : Family → Type
  | .report => AuthoredReport
  | .decision => AuthoredDecision
  | .ask => PersonAsk
  | .wait => WaitDeclaration

private def Family.read (family : Family) (w : World) (id : Nat) : Option family.Payload :=
  match family with
  | .report => w.agents.reports id
  | .decision => w.agents.decisions id
  | .ask => w.agents.personAskIntents id
  | .wait => w.agents.waitRequests id

private def Family.key (family : Family) (row : family.Payload) : EscalationKey :=
  match family, row with
  | .report, r => r.key
  | .decision, d => d.key
  | .ask, a => a.key
  | .wait, w => w.key

private def Family.authors (family : Family) (id : Nat) (e : Engine.V6.Event) : Prop :=
  match family with
  | .report => e = .reportAuthored id
  | .decision => e = .workDecided id
  | .ask => ∃ actor, e = .authorAsk id actor
  | .wait => e = .waitDeclared id

private def AuthorOrigin (s t : World) (label : Engine.V6.Event → Prop) : Prop :=
  ∀ (family : Family) id (record : family.Payload), family.read t id = some record →
    family.read s id = some record ∨
    (∃ e, family.authors id e ∧ label e) ∧
      (family ≠ .wait → family.read s id = none) ∧
      ((family = .wait → ∃ a id, s.daemon.attempts id = some a ∧ a.key = family.key record) ∧
       (family ≠ .wait → ∃ x, s.dispatch.issues (family.key record).issue = some x))

private theorem authorsUnchanged {s t : World} {label} (same : t.agents = s.agents) : AuthorOrigin s t label := by
  intro family id record wrote
  apply Or.inl
  cases family <;> simpa only [Family.read, same] using wrote

private theorem worldAuthorOrigin {s t : World} {p e} (edge : Move s p e t) : AuthorOrigin s t (· = e) := by
  cases edge <;> try exact authorsUnchanged rfl
  case authorReport =>
    expose_names
    intro family i record wrote
    cases family <;> try exact Or.inl wrote
    by_cases pos : i = id
    · subst i
      have exactRow : r = record := Option.some.inj (by simpa [Family.read, Family.Payload, put] using wrote)
      subst record
      refine Or.inr ⟨⟨_, rfl, rfl⟩, fun _ => fresh, ?_, fun _ => ⟨x, current⟩⟩
      intro impossible
      cases impossible
    · exact Or.inl (by simpa [Family.read, put, pos] using wrote)
  case decideWork =>
    expose_names
    intro family i record wrote
    cases family <;> try exact Or.inl wrote
    by_cases pos : i = id
    · subst i
      have exactRow : d = record := Option.some.inj (by simpa [Family.read, Family.Payload, put] using wrote)
      subst record
      refine Or.inr ⟨⟨_, rfl, rfl⟩, fun _ => fresh, ?_, fun _ => ⟨x, current⟩⟩
      intro impossible
      cases impossible
    · exact Or.inl (by simpa [Family.read, put, pos] using wrote)
  case authorAsk =>
    expose_names
    intro family i record wrote
    cases family <;> try exact Or.inl wrote
    by_cases pos : i = id
    · subst i
      have exactRow : ask = record := Option.some.inj (by simpa [Family.read, Family.Payload, put] using wrote)
      subst record
      refine Or.inr ⟨⟨_, ⟨attempt, rfl⟩, rfl⟩, fun _ => fresh, ?_, fun _ => ⟨x, found⟩⟩
      intro impossible
      cases impossible
    · exact Or.inl (by simpa [Family.read, put, pos] using wrote)
  case declareWait =>
    expose_names
    intro family i record wrote
    cases family <;> try exact Or.inl wrote
    by_cases pos : i = w.key.issue
    · subst i
      have exactRow : w = record := Option.some.inj (by simpa [Family.read, Family.Payload, put] using wrote)
      subst record
      obtain ⟨a, known, key, _⟩ := running
      exact Or.inr ⟨⟨_, rfl, rfl⟩, fun impossible => (impossible rfl).elim,
        fun _ => ⟨a, w.attempt, known, key⟩, fun impossible => (impossible rfl).elim⟩
    · exact Or.inl (by simpa [Family.read, put, pos] using wrote)

  case declarePersonWait =>
    intro family id record wrote
    cases family <;> exact Or.inl wrote

private theorem transportAuthorOrigin {s t : World} {p q : Engine.V6.Event → Prop}
    (h : AuthorOrigin s t p) (route : ∀ (family : Family) id e, family.authors id e → p e → q e) : AuthorOrigin s t q := by
  intro family id row known
  rcases h family id row known with same | ⟨⟨e, writer, describes⟩, rest⟩
  · exact Or.inl same
  · exact Or.inr ⟨⟨e, writer, route family id e writer describes⟩, rest⟩

private theorem fleetAuthorOrigin {s t : Fleet.State} {p a} (step : Fleet.Step s p a t) :
    AuthorOrigin s.engine.world t.engine.world (fun e => a = .engine (.engine e)) := by
  cases step <;> try exact authorsUnchanged rfl
  case engine =>
    cases ‹V7.Step _ _ _ _› <;> try exact authorsUnchanged rfl
    exact transportAuthorOrigin (worldAuthorOrigin (by assumption))
      (fun _ _ _ _ same => congrArg (fun e => Fleet.Action.engine (V7.Action.engine e)) same.symm)
  case admission =>
    cases ‹Admission.Step _ _ _ _› <;> try exact authorsUnchanged rfl
    case answer =>
      unfold Admission.State.answer
      split <;> try exact authorsUnchanged rfl
      split <;> try exact authorsUnchanged rfl
      split <;> exact authorsUnchanged rfl
    all_goals exact ‹False›.elim
  case work =>
    cases ‹WorkStep _ _ _ _› <;> try exact authorsUnchanged rfl
    case execute =>
      expose_names
      have origin := worldAuthorOrigin commit
      intro family id row known
      rcases origin family id row known with same | ⟨⟨event, author, label⟩, _⟩
      · exact Or.inl same
      · subst event
        cases duty <;> cases family <;> simp [Family.authors, DispatchDuty.effect, EngineDuty.action] at author
    all_goals expose_names; exact (show False from allowed).elim
  case terminal =>
    cases ‹TerminalStep _ _ _ _› <;> try exact authorsUnchanged rfl
    case accept => cases ‹TerminalCommit _ _ _› <;> exact authorsUnchanged rfl
    all_goals expose_names; exact (show False from allowed).elim

private theorem timedAuthorOrigin {s t : TimedFleet.State} {p event} (step : TimedFleet.Step s p event t) :
    AuthorOrigin (NativeDrain.world s) (NativeDrain.world t) (fun e => event = .base (.engine (.engine e))) := by
  have origin := fleetAuthorOrigin (TimedFleet.projectsFleet step)
  cases event
  case base => exact transportAuthorOrigin origin (fun _ _ _ _ label => congrArg TimedFleet.Event.base label)
  all_goals
    apply transportAuthorOrigin origin
    intro family id label author projected
    cases projected <;> cases family <;> simp [Family.authors] at author

private theorem trainAuthorsUnchanged {flag s t f next p e label}
    (step : NativeFinalization.StepWith flag s f p e t next) :
    AuthorOrigin (NativeDrain.world f) (NativeDrain.world next) label := by
  cases step <;> try exact authorsUnchanged rfl
  case record => unfold NativeFinalization.recordFleet; split <;> exact authorsUnchanged rfl
  case observeOpen => unfold NativeFinalization.observeOpenFleet; split <;> exact authorsUnchanged rfl

private theorem observationAuthorsUnchanged {s t : TimedFleet.State} {e label}
    (step : AdmissionControls.DispatchObservation s e t) :
    AuthorOrigin (NativeDrain.world s) (NativeDrain.world t) label := by
  cases step <;> exact authorsUnchanged rfl

private theorem clockNoAuthors {s t : TimedFleet.State} {id} {label}
    (step : TimedFleet.Step s .daemon (.base (.engine (.engine (.attemptEnded id)))) t) :
    AuthorOrigin (NativeDrain.world s) (NativeDrain.world t) label :=
  transportAuthorOrigin (timedAuthorOrigin step) (by
    intro family i author kind impossible
    cases impossible
    cases family <;> simp [Family.authors] at kind)

private theorem readyAuthorsUnchanged {s : TimedFleet.State} {id : SessionId} {ticket : StartClock} {w : World} {label}
    (ready : Move s.fleet.engine.world .daemon (.receiveRunning id) w) :
    AuthorOrigin (NativeDrain.world s) (NativeDrain.world (NativeTiming.acceptReady s id ticket w)) label := by
  cases ready
  unfold NativeTiming.acceptReady
  split <;> exact authorsUnchanged rfl

private theorem nativeAuthorOrigin {s t : RuleRunner.State} {p e}
    (move : RuleRunner.Step Original s p e t) :
    AuthorOrigin (world s) (world t) (fun author => e.capturedFleet = some (.base (.engine (.engine author)))) := by
  cases move <;> try exact authorsUnchanged rfl
  case fleet =>
    exact transportAuthorOrigin (timedAuthorOrigin (Audit.originalStep (by assumption))) (fun _ _ _ _ label => congrArg some label)
  case admission =>
    cases ‹AdmissionControls.MoveWith _ _ _ _ _›
    · exact transportAuthorOrigin (timedAuthorOrigin (by assumption)) (fun _ _ _ _ label => congrArg some label)
    · exact observationAuthorsUnchanged (by assumption)
    all_goals contradiction
  case gap =>
    cases ‹GapControls.Step _ _ _ _ _› <;> try exact authorsUnchanged rfl
    · exact transportAuthorOrigin (timedAuthorOrigin (by assumption)) (fun _ _ _ _ label => congrArg some label)
    · exact clockNoAuthors (by assumption)
  case parent =>
    rcases ParentCapacityControls.originalMoves (by assumption) with actual | ⟨_, observed⟩
    · exact transportAuthorOrigin (timedAuthorOrigin actual) (fun _ _ _ _ label => congrArg some label)
    · exact observationAuthorsUnchanged observed
  case acceptReady => exact readyAuthorsUnchanged (by assumption)
  case recoverReady => exact readyAuthorsUnchanged (by assumption)
  case workerClock => cases ‹NativeWorker.Step _ _ _ _ _ _ _ _ _› <;> exact authorsUnchanged rfl
  case workerDueSource => cases ‹WorkerDueSource.Step _ _ _ _ _ _ _› <;> exact authorsUnchanged rfl
  case drain =>
    have addressed := ‹NativeDrain.Event.cutoverIssue _ = _›
    cases ‹NativeDrain.Step _ _ _ _ _ _› <;> try solve | exact authorsUnchanged rfl | cases addressed
    case cancelWorkerReservation =>
      expose_names
      cases successor <;> exact authorsUnchanged rfl
  case dutyInput =>
    cases ‹NativeDuties.DutyIntake _ _ _ _ _ _ _ _ _ _› <;> try exact authorsUnchanged rfl
    cases ‹NativeDuties.Step _ _ _ _ _ _ _ _›
    cases ‹NativeDuties.Duty› <;> exact authorsUnchanged rfl
  case trainInput =>
    rcases (‹NativeFinalization.Intake _ _ _ _ _ _›).effectOrUnchanged with effect | ⟨_, same⟩
    · exact trainAuthorsUnchanged effect
    · rw [same]; exact authorsUnchanged rfl
  case duties =>
    cases ‹NativeDuties.Step _ _ _ _ _ _ _ _› <;> try exact authorsUnchanged rfl
    case delivery => cases ‹False›
    case finalized =>
      expose_names
      cases recorded
      unfold NativeFinalization.recordFleet
      split <;> exact authorsUnchanged rfl
  case finalization =>
    exact trainAuthorsUnchanged (by assumption)
  case creditWrongDelivery => expose_names; simp [RuleRunner.Rules.creditsWrongDelivery] at fault
  case eligibility =>
    expose_names
    rcases applied with ⟨_, rfl⟩ | ⟨_, rfl⟩
    · exact transportAuthorOrigin (timedAuthorOrigin (Audit.originalStep publish)) (fun _ _ _ _ label => congrArg some label)
    · exact authorsUnchanged rfl

private theorem authorAt (r : Runner Original) (n : Nat) :
    AuthorOrigin (world (r.state n)) (world (r.state (n+1)))
      (fun author => (r.event n).capturedFleet = some (.base (.engine (.engine author)))) := by
  cases sender : r.senderEvent n with
  | some action => rw [((r.senderMoveAt n action).mp sender).2.1]; exact authorsUnchanged rfl
  | none =>
    have edge := r.valid n
    rw [sender] at edge
    exact nativeAuthorOrigin (by simpa only [Runner.policy, ite_self] using edge.1)

private theorem exactAuthor (r : Runner Original) (boot : Boots r) (atTime id : Nat)
    (family : Family) (payload : family.Payload)
    (saved : family.read (world (r.state atTime)) id = some payload) :
    ∃ n < atTime, ∃ label, family.authors id label ∧
      (r.event n).capturedFleet = some (.base (.engine (.engine label))) ∧
      family.read (world (r.state (n+1))) id = some payload ∧
      family.read (world (r.state n)) id ≠ some payload ∧
      (family ≠ .wait → family.read (world (r.state n)) id = none) ∧
      (family = .wait → ∃ a attempt, (world (r.state n)).daemon.attempts attempt = some a ∧ a.key = family.key payload) ∧
      (family ≠ .wait → ∃ x, (world (r.state n)).dispatch.issues (family.key payload).issue = some x) := by
  classical
  induction atTime with
  | zero =>
    obtain ⟨⟨_, _, _, empty⟩, _⟩ := boot
    change family.read (NativeDrain.world (r.state 0).fleet) id = some payload at saved
    rw [empty] at saved
    cases family <;> cases saved
  | succ k earlier =>
    by_cases prior : family.read (world (r.state k)) id = some payload
    · obtain ⟨m, hm, evidence⟩ := earlier prior
      exact ⟨m, by omega, evidence⟩
    · rcases authorAt r k family id payload saved with contradiction | ⟨⟨label, author, event⟩, fresh, attempt, scope⟩
      · exact (prior contradiction).elim
      · exact ⟨k, by omega, label, author, event, saved, prior, fresh, attempt, scope⟩

theorem reportHistory (r : Runner Original) (boot : Boots r) (n id : Nat) (report : AuthoredReport)
    (stored : (world (r.state n)).agents.reports id = some report) :
    ∃ k < n, ∃ x, (r.event k).capturedFleet = some (.base (.engine (.engine (.reportAuthored id)))) ∧
      (world (r.state k)).dispatch.issues report.key.issue = some x ∧
      (world (r.state k)).agents.reports id = none ∧ (world (r.state (k+1))).agents.reports id = some report := by
  obtain ⟨k, prior, label, selected, event, wrote, _, fresh, _, scope⟩ := exactAuthor r boot n id .report report stored
  change label = .reportAuthored id at selected
  subst label
  obtain ⟨x, known⟩ := scope (by intro bad; cases bad)
  exact ⟨k, prior, x, event, known, fresh (by intro bad; cases bad), wrote⟩

theorem workDecisionHistory (r : Runner Original) (boot : Boots r) (n id : Nat) (decision : AuthoredDecision)
    (stored : (world (r.state n)).agents.decisions id = some decision) :
    ∃ k < n, ∃ x, (r.event k).capturedFleet = some (.base (.engine (.engine (.workDecided id)))) ∧
      (world (r.state k)).dispatch.issues decision.key.issue = some x ∧
      (world (r.state k)).agents.decisions id = none ∧ (world (r.state (k+1))).agents.decisions id = some decision := by
  obtain ⟨k, prior, label, selected, event, wrote, _, fresh, _, scope⟩ := exactAuthor r boot n id .decision decision stored
  change label = .workDecided id at selected
  subst label
  obtain ⟨x, known⟩ := scope (by intro bad; cases bad)
  exact ⟨k, prior, x, event, known, fresh (by intro bad; cases bad), wrote⟩

theorem askHistory (r : Runner Original) (boot : Boots r) (n id : Nat) (ask : PersonAsk)
    (stored : (world (r.state n)).agents.personAskIntents id = some ask) :
    ∃ k < n, ∃ actor x, (r.event k).capturedFleet = some (.base (.engine (.engine (.authorAsk id actor)))) ∧
      (world (r.state k)).dispatch.issues ask.key.issue = some x ∧
      (world (r.state k)).agents.personAskIntents id = none ∧ (world (r.state (k+1))).agents.personAskIntents id = some ask := by
  obtain ⟨k, prior, label, selected, event, wrote, _, fresh, _, scope⟩ := exactAuthor r boot n id .ask ask stored
  change ∃ actor, label = .authorAsk id actor at selected
  obtain ⟨actor, rfl⟩ := selected
  obtain ⟨x, known⟩ := scope (by intro bad; cases bad)
  exact ⟨k, prior, actor, x, event, known, fresh (by intro bad; cases bad), wrote⟩

theorem waitHistory (r : Runner Original) (boot : Boots r) (n issue : Nat) (wait : WaitDeclaration)
    (stored : (world (r.state n)).agents.waitRequests issue = some wait) :
    ∃ k < n, (r.event k).capturedFleet = some (.base (.engine (.engine (.waitDeclared issue)))) ∧
      (world (r.state k)).agents.waitRequests issue ≠ (world (r.state (k+1))).agents.waitRequests issue ∧
      (world (r.state (k+1))).agents.waitRequests issue = some wait ∧
      ∃ a attempt, (world (r.state k)).daemon.attempts attempt = some a ∧ a.key = wait.key := by
  obtain ⟨k, prior, label, selected, event, wrote, changed, _, existsAttempt, _⟩ := exactAuthor r boot n issue .wait wait stored
  change label = .waitDeclared issue at selected
  subst label
  exact ⟨k, prior, event, fun same => changed (same.trans wrote), wrote, existsAttempt rfl⟩

#print axioms reportHistory
#print axioms workDecisionHistory
#print axioms askHistory
#print axioms waitHistory

end Engine.V7.Contracts.Ownership

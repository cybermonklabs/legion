import Engine.Proofs.R9A.AuthoredStart

namespace Engine.V7.Contracts.Proofs.R9A

open Engine.V6 TimedFleet

private theorem workerEventRoute {e : RuleRunner.Event} {key : EscalationKey} {id : SessionId}
    (seen : timedEvent e = some (.worker key id)) : e = .fleet (.worker key id) ∨ e = .gap (.fleet (.worker key id)) := by
  cases e <;> try contradiction
  case fleet e => exact Or.inl (congrArg RuleRunner.Event.fleet (Option.some.inj seen))
  case gap e =>
    cases e <;> try contradiction
    exact Or.inr (congrArg (fun t => RuleRunner.Event.gap (.fleet t)) (Option.some.inj seen))
  case acceptReady => cases seen
  case recoverReady => cases seen
  case dutyInput duty attempt => cases duty <;> cases seen
  case duties e =>
    cases e with
    | delivery duty attempt => cases duty <;> cases seen
    | _ => cases seen
  case eligibility => simp [timedEvent, RuleRunner.Event.capturedFleet, RuleRunner.EligibilityVerdict.event] at seen

private theorem capturedLaunch {s t : RuleRunner.State} {p e label limits}
    (cfg : s.native.limits = some limits) (step : RuleRunner.Step Original s p e t)
    (route : e = .fleet label ∨ e = .gap (.fleet label)) :
    t.native.drain = s.native.drain.afterFleet s.fleet label t.fleet := by
  rcases route with rfl | rfl
  · cases step <;> first
    | simp only [RuleRunner.NativeState.captureFleet, cfg, Option.isSome_some, ite_true]
    | cases (‹RuleRunner.ChildFailureDrop Original _ _ _ _›).fault
  · cases step
    case gap => simp only [RuleRunner.NativeState.captureGap, RuleRunner.NativeState.captureFleet, cfg, Option.isSome_some, ite_true]
    case gapDropChildFailureDuty => cases (‹RuleRunner.ChildFailureDrop Original _ _ _ _›).fault

private theorem queuedStartStamp {s t : RuleRunner.State} {p e limits} {id : SessionId} {ticket : StartClock} {row : Issue}
    (cfg : s.native.limits = some limits) (move : RuleRunner.Step Original s p e t)
    (label : timedEvent e = some (.start ticket.key id) ∨ timedEvent e = some (.worker ticket.key id))
    (fresh : s.fleet.starts id = none) (stored : t.fleet.starts id = some ticket)
    (found : (world s).dispatch.issues ticket.key.issue = some row) (stepless : row.stepless = true) :
    (t.native.drain.rows ticket.key.issue).effects (.start, id) = some ⟨id, .start, .a2, row.modeEpoch⟩ := by
  have queued {a : TimedFleet.Event}
      (isStart : a = .start ticket.key id ∨ a = .worker ticket.key id) :
      NativeDrain.captureQueue s.native.drain s.fleet t.fleet a ticket.key.issue (.start, id) = some ⟨id, .start, .a2, row.modeEpoch⟩ := by
    rcases isStart with rfl | rfl <;>
      change (if decide (id = id ∧ ticket.key.issue = ticket.key.issue ∧ s.fleet.starts id = none) &&
        (t.fleet.starts id).any (fun other => decide (other.key = ticket.key)) then
        ((NativeDrain.world s.fleet).dispatch.issues ticket.key.issue).map (fun x =>
          (⟨id, .start, NativeDrain.issueMode x, x.modeEpoch⟩ : OpaqueModeDrain.Effect)) else none) = _ <;>
      simp [fresh, stored, show (NativeDrain.world s.fleet).dispatch.issues ticket.key.issue = some row from found,
        NativeDrain.issueMode, stepless]
  rcases label with architect | worker
  · have frame := capturedLaunch cfg move (architectStartRoute architect)
    rw [frame]
    change (NativeDrain.captureQueue s.native.drain s.fleet t.fleet (.start ticket.key id) ticket.key.issue (.start, id)).orElse _ = _
    rw [queued (Or.inl rfl)]
    rfl
  · have frame := capturedLaunch cfg move (workerEventRoute worker)
    rw [frame]
    change (NativeDrain.captureQueue s.native.drain s.fleet t.fleet (.worker ticket.key id) ticket.key.issue (.start, id)).orElse _ = _
    rw [queued (Or.inr rfl)]
    rfl

private theorem projectedAttemptMode (r : Runner Original) (input : InputTrace) (n id : Nat) (ticket : StartClock) (row : Issue)
    (written : StartWritten r n id ticket) (found : (world (r.state n)).dispatch.issues ticket.key.issue = some row) :
    (project r input).attemptMode id = row.modeEpoch := by
  classical
  let selects : Nat → Prop := fun epoch => ∃ j t x, StartWritten r j id t ∧
    (world (r.state j)).dispatch.issues t.key.issue = some x ∧ x.modeEpoch = epoch
  have nonempty : ∃ epoch, selects epoch := ⟨row.modeEpoch, n, ticket, row, written, found, rfl⟩
  change ((if h : ∃ epoch, selects epoch then some (Classical.choose h) else none).getD 0) = _
  rw [dite_eq_left nonempty]
  obtain ⟨j, t, other, writes, read, chosen⟩ := Classical.choose_spec nonempty
  obtain ⟨sameTime, sameTicket⟩ := startWrittenUnique r j n id t ticket writes written
  subst j
  subst t
  have sameRow := Option.some.inj (read.symm.trans found)
  subst other
  exact chosen.symm

/-- The fresh intent writes the exact start address under the owner that
actually authored the ticket. The projected mode names this same epoch. -/
theorem nativeStartStampWasWritten (r : Runner Original) (input : InputTrace) {limits : Limits}
    (cfg : (r.state 0).native.limits = some limits) (n id : Nat) (ticket : StartClock) (written : StartWritten r n id ticket) :
    ∃ row, (world (r.state n)).dispatch.issues ticket.key.issue = some row ∧ row.stepless = true ∧
      (project r input).attemptMode id = row.modeEpoch ∧
      ((r.state (n + 1)).native.drain.rows ticket.key.issue).effects (.start, id) = some ⟨id, .start, .a2, row.modeEpoch⟩ := by
  have launch := writtenStartWasSubmitted r (project r input) limits cfg n id ticket written
  have owner := launch.2.elim (fun h => h.2.1.2.2) (fun h => h.2.2.1)
  obtain ⟨row, found, _, stepless, _⟩ := owner
  have label := startWrittenHasLabel r n id ticket written
  have step := r.nativeStepAt n (r.event n) rfl (by
    intro a no
    have actual : timedEvent (r.event n) = some (.start ticket.key id) ∨ timedEvent (r.event n) = some (.worker ticket.key id) := label
    rw [no] at actual
    rcases actual with impossible | impossible <;> cases impossible)
  have plain : r.policy n = Original := by simp [Runner.policy]
  rw [plain] at step
  exact ⟨row, found, stepless, projectedAttemptMode r input n id ticket row written found,
    queuedStartStamp ((r.configurationIsImmutable n).trans cfg) step label written.1 written.2.1 found stepless⟩

theorem authoringPreservesIssueModeEpoch (r : Runner Original) {limits : Limits}
    (cfg : (r.state 0).native.limits = some limits) (n id : Nat) (ticket : StartClock)
    (written : StartWritten r n id ticket) (i : IssueId) (row : Issue)
    (found : (world (r.state n)).dispatch.issues i = some row) :
    ∃ next, (world (r.state (n+1))).dispatch.issues i = some next ∧ next.modeEpoch = row.modeEpoch := by
  have label := startWrittenHasLabel r n id ticket written
  have step := r.nativeStepAt n (r.event n) rfl (by
    intro act no
    have actual : timedEvent (r.event n) = some (.start ticket.key id) ∨
        timedEvent (r.event n) = some (.worker ticket.key id) := label
    rw [no] at actual
    rcases actual with impossible | impossible <;> cases impossible)
  have captured : ∃ actual, (r.event n).capturedFleet = some actual := by
    rcases label with architect | worker
    · rcases architectStartRoute architect with plain | gap
      · exact ⟨_, by rw [plain]; rfl⟩
      · exact ⟨_, by rw [gap]; rfl⟩
    · rcases workerEventRoute worker with plain | gap
      · exact ⟨_, by rw [plain]; rfl⟩
      · exact ⟨_, by rw [gap]; rfl⟩
  obtain ⟨event, receipt⟩ := captured
  have configured : (r.state n).native.limits.isSome = true := by rw [(r.configurationIsImmutable n).trans cfg]; rfl
  have permitted := (step.captureEdge configured receipt).1
  obtain ⟨next, stored, epoch, _⟩ := permitted.1 i row found
  exact ⟨next, stored, epoch⟩

#print axioms authoringPreservesIssueModeEpoch

#print axioms nativeStartStampWasWritten

end Engine.V7.Contracts.Proofs.R9A

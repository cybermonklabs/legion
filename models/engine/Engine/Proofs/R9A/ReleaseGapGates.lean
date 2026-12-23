import Engine.Contracts

namespace Engine.V7.Contracts.Proofs.R9A

open Engine.V6 TimedFleet

private theorem trackedDaemonCore {s after : RuleRunner.State} {e : TimedFleet.Event} {c : GapControls.Cursor}
    (attached : s.gap = some c) (move : RuleRunner.Step Original s .daemon (.gap (.fleet e)) after) :
    c.connected = true ∧ TimedFleet.Step s.fleet .daemon e after.fleet ∧
      Original.permitsNativeGap s (.fleet e) after.fleet ∧ Original.permitsDrainGap s (.fleet e) after.fleet := by
  cases move
  case gapDropChildFailureDuty =>
    cases (‹RuleRunner.ChildFailureDrop Original _ _ _ _›).fault
  have same : c = ‹GapControls.Cursor› := Option.some.inj (attached.symm.trans (by assumption))
  subst c
  cases ‹GapControls.Step _ _ _ _ _› with
  | native =>
    have online : Part.daemon ≠ .daemon ∨ (‹GapControls.Cursor›.withFleet s.fleet).connected = true := by assumption
    exact ⟨online.resolve_left (fun impossible => impossible rfl), by assumption, by assumption, by assumption⟩

private theorem workerWrites {s t : TimedFleet.State} {key id}
    (move : TimedFleet.Step s .daemon (.worker key id) t) :
    s.starts id = none ∧ t.starts id = some ⟨key, .worker, s.now + s.startLimit⟩ := by
  cases move
  exact ⟨by assumption, by simp [put]⟩

private theorem worldSend {s t : World} {id : SessionId} {ticket : StartClock}
    (move : Move s .daemon (.sendStart id) t)
    (attempt : s.daemon.attempts id = some ⟨ticket.key, ticket.role, .pending⟩) :
    t.daemon.runtimeOutbox id = some ticket.key := by
  cases move
  expose_names
  have exactRow := Option.some.inj (intent.symm.trans attempt)
  subst_vars
  simp [put]

private theorem sendWrites {s t : TimedFleet.State} {id : SessionId} {ticket : StartClock}
    (known : s.starts id = some ticket) (move : TimedFleet.Step s .daemon (.send id) t) :
    (NativeDrain.world s).daemon.attempts id = some ⟨ticket.key, ticket.role, .pending⟩ ∧
      t.sent id = some () ∧ (NativeDrain.world t).daemon.runtimeOutbox id = some ticket.key := by
  cases move
  rename_i actual next pending send
  have same : actual = ticket := Option.some.inj (pending.1.symm.trans known)
  subst actual
  refine ⟨pending.2.2, by simp [put], ?_⟩
  cases send
  cases ‹Engine.V7.Step _ _ (.engine (.sendStart id)) _›
  exact worldSend (by assumption) pending.2.2

private theorem intentNeedsLive {s t : RuleRunner.State} {e : TimedFleet.Event}
    {key : EscalationKey} {id : SessionId} {limits : Limits} {row : Issue} {ticket : StartClock}
    (event : e = .start key id ∨ e = .worker key id)
    (configured : s.native.limits = some limits) (found : (NativeDrain.world s.fleet).dispatch.issues key.issue = some row)
    (missing : s.fleet.starts id = none) (wrote : t.fleet.starts id = some ticket) (keyed : ticket.key = key)
    (drain : Original.permitsDrainGap s (.fleet e) t.fleet) :
    (s.native.drain.ledger s.fleet key.issue).process ≠ .crashed := by
  have queued : NativeDrain.captureQueue s.native.drain s.fleet t.fleet e key.issue (.start, id) =
      some ⟨id, .start, NativeDrain.issueMode row, row.modeEpoch⟩ := by
    rcases event with rfl | rfl <;>
      change (if decide (id = id ∧ key.issue = key.issue ∧ s.fleet.starts id = none) &&
          (t.fleet.starts id).any (fun start => decide (start.key = key)) then
        ((NativeDrain.world s.fleet).dispatch.issues key.issue).map
          (fun x => (⟨id, .start, NativeDrain.issueMode x, x.modeEpoch⟩ : OpaqueModeDrain.Effect)) else none) = _
    all_goals simp [missing, wrote, found, keyed]
  have captures : s.native.drain.permitsFleet s.fleet e t.fleet .original := by
    simpa only [RuleRunner.Rules.permitsDrainGap, RuleRunner.Rules.permitsDrainFleet, configured] using drain
  obtain ⟨_, _, _, _, active⟩ := captures.2.1 _ _ _ queued
  exact active.1

private theorem architectWrites {s t : TimedFleet.State} {key id}
    (move : TimedFleet.Step s .daemon (.start key id) t) :
    s.starts id = none ∧ t.starts id = some ⟨key, .architect, s.now + s.startLimit⟩ := by
  cases move
  exact ⟨by assumption, by simp [put]⟩

/-- The ordinary architect allocation touches this issue's actual drain
and the current Envoy view. Neither service implies the other. -/
theorem trackedArchitectUsesJointWindow {s t : RuleRunner.State} {cursor : GapControls.Cursor}
    {key : EscalationKey} {id : SessionId} {limits : Limits}
    (tracked : s.gap = some cursor) (configured : s.native.limits = some limits)
    (move : RuleRunner.Step Original s .daemon (.gap (.fleet (.start key id))) t) :
    cursor.connected = true ∧ (s.native.drain.ledger s.fleet key.issue).process ≠ .crashed ∧
      ∃ row, (NativeDrain.world s.fleet).dispatch.issues key.issue = some row := by
  obtain ⟨online, launch, native, drain⟩ := trackedDaemonCore tracked move
  have allowed : Original.allowsNormal s.native ∧ Original.permitsCompetingStart s ∧
      Original.permitsEpoch s.fleet key ∧
      (RuleRunner.nativeDeciderOwns s.native.drain s.fleet key ∨ Original.authorsForeignStart = true) ∧
      (world s).workerIdUnclaimed id := by
    simpa only [RuleRunner.Rules.permitsNativeGap, RuleRunner.Rules.permitsNativeFleet, configured] using native
  obtain owned | fault := allowed.2.2.2.1
  · obtain ⟨row, found, _⟩ := owned
    obtain ⟨missing, wrote⟩ := architectWrites launch
    exact ⟨online, intentNeedsLive (Or.inl rfl) configured found missing wrote rfl drain, row, found⟩
  · cases fault

/-- A real tracked worker authoring edge needs both a connected current view
and a live drain for the exact worker issue. Neither alone is sufficient. -/
theorem trackedWorkerUsesJointWindow {s t : RuleRunner.State} {cursor : GapControls.Cursor}
    {key : EscalationKey} {id : SessionId} {limits : Limits}
    (tracked : s.gap = some cursor) (configured : s.native.limits = some limits)
    (move : RuleRunner.Step Original s .daemon (.gap (.fleet (.worker key id))) t) :
    cursor.connected = true ∧ (s.native.drain.ledger s.fleet key.issue).process ≠ .crashed := by
  obtain ⟨online, worker, native, drain⟩ := trackedDaemonCore tracked move
  have allowed : Original.allowsNormal s.native ∧ Original.permitsCompetingStart s ∧
      Original.permitsEpoch s.fleet key ∧
      (RuleRunner.nativeDeciderOwns s.native.drain s.fleet key ∨ Original.authorsForeignStart = true) ∧
      (RuleRunner.currentWorkerAuthorization s.native.drain s.fleet key id ∨ Original.fleet = .startsUnrequestedWorker) := by
    simpa only [RuleRunner.Rules.permitsNativeGap, RuleRunner.Rules.permitsNativeFleet, configured] using native
  obtain owned | fault := allowed.2.2.2.1
  · obtain ⟨row, found, _⟩ := owned
    obtain ⟨missing, wrote⟩ := workerWrites worker
    exact ⟨online, intentNeedsLive (Or.inr rfl) configured found missing wrote rfl drain⟩
  · cases fault

private theorem crashedRequiresControl (s : RuleRunner.State) (issue : IssueId)
    (crashed : (s.native.drain.ledger s.fleet issue).process = .crashed) : s.native.drain.control issue ≠ none := by
  intro missing
  unfold NativeDrain.State.ledger at crashed
  rw [missing] at crashed
  have running : ((((NativeDrain.world s.fleet).dispatch.issues issue).map (fun x =>
      ({ phase := .active (NativeDrain.issueMode x), epoch := x.modeEpoch } : NativeDrain.Control))).getD {}).process
      = .running := by
    cases (NativeDrain.world s.fleet).dispatch.issues issue <;> rfl
  exact (by decide : OpaqueModeDrain.Process.running ≠ .crashed) (running.symm.trans crashed)

/-- A real tracked send of an already-written ticket needs the same two
services. In the untracked-effect arm, a crashed ledger itself supplies the
control row and rules that arm out. -/
theorem trackedSendUsesJointWindow {s t : RuleRunner.State} {cursor : GapControls.Cursor}
    {ticket : StartClock} {id : SessionId} {limits : Limits}
    (tracked : s.gap = some cursor) (configured : s.native.limits = some limits)
    (known : s.fleet.starts id = some ticket)
    (move : RuleRunner.Step Original s .daemon (.gap (.fleet (.send id))) t) :
    cursor.connected = true ∧ (s.native.drain.ledger s.fleet ticket.key.issue).process ≠ .crashed := by
  obtain ⟨online, send, _, drain⟩ := trackedDaemonCore tracked move
  obtain ⟨attempt, sent, outbox⟩ := sendWrites known send
  have capture : NativeDrain.captureCommit s.fleet t.fleet (.send id) ticket.key.issue (.start, id) = true := by
    simp [NativeDrain.captureCommit, attempt, sent, outbox]
  have permits : s.native.drain.permitsFleet s.fleet (.send id) t.fleet .original := by
    simpa only [RuleRunner.Rules.permitsDrainGap, RuleRunner.Rules.permitsDrainFleet, configured] using drain
  refine ⟨online, ?_⟩
  intro crashed
  obtain ⟨stamped, untracked⟩ := permits.2.2 _ _ capture
  cases found : (s.native.drain.rows ticket.key.issue).effects (.start, id) with
  | none => exact (crashedRequiresControl s _ crashed) (untracked found)
  | some effect =>
    obtain ⟨_, _, live | fault, _⟩ := stamped effect found
    · exact live.1 crashed
    · cases fault.1

/-- A recorded disposition of the original start stamp disables that
ticket's tracked send, even when the cursor and process are online. -/
theorem trackedSendRejectsDisposedStamp {s t : RuleRunner.State} {cursor : GapControls.Cursor}
    {ticket : StartClock} {id : SessionId} {limits : Limits}
    (tracked : s.gap = some cursor) (configured : s.native.limits = some limits)
    (known : s.fleet.starts id = some ticket)
    (stamp : (s.native.drain.rows ticket.key.issue).effects (.start, id) = some effect)
    (disposed : (s.native.drain.rows ticket.key.issue).dispositions (.start, id) = some disposition) :
    ¬ RuleRunner.Step Original s .daemon (.gap (.fleet (.send id))) t := by
  intro move
  obtain ⟨_, send, _, drain⟩ := trackedDaemonCore tracked move
  obtain ⟨attempt, sent, outbox⟩ := sendWrites known send
  have capture : NativeDrain.captureCommit s.fleet t.fleet (.send id) ticket.key.issue (.start, id) = true := by
    simp [NativeDrain.captureCommit, attempt, sent, outbox]
  have permits : s.native.drain.permitsFleet s.fleet (.send id) t.fleet .original := by
    simpa only [RuleRunner.Rules.permitsDrainGap, RuleRunner.Rules.permitsDrainFleet, configured] using drain
  have ⟨_, _, _, _, absent, _⟩ := (permits.2.2 _ _ capture).1 _ stamp
  cases absent.symm.trans disposed

#print axioms trackedSendRejectsDisposedStamp
#print axioms trackedWorkerUsesJointWindow
#print axioms trackedArchitectUsesJointWindow
#print axioms trackedSendUsesJointWindow

end Engine.V7.Contracts.Proofs.R9A

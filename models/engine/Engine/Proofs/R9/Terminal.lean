import Engine.Proofs.R9.AttachedBoot

namespace Engine.V7.Contracts.Proofs.R9

open Engine.V6 TimedFleet

private abbrev terminalEvent (id : Nat) : TimedFleet.Event := .base (.terminal (.answer id))

theorem terminalEffectOfCommit {req : TerminalRequest} {s t : World}
    (commit : TerminalCommit req s t) : TerminalEffect req t := by
  cases commit <;> simp [TerminalEffect, World.stopFamily, Issue.withStop, put] <;> rfl

private theorem terminalNative {s t : TimedFleet.State} {p : Part} {act : TerminalAction}
    (move : TimedFleet.Step s p (.base (.terminal act)) t) :
    ∃ next, TerminalStep s.fleet.terminal p act next ∧
      t = s.afterBase (.terminal act) (s.fleet.applyTerminal next) := by
  cases move
  cases ‹Fleet.Step _ _ _ _›
  exact ⟨_, by assumption, rfl⟩

private theorem observedTerminal {s t : TimedFleet.State} {act : TerminalAction}
    (move : AdmissionControls.DispatchObservation s (.base (.terminal act)) t) : False := by
  cases move

theorem terminalLabel {event : RuleRunner.Event} {act : TerminalAction}
    (label : timedEvent event = some (.base (.terminal act))) :
    event = .fleet (.base (.terminal act)) ∨ event = .gap (.fleet (.base (.terminal act))) := by
  cases event <;> try contradiction
  case fleet e => exact Or.inl (congrArg RuleRunner.Event.fleet (Option.some.inj label))
  case gap e =>
    cases e <;> try contradiction
    exact Or.inr (congrArg (fun a => RuleRunner.Event.gap (.fleet a)) (Option.some.inj label))
  case dutyInput duty attempt => cases duty <;> cases label
  case acceptReady => cases label
  case recoverReady => cases label
  case eligibility => cases label
  case duties e =>
    cases e with
    | delivery duty attempt => cases duty <;> cases label
    | _ => cases label

theorem dispatchTerminalStep {s t : RuleRunner.State} {p : Part}
    {e : RuleRunner.Event} {act : TerminalAction} (move : RuleRunner.Step Original s p e t)
    (label : timedEvent e = some (.base (.terminal act))) :
    ∃ next, TerminalStep s.fleet.fleet.terminal p act next ∧
      t.fleet = s.fleet.afterBase (.terminal act) (s.fleet.fleet.applyTerminal next) := by
  rcases terminalLabel label with rfl | rfl
  · cases move with
    | fleet actual _ _ _ _ _ _ => exact terminalNative (Audit.originalStep actual)
    | admission actual _ _ _ _ _ _ =>
      cases actual with
      | native step => exact terminalNative step
      | observed step => exact (observedTerminal step).elim
    | parent actual _ _ _ _ _ =>
      rcases ParentCapacityControls.originalMoves actual with step | ⟨_, step⟩
      · exact terminalNative step
      · exact (observedTerminal step).elim
  · cases move
    cases ‹GapControls.Step _ _ _ _ _›
    exact terminalNative ‹TimedFleet.Step _ _ _ _›

private theorem submitCarriesOrigin {s t : TerminalState} {p : Part} {id : Nat}
    (submit : TerminalStep s p (.submit id) t) :
    ∃ req, s.outbox id = none ∧ req.submittable s.engine.world ∧ t.outbox id = some req := by
  cases submit
  exact ⟨_, by assumption, by assumption, by simp [put]⟩

theorem terminalSubmissionOrigin (r : Runner Original) (n id : Nat)
    (selected : Seen r n (.base (.terminal (.submit id)))) :
    ∃ req, (fleet (r.state n)).finalRequests id = none ∧ req.submittable (world (r.state n)) ∧
      (fleet (r.state (n + 1))).finalRequests id = some req := by
  change timedEvent (r.event n) = some (.base (.terminal (.submit id))) at selected
  have actual := r.nativeStepAt n (r.event n) rfl (by
    intro a wrong
    rw [wrong] at selected
    cases selected)
  have policy : r.policy n = Original := by simp [Runner.policy]
  rw [policy] at actual
  obtain ⟨next, move, frame⟩ := dispatchTerminalStep actual selected
  obtain ⟨req, absent, authorized, stored⟩ := submitCarriesOrigin move
  refine ⟨req, absent, authorized, ?_⟩
  change ((r.state (n + 1)).fleet.fleet).finalRequests id = _
  rw [frame, TimedFleet.afterBaseFleet]
  exact stored

#print axioms terminalSubmissionOrigin

/-- A forged request for a not-yet-existing issue never enters the outbox.
Later creation or process recovery cannot turn it into a pending request. -/
theorem terminalCannotBeSubmittedBeforeIssueExists (r : Runner Original) (n id : Nat)
    (req : TerminalRequest) (absent : (world (r.state n)).dispatch.issues req.key.issue = none)
    (proposed : (fleet (r.state (n + 1))).finalRequests id = some req) :
    ¬ Seen r n (.base (.terminal (.submit id))) := by
  intro chosen
  obtain ⟨recorded, _, authority, exactPayload⟩ := terminalSubmissionOrigin r n id chosen
  have same := Option.some.inj (exactPayload.symm.trans proposed)
  subst recorded
  cases req <;> obtain ⟨row, found, _⟩ := authority <;>
    simp only [TerminalRequest.key] at absent <;> rw [absent] at found <;> cases found

#print axioms terminalCannotBeSubmittedBeforeIssueExists

private theorem terminalNativeEdgeKeepsMode {rules : Rules} {s t : RuleRunner.State} {p : Part}
    {e : RuleRunner.Event} {act : TerminalAction} (step : RuleRunner.Step rules s p e t)
    (label : timedEvent e = some (.base (.terminal act))) : t.keepsMode t.fleet := by
  rcases terminalLabel label with rfl | rfl <;> cases step <;> assumption

theorem terminalEdgeKeepsMode {rules : Rules} (r : Runner rules) (n : Nat) (act : TerminalAction)
    (selected : Seen r n (.base (.terminal act))) :
    (r.state (n + 1)).keepsMode (r.state (n + 1)).fleet := by
  change timedEvent (r.event n) = some (.base (.terminal act)) at selected
  have step := r.nativeStepAt n (r.event n) rfl (by
    intro a wrong
    rw [wrong] at selected
    cases selected)
  exact terminalNativeEdgeKeepsMode step selected

theorem modeFramePersists {rules : Rules} (r : Runner rules) (n : Nat)
    (kept : (r.state n).keepsMode (r.state n).fleet) :
    ∀ m ≥ n, (r.state m).keepsMode (r.state m).fleet := by
  have step (k : Nat) : (r.state (n + k)).keepsMode (r.state (n + k)).fleet := by
    induction k with
    | zero => exact kept
    | succ k prior =>
      have valid := r.valid (n + k)
      cases switch : r.senderEvent (n + k) with
      | none =>
        rw [switch] at valid
        exact valid.1.preservesModeAttachment.2 prior
      | some action =>
        have same := ((r.senderMoveAt (n + k) action).mp switch).2.1
        change (r.state (n + k + 1)).keepsMode (r.state (n + k + 1)).fleet
        rw [same]
        exact prior
  intro m after
  obtain ⟨k, rfl⟩ := Nat.exists_eq_add_of_le after
  exact step k

#print axioms terminalEdgeKeepsMode
#print axioms modeFramePersists

/-- A selected terminal handler commits the exact ready payload or records its refusal. -/
theorem terminalAnswer (r : Runner Original) (n id : Nat) (req : TerminalRequest)
    (selected : Seen r n (terminalEvent id)) (found : (fleet (r.state n)).finalRequests id = some req) :
    (req.ready (world (r.state n)) → (fleet (r.state (n + 1))).finalReplies id = some .committed ∧
      TerminalEffect req (world (r.state (n + 1)))) ∧
    (¬ req.ready (world (r.state n)) → (fleet (r.state (n + 1))).finalReplies id = some .refused ∧
      (fleet (r.state (n + 1))).refusalActs id = some req.key.issue ∧
      ((timed (r.state (n + 1))).current req.key →
        ∃ duty, (timed (r.state (n + 1))).refusalDuties (.terminal id) = some duty ∧ duty.key = req.key)) := by
  have actual := r.nativeStepAt n (r.event n) rfl (by
    intro a impossible
    simp [Seen, impossible, timedEvent, RuleRunner.Event.capturedFleet] at selected)
  have policy : r.policy n = Original := by simp [Runner.policy]
  rw [policy] at actual
  obtain ⟨next, move, frame⟩ := dispatchTerminalStep actual selected
  change (req.ready (world (r.state n)) → _) ∧ (¬ req.ready (world (r.state n)) → _)
  have ff := congrArg TimedFleet.State.fleet frame
  rw [TimedFleet.afterBaseFleet] at ff
  generalize r.owner n = part at move
  cases move with
  | accept _ _ _ commitSent _ commit =>
    have same := Option.some.inj (found.symm.trans commitSent)
    subst req
    refine ⟨fun _ => ⟨?_, ?_⟩, fun refused => (refused commit.wasReady).elim⟩
    · change ((r.state (n + 1)).fleet.fleet).finalReplies id = _
      simp [ff, Fleet.State.applyTerminal, put]
    · change TerminalEffect _ ((r.state (n + 1)).fleet.fleet.engine.world)
      rw [ff]
      exact terminalEffectOfCommit commit
  | refuse _ payload refusalSent _ notReady =>
    have same := Option.some.inj (found.symm.trans refusalSent)
    subst req
    refine ⟨fun ready => (notReady ready).elim, fun _ => ⟨?_, ?_, ?_⟩⟩
    · change ((r.state (n + 1)).fleet.fleet).finalReplies id = _
      simp [ff, Fleet.State.applyTerminal, put]
    · change ((r.state (n + 1)).fleet.fleet).refusalActs id = _
      simp [ff, Fleet.State.applyTerminal, put]
    · rintro ⟨row, recorded, key, _⟩
      change ((r.state (n + 1)).fleet.fleet).engine.world.dispatch.issues _ = _ at recorded
      rw [ff] at recorded
      change (r.state n).fleet.fleet.terminal.engine.world.dispatch.issues _ = _ at recorded
      refine ⟨⟨row.key payload.key.issue, (r.state n).fleet.now + (r.state n).fleet.startLimit⟩, ?_, key.symm⟩
      simp [frame, TimedFleet.State.afterBase, Fleet.State.applyTerminal, put, recorded]

private theorem bootFacts {rules : Rules} {s t : RuleRunner.State} {p i}
    (boot : RuleRunner.Step rules s p (.drain (.boot i)) t) :
    t.fleet = s.fleet ∧ t.native.drain.rows = s.native.drain.rows ∧
      (t.native.drain.ledger t.fleet i).process = .recovered := by
  cases boot
  cases ‹NativeDrain.Step _ _ _ _ _ _›
  exact ⟨rfl, rfl, by simp [NativeDrain.State.ledger, NativeDrain.State.setControl, put]⟩

/-- If recovery remains enabled recurrently, Dispatch's keyed service gives the
actual boot, preserving the terminal request and every other fleet record. -/
theorem fairDrainBoot (r : Runner Original) (dispatch : DispatchService r) (n : Nat) (i : IssueId)
    (unattached : (r.state 0).modeIssue ≠ some i)
    (recurs : ∀ k ≥ n, ∃ m ≥ k,
      ((r.state m).native.drain.ledger (timed (r.state m)) i).process = .crashed ∧
      (r.state m).keepsMode (r.state m).fleet ∧ (r.state m).native.pendingInput = none) :
    ∃ m ≥ n, r.event m = .drain (.boot i) ∧ (r.state (m + 1)).fleet = (r.state m).fleet ∧
      (r.state (m + 1)).native.drain.rows = (r.state m).native.drain.rows ∧
      ((r.state (m + 1)).native.drain.ledger (timed (r.state (m + 1))) i).process = .recovered := by
  have schedule := dispatch.2.2.2.2.2.2.1 i
  obtain ⟨m, later, _, taken⟩ := schedule n (fun k since => by
    obtain ⟨m, after, crashed, mode, unbuffered⟩ := recurs k since
    have normal : (r.policy m).allowsNormal (r.state m).native := by
      simp [RuleRunner.Rules.allowsNormal, unbuffered]
    have owns : (r.state m).modeIssue ≠ some i := by rw [modeAttachmentFixed r m]; exact unattached
    have pinned : r.policy m = Original := by simp [Runner.policy]
    have urgency : RuleRunner.NativeUrgency.permits (r.policy m) (r.state m) (.drain (.boot i)) := by
      rw [pinned] at normal ⊢
      exact Or.inr (Or.inl normal)
    exact ⟨m, after, _, _, rfl,
      .drain (r.state m) rfl (.boot _ _ i crashed) mode (Or.inr (Or.inr owns)), urgency⟩)
  exact ⟨m, later, taken, bootFacts (r.nativeStepAt m _ taken (by intro a bad; cases bad))⟩

private def fixtureState (merge : OpaqueMerge.State) (s : TimedFleet.State) : RuleRunner.State := {
  fleet := s
  merge
  mode := OpaqueModeDrain.initial .a2
  native := { limits := some {} } }

private theorem witnessTerminalEdge (merge : OpaqueMerge.State) (s t : TimedFleet.State) (id : Nat)
    (move : TimedFleet.Step s .dispatch (terminalEvent id) t)
    (modes : ∀ i x, s.fleet.engine.world.dispatch.issues i = some x →
      ∃ y, t.fleet.engine.world.dispatch.issues i = some y ∧
        y.modeEpoch = x.modeEpoch ∧ y.stepless = x.stepless) :
    ∃ next, ComposedStep Original (fixtureState merge s) {} .dispatch (.fleet (terminalEvent id)) none next {} ∧
      next.fleet = t := by
  let before := fixtureState merge s
  exact ⟨_, ⟨.fleet before (.native move) (by intro _ impossible; cases impossible)
      rfl trivial (Or.inl rfl) ⟨trivial, trivial⟩ (NativeDrain.permitsBlank (.terminalAnswer _) modes),
    rfl, Or.inr (Or.inl trivial)⟩, rfl⟩

theorem recordedStopEdgeWitness (merge : OpaqueMerge.State) :
    ∃ before after : RuleRunner.State, ∃ receipt : StopReceipt,
      ComposedStep Original before {} .dispatch (.fleet (terminalEvent 2)) none after {} ∧
      ∃ issue, (world after).dispatch.issues receipt.stopped.issue = some issue ∧ issue.stopped = some receipt := by
  obtain ⟨s, t, receipt, _, stop, written, _, _, _, _, modes⟩ := GapControls.committedStopFixture
  obtain ⟨after, edge, frame⟩ := witnessTerminalEdge merge s t 2 stop modes
  refine ⟨_, after, receipt, edge, ?_⟩
  change ∃ issue, after.fleet.fleet.engine.world.dispatch.issues receipt.stopped.issue = some issue ∧ _
  rw [frame]
  exact written

theorem doneEdgeWitness (merge : OpaqueMerge.State) :
    ∃ before after : RuleRunner.State, ∃ key : EscalationKey,
      ComposedStep Original before {} .dispatch (.fleet (terminalEvent 2)) none after {} ∧
      ∃ row, (world after).dispatch.issues key.issue = some row ∧ row.closed = some key ∧ row.row.status = .done := by
  let key : EscalationKey := ⟨0, 0⟩
  let check : CheckSubject := ⟨0, 0⟩
  let checked : ApprovedVerification := ⟨0, [], .noRepository check⟩
  let row : Issue := {
    row := ⟨.in_progress, true, ⟨0, 0⟩⟩
    closeBasis := { verification := some checked, results := put (fun _ => none) check (some .holds) } }
  let req : TerminalRequest := .close key 0 0 0
  let s : TimedFleet.State := { fleet := {
    engine := { world := {
      dispatch := { issues := put (fun _ => none) 0 (some row) }
      daemon := {
        architectAuthority := put (fun _ => none) key (some 0)
        attempts := put (fun _ => none) 0 (some ⟨key, .architect, .running⟩) } } }
    finalRequests := put (fun _ => none) 2 (some req) } }
  let closed := { row with row := row.row.edit .done true, closed := some key }
  let w := { s.fleet.engine.world with dispatch := { s.fleet.engine.world.dispatch with
    issues := put s.fleet.engine.world.dispatch.issues 0 (some closed) } }
  let terminal := { s.fleet.terminal with
    engine := { s.fleet.engine with world := w }
    replies := put s.fleet.finalReplies 2 (some .committed) }
  let t := s.afterBase (.terminal (.answer 2)) (s.fleet.applyTerminal terminal)
  have basis : row.closeBasis.holds row.row.basis.revision := by
    refine ⟨rfl, checked, rfl, ?_, rfl, rfl, rfl⟩
    intro _ impossible
    cases impossible
  have commit : TerminalCommit req s.fleet.engine.world w :=
    .close s.fleet.engine.world key 0 0 0 row rfl rfl (Or.inl rfl) rfl basis rfl rfl ⟨rfl, rfl⟩
  have edge : TimedFleet.Step s .dispatch (terminalEvent 2) t :=
    .base s .dispatch (.terminal (.answer 2)) (s.fleet.applyTerminal terminal)
      (.terminal s.fleet .dispatch (.answer 2) terminal
        (.accept s.fleet.terminal 2 req w rfl rfl commit) trivial) trivial trivial
  have modes (i : IssueId) (x : Issue) (old : s.fleet.engine.world.dispatch.issues i = some x) :
      ∃ y, t.fleet.engine.world.dispatch.issues i = some y ∧
        y.modeEpoch = x.modeEpoch ∧ y.stepless = x.stepless := by
    by_cases same : i = 0
    · subst i
      have h : row = x := Option.some.inj old
      subst x
      exact ⟨closed, rfl, rfl, rfl⟩
    · simp [s, put, same] at old
  obtain ⟨after, taken, frame⟩ := witnessTerminalEdge merge s t 2 edge modes
  refine ⟨_, after, key, taken, ?_⟩
  change ∃ issue, after.fleet.fleet.engine.world.dispatch.issues key.issue = some issue ∧ _
  rw [frame]
  exact terminalEffectOfCommit commit

#print axioms recordedStopEdgeWitness
#print axioms doneEdgeWitness
#print axioms fairDrainBoot
#print axioms terminalAnswer

end Engine.V7.Contracts.Proofs.R9

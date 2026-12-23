import Engine.Proofs.R9.TerminalProgress

namespace Engine.V7.Contracts.Proofs.R9

open Engine.V6 TimedFleet

private abbrev answer (id : Nat) : TimedFleet.Event := .base (.terminal (.answer id))

private def SameModes (s t : World) : Prop :=
  ∀ i x, s.dispatch.issues i = some x →
    ∃ y, t.dispatch.issues i = some y ∧ y.modeEpoch = x.modeEpoch ∧ y.stepless = x.stepless

private theorem stopKeepsModes (s : World) (key : EscalationKey) (row : Issue) (actor : StopActor)
    (found : s.dispatch.issues key.issue = some row) : SameModes s (s.stopFamily key row actor) := by
  intro i x old
  by_cases same : i = key.issue
  · subst i
    have eq := Option.some.inj (found.symm.trans old)
    subst x
    exact ⟨row.withStop key actor, by simp [World.stopFamily, put], rfl, rfl⟩
  · by_cases descendant : Descendant s.dispatch.parents i key.issue
    · have affected := (s.stopDescendant_exact key.issue i).mpr descendant
      by_cases done : x.row.status = .done
      · exact ⟨x, by simp [World.stopFamily, put, same, affected, old, done], rfl, rfl⟩
      · exact ⟨x.withStop (x.key i) actor,
          s.stopFamilyCommitsDescendant key row x actor i same descendant old done, rfl, rfl⟩
    · have unaffected : s.stopDescendant key.issue i = false := by
        cases answer : s.stopDescendant key.issue i
        · rfl
        · exact (descendant ((s.stopDescendant_exact key.issue i).mp answer)).elim
      exact ⟨x, by simp [World.stopFamily, put, same, unaffected, old], rfl, rfl⟩

private theorem terminalCommitKeepsModes {req : TerminalRequest} {s t : World}
    (commit : TerminalCommit req s t) : SameModes s t := by
  cases commit with
  | stop =>
    expose_names
    exact stopKeepsModes s key x actor found
  | close =>
    expose_names
    intro i before old
    by_cases same : i = key.issue
    · subst i
      have eq := Option.some.inj (found.symm.trans old)
      subst before
      exact ⟨{ x with row := x.row.edit .done true, closed := some key }, by simp [put], rfl, rfl⟩
    · exact ⟨before, by simp [put, same, old], rfl, rfl⟩

private theorem terminalQueueAbsent (s : NativeDrain.State) (f t : TimedFleet.State) (id i : Nat)
    (a : NativeDrain.Addr) : NativeDrain.captureQueue s f t (answer id) i a = none := by
  obtain ⟨kind, rid⟩ := a
  cases kind <;> rfl

private theorem terminalCommitAddress {f t : TimedFleet.State} {id i : Nat}
    {req : TerminalRequest} {a : NativeDrain.Addr} (sent : f.fleet.finalRequests id = some req)
    (captured : NativeDrain.captureCommit f t (answer id) i a = true) :
    i = req.key.issue ∧ a = (.terminalRequest, id) ∧ t.fleet.finalReplies id = some .committed := by
  obtain ⟨kind, rid⟩ := a
  cases kind <;> try cases captured
  by_cases same : rid = id
  · subst rid
    have h : (f.fleet.finalReplies id = none ∧ t.fleet.finalReplies id = some .committed) ∧
        req.key.issue = i := by simpa [NativeDrain.captureCommit, sent] using captured
    exact ⟨h.2.symm, rfl, h.1.2⟩
  · simp [NativeDrain.captureCommit, Ne.symm same] at captured

def ReadyTerminalStamp (s : RuleRunner.State) (id : Nat) (req : TerminalRequest) : Prop :=
  ∃ effect x, (s.native.drain.rows req.key.issue).effects (.terminalRequest, id) = some effect ∧
    (world s).dispatch.issues req.key.issue = some x ∧
    (s.native.drain.ledger (timed s) req.key.issue).activeAt x effect ∧
    (s.native.drain.rows req.key.issue).receipts (.terminalRequest, id) = none ∧
    (s.native.drain.rows req.key.issue).dispositions (.terminalRequest, id) = none

private theorem liftTerminalAnswer (s : RuleRunner.State) (t : TimedFleet.State) (id : Nat)
    (step : TimedFleet.Step s.fleet .dispatch (answer id) t)
    (keepsModes : SameModes (world s) t.fleet.engine.world)
    (keep : s.keepsMode s.fleet)
    (normal : Original.allowsNormal s.native)
    (drain : s.native.drain.permitsFleet s.fleet (answer id) t Original.mode) :
    ∃ e after, timedEvent e = some (answer id) ∧ RuleRunner.Step Original s .dispatch e after ∧
      RuleRunner.NativeUrgency.permits Original s e := by
  have keeps : s.keepsMode t := by
    intro issue attached
    obtain ⟨x, found, epoch, mode⟩ := keep issue attached
    obtain ⟨y, saved, epochSame, modeSame⟩ := keepsModes issue x found
    exact ⟨y, saved, epochSame.trans epoch, modeSame.trans mode⟩
  have native : Original.permitsNativeFleet s (answer id) t := by
    unfold RuleRunner.Rules.permitsNativeFleet
    split
    · trivial
    · exact ⟨normal, trivial⟩
  have authorizedDrain : Original.permitsDrainFleet s (answer id) t := by
    unfold RuleRunner.Rules.permitsDrainFleet
    split
    · trivial
    · exact drain
  cases tracking : s.gap with
  | none => exact ⟨.fleet _, _, rfl, .fleet s (.native step) keeps tracking trivial (Or.inl rfl) native
      authorizedDrain, Or.inr (Or.inl normal)⟩
  | some cursor =>
    have routed : GapControls.Step .original (cursor.withFleet s.fleet) .dispatch (.fleet (answer id))
        ((cursor.withFleet s.fleet).afterFleet .dispatch t) :=
      .native _ step (Or.inl (by decide)) (Or.inl trivial)
    have allowedNative : Original.permitsNativeGap s (.fleet (answer id)) t := by
      unfold RuleRunner.Rules.permitsNativeGap
      split
      · trivial
      · exact native
    have allowedDrain : Original.permitsDrainGap s (.fleet (answer id)) t := by
      unfold RuleRunner.Rules.permitsDrainGap
      split
      · trivial
      · exact authorizedDrain
    exact ⟨.gap (.fleet _), _, rfl, .gap s tracking routed keeps (Or.inl rfl) allowedNative allowedDrain,
      Or.inr (Or.inl normal)⟩

/-- The exact handler is enabled for a ready, live-stamped request or for an
ineligible request. A refusal does not need a successful old-mode effect. -/
theorem terminalHandlerEnabled (s : RuleRunner.State) (id : Nat) (req : TerminalRequest)
    (sent : (fleet s).finalRequests id = some req) (pending : (fleet s).finalReplies id = none)
    (keep : s.keepsMode s.fleet) (unbuffered : s.native.pendingInput = none)
    (stamp : req.ready (world s) → ReadyTerminalStamp s id req) :
    ∃ e after, timedEvent e = some (answer id) ∧ RuleRunner.Step Original s .dispatch e after ∧
      RuleRunner.NativeUrgency.permits Original s e := by
  have normal : Original.allowsNormal s.native := by simp [RuleRunner.Rules.allowsNormal, unbuffered]
  by_cases ready : req.ready (world s)
  · obtain ⟨w, commit⟩ := readyTerminalCommit req _ ready
    let term := { (fleet s).terminal with
      engine := { (fleet s).engine with world := w }
      replies := put (fleet s).finalReplies id (some .committed) }
    let t := s.fleet.afterBase (.terminal (.answer id)) ((fleet s).applyTerminal term)
    have step : TimedFleet.Step s.fleet .dispatch (answer id) t :=
      .base s.fleet .dispatch (.terminal (.answer id)) ((fleet s).applyTerminal term)
        (.terminal (fleet s) .dispatch (.answer id) term
          (.accept (fleet s).terminal id req w sent pending commit) trivial) trivial trivial
    have modes : SameModes (world s) t.fleet.engine.world := by
      simpa only [t, TimedFleet.afterBaseFleet, Fleet.State.applyTerminal, term] using terminalCommitKeepsModes commit
    have gate : s.native.drain.permitsFleet s.fleet (answer id) t Original.mode := by
      refine ⟨modes, ?_, ?_⟩
      · intro i addr effect queued
        rw [terminalQueueAbsent] at queued
        cases queued
      · intro i addr fired
        obtain ⟨rfl, rfl, _⟩ := terminalCommitAddress sent fired
        obtain ⟨effect, x, marked, row, active, noReceipt, noDisposition⟩ := stamp ready
        refine ⟨?_, fun missing => ?_⟩
        · intro other same
          have equal := Option.some.inj (same.symm.trans marked)
          subst other
          exact ⟨x, row, Or.inl active, noReceipt, noDisposition, trivial⟩
        · rw [marked] at missing
          cases missing
    exact liftTerminalAnswer s t id step modes keep normal gate
  · let term := { (fleet s).terminal with
      replies := put (fleet s).finalReplies id (some .refused)
      architectNext := put (fleet s).refusalActs id (some req.key.issue) }
    let t := s.fleet.afterBase (.terminal (.answer id)) ((fleet s).applyTerminal term)
    have step : TimedFleet.Step s.fleet .dispatch (answer id) t :=
      .base s.fleet .dispatch (.terminal (.answer id)) ((fleet s).applyTerminal term)
        (.terminal (fleet s) .dispatch (.answer id) term
          (.refuse (fleet s).terminal id req sent pending ready) trivial) trivial trivial
    have modes : SameModes (world s) t.fleet.engine.world := by
      intro i x found
      refine ⟨x, ?_, rfl, rfl⟩
      change t.fleet.engine.world.dispatch.issues i = some x
      rw [show t = s.fleet.afterBase (.terminal (.answer id)) ((fleet s).applyTerminal term) from rfl,
        TimedFleet.afterBaseFleet]
      exact found
    have wrongReply : t.fleet.finalReplies id = some .refused := by
      simp [t, TimedFleet.afterBaseFleet, Fleet.State.applyTerminal, term, put]
    have gate : s.native.drain.permitsFleet s.fleet (answer id) t Original.mode := by
      refine ⟨modes, ?_, ?_⟩
      · intro i addr effect queued
        rw [terminalQueueAbsent] at queued
        cases queued
      · intro i addr fired
        have conflict := (terminalCommitAddress sent fired).2.2
        rw [wrongReply] at conflict
        cases conflict
    exact liftTerminalAnswer s t id step modes keep normal gate

/-- The stamp is durable through a crash. The process state is intentionally
not part of this ownership invariant. -/
def ParkedTerminalStamp (s : RuleRunner.State) (id : Nat) (req : TerminalRequest) : Prop :=
  ∃ effect x, (s.native.drain.rows req.key.issue).effects (.terminalRequest, id) = some effect ∧
    (world s).dispatch.issues req.key.issue = some x ∧
    (s.native.drain.ledger (timed s) req.key.issue).phase = .active effect.mode ∧
    (s.native.drain.ledger (timed s) req.key.issue).epoch = effect.epoch ∧
    x.modeEpoch = effect.epoch ∧ NativeDrain.issueMode x = effect.mode ∧
    (s.native.drain.rows req.key.issue).receipts (.terminalRequest, id) = none ∧
    (s.native.drain.rows req.key.issue).dispositions (.terminalRequest, id) = none

private theorem ParkedTerminalStamp.isReady {s : RuleRunner.State} {id req}
    (stamp : ParkedTerminalStamp s id req)
    (live : (s.native.drain.ledger (timed s) req.key.issue).process ≠ .crashed) : ReadyTerminalStamp s id req := by
  obtain ⟨effect, row, recorded, found, phase, epoch, rowEpoch, rowMode, noReceipt, noDisposition⟩ := stamp
  exact ⟨effect, row, recorded, found, ⟨live, phase, epoch, rowEpoch, rowMode⟩, noReceipt, noDisposition⟩

private theorem urgentExit {rules : Rules} {s t : RuleRunner.State} {p e buffer}
    (step : RuleRunner.Step rules s p e t) (handles : RuleRunner.NativeUrgency.handles buffer e) :
    t.native.pendingInput = none := by
  cases buffer with
  | ready id =>
    rcases handles with rfl | rfl <;> cases step <;> rfl
  | stopFeed receipt =>
    change e = .applyStop receipt at handles
    subst e
    cases step
    rfl

theorem nextQuietSample (r : Runner Original) (limits : Limits) (k : Nat)
    (configured : ∀ n, (r.state n).native.limits = some limits) :
    ∃ m ≥ k, (r.state m).native.pendingInput = none := by
  cases seen : (r.state k).native.pendingInput with
  | none => exact ⟨k, Nat.le_refl k, seen⟩
  | some buffer =>
    have handling := r.originalHandlesBuffered k (configured k) seen
    have native := r.nativeStepAt k (r.event k) rfl (by
      intro action impossible
      rw [impossible] at handling
      cases buffer with
      | ready id => rcases handling with nope | nope <;> cases nope
      | stopFeed receipt => cases handling)
    exact ⟨k + 1, Nat.le_succ k, urgentExit native handling⟩

private theorem bootBuffer {rules : Rules} {s t : RuleRunner.State} {p i}
    (step : RuleRunner.Step rules s p (.drain (.boot i)) t) :
    t.native.pendingInput = s.native.pendingInput := by cases step; rfl

private theorem noBufferedPhaseEdge (r : Runner Original) (n : Nat) (limits : Limits)
    (configured : (r.state n).native.limits = some limits)
    (notUrgent : ∀ buf, ¬ RuleRunner.NativeUrgency.handles buf (r.event n)) :
    (r.state n).native.pendingInput = none := by
  cases buffered : (r.state n).native.pendingInput with
  | none => rfl
  | some buf => exact (notUrgent buf (r.originalHandlesBuffered n configured buffered)).elim

/-- A crash alone cannot postpone a pending terminal request forever. If an
answer never becomes executable, each unbuffered sample would require a
crashed owning ledger. Fair boot of that very issue contradicts this. -/
theorem terminalRecursFromDurableStamp (r : Runner Original) (booted : Boots r) (dispatch : DispatchService r)
    (limits : Limits) (configured : ∀ n, (r.state n).native.limits = some limits)
    (k id : Nat) (req : TerminalRequest)
    (keeps : ∀ m ≥ k, (r.state m).keepsMode (r.state m).fleet)
    (pending : ∀ m ≥ k, (fleet (r.state m)).finalRequests id = some req ∧
      (fleet (r.state m)).finalReplies id = none)
    (stamps : ∀ m ≥ k, req.ready (world (r.state m)) → ParkedTerminalStamp (r.state m) id req) :
    ∃ m ≥ k, ∃ e after, timedEvent e = some (answer id) ∧
      RuleRunner.Step (r.policy m) (r.state m) .dispatch e after ∧
      RuleRunner.NativeUrgency.permits (r.policy m) (r.state m) e := by
  apply Classical.byContradiction
  intro absent
  have crashed (m : Nat) (later : k ≤ m) (quiet : (r.state m).native.pendingInput = none) :
      ((r.state m).native.drain.ledger (timed (r.state m)) req.key.issue).process = .crashed := by
    apply Classical.byContradiction
    intro live
    obtain ⟨e, after, label, native, urgency⟩ :=
      terminalHandlerEnabled _ id req (pending m later).1 (pending m later).2 (keeps m later) quiet
        (fun ready => (stamps m later ready).isReady live)
    have policy : r.policy m = Original := by simp [Runner.policy]
    exact absent ⟨m, later, e, after, label, policy.symm ▸ native, policy.symm ▸ urgency⟩
  have recurring (h : Nat) (past : k ≤ h) :
      ∃ m ≥ h, ((r.state m).native.drain.ledger (timed (r.state m)) req.key.issue).process = .crashed ∧
        (r.state m).keepsMode (r.state m).fleet ∧ (r.state m).native.pendingInput = none := by
    obtain ⟨m, after, quiet⟩ := nextQuietSample r limits h configured
    exact ⟨m, after, crashed m (Nat.le_trans past after) quiet, keeps m (Nat.le_trans past after), quiet⟩
  by_cases attached : (r.state 0).modeIssue = some req.key.issue
  · have offered (h : Nat) (past : k ≤ h) :
        ∃ m ≥ h, ((r.state m).native.drain.ledger (timed (r.state m)) req.key.issue).process = .crashed ∧
          (r.state m).attachedControlAgrees req.key.issue ∧ (r.state m).keepsMode (r.state m).fleet ∧
          (r.state m).native.pendingInput = none := by
      obtain ⟨m, after, down, mode, quiet⟩ := recurring h past
      have exactIssue := (modeAttachmentFixed r m).trans attached
      have aligned := bootedAttachmentCoherent r booted limits (configured 0) m req.key.issue exactIssue
        (mode _ exactIssue)
      exact ⟨m, after, down, aligned, mode, quiet⟩
    obtain ⟨m, later, boot, _, buffer, _, recovered⟩ :=
      fairAttachedBoot r req.key.issue k limits attached (dispatch.2.2.2.2.2.2.2.1 _ attached) configured offered
    have quiet := noBufferedPhaseEdge r m limits (configured m) (fun buf => by
      rw [boot]
      cases buf <;> simp [RuleRunner.NativeUrgency.handles])
    have down := crashed (m + 1) (Nat.le_trans later (Nat.le_succ m)) (buffer.trans quiet)
    rw [recovered] at down
    cases down
  · obtain ⟨m, later, boot, _, _, recovered⟩ := fairDrainBoot r dispatch k req.key.issue attached recurring
    have quiet := noBufferedPhaseEdge r m limits (configured m) (fun buf => by
      rw [boot]
      cases buf <;> simp [RuleRunner.NativeUrgency.handles])
    have afterQuiet := (bootBuffer (r.nativeStepAt m _ boot (by intro a bad; cases bad))).trans quiet
    have down := crashed (m + 1) (Nat.le_trans later (Nat.le_succ m)) afterQuiet
    rw [recovered] at down
    cases down

#print axioms terminalRecursFromDurableStamp
#print axioms terminalHandlerEnabled

end Engine.V7.Contracts.Proofs.R9

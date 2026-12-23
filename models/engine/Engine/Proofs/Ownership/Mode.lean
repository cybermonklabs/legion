import Engine.Contracts

namespace Engine.V7.Contracts.Ownership

open Engine.V6 TimedFleet

private theorem originalPolicy (r : Runner Original) (n : Nat) : r.policy n = Original := by
  simp [Runner.policy]

private theorem attachedMove {s t : RuleRunner.State} {p e}
    (step : RuleRunner.Step Original s p (.mode e) t) :
    OpaqueModeDrain.Step .original s.mode p e t.mode ∧
    ∃ issue, s.modeIssue = some issue ∧ RuleRunner.observeMode s.fleet issue s.mode := by
  cases step
  exact ⟨by assumption, _, by assumption, by assumption⟩

private theorem modeFrame {s t : RuleRunner.State} {p e}
    (step : RuleRunner.Step Original s p e t) (notMode : ∀ event, e ≠ .mode event) :
    t.mode = s.mode := by
  cases step <;> first | rfl | exact (notMode _ rfl).elim

private theorem attachedAt (r : Runner Original) (n : Nat) (e : OpaqueModeDrain.Event)
    (taken : r.event n = .mode e) :
    OpaqueModeDrain.Step .original (r.state n).mode (r.owner n) e (r.state (n+1)).mode ∧
    ∃ issue, (r.state n).modeIssue = some issue ∧
      RuleRunner.observeMode (timed (r.state n)) issue (r.state n).mode := by
  have step := r.nativeStepAt n _ taken (by intro a impossible; cases impossible)
  rw [originalPolicy] at step
  exact attachedMove step

private theorem attachedPath (r : Runner Original) (initial : (r.state 0).mode = OpaqueModeDrain.initial mode)
    (n : Nat) : OpaqueModeDrain.Path .original (OpaqueModeDrain.initial mode) (r.state n).mode := by
  induction n with
  | zero => rw [initial]; exact .initial
  | succ n ih =>
    classical
    by_cases attached : ∃ e, r.event n = .mode e
    · obtain ⟨e, taken⟩ := attached
      exact .next ih (attachedAt r n e taken).1
    · cases tag : r.senderEvent n with
      | some action =>
        have same := ((r.senderMoveAt n action).mp tag).2.1
        rw [same]
        exact ih
      | none =>
        have move := r.valid n
        rw [tag] at move
        have edge : RuleRunner.Step Original (r.state n) (r.owner n) (r.event n) (r.state (n+1)) := by
          simpa [Runner.policy] using (move.1 : RuleRunner.Step (r.policy n) _ _ _ _)
        rw [modeFrame edge (fun e h => attached ⟨e, h⟩)]
        exact ih

theorem attachedCommitFence (r : Runner Original) (boots : Boots r) (n : Nat)
    (effect : OpaqueModeDrain.Effect) (taken : r.event n = .mode (.commit effect)) :
    ∃ issue x, (r.state n).modeIssue = some issue ∧ (world (r.state n)).dispatch.issues issue = some x ∧
      effect.epoch = x.modeEpoch ∧ (r.state n).mode.phase = .active effect.mode ∧
      (r.state (n+1)).mode.receipts effect.id = some effect.epoch := by
  obtain ⟨mode, initial⟩ := boots.2.1
  obtain ⟨step, issue, attached, x, found, epoch, _⟩ := attachedAt r n _ taken
  have ⟨stamp, phase, receipt⟩ := OpaqueModeDrain.original_step_safe (attachedPath r initial n) step
  exact ⟨issue, x, attached, found, stamp.trans epoch.symm, phase, stamp.symm ▸ receipt⟩

private theorem finishedMode {s t p e m} (step : OpaqueModeDrain.Step .original s p (.finishSwitch e m) t) :
    ∀ id effect, s.effects id = some effect → ∃ d, s.dispositions id = some d ∧ t.dispositions id = some d := by
  cases step with
  | finishSwitch _ _ _ _ _ _ coverage =>
    intro id effect found
    obtain ⟨d, disposed⟩ := (coverage.resolve_right (by intro impossible; cases impossible.1)) id effect found
    exact ⟨d, disposed, disposed⟩

theorem attachedFinishFence (r : Runner Original) (n epoch : Nat) (target : OpaqueModeDrain.Mode)
    (taken : r.event n = .mode (.finishSwitch epoch target)) :
    ∀ id effect, (r.state n).mode.effects id = some effect →
      ∃ d, (r.state n).mode.dispositions id = some d ∧ (r.state (n+1)).mode.dispositions id = some d :=
  finishedMode (attachedAt r n _ taken).1

private theorem disposedMode {s t p id d} (step : OpaqueModeDrain.Step .original s p (.dispose id d) t) :
    ∃ effect, s.effects id = some effect ∧ s.dispositions id = none ∧
      s.mayDispose effect d ∧ t.dispositions id = some d := by
  cases step
  exact ⟨_, by assumption, by assumption, by assumption, by simp [OpaqueModeDrain.State.recordDisposition, put]⟩

theorem attachedDisposition (r : Runner Original) (n id : Nat) (d : OpaqueModeDrain.Disposition)
    (taken : r.event n = .mode (.dispose id d)) :
    ∃ effect, (r.state n).mode.effects id = some effect ∧ (r.state n).mode.dispositions id = none ∧
      (r.state n).mode.mayDispose effect d ∧ (r.state (n+1)).mode.dispositions id = some d :=
  disposedMode (attachedAt r n _ taken).1

theorem capturedModeFence (r : Runner Original) (input : InputTrace) (n issue : Nat)
    (effect : OpaqueModeDrain.Effect) (configured : (r.state n).native.limits.isSome = true)
    (receipt : (project r input).effectAt n issue effect) :
    ∃ x, (world (r.state n)).dispatch.issues issue = some x ∧
      ((project r input).modeLedger n issue).effects (effect.kind, effect.id) = some effect ∧
      effect.epoch = x.modeEpoch ∧ ((project r input).modeLedger n issue).phase = .active effect.mode ∧
      ((project r input).modeLedger (n+1) issue).receipts (effect.kind, effect.id) = some effect.epoch := by
  have exactReceipt : CapturedModeCommit r n issue effect := by simpa [project, configured] using receipt
  obtain ⟨⟨event, edge, captured⟩, queued, _, written⟩ := exactReceipt
  have valid := r.nativeStepAt n _ rfl (by intro a label; rw [label] at edge; cases edge)
  rw [originalPolicy] at valid
  have permits := (valid.captureEdge configured edge).1
  obtain ⟨x, found, active, _, _, _⟩ := (permits.2.2 issue (NativeDrain.address effect) captured).1 effect queued
  have read := active.resolve_right (by intro impossible; cases impossible)
  have still : (r.state (n+1)).native.limits.isSome = true := by rw [valid.keepsLimits]; exact configured
  refine ⟨x, found, ?_, read.2.2.2.1.symm, ?_, ?_⟩
  · simpa [project, ProjectedModeLedger, configured, NativeDrain.State.ledger, NativeDrain.address] using queued
  · simpa [project, ProjectedModeLedger, configured, NativeDrain.State.ledger] using read.2.1
  · simpa [project, ProjectedModeLedger, still, NativeDrain.State.ledger, NativeDrain.address] using written

theorem nativeFinishFence (r : Runner Original) (input : InputTrace) (n issue epoch : Nat)
    (mode : OpaqueModeDrain.Mode) (configured : (r.state n).native.limits.isSome = true)
    (taken : r.event n = .drain (.finishSwitch issue epoch mode)) :
    ∀ addr effect, ((project r input).modeLedger n issue).effects addr = some effect →
      ∃ d, ((project r input).modeLedger n issue).nativeDispositions addr = some d ∧
        ((project r input).modeLedger (n+1) issue).nativeDispositions addr = some d := by
  have native := r.nativeStepAt n _ taken (by intro a bad; cases bad)
  obtain ⟨_, covered, unchanged, _, _⟩ := native.drainEffect.finishCovered
  have remains : (r.state (n+1)).native.limits.isSome = true := by rw [native.keepsLimits]; exact configured
  intro addr effect found
  have queued : ((r.state n).native.drain.rows issue).effects addr = some effect := by
    simpa [project, ProjectedModeLedger, configured, NativeDrain.State.ledger] using found
  obtain ⟨d, disposed⟩ := covered addr effect queued
  change ((r.state n).native.drain.rows issue).dispositions addr = some d at disposed
  exact ⟨d, by simpa [project, ProjectedModeLedger, configured, NativeDrain.State.ledger] using disposed,
    by simpa [project, ProjectedModeLedger, remains, NativeDrain.State.ledger, unchanged] using disposed⟩

private theorem captureDispositions (s : RuleRunner.NativeState) (f t : TimedFleet.State)
    (e : TimedFleet.Event) (i : IssueId) :
    ((s.captureFleet f e t).drain.rows i).dispositions = (s.drain.rows i).dispositions := by
  unfold RuleRunner.NativeState.captureFleet
  split <;> rfl

private theorem gapDispositions (s : RuleRunner.NativeState) (f t : TimedFleet.State)
    (e : GapControls.Event) (i : IssueId) :
    ((s.captureGap f e t).drain.rows i).dispositions = (s.drain.rows i).dispositions := by
  unfold RuleRunner.NativeState.captureGap
  split
  · rfl
  · cases e <;> first | rfl | exact captureDispositions _ _ _ _ _

private theorem drainDispositions {rules : Rules} {s t : RuleRunner.State} {p e}
    (step : RuleRunner.Step rules s p e t) (i : IssueId) :
    (t.native.drain.rows i).dispositions = (s.native.drain.rows i).dispositions ∨
    ∃ event, e = .drain event := by
  cases step <;> try exact Or.inl rfl
  case mode =>
    unfold RuleRunner.NativeState.afterAttachedMode
    split
    · cases ‹OpaqueModeDrain.Event› <;> exact Or.inl rfl
    · exact Or.inl rfl
  case ingress => cases ‹RuleRunner.Ingress› <;> exact Or.inl rfl
  case gap => exact Or.inl (gapDispositions _ _ _ _ _)
  case drain => exact Or.inr ⟨_, rfl⟩
  case releaseEndInput =>
    unfold RuleRunner.NativeState.recordReleaseEnd
    split <;> exact Or.inl rfl
  all_goals exact Or.inl (captureDispositions _ _ _ _ _)

private theorem exactWrite {s : NativeDrain.State} {i j : IssueId} {a address : NativeDrain.Addr}
    {d disposition : OpaqueModeDrain.Disposition} {after : Table NativeDrain.Addr OpaqueModeDrain.Disposition}
    (frames : ∀ queried, after queried =
      if j = i ∧ queried = address then some disposition else (s.rows j).dispositions queried)
    (present : after a = some d) (different : (s.rows j).dispositions a ≠ some d) :
    j = i ∧ a = address ∧ d = disposition := by
  rw [frames] at present
  split at present
  · exact ⟨by assumption, by assumption, (Option.some.inj present).symm⟩
  · exact (different present).elim

private def DisposedAt (r : Runner Original) (input : InputTrace) (n issue : Nat)
    (addr : NativeDrain.Addr) (d : OpaqueModeDrain.Disposition) : Prop :=
  let b := project r input
  (b.modeLedger n issue).nativeDispositions addr = none ∧
  ∃ effect, (b.modeLedger n issue).effects addr = some effect ∧
  match d with
  | .completed => ∃ stamp, (b.modeLedger n issue).receipts addr = some stamp ∧ stamp < (b.modeLedger n issue).epoch
  | .cancelled => (b.modeLedger n issue).receipts addr = none ∧
      (effect.kind = .start →
        (∃ id ticket, id = effect.id ∧ PendingStart (r.state n) id ticket ∧ ticket.key.issue = issue) →
        b.cancelledStart n effect.id)
  | .transferred dl => (b.modeLedger n issue).receipts addr = none ∧ dl = effect.kind.deadline ∧
      ∃ obligation owed, b.drainTransfer n issue addr obligation ∧
        (world (r.state n)).dispatch.obligations obligation = none ∧
        (world (r.state (n+1))).dispatch.obligations obligation = some owed ∧ owed.key.issue = issue ∧
        (∀ deadline, dl = some deadline → owed.deadline = deadline)

private theorem nativeDispositionAt {r : Runner Original} {input : InputTrace} {n issue : Nat}
    {addr : NativeDrain.Addr} {d : OpaqueModeDrain.Disposition} {event : NativeDrain.Event}
    (label : r.event n = .drain event)
    (present : ((r.state (n+1)).native.drain.rows issue).dispositions addr = some d)
    (different : ((r.state n).native.drain.rows issue).dispositions addr ≠ some d)
    (configured : (r.state n).native.limits.isSome = true) : DisposedAt r input n issue addr d := by
  have edge := (r.nativeStepAt n _ label (by intro a bad; cases bad)).drainEffect
  generalize before : (r.state n).native.drain = s at edge different ⊢
  generalize beforeFleet : timed (r.state n) = f at edge ⊢
  generalize after : (r.state (n+1)).native.drain = t at edge present
  generalize afterFleet : timed (r.state (n+1)) = g at edge
  unfold DisposedAt
  have effectAt : ∀ i a, ((project r input).modeLedger n i).effects a = (s.rows i).effects a := by
    intro i a
    simp [project, ProjectedModeLedger, configured, NativeDrain.State.ledger, before]
  have disposed : ∀ i a, ((project r input).modeLedger n i).nativeDispositions a = (s.rows i).dispositions a := by
    intro i a
    simp [project, ProjectedModeLedger, configured, NativeDrain.State.ledger, before]
  have receipt : ∀ i a, ((project r input).modeLedger n i).receipts a = (s.rows i).receipts a := by
    intro i a
    simp [project, ProjectedModeLedger, configured, NativeDrain.State.ledger, before]
  have stamp : ∀ i, ((project r input).modeLedger n i).epoch = (s.ledger f i).epoch := by
    intro i
    simp [project, ProjectedModeLedger, configured, before, beforeFleet]
  rw [disposed]
  simp only [effectAt]
  cases edge <;> try exact (different present).elim
  case complete =>
    expose_names
    obtain ⟨rfl, rfl, rfl⟩ := exactWrite
      (fun queried => by
        by_cases same : issue = i <;> simp [NativeDrain.State.setRows, NativeDrain.Rows.dispose, put, same]) present different
    exact ⟨openRow.2.2.1, effect, openRow.1, stamp, by rw [receipt]; exact receipt_1,
      by rw [stamp]; exact beforeFence⟩
  case cancel =>
    expose_names
    obtain ⟨rfl, rfl, rfl⟩ := exactWrite
      (fun queried => by
        by_cases same : issue = i <;> simp [NativeDrain.State.setRows, NativeDrain.Rows.dispose, put, same]) present different
    refine ⟨openRow.1.2.2.1, effect, openRow.1.1, by rw [receipt]; exact openRow.2, ?_⟩
    intro kind exactStart
    obtain ⟨id, ticket, rfl, pending, owned⟩ := exactStart
    have sameKind := congrArg Prod.fst openRow.1.2.1
    have sameId := congrArg Prod.snd openRow.1.2.1
    exact (noLiveStart (kind.symm.trans sameKind) ticket
      (by simpa [← sameId, ← beforeFleet] using (show (r.state n).fleet.pending effect.id ticket from
        ⟨pending.1, pending.2.2.1, pending.2.2.2⟩)) owned).elim
  case cancelStart =>
    expose_names
    obtain ⟨rfl, rfl, rfl⟩ := exactWrite
      (fun queried => by
        by_cases same : issue = i <;> simp [NativeDrain.State.setRows, NativeDrain.Rows.dispose, put, same]) present different
    refine ⟨openRow.1.2.2.1, effect, openRow.1.1, by rw [receipt]; exact openRow.2, ?_⟩
    intro _ _
    have sameId := congrArg Prod.snd openRow.1.2.1
    exact ⟨i, by simpa only [NativeDrain.address, Prod.snd] using
      (show r.event n = .drain (.cancelStart i effect.id) from sameId.symm ▸ label)⟩
  case transfer =>
    expose_names
    obtain ⟨rfl, rfl, rfl⟩ := exactWrite
      (fun queried => by
        by_cases same : issue = i <;> simp [NativeDrain.State.setRows, NativeDrain.Rows.dispose, put, same]) present different
    obtain ⟨_, fresh, _, _, observed, obligation, exactClosed, _, _, committed, scope, deadline⟩ :=
      (r.nativeStepAt n _ label (by intro a bad; cases bad)).drainEffect.transferredExactly
    have sameEffect : observed = effect := Option.some.inj (exactClosed.1.1.symm.trans (before ▸ openRow.1.1))
    subst observed
    exact ⟨openRow.1.2.2.1, effect, openRow.1.1, by rw [receipt]; exact openRow.2, rfl,
      _, obligation, label, fresh, committed, scope, deadline⟩

#print axioms attachedCommitFence
#print axioms attachedFinishFence
#print axioms attachedDisposition
#print axioms capturedModeFence
#print axioms nativeFinishFence

end Engine.V7.Contracts.Ownership

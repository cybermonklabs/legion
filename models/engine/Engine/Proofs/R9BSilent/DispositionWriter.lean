import Engine.Proofs.Outbox.DrainPhase

namespace Engine.V7.Contracts.Proofs.R9BSilent

open Engine.V6 TimedFleet

private def OrdinaryWriter (event : NativeDrain.Event) (issue : Nat) (address : NativeDrain.Addr) (effect : OpaqueModeDrain.Effect) : Prop :=
  event = .cancel issue address ∨ event = .complete issue address ∨ (∃ id, event = .transfer issue address id) ∨
    (address = (.start, effect.id) ∧ event = .cancelStart issue effect.id)

private theorem rowChangeMatches {s : NativeDrain.State} {issue owner : Nat} {address actual : NativeDrain.Addr}
    {kind : OpaqueModeDrain.Disposition}
    (diff : ((s.setRows owner ((s.rows owner).dispose actual kind)).rows issue).dispositions address ≠
      (s.rows issue).dispositions address) : issue = owner ∧ address = actual := by
  by_cases i : issue = owner
  · subst issue
    by_cases a : address = actual
    · exact ⟨rfl, a⟩
    · exact (diff (by simp [NativeDrain.State.setRows, NativeDrain.Rows.dispose, put, a])).elim
  · exact (diff (by simp [NativeDrain.State.setRows, i])).elim

private theorem nativeWritesDisposition {s t : NativeDrain.State} {f g : TimedFleet.State} {p event owner}
    (step : NativeDrain.Step s f p event t g) (scope : event.cutoverIssue = some owner)
    (issue : Nat) (address : NativeDrain.Addr) (effect : OpaqueModeDrain.Effect)
    (stored : (s.rows issue).effects address = some effect)
    (noFinish : ∀ epoch mode, event ≠ .finishSwitch issue epoch mode)
    (noAbort : ∀ epoch, event ≠ .abortSwitch issue epoch)
    (diff : (t.rows issue).dispositions address ≠ (s.rows issue).dispositions address) :
    OrdinaryWriter event issue address effect := by
  cases step <;> try solve | exact (diff rfl).elim | cases scope
  case authorizeStartCancellation =>
    expose_names
    exact (diff (by
      by_cases same : issue = i
      · subst issue; simp [NativeDrain.State.setRows]
      · simp [NativeDrain.State.setRows, same])).elim
  case cancelStart =>
    expose_names
    obtain ⟨same, exactAddress⟩ := rowChangeMatches diff
    subst issue address
    have sameEffect := Option.some.inj (openRow.1.1.symm.trans stored)
    subst effect
    have idEq := congrArg Prod.snd openRow.1.2.1
    exact Or.inr (Or.inr (Or.inr ⟨by simp only [NativeDrain.address] at idEq; rw [idEq],
      by simp only [NativeDrain.address] at idEq; rw [idEq]⟩))
  case cancel =>
    obtain ⟨same, exactAddress⟩ := rowChangeMatches diff
    subst issue address
    exact Or.inl rfl
  case complete =>
    obtain ⟨same, exactAddress⟩ := rowChangeMatches diff
    subst issue address
    exact Or.inr (Or.inl rfl)
  case transfer =>
    expose_names
    have same : issue = i := by
      apply Classical.byContradiction
      intro neq
      apply diff
      simp [NativeDrain.State.setRows, neq]
    subst issue
    have exactAddress : address = a := by
      apply Classical.byContradiction
      intro neq
      apply diff
      simp [NativeDrain.State.setRows, NativeDrain.Rows.dispose, put, neq]
    subst address
    exact Or.inr (Or.inr (Or.inl ⟨_, rfl⟩))
  case finishSwitch =>
    expose_names
    by_cases same : issue = i
    · subst issue; exact (noFinish _ _ rfl).elim
    · exact (diff (by simp [NativeDrain.State.handoverGrants, NativeDrain.State.setRows, NativeDrain.State.setControl, same])).elim
  case abortSwitch =>
    expose_names
    by_cases same : issue = i
    · subst issue; exact (noAbort _ rfl).elim
    · exact (diff (by simp [NativeDrain.State.handoverGrants, NativeDrain.State.setRows, NativeDrain.State.setControl, same])).elim

private theorem captureKeepsDispositions (s : RuleRunner.NativeState) (f g : Engine.V7.TimedFleet.State)
    (event : Engine.V7.TimedFleet.Event) (issue : Nat) :
    ((s.captureFleet f event g).drain.rows issue).dispositions = (s.drain.rows issue).dispositions := by
  unfold RuleRunner.NativeState.captureFleet
  split <;> rfl

private theorem gapKeepsDispositions (s : RuleRunner.NativeState) (f g : Engine.V7.TimedFleet.State)
    (event : GapControls.Event) (issue : Nat) :
    ((s.captureGap f event g).drain.rows issue).dispositions = (s.drain.rows issue).dispositions := by
  unfold RuleRunner.NativeState.captureGap
  split
  · rfl
  · cases event <;> first | rfl | exact captureKeepsDispositions _ _ _ _ _

private theorem attachedKeepsDispositions (s : RuleRunner.State) (owner issue : Nat) (out : OpaqueModeDrain.State)
    (event : OpaqueModeDrain.Event) (tracked : s.modeIssue = some owner)
    (noExit : ¬ Outbox.DrainExitLabel s (.mode event) issue) :
    ((s.native.afterAttachedMode s.fleet owner out event).drain.rows issue).dispositions =
      (s.native.drain.rows issue).dispositions := by
  unfold RuleRunner.NativeState.afterAttachedMode
  split
  · unfold NativeDrain.State.followAttached
    have keeps : ((s.native.drain.switchAttachedGrants s.fleet owner out event).rows issue).dispositions =
        (s.native.drain.rows issue).dispositions := by
      cases event <;> try rfl
      case finishSwitch =>
        by_cases same : issue = owner
        · subst owner
          exact (noExit (Or.inr (Or.inr ⟨tracked, Or.inl ⟨_, _, rfl⟩⟩))).elim
        · simp [NativeDrain.State.switchAttachedGrants, NativeDrain.State.handoverGrants, NativeDrain.State.setRows, same]
      case abortSwitch =>
        by_cases same : issue = owner
        · subst owner
          exact (noExit (Or.inr (Or.inr ⟨tracked, Or.inr ⟨_, rfl⟩⟩))).elim
        · unfold NativeDrain.State.switchAttachedGrants
          cases out.phase <;> simp [NativeDrain.State.handoverGrants, NativeDrain.State.setRows, same]
    split <;> exact keeps
  · rfl

private theorem selectedWriter {s t : RuleRunner.State} {p e} (step : RuleRunner.Step Original s p e t)
    (issue : Nat) (address : NativeDrain.Addr) (effect : OpaqueModeDrain.Effect)
    (stored : (s.native.drain.rows issue).effects address = some effect)
    (noExit : ¬ Outbox.DrainExitLabel s e issue)
    (diff : (t.native.drain.rows issue).dispositions address ≠ (s.native.drain.rows issue).dispositions address) :
    ∃ label, e = .drain label ∧ OrdinaryWriter label issue address effect := by
  cases step <;> try exact (diff rfl).elim
  case fleet | admission | parent | acceptReady | recoverReady | eligibility =>
    exact (diff (congrFun (captureKeepsDispositions _ _ _ _ _) _)).elim
  case gap => exact (diff (congrFun (gapKeepsDispositions _ _ _ _ _) _)).elim
  case ingress => cases ‹RuleRunner.Ingress› <;> exact (diff rfl).elim
  case releaseEndInput => unfold RuleRunner.NativeState.recordReleaseEnd at diff; split at diff <;> exact (diff rfl).elim
  case mode => exact (diff (congrFun (attachedKeepsDispositions _ _ _ _ _ (by assumption) noExit) _)).elim
  case drain =>
    refine ⟨_, rfl, nativeWritesDisposition (by assumption) (by assumption) issue address effect stored ?_ ?_ diff⟩
    · intro epoch mode eq
      exact noExit (Or.inl ⟨epoch, mode, congrArg RuleRunner.Event.drain eq⟩)
    · intro epoch eq
      exact noExit (Or.inr (Or.inl ⟨epoch, congrArg RuleRunner.Event.drain eq⟩))

/-- If the exact old native disposition first appears in a non-concluding
step, identify the actual indexed Dispatch handler or daemon start cancellation. -/
theorem firstOrdinaryDispositionNamesWriter (r : Runner Original) (n issue epoch : Nat)
    (address : NativeDrain.Addr) (effect : OpaqueModeDrain.Effect) (outcome : OpaqueModeDrain.Disposition)
    (phase : ∃ old target, ((r.state n).native.drain.ledger (timed (r.state n)) issue).phase = .draining old target)
    (generation : ((r.state n).native.drain.ledger (timed (r.state n)) issue).epoch = epoch)
    (stored : ((r.state n).native.drain.rows issue).effects address = some effect)
    (noExit : ¬ Outbox.DrainExitLabel (r.state n) (r.event n) issue)
    (noneBefore : ((r.state n).native.drain.rows issue).dispositions address = none)
    (someAfter : ((r.state (n+1)).native.drain.rows issue).dispositions address = some outcome) :
    NativeDispositionSelects issue epoch address effect (r.state n) (r.event n) ∨
      (address = (.start, effect.id) ∧ r.event n = .drain (.cancelStart issue effect.id)) := by
  have changed : ((r.state (n+1)).native.drain.rows issue).dispositions address ≠
      ((r.state n).native.drain.rows issue).dispositions address := by
    rw [noneBefore, someAfter]
    intro impossible
    cases impossible
  cases sender : r.senderEvent n with
  | some action => exact (changed (congrArg (fun s => (s.native.drain.rows issue).dispositions address)
      ((r.senderMoveAt n action).mp sender).2.1)).elim
  | none =>
    have valid := r.valid n
    rw [sender] at valid
    have actual : RuleRunner.Step Original (r.state n) (r.owner n) (r.event n) (r.state (n+1)) :=
      by simpa only [Runner.policy, ite_self] using valid.1
    obtain ⟨label, picked, writer⟩ := selectedWriter actual issue address effect stored noExit changed
    rcases writer with cancelled | completed | ⟨id, transferred⟩ | ⟨exactAddress, withdrew⟩
    · exact Or.inl ⟨phase, generation, stored, noneBefore, Or.inl (picked.trans (congrArg RuleRunner.Event.drain cancelled))⟩
    · exact Or.inl ⟨phase, generation, stored, noneBefore, Or.inr (Or.inl (picked.trans (congrArg RuleRunner.Event.drain completed)))⟩
    · exact Or.inl ⟨phase, generation, stored, noneBefore, Or.inr (Or.inr ⟨id, picked.trans (congrArg RuleRunner.Event.drain transferred)⟩)⟩
    · exact Or.inr ⟨exactAddress, picked.trans (congrArg RuleRunner.Event.drain withdrew)⟩

#print axioms firstOrdinaryDispositionNamesWriter

end Engine.V7.Contracts.Proofs.R9BSilent

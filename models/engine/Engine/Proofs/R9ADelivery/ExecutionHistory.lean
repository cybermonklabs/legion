import Engine.Proofs.R9.GrantHandoverFrames
import Engine.Proofs.Outbox.DispositionHistory

namespace Engine.V7.Contracts.Proofs.R9ADelivery

open Engine.V6 TimedFleet

private abbrev execAddr (id : SessionId) : NativeDrain.Addr := (.executionGrant, id)

private def execDisposition (s : RuleRunner.State) (issue : IssueId) (id : SessionId) :=
  (s.native.drain.rows issue).dispositions (execAddr id)

private def writesExecutionDisposition (event : RuleRunner.Event) (issue : IssueId) (id : SessionId) : Prop :=
  event = .drain (.cancel issue (execAddr id)) ∨ event = .drain (.complete issue (execAddr id)) ∨
    ∃ successor, event = .drain (.transfer issue (execAddr id) successor)

private theorem otherRow {s : NativeDrain.State} {updated issue : IssueId} {id : SessionId} {row : NativeDrain.Rows}
    (same : updated = issue → row.dispositions (execAddr id) = (s.rows issue).dispositions (execAddr id)) :
    ((s.setRows updated row).rows issue).dispositions (execAddr id) = (s.rows issue).dispositions (execAddr id) := by
  by_cases owns : issue = updated
  · subst issue
    simpa [NativeDrain.State.setRows] using same rfl
  · simp [NativeDrain.State.setRows, owns]

private theorem disposeOtherExecution {s : NativeDrain.State} {updated issue : IssueId} {id : SessionId}
    (addr : NativeDrain.Addr) (outcome : OpaqueModeDrain.Disposition)
    (apart : ¬ (updated = issue ∧ addr = execAddr id)) :
    ((s.setRows updated ((s.rows updated).dispose addr outcome)).rows issue).dispositions (execAddr id) =
      (s.rows issue).dispositions (execAddr id) := by
  apply otherRow
  intro same
  subst updated
  have distinct : execAddr id ≠ addr := fun h => apart ⟨rfl, h.symm⟩
  simp [NativeDrain.Rows.dispose, put, distinct]

private theorem typedDrainFrame {s t : NativeDrain.State} {f g : TimedFleet.State} {p event}
    (step : NativeDrain.Step s f p event t g) (issue : IssueId) (id : SessionId) :
    (t.rows issue).dispositions (execAddr id) = (s.rows issue).dispositions (execAddr id) ∨
    writesExecutionDisposition (.drain event) issue id := by
  cases step <;> try exact Or.inl rfl
  case authorizeStartCancellation => exact Or.inl (otherRow (fun h => by subst_vars; rfl))
  case cancelStart => exact Or.inl (disposeOtherExecution _ _ (by rintro ⟨_, h⟩; cases h))
  case cancel =>
    expose_names
    by_cases chosen : i = issue ∧ a = execAddr id
    · obtain ⟨rfl, rfl⟩ := chosen
      exact Or.inr (Or.inl rfl)
    · exact Or.inl (disposeOtherExecution _ _ chosen)
  case complete =>
    expose_names
    by_cases chosen : i = issue ∧ a = execAddr id
    · obtain ⟨rfl, rfl⟩ := chosen
      exact Or.inr (Or.inr (Or.inl rfl))
    · exact Or.inl (disposeOtherExecution _ _ chosen)
  case transfer =>
    expose_names
    by_cases chosen : i = issue ∧ a = execAddr id
    · obtain ⟨rfl, rfl⟩ := chosen
      exact Or.inr (Or.inr (Or.inr ⟨_, rfl⟩))
    · apply Or.inl
      apply otherRow
      intro owns
      subst i
      have distinct : execAddr id ≠ a := fun same => chosen ⟨rfl, same.symm⟩
      simp [NativeDrain.Rows.dispose, put, distinct]
  case finishSwitch => exact Or.inl (R9.handoverKeepsOtherDisposition _ _ _ _ _ _ _ (by intro _ h; cases h))
  case abortSwitch => exact Or.inl (R9.handoverKeepsOtherDisposition _ _ _ _ _ _ _ (by intro _ h; cases h))

private theorem fleetKeepsExecutionDisposition (s : RuleRunner.NativeState) (f g : TimedFleet.State)
    (event : TimedFleet.Event) (issue : IssueId) (id : SessionId) :
    ((s.captureFleet f event g).drain.rows issue).dispositions (execAddr id) =
      (s.drain.rows issue).dispositions (execAddr id) := by
  unfold RuleRunner.NativeState.captureFleet
  split <;> rfl

private theorem gapKeepsExecutionDisposition (s : RuleRunner.NativeState) (f g : TimedFleet.State)
    (event : GapControls.Event) (issue : IssueId) (id : SessionId) :
    ((s.captureGap f event g).drain.rows issue).dispositions (execAddr id) =
      (s.drain.rows issue).dispositions (execAddr id) := by
  cases config : s.limits <;> cases event <;>
    simp only [RuleRunner.NativeState.captureGap, config] <;>
    first | rfl | exact fleetKeepsExecutionDisposition _ _ _ _ _ _

private theorem attachedKeepsExecutionDisposition (s : RuleRunner.NativeState) (f : TimedFleet.State)
    (owner issue : IssueId) (mode : OpaqueModeDrain.State) (event : OpaqueModeDrain.Event) (id : SessionId) :
    ((s.afterAttachedMode f owner mode event).drain.rows issue).dispositions (execAddr id) =
      (s.drain.rows issue).dispositions (execAddr id) := by
  unfold RuleRunner.NativeState.afterAttachedMode
  split
  · unfold NativeDrain.State.followAttached
    split <;> exact R9.switchAttachedKeepsOtherDisposition _ _ _ _ _ _ _ (by intro _ h; cases h)
  · rfl

private theorem executionDispositionFrame {rules : Rules} {s t : RuleRunner.State} {p event}
    (step : RuleRunner.Step rules s p event t) (issue : IssueId) (id : SessionId) :
    execDisposition t issue id = execDisposition s issue id ∨ writesExecutionDisposition event issue id := by
  cases step <;> first
  | exact Or.inl rfl
  | exact Or.inl (fleetKeepsExecutionDisposition _ _ _ _ issue id)
  | exact Or.inl (gapKeepsExecutionDisposition _ _ _ _ issue id)
  | exact Or.inl (attachedKeepsExecutionDisposition _ _ _ _ _ _ id)
  | exact typedDrainFrame (by assumption) issue id
  | cases ‹RuleRunner.Ingress› <;> exact Or.inl rfl
  | unfold execDisposition RuleRunner.NativeState.recordReleaseEnd; split <;> exact Or.inl rfl

private theorem executionDispositionAt (r : Runner Original) (n : Nat) (issue : IssueId) (id : SessionId) :
    execDisposition (r.state (n + 1)) issue id = execDisposition (r.state n) issue id ∨
      writesExecutionDisposition (r.event n) issue id := by
  have valid := r.valid n
  cases sender : r.senderEvent n with
  | none => rw [sender] at valid; exact executionDispositionFrame valid.1 issue id
  | some action =>
    have same := ((r.senderMoveAt n action).mp sender).2.1
    exact Or.inl (congrArg (fun s => execDisposition s issue id) same)

/-- A recorded execution disposition first appeared on a real handler
for that execution address. Neither a start cancellation nor an admission
handover can supply the origin. -/
theorem executionDispositionHasExactOrigin (r : Runner Original) (start last : Nat) (issue : IssueId) (id : SessionId)
    (later : start ≤ last) (fresh : ((r.state start).native.drain.rows issue).dispositions (.executionGrant, id) = none)
    {outcome : OpaqueModeDrain.Disposition}
    (settled : ((r.state last).native.drain.rows issue).dispositions (.executionGrant, id) = some outcome) :
    ∃ m, start ≤ m ∧ m < last ∧ ((r.state m).native.drain.rows issue).dispositions (.executionGrant, id) = none ∧
      ((r.state (m + 1)).native.drain.rows issue).dispositions (.executionGrant, id) = some outcome ∧
      (r.event m = .drain (.cancel issue (.executionGrant, id)) ∨
        r.event m = .drain (.complete issue (.executionGrant, id)) ∨
        ∃ successor, r.event m = .drain (.transfer issue (.executionGrant, id) successor)) := by
  obtain ⟨k, rfl⟩ := Nat.exists_eq_add_of_le later
  clear later
  induction k with
  | zero => cases fresh.symm.trans settled
  | succ k ih =>
    cases prior : execDisposition (r.state (start + k)) issue id with
    | some other =>
      have same := Outbox.nativeDispositionPersists r (start + k) issue (execAddr id) other prior
        (start + k + 1) (Nat.le_succ _)
      have exactOutcome := Option.some.inj (same.symm.trans settled)
      subst other
      obtain ⟨m, lower, upper, absent, written, chosen⟩ := ih prior
      exact ⟨m, lower, by omega, absent, written, chosen⟩
    | none =>
      rcases executionDispositionAt r (start + k) issue id with unchanged | written
      · cases prior.symm.trans (unchanged.symm.trans settled)
      · exact ⟨start+k, by omega, by omega, prior, settled, written⟩

#print axioms executionDispositionHasExactOrigin

private theorem nativeExecutionActionNeedsDrain {s t : NativeDrain.State} {f g : TimedFleet.State} {p event}
    (step : NativeDrain.Step s f p event t g) :
    match event with
    | .cancel issue _ | .complete issue _ | .transfer issue _ _ => NativeDrain.InDrain s f issue
    | _ => True := by
  cases step <;> first | exact True.intro | assumption

/-- A mode fence can make an execution disposition eligible on a later
edge, but an active native interval cannot already dispose of the grant. -/
theorem noExecutionDispositionInActiveInterval (r : Runner Original) (start last : Nat)
    (issue : IssueId) (id : SessionId) (ordered : start ≤ last)
    (fresh : ((r.state start).native.drain.rows issue).dispositions (.executionGrant, id) = none)
    (active : ∀ m, start ≤ m → m < last →
      ((r.state m).native.drain.ledger (timed (r.state m)) issue).phase = .active .a2) :
    ((r.state last).native.drain.rows issue).dispositions (.executionGrant, id) = none := by
  cases recorded : ((r.state last).native.drain.rows issue).dispositions (.executionGrant, id) with
  | none => rfl
  | some outcome =>
    obtain ⟨m, later, earlier, _, _, chosen⟩ :=
      executionDispositionHasExactOrigin r start last issue id ordered fresh recorded
    have requires : NativeDrain.InDrain (r.state m).native.drain (timed (r.state m)) issue := by
      rcases chosen with ran | ran | ⟨_, ran⟩ <;>
        exact nativeExecutionActionNeedsDrain (r.nativeStepAt m _ ran (by intro _ h; cases h)).drainEffect
    obtain ⟨_, _, _, draining⟩ := requires
    cases (active m later earlier).symm.trans draining

#print axioms noExecutionDispositionInActiveInterval

end Engine.V7.Contracts.Proofs.R9ADelivery

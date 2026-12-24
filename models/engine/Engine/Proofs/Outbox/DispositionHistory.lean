import Engine.Contracts

namespace Engine.V7.Contracts.Proofs.Outbox

open Engine.V6 TimedFleet

private def KeepsDisposition (s t : NativeDrain.State) : Prop :=
  ∀ i addr d, (s.rows i).dispositions addr = some d → (t.rows i).dispositions addr = some d

private theorem afterFleetDispositions (s : RuleRunner.NativeState) (f g : TimedFleet.State) (e : TimedFleet.Event) :
    KeepsDisposition s.drain (s.captureFleet f e g).drain := by
  unfold RuleRunner.NativeState.captureFleet
  split <;> exact fun _ _ _ found => found

private theorem afterGapDispositions (s : RuleRunner.NativeState) (f g : TimedFleet.State) (e : GapControls.Event) :
    KeepsDisposition s.drain (s.captureGap f e g).drain := by
  cases config : s.limits with
  | none => simp only [RuleRunner.NativeState.captureGap, config]; exact fun _ _ _ found => found
  | some _ =>
    cases e <;> simp only [RuleRunner.NativeState.captureGap, config]
    all_goals first | exact (fun _ _ _ found => found) | exact afterFleetDispositions _ _ _ _

private theorem handoverDispositions (s : NativeDrain.State) (f : TimedFleet.State) (owner epoch : Nat) (target : OpaqueModeDrain.Mode) :
    KeepsDisposition s (s.handoverGrants f owner target epoch) := by
  intro i addr d saved
  by_cases owns : i = owner
  · subst i
    have stay : ¬ (addr = s.oldGrantAddr f owner addr.2 ∧ s.canHandoverGrant f owner epoch addr.2) := by
      intro tag
      have absent := tag.2.2.2.2.1
      rw [← tag.1, saved] at absent
      cases absent
    simpa [NativeDrain.State.handoverGrants, NativeDrain.State.setRows, stay] using saved
  · simpa [NativeDrain.State.handoverGrants, NativeDrain.State.setRows, owns] using saved

private theorem afterAttachedDispositions (s : RuleRunner.NativeState) (f : TimedFleet.State) (owner : Nat)
    (mode : OpaqueModeDrain.State) (e : OpaqueModeDrain.Event) : KeepsDisposition s.drain (s.afterAttachedMode f owner mode e).drain := by
  unfold RuleRunner.NativeState.afterAttachedMode
  split
  · unfold NativeDrain.State.followAttached
    have keeps : KeepsDisposition s.drain (s.drain.switchAttachedGrants f owner mode e) := by
      cases e <;> try exact fun _ _ _ found => found
      case finishSwitch => exact handoverDispositions _ _ _ _ _
      case abortSwitch =>
        unfold NativeDrain.State.switchAttachedGrants
        cases mode.phase <;> first | exact (fun _ _ _ found => found) | exact handoverDispositions _ _ _ _ _
    split <;> exact keeps
  · exact fun _ _ _ found => found

private theorem setRowsPreserves {s : NativeDrain.State} {i : Nat} {row : NativeDrain.Rows}
    (frame : ∀ addr d, (s.rows i).dispositions addr = some d → row.dispositions addr = some d) :
    KeepsDisposition s (s.setRows i row) := by
  intro j addr d found
  by_cases same : j = i
  · subst j
    simpa [NativeDrain.State.setRows] using frame addr d found
  · simpa [NativeDrain.State.setRows, same] using found

private theorem disposePreserves {s : NativeDrain.State} {i : Nat} {addr : NativeDrain.Addr}
    (fresh : (s.rows i).dispositions addr = none) (outcome : OpaqueModeDrain.Disposition) :
    ∀ saved d, (s.rows i).dispositions saved = some d → ((s.rows i).dispose addr outcome).dispositions saved = some d := by
  intro saved d found
  by_cases same : saved = addr
  · subst saved
    rw [fresh] at found
    cases found
  · simpa [NativeDrain.Rows.dispose, put, same] using found

private theorem nativeDispositions {s t : NativeDrain.State} {f g p e} (move : NativeDrain.Step s f p e t g) :
    KeepsDisposition s t := by
  cases move <;> try exact fun _ _ _ found => found
  case authorizeStartCancellation => exact setRowsPreserves (fun _ _ found => found)
  case cancelStart =>
    expose_names
    exact setRowsPreserves (disposePreserves openRow.1.2.2.1 _)
  case cancel =>
    expose_names
    exact setRowsPreserves (disposePreserves openRow.1.2.2.1 _)
  case complete =>
    expose_names
    exact setRowsPreserves (disposePreserves openRow.2.2.1 _)
  case transfer =>
    expose_names
    exact setRowsPreserves (disposePreserves openRow.1.2.2.1 _)
  all_goals exact handoverDispositions _ _ _ _ _

private theorem composedDispositions {rules s t p e} (move : RuleRunner.Step rules s p e t) :
    KeepsDisposition s.native.drain t.native.drain := by
  cases move <;> first
  | exact (fun _ _ _ found => found)
  | exact afterFleetDispositions _ _ _ _
  | exact afterGapDispositions _ _ _ _
  | exact afterAttachedDispositions _ _ _ _ _
  | exact nativeDispositions (by assumption)
  | cases ‹RuleRunner.Ingress› <;> exact (fun _ _ _ found => found)
  | unfold RuleRunner.NativeState.recordReleaseEnd; split <;> exact (fun _ _ _ found => found)

theorem nativeDispositionPersists {rules : Rules} (r : Runner rules) (n issue : Nat) (addr : NativeDrain.Addr)
    (d : OpaqueModeDrain.Disposition) (recorded : ((r.state n).native.drain.rows issue).dispositions addr = some d) :
    ∀ m ≥ n, ((r.state m).native.drain.rows issue).dispositions addr = some d := by
  intro m later
  obtain ⟨steps, rfl⟩ := Nat.exists_eq_add_of_le later
  clear later
  induction steps with
  | zero => exact recorded
  | succ k ih =>
    let j := n+k
    cases sender : r.senderEvent j with
    | some action =>
      change ((r.state (j+1)).native.drain.rows issue).dispositions addr = some d
      rw [((r.senderMoveAt j action).mp sender).2.1]
      exact ih
    | none =>
      have valid := r.valid j
      rw [sender] at valid
      exact composedDispositions valid.1 issue addr d ih

#print axioms nativeDispositionPersists

end Engine.V7.Contracts.Proofs.Outbox

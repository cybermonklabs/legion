import Engine.Proofs.R9.GrantHandoverFrames

namespace Engine.V7.Contracts.Proofs.R9

open Engine.V6 TimedFleet

private def KeepsEffects (s t : NativeDrain.State) : Prop :=
  ∀ i address effect, (s.rows i).effects address = some effect → (t.rows i).effects address = some effect

private theorem keepsEffects_refl (s : NativeDrain.State) : KeepsEffects s s := fun _ _ _ h => h

private theorem captureKeepsEffects {s : NativeDrain.State} {f t : TimedFleet.State} {e : TimedFleet.Event}
    (fresh : ∀ i a effect, NativeDrain.captureQueue s f t e i a = some effect → (s.rows i).effects a = none) :
    KeepsEffects s (s.afterFleet f e t) := by
  intro i a effect saved
  change (NativeDrain.captureQueue s f t e i a).orElse (fun _ => (s.rows i).effects a) = some effect
  cases queued : NativeDrain.captureQueue s f t e i a with
  | none => exact saved
  | some next =>
    have empty := fresh i a next queued
    rw [empty] at saved
    cases saved

private theorem captureFleetKeepsEffects {rules : Rules} {s : RuleRunner.State} {f e}
    (permits : rules.permitsDrainFleet s e f) :
    KeepsEffects s.native.drain (s.native.captureFleet s.fleet e f).drain := by
  unfold RuleRunner.NativeState.captureFleet
  unfold RuleRunner.Rules.permitsDrainFleet at permits
  cases cfg : s.native.limits with
  | none => exact keepsEffects_refl _
  | some limits =>
    have native : s.native.drain.permitsFleet s.fleet e f rules.mode := by
      simpa only [cfg] using permits
    exact captureKeepsEffects (fun i a effect q => (native.2.1 i a effect q).2.1)

private theorem captureGapKeepsEffects {rules : Rules} {s : RuleRunner.State} {f e}
    (permits : rules.permitsDrainGap s e f) :
    KeepsEffects s.native.drain (s.native.captureGap s.fleet e f).drain := by
  cases e with
  | fleet event =>
    cases cfg : s.native.limits with
    | none => simpa only [RuleRunner.NativeState.captureGap, cfg] using keepsEffects_refl s.native.drain
    | some limits =>
      have gate : rules.permitsDrainFleet s event f := by
        simpa only [RuleRunner.Rules.permitsDrainGap, RuleRunner.Rules.permitsDrainFleet, cfg] using permits
      simpa only [RuleRunner.NativeState.captureGap, cfg] using captureFleetKeepsEffects gate
  | _ => cases cfg : s.native.limits <;>
      simpa only [RuleRunner.NativeState.captureGap, RuleRunner.NativeState.afterFleet, cfg] using
        keepsEffects_refl s.native.drain

private theorem attachedKeepsEffects (s : RuleRunner.NativeState) (f : TimedFleet.State) (i : IssueId)
    (mode : OpaqueModeDrain.State) (e : OpaqueModeDrain.Event) :
    KeepsEffects s.drain (s.afterAttachedMode f i mode e).drain := by
  unfold RuleRunner.NativeState.afterAttachedMode
  split
  · unfold NativeDrain.State.followAttached
    split <;> exact fun j a effect known => switchAttachedKeepsEffect s.drain f i j mode e a effect known
  · exact keepsEffects_refl _

private theorem setRowsKeepsEffects (s : NativeDrain.State) (i : IssueId) (row : NativeDrain.Rows)
    (same : row.effects = (s.rows i).effects) : KeepsEffects s (s.setRows i row) := by
  intro j a effect saved
  by_cases atRow : j = i
  · subst j
    simpa [NativeDrain.State.setRows, same] using saved
  · simpa only [NativeDrain.State.setRows, ite_eq_right atRow] using saved

private theorem nativeDrainKeepsEffects {s t : NativeDrain.State} {f g p e}
    (move : NativeDrain.Step s f p e t g) : KeepsEffects s t := by
  cases move <;> first
  | exact keepsEffects_refl _
  | exact setRowsKeepsEffects _ _ _ rfl
  | expose_names
    exact captureKeepsEffects (fun i a effect q => (capture.queue i a effect q).2.1)
  | exact fun _ _ _ known => handoverKeepsEffect known

private theorem stepKeepsEffects {rules : Rules} {s t : RuleRunner.State} {p e}
    (step : RuleRunner.Step rules s p e t) : KeepsEffects s.native.drain t.native.drain := by
  cases step <;> first
  | exact keepsEffects_refl _
  | exact captureFleetKeepsEffects (by assumption)
  | exact captureGapKeepsEffects (by assumption)
  | exact attachedKeepsEffects _ _ _ _ _
  | expose_names
    cases event <;> exact keepsEffects_refl _
  | unfold RuleRunner.NativeState.recordReleaseEnd
    split <;> exact keepsEffects_refl _
  | exact nativeDrainKeepsEffects (by assumption)

/-- An actual queued effect's typed stamp survives every later composed edge,
including the cutover's dispositions and any transport traffic. -/
theorem queuedEffectPersists {rules : Rules} (r : Runner rules) (n : Nat) (i : IssueId)
    (addr : NativeDrain.Addr) (effect : OpaqueModeDrain.Effect)
    (saved : ((r.state n).native.drain.rows i).effects addr = some effect) :
    ∀ m ≥ n, ((r.state m).native.drain.rows i).effects addr = some effect := by
  have known (j : Nat) : ((r.state (n + j)).native.drain.rows i).effects addr = some effect := by
    induction j with
    | zero => exact saved
    | succ j before =>
      have valid := r.valid (n + j)
      cases taken : r.senderEvent (n + j) with
      | none =>
        rw [taken] at valid
        exact stepKeepsEffects valid.1 i addr effect before
      | some action =>
        have same := ((r.senderMoveAt (n + j) action).mp taken).2.1
        exact (congrArg (fun s : RuleRunner.State => (s.native.drain.rows i).effects addr) same).trans before
  intro m later
  obtain ⟨j, rfl⟩ := Nat.exists_eq_add_of_le later
  exact known j

#print axioms queuedEffectPersists

end Engine.V7.Contracts.Proofs.R9

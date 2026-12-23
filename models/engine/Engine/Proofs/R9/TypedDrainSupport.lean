import Engine.Proofs.Ownership.FiniteRows
import Engine.Contracts

namespace Engine.V7.Contracts.Proofs.R9

open Engine.V6 TimedFleet

private def Supported {κ α : Type} (rows : Table κ α) : Prop :=
  ∃ observed : List κ, ∀ key, rows key ≠ none → key ∈ observed

private theorem emptySupport {κ α : Type} : Supported (fun _ : κ => (none : Option α)) :=
  ⟨[], fun _ impossible => (impossible rfl).elim⟩

private theorem insertSupport {κ α : Type} [DecidableEq κ] {rows : Table κ α} (key : κ)
    (value : Option α) (prior : Supported rows) : Supported (put rows key value) := by
  obtain ⟨observed, facts⟩ := prior
  refine ⟨key :: observed, fun k stored => ?_⟩
  by_cases same : k = key
  · exact List.mem_cons.mpr (Or.inl same)
  · exact List.mem_cons.mpr (Or.inr (facts k (by simpa only [put, ite_eq_right same] using stored)))

private def PeripheralRows (f : TimedFleet.State) : Prop :=
  Supported f.fleet.engine.owed ∧ Supported f.refusalDuties

private theorem coreOwedSupported {s t : V7.State} {p e} (step : V7.Step s p e t)
    (old : Supported s.owed) : Supported t.owed := by
  cases step <;> first | exact old | exact insertSupport _ _ old

private theorem fleetOwedSupported {s t : Fleet.State} {p e} (step : Fleet.Step s p e t)
    (old : Supported s.engine.owed) : Supported t.engine.owed := by
  cases step <;> try exact old
  case engine => exact coreOwedSupported (by assumption) old
  case work => cases ‹WorkStep _ _ _ _› <;> first | exact old | contradiction
  case terminal => cases ‹TerminalStep _ _ _ _› <;> first | exact old | contradiction

private theorem postBaseRefusals {s : TimedFleet.State} {event : Fleet.Action} {next : Fleet.State}
    (old : Supported s.refusalDuties) : Supported (s.afterBase event next).refusalDuties := by
  unfold TimedFleet.State.afterBase
  split
  · exact insertSupport _ _ old
  · exact old

private theorem timedPeripheralRows {s t : TimedFleet.State} {p e} (step : TimedFleet.Step s p e t)
    (old : PeripheralRows s) : PeripheralRows t := by
  refine ⟨fleetOwedSupported (TimedFleet.projectsFleet step) old.1, ?_⟩
  cases step <;> first | exact old.2 | exact postBaseRefusals old.2

private theorem observedPeripheralRows {s t : TimedFleet.State} {e}
    (step : AdmissionControls.DispatchObservation s e t) (old : PeripheralRows s) : PeripheralRows t := by
  cases step <;> exact old

private theorem finalizationPeripheralRows {rules} {s t : NativeFinalization.State} {f next p e}
    (step : NativeFinalization.StepWith rules s f p e t next) (old : PeripheralRows f) : PeripheralRows next := by
  cases step <;> try exact old
  case observeOpen => unfold NativeFinalization.observeOpenFleet; split <;> exact old
  case record => unfold NativeFinalization.recordFleet; split <;> exact old

private theorem dutiesPeripheralRows {s t : NativeDuties.State} {f next zi zt p e}
    (move : NativeDuties.Step s f zi p e t next zt) (old : PeripheralRows f) : PeripheralRows next := by
  cases move <;> try exact old
  case delivery => expose_names; cases duty <;> exact old
  case finalized =>
    expose_names
    have recordedRows := finalizationPeripheralRows recorded old
    exact recordedRows

private theorem nativePeripheralRows {s t : RuleRunner.State} {p e} (step : RuleRunner.Step Original s p e t)
    (old : PeripheralRows s.fleet) : PeripheralRows t.fleet := by
  cases step <;> try exact old
  case fleet => exact timedPeripheralRows (Audit.originalStep (by assumption)) old
  case admission =>
    cases ‹AdmissionControls.MoveWith _ _ _ _ _› <;> first
      | exact timedPeripheralRows (by assumption) old
      | exact observedPeripheralRows (by assumption) old
      | (expose_names; cases mutant)
  case gap =>
    cases ‹GapControls.Step _ _ _ _ _› <;> first | exact old | exact timedPeripheralRows (by assumption) old
  case parent =>
    rcases ParentCapacityControls.originalMoves (by assumption) with move | ⟨_, observed⟩
    · exact timedPeripheralRows move old
    · exact observedPeripheralRows observed old
  case workerClock => expose_names; cases move <;> exact old
  case workerDueSource => expose_names; cases move <;> exact old
  case drain =>
    expose_names
    cases move <;> try solve | exact old | cases identified
    case cancelWorkerReservation => expose_names; cases successor <;> exact old
  case dutyInput =>
    expose_names
    cases move <;> first | exact old | exact dutiesPeripheralRows (by assumption) old
  case trainInput =>
    expose_names
    cases move <;> first | exact old | exact finalizationPeripheralRows (by assumption) old
  case duties => exact dutiesPeripheralRows (by assumption) old
  case finalization => exact finalizationPeripheralRows (by assumption) old
  case eligibility =>
    expose_names
    rcases applied with ⟨_, rfl⟩ | ⟨_, rfl⟩
    · exact timedPeripheralRows (Audit.originalStep publish) old
    · exact old
  case creditWrongDelivery => expose_names; simp [RuleRunner.Rules.creditsWrongDelivery] at fault

private theorem bootedPeripheralRows (r : Runner Original) (boot : Boots r) (n : Nat) :
    PeripheralRows (timed (r.state n)) := by
  induction n with
  | zero =>
    obtain ⟨⟨_, _, _, empty⟩, _⟩ := boot
    change PeripheralRows (r.state 0).fleet
    rw [empty]
    exact ⟨emptySupport, emptySupport⟩
  | succ n prior =>
    cases tag : r.senderEvent n with
    | none =>
      have valid := r.valid n
      rw [tag] at valid
      have move : RuleRunner.Step Original (r.state n) (r.owner n) (r.event n) (r.state (n + 1)) := by
        simpa only [Runner.policy, ite_self] using (valid.1 : RuleRunner.Step (r.policy n) _ _ _ _)
      exact nativePeripheralRows move prior
    | some action =>
      rw [((r.senderMoveAt n action).mp tag).2.1]
      exact prior

/-- The typed source scan at a fence sees only finitely many identities.
Work obligations use the shared boot-bounded row lemma; refusal and parent
identities are tracked from their actual writers here. -/
theorem finiteEligibleTypedDuties (r : Runner Original) (boot : Boots r) (n issue : Nat) :
    ∃ picked : List NativeDuties.Duty, ∀ duty debt,
      NativeDutyDrain.eligible (timed (r.state n)) issue duty = some debt → duty ∈ picked := by
  obtain ⟨bound, upper⟩ := Ownership.bootedBoundedObligations r boot n
  obtain ⟨⟨parentKeys, parents⟩, ⟨refusalIds, refusals⟩⟩ := bootedPeripheralRows r boot n
  refine ⟨((List.range bound).map .work ++ refusalIds.map .refusal) ++ parentKeys.map .parent, ?_⟩
  intro duty debt eligible
  have source := (NativeDutyDrain.eligibleSource eligible).1
  cases duty with
  | work id =>
    have below : id < bound := by
      apply Classical.byContradiction
      intro outside
      change ((world (r.state n)).dispatch.obligations id).map _ = some debt at source
      rw [upper id (Nat.le_of_not_gt outside)] at source
      cases source
    exact List.mem_append_left _ (List.mem_append_left _ (List.mem_map.mpr ⟨id, List.mem_range.mpr below, rfl⟩))
  | refusal id =>
    have recorded : (timed (r.state n)).refusalDuties id ≠ none := fun missing => by
      change ((timed (r.state n)).refusalDuties id).map _ = some debt at source
      rw [missing] at source
      cases source
    exact List.mem_append_left _ (List.mem_append_right _ (List.mem_map.mpr ⟨id, refusals id recorded, rfl⟩))
  | parent key =>
    have recorded : (fleet (r.state n)).engine.owed key ≠ none := fun missing => by
      change ((fleet (r.state n)).engine.owed key).map _ = some debt at source
      rw [missing] at source
      cases source
    exact List.mem_append_right _ (List.mem_map.mpr ⟨key, parents key recorded, rfl⟩)

#print axioms finiteEligibleTypedDuties

end Engine.V7.Contracts.Proofs.R9

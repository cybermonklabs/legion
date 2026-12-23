import Engine.Contracts
import Engine.NativeDrainControls

namespace Engine.V7.Contracts.Proofs.R9

open Engine.V6 TimedFleet OpaqueModeDrain

noncomputable section

private def key : EscalationKey := ⟨0, 0⟩
private def ticket : StartClock := ⟨key, .architect, 1⟩
private def row : Issue := { row := ⟨.in_progress, true, ⟨2, 0⟩⟩ }
private abbrev startAddr : NativeDrain.Addr := (.start, 3)
private abbrev readyAddr : NativeDrain.Addr := (.executionGrant, 3)
private abbrev grantAddr : NativeDrain.Addr := (.admissionGrant 0, 3)
private def startEffect : Effect := ⟨3, .start, .a2, 0⟩
private def sent (merge : OpaqueMerge.State) := RuleRunner.grantLaunchState merge 6

private def fenced (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := sent merge
  let f := NativeDrain.reflect s.fleet 0 row .a2 1
  { s with fleet := f, native := { s.native with
      drain := (s.native.drain.freezeWorkers s.fleet 0 1).setControl 0 { phase := .draining .a2 .a1, epoch := 1 }
      dutyDrain := Original.afterNativeDutyDrain s 0 f (.fence 0 .a1) } }

private theorem fenceAfterSend (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (sent merge) .dispatch (.drain (.fence 0 .a1)) (fenced merge) :=
  .drain _ rfl (.fence _ _ 0 row .a2 .a1 rfl (by intro h; cases h) rfl rfl rfl (by decide))
    (by intro i h; cases h) (Or.inr (Or.inr (by intro h; cases h))) trivial

private theorem noCompletionBeforeResult {s next : NativeDrain.State} {f after : TimedFleet.State} {p}
    (stored : (s.rows 0).effects startAddr = some startEffect) (noResult : f.results 3 = none)
    (step : NativeDrain.Step s f p (.complete 0 startAddr) next after) : False := by
  cases step
  expose_names
  have same := Option.some.inj (stored.symm.trans openRow.1)
  subst effect
  obtain ⟨_, _, _, _, _, _, result, _⟩ := settled rfl
  change f.results 3 = some _ at result
  rw [noResult] at result
  cases result

private theorem noPrematureCompletion (merge : OpaqueMerge.State) (next : RuleRunner.State) :
    ¬ RuleRunner.Step Original (fenced merge) .dispatch (.drain (.complete 0 startAddr)) next :=
  fun step => noCompletionBeforeResult rfl rfl step.drainEffect

private theorem noExecutionCancellationWhilePending {s next : NativeDrain.State} {f after : TimedFleet.State} {p}
    (pending : f.pending 3 ticket)
    (step : NativeDrain.Step s f p (.cancel 0 readyAddr) next after) : False := by
  cases step
  exact (show NativeDrain.NoLiveStart f 0 readyAddr from by assumption) (Or.inr rfl) ticket pending rfl

private theorem noPrematureExecutionCancellation (merge : OpaqueMerge.State) (next : RuleRunner.State) :
    ¬ RuleRunner.Step Original (fenced merge) .dispatch (.drain (.cancel 0 readyAddr)) next :=
  fun step => noExecutionCancellationWhilePending ⟨rfl, rfl, rfl⟩ step.drainEffect

private def fleetAfter (s : RuleRunner.State) (e : TimedFleet.Event) (f : TimedFleet.State) : RuleRunner.State :=
  { s with fleet := f, native := s.native.captureFleet s.fleet e f }

private def ticked (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := fenced merge
  fleetAfter s .tick { s.fleet with now := s.fleet.now + 1 }

private theorem tickInDrain (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (fenced merge) .daemon (.fleet .tick) (ticked merge) := by
  let s := fenced merge
  have normal : Original.allowsNormal s.native := by simp [RuleRunner.Rules.allowsNormal, show s.native.pendingInput = none from rfl]
  have guard : Original.permitsNativeFleet s .tick (ticked merge).fleet := ⟨normal, trivial⟩
  have drain : Original.permitsDrainFleet s .tick (ticked merge).fleet := by
    refine ⟨fun _ x found => ⟨x, found, rfl, rfl⟩, ?_, ?_⟩
    · rintro _ ⟨kind, _⟩ _ queued
      cases kind <;> cases queued
    · rintro _ ⟨kind, _⟩ committed
      cases kind <;> cases committed
  exact .fleet s (.native (.tick s.fleet)) (by intro _ h; cases h) rfl trivial (Or.inl rfl) guard drain

private def timedOut (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := ticked merge
  fleetAfter s (.timeout 3) { s.fleet with
    fleet := s.fleet.afterFailure 3 ticket .firstTurnTimedOut
    results := put s.fleet.results 3 (some (.timedOut s.fleet.now)) }

private theorem timeoutInDrain (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (ticked merge) .daemon (.fleet (.timeout 3)) (timedOut merge) := by
  let s := ticked merge
  have normal : Original.allowsNormal s.native := by simp [RuleRunner.Rules.allowsNormal, show s.native.pendingInput = none from rfl]
  have guard : Original.permitsNativeFleet s (.timeout 3) (timedOut merge).fleet :=
    ⟨normal, rfl, by rintro ⟨_, saved, _⟩; cases saved⟩
  have drain : Original.permitsDrainFleet s (.timeout 3) (timedOut merge).fleet := by
    refine ⟨fun _ x found => ⟨x, found, rfl, rfl⟩, ?_, ?_⟩
    · rintro _ ⟨kind, _⟩ _ queued
      cases kind <;> cases queued
    · rintro _ ⟨kind, _⟩ committed
      cases kind <;> cases committed
  exact .fleet s (.native (.timeout s.fleet 3 ticket ⟨rfl, rfl, rfl⟩ (Nat.le_refl 1)))
    (by intro _ h; cases h) rfl trivial (Or.inl rfl) guard drain

private def dispose (s : RuleRunner.State) (a : NativeDrain.Addr) (d : Disposition) : RuleRunner.State :=
  { s with native := { s.native with drain := s.native.drain.setRows 0 ((s.native.drain.rows 0).dispose a d) } }

private def startCompleted (merge : OpaqueMerge.State) := dispose (timedOut merge) startAddr .completed

private theorem completeSettledStart (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (timedOut merge) .dispatch (.drain (.complete 0 startAddr)) (startCompleted merge) :=
  .drain _ rfl (.complete _ _ 0 startAddr startEffect 0
    ⟨(by intro h; cases h), .a2, .a1, rfl⟩ ⟨rfl, rfl, rfl, by decide⟩ rfl (by change 0 < 1; decide)
    (fun _ => ⟨rfl, ticket, .timedOut 1, .ended, rfl, rfl, rfl, rfl, by decide, rfl⟩))
    (by intro i h; cases h) (Or.inr (Or.inl rfl)) trivial

private def readyCancelled (merge : OpaqueMerge.State) := dispose (startCompleted merge) readyAddr .cancelled

private theorem cancelUnconsumedGrant (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (startCompleted merge) .dispatch (.drain (.cancel 0 readyAddr)) (readyCancelled merge) :=
  .drain _ rfl (.cancel _ _ 0 readyAddr ⟨3, .executionGrant, .a2, 0⟩
    ⟨(by intro h; cases h), .a2, .a1, rfl⟩ ⟨⟨rfl, rfl, rfl, by decide⟩, rfl⟩
    (by intro _ actual pending; cases pending.2.1) (by intro generation h; cases h))
    (by intro i h; cases h) (Or.inr (Or.inl rfl)) trivial

private def covered (merge : OpaqueMerge.State) := dispose (readyCancelled merge) grantAddr .completed

private theorem completeAdmissionGrant (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (readyCancelled merge) .dispatch (.drain (.complete 0 grantAddr)) (covered merge) :=
  .drain _ rfl (.complete _ _ 0 grantAddr ⟨3, .admissionGrant 0, .a2, 0⟩ 0
    ⟨(by intro h; cases h), .a2, .a1, rfl⟩ ⟨rfl, rfl, rfl, by decide⟩ rfl (by change 0 < 1; decide))
    (by intro i h; cases h) (Or.inr (Or.inl rfl)) trivial

private theorem onlyThreeEffects (merge : OpaqueMerge.State) (a : NativeDrain.Addr) (e : Effect)
    (saved : ((covered merge).native.drain.rows 0).effects a = some e) :
    a = startAddr ∨ a = readyAddr ∨ a = grantAddr := by
  obtain ⟨kind, id⟩ := a
  cases kind <;> try cases saved
  case start =>
    rcases id with _ | _ | _ | _ | id <;> first | exact Or.inl rfl | cases saved
  case executionGrant =>
    rcases id with _ | _ | _ | _ | id <;> first | exact Or.inr (Or.inl rfl) | cases saved
  case admissionGrant generation =>
    rcases id with _ | _ | _ | _ | id <;> cases generation <;>
      first | exact Or.inr (Or.inr rfl) | cases saved

private theorem ordinaryCovered (merge : OpaqueMerge.State) :
    (covered merge).native.drain.coveredAtSwitch (covered merge).fleet 0 1 := by
  apply (covered merge).native.drain.coveredAtSwitchOfNoneHeld (workers := by intro w frozen; cases frozen)
  · intro a e saved
    rcases onlyThreeEffects merge a e saved with rfl | rfl | rfl
    · exact ⟨.completed, rfl⟩
    · exact ⟨.cancelled, rfl⟩
    · exact ⟨.completed, rfl⟩
  · intro id
    rintro ⟨res, held, identified, _, _, _, pending, _⟩
    change res ∈ [_] at held
    have sameRes := List.mem_singleton.mp held
    subst res
    change 3 = id at identified
    subst id
    cases pending

private def fencedRow : Issue := { row with modeEpoch := 1 }

private def switched (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := covered merge
  let f := NativeDrain.reflect s.fleet 0 fencedRow .a1 1
  { s with fleet := f, native := { s.native with
      drain := (s.native.drain.handoverGrants s.fleet 0 .a1 1).setControl 0 { phase := .active .a1, epoch := 1 }
      dutyDrain := Original.afterNativeDutyDrain s 0 f (.finishSwitch 0 1 .a1) } }

private theorem noTypedDebts (merge : OpaqueMerge.State) :
    let s := covered merge
    s.native.dutyDrain.covered s.fleet 0 .a2 0 := by
  constructor
  · intro duty _ incoming
    cases duty <;> cases incoming
  · intro _ _ incoming
    cases incoming

private theorem switchAfterResult (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (covered merge) .dispatch (.drain (.finishSwitch 0 1 .a1)) (switched merge) :=
  .drain _ rfl (.finishSwitch _ _ 0 fencedRow .a2 .a1 1 rfl
    (by intro h; cases h) rfl rfl rfl (ordinaryCovered merge))
    (by intro i h; cases h) (Or.inr (Or.inr (by intro h; cases h))) (Or.inr (Or.inr (noTypedDebts merge)))

/-- A send receipt cannot complete an unresolved start, and the separate
execution grant cannot be cancelled at that same fence. The real timeout
records the exact ticket result; Dispatch can then dispose and finish. -/
theorem onlySettledSentStartLetsDrainFinish (merge : OpaqueMerge.State) :
    ∃ s tick expired complete cancelled ready finish,
      RuleRunner.Path Original (RuleRunner.grantLaunchState merge 0) s ∧
      (timed s).pending 3 ticket ∧ (timed s).sent 3 = some () ∧
      (s.native.drain.rows 0).receipts startAddr = some 0 ∧
      (s.native.drain.rows 0).effects readyAddr = some ⟨3, .executionGrant, .a2, 0⟩ ∧
      (∀ next, ¬ RuleRunner.Step Original s .dispatch (.drain (.complete 0 startAddr)) next) ∧
      (∀ next, ¬ RuleRunner.Step Original s .dispatch (.drain (.cancel 0 readyAddr)) next) ∧
      RuleRunner.Step Original s .daemon (.fleet .tick) tick ∧
      RuleRunner.Step Original tick .daemon (.fleet (.timeout 3)) expired ∧
      (timed expired).results 3 = some (.timedOut 1) ∧
      RuleRunner.Step Original expired .dispatch (.drain (.complete 0 startAddr)) complete ∧
      RuleRunner.Step Original complete .dispatch (.drain (.cancel 0 readyAddr)) cancelled ∧
      RuleRunner.Step Original cancelled .dispatch (.drain (.complete 0 grantAddr)) ready ∧
      RuleRunner.Step Original ready .dispatch (.drain (.finishSwitch 0 1 .a1)) finish ∧
      (timed finish).results 3 = some (.timedOut 1) ∧
      (finish.native.drain.ledger (timed finish) 0).phase = .active .a1 := by
  have bootPath (n : Nat) (bound : n ≤ 6) :
      RuleRunner.Path Original (RuleRunner.grantLaunchState merge 0) (RuleRunner.grantLaunchState merge n) := by
    induction n with
    | zero => exact .initial
    | succ n previous => exact .next (previous (by omega)) (RuleRunner.grantLaunchStep merge n (by omega))
  exact ⟨_, _, _, _, _, _, _, (bootPath 6 (by decide)).next (fenceAfterSend merge),
    ⟨rfl, rfl, rfl⟩, rfl, rfl, rfl, noPrematureCompletion merge, noPrematureExecutionCancellation merge,
    tickInDrain merge, timeoutInDrain merge, rfl, completeSettledStart merge, cancelUnconsumedGrant merge,
    completeAdmissionGrant merge, switchAfterResult merge, rfl, rfl⟩

#print axioms onlySettledSentStartLetsDrainFinish

end

end Engine.V7.Contracts.Proofs.R9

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
private def sent (merge : OpaqueMerge.State) := RuleRunner.grantLaunchState merge 6

private noncomputable def fenced (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := sent merge
  let f := NativeDrain.reflect s.fleet 0 row .a2 1
  { s with fleet := f, native := { s.native with
      drain := (s.native.drain.freezeWorkers s.fleet 0 1).setControl 0 { phase := .draining .a2 .a1, epoch := 1 }
      dutyDrain := Original.afterNativeDutyDrain s 0 f (.fence 0 .a1) } }

private theorem fenceAfterSend (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (sent merge) .dispatch (.drain (.fence 0 .a1)) (fenced merge) :=
  .drain _ rfl (.fence _ _ 0 row .a2 .a1 rfl (by intro h; cases h) rfl rfl rfl (by decide))
    (by intro i h; cases h) (Or.inr (Or.inr (by intro h; cases h))) trivial

private def dispose (s : RuleRunner.State) (a : NativeDrain.Addr) (d : Disposition) : RuleRunner.State :=
  { s with native := { s.native with drain := s.native.drain.setRows 0 ((s.native.drain.rows 0).dispose a d) } }

private theorem completeLaunch (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (fenced merge) .dispatch (.drain (.complete 0 startAddr))
      (dispose (fenced merge) startAddr .completed) :=
  .drain _ rfl (.complete _ _ 0 startAddr ⟨3, .start, .a2, 0⟩ 0
    ⟨by intro h; cases h, .a2, .a1, rfl⟩ ⟨rfl, rfl, rfl, by decide⟩ rfl (Nat.zero_lt_succ 0))
    (by intro i h; cases h) (Or.inr (Or.inl rfl)) trivial

private def startCompleted (merge : OpaqueMerge.State) := dispose (fenced merge) startAddr .completed

private theorem cancelUnconsumedGrant (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (startCompleted merge) .dispatch (.drain (.cancel 0 readyAddr))
      (dispose (startCompleted merge) readyAddr .cancelled) :=
  .drain _ rfl (.cancel _ _ 0 readyAddr ⟨3, .executionGrant, .a2, 0⟩
    ⟨by intro h; cases h, .a2, .a1, rfl⟩ ⟨⟨rfl, rfl, rfl, by decide⟩, rfl⟩
    (by intro h; cases h) (by intro generation h; cases h))
    (by intro i h; cases h) (Or.inr (Or.inl rfl)) trivial

private def readyCancelled (merge : OpaqueMerge.State) := dispose (startCompleted merge) readyAddr .cancelled

private theorem completeAdmissionGrant (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (readyCancelled merge) .dispatch (.drain (.complete 0 grantAddr))
      (dispose (readyCancelled merge) grantAddr .completed) :=
  .drain _ rfl (.complete _ _ 0 grantAddr ⟨3, .admissionGrant 0, .a2, 0⟩ 0
    ⟨by intro h; cases h, .a2, .a1, rfl⟩ ⟨rfl, rfl, rfl, by decide⟩ rfl (Nat.zero_lt_succ 0))
    (by intro i h; cases h) (Or.inr (Or.inl rfl)) trivial

/-- An original path from empty boot records the start's disposition as
completed even though the exact sent architect ticket still awaits a result.
The separate unconsumed execution grant is cancelled by its own handler. -/
theorem sentStartCompletesWithNoTicketResult (merge : OpaqueMerge.State) :
    ∃ s t, RuleRunner.Path Original (RuleRunner.grantLaunchState merge 0) s ∧
      RuleRunner.Step Original s .dispatch (.drain (.complete 0 startAddr)) t ∧
      (s.native.drain.rows 0).receipts startAddr = some 0 ∧
      (t.native.drain.rows 0).dispositions startAddr = some .completed ∧
      (timed s).pending 3 ticket ∧ (timed t).pending 3 ticket ∧ (timed t).sent 3 = some () ∧
      ∃ u v, RuleRunner.Step Original t .dispatch (.drain (.cancel 0 readyAddr)) u ∧
        RuleRunner.Step Original u .dispatch (.drain (.complete 0 grantAddr)) v ∧
        (timed v).pending 3 ticket := by
  have bootPath (n : Nat) (bound : n ≤ 6) :
      RuleRunner.Path Original (RuleRunner.grantLaunchState merge 0) (RuleRunner.grantLaunchState merge n) := by
    induction n with
    | zero => exact .initial
    | succ n previous => exact .next (previous (by omega)) (RuleRunner.grantLaunchStep merge n (by omega))
  exact ⟨_, _, (bootPath 6 (by decide)).next (fenceAfterSend merge), completeLaunch merge, rfl, rfl,
    ⟨rfl, rfl, rfl⟩, ⟨rfl, rfl, rfl⟩, rfl, _, _, cancelUnconsumedGrant merge, completeAdmissionGrant merge,
    ⟨rfl, rfl, rfl⟩⟩

#print axioms sentStartCompletesWithNoTicketResult

private def covered (merge : OpaqueMerge.State) := dispose (readyCancelled merge) grantAddr .completed

private theorem onlyThreeEffects (merge : OpaqueMerge.State) (a : NativeDrain.Addr) (e : Effect)
    (saved : ((covered merge).native.drain.rows 0).effects a = some e) :
    a = startAddr ∨ a = readyAddr ∨ a = grantAddr := by
  obtain ⟨kind, id⟩ := a
  cases kind <;> try cases saved
  case start =>
    by_cases h : id = 3
    · exact Or.inl (by subst id; rfl)
    · change (if decide (3 = id ∧ _) && _ then _ else none) = some e at saved
      simp [Ne.symm h] at saved
  case executionGrant =>
    by_cases h : id = 3
    · exact Or.inr (Or.inl (by subst id; rfl))
    · change (if id = 3 then _ else none) = some e at saved
      simp [h] at saved
  case admissionGrant generation =>
    by_cases h : id = 3
    · subst id
      by_cases epoch : generation = 0
      · exact Or.inr (Or.inr (by subst generation; rfl))
      · change (if decide (0 = generation) then _ else none) = some e at saved
        simp [Ne.symm epoch] at saved
    · change (if decide (3 = id ∧ _) && _ && _ then _ else none) = some e at saved
      simp [Ne.symm h] at saved

private theorem ordinaryCovered (merge : OpaqueMerge.State) :
    (covered merge).native.drain.coveredAtSwitch (covered merge).fleet 0 1 := by
  let s := covered merge
  apply s.native.drain.coveredAtSwitchOfNoneHeld
  · intro a e saved
    rcases onlyThreeEffects merge a e saved with rfl | rfl | rfl
    · exact ⟨.completed, rfl⟩
    · exact ⟨.cancelled, rfl⟩
    · exact ⟨.completed, rfl⟩
  · intro id
    rintro ⟨res, held, identified, _, _, _, pending, _⟩
    have unique : ∀ res ∈ (fleet s).occupied, res.id = 3 := by
      intro candidate members
      simp only [List.mem_cons, List.not_mem_nil, or_false] at members
      subst candidate
      rfl
    have same := (unique res held).symm.trans identified
    subst id
    cases pending
  · intro w frozen
    cases frozen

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

private theorem switchWhileTicketPending (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (covered merge) .dispatch (.drain (.finishSwitch 0 1 .a1)) (switched merge) :=
  .drain _ rfl (.finishSwitch _ _ 0 fencedRow .a2 .a1 1 rfl
    (by intro h; cases h) rfl rfl rfl (ordinaryCovered merge))
    (by intro i h; cases h) (Or.inr (Or.inr (by intro h; cases h))) (Or.inr (Or.inr (noTypedDebts merge)))

/-- Dispatch finishes a covered mode switch without a result for the
exact sent ticket. No execution grant receipt was used to pass coverage. -/
theorem sentStartCanCrossFinishStillPending (merge : OpaqueMerge.State) :
    ∃ s t, RuleRunner.Path Original (RuleRunner.grantLaunchState merge 0) s ∧
      RuleRunner.Step Original s .dispatch (.drain (.finishSwitch 0 1 .a1)) t ∧
      (s.native.drain.rows 0).dispositions startAddr = some .completed ∧
      (s.native.drain.rows 0).dispositions readyAddr = some .cancelled ∧
      (timed s).pending 3 ticket ∧ (timed t).pending 3 ticket ∧ (timed t).sent 3 = some () := by
  have bootPath (n : Nat) (bound : n ≤ 6) :
      RuleRunner.Path Original (RuleRunner.grantLaunchState merge 0) (RuleRunner.grantLaunchState merge n) := by
    induction n with
    | zero => exact .initial
    | succ n previous => exact .next (previous (by omega)) (RuleRunner.grantLaunchStep merge n (by omega))
  exact ⟨_, _, ((((bootPath 6 (by decide)).next (fenceAfterSend merge)).next
    (completeLaunch merge)).next (cancelUnconsumedGrant merge)).next (completeAdmissionGrant merge),
    switchWhileTicketPending merge, rfl, rfl, ⟨rfl, rfl, rfl⟩, ⟨rfl, rfl, rfl⟩, rfl⟩

#print axioms sentStartCanCrossFinishStillPending

private def legacyRow : Issue := { fencedRow with stepless := false }

private def reverseFenced (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := switched merge
  let f := NativeDrain.reflect s.fleet 0 legacyRow .a1 2
  { s with fleet := f, native := { s.native with
      drain := (s.native.drain.freezeWorkers s.fleet 0 2).setControl 0 { phase := .draining .a1 .a2, epoch := 2 }
      dutyDrain := Original.afterNativeDutyDrain s 0 f (.fence 0 .a2) } }

private theorem reverseWhilePending (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (switched merge) .dispatch (.drain (.fence 0 .a2)) (reverseFenced merge) :=
  .drain _ rfl (.fence _ _ 0 legacyRow .a1 .a2 rfl (by intro h; cases h) rfl rfl rfl (by decide))
    (by intro i h; cases h) (Or.inr (Or.inr (by intro h; cases h))) trivial

private def fleetAfter (s : RuleRunner.State) (e : TimedFleet.Event) (f : TimedFleet.State) : RuleRunner.State :=
  { s with fleet := f, native := s.native.captureFleet s.fleet e f }

private def ticked (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := reverseFenced merge
  fleetAfter s .tick { s.fleet with now := s.fleet.now + 1 }

private theorem tickInReverseDrain (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (reverseFenced merge) .daemon (.fleet .tick) (ticked merge) := by
  let s := reverseFenced merge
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

private theorem timeoutInReverseDrain (merge : OpaqueMerge.State) :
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
  exact .fleet s (.native (.timeout s.fleet 3 ticket ⟨rfl, rfl, rfl⟩ (by decide)))
    (by intro _ h; cases h) rfl trivial (Or.inl rfl) guard drain

/-- The completed start's ticket can time out in the next, reverse drain.
The first switch and reverse fence neither connect nor settle it. -/
theorem completedSentStartTimesOutInReverseDrain (merge : OpaqueMerge.State) :
    ∃ s t u v w, RuleRunner.Path Original (RuleRunner.grantLaunchState merge 0) s ∧
      RuleRunner.Step Original s .dispatch (.drain (.finishSwitch 0 1 .a1)) t ∧
      RuleRunner.Step Original t .dispatch (.drain (.fence 0 .a2)) u ∧
      RuleRunner.Step Original u .daemon (.fleet .tick) v ∧
      RuleRunner.Step Original v .daemon (.fleet (.timeout 3)) w ∧
      (s.native.drain.rows 0).dispositions startAddr = some .completed ∧
      (s.native.drain.rows 0).dispositions readyAddr = some .cancelled ∧
      IssueDrainPhase v 0 .a1 .a2 ∧ IssueDrainPhase w 0 .a1 .a2 ∧
      (timed v).pending 3 ticket ∧ (timed v).sent 3 = some () ∧
      (timed w).results 3 = some (.timedOut (timed v).now) := by
  have bootPath (n : Nat) (bound : n ≤ 6) :
      RuleRunner.Path Original (RuleRunner.grantLaunchState merge 0) (RuleRunner.grantLaunchState merge n) := by
    induction n with
    | zero => exact .initial
    | succ n previous => exact .next (previous (by omega)) (RuleRunner.grantLaunchStep merge n (by omega))
  exact ⟨_, _, _, _, _, ((((bootPath 6 (by decide)).next (fenceAfterSend merge)).next
    (completeLaunch merge)).next (cancelUnconsumedGrant merge)).next (completeAdmissionGrant merge),
    switchWhileTicketPending merge, reverseWhilePending merge, tickInReverseDrain merge, timeoutInReverseDrain merge,
    rfl, rfl, rfl, rfl, ⟨rfl, rfl, rfl⟩, rfl, rfl⟩

#print axioms completedSentStartTimesOutInReverseDrain

end

end Engine.V7.Contracts.Proofs.R9

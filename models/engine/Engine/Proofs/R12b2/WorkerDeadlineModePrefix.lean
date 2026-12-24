import Engine.Proofs.R12b2.WorkerLaunch
import Engine.Proofs.R12b2.WorkerDeadlineRetire

namespace Engine.V7.Proofs.R12b2.WorkerDeadlineModePrefix

open Engine.V6 Contracts TimedFleet FairContinuation
open Contracts.Proofs.R12b2
open OpaqueModeDrain (Effect)

private def key : EscalationKey := ⟨0, 0⟩
private def row : Issue := { row := ⟨.in_progress, true, ⟨2, 0⟩⟩ }
private def worker : Attempt := ⟨key, .worker, .running⟩

private def spent (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := (WorkerLaunch.runningPrefix merge).state 16
  let t := { s.fleet with now := s.fleet.now + 1 }
  { s with fleet := t, native := s.native.captureFleet s.fleet .tick t }

private theorem spend (merge : OpaqueMerge.State) :
    RuleRunner.Step Original ((WorkerLaunch.runningPrefix merge).state 16) .daemon (.fleet .tick) (spent merge) := by
  let s := (WorkerLaunch.runningPrefix merge).state 16
  let t := (spent merge).fleet
  have drain : Original.permitsDrainFleet s .tick t := by
    refine ⟨fun _ x found => ⟨x, found, rfl, rfl⟩, ?_, ?_⟩
    · rintro _ ⟨kind, _⟩ _ no; cases kind <;> cases no
    · rintro _ ⟨kind, _⟩ no; cases kind <;> cases no
  exact .fleet s (.native (.tick _)) (by intro _ h; cases h) rfl trivial (Or.inl rfl) ⟨trivial, trivial⟩ drain

private def spentPrefix (merge : OpaqueMerge.State) : Prefix Original 17 :=
  appendNative (WorkerLaunch.runningPrefix merge) .daemon (.fleet .tick) (spent merge)
    (spend merge) (Or.inr (Or.inl trivial))

private noncomputable def afterDrain (s : RuleRunner.State) (e : NativeDrain.Event)
    (next : NativeDrain.State) (f : TimedFleet.State) : RuleRunner.State :=
  { s with
    fleet := f
    native := { s.native with drain := next, dutyDrain := Original.afterNativeDutyDrain s 0 f e }
    gap := s.gap.map fun cursor => { cursor with published := cursor.published + 1 } }

private noncomputable def fenced (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := spent merge
  let d := (s.native.drain.freezeWorkers s.fleet 0 1).setControl 0 { phase := .draining .a2 .a1, epoch := 1 }
  afterDrain s (.fence 0 .a1) d (NativeDrain.reflect s.fleet 0 row .a2 1)

private theorem fence (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (spent merge) .dispatch (.drain (.fence 0 .a1)) (fenced merge) := by
  let s := spent merge
  have move := NativeDrain.Step.fence s.native.drain s.fleet 0 row .a2 .a1 rfl
    (by decide : OpaqueModeDrain.Process.running ≠ .crashed) rfl rfl rfl (by decide)
  exact .drain s rfl move (by intro _ h; cases h)
    (Or.inr (Or.inr (by decide : (none : Option IssueId) ≠ some 0))) trivial

private noncomputable def completed (s : RuleRunner.State) (addr : NativeDrain.Addr) : RuleRunner.State :=
  let d := s.native.drain.setRows 0 ((s.native.drain.rows 0).dispose addr .completed)
  afterDrain s (.complete 0 addr) d s.fleet

private theorem complete (s : RuleRunner.State) (a : NativeDrain.Addr) (effect : Effect)
    (inDrain : NativeDrain.InDrain s.native.drain s.fleet 0)
    (openRow : NativeDrain.Open s.native.drain 0 a effect)
    (stamp : (s.native.drain.rows 0).receipts a = some 0)
    (older : 0 < (s.native.drain.ledger s.fleet 0).epoch)
    (settled : s.native.drain.mayCompleteStart s.fleet 0 effect 0)
    (unattached : s.modeIssue = none) :
    RuleRunner.Step Original s .dispatch (.drain (.complete 0 a)) (completed s a) :=
  .drain _ rfl (.complete _ _ 0 a effect 0 inDrain openRow stamp older settled)
    (by intro _ h; rw [unattached] at h; cases h) (Or.inr (Or.inl rfl)) trivial

private noncomputable def addressed (merge : OpaqueMerge.State) (n : Nat) : RuleRunner.State :=
  let s0 := fenced merge
  let s1 := completed s0 (.admissionGrant 0, 3)
  let s2 := completed s1 (.start, 3)
  let s3 := completed s2 (.executionGrant, 3)
  let s4 := completed s3 (.workDecision, 9)
  let s5 := completed s4 (.start, 7)
  match n with
  | 0 => s0
  | 1 => s1
  | 2 => s2
  | 3 => s3
  | 4 => s4
  | 5 => s5
  | _ => completed s5 (.executionGrant, 7)

private theorem architectStartSettled (merge : OpaqueMerge.State) :
    let s := addressed merge 1
    s.native.drain.mayCompleteStart s.fleet 0 ⟨3, .start, .a2, 0⟩ 0 := by
  dsimp only
  intro _
  exact ⟨rfl, ⟨key, .architect, 1⟩, .running 0, .running, rfl, rfl, rfl, rfl, (by decide), rfl⟩

private theorem workerStartSettled (merge : OpaqueMerge.State) :
    let s := addressed merge 4
    s.native.drain.mayCompleteStart s.fleet 0 ⟨7, .start, .a2, 0⟩ 0 := by
  dsimp only
  intro _
  exact ⟨rfl, ⟨key, .worker, 1⟩, .running 0, .running, rfl, rfl, rfl, rfl, (by decide), rfl⟩

private noncomputable def drainedPrefix (merge : OpaqueMerge.State) : Prefix Original 24 :=
  let p18 := appendNative (spentPrefix merge) .dispatch (.drain (.fence 0 .a1)) (addressed merge 0)
    (fence merge) (by exact Or.inr (Or.inl True.intro))
  let p19 := appendNative p18 .dispatch (.drain (.complete 0 (.admissionGrant 0, 3))) (addressed merge 1)
    (complete (addressed merge 0) _ ⟨3, .admissionGrant 0, .a2, 0⟩
      ⟨(by decide : OpaqueModeDrain.Process.running ≠ .crashed), .a2, .a1, rfl⟩
      ⟨rfl, rfl, rfl, by decide⟩ rfl (Nat.lt_succ_self 0)
      (by intro h; cases h) rfl) (by exact Or.inr (Or.inl True.intro))
  let p20 := appendNative p19 .dispatch (.drain (.complete 0 (.start, 3))) (addressed merge 2)
    (complete (addressed merge 1) _ ⟨3, .start, .a2, 0⟩
      ⟨(by decide : OpaqueModeDrain.Process.running ≠ .crashed), .a2, .a1, rfl⟩
      ⟨rfl, rfl, rfl, by decide⟩ rfl (Nat.lt_succ_self 0)
      (architectStartSettled merge) rfl) (by exact Or.inr (Or.inl True.intro))
  let p21 := appendNative p20 .dispatch (.drain (.complete 0 (.executionGrant, 3))) (addressed merge 3)
    (complete (addressed merge 2) _ ⟨3, .executionGrant, .a2, 0⟩
      ⟨(by decide : OpaqueModeDrain.Process.running ≠ .crashed), .a2, .a1, rfl⟩
      ⟨rfl, rfl, rfl, by decide⟩ rfl (Nat.lt_succ_self 0)
      (by intro h; cases h) rfl) (by exact Or.inr (Or.inl True.intro))
  let p22 := appendNative p21 .dispatch (.drain (.complete 0 (.workDecision, 9))) (addressed merge 4)
    (complete (addressed merge 3) _ ⟨9, .workDecision, .a2, 0⟩
      ⟨(by decide : OpaqueModeDrain.Process.running ≠ .crashed), .a2, .a1, rfl⟩
      ⟨rfl, rfl, rfl, by decide⟩ rfl (Nat.lt_succ_self 0)
      (by intro h; cases h) rfl) (by exact Or.inr (Or.inl True.intro))
  let p23 := appendNative p22 .dispatch (.drain (.complete 0 (.start, 7))) (addressed merge 5)
    (complete (addressed merge 4) _ ⟨7, .start, .a2, 0⟩
      ⟨(by decide : OpaqueModeDrain.Process.running ≠ .crashed), .a2, .a1, rfl⟩
      ⟨rfl, rfl, rfl, by decide⟩ rfl (Nat.lt_succ_self 0)
      (workerStartSettled merge) rfl) (by exact Or.inr (Or.inl True.intro))
  appendNative p23 .dispatch (.drain (.complete 0 (.executionGrant, 7))) (addressed merge 6)
    (complete (addressed merge 5) _ ⟨7, .executionGrant, .a2, 0⟩
      ⟨(by decide : OpaqueModeDrain.Process.running ≠ .crashed), .a2, .a1, rfl⟩
      ⟨rfl, rfl, rfl, by decide⟩ rfl (Nat.lt_succ_self 0)
      (by intro h; cases h) rfl) (by exact Or.inr (Or.inl True.intro))

/-- The exact worker has filled its budget before the fence. All six
old-epoch effect receipts have a concrete disposition. -/
theorem spentAtFence (merge : OpaqueMerge.State) :
    let p := drainedPrefix merge
    (world (p.state 17)).daemon.attempts 7 = some worker ∧
    (p.state 17).native.spent 7 = 1 ∧
    (p.state 17).native.limits = some {} ∧
    ((p.state 24).native.drain.rows 0).dispositions (.start, 7) = some .completed :=
  ⟨rfl, rfl, rfl, rfl⟩

private theorem noneHeld (merge : OpaqueMerge.State) (id : Nat) :
    ¬ NativeDrain.HeldPendingGrant (addressed merge 6).fleet 0 id := by
  rintro ⟨res, listed, rfl, _, _, _, unanswered, _⟩
  have eq : res = (⟨3, key, ⟨1, 0⟩, .needsGrant⟩ : Admission.Reservation) :=
    List.eq_of_mem_singleton listed
  subst res
  cases unanswered

private theorem emptyCut (merge : OpaqueMerge.State) :
    let s := addressed merge 6
    s.native.dutyDrain.covered s.fleet 0 .a2 0 := by
  let before := spent merge
  refine ⟨?_, ?_⟩
  · intro duty debt recorded
    have frozen : (addressed merge 6).native.dutyDrain.growingCuts (0, 0) = none := rfl
    rw [NativeDutyDrain.State.frozenCut frozen] at recorded
    change (NativeDutyDrain.eligible before.fleet 0 duty).orElse (fun _ => none) = some debt at recorded
    have found : NativeDutyDrain.eligible before.fleet 0 duty = some debt := by
      cases eq : NativeDutyDrain.eligible before.fleet 0 duty with
      | none => rw [eq] at recorded; cases recorded
      | some _ => rw [eq] at recorded; exact recorded
    have opened := (NativeDutyDrain.eligibleSource found).2.2.2
    cases duty with
    | work id =>
      obtain ⟨d, hit, _, undecided⟩ := opened
      by_cases nine : id = 9
      · subst id; cases undecided
      · change put (fun _ => none) 9 (some (⟨key, 0, 1⟩ : OwedRecord)) id = some d at hit
        simp [put, nine] at hit
    | refusal _ => obtain ⟨_, found, _, _⟩ := opened; cases found
    | parent _ => obtain ⟨_, _, ⟨_, found⟩, _, _⟩ := opened; cases found
  · intro _ _ proposed
    cases proposed

private theorem andTrueLeft {a b : Bool} (both : a && b = true) : a = true := by
  cases a <;> cases b <;> cases both <;> rfl

private theorem allEffectsDisposed (merge : OpaqueMerge.State) :
    ((addressed merge 6).native.drain.ledger (addressed merge 6).fleet 0).covered := by
  intro addr effect found
  obtain ⟨kind, id⟩ := addr
  cases kind <;> try cases found
  case start =>
    by_cases three : id = 3
    · subst id; exact ⟨.completed, rfl⟩
    by_cases seven : id = 7
    · subst id; exact ⟨.completed, rfl⟩
    have notThree : (3 : Nat) ≠ id := Ne.symm three
    have notSeven : (7 : Nat) ≠ id := Ne.symm seven
    let w := ((WorkerLaunch.runningPrefix merge).state 12).fleet
    let a := ((WorkerLaunch.runningPrefix merge).state 4).fleet
    change ((if decide (7 = id ∧ key.issue = 0 ∧ w.starts id = none) && _ then _ else none).orElse fun _ =>
      (if decide (3 = id ∧ key.issue = 0 ∧ a.starts id = none) && _ then _ else none).orElse
        fun _ => none) = some effect at found
    split at found
    · rename_i guard
      exact (notSeven (of_decide_eq_true (andTrueLeft guard)).1).elim
    · change ((if decide (3 = id ∧ key.issue = 0 ∧ a.starts id = none) && _ then _ else none).orElse
        fun _ => none) = some effect at found
      split at found
      · rename_i guard
        exact (notThree (of_decide_eq_true (andTrueLeft guard)).1).elim
      · cases found
  case executionGrant =>
    by_cases three : id = 3
    · subst id; exact ⟨.completed, rfl⟩
    by_cases seven : id = 7
    · subst id; exact ⟨.completed, rfl⟩
    change ((if id = 7 then _ else none).orElse fun _ =>
      (if id = 3 then _ else none).orElse fun _ => none) = some effect at found
    rw [ite_eq_right seven] at found
    change ((if id = 3 then _ else none).orElse fun _ => none) = some effect at found
    rw [ite_eq_right three] at found
    cases found
  case admissionGrant generation =>
    by_cases three : id = 3
    · subst id
      by_cases atZero : generation = 0
      · subst generation; exact ⟨.completed, rfl⟩
      · change ((if decide ((0 : Nat) = generation) then _ else none).orElse fun _ => none) = some effect at found
        rw [decide_eq_false (Ne.symm atZero)] at found
        cases found
    · let a := ((WorkerLaunch.runningPrefix merge).state 2).fleet
      change ((if decide (3 = id ∧ a.fleet.grants id = none) && _ && _ then _ else none).orElse
        fun _ => none) = some effect at found
      split at found
      · rename_i guard
        exact (three (of_decide_eq_true (andTrueLeft (andTrueLeft guard))).1.symm).elim
      · cases found
  case workDecision =>
    by_cases nine : id = 9
    · subst id; exact ⟨.completed, rfl⟩
    let a := (WorkerLaunch.runningPrefix merge).state 9
    change ((if decide (9 = id ∧ (world a).agents.decisions id = none) && _ then _ else none).orElse
      fun _ => none) = some effect at found
    split at found
    · rename_i guard
      exact (nine (of_decide_eq_true (andTrueLeft guard)).1.symm).elim
    · cases found

private noncomputable def aborted (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := addressed merge 6
  let d := s.native.drain.setControl 0 { phase := .active .a2, epoch := 2 }
  afterDrain s (.abortSwitch 0 1) d (NativeDrain.reflect s.fleet 0 { row with modeEpoch := 1 } .a2 2)

private theorem abortStep (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (addressed merge 6) .dispatch (.drain (.abortSwitch 0 1)) (aborted merge) := by
  let s := addressed merge 6
  have cover := NativeDrain.State.coveredAtSwitchOfNoneHeld s.native.drain s.fleet 0 2
    (allEffectsDisposed merge) (noneHeld merge) (by intro _ absent; cases absent)
  have native := NativeDrain.Step.abortSwitch s.native.drain s.fleet 0 { row with modeEpoch := 1 } .a2 .a1 1
    rfl (by decide : OpaqueModeDrain.Process.running ≠ .crashed) rfl rfl rfl cover
  rw [NativeDrain.State.handoverGrantsNoneHeld _ _ _ _ _ (noneHeld merge)] at native
  exact .drain _ rfl native (by intro _ h; cases h)
    (Or.inr (Or.inr (by decide : (none : Option IssueId) ≠ some 0)))
    (Or.inr (Or.inr (emptyCut merge)))

private theorem retireStep (merge : OpaqueMerge.State) :
    let s := aborted merge
    RuleRunner.Step Original s .daemon (.retireOlder 7)
      { s with fleet := NativeTiming.retireOlder s.fleet 7 worker } := by
  let s := aborted merge
  have stale : s.staleNativeIncumbent 7 worker := by
    exact ⟨rfl, rfl, ⟨{ row with modeEpoch := 2 }, rfl, rfl, rfl, rfl, rfl⟩,
      ⟨⟨key, .worker, 1⟩, 0, rfl, rfl, rfl, rfl, (by decide : 0 < 2)⟩⟩
  exact .retireOlder s 7 worker { row with modeEpoch := 2 } rfl rfl (Or.inr stale)
    (by decide : AttemptPhase.running ≠ .ended)

/-- The budget is spent before the fence. The real retirement after
the same logical run returns to A2 leaves its exhaustion table unchanged. -/
noncomputable def spentModeRetirementPrefix (merge : OpaqueMerge.State) : Prefix Original 26 :=
  let after := appendNative (drainedPrefix merge) .dispatch (.drain (.abortSwitch 0 1))
    (aborted merge) (abortStep merge) (Or.inr (Or.inl trivial))
  let s := aborted merge
  appendNative after .daemon (.retireOlder 7) { s with fleet := NativeTiming.retireOlder s.fleet 7 worker }
    (retireStep merge) (Or.inr (Or.inl trivial))

private def architect : Attempt := ⟨key, .architect, .running⟩

private noncomputable def retiredBoth (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := (spentModeRetirementPrefix merge).state 26
  { s with fleet := NativeTiming.retireOlder s.fleet 3 architect }

private theorem retireArchitect (merge : OpaqueMerge.State) :
    RuleRunner.Step Original ((spentModeRetirementPrefix merge).state 26) .daemon (.retireOlder 3) (retiredBoth merge) := by
  let s := (spentModeRetirementPrefix merge).state 26
  have stale : s.staleNativeIncumbent 3 architect := by
    exact ⟨rfl, rfl, ⟨{ row with modeEpoch := 2 }, rfl, rfl, rfl, rfl, rfl⟩,
      ⟨⟨key, .architect, 1⟩, 0, rfl, rfl, rfl, rfl, (by decide : 0 < 2)⟩⟩
  exact .retireOlder s 3 architect { row with modeEpoch := 2 } rfl rfl (Or.inr stale)
    (by decide : AttemptPhase.running ≠ .ended)

private noncomputable def refenced (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := retiredBoth merge
  let d := (s.native.drain.freezeWorkers s.fleet 0 3).setControl 0 { phase := .draining .a2 .a1, epoch := 3 }
  afterDrain s (.fence 0 .a1) d (NativeDrain.reflect s.fleet 0 { row with modeEpoch := 2 } .a2 3)

private theorem fenceAgain (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (retiredBoth merge) .dispatch (.drain (.fence 0 .a1)) (refenced merge) := by
  let s := retiredBoth merge
  have move := NativeDrain.Step.fence s.native.drain s.fleet 0 { row with modeEpoch := 2 } .a2 .a1 rfl
    (by decide : OpaqueModeDrain.Process.running ≠ .crashed) rfl rfl rfl (by decide)
  exact .drain s rfl move (by intro _ h; cases h)
    (Or.inr (Or.inr (by decide : (none : Option IssueId) ≠ some 0))) trivial

private theorem noHeldAgain (merge : OpaqueMerge.State) (id : Nat) :
    ¬ NativeDrain.HeldPendingGrant (refenced merge).fleet 0 id := by
  rintro ⟨res, listed, rfl, _, _, _, unanswered, _⟩
  have same : res = (⟨3, key, ⟨1, 0⟩, .needsGrant⟩ : Admission.Reservation) :=
    List.eq_of_mem_singleton listed
  subst res
  cases unanswered

private theorem noActualDutyAfterRetire (merge : OpaqueMerge.State) (duty : NativeDuties.Duty) (k : EscalationKey) :
    ¬ NativeDuties.Open (retiredBoth merge).fleet k duty := by
  intro opened
  cases duty with
  | work id =>
    obtain ⟨d, found, _, undecided⟩ := opened
    by_cases nine : id = 9
    · subst id; cases undecided
    · change put (fun _ => none) 9 (some (⟨key, 0, 1⟩ : OwedRecord)) id = some d at found
      simp [put, nine] at found
  | refusal _ => obtain ⟨_, found, _, _⟩ := opened; cases found
  | parent _ => obtain ⟨_, _, ⟨_, found⟩, _, _⟩ := opened; cases found

private theorem emptyCutAgain (merge : OpaqueMerge.State) :
    let s := refenced merge
    s.native.dutyDrain.covered s.fleet 0 .a2 2 := by
  let before := retiredBoth merge
  refine ⟨?_, ?_⟩
  · intro duty debt recorded
    have frozen : (refenced merge).native.dutyDrain.growingCuts (0, 2) = none := rfl
    rw [NativeDutyDrain.State.frozenCut frozen] at recorded
    change (NativeDutyDrain.eligible before.fleet 0 duty).orElse (fun _ => none) = some debt at recorded
    have found : NativeDutyDrain.eligible before.fleet 0 duty = some debt := by
      cases eq : NativeDutyDrain.eligible before.fleet 0 duty with
      | none => rw [eq] at recorded; cases recorded
      | some _ => rw [eq] at recorded; exact recorded
    exact (noActualDutyAfterRetire merge duty debt.key (NativeDutyDrain.eligibleSource found).2.2.2).elim
  · intro _ _ proposed
    cases proposed

private noncomputable def legacy (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := refenced merge
  let d := s.native.drain.setControl 0 { phase := .active .a1, epoch := 3 }
  afterDrain s (.finishSwitch 0 3 .a1) d (NativeDrain.reflect s.fleet 0 { row with modeEpoch := 3 } .a1 3)

private theorem installLegacy (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (refenced merge) .dispatch (.drain (.finishSwitch 0 3 .a1)) (legacy merge) := by
  let s := refenced merge
  have rows : ∀ addr effect, (s.native.drain.rows 0).effects addr = some effect →
      ∃ d, (s.native.drain.rows 0).dispositions addr = some d :=
    allEffectsDisposed merge
  have cover := NativeDrain.State.coveredAtSwitchOfNoneHeld s.native.drain s.fleet 0 3
    rows (noHeldAgain merge) (by intro _ absent; cases absent)
  have native := NativeDrain.Step.finishSwitch s.native.drain s.fleet 0 { row with modeEpoch := 3 } .a2 .a1 3
    rfl (by decide : OpaqueModeDrain.Process.running ≠ .crashed) rfl rfl rfl cover
  rw [NativeDrain.State.handoverGrantsNoneHeld _ _ _ _ _ (noHeldAgain merge)] at native
  exact .drain _ rfl native (by intro _ h; cases h)
    (Or.inr (Or.inr (by decide : (none : Option IssueId) ≠ some 0)))
    (Or.inr (Or.inr (emptyCutAgain merge)))

/-- Retire both exact old stamps, then settle the same issue under the
legacy mode. This sequence does not close, stop, or re-key the issue. -/
noncomputable def spentModeLegacyPrefix (merge : OpaqueMerge.State) : Prefix Original 29 :=
  let p27 := appendNative (spentModeRetirementPrefix merge) .daemon (.retireOlder 3)
    (retiredBoth merge) (retireArchitect merge) (by exact Or.inr (Or.inl True.intro))
  let p28 := appendNative p27 .dispatch (.drain (.fence 0 .a1))
    (refenced merge) (fenceAgain merge) (by exact Or.inr (Or.inl True.intro))
  appendNative p28 .dispatch (.drain (.finishSwitch 0 3 .a1))
    (legacy merge) (installLegacy merge) (by exact Or.inr (Or.inl True.intro))

#print axioms spentModeLegacyPrefix

#print axioms spentModeRetirementPrefix

#print axioms spentAtFence

end Engine.V7.Proofs.R12b2.WorkerDeadlineModePrefix

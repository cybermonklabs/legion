import Engine.RuleRunner

namespace Engine.V7.RuleRunner.DutyDrainControl

open Engine.V6 OpaqueModeDrain

private def key : EscalationKey := ⟨0, 0⟩
private def row : Issue := { row := ⟨.in_progress, true, ⟨0, 0⟩⟩ }
private def debt : NativeDutyDrain.Debt := ⟨key, 1, 14, some 6⟩
private def owed : OwedRecord := ⟨key, 1, 14⟩
private def duty : NativeDuties.Duty := .work 4
private def address : NativeDutyDrain.Address := (0, 0, duty)
private def decision : NativeDutyDrain.Disposition := ⟨debt, .carry⟩

private def before (merge : OpaqueMerge.State) : State := {
  merge
  mode := OpaqueModeDrain.initial .a2
  native := { limits := some {} }
  fleet := { now := 9, fleet := { engine := { world := {
    dispatch := {
      issues := put (fun _ => none) 0 (some row)
      obligations := put (fun _ => none) 4 (some owed) }
    daemon := { nudged := put (fun _ => none) 4 (some 6) } } } } } }

private def switchedRow : Issue := { row with modeEpoch := 1 }

private noncomputable def fenced (rules : Rules) (merge : OpaqueMerge.State) : State :=
  let s := before merge
  let ctl : NativeDrain.Control := { phase := .draining .a2 .a1, epoch := 1 }
  { s with
    fleet := NativeDrain.reflect s.fleet 0 row .a2 1
    native := { s.native with
      drain := s.native.drain.setControl 0 ctl
      dutyDrain := rules.afterNativeDutyDrain s 0 (NativeDrain.reflect s.fleet 0 row .a2 1) (.fence 0 .a1) } }

private theorem fences (rules : Rules) (merge : OpaqueMerge.State) :
    Step rules (before merge) .dispatch (.drain (.fence 0 .a1)) (fenced rules merge) :=
  .drain (before merge) rfl (.fence _ _ 0 row Mode.a2 Mode.a1 rfl
    (show Process.running ≠ .crashed by decide) rfl rfl rfl (by decide))
    (by intro _ no; cases no) (Or.inr (Or.inr (by intro no; cases no)))

private theorem eligibleFenced (rules : Rules) (merge : OpaqueMerge.State) :
    NativeDutyDrain.eligible (fenced rules merge).fleet 0 duty = some debt := by
  classical
  have opened : NativeDuties.Open (fenced rules merge).fleet key duty := ⟨owed, rfl, rfl, rfl⟩
  simp [NativeDutyDrain.eligible, NativeDutyDrain.source, duty, before, fenced, NativeDrain.reflect,
    put, owed, debt, key, opened]

private theorem snap (merge : OpaqueMerge.State) :
    (fenced {} merge).native.dutyDrain.snapshots address = some debt := by
  classical
  have opened : NativeDuties.Open (before merge).fleet key duty := ⟨owed, rfl, rfl, rfl⟩
  have sampled : NativeDutyDrain.eligible (before merge).fleet 0 duty = some debt := by
    simp [NativeDutyDrain.eligible, NativeDutyDrain.source, duty, before, put, debt, owed, key, opened]
  change (NativeDutyDrain.eligible (before merge).fleet 0 duty).orElse (fun _ => none) = some debt
  rw [sampled] <;> rfl

private theorem foundDebt (merge : OpaqueMerge.State) :
    (fenced {} merge).native.dutyDrain.cut (fenced {} merge).fleet 0 .a2 0 duty = some debt := by
  change ((fenced {} merge).native.dutyDrain.snapshots address).orElse
    (fun _ => (NativeDutyDrain.eligible (fenced {} merge).fleet 0 duty).filter fun current =>
      !((fenced {} merge).native.dutyDrain.inherited address).any (fun prior => decide (prior.2 = current))) = some debt
  rw [snap] <;> rfl

private theorem canRecord (merge : OpaqueMerge.State) :
    NativeDutyDrain.CanRecord (fenced {} merge).native.dutyDrain (fenced {} merge).fleet 0 .a2 0 duty decision :=
  .carry debt debt (foundDebt merge) (eligibleFenced {} merge) ⟨rfl, rfl, rfl, fun _ h => h⟩

private noncomputable def recorded (merge : OpaqueMerge.State) : State :=
  let s := fenced {} merge
  { s with native := { s.native with dutyDrain := s.native.dutyDrain.record 0 0 duty decision } }

private theorem records (merge : OpaqueMerge.State) :
    Step {} (fenced {} merge) .dispatch (.dutyDrain 0 0 duty decision) (recorded merge) :=
  .dutyDrain _ 0 0 duty decision ⟨rfl, show Process.running ≠ .crashed by decide, rfl, rfl,
    Mode.a1, rfl, canRecord merge⟩

private theorem onlyCutDuty (merge : OpaqueMerge.State) (picked : NativeDuties.Duty) (obligation : NativeDutyDrain.Debt)
    (found : (recorded merge).native.dutyDrain.cut (recorded merge).fleet 0 .a2 0 picked = some obligation) :
    picked = duty := by
  by_cases isDuty : picked = duty
  · exact isDuty
  have noSourceBefore : NativeDutyDrain.source (before merge).fleet picked = none := by
    cases picked with
    | work id =>
      have other : id ≠ 4 := fun same => isDuty (congrArg NativeDuties.Duty.work same)
      change ((put (fun _ => none) 4 (some owed)) id).map _ = none
      simp [put, other]
    | refusal _ => rfl
    | parent _ => rfl
  have noSourceAfter : NativeDutyDrain.source (recorded merge).fleet picked = none := by
    cases picked <;> exact noSourceBefore
  have noBefore : NativeDutyDrain.eligible (before merge).fleet 0 picked = none := by
    simp [NativeDutyDrain.eligible, noSourceBefore]
  have noAfter : NativeDutyDrain.eligible (recorded merge).fleet 0 picked = none := by
    simp [NativeDutyDrain.eligible, noSourceAfter]
  have noSnapshot : (recorded merge).native.dutyDrain.snapshots (0, 0, picked) = none := by
    change (NativeDutyDrain.eligible (before merge).fleet 0 picked).orElse (fun _ => none) = none
    rw [noBefore]
    rfl
  unfold NativeDutyDrain.State.cut at found
  rw [noSnapshot, noAfter] at found
  cases found

private theorem covers (merge : OpaqueMerge.State) :
    (recorded merge).native.dutyDrain.covered (recorded merge).fleet 0 .a2 0 := by
  intro picked obligation found
  have same := onlyCutDuty merge picked obligation found
  subst picked
  exact ⟨decision, rfl, .carry debt debt (foundDebt merge) (eligibleFenced {} merge) ⟨rfl, rfl, rfl, fun _ h => h⟩⟩

private noncomputable def installed (rules : Rules) (s : State) : State :=
  let drain := s.native.drain.handoverGrants s.fleet 0 .a1 1
  let ctl : NativeDrain.Control := { phase := .active .a1, epoch := 1 }
  { s with
    fleet := NativeDrain.reflect s.fleet 0 switchedRow .a1 1
    native := { s.native with
      drain := drain.setControl 0 ctl
      dutyDrain := rules.afterNativeDutyDrain s 0 (NativeDrain.reflect s.fleet 0 switchedRow .a1 1)
        (.finishSwitch 0 1 .a1) } }

private theorem finish (rules : Rules) (s : State)
    (attached : s.modeIssue = none) (untracked : s.gap = none)
    (rowFound : (NativeDrain.world s.fleet).dispatch.issues 0 = some switchedRow)
    (live : (s.native.drain.ledger s.fleet 0).process ≠ .crashed)
    (phase : (s.native.drain.ledger s.fleet 0).phase = .draining .a2 .a1)
    (epoch : (s.native.drain.ledger s.fleet 0).epoch = 1)
    (empty : (s.native.drain.rows 0).effects = fun _ => none)
    (noHeld : ∀ id, ¬ NativeDrain.HeldPendingGrant s.fleet 0 id)
    (debts : rules.permitsNativeDutyDrain s 0 (.finishSwitch 0 1 .a1)) :
    Step rules s .dispatch (.drain (.finishSwitch 0 1 .a1)) (installed rules s) := by
  let ledger := s.native.drain
  have covered : (ledger.ledger s.fleet 0).covered := by
    intro addr effect stored
    change (s.native.drain.rows 0).effects addr = some effect at stored
    rw [empty] at stored
    cases stored
  have move := NativeDrain.Step.finishSwitch ledger s.fleet 0 switchedRow Mode.a2 Mode.a1 1
    rowFound live phase epoch rfl (ledger.coveredAtSwitchOfNoneHeld _ _ _ covered noHeld)
  simpa only [installed, untracked, Option.map_none] using
    (Step.drain s rfl move (by simp [State.keepsMode, attached]) (Or.inr (Or.inr (by simp [attached]))) debts)

private theorem noSlot (f : TimedFleet.State) (empty : f.fleet.occupied = []) (id : Nat) :
    ¬ NativeDrain.HeldPendingGrant f 0 id := by
  rintro ⟨r, held, _⟩
  rw [empty] at held
  cases held

/-- The actual switch must wait for the exact duty; it then installs that
same ID, run key, deadline and nudge in the new decider's record. -/
theorem dutyCutoverKeepsOriginalClock (merge : OpaqueMerge.State) :
    Step {} (before merge) .dispatch (.drain (.fence 0 .a1)) (fenced {} merge) ∧
    (∀ out, ¬ Step {} (fenced {} merge) .dispatch (.drain (.finishSwitch 0 1 .a1)) out) ∧
    Step {} (fenced {} merge) .dispatch (.dutyDrain 0 0 duty decision) (recorded merge) ∧
    Step {} (recorded merge) .dispatch (.drain (.finishSwitch 0 1 .a1)) (installed {} (recorded merge)) ∧
    (installed {} (recorded merge)).native.dutyDrain.successors address = some ⟨debt, .a1, 1⟩ := by
  refine ⟨fences {} merge, ?_, records merge, ?_, rfl⟩
  · intro out early
    cases early
    have permitted : ({} : Rules).permitsNativeDutyDrain (fenced {} merge) 0 (.finishSwitch 0 1 .a1) := by
      obtain rfl : 0 = ‹IssueId› := Option.some.inj (by assumption)
      assumption
    rcases permitted with unconfigured | missing | covered
    · cases unconfigured
    · cases missing
    · obtain ⟨_, impossible, _⟩ := covered duty debt (foundDebt merge)
      cases impossible
  · exact finish {} (recorded merge) rfl rfl rfl (show Process.running ≠ .crashed by decide)
      rfl rfl rfl (noSlot _ rfl) (Or.inr (Or.inr (covers merge)))

private def oldRule : Rules := { dropsDutyHandover := true }

/-- Removing only typed handover permits the same fence and switch, but
leaves no exact successor to own the still-open duty in the new mode. -/
theorem lostDutyWithoutTypedHandover (merge : OpaqueMerge.State) :
    Step oldRule (before merge) .dispatch (.drain (.fence 0 .a1)) (fenced oldRule merge) ∧
    Step oldRule (fenced oldRule merge) .dispatch (.drain (.finishSwitch 0 1 .a1)) (installed oldRule (fenced oldRule merge)) ∧
    (installed oldRule (fenced oldRule merge)).native.dutyDrain.successors address = none ∧
    (NativeDuties.world (installed oldRule (fenced oldRule merge)).fleet).dispatch.obligations 4 = some owed :=
  ⟨fences oldRule merge,
    finish oldRule (fenced oldRule merge) rfl rfl rfl (show Process.running ≠ .crashed by decide)
      rfl rfl rfl (noSlot _ rfl) (Or.inr (Or.inl rfl)), rfl, rfl⟩

private def readerAt (s : State) (id epoch : Nat) : State :=
  let w := NativeDuties.world s.fleet
  let ledger := s.native.drain
  let old := ledger.rows 0
  { s with
    fleet := { s.fleet with fleet := { s.fleet.fleet with engine := { s.fleet.fleet.engine with world := {
      w with daemon := { w.daemon with
        architectAuthority := put w.daemon.architectAuthority key (some id)
        attempts := put w.daemon.attempts id (some ⟨key, .architect, .running⟩) } } } } }
    native := { s.native with drain := ledger.setRows 0 { old with
      effects := put old.effects (.start, id) (some ⟨id, .start, .a2, epoch⟩) } } }

private def readDuty (s : State) (id : Nat) : State :=
  let next := { s.native.duties with reads := put s.native.duties.reads (duty, id) (some key) }
  { s with native := s.native.captureDutyInput next s.native.finalization duty id s.fleet.now }

private theorem actualRead (s : State) (id : Nat) (unattached : s.modeIssue = none)
    (source : NativeDuties.Open s.fleet key duty) (current : s.fleet.current key)
    (reader : (NativeDuties.world s.fleet).currentArchitect key id)
    (fresh : NativeDuties.Intake s.native.duties s.fleet duty id)
    (allowed : s.nativeDutyReader key duty id) : Step {} s .daemon (.dutyInput duty id) (readDuty s id) :=
  .dutyInput s (.deliver (.delivery _ _ _ _ _ key source current reader fresh))
    (by simp [State.keepsMode, unattached]) (s.intakeOfReader duty id key allowed)

private noncomputable def oldReaderFenced (merge : OpaqueMerge.State) : State :=
  let s := readerAt (before merge) 8 0
  let f := NativeDrain.reflect s.fleet 0 row .a2 1
  let control : NativeDrain.Control := { phase := .draining .a2 .a1, epoch := 1 }
  { s with
    fleet := f
    native := { s.native with
      drain := s.native.drain.setControl 0 control
      dutyDrain := ({} : Rules).afterNativeDutyDrain s 0 f (.fence 0 .a1) } }

private theorem oldReaderFence (merge : OpaqueMerge.State) :
    Step {} (readerAt (before merge) 8 0) .dispatch (.drain (.fence 0 .a1)) (oldReaderFenced merge) :=
  .drain _ rfl (.fence _ _ 0 row Mode.a2 Mode.a1 rfl
    (show Process.running ≠ .crashed by decide) rfl rfl rfl (by decide))
    (by intro _ no; cases no) (Or.inr (Or.inr (by intro no; cases no)))

private theorem oldReaderEligible (merge : OpaqueMerge.State) :
    NativeDutyDrain.eligible (readerAt (before merge) 8 0).fleet 0 duty = some debt := by
  classical
  have opened : NativeDuties.Open (readerAt (before merge) 8 0).fleet key duty := ⟨owed, rfl, rfl, rfl⟩
  simp [NativeDutyDrain.eligible, NativeDutyDrain.source, duty, readerAt, before, put, debt, owed, key, opened]

private theorem oldReaderSnapshot (merge : OpaqueMerge.State) :
    (oldReaderFenced merge).native.dutyDrain.snapshots address = some debt := by
  change (NativeDutyDrain.eligible (readerAt (before merge) 8 0).fleet 0 duty).orElse (fun _ => none) = some debt
  rw [oldReaderEligible] <;> rfl

/-- The addressed old reader can passively take the exact frame during the
drain. It cannot install the next decider's successor or consume its debt. -/
theorem passiveOldReaderKeepsDebt (merge : OpaqueMerge.State) :
    Step {} (readerAt (before merge) 8 0) .dispatch (.drain (.fence 0 .a1)) (oldReaderFenced merge) ∧
    Step {} (oldReaderFenced merge) .daemon (.dutyInput duty 8) (readDuty (oldReaderFenced merge) 8) ∧
    NativeDutyDrain.source (readDuty (oldReaderFenced merge) 8).fleet duty = some debt ∧
    (readDuty (oldReaderFenced merge) 8).native.dutyDrain.dispositions address = none ∧
    (readDuty (oldReaderFenced merge) 8).native.dutyDrain.successors address = none := by
  have oldReader : (oldReaderFenced merge).nativeDutyReader key duty 8 := by
    refine Or.inr ⟨Mode.a1, 0, debt, rfl, rfl, rfl, oldReaderSnapshot merge, rfl, ?_, rfl⟩
    change ((NativeDutyDrain.eligible (readerAt (before merge) 8 0).fleet 0 duty).bind
      (fun d => (NativeDuties.world (readerAt (before merge) 8 0).fleet).daemon.architectAuthority d.key)).orElse
      (fun _ => none) = some 8
    rw [oldReaderEligible] <;> rfl
  exact ⟨oldReaderFence merge, actualRead _ _ rfl ⟨owed, rfl, rfl, rfl⟩
    ⟨switchedRow, rfl, rfl, Or.inl rfl⟩ ⟨rfl, rfl⟩ ⟨rfl, trivial⟩ oldReader, rfl, rfl, rfl⟩

private noncomputable def returned (merge : OpaqueMerge.State) : State :=
  let s := recorded merge
  let f := NativeDrain.reflect s.fleet 0 switchedRow .a2 2
  let drain := s.native.drain.handoverGrants s.fleet 0 .a2 2
  let control : NativeDrain.Control := { phase := .active .a2, epoch := 2 }
  { s with
    fleet := f
    native := { s.native with
      drain := drain.setControl 0 control
      dutyDrain := ({} : Rules).afterNativeDutyDrain s 0 f (.abortSwitch 0 1) } }

private theorem returns (merge : OpaqueMerge.State) :
    Step {} (recorded merge) .dispatch (.drain (.abortSwitch 0 1)) (returned merge) := by
  let s := recorded merge
  let ledger := s.native.drain
  have oldCovered : (ledger.ledger s.fleet 0).covered := by
    intro a effect absent
    cases absent
  have ready := ledger.coveredAtSwitchOfNoneHeld s.fleet 0 2 oldCovered (noSlot _ rfl)
  exact .drain s rfl (.abortSwitch ledger s.fleet 0 switchedRow Mode.a2 Mode.a1 1 rfl
    (show Process.running ≠ .crashed by decide) rfl rfl rfl ready)
    (by intro _ empty; cases empty) (Or.inr (Or.inr (by intro empty; cases empty)))
    (Or.inr (Or.inr (covers merge)))

/-- A stamped current reader in the successor epoch consumes the carried
source under its original duty ID and clock. This fixture seeds the new
reader; it does not claim to witness its launch. -/
theorem newReaderConsumesCarriedDuty (merge : OpaqueMerge.State) :
    Step {} (recorded merge) .dispatch (.drain (.abortSwitch 0 1)) (returned merge) ∧
    (returned merge).native.dutyDrain.successors address = some ⟨debt, .a2, 2⟩ ∧
    Step {} (readerAt (returned merge) 9 2) .daemon (.dutyInput duty 9) (readDuty (readerAt (returned merge) 9 2) 9) ∧
    (readDuty (readerAt (returned merge) 9 2) 9).native.duties.reads (duty, 9) = some key ∧
    NativeDutyDrain.source (readDuty (readerAt (returned merge) 9 2) 9).fleet duty = some debt := by
  let s := readerAt (returned merge) 9 2
  let newRow := { row with modeEpoch := 2 }
  have allowed : s.nativeDutyReader key duty 9 :=
    Or.inl ⟨⟨newRow, rfl, rfl, rfl, rfl, rfl⟩, Or.inl rfl⟩
  exact ⟨returns merge, rfl, actualRead s 9 rfl ⟨owed, rfl, rfl, rfl⟩
    ⟨newRow, rfl, rfl, Or.inl rfl⟩ ⟨rfl, rfl⟩ ⟨rfl, trivial⟩ allowed, rfl, rfl⟩

/-- Matching the run key does not make an old attempt a current-mode reader. -/
theorem staleReaderDoesNotConsumeCarriedDuty (merge : OpaqueMerge.State) :
    let stale := readerAt (returned merge) 8 0
    Step {} stale .daemon (.discardDutyInput duty 8) stale ∧
      stale.native.duties.reads (duty, 8) = none ∧
      stale.native.dutyDrain.successors address = some ⟨debt, .a2, 2⟩ := by
  let stale := readerAt (returned merge) 8 0
  let newRow := { row with modeEpoch := 2 }
  have noReader : ¬ stale.nativeDutyReader key duty 8 := by
    rintro ⟨_, (old | ⟨first, _⟩)⟩ | ⟨_, _, _, phase, _⟩
    · have mismatch : (0 : Nat) = 2 := congrArg OpaqueModeDrain.Effect.epoch (Option.some.inj old)
      cases mismatch
    · have mismatch : (2 : Nat) = 0 := first
      cases mismatch
    · cases phase
  exact ⟨.discardDutyInput stale duty 8 ⟨key, ⟨owed, rfl, rfl, rfl⟩,
    ⟨newRow, rfl, rfl, Or.inl rfl⟩, ⟨rfl, rfl⟩, ⟨rfl, trivial⟩, rfl, noReader⟩, rfl, rfl⟩

#print axioms staleReaderDoesNotConsumeCarriedDuty
#print axioms passiveOldReaderKeepsDebt
#print axioms newReaderConsumesCarriedDuty
#print axioms dutyCutoverKeepsOriginalClock
#print axioms lostDutyWithoutTypedHandover

end Engine.V7.RuleRunner.DutyDrainControl

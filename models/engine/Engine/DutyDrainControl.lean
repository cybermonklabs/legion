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
    dispatch := { issues := put (fun _ => none) 0 (some row)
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
  .drain _ rfl (.fence _ _ 0 row Mode.a2 Mode.a1 rfl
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
  change NativeDutyDrain.eligible (before merge).fleet 0 duty = some debt
  simp [NativeDutyDrain.eligible, NativeDutyDrain.source, duty, before, put, debt, owed, key, opened]

private theorem foundDebt (merge : OpaqueMerge.State) :
    (fenced {} merge).native.dutyDrain.cut (fenced {} merge).fleet 0 .a2 0 duty = some debt := by
  change ((fenced {} merge).native.dutyDrain.snapshots address).orElse _ = some debt
  rw [snap]
  rfl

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
  classical
  cases picked with
  | work id =>
    by_cases sameId : id = 4
    · subst id; rfl
    · simp [NativeDutyDrain.State.cut, NativeDutyDrain.State.record, Rules.afterNativeDutyDrain,
        Rules.afterDutyDrain, NativeDutyDrain.State.fence, NativeDutyDrain.eligible, NativeDutyDrain.source,
        recorded, before, fenced, NativeDrain.State.ledger, NativeDrain.reflect, put, sameId] at found
  | refusal id =>
    simp [NativeDutyDrain.State.cut, NativeDutyDrain.State.record, Rules.afterNativeDutyDrain,
      Rules.afterDutyDrain, NativeDutyDrain.State.fence, NativeDutyDrain.eligible, NativeDutyDrain.source,
      recorded, before, fenced, NativeDrain.State.ledger, NativeDrain.reflect, put] at found
  | parent id =>
    simp [NativeDutyDrain.State.cut, NativeDutyDrain.State.record, Rules.afterNativeDutyDrain,
      Rules.afterDutyDrain, NativeDutyDrain.State.fence, NativeDutyDrain.eligible, NativeDutyDrain.source,
      recorded, before, fenced, NativeDrain.State.ledger, NativeDrain.reflect, put] at found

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

#print axioms dutyCutoverKeepsOriginalClock
#print axioms lostDutyWithoutTypedHandover

end Engine.V7.RuleRunner.DutyDrainControl

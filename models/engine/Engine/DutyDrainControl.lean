import Engine.RuleRunner
import Engine.DeparturePrefix

namespace Engine.V7.RuleRunner.DutyDrainControl

open Engine.V6 OpaqueModeDrain

private def key : EscalationKey := ⟨0, 0⟩
private def row : Issue := { row := ⟨.in_progress, true, ⟨0, 0⟩⟩ }
private def waitingParent : Issue := { row := ⟨.todo, true, ⟨0, 0⟩⟩ }
private def parentKey : EscalationKey := ⟨1, 0⟩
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
      issues := put (put (fun _ => none) 1 (some waitingParent)) 0 (some row)
      parents := put (fun _ => none) 0 (some 1)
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
    NativeDutyDrain.eligible (fenced rules merge).fleet 0 duty = some debt :=
  NativeDutyDrain.eligibleOfSource rfl rfl ⟨switchedRow, rfl, rfl, Or.inl rfl⟩ ⟨owed, rfl, rfl, rfl⟩

private theorem snap (merge : OpaqueMerge.State) :
    (fenced {} merge).native.dutyDrain.snapshots address = some debt := by
  have sampled : NativeDutyDrain.eligible (before merge).fleet 0 duty = some debt :=
    NativeDutyDrain.eligibleOfSource rfl rfl ⟨row, rfl, rfl, Or.inl rfl⟩ ⟨owed, rfl, rfl, rfl⟩
  change (NativeDutyDrain.eligible (before merge).fleet 0 duty).orElse (fun _ => none) = some debt
  rw [sampled] <;> rfl

private theorem foundDebt (merge : OpaqueMerge.State) :
    (fenced {} merge).native.dutyDrain.cut (fenced {} merge).fleet 0 .a2 0 duty = some debt :=
  (NativeDutyDrain.State.frozenCut rfl).trans (snap merge)

private theorem canRecord (merge : OpaqueMerge.State) :
    NativeDutyDrain.CanRecord (fenced {} merge).native.dutyDrain (fenced {} merge).fleet 0 .a2 0 duty decision :=
  .carry debt debt (foundDebt merge) (eligibleFenced {} merge) ⟨rfl, rfl, rfl, fun _ h => h⟩

private noncomputable def recorded (merge : OpaqueMerge.State) : State :=
  let s := fenced {} merge
  { s with native := { s.native with dutyDrain := s.native.dutyDrain.record 0 0 duty decision } }

private theorem records (merge : OpaqueMerge.State) :
    Step {} (fenced {} merge) .dispatch (.dutyDrain 0 0 duty decision) (recorded merge) :=
  .dutyDrain _ 0 0 duty decision ⟨rfl, show Process.running ≠ .crashed by decide, rfl, rfl,
    Mode.a1, rfl, Or.inl ⟨rfl, canRecord merge⟩⟩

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
  have noBefore : NativeDutyDrain.eligible (before merge).fleet 0 picked = none := by
    simp [NativeDutyDrain.eligible, noSourceBefore]
  have noSnapshot : (recorded merge).native.dutyDrain.snapshots (0, 0, picked) = none := by
    change (NativeDutyDrain.eligible (before merge).fleet 0 picked).orElse (fun _ => none) = none
    rw [noBefore]
    rfl
  rw [NativeDutyDrain.State.frozenCut rfl, noSnapshot] at found
  cases found

private theorem resolvesCarry (merge : OpaqueMerge.State) :
    (recorded merge).native.dutyDrain.resolve (recorded merge).fleet 0 0 duty = some decision := by
  refine NativeDutyDrain.State.resolveCarry rfl rfl ?_ ?_ (eligibleFenced {} merge)
  · intro decided
    exact decided rfl
  · intro cancelled
    rcases cancelled with ⟨row', found, invalid⟩ | impossible
    · have exactRow : switchedRow = row' := Option.some.inj found
      subst row'
      rcases invalid with changed | closed | ⟨_, stopped, _⟩
      · exact changed rfl
      · cases closed
      · cases stopped
    · exact impossible

private theorem onlyProposal (merge : OpaqueMerge.State) (picked : NativeDuties.Duty)
    (proposal : NativeDutyDrain.Disposition)
    (found : (recorded merge).native.dutyDrain.proposals (0, 0, picked) = some proposal) : picked = duty := by
  by_cases same : picked = duty
  · exact same
  · have different : (0, 0, picked) ≠ address := fun h =>
      same (congrArg (fun a : NativeDutyDrain.Address => a.2.2) h)
    change put (fun _ => none) address (some decision) (0, 0, picked) = some proposal at found
    simp [put, different] at found

private theorem covers (merge : OpaqueMerge.State) :
    (recorded merge).native.dutyDrain.covered (recorded merge).fleet 0 .a2 0 := by
  have enabled : ((recorded merge).native.dutyDrain.resolve (recorded merge).fleet 0 0 duty).isSome := by
    rw [resolvesCarry]
    rfl
  constructor
  · intro picked obligation found
    have same := onlyCutDuty merge picked obligation found
    subst picked
    exact enabled
  · intro picked record found
    by_cases same : picked = duty
    · subst picked
      exact enabled
    · have different : (0, 0, picked) ≠ address := fun h => same (congrArg (fun a : NativeDutyDrain.Address => a.2.2) h)
      change put (fun _ => none) address (some decision) (0, 0, picked) = some record at found
      simp [put, different] at found

private noncomputable def installed (rules : Rules) (s : State) (issue : Issue := switchedRow) : State :=
  let drain := s.native.drain.handoverGrants s.fleet 0 .a1 1
  let ctl : NativeDrain.Control := { phase := .active .a1, epoch := 1 }
  { s with
    fleet := NativeDrain.reflect s.fleet 0 issue .a1 1
    native := { s.native with
      drain := drain.setControl 0 ctl
      dutyDrain := rules.afterNativeDutyDrain s 0 (NativeDrain.reflect s.fleet 0 issue .a1 1)
        (.finishSwitch 0 1 .a1) } }

private theorem finish (rules : Rules) (s : State) (issue : Issue)
    (attached : s.modeIssue = none) (untracked : s.gap = none)
    (rowFound : (NativeDrain.world s.fleet).dispatch.issues 0 = some issue) (rowEpoch : issue.modeEpoch = 1)
    (live : (s.native.drain.ledger s.fleet 0).process ≠ .crashed)
    (phase : (s.native.drain.ledger s.fleet 0).phase = .draining .a2 .a1)
    (epoch : (s.native.drain.ledger s.fleet 0).epoch = 1)
    (empty : (s.native.drain.rows 0).effects = fun _ => none)
    (noHeld : ∀ id, ¬ NativeDrain.HeldPendingGrant s.fleet 0 id)
    (workers : s.native.drain.workerCovered s.fleet 0)
    (debts : rules.permitsNativeDutyDrain s 0 (.finishSwitch 0 1 .a1)) :
    Step rules s .dispatch (.drain (.finishSwitch 0 1 .a1)) (installed rules s issue) := by
  let ledger := s.native.drain
  have covered : (ledger.ledger s.fleet 0).covered := by
    intro addr effect stored
    change (s.native.drain.rows 0).effects addr = some effect at stored
    rw [empty] at stored
    cases stored
  have move := NativeDrain.Step.finishSwitch ledger s.fleet 0 issue Mode.a2 Mode.a1 1
    rowFound live phase epoch rowEpoch (ledger.coveredAtSwitchOfNoneHeld _ _ _ covered noHeld workers)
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
  refine ⟨fences {} merge, ?_, records merge, ?_, ?_⟩
  · intro out early
    cases early
    have permitted : ({} : Rules).permitsNativeDutyDrain (fenced {} merge) 0 (.finishSwitch 0 1 .a1) := by
      obtain rfl : 0 = ‹IssueId› := Option.some.inj (by assumption)
      assumption
    rcases permitted with unconfigured | missing | covered
    · cases unconfigured
    · cases missing
    · have enabled := covered.1 duty debt (foundDebt merge)
      have noneYet : (fenced {} merge).native.dutyDrain.resolve (fenced {} merge).fleet 0 0 duty = none :=
        NativeDutyDrain.State.resolveWithoutProposal rfl rfl
      change ((fenced {} merge).native.dutyDrain.resolve (fenced {} merge).fleet 0 0 duty).isSome = true at enabled
      rw [noneYet] at enabled
      cases enabled
  · exact finish {} (recorded merge) switchedRow rfl rfl rfl rfl (show Process.running ≠ .crashed by decide)
      rfl rfl rfl (noSlot _ rfl) (by intro _ impossible; cases impossible) (Or.inr (Or.inr (covers merge)))
  · exact (NativeDutyDrain.State.concludesTypedDuty (owner := .a1) (installed := 1) rfl rfl (resolvesCarry merge)).2

private def oldRule : Rules := { dropsDutyHandover := true }

/-- Removing only typed handover permits the same fence and switch, but
leaves no exact successor to own the still-open duty in the new mode. -/
theorem lostDutyWithoutTypedHandover (merge : OpaqueMerge.State) :
    Step oldRule (before merge) .dispatch (.drain (.fence 0 .a1)) (fenced oldRule merge) ∧
    Step oldRule (fenced oldRule merge) .dispatch (.drain (.finishSwitch 0 1 .a1)) (installed oldRule (fenced oldRule merge)) ∧
    (installed oldRule (fenced oldRule merge)).native.dutyDrain.successors address = none ∧
    (NativeDuties.world (installed oldRule (fenced oldRule merge)).fleet).dispatch.obligations 4 = some owed :=
  ⟨fences oldRule merge,
    finish oldRule (fenced oldRule merge) switchedRow rfl rfl rfl rfl (show Process.running ≠ .crashed by decide)
      rfl rfl rfl (noSlot _ rfl) (by intro _ impossible; cases impossible) (Or.inr (Or.inl rfl)), rfl, rfl⟩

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
  .drain (readerAt (before merge) 8 0) rfl (.fence _ _ 0 row Mode.a2 Mode.a1 rfl
    (show Process.running ≠ .crashed by decide) rfl rfl rfl (by decide))
    (by intro _ no; cases no) (Or.inr (Or.inr (by intro no; cases no)))

private theorem oldReaderEligible (merge : OpaqueMerge.State) :
    NativeDutyDrain.eligible (readerAt (before merge) 8 0).fleet 0 duty = some debt := by
  exact NativeDutyDrain.eligibleOfSource rfl rfl ⟨row, rfl, rfl, Or.inl rfl⟩ ⟨owed, rfl, rfl, rfl⟩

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
    (readDuty (oldReaderFenced merge) 8).native.dutyDrain.successors address = none ∧
    ¬ (oldReaderFenced merge).nativeActiveReader key 8 := by
  have oldReader : (oldReaderFenced merge).nativeDutyReader key duty 8 := by
    refine Or.inr ⟨Mode.a1, 0, debt, rfl, rfl, rfl, oldReaderSnapshot merge, rfl, ?_, rfl⟩
    change ((NativeDutyDrain.eligible (readerAt (before merge) 8 0).fleet 0 duty).bind
      (fun d => (NativeDuties.world (readerAt (before merge) 8 0).fleet).daemon.architectAuthority d.key)).orElse
      (fun _ => none) = some 8
    rw [oldReaderEligible] <;> rfl
  refine ⟨oldReaderFence merge, actualRead _ _ rfl ⟨owed, rfl, rfl, rfl⟩
    ⟨switchedRow, rfl, rfl, Or.inl rfl⟩ ⟨rfl, rfl⟩ ⟨rfl, trivial⟩ oldReader, rfl, rfl, rfl, ?_⟩
  intro accountable
  obtain ⟨_, _, _, _, phase, _⟩ := accountable.1
  cases phase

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

private theorem returnedSuccessor (merge : OpaqueMerge.State) :
    (returned merge).native.dutyDrain.successors address = some ⟨debt, .a2, 2⟩ :=
  (NativeDutyDrain.State.concludesTypedDuty (owner := .a2) (installed := 2) rfl rfl (resolvesCarry merge)).2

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
  exact ⟨returns merge, returnedSuccessor merge, actualRead s 9 rfl ⟨owed, rfl, rfl, rfl⟩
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
    intro wrong
    rcases wrong with active | draining
    · rcases active.2 with old | ⟨first, _⟩
      · have mismatch : (0 : Nat) = 2 := congrArg OpaqueModeDrain.Effect.epoch (Option.some.inj old)
        cases mismatch
      · have mismatch : (2 : Nat) = 0 := first
        cases mismatch
    · obtain ⟨_, _, _, phase, _⟩ := draining
      cases phase
  exact ⟨.discardDutyInput stale duty 8 ⟨key, ⟨owed, rfl, rfl, rfl⟩,
    ⟨newRow, rfl, rfl, Or.inl rfl⟩, ⟨rfl, rfl⟩, ⟨rfl, trivial⟩, rfl, noReader⟩, rfl, returnedSuccessor merge⟩

private def stoppedChild : Issue := switchedRow.withStop key (.person 0)
private def cancelledCarry : NativeDutyDrain.Disposition := ⟨debt, .cancelled⟩
private def parentStop : TimedFleet.Event := .base (.admission (.stopWaiting 1))

private noncomputable def stopped (merge : OpaqueMerge.State) : State :=
  let s := recorded merge
  let a := s.fleet.fleet.admission
  let next := s.fleet.afterBase (.admission (.stopWaiting 1))
    (s.fleet.fleet.applyAdmission { a with world := a.world.stopFamily parentKey waitingParent (.person 0) })
  { s with fleet := next, native := s.native.captureFleet s.fleet parentStop next }

private theorem stoppedAt (merge : OpaqueMerge.State) :
    (NativeDuties.world (stopped merge).fleet).dispatch.issues 0 = some stoppedChild :=
  (NativeDuties.world (recorded merge).fleet).stopFamilyCommitsChild parentKey waitingParent switchedRow (.person 0) 0
    (by decide) rfl rfl (by decide)

private theorem stopKeepsMode (w : World) (i : IssueId) (prior : Issue)
    (parentFound : w.dispatch.issues 1 = some waitingParent) (known : w.dispatch.issues i = some prior) :
    ∃ after, (w.stopFamily parentKey waitingParent (.person 0)).dispatch.issues i = some after ∧
      after.modeEpoch = prior.modeEpoch ∧ after.stepless = prior.stepless := by
  by_cases parent : i = 1
  · subst i
    have rowEq := Option.some.inj (known.symm.trans parentFound)
    subst prior
    exact ⟨waitingParent.withStop parentKey (.person 0), by simp [World.stopFamily, parentKey, put], rfl, rfl⟩
  · have different : i ≠ parentKey.issue := parent
    cases affected : w.stopDescendant parentKey.issue i
    · exact ⟨prior, by simp [World.stopFamily, put, different, affected, known], rfl, rfl⟩
    · by_cases done : prior.row.status = .done
      · exact ⟨prior, by simp [World.stopFamily, put, different, affected, known, done], rfl, rfl⟩
      · exact ⟨prior.withStop (prior.key i) (.person 0),
          w.stopFamilyCommitsDescendant parentKey waitingParent prior (.person 0) i different
            ((w.stopDescendant_exact _ _).mp affected) known done, rfl, rfl⟩

private theorem stops (merge : OpaqueMerge.State) :
    Step {} (recorded merge) .dispatch (.fleet parentStop) (stopped merge) := by
  let s := recorded merge
  have move : TimedFleet.Step s.fleet .dispatch parentStop (stopped merge).fleet :=
    .base _ _ _ _ (.admission _ _ _ _ (.stopWaiting _ 1 waitingParent (.person 0) rfl rfl rfl)
      trivial trivial) trivial trivial
  refine .fleet s (.native move) (State.keepsModeAtOfKeepsMode (by intro _ absent; cases absent))
    rfl trivial (Or.inl rfl) ⟨trivial, trivial⟩ ⟨?_, ?_, ?_⟩
  · intro i x before
    exact stopKeepsMode (NativeDuties.world s.fleet) i x rfl before
  · rintro i ⟨kind, id⟩ effect impossible
    cases kind <;> cases impossible
  · rintro i ⟨kind, id⟩ impossible
    cases kind <;> cases impossible

private theorem stoppedResolution (merge : OpaqueMerge.State) :
    (stopped merge).native.dutyDrain.resolve (stopped merge).fleet 0 0 duty = some cancelledCarry :=
  NativeDutyDrain.State.resolveCancelled rfl rfl (fun written => written rfl)
    (Or.inl ⟨stoppedChild, stoppedAt merge, Or.inr (Or.inr ⟨⟨key, .person 0, 1⟩, rfl, rfl⟩)⟩)


private theorem stoppedCoverage (merge : OpaqueMerge.State) :
    (stopped merge).native.dutyDrain.covered (stopped merge).fleet 0 .a2 0 := by
  have resolved : ((stopped merge).native.dutyDrain.resolve (stopped merge).fleet 0 0 duty).isSome := by
    rw [stoppedResolution]
    rfl
  constructor
  · intro picked d found
    have snapshot : (recorded merge).native.dutyDrain.snapshots (0, 0, picked) = some d :=
      (NativeDutyDrain.State.frozenCut rfl).symm.trans found
    have earlier : (recorded merge).native.dutyDrain.cut (recorded merge).fleet 0 .a2 0 picked = some d :=
      (NativeDutyDrain.State.frozenCut rfl).trans snapshot
    have same := onlyCutDuty merge picked d earlier
    subst picked
    exact resolved
  · intro picked rec found
    have same := onlyProposal merge picked rec found
    subst picked
    exact resolved

private noncomputable def finalizedStop (merge : OpaqueMerge.State) : State :=
  let s := stopped merge
  { s with native := { s.native with dutyDrain := s.native.dutyDrain.record 0 0 duty cancelledCarry } }

/-- A waiting parent's authorized Dispatch stop cascades to the fenced
child after the carry proposal. Both ordinary terminal cleanup and an
actual switch can record cancellation; neither installs a successor. -/
theorem proposedCarryStopsWithoutSuccessor (merge : OpaqueMerge.State) :
    Step {} (fenced {} merge) .dispatch (.dutyDrain 0 0 duty decision) (recorded merge) ∧
    (recorded merge).native.dutyDrain.dispositions address = none ∧
    Step {} (recorded merge) .dispatch (.fleet parentStop) (stopped merge) ∧
    (NativeDuties.world (stopped merge).fleet).dispatch.issues 0 = some stoppedChild ∧
    stoppedChild.stopped = some ⟨key, .person 0, 1⟩ ∧
    Step {} (stopped merge) .dispatch (.dutyDrain 0 0 duty cancelledCarry) (finalizedStop merge) ∧
    (finalizedStop merge).native.dutyDrain.dispositions address = some cancelledCarry ∧
    (finalizedStop merge).native.dutyDrain.successors address = none ∧
    Step {} (stopped merge) .dispatch (.drain (.finishSwitch 0 1 .a1)) (installed {} (stopped merge) stoppedChild) ∧
    (installed {} (stopped merge) stoppedChild).native.dutyDrain.dispositions address = some cancelledCarry ∧
    (installed {} (stopped merge) stoppedChild).native.dutyDrain.successors address = none := by
  have finalize := NativeDutyDrain.State.concludesTypedDuty
    (owner := .a1) (installed := 1) rfl rfl (stoppedResolution merge)
  have cleanup : Step {} (stopped merge) .dispatch (.dutyDrain 0 0 duty cancelledCarry) (finalizedStop merge) :=
    .dutyDrain _ 0 0 duty cancelledCarry ⟨rfl, show Process.running ≠ .crashed by decide, rfl, rfl, Mode.a1, rfl,
      Or.inr ⟨decision, rfl, rfl, by decide, stoppedResolution merge⟩⟩
  exact ⟨records merge, rfl, stops merge, stoppedAt merge, rfl, cleanup, rfl, rfl,
    finish {} (stopped merge) stoppedChild rfl rfl (stoppedAt merge) rfl
      (show Process.running ≠ .crashed by decide) rfl rfl rfl (noSlot _ rfl)
      (by intro _ impossible; cases impossible) (Or.inr (Or.inr (stoppedCoverage merge))),
    finalize.1, finalize.2⟩

private abbrev nudgeLabel : TimedFleet.Event := .base (.engine (.engine (.nudgeArchitect 4)))

private def nudgeOutput (s : State) (stamp : Nat) : State :=
  let next := NativeTiming.mapDaemon s.fleet fun d => { d with nudged := put d.nudged 4 (some stamp) }
  { s with fleet := next, native := s.native.captureFleet s.fleet nudgeLabel next }

private theorem sampledNudge {s : State} (owed : OwedRecord) (stamp : Nat)
    (stored : (NativeDuties.world s.fleet).dispatch.obligations 4 = some owed)
    (pending : (NativeDuties.world s.fleet).dispatch.decided 4 = none)
    (fresh : (NativeDuties.world s.fleet).daemon.nudged 4 = none)
    (running : (NativeDuties.world s.fleet).daemon.attempts 3 =
      some ⟨owed.key, .architect, .running⟩)
    (due : owed.deadline ≤ stamp) (untracked : s.gap = none) (unattached : s.modeIssue = none)
    (permitted : Rules.permitsNativeFleet {} s nudgeLabel (nudgeOutput s stamp).fleet) :
    Step {} s .daemon (.fleet nudgeLabel) (nudgeOutput s stamp) := by
  let t := (nudgeOutput s stamp).fleet
  have move : TimedFleet.Step s.fleet .daemon nudgeLabel t :=
    .base _ _ _ _ (.engine _ _ _ _ (.engine _ _ _ _
      (.nudgeArchitect _ 4 stamp owed 3 stored pending due fresh running) rfl) trivial trivial)
      trivial trivial
  have keep : s.keepsMode t := by
    intro i bound
    rw [unattached] at bound
    cases bound
  have drain : Rules.permitsDrainFleet {} s nudgeLabel t := by
    unfold Rules.permitsDrainFleet
    split
    · trivial
    · refine ⟨fun _ row found => ⟨row, found, rfl, rfl⟩, ?_, ?_⟩
      · rintro _ ⟨kind, _⟩ _ impossible
        cases kind <;> cases impossible
      · rintro _ ⟨kind, _⟩ impossible
        cases kind <;> cases impossible
  exact .fleet s (.native move) (State.keepsModeAtOfKeepsMode keep)
    untracked trivial (Or.inl rfl) permitted drain

private def clockTick (s : State) : State :=
  let next : TimedFleet.State := { s.fleet with now := s.fleet.now + 1 }
  { s with fleet := next, native := s.native.captureFleet s.fleet .tick next }

private theorem takesClockTick (s : State) (cfg : ∃ limits, s.native.limits = some limits)
    (quiet : s.native.pendingInput = none) (free : s.gap = none) (unattached : s.modeIssue = none) :
    Step {} s .daemon (.fleet .tick) (clockTick s) := by
  obtain ⟨limits, configured⟩ := cfg
  have gate : Rules.permitsDrainFleet {} s .tick (clockTick s).fleet := by
    unfold Rules.permitsDrainFleet
    rw [configured]
    refine ⟨fun _ x found => ⟨x, found, rfl, rfl⟩, ?_, ?_⟩
    · rintro _ ⟨kind, _⟩ _ impossible
      cases kind <;> cases impossible
    · rintro _ ⟨kind, _⟩ impossible
      cases kind <;> cases impossible
  refine .fleet s (.native (.tick s.fleet)) (State.keepsModeAtOfKeepsMode ?_)
    free trivial (Or.inl rfl) ?_ gate
  · intro _ h
    rw [unattached] at h
    cases h
  · simp [Rules.permitsNativeFleet, configured, Rules.allowsNormal, quiet]

private theorem reachablePrefix (merge : OpaqueMerge.State) (n : Nat) (beforeEnd : n ≤ 10) :
    Path {} (Contracts.Proofs.R9.dutyDepartureState merge 0) (Contracts.Proofs.R9.dutyDepartureState merge n) := by
  induction n with
  | zero => exact .initial
  | succ n ih =>
    have edge := Contracts.Proofs.R9.dutyDeparturePrefixEdge merge n (by omega)
    exact .next (ih (by omega)) edge.1

private def stepTarget {s t : State} {p : Part} {e : Event} (_ : Step {} s p e t) : State := t

/-- The same due work row can be nudged before the real fence, but not
after the reader has lost native ownership. The replay route uses that
same ownership guard. -/
theorem fenceRejectsOldArchitectNudge (merge : OpaqueMerge.State) :
    ∃ due fenced nudged : State,
      Path {} (grantLaunchState merge 0) due ∧
      Step {} due .dispatch (.drain (.fence 0 .a1)) fenced ∧
      Step {} due .daemon (.fleet nudgeLabel) nudged ∧
      (NativeDuties.world nudged.fleet).daemon.nudged 4 = some 1 ∧
      (NativeDuties.world fenced.fleet).dispatch.obligations 4 = some ⟨key, 0, 1⟩ ∧
      (NativeDuties.world fenced.fleet).daemon.attempts 3 = some ⟨key, .architect, .running⟩ ∧
      (NativeDuties.world fenced.fleet).daemon.nudged 4 = none ∧
      (∀ t, ¬ Step {} fenced .daemon (.fleet nudgeLabel) t) ∧
      (∀ f, ¬ Rules.permitsNativeGap {} fenced (.fleet nudgeLabel) f) := by
  let s := Contracts.Proofs.R9.dutyDepartureState merge 10
  let due := clockTick s
  have tick := takesClockTick s ⟨{}, rfl⟩ rfl rfl rfl
  let issue := ((NativeDuties.world due.fleet).dispatch.issues 0).getD row
  have fence := Step.drain (rules := {}) due rfl
    (.fence _ _ 0 issue .a2 .a1 rfl (show Process.running ≠ .crashed by decide) rfl rfl rfl (by decide))
    (by intro _ h; cases h) (Or.inr (Or.inr (by intro h; cases h))) trivial
  let fenced := stepTarget fence
  have owner : due.nativeStampedArchitect key 3 :=
    ⟨⟨issue, rfl, rfl, rfl, rfl, rfl⟩, rfl⟩
  let active := nudgeOutput due 1
  have activeStep := sampledNudge (s := due) ⟨key, 0, 1⟩ 1
    rfl rfl rfl rfl (Nat.le_refl 1) rfl rfl
    ⟨trivial, ⟨⟨key, 0, 1⟩, 3, rfl, rfl, ⟨issue, rfl, rfl, Or.inl rfl⟩, ⟨rfl, rfl⟩, owner⟩, rfl,
      (by rintro ⟨_, _, _, impossible, _⟩; cases impossible), trivial⟩
  have blocked : ∀ f, ¬ Rules.permitsNativeFleet {} fenced nudgeLabel f := by
    intro f guard
    obtain ⟨_, ⟨owed, _, stored, _, _, _, owns⟩, _⟩ := guard
    have exactOwed : owed = ⟨key, 0, 1⟩ := Option.some.inj (stored.symm.trans rfl)
    subst owed
    obtain ⟨_, _, _, _, native, _⟩ := owns.1
    have draining : (fenced.native.drain.ledger fenced.fleet 0).phase = .draining .a2 .a1 := rfl
    exact OpaqueModeDrain.Phase.noConfusion (draining.symm.trans native)
  refine ⟨due, fenced, active, .next (reachablePrefix merge 10 (by decide)) tick, fence,
    activeStep, rfl, rfl, rfl, rfl, ?_, blocked⟩
  intro t step
  cases step <;> exact blocked _ (by assumption)

private abbrev clockOwed : OwedRecord := ⟨key, 0, 1⟩

private def workRead (s : State) : State :=
  let next := { s.native.duties with reads := put s.native.duties.reads (.work 4, 3) (some key) }
  { s with native := s.native.captureDutyInput next s.native.finalization (.work 4) 3 s.fleet.now }

private theorem readAtSource (merge : OpaqueMerge.State) :
    let s := Contracts.Proofs.R9.dutyDepartureState merge 10
    Step {} s .daemon (.dutyInput (.work 4) 3) (workRead s) := by
  let s := Contracts.Proofs.R9.dutyDepartureState merge 10
  let issue := ((NativeDuties.world s.fleet).dispatch.issues 0).getD row
  let next := { s.native.duties with reads := put s.native.duties.reads (.work 4, 3) (some key) }
  have move : NativeDuties.Step s.native.duties s.fleet s.native.finalization .daemon
      (.delivery (.work 4) 3) next s.fleet s.native.finalization :=
    .delivery _ _ _ _ _ key ⟨clockOwed, rfl, rfl, rfl⟩ ⟨issue, rfl, rfl, Or.inl rfl⟩
      ⟨rfl, rfl⟩ ⟨rfl, trivial⟩
  refine .dutyInput s (.deliver move) (by intro _ absent; cases absent) (Or.inr ?_)
  intro other found _
  have same : key = other := Option.some.inj found
  subst other
  exact Or.inl ⟨⟨issue, rfl, rfl, rfl, rfl, rfl⟩, Or.inl rfl⟩

private theorem nudgeStepSample {s t : State} {limits : NativeTiming.Limits}
    (configured : s.native.limits = some limits)
    (move : Step {} s .daemon (.fleet nudgeLabel) t) :
    (NativeDuties.world t.fleet).daemon.nudged 4 = some s.fleet.now := by
  have sampled {after : TimedFleet.State}
      (gate : Rules.permitsNativeFleet {} s nudgeLabel after) :
      (NativeDuties.world after).daemon.nudged 4 = some s.fleet.now := by
    rw [Rules.permitsNativeFleet, configured] at gate
    exact gate.2.2.1
  cases move <;> exact sampled (by assumption)

/-- Even on the plain and tracked routes, a future nudge stamp cannot make
the same reachable work row look due at the earlier sample. -/
theorem futureNudgeStampRejected (merge : OpaqueMerge.State) :
    let s := Contracts.Proofs.R9.dutyDepartureState merge 10
    let t := nudgeOutput s 1
    Path {} (grantLaunchState merge 0) s ∧ s.fleet.now < clockOwed.deadline ∧
      ¬ Step {} s .daemon (.fleet nudgeLabel) t ∧
      ¬ Rules.permitsNativeGap {} s (.fleet nudgeLabel) t.fleet := by
  let s := Contracts.Proofs.R9.dutyDepartureState merge 10
  let t := nudgeOutput s 1
  have blocked : ¬ Rules.permitsNativeFleet {} s nudgeLabel t.fleet := by
    intro gate
    have impossible : (some 1 : Option Nat) = some 0 := gate.2.2.1
    cases impossible
  refine ⟨reachablePrefix merge 10 (by decide), Nat.zero_lt_succ 0, ?_, blocked⟩
  intro move
  have impossible : (some 1 : Option Nat) = some 0 := nudgeStepSample rfl move
  cases impossible

/-- The real sample is two, and the old read at zero cannot shorten the
replacement grace after this nudge. The earlier stamp is rejected. -/
theorem sampledNudgeKeepsReplacementGrace (merge : OpaqueMerge.State) :
    ∃ due nudged,
      Path {} (grantLaunchState merge 0) due ∧ due.fleet.now = 2 ∧
      due.native.firstDeliveryAt (.work 4, 3) = some 0 ∧
      ¬ Step {} due .daemon (.fleet nudgeLabel) (nudgeOutput due 1) ∧
      Step {} due .daemon (.fleet nudgeLabel) nudged ∧
      nudged.fleet.now = due.fleet.now ∧
      (NativeDuties.world nudged.fleet).dispatch.obligations 4 = some clockOwed ∧
      (NativeDuties.world nudged.fleet).daemon.nudged 4 = some 2 ∧
      ∀ out, ¬ Step {} nudged .daemon (.replaceSilent 4 3) out := by
  let s := Contracts.Proofs.R9.dutyDepartureState merge 10
  let first := clockTick (workRead s)
  let due := clockTick first
  let issue := ((NativeDuties.world due.fleet).dispatch.issues 0).getD row
  let nudged := nudgeOutput due 2
  have gate : Rules.permitsNativeFleet {} due nudgeLabel nudged.fleet :=
    ⟨trivial, ⟨clockOwed, 3, rfl, rfl, ⟨issue, rfl, rfl, Or.inl rfl⟩,
      ⟨rfl, rfl⟩, ⟨⟨issue, rfl, rfl, rfl, rfl, rfl⟩, rfl⟩⟩, rfl,
      (by rintro ⟨_, _, _, impossible, _⟩; cases impossible), trivial⟩
  have edge := sampledNudge clockOwed 2 rfl rfl rfl rfl (show 1 ≤ 2 by decide) rfl rfl gate
  refine ⟨due, nudged, .next (.next (.next (reachablePrefix merge 10 (by decide))
    (readAtSource merge)) (takesClockTick _ ⟨{}, rfl⟩ rfl rfl rfl))
      (takesClockTick first ⟨{}, rfl⟩ rfl rfl rfl), rfl, rfl, ?_, edge, rfl, rfl, rfl, ?_⟩
  · intro move
    have impossible : (some 1 : Option Nat) = some 2 := nudgeStepSample rfl move
    cases impossible
  · intro out move
    obtain ⟨_, limit, stamp, read, configured, _, _, shown, _, _, sampled, elapsed⟩ :=
      move.replacedDeliveredDuty
    have sameLimit : limit = {} := Option.some.inj (configured.symm.trans rfl)
    have sameStamp : stamp = 2 := Option.some.inj (shown.symm.trans rfl)
    have sameRead : read = 0 := Option.some.inj (sampled.symm.trans rfl)
    subst limit stamp read
    exact (by decide : ¬ max 2 0 + 1 ≤ 2) elapsed

#print axioms futureNudgeStampRejected
#print axioms sampledNudgeKeepsReplacementGrace
#print axioms fenceRejectsOldArchitectNudge

#print axioms proposedCarryStopsWithoutSuccessor
#print axioms staleReaderDoesNotConsumeCarriedDuty
#print axioms passiveOldReaderKeepsDebt
#print axioms newReaderConsumesCarriedDuty
#print axioms dutyCutoverKeepsOriginalClock
#print axioms lostDutyWithoutTypedHandover

end Engine.V7.RuleRunner.DutyDrainControl

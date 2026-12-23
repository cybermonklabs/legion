import Engine.Proofs.Outbox.DrainAlignment
import Engine.Proofs.Outbox.HeldGrantDrain
import Engine.Proofs.R9BSilent.LegacyCutHistory

namespace Engine.V7.Contracts.Proofs.Outbox

open Engine.V6 TimedFleet
open OpaqueModeDrain (Mode)

private theorem todoHasNoEligibleDuty (s : RuleRunner.State) (i : Nat) (row : Issue)
    (found : (world s).dispatch.issues i = some row) (todo : row.row.status = .todo) (duty : NativeDuties.Duty) :
    NativeDutyDrain.eligible s.fleet i duty = none := by
  cases picked : NativeDutyDrain.eligible s.fleet i duty with
  | none => rfl
  | some debt =>
    obtain ⟨_, issue, visible, _⟩ := NativeDutyDrain.eligibleSource picked
    obtain ⟨other, known, _, active⟩ := visible
    change (world s).dispatch.issues debt.key.issue = some other at known
    rw [issue, found] at known
    have same := Option.some.inj known
    subst other
    simp [Issue.active, todo] at active

def TypedEmpty (s : NativeDutyDrain.State) (i epoch : Nat) : Prop :=
  ∀ duty, s.snapshots (i, epoch, duty) = none ∧ s.proposals (i, epoch, duty) = none

private theorem typedFenceEmpty (s : NativeDutyDrain.State) (f : TimedFleet.State) (owner i stamp epoch : Nat) (old : Mode)
    (empty : TypedEmpty s i epoch)
    (noneEligible : i = owner → epoch = stamp → ∀ duty, NativeDutyDrain.eligible f owner duty = none) :
    TypedEmpty (s.fence f owner old stamp) i epoch := by
  intro duty
  cases old
  · exact empty duty
  · by_cases wrote : i = owner ∧ epoch = stamp
    · obtain ⟨same, generation⟩ := wrote
      subst i
      subst epoch
      simpa [NativeDutyDrain.State.fence, noneEligible rfl rfl duty] using empty duty
    · simpa [NativeDutyDrain.State.fence, wrote] using empty duty

private theorem typedRecordEmpty (s : NativeDutyDrain.State) (owner i stamp epoch : Nat) (owed : NativeDuties.Duty)
    (record : NativeDutyDrain.Disposition) (empty : TypedEmpty s i epoch) (outside : i ≠ owner ∨ epoch ≠ stamp) :
    TypedEmpty (s.record owner stamp owed record) i epoch := by
  intro duty
  have other : (i, epoch, duty) ≠ (owner, stamp, owed) := by
    intro same
    rcases outside with issue | gen
    · exact issue (congrArg Prod.fst same)
    · exact gen (congrArg (fun a : NativeDutyDrain.Address => a.2.1) same)
  cases record with
  | mk debt conclusion =>
    cases conclusion <;> simpa [NativeDutyDrain.State.record, put, other] using empty duty

inductive TypedChange (s t : RuleRunner.State) (event : RuleRunner.Event) : Prop where
  | stable (snapshot : t.native.dutyDrain.snapshots = s.native.dutyDrain.snapshots)
      (proposals : t.native.dutyDrain.proposals = s.native.dutyDrain.proposals)
  | fence (owner : Nat) (old target : Mode) (row after : Issue)
      (label : FenceLabel s event owner target)
      (seen : (world s).dispatch.issues owner = some row)
      (next : (world t).dispatch.issues owner = some after)
      (fenced : after.modeEpoch = row.modeEpoch+1)
      (written : t.native.dutyDrain = s.native.dutyDrain.fence s.fleet owner old row.modeEpoch)
  | record (owner epoch : Nat) (duty : NativeDuties.Duty) (record : NativeDutyDrain.Disposition)
      (allowed : s.dutyDrainMayRecord owner epoch duty record)
      (written : t.native.dutyDrain = s.native.dutyDrain.record owner epoch duty record)

private theorem nativeTypedChange {s t : RuleRunner.State} {p e limits}
    (move : RuleRunner.Step Original s p (.drain e) t) (config : s.native.limits = some limits) : TypedChange s t (.drain e) := by
  cases move
  cases ‹NativeDrain.Step _ _ _ _ _ _› <;> try exact .stable rfl rfl
  case fence =>
    expose_names
    cases identified
    refine .fence issue old target x { x with modeEpoch := x.modeEpoch+1, stepless := decide (old = .a2) }
      (Or.inl rfl) found (by simp [NativeDrain.reflect, NativeDrain.world, put]) rfl ?_
    simp [RuleRunner.Rules.afterNativeDutyDrain, RuleRunner.Rules.afterDutyDrain, config, active, epoch]
  case finishSwitch =>
    expose_names
    cases identified
    cases old <;> simp [RuleRunner.Rules.afterNativeDutyDrain, RuleRunner.Rules.afterDutyDrain, config,
      draining, NativeDutyDrain.State.conclude] <;> exact .stable rfl rfl
  case abortSwitch =>
    expose_names
    cases identified
    cases old <;> simp [RuleRunner.Rules.afterNativeDutyDrain, RuleRunner.Rules.afterDutyDrain, config,
      draining, NativeDutyDrain.State.conclude] <;> exact .stable rfl rfl
  case transfer =>
    expose_names
    cases identified
    simp [RuleRunner.Rules.afterNativeDutyDrain, config, NativeDutyDrain.State.inherit]
    exact .stable rfl rfl
  case cancelWorkerReservation =>
    expose_names
    cases successor with
    | none => exact .stable rfl rfl
    | some id =>
      cases saved : source.nudge <;> exact .stable
        (by simp [RuleRunner.Rules.afterNativeDutyDrain, NativeDutyDrain.State.inherit,
          NativeDutyDrain.State.seedWorkerNudge, config, saved])
        (by simp [RuleRunner.Rules.afterNativeDutyDrain, NativeDutyDrain.State.inherit,
          NativeDutyDrain.State.seedWorkerNudge, config, saved])

private theorem attachedTypedChange {s t : RuleRunner.State} {p e limits}
    (move : RuleRunner.Step Original s p (.mode e) t) (config : s.native.limits = some limits) : TypedChange s t (.mode e) := by
  cases move
  cases ‹OpaqueModeDrain.Step _ _ _ _ _› <;> try exact .stable rfl rfl
  case fence =>
    expose_names
    obtain ⟨row, found, exactEpoch, _⟩ := observes
    let after : Issue := { row with modeEpoch := s.mode.epoch+1, stepless := false }
    refine .fence issue old target row after (Or.inr ⟨bound, rfl⟩) found ?_ (by simp [after, exactEpoch]) ?_
    · change put (world s).dispatch.issues issue ((world s).dispatch.issues issue |>.map _) issue = some after
      change (world s).dispatch.issues issue = some row at found
      simp [found, put, OpaqueModeDrain.State.fence, RuleRunner.modeIsA2, after]
    · simp [RuleRunner.Rules.afterAttachedDutyDrain, RuleRunner.Rules.afterDutyDrain, config, active, exactEpoch]
  case finishSwitch =>
    expose_names
    cases old <;> simp [RuleRunner.Rules.afterAttachedDutyDrain, RuleRunner.Rules.afterDutyDrain, config,
      draining, NativeDutyDrain.State.conclude] <;> exact .stable rfl rfl
  case abortSwitch =>
    expose_names
    cases old <;> simp [RuleRunner.Rules.afterAttachedDutyDrain, RuleRunner.Rules.afterDutyDrain, config,
      draining, NativeDutyDrain.State.conclude] <;> exact .stable rfl rfl

theorem typedChange {s t : RuleRunner.State} {p e limits} (move : RuleRunner.Step Original s p e t)
    (config : s.native.limits = some limits) : TypedChange s t e := by
  cases move <;> try exact .stable rfl rfl
  case mode =>
    expose_names
    exact attachedTypedChange (.mode s move bound observes drain duties) config
  case drain =>
    expose_names
    exact nativeTypedChange (.drain s identified move keepsMode routed duties) config
  case dutyDrain => exact .record _ _ _ _ (by assumption) rfl
  case ingress => cases ‹RuleRunner.Ingress› <;> exact .stable rfl rfl
  case releaseEndInput => unfold RuleRunner.NativeState.recordReleaseEnd; split <;> exact .stable rfl rfl
  all_goals
    first
    | change TypedChange _ _ _; apply TypedChange.stable <;> rfl
    | unfold RuleRunner.NativeState.captureFleet; split <;> exact .stable rfl rfl
    | unfold RuleRunner.NativeState.captureGap; split <;> first | exact .stable rfl rfl |
        (cases ‹GapControls.Event› <;> first | exact .stable rfl rfl | (unfold RuleRunner.NativeState.captureFleet; split <;> exact .stable rfl rfl))

theorem typedRowsBeforeOldEpoch (r : Runner Original) (boot : Boots r) (limits : Limits)
    (config : ∀ n, (r.state n).native.limits = some limits) (n i ep : Nat) :
    (∀ row, (world (r.state n)).dispatch.issues i = some row → row.modeEpoch ≤ ep) →
    TypedEmpty (r.state n).native.dutyDrain i ep := by
  induction n with
  | zero =>
    intro _
    obtain ⟨_, _, _, _, _, blank⟩ := boot
    rw [blank]
    exact fun _ => ⟨rfl, rfl⟩
  | succ n ih =>
    intro bounded
    have before (row : Issue) (found : (world (r.state n)).dispatch.issues i = some row) : row.modeEpoch ≤ ep := by
      obtain ⟨after, saved, le⟩ := R9.issueModeEpochNeverBackwards r limits (config 0) n i row found (n+1) (Nat.le_succ n)
      exact Nat.le_trans le (bounded after saved)
    have previous := ih before
    cases sender : r.senderEvent n with
    | some a => rw [((r.senderMoveAt n a).mp sender).2.1]; exact previous
    | none =>
      have valid := r.valid n
      rw [sender] at valid
      have step : RuleRunner.Step Original (r.state n) (r.owner n) (r.event n) (r.state (n+1)) :=
        by simpa only [Runner.policy, ite_self] using valid.1
      cases typedChange step (config n) with
      | stable snapshots proposals =>
        intro duty
        exact ⟨(congrFun snapshots _).trans (previous duty).1, (congrFun proposals _).trans (previous duty).2⟩
      | fence owner old target row next label seen stored stamp written =>
        rw [written]
        apply typedFenceEmpty _ _ _ _ _ _ _ previous
        intro same eq _
        subst owner
        have le := bounded next stored
        omega
      | record owner epoch duty record allowed written =>
        rw [written]
        apply typedRecordEmpty _ _ _ _ _ _ _ previous
        by_cases same : i = owner
        · subst owner
          refine Or.inr (fun exactEpoch => ?_)
          subst epoch
          obtain ⟨_, _, stamp, _, target, phase, _⟩ := allowed
          obtain ⟨row, seen, epoch⟩ := drainingUsesDispatchEpoch r boot limits (config 0) n i (ep+1)
            ⟨⟨.a2, target, phase⟩, stamp⟩
          have le := before row seen
          omega
        · exact Or.inl same

private theorem typedMissingAtTodoCut (s : RuleRunner.State) (i ep : Nat) (row : Issue)
    (seen : (world s).dispatch.issues i = some row) (todo : row.row.status = .todo)
    (empty : TypedEmpty s.native.dutyDrain i ep) (duty : NativeDuties.Duty) :
    s.native.dutyDrain.cut s.fleet i .a2 ep duty = none := by
  simp [NativeDutyDrain.State.cut, (empty duty).1, todoHasNoEligibleDuty s i row seen todo duty]

private theorem matchingTodoCannotRecord (s : RuleRunner.State) (i ep : Nat) (duty : NativeDuties.Duty)
    (record : NativeDutyDrain.Disposition) (allowed : s.dutyDrainMayRecord i ep duty record) (row : Issue)
    (seen : (world s).dispatch.issues i = some row) (todo : row.row.status = .todo)
    (empty : TypedEmpty s.native.dutyDrain i ep) : False := by
  obtain ⟨_, _, _, _, _, _, action⟩ := allowed
  rcases action with ⟨_, allowed⟩ | ⟨_, already, _⟩
  · have noCut := typedMissingAtTodoCut s i ep row seen todo empty duty
    cases allowed with
    | handled _ visible _ | cancelled _ visible _ | carry _ _ visible _ _ =>
      rw [noCut] at visible
      cases visible
  · rw [(empty duty).2] at already
    cases already

theorem todoDrainTypedCoverage (r : Runner Original) (boot : Boots r) (limits : Limits)
    (config : ∀ n, (r.state n).native.limits = some limits) (res : Admission.Reservation)
    {id fence epoch : Nat} {old target : Mode} (drain : PermanentGrantDrain r res id fence epoch old target) :
    ∀ n ≥ fence+1, (r.state n).native.dutyDrain.covered (timed (r.state n)) res.key.issue old (epoch-1) := by
  cases old
  · obtain ⟨row, found, todo⟩ := drain.todoBefore
    obtain ⟨stampRow, _, visible, stamp, window⟩ := drain.stampAtFence
    have same := Option.some.inj (visible.symm.trans found)
    subst stampRow
    have exactOld : epoch-1 = row.modeEpoch := by omega
    rw [exactOld]
    have selected : IssueFenceAt r res.key.issue row.modeEpoch fence .a1 target :=
      ⟨fenceUsesExactOldMode r fence res.key.issue .a1 target (config fence) drain.fenceLabel
        (drain.phase (fence+1) (Nat.le_refl _)), window.epoch.trans window.rowEpoch.symm, drain.fenceLabel⟩
    refine Proofs.R9BSilent.todoLegacyDrainIsCovered r boot limits config fence res.key.issue target row found todo selected ?_
    intro m later
    obtain ⟨visibleRow, seen, mode⟩ := drain.rowEpochAt m later
    exact ⟨visibleRow, seen, mode.trans stamp.symm⟩
  · obtain ⟨row, found, todo⟩ := drain.todoBefore
    obtain ⟨stampRow, _, visible, stamp, _⟩ := drain.stampAtFence
    have same := Option.some.inj (visible.symm.trans found)
    subst stampRow
    have exactOld : epoch-1 = row.modeEpoch := by omega
    rw [exactOld]
    have empty := typedRowsBeforeOldEpoch r boot limits config fence res.key.issue row.modeEpoch (by
      intro other seen
      have eq := Option.some.inj (seen.symm.trans found)
      subst other
      exact Nat.le_refl _)
    have never (n : Nat) (later : fence ≤ n) : TypedEmpty (r.state n).native.dutyDrain res.key.issue row.modeEpoch := by
      obtain ⟨steps, rfl⟩ := Nat.exists_eq_add_of_le later
      clear later
      induction steps with
      | zero => exact empty
      | succ k ih =>
        let j := fence+k
        have preTodo : ∃ x, (world (r.state j)).dispatch.issues res.key.issue = some x ∧ x.row.status = .todo := by
          cases k with
          | zero => exact ⟨row, found, todo⟩
          | succ k => exact drain.todo j (by dsimp [j]; omega)
        obtain ⟨x, seen, stillTodo⟩ := preTodo
        cases sender : r.senderEvent j with
        | some a =>
          change TypedEmpty (r.state (j+1)).native.dutyDrain res.key.issue row.modeEpoch
          rw [((r.senderMoveAt j a).mp sender).2.1]
          exact ih
        | none =>
          have actual := r.valid j
          rw [sender] at actual
          have step : RuleRunner.Step Original (r.state j) (r.owner j) (r.event j) (r.state (j+1)) :=
            by simpa only [Runner.policy, ite_self] using actual.1
          change TypedEmpty (r.state (j+1)).native.dutyDrain res.key.issue row.modeEpoch
          cases typedChange step (config j) with
          | stable snapshots proposals =>
            intro duty
            exact ⟨(congrFun snapshots _).trans (ih duty).1, (congrFun proposals _).trans (ih duty).2⟩
          | fence owner _ _ _ _ _ _ _ _ written =>
            rw [written]
            apply typedFenceEmpty _ _ _ _ _ _ _ ih
            intro same _ duty
            subst owner
            exact todoHasNoEligibleDuty (r.state j) res.key.issue _ seen stillTodo duty
          | record owner ep duty record allowed written =>
            rw [written]
            apply typedRecordEmpty _ _ _ _ _ _ _ ih
            by_cases same : res.key.issue = owner
            · subst owner
              refine Or.inr (fun gen => ?_)
              rw [← gen] at allowed
              exact matchingTodoCannotRecord (r.state j) res.key.issue row.modeEpoch duty record allowed x seen stillTodo ih
            · exact Or.inl same
    intro n later
    have blank := never n (by omega)
    obtain ⟨x, seen, staysTodo⟩ := drain.todo n later
    constructor
    · intro duty debt prior
      rw [typedMissingAtTodoCut (r.state n) res.key.issue row.modeEpoch x seen staysTodo blank duty] at prior
      cases prior
    · intro duty record prior
      rw [(blank duty).2] at prior
      cases prior

#print axioms TypedEmpty
#print axioms typedChange
#print axioms typedRowsBeforeOldEpoch
#print axioms todoDrainTypedCoverage

end Engine.V7.Contracts.Proofs.Outbox

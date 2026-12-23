import Engine.Proofs.R12b2.ClockPolicy
import Engine.Proofs.R12b2.ModeControl
import Engine.Proofs.R12b2.Violations
import Engine.Proofs.R12b2.ModeDutyFrame
import Engine.NativeDrainControls

namespace Engine.V7.Proofs.R12b2

open Engine.V6 Contracts

private def key : EscalationKey := ⟨0, 0⟩
private def row : Issue := { row := ⟨.in_progress, true, ⟨2, 0⟩⟩ }
private def fencedRow : Issue := { row with modeEpoch := 1 }
private def attempt : Attempt := ⟨key, .architect, .pending⟩
private def ticket : TimedFleet.StartClock := ⟨key, .architect, 1⟩
private def intent : OpaqueModeDrain.Effect := ⟨3, .start, .a2, 0⟩

private def before (merge : OpaqueMerge.State) : RuleRunner.State := RuleRunner.grantLaunchState merge 5

private def fenced (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := before merge
  let control : NativeDrain.Control := { phase := .draining .a2 .a1, epoch := 1 }
  { s with
    fleet := NativeDrain.reflect s.fleet 0 row .a2 1
    native := { s.native with drain := s.native.drain.setControl 0 control }
    gap := s.gap.map fun cursor => { cursor with published := cursor.published + 1 } }

private def sent (merge : OpaqueMerge.State) : TimedFleet.State :=
  let s := fenced merge
  let w := world s
  let daemon := { w.daemon with runtimeOutbox := put w.daemon.runtimeOutbox 3 (some key) }
  let engine := { s.fleet.fleet.engine with world := { w with daemon } }
  { s.fleet with
    fleet := { s.fleet.fleet with engine }
    sent := put s.fleet.sent 3 (some ()) }

private theorem fence (rules : Rules) (merge : OpaqueMerge.State) :
    RuleRunner.Step rules (before merge) .dispatch (.drain (.fence 0 .a1)) (fenced merge) := by
  let s := before merge
  have underlying : NativeDrain.Step s.native.drain s.fleet .dispatch (.fence 0 .a1)
      (fenced merge).native.drain (fenced merge).fleet :=
    .fence _ _ 0 row .a2 .a1 rfl (by decide : OpaqueModeDrain.Process.running ≠ .crashed) rfl rfl rfl (by decide)
  have noDebt : ∀ duty, NativeDutyDrain.source s.fleet duty = none := by intro duty; cases duty <;> rfl
  have same : rules.afterNativeDutyDrain s 0 (fenced merge).fleet (.fence 0 .a1) = s.native.dutyDrain := by
    change (if rules.dropsDutyHandover then s.native.dutyDrain else
      ({} : NativeDutyDrain.State).fence s.fleet 0 .a2 0) = {}
    rw [emptyDutyFence s.fleet 0 0 noDebt]
    split <;> rfl
  have step := RuleRunner.Step.drain (rules := rules) s rfl underlying
    (by intro i h; cases h) (Or.inr (Or.inr (by intro h; cases h)))
  simpa only [same] using step

private theorem actualSend (merge : OpaqueMerge.State) :
    TimedFleet.Step (fenced merge).fleet .daemon (.send 3) (sent merge) :=
  .send _ _ ticket _ ⟨rfl, rfl, rfl⟩ (.engine _ _ _ _ (.engine _ _ _ _
    (.sendStart _ 3 attempt fencedRow rfl rfl rfl rfl) rfl) trivial ⟨0, rfl⟩)

private theorem launchPrefix (merge : OpaqueMerge.State) (n : Nat) (within : n ≤ 5) :
    RuleRunner.Path Original (RuleRunner.grantLaunchState merge 0) (RuleRunner.grantLaunchState merge n) := by
  induction n with
  | zero => exact .initial
  | succ n ih => exact .next (ih (by omega)) (RuleRunner.grantLaunchStep merge n (by omega))

/-- Boot makes a real .a2 start intent. A native fence keeps the durable old
stamp and the daemon intent, but the composed original must reject the send. -/
theorem bootedStaleStartGrantQueue (merge : OpaqueMerge.State) :
    ∃ cut : RuleRunner.State, ∃ after : TimedFleet.State,
      RuleRunner.Path Original (RuleRunner.grantLaunchState merge 0) cut ∧
      cut.native.limits = some {} ∧
      (cut.native.drain.rows 0).effects (.start, 3) = some intent ∧
      (world cut).dispatch.issues 0 = some fencedRow ∧ intent.epoch < fencedRow.modeEpoch ∧
      TimedFleet.Step cut.fleet .daemon (.send 3) after ∧
      NativeDrain.captureCommit cut.fleet after (.send 3) 0 (.start, 3) = true ∧
      NativeDrain.captureQueue cut.native.drain cut.fleet after (.send 3) 0 (.executionGrant, 3) =
        some { intent with kind := .executionGrant } ∧
      ¬ cut.native.drain.permitsFleet cut.fleet (.send 3) after .original := by
  refine ⟨fenced merge, sent merge, .next (launchPrefix merge 5 (by decide)) (fence Original merge),
    rfl, rfl, rfl, by decide, actualSend merge, rfl, rfl, ?_⟩
  intro gate
  exact staleStartBlockedByGrantQueue (effect := intent) (row := fencedRow) rfl rfl rfl (by decide) rfl
    (fun address entry capture => (gate.2.1 0 address entry capture).2.2)

private def unchecked : Rules := { mode := .uncheckedEpoch }

private theorem relaxedCapture {s : RuleRunner.State} {e f}
    (gate : Original.permitsDrainFleet s e f) : unchecked.permitsDrainFleet s e f := by
  cases configured : s.native.limits with
  | none => simp [RuleRunner.Rules.permitsDrainFleet, configured]
  | some limits =>
    simp only [RuleRunner.Rules.permitsDrainFleet, configured] at gate ⊢
    refine ⟨gate.1, ?_, ?_⟩
    · intro i addr effect captured
      obtain ⟨address, fresh, issue, rowAt, active⟩ := gate.2.1 i addr effect captured
      exact ⟨address, fresh, issue, rowAt, Or.inl active⟩
    · intro i addr commit
      obtain ⟨recorded, blank⟩ := gate.2.2 i addr commit
      refine ⟨?_, blank⟩
      intro effect stored
      obtain ⟨issue, rowAt, active, receipt, disposition, mode⟩ := recorded effect stored
      have valid := active.resolve_right (by intro bypass; cases bypass.1)
      exact ⟨issue, rowAt, Or.inl valid, receipt, disposition, mode⟩

private theorem retagFleet {s t : RuleRunner.State} {p e}
    (edge : RuleRunner.Step Original s p (.fleet e) t) : RuleRunner.Step unchecked s p (.fleet e) t := by
  cases edge with
  | fleet move mode gap allows parent native drain =>
    exact .fleet _ move mode gap allows parent native (relaxedCapture drain)
  | admission move mode gap allows parent native drain =>
    exact .admission _ move mode gap allows parent native (relaxedCapture drain)
  | parent move mode gap allows native drain =>
    exact .parent _ move mode gap allows native (relaxedCapture drain)

private theorem retagEligibility {s t : RuleRunner.State} {p verdict}
    (edge : RuleRunner.Step Original s p (.eligibility verdict) t) :
    RuleRunner.Step unchecked s p (.eligibility verdict) t := by
  cases edge
  expose_names
  exact .eligibility _ _ authorized publish payload applied keepsMode (relaxedCapture drain)

private theorem uncheckedLaunch (merge : OpaqueMerge.State) (n : Nat) (within : n < 5) :
    RuleRunner.Step unchecked (RuleRunner.grantLaunchState merge n) (RuleRunner.grantLaunchOwner n)
      (RuleRunner.grantLaunchEvent n) (RuleRunner.grantLaunchState merge (n + 1)) := by
  rcases n with _ | _ | _ | _ | _ | n
  · exact retagFleet (RuleRunner.grantLaunchStep merge 0 (by decide))
  · exact retagEligibility (RuleRunner.grantLaunchStep merge 1 (by decide))
  · exact retagFleet (RuleRunner.grantLaunchStep merge 2 (by decide))
  · exact retagFleet (RuleRunner.grantLaunchStep merge 3 (by decide))
  · exact retagFleet (RuleRunner.grantLaunchStep merge 4 (by decide))
  · omega

private theorem uncheckedPrefix (merge : OpaqueMerge.State) (n : Nat) (within : n ≤ 5) :
    RuleRunner.Path unchecked (RuleRunner.grantLaunchState merge 0) (RuleRunner.grantLaunchState merge n) := by
  induction n with
  | zero => exact .initial
  | succ n ih => exact .next (ih (by omega)) (uncheckedLaunch merge n (by omega))

private theorem uncheckedDrain (merge : OpaqueMerge.State) :
    unchecked.permitsDrainFleet (fenced merge) (.send 3) (sent merge) := by
  let s := fenced merge
  have stale : NativeDrain.StaleStartSend s.native.drain s.fleet (sent merge) (.send 3) 0 intent :=
    ⟨rfl, rfl, rfl, rfl, (by decide : OpaqueModeDrain.Process.running ≠ .crashed), Nat.lt_succ_self 0⟩
  refine ⟨fun _ x found => ⟨x, found, rfl, rfl⟩, ?_, ?_⟩
  · rintro i ⟨kind, id⟩ effect queued
    cases kind <;> try cases queued
    by_cases atId : id = 3
    · subst id
      by_cases atIssue : i = 0
      · subst i
        have exact : ({ intent with kind := .executionGrant } : OpaqueModeDrain.Effect) = effect :=
          Option.some.inj queued
        subst effect
        exact ⟨rfl, rfl, fencedRow, rfl, Or.inr ⟨intent, rfl, rfl, stale⟩⟩
      · simp [NativeDrain.captureQueue] at queued
        have found : (NativeDrain.world (fenced merge).fleet).daemon.attempts 3 = some attempt := rfl
        rw [found] at queued
        generalize entry : ((fenced merge).native.drain.rows i).effects (.start, 3) = stored at queued
        cases stored with
        | none => cases queued
        | some record =>
          change (if (0 : IssueId) = i ∧ (sent merge).sent 3 = some () then
            some { record with kind := .executionGrant } else none) = some effect at queued
          simp [Ne.symm atIssue] at queued
    · simp [NativeDrain.captureQueue, atId] at queued
  · rintro i ⟨kind, id⟩ committed
    cases kind <;> try cases committed
    have atId : id = 3 := by
      by_cases same : id = 3
      · exact same
      · simp [NativeDrain.captureCommit, Ne.symm same] at committed
    subst id
    have atIssue : i = 0 := by
      change decide (0 = i ∧ some key = some key) = true at committed
      simpa [eq_comm] using committed
    subst i
    refine ⟨?_, fun h => by cases h⟩
    intro effect stored
    have exact : intent = effect := Option.some.inj stored
    subst effect
    exact ⟨fencedRow, rfl, Or.inr ⟨rfl, rfl, stale⟩, rfl, rfl, rfl⟩

private def applied (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := fenced merge
  { s with fleet := sent merge, native := s.native.captureFleet s.fleet (.send 3) (sent merge) }

private theorem uncheckedSend (merge : OpaqueMerge.State) :
    RuleRunner.Step unchecked (fenced merge) .daemon (.fleet (.send 3)) (applied merge) := by
  let s := fenced merge
  have native : unchecked.permitsNativeFleet s (.send 3) (sent merge) := by
    refine ⟨trivial, trivial, ?_⟩
    intro a known
    have exact : attempt = a := Option.some.inj known
    subst a
    exact ⟨Or.inl ⟨fencedRow, rfl, rfl, Or.inl rfl⟩, RuleRunner.Rules.permitsEpochZero unchecked _ _ rfl⟩
  exact .fleet s (.native (actualSend merge)) (by intro i h; cases h) rfl (Or.inl rfl)
    (Or.inl rfl) native (uncheckedDrain merge)

/-- Both profiles reach the same booted prefix. The mutation applies the real
stale send and records the old stamp at the start receipt and its derived grant. -/
theorem bootedNativeStaleSendFork (merge : OpaqueMerge.State) :
    ∃ cut bad : RuleRunner.State,
      RuleRunner.Path Original (RuleRunner.grantLaunchState merge 0) cut ∧
      RuleRunner.Path unchecked (RuleRunner.grantLaunchState merge 0) cut ∧
      RuleRunner.Step unchecked cut .daemon (.fleet (.send 3)) bad ∧
      (cut.native.drain.rows 0).effects (.start, 3) = some intent ∧
      (world cut).dispatch.issues 0 = some fencedRow ∧ intent.epoch < fencedRow.modeEpoch ∧
      (world bad).daemon.runtimeOutbox 3 = some key ∧
      (bad.native.drain.rows 0).receipts (.start, 3) = some intent.epoch ∧
      (bad.native.drain.rows 0).effects (.executionGrant, 3) = some { intent with kind := .executionGrant } := by
  exact ⟨fenced merge, applied merge, .next (launchPrefix merge 5 (by decide)) (fence Original merge),
    .next (uncheckedPrefix merge 5 (by decide)) (fence unchecked merge), uncheckedSend merge,
    rfl, rfl, Nat.lt_succ_self 0, rfl, rfl, rfl⟩

private def nextTick (s : RuleRunner.State) : RuleRunner.State :=
  let next := { s.fleet with now := s.fleet.now + 1 }
  { s with fleet := next, native := s.native.captureFleet s.fleet .tick next }

private def tail (merge : OpaqueMerge.State) : Nat → RuleRunner.State
  | 0 => applied merge
  | n + 1 => nextTick (tail merge n)

private theorem tailFrame (merge : OpaqueMerge.State) (n : Nat) :
    (tail merge n).native.limits = some {} ∧ (tail merge n).native.pendingInput = none ∧
    (tail merge n).gap = none ∧ (tail merge n).modeIssue = none := by
  induction n with
  | zero => exact ⟨rfl, rfl, rfl, rfl⟩
  | succ n ih => exact ih

private theorem unattachedTick (rules : Rules) (s : RuleRunner.State)
    (configured : s.native.limits = some {}) (empty : s.native.pendingInput = none)
    (gap : s.gap = none) (unattached : s.modeIssue = none) :
    RuleRunner.Step rules s .daemon (.fleet .tick) (nextTick s) := by
  have drain : rules.permitsDrainFleet s .tick { s.fleet with now := s.fleet.now + 1 } := by
    unfold RuleRunner.Rules.permitsDrainFleet
    rw [configured]
    refine ⟨fun _ x found => ⟨x, found, rfl, rfl⟩, ?_, ?_⟩
    · rintro _ ⟨kind, _⟩ _ no; cases kind <;> cases no
    · rintro _ ⟨kind, _⟩ no; cases kind <;> cases no
  have native : rules.permitsNativeFleet s .tick { s.fleet with now := s.fleet.now + 1 } := by
    unfold RuleRunner.Rules.permitsNativeFleet
    rw [configured]
    change rules.allowsNormal s.native ∧ True
    exact ⟨by unfold RuleRunner.Rules.allowsNormal; rw [empty]; trivial, trivial⟩
  exact .fleet s (.native (.tick _))
    (by intro i h; rw [unattached] at h; cases h) gap trivial
    (Or.inr (by cases rules.parent <;> trivial)) native drain

private theorem tailTick (merge : OpaqueMerge.State) (n : Nat) :
    RuleRunner.Step unchecked (tail merge n) .daemon (.fleet .tick) (tail merge (n + 1)) := by
  obtain ⟨configured, empty, gap, unattached⟩ := tailFrame merge n
  exact unattachedTick unchecked (tail merge n) configured empty gap unattached

private def badState (merge : OpaqueMerge.State) : Nat → RuleRunner.State
  | 0 => RuleRunner.grantLaunchState merge 0
  | 1 => RuleRunner.grantLaunchState merge 1
  | 2 => RuleRunner.grantLaunchState merge 2
  | 3 => RuleRunner.grantLaunchState merge 3
  | 4 => RuleRunner.grantLaunchState merge 4
  | 5 => RuleRunner.grantLaunchState merge 5
  | 6 => fenced merge
  | n + 7 => tail merge n

private def badLabel : Nat → RuleRunner.Event
  | 0 => RuleRunner.grantLaunchEvent 0
  | 1 => RuleRunner.grantLaunchEvent 1
  | 2 => RuleRunner.grantLaunchEvent 2
  | 3 => RuleRunner.grantLaunchEvent 3
  | 4 => RuleRunner.grantLaunchEvent 4
  | 5 => .drain (.fence 0 .a1)
  | 6 => .fleet (.send 3)
  | _ => .fleet .tick

private def badOwner : Nat → Part
  | 0 | 1 | 3 | 5 => .dispatch
  | _ => .daemon

private def badRun (merge : OpaqueMerge.State) : Runner unchecked where
  state := badState merge
  event := badLabel
  owner := badOwner
  sender _ := {}
  senderEvent _ := none
  valid n := by
    simp only [Nat.not_lt_zero, ite_false, ComposedStep]
    rcases n with _ | _ | _ | _ | _ | _ | _ | n
    · exact ⟨uncheckedLaunch merge 0 (by decide), trivial, Or.inr (Or.inl trivial)⟩
    · exact ⟨uncheckedLaunch merge 1 (by decide), trivial, Or.inr (Or.inl trivial)⟩
    · exact ⟨uncheckedLaunch merge 2 (by decide), trivial, Or.inr (Or.inl trivial)⟩
    · exact ⟨uncheckedLaunch merge 3 (by decide), trivial, Or.inr (Or.inl trivial)⟩
    · exact ⟨uncheckedLaunch merge 4 (by decide), trivial, Or.inr (Or.inl trivial)⟩
    · exact ⟨fence unchecked merge, trivial, Or.inr (Or.inl trivial)⟩
    · exact ⟨uncheckedSend merge, trivial, Or.inr (Or.inl trivial)⟩
    · refine ⟨tailTick merge n, trivial, Or.inr (Or.inl ?_)⟩
      change unchecked.allowsNormal (tail merge n).native
      unfold RuleRunner.Rules.allowsNormal
      rw [(tailFrame merge n).2.1]
      trivial

private def createInput : Input := .dispatch (.base (.engine (.engine (.create 0))))
private def verdictInput : Input := .eligibility RuleRunner.grantLaunchVerdict
private def badInputs : InputTrace :=
  ⟨fun n => match n with | 0 => some createInput | 1 => some verdictInput | _ => none,
  fun n => match n with | 0 => some 0 | 1 => some 1 | _ => none, {}⟩

private theorem onlyInputs {n input} (found : badInputs.at n = some input) :
    input = createInput ∨ input = verdictInput := by
  rcases n with _ | _ | n <;> simp [badInputs, InputTrace.at] at found
  · exact Or.inl found.symm
  · exact Or.inr found.symm

private theorem noIngress (n : Nat) (e : RuleRunner.Ingress) : badLabel n ≠ .ingress e := by
  rcases n with _ | _ | _ | _ | _ | _ | _ | n <;> intro h <;> cases h

private theorem noRequest (n : Nat) (e : RequestTransport.Event) : badLabel n ≠ .request e := by
  rcases n with _ | _ | _ | _ | _ | _ | _ | n <;> intro h <;> cases h

private theorem typedInputsFit (merge : OpaqueMerge.State) : NativeInputsFit (badRun merge) badInputs := by
  constructor
  · intro n entry found
    rcases n with _ | _ | _ | _ | _ | _ | _ | n <;> try cases found
    all_goals rfl
  · intro n entry native found
    rcases onlyInputs found with rfl | rfl
    · cases native
    · rcases n with _ | _ | n <;> first | rfl | cases found

private theorem badFitsInputs (merge : OpaqueMerge.State) : FitsInputs (badRun merge) badInputs := by
  refine ⟨typedInputsFit merge, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, rfl⟩
  · intro n id
    constructor
    · intro found
      rcases onlyInputs found with h | h <;> cases h
    · exact fun h => (noIngress n _ h).elim
  · intro n stop
    constructor
    · intro found
      rcases onlyInputs found with h | h <;> cases h
    · exact fun h => (noIngress n _ h).elim
  · intro n id seen
    rcases n with _ | _ | _ | _ | _ | _ | _ | n <;> cases seen
  · intro n ask seen
    rcases n with _ | _ | _ | _ | _ | _ | _ | n <;> cases seen
  · intro n ep seen
    rcases n with _ | _ | _ | _ | _ | _ | _ | n <;> cases seen
  · intro n ep
    constructor
    · intro found
      rcases onlyInputs found with h | h <;> cases h
    · intro found
      rcases n with _ | _ | _ | _ | _ | _ | _ | n <;> cases found
  · exact fun n id h => (noRequest n (.lose id) h).elim
  · intro n found
    rcases n with _ | _ | _ | _ | _ | _ | _ | n <;> cases found
  · intro n e _ owner _
    rcases n with _ | _ | _ | _ | _ | _ | _ | n <;> cases owner
  · intro n req found; cases found
  · intro n req found; cases found
  · intro n req found; cases found
  · intro n e owner _
    rcases n with _ | _ | _ | _ | _ | _ | _ | n <;> cases owner
  · intro n e owner seen command
    rcases n with _ | _ | _ | _ | _ | _ | _ | n <;> try cases owner
    all_goals cases seen <;> first | rfl | cases command
  · intro index command found _
    rcases index with _ | _ | index
    · exact ⟨0, rfl⟩
    · exact ⟨1, rfl⟩
    · cases found
  · intro n index found
    rcases n with _ | _ | n
    · have same : (0 : Nat) = index := Option.some.inj found
      subst index
      intro bad; cases bad
    · have same : (1 : Nat) = index := Option.some.inj found
      subst index
      intro bad; cases bad
    · cases found
  · intro n m i j ordered found next
    rcases n with _ | _ | n <;> rcases m with _ | _ | m <;>
      simp [badInputs] at found next <;> omega

private theorem badCausalInputs (merge : OpaqueMerge.State) : CausalInputs (badRun merge) badInputs := by
  refine ⟨badFitsInputs merge, ?_, ?_, ?_⟩
  · exact fun n id h => (noIngress n (.ready id) h).elim
  · exact fun n stop h => (noIngress n (.stopFeed stop) h).elim
  · intro n req found
    rcases onlyInputs found with h | h <;> cases h

/-- The actual receipt falsifies the exact ModeFence proposition. The infinite
clock extension makes this a Runner, not a claim about Temporal service. -/
theorem bootedNativeStaleSendRefutesModeFence (merge : OpaqueMerge.State) :
    ∃ (r : Runner unchecked) (input : InputTrace), Boots r ∧ CausalInputs r input ∧ r.originalUntil = 0 ∧
      ((project r input).modeLedger 6 0).effects (.start, 3) = some intent ∧
      (world (r.state 6)).dispatch.issues 0 = some fencedRow ∧ intent.epoch < fencedRow.modeEpoch ∧
      AppliedFleetEffect r 6 0 3 .start ∧ (project r input).effectAt 6 0 intent ∧ ¬ ModeFence r (project r input) := by
  let r := badRun merge
  refine ⟨r, badInputs, ?_, badCausalInputs merge, rfl, rfl, rfl, Nat.lt_succ_self 0, ?_, ?_⟩
  · exact ⟨⟨_, _, _, rfl⟩, ⟨.a2, rfl⟩, (by intro c h; cases h),
      (by intro c h; cases h), rfl, rfl⟩
  · exact Or.inl ⟨rfl, attempt, rfl, rfl, rfl⟩
  · have effect : (project r badInputs).effectAt 6 0 intent :=
      (projectedModeReceipt r badInputs 6 0 (.send 3) intent rfl rfl).mpr ⟨rfl, rfl⟩
    exact ⟨effect, unstampedReceiptRefutesModeFence (row := fencedRow) rfl (Nat.lt_succ_self 0) rfl effect⟩

private def authorizedCancellation (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := fenced merge
  let d := s.native.drain
  { s with native := { s.native with drain := d.setRows 0 {
      d.rows 0 with startCancellation := put (d.rows 0).startCancellation 3 (some 1) } } }

private def cancelledStart (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := authorizedCancellation merge
  let d := s.native.drain
  { s with
    fleet := NativeDrain.retireStart s.fleet 3 ticket
    native := { s.native with drain := d.setRows 0 ((d.rows 0).dispose (.start, 3) .cancelled) } }

private theorem preSendAuthorizesCancellation (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (fenced merge) .dispatch (.drain (.authorizeStartCancellation 0 3))
      (authorizedCancellation merge) := by
  let s := fenced merge
  have edge : NativeDrain.Step s.native.drain s.fleet .dispatch (.authorizeStartCancellation 0 3)
      (authorizedCancellation merge).native.drain s.fleet :=
    .authorizeStartCancellation _ _ 0 3 intent ticket
      ⟨(by decide : OpaqueModeDrain.Process.running ≠ .crashed), .a2, .a1, rfl⟩
      ⟨⟨rfl, rfl, rfl, by decide⟩, rfl⟩ ⟨rfl, rfl, rfl⟩ rfl rfl rfl
  exact .drain s rfl edge (by intro _ noneIsSome; cases noneIsSome) (Or.inr (Or.inl rfl))

private theorem preSendCancels (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (authorizedCancellation merge) .daemon (.drain (.cancelStart 0 3))
      (cancelledStart merge) := by
  let s := authorizedCancellation merge
  have edge : NativeDrain.Step s.native.drain s.fleet .daemon (.cancelStart 0 3)
      (cancelledStart merge).native.drain (cancelledStart merge).fleet :=
    .cancelStart _ _ 0 3 intent ticket ⟨(by decide : OpaqueModeDrain.Process.running ≠ .crashed), .a2, .a1, rfl⟩
      ⟨⟨rfl, rfl, rfl, by decide⟩, rfl⟩ rfl ⟨rfl, rfl, rfl⟩ rfl rfl
  exact .drain s rfl edge (by intro _ noneIsSome; cases noneIsSome) (Or.inr (Or.inl rfl))

/-- Original and mutant leave the same stale unsent intent by real edges:
the original ends it through typed cancellation, while the mutant sends it. -/
theorem nativeSendForkWithActualCancellation (merge : OpaqueMerge.State) :
    ∃ cut marked cancelled bad : RuleRunner.State,
      RuleRunner.Path Original (RuleRunner.grantLaunchState merge 0) cut ∧
      RuleRunner.Path unchecked (RuleRunner.grantLaunchState merge 0) cut ∧
      cut.native.limits = some {} ∧ (cut.native.drain.rows 0).effects (.start, 3) = some intent ∧
      (world cut).dispatch.issues 0 = some fencedRow ∧ intent.epoch < fencedRow.modeEpoch ∧
      RuleRunner.Step Original cut .dispatch (.drain (.authorizeStartCancellation 0 3)) marked ∧
      RuleRunner.Step Original marked .daemon (.drain (.cancelStart 0 3)) cancelled ∧
      (cancelled.native.drain.rows 0).dispositions (.start, 3) = some .cancelled ∧
      (world cancelled).daemon.runtimeOutbox 3 = none ∧
      RuleRunner.Step unchecked cut .daemon (.fleet (.send 3)) bad ∧
      (bad.native.drain.rows 0).receipts (.start, 3) = some intent.epoch := by
  exact ⟨fenced merge, authorizedCancellation merge, cancelledStart merge, applied merge,
    .next (launchPrefix merge 5 (by decide)) (fence Original merge),
    .next (uncheckedPrefix merge 5 (by decide)) (fence unchecked merge),
    rfl, rfl, rfl, Nat.lt_succ_self 0, preSendAuthorizesCancellation merge, preSendCancels merge,
    rfl, rfl, uncheckedSend merge, rfl⟩

#print axioms nativeSendForkWithActualCancellation

private def refusedStale (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := applied merge
  let t := { s.fleet with
    fleet := s.fleet.afterFailure 3 ticket .runtimeRefused
    results := put s.fleet.results 3 (some (.runtimeRefused s.fleet.now)) }
  { s with fleet := t, native := s.native.captureFleet s.fleet (.runtimeRefused 3) t }

private theorem refuseStaleRuntime (merge : OpaqueMerge.State) :
    RuleRunner.Step unchecked (applied merge) .daemon (.fleet (.runtimeRefused 3)) (refusedStale merge) := by
  let s := applied merge
  let t := (refusedStale merge).fleet
  have actual : TimedFleet.Step s.fleet .daemon (.runtimeRefused 3) t :=
    .runtimeRefused s.fleet 3 ticket ⟨rfl, rfl, rfl⟩ rfl
  have timing : unchecked.permitsNativeFleet s (.runtimeRefused 3) t := by
    refine ⟨trivial, ?_⟩
    rintro ⟨_, frame, _⟩
    cases frame
  have drain : unchecked.permitsDrainFleet s (.runtimeRefused 3) t := by
    refine ⟨fun _ x found => ⟨x, found, rfl, rfl⟩, ?_, ?_⟩
    · rintro _ ⟨kind, _⟩ _ no; cases kind <;> cases no
    · rintro _ ⟨kind, _⟩ no; cases kind <;> cases no
  exact .fleet s (.native actual) (by intro _ no; cases no) rfl trivial (Or.inl rfl) timing drain

private def disposeNativeRow (s : RuleRunner.State) (addr : NativeDrain.Addr) (d : OpaqueModeDrain.Disposition) :
    RuleRunner.State :=
  { s with
    native := { s.native with drain := s.native.drain.setRows 0 ((s.native.drain.rows 0).dispose addr d) }
    gap := s.gap.map fun cursor => { cursor with published := cursor.published + 1 } }

private theorem completesNativeRow (rules : Rules) {s : RuleRunner.State} {addr effect stamp}
    (unattached : s.modeIssue = none) (inDrain : NativeDrain.InDrain s.native.drain s.fleet 0)
    (openRow : NativeDrain.Open s.native.drain 0 addr effect)
    (receipt : (s.native.drain.rows 0).receipts addr = some stamp)
    (old : stamp < (s.native.drain.ledger s.fleet 0).epoch) :
    RuleRunner.Step rules s .dispatch (.drain (.complete 0 addr)) (disposeNativeRow s addr .completed) := by
  have step : NativeDrain.Step s.native.drain s.fleet .dispatch (.complete 0 addr)
      (disposeNativeRow s addr .completed).native.drain s.fleet :=
    .complete _ _ 0 addr effect stamp inDrain openRow receipt old
  exact .drain s rfl step (by intro _ no; rw [unattached] at no; cases no) (Or.inr (Or.inl rfl))

private theorem cancelsNativeRow (rules : Rules) {s : RuleRunner.State} {addr effect}
    (unattached : s.modeIssue = none) (inDrain : NativeDrain.InDrain s.native.drain s.fleet 0)
    (openRow : NativeDrain.Uncommitted s.native.drain 0 addr effect)
    (noStart : addr.1 = .start → ∀ t, s.fleet.pending addr.2 t → t.key.issue ≠ 0)
    (noGrant : ∀ gen, addr.1 = .admissionGrant gen → ¬ NativeDrain.HeldPendingGrant s.fleet 0 addr.2) :
    RuleRunner.Step rules s .dispatch (.drain (.cancel 0 addr)) (disposeNativeRow s addr .cancelled) := by
  have step : NativeDrain.Step s.native.drain s.fleet .dispatch (.cancel 0 addr)
      (disposeNativeRow s addr .cancelled).native.drain s.fleet :=
    .cancel _ _ 0 addr effect inDrain openRow noStart noGrant
  exact .drain s rfl step (by intro _ no; rw [unattached] at no; cases no) (Or.inr (Or.inl rfl))

private def afterBadStart (merge : OpaqueMerge.State) : RuleRunner.State :=
  disposeNativeRow (refusedStale merge) (.start, 3) .completed

private def afterBadExecution (merge : OpaqueMerge.State) : RuleRunner.State :=
  disposeNativeRow (afterBadStart merge) (.executionGrant, 3) .cancelled

private def grantEffect : OpaqueModeDrain.Effect := ⟨3, .admissionGrant 0, .a2, 0⟩
private def grantAddress : NativeDrain.Addr := (.admissionGrant 0, 3)

private def afterBadGrant (merge : OpaqueMerge.State) : RuleRunner.State :=
  disposeNativeRow (afterBadExecution merge) grantAddress .completed

private def afterGoodGrant (merge : OpaqueMerge.State) : RuleRunner.State :=
  disposeNativeRow (cancelledStart merge) grantAddress .completed

/-- The actual late start is not silently dropped from the mutant ledger:
record its failed runtime result, complete that consumed start, and cancel
its distinct derived execution grant. Both arms also settle the existing
admission grant with the same numeric ID at its separate generation address. -/
theorem nativeStaleBothArmsDispose (merge : OpaqueMerge.State) :
    RuleRunner.Step unchecked (applied merge) .daemon (.fleet (.runtimeRefused 3)) (refusedStale merge) ∧
    RuleRunner.Step unchecked (refusedStale merge) .dispatch (.drain (.complete 0 (.start, 3)))
      (afterBadStart merge) ∧
    RuleRunner.Step unchecked (afterBadStart merge) .dispatch (.drain (.cancel 0 (.executionGrant, 3)))
      (afterBadExecution merge) ∧
    RuleRunner.Step unchecked (afterBadExecution merge) .dispatch (.drain (.complete 0 grantAddress))
      (afterBadGrant merge) ∧
    RuleRunner.Step Original (cancelledStart merge) .dispatch (.drain (.complete 0 grantAddress))
      (afterGoodGrant merge) := by
  refine ⟨refuseStaleRuntime merge, ?_, ?_, ?_, ?_⟩
  · exact completesNativeRow unchecked (effect := intent) (stamp := 0) rfl
      ⟨(by decide : OpaqueModeDrain.Process.running ≠ .crashed), .a2, .a1, rfl⟩
      ⟨rfl, rfl, rfl, by decide⟩ rfl (Nat.lt_succ_self 0)
  · exact cancelsNativeRow unchecked (effect := { intent with kind := .executionGrant }) rfl
      ⟨(by decide : OpaqueModeDrain.Process.running ≠ .crashed), .a2, .a1, rfl⟩
      ⟨⟨rfl, rfl, rfl, by decide⟩, rfl⟩ (by intro impossible; cases impossible)
      (by intro _ impossible; cases impossible)
  · exact completesNativeRow unchecked (effect := grantEffect) (stamp := 0) rfl
      ⟨(by decide : OpaqueModeDrain.Process.running ≠ .crashed), .a2, .a1, rfl⟩
      ⟨rfl, rfl, rfl, by decide⟩ rfl (Nat.lt_succ_self 0)
  · exact completesNativeRow Original (effect := grantEffect) (stamp := 0) rfl
      ⟨(by decide : OpaqueModeDrain.Process.running ≠ .crashed), .a2, .a1, rfl⟩
      ⟨rfl, rfl, rfl, by decide⟩ rfl (Nat.lt_succ_self 0)

#print axioms nativeStaleBothArmsDispose

private def switched (s : RuleRunner.State) : RuleRunner.State :=
  { s with
    fleet := NativeDrain.reflect s.fleet 0 fencedRow .a1 1
    native := { s.native with drain := s.native.drain.setControl 0 { phase := .active .a1, epoch := 1 } }
    gap := s.gap.map fun cursor => { cursor with published := cursor.published + 1 } }

private theorem finishNativeAfterDispositions (rules : Rules) {s : RuleRunner.State}
    (notAttached : s.modeIssue = none)
    (draining : (s.native.drain.ledger s.fleet 0).phase = .draining .a2 .a1)
    (available : (s.native.drain.ledger s.fleet 0).process ≠ .crashed)
    (epoch : (s.native.drain.ledger s.fleet 0).epoch = 1)
    (known : (world s).dispatch.issues 0 = some fencedRow)
    (typedEmpty : s.native.dutyDrain = {}) (noSource : ∀ duty, NativeDutyDrain.source s.fleet duty = none)
    (noneHeld : ∀ id, ¬ NativeDrain.HeldPendingGrant s.fleet 0 id)
    (covered : s.native.drain.coveredAtSwitch s.fleet 0 1) :
    RuleRunner.Step rules s .dispatch (.drain (.finishSwitch 0 1 .a1)) (switched s) := by
  have edge := NativeDrain.Step.finishSwitch s.native.drain s.fleet 0 fencedRow .a2 .a1 1
    known available draining epoch rfl covered
  rw [NativeDrain.State.handoverGrantsNoneHeld _ _ _ _ _ noneHeld] at edge
  have duties : rules.permitsNativeDutyDrain s 0 (.finishSwitch 0 1 .a1) := by
    unfold RuleRunner.Rules.permitsNativeDutyDrain RuleRunner.Rules.permitsDutyConclusion
    rw [draining, epoch, typedEmpty]
    exact Or.inr (Or.inr (emptyDutyCoverage s.fleet 0 0 noSource))
  have keepDuties : rules.afterNativeDutyDrain s 0 (switched s).fleet (.finishSwitch 0 1 .a1) =
      s.native.dutyDrain := by
    unfold RuleRunner.Rules.afterNativeDutyDrain RuleRunner.Rules.afterDutyDrain
    rw [draining, epoch, typedEmpty]
    split
    · rfl
    · exact emptyDutyConclusion _ _ _ _ _
  have step := RuleRunner.Step.drain s rfl edge (fun i h => by rw [notAttached] at h; cases h)
    (Or.inr (Or.inr (by rw [notAttached]; intro h; cases h))) duties
  simpa only [keepDuties] using step

private theorem noGrantLeftPending (fault : Bool) (merge : OpaqueMerge.State) :
    ∀ id, ¬ NativeDrain.HeldPendingGrant
      (if fault then afterBadGrant merge else afterGoodGrant merge).fleet 0 id := by
  intro id held
  obtain ⟨res, occupied, same, _, _, _, unanswered, _⟩ := held
  have only : res = ⟨3, key, ⟨1, 0⟩, .needsGrant⟩ := by
    cases fault <;> exact List.eq_of_mem_singleton occupied
  have idEq : id = 3 := same.symm.trans (congrArg Admission.Reservation.id only)
  subst id
  have impossible : (some (.committed _) : Option Admission.Reply) = none := by cases fault <;> exact unanswered
  cases impossible

private theorem effectsAreKnown (fault : Bool) (merge : OpaqueMerge.State) (a : NativeDrain.Addr)
    (e : OpaqueModeDrain.Effect)
    (saved : ((if fault then afterBadGrant merge else afterGoodGrant merge).native.drain.rows 0).effects a = some e) :
    a = (.start, 3) ∨ a = grantAddress ∨ (fault = true ∧ a = (.executionGrant, 3)) := by
  by_cases atStart : a = (.start, 3)
  · exact Or.inl atStart
  by_cases atGrant : a = grantAddress
  · exact Or.inr (Or.inl atGrant)
  by_cases atExecution : a = (.executionGrant, 3)
  · cases fault
    · subst a
      cases saved
    · exact Or.inr (Or.inr ⟨rfl, atExecution⟩)
  obtain ⟨kind, id⟩ := a
  cases kind <;> cases fault <;> try cases saved
  all_goals
    have notID : id ≠ 3 := by
      intro same
      subst id
      first | exact atStart rfl | exact atExecution rfl | exact atGrant rfl | contradiction
    simp [afterBadGrant, afterGoodGrant, afterBadExecution, afterBadStart, refusedStale,
      disposeNativeRow, applied, cancelledStart, authorizedCancellation, fenced, before,
      RuleRunner.grantLaunchState, RuleRunner.NativeState.captureFleet, NativeDrain.State.setRows,
      NativeDrain.State.setControl, NativeDrain.State.afterFleet, NativeDrain.captureQueue, grantAddress,
      NativeDrain.Rows.dispose, put, Ne.symm notID] at saved

private theorem allStaleDispositions (fault : Bool) (merge : OpaqueMerge.State) :
    let s := if fault then afterBadGrant merge else afterGoodGrant merge
    s.native.drain.coveredAtSwitch s.fleet 0 1 := by
  dsimp only
  apply NativeDrain.State.coveredAtSwitchOfNoneHeld _ _ _ _ _ (noGrantLeftPending fault merge)
  intro addr effect found
  have known := effectsAreKnown fault merge addr effect found
  rcases known with rfl | rfl | ⟨rfl, rfl⟩
  · cases fault
    · exact ⟨.cancelled, rfl⟩
    · exact ⟨.completed, rfl⟩
  · cases fault <;> exact ⟨.completed, rfl⟩
  · exact ⟨.cancelled, rfl⟩

private theorem goodSwitch (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (afterGoodGrant merge) .dispatch (.drain (.finishSwitch 0 1 .a1))
      (switched (afterGoodGrant merge)) :=
  finishNativeAfterDispositions Original rfl rfl
    (by decide : OpaqueModeDrain.Process.running ≠ .crashed) rfl rfl rfl
    (by intro duty; cases duty <;> rfl) (noGrantLeftPending false merge) (allStaleDispositions false merge)

private theorem badSwitch (merge : OpaqueMerge.State) :
    RuleRunner.Step unchecked (afterBadGrant merge) .dispatch (.drain (.finishSwitch 0 1 .a1))
      (switched (afterBadGrant merge)) :=
  finishNativeAfterDispositions unchecked rfl rfl
    (by decide : OpaqueModeDrain.Process.running ≠ .crashed) rfl rfl rfl
    (by intro duty; cases duty <;> rfl) (noGrantLeftPending true merge) (allStaleDispositions true merge)

theorem nativeStaleBothArmsFinish (merge : OpaqueMerge.State) :
    (∃ t, RuleRunner.Step Original (afterGoodGrant merge) .dispatch (.drain (.finishSwitch 0 1 .a1)) t ∧
      (t.native.drain.ledger t.fleet 0).phase = .active .a1) ∧
    (∃ t, RuleRunner.Step unchecked (afterBadGrant merge) .dispatch (.drain (.finishSwitch 0 1 .a1)) t ∧
      (t.native.drain.ledger t.fleet 0).phase = .active .a1) :=
  ⟨⟨_, goodSwitch merge, rfl⟩, ⟨_, badSwitch merge, rfl⟩⟩

private def sampleState (fault : Bool) (merge : OpaqueMerge.State) : Nat → RuleRunner.State
  | 0 => RuleRunner.grantLaunchState merge 0
  | 1 => RuleRunner.grantLaunchState merge 1
  | 2 => RuleRunner.grantLaunchState merge 2
  | 3 => RuleRunner.grantLaunchState merge 3
  | 4 => RuleRunner.grantLaunchState merge 4
  | 5 => before merge
  | 6 => fenced merge
  | 7 => if fault then applied merge else authorizedCancellation merge
  | 8 => if fault then refusedStale merge else cancelledStart merge
  | 9 => if fault then afterBadStart merge else afterGoodGrant merge
  | 10 => if fault then afterBadExecution merge else switched (afterGoodGrant merge)
  | 11 => if fault then afterBadGrant merge else nextTick (switched (afterGoodGrant merge))
  | _ => if fault then switched (afterBadGrant merge) else nextTick (nextTick (switched (afterGoodGrant merge)))

private def sampleEvent (fault : Bool) : Nat → RuleRunner.Event
  | 0 => RuleRunner.grantLaunchEvent 0
  | 1 => RuleRunner.grantLaunchEvent 1
  | 2 => RuleRunner.grantLaunchEvent 2
  | 3 => RuleRunner.grantLaunchEvent 3
  | 4 => RuleRunner.grantLaunchEvent 4
  | 5 => .drain (.fence 0 .a1)
  | 6 => if fault then .fleet (.send 3) else .drain (.authorizeStartCancellation 0 3)
  | 7 => if fault then .fleet (.runtimeRefused 3) else .drain (.cancelStart 0 3)
  | 8 => .drain (.complete 0 (if fault then (.start, 3) else grantAddress))
  | 9 => .drain (if fault then .cancel 0 (.executionGrant, 3) else .finishSwitch 0 1 .a1)
  | 10 => if fault then .drain (.complete 0 grantAddress) else .fleet .tick
  | 11 => if fault then .drain (.finishSwitch 0 1 .a1) else .fleet .tick
  | _ => .fleet .tick

private def sampleOwner (fault : Bool) : Nat → Part
  | 0 | 1 | 3 | 5 | 8 | 9 => .dispatch
  | 6 => if fault then .daemon else .dispatch
  | 10 | 11 => if fault then .dispatch else .daemon
  | _ => .daemon

private theorem sampleEdges (merge : OpaqueMerge.State) (n : Nat) (within : n < 12) :
    RuleRunner.Step Original (sampleState false merge n) (sampleOwner false n) (sampleEvent false n)
      (sampleState false merge (n + 1)) ∧
    RuleRunner.Step unchecked (sampleState true merge n) (sampleOwner true n) (sampleEvent true n)
      (sampleState true merge (n + 1)) := by
  obtain ⟨refuse, complete, cancel, finishBadGrant, finishGoodGrant⟩ := nativeStaleBothArmsDispose merge
  rcases n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | n
  · exact ⟨RuleRunner.grantLaunchStep merge 0 (by decide), uncheckedLaunch merge 0 (by decide)⟩
  · exact ⟨RuleRunner.grantLaunchStep merge 1 (by decide), uncheckedLaunch merge 1 (by decide)⟩
  · exact ⟨RuleRunner.grantLaunchStep merge 2 (by decide), uncheckedLaunch merge 2 (by decide)⟩
  · exact ⟨RuleRunner.grantLaunchStep merge 3 (by decide), uncheckedLaunch merge 3 (by decide)⟩
  · exact ⟨RuleRunner.grantLaunchStep merge 4 (by decide), uncheckedLaunch merge 4 (by decide)⟩
  · exact ⟨fence Original merge, fence unchecked merge⟩
  · exact ⟨preSendAuthorizesCancellation merge, uncheckedSend merge⟩
  · exact ⟨preSendCancels merge, refuse⟩
  · exact ⟨finishGoodGrant, complete⟩
  · exact ⟨goodSwitch merge, cancel⟩
  · exact ⟨unattachedTick Original _ rfl rfl rfl rfl, finishBadGrant⟩
  · exact ⟨unattachedTick Original _ rfl rfl rfl rfl, badSwitch merge⟩
  · omega

private def staleScript : InputTrace :=
  FairContinuation.sampleScript badInputs.script (fun _ => true) {}

private theorem staleScriptAt (n : Nat) : staleScript.at n = badInputs.at n := by
  rcases n with _ | _ | n <;> rfl

private theorem sampleCausal {rules : Rules} (r : Runner rules) (fault : Bool)
    (events : ∀ n, r.event n = sampleEvent fault n)
    (owners : ∀ n, r.owner n = sampleOwner fault n)
    (senders : ∀ n, r.senderEvent n = none)
    (configured : (r.state 0).native.limits = some {}) :
    CausalInputs r staleScript := by
  have nativeFit : NativeInputsFit r staleScript := by
    constructor
    · intro n entry found
      rw [events] at found
      rcases n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | n <;>
        cases fault <;> cases found <;> rfl
    · intro n entry typed found
      rw [staleScriptAt] at found
      rcases onlyInputs found with rfl | rfl
      · cases typed
      · rw [events]
        rcases n with _ | _ | n <;> first | rfl | cases found
  have noIngress (n : Nat) (e : RuleRunner.Ingress) : r.event n ≠ .ingress e := by
    rw [events]
    rcases n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | n <;>
      cases fault <;> intro h <;> cases h
  refine ⟨⟨nativeFit, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_,
    FairContinuation.sampleScriptDelivers (fun _ _ _ _ => rfl), FairContinuation.sampleScriptListed,
    FairContinuation.sampleScriptOrdered, configured⟩, ?_, ?_, ?_⟩
  · intro n id
    constructor
    · intro h
      rw [staleScriptAt] at h
      rcases onlyInputs h with h | h <;> cases h
    · exact fun h => (noIngress n _ h).elim
  · intro n stop
    constructor
    · intro h
      rw [staleScriptAt] at h
      rcases onlyInputs h with h | h <;> cases h
    · exact fun h => (noIngress n _ h).elim
  · intro n id h
    unfold Seen at h
    rw [events] at h
    rcases n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | n <;> cases fault <;> cases h
  · intro n id h
    unfold Seen at h
    rw [events] at h
    rcases n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | n <;> cases fault <;> cases h
  · intro n ep h
    unfold Seen at h
    rw [events] at h
    rcases n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | n <;> cases fault <;> cases h
  · intro n ep
    constructor
    · intro h
      rw [staleScriptAt] at h
      rcases onlyInputs h with h | h <;> cases h
    · rw [events]
      rcases n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | n <;>
        cases fault <;> intro h <;> cases h
  · intro n id h
    rw [events] at h
    rcases n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | n <;> cases fault <;> cases h
  · intro n h
    rw [events] at h
    rcases n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | n <;> cases fault <;> cases h
  · intro n e sender _ _
    rw [senders] at sender
    cases sender
  · intro n req h
    rw [senders] at h
    cases h
  · intro n id h
    rw [senders] at h
    cases h
  · intro n id h
    rw [senders] at h
    cases h
  · intro n e part _
    rw [owners] at part
    rcases n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | n <;> cases fault <;> cases part
  · intro n e part seen command
    unfold Seen at seen
    rw [events] at seen
    rw [owners] at part
    rcases n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | n <;> cases fault <;>
      try cases part <;> cases seen <;> first | rfl | cases command
  · exact fun n id h => (noIngress n (.ready id) h).elim
  · exact fun n stop h => (noIngress n (.stopFeed stop) h).elim
  · intro n req h
    rw [staleScriptAt] at h
    rcases onlyInputs h with h | h <;> cases h

#print axioms nativeStaleBothArmsFinish
#print axioms bootedStaleStartGrantQueue
#print axioms bootedNativeStaleSendFork
#print axioms bootedNativeStaleSendRefutesModeFence

end Engine.V7.Proofs.R12b2

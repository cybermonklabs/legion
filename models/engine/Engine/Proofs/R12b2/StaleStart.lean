import Engine.Proofs.R12b2.EmptyFleetServices
import Engine.Proofs.Ownership.ModeFence
import Engine.Proofs.R12b2.ModeControl
import Engine.Proofs.R12b2.Violations
import Engine.Proofs.R12b2.ModeDutyFrame
import Engine.NativeDrainControls

namespace Engine.V7.Proofs.R12b2

open Engine.V6 Contracts FairContinuation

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

private theorem fence (rules : Rules) (merge : OpaqueMerge.State) (fixed : rules.growsDutyCut = false := by rfl) :
    RuleRunner.Step rules (before merge) .dispatch (.drain (.fence 0 .a1)) (fenced merge) := by
  let s := before merge
  have underlying : NativeDrain.Step s.native.drain s.fleet .dispatch (.fence 0 .a1)
      (fenced merge).native.drain (fenced merge).fleet :=
    .fence _ _ 0 row .a2 .a1 rfl (by decide : OpaqueModeDrain.Process.running ≠ .crashed) rfl rfl rfl (by decide)
  have noDebt : ∀ duty, NativeDutyDrain.source s.fleet duty = none := by intro duty; cases duty <;> rfl
  have same : rules.afterNativeDutyDrain s 0 (fenced merge).fleet (.fence 0 .a1) = s.native.dutyDrain := by
    change (if rules.dropsDutyHandover then s.native.dutyDrain else
      ({} : NativeDutyDrain.State).fence s.fleet 0 .a2 0 rules.growsDutyCut) = {}
    rw [fixed, emptyDutyFence s.fleet 0 0 noDebt]
    split <;> rfl
  have step := RuleRunner.Step.drain (rules := rules) s rfl underlying
    (by intro i h; cases h) (Or.inr (Or.inr (by intro h; cases h)))
  simp only [same, ite_true] at step
  exact step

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
  | dropChildFailureDuty =>
    cases (‹RuleRunner.ChildFailureDrop Original _ _ _ _›).fault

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
    (Or.inr (by cases rules.parent <;> simp [TimedFleet.ParentCapacityControls.removedRule])) native drain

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
    (old : stamp < (s.native.drain.ledger s.fleet 0).epoch)
    (settled : s.native.drain.mayCompleteStart s.fleet 0 effect stamp) :
    RuleRunner.Step rules s .dispatch (.drain (.complete 0 addr)) (disposeNativeRow s addr .completed) := by
  have step : NativeDrain.Step s.native.drain s.fleet .dispatch (.complete 0 addr)
      (disposeNativeRow s addr .completed).native.drain s.fleet :=
    .complete _ _ 0 addr effect stamp inDrain openRow receipt old settled
  exact .drain s rfl step (by intro _ no; rw [unattached] at no; cases no) (Or.inr (Or.inl rfl))

private theorem cancelsNativeRow (rules : Rules) {s : RuleRunner.State} {addr effect}
    (unattached : s.modeIssue = none) (inDrain : NativeDrain.InDrain s.native.drain s.fleet 0)
    (openRow : NativeDrain.Uncommitted s.native.drain 0 addr effect)
    (noStart : NativeDrain.NoLiveStart s.fleet 0 addr)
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
      (by
        intro _
        exact ⟨rfl, ticket, .runtimeRefused (applied merge).fleet.now, .ended,
          rfl, rfl, rfl, rfl, (by intro h; cases h), rfl⟩)
  · exact cancelsNativeRow unchecked (effect := { intent with kind := .executionGrant }) rfl
      ⟨(by decide : OpaqueModeDrain.Process.running ≠ .crashed), .a2, .a1, rfl⟩
      ⟨⟨rfl, rfl, rfl, by decide⟩, rfl⟩
      (by
        intro _ t pending _
        have recorded : ticket = t := Option.some.inj pending.1
        subst t
        cases pending.2.2)
      (by intro _ impossible; cases impossible)
  · exact completesNativeRow unchecked (effect := grantEffect) (stamp := 0) rfl
      ⟨(by decide : OpaqueModeDrain.Process.running ≠ .crashed), .a2, .a1, rfl⟩
      ⟨rfl, rfl, rfl, by decide⟩ rfl (Nat.lt_succ_self 0)
      (by intro impossible; cases impossible)
  · exact completesNativeRow Original (effect := grantEffect) (stamp := 0) rfl
      ⟨(by decide : OpaqueModeDrain.Process.running ≠ .crashed), .a2, .a1, rfl⟩
      ⟨rfl, rfl, rfl, by decide⟩ rfl (Nat.lt_succ_self 0)
      (by intro impossible; cases impossible)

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
    change s.native.limits = none ∨ rules.dropsDutyHandover = true ∨
      (match (s.native.drain.ledger s.fleet 0).phase with
        | .active _ => True
        | .draining old _ => s.native.dutyDrain.covered s.fleet 0 old
            ((s.native.drain.ledger s.fleet 0).epoch - 1))
    rw [draining, epoch, typedEmpty]
    exact Or.inr (Or.inr (emptyDutyCoverage s.fleet 0 0 noSource))
  have keepDuties : rules.afterNativeDutyDrain s 0 (NativeDrain.reflect s.fleet 0 fencedRow .a1 1)
      (.finishSwitch 0 1 .a1) = s.native.dutyDrain := by
    change rules.afterDutyDrain s 0 (s.native.drain.ledger s.fleet 0).phase
      (s.native.drain.ledger s.fleet 0).epoch (some (some .a1)) = s.native.dutyDrain
    rw [draining, epoch]
    unfold RuleRunner.Rules.afterDutyDrain
    rw [typedEmpty]
    split
    · rfl
    · change ({} : NativeDutyDrain.State).installWorkerNudges
        (({} : NativeDutyDrain.State).conclude s.fleet 0 .a2 0 .a1 1) s.fleet 0 1 1 = {}
      rw [emptyDutyConclusion]
      exact emptyWorkerNudgeInstall _ _ _ _
  have step := RuleRunner.Step.drain s rfl edge (fun i h => by rw [notAttached] at h; cases h)
    (Or.inr (Or.inr (by rw [notAttached]; intro h; cases h))) duties
  simp only [keepDuties, ite_true] at step
  exact step

private theorem noGrantLeftPending (fault : Bool) (merge : OpaqueMerge.State) :
    ∀ id, ¬ NativeDrain.HeldPendingGrant
      (if fault then afterBadGrant merge else afterGoodGrant merge).fleet 0 id := by
  intro id held
  obtain ⟨res, occupied, same, _, _, _, unanswered, _⟩ := held
  have only : res = ⟨3, key, ⟨1, 0⟩, .needsGrant⟩ := by
    cases fault <;> exact List.eq_of_mem_singleton occupied
  have idEq : id = 3 := same.symm.trans (congrArg Admission.Reservation.id only)
  subst id
  rw [idEq] at unanswered
  have impossible : (some (.committed ⟨0, 2⟩) : Option Admission.Reply) = none := by
    cases fault <;> exact unanswered
  cases impossible

private theorem effectsAreKnown (fault : Bool) (merge : OpaqueMerge.State) (a : NativeDrain.Addr)
    (e : OpaqueModeDrain.Effect)
    (saved : ((if fault then afterBadGrant merge else afterGoodGrant merge).native.drain.rows 0).effects a = some e) :
    a = (.start, 3) ∨ a = grantAddress ∨ (fault = true ∧ a = (.executionGrant, 3)) := by
  obtain ⟨kind, id⟩ := a
  cases kind <;> try (cases fault <;> cases saved)
  case start =>
    by_cases atId : id = 3
    · subst id
      exact Or.inl rfl
    · let s := RuleRunner.grantLaunchState merge 4
      have unsupported :
          NativeDrain.captureQueue s.native.drain s.fleet (before merge).fleet (.start key 3) 0 (.start, id) = none := by
        change (if decide (3 = id ∧ key.issue = 0 ∧ s.fleet.starts id = none) &&
          ((before merge).fleet.starts id).any (fun t => decide (t.key = key)) then
          ((NativeDrain.world s.fleet).dispatch.issues 0).map
            (fun x => (⟨id, .start, NativeDrain.issueMode x, x.modeEpoch⟩ : OpaqueModeDrain.Effect)) else none) = none
        simp [Ne.symm atId]
      cases fault <;>
        change (NativeDrain.captureQueue s.native.drain s.fleet (before merge).fleet (.start key 3)
          0 (.start, id)).orElse (fun _ => none) = some e at saved <;>
        rw [unsupported] at saved <;> cases saved
  case executionGrant =>
    cases fault
    · cases saved
    · by_cases atId : id = 3
      · subst id
        exact Or.inr (Or.inr ⟨rfl, rfl⟩)
      · let s := fenced merge
        have unsupported :
            NativeDrain.captureQueue s.native.drain s.fleet (sent merge) (.send 3) 0 (.executionGrant, id) = none := by
          unfold NativeDrain.captureQueue
          simp [atId]
        change (NativeDrain.captureQueue s.native.drain s.fleet (sent merge) (.send 3) 0
          (.executionGrant, id)).orElse (fun _ => none) = some e at saved
        rw [unsupported] at saved
        cases saved
  case admissionGrant gen =>
    by_cases same : id = 3 ∧ gen = 0
    · obtain ⟨rfl, rfl⟩ := same
      exact Or.inr (Or.inl rfl)
    · let s := RuleRunner.grantLaunchState merge 2
      let t := RuleRunner.grantLaunchState merge 3
      let reserve : TimedFleet.Event := .base (.admission (.reserve 3))
      have unsupported : NativeDrain.captureQueue s.native.drain s.fleet t.fleet reserve 0 (.admissionGrant gen, id) = none := by
        have oldRow : (NativeDrain.world s.fleet).dispatch.issues 0 =
            some { row := ⟨.todo, true, ⟨1, 0⟩⟩ } := rfl
        change (if decide (3 = id ∧ s.fleet.fleet.grants id = none) &&
          (t.fleet.fleet.grants id).any (fun r => decide (r.key.issue = 0)) &&
          ((NativeDrain.world s.fleet).dispatch.issues 0).any (fun x => decide (x.modeEpoch = gen)) then
          ((NativeDrain.world s.fleet).dispatch.issues 0).map
            (fun x => (⟨id, .admissionGrant gen, NativeDrain.issueMode x, x.modeEpoch⟩ : OpaqueModeDrain.Effect))
          else none) = none
        rw [oldRow]
        by_cases atId : id = 3
        · have neGen : 0 ≠ gen := fun h => same ⟨atId, h.symm⟩
          simp [neGen]
        · simp [Ne.symm atId]
      cases fault <;>
        change (NativeDrain.captureQueue s.native.drain s.fleet t.fleet reserve 0
          (.admissionGrant gen, id)).orElse (fun _ => none) = some e at saved <;>
        rw [unsupported] at saved <;> cases saved

private theorem allStaleDispositions (fault : Bool) (merge : OpaqueMerge.State) :
    let s := if fault then afterBadGrant merge else afterGoodGrant merge
    s.native.drain.coveredAtSwitch s.fleet 0 1 := by
  dsimp only
  have workers : (if fault then afterBadGrant merge else afterGoodGrant merge).native.drain.workerCovered
      (if fault then afterBadGrant merge else afterGoodGrant merge).fleet 0 := by
    intro w found
    cases fault <;> cases found
  apply NativeDrain.State.coveredAtSwitchOfNoneHeld _ _ _ _ _ (noGrantLeftPending fault merge) workers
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

private def installed (fault : Bool) (merge : OpaqueMerge.State) : RuleRunner.State :=
  switched (if fault then afterBadGrant merge else afterGoodGrant merge)

private def finishedAt (fault : Bool) (merge : OpaqueMerge.State) (n : Nat) : RuleRunner.State :=
  let s := installed fault merge
  { s with fleet := { s.fleet with now := n } }

private theorem finishedAttempts (fault : Bool) (merge : OpaqueMerge.State) (n id : Nat) :
    (world (finishedAt fault merge n)).daemon.attempts id =
      put (fun _ => none) 3 (some ⟨key, .architect, .ended⟩) id := by
  by_cases atId : id = 3
  · subst id
    cases fault <;> rfl
  · cases fault <;>
      change put (put (fun _ => none) 3 (some attempt)) 3 (some ⟨key, .architect, .ended⟩) id =
        put (fun _ => none) 3 (some ⟨key, .architect, .ended⟩) id <;>
      simp [put, atId]

private theorem finishedTick (v : OpaqueModeDrain.Variant) (fault : Bool) (merge : OpaqueMerge.State) (n : Nat) :
    RuleRunner.Step { mode := v } (finishedAt fault merge n) .daemon (.fleet .tick) (finishedAt fault merge (n + 1)) := by
  let s := finishedAt fault merge n
  have configured : s.native.limits = some {} := by cases fault <;> rfl
  have idle : ∀ id k, (world s).daemon.attempts id ≠ some ⟨k, .worker, .running⟩ := by
    intro id k h
    rw [finishedAttempts] at h
    unfold put at h
    split at h <;> cases h
  have pending : s.native.pendingRelease = none := by cases fault <;> rfl
  have nativeFrame := clockNativeFrame s (n + 1) configured pending idle
  have moved := unattachedTick { mode := v } s configured (by cases fault <;> rfl)
    (by cases fault <;> rfl) (by cases fault <;> rfl)
  have next : nextTick s = finishedAt fault merge (n + 1) := by
    change { s with fleet := (nextTick s).fleet, native := (nextTick s).native } = _
    rw [show (nextTick s).native = s.native from nativeFrame]
    rfl
  exact next ▸ moved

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
  | 11 => if fault then afterBadGrant merge else finishedAt false merge 1
  | _ => if fault then finishedAt true merge 0 else finishedAt false merge 2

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
  | 12 => .sender (.offer (.grant 3))
  | 13 => .sender (.arrive (.grant 3))
  | 14 => .sender (.receive (.grant 3))
  | _ => .fleet .tick

private def sampleOwner (fault : Bool) : Nat → Part
  | 0 | 1 | 3 | 5 | 8 | 9 | 12 => .dispatch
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
  · exact ⟨finishedTick .original false merge 0, finishBadGrant⟩
  · exact ⟨finishedTick .original false merge 1, badSwitch merge⟩
  · omega

private def grantRef : RuleRunner.RequestRef := .grant 3
private def grantReply : RuleRunner.ReplyPayload := .grant (.committed ⟨0, 2⟩)
private def grantOffered : RuleRunner.SenderState := { offered := put (fun _ => none) grantRef (some ()) }
private def grantArrived : RuleRunner.SenderState :=
  { grantOffered with arrived := put grantOffered.arrived grantRef (some ()) }
private def grantReceived : RuleRunner.SenderState :=
  { grantArrived with
    reply := put grantArrived.reply grantRef (some grantReply)
    offered := put grantArrived.offered grantRef none
    arrived := put grantArrived.arrived grantRef none
    expired := put grantArrived.expired grantRef none }

private def staleSender : Nat → RuleRunner.SenderState
  | 13 => grantOffered
  | 14 => grantArrived
  | 15 => grantReceived
  | _ => {}

private def staleSenderEvent : Nat → Option RuleRunner.SenderAction
  | 12 => some (.offer grantRef)
  | 13 => some (.arrive grantRef)
  | 14 => some (.receive grantRef)
  | _ => none

private def staleRules (fault : Bool) : Rules := if fault then unchecked else Original

private theorem staleComposed (fault : Bool) (merge : OpaqueMerge.State) (n : Nat) (early : n < 15) :
    ComposedStep (staleRules fault) (sampleState fault merge n) (staleSender n)
      (sampleOwner fault n) (sampleEvent fault n) (staleSenderEvent n)
      (sampleState fault merge (n + 1)) (staleSender (n + 1)) := by
  by_cases fleetEdge : n < 12
  · have sender : staleSender n = staleSender (n + 1) ∧ staleSenderEvent n = none := by
      rcases n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | n <;>
        first | exact ⟨rfl, rfl⟩ | omega
    rw [sender.2]
    have move : RuleRunner.Step (staleRules fault) (sampleState fault merge n) (sampleOwner fault n)
        (sampleEvent fault n) (sampleState fault merge (n + 1)) := by
      cases fault
      · exact (sampleEdges merge n fleetEdge).1
      · exact (sampleEdges merge n fleetEdge).2
    have empty : (sampleState fault merge n).native.pendingInput = none := by
      rcases n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | n <;>
        cases fault <;> first | rfl | omega
    refine ⟨move, sender.1.symm, ?_⟩
    cases fault <;> exact Or.inr (Or.inl (by unfold RuleRunner.Rules.allowsNormal; rw [empty]; trivial))
  · have nonWork : ∀ id, grantRef ≠ .work id := by intro _ h; cases h
    have recorded : RuleRunner.RequestRecorded (sampleState fault merge 12) grantRef := by
      cases fault <;> intro h <;> cases h
    have durable : RuleRunner.DurableReply (sampleState fault merge 12) grantRef = some grantReply := by
      cases fault <;> rfl
    have permitted (event : RuleRunner.Event) :
        RuleRunner.NativeUrgency.permits (staleRules fault) (sampleState fault merge 12) event := by
      cases fault <;> exact Or.inr (Or.inl trivial)
    have atIndex : n = 12 ∨ n = 13 ∨ n = 14 := by omega
    rcases atIndex with rfl | rfl | rfl
    · exact ⟨rfl, ⟨rfl, .offer _ _ nonWork recorded (by rw [durable]; intro h; cases h) rfl rfl⟩, permitted _⟩
    · exact ⟨rfl, ⟨rfl, .arrive _ _ nonWork rfl rfl rfl⟩, permitted _⟩
    · exact ⟨rfl, ⟨rfl, .receive _ _ _ nonWork recorded durable rfl rfl rfl⟩, permitted _⟩

private def staleEntries (n : Nat) : Option Input :=
  if n = 13 then some (.senderAccepted grantRef) else badInputs.script n

private def staleScript : InputTrace :=
  sampleScript staleEntries (fun _ => true) {}

private theorem staleInputCases {n : Nat} {entry : Input} (atN : staleScript.at n = some entry) :
    (n = 0 ∧ entry = createInput) ∨ (n = 1 ∧ entry = verdictInput) ∨
      (n = 13 ∧ entry = .senderAccepted grantRef) := by
  rw [show staleScript.at n = staleEntries n from by simp [staleScript]] at atN
  unfold staleEntries at atN
  split at atN
  · exact Or.inr (Or.inr ⟨by assumption, (Option.some.inj atN).symm⟩)
  · rcases n with _ | _ | n
    · exact Or.inl ⟨rfl, (Option.some.inj atN).symm⟩
    · exact Or.inr (Or.inl ⟨rfl, (Option.some.inj atN).symm⟩)
    · cases atN

private theorem sampleCausal {rules : Rules} (r : Runner rules) (fault : Bool)
    (events : ∀ n, r.event n = sampleEvent fault n)
    (owners : ∀ n, r.owner n = sampleOwner fault n)
    (senders : ∀ n, r.senderEvent n = staleSenderEvent n)
    (durable : RuleRunner.DurableReply (r.state 12) grantRef = some grantReply)
    (configured : (r.state 0).native.limits = some {}) :
    CausalInputs r staleScript := by
  have nativeFit : NativeInputsFit r staleScript := by
    constructor
    · intro n entry found
      rw [events] at found
      rcases n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | n <;>
        cases fault <;> cases found <;> rfl
    · intro n entry typed found
      rcases staleInputCases found with ⟨_, rfl⟩ | ⟨rfl, rfl⟩ | ⟨_, rfl⟩
      · cases typed
      · rw [events]; rfl
      · cases typed
  have noIngress (n : Nat) (e : RuleRunner.Ingress) : r.event n ≠ .ingress e := by
    rw [events]
    rcases n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | n <;>
      cases fault <;> intro h <;> cases h
  refine ⟨⟨nativeFit, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_,
    FairContinuation.sampleScriptDelivers (fun _ _ _ _ => rfl), FairContinuation.sampleScriptListed,
    FairContinuation.sampleScriptOrdered, configured⟩, ?_, ?_, ?_⟩
  · intro n id
    constructor
    · intro h
      rcases staleInputCases h with ⟨_, h⟩ | ⟨_, h⟩ | ⟨_, h⟩ <;> cases h
    · exact fun h => (noIngress n _ h).elim
  · intro n stop
    constructor
    · intro h
      rcases staleInputCases h with ⟨_, h⟩ | ⟨_, h⟩ | ⟨_, h⟩ <;> cases h
    · exact fun h => (noIngress n _ h).elim
  · intro n id h
    unfold Seen at h
    rw [events] at h
    rcases n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | n <;> cases fault <;> cases h
  · intro n id h
    unfold Seen at h
    rw [events] at h
    rcases n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | n <;> cases fault <;> cases h
  · intro n ep h
    unfold Seen at h
    rw [events] at h
    rcases n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | n <;> cases fault <;> cases h
  · intro n ep
    constructor
    · intro h
      rcases staleInputCases h with ⟨_, h⟩ | ⟨_, h⟩ | ⟨_, h⟩ <;> cases h
    · rw [events]
      rcases n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | n <;>
        cases fault <;> intro h <;> cases h
  · intro n id h
    rw [events] at h
    rcases n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | n <;> cases fault <;> cases h
  · intro n h
    rw [events] at h
    rcases n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | n <;> cases fault <;> cases h
  · intro n e _ part _
    rw [owners] at part
    rcases n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | n <;> cases fault <;> cases part
  · intro n req h
    rw [senders] at h
    rcases n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | n <;> cases h <;> rfl
  · intro n id h
    rw [senders] at h
    rcases n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | n <;> cases h
  · intro n id h
    rw [senders] at h
    rcases n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | n <;> cases h
  · intro n e part _
    rw [owners] at part
    rcases n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | n <;> cases fault <;> cases part
  · intro n e part seen command
    unfold Seen at seen
    rw [events] at seen
    rw [owners] at part
    rcases n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | n <;> cases fault <;>
      try cases part <;> cases seen <;> first | rfl | cases command
  · exact fun n id h => (noIngress n (.ready id) h).elim
  · exact fun n stop h => (noIngress n (.stopFeed stop) h).elim
  · intro n req h
    rcases staleInputCases h with ⟨_, impossible⟩ | ⟨_, impossible⟩ | ⟨rfl, same⟩
    · cases impossible
    · cases impossible
    · have atGrant : req = grantRef := by cases same; rfl
      subst req
      refine ⟨12, by decide, ?_⟩
      rw [durable]; intro no; cases no

private def installedRow : Issue := { fencedRow with stepless := false }

private theorem finishedIssue (fault : Bool) (merge : OpaqueMerge.State) (n i : Nat) :
    (world (finishedAt fault merge n)).dispatch.issues i = put (fun _ => none) 0 (some installedRow) i := by
  by_cases hit : i = 0
  · subst i
    cases fault <;> rfl
  · cases fault <;>
      change put (put (put (put (fun _ => none)
        0 (some ({ row := ⟨.todo, true, ⟨1, 0⟩⟩ } : Issue))) 0 (some row))
        0 (some fencedRow)) 0 (some installedRow) i = _ <;>
      simp [put, hit]

private theorem finishedControl (fault : Bool) (merge : OpaqueMerge.State) (n i : Nat) :
    let s := finishedAt fault merge n
    let ledger := s.native.drain.ledger s.fleet i
    ledger.process ≠ .crashed ∧ ∀ old target, ledger.phase ≠ .draining old target := by
  let s := finishedAt fault merge n
  by_cases hit : i = 0
  · subst i
    cases fault <;> exact ⟨(by intro h; cases h), fun _ _ impossible => by cases impossible⟩
  · have noControl : s.native.drain.control i = none := by
      cases fault <;>
        change put (put (fun _ => none) 0
          (some ({ phase := .draining .a2 .a1, epoch := 1 } : NativeDrain.Control)))
          0 (some { phase := .active .a1, epoch := 1 }) i = none <;>
        simp [put, hit]
    have noIssue : (NativeDrain.world s.fleet).dispatch.issues i = none := by
      change (world s).dispatch.issues i = none
      rw [finishedIssue]
      simp [put, hit]
    change (s.native.drain.ledger s.fleet i).process ≠ .crashed ∧
      ∀ old target, (s.native.drain.ledger s.fleet i).phase ≠ .draining old target
    simp only [NativeDrain.State.ledger, noControl, noIssue]
    exact ⟨by decide, fun _ _ h => by cases h⟩

private theorem finishedNoLaunch (v : OpaqueModeDrain.Variant) (fault : Bool) (merge : OpaqueMerge.State)
    (n : Nat) {e t} (step : RuleRunner.Step { mode := v } (finishedAt fault merge n) .daemon (.fleet e) t)
    (launch : Contracts.Proofs.R12b2.FleetLaunch e) : False := by
  let s := finishedAt fault merge n
  have configured : s.native.limits = some {} := by cases fault <;> rfl
  have permits : ∃ f, ({ mode := v } : Rules).permitsNativeFleet s e f := by
    cases step <;> try exact ⟨_, by assumption⟩
    case dropChildFailureDuty => cases (‹RuleRunner.ChildFailureDrop _ _ _ _ _›).fault
  have noDecider (k : EscalationKey) : ¬ RuleRunner.nativeDeciderOwns s.native.drain s.fleet k := by
    rintro ⟨x, found, _, owns, _⟩
    change (world s).dispatch.issues k.issue = some x at found
    rw [finishedIssue] at found
    unfold put at found
    split at found <;> cases found <;> cases owns
  obtain ⟨f, permits⟩ := permits
  cases e <;> try exact (show False from launch)
  case start k id =>
    unfold RuleRunner.Rules.permitsNativeFleet at permits
    rw [configured] at permits
    rcases permits.2.2.2 with owns | impossible
    · exact noDecider k owns
    · cases impossible
  case worker k id =>
    unfold RuleRunner.Rules.permitsNativeFleet at permits
    rw [configured] at permits
    rcases permits.2.2.2.1 with owns | impossible
    · exact noDecider k owns
    · cases impossible

private theorem noChoiceWithoutReader {c : NativeChoice.State} {s t : TimedFleet.State}
    (k : EscalationKey) (n : Nat) (old : ¬ c.candidate k n)
    (authority : (NativeChoice.world t).daemon.architectAuthority k = none) :
    ¬ (c.capture s t).candidate k n := by
  rintro (⟨found, _⟩ | ⟨⟨_, _, reader, _⟩, _⟩)
  · exact old found
  · rw [authority] at reader
    cases reader

private theorem finishedNoChoice (fault : Bool) (merge : OpaqueMerge.State) (n : Nat)
    (k : EscalationKey) (since : Nat) : ¬ (finishedAt fault merge n).native.choice.candidate k since := by
  let s := RuleRunner.grantLaunchState merge
  have q1 := noChoiceWithoutReader (s := (s 0).fleet) (t := (s 1).fleet)
    (c := (s 0).native.choice) k since (fun h => h) rfl
  have q2 := noChoiceWithoutReader (s := (s 1).fleet) (t := (s 2).fleet)
    (c := (s 1).native.choice) k since q1 rfl
  have q3 := noChoiceWithoutReader (s := (s 2).fleet) (t := (s 3).fleet)
    (c := (s 2).native.choice) k since q2 rfl
  have q4 := noChoiceWithoutReader (s := (s 3).fleet) (t := (s 4).fleet)
    (c := (s 3).native.choice) k since q3 rfl
  cases fault <;> exact q4

private def reservation : Admission.Reservation := ⟨3, key, ⟨1, 0⟩, .needsGrant⟩

private theorem finishedGrant (fault : Bool) (merge : OpaqueMerge.State) (n id : Nat)
    (stored : (fleet (finishedAt fault merge n)).grants id ≠ none) : id = 3 := by
  by_cases same : id = 3
  · exact same
  · apply False.elim
    apply stored
    cases fault <;>
      change put (fun _ => none) 3 (some reservation) id = none <;> simp [put, same]

private theorem finishedFacts (fault : Bool) (merge : OpaqueMerge.State) (n : Nat) :
    Contracts.Proofs.R12b2.NoQueuedNativeWork (finishedAt fault merge n) := by
  let s := finishedAt fault merge n
  refine ⟨?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, finishedNoChoice fault merge n, fun i =>
    (finishedControl fault merge n i).1, ?_⟩
  · constructor
    case attemptsEnded =>
      intro i a found
      change (world s).daemon.attempts i = some a at found
      rw [finishedAttempts] at found
      unfold put at found
      split at found <;> cases found <;> rfl
    case noCandidate =>
      intro i x route candidate
      obtain ⟨⟨found, _, _⟩, _, notHeld⟩ := candidate
      change (world s).dispatch.issues i = some x at found
      rw [finishedIssue] at found
      have hit : i = 0 := by
        unfold put at found
        split at found
        · assumption
        · cases found
      subst i
      exact notHeld reservation (by cases fault <;> exact List.mem_cons_self ..) rfl
    case noFailedChild =>
      intro k retry _ h
      have absent : (world s).dispatch.parents k.child.issue = none := by
        cases fault <;> change put (fun _ => none) 0 none k.child.issue = none <;> simp [put]
      have impossible := absent.symm.trans h.1
      cases impossible
    case noRelease =>
      intro r held reason
      have same : r = reservation := by cases fault <;> exact List.eq_of_mem_singleton held
      subst r
      rcases reason with ⟨why, refused⟩ | ⟨x, found, invalid⟩
      · cases fault <;> cases refused
      · have fixed : x = installedRow := by
          cases fault <;> exact (Option.some.inj found).symm
        subst x
        rcases invalid with invalid | invalid | invalid | invalid | invalid
        · exact invalid rfl
        all_goals cases invalid
    case noWorkOffer =>
      cases fault <;> exact Contracts.Proofs.R12b2.noWorkReadyWithoutSources _ (fun _ => rfl) (fun _ => rfl)
    case noOverdue => intro k since absent; cases fault <;> cases absent
    case pendingSettled => intro k duty absent; cases fault <;> cases absent
    case grantsSettled =>
      intro id res found blank
      have same := finishedGrant fault merge n id (fun h => by cases h.symm.trans found)
      subst id
      cases fault <;> cases blank
    all_goals cases fault <;> intros <;> first | rfl | contradiction
  all_goals cases fault <;> first | (intros; rfl) | (intro h; cases h)

private def tailTime (fault : Bool) (n : Nat) : Nat := (if fault then 0 else 2) + n

private def finishedView (fault : Bool) (merge : OpaqueMerge.State) (n : Nat) : Cut :=
  ⟨finishedAt fault merge (tailTime fault n), grantReceived⟩

private theorem settledNativeStaleTail (v : OpaqueModeDrain.Variant) (fault : Bool) (merge : OpaqueMerge.State) :
    Contracts.Proofs.R12b2.SettledCuts { mode := v } (finishedView fault merge) := by
  refine ⟨?_, fun n => Nat.lt_succ_self _, ?_, ?_, ?_, ?_, ?_⟩
  · intro n
    refine ⟨finishedTick v fault merge (tailTime fault n), rfl, ?_⟩
    cases v <;> cases fault <;> exact Or.inr (Or.inl trivial)
  · intro n part selects need
    exact Contracts.Proofs.R12b2.noNeededNativeStep _ (finishedFacts fault merge (tailTime fault n))
      (finishedNoLaunch v fault merge (tailTime fault n)) (by intro id; cases fault <;> rfl) need grantReceived
  · intro n selects need
    exact Contracts.Proofs.R12b2.noScopedHandlerOutsideDrain _
      (fun i => (finishedControl fault merge (tailTime fault n) i).2)
      (by intro old target h; cases fault <;> cases h)
      (Contracts.Proofs.R12b2.noRejectionWithoutDecision _ (by intro id; cases fault <;> rfl)) need
  · intro n part action _
    apply Contracts.Proofs.R12b2.noSenderAfterSettlingRequests
    · intro req
      by_cases eq : req = grantRef <;> simp [grantReceived, grantArrived, grantOffered, put, eq]
    · intro req stored
      have same : req = grantRef := by
        cases req with
        | grant id =>
          have atId := finishedGrant fault merge (tailTime fault n) id stored
          subst id
          rfl
        | work id | terminal id | parent id =>
          cases fault <;> exact (stored rfl).elim
      subst req
      intro h
      cases h
  · intro n duty attempt
    apply Contracts.Proofs.R12b2.noOfferingWithoutArchitect
    intro k id h
    have none : (world (finishedView fault merge n).state).daemon.architectAuthority k = none := by
      cases fault <;> rfl
    have impossible := none.symm.trans h.1
    cases impossible
  · intro n ep h
    cases fault <;> cases h

private theorem staleBoots {rules : Rules} (r : Runner rules) (merge : OpaqueMerge.State)
    (state : r.state 0 = sampleState false merge 0) (sender : r.sender 0 = {}) : Boots r := by
  unfold Boots
  rw [state]
  exact ⟨⟨_, _, _, rfl⟩, ⟨.a2, rfl⟩, (by intro c h; cases h), (by intro c h; cases h), sender, rfl⟩

private theorem staleReleaseCarry (fault : Bool) (merge : OpaqueMerge.State) :
    (⟨sampleState fault merge, staleSender, sampleOwner fault, sampleEvent fault, staleSenderEvent,
      staleComposed fault merge⟩ : Prefix (staleRules fault) 15).ReleaseCarry := by
    intro n early ep active _
    rcases n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | n
    all_goals first | omega | (cases fault <;> cases active)

/-- Both runs settle the same admission grant, including its transport receipt.
Only the mutant sends the old start after the shared mode fence. -/
theorem exactNativeStaleSend (merge : OpaqueMerge.State) : r12_26_oldFleetEffect unchecked := by
  let pa : Prefix Original 15 := ⟨sampleState false merge, staleSender, sampleOwner false,
    sampleEvent false, staleSenderEvent, staleComposed false merge⟩
  let pb : Prefix unchecked 15 := ⟨sampleState true merge, staleSender, sampleOwner true,
    sampleEvent true, staleSenderEvent, staleComposed true merge⟩
  obtain ⟨a, b, fairA, fairB, _, fixed, states, labels, tail⟩ :=
    Contracts.Proofs.R12b2.joinSettledPair pa pb
      (settledNativeStaleTail .original false merge) (settledNativeStaleTail .uncheckedEpoch true merge)
      ⟨rfl, rfl⟩ ⟨rfl, rfl⟩ (staleReleaseCarry false merge) (staleReleaseCarry true merge)
  have trace (n : Nat) : a.event n = sampleEvent false n ∧ b.event n = sampleEvent true n ∧
      a.owner n = sampleOwner false n ∧ b.owner n = sampleOwner true n ∧
      a.senderEvent n = staleSenderEvent n ∧ b.senderEvent n = staleSenderEvent n := by
    by_cases early : n < 15
    · exact labels n early
    · have atTail : n = 15 + (n - 15) := by omega
      have quiet : sampleEvent false n = .fleet .tick ∧ sampleEvent true n = .fleet .tick ∧
          sampleOwner false n = .daemon ∧ sampleOwner true n = .daemon ∧ staleSenderEvent n = none := by
        rcases n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | n <;>
          first | omega | exact ⟨rfl, rfl, rfl, rfl, rfl⟩
      rw [quiet.1, quiet.2.1, quiet.2.2.1, quiet.2.2.2.1, quiet.2.2.2.2]
      simpa only [← atTail] using tail (n - 15)
  have bootA := staleBoots a merge (states 0 (by decide)).1 (states 0 (by decide)).2.2.1
  have bootB := staleBoots b merge (states 0 (by decide)).2.1 (states 0 (by decide)).2.2.2
  have configA : (a.state 0).native.limits = some {} := by rw [(states 0 (by decide)).1]; rfl
  have configB : (b.state 0).native.limits = some {} := by rw [(states 0 (by decide)).2.1]; rfl
  have causalA := sampleCausal a false (fun n => (trace n).1) (fun n => (trace n).2.2.1)
    (fun n => (trace n).2.2.2.2.1) (by rw [(states 12 (by decide)).1]; rfl) configA
  have causalB := sampleCausal b true (fun n => (trace n).2.1) (fun n => (trace n).2.2.2.1)
    (fun n => (trace n).2.2.2.2.2) (by rw [(states 12 (by decide)).2.1]; rfl) configB
  have cert : CertifiedOriginal Temporal ModeFence := by
    intro r i boot causal _
    obtain ⟨_, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, configured⟩ := causal.1
    exact Ownership.modeFence r i boot configured
  have fromBad : b.state 6 = fenced merge := (states 6 (by decide)).2.1
  have toBad : b.state 7 = applied merge := (states 7 (by decide)).2.1
  have sentBad : b.event 6 = .fleet (.send 3) := (trace 6).2.1
  have received : (project b staleScript).effectAt 6 0 intent := by
    apply (projectedModeReceipt b staleScript 6 0 (.send 3) intent ?_ ?_).mpr
    · rw [fromBad, toBad]
      exact ⟨rfl, rfl⟩
    · rw [fromBad]; rfl
    · rw [sentBad]; rfl
  have rejects : ¬ ModeFence b (project b staleScript) :=
    unstampedReceiptRefutesModeFence (row := fencedRow) (by rw [fromBad]; rfl)
      (Nat.lt_succ_self 0) rfl received
  refine ⟨?_, cert, a, b, staleScript, staleScript, 6, (0, intent), bootA, bootB, causalA, causalB, fixed,
    sampleScriptMatches (fun _ _ => rfl) (fun _ _ _ _ => rfl),
    ⟨fun _ _ _ _ => rfl, fun _ _ _ _ => rfl, fun _ _ _ _ => rfl, fun _ _ _ _ => rfl,
      fun _ _ _ _ => rfl, fun _ _ _ _ => rfl, fun _ _ _ _ _ => rfl, fun _ _ _ _ _ => rfl⟩,
    ?_, ?_, fairA, fairB, ?_, ?_, ?_, ?_, Ownership.modeFence a staleScript bootA configA, rejects⟩
  · unfold SingleFault
    refine Or.inr ⟨fun h => h rfl, Or.inr ⟨fun h => h rfl, Or.inl ⟨by decide, ?_⟩⟩⟩
    intro q member
    simp only [List.mem_cons, List.not_mem_nil, or_false] at member
    rcases member with rfl | rfl | rfl | rfl | rfl | rfl | rfl | rfl | rfl | rfl | rfl | rfl | rfl <;>
      exact fun differs => differs rfl
  · intro n early
    have saved := states n (by omega)
    rcases n with _ | _ | _ | _ | _ | _ | _ | n
    all_goals first | exact ⟨saved.1.trans saved.2.1.symm, saved.2.2.1.trans saved.2.2.2.symm⟩ | omega
  · intro n early
    have saved := labels n (by omega)
    rcases n with _ | _ | _ | _ | _ | _ | n
    all_goals first | exact ⟨saved.2.2.1.trans saved.2.2.2.1.symm, saved.1.trans saved.2.1.symm,
      saved.2.2.2.2.1.trans saved.2.2.2.2.2.symm⟩ | omega
  · have fromGood : a.state 6 = fenced merge := (states 6 (by decide)).1
    have oldEffect : (ProjectedModeLedger a 6 0).effects (.start, 3) = some intent := by
      unfold ProjectedModeLedger
      rw [fromGood]
      rfl
    exact ⟨oldEffect,
      rfl, fencedRow, (by rw [fromGood]; rfl), Nat.lt_succ_self 0⟩
  · have oldEffect : (ProjectedModeLedger b 6 0).effects (.start, 3) = some intent := by
      unfold ProjectedModeLedger
      rw [fromBad]
      rfl
    exact ⟨oldEffect,
      rfl, fencedRow, (by rw [fromBad]; rfl), Nat.lt_succ_self 0⟩
  · intro wrong
    rcases wrong with ⟨_, _, _, _, send⟩ | ⟨badKind, _⟩ | ⟨_, badKind, _⟩ | ⟨badKind, _⟩ |
      ⟨badKind, _⟩ | ⟨badKind, _⟩ | ⟨badKind, _⟩ | ⟨_, badKind, _⟩
    · unfold Seen at send
      rw [(trace 6).1] at send
      cases send
    all_goals cases badKind
  · exact ⟨Or.inl ⟨rfl, attempt, (by rw [fromBad]; rfl), rfl, (by unfold Seen; rw [sentBad]; rfl)⟩, received⟩

#print axioms exactNativeStaleSend
#print axioms nativeStaleBothArmsFinish
#print axioms bootedStaleStartGrantQueue
#print axioms bootedNativeStaleSendFork
#print axioms bootedNativeStaleSendRefutesModeFence

end Engine.V7.Proofs.R12b2

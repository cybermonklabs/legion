import Engine.Proofs.R9.DrainConclusionFrame
import Engine.Proofs.R9ARecovery.FenceSettlement
import Engine.Proofs.R9ADelivery.DivergentWait
import Engine.Proofs.FairContinuation.Prefix
import Engine.Proofs.FairContinuation.ModelSchedule
import Engine.Proofs.FairContinuation.Script

namespace Engine.V7.Contracts.Proofs.R9ADelivery

open Engine.V6 TimedFleet

private theorem reverseFinishExcludesLegacyOwner (r : Runner Original) (b : Boundary)
    {n settled generation : Nat} {key : EscalationKey} {duty : DutyId}
    (atCut : n ≤ settled)
    (phase : ∀ k, n ≤ k → k ≤ settled → IssueDrainPhase (r.state k) key.issue .a1 .a2)
    (finish : CutoverConclusion r settled key.issue generation .a1 .a2 false) :
    ¬ LegacyOwnsDeliveryDuty r b n key duty := by
  rintro ⟨entry, owned, _, _, _, _, _, after, _, _, _, _, legacy, _, _, _, tenure, _⟩
  by_cases earlier : owned ≤ settled
  · obtain ⟨_, _, _, _, _, _, _, active, _, _⟩ := legacy.1
    exact OpaqueModeDrain.Phase.noConfusion (active.symm.trans (phase owned after earlier))
  · have continues := tenure (settled + 1) (by have := Nat.min_le_right entry n; omega) (by omega)
    exact continues.2.2 finish.2.2.2.2.2.1

noncomputable section

-- The literal states reduce the actual composed prefix, including its table writes.
set_option maxHeartbeats 600000
set_option maxRecDepth 1024

private def root : EscalationKey := ⟨0, 0⟩
private def heldSlot : Admission.Reservation := ⟨3, root, ⟨1, 0⟩, .needsGrant⟩
private def readerAttempt : Attempt := ⟨root, .architect, .running⟩
private def oldSubject : CheckSubject := ⟨0, 2⟩
private def readerRow : Issue :=
  { row := ⟨.in_progress, true, ⟨2, 0⟩⟩
    closeBasis := { issueRevision := 2, results := put (fun _ => none) oldSubject (some .holds) } }
private def a2Row : Issue := { readerRow with modeEpoch := 1 }
private def lateRow : Issue :=
  { a2Row with closeBasis := { a2Row.closeBasis with
      results := put a2Row.closeBasis.results oldSubject none } }
private def reversedRow : Issue := { lateRow with stepless := false, modeEpoch := 2 }
private def oldDebt : NativeDutyDrain.Debt := ⟨root, 0, 1, none⟩
private def ask : PersonAsk := ⟨root, 4, .workDecision 4⟩

private def fenceState (s : RuleRunner.State) (row : Issue) (old target : OpaqueModeDrain.Mode)
    (generation : Nat) : RuleRunner.State :=
  let fleet := NativeDrain.reflect s.fleet 0 row old generation
  {s with fleet, native := {s.native with
    drain := (s.native.drain.freezeWorkers s.fleet 0 generation).setControl 0
      {phase := .draining old target, epoch := generation}
    dutyDrain := Original.afterNativeDutyDrain s 0 fleet (.fence 0 target)}}

private def firstFenceState (merge : OpaqueMerge.State) :=
  fenceState (lateReverseTapeState merge 17) readerRow .a2 .a1 1

private theorem firstFenceStep (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (lateReverseTapeState merge 17) .dispatch (.drain (.fence 0 .a1))
      (firstFenceState merge) :=
  .drain _ rfl (.fence _ _ 0 readerRow .a2 .a1 rfl (by intro h; cases h) rfl rfl rfl (by decide))
    (by intro _ h; cases h) (Or.inr (Or.inr (by intro h; cases h))) trivial

private def ordinaryAddresses : List NativeDrain.Addr :=
  [(.admissionGrant 0, 3), (.start, 3), (.executionGrant, 3), (.personAsk, 5), (.personAsk, 6)]

private def completeAddress (s : RuleRunner.State) (addr : NativeDrain.Addr) : RuleRunner.State :=
  {s with native := {s.native with
    drain := s.native.drain.setRows 0 ((s.native.drain.rows 0).dispose addr .completed)}}

private def ordinaryDone (merge : OpaqueMerge.State) : RuleRunner.State :=
  ordinaryAddresses.foldl completeAddress (firstFenceState merge)

private theorem completeAddressStep
    (s : RuleRunner.State) (addr : NativeDrain.Addr) (effect : OpaqueModeDrain.Effect)
    (gap : s.gap = none) (unattached : s.modeIssue = none)
    (phase : NativeDrain.InDrain s.native.drain s.fleet 0)
    (opened : NativeDrain.Open s.native.drain 0 addr effect)
    (receipt : (s.native.drain.rows 0).receipts addr = some 0)
    (older : 0 < (s.native.drain.ledger s.fleet 0).epoch)
    (settled : s.native.drain.mayCompleteStart s.fleet 0 effect 0 := by intro kind; cases kind) :
    RuleRunner.Step Original s .dispatch (.drain (.complete 0 addr)) (completeAddress s addr) := by
  have actual := NativeDrain.Step.complete s.native.drain s.fleet 0 addr effect 0 phase opened receipt older settled
  have mode : s.keepsMode s.fleet := by intro _ h; rw [unattached] at h; cases h
  simpa only [completeAddress, gap, Option.map_none, RuleRunner.Rules.afterNativeDutyDrain] using
    (RuleRunner.Step.drain (rules := Original) s rfl actual mode (Or.inr (Or.inl rfl)) trivial)

private def ordinaryStage (merge : OpaqueMerge.State) (k : Nat) : RuleRunner.State :=
  (ordinaryAddresses.take k).foldl completeAddress (firstFenceState merge)

private theorem ordinaryCompletionStepAt (merge : OpaqueMerge.State) (k : Nat) (inside : k < 5) :
    RuleRunner.Step Original (ordinaryStage merge k) .dispatch
      (.drain (.complete 0 (ordinaryAddresses[k]'(by simpa [ordinaryAddresses] using inside))))
      (ordinaryStage merge (k+1)) := by
  let s := firstFenceState merge
  let a := completeAddress s (.admissionGrant 0, 3)
  let b := completeAddress a (.start, 3)
  let c := completeAddress b (.executionGrant, 3)
  let d := completeAddress c (.personAsk, 5)
  have opened {s : RuleRunner.State} {addr : NativeDrain.Addr} {effect : OpaqueModeDrain.Effect}
      (saved : (s.native.drain.rows 0).effects addr = some effect)
      (exactAddr : NativeDrain.address effect = addr)
      (fresh : (s.native.drain.rows 0).dispositions addr = none) (kind : effect.kind ≠ .mergeAuthorization) :
      NativeDrain.Open s.native.drain 0 addr effect := ⟨saved, exactAddr, fresh, kind⟩
  have aStep := completeAddressStep s (.admissionGrant 0, 3) ⟨3, .admissionGrant 0, .a2, 0⟩ rfl rfl
    ⟨(by intro h; cases h), .a2, .a1, rfl⟩ (opened rfl rfl rfl (by intro h; cases h)) rfl (Nat.zero_lt_succ 0)
  have bStep := completeAddressStep a (.start, 3) ⟨3, .start, .a2, 0⟩ rfl rfl
    ⟨(by intro h; cases h), .a2, .a1, rfl⟩ (opened rfl rfl rfl (by intro h; cases h)) rfl (Nat.zero_lt_succ 0)
    (by intro _; exact ⟨rfl, _, _, .running, rfl, rfl, rfl, rfl, by decide, rfl⟩)
  have cStep := completeAddressStep b (.executionGrant, 3) ⟨3, .executionGrant, .a2, 0⟩ rfl rfl
    ⟨(by intro h; cases h), .a2, .a1, rfl⟩ (opened rfl rfl rfl (by intro h; cases h)) rfl (Nat.zero_lt_succ 0)
  have dStep := completeAddressStep c (.personAsk, 5) ⟨5, .personAsk, .a2, 0⟩ rfl rfl
    ⟨(by intro h; cases h), .a2, .a1, rfl⟩ (opened rfl rfl rfl (by intro h; cases h)) rfl (Nat.zero_lt_succ 0)
  have eStep := completeAddressStep d (.personAsk, 6) ⟨6, .personAsk, .a2, 0⟩ rfl rfl
    ⟨(by intro h; cases h), .a2, .a1, rfl⟩ (opened rfl rfl rfl (by intro h; cases h)) rfl (Nat.zero_lt_succ 0)
  rcases k with _ | _ | _ | _ | _ | extra
  · exact aStep
  · exact bStep
  · exact cStep
  · exact dStep
  · exact eStep
  · omega

private def carriedOldWork (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := ordinaryDone merge
  {s with native := {s.native with
    dutyDrain := s.native.dutyDrain.record 0 0 (.work 4) ⟨oldDebt, .carry⟩}}

private theorem carryOldWorkStep (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (ordinaryDone merge) .dispatch (.dutyDrain 0 0 (.work 4) ⟨oldDebt, .carry⟩)
      (carriedOldWork merge) := by
  let s := ordinaryDone merge
  have before : NativeDutyDrain.eligible (lateReverseTapeState merge 17).fleet 0 (.work 4) = some oldDebt :=
    NativeDutyDrain.eligibleOfSource rfl rfl ⟨readerRow, rfl, rfl, Or.inl rfl⟩ ⟨_, rfl, rfl, rfl⟩
  have snapshot : s.native.dutyDrain.snapshots (0, 0, .work 4) = some oldDebt := by
    change (NativeDutyDrain.eligible (lateReverseTapeState merge 17).fleet 0 (.work 4)).orElse (fun _ => none) = _
    rw [before]
    rfl
  exact .dutyDrain _ _ _ _ _ ⟨rfl, (by intro h; cases h), rfl, rfl, .a1, rfl, Or.inl ⟨rfl,
    .carry _ _ ((NativeDutyDrain.State.frozenCut rfl).trans snapshot)
      (NativeDutyDrain.eligibleOfSource rfl rfl ⟨a2Row, rfl, rfl, Or.inl rfl⟩ ⟨_, rfl, rfl, rfl⟩)
      ⟨rfl, rfl, rfl, fun _ h => h⟩⟩⟩

private def checkedLate (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := carriedOldWork merge
  let fleet := NativeDuties.recordCheck s.fleet root a2Row oldSubject none 9
  {s with fleet, native := {s.native with
    duties := s.native.duties.markSource (.check oldSubject) root 9
    choice := s.native.captureChoice s.fleet fleet}}

private theorem checkLateStep (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (carriedOldWork merge) .dispatch (.duties (.check root oldSubject none 9))
      (checkedLate merge) :=
  .duties _ trivial (.check _ _ _ root oldSubject none 9 a2Row rfl rfl rfl
    (by intro same; cases same) ⟨rfl, rfl⟩) (by intro _ h; cases h)

private theorem noPendingGrantAtSlot (f : TimedFleet.State)
    (held : f.fleet.occupied = [heldSlot]) (paid : f.fleet.grantReplies 3 = some (.committed ⟨0, 2⟩)) :
    ∀ id, ¬ NativeDrain.HeldPendingGrant f 0 id := by
  rintro id ⟨res, present, exactId, _, _, _, pending, _⟩
  rw [held] at present
  obtain rfl := List.mem_singleton.mp present
  change 3 = id at exactId
  subst id
  cases paid.symm.trans pending

private theorem finishCoverage {d next : NativeDrain.State} {f g : TimedFleet.State}
    {p issue epoch target} (move : NativeDrain.Step d f p (.finishSwitch issue epoch target) next g) :
    d.coveredAtSwitch f issue epoch := by cases move; assumption

private theorem fixtureOrdinaryCoverage (merge : OpaqueMerge.State) :
    ((lateReverseTapeState merge 27).native.drain.ledger (lateReverseTapeState merge 27).fleet 0).covered := by
  have step := (lateReverseTapeEdge merge 27 (by decide)).1
  change RuleRunner.Step Original (lateReverseTapeState merge 27) .dispatch (.drain (.finishSwitch 0 1 .a1))
    (lateReverseTapeState merge 28) at step
  have coverage := finishCoverage step.drainEffect
  intro addr effect saved
  rcases coverage.2.1 addr effect saved with disposed | ⟨id, _, payable⟩
  · exact disposed
  · exact (noPendingGrantAtSlot (lateReverseTapeState merge 27).fleet rfl rfl id payable.1).elim

private theorem checkedLateOrdinaryCoverage (merge : OpaqueMerge.State) :
    ((checkedLate merge).native.drain.ledger (checkedLate merge).fleet 0).covered := by
  intro addr effect saved
  change ((lateReverseTapeState merge 27).native.drain.rows 0).effects addr = some effect at saved
  change ∃ d, ((lateReverseTapeState merge 27).native.drain.rows 0).dispositions addr = some d
  exact fixtureOrdinaryCoverage merge addr effect saved

private theorem checkedLateTypedCoverage (merge : OpaqueMerge.State) :
    (checkedLate merge).native.dutyDrain.covered (checkedLate merge).fleet 0 .a2 0 := by
  let s := checkedLate merge
  have resolve : s.native.dutyDrain.resolve s.fleet 0 0 (.work 4) = some ⟨oldDebt, .carry⟩ := by
    apply NativeDutyDrain.State.resolveCarry rfl rfl (by intro h; exact h rfl)
    · rintro (⟨row, found, bad⟩ | impossible)
      · have same : lateRow = row := Option.some.inj found
        subst row
        rcases bad with stale | closed | ⟨_, stopped, _⟩
        · exact stale rfl
        · cases closed
        · cases stopped
      · exact impossible
    · exact NativeDutyDrain.eligibleOfSource rfl rfl ⟨lateRow, rfl, rfl, Or.inl rfl⟩ ⟨_, rfl, rfl, rfl⟩
  have only (duty : NativeDuties.Duty) :
      (∃ debt, s.native.dutyDrain.cut s.fleet 0 .a2 0 duty = some debt) ∨
      (∃ rec, s.native.dutyDrain.proposals (0, 0, duty) = some rec) → duty = .work 4 := by
    rintro (⟨debt, found⟩ | ⟨record, found⟩)
    · rw [NativeDutyDrain.State.frozenCut rfl] at found
      change (NativeDutyDrain.eligible (lateReverseTapeState merge 17).fleet 0 duty).orElse
        (fun _ => none) = some debt at found
      cases seen : NativeDutyDrain.eligible (lateReverseTapeState merge 17).fleet 0 duty with
      | none => simp [seen] at found
      | some actual =>
        have src := (NativeDutyDrain.eligibleSource seen).1
        cases duty with
        | work id =>
          by_cases eq : id = 4
          · exact congrArg NativeDuties.Duty.work eq
          · change (put (fun _ => none) 4 (some _) id).map _ = some actual at src
            simp [put, eq] at src
        | parent id => cases src
        | refusal id => cases src
    · change put (fun _ => none) (0, 0, NativeDuties.Duty.work 4) (some _) (0, 0, duty) = some record at found
      by_cases eq : duty = .work 4
      · exact eq
      · simp [put, eq] at found
  constructor
  · intro duty debt saved
    obtain rfl := only duty (Or.inl ⟨debt, saved⟩)
    rw [resolve]
    rfl
  · intro duty record saved
    obtain rfl := only duty (Or.inr ⟨record, saved⟩)
    rw [resolve]
    rfl

private def installMode (s : RuleRunner.State) (row : Issue) (mode : OpaqueModeDrain.Mode)
    (generation : Nat) : RuleRunner.State :=
  let fleet := NativeDrain.reflect s.fleet 0 row mode generation
  {s with fleet, native := {s.native with
    drain := (s.native.drain.handoverGrants s.fleet 0 mode generation).setControl 0
      {phase := .active mode, epoch := generation}
    dutyDrain := Original.afterNativeDutyDrain s 0 fleet (.finishSwitch 0 generation mode)}}

private def installedLegacy (merge : OpaqueMerge.State) :=
  installMode (checkedLate merge) lateRow .a1 1

private theorem installLegacyStep (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (checkedLate merge) .dispatch (.drain (.finishSwitch 0 1 .a1))
      (installedLegacy merge) := by
  let s := checkedLate merge
  have noWorker : s.native.drain.workerCovered s.fleet 0 := by
    intro worker held
    change worker ∈ ([] : List NativeDrain.CommittedWorker) at held
    cases held
  exact .drain _ rfl (.finishSwitch _ _ 0 lateRow .a2 .a1 1 rfl (by intro h; cases h) rfl rfl rfl
    (NativeDrain.State.coveredAtSwitchOfNoneHeld _ _ _ 1 (checkedLateOrdinaryCoverage merge)
      (noPendingGrantAtSlot s.fleet rfl rfl) noWorker))
    (by intro _ h; cases h) (Or.inr (Or.inr (by intro h; cases h))) (Or.inr (Or.inr (checkedLateTypedCoverage merge)))

private def reversing (merge : OpaqueMerge.State) :=
  fenceState (installedLegacy merge) {lateRow with stepless := false} .a1 .a2 2

private theorem reverseFenceStep (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (installedLegacy merge) .dispatch (.drain (.fence 0 .a2)) (reversing merge) :=
  .drain _ rfl (.fence _ _ 0 {lateRow with stepless := false} .a1 .a2
    rfl (by intro h; cases h) rfl rfl rfl (by decide))
    (by intro _ h; cases h) (Or.inr (Or.inr (by intro h; cases h))) trivial

private def executableCut (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := reversing merge
  let fleet := NativeDuties.recordAnswer s.fleet 5 8 ask
  {s with fleet, native := {s.native with
    duties := s.native.duties.markSource (.answer 5) root 8
    choice := s.native.captureChoice s.fleet fleet}}

private theorem answerFirstWaitStep (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (reversing merge) .dispatch (.duties (.answer 5 8)) (executableCut merge) :=
  .duties _ trivial (.answer _ _ _ 5 8 ask rfl rfl ⟨rfl, rfl⟩) (by intro _ h; cases h)

private abbrev coreLabel (e : V6.Event) : TimedFleet.Event :=
  .base (.engine (.engine e))

private def updateWorld (s : RuleRunner.State) (e : V6.Event) (w : World) : RuleRunner.State :=
  let fleet := s.fleet.afterBase (.engine (.engine e)) {fleet s with engine := {(fleet s).engine with world := w}}
  {s with fleet, native := s.native.captureFleet s.fleet (coreLabel e) fleet}

private theorem liftCore {s : RuleRunner.State} {w : World} {p e}
    (move : Move (world s) p e w) (current : V7.Event.currentV7 e = true)
    (regular : TimedFleet.regular (.engine (.engine e))) (sample : s.fleet.baseGuard (.engine (.engine e)))
    (allowed : Fleet.allowCore (.engine e)) (gate : (fleet s).engineGate (.engine e))
    (gap : s.gap = none) (unattached : s.modeIssue = none)
    (native : Original.permitsNativeFleet s (coreLabel e) (updateWorld s e w).fleet)
    (drain : Original.permitsDrainFleet s (coreLabel e) (updateWorld s e w).fleet) :
    RuleRunner.Step Original s p (.fleet (coreLabel e)) (updateWorld s e w) :=
  .fleet s (.native (.base _ _ _ _ (.engine _ _ _ _ (.engine _ _ _ _ move current) allowed gate) regular sample))
    (by apply RuleRunner.State.keepsModeAtOfKeepsMode; intro i h; rw [unattached] at h; cases h)
    gap trivial (Or.inl rfl) native drain

private theorem leavesDrainRows {s t : RuleRunner.State} {e : TimedFleet.Event}
    (found : ∀ i, (world t).dispatch.issues i = (world s).dispatch.issues i)
    (queued : ∀ i a, NativeDrain.captureQueue s.native.drain s.fleet t.fleet e i a = none)
    (consumed : ∀ i a, NativeDrain.captureCommit s.fleet t.fleet e i a = false) :
    Original.permitsDrainFleet s e t.fleet := by
  unfold RuleRunner.Rules.permitsDrainFleet
  split
  · trivial
  · refine ⟨fun i x stored => ⟨x, (found i).trans stored, rfl, rfl⟩, ?_, ?_⟩
    · intro i addr effect written
      rw [queued i addr] at written
      cases written
    · intro i addr written
      rw [consumed i addr] at written
      cases written

private def departedInDrain (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := executableCut merge
  updateWorld s (.attemptEnded 3) {(world s) with daemon := {(world s).daemon with
    attempts := put (world s).daemon.attempts 3 (some {readerAttempt with phase := .ended})}}

private theorem departInDrainStep (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (executableCut merge) .daemon (.fleet (coreLabel (.attemptEnded 3)))
      (departedInDrain merge) :=
  liftCore (.endAttempt _ 3 readerAttempt rfl (by decide)) rfl trivial ⟨_, rfl, rfl⟩
    trivial trivial rfl rfl ⟨trivial, trivial⟩
    (leavesDrainRows (fun _ => rfl) (fun _ ⟨kind, _⟩ => by cases kind <;> rfl)
      (fun _ ⟨kind, _⟩ => by cases kind <;> rfl))

private theorem updateWorldPreservesDrain (s : RuleRunner.State) (event : V6.Event) (w : World)
    (noCapture : ∀ i a, NativeDrain.captureQueue s.native.drain s.fleet (updateWorld s event w).fleet
        (coreLabel event) i a = none ∧
      NativeDrain.captureCommit s.fleet (updateWorld s event w).fleet (coreLabel event) i a = false) :
    (updateWorld s event w).native.drain = s.native.drain := by
  have stable := NativeDrain.afterFleetUnchanged noCapture
  change (if s.native.limits.isSome then s.native.drain.afterFleet s.fleet (coreLabel event)
      (updateWorld s event w).fleet else s.native.drain) = s.native.drain
  rw [stable]
  split <;> rfl

private theorem frozenEmptyWorkersFrame (s : RuleRunner.State) (row : Issue)
    (old target : OpaqueModeDrain.Mode) (generation : Nat) (empty : s.native.drain.committedWorkers = []) :
    (fenceState s row old target generation).native.drain =
      s.native.drain.setControl 0 {phase := .draining old target, epoch := generation} := by
  change (s.native.drain.freezeWorkers s.fleet 0 generation).setControl 0 _ = _
  rw [NativeDrain.State.freezeWorkersWhenEmpty _ _ _ _ empty]

private theorem installNoGrantFrame (s : RuleRunner.State) (row : Issue)
    (mode : OpaqueModeDrain.Mode) (generation : Nat) (noneHeld : ∀ id, ¬ NativeDrain.HeldPendingGrant s.fleet 0 id) :
    (installMode s row mode generation).native.drain =
      s.native.drain.setControl 0 {phase := .active mode, epoch := generation} := by
  change (s.native.drain.handoverGrants s.fleet 0 mode generation).setControl 0 _ = _
  rw [NativeDrain.State.handoverGrantsNoneHeld _ _ _ _ _ noneHeld]

private theorem departedDrainFrame (merge : OpaqueMerge.State) :
    (departedInDrain merge).native.drain =
      ((checkedLate merge).native.drain.setControl 0 {phase := .active .a1, epoch := 1}).setControl 0
        {phase := .draining .a1 .a2, epoch := 2} := by
  have afterLegacy : (installedLegacy merge).native.drain =
      (checkedLate merge).native.drain.setControl 0 {phase := .active .a1, epoch := 1} :=
    installNoGrantFrame _ _ _ _ (noPendingGrantAtSlot (checkedLate merge).fleet rfl rfl)
  have empty : (installedLegacy merge).native.drain.committedWorkers = [] := by
    rw [afterLegacy]
    rfl
  calc
    (departedInDrain merge).native.drain = (executableCut merge).native.drain :=
      updateWorldPreservesDrain _ _ _ (fun _ ⟨kind, _⟩ => by cases kind <;> exact ⟨rfl, rfl⟩)
    _ = (reversing merge).native.drain := rfl
    _ = (installedLegacy merge).native.drain.setControl 0 {phase := .draining .a1 .a2, epoch := 2} :=
      frozenEmptyWorkersFrame _ _ _ _ _ empty
    _ = _ := by rw [afterLegacy]

private def installedNative (merge : OpaqueMerge.State) :=
  installMode (departedInDrain merge) reversedRow .a2 2

private theorem installNativeStep (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (departedInDrain merge) .dispatch (.drain (.finishSwitch 0 2 .a2))
      (installedNative merge) := by
  let s := departedInDrain merge
  have sameRows := congrArg (fun drain : NativeDrain.State => drain.rows 0) (departedDrainFrame merge)
  have ordinary : (s.native.drain.ledger s.fleet 0).covered := by
    intro addr effect saved
    change (s.native.drain.rows 0).effects addr = some effect at saved
    change ∃ outcome, (s.native.drain.rows 0).dispositions addr = some outcome
    rw [sameRows] at saved ⊢
    exact checkedLateOrdinaryCoverage merge addr effect saved
  have noWorker : s.native.drain.workerCovered s.fleet 0 := by
    have empty : s.native.drain.workerCuts = fun _ => none := by
      change (departedInDrain merge).native.drain.workerCuts = _
      rw [departedDrainFrame]
      rfl
    intro worker member
    change worker ∈ (s.native.drain.workerCuts _).getD [] at member
    rw [empty] at member
    cases member
  have typed : s.native.dutyDrain.covered s.fleet 0 .a1 1 := by
    intro duty saved found
    cases duty <;> cases found
  exact .drain _ rfl (.finishSwitch _ _ 0 reversedRow .a1 .a2 2 rfl (by intro h; cases h) rfl rfl rfl
    (NativeDrain.State.coveredAtSwitchOfNoneHeld _ _ _ 2 ordinary (noPendingGrantAtSlot s.fleet rfl rfl) noWorker))
    (by intro _ h; cases h) (Or.inr (Or.inr (by intro h; cases h))) (Or.inr (Or.inr typed))

private def clearWait (s : RuleRunner.State) (issue : IssueId) : RuleRunner.State :=
  updateWorld s (.wakePersonWait issue) {(world s) with daemon := {(world s).daemon with
    personWaits := put (world s).daemon.personWaits issue none}}

private theorem clearWaitStep (s : RuleRunner.State) (issue : IssueId) {limits : Limits}
    (configured : s.native.limits = some limits) (quiet : s.native.pendingInput = none)
    (gap : s.gap = none) (mode : s.modeIssue = none)
    (ready : s.fleet.wakeReady issue) (permitted : Original.permitsWake s issue) :
    RuleRunner.Step Original s .daemon (.fleet (coreLabel (.wakePersonWait issue))) (clearWait s issue) := by
  have boundary := ready
  obtain ⟨id, _, _, registered, answered, _⟩ := ready
  have native : Original.permitsNativeFleet s (coreLabel (.wakePersonWait issue)) (clearWait s issue).fleet := by
    rw [RuleRunner.Rules.permitsNativeFleet, configured]
    exact ⟨by simp [RuleRunner.Rules.allowsNormal, quiet], permitted⟩
    all_goals intro _ bad; cases bad
  exact liftCore (.wakePersonWait _ issue id registered answered) rfl trivial boundary trivial trivial gap mode native
    (leavesDrainRows (fun _ => rfl) (fun _ ⟨kind, _⟩ => by cases kind <;> rfl)
      (fun _ ⟨kind, _⟩ => by cases kind <;> rfl))

private def clearedAnswered (merge : OpaqueMerge.State) := clearWait (installedNative merge) 0

private theorem clearAnsweredStep (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (installedNative merge) .daemon (.fleet (coreLabel (.wakePersonWait 0)))
      (clearedAnswered merge) := by
  let newRow : Issue := {reversedRow with stepless := true}
  exact clearWaitStep _ 0 (show (installedNative merge).native.limits = some {} from rfl) rfl rfl rfl
    ⟨5, ask, newRow, rfl, rfl, rfl, rfl, rfl, Or.inl rfl⟩
    ⟨5, ask, rfl, rfl, rfl, rfl, ⟨heldSlot, List.mem_cons_self .., rfl, Or.inr ⟨⟨0, 2⟩, rfl⟩⟩,
      Or.inl ⟨newRow, rfl, rfl, rfl, rfl, rfl⟩⟩

private def acceptWait (s : RuleRunner.State) (issue : IssueId) (id : Nat) : RuleRunner.State :=
  updateWorld s (.acceptPersonWait issue) {(world s) with daemon := {(world s).daemon with
    personWaits := put (world s).daemon.personWaits issue (some id)}}

private theorem acceptWaitStep (s : RuleRunner.State) (issue : IssueId) (id : Nat) (request : PersonAsk)
    {limits : Limits} (configured : s.native.limits = some limits) (quiet : s.native.pendingInput = none)
    (gap : s.gap = none) (mode : s.modeIssue = none)
    (declared : (world s).agents.personWaitIntents issue = some id)
    (written : (world s).dispatch.personAsks id = some request)
    (scope : request.key.issue = issue) (fresh : (world s).daemon.personWaits issue = none)
    (current : s.fleet.current request.key) (held : (fleet s).hasAdmittedSlot request.key) :
    RuleRunner.Step Original s .daemon (.fleet (coreLabel (.acceptPersonWait issue))) (acceptWait s issue id) := by
  have target : (world (acceptWait s issue id)).daemon.personWaits issue = some id := by
    change put (world s).daemon.personWaits issue (some id) issue = some id
    simp [put]
  have native : Original.permitsNativeFleet s (coreLabel (.acceptPersonWait issue)) (acceptWait s issue id).fleet := by
    rw [RuleRunner.Rules.permitsNativeFleet, configured]
    exact ⟨by simp [RuleRunner.Rules.allowsNormal, quiet], id, request, declared, written, scope, target, current, held⟩
    all_goals intro _ bad; cases bad
  exact liftCore (.acceptPersonWait _ issue id declared fresh) rfl trivial trivial trivial trivial gap mode native
    (leavesDrainRows (fun _ => rfl) (fun _ ⟨kind, _⟩ => by cases kind <;> rfl)
      (fun _ ⟨kind, _⟩ => by cases kind <;> rfl))

private def acceptedUnanswered (merge : OpaqueMerge.State) := acceptWait (clearedAnswered merge) 0 6

private theorem acceptUnansweredStep (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (clearedAnswered merge) .daemon (.fleet (coreLabel (.acceptPersonWait 0)))
      (acceptedUnanswered merge) := by
  let newRow : Issue := {reversedRow with stepless := true}
  exact acceptWaitStep _ 0 6 ask (show (clearedAnswered merge).native.limits = some {} from rfl) rfl rfl rfl
    rfl rfl rfl rfl ⟨newRow, rfl, rfl, Or.inl rfl⟩
    ⟨heldSlot, List.mem_cons_self .., rfl, Or.inr ⟨⟨0, 2⟩, rfl⟩⟩


private def tapeState (merge : OpaqueMerge.State) (n : Nat) : RuleRunner.State :=
  if n ≤ 17 then lateReverseTapeState merge n
  else match n with
  | 18 => ordinaryStage merge 0
  | 19 => ordinaryStage merge 1
  | 20 => ordinaryStage merge 2
  | 21 => ordinaryStage merge 3
  | 22 => ordinaryStage merge 4
  | 23 => ordinaryDone merge
  | 24 => carriedOldWork merge
  | 25 => checkedLate merge
  | 26 => installedLegacy merge
  | 27 => reversing merge
  | 28 => executableCut merge
  | 29 => departedInDrain merge
  | 30 => installedNative merge
  | 31 => clearedAnswered merge
  | _ => acceptedUnanswered merge

private abbrev grantRef : RuleRunner.RequestRef := .grant 3

private theorem grantIsNotWork (id : Nat) : grantRef ≠ .work id := by intro h; cases h

private def offered : RuleRunner.SenderState := {offered := put (fun _ => none) grantRef (some ())}
private def arrived : RuleRunner.SenderState := {offered with arrived := put (fun _ => none) grantRef (some ())}
private def received : RuleRunner.SenderState :=
  {arrived with
    reply := put arrived.reply grantRef (some (.grant (.committed ⟨0, 2⟩)))
    offered := put arrived.offered grantRef none
    arrived := put arrived.arrived grantRef none
    expired := put arrived.expired grantRef none}

private def tapeEvent (n : Nat) : RuleRunner.Event :=
  if n = 2 then .fleet (.base (.admission (.reserve 3)))
  else if n = 3 then .fleet (.base (.admission (.reply 3)))
  else if n < 17 then lateReverseTapeEvent n
  else match n with
  | 17 => .drain (.fence 0 .a1)
  | 18 => .drain (.complete 0 (.admissionGrant 0, 3))
  | 19 => .drain (.complete 0 (.start, 3))
  | 20 => .drain (.complete 0 (.executionGrant, 3))
  | 21 => .drain (.complete 0 (.personAsk, 5))
  | 22 => .drain (.complete 0 (.personAsk, 6))
  | 23 => .dutyDrain 0 0 (.work 4) ⟨oldDebt, .carry⟩
  | 24 => .duties (.check root oldSubject none 9)
  | 25 => .drain (.finishSwitch 0 1 .a1)
  | 26 => .drain (.fence 0 .a2)
  | 27 => .duties (.answer 5 8)
  | 28 => .fleet (coreLabel (.attemptEnded 3))
  | 29 => .drain (.finishSwitch 0 2 .a2)
  | 30 => .fleet (coreLabel (.wakePersonWait 0))
  | 31 => .fleet (coreLabel (.acceptPersonWait 0))
  | 32 => .sender (.offer grantRef)
  | 33 => .sender (.arrive grantRef)
  | 34 => .sender (.receive grantRef)
  | _ => .fleet .tick

private def tapeOwner (n : Nat) : Part :=
  if n < 17 then lateReverseTapeOwner n
  else match n with
  | 28 | 30 | 31 | 33 | 34 => .daemon
  | _ => .dispatch

private def tapeSender : Nat → RuleRunner.SenderState
  | 33 => offered
  | 34 => arrived
  | n => if 35 ≤ n then received else {}

private def tapeSenderEvent : Nat → Option RuleRunner.SenderAction
  | 32 => some (.offer grantRef)
  | 33 => some (.arrive grantRef)
  | 34 => some (.receive grantRef)
  | _ => none

private theorem tapeEdge (merge : OpaqueMerge.State) (n : Nat) (inside : n < 35) :
    ComposedStep Original (tapeState merge n) (tapeSender n) (tapeOwner n)
      (tapeEvent n) (tapeSenderEvent n) (tapeState merge (n+1)) (tapeSender (n+1)) := by
  by_cases before : n < 17
  · have sender (m : Nat) (early : m ≤ 17) : tapeSender m = {} := by
      unfold tapeSender
      split <;> try omega
      simp [show ¬ 35 ≤ m by omega]
    have noneAt : tapeSenderEvent n = none := by unfold tapeSenderEvent; split <;> first | rfl | omega
    have eventMatches : tapeEvent n = lateReverseTapeEvent n := by
      by_cases reserve : n = 2
      · subst n; rfl
      by_cases reply : n = 3
      · subst n; rfl
      simp [tapeEvent, reserve, reply, before]
    simpa [tapeState, Nat.le_of_lt before, show n+1 ≤ 17 by omega, eventMatches, tapeOwner, before,
      sender n (by omega), sender (n+1) (by omega), noneAt] using lateReverseTapeEdge merge n (by omega)
  have atLeast : 17 ≤ n := Nat.le_of_not_gt before
  obtain ⟨offset, rfl⟩ := Nat.exists_eq_add_of_le atLeast
  rcases offset with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | extra
  · exact ⟨firstFenceStep merge, rfl, Or.inr (Or.inl trivial)⟩
  · exact ⟨ordinaryCompletionStepAt merge 0 (by decide), rfl, Or.inr (Or.inl trivial)⟩
  · exact ⟨ordinaryCompletionStepAt merge 1 (by decide), rfl, Or.inr (Or.inl trivial)⟩
  · exact ⟨ordinaryCompletionStepAt merge 2 (by decide), rfl, Or.inr (Or.inl trivial)⟩
  · exact ⟨ordinaryCompletionStepAt merge 3 (by decide), rfl, Or.inr (Or.inl trivial)⟩
  · exact ⟨ordinaryCompletionStepAt merge 4 (by decide), rfl, Or.inr (Or.inl trivial)⟩
  · exact ⟨carryOldWorkStep merge, rfl, Or.inr (Or.inl trivial)⟩
  · exact ⟨checkLateStep merge, rfl, Or.inr (Or.inl trivial)⟩
  · exact ⟨installLegacyStep merge, rfl, Or.inr (Or.inl trivial)⟩
  · exact ⟨reverseFenceStep merge, rfl, Or.inr (Or.inl trivial)⟩
  · exact ⟨answerFirstWaitStep merge, rfl, Or.inr (Or.inl trivial)⟩
  · exact ⟨departInDrainStep merge, rfl, Or.inr (Or.inl trivial)⟩
  · exact ⟨installNativeStep merge, rfl, Or.inr (Or.inl trivial)⟩
  · exact ⟨clearAnsweredStep merge, rfl, Or.inr (Or.inl trivial)⟩
  · exact ⟨acceptUnansweredStep merge, rfl, Or.inr (Or.inl trivial)⟩
  · refine ⟨rfl, ⟨rfl, .offer {} grantRef grantIsNotWork ?_ ?_ rfl rfl⟩, Or.inr (Or.inl trivial)⟩
    · intro h; cases h
    · intro h; cases h
  · exact ⟨rfl, ⟨rfl, .arrive offered grantRef grantIsNotWork rfl rfl rfl⟩, Or.inr (Or.inl trivial)⟩
  · refine ⟨rfl, ⟨rfl, .receive arrived grantRef (.grant (.committed ⟨0, 2⟩))
      grantIsNotWork ?_ rfl rfl rfl rfl⟩, Or.inr (Or.inl trivial)⟩
    intro h
    cases h
  · omega

private def reversePrefix (merge : OpaqueMerge.State) : FairContinuation.Prefix Original 35 where
  state := tapeState merge
  sender := tapeSender
  owner := tapeOwner
  event := tapeEvent
  senderEvent := tapeSenderEvent
  valid := tapeEdge merge

private def clockSample (s : RuleRunner.State) (n : Nat) : RuleRunner.State :=
  {s with fleet := {s.fleet with now := s.fleet.now + n}}

private theorem clockStep (s : RuleRunner.State) (n : Nat) {limits : Limits}
    (configured : s.native.limits = some limits) (quiet : s.native.pendingInput = none)
    (noRelease : s.native.pendingRelease = none) (gap : s.gap = none) (mode : s.modeIssue = none)
    (noWorker : ∀ id key, (world s).daemon.attempts id ≠ some ⟨key, .worker, .running⟩) :
    RuleRunner.Step Original (clockSample s n) .daemon (.fleet .tick) (clockSample s (n+1)) := by
  let sample := clockSample s n
  let after := {sample.fleet with now := sample.fleet.now+1}
  let tick : RuleRunner.State := {sample with fleet := after, native := sample.native.captureFleet sample.fleet .tick after}
  have step : RuleRunner.Step Original sample .daemon (.fleet .tick) tick := by
    refine .fleet sample (.native (.tick sample.fleet)) (by intro i h; rw [show sample.modeIssue = none from mode] at h; cases h)
      gap trivial (Or.inl rfl) ?_ ?_
    · simp [RuleRunner.Rules.permitsNativeFleet, configured, RuleRunner.Rules.allowsNormal, quiet, sample, clockSample]
    · rw [RuleRunner.Rules.permitsDrainFleet, show sample.native.limits = some limits from configured]
      exact ⟨fun _ row found => ⟨row, found, rfl, rfl⟩, (by rintro _ ⟨kind, id⟩ _ h; cases kind <;> cases h),
        (by rintro _ ⟨kind, id⟩ h; cases kind <;> cases h)⟩
  have meters : NativeTiming.meters sample.fleet sample.native.spent after.now = sample.native.spent := by
    funext id
    unfold NativeTiming.meters
    cases present : (world sample).daemon.attempts id with
    | none => rfl
    | some attempt =>
      obtain ⟨key, role, phase⟩ := attempt
      cases role <;> cases phase <;> first | exact (noWorker id key present).elim | rfl
  have drain : sample.native.drain.afterFleet sample.fleet .tick after = sample.native.drain :=
    NativeDrain.afterFleetUnchanged (by rintro _ ⟨kind, _⟩; cases kind <;> exact ⟨rfl, rfl⟩)
  have sameNative : tick.native = sample.native := by
    have absent : sample.native.pendingRelease = none := noRelease
    simp [tick, RuleRunner.NativeState.captureFleet, RuleRunner.NativeState.afterFleet, drain,
      NativeDuties.State.captureFleet, NativeChoice.observesFleet, absent, meters]
    generalize sample.native = native at absent ⊢
    cases native
    simp_all
  have same : tick = clockSample s (n+1) := by
    change ({sample with fleet := after, native := tick.native} : RuleRunner.State) = clockSample s (n+1)
    rw [sameNative]
    rfl
  rwa [same] at step

private def waitTail (merge : OpaqueMerge.State) : Runner Original where
  state := clockSample (acceptedUnanswered merge)
  owner _ := .daemon
  event _ := .fleet .tick
  sender _ := received
  senderEvent _ := none
  valid n := by
    simp only [Nat.not_lt_zero, ite_false]
    have absent (id : Nat) (key : EscalationKey) :
        (world (acceptedUnanswered merge)).daemon.attempts id ≠ some ⟨key, .worker, .running⟩ := by
      by_cases exactId : id = 3
      · subst id
        intro equal
        have incompatible : Role.architect = .worker := congrArg Attempt.role (Option.some.inj equal)
        cases incompatible
      · intro equal
        change put (put (put (fun _ => none) 3 (some (⟨root, .architect, .pending⟩ : Attempt)))
          3 (some readerAttempt)) 3 (some {readerAttempt with phase := .ended}) id = _ at equal
        simp [put, exactId] at equal
    exact ⟨clockStep (acceptedUnanswered merge) n (show (acceptedUnanswered merge).native.limits = some {} from rfl)
      rfl rfl rfl rfl absent, rfl, Or.inr (Or.inl trivial)⟩

private theorem tailUniform (merge : OpaqueMerge.State) : (waitTail merge).originalUntil = 0 := rfl

private theorem tailInitialState (merge : OpaqueMerge.State) :
    (waitTail merge).state 0 = (reversePrefix merge).state 35 := by
  change clockSample (acceptedUnanswered merge) 0 = tapeState merge 35
  have start : ∀ s, clockSample s 0 = s := by intro s; cases s; rfl
  rw [start]
  simp only [tapeState, show ¬ 35 ≤ 17 by decide, ite_false]

private theorem tailInitialSender (merge : OpaqueMerge.State) :
    (waitTail merge).sender 0 = (reversePrefix merge).sender 35 := by
  change received = tapeSender 35
  simp only [tapeSender, Nat.le_refl, ite_true]

private def reverseRun (merge : OpaqueMerge.State) : Runner Original :=
  (reversePrefix merge).join (waitTail merge) (tailUniform merge) (tailInitialState merge) (tailInitialSender merge)

private abbrev joinedPrefix (merge : OpaqueMerge.State) :=
  (reversePrefix merge).joinBefore (waitTail merge)
    (tailUniform merge) (tailInitialState merge) (tailInitialSender merge)

private theorem runStateBefore (merge : OpaqueMerge.State) (n : Nat) (early : n ≤ 35) :
    (reverseRun merge).state n = tapeState merge n :=
  ((joinedPrefix merge).1 n early).1

private theorem joinedTail (merge : OpaqueMerge.State) (n : Nat) (later : 35 ≤ n) :
    (reverseRun merge).state n = clockSample (acceptedUnanswered merge) (n-35) ∧
    (reverseRun merge).owner n = .daemon ∧ (reverseRun merge).event n = .fleet .tick ∧
    (reverseRun merge).senderEvent n = none := by
  obtain ⟨offset, rfl⟩ := Nat.exists_eq_add_of_le later
  let p := reversePrefix merge
  let tail := waitTail merge
  have uniform := tailUniform merge
  have state := tailInitialState merge
  have sender := tailInitialSender merge
  refine ⟨?_, p.joinOwnerAtTail tail uniform state sender offset, p.joinEventAtTail tail uniform state sender offset,
    p.joinSenderEventAtTail tail uniform state sender offset⟩
  change (p.join tail uniform state sender).state (35+offset) = _
  rw [p.joinStateAtTail tail uniform state sender offset, Nat.add_sub_cancel_left]
  exact rfl

private def entryFor (owner : Part) : RuleRunner.Event → Option Input
  | .fleet (.base (.engine (.engine (.create id)))) => some (.dispatch (.base (.engine (.engine (.create id)))))
  | .ingress (.ready id) => some (.ready id)
  | .sender (.arrive req) => some (.senderAccepted req)
  | .duties (.answer id _) => some (.personAnswer id 4)
  | .fleet e => if owner = .agent then some (.agent e) else none
  | e => nativeInputAt e

private structure BoundaryFacts (n : Nat) (p : Part) (event : RuleRunner.Event)
    (tag : Option RuleRunner.SenderAction) : Prop where
  nativeRead : ∀ i, nativeInputAt event = some i → entryFor p event = some i
  nativeWrite : ∀ i, i.isNativeIntake → entryFor p event = some i → nativeInputAt event = some i
  ready : ∀ id, entryFor p event = some (.ready id) ↔ event = .ingress (.ready id)
  readyAt : ∀ id, event = .ingress (.ready id) → n = 6 ∧ id = 3
  noStop : ∀ stop, entryFor p event ≠ some (.stopFeed stop) ∧ event ≠ .ingress (.stopFeed stop)
  connects : ∀ id, timedEvent event = some (.connected id) → n = 7 ∧ id = 3
  answers : ∀ id, timedEvent event = some (.base (.engine (.engine (.answerAsk id)))) → n = 27 ∧ id = 5
  noBegin : ∀ id, timedEvent event ≠ some (.beginRelease id)
  noEnd : ∀ id, entryFor p event ≠ some (.releaseEnd id) ∧ event ≠ .releaseEndInput id
  noLoss : ∀ id, event ≠ .request (.lose id)
  noDisconnect : event ≠ .gap .disconnect
  agentRecorded : ∀ e, p = .agent → timedEvent event = some e → entryFor p event = some (.agent e)
  arrive : ∀ ref, tag = some (.arrive ref) → entryFor p event = some (.senderAccepted ref)
  arriveAt : ∀ ref, entryFor p event = some (.senderAccepted ref) → (n = 32 ∨ n = 33) ∧ ref = grantRef
  noReplyLoss : ∀ ref, tag ≠ some (.lose ref)
  noSilence : ∀ ref, tag ≠ some (.silence ref)
  notController : p ≠ .controller
  dispatchRecorded : ∀ e, p = .dispatch → timedEvent event = some e → DispatchCommand e →
    entryFor p event = some (.dispatch e)

private theorem tapeBoundary (merge : OpaqueMerge.State) (n : Nat) :
    BoundaryFacts n ((reverseRun merge).owner n) ((reverseRun merge).event n) ((reverseRun merge).senderEvent n) := by
  by_cases early : n < 35
  · obtain ⟨owner, label, tag⟩ := (joinedPrefix merge).2 n early
    unfold reverseRun
    rw [owner, label, tag]
    change BoundaryFacts n (tapeOwner n) (tapeEvent n) (tapeSenderEvent n)
    rcases n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ |
      _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | n
    all_goals first | omega | constructor
    all_goals simp [tapeOwner, tapeEvent, tapeSenderEvent, lateReverseTapeOwner, lateReverseTapeEvent,
      R9.dutyDepartureEvent, R9.dutyDepartureOwner, RuleRunner.grantLaunchEvent, RuleRunner.grantLaunchOwner,
      entryFor, nativeInputAt, Input.isNativeIntake, timedEvent, RuleRunner.Event.capturedFleet, coreLabel,
      RuleRunner.EligibilityVerdict.event, DispatchCommand, NativeDuties.Event.timedEvent]
    all_goals intro i native equal; cases equal <;> cases native
  · obtain ⟨_, owner, label, tag⟩ := joinedTail merge n (by omega)
    rw [owner, label, tag]
    constructor <;> simp [entryFor, nativeInputAt, Input.isNativeIntake, timedEvent, RuleRunner.Event.capturedFleet, DispatchCommand]

private def reverseInputs (merge : OpaqueMerge.State) : InputTrace :=
  FairContinuation.sampleScript
    (fun n => entryFor ((reverseRun merge).owner n) ((reverseRun merge).event n)) (fun _ => true) {}

private theorem reverseBoots (merge : OpaqueMerge.State) : Boots (reverseRun merge) := by
  refine ⟨⟨_, _, _, rfl⟩, ⟨.a2, rfl⟩, ?_, ?_, rfl, rfl⟩
  · intro c h; cases h
  · intro c h; cases h

private theorem reverseCausal (merge : OpaqueMerge.State) :
    CausalInputs (reverseRun merge) (reverseInputs merge) := by
  let r := reverseRun merge
  let input := reverseInputs merge
  have entry (n : Nat) : input.at n = entryFor (r.owner n) (r.event n) := by simp [input, reverseInputs, r]
  have fact (n : Nat) := tapeBoundary merge n
  refine ⟨⟨⟨?_, ?_⟩, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_,
    FairContinuation.sampleScriptDelivers (by intro _ _ _ _; rfl),
    FairContinuation.sampleScriptListed, FairContinuation.sampleScriptOrdered, rfl⟩, ?_, ?_, ?_⟩
  · intro n value seen; rw [entry]; exact (fact n).nativeRead value seen
  · intro n value typed seen; rw [entry] at seen; exact (fact n).nativeWrite value typed seen
  · intro n id; rw [entry]; exact (fact n).ready id
  · intro n stop; rw [entry]; exact ⟨fun h => ((fact n).noStop stop).1 h |>.elim,
      fun h => ((fact n).noStop stop).2 h |>.elim⟩
  · intro n id seen
    obtain ⟨rfl, rfl⟩ := (fact n).connects id seen
    exact ⟨6, by decide, rfl⟩
  · intro n askId seen
    obtain ⟨rfl, rfl⟩ := (fact n).answers askId seen
    exact ⟨ask, rfl, rfl⟩
  · intro n id taken; exact ((fact n).noBegin id taken).elim
  · intro n id; rw [entry]; exact ⟨fun h => ((fact n).noEnd id).1 h |>.elim,
      fun h => ((fact n).noEnd id).2 h |>.elim⟩
  · intro n id lost; exact ((fact n).noLoss id lost).elim
  · intro n disconnected; exact ((fact n).noDisconnect disconnected).elim
  · intro n e _ owner seen; rw [entry]; exact (fact n).agentRecorded e owner seen
  · intro n ref seen; rw [entry]; exact (fact n).arrive ref seen
  · intro n ref seen; exact ((fact n).noReplyLoss ref seen).elim
  · intro n ref seen; exact ((fact n).noSilence ref seen).elim
  · intro n _ byController _; exact ((fact n).notController byController).elim
  · intro n e owner seen tagged; rw [entry]; exact (fact n).dispatchRecorded e owner seen tagged
  · intro n id seen
    obtain ⟨rfl, rfl⟩ := (fact n).readyAt id seen
    exact ⟨5, by decide, root, rfl, rfl, rfl⟩
  · intro n stop seen; exact ((fact n).noStop stop).2 seen |>.elim
  · intro n ref seen
    rw [entry] at seen
    obtain ⟨lower, rfl⟩ := (fact n).arriveAt ref seen
    refine ⟨4, by omega, ?_⟩
    intro h
    cases h

open FairContinuation

private abbrev tailSample (merge : OpaqueMerge.State) (n : Nat) := clockSample (acceptedUnanswered merge) n
private def finalRow : Issue := { reversedRow with stepless := true }

private theorem onlyRootIssue (merge : OpaqueMerge.State) (n issue : Nat) {row : Issue}
    (found : (world (tailSample merge n)).dispatch.issues issue = some row) :
    issue = 0 ∧ row = finalRow := by
  by_cases h : issue = 0
  · subst issue
    exact ⟨rfl, (Option.some.inj found).symm⟩
  · have missing : (world (tailSample merge n)).dispatch.issues issue = none := by
      repeat' first
      | rfl
      | (change put _ 0 _ issue = none; simp only [put, h, ite_false])
    rw [missing] at found
    cases found

private theorem onlyEndedAttempt (merge : OpaqueMerge.State) (n id : Nat) {a : Attempt}
    (found : (world (tailSample merge n)).daemon.attempts id = some a) :
    id = 3 ∧ a = {readerAttempt with phase := .ended} := by
  by_cases h : id = 3
  · subst id
    exact ⟨rfl, (Option.some.inj found).symm⟩
  · change put (put (put (fun _ => none) 3 (some (⟨root, .architect, .pending⟩ : Attempt)))
      3 (some readerAttempt)) 3 (some {readerAttempt with phase := .ended}) id = some a at found
    simp [put, h] at found

private theorem tailNoReader (merge : OpaqueMerge.State) (n id : Nat) (key : EscalationKey) :
    ¬ (world (tailSample merge n)).currentArchitect key id := by
  intro live
  cases congrArg Attempt.phase (onlyEndedAttempt merge n id live.2).2

private theorem tailNoPending (merge : OpaqueMerge.State) (n id : Nat) (ticket : StartClock) :
    ¬ (timed (tailSample merge n)).pending id ticket := by
  intro pending
  cases congrArg Attempt.phase (onlyEndedAttempt merge n id pending.2.2).2

private theorem tailNotWakeReady (merge : OpaqueMerge.State) (n issue : Nat) :
    ¬ (timed (tailSample merge n)).wakeReady issue := by
  rintro ⟨id, _, row, registered, answered, _, found, _, _⟩
  obtain ⟨rfl, _⟩ := onlyRootIssue merge n issue found
  have idIsSix : id = 6 := (Option.some.inj registered).symm
  subst id
  cases answered

private theorem tailControl (merge : OpaqueMerge.State) (n issue : Nat) :
    ((tailSample merge n).native.drain.ledger (timed (tailSample merge n)) issue).toControl =
      (if issue = 0 then {phase := .active .a2, epoch := 2} else {}) := by
  by_cases h : issue = 0
  · subst issue
    rfl
  · have absent : (tailSample merge n).native.drain.control issue = none := by
      change put (put (put (put (fun _ => none) 0 (some _)) 0 (some _)) 0 (some _)) 0 (some _) issue = none
      simp [put, h]
    have missing : (world (tailSample merge n)).dispatch.issues issue = none := by
      cases found : (world (tailSample merge n)).dispatch.issues issue with
      | none => rfl
      | some row => exact (h (onlyRootIssue merge n issue found).1).elim
    change ((tailSample merge n).native.drain.control issue).getD
      ((((world (tailSample merge n)).dispatch.issues issue).map _).getD _) = _
    rw [absent, missing]
    simp [h]

private theorem tailNotDraining (merge : OpaqueMerge.State) (n issue : Nat) {old target : OpaqueModeDrain.Mode}
    (draining : IssueDrainPhase (tailSample merge n) issue old target) : False := by
  have active := congrArg NativeDrain.Control.phase (tailControl merge n issue)
  split at active <;> cases active.symm.trans draining

private theorem tailNotDown (merge : OpaqueMerge.State) (n issue : Nat)
    (down : ((tailSample merge n).native.drain.ledger (timed (tailSample merge n)) issue).process = .crashed) : False := by
  have running := congrArg NativeDrain.Control.process (tailControl merge n issue)
  split at running <;> cases running.symm.trans down

private def TimedNeed (e : TimedFleet.Event) : Prop :=
  DaemonHandler e ∨ DispatchHandler e ∨ (∃ key id, e = .start key id) ∨
  (∃ id, e = .base (.engine (.engine (.commitAsk id)))) ∨
  (∃ id duty, e = .base (.work (.enqueue id duty)))

private theorem labelRoutes {label : RuleRunner.Event} {e : TimedFleet.Event}
    (actual : timedEvent label = some e) (service : TimedNeed e) :
    label = .fleet e ∨ label = .gap (.fleet e) := by
  cases label <;> try contradiction
  case fleet e' => exact Or.inl (congrArg RuleRunner.Event.fleet (Option.some.inj actual))
  case gap actualEvent =>
    cases actualEvent <;> try contradiction
    exact Or.inr (congrArg (fun x => RuleRunner.Event.gap (.fleet x)) (Option.some.inj actual))
  case eligibility =>
    simp [timedEvent, RuleRunner.Event.capturedFleet, RuleRunner.EligibilityVerdict.event] at actual
    subst e
    simp [TimedNeed, DaemonHandler, DispatchHandler] at service
  case dutyInput selected _ =>
    cases selected <;> try contradiction
    have same := Option.some.inj actual
    subst e
    simp [TimedNeed, DaemonHandler, DispatchHandler] at service
  case duties actualEvent =>
    cases actualEvent <;> try contradiction
    all_goals try (cases ‹NativeDuties.Duty› <;> try contradiction)
    all_goals
      have same := Option.some.inj actual
      subst e
      simp [TimedNeed, DaemonHandler, DispatchHandler] at service
  all_goals
    have same := Option.some.inj actual
    subst e
    simp [TimedNeed, DaemonHandler, DispatchHandler] at service

private theorem absent {α : Type} {entry : Option α} (empty : entry = none) {x : α}
    (someEntry : entry = some x) : False := by rw [empty] at someEntry; cases someEntry

private theorem noAdmission (merge : OpaqueMerge.State) (n : Nat) {p action t}
    (need : TimedNeed (.base (.admission action)))
    (step : Admission.Step (fleet (tailSample merge n)).admission p action t) : False := by
  cases step <;> simp [TimedNeed, DaemonHandler, DispatchHandler] at need
  case reserve =>
    have full : (fleet (tailSample merge n)).occupied.length = (fleet (tailSample merge n)).engine.capacity := rfl
    have room : (fleet (tailSample merge n)).occupied.length < (fleet (tailSample merge n)).engine.capacity := by assumption
    exact (Nat.lt_irrefl _) (full ▸ room)
  case answer =>
    expose_names
    by_cases exactId : id = 3
    · subst id
      cases unanswered
    · change put (fun _ => none) 3 (some heldSlot) id = some _ at sent
      simp [put, exactId] at sent
  case release =>
    expose_names
    change r ∈ [heldSlot] at held
    obtain rfl := List.mem_singleton.mp held
    rcases reason with ⟨_, refused⟩ | ⟨row, atIssue, bad⟩
    · cases refused
    · obtain ⟨_, rfl⟩ := onlyRootIssue merge n 0 atIssue
      rcases bad with different | status
      · exact different rfl
      · have active : finalRow.row.status = .in_progress := rfl
        rw [active] at status
        simp at status

private theorem tailParentsEmpty (merge : OpaqueMerge.State) (n issue : Nat) :
    (world (tailSample merge n)).dispatch.parents issue = none := by
  change put (fun _ => none) 0 none issue = none
  by_cases same : issue = 0 <;> simp [put, same]

private theorem noEngine (merge : OpaqueMerge.State) (n : Nat) {part action t}
    (need : TimedNeed (.base (.engine action)))
    (guard : (timed (tailSample merge n)).baseGuard (.engine action))
    (move : Engine.V7.Step (fleet (tailSample merge n)).engine part action t) : False := by
  cases move <;> simp [TimedNeed, DaemonHandler, DispatchHandler] at need
  case engine =>
    cases ‹Move _ _ _ _› <;> try solve | simp at need
    case wakePersonWait => exact tailNotWakeReady merge n _ guard
    case nudgeArchitect =>
      obtain ⟨_, exactAttempt⟩ := onlyEndedAttempt merge n _ (by assumption : (world (tailSample merge n)).daemon.attempts _ =
        some ⟨_, .architect, .running⟩)
      cases congrArg Attempt.phase exactAttempt
    case commitAsk =>
      expose_names
      have matched : (world (tailSample merge n)).agents.personAskIntents id =
          (world (tailSample merge n)).dispatch.personAsks id := rfl
      exact absent fresh (matched.symm.trans authored)
  case overdueChild => exact absent (tailParentsEmpty merge n _) ‹ParentDutyKey.current _ _›.1
  case reportRepeatedFailure => exact absent (tailParentsEmpty merge n _) ‹ParentDutyKey.current _ _›.1
  case commitDuty => exact absent rfl (by assumption)
  case refuseStaleDuty => exact absent rfl (by assumption)
  case rearmDuty => exact absent rfl (by assumption)
  case commitParentChoice => exact absent rfl (by assumption)
  case cancelParentChoice =>
    have noneOwed : ∀ k, ((fleet (tailSample merge n)).engine.owed k).isSome = false := fun _ => rfl
    cases (noneOwed _).symm.trans ‹((fleet (tailSample merge n)).engine.owed _).isSome = true›
  case commitParentEffect => exact absent rfl (by assumption)
  case stopForChild => exact absent rfl (by assumption)

private theorem noTimed (merge : OpaqueMerge.State) (n : Nat) {part action t}
    (need : TimedNeed action) (move : TimedFleet.Step (timed (tailSample merge n)) part action t) : False := by
  cases move <;> try solve | simp [TimedNeed, DaemonHandler, DispatchHandler] at need
  case base =>
    cases ‹Fleet.Step _ _ _ _› <;> try solve | simp [TimedNeed, DaemonHandler, DispatchHandler] at need
    case admission => exact noAdmission merge n need (by assumption)
    case engine => exact noEngine merge n need (by assumption) (by assumption)
    case work =>
      cases ‹WorkStep _ _ _ _› <;> simp [TimedNeed, DaemonHandler, DispatchHandler] at need
      case enqueue =>
        expose_names
        cases duty with
        | deliver report =>
          obtain ⟨_, _, present, _⟩ := ‹(DispatchDuty.deliver report).effect.ready _›
          exact absent rfl present
        | commit obligation decision =>
          obtain ⟨_, _, _, _, _, _, authored, _⟩ := ‹(DispatchDuty.commit obligation decision).effect.ready _›
          exact absent rfl authored
      all_goals exact absent rfl (by assumption)
    case terminal =>
      cases ‹TerminalStep _ _ _ _› <;> try solve | simp [TimedNeed, DaemonHandler, DispatchHandler] at need
      all_goals exact absent rfl (by assumption)
  case start =>
    cases ‹Fleet.Step _ _ _ _›
    cases ‹V7.Step _ _ _ _›
    expose_names
    obtain ⟨issue, rfl⟩ := onlyRootIssue merge n key.issue found
    have same : key = root := current.trans (by rw [issue]; rfl)
    subst key
    exact noWait ⟨6, ask, rfl, rfl, rfl, rfl⟩
  case worker =>
    cases ‹Fleet.Step _ _ _ _›
    cases ‹V7.Step _ _ _ _›
    exact absent rfl (by assumption)
  case send => exact tailNoPending merge n _ _ (by assumption)
  case timeout => exact tailNoPending merge n _ _ (by assumption)
  case retire => exact tailNoPending merge n _ _ (by assumption)
  case finishRelease =>
    cases ‹Fleet.Step _ _ _ _›
    have ready : (fleet (tailSample merge n)).release = .ready 0 := rfl
    cases ready.symm.trans (by assumption : _ = .active _)

private theorem noTimedOffer (merge : OpaqueMerge.State) (n : Nat) {p event label next}
    (need : TimedNeed event) (picked : timedEvent label = some event)
    (step : RuleRunner.Step Original (tailSample merge n) p label next) : False := by
  rcases labelRoutes picked need with rfl | rfl
  · cases step
    case fleet => exact noTimed merge n need (Audit.originalStep (by assumption))
    case admission =>
      cases ‹AdmissionControls.MoveWith _ _ _ _ _› <;> first
      | exact noTimed merge n need (by assumption)
      | contradiction
      | (cases ‹AdmissionControls.DispatchObservation _ _ _› <;> simp [TimedNeed, DaemonHandler, DispatchHandler] at need)
    case parent =>
      rcases ParentCapacityControls.originalMoves ‹ParentCapacityControls.MoveWith _ _ _ _ _› with raw | ⟨_, observed⟩
      · exact noTimed merge n need raw
      · cases observed <;> simp [TimedNeed, DaemonHandler, DispatchHandler] at need
    case dropChildFailureDuty => cases (‹RuleRunner.ChildFailureDrop _ _ _ _ _›).fault
  · have gap {s t : RuleRunner.State} {part e} (move : RuleRunner.Step Original s part (.gap e) t) :
        ∃ cursor, s.gap = some cursor := by cases move <;> exact ⟨_, by assumption⟩
    obtain ⟨_, found⟩ := gap step
    cases found

private theorem drainGuard {s t : NativeDrain.State} {f g p e}
    (step : NativeDrain.Step s f p e t g) :
    match e with
    | .cancelStart issue _ | .authorizeStartCancellation issue _ => NativeDrain.InDrain s f issue
    | .finishSwitch issue _ target => ∃ old, (s.ledger f issue).phase = .draining old target
    | .abortSwitch issue _ => ∃ old target, (s.ledger f issue).phase = .draining old target
    | .boot issue => (s.ledger f issue).process = .crashed
    | _ => True := by
  cases step <;> first | exact True.intro | assumption | exact ⟨_, by assumption⟩ | exact ⟨_, _, by assumption⟩

private theorem stepGap {s t : RuleRunner.State} {p e} (step : RuleRunner.Step Original s p (.gap e) t) :
    ∃ cursor, s.gap = some cursor := by cases step <;> exact ⟨_, by assumption⟩
private theorem stepRequest {s t : RuleRunner.State} {p e} (step : RuleRunner.Step Original s p (.request e) t) :
    ∃ cursor, s.request = some cursor := by cases step; exact ⟨_, by assumption⟩
private theorem stepMode {s t : RuleRunner.State} {p e} (step : RuleRunner.Step Original s p (.mode e) t) :
    ∃ i, s.modeIssue = some i := by cases step; exact ⟨_, by assumption⟩
private theorem recoverSaved {s t : RuleRunner.State} {p id}
    (step : RuleRunner.Step Original s p (.recoverReady id) t) : ∃ frame, s.native.savedReady id = some frame := by
  cases step; exact ⟨_, by assumption⟩
private theorem retireSaved {s t : RuleRunner.State} {p id}
    (step : RuleRunner.Step Original s p (.retireReady id) t) : ∃ frame, s.native.savedReady id = some frame := by
  cases step; exact ⟨_, by assumption⟩

private theorem workerClockRunning {s t : RuleRunner.State} {p id event}
    (step : RuleRunner.Step Original s p (.workerClock event) t)
    (chosen : (∃ since, event = .due id since) ∨ event = .exhaust id) :
    ∃ key, (world s).daemon.attempts id = some ⟨key, .worker, .running⟩ := by
  rcases chosen with ⟨since, rfl⟩ | rfl <;> cases step <;> cases ‹NativeWorker.Step _ _ _ _ _ _ _ _ _› <;>
    exact ⟨_, by assumption⟩

private theorem workerSourceRunning {s t : RuleRunner.State} {p id since owed}
    (step : RuleRunner.Step Original s p (.workerDueSource (.commit id since owed)) t) :
    ∃ key, (world s).daemon.attempts id = some ⟨key, .worker, .running⟩ := by
  cases step
  cases ‹WorkerDueSource.Step _ _ _ _ _ _ _›
  exact ⟨_, by assumption⟩

private theorem sessionFailure {s t : RuleRunner.State} {p id seq owed}
    (step : RuleRunner.Step Original s p (.duties (.session id seq owed)) t) :
    ∃ key, s.native.duties.failures id = some ⟨key, seq⟩ := by
  cases step
  cases ‹NativeDuties.Step _ _ _ _ _ _ _ _›
  exact ⟨_, by assumption⟩

private theorem finalizedOutcome {s t : RuleRunner.State} {p key result owed}
    (step : RuleRunner.Step Original s p (.duties (.finalized key result owed)) t) :
    s.native.finalization.outcomes key = some result := by
  cases step
  case duties =>
    cases ‹NativeDuties.Step _ _ _ _ _ _ _ _›
    cases ‹NativeFinalization.Step _ _ _ _ _ _›
    assumption
  case creditWrongDelivery => simp [RuleRunner.Rules.creditsWrongDelivery] at *
  case dropFinalization => cases ‹Original.fleet = .dropsFinalizationRecord›

private theorem publishRecorded {s t : RuleRunner.State} {p key result}
    (step : RuleRunner.Step Original s p (.finalization (.publish key result)) t) :
    s.native.finalization.recorded key = some result := by
  cases step
  cases ‹NativeFinalization.StepWith _ _ _ _ _ _ _›
  assumption

private theorem noNativeOffer (merge : OpaqueMerge.State) (n : Nat) {part selects}
    (need : NativeNeed part selects) {e next} (selected : selects e)
    (step : RuleRunner.Step Original (tailSample merge n) part e next) : False := by
  cases need with
  | daemonTimed e tagged => exact noTimedOffer merge n (Or.inl tagged) selected step
  | dispatchTimed e tagged => exact noTimedOffer merge n (Or.inr (Or.inl tagged)) selected step
  | start key =>
    obtain ⟨id, label⟩ := selected
    exact noTimedOffer merge n (Or.inr (Or.inr (Or.inl ⟨key, id, rfl⟩))) label step
  | enqueue duty =>
    obtain ⟨id, label⟩ := selected
    exact noTimedOffer merge n (Or.inr (Or.inr (Or.inr (Or.inr ⟨id, duty, rfl⟩)))) label step
  | commitAsk id => exact noTimedOffer merge n (Or.inr (Or.inr (Or.inr (Or.inl ⟨id, rfl⟩)))) selected step
  | endObsolete id => subst e; obtain ⟨_, found⟩ := stepGap step; cases found
  | retry id => subst e; obtain ⟨_, found⟩ := stepRequest step; cases found
  | receive id => subst e; obtain ⟨_, found⟩ := stepRequest step; cases found
  | publishReply id => subst e; obtain ⟨_, found⟩ := stepRequest step; cases found
  | reconnect => obtain ⟨_, rfl⟩ := selected; obtain ⟨_, found⟩ := stepGap step; cases found
  | expire id =>
    subst e
    obtain ⟨_, _, pending, _, _, _⟩ := step.queueExpiry
    exact tailNoPending merge n id _ pending
  | workerDue id since =>
    subst e
    obtain ⟨_, running⟩ := workerClockRunning step (Or.inl ⟨since, rfl⟩)
    cases (onlyEndedAttempt merge n id running).2
  | workerExhaust id =>
    subst e
    obtain ⟨_, running⟩ := workerClockRunning step (Or.inr rfl)
    cases (onlyEndedAttempt merge n id running).2
  | workerSource id since =>
    obtain ⟨_, rfl⟩ := selected
    obtain ⟨_, running⟩ := workerSourceRunning step
    cases (onlyEndedAttempt merge n id running).2
  | session id seq => obtain ⟨_, rfl⟩ := selected; obtain ⟨_, found⟩ := sessionFailure step; cases found
  | silent id attempt =>
    subst e
    obtain ⟨owed, _, _, _, _, _, _, _, _, read, _, _⟩ := step.replacedDeliveredDuty
    change (none : Option EscalationKey) = some owed.key at read
    cases read
  | cancel issue id =>
    subst e
    obtain ⟨_, _, _, phase⟩ := drainGuard step.drainEffect
    exact tailNotDraining merge n issue phase
  | authorizeCancel issue id =>
    subst e
    obtain ⟨_, _, _, phase⟩ := drainGuard step.drainEffect
    exact tailNotDraining merge n issue phase
  | retire id =>
    subst e
    obtain ⟨_, attempt, _, found, _, _, live, _⟩ := step.retireOlderEffect
    rw [(onlyEndedAttempt merge n id found).2] at live
    exact live rfl
  | recoverReady id => subst e; obtain ⟨_, found⟩ := recoverSaved step; cases found
  | retireReady id => subst e; obtain ⟨_, found⟩ := retireSaved step; cases found
  | carriedWorkerNudge attempt owed =>
    subst e
    have enabled {s t : RuleRunner.State} {p} (move : RuleRunner.Step Original s p (.applyCarriedWorkerNudge attempt owed) t) :
        ∃ stamp, s.carriedWorkerNudgeEnabled attempt owed stamp := by cases move; exact ⟨_, by assumption⟩
    obtain ⟨_, _, found, _⟩ := enabled step
    cases found
  | finalized key result => obtain ⟨_, rfl⟩ := selected; cases finalizedOutcome step
  | publishFinal key result => subst e; cases publishRecorded step
  | drainBoot issue => subst e; exact tailNotDown merge n issue (drainGuard step.drainEffect)
  | attachedBoot => subst e; obtain ⟨_, found⟩ := stepMode step; cases found
  | choice key =>
    obtain ⟨_, rfl⟩ := selected
    have idle {s t : RuleRunner.State} {p owed} (move : RuleRunner.Step Original s p (.openChoice key owed) t) :
        NativeChoice.idleScope s.fleet key := by cases move <;> first | assumption | contradiction
    have scope := idle step
    obtain ⟨row, found, eq, _⟩ := scope.1
    obtain ⟨issue, rfl⟩ := onlyRootIssue merge n key.issue found
    have actual : key = root := eq.trans (by rw [issue]; rfl)
    subst key
    exact scope.2.2.1 6 ask rfl rfl rfl

private theorem noScopedOffer (merge : OpaqueMerge.State) (n : Nat) {selects}
    (need : ScopedNeed selects) {e next} (selected : selects (tailSample merge n) e)
    (step : RuleRunner.Step Original (tailSample merge n) .dispatch e next) : False := by
  cases need with
  | conclusion issue epoch =>
    change (∃ target, e = .drain (.finishSwitch issue epoch target)) ∨ e = .drain (.abortSwitch issue epoch) ∨ _ at selected
    rcases selected with ⟨_, rfl⟩ | rfl | ⟨attached, _⟩
    · obtain ⟨_, phase⟩ := drainGuard step.drainEffect
      exact tailNotDraining merge n issue phase
    · obtain ⟨_, _, phase⟩ := drainGuard step.drainEffect
      exact tailNotDraining merge n issue phase
    · cases attached
  | nativeDisposition issue epoch address source =>
    obtain ⟨⟨_, _, phase⟩, _⟩ := selected
    exact tailNotDraining merge n issue phase
  | attachedDisposition issue epoch source => cases selected.1
  | dutyDisposition issue epoch duty =>
    obtain ⟨_, _, _, _, _, _, _, phase, _⟩ := selected
    exact tailNotDraining merge n issue phase
  | preTicketCancellation issue attempt source =>
    obtain ⟨_, _, ⟨_, _, _, phase⟩, _⟩ := selected
    exact tailNotDraining merge n issue phase
  | rejectDecision obligation decision => exact absent rfl selected.1.2.1

private theorem noSettledSender {s : RuleRunner.State} {before next : RuleRunner.SenderState}
    {p action} (step : RuleRunner.SenderStep s before p action next)
    (idle : ∀ req, before.offered req = none) (noneExpired : ∀ req, before.expired req = none)
    (completed : ∀ req, (∀ id, req ≠ .work id) → RuleRunner.RequestRecorded s req → before.reply req ≠ none) :
    match action with
    | .offer _ | .arrive _ | .receive _ | .retry _ => False
    | _ => True := by
  cases step <;> try exact True.intro
  case offer => expose_names; exact completed req nonWork recorded fresh
  case arrive => expose_names; cases (idle req).symm.trans offered
  case receive => expose_names; cases (idle req).symm.trans offered
  case retry => expose_names; cases (noneExpired req).symm.trans expired

private theorem noSenderOffer (merge : OpaqueMerge.State) (n : Nat) {p action}
    (need : SenderNeed p action) {next}
    (step : RuleRunner.SenderStep (tailSample merge n) received p action next) : False := by
  have idle (req : RuleRunner.RequestRef) : received.offered req = none := by
    by_cases eq : req = grantRef <;> simp [received, offered, arrived, put, eq]
  have noneExpired (req : RuleRunner.RequestRef) : received.expired req = none := by
    by_cases eq : req = grantRef <;> simp [received, offered, arrived, put, eq]
  have completed (req : RuleRunner.RequestRef) (nonWork : ∀ id, req ≠ .work id)
      (recorded : RuleRunner.RequestRecorded (tailSample merge n) req) : received.reply req ≠ none := by
    cases req with
    | work id => exact (nonWork id rfl).elim
    | terminal id => exact (recorded rfl).elim
    | parent id => exact (recorded rfl).elim
    | grant id =>
      by_cases eq : id = 3
      · subst id; intro fresh; cases fresh
      · exfalso
        apply recorded
        change put (fun _ => none) 3 (some heldSlot) id = none
        simp [put, eq]
  cases need <;> exact noSettledSender step idle noneExpired completed

private theorem noDutyOffer (merge : OpaqueMerge.State) (n : Nat) (duty : NativeDuties.Duty) (id : Nat) :
    ¬ DutyDeliveryEnabled (waitTail merge) n duty id := by
  rintro ⟨⟨_, _, _, step, _, _⟩, _⟩
  obtain ⟨_, _, key, _, _, actual, _, _, rfl, _⟩ := step.deliveryExactly
  rw [NativeDuties.deliver_current] at actual
  exact tailNoReader merge n id key actual

private theorem waitTailFair (merge : OpaqueMerge.State) : Temporal (waitTail merge) := by
  apply temporalOfServices
  · intro part selects need n repeats
    obtain ⟨m, _, _, _, picked, actual, _⟩ := repeats n (Nat.le_refl _)
    have original : (waitTail merge).policy m = Original := by simp [Runner.policy]
    rw [original] at actual
    exact (noNativeOffer merge m need picked actual).elim
  · intro selects need n repeats
    obtain ⟨m, _, _, _, picked, actual, _⟩ := repeats n (Nat.le_refl _)
    have original : (waitTail merge).policy m = Original := by simp [Runner.policy]
    rw [original] at actual
    exact (noScopedOffer merge m need picked actual).elim
  · intro part action need n repeats
    obtain ⟨m, _, _, actual, _⟩ := repeats n (Nat.le_refl _)
    exact (noSenderOffer merge m need actual).elim
  · intro duty id n repeats
    obtain ⟨m, _, enabled⟩ := repeats n (Nat.le_refl _)
    exact (noDutyOffer merge m duty id enabled).elim
  · intro n; rfl
  · intro n deadline
    refine ⟨n + deadline, Nat.le_add_right .., ?_⟩
    change deadline ≤ (acceptedUnanswered merge).fleet.now + (n + deadline)
    omega
  · intro n episode active _
    change Fleet.Release.ready 0 = .active episode at active
    cases active

private theorem reverseTemporal (merge : OpaqueMerge.State) : Temporal (reverseRun merge) := by
  apply (reversePrefix merge).temporalJoin (waitTail merge)
    (tailUniform merge) (tailInitialState merge) (tailInitialSender merge) _ (waitTailFair merge)
  intro n early episode active _
  change (fleet (tapeState merge n)).release = .active episode at active
  rcases n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ |
    _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | n <;>
    first | omega | cases active

private theorem runEventBefore (merge : OpaqueMerge.State) (n : Nat) (early : n < 35) :
    (reverseRun merge).event n = tapeEvent n :=
  ((joinedPrefix merge).2 n early).2.1

private theorem workNineFirst (merge : OpaqueMerge.State) :
    FirstExecutable (reverseRun merge) 28 root (.work 9) := by
  constructor
  · rw [runStateBefore merge 28 (by decide)]
    refine ⟨⟨_, rfl, rfl, rfl⟩, ⟨reversedRow, rfl, rfl, Or.inl rfl⟩,
      ⟨heldSlot, List.mem_cons_self .., rfl, Or.inr ⟨⟨0, 2⟩, rfl⟩⟩, ?_, Or.inl ⟨3, rfl, rfl⟩⟩
    rintro ⟨id, _, accepted, _, _, unanswered⟩
    have eq : id = 5 := (Option.some.inj accepted).symm
    subst id
    cases unanswered
  · intro n early
    rw [runStateBefore merge n (by omega)]
    by_cases unchanged : n ≤ 17
    · simp only [tapeState, unchanged, ite_true]
      exact (lateReverseTapeFirstExecutable merge).2 n (by omega)
    · obtain ⟨k, rfl⟩ := Nat.exists_eq_add_of_le (show 18 ≤ n by omega)
      rcases k with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | extra <;> first | omega |
        (intro executable; exact executable.2.2.2.1 ⟨5, ask, rfl, rfl, rfl, rfl⟩)

private theorem rootAndOpenWorkPersist (merge : OpaqueMerge.State) (n : Nat) (after : 28 ≤ n) :
    DutyOpen ((reverseRun merge).state n) root (.work 9) ∧ ¬ IssueReplaced (reverseRun merge) n root := by
  have frame (s : RuleRunner.State) (opened : DutyOpen s root (.work 9))
      {row : Issue} (found : (world s).dispatch.issues 0 = some row)
      (key : row.key 0 = root) (closed : row.closed = none) (stopped : row.stopped = none) :
      DutyOpen s root (.work 9) ∧ ¬ ∃ x, (world s).dispatch.issues 0 = some x ∧
        (x.closed = some root ∨ (∃ stop, x.stopped = some stop ∧ stop.stopped = root) ∨ root ≠ x.key 0) := by
    refine ⟨opened, ?_⟩
    rintro ⟨x, saved, ended⟩
    have eq := Option.some.inj (saved.symm.trans found)
    subst x
    rcases ended with done | ⟨stop, halted, _⟩ | replaced
    · rw [closed] at done; cases done
    · rw [stopped] at halted; cases halted
    · exact replaced key.symm
  unfold IssueReplaced
  change DutyOpen ((reverseRun merge).state n) root (.work 9) ∧
    ¬ ∃ x, (world ((reverseRun merge).state n)).dispatch.issues 0 = some x ∧ _
  by_cases tail : 35 ≤ n
  · rw [(joinedTail merge n tail).1]
    exact frame _ ⟨_, rfl, rfl, rfl⟩ rfl rfl rfl rfl
  · rw [runStateBefore merge n (by omega)]
    obtain ⟨k, rfl⟩ := Nat.exists_eq_add_of_le after
    rcases k with _ | _ | _ | _ | _ | _ | _ | extra <;> first | omega |
      exact frame _ ⟨_, rfl, rfl, rfl⟩ rfl rfl rfl rfl

private theorem finishAt29 (merge : OpaqueMerge.State) :
    CutoverConclusion (reverseRun merge) 29 0 2 .a1 .a2 false :=
  R9.nativeSelectedCutoverRecords _ (reverseBoots merge) 29 0 2 .a1 .a2 false rfl rfl rfl

private theorem forwardFinishAt25 (merge : OpaqueMerge.State) :
    CutoverConclusion (reverseRun merge) 25 0 1 .a2 .a1 false :=
  R9.nativeSelectedCutoverRecords _ (reverseBoots merge) 25 0 1 .a2 .a1 false rfl rfl rfl

private theorem onlyFence (merge : OpaqueMerge.State) {n issue : Nat} {target : OpaqueModeDrain.Mode}
    (label : IssueFenceEvent (reverseRun merge) issue n target) : issue = 0 ∧ (n = 17 ∨ n = 26) := by
  by_cases early : n < 35
  · rcases label with native | ⟨_, attached⟩
    · rw [runEventBefore merge n early] at native
      rcases n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ |
        _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | n <;>
        first | omega | (cases native <;> exact ⟨rfl, by decide⟩)
    · rw [runEventBefore merge n early] at attached
      rcases n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ |
        _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | n <;>
        first | omega | cases attached
  · rcases label with native | ⟨_, attached⟩
    · rw [(joinedTail merge n (by omega)).2.2.1] at native
      cases native
    · rw [(joinedTail merge n (by omega)).2.2.1] at attached
      cases attached

private theorem reverseCoverage (merge : OpaqueMerge.State) : R9ARecovery.AdmittedFenceCoverage (reverseRun merge) := by
  intro fence epoch key old target _ actual _ survives
  obtain ⟨issue, rfl | rfl⟩ := onlyFence merge actual.1
  · exact (survives 25 (by decide) (Or.inl ⟨1, .a1, by rw [issue]; rfl⟩)).elim
  · exact (survives 29 (by decide) (Or.inl ⟨2, .a2, by rw [issue]; rfl⟩)).elim

private theorem noWorkNineEvents (merge : OpaqueMerge.State) (n : Nat) :
    (∀ attempt, (reverseRun merge).event n ≠ .dutyInput (.work 9) attempt) ∧
    (∀ old record, (reverseRun merge).event n ≠ .dutyDrain 0 old (.work 9) record) := by
  by_cases early : n < 35
  · rw [runEventBefore merge n early]
    rcases n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ |
      _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | n <;>
      first | omega | exact ⟨(fun _ eq => by cases eq), (fun _ _ eq => by cases eq)⟩
  · rw [(joinedTail merge n (by omega)).2.2.1]
    constructor
    · intro attempt eq; cases eq
    · intro old record eq; cases eq

private theorem noReaderAfterDeparture (merge : OpaqueMerge.State) (n : Nat) (after : 29 ≤ n) (id : SessionId) :
    ¬ (world ((reverseRun merge).state n)).currentArchitect root id := by
  by_cases tail : 35 ≤ n
  · rw [(joinedTail merge n tail).1]
    exact tailNoReader merge (n-35) id root
  · rw [runStateBefore merge n (by omega)]
    have sameAttempts : (world (tapeState merge n)).daemon.attempts =
        (world (tailSample merge 0)).daemon.attempts := by
      obtain ⟨k, rfl⟩ := Nat.exists_eq_add_of_le after
      rcases k with _ | _ | _ | _ | _ | _ | extra <;> first | omega | rfl
    intro live
    have stored := live.2
    rw [sameAttempts] at stored
    cases congrArg Attempt.phase (onlyEndedAttempt merge 0 id stored).2

private theorem waitSixDebt (merge : OpaqueMerge.State) :
    WaitDeliveryDebt (reverseRun merge) (project (reverseRun merge) (reverseInputs merge)) 32 root (.work 9) := by
  have fixed (n : Nat) (later : 32 ≤ n) :
      DutyClock ((reverseRun merge).state n) (.work 9) = DutyClock ((reverseRun merge).state 32) (.work 9) ∧
      (world ((reverseRun merge).state n)).daemon.personWaits 0 = some 6 ∧
      (world ((reverseRun merge).state n)).dispatch.personAnswers 6 = none := by
    by_cases tail : 35 ≤ n
    · rw [(joinedTail merge n tail).1]
      exact ⟨rfl, rfl, rfl⟩
    · rw [runStateBefore merge n (by omega)]
      have cases : n = 32 ∨ n = 33 ∨ n = 34 := by omega
      rcases cases with rfl | rfl | rfl <;> exact ⟨rfl, rfl, rfl⟩
  refine ⟨fun n later _ => (fixed n later).1, ?_, ?_⟩
  · intro n later id _ registered answered
    obtain ⟨_, _, _, _, store, _⟩ := registered
    change (world ((reverseRun merge).state n)).daemon.personWaits 0 = some id at store
    have eq := Option.some.inj (store.symm.trans (fixed n later).2.1)
    subst id
    cases (fixed n later).2.2.symm.trans answered
  · intro n later id recurring
    obtain ⟨j, after, opportunity⟩ := recurring n (Nat.le_refl _)
    exact (noReaderAfterDeparture merge j (by omega) id opportunity.2.1).elim

private theorem deferredAtReverse (merge : OpaqueMerge.State) :
    DepartedDuty (reverseRun merge) (project (reverseRun merge) (reverseInputs merge)) 28 root (.work 9) 3 := by
  refine ⟨28, Nat.le_refl _, ⟨⟨rfl, rfl⟩, noReaderAfterDeparture merge 29 (by decide) 3⟩,
    ?_, (rootAndOpenWorkPersist merge 29 (by decide)).1, rfl, Or.inr ?_⟩
  · intro h lower upper read
    have eq : h = 28 := by omega
    subst h
    exact (noWorkNineEvents merge 28).1 3
      ((projectedDutyIntake (reverseRun merge) (reverseInputs merge) 28 (.work 9) 3).mp read.2.2).1
  · have regFive (k : Nat) (lo : 29 ≤ k) (hi : k ≤ 30) :
        RegisteredWait ((reverseRun merge).state k) root 5 := by
      have cases : k = 29 ∨ k = 30 := by omega
      rcases cases with rfl | rfl <;> exact ⟨ask, rfl, rfl, rfl, rfl, ⟨_, rfl, rfl, Or.inl rfl⟩⟩
    refine ⟨31, by decide, 6, heldSlot, rfl, rfl,
      ⟨ask, rfl, rfl, rfl, rfl, ⟨_, rfl, rfl, Or.inl rfl⟩⟩, rfl, rfl, ?_, ?_, ?_, waitSixDebt merge⟩
    · intro k lo hi
      have cases : k = 28 ∨ k = 29 ∨ k = 30 ∨ k = 31 ∨ k = 32 := by omega
      rcases cases with rfl | rfl | rfl | rfl | rfl <;> exact List.mem_cons_self ..
    · intro k lo hi
      have openDuty := (rootAndOpenWorkPersist merge k (by omega)).1
      have cases : k = 29 ∨ k = 30 ∨ k = 31 ∨ k = 32 := by omega
      rcases cases with rfl | rfl | rfl | rfl <;> exact ⟨⟨_, rfl, rfl, Or.inl rfl⟩, openDuty, rfl⟩
    · intro k prior lo hi registered
      obtain ⟨_, _, _, _, stored, _⟩ := registered
      by_cases last : k = 31
      · subst k
        cases stored
      · obtain ⟨_, _, _, _, five, _⟩ := regFive k (by omega) (by omega)
        have same := Option.some.inj (stored.symm.trans five)
        subst prior
        have answered : (world ((reverseRun merge).state k)).dispatch.personAnswers 5 = some () := by
          have cases : k = 29 ∨ k = 30 := by omega
          rcases cases with rfl | rfl <;> rfl
        exact ⟨answered, 30, by omega, by decide, regFive 30 (by decide) (by decide), rfl, rfl, rfl⟩

/-- The same fair tape meets the amended departure outcome via the actual
acceptance of wait 6 after the wake of wait 5. -/
theorem reverseFinishWitnessesDeferredDeparture (merge : OpaqueMerge.State) :
    let r := reverseRun merge
    let input := reverseInputs merge
    Boots r ∧ CausalInputs r input ∧ Temporal r ∧
      FirstExecutable r 28 root (.work 9) ∧
      CutoverConclusion r 29 0 2 .a1 .a2 false ∧
      DepartedDuty r (project r input) 28 root (.work 9) 3 :=
  ⟨reverseBoots merge, reverseCausal merge, reverseTemporal merge, workNineFirst merge,
    finishAt29 merge, deferredAtReverse merge⟩

#print axioms reverseFinishWitnessesDeferredDeparture

private def retryFleet (f : TimedFleet.State) (id : Nat) : TimedFleet.State :=
  { NativeTiming.mapDaemon f (fun d =>
      {d with attempts := put d.attempts id (some ⟨root, .architect, .pending⟩)}) with
    starts := put f.starts id (some ⟨root, .architect, f.now + f.startLimit⟩) }

private def retryState (s : RuleRunner.State) (id : Nat) : RuleRunner.State :=
  { s with
    fleet := retryFleet s.fleet id
    native := s.native.captureFleet s.fleet (.start root id) (retryFleet s.fleet id) }

private theorem canRetry (s : RuleRunner.State) (id : Nat) (row : Issue) {limits : Limits}
    (configured : s.native.limits = some limits) (quiet : s.native.pendingInput = none)
    (gap : s.gap = none) (mode : s.modeIssue = none)
    (known : (world s).dispatch.issues 0 = some row) (key : root = row.key 0) (active : row.active)
    (held : 0 ∈ (world s).daemon.slots) (admitted : (fleet s).hasAdmittedSlot root)
    (openRelease : (fleet s).startsOpen)
    (due : ((fleet s).engine.retries root |>.getD {}).nextAt ≤ s.fleet.now)
    (vacant : ¬ LiveOrReplacing (world s) root) (noWait : ¬ (world s).openPersonWait root)
    (fresh : (world s).daemon.attempts id = none) (noClaim : (world s).workerIdUnclaimed id)
    (noTicket : s.fleet.starts id = none) (noResult : s.fleet.results id = none)
    (native : RuleRunner.nativeDeciderOwns s.native.drain s.fleet root)
    (freshStamp : (s.native.drain.rows 0).effects (.start, id) = none)
    (ready : (s.native.drain.ledger s.fleet 0).activeAt row
      ⟨id, .start, NativeDrain.issueMode row, row.modeEpoch⟩) :
    RuleRunner.Step Original s .daemon (.fleet (.start root id)) (retryState s id) := by
  have step : TimedFleet.Step s.fleet .daemon (.start root id) (retryFleet s.fleet id) :=
    .start _ _ _ _ (.engine _ _ _ _ (.retryArchitect _ root id row s.fleet.now known key active held fresh noWait due)
      trivial ⟨openRelease, admitted⟩) due vacant noTicket noResult
  refine RuleRunner.Step.fleet (rules := Original) s (.native step) (by intro i h; rw [mode] at h; cases h)
    gap trivial (Or.inl rfl) ?_ ?_
  · rw [RuleRunner.Rules.permitsNativeFleet, configured]
    exact ⟨by simp [RuleRunner.Rules.allowsNormal, quiet], trivial,
      RuleRunner.Rules.permitsEpochZero Original _ _ rfl, Or.inl native, noClaim⟩
    all_goals intro _ impossible; cases impossible
  · rw [RuleRunner.Rules.permitsDrainFleet, configured]
    refine ⟨fun _ x found => ⟨x, found, rfl, rfl⟩, ?_, ?_⟩
    · rintro issue ⟨kind, addr⟩ effect captured
      cases kind <;> try cases captured
      change (if decide (id = addr ∧ root.issue = issue ∧ s.fleet.starts addr = none) &&
        ((retryFleet s.fleet id).starts addr).any (fun ticket => decide (ticket.key = root)) then
        ((world s).dispatch.issues issue).map (fun x => ⟨addr, .start, NativeDrain.issueMode x, x.modeEpoch⟩)
        else none) = some effect at captured
      by_cases sameId : addr = id
      · subst addr
        by_cases sameIssue : issue = 0
        · subst issue
          have stamp : ⟨id, OpaqueModeDrain.Kind.start, NativeDrain.issueMode row, row.modeEpoch⟩ = effect := by
            apply Option.some.inj
            simpa [root, retryFleet, put, noTicket, known] using captured
          subst effect
          exact ⟨rfl, freshStamp, row, known, ready⟩
        · simp [root, Ne.symm sameIssue] at captured
      · simp [Ne.symm sameId] at captured
    · rintro _ ⟨kind, _⟩ impossible
      cases kind <;> cases impossible

private def expiryState (s : RuleRunner.State) (id : Nat) (ticket : StartClock) : RuleRunner.State :=
  let fleet := NativeTiming.expireQueue s.fleet id ticket
  { s with
    fleet
    native := {s.native with duties := s.native.duties.captureFailedWorker s.fleet fleet .queueExpiry id} }

private theorem canExpire (s : RuleRunner.State) (id : Nat) (ticket : StartClock) {limits : Limits}
    (_configured : s.native.limits = some limits) (quiet : s.native.pendingInput = none)
    (opened : (fleet s).startsOpen) (pending : s.fleet.pending id ticket)
    (unsent : s.fleet.sent id = none)
    (outside : s.native.releasePending id = none ∧ ¬ s.native.releaseDebt.issued id)
    (current : s.fleet.current ticket.key) (due : ticket.dueAt ≤ s.fleet.now) :
    RuleRunner.Step Original s .daemon (.queueExpired id) (expiryState s id ticket) :=
  .expireQueue s id ticket (by simp [RuleRunner.Rules.allowsNormal, quiet])
    opened pending unsent outside current due


private def retryTicket (s : RuleRunner.State) : StartClock :=
  ⟨root, .architect, s.fleet.now + s.fleet.startLimit⟩

private def retryDueState (s : RuleRunner.State) := clockSample s 1

private def expiryDueState (s : RuleRunner.State) (id : Nat) :=
  clockSample (retryState (retryDueState s) id) s.fleet.startLimit

private def nextRetry (s : RuleRunner.State) (id : Nat) :=
  expiryState (expiryDueState s id) id (retryTicket (retryDueState s))

private def retryCycle (merge : OpaqueMerge.State) : Nat → RuleRunner.State
  | 0 => clearedAnswered merge
  | n+1 => nextRetry (retryCycle merge n) (n+4)


private theorem expiryAtChosenCut (s : RuleRunner.State) (id : Nat) :
    (retryTicket (retryDueState s)).dueAt ≤ (expiryDueState s id).fleet.now :=
  Nat.le_refl _

private theorem retryCycleKeepsDispatch (merge : OpaqueMerge.State) (n : Nat) :
    (world (retryCycle merge n)).dispatch = (world (clearedAnswered merge)).dispatch := by
  induction n with
  | zero => rfl
  | succ n prior =>
    change (world (retryCycle merge n)).dispatch = _
    exact prior

private theorem retryCycleKeepsWaits (merge : OpaqueMerge.State) (n : Nat) :
    (world (retryCycle merge n)).daemon.personWaits = (world (clearedAnswered merge)).daemon.personWaits := by
  induction n with
  | zero => rfl
  | succ n prior =>
    change (world (retryCycle merge n)).daemon.personWaits = _
    exact prior

private theorem retryCycleOnlyEnded (merge : OpaqueMerge.State) (n id : Nat) (attempt : Attempt)
    (stored : (world (retryCycle merge n)).daemon.attempts id = some attempt) :
    attempt = {readerAttempt with phase := .ended} := by
  induction n with
  | zero => exact (onlyEndedAttempt merge 0 id stored).2
  | succ n prior =>
    change put (put (world (retryCycle merge n)).daemon.attempts (n+4)
      (some ⟨root, .architect, .pending⟩)) (n+4) (some {readerAttempt with phase := .ended}) id =
      some attempt at stored
    by_cases same : id = n+4
    · simp [put, same] at stored
      exact stored.symm
    · apply prior
      simpa [put, same] using stored

private theorem retryCycleFresh (merge : OpaqueMerge.State) (n id : Nat) (unused : n+4 ≤ id) :
    (world (retryCycle merge n)).daemon.attempts id = none ∧
    (retryCycle merge n).fleet.starts id = none ∧ (retryCycle merge n).fleet.results id = none := by
  induction n with
  | zero =>
    have different : id ≠ 3 := by omega
    constructor
    · change put (put (put (fun _ => none) 3 (some (⟨root, .architect, .pending⟩ : Attempt)))
        3 (some readerAttempt)) 3 (some {readerAttempt with phase := .ended}) id = none
      simp [put, different]
    · constructor
      · change put (fun _ => none) 3 (some (⟨root, .architect, 1⟩ : StartClock)) id = none
        simp [put, different]
      · change put (fun _ => none) 3 (some (.running 0 : StartResult)) id = none
        simp [put, different]
  | succ n prior =>
    obtain ⟨noAttempt, noStart, noResult⟩ := prior (by omega)
    have different : id ≠ n+4 := by omega
    change put (put _ (n+4) _) (n+4) _ id = none ∧ put _ (n+4) _ id = none ∧ put _ (n+4) _ id = none
    simp only [put, different, ite_false]
    exact ⟨noAttempt, noStart, noResult⟩
private abbrev retrySetup (s : RuleRunner.State) (merge : OpaqueMerge.State) : Prop :=
  let seed := clearedAnswered merge
  s.native.limits = some {} ∧ s.native.pendingInput = none ∧ s.gap = none ∧ s.modeIssue = none ∧
  s.native.pendingRelease = none ∧ (fleet s).release = .ready 0 ∧
  s.fleet.startLimit = 1 ∧ s.fleet.backoffCap = 1 ∧ s.fleet.sent = seed.fleet.sent ∧
  s.native.releasePending = seed.native.releasePending ∧ s.native.releaseDebt = seed.native.releaseDebt ∧
  (world s).daemon.slots = (world seed).daemon.slots ∧ (fleet s).occupied = (fleet seed).occupied ∧
  (fleet s).grantReplies = (fleet seed).grantReplies ∧
  s.native.drain.control = seed.native.drain.control

private theorem retryCaptureRelease (native : RuleRunner.NativeState) (f : TimedFleet.State)
    (id : Nat) {limits : Limits} (configured : native.limits = some limits)
    (empty : ∀ ep key, ¬ native.releaseDebt.architect ep key) :
    (native.captureFleet f (.start root id) (retryFleet f id)).releasePending = native.releasePending ∧
    (native.captureFleet f (.start root id) (retryFleet f id)).releaseDebt = native.releaseDebt := by
  have same : (fun j => native.releaseDebt.issued j ∨
      j = id ∧ ∃ ep, f.fleet.release = .ready ep ∧ native.releaseDebt.architect ep root) =
      native.releaseDebt.issued := by
    funext j
    apply propext
    constructor
    · rintro (prior | ⟨_, ep, _, owed⟩)
      · exact prior
      · exact (empty ep root owed).elim
    · exact Or.inl
  cases native
  cases configured
  constructor
  · rfl
  · expose_names
    change {releaseDebt with issued := fun j => releaseDebt.issued j ∨
      j = id ∧ ∃ ep, f.fleet.release = Fleet.Release.ready ep ∧ releaseDebt.architect ep root} = releaseDebt
    rw [same] <;> rfl

private theorem retryReleaseFields (s : RuleRunner.State) (id : Nat) {limits : Limits}
    (configured : s.native.limits = some limits)
    (empty : ∀ ep key, ¬ s.native.releaseDebt.architect ep key) :
    (retryState s id).native.releasePending = s.native.releasePending ∧
    (retryState s id).native.releaseDebt = s.native.releaseDebt :=
  retryCaptureRelease s.native s.fleet id configured empty
private theorem retryCycleSetup (merge : OpaqueMerge.State) (n : Nat) :
    retrySetup (retryCycle merge n) merge := by
  induction n with
  | zero => exact ⟨rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl⟩
  | succ n prior =>
    obtain ⟨limits, input, gap, mode, release, openGate, start, backoff, sends, pending, debt,
      slots, held, grant, control⟩ := prior
    refine ⟨limits, input, gap, mode, ?_, openGate, start, backoff, sends, ?_, ?_, slots, held, grant, ?_⟩
    · change (retryState (retryDueState (retryCycle merge n)) (n+4)).native.pendingRelease = none
      change ((retryCycle merge n).native.pendingRelease.bind _ : Option _) = none
      rw [release]
      rfl
    · have stable := retryReleaseFields (retryDueState (retryCycle merge n)) (n+4) limits (by
        intro ep key
        change ¬ (retryCycle merge n).native.releaseDebt.architect ep key
        rw [debt]
        exact id)
      exact stable.1.trans pending
    · have stable := retryReleaseFields (retryDueState (retryCycle merge n)) (n+4) limits (by
        intro ep key
        change ¬ (retryCycle merge n).native.releaseDebt.architect ep key
        rw [debt]
        exact id)
      exact stable.2.trans debt
    · let s := retryCycle merge n
      let ready := retryDueState s
      let fleet := retryFleet ready.fleet (n+4)
      change ((if s.native.limits.isSome then s.native.drain.afterFleet ready.fleet (.start root (n+4)) fleet
        else s.native.drain) : NativeDrain.State).control = _
      change s.native.limits = some {} at limits
      rw [limits]
      exact control

set_option maxHeartbeats 1400000 in
private theorem retryCycleFreshEffect (merge : OpaqueMerge.State) (n id : Nat) (unused : n+4 ≤ id) :
    ((retryCycle merge n).native.drain.rows 0).effects (.start, id) = none := by
  induction n with
  | zero =>
    have different : 3 ≠ id := by omega
    have clear := updateWorldPreservesDrain (installedNative merge) (.wakePersonWait 0)
      {(world (installedNative merge)) with daemon := {(world (installedNative merge)).daemon with
        personWaits := put (world (installedNative merge)).daemon.personWaits 0 none}}
      (fun _ ⟨kind, _⟩ => by cases kind <;> exact ⟨rfl, rfl⟩)
    change ((clearedAnswered merge).native.drain.rows 0).effects (.start, id) = none
    rw [show (clearedAnswered merge).native.drain = (installedNative merge).native.drain from clear]
    rw [show (installedNative merge).native.drain =
        (departedInDrain merge).native.drain.setControl 0 {phase := .active .a2, epoch := 2} from
      installNoGrantFrame _ _ _ _ (noPendingGrantAtSlot (departedInDrain merge).fleet rfl rfl)]
    rw [departedDrainFrame]
    have frame : ((checkedLate merge).native.drain.rows 0).effects (.start, id) =
        ((RuleRunner.grantLaunchState merge 5).native.drain.rows 0).effects (.start, id) := rfl
    change ((checkedLate merge).native.drain.rows 0).effects (.start, id) = none
    rw [frame]
    let before := RuleRunner.grantLaunchState merge 4
    let after := RuleRunner.grantLaunchState merge 5
    have wrote : ((after.native.drain.rows 0).effects (.start, id)) =
        (NativeDrain.captureQueue before.native.drain before.fleet after.fleet (.start root 3) 0 (.start, id)).orElse
          (fun _ => (before.native.drain.rows 0).effects (.start, id)) := rfl
    change (after.native.drain.rows 0).effects (.start, id) = none
    rw [wrote]
    have noWrite (s : NativeDrain.State) (f t : TimedFleet.State) :
        NativeDrain.captureQueue s f t (.start root 3) 0 (.start, id) = none := by
      change (if decide (3 = id ∧ root.issue = 0 ∧ f.starts id = none) &&
        (t.starts id).any (fun ticket => decide (ticket.key = root)) then _ else none) = none
      simp [different]
    rw [noWrite]
    rfl
  | succ n prior =>
    have different : n+4 ≠ id := by omega
    have old := prior (by omega)
    change ((retryState (retryDueState (retryCycle merge n)) (n+4)).native.drain.rows 0).effects (.start, id) = none
    have empty : NativeDrain.captureQueue (retryCycle merge n).native.drain (retryDueState (retryCycle merge n)).fleet
        (retryFleet (retryDueState (retryCycle merge n)).fleet (n+4)) (.start root (n+4)) 0 (.start, id) = none := by
      change (if decide (n+4 = id ∧ root.issue = 0 ∧ _) && _ then _ else _) = none
      simp [different]
    let s := retryCycle merge n
    let ready := retryDueState s
    let fleet := retryFleet ready.fleet (n+4)
    change (((if s.native.limits.isSome then s.native.drain.afterFleet ready.fleet (.start root (n+4)) fleet
      else s.native.drain) : NativeDrain.State).rows 0).effects (.start, id) = none
    have config : s.native.limits = some {} := (retryCycleSetup merge n).1
    rw [config]
    change (NativeDrain.captureQueue s.native.drain ready.fleet fleet (.start root (n+4)) 0
      (.start, id)).orElse (fun _ => (s.native.drain.rows 0).effects (.start, id)) = none
    rw [empty]
    exact old

private theorem retryDueAtChosenCut (merge : OpaqueMerge.State) (n : Nat) :
    ((fleet (retryDueState (retryCycle merge n))).engine.retries root |>.getD {}).nextAt ≤
      (retryDueState (retryCycle merge n)).fleet.now := by
  cases n with
  | zero => exact Nat.zero_le _
  | succ n =>
    obtain ⟨_, _, _, _, _, _, _, cap, _, _, _, _, _, _, _⟩ := retryCycleSetup merge n
    let s := retryCycle merge n
    let before := expiryDueState s (n+4)
    change ((put (fleet s).engine.retries root
        (some ((((fleet s).engine.retries root).getD {}).failed before.fleet.now s.fleet.backoffCap)) root).getD {}).nextAt
      ≤ before.fleet.now + 1
    change s.fleet.backoffCap = 1 at cap
    rw [cap]
    simp [put, Retry.failed, Nat.min_eq_left (Nat.succ_le_succ (Nat.zero_le _))]

private theorem retryCycleServesStart (merge : OpaqueMerge.State) (n : Nat) :
    RuleRunner.Step Original (retryDueState (retryCycle merge n)) .daemon (.fleet (.start root (n+4)))
      (retryState (retryDueState (retryCycle merge n)) (n+4)) := by
  let s := retryDueState (retryCycle merge n)
  obtain ⟨limits, input, gap, mode, _, gate, _, _, _, _, _, slots, held, grant, control⟩ := retryCycleSetup merge n
  have found : (world s).dispatch.issues 0 = some finalRow := by
    change (world (retryCycle merge n)).dispatch.issues 0 = _
    rw [retryCycleKeepsDispatch]
    exact rfl
  have vacant : ¬ LiveOrReplacing (world s) root := by
    rintro ⟨id, attempt, stored, _, _, status⟩
    have phase := congrArg Attempt.phase (retryCycleOnlyEnded merge n id attempt stored)
    rcases status with running | pending
    · cases phase.symm.trans running
    · cases phase.symm.trans pending
  have noWait : ¬ (world s).openPersonWait root := by
    rintro ⟨_, _, registered, _⟩
    change (world (retryCycle merge n)).daemon.personWaits 0 = _ at registered
    rw [retryCycleKeepsWaits] at registered
    cases registered
  have noClaim : (world s).workerIdUnclaimed (n+4) := by
    intro issue request work found
    change (world (retryCycle merge n)).dispatch.work issue request = some work at found
    rw [retryCycleKeepsDispatch] at found
    cases found
  have nativeControl : (s.native.drain.ledger s.fleet 0).toControl =
      {phase := .active .a2, epoch := 2} := by
    change (s.native.drain.control 0).getD _ = _
    have same : s.native.drain.control = (clearedAnswered merge).native.drain.control := control
    rw [same]
    rfl
  obtain ⟨noAttempt, noTicket, noResult⟩ := retryCycleFresh merge n (n+4) (Nat.le_refl _)
  have occupies : heldSlot ∈ (fleet s).occupied := by
    change heldSlot ∈ (fleet (retryCycle merge n)).occupied
    rw [held]
    exact List.mem_cons_self ..
  have committed : (fleet s).grantReplies 3 = some (.committed ⟨0, 2⟩) := by
    change (fleet (retryCycle merge n)).grantReplies 3 = _
    rw [grant]
    rfl
  have slot : 0 ∈ (world s).daemon.slots := by
    change 0 ∈ (world (retryCycle merge n)).daemon.slots
    rw [slots]
    exact List.mem_cons_self ..
  exact canRetry s (n+4) finalRow limits input gap mode found rfl (Or.inl rfl) slot
    ⟨heldSlot, occupies, rfl, Or.inr ⟨⟨0, 2⟩, committed⟩⟩ ⟨0, gate⟩ (retryDueAtChosenCut merge n)
    vacant noWait noAttempt noClaim noTicket noResult
    ⟨finalRow, found, rfl, rfl, congrArg NativeDrain.Control.phase nativeControl,
      congrArg NativeDrain.Control.epoch nativeControl⟩
    (retryCycleFreshEffect merge n (n+4) (Nat.le_refl _))
    ⟨(by intro h; have impossible := (congrArg NativeDrain.Control.process nativeControl).symm.trans h; cases impossible),
      congrArg NativeDrain.Control.phase nativeControl, congrArg NativeDrain.Control.epoch nativeControl, rfl, rfl⟩

private theorem retryCycleServesExpiry (merge : OpaqueMerge.State) (n : Nat) :
    RuleRunner.Step Original (expiryDueState (retryCycle merge n) (n+4)) .daemon (.queueExpired (n+4))
      (retryCycle merge (n+1)) := by
  let s := retryCycle merge n
  let ready := retryDueState s
  let id := n+4
  let before := expiryDueState s id
  obtain ⟨limits, input, _, _, _, gate, _, _, sends, pending, debt, _, _, _, _⟩ := retryCycleSetup merge n
  have issue : (world before).dispatch.issues 0 = some finalRow := by
    change (world s).dispatch.issues 0 = _
    rw [retryCycleKeepsDispatch]
    rfl
  obtain ⟨_, _, result⟩ := retryCycleFresh merge n id (Nat.le_refl _)
  apply canExpire before id (retryTicket ready) (limits := {})
  · exact limits
  · exact input
  · exact ⟨0, gate⟩
  · refine ⟨?_, result, ?_⟩
    · change put ready.fleet.starts id (some (retryTicket ready)) id = _
      simp [put]
    · change put (world s).daemon.attempts id (some ⟨root, .architect, .pending⟩) id = _
      simp [put, retryTicket]
  · change s.fleet.sent id = none
    rw [sends]
    change put (fun _ => none) 3 (some ()) id = none
    simp [put, show id ≠ 3 by dsimp [id]; omega]
  · have frame := retryReleaseFields ready id limits (by
      intro ep key
      change ¬ s.native.releaseDebt.architect ep key
      rw [debt]
      exact fun h => h)
    constructor
    · change (retryState ready id).native.releasePending id = none
      rw [frame.1]
      change s.native.releasePending id = none
      rw [pending]
      rfl
    · change ¬ (retryState ready id).native.releaseDebt.issued id
      rw [frame.2]
      change ¬ s.native.releaseDebt.issued id
      rw [debt]
      intro issued
      rcases issued with never | ⟨_, _, _, never⟩ <;> exact never
  · exact ⟨finalRow, issue, rfl, Or.inl rfl⟩
  · exact expiryAtChosenCut s id


private theorem retryCycleNoWorker (merge : OpaqueMerge.State) (n id : Nat) (key : EscalationKey) :
    (world (retryCycle merge n)).daemon.attempts id ≠ some ⟨key, .worker, .running⟩ := by
  intro found
  cases congrArg Attempt.role (retryCycleOnlyEnded merge n id _ found)

private theorem pendingRetryNoWorker (merge : OpaqueMerge.State) (n id : Nat) (key : EscalationKey) :
    (world (retryState (retryDueState (retryCycle merge n)) (n+4))).daemon.attempts id ≠
      some ⟨key, .worker, .running⟩ := by
  intro found
  change put (world (retryCycle merge n)).daemon.attempts (n+4) (some ⟨root, .architect, .pending⟩) id = _ at found
  by_cases same : id = n+4
  · subst id
    simp [put] at found
  · exact retryCycleNoWorker merge n id key (by simpa [put, same] using found)

private theorem clockSampleZero (s : RuleRunner.State) : clockSample s 0 = s := by
  cases s
  rfl

private theorem retryCycleTick (merge : OpaqueMerge.State) (n : Nat) :
    RuleRunner.Step Original (retryCycle merge n) .daemon (.fleet .tick)
      (retryDueState (retryCycle merge n)) := by
  obtain ⟨limits, quiet, gap, mode, release, _⟩ := retryCycleSetup merge n
  have step := clockStep (retryCycle merge n) 0 limits quiet release gap mode (retryCycleNoWorker merge n)
  rw [clockSampleZero] at step
  exact step

private theorem pendingRetryTick (merge : OpaqueMerge.State) (n : Nat) :
    RuleRunner.Step Original (retryState (retryDueState (retryCycle merge n)) (n+4))
      .daemon (.fleet .tick) (expiryDueState (retryCycle merge n) (n+4)) := by
  let s := retryCycle merge n
  let pending := retryState (retryDueState s) (n+4)
  obtain ⟨limits, quiet, gap, mode, release, _, startLimit, _⟩ := retryCycleSetup merge n
  have noRelease : pending.native.pendingRelease = none := by
    change s.native.pendingRelease.bind _ = none
    rw [release]
    rfl
  have timing : expiryDueState s (n+4) = clockSample pending 1 := by
    unfold expiryDueState
    rw [show s.fleet.startLimit = 1 from startLimit]
  rw [timing]
  simpa only [clockSampleZero] using
    clockStep pending 0 limits quiet noRelease gap mode (pendingRetryNoWorker merge n)

private def retrySample (merge : OpaqueMerge.State) (k : Nat) : RuleRunner.State :=
  let stage := retryCycle merge (k/4)
  match k%4 with
  | 0 => stage
  | 1 => retryDueState stage
  | 2 => retryState (retryDueState stage) (k/4+4)
  | _ => expiryDueState stage (k/4+4)

private def retryLabel (k : Nat) : RuleRunner.Event :=
  match k%4 with
  | 0 | 2 => .fleet .tick
  | 1 => .fleet (.start root (k/4+4))
  | _ => .queueExpired (k/4+4)

private theorem retryTailStep (merge : OpaqueMerge.State) (k : Nat) :
    RuleRunner.Step Original (retrySample merge k) .daemon (retryLabel k) (retrySample merge (k+1)) := by
  have stages : k%4 = 0 ∨ k%4 = 1 ∨ k%4 = 2 ∨ k%4 = 3 := by omega
  rcases stages with s | s | s | s
  · have next : (k+1)%4 = 1 := by omega
    have same : (k+1)/4 = k/4 := by omega
    simpa [retrySample, retryLabel, s, next, same] using retryCycleTick merge (k/4)
  · have next : (k+1)%4 = 2 := by omega
    have same : (k+1)/4 = k/4 := by omega
    simpa [retrySample, retryLabel, s, next, same] using retryCycleServesStart merge (k/4)
  · have next : (k+1)%4 = 3 := by omega
    have same : (k+1)/4 = k/4 := by omega
    simpa [retrySample, retryLabel, s, next, same] using pendingRetryTick merge (k/4)
  · have next : (k+1)%4 = 0 := by omega
    have same : (k+1)/4 = k/4+1 := by omega
    simpa [retrySample, retryLabel, s, next, same] using retryCycleServesExpiry merge (k/4)

private theorem retrySampleNoReader (merge : OpaqueMerge.State) (k id : Nat) (key : EscalationKey) :
    ¬ (world (retrySample merge k)).currentArchitect key id := by
  have base (found : (world (retryCycle merge (k/4))).daemon.attempts id = some ⟨key, .architect, .running⟩) : False := by
    cases congrArg Attempt.phase (retryCycleOnlyEnded merge (k/4) id _ found)
  have pending (found : put (world (retryCycle merge (k/4))).daemon.attempts (k/4+4)
      (some ⟨root, .architect, .pending⟩) id = some ⟨key, .architect, .running⟩) : False := by
    by_cases same : id = k/4+4
    · subst id
      simp [put] at found
    · exact base (by simpa [put, same] using found)
  intro reader
  have actual := reader.2
  have stages : k%4 = 0 ∨ k%4 = 1 ∨ k%4 = 2 ∨ k%4 = 3 := by omega
  rcases stages with s | s | s | s <;> simp only [retrySample, s] at actual
  · exact base actual
  · exact base actual
  · exact pending actual
  · exact pending actual

private def retryTail (merge : OpaqueMerge.State) : Runner Original where
  state := retrySample merge
  owner _ := .daemon
  event := retryLabel
  sender _ := received
  senderEvent _ := none
  valid n := by
    have urgent : RuleRunner.NativeUrgency.permits Original (retrySample merge n) (retryLabel n) := by
      have quiet : (retrySample merge n).native.pendingInput = none := by
        have stages : n%4 = 0 ∨ n%4 = 1 ∨ n%4 = 2 ∨ n%4 = 3 := by omega
        rcases stages with s | s | s | s <;> simp only [retrySample, s] <;>
          exact (retryCycleSetup merge (n/4)).2.1
      exact Or.inr (Or.inl (by simp only [RuleRunner.Rules.allowsNormal, quiet]))
    simpa only [Nat.not_lt_zero, ite_false] using
      (show ComposedStep Original (retrySample merge n) received .daemon (retryLabel n) none
        (retrySample merge (n+1)) received from ⟨retryTailStep merge n, rfl, urgent⟩)

private def noWaitTapeState (merge : OpaqueMerge.State) (n : Nat) : RuleRunner.State :=
  if n ≤ 31 then tapeState merge n else clearedAnswered merge

private def noWaitTapeOwner (n : Nat) : Part :=
  if n = 31 then .dispatch else tapeOwner (if 32 ≤ n then n+1 else n)

private def noWaitTapeEvent (n : Nat) : RuleRunner.Event :=
  if 31 ≤ n then tapeEvent (n+1) else tapeEvent n

private def noWaitTapeSender (n : Nat) : RuleRunner.SenderState :=
  tapeSender (if 32 ≤ n then n+1 else n)

private def noWaitTapeSenderEvent (n : Nat) : Option RuleRunner.SenderAction :=
  tapeSenderEvent (if 31 ≤ n then n+1 else n)

private theorem noWaitPrefixEdge (merge : OpaqueMerge.State) (n : Nat) (inside : n < 34) :
    ComposedStep Original (noWaitTapeState merge n) (noWaitTapeSender n) (noWaitTapeOwner n)
      (noWaitTapeEvent n) (noWaitTapeSenderEvent n) (noWaitTapeState merge (n+1))
      (noWaitTapeSender (n+1)) := by
  by_cases early : n < 31
  · simp only [noWaitTapeState, noWaitTapeSender, noWaitTapeOwner, noWaitTapeEvent, noWaitTapeSenderEvent,
      show n ≤ 31 by omega, show n+1 ≤ 31 by omega, show n ≠ 31 by omega,
      show ¬ 32 ≤ n by omega, show ¬ 32 ≤ n+1 by omega, show ¬ 31 ≤ n by omega,
      ite_true, ite_false]
    exact tapeEdge merge n (by omega)
  have exactCut : n = 31 ∨ n = 32 ∨ n = 33 := by omega
  rcases exactCut with rfl | rfl | rfl
  · refine ⟨rfl, ⟨rfl, .offer {} grantRef grantIsNotWork ?_ ?_ rfl rfl⟩, Or.inr (Or.inl trivial)⟩
    · intro h; cases h
    · intro h; cases h
  · exact ⟨rfl, ⟨rfl, .arrive offered grantRef grantIsNotWork rfl rfl rfl⟩, Or.inr (Or.inl trivial)⟩
  · refine ⟨rfl, ⟨rfl, .receive arrived grantRef (.grant (.committed ⟨0, 2⟩))
      grantIsNotWork ?_ rfl rfl rfl rfl⟩, Or.inr (Or.inl trivial)⟩
    intro h
    cases h

private def noWaitPrefix (merge : OpaqueMerge.State) : Prefix Original 34 where
  state := noWaitTapeState merge
  sender := noWaitTapeSender
  owner := noWaitTapeOwner
  event := noWaitTapeEvent
  senderEvent := noWaitTapeSenderEvent
  valid := noWaitPrefixEdge merge

private def noWaitRun (merge : OpaqueMerge.State) : Runner Original :=
  (noWaitPrefix merge).join (retryTail merge) rfl rfl rfl

private theorem retrySamplePendingId (merge : OpaqueMerge.State) (n id : Nat) (ticket : StartClock)
    (pending : (retrySample merge n).fleet.pending id ticket) : id = n/4+4 := by
  have endedCannotPend
      (found : (world (retryCycle merge (n/4))).daemon.attempts id = some ⟨ticket.key, ticket.role, .pending⟩) :
      False := by
    cases congrArg Attempt.phase (retryCycleOnlyEnded merge (n/4) id _ found)
  have pendingIsFresh
      (found : put (world (retryCycle merge (n/4))).daemon.attempts (n/4+4)
        (some ⟨root, .architect, .pending⟩) id = some ⟨ticket.key, ticket.role, .pending⟩) :
      id = n/4+4 := by
    by_cases exactId : id = n/4+4
    · exact exactId
    · exact (endedCannotPend (by simpa [put, exactId] using found)).elim
  have found := pending.2.2
  have stages : n%4 = 0 ∨ n%4 = 1 ∨ n%4 = 2 ∨ n%4 = 3 := by omega
  rcases stages with stage | stage | stage | stage <;> simp only [retrySample, stage] at found
  · exact (endedCannotPend found).elim
  · exact (endedCannotPend found).elim
  · exact pendingIsFresh found
  · exact pendingIsFresh found

private theorem retrySampleStatic (merge : OpaqueMerge.State) (n : Nat) :
    (world (retrySample merge n)).dispatch = (world (clearedAnswered merge)).dispatch ∧
    (world (retrySample merge n)).daemon.personWaits = (world (clearedAnswered merge)).daemon.personWaits ∧
    retrySetup (retrySample merge n) merge := by
  have stages : n%4 = 0 ∨ n%4 = 1 ∨ n%4 = 2 ∨ n%4 = 3 := by omega
  have dispatch := retryCycleKeepsDispatch merge (n/4)
  have waits := retryCycleKeepsWaits merge (n/4)
  have setup := retryCycleSetup merge (n/4)
  have pending : retrySetup (retryState (retryDueState (retryCycle merge (n/4))) (n/4+4)) merge := by
    obtain ⟨limits, input, gap, mode, release, gate, start, cap, sent, tracked, debt, slots, held, replies, control⟩ := setup
    refine ⟨limits, input, gap, mode, ?_, gate, start, cap, sent, ?_, ?_, slots, held, replies, ?_⟩
    · change ((retryCycle merge (n/4)).native.pendingRelease.bind _) = none
      rw [release]
      rfl
    · have stable := retryReleaseFields (retryDueState (retryCycle merge (n/4))) (n/4+4) limits (by
        intro ep key
        change ¬ (retryCycle merge (n/4)).native.releaseDebt.architect ep key
        rw [debt]
        exact id)
      exact stable.1.trans tracked
    · have stable := retryReleaseFields (retryDueState (retryCycle merge (n/4))) (n/4+4) limits (by
        intro ep key
        change ¬ (retryCycle merge (n/4)).native.releaseDebt.architect ep key
        rw [debt]
        exact id)
      exact stable.2.trans debt
    · let s := retryCycle merge (n/4)
      let ready := retryDueState s
      let fleet := retryFleet ready.fleet (n/4+4)
      change ((if s.native.limits.isSome then s.native.drain.afterFleet ready.fleet (.start root (n/4+4)) fleet
        else s.native.drain) : NativeDrain.State).control = _
      change s.native.limits = some {} at limits
      rw [limits]
      exact control
  rcases stages with stage | stage | stage | stage <;> simp only [retrySample, stage]
  · exact ⟨dispatch, waits, setup⟩
  · exact ⟨dispatch, waits, setup⟩
  · exact ⟨dispatch, waits, pending⟩
  · exact ⟨dispatch, waits, pending⟩

private def retryFleetFrame (f : Fleet.State) : Fleet.State :=
  { f with
    engine := { f.engine with
      retries := fun _ => none
      failures := fun _ => none
      world := {f.engine.world with daemon := {f.engine.world.daemon with attempts := fun _ => none}} } }

private theorem retrySameFleetFrame (merge : OpaqueMerge.State) (n : Nat) :
    retryFleetFrame (fleet (retrySample merge n)) = retryFleetFrame (fleet (clearedAnswered merge)) := by
  have atBoundary (j : Nat) :
      retryFleetFrame (fleet (retryCycle merge j)) = retryFleetFrame (fleet (clearedAnswered merge)) := by
    induction j with
    | zero => rfl
    | succ j prior =>
      change retryFleetFrame (fleet (retryCycle merge j)) = _
      exact prior
  have stages : n%4 = 0 ∨ n%4 = 1 ∨ n%4 = 2 ∨ n%4 = 3 := by omega
  rcases stages with stage | stage | stage | stage <;> simp only [retrySample, stage] <;> exact atBoundary (n/4)

private theorem retryKeepsDuties (merge : OpaqueMerge.State) (n : Nat) :
    (retrySample merge n).native.duties = (clearedAnswered merge).native.duties := by
  have atBoundary (j : Nat) :
      (retryCycle merge j).native.duties = (clearedAnswered merge).native.duties := by
    induction j with
    | zero => rfl
    | succ j prior =>
      have config := (retryCycleSetup merge j).1
      let s := retryCycle merge j
      let due := expiryDueState s (j+4)
      let after := nextRetry s (j+4)
      change ((if s.native.limits.isSome then s.native.duties else s.native.duties).captureFailedWorker
        due.fleet after.fleet .queueExpiry (j+4)) = _
      change s.native.limits = some {} at config
      rw [config]
      have noFailure : NativeDuties.failedWorker (expiryDueState (retryCycle merge j) (j+4)).fleet
          (nextRetry (retryCycle merge j) (j+4)).fleet .queueExpiry (j+4) = none := by
        have source : (expiryDueState (retryCycle merge j) (j+4)).fleet.starts (j+4) =
            some (retryTicket (retryDueState (retryCycle merge j))) := by
          simp [expiryDueState, clockSample, retryState, retryFleet, retryTicket, put]
        unfold NativeDuties.failedWorker
        rw [source]
        simp [retryTicket]
      change ((NativeDuties.failedWorker due.fleet after.fleet .queueExpiry (j+4)).map
        (s.native.duties.recordWorkerFailure (j+4))).getD s.native.duties = _
      rw [noFailure]
      exact prior
  have nLimits := (retryCycleSetup merge (n/4)).1
  have stages : n%4 = 0 ∨ n%4 = 1 ∨ n%4 = 2 ∨ n%4 = 3 := by omega
  rcases stages with stage | stage | stage | stage <;> simp only [retrySample, stage]
  · exact atBoundary (n/4)
  · exact atBoundary (n/4)
  · let s := retryCycle merge (n/4)
    change (if s.native.limits.isSome then s.native.duties else s.native.duties) = _
    change s.native.limits = some {} at nLimits
    rw [nLimits]
    exact atBoundary (n/4)
  · let s := retryCycle merge (n/4)
    change (if s.native.limits.isSome then s.native.duties else s.native.duties) = _
    change s.native.limits = some {} at nLimits
    rw [nLimits]
    exact atBoundary (n/4)

private theorem retrySampleRoot (merge : OpaqueMerge.State) (n issue : Nat) {row : Issue}
    (found : (world (retrySample merge n)).dispatch.issues issue = some row) :
    issue = 0 ∧ row = finalRow := by
  rw [(retrySampleStatic merge n).1] at found
  exact onlyRootIssue merge 0 issue found

private theorem retrySampleControl (merge : OpaqueMerge.State) (n issue : Nat) :
    ((retrySample merge n).native.drain.ledger (timed (retrySample merge n)) issue).toControl =
      (if issue = 0 then {phase := .active .a2, epoch := 2} else {}) := by
  obtain ⟨dispatch, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, control⟩ := retrySampleStatic merge n
  change ((retrySample merge n).native.drain.control issue).getD
    ((((world (retrySample merge n)).dispatch.issues issue).map _).getD _) = _
  rw [control, dispatch]
  exact tailControl merge 0 issue

private theorem retrySampleNoRunning (merge : OpaqueMerge.State) (n id : Nat) (attempt : Attempt)
    (stored : (world (retrySample merge n)).daemon.attempts id = some attempt) :
    attempt.phase ≠ .running := by
  have prior (found : (world (retryCycle merge (n/4))).daemon.attempts id = some attempt) :
      attempt.phase ≠ .running := by
    rw [retryCycleOnlyEnded merge (n/4) id attempt found]
    intro impossible
    cases impossible
  have written (found : put (world (retryCycle merge (n/4))).daemon.attempts (n/4+4)
      (some ⟨root, .architect, .pending⟩) id = some attempt) : attempt.phase ≠ .running := by
    by_cases same : id = n/4+4
    · simp [put, same] at found
      rw [← found]
      intro impossible
      cases impossible
    · exact prior (by simpa [put, same] using found)
  have stages : n%4 = 0 ∨ n%4 = 1 ∨ n%4 = 2 ∨ n%4 = 3 := by omega
  rcases stages with stage | stage | stage | stage <;> simp only [retrySample, stage] at stored
  · exact prior stored
  · exact prior stored
  · exact written stored
  · exact written stored

private def RetryOffer (event : TimedFleet.Event) (cycle : Nat) : Prop :=
  (∃ id, event = .start root id) ∨
    event = .send (cycle+4) ∨ event = .timeout (cycle+4) ∨ event = .retire (cycle+4)

private theorem retryNoAdmission (merge : OpaqueMerge.State) (n : Nat) {p action t}
    (need : TimedNeed (.base (.admission action)))
    (step : Admission.Step (fleet (retrySample merge n)).admission p action t) : False := by
  let seed := clearedAnswered merge
  have keep := retrySameFleetFrame merge n
  have occupied : (fleet (retrySample merge n)).occupied = [heldSlot] :=
    (congrArg Fleet.State.occupied keep).trans (show (fleet seed).occupied = _ from rfl)
  have grants : (fleet (retrySample merge n)).grants = put (fun _ => none) 3 (some heldSlot) :=
    (congrArg Fleet.State.grants keep).trans (show (fleet seed).grants = _ from rfl)
  have reply : (fleet (retrySample merge n)).grantReplies 3 = some (.committed ⟨0, 2⟩) :=
    (congrArg (fun f : Fleet.State => f.grantReplies 3) keep).trans rfl
  have capacity : (fleet (retrySample merge n)).engine.capacity = 1 :=
    (congrArg (fun f : Fleet.State => f.engine.capacity) keep).trans rfl
  cases step <;> simp [TimedNeed, DaemonHandler, DispatchHandler] at need
  case reserve =>
    have room : (fleet (retrySample merge n)).occupied.length < (fleet (retrySample merge n)).engine.capacity :=
      by assumption
    rw [occupied, capacity] at room
    exact (Nat.lt_irrefl 1) room
  case answer =>
    expose_names
    by_cases exactId : id = 3
    · subst id
      change (fleet (retrySample merge n)).grantReplies 3 = none at unanswered
      rw [reply] at unanswered
      cases unanswered
    · change (fleet (retrySample merge n)).grants id = some _ at sent
      rw [grants] at sent
      simp [put, exactId] at sent
  case release =>
    expose_names
    change r ∈ (fleet (retrySample merge n)).occupied at held
    rw [occupied] at held
    obtain rfl := List.mem_singleton.mp held
    rcases reason with ⟨_, refused⟩ | ⟨row, atIssue, bad⟩
    · change (fleet (retrySample merge n)).grantReplies 3 = some _ at refused
      rw [reply] at refused
      cases refused
    · obtain ⟨_, rfl⟩ := retrySampleRoot merge n 0 atIssue
      rcases bad with different | status
      · exact different rfl
      · have active : finalRow.row.status = .in_progress := rfl
        rw [active] at status
        simp at status

private theorem retryNoEngine (merge : OpaqueMerge.State) (n : Nat) {part action t}
    (need : TimedNeed (.base (.engine action)))
    (guard : (timed (retrySample merge n)).baseGuard (.engine action))
    (move : Engine.V7.Step (fleet (retrySample merge n)).engine part action t) : False := by
  let s := retrySample merge n
  let seed := clearedAnswered merge
  have keep := retrySameFleetFrame merge n
  have dispatch := (retrySampleStatic merge n).1
  have agents : (world s).agents = (world seed).agents := by
    have eq := congrArg (fun f : Fleet.State => f.engine.world.agents) keep
    exact eq
  have noParent (key : ParentDutyKey) : ¬ key.current (world s) := by
    intro live
    have parent := live.1
    change (world (retrySample merge n)).dispatch.parents key.child.issue = some key.parent.issue at parent
    rw [dispatch] at parent
    exact absent (tailParentsEmpty merge 0 _) parent
  cases move <;> simp [TimedNeed, DaemonHandler, DispatchHandler] at need
  case engine =>
    cases ‹Move _ _ _ _› <;> try solve | simp at need
    case wakePersonWait =>
      obtain ⟨_, _, _, registered, _, _, found, _, _⟩ := guard
      obtain ⟨rfl, _⟩ := retrySampleRoot merge n _ found
      rw [(retrySampleStatic merge n).2.1] at registered
      cases registered
    case nudgeArchitect =>
      expose_names
      exact retrySampleNoRunning merge n attemptId ⟨owed.key, .architect, .running⟩ live rfl
    case commitAsk =>
      expose_names
      have matched : (world s).agents.personAskIntents id = (world s).dispatch.personAsks id := by
        rw [agents, dispatch]
        rfl
      exact absent fresh (matched.symm.trans authored)
  case overdueChild => exact noParent _ ‹ParentDutyKey.current _ _›
  case reportRepeatedFailure => exact noParent _ ‹ParentDutyKey.current _ _›
  all_goals
    first
    | exact noParent _ (by assumption)
    | expose_names
      have saved : (fleet s).engine.pending key = some duty := by assumption
      exact absent ((congrArg (fun f : Fleet.State => f.engine.pending key) keep).trans rfl) saved
    | have noneOwed : ∀ k, ((fleet s).engine.owed k).isSome = false := fun k =>
        (congrArg (fun f : Fleet.State => (f.engine.owed k).isSome) keep).trans rfl
      cases (noneOwed _).symm.trans ‹((fleet s).engine.owed _).isSome = true›
    | have saved : (fleet s).engine.owed _ = some _ := by assumption
      exact absent ((congrArg (fun f : Fleet.State => f.engine.owed _) keep).trans rfl) saved
    | have saved : (world s).agents.decisions _ = some _ := by assumption
      rw [agents] at saved
      cases saved
    | have saved : (world s).dispatch.obligations _ = some _ := by assumption
      rw [dispatch] at saved
      cases saved

private theorem retryTimedSelects (merge : OpaqueMerge.State) (n : Nat) {part action t}
    (need : TimedNeed action) (move : TimedFleet.Step (timed (retrySample merge n)) part action t) :
    RetryOffer action (n/4) := by
  let s := retrySample merge n
  have keep := retrySameFleetFrame merge n
  have dispatch := (retrySampleStatic merge n).1
  have agents : (world s).agents = (world (clearedAnswered merge)).agents := by
    have eq := congrArg (fun f : Fleet.State => f.engine.world.agents) keep
    exact eq
  cases move <;> try solve | simp [TimedNeed, DaemonHandler, DispatchHandler] at need
  case base =>
    cases ‹Fleet.Step _ _ _ _› <;> try solve | simp [TimedNeed, DaemonHandler, DispatchHandler] at need
    case admission => exact (retryNoAdmission merge n need (by assumption)).elim
    case engine => exact (retryNoEngine merge n need (by assumption) (by assumption)).elim
    case work =>
      cases ‹WorkStep _ _ _ _› <;> simp [TimedNeed, DaemonHandler, DispatchHandler] at need
      case enqueue =>
        expose_names
        cases duty with
        | deliver report =>
          obtain ⟨_, _, present, _⟩ := ‹(DispatchDuty.deliver report).effect.ready _›
          change (world s).agents.reports report = some _ at present
          rw [agents] at present
          cases present
        | commit obligation decision =>
          obtain ⟨_, _, _, _, _, _, authored, _⟩ := ‹(DispatchDuty.commit obligation decision).effect.ready _›
          change (world s).agents.decisions obligation = some decision at authored
          rw [agents] at authored
          cases authored
      all_goals
        expose_names
        have blank := congrArg (fun f : Fleet.State => f.work.requests id) keep
        exact (absent (blank.trans rfl) sent).elim
    case terminal =>
      cases ‹TerminalStep _ _ _ _› <;> try solve | simp [TimedNeed, DaemonHandler, DispatchHandler] at need
      all_goals
        expose_names
        have blank := congrArg (fun f : Fleet.State => f.finalRequests id) keep
        exact (absent (blank.trans rfl) sent).elim
  case start =>
    cases ‹Fleet.Step _ _ _ _›
    cases ‹V7.Step _ _ _ _›
    expose_names
    obtain ⟨issue, rfl⟩ := retrySampleRoot merge n key.issue found
    have same : key = root := current.trans (by rw [issue]; rfl)
    subst key
    exact Or.inl ⟨_, rfl⟩
  case worker =>
    cases ‹Fleet.Step _ _ _ _›
    cases ‹V7.Step _ _ _ _›
    expose_names
    have saved : (world s).dispatch.work key.issue request = some work := committed
    rw [dispatch] at saved
    cases saved
  case send =>
    expose_names
    exact Or.inr (Or.inl (congrArg TimedFleet.Event.send (retrySamplePendingId merge n id ticket pending)))
  case timeout =>
    expose_names
    exact Or.inr (Or.inr (Or.inl (congrArg TimedFleet.Event.timeout (retrySamplePendingId merge n id ticket pending))))
  case retire =>
    expose_names
    exact Or.inr (Or.inr (Or.inr (congrArg TimedFleet.Event.retire (retrySamplePendingId merge n id ticket pending))))
  case finishRelease =>
    cases ‹Fleet.Step _ _ _ _›
    obtain ⟨_, _, _, _, _, ready, _⟩ := (retrySampleStatic merge n).2.2
    cases ready.symm.trans (by assumption : _ = .active _)

private theorem retryTimedLabel (merge : OpaqueMerge.State) (n : Nat) {p event label next}
    (need : TimedNeed event) (picked : timedEvent label = some event)
    (step : RuleRunner.Step Original (retrySample merge n) p label next) : RetryOffer event (n/4) := by
  rcases labelRoutes picked need with rfl | rfl
  · cases step
    case fleet => exact retryTimedSelects merge n need (Audit.originalStep (by assumption))
    case admission =>
      cases ‹AdmissionControls.MoveWith _ _ _ _ _› <;> first
      | exact retryTimedSelects merge n need (by assumption)
      | contradiction
      | (cases ‹AdmissionControls.DispatchObservation _ _ _› <;> simp [TimedNeed, DaemonHandler, DispatchHandler] at need)
    case parent =>
      rcases ParentCapacityControls.originalMoves ‹ParentCapacityControls.MoveWith _ _ _ _ _› with raw | ⟨_, observed⟩
      · exact retryTimedSelects merge n need raw
      · cases observed <;> simp [TimedNeed, DaemonHandler, DispatchHandler] at need
    case dropChildFailureDuty => cases (‹RuleRunner.ChildFailureDrop _ _ _ _ _›).fault
  · obtain ⟨cursor, found⟩ := stepGap step
    obtain ⟨_, _, absent, _⟩ := (retrySampleStatic merge n).2.2
    rw [absent] at found
    cases found

private theorem retryHasNoDrain (merge : OpaqueMerge.State) (n issue : Nat) {old target : OpaqueModeDrain.Mode}
    (phase : IssueDrainPhase (retrySample merge n) issue old target) : False := by
  have active := congrArg NativeDrain.Control.phase (retrySampleControl merge n issue)
  split at active <;> cases active.symm.trans phase

private theorem retrySampleNativeEmpty (merge : OpaqueMerge.State) (n : Nat) :
    (retrySample merge n).request = none ∧ (retrySample merge n).native.savedReady = (fun _ => none) ∧
    (retrySample merge n).native.dutyDrain = (clearedAnswered merge).native.dutyDrain ∧
    (retrySample merge n).native.finalization = (clearedAnswered merge).native.finalization := by
  have base (k : Nat) : (retryCycle merge k).request = none ∧
      (retryCycle merge k).native.savedReady = (fun _ => none) ∧
      (retryCycle merge k).native.dutyDrain = (clearedAnswered merge).native.dutyDrain ∧
      (retryCycle merge k).native.finalization = (clearedAnswered merge).native.finalization := by
    induction k with
    | zero => exact ⟨rfl, rfl, rfl, rfl⟩
    | succ k prior => exact prior
  have stages : n%4 = 0 ∨ n%4 = 1 ∨ n%4 = 2 ∨ n%4 = 3 := by omega
  rcases stages with stage | stage | stage | stage <;>
    simp only [retrySample, stage] <;> exact base (n/4)

private theorem retryKeepsCancellations (merge : OpaqueMerge.State) (n : Nat) :
    (retrySample merge n).native.drain.workerCancellations =
      (clearedAnswered merge).native.drain.workerCancellations := by
  have stable (s : RuleRunner.State) (id : Nat) :
      (retryState s id).native.drain.workerCancellations = s.native.drain.workerCancellations := by
    change ((if s.native.limits.isSome then
      s.native.drain.afterFleet s.fleet (.start root id) (retryFleet s.fleet id) else
      s.native.drain) : NativeDrain.State).workerCancellations = _
    split <;> rfl
  have atBoundary (k : Nat) : (retryCycle merge k).native.drain.workerCancellations =
      (clearedAnswered merge).native.drain.workerCancellations := by
    induction k with
    | zero => rfl
    | succ k prior =>
      exact (stable (retryDueState (retryCycle merge k)) (k+4)).trans prior
  have stages : n%4 = 0 ∨ n%4 = 1 ∨ n%4 = 2 ∨ n%4 = 3 := by omega
  rcases stages with stage | stage | stage | stage <;> simp only [retrySample, stage]
  · exact atBoundary (n/4)
  · exact atBoundary (n/4)
  · exact (stable (retryDueState (retryCycle merge (n/4))) (n/4+4)).trans (atBoundary (n/4))
  · exact (stable (retryDueState (retryCycle merge (n/4))) (n/4+4)).trans (atBoundary (n/4))

private theorem retryNativeService (merge : OpaqueMerge.State) {part selects}
    (need : NativeNeed part selects) : Services (retryTail merge) part selects := by
  intro n recurring
  have atCut (k : Nat) (after : n ≤ k) : ∃ m ≥ k, ∃ e t, selects e ∧
      RuleRunner.Step Original (retrySample merge m) part e t := by
    obtain ⟨m, later, e, t, selected, actual, _⟩ := recurring k after
    have same : (retryTail merge).policy m = Original := by simp [Runner.policy]
    rw [same] at actual
    exact ⟨m, later, e, t, selected, actual⟩
  have late (id : Nat) : ∃ m ≥ 4*(id+n), ∃ e t, selects e ∧
      RuleRunner.Step Original (retrySample merge m) part e t :=
    atCut (4*(id+n)) (by omega)
  have impossible (id m : Nat) (later : 4*(id+n) ≤ m) (eq : id = m/4+4) : False := by omega
  cases need
  case daemonTimed event tagged =>
    have refute (id : Nat) (same : event = .send id ∨ event = .timeout id ∨ event = .retire id) : False := by
      obtain ⟨m, later, e, t, selected, actual⟩ := late id
      rcases retryTimedLabel merge m (Or.inl tagged) selected actual with ⟨j, bad⟩ | sent | timeout | retired
      · rw [bad] at tagged; cases tagged
      · rcases same with eq | eq | eq
        · exact impossible id m later (TimedFleet.Event.send.inj (eq.symm.trans sent))
        · cases eq.symm.trans sent
        · cases eq.symm.trans sent
      · rcases same with eq | eq | eq
        · cases eq.symm.trans timeout
        · exact impossible id m later (TimedFleet.Event.timeout.inj (eq.symm.trans timeout))
        · cases eq.symm.trans timeout
      · rcases same with eq | eq | eq
        · cases eq.symm.trans retired
        · cases eq.symm.trans retired
        · exact impossible id m later (TimedFleet.Event.retire.inj (eq.symm.trans retired))
    obtain ⟨m, _, e, t, selected, actual⟩ := atCut n (Nat.le_refl _)
    rcases retryTimedLabel merge m (Or.inl tagged) selected actual with ⟨id, rfl⟩ | same | same | same
    · cases tagged
    · exact (refute _ (Or.inl same)).elim
    · exact (refute _ (Or.inr (Or.inl same))).elim
    · exact (refute _ (Or.inr (Or.inr same))).elim
  case dispatchTimed event tagged =>
    obtain ⟨m, _, e, t, selected, actual⟩ := atCut n (Nat.le_refl _)
    rcases retryTimedLabel merge m (Or.inr (Or.inl tagged)) selected actual with ⟨id, rfl⟩ | rfl | rfl | rfl <;> cases tagged
  case start key =>
    obtain ⟨m, _, e, t, ⟨id, picked⟩, actual⟩ := atCut n (Nat.le_refl _)
    rcases retryTimedLabel merge m (Or.inr (Or.inr (Or.inl ⟨key, id, rfl⟩))) picked actual with
      ⟨fresh, same⟩ | bad | bad | bad
    · cases same
      exact ⟨4*n+1, by omega, rfl, n+4, by
        change timedEvent (retryLabel (4*n+1)) = _
        simp [retryLabel, show (4*n+1)%4 = 1 by omega, show (4*n+1)/4 = n by omega]
        rfl⟩
    all_goals cases bad
  case enqueue duty =>
    obtain ⟨m, _, e, t, ⟨id, label⟩, actual⟩ := atCut n (Nat.le_refl _)
    rcases retryTimedLabel merge m (Or.inr (Or.inr (Or.inr (Or.inr ⟨id, duty, rfl⟩)))) label actual with
      ⟨_, bad⟩ | bad | bad | bad <;> cases bad
  case commitAsk id =>
    obtain ⟨m, _, e, t, selected, actual⟩ := atCut n (Nat.le_refl _)
    rcases retryTimedLabel merge m (Or.inr (Or.inr (Or.inr (Or.inl ⟨id, rfl⟩)))) selected actual with
      ⟨_, bad⟩ | bad | bad | bad <;> cases bad
  case expire id =>
    obtain ⟨m, later, e, t, rfl, actual⟩ := late id
    obtain ⟨_, _, pending, _, _, _⟩ := actual.queueExpiry
    exact (impossible id m later (retrySamplePendingId merge m id _ pending)).elim
  all_goals
    obtain ⟨m, _, e, t, selected, actual⟩ := atCut n (Nat.le_refl _)
    let s := retrySample merge m
    obtain ⟨_, _, gap, mode, _⟩ := (retrySampleStatic merge m).2.2
    obtain ⟨noRequest, noSaved, drainDuties, finalization⟩ := retrySampleNativeEmpty merge m
  case endObsolete => subst e; obtain ⟨_, found⟩ := stepGap actual; rw [gap] at found; cases found
  case retry => subst e; obtain ⟨_, found⟩ := stepRequest actual; rw [noRequest] at found; cases found
  case receive => subst e; obtain ⟨_, found⟩ := stepRequest actual; rw [noRequest] at found; cases found
  case publishReply => subst e; obtain ⟨_, found⟩ := stepRequest actual; rw [noRequest] at found; cases found
  case reconnect => obtain ⟨_, rfl⟩ := selected; obtain ⟨_, found⟩ := stepGap actual; rw [gap] at found; cases found
  case session =>
    obtain ⟨_, rfl⟩ := selected
    obtain ⟨_, found⟩ := sessionFailure actual
    rw [retryKeepsDuties] at found
    cases found
  case silent =>
    subst e
    obtain ⟨_, _, _, _, _, _, _, _, _, read, _, _⟩ := actual.replacedDeliveredDuty
    rw [retryKeepsDuties] at read
    cases read
  case cancel =>
    subst e
    obtain ⟨_, _, _, phase⟩ := drainGuard actual.drainEffect
    exact (retryHasNoDrain merge m _ phase).elim
  case authorizeCancel =>
    subst e
    obtain ⟨_, _, _, phase⟩ := drainGuard actual.drainEffect
    exact (retryHasNoDrain merge m _ phase).elim
  case recoverReady => subst e; obtain ⟨_, found⟩ := recoverSaved actual; rw [noSaved] at found; cases found
  case retireReady => subst e; obtain ⟨_, found⟩ := retireSaved actual; rw [noSaved] at found; cases found
  case finalized =>
    obtain ⟨_, rfl⟩ := selected
    have outcome := finalizedOutcome actual
    rw [finalization] at outcome
    cases outcome
  case publishFinal =>
    subst e
    have recorded := publishRecorded actual
    rw [finalization] at recorded
    cases recorded
  case drainBoot =>
    have event : ∃ issue, e = .drain (.boot issue) := ⟨_, selected⟩
    obtain ⟨issue, rfl⟩ := event
    have down := drainGuard actual.drainEffect
    have running := congrArg NativeDrain.Control.process (retrySampleControl merge m issue)
    split at running <;> cases running.symm.trans down
  case attachedBoot => subst e; obtain ⟨_, found⟩ := stepMode actual; rw [mode] at found; cases found
  case carriedWorkerNudge =>
    have event : ∃ attempt owed, e = .applyCarriedWorkerNudge attempt owed := ⟨_, _, selected⟩
    obtain ⟨attempt, owed, rfl⟩ := event
    have enabled {s t : RuleRunner.State} {p} (move : RuleRunner.Step Original s p (.applyCarriedWorkerNudge attempt owed) t) :
        ∃ stamp, s.carriedWorkerNudgeEnabled attempt owed stamp := by cases move; exact ⟨_, by assumption⟩
    obtain ⟨_, _, found, _⟩ := enabled actual
    rw [retryKeepsCancellations] at found
    cases found
  case choice =>
    obtain ⟨owed, label⟩ := selected
    have event : ∃ key, e = .openChoice key owed := ⟨_, label⟩
    obtain ⟨key, rfl⟩ := event
    have idle {s t : RuleRunner.State} {p owed} (move : RuleRunner.Step Original s p (.openChoice key owed) t) :
        NativeChoice.idleScope s.fleet key := by cases move <;> first | assumption | contradiction
    have scope := idle actual
    obtain ⟨row, found, eq, _⟩ := scope.1
    obtain ⟨issue, rfl⟩ := retrySampleRoot merge m key.issue found
    have keyIsRoot : key = root := eq.trans (by rw [issue]; rfl)
    subst key
    have openWork : NativeDuties.Open s.fleet root (.work 9) := by
      have dispatch := (retrySampleStatic merge m).1
      exact ⟨_, by rw [dispatch]; rfl, rfl, by rw [dispatch]; rfl⟩
    exact (scope.2.2.2.2 (.work 9) openWork).elim
  case retire =>
    have event : ∃ id, e = .retireOlder id := ⟨_, selected⟩
    obtain ⟨id, rfl⟩ := event
    obtain ⟨_, attempt, row, stored, issue, older, live, _⟩ := actual.retireOlderEffect
    obtain ⟨_, rfl⟩ := retrySampleRoot merge m attempt.key.issue issue
    rcases older with lower | stale
    · exact (Nat.not_lt_zero _ lower).elim
    · exact (retrySampleNoRunning merge m id attempt stored stale.2.1).elim
  case workerDue =>
    have event : ∃ id since, e = .workerClock (.due id since) := ⟨_, _, selected⟩
    obtain ⟨id, since, rfl⟩ := event
    obtain ⟨key, worker⟩ := workerClockRunning actual (Or.inl ⟨since, rfl⟩)
    have stages : m%4 = 0 ∨ m%4 = 1 ∨ m%4 = 2 ∨ m%4 = 3 := by omega
    rcases stages with stage | stage | stage | stage <;> simp only [retrySample, stage] at worker
    · exact (retryCycleNoWorker merge (m/4) id key worker).elim
    · exact (retryCycleNoWorker merge (m/4) id key worker).elim
    · exact (pendingRetryNoWorker merge (m/4) id key worker).elim
    · exact (pendingRetryNoWorker merge (m/4) id key worker).elim
  case workerExhaust =>
    have event : ∃ id, e = .workerClock (.exhaust id) := ⟨_, selected⟩
    obtain ⟨id, rfl⟩ := event
    obtain ⟨key, worker⟩ := workerClockRunning actual (Or.inr rfl)
    have stages : m%4 = 0 ∨ m%4 = 1 ∨ m%4 = 2 ∨ m%4 = 3 := by omega
    rcases stages with stage | stage | stage | stage <;> simp only [retrySample, stage] at worker
    · exact (retryCycleNoWorker merge (m/4) id key worker).elim
    · exact (retryCycleNoWorker merge (m/4) id key worker).elim
    · exact (pendingRetryNoWorker merge (m/4) id key worker).elim
    · exact (pendingRetryNoWorker merge (m/4) id key worker).elim
  case workerSource =>
    obtain ⟨owed, label⟩ := selected
    have event : ∃ id since, e = .workerDueSource (.commit id since owed) := ⟨_, _, label⟩
    obtain ⟨id, since, rfl⟩ := event
    obtain ⟨key, worker⟩ := workerSourceRunning actual
    have stages : m%4 = 0 ∨ m%4 = 1 ∨ m%4 = 2 ∨ m%4 = 3 := by omega
    rcases stages with stage | stage | stage | stage <;> simp only [retrySample, stage] at worker
    · exact (retryCycleNoWorker merge (m/4) id key worker).elim
    · exact (retryCycleNoWorker merge (m/4) id key worker).elim
    · exact (pendingRetryNoWorker merge (m/4) id key worker).elim
    · exact (pendingRetryNoWorker merge (m/4) id key worker).elim

private theorem retryTailFair (merge : OpaqueMerge.State) : Temporal (retryTail merge) := by
  apply temporalOfServices (retryNativeService merge)
  · intro selects need n recur
    obtain ⟨m, _, e, t, chosen, actual, _⟩ := recur n (Nat.le_refl _)
    have policy : (retryTail merge).policy m = Original := by simp [Runner.policy]
    rw [policy] at actual
    cases need with
    | conclusion issue epoch =>
      change (∃ target, e = .drain (.finishSwitch issue epoch target)) ∨ e = .drain (.abortSwitch issue epoch) ∨ _ at chosen
      rcases chosen with ⟨_, rfl⟩ | rfl | ⟨attached, _⟩
      · obtain ⟨_, phase⟩ := drainGuard actual.drainEffect
        exact (retryHasNoDrain merge m issue phase).elim
      · obtain ⟨_, _, phase⟩ := drainGuard actual.drainEffect
        exact (retryHasNoDrain merge m issue phase).elim
      · obtain ⟨_, _, _, absent, _⟩ := (retrySampleStatic merge m).2.2
        change (retrySample merge m).modeIssue = some issue at attached
        rw [absent] at attached
        cases attached
    | nativeDisposition issue epoch address source =>
      obtain ⟨⟨_, _, phase⟩, _⟩ := chosen
      exact (retryHasNoDrain merge m issue phase).elim
    | attachedDisposition issue epoch source =>
      obtain ⟨_, _, _, absent, _⟩ := (retrySampleStatic merge m).2.2
      have attached := chosen.1
      change (retrySample merge m).modeIssue = some issue at attached
      rw [absent] at attached
      cases attached
    | dutyDisposition issue epoch duty =>
      obtain ⟨_, _, _, _, _, _, _, phase, _⟩ := chosen
      exact (retryHasNoDrain merge m issue phase).elim
    | preTicketCancellation issue attempt source =>
      obtain ⟨_, _, ⟨_, _, _, phase⟩, _⟩ := chosen
      exact (retryHasNoDrain merge m issue phase).elim
    | rejectDecision obligation decision =>
      have read := chosen.1.2.1
      have agents := congrArg (fun f : Fleet.State => f.engine.world.agents) (retrySameFleetFrame merge m)
      change (world (retrySample merge m)).agents = (world (clearedAnswered merge)).agents at agents
      change (world (retrySample merge m)).agents.decisions _ = some _ at read
      rw [agents] at read
      cases read
  · intro part action need n recur
    obtain ⟨m, _, _, actual, _⟩ := recur n (Nat.le_refl _)
    have idle (req : RuleRunner.RequestRef) : received.offered req = none := by
      by_cases eq : req = grantRef <;> simp [received, offered, arrived, put, eq]
    have noExpired (req : RuleRunner.RequestRef) : received.expired req = none := by
      by_cases eq : req = grantRef <;> simp [received, offered, arrived, put, eq]
    have completed (req : RuleRunner.RequestRef) (nonWork : ∀ id, req ≠ .work id)
        (recorded : RuleRunner.RequestRecorded (retrySample merge m) req) : received.reply req ≠ none := by
      have keep := retrySameFleetFrame merge m
      cases req with
      | work id => exact (nonWork id rfl).elim
      | terminal id =>
        have same := congrArg (fun f : Fleet.State => f.finalRequests id) keep
        exact (recorded (same.trans rfl)).elim
      | parent id =>
        have same := congrArg (fun f : Fleet.State => f.engine.pending id) keep
        exact (recorded (same.trans rfl)).elim
      | grant id =>
        by_cases eq : id = 3
        · subst id; intro fresh; cases fresh
        · have same := congrArg (fun f : Fleet.State => f.grants id) keep
          exfalso
          apply recorded
          refine same.trans ?_
          change put (fun _ => none) 3 (some heldSlot) id = none
          simp [put, eq]
    cases need <;> exact (noSettledSender actual idle noExpired completed).elim
  · intro duty id n recur
    obtain ⟨m, _, ⟨⟨_, _, _, step, _, _⟩, _⟩⟩ := recur n (Nat.le_refl _)
    obtain ⟨_, _, key, _, _, reader, _, _, rfl, _⟩ := step.deliveryExactly
    rw [NativeDuties.deliver_current] at reader
    exact (retrySampleNoReader merge m id key reader).elim
  · intro n
    have absent (k : Nat) : (retrySample merge k).modeIssue = none :=
      (retrySampleStatic merge k).2.2.2.2.2.1
    exact (absent n).trans (absent 0).symm
  · intro n deadline
    have advances (k : Nat) : k ≤ (retryCycle merge k).fleet.now := by
      induction k with
      | zero => exact Nat.zero_le _
      | succ k prior =>
        change k+1 ≤ (retryCycle merge k).fleet.now + 1 + (retryCycle merge k).fleet.startLimit
        omega
    refine ⟨4*(n+deadline), by omega, ?_⟩
    change deadline ≤ (retrySample merge (4*(n+deadline))).fleet.now
    simp only [retrySample, show (4*(n+deadline))%4 = 0 by omega, show (4*(n+deadline))/4 = n+deadline by omega]
    exact Nat.le_trans (Nat.le_add_left ..) (advances _)
  · intro n episode active _
    obtain ⟨_, _, _, _, _, ready, _⟩ := (retrySampleStatic merge n).2.2
    change (fleet (retrySample merge n)).release = .active episode at active
    rw [ready] at active
    cases active

private abbrev noWaitBefore (merge : OpaqueMerge.State) :=
  (noWaitPrefix merge).joinBefore (retryTail merge) rfl rfl rfl

private theorem noWaitTailAt (merge : OpaqueMerge.State) (n : Nat) (later : 34 ≤ n) :
    (noWaitRun merge).state n = retrySample merge (n-34) ∧
    (noWaitRun merge).owner n = .daemon ∧ (noWaitRun merge).event n = retryLabel (n-34) ∧
    (noWaitRun merge).senderEvent n = none := by
  obtain ⟨d, rfl⟩ := Nat.exists_eq_add_of_le later
  have start := (noWaitPrefix merge).joinStateAtTail (retryTail merge) rfl rfl rfl d
  have owner := (noWaitPrefix merge).joinOwnerAtTail (retryTail merge) rfl rfl rfl d
  have event := (noWaitPrefix merge).joinEventAtTail (retryTail merge) rfl rfl rfl d
  have sender := (noWaitPrefix merge).joinSenderEventAtTail (retryTail merge) rfl rfl rfl d
  unfold noWaitRun
  refine ⟨?_, owner, ?_, sender⟩
  · rw [Nat.add_sub_cancel_left]
    exact start
  · rw [Nat.add_sub_cancel_left]
    exact event

private theorem noWaitCausalBoundary (merge : OpaqueMerge.State) (n : Nat) :
    BoundaryFacts n ((noWaitRun merge).owner n) ((noWaitRun merge).event n) ((noWaitRun merge).senderEvent n) := by
  by_cases early : n < 31
  · obtain ⟨op, action, sender⟩ := (noWaitBefore merge).2 n (by omega)
    obtain ⟨old, event, tag⟩ := (joinedPrefix merge).2 n (by omega)
    have boundary := tapeBoundary merge n
    unfold reverseRun at boundary
    rw [old, event, tag] at boundary
    unfold noWaitRun
    rw [op, action, sender]
    change BoundaryFacts n (tapeOwner n) (tapeEvent n) (tapeSenderEvent n) at boundary
    change BoundaryFacts n (noWaitTapeOwner n) (noWaitTapeEvent n) (noWaitTapeSenderEvent n)
    simpa only [noWaitTapeOwner, noWaitTapeEvent, noWaitTapeSenderEvent, show n ≠ 31 by omega,
      show ¬ 31 ≤ n by omega, show ¬ 32 ≤ n by omega, ite_false] using boundary
  by_cases tail : 34 ≤ n
  · obtain ⟨_, owner, action, sender⟩ := noWaitTailAt merge n tail
    rw [owner, action, sender]
    have stages : (n-34)%4 = 0 ∨ (n-34)%4 = 1 ∨ (n-34)%4 = 2 ∨ (n-34)%4 = 3 := by omega
    rcases stages with phase | phase | phase | phase <;> simp only [retryLabel, phase] <;>
      constructor <;> simp [entryFor, nativeInputAt, Input.isNativeIntake, timedEvent, RuleRunner.Event.capturedFleet, DispatchCommand]
  have exactCut : n = 31 ∨ n = 32 ∨ n = 33 := by omega
  rcases exactCut with rfl | rfl | rfl
  · change BoundaryFacts 31 .dispatch (.sender (.offer grantRef)) (some (.offer grantRef))
    constructor <;> simp [entryFor, nativeInputAt, Input.isNativeIntake, timedEvent, RuleRunner.Event.capturedFleet, DispatchCommand]
  · change BoundaryFacts 32 .daemon (.sender (.arrive grantRef)) (some (.arrive grantRef))
    constructor <;> simp [entryFor, nativeInputAt, Input.isNativeIntake, timedEvent, RuleRunner.Event.capturedFleet, DispatchCommand]
    intro i native accepted
    cases accepted
    cases native
  · change BoundaryFacts 33 .daemon (.sender (.receive grantRef)) (some (.receive grantRef))
    constructor <;> simp [entryFor, nativeInputAt, Input.isNativeIntake, timedEvent, RuleRunner.Event.capturedFleet, DispatchCommand]

private def noWaitInputs (merge : OpaqueMerge.State) : InputTrace :=
  FairContinuation.sampleScript
    (fun n => entryFor ((noWaitRun merge).owner n) ((noWaitRun merge).event n)) (fun _ => true) {}

private theorem noWaitBoots (merge : OpaqueMerge.State) : Boots (noWaitRun merge) := by
  refine ⟨⟨_, _, _, rfl⟩, ⟨.a2, rfl⟩, ?_, ?_, rfl, rfl⟩
  · intro c h; cases h
  · intro c h; cases h

private theorem noWaitCausal (merge : OpaqueMerge.State) : CausalInputs (noWaitRun merge) (noWaitInputs merge) := by
  let r := noWaitRun merge
  let input := noWaitInputs merge
  have entry (n : Nat) : input.at n = entryFor (r.owner n) (r.event n) := by simp [input, noWaitInputs, r]
  have fact (n : Nat) := noWaitCausalBoundary merge n
  refine ⟨⟨⟨?_, ?_⟩, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_,
    FairContinuation.sampleScriptDelivers (by intro _ _ _ _; rfl),
    FairContinuation.sampleScriptListed, FairContinuation.sampleScriptOrdered, rfl⟩, ?_, ?_, ?_⟩
  · intro n value seen; rw [entry]; exact (fact n).nativeRead value seen
  · intro n value typed seen; rw [entry] at seen; exact (fact n).nativeWrite value typed seen
  · intro n id; rw [entry]; exact (fact n).ready id
  · intro n stop; rw [entry]; exact ⟨fun h => ((fact n).noStop stop).1 h |>.elim,
      fun h => ((fact n).noStop stop).2 h |>.elim⟩
  · intro n id seen
    obtain ⟨rfl, rfl⟩ := (fact n).connects id seen
    exact ⟨6, by decide, rfl⟩
  · intro n askId seen
    obtain ⟨rfl, rfl⟩ := (fact n).answers askId seen
    exact ⟨ask, rfl, rfl⟩
  · intro n id taken; exact ((fact n).noBegin id taken).elim
  · intro n id; rw [entry]; exact ⟨fun h => ((fact n).noEnd id).1 h |>.elim,
      fun h => ((fact n).noEnd id).2 h |>.elim⟩
  · intro n id lost; exact ((fact n).noLoss id lost).elim
  · intro n disconnected; exact ((fact n).noDisconnect disconnected).elim
  · intro n e _ owner seen; rw [entry]; exact (fact n).agentRecorded e owner seen
  · intro n ref seen; rw [entry]; exact (fact n).arrive ref seen
  · intro n ref seen; exact ((fact n).noReplyLoss ref seen).elim
  · intro n ref seen; exact ((fact n).noSilence ref seen).elim
  · intro n _ byController _; exact ((fact n).notController byController).elim
  · intro n e owner seen tagged; rw [entry]; exact (fact n).dispatchRecorded e owner seen tagged
  · intro n id seen
    obtain ⟨rfl, rfl⟩ := (fact n).readyAt id seen
    exact ⟨5, by decide, root, rfl, rfl, rfl⟩
  · intro n stop seen; exact ((fact n).noStop stop).2 seen |>.elim
  · intro n ref seen
    rw [entry] at seen
    obtain ⟨lower, rfl⟩ := (fact n).arriveAt ref seen
    refine ⟨4, by omega, ?_⟩
    intro absent
    cases absent

private theorem noWaitTemporal (merge : OpaqueMerge.State) : Temporal (noWaitRun merge) := by
  apply (noWaitPrefix merge).temporalJoin (retryTail merge) rfl rfl rfl _ (retryTailFair merge)
  intro n early episode active _
  change (fleet (noWaitTapeState merge n)).release = .active episode at active
  rcases n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ |
    _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | n <;>
    first | omega | cases active

private theorem sameStateUntilWake (merge : OpaqueMerge.State) (n : Nat) (early : n ≤ 31) :
    (noWaitRun merge).state n = (reverseRun merge).state n := by
  have same := ((noWaitBefore merge).1 n (by omega)).1
  unfold noWaitRun
  rw [same, runStateBefore merge n (by omega)]
  change noWaitTapeState merge n = tapeState merge n
  simp only [noWaitTapeState, early, ite_true]

private theorem sameEventBeforeWakeSucc (merge : OpaqueMerge.State) (n : Nat) (early : n < 31) :
    (noWaitRun merge).event n = (reverseRun merge).event n := by
  have same := ((noWaitBefore merge).2 n (by omega)).2.1
  unfold noWaitRun
  rw [same, runEventBefore merge n (by omega)]
  change noWaitTapeEvent n = tapeEvent n
  simp only [noWaitTapeEvent, show ¬ 31 ≤ n by omega, ite_false]

private theorem noWaitLaterEvents (merge : OpaqueMerge.State) (n : Nat) (later : 31 ≤ n) :
    (∃ sender, (noWaitRun merge).event n = .sender sender) ∨
      (noWaitRun merge).event n = .fleet .tick ∨
      (∃ id, (noWaitRun merge).event n = .fleet (.start root id)) ∨
      (∃ id, (noWaitRun merge).event n = .queueExpired id) := by
  by_cases tail : 34 ≤ n
  · rw [(noWaitTailAt merge n tail).2.2.1]
    have stages : (n-34)%4 = 0 ∨ (n-34)%4 = 1 ∨ (n-34)%4 = 2 ∨ (n-34)%4 = 3 := by omega
    rcases stages with s | s | s | s <;> simp only [retryLabel, s]
    · exact Or.inr (Or.inl trivial)
    · exact Or.inr (Or.inr (Or.inl ⟨_, rfl⟩))
    · exact Or.inr (Or.inl trivial)
    · exact Or.inr (Or.inr (Or.inr ⟨_, rfl⟩))
  have cases : n = 31 ∨ n = 32 ∨ n = 33 := by omega
  rcases cases with rfl | rfl | rfl <;> exact Or.inl ⟨_, rfl⟩

private theorem noWaitFirst (merge : OpaqueMerge.State) : FirstExecutable (noWaitRun merge) 28 root (.work 9) := by
  constructor
  · rw [sameStateUntilWake merge 28 (by decide)]
    exact (workNineFirst merge).1
  · intro n early
    rw [sameStateUntilWake merge n (by omega)]
    exact (workNineFirst merge).2 n early

private theorem noWaitOnlyFence (merge : OpaqueMerge.State) {n issue : Nat} {mode : OpaqueModeDrain.Mode}
    (selected : IssueFenceEvent (noWaitRun merge) issue n mode) : issue = 0 ∧ (n = 17 ∨ n = 26) := by
  by_cases early : n < 31
  · unfold IssueFenceEvent at selected
    rw [sameEventBeforeWakeSucc merge n early] at selected
    rw [sameStateUntilWake merge n (by omega)] at selected
    exact onlyFence merge selected
  · rcases noWaitLaterEvents merge n (by omega) with ⟨_, eq⟩ | eq | ⟨_, eq⟩ | ⟨_, eq⟩ <;>
      (rcases selected with chosen | ⟨_, chosen⟩ <;> rw [eq] at chosen <;> cases chosen)

private theorem noWaitFinishAt29 (merge : OpaqueMerge.State) :
    CutoverConclusion (noWaitRun merge) 29 0 2 .a1 .a2 false :=
  R9.nativeSelectedCutoverRecords _ (noWaitBoots merge) 29 0 2 .a1 .a2 false rfl rfl rfl

private theorem noWaitCoverage (merge : OpaqueMerge.State) : R9ARecovery.AdmittedFenceCoverage (noWaitRun merge) := by
  intro fence epoch key old target _ actual _ survives
  obtain ⟨issue, rfl | rfl⟩ := noWaitOnlyFence merge actual.1
  · exact (survives 25 (by decide) (Or.inl ⟨1, .a1, by rw [issue]; rfl⟩)).elim
  · exact (survives 29 (by decide) (Or.inl ⟨2, .a2, by rw [issue]; rfl⟩)).elim

private theorem noWaitStillOpen (merge : OpaqueMerge.State) (n : Nat) (later : 28 ≤ n) :
    DutyOpen ((noWaitRun merge).state n) root (.work 9) ∧ ¬ IssueReplaced (noWaitRun merge) n root := by
  by_cases early : n ≤ 31
  · unfold IssueReplaced
    rw [sameStateUntilWake merge n early]
    exact rootAndOpenWorkPersist merge n later
  have same : (world ((noWaitRun merge).state n)).dispatch =
      (world ((reverseRun merge).state 32)).dispatch := by
    by_cases tail : 34 ≤ n
    · rw [(noWaitTailAt merge n tail).1, (retrySampleStatic merge (n-34)).1]
      rfl
    · have cases : n = 32 ∨ n = 33 := by omega
      rcases cases with rfl | rfl <;> rfl
  have prior := rootAndOpenWorkPersist merge 32 (by decide)
  change (∃ row, (world ((noWaitRun merge).state n)).dispatch.obligations 9 = some row ∧
    row.key = root ∧ (world ((noWaitRun merge).state n)).dispatch.decided 9 = none) ∧ _
  unfold IssueReplaced
  rw [same]
  exact prior

private theorem noWaitReaderLost (merge : OpaqueMerge.State) (n : Nat) (later : 29 ≤ n) (id : SessionId) :
    ¬ (world ((noWaitRun merge).state n)).currentArchitect root id := by
  by_cases early : n ≤ 31
  · rw [sameStateUntilWake merge n early]
    exact noReaderAfterDeparture merge n later id
  by_cases tail : 34 ≤ n
  · rw [(noWaitTailAt merge n tail).1]
    exact retrySampleNoReader merge (n-34) id root
  have cases : n = 32 ∨ n = 33 := by omega
  rcases cases with rfl | rfl <;> exact tailNoReader merge 0 id root

private theorem noWaitNoWorkEvents (merge : OpaqueMerge.State) (n : Nat) :
    (∀ id, (noWaitRun merge).event n ≠ .dutyInput (.work 9) id) ∧
    (∀ epoch record, (noWaitRun merge).event n ≠ .dutyDrain 0 epoch (.work 9) record) := by
  by_cases early : n < 31
  · rw [sameEventBeforeWakeSucc merge n early]
    exact noWorkNineEvents merge n
  rcases noWaitLaterEvents merge n (by omega) with ⟨_, eq⟩ | eq | ⟨_, eq⟩ | ⟨_, eq⟩ <;>
    rw [eq] <;> exact ⟨(fun _ bad => by cases bad), (fun _ _ bad => by cases bad)⟩

private theorem noWaitNoDeparture (merge : OpaqueMerge.State) :
    ¬ DepartedDuty (noWaitRun merge) (project (noWaitRun merge) (noWaitInputs merge)) 28 root (.work 9) 3 := by
  rintro ⟨leave, after, gone, unread, opened, clock, immediate | deferred⟩
  all_goals
    have eq : leave = 28 := by
      apply Classical.byContradiction
      intro later
      exact noWaitReaderLost merge leave (by omega) 3 gone.1
    subst leave
  · rcases immediate with owes | ⟨fresh, _, running⟩ | ⟨askId, registered, unanswered, _, _⟩
    · obtain ⟨_, _, _, _, active, _⟩ := owes.2.2
      cases active
    · exact noWaitReaderLost merge 29 (by decide) fresh running
    · obtain ⟨_, _, _, _, saved, _⟩ := registered
      have same : askId = 5 := (Option.some.inj saved).symm
      subst askId
      cases unanswered
  · obtain ⟨edge, after, _, _, selected, _⟩ := deferred
    by_cases early : edge < 31
    · have exactCut : edge = 29 ∨ edge = 30 := by omega
      rcases exactCut with rfl | rfl <;> cases selected
    · rcases noWaitLaterEvents merge edge (by omega) with ⟨_, eq⟩ | eq | ⟨_, eq⟩ | ⟨_, eq⟩ <;>
        unfold Seen at selected <;> rw [eq] at selected <;> cases selected

private theorem noWaitNoLate (merge : OpaqueMerge.State) :
    ¬ LateDutyCutover (noWaitRun merge) (project (noWaitRun merge) (noWaitInputs merge)) 28 root (.work 9) := by
  rintro ⟨old, fence, source, settled, _, _, _, owner, target, ordered, earlier, endAt, exactFence, _, _,
    _, _, absentBefore, _, window, _⟩
  rcases (noWaitOnlyFence merge exactFence.2.2).2 with rfl | rfl
  · have active := exactFence.1
    have same : owner = .a2 := by cases active; rfl
    subst owner
    have phase := (window 28 (by decide) endAt).2.1
    cases phase
  · have actual : source = 27 := by omega
    subst source
    cases absentBefore

private theorem noWaitNoCarry (merge : OpaqueMerge.State) :
    ¬ LegacyCarriedDuty (noWaitRun merge) (project (noWaitRun merge) (noWaitInputs merge)) 28 root (.work 9) := by
  rintro ⟨fence, _, old, _, _, _, _, _, exactFence, _, snapshot, _⟩
  rcases (noWaitOnlyFence merge exactFence.2.2).2 with rfl | rfl
  · have zero : old = 0 := exactFence.2.1.symm
    subst old
    cases snapshot
  · cases exactFence.1

theorem reverseFinishWithoutWaitRefutesLiveDelivery (merge : OpaqueMerge.State) :
    let r := noWaitRun merge
    let input := noWaitInputs merge
    Boots r ∧ CausalInputs r input ∧ Temporal r ∧ R9ARecovery.AdmittedFenceCoverage r ∧
    FirstExecutable r 28 root (.work 9) ∧ (world (r.state 28)).currentArchitect root 3 ∧
    ¬ LegacyOwnsDeliveryDuty r (project r input) 28 root (.work 9) ∧
    CutoverConclusion r 29 0 2 .a1 .a2 false ∧ ArchitectOwed (r.state 30) root ∧
    (∀ k ≥ 28, DutyOpen (r.state k) root (.work 9) ∧ ¬ IssueReplaced r k root) ∧
    (∃ fence settled old res, fence < 28 ∧ 28 ≤ settled ∧ IssueFenceAt r root.issue old fence .a1 .a2 ∧
      CutoverRunAt (r.state fence) root old res ∧
      (∀ k, fence < k → k ≤ settled → CutoverRunAt (r.state k) root (old+1) res ∧
        IssueDrainPhase (r.state k) root.issue .a1 .a2 ∧
        ((r.state k).native.drain.ledger (timed (r.state k)) root.issue).epoch = old+1 ∧
        (timed (r.state k)).current root) ∧
      CutoverConclusion r settled root.issue (old+1) .a1 .a2 false ∧
      CutoverRunAt (r.state (settled+1)) root (old+1) res ∧
      (timed (r.state (settled+1))).current root ∧
      (res.route = .alreadyWorking ∨ ∃ grant, (fleet (r.state (settled+1))).grantReplies res.id = some (.committed grant))) ∧
    ¬ LiveDelivery r (project r input) := by
  let r := noWaitRun merge
  let input := noWaitInputs merge
  have reader : (world (r.state 28)).currentArchitect root 3 := ⟨rfl, rfl⟩
  have notLegacy : ¬ LegacyOwnsDeliveryDuty r (project r input) 28 root (.work 9) := by
    apply reverseFinishExcludesLegacyOwner r (project r input) (by decide : 28 ≤ 29) _ (noWaitFinishAt29 merge)
    intro k lower upper
    have cases : k = 28 ∨ k = 29 := by omega
    rcases cases with rfl | rfl <;> rfl
  have owed : ArchitectOwed (r.state 30) root := by
    refine ⟨⟨finalRow, heldSlot, List.mem_cons_self .., rfl, rfl, rfl, Or.inl rfl, ?_, Or.inr ⟨⟨0, 2⟩, rfl⟩⟩,
      ?_, ⟨finalRow, rfl, rfl, rfl, rfl, rfl⟩⟩
    · rintro ⟨id, _, stored, _, _, unanswered⟩
      have eq : id = 5 := (Option.some.inj stored).symm
      subst id
      cases unanswered
    · rintro ⟨id, attempt, stored, _, _, phase⟩
      have eq := congrArg Attempt.phase (onlyEndedAttempt merge 0 id stored).2
      rcases phase with h | h <;> cases eq.symm.trans h
  refine ⟨noWaitBoots merge, noWaitCausal merge, noWaitTemporal merge, noWaitCoverage merge,
    noWaitFirst merge, reader, notLegacy, noWaitFinishAt29 merge, owed, noWaitStillOpen merge, ?_, ?_⟩
  · refine ⟨26, 29, 1, heldSlot, by decide, by decide, ⟨rfl, rfl, Or.inl rfl⟩,
      ⟨⟨_, rfl, rfl, rfl⟩, List.mem_cons_self .., rfl⟩, ?_, noWaitFinishAt29 merge,
      ⟨⟨_, rfl, rfl, rfl⟩, List.mem_cons_self .., rfl⟩, ⟨_, rfl, rfl, Or.inl rfl⟩, Or.inr ⟨⟨0, 2⟩, rfl⟩⟩
    intro k lo hi
    have cases : k = 27 ∨ k = 28 ∨ k = 29 := by omega
    rcases cases with rfl | rfl | rfl <;>
      exact ⟨⟨⟨_, rfl, rfl, rfl⟩, List.mem_cons_self .., rfl⟩, rfl, rfl, ⟨_, rfl, rfl, Or.inl rfl⟩⟩
  intro live
  have noRead (k id : Nat) : ¬ AccountableReadDuty r (project r input) k (.work 9) root id := by
    intro receipt
    exact (noWaitNoWorkEvents merge k).1 id ((projectedDutyIntake r input k (.work 9) id).mp receipt.1.2.2).1
  rcases live 28 root (.work 9) 3 (noWaitFirst merge) reader notLegacy with delivery | departure | typed | late | carry
  · rcases delivery with ⟨cut, _, id, read, _⟩ | ⟨cut, after, outcome⟩
    · exact noRead cut id read
    · rcases outcome with ⟨id, _, read⟩ | replaced | closed
      · exact noRead cut id read
      · exact (noWaitStillOpen merge cut after).2 replaced
      · exact closed (noWaitStillOpen merge cut after).1
  · exact noWaitNoDeparture merge departure
  · obtain ⟨old, _, _, cut, _, _, record, label, _⟩ := typed
    exact (noWaitNoWorkEvents merge cut).2 old record label
  · exact noWaitNoLate merge late
  · exact noWaitNoCarry merge carry

#print axioms reverseFinishWithoutWaitRefutesLiveDelivery

end

end Engine.V7.Contracts.Proofs.R9ADelivery

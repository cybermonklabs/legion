import Engine.Proofs.R9ADelivery.AlreadyDraining
import Engine.Proofs.R9ADelivery.ObservationLift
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
  rintro ⟨entry, owned, slot, debt, _, after, _, _, legacy, _, _, _, tenure, _⟩
  by_cases earlier : owned ≤ settled
  · obtain ⟨_, _, _, _, _, _, _, active, _, _⟩ := legacy.1
    exact OpaqueModeDrain.Phase.noConfusion (active.symm.trans (phase owned after earlier))
  · have continues := tenure (settled + 1) (by have := Nat.min_le_right entry n; omega) (by omega)
    exact continues.2.2.1 finish.2.2.2.2.2.1

private theorem noReverseDrainDepartureSuccessor (r : Runner Original) (b : Boundary)
    {n leave : Nat} {key : EscalationKey} {duty : DutyId} {incumbent : SessionId}
    (stillDraining : IssueDrainPhase (r.state (leave + 1)) key.issue .a1 .a2)
    (vacant : ∀ id, ¬ (world (r.state (leave + 1))).currentArchitect key id)
    (noUnanswered : ∀ ask, RegisteredWait (r.state (leave + 1)) key ask →
      (world (r.state (leave + 1))).dispatch.personAnswers ask ≠ none) :
    ¬ DepartedDutyAt r b n leave key duty incumbent := by
  intro gone
  rcases gone.2.2.2.2 with owes | ⟨fresh, _, running⟩ | ⟨ask, registered, unanswered, _, _⟩
  · obtain ⟨_, _, _, _, active, _⟩ := owes.2.2
    exact OpaqueModeDrain.Phase.noConfusion (active.symm.trans stillDraining)
  · exact vacant fresh running
  · exact noUnanswered ask registered unanswered

noncomputable section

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
  rcases k with _ | _ | _ | _ | _ | extra <;> first
  | omega
  | exact aStep
  | exact bStep
  | exact cStep
  | exact dStep
  | exact eStep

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

private def installedNative (merge : OpaqueMerge.State) :=
  installMode (departedInDrain merge) reversedRow .a2 2

private theorem installNativeStep (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (departedInDrain merge) .dispatch (.drain (.finishSwitch 0 2 .a2))
      (installedNative merge) := by
  let s := departedInDrain merge
  have prior := (NativeDrain.State.handoverGrantsNoneHeld (checkedLate merge).native.drain
    (checkedLate merge).fleet 0 .a1 1 (noPendingGrantAtSlot (checkedLate merge).fleet rfl rfl))
  have sameRows : s.native.drain.rows 0 = (checkedLate merge).native.drain.rows 0 := by
    change ((checkedLate merge).native.drain.handoverGrants (checkedLate merge).fleet 0 .a1 1).rows 0 = _
    rw [prior]
  have ordinary : (s.native.drain.ledger s.fleet 0).covered := by
    intro addr effect saved
    change (s.native.drain.rows 0).effects addr = some effect at saved
    change ∃ outcome, (s.native.drain.rows 0).dispositions addr = some outcome
    rw [sameRows] at saved ⊢
    exact checkedLateOrdinaryCoverage merge addr effect saved
  have noWorker : s.native.drain.workerCovered s.fleet 0 := by
    intro worker member
    change worker ∈ ([] : List NativeDrain.CommittedWorker) at member
    cases member
  have typed : s.native.dutyDrain.covered s.fleet 0 .a1 1 := by
    intro duty saved found
    cases duty <;> cases found
  exact .drain _ rfl (.finishSwitch _ _ 0 reversedRow .a1 .a2 2 rfl (by intro h; cases h) rfl rfl rfl
    (NativeDrain.State.coveredAtSwitchOfNoneHeld _ _ _ 2 ordinary (noPendingGrantAtSlot s.fleet rfl rfl) noWorker))
    (by intro _ h; cases h) (Or.inr (Or.inr (by intro h; cases h))) (Or.inr (Or.inr typed))

private def clearedAnswered (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := installedNative merge
  updateWorld s (.wakePersonWait 0) {(world s) with daemon := {(world s).daemon with
    personWaits := put (world s).daemon.personWaits 0 none}}

private theorem clearAnsweredStep (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (installedNative merge) .daemon (.fleet (coreLabel (.wakePersonWait 0)))
      (clearedAnswered merge) := by
  let s := installedNative merge
  let newRow : Issue := {reversedRow with stepless := true}
  have native : Original.permitsNativeFleet s (coreLabel (.wakePersonWait 0)) (clearedAnswered merge).fleet := by
    refine ⟨trivial, 5, ask, rfl, rfl, rfl, rfl,
      ⟨heldSlot, List.mem_cons_self .., rfl, Or.inr ⟨⟨0, 2⟩, rfl⟩⟩, ?_⟩
    exact Or.inl ⟨newRow, rfl, rfl, rfl, rfl, rfl⟩
  exact liftCore (.wakePersonWait _ 0 5 rfl rfl) rfl trivial
    ⟨5, ask, newRow, rfl, rfl, rfl, rfl, rfl, Or.inl rfl⟩ trivial trivial rfl rfl native
    (leavesDrainRows (fun _ => rfl) (fun _ ⟨kind, _⟩ => by cases kind <;> rfl)
      (fun _ ⟨kind, _⟩ => by cases kind <;> rfl))

private def acceptedUnanswered (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := clearedAnswered merge
  updateWorld s (.acceptPersonWait 0) {(world s) with daemon := {(world s).daemon with
    personWaits := put (world s).daemon.personWaits 0 (some 6)}}

private theorem acceptUnansweredStep (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (clearedAnswered merge) .daemon (.fleet (coreLabel (.acceptPersonWait 0)))
      (acceptedUnanswered merge) := by
  let s := clearedAnswered merge
  let newRow : Issue := {reversedRow with stepless := true}
  have native : Original.permitsNativeFleet s (coreLabel (.acceptPersonWait 0)) (acceptedUnanswered merge).fleet :=
    ⟨trivial, 6, ask, rfl, rfl, rfl, rfl, ⟨newRow, rfl, rfl, Or.inl rfl⟩,
      ⟨heldSlot, List.mem_cons_self .., rfl, Or.inr ⟨⟨0, 2⟩, rfl⟩⟩⟩
  exact liftCore (.acceptPersonWait _ 0 6 rfl rfl) rfl trivial trivial trivial trivial rfl rfl native
    (leavesDrainRows (fun _ => rfl) (fun _ ⟨kind, _⟩ => by cases kind <;> rfl)
      (fun _ ⟨kind, _⟩ => by cases kind <;> rfl))


private def tapeState (merge : OpaqueMerge.State) (n : Nat) : RuleRunner.State :=
  if n ≤ 17 then lateReverseTapeState merge n
  else if n ≤ 23 then ordinaryStage merge (n-18)
  else match n with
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
  if n < 17 then lateReverseTapeEvent n
  else if n = 17 then .drain (.fence 0 .a1)
  else if n < 23 then .drain (.complete 0 (ordinaryAddresses[n-18]'(by
    change n - 18 < 5
    omega)))
  else match n with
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
    simpa [tapeState, Nat.le_of_lt before, show n+1 ≤ 17 by omega, tapeEvent, tapeOwner, before,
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
  let from := clockSample s n
  let after := {from.fleet with now := from.fleet.now+1}
  let tick : RuleRunner.State := {from with fleet := after, native := from.native.captureFleet from.fleet .tick after}
  have step : RuleRunner.Step Original from .daemon (.fleet .tick) tick := by
    refine .fleet from (.native (.tick from.fleet)) (by intro i h; rw [show from.modeIssue = none from mode] at h; cases h)
      gap trivial (Or.inl rfl) ?_ ?_
    · simp [RuleRunner.Rules.permitsNativeFleet, configured, RuleRunner.Rules.allowsNormal, quiet, from, clockSample]
    · rw [RuleRunner.Rules.permitsDrainFleet, show from.native.limits = some limits from configured]
      exact ⟨fun _ row found => ⟨row, found, rfl, rfl⟩, (by rintro _ ⟨kind, id⟩ _ h; cases kind <;> cases h),
        (by rintro _ ⟨kind, id⟩ h; cases kind <;> cases h)⟩
  have meters : NativeTiming.meters from.fleet from.native.spent after.now = from.native.spent := by
    funext id
    unfold NativeTiming.meters
    cases present : (world from).daemon.attempts id with
    | none => rfl
    | some attempt =>
      obtain ⟨key, role, phase⟩ := attempt
      cases role <;> cases phase <;> first | exact (noWorker id key present).elim | rfl
  have drain : from.native.drain.afterFleet from.fleet .tick after = from.native.drain :=
    NativeDrain.afterFleetUnchanged (by rintro _ ⟨kind, _⟩; cases kind <;> exact ⟨rfl, rfl⟩)
  have sameNative : tick.native = from.native := by
    have absent : from.native.pendingRelease = none := noRelease
    simp [tick, RuleRunner.NativeState.captureFleet, RuleRunner.NativeState.afterFleet, drain,
      NativeDuties.State.captureFleet, NativeChoice.observesFleet, absent, meters]
    generalize from.native = native at absent ⊢
    cases native
    simp_all
  have same : tick = clockSample s (n+1) := by
    change ({from with fleet := after, native := tick.native} : RuleRunner.State) = clockSample s (n+1)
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

private def reverseRun (merge : OpaqueMerge.State) : Runner Original :=
  (reversePrefix merge).join (waitTail merge) rfl rfl rfl

private abbrev joinedPrefix (merge : OpaqueMerge.State) :=
  (reversePrefix merge).joinBefore (waitTail merge) rfl rfl rfl

private theorem runStateBefore (merge : OpaqueMerge.State) (n : Nat) (early : n ≤ 35) :
    (reverseRun merge).state n = tapeState merge n :=
  ((joinedPrefix merge).1 n early).1

private theorem joinedTail (merge : OpaqueMerge.State) (n : Nat) (later : 35 ≤ n) :
    (reverseRun merge).state n = clockSample (acceptedUnanswered merge) (n-35) ∧
    (reverseRun merge).owner n = .daemon ∧ (reverseRun merge).event n = .fleet .tick ∧
    (reverseRun merge).senderEvent n = none := by
  obtain ⟨offset, rfl⟩ := Nat.exists_eq_add_of_le later
  unfold reverseRun
  refine ⟨?_, (reversePrefix merge).joinOwnerAtTail (waitTail merge) rfl rfl rfl offset,
    (reversePrefix merge).joinEventAtTail (waitTail merge) rfl rfl rfl offset,
    (reversePrefix merge).joinSenderEventAtTail (waitTail merge) rfl rfl rfl offset⟩
  rw [(reversePrefix merge).joinStateAtTail (waitTail merge) rfl rfl rfl offset, Nat.add_sub_cancel_left]
  rfl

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
  arriveAt : ∀ ref, entryFor p event = some (.senderAccepted ref) → n = 33 ∧ ref = grantRef
  noReplyLoss : ∀ ref, tag ≠ some (.lose ref)
  noSilence : ∀ ref, tag ≠ some (.silence ref)
  notController : p ≠ .controller
  dispatchRecorded : ∀ e, p = .dispatch → timedEvent event = some e → DispatchCommand e →
    entryFor p event = some (.dispatch e)

private theorem tapeBoundary (merge : OpaqueMerge.State) (n : Nat) :
    BoundaryFacts n ((reverseRun merge).owner n) ((reverseRun merge).event n) ((reverseRun merge).senderEvent n) := by
  by_cases early : n < 35
  · obtain ⟨owner, label, tag⟩ := (joinedPrefix merge).2 n early
    rw [owner, label, tag]
    change BoundaryFacts n (tapeOwner n) (tapeEvent n) (tapeSenderEvent n)
    rcases n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ |
      _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | n
    all_goals first | omega | constructor
    all_goals simp [tapeOwner, tapeEvent, tapeSenderEvent, ordinaryAddresses, lateReverseTapeOwner, lateReverseTapeEvent,
      R9.dutyDepartureEvent, R9.dutyDepartureOwner, RuleRunner.grantLaunchEvent, RuleRunner.grantLaunchOwner,
      entryFor, nativeInputAt, Input.isNativeIntake, timedEvent, RuleRunner.Event.capturedFleet, coreLabel,
      RuleRunner.EligibilityVerdict.event, DispatchCommand, NativeDuties.Event.timedEvent]
    all_goals intro i native equal; cases equal; cases native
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
    obtain ⟨rfl, rfl⟩ := (fact n).arriveAt ref seen
    refine ⟨33, Nat.le_refl _, ?_⟩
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
  · change (put (put (put (put (put (put (put (fun _ => none) 0 (some _)) 0 (some _)) 0 (some _))
      0 (some _)) 0 (some _)) 0 (some _)) 0 (some _)) issue = some row at found
    simp [put, h] at found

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
  cases (onlyEndedAttempt merge n id live.2).2

private theorem tailNoPending (merge : OpaqueMerge.State) (n id : Nat) (ticket : StartClock) :
    ¬ (timed (tailSample merge n)).pending id ticket := by
  intro pending
  cases (onlyEndedAttempt merge n id pending.2.2).2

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
      simp [finalRow] at bad
      exact bad rfl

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
      cases exactAttempt
    case commitAsk =>
      expose_names
      have matched : (world (tailSample merge n)).agents.personAskIntents id =
          (world (tailSample merge n)).dispatch.personAsks id := rfl
      exact absent fresh (matched.symm.trans authored)
  case overdueChild => exact absent rfl ‹ParentDutyKey.current _ _›.1
  case reportRepeatedFailure => exact absent rfl ‹ParentDutyKey.current _ _›.1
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
          obtain ⟨_, _, _, _, _, _, _, _, authored, _⟩ := ‹(DispatchDuty.commit obligation decision).effect.ready _›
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
        ∃ cursor, s.gap = some cursor := by cases move; exact ⟨_, by assumption⟩
    obtain ⟨_, found⟩ := gap step
    cases found

end

end Engine.V7.Contracts.Proofs.R9ADelivery

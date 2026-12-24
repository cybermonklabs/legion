import Engine.Proofs.R9ADelivery.AlreadyDraining
import Engine.Proofs.R9ADelivery.ObservationLift
import Engine.Proofs.R9ADelivery.DivergentWait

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

private theorem ordinaryCompletionPrefix (merge : OpaqueMerge.State) :
    RuleRunner.Path Original (firstFenceState merge) (ordinaryDone merge) := by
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
  exact .next (.next (.next (.next (.next .initial aStep) bStep) cStep) dStep) eStep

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

private theorem fixtureOrdinaryCoverage (merge : OpaqueMerge.State) :
    ((lateReverseTapeState merge 27).native.drain.ledger (lateReverseTapeState merge 27).fleet 0).covered := by
  have step := (lateReverseTapeEdge merge 27 (by decide)).1
  change RuleRunner.Step Original (lateReverseTapeState merge 27) .dispatch (.drain (.finishSwitch 0 1 .a1))
    (lateReverseTapeState merge 28) at step
  have coverage : (lateReverseTapeState merge 27).native.drain.coveredAtSwitch
      (lateReverseTapeState merge 27).fleet 0 1 := by
    cases step.drainEffect
    assumption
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
    · exact NativeDutyDrain.eligibleOfSource rfl rfl ⟨lateRow, rfl, rfl, Or.inl rfl⟩ ⟨_, rfl, rfl, rfl⟩
    · rintro (⟨row, found, bad⟩ | impossible)
      · have same : lateRow = row := Option.some.inj found
        subst row
        rcases bad with stale | closed | ⟨_, stopped, _⟩
        · exact stale rfl
        · cases closed
        · cases stopped
      · exact impossible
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

end

end Engine.V7.Contracts.Proofs.R9ADelivery

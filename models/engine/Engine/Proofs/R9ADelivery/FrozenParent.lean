import Engine.Proofs.R9ADelivery.ParentClock
import Engine.Proofs.R9ADelivery.ParentFinalFrame
import Engine.Proofs.R9ADelivery.ParentCurrencyControl

namespace Engine.V7.Contracts.Proofs.R9ADelivery

open Engine.V6 TimedFleet

/-- A parent debt that is open at the fence and again at the conclusion
keeps its old snapshot through the drain. Temporary ineligibility does not
permit finalizing it without a durable decision, cancellation, or run exit. -/
theorem frozenParentSettlesFromAlreadyDraining (r : Runner Original) (boot : Boots r)
    {limits : Limits} (configured : (r.state 0).native.limits = some limits)
    {n fence settled old : Nat} {parent : ParentDutyKey} {target : OpaqueModeDrain.Mode}
    {res : Admission.Reservation} {abort : Bool}
    (beforeQuery : fence < n) (beforeInstall : n ≤ settled)
    (fenced : IssueFenceAt r parent.parent.issue old fence .a2 target)
    (priorOpen : DutyOpen (r.state fence) parent.parent (.parent parent))
    (priorCurrent : (timed (r.state fence)).current parent.parent)
    (during : ∀ k, fence < k → k ≤ settled → IssueDrainPhase (r.state k) parent.parent.issue .a2 target)
    (noReplace : ∀ k, fence < k → k ≤ settled → ¬ IssueReplaced r k parent.parent)
    (openAtConclusion : DutyOpen (r.state settled) parent.parent (.parent parent))
    (cutover : CutoverConclusion r settled parent.parent.issue (old + 1) .a2 target abort)
    (newRun : CutoverRunAt (r.state (settled + 1)) parent.parent (if abort then old + 2 else old + 1) res) :
    DutyModeDispositionAt r n parent.parent (.parent parent) old fence := by
  have ordered : fence < settled := Nat.lt_of_lt_of_le beforeQuery beforeInstall
  have named : DutyFenceAt r parent.parent.issue old fence := ⟨fenced.1, fenced.2.1, target, fenced.2.2⟩
  obtain ⟨snapshot, sameKey, clock, captured⟩ :=
    nativeFenceSnapshotsExactDuty r ((r.configurationIsImmutable fence).trans configured) named priorCurrent priorOpen
  have snapshots (k : Nat) (lo : fence < k) (hi : k ≤ settled) :
      (r.state k).native.dutyDrain.snapshots (parent.parent.issue, old, .parent parent) = some snapshot :=
    (typedSnapshotStaysInBoundedDrain r configured (fence + 1) k parent.parent.issue old .a2 target (.parent parent)
      (by omega) (fun j lower upper => during j (by omega) (by omega))).trans captured
  have noFinal := parentOpenAtConclusionExcludesEarlyFinal r boot configured fenced ordered during snapshots sameKey
    (fun k lo hi => noReplace k lo (Nat.le_of_lt hi)) openAtConclusion
  have noSuccessor := freshFenceHasNoEarlySuccessor r boot configured fenced ordered during (.parent parent)
  have sameClock := (parentDutyClockPersists r fence n parent.parent parent priorOpen
    (Nat.le_of_lt beforeQuery)).trans clock
  exact coveredOpenDutyInstallsCarry r boot configured named ordered beforeInstall
    (fun k lo hi => ⟨R9BSilent.bootedTypedCutIsFrozen r boot k parent.parent.issue old, snapshots k lo hi⟩)
    sameKey sameClock cutover newRun noFinal noSuccessor openAtConclusion (noReplace settled ordered (Nat.le_refl _))

#print axioms frozenParentSettlesFromAlreadyDraining

noncomputable section Witness

private def parentDuty : ParentDutyKey := ⟨⟨0, 0⟩, ⟨1, 0⟩, .childOverdue, 0, 0⟩
private def rootRow : Issue :=
  { row := ⟨.in_progress, true, ⟨2, 0⟩⟩
    closeBasis := {issueRevision := 2, results := put (fun _ => none) ⟨0, 2⟩ (some .holds)} }
private def parentDebt : NativeDutyDrain.Debt := ⟨parentDuty.parent, 1, 2, none⟩
private def workDebt : NativeDutyDrain.Debt := ⟨parentDuty.parent, 0, 1, none⟩

private def fencedParent (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := parentRecorded merge
  let fleet := NativeDrain.reflect s.fleet 0 rootRow .a2 1
  {s with fleet, native := {s.native with
    drain := (s.native.drain.freezeWorkers s.fleet 0 1).setControl 0 {phase := .draining .a2 .a1, epoch := 1}
    dutyDrain := Original.afterNativeDutyDrain s 0 fleet (.fence 0 .a1)}}

private theorem fenceParentEdge (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (parentRecorded merge) .dispatch (.drain (.fence 0 .a1)) (fencedParent merge) :=
  .drain _ rfl (.fence _ _ 0 rootRow .a2 .a1 rfl (by intro h; cases h) rfl rfl rfl (by decide))
    (by intro i h; cases h) (Or.inr (Or.inr (by intro h; cases h))) trivial

private def oldAddress : Nat → NativeDrain.Addr
  | 0 => (.admissionGrant 0, 3)
  | 1 => (.start, 3)
  | 2 => (.executionGrant, 3)
  | 3 => (.personAsk, 5)
  | _ => (.personAsk, 6)

private def ordinary (merge : OpaqueMerge.State) : Nat → RuleRunner.State
  | 0 => fencedParent merge
  | n + 1 => completeParentOldEffect (ordinary merge n) (oldAddress n)

private theorem ordinaryRows (merge : OpaqueMerge.State) (j : Nat) (within : j ≤ 5) :
    (ordinary merge j).native.drain.rows 0 = (lateReverseTapeState merge (19 + j)).native.drain.rows 0 := by
  induction j with
  | zero => exact parentRecordedOrdinaryRows merge
  | succ j prior =>
    have frame := congrArg (fun row : NativeDrain.Rows => row.dispose (oldAddress j) .completed) (prior (by omega))
    rcases j with _ | _ | _ | _ | _ | j <;> first | exact frame | omega

private theorem ordinaryEdge (merge : OpaqueMerge.State) (j : Nat) (within : j < 5) :
    RuleRunner.Step Original (ordinary merge j) .dispatch
      (.drain (.complete 0 (oldAddress j))) (ordinary merge (j + 1)) := by
  have rows := ordinaryRows merge j (by omega)
  let effect : OpaqueModeDrain.Effect := ⟨(oldAddress j).2, (oldAddress j).1, .a2, 0⟩
  have build
      (openRow : NativeDrain.Open (ordinary merge j).native.drain 0 (oldAddress j) effect)
      (receipt : ((ordinary merge j).native.drain.rows 0).receipts (oldAddress j) = some 0)
      (draining : NativeDrain.InDrain (ordinary merge j).native.drain (ordinary merge j).fleet 0)
      (epoch : 0 < ((ordinary merge j).native.drain.ledger (ordinary merge j).fleet 0).epoch)
      (quiet : (ordinary merge j).gap = none) (unattached : (ordinary merge j).modeIssue = none)
      (settled : (ordinary merge j).native.drain.mayCompleteStart (ordinary merge j).fleet 0 effect 0) :=
    completeParentOldEffectEdge (ordinary merge j) (oldAddress j) effect quiet unattached
      draining openRow receipt epoch settled
  rcases j with _ | _ | _ | _ | _ | j <;> try omega
  all_goals
    apply build
    · refine ⟨?_, rfl, ?_, by intro h; cases h⟩ <;> rw [rows] <;> rfl
    · rw [rows] <;> rfl
    · exact ⟨(by intro h; cases h), .a2, .a1, rfl⟩
    · exact Nat.zero_lt_succ 0
    · rfl
    · rfl
    · intro tag
      first | exact ⟨rfl, _, _, .running, rfl, rfl, rfl, rfl, by decide, rfl⟩ | cases tag

private def proposedDuty : Nat → NativeDuties.Duty
  | 0 => .work 4
  | 1 => .work 7
  | _ => .parent parentDuty

private def proposedDebt : Nat → NativeDutyDrain.Debt
  | 0 | 1 => workDebt
  | _ => parentDebt

private def proposedRecord (n : Nat) : NativeDutyDrain.Disposition := ⟨proposedDebt n, .carry⟩

private def proposed (merge : OpaqueMerge.State) : Nat → RuleRunner.State
  | 0 => ordinary merge 5
  | n + 1 =>
    let s := proposed merge n
    {s with native := {s.native with dutyDrain := s.native.dutyDrain.record 0 0 (proposedDuty n) (proposedRecord n)}}

private theorem linkedOpenAt (s : RuleRunner.State)
    (childLink : (world s).dispatch.parents 1 = some 0)
    (parentRow : (world s).dispatch.issues 0 = some rootRow ∨
      (world s).dispatch.issues 0 = some { rootRow with modeEpoch := 1 })
    (childRow : (world s).dispatch.issues 1 = some { row := ⟨.todo, true, ⟨1, 0⟩⟩ })
    (outside : 1 ∉ (world s).daemon.slots)
    (generation : (world s).dispatch.parentLinkGeneration 1 = 0)
    (owed : (fleet s).engine.owed parentDuty = some ⟨1, 2⟩)
    (decision : (fleet s).engine.decisions parentDuty = none)
    (cancelled : (fleet s).engine.cancelledChoices parentDuty = none) :
    DutyOpen s parentDuty.parent (.parent parentDuty) := by
  refine ⟨rfl, ⟨childLink, ?_⟩, ⟨_, owed⟩, decision, cancelled⟩
  rcases parentRow with row | row <;>
    exact ⟨_, _, row, childRow, rfl, rfl, Or.inl rfl, fun _ => outside, generation.symm⟩

private theorem recordedParentOpen (merge : OpaqueMerge.State) :
    DutyOpen (parentRecorded merge) parentDuty.parent (.parent parentDuty) :=
  linkedOpenAt _ rfl (.inl rfl) rfl (by change 1 ∉ ([0] : List IssueId); decide) rfl rfl rfl rfl

private theorem heldParentOpen (merge : OpaqueMerge.State) :
    DutyOpen (proposed merge 3) parentDuty.parent (.parent parentDuty) :=
  linkedOpenAt _ rfl (.inr rfl) rfl (by change 1 ∉ ([0] : List IssueId); decide) rfl rfl rfl rfl

private theorem eligibleBeforeFence (merge : OpaqueMerge.State) (i : Nat) (known : i ≤ 2) :
    NativeDutyDrain.eligible (parentRecorded merge).fleet 0 (proposedDuty i) = some (proposedDebt i) := by
  rcases i with _ | _ | _ | i <;> try omega
  · exact NativeDutyDrain.eligibleOfSource rfl rfl ⟨_, rfl, rfl, Or.inl rfl⟩ ⟨_, rfl, rfl, rfl⟩
  · exact NativeDutyDrain.eligibleOfSource rfl rfl ⟨_, rfl, rfl, Or.inl rfl⟩ ⟨_, rfl, rfl, rfl⟩
  · exact NativeDutyDrain.eligibleOfSource rfl rfl ⟨_, rfl, rfl, Or.inl rfl⟩ (recordedParentOpen merge)

private theorem proposalFleet (merge : OpaqueMerge.State) (j : Nat) :
    (proposed merge j).fleet = (ordinary merge 5).fleet := by
  induction j with
  | zero => rfl
  | succ j ih => exact ih

private theorem eligibleAfterFence (merge : OpaqueMerge.State) (j i : Nat) (known : i ≤ 2) :
    NativeDutyDrain.eligible (proposed merge j).fleet 0 (proposedDuty i) = some (proposedDebt i) := by
  rw [proposalFleet]
  rcases i with _ | _ | _ | i <;> try omega
  · exact NativeDutyDrain.eligibleOfSource rfl rfl ⟨_, rfl, rfl, Or.inl rfl⟩ ⟨_, rfl, rfl, rfl⟩
  · exact NativeDutyDrain.eligibleOfSource rfl rfl ⟨_, rfl, rfl, Or.inl rfl⟩ ⟨_, rfl, rfl, rfl⟩
  · exact NativeDutyDrain.eligibleOfSource rfl rfl ⟨_, rfl, rfl, Or.inl rfl⟩ (heldParentOpen merge)

private theorem proposedEdge (merge : OpaqueMerge.State) (j : Nat) (known : j < 3) :
    RuleRunner.Step Original (proposed merge j) .dispatch
      (.dutyDrain 0 0 (proposedDuty j) (proposedRecord j)) (proposed merge (j + 1)) := by
  have old := eligibleBeforeFence merge j (by omega)
  have now := eligibleAfterFence merge j j (by omega)
  have stored : (proposed merge j).native.dutyDrain.snapshots (0, 0, proposedDuty j) = some (proposedDebt j) := by
    rcases j with _ | _ | _ | j <;> try omega
    all_goals
      change (NativeDutyDrain.eligible (parentRecorded merge).fleet 0 _).orElse (fun _ => none) = _
      rw [old]; rfl
  rcases j with _ | _ | _ | j <;> try omega
  all_goals
    exact .dutyDrain _ _ _ _ _ ⟨rfl, (by intro h; cases h), rfl, rfl, .a1, rfl, Or.inl ⟨rfl,
      .carry _ _ ((NativeDutyDrain.State.frozenCut rfl).trans stored) now ⟨rfl, rfl, rfl, fun _ h => h⟩⟩⟩

private theorem noPendingGrant (merge : OpaqueMerge.State) (id : Nat) :
    ¬ NativeDrain.HeldPendingGrant (proposed merge 3).fleet 0 id := by
  rintro ⟨res, held, exactId, _, _, _, pending, _⟩
  have only := List.mem_singleton.mp held
  subst res
  change 3 = id at exactId
  subst id
  cases pending

private theorem ordinaryCovered (merge : OpaqueMerge.State) :
    (proposed merge 3).native.drain.coveredAtSwitch (proposed merge 3).fleet 0 1 := by
  apply NativeDrain.State.coveredAtSwitchOfNoneHeld
  · intro address effect saved
    have frame := ordinaryRows merge 5 (Nat.le_refl _)
    change ((ordinary merge 5).native.drain.rows 0).effects address = some effect at saved
    rw [frame] at saved
    obtain ⟨result, written⟩ := lateReverseTapeOrdinaryCovered merge address effect saved
    refine ⟨result, ?_⟩
    change ((ordinary merge 5).native.drain.rows 0).dispositions address = some result
    rw [frame]
    exact written
  · exact noPendingGrant merge
  · intro worker held
    change worker ∈ ([] : List NativeDrain.CommittedWorker) at held
    cases held

private theorem typedCovered (merge : OpaqueMerge.State) :
    (proposed merge 3).native.dutyDrain.covered (proposed merge 3).fleet 0 .a2 0 := by
  let s := proposed merge 3
  have supported (duty : NativeDuties.Duty) :
      (∃ debt, s.native.dutyDrain.cut s.fleet 0 .a2 0 duty = some debt) ∨
      (∃ record, s.native.dutyDrain.proposals (0, 0, duty) = some record) →
        duty = .work 4 ∨ duty = .work 7 ∨ duty = .parent parentDuty := by
    rintro (⟨debt, found⟩ | ⟨record, found⟩)
    · rw [NativeDutyDrain.State.frozenCut rfl] at found
      change (NativeDutyDrain.eligible (parentRecorded merge).fleet 0 duty).orElse (fun _ => none) = some debt at found
      cases eligible : NativeDutyDrain.eligible (parentRecorded merge).fleet 0 duty with
      | none => rw [eligible] at found; cases found
      | some saved =>
        have source := (NativeDutyDrain.eligibleSource eligible).1
        cases duty with
        | refusal id => cases source
        | parent key =>
          by_cases same : key = parentDuty
          · exact .inr (.inr (congrArg NativeDuties.Duty.parent same))
          · change (put (fun _ => none) parentDuty (some (⟨1, 2⟩ : ParentDuty)) key).map _ = some saved at source
            simp [put, same] at source
        | work id =>
          by_cases four : id = 4
          · exact .inl (congrArg NativeDuties.Duty.work four)
          by_cases seven : id = 7
          · exact .inr (.inl (congrArg NativeDuties.Duty.work seven))
          change (put (put (fun _ => none) 4 (some _)) 7 (some _) id).map _ = some saved at source
          simp [put, four, seven] at source
    · change put (put (put (fun _ => none) (0, 0, NativeDuties.Duty.work 4) (some _))
          (0, 0, NativeDuties.Duty.work 7) (some _)) (0, 0, NativeDuties.Duty.parent parentDuty) (some _)
          (0, 0, duty) = some record at found
      by_cases four : duty = .work 4
      · exact .inl four
      by_cases seven : duty = .work 7
      · exact .inr (.inl seven)
      by_cases parent : duty = .parent parentDuty
      · exact .inr (.inr parent)
      simp [put, four, seven, parent] at found
  have clears (i : Nat) (known : i ≤ 2) : (s.native.dutyDrain.resolve s.fleet 0 0 (proposedDuty i)).isSome := by
    have eligible := eligibleAfterFence merge 3 i known
    have resolved : s.native.dutyDrain.resolve s.fleet 0 0 (proposedDuty i) = some (proposedRecord i) := by
      rcases i with _ | _ | _ | i <;> try omega
      all_goals apply NativeDutyDrain.State.resolveCarry rfl rfl (by intro h; exact h rfl) ?_ eligible
      all_goals
        rintro (⟨row, found, stale⟩ | impossible)
        · have same : ({rootRow with modeEpoch := 1} : Issue) = row := Option.some.inj found
          subst row
          rcases stale with key | closed | ⟨_, stopped, _⟩
          · exact key rfl
          · cases closed
          · cases stopped
        · first | exact impossible | exact impossible rfl
    rw [resolved]; rfl
  have every (duty : NativeDuties.Duty) (known : duty = .work 4 ∨ duty = .work 7 ∨ duty = .parent parentDuty) :
      (s.native.dutyDrain.resolve s.fleet 0 0 duty).isSome := by
    rcases known with rfl | rfl | rfl
    · exact clears 0 (by decide)
    · exact clears 1 (by decide)
    · exact clears 2 (by decide)
  exact ⟨fun duty debt found => every duty (supported duty (.inl ⟨debt, found⟩)),
    fun duty record found => every duty (supported duty (.inr ⟨record, found⟩))⟩

private def finished (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := proposed merge 3
  let event := NativeDrain.Event.finishSwitch 0 1 .a1
  let fleet := NativeDrain.reflect s.fleet 0 {rootRow with modeEpoch := 1} .a1 1
  {s with fleet, native := {s.native with
    drain := (s.native.drain.handoverGrants s.fleet 0 .a1 1).setControl 0 {phase := .active .a1, epoch := 1}
    dutyDrain := Original.afterNativeDutyDrain s 0 fleet event}}

private theorem finishEdge (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (proposed merge 3) .dispatch (.drain (.finishSwitch 0 1 .a1)) (finished merge) :=
  .drain _ rfl (.finishSwitch _ _ 0 {rootRow with modeEpoch := 1} .a2 .a1 1
    rfl (by intro h; cases h) rfl rfl rfl (ordinaryCovered merge))
    (by intro _ h; cases h) (Or.inr (Or.inr (by intro h; cases h)))
    (Or.inr (Or.inr (typedCovered merge)))

private def suffixState (merge : OpaqueMerge.State) (n : Nat) : RuleRunner.State :=
  if n = 0 then parentRecorded merge else
  if n ≤ 6 then ordinary merge (n - 1) else
  if n ≤ 9 then proposed merge (n - 6) else finished merge

private def suffixEvent (n : Nat) : RuleRunner.Event :=
  if n = 0 then .drain (.fence 0 .a1) else
  if n ≤ 5 then .drain (.complete 0 (oldAddress (n - 1))) else
  if n ≤ 8 then .dutyDrain 0 0 (proposedDuty (n - 6)) (proposedRecord (n - 6))
  else .drain (.finishSwitch 0 1 .a1)

private theorem suffixEdge (merge : OpaqueMerge.State) (n : Nat) (before : n < 10) :
    ComposedStep Original (suffixState merge n) {} .dispatch (suffixEvent n) none (suffixState merge (n + 1)) {} := by
  rcases n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | n <;> try omega
  all_goals refine ⟨?_, rfl, .inr (.inl trivial)⟩
  · exact fenceParentEdge merge
  · exact ordinaryEdge merge 0 (by decide)
  · exact ordinaryEdge merge 1 (by decide)
  · exact ordinaryEdge merge 2 (by decide)
  · exact ordinaryEdge merge 3 (by decide)
  · exact ordinaryEdge merge 4 (by decide)
  · exact proposedEdge merge 0 (by decide)
  · exact proposedEdge merge 1 (by decide)
  · exact proposedEdge merge 2 (by decide)
  · exact finishEdge merge

private def frozenPrefix (merge : OpaqueMerge.State) : FairContinuation.Prefix Original 34 where
  state n := if n < 24 then (parentRecordedPrefix merge).state n else suffixState merge (n - 24)
  event n := if n < 24 then (parentRecordedPrefix merge).event n else suffixEvent (n - 24)
  owner n := if n < 24 then (parentRecordedPrefix merge).owner n else .dispatch
  sender _ := {}
  senderEvent _ := none
  valid n atCut := by
    by_cases early : n < 24
    · have same : (if n + 1 < 24 then (parentRecordedPrefix merge).state (n + 1)
          else suffixState merge (n + 1 - 24)) = (parentRecordedPrefix merge).state (n + 1) := by
        split
        · rfl
        · have cut : n + 1 = 24 := by omega
          rw [cut, parentRecordedPrefixEndsAt]
          rfl
      have edge : ComposedStep Original ((parentRecordedPrefix merge).state n) {}
          ((parentRecordedPrefix merge).owner n) ((parentRecordedPrefix merge).event n) none
          ((parentRecordedPrefix merge).state (n + 1)) {} := (parentRecordedPrefix merge).valid n early
      simpa only [early, ite_true, same] using edge
    · have after : ¬ n + 1 < 24 := by omega
      have next : n + 1 - 24 = n - 24 + 1 := by omega
      simpa only [early, after, ite_false, next] using suffixEdge merge (n - 24) (by omega)

private theorem noWorker (merge : OpaqueMerge.State) (id : SessionId) (key : EscalationKey) :
    (world (finished merge)).daemon.attempts id ≠ some ⟨key, .worker, .running⟩ := by
  by_cases same : id = 3
  · subst id; intro h; cases h
  · intro h
    change put (put (fun _ => none) 3 (some (⟨parentDuty.parent, .architect, .pending⟩ : Attempt)))
      3 (some ⟨parentDuty.parent, .architect, .running⟩) id = some ⟨key, .worker, .running⟩ at h
    simp [put, same] at h

private def frozenTail (merge : OpaqueMerge.State) : Runner Original :=
  fixedNativeClockContinuation (finished merge) {} rfl rfl rfl rfl rfl (noWorker merge)

private theorem tailBegins (merge : OpaqueMerge.State) : (frozenTail merge).state 0 = (frozenPrefix merge).state 34 :=
  fixedNativeClockStartsAt (finished merge) {} rfl rfl rfl rfl rfl (noWorker merge)

private def frozenRun (merge : OpaqueMerge.State) : Runner Original :=
  (frozenPrefix merge).join (frozenTail merge) rfl (tailBegins merge) rfl

/-- The booted parent duty at sample 24 is frozen without reparenting the
child. Its proposal is installed by the A1 conclusion at sample 33. -/
theorem frozenParentCarryWitness (merge : OpaqueMerge.State) :
    let r := frozenRun merge
    Boots r ∧ (r.state 0).native.limits = some {} ∧
    IssueFenceAt r 0 0 24 .a2 .a1 ∧ DutyOpen (r.state 24) parentDuty.parent (.parent parentDuty) ∧
    DutyModeDispositionAt r 25 parentDuty.parent (.parent parentDuty) 0 24 ∧
    DutyOpen (r.state 34) parentDuty.parent (.parent parentDuty) ∧
    (r.state 33).native.dutyDrain.dispositions (0, 0, .parent parentDuty) = none := by
  let r := frozenRun merge
  have boot : Boots r := by
    refine ⟨⟨_, _, _, rfl⟩, ⟨.a2, rfl⟩, (by intro _ h; cases h), (by intro _ h; cases h), rfl, rfl⟩
  have fence : IssueFenceAt r 0 0 24 .a2 .a1 := ⟨rfl, rfl, .inl rfl⟩
  have prior : DutyOpen (r.state 24) parentDuty.parent (.parent parentDuty) := recordedParentOpen merge
  have inside (k : Nat) (lo : 24 < k) (hi : k ≤ 33) : IssueDrainPhase (r.state k) 0 .a2 .a1 := by
    obtain ⟨j, rfl⟩ := Nat.exists_eq_add_of_le (show 25 ≤ k by omega)
    rcases j with _ | _ | _ | _ | _ | _ | _ | _ | _ | j <;> first | omega | rfl
  have sameRun (k : Nat) (lo : 24 < k) (hi : k ≤ 33) :
      (world (r.state k)).dispatch.issues 0 = some {rootRow with modeEpoch := 1} := by
    obtain ⟨j, rfl⟩ := Nat.exists_eq_add_of_le (show 25 ≤ k by omega)
    rcases j with _ | _ | _ | _ | _ | _ | _ | _ | _ | j <;> first | omega | rfl
  have unreplaced (k : Nat) (lo : 24 < k) (hi : k ≤ 33) : ¬ IssueReplaced r k parentDuty.parent := by
    rintro ⟨row, found, closed | stopped | changed⟩
    all_goals have equality := Option.some.inj (found.symm.trans (sameRun k lo hi)); subst row
    · cases closed
    · obtain ⟨_, saved, _⟩ := stopped; cases saved
    · exact changed rfl
  have cutover : CutoverConclusion r 33 0 1 .a2 .a1 false :=
    R9.nativeSelectedCutoverRecords r boot 33 0 1 .a2 .a1 false rfl rfl rfl
  let res : Admission.Reservation := ⟨3, parentDuty.parent, ⟨1, 0⟩, .needsGrant⟩
  have installed : CutoverRunAt (r.state 34) parentDuty.parent 1 res :=
    ⟨⟨_, rfl, rfl, rfl⟩, List.mem_cons_self .., rfl⟩
  have current : (timed (r.state 24)).current parentDuty.parent := ⟨_, rfl, rfl, Or.inl rfl⟩
  have carried := frozenParentSettlesFromAlreadyDraining r boot rfl (by decide : 24 < 25)
    (by decide : 25 ≤ 33) fence prior current inside unreplaced (heldParentOpen merge) cutover installed
  have observed : DutyOpen (r.state 34) parentDuty.parent (.parent parentDuty) :=
    ⟨rfl, ⟨rfl, _, _, rfl, rfl, rfl, rfl, Or.inl rfl, (by intro _ h; cases h with
      | tail _ impossible => cases impossible), rfl⟩, ⟨_, rfl⟩, rfl, rfl⟩
  have named : DutyFenceAt r parentDuty.parent.issue 0 24 := ⟨fence.1, fence.2.1, .a1, fence.2.2⟩
  obtain ⟨snapshot, belongs, _, captured⟩ := nativeFenceSnapshotsExactDuty r rfl named current prior
  have snapshots (k : Nat) (lo : 24 < k) (hi : k ≤ 33) :
      (r.state k).native.dutyDrain.snapshots (0, 0, .parent parentDuty) = some snapshot :=
    (typedSnapshotStaysInBoundedDrain r (rfl : (r.state 0).native.limits = some {}) 25 k 0 0 .a2 .a1
      (.parent parentDuty) (by omega) (fun j lower upper => inside j (by omega) (by omega))).trans captured
  refine ⟨boot, rfl, fence, prior, carried, observed, ?_⟩
  exact parentOpenLaterExcludesEarlyFinal r boot (rfl : (r.state 0).native.limits = some {}) fence
    (by decide : 24 < 33) inside snapshots belongs (fun k lo hi => unreplaced k lo (Nat.le_of_lt hi))
    (by decide : 33 ≤ 34) observed

#print axioms frozenParentCarryWitness

end Witness

end Engine.V7.Contracts.Proofs.R9ADelivery

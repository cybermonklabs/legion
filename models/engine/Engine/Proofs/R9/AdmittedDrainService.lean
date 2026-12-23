import Engine.Proofs.R9.WorkingLegacy
import Engine.Proofs.R9.WorkingAdmission
import Engine.Proofs.R9A.ReceiptProgress
import Engine.Proofs.R9ARecovery.ExecutionGrantOrigin
import Engine.Proofs.R9ARecovery.FrozenWorkerCoverage
import Engine.Proofs.R9ARecovery.LegacyCoverage
import Engine.Proofs.R9BDrain.FirstBreak
import Engine.Proofs.R9BSilent.AdmittedParentReady
import Engine.Proofs.R9BSilent.DrainFenceOrigin
import Engine.Proofs.R9BSilent.OrdinaryCoverage
import Engine.Proofs.Outbox.SentDrainCompletion
import Engine.Proofs.Outbox.DrainBirth
import Engine.Proofs.Outbox.GrantStamp
import Engine.Proofs.Ownership.ReservationOrigin

namespace Engine.V7.Contracts.Proofs.R9

open Engine.V6 TimedFleet
open OpaqueModeDrain (Mode)

private theorem firstWithin (P : Nat → Prop) (n bound : Nat) (witness : ∃ m, n ≤ m ∧ m ≤ bound ∧ P m) :
    ∃ m, n ≤ m ∧ m ≤ bound ∧ P m ∧ ∀ j, n ≤ j → j < m → ¬ P j := by
  induction bound with
  | zero =>
    obtain ⟨m, lo, hi, found⟩ := witness
    exact ⟨m, lo, hi, found, fun j lo hi => (by omega : False).elim⟩
  | succ bound earlier =>
    by_cases old : ∃ m, n ≤ m ∧ m ≤ bound ∧ P m
    · obtain ⟨m, lo, hi, found, first⟩ := earlier old
      exact ⟨m, lo, Nat.le_trans hi (Nat.le_succ _), found, first⟩
    · obtain ⟨m, lo, hi, found⟩ := witness
      exact ⟨m, lo, hi, found, fun j lo hi seen => old ⟨j, lo, by omega, seen⟩⟩

private theorem capturedStartEventuallyCompletable (r : Runner Original) (input : InputTrace)
    (boot : Boots r) (causal : CausalInputs r input) (service : Temporal r) {limits : Limits}
    (config : (r.state 0).native.limits = some limits) (start issue id : Nat)
    (effect : OpaqueModeDrain.Effect)
    (queued : ((r.state start).native.drain.rows issue).effects (.start, id) = some effect) :
    ∃ ready ≥ start, ∀ m ≥ ready, ∀ stamp,
      ((r.state m).native.drain.rows issue).receipts (.start, id) = some stamp →
      (r.state m).native.drain.mayCompleteStart (timed (r.state m)) issue effect stamp := by
  classical
  have bound := (Outbox.nativeQueueEpochBound r boot limits config start issue (.start, id) effect queued).1
  have exactId : effect.id = id := congrArg Prod.snd bound.address
  subst id
  by_cases made : ∃ m ≥ start, ∃ stamp,
      ((r.state m).native.drain.rows issue).receipts (.start, effect.id) = some stamp
  · obtain ⟨m, later, stamp, receipt⟩ := made
    have holds := queuedEffectPersists r start issue (.start, effect.id) effect queued
    obtain ⟨ready, after, settled⟩ := Outbox.fairSentDrainReceiptEventuallyCompletable
      r input boot causal service limits config m issue effect stamp receipt (holds m later)
    have stampEpoch := Outbox.receiptReadsQueuedEpoch r boot limits config m issue (.start, effect.id)
      effect stamp (holds m later) receipt
    refine ⟨ready, Nat.le_trans later after, ?_⟩
    intro k past other found
    have otherEpoch := Outbox.receiptReadsQueuedEpoch r boot limits config k issue (.start, effect.id)
      effect other (holds k (by omega)) found
    rw [otherEpoch, ← stampEpoch]
    exact settled k past
  · exact ⟨start, Nat.le_refl _, fun m later stamp receipt => (made ⟨m, later, stamp, receipt⟩).elim⟩

private theorem recordedSlotHeldBefore (r : Runner Original) (source last : Nat)
    (res : Admission.Reservation) (recorded : (fleet (r.state source)).grants res.id = some res)
    (after : source ≤ last) (held : res ∈ (fleet (r.state last)).occupied) :
    ∀ j, source ≤ j → j ≤ last → res ∈ (fleet (r.state j)).occupied := by
  intro j lower upper
  have atJ := (canonicalRequestsPersist r source).1 res.id res recorded j lower
  obtain ⟨d, rfl⟩ := Nat.exists_eq_add_of_le upper
  clear after upper lower
  induction d with
  | zero => exact held
  | succ d prior =>
    rw [← Nat.add_assoc] at held
    have before : res ∈ (fleet (r.state (j+d))).occupied := by
      have atCut := (canonicalRequestsPersist r j).1 res.id res atJ (j+d) (Nat.le_add_right ..)
      cases Outbox.slotChangeAt r (j+d) with
      | unchanged same _ _ | answer _ _ _ _ _ same _ _ _ =>
        rwa [same] at held
      | release _ _ _ filtered _ _ =>
        rw [filtered] at held
        exact (List.mem_filter.mp held).1
      | reserve new _ _ _ _ _ _ fresh occupied _ _ =>
        rw [occupied] at held
        rcases List.mem_cons.mp held with same | priorHeld
        · subst new
          cases fresh.symm.trans atCut
        · exact priorHeld
    exact prior before

private theorem grantAnswerCaptures {label : RuleRunner.Event} {id : Nat}
    (seen : timedEvent label = some (.base (.admission (.reply id)))) :
    label.capturedFleet = some (.base (.admission (.reply id))) := by
  cases label <;> try solve | exact seen | contradiction
  case dutyInput duty attempt => cases duty <;> cases seen
  case duties event =>
    cases event <;> try cases seen
    cases ‹NativeDuties.Duty› <;> cases seen

private theorem committedGrantCannotFirstAppearInDrain (r : Runner Original) {limits : Limits}
    (config : (r.state 0).native.limits = some limits) (n : Nat)
    (res : Admission.Reservation) (grant : V3.Grant) (old target : Mode)
    (phase : IssueDrainPhase (r.state n) res.key.issue old target)
    (canonical : (fleet (r.state n)).grants res.id = some res)
    (blank : (fleet (r.state n)).grantReplies res.id = none)
    (commits : (fleet (r.state (n+1))).grantReplies res.id = some (.committed grant))
    (row : Issue) (found : (world (r.state n)).dispatch.issues res.key.issue = some row) : False := by
  have observed := (grantReplyHasExactHandler r n res.id res canonical blank
    (by rw [commits]; intro bad; cases bad)).1
  have tag := grantAnswerCaptures observed
  have move := r.nativeStepAt n (r.event n) rfl (by intro _ bogus; rw [bogus] at tag; cases tag)
  have original : RuleRunner.Step Original (r.state n) (r.owner n) (r.event n) (r.state (n+1)) :=
    by simpa only [Runner.policy, ite_self] using move
  have enabled : (r.state n).native.limits.isSome = true := by
    rw [r.configurationIsImmutable, config]
    rfl
  let addr : NativeDrain.Addr := (.admissionGrant row.modeEpoch, res.id)
  have captures : NativeDrain.captureCommit (timed (r.state n)) (timed (r.state (n+1)))
      (.base (.admission (.reply res.id))) res.key.issue addr = true := by
    change (decide (res.id = res.id ∧ (fleet (r.state n)).grantReplies res.id = none) &&
      (match (fleet (r.state (n+1))).grantReplies res.id with | some (.committed _) => true | _ => false) &&
      ((fleet (r.state n)).grants res.id).any (fun s => decide (s.key.issue = res.key.issue)) &&
      ((world (r.state n)).dispatch.issues res.key.issue).any (fun x => decide (x.modeEpoch = row.modeEpoch))) = true
    simp [blank, commits, canonical, found]
  obtain ⟨known, missing⟩ := (original.captureEdge enabled tag).1.2.2 res.key.issue addr captures
  cases saved : ((r.state n).native.drain.rows res.key.issue).effects addr with
  | none => exact Ownership.noControlNoDraining (r.state n) res.key.issue (missing saved) old target phase
  | some effect =>
    obtain ⟨x, seen, stamp, _⟩ := known effect saved
    have active := (stamp.resolve_right (by intro bad; cases bad.1)).2.1
    cases phase.symm.trans active

private theorem admittedSlotStaysBackThroughDrain (r : Runner Original) {limits : Limits}
    (config : (r.state 0).native.limits = some limits) (start n : Nat) (res : Admission.Reservation)
    (after : start ≤ n) (recorded : (fleet (r.state start)).grants res.id = some res)
    (held : res ∈ (fleet (r.state n)).occupied)
    (paid : res.route = .alreadyWorking ∨ ∃ grant, (fleet (r.state n)).grantReplies res.id = some (.committed grant))
    (old target : Mode) (phase : ∀ m, start ≤ m → m ≤ n → IssueDrainPhase (r.state m) res.key.issue old target)
    (rows : ∀ m, start ≤ m → m ≤ n → ∃ row, (world (r.state m)).dispatch.issues res.key.issue = some row) :
    ∀ m, start ≤ m → m ≤ n → res ∈ (fleet (r.state m)).occupied ∧
      (res.route = .alreadyWorking ∨ ∃ grant, (fleet (r.state m)).grantReplies res.id = some (.committed grant)) := by
  have heldAt := recordedSlotHeldBefore r start n res recorded after held
  have paidAt : res.route = .alreadyWorking ∨
      ∃ grant, (fleet (r.state start)).grantReplies res.id = some (.committed grant) := by
    rcases paid with route | ⟨grant, reply⟩
    · exact Or.inl route
    · right
      refine ⟨grant, ?_⟩
      obtain ⟨m, later, noLater, written, first⟩ := firstWithin
        (fun k => (fleet (r.state k)).grantReplies res.id = some (.committed grant)) start n
        ⟨n, after, Nat.le_refl _, reply⟩
      by_cases atStart : m = start
      · subst m
        exact written
      · let j := m - 1
        have next : j+1 = m := by omega
        have before : start ≤ j := by omega
        have within : j ≤ n := by omega
        have savedAt := (canonicalRequestsPersist r start).1 res.id res recorded j before
        have blank : (fleet (r.state j)).grantReplies res.id = none := by
          cases seen : (fleet (r.state j)).grantReplies res.id with
          | none => rfl
          | some newer =>
            have sticks := Outbox.grantReplyPersists r j res.id newer seen m (by omega)
            exact (first j before (by omega) (seen.trans (sticks.symm.trans written))).elim
        obtain ⟨row, found⟩ := rows j before within
        exact (committedGrantCannotFirstAppearInDrain r config j res grant old target (phase j before within)
          savedAt blank (by rwa [next]) row found).elim
  intro m later within
  refine ⟨heldAt m later within, ?_⟩
  rcases paidAt with route | ⟨grant, written⟩
  · exact Or.inl route
  · exact Or.inr ⟨grant, Outbox.grantReplyPersists r start res.id (.committed grant) written m later⟩


private theorem currentBetween (r : Runner Original) (key : EscalationKey) (start finish : Nat)
    (first : (timed (r.state start)).current key) (last : (timed (r.state finish)).current key) :
    ∀ j, start ≤ j → j ≤ finish → (timed (r.state j)).current key := by
  intro j later through
  obtain ⟨d, rfl⟩ := Nat.exists_eq_add_of_le later
  clear later
  induction d with
  | zero => exact first
  | succ d prior =>
    rcases currentOrLaterRunEpoch r (start+d) key (prior (by omega)) with live | ⟨row, known, newer⟩
    · exact live
    · obtain ⟨next, found, grew⟩ :=
        Outbox.issueRunEpochAdvances r (start+d+1) key.issue row known finish (by omega)
      obtain ⟨actual, stored, same, _⟩ := last
      have eq := Option.some.inj (found.symm.trans stored)
      subst actual
      have stamp := congrArg EscalationKey.epoch same
      change key.epoch = next.row.basis.epoch at stamp
      change key.epoch < row.row.basis.epoch at newer
      omega

private theorem fenceExcludesGrantAnswer {r : Runner Original} {fence issue id : Nat} {target : Mode}
    (fenced : Outbox.FenceLabel (r.state fence) (r.event fence) issue target)
    (answer : Seen r fence (.base (.admission (.reply id)))) : False := by
  have captured := grantAnswerCaptures answer
  rcases fenced with native | ⟨_, attached⟩
  · rw [native] at captured
    cases captured
  · rw [attached] at captured
    cases captured

private theorem survivingAdmittedDrainCovered (r : Runner Original) (input : InputTrace)
    (boot : Boots r) (causal : CausalInputs r input) (service : Temporal r)
    (limits : Limits) (config : ∀ j, (r.state j).native.limits = some limits)
    (n fence epoch : Nat) (res : Admission.Reservation) (old target : Mode)
    (before : fence < n) (fenced : IssueFenceAt r res.key.issue epoch fence old target)
    (past : ∀ j, fence < j → j ≤ n → IssueDrainPhase (r.state j) res.key.issue old target ∧
      ((r.state j).native.drain.ledger (timed (r.state j)) res.key.issue).epoch = epoch+1)
    (held : res ∈ (fleet (r.state n)).occupied)
    (paid : res.route = .alreadyWorking ∨ ∃ grant, (fleet (r.state n)).grantReplies res.id = some (.committed grant))
    (still : ∀ j ≥ n, (timed (r.state j)).current res.key)
    (pastExit : ∀ j, fence < j → j < n → ¬ Outbox.DrainExitLabel (r.state j) (r.event j) res.key.issue)
    (futureExit : ∀ j ≥ n, ¬ Outbox.DrainExitLabel (r.state j) (r.event j) res.key.issue) :
    ∃ k ≥ n, ∀ j ≥ k,
      (r.state j).native.drain.coveredAtSwitch (timed (r.state j)) res.key.issue (epoch+1+1) ∧
      (r.state j).native.dutyDrain.covered (timed (r.state j)) res.key.issue old epoch := by
  obtain ⟨source, allocatedBefore, initial, reserve, blank, stored, found⟩ :=
    Ownership.reservationOrigin r boot n res.id res (Outbox.heldReservationHasCanonicalGrant r boot n res held)
  obtain ⟨_, _, opened⟩ := Outbox.reserveOpensGrantWindow r boot limits (config 0) source res.key.issue
    res.id initial res reserve found blank stored rfl
  have sourceBefore : source+1 ≤ fence := by
    apply Classical.byContradiction
    intro late
    exact OpaqueModeDrain.Phase.noConfusion (opened.active.symm.trans (past (source+1) (by omega) (by omega)).1)
  have known (j : Nat) (later : fence ≤ j) : ∃ row, (world (r.state j)).dispatch.issues res.key.issue = some row := by
    obtain ⟨row, seen, _⟩ := issueModeEpochNeverBackwards r limits (config 0) source res.key.issue initial found j (by omega)
    exact ⟨row, seen⟩
  have mode (j : Nat) (later : fence ≤ j) : (r.state j).keepsMode (timed (r.state j)) := by
    obtain ⟨row, seen⟩ := known j later
    exact R9A.existingIssueKeepsMode r boot j res.key.issue row seen
  have slot := admittedSlotStaysBackThroughDrain r (config 0) (fence+1) n res (by omega)
    ((canonicalRequestsPersist r (source+1)).1 res.id res stored (fence+1) (by omega)) held paid old target
    (fun j later within => (past j (by omega) within).1) (fun j later _ => known j (by omega))
  obtain ⟨atFence, paidAtFence⟩ := slot (fence+1) (Nat.le_refl _) (by omega)
  have activeBefore : ∃ j ≤ fence, (timed (r.state j)).current res.key := by
    rcases admittedReservationActiveOrigin r boot (fence+1) res atFence paidAtFence with
      ⟨_, j, earlier, row, _, seen, eq, _, active⟩ | ⟨j, earlier, _, label, _, _, _, active⟩
    · exact ⟨j, by omega, row, seen, eq, active⟩
    · have strict : j < fence := by
        apply Classical.byContradiction
        intro late
        have eq : j = fence := by omega
        subst j
        exact fenceExcludesGrantAnswer fenced.2.2 label
      exact ⟨j+1, by omega, active⟩
  have live (j : Nat) (later : fence ≤ j) : (timed (r.state j)).current res.key := by
    by_cases h : n ≤ j
    · exact still j h
    · obtain ⟨i, earlier, active⟩ := activeBefore
      exact currentBetween r res.key i n active (still n (Nat.le_refl _)) j (by omega) (by omega)
  obtain ⟨row, seen, rowKey, _⟩ := live fence (Nat.le_refl _)
  have heldFence := recordedSlotHeldBefore r (source+1) n res stored (by omega) held fence sourceBefore (by omega)
  obtain ⟨rowMode, rowEpoch⟩ := heldReservationActiveModeAligned r boot (config 0) fence res heldFence row old seen fenced.1
  have exactEpoch : row.modeEpoch = epoch := rowEpoch.symm.trans fenced.2.1
  have active : R9ARecovery.ActiveStampWindow (r.state fence) res.key.issue epoch old :=
    ⟨fenced.1, fenced.2.1, row, seen, exactEpoch, rowMode⟩
  have notExit (j : Nat) (later : fence+1 ≤ j) : ¬ Outbox.DrainExitLabel (r.state j) (r.event j) res.key.issue := by
    by_cases h : n ≤ j
    · exact futureExit j h
    · exact pastExit j (by omega) (by omega)
  have initially := past (fence+1) (by omega) (by omega)
  have phase := Outbox.keepsDrainingUntilConclusion r limits (config 0) (fence+1) res.key.issue (epoch+1) old target
    initially.1 initially.2 notExit
  obtain ⟨nextRow, nextFound, nextEpoch⟩ := Outbox.drainingUsesDispatchEpoch r boot limits (config 0)
    (fence+1) res.key.issue (epoch+1) ⟨⟨old, target, initially.1⟩, initially.2⟩
  have started : R9ARecovery.StartsExactFence r fence res.key.issue epoch old target :=
    ⟨fenced.2.2, initially.1, initially.2, nextRow, nextFound, nextEpoch⟩
  have slots (j : Nat) (later : fence+1 ≤ j) : (fleet (r.state j)).hasAdmittedSlot res.key := by
    by_cases beforeSample : j ≤ n
    · obtain ⟨occ, payment⟩ := slot j later beforeSample
      exact ⟨res, occ, rfl, payment⟩
    · obtain ⟨d, eq⟩ := Nat.exists_eq_add_of_le (show n ≤ j by omega)
      subst j
      clear beforeSample later
      have stays (d : Nat) : res ∈ (fleet (r.state (n+d))).occupied ∧
          (res.route = .alreadyWorking ∨ ∃ grant, (fleet (r.state (n+d))).grantReplies res.id = some (.committed grant)) := by
        induction d with
        | zero => exact ⟨held, paid⟩
        | succ d prior =>
          exact currentAdmittedReservationStays r boot (n+d) res.key res (still _ (by omega)) rfl prior.1 prior.2
      exact ⟨res, (stays d).1, rfl, (stays d).2⟩
  have workers := R9ARecovery.admittedFenceFrozenWorkersAreCovered r input boot
    service.2.1 limits (config 0) fence epoch res.key old target active started live phase (fun j later => mode j (by omega)) notExit
  obtain ⟨ordinary, _, ordinaryProof⟩ := R9BSilent.admittedDrainGetsOrdinaryCoverage r boot service.2.1 service.1
    limits config fence (epoch+1) res.key old target fenced.2.2
    (fun other otherSeen => by rw [← Option.some.inj (seen.symm.trans otherSeen), exactEpoch])
    phase slots notExit (fun j later => mode j (by omega))
    (fun id effect queued => by
      obtain ⟨k, later, complete⟩ := capturedStartEventuallyCompletable r input boot causal service (config 0) fence res.key.issue id effect queued
      exact ⟨max k (fence+1), Nat.le_max_right .., fun j later => complete j (Nat.le_trans (Nat.le_max_left ..) later)⟩)
    (fun id effect queued => R9ARecovery.executionGrantEventuallyClearsPending r input boot causal service limits (config 0)
      fence res.key.issue id (by rw [queued]; intro bad; cases bad)) workers
  have typed : ∃ k ≥ fence+1, ∀ j ≥ k,
      (r.state j).native.dutyDrain.covered (timed (r.state j)) res.key.issue old epoch := by
    cases old with
    | a1 =>
      exact ⟨fence+1, Nat.le_refl _, fun j later => R9ARecovery.survivingLegacyFenceHasTypedCoverage
        r boot limits (config 0) fence j epoch res.key target later active started live (fun k after _ => notExit k after)⟩
    | a2 =>
      obtain ⟨selectedOld, was, different⟩ :=
        R9ARecovery.selectedFenceRequiresDifferentActive r fence res.key.issue target (config fence) fenced.2.2
      have eq := OpaqueModeDrain.Phase.active.inj (was.symm.trans fenced.1)
      subst selectedOld
      cases target with
      | a2 => exact (different rfl).elim
      | a1 =>
        exact R9BSilent.survivingA2DrainEventuallyCoversTyped r boot service.2.1 limits config fence res.key.issue epoch row
          seen exactEpoch fenced.1 fenced.2.1 fenced.2.2 phase
          (fun j later => rowKey ▸ live j (by omega)) (fun j later => mode j (by omega))
  obtain ⟨k, _, typedProof⟩ := typed
  exact ⟨max n (max ordinary k), Nat.le_max_left .., fun j later =>
    ⟨ordinaryProof j (by omega), typedProof j (by omega)⟩⟩


/-- The shared R9B drain service: the real fence either installs on this
admitted run or a terminal writer retires it and the daemon releases its reservation. -/
theorem admittedDrainService (r : Runner Original) (input : InputTrace) (boot : Boots r)
    (causal : CausalInputs r input) (service : Temporal r) :
    ∀ n key, (timed (r.state n)).current key → (fleet (r.state n)).hasAdmittedSlot key →
      ∀ old target, IssueDrainPhase (r.state n) key.issue old target → CutoverOwed r n key := by
  intro n key current admitted old target phase
  have initial : (r.state 0).native.limits = some input.limits := by
    obtain ⟨_, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, configured⟩ := causal.1
    exact configured
  have config (j : Nat) : (r.state j).native.limits = some input.limits :=
    (r.configurationIsImmutable j).trans initial
  obtain ⟨res, held, rfl, payment⟩ := admitted
  obtain ⟨fence, before, epoch, fenced, past, pastExit⟩ :=
    R9BSilent.bootedDrainHasExactFenceOrigin r boot input.limits config n res.key.issue old target phase
  have stamped := (past n before (Nat.le_refl _)).2
  apply R9BDrain.coveredAdmittedDrainOwesCutover r input boot causal service input.limits config
    n (epoch+1) res.key res old target current held rfl payment phase stamped
  intro stays noExit
  simpa only [Nat.add_sub_cancel] using
    survivingAdmittedDrainCovered r input boot causal service input.limits config n fence epoch res old target
      before fenced past held payment stays pastExit noExit

#print axioms admittedDrainService
end Engine.V7.Contracts.Proofs.R9


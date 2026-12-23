import Engine.Proofs.R9.AdmittedTerminalOrigin
import Engine.Proofs.R9.WorkingLegacy
import Engine.Proofs.R9.TerminalMarkerAge
import Engine.Proofs.R9BSilent.DrainSlot
import Engine.Proofs.R9BSilent.ConclusionSlot
import Engine.Proofs.Outbox.SentDrainCompletion
import Engine.Proofs.Outbox.DrainBirth
import Engine.Proofs.Outbox.GrantStamp
import Engine.Proofs.Ownership.ReservationOrigin

namespace Engine.V7.Contracts.Proofs.R9

open Engine.V6 TimedFleet
open OpaqueModeDrain (Mode)

private def DrainOrRunExit (r : Runner Original) (m : Nat) (key : EscalationKey) : Prop :=
  Outbox.DrainExitLabel (r.state m) (r.event m) key.issue ∨ IssueReplaced r (m + 1) key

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

/-- Once this exact drain or run has an actual exit, choose its first
edge. The slot and generation do not change before that edge. A selected
finish or abort installs the same reservation on the same run. For a
terminal edge, use its exact release and disposition service. -/
theorem admittedDrainOfActualExit (r : Runner Original) (boot : Boots r) {limits : Limits}
    (config : (r.state 0).native.limits = some limits) (n : Nat) (key : EscalationKey)
    (old target : Mode) (current : (timed (r.state n)).current key)
    (admitted : (fleet (r.state n)).hasAdmittedSlot key)
    (phase : IssueDrainPhase (r.state n) key.issue old target)
    (exit : ∃ m ≥ n, Outbox.DrainExitLabel (r.state m) (r.event m) key.issue ∨ IssueReplaced r (m + 1) key)
    (terminal : ∀ m ≥ n, ∀ res epoch,
      (∀ j, n ≤ j → j ≤ m → CutoverRunAt (r.state j) key epoch res ∧ IssueDrainPhase (r.state j) key.issue old target ∧
        ((r.state j).native.drain.ledger (timed (r.state j)) key.issue).epoch = epoch) →
      IssueReplaced r (m + 1) key → CutoverTerminalExit r m key epoch res) :
    CutoverOwed r n key := by
  obtain ⟨bound, after, found⟩ := exit
  obtain ⟨m, later, _, chosen, first⟩ := firstWithin (fun j => DrainOrRunExit r j key) n bound
    ⟨bound, after, Nat.le_refl _, found⟩
  let epoch := ((r.state n).native.drain.ledger (timed (r.state n)) key.issue).epoch
  have keepsKey (j : Nat) (lo : n ≤ j) (hi : j ≤ m) : ¬ IssueReplaced r j key := by
    by_cases same : j = n
    · subst j
      exact currentRunIsNotReplaced r boot n key current
    · intro replaced
      have pred : j = (j - 1) + 1 := by omega
      exact first (j - 1) (by omega) (by omega) (Or.inr (pred ▸ replaced))
  have noEarlier (j : Nat) (lo : n ≤ j) (hi : j < m) : ¬ Outbox.DrainExitLabel (r.state j) (r.event j) key.issue :=
    fun selected => first j lo hi (Or.inl selected)
  obtain ⟨res, held, belongs, paid⟩ := admitted
  have interval (j : Nat) (lo : n ≤ j) (hi : j ≤ m) :=
    R9BSilent.admittedSlotStaysThroughDrain r boot n m key epoch old target res limits config current held belongs paid
      phase rfl keepsKey noEarlier j lo hi
  have through (j : Nat) (lo : n ≤ j) (hi : j ≤ m) :
      CutoverRunAt (r.state j) key epoch res ∧ IssueDrainPhase (r.state j) key.issue old target ∧
        ((r.state j).native.drain.ledger (timed (r.state j)) key.issue).epoch = epoch :=
    ⟨(interval j lo hi).1, (interval j lo hi).2.1, (interval j lo hi).2.2.1⟩
  obtain ⟨row, stored, matchesKey, stamp⟩ := (interval n (Nat.le_refl _) later).1.1
  refine ⟨row, old, target, res, stored, matchesKey, held, belongs, phase, stamp.symm, m, later, ?_, ?_⟩
  · simpa only [stamp] using through
  · rcases chosen with concluded | replaced
    · obtain ⟨generation, label⟩ := exitConcludes concluded
      obtain ⟨oldEpoch, owner, next, abort, edge, _⟩ := actualConclusion r boot config m key.issue generation label
      obtain ⟨sameOld, sameTarget⟩ := OpaqueModeDrain.Phase.draining.inj
        (edge.2.2.1.symm.trans (interval m later (Nat.le_refl _)).2.1)
      subst owner next
      have oldEq : oldEpoch = epoch := edge.2.2.2.1.symm.trans (interval m later (Nat.le_refl _)).2.2.1
      subst oldEpoch
      have kept := R9BSilent.cutoverKeepsRunAndReservation r m epoch key res old target abort
        (interval m later (Nat.le_refl _)).1 edge
      exact Or.inl ⟨abort, by simpa only [stamp] using edge, by simpa only [stamp] using kept⟩
    · exact Or.inr (by simpa only [stamp] using terminal m later res epoch through replaced)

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

private theorem survivingDrainHasExactFence (r : Runner Original) (boot : Boots r) {limits : Limits}
    (config : (r.state 0).native.limits = some limits) (n : Nat) (res : Admission.Reservation)
    (held : res ∈ (fleet (r.state n)).occupied) (old target : Mode)
    (phase : IssueDrainPhase (r.state n) res.key.issue old target)
    (noExit : ∀ j ≥ n, ¬ Outbox.DrainExitLabel (r.state j) (r.event j) res.key.issue) :
    ∃ fence < n, ∃ row,
      (world (r.state fence)).dispatch.issues res.key.issue = some row ∧
      (fleet (r.state fence)).grants res.id = some res ∧
      ((r.state fence).native.drain.ledger (timed (r.state fence)) res.key.issue).phase = .active old ∧
      Outbox.FenceLabel (r.state fence) (r.event fence) res.key.issue target ∧
      (∀ j ≥ fence+1, ¬ Outbox.DrainExitLabel (r.state j) (r.event j) res.key.issue) ∧
      ∀ j ≥ fence+1,
        IssueDrainPhase (r.state j) res.key.issue old target ∧
        ((r.state j).native.drain.ledger (timed (r.state j)) res.key.issue).epoch = row.modeEpoch+1 ∧
        ∃ visible, (world (r.state j)).dispatch.issues res.key.issue = some visible ∧
          visible.modeEpoch = row.modeEpoch+1 := by
  obtain ⟨source, before, initial, reserve, blank, stored, found⟩ :=
    Ownership.reservationOrigin r boot n res.id res (Outbox.heldReservationHasCanonicalGrant r boot n res held)
  obtain ⟨_, _, active⟩ := Outbox.reserveOpensGrantWindow r boot limits config source res.key.issue
    res.id initial res reserve found blank stored rfl
  have seen (j : Nat) (later : source+1 ≤ j) : ∃ row, (world (r.state j)).dispatch.issues res.key.issue = some row := by
    obtain ⟨row, stored, _⟩ := issueModeEpochNeverBackwards r limits config source res.key.issue
      initial found j (by omega)
    exact ⟨row, stored⟩
  obtain ⟨fence, lower, upper, sourceMode, dest, epoch, label, forever, window⟩ :=
    Outbox.lastFenceBeforePermanentDrain r limits config (source+1) n res.key.issue before
      (fun j later _ => seen j later) ⟨_, active.active⟩ ⟨old, target, phase⟩ noExit
  obtain ⟨sameOld, sameTarget⟩ := OpaqueModeDrain.Phase.draining.inj ((window n (by omega)).1.symm.trans phase)
  subst sourceMode
  subst dest
  obtain ⟨row, atFence⟩ := seen fence lower
  have atNext := window (fence+1) (Nat.le_refl _)
  have cfg := (r.configurationIsImmutable fence).trans config
  have epochEq := atNext.2.1.symm.trans (Outbox.fenceAdvancesExactEpoch r fence res.key.issue target cfg label row atFence)
  refine ⟨fence, upper, row, atFence, (canonicalRequestsPersist r (source+1)).1 res.id res stored fence lower,
    Outbox.fenceUsesExactOldMode r fence res.key.issue old target cfg label atNext.1, label, forever, ?_⟩
  simpa only [epochEq] using window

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
      | reserve new _ _ _ _ _ fresh occupied _ _ =>
        rw [occupied] at held
        rcases List.mem_cons.mp held with same | priorHeld
        · subst new
          cases fresh.symm.trans atCut
        · exact priorHeld
    exact prior before

private theorem grantAnswerCaptures {label : RuleRunner.Event} {id : Nat}
    (seen : timedEvent label = some (.base (.admission (.reply id)))) :
    label.capturedFleet = some (.base (.admission (.reply id))) := by
  cases label <;> first | exact seen | contradiction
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
    ∀ m, start ≤ m → m ≤ n → (fleet (r.state m)).hasAdmittedSlot res.key := by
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
  refine ⟨res, heldAt m later within, rfl, ?_⟩
  rcases paidAt with route | ⟨grant, written⟩
  · exact Or.inl route
  · exact Or.inr ⟨grant, Outbox.grantReplyPersists r start res.id (.committed grant) written m later⟩

#print axioms admittedDrainOfActualExit

end Engine.V7.Contracts.Proofs.R9

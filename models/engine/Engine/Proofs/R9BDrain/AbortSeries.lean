import Engine.Proofs.R9BDrain.SilentRecovery
import Engine.Proofs.R9BDrain.FinalAbortRecovery
import Engine.Proofs.R9BDrain.IdleLaunch

namespace Engine.V7.Contracts.Proofs.R9BDrain

open Engine.V6 TimedFleet
open OpaqueModeDrain (Mode)

/-- Service for a surviving admitted native fence, with no callbacks for
terminal accounting, reader ownership, or restoration. -/
def SurvivingFenceCoverage (r : Runner Original) : Prop :=
  ∀ fence old : Nat, ∀ key : EscalationKey, ∀ res : Admission.Reservation, ∀ target : Mode,
    IssueFenceAt r key.issue old fence .a2 target →
    (timed (r.state fence)).current key → res ∈ (fleet (r.state fence)).occupied → res.key = key →
    (res.route = .alreadyWorking ∨ ∃ grant, (fleet (r.state fence)).grantReplies res.id = some (.committed grant)) →
    (∀ j ≥ fence+1, (timed (r.state j)).current key) →
    (∀ j ≥ fence+1, ¬ Outbox.DrainExitLabel (r.state j) (r.event j) key.issue) →
    ∃ k ≥ fence+1, ∀ j ≥ k,
      (r.state j).native.drain.coveredAtSwitch (timed (r.state j)) key.issue (old+2) ∧
      (r.state j).native.dutyDrain.covered (timed (r.state j)) key.issue .a2 old

private theorem silentCutoverMovesEarlier {r : Runner Original} {n m : Nat} {key : EscalationKey} {id : Nat} {owed : OwedRecord}
    (earlier : n ≤ m) (done : SilentDutyCutover r m key id owed) : SilentDutyCutover r n key id owed := by
  obtain ⟨fence, after, other⟩ := done
  exact ⟨fence, Nat.le_trans earlier after, other⟩

theorem silentNativeFenceRecovers (r : Runner Original) (input : InputTrace) (boot : Boots r)
    (service : Temporal r) (limits : Limits) (config : ∀ k, (r.state k).native.limits = some limits)
    (coverage : SurvivingFenceCoverage r)
    (origin old id : Nat) (owed : OwedRecord) (target : Mode)
    (fence : IssueFenceAt r owed.key.issue old origin .a2 target)
    (current : (timed (r.state origin)).current owed.key) (admitted : (fleet (r.state origin)).hasAdmittedSlot owed.key)
    (stored : (world (r.state origin)).dispatch.obligations id = some owed)
    (survives : ∀ k ≥ origin, ¬ IssueReplaced r k owed.key ∧ (world (r.state k)).dispatch.decided id = none ∧
      ¬ (world (r.state k)).openPersonWait owed.key) :
    SilentDutyCutover r origin owed.key id owed := by
  have currentAt (j : Nat) (after : origin ≤ j) : (timed (r.state j)).current owed.key := by
    obtain ⟨d, rfl⟩ := Nat.exists_eq_add_of_le after
    clear after
    induction d with
    | zero => exact current
    | succ d prior =>
      rcases R9.currentOrLaterRunEpoch r (origin+d) owed.key prior with live | ⟨row, found, newer⟩
      · exact live
      · exact ((survives (origin+d+1) (by omega)).1 ⟨row, found, Or.inr (Or.inr
          (fun eq => by rw [← eq] at newer; omega))⟩).elim
  obtain ⟨res, held, belongs, paid⟩ := admitted
  have slotAt (j : Nat) (after : origin ≤ j) : res ∈ (fleet (r.state j)).occupied ∧
      (res.route = .alreadyWorking ∨ ∃ grant, (fleet (r.state j)).grantReplies res.id = some (.committed grant)) := by
    obtain ⟨d, rfl⟩ := Nat.exists_eq_add_of_le after
    clear after
    induction d with
    | zero => exact ⟨held, paid⟩
    | succ d prior =>
      exact R9.currentAdmittedReservationStays r boot (origin+d) owed.key res (currentAt (origin+d) (by omega))
        belongs prior.1 prior.2
  have storedAt (j : Nat) (after : origin ≤ j) : (world (r.state j)).dispatch.obligations id = some owed :=
    (R9.recordedWakeRowsPersist r origin j after).2.2 id owed stored
  have resolveFence (f old : Nat) (after : origin ≤ f) (target : Mode)
      (fenced : IssueFenceAt r owed.key.issue old f .a2 target) :=
    let owns := slotAt f after
    silentCutoverUnlessRestoredReader r input boot service limits config f old id owed res target fenced
      (currentAt f after) owns.1 belongs owns.2 (storedAt f after) (fun j past => survives j (Nat.le_trans after past))
      (coverage f old owed.key res target fenced (currentAt f after) owns.1 belongs owns.2)
  classical
  apply Classical.byContradiction
  intro noRecovery
  rcases resolveFence origin old (Nat.le_refl _) target fence with done | ⟨first, _, _, reader, stamp, ticket, reads, saved,
      ticketKey, ticketRole, queued, stale⟩
  · exact noRecovery done
  have next (a : WorkAbortFrame r origin id owed res) (notBefore : first.atAbort ≤ a.atAbort)
      (continuing : ∀ j, first.atAbort < j → j ≤ a.atAbort+1 → (world (r.state j)).currentArchitect owed.key reader) :
      ∃ b : WorkAbortFrame r origin id owed res, a.atAbort < b.atAbort ∧
        ∀ j, first.atAbort < j → j ≤ b.atAbort+1 → (world (r.state j)).currentArchitect owed.key reader := by
    let generation := a.old+2
    have afterOrigin : origin ≤ a.atAbort := Nat.le_trans a.lower (Nat.le_of_lt a.later)
    have owner := R9BSilent.actualAbortRestoresNativeOwnership r a.atAbort (a.old+1) owed.key .a1 limits
      (config a.atAbort) (currentAt a.atAbort afterOrigin) a.selected
    have era : ((r.state (a.atAbort+1)).native.drain.ledger (timed (r.state (a.atAbort+1))) owed.key.issue).epoch = generation :=
      a.selected.2.2.2.2.2.2.1
    have startTicket := R9A.startTicketPersists r (first.atAbort+1) reader ticket saved (a.atAbort+1) (by omega)
    have startStamp := R9.queuedEffectPersists r (first.atAbort+1) owed.key.issue (.start, reader) _ queued (a.atAbort+1) (by omega)
    have stampBound : stamp < generation := by
      by_cases same : first.atAbort = a.atAbort
      · have firstEra := first.selected.2.2.2.2.2.2.1
        rw [same] at firstEra
        exact (firstEra.symm.trans era) ▸ stale
      · have exactStart := R9.queuedEffectPersists r (first.atAbort+1) owed.key.issue (.start, reader) _
          queued a.atAbort (by omega)
        obtain ⟨_, x, found, upper⟩ := Outbox.nativeQueueEpochBound r boot limits (config 0) a.atAbort owed.key.issue
          (.start, reader) _ exactStart
        obtain ⟨⟨row, known, _, exactMode⟩, _, _⟩ := (a.window a.atAbort a.later (Nat.le_refl _)).1
        have equal := Option.some.inj (found.symm.trans known)
        subst x
        change stamp ≤ row.modeEpoch at upper
        dsimp [generation]
        omega
    let Onward (k : Nat) := ∃ target, IssueFenceAt r owed.key.issue generation k .a2 target
    by_cases more : ∃ k > a.atAbort, Onward k
    · obtain ⟨upper, ordered, witness⟩ := more
      obtain ⟨f, after, _, ⟨target, fenced⟩, firstFence⟩ := R9BSilent.firstWitness Onward (a.atAbort+1) upper
        ⟨upper, ordered, Nat.le_refl _, witness⟩
      have activeWindow (j : Nat) (later : a.atAbort < j) (before : j ≤ f) :=
        R9ADelivery.nativeOwnerThroughFenceFreeInterval r (config 0) (a.atAbort+1) j owed.key (by omega) owner
          (fun k lo _ => currentAt k (by omega))
          (fun k lo hi next tagged => firstFence k lo (Nat.lt_of_lt_of_le hi before) ⟨next, era ▸ tagged⟩)
      rcases resolveFence f generation (by omega) target fenced with done | ⟨b, sameFence, sameOld, other, _, _, live, _, _, _, _, _⟩
      · exact (noRecovery (silentCutoverMovesEarlier (by omega) done)).elim
      · have bLater : f < b.atAbort := by simpa only [sameFence] using b.later
        let c : WorkAbortFrame r origin id owed res := { b with lower := by rw [sameFence]; omega }
        have liveAtEnd : LiveOrReplacing (world (r.state (b.atAbort+1))) owed.key :=
          ⟨other, ⟨owed.key, .architect, .running⟩, live.2, rfl, rfl, Or.inl rfl⟩
        have noLoss : ∀ j, a.atAbort < j → j ≤ b.atAbort+1 → (world (r.state j)).currentArchitect owed.key reader := by
          intro j past before
          apply Classical.byContradiction
          intro lost
          obtain ⟨gone, lower, through, absent, firstLoss⟩ := R9BSilent.firstWitness
            (fun k => ¬ (world (r.state k)).currentArchitect owed.key reader) (a.atAbort+1) j
            ⟨j, past, Nat.le_refl _, lost⟩
          have strict : a.atAbort+1 < gone := by
            by_cases same : gone = a.atAbort+1
            · subst gone
              exact (absent (continuing _ (by omega) (Nat.le_refl _))).elim
            · omega
          have prior : (world (r.state (gone-1))).currentArchitect owed.key reader :=
            Classical.byContradiction fun lost => firstLoss (gone-1) (by omega) (by omega) lost
          have succ : gone-1+1 = gone := by omega
          have idle : ¬ LiveOrReplacing (world (r.state gone)) owed.key :=
            succ ▸ readerLossMakesIdle r input boot limits (config 0) (gone-1) reader owed.key prior (succ.symm ▸ absent)
          obtain ⟨launch, afterLoss, beforeEnd, owes⟩ := architectReappearsOnlyAfterOwedCut r input boot limits (config 0)
            gone (b.atAbort+1) owed.key (by omega) idle liveAtEnd
          by_cases early : launch ≤ f
          · apply noRecovery (a.settlesAt launch (by omega) ?_ ?_ (Or.inl owes))
            · intro t lo hi
              obtain ⟨owned, e⟩ := activeWindow t lo (Nat.le_trans hi early)
              obtain ⟨row, found, same, _, _, stamp⟩ := owned
              exact ⟨⟨⟨row, found, same.symm, stamp.symm.trans (e.trans era)⟩, (slotAt t (by omega)).1, belongs⟩, e.trans era⟩
            · intro t lo _
              exact ⟨storedAt t (by omega), (survives t (by omega)).2.1⟩
          · have draining := (b.window launch (by rw [sameFence]; omega) (by omega)).2.1
            obtain ⟨_, _, _, _, active, _⟩ := owes.2.2
            exact OpaqueModeDrain.Phase.noConfusion (active.symm.trans draining)
        refine ⟨c, by dsimp [c]; omega, ?_⟩
        intro j after before
        by_cases prior : j ≤ a.atAbort+1
        · exact continuing j after prior
        · exact noLoss j (by omega) before
    · obtain ⟨j, later, window, _, owes⟩ := finalRestorationExposesOwedArchitect r input boot service.1 limits config
        a.atAbort reader stamp generation id owed res ticket a.installed owner era (slotAt (a.atAbort+1) (by omega)).2
        (continuing _ (by omega) (Nat.le_refl _)) startTicket ticketKey ticketRole startStamp stampBound
        (fun k after => ⟨currentAt k (by omega), storedAt k (by omega), (survives k (by omega)).2⟩)
        (fun k later target fenced => more ⟨k, later, target, fenced⟩)
      exact (noRecovery (a.settlesAt j later window
        (fun t lo _ => ⟨storedAt t (by omega), (survives t (by omega)).2.1⟩) (Or.inl owes))).elim
  have unbounded (d : Nat) : ∃ a : WorkAbortFrame r origin id owed res, first.atAbort+d ≤ a.atAbort ∧
      ∀ j, first.atAbort < j → j ≤ a.atAbort+1 → (world (r.state j)).currentArchitect owed.key reader := by
    induction d with
    | zero =>
      refine ⟨first, Nat.le_refl _, ?_⟩
      intro j after before
      obtain rfl : j = first.atAbort+1 := by omega
      exact reads
    | succ d prior =>
      obtain ⟨a, lower, frame⟩ := prior
      obtain ⟨b, later, continuing⟩ := next a (by omega) frame
      exact ⟨b, by omega, continuing⟩
  have recurs (j : Nat) (after : first.atAbort+1 ≤ j) : ∃ m ≥ j, ∃ epoch target ticket,
      CutoverConclusion r m owed.key.issue epoch .a2 target true ∧ (timed (r.state m)).current owed.key ∧
      (world (r.state m)).currentArchitect owed.key reader ∧ (timed (r.state m)).starts reader = some ticket ∧
      ticket.key = owed.key ∧ ticket.role = .architect ∧
      ((r.state m).native.drain.rows owed.key.issue).effects (.start, reader) = some ⟨reader, .start, .a2, stamp⟩ ∧
      stamp < epoch+1 := by
    obtain ⟨a, late, frame⟩ := unbounded j
    have start := R9A.startTicketPersists r (first.atAbort+1) reader ticket saved a.atAbort (by omega)
    have effect := R9.queuedEffectPersists r (first.atAbort+1) owed.key.issue (.start, reader) _ queued a.atAbort (by omega)
    obtain ⟨_, writer, visible, bound⟩ := Outbox.nativeQueueEpochBound r boot limits (config 0) a.atAbort owed.key.issue
      (.start, reader) _ effect
    obtain ⟨⟨row, known, _, mode⟩, _, _⟩ := (a.window a.atAbort a.later (Nat.le_refl _)).1
    have same := Option.some.inj (visible.symm.trans known)
    subst writer
    change stamp ≤ row.modeEpoch at bound
    have now : origin ≤ a.atAbort := by have := a.lower; have := a.later; omega
    exact ⟨a.atAbort, by omega, a.old+1, .a1, ticket, a.selected, currentAt _ now, frame _ (by omega) (by omega),
      start, ticketKey, ticketRole, effect, by omega⟩
  obtain ⟨retired, later, selected, _⟩ := R9BSilent.repeatedAbortsRetireExactReader r (first.atAbort+1) reader stamp
    owed.key limits service.1 config recurs
  obtain ⟨a, bound, frame⟩ := unbounded (retired+1)
  have active := frame retired (by omega) (by omega)
  have after := frame (retired+1) (by omega) (by omega)
  have step := r.nativeStepAt retired _ selected (by intro _ nope; cases nope)
  have ended := (step.runningRetirementFrame active.2 rfl).1
  have clash := Option.some.inj (ended.symm.trans after.2)
  cases clash

#print axioms silentNativeFenceRecovers

end Engine.V7.Contracts.Proofs.R9BDrain

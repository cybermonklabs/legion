import Engine.Proofs.R9A.ProtectedSettlement
import Engine.Proofs.R9AReady.Frame
import Engine.Proofs.R9AReady.Intake
import Engine.Proofs.R9AReady.Pending
import Engine.Proofs.R9AReady.Window

namespace Engine.V7.Contracts.Proofs.R9AReady

open Engine.V6 TimedFleet R9A

private abbrev Settles (r : Runner Original) (input : InputTrace) (id : Nat) (ticket : StartClock) (n : Nat) : Prop :=
  Seen r n (.connected id) ∨ StartNoLongerOwed r (project r input) n id ticket.key

private theorem untouchedRun (r : Runner Original) (input : InputTrace) (n id : Nat) (ticket : StartClock)
    (owed : ¬ StartNoLongerOwed r (project r input) n id ticket.key) :
    (timed (r.state n)).current ticket.key ∧
      ∀ row, (world (r.state n)).dispatch.issues ticket.key.issue = some row →
        row.modeEpoch = (project r input).attemptMode id := by
  refine ⟨Classical.byContradiction (fun inactive => owed (Or.inl inactive)), ?_⟩
  intro row found
  exact Classical.byContradiction (fun different => owed (Or.inr (Or.inl ⟨row, found, different⟩)))

private theorem protectedSettlesOnlyByReadyOrInvalidation (r : Runner Original) (input : InputTrace) {limits : Limits}
    (cfg : (r.state 0).native.limits = some limits) (n id : Nat) (ticket : StartClock)
    (hasReady : (r.state n).protectedReady id) (settled : StartSettled r (project r input) n id ticket) :
    Settles r input id ticket n := by
  have noFail := protectedFrameExcludesFailures r input cfg n id hasReady
  rcases settled with connected | ⟨disposition, notSent⟩ | ⟨_, _, timeout | refused⟩
  · exact Or.inl connected.1
  · rcases disposition with sent | obsolete | expired
    · exact (notSent sent).elim
    · exact Or.inr obsolete.1
    · exact (noFail.2.2 expired.2.2.2.1).elim
  · exact (noFail.1 timeout.1).elim
  · exact (noFail.2.1 refused.1).elim

private theorem protectedCannotRetire {rules : Rules} {s t : RuleRunner.State} {p id}
    (step : RuleRunner.Step rules s p (.retireReady id) t) (hasReady : s.protectedReady id) : False := by
  obtain ⟨saved, recorded, valid⟩ := hasReady
  have notObsolete {f : RuleRunner.SavedReady} (read : s.native.savedReady id = some f)
      (obsolete : ¬ s.validReady id f) : False :=
    obsolete ((Option.some.inj (recorded.symm.trans read)) ▸ valid)
  cases step
  expose_names
  exact notObsolete (by assumption) obsolete

private theorem keepPendingAndFrame (r : Runner Original) (input : InputTrace) (boot : Boots r)
    (causal : CausalInputs r input) {limits : Limits} (cfg : (r.state 0).native.limits = some limits)
    (n id : Nat) (frame : RuleRunner.SavedReady) (saved : (r.state n).native.savedReady id = some frame)
    (valid : (r.state n).validReady id frame) (noSettle : ¬ Settles r input id frame.ticket n) :
    (r.state (n + 1)).native.savedReady id = some frame ∧ (timed (r.state (n + 1))).pending id frame.ticket := by
  have hasReady : (r.state n).protectedReady id := ⟨frame, saved, valid⟩
  have present := savedReadyPersistsUntilExactHandler r n id frame saved
    (fun recover => noSettle (Or.inl (by change timedEvent (r.event n) = _; rw [recover]; rfl)))
    (fun retire => protectedCannotRetire (r.nativeStepAt n _ retire (by intro _ impossible; cases impossible)) hasReady)
  refine ⟨present, ?_⟩
  rcases pendingOrExactExit r n id frame.ticket valid.1 with remains | exits
  · exact remains
  · exact (noSettle (protectedSettlesOnlyByReadyOrInvalidation r input cfg n id frame.ticket hasReady
      (exactSentExit r input boot causal cfg n id frame.ticket valid.1 valid.2.1 exits))).elim

private theorem protectedThroughout (r : Runner Original) (input : InputTrace) (boot : Boots r)
    (causal : CausalInputs r input) {limits : Limits} (cfg : (r.state 0).native.limits = some limits)
    (send first finish id : Nat) (frame : RuleRunner.SavedReady)
    (stored : (timed (r.state send)).starts id = some frame.ticket) (sent : StartSent r send id frame.ticket.key)
    (afterSend : send < first) (saved : (r.state first).native.savedReady id = some frame)
    (valid : (r.state first).validReady id frame) (firstLe : first ≤ finish)
    (absent : ∀ n, first ≤ n → n ≤ finish → ¬ Settles r input id frame.ticket n) :
    (r.state finish).native.savedReady id = some frame ∧ (r.state finish).validReady id frame := by
  have atFinish := untouchedRun r input finish id frame.ticket
    (fun noDebt => absent finish firstLe (Nat.le_refl _) (Or.inr noDebt))
  obtain ⟨current, mode⟩ := sentCurrentWindow r input boot cfg send finish id frame.ticket stored sent atFinish.1 atFinish.2
  have since (offset : Nat) (upper : first + offset ≤ finish) :
      (r.state (first + offset)).native.savedReady id = some frame ∧ (r.state (first + offset)).validReady id frame := by
    induction offset with
    | zero => exact ⟨saved, valid⟩
    | succ d ih =>
      have lePrior : first + d ≤ finish := by omega
      obtain ⟨cached, prev⟩ := ih lePrior
      obtain ⟨remains, pending⟩ := keepPendingAndFrame r input boot causal cfg (first + d) id frame cached prev
        (absent _ (by omega) lePrior)
      have exact := sentFrameValidInLease r input boot cfg send (first + d + 1) id frame.ticket frame.arrival stored sent
        (by omega) pending valid.2.2.2.1 (fun n lo hi => current n lo (by omega)) (fun n lo hi => mode n lo (by omega))
      have oldStamp := R9.queuedEffectPersists r first frame.ticket.key.issue (.executionGrant, id) frame.stamp
        valid.2.2.2.2.1 (first + d + 1) (by omega)
      have equalStamp := Option.some.inj (oldStamp.symm.trans exact.2.2.2.2.1)
      refine ⟨remains, ?_⟩
      have sameFrame : frame = ⟨frame.ticket, ⟨id, .executionGrant, .a2, (project r input).attemptMode id⟩, frame.arrival⟩ := by
        cases frame
        cases equalStamp
        rfl
      simpa only [← sameFrame, Nat.add_assoc] using exact
  obtain ⟨offset, eq⟩ := Nat.exists_eq_add_of_le firstLe
  exact eq.symm ▸ since offset (by omega)

private theorem settleFromSaved (r : Runner Original) (input : InputTrace) (boot : Boots r)
    (causal : CausalInputs r input) (service : Temporal r) {limits : Limits} (cfg : (r.state 0).native.limits = some limits)
    (send first id : Nat) (frame : RuleRunner.SavedReady)
    (stored : (timed (r.state send)).starts id = some frame.ticket) (sent : StartSent r send id frame.ticket.key)
    (afterSend : send < first) (saved : (r.state first).native.savedReady id = some frame)
    (valid : (r.state first).validReady id frame) : ∃ m ≥ first, Settles r input id frame.ticket m := by
  apply Classical.byContradiction
  intro none
  have retained (n : Nat) (after : first ≤ n) := protectedThroughout r input boot causal cfg send first n id frame
    stored sent afterSend saved valid after (fun m lo _ settles => none ⟨m, lo, settles⟩)
  obtain ⟨m, after, settled⟩ := persistentProtectedFrameSettles r input boot service cfg first id frame retained
  exact none ⟨m, after, protectedSettlesOnlyByReadyOrInvalidation r input cfg m id frame.ticket
    ⟨frame, (retained m after).1, (retained m after).2⟩ settled⟩

private theorem firstIndex (P : Nat → Prop) (bound : Nat) (existsBefore : ∃ n ≤ bound, P n) :
    ∃ n, P n ∧ ∀ j < n, ¬ P j := by
  classical
  induction bound with
  | zero =>
    obtain ⟨n, h, held⟩ := existsBefore
    have same : n = 0 := Nat.eq_zero_of_le_zero h
    subst n
    exact ⟨0, held, fun j bad => (Nat.not_lt_zero j bad).elim⟩
  | succ n ih =>
    by_cases earlier : ∃ j ≤ n, P j
    · exact ih earlier
    · obtain ⟨j, hi, held⟩ := existsBefore
      have atEnd : j = n + 1 := by
        apply Classical.byContradiction
        intro different
        exact earlier ⟨j, by omega, held⟩
      subst j
      exact ⟨n + 1, held, fun j before found => earlier ⟨j, by omega, found⟩⟩

/-- A timely runtime-ready input is handled for the exact sent ticket. A
crash may delay its first turn, but cannot turn it into a start failure. -/
theorem readyFrameService (r : Runner Original) (input : InputTrace) (boot : Boots r)
    (causal : CausalInputs r input) (service : Temporal r) : ReadyFrameService r (project r input) := by
  classical
  have cfg : (r.state 0).native.limits = some input.limits := by
    obtain ⟨_, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, initial⟩ := causal.1
    exact initial
  intro send arrival id ticket stored sent afterSend raw timely unanswered current
  by_cases already : StartNoLongerOwed r (project r input) arrival id ticket.key
  · exact ⟨arrival, Nat.le_refl _, Or.inr already, fun n lo hi => (Nat.not_lt_of_ge lo hi).elim⟩
  have beforeReady := untouchedRun r input arrival id ticket already
  obtain ⟨fleetSame, _⟩ := projectedReadyBuffers r input arrival id raw
  have rowSame : (world (r.state (arrival + 1))).dispatch.issues = (world (r.state arrival)).dispatch.issues :=
    congrArg (fun f : TimedFleet.State => f.fleet.engine.world.dispatch.issues) fleetSame
  have currentNext : (timed (r.state (arrival + 1))).current ticket.key := by
    change (r.state (arrival + 1)).fleet.current ticket.key
    rw [fleetSame]
    exact current
  have modeNext : ∀ row, (world (r.state (arrival + 1))).dispatch.issues ticket.key.issue = some row →
      row.modeEpoch = (project r input).attemptMode id := by
    intro row read
    exact beforeReady.2 row ((congrFun rowSame _).symm.trans read)
  obtain ⟨windowCurrent, windowMode⟩ := sentCurrentWindow r input boot cfg send (arrival+1) id ticket stored sent currentNext modeNext
  have pending := sentUnansweredIsPending r input boot causal cfg send id ticket stored sent (arrival+1) (by omega)
    ((congrArg (fun f : TimedFleet.State => f.results id) fleetSame).trans unanswered)
  let arrivalFrame : RuleRunner.SavedReady := ⟨ticket, ⟨id, .executionGrant, .a2, (project r input).attemptMode id⟩,
    (timed (r.state arrival)).now⟩
  have atSample : arrivalFrame.arrival = (timed (r.state (arrival+1))).now :=
    (congrArg TimedFleet.State.now fleetSame).symm
  have valid : (r.state (arrival+1)).validReady id arrivalFrame :=
    sentFrameValidInLease r input boot cfg send (arrival+1) id ticket arrivalFrame.arrival stored sent (by omega)
      pending timely windowCurrent windowMode
  have nextSent := sentBitPersists r (send+1) id sent.2.1 (arrival+1) (by omega)
  have keeps := sentKeepsMode r boot (arrival+1) id nextSent
  have gate := exactSendEpochGatePersists r boot cfg send id ticket stored sent (arrival+1) (by omega)
  have previous (saved : RuleRunner.SavedReady) (read : (r.state (arrival+1)).native.savedReady id = some saved) :
      (r.state (arrival+1)).validReady id saved ∧ saved.ticket = arrivalFrame.ticket ∧
        saved.arrival ≤ (timed (r.state arrival)).now := by
    obtain ⟨good, exactTicket, age⟩ := storedReadyStillMatches r boot (arrival+1) id saved arrivalFrame read valid
    exact ⟨good, exactTicket, by simpa only [← atSample] using age⟩
  rcases validBufferedReadyHandled r input cfg arrival id raw arrivalFrame valid atSample gate keeps previous with
    connected | ⟨saved, cached, validSaved, exactTicket, age⟩
  · refine ⟨arrival+1, by omega, Or.inl connected, ?_⟩
    intro n lower before
    obtain ⟨safe, early⟩ := timelyReadyPrefixSafe r input cfg arrival id ticket raw timely n lower (by omega)
    exact ⟨safe, Or.inl early⟩
  · change saved.ticket = ticket at exactTicket
    subst ticket
    obtain ⟨witness, lower, settles⟩ := settleFromSaved r input boot causal service cfg send (arrival+2) id saved
      stored sent (by omega) cached validSaved
    obtain ⟨first, ⟨firstAfter, picked⟩, minimal⟩ := firstIndex
      (fun m => arrival + 2 ≤ m ∧ Settles r input id saved.ticket m)
      witness ⟨witness, Nat.le_refl _, lower, settles⟩
    refine ⟨first, by omega, picked, ?_⟩
    intro n lower before
    by_cases stillTimelyPrefix : n ≤ arrival + 1
    · obtain ⟨safe, early⟩ := timelyReadyPrefixSafe r input cfg arrival id saved.ticket raw timely n lower stillTimelyPrefix
      exact ⟨safe, Or.inl early⟩
    · have remembered := protectedThroughout r input boot causal cfg send (arrival+2) n id saved stored sent (by omega)
        cached validSaved (by omega) (fun m lo hi settle => minimal m (by omega) ⟨lo, settle⟩)
      exact ⟨protectedFrameExcludesFailures r input cfg n id ⟨saved, remembered.1, remembered.2⟩,
        Or.inr ⟨saved, remembered.1, rfl, age⟩⟩

#print axioms readyFrameService

end Engine.V7.Contracts.Proofs.R9AReady

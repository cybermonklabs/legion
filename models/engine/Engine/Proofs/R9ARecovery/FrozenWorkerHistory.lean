import Engine.Proofs.R9ARecovery.PreTicketOutcome
import Engine.Proofs.R9ARecovery.FirstFence

namespace Engine.V7.Contracts.Proofs.R9ARecovery

open Engine.V6 TimedFleet

private def CancellationWriter (s : RuleRunner.State) (event : RuleRunner.Event) (attempt : Nat)
    (record : NativeDrain.WorkerCancellation) : Prop :=
  let issue := record.source.decision.key.issue
  event = .drain (.cancelWorkerReservation issue attempt record.source record.successor) ∧
    (s.native.drain.ledger s.fleet issue).epoch = record.fence ∧
    s.native.drain.workerCancellationEnabled s.fleet issue attempt record.source record.successor

def WorkerCaptureFacts (f g : TimedFleet.State) (newDrain : NativeDrain.State)
    (source : NativeDrain.CommittedWorker) (transport : Nat) : Prop :=
  let id := source.obligation
  let decision := source.decision
  f.fleet.workRequests transport = some (.commit id decision) ∧
    (NativeDrain.world f).agents.decisions id = some decision ∧
    (NativeDrain.world f).dispatch.decided id = none ∧
    (NativeDrain.world g).dispatch.decided id = some decision.work ∧
    (NativeDrain.world f).dispatch.obligations id = some source.clock ∧
    (NativeDrain.world f).daemon.nudged id = source.nudge ∧
    (newDrain.rows decision.key.issue).effects (.workDecision, id) = some ⟨id, .workDecision, .a2, decision.modeEpoch⟩ ∧
    (newDrain.rows decision.key.issue).receipts (.workDecision, id) = some decision.modeEpoch

private def CutSources (d : NativeDrain.State) : Prop :=
  ∀ issue epoch source, source ∈ (d.workerCuts (issue, epoch)).getD [] → source ∈ d.committedWorkers

abbrev workerFreezeList (d : NativeDrain.State) (f : TimedFleet.State) (issue epoch : Nat) :=
  d.committedWorkers.filter fun w =>
    let decision := w.decision
    decide (decision.key.issue = issue ∧ decision.modeEpoch+1 = epoch) &&
      ((NativeDrain.world f).dispatch.issues issue).any (fun x => decide (x.key issue = decision.key)) &&
      (f.starts decision.work.worker).isNone && ((NativeDrain.world f).daemon.attempts decision.work.worker).isNone &&
      (d.workerCancellations decision.work.worker).isNone

theorem workerCutReadsFrozenList (d : NativeDrain.State) (f : TimedFleet.State) (issue epoch : Nat)
    (query : IssueId × Nat) :
    (d.freezeWorkers f issue epoch).workerCuts query =
      (if (workerFreezeList d f issue epoch).isEmpty then d.workerCuts
        else put d.workerCuts (issue, epoch) (some (workerFreezeList d f issue epoch))) query := rfl

#print axioms workerCutReadsFrozenList

private theorem freezePreservesCutSources (d : NativeDrain.State) (f : TimedFleet.State) (issue epoch : Nat)
    (prior : CutSources d) : CutSources (d.freezeWorkers f issue epoch) := by
  intro i e source member
  rw [workerCutReadsFrozenList] at member
  change source ∈ d.committedWorkers
  split at member
  · exact prior i e source member
  · by_cases same : (i, e) = (issue, epoch)
    · simp only [put, ite_eq_left same, Option.getD_some] at member
      exact (List.mem_filter.mp member).1
    · exact prior i e source (by simpa [put, same] using member)

private structure WorkerLedgerFrame (s t : RuleRunner.State) (event : RuleRunner.Event) : Prop where
  persists : ∀ worker, worker ∈ s.native.drain.committedWorkers → worker ∈ t.native.drain.committedWorkers
  changes : ∀ attempt record, s.native.drain.workerCancellations attempt ≠ some record →
    t.native.drain.workerCancellations attempt = some record → CancellationWriter s event attempt record
  born : ∀ source, source ∉ s.native.drain.committedWorkers → source ∈ t.native.drain.committedWorkers →
    ∃ transport, event.capturedFleet = some (.base (.work (.answer transport))) ∧
      WorkerCaptureFacts s.fleet t.fleet t.native.drain source transport
  preservesCutSources : CutSources s.native.drain → CutSources t.native.drain

private theorem unchangedLedger {s t : RuleRunner.State} {event : RuleRunner.Event}
    (committed : t.native.drain.committedWorkers = s.native.drain.committedWorkers := by rfl)
    (cancelled : t.native.drain.workerCancellations = s.native.drain.workerCancellations := by rfl)
    (cuts : t.native.drain.workerCuts = s.native.drain.workerCuts := by rfl) :
    WorkerLedgerFrame s t event :=
  ⟨fun _ present => committed.symm ▸ present,
    (fun attempt _ before after => (before ((congrFun cancelled attempt).symm.trans after)).elim),
    (fun _ absent added => (absent (committed ▸ added)).elim),
    fun prior issue epoch source member => committed.symm ▸ prior issue epoch source (cuts ▸ member)⟩

private theorem afterFleetAddsCommitted (d : NativeDrain.State) (f g : TimedFleet.State) (e : TimedFleet.Event)
    (worker : NativeDrain.CommittedWorker) (present : worker ∈ d.committedWorkers) :
    worker ∈ (d.afterFleet f e g).committedWorkers := by
  unfold NativeDrain.State.afterFleet
  split
  · exact List.mem_cons_of_mem _ present
  · exact present

private theorem afterFleetWorkerBirth (d : NativeDrain.State) (f g : TimedFleet.State) (e : TimedFleet.Event)
    (worker : NativeDrain.CommittedWorker) (absent : worker ∉ d.committedWorkers)
    (present : worker ∈ (d.afterFleet f e g).committedWorkers) :
    ∃ transport, e = .base (.work (.answer transport)) ∧ WorkerCaptureFacts f g (d.afterFleet f e g) worker transport := by
  cases e <;> try exact (absent present).elim
  case base event =>
    cases event <;> try exact (absent present).elim
    case work action =>
      cases action <;> try exact (absent present).elim
      case answer transport =>
        let event : TimedFleet.Event := .base (.work (.answer transport))
        let fresh := match f.fleet.workRequests transport with
          | some (.commit id decision) =>
            if NativeDrain.captureCommit f g event decision.key.issue (.workDecision, id) &&
                decide ((d.rows decision.key.issue).effects (.workDecision, id) =
                  some (⟨id, .workDecision, .a2, decision.modeEpoch⟩ : OpaqueModeDrain.Effect)) then
              ((NativeDrain.world f).dispatch.obligations id).map
                (fun clock => (⟨id, decision, clock, (NativeDrain.world f).daemon.nudged id⟩ : NativeDrain.CommittedWorker))
            else none
          | _ => none
        change worker ∈ (match fresh with | some source => source :: d.committedWorkers | none => d.committedWorkers) at present
        cases request : f.fleet.workRequests transport with
        | none => exact (absent (by simpa [fresh, request] using present)).elim
        | some duty =>
          cases duty with
          | deliver report => exact (absent (by simpa [fresh, request] using present)).elim
          | commit id decision =>
            by_cases commit : NativeDrain.captureCommit f g event decision.key.issue (.workDecision, id) = true
            · by_cases known : (d.rows decision.key.issue).effects (.workDecision, id) =
                  some ⟨id, .workDecision, .a2, decision.modeEpoch⟩
              · cases debt : (NativeDrain.world f).dispatch.obligations id with
                | none => exact (absent (by simpa [fresh, request, commit, known, debt] using present)).elim
                | some clock =>
                  have exactMember : worker ∈ (⟨id, decision, clock, (NativeDrain.world f).daemon.nudged id⟩ :
                      NativeDrain.CommittedWorker) :: d.committedWorkers := by
                    simpa [fresh, request, commit, known, debt] using present
                  rcases List.mem_cons.mp exactMember with rfl | prior
                  · have exactCommit : decide
                        (id = id ∧ decision.key.issue = decision.key.issue ∧
                          (NativeDrain.world f).agents.decisions id = some decision ∧
                          (NativeDrain.world f).dispatch.decided id = none ∧
                          (NativeDrain.world g).dispatch.decided id = some decision.work) = true := by
                      simpa only [event, NativeDrain.captureCommit, request] using commit
                    obtain ⟨_, _, signed, waiting, written⟩ := of_decide_eq_true exactCommit
                    refine ⟨transport, rfl, request, signed, waiting, written, debt, rfl, known, ?_⟩
                    change (if NativeDrain.captureCommit f g event decision.key.issue (.workDecision, id) then
                      ((d.rows decision.key.issue).effects (.workDecision, id)).map OpaqueModeDrain.Effect.epoch
                      else (d.rows decision.key.issue).receipts (.workDecision, id)) = some decision.modeEpoch
                    rw [commit, known]
                    rfl
                  · exact (absent prior).elim
              · exact (absent (by simpa [fresh, request, commit, known] using present)).elim
            · exact (absent (by simpa [fresh, request, commit] using present)).elim

private theorem fleetLedgerFrame {s t : RuleRunner.State} {p e event}
    (move : RuleRunner.Step Original s p e t) (seen : e.capturedFleet = some event)
    (configured : s.native.limits.isSome = true) : WorkerLedgerFrame s t e := by
  have frame := (move.captureEdge configured seen).2.1
  refine ⟨(fun worker saved => ?_), (fun attempt record missing wrote => ?_), (fun source absent present => ?_), ?_⟩
  · rw [frame]
    exact afterFleetAddsCommitted _ _ _ _ worker saved
  · rw [frame] at wrote
    exact (missing wrote).elim
  · rw [frame] at present ⊢
    obtain ⟨transport, label, facts⟩ := afterFleetWorkerBirth _ _ _ _ source absent present
    exact ⟨transport, seen.trans (congrArg some label), facts⟩
  · rw [frame]
    intro prior issue epoch source member
    exact afterFleetAddsCommitted _ _ _ _ source (prior issue epoch source member)

private theorem nativeLedgerFrame {s t : RuleRunner.State} {p event}
    (move : RuleRunner.Step Original s p (.drain event) t) : WorkerLedgerFrame s t (.drain event) := by
  cases move
  expose_names
  cases move <;> try exact unchangedLedger
  case fleet => cases identified
  case fence =>
    refine ⟨(fun _ saved => saved), (fun _ _ absent added => (absent added).elim),
      (fun _ absent added => (absent added).elim), ?_⟩
    exact freezePreservesCutSources _ _ _ _
  case cancelWorkerReservation =>
    expose_names
    refine ⟨(fun _ saved => saved), ?_, (fun _ absent added => (absent added).elim), fun prior => prior⟩
    intro query record missing wrote
    by_cases same : query = attempt
    · subst query
      have exactRecord : (⟨source, (s.native.drain.ledger s.fleet i).epoch, successor⟩ : NativeDrain.WorkerCancellation) = record :=
        Option.some.inj (by simpa [put] using wrote)
      subst record
      have scope : source.decision.key.issue = i := allowed.2.2.1
      subst i
      exact ⟨rfl, rfl, allowed⟩
    · exact (missing (by simpa [put, same] using wrote)).elim

private theorem followAttachedKeepsWorkers (s : NativeDrain.State) (f : TimedFleet.State) (issue : Nat)
    (mode : OpaqueModeDrain.State) (event : OpaqueModeDrain.Event) :
    ((s.switchAttachedGrants f issue mode event).followAttached issue mode event).committedWorkers = s.committedWorkers ∧
    ((s.switchAttachedGrants f issue mode event).followAttached issue mode event).workerCancellations = s.workerCancellations := by
  unfold NativeDrain.State.followAttached
  have same : (s.switchAttachedGrants f issue mode event).committedWorkers = s.committedWorkers ∧
      (s.switchAttachedGrants f issue mode event).workerCancellations = s.workerCancellations := by
    cases event <;> try exact ⟨rfl, rfl⟩
    case abortSwitch =>
      unfold NativeDrain.State.switchAttachedGrants
      cases mode.phase <;> exact ⟨rfl, rfl⟩
  split <;> exact same

private theorem afterAttachedPreservesCutSources (s : RuleRunner.NativeState) (f : TimedFleet.State)
    (issue : Nat) (mode : OpaqueModeDrain.State) (event : OpaqueModeDrain.Event) :
    CutSources s.drain → CutSources (s.afterAttachedMode f issue mode event).drain := by
  intro prior
  unfold RuleRunner.NativeState.afterAttachedMode NativeDrain.State.followAttached
  split
  · split <;> cases event <;> first
    | exact prior
    | exact freezePreservesCutSources _ _ _ _ prior
    | (unfold NativeDrain.State.switchAttachedGrants; cases mode.phase <;> exact prior)
  · exact prior

private theorem afterAttachedKeepsWorkers (s : RuleRunner.NativeState) (f : TimedFleet.State)
    (issue : Nat) (mode : OpaqueModeDrain.State) (event : OpaqueModeDrain.Event) :
    (s.afterAttachedMode f issue mode event).drain.committedWorkers = s.drain.committedWorkers ∧
    (s.afterAttachedMode f issue mode event).drain.workerCancellations = s.drain.workerCancellations := by
  unfold RuleRunner.NativeState.afterAttachedMode
  split
  · exact followAttachedKeepsWorkers s.drain f issue mode event
  · exact ⟨rfl, rfl⟩

private theorem attachedLedgerFrame {s t : RuleRunner.State} {p event}
    (move : RuleRunner.Step Original s p (.mode event) t) : WorkerLedgerFrame s t (.mode event) := by
  cases move
  expose_names
  have retained := afterAttachedKeepsWorkers s.native s.fleet issue t event
  exact ⟨fun _ present => retained.1.symm ▸ present,
    fun id _ absent wrote => (absent ((congrFun retained.2 id).symm.trans wrote)).elim,
    fun _ absent wrote => (absent (retained.1 ▸ wrote)).elim,
    afterAttachedPreservesCutSources s.native s.fleet issue t event⟩

private theorem runnerWorkerLedgerFrame {s t : RuleRunner.State} {p e limits}
    (move : RuleRunner.Step Original s p e t) (configured : s.native.limits = some limits) : WorkerLedgerFrame s t e := by
  by_cases native : ∃ event, e = .drain event
  · obtain ⟨event, rfl⟩ := native
    exact nativeLedgerFrame move
  by_cases attached : ∃ event, e = .mode event
  · obtain ⟨event, rfl⟩ := attached
    exact attachedLedgerFrame move
  cases sampled : e.capturedFleet with
  | some event => exact fleetLedgerFrame move sampled (by rw [configured]; rfl)
  | none =>
    cases move <;> try exact unchangedLedger
    case mode => exact (attached ⟨_, rfl⟩).elim
    case drain => exact (native ⟨_, rfl⟩).elim
    case fleet | admission | parent | acceptReady | recoverReady | eligibility =>
      cases (show some _ = (none : Option TimedFleet.Event) from sampled)
    case gap =>
      cases ‹GapControls.Event› <;> try cases sampled <;>
        simp only [RuleRunner.NativeState.captureGap, configured] <;> exact unchangedLedger
    case ingress => cases ‹RuleRunner.Ingress› <;> exact unchangedLedger
    case releaseEndInput => unfold RuleRunner.NativeState.recordReleaseEnd; split <;> exact unchangedLedger

private theorem workerLedgerAt (r : Runner Original) (n : Nat) {limits : Limits}
    (configured : (r.state 0).native.limits = some limits) : WorkerLedgerFrame (r.state n) (r.state (n+1)) (r.event n) := by
  cases sender : r.senderEvent n with
  | some action => rw [((r.senderMoveAt n action).mp sender).2.1]; exact unchangedLedger
  | none =>
    have valid := r.valid n
    rw [sender] at valid
    exact runnerWorkerLedgerFrame (by simpa [Runner.policy] using valid.1) ((r.configurationIsImmutable n).trans configured)

/-- Committed worker sources are durable. A later capture can add another
source but cannot remove the exact source of the reserved worker. -/
theorem committedWorkerSourcePersists (r : Runner Original) {limits : Limits} (configured : (r.state 0).native.limits = some limits)
    (n m : Nat) (later : n ≤ m) (worker : NativeDrain.CommittedWorker)
    (written : worker ∈ (r.state n).native.drain.committedWorkers) : worker ∈ (r.state m).native.drain.committedWorkers := by
  obtain ⟨k, rfl⟩ := Nat.exists_eq_add_of_le later
  clear later
  induction k with
  | zero => exact written
  | succ k prior => exact (workerLedgerAt r (n+k) configured).persists worker prior

/-- An existing pre-ticket record comes from that exact cancellation
handler; the ledger cannot manufacture a cancellation on a later tick. -/
theorem workerCancellationHasWrittenSample (r : Runner Original) (boot : Boots r) {limits : Limits}
    (configured : (r.state 0).native.limits = some limits) (n attempt : Nat) (record : NativeDrain.WorkerCancellation)
    (saved : (r.state n).native.drain.workerCancellations attempt = some record) :
    ∃ m < n, CancellationWriter (r.state m) (r.event m) attempt record ∧
      (r.state (m+1)).native.drain.workerCancellations attempt = some record := by
  induction n with
  | zero =>
    obtain ⟨_, _, _, _, _, empty⟩ := boot
    rw [empty] at saved
    cases saved
  | succ n previous =>
    by_cases old : (r.state n).native.drain.workerCancellations attempt = some record
    · obtain ⟨m, earlier, wrote⟩ := previous old
      exact ⟨m, Nat.lt_succ_of_lt earlier, wrote⟩
    · exact ⟨n, Nat.lt_succ_self _, (workerLedgerAt r n configured).changes attempt record old saved, saved⟩

theorem workerCancellationHasActualWriter (r : Runner Original) (boot : Boots r) {limits : Limits}
    (configured : (r.state 0).native.limits = some limits) (n attempt : Nat) (record : NativeDrain.WorkerCancellation)
    (saved : (r.state n).native.drain.workerCancellations attempt = some record) :
    ∃ m < n, CancellationWriter (r.state m) (r.event m) attempt record := by
  obtain ⟨m, earlier, writer, _⟩ := workerCancellationHasWrittenSample r boot configured n attempt record saved
  exact ⟨m, earlier, writer⟩

#print axioms workerCancellationHasWrittenSample

/-- Every source on a frozen cut came from a real first decision commit.
The source's clock and nudge are the samples at that edge. -/
theorem committedWorkerHasExactCapture (r : Runner Original) (boot : Boots r) {limits : Limits}
    (configured : (r.state 0).native.limits = some limits) (n : Nat) (worker : NativeDrain.CommittedWorker)
    (present : worker ∈ (r.state n).native.drain.committedWorkers) :
    ∃ m < n, ∃ transport, (r.event m).capturedFleet = some (.base (.work (.answer transport))) ∧
      WorkerCaptureFacts (timed (r.state m)) (timed (r.state (m+1))) (r.state (m+1)).native.drain worker transport := by
  induction n with
  | zero =>
    obtain ⟨_, _, _, _, _, empty⟩ := boot
    rw [empty] at present
    cases present
  | succ n prior =>
    by_cases before : worker ∈ (r.state n).native.drain.committedWorkers
    · obtain ⟨m, earlier, history⟩ := prior before
      exact ⟨m, Nat.lt_succ_of_lt earlier, history⟩
    · exact ⟨n, Nat.lt_succ_self _, (workerLedgerAt r n configured).born worker before present⟩

/-- Every frozen member is in the durable committed source list. -/
theorem frozenWorkerCutContainsCommittedSource (r : Runner Original) (boot : Boots r) {limits : Limits}
    (configured : (r.state 0).native.limits = some limits) (n issue epoch : Nat) (worker : NativeDrain.CommittedWorker)
    (member : worker ∈ ((r.state n).native.drain.workerCuts (issue, epoch)).getD []) :
    worker ∈ (r.state n).native.drain.committedWorkers := by
  have sound : ∀ k, CutSources (r.state k).native.drain := by
    intro k
    induction k with
    | zero =>
      obtain ⟨_, _, _, _, _, empty⟩ := boot
      rw [empty]
      intro i e worker member
      cases member
    | succ k prior => exact (workerLedgerAt r k configured).preservesCutSources prior
  exact sound n issue epoch worker member

#print axioms frozenWorkerCutContainsCommittedSource

#print axioms committedWorkerHasExactCapture

#print axioms committedWorkerSourcePersists
#print axioms workerCancellationHasActualWriter

end Engine.V7.Contracts.Proofs.R9ARecovery

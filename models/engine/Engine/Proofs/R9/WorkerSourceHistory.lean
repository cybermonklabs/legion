import Engine.Proofs.R9.WakeLedgerFrame

namespace Engine.V7.Contracts.Proofs.R9

open Engine.V6 TimedFleet

private theorem failedWorkerKeepsDutySources (s : NativeDuties.State) (before after : TimedFleet.State)
    (edge : NativeDuties.FailureEdge) (id : Nat) :
    (s.captureFailedWorker before after edge id).sources = s.sources := by
  unfold NativeDuties.State.captureFailedWorker
  cases NativeDuties.failedWorker before after edge id with
  | none => rfl
  | some key =>
    change (s.recordWorkerFailure id key).sources = s.sources
    unfold NativeDuties.State.recordWorkerFailure
    split <;> rfl

private theorem fleetCaptureKeepsDutySources (s : RuleRunner.NativeState) (before after : TimedFleet.State)
    (event : TimedFleet.Event) : (s.captureFleet before event after).duties.sources = s.duties.sources := by
  change (if s.limits.isSome then s.duties.captureFleet before after event else s.duties).sources =
    s.duties.sources
  split
  · cases event <;> first | rfl | exact failedWorkerKeepsDutySources _ _ _ _ _
  · rfl

private theorem gapCaptureKeepsDutySources (s : RuleRunner.NativeState) (before after : TimedFleet.State)
    (event : GapControls.Event) : (s.captureGap before event after).duties.sources = s.duties.sources := by
  unfold RuleRunner.NativeState.captureGap
  split <;> try rfl
  split <;> first | rfl | exact fleetCaptureKeepsDutySources ..

private theorem gapCaptureKeepsWorkerSources (s : RuleRunner.NativeState) (before after : TimedFleet.State)
    (event : GapControls.Event) : (s.captureGap before event after).workerSources = s.workerSources := by
  unfold RuleRunner.NativeState.captureGap
  split <;> try rfl
  split <;> rfl

/-- Only Dispatch's accepted worker-due notice writes the worker source table. -/
private theorem workerSourcesStepFrame {s t : RuleRunner.State} {p e}
    (step : RuleRunner.Step Original s p e t) (notDue : ∀ event, e ≠ .workerDueSource event) :
    t.native.workerSources = s.native.workerSources := by
  cases step <;> try rfl
  all_goals first
    | (rw [gapCaptureKeepsWorkerSources]; done)
    | exact (notDue _ rfl).elim
    | skip
  case ingress => cases ‹RuleRunner.Ingress› <;> rfl
  case releaseEndInput => unfold RuleRunner.NativeState.recordReleaseEnd; split <;> rfl

/-- Apart from Dispatch's typed duty commits and queue expiry, no composed
edge writes the duty source table. Delivery intake writes only receipts. -/
private theorem dutySourcesStepFrame {s t : RuleRunner.State} {p e}
    (step : RuleRunner.Step Original s p e t) (notDuty : ∀ event, e ≠ .duties event)
    (notExpiry : ∀ attempt, e ≠ .queueExpired attempt) :
    t.native.duties.sources = s.native.duties.sources := by
  cases step <;> try rfl
  all_goals first
    | (rw [fleetCaptureKeepsDutySources]; done)
    | (rw [gapCaptureKeepsDutySources]; done)
    | exact (notDuty _ rfl).elim
    | exact (notExpiry _ rfl).elim
    | skip
  case ingress => cases ‹RuleRunner.Ingress› <;> rfl
  case releaseEndInput => unfold RuleRunner.NativeState.recordReleaseEnd; split <;> rfl
  case dutyInput =>
    cases ‹NativeDuties.DutyIntake _ _ _ _ _ _ _ _ _ _› <;> try rfl
    case deliver delivery =>
      obtain ⟨_, _, _, _, _, _, _, marked, _, _⟩ := delivery.deliveryExactly
      subst marked
      rfl

private theorem markedDutyRowOrigin {ds next : NativeDuties.State} {event : NativeDuties.Event}
    {marked : NativeDuties.Source} {stamp : EscalationKey} {owed id : Nat}
    {src : NativeDuties.Source} {key : EscalationKey}
    (labelled : event.source = some (marked, owed))
    (written : next.sources = put ds.sources owed (some (marked, stamp)))
    (present : next.sources id = some (src, key)) :
    ds.sources id = some (src, key) ∨ NativeDuties.sourceCommit event next = some (src, key, id) := by
  by_cases same : id = owed
  · right
    rw [same] at present ⊢
    have entry : next.sources owed = some (marked, stamp) := by
      rw [written]
      simp [put]
    have pair : (marked, stamp) = (src, key) := Option.some.inj (entry.symm.trans present)
    cases pair
    simp [NativeDuties.sourceCommit, labelled, entry]
  · left
    rw [written] at present
    simpa [put, same] using present

/-- A native duty row is either old or is the exact row committed by this
typed Dispatch event. -/
private theorem dutyStepRowOrigin {ds next : NativeDuties.State} {f t : TimedFleet.State}
    {z z' : NativeFinalization.State} {p : Part} {event : NativeDuties.Event}
    (step : NativeDuties.Step ds f z p event next t z') {id : Nat} {src : NativeDuties.Source}
    {key : EscalationKey} (present : next.sources id = some (src, key)) :
    ds.sources id = some (src, key) ∨ NativeDuties.sourceCommit event next = some (src, key, id) := by
  cases step <;> first
    | exact markedDutyRowOrigin rfl rfl present
    | exact Or.inl present

private theorem workerSourceRowOrigin {s t : RuleRunner.State} {p e}
    (step : RuleRunner.Step Original s p e t) {id attempt seq : Nat} {key : EscalationKey}
    (present : t.native.workerSources.sources id = some ((attempt, seq), key)) :
    s.native.workerSources.sources id = some ((attempt, seq), key) ∨
      ∃ event, e = .workerDueSource event ∧
        WorkerDueSource.sourceCommit event t.native.workerSources = some ((attempt, seq), key, id) := by
  rcases Classical.em (∃ event, e = .workerDueSource event) with ⟨⟨worker, since, owed⟩, rfl⟩ | routed
  · have move := step.workerDueEffect
    obtain ⟨_, stamp, _, _, _, _, _, _, _, recorded, _⟩ := move.commitExactly
    by_cases same : id = owed
    · right
      rw [same] at present ⊢
      have entry : t.native.workerSources.sources owed = some ((worker, since), stamp) := by
        rw [recorded]
        simp [WorkerDueSource.State.record, put]
      have pair : ((worker, since), stamp) = ((attempt, seq), key) :=
        Option.some.inj (entry.symm.trans present)
      cases pair
      exact ⟨_, rfl, by simp [WorkerDueSource.sourceCommit, entry]⟩
    · left
      rw [(move.frame.2.2.2.2 id same).1] at present
      exact present
  · left
    rw [workerSourcesStepFrame step (fun event same => routed ⟨event, same⟩)] at present
    exact present

private theorem dutySourceRowOrigin {s t : RuleRunner.State} {p e}
    (step : RuleRunner.Step Original s p e t) {id : Nat} {src : NativeDuties.Source} {key : EscalationKey}
    (present : t.native.duties.sources id = some (src, key)) :
    s.native.duties.sources id = some (src, key) ∨
      ∃ event, e = .duties event ∧ NativeDuties.sourceCommit event t.native.duties = some (src, key, id) := by
  rcases Classical.em (∃ event, e = .duties event) with ⟨event, rfl⟩ | routed
  · rcases dutyStepRowOrigin step.dutyEffect present with prior | commit
    · exact Or.inl prior
    · exact Or.inr ⟨event, rfl, commit⟩
  rcases Classical.em (∃ attempt, e = .queueExpired attempt) with ⟨attempt, rfl⟩ | expiry
  · left
    rw [step.expiryFailureRecord, failedWorkerKeepsDutySources] at present
    exact present
  · left
    rw [dutySourcesStepFrame step (fun event same => routed ⟨event, same⟩)
      (fun attempt same => expiry ⟨attempt, same⟩)] at present
    exact present

private theorem sessionDutyEntry {ds : NativeDuties.State} {id worker seq : Nat}
    (found : ds.sourceFor id = some (worker, seq)) :
    ∃ key, ds.sources id = some (.session worker seq, key) := by
  unfold NativeDuties.State.sourceFor at found
  revert found
  cases ds.sources id with
  | none =>
    intro found
    have impossible : (none : Option (SessionId × Nat)) = some (worker, seq) := found
    cases impossible
  | some entry =>
    obtain ⟨src, key⟩ := entry
    cases src with
    | session attempt sequence =>
      intro found
      have equal : some (attempt, sequence) = some (worker, seq) := found
      cases equal
      exact ⟨key, rfl⟩
    | answer =>
      intro found
      have impossible : (none : Option (SessionId × Nat)) = some (worker, seq) := found
      cases impossible
    | check =>
      intro found
      have impossible : (none : Option (SessionId × Nat)) = some (worker, seq) := found
      cases impossible
    | finalized =>
      intro found
      have impossible : (none : Option (SessionId × Nat)) = some (worker, seq) := found
      cases impossible

/-- Every session provenance row in a booted run was written by an earlier
projected source commit with its own atomic Dispatch row. -/
private theorem sessionRowsCommitted (r : Runner Original) (input : InputTrace) (boot : Boots r) (k : Nat) :
    (∀ id attempt seq key, (r.state k).native.workerSources.sources id = some ((attempt, seq), key) →
      ∃ m < k, (project r input).sourceCommit m = some (.session attempt seq, key, id) ∧
        ∃ d, (world (r.state (m + 1))).dispatch.obligations id = some d ∧ d.key = key) ∧
    (∀ id attempt seq key, (r.state k).native.duties.sources id = some (.session attempt seq, key) →
      ∃ m < k, (project r input).sourceCommit m = some (.session attempt seq, key, id) ∧
        ∃ d, (world (r.state (m + 1))).dispatch.obligations id = some d ∧ d.key = key) := by
  induction k with
  | zero =>
    have native := boot.2.2.2.2.2
    change (r.state 0).native = { limits := (r.state 0).native.limits } at native
    have noWorker (id : Nat) : (r.state 0).native.workerSources.sources id = none :=
      (congrArg (fun s : RuleRunner.NativeState => s.workerSources.sources id) native).trans rfl
    have noDuty (id : Nat) : (r.state 0).native.duties.sources id = none :=
      (congrArg (fun s : RuleRunner.NativeState => s.duties.sources id) native).trans rfl
    refine ⟨fun id attempt seq key found => ?_, fun id attempt seq key found => ?_⟩
    · have impossible := (noWorker id).symm.trans found
      cases impossible
    · have impossible := (noDuty id).symm.trans found
      cases impossible
  | succ k ih =>
    cases sender : r.senderEvent k with
    | some action =>
      have same := ((r.senderMoveAt k action).mp sender).2.1
      refine ⟨fun id attempt seq key found => ?_, fun id attempt seq key found => ?_⟩
      · rw [same] at found
        obtain ⟨m, before, committed, row⟩ := ih.1 id attempt seq key found
        exact ⟨m, by omega, committed, row⟩
      · rw [same] at found
        obtain ⟨m, before, committed, row⟩ := ih.2 id attempt seq key found
        exact ⟨m, by omega, committed, row⟩
    | none =>
      have valid := r.valid k
      rw [sender] at valid
      have step : RuleRunner.Step Original (r.state k) (r.owner k) (r.event k) (r.state (k + 1)) := by
        simpa only [Runner.policy, ite_self] using (valid.1 : RuleRunner.Step (r.policy k) _ _ _ _)
      refine ⟨fun id attempt seq key found => ?_, fun id attempt seq key found => ?_⟩
      · rcases workerSourceRowOrigin step found with prior | ⟨event, label, commit⟩
        · obtain ⟨m, before, committed, row⟩ := ih.1 id attempt seq key prior
          exact ⟨m, by omega, committed, row⟩
        · obtain ⟨projected, row⟩ :=
            projectedRunningWorkerSource r input k event attempt seq id key label commit
          exact ⟨k, by omega, projected, row⟩
      · rcases dutySourceRowOrigin step found with prior | ⟨event, label, commit⟩
        · obtain ⟨m, before, committed, row⟩ := ih.2 id attempt seq key prior
          exact ⟨m, by omega, committed, row⟩
        · obtain ⟨projected, atomic⟩ := projectedNativeSource r input k event label
          rw [commit] at projected
          exact ⟨k, by omega, projected, atomic _ _ _ commit⟩

/-- A retained worker's session provenance names the exact earlier source
commit of its immutable obligation row, from either source producer. -/
theorem workerSessionSourceHasHistory (r : Runner Original) (input : InputTrace) (boot : Boots r)
    (n id worker seq : Nat) (owed : OwedRecord)
    (stored : (world (r.state n)).dispatch.obligations id = some owed)
    (source : (r.state n).native.sessionProvenance id = some (worker, seq)) :
    ∃ m < n, (project r input).sourceCommit m = some (.session worker seq, owed.key, id) := by
  obtain ⟨workerRows, dutyRows⟩ := sessionRowsCommitted r input boot n
  obtain ⟨key, m, before, commit, row⟩ : ∃ key, ∃ m < n,
      (project r input).sourceCommit m = some (.session worker seq, key, id) ∧
        ∃ d, (world (r.state (m + 1))).dispatch.obligations id = some d ∧ d.key = key := by
    cases recorded : (r.state n).native.workerSources.sources id with
    | some entry =>
      obtain ⟨episode, key⟩ := entry
      have lookup : (r.state n).native.sessionProvenance id = some episode :=
        (congrArg (fun (row : Option (WorkerDueSource.Episode × EscalationKey)) =>
          (row.map Prod.fst).orElse (fun _ => (r.state n).native.duties.sourceFor id)) recorded).trans rfl
      have same : episode = (worker, seq) := Option.some.inj (lookup.symm.trans source)
      subst same
      exact ⟨key, workerRows id worker seq key recorded⟩
    | none =>
      have lookup : (r.state n).native.sessionProvenance id = (r.state n).native.duties.sourceFor id :=
        (congrArg (fun (row : Option (WorkerDueSource.Episode × EscalationKey)) =>
          (row.map Prod.fst).orElse (fun _ => (r.state n).native.duties.sourceFor id)) recorded).trans rfl
      obtain ⟨key, entry⟩ := sessionDutyEntry (lookup.symm.trans source)
      exact ⟨key, dutyRows id worker seq key entry⟩
  obtain ⟨d, later, belongs⟩ := row
  have persisted := (recordedWakeRowsPersist r (m + 1) n (by omega)).2.2 id d later
  have same : d = owed := Option.some.inj (persisted.symm.trans stored)
  have keyEq : owed.key = key := (congrArg OwedRecord.key same).symm.trans belongs
  refine ⟨m, before, ?_⟩
  rw [keyEq]
  exact commit

#print axioms workerSessionSourceHasHistory

end Engine.V7.Contracts.Proofs.R9

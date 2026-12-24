import Engine.RuleRunner

namespace Engine.V7.RuleRunner.WorkerAuthoringControl

noncomputable section

open Engine.V6 TimedFleet
open NativeDrain (Addr)
open OpaqueModeDrain (Mode)

private def key : EscalationKey := ⟨0, 0⟩
private def issue : Issue := { row := ⟨.in_progress, true, ⟨0, 0⟩⟩ }
private def oldRequest : V3.RequestKey := ⟨0, 11⟩
private def newRequest : V3.RequestKey := ⟨0, 12⟩
private def oldWork : V3.WorkRequest := ⟨11, 8⟩
private def newWork : V3.WorkRequest := ⟨12, 9⟩
private def oldDecision : AuthoredDecision := ⟨0, 5, key, 0, oldRequest, oldWork⟩
private def newDecision : AuthoredDecision := ⟨0, 6, key, 2, newRequest, newWork⟩
private def oldAddr : Addr := (.workDecision, 4)
private def newAddr : Addr := (.workDecision, 7)
private def oldStamp : OpaqueModeDrain.Effect := ⟨4, .workDecision, .a2, 0⟩
private def newStamp : OpaqueModeDrain.Effect := ⟨7, .workDecision, .a2, 2⟩
private def reservation : Admission.Reservation := ⟨3, key, issue.row.basis, .alreadyWorking⟩
private def originalClock : OwedRecord := ⟨key, 2, none⟩
private def incumbent : NativeDrain.CommittedWorker := ⟨4, oldDecision, originalClock⟩

private def before (merge : OpaqueMerge.State) : State := {
  merge
  mode := OpaqueModeDrain.initial .a2
  native := { limits := some {}, drain := { committedWorkers := [incumbent], rows := fun i => if i = 0 then
    { effects := put (fun _ => none) oldAddr (some oldStamp)
      receipts := put (fun _ => none) oldAddr (some 0) }
    else {} } }
  fleet := { now := 5, fleet := { occupied := [reservation], engine := { world := {
    dispatch := {
      issues := put (fun _ => none) 0 (some issue)
      work := fun i => if i = 0 then put (fun _ => none) oldRequest (some oldWork) else fun _ => none
      obligations := put (fun _ => none) 4 (some originalClock)
      decided := put (fun _ => none) 4 (some oldWork) }
    daemon := { slots := [0] }
    agents := { decisions := put (fun _ => none) 4 (some oldDecision) } } } } } }

private def fenced (s : State) (row : Issue) (old target : Mode) : State :=
  let control : NativeDrain.Control := { phase := .draining old target, epoch := row.modeEpoch + 1 }
  { s with
    fleet := NativeDrain.reflect s.fleet 0 row old control.epoch
    native := { s.native with
      drain := (s.native.drain.freezeWorkers s.fleet 0 control.epoch).setControl 0 control
      dutyDrain := ({} : Rules).afterNativeDutyDrain s 0 (NativeDrain.reflect s.fleet 0 row old control.epoch)
        (.fence 0 target) } }

private def completed (s : State) : State :=
  let ledger := s.native.drain
  let rows := (ledger.rows 0).dispose oldAddr .completed
  { s with native := { s.native with drain := ledger.setRows 0 rows } }

private def switched (s : State) (row : Issue) (mode : Mode) : State :=
  let control : NativeDrain.Control := { phase := .active mode, epoch := row.modeEpoch }
  { s with
    fleet := NativeDrain.reflect s.fleet 0 row mode row.modeEpoch
    native := { s.native with
      drain := s.native.drain.setControl 0 control
      dutyDrain := ({} : Rules).afterNativeDutyDrain s 0 (NativeDrain.reflect s.fleet 0 row mode row.modeEpoch)
        (.finishSwitch 0 row.modeEpoch mode) } }

private def down (merge : OpaqueMerge.State) : State := fenced (before merge) issue .a2 .a1
private def acknowledged (merge : OpaqueMerge.State) : State := completed (down merge)
private def cancelledReservation (merge : OpaqueMerge.State) : State :=
  let s := acknowledged merge
  let next := NativeDrain.writeWorkerRedecision s.fleet incumbent (some 10)
  let event := NativeDrain.Event.cancelWorkerReservation 0 8 incumbent (some 10)
  let record : NativeDrain.WorkerCancellation := ⟨incumbent, 1, some 10⟩
  { s with fleet := next, native := { s.native with
      drain := { s.native.drain with workerCancellations := put s.native.drain.workerCancellations 8 (some record) }
      dutyDrain := ({} : Rules).afterNativeDutyDrain s 0 next event } }
private def onA1 (merge : OpaqueMerge.State) : State :=
  switched (cancelledReservation merge) { issue with modeEpoch := 1 } .a1
private def returning (merge : OpaqueMerge.State) : State :=
  fenced (onA1 merge) { issue with modeEpoch := 1, stepless := false } .a1 .a2
private def returned (merge : OpaqueMerge.State) : State :=
  switched (returning merge) { issue with modeEpoch := 2, stepless := false } .a2

private theorem fenceEdge {s : State} (row : Issue) (old target : Mode)
    (unattached : s.modeIssue = none) (nogap : s.gap = none)
    (found : (NativeDrain.world s.fleet).dispatch.issues 0 = some row)
    (live : (s.native.drain.ledger s.fleet 0).process ≠ .crashed)
    (active : (s.native.drain.ledger s.fleet 0).phase = .active old) (mode : NativeDrain.issueMode row = old)
    (epoch : (s.native.drain.ledger s.fleet 0).epoch = row.modeEpoch) (different : target ≠ old) :
    Step {} s .dispatch (.drain (.fence 0 target)) (fenced s row old target) := by
  simpa only [fenced, nogap, Option.map_none] using
    (Step.drain (rules := {}) s rfl (.fence _ _ 0 row old target found live active mode epoch different)
      (by simp [State.keepsMode, unattached]) (Or.inr (Or.inr (by simp [unattached]))))

private theorem switchEdge {s : State} (row : Issue) (old target : Mode)
    (unattached : s.modeIssue = none) (nogap : s.gap = none)
    (found : (NativeDrain.world s.fleet).dispatch.issues 0 = some row)
    (live : (s.native.drain.ledger s.fleet 0).process ≠ .crashed)
    (phase : (s.native.drain.ledger s.fleet 0).phase = .draining old target)
    (epoch : (s.native.drain.ledger s.fleet 0).epoch = row.modeEpoch)
    (noHeld : ∀ id, ¬ NativeDrain.HeldPendingGrant s.fleet 0 id)
    (covered : (s.native.drain.ledger s.fleet 0).covered)
    (workers : s.native.drain.workerCovered s.fleet 0)
    (duties : ({} : Rules).permitsNativeDutyDrain s 0 (.finishSwitch 0 row.modeEpoch target)) :
    Step {} s .dispatch (.drain (.finishSwitch 0 row.modeEpoch target)) (switched s row target) := by
  let ledger := s.native.drain
  have same := ledger.handoverGrantsNoneHeld s.fleet 0 target row.modeEpoch noHeld
  have actual := NativeDrain.Step.finishSwitch ledger s.fleet 0 row old target row.modeEpoch
    found live phase epoch rfl (ledger.coveredAtSwitchOfNoneHeld _ _ _ covered noHeld workers)
  simpa only [switched, nogap, Option.map_none, same] using
    (Step.drain (rules := {}) s rfl actual
      (by simp [State.keepsMode, unattached]) (Or.inr (Or.inr (by simp [unattached]))) duties)

private theorem noPendingGrant (f : TimedFleet.State) (held : f.fleet.occupied = [reservation]) (id : Nat) :
    ¬ NativeDrain.HeldPendingGrant f 0 id := by
  rintro ⟨r, member, _, _, needsGrant, _⟩
  rw [held] at member
  obtain rfl := List.mem_singleton.mp member
  cases needsGrant

private theorem oldEffectCovered (s : State)
    (effects : (s.native.drain.rows 0).effects = put (fun _ => none) oldAddr (some oldStamp))
    (completion : (s.native.drain.rows 0).dispositions oldAddr = some .completed) :
    (s.native.drain.ledger s.fleet 0).covered := by
  intro address effect found
  change (s.native.drain.rows 0).effects address = some effect at found
  by_cases eq : address = oldAddr
  · subst address
    exact ⟨.completed, completion⟩
  · rw [effects] at found
    simp [put, eq] at found

private theorem noOldOpenDuty (merge : OpaqueMerge.State) (duty : NativeDuties.Duty) :
    NativeDutyDrain.eligible (before merge).fleet 0 duty = none := by
  cases found : NativeDutyDrain.eligible (before merge).fleet 0 duty with
  | none => rfl
  | some debt =>
    obtain ⟨_, _, _, openDuty⟩ := NativeDutyDrain.eligibleSource found
    cases duty with
    | work id =>
      obtain ⟨record, known, _, undecided⟩ := openDuty
      by_cases same : id = 4
      · subst id
        cases undecided
      · change put (fun _ => none) 4 (some originalClock) id = some record at known
        simp [put, same] at known
    | refusal => obtain ⟨_, known, _⟩ := openDuty; cases known
    | parent =>
      obtain ⟨_, _, ⟨_, known⟩, _⟩ := openDuty
      cases known

private theorem returnLegacyCovered (merge : OpaqueMerge.State) :
    (returning merge).native.dutyDrain.covered (returning merge).fleet 0 .a1 1 := trivial

private theorem roundTrip (merge : OpaqueMerge.State) :
    Step {} (before merge) .dispatch (.drain (.fence 0 .a1)) (down merge) ∧
    Step {} (down merge) .dispatch (.drain (.complete 0 oldAddr)) (acknowledged merge) ∧
    Step {} (acknowledged merge) .dispatch (.drain (.cancelWorkerReservation 0 8 incumbent (some 10)))
      (cancelledReservation merge) ∧
    Step {} (cancelledReservation merge) .dispatch (.drain (.finishSwitch 0 1 .a1)) (onA1 merge) ∧
    Step {} (onA1 merge) .dispatch (.drain (.fence 0 .a2)) (returning merge) ∧
    Step {} (returning merge) .dispatch (.drain (.finishSwitch 0 2 .a2)) (returned merge) := by
  refine ⟨fenceEdge issue .a2 .a1 rfl rfl rfl (by intro h; cases h) rfl rfl rfl (by decide), ?_, ?_,
    switchEdge { issue with modeEpoch := 1 } .a2 .a1 rfl rfl rfl (by intro h; cases h) rfl rfl
      (noPendingGrant _ rfl) (oldEffectCovered _ rfl rfl) (by
        intro w found
        have same : w = incumbent := List.mem_singleton.mp found
        subst w
        exact ⟨some 10, rfl⟩)
      (Or.inr (Or.inr (by
        constructor
        · intro duty _ absent
          rw [NativeDutyDrain.State.frozenCut rfl] at absent
          change (NativeDutyDrain.eligible (before merge).fleet 0 duty).orElse (fun _ => none) = some _ at absent
          rw [noOldOpenDuty merge duty] at absent
          cases absent
        · intro _ _ absent
          cases absent))),
    fenceEdge { issue with modeEpoch := 1, stepless := false } .a1 .a2 rfl rfl rfl
      (by intro h; cases h) rfl rfl rfl (by decide),
    switchEdge { issue with modeEpoch := 2, stepless := false } .a1 .a2 rfl rfl rfl
      (by intro h; cases h) rfl rfl (noPendingGrant _ rfl) (oldEffectCovered _ rfl rfl)
      (by intro _ absent; cases absent)
      (Or.inr (Or.inr (returnLegacyCovered merge)))⟩
  · let s := down merge
    have draining : NativeDrain.InDrain s.native.drain s.fleet 0 := by
      refine ⟨?_, Mode.a2, Mode.a1, rfl⟩
      exact (show OpaqueModeDrain.Process.running ≠ .crashed by decide)
    have opened : NativeDrain.Open s.native.drain 0 oldAddr oldStamp := by
      refine ⟨rfl, rfl, rfl, ?_⟩
      intro impossible
      cases impossible
    exact .drain s rfl (.complete _ _ 0 oldAddr oldStamp 0 draining opened rfl (show 0 < 1 by decide))
      (by intro i h; cases h) (Or.inr (Or.inl rfl))
  · let s := acknowledged merge
    have allowed : s.native.drain.workerCancellationEnabled s.fleet 0 8 incumbent (some 10) := by
      exact ⟨⟨(by intro impossible; cases impossible), .a2, .a1, rfl⟩, List.mem_cons_self ..,
        rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl,
        ⟨⟨_, rfl, rfl, Or.inl rfl⟩, by decide, rfl, rfl⟩⟩
    exact .drain s rfl (.cancelWorkerReservation _ _ 0 8 incumbent (some 10) allowed)
      (by intro _ impossible; cases impossible) (Or.inr (Or.inl rfl))

private theorem noOldAuthorization (merge : OpaqueMerge.State) :
    ¬ currentWorkerAuthorization (returned merge).native.drain (returned merge).fleet key 8 := by
  rintro ⟨_, _, _, _, _, row, decisionId, decision, found, authored, _, mode, _⟩
  have actual : ({ issue with modeEpoch := 2 } : Issue) = row := Option.some.inj found
  subst row
  change put (fun _ => none) 4 (some oldDecision) decisionId = some decision at authored
  by_cases same : decisionId = 4
  · subst decisionId
    have exactDecision : oldDecision = decision := Option.some.inj authored
    subst decision
    cases mode
  · simp [put, same] at authored

private theorem blocksOldWorker (merge : OpaqueMerge.State) (out : State) :
    ¬ Step {} (returned merge) .daemon (.fleet (.worker key 8)) out := by
  intro edge
  cases edge <;>
    (obtain ⟨t, native⟩ : ∃ t, ({} : Rules).permitsNativeFleet (returned merge) (.worker key 8) t :=
       ⟨_, by assumption⟩
     rcases native.2.2.2.2 with current | fault
     · exact noOldAuthorization merge current
     · cases fault)

private def withFreshReceipt (merge : OpaqueMerge.State) : State :=
  let s := returned merge
  let w := NativeDrain.world s.fleet
  let ledger := s.native.drain
  let row := ledger.rows 0
  { s with
    fleet := { s.fleet with fleet := { s.fleet.fleet with engine := { s.fleet.fleet.engine with world := {
      w with
      dispatch := { w.dispatch with
        decided := put w.dispatch.decided 7 (some newWork)
        work := fun i => if i = 0 then put (w.dispatch.work i) newRequest (some newWork) else w.dispatch.work i }
      agents := { w.agents with decisions := put w.agents.decisions 7 (some newDecision) } } } } }
    native := { s.native with drain := ledger.setRows 0 { row with
      effects := put row.effects newAddr (some newStamp)
      receipts := put row.receipts newAddr (some 2) } } }

private theorem freshAuthorization (merge : OpaqueMerge.State) :
    currentWorkerAuthorization (withFreshReceipt merge).native.drain (withFreshReceipt merge).fleet key 9 :=
  ⟨newRequest, newWork, rfl, rfl, rfl, { issue with modeEpoch := 2 }, 7, newDecision,
    rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl⟩

private def freshTicket : StartClock := ⟨key, .worker, 6⟩

private def authoredFleet (merge : OpaqueMerge.State) : TimedFleet.State :=
  let f := (withFreshReceipt merge).fleet
  let w := f.fleet.engine.world
  { f with
    fleet := { f.fleet with engine := { f.fleet.engine with world := { w with daemon := {
      w.daemon with
      attempts := put w.daemon.attempts 9 (some ⟨key, .worker, .pending⟩)
      workerTickets := put w.daemon.workerTickets 9 (some ⟨key, newRequest, newWork, 9, 2⟩) } } } }
    starts := put f.starts 9 (some freshTicket) }

private def freshAuthored (merge : OpaqueMerge.State) : State :=
  let s := withFreshReceipt merge
  let next := authoredFleet merge
  { s with fleet := next, native := s.native.captureFleet s.fleet (.worker key 9) next }

private theorem authorFresh (merge : OpaqueMerge.State) :
    Step {} (withFreshReceipt merge) .daemon (.fleet (.worker key 9)) (freshAuthored merge) := by
  let s := withFreshReceipt merge
  let t := authoredFleet merge
  let active : Issue := { issue with modeEpoch := 2 }
  have held : s.fleet.fleet.hasAdmittedSlot key := ⟨reservation, List.mem_cons_self .., rfl, Or.inl rfl⟩
  have native : TimedFleet.Step s.fleet .daemon (.worker key 9) t :=
    .worker _ _ _ _ (.engine _ _ _ _
      (.workerIntent _ key 9 active newRequest newWork rfl rfl (Or.inl rfl) (List.mem_cons_self ..)
        rfl rfl rfl rfl) trivial ⟨⟨0, rfl⟩, held⟩) rfl rfl
  have capture : ({} : Rules).permitsDrainFleet s (.worker key 9) t := by
    refine ⟨fun i row h => ⟨row, h, rfl, rfl⟩, ?_, ?_⟩
    · rintro i ⟨kind, id⟩ effect queued
      cases kind <;> try cases queued
      change (if decide (9 = id ∧ key.issue = i ∧ s.fleet.starts id = none) &&
          (t.starts id).any (fun ticket => decide (ticket.key = key)) then
        (NativeDrain.world s.fleet |>.dispatch.issues i).map
          (fun x => ⟨id, .start, NativeDrain.issueMode x, x.modeEpoch⟩) else none) = some effect at queued
      by_cases atId : id = 9
      · subst id
        by_cases atIssue : i = 0
        · subst i
          have exactEffect := Option.some.inj queued
          subst effect
          exact ⟨rfl, rfl, active, rfl, (by intro h; cases h), rfl, rfl, rfl, rfl⟩
        · simp [key, Ne.symm atIssue] at queued
      · simp [Ne.symm atId] at queued
    · rintro i ⟨kind, addr⟩ impossible
      cases kind <;> cases impossible
  exact .fleet s (.native native) (by intro i impossible; cases impossible) rfl trivial (Or.inl rfl)
    ⟨trivial, trivial, Rules.permitsEpochZero {} _ _ rfl,
      Or.inl ⟨active, rfl, rfl, rfl, rfl, rfl⟩, Or.inl (freshAuthorization merge)⟩ capture

/-- Two genuine switches leave the same issue/run key and old committed work.
The drain cancels the unstarted reservation and makes the original clock
available for redecision. Only a new authorization and attempt can launch. -/
theorem workerAuthorizationAfterRoundTrip (merge : OpaqueMerge.State) :
    Step {} (before merge) .dispatch (.drain (.fence 0 .a1)) (down merge) ∧
    Step {} (down merge) .dispatch (.drain (.complete 0 oldAddr)) (acknowledged merge) ∧
    Step {} (acknowledged merge) .dispatch (.drain (.cancelWorkerReservation 0 8 incumbent (some 10)))
      (cancelledReservation merge) ∧
    Step {} (cancelledReservation merge) .dispatch (.drain (.finishSwitch 0 1 .a1)) (onA1 merge) ∧
    Step {} (onA1 merge) .dispatch (.drain (.fence 0 .a2)) (returning merge) ∧
    Step {} (returning merge) .dispatch (.drain (.finishSwitch 0 2 .a2)) (returned merge) ∧
    (NativeDrain.world (returned merge).fleet).dispatch.work 0 oldRequest = some oldWork ∧
    (∀ out, ¬ Step {} (returned merge) .daemon (.fleet (.worker key 8)) out) ∧
    (NativeDrain.world (onA1 merge).fleet).dispatch.obligations 10 = some originalClock ∧
    (onA1 merge).native.drain.workerCancellations 8 = some ⟨incumbent, 1, some 10⟩ ∧
    currentWorkerAuthorization (withFreshReceipt merge).native.drain (withFreshReceipt merge).fleet key 9 ∧
    Step {} (withFreshReceipt merge) .daemon (.fleet (.worker key 9)) (freshAuthored merge) ∧
    (freshAuthored merge).fleet.pending 9 freshTicket ∧
    ((freshAuthored merge).native.drain.rows 0).dispositions oldAddr =
      ((returned merge).native.drain.rows 0).dispositions oldAddr := by
  obtain ⟨fence, complete, cancel, switch, reverse, finish⟩ := roundTrip merge
  exact ⟨fence, complete, cancel, switch, reverse, finish, rfl, blocksOldWorker merge, rfl, rfl,
    freshAuthorization merge, authorFresh merge, ⟨rfl, rfl, rfl⟩, rfl⟩

/-- The freshly returned obligation does not authorize a new decision
writer while the very same issue is still at the old mode's fence. -/
theorem preTicketSuccessorCannotWriteBeforeInstall (merge : OpaqueMerge.State)
    (next : TimedFleet.State) (authored : AuthoredDecision)
    (sameIssue : authored.key.issue = 0)
    (wrote : (NativeDrain.world next).agents.decisions 10 = some authored) :
    ¬ ({} : Rules).permitsDrainFleet (cancelledReservation merge)
      (.base (.engine (.engine (.workDecided 10)))) next := by
  let s := cancelledReservation merge
  let rowAtFence := { issue with modeEpoch := 1 }
  let stamp : OpaqueModeDrain.Effect := ⟨10, .workDecision, .a2, authored.modeEpoch⟩
  intro permitted
  have guard : s.native.drain.permitsFleet s.fleet (.base (.engine (.engine (.workDecided 10)))) next .original :=
    permitted
  have capture : NativeDrain.captureQueue s.native.drain s.fleet next
      (.base (.engine (.engine (.workDecided 10)))) 0 (.workDecision, 10) = some stamp := by
    change (if true && ((NativeDrain.world next).agents.decisions 10).any
      (fun d => decide (d.key.issue = 0)) then
      some ⟨10, .workDecision, .a2,
        (((NativeDrain.world next).agents.decisions 10).map AuthoredDecision.modeEpoch).getD 1⟩
      else none) = some stamp
    rw [wrote]
    simp [sameIssue, stamp]
  obtain ⟨_, _, candidate, stored, active⟩ := guard.2.1 0 (.workDecision, 10) stamp capture
  have exactRow : rowAtFence = candidate := Option.some.inj stored
  subst candidate
  have impossible := active.2.1
  cases impossible

#print axioms preTicketSuccessorCannotWriteBeforeInstall

/-- A matching pending ticket uses the existing two-owner start cancellation.
The numeric decision ID also cannot address the reserved attempt. -/
theorem preTicketCancellationExcludesTicketAndWrongIdentity (merge : OpaqueMerge.State) :
    let s := acknowledged merge
    let ticketed := { s.fleet with starts := put s.fleet.starts 8 (some freshTicket) }
    ¬ s.native.drain.workerCancellationEnabled ticketed 0 8 incumbent (some 10) ∧
      ¬ s.native.drain.workerCancellationEnabled s.fleet 0 4 incumbent (some 10) := by
  constructor
  · rintro ⟨_, _, _, _, _, ticket, _⟩
    cases ticket
  · rintro ⟨_, _, _, different, _⟩
    cases different

#print axioms preTicketCancellationExcludesTicketAndWrongIdentity

#print axioms workerAuthorizationAfterRoundTrip

end

end Engine.V7.RuleRunner.WorkerAuthoringControl

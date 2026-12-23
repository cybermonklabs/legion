import Engine.Proofs.R12b.RetryHistory

namespace Engine.V7.Proofs.R12b.ReportTrace

open Engine.V6 Contracts TimedFleet RetryTrace

private def key : EscalationKey := ⟨0, 0⟩
private def issue : Issue := { row := ⟨.in_progress, true, ⟨2, 0⟩⟩ }
private def request : V3.RequestKey := ⟨0, 1⟩
private def work : V3.WorkRequest := ⟨1, 9⟩
private def attempt : Attempt := ⟨key, .worker, .pending⟩
private def ticket : StartClock := ⟨key, .worker, 1⟩
private def startEvent : TimedFleet.Event := .worker key 9
private def reservation : Admission.Reservation := ⟨3, key, ⟨1, 0⟩, .needsGrant⟩

private def workerWorld (merge : OpaqueMerge.State) : World :=
  let w := world (recovered merge)
  { w with daemon := { w.daemon with
    attempts := put w.daemon.attempts 9 (some attempt)
    workerTickets := put w.daemon.workerTickets 9 (some ⟨key, request, work, 9, 0⟩) } }

private def workerFleet (merge : OpaqueMerge.State) : TimedFleet.State :=
  let s := (recovered merge).fleet
  { s with
    starts := put s.starts 9 (some ticket)
    fleet := { s.fleet with engine := { s.fleet.engine with world := workerWorld merge } } }

def stagedWorker (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := recovered merge
  let next := workerFleet merge
  { s with fleet := next, native := s.native.captureFleet s.fleet startEvent next }

private theorem queueCaptured (merge : OpaqueMerge.State) :
    Original.permitsDrainFleet (recovered merge) startEvent (workerFleet merge) := by
  let s := recovered merge
  refine ⟨fun _ row found => ⟨row, found, rfl, rfl⟩, ?_, ?_⟩
  · rintro i ⟨kind, id⟩ effect captured
    cases kind <;> try cases captured
    change (if decide (9 = id ∧ 0 = i ∧ s.fleet.starts id = none) &&
      ((workerFleet merge).starts id).any (fun ticket => decide (ticket.key = key)) then
      _ else none) = some effect at captured
    by_cases atId : id = 9
    · subst id
      by_cases atIssue : i = 0
      · subst i
        have exactEffect : (⟨9, .start, .a2, 0⟩ : OpaqueModeDrain.Effect) = effect := Option.some.inj captured
        subst effect
        exact ⟨rfl, rfl, issue, rfl, (by intro h; cases h), rfl, rfl, rfl, rfl⟩
      · simp [Ne.symm atIssue] at captured
    · simp [Ne.symm atId] at captured
  · rintro _ ⟨kind, _⟩ captured; cases kind <;> cases captured

/-- The report worker has a real authored and committed work request from the
configured retry history, with the exact captured decision receipt. -/
theorem stageAuthorizedWorker (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (recovered merge) .daemon (.fleet startEvent) (stagedWorker merge) := by
  let s := recovered merge
  let t := workerFleet merge
  have legal : TimedFleet.Step s.fleet .daemon startEvent t :=
    .worker _ key 9 _ (.engine _ _ _ _ (.workerIntent _ key 9 issue request work
      rfl rfl (Or.inl rfl) (List.mem_cons_self ..) rfl rfl rfl rfl) trivial
      ⟨⟨0, rfl⟩, ⟨reservation, List.mem_cons_self .., rfl, Or.inr ⟨⟨0, 2⟩, rfl⟩⟩⟩) rfl rfl
  exact .fleet _ (.native legal) (by intro _ h; cases h) rfl trivial (Or.inl rfl)
    ⟨trivial, trivial, Original.permitsEpochZero _ _ rfl,
      Or.inl ⟨issue, rfl, rfl, rfl, rfl, rfl⟩, Or.inl (recoveredWorkerAuthorization merge)⟩
    (queueCaptured merge)

#print axioms stageAuthorizedWorker

private def sentWorld (merge : OpaqueMerge.State) : World :=
  let w := world (stagedWorker merge)
  { w with daemon := { w.daemon with runtimeOutbox := put w.daemon.runtimeOutbox 9 (some key) } }

private def sentFleet (merge : OpaqueMerge.State) : TimedFleet.State :=
  let s := (stagedWorker merge).fleet
  { s with sent := put s.sent 9 (some ())
           fleet := { s.fleet with engine := { s.fleet.engine with world := sentWorld merge } } }

private def sent (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := stagedWorker merge
  let t := sentFleet merge
  { s with fleet := t, native := s.native.captureFleet s.fleet (.send 9) t }

private theorem sendCapture (merge : OpaqueMerge.State) :
    Original.permitsDrainFleet (stagedWorker merge) (.send 9) (sentFleet merge) := by
  refine ⟨fun _ row found => ⟨row, found, rfl, rfl⟩, ?_, ?_⟩
  · rintro i ⟨kind, id⟩ effect queued
    cases kind <;> try cases queued
    by_cases atId : id = 9
    · subst id
      by_cases atIssue : i = 0
      · subst i
        have exactEffect : (⟨9, .executionGrant, .a2, 0⟩ : OpaqueModeDrain.Effect) = effect :=
          Option.some.inj queued
        subst effect
        exact ⟨rfl, rfl, issue, rfl, (by intro h; cases h), rfl, rfl, rfl, rfl⟩
      · have pending : (NativeDrain.world (stagedWorker merge).fleet).daemon.attempts 9 = some attempt := rfl
        simp only [NativeDrain.captureQueue, pending] at queued
        cases old : ((stagedWorker merge).native.drain.rows i).effects (.start, 9) <;>
          simp [key, attempt, Ne.symm atIssue] at queued
    · simp [NativeDrain.captureQueue, atId] at queued
  · rintro i ⟨kind, id⟩ wrote
    cases kind <;> try cases wrote
    by_cases atId : id = 9
    · subst id
      have atIssue : i = 0 := by
        change decide (0 = i ∧ some key = some key) = true at wrote
        simpa [eq_comm] using wrote
      subst i
      refine ⟨?_, fun _ => rfl⟩
      intro effect found
      have exactEffect : (⟨9, .start, .a2, 0⟩ : OpaqueModeDrain.Effect) = effect := Option.some.inj found
      subst effect
      exact ⟨issue, rfl, Or.inl ⟨(by intro h; cases h), rfl, rfl, rfl, rfl⟩, rfl, rfl, rfl⟩
    · simp [NativeDrain.captureCommit, Ne.symm atId] at wrote

private theorem sendsWorker (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (stagedWorker merge) .daemon (.fleet (.send 9)) (sent merge) := by
  have actual : TimedFleet.Step (stagedWorker merge).fleet .daemon (.send 9) (sentFleet merge) :=
    .send _ _ ticket _ ⟨rfl, rfl, rfl⟩ (.engine _ _ _ _ (.engine _ _ _ _
      (.sendStart _ 9 attempt issue rfl rfl rfl rfl) rfl) trivial ⟨0, rfl⟩)
  refine .fleet _ (.native actual) (by intro _ h; cases h) rfl (Or.inl rfl) (Or.inl rfl)
    ⟨trivial, trivial, ?_⟩ (sendCapture merge)
  intro a found
  have same : attempt = a := Option.some.inj found
  subst a
  exact ⟨Or.inl ⟨issue, rfl, rfl, Or.inl rfl⟩, Original.permitsEpochZero _ _ rfl⟩

private def buffered (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := sent merge
  { s with native := s.native.ingest s.fleet.now (.ready 9) }

private def runningWorld (merge : OpaqueMerge.State) : World :=
  let w := world (buffered merge)
  { w with daemon := { w.daemon with attempts := put w.daemon.attempts 9 (some ⟨key, .worker, .running⟩) } }

private def readyFleet (merge : OpaqueMerge.State) : TimedFleet.State :=
  NativeTiming.acceptReady (buffered merge).fleet 9 ticket (runningWorld merge)

private theorem readyCapture (merge : OpaqueMerge.State) :
    Original.permitsDrainFleet (buffered merge) (.connected 9) (readyFleet merge) := by
  refine ⟨fun _ row found => ⟨row, found, rfl, rfl⟩, ?_, ?_⟩
  · rintro _ ⟨kind, _⟩ _ queued; cases kind <;> cases queued
  · rintro i ⟨kind, id⟩ wrote
    cases kind <;> try cases wrote
    by_cases atId : id = 9
    · subst id
      have atIssue : i = 0 := by
        change decide (0 = i ∧ some (⟨key, .worker, .running⟩ : Attempt) =
          some ⟨key, .worker, .running⟩) = true at wrote
        simpa [eq_comm] using wrote
      subst i
      refine ⟨?_, fun _ => rfl⟩
      intro effect found
      have exactEffect : (⟨9, .executionGrant, .a2, 0⟩ : OpaqueModeDrain.Effect) = effect :=
        Option.some.inj found
      subst effect
      exact ⟨issue, rfl, Or.inl ⟨(by intro h; cases h), rfl, rfl, rfl, rfl⟩, rfl, rfl, rfl⟩
    · simp [NativeDrain.captureCommit, Ne.symm atId] at wrote

def runningWorker (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := buffered merge
  let t := readyFleet merge
  { s with fleet := t, native := { s.native.captureFleet s.fleet (.connected 9) t with pendingInput := none } }

private theorem acceptsWorker (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (buffered merge) .daemon (.acceptReady 9) (runningWorker merge) := by
  have allowed : Original.authorizesReady (buffered merge) ticket :=
    ⟨Or.inl ⟨issue, rfl, rfl, Or.inl rfl⟩, Or.inr (Original.permitsEpochZero _ _ rfl)⟩
  have actual : Move (sentWorld merge) .daemon (.receiveRunning 9) (runningWorld merge) :=
    .receiveRunning _ _ attempt issue rfl rfl rfl rfl rfl
  exact .acceptReady _ _ _ _ rfl ⟨rfl, rfl, rfl⟩ rfl allowed (by change 0 < 1; decide)
    actual (by intro _ h; cases h) (readyCapture merge)

theorem authorizedWorkerFromCommittedWork (merge : OpaqueMerge.State) :
    RuleRunner.Path Original (recovered merge) (runningWorker merge) ∧
      (world (runningWorker merge)).daemon.attempts 9 = some ⟨key, .worker, .running⟩ ∧
      (world (runningWorker merge)).dispatch.work 0 request = some work := by
  exact ⟨.next (.next (.next (.next .initial (stageAuthorizedWorker merge))
    (sendsWorker merge)) (.ingress _ _ rfl)) (acceptsWorker merge), rfl, rfl⟩

#print axioms authorizedWorkerFromCommittedWork

end Engine.V7.Proofs.R12b.ReportTrace

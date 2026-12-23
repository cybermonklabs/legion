import Engine.Proofs.R12a.GrantReady

namespace Engine.V7.Contracts.Proofs.R12a

open Engine.V6 TimedFleet

private def key : EscalationKey := ⟨0, 0⟩
private def row : Issue := { row := ⟨.in_progress, true, ⟨2, 0⟩⟩ }
private def request : V3.RequestKey := ⟨0, 0⟩
private def work : V3.WorkRequest := ⟨0, 4⟩
private def authored : AuthoredDecision := ⟨0, 3, key, 0, request, work⟩
private def choiceOwed : OwedRecord := ⟨key, 0, 1⟩
private def commitDuty : DispatchDuty := .commit 0 request

private def choiceOpened (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := architectRunning merge
  { s with fleet := NativeChoice.openOwed s.fleet key 4 0 1
           native := { s.native with choice := s.native.choice.openChoice key 4 } }

private def choiceTaken (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := choiceOpened merge
  { s with native := { s.native with duties := { s.native.duties with
    reads := put s.native.duties.reads (.work 4, 3) (some key) } } }

private def capture (s : RuleRunner.State) (act : Fleet.Action) (f : Fleet.State) : RuleRunner.State :=
  let t := s.fleet.afterBase act f
  { s with fleet := t, native := s.native.captureFleet s.fleet (.base act) t }

private def workAuthored (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := choiceTaken merge
  let f := fleet s
  let w := world s
  capture s (.engine (.engine (.workDecided 4))) { f with engine := { f.engine with world :=
    { w with agents := { w.agents with decisions := put w.agents.decisions 4 (some authored) } } } }

private def sent (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := workAuthored merge
  let f := fleet s
  capture s (.work (.enqueue 6 commitDuty)) (f.applyWork
    { f.work with requests := put f.work.requests 6 (some commitDuty) })

private def processed (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := sent merge
  let f := fleet s
  let w := world s
  let updated : V3.WorkRecord := put (w.dispatch.work 0) request (some work)
  let next := { w with dispatch := { w.dispatch with
    work := fun i => if i = 0 then updated else w.dispatch.work i
    decided := put w.dispatch.decided 4 (some work) } }
  capture s (.work (.answer 6)) (f.applyWork
    { f.work with engine := { f.engine with world := next }, replies := put f.work.replies 6 (some .committed) })

private theorem readyAtConnected (merge : OpaqueMerge.State) :
    NativeChoice.ready (architectRunning merge).fleet key := by
  refine ⟨⟨⟨row, rfl, rfl, Or.inl rfl⟩, ⟨_, List.mem_cons_self .., rfl, Or.inr ⟨_, rfl⟩⟩,
    ?_, ?_, ?_⟩, ⟨3, (architectReadyFromSent merge).2.2⟩⟩
  · intro _ _ absent
    cases absent
  · intro _ _ absent
    cases absent
  · intro duty h
    cases duty with
    | work id => obtain ⟨owed, absent, _, _⟩ := h; cases absent
    | refusal id => obtain ⟨owed, absent, _, _⟩ := h; cases absent
    | parent id => obtain ⟨_, _, ⟨owed, absent⟩, _, _⟩ := h; cases absent

private theorem firstChoiceAndIntake (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (architectRunning merge) .dispatch (.openChoice key 4) (choiceOpened merge) ∧
    RuleRunner.Step Original (choiceOpened merge) .daemon (.dutyInput (.work 4) 3) (choiceTaken merge) := by
  let s := architectRunning merge
  let q := choiceOpened merge
  let t := choiceTaken merge
  have ready := readyAtConnected merge
  have candidate : s.native.choice.candidate key 0 := by
    refine Or.inr ⟨ready, ?_, ?_, rfl⟩
    · intro old
      obtain ⟨_, id, auth, _⟩ := old
      cases auth
    · intro first pending
      repeat' first
      | exact pending
      | rcases pending with ⟨pending, _⟩ | ⟨⟨_, id, absent, _⟩, _, _, _⟩ <;> try cases absent
  have delivered : NativeDuties.Step q.native.duties q.fleet q.native.finalization .daemon
      (.delivery (.work 4) 3) t.native.duties t.fleet t.native.finalization :=
    .delivery _ _ _ _ _ key ⟨choiceOwed, rfl, rfl, rfl⟩ ⟨row, rfl, rfl, Or.inl rfl⟩
      (architectReadyFromSent merge).2.2 ⟨rfl, trivial⟩
  exact ⟨.openChoice _ key 4 0 {} rfl candidate ready ⟨rfl, rfl⟩ rfl,
    .dutyInput _ (.deliver delivered) (by intro _ h; cases h)⟩

private theorem workDecision (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (choiceTaken merge) .agent
      (.fleet (.base (.engine (.engine (.workDecided 4))))) (workAuthored merge) := by
  let s := choiceTaken merge
  let t := workAuthored merge
  let act : Fleet.Action := .engine (.engine (.workDecided 4))
  have auth : (world s).decisionMayCommit authored row :=
    ⟨rfl, rfl, rfl, rfl, (architectReadyFromSent merge).2.2⟩
  have core : Move (world s) .agent (.workDecided 4) (world t) :=
    .decideWork _ 4 choiceOwed row authored rfl rfl rfl auth rfl
  have fstep : Fleet.Step s.fleet.fleet .agent act t.fleet.fleet :=
    .engine _ _ _ _ (.engine _ _ _ _ core rfl) trivial trivial
  have guard : Original.permitsDrainFleet s (.base act) t.fleet := by
    change s.native.drain.permitsFleet s.fleet (.base act) t.fleet .original
    refine ⟨fun _ x found => ⟨x, found, rfl, rfl⟩, ?_, ?_⟩
    · rintro i ⟨kind, id⟩ stamp captured
      cases kind <;> try cases captured
      have authoredHere : (decide (4 = id ∧ (world s).agents.decisions id = none) &&
          ((world t).agents.decisions id).any (fun d => decide (d.key.issue = i))) = true := by
        change (if (decide (4 = id ∧ (world s).agents.decisions id = none) &&
          ((world t).agents.decisions id).any (fun d => decide (d.key.issue = i))) then _ else none) =
          some stamp at captured
        split at captured
        · assumption
        · cases captured
      have numbered : 4 = id := by
        by_cases same : 4 = id
        · exact same
        · simp [same] at authoredHere
      subst id
      have here : i = 0 := by
        change decide (0 = i) = true at authoredHere
        exact (of_decide_eq_true authoredHere).symm
      subst i
      have exactStamp := Option.some.inj captured
      subst stamp
      exact ⟨rfl, rfl, row, rfl, ⟨(by intro impossible; cases impossible), rfl, rfl, rfl, rfl⟩⟩
    · rintro _ ⟨kind, _⟩ impossible
      cases kind <;> cases impossible
  exact .fleet s (.native (.base _ _ _ _ fstep trivial trivial))
    (by intro _ impossible; cases impossible) rfl trivial (Or.inl rfl) ⟨trivial, trivial⟩ guard

private theorem exactRequest (merge : OpaqueMerge.State) : commitDuty.effect.ready (world (workAuthored merge)) := by
  exact ⟨4, choiceOwed, row, authored, put (fun _ => none) request (some work),
    rfl, rfl, rfl, rfl, rfl, rfl, ⟨rfl, rfl, rfl, rfl, (architectReadyFromSent merge).2.2⟩, rfl, rfl⟩

private theorem queueWork (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (workAuthored merge) .daemon (.fleet (.base (.work (.enqueue 6 commitDuty)))) (sent merge) := by
  let s := workAuthored merge
  let t := sent merge
  let act : Fleet.Action := .work (.enqueue 6 commitDuty)
  have fstep : Fleet.Step s.fleet.fleet .daemon act t.fleet.fleet :=
    .work _ _ _ _ (.enqueue _ 6 commitDuty (exactRequest merge) rfl) trivial
  have permit : Original.permitsDrainFleet s (.base act) t.fleet := by
    change s.native.drain.permitsFleet s.fleet (.base act) t.fleet .original
    refine ⟨fun _ x found => ⟨x, found, rfl, rfl⟩, ?_, ?_⟩
    · rintro _ ⟨kind, _⟩ _ impossible
      cases kind <;> cases impossible
    · rintro _ ⟨kind, _⟩ impossible
      cases kind <;> cases impossible
  exact .fleet s (.native (.base _ _ _ _ fstep trivial trivial))
    (by intro _ impossible; cases impossible) rfl trivial (Or.inl rfl) ⟨trivial, trivial⟩ permit

theorem configuredFirstWorkRequest (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (architectRunning merge) .dispatch (.openChoice key 4) (choiceOpened merge) ∧
    RuleRunner.Step Original (choiceOpened merge) .daemon (.dutyInput (.work 4) 3) (choiceTaken merge) ∧
    RuleRunner.Step Original (choiceTaken merge) .agent
      (.fleet (.base (.engine (.engine (.workDecided 4))))) (workAuthored merge) ∧
    RuleRunner.Step Original (workAuthored merge) .daemon (.fleet (.base (.work (.enqueue 6 commitDuty)))) (sent merge) ∧
    commitDuty.effect.ready (world (sent merge)) :=
  ⟨(firstChoiceAndIntake merge).1, (firstChoiceAndIntake merge).2, workDecision merge, queueWork merge, exactRequest merge⟩

#print axioms configuredFirstWorkRequest

theorem configuredFirstWorkCommit (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (sent merge) .dispatch (.fleet (.base (.work (.answer 6)))) (processed merge) ∧
    (world (processed merge)).dispatch.work 0 request = some work := by
  let s := sent merge
  let t := processed merge
  let act : Fleet.Action := .work (.answer 6)
  let updated : V3.WorkRecord := put ((world s).dispatch.work 0) request (some work)
  have core : Move (world s) .dispatch (.workCommitted 0 request) (world t) :=
    .commitWork _ 4 authored choiceOwed row updated rfl rfl rfl rfl
      ⟨rfl, rfl, rfl, rfl, (architectReadyFromSent merge).2.2⟩ rfl rfl
  have fstep : Fleet.Step s.fleet.fleet .dispatch act t.fleet.fleet :=
    .work _ _ _ _ (.execute _ 6 commitDuty _ rfl rfl core) trivial
  have permit : Original.permitsDrainFleet s (.base act) t.fleet := by
    change s.native.drain.permitsFleet s.fleet (.base act) t.fleet .original
    refine ⟨fun _ x found => ⟨x, found, rfl, rfl⟩, ?_, ?_⟩
    · rintro _ ⟨kind, _⟩ _ impossible
      cases kind <;> cases impossible
    · rintro i ⟨kind, id⟩ taken
      cases kind <;> try cases taken
      by_cases numbered : id = 4
      · subst id
        have here : i = 0 := by
          change decide (0 = i ∧ 0 = i ∧ request = request ∧
            (world s).dispatch.decided 4 = none ∧ (world t).dispatch.decided 4 = some work) = true at taken
          exact (of_decide_eq_true taken).1.symm
        subst i
        refine ⟨?_, fun _ => rfl⟩
        intro stamp openRow
        have identified := Option.some.inj openRow
        subst stamp
        exact ⟨row, rfl, Or.inl ⟨(by intro impossible; cases impossible), rfl, rfl, rfl, rfl⟩,
          rfl, rfl, trivial⟩
      · have absent : (world s).agents.decisions id = none := by
          change put (fun _ => none) 4 (some authored) id = none
          simp [put, numbered]
        have requestAt : s.fleet.fleet.workRequests 6 = some commitDuty := rfl
        simp [NativeDrain.captureCommit, NativeDrain.world, act, absent, requestAt, commitDuty] at taken
  exact ⟨.fleet s (.native (.base _ _ _ _ fstep trivial trivial))
    (by intro _ impossible; cases impossible) rfl trivial (Or.inl rfl) ⟨trivial, trivial⟩ permit,
    rfl⟩

#print axioms configuredFirstWorkCommit

private def workerClock : StartClock := ⟨key, .worker, 1⟩
private def pendingWorker : Attempt := ⟨key, .worker, .pending⟩

private def sample (s : RuleRunner.State) (e : TimedFleet.Event) (f : TimedFleet.State) : RuleRunner.State :=
  { s with fleet := f, native := s.native.captureFleet s.fleet e f }

private def workerPending (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := processed merge
  let f := fleet s
  let w := world s
  sample s (.worker key 4) { s.fleet with
    fleet := { f with engine := { f.engine with world := { w with daemon := { w.daemon with
      attempts := put w.daemon.attempts 4 (some pendingWorker) } } } }
    starts := put s.fleet.starts 4 (some workerClock) }

private def workerSent (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := workerPending merge
  let f := fleet s
  let w := world s
  sample s (.send 4) { s.fleet with
    fleet := { f with engine := { f.engine with world := { w with daemon := { w.daemon with
      runtimeOutbox := put w.daemon.runtimeOutbox 4 (some key) } } } }
    sent := put s.fleet.sent 4 (some ()) }

private theorem workerIntentStep (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (processed merge) .daemon (.fleet (.worker key 4)) (workerPending merge) := by
  let s := processed merge
  let t := workerPending merge
  have slot : (fleet s).hasAdmittedSlot key := ⟨_, List.mem_cons_self .., rfl, Or.inr ⟨_, rfl⟩⟩
  have worker : TimedFleet.Step s.fleet .daemon (.worker key 4) t.fleet :=
    .worker _ _ _ _ (.engine _ _ _ _ (.workerIntent _ key 4 row request work rfl rfl (Or.inl rfl)
      (List.mem_cons_self ..) (configuredFirstWorkCommit merge).2 rfl rfl rfl) trivial ⟨⟨0, rfl⟩, slot⟩) rfl rfl
  have guard : Original.permitsDrainFleet s (.worker key 4) t.fleet := by
    change s.native.drain.permitsFleet s.fleet (.worker key 4) t.fleet .original
    refine ⟨fun _ x found => ⟨x, found, rfl, rfl⟩, ?_, ?_⟩
    · rintro i ⟨kind, id⟩ effect queued
      cases kind <;> try cases queued
      have authorized : (decide (4 = id ∧ 0 = i ∧ s.fleet.starts id = none) &&
          (t.fleet.starts id).any (fun ticket => decide (ticket.key = key))) = true := by
        change (if (decide (4 = id ∧ 0 = i ∧ s.fleet.starts id = none) &&
          (t.fleet.starts id).any (fun ticket => decide (ticket.key = key))) then _ else none) = some effect at queued
        split at queued
        · assumption
        · cases queued
      have numbered : 4 = id := by
        by_cases same : 4 = id
        · exact same
        · simp [same] at authorized
      have issue : 0 = i := by
        by_cases same : 0 = i
        · exact same
        · simp [same] at authorized
      subst id; subst i
      cases Option.some.inj queued
      exact ⟨rfl, rfl, row, rfl, ⟨(by intro impossible; cases impossible), rfl, rfl, rfl, rfl⟩⟩
    · rintro _ ⟨kind, _⟩ impossible
      cases kind <;> cases impossible
  exact .fleet s (.native worker) (by intro _ impossible; cases impossible) rfl trivial (Or.inl rfl)
    ⟨trivial, trivial, RuleRunner.Rules.permitsEpochZero _ _ _ rfl⟩ guard

private theorem workerSendStep (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (workerPending merge) .daemon (.fleet (.send 4)) (workerSent merge) := by
  let s := workerPending merge
  let t := workerSent merge
  have worker : TimedFleet.Step s.fleet .daemon (.send 4) t.fleet :=
    .send _ _ workerClock _ ⟨rfl, rfl, rfl⟩ (.engine _ _ _ _ (.engine _ _ _ _
      (.sendStart _ 4 pendingWorker row rfl rfl rfl rfl) rfl) trivial ⟨0, rfl⟩)
  have guard : Original.permitsDrainFleet s (.send 4) t.fleet := by
    change s.native.drain.permitsFleet s.fleet (.send 4) t.fleet .original
    refine ⟨fun _ x found => ⟨x, found, rfl, rfl⟩, ?_, ?_⟩
    · rintro i ⟨kind, id⟩ effect queued
      cases kind <;> try cases queued
      by_cases atId : id = 4
      · subst id
        by_cases atIssue : i = 0
        · subst i
          cases Option.some.inj queued
          exact ⟨rfl, rfl, row, rfl, ⟨(by intro impossible; cases impossible), rfl, rfl, rfl, rfl⟩⟩
        · have prior : (NativeDrain.world s.fleet).daemon.attempts 4 = some pendingWorker := rfl
          cases saved : (s.native.drain.rows i).effects (.start, 4) with
          | none => simp [NativeDrain.captureQueue, prior, saved] at queued
          | some intent => simp [NativeDrain.captureQueue, prior, saved, pendingWorker, key, Ne.symm atIssue] at queued
      · simp [NativeDrain.captureQueue, atId] at queued
    · rintro i ⟨kind, id⟩ taken
      cases kind <;> try cases taken
      have atId : id = 4 := by
        by_cases same : id = 4
        · exact same
        · simp [NativeDrain.captureCommit, Ne.symm same] at taken
      subst id
      have atIssue : i = 0 := by
        change decide (0 = i ∧ some key = some key) = true at taken
        exact (of_decide_eq_true taken).1.symm
      subst i
      refine ⟨?_, fun _ => rfl⟩
      intro effect found
      cases Option.some.inj found
      exact ⟨row, rfl, Or.inl ⟨(by intro impossible; cases impossible), rfl, rfl, rfl, rfl⟩, rfl, rfl, rfl⟩
  have native : Original.permitsNativeFleet s (.send 4) t.fleet := by
    refine ⟨trivial, trivial, fun attempt found => ?_⟩
    cases Option.some.inj found
    exact ⟨Or.inl ⟨row, rfl, rfl, Or.inl rfl⟩, RuleRunner.Rules.permitsEpochZero _ _ _ rfl⟩
  exact .fleet s (.native worker) (by intro _ impossible; cases impossible) rfl
    (RuleRunner.originalPermitsFleetEvent rfl s (.send 4)) (Or.inl rfl) native guard

theorem configuredFirstWorkerSend (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (processed merge) .daemon (.fleet (.worker key 4)) (workerPending merge) ∧
      RuleRunner.Step Original (workerPending merge) .daemon (.fleet (.send 4)) (workerSent merge) ∧
      (timed (workerSent merge)).sent 4 = some () ∧ (world (workerSent merge)).daemon.runtimeOutbox 4 = some key :=
  ⟨workerIntentStep merge, workerSendStep merge, rfl, rfl⟩

#print axioms configuredFirstWorkerSend

private def bufferedWorker (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := workerSent merge
  { s with native := s.native.ingest s.fleet.now (.ready 4) }

private def workerReadyWorld (s : RuleRunner.State) : World :=
  let w := world s
  { w with daemon := { w.daemon with
    attempts := put w.daemon.attempts 4 (some { pendingWorker with phase := .running }) } }

private def runningWorker (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := bufferedWorker merge
  let f := NativeTiming.acceptReady s.fleet 4 workerClock (workerReadyWorld s)
  { s with fleet := f, native := { s.native.captureFleet s.fleet (.connected 4) f with pendingInput := none } }

theorem configuredFirstWorkerReady (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (workerSent merge) .daemon (.ingress (.ready 4)) (bufferedWorker merge) ∧
      RuleRunner.Step Original (bufferedWorker merge) .daemon (.acceptReady 4) (runningWorker merge) ∧
      (world (runningWorker merge)).daemon.attempts 4 = some ⟨key, .worker, .running⟩ := by
  let s := bufferedWorker merge
  let t := runningWorker merge
  have runtime : Move (world s) .daemon (.receiveRunning 4) (workerReadyWorld s) :=
    .receiveRunning _ 4 pendingWorker row rfl rfl rfl rfl rfl
  have drain : Original.permitsDrainFleet s (.connected 4) t.fleet := by
    change s.native.drain.permitsFleet s.fleet (.connected 4) t.fleet .original
    refine ⟨fun _ x found => ⟨x, found, rfl, rfl⟩, ?_, ?_⟩
    · rintro _ ⟨kind, _⟩ _ impossible
      cases kind <;> cases impossible
    · rintro i ⟨kind, id⟩ taken
      cases kind <;> try cases taken
      have atId : id = 4 := by
        by_cases same : id = 4
        · exact same
        · simp [NativeDrain.captureCommit, Ne.symm same] at taken
      subst id
      have atIssue : i = 0 := by
        change decide (0 = i ∧ some ({ pendingWorker with phase := .running }) =
          some ({ pendingWorker with phase := .running })) = true at taken
        exact (of_decide_eq_true taken).1.symm
      subst i
      refine ⟨?_, fun _ => rfl⟩
      intro effect queued
      cases Option.some.inj queued
      exact ⟨row, rfl, Or.inl ⟨(by intro impossible; cases impossible), rfl, rfl, rfl, rfl⟩, rfl, rfl, rfl⟩
  refine ⟨.ingress _ _ rfl, ?_, rfl⟩
  exact .acceptReady s 4 workerClock (workerReadyWorld s) rfl ⟨rfl, rfl, rfl⟩ rfl
    ⟨Or.inl ⟨row, rfl, rfl, Or.inl rfl⟩, Or.inr (RuleRunner.Rules.permitsEpochZero _ _ _ rfl)⟩
    (by change 0 < 1; decide) runtime (by intro _ missing; cases missing) drain

private def workerReport : AuthoredReport := ⟨key, 4, 7, .workReady, 0, request, 1⟩

private def reportAuthored (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := runningWorker merge
  let f := fleet s
  let w := world s
  capture s (.engine (.engine (.reportAuthored 0))) { f with engine := { f.engine with world := { w with
    agents := { w.agents with reports := put w.agents.reports 0 (some workerReport) } } } }

private def reportQueued (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := reportAuthored merge
  let f := fleet s
  capture s (.work (.enqueue 8 (.deliver 0))) (f.applyWork
    { f.work with requests := put f.work.requests 8 (some (.deliver 0)) })

def workerReportFork (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := reportQueued merge
  let f := fleet s
  let w := world s
  capture s (.engine (.engine (.attemptEnded 4))) { f with engine := { f.engine with world := { w with
    daemon := { w.daemon with attempts := put w.daemon.attempts 4 (some ⟨key, .worker, .ended⟩) } } } }

private theorem workerReportAuthored (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (runningWorker merge) .agent (.fleet (.base (.engine (.engine (.reportAuthored 0)))))
      (reportAuthored merge) := by
  let s := runningWorker merge
  let t := reportAuthored merge
  let action : Fleet.Action := .engine (.engine (.reportAuthored 0))
  have step : Fleet.Step s.fleet.fleet .agent action t.fleet.fleet :=
    .engine _ _ _ _ (.engine _ _ _ _ (.authorReport _ 0 workerReport ⟨_, rfl, rfl, rfl⟩ row
      rfl rfl rfl rfl rfl) rfl) trivial trivial
  have drain : Original.permitsDrainFleet s (.base action) t.fleet := by
    change s.native.drain.permitsFleet s.fleet (.base action) t.fleet .original
    refine ⟨fun _ x found => ⟨x, found, rfl, rfl⟩, ?_, ?_⟩
    · rintro i ⟨kind, id⟩ effect queued
      cases kind <;> try cases queued
      have guard : (decide (0 = id ∧ (world s).agents.reports id = none) &&
          ((world t).agents.reports id).any (fun report => decide (report.key.issue = i))) = true := by
        change (if (decide (0 = id ∧ (world s).agents.reports id = none) &&
          ((world t).agents.reports id).any (fun report => decide (report.key.issue = i))) then _ else none) =
          some effect at queued
        split at queued
        · assumption
        · cases queued
      have idIsZero : 0 = id := by
        by_cases same : 0 = id
        · exact same
        · simp [same] at guard
      subst id
      have issueIsZero : i = 0 := by
        change decide (0 = i) = true at guard
        exact (of_decide_eq_true guard).symm
      subst i
      cases Option.some.inj queued
      exact ⟨rfl, rfl, row, rfl, ⟨(by intro impossible; cases impossible), rfl, rfl, rfl, rfl⟩⟩
    · rintro _ ⟨kind, _⟩ impossible
      cases kind <;> cases impossible
  exact .fleet s (.native (.base _ _ _ _ step trivial trivial))
    (by intro _ impossible; cases impossible) rfl trivial (Or.inl rfl) ⟨trivial, trivial⟩ drain

private theorem workerReportEnqueued (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (reportAuthored merge) .daemon
      (.fleet (.base (.work (.enqueue 8 (.deliver 0))))) (reportQueued merge) := by
  let s := reportAuthored merge
  let t := reportQueued merge
  let action : Fleet.Action := .work (.enqueue 8 (.deliver 0))
  have ready : (EngineDuty.deliverReport 0).ready (world s) :=
    ⟨workerReport, row, rfl, rfl, rfl, rfl, rfl, ⟨rfl, rfl, rfl, rfl, Or.inl rfl⟩⟩
  have step : Fleet.Step s.fleet.fleet .daemon action t.fleet.fleet :=
    .work _ _ _ _ (.enqueue _ 8 (.deliver 0) ready rfl) trivial
  have drain : Original.permitsDrainFleet s (.base action) t.fleet := by
    change s.native.drain.permitsFleet s.fleet (.base action) t.fleet .original
    refine ⟨fun _ x found => ⟨x, found, rfl, rfl⟩, ?_, ?_⟩
    · rintro _ ⟨kind, _⟩ _ impossible
      cases kind <;> cases impossible
    · rintro _ ⟨kind, _⟩ impossible
      cases kind <;> cases impossible
  exact .fleet s (.native (.base _ _ _ _ step trivial trivial))
    (by intro _ impossible; cases impossible) rfl trivial (Or.inl rfl) ⟨trivial, trivial⟩ drain

theorem configuredLateReportCut (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (runningWorker merge) .agent (.fleet (.base (.engine (.engine (.reportAuthored 0)))))
      (reportAuthored merge) ∧
    RuleRunner.Step Original (reportAuthored merge) .daemon (.fleet (.base (.work (.enqueue 8 (.deliver 0)))))
      (reportQueued merge) ∧
    RuleRunner.Step Original (reportQueued merge) .daemon (.fleet (.base (.engine (.engine (.attemptEnded 4)))))
      (workerReportFork merge) ∧
    (world (workerReportFork merge)).agents.reports 0 = some workerReport ∧
    (world (workerReportFork merge)).daemon.attempts 4 = some ⟨key, .worker, .ended⟩ := by
  let s := reportQueued merge
  let t := workerReportFork merge
  let action : Fleet.Action := .engine (.engine (.attemptEnded 4))
  let live : Attempt := ⟨key, .worker, .running⟩
  have step : Fleet.Step s.fleet.fleet .daemon action t.fleet.fleet :=
    .engine _ _ _ _ (.engine _ _ _ _ (.endAttempt _ 4 live rfl (by intro impossible; cases impossible)) rfl)
      trivial trivial
  have drain : Original.permitsDrainFleet s (.base action) t.fleet := by
    change s.native.drain.permitsFleet s.fleet (.base action) t.fleet .original
    refine ⟨fun _ x found => ⟨x, found, rfl, rfl⟩, ?_, ?_⟩
    · rintro _ ⟨kind, _⟩ _ impossible
      cases kind <;> cases impossible
    · rintro _ ⟨kind, _⟩ impossible
      cases kind <;> cases impossible
  refine ⟨workerReportAuthored merge, workerReportEnqueued merge, ?_, rfl, rfl⟩
  exact .fleet s (.native (.base _ _ _ _ step trivial ⟨live, rfl, rfl⟩))
    (by intro _ impossible; cases impossible) rfl trivial (Or.inl rfl) ⟨trivial, trivial⟩ drain

#print axioms configuredLateReportCut

private def reportAnswer : Fleet.Action := .work (.answer 8)

private def reportRefused (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := workerReportFork merge
  let f := fleet s
  capture s reportAnswer (f.applyWork { f.work with replies := put f.work.replies 8 (some .preconditionFailed) })

private def reportAcceptedWithoutApproval (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := workerReportFork merge
  let f := fleet s
  let w := world s
  let received := { w with dispatch := { w.dispatch with
    recordedReports := put w.dispatch.recordedReports 0 (some workerReport)
    obligations := put w.dispatch.obligations workerReport.obligation (some ⟨key, 0, 1⟩) } }
  capture s reportAnswer (f.applyWork { f.work with
    engine := { f.engine with world := received }
    replies := put f.work.replies 8 (some .committed) })

private theorem rejectLateReport (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (workerReportFork merge) .dispatch (.fleet (.base reportAnswer))
      (reportRefused merge) := by
  let s := workerReportFork merge
  let t := reportRefused merge
  have notReady : ¬ (EngineDuty.deliverReport 0).ready (world s) := by
    rintro ⟨r, x, found, hx, _, _, _, _, _, _, _, allowed⟩
    have named : workerReport = r := Option.some.inj found
    subst r
    rcases allowed with running | approved
    · cases running
    · cases approved
  have notCommitted : ¬ (EngineDuty.deliverReport 0).completed (world s) := by
    rintro ⟨_, _, absent, _⟩
    cases absent
  have step : Fleet.Step s.fleet.fleet .dispatch reportAnswer t.fleet.fleet :=
    .work _ _ _ _ (.refuse _ 8 (.deliver 0) rfl rfl notReady notCommitted) trivial
  have drain : Original.permitsDrainFleet s (.base reportAnswer) t.fleet := by
    change s.native.drain.permitsFleet s.fleet (.base reportAnswer) t.fleet .original
    refine ⟨fun _ x known => ⟨x, known, rfl, rfl⟩, ?_, ?_⟩
    · rintro _ ⟨kind, _⟩ _ impossible
      cases kind <;> cases impossible
    · rintro i ⟨kind, id⟩ impossible
      cases kind <;> try cases impossible
      have absent : (NativeDrain.world t.fleet).dispatch.recordedReports id = none := rfl
      simp [NativeDrain.captureCommit, reportAnswer, absent] at impossible
  exact .fleet s (.native (.base _ _ _ _ step trivial trivial))
    (by intro _ impossible; cases impossible) rfl trivial (Or.inl rfl) ⟨trivial, trivial⟩ drain

private theorem acceptUnauthorizedReport (merge : OpaqueMerge.State) :
    RuleRunner.Step { fleet := .acceptsUnapprovedLateReport } (workerReportFork merge) .dispatch
      (.fleet (.base reportAnswer)) (reportAcceptedWithoutApproval merge) := by
  let s := workerReportFork merge
  let t := reportAcceptedWithoutApproval merge
  let approvals := put (world s).dispatch.acceptedLate 0 (some workerReport)
  let a := Audit.withLateApproval s.fleet approvals
  let b := Audit.withLateApproval t.fleet approvals
  have core : Move (NativeDrain.world a) .dispatch (.reportRecorded 0) (NativeDrain.world b) :=
    .recordReport _ 0 0 1 workerReport row rfl rfl rfl rfl rfl ⟨rfl, rfl, rfl, rfl, Or.inr rfl⟩
  have workStep : Fleet.Step a.fleet .dispatch reportAnswer b.fleet :=
    .work a.fleet _ _ _ (.execute a.fleet.work 8 (.deliver 0) (NativeDrain.world b) rfl rfl core) trivial
  have actual : TimedFleet.Step a .dispatch (.base reportAnswer) b :=
    .base a _ _ _ workStep trivial trivial
  have faulty : Audit.MoveWith .acceptsUnapprovedLateReport s.fleet .dispatch (.base reportAnswer) t.fleet :=
    .acceptsUnapprovedLateReport s.fleet b 8 0 workerReport rfl rfl rfl rfl actual
  have drain : ({ fleet := .acceptsUnapprovedLateReport } : Rules).permitsDrainFleet s (.base reportAnswer) t.fleet := by
    change s.native.drain.permitsFleet s.fleet (.base reportAnswer) t.fleet .original
    refine ⟨fun _ x known => ⟨x, known, rfl, rfl⟩, ?_, ?_⟩
    · rintro _ ⟨kind, _⟩ _ impossible
      cases kind <;> cases impossible
    · rintro i ⟨kind, id⟩ taken
      cases kind <;> try cases taken
      have atId : id = 0 := by
        by_cases same : id = 0
        · exact same
        · have requestFound : s.fleet.fleet.workRequests 8 = some (.deliver 0) := rfl
          simp [reportAnswer, NativeDrain.captureCommit, requestFound, Ne.symm same] at taken
      subst id
      have atIssue : i = 0 := by
        change decide (0 = i) = true at taken
        exact (of_decide_eq_true taken).symm
      subst i
      refine ⟨?_, fun _ => rfl⟩
      intro effect queued
      cases Option.some.inj queued
      exact ⟨row, rfl, Or.inl ⟨(by intro impossible; cases impossible), rfl, rfl, rfl, rfl⟩, rfl, rfl, trivial⟩
  exact .fleet s faulty (by intro _ impossible; cases impossible) rfl trivial (Or.inl rfl) ⟨trivial, trivial⟩ drain

/-- The same request is queued while its author can still report. The
author ends before Dispatch selects the answer, and no approval is recorded. -/
theorem configuredLateReportFork (merge : OpaqueMerge.State) :
    (world (workerReportFork merge)).dispatch.acceptedLate 0 = none ∧
    RuleRunner.Step Original (workerReportFork merge) .dispatch (.fleet (.base reportAnswer))
      (reportRefused merge) ∧
    (world (reportRefused merge)).dispatch.recordedReports 0 = none ∧
    RuleRunner.Step { fleet := .acceptsUnapprovedLateReport } (workerReportFork merge) .dispatch
      (.fleet (.base reportAnswer)) (reportAcceptedWithoutApproval merge) ∧
    (world (reportAcceptedWithoutApproval merge)).dispatch.recordedReports 0 = some workerReport :=
  ⟨rfl, rejectLateReport merge, rfl, acceptUnauthorizedReport merge, rfl⟩

#print axioms configuredLateReportFork

#print axioms configuredFirstWorkerReady
#print axioms workerReportAuthored

#print axioms firstChoiceAndIntake

end Engine.V7.Contracts.Proofs.R12a

import Engine.Proofs.R12b2.WorkCommit

namespace Engine.V7.Proofs.R12b2.WorkerLaunch

open Engine.V6 Contracts TimedFleet
open WorkCommit (committedState workKey workRequest)

private def key : EscalationKey := ⟨0, 0⟩
private def row : Issue := { row := ⟨.in_progress, true, ⟨2, 0⟩⟩ }
private def worker : Attempt := ⟨key, .worker, .pending⟩
private def ticket : StartClock := ⟨key, .worker, 1⟩
private def startStamp : OpaqueModeDrain.Effect := ⟨7, .start, .a2, 0⟩
private def readyStamp : OpaqueModeDrain.Effect := ⟨7, .executionGrant, .a2, 0⟩
private def turn : WorkerTurn := ⟨key, workKey, workRequest, 7, 0⟩

private def capture (s : RuleRunner.State) (event : TimedFleet.Event) (f : TimedFleet.State) : RuleRunner.State :=
  { s with fleet := f, native := s.native.captureFleet s.fleet event f }

private def pending (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := committedState merge
  let f := NativeTiming.mapDaemon s.fleet fun d => { d with
    attempts := put d.attempts 7 (some worker)
    workerTickets := put d.workerTickets 7 (some turn) }
  capture s (.worker key 7) { f with starts := put f.starts 7 (some ticket) }

private def sent (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := pending merge
  let f := NativeTiming.mapDaemon s.fleet fun d => { d with runtimeOutbox := put d.runtimeOutbox 7 (some key) }
  capture s (.send 7) { f with sent := put f.sent 7 (some ()) }

private def buffered (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := sent merge
  { s with native := s.native.ingest s.fleet.now (.ready 7) }

private def receives (s : RuleRunner.State) : World :=
  let w := world s
  { w with daemon := { w.daemon with
    attempts := put w.daemon.attempts 7 (some { worker with phase := .running })
    workerOutbox := turn :: w.daemon.workerOutbox } }

def runningState (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := buffered merge
  let f := NativeTiming.acceptReady s.fleet 7 ticket (receives s)
  { s with fleet := f, native := { s.native.captureFleet s.fleet (.connected 7) f with pendingInput := none } }

private theorem workerIntent (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (committedState merge) .daemon (.fleet (.worker key 7)) (pending merge) := by
  let s := committedState merge
  let t := (pending merge).fleet
  have admitted : (fleet s).hasAdmittedSlot key := ⟨_, List.mem_cons_self .., rfl, Or.inr ⟨_, rfl⟩⟩
  have actual : TimedFleet.Step s.fleet .daemon (.worker key 7) t :=
    .worker _ _ _ _ (.engine _ _ _ _ (.workerIntent _ _ 7 row workKey workRequest rfl rfl (Or.inl rfl)
      (List.mem_cons_self ..) rfl rfl rfl rfl) trivial ⟨⟨0, rfl⟩, admitted⟩) rfl rfl
  have drain : Original.permitsDrainFleet s (.worker key 7) t := by
    refine ⟨fun _ x h => ⟨x, h, rfl, rfl⟩, ?_, ?_⟩
    · rintro i ⟨kind, id⟩ effect authored
      cases kind <;> try cases authored
      change (if decide (7 = id ∧ key.issue = i ∧ s.fleet.starts id = none) &&
        (t.starts id).any (fun started => decide (started.key = key)) then _ else none) = some effect at authored
      by_cases atId : id = 7
      · subst id
        by_cases atIssue : i = 0
        · subst i
          have same : startStamp = effect := Option.some.inj authored
          subst effect
          exact ⟨rfl, rfl, row, rfl, (by decide : OpaqueModeDrain.Process.running ≠ .crashed), rfl, rfl, rfl, rfl⟩
        · change (if decide ((0 : IssueId) = i) then _ else none) = some effect at authored
          simp [Ne.symm atIssue] at authored
      · simp [Ne.symm atId] at authored
    · rintro _ ⟨kind, _⟩ consumed; cases kind <;> cases consumed
  exact .fleet _ (.native actual) (by intro i h; cases h) rfl trivial (Or.inl rfl)
    ⟨trivial, trivial, RuleRunner.Rules.permitsEpochZero Original _ _ rfl,
      Or.inl ⟨row, rfl, rfl, rfl, rfl, rfl⟩,
      Or.inl ⟨workKey, workRequest, rfl, rfl, rfl, row, 9, _, rfl, rfl, rfl, rfl, rfl, rfl, rfl⟩⟩ drain

private theorem sendWorker (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (pending merge) .daemon (.fleet (.send 7)) (sent merge) := by
  let s := pending merge
  let t := (sent merge).fleet
  have actual : TimedFleet.Step s.fleet .daemon (.send 7) t :=
    .send s.fleet 7 ticket _ ⟨rfl, rfl, rfl⟩ (.engine _ _ _ _ (.engine _ _ _ _
      (.sendStart _ 7 worker row rfl rfl rfl rfl) rfl) trivial ⟨0, rfl⟩)
  have drain : Original.permitsDrainFleet s (.send 7) t := by
    refine ⟨fun _ x h => ⟨x, h, rfl, rfl⟩, ?_, ?_⟩
    · rintro i ⟨kind, id⟩ effect authored
      cases kind <;> try cases authored
      by_cases atId : id = 7
      · subst id
        by_cases atIssue : i = 0
        · subst i
          have same : readyStamp = effect := Option.some.inj authored
          subst effect
          exact ⟨rfl, rfl, row, rfl, (by decide : OpaqueModeDrain.Process.running ≠ .crashed), rfl, rfl, rfl, rfl⟩
        · simp [NativeDrain.captureQueue] at authored
          have accepted : (NativeDrain.world (pending merge).fleet).daemon.attempts 7 = some worker := rfl
          rw [accepted] at authored
          generalize recorded : ((pending merge).native.drain.rows i).effects (.start, 7) = found at authored
          cases found with
          | none => cases authored
          | some e =>
            change (if (0 : IssueId) = i ∧ t.sent 7 = some () then some { e with kind := .executionGrant }
              else none) = some effect at authored
            simp [Ne.symm atIssue] at authored
      · simp [NativeDrain.captureQueue, atId] at authored
    · rintro i ⟨kind, id⟩ committed
      cases kind <;> try cases committed
      have atId : id = 7 := by
        by_cases same : id = 7
        · exact same
        · simp [NativeDrain.captureCommit, Ne.symm same] at committed
      subst id
      have atIssue : i = 0 := by
        change decide ((0 : IssueId) = i ∧ some key = some key) = true at committed
        simpa [eq_comm] using committed
      subst i
      refine ⟨?_, fun _ => rfl⟩
      intro effect found
      have same : startStamp = effect := Option.some.inj found
      subst effect
      exact ⟨row, rfl, Or.inl ⟨(by decide : OpaqueModeDrain.Process.running ≠ .crashed), rfl, rfl, rfl, rfl⟩,
        rfl, rfl, rfl⟩
  have allowed : Original.permitsNativeFleet s (.send 7) t := by
    refine ⟨trivial, trivial, ?_⟩
    intro a found
    have same : worker = a := Option.some.inj found
    subst a
    exact ⟨Or.inl ⟨row, rfl, rfl, Or.inl rfl⟩, RuleRunner.Rules.permitsEpochZero Original _ _ rfl⟩
  exact .fleet _ (.native actual) (by intro i h; cases h) rfl (Or.inl rfl) (Or.inl rfl) allowed drain

private theorem accepts (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (buffered merge) .daemon (.acceptReady 7) (runningState merge) := by
  let s := buffered merge
  let t := (runningState merge).fleet
  have drain : Original.permitsDrainFleet s (.connected 7) t := by
    refine ⟨fun _ x h => ⟨x, h, rfl, rfl⟩, ?_, ?_⟩
    · rintro _ ⟨kind, _⟩ _ authored; cases kind <;> cases authored
    · rintro i ⟨kind, id⟩ committed
      cases kind <;> try cases committed
      have atId : id = 7 := by
        by_cases same : id = 7
        · exact same
        · simp [NativeDrain.captureCommit, Ne.symm same] at committed
      subst id
      have atIssue : i = 0 := by
        change decide ((0 : IssueId) = i ∧ some { worker with phase := .running } =
          some { worker with phase := .running }) = true at committed
        simpa [eq_comm] using committed
      subst i
      refine ⟨?_, fun _ => rfl⟩
      intro effect found
      have same : readyStamp = effect := Option.some.inj found
      subst effect
      exact ⟨row, rfl, Or.inl ⟨(by decide : OpaqueModeDrain.Process.running ≠ .crashed), rfl, rfl, rfl, rfl⟩,
        rfl, rfl, rfl⟩
  exact .acceptReady s 7 ticket (receives s) rfl ⟨rfl, rfl, rfl⟩ rfl
    ⟨Or.inl ⟨row, rfl, rfl, Or.inl rfl⟩, Or.inr (RuleRunner.Rules.permitsEpochZero _ _ _ rfl)⟩
    (Nat.lt_succ_self 0) (.receiveRunning _ 7 worker row rfl rfl rfl rfl rfl) (by intro i h; cases h) drain

/-- The architect's committed decision is consumed by actual worker intent,
actual runtime send, and the matching raw on-time ready/first turn. -/
theorem runningWorkerFromBoot (merge : OpaqueMerge.State) :
    RuleRunner.Path Original (RuleRunner.grantLaunchState merge 0) (runningState merge) ∧
    (world (runningState merge)).dispatch.work 0 workKey = some workRequest ∧
    (world (runningState merge)).daemon.runtimeOutbox 7 = some key ∧
    (world (runningState merge)).daemon.attempts 7 = some ⟨key, .worker, .running⟩ ∧
    (world (runningState merge)).daemon.clocks 7 = some 0 := by
  obtain ⟨prefix, _, _⟩ := committedWorkFromBoot merge
  exact ⟨.next (.next (.next (.next prefix (workerIntent merge)) (sendWorker merge)) (.ingress _ _ rfl))
    (accepts merge), rfl, rfl, rfl, rfl⟩

theorem firstWorkerDispatchFromBoot (merge : OpaqueMerge.State) :
    ∃ before, RuleRunner.Path Original (RuleRunner.grantLaunchState merge 0) before ∧
      RuleRunner.Step Original before .daemon (.acceptReady 7) (runningState merge) ∧
      (world before).daemon.workerTickets 7 = some turn ∧
      (world before).workerDispatchAt (world (runningState merge)) 0 workKey := by
  obtain ⟨prefix, _, _⟩ := committedWorkFromBoot merge
  exact ⟨buffered merge, .next (.next (.next prefix (workerIntent merge)) (sendWorker merge)) (.ingress _ _ rfl),
    accepts merge, rfl, turn, rfl, rfl, rfl⟩

#print axioms firstWorkerDispatchFromBoot

#print axioms runningWorkerFromBoot

end Engine.V7.Proofs.R12b2.WorkerLaunch

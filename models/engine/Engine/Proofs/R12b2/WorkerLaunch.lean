import Engine.Proofs.R12b2.WorkCommit
import Engine.Proofs.R12b2.WorkReplay
import Engine.Proofs.R12b2.WorkStop

namespace Engine.V7.Proofs.R12b2.WorkerLaunch

open Engine.V6 Contracts TimedFleet Contracts.FairContinuation
open WorkCommit (committedState committedWorkFromBoot workKey workRequest)
open Contracts.Proofs.R12b2 (appendNative)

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
        · have blocked : decide (7 = 7 ∧ key.issue = i ∧ s.fleet.starts 7 = none) = false :=
            decide_eq_false (fun claim => atIssue claim.2.1.symm)
          rw [blocked] at authored
          cases authored
      · simp [Ne.symm atId] at authored
    · rintro _ ⟨kind, _⟩ consumed; cases kind <;> cases consumed
  exact .fleet _ (.native actual) (by intro i h; cases h) rfl trivial (Or.inl rfl)
    ⟨trivial, trivial, RuleRunner.Rules.permitsEpochZero Original _ _ rfl,
      Or.inl ⟨row, rfl, rfl, rfl, rfl, rfl⟩,
      Or.inl ⟨workKey, workRequest, rfl, rfl, rfl, row, 9, _, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl⟩⟩ drain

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
  obtain ⟨fromBoot, _, _⟩ := committedWorkFromBoot merge
  exact ⟨.next (.next (.next (.next fromBoot (workerIntent merge)) (sendWorker merge)) (.ingress _ _ rfl))
    (accepts merge), rfl, rfl, rfl, rfl⟩

def runningPrefix (merge : OpaqueMerge.State) : Prefix Original 16 :=
  let intentCut := appendNative (WorkCommit.committedPrefix merge) .daemon (.fleet (.worker key 7))
    (pending merge) (workerIntent merge) (Or.inr (Or.inl trivial))
  let sentCut := appendNative intentCut .daemon (.fleet (.send 7))
    (sent merge) (sendWorker merge) (Or.inr (Or.inl trivial))
  let readyCut := appendNative sentCut .daemon (.ingress (.ready 7))
    (buffered merge) (.ingress _ _ rfl) (Or.inr (Or.inl trivial))
  appendNative readyCut .daemon (.acceptReady 7) (runningState merge) (accepts merge)
    (Or.inr (Or.inr ⟨.ready 7, rfl, Or.inl rfl⟩))

#print axioms runningPrefix

def replayRunningPrefix (fault : WorkFault) (merge : OpaqueMerge.State) : Prefix fault.rules 16 :=
  replaySharedWorkPrefix fault (runningPrefix merge)
    (by
      intro n early
      rcases n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | n <;>
        first | rfl | omega)
    (by
      intro n early
      rcases n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | n <;>
        first | exact .fleet _ | exact .eligibility _ | exact .ingress _ | exact .ready _ | exact .choice _ _ | omega)

#print axioms replayRunningPrefix

theorem firstWorkerDispatchFromBoot (merge : OpaqueMerge.State) :
    ∃ before, RuleRunner.Path Original (RuleRunner.grantLaunchState merge 0) before ∧
      RuleRunner.Step Original before .daemon (.acceptReady 7) (runningState merge) ∧
      (world before).daemon.workerTickets 7 = some turn ∧
      (world before).workerDispatchAt (world (runningState merge)) 0 workKey := by
  obtain ⟨fromBoot, _, _⟩ := committedWorkFromBoot merge
  exact ⟨buffered merge, .next (.next (.next fromBoot (workerIntent merge)) (sendWorker merge)) (.ingress _ _ rfl),
    accepts merge, rfl, turn, rfl, rfl, rfl⟩

#print axioms firstWorkerDispatchFromBoot

private def redelivers : Rules := { fleet := .redeliversWorkerFirstTurn }

private def replayBuffered (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := runningState merge
  { s with native := s.native.ingest s.fleet.now (.ready 7) }

private def replayDiscarded (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := replayBuffered merge
  { s with native := { s.native with pendingInput := none } }

private def replayApplied (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := replayBuffered merge
  let f := NativeTiming.mapDaemon s.fleet fun d => { d with workerOutbox := turn :: d.workerOutbox }
  { s with fleet := f, native := { s.native with pendingInput := none } }

private theorem discardsDuplicate (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (replayBuffered merge) .daemon (.discardReady 7) (replayDiscarded merge) := by
  have closed : ¬ Original.readyPermitted (replayBuffered merge) 7 := by
    rintro ⟨start, next, pending, _⟩
    have impossible : some (.running 0) = (none : Option StartResult) := pending.2.1
    cases impossible
  have notDeferred : ¬ ∃ frame, Original.deferReady (replayBuffered merge) 7 frame := by
    rintro ⟨frame, _, _, _, _, valid, _⟩
    have impossible : some (.running 0) = (none : Option StartResult) := valid.1.2.1
    cases impossible
  exact .discardReady _ 7 rfl closed notDeferred

private theorem repeatsDuplicate (merge : OpaqueMerge.State) :
    RuleRunner.Step redelivers (replayBuffered merge) .daemon (.redeliverReady 7) (replayApplied merge) := by
  apply RuleRunner.Step.redeliverReady _ _ turn rfl rfl
  exact ⟨rfl, rfl, rfl, rfl, rfl, List.mem_cons_self .., rfl, rfl, rfl, rfl, ⟨row, rfl, rfl, rfl⟩,
    (by decide : OpaqueModeDrain.Process.running ≠ .crashed), rfl, rfl, rfl, rfl, rfl,
    ticket, 0, rfl, rfl, rfl, rfl,
    ⟨Or.inl ⟨row, rfl, rfl, Or.inl rfl⟩, Or.inr (RuleRunner.Rules.permitsEpochZero _ _ _ rfl)⟩, Nat.lt_succ_self 0⟩

/-- The actual booted worker trace reaches a committed action, emits its first
turn, then receives a genuine second copy of the same runtime ready. Only the
selected mutant emits the same durable action a second time. -/
theorem bootedRepeatDispatchFork (merge : OpaqueMerge.State) :
    ∃ firstIn firstOut secondIn good bad : RuleRunner.State,
      RuleRunner.Path Original (RuleRunner.grantLaunchState merge 0) firstIn ∧
      (world firstIn).dispatch.decided 9 = some workRequest ∧
      RuleRunner.Step Original firstIn .daemon (.acceptReady 7) firstOut ∧
      RuleRunner.Step Original firstOut .daemon (.ingress (.ready 7)) secondIn ∧
      RuleRunner.Step redelivers firstOut .daemon (.ingress (.ready 7)) secondIn ∧
      RuleRunner.Step Original secondIn .daemon (.discardReady 7) good ∧
      RuleRunner.Step redelivers secondIn .daemon (.redeliverReady 7) bad ∧
      (world firstIn).workerDispatchAt (world firstOut) 0 workKey ∧
      ¬ (world secondIn).workerDispatchAt (world good) 0 workKey ∧
      (world secondIn).workerDispatchAt (world bad) 0 workKey := by
  refine ⟨buffered merge, runningState merge, replayBuffered merge, replayDiscarded merge, replayApplied merge,
    ?_, rfl, accepts merge, .ingress _ _ rfl, .ingress _ _ rfl, discardsDuplicate merge, repeatsDuplicate merge,
    ⟨turn, rfl, rfl, rfl⟩, ?_, ⟨turn, rfl, rfl, rfl⟩⟩
  · obtain ⟨fromBoot, _, _⟩ := committedWorkFromBoot merge
    exact .next (.next (.next fromBoot (workerIntent merge)) (sendWorker merge)) (.ingress _ _ rfl)
  · rintro ⟨_, _, _, double⟩
    have impossible : (1 : Nat) = 2 := congrArg List.length double
    cases impossible

#print axioms bootedRepeatDispatchFork

def duplicateDiscardPrefix (merge : OpaqueMerge.State) : Prefix Original 18 :=
  let replayCut := appendNative (runningPrefix merge) .daemon (.ingress (.ready 7))
    (replayBuffered merge) (.ingress _ _ rfl) (Or.inr (Or.inl trivial))
  appendNative replayCut .daemon (.discardReady 7) (replayDiscarded merge) (discardsDuplicate merge)
    (Or.inr (Or.inr ⟨.ready 7, rfl, Or.inr (Or.inl rfl)⟩))

#print axioms duplicateDiscardPrefix

def duplicateAppliedPrefix (merge : OpaqueMerge.State) : Prefix redelivers 18 :=
  let replayCut := appendNative (replayRunningPrefix .duplicate merge) .daemon (.ingress (.ready 7))
    (replayBuffered merge) (.ingress _ _ rfl) (Or.inr (Or.inl trivial))
  appendNative replayCut .daemon (.redeliverReady 7) (replayApplied merge) (repeatsDuplicate merge) rfl

#print axioms duplicateAppliedPrefix

private def duplicateEnd (fault : Bool) (merge : OpaqueMerge.State) : RuleRunner.State :=
  if fault then replayApplied merge else replayDiscarded merge

private theorem duplicateStopReady (fault : Bool) (merge : OpaqueMerge.State) :
    WorkStop.CanSubmit (duplicateEnd fault merge) := by
  cases fault <;> exact ⟨rfl, rfl, rfl, rfl, rfl, rfl, rfl, ⟨(by intro h; cases h), rfl, rfl, rfl, rfl⟩⟩

private theorem duplicateAnswerReady (fault : Bool) (merge : OpaqueMerge.State) :
    WorkStop.CanAnswer (WorkStop.submitted (duplicateEnd fault merge)) := by
  have onlyRoot : ∀ i, i ≠ 0 → (world (WorkStop.submitted (duplicateEnd fault merge))).dispatch.issues i = none := by
    intro i other
    cases fault <;>
      change put (put (fun _ => none) 0 (some ({ row := ⟨.todo, true, ⟨1, 0⟩⟩ } : Issue))) 0 (some row) i = none <;>
      simp [put, other]
  cases fault <;> exact ⟨rfl, rfl, rfl, rfl, rfl, onlyRoot, rfl, rfl, rfl, rfl, rfl,
    ⟨(by intro h; cases h), rfl, rfl, rfl, rfl⟩⟩

noncomputable def duplicateOriginalRetiredPrefix (merge : OpaqueMerge.State) : Prefix Original 22 :=
  WorkStop.appendStop .original (duplicateDiscardPrefix merge)
    (duplicateStopReady false merge) (duplicateAnswerReady false merge)

noncomputable def duplicateMutantRetiredPrefix (merge : OpaqueMerge.State) : Prefix redelivers 22 :=
  WorkStop.appendStop .redeliversWorkerFirstTurn (duplicateAppliedPrefix merge)
    (duplicateStopReady true merge) (duplicateAnswerReady true merge)

#print axioms duplicateOriginalRetiredPrefix
#print axioms duplicateMutantRetiredPrefix

noncomputable def duplicateOriginalSettledPrefix (merge : OpaqueMerge.State) : Prefix Original 29 :=
  WorkStop.appendExit .original (duplicateOriginalRetiredPrefix merge)
    ⟨rfl, rfl, rfl, rfl, List.mem_cons_self .., rfl⟩
    ⟨(by intro h; cases h), rfl, (by intro h; cases h), rfl⟩ rfl

noncomputable def duplicateMutantSettledPrefix (merge : OpaqueMerge.State) : Prefix redelivers 29 :=
  WorkStop.appendExit .redeliversWorkerFirstTurn (duplicateMutantRetiredPrefix merge)
    ⟨rfl, rfl, rfl, rfl, List.mem_cons_self .., rfl⟩
    ⟨(by intro h; cases h), rfl, (by intro h; cases h), rfl⟩ rfl

#print axioms duplicateOriginalSettledPrefix
#print axioms duplicateMutantSettledPrefix

#print axioms runningWorkerFromBoot

end Engine.V7.Proofs.R12b2.WorkerLaunch

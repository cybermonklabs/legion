import Engine.NativeTiming

namespace Engine.V7.NativeWorker

open Engine.V6

structure State where
  retained : Table (Nat × Nat) NativeTiming.RetentionRecord := fun _ => none
  exhausted : Table SessionId EscalationKey := fun _ => none
  due : Table (SessionId × Nat) EscalationKey := fun _ => none

def State.recordExhaustion (s : State) (id : SessionId) (key : EscalationKey) : State :=
  { s with exhausted := put s.exhausted id (some key) }

inductive Event where
  | retain (obligation : Nat) (record : NativeTiming.RetentionRecord)
  | exhaust (attempt : SessionId)
  | heartbeat (attempt : SessionId)
  | due (attempt : SessionId) (since : Nat)
  deriving DecidableEq

abbrev world (s : TimedFleet.State) : World := s.fleet.engine.world

def endAttempt (s : TimedFleet.State) (id : SessionId) (key : EscalationKey) : TimedFleet.State :=
  NativeTiming.mapDaemon s fun d => { d with attempts := put d.attempts id (some ⟨key, .worker, .ended⟩) }

inductive Step (limits : NativeTiming.Limits) (spent : SessionId → Nat)
    (sourceFor : Nat → Option (SessionId × Nat)) :
    State → TimedFleet.State → Part → Event → State → TimedFleet.State → Prop where
  | retain (s : State) (f : TimedFleet.State) (id : Nat) (record : NativeTiming.RetentionRecord)
      (owed : OwedRecord) (nudge seq : Nat)
      (exactObligation : (world f).dispatch.obligations id = some owed)
      (openObligation : (world f).dispatch.decided id = none)
      (architect : (world f).currentArchitect owed.key record.architect)
      (deadline : record.deadline = owed.deadline) (reason : record.reason ≠ "")
      (nudged : (world f).daemon.nudged id = some nudge)
      (running : (world f).daemon.attempts record.worker = some ⟨owed.key, .worker, .running⟩)
      (source : sourceFor id = some (record.worker, seq))
      (withinBudget : spent record.worker < limits.workerBudget owed.key.issue)
      (fresh : s.retained (id, owed.deadline) = none) :
      Step limits spent sourceFor s f .dispatch (.retain id record)
        { s with retained := put s.retained (id, owed.deadline) (some record) } f
  | exhaust (s : State) (f : TimedFleet.State) (id : SessionId) (key : EscalationKey)
      (running : (world f).daemon.attempts id = some ⟨key, .worker, .running⟩)
      (budgetReached : limits.workerBudget key.issue ≤ spent id) :
      Step limits spent sourceFor s f .daemon (.exhaust id)
        (s.recordExhaustion id key) (endAttempt f id key)
  | heartbeat (s : State) (f : TimedFleet.State) (id : SessionId) (key : EscalationKey)
      (running : (world f).daemon.attempts id = some ⟨key, .worker, .running⟩) :
      Step limits spent sourceFor s f .agent (.heartbeat id) s f
  | due (s : State) (f : TimedFleet.State) (id : SessionId) (key : EscalationKey) (since : Nat)
      (running : (world f).daemon.attempts id = some ⟨key, .worker, .running⟩)
      (clock : (world f).daemon.clocks id = some since)
      (progressLimitReached : since + limits.worker key.issue ≤ f.now)
      (fresh : s.due (id, since) = none) :
      Step limits spent sourceFor s f .daemon (.due id since)
        { s with due := put s.due (id, since) (some key) } f

theorem Step.retainExactly {limits spent sourceFor s f p id record next t}
    (step : Step limits spent sourceFor s f p (.retain id record) next t) :
    p = .dispatch ∧ t = f ∧ ∃ owed nudge seq,
      (world f).dispatch.obligations id = some owed ∧
      (world f).dispatch.decided id = none ∧
      (world f).currentArchitect owed.key record.architect ∧
      record.deadline = owed.deadline ∧ record.reason ≠ "" ∧
      (world f).daemon.nudged id = some nudge ∧
      (world f).daemon.attempts record.worker = some ⟨owed.key, .worker, .running⟩ ∧
      sourceFor id = some (record.worker, seq) ∧
      spent record.worker < limits.workerBudget owed.key.issue ∧
      s.retained (id, owed.deadline) = none ∧
      next = { s with retained := put s.retained (id, owed.deadline) (some record) } ∧
      next.retained (id, record.deadline) = some record := by
  cases step
  expose_names
  refine ⟨rfl, rfl, owed, nudge, seq, by assumption, by assumption, by assumption, by assumption,
    by assumption, by assumption, by assumption, by assumption, by assumption, by assumption, rfl, ?_⟩
  have deadline : record.deadline = owed.deadline := by assumption
  simp [deadline, put]

theorem Step.exhaustExactly {limits spent sourceFor s f p id next t}
    (step : Step limits spent sourceFor s f p (.exhaust id) next t) :
    p = .daemon ∧ ∃ key,
      (world f).daemon.attempts id = some ⟨key, .worker, .running⟩ ∧
      limits.workerBudget key.issue ≤ spent id ∧
      next = { s with exhausted := put s.exhausted id (some key) } ∧
      next.exhausted id = some key ∧ t = endAttempt f id key ∧
      (world t).daemon.attempts id = some ⟨key, .worker, .ended⟩ := by
  cases step
  rename_i key running reached
  exact ⟨rfl, key, running, reached, rfl, by simp [State.recordExhaustion, put], rfl,
    by simp [world, endAttempt, NativeTiming.mapDaemon, put]⟩

theorem Step.exhaustProjects {limits spent sourceFor s f p id next t}
    (step : Step limits spent sourceFor s f p (.exhaust id) next t) :
    Move (world f) p (.attemptEnded id) (world t) := by
  cases step
  rename_i key running _reached
  exact .endAttempt (world f) id ⟨key, .worker, .running⟩ running
    (by decide : AttemptPhase.running ≠ .ended)

theorem Step.exhaustFrames {limits spent sourceFor s f p id next t}
    (step : Step limits spent sourceFor s f p (.exhaust id) next t) :
    next.retained = s.retained ∧ next.due = s.due ∧
    t.now = f.now ∧ (world t).dispatch = (world f).dispatch ∧
    (world t).daemon.clocks = (world f).daemon.clocks ∧
    t.starts = f.starts ∧ t.sent = f.sent ∧ t.results = f.results ∧
    t.fleet.engine.failures = f.fleet.engine.failures ∧
    (∀ other, other ≠ id → next.exhausted other = s.exhausted other ∧
      (world t).daemon.attempts other = (world f).daemon.attempts other) := by
  cases step
  refine ⟨rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, ?_⟩
  intro other different
  simp [State.recordExhaustion, world, endAttempt, NativeTiming.mapDaemon, put, different]

theorem Step.heartbeatExactly {limits spent sourceFor s f p id next t}
    (step : Step limits spent sourceFor s f p (.heartbeat id) next t) :
    p = .agent ∧ next = s ∧ t = f ∧
    ∃ key, (world f).daemon.attempts id = some ⟨key, .worker, .running⟩ := by
  cases step
  rename_i key running
  exact ⟨rfl, rfl, rfl, key, running⟩

theorem Step.heartbeatMeters {limits spent sourceFor s f p id next t}
    (step : Step limits spent sourceFor s f p (.heartbeat id) next t) (target : Nat) :
    NativeTiming.meters t spent target id = spent id + (target - f.now) := by
  obtain ⟨_, _, unchanged, key, running⟩ := step.heartbeatExactly
  rw [unchanged]
  exact NativeTiming.metersRunningWorker f spent target id key running

theorem Step.dueExactly {limits spent sourceFor s f p id since next t}
    (step : Step limits spent sourceFor s f p (.due id since) next t) :
    p = .daemon ∧ t = f ∧ ∃ key,
      (world f).daemon.attempts id = some ⟨key, .worker, .running⟩ ∧
      (world f).daemon.clocks id = some since ∧
      since + limits.worker key.issue ≤ f.now ∧
      s.due (id, since) = none ∧
      next = { s with due := put s.due (id, since) (some key) } ∧
      next.due (id, since) = some key ∧
      (∀ other, other ≠ (id, since) → next.due other = s.due other) := by
  cases step
  expose_names
  refine ⟨rfl, rfl, key, by assumption, by assumption, by assumption, by assumption, rfl,
    by simp [put], ?_⟩
  intro other different
  simp [put, different]

theorem retainReplayRejected {limits spent sourceFor s f p id record next t}
    (step : Step limits spent sourceFor s f p (.retain id record) next t)
    {spent' sourceFor' f' p' record' after u} (sameDeadline : record'.deadline = record.deadline) :
    ¬ Step limits spent' sourceFor' next f' p' (.retain id record') after u := by
  intro replay
  obtain ⟨_, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, written⟩ := step.retainExactly
  obtain ⟨_, _, owed, _, _, _, _, _, deadline, _, _, _, _, _, fresh, _, _⟩ :=
    replay.retainExactly
  rw [← deadline, sameDeadline, written] at fresh
  cases fresh

theorem dueReplayRejected {limits spent sourceFor s f p id since next t}
    (step : Step limits spent sourceFor s f p (.due id since) next t)
    {spent' sourceFor' f' p' after u} :
    ¬ Step limits spent' sourceFor' next f' p' (.due id since) after u := by
  intro replay
  obtain ⟨_, _, key, _, _, _, _, _, written, _⟩ := step.dueExactly
  obtain ⟨_, _, _, _, _, _, fresh, _, _, _⟩ := replay.dueExactly
  rw [written] at fresh
  cases fresh

namespace Controls

private def key : EscalationKey := ⟨3, 2⟩
private def otherKey : EscalationKey := ⟨4, 1⟩
private def owed : OwedRecord := ⟨key, 2, 6⟩
private def record : NativeTiming.RetentionRecord := ⟨21, 11, 6, "finish the work"⟩
private def limits : NativeTiming.Limits := {
  worker := fun issue => if issue = 3 then 5 else 2
  workerBudget := fun issue => if issue = 3 then 9 else 15 }
private def spent (id : SessionId) : Nat := if id = 11 then 8 else 1
private def source : Nat → Option (SessionId × Nat) := put (fun _ => none) 31 (some (11, 17))
private def initial : State := {}
private def fleet : TimedFleet.State := {
  now := 12
  starts := put (fun _ => none) 11 (some ⟨key, .worker, 4⟩)
  sent := put (fun _ => none) 11 (some ())
  results := put (fun _ => none) 11 (some (.running 2))
  fleet := { engine := { world := {
    dispatch := { obligations := put (fun _ => none) 31 (some owed) }
    daemon := {
      attempts := put (put (put (fun _ => none) 11 (some ⟨key, .worker, .running⟩))
        12 (some ⟨otherKey, .worker, .running⟩)) 21 (some ⟨key, .architect, .running⟩)
      architectAuthority := put (fun _ => none) key (some 21)
      nudged := put (fun _ => none) 31 (some 8)
      clocks := put (put (fun _ => none) 11 (some 7)) 12 (some 7) } } } } }

theorem exhaustBelowBudgetRejected {next t} :
    ¬ Step limits spent source initial fleet .daemon (.exhaust 11) next t := by
  intro step
  obtain ⟨_, k, running, reached, _, _, _, _⟩ := step.exhaustExactly
  have same : k = key := congrArg Attempt.key (Option.some.inj running.symm)
  subst k
  exact (by decide : ¬ limits.workerBudget key.issue ≤ spent 11) reached

theorem heartbeatKeepsChargingToBudget :
    ∃ middle current next t,
      Step limits spent source initial fleet .agent (.heartbeat 11) middle current ∧
      (world current).daemon.clocks 11 = some 7 ∧
      NativeTiming.meters current spent 13 11 = 9 ∧
      Step limits (fun id => NativeTiming.meters current spent 13 id) source
        middle { current with now := 13 } .daemon (.exhaust 11) next t ∧
      next.exhausted 11 = some key ∧
      (world t).daemon.attempts 11 = some ⟨key, .worker, .ended⟩ ∧
      (world t).daemon.attempts 12 = some ⟨otherKey, .worker, .running⟩ ∧
      next.exhausted 12 = none ∧ t.results 11 = some (.running 2) ∧
      t.fleet.engine.failures 11 = none := by
  let heartbeat : Step limits spent source initial fleet .agent (.heartbeat 11) initial fleet :=
    .heartbeat initial fleet 11 key rfl
  have meter : NativeTiming.meters fleet spent 13 11 = 9 := heartbeat.heartbeatMeters 13
  have exhaust := Step.exhaust (limits := limits)
    (spent := fun id => NativeTiming.meters fleet spent 13 id) (sourceFor := source)
    initial { fleet with now := 13 } 11 key rfl
    (by
      change 9 ≤ NativeTiming.meters fleet spent 13 11
      simpa only [meter] using Nat.le_refl 9)
  exact ⟨initial, fleet, _, _, heartbeat, rfl, meter, exhaust, rfl, rfl, rfl, rfl, rfl, rfl⟩

theorem retentionWithProvenanceOnce :
    ∃ next, Step limits spent source initial fleet .dispatch (.retain 31 record) next fleet ∧
      next.retained (31, 6) = some record ∧
      ∀ after t, ¬ Step limits spent source next fleet .dispatch (.retain 31 record) after t := by
  let keep := Step.retain (limits := limits) (spent := spent) (sourceFor := source)
    initial fleet 31 record owed 8 17 rfl rfl ⟨rfl, rfl⟩ rfl (by decide) rfl rfl rfl
    (by decide) rfl
  exact ⟨_, keep, rfl, fun _ _ => retainReplayRejected keep rfl⟩

theorem retentionWithoutProvenanceRejected {next t} :
    ¬ Step limits spent (fun _ => none) initial fleet .dispatch (.retain 31 record) next t := by
  intro step
  obtain ⟨_, _, _, _, _, _, _, _, _, _, _, _, provenance, _, _, _, _⟩ := step.retainExactly
  cases provenance

theorem retentionWithOtherWorkerProvenanceRejected {next t} :
    ¬ Step limits spent (put source 31 (some (12, 17))) initial fleet
      .dispatch (.retain 31 record) next t := by
  intro step
  obtain ⟨_, _, _, _, seq, _, _, _, _, _, _, _, provenance, _, _, _, _⟩ := step.retainExactly
  have wrong : (12 : Nat) = 11 := congrArg Prod.fst (Option.some.inj provenance)
  exact (by decide : (12 : Nat) ≠ 11) wrong

theorem retentionByOtherArchitectRejected {next t} :
    ¬ Step limits spent source initial fleet .dispatch (.retain 31 { record with architect := 22 })
      next t := by
  intro step
  obtain ⟨_, _, d, _, _, found, _, authorized, _, _, _, _, _, _, _, _, _⟩ := step.retainExactly
  have same : d = owed := Option.some.inj found.symm
  subst d
  exact (by decide : (some 21 : Option SessionId) ≠ some 22) authorized.1

theorem retentionAtBudgetRejected {next t} :
    ¬ Step limits (fun id => if id = 11 then 9 else spent id) source initial fleet
      .dispatch (.retain 31 record) next t := by
  intro step
  obtain ⟨_, _, d, _, _, found, _, _, _, _, _, _, _, withinBudget, _, _, _⟩ :=
    step.retainExactly
  have same : d = owed := Option.some.inj found.symm
  subst d
  exact (Nat.lt_irrefl 9) withinBudget

theorem dueBeforeProgressLimitRejected {next t} :
    ¬ Step limits spent source initial { fleet with now := 11 } .daemon (.due 11 7) next t := by
  intro step
  obtain ⟨_, _, k, running, _, reached, _, _, _, _⟩ := step.dueExactly
  have same : k = key := congrArg Attempt.key (Option.some.inj running.symm)
  subst k
  exact (by decide : ¬ 7 + limits.worker key.issue ≤ 11) reached

theorem dueForOtherClockRejected {next t} :
    ¬ Step limits spent source initial fleet .daemon (.due 11 6) next t := by
  intro step
  obtain ⟨_, _, _, _, clock, _, _, _, _, _⟩ := step.dueExactly
  exact (by decide : (some 7 : Option Nat) ≠ some 6) clock

theorem dueAtProgressLimitOncePerAttemptAndClock :
    ∃ announced both,
      Step limits spent source initial fleet .daemon (.due 11 7) announced fleet ∧
      announced.due (11, 7) = some key ∧ announced.due (12, 7) = none ∧
      Step limits spent source announced fleet .agent (.heartbeat 11) announced fleet ∧
      (∀ next t, ¬ Step limits spent source announced { fleet with now := 13 }
        .daemon (.due 11 7) next t) ∧
      Step limits spent source announced fleet .daemon (.due 12 7) both fleet ∧
      both.due (11, 7) = some key ∧ both.due (12, 7) = some otherKey ∧
      (world fleet).daemon.attempts 11 = some ⟨key, .worker, .running⟩ := by
  let announced : State := { initial with due := put initial.due (11, 7) (some key) }
  let notice : Step limits spent source initial fleet .daemon (.due 11 7) announced fleet :=
    .due initial fleet 11 key 7 rfl rfl (by decide) rfl
  let otherNotice := Step.due (limits := limits) (spent := spent) (sourceFor := source)
    announced fleet 12 otherKey 7 rfl rfl (by decide) rfl
  exact ⟨announced, _, notice, rfl, rfl, .heartbeat announced fleet 11 key rfl,
    fun _ _ => dueReplayRejected notice, otherNotice, rfl, rfl, rfl⟩

private def laterFleet : TimedFleet.State :=
  NativeTiming.mapDaemon { fleet with now := 17 } fun d =>
    { d with clocks := put d.clocks 11 (some 12) }

theorem dueAfterClockChangeKeepsEarlierNotice :
    ∃ announced later,
      Step limits spent source initial fleet .daemon (.due 11 7) announced fleet ∧
      Step limits spent source announced laterFleet .daemon (.due 11 12) later laterFleet ∧
      later.due (11, 7) = some key ∧ later.due (11, 12) = some key := by
  let announced : State := { initial with due := put initial.due (11, 7) (some key) }
  let notice : Step limits spent source initial fleet .daemon (.due 11 7) announced fleet :=
    .due initial fleet 11 key 7 rfl rfl (by decide) rfl
  let laterNotice := Step.due (limits := limits) (spent := spent) (sourceFor := source)
    announced laterFleet 11 key 12 rfl rfl (by decide) rfl
  exact ⟨announced, _, notice, laterNotice, rfl, rfl⟩

end Controls

end Engine.V7.NativeWorker

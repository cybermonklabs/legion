import Engine.Contracts

namespace Engine.V7.RuleRunner.WorkerRedeliveryControl

open Engine.V6 Contracts TimedFleet

private def issueKey : EscalationKey := ⟨0, 0⟩
private def requestKey : V3.RequestKey := ⟨0, 1⟩
private def work : V3.WorkRequest := ⟨1, 7⟩
private def turn : WorkerTurn := ⟨issueKey, requestKey, work, 7, 0⟩
private def row : Issue := { row := ⟨.in_progress, true, ⟨0, 0⟩⟩ }
private def pending : Attempt := ⟨issueKey, .worker, .pending⟩
private def ticket : StartClock := ⟨issueKey, .worker, 2⟩
private def grant : OpaqueModeDrain.Effect := ⟨7, .executionGrant, .a2, 0⟩
private def repeatRules : Rules := { fleet := .redeliversWorkerFirstTurn }

private def sent (merge : OpaqueMerge.State) : RuleRunner.State :=
  let dispatch : Dispatch := {
    issues := put (fun _ => none) 0 (some row)
    work := fun i => if i = 0 then put (fun _ => none) requestKey (some work) else fun _ => none }
  let daemon : Daemon := {
    attempts := put (fun _ => none) 7 (some pending)
    runtimeOutbox := put (fun _ => none) 7 (some issueKey)
    workerTickets := put (fun _ => none) 7 (some turn) }
  let drain : NativeDrain.State := { rows := fun issue => {
    effects := fun addr => if issue = 0 ∧ addr = (.executionGrant, 7) then some grant else none } }
  { merge
    mode := OpaqueModeDrain.initial .a2
    fleet := {
      now := 1
      starts := put (fun _ => none) 7 (some ticket)
      sent := put (fun _ => none) 7 (some ())
      fleet := { engine := { world := { dispatch, daemon } } } }
    native := { limits := some {}, drain } }

private def buffered (s : RuleRunner.State) : RuleRunner.State :=
  { s with native := s.native.ingest s.fleet.now (.ready 7) }

private def receives (s : RuleRunner.State) : World :=
  let w := world s
  { w with daemon := { w.daemon with
    attempts := put w.daemon.attempts 7 (some { pending with phase := .running })
    workerOutbox := turn :: w.daemon.workerOutbox } }

private def accepted (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := buffered (sent merge)
  let t := NativeTiming.acceptReady s.fleet 7 ticket (receives s)
  { s with fleet := t, native := { s.native.captureFleet s.fleet (.connected 7) t with pendingInput := none } }

private def discarded (s : RuleRunner.State) : RuleRunner.State :=
  { s with native := { s.native with pendingInput := none } }

private def repeated (s : RuleRunner.State) : RuleRunner.State :=
  { s with
    fleet := NativeTiming.mapDaemon s.fleet fun d => { d with workerOutbox := turn :: d.workerOutbox }
    native := { s.native with pendingInput := none } }

private theorem accept (rules : Rules) (merge : OpaqueMerge.State) :
    RuleRunner.Step rules (buffered (sent merge)) .daemon (.acceptReady 7) (accepted merge) := by
  let s := buffered (sent merge)
  let t := (accepted merge).fleet
  have capture : rules.permitsDrainFleet s (.connected 7) t := by
    change s.native.drain.permitsFleet s.fleet (.connected 7) t rules.mode
    refine ⟨fun _ x found => ⟨x, found, rfl, rfl⟩, ?_, ?_⟩
    · rintro _ ⟨kind, _⟩ _ impossible; cases kind <;> cases impossible
    · rintro i ⟨kind, id⟩ consumed
      cases kind <;> try cases consumed
      have atId : id = 7 := by
        by_cases same : id = 7
        · exact same
        · simp [NativeDrain.captureCommit, Ne.symm same] at consumed
      subst id
      have atIssue : i = 0 := by
        change decide ((0 : IssueId) = i ∧
          some { pending with phase := .running } = some { pending with phase := .running }) = true at consumed
        simpa [eq_comm] using consumed
      subst i
      refine ⟨?_, fun _ => rfl⟩
      intro effect found
      have same : grant = effect := Option.some.inj found
      subst effect
      exact ⟨row, rfl, Or.inl ⟨(by decide : OpaqueModeDrain.Process.running ≠ .crashed), rfl, rfl, rfl, rfl⟩,
        rfl, rfl, rfl⟩
  exact .acceptReady s 7 ticket (receives s) rfl ⟨rfl, rfl, rfl⟩ rfl
    ⟨Or.inl ⟨row, rfl, rfl, Or.inl rfl⟩, Or.inr (Rules.permitsEpochZero _ _ _ rfl)⟩
    (Nat.lt_succ_self 1) (.receiveRunning _ 7 pending row rfl rfl rfl rfl rfl)
    (by intro i h; cases h) capture

private theorem discard (merge : OpaqueMerge.State) :
    Step {} (buffered (accepted merge)) .daemon (.discardReady 7) (discarded (buffered (accepted merge))) := by
  have inactive : ¬ ({} : Rules).readyPermitted (buffered (accepted merge)) 7 := by
    rintro ⟨ticket, next, pending, _⟩
    have impossible : some (.running 1) = (none : Option StartResult) := pending.2.1
    cases impossible
  have notDeferred : ¬ ∃ frame, ({} : Rules).deferReady (buffered (accepted merge)) 7 frame := by
    rintro ⟨frame, _, _, _, _, valid, _⟩
    have impossible : some (.running 1) = (none : Option StartResult) := valid.1.2.1
    cases impossible
  exact .discardReady _ _ rfl inactive notDeferred

private theorem again (merge : OpaqueMerge.State) :
    Step repeatRules (buffered (accepted merge)) .daemon (.redeliverReady 7) (repeated (buffered (accepted merge))) := by
  apply Step.redeliverReady _ _ turn rfl rfl
  exact ⟨rfl, rfl, rfl, rfl, rfl, List.mem_cons_self .., rfl, rfl, rfl, rfl, ⟨row, rfl, rfl, rfl⟩,
    (by decide : OpaqueModeDrain.Process.running ≠ .crashed), rfl, rfl, rfl, rfl, rfl,
    ticket, 1, rfl, rfl, rfl, rfl,
    ⟨Or.inl ⟨row, rfl, rfl, Or.inl rfl⟩, Or.inr (Rules.permitsEpochZero _ _ _ rfl)⟩, Nat.lt_succ_self 1⟩

/-- Two actual raw ready arrivals for the same stamped ticket: the original
emits one first turn and discards the repeat, the mutant emits that same exact
work-bearing first turn a second time. -/
theorem matchingReadyRedeliversExactWork (merge : OpaqueMerge.State) :
    ∃ firstIn firstOut secondIn good bad : RuleRunner.State,
      Step {} (sent merge) .daemon (.ingress (.ready 7)) firstIn ∧
      Step {} firstIn .daemon (.acceptReady 7) firstOut ∧
      Step repeatRules firstIn .daemon (.acceptReady 7) firstOut ∧
      Step {} firstOut .daemon (.ingress (.ready 7)) secondIn ∧
      Step repeatRules firstOut .daemon (.ingress (.ready 7)) secondIn ∧
      Step {} secondIn .daemon (.discardReady 7) good ∧
      Step repeatRules secondIn .daemon (.redeliverReady 7) bad ∧
      (world firstIn).workerDispatchAt (world firstOut) 0 requestKey ∧
      ¬ (world secondIn).workerDispatchAt (world good) 0 requestKey ∧
      (world secondIn).workerDispatchAt (world bad) 0 requestKey ∧
      (world bad).daemon.workerOutbox = [turn, turn] := by
  refine ⟨buffered (sent merge), accepted merge, buffered (accepted merge), _, _, .ingress _ _ rfl,
    accept {} merge, accept repeatRules merge, .ingress _ _ rfl, .ingress _ _ rfl, discard merge, again merge,
    ⟨turn, rfl, rfl, rfl⟩, ?_, ⟨turn, rfl, rfl, rfl⟩, rfl⟩
  rintro ⟨_, _, _, sentAgain⟩
  have impossible : (1 : Nat) = 2 := congrArg List.length sentAgain
  cases impossible

#print axioms matchingReadyRedeliversExactWork

end Engine.V7.RuleRunner.WorkerRedeliveryControl

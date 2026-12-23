import Engine.RuleRunner

namespace Engine.V7.RuleRunner.ReadyRecoveryControl

open Engine.V6 TimedFleet

private def key : EscalationKey := ⟨0, 0⟩
private def row : Issue := { row := ⟨.in_progress, true, ⟨0, 0⟩⟩ }
private def ticket : StartClock := ⟨key, .architect, 5⟩
private def frame : OpaqueModeDrain.Effect := ⟨8, .executionGrant, .a2, 0⟩
private def sent (merge : OpaqueMerge.State) : State := {
  merge
  mode := OpaqueModeDrain.initial .a2
  native := { limits := some {}, drain := { rows := fun i => if i = 0 then
    { effects := put (fun _ => none) (.executionGrant, 8) (some frame) }
    else {} } }
  fleet := {
    now := 4
    starts := put (fun _ => none) 8 (some ticket)
    sent := put (fun _ => none) 8 (some ())
    fleet := { engine := { world := {
      dispatch := { issues := put (fun _ => none) 0 (some row) }
      daemon := {
        slots := [0]
        attempts := put (fun _ => none) 8 (some ⟨key, .architect, .pending⟩)
        runtimeOutbox := put (fun _ => none) 8 (some key) } } } } } }

private def crashed (merge : OpaqueMerge.State) : State :=
  let s := sent merge
  { s with native := { s.native with drain := s.native.drain.setControl 0 { process := .crashed } } }

private def buffered (merge : OpaqueMerge.State) : State :=
  let s := crashed merge
  { s with native := s.native.ingest s.fleet.now (.ready 8) }

private theorem crashAndIntake (merge : OpaqueMerge.State) :
    Step {} (sent merge) .dispatch (.drain (.crash 0)) (crashed merge) ∧
    Step {} (crashed merge) .daemon (.ingress (.ready 8)) (buffered merge) := by
  exact ⟨.drain (sent merge) rfl (.crash (sent merge).native.drain (sent merge).fleet 0
    (show OpaqueModeDrain.Process.running ≠ .crashed by decide))
    (by simp [sent, State.keepsMode]) (Or.inr (Or.inr (by simp [sent]))), .ingress _ _⟩

private def stored : SavedReady := ⟨ticket, frame, 4⟩

private theorem validBuffered (merge : OpaqueMerge.State) : (buffered merge).validReady 8 stored :=
  ⟨⟨rfl, rfl, rfl⟩, rfl, rfl, by decide, rfl, rfl, rfl, rfl, rfl, rfl, rfl,
    row, rfl, rfl, Or.inl rfl, rfl, rfl, rfl⟩

private theorem deferBuffered (merge : OpaqueMerge.State) :
    ({} : Rules).deferReady (buffered merge) 8 stored :=
  ⟨rfl, rfl, rfl, rfl, validBuffered merge, rfl⟩

private def retained (merge : OpaqueMerge.State) : State :=
  let s := buffered merge
  { s with native := { s.native with
    pendingInput := none
    savedReady := put s.native.savedReady 8 (some stored) } }

private def discarded (merge : OpaqueMerge.State) : State :=
  let s := buffered merge
  { s with native := { s.native with pendingInput := none } }

private theorem tick {rules : Rules} (s : State)
    (loose : s.gap = none) (unattached : s.modeIssue = none) (normal : rules.allowsNormal s.native) :
    let f := { s.fleet with now := s.fleet.now + 1 }
    Step rules s .daemon (.fleet .tick) { s with fleet := f, native := s.native.captureFleet s.fleet .tick f } := by
  intro f
  have native : rules.permitsNativeFleet s .tick f := by
    unfold Rules.permitsNativeFleet
    split
    · trivial
    · exact ⟨normal, trivial⟩
  have drain : rules.permitsDrainFleet s .tick f := by
    unfold Rules.permitsDrainFleet
    split
    · trivial
    · refine ⟨fun i r found => ⟨r, found, rfl, rfl⟩, ?_, ?_⟩
      · rintro i ⟨kind, addr⟩ effect impossible
        cases kind <;> cases impossible
      · rintro i ⟨kind, addr⟩ impossible
        cases kind <;> cases impossible
  exact .fleet s (.native (.tick s.fleet)) (by simp [State.keepsMode, unattached]) loose trivial
    (Or.inr (by simp [TimedFleet.ParentCapacityControls.removedRule])) native drain

/-- The buffered frame is timely, exact and stamped in the current active mode.
A transient crash is not permission to discard it. -/
theorem timelyCrashedReadyNotDiscarded (merge : OpaqueMerge.State) (next : State) :
    ¬ Step {} (buffered merge) .daemon (.discardReady 8) next := by
  intro step
  cases step
  exact (‹¬ ∃ frame, ({} : Rules).deferReady (buffered merge) 8 frame› ⟨stored, deferBuffered merge⟩)

/-- Retaining the frame releases the global buffer and permits the clock
to pass the start deadline without forgetting the sampled arrival. -/
theorem timelyReadyIsDurableAcrossCrash (merge : OpaqueMerge.State) :
    ∃ late, Step {} (sent merge) .dispatch (.drain (.crash 0)) (crashed merge) ∧
      Step {} (crashed merge) .daemon (.ingress (.ready 8)) (buffered merge) ∧
      Step {} (buffered merge) .daemon (.retainReady 8) (retained merge) ∧
      Step {} (retained merge) .daemon (.fleet .tick) late ∧
      late.fleet.now = 5 ∧ late.native.pendingInput = none ∧
      late.native.savedReady 8 = some stored ∧ late.protectedReady 8 := by
  obtain ⟨down, raw⟩ := crashAndIntake merge
  refine ⟨_, down, raw, .retainReady _ _ _ rfl (deferBuffered merge), tick _ rfl rfl trivial,
    rfl, rfl, rfl, ⟨stored, rfl, ?_⟩⟩
  exact validBuffered merge

private def ticked (s : State) : State :=
  let f := { s.fleet with now := s.fleet.now + 1 }
  { s with fleet := f, native := s.native.captureFleet s.fleet .tick f }

private def later (merge : OpaqueMerge.State) : State := ticked (retained merge)

private def booted (merge : OpaqueMerge.State) : State :=
  let s := later merge
  { s with native := { s.native with drain := s.native.drain.setControl 0 { process := .recovered } } }

private def receivedWorld (s : State) : World :=
  let w := s.fleet.fleet.engine.world
  { w with daemon := { w.daemon with
    attempts := put w.daemon.attempts 8 (some ⟨key, .architect, .running⟩)
    architectAuthority := put w.daemon.architectAuthority key (some 8) } }

private theorem bootedEffect (merge : OpaqueMerge.State) :
    ∃ t, Step {} (booted merge) .daemon (.recoverReady 8) t ∧
      t.fleet.results 8 = some (.running 5) ∧ t.native.savedReady 8 = none := by
  let s := booted merge
  let next := receivedWorld s
  let f := NativeTiming.acceptReady s.fleet 8 ticket next
  have receives : Move s.fleet.fleet.engine.world .daemon (.receiveRunning 8) next := by
    exact .receiveRunning _ _ ⟨key, .architect, .pending⟩ row rfl rfl rfl rfl rfl
  have permit : ({} : Rules).permitsDrainFleet s (.connected 8) f := by
    refine ⟨fun i r h => ⟨r, h, rfl, rfl⟩, ?_, ?_⟩
    · rintro i ⟨kind, id⟩ effect noQueue
      cases kind <;> cases noQueue
    · rintro i ⟨kind, id⟩ commits
      cases kind <;> try cases commits
      by_cases si : i = 0 <;> by_cases sid : id = 8
      · subst i
        subst id
        refine ⟨?_, ?_⟩
        · intro e found
          have same : frame = e := Option.some.inj found
          subst e
          exact ⟨row, rfl, Or.inl ⟨show OpaqueModeDrain.Process.recovered ≠ .crashed by decide,
            rfl, rfl, rfl, rfl⟩, rfl, rfl, rfl⟩
        · intro missing
          change some frame = none at missing
          cases missing
      all_goals
        simp [NativeDrain.captureCommit, NativeDrain.world, f, NativeTiming.acceptReady, ticket,
          s, booted, later, ticked, retained, buffered, crashed, sent, key, put, si, sid] at commits
      all_goals exact (si commits.1.symm).elim
  exact ⟨_, .recoverReady s 8 stored next rfl (validBuffered merge)
    ⟨Or.inl ⟨row, rfl, rfl, Or.inl rfl⟩, Or.inr (Rules.permitsEpochZero _ _ _ rfl)⟩
    receives (by simp [s, State.keepsMode, booted, later, ticked, retained, buffered, crashed, sent]) permit,
    rfl, rfl⟩

/-- The same keyed frame lands after boot even though the clock has passed its deadline. -/
theorem bootRecoversTimelyReady (merge : OpaqueMerge.State) :
    Step {} (retained merge) .daemon (.fleet .tick) (later merge) ∧
    Step {} (later merge) .dispatch (.drain (.boot 0)) (booted merge) ∧
    (booted merge).native.savedReady 8 = some stored ∧
    ∃ t, Step {} (booted merge) .daemon (.recoverReady 8) t ∧
      t.fleet.results 8 = some (.running 5) ∧ t.native.savedReady 8 = none := by
  refine ⟨tick _ rfl rfl trivial, ?_, rfl, bootedEffect merge⟩
  exact .drain _ rfl (.boot _ _ 0 rfl)
    (by simp [State.keepsMode, later, ticked, retained, buffered, crashed, sent])
    (Or.inr (Or.inr (by simp [later, ticked, retained, buffered, crashed, sent])))

private theorem blockedDuringCrash (merge : OpaqueMerge.State) :
    ¬ ({} : Rules).readyPermitted (buffered merge) 8 := by
  rintro ⟨clock, next, pending, _, _, _, receives, _, permitted⟩
  have same : ticket = clock := Option.some.inj pending.1
  subst clock
  have observed : next.daemon.attempts 8 = some ⟨key, .architect, .running⟩ := by
    have read {w t : World} (step : Move w .daemon (.receiveRunning 8) t)
        (prior : w.daemon.attempts 8 = some ⟨key, .architect, .pending⟩) :
        t.daemon.attempts 8 = some ⟨key, .architect, .running⟩ := by
      cases step
      have exactRow := Option.some.inj (‹w.daemon.attempts 8 = some _›.symm.trans prior)
      subst_vars
      rfl
    exact read receives rfl
  have hit : NativeDrain.captureCommit (buffered merge).fleet
      (NativeTiming.acceptReady (buffered merge).fleet 8 ticket next) (.connected 8) 0 (.executionGrant, 8) = true := by
    simp [NativeDrain.captureCommit, NativeDrain.world, NativeTiming.acceptReady, ticket, key, buffered, crashed, sent,
      observed, put]
  have effect : ((buffered merge).native.drain.rows 0).effects (.executionGrant, 8) = some frame := rfl
  have captures : (buffered merge).native.drain.permitsFleet (buffered merge).fleet (.connected 8)
      (NativeTiming.acceptReady (buffered merge).fleet 8 ticket next) .original := permitted
  obtain ⟨_, _, active | fault, _⟩ := (captures.2.2 0 _ hit).1 frame effect
  · exact active.1 rfl
  · cases fault.1

private def drops : Rules := { dropsCrashedReady := true }

/-- Removing only crash retention takes the same timely input through discard, tick, and timeout. -/
theorem removedRetentionTimesOutTimelyReady (merge : OpaqueMerge.State) :
    ∃ t, Step drops (buffered merge) .daemon (.discardReady 8) (discarded merge) ∧
      Step drops (discarded merge) .daemon (.fleet .tick) (ticked (discarded merge)) ∧
      Step drops (ticked (discarded merge)) .daemon (.fleet (.timeout 8)) t ∧
      t.fleet.results 8 = some (.timedOut 5) := by
  let s := ticked (discarded merge)
  have skip : Step drops (buffered merge) .daemon (.discardReady 8) (discarded merge) := by
    exact .discardReady _ _ rfl (blockedDuringCrash merge) (by
      rintro ⟨_, impossible, _⟩
      cases impossible)
  let f := { s.fleet with
    fleet := s.fleet.afterFailure 8 ticket .firstTurnTimedOut
    results := put s.fleet.results 8 (some (.timedOut s.fleet.now)) }
  have timeout : TimedFleet.Step s.fleet .daemon (.timeout 8) f :=
    .timeout _ _ ticket ⟨rfl, rfl, rfl⟩ (show 5 ≤ 5 by decide)
  have mode : s.keepsMode f := by simp [State.keepsMode, s, ticked, discarded, buffered, crashed, sent]
  have permits : drops.permitsDrainFleet s (.timeout 8) f := by
    refine ⟨fun i r h => ⟨r, h, rfl, rfl⟩, ?_, ?_⟩
    · rintro i ⟨kind, id⟩ effect impossible
      cases kind <;> cases impossible
    · rintro i ⟨kind, id⟩ impossible
      cases kind <;> cases impossible
  exact ⟨_, skip, tick _ rfl rfl trivial,
    .fleet s (.native timeout) mode rfl trivial (Or.inl rfl) ⟨trivial, rfl, State.noProtectedReady rfl⟩ permits, rfl⟩

#print axioms timelyCrashedReadyNotDiscarded
#print axioms timelyReadyIsDurableAcrossCrash
#print axioms bootRecoversTimelyReady
#print axioms removedRetentionTimesOutTimelyReady

end Engine.V7.RuleRunner.ReadyRecoveryControl

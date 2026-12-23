import Engine.NativeDrainControls
import Engine.Contracts

namespace Engine.V7.Contracts.Proofs.R12a

open Engine.V6 TimedFleet RuleRunner

private def key : EscalationKey := ⟨0, 0⟩
private def ticket : StartClock := ⟨key, .architect, 1⟩
private def pending : Attempt := ⟨key, .architect, .pending⟩
private def row : Issue := { row := ⟨.in_progress, true, ⟨2, 0⟩⟩ }

/-- The same numbered start really arrives at the daemon; this is the next
sample after the shared configured reserve, grant, intent, and send prefix. -/
def architectBuffered (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := grantLaunchState merge 6
  { s with native := { s.native with pendingInput := some (.ready 3) } }

private def runtimeAnswer (s : RuleRunner.State) : World :=
  let w := world s
  { w with daemon := { w.daemon with
    attempts := put w.daemon.attempts 3 (some { pending with phase := .running })
    architectAuthority := put w.daemon.architectAuthority key (some 3) } }

def architectRunning (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := architectBuffered merge
  let f := NativeTiming.acceptReady s.fleet 3 ticket (runtimeAnswer s)
  { s with fleet := f
           native := { s.native.captureFleet s.fleet (.connected 3) f with pendingInput := none } }

theorem architectReadyFromSent (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (grantLaunchState merge 6) .daemon (.ingress (.ready 3)) (architectBuffered merge) ∧
    RuleRunner.Step Original (architectBuffered merge) .daemon (.acceptReady 3) (architectRunning merge) ∧
    (world (architectRunning merge)).currentArchitect key 3 := by
  let s := architectBuffered merge
  let t := architectRunning merge
  have receives : Move (world s) .daemon (.receiveRunning 3) (runtimeAnswer s) :=
    .receiveRunning _ 3 pending row rfl rfl rfl rfl rfl
  have drain : Original.permitsDrainFleet s (.connected 3) t.fleet := by
    change s.native.drain.permitsFleet s.fleet (.connected 3) t.fleet .original
    refine ⟨fun i x found => ⟨x, found, rfl, rfl⟩, ?_, ?_⟩
    · rintro i ⟨kind, id⟩ effect queued
      cases kind <;> cases queued
    · rintro i ⟨kind, id⟩ taken
      cases kind <;> try cases taken
      have atId : id = 3 := by
        by_cases same : id = 3
        · exact same
        · simp [NativeDrain.captureCommit, Ne.symm same] at taken
      subst id
      have atIssue : i = 0 := by
        change decide (0 = i ∧ some ({ pending with phase := .running }) = some ({ pending with phase := .running })) = true at taken
        simpa [eq_comm] using taken
      subst i
      refine ⟨?_, fun _ => rfl⟩
      intro effect queued
      have exact := Option.some.inj queued
      subst effect
      exact ⟨row, rfl, Or.inl ⟨by intro impossible; cases impossible, rfl, rfl, rfl, rfl⟩, rfl, rfl, rfl⟩
  refine ⟨.ingress _ _ rfl, ?_, rfl, rfl⟩
  exact .acceptReady _ 3 ticket (runtimeAnswer s) rfl ⟨rfl, rfl, rfl⟩ rfl
    ⟨Or.inl ⟨row, rfl, rfl, Or.inl rfl⟩, Or.inr (Rules.permitsEpochZero _ _ _ rfl)⟩
    (by change 0 < 1; decide) receives (by intro _ missing; cases missing) drain

private def stopRequest : TerminalRequest := .stop key (.person 0) 0 3
def firstStopReceipt : StopReceipt := ⟨key, .person 0, 1⟩

private def advance (s : RuleRunner.State) (e : TerminalAction) (t : Fleet.State) : RuleRunner.State :=
  let f := s.fleet.afterBase (.terminal e) t
  { s with fleet := f, native := s.native.captureFleet s.fleet (.base (.terminal e)) f }

def stopRequested (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := architectRunning merge
  advance s (.submit 2) (s.fleet.fleet.applyTerminal
    { s.fleet.fleet.terminal with outbox := put s.fleet.fleet.finalRequests 2 (some stopRequest) })

noncomputable def firstCommittedStop (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := stopRequested merge
  advance s (.answer 2) (s.fleet.fleet.applyTerminal
    { s.fleet.fleet.terminal with
      engine := { s.fleet.fleet.engine with world := (world s).stopFamily key row (.person 0) }
      replies := put s.fleet.fleet.finalReplies 2 (some .committed) })

theorem configuredStopFromRunningArchitect (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (architectRunning merge) .agent (.fleet (.base (.terminal (.submit 2)))) (stopRequested merge) ∧
    RuleRunner.Step Original (stopRequested merge) .dispatch (.fleet (.base (.terminal (.answer 2)))) (firstCommittedStop merge) ∧
    (∃ x, (world (firstCommittedStop merge)).dispatch.issues 0 = some x ∧
      x.stopped = some firstStopReceipt ∧ x.row.basis.epoch = 1) ∧
    (world (firstCommittedStop merge)).daemon.attempts 3 = some { pending with phase := .running } := by
  let s := architectRunning merge
  let q := stopRequested merge
  let t := firstCommittedStop merge
  have requested : Fleet.Step s.fleet.fleet .agent (.terminal (.submit 2)) q.fleet.fleet :=
    .terminal _ _ _ _ (.submit _ 2 stopRequest rfl ⟨row, rfl, rfl, rfl, rfl, fun _ impossible => by cases impossible⟩) trivial
  have committed : TerminalCommit stopRequest (world q) (world t) :=
    .stop _ key (.person 0) 0 3 row rfl rfl (Or.inl rfl) rfl rfl (fun _ impossible => by cases impossible)
  have accepted : Fleet.Step q.fleet.fleet .dispatch (.terminal (.answer 2)) t.fleet.fleet :=
    .terminal _ _ _ _ (.accept _ 2 stopRequest _ rfl rfl committed) trivial
  have requestDrain : Original.permitsDrainFleet s (.base (.terminal (.submit 2))) q.fleet := by
    change s.native.drain.permitsFleet s.fleet (.base (.terminal (.submit 2))) q.fleet .original
    refine ⟨fun i x found => ⟨x, found, rfl, rfl⟩, ?_, ?_⟩
    · rintro i ⟨kind, id⟩ effect queued
      cases kind <;> try cases queued
      by_cases numbered : id = 2
      · subst id
        by_cases issued : i = 0
        · subst i
          have selected := Option.some.inj queued
          subst effect
          exact ⟨rfl, rfl, row, rfl, ⟨by intro impossible; cases impossible, rfl, rfl, rfl, rfl⟩⟩
        · simp [NativeDrain.captureQueue, NativeDrain.world, q, stopRequested, advance, stopRequest, key, Ne.symm issued,
            put] at queued
      · simp [NativeDrain.captureQueue, Ne.symm numbered] at queued
    · rintro _ ⟨kind, _⟩ taken
      cases kind <;> cases taken
  have commitDrain : Original.permitsDrainFleet q (.base (.terminal (.answer 2))) t.fleet := by
    change q.native.drain.permitsFleet q.fleet (.base (.terminal (.answer 2))) t.fleet .original
    refine ⟨?_, ?_, ?_⟩
    · intro i x found
      by_cases localRow : i = 0
      · subst i
        have exactRow : row = x := Option.some.inj found
        subst x
        exact ⟨row.withStop key (.person 0), by simp [t, firstCommittedStop, advance, World.stopFamily, key, put], rfl, rfl⟩
      · have absent : (world q).dispatch.issues i = none := by
          change put (fun _ => none) 0 (some row) i = none
          simp [put, localRow]
        rw [absent] at found
        cases found
    · rintro _ ⟨kind, _⟩ _ queued
      cases kind <;> cases queued
    · rintro i ⟨kind, id⟩ taken
      cases kind <;> try cases taken
      have numbered : id = 2 := by
        by_cases same : id = 2
        · exact same
        · simp [NativeDrain.captureCommit, Ne.symm same] at taken
      subst id
      have atIssue : i = 0 := by
        change decide (0 = i) = true at taken
        simpa [eq_comm] using taken
      subst i
      refine ⟨?_, fun _ => rfl⟩
      intro effect queued
      have chosen := Option.some.inj queued
      subst effect
      exact ⟨row, rfl, Or.inl ⟨by intro impossible; cases impossible, rfl, rfl, rfl, rfl⟩, rfl, rfl, trivial⟩
  have submit : RuleRunner.Step Original s .agent (.fleet (.base (.terminal (.submit 2)))) q :=
    .fleet _ (.native (.base _ _ _ _ requested trivial trivial)) (by intro _ missing; cases missing)
      rfl trivial (Or.inl rfl) ⟨trivial, trivial⟩ requestDrain
  have reply : RuleRunner.Step Original q .dispatch (.fleet (.base (.terminal (.answer 2)))) t :=
    .fleet _ (.native (.base _ _ _ _ accepted trivial trivial)) (by intro _ missing; cases missing)
      rfl trivial (Or.inl rfl) ⟨trivial, trivial⟩ commitDrain
  refine ⟨submit, reply, ⟨row.withStop key (.person 0), ?_, rfl, rfl⟩, rfl⟩
  simp [t, firstCommittedStop, advance, World.stopFamily, key, put]

private def resumeEdge : TimedFleet.Event := .base (.engine (.engine (.resumed 0)))

noncomputable def resumedAfterStop (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := firstCommittedStop merge
  let w := (world s).resume 0 (row.withStop key (.person 0))
  let f := s.fleet.afterBase (.engine (.engine (.resumed 0))) { s.fleet.fleet with
    engine := { s.fleet.fleet.engine with world := w } }
  { s with fleet := f, native := s.native.captureFleet s.fleet resumeEdge f }

theorem configuredResumeKeepsOldAttempt (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (firstCommittedStop merge) .dispatch (.fleet resumeEdge) (resumedAfterStop merge) ∧
    (world (resumedAfterStop merge)).daemon.attempts 3 = some { pending with phase := .running } ∧
    ∃ x, (world (resumedAfterStop merge)).dispatch.issues 0 = some x ∧ x.key 0 = ⟨0, 1⟩ := by
  let s := firstCommittedStop merge
  let t := resumedAfterStop merge
  let x := row.withStop key (.person 0)
  have found := (configuredStopFromRunningArchitect merge).2.2.1
  have exactRow : (world s).dispatch.issues 0 = some x := by
    simp [s, x, firstCommittedStop, advance, World.stopFamily, key, put]
  have core := Move.resume (world s) 0 x (.person 0) exactRow rfl rfl
  have native : TimedFleet.Step s.fleet .dispatch resumeEdge t.fleet :=
    .base _ _ _ _ (.engine _ _ _ _ (.engine _ _ _ _ core rfl) trivial trivial) trivial trivial
  have drain : Original.permitsDrainFleet s resumeEdge t.fleet := by
    change s.native.drain.permitsFleet s.fleet resumeEdge t.fleet .original
    refine ⟨?_, ?_, ?_⟩
    · intro i prior present
      by_cases target : i = 0
      · subst i
        have equal := Option.some.inj (present.symm.trans exactRow)
        subst prior
        exact ⟨_, by simp [t, resumedAfterStop, World.resume, put], rfl, rfl⟩
      · exact ⟨prior, by simpa [t, resumedAfterStop, World.resume, put, target] using present, rfl, rfl⟩
    · rintro _ ⟨kind, _⟩ _ queued
      cases kind <;> cases queued
    · rintro _ ⟨kind, _⟩ taken
      cases kind <;> cases taken
  refine ⟨.fleet _ (.native native) (by intro _ missing; cases missing) rfl trivial
    (Or.inl rfl) ⟨trivial, trivial⟩ drain, rfl, _, ?_, rfl⟩
  simp [t, resumedAfterStop, World.resume, put]

#print axioms configuredResumeKeepsOldAttempt

#print axioms configuredStopFromRunningArchitect

#print axioms architectReadyFromSent

end Engine.V7.Contracts.Proofs.R12a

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
  { s with native := s.native.ingest s.fleet.now (.ready 3) }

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
      exact ⟨row, rfl, Or.inl ⟨(by intro impossible; cases impossible), rfl, rfl, rfl, rfl⟩, rfl, rfl, rfl⟩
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
      have authors : (decide (2 = id ∧ s.fleet.fleet.finalRequests id = none) &&
          (q.fleet.fleet.finalRequests id).any (fun req => decide (req.key.issue = i))) = true := by
        change (if (decide (2 = id ∧ s.fleet.fleet.finalRequests id = none) &&
          (q.fleet.fleet.finalRequests id).any (fun req => decide (req.key.issue = i))) then _ else none) =
          some effect at queued
        split at queued
        · assumption
        · cases queued
      have numbered : 2 = id := by
        by_cases same : 2 = id
        · exact same
        · simp [same] at authors
      subst id
      have atIssue : i = 0 := by
        change decide (0 = i) = true at authors
        exact (of_decide_eq_true authors).symm
      subst i
      have selected := Option.some.inj queued
      subst effect
      exact ⟨rfl, rfl, row, rfl, ⟨(by intro impossible; cases impossible), rfl, rfl, rfl, rfl⟩⟩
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
        exact ⟨row.withStop key (.person 0), by
          change ((world q).stopFamily key row (.person 0)).dispatch.issues 0 = _
          simp [World.stopFamily, key, put], rfl, rfl⟩
      · change (world q).dispatch.issues i = some x at found
        change ∃ y, ((world q).stopFamily key row (.person 0)).dispatch.issues i = some y ∧
          y.modeEpoch = x.modeEpoch ∧ y.stepless = x.stepless
        by_cases descendant : (world q).stopDescendant 0 i = true
        · by_cases done : x.row.status = .done
          · exact ⟨x, by simp [World.stopFamily, key, put, localRow, descendant, found, done], rfl, rfl⟩
          · exact ⟨x.withStop (x.key i) (.person 0), by
              simp [World.stopFamily, key, put, localRow, descendant, found, done], rfl, rfl⟩
        · exact ⟨x, by simp [World.stopFamily, key, put, localRow, descendant, found], rfl, rfl⟩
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
      exact ⟨row, rfl, Or.inl ⟨(by intro impossible; cases impossible), rfl, rfl, rfl, rfl⟩, rfl, rfl, trivial⟩
  have submit : RuleRunner.Step Original s .agent (.fleet (.base (.terminal (.submit 2)))) q :=
    .fleet _ (.native (.base _ _ _ _ requested trivial trivial)) (by intro _ missing; cases missing)
      rfl trivial (Or.inl rfl) ⟨trivial, trivial⟩ requestDrain
  have reply : RuleRunner.Step Original q .dispatch (.fleet (.base (.terminal (.answer 2)))) t :=
    .fleet _ (.native (.base _ _ _ _ accepted trivial trivial)) (by intro _ missing; cases missing)
      rfl trivial (Or.inl rfl) ⟨trivial, trivial⟩ commitDrain
  refine ⟨submit, reply, ⟨row.withStop key (.person 0), ?_, rfl, rfl⟩, rfl⟩
  change ((world q).stopFamily key row (.person 0)).dispatch.issues 0 = _
  simp [World.stopFamily, key, put]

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
  have exactRow : (world s).dispatch.issues 0 = some x := by
    change ((world (stopRequested merge)).stopFamily key row (.person 0)).dispatch.issues 0 = _
    simp [x, World.stopFamily, key, put]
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
        exact ⟨{ x with row := x.row.edit .todo false }, by
          change ((world s).resume 0 x).dispatch.issues 0 = _
          simp [World.resume, put], rfl, rfl⟩
      · change (world s).dispatch.issues i = some prior at present
        exact ⟨prior, by
          change ((world s).resume 0 x).dispatch.issues i = some prior
          simpa [World.resume, put, target] using present, rfl, rfl⟩
    · rintro _ ⟨kind, _⟩ _ queued
      cases kind <;> cases queued
    · rintro _ ⟨kind, _⟩ taken
      cases kind <;> cases taken
  refine ⟨.fleet _ (.native native) (by intro _ missing; cases missing) rfl trivial
    (Or.inl rfl) ⟨trivial, trivial⟩ drain, rfl, { x with row := x.row.edit .todo false }, ?_, rfl⟩
  change ((world s).resume 0 x).dispatch.issues 0 = _
  simp [World.resume, put]

/-- The configured boot prefix through the first resume, with no stop feed.
The receipt at 6 follows the actual send at 5. -/
noncomputable def stopResumeState (merge : OpaqueMerge.State) (n : Nat) : RuleRunner.State :=
  if n ≤ 6 then grantLaunchState merge n else
    match n with
    | 7 => architectBuffered merge
    | 8 => architectRunning merge
    | 9 => stopRequested merge
    | 10 => firstCommittedStop merge
    | _ => resumedAfterStop merge

def stopResumeEvent (n : Nat) : RuleRunner.Event :=
  if n < 6 then grantLaunchEvent n else
    match n with
    | 6 => .ingress (.ready 3)
    | 7 => .acceptReady 3
    | 8 => .fleet (.base (.terminal (.submit 2)))
    | 9 => .fleet (.base (.terminal (.answer 2)))
    | _ => .fleet resumeEdge

def stopResumeOwner (n : Nat) : Part :=
  if n < 6 then grantLaunchOwner n else
    match n with
    | 6 | 7 => .daemon
    | 8 => .agent
    | _ => .dispatch

theorem stopResumePrefixStep (merge : OpaqueMerge.State) (n : Nat) (valid : n < 11) :
    ComposedStep Original (stopResumeState merge n) {} (stopResumeOwner n) (stopResumeEvent n)
      none (stopResumeState merge (n + 1)) {} := by
  have edge : RuleRunner.Step Original (stopResumeState merge n) (stopResumeOwner n) (stopResumeEvent n)
      (stopResumeState merge (n + 1)) := by
    by_cases grant : n < 6
    · have old : n ≤ 6 := by omega
      have next : n + 1 ≤ 6 := by omega
      simpa only [stopResumeState, stopResumeOwner, stopResumeEvent, grant, old, next, ite_true] using
        grantLaunchStep merge n grant
    · have remaining : n = 6 ∨ n = 7 ∨ n = 8 ∨ n = 9 ∨ n = 10 := by omega
      rcases remaining with equal | equal | equal | equal | equal <;> subst n
      · exact (architectReadyFromSent merge).1
      · exact (architectReadyFromSent merge).2.1
      · exact (configuredStopFromRunningArchitect merge).1
      · exact (configuredStopFromRunningArchitect merge).2.1
      · exact (configuredResumeKeepsOldAttempt merge).1
  refine ⟨edge, rfl, ?_⟩
  by_cases buffered : n = 7
  · subst n
    exact Or.inr (Or.inr ⟨.ready 3, rfl, Or.inl rfl⟩)
  · refine Or.inr (Or.inl ?_)
    have empty : (stopResumeState merge n).native.pendingInput = none := by
      rcases n with _ | (_ | (_ | (_ | (_ | (_ | (_ | (_ | (_ | (_ | (_ | n)))))))))) <;>
        first | rfl | omega
    simp [RuleRunner.Rules.allowsNormal, empty]

#print axioms stopResumePrefixStep

#print axioms configuredResumeKeepsOldAttempt

#print axioms configuredStopFromRunningArchitect

#print axioms architectReadyFromSent

end Engine.V7.Contracts.Proofs.R12a

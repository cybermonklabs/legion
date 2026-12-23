import Engine.DeparturePrefix
import Engine.Proofs.R9A.WorkerEnable
import Engine.Proofs.R9A.WorkerClaimFrame

namespace Engine.V7.Contracts.Proofs.R9A

open Engine.V6 TimedFleet

private def key : EscalationKey := ⟨0, 0⟩
private def row : Issue := {
  row := ⟨.in_progress, true, ⟨2, 0⟩⟩
  closeBasis := { issueRevision := 2, results := put (fun _ => none) ⟨0, 2⟩ (some .holds) } }
private def request : V3.RequestKey := ⟨0, 0⟩
private def decision : AuthoredDecision := ⟨0, 3, key, 0, request, ⟨0, 4⟩⟩
private abbrev authorLabel : TimedFleet.Event := .base (.engine (.engine (.workDecided 4)))
private abbrev duty : DispatchDuty := .commit 4 decision
private abbrev enqueueLabel : TimedFleet.Event := .base (.work (.enqueue 6 duty))
private abbrev answerLabel : TimedFleet.Event := .base (.work (.answer 6))
private abbrev endLabel : TimedFleet.Event := .base (.engine (.engine (.attemptEnded 3)))

private def wrap (s : RuleRunner.State) (e : TimedFleet.Event) (t : TimedFleet.State) : RuleRunner.State :=
  { s with fleet := t, native := s.native.captureFleet s.fleet e t }

private def replaceWorld (s : Fleet.State) (w : World) : Fleet.State :=
  { s with engine := { s.engine with world := w } }

private def signed (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := R9.dutyDepartureState merge 10
  let w := world s
  wrap s authorLabel (s.fleet.afterBase authorLabel.project
    (replaceWorld s.fleet.fleet { w with agents := { w.agents with decisions := put w.agents.decisions 4 (some decision) } }))

private def queued (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := signed merge
  wrap s enqueueLabel (s.fleet.afterBase enqueueLabel.project
    (s.fleet.fleet.applyWork { s.fleet.fleet.work with requests := put s.fleet.fleet.workRequests 6 (some duty) }))

private def accepted (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := queued merge
  let w := world s
  let work := fun i => if i = 0 then put (w.dispatch.work 0) request (some decision.work) else w.dispatch.work i
  let dispatch := { w.dispatch with work, decided := put w.dispatch.decided 4 (some decision.work) }
  let applied := { s.fleet.fleet.work with
    engine := { s.fleet.fleet.engine with world := { w with dispatch } }
    replies := put s.fleet.fleet.workReplies 6 (some .committed) }
  wrap s answerLabel (s.fleet.afterBase answerLabel.project (s.fleet.fleet.applyWork applied))

private def departed (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := accepted merge
  let w := world s
  wrap s endLabel (s.fleet.afterBase endLabel.project (replaceWorld s.fleet.fleet
    { w with daemon := { w.daemon with attempts := put w.daemon.attempts 3 (some ⟨key, .architect, .ended⟩) } }))

private theorem capturedBase {s : RuleRunner.State} {f : TimedFleet.State} {p e}
    (move : TimedFleet.Step s.fleet p (.base e) f)
    (layout : s.modeIssue = none) (untracked : s.gap = none)
    (native : Original.permitsNativeFleet s (.base e) f)
    (drain : Original.permitsDrainFleet s (.base e) f) :
    RuleRunner.Step Original s p (.fleet (.base e)) (wrap s (.base e) f) :=
  .fleet s (.native move) (RuleRunner.State.keepsModeAtOfKeepsMode (by intro i missing; rw [layout] at missing; cases missing))
    untracked trivial (Or.inl rfl) native drain

private theorem signedEdge (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (R9.dutyDepartureState merge 10) .agent (.fleet authorLabel) (signed merge) := by
  let s := R9.dutyDepartureState merge 10
  let t := signed merge
  have core : Move (world s) .agent (.workDecided 4) (world t) :=
    .decideWork _ 4 _ row decision rfl rfl rfl ⟨rfl, rfl, rfl, rfl, rfl, rfl⟩ rfl
  have actual : TimedFleet.Step s.fleet .agent authorLabel t.fleet :=
    .base _ _ _ _ (.engine _ _ _ _ (.engine _ _ _ _ core rfl) trivial trivial) trivial trivial
  apply capturedBase actual rfl rfl ⟨trivial, trivial⟩
  refine ⟨fun _ x found => ⟨x, found, rfl, rfl⟩, ?_, ?_⟩
  · rintro i ⟨kind, id⟩ stamp captured
    cases kind <;> try cases captured
    change (if (decide (4 = id ∧ (world s).agents.decisions id = none) &&
      ((world t).agents.decisions id).any (fun d => decide (d.key.issue = i))) then _ else none) = some stamp at captured
    split at captured
    · rename_i legal
      have idEq : 4 = id := by
        by_cases same : 4 = id
        · exact same
        · simp [same] at legal
      subst id
      have issueEq : i = 0 := by
        change decide (0 = i) = true at legal
        exact (of_decide_eq_true legal).symm
      subst i
      cases Option.some.inj captured
      exact ⟨rfl, rfl, row, rfl, ⟨(by intro no; cases no), rfl, rfl, rfl, rfl⟩⟩
    · cases captured
  · rintro _ ⟨kind, _⟩ captured
    cases kind <;> cases captured

private theorem initialClaimReady (merge : OpaqueMerge.State) : duty.effect.ready (world (signed merge)) :=
  ⟨_, row, _, rfl, rfl, rfl, rfl,
    ⟨rfl, rfl, rfl, rfl, Or.inl rfl, rfl, rfl, rfl, fun _ _ _ known => by cases known⟩, rfl, rfl⟩

private theorem queuedEdge (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (signed merge) .daemon (.fleet enqueueLabel) (queued merge) := by
  have actual : TimedFleet.Step (signed merge).fleet .daemon enqueueLabel (queued merge).fleet :=
    .base _ _ _ _ (.work _ _ _ _ (.enqueue _ 6 duty (initialClaimReady merge) rfl rfl
      (fun _ no => by cases no)) trivial) trivial trivial
  apply capturedBase actual rfl rfl ⟨trivial, trivial⟩
  refine ⟨fun _ x found => ⟨x, found, rfl, rfl⟩, ?_, ?_⟩
  · rintro _ ⟨kind, _⟩ _ captured
    cases kind <;> cases captured
  · rintro _ ⟨kind, _⟩ captured
    cases kind <;> cases captured

private theorem acceptedEdge (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (queued merge) .dispatch (.fleet answerLabel) (accepted merge) := by
  let s := queued merge
  let t := accepted merge
  have core : Move (world s) .dispatch (.workCommitted 4 decision) (world t) :=
    .commitWork (world s) 4 decision _ row (put ((world s).dispatch.work 0) request (some decision.work)) rfl rfl rfl rfl
      ⟨rfl, rfl, rfl, rfl, Or.inl rfl, rfl, rfl, rfl, fun _ _ _ known => by cases known⟩ rfl rfl
  have actual : TimedFleet.Step s.fleet .dispatch answerLabel t.fleet :=
    .base s.fleet _ _ _ (.work s.fleet.fleet _ _ _ (.execute s.fleet.fleet.work 6 duty (world t) rfl rfl core) trivial) trivial trivial
  apply capturedBase actual rfl rfl ⟨trivial, trivial⟩
  refine ⟨fun _ x found => ⟨x, found, rfl, rfl⟩, ?_, ?_⟩
  · rintro _ ⟨kind, _⟩ _ captured
    cases kind <;> cases captured
  · rintro i ⟨kind, id⟩ taken
    cases kind <;> try cases taken
    change decide (4 = id ∧ 0 = i ∧ (world s).agents.decisions id = some decision ∧
      (world s).dispatch.decided id = none ∧ (world t).dispatch.decided id = some decision.work) = true at taken
    obtain ⟨exactId, exactIssue, _⟩ := of_decide_eq_true taken
    subst id
    subst i
    refine ⟨?_, fun _ => rfl⟩
    intro stamp found
    cases Option.some.inj found
    exact ⟨row, rfl, Or.inl ⟨(by intro no; cases no), rfl, rfl, rfl, rfl⟩, rfl, rfl, trivial⟩

private theorem departedEdge (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (accepted merge) .daemon (.fleet endLabel) (departed merge) := by
  have core : Move (world (accepted merge)) .daemon (.attemptEnded 3) (world (departed merge)) :=
    .endAttempt _ 3 ⟨key, .architect, .running⟩ rfl (by decide)
  have actual : TimedFleet.Step (accepted merge).fleet .daemon endLabel (departed merge).fleet :=
    .base _ _ _ _ (.engine _ _ _ _ (.engine _ _ _ _ core rfl) trivial trivial) trivial ⟨_, rfl, rfl⟩
  apply capturedBase actual rfl rfl ⟨trivial, trivial⟩
  refine ⟨fun _ x found => ⟨x, found, rfl, rfl⟩, ?_, ?_⟩
  · rintro _ ⟨kind, _⟩ _ captured
    cases kind <;> cases captured
  · rintro _ ⟨kind, _⟩ captured
    cases kind <;> cases captured

private theorem reachesCut (merge : OpaqueMerge.State) (n : Nat) (bound : n ≤ 10) :
    RuleRunner.Path Original (RuleRunner.grantLaunchState merge 0) (R9.dutyDepartureState merge n) := by
  induction n with
  | zero => exact .initial
  | succ n old => exact .next (old (by omega)) (R9.dutyDeparturePrefixEdge merge n (by omega)).1

private theorem owedAtCut (merge : OpaqueMerge.State) : WorkerOwed (departed merge) key 4 :=
  ⟨⟨row, rfl, rfl, Or.inl rfl⟩,
    ⟨⟨3, key, ⟨1, 0⟩, .needsGrant⟩, List.mem_cons_self .., rfl, Or.inr ⟨⟨0, 2⟩, rfl⟩⟩,
    rfl, ⟨row, rfl, rfl, rfl, rfl, rfl⟩,
    ⟨request, decision.work, rfl, rfl, rfl, row, 4, decision, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl⟩⟩

private theorem freeArchitectEdge (merge : OpaqueMerge.State) :
    ∃ next, RuleRunner.Step Original (departed merge) .daemon (.fleet (.start key 5)) next := by
  let s := departed merge
  let w := world s
  let clock : StartClock := ⟨key, .architect, s.fleet.now + s.fleet.startLimit⟩
  let after := { w with daemon := { w.daemon with attempts := put w.daemon.attempts 5 (some ⟨key, .architect, .pending⟩) } }
  let f := { s.fleet with fleet := replaceWorld s.fleet.fleet after, starts := put s.fleet.starts 5 (some clock) }
  have unclaimed : w.workerIdUnclaimed 5 := by
    intro i req work known
    change (if i = 0 then put (fun _ => none) request (some decision.work) else fun _ => none) req = some work at known
    by_cases here : i = 0
    · by_cases same : req = request
      · have eq : decision.work = work := Option.some.inj (by simpa [here, put, same] using known)
        subst work
        exact by decide
      · simp [here, put, same] at known
    · simp [here] at known
  have idle : ¬ LiveOrReplacing w key := by
    rintro ⟨id, a, found, _, _, phase⟩
    change put (put (put (fun _ : SessionId => (none : Option Attempt)) 3
      (some ⟨key, .architect, .pending⟩)) 3 (some ⟨key, .architect, .running⟩))
      3 (some ⟨key, .architect, .ended⟩) id = some a at found
    by_cases same : id = 3
    · have eq : (⟨key, .architect, .ended⟩ : Attempt) = a := Option.some.inj (by simpa [put, same] using found)
      subst a
      rcases phase with running | pending <;> contradiction
    · simp [put, same] at found
  have noWait : ¬ w.openPersonWait key := by rintro ⟨_, _, none, _⟩; cases none
  have launch : TimedFleet.Step s.fleet .daemon (.start key 5) f :=
    .start _ _ _ _ (.engine _ _ _ _ (.retryArchitect _ _ _ row 0 rfl rfl (Or.inl rfl)
      (List.mem_cons_self ..) rfl noWait (Nat.le_refl 0)) trivial ⟨⟨0, rfl⟩, (owedAtCut merge).2.1⟩)
      (Nat.le_refl 0) idle rfl rfl
  have permit : Original.permitsDrainFleet s (.start key 5) f := by
    refine ⟨fun _ x known => ⟨x, known, rfl, rfl⟩, ?_, ?_⟩
    · rintro i ⟨kind, id⟩ stamp queued
      cases kind <;> try cases queued
      change (if decide (5 = id ∧ 0 = i ∧ s.fleet.starts id = none) &&
        (f.starts id).any (fun t => decide (t.key = key)) then _ else none) = some stamp at queued
      split at queued
      · rename_i yes
        have exactId : 5 = id := by
          by_cases same : 5 = id
          · exact same
          · simp [same] at yes
        subst id
        have exactIssue : 0 = i := by
          by_cases same : 0 = i
          · exact same
          · simp [same] at yes
        subst i
        cases Option.some.inj queued
        exact ⟨rfl, rfl, row, rfl, (by intro no; cases no), rfl, rfl, rfl, rfl⟩
      · cases queued
    · rintro _ ⟨kind, _⟩ took
      cases kind <;> cases took
  exact ⟨_, .fleet s (.native launch) (RuleRunner.State.keepsModeAtOfKeepsMode (fun _ no => by cases no))
    rfl trivial (Or.inl rfl) ⟨trivial, trivial, RuleRunner.Rules.permitsEpochZero _ _ _ rfl,
      Or.inl ⟨row, rfl, rfl, rfl, rfl, rfl⟩, unclaimed⟩ permit⟩

/-- The real configured prefix commits worker 4 and retires the architect
reader. The same address cannot take an architect start, but its exact
worker start is a legal next edge. -/
theorem claimedWorkerHasOwnLaunch (merge : OpaqueMerge.State) :
    ∃ s t event,
      RuleRunner.Path Original (RuleRunner.grantLaunchState merge 0) s ∧
      WorkerOwed s key 4 ∧
      (∀ next, ¬ RuleRunner.Step Original s .daemon (.fleet (.start key 4)) next) ∧
      (∀ next, ¬ RuleRunner.Step Original s .daemon (.gap (.fleet (.start key 4))) next) ∧
      (∃ next, RuleRunner.Step Original s .daemon (.fleet (.start key 5)) next) ∧
      timedEvent event = some (.worker key 4) ∧ RuleRunner.Step Original s .daemon event t ∧
      (world t).daemon.attempts 4 = some ⟨key, .worker, .pending⟩ := by
  let s := departed merge
  have path : RuleRunner.Path Original (RuleRunner.grantLaunchState merge 0) s :=
    .next (.next (.next (.next (reachesCut merge 10 (by decide)) (signedEdge merge)) (queuedEdge merge))
      (acceptedEdge merge)) (departedEdge merge)
  have owed := owedAtCut merge
  obtain ⟨event, t, label, launches, _, pending, _⟩ := owedWorkerCanAuthor s key 4 owed
    ⟨0, rfl⟩ (List.mem_cons_self ..) rfl rfl rfl rfl (fun _ no => by cases no)
    (RuleRunner.Rules.permitsEpochZero Original _ _ rfl) (fun _ no => by cases no) (by intro no; cases no) rfl
  refine ⟨s, t, event, path, owed, ?_, ?_, freeArchitectEdge merge, label, launches, pending.2.2.2⟩
  · intro next forbidden
    exact (RuleRunner.Step.architectStartHasUnclaimedId (limits := {}) rfl (Or.inl forbidden)) 0 request decision.work rfl rfl
  · intro next forbidden
    exact (RuleRunner.Step.architectStartHasUnclaimedId (limits := {}) rfl (Or.inr forbidden)) 0 request decision.work rfl rfl

private def otherRequest : V3.RequestKey := ⟨0, 1⟩
private def otherDecision : AuthoredDecision := ⟨0, 3, key, 0, otherRequest, ⟨1, 4⟩⟩
private abbrev otherDuty : DispatchDuty := .commit 8 otherDecision

/-- Two requests can be submitted before either claims worker 4. The first
answer binds the ID; the second takes the ordinary refusal with its own
transport and next duty. The retained first answer still replays. -/
theorem competingWorkerClaimIsRefusedAndFirstReplays (merge : OpaqueMerge.State) :
    ∃ debt signed both first refused : TimedFleet.State,
      (let source := queued merge
       ∃ duties, NativeDuties.Step source.native.duties source.fleet source.native.finalization .dispatch
         (.check key ⟨1, 2⟩ (some .holds) 8) duties debt source.native.finalization) ∧
      Move (NativeDrain.world debt) .agent (.workDecided 8) (NativeDrain.world signed) ∧
      TimedFleet.Step signed .daemon (.base (.work (.enqueue 9 otherDuty))) both ∧
      TimedFleet.Step both .dispatch answerLabel first ∧
      TimedFleet.Step first .dispatch (.base (.work (.answer 9))) refused ∧
      (NativeDrain.world refused).dispatch.work 0 request = some decision.work ∧
      (NativeDrain.world refused).dispatch.work 0 otherRequest = none ∧
      (NativeDrain.world refused).dispatch.workRejections 8 = some ⟨9, otherDecision⟩ ∧
      refused.fleet.workReplies 9 = some .preconditionFailed ∧
      NativeDuties.Open refused key (.refusal (.work 9)) ∧
      ∃ sent lost replayed : RequestTransport.Cursor,
        RequestTransport.Step .original refused { id := 6 } .dispatch (.publish 6) sent ∧
        RequestTransport.Step .original refused sent .daemon (.lose 6) lost ∧
        RequestTransport.Step .original refused lost .dispatch (.replay 6 .committed) replayed ∧
        replayed.wire = some .committed := by
  let source := queued merge
  let subject : CheckSubject := ⟨1, 2⟩
  let debt := NativeDuties.recordCheck source.fleet key row subject (some .holds) 8
  have opens : ∃ duties, NativeDuties.Step source.native.duties source.fleet source.native.finalization .dispatch
      (.check key subject (some .holds) 8) duties debt source.native.finalization :=
    ⟨_, .check _ _ _ key subject (some .holds) 8 row rfl rfl rfl (by intro no; cases no) ⟨rfl, rfl⟩⟩
  let w := NativeDrain.world debt
  let authored := { w with agents := { w.agents with decisions := put w.agents.decisions 8 (some otherDecision) } }
  let signed := { debt with fleet := replaceWorld debt.fleet authored }
  have writes : Move w .agent (.workDecided 8) authored :=
    .decideWork _ 8 _ _ otherDecision rfl rfl rfl ⟨rfl, rfl, rfl, rfl, rfl, rfl⟩ rfl
  let queuedWork := { signed.fleet.work with requests := put signed.fleet.workRequests 9 (some otherDuty) }
  let both := signed.afterBase (.work (.enqueue 9 otherDuty)) (signed.fleet.applyWork queuedWork)
  have offer : TimedFleet.Step signed .daemon (.base (.work (.enqueue 9 otherDuty))) both := by
    have ready : otherDuty.effect.ready authored :=
      ⟨_, _, _, rfl, rfl, rfl, rfl,
        ⟨rfl, rfl, rfl, rfl, Or.inl rfl, rfl, rfl, rfl, fun _ _ _ known => by cases known⟩, rfl, rfl⟩
    refine .base _ _ _ _ (.work _ _ _ _ (.enqueue _ 9 otherDuty ready rfl rfl ?_) trivial) trivial trivial
    intro id duplicate
    change put (fun _ => none) 6 (some duty) id = some otherDuty at duplicate
    by_cases same : id = 6 <;> simp [put, same, duty, otherDuty] at duplicate
  let committed := { authored with dispatch := { authored.dispatch with
    work := fun i => if i = 0 then put (authored.dispatch.work 0) request (some decision.work)
      else authored.dispatch.work i
    decided := put authored.dispatch.decided 4 (some decision.work) } }
  let first := both.afterBase answerLabel.project (both.fleet.applyWork
    { both.fleet.work with engine := { both.fleet.engine with world := committed }
                           replies := put both.fleet.workReplies 6 (some .committed) })
  have firstStep : TimedFleet.Step both .dispatch answerLabel first := by
    have core : Move authored .dispatch (.workCommitted 4 decision) committed :=
      .commitWork authored 4 decision _ ({ row with closeBasis := {
        row.closeBasis with results := put row.closeBasis.results subject (some .holds) } })
        (put (authored.dispatch.work 0) request (some decision.work)) rfl rfl rfl rfl
        ⟨rfl, rfl, rfl, rfl, Or.inl rfl, rfl, rfl, rfl, fun _ _ _ known => by cases known⟩ rfl rfl
    exact .base both _ _ _ (.work both.fleet _ _ _ (.execute both.fleet.work 6 duty committed rfl rfl core) trivial) trivial trivial
  let refused := first.afterBase (.work (.answer 9)) (first.fleet.applyWork (first.fleet.work.refuse 9 otherDuty))
  have rejected := collidingWorkIsRefused first.fleet.work 9 8 otherDecision rfl rfl rfl rfl rfl (by
    intro claim
    exact claim.2.2 0 request decision.work rfl rfl)
  have refusedStep : TimedFleet.Step first .dispatch (.base (.work (.answer 9))) refused :=
    .base _ _ _ _ (.work _ _ _ _ rejected.1 trivial) trivial trivial
  refine ⟨debt, signed, both, first, refused, opens, writes, offer, firstStep, refusedStep,
    rfl, rfl, rejected.2.1, rejected.2.2.1, ⟨_, rfl, rfl, rfl⟩, ?_⟩
  exact ⟨_, _, _, .publish _ duty .committed rfl rfl rfl rfl rfl,
    .lose _ .committed rfl rfl, .replay _ duty .committed rfl rfl rfl rfl rfl rfl, rfl⟩

#print axioms competingWorkerClaimIsRefusedAndFirstReplays

#print axioms claimedWorkerHasOwnLaunch

end Engine.V7.Contracts.Proofs.R9A

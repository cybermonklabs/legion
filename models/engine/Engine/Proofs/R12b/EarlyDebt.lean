import Engine.Proofs.R12b.EarlyWakePrefix

namespace Engine.V7.Proofs.R12b.EarlyAnswerTrace

open Engine.V6 Contracts TimedFleet FairContinuation

private def debtKey : EscalationKey := ⟨0, 0⟩
private def parent : Issue := { row := ⟨.in_progress, true, ⟨2, 0⟩⟩ }
private def owed : OwedRecord := ⟨debtKey, 0, 1⟩
private def workerRequest : V3.RequestKey := ⟨0, 1⟩
private def work : V3.WorkRequest := ⟨1, 9⟩
private def decision : AuthoredDecision := ⟨0, 3, debtKey, 0, workerRequest, work⟩
private def entry : DispatchDuty := .commit 4 decision
private def stamp : OpaqueModeDrain.Effect := ⟨4, .workDecision, .a2, 0⟩
private def authorLabel : TimedFleet.Event := .base (.engine (.engine (.workDecided 4)))
private def queueLabel : TimedFleet.Event := .base (.work (.enqueue 5 entry))
private def answerLabel : TimedFleet.Event := .base (.work (.answer 5))

private def updateWorld (s : RuleRunner.State) (w : World) : TimedFleet.State :=
  { s.fleet with fleet := { (fleet s) with engine := { (fleet s).engine with world := w } } }

private def capture (s : RuleRunner.State) (event : TimedFleet.Event) (next : TimedFleet.State) :=
  { s with fleet := next, native := s.native.captureFleet s.fleet event next }

private def authored (merge : OpaqueMerge.State) (faulty : Bool) :=
  let s := wakeCut merge faulty
  capture s authorLabel (updateWorld s { (world s) with agents := { (world s).agents with
    decisions := put (world s).agents.decisions 4 (some decision) } })

private def queued (merge : OpaqueMerge.State) (faulty : Bool) :=
  let s := authored merge faulty
  capture s queueLabel { s.fleet with fleet := { (fleet s) with workRequests := put (fleet s).workRequests 5 (some entry) } }

private def committedWorld (s : RuleRunner.State) : World :=
  { (world s) with dispatch := { (world s).dispatch with
    work := fun i => if i = 0 then put ((world s).dispatch.work 0) workerRequest (some work) else (world s).dispatch.work i
    decided := put (world s).dispatch.decided 4 (some work) } }

def wakeDebtDecided (merge : OpaqueMerge.State) (faulty : Bool) : RuleRunner.State :=
  let s := queued merge faulty
  let f := updateWorld s (committedWorld s)
  capture s answerLabel { f with fleet := { f.fleet with workReplies := put f.fleet.workReplies 5 (some .committed) } }

private theorem authorStep (merge : OpaqueMerge.State) (faulty : Bool) :
    RuleRunner.Step (rules faulty) (wakeCut merge faulty) .agent (.fleet authorLabel) (authored merge faulty) := by
  let s := wakeCut merge faulty
  let t := (authored merge faulty).fleet
  have edge : TimedFleet.Step s.fleet .agent authorLabel t := by
    cases faulty <;> exact .base _ _ _ _ (.engine _ _ _ _ (.engine _ _ _ _
      (.decideWork _ 4 owed parent decision rfl rfl rfl ⟨rfl, rfl, rfl, rfl, rfl, rfl⟩ rfl) rfl)
      trivial trivial) trivial trivial
  have drains : (rules faulty).permitsDrainFleet s authorLabel t := by
    cases faulty <;> refine ⟨fun i row found => ⟨row, found, rfl, rfl⟩, ?_, ?_⟩
    all_goals rintro i ⟨kind, id⟩
    all_goals first
      | (intro fired
         change NativeDrain.captureCommit s.fleet t authorLabel i (kind, id) = true at fired
         cases kind <;> cases fired)
      | (intro effect written; cases kind <;> try cases written
         by_cases hi : i = 0 <;> by_cases hd : id = 4
         · subst i; subst id
           have same : stamp = effect := Option.some.inj written
           subst effect
           exact ⟨rfl, rfl, parent, rfl, (by intro h; cases h), rfl, rfl, rfl, rfl⟩
         all_goals
           change (if (decide (4 = id ∧ (none : Option AuthoredDecision) = none) &&
             ((put (fun _ => none) 4 (some decision) id).any (fun d => decide (d.key.issue = i))))
             then _ else none) = some effect at written
           simp [hi, hd, Ne.symm, put, decision, debtKey] at written)
  cases faulty <;> exact .fleet _ (.native edge) (by intro _ h; cases h) rfl trivial (Or.inl rfl)
    ⟨trivial, trivial⟩ drains

private theorem readyDebt (merge : OpaqueMerge.State) (faulty : Bool) :
    entry.effect.ready (world (authored merge faulty)) := by
  cases faulty <;> exact ⟨owed, parent, _, rfl, rfl, rfl, rfl,
    ⟨rfl, rfl, rfl, rfl, Or.inl rfl, rfl, rfl, rfl, fun _ _ _ absent => by cases absent⟩,
    rfl, rfl⟩

private theorem enqueueStep (merge : OpaqueMerge.State) (faulty : Bool) :
    RuleRunner.Step (rules faulty) (authored merge faulty) .daemon (.fleet queueLabel) (queued merge faulty) := by
  let s := authored merge faulty
  let t := (queued merge faulty).fleet
  have ready : entry.effect.ready (world s) := readyDebt merge faulty
  have edge : TimedFleet.Step s.fleet .daemon queueLabel t := by
    cases faulty <;> exact .base s.fleet .daemon (.work (.enqueue 5 entry)) t.fleet
      (.work (fleet s) .daemon (.enqueue 5 entry) _
        (.enqueue (fleet s).work 5 entry ready rfl rfl (fun _ impossible => by cases impossible)) trivial)
      trivial trivial
  have drains : (rules faulty).permitsDrainFleet s queueLabel t := by
    cases faulty <;> refine ⟨fun i row found => ⟨row, found, rfl, rfl⟩, ?_, ?_⟩
    all_goals rintro i ⟨kind, id⟩
    all_goals first
      | (intro effect written
         change NativeDrain.captureQueue s.native.drain s.fleet t queueLabel i (kind, id) = some effect at written
         cases kind <;> cases written)
      | (intro fired; cases kind <;> cases fired)
  cases faulty <;> exact .fleet _ (.native edge) (by intro _ h; cases h) rfl trivial (Or.inl rfl)
    ⟨trivial, trivial⟩ drains

private theorem dispatchStep (merge : OpaqueMerge.State) (faulty : Bool) :
    RuleRunner.Step (rules faulty) (queued merge faulty) .dispatch (.fleet answerLabel) (wakeDebtDecided merge faulty) := by
  let s := queued merge faulty
  let t := (wakeDebtDecided merge faulty).fleet
  have edge : TimedFleet.Step s.fleet .dispatch answerLabel t := by
    cases faulty <;> exact .base s.fleet .dispatch (.work (.answer 5)) t.fleet
      (.work (fleet s) .dispatch (.answer 5) _ (.execute (fleet s).work 5 entry (committedWorld s) rfl rfl
        (.commitWork _ 4 decision owed parent _ rfl rfl rfl rfl
          ⟨rfl, rfl, rfl, rfl, Or.inl rfl, rfl, rfl, rfl, fun _ _ _ absent => by cases absent⟩ rfl rfl)) trivial)
      trivial trivial
  have drains : (rules faulty).permitsDrainFleet s answerLabel t := by
    cases faulty <;> refine ⟨fun i row found => ⟨row, found, rfl, rfl⟩, ?_, ?_⟩
    all_goals rintro i ⟨kind, id⟩
    all_goals first
      | (intro effect written
         change NativeDrain.captureQueue s.native.drain s.fleet t answerLabel i (kind, id) = some effect at written
         cases kind <;> cases written)
      | (intro wrote; cases kind <;> try cases wrote
         by_cases hi : i = 0 <;> by_cases hd : id = 4
         · subst i; subst id
           refine ⟨?_, fun _ => rfl⟩
           intro effect found
           have exactStamp : stamp = effect := Option.some.inj found
           subst effect
           exact ⟨parent, rfl, Or.inl ⟨(by intro h; cases h), rfl, rfl, rfl, rfl⟩, rfl, rfl, trivial⟩
         all_goals
           change decide (4 = id ∧ 0 = i ∧ _ ∧ _ ∧ _) = true at wrote
           obtain ⟨equalId, equalIssue, _⟩ := of_decide_eq_true wrote
           first | exact (hd equalId.symm).elim | exact (hi equalIssue.symm).elim)
  cases faulty <;> exact .fleet _ (.native edge) (by intro _ h; cases h) rfl trivial (Or.inl rfl)
    ⟨trivial, trivial⟩ drains

/-- Each comparison arm pays the same actual answer debt via the architect's
new work decision, not via clearing the registered wait or changing the issue. -/
theorem wakeDebtCanBeDecided (merge : OpaqueMerge.State) (faulty : Bool) :
    RuleRunner.Path (rules faulty) (wakeCut merge faulty) (wakeDebtDecided merge faulty) ∧
    (world (wakeDebtDecided merge faulty)).dispatch.decided 4 = some work ∧
    (world (wakeDebtDecided merge faulty)).dispatch.work 0 workerRequest = some work := by
  cases faulty <;> exact ⟨.next (.next (.next .initial (authorStep merge _)) (enqueueStep merge _)) (dispatchStep merge _),
    rfl, rfl⟩

#print axioms wakeDebtDecided
#print axioms wakeDebtCanBeDecided

private def workerStart : TimedFleet.Event := .worker debtKey 9
private def pendingWorker : Attempt := ⟨debtKey, .worker, .pending⟩
private def liveWorker : Attempt := ⟨debtKey, .worker, .running⟩
private def workerTicket : StartClock := ⟨debtKey, .worker, 1⟩

private def wakeWorkerPending (merge : OpaqueMerge.State) (faulty : Bool) :=
  let s := wakeDebtDecided merge faulty
  let f := updateWorld s { (world s) with daemon := { (world s).daemon with
    attempts := put (world s).daemon.attempts 9 (some pendingWorker)
    workerTickets := put (world s).daemon.workerTickets 9 (some ⟨debtKey, workerRequest, work, 9, parent.modeEpoch⟩) } }
  capture s workerStart { f with starts := put f.starts 9 (some workerTicket) }

private theorem workerStaged (merge : OpaqueMerge.State) (faulty : Bool) :
    RuleRunner.Step (rules faulty) (wakeDebtDecided merge faulty) .daemon (.fleet workerStart)
      (wakeWorkerPending merge faulty) := by
  let s := wakeDebtDecided merge faulty
  let t := (wakeWorkerPending merge faulty).fleet
  have core : TimedFleet.Step s.fleet .daemon workerStart t := by
    cases faulty <;>
      exact .worker _ debtKey 9 _ (.engine _ _ _ _ (.workerIntent _ debtKey 9 parent workerRequest work
        rfl rfl (Or.inl rfl) (List.mem_cons_self ..) rfl rfl rfl rfl) trivial
        ⟨⟨0, rfl⟩, ⟨_, List.mem_cons_self .., rfl, Or.inr ⟨⟨0, 2⟩, rfl⟩⟩⟩) rfl rfl
  have source : RuleRunner.currentWorkerAuthorization s.native.drain s.fleet debtKey 9 := by
    cases faulty <;> exact ⟨workerRequest, work, rfl, rfl, rfl, parent, 4, decision,
      rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl⟩
  have drain : (rules faulty).permitsDrainFleet s workerStart t := by
    cases faulty <;> refine ⟨fun _ row found => ⟨row, found, rfl, rfl⟩, ?_, ?_⟩
    all_goals rintro i ⟨kind, id⟩
    all_goals first
      | (intro wrote
         change NativeDrain.captureCommit s.fleet t workerStart i (kind, id) = true at wrote
         cases kind <;> cases wrote)
      | (intro effect captured; cases kind <;> try cases captured
         change (if decide (9 = id ∧ 0 = i ∧ s.fleet.starts id = none) &&
           (t.starts id).any (fun ticket => decide (ticket.key = debtKey)) then _ else none) = some effect at captured
         by_cases atId : id = 9
         · subst id
           by_cases atIssue : i = 0
           · subst i
             have exactEffect : (⟨9, .start, .a2, 0⟩ : OpaqueModeDrain.Effect) = effect := Option.some.inj captured
             subst effect
             exact ⟨rfl, rfl, parent, rfl, (by intro h; cases h), rfl, rfl, rfl, rfl⟩
           · simp [Ne.symm atIssue] at captured
         · simp [Ne.symm atId] at captured)
  cases faulty <;> exact .fleet _ (.native core) (by intro _ h; cases h) rfl trivial (Or.inl rfl)
    ⟨trivial, trivial, (rules _).permitsEpochZero _ _ rfl,
      Or.inl ⟨parent, rfl, rfl, rfl, rfl, rfl⟩, Or.inl source⟩ drain

private def wakeWorkerSent (merge : OpaqueMerge.State) (faulty : Bool) :=
  let s := wakeWorkerPending merge faulty
  let f := updateWorld s { (world s) with daemon := { (world s).daemon with
    runtimeOutbox := put (world s).daemon.runtimeOutbox 9 (some debtKey) } }
  capture s (.send 9) { f with sent := put f.sent 9 (some ()) }

private theorem workerSent (merge : OpaqueMerge.State) (faulty : Bool) :
    RuleRunner.Step (rules faulty) (wakeWorkerPending merge faulty) .daemon (.fleet (.send 9))
      (wakeWorkerSent merge faulty) := by
  let s := wakeWorkerPending merge faulty
  let t := (wakeWorkerSent merge faulty).fleet
  have core : TimedFleet.Step s.fleet .daemon (.send 9) t := by
    cases faulty <;> exact .send _ _ workerTicket _ ⟨rfl, rfl, rfl⟩
      (.engine _ _ _ _ (.engine _ _ _ _ (.sendStart _ 9 pendingWorker parent rfl rfl rfl rfl) rfl)
        trivial ⟨0, rfl⟩)
  have drain : (rules faulty).permitsDrainFleet s (.send 9) t := by
    cases faulty <;> refine ⟨fun _ row found => ⟨row, found, rfl, rfl⟩, ?_, ?_⟩
    all_goals rintro i ⟨kind, id⟩
    all_goals first
      | (intro effect queued; cases kind <;> try cases queued
         by_cases atId : id = 9
         · subst id
           by_cases atIssue : i = 0
           · subst i
             have exactEffect : (⟨9, .executionGrant, .a2, 0⟩ : OpaqueModeDrain.Effect) = effect :=
               Option.some.inj queued
             subst effect
             exact ⟨rfl, rfl, parent, rfl, (by intro h; cases h), rfl, rfl, rfl, rfl⟩
           · have pending : (NativeDrain.world s.fleet).daemon.attempts 9 = some pendingWorker := rfl
             simp only [NativeDrain.captureQueue, pending] at queued
             cases old : (s.native.drain.rows i).effects (.start, 9) <;>
               simp [old, debtKey, pendingWorker, Ne.symm atIssue] at queued
         · simp [NativeDrain.captureQueue, atId] at queued)
      | (intro wrote; cases kind <;> try cases wrote
         by_cases atId : id = 9
         · subst id
           have atIssue : i = 0 := by
             change decide (0 = i ∧ some debtKey = some debtKey) = true at wrote
             simpa [eq_comm] using wrote
           subst i
           refine ⟨?_, fun _ => rfl⟩
           intro effect found
           have exactEffect : (⟨9, .start, .a2, 0⟩ : OpaqueModeDrain.Effect) = effect := Option.some.inj found
           subst effect
           exact ⟨parent, rfl, Or.inl ⟨(by intro h; cases h), rfl, rfl, rfl, rfl⟩, rfl, rfl, rfl⟩
         · simp [NativeDrain.captureCommit, Ne.symm atId] at wrote)
  cases faulty <;> refine .fleet _ (.native core) (by intro _ h; cases h) rfl (Or.inl rfl) (Or.inl rfl)
    ⟨trivial, trivial, ?_⟩ drain
  all_goals
    intro a found
    have same : pendingWorker = a := Option.some.inj found
    subst a
    exact ⟨Or.inl ⟨parent, rfl, rfl, Or.inl rfl⟩, (rules _).permitsEpochZero _ _ rfl⟩

private def wakeWorkerBuffered (merge : OpaqueMerge.State) (faulty : Bool) :=
  let s := wakeWorkerSent merge faulty
  { s with native := s.native.ingest s.fleet.now (.ready 9) }

private def wakeWorkerWorld (merge : OpaqueMerge.State) (faulty : Bool) : World :=
  let w := world (wakeWorkerBuffered merge faulty)
  { w with daemon := { w.daemon with
    attempts := put w.daemon.attempts 9 (some liveWorker)
    workerOutbox := w.daemon.emitWorkerTurn 9 .worker } }

def wakeWorkerRunning (merge : OpaqueMerge.State) (faulty : Bool) : RuleRunner.State :=
  let s := wakeWorkerBuffered merge faulty
  let f := NativeTiming.acceptReady s.fleet 9 workerTicket (wakeWorkerWorld merge faulty)
  { s with fleet := f, native := { s.native.captureFleet s.fleet (.connected 9) f with pendingInput := none } }

private theorem workerReady (merge : OpaqueMerge.State) (faulty : Bool) :
    RuleRunner.Step (rules faulty) (wakeWorkerBuffered merge faulty) .daemon (.acceptReady 9)
      (wakeWorkerRunning merge faulty) := by
  let s := wakeWorkerBuffered merge faulty
  let f := (wakeWorkerRunning merge faulty).fleet
  have actual : Move (world s) .daemon (.receiveRunning 9) (wakeWorkerWorld merge faulty) := by
    cases faulty <;> exact .receiveRunning _ _ pendingWorker parent rfl rfl rfl rfl rfl
  have drain : (rules faulty).permitsDrainFleet s (.connected 9) f := by
    cases faulty <;> refine ⟨fun _ row found => ⟨row, found, rfl, rfl⟩, ?_, ?_⟩
    all_goals rintro i ⟨kind, id⟩
    all_goals first
      | (intro _ queued; cases kind <;> cases queued)
      | (intro wrote; cases kind <;> try cases wrote
         by_cases atId : id = 9
         · subst id
           have atIssue : i = 0 := by
             change decide (0 = i ∧ some liveWorker = some liveWorker) = true at wrote
             simpa [eq_comm] using wrote
           subst i
           refine ⟨?_, fun _ => rfl⟩
           intro effect found
           have exactEffect : (⟨9, .executionGrant, .a2, 0⟩ : OpaqueModeDrain.Effect) = effect :=
             Option.some.inj found
           subst effect
           exact ⟨parent, rfl, Or.inl ⟨(by intro h; cases h), rfl, rfl, rfl, rfl⟩, rfl, rfl, rfl⟩
         · simp [NativeDrain.captureCommit, Ne.symm atId] at wrote)
  cases faulty <;> exact .acceptReady _ _ _ _ rfl ⟨rfl, rfl, rfl⟩ rfl
    ⟨Or.inl ⟨parent, rfl, rfl, Or.inl rfl⟩, Or.inr ((rules _).permitsEpochZero _ _ rfl)⟩
    (by change 0 < 1; decide) actual (by intro _ h; cases h) drain

def wakeWorkerFinished (merge : OpaqueMerge.State) (faulty : Bool) : RuleRunner.State :=
  AttemptEnd.state (wakeWorkerRunning merge faulty) 9 liveWorker

theorem wakeWorkerLifecycle (merge : OpaqueMerge.State) (faulty : Bool) :
    RuleRunner.Path (rules faulty) (wakeDebtDecided merge faulty) (wakeWorkerFinished merge faulty) ∧
    (world (wakeWorkerRunning merge faulty)).daemon.attempts 9 = some liveWorker ∧
    (world (wakeWorkerFinished merge faulty)).daemon.attempts 9 = some { liveWorker with phase := .ended } := by
  cases faulty <;> exact ⟨.next (.next (.next (.next (.next .initial (workerStaged merge _)) (workerSent merge _))
    (.ingress _ _ rfl)) (workerReady merge _)) (AttemptEnd.step rfl rfl rfl rfl rfl (Or.inl rfl)), rfl, rfl⟩

#print axioms wakeWorkerRunning
#print axioms wakeWorkerFinished
#print axioms wakeWorkerLifecycle

private def secondAsk : PersonAsk := ⟨debtKey, 0, .issueProgress⟩
private def secondAuthor : TimedFleet.Event := .base (.engine (.engine (.authorAsk 7 3)))
private def secondCommit : TimedFleet.Event := .base (.engine (.engine (.commitAsk 7)))
private def secondDeclare : TimedFleet.Event := .base (.engine (.engine (.declarePersonWait 0 7 3)))
private def secondRegister : TimedFleet.Event := .base (.engine (.engine (.acceptPersonWait 0)))
private def secondStamp : OpaqueModeDrain.Effect := ⟨7, .personAsk, .a2, 0⟩

private def secondAuthored (merge : OpaqueMerge.State) (faulty : Bool) :=
  let s := wakeWorkerFinished merge faulty
  capture s secondAuthor (updateWorld s { (world s) with agents := { (world s).agents with
    personAskIntents := put (world s).agents.personAskIntents 7 (some secondAsk) } })

private def secondCommitted (merge : OpaqueMerge.State) (faulty : Bool) :=
  let s := secondAuthored merge faulty
  capture s secondCommit (updateWorld s { (world s) with dispatch := { (world s).dispatch with
    personAsks := put (world s).dispatch.personAsks 7 (some secondAsk) } })

private def secondDeclared (merge : OpaqueMerge.State) (faulty : Bool) :=
  let s := secondCommitted merge faulty
  capture s secondDeclare (updateWorld s { (world s) with agents := { (world s).agents with
    personWaitIntents := put (world s).agents.personWaitIntents 0 (some 7) } })

def secondWaitCut (merge : OpaqueMerge.State) (faulty : Bool) :=
  let s := secondDeclared merge faulty
  if faulty then s else
    capture s secondRegister (updateWorld s { (world s) with daemon := { (world s).daemon with
      personWaits := put (world s).daemon.personWaits 0 (some 7) } })

private theorem authorSecond (merge : OpaqueMerge.State) (faulty : Bool) :
    RuleRunner.Step (rules faulty) (wakeWorkerFinished merge faulty) .agent (.fleet secondAuthor)
      (secondAuthored merge faulty) := by
  let s := wakeWorkerFinished merge faulty
  let t := (secondAuthored merge faulty).fleet
  have edge : TimedFleet.Step s.fleet .agent secondAuthor t := by
    cases faulty <;> exact .base _ _ _ _ (.engine _ _ _ _ (.engine _ _ _ _
      (.authorAsk _ 7 0 3 secondAsk parent rfl rfl rfl rfl ⟨rfl, rfl⟩ (List.mem_cons_self ..)) rfl)
      trivial trivial) trivial trivial
  have drain : (rules faulty).permitsDrainFleet s secondAuthor t := by
    cases faulty <;> refine ⟨fun _ row found => ⟨row, found, rfl, rfl⟩, ?_, ?_⟩
    all_goals rintro i ⟨kind, id⟩
    all_goals first
      | (intro wrote
         change NativeDrain.captureCommit s.fleet t secondAuthor i (kind, id) = true at wrote
         cases kind <;> cases wrote)
      | (intro effect queued; cases kind <;> try cases queued
         change (if decide (7 = id ∧ (world s).agents.personAskIntents id = none) &&
           (t.fleet.engine.world.agents.personAskIntents id).any (fun a => decide (a.key.issue = i))
           then _ else none) = some effect at queued
         by_cases atId : id = 7
         · subst id
           by_cases atIssue : i = 0
           · subst i
             have same : secondStamp = effect := Option.some.inj queued
             subst effect
             exact ⟨rfl, rfl, parent, rfl, (by intro h; cases h), rfl, rfl, rfl, rfl⟩
           · simp [secondAsk, debtKey, Ne.symm atIssue] at queued
         · simp [Ne.symm atId] at queued)
  cases faulty <;> exact .fleet _ (.native edge) (by intro _ h; cases h) rfl trivial (Or.inl rfl)
    ⟨trivial, secondAsk, rfl, ⟨parent, rfl, rfl, Or.inl rfl⟩,
      ⟨_, List.mem_cons_self .., rfl, Or.inr ⟨⟨0, 2⟩, rfl⟩⟩,
      ⟨rfl, rfl⟩, Or.inl ⟨⟨parent, rfl, rfl, rfl, rfl, rfl⟩, rfl⟩⟩ drain

private theorem commitSecond (merge : OpaqueMerge.State) (faulty : Bool) :
    RuleRunner.Step (rules faulty) (secondAuthored merge faulty) .dispatch (.fleet secondCommit)
      (secondCommitted merge faulty) := by
  let s := secondAuthored merge faulty
  let t := (secondCommitted merge faulty).fleet
  have edge : TimedFleet.Step s.fleet .dispatch secondCommit t := by
    cases faulty <;> exact .base _ _ _ _ (.engine _ _ _ _ (.engine _ _ _ _
      (.commitAsk _ 7 secondAsk parent rfl rfl rfl rfl) rfl) trivial trivial) trivial trivial
  have drain : (rules faulty).permitsDrainFleet s secondCommit t := by
    cases faulty <;> refine ⟨fun _ row found => ⟨row, found, rfl, rfl⟩, ?_, ?_⟩
    all_goals rintro i ⟨kind, id⟩
    all_goals first
      | (intro effect queued
         change NativeDrain.captureQueue s.native.drain s.fleet t secondCommit i (kind, id) = some effect at queued
         cases kind <;> cases queued)
      | (intro wrote; cases kind <;> try cases wrote
         change (decide (7 = id ∧ (world s).dispatch.personAsks id = none) &&
           (t.fleet.engine.world.dispatch.personAsks id).any (fun a => decide (a.key.issue = i))) = true at wrote
         by_cases atId : id = 7
         · subst id
           have atIssue : i = 0 := by
             change decide (0 = i) = true at wrote
             exact (of_decide_eq_true wrote).symm
           subst i
           refine ⟨?_, fun _ => rfl⟩
           intro effect found
           have same : secondStamp = effect := Option.some.inj found
           subst effect
           exact ⟨parent, rfl, Or.inl ⟨(by intro h; cases h), rfl, rfl, rfl, rfl⟩, rfl, rfl, trivial⟩
         · simp [Ne.symm atId] at wrote)
  cases faulty <;> exact .fleet _ (.native edge) (by intro _ h; cases h) rfl trivial (Or.inl rfl) ⟨trivial, trivial⟩ drain

private theorem declareSecond (merge : OpaqueMerge.State) (faulty : Bool) :
    RuleRunner.Step (rules faulty) (secondCommitted merge faulty) .agent (.fleet secondDeclare)
      (secondDeclared merge faulty) := by
  let s := secondCommitted merge faulty
  let t := (secondDeclared merge faulty).fleet
  have edge : TimedFleet.Step s.fleet .agent secondDeclare t := by
    cases faulty <;> exact .base _ _ _ _ (.engine _ _ _ _ (.engine _ _ _ _
      (.declarePersonWait _ 7 0 3 secondAsk parent rfl rfl rfl rfl ⟨rfl, rfl⟩ (List.mem_cons_self ..)) rfl)
      trivial trivial) trivial trivial
  have drain : (rules faulty).permitsDrainFleet s secondDeclare t := by
    cases faulty <;> refine ⟨fun _ row found => ⟨row, found, rfl, rfl⟩, ?_, ?_⟩
    all_goals first
      | (rintro _ ⟨kind, _⟩ _ queued; cases kind <;> cases queued)
      | (rintro _ ⟨kind, _⟩ committed; cases kind <;> cases committed)
  cases faulty <;> exact .fleet _ (.native edge) (by intro _ h; cases h) rfl trivial (Or.inl rfl)
    ⟨trivial, secondAsk, rfl, rfl, ⟨parent, rfl, rfl, Or.inl rfl⟩,
      ⟨_, List.mem_cons_self .., rfl, Or.inr ⟨⟨0, 2⟩, rfl⟩⟩,
      ⟨rfl, rfl⟩, Or.inl ⟨⟨parent, rfl, rfl, rfl, rfl, rfl⟩, rfl⟩⟩ drain

private theorem registerSecond (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (secondDeclared merge false) .daemon (.fleet secondRegister) (secondWaitCut merge false) := by
  let s := secondDeclared merge false
  let t := (secondWaitCut merge false).fleet
  have edge : TimedFleet.Step s.fleet .daemon secondRegister t :=
    .base _ _ _ _ (.engine _ _ _ _ (.engine _ _ _ _ (.acceptPersonWait _ 0 7 rfl rfl) rfl) trivial trivial)
      trivial trivial
  have drain : Original.permitsDrainFleet s secondRegister t := by
    refine ⟨fun _ row found => ⟨row, found, rfl, rfl⟩, ?_, ?_⟩
    · rintro _ ⟨kind, _⟩ _ queued; cases kind <;> cases queued
    · rintro _ ⟨kind, _⟩ committed; cases kind <;> cases committed
  exact .fleet _ (.native edge) (by intro _ h; cases h) rfl trivial (Or.inl rfl)
    ⟨trivial, 7, secondAsk, rfl, rfl, rfl, rfl, ⟨parent, rfl, rfl, Or.inl rfl⟩,
      ⟨_, List.mem_cons_self .., rfl, Or.inr ⟨⟨0, 2⟩, rfl⟩⟩⟩ drain

/-- The older answered wait in the faulty run still blocks idle-choice
scope. Only the original can register the new unanswered wait. -/
theorem secondWaitSafetyCut (merge : OpaqueMerge.State) :
    RuleRunner.Path Original (wakeWorkerFinished merge false) (secondWaitCut merge false) ∧
    RuleRunner.Path dropsWakeRules (wakeWorkerFinished merge true) (secondWaitCut merge true) ∧
    (world (secondWaitCut merge false)).openPersonWait debtKey ∧
    (world (secondWaitCut merge true)).daemon.personWaits 0 = some 2 ∧
    (world (secondWaitCut merge true)).dispatch.personAnswers 2 = some () ∧
    ∀ faulty, ¬ NativeChoice.idleScope (secondWaitCut merge faulty).fleet debtKey := by
  refine ⟨.next (.next (.next (.next .initial (authorSecond merge false)) (commitSecond merge false))
      (declareSecond merge false)) (registerSecond merge),
    .next (.next (.next .initial (authorSecond merge true)) (commitSecond merge true)) (declareSecond merge true),
    ⟨7, secondAsk, rfl, rfl, rfl, rfl⟩, rfl, rfl, ?_⟩
  intro faulty idle
  cases faulty
  · exact idle.2.2.1 7 secondAsk rfl rfl rfl
  · exact idle.2.2.1 2 _ rfl rfl rfl

#print axioms secondWaitCut
#print axioms secondWaitSafetyCut

end Engine.V7.Proofs.R12b.EarlyAnswerTrace

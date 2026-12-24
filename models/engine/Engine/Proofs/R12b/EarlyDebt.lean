import Engine.Proofs.R12b.EarlyWakePrefix
import Engine.Proofs.R12b.PulseTail
import Engine.Proofs.R12a2.CloseMail

namespace Engine.V7.Proofs.R12b.EarlyAnswerTrace

open Engine.V6 Contracts TimedFleet FairContinuation
open Engine.V7.Contracts.Proofs.R12a2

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
           · have wrote : t.fleet.engine.world.agents.personAskIntents 7 = some secondAsk := rfl
             rw [wrote] at queued
             have unequal : decide (0 = i) = false := decide_eq_false (Ne.symm atIssue)
             change (if _ && decide (0 = i) then _ else none) = some effect at queued
             simp [unequal] at queued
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

private theorem secondWaitNoWorker (merge : OpaqueMerge.State) (faulty : Bool) (id : Nat) (key : EscalationKey) :
    (world (secondWaitCut merge faulty)).daemon.attempts id ≠ some ⟨key, .worker, .running⟩ := by
  intro found
  by_cases worker : id = 9
  · subst id; cases faulty <;> cases found
  · by_cases architect : id = 3
    · subst id; cases faulty <;> cases found
    · cases faulty <;>
        change put (put (put (put (put (fun _ : Nat => (none : Option Attempt))
          3 (some ⟨debtKey, .architect, .pending⟩)) 3 (some ⟨debtKey, .architect, .running⟩))
          9 (some pendingWorker)) 9 (some liveWorker)) 9 (some { liveWorker with phase := .ended }) id =
            some ⟨key, .worker, .running⟩ at found
      all_goals simp [put, worker, architect] at found

private def waitingCut (merge : OpaqueMerge.State) (faulty : Bool) : RuleRunner.State :=
  if faulty then atClock (secondWaitCut merge true) 1 else secondWaitCut merge false

private def wakeSettlement (merge : OpaqueMerge.State) (faulty : Bool) : Prefix (rules faulty) 12 where
  state
    | 0 => wakeCut merge faulty
    | 1 => authored merge faulty
    | 2 => queued merge faulty
    | 3 => wakeDebtDecided merge faulty
    | 4 => wakeWorkerPending merge faulty
    | 5 => wakeWorkerSent merge faulty
    | 6 => wakeWorkerBuffered merge faulty
    | 7 => wakeWorkerRunning merge faulty
    | 8 => wakeWorkerFinished merge faulty
    | 9 => secondAuthored merge faulty
    | 10 => secondCommitted merge faulty
    | 11 => secondDeclared merge faulty
    | _ => waitingCut merge faulty
  sender _ := {}
  owner
    | 0 | 8 | 10 => .agent
    | 2 | 9 => .dispatch
    | _ => .daemon
  event
    | 0 => .fleet authorLabel
    | 1 => .fleet queueLabel
    | 2 => .fleet answerLabel
    | 3 => .fleet workerStart
    | 4 => .fleet (.send 9)
    | 5 => .ingress (.ready 9)
    | 6 => .acceptReady 9
    | 7 => .fleet (AttemptEnd.label 9)
    | 8 => .fleet secondAuthor
    | 9 => .fleet secondCommit
    | 10 => .fleet secondDeclare
    | _ => .fleet (if faulty then .tick else secondRegister)
  senderEvent _ := none
  valid n earlier := by
    rcases n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | later
    · cases faulty <;> exact CloseMail.normalLocalStep (authorStep merge _) trivial
    · cases faulty <;> exact CloseMail.normalLocalStep (enqueueStep merge _) trivial
    · cases faulty <;> exact CloseMail.normalLocalStep (dispatchStep merge _) trivial
    · cases faulty <;> exact CloseMail.normalLocalStep (workerStaged merge _) trivial
    · cases faulty <;> exact CloseMail.normalLocalStep (workerSent merge _) trivial
    · cases faulty <;> exact CloseMail.normalLocalStep (.ingress _ _ rfl) trivial
    · cases faulty <;> exact ⟨workerReady merge _, rfl, Or.inr (Or.inr ⟨.ready 9, rfl, Or.inl rfl⟩)⟩
    · cases faulty <;> exact CloseMail.normalLocalStep (AttemptEnd.step rfl rfl rfl rfl rfl (Or.inl rfl)) trivial
    · cases faulty <;> exact CloseMail.normalLocalStep (authorSecond merge _) trivial
    · cases faulty <;> exact CloseMail.normalLocalStep (commitSecond merge _) trivial
    · cases faulty <;> exact CloseMail.normalLocalStep (declareSecond merge _) trivial
    · cases faulty
      · exact CloseMail.normalLocalStep (registerSecond merge) trivial
      · exact CloseMail.normalLocalStep (settledClockStep (rules := dropsWakeRules)
          (secondWaitCut merge true) 0 rfl rfl rfl rfl (secondWaitNoWorker merge true)) trivial
    · omega

private def wakeGrant : RuleRunner.RequestRef := .grant 3
private def wakeGrantReply : RuleRunner.ReplyPayload := .grant (.committed ⟨0, 2⟩)
def wakeReceivedMail := CloseMail.received {} wakeGrant wakeGrantReply

private def wakeReceivesGrant (merge : OpaqueMerge.State) (faulty : Bool) : Prefix (rules faulty) 3 where
  state _ := waitingCut merge faulty
  sender
    | 0 => {}
    | 1 => CloseMail.offered {} wakeGrant
    | 2 => CloseMail.arrived {} wakeGrant
    | _ => wakeReceivedMail
  owner
    | 0 => .dispatch
    | _ => .daemon
  event
    | 0 => .sender (.offer wakeGrant)
    | 1 => .sender (.arrive wakeGrant)
    | _ => .sender (.receive wakeGrant)
  senderEvent
    | 0 => some (.offer wakeGrant)
    | 1 => some (.arrive wakeGrant)
    | _ => some (.receive wakeGrant)
  valid n earlier := by
    have exactReply : RuleRunner.DurableReply (waitingCut merge faulty) wakeGrant = some wakeGrantReply := by
      cases faulty <;> rfl
    have request : RuleRunner.RequestRecorded (waitingCut merge faulty) wakeGrant := by
      cases faulty <;> intro missing <;> cases missing
    have noInput : (waitingCut merge faulty).native.pendingInput = none := by cases faulty <;> rfl
    obtain ⟨offer, arrives, receive⟩ := CloseMail.exchange (rules := rules faulty)
      (fun _ h => by cases h) request exactReply (CloseMail.vacantEmpty wakeGrant) noInput
    rcases n with _ | _ | _ | later
    · exact offer
    · exact arrives
    · exact receive
    · omega

private def wakeToWaiting (merge : OpaqueMerge.State) (faulty : Bool) : Prefix (rules faulty) 26 :=
  appendPrefix (wakePrefix merge faulty) (wakeSettlement merge faulty)
    (wakePrefixEnds merge faulty).1.symm (wakePrefixEnds merge faulty).2.symm

def wakeMatchedPrefix (merge : OpaqueMerge.State) (faulty : Bool) : Prefix (rules faulty) 29 :=
  appendPrefix (wakeToWaiting merge faulty) (wakeReceivesGrant merge faulty)
    (appendPrefixEnd (wakePrefix merge faulty) (wakeSettlement merge faulty) _ _).1.symm
    (appendPrefixEnd (wakePrefix merge faulty) (wakeSettlement merge faulty) _ _).2.symm

theorem wakeMatchedPrefixEnds (merge : OpaqueMerge.State) (faulty : Bool) :
    (wakeMatchedPrefix merge faulty).state 29 = waitingCut merge faulty ∧
      (wakeMatchedPrefix merge faulty).sender 29 = wakeReceivedMail :=
  appendPrefixEnd (wakeToWaiting merge faulty) (wakeReceivesGrant merge faulty) _ _

#print axioms wakeReceivedMail
#print axioms wakeMatchedPrefix
#print axioms wakeMatchedPrefixEnds

private def wakePulse : RuleRunner.Event := .fleet (.base (.engine (.engine (.wakePersonWait 0))))
private def badWaitPoint (merge : OpaqueMerge.State) (n : Nat) :=
  atClock (secondWaitCut merge true) (1 + n)

private theorem wakeIdleBlocked (merge : OpaqueMerge.State) (n : Nat) (k : EscalationKey) :
    ¬ NativeChoice.idleScope (badWaitPoint merge n).fleet k := by
  intro idle
  obtain ⟨res, occupied, same, _⟩ := idle.2.1
  change res ∈ [⟨3, debtKey, ⟨1, 0⟩, .needsGrant⟩] at occupied
  have only := List.mem_singleton.mp occupied
  subst res
  have root : k = debtKey := same.symm
  subst k
  exact idle.2.2.1 2 _ rfl rfl rfl

private theorem wakeChoiceStable (merge : OpaqueMerge.State) (n : Nat) :
    let s := badWaitPoint merge n
    s.native.choice.capture s.fleet s.fleet = s.native.choice := by
  let s := badWaitPoint merge n
  let choice := s.native.choice
  have empty (k stamp) (candidate : choice.candidate k stamp) : False := by
    change (_ ∧ NativeChoice.idleScope (secondDeclared merge true).fleet k) ∨
      (NativeChoice.ready (secondDeclared merge true).fleet k ∧ _) at candidate
    rcases candidate with ⟨_, idle⟩ | ⟨ready, _⟩
    · exact wakeIdleBlocked merge n k idle
    · exact wakeIdleBlocked merge n k ready.1
  have candidates : (choice.capture s.fleet s.fleet).candidate = choice.candidate := by
    funext k stamp
    apply propext
    constructor
    · rintro (⟨_, scope⟩ | ⟨ready, _⟩)
      · exact (wakeIdleBlocked merge n k scope).elim
      · exact (wakeIdleBlocked merge n k ready.1).elim
    · exact fun candidate => (empty k stamp candidate).elim
  have superseded : (choice.capture s.fleet s.fleet).superseded = choice.superseded := by
    funext k stamp
    apply propext
    constructor
    · rintro (old | ⟨candidate, _⟩)
      · exact old
      · exact (empty k stamp candidate).elim
    · exact Or.inl
  have frame : ({ choice with
      candidate := (choice.capture s.fleet s.fleet).candidate
      superseded := (choice.capture s.fleet s.fleet).superseded } : NativeChoice.State) = choice := by
    rw [candidates, superseded]
  exact frame

theorem retainedAnswerWakeStutters (merge : OpaqueMerge.State) (n : Nat) :
    RuleRunner.Step dropsWakeRules (badWaitPoint merge n) .daemon wakePulse (badWaitPoint merge n) := by
  let s := badWaitPoint merge n
  let event : TimedFleet.Event := .base (.engine (.engine (.wakePersonWait 0)))
  have registered : RegisteredWait s debtKey 2 :=
    ⟨_, rfl, rfl, rfl, rfl, parent, rfl, rfl, Or.inl rfl⟩
  have held : (fleet s).hasAdmittedSlot debtKey :=
    ⟨_, List.mem_cons_self .., rfl, Or.inr ⟨⟨0, 2⟩, rfl⟩⟩
  have takes := (registeredWaitWakeResults s debtKey 2 registered rfl held rfl rfl rfl
    ⟨parent, rfl, rfl, rfl, rfl, rfl⟩).2.1
  have drain : s.native.drain.afterFleet s.fleet event s.fleet = s.native.drain := by
    apply NativeDrain.afterFleetUnchanged
    rintro i ⟨kind, id⟩
    cases kind <;> exact ⟨rfl, rfl⟩
  have meter : NativeTiming.meters s.fleet s.native.spent s.fleet.now = s.native.spent := by
    funext id
    unfold NativeTiming.meters
    split <;> simp
  have cfg : s.native.limits = some {} := rfl
  have pending : s.native.pendingRelease = none := rfl
  have frame : s.native.captureFleet s.fleet event s.fleet = s.native := by
    have choice : s.native.choice.capture s.fleet s.fleet = s.native.choice := wakeChoiceStable merge n
    have observes : NativeChoice.observesFleet event = true := rfl
    have duties : s.native.duties.captureFleet s.fleet s.fleet event = s.native.duties := rfl
    simp only [RuleRunner.NativeState.captureFleet, RuleRunner.NativeState.afterFleet, cfg, Option.isSome, ite_true,
      meter, drain, pending, observes, Bool.and_true, duties, choice, event, RuleRunner.NativeState.captureWorkerEnd,
      Option.bind]
    generalize s.native = previous at cfg pending ⊢
    cases previous; cases cfg; cases pending
    rfl
  change RuleRunner.Step dropsWakeRules s .daemon wakePulse
    { s with native := s.native.captureFleet s.fleet event s.fleet } at takes
  rw [frame] at takes
  exact takes

def retainedWaitTail (merge : OpaqueMerge.State) : Runner dropsWakeRules :=
  pulseTail (secondWaitCut merge true) wakeReceivedMail 1 wakePulse
    (fun n => CloseMail.normalLocalStep (retainedAnswerWakeStutters merge n) trivial)
    (fun n => CloseMail.normalLocalStep (settledClockStep (rules := dropsWakeRules)
      (secondWaitCut merge true) (1 + n) rfl rfl rfl rfl (secondWaitNoWorker merge true)) trivial)

def answeredWaitTail (merge : OpaqueMerge.State) : Runner Original where
  state := atClock (secondWaitCut merge false)
  sender _ := wakeReceivedMail
  owner _ := .daemon
  event _ := .fleet .tick
  senderEvent _ := none
  valid n := by
    simp only [Nat.not_lt_zero, ite_false]
    exact CloseMail.normalLocalStep (settledClockStep (rules := Original)
      (secondWaitCut merge false) n rfl rfl rfl rfl (secondWaitNoWorker merge false)) trivial

theorem retainedWaitTailKeepsAnsweredAsk (merge : OpaqueMerge.State) (n : Nat) :
    RegisteredWait ((retainedWaitTail merge).state n) debtKey 2 ∧
    (world ((retainedWaitTail merge).state n)).dispatch.personAnswers 2 = some () :=
  ⟨⟨_, rfl, rfl, rfl, rfl, parent, rfl, rfl, Or.inl rfl⟩, rfl⟩

#print axioms retainedAnswerWakeStutters
#print axioms retainedWaitTail
#print axioms answeredWaitTail
#print axioms retainedWaitTailKeepsAnsweredAsk

def wakeOriginalRun (merge : OpaqueMerge.State) : Runner Original :=
  (wakeMatchedPrefix merge false).join (answeredWaitTail merge) rfl
    (wakeMatchedPrefixEnds merge false).1.symm (wakeMatchedPrefixEnds merge false).2.symm

def wakeMutantRun (merge : OpaqueMerge.State) : Runner dropsWakeRules :=
  (wakeMatchedPrefix merge true).join (retainedWaitTail merge) rfl
    (wakeMatchedPrefixEnds merge true).1.symm (wakeMatchedPrefixEnds merge true).2.symm

def wakeRun (merge : OpaqueMerge.State) (faulty : Bool) : Runner (rules faulty) :=
  match faulty with
  | false => wakeOriginalRun merge
  | true => wakeMutantRun merge

theorem wakeRunBefore (merge : OpaqueMerge.State) (faulty : Bool) :
    let r := wakeRun merge faulty
    let p := wakeMatchedPrefix merge faulty
    (∀ n ≤ 29, r.state n = p.state n ∧ r.sender n = p.sender n) ∧
    ∀ n < 29, r.owner n = p.owner n ∧ r.event n = p.event n ∧ r.senderEvent n = p.senderEvent n := by
  cases faulty
  · exact (wakeMatchedPrefix merge false).joinBefore (answeredWaitTail merge) rfl
      (wakeMatchedPrefixEnds merge false).1.symm (wakeMatchedPrefixEnds merge false).2.symm
  · exact (wakeMatchedPrefix merge true).joinBefore (retainedWaitTail merge) rfl
      (wakeMatchedPrefixEnds merge true).1.symm (wakeMatchedPrefixEnds merge true).2.symm

def wakeTailLabel (faulty : Bool) (n : Nat) : RuleRunner.Event :=
  if faulty && decide (n % 2 = 0) then wakePulse else .fleet .tick

theorem wakeRunAfter (merge : OpaqueMerge.State) (faulty : Bool) (n : Nat) :
    (wakeRun merge faulty).owner (29 + n) = .daemon ∧
    (wakeRun merge faulty).event (29 + n) = wakeTailLabel faulty n ∧
    (wakeRun merge faulty).senderEvent (29 + n) = none := by
  cases faulty
  · let p := wakeMatchedPrefix merge false
    let t := answeredWaitTail merge
    have start := (wakeMatchedPrefixEnds merge false).1.symm
    have mail := (wakeMatchedPrefixEnds merge false).2.symm
    exact ⟨(p.joinOwnerAtTail t rfl start mail n).trans rfl, (p.joinEventAtTail t rfl start mail n).trans rfl,
      p.joinSenderEventAtTail t rfl start mail n⟩
  · let p := wakeMatchedPrefix merge true
    let t := retainedWaitTail merge
    have start := (wakeMatchedPrefixEnds merge true).1.symm
    have mail := (wakeMatchedPrefixEnds merge true).2.symm
    refine ⟨(p.joinOwnerAtTail t rfl start mail n).trans ?_, (p.joinEventAtTail t rfl start mail n).trans ?_,
      p.joinSenderEventAtTail t rfl start mail n⟩
    · change (if n % 2 = 0 then Part.daemon else .daemon) = _
      split <;> rfl
    · change (if n % 2 = 0 then wakePulse else .fleet .tick) = _
      unfold wakeTailLabel
      by_cases atPulse : n % 2 = 0 <;> simp [atPulse]

theorem wakeMutantDoesNotLoseRegistration (merge : OpaqueMerge.State) (n : Nat) (earlier : 13 ≤ n) :
    (world ((wakeMutantRun merge).state n)).daemon.personWaits 0 = some 2 ∧
    (world ((wakeMutantRun merge).state n)).dispatch.issues 0 = some parent := by
  by_cases early : n < 29
  · have same : (wakeMutantRun merge).state n = (wakeMatchedPrefix merge true).state n :=
      ((wakeRunBefore merge true).1 n (by omega)).1
    rw [same]
    rcases n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _
      | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | later <;> first | omega | exact ⟨rfl, rfl⟩
  · obtain ⟨k, rfl⟩ := Nat.exists_eq_add_of_le (show 29 ≤ n by omega)
    have tail : (wakeMutantRun merge).state (29 + k) = (retainedWaitTail merge).state k :=
      (wakeMatchedPrefix merge true).joinStateAtTail (retainedWaitTail merge) rfl
        (wakeMatchedPrefixEnds merge true).1.symm (wakeMatchedPrefixEnds merge true).2.symm k
    rw [tail]
    exact ⟨rfl, rfl⟩

#print axioms wakeOriginalRun
#print axioms wakeMutantRun
#print axioms wakeRunBefore
#print axioms wakeRunAfter
#print axioms wakeMutantDoesNotLoseRegistration

private theorem wakeMutantNativeOwner (merge : OpaqueMerge.State) (n : Nat) (earlier : 13 ≤ n) :
    let s := (wakeMutantRun merge).state n
    RuleRunner.nativeDeciderOwns s.native.drain s.fleet debtKey ∧
    (s.native.drain.ledger s.fleet 0).phase = .active .a2 ∧ s.gap = none := by
  by_cases early : n < 29
  · have state : (wakeMutantRun merge).state n = (wakeMatchedPrefix merge true).state n :=
      ((wakeRunBefore merge true).1 n (by omega)).1
    change RuleRunner.nativeDeciderOwns ((wakeMutantRun merge).state n).native.drain
      ((wakeMutantRun merge).state n).fleet debtKey ∧ _ = _ ∧ _
    rw [state]
    rcases n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _
      | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | later <;>
      first | omega | exact ⟨⟨parent, rfl, rfl, rfl, rfl, rfl⟩, rfl, rfl⟩
  · obtain ⟨k, rfl⟩ := Nat.exists_eq_add_of_le (show 29 ≤ n by omega)
    have state : (wakeMutantRun merge).state (29 + k) = (retainedWaitTail merge).state k :=
      (wakeMatchedPrefix merge true).joinStateAtTail (retainedWaitTail merge) rfl
        (wakeMatchedPrefixEnds merge true).1.symm (wakeMatchedPrefixEnds merge true).2.symm k
    change RuleRunner.nativeDeciderOwns ((wakeMutantRun merge).state (29 + k)).native.drain
      ((wakeMutantRun merge).state (29 + k)).fleet debtKey ∧ _ = _ ∧ _
    rw [state]
    exact ⟨⟨parent, rfl, rfl, rfl, rfl, rfl⟩, rfl, rfl⟩

theorem wakeMutantNeverWakes (merge : OpaqueMerge.State) :
    ∀ n ≥ 12, ¬ IssueReplaced (wakeMutantRun merge) n debtKey ∧
      ¬ WakeOn (wakeMutantRun merge) n (debtKey, 2) := by
  intro n later
  have unchanged : (world ((wakeMutantRun merge).state n)).dispatch.issues 0 = some parent := by
    by_cases exactly : n = 12
    · subst n
      have same : (wakeMutantRun merge).state 12 = (wakeMatchedPrefix merge true).state 12 :=
        ((wakeRunBefore merge true).1 12 (by decide)).1
      rw [same]
      rfl
    · exact (wakeMutantDoesNotLoseRegistration merge n (by omega)).2
  constructor
  · rintro ⟨row, found, closed | ⟨stop, stopped, _⟩ | rekeyed⟩
    all_goals have same : row = parent := Option.some.inj (found.symm.trans unchanged)
    all_goals subst row
    · cases closed
    · cases stopped
    · exact rekeyed rfl
  · intro woke
    have still := (wakeMutantDoesNotLoseRegistration merge (n + 1) (by omega)).1
    have impossible : some 2 = (none : Option Nat) := still.symm.trans woke.2.2.1
    cases impossible

theorem wakeMutantRefutesReplay (merge : OpaqueMerge.State) (input : InputTrace) :
    ¬ replay (wakeMutantRun merge) (project (wakeMutantRun merge) input) := by
  intro safe
  let r := wakeMutantRun merge
  let b := project r input
  have atWait := ((wakeRunBefore merge true).1 13 (by decide)).1
  have registered : RegisteredWait (r.state 13) debtKey 2 := by
    change RegisteredWait ((wakeRun merge true).state 13) debtKey 2
    rw [atWait]
    exact ⟨_, rfl, rfl, rfl, rfl, parent, rfl, rfl, Or.inl rfl⟩
  have answered : (world (r.state 13)).dispatch.personAnswers 2 = some () := by
    change (world ((wakeRun merge true).state 13)).dispatch.personAnswers 2 = some ()
    rw [atWait]
    rfl
  rcases safe.1.2.2.1 13 debtKey 2 registered answered with exit | progress
  · obtain ⟨m, post, replaced | handoff⟩ := exit
    · exact (wakeMutantNeverWakes merge m (by omega)).1 replaced
    · obtain ⟨switched, _, nativeSwitch, _, fence, epoch, old, target, abort, res, payload, owed, record, tail⟩ := handoff
      have phase := (wakeMutantNativeOwner merge m post).2.1
      cases phase.symm.trans tail.2.2.2.1
  · have jointly : JointWakeAvailability r 13 debtKey 2 := by
      intro lower begin recurrent k next
      obtain ⟨m, later, runnable⟩ := recurrent k next
      have ⟨owns, _, gap⟩ := wakeMutantNativeOwner merge m (by omega)
      exact ⟨m, later, runnable, owns, fun _ tracked => by cases gap.symm.trans tracked⟩
    obtain ⟨m, post, woke, _⟩ := progress jointly
    have still := (wakeMutantDoesNotLoseRegistration merge (m + 1) (by omega)).1
    have impossible : some 2 = (none : Option Nat) := still.symm.trans woke.2.2.2.1
    cases impossible

#print axioms wakeMutantNeverWakes
#print axioms wakeMutantRefutesReplay

private def settledWakePoint (merge : OpaqueMerge.State) (faulty : Bool) (n : Nat) :=
  atClock (secondWaitCut merge faulty) n

private theorem settledWakeNoOpenDuty (merge : OpaqueMerge.State) (faulty : Bool) (n : Nat)
    (k : EscalationKey) (d : NativeDuties.Duty) :
    ¬ NativeDuties.Open (settledWakePoint merge faulty n).fleet k d := by
  cases d with
  | work id =>
    rintro ⟨_, found, _, missing⟩
    by_cases same : id = 4
    · subst id; cases faulty <;> cases missing
    · cases faulty <;> change put (fun _ : Nat => (none : Option OwedRecord)) 4 (some owed) id = some _ at found
      all_goals simp [put, same] at found
  | refusal id => rintro ⟨_, found, _⟩; cases faulty <;> cases found
  | parent id => rintro ⟨_, _, ⟨_, found⟩, _, _⟩; cases faulty <;> cases found

theorem settledWakeDutyQuiet (merge : OpaqueMerge.State) (faulty : Bool) (n : Nat)
    (d : NativeDuties.Duty) (attempt : Nat) {next f z} :
    ¬ NativeDuties.Step (settledWakePoint merge faulty n).native.duties (settledWakePoint merge faulty n).fleet
      (settledWakePoint merge faulty n).native.finalization .daemon (.delivery d attempt) next f z := by
  intro move
  obtain ⟨_, _, k, opened, _⟩ := move.deliveryExactly
  exact settledWakeNoOpenDuty merge faulty n k d opened

private theorem settledWakeLedgerActive (merge : OpaqueMerge.State) (faulty : Bool) (n i : Nat) :
    let s := settledWakePoint merge faulty n
    ∃ mode, (s.native.drain.ledger s.fleet i).phase = .active mode := by
  let s := settledWakePoint merge faulty n
  change ∃ mode, (s.native.drain.ledger s.fleet i).phase = .active mode
  have noControl : s.native.drain.control i = none := by cases faulty <;> rfl
  unfold NativeDrain.State.ledger
  rw [noControl]
  cases (NativeDrain.world s.fleet).dispatch.issues i <;> exact ⟨_, rfl⟩

theorem settledWakeScopedQuiet (merge : OpaqueMerge.State) (faulty : Bool) (n : Nat) (e : RuleRunner.Event) :
    ¬ scopedDispatchSelected (settledWakePoint merge faulty n) e := by
  rintro (⟨i, epoch, addr, source, ⟨old, target, phase⟩, _⟩ | ⟨i, epoch, source, attached, _⟩ |
    ⟨i, epoch, duty, disp, _, record⟩ | ⟨id, authoredDecision, rejected, _⟩ |
    ⟨i, attempt, source, successor, _, cancellation⟩)
  · obtain ⟨_, active⟩ := settledWakeLedgerActive merge faulty n i
    cases active.symm.trans phase
  · cases faulty <;> cases attached
  · obtain ⟨_, _, _, _, target, phase, _⟩ := record
    obtain ⟨_, active⟩ := settledWakeLedgerActive merge faulty n i
    cases active.symm.trans phase
  · obtain ⟨_, found, missing, _⟩ := rejected
    by_cases same : id = 4
    · subst id; cases faulty <;> cases missing
    · cases faulty <;> change put (fun _ : Nat => (none : Option AuthoredDecision)) 4
        (some decision) id = some authoredDecision at found
      all_goals simp [put, same] at found
  · obtain ⟨_, ⟨old, target, phase⟩⟩ := cancellation.1
    obtain ⟨_, active⟩ := settledWakeLedgerActive merge faulty n i
    cases active.symm.trans phase

private theorem settledWakeRecordedReply (merge : OpaqueMerge.State) (faulty : Bool) (n : Nat)
    (req : RuleRunner.RequestRef) (nonWork : ∀ id, req ≠ .work id)
    (recorded : RuleRunner.RequestRecorded (settledWakePoint merge faulty n) req) :
    wakeReceivedMail.reply req ≠ none := by
  cases req with
  | work id => exact (nonWork id rfl).elim
  | grant id =>
    by_cases same : id = 3
    · subst id; intro absent; cases absent
    · have absent : (fleet (settledWakePoint merge faulty n)).grants id = none := by
        cases faulty <;> change put (fun _ => (none : Option Admission.Reservation)) 3 (some _) id = none <;>
          simp [put, same]
      exact (recorded absent).elim
  | parent id => cases faulty <;> exact (recorded rfl).elim
  | terminal id => cases faulty <;> exact (recorded rfl).elim

theorem settledWakeSenderQuiet (merge : OpaqueMerge.State) (faulty : Bool) (n : Nat)
    {p action next}
    (step : RuleRunner.SenderStep (settledWakePoint merge faulty n) wakeReceivedMail p action next) :
    ¬ senderSelected action := by
  intro selected
  cases step <;> try cases selected
  case offer => exact settledWakeRecordedReply merge faulty n _ (by assumption) (by assumption) (by assumption)
  case receive => exact settledWakeRecordedReply merge faulty n _ (by assumption) (by assumption) (by assumption)
  case retry => exact settledWakeRecordedReply merge faulty n _ (by assumption) (by assumption) (by assumption)
  case arrive =>
    expose_names
    have noOffer : wakeReceivedMail.offered req = none := by
      simp [wakeReceivedMail, CloseMail.received, CloseMail.arrived, CloseMail.offered, put]
    cases noOffer.symm.trans offered

#print axioms settledWakeDutyQuiet
#print axioms settledWakeScopedQuiet
#print axioms settledWakeSenderQuiet

private theorem wakeTailOnlyAttempt {merge faulty n id a}
    (found : (world (settledWakePoint merge faulty n)).daemon.attempts id = some a) :
    (id = 3 ∧ a = ⟨debtKey, .architect, .running⟩) ∨ (id = 9 ∧ a = { liveWorker with phase := .ended }) := by
  by_cases architect : id = 3
  · subst id; cases faulty <;> exact Or.inl ⟨rfl, (Option.some.inj found).symm⟩
  · by_cases worker : id = 9
    · subst id; cases faulty <;> exact Or.inr ⟨rfl, (Option.some.inj found).symm⟩
    · cases faulty <;>
        change put (put (put (put (put (fun _ : Nat => (none : Option Attempt))
          3 (some ⟨debtKey, .architect, .pending⟩)) 3 (some ⟨debtKey, .architect, .running⟩))
          9 (some pendingWorker)) 9 (some liveWorker)) 9 (some { liveWorker with phase := .ended }) id = some a at found
      all_goals simp [put, worker, architect] at found

private theorem wakeTailNoPending {merge faulty n id ticket}
    (pending : (settledWakePoint merge faulty n).fleet.pending id ticket) : False := by
  rcases wakeTailOnlyAttempt (merge := merge) (faulty := faulty) (n := n) pending.2.2 with
    ⟨_, same⟩ | ⟨_, same⟩ <;> cases congrArg Attempt.phase same

private theorem wakeTailSlotKey {merge faulty n key}
    (held : (fleet (settledWakePoint merge faulty n)).hasAdmittedSlot key) : key = debtKey := by
  obtain ⟨res, member, same, _⟩ := held
  have only : res ∈ [⟨3, debtKey, ⟨1, 0⟩, .needsGrant⟩] := by cases faulty <;> exact member
  have sameRes := List.mem_singleton.mp only
  subst res
  exact same.symm

private def wakeTailPulse (faulty : Bool) (event : RuleRunner.Event) : Prop :=
  faulty = true ∧ event = wakePulse

private theorem wakeTailNoRelease {merge faulty n res}
    (held : res ∈ (fleet (settledWakePoint merge faulty n)).occupied)
    (reason : (∃ why, (fleet (settledWakePoint merge faulty n)).grantReplies res.id = some (.refused why)) ∨
      ∃ row, (world (settledWakePoint merge faulty n)).dispatch.issues res.key.issue = some row ∧
        (row.key res.key.issue ≠ res.key ∨ row.row.status = .done ∨ row.row.status = .backlog ∨
          row.row.status = .icebox ∨ row.row.status = .triage)) : False := by
  have only : res ∈ [⟨3, debtKey, ⟨1, 0⟩, .needsGrant⟩] := by cases faulty <;> exact held
  have equal := List.mem_singleton.mp only
  subst res
  rcases reason with ⟨why, refused⟩ | ⟨row, found, obsolete⟩
  · cases faulty <;> cases refused
  · have same : parent = row := by cases faulty <;> exact Option.some.inj found
    subst row
    rcases obsolete with changed | done | backlog | icebox | triage
    · exact changed rfl
    · cases done
    · cases backlog
    · cases icebox
    · cases triage

private theorem wakeTailDaemonBase {merge faulty n action next}
    (step : Fleet.Step (fleet (settledWakePoint merge faulty n)) .daemon action next)
    (guard : (settledWakePoint merge faulty n).fleet.baseGuard action)
    (selected : DaemonHandler (.base action) ∨ ∃ id duty, action = .work (.enqueue id duty)) :
    wakeTailPulse faulty (.fleet (.base action)) := by
  rcases selected with handler | ⟨_, _, rfl⟩
  · cases action <;> try cases handler
    case admission event =>
      cases event <;> try cases handler
      case reserve =>
        cases step
        cases ‹Admission.Step _ _ _ _›
        have space := (by assumption : (fleet (settledWakePoint merge faulty n)).occupied.length <
          (fleet (settledWakePoint merge faulty n)).engine.capacity)
        cases faulty <;> exact (Nat.lt_irrefl 1 space).elim
      case release =>
        cases step
        cases ‹Admission.Step _ _ _ _›
        exact (wakeTailNoRelease (by assumption) (by assumption)).elim
    case engine action =>
      cases action <;> try cases handler
      case enqueue =>
        cases step
        cases ‹V7.Step _ _ _ _› <;> expose_names
        · obtain ⟨linked, _, _, _, _, _, _, _, _⟩ := current
          cases faulty <;> change put (fun _ : IssueId => (none : Option IssueId)) 0 none _ = some _ at linked <;>
            simp [put] at linked
        · cases faulty <;> cases recorded
      case engine event =>
        cases event <;> try cases handler
        case wakePersonWait issue =>
          obtain ⟨id, ask, row, registration, answer, asked, found, _, _⟩ := guard
          have atIssue : issue = 0 := by
            by_cases same : issue = 0
            · exact same
            · cases faulty <;> change put (put (fun _ : IssueId => (none : Option Issue)) 0 _) 0
                (some parent) issue = some row at found <;> simp [put, same] at found
          subst issue
          cases faulty
          · have exactId : id = 7 := (Option.some.inj registration).symm
            subst id; cases answer
          · exact ⟨rfl, rfl⟩
        case nudgeArchitect =>
          cases step
          cases ‹V7.Step _ _ _ _›
          cases ‹Move _ _ _ _›
          expose_names
          exact (settledWakeNoOpenDuty merge faulty n _ (.work _) ⟨_, recorded, rfl, openAct⟩).elim
  · cases step
    cases ‹WorkStep _ _ _ _›
    expose_names
    cases ‹DispatchDuty› with
    | deliver id => obtain ⟨_, _, found, _⟩ := ready; cases faulty <;> cases found
    | commit id decision =>
      obtain ⟨clock, _, _, recorded, keyEq, _, _, _, fresh, _⟩ := ready
      exact (settledWakeNoOpenDuty merge faulty n _ (.work id) ⟨clock, recorded, keyEq, fresh⟩).elim

#print axioms wakeTailDaemonBase

private theorem wakeTailWorkerAlreadyLaunched {merge faulty n} {k : EscalationKey}
    {id : Nat} {req : V3.RequestKey} {payload : V3.WorkRequest}
    (committed : (world (settledWakePoint merge faulty n)).dispatch.work k.issue req = some payload)
    (chosen : payload.worker = id) :
    (world (settledWakePoint merge faulty n)).daemon.attempts id ≠ none := by
  have actual :
      (if k.issue = 0 then put (fun _ => (none : Option V3.WorkRequest)) workerRequest (some work)
        else fun _ => none) req = some payload := by cases faulty <;> exact committed
  by_cases atRoot : k.issue = 0
  · by_cases atRequest : req = workerRequest
    · subst req
      have found : some work = some payload := by simpa [atRoot, put] using actual
      have same := Option.some.inj found
      subst payload
      change 9 = id at chosen
      subst id
      cases faulty <;> intro noAttempt <;> cases noAttempt
    · simp [atRoot, atRequest, put] at actual
  · simp [atRoot] at actual

private def wakeDaemonTimed : TimedFleet.Event → Prop
  | .start .. => True
  | .base action => DaemonHandler (.base action) ∨ ∃ id duty, action = .work (.enqueue id duty)
  | event => DaemonHandler event

private theorem wakeTailDaemonTimed {merge faulty n event t}
    (edge : TimedFleet.Step (settledWakePoint merge faulty n).fleet .daemon event t)
    (selected : wakeDaemonTimed event) : wakeTailPulse faulty (.fleet event) := by
  cases edge
  case base => exact wakeTailDaemonBase (by assumption) (by assumption) selected
  case start =>
    cases ‹Fleet.Step _ _ _ _›
    expose_names
    have admitted := (‹_ ∧ (fleet (settledWakePoint merge faulty n)).hasAdmittedSlot _›).2
    have same := wakeTailSlotKey admitted
    subst_vars
    exact (unique (by cases faulty <;> exact ⟨3, ⟨debtKey, .architect, .running⟩, rfl, rfl, rfl, Or.inl rfl⟩)).elim
  case worker =>
    expose_names
    cases move
    cases ‹V7.Step _ _ _ _›
    exact (wakeTailWorkerAlreadyLaunched (merge := merge) (faulty := faulty) (n := n) (by assumption)
      (by assumption) (by assumption)).elim
  case send => exact (wakeTailNoPending (merge := merge) (faulty := faulty) (n := n) (by assumption)).elim
  case timeout => exact (wakeTailNoPending (merge := merge) (faulty := faulty) (n := n) (by assumption)).elim
  case retire => exact (wakeTailNoPending (merge := merge) (faulty := faulty) (n := n) (by assumption)).elim
  case finishRelease =>
    obtain ⟨_, found⟩ : ∃ actor, (settledWakePoint merge faulty n).fleet.releaseActor = some actor := ⟨_, by assumption⟩
    cases faulty <;> cases found
  all_goals cases selected

#print axioms wakeTailDaemonTimed

private theorem wakeTailTimedOffer {merge faulty n event t e}
    (move : RuleRunner.Step (rules faulty) (settledWakePoint merge faulty n) .daemon event t)
    (label : timedEvent event = some e) (chosen : wakeDaemonTimed e) : wakeTailPulse faulty event := by
  cases move <;> try dsimp [timedEvent, RuleRunner.Event.capturedFleet, NativeDuties.Event.timedEvent] at label <;>
    try contradiction
  case fleet =>
    cases label
    cases ‹Audit.MoveWith _ _ _ _ _› <;> first
      | exact wakeTailDaemonTimed (by assumption) chosen
      | (cases faulty <;> contradiction)
  case admission =>
    cases label
    cases ‹AdmissionControls.MoveWith _ _ _ _ _› <;> first
      | exact wakeTailDaemonTimed (by assumption) chosen | (cases faulty <;> contradiction)
  case parent =>
    cases label
    cases ‹ParentCapacityControls.MoveWith _ _ _ _ _› <;> first
      | exact wakeTailDaemonTimed (by assumption) chosen | (cases faulty <;> contradiction)
  case gap =>
    obtain ⟨_, tracked⟩ : ∃ cursor, (settledWakePoint merge faulty n).gap = some cursor := ⟨_, by assumption⟩
    cases faulty <;> cases tracked
  case dropChildFailureDuty => cases faulty <;> cases (‹RuleRunner.ChildFailureDrop _ _ _ _ _›).fault
  case gapDropChildFailureDuty =>
    obtain ⟨_, tracked⟩ : ∃ cursor, (settledWakePoint merge faulty n).gap = some cursor := ⟨_, by assumption⟩
    cases faulty <;> cases tracked
  case acceptReady => cases label; exact chosen.elim
  case recoverReady => cases label; exact chosen.elim
  case dutyInput =>
    cases ‹NativeDuties.Duty› <;> cases label
    exact chosen.elim
  case duties =>
    cases ‹NativeDuties.Event› <;> try dsimp [timedEvent, NativeDuties.Event.timedEvent] at label
    all_goals try (cases ‹NativeDuties.Duty› <;> dsimp [timedEvent, NativeDuties.Event.timedEvent] at label)
    all_goals cases label
    all_goals first | exact chosen.elim |
      exact False.elim (chosen.elim (fun h => h) (by rintro ⟨_, _, h⟩; cases h))

private theorem wakeTailNoRetirement {merge faulty n id attempt issue}
    (found : (world (settledWakePoint merge faulty n)).daemon.attempts id = some attempt)
    (row : (world (settledWakePoint merge faulty n)).dispatch.issues attempt.key.issue = some issue)
    (stale : attempt.key.epoch < issue.row.basis.epoch ∨
      (settledWakePoint merge faulty n).staleNativeIncumbent id attempt) : False := by
  have attemptShape := wakeTailOnlyAttempt (merge := merge) (faulty := faulty) (n := n) found
  rcases attemptShape with ⟨rfl, rfl⟩ | ⟨rfl, rfl⟩
  all_goals have issueShape : parent = issue := by cases faulty <;> exact Option.some.inj row
  all_goals subst issue
  all_goals rcases stale with older | native
  all_goals try exact Nat.lt_irrefl 0 older
  · obtain ⟨_, _, _, ticket, epoch, _, _, _, stamp, below⟩ := native
    have exactEpoch : epoch = 0 := by
      cases faulty <;> exact congrArg OpaqueModeDrain.Effect.epoch (Option.some.inj stamp).symm
    subst epoch
    cases faulty <;> exact Nat.lt_irrefl 0 below
  · exact (by cases native.2.1)

private theorem wakeTailDaemon {merge faulty n e t}
    (move : RuleRunner.Step (rules faulty) (settledWakePoint merge faulty n) .daemon e t)
    (selected : daemonSelected e) : wakeTailPulse faulty e := by
  rcases selected with ⟨event, label, handler⟩ | ⟨k, id, label⟩ | ⟨id, duty, label⟩ | localEvent
  · exact wakeTailTimedOffer move label (by cases event <;> first | exact handler | exact Or.inl handler | trivial)
  · exact wakeTailTimedOffer move label trivial
  · exact wakeTailTimedOffer move label (Or.inr ⟨id, duty, rfl⟩)
  cases e <;> try (change False at localEvent; contradiction)
  case gap event =>
    cases event <;> try (change False at localEvent; contradiction)
    all_goals cases move
    all_goals obtain ⟨_, tracked⟩ : ∃ cursor, (settledWakePoint merge faulty n).gap = some cursor := ⟨_, by assumption⟩
    all_goals cases faulty <;> cases tracked
  case request event =>
    cases event <;> try (change False at localEvent; contradiction)
    all_goals cases move
    all_goals obtain ⟨_, mounted⟩ : ∃ cursor, (settledWakePoint merge faulty n).request = some cursor := ⟨_, by assumption⟩
    all_goals cases faulty <;> cases mounted
  case queueExpired =>
    cases move
    exact (wakeTailNoPending (merge := merge) (faulty := faulty) (n := n) (by assumption)).elim
  case workerClock event =>
    cases event <;> try (change False at localEvent; contradiction)
    all_goals cases move
    all_goals cases ‹NativeWorker.Step _ _ _ _ _ _ _ _ _›
    all_goals obtain ⟨id, key, running⟩ : ∃ id key,
      (world (settledWakePoint merge faulty n)).daemon.attempts id = some ⟨key, .worker, .running⟩ :=
      ⟨_, _, by assumption⟩
    all_goals exact (secondWaitNoWorker merge faulty id key running).elim
  case replaceSilent =>
    cases move
    expose_names
    exact (settledWakeNoOpenDuty merge faulty n _ (.work _) ⟨_, duty, rfl, openDuty⟩).elim
  case drain event =>
    cases event <;> try (change False at localEvent; contradiction)
    cases move
    cases ‹NativeDrain.Step _ _ _ _ _ _›
    obtain ⟨_, old, target, phase⟩ := (‹NativeDrain.InDrain _ _ _›)
    obtain ⟨_, active⟩ := settledWakeLedgerActive merge faulty n _
    cases active.symm.trans phase
  case retireOlder =>
    cases move
    exact (wakeTailNoRetirement (by assumption) (by assumption) (by assumption)).elim
  case recoverReady =>
    cases move
    obtain ⟨id, frame, found⟩ : ∃ id frame, (settledWakePoint merge faulty n).native.savedReady id = some frame :=
      ⟨_, _, by assumption⟩
    cases faulty <;> cases found
  case retireReady =>
    cases move
    obtain ⟨id, frame, found⟩ : ∃ id frame, (settledWakePoint merge faulty n).native.savedReady id = some frame :=
      ⟨_, _, by assumption⟩
    cases faulty <;> cases found
  case applyCarriedWorkerNudge =>
    cases move
    obtain ⟨attempt, owed, stamp, enabled⟩ : ∃ attempt owed stamp,
      (settledWakePoint merge faulty n).carriedWorkerNudgeEnabled attempt owed stamp := ⟨_, _, _, by assumption⟩
    obtain ⟨_, tracked, _⟩ := enabled
    cases faulty <;> cases tracked

#print axioms wakeTailDaemon

private theorem wakeTailNoIdle (merge : OpaqueMerge.State) (faulty : Bool) (n : Nat) (key : EscalationKey) :
    ¬ NativeChoice.idleScope (settledWakePoint merge faulty n).fleet key := by
  intro idle
  cases faulty
  · have same := wakeTailSlotKey (merge := merge) (faulty := false) (n := n) idle.2.1
    subst key
    exact idle.2.2.1 7 secondAsk rfl rfl rfl
  · exact wakeIdleBlocked merge (n - 1) key idle

private theorem wakeTailGrantAnswered {merge faulty n id res}
    (found : (fleet (settledWakePoint merge faulty n)).grants id = some res) :
    (fleet (settledWakePoint merge faulty n)).grantReplies id ≠ none := by
  by_cases same : id = 3
  · subst id; cases faulty <;> intro missing <;> cases missing
  · cases faulty <;> change put (fun _ => (none : Option Admission.Reservation)) 3
      (some ⟨3, debtKey, ⟨1, 0⟩, .needsGrant⟩) id = some res at found
    all_goals simp [put, same] at found

private theorem wakeTailWorkAnswered {merge faulty n id request}
    (found : (fleet (settledWakePoint merge faulty n)).workRequests id = some request) :
    (fleet (settledWakePoint merge faulty n)).workReplies id ≠ none := by
  by_cases same : id = 5
  · subst id; cases faulty <;> intro missing <;> cases missing
  · cases faulty <;> change put (fun _ => (none : Option DispatchDuty)) 5 (some entry) id = some request at found
    all_goals simp [put, same] at found

private def wakeDispatchTimed : TimedFleet.Event → Prop
  | .base action => DispatchHandler (.base action) ∨ ∃ id, action = .engine (.engine (.commitAsk id))
  | event => DispatchHandler event

private theorem wakeTailDispatchBase {merge faulty n action next}
    (step : Fleet.Step (fleet (settledWakePoint merge faulty n)) .dispatch action next)
    (selected : wakeDispatchTimed (.base action)) : False := by
  rcases selected with handler | ⟨id, rfl⟩
  · cases action <;> try cases handler
    case admission event =>
      cases event <;> try cases handler
      cases step
      cases ‹Admission.Step _ _ _ _›
      exact wakeTailGrantAnswered (merge := merge) (faulty := faulty) (n := n) (by assumption) (by assumption)
    case work event =>
      cases event <;> try cases handler
      cases step
      cases ‹WorkStep _ _ _ _› <;> exact wakeTailWorkAnswered (merge := merge) (faulty := faulty) (n := n)
        (by assumption) (by assumption)
    case terminal event =>
      cases event <;> try cases handler
      cases step
      cases ‹TerminalStep _ _ _ _› <;> expose_names <;> cases faulty <;> cases sent
    case engine event =>
      cases event <;> try cases handler
      all_goals cases step
      all_goals cases ‹V7.Step _ _ _ _›
      all_goals expose_names
      all_goals first
        | (cases faulty <;> cases sent)
        | (cases faulty <;> cases refused)
        | (cases faulty <;> cases decided)
        | (obtain ⟨key, present⟩ : ∃ key, ((fleet (settledWakePoint merge faulty n)).engine.owed key).isSome = true :=
             ⟨_, by assumption⟩
           cases faulty <;> cases present)
  · cases step
    cases ‹V7.Step _ _ _ _›
    cases ‹Move _ _ _ _›
    expose_names
    by_cases firstAsk : id = 2
    · subst id; cases faulty <;> cases fresh
    by_cases nextAsk : id = 7
    · subst id; cases faulty <;> cases fresh
    cases faulty <;> change put (put (fun _ => (none : Option PersonAsk)) 2 (some _))
      7 (some secondAsk) id = some ask at authored
    all_goals simp [put, firstAsk, nextAsk] at authored

private theorem wakeTailDispatchTimed {merge faulty n e t}
    (edge : TimedFleet.Step (settledWakePoint merge faulty n).fleet .dispatch e t)
    (selected : wakeDispatchTimed e) : False := by
  cases edge
  exact wakeTailDispatchBase (by assumption) selected


private theorem wakeTailDispatchTimedOffer {merge faulty n e t event}
    (edge : RuleRunner.Step (rules faulty) (settledWakePoint merge faulty n) .dispatch e t)
    (label : timedEvent e = some event) (selected : wakeDispatchTimed event) : False := by
  cases edge <;> try dsimp [timedEvent, RuleRunner.Event.capturedFleet, NativeDuties.Event.timedEvent] at label <;>
    try contradiction
  case fleet =>
    cases label
    cases ‹Audit.MoveWith _ _ _ _ _› <;> first
      | exact wakeTailDispatchTimed (by assumption) selected
      | (cases faulty <;> contradiction)
  case admission =>
    cases label
    cases ‹AdmissionControls.MoveWith _ _ _ _ _› <;> first
      | exact wakeTailDispatchTimed (by assumption) selected
      | (cases ‹AdmissionControls.DispatchObservation _ _ _› <;> exact selected.elim (fun h => h)
          (by rintro ⟨_, h⟩; cases h))
      | (cases faulty <;> contradiction)
  case parent =>
    cases label
    cases ‹ParentCapacityControls.MoveWith _ _ _ _ _› <;> first
      | exact wakeTailDispatchTimed (by assumption) selected
      | (cases ‹AdmissionControls.DispatchObservation _ _ _› <;> exact selected.elim (fun h => h)
          (by rintro ⟨_, h⟩; cases h))
      | (cases faulty <;> contradiction)
  case gap =>
    obtain ⟨_, tracked⟩ : ∃ cursor, (settledWakePoint merge faulty n).gap = some cursor := ⟨_, by assumption⟩
    cases faulty <;> cases tracked
  case eligibility =>
    cases label
    exact selected.elim (fun h => h) (by rintro ⟨_, h⟩; cases h)
  case duties =>
    cases ‹NativeDuties.Event› <;> try dsimp [timedEvent, NativeDuties.Event.timedEvent] at label
    all_goals try (cases ‹NativeDuties.Duty› <;> dsimp [timedEvent, NativeDuties.Event.timedEvent] at label)
    all_goals cases label
    all_goals first | exact selected | exact selected.elim (fun h => h) (by rintro ⟨_, h⟩; cases h)

#print axioms wakeTailDispatchTimedOffer

private theorem settledWakeLedgerRunning (merge : OpaqueMerge.State) (faulty : Bool) (n i : Nat) :
    let s := settledWakePoint merge faulty n
    (s.native.drain.ledger s.fleet i).process = .running := by
  let s := settledWakePoint merge faulty n
  change (s.native.drain.ledger s.fleet i).process = .running
  have noControl : s.native.drain.control i = none := by cases faulty <;> rfl
  unfold NativeDrain.State.ledger
  rw [noControl]
  cases (NativeDrain.world s.fleet).dispatch.issues i <;> rfl

private theorem wakeTailDispatch {merge faulty n e t}
    (edge : RuleRunner.Step (rules faulty) (settledWakePoint merge faulty n) .dispatch e t)
    (selected : dispatchSelected e) : False := by
  rcases selected with ⟨event, label, handler⟩ | ⟨id, label⟩ | localEvent
  · exact wakeTailDispatchTimedOffer edge label (by cases event <;> first | exact handler | exact Or.inl handler)
  · exact wakeTailDispatchTimedOffer edge label (Or.inr ⟨id, rfl⟩)
  cases e <;> try (change False at localEvent; contradiction)
  case request event =>
    cases event <;> try (change False at localEvent; contradiction)
    cases edge
    obtain ⟨_, mounted⟩ : ∃ cursor, (settledWakePoint merge faulty n).request = some cursor := ⟨_, by assumption⟩
    cases faulty <;> cases mounted
  case duties event =>
    cases event <;> try (change False at localEvent; contradiction)
    case session =>
      cases edge
      cases ‹NativeDuties.Step _ _ _ _ _ _ _ _›
      obtain ⟨attempt, failure, found⟩ : ∃ attempt failure,
        (settledWakePoint merge faulty n).native.duties.failures attempt = some failure := ⟨_, _, by assumption⟩
      cases faulty <;> cases found
    case finalized =>
      cases edge
      · cases ‹NativeDuties.Step _ _ _ _ _ _ _ _›
        cases ‹NativeFinalization.Step _ _ _ _ _ _›
        obtain ⟨_, found⟩ : ∃ outcome, (settledWakePoint merge faulty n).native.finalization.outcomes _ = some outcome :=
          ⟨_, by assumption⟩
        cases faulty <;> cases found
      · expose_names
        cases faulty <;> simp [rules, dropsWakeRules, RuleRunner.Rules.creditsWrongDelivery] at fault
      · cases faulty <;> contradiction
  case finalization event =>
    cases event <;> try (change False at localEvent; contradiction)
    cases edge
    cases ‹NativeFinalization.StepWith _ _ _ _ _ _ _›
    obtain ⟨_, found⟩ : ∃ outcome, (settledWakePoint merge faulty n).native.finalization.recorded _ = some outcome :=
      ⟨_, by assumption⟩
    cases faulty <;> cases found
  case workerDueSource event =>
    cases event <;> try (change False at localEvent; contradiction)
    cases edge
    cases ‹WorkerDueSource.Step _ _ _ _ _ _ _›
    obtain ⟨attempt, since, due, found⟩ : ∃ attempt since due,
      (settledWakePoint merge faulty n).native.workers.due (attempt, since) = some due := ⟨_, _, _, by assumption⟩
    cases faulty <;> cases found
  case openChoice => cases edge; exact wakeTailNoIdle merge faulty n _ (by assumption)
  case drain event =>
    cases event <;> try (change False at localEvent; contradiction)
    all_goals cases edge
    all_goals cases ‹NativeDrain.Step _ _ _ _ _ _›
    all_goals expose_names
    case boot =>
      have impossible := (settledWakeLedgerRunning merge faulty n _).symm.trans down
      cases impossible
    case finishSwitch =>
      obtain ⟨_, active⟩ := settledWakeLedgerActive merge faulty n _
      cases active.symm.trans draining
    case abortSwitch =>
      obtain ⟨_, active⟩ := settledWakeLedgerActive merge faulty n _
      cases active.symm.trans draining
    all_goals first
      | (obtain ⟨_, old, target, phase⟩ := (‹NativeDrain.InDrain _ _ _›)
         obtain ⟨_, active⟩ := settledWakeLedgerActive merge faulty n _
         cases active.symm.trans phase)
      | (obtain ⟨_, active⟩ := settledWakeLedgerActive merge faulty n _
         cases active.symm.trans (by assumption))

private theorem wakeTailQuiet (merge : OpaqueMerge.State) (faulty : Bool) (n : Nat) :
    QuietAtExcept (rules faulty) (settledWakePoint merge faulty n) wakeReceivedMail (wakeTailPulse faulty) where
  daemon _ _ edge selected := wakeTailDaemon edge selected
  dispatch _ _ edge selected := (wakeTailDispatch edge selected).elim
  transport _ _ _ edge := settledWakeSenderQuiet merge faulty n edge
  duty d attempt _ _ _ := settledWakeDutyQuiet merge faulty n d attempt
  scopedOffers e _ _ := settledWakeScopedQuiet merge faulty n e

private theorem answeredTailTemporal (merge : OpaqueMerge.State) : Temporal (answeredWaitTail merge) := by
  apply temporalFromPulseTail (finish := 0) (pulse := wakeTailPulse false)
  · intro n _
    exact wakeTailQuiet merge false n
  · intro e selected; cases selected.1
  · intro n deadline; exact ⟨deadline + n, by omega, by change deadline ≤ deadline + n; omega⟩
  · intro n episode active; cases active
  · rfl

private theorem retainedTailTemporal (merge : OpaqueMerge.State) : Temporal (retainedWaitTail merge) := by
  apply temporalFromPulseTail (finish := 0) (pulse := wakeTailPulse true)
  · intro n _
    exact wakeTailQuiet merge true (1 + n / 2)
  · intro e selected
    rw [selected.2]
    exact pulseTailScheduled (secondWaitCut merge true) wakeReceivedMail 1 wakePulse
      (fun n => CloseMail.normalLocalStep (retainedAnswerWakeStutters merge n) trivial)
      (fun n => CloseMail.normalLocalStep (settledClockStep (rules := dropsWakeRules)
        (secondWaitCut merge true) (1 + n) rfl rfl rfl rfl (secondWaitNoWorker merge true)) trivial)
  · intro n deadline
    refine ⟨2 * (deadline + n), by omega, ?_⟩
    change deadline ≤ 1 + 2 * (deadline + n) / 2
    omega
  · intro n episode active; cases active
  · rfl

private theorem wakeMatchedNoRelease (merge : OpaqueMerge.State) (faulty : Bool) :
    (wakeMatchedPrefix merge faulty).ReleaseCarry := by
  intro n before episode active _
  rcases n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _
    | _ | _ | _ | _ | _ | _ | _ | later <;> first | omega | (cases faulty <;> cases active)

theorem wakePairTemporal (merge : OpaqueMerge.State) :
    Temporal (wakeOriginalRun merge) ∧ Temporal (wakeMutantRun merge) :=
  ⟨(wakeMatchedPrefix merge false).temporalJoin (answeredWaitTail merge) rfl
      (wakeMatchedPrefixEnds merge false).1.symm (wakeMatchedPrefixEnds merge false).2.symm
      (wakeMatchedNoRelease merge false) (answeredTailTemporal merge),
    (wakeMatchedPrefix merge true).temporalJoin (retainedWaitTail merge) rfl
      (wakeMatchedPrefixEnds merge true).1.symm (wakeMatchedPrefixEnds merge true).2.symm
      (wakeMatchedNoRelease merge true) (retainedTailTemporal merge)⟩

#print axioms wakePairTemporal

end Engine.V7.Proofs.R12b.EarlyAnswerTrace

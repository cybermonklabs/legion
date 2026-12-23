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

end Engine.V7.Proofs.R12b.EarlyAnswerTrace

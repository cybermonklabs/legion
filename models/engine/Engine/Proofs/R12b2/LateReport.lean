import Engine.Proofs.R12b2.WorkerLaunch

namespace Engine.V7.Proofs.R12b2.LateReport

open Engine.V6 Contracts TimedFleet Contracts.FairContinuation
open WorkCommit (workKey workRequest)
open Contracts.Proofs.R12b2 (appendNative)

private def key : EscalationKey := ⟨0, 0⟩
private def row : Issue := { row := ⟨.in_progress, true, ⟨2, 0⟩⟩ }
private def worker : Attempt := ⟨key, .worker, .running⟩
private def report : AuthoredReport := ⟨key, 7, 10, .workReady, 0, workKey, 5⟩
private def obligation : OwedRecord := ⟨key, 0, 1⟩
private def stamp : OpaqueModeDrain.Effect := ⟨5, .reportAcceptance, .a2, 0⟩
private def delivery : DispatchDuty := .deliver 5
private def authorLabel : TimedFleet.Event := .base (.engine (.engine (.reportAuthored 5)))
private def enqueueLabel : TimedFleet.Event := .base (.work (.enqueue 12 delivery))
private def endLabel : TimedFleet.Event := .base (.engine (.engine (.attemptEnded 7)))
private def answerLabel : TimedFleet.Event := .base (.work (.answer 12))
private def mutant : Rules := { fleet := .acceptsUnapprovedLateReport }

private def withWorld (s : TimedFleet.State) (w : World) : TimedFleet.State :=
  { s with fleet := { s.fleet with engine := { s.fleet.engine with world := w } } }

private def capture (s : RuleRunner.State) (event : TimedFleet.Event) (f : TimedFleet.State) : RuleRunner.State :=
  { s with fleet := f, native := s.native.captureFleet s.fleet event f }

private def authored (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := WorkerLaunch.runningState merge
  let w := world s
  capture s authorLabel (withWorld s.fleet { w with agents := {
    w.agents with reports := put w.agents.reports 5 (some report) } })

private def enqueued (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := authored merge
  capture s enqueueLabel { s.fleet with fleet := { s.fleet.fleet with
    workRequests := put s.fleet.fleet.workRequests 12 (some delivery) } }

private def ended (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := enqueued merge
  capture s endLabel (NativeTiming.mapDaemon s.fleet fun d => {
    d with attempts := put d.attempts 7 (some { worker with phase := .ended }) })

private def committed (s : TimedFleet.State) : TimedFleet.State :=
  let w := NativeDrain.world s
  let changed := withWorld s { w with dispatch := { w.dispatch with
    recordedReports := put w.dispatch.recordedReports 5 (some report)
    obligations := put w.dispatch.obligations 10 (some obligation) } }
  { changed with fleet := { changed.fleet with workReplies := put changed.fleet.workReplies 12 (some .committed) } }

private def denied (s : TimedFleet.State) : TimedFleet.State :=
  { s with fleet := { s.fleet with workReplies := put s.fleet.workReplies 12 (some .preconditionFailed) } }

private theorem authorStep (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (WorkerLaunch.runningState merge) .agent (.fleet authorLabel) (authored merge) := by
  let s := WorkerLaunch.runningState merge
  let t := (authored merge).fleet
  have actual : TimedFleet.Step s.fleet .agent authorLabel t :=
    .base s.fleet .agent (.engine (.engine (.reportAuthored 5))) _
      (.engine s.fleet.fleet .agent (.engine (.reportAuthored 5)) _ (.engine _ _ _ _
        (.authorReport _ 5 report ⟨worker, rfl, rfl, rfl⟩ row rfl rfl rfl rfl rfl) rfl) trivial trivial) trivial trivial
  have drain : Original.permitsDrainFleet s authorLabel t := by
    refine ⟨fun _ x h => ⟨x, h, rfl, rfl⟩, ?_, ?_⟩
    · rintro i ⟨kind, id⟩ effect written
      cases kind <;> try cases written
      change (if decide (5 = id ∧ (world s).agents.reports id = none) &&
        ((NativeDrain.world t).agents.reports id).any (fun r => decide (r.key.issue = i)) then _ else none) =
          some effect at written
      by_cases atId : id = 5
      · subst id
        by_cases atIssue : i = 0
        · subst i
          have same : stamp = effect := Option.some.inj written
          subst effect
          exact ⟨rfl, rfl, row, rfl, (by decide : OpaqueModeDrain.Process.running ≠ .crashed), rfl, rfl, rfl, rfl⟩
        · change (if decide ((0 : IssueId) = i) then _ else none) = some effect at written
          simp [Ne.symm atIssue] at written
      · simp [Ne.symm atId] at written
    · rintro _ ⟨kind, _⟩ no; cases kind <;> cases no
  exact .fleet _ (.native actual) (by intro i h; cases h) rfl trivial (Or.inl rfl) ⟨trivial, trivial⟩ drain

private theorem enqueueStep (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (authored merge) .daemon (.fleet enqueueLabel) (enqueued merge) := by
  let s := authored merge
  let t := (enqueued merge).fleet
  have ready : delivery.effect.ready (world s) :=
    ⟨report, row, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, Or.inl rfl⟩
  have actual : TimedFleet.Step s.fleet .daemon enqueueLabel t :=
    .base s.fleet .daemon (.work (.enqueue 12 delivery)) _
      (.work s.fleet.fleet .daemon (.enqueue 12 delivery) _ (.enqueue _ 12 delivery ready rfl) trivial) trivial trivial
  have drain : Original.permitsDrainFleet s enqueueLabel t := by
    refine ⟨fun _ x h => ⟨x, h, rfl, rfl⟩, ?_, ?_⟩
    · rintro _ ⟨kind, _⟩ _ no; cases kind <;> cases no
    · rintro _ ⟨kind, _⟩ no; cases kind <;> cases no
  exact .fleet _ (.native actual) (by intro i h; cases h) rfl trivial (Or.inl rfl) ⟨trivial, trivial⟩ drain

private theorem endStep (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (enqueued merge) .daemon (.fleet endLabel) (ended merge) := by
  let s := enqueued merge
  let t := (ended merge).fleet
  have actual : TimedFleet.Step s.fleet .daemon endLabel t :=
    .base s.fleet .daemon (.engine (.engine (.attemptEnded 7))) _
      (.engine s.fleet.fleet .daemon (.engine (.attemptEnded 7)) _ (.engine _ _ _ _
        (.endAttempt _ 7 worker rfl (by decide)) rfl) trivial trivial) trivial ⟨worker, rfl, rfl⟩
  have drain : Original.permitsDrainFleet s endLabel t := by
    refine ⟨fun _ x h => ⟨x, h, rfl, rfl⟩, ?_, ?_⟩
    · rintro _ ⟨kind, _⟩ _ no; cases kind <;> cases no
    · rintro _ ⟨kind, _⟩ no; cases kind <;> cases no
  exact .fleet _ (.native actual) (by intro i h; cases h) rfl trivial (Or.inl rfl) ⟨trivial, trivial⟩ drain

private theorem originalRefuses (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (ended merge) .dispatch (.fleet answerLabel)
      (capture (ended merge) answerLabel (denied (ended merge).fleet)) := by
  let s := ended merge
  let t := denied s.fleet
  have invalid : ¬ delivery.effect.ready (world s) := by
    rintro ⟨r, x, authored, _, _, _, _, allowed⟩
    have same : report = r := Option.some.inj authored
    subst r
    rcases allowed.2.2.2.2 with live | approved
    · cases live
    · cases approved
  have incomplete : ¬ delivery.effect.completed (world s) := by
    rintro ⟨r, owed, found, _⟩; cases found
  have actual : TimedFleet.Step s.fleet .dispatch answerLabel t :=
    .base s.fleet .dispatch (.work (.answer 12)) _
      (.work s.fleet.fleet .dispatch (.answer 12) _ (.refuse _ 12 delivery rfl rfl invalid incomplete) trivial) trivial trivial
  have drain : Original.permitsDrainFleet s answerLabel t := by
    refine ⟨fun _ x h => ⟨x, h, rfl, rfl⟩, ?_, ?_⟩
    · rintro _ ⟨kind, _⟩ _ no; cases kind <;> cases no
    · rintro i ⟨kind, id⟩ no
      cases kind <;> try cases no
      case reportAcceptance =>
        have empty : (NativeDrain.world t).dispatch.recordedReports id = none := rfl
        simp [NativeDrain.captureCommit, answerLabel, empty] at no
  exact .fleet _ (.native actual) (by intro i h; cases h) rfl trivial (Or.inl rfl) ⟨trivial, trivial⟩ drain

private theorem lateAccepted (merge : OpaqueMerge.State) :
    RuleRunner.Step mutant (ended merge) .dispatch (.fleet answerLabel)
      (capture (ended merge) answerLabel (committed (ended merge).fleet)) := by
  let s := ended merge
  let t := committed s.fleet
  let approved := Audit.withLateApproval s.fleet (put (world s).dispatch.acceptedLate 5 (some report))
  have accepted : Move (NativeDrain.world approved) .dispatch (.reportRecorded 5)
      (NativeDrain.world (committed approved)) :=
    .recordReport _ 5 0 1 report row rfl rfl rfl rfl rfl ⟨rfl, rfl, rfl, rfl, Or.inr rfl⟩
  have actual : TimedFleet.Step approved .dispatch answerLabel (committed approved) :=
    .base approved .dispatch (.work (.answer 12)) _
      (.work approved.fleet .dispatch (.answer 12) _ (.execute _ 12 delivery _ rfl rfl accepted) trivial) trivial trivial
  have planted : Audit.MoveWith mutant.fleet s.fleet .dispatch answerLabel t :=
    .acceptsUnapprovedLateReport _ _ 12 5 report rfl rfl rfl rfl actual
  have drain : mutant.permitsDrainFleet s answerLabel t := by
    refine ⟨fun _ x h => ⟨x, h, rfl, rfl⟩, ?_, ?_⟩
    · rintro _ ⟨kind, _⟩ _ no; cases kind <;> cases no
    · rintro i ⟨kind, id⟩ consumed
      cases kind <;> try cases consumed
      have atId : id = 5 := by
        by_cases same : id = 5
        · exact same
        · have empty : (NativeDrain.world t).dispatch.recordedReports id = none := by
            change put (fun _ => none) 5 (some report) id = none
            simp [put, same]
          simp [NativeDrain.captureCommit, answerLabel, empty] at consumed
      subst id
      have atIssue : i = 0 := by
        change decide ((0 : IssueId) = i) = true at consumed
        simpa [eq_comm] using consumed
      subst i
      refine ⟨?_, fun _ => rfl⟩
      intro effect found
      have same : stamp = effect := Option.some.inj found
      subst effect
      exact ⟨row, rfl, Or.inl ⟨(by decide : OpaqueModeDrain.Process.running ≠ .crashed), rfl, rfl, rfl, rfl⟩,
        rfl, rfl, trivial⟩
  exact .fleet _ planted (by intro i h; cases h) rfl trivial (Or.inl rfl) ⟨trivial, trivial⟩ drain

/-- The report is authored by a real configured worker; its request is
pending before the worker ends. The selected fault, not a later approval,
records the ended worker's unchanged report. -/
theorem bootedLateReportFork (merge : OpaqueMerge.State) :
    ∃ before good bad : RuleRunner.State,
      RuleRunner.Path Original (RuleRunner.grantLaunchState merge 0) before ∧
      (world before).agents.reports 5 = some report ∧ (world before).dispatch.recordedReports 5 = none ∧
      (world before).daemon.attempts 7 = some ⟨key, .worker, .ended⟩ ∧
      (world before).dispatch.acceptedLate 5 = none ∧
      RuleRunner.Step Original before .dispatch (.fleet answerLabel) good ∧
      RuleRunner.Step mutant before .dispatch (.fleet answerLabel) bad ∧
      (world good).dispatch.recordedReports 5 = none ∧
      (world bad).dispatch.recordedReports 5 = some report ∧ (world bad).dispatch.acceptedLate 5 = none := by
  obtain ⟨fromBoot, _, _, _, _⟩ := WorkerLaunch.runningWorkerFromBoot merge
  exact ⟨ended merge, _, _, .next (.next (.next fromBoot (authorStep merge)) (enqueueStep merge)) (endStep merge),
    rfl, rfl, rfl, rfl, originalRefuses merge, lateAccepted merge, rfl, rfl, rfl⟩

#print axioms bootedLateReportFork

private def reportEndedPrefix (merge : OpaqueMerge.State) : Prefix Original 19 :=
  let authoredCut := appendNative (WorkerLaunch.runningPrefix merge) .agent (.fleet authorLabel)
    (authored merge) (authorStep merge) (Or.inr (Or.inl trivial))
  let queuedCut := appendNative authoredCut .daemon (.fleet enqueueLabel)
    (enqueued merge) (enqueueStep merge) (Or.inr (Or.inl trivial))
  let endedCut := appendNative queuedCut .daemon (.fleet endLabel)
    (ended merge) (endStep merge) (Or.inr (Or.inl trivial))
  endedCut

def reportRefusalPrefix (merge : OpaqueMerge.State) : Prefix Original 20 :=
  let endedCut := reportEndedPrefix merge
  appendNative endedCut .dispatch (.fleet answerLabel) (capture (ended merge) answerLabel (denied (ended merge).fleet))
    (originalRefuses merge) (Or.inr (Or.inl trivial))

#print axioms reportRefusalPrefix

def reportAcceptedPrefix (merge : OpaqueMerge.State) : Prefix mutant 20 :=
  let same := replaySharedWorkPrefix .late (reportEndedPrefix merge)
    (by
      intro n early
      rcases n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | n <;>
        first | rfl | omega)
    (by
      intro n early
      rcases n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | n <;>
        first | exact .fleet _ | exact .eligibility _ | exact .ingress _ | exact .ready _ | exact .choice _ _ | omega)
  appendNative same .dispatch (.fleet answerLabel) (capture (ended merge) answerLabel (committed (ended merge).fleet))
    (lateAccepted merge) (Or.inr (Or.inl trivial))

#print axioms reportAcceptedPrefix

private def reportEnd (fault : Bool) (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := ended merge
  capture s answerLabel (if fault then committed s.fleet else denied s.fleet)

private theorem reportStopReady (fault : Bool) (merge : OpaqueMerge.State) :
    WorkStop.CanSubmit (reportEnd fault merge) := by
  cases fault <;> exact ⟨rfl, rfl, rfl, rfl, rfl, rfl, rfl, ⟨(by intro h; cases h), rfl, rfl, rfl, rfl⟩⟩

private theorem reportAnswerReady (fault : Bool) (merge : OpaqueMerge.State) :
    WorkStop.CanAnswer (WorkStop.submitted (reportEnd fault merge)) := by
  have onlyRoot : ∀ i, i ≠ 0 → (world (WorkStop.submitted (reportEnd fault merge))).dispatch.issues i = none := by
    intro i other
    cases fault <;>
      change put (put (fun _ => none) 0 (some ({ row := ⟨.todo, true, ⟨1, 0⟩⟩ } : Issue))) 0 (some row) i = none <;>
      simp [put, other]
  cases fault <;> exact ⟨rfl, rfl, rfl, rfl, rfl, onlyRoot, rfl, rfl, rfl, rfl, rfl,
    ⟨(by intro h; cases h), rfl, rfl, rfl, rfl⟩⟩

noncomputable def reportOriginalRetiredPrefix (merge : OpaqueMerge.State) : Prefix Original 24 :=
  WorkStop.appendStop .original (reportRefusalPrefix merge)
    (reportStopReady false merge) (reportAnswerReady false merge)

noncomputable def reportMutantRetiredPrefix (merge : OpaqueMerge.State) : Prefix mutant 24 :=
  WorkStop.appendStop .acceptsUnapprovedLateReport (reportAcceptedPrefix merge)
    (reportStopReady true merge) (reportAnswerReady true merge)

#print axioms reportOriginalRetiredPrefix
#print axioms reportMutantRetiredPrefix

noncomputable def reportOriginalSettledPrefix (merge : OpaqueMerge.State) : Prefix Original 31 :=
  WorkStop.appendExit .original (reportOriginalRetiredPrefix merge)
    ⟨rfl, rfl, rfl, rfl, List.mem_cons_self .., rfl⟩
    ⟨(by intro h; cases h), rfl, (by intro h; cases h), rfl⟩ rfl

noncomputable def reportMutantSettledPrefix (merge : OpaqueMerge.State) : Prefix mutant 31 :=
  WorkStop.appendExit .acceptsUnapprovedLateReport (reportMutantRetiredPrefix merge)
    ⟨rfl, rfl, rfl, rfl, List.mem_cons_self .., rfl⟩
    ⟨(by intro h; cases h), rfl, (by intro h; cases h), rfl⟩ rfl

#print axioms reportOriginalSettledPrefix
#print axioms reportMutantSettledPrefix

end Engine.V7.Proofs.R12b2.LateReport

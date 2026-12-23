import Engine.Proofs.R12b2.RetainedHistory

namespace Engine.V7.Proofs.R12b2.WorkerDeadlineEarlyEnd

open Engine.V6 Contracts TimedFleet FairContinuation RetainedHistory
open Contracts.Proofs.R12b2

private def key : EscalationKey := ⟨0, 0⟩
private def row : Issue := { row := ⟨.in_progress, true, ⟨2, 0⟩⟩ }
private def ask : PersonAsk := ⟨key, 4, .workDecision 9⟩
private def stamp : OpaqueModeDrain.Effect := ⟨30, .personAsk, .a2, 0⟩
private def author : TimedFleet.Event := .base (.engine (.engine (.authorAsk 30 3)))
private def commit : TimedFleet.Event := .base (.engine (.engine (.commitAsk 30)))
private def declare : TimedFleet.Event := .base (.engine (.engine (.declarePersonWait 0 30 3)))
private def accept : TimedFleet.Event := .base (.engine (.engine (.acceptPersonWait 0)))
private def naturalEnd : TimedFleet.Event := .base (.engine (.engine (.attemptEnded 7)))

private def capture (s : RuleRunner.State) (e : TimedFleet.Event) (f : TimedFleet.State) : RuleRunner.State :=
  { s with fleet := f, native := s.native.captureFleet s.fleet e f }

private def withWorld (s : RuleRunner.State) (w : World) : TimedFleet.State :=
  { s.fleet with fleet := { s.fleet.fleet with engine := { s.fleet.fleet.engine with world := w } } }

private def meter (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := (configuredWorkerPrefix merge).state 16
  capture s .tick { s.fleet with now := s.fleet.now + 1 }

private theorem meterStep (merge : OpaqueMerge.State) :
    RuleRunner.Step Original ((configuredWorkerPrefix merge).state 16) .daemon (.fleet .tick) (meter merge) := by
  let s := (configuredWorkerPrefix merge).state 16
  let t := (meter merge).fleet
  have drain : Original.permitsDrainFleet s .tick t := by
    refine ⟨fun _ x h => ⟨x, h, rfl, rfl⟩, ?_, ?_⟩
    · rintro _ ⟨kind, _⟩ _ h; cases kind <;> cases h
    · rintro _ ⟨kind, _⟩ h; cases kind <;> cases h
  exact .fleet s (.native (.tick _)) (by intro _ h; cases h) rfl trivial (Or.inl rfl) ⟨trivial, trivial⟩ drain

private def workerEnds (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := meter merge
  capture s naturalEnd (NativeWorker.endAttempt s.fleet 7 key)

private theorem ends (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (meter merge) .daemon (.fleet naturalEnd) (workerEnds merge) := by
  let s := meter merge
  let t := (workerEnds merge).fleet
  have actual : TimedFleet.Step s.fleet .daemon naturalEnd t :=
    .base _ _ _ _ (.engine _ _ _ _ (.engine _ _ _ _
      (.endAttempt _ 7 ⟨key, .worker, .running⟩ rfl (by decide)) rfl) trivial trivial) trivial
      ⟨⟨key, .worker, .running⟩, rfl, rfl⟩
  have drain : Original.permitsDrainFleet s naturalEnd t := by
    refine ⟨fun _ x h => ⟨x, h, rfl, rfl⟩, ?_, ?_⟩
    · rintro _ ⟨kind, _⟩ _ h; cases kind <;> cases h
    · rintro _ ⟨kind, _⟩ h; cases kind <;> cases h
  exact .fleet s (.native actual) (by intro _ h; cases h) rfl trivial (Or.inl rfl) ⟨trivial, trivial⟩ drain

private def authorCut (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := workerEnds merge
  let w := world s
  capture s author (withWorld s { w with agents := { w.agents with
    personAskIntents := put w.agents.personAskIntents 30 (some ask) } })

private theorem authors (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (workerEnds merge) .agent (.fleet author) (authorCut merge) := by
  let s := workerEnds merge
  let t := (authorCut merge).fleet
  have actual : TimedFleet.Step s.fleet .agent author t :=
    .base _ _ _ _ (.engine _ _ _ _ (.engine _ _ _ _
      (.authorAsk _ 30 0 3 ask row rfl rfl rfl rfl ⟨rfl, rfl⟩ (by decide)) rfl) trivial trivial) trivial trivial
  have drain : Original.permitsDrainFleet s author t := by
    refine ⟨fun _ x h => ⟨x, h, rfl, rfl⟩, ?_, ?_⟩
    · rintro i ⟨kind, id⟩ effect written
      cases kind <;> try cases written
      by_cases atId : id = 30
      · subst id
        by_cases root : i = 0
        · subst i
          have same : stamp = effect := Option.some.inj written
          subst effect
          exact ⟨rfl, rfl, row, rfl, (by decide : OpaqueModeDrain.Process.running ≠ .crashed), rfl, rfl, rfl, rfl⟩
        · simp [NativeDrain.captureQueue, ask, key, Ne.symm root] at written
      · simp [NativeDrain.captureQueue, Ne.symm atId] at written
    · rintro _ ⟨kind, _⟩ written; cases kind <;> cases written
  exact .fleet s (.native actual) (by intro _ h; cases h) rfl trivial (Or.inl rfl)
    ⟨trivial, ⟨ask, rfl, ⟨row, rfl, rfl, Or.inl rfl⟩, ⟨_, List.mem_cons_self .., rfl, Or.inr ⟨_, rfl⟩⟩,
      ⟨rfl, rfl⟩, Or.inl ⟨⟨_, rfl, rfl, rfl, rfl, rfl⟩, rfl⟩⟩⟩ drain

private def commitCut (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := authorCut merge
  let w := world s
  capture s commit (withWorld s { w with dispatch := { w.dispatch with
    personAsks := put w.dispatch.personAsks 30 (some ask) } })

private theorem commits (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (authorCut merge) .dispatch (.fleet commit) (commitCut merge) := by
  let s := authorCut merge
  let t := (commitCut merge).fleet
  have actual : TimedFleet.Step s.fleet .dispatch commit t :=
    .base _ _ _ _ (.engine _ _ _ _ (.engine _ _ _ _
      (.commitAsk _ 30 ask row rfl rfl rfl rfl) rfl) trivial trivial) trivial trivial
  have drain : Original.permitsDrainFleet s commit t := by
    refine ⟨fun _ x h => ⟨x, h, rfl, rfl⟩, ?_, ?_⟩
    · rintro _ ⟨kind, _⟩ _ written; cases kind <;> cases written
    · rintro i ⟨kind, id⟩ written
      cases kind <;> try cases written
      have same : id = 30 := by
        by_cases atId : id = 30
        · exact atId
        · simp [NativeDrain.captureCommit, Ne.symm atId] at written
      subst id
      have root : i = 0 := by
        change decide ((0 : IssueId) = i ∧ True) = true at written
        simpa [eq_comm] using written
      subst i
      refine ⟨?_, fun _ => trivial⟩
      intro saved hit
      have eq : stamp = saved := Option.some.inj hit
      subst saved
      exact ⟨row, rfl, Or.inl ⟨(by decide : OpaqueModeDrain.Process.running ≠ .crashed), rfl, rfl, rfl, rfl⟩,
        rfl, rfl, rfl⟩
  exact .fleet s (.native actual) (by intro _ h; cases h) rfl trivial (Or.inl rfl) ⟨trivial, trivial⟩ drain

private def declared (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := commitCut merge
  let w := world s
  capture s declare (withWorld s { w with agents := { w.agents with
    personWaitIntents := put w.agents.personWaitIntents 0 (some 30) } })

private theorem declares (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (commitCut merge) .agent (.fleet declare) (declared merge) := by
  let s := commitCut merge
  let t := (declared merge).fleet
  have actual : TimedFleet.Step s.fleet .agent declare t :=
    .base _ _ _ _ (.engine _ _ _ _ (.engine _ _ _ _
      (.declarePersonWait _ 30 0 3 ask row rfl rfl rfl rfl ⟨rfl, rfl⟩ (by decide)) rfl)
        trivial trivial) trivial trivial
  have drain : Original.permitsDrainFleet s declare t := by
    refine ⟨fun _ x h => ⟨x, h, rfl, rfl⟩, ?_, ?_⟩
    · rintro _ ⟨kind, _⟩ _ written; cases kind <;> cases written
    · rintro _ ⟨kind, _⟩ written; cases kind <;> cases written
  exact .fleet s (.native actual) (by intro _ h; cases h) rfl trivial (Or.inl rfl)
    ⟨trivial, ⟨ask, rfl, rfl, ⟨row, rfl, rfl, Or.inl rfl⟩,
      ⟨_, List.mem_cons_self .., rfl, Or.inr ⟨_, rfl⟩⟩, ⟨rfl, rfl⟩,
      Or.inl ⟨�0⟨_, rfl, rfl, rfl, rfl, rfl⟩, rfl⟩⟩⟩ drain

private def waiting (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := declared merge
  let w := world s
  capture s accept (withWorld s { w with daemon := { w.daemon with
    personWaits := put w.daemon.personWaits 0 (some 30) } })

private theorem accepts (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (declared merge) .daemon (.fleet accept) (waiting merge) := by
  let s := declared merge
  let t := (waiting merge).fleet
  have actual : TimedFleet.Step s.fleet .daemon accept t :=
    .base _ _ _ _ (.engine _ _ _ _ (.engine _ _ _ _ (.acceptPersonWait _ 0 30 rfl rfl) rfl)
      trivial trivial) trivial trivial
  have drain : Original.permitsDrainFleet s accept t := by
    refine ⟨fun _ x h => ⟨x, h, rfl, rfl⟩, ?_, ?_⟩
    · rintro _ ⟨kind, _⟩ _ written; cases kind <;> cases written
    · rintro _ ⟨kind, _⟩ written; cases kind <;> cases written
  exact .fleet s (.native actual) (by intro _ h; cases h) rfl trivial (Or.inl rfl)
    ⟨trivial, ⟨30, ask, rfl, rfl, rfl, rfl, ⟨row, rfl, rfl, Or.inl rfl⟩,
      ⟨_, List.mem_cons_self .., rfl, Or.inr ⟨_, rfl⟩⟩⟩⟩ drain

/-- The due marker and exact source have not yet been emitted when the
worker ends. An independent unanswered person wait can then keep the same
live issue and admitted architect without opening another choice. -/
def earlyEndWaitPrefix (merge : OpaqueMerge.State) : Prefix Original 22 :=
  let p16 := configuredWorkerPrefix merge
  let p17 := appendNative p16 .daemon (.fleet .tick) (meter merge) (meterStep merge) (Or.inr (Or.inl trivial))
  let p18 := appendNative p17 .daemon (.fleet naturalEnd) (workerEnds merge) (ends merge) (Or.inr (Or.inl trivial))
  let p19 := appendNative p18 .agent (.fleet author) (authorCut merge) (authors merge) (Or.inr (Or.inl trivial))
  let p20 := appendNative p19 .dispatch (.fleet commit) (commitCut merge) (commits merge) (Or.inr (Or.inl trivial))
  let p21 := appendNative p20 .agent (.fleet declare) (declared merge) (declares merge) (Or.inr (Or.inl trivial))
  appendNative p21 .daemon (.fleet accept) (waiting merge) (accepts merge) (Or.inr (Or.inl trivial))

theorem earlyEndWaitObservations (merge : OpaqueMerge.State) :
    let p := earlyEndWaitPrefix merge
    (world (p.state 17)).daemon.attempts 7 = some ⟨key, .worker, .running⟩ ∧
    (world (p.state 17)).daemon.clocks 7 = some 0 ∧
    limits.worker 0 ≤ (p.state 17).fleet.now ∧
    (p.state 17).native.spent 7 < limits.workerBudget 0 ∧
    (p.state 18).native.workers.exhausted 7 = none ∧
    (p.state 22).native.workers.due (7, 0) = none ∧
    (world (p.state 22)).openPersonWait key :=
  ⟨rfl, rfl, Nat.le_refl 1, (by decide : 1 < 4), rfl, rfl, ⟨30, ask, rfl, rfl, rfl, rfl⟩⟩

#print axioms earlyEndWaitPrefix
#print axioms earlyEndWaitObservations

end Engine.V7.Proofs.R12b2.WorkerDeadlineEarlyEnd

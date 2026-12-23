import Engine.Proofs.R12b2.ArchitectSilence

namespace Engine.V7.Proofs.R12b2.WorkCommit

open Engine.V6 Contracts TimedFleet Contracts.FairContinuation
open RuleRunner (grantLaunchState)
open Contracts.Proofs.R12b2 (appendNative)

private def key : EscalationKey := ⟨0, 0⟩
private def row : Issue := { row := ⟨.in_progress, true, ⟨2, 0⟩⟩ }
private def owed : OwedRecord := ⟨key, 0, 1⟩
def workKey : V3.RequestKey := ⟨0, 1⟩
def workRequest : V3.WorkRequest := ⟨1, 7⟩
private def decision : AuthoredDecision := ⟨0, 3, key, 0, workKey, workRequest⟩
def queuedDuty : DispatchDuty := .commit 9 decision
private def stamp : OpaqueModeDrain.Effect := ⟨9, .workDecision, .a2, 0⟩
private def authorLabel : TimedFleet.Event := .base (.engine (.engine (.workDecided 9)))
private def enqueueLabel : TimedFleet.Event := .base (.work (.enqueue 11 queuedDuty))
private def answerLabel : TimedFleet.Event := .base (.work (.answer 11))

private def capture (s : RuleRunner.State) (event : TimedFleet.Event) (f : TimedFleet.State) : RuleRunner.State :=
  { s with fleet := f, native := s.native.captureFleet s.fleet event f }

private def updateWorld (s : TimedFleet.State) (w : World) : TimedFleet.State :=
  { s with fleet := { s.fleet with engine := { s.fleet.engine with world := w } } }

private def authored (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := ArchitectSilence.architectChoiceState merge
  let w := world s
  capture s authorLabel (updateWorld s.fleet { w with agents := {
    w.agents with decisions := put w.agents.decisions 9 (some decision) } })

private def enqueued (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := authored merge
  capture s enqueueLabel { s.fleet with fleet := { s.fleet.fleet with
    workRequests := put s.fleet.fleet.workRequests 11 (some queuedDuty) } }

private def workRecord : V3.WorkRecord := put (fun _ => none) workKey (some workRequest)

private def commitWorld (s : RuleRunner.State) : World :=
  let w := world s
  { w with dispatch := { w.dispatch with
    work := fun i => if i = 0 then workRecord else w.dispatch.work i
    decided := put w.dispatch.decided 9 (some workRequest) } }

def committedState (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := enqueued merge
  let f := updateWorld s.fleet (commitWorld s)
  capture s answerLabel { f with fleet := { f.fleet with workReplies := put f.fleet.workReplies 11 (some .committed) } }

private theorem authorStep (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (ArchitectSilence.architectChoiceState merge) .agent (.fleet authorLabel) (authored merge) := by
  let s := ArchitectSilence.architectChoiceState merge
  let t := (authored merge).fleet
  have actual : TimedFleet.Step s.fleet .agent authorLabel t :=
    .base _ _ _ _ (.engine _ _ _ _ (.engine _ _ _ _
      (.decideWork _ 9 owed row decision rfl rfl rfl ⟨rfl, rfl, rfl, rfl, rfl, rfl⟩ rfl) rfl) trivial trivial) trivial trivial
  have drain : Original.permitsDrainFleet s authorLabel t := by
    refine ⟨fun _ x found => ⟨x, found, rfl, rfl⟩, ?_, ?_⟩
    · rintro i ⟨kind, id⟩ effect queued
      cases kind <;> try cases queued
      change (if decide (9 = id ∧ (world s).agents.decisions id = none) &&
          ((NativeDrain.world t).agents.decisions id).any (fun d => decide (d.key.issue = i)) then _ else none) =
        some effect at queued
      by_cases atId : id = 9
      · subst id
        by_cases atIssue : i = 0
        · subst i
          have same : stamp = effect := Option.some.inj queued
          subst effect
          exact ⟨rfl, rfl, row, rfl, (by decide : OpaqueModeDrain.Process.running ≠ .crashed), rfl, rfl, rfl, rfl⟩
        · change (if decide ((0 : IssueId) = i) then _ else none) = some effect at queued
          simp [Ne.symm atIssue] at queued
      · simp [Ne.symm atId] at queued
    · rintro _ ⟨kind, _⟩ no; cases kind <;> cases no
  exact .fleet _ (.native actual) (by intro i h; cases h) rfl trivial (Or.inl rfl) ⟨trivial, trivial⟩ drain

private theorem queueStep (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (authored merge) .daemon (.fleet enqueueLabel) (enqueued merge) := by
  let s := authored merge
  let t := (enqueued merge).fleet
  have claim : (world s).canClaimWorker decision :=
    ⟨rfl, rfl, by intro i req work impossible; cases impossible⟩
  have ready : queuedDuty.effect.ready (world s) :=
    ⟨owed, row, workRecord, rfl, rfl, rfl, rfl,
      ⟨rfl, rfl, rfl, rfl, Or.inl rfl, rfl, claim⟩, rfl, rfl⟩
  have actual : TimedFleet.Step s.fleet .daemon enqueueLabel t :=
    .base s.fleet .daemon (.work (.enqueue 11 queuedDuty)) _
      (.work s.fleet.fleet .daemon (.enqueue 11 queuedDuty) _
        (.enqueue _ 11 queuedDuty ready rfl rfl (by intro id h; cases h)) trivial) trivial trivial
  have drain : Original.permitsDrainFleet s enqueueLabel t := by
    refine ⟨fun _ x found => ⟨x, found, rfl, rfl⟩, ?_, ?_⟩
    · rintro _ ⟨kind, _⟩ _ impossible; cases kind <;> cases impossible
    · rintro _ ⟨kind, _⟩ impossible; cases kind <;> cases impossible
  exact .fleet _ (.native actual) (by intro i h; cases h) rfl trivial (Or.inl rfl) ⟨trivial, trivial⟩ drain

private theorem answerStep (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (enqueued merge) .dispatch (.fleet answerLabel) (committedState merge) := by
  let s := enqueued merge
  let t := (committedState merge).fleet
  have claim : (world s).canClaimWorker decision :=
    ⟨rfl, rfl, by intro i req work impossible; cases impossible⟩
  have applies : Move (world s) .dispatch (.workCommitted 9 decision) (commitWorld s) :=
    .commitWork _ 9 decision owed row workRecord rfl rfl rfl rfl
      ⟨rfl, rfl, rfl, rfl, Or.inl rfl, rfl, claim⟩ rfl rfl
  have actual : TimedFleet.Step s.fleet .dispatch answerLabel t :=
    .base s.fleet .dispatch (.work (.answer 11)) _
      (.work s.fleet.fleet .dispatch (.answer 11) _ (.execute _ 11 queuedDuty _ rfl rfl applies) trivial) trivial trivial
  have drain : Original.permitsDrainFleet s answerLabel t := by
    refine ⟨fun _ x found => ⟨x, found, rfl, rfl⟩, ?_, ?_⟩
    · rintro _ ⟨kind, _⟩ _ impossible; cases kind <;> cases impossible
    · rintro i ⟨kind, id⟩ consumed
      cases kind <;> try cases consumed
      change decide (9 = id ∧ key.issue = i ∧ (world s).agents.decisions id = some decision ∧
        (world s).dispatch.decided id = none ∧ (NativeDrain.world t).dispatch.decided id = some workRequest) = true at consumed
      obtain ⟨atId, atIssue, _⟩ := of_decide_eq_true consumed
      have onlyId : id = 9 := atId.symm
      have onlyIssue : i = 0 := atIssue.symm
      subst id
      subst i
      refine ⟨?_, fun _ => rfl⟩
      intro effect found
      have same : stamp = effect := Option.some.inj found
      subst effect
      exact ⟨row, rfl, Or.inl ⟨(by decide : OpaqueModeDrain.Process.running ≠ .crashed), rfl, rfl, rfl, rfl⟩,
        rfl, rfl, trivial⟩
  exact .fleet _ (.native actual) (by intro i h; cases h) rfl trivial (Or.inl rfl) ⟨trivial, trivial⟩ drain

/-- Empty boot, a live architect's real choice, the exact durable request,
and its Dispatch receipt precede any worker intent for this work. -/
theorem committedWorkFromBoot (merge : OpaqueMerge.State) :
    RuleRunner.Path Original (grantLaunchState merge 0) (committedState merge) ∧
    (world (committedState merge)).dispatch.decided 9 = some workRequest ∧
    (world (committedState merge)).dispatch.work 0 workKey = some workRequest := by
  exact ⟨.next (.next (.next (ArchitectSilence.architectChoiceFromBoot merge) (authorStep merge))
      (queueStep merge)) (answerStep merge), rfl, rfl⟩

#print axioms committedWorkFromBoot

def committedPrefix (merge : OpaqueMerge.State) : Prefix Original 12 :=
  let authoredCut := appendNative (ArchitectSilence.architectChoicePrefix merge) .agent (.fleet authorLabel)
    (authored merge) (authorStep merge) (Or.inr (Or.inl trivial))
  let queuedCut := appendNative authoredCut .daemon (.fleet enqueueLabel)
    (enqueued merge) (queueStep merge) (Or.inr (Or.inl trivial))
  appendNative queuedCut .dispatch (.fleet answerLabel) (committedState merge)
    (answerStep merge) (Or.inr (Or.inl trivial))

#print axioms committedPrefix

end Engine.V7.Proofs.R12b2.WorkCommit

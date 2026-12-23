import Engine.Proofs.R12b.EarlyAnswerHistory
import Engine.Proofs.R12b.RetryCut

namespace Engine.V7.Proofs.R12b.RetryTrace

open Engine.V6 Contracts TimedFleet ReplayTrace

private def issue : Issue := { row := ⟨.in_progress, true, ⟨2, 0⟩⟩ }
private def workKey : V3.RequestKey := ⟨0, 1⟩
private def work : V3.WorkRequest := ⟨1, 9⟩
private def decision : AuthoredDecision := ⟨0, 3, key, 0, workKey, work⟩
private def debt : OwedRecord := ⟨key, 0, 1⟩
private def duty : DispatchDuty := .commit 0 workKey
private def stamp : OpaqueModeDrain.Effect := ⟨4, .workDecision, .a2, 0⟩

private def authorEvent : TimedFleet.Event := .base (.engine (.engine (.workDecided 4)))
private def enqueueEvent : TimedFleet.Event := .base (.work (.enqueue 5 duty))
private def answerEvent : TimedFleet.Event := .base (.work (.answer 5))

private def withWorld (s : RuleRunner.State) (w : World) : TimedFleet.State :=
  { s.fleet with fleet := { (fleet s) with engine := { (fleet s).engine with world := w } } }

private def capture (s : RuleRunner.State) (e : TimedFleet.Event) (t : TimedFleet.State) : RuleRunner.State :=
  { s with fleet := t, native := s.native.captureFleet s.fleet e t }

private def starting (merge : OpaqueMerge.State) : RuleRunner.State :=
  { EarlyAnswerTrace.early merge with request := some { id := 5 } }

private def authored (merge : OpaqueMerge.State) :=
  let s := starting merge
  capture s authorEvent (withWorld s { (world s) with agents := { (world s).agents with
    decisions := put (world s).agents.decisions 4 (some decision) } })

private def requestedFleet (merge : OpaqueMerge.State) : TimedFleet.State :=
  let s := authored merge
  { s.fleet with fleet := { (fleet s) with workRequests := put (fleet s).workRequests 5 (some duty) } }

private def requested (merge : OpaqueMerge.State) := capture (authored merge) enqueueEvent (requestedFleet merge)

private def storedWork : V3.WorkRecord := put (fun _ => none) workKey (some work)

private def acceptedWorld (merge : OpaqueMerge.State) : World :=
  let s := requested merge
  { (world s) with dispatch := { (world s).dispatch with
    work := fun i => if i = 0 then storedWork else (world s).dispatch.work i
    decided := put (world s).dispatch.decided 4 (some work) } }

private def acceptedFleet (merge : OpaqueMerge.State) : TimedFleet.State :=
  let s := requested merge
  let t := withWorld s (acceptedWorld merge)
  { t with fleet := { t.fleet with workReplies := put t.fleet.workReplies 5 (some .committed) } }

def accepted (merge : OpaqueMerge.State) := capture (requested merge) answerEvent (acceptedFleet merge)

private def rules (v : RequestTransport.Variant) : Rules := { request := v }

private theorem typedAuthor (merge : OpaqueMerge.State) (v : RequestTransport.Variant) :
    RuleRunner.Step (rules v) (starting merge) .agent (.fleet authorEvent) (authored merge) := by
  let s := starting merge
  let t := (authored merge).fleet
  have permitted : (world s).decisionMayCommit decision issue := ⟨rfl, rfl, rfl, rfl, rfl, rfl⟩
  have author : TimedFleet.Step s.fleet .agent authorEvent t :=
    .base _ _ _ _ (.engine _ _ _ _ (.engine _ _ _ _ (.decideWork _ 4 debt issue decision
      rfl rfl rfl permitted rfl) rfl) trivial trivial) trivial trivial
  have drain : (rules v).permitsDrainFleet s authorEvent t := by
    refine ⟨fun i x found => ⟨x, found, rfl, rfl⟩, ?_, ?_⟩
    · rintro i ⟨kind, id⟩ effect captured
      cases kind <;> try cases captured
      by_cases hi : i = 0 <;> by_cases hd : id = 4
      · subst i; subst id
        have eq : stamp = effect := Option.some.inj captured
        subst effect
        exact ⟨rfl, rfl, issue, rfl, by decide, rfl, rfl, rfl, rfl⟩
      all_goals
        change (if (decide (4 = id ∧ (none : Option AuthoredDecision) = none) &&
          ((put (fun _ => none) 4 (some decision) id).any (fun d => decide (d.key.issue = i))))
          then _ else none) = some effect at captured
        simp [hi, hd, Ne.symm, put, decision, key] at captured
    · rintro i ⟨kind, id⟩ fired
      cases kind <;> cases fired
  exact .fleet _ (.native author) (by intro _ impossible; cases impossible) rfl trivial (Or.inl rfl)
    ⟨trivial, trivial⟩ drain

private theorem typedEnqueue (merge : OpaqueMerge.State) (v : RequestTransport.Variant) :
    RuleRunner.Step (rules v) (authored merge) .daemon (.fleet enqueueEvent) (requested merge) := by
  let s := authored merge
  have permit : (world s).decisionMayCommit decision issue := ⟨rfl, rfl, rfl, rfl, rfl, rfl⟩
  have ready : duty.effect.ready (world s) := ⟨4, debt, issue, decision, storedWork,
    rfl, rfl, rfl, rfl, rfl, rfl, permit, rfl, rfl⟩
  have enqueue : TimedFleet.Step s.fleet .daemon enqueueEvent (requestedFleet merge) :=
    .base _ _ _ _ (.work _ _ _ _ (.enqueue _ 5 duty ready rfl) trivial) trivial trivial
  have drain : (rules v).permitsDrainFleet s enqueueEvent (requestedFleet merge) := by
    refine ⟨fun i x found => ⟨x, found, rfl, rfl⟩, ?_, ?_⟩
    · rintro i ⟨kind, id⟩ effect captured
      cases kind <;> cases captured
    · rintro i ⟨kind, id⟩ fired
      cases kind <;> cases fired
  exact .fleet _ (.native enqueue) (by intro _ impossible; cases impossible) rfl trivial (Or.inl rfl)
    ⟨trivial, trivial⟩ drain

private theorem typedAnswer (merge : OpaqueMerge.State) (v : RequestTransport.Variant) :
    RuleRunner.Step (rules v) (requested merge) .dispatch (.fleet answerEvent) (accepted merge) := by
  let s := requested merge
  let t := acceptedFleet merge
  have permit : (world s).decisionMayCommit decision issue := ⟨rfl, rfl, rfl, rfl, rfl, rfl⟩
  have commit : Move (world s) .dispatch (.workCommitted 0 workKey) (acceptedWorld merge) :=
    .commitWork _ 4 decision debt issue storedWork rfl rfl rfl rfl permit rfl rfl
  have answer : TimedFleet.Step s.fleet .dispatch answerEvent t :=
    .base _ _ _ _ (.work _ _ _ _ (.execute _ 5 duty _ rfl rfl commit) trivial) trivial trivial
  have drain : (rules v).permitsDrainFleet s answerEvent t := by
    refine ⟨fun i x found => ⟨x, found, rfl, rfl⟩, ?_, ?_⟩
    · rintro i ⟨kind, id⟩ effect captured
      cases kind <;> cases captured
    · rintro i ⟨kind, id⟩ fired
      cases kind <;> try cases fired
      by_cases hd : id = 4
      · subst id
        have hi : i = 0 := by
          change decide (0 = i ∧ 0 = i ∧ workKey = workKey ∧
            (none : Option V3.WorkRequest) = none ∧ some work = some work) = true at fired
          simpa [eq_comm] using fired
        subst i
        refine ⟨?_, fun _ => rfl⟩
        intro effect found
        have same : stamp = effect := Option.some.inj found
        subst effect
        exact ⟨issue, rfl, Or.inl ⟨by decide, rfl, rfl, rfl, rfl⟩, rfl, rfl, trivial⟩
      · change (match put (fun _ => none) 4 (some decision) id with
          | none => false
          | some d => _) = true at fired
        simp [put, hd] at fired
  exact .fleet _ (.native answer) (by intro _ impossible; cases impossible) rfl trivial (Or.inl rfl)
    ⟨trivial, trivial⟩ drain

private def onWire (merge : OpaqueMerge.State) : RuleRunner.State :=
  { accepted merge with request := some { id := 5, wire := some .committed } }

def lost (merge : OpaqueMerge.State) : RuleRunner.State :=
  { onWire merge with request := some { id := 5, timedOut := true, retained := some .committed } }

private def retried (merge : OpaqueMerge.State) : RuleRunner.State :=
  { lost merge with request := some { id := 5, retained := some .committed } }

private def resent (merge : OpaqueMerge.State) : RuleRunner.State :=
  { retried merge with request := some { id := 5, retained := some .committed, wire := some .committed } }

def recovered (merge : OpaqueMerge.State) : RuleRunner.State :=
  { resent merge with request := some { id := 5, receipt := some .committed } }

/-- Dispatch commits the actual authored work request, sends its durable reply,
and then the wire drops it. Neither the commitment nor its operation changes
when either transport policy takes the same loss. -/
theorem authoredWorkLosesDurableReply (merge : OpaqueMerge.State) (v : RequestTransport.Variant) :
    ∃ first second wire,
      RuleRunner.Step (rules v) (starting merge) .agent (.fleet authorEvent) first ∧
      RuleRunner.Step (rules v) first .daemon (.fleet enqueueEvent) second ∧
      RuleRunner.Step (rules v) second .dispatch (.fleet answerEvent) (accepted merge) ∧
      RuleRunner.Step (rules v) (accepted merge) .dispatch (.request (.publish 5)) wire ∧
      RuleRunner.Step (rules v) wire .daemon (.request (.lose 5)) (lost merge) ∧
      (world (lost merge)).dispatch.work 0 workKey = some work ∧
      (fleet (lost merge)).workReplies 5 = some .committed := by
  exact ⟨_, _, onWire merge, typedAuthor merge v, typedEnqueue merge v, typedAnswer merge v,
    .request _ rfl (.publish _ duty .committed rfl rfl rfl rfl rfl),
    .request _ rfl (.lose _ .committed rfl rfl), rfl, rfl⟩

/-- The original retries the same ID, republishes the committed record, and
receives that record. It cannot obtain a fresh operation through a retry. -/
theorem receivesRetriedAuthoredReply (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (lost merge) .daemon (.request (.retry 5)) (retried merge) ∧
    RuleRunner.Step Original (retried merge) .dispatch (.request (.publish 5)) (resent merge) ∧
    RuleRunner.Step Original (resent merge) .daemon (.request (.receive 5)) (recovered merge) ∧
    (recovered merge).request = some { id := 5, receipt := some .committed } := by
  exact ⟨.request _ rfl (.retry _ 5 duty rfl (Or.inl ⟨⟨rfl, rfl, rfl⟩, by decide⟩)),
    .request _ rfl (.publish _ duty .committed rfl rfl rfl rfl rfl),
    .request _ rfl (.receive _ .committed rfl rfl), rfl⟩

#print axioms authoredWorkLosesDurableReply
#print axioms receivesRetriedAuthoredReply

end Engine.V7.Proofs.R12b.RetryTrace

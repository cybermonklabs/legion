import Engine.Model

namespace Engine

private def todoObservation : IssueObservation := { statuses := put (fun _ => none) 0 (some .todo) }
private def ranked : State := {
  dispatch := {
    status := put (fun _ => none) 0 (some .todo)
    managed := put (fun _ => none) 0 (some true) }
  daemon := { observations := todoObservation }
  controller := { observations := todoObservation }
}
private def reranked : State := { ranked with controller :=
  { ranked.controller with priority := put ranked.controller.priority 1 (some 0) } }

/-- Issue 0 has no rank event. An unrelated rank event does not stop its admission. -/
theorem creationOrderAllowsAdmission :
    Step ranked .controller (.prioritize 1 0) reranked ∧
      ∃ after, Step reranked .daemon (.sessionState 0 ⟨0, .architect, .starting⟩) after := by
  refine ⟨.prioritize ranked 1 0, _, .startArchitect reranked 0 0 rfl ?_ rfl rfl⟩
  refine ⟨⟨rfl, .todo, rfl, rfl⟩, rfl, by simp [reranked, ranked], by decide, ?_⟩
  intro j eligible _
  have label := eligible.1
  change (if j = 0 then some true else none) = some true at label
  split at label
  · rename_i same
    subst j
    exact Or.inr ⟨rfl, Nat.le_refl 0⟩
  · cases label
private def transient : DispatchChange := .status 0 .in_progress
private def back : DispatchChange := .status 0 .todo
private def t1 : State := { ranked with dispatch := ranked.dispatch.applyChange transient }
private def t2 : State := { t1 with dispatch := t1.dispatch.publish }
private def t3 : State := { t2 with dispatch := t2.dispatch.applyChange back }
private def t4 : State := { t3 with dispatch := t3.dispatch.publish }

/-- Looking only at the current status cannot tell that an edge still needs reading. -/
theorem matchingStatusCanHideUnreadEvent :
    Step ranked .dispatch (.record transient) t1 ∧ Step t1 .dispatch (.publish 0 transient) t2 ∧
    Step t2 .dispatch (.record back) t3 ∧ Step t3 .dispatch (.publish 1 back) t4 ∧
    t4.dispatch.status 0 = t4.daemon.observations.statuses 0 ∧
    Observes t4.daemon.observations t4.dispatch transient ∧ Step t4 .daemon .idle t4 :=
  ⟨.record ranked transient, .publish t1 transient rfl, .record t2 back,
    .publish t3 back rfl, rfl, ⟨by decide, by decide, rfl⟩, .idle t4 .daemon⟩

private def t5 : State := { t4 with dispatch := { t4.dispatch with retainedFrom := 2 } }
private def t6 : State := { t5 with daemon := { t5.daemon with observations := .rescan t5.dispatch } }

theorem gapReadRecoversCurrentStatus :
    Step t4 .dispatch (.prune 2) t5 ∧ Step t5 .daemon .readGap t6 ∧
    t6.daemon.observations.statuses 0 = some .todo ∧
    t6.daemon.observations.consumed = t6.dispatch.published :=
  ⟨.prune t4 2 (by decide) (by decide), .daemonReadGap t5 (by decide), rfl, rfl⟩

private def version : DocumentVersion := (0, 1)
private def ready : State := {
  dispatch := {
    status := put (put (fun _ => none) 0 (some .in_progress)) 1 (some .todo)
    parent := put (fun _ => none) 1 (some 0)
    documents := put (fun _ => none) (0, 0) (some 1)
    approvals := put (fun _ => none) (0, version) (some .approved)
  }
  daemon := {
    sessions := put (fun _ => none) 0 (some ⟨0, .architect, .running⟩)
    architectHolder := put (fun _ => none) 0 (some 0)
  }
  agent := {
    parents := put (fun _ => none) 1 (some 0)
    observations := { statuses := put (fun _ => none) 1 (some .todo) }
    plan := put (fun _ => none) 0 (some version)
    approvals := put (fun _ => none) (0, version) (some .approved)
    permission := put (fun _ => none) 0 (some version)
  }
}
private def workerWanted : State := { ready with agent :=
  { ready.agent with wanted := put ready.agent.wanted 1 (some (0, true)) } }
private def planStopped : State := { ready with agent :=
  { ready.agent with stoppedAt := put ready.agent.stoppedAt 0 (some version) } }
private def childOpen : State := { ready with agent :=
  { ready.agent with waitingForChild := put ready.agent.waitingForChild 0 (some 1) } }

/-- A live architect and a successful send are not a receipt from a worker. -/
theorem wantedWorkerCanStayUnstarted :
    Step ready .agent (.wantSession 0 1 0 true) workerWanted ∧
    workerWanted.daemon.sessions 1 = none ∧ Step workerWanted .daemon .idle workerWanted := by
  refine ⟨.wantSession ready 0 1 0 true ⟨rfl, rfl⟩ (fun _ => ?_), rfl, .idle workerWanted .daemon⟩
  exact ⟨version, rfl, rfl, rfl, by decide, fun _ impossible => by cases impossible⟩

/-- An unchanged plan version cannot restart stopped work even while still approved. -/
theorem unchangedPlanCanHoldWorker :
    Step ready .agent (.stopPlan 0 version) planStopped ∧
    ∀ after, ¬ Step planStopped .agent (.wantSession 0 1 0 true) after := by
  refine ⟨.stopPlan ready 0 0 version ⟨rfl, rfl⟩ rfl, ?_⟩
  intro after start
  cases start
  have canAsk : true = true → planStopped.agent.canAskForWorker planStopped.dispatch 0 := by assumption
  obtain ⟨v, plan, _, _, notStopped, _⟩ := canAsk rfl
  have same : version = v := Option.some.inj plan
  exact notStopped (congrArg some same)

/-- The parent can hold for an open child without giving the daemon a parent link. -/
theorem openChildCanHoldParent :
    Step ready .agent (.awaitChild 0 1) childOpen ∧
    ∀ after, ¬ Step childOpen .agent (.wantSession 0 1 0 true) after := by
  refine ⟨.awaitChild ready 0 0 1 ⟨rfl, rfl⟩ rfl, ?_⟩
  intro after start
  cases start
  have canAsk : true = true → childOpen.agent.canAskForWorker childOpen.dispatch 0 := by assumption
  obtain ⟨_, _, _, _, _, childDone⟩ := canAsk rfl
  have impossible := childDone 1 rfl
  cases impossible

end Engine

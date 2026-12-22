import Engine.Progress

namespace Engine

private def toTodo : DispatchChange := .status 0 .todo
private def toActive : DispatchChange := .status 0 .in_progress
private def startId : RequestId := ⟨.daemon, 0, 0⟩
private def startRequest : StatusRequest := ⟨0, .todo, .in_progress⟩
private def starting : Session := ⟨0, .architect, .starting⟩
private def running : Session := ⟨0, .architect, .running⟩
private def s0 : State := { dispatch := {
  status := put (fun _ => none) 0 (some .backlog)
  managed := put (fun _ => none) 0 (some true) } }
private def s1 : State := { s0 with dispatch := s0.dispatch.applyChange toTodo }
private def s2 : State := { s1 with dispatch := s1.dispatch.publish }
private def s3 : State := { s2 with daemon :=
  { s2.daemon with observations := s2.daemon.observations.receive s2.dispatch toTodo } }
private def s4 : State := { s3 with controller :=
  { s3.controller with observations := s3.controller.observations.receive s3.dispatch toTodo } }
private def s5 : State := { s4 with agent := s4.agent.observe s4.dispatch toTodo }
private def s6 : State := { s5 with daemon :=
  { s5.daemon with
    sessions := put s5.daemon.sessions 0 (some starting)
    architectHolder := put s5.daemon.architectHolder 0 (some 0)
    slots := [0] } }
private def s7 : State := { s6 with daemon :=
  { s6.daemon with sessions := put s6.daemon.sessions 0 (some running) } }
private def s8 : State := { s7 with agent :=
  { s7.agent with reports := put s7.agent.reports 0 (some .stillWorking) } }
private def s9 : State := { s8 with daemon :=
  { s8.daemon with requests := put s8.daemon.requests startId (some startRequest) } }
private def s10 : State := { s9 with dispatch := s9.dispatch.answer startId startRequest .committed }
private def s11 : State := { s10 with dispatch := s10.dispatch.publish }
private def s12 : State := { s11 with daemon :=
  { s11.daemon with observations := s11.daemon.observations.receive s11.dispatch toActive } }
private def s13 : State := { s12 with controller :=
  { s12.controller with observations := s12.controller.observations.receive s12.dispatch toActive } }
private def s14 : State := { s13 with agent := s13.agent.observe s13.dispatch toActive }

private theorem canStart : s5.canAdmit 0 := by
  refine ⟨⟨rfl, .todo, rfl, rfl⟩, rfl, by simp [s5, s4, s3, s2, s1, s0], by decide, ?_⟩
  intro j eligible _
  have label := eligible.1
  change (if j = 0 then some true else none) = some true at label
  split at label
  · rename_i same
    subst j
    exact Or.inr ⟨rfl, Nat.le_refl 0⟩
  · cases label

private def stallState : Nat → State
  | 0 => s0 | 1 => s1 | 2 => s2 | 3 => s3 | 4 => s4 | 5 => s5 | 6 => s6
  | 7 => s7 | 8 => s8 | 9 => s9 | 10 => s10 | 11 => s11 | 12 => s12 | 13 => s13
  | _ + 14 => s14

private def stallOwner : Nat → Part
  | 0 | 1 | 9 | 10 => .dispatch
  | 3 | 12 => .controller
  | 4 | 7 | 13 => .agent
  | _ => .daemon

private def stallEvent : Nat → Action
  | 0 => .record toTodo
  | 1 => .publish 0 toTodo
  | 2 | 3 | 4 => .observe 0 toTodo
  | 5 => .sessionState 0 starting
  | 6 => .sessionState 0 running
  | 7 => .report 0 .stillWorking
  | 8 => .requestStatus startId startRequest
  | 9 => .statusAnswer startId startRequest .committed
  | 10 => .publish 1 toActive
  | 11 | 12 | 13 => .observe 1 toActive
  | _ + 14 => .idle

/-- An eligible issue received admission, a report, and the committed answer to
    its only request. Nothing obliges the live architect to send its next move. -/
def stalledRun : Run where
  state := stallState
  owner := stallOwner
  event := stallEvent
  valid n := by
    match n with
    | 0 => exact .record s0 toTodo
    | 1 => exact .publish s1 toTodo rfl
    | 2 => exact .daemonObserve s2 toTodo ⟨by decide, by decide, rfl⟩
    | 3 => exact .controllerObserve s3 toTodo ⟨by decide, by decide, rfl⟩
    | 4 => exact .architectObserve s4 toTodo ⟨by decide, by decide, rfl⟩
    | 5 => exact .startArchitect s5 0 0 rfl canStart rfl rfl
    | 6 => exact .running s6 0 0 .architect rfl
    | 7 => exact .report s7 0 0 .architect .stillWorking rfl rfl
    | 8 => exact .requestInProgress s8 0 0 0 ⟨rfl, rfl⟩ rfl ⟨rfl, Or.inl rfl⟩
    | 9 => exact .answerStatus s9 startId startRequest .committed rfl rfl ⟨rfl, fun h => by cases h⟩
    | 10 => exact .publish s10 toActive rfl
    | 11 => exact .daemonObserve s11 toActive ⟨by decide, by decide, rfl⟩
    | 12 => exact .controllerObserve s12 toActive ⟨by decide, by decide, rfl⟩
    | 13 => exact .architectObserve s13 toActive ⟨by decide, by decide, rfl⟩
    | _ + 14 => exact .idle s14 .daemon

private theorem tailState {n : Nat} (h : 14 ≤ n) : stallState n = s14 := by
  obtain ⟨k, rfl⟩ := Nat.exists_eq_add_of_le h
  rw [Nat.add_comm]
  rfl

private theorem onlySession {n a i : Nat} {role : Role}
    (h : (stallState n).daemon.sessions a = some ⟨i, role, .running⟩) : a = 0 := by
  by_cases same : a = 0
  · exact same
  · have empty : (stallState n).daemon.sessions a = none := by
      match n with
      | 0 | 1 | 2 | 3 | 4 | 5 => rfl
      | 6 => change (if a = 0 then some starting else none) = none; simp [same]
      | 7 | 8 | 9 | 10 | 11 | 12 | 13 | _ + 14 =>
        change (if a = 0 then some running else if a = 0 then some starting else none) = none
        simp [same]
    rw [empty] at h
    contradiction

private theorem atMostTwoChanges (n : Nat) : (stallState n).dispatch.changes.length ≤ 2 := by
  match n with
  | 0 => exact Nat.zero_le _
  | 1 | 2 | 3 | 4 | 5 | 6 | 7 | 8 | 9 => exact (by decide : 1 ≤ 2)
  | 10 | 11 | 12 | 13 | _ + 14 => exact Nat.le_refl 2

private theorem statusStays {n : Nat} (h : 10 ≤ n) :
    (stallState n).dispatch.status 0 = some .in_progress := by
  match n with
  | 0 | 1 | 2 | 3 | 4 | 5 | 6 | 7 | 8 | 9 => omega
  | 10 | 11 | 12 | 13 | _ + 14 => rfl

private theorem noWait (n : Nat) : (stallState n).toldPersonWait 0 = false := by
  match n with
  | 0 | 1 | 2 | 3 | 4 | 5 | 6 | 7 | 8 | 9 | 10 | 11 | 12 | 13 | _ + 14 => rfl

theorem stalledRunReports : SessionReportEventuallyPresent stalledRun := by
  intro n a i role live
  have same : a = 0 := onlySession live
  subst a
  refine ⟨max n 14, Nat.le_max_left .., .stillWorking, ?_⟩
  change (stallState (max n 14)).agent.reports 0 = some .stillWorking
  rw [tailState (Nat.le_max_right ..)]
  rfl

theorem stalledRunPublishes : DispatchEventuallyPublishes stalledRun := by
  intro n k pending
  have bound := atMostTwoChanges n
  change k < (stallState n).dispatch.changes.length at pending
  refine ⟨max n 14, Nat.le_max_left .., ?_⟩
  change k < (stallState (max n 14)).dispatch.published
  rw [tailState (Nat.le_max_right ..)]
  change k < 2
  omega

theorem stalledRunAnswers : StatusRequestsEventuallyAnswered stalledRun := by
  intro n id r sent
  match n with
  | 8 =>
    change Action.requestStatus startId startRequest = .requestStatus id r at sent
    cases sent
    exact ⟨9, by decide, .committed, rfl⟩
  | 0 | 1 | 2 | 3 | 4 | 5 | 6 | 7 | 9 | 10 | 11 | 12 | 13 | _ + 14 => cases sent

private theorem activeEligible : (stalledRun.state 10).eligible 0 :=
  ⟨rfl, .in_progress, rfl, rfl⟩

theorem stalledRunDoesNotProgress : ¬ Progress stalledRun := by
  intro progress
  obtain ⟨n, later, v, status, different⟩ := progress 10 0 .in_progress rfl activeEligible rfl
  change (stallState n).dispatch.status 0 = some v at status
  exact different (Option.some.inj (status.symm.trans (statusStays (by omega))))

theorem stalledRunNeverDoneOrTold : ¬ DoneOrToldPerson stalledRun := by
  intro progress
  obtain ⟨n, later, done | waiting⟩ := progress 10 0 activeEligible
  · have impossible := Option.some.inj ((statusStays later).symm.trans done)
    cases impossible
  · have impossible := (noWait n).symm.trans waiting
    cases impossible

theorem progressFalse : ¬ (∀ run, SessionReportEventuallyPresent run →
    DispatchEventuallyPublishes run → StatusRequestsEventuallyAnswered run → Progress run) :=
  fun claim => stalledRunDoesNotProgress
    (claim stalledRun stalledRunReports stalledRunPublishes stalledRunAnswers)

-- Negative control: freeze immediately after the commit, before publication.
private def unpublishedRun : Run where
  state | 0 => s0 | _ + 1 => s1
  owner _ := .dispatch
  event | 0 => .record toTodo | _ + 1 => .idle
  valid n := by
    cases n with
    | zero => exact .record s0 toTodo
    | succ => exact .idle s1 .dispatch

theorem unpublishedChangeFailsFairness : ¬ DispatchEventuallyPublishes unpublishedRun := by
  intro fair
  obtain ⟨m, _, published⟩ := fair 1 0 (by decide)
  cases m <;> exact (by decide : ¬ 0 < 0) published

private def closeId : RequestId := ⟨.architect, 0, 0⟩
private def closeRequest : StatusRequest := ⟨0, .retro, .done⟩

private def closeWaiting (check : CheckState) : State := {
  dispatch := {
    status := put (fun _ => none) 0 (some .retro)
    checks := put (fun _ => none) (0, 0) (some check)
  }
  daemon := {
    sessions := put (fun _ => none) 0 (some running)
    architectHolder := put (fun _ => none) 0 (some 0)
  }
  agent := { requests := put (fun _ => none) closeId (some closeRequest) }
}

theorem checkedCloseCanCommit : ∃ after,
    Step (closeWaiting .holds) .dispatch (.statusAnswer closeId closeRequest .committed) after ∧
    after.dispatch.status 0 = some .done := by
  refine ⟨_, .answerStatus (closeWaiting .holds) closeId closeRequest .committed rfl rfl
    ⟨rfl, fun _ => ?_⟩, rfl⟩
  intro k v recorded
  by_cases zero : k = 0
  · subst k
    exact (Option.some.inj recorded).symm
  · have empty : (closeWaiting .holds).dispatch.checks (closeRequest.issue, k) = none := by
      simp [closeWaiting, closeRequest, put, zero]
    rw [empty] at recorded
    cases recorded

theorem staleCheckRequiresRefusal : ∀ after,
    ¬ Step (closeWaiting .stale) .dispatch (.statusAnswer closeId closeRequest .committed) after := by
  intro after transition
  cases transition
  have valid : (closeWaiting .stale).dispatch.validReply closeRequest .committed := by assumption
  have impossible := valid.2 rfl 0 .stale rfl
  cases impossible

private def refusedClose : State :=
  let s := closeWaiting .stale
  { s with dispatch := s.dispatch.answer closeId closeRequest (.refused .checksNotHolding) }

private def retriedClose : State := { refusedClose with agent := { refusedClose.agent with
  requests := put refusedClose.agent.requests ⟨.architect, 0, 1⟩ (some closeRequest) } }

theorem refusedArchitectCanRetry : ∃ refused after,
    Step (closeWaiting .stale) .dispatch
      (.statusAnswer closeId closeRequest (.refused .checksNotHolding)) refused ∧
    refused.dispatch.status 0 = some .retro ∧
    Step refused .agent (.requestStatus ⟨.architect, 0, 1⟩ closeRequest) after := by
  refine ⟨refusedClose, retriedClose, .answerStatus (closeWaiting .stale) closeId closeRequest
    (.refused .checksNotHolding) rfl rfl ⟨rfl, ?_⟩, rfl, ?_⟩
  · intro holds
    have impossible := holds 0 .stale rfl
    cases impossible
  · exact .requestArchitectMove _ 0 1 closeRequest ⟨rfl, rfl⟩ rfl .close
      ⟨rfl, Or.inr ⟨0, by decide, .checksNotHolding, rfl⟩⟩

end Engine

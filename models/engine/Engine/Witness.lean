import Engine.Progress

namespace Engine

private def changeToTodo : DispatchChange := .status 0 .todo
private def id : RequestId := ⟨.daemon, 0, 0⟩
private def request : StatusRequest := ⟨0, .todo, .in_progress⟩
private def starting : Session := ⟨0, .architect, .starting⟩
private def running : Session := ⟨0, .architect, .running⟩
private def s0 : State := { dispatch := { status := put (fun _ => none) 0 (some .triage) } }
private def s1 : State := { s0 with dispatch := s0.dispatch.applyChange changeToTodo }
private def s2 : State := { s1 with dispatch := s1.dispatch.publish }
private def s3 : State := { s2 with daemon :=
  { s2.daemon with observations := s2.daemon.observations.receive changeToTodo } }
private def s4 : State := { s3 with controller :=
  { s3.controller with observations := s3.controller.observations.receive changeToTodo } }
private def s5 : State := { s4 with controller :=
  { s4.controller with admission := put s4.controller.admission 0 (some true) } }
private def s6 : State := { s5 with daemon :=
  { s5.daemon with sessions := put s5.daemon.sessions 0 (some starting) } }
private def s7 : State := { s6 with daemon :=
  { s6.daemon with sessions := put s6.daemon.sessions 0 (some running) } }
private def s8 : State := { s7 with agent :=
  { s7.agent with reports := put s7.agent.reports 0 (some .stillWorking) } }
private def s9 : State := { s8 with daemon :=
  { s8.daemon with requests := put s8.daemon.requests id (some request) } }

private def stallState : Nat → State
  | 0 => s0 | 1 => s1 | 2 => s2 | 3 => s3 | 4 => s4
  | 5 => s5 | 6 => s6 | 7 => s7 | 8 => s8 | _ + 9 => s9

private def stallOwner : Nat → Part
  | 0 | 1 => .dispatch
  | 3 | 4 => .controller
  | 7 => .agent
  | _ => .daemon

private def stallEvent : Nat → Action
  | 0 => .record changeToTodo
  | 1 => .publish 0 changeToTodo
  | 2 | 3 => .observe 0 changeToTodo
  | 4 => .admission 0 true
  | 5 => .sessionState 0 starting
  | 6 => .sessionState 0 running
  | 7 => .report 0 .stillWorking
  | 8 => .requestStatus id request
  | _ + 9 => .idle

def stalledRun : Run where
  state := stallState
  owner := stallOwner
  event := stallEvent
  valid n := by
    match n with
    | 0 => exact .record s0 changeToTodo
    | 1 => exact .publish s1 changeToTodo rfl
    | 2 => exact .daemonObserve s2 changeToTodo ⟨by decide, rfl⟩
    | 3 => exact .controllerObserve s3 changeToTodo ⟨by decide, rfl⟩
    | 4 => exact .admission s4 0 true rfl
    | 5 => exact .startArchitect s5 0 0 rfl rfl rfl
    | 6 => exact .running s6 0 0 .architect rfl
    | 7 => exact .report s7 0 0 .architect .stillWorking rfl rfl
    | 8 => exact .requestInProgress s8 0 0 0 rfl rfl ⟨rfl, Or.inl rfl⟩
    | _ + 9 => exact .idle s9 .daemon

private theorem tailState {n : Nat} (h : 9 ≤ n) : stallState n = s9 := by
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
      | 7 | 8 | _ + 9 => change (if a = 0 then some running else none) = none; simp [same]
    rw [empty] at h
    contradiction

private theorem atMostOneChange (n : Nat) : (stallState n).dispatch.changes.length ≤ 1 := by
  match n with
  | 0 => exact Nat.zero_le _
  | 1 | 2 | 3 | 4 | 5 | 6 | 7 | 8 | _ + 9 => exact Nat.le_refl 1

private theorem statusStays {n : Nat} (h : 1 ≤ n) :
    (stallState n).dispatch.status 0 = some .todo := by
  match n with
  | 0 => omega
  | 1 | 2 | 3 | 4 | 5 | 6 | 7 | 8 | _ + 9 => rfl

theorem stalledRunReports : RunningAgentEventuallyReports stalledRun := by
  intro n a i role live
  have same : a = 0 := onlySession live
  subst a
  refine ⟨max n 9, Nat.le_max_left .., .stillWorking, ?_⟩
  change (stallState (max n 9)).agent.reports 0 = some .stillWorking
  rw [tailState (Nat.le_max_right ..)]
  rfl

theorem stalledRunPublishes : DispatchEventuallyPublishes stalledRun := by
  intro n k pending
  have bound := atMostOneChange n
  change k < (stallState n).dispatch.changes.length at pending
  refine ⟨max n 9, Nat.le_max_left .., ?_⟩
  change k < (stallState (max n 9)).dispatch.published
  rw [tailState (Nat.le_max_right ..)]
  change k < 1
  omega

theorem stalledRunDoesNotProgress : ¬ Progress stalledRun := by
  intro progress
  obtain ⟨n, later, v, status, different⟩ := progress 1 0 .todo rfl (by decide) (by decide)
  have stays := statusStays (n := n) (by omega)
  change (stallState n).dispatch.status 0 = some v at status
  exact different (Option.some.inj (status.symm.trans stays))

theorem progressFalse : ¬ (∀ run, RunningAgentEventuallyReports run →
    DispatchEventuallyPublishes run → Progress run) :=
  fun claim => stalledRunDoesNotProgress (claim stalledRun stalledRunReports stalledRunPublishes)

theorem unansweredRequestFailsFairness : ¬ StatusRequestsEventuallyAnswered stalledRun := by
  intro fair
  obtain ⟨m, later, reply, answered⟩ := fair 8 id request rfl
  obtain ⟨k, rfl⟩ := Nat.exists_eq_add_of_le (show 9 ≤ m by omega)
  rw [Nat.add_comm 9 k] at answered
  change Action.idle = .statusAnswer id request reply at answered
  contradiction

-- Publish the change but give neither reader a turn. The issue never gets a request.
private def unrequestedRun : Run where
  state | 0 => s0 | 1 => s1 | _ + 2 => s2
  owner _ := .dispatch
  event | 0 => .record changeToTodo | 1 => .publish 0 changeToTodo | _ + 2 => .idle
  valid n := by
    match n with
    | 0 => exact .record s0 changeToTodo
    | 1 => exact .publish s1 changeToTodo rfl
    | _ + 2 => exact .idle s2 .dispatch

theorem answerFairnessAloneInsufficient : ∃ run,
    RunningAgentEventuallyReports run ∧ DispatchEventuallyPublishes run ∧
    StatusRequestsEventuallyAnswered run ∧ ¬ StationaryIssueEventuallyGetsRequest run ∧
    ¬ Progress run := by
  refine ⟨unrequestedRun, ?_, ?_, ?_, ?_, ?_⟩
  · intro n a i role live
    match n with
    | 0 | 1 | _ + 2 => cases live
  · intro n k pending
    have atMostOne : (unrequestedRun.state n).dispatch.changes.length ≤ 1 := by
      match n with
      | 0 => exact Nat.zero_le _
      | 1 | _ + 2 => exact Nat.le_refl 1
    refine ⟨n + 2, by omega, ?_⟩
    change k < 1
    omega
  · intro n id r sent
    match n with
    | 0 | 1 | _ + 2 => cases sent
  · intro gets
    have stable : StableStatus unrequestedRun 1 0 .todo := by
      intro n later
      match n with
      | 0 => omega
      | 1 | _ + 2 => rfl
    obtain ⟨n, id, r, _, sent, _⟩ := gets 1 0 .todo (by decide) (by decide) stable
    match n with
    | 0 | 1 | _ + 2 => cases sent
  · intro progresses
    obtain ⟨n, later, v, status, different⟩ := progresses 1 0 .todo rfl (by decide) (by decide)
    match n with
    | 0 | 1 => omega
    | _ + 2 => exact different (Option.some.inj status.symm)

-- Negative control: freeze immediately after the commit, before publication.
private def unpublishedRun : Run where
  state | 0 => s0 | _ + 1 => s1
  owner _ := .dispatch
  event | 0 => .record changeToTodo | _ + 1 => .idle
  valid n := by
    cases n with
    | zero => exact .record s0 changeToTodo
    | succ => exact .idle s1 .dispatch

theorem unpublishedChangeFailsFairness : ¬ DispatchEventuallyPublishes unpublishedRun := by
  intro fair
  obtain ⟨m, _, published⟩ := fair 1 0 (by decide)
  cases m <;> exact (by decide : ¬ 0 < 0) published

private def closeId : RequestId := ⟨.architect, 0, 0⟩
private def closeRequest : StatusRequest := ⟨0, .in_progress, .done⟩

private def closeWaiting (check : CheckState) : State := {
  dispatch := {
    status := put (fun _ => none) 0 (some .in_progress)
    checks := put (fun _ => none) (0, 0) (some check)
  }
  daemon := { sessions := put (fun _ => none) 0 (some running) }
  agent := {
    observations := { statuses := put (fun _ => none) 0 (some .in_progress) }
    requests := put (fun _ => none) closeId (some closeRequest)
  }
}

theorem checkedCloseCanCommit : ∃ after,
    Step (closeWaiting .holds) .dispatch (.statusAnswer closeId closeRequest .committed) after ∧
    after.dispatch.status 0 = some .done := by
  refine ⟨_, .answerStatus (closeWaiting .holds) closeId closeRequest .committed rfl rfl
    ⟨rfl, fun _ => ?_⟩, rfl⟩
  intro k v recorded
  change (if (0, k) = (0, 0) then some CheckState.holds else none) = some v at recorded
  split at recorded
  · exact (Option.some.inj recorded).symm
  · cases recorded

theorem staleCheckRequiresRefusal : ∀ after,
    ¬ Step (closeWaiting .stale) .dispatch (.statusAnswer closeId closeRequest .committed) after := by
  intro after transition
  cases transition with
  | answerStatus _ _ valid =>
    have impossible := valid.2 rfl 0 .stale rfl
    cases impossible

theorem refusedArchitectCanRetry : ∃ refused after,
    Step (closeWaiting .stale) .dispatch
      (.statusAnswer closeId closeRequest (.refused .checksNotHolding)) refused ∧
    refused.dispatch.status 0 = some .in_progress ∧
    Step refused .agent (.requestStatus ⟨.architect, 0, 1⟩ closeRequest) after := by
  refine ⟨_, _, .answerStatus (closeWaiting .stale) closeId closeRequest
    (.refused .checksNotHolding) rfl rfl ⟨rfl, ?_⟩, rfl, ?_⟩
  · intro holds
    have impossible := holds 0 .stale rfl
    cases impossible
  · exact .requestDone _ 0 1 0 rfl rfl ⟨rfl, Or.inr ⟨0, by decide, .checksNotHolding, rfl⟩⟩

end Engine

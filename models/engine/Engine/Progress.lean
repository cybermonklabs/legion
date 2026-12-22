import Engine.Model

namespace Engine

structure Run where
  state : Nat → State
  owner : Nat → Part
  event : Nat → Action
  valid : ∀ n, Step (state n) (owner n) (event n) (state (n + 1))

/-- Each assignment observed alive eventually has a report in the agent's outgoing records.
    This does not promise receipt or require that a report requests a status change. -/
def RunningAgentEventuallyReports (run : Run) : Prop :=
  ∀ n a i, (run.state n).daemon.sessions a = some ⟨i, true⟩ →
    ∃ m ≥ n, ∃ r, (run.state m).agent.reports a = some r

/-- Every committed Dispatch change eventually belongs to the published prefix.
    This does not promise publication of uncommitted requests or receipt by a reader. -/
def DispatchEventuallyPublishes (run : Run) : Prop :=
  ∀ n k, k < (run.state n).dispatch.changes.length →
    ∃ m ≥ n, k < (run.state m).dispatch.published

/-- The authoritative status of every existing, nonterminal issue not waiting for a
    person must change at some strictly later state. No admission premise. -/
def Progress (run : Run) : Prop :=
  ∀ n i v, (run.state n).dispatch.status i = some v → v ≠ .done →
    (run.state n).dispatch.waitingForPerson i ≠ some true →
    ∃ m > n, ∃ w, (run.state m).dispatch.status i = some w ∧ w ≠ v

private def initialChange : DispatchChange := .status 0 .in_progress
private def report : Report := .propose .testing
private def request : StatusRequest := ⟨0, .in_progress, .testing⟩
private def s0 : State := { dispatch := { status := put (fun _ => none) 0 (some .triage) } }
private def s1 : State := { s0 with dispatch := s0.dispatch.applyChange initialChange }
private def s2 : State := { s1 with dispatch := s1.dispatch.publish }
private def s3 : State := { s2 with daemon := s2.daemon.observe initialChange }
private def s4 : State := { s3 with controller := s3.controller.observe initialChange }
private def s5 : State := { s4 with controller :=
  { s4.controller with admission := put s4.controller.admission 0 (some true) } }
private def s6 : State := { s5 with daemon :=
  { s5.daemon with sessions := put s5.daemon.sessions 0 (some ⟨0, true⟩) } }
private def s7 : State := { s6 with agent := { reports := put s6.agent.reports 0 (some report) } }
private def s8 : State := { s7 with daemon :=
  { s7.daemon with reports := put s7.daemon.reports 0 (some report) } }
private def s9 : State := { s8 with daemon :=
  { s8.daemon with requests := put s8.daemon.requests 0 (some request) } }

private def stallState : Nat → State
  | 0 => s0 | 1 => s1 | 2 => s2 | 3 => s3 | 4 => s4
  | 5 => s5 | 6 => s6 | 7 => s7 | 8 => s8 | _ + 9 => s9

private def stallOwner : Nat → Part
  | 0 | 1 => .dispatch
  | 3 | 4 => .controller
  | 6 => .agent
  | _ => .daemon

private def stallEvent : Nat → Action
  | 0 => .record initialChange
  | 1 => .publish 0 initialChange
  | 2 => .daemonObserve 0 initialChange
  | 3 => .controllerObserve 0 initialChange
  | 4 => .admission 0 true
  | 5 => .start 0 0
  | 6 => .report 0 report
  | 7 => .receiveReport 0
  | 8 => .requestStatus 0 request
  | _ + 9 => .idle

/-- A live issue receives a report requesting `testing`; it stays `in_progress`. -/
def stalledRun : Run where
  state := stallState
  owner := stallOwner
  event := stallEvent
  valid n := by
    match n with
    | 0 => exact .record s0 initialChange
    | 1 => exact .publish s1 initialChange rfl
    | 2 => exact .daemonObserve s2 initialChange (by decide) rfl
    | 3 => exact .controllerObserve s3 initialChange (by decide) rfl
    | 4 => exact .admission s4 0 .in_progress true rfl (by decide)
    | 5 => exact .start s5 0 0 .in_progress rfl (by decide) rfl rfl
    | 6 => exact .report s6 0 0 report rfl rfl
    | 7 => exact .receiveReport s7 0 report rfl rfl
    | 8 => exact .requestStatus s8 0 request rfl rfl rfl (by decide) rfl
    | _ + 9 => exact .idle s9 .daemon

private theorem tailState {n : Nat} (h : 9 ≤ n) : stallState n = s9 := by
  obtain ⟨k, rfl⟩ := Nat.exists_eq_add_of_le h
  rw [Nat.add_comm]
  rfl

private theorem onlySession {n a i : Nat}
    (h : (stallState n).daemon.sessions a = some ⟨i, true⟩) : a = 0 := by
  by_cases same : a = 0
  · exact same
  · have empty : (stallState n).daemon.sessions a = none := by
      match n with
      | 0 | 1 | 2 | 3 | 4 | 5 => rfl
      | 6 | 7 | 8 | _ + 9 =>
        change (if a = 0 then some (⟨0, true⟩ : Session) else none) = none
        simp [same]
    rw [empty] at h
    contradiction

private theorem atMostOneChange (n : Nat) : (stallState n).dispatch.changes.length ≤ 1 := by
  match n with
  | 0 => exact Nat.zero_le _
  | 1 | 2 | 3 | 4 | 5 | 6 | 7 | 8 | _ + 9 => exact Nat.le_refl 1

private theorem statusStays {n : Nat} (h : 1 ≤ n) :
    (stallState n).dispatch.status 0 = some .in_progress := by
  match n with
  | 0 => omega
  | 1 | 2 | 3 | 4 | 5 | 6 | 7 | 8 | _ + 9 => rfl

theorem stalledRunReports : RunningAgentEventuallyReports stalledRun := by
  intro n a i running
  have same : a = 0 := onlySession running
  subst a
  refine ⟨max n 9, Nat.le_max_left .., report, ?_⟩
  change (stallState (max n 9)).agent.reports 0 = some report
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
  obtain ⟨n, later, v, status, different⟩ := progress 1 0 .in_progress rfl (by decide) (by decide)
  have stays := statusStays (n := n) (by omega)
  change (stallState n).dispatch.status 0 = some v at status
  exact different (Option.some.inj (status.symm.trans stays))

/-- Refutes the universal progress claim even with both fairness hypotheses. -/
theorem progressFalse : ¬ (∀ run, RunningAgentEventuallyReports run →
    DispatchEventuallyPublishes run → Progress run) :=
  fun claim => stalledRunDoesNotProgress (claim stalledRun stalledRunReports stalledRunPublishes)

-- Negative control: freeze immediately after the first commit, before publication.
private def unpublishedRun : Run where
  state | 0 => s0 | _ + 1 => s1
  owner _ := .dispatch
  event | 0 => .record initialChange | _ + 1 => .idle
  valid n := by
    cases n with
    | zero => exact .record s0 initialChange
    | succ => exact .idle s1 .dispatch

theorem unpublishedChangeFailsFairness : ¬ DispatchEventuallyPublishes unpublishedRun := by
  intro fair
  obtain ⟨m, _, published⟩ := fair 1 0 (by decide)
  cases m <;> exact (by decide : ¬ 0 < 0) published

end Engine

import Engine.Authority

namespace Engine.V6

structure FleetRun where
  state : Nat → World
  owner : Nat → Part
  event : Nat → Event
  valid : ∀ n, Move (state n) (owner n) (event n) (state (n + 1))

def FleetRun.weakFair (run : FleetRun) (handles : Event → Prop) : Prop :=
  ∀ n, (∀ m ≥ n, ∃ owner event after, Move (run.state m) owner event after ∧ handles event) →
    ∃ m ≥ n, handles (run.event m)

def AttemptSettled (s : World) (id : SessionId) : Prop :=
  ∃ a, s.daemon.attempts id = some a ∧ (a.phase = .running ∨ a.phase = .ended)

def ReplayIntent (id : SessionId) : Event → Prop
  | .sendStart a | .attemptEnded a => a = id
  | _ => False

def FinishIntent (id : SessionId) : Event → Prop
  | .receiveRunning a | .attemptEnded a => a = id
  | _ => False

private theorem pendingPersists {s t : World} {p : Part} {e : Event} {id : SessionId} {a : Attempt}
    (step : Move s p e t) (before : s.daemon.attempts id = some a)
    (notSettled : ¬ AttemptSettled t id) : t.daemon.attempts id = some a := by
  cases step <;> try exact before
  case intent _ _ target _ _ _ _ fresh =>
    by_cases same : id = target
    · subst target
      rw [fresh] at before
      cases before
    · simpa [put, same] using before
  case intentWorker _ target _ _ _ _ _ _ _ _ _ _ fresh =>
    by_cases same : id = target
    · rw [same, fresh] at before
      cases before
    · simpa [put, same] using before
  case receiveRunning target old _ _ _ _ _ _ =>
    by_cases same : id = target
    · subst target
      exact (notSettled ⟨{ old with phase := .running }, by simp [put], Or.inl rfl⟩).elim
    · simpa [put, same] using before
  case endAttempt target old _ _ =>
    by_cases same : id = target
    · subst target
      exact (notSettled ⟨{ old with phase := .ended }, by simp [put], Or.inr rfl⟩).elim
    · simpa [put, same] using before

private theorem sendPersists {s t : World} {p : Part} {e : Event} {id : SessionId} {a : Attempt}
    (step : Move s p e t) (known : s.daemon.attempts id = some a)
    (sent : s.daemon.runtimeOutbox id = some a.key) : t.daemon.runtimeOutbox id = some a.key := by
  cases step <;> try exact sent
  case sendStart target old _ own _ _ _ =>
    by_cases same : id = target
    · subst target
      rw [own] at known
      have eq := Option.some.inj known
      subst a
      simp [put]
    · simpa [put, same] using sent

private theorem replayEnabled (s : World) (id : SessionId) (a : Attempt)
    (known : s.daemon.attempts id = some a) (pending : a.phase = .pending) :
    ∃ p e t, Move s p e t ∧ ReplayIntent id e := by
  cases current : s.dispatch.issues a.key.issue with
  | none => exact ⟨_, _, _, .endAttempt s id a known (by simp [pending]), rfl⟩
  | some x =>
    by_cases epoch : a.key = x.key a.key.issue
    · exact ⟨_, _, _, .sendStart s id a x known pending current epoch, rfl⟩
    · exact ⟨_, _, _, .endAttempt s id a known (by simp [pending]), rfl⟩

private theorem finishEnabled (s : World) (id : SessionId) (a : Attempt)
    (known : s.daemon.attempts id = some a) (pending : a.phase = .pending)
    (sent : s.daemon.runtimeOutbox id = some a.key) :
    ∃ p e t, Move s p e t ∧ FinishIntent id e := by
  cases current : s.dispatch.issues a.key.issue with
  | none => exact ⟨_, _, _, .endAttempt s id a known (by simp [pending]), rfl⟩
  | some x =>
    by_cases epoch : a.key = x.key a.key.issue
    · exact ⟨_, _, _, .receiveRunning s id a x known pending sent current epoch, rfl⟩
    · exact ⟨_, _, _, .endAttempt s id a known (by simp [pending]), rfl⟩

private theorem replayHasEffect {s t : World} {p : Part} {e : Event} {id : SessionId} {a : Attempt}
    (step : Move s p e t) (known : s.daemon.attempts id = some a) (replay : ReplayIntent id e) :
    t.daemon.runtimeOutbox id = some a.key ∨ AttemptSettled t id := by
  cases step <;> try simp [ReplayIntent] at replay
  case sendStart target old _ own _ _ _ =>
    subst target
    have eq := Option.some.inj (own.symm.trans known)
    subst a
    exact Or.inl (by simp [put])
  case endAttempt target old _ _ =>
    subst target
    exact Or.inr ⟨{ old with phase := .ended }, by simp [put], Or.inr rfl⟩

private theorem finishHasEffect {s t : World} {p : Part} {e : Event} {id : SessionId}
    (step : Move s p e t) (ack : FinishIntent id e) : AttemptSettled t id := by
  cases step <;> try simp [FinishIntent] at ack
  case receiveRunning target old _ _ _ _ _ _ =>
    subst target
    exact ⟨{ old with phase := .running }, by simp [put], Or.inl rfl⟩
  case endAttempt target old _ _ =>
    subst target
    exact ⟨{ old with phase := .ended }, by simp [put], Or.inr rfl⟩

/-- Pending intents survive reboot. The daemon schedules a resend (or retirement)
    and the runtime responds on that attempt (or its failure is recorded). The
    fairness hypotheses name the two enabled actions; neither assumes a receipt. -/
theorem pendingAttemptSettles (run : FleetRun) (n : Nat) (id : SessionId) (a : Attempt)
    (known : (run.state n).daemon.attempts id = some a)
    (pending : a.phase = .pending) (daemonFair : run.weakFair (ReplayIntent id))
    (runtimeFair : run.weakFair (FinishIntent id)) :
    ∃ m > n, AttemptSettled (run.state m) id := by
  apply Classical.byContradiction
  intro h
  have never (m : Nat) (later : n < m) : ¬ AttemptSettled (run.state m) id :=
    fun settled => h ⟨m, later, settled⟩
  have still {m : Nat} (later : n ≤ m) : (run.state m).daemon.attempts id = some a := by
    obtain ⟨k, rfl⟩ := Nat.exists_eq_add_of_le later
    clear later
    induction k with
    | zero => exact known
    | succ k ih => exact pendingPersists (run.valid (n + k)) ih (never _ (by omega))
  obtain ⟨m, afterBoot, replay⟩ := daemonFair n
    (fun t later => replayEnabled _ id a (still later) pending)
  have sent : (run.state (m + 1)).daemon.runtimeOutbox id = some a.key := by
    rcases replayHasEffect (run.valid m) (still afterBoot) replay with written | settled
    · exact written
    · exact (never _ (by omega) settled).elim
  have retains {t : Nat} (later : m + 1 ≤ t) : (run.state t).daemon.runtimeOutbox id = some a.key := by
    obtain ⟨k, rfl⟩ := Nat.exists_eq_add_of_le later
    clear later
    induction k with
    | zero => exact sent
    | succ k ih => exact sendPersists (run.valid (m + 1 + k)) (still (by omega)) ih
  obtain ⟨t, later, ack⟩ := runtimeFair (m + 1)
    (fun u afterSend => finishEnabled _ id a (still (by omega)) pending (retains afterSend))
  exact never _ (by omega) (finishHasEffect (run.valid t) ack)

theorem pendingAttemptSettlesAfterReboot (run : FleetRun) (n : Nat) (id : SessionId) (a : Attempt)
    (_reboot : run.event n = .reboot) (known : (run.state n).daemon.attempts id = some a)
    (pending : a.phase = .pending) (daemonFair : run.weakFair (ReplayIntent id))
    (runtimeFair : run.weakFair (FinishIntent id)) : ∃ m > n, AttemptSettled (run.state m) id :=
  pendingAttemptSettles run n id a known pending daemonFair runtimeFair

private def fixtureIssue : Issue := { row := ⟨.in_progress, true, ⟨2, 0⟩⟩ }
private def pendingAttempt : Attempt := ⟨⟨0, 0⟩, .architect, .pending⟩
private def pendingWorld : World := {
  dispatch := { issues := put (fun _ => none) 0 (some fixtureIssue) }
  daemon := { slots := [0], attempts := put (fun _ => none) 7 (some pendingAttempt) }
}
private def replayed : World := { pendingWorld with daemon := {
  pendingWorld.daemon with runtimeOutbox := put pendingWorld.daemon.runtimeOutbox 7 (some ⟨0, 0⟩) } }

/-- Presence of a single-stage receipt is not evidence of a running session.
    The mutant never resends this durable intent; the current rule does. -/
theorem pendingReceiptControls :
    Move pendingWorld .daemon .reboot pendingWorld ∧
    pendingWorld.daemon.attempts 7 ≠ none ∧
    ¬ AttemptSettled pendingWorld 7 ∧
    Move pendingWorld .daemon (.sendStart 7) replayed ∧
    ∃ next, Move replayed .daemon (.receiveRunning 7) next ∧ AttemptSettled next 7 := by
  refine ⟨.reboot pendingWorld, ?_, ?_, .sendStart pendingWorld 7 pendingAttempt fixtureIssue rfl rfl rfl rfl, ?_⟩
  · exact (by decide : some (.pending : AttemptPhase) ≠ none) ∘ congrArg (Option.map Attempt.phase)
  · rintro ⟨a, found, running | ended⟩
    · have same : pendingAttempt = a := Option.some.inj found
      subst a
      cases running
    · have same : pendingAttempt = a := Option.some.inj found
      subst a
      cases ended
  · exact ⟨_, .receiveRunning replayed 7 pendingAttempt fixtureIssue rfl rfl rfl rfl rfl,
      ⟨{ pendingAttempt with phase := .running }, rfl, Or.inl rfl⟩⟩

private def runningWorld : World := { replayed with daemon := { replayed.daemon with
  attempts := put replayed.daemon.attempts 7 (some { pendingAttempt with phase := .running })
  architectAuthority := put replayed.daemon.architectAuthority pendingAttempt.key (some 7) } }

private def endedWorld : World := { runningWorld with daemon := { runningWorld.daemon with
  attempts := put runningWorld.daemon.attempts 7 (some { pendingAttempt with phase := .ended }) } }

private def startTrace : FleetRun where
  state | 0 => pendingWorld | 1 => replayed | 2 => runningWorld | _ + 3 => endedWorld
  owner _ := .daemon
  event | 0 => .sendStart 7 | 1 => .receiveRunning 7 | 2 => .attemptEnded 7 | _ + 3 => .reboot
  valid n := by
    match n with
    | 0 => exact .sendStart pendingWorld 7 pendingAttempt fixtureIssue rfl rfl rfl rfl
    | 1 => exact .receiveRunning replayed 7 pendingAttempt fixtureIssue rfl rfl rfl rfl rfl
    | 2 =>
      exact .endAttempt runningWorld 7 { pendingAttempt with phase := .running } rfl
        (by decide : AttemptPhase.running ≠ .ended)
    | _ + 3 => exact .reboot endedWorld

private theorem endedDisablesStartHandlers {s t : World} {p : Part} {e : Event} {id : SessionId}
    {a : Attempt} (step : Move s p e t) (found : s.daemon.attempts id = some a)
    (ended : a.phase = .ended) : ¬ (ReplayIntent id e ∨ FinishIntent id e) := by
  intro handler
  cases step <;> simp [ReplayIntent, FinishIntent] at handler <;> grind

/-- A real request leaves pending state through send and runtime receipt, then
    terminates. Both scheduler hypotheses hold on this infinite execution. -/
theorem fairRecordedStartWitness : ∃ run : FleetRun, ∃ a,
    (run.state 0).daemon.attempts 7 = some a ∧ a.phase = .pending ∧
    run.weakFair (ReplayIntent 7) ∧ run.weakFair (FinishIntent 7) ∧
    run.event 0 = .sendStart 7 ∧ run.event 1 = .receiveRunning 7 ∧ AttemptSettled (run.state 2) 7 := by
  have fair (handles : Event → Prop)
      (which : ∀ e, handles e → ReplayIntent 7 e ∨ FinishIntent 7 e) : startTrace.weakFair handles := by
    intro n always
    obtain ⟨p, event, t, step, selected⟩ := always (n + 3) (by omega)
    have found : (startTrace.state (n + 3)).daemon.attempts 7 =
        some { pendingAttempt with phase := .ended } := rfl
    have impossible := endedDisablesStartHandlers step found rfl
    exact (impossible (which event selected)).elim
  exact ⟨startTrace, pendingAttempt, rfl, rfl, fair _ (fun _ => Or.inl),
    fair _ (fun _ => Or.inr), rfl, rfl, ⟨_, rfl, Or.inl rfl⟩⟩

end Engine.V6

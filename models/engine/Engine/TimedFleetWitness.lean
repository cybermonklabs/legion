import Engine.TimedFleet

namespace Engine.V7.TimedFleet

open Engine.V6

private def root : EscalationKey := ⟨0, 0⟩

private def recordArchitect (s : Fleet.State) (id : SessionId) : Fleet.State := { s with
  engine := { s.engine with world := { s.engine.world with daemon := { s.engine.world.daemon with
    attempts := put s.engine.world.daemon.attempts id (some ⟨root, .architect, .pending⟩) } } } }

private theorem recordArchitectStep (s : Fleet.State) (id now : Nat)
    (wanted : s.admission.wanted root) (slot : root.issue ∈ s.engine.world.daemon.slots)
    (openRelease : s.startsOpen) (unused : s.engine.world.daemon.attempts id = none)
    (due : ((s.engine.retries root).getD {}).nextAt ≤ now) :
    Fleet.Step s .daemon (.engine (.retryArchitect root id)) (recordArchitect s id) := by
  obtain ⟨x, r, held, same, found, epoch, active, noWait, grant⟩ := wanted
  exact .engine _ _ _ _ (.retryArchitect _ root id x now found epoch.symm active slot unused noWait due)
    trivial ⟨openRelease, r, held, same, grant⟩

/-- An admitted issue starts, times out on the durable clock despite no runtime
    response, and starts exactly one new architect after the backoff. -/
theorem timeoutAndUniqueReplacementTrace : ∃ fresh staged expired failed later replacement : State,
    Fleet.Reachable fresh.fleet ∧ Step fresh .daemon (.start root 8) staged ∧
    Step staged .daemon .tick expired ∧ Step expired .daemon (.timeout 8) failed ∧
    failed.fleet.engine.failures 8 = some .firstTurnTimedOut ∧
    (∀ t, ¬ Step failed .daemon (.start root 9) t) ∧
    Step failed .daemon .tick later ∧ Step later .daemon (.start root 9) replacement ∧
    (∀ id a, replacement.fleet.engine.world.daemon.attempts id = some a →
      a.phase = .pending → id = 9) ∧
    (∀ id t, ¬ Step replacement .daemon (.start root id) t) := by
  obtain ⟨base, reachable, wanted, openRelease, empty, backoffs⟩ := Fleet.reachableGrantWithoutAttempt
  have slot : root.issue ∈ base.engine.world.daemon.slots := by
    rw [Fleet.reachableSlotsAgree reachable]
    obtain ⟨_, r, held, same, _⟩ := wanted
    exact List.mem_map.mpr ⟨r, held, congrArg EscalationKey.issue same⟩
  let fresh : State := { fleet := base }
  let clock : StartClock := ⟨root, .architect, 1⟩
  let staged : State := { fresh with fleet := recordArchitect base 8, starts := put fresh.starts 8 (some clock) }
  let expired : State := { staged with now := 1 }
  let failed : State := { expired with
    fleet := expired.afterFailure 8 clock .firstTurnTimedOut
    results := put expired.results 8 (some (.timedOut 1)) }
  let later := { failed with now := 2 }
  let replacement : State := { later with
    fleet := recordArchitect later.fleet 9
    starts := put later.starts 9 (some ⟨root, .architect, 3⟩) }
  have beforeDue : ((base.engine.retries root).getD {}).nextAt ≤ 0 := by simp [backoffs]
  have freshAttempt : ¬ LiveOrReplacing base.engine.world root := by
    rintro ⟨_, _, impossible, _⟩
    rw [empty] at impossible
    cases impossible
  have first : Step fresh .daemon (.start root 8) staged :=
    .start fresh root 8 _ (recordArchitectStep base 8 0 wanted slot openRelease (by simp [empty]) beforeDue)
      beforeDue freshAttempt rfl rfl
  have pending : expired.pending 8 clock := ⟨rfl, rfl, rfl⟩
  have retryNotDue : ((failed.fleet.engine.retries root).getD {}).nextAt = 2 := by
    simp [failed, expired, staged, fresh, State.afterFailure, recordArchitect, put, clock, Retry.failed, backoffs]
  have attempts (id : Nat) : failed.fleet.engine.world.daemon.attempts id =
      if id = 8 then some ⟨root, .architect, .ended⟩ else none := by
    by_cases eq : id = 8 <;>
      simp [failed, expired, staged, fresh, State.afterFailure, recordArchitect, put, clock, empty, eq]
  have noBeforeRetry : ¬ LiveOrReplacing later.fleet.engine.world root := by
    rintro ⟨id, a, found, _, _, live⟩
    change failed.fleet.engine.world.daemon.attempts id = some a at found
    rw [attempts] at found
    split at found
    · have same := Option.some.inj found
      subst a
      rcases live with running | pending
      · cases running
      · cases pending
    · cases found
  have second : Step later .daemon (.start root 9) replacement := by
    have due : ((later.fleet.engine.retries root).getD {}).nextAt ≤ later.now := by
      change ((failed.fleet.engine.retries root).getD {}).nextAt ≤ 2
      rw [retryNotDue]
      exact Nat.le_refl _
    exact .start later root 9 _ (recordArchitectStep later.fleet 9 2 wanted slot openRelease
      (by exact attempts 9) due) due noBeforeRetry rfl rfl
  refine ⟨fresh, staged, expired, failed, later, replacement, reachable, first, .tick staged,
    .timeout expired 8 clock pending (by decide : 1 ≤ 1), rfl, ?_, .tick failed, second, ?_, ?_⟩
  · intro t move
    cases move
    have guard : ((failed.fleet.engine.retries root).getD {}).nextAt ≤ failed.now := by assumption
    rw [retryNotDue] at guard
    exact (by decide : ¬ 2 ≤ 1) guard
  · intro id a found live
    apply Classical.byContradiction
    intro different
    have prior : failed.fleet.engine.world.daemon.attempts id = some a := by
      simpa [replacement, later, recordArchitect, put, different] using found
    rw [attempts] at prior
    split at prior
    · have same := Option.some.inj prior
      subst a
      cases live
    · cases prior
  · intro id t move
    cases move
    have unique : ¬ LiveOrReplacing replacement.fleet.engine.world root := by assumption
    exact unique ⟨9, ⟨root, .architect, .pending⟩, rfl, rfl, rfl, Or.inr rfl⟩

private def releaseStarted : Fleet.State := { engine := { world := {}, capacity := 1 }, release := .active 1 }
private def releaseTrace : Run where
  state n := { fleet := releaseStarted, now := n, releaseActor := some (.operator 5) }
  owner _ := .daemon
  event _ := .tick
  valid n := .tick { fleet := releaseStarted, now := n, releaseActor := some (.operator 5) }

theorem activeReleaseDoesNotEndOnDaemonTicks :
    (∀ n, (releaseTrace.state n).delegatedReleaseWait) ∧ ¬ releaseTrace.releaseEventuallyEnds := by
  refine ⟨fun _ => ⟨1, .operator 5, rfl, rfl⟩, ?_⟩
  intro ends
  obtain ⟨_, _, impossible⟩ := ends 0 1 rfl
  cases impossible

theorem releaseCanPauseOnlyAfterOwedStartsAreSent {s t : State} {last episode : Nat}
    (rule : s.drainReleaseStarts = true) (hasReleased : 0 < last)
    (openRelease : s.fleet.release = .ready last) (owed : s.unsentStartOwed) :
    ¬ Step s .daemon (.beginRelease episode) t := by
  intro step
  cases step
  have guard : s.canPauseForRelease := by assumption
  rcases guard with disabled | first | discharged
  · rw [rule] at disabled
    cases disabled
  · have impossible := Fleet.Release.ready.inj (openRelease.symm.trans first)
    omega
  · exact discharged owed

theorem daemonCanPauseAfterDraining (s : State) (last episode : Nat) (actor : ReleaseActor)
    (openRelease : s.fleet.release = .ready last) (newer : last < episode) (drained : ¬ s.unsentStartOwed) :
    ∃ t, Step s .daemon (.beginRelease episode) t :=
  ⟨_, .beginRelease _ _ actor _ (Or.inr (Or.inr drained)) (.releaseBegan _ last episode openRelease newer)⟩

private def alternating (base : Fleet.State) : Run where
  state n := {
    fleet := { base with
      release := if n % 2 = 0 then Fleet.Release.ready (n / 2) else Fleet.Release.active (n / 2 + 1) }
    drainReleaseStarts := false
    releaseActor := if n % 2 = 0 then none else some (.operator 5) }
  owner _ := .daemon
  event n := if n % 2 = 0 then Event.beginRelease (n / 2 + 1) else Event.finishRelease (n / 2 + 1)
  valid n := by
    by_cases even : n % 2 = 0
    · have flip : ¬ (n + 1) % 2 = 0 := by omega
      have div : (n + 1) / 2 = n / 2 := by omega
      simp only [even, flip, div, ite_true, ite_false]
      exact .beginRelease _ _ (.operator 5) _ (Or.inl rfl)
        (.releaseBegan _ (n / 2) (n / 2 + 1) rfl (Nat.lt_succ_self _))
    · have flip : (n + 1) % 2 = 0 := by omega
      have div : (n + 1) / 2 = n / 2 + 1 := by omega
      simp only [even, flip, div, ite_true, ite_false]
      exact .finishRelease _ _ (.operator 5) _ rfl (.releaseFinished _ _ rfl)

private theorem activeCannotRecordStart {s t : State} {id episode : Nat}
    (active : s.fleet.release = .active episode) : ¬ Step s .daemon (.start root id) t := by
  intro step
  cases step
  have core : ∃ next, Fleet.Step s.fleet .daemon (.engine (.retryArchitect root id)) next :=
    ⟨_, by assumption⟩
  obtain ⟨_, move⟩ := core
  cases move
  obtain ⟨⟨last, openRelease⟩, _⟩ := (by assumption : s.fleet.engineGate (.retryArchitect root id))
  rw [active] at openRelease
  cases openRelease

/-- Every episode ends, and the owed start is enabled at arbitrarily late
    gaps, but weak start fairness alone permits always skipping those gaps. -/
theorem backToBackReleasesDefeatWeakStartFairness : ∃ run : Run,
    run.releaseEventuallyEnds ∧ run.weakStartFair (.recordIntent root) ∧
    (∀ n, ∃ m ≥ n, (StartHandler.recordIntent root).enabled (run.state m)) ∧
    ¬ run.daemonStartStrongFair (.recordIntent root) := by
  obtain ⟨base, reached, wanted, _, empty, backoffs⟩ := Fleet.reachableGrantWithoutAttempt
  let run := alternating base
  have gaps (n : Nat) : ∃ m ≥ n, (StartHandler.recordIntent root).enabled (run.state m) := by
    let m := 2 * n
    have even : m % 2 = 0 := by dsimp [m]; omega
    have snap : (run.state m).fleet = { base with release := .ready (m / 2) } := by
      simp [run, alternating, even]
    have since : (run.state m).fleet.admission.wanted root := by rw [snap]; exact wanted
    have slot : root.issue ∈ (run.state m).fleet.engine.world.daemon.slots := by
      rw [snap]
      change root.issue ∈ base.engine.world.daemon.slots
      rw [Fleet.reachableSlotsAgree reached]
      obtain ⟨_, r, held, same, _⟩ := wanted
      exact List.mem_map.mpr ⟨r, held, congrArg EscalationKey.issue same⟩
    have unused : (run.state m).fleet.engine.world.daemon.attempts 8 = none := by rw [snap]; exact congrFun empty 8
    have unique : ¬ LiveOrReplacing (run.state m).fleet.engine.world root := by
      rw [snap]
      rintro ⟨_, _, found, _⟩
      cases ((congrFun empty _).symm.trans found)
    have due : (((run.state m).fleet.engine.retries root).getD {}).nextAt ≤ (run.state m).now := by
      rw [snap]
      simp [backoffs]
    have openRelease : (run.state m).fleet.startsOpen := ⟨m / 2, by simp [snap]⟩
    exact ⟨m, by dsimp [m]; omega, .start root 8, _, .start _ _ _ _
      (recordArchitectStep _ _ _ since slot openRelease unused due) due unique rfl rfl, rfl⟩
  refine ⟨run, ?_, ?_, gaps, ?_⟩
  · intro n episode active
    by_cases even : n % 2 = 0
    · simp [run, alternating, even] at active
    · have same : n / 2 + 1 = episode := Fleet.Release.active.inj (by simpa [run, alternating, even] using active)
      exact ⟨n, Nat.le_refl _, by simp [run, alternating, even, same]⟩
  · intro n always
    let m := 2 * n + 1
    have odd : ¬ m % 2 = 0 := by dsimp [m]; omega
    have active : (run.state m).fleet.release = .active (m / 2 + 1) := by simp [run, alternating, odd]
    obtain ⟨e, t, move, selected⟩ := always m (by dsimp [m]; omega)
    cases e <;> simp_all [StartHandler.handles]
    case start k id => exact (activeCannotRecordStart active move).elim
  · intro fair
    obtain ⟨m, _, acted⟩ := fair 0 (fun n _ => gaps n)
    by_cases even : m % 2 = 0 <;> simp [run, alternating, even, StartHandler.handles] at acted

end Engine.V7.TimedFleet

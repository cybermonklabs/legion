import Engine.Proofs.R9Wake.WakeTail
import Engine.Proofs.R9Wake.WakeTimedQuiet
import Engine.Proofs.R9Wake.WakeReplayScope

namespace Engine.V7.Contracts.Proofs.R9.WakeFair

open Engine.V6 TimedFleet WakeTail WakeCycle WakeBody WakeTimedQuiet
open FairContinuation (NativeNeed SenderNeed temporalOfServices)

private abbrev key := WakeFirstDrain.key

private theorem onlyGapTimed {s t : RuleRunner.State} {part e label}
    (tracked : s.gap ≠ none) (step : RuleRunner.Step Original s part e t)
    (captured : timedEvent e = some label) (relevant : DaemonTimed label ∨ DispatchTimed label) :
    ∃ next, TimedFleet.Step s.fleet part label next := by
  cases step
  all_goals try exact (tracked (by assumption)).elim
  all_goals try cases captured
  case gap =>
    cases ‹GapControls.Step _ _ _ _ _› <;> try cases captured
    exact ⟨_, by assumption⟩
  case duties =>
    cases ‹NativeDuties.Event› <;> try cases captured <;> simp_all [timedEvent,
      NativeDuties.Event.timedEvent, DaemonTimed, DispatchTimed, DaemonHandler, DispatchHandler]
    all_goals cases ‹NativeDuties.Duty› <;> simp_all [timedEvent, NativeDuties.Event.timedEvent,
      DaemonTimed, DispatchTimed, DaemonHandler, DispatchHandler]
  case dutyInput =>
    cases ‹NativeDuties.Duty› <;> cases captured <;> simp_all [DaemonTimed, DispatchTimed, DaemonHandler, DispatchHandler]
  case acceptReady => simp_all [DaemonTimed, DispatchTimed, DaemonHandler, DispatchHandler]
  case recoverReady => simp_all [DaemonTimed, DispatchTimed, DaemonHandler, DispatchHandler]
  case eligibility => simp_all [DaemonTimed, DispatchTimed, DaemonHandler, DispatchHandler,
    RuleRunner.EligibilityVerdict.event]

private theorem noDaemonTimed {merge clock epoch phase s t e label}
    (f : Frame merge s clock epoch phase) (tracked : ∃ c, s.gap = some c)
    (disjoint : (∃ c, s.gap = some c ∧ c.connected = false) ∨ ∃ ep, DutyDrainAt s 0 ep)
    (move : RuleRunner.Step Original s .daemon e t) (captured : timedEvent e = some label)
    (relevant : DaemonTimed label) : False := by
  obtain ⟨c, link⟩ := tracked
  have tracking : s.gap ≠ none := by rw [link]; intro bad; cases bad
  obtain ⟨next, actual⟩ := onlyGapTimed tracking move captured (Or.inl relevant)
  rw [f.fleet] at actual
  rcases daemonTimedOnlyWake actual relevant with rfl | ⟨id, rfl⟩
  · exact disconnectedOrDrainingRejectsWake s {} f.limits key 2 (bodyWait f.fleet).1 disjoint e t captured move
  · have blocked : c.connected = false ∨ ∃ ep, DutyDrainAt s 0 ep := by
      rcases disjoint with ⟨other, known, offline⟩ | draining
      · have same := Option.some.inj (link.symm.trans known)
        exact Or.inl (same.symm ▸ offline)
      · exact Or.inr draining
    exact disconnectedOrDrainingRejectsStart s {} f.limits key c link blocked e t id captured move

private theorem noDispatch {merge clock epoch phase s t e label}
    (f : Frame merge s clock epoch phase) (tracked : ∃ c, s.gap = some c)
    (move : RuleRunner.Step Original s .dispatch e t) (captured : timedEvent e = some label)
    (relevant : DispatchTimed label) : False := by
  obtain ⟨c, link⟩ := tracked
  have tracking : s.gap ≠ none := by rw [link]; intro bad; cases bad
  obtain ⟨next, actual⟩ := onlyGapTimed tracking move captured (Or.inr relevant)
  rw [f.fleet] at actual
  exact noDispatchTimed actual relevant

private theorem noPendingAt {merge clock epoch phase s} (f : Frame merge s clock epoch phase)
    (id : Nat) (ticket : StartClock) (pending : s.fleet.pending id ticket) : False := by
  rw [f.fleet] at pending
  exact noPending merge clock epoch id ticket pending

private theorem noRunningAt {merge clock epoch phase s} (f : Frame merge s clock epoch phase)
    (id : Nat) (esc : EscalationKey) (role : Role)
    (found : (world s).daemon.attempts id = some ⟨esc, role, .running⟩) : False := by
  change (NativeDrain.world s.fleet).daemon.attempts id = _ at found
  rw [f.fleet] at found
  exact noRunning merge clock epoch id esc role found

private theorem noRequestAt {merge clock epoch phase s t p event}
    (f : Frame merge s clock epoch phase) (move : RuleRunner.Step Original s p (.request event) t) : False := by
  cases move
  exact missing f.request (by assumption)

private theorem noWorkerClockAt {merge clock epoch phase s t event}
    (f : Frame merge s clock epoch phase)
    (move : RuleRunner.Step Original s .daemon (.workerClock event) t) : False := by
  cases move
  cases ‹NativeWorker.Step _ _ _ _ _ .daemon _ _ _› <;>
    exact noRunningAt f _ _ .worker (by assumption)

private theorem noNativeOther {merge clock epoch phase s t part emits}
    (f : Frame merge s clock epoch phase) (tracked : ∃ c, s.gap = some c)
    (disjoint : (∃ c, s.gap = some c ∧ c.connected = false) ∨ ∃ ep, DutyDrainAt s 0 ep)
    {selects} (needed : NativeNeed part selects) (selection : selects emits)
    (move : RuleRunner.Step Original s part emits t) :
    ∃ mark, part = .daemon ∧ emits = .gap (.reconnect mark) := by
  cases needed with
  | daemonTimed event admitted => exact (noDaemonTimed f tracked disjoint move selection (Or.inl admitted)).elim
  | dispatchTimed event admitted => exact (noDispatch f tracked move selection (Or.inl admitted)).elim
  | start esc =>
    obtain ⟨id, captured⟩ := selection
    exact (noDaemonTimed f tracked disjoint move captured (Or.inr (Or.inl ⟨_, _, rfl⟩))).elim
  | enqueue d =>
    obtain ⟨id, captured⟩ := selection
    exact (noDaemonTimed f tracked disjoint move captured (Or.inr (Or.inr ⟨_, _, rfl⟩))).elim
  | commitAsk id => exact (noDispatch f tracked move selection (Or.inr ⟨_, rfl⟩)).elim
  | reconnect => obtain ⟨mark, selected⟩ := selection; exact ⟨mark, rfl, selected⟩
  | endObsolete id =>
    change emits = .gap (.endObsolete id) at selection
    subst emits
    cases move
    cases ‹GapControls.Step _ _ _ _ _›
    expose_names
    obtain ⟨a, _, _, found, _, running, _, _⟩ := older
    change (NativeDrain.world s.fleet).daemon.attempts id = some a at found
    rw [f.fleet] at found
    exact (by have ended := ended merge clock epoch id a found; rw [ended] at running; cases running)
  | retry id =>
    change emits = .request (.retry id) at selection
    subst emits
    exact (noRequestAt f move).elim
  | receive id =>
    change emits = .request (.receive id) at selection
    subst emits
    exact (noRequestAt f move).elim
  | publishReply id =>
    change emits = .request (.publish id) at selection
    subst emits
    exact (noRequestAt f move).elim
  | expire id =>
    change emits = .queueExpired id at selection
    subst emits; cases move
    exact (noPendingAt f id _ (by assumption)).elim
  | workerDue id since =>
    change emits = .workerClock (.due id since) at selection
    subst emits
    exact (noWorkerClockAt f move).elim
  | workerExhaust id =>
    change emits = .workerClock (.exhaust id) at selection
    subst emits
    exact (noWorkerClockAt f move).elim
  | silent owed attempt =>
    change emits = .replaceSilent owed attempt at selection
    subst emits; cases move
    obtain ⟨esc, ready⟩ : ∃ esc, (world s).currentArchitect esc attempt := ⟨_, by assumption⟩
    exact (noRunningAt f attempt esc .architect ready.2).elim
  | cancel issue id =>
    change emits = .drain (.cancelStart issue id) at selection
    subst emits; cases move
    cases ‹NativeDrain.Step _ _ _ _ _ _›
    exact (noPendingAt f id _ (by assumption)).elim
  | authorizeCancel issue id =>
    change emits = .drain (.authorizeStartCancellation issue id) at selection
    subst emits; cases move
    cases ‹NativeDrain.Step _ _ _ _ _ _›
    exact (noPendingAt f id _ (by assumption)).elim
  | retire id =>
    change emits = .retireOlder id at selection
    subst emits; cases move
    expose_names
    change (NativeDrain.world s.fleet).daemon.attempts id = some attempt at found
    rw [f.fleet] at found
    exact (live (ended merge clock epoch id attempt found)).elim
  | recoverReady id =>
    change emits = .recoverReady id at selection
    subst emits
    cases move
    exact (missing (by rw [f.saved]; rfl) (by assumption)).elim
  | retireReady id =>
    change emits = .retireReady id at selection
    subst emits
    cases move
    exact (missing (by rw [f.saved]; rfl) (by assumption)).elim
  | workerSource attempt since =>
    obtain ⟨owed, rfl⟩ := selection
    cases move
    cases ‹WorkerDueSource.Step _ _ _ _ _ _ _›
    exact (noRunningAt f attempt _ .worker (by assumption)).elim
  | session attempt seq =>
    obtain ⟨owed, rfl⟩ := selection
    cases move
    cases ‹NativeDuties.Step _ _ _ _ _ _ _ _›
    expose_names
    exact (missing (by rw [f.duties]; rfl) failure).elim
  | finalized delivery result =>
    obtain ⟨owed, rfl⟩ := selection
    cases move
    all_goals try contradiction
    cases ‹NativeDuties.Step _ _ _ _ _ _ _ _›
    cases ‹NativeFinalization.Step _ _ _ _ _ _›
    expose_names
    exact (missing (by rw [f.finalization]; rfl) outcome).elim
  | publishFinal delivery result =>
    change emits = .finalization (.publish delivery result) at selection
    subst emits; cases move
    cases ‹NativeFinalization.StepWith _ _ _ _ _ _ _›
    expose_names
    exact (missing (by rw [f.finalization]; rfl) recorded).elim
  | drainBoot issue =>
    change emits = .drain (.boot issue) at selection
    subst emits; cases move
    cases ‹NativeDrain.Step _ _ _ _ _ _›
    have process : (s.native.drain.ledger s.fleet issue).process = .crashed := by assumption
    by_cases root : issue = 0
    · subst issue
      have healthy := congrArg NativeDrain.Control.process (frameControl f)
      change (s.native.drain.ledger s.fleet 0).toControl.process = .crashed at process
      rw [healthy] at process
      cases process
    · change (s.native.drain.ledger s.fleet issue).toControl.process = .crashed at process
      simp [NativeDrain.State.ledger, f.control, put, root, f.fleet,
        otherIssueAbsent merge clock epoch issue root] at process
  | attachedBoot =>
    change emits = .mode .boot at selection
    subst emits; cases move
    exact (missing f.unattached (by assumption)).elim
  | choice esc =>
    obtain ⟨owed, rfl⟩ := selection
    cases move
    have idle : NativeChoice.idleScope s.fleet esc := by assumption
    obtain ⟨x, found, keyMatches, _⟩ := idle.1
    have root : esc.issue = 0 := by
      by_cases same : esc.issue = 0
      · exact same
      · have absent : (NativeDrain.world s.fleet).dispatch.issues esc.issue = none := by
          rw [f.fleet]; exact otherIssueAbsent merge clock epoch esc.issue same
        exact (missing absent found).elim
    change (NativeDrain.world s.fleet).dispatch.issues esc.issue = _ at found
    rw [f.fleet, root, bodyRow] at found
    cases found
    have exactKey : esc = key := by rw [keyMatches, root]; rfl
    subst esc
    obtain ⟨ask, committed, belongs, _, wait, _, _⟩ := (bodyWait f.fleet).1
    exact ((idle.2.2.1 2 ask wait committed) belongs).elim

private theorem reconnectSelector {p selects} (need : NativeNeed p selects) (mark : Nat)
    (selected : selects (.gap (.reconnect mark))) :
    p = .daemon ∧ selects = (fun input => ∃ watermark, input = .gap (.reconnect watermark)) := by
  cases need <;> simp_all [timedEvent, RuleRunner.Event.capturedFleet]

private theorem nativeServices (merge : OpaqueMerge.State) {p selects} (need : NativeNeed p selects) :
    Services (tail merge) p selects := by
  by_cases replays : p = .daemon ∧ selects = (fun input => ∃ mark, input = .gap (.reconnect mark))
  · obtain ⟨rfl, rfl⟩ := replays
    exact replaysRecur merge
  · intro n recurrent
    obtain ⟨m, _, e, t, selected, move, _⟩ := recurrent n (Nat.le_refl n)
    have plain : RuleRunner.Step Original ((tail merge).state m) p e t := by simpa [Runner.policy] using move
    obtain ⟨mark, _, isReconnect⟩ := noNativeOther (tailFrame merge m) (tailTracked merge m)
      (tailDisjoint merge m) need selected plain
    exact (replays (reconnectSelector need mark (isReconnect ▸ selected))).elim

private theorem tailSender (merge : OpaqueMerge.State) {p action} (need : SenderNeed p action) :
    SenderService (tail merge) p action := by
  intro n recurrent
  obtain ⟨m, _, next, step, urgent⟩ := recurrent n (Nat.le_refl n)
  obtain ⟨receipt, empty⟩ := WakeFirstDrain.receivedOnlyGrant merge
  apply (settledGrantDisablesSenderService ((tail merge).state m) (WakeFirstDrain.initialMail merge) 3
    ?_ receipt empty need ⟨next, step, by simpa [Runner.policy] using urgent⟩).elim
  intro req recorded
  have f := (tailFrame merge m).fleet
  cases req with
  | grant id =>
    by_cases same : id = 3
    · subst id; rfl
    · exfalso
      change ((tail merge).state m).fleet.fleet.grants id ≠ none at recorded
      apply recorded
      rw [f]
      change put (fun _ => none) 3 (some _) id = none
      simp [put, same]
  | work id => exact (recorded (by change ((tail merge).state m).fleet.fleet.workRequests id = none; rw [f]; rfl)).elim
  | terminal id => exact (recorded (by change ((tail merge).state m).fleet.fleet.finalRequests id = none; rw [f]; rfl)).elim
  | parent key => exact (recorded (by change ((tail merge).state m).fleet.fleet.engine.pending key = none; rw [f]; rfl)).elim

private theorem tailDuty (merge : OpaqueMerge.State) (d : DutyId) (attempt : Nat) : DutyService (tail merge) d attempt := by
  intro n recurrent
  obtain ⟨m, _, ⟨next, fleet, finalization, step, _, _⟩, _⟩ := recurrent n (Nat.le_refl n)
  obtain ⟨_, _, key, _, _, architect, _, _, rfl, _⟩ := step.deliveryExactly
  have attemptFound := architect.2
  rw [NativeDuties.deliver_current] at attemptFound
  exact (noRunningAt (tailFrame merge m) attempt key .architect attemptFound).elim

theorem tailTemporal (merge : OpaqueMerge.State) : Temporal (tail merge) := by
  have attached (n : Nat) : ((tail merge).state n).modeIssue = none := (tailFrame merge n).unattached
  refine temporalOfServices (nativeServices merge) ?_ (tailSender merge) (tailDuty merge)
    (fun n => (attached n).trans (attached 0).symm) (tailClock merge) ?_
  · apply advancingDrainEpochsCoverScopedServices (tail merge) attached (tailEpochs merge)
    intro n obligation
    change (NativeDrain.world ((tail merge).state n).fleet).agents.decisions obligation = none
    rw [(tailFrame merge n).fleet] <;> rfl
  · intro n episode release
    change ((tail merge).state n).fleet.fleet.release = _ at release
    rw [(tailFrame merge n).fleet] at release
    cases release

#print axioms tailTemporal

end Engine.V7.Contracts.Proofs.R9.WakeFair

import Engine.Proofs.R12_20.ProductiveQuietDaemonTables
import Engine.Proofs.R12_20.ProductiveQuietDaemonDuty

namespace Engine.V7.Proofs.R12_20.Productive

open Engine.V6 Contracts TimedFleet R12b DaemonTables

private def DaemonOffer (faulty : Bool) (c p : Nat) (e : RuleRunner.Event) : Prop :=
  (faulty = true ∧ e = .fleet enqueueLabel) ∨
  (p = 1 ∧ ∃ q, e = .fleet (.base (.work (.enqueue q (commitDuty c))))) ∨
  (3 ≤ p ∧ p ≤ 5 ∧ e = .fleet (workerLabel c)) ∨
  (p = 6 ∧ e = .fleet (sendLabel c))

private theorem noRelease {faulty c p r} (held : r ∈ (fleetAt faulty c p).fleet.occupied)
    (reason : (∃ why, (fleetAt faulty c p).fleet.grantReplies r.id = some (.refused why)) ∨
      ∃ row, (fleetAt faulty c p).fleet.engine.world.dispatch.issues r.key.issue = some row ∧
        (row.key r.key.issue ≠ r.key ∨ row.row.status = .done ∨ row.row.status = .backlog ∨
          row.row.status = .icebox ∨ row.row.status = .triage)) : False := by
  rcases memberSlot held with rfl | rfl <;>
    rcases reason with ⟨_, denied⟩ | ⟨row, found, ended⟩
  all_goals first | cases denied | skip
  all_goals have same : activeIssue = row := Option.some.inj found
  all_goals subst row
  all_goals rcases ended with stale | done | stopped | suspended | triage
  all_goals first | exact stale rfl | cases done | cases stopped | cases suspended | cases triage

private theorem classifyEnqueue {faulty c p key next}
    (step : V7.Step (fleetAt faulty c p).fleet.engine .daemon (.enqueue key) next) :
    faulty = true ∧ key = duty := by
  cases step
  case overdueChild =>
    expose_names
    have same := onlyChildDuty (faulty := faulty) (c := c) (p := p) cause current episode
    subst key
    cases faulty
    · cases new
    · exact ⟨rfl, rfl⟩
  case reportRepeatedFailure =>
    expose_names
    cases recorded

private theorem classifyWorkEnqueue {faulty c p q d next}
    (step : WorkStep (fleetAt faulty c p).fleet.work .daemon (.enqueue q d) next) :
    p = 1 ∧ d = commitDuty c := by
  cases step
  expose_names
  cases d with
  | deliver id =>
    obtain ⟨_, _, received, _⟩ := ready
    cases received
  | commit id authored =>
    obtain ⟨record, _, _, found, _, _, known, _, openAct, _⟩ := ready
    change obligationsAt c p id = some record at found
    change decidedAt c p id = none at openAct
    change decisionsAt c p id = some authored at known
    rcases openObligation found openAct with ⟨rfl, _, _⟩ | ⟨rfl, late, _⟩
    · have one : 1 ≤ p := by
        by_cases h : 1 ≤ p
        · exact h
        · simp [decisionsAt, decisionsBase, h, owed] at known
      have same : authored = decision c := (Option.some.inj (by simpa [decisionsAt, one, put] using known : some (decision c) = some authored)).symm
      subst authored
      have two : ¬ 2 ≤ p := by
        intro h
        apply unique (transport c)
        change requestsAt c p (transport c) = some (commitDuty c)
        simp [requestsAt, h, put]
      exact ⟨by omega, rfl⟩
    · have one : 1 ≤ p := by omega
      have distinct : owed (c + 1) ≠ owed c := by unfold owed; omega
      have beyond : ¬ owed (c + 1) < 20 + c := by unfold owed; omega
      simp [decisionsAt, decisionsBase, one, put, distinct, beyond] at known

private theorem noNativeNudge {m faulty c p id t}
    (shape : NativeShape faulty c p (nativeAt (forkEnd m faulty).native faulty c p))
    (edge : TimedFleet.Step (fleetAt faulty c p) .daemon (.base (.engine (.engine (.nudgeArchitect id)))) t)
    (native : (rulesOf faulty).permitsNativeFleet (tailState m faulty c p)
      (.base (.engine (.engine (.nudgeArchitect id)))) t) : False := by
  unfold RuleRunner.Rules.permitsNativeFleet at native
  rw [show (tailState m faulty c p).native.limits = some {} from shape.limits] at native
  have stamp : (NativeDrain.world t).daemon.nudged id = some (nowAt c p) := native.2.2.1
  cases edge
  cases ‹Fleet.Step _ _ _ _›
  cases ‹V7.Step _ _ _ _›
  cases ‹Move _ _ _ _›
  expose_names
  have atNow : now = nowAt c p := by
    change put (fun _ => (none : Option Nat)) id (some now) id = some (nowAt c p) at stamp
    simpa [put] using stamp
  exact noNudgeDue recorded openAct (atNow ▸ due)

private theorem freshSendPosition {m faulty c p id t}
    (shape : NativeShape faulty c p (nativeAt (forkEnd m faulty).native faulty c p))
    (edge : TimedFleet.Step (fleetAt faulty c p) .daemon (.send id) t)
    (drain : (rulesOf faulty).permitsDrainFleet (tailState m faulty c p) (.send id) t) :
    p = 6 ∧ id = worker c := by
  unfold RuleRunner.Rules.permitsDrainFleet at drain
  rw [show (tailState m faulty c p).native.limits = some {} from shape.limits] at drain
  have receipts := (show (tailState m faulty c p).native.drain.permitsFleet
    (fleetAt faulty c p) (.send id) t (rulesOf faulty).mode from drain).2.2
  cases edge
  expose_names
  obtain ⟨rfl, six, before, rfl⟩ := pendingWorkerOnly pending
  have oldReceipt (late : 7 ≤ p) : False := by
    cases move
    cases ‹V7.Step _ _ _ _›
    cases ‹Move _ _ _ _›
    expose_names
    have found : (NativeDrain.world (fleetAt faulty c p)).daemon.attempts (worker c) =
        some ⟨(workerTicket c).key, (workerTicket c).role, .pending⟩ := pending.2.2
    have actual := Option.some.inj (intent.symm.trans found)
    subst a
    have receipt := (receipts 2 (.start, worker c) (by
      change (decide (worker c = worker c ∧
          put (sentAt c p) (worker c) (some ()) (worker c) = some ()) &&
        (attemptsAt c p (worker c)).any (fun attempt =>
          decide (attempt.key.issue = 2 ∧
            put (outboxAt c p) (worker c) (some holderKey) (worker c) = some attempt.key))) = true
      have pendingNow : attemptsAt c p (worker c) = some pendingWorker := pending.2.2
      rw [pendingNow]
      simp [Option.any, put, pendingWorker, holderKey])).1
    have effect : ((tailState m faulty c p).native.drain.rows 2).effects (.start, worker c) = some (startStamp c) := by
      exact (shape.startEffect c).trans (by simp [six])
    obtain ⟨_, _, _, missing, _, _⟩ := receipt _ effect
    have seen : ((tailState m faulty c p).native.drain.rows 2).receipts (.start, worker c) = some 0 :=
      (shape.startReceipt c).trans (by simp [late])
    cases missing.symm.trans seen
  refine ⟨?_, rfl⟩
  have early : p < 7 := Nat.lt_of_not_ge oldReceipt
  omega

private def daemonBaseSelected (action : Fleet.Action) : Prop :=
  DaemonHandler (.base action) ∨ ∃ q d, action = .work (.enqueue q d)

private def daemonTimedSelected : TimedFleet.Event → Prop
  | .start .. => True
  | .base action => daemonBaseSelected action
  | event => DaemonHandler event

private theorem daemonBaseOffer {m faulty c p action next}
    (shape : NativeShape faulty c p (nativeAt (forkEnd m faulty).native faulty c p))
    (step : Fleet.Step (fleetAt faulty c p).fleet .daemon action next)
    (guard : (fleetAt faulty c p).baseGuard action)
    (native : (rulesOf faulty).permitsNativeFleet (tailState m faulty c p) (.base action)
      ((fleetAt faulty c p).afterBase action next))
    (selected : daemonBaseSelected action) : DaemonOffer faulty c p (.fleet (.base action)) := by
  rcases selected with handler | ⟨q, d, rfl⟩
  · cases action <;> try cases handler
    case admission ev =>
      cases ev <;> try cases handler
      case reserve =>
        cases step
        cases ‹Admission.Step _ _ _ _›
        exact (Nat.lt_irrefl 2 (by assumption)).elim
      case release =>
        cases step
        cases ‹Admission.Step _ _ _ _›
        exact (noRelease (faulty := faulty) (c := c) (p := p) (by assumption) (by assumption)).elim
    case engine ev =>
      cases ev <;> try cases handler
      case enqueue =>
        cases step
        obtain ⟨mutant, rfl⟩ := classifyEnqueue (faulty := faulty) (c := c) (p := p)
          (‹V7.Step _ _ _ _›)
        exact Or.inl ⟨mutant, rfl⟩
      case engine act =>
        cases act <;> try cases handler
        case wakePersonWait =>
          obtain ⟨_, _, _, _, answer, _⟩ := guard
          cases answer
        case nudgeArchitect =>
          exact (noNativeNudge shape (.base _ _ _ next step trivial guard) native).elim
  · cases step
    obtain ⟨pos, rfl⟩ := classifyWorkEnqueue (faulty := faulty) (c := c) (p := p)
      (‹WorkStep _ _ (.enqueue q d) _›)
    exact Or.inr (Or.inl ⟨pos, q, rfl⟩)

private theorem daemonTimedOffer {m faulty c p event t}
    (shape : NativeShape faulty c p (nativeAt (forkEnd m faulty).native faulty c p))
    (edge : TimedFleet.Step (fleetAt faulty c p) .daemon event t)
    (native : (rulesOf faulty).permitsNativeFleet (tailState m faulty c p) event t)
    (drain : (rulesOf faulty).permitsDrainFleet (tailState m faulty c p) event t)
    (selected : daemonTimedSelected event) : DaemonOffer faulty c p (.fleet event) := by
  cases edge
  case base => exact daemonBaseOffer shape (by assumption) (by assumption) native selected
  case start =>
    cases ‹Fleet.Step _ _ _ _›
    cases ‹V7.Step _ _ _ _›
    expose_names
    exact (noWait (heldPersonWait (faulty := faulty) (c := c) (p := p) held found current)).elim
  case worker =>
    cases ‹Fleet.Step _ _ _ _›
    obtain ⟨lo, hi, rfl, rfl⟩ := currentWorkerLaunch (by assumption) (by assumption)
    exact Or.inr (Or.inr (Or.inl ⟨lo, hi, rfl⟩))
  case send =>
    obtain ⟨pos, rfl⟩ := freshSendPosition shape (.send _ _ _ _ (by assumption) (by assumption)) drain
    exact Or.inr (Or.inr (Or.inr ⟨pos, rfl⟩))
  case timeout => exact (noPendingDue (by assumption) (by assumption)).elim
  case retire =>
    expose_names
    obtain ⟨_, _, _, rfl⟩ := pendingWorkerOnly pending
    exact (obsolete ⟨activeIssue, rfl, rfl, Or.inl rfl⟩).elim
  case finishRelease =>
    obtain ⟨_, found⟩ : ∃ who, (fleetAt faulty c p).releaseActor = some who := ⟨_, by assumption⟩
    cases found
  all_goals cases selected

private theorem timedOverdue {faulty c p key next}
    (edge : TimedFleet.Step (fleetAt faulty c p) .daemon (ParentCapacityControls.enqueueEvent key) next) :
    DaemonOffer faulty c p (.fleet (ParentCapacityControls.enqueueEvent key)) := by
  cases edge
  cases ‹Fleet.Step _ _ _ _›
  obtain ⟨mutant, rfl⟩ := classifyEnqueue (faulty := faulty) (c := c) (p := p) (by assumption)
  exact Or.inl ⟨mutant, rfl⟩

private theorem runnerTimedOffer {m faulty c p e t event}
    (shape : NativeShape faulty c p (nativeAt (forkEnd m faulty).native faulty c p))
    (step : RuleRunner.Step (rulesOf faulty) (tailState m faulty c p) .daemon e t)
    (label : timedEvent e = some event) (selected : daemonTimedSelected event) : DaemonOffer faulty c p e := by
  cases step <;> try dsimp [timedEvent, RuleRunner.Event.capturedFleet, NativeDuties.Event.timedEvent] at label <;> try contradiction
  case fleet =>
    cases label
    exact daemonTimedOffer shape (Audit.originalStep (by assumption)) (by assumption) (by assumption) selected
  case admission =>
    cases label
    cases ‹AdmissionControls.MoveWith _ _ _ _ _› <;> first
      | exact daemonTimedOffer shape (by assumption) (by assumption) (by assumption) selected
      | contradiction
  case parent =>
    cases label
    cases ‹ParentCapacityControls.MoveWith _ _ _ _ _› <;> first
      | exact daemonTimedOffer shape (by assumption) (by assumption) (by assumption) selected
      | exact timedOverdue (by assumption)
      | contradiction
  case dropChildFailureDuty => cases faulty <;> cases (‹RuleRunner.ChildFailureDrop _ _ _ _ _›).fault
  case acceptReady => cases label; exact False.elim selected
  case recoverReady => cases label; exact False.elim selected
  case dutyInput =>
    cases ‹NativeDuties.Duty› <;>
      dsimp [timedEvent, RuleRunner.Event.capturedFleet] at label <;>
      cases label
    exact False.elim selected
  case duties =>
    cases ‹NativeDuties.Event› <;> try dsimp [timedEvent, NativeDuties.Event.timedEvent] at label
    all_goals try (cases ‹NativeDuties.Duty› <;> dsimp [timedEvent, NativeDuties.Event.timedEvent] at label)
    all_goals cases label
    all_goals first | exact False.elim selected | (rcases selected with h | ⟨_, _, h⟩ <;> cases h)
  all_goals obtain ⟨_, tracked⟩ : ∃ cursor, (tailState m faulty c p).gap = some cursor := ⟨_, by assumption⟩
  all_goals cases tracked

private theorem noNativeDrain {faulty c p n i old target}
    (shape : NativeShape faulty c p n)
    (phase : (n.drain.ledger (fleetAt faulty c p) i).phase = .draining old target) : False := by
  have active : ∃ mode, (n.drain.ledger (fleetAt faulty c p) i).phase = .active mode := by
    unfold NativeDrain.State.ledger
    rw [shape.uncontrolled i]
    cases (NativeDrain.world (fleetAt faulty c p)).dispatch.issues i <;> exact ⟨_, rfl⟩
  obtain ⟨_, active⟩ := active
  cases active.symm.trans phase

private theorem noRetirement {m faulty c p id a row}
    (shape : NativeShape faulty c p (nativeAt (forkEnd m faulty).native faulty c p))
    (found : issuesTable a.key.issue = some row)
    (older : a.key.epoch < row.row.basis.epoch ∨ (tailState m faulty c p).staleNativeIncumbent id a) : False := by
  rcases older with old | native
  · have zero : row.row.basis.epoch = 0 := by
      unfold issuesTable at found
      split at found
      · cases found; rfl
      · split at found
        · cases found; rfl
        · cases found
    rw [zero] at old
    exact Nat.not_lt_zero _ old
  · obtain ⟨_, _, _, _, ep, _, _, _, _, stale⟩ := native
    change ep < ((tailState m faulty c p).native.drain.ledger (fleetAt faulty c p) a.key.issue).epoch at stale
    have zero : ((tailState m faulty c p).native.drain.ledger (fleetAt faulty c p) a.key.issue).epoch = 0 :=
      ledgerEpochZero shape found
    rw [zero] at stale
    exact Nat.not_lt_zero _ stale

private theorem neverWorkerRunning {c p id key}
    (found : attemptsAt c p id = some ⟨key, .worker, .running⟩) : False := by
  rcases attemptShape found with ⟨_, equal⟩ | ⟨_, equal⟩ | equal | ⟨_, _, _, equal⟩
  · cases congrArg Attempt.role equal
  · cases congrArg Attempt.role equal
  · cases congrArg Attempt.phase equal
  · cases congrArg Attempt.phase equal

private theorem classifyDaemon {m faulty c p e t}
    (shape : NativeShape faulty c p (nativeAt (forkEnd m faulty).native faulty c p))
    (step : RuleRunner.Step (rulesOf faulty) (tailState m faulty c p) .daemon e t)
    (selected : daemonSelected e) : DaemonOffer faulty c p e := by
  rcases selected with ⟨event, label, h⟩ | ⟨key, id, label⟩ | ⟨q, d, label⟩ | localEvent
  · exact runnerTimedOffer shape step label (by cases event <;> first | exact h | exact Or.inl h | trivial)
  · exact runnerTimedOffer shape step label trivial
  · exact runnerTimedOffer shape step label (Or.inr ⟨q, d, rfl⟩)
  cases e <;> try (change False at localEvent; contradiction)
  case gap event =>
    cases event <;> try (change False at localEvent; contradiction)
    all_goals cases step
    all_goals obtain ⟨_, found⟩ : ∃ cursor, (tailState m faulty c p).gap = some cursor := ⟨_, by assumption⟩
    all_goals cases found
  case request event =>
    cases event <;> try (change False at localEvent; contradiction)
    all_goals cases step
    all_goals obtain ⟨_, found⟩ : ∃ cursor, (tailState m faulty c p).request = some cursor := ⟨_, by assumption⟩
    all_goals cases found
  case queueExpired => cases step; exact (noPendingDue (by assumption) (by assumption)).elim
  case workerClock event =>
    cases event <;> try (change False at localEvent; contradiction)
    all_goals cases step
    all_goals cases ‹NativeWorker.Step _ _ _ _ _ _ _ _ _›
    all_goals obtain ⟨_, _, found⟩ : ∃ id key, attemptsAt c p id = some ⟨key, .worker, .running⟩ :=
      ⟨_, _, by assumption⟩
    all_goals exact (neverWorkerRunning found).elim
  case replaceSilent =>
    cases step
    expose_names
    rcases openObligation duty openDuty with ⟨_, _, rfl⟩ | ⟨_, _, rfl⟩
    all_goals exact (noPersonWait ⟨5, holderAsk, rfl, rfl, rfl, rfl⟩).elim
  case drain event =>
    cases event <;> try (change False at localEvent; contradiction)
    cases step
    cases ‹NativeDrain.Step _ _ _ _ _ _›
    obtain ⟨_, _, _, phase⟩ := (‹NativeDrain.InDrain _ _ _›)
    exact (noNativeDrain shape phase).elim
  case retireOlder => cases step; exact (noRetirement shape (by assumption) (by assumption)).elim
  case recoverReady =>
    cases step
    obtain ⟨id, fr, found⟩ : ∃ id fr, (tailState m faulty c p).native.savedReady id = some fr := ⟨_, _, by assumption⟩
    cases (shape.unsaved id).symm.trans found
  case retireReady =>
    cases step
    obtain ⟨id, fr, found⟩ : ∃ id fr, (tailState m faulty c p).native.savedReady id = some fr := ⟨_, _, by assumption⟩
    cases (shape.unsaved id).symm.trans found
  case applyCarriedWorkerNudge =>
    cases step
    obtain ⟨a, owed, stamp, enabled⟩ : ∃ a owed stamp,
      (tailState m faulty c p).carriedWorkerNudgeEnabled a owed stamp := ⟨_, _, _, by assumption⟩
    obtain ⟨_, tracked, _⟩ := enabled
    cases (shape.uncancelled a).symm.trans tracked

private theorem scheduledSample (c p : Nat) (hp : p < 10) :
    (10 * c + p) / 10 = c ∧ (10 * c + p) % 10 = p := by omega

theorem tailDaemonServed (m : OpaqueMerge.State) (faulty : Bool) (k : Nat)
    (shape : ∀ c p, p < 10 → NativeShape faulty c p (nativeAt (forkEnd m faulty).native faulty c p)) :
    ∀ e t, RuleRunner.Step (rulesOf faulty) (tailAt m faulty k) .daemon e t → R12b.daemonSelected e →
      ∃ n ≥ k, tailOwner (n % 10) = .daemon ∧ SameService e (tailEvent faulty (n / 10) (n % 10)) := by
  intro e t step selected
  let c := k / 10
  let p := k % 10
  have hp : p < 10 := Nat.mod_lt _ (by decide)
  have splitK : k = 10 * c + p := by dsimp [c, p]; omega
  rcases classifyDaemon (shape c p hp) step selected with
    ⟨rfl, rfl⟩ | ⟨one, q, rfl⟩ | ⟨_, before, rfl⟩ | ⟨six, rfl⟩
  · let j := if p ≤ 4 then c else c + 1
    have later : k ≤ 10 * j + 4 := by
      rw [splitK]
      dsimp [j]
      split <;> omega
    obtain ⟨cycle, pos⟩ := scheduledSample j 4 (by decide)
    refine ⟨_, later, ?_⟩
    rw [cycle, pos]
    exact ⟨rfl, Or.inl rfl⟩
  · change k % 10 = 1 at one
    refine ⟨k, Nat.le_refl _, ?_⟩
    rw [one]
    exact ⟨rfl, Or.inr (Or.inl ⟨q, transport c, commitDuty c, rfl, rfl⟩)⟩
  · have later : k ≤ 10 * c + 5 := by omega
    obtain ⟨cycle, pos⟩ := scheduledSample c 5 (by decide)
    refine ⟨_, later, ?_⟩
    rw [cycle, pos]
    exact ⟨rfl, Or.inl rfl⟩
  · change k % 10 = 6 at six
    refine ⟨k, Nat.le_refl _, ?_⟩
    rw [six]
    exact ⟨rfl, Or.inl rfl⟩

#print axioms DaemonOffer
#print axioms noRelease
#print axioms classifyEnqueue
#print axioms classifyWorkEnqueue
#print axioms noNativeNudge
#print axioms freshSendPosition
#print axioms daemonBaseSelected
#print axioms daemonTimedSelected
#print axioms daemonBaseOffer
#print axioms daemonTimedOffer
#print axioms timedOverdue
#print axioms runnerTimedOffer
#print axioms noNativeDrain
#print axioms noRetirement
#print axioms neverWorkerRunning
#print axioms classifyDaemon
#print axioms scheduledSample
#print axioms tailDaemonServed

end Engine.V7.Proofs.R12_20.Productive

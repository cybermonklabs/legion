import Engine.Proofs.R12_20.ReparentReturn
import Engine.Proofs.R12b.Quiet

namespace Engine.V7.Proofs.R12_20

open Engine.V6 Contracts TimedFleet R12b R12b.ParentTrace

private abbrev point (merge : OpaqueMerge.State) (n : Nat) := R12b.atClock (returnSettled merge) (1+n)
private abbrev root : EscalationKey := ⟨0, 0⟩
private abbrev child : EscalationKey := ⟨1, 0⟩
private abbrev reservation : Admission.Reservation := ⟨3, root, ⟨1, 0⟩, .needsGrant⟩
private abbrev active : Issue := { row := ⟨.in_progress, true, ⟨2, 0⟩⟩ }

private theorem onlyRow {α : Type} {κ : Type} [DecidableEq κ] {id k : κ} {value other : α}
    (known : put (fun _ => none) k (some value) id = some other) : id = k := by
  by_cases same : id = k
  · exact same
  · simp [put, same] at known
private theorem eitherRow {α : Type} {k : ParentDutyKey} {old new actual : α}
    (known : put (put (fun _ => none) duty (some old)) freshReturnDuty (some new) k = some actual) :
    k = duty ∨ k = freshReturnDuty := by
  by_cases fresh : k = freshReturnDuty
  · exact Or.inr fresh
  · exact Or.inl (onlyRow (by simpa only [put, ite_eq_right fresh] using known))

private theorem onlyPending {merge n k d} (known : (fleet (point merge n)).engine.pending k = some d) :
    k = duty ∨ k = freshReturnDuty := eitherRow known

private theorem onlyOwed {merge n k d} (known : (fleet (point merge n)).engine.owed k = some d) :
    k = duty ∨ k = freshReturnDuty := eitherRow known

private theorem onlyChoice {merge n k a} (known : (fleet (point merge n)).engine.parentChoices k = some a) :
    k = duty ∨ k = freshReturnDuty := eitherRow known

private theorem onlyDecision {merge n k a} (known : (fleet (point merge n)).engine.decisions k = some a) :
    k = duty ∨ k = freshReturnDuty := eitherRow known

private theorem onlyAttempt {merge n id a} (known : (world (point merge n)).daemon.attempts id = some a) :
    id = 3 ∧ a = ⟨root, .architect, .running⟩ := by
  by_cases same : id = 3
  · subst id
    exact ⟨rfl, (Option.some.inj (show some _ = some a from known)).symm⟩
  · change put (put (fun _ => none) 3 (some ⟨root, .architect, .pending⟩)) 3
      (some ⟨root, .architect, .running⟩) id = some a at known
    simp [put, same] at known

private theorem slotKey {merge n k} (held : (fleet (point merge n)).hasAdmittedSlot k) : k = root := by
  obtain ⟨res, member, same, _⟩ := held
  obtain rfl : res = reservation := List.mem_singleton.mp member
  exact same.symm

private theorem noPending {merge n id ticket} (h : (point merge n).fleet.pending id ticket) : False := by
  obtain ⟨_, same⟩ := onlyAttempt h.2.2
  cases congrArg Attempt.phase same

private theorem noDrain {merge n issue a b}
    (h : ((point merge n).native.drain.ledger (point merge n).fleet issue).phase = .draining a b) : False := by
  have empty : (point merge n).native.drain.control issue = none := rfl
  unfold NativeDrain.State.ledger at h
  rw [empty] at h
  cases seen : (NativeDrain.world (point merge n).fleet).dispatch.issues issue <;>
    try rw [seen] at h
  all_goals cases h

private theorem ledgerRunning (merge : OpaqueMerge.State) (n issue : Nat) :
    ((point merge n).native.drain.ledger (point merge n).fleet issue).process = .running := by
  have empty : (point merge n).native.drain.control issue = none := rfl
  unfold NativeDrain.State.ledger
  rw [empty]
  cases (NativeDrain.world (point merge n).fleet).dispatch.issues issue <;> rfl

private theorem stillCurrent (merge : OpaqueMerge.State) (n : Nat) : freshReturnDuty.current (world (point merge n)) :=
  ⟨rfl, _, _, rfl, rfl, rfl, rfl, Or.inl rfl, (fun _ => by change 1 ∉ [0]; decide), rfl⟩

private theorem onlyEligibleOverdue {merge n k now eligible}
    (current : k.current (world (point merge n))) (eligibleSince : (fleet (point merge n)).engine.eligibleSince k.child = some eligible)
    (cause : k.cause = .childOverdue) (episode : (fleet (point merge n)).engine.firstOrRearmed k now) : k = freshReturnDuty := by
  have kid : k.child = child := onlyRow eligibleSince
  obtain ⟨link, parentRow, _, known, _, parentKey, _, _, _, generation⟩ := current
  rw [kid] at link
  have pid : k.parent.issue = 0 := (Option.some.inj (show some 0 = some k.parent.issue from link)).symm
  rw [pid] at known
  have parent : parentRow = active := (Option.some.inj (show some active = some parentRow from known)).symm
  subst parentRow
  have pk : k.parent = root := by rw [← parentKey, pid]; rfl
  have zero : k.episode = 0 := by
    rcases episode with first | ⟨previous, deadline, _, decision, _⟩
    · exact first
    · rcases onlyDecision decision with h | h <;> rw [h] at decision <;> cases decision
  have gen : k.linkGeneration = 2 := by
    rw [kid] at generation
    exact generation
  cases k
  simp_all [freshReturnDuty, duty, ReplayTrace.key]
  rfl

private theorem noDaemonBase {merge n label next}
    (step : Fleet.Step (fleet (point merge n)) .daemon label next)
    (guard : (point merge n).fleet.baseGuard label)
    (selected : DaemonHandler (.base label) ∨ ∃ id duty, label = .work (.enqueue id duty)) : False := by
  rcases selected with selected | ⟨_, _, rfl⟩
  · cases label <;> try cases selected
    case admission event =>
      cases event <;> try cases selected
      case reserve =>
        cases step
        cases ‹Admission.Step _ _ _ _›
        exact Nat.lt_irrefl 1 (by assumption)
      case release =>
        cases step
        cases ‹Admission.Step _ _ _ _›
        expose_names
        obtain rfl : r = reservation := List.mem_singleton.mp held
        rcases reason with ⟨_, denied⟩ | ⟨row, found, reason⟩
        · cases denied
        · obtain rfl : active = row := Option.some.inj found
          rcases reason with stale | done | stopped | idle | triage
          · exact stale rfl
          · cases done
          · cases stopped
          · cases idle
          · cases triage
    case engine action =>
      cases action <;> try cases selected
      case enqueue k =>
        cases step
        cases ‹V7.Step _ _ _ _›
        case overdueChild =>
          expose_names
          have exactDuty := onlyEligibleOverdue (merge := merge) (n := n) current queued cause episode
          subst k
          cases new
        case reportRepeatedFailure => expose_names; cases recorded
      case engine event =>
        cases event <;> try cases selected
        case wakePersonWait =>
          obtain ⟨_, _, _, _, answer, _⟩ := guard
          cases answer
        case nudgeArchitect =>
          cases step; cases ‹V7.Step _ _ _ _›; cases ‹Move _ _ _ _›
          expose_names; cases recorded
  · cases step
    cases ‹WorkStep _ _ _ _›
    expose_names
    cases ‹DispatchDuty› with
    | deliver id => obtain ⟨_, _, found, _⟩ := ready; cases found
    | commit id decision => obtain ⟨_, _, _, found, _⟩ := ready; cases found

private theorem noDispatchBase {merge n label next}
    (step : Fleet.Step (fleet (point merge n)) .dispatch label next)
    (selected : DispatchHandler (.base label) ∨ ∃ id, label = .engine (.engine (.commitAsk id))) : False := by
  rcases selected with selected | ⟨id, rfl⟩
  · cases label <;> try cases selected
    case admission event =>
      cases event <;> try cases selected
      cases step
      cases ‹Admission.Step _ _ _ _›
      expose_names
      have same := onlyRow (show put (fun _ => none) 3 (some reservation) _ = some _ from sent)
      subst id
      cases unanswered
    case work event =>
      cases event <;> try cases selected
      cases step; cases ‹WorkStep _ _ _ _› <;> expose_names <;> cases sent
    case terminal event =>
      cases event <;> try cases selected
      cases step; cases ‹TerminalStep _ _ _ _› <;> expose_names <;> cases sent
    case engine event =>
      cases event <;> try cases selected
      all_goals cases step; cases ‹V7.Step _ _ _ _›
      case commitDuty => expose_names; rcases onlyPending sent with h | h <;> rw [h] at fresh <;> cases fresh
      case refuseStaleDuty =>
        expose_names
        rcases onlyPending sent with h | h
        · rw [h] at fresh; cases fresh
        · exact stale (h.symm ▸ stillCurrent merge n)
      case cancelParentChoice =>
        expose_names
        obtain ⟨_, found⟩ := Option.isSome_iff_exists.mp received
        rcases onlyOwed found with h | h
        · rw [h] at notCancelled; cases notCancelled
        · exact stale (h.symm ▸ stillCurrent merge n)
      case rearmDuty => expose_names; cases refused
      case commitParentChoice => expose_names; rcases onlyChoice sent with h | h <;> rw [h] at fresh <;> cases fresh
      case commitParentEffect =>
        expose_names
        rcases onlyDecision decided with h | h
        · rw [h] at notCancelled; cases notCancelled
        · rw [h] at unapplied; cases unapplied
      case stopForChild => expose_names; rcases onlyChoice sent with h | h <;> rw [h] at fresh <;> cases fresh
  · cases step; cases ‹V7.Step _ _ _ _›; cases ‹Move _ _ _ _›
    expose_names
    have same := onlyRow (show put (fun _ => none) 2 (some _) id = some _ from authored)
    subst id
    cases fresh

private def daemonTimed : TimedFleet.Event → Prop
  | .start .. => True
  | .base e => DaemonHandler (.base e) ∨ ∃ id duty, e = .work (.enqueue id duty)
  | e => DaemonHandler e

private def dispatchTimed : TimedFleet.Event → Prop
  | .base e => DispatchHandler (.base e) ∨ ∃ id, e = .engine (.engine (.commitAsk id))
  | e => DispatchHandler e

private theorem noDaemonTimed {merge n e next}
    (step : TimedFleet.Step (point merge n).fleet .daemon e next) (selected : daemonTimed e) : False := by
  cases step
  case base => exact noDaemonBase (by assumption) (by assumption) selected
  case start =>
    cases ‹Fleet.Step _ _ _ _›
    expose_names
    have key := slotKey (‹_ ∧ (fleet (point merge n)).hasAdmittedSlot _›).2
    subst_vars
    exact unique ⟨3, ⟨root, .architect, .running⟩, rfl, rfl, rfl, Or.inl rfl⟩
  case worker =>
    expose_names; cases move
    obtain ⟨_, _, _, _, committed, _⟩ := (‹V7.Step _ _ _ _›).workerIntentStampsTurn
    cases committed
  case send => exact noPending (by assumption)
  case timeout => exact noPending (by assumption)
  case retire => exact noPending (by assumption)
  case finishRelease => cases ‹(point merge n).fleet.releaseActor = some _›
  all_goals cases selected

private theorem noDispatchTimed {merge n e next}
    (step : TimedFleet.Step (point merge n).fleet .dispatch e next) (selected : dispatchTimed e) : False := by
  cases step
  exact noDispatchBase (by assumption) selected
private def combinedTimed (p : Part) (e : TimedFleet.Event) : Prop :=
  match p with
  | .daemon => daemonTimed e
  | .dispatch => dispatchTimed e
  | _ => False

private theorem noTimedOffer {merge n p e next label}
    (edge : RuleRunner.Step Original (point merge n) p e next) (tag : timedEvent e = some label)
    (selected : combinedTimed p label) : False := by
  have quiet (p : Part) (e : TimedFleet.Event) (next : TimedFleet.State)
      (step : TimedFleet.Step (point merge n).fleet p e next)
      (marked : combinedTimed p e) : False := by
    cases p
    case daemon => exact noDaemonTimed step marked
    case dispatch => exact noDispatchTimed step marked
    all_goals exact marked
  cases edge <;> try dsimp [timedEvent, RuleRunner.Event.capturedFleet, NativeDuties.Event.timedEvent] at tag <;> try contradiction
  all_goals try exact (by cases ‹(point merge n).gap = some _›)
  case fleet => cases tag; exact quiet _ _ _ (Audit.originalStep (by assumption)) selected
  case admission =>
    cases tag
    cases ‹AdmissionControls.MoveWith _ _ _ _ _› <;> first
    | exact quiet _ _ _ (by assumption) selected
    | (cases ‹AdmissionControls.DispatchObservation _ _ _› <;> exact selected.elim (fun h => h) (by rintro ⟨_, h⟩; cases h))
    | contradiction
  case parent =>
    cases tag
    cases ‹ParentCapacityControls.MoveWith _ _ _ _ _› <;> first
    | exact quiet _ _ _ (by assumption) selected
    | (cases ‹AdmissionControls.DispatchObservation _ _ _› <;> exact selected.elim (fun h => h) (by rintro ⟨_, h⟩; cases h))
    | contradiction
  case dropChildFailureDuty => cases (‹RuleRunner.ChildFailureDrop _ _ _ _ _›).fault
  case eligibility => cases tag; exact selected.elim (fun h => h) (by rintro ⟨_, h⟩; cases h)
  case dutyInput => cases ‹NativeDuties.Duty› <;> cases tag <;> cases p <;> exact selected
  case duties =>
    cases ‹NativeDuties.Event› <;> try dsimp [timedEvent, NativeDuties.Event.timedEvent] at tag
    all_goals try (cases ‹NativeDuties.Duty› <;> dsimp [timedEvent, NativeDuties.Event.timedEvent] at tag)
    all_goals cases tag
    all_goals cases p
    all_goals first
      | exact selected
      | exact selected.elim (fun h => h) (by rintro ⟨_, _, h⟩; cases h)
      | exact selected.elim (fun h => h) (by rintro ⟨_, h⟩; cases h)

private theorem noIdle {merge n k} (h : NativeChoice.idleScope (point merge n).fleet k) : False := by
  have same := slotKey h.2.1
  subst k
  exact h.2.2.1 2 ⟨root, 0, .issueProgress⟩ rfl rfl rfl

private theorem noDaemon {merge n e next}
    (edge : RuleRunner.Step Original (point merge n) .daemon e next) (needed : daemonSelected e) : False := by
  rcases needed with ⟨t, label, handler⟩ | ⟨k, id, label⟩ | ⟨id, req, label⟩ | special
  · exact noTimedOffer edge label (by cases t <;> first | exact handler | exact Or.inl handler | trivial)
  · exact noTimedOffer edge label trivial
  · exact noTimedOffer edge label (Or.inr ⟨id, req, rfl⟩)
  cases e <;> try (change False at special; exact special)
  case gap event =>
    cases event <;> try (change False at special; exact special)
    all_goals cases edge; cases ‹(point merge n).gap = some _›
  case request event =>
    cases event <;> try (change False at special; exact special)
    all_goals cases edge; cases ‹(point merge n).request = some _›
  case queueExpired => cases edge; exact noPending (by assumption)
  case workerClock event =>
    cases event <;> try (change False at special; exact special)
    all_goals cases edge; cases ‹NativeWorker.Step _ _ _ _ _ _ _ _ _›
    all_goals cases (onlyAttempt (‹(world (point merge n)).daemon.attempts _ = some ⟨_, .worker, .running⟩›)).2
  case replaceSilent => cases edge; cases ‹(world (point merge n)).dispatch.obligations _ = some _›
  case drain event =>
    cases event <;> try (change False at special; exact special)
    cases edge; cases ‹NativeDrain.Step _ _ _ _ _ _›
    obtain ⟨_, _, _, phase⟩ := ‹NativeDrain.InDrain _ _ _›
    exact noDrain phase
  case retireOlder =>
    cases edge
    expose_names
    have ⟨id, same⟩ := onlyAttempt found
    subst_vars
    have known : active = row := Option.some.inj ‹(world (point merge n)).dispatch.issues 0 = some row›
    subst row
    rcases (‹root.epoch < active.row.basis.epoch ∨ _›) with older | native
    · exact Nat.lt_irrefl 0 older
    · obtain ⟨_, _, _, _, epoch, _, _, _, stamp, below⟩ := native
      have exactEpoch : epoch = 0 := (congrArg OpaqueModeDrain.Effect.epoch (Option.some.inj stamp)).symm
      subst epoch
      exact Nat.lt_irrefl 0 below
  case recoverReady => cases edge; cases ‹(point merge n).native.savedReady _ = some _›
  case retireReady => cases edge; cases ‹(point merge n).native.savedReady _ = some _›
  case applyCarriedWorkerNudge =>
    cases edge
    obtain ⟨_, tracked, _⟩ := ‹(point merge n).carriedWorkerNudgeEnabled _ _ _›
    cases tracked

private theorem noDispatch {merge n e next}
    (edge : RuleRunner.Step Original (point merge n) .dispatch e next) (needed : dispatchSelected e) : False := by
  rcases needed with ⟨t, label, handler⟩ | ⟨id, label⟩ | special
  · exact noTimedOffer edge label (by cases t <;> first | exact handler | exact Or.inl handler)
  · exact noTimedOffer edge label (Or.inr ⟨id, rfl⟩)
  cases e <;> try (change False at special; exact special)
  case request event =>
    cases event <;> try (change False at special; exact special)
    cases edge; cases ‹(point merge n).request = some _›
  case duties event =>
    cases event <;> try (change False at special; exact special)
    case session =>
      cases edge; cases ‹NativeDuties.Step _ _ _ _ _ _ _ _›
      cases ‹(point merge n).native.duties.failures _ = some _›
    case finalized =>
      cases edge
      · cases ‹NativeDuties.Step _ _ _ _ _ _ _ _›
        cases ‹NativeFinalization.Step _ _ _ _ _ _›
        cases ‹(point merge n).native.finalization.outcomes _ = some _›
      · expose_names; simp [RuleRunner.Rules.creditsWrongDelivery] at fault
      · contradiction
  case finalization event =>
    cases event <;> try (change False at special; exact special)
    cases edge; cases ‹NativeFinalization.StepWith _ _ _ _ _ _ _›
    cases ‹(point merge n).native.finalization.recorded _ = some _›
  case workerDueSource event =>
    cases event <;> try (change False at special; exact special)
    cases edge; cases ‹WorkerDueSource.Step _ _ _ _ _ _ _›
    cases ‹(point merge n).native.workers.due _ = some _›
  case openChoice => cases edge; exact noIdle (by assumption)
  case drain event =>
    cases event <;> try (change False at special; exact special)
    all_goals cases edge; cases ‹NativeDrain.Step _ _ _ _ _ _›
    case boot => cases (ledgerRunning merge n _).symm.trans ‹_ = .crashed›
    all_goals first | exact noDrain (by assumption) |
      (obtain ⟨_, _, _, phase⟩ := ‹NativeDrain.InDrain _ _ _›; exact noDrain phase)

private theorem noScoped {merge n e} : ¬ scopedDispatchSelected (point merge n) e := by
  rintro (⟨i, epoch, addr, source, ⟨a, b, phase⟩, _⟩ | ⟨i, epoch, source, attached, _⟩ |
    ⟨i, epoch, dutyId, disp, _, record⟩ | ⟨id, decision, rejected, _⟩ |
    ⟨i, attempt, source, successor, _, cancellation⟩)
  · exact noDrain phase
  · cases attached
  · obtain ⟨_, _, _, _, target, phase, _⟩ := record
    exact noDrain phase
  · obtain ⟨_, _, known, _⟩ := rejected.1
    cases known
  · obtain ⟨_, ⟨a, b, phase⟩⟩ := cancellation.1
    exact noDrain phase

private theorem noDelivery {merge n k attempt next f z} :
    ¬ NativeDuties.Step (point merge n).native.duties (point merge n).fleet
      (point merge n).native.finalization .daemon (.delivery k attempt) next f z := by
  intro offered
  cases offered
  expose_names
  cases k with
  | work id => obtain ⟨_, found, _⟩ := openDuty; cases found
  | refusal id => obtain ⟨_, found, _⟩ := openDuty; cases found
  | parent k =>
    obtain ⟨_, _, ⟨_, found⟩, undecided, _⟩ := openDuty
    rcases onlyOwed (merge := merge) (n := n) found with h | h <;> rw [h] at undecided <;> cases undecided

open Engine.V7.Contracts.Proofs.R12a2

private theorem alreadyReplied {merge n req} (nonWork : ∀ id, req ≠ .work id)
    (recorded : RuleRunner.RequestRecorded (point merge n) req) : returnSettledMail.reply req ≠ none := by
  cases req with
  | work id => exact (nonWork id rfl).elim
  | grant id =>
    by_cases same : id = 3
    · subst id; intro missing; cases missing
    · exact (recorded (by
        change put (fun _ => (none : Option Admission.Reservation)) 3 (some _) id = none
        simp [put, same])).elim
  | terminal id => exact (recorded rfl).elim
  | parent k =>
    by_cases same : k = duty
    · subst k; intro missing; cases missing
    · by_cases fresh : k = freshReturnDuty
      · subst k; intro missing; cases missing
      · exact (recorded (by
          change put (put (fun _ => (none : Option ParentDuty)) duty (some _)) freshReturnDuty (some _) k = none
          simp [put, same, fresh])).elim

private theorem noSender {merge n p action next}
    (step : RuleRunner.SenderStep (point merge n) returnSettledMail p action next) :
    ¬ senderSelected action := by
  intro selected
  cases step <;> try cases selected
  case offer => exact alreadyReplied (by assumption) (by assumption) (by assumption)
  case receive => exact alreadyReplied (by assumption) (by assumption) (by assumption)
  case retry => exact alreadyReplied (by assumption) (by assumption) (by assumption)
  case arrive =>
    expose_names
    have empty : returnSettledMail.offered req = none :=
      CloseMail.receivedClearsOffers (CloseMail.receivedClearsOffers (CloseMail.receivedClearsOffers (fun _ => rfl))) req
    cases empty.symm.trans offered

def returnedTail (merge : OpaqueMerge.State) : Runner Original where
  state := point merge
  sender _ := returnSettledMail
  owner _ := .daemon
  event _ := .fleet .tick
  senderEvent _ := none
  valid n := by
    have noWorker (id : Nat) (key : EscalationKey) :
        (world (returnSettled merge)).daemon.attempts id ≠ some ⟨key, .worker, .running⟩ := by
      intro actual
      cases (onlyAttempt (merge := merge) (n := 0) actual).2
    exact ⟨settledClockStep _ _ rfl rfl rfl rfl noWorker, rfl, Or.inr (Or.inl trivial)⟩

theorem returnedTailTemporal (merge : OpaqueMerge.State) : Temporal (returnedTail merge) := by
  apply temporalFromQuietTail (finish := 0)
  · intro n _
    exact ⟨fun _ _ => noDaemon, fun _ _ => noDispatch, fun _ _ _ => noSender,
      fun _ _ _ _ _ => noDelivery, fun _ _ _ => noScoped⟩
  · intro n due
    exact ⟨n+due, by omega, by change due ≤ 1 + (n+due); omega⟩
  · intro n episode release
    cases release
  · rfl

#print axioms returnedTailTemporal

/-- Cancellation keeps the owed row and the consumed authoring address; the
returning child cannot authorize another choice on that exact key. -/
theorem returnedDutyStillOwedAndCannotReDecide (merge : OpaqueMerge.State) (n : Nat) :
    let engine := (fleet ((returnedTail merge).state n)).engine
    engine.owed duty = some ⟨1, 2⟩ ∧
    engine.parentChoices duty = some ⟨0, 3, 0, .takeWork⟩ ∧
    ∀ next, ¬ V7.Step engine .agent (.decide duty) next := by
  refine ⟨rfl, rfl, ?_⟩
  intro next edge
  cases edge
  cases ‹(fleet ((returnedTail merge).state n)).engine.parentChoices duty = none›

#print axioms returnedDutyStillOwedAndCannotReDecide

#print axioms noTimedOffer

end Engine.V7.Proofs.R12_20

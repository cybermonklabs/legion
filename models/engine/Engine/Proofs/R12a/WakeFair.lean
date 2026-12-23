import Engine.Proofs.R12a.WakeInputs
import Engine.Proofs.R12a.UnansweredFair
import Engine.Proofs.R12a.CloseNativeService
import Engine.Proofs.R9.AttachedBoot

namespace Engine.V7.Contracts.Proofs.R12a.PersonWaitTape

open Engine.V6 TimedFleet RuleRunner FairContinuation ReadyClose

private abbrev frame (m : OpaqueMerge.State) (bad : Bool) (n : Nat) := (wakeRetryTail m bad).state n
private abbrev profile (bad : Bool) := (answeredProfile bad).rules

private def wakeEvent : TimedFleet.Event := .base (.engine (.engine (.wakePersonWait 0)))

private theorem onlyRow {m : OpaqueMerge.State} {bad : Bool} {n i : Nat} :
    (world (frame m bad n)).dispatch.issues i = if i = 0 then some row else none := by
  have same := congrArg (fun w : World => w.dispatch.issues i) (retryTailWorld m bad n)
  change (world (frame m bad n)).dispatch.issues i = _ at same
  rw [same]
  cases bad <;> change put (put (fun _ => none) 0 _) 0 (some row) i = _
  all_goals by_cases same : i = 0 <;> simp [put, same]

private theorem onlySlot {m : OpaqueMerge.State} {bad : Bool} {n : Nat} :
    (fleet (frame m bad n)).occupied = [reservation] := by
  have := congrArg Fleet.State.occupied (retryTailFleet m bad n)
  cases bad <;> exact this

private theorem slotKey {m : OpaqueMerge.State} {bad : Bool} {n : Nat} {k : EscalationKey}
    (held : (fleet (frame m bad n)).hasAdmittedSlot k) : k = key := by
  obtain ⟨r, present, same, _⟩ := held
  rw [onlySlot] at present
  cases List.mem_singleton.mp present
  exact same.symm

private theorem noParent {m : OpaqueMerge.State} {bad : Bool} {n : Nat} {d : ParentDutyKey}
    (current : d.current (world (frame m bad n))) : False := by
  have same := congrArg (fun w : World => w.dispatch.parents d.child.issue) (retryTailWorld m bad n)
  have parent := current.1
  change (world (frame m bad n)).dispatch.parents d.child.issue = _ at same
  rw [same] at parent
  cases bad <;> change put (fun _ => none) 0 (none : Option IssueId) d.child.issue = _ at parent
  all_goals by_cases root : d.child.issue = 0 <;> simp [put, root] at parent

private theorem noCandidate {m : OpaqueMerge.State} {bad : Bool} {n i : Nat} {x : Issue} {route : Admission.Route}
    (eligible : (fleet (frame m bad n)).admission.candidate i x route) : False := by
  obtain ⟨⟨found, _, verdict⟩, _⟩ := eligible
  have same := congrArg (fun f : Fleet.State => f.eligibility i) (retryTailFleet m bad n)
  change (world (frame m bad n)).dispatch.issues i = some x at found
  rw [onlyRow] at found
  split at found
  · rename_i root; subst i
    cases Option.some.inj found
    change (fleet (frame m bad n)).eligibility 0 = _ at same
    change (fleet (frame m bad n)).eligibility 0 = _ at verdict
    rw [same] at verdict
    cases bad <;> cases verdict
  · cases found

private theorem noGrant {m : OpaqueMerge.State} {bad : Bool} {n id : Nat} {r : Admission.Reservation}
    (stored : (fleet (frame m bad n)).grants id = some r)
    (unanswered : (fleet (frame m bad n)).grantReplies id = none) : False := by
  have same := retryTailFleet m bad n
  have grants := congrArg (fun f : Fleet.State => f.grants id) same
  have replies := congrArg (fun f : Fleet.State => f.grantReplies id) same
  change (fleet (frame m bad n)).grants id = _ at grants
  change (fleet (frame m bad n)).grantReplies id = _ at replies
  rw [grants] at stored
  rw [replies] at unanswered
  cases bad <;> change (if id = 3 then some reservation else none) = some r at stored
  all_goals split at stored
  all_goals first | (rename_i equal; subst id; cases unanswered) | cases stored

private theorem noRelease {m : OpaqueMerge.State} {bad : Bool} {n : Nat} {r : Admission.Reservation}
    (held : r ∈ (fleet (frame m bad n)).admission.occupied)
    (reason : let a := (fleet (frame m bad n)).admission
      (∃ why, a.replies r.id = some (.refused why)) ∨ ∃ x, a.world.dispatch.issues r.key.issue = some x ∧
        (x.key r.key.issue ≠ r.key ∨ x.row.status = .done ∨ x.row.status = .backlog ∨
          x.row.status = .icebox ∨ x.row.status = .triage)) : False := by
  change r ∈ (fleet (frame m bad n)).occupied at held
  rw [onlySlot] at held
  cases List.mem_singleton.mp held
  rcases reason with ⟨_, declined⟩ | ⟨x, found, invalid | done | backlog | icebox | triage⟩
  · have same := congrArg (fun f : Fleet.State => f.grantReplies 3) (retryTailFleet m bad n)
    change (fleet (frame m bad n)).grantReplies 3 = _ at same
    change (fleet (frame m bad n)).grantReplies 3 = _ at declined
    rw [same] at declined
    cases bad <;> cases declined
  all_goals
    change (world (frame m bad n)).dispatch.issues 0 = some x at found
    rw [onlyRow, ite_eq_left rfl] at found
    cases Option.some.inj found
    first | exact invalid rfl | contradiction

private theorem noWorkReady {m : OpaqueMerge.State} {bad : Bool} {n : Nat} {d : DispatchDuty}
    (ready : d.effect.ready (world (frame m bad n))) : False := by
  have same := retryTailWorld m bad n
  cases d
  case commit id decision =>
    obtain ⟨_, _, _, _, _, _, absent, _⟩ := ready
    have eq := congrArg (fun w : World => w.agents.decisions id) same
    change (world (frame m bad n)).agents.decisions id = _ at eq
    rw [eq] at absent
    cases bad <;> cases absent
  case deliver id =>
    obtain ⟨_, _, absent, _⟩ := ready
    have eq := congrArg (fun w : World => w.agents.reports id) same
    change (world (frame m bad n)).agents.reports id = _ at eq
    rw [eq] at absent
    cases bad <;> cases absent

private theorem noAskCommit {m : OpaqueMerge.State} {bad : Bool} {n id : Nat} {a : PersonAsk}
    (intent : (world (frame m bad n)).agents.personAskIntents id = some a)
    (fresh : (world (frame m bad n)).dispatch.personAsks id = none) : False := by
  have same := retryTailWorld m bad n
  have authored := congrArg (fun w : World => w.agents.personAskIntents id) same
  have committed := congrArg (fun w : World => w.dispatch.personAsks id) same
  change (world (frame m bad n)).agents.personAskIntents id = _ at authored
  change (world (frame m bad n)).dispatch.personAsks id = _ at committed
  rw [authored] at intent
  rw [committed] at fresh
  cases bad <;> change (if id = 3 then some ask else none) = some a at intent
  all_goals split at intent
  all_goals first | (rename_i equal; subst id; cases fresh) | cases intent

private theorem noTerminalRequest {m : OpaqueMerge.State} {bad : Bool} {n id : Nat} {req : TerminalRequest}
    (stored : (fleet (frame m bad n)).finalRequests id = some req) : False := by
  have same := congrArg (fun f : Fleet.State => f.finalRequests id) (retryTailFleet m bad n)
  change (fleet (frame m bad n)).finalRequests id = _ at same
  rw [same] at stored
  cases bad <;> cases stored

private theorem noWorkRequest {m : OpaqueMerge.State} {bad : Bool} {n id : Nat} {duty : DispatchDuty}
    (stored : (fleet (frame m bad n)).workRequests id = some duty) : False := by
  have same := congrArg (fun f : Fleet.State => f.workRequests id) (retryTailFleet m bad n)
  change (fleet (frame m bad n)).workRequests id = _ at same
  rw [same] at stored
  cases bad <;> cases stored

private theorem noAuthoredDecision {m : OpaqueMerge.State} {bad : Bool} {n id : Nat} {d : AuthoredDecision}
    (stored : (world (frame m bad n)).agents.decisions id = some d) : False := by
  have same := congrArg (fun w : World => w.agents.decisions id) (retryTailWorld m bad n)
  change (world (frame m bad n)).agents.decisions id = _ at same
  rw [same] at stored
  cases bad <;> cases stored

private inductive TimedOffer (s : RuleRunner.State) (bad : Bool) : TimedFleet.Event → Prop where
  | start id : TimedOffer s bad (.start key id)
  | wake : bad = true → TimedOffer s bad wakeEvent
  | send id t : s.fleet.pending id t → TimedOffer s bad (.send id)
  | timeout id t : s.fleet.pending id t → TimedOffer s bad (.timeout id)
  | retire id t : s.fleet.pending id t → TimedOffer s bad (.retire id)

private theorem ordinaryWakeImpossible {m : OpaqueMerge.State} {n i : Nat}
    (awake : (frame m false n).fleet.wakeReady i) : False := by
  obtain ⟨id, _, _, found, _⟩ := awake
  have same := congrArg (fun w : World => w.daemon.personWaits i) (retryTailWorld m false n)
  change (world (frame m false n)).daemon.personWaits i = _ at same
  rw [same] at found
  change put (put (fun _ => none) 0 (some 3)) 0 none i = some id at found
  by_cases root : i = 0 <;> simp [put, root] at found

private theorem noParentPending {m : OpaqueMerge.State} {bad : Bool} {n : Nat} {d : ParentDutyKey}
    {receipt : ParentDuty} (stored : (fleet (frame m bad n)).engine.pending d = some receipt) : False := by
  have same := congrArg (fun f : Fleet.State => f.engine.pending d) (retryTailFleet m bad n)
  change (fleet (frame m bad n)).engine.pending d = _ at same
  rw [same] at stored
  cases bad <;> cases stored

private theorem noParentOwed {m : OpaqueMerge.State} {bad : Bool} {n : Nat} {d : ParentDutyKey}
    (stored : ((fleet (frame m bad n)).engine.owed d).isSome = true) : False := by
  have same := congrArg (fun f : Fleet.State => f.engine.owed d) (retryTailFleet m bad n)
  change (fleet (frame m bad n)).engine.owed d = _ at same
  rw [same] at stored
  cases bad <;> cases stored

private theorem noWorkerClaim {m : OpaqueMerge.State} {bad : Bool} {n : Nat}
    {i : IssueId} {req : V3.RequestKey} {work : V3.WorkRequest}
    (stored : (world (frame m bad n)).dispatch.work i req = some work) : False := by
  have same := congrArg (fun w : World => w.dispatch.work i req) (retryTailWorld m bad n)
  change (world (frame m bad n)).dispatch.work i req = _ at same
  rw [same] at stored
  cases bad <;> cases stored

private theorem needsBase {m : OpaqueMerge.State} {bad : Bool} {n : Nat} {p e t}
    (move : Fleet.Step (fleet (frame m bad n)) p e t) (needed : CloseBaseNeed e) :
    ∃ i, e = .engine (.engine (.wakePersonWait i)) := by
  cases move
  case engine =>
    cases ‹Engine.V7.Step _ _ _ _› <;> try exact needed.elim
    all_goals first
    | exact (noParent (m := m) (bad := bad) (n := n) (by assumption)).elim
    | exact (noParentPending (m := m) (bad := bad) (n := n) (by assumption)).elim
    | exact (noParentOwed (m := m) (bad := bad) (n := n) (by assumption)).elim
    | (cases ‹Move _ _ _ _› <;> first
        | exact needed.elim
        | exact (noAskCommit (m := m) (bad := bad) (n := n) (by assumption) (by assumption)).elim
        | exact (retryTailNoRunning m bad n _ _ (by assumption) rfl).elim
        | exact ⟨_, rfl⟩)
    | (cases bad <;> contradiction)
  case admission =>
    cases ‹Admission.Step _ _ _ _› <;> try exact needed.elim
    case reserve => exact (noCandidate (m := m) (bad := bad) (n := n) (by assumption)).elim
    case answer => exact (noGrant (m := m) (bad := bad) (n := n) (by assumption) (by assumption)).elim
    case release => exact (noRelease (m := m) (bad := bad) (n := n) (by assumption) (by assumption)).elim
  case work =>
    cases ‹WorkStep _ _ _ _› <;> try exact needed.elim
    case enqueue => exact (noWorkReady (m := m) (bad := bad) (n := n) (by assumption)).elim
    all_goals first
      | exact (noWorkRequest (m := m) (bad := bad) (n := n) (by assumption)).elim
      | exact (noAuthoredDecision (m := m) (bad := bad) (n := n) (by assumption)).elim
  case terminal =>
    cases ‹TerminalStep _ _ _ _› <;> first
      | exact needed.elim
      | exact (noTerminalRequest (m := m) (bad := bad) (n := n) (by assumption)).elim
  all_goals first | exact needed.elim | (cases bad <;> contradiction)

private theorem wakeOnlyRoot {m : OpaqueMerge.State} {bad : Bool} {n i : Nat}
    (ready : (frame m bad n).fleet.wakeReady i) : bad = true ∧ i = 0 := by
  have available := ready
  obtain ⟨_, _, _, _, _, _, found, _, _⟩ := ready
  change (world (frame m bad n)).dispatch.issues i = _ at found
  rw [onlyRow] at found
  split at found
  · rename_i root
    cases bad
    · exact (ordinaryWakeImpossible available).elim
    · exact ⟨rfl, root⟩
  · cases found

private theorem neededTimed {m : OpaqueMerge.State} {bad : Bool} {n : Nat} {p e t}
    (move : TimedFleet.Step (frame m bad n).fleet p e t) (needed : CloseTimedNeed e) :
    TimedOffer (frame m bad n) bad e := by
  cases move <;> try exact needed.elim
  case base =>
    obtain ⟨i, rfl⟩ := needsBase (by assumption) needed
    obtain ⟨selected, rfl⟩ := wakeOnlyRoot (m := m) (bad := bad) (n := n) (by assumption)
    exact .wake selected
  case start =>
    cases ‹Fleet.Step _ _ _ _›
    have gate := ‹Fleet.State.engineGate _ (.retryArchitect _ _)›
    cases slotKey (m := m) (bad := bad) (n := n) gate.2
    exact .start _
  case worker =>
    cases ‹Fleet.Step _ _ _ _›
    cases ‹Engine.V7.Step _ _ _ _›
    exact (noWorkerClaim (m := m) (bad := bad) (n := n) (by assumption)).elim
  case send => exact .send _ _ (by assumption)
  case timeout => exact .timeout _ _ (by assumption)
  case retire => exact .retire _ _ (by assumption)
  case finishRelease =>
    cases ‹Fleet.Step _ _ _ _›
    have eq := congrArg Fleet.State.release (retryTailFleet m bad n)
    have active := ‹(fleet (frame m bad n)).release = .active _›
    change (fleet (frame m bad n)).release = _ at eq
    rw [eq] at active
    cases bad <;> cases active

private theorem observeNeeded {m : OpaqueMerge.State} {bad : Bool} {n : Nat} {p e t label}
    (step : RuleRunner.Step (profile bad) (frame m bad n) p e t)
    (seen : timedEvent e = some label) (needed : CloseTimedNeed label) :
    TimedOffer (frame m bad n) bad label := by
  cases step <;> simp [timedEvent, RuleRunner.Event.capturedFleet, NativeDuties.Event.timedEvent] at seen
  case fleet =>
    subst label
    cases bad
    · exact neededTimed (Audit.originalStep (by assumption)) needed
    · cases ‹Audit.MoveWith _ _ _ _ _› <;> try exact neededTimed (by assumption) needed <;> try contradiction
      case acceptsWrongCloseEvidence => exact (noTerminalRequest (m := m) (bad := true) (n := n) (by assumption)).elim
      all_goals cases ‹(profile true).fleet = _›
  case admission =>
    subst label
    cases bad <;> cases ‹AdmissionControls.MoveWith _ _ _ _ _› <;> first
    | exact neededTimed (by assumption) needed
    | contradiction
    | cases ‹AdmissionControls.DispatchObservation _ _ _› <;> exact needed.elim
  case parent =>
    subst label
    cases bad <;> rcases ParentCapacityControls.originalMoves (by assumption) with move | ⟨_, observed⟩
    all_goals first | exact neededTimed move needed | (cases observed <;> exact needed.elim)
  case dropChildFailureDuty | gapDropChildFailureDuty =>
    have disabled := (‹RuleRunner.ChildFailureDrop _ _ _ _ _›).fault
    cases bad <;> cases disabled
  case gap =>
    have tracked := ‹(frame m bad n).gap = some _›
    rw [(retryTailLocal m bad n).2] at tracked
    cases tracked
  case acceptReady | recoverReady => subst label; exact needed.elim
  case dutyInput => cases ‹NativeDuties.Duty› <;> cases seen <;> exact needed.elim
  case duties =>
    cases ‹NativeDuties.Event› <;> first
    | exact False.elim (by assumption)
    | (try simp at seen) <;> subst label <;> exact needed.elim
  case eligibility => subst label; exact needed.elim

private def fallback (s : RuleRunner.State) (i : IssueId) : NativeDrain.Control :=
  (((world s).dispatch.issues i).map fun x =>
    ({ phase := .active (NativeDrain.issueMode x), epoch := x.modeEpoch } : NativeDrain.Control)).getD {}

private theorem noDrain {m : OpaqueMerge.State} {bad : Bool} {n i : Nat} {old next}
    (phase : ((frame m bad n).native.drain.ledger (frame m bad n).fleet i).phase = .draining old next) : False := by
  let s := frame m bad n
  change ((s.native.drain.control i).getD (fallback s i)).phase = _ at phase
  rw [retryTailControl m bad n i] at phase
  change (fallback s i).phase = _ at phase
  unfold fallback at phase
  cases found : (world s).dispatch.issues i <;> rw [found] at phase <;> cases phase

private theorem noCrash {m : OpaqueMerge.State} {bad : Bool} {n i : Nat}
    (crashed : ((frame m bad n).native.drain.ledger (frame m bad n).fleet i).process = .crashed) : False := by
  let s := frame m bad n
  change ((s.native.drain.control i).getD (fallback s i)).process = _ at crashed
  rw [retryTailControl m bad n i] at crashed
  change (fallback s i).process = _ at crashed
  unfold fallback at crashed
  cases found : (world s).dispatch.issues i <;> rw [found] at crashed <;> cases crashed

private theorem noRetire {m : OpaqueMerge.State} {bad : Bool} {n id : Nat} {a : Attempt} {x : Issue}
    (current : (world (frame m bad n)).dispatch.issues a.key.issue = some x)
    (older : a.key.epoch < x.row.basis.epoch ∨ (frame m bad n).staleNativeIncumbent id a) : False := by
  rw [onlyRow] at current
  split at current
  · rename_i root
    cases Option.some.inj current
    rcases older with old | ⟨_, _, _, _, stamp, _, _, _, _, stale⟩
    · exact Nat.not_lt_zero _ old
    · have rowAt : (NativeDrain.world (frame m bad n).fleet).dispatch.issues a.key.issue = some row := by
        change (world (frame m bad n)).dispatch.issues a.key.issue = some row
        rw [onlyRow, ite_eq_left root]
      simp [NativeDrain.State.ledger, retryTailControl, rowAt, row] at stale
  · cases current

private theorem onlyNativeExpiry {m : OpaqueMerge.State} {bad : Bool} {n : Nat} {p e t}
    (step : RuleRunner.Step (profile bad) (frame m bad n) p e t)
    (needed : CloseNativeNeed e) :
    ∃ id ticket, e = .queueExpired id ∧ (frame m bad n).fleet.pending id ticket := by
  have routing := retryTailLocal m bad n
  have fields := retryTailQuietFields m bad n
  cases step <;> try exact needed.elim
  case mode =>
    have attached := ‹(frame m bad n).modeIssue = some _›
    rw [routing.1] at attached
    cases attached
  case gap =>
    have tracked := ‹(frame m bad n).gap = some _›
    rw [routing.2] at tracked
    cases tracked
  case request =>
    have tracked := ‹(frame m bad n).request = some _›
    rw [fields.1] at tracked
    cases tracked
  case recoverReady | retireReady =>
    have stored := ‹(frame m bad n).native.savedReady _ = some _›
    rw [fields.2.1] at stored
    cases stored
  case openChoice => exact (retryTailNoChoice m bad n _ _ (by assumption)).elim
  case retireOlder => exact (noRetire (by assumption) (by assumption)).elim
  case expireQueue => exact ⟨_, _, rfl, by assumption⟩
  case applyCarriedWorkerNudge =>
    obtain ⟨_, stored, _⟩ := ‹RuleRunner.State.carriedWorkerNudgeEnabled _ _ _ _›
    rw [retryTailNoCancellation] at stored
    cases stored
  case replaceSilent =>
    have live := ‹World.currentArchitect _ _ _›
    exact (retryTailNoRunning m bad n _ _ live.2 rfl).elim
  case workerClock =>
    cases ‹NativeWorker.Step _ _ _ _ _ _ _ _ _› <;> first
    | exact needed.elim
    | exact (retryTailNoRunning m bad n _ _ (by assumption) rfl).elim
  case workerDueSource =>
    cases ‹WorkerDueSource.Step _ _ _ _ _ _ _›
    exact (retryTailNoRunning m bad n _ _ (by assumption) rfl).elim
  case drain =>
    cases ‹NativeDrain.Step _ _ _ _ _ _› <;> try exact needed.elim
    case authorizeStartCancellation | cancelStart =>
      obtain ⟨_, _, _, draining⟩ := ‹NativeDrain.InDrain _ _ _›
      exact (noDrain draining).elim
    case finishSwitch | abortSwitch => exact (noDrain (by assumption)).elim
    case boot => exact (noCrash (by assumption)).elim
  case duties =>
    cases ‹NativeDuties.Step _ _ _ _ _ _ _ _› <;> try exact needed.elim
    case session =>
      have stored := ‹(frame m bad n).native.duties.failures _ = some _›
      rw [fields.2.2.1] at stored
      cases stored
    case finalized =>
      cases ‹NativeFinalization.Step _ _ _ _ _ _›
      first | exact needed.elim | (simp_all [fields.2.2.2] <;> contradiction)
  case finalization =>
    cases ‹NativeFinalization.StepWith _ _ _ _ _ _ _› <;> try exact needed.elim
    simp_all [fields.2.2.2]
  case creditWrongDelivery =>
    have unavailable := ‹Rules.creditsWrongDelivery _ _ _ _›
    cases bad <;> rcases unavailable with ⟨impossible, _, _⟩ | ⟨impossible, _, _⟩ | ⟨impossible, _, _⟩ <;> cases impossible
  all_goals first | exact needed.elim | (cases bad <;> contradiction)

private theorem policyAt (m : OpaqueMerge.State) (bad : Bool) (n : Nat) :
    (wakeRetryTail m bad).policy n = profile bad := by
  change (if n < 0 then Original else profile bad) = _
  simp only [Nat.not_lt_zero, ite_false]

private theorem noRecurringTimedPending (m : OpaqueMerge.State) (bad : Bool) (id : Nat)
    {part : Part} {label : TimedFleet.Event} {first : Nat}
    (exactLabel : label = .send id ∨ label = .timeout id ∨ label = .retire id)
    (needed : CloseTimedNeed label)
    (recurring : ∀ k ≥ first, ∃ n ≥ k, ∃ e t, timedEvent e = some label ∧
      RuleRunner.Step ((wakeRetryTail m bad).policy n) (frame m bad n) part e t ∧
      NativeUrgency.permits ((wakeRetryTail m bad).policy n) (frame m bad n) e) : False := by
  obtain ⟨cut, noPending⟩ := retryTailNoRecurringPending m bad id
  obtain ⟨n, late, e, t, labelFor, step, _⟩ := recurring (max first cut) (Nat.le_max_left _ _)
  rw [policyAt] at step
  have impossible := observeNeeded step labelFor needed
  rcases exactLabel with rfl | rfl | rfl <;>
    cases impossible <;> exact noPending n (Nat.le_trans (Nat.le_max_right _ _) late) _ (by assumption)

private theorem retryTailNativeServices (m : OpaqueMerge.State) (bad : Bool) {p selects}
    (need : NativeNeed p selects) : Services (wakeRetryTail m bad) p selects := by
  intro first recurring
  obtain ⟨n, _, e, t, seen, step, _⟩ := recurring first (Nat.le_refl _)
  rw [policyAt] at step
  cases need
  case daemonTimed label handler =>
    have needed := closeHandler (Or.inl handler)
    have observed := observeNeeded step seen needed
    cases observed
    case start => exact handler.elim
    case wake selected => subst bad; exact retryTailWakeExample m first
    case send => exact (noRecurringTimedPending m bad _ (Or.inl rfl) needed recurring).elim
    case timeout => exact (noRecurringTimedPending m bad _ (Or.inr (Or.inl rfl)) needed recurring).elim
    case retire => exact (noRecurringTimedPending m bad _ (Or.inr (Or.inr rfl)) needed recurring).elim
  case dispatchTimed label handler =>
    have needed := closeHandler (Or.inr handler)
    have observed := observeNeeded step seen needed
    cases observed
    case start | wake => exact handler.elim
    case send => exact (noRecurringTimedPending m bad _ (Or.inl rfl) needed recurring).elim
    case timeout => exact (noRecurringTimedPending m bad _ (Or.inr (Or.inl rfl)) needed recurring).elim
    case retire => exact (noRecurringTimedPending m bad _ (Or.inr (Or.inr rfl)) needed recurring).elim
  case start =>
    obtain ⟨_, label⟩ := seen
    cases observeNeeded step label trivial
    exact retryTailStartExample m bad first
  case enqueue =>
    obtain ⟨_, label⟩ := seen
    cases observeNeeded step label trivial
  case commitAsk => cases observeNeeded step seen trivial
  case expire id =>
    obtain ⟨cut, noPending⟩ := retryTailNoRecurringPending m bad id
    obtain ⟨j, late, _, _, rfl, edge, _⟩ := recurring (max first cut) (Nat.le_max_left _ _)
    rw [policyAt] at edge
    obtain ⟨_, ticket, same, pending⟩ := onlyNativeExpiry edge trivial
    cases same
    exact (noPending j (Nat.le_trans (Nat.le_max_right _ _) late) ticket pending).elim
  case reconnect | session | workerSource | finalized | choice =>
    obtain ⟨_, rfl⟩ := seen
    obtain ⟨_, _, same, _⟩ := onlyNativeExpiry step trivial
    cases same
  all_goals
    cases seen
    obtain ⟨_, _, same, _⟩ := onlyNativeExpiry step trivial
    cases same

#print axioms retryTailNativeServices

private theorem noScoped {m : OpaqueMerge.State} {bad : Bool} {n : Nat} {selects e t}
    (need : ScopedNeed selects) (selected : selects (frame m bad n) e)
    (step : RuleRunner.Step (profile bad) (frame m bad n) .dispatch e t) : False := by
  cases need
  case conclusion =>
    rcases selected with ⟨_, rfl⟩ | rfl | ⟨attached, _⟩
    · obtain ⟨_, _, impossible, _⟩ := onlyNativeExpiry step trivial
      cases impossible
    · obtain ⟨_, _, impossible, _⟩ := onlyNativeExpiry step trivial
      cases impossible
    · rw [(retryTailLocal m bad n).1] at attached
      cases attached
  case nativeDisposition =>
    obtain ⟨⟨_, _, phase⟩, _⟩ := selected
    exact noDrain phase
  case attachedDisposition =>
    have attached := selected.1
    rw [(retryTailLocal m bad n).1] at attached
    cases attached
  case dutyDisposition =>
    obtain ⟨_, _, allowed⟩ := selected
    obtain ⟨_, phase, _⟩ := allowed.2.2.2.2
    exact noDrain phase
  case preTicketCancellation =>
    obtain ⟨_, _, enabled⟩ := selected
    obtain ⟨_, _, _, phase⟩ := enabled.1
    exact noDrain phase
  case rejectDecision obligation decision =>
    exact noAuthoredDecision (m := m) (bad := bad) (n := n) selected.1.2.1

private theorem noSender {m : OpaqueMerge.State} {bad : Bool} {n : Nat} {p action next}
    (step : SenderStep (frame m bad n) sentGrantReceipt p action next) : False := by
  have received {req : RequestRef} (nonWork : ∀ id, req ≠ .work id)
      (stored : RequestRecorded (frame m bad n) req) : sentGrantReceipt.reply req ≠ none := by
    have snapshot := retryTailFleet m bad n
    cases req with
    | work id => exact (nonWork id rfl).elim
    | parent key =>
      have same := congrArg (fun f : Fleet.State => f.engine.pending key) snapshot
      exact (stored (by cases bad <;> exact same)).elim
    | terminal id =>
      have same := congrArg (fun f : Fleet.State => f.finalRequests id) snapshot
      exact (stored (by cases bad <;> exact same)).elim
    | grant id =>
      by_cases same : id = 3
      · subst id; intro absent; cases absent
      · have missing := congrArg (fun f : Fleet.State => f.grants id) snapshot
        have absent : (fleet (frame m bad n)).grants id = none := by
          change (fleet (frame m bad n)).grants id = _ at missing
          rw [missing]
          cases bad <;> change (if id = 3 then _ else none) = none <;> simp [same]
        exact (stored absent).elim
  cases step <;> first
  | exact received (by assumption) (by assumption) (by assumption)
  | (have offered := ‹sentGrantReceipt.offered _ = some ()›;
     simp [sentGrantReceipt, settleOne, replySettled, replyArrived, replyOffered, put] at offered)

private theorem noDuty {m : OpaqueMerge.State} {bad : Bool} {n : Nat} {duty attempt next f train}
    (step : NativeDuties.Step (frame m bad n).native.duties (frame m bad n).fleet
      (frame m bad n).native.finalization .daemon (.delivery duty attempt) next f train) : False := by
  obtain ⟨_, _, key, _, _, live, _, _, rfl, _⟩ := step.deliveryExactly
  have found := live.2
  rw [NativeDuties.deliver_current] at found
  exact retryTailNoRunning m bad n attempt ⟨key, .architect, .running⟩ found rfl

theorem wakeTailTemporal (m : OpaqueMerge.State) (bad : Bool) : Temporal (wakeRetryTail m bad) := by
  apply temporalOfServices (attachment := R9.modeAttachmentFixed (wakeRetryTail m bad))
  · exact fun _ _ need => retryTailNativeServices m bad need
  · intro selects need first recurring
    obtain ⟨n, _, e, t, selected, step, _⟩ := recurring first (Nat.le_refl _)
    rw [policyAt] at step
    exact (noScoped need selected step).elim
  · intro p action _ first recurring
    obtain ⟨n, _, t, step, _⟩ := recurring first (Nat.le_refl _)
    exact (noSender (m := m) (bad := bad) (n := n) step).elim
  · intro duty attempt first recurring
    obtain ⟨n, _, ⟨next, f, train, step, _⟩, _⟩ := recurring first (Nat.le_refl _)
    exact (noDuty (m := m) (bad := bad) (n := n) step).elim
  · exact retryTailClockRuns m bad
  · intro n episode active _
    have same := congrArg Fleet.State.release (retryTailFleet m bad n)
    change (fleet (frame m bad n)).release = _ at same
    rw [same] at active
    cases bad <;> cases active

theorem wakeTemporal (m : OpaqueMerge.State) (bad : Bool) : Temporal (wakeRetryRun m bad) := by
  apply (wakeRetryPrefix m bad).temporalJoin (wakeRetryTail m bad) rfl (by cases bad <;> rfl) rfl ?_
    (wakeTailTemporal m bad)
  intro n early episode active _
  rcases n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | n
  all_goals first | omega | (cases bad <;> cases active)

private theorem wakeBoots (m : OpaqueMerge.State) (bad : Bool) : Boots (wakeRetryRun m bad) := by
  refine ⟨⟨1, 1, _, by cases bad <;> rfl⟩, ⟨.a2, by cases bad <;> rfl⟩, ?_, ?_,
    by cases bad <;> rfl, by cases bad <;> rfl⟩
  · intro _ missing; cases bad <;> cases missing
  · intro _ missing; cases bad <;> cases missing

private theorem onlyDroppedWake : SingleFault (profile true) := by
  unfold SingleFault
  left
  refine ⟨by decide, ?_⟩
  intro p listed
  simp only [List.mem_cons, List.not_mem_nil, or_false] at listed
  rcases listed with same | same | same | same | same | same | same | same |
    same | same | same | same | same | same | same | same <;> subst p <;> exact fun invalid => invalid rfl

theorem answerWithoutArchitectOfR9B (original : R9B) : r12_02_answerWithoutArchitect := by
  let m := OpaqueMerge.initial ⟨⟨0⟩, ⟨0⟩⟩ ⟨⟨0⟩, []⟩
  let good := wakeRetryRun m false
  let bad := wakeRetryRun m true
  have boot := wakeBoots m false
  have causal := wakeCausal m false
  have fair := wakeTemporal m false
  have same := wakeRunMatching m
  have arrivals := wakeCausalArrivals m
  have trigger (mutant : Bool) : PersonCase (wakeRetryRun m mutant) 14 waitProbe true ∧
      ¬ LiveOrReplacing (world ((wakeRetryRun m mutant).state 14)) key := by
    obtain ⟨registered, slot, answered, absent⟩ := answeredCut m mutant
    cases mutant <;> exact ⟨⟨registered, slot, answered⟩, absent⟩
  unfold r12_02_answerWithoutArchitect ExactControl
  exact ⟨onlyDroppedWake, fun r i b c t => (original r i b c t).1, good, bad, wakeInput, wakeInput, 14, waitProbe,
    boot, wakeBoots m true, causal, wakeCausal m true, rfl, arrivals.1, arrivals.2, same.1, same.2, fair, wakeTemporal m true,
    trigger false, trigger true, selectedWakeOutcome m, droppedWakeOutcome m,
    (original good wakeInput boot causal fair).1, wakeViolation m (project bad wakeInput)⟩

#print axioms wakeTemporal
#print axioms answerWithoutArchitectOfR9B

theorem row02OfR9B (original : R9B) : R9B ∧ r12_02_answerWithoutArchitect ∧
    r12_02_replaceDuringWait { fleet := .replacesPersonWait } ∧
    r12_02_dropWaitSlot { fleet := .releasesSlotOnRegisteredWait } :=
  ⟨original, answerWithoutArchitectOfR9B original, replaceDuringWaitOfR9B original, dropWaitSlotOfR9B original⟩

#print axioms row02OfR9B

end Engine.V7.Contracts.Proofs.R12a.PersonWaitTape

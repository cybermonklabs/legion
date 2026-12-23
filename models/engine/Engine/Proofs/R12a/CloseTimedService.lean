import Engine.Proofs.R12a.CloseFork

namespace Engine.V7.Contracts.Proofs.R12a.ReadyClose

open Engine.V6 TimedFleet


theorem closeNoPending {merge : OpaqueMerge.State} {bad : Bool} {clock id : Nat} {ticket : StartClock}
    (pending : (closeQuiet merge bad clock).fleet.pending id ticket) : False := by
  have found := pending.2.2
  change (world (closeQuiet merge bad clock)).daemon.attempts id = _ at found
  rw [closeAttempts] at found
  split at found
  · have phase := congrArg Attempt.phase (Option.some.inj found)
    cases bad <;> cases phase
  · cases found

theorem closeSlotKey {merge : OpaqueMerge.State} {bad : Bool} {clock : Nat} {key : EscalationKey}
    (held : (fleet (closeQuiet merge bad clock)).hasAdmittedSlot key) : key = root := by
  obtain ⟨r, membership, same, _⟩ := held
  cases bad
  · exact (List.not_mem_nil membership).elim
  · change r ∈ [settledCloseReservation] at membership
    cases List.mem_singleton.mp membership
    exact same.symm

private theorem closeLive {merge : OpaqueMerge.State} {bad : Bool} {clock : Nat} {key : EscalationKey}
    (held : (fleet (closeQuiet merge bad clock)).hasAdmittedSlot key) :
    LiveOrReplacing (world (closeQuiet merge bad clock)) key := by
  cases bad
  · obtain ⟨_, absent, _⟩ := held
    exact (List.not_mem_nil absent).elim
  · rw [closeSlotKey held]
    exact ⟨3, ⟨root, .architect, .running⟩, by rw [closeAttempts]; rfl, rfl, rfl, Or.inl rfl⟩

theorem closeReservedId {merge : OpaqueMerge.State} {bad : Bool} {clock id : Nat}
    {r : Admission.Reservation} (known : (fleet (closeQuiet merge bad clock)).grants id = some r) : id = 3 := by
  cases bad <;>
    change (if id = 3 then some settledCloseReservation else none) = some r at known
  all_goals split at known <;> first | assumption | cases known

theorem closeTerminalId {merge : OpaqueMerge.State} {bad : Bool} {clock id : Nat}
    {req : TerminalRequest} (known : (fleet (closeQuiet merge bad clock)).finalRequests id = some req) : id = 2 := by
  cases bad <;>
    change (if id = 2 then some request else none) = some req at known
  all_goals split at known <;> first | assumption | cases known

private theorem closeGrantAnswered {merge : OpaqueMerge.State} {bad : Bool} {clock id : Nat}
    {r : Admission.Reservation} (recorded : (fleet (closeQuiet merge bad clock)).grants id = some r)
    (pending : (fleet (closeQuiet merge bad clock)).grantReplies id = none) : False := by
  rw [closeReservedId recorded] at pending
  cases bad <;> cases pending

private theorem closeTerminalAnswered {merge : OpaqueMerge.State} {bad : Bool} {clock id : Nat}
    {req : TerminalRequest} (recorded : (fleet (closeQuiet merge bad clock)).finalRequests id = some req)
    (pending : (fleet (closeQuiet merge bad clock)).finalReplies id = none) : False := by
  rw [closeTerminalId recorded] at pending
  cases bad <;> cases pending

theorem closeNoParent (merge : OpaqueMerge.State) (bad : Bool) (clock i : Nat) :
    (world (closeQuiet merge bad clock)).dispatch.parents i = none := by
  cases bad <;>
    change (if i = 0 then (none : Option IssueId) else none) = none
  all_goals split <;> rfl

private theorem closeNoOtherIssue (merge : OpaqueMerge.State) (bad : Bool) (clock i : Nat) (other : i ≠ 0) :
    (world (closeQuiet merge bad clock)).dispatch.issues i = none := by
  cases bad
  · change put (put (put (put (put (fun _ => none) 0 _) 0 _) 0 _) 0 _) 0 _ i = none
    simp [put, other]
  · change put (put (put (put (fun _ => none) 0 _) 0 _) 0 _) 0 _ i = none
    simp [put, other]

def CloseBaseNeed : Fleet.Action → Prop
  | .admission (.reserve _) | .admission (.release _) | .admission (.reply _)
  | .work (.enqueue ..) | .work (.answer _) | .terminal (.answer _)
  | .engine (.enqueue _) | .engine (.commit _) | .engine (.refuseStaleDuty _) | .engine (.rearmDuty _)
  | .engine (.commitParentChoice _) | .engine (.commitParentEffect _) | .engine (.cancelParentChoice _)
  | .engine (.stopForChild _) | .engine (.engine (.wakePersonWait _))
  | .engine (.engine (.nudgeArchitect _)) | .engine (.engine (.commitAsk _)) => True
  | _ => False

def CloseTimedNeed : TimedFleet.Event → Prop
  | .base e => CloseBaseNeed e
  | .start .. | .worker .. | .send _ | .timeout _ | .retire _ | .finishRelease _ => True
  | _ => False

private theorem closeNoCandidate {merge : OpaqueMerge.State} {clock i : Nat} {x : Issue} {route : Admission.Route}
    (candidate : (fleet (closeQuiet merge false clock)).admission.candidate i x route) : False := by
  obtain ⟨⟨found, _, eligible⟩, _⟩ := candidate
  by_cases rootIssue : i = 0
  · subst i
    cases Option.some.inj found
    cases eligible
  · change (world (closeQuiet merge false clock)).dispatch.issues i = _ at found
    rw [closeNoOtherIssue merge false clock i rootIssue] at found
    cases found

private theorem closeNoRelease {merge : OpaqueMerge.State} {bad : Bool} {clock : Nat} {r : Admission.Reservation}
    (held : r ∈ (fleet (closeQuiet merge bad clock)).admission.occupied)
    (reason : let a := (fleet (closeQuiet merge bad clock)).admission
      (∃ why, a.replies r.id = some (.refused why)) ∨ ∃ x, a.world.dispatch.issues r.key.issue = some x ∧
        (x.key r.key.issue ≠ r.key ∨ x.row.status = .done ∨ x.row.status = .backlog ∨
          x.row.status = .icebox ∨ x.row.status = .triage)) : False := by
  cases bad
  · exact List.not_mem_nil held
  · change r ∈ [settledCloseReservation] at held
    cases List.mem_singleton.mp held
    rcases reason with ⟨_, wrong⟩ | ⟨row, found, stale | done | backlog | icebox | triage⟩
    · cases wrong
    all_goals cases Option.some.inj found <;> contradiction

private theorem closeNoBaseNeed {merge : OpaqueMerge.State} {bad : Bool} {clock : Nat} {part e next}
    (step : Fleet.Step (fleet (closeQuiet merge bad clock)) part e next)
    (demanded : CloseBaseNeed e) : False := by
  cases step
  case engine =>
    cases ‹Engine.V7.Step _ _ _ _› <;> try exact demanded
    all_goals first
    | (have current := (‹ParentDutyKey.current _ _›).1;
       rw [closeNoParent] at current; cases current)
    | (cases bad <;> contradiction)
    | (cases ‹Move _ _ _ _› <;> first | exact demanded | (cases bad <;> contradiction))
  case admission =>
    cases ‹Admission.Step _ _ _ _› <;> try exact demanded
    case reserve =>
      cases bad
      · exact closeNoCandidate (by assumption)
      · exact (Nat.lt_irrefl 1) (by assumption)
    case answer => exact closeGrantAnswered (by assumption) (by assumption)
    case release => exact closeNoRelease (by assumption) (by assumption)
  case work =>
    cases ‹WorkStep _ _ _ _› <;> try exact demanded
    case enqueue =>
      have ready := ‹EngineDuty.ready _ _›
      cases ‹DispatchDuty›
      · obtain ⟨_, _, absent, _⟩ := ready
        cases bad <;> cases absent
      · obtain ⟨_, _, _, _, _, _, _, _, absent, _⟩ := ready
        cases bad <;> cases absent
    all_goals cases bad <;> contradiction
  case terminal =>
    cases ‹TerminalStep _ _ _ _› <;> first | exact demanded | exact closeTerminalAnswered (by assumption) (by assumption)
  all_goals exact demanded

private theorem closeNoTimedNeed {merge : OpaqueMerge.State} {bad : Bool} {clock : Nat} {part e next}
    (step : TimedFleet.Step (closeQuiet merge bad clock).fleet part e next)
    (demanded : CloseTimedNeed e) : False := by
  cases step <;> try exact demanded
  case base => exact closeNoBaseNeed (by assumption) demanded
  case start =>
    cases ‹Fleet.Step _ _ _ _›
    exact ‹¬ LiveOrReplacing _ _› (closeLive (‹Fleet.State.engineGate _ (.retryArchitect _ _)›).2)
  case worker =>
    cases ‹Fleet.Step _ _ _ _›
    cases ‹Engine.V7.Step _ _ _ _›
    cases bad <;> contradiction
  case send => exact closeNoPending (by assumption)
  case timeout => exact closeNoPending (by assumption)
  case retire => exact closeNoPending (by assumption)
  case finishRelease =>
    cases ‹Fleet.Step _ _ _ _›
    cases bad <;> contradiction

private theorem closeNoAuditNeed {merge : OpaqueMerge.State} {bad : Bool} {clock : Nat} {part e next}
    (step : Audit.MoveWith (rules bad).fleet (closeQuiet merge bad clock).fleet part e next)
    (demanded : CloseTimedNeed e) : False := by
  cases bad <;> cases step <;> first
  | exact closeNoTimedNeed (by assumption) demanded
  | contradiction
  | exact demanded
  | exact closeTerminalAnswered (by assumption) (by assumption)
  | cases ‹Audit.CloseEvidenceWith _ _ _›

theorem closeNoObservedNeed {merge : OpaqueMerge.State} {bad : Bool} {clock : Nat} {part e next label}
    (step : RuleRunner.Step (rules bad) (closeQuiet merge bad clock) part e next)
    (seen : timedEvent e = some label) (demanded : CloseTimedNeed label) : False := by
  cases step <;> simp [timedEvent, RuleRunner.Event.capturedFleet, NativeDuties.Event.timedEvent] at seen
  case fleet =>
    subst label
    exact closeNoAuditNeed (by assumption) demanded
  case admission =>
    subst label
    cases ‹AdmissionControls.MoveWith _ _ _ _ _› <;> first
    | exact closeNoTimedNeed (by assumption) demanded
    | contradiction
    | cases ‹AdmissionControls.DispatchObservation _ _ _› <;> exact demanded
  case gap => cases bad <;> contradiction
  case parent =>
    subst label
    rcases ParentCapacityControls.originalMoves (by assumption) with native | ⟨_, observed⟩
    · exact closeNoTimedNeed native demanded
    · cases observed <;> exact demanded
  case dropChildFailureDuty | gapDropChildFailureDuty =>
    have disabled := (‹RuleRunner.ChildFailureDrop _ _ _ _ _›).fault
    cases bad <;> cases disabled
  case acceptReady => subst label; exact demanded
  case recoverReady => subst label; exact demanded
  case dutyInput =>
    cases ‹NativeDuties.Duty› <;> try simp at seen
    subst label
    exact demanded
  case duties =>
    cases ‹NativeDuties.Event› <;> first
    | assumption
    | (try simp at seen) <;> subst label <;> exact demanded
  case eligibility => subst label; exact demanded

theorem closeHandler {e} (handler : DaemonHandler e ∨ DispatchHandler e) : CloseTimedNeed e := by
  unfold DaemonHandler DispatchHandler at handler
  unfold CloseTimedNeed
  cases e <;> simp_all
  case base e =>
    unfold CloseBaseNeed
    cases e <;> try simp_all
    case admission action => cases action <;> simp_all
    case work action => cases action <;> simp_all
    case terminal action => cases action <;> simp_all
    case engine action =>
      cases action <;> simp_all
      case engine core => cases core <;> simp_all

end Engine.V7.Contracts.Proofs.R12a.ReadyClose

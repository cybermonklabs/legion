import Engine.Proofs.R9ADelivery.LateDeparture

namespace Engine.V7.Contracts.Proofs.R9ADelivery

open Engine.V6 TimedFleet

private def root : EscalationKey := ⟨0, 0⟩
private def reservation : Admission.Reservation := ⟨3, root, ⟨1, 0⟩, .needsGrant⟩
private def committed : Admission.Reply := .committed ⟨0, 2⟩
private def rootRow : Issue :=
  { row := ⟨.in_progress, true, ⟨2, 0⟩⟩, modeEpoch := 2,
    closeBasis := { issueRevision := 2, results := put (fun _ => none) ⟨0, 2⟩ (some .holds) } }

private structure IdleFleet (f : TimedFleet.State) : Prop where
  full : f.fleet.occupied.length = f.fleet.engine.capacity
  occupied : f.fleet.occupied = [reservation]
  grant : f.fleet.grants = put (fun _ => none) 3 (some reservation)
  reply : f.fleet.grantReplies 3 = some committed
  issues : (NativeDuties.world f).dispatch.issues = put (fun _ => none) 0 (some rootRow)
  release : f.fleet.release = .ready 0
  live : (NativeDuties.world f).daemon.attempts 3 = some ⟨root, .architect, .running⟩
  starts : f.starts = put (fun _ => none) 3 (some ⟨root, .architect, 1⟩)
  running : f.results 3 = some (.running 0)
  work : ∀ i req, (NativeDuties.world f).dispatch.work i req = none
  workRequests : ∀ id, f.fleet.workRequests id = none
  terminal : ∀ id, f.fleet.finalRequests id = none
  obligations : (NativeDuties.world f).dispatch.obligations = put (fun _ => none) 4 (some ⟨root, 0, 1⟩)
  nudged : (NativeDuties.world f).daemon.nudged 4 = some 1
  reports : ∀ id, (NativeDuties.world f).agents.reports id = none
  decisions : ∀ id, (NativeDuties.world f).agents.decisions id = none
  asks : ∀ id, (NativeDuties.world f).agents.personAskIntents id = none
  waits : ∀ i, (NativeDuties.world f).daemon.personWaits i = none
  parents : ∀ i, (NativeDuties.world f).dispatch.parents i = none
  pending : ∀ k, f.fleet.engine.pending k = none
  choices : ∀ k, f.fleet.engine.parentChoices k = none
  parentDecisions : ∀ k, f.fleet.engine.decisions k = none
  owed : ∀ k, f.fleet.engine.owed k = none

private theorem idleFleet (merge : OpaqueMerge.State) (n : Nat) : IdleFleet (timed ((staleAbortTail merge).state n)) := by
  constructor <;> try (intros; rfl)
  case issues =>
    funext id
    by_cases same : id = 0
    · subst id; rfl
    · change put (put (put (put (put (put (fun _ => none) 0 (some _)) 0 (some _))
        0 (some _)) 0 (some _)) 0 (some _)) 0 (some _) id = put (fun _ => none) 0 (some rootRow) id
      simp [put, same]
  case parents =>
    intro i
    change put (fun _ => none) 0 none i = none
    by_cases same : i = 0 <;> simp [put, same]

private theorem absent {α : Type} {a : Option α} (h : a = none) {x : α} (some : a = Option.some x) : False := by
  cases h.symm.trans some

private theorem putOnly {α : Type} {a : Table Nat α} {key id : Nat} {value found : α}
    (base : a = put (fun _ => none) key (some value)) (known : a id = some found) : id = key := by
  by_cases same : id = key
  · exact same
  · rw [base] at known
    simp [put, same] at known

/-- The timed selectors named by the active service obligations, not arbitrary external inputs. -/
def AbortTimedSelector (e : TimedFleet.Event) : Prop :=
  DaemonHandler e ∨ DispatchHandler e ∨ (∃ key id, e = .start key id) ∨
  (∃ id, e = .base (.engine (.engine (.commitAsk id)))) ∨
  (∃ id duty, e = .base (.work (.enqueue id duty)))

private theorem labelRoutes {label : RuleRunner.Event} {e : TimedFleet.Event}
    (actual : timedEvent label = some e) (service : AbortTimedSelector e) :
    label = .fleet e ∨ label = .gap (.fleet e) := by
  cases label <;> try contradiction
  case fleet actualEvent => exact Or.inl (congrArg RuleRunner.Event.fleet (Option.some.inj actual))
  case gap actualEvent =>
    cases actualEvent <;> try contradiction
    exact Or.inr (congrArg (fun x => RuleRunner.Event.gap (.fleet x)) (Option.some.inj actual))
  case eligibility =>
    simp [timedEvent, RuleRunner.Event.capturedFleet, RuleRunner.EligibilityVerdict.event] at actual
    subst e
    simp [AbortTimedSelector, DaemonHandler, DispatchHandler] at service
  case dutyInput selected _ =>
    cases selected <;> try contradiction
    have same := Option.some.inj actual
    subst e
    simp [AbortTimedSelector, DaemonHandler, DispatchHandler] at service
  case duties actualEvent =>
    cases actualEvent <;> try contradiction
    all_goals try (cases ‹NativeDuties.Duty› <;> try contradiction)
    all_goals
      have same := Option.some.inj actual
      subst e
      simp [AbortTimedSelector, DaemonHandler, DispatchHandler] at service
  all_goals
    have same := Option.some.inj actual
    subst e
    simp [AbortTimedSelector, DaemonHandler, DispatchHandler] at service

private theorem noAdmission {f : TimedFleet.State} {part : Part} {e : Admission.Action} {t : Admission.State}
    (idle : IdleFleet f) (service : AbortTimedSelector (.base (.admission e)))
    (move : Admission.Step f.fleet.admission part e t) : False := by
  cases move <;> simp [AbortTimedSelector, DaemonHandler, DispatchHandler] at service
  case reserve =>
    have room : f.fleet.occupied.length < f.fleet.engine.capacity := by assumption
    exact (Nat.lt_irrefl _) (idle.full ▸ room)
  case answer =>
    expose_names
    have same := putOnly idle.grant sent
    subst id
    cases idle.reply.symm.trans unanswered
  case release =>
    expose_names
    change r ∈ f.fleet.occupied at held
    rw [idle.occupied] at held
    have same := List.mem_singleton.mp held
    subst r
    rcases reason with ⟨why, refused⟩ | ⟨x, atIssue, bad⟩
    · cases idle.reply.symm.trans refused
    · have stored : (NativeDuties.world f).dispatch.issues 0 = some rootRow := by rw [idle.issues]; rfl
      have same := Option.some.inj (stored.symm.trans atIssue)
      subst x
      simp [rootRow] at bad
      exact bad rfl

private theorem noEngine {f : TimedFleet.State} {part : Part} {e : Engine.V7.Action} {t : Engine.V7.State}
    (idle : IdleFleet f) (service : AbortTimedSelector (.base (.engine e)))
    (move : Engine.V7.Step f.fleet.engine part e t) : False := by
  cases move <;> simp [AbortTimedSelector, DaemonHandler, DispatchHandler] at service
  case engine =>
    cases ‹Move _ _ _ _› <;> try solve | simp at service
    case wakePersonWait => exact absent (idle.waits _) (by assumption)
    case commitAsk => exact absent (idle.asks _) (by assumption)
    case nudgeArchitect =>
      expose_names
      have same := putOnly idle.obligations recorded
      subst id
      cases idle.nudged.symm.trans once
  case overdueChild => exact absent (idle.parents _) ‹ParentDutyKey.current _ _›.1
  case reportRepeatedFailure => exact absent (idle.parents _) ‹ParentDutyKey.current _ _›.1
  case commitDuty => exact absent (idle.pending _) (by assumption)
  case refuseStaleDuty => exact absent (idle.pending _) (by assumption)
  case rearmDuty => exact absent (idle.pending _) (by assumption)
  case commitParentChoice => exact absent (idle.choices _) (by assumption)
  case cancelParentChoice =>
    have no : ∀ k, (f.fleet.engine.owed k).isSome = false := by intro k; rw [idle.owed]; rfl
    cases (no _).symm.trans ‹(f.fleet.engine.owed _).isSome = true›
  case commitParentEffect => exact absent (idle.parentDecisions _) (by assumption)
  case stopForChild => exact absent (idle.choices _) (by assumption)

private theorem noWork {f : TimedFleet.State} {part : Part} {e : WorkAction} {t : WorkState}
    (idle : IdleFleet f) (service : AbortTimedSelector (.base (.work e))) (move : WorkStep f.fleet.work part e t) : False := by
  cases move <;> simp [AbortTimedSelector, DaemonHandler, DispatchHandler] at service
  case enqueue =>
    expose_names
    cases duty with
    | deliver report =>
      obtain ⟨_, _, present, _⟩ := ‹(DispatchDuty.deliver report).effect.ready _›
      exact absent (idle.reports report) present
    | commit issue k =>
      obtain ⟨id, _, _, _, _, _, _, _, authored, _⟩ := ‹(DispatchDuty.commit issue k).effect.ready _›
      exact absent (idle.decisions id) authored
  all_goals exact absent (idle.workRequests _) (by assumption)

private theorem notPending {s : TimedFleet.State} {id : Nat} {ticket : StartClock}
    (idle : IdleFleet s) (pending : s.pending id ticket) : False := by
  have same := putOnly idle.starts pending.1
  subst id
  cases idle.running.symm.trans pending.2.1

private theorem noTimed {s t : TimedFleet.State} {part : Part} {e : TimedFleet.Event}
    (idle : IdleFleet s) (service : AbortTimedSelector e) (step : TimedFleet.Step s part e t) : False := by
  cases step <;> try solve | simp [AbortTimedSelector, DaemonHandler, DispatchHandler] at service
  case base =>
    cases ‹Fleet.Step _ _ _ _› <;> try solve | simp [AbortTimedSelector, DaemonHandler, DispatchHandler] at service
    case admission => exact noAdmission idle service (by assumption)
    case engine => exact noEngine idle service (by assumption)
    case work => exact noWork idle service (by assumption)
    case terminal =>
      cases ‹TerminalStep _ _ _ _› <;> try solve | simp [AbortTimedSelector, DaemonHandler, DispatchHandler] at service
      all_goals exact absent (idle.terminal _) (by assumption)
  case start =>
    expose_names
    cases move
    cases ‹Engine.V7.Step _ _ (.retryArchitect _ _) _›
    expose_names
    have sameIssue := putOnly idle.issues found
    have actual : (NativeDuties.world s).dispatch.issues 0 = some rootRow := by rw [idle.issues]; rfl
    rw [sameIssue] at found
    have sameRow := Option.some.inj (actual.symm.trans found)
    subst x
    have eq : key = root := current.trans (by rw [sameIssue]; rfl)
    subst key
    exact unique ⟨3, ⟨root, .architect, .running⟩, idle.live, rfl, rfl, Or.inl rfl⟩
  case worker =>
    cases ‹Fleet.Step _ _ _ _›
    cases ‹Engine.V7.Step _ _ (.workerIntent _ _) _›
    exact absent (idle.work _ _) (by assumption)
  case send => exact notPending idle (by assumption)
  case timeout => exact notPending idle (by assumption)
  case retire => exact notPending idle (by assumption)
  case finishRelease =>
    cases ‹Fleet.Step _ _ _ _›
    cases idle.release.symm.trans (by assumption : s.fleet.release = .active _)

private theorem noPlain {s t : RuleRunner.State} {part : Part} {e : TimedFleet.Event}
    (idle : IdleFleet s.fleet) (service : AbortTimedSelector e)
    (step : RuleRunner.Step Original s part (.fleet e) t) : False := by
  cases step
  case fleet => exact noTimed idle service (Audit.originalStep (by assumption))
  case admission =>
    cases ‹AdmissionControls.MoveWith _ _ _ _ _› <;> first
    | exact noTimed idle service (by assumption)
    | contradiction
    | (cases ‹AdmissionControls.DispatchObservation _ _ _› <;> simp [AbortTimedSelector, DaemonHandler, DispatchHandler] at service)
  case parent =>
    rcases ParentCapacityControls.originalMoves ‹ParentCapacityControls.MoveWith _ _ _ _ _› with raw | ⟨_, observed⟩
    · exact noTimed idle service raw
    · cases observed <;> simp [AbortTimedSelector, DaemonHandler, DispatchHandler] at service

private theorem gapRequiresCursor {s t : RuleRunner.State} {part e}
    (step : RuleRunner.Step Original s part (.gap e) t) : ∃ cursor, s.gap = some cursor := by
  cases step
  exact ⟨_, by assumption⟩

/-- Neither the incumbent nor the existing row can provide a recurring ordinary handler on this tail. -/
theorem staleAbortExcludesTimedServices (merge : OpaqueMerge.State) (n : Nat) {part label e next}
    (tag : AbortTimedSelector e) (known : timedEvent label = some e)
    (step : RuleRunner.Step Original ((staleAbortTail merge).state n) part label next) : False := by
  rcases labelRoutes known tag with rfl | rfl
  · exact noPlain (idleFleet merge n) tag step
  · obtain ⟨_, tracked⟩ := gapRequiresCursor step
    cases tracked

#print axioms AbortTimedSelector
#print axioms staleAbortExcludesTimedServices

end Engine.V7.Contracts.Proofs.R9ADelivery

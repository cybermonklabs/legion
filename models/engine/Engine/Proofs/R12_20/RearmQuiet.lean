import Engine.Proofs.R12_20.RearmPrefix

/-!
# R12 row 20, rearm: fairness of both full runs

Every service selected by `Temporal` is disabled at every tail sample of both
runs, except the mutant's own stuttering episode 1 enqueue, which its tail
takes at every even sample. The proofs follow the audited one-slot tail of
`Engine.Proofs.R12b.ParentHistory`; the differences are the decided and
applied episode 0 choice and, on the Original arm, the paid, delivered and
received episode 1 duty.
-/

namespace Engine.V7.Proofs.R12_20.Rearm

open Engine.V6 Contracts TimedFleet
open Engine.V7.Proofs.R12b.ParentTrace Engine.V7.Proofs.R12b.ReplayTrace
open Engine.V7.Contracts.FairContinuation Engine.V7.Contracts.Proofs.R12a2

/-- Names that survive the shadowing binders of `expose_names`. -/
abbrev zeroKey : ParentDutyKey := duty
abbrev rootKey : EscalationKey := key

def settledState (merge : OpaqueMerge.State) (faulty : Bool) : RuleRunner.State :=
  if faulty then applied merge else rearmDelivered merge

def tailPoint (merge : OpaqueMerge.State) (faulty : Bool) (n : Nat) : RuleRunner.State :=
  R12b.atClock (settledState merge faulty) (2 + n)

def tailMail (faulty : Bool) : RuleRunner.SenderState := if faulty then parentTailMail false else rearmMail

def armRules (faulty : Bool) : Rules := { parent := if faulty then .dropsOverdueChildDuty else .original }

def tailPulse (faulty : Bool) (event : RuleRunner.Event) : Prop :=
  faulty = true ∧ event = .fleet rearmEnqueue

theorem tailSlotKey {merge faulty n k}
    (held : (fleet (tailPoint merge faulty n)).hasAdmittedSlot k) : k = rootKey := by
  obtain ⟨res, member, same, _⟩ := held
  have singleton : res ∈ [⟨3, rootKey, ⟨1, 0⟩, .needsGrant⟩] := by cases faulty <;> exact member
  have only := List.mem_singleton.mp singleton
  subst res
  exact same.symm

theorem tailCurrent (merge : OpaqueMerge.State) (faulty : Bool) (n : Nat) (k : ParentDutyKey)
    (parentKey : k.parent = rootKey) (childKey : k.child = ⟨1, 0⟩) (generation : k.linkGeneration = 0 := by rfl) :
    k.current (world (tailPoint merge faulty n)) := by
  cases faulty <;> exact deliveredCurrent merge k parentKey childKey generation

theorem tailNoIdleOffer (merge : OpaqueMerge.State) (faulty : Bool) (n : Nat) (k : EscalationKey) :
    ¬ NativeChoice.idleScope (tailPoint merge faulty n).fleet k := by
  intro idle
  exact noIdleScope idle (by cases faulty <;> rfl) (by cases faulty <;> rfl) (by cases faulty <;> rfl)

theorem tailNoSilentReplacement (merge : OpaqueMerge.State) (faulty : Bool) (n id attempt : Nat)
    {t : RuleRunner.State} :
    ¬ RuleRunner.Step (armRules faulty) (tailPoint merge faulty n) .daemon (.replaceSilent id attempt) t := by
  intro move
  cases move
  obtain ⟨_, recorded⟩ : ∃ owed, (world (tailPoint merge faulty n)).dispatch.obligations id = some owed :=
    ⟨_, by assumption⟩
  cases faulty <;> cases recorded

#print axioms tailSlotKey
#print axioms tailCurrent
#print axioms tailNoIdleOffer
#print axioms tailNoSilentReplacement

theorem onlyTailPending {merge faulty n k clock}
    (sent : (fleet (tailPoint merge faulty n)).engine.pending k = some clock) :
    k = zeroKey ∨ (faulty = false ∧ k = rearmKey) := by
  by_cases first : k = zeroKey
  · exact Or.inl first
  · cases faulty
    · by_cases second : k = rearmKey
      · exact Or.inr ⟨rfl, second⟩
      · change put (put (fun _ => (none : Option ParentDuty)) zeroKey (some ⟨1, 2⟩)) rearmKey
          (some ⟨2 + 0, 2 + 0 + 1⟩) k = some clock at sent
        simp [put, first, second] at sent
    · change put (fun _ => (none : Option ParentDuty)) zeroKey (some ⟨1, 2⟩) k = some clock at sent
      simp [put, first] at sent

theorem onlyTailOwed {merge faulty n k clock}
    (sent : (fleet (tailPoint merge faulty n)).engine.owed k = some clock) :
    k = zeroKey ∨ (faulty = false ∧ k = rearmKey) := by
  by_cases first : k = zeroKey
  · exact Or.inl first
  · cases faulty
    · by_cases second : k = rearmKey
      · exact Or.inr ⟨rfl, second⟩
      · change put (put (fun _ => (none : Option ParentDuty)) zeroKey (some ⟨1, 2⟩)) rearmKey
          (some rearmEntry) k = some clock at sent
        simp [put, first, second] at sent
    · change put (fun _ => (none : Option ParentDuty)) zeroKey (some ⟨1, 2⟩) k = some clock at sent
      simp [put, first] at sent

theorem onlyTailChoice {merge faulty n k c}
    (sent : (fleet (tailPoint merge faulty n)).engine.parentChoices k = some c) : k = zeroKey := by
  by_cases first : k = zeroKey
  · exact first
  · have check : put (fun _ => (none : Option ParentChoice)) zeroKey (some waitChoice) k = some c := by
      cases faulty <;> exact sent
    simp [put, first] at check

theorem onlyTailDecision {merge faulty n k d}
    (decided : (fleet (tailPoint merge faulty n)).engine.decisions k = some d) : k = zeroKey := by
  by_cases first : k = zeroKey
  · exact first
  · have check : put (fun _ => (none : Option ParentDecision)) zeroKey (some (.waitUntil 2)) k = some d := by
      cases faulty <;> exact decided
    simp [put, first] at check

#print axioms onlyTailPending
#print axioms onlyTailOwed
#print axioms onlyTailChoice
#print axioms onlyTailDecision

theorem tailMailNotOffered (faulty : Bool) (req : RuleRunner.RequestRef) : (tailMail faulty).offered req = none := by
  have base : ∀ r, (parentTailMail false).offered r = none := by
    show ∀ r, (CloseMail.received (CloseMail.received {} (.grant 3) (.grant (.committed ⟨0, 2⟩))) (.parent zeroKey)
      (.parentCommitted ⟨1, 2⟩)).offered r = none
    exact CloseMail.receivedClearsOffers (CloseMail.receivedClearsOffers (fun _ => rfl))
  cases faulty
  · show (CloseMail.received (parentTailMail false) rearmRequest rearmReply).offered req = none
    exact CloseMail.receivedClearsOffers base req
  · exact base req

theorem tailNoUnreadDelivery (merge : OpaqueMerge.State) (faulty : Bool) (n attempt : Nat)
    (which : NativeDuties.Duty) {next fleet finalization} :
    ¬ NativeDuties.Step (tailPoint merge faulty n).native.duties (tailPoint merge faulty n).fleet
      (tailPoint merge faulty n).native.finalization .daemon (.delivery which attempt) next fleet finalization := by
  intro offered
  cases offered
  expose_names
  cases which with
  | work id =>
    obtain ⟨owed, found, _⟩ := openDuty
    cases faulty <;> cases found
  | refusal id =>
    obtain ⟨owed, found, _⟩ := openDuty
    cases faulty <;> cases found
  | parent childDuty =>
    obtain ⟨parentKey, _, ⟨entry, found⟩, undecided, _⟩ := openDuty
    by_cases first : childDuty = zeroKey
    · subst first
      cases faulty <;> cases undecided
    · cases faulty
      · by_cases second : childDuty = rearmKey
        · subst second
          rw [← parentKey] at reader
          have authority : some 3 = some attempt := reader.1
          have same := Option.some.inj authority
          subst same
          have known : (tailPoint merge false n).native.duties.reads (.parent rearmKey, 3) = some rootKey := rfl
          have mismatch : some rootKey = none := known.symm.trans fresh.1
          cases mismatch
        · have check : put (put (fun _ => (none : Option ParentDuty)) zeroKey (some ⟨1, 2⟩)) rearmKey
              (some rearmEntry) childDuty = some entry := found
          simp [put, first, second] at check
      · have check : put (fun _ => (none : Option ParentDuty)) zeroKey (some ⟨1, 2⟩) childDuty = some entry := found
        simp [put, first] at check

#print axioms tailMailNotOffered
#print axioms tailNoUnreadDelivery

theorem tailCurrentKey {merge : OpaqueMerge.State} {faulty : Bool} {n : Nat} {k : ParentDutyKey} {clock : Nat}
    (cause : k.cause = .childOverdue)
    (current : k.current (world (tailPoint merge faulty n)))
    (episode : (fleet (tailPoint merge faulty n)).engine.firstOrRearmed k clock) :
    k = zeroKey ∨ k = rearmKey := by
  obtain ⟨link, parentRow, childRow, parentFound, childFound, parentKey, childCurrent, _, _, generation⟩ := current
  have parentLink : put (put (fun _ : IssueId => (none : Option IssueId)) 0 none) 1 (some 0) k.child.issue =
      some k.parent.issue := by cases faulty <;> exact link
  have childId : k.child.issue = 1 := by
    by_cases atId : k.child.issue = 1
    · exact atId
    · simp [put, atId] at parentLink
  have parentId : k.parent.issue = 0 := by
    rw [childId] at parentLink
    exact (Option.some.inj parentLink).symm
  have p : parentRow = rootIssue := by
    rw [parentId] at parentFound
    have found : some rootIssue = some parentRow := by cases faulty <;> exact parentFound
    exact (Option.some.inj found).symm
  have c : childRow = childIssue := by
    rw [childId] at childFound
    have found : some childIssue = some childRow := by cases faulty <;> exact childFound
    exact (Option.some.inj found).symm
  have zeroOrOne : k.episode = 0 ∨ k.episode = 1 := by
    rcases episode with first | ⟨j, earlier, next, previous, _⟩
    · exact Or.inl first
    · have check : put (fun _ => (none : Option ParentDecision)) zeroKey (some (.waitUntil 2))
          { k with episode := j } = some (.waitUntil earlier) := by cases faulty <;> exact previous
      by_cases same : ({ k with episode := j } : ParentDutyKey) = zeroKey
      · have jzero : j = 0 := congrArg ParentDutyKey.episode same
        subst jzero
        exact Or.inr next
      · simp [put, same] at check
  subst parentRow childRow
  have sameParent : k.parent = rootKey := by rw [← parentKey, parentId]; rfl
  have sameChild : k.child = ⟨1, 0⟩ := by rw [← childCurrent, childId]; rfl
  have sameGeneration : k.linkGeneration = 0 := by cases faulty <;> exact generation
  rcases k with ⟨pk, ck, role, issueEpisode, incumbent⟩
  change pk = rootKey at sameParent
  change ck = ⟨1, 0⟩ at sameChild
  change role = .childOverdue at cause
  change issueEpisode = 0 ∨ issueEpisode = 1 at zeroOrOne
  change incumbent = 0 at sameGeneration
  subst pk ck role incumbent
  rcases zeroOrOne with rfl | rfl
  · exact Or.inl rfl
  · exact Or.inr rfl

#print axioms tailCurrentKey

theorem tailAdmittedLive {merge faulty n k}
    (held : (fleet (tailPoint merge faulty n)).hasAdmittedSlot k) :
    LiveOrReplacing (world (tailPoint merge faulty n)) k := by
  have same := tailSlotKey held
  subst k
  cases faulty <;> exact ⟨3, ⟨rootKey, .architect, .running⟩, rfl, rfl, rfl, Or.inl rfl⟩

theorem tailRunningArchitect {merge faulty n id a}
    (found : (world (tailPoint merge faulty n)).daemon.attempts id = some a) :
    id = 3 ∧ a = ⟨rootKey, .architect, .running⟩ := by
  cases faulty <;> exact onlyArchitectAttempt merge id a found

theorem tailNoPending (merge : OpaqueMerge.State) (faulty : Bool) (n id : Nat) (ticket : StartClock) :
    ¬ (tailPoint merge faulty n).fleet.pending id ticket := by
  intro pending
  have attempt := pending.2.2
  obtain ⟨sameId, shape⟩ := tailRunningArchitect attempt
  cases congrArg Attempt.phase shape

theorem tailNoRelease {merge faulty n res} (held : res ∈ (fleet (tailPoint merge faulty n)).occupied)
    (reason : (∃ why, (fleet (tailPoint merge faulty n)).grantReplies res.id = some (.refused why)) ∨
      ∃ row, (world (tailPoint merge faulty n)).dispatch.issues res.key.issue = some row ∧
        (row.key res.key.issue ≠ res.key ∨ row.row.status = .done ∨ row.row.status = .backlog ∨
          row.row.status = .icebox ∨ row.row.status = .triage)) : False := by
  have known : res ∈ [⟨3, rootKey, ⟨1, 0⟩, .needsGrant⟩] := by cases faulty <;> exact held
  have exactRes := List.mem_singleton.mp known
  subst res
  rcases reason with ⟨why, denied⟩ | ⟨row, found, ended⟩
  · cases faulty <;> cases denied
  · have found' : some rootIssue = some row := by cases faulty <;> exact found
    have same := Option.some.inj found'
    subst row
    rcases ended with stale | done | stopped | suspended | triage
    · exact stale rfl
    · cases done
    · cases stopped
    · cases suspended
    · cases triage

#print axioms tailAdmittedLive
#print axioms tailRunningArchitect
#print axioms tailNoPending
#print axioms tailNoRelease

theorem tailDaemonBase {merge faulty n action next}
    (step : Fleet.Step (fleet (tailPoint merge faulty n)) .daemon action next)
    (guard : (tailPoint merge faulty n).fleet.baseGuard action)
    (selected : DaemonHandler (.base action) ∨ ∃ id req, action = .work (.enqueue id req)) :
    tailPulse faulty (.fleet (.base action)) := by
  rcases selected with handler | ⟨_, _, rfl⟩
  · cases action <;> try cases handler
    case admission event =>
      cases event <;> try cases handler
      case reserve =>
        cases step
        cases ‹Admission.Step _ _ _ _›
        have free := (by assumption : (fleet (tailPoint merge faulty n)).occupied.length <
          (fleet (tailPoint merge faulty n)).engine.capacity)
        cases faulty <;> exact (Nat.lt_irrefl 1 free).elim
      case release =>
        cases step
        cases ‹Admission.Step _ _ _ _›
        exact (tailNoRelease (by assumption) (by assumption)).elim
    case engine event =>
      cases event <;> try cases handler
      case enqueue pkey =>
        cases step
        cases ‹V7.Step _ _ _ _›
        case overdueChild =>
          expose_names
          rcases tailCurrentKey (merge := merge) (faulty := faulty) (n := n) cause current episode with rfl | rfl
          · cases faulty <;> cases new
          · cases faulty
            · cases new
            · exact ⟨rfl, rfl⟩
        case reportRepeatedFailure =>
          expose_names
          cases faulty <;> cases recorded
      case engine e =>
        cases e <;> try cases handler
        case wakePersonWait issue =>
          obtain ⟨id, ask, row, registration, answer, _⟩ := guard
          cases faulty <;> cases answer
        case nudgeArchitect id =>
          cases step
          cases ‹V7.Step _ _ _ _›
          cases ‹Move _ _ _ _›
          expose_names
          cases faulty <;> cases recorded
  · cases step
    cases ‹WorkStep _ _ _ _›
    expose_names
    cases ‹DispatchDuty› with
    | deliver id => obtain ⟨_, _, found, _⟩ := ready; cases faulty <;> cases found
    | commit id decision => obtain ⟨_, _, _, found, _⟩ := ready; cases faulty <;> cases found

def tailDaemonTimed : TimedFleet.Event → Prop
  | .start .. => True
  | .base action => DaemonHandler (.base action) ∨ ∃ id req, action = .work (.enqueue id req)
  | event => DaemonHandler event

theorem tailTimedOffer {merge faulty n e t}
    (move : TimedFleet.Step (tailPoint merge faulty n).fleet .daemon e t)
    (selected : tailDaemonTimed e) : tailPulse faulty (.fleet e) := by
  cases move
  case base => exact tailDaemonBase (by assumption) (by assumption) selected
  case start =>
    cases ‹Fleet.Step _ _ _ _›
    expose_names
    have held := (‹_ ∧ (fleet (tailPoint merge faulty n)).hasAdmittedSlot _›).2
    exact (unique (tailAdmittedLive held)).elim
  case worker =>
    expose_names
    cases move
    have worker := (‹V7.Step _ _ _ _›).workerIntentStampsTurn
    obtain ⟨_, _, _, _, committed, _, _, _⟩ := worker
    cases faulty <;> cases committed
  case send => exact (tailNoPending _ _ _ _ _ (by assumption)).elim
  case timeout => exact (tailNoPending _ _ _ _ _ (by assumption)).elim
  case retire => exact (tailNoPending _ _ _ _ _ (by assumption)).elim
  case finishRelease =>
    obtain ⟨_, actor⟩ : ∃ who, (tailPoint merge faulty n).fleet.releaseActor = some who :=
      ⟨_, by assumption⟩
    cases faulty <;> cases actor
  all_goals cases selected

theorem tailTimedIsSelected {e : TimedFleet.Event} (h : DaemonHandler e) : tailDaemonTimed e := by
  cases e <;> first | exact h | exact Or.inl h | trivial

theorem tailOwnsTimedOffer {merge faulty n event t e}
    (move : RuleRunner.Step (armRules faulty) (tailPoint merge faulty n) .daemon event t)
    (timed : timedEvent event = some e) (selected : tailDaemonTimed e) : tailPulse faulty event := by
  cases move <;> try simp [timedEvent, RuleRunner.Event.capturedFleet] at timed
  case fleet =>
    subst e
    exact tailTimedOffer (Audit.originalStep (by assumption)) selected
  case admission =>
    subst e
    cases ‹AdmissionControls.MoveWith _ _ _ _ _› <;> first
      | exact tailTimedOffer (by assumption) selected
      | contradiction
  case parent =>
    subst e
    cases ‹ParentCapacityControls.MoveWith _ _ _ _ _› <;> first
      | exact tailTimedOffer (by assumption) selected
      | exact ⟨by cases faulty <;> first | rfl | contradiction, rfl⟩
      | (cases faulty <;> contradiction)
  case gap =>
    obtain ⟨_, tracked⟩ : ∃ cursor, (tailPoint merge faulty n).gap = some cursor := ⟨_, by assumption⟩
    cases faulty <;> cases tracked
  case dropChildFailureDuty => cases faulty <;> cases (‹RuleRunner.ChildFailureDrop _ _ _ _ _›).fault
  case gapDropChildFailureDuty =>
    obtain ⟨_, tracked⟩ : ∃ cursor, (tailPoint merge faulty n).gap = some cursor := ⟨_, by assumption⟩
    cases faulty <;> cases tracked
  case acceptReady => subst e; exact False.elim selected
  case recoverReady => subst e; exact False.elim selected
  case dutyInput =>
    cases ‹NativeDuties.Duty› <;> try simp at timed
    subst e
    exact False.elim selected
  case duties =>
    cases ‹NativeDuties.Event› <;> try dsimp [timedEvent, RuleRunner.Event.capturedFleet, NativeDuties.Event.timedEvent] at timed
    all_goals try (cases ‹NativeDuties.Duty› <;>
      dsimp [timedEvent, RuleRunner.Event.capturedFleet, NativeDuties.Event.timedEvent] at timed)
    all_goals try contradiction
    all_goals try subst e
    all_goals first | exact False.elim selected |
      exact False.elim (selected.elim (fun h => h) (by rintro ⟨_, _, h⟩; cases h))

#print axioms tailDaemonBase
#print axioms tailTimedOffer
#print axioms tailTimedIsSelected
#print axioms tailOwnsTimedOffer

theorem tailGrantAnswered {merge faulty n id res}
    (sent : (fleet (tailPoint merge faulty n)).grants id = some res) :
    (fleet (tailPoint merge faulty n)).grantReplies id ≠ none := by
  by_cases same : id = 3
  · subst id; cases faulty <;> intro missing <;> cases missing
  · cases faulty <;> change put (fun _ => (none : Option Admission.Reservation)) 3
      (some ⟨3, rootKey, ⟨1, 0⟩, .needsGrant⟩) id = some res at sent
    all_goals simp [put, same] at sent

theorem tailDispatchBase {merge faulty n action next}
    (step : Fleet.Step (fleet (tailPoint merge faulty n)) .dispatch action next)
    (selected : DispatchHandler (.base action) ∨
      ∃ id, action = .engine (.engine (.commitAsk id))) : False := by
  rcases selected with handler | ⟨id, rfl⟩
  · cases action <;> try cases handler
    case admission event =>
      cases event <;> try cases handler
      cases step
      cases ‹Admission.Step _ _ _ _›
      exact tailGrantAnswered (by assumption) (by assumption)
    case work event =>
      cases event <;> try cases handler
      cases step
      cases ‹WorkStep _ _ _ _› <;> expose_names <;> cases faulty <;> cases sent
    case terminal event =>
      cases event <;> try cases handler
      cases step
      cases ‹TerminalStep _ _ _ _› <;> expose_names <;> cases faulty <;> cases sent
    case engine event =>
      cases event <;> try cases handler
      all_goals cases step
      all_goals cases ‹V7.Step _ _ _ _›
      case commitDuty =>
        expose_names
        rcases onlyTailPending sent with rfl | ⟨rfl, rfl⟩
        · cases faulty <;> cases fresh
        · cases fresh
      case refuseStaleDuty =>
        expose_names
        rcases onlyTailPending sent with rfl | ⟨rfl, rfl⟩
        · exact stale (tailCurrent merge faulty n zeroKey rfl rfl)
        · exact stale (tailCurrent merge false n rearmKey rfl rfl)
      case rearmDuty =>
        expose_names
        cases faulty <;> cases refused
      case commitParentChoice =>
        expose_names
        have same := onlyTailChoice sent
        subst same
        cases faulty <;> cases fresh
      case commitParentEffect =>
        expose_names
        have same := onlyTailDecision decided
        subst same
        cases faulty <;> cases unapplied
      case cancelParentChoice =>
        expose_names
        obtain ⟨clock, found⟩ := Option.isSome_iff_exists.mp received
        rcases onlyTailOwed found with rfl | ⟨rfl, rfl⟩
        · exact stale (tailCurrent merge faulty n zeroKey rfl rfl)
        · exact stale (tailCurrent merge false n rearmKey rfl rfl)
      case stopForChild =>
        expose_names
        have same := onlyTailChoice sent
        subst same
        cases faulty <;> cases fresh
  · cases step
    cases ‹V7.Step _ _ _ _›
    cases ‹Move _ _ _ _›
    expose_names
    by_cases same : id = 2
    · subst id; cases faulty <;> cases fresh
    · cases faulty <;> change put (fun _ => (none : Option PersonAsk)) 2 (some askRecord) id = some ask at authored
      all_goals simp [put, same] at authored

#print axioms tailGrantAnswered
#print axioms tailDispatchBase

theorem tailActiveLedger (merge : OpaqueMerge.State) (faulty : Bool) (n i : Nat) :
    ∃ mode, ((tailPoint merge faulty n).native.drain.ledger (tailPoint merge faulty n).fleet i).phase =
      .active mode := by
  let s := tailPoint merge faulty n
  change ∃ mode, (s.native.drain.ledger s.fleet i).phase = .active mode
  have noControl : s.native.drain.control i = none := by cases faulty <;> rfl
  unfold NativeDrain.State.ledger
  rw [noControl]
  cases (NativeDrain.world s.fleet).dispatch.issues i <;> exact ⟨_, rfl⟩

theorem tailNoDrain {merge faulty n i old target}
    (draining : ((tailPoint merge faulty n).native.drain.ledger
      (tailPoint merge faulty n).fleet i).phase = .draining old target) : False := by
  obtain ⟨mode, active⟩ := tailActiveLedger merge faulty n i
  cases active.symm.trans draining

theorem tailScopedQuiet (merge : OpaqueMerge.State) (faulty : Bool) (n : Nat) (e : RuleRunner.Event) :
    ¬ R12b.scopedDispatchSelected (tailPoint merge faulty n) e := by
  rintro (⟨i, epoch, addr, source, ⟨a, b, phase⟩, _⟩ | ⟨i, epoch, source, attached, _⟩ |
    ⟨i, epoch, dutyId, disp, _, record⟩ | ⟨id, decision, rejected, _⟩ |
    ⟨i, attempt, source, successor, _, cancellation⟩)
  · exact tailNoDrain phase
  · cases faulty <;> cases attached
  · obtain ⟨_, _, _, _, target, phase, _⟩ := record
    exact tailNoDrain phase
  · obtain ⟨_, _, known, _⟩ := rejected.1
    cases faulty <;> cases known
  · obtain ⟨_, ⟨a, b, phase⟩⟩ := cancellation.1
    exact tailNoDrain phase

theorem tailRecordedReply {merge faulty n req}
    (nonWork : ∀ id, req ≠ .work id)
    (recorded : RuleRunner.RequestRecorded (tailPoint merge faulty n) req) :
    (tailMail faulty).reply req ≠ none := by
  cases req with
  | work id => exact (nonWork id rfl).elim
  | grant id =>
    by_cases same : id = 3
    · subst id; cases faulty <;> intro missing <;> cases missing
    · have noRecord : (fleet (tailPoint merge faulty n)).grants id = none := by
        cases faulty <;> change put (fun _ => (none : Option Admission.Reservation)) 3 (some _) id = none <;>
          simp [put, same]
      exact (recorded noRecord).elim
  | terminal id => cases faulty <;> exact (recorded rfl).elim
  | parent childDuty =>
    cases found : (fleet (tailPoint merge faulty n)).engine.pending childDuty with
    | none => exact (recorded found).elim
    | some clock =>
      rcases onlyTailPending found with rfl | ⟨rfl, rfl⟩
      · cases faulty <;> intro missing <;> cases missing
      · intro missing; cases missing

theorem tailSenderQuiet (merge : OpaqueMerge.State) (faulty : Bool) (n : Nat)
    {p action next} (step : RuleRunner.SenderStep (tailPoint merge faulty n) (tailMail faulty) p action next) :
    ¬ R12b.senderSelected action := by
  intro selected
  cases step <;> try cases selected
  case offer => exact tailRecordedReply (by assumption) (by assumption) (by assumption)
  case receive => exact tailRecordedReply (by assumption) (by assumption) (by assumption)
  case retry => exact tailRecordedReply (by assumption) (by assumption) (by assumption)
  case arrive =>
    expose_names
    have empty : (tailMail faulty).offered req = none := tailMailNotOffered faulty req
    cases empty.symm.trans offered

#print axioms tailActiveLedger
#print axioms tailNoDrain
#print axioms tailScopedQuiet
#print axioms tailRecordedReply
#print axioms tailSenderQuiet

theorem tailNoRetirement {merge faulty n id a row}
    (found : (world (tailPoint merge faulty n)).daemon.attempts id = some a)
    (current : (world (tailPoint merge faulty n)).dispatch.issues a.key.issue = some row)
    (stale : a.key.epoch < row.row.basis.epoch ∨ (tailPoint merge faulty n).staleNativeIncumbent id a) :
    False := by
  obtain ⟨sameId, rfl⟩ := tailRunningArchitect found
  subst id
  have sameRow : rootIssue = row := by cases faulty <;> exact Option.some.inj current
  subst row
  rcases stale with older | native
  · exact Nat.lt_irrefl 0 older
  · obtain ⟨_, _, _, ticket, epoch, _, _, _, stamp, below⟩ := native
    have exactEpoch : epoch = 0 := by
      cases faulty <;> exact congrArg OpaqueModeDrain.Effect.epoch (Option.some.inj stamp).symm
    subst epoch
    cases faulty <;> exact Nat.lt_irrefl 0 below

theorem tailDaemonQuiet (merge : OpaqueMerge.State) (faulty : Bool) (n : Nat)
    {e next} (step : RuleRunner.Step (armRules faulty) (tailPoint merge faulty n) .daemon e next)
    (selected : R12b.daemonSelected e) : tailPulse faulty e := by
  rcases selected with ⟨timed, label, handler⟩ | ⟨k, id, label⟩ | ⟨id, request, label⟩ | localEvent
  · exact tailOwnsTimedOffer step label (tailTimedIsSelected handler)
  · exact tailOwnsTimedOffer step label trivial
  · exact tailOwnsTimedOffer step label (Or.inr ⟨id, request, rfl⟩)
  cases e <;> try (change False at localEvent; contradiction)
  case gap event =>
    cases event <;> try (change False at localEvent; contradiction)
    all_goals cases step
    all_goals obtain ⟨_, found⟩ : ∃ cursor, (tailPoint merge faulty n).gap = some cursor := ⟨_, by assumption⟩
    all_goals cases faulty <;> cases found
  case request event =>
    cases event <;> try (change False at localEvent; contradiction)
    all_goals cases step
    all_goals obtain ⟨_, found⟩ : ∃ cursor, (tailPoint merge faulty n).request = some cursor := ⟨_, by assumption⟩
    all_goals cases faulty <;> cases found
  case queueExpired => cases step; exact (tailNoPending _ _ _ _ _ (by assumption)).elim
  case workerClock event =>
    cases event <;> try (change False at localEvent; contradiction)
    all_goals cases step
    all_goals cases ‹NativeWorker.Step _ _ _ _ _ _ _ _ _›
    all_goals obtain ⟨id, worker, found⟩ : ∃ id worker,
      (world (tailPoint merge faulty n)).daemon.attempts id = some ⟨worker, .worker, .running⟩ :=
        ⟨_, _, by assumption⟩
    all_goals have impossible := (tailRunningArchitect found).2
    all_goals cases impossible
  case replaceSilent => exact (tailNoSilentReplacement merge faulty n _ _ step).elim
  case drain event =>
    cases event <;> try (change False at localEvent; contradiction)
    cases step
    cases ‹NativeDrain.Step _ _ _ _ _ _›
    obtain ⟨_, old, target, phase⟩ := (‹NativeDrain.InDrain _ _ _›)
    exact (tailNoDrain (merge := merge) (faulty := faulty) (n := n) phase).elim
  case retireOlder => cases step; exact (tailNoRetirement (by assumption) (by assumption) (by assumption)).elim
  case recoverReady =>
    cases step
    obtain ⟨id, frame, found⟩ : ∃ id frame, (tailPoint merge faulty n).native.savedReady id = some frame :=
      ⟨_, _, by assumption⟩
    cases faulty <;> cases found
  case retireReady =>
    cases step
    obtain ⟨id, frame, found⟩ : ∃ id frame, (tailPoint merge faulty n).native.savedReady id = some frame :=
      ⟨_, _, by assumption⟩
    cases faulty <;> cases found
  case applyCarriedWorkerNudge =>
    cases step
    obtain ⟨attempt, owed, stamp, enabled⟩ : ∃ attempt owed stamp,
      (tailPoint merge faulty n).carriedWorkerNudgeEnabled attempt owed stamp := ⟨_, _, _, by assumption⟩
    obtain ⟨_, tracked, _⟩ := enabled
    cases faulty <;> cases tracked

#print axioms tailNoRetirement
#print axioms tailDaemonQuiet

def tailDispatchTimed : TimedFleet.Event → Prop
  | .base action => DispatchHandler (.base action) ∨ ∃ id, action = .engine (.engine (.commitAsk id))
  | event => DispatchHandler event

theorem tailNativeDispatchTimed {merge faulty n event t}
    (edge : TimedFleet.Step (tailPoint merge faulty n).fleet .dispatch event t)
    (selected : tailDispatchTimed event) : False := by
  cases edge
  exact tailDispatchBase (by assumption) selected

theorem tailDispatchTimedOffer {merge faulty n e t event}
    (edge : RuleRunner.Step (armRules faulty) (tailPoint merge faulty n) .dispatch e t)
    (label : timedEvent e = some event) (selected : tailDispatchTimed event) : False := by
  cases edge <;> try dsimp [timedEvent, RuleRunner.Event.capturedFleet, NativeDuties.Event.timedEvent] at label <;>
    try contradiction
  case fleet =>
    cases label
    exact tailNativeDispatchTimed (Audit.originalStep (by assumption)) selected
  case admission =>
    cases label
    cases ‹AdmissionControls.MoveWith _ _ _ _ _› <;> first
      | exact tailNativeDispatchTimed (by assumption) selected
      | (cases ‹AdmissionControls.DispatchObservation _ _ _› <;> exact selected.elim (fun h => h)
          (by rintro ⟨_, h⟩; cases h))
      | contradiction
  case parent =>
    cases label
    cases ‹ParentCapacityControls.MoveWith _ _ _ _ _› <;> first
      | exact tailNativeDispatchTimed (by assumption) selected
      | (cases ‹AdmissionControls.DispatchObservation _ _ _› <;> exact selected.elim (fun h => h)
          (by rintro ⟨_, h⟩; cases h))
      | (cases faulty <;> contradiction)
  case gap =>
    obtain ⟨_, found⟩ : ∃ cursor, (tailPoint merge faulty n).gap = some cursor := ⟨_, by assumption⟩
    cases faulty <;> cases found
  case eligibility =>
    cases label
    exact selected.elim (fun h => h) (by rintro ⟨_, h⟩; cases h)
  case duties =>
    cases ‹NativeDuties.Event› <;> try dsimp [timedEvent, NativeDuties.Event.timedEvent] at label
    all_goals try (cases ‹NativeDuties.Duty› <;> dsimp [timedEvent, NativeDuties.Event.timedEvent] at label)
    all_goals cases label
    all_goals first | exact selected | exact selected.elim (fun h => h) (by rintro ⟨_, h⟩; cases h)

#print axioms tailNativeDispatchTimed
#print axioms tailDispatchTimedOffer

theorem tailLedgerRunning (merge : OpaqueMerge.State) (faulty : Bool) (n i : Nat) :
    let s := tailPoint merge faulty n
    (s.native.drain.ledger s.fleet i).process = .running := by
  let s := tailPoint merge faulty n
  change (s.native.drain.ledger s.fleet i).process = .running
  have noControl : s.native.drain.control i = none := by cases faulty <;> rfl
  unfold NativeDrain.State.ledger
  rw [noControl]
  cases (NativeDrain.world s.fleet).dispatch.issues i <;> rfl

theorem tailDispatchQuiet (merge : OpaqueMerge.State) (faulty : Bool) (n : Nat)
    {e next} (step : RuleRunner.Step (armRules faulty) (tailPoint merge faulty n) .dispatch e next)
    (selected : R12b.dispatchSelected e) : False := by
  rcases selected with ⟨event, label, handler⟩ | ⟨id, label⟩ | localEvent
  · exact tailDispatchTimedOffer step label (by cases event <;> first | exact handler | exact Or.inl handler)
  · exact tailDispatchTimedOffer step label (Or.inr ⟨id, rfl⟩)
  cases e <;> try (change False at localEvent; contradiction)
  case request event =>
    cases event <;> try (change False at localEvent; contradiction)
    cases step
    obtain ⟨_, found⟩ : ∃ cursor, (tailPoint merge faulty n).request = some cursor := ⟨_, by assumption⟩
    cases faulty <;> cases found
  case duties event =>
    cases event <;> try (change False at localEvent; contradiction)
    case session =>
      cases step
      cases ‹NativeDuties.Step _ _ _ _ _ _ _ _›
      obtain ⟨attempt, failure, found⟩ : ∃ attempt failure,
        (tailPoint merge faulty n).native.duties.failures attempt = some failure := ⟨_, _, by assumption⟩
      cases faulty <;> cases found
    case finalized =>
      cases step
      · cases ‹NativeDuties.Step _ _ _ _ _ _ _ _›
        cases ‹NativeFinalization.Step _ _ _ _ _ _›
        obtain ⟨_, found⟩ : ∃ result, (tailPoint merge faulty n).native.finalization.outcomes _ = some result :=
          ⟨_, by assumption⟩
        cases faulty <;> cases found
      · expose_names
        cases faulty <;> simp [armRules, RuleRunner.Rules.creditsWrongDelivery] at fault
      · cases faulty <;> contradiction
  case finalization event =>
    cases event <;> try (change False at localEvent; contradiction)
    cases step
    cases ‹NativeFinalization.StepWith _ _ _ _ _ _ _›
    obtain ⟨_, found⟩ : ∃ result, (tailPoint merge faulty n).native.finalization.recorded _ = some result :=
      ⟨_, by assumption⟩
    cases faulty <;> cases found
  case workerDueSource event =>
    cases step
    cases ‹WorkerDueSource.Step _ _ _ _ _ _ _›
    obtain ⟨attempt, since, due, found⟩ : ∃ attempt since due,
      (tailPoint merge faulty n).native.workers.due (attempt, since) = some due := ⟨_, _, _, by assumption⟩
    cases faulty <;> cases found
  case openChoice =>
    cases step
    exact tailNoIdleOffer merge faulty n _ (by assumption)
  case drain event =>
    cases event <;> try (change False at localEvent; contradiction)
    all_goals cases step
    all_goals cases ‹NativeDrain.Step _ _ _ _ _ _›
    all_goals expose_names
    case boot =>
      have impossible := (tailLedgerRunning merge faulty n _).symm.trans down
      cases impossible
    all_goals first
      | exact tailNoDrain (merge := merge) (faulty := faulty) (n := n) (by assumption)
      | (obtain ⟨_, old, target, phase⟩ := (‹NativeDrain.InDrain _ _ _›)
         exact tailNoDrain (merge := merge) (faulty := faulty) (n := n) phase)

#print axioms tailLedgerRunning
#print axioms tailDispatchQuiet

theorem tailQuietPoint (merge : OpaqueMerge.State) (faulty : Bool) (n : Nat) :
    R12b.QuietAtExcept (armRules faulty) (tailPoint merge faulty n) (tailMail faulty) (tailPulse faulty) := by
  refine ⟨?_, ?_, ?_, ?_, ?_⟩
  · intro e next edge selected
    exact tailDaemonQuiet merge faulty n edge selected
  · intro e next edge selected
    exact (tailDispatchQuiet merge faulty n edge selected).elim
  · intro p action next edge
    exact tailSenderQuiet merge faulty n edge
  · intro which attempt next f z
    exact tailNoUnreadDelivery merge faulty n attempt which
  · intro e _ _
    exact tailScopedQuiet merge faulty n e

#print axioms tailQuietPoint

/-! ## No release is ever active -/

local macro "prefix_cases " n:Lean.Parser.Tactic.elimTarget : tactic =>
  `(tactic| rcases $n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _
    | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | later)

set_option maxHeartbeats 2000000 in
theorem goodReleaseIdle (merge : OpaqueMerge.State) (n episode : Nat)
    (active : (fleet ((goodRun merge).state n)).release = .active episode) : False := by
  by_cases early : n < 37
  · rw [((goodRunBefore merge).1 n (Nat.le_of_lt early)).1] at active
    prefix_cases n
    all_goals first | omega | cases active
  · obtain ⟨j, rfl⟩ := Nat.exists_eq_add_of_le (Nat.not_lt.mp early)
    rw [(goodRunAfter merge j).1] at active
    cases active

set_option maxHeartbeats 2000000 in
theorem badReleaseIdle (merge : OpaqueMerge.State) (n episode : Nat)
    (active : (fleet ((badRun merge).state n)).release = .active episode) : False := by
  by_cases early : n < 31
  · rw [((badRunBefore merge).1 n (Nat.le_of_lt early)).1] at active
    prefix_cases n
    all_goals first | omega | cases active
  · obtain ⟨j, rfl⟩ := Nat.exists_eq_add_of_le (Nat.not_lt.mp early)
    rw [(badRunAfter merge j).1] at active
    cases active

#print axioms goodReleaseIdle
#print axioms badReleaseIdle

/-! ## Both runs are fair -/

theorem goodTemporal (merge : OpaqueMerge.State) : Temporal (goodRun merge) := by
  apply R12b.temporalFromPulseTail (finish := 37) (pulse := tailPulse false)
  · intro k later
    obtain ⟨j, rfl⟩ := Nat.exists_eq_add_of_le later
    obtain ⟨state, sender, -, -, -, policy⟩ := goodRunAfter merge j
    rw [state, sender, policy]
    exact tailQuietPoint merge false j
  · intro e selected
    cases selected.1
  · intro n deadline
    refine ⟨37 + (n + deadline), by omega, ?_⟩
    rw [(goodRunAfter merge (n + deadline)).1]
    show deadline ≤ 2 + (n + deadline)
    omega
  · intro n episode active
    exact (goodReleaseIdle merge n episode active).elim
  · rfl

theorem badTemporal (merge : OpaqueMerge.State) : Temporal (badRun merge) := by
  apply R12b.temporalFromPulseTail (finish := 31) (pulse := tailPulse true)
  · intro k later
    obtain ⟨j, rfl⟩ := Nat.exists_eq_add_of_le later
    obtain ⟨state, sender, -, -, -, policy⟩ := badRunAfter merge j
    rw [state, sender, policy]
    exact tailQuietPoint merge true (j / 2)
  · intro e selected n
    rw [selected.2]
    refine ⟨31 + 2 * n, by omega, (badRunAfter merge (2 * n)).2.2.1, ?_⟩
    rw [(badRunAfter merge (2 * n)).2.2.2.1, ite_eq_left (show 2 * n % 2 = 0 by omega)]
  · intro n deadline
    refine ⟨31 + 2 * (n + deadline), by omega, ?_⟩
    rw [(badRunAfter merge (2 * (n + deadline))).1]
    show deadline ≤ 2 + 2 * (n + deadline) / 2
    omega
  · intro n episode active
    exact (badReleaseIdle merge n episode active).elim
  · rfl

#print axioms goodTemporal
#print axioms badTemporal

end Engine.V7.Proofs.R12_20.Rearm

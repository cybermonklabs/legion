import Engine.Proofs.R9BControl.QuietOffers

namespace Engine.V7.Contracts.Proofs.R9BControl

open Engine.V6 TimedFleet FairContinuation

structure TimedOffersQuiet (s : RuleRunner.State) : Prop where
  limits : s.native.limits = some {}
  noOwner : ∀ key, ¬ RuleRunner.nativeDeciderOwns s.native.drain s.fleet key
  starts : ∀ id, s.fleet.starts id = none
  release : ∀ ep, (fleet s).release ≠ .active ep
  full : (fleet s).admission.capacity ≤ (fleet s).occupied.length
  grantsSettled : ∀ id res, (fleet s).grants id = some res → (fleet s).grantReplies id ≠ none
  occupiedLive : ∀ res ∈ (fleet s).occupied,
    (∀ why, (fleet s).grantReplies res.id ≠ some (.refused why)) ∧
    ∀ row, (world s).dispatch.issues res.key.issue = some row →
      row.key res.key.issue = res.key ∧ row.row.status = .in_progress
  work : ∀ id, (fleet s).workRequests id = none
  terminal : ∀ id, (fleet s).finalRequests id = none
  decisions : ∀ id, (world s).agents.decisions id = none
  reports : ∀ id, (world s).agents.reports id = none
  parents : ∀ child, (world s).dispatch.parents child = none
  parentPending : ∀ key, (fleet s).engine.pending key = none
  parentOwed : ∀ key, (fleet s).engine.owed key = none
  parentChoice : ∀ key, (fleet s).engine.parentChoices key = none
  parentDecision : ∀ key, (fleet s).engine.decisions key = none
  asks : ∀ id, (world s).agents.personAskIntents id = none
  waits : ∀ issue, (world s).daemon.personWaits issue = none
  attempts : ∀ id, (world s).daemon.attempts id = none

private theorem noRow {κ α : Type} {table : κ → Option α} {id : κ} {x : α}
    (absent : table id = none) (present : table id = some x) : False := by
  rw [absent] at present
  cases present

private theorem noAdmissionRelease {s : RuleRunner.State} (quiet : TimedOffersQuiet s)
    {p id t} (move : Admission.Step (fleet s).admission p (.release id) t) : False := by
  cases move with
  | release r held reason =>
    obtain ⟨notRefused, live⟩ := quiet.occupiedLive r held
    rcases reason with ⟨why, refused⟩ | ⟨row, found, reason⟩
    · exact notRefused why refused
    · obtain ⟨epoch, status⟩ := live row found
      simp [epoch, status] at reason

private theorem noTimedBase {s : RuleRunner.State} (quiet : TimedOffersQuiet s)
    {part label next} (move : Fleet.Step (fleet s) part label next)
    (need : RequiredTimed (.base label)) : False := by
  cases label with
  | admission a =>
    cases a <;> try (simp [RequiredTimed, DaemonHandler, DispatchHandler] at need)
    case reserve =>
      cases move
      cases ‹Admission.Step _ _ _ _›
      exact Nat.not_lt_of_ge quiet.full (by assumption)
    case reply =>
      cases move
      cases ‹Admission.Step _ _ _ _›
      exact quiet.grantsSettled _ _ (by assumption) (by assumption)
    case release =>
      cases move
      exact noAdmissionRelease quiet ‹Admission.Step _ _ _ _›
  | work a =>
    cases a <;> try (simp [RequiredTimed, DaemonHandler, DispatchHandler] at need)
    case answer =>
      cases move
      cases ‹WorkStep _ _ _ _› <;> exact noRow (quiet.work _) (by assumption)
    case enqueue id duty =>
      cases move
      cases ‹WorkStep _ _ _ _›
      cases duty
      · obtain ⟨_, _, authored, _⟩ := ‹EngineDuty.ready _ _›
        exact noRow (quiet.reports _) authored
      · obtain ⟨_, _, _, _, _, _, authored, _⟩ := ‹EngineDuty.ready _ _›
        exact noRow (quiet.decisions _) authored
  | terminal a =>
    cases a <;> simp [RequiredTimed, DaemonHandler, DispatchHandler] at need
    cases move
    cases ‹TerminalStep _ _ _ _› <;> exact noRow (quiet.terminal _) (by assumption)
  | engine a =>
    cases a
    case engine e =>
      cases e <;> try (simp [RequiredTimed, DaemonHandler, DispatchHandler] at need)
      all_goals cases move; cases ‹V7.Step _ _ _ _›; cases ‹Move _ _ _ _›
      all_goals first
        | exact noRow (quiet.asks _) (by assumption)
        | exact noRow (quiet.waits _) (by assumption)
        | exact noRow (quiet.attempts _) (by assumption)
    case enqueue key =>
      cases move
      cases ‹V7.Step _ _ _ _› <;>
        exact noRow (quiet.parents key.child.issue) (‹key.current (fleet s).engine.world›.1)
    case cancelParentChoice key =>
      cases move
      cases ‹V7.Step _ _ _ _›
      have received := ‹((fleet s).engine.owed key).isSome = true›
      rw [quiet.parentOwed key] at received
      cases received
    all_goals try (simp [RequiredTimed, DaemonHandler, DispatchHandler] at need)
    all_goals cases move; cases ‹V7.Step _ _ _ _›
    all_goals first
      | exact noRow (quiet.parentPending _) (by assumption)
      | exact noRow (quiet.parentChoice _) (by assumption)
      | exact noRow (quiet.parentDecision _) (by assumption)
  | releaseBegan _ | releaseFinished _ | clock => simp [RequiredTimed, DaemonHandler, DispatchHandler] at need

private theorem noTimedRaw {s : RuleRunner.State} (quiet : TimedOffersQuiet s) {grows : Bool}
    {p e t} (need : RequiredTimed e) (move : TimedFleet.Step s.fleet p e t)
    (native : ({ growsDutyCut := grows } : Rules).permitsNativeFleet s e t) : False := by
  cases move
  case base => exact noTimedBase quiet (by assumption) need
  case start =>
    simp only [RuleRunner.Rules.permitsNativeFleet, quiet.limits] at native
    exact native.2.2.2.1.elim (quiet.noOwner _) (by intro h; cases h)
  case worker =>
    simp only [RuleRunner.Rules.permitsNativeFleet, quiet.limits] at native
    exact native.2.2.2.1.elim (quiet.noOwner _) (by intro h; cases h)
  case send | timeout | retire => exact noRow (quiet.starts _) (‹s.fleet.pending _ _›.1)
  case finishRelease ep =>
    cases ‹Fleet.Step _ _ _ _›
    exact quiet.release _ (by assumption)
  all_goals simp [RequiredTimed, DaemonHandler, DispatchHandler] at need

theorem TimedOffersQuiet.noPlain {s : RuleRunner.State} (quiet : TimedOffersQuiet s) {grows : Bool}
    (p : Part) (e : TimedFleet.Event) (t : RuleRunner.State) (need : RequiredTimed e)
    (move : RuleRunner.Step { growsDutyCut := grows } s p (.fleet e) t) : False := by
  cases move with
  | fleet moved _ _ _ _ native _ => exact noTimedRaw quiet need (Audit.originalStep moved) native
  | admission moved _ _ _ _ native _ =>
    cases moved <;> try contradiction
    · exact noTimedRaw quiet need (by assumption) native
    · cases ‹AdmissionControls.DispatchObservation _ _ _› <;> simp [RequiredTimed, DaemonHandler, DispatchHandler] at need
  | parent moved _ _ _ native _ =>
    rcases ParentCapacityControls.originalMoves moved with raw | ⟨_, observed⟩
    · exact noTimedRaw quiet need raw native
    · cases observed <;> simp [RequiredTimed, DaemonHandler, DispatchHandler] at need
  | dropChildFailureDuty => cases (‹RuleRunner.ChildFailureDrop _ _ _ _ _›).fault

#print axioms TimedOffersQuiet.noPlain

end Engine.V7.Contracts.Proofs.R9BControl

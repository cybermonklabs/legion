import Engine.Proofs.R9BControl.Tape

namespace Engine.V7.Contracts.Proofs.R9BControl

open Engine.V6 TimedFleet FairContinuation

/-- Timed handlers in the temporal contract, including the selectors with a
fresh transport or attempt ID and Dispatch's exact ask commit. -/
def RequiredTimed (e : TimedFleet.Event) : Prop :=
  DaemonHandler e ∨ DispatchHandler e ∨
  (∃ key id, e = .start key id) ∨ (∃ id duty, e = .base (.work (.enqueue id duty))) ∨
  ∃ id, e = .base (.engine (.engine (.commitAsk id)))

structure QuietOffers (s : RuleRunner.State) : Prop where
  gap : s.gap = none
  request : s.request = none
  attached : s.modeIssue = none
  attempts : ∀ id, (world s).daemon.attempts id = none
  starts : ∀ id, s.fleet.starts id = none
  saved : ∀ id, s.native.savedReady id = none
  running : ∀ i, (s.native.drain.ledger s.fleet i).process ≠ .crashed
  failures : ∀ id, s.native.duties.failures id = none
  outcomes : ∀ key, s.native.finalization.outcomes key = none
  recorded : ∀ key, s.native.finalization.recorded key = none
  candidate : ∀ key since, ¬ s.native.choice.candidate key since
  decisions : ∀ id, (world s).agents.decisions id = none
  workerCancellations : ∀ id, s.native.drain.workerCancellations id = none

private theorem absent {α : Type} {a : Option α} {x : α}
    (empty : a = none) (present : a = some x) : False := by
  rw [empty] at present
  cases present

private theorem noFinalization {s : RuleRunner.State} (quiet : QuietOffers s) {p key result owed next f z}
    (move : NativeDuties.Step s.native.duties s.fleet s.native.finalization p (.finalized key result owed) next f z) :
    False := by
  cases move
  cases ‹NativeFinalization.Step _ _ _ _ _ _›
  exact absent (quiet.outcomes key) (by assumption)

theorem QuietOffers.noDuty {rules : Rules} {r : Runner rules} {n duty attempt}
    (quiet : QuietOffers (r.state n)) : ¬ DutyDeliveryEnabled r n duty attempt := by
  rintro ⟨⟨_, _, _, edge, _⟩, _⟩
  cases edge
  exact absent (quiet.attempts attempt) (‹(world (r.state n)).currentArchitect _ _›.2)

theorem QuietOffers.noReject {s : RuleRunner.State} (quiet : QuietOffers s) (id : Nat) (decision : AuthoredDecision)
    (event : RuleRunner.Event) : ¬ DecisionRejectionSelects id decision s event := by
  rintro ⟨possible, _⟩
  unfold WorkState.mayRejectDecision at possible
  exact absent (quiet.decisions id) possible.2.1

theorem QuietOffers.noPreTicketCancellation {s : RuleRunner.State} (quiet : QuietOffers s)
    (issue attempt : Nat) (source : NativeDrain.CommittedWorker) (event : RuleRunner.Event) :
    ¬ PreTicketCancellationSelects issue attempt source s event := by
  rintro ⟨_, _, allowed⟩
  obtain ⟨_, _, _, _, _, _, _, _, authored, _⟩ := allowed
  exact absent (quiet.decisions source.obligation) authored

theorem QuietOffers.noNative {rules : Rules} {s : RuleRunner.State} (quiet : QuietOffers s)
    (noTimed : ∀ p e t, RequiredTimed e → RuleRunner.Step rules s p (.fleet e) t → False)
    {p selects} (needed : NativeNeed p selects) (sender : RuleRunner.SenderState) :
    ¬ NativeOffer rules ⟨s, sender⟩ p selects := by
  rintro ⟨e, t, selected, step, _⟩
  have noTimedTagged {part label} (required : RequiredTimed label) (selected : timedEvent e = some label)
      (step : RuleRunner.Step rules s part e t) : False := by
    cases e with
    | fleet actual =>
      obtain rfl := Option.some.inj selected
      exact noTimed _ _ _ required step
    | gap _ => cases step <;> exact absent quiet.gap (by assumption)
    | duties actual =>
      cases actual with
      | delivery duty _ =>
        cases duty <;> cases selected <;> simp [RequiredTimed, DaemonHandler, DispatchHandler] at required
      | answer _ _ | check _ _ _ _ =>
        cases selected
        simp [RequiredTimed, DaemonHandler, DispatchHandler] at required
      | _ => cases selected
    | dutyInput duty _ =>
      cases duty <;> cases selected <;> simp [RequiredTimed, DaemonHandler, DispatchHandler] at required
    | eligibility verdict =>
      obtain rfl := Option.some.inj selected
      simp [RuleRunner.EligibilityVerdict.event, RequiredTimed, DaemonHandler, DispatchHandler] at required
    | acceptReady _ | recoverReady _ =>
      cases selected
      simp [RequiredTimed, DaemonHandler, DispatchHandler] at required
    | _ => cases selected
  cases needed with
  | daemonTimed _ known => exact noTimedTagged (Or.inl known) selected step
  | dispatchTimed _ known => exact noTimedTagged (Or.inr (Or.inl known)) selected step
  | start key =>
    obtain ⟨id, label⟩ := selected
    exact noTimedTagged (Or.inr (Or.inr (Or.inl ⟨key, id, rfl⟩))) label step
  | enqueue duty =>
    obtain ⟨id, label⟩ := selected
    exact noTimedTagged (Or.inr (Or.inr (Or.inr (Or.inl ⟨id, duty, rfl⟩)))) label step
  | commitAsk id => exact noTimedTagged (Or.inr (Or.inr (Or.inr (Or.inr ⟨id, rfl⟩)))) selected step
  | endObsolete _ => cases selected; cases step; exact absent quiet.gap (by assumption)
  | retry _ | receive _ | publishReply _ => cases selected; cases step; exact absent quiet.request (by assumption)
  | reconnect => obtain ⟨_, rfl⟩ := selected; cases step; exact absent quiet.gap (by assumption)
  | expire id =>
    cases selected
    cases step
    exact absent (quiet.starts id) (‹s.fleet.pending id _›.1)
  | workerDue id _ | workerExhaust id =>
    cases selected
    cases step
    cases ‹NativeWorker.Step _ _ _ _ _ _ _ _ _›
    exact absent (quiet.attempts id) (by assumption)
  | silent _ id =>
    cases selected
    cases step
    exact absent (quiet.attempts id) (‹(world s).currentArchitect _ _›.2)
  | carriedWorkerNudge attempt _ =>
    cases selected
    cases step
    obtain ⟨_, cancellation, _⟩ := ‹s.carriedWorkerNudgeEnabled _ _ _›
    exact absent (quiet.workerCancellations attempt) cancellation
  | cancel _ id =>
    cases selected
    cases step
    cases ‹NativeDrain.Step _ _ _ _ _ _›
    all_goals exact absent (quiet.starts id) (‹s.fleet.pending id _›.1)
  | retire id => cases selected; cases step; exact absent (quiet.attempts id) (by assumption)
  | recoverReady id | retireReady id => cases selected; cases step; exact absent (quiet.saved id) (by assumption)
  | session id _ =>
    obtain ⟨_, rfl⟩ := selected
    cases step
    cases ‹NativeDuties.Step _ _ _ _ _ _ _ _›
    exact absent (quiet.failures id) (by assumption)
  | workerSource id _ =>
    obtain ⟨_, rfl⟩ := selected
    cases step
    cases ‹WorkerDueSource.Step _ _ _ _ _ _ _›
    exact absent (quiet.attempts id) (by assumption)
  | finalized _ _ =>
    obtain ⟨_, rfl⟩ := selected
    cases step
    all_goals exact noFinalization quiet (by assumption)
  | publishFinal key _ =>
    cases selected
    cases step
    cases ‹NativeFinalization.StepWith _ _ _ _ _ _ _›
    exact absent (quiet.recorded key) (by assumption)
  | drainBoot i =>
    cases selected
    cases step
    cases ‹NativeDrain.Step _ _ _ _ _ _›
    exact quiet.running i (by assumption)
  | attachedBoot => cases selected; cases step; exact absent quiet.attached (by assumption)
  | choice key =>
    obtain ⟨_, rfl⟩ := selected
    cases step
    exact quiet.candidate key _ (by assumption)
  | authorizeCancel _ id =>
    cases selected
    cases step
    cases ‹NativeDrain.Step _ _ _ _ _ _›
    exact absent (quiet.starts id) (‹s.fleet.pending id _›.1)

#print axioms QuietOffers.noDuty
#print axioms QuietOffers.noNative

end Engine.V7.Contracts.Proofs.R9BControl

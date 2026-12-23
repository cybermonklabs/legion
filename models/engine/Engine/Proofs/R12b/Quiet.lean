import Engine.Contracts

namespace Engine.V7.Proofs.R12b

open Engine.V6 Contracts
open RuleRunner (SenderAction SenderStep SenderState)

/-- These are exactly the native handlers selected by `Temporal`. The other
transitions, including commands from the person and architect, need not run. -/
def daemonSelected (e : RuleRunner.Event) : Prop :=
  (∃ timed, timedEvent e = some timed ∧ DaemonHandler timed) ∨
  (∃ key id, timedEvent e = some (.start key id)) ∨
  (∃ id duty, timedEvent e = some (.base (.work (.enqueue id duty)))) ∨
  match e with
  | .gap (.endObsolete _) | .gap (.reconnect _) | .request (.retry _) | .request (.receive _)
  | .queueExpired _ | .workerClock (.due ..) | .workerClock (.exhaust _)
  | .replaceSilent .. | .drain (.cancelStart ..) | .retireOlder _ => True
  | .recoverReady _ | .retireReady _ | .applyCarriedWorkerNudge .. => True
  | _ => False

def dispatchSelected (e : RuleRunner.Event) : Prop :=
  (∃ timed, timedEvent e = some timed ∧ DispatchHandler timed) ∨
  (∃ id, timedEvent e = some (.base (.engine (.engine (.commitAsk id))))) ∨
  match e with
  | .duties (.session ..) | .workerDueSource (.commit ..) | .duties (.finalized ..)
  | .finalization (.publish ..) | .request (.publish _) | .drain (.boot _)
  | .openChoice .. | .drain (.authorizeStartCancellation ..) => True
  | .drain (.finishSwitch ..) | .drain (.abortSwitch ..) => True
  | _ => False

def senderSelected : SenderAction → Prop
  | .offer _ | .arrive _ | .receive _ | .retry _ => True
  | _ => False

def scopedDispatchSelected (s : RuleRunner.State) (e : RuleRunner.Event) : Prop :=
  (∃ issue epoch address source, NativeDispositionSelects issue epoch address source s e) ∨
  (∃ issue epoch source, AttachedDispositionSelects issue epoch source s e) ∨
  (∃ issue epoch duty, DutyDispositionSelects issue epoch duty s e) ∨
  (∃ obligation decision, DecisionRejectionSelects obligation decision s e) ∨
  (∃ issue attempt source, PreTicketCancellationSelects issue attempt source s e)

structure QuietAtWith (rules : Rules) (s : RuleRunner.State) (sender : SenderState)
    (pulse : Part → RuleRunner.Event → Prop) : Prop where
  daemon : ∀ e t, RuleRunner.Step rules s .daemon e t → daemonSelected e → pulse .daemon e
  dispatch : ∀ e t, RuleRunner.Step rules s .dispatch e t → dispatchSelected e → pulse .dispatch e
  transport : ∀ p e next, SenderStep s sender p e next → ¬ senderSelected e
  duty : ∀ duty attempt next fleet finalization,
    ¬ NativeDuties.Step s.native.duties s.fleet s.native.finalization .daemon (.delivery duty attempt)
      next fleet finalization
  scopedOffers : ∀ e t, RuleRunner.Step rules s .dispatch e t → ¬ scopedDispatchSelected s e

abbrev QuietAtExcept (rules : Rules) (s : RuleRunner.State) (sender : SenderState) (pulse : RuleRunner.Event → Prop) :=
  QuietAtWith rules s sender (fun p e => if p = .daemon then pulse e else False)

abbrev QuietAt (rules : Rules) (s : RuleRunner.State) (sender : SenderState) :=
  QuietAtExcept rules s sender (fun _ => False)

private theorem senderOfQuiet {rules : Rules} {r : Runner rules} {finish : Nat} {pulse}
    (quiet : ∀ k ≥ finish, QuietAtWith (r.policy k) (r.state k) (r.sender k) pulse)
    (p : Part) (e : SenderAction) (selected : senderSelected e) : SenderService r p e := by
  intro n enabled
  obtain ⟨k, later, next, move, _⟩ := enabled (max n finish) (Nat.le_max_left ..)
  exact ((quiet k (Nat.le_trans (Nat.le_max_right n finish) later)).transport p e next move selected).elim

private theorem dutyOfQuiet {rules : Rules} {r : Runner rules} {finish : Nat} {pulse}
    (quiet : ∀ k ≥ finish, QuietAtWith (r.policy k) (r.state k) (r.sender k) pulse)
    (duty : NativeDuties.Duty) (attempt : SessionId) : DutyService r duty attempt := by
  intro n enabled
  obtain ⟨k, later, opportunity⟩ := enabled (max n finish) (Nat.le_max_left ..)
  obtain ⟨⟨next, fleet, finalization, delivery, _⟩, _⟩ := opportunity
  exact ((quiet k (Nat.le_trans (Nat.le_max_right n finish) later)).duty duty attempt next fleet finalization delivery).elim

private theorem quietDaemon {rules : Rules} {r : Runner rules} {finish : Nat} {pulse}
    (quiet : ∀ k ≥ finish, QuietAtWith (r.policy k) (r.state k) (r.sender k) pulse)
    (fires : ∀ p e, pulse p e → ∀ n, ∃ m ≥ n, r.owner m = p ∧ r.event m = e)
    {selects : RuleRunner.Event → Prop} (selectedBy : ∀ e, selects e → daemonSelected e) :
    Services r .daemon selects := by
  intro n enabled
  obtain ⟨k, later, e, t, selected, offered, _⟩ := enabled (max n finish) (Nat.le_max_left ..)
  have firesAt := (quiet k (Nat.le_trans (Nat.le_max_right n finish) later)).daemon e t offered (selectedBy e selected)
  obtain ⟨m, after, owner, event⟩ := fires .daemon e firesAt n
  exact ⟨m, after, owner, event.symm ▸ selected⟩

private theorem quietDispatch {rules : Rules} {r : Runner rules} {finish : Nat} {pulse}
    (quiet : ∀ k ≥ finish, QuietAtWith (r.policy k) (r.state k) (r.sender k) pulse)
    (fires : ∀ p e, pulse p e → ∀ n, ∃ m ≥ n, r.owner m = p ∧ r.event m = e)
    {selects : RuleRunner.Event → Prop} (selectedBy : ∀ e, selects e → dispatchSelected e) :
    Services r .dispatch selects := by
  intro n enabled
  obtain ⟨k, later, e, t, selected, offered, _⟩ := enabled (max n finish) (Nat.le_max_left ..)
  have firesAt := (quiet k (Nat.le_trans (Nat.le_max_right n finish) later)).dispatch e t offered (selectedBy e selected)
  obtain ⟨m, after, owner, event⟩ := fires .dispatch e firesAt n
  exact ⟨m, after, owner, event.symm ▸ selected⟩

private theorem quietScoped {rules : Rules} {r : Runner rules} {finish : Nat} {pulse}
    (quiet : ∀ k ≥ finish, QuietAtWith (r.policy k) (r.state k) (r.sender k) pulse)
    {selects : RuleRunner.State → RuleRunner.Event → Prop}
    (selectedBy : ∀ s e, selects s e → scopedDispatchSelected s e) :
    ServicesAt r .dispatch selects := by
  intro n enabled
  obtain ⟨k, later, e, t, chosen, move, _⟩ := enabled (max n finish) (Nat.le_max_left ..)
  exact ((quiet k (Nat.le_trans (Nat.le_max_right n finish) later)).scopedOffers e t move
    (selectedBy _ _ chosen)).elim

/-- Every selected offer at the tail is either absent or a pulse of its
owning process that the actual run selects again. -/
theorem temporalFromScheduledTail {rules : Rules} {r : Runner rules} {finish : Nat} {pulse}
    (quiet : ∀ k ≥ finish, QuietAtWith (r.policy k) (r.state k) (r.sender k) pulse)
    (fires : ∀ p e, pulse p e → ∀ n, ∃ m ≥ n, r.owner m = p ∧ r.event m = e)
    (clock : ClockRuns r) (release : ReleaseOperatorService r)
    (unattached : (r.state 0).modeIssue = none) : Temporal r := by
  refine ⟨?_, ?_, ?_, clock, release⟩
  · refine ⟨?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_⟩
    · intro selected ok
      exact quietDaemon quiet fires (fun _ hit => Or.inl ⟨selected, hit, ok⟩)
    · intro key
      exact quietDaemon quiet fires (fun _ ⟨id, hit⟩ => Or.inr (Or.inl ⟨key, id, hit⟩))
    · intro id
      exact quietDaemon quiet fires (fun _ hit => hit.symm ▸ Or.inr (Or.inr (Or.inr trivial)))
    · intro id
      exact quietDaemon quiet fires (fun _ hit => hit.symm ▸ Or.inr (Or.inr (Or.inr trivial)))
    · intro req
      exact senderOfQuiet quiet _ (.retry req) trivial
    · intro id
      exact quietDaemon quiet fires (fun _ hit => hit.symm ▸ Or.inr (Or.inr (Or.inr trivial)))
    · intro id since
      exact quietDaemon quiet fires (fun _ hit => hit.symm ▸ Or.inr (Or.inr (Or.inr trivial)))
    · intro id
      exact quietDaemon quiet fires (fun _ hit => hit.symm ▸ Or.inr (Or.inr (Or.inr trivial)))
    · intro owed attempt
      exact quietDaemon quiet fires (fun _ hit => hit.symm ▸ Or.inr (Or.inr (Or.inr trivial)))
    · intro id attempt
      exact dutyOfQuiet quiet (.work id) attempt
    · intro id attempt
      exact dutyOfQuiet quiet (.refusal id) attempt
    · intro duty
      exact quietDaemon quiet fires (fun _ ⟨id, hit⟩ => Or.inr (Or.inr (Or.inl ⟨id, duty, hit⟩)))
    · intro key attempt
      exact dutyOfQuiet quiet (.parent key) attempt
    · intro issue attempt
      exact quietDaemon quiet fires (fun _ hit => hit.symm ▸ Or.inr (Or.inr (Or.inr trivial)))
    · intro attempt
      exact quietDaemon quiet fires (fun _ hit => hit.symm ▸ Or.inr (Or.inr (Or.inr trivial)))
    · intro attempt
      exact quietDaemon quiet fires (fun _ hit => hit.symm ▸ Or.inr (Or.inr (Or.inr trivial)))
    · intro attempt
      exact quietDaemon quiet fires (fun _ hit => hit.symm ▸ Or.inr (Or.inr (Or.inr trivial)))
    · intro attempt owed
      exact quietDaemon quiet fires (fun _ hit => hit.symm ▸ Or.inr (Or.inr (Or.inr trivial)))
  · refine ⟨?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_⟩
    · intro selected ok
      exact quietDispatch quiet fires (fun _ hit => Or.inl ⟨selected, hit, ok⟩)
    · intro id
      exact quietDispatch quiet fires (fun _ hit => Or.inr (Or.inl ⟨id, hit⟩))
    · intro attempt sequence
      exact quietDispatch quiet fires (fun _ ⟨_, hit⟩ => hit.symm ▸ Or.inr (Or.inr trivial))
    · intro attempt since
      exact quietDispatch quiet fires (fun _ ⟨_, hit⟩ => hit.symm ▸ Or.inr (Or.inr trivial))
    · intro key outcome
      exact quietDispatch quiet fires (fun _ ⟨_, hit⟩ => hit.symm ▸ Or.inr (Or.inr trivial))
    · intro key outcome
      exact quietDispatch quiet fires (fun _ hit => hit.symm ▸ Or.inr (Or.inr trivial))
    · intro issue
      exact quietDispatch quiet fires (fun _ hit => hit.symm ▸ Or.inr (Or.inr trivial))
    · intro _ attached
      rw [unattached] at attached
      cases attached
    · intro key
      exact quietDispatch quiet fires (fun _ ⟨_, hit⟩ => hit.symm ▸ Or.inr (Or.inr trivial))
    · intro issue attempt
      exact quietDispatch quiet fires (fun _ hit => hit.symm ▸ Or.inr (Or.inr trivial))
    · intro issue epoch
      apply quietDispatch quiet fires
      intro e choice
      rcases choice with ⟨_, rfl⟩ | rfl | ⟨attached, _⟩
      · exact Or.inr (Or.inr trivial)
      · exact Or.inr (Or.inr trivial)
      · rw [unattached] at attached
        cases attached
    · refine ⟨?_, ?_, ?_, ?_⟩
      · intro issue epoch address source
        exact quietScoped quiet (fun _ _ h => Or.inl ⟨issue, epoch, address, source, h⟩)
      · intro issue epoch source
        exact quietScoped quiet (fun _ _ h => Or.inr (Or.inl ⟨issue, epoch, source, h⟩))
      · intro issue epoch duty
        exact quietScoped quiet (fun _ _ h => Or.inr (Or.inr (Or.inl ⟨issue, epoch, duty, h⟩)))
      · intro issue attempt source
        exact quietScoped quiet (fun _ _ h => Or.inr (Or.inr (Or.inr (Or.inr ⟨issue, attempt, source, h⟩))))
    · intro obligation decision
      exact quietScoped quiet (fun _ _ h => Or.inr (Or.inr (Or.inr (Or.inl ⟨obligation, decision, h⟩))))
  · refine ⟨?_, ?_, ?_, ?_⟩
    · intro id
      exact quietDaemon quiet fires (fun _ hit => hit.symm ▸ Or.inr (Or.inr (Or.inr trivial)))
    · intro id
      exact quietDispatch quiet fires (fun _ hit => hit.symm ▸ Or.inr (Or.inr trivial))
    · exact quietDaemon quiet fires (fun _ ⟨_, hit⟩ => hit.symm ▸ Or.inr (Or.inr (Or.inr trivial)))
    · intro req
      exact ⟨senderOfQuiet quiet _ (.offer req) trivial,
        senderOfQuiet quiet _ (.arrive req) trivial, senderOfQuiet quiet _ (.receive req) trivial⟩

theorem temporalFromPulseTail {rules : Rules} {r : Runner rules} {finish : Nat} {pulse}
    (quiet : ∀ k ≥ finish, QuietAtExcept (r.policy k) (r.state k) (r.sender k) pulse)
    (fires : ∀ e, pulse e → ∀ n, ∃ m ≥ n, r.owner m = .daemon ∧ r.event m = e)
    (clock : ClockRuns r) (release : ReleaseOperatorService r)
    (unattached : (r.state 0).modeIssue = none) : Temporal r := by
  refine temporalFromScheduledTail quiet ?_ clock release unattached
  intro p e selected n
  by_cases owner : p = .daemon
  · subst p
    exact fires e selected n
  · have impossible : False := by simpa only [ite_eq_right owner] using selected
    exact impossible.elim

/-- Once all selected offers settle, their recurring-enabled antecedents
are false even if some were enabled in the prefix. -/
theorem temporalFromQuietTail {rules : Rules} {r : Runner rules} {finish : Nat}
    (quiet : ∀ k ≥ finish, QuietAt (r.policy k) (r.state k) (r.sender k))
    (clock : ClockRuns r) (release : ReleaseOperatorService r)
    (unattached : (r.state 0).modeIssue = none) : Temporal r :=
  temporalFromPulseTail quiet (fun _ impossible => impossible.elim) clock release unattached

def atClock (s : RuleRunner.State) (now : Nat) : RuleRunner.State :=
  { s with fleet := { s.fleet with now } }

private theorem tickDoesNotQueue (s : NativeDrain.State) (f t : TimedFleet.State)
    (i : IssueId) (a : NativeDrain.Addr) : NativeDrain.captureQueue s f t .tick i a = none := by
  rcases a with ⟨kind, id⟩
  cases kind <;> rfl

private theorem tickDoesNotCommit (f t : TimedFleet.State) (i : IssueId) (a : NativeDrain.Addr) :
    NativeDrain.captureCommit f t .tick i a = false := by
  rcases a with ⟨kind, id⟩
  cases kind <;> rfl

theorem settledClockStep {rules : Rules} (s : RuleRunner.State) (n : Nat)
    (unattached : s.modeIssue = none) (ungapped : s.gap = none)
    (unbuffered : s.native.pendingInput = none) (noQueuedRelease : s.native.pendingRelease = none)
    (noWorker : ∀ id key, (world s).daemon.attempts id ≠ some ⟨key, .worker, .running⟩) :
    RuleRunner.Step rules (atClock s n) .daemon (.fleet .tick) (atClock s (n + 1)) := by
  let before := atClock s n
  let after := atClock s (n + 1)
  have drain : rules.permitsDrainFleet before .tick after.fleet := by
    unfold RuleRunner.Rules.permitsDrainFleet
    split
    · trivial
    · refine ⟨fun _ x found => ⟨x, found, rfl, rfl⟩, ?_, ?_⟩
      · intro i a _ queue
        rw [tickDoesNotQueue] at queue
        cases queue
      · intro i a wrote
        rw [tickDoesNotCommit] at wrote
        cases wrote
  have native : rules.permitsNativeFleet before .tick after.fleet := by
    cases configured : s.native.limits <;>
      simp [RuleRunner.Rules.permitsNativeFleet, before, atClock, configured, RuleRunner.Rules.allowsNormal, unbuffered]
  have metering : NativeTiming.meters before.fleet s.native.spent after.fleet.now = s.native.spent := by
    funext id
    unfold NativeTiming.meters
    change s.native.spent id + (match (world s).daemon.attempts id with
      | some ⟨_, .worker, .running⟩ => (n + 1) - n
      | _ => 0) = s.native.spent id
    cases found : (world s).daemon.attempts id with
    | none => rfl
    | some attempt =>
      rcases attempt with ⟨key, role, phase⟩
      cases role <;> cases phase <;> first | rfl | exact (noWorker id key found).elim
  have drainFrame : s.native.drain.afterFleet before.fleet .tick after.fleet = s.native.drain :=
    NativeDrain.afterFleetUnchanged (fun i a => ⟨tickDoesNotQueue _ _ _ i a, tickDoesNotCommit _ _ i a⟩)
  have nativeFrame : s.native.captureFleet before.fleet .tick after.fleet = s.native := by
    cases configured : s.native.limits.isSome <;>
      simp only [RuleRunner.NativeState.captureFleet, RuleRunner.NativeState.afterFleet, configured,
        Bool.false_eq_true, ite_false, ite_true, NativeDuties.State.captureFleet,
        RuleRunner.NativeState.captureReleasePendingTick, RuleRunner.NativeState.captureReleaseDebtTick,
        RuleRunner.NativeState.captureWorkerEndTick,
        NativeChoice.observesFleet, Bool.and_false, metering, drainFrame, noQueuedRelease, Option.bind]
    all_goals
      change { s.native with pendingRelease := none } = s.native
      generalize s.native = ledger at noQueuedRelease ⊢
      cases ledger
      cases noQueuedRelease
      rfl
  let next : RuleRunner.State := {
    before with
    fleet := after.fleet
    native := s.native.captureFleet before.fleet .tick after.fleet }
  have preserves : before.keepsMode after.fleet := by
    intro i h
    change s.modeIssue = some i at h
    rw [unattached] at h
    cases h
  have move : RuleRunner.Step rules before .daemon (.fleet .tick) next :=
    .fleet _ (.native (.tick _)) (RuleRunner.State.keepsModeAtOfKeepsMode preserves)
      ungapped trivial (Or.inr (by cases rules.parent <;> simp [TimedFleet.ParentCapacityControls.removedRule])) native drain
  have same : next = atClock s (n + 1) := by
    unfold next
    rw [nativeFrame] <;> rfl
  exact same ▸ move

#print axioms scopedDispatchSelected
#print axioms QuietAt

#print axioms settledClockStep
#print axioms temporalFromQuietTail
#print axioms temporalFromPulseTail
#print axioms temporalFromScheduledTail

end Engine.V7.Proofs.R12b

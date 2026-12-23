import Engine.Contracts
import Engine.Proofs.FairContinuation.All
import Engine.Proofs.R9.AttachedBoot

namespace Engine.V7.Contracts.Proofs.R12a.QuietTail

open Engine.V6 TimedFleet
open RuleRunner (SenderAction RequestRef RequestRecorded)

/-- Records that may remain on the suffix of a trace with no executable
work. Ranking observations and old release receipts do not themselves owe work. -/
structure Frame where
  merge : OpaqueMerge.State
  limits : Limits
  now : Nat
  release : Nat
  releaseEnds : Table Nat Unit := fun _ => none
  issues : Table IssueId Issue := fun _ => none
  unmanaged : ∀ i x, issues i = some x → x.row.managed = false := by
    intro _ _ missing
    cases missing
  parents : Table IssueId IssueId := fun _ => none
  noParent : ∀ i, parents i = none
  rank : Table IssueId Nat := fun _ => none
  proposedRank : Table IssueId Nat := fun _ => none
  creationOrdinals : Table IssueId Nat := fun _ => none
  nextCreationOrdinal : Nat := 0
  releaseDebt : RuleRunner.ReleaseDebt := {}

def Frame.state (f : Frame) : RuleRunner.State :=
  { fleet := {
      fleet := { engine := { world := {
        dispatch := { issues := f.issues, parents := f.parents, rank := f.rank
                      creationOrdinals := f.creationOrdinals, nextCreationOrdinal := f.nextCreationOrdinal }
        controller := { proposedRank := f.proposedRank } } }, release := .ready f.release }
      now := f.now }
    merge := f.merge
    mode := OpaqueModeDrain.initial .a2
    native := { limits := some f.limits, releaseEnds := f.releaseEnds, releaseDebt := f.releaseDebt } }

inductive Variant where
  | original | foreignRank | staleRelease

def Variant.fleet : Variant → Audit.Variant
  | .original => .original
  | .foreignRank => .writesForeignRank
  | .staleRelease => .staleReleaseCompletion

def Variant.rules (variant : Variant) : Rules := { fleet := variant.fleet }

private def DemandedBase : Fleet.Action → Prop
  | .admission (.reserve _) | .admission (.release _) | .admission (.reply _)
  | .work (.enqueue ..) | .work (.answer _) | .terminal (.answer _)
  | .engine (.enqueue _) | .engine (.commit _) | .engine (.refuseStaleDuty _) | .engine (.rearmDuty _)
  | .engine (.commitParentChoice _) | .engine (.commitParentEffect _) | .engine (.cancelParentChoice _)
  | .engine (.stopForChild _) | .engine (.engine (.wakePersonWait _))
  | .engine (.engine (.nudgeArchitect _)) | .engine (.engine (.commitAsk _)) => True
  | _ => False

private def DemandedTimed : TimedFleet.Event → Prop
  | .base e => DemandedBase e
  | .start .. | .worker .. | .send _ | .timeout _ | .retire _ | .finishRelease _ => True
  | _ => False

private theorem baseNeverDemanded {s : Frame} {p e next}
    (move : Fleet.Step s.state.fleet.fleet p e next) (demand : DemandedBase e) : False := by
  cases move
  case engine =>
    cases ‹Engine.V7.Step _ _ _ _› <;> try exact demand
    all_goals first
    | (have current := (‹ParentDutyKey.current _ _›).1;
       change s.parents _ = some _ at current; rw [s.noParent] at current; cases current)
    | contradiction
    | (cases ‹Move _ _ _ _› <;> first | exact demand | contradiction)
  case admission =>
    cases ‹Admission.Step _ _ _ _› <;> try exact demand
    case reserve =>
      have candidate := ‹Admission.State.candidate _ _ _ _›
      have unmanaged := s.unmanaged _ _ candidate.1.1
      cases unmanaged.symm.trans candidate.1.2.1
    case answer => contradiction
    case release => exact List.not_mem_nil (by assumption)
  case work =>
    cases ‹WorkStep _ _ _ _› <;> try exact demand
    case enqueue =>
      have ready := ‹EngineDuty.ready _ _›
      cases ‹DispatchDuty›
      · obtain ⟨_, _, absent, _⟩ := ready
        cases absent
      · obtain ⟨_, _, _, _, _, _, absent, _⟩ := ready
        cases absent
    all_goals contradiction
  case terminal =>
    cases ‹TerminalStep _ _ _ _› <;> first | exact demand | contradiction
  all_goals exact demand

private theorem timedNeverDemanded {s : Frame} {p e next}
    (move : TimedFleet.Step s.state.fleet p e next) (demand : DemandedTimed e) : False := by
  cases move <;> try exact demand
  case base => exact baseNeverDemanded (s := s) (by assumption) demand
  case start =>
    cases ‹Fleet.Step _ _ _ _›
    obtain ⟨_, reservation, absent, _⟩ := ‹Fleet.State.engineGate _ (.retryArchitect _ _)›
    exact List.not_mem_nil absent
  case worker =>
    cases ‹Fleet.Step _ _ _ _›
    obtain ⟨_, reservation, absent, _⟩ := ‹Fleet.State.engineGate _ (.workerIntent _ _)›
    exact List.not_mem_nil absent
  case send => cases (‹TimedFleet.State.pending _ _ _›).1
  case timeout => cases (‹TimedFleet.State.pending _ _ _›).1
  case retire => cases (‹TimedFleet.State.pending _ _ _›).1
  case finishRelease =>
    cases ‹Fleet.Step _ _ _ _›
    contradiction

private theorem auditNeverDemanded {variant : Variant} {s : Frame} {p e t}
    (move : Audit.MoveWith variant.rules.fleet s.state.fleet p e t) (demand : DemandedTimed e) : False := by
  cases variant <;> cases move <;> first
  | exact timedNeverDemanded (s := s) (by assumption) demand
  | contradiction
  | exact demand
  | cases ‹Audit.CloseEvidenceWith _ _ _›
  | cases ‹s.state.fleet.fleet.release = .active _›

private theorem noTimedService {variant : Variant} {s : Frame} {p e t label}
    (move : RuleRunner.Step variant.rules s.state p e t)
    (seen : timedEvent e = some label) (demand : DemandedTimed label) : False := by
  cases move <;> simp [timedEvent, RuleRunner.Event.capturedFleet, NativeDuties.Event.timedEvent] at seen
  case fleet =>
    subst label
    exact auditNeverDemanded (variant := variant) (s := s) (by assumption) demand
  case admission =>
    subst label
    cases ‹AdmissionControls.MoveWith _ _ _ _ _› <;> first
    | exact timedNeverDemanded (s := s) (by assumption) demand
    | contradiction
    | cases ‹AdmissionControls.DispatchObservation _ _ _› <;> exact demand
  case gap => contradiction
  case parent =>
    subst label
    rcases ParentCapacityControls.originalMoves (by assumption) with native | ⟨_, observed⟩
    · exact timedNeverDemanded (s := s) native demand
    · cases observed <;> exact demand
  case dropChildFailureDuty | gapDropChildFailureDuty =>
    have disabled := (‹RuleRunner.ChildFailureDrop _ _ _ _ _›).fault
    cases variant <;> cases disabled
  case acceptReady | recoverReady =>
    subst label
    exact demand
  case dutyInput =>
    cases ‹NativeDuties.Duty› <;> (try simp at seen)
    subst label
    exact demand
  case duties =>
    cases ‹NativeDuties.Event› <;> first
    | assumption
    | (try simp at seen) <;> subst label <;> exact demand
  case eligibility =>
    subst label
    exact demand

private def DemandedNative : RuleRunner.Event → Prop
  | .gap (.endObsolete _) | .gap (.reconnect _)
  | .request (.retry _) | .request (.receive _) | .request (.publish _)
  | .queueExpired _ | .replaceSilent .. | .workerClock (.due ..) | .workerClock (.exhaust _)
  | .duties (.session ..) | .duties (.finalized ..)
  | .workerDueSource (.commit ..) | .finalization (.publish ..) | .drain (.boot _) | .mode .boot
  | .openChoice .. | .retireOlder _ | .drain (.cancelStart ..)
  | .drain (.authorizeStartCancellation ..) | .recoverReady _ | .retireReady _
  | .applyCarriedWorkerNudge ..
  | .drain (.finishSwitch ..) | .drain (.abortSwitch ..) | .mode (.finishSwitch ..) | .mode (.abortSwitch _) => True
  | _ => False

private theorem noDrainingPhase (s : Frame) (i : IssueId) {old target}
    (draining : (s.state.native.drain.ledger s.state.fleet i).phase = .draining old target) : False := by
  change (((s.issues i).map fun x =>
    ({ phase := .active (NativeDrain.issueMode x), epoch := x.modeEpoch } : NativeDrain.Control)).getD {}).phase =
    .draining old target at draining
  cases found : s.issues i <;> rw [found] at draining <;> cases draining

private theorem noNativeService {variant : Variant} {s : Frame} {p e t}
    (move : RuleRunner.Step variant.rules s.state p e t) (demand : DemandedNative e) : False := by
  cases move <;> try exact demand <;> try contradiction
  case mode => cases ‹s.state.modeIssue = some _›
  case openChoice => exact ‹s.state.native.choice.candidate _ _›
  case retireOlder => cases ‹(world s.state).daemon.attempts _ = some _›
  case gap => cases ‹s.state.gap = some _›
  case request => cases ‹s.state.request = some _›
  case recoverReady => cases ‹s.state.native.savedReady _ = some _›
  case retireReady => cases ‹s.state.native.savedReady _ = some _›
  case replaceSilent => cases ‹(world s.state).dispatch.obligations _ = some _›
  case expireQueue => cases (‹TimedFleet.State.pending _ _ _›).1
  case applyCarriedWorkerNudge =>
    obtain ⟨_, absent, _⟩ := ‹RuleRunner.State.carriedWorkerNudgeEnabled _ _ _ _›
    cases absent
  case workerClock =>
    cases ‹NativeWorker.Step _ _ _ _ _ _ _ _ _› <;> first | exact demand | contradiction
  case workerDueSource =>
    cases ‹WorkerDueSource.Step _ _ _ _ _ _ _›
    contradiction
  case drain =>
    cases ‹NativeDrain.Step _ _ _ _ _ _› <;> try exact demand
    case authorizeStartCancellation => cases (‹TimedFleet.State.pending _ _ _›).1
    case cancelStart => cases (‹TimedFleet.State.pending _ _ _›).1
    case finishSwitch => exact noDrainingPhase s _ (by assumption)
    case abortSwitch => exact noDrainingPhase s _ (by assumption)
    case boot =>
      have running (i : IssueId) : (s.state.native.drain.ledger s.state.fleet i).process = .running := by
        change (((s.issues i).map fun x =>
          ({ phase := .active (NativeDrain.issueMode x), epoch := x.modeEpoch } : NativeDrain.Control)).getD {}).process =
          .running
        cases s.issues i <;> rfl
      have crashed := ‹(s.state.native.drain.ledger s.state.fleet _).process = .crashed›
      rw [running] at crashed
      cases crashed
  case duties =>
    cases ‹NativeDuties.Step _ _ _ _ _ _ _ _› <;> try exact demand <;> try contradiction
    case session => cases ‹s.state.native.duties.failures _ = some _›
    case finalized =>
      cases ‹NativeFinalization.Step _ _ _ _ _ _›
      cases ‹s.state.native.finalization.outcomes _ = some _›
  case finalization =>
    cases ‹NativeFinalization.StepWith _ _ _ _ _ _ _› <;> first | exact demand | contradiction
  case creditWrongDelivery =>
    have fault := ‹variant.rules.creditsWrongDelivery _ _ _›
    cases variant <;> simp [Variant.rules, Variant.fleet, RuleRunner.Rules.creditsWrongDelivery] at fault
  case dropFinalization =>
    cases variant <;> contradiction

private theorem quietServices {variant : Variant} {r : Runner variant.rules} {cut : Nat} {p selects}
    (frames : ∀ n ≥ cut, ∃ f : Frame, r.state n = f.state)
    (guard : ∀ e, selects e → DemandedNative e ∨ ∃ label, timedEvent e = some label ∧ DemandedTimed label) :
    Services r p selects := by
  intro n recurrent
  obtain ⟨m, atLeast, e, next, selected, move, _⟩ := recurrent (max n (max cut r.originalUntil)) (Nat.le_max_left _ _)
  have cutoff : cut ≤ m := by omega
  have afterFork : r.originalUntil ≤ m := by omega
  obtain ⟨f, state⟩ := frames m cutoff
  simp only [Runner.policy, Nat.not_lt.mpr afterFork, ite_false, state] at move
  rcases guard e selected with native | ⟨label, seen, timed⟩
  · exact (noNativeService (variant := variant) (s := f) move native).elim
  · exact (noTimedService (variant := variant) (s := f) move seen timed).elim

private theorem quietDutyService {variant : Variant} {r : Runner variant.rules} {cut : Nat}
    (frames : ∀ n ≥ cut, ∃ f : Frame, r.state n = f.state)
    (duty : NativeDuties.Duty) (attempt : SessionId) : DutyService r duty attempt := by
  intro n recurrent
  obtain ⟨m, atLeast, ⟨_, _, _, move, _⟩, _⟩ := recurrent (max n cut) (Nat.le_max_left _ _)
  obtain ⟨f, state⟩ := frames m (Nat.le_trans (Nat.le_max_right _ _) atLeast)
  rw [state] at move
  obtain ⟨_, _, key, _, _, authorized, _, _, rfl, _⟩ := move.deliveryExactly
  have found := authorized.1
  change (NativeDuties.world (NativeDuties.deliver f.state.fleet duty attempt)).daemon.architectAuthority key =
    some attempt at found
  rw [NativeDuties.deliver_current] at found
  cases found

private theorem quietSenderService {variant : Variant} {r : Runner variant.rules} {cut : Nat}
    (frames : ∀ n ≥ cut, ∃ f : Frame, r.state n = f.state ∧ r.sender n = {})
    (p : Part) (action : SenderAction) : SenderService r p action := by
  intro n recurrent
  obtain ⟨m, atLeast, next, move, _⟩ := recurrent (max n cut) (Nat.le_max_left _ _)
  obtain ⟨f, state, sender⟩ := frames m (Nat.le_trans (Nat.le_max_right _ _) atLeast)
  rw [state, sender] at move
  cases move <;> try contradiction
  all_goals cases ‹RequestRef› <;> simp [RequestRecorded, Frame.state] at *

private theorem handlerDemand {label} (handler : DaemonHandler label ∨ DispatchHandler label) :
    DemandedTimed label := by
  unfold DaemonHandler DispatchHandler at handler
  unfold DemandedTimed
  cases label <;> simp_all
  case base e =>
    unfold DemandedBase
    cases e <;> try simp_all
    case admission action => cases action <;> simp_all
    case work action => cases action <;> simp_all
    case terminal action => cases action <;> simp_all
    case engine action =>
      cases action <;> simp_all
      case engine core => cases core <;> simp_all

/-- No selector is ignored on the suffix: a run is fair because none of them
is executable there. Clock progress and release-operator inputs are separate. -/
theorem temporal {variant : Variant} {r : Runner variant.rules} {cut : Nat}
    (frames : ∀ n ≥ cut, ∃ f : Frame, r.state n = f.state ∧ r.sender n = {})
    (clock : ClockRuns r) (operator : ReleaseOperatorService r) : Temporal r := by
  have runnerFrames : ∀ n ≥ cut, ∃ f : Frame, r.state n = f.state := by
    intro n late
    obtain ⟨f, state, _⟩ := frames n late
    exact ⟨f, state⟩
  apply FairContinuation.temporalOfServices (attachment := R9.modeAttachmentFixed r)
  · intro part selects need
    apply quietServices runnerFrames
    intro e selected
    cases need
    case daemonTimed label handler => exact Or.inr ⟨label, selected, handlerDemand (Or.inl handler)⟩
    case dispatchTimed label handler => exact Or.inr ⟨label, selected, handlerDemand (Or.inr handler)⟩
    case start => obtain ⟨id, seen⟩ := selected; exact Or.inr ⟨_, seen, trivial⟩
    case enqueue => obtain ⟨id, seen⟩ := selected; exact Or.inr ⟨_, seen, trivial⟩
    case commitAsk => exact Or.inr ⟨_, selected, trivial⟩
    case reconnect => obtain ⟨_, rfl⟩ := selected; exact Or.inl trivial
    case session => obtain ⟨_, rfl⟩ := selected; exact Or.inl trivial
    case workerSource => obtain ⟨_, rfl⟩ := selected; exact Or.inl trivial
    case finalized => obtain ⟨_, rfl⟩ := selected; exact Or.inl trivial
    case choice => obtain ⟨_, rfl⟩ := selected; exact Or.inl trivial
    all_goals cases selected; exact Or.inl trivial
  · intro selects need n recurrent
    obtain ⟨m, past, e, t, selected, step, _⟩ :=
      recurrent (max n (max cut r.originalUntil)) (Nat.le_max_left _ _)
    obtain ⟨s, frame⟩ := runnerFrames m (by omega)
    simp only [Runner.policy, show ¬ m < r.originalUntil by omega, ite_false, frame] at step
    rw [frame] at selected
    cases need
    case conclusion =>
      rcases selected with ⟨_, rfl⟩ | rfl | ⟨attachment, _⟩
      · exact (noNativeService step trivial).elim
      · exact (noNativeService step trivial).elim
      · cases attachment
    case nativeDisposition =>
      obtain ⟨⟨_, _, phase⟩, _⟩ := selected
      exact (noDrainingPhase s _ phase).elim
    case attachedDisposition => cases selected.1
    case dutyDisposition =>
      obtain ⟨_, _, allowed⟩ := selected
      obtain ⟨_, phase, _⟩ := allowed.2.2.2.2
      exact (noDrainingPhase s _ phase).elim
    case rejectDecision => cases selected.1.2.1
    case preTicketCancellation =>
      obtain ⟨_, _, enabled⟩ := selected
      obtain ⟨_, _, _, phase⟩ := enabled.1
      exact (noDrainingPhase s _ phase).elim
  · intro p action _
    exact quietSenderService frames p action
  · exact quietDutyService runnerFrames
  · exact clock
  · exact operator

#print axioms temporal

end Engine.V7.Contracts.Proofs.R12a.QuietTail

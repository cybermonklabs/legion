import Engine.Contracts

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
  obligations : Table Nat OwedRecord := fun _ => none
  sources : Table Nat (NativeDuties.Source × EscalationKey) := fun _ => none
  choice : { c : NativeChoice.State // ∀ key since, ¬ c.candidate key since } := ⟨{}, fun _ _ h => h⟩
  finalization : NativeFinalization.State := {}
  pendingRecord : Option (NativeFinalization.DeliveryKey × NativeFinalization.Result) := none
  outcomesRecorded : ∀ key result, finalization.outcomes key = some result →
      finalization.recorded key ≠ none ∨ pendingRecord = some (key, result) := by
    intro _ _ missing
    cases missing
  recordsPublished : ∀ key result, finalization.recorded key = some result → finalization.published key ≠ none := by
    intro _ _ missing
    cases missing

def Frame.state (f : Frame) : RuleRunner.State :=
  { fleet := {
      fleet := { engine := { world := {
        dispatch := { issues := f.issues, parents := f.parents, rank := f.rank
                      creationOrdinals := f.creationOrdinals, nextCreationOrdinal := f.nextCreationOrdinal
                      obligations := f.obligations }
        controller := { proposedRank := f.proposedRank } } }, release := .ready f.release }
      now := f.now }
    merge := f.merge
    mode := OpaqueModeDrain.initial .a2
    native := { limits := some f.limits, releaseEnds := f.releaseEnds, releaseDebt := f.releaseDebt
                duties := { sources := f.sources }, finalization := f.finalization, choice := f.choice.val } }

theorem Frame.tick (f : Frame) (rules : Rules) :
    RuleRunner.Step rules f.state .daemon (.fleet .tick) { f with now := f.now + 1 }.state := by
  let s := f.state
  let t := { f with now := f.now + 1 }.state
  have allowed : rules.permitsDrainFleet s .tick t.fleet :=
    NativeDrain.State.permitsUntracked (fun _ => rfl) (fun _ _ => rfl)
      (NativeDrain.blankCaptureQueue .tick) (fun _ x found => ⟨x, found, rfl, rfl⟩)
  have step : RuleRunner.Step rules s .daemon (.fleet .tick)
      { s with fleet := t.fleet, native := s.native.captureFleet s.fleet .tick t.fleet } :=
    .fleet _ (.native (.tick _)) (by intro _ missing; cases missing) rfl trivial
      (Or.inr (by simp [TimedFleet.ParentCapacityControls.removedRule])) ⟨trivial, trivial⟩ allowed
  have same : s.native.captureFleet s.fleet .tick t.fleet = t.native := by
    simp [s, t, Frame.state, RuleRunner.NativeState.captureFleet, RuleRunner.NativeState.afterFleet,
      NativeDrain.captureBlank (e := .tick) .tick, NativeDuties.State.captureFleet, NativeChoice.observesFleet]
    funext id
    rfl
  rw [same] at step
  exact step

inductive Variant where
  | original | foreignRank | staleRelease | selfPass | rejectedCredit | outsideCredit | oldCredit | lostRecord

def Variant.fleet : Variant → Audit.Variant
  | .original => .original
  | .foreignRank => .writesForeignRank
  | .staleRelease => .staleReleaseCompletion
  | .selfPass => .acceptsSelfPass
  | .rejectedCredit => .creditsRejectedDelivery
  | .outsideCredit => .creditsOutsideDelivery
  | .oldCredit => .creditsOldDelivery
  | .lostRecord => .dropsFinalizationRecord

def Variant.rules (variant : Variant) : Rules := { fleet := variant.fleet }

private def DemandedBase : Fleet.Action → Prop
  | .admission (.reserve _) | .admission (.release _) | .admission (.reply _)
  | .work (.enqueue ..) | .work (.answer _) | .terminal (.answer _)
  | .engine (.enqueue _) | .engine (.commit _) | .engine (.refuseStaleDuty _)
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
      · obtain ⟨_, _, _, _, _, _, _, _, absent, _⟩ := ready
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
  case acceptReady =>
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
  | .duties (.session ..)
  | .workerDueSource (.commit ..) | .finalization (.publish ..) | .drain (.boot _) | .mode .boot
  | .openChoice .. | .retireOlder _ | .drain (.cancelStart ..)
  | .drain (.authorizeStartCancellation ..) | .drain (.finishSwitch ..) | .drain (.abortSwitch ..)
  | .mode (.finishSwitch ..) | .mode (.abortSwitch _) => True
  | _ => False

private theorem quietPhase (s : Frame) (i : IssueId) (old next : OpaqueModeDrain.Mode) :
    (s.state.native.drain.ledger s.state.fleet i).phase ≠ .draining old next := by
  change (((s.issues i).map fun x =>
    ({ phase := .active (NativeDrain.issueMode x), epoch := x.modeEpoch } : NativeDrain.Control)).getD {}).phase ≠ _
  cases s.issues i <;> intro impossible <;> cases impossible

private theorem noNativeService {variant : Variant} {s : Frame} {p e t}
    (move : RuleRunner.Step variant.rules s.state p e t) (demand : DemandedNative e) : False := by
  cases move <;> try exact demand <;> try contradiction
  case mode => cases ‹s.state.modeIssue = some _›
  case openChoice => exact s.choice.property _ _ (by assumption)
  case retireOlder => cases ‹(world s.state).daemon.attempts _ = some _›
  case gap => cases ‹s.state.gap = some _›
  case request => cases ‹s.state.request = some _›
  case replaceSilent =>
    have absent := (‹World.currentArchitect _ _ _›).1
    cases absent
  case expireQueue => cases (‹TimedFleet.State.pending _ _ _›).1
  case workerClock =>
    cases ‹NativeWorker.Step _ _ _ _ _ _ _ _ _› <;> first | exact demand | contradiction
  case workerDueSource =>
    cases ‹WorkerDueSource.Step _ _ _ _ _ _ _›
    contradiction
  case drain =>
    cases ‹NativeDrain.Step _ _ _ _ _ _› <;> try exact demand
    case authorizeStartCancellation => cases (‹TimedFleet.State.pending _ _ _›).1
    case cancelStart => cases (‹TimedFleet.State.pending _ _ _›).1
    case finishSwitch => exact quietPhase s _ _ _ (by assumption)
    case abortSwitch => exact quietPhase s _ _ _ (by assumption)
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
  case finalization =>
    cases ‹NativeFinalization.StepWith _ _ _ _ _ _ _› <;> try exact demand
    exact s.recordsPublished _ _ (by assumption) (by assumption)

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

private theorem selectedFinalization {variant : Variant} {s : Frame} {key outcome owed t}
    (move : RuleRunner.Step variant.rules s.state .dispatch (.duties (.finalized key outcome owed)) t) :
    s.pendingRecord = some (key, outcome) := by
  have actual {next fleet train} (taken : NativeDuties.Step s.state.native.duties s.state.fleet
      s.state.native.finalization .dispatch (.finalized key outcome owed) next fleet train) :
      s.pendingRecord = some (key, outcome) := by
    cases taken
    cases ‹NativeFinalization.Step _ _ _ _ _ _›
    exact (s.outcomesRecorded _ _ (by assumption)).resolve_left (fun recorded => recorded (by assumption))
  cases move <;> exact actual (by assumption)

def ServesPending {rules : Rules} (r : Runner rules) (n : Nat) (f : Frame) : Prop :=
  ∀ key result, f.pendingRecord = some (key, result) → ∃ j ≥ n, r.owner j = .dispatch ∧
    ∃ owed, r.event j = .duties (.finalized key result owed)

private theorem quietRecords {variant : Variant} {r : Runner variant.rules} {cut : Nat}
    (frames : ∀ n ≥ cut, ∃ f : Frame, r.state n = f.state ∧ r.sender n = {} ∧ ServesPending r n f)
    (key : NativeFinalization.DeliveryKey) (result : NativeFinalization.Result) :
    Services r .dispatch (fun e => ∃ owed, e = .duties (.finalized key result owed)) := by
  intro n recurrent
  obtain ⟨m, late, _, _, ⟨owed, rfl⟩, move, _⟩ :=
    recurrent (max n (max cut r.originalUntil)) (Nat.le_max_left _ _)
  have cutBefore : cut ≤ m := by omega
  have fixed : r.originalUntil ≤ m := by omega
  obtain ⟨f, state, _, serves⟩ := frames m cutBefore
  simp only [Runner.policy, Nat.not_lt.mpr fixed, ite_false, state] at move
  obtain ⟨j, after, part, selected⟩ := serves key result (selectedFinalization (variant := variant) move)
  exact ⟨j, by omega, part, selected⟩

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
theorem temporalWithRecords {variant : Variant} {r : Runner variant.rules} {cut : Nat}
    (pendingFrames : ∀ n ≥ cut, ∃ f : Frame, r.state n = f.state ∧ r.sender n = {} ∧ ServesPending r n f)
    (clock : ClockRuns r) (operator : ReleaseOperatorService r) : Temporal r := by
  have frames : ∀ n ≥ cut, ∃ f : Frame, r.state n = f.state ∧ r.sender n = {} := by
    intro n late
    obtain ⟨f, state, sender, _⟩ := pendingFrames n late
    exact ⟨f, state, sender⟩
  have runnerFrames : ∀ n ≥ cut, ∃ f : Frame, r.state n = f.state := by
    intro n late
    obtain ⟨f, state, _⟩ := frames n late
    exact ⟨f, state⟩
  refine ⟨?_, ?_, ?_, clock, operator⟩
  · refine ⟨?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_,
      fun id attempt => quietDutyService runnerFrames (.work id) attempt,
      fun id attempt => quietDutyService runnerFrames (.refusal id) attempt, ?_,
      fun key attempt => quietDutyService runnerFrames (.parent key) attempt, ?_, ?_⟩
    · intro label handled
      exact quietServices runnerFrames fun e seen => Or.inr ⟨label, seen, handlerDemand (Or.inl handled)⟩
    · intro key
      exact quietServices runnerFrames fun e ⟨id, seen⟩ => Or.inr ⟨.start key id, seen, trivial⟩
    · intro id
      apply quietServices runnerFrames
      rintro _ rfl
      exact Or.inl trivial
    · intro id
      apply quietServices runnerFrames
      rintro _ rfl
      exact Or.inl trivial
    · intro req
      exact quietSenderService frames _ _
    · intro id
      apply quietServices runnerFrames
      rintro _ rfl
      exact Or.inl trivial
    · intro id since
      apply quietServices runnerFrames
      rintro _ rfl
      exact Or.inl trivial
    · intro id
      apply quietServices runnerFrames
      rintro _ rfl
      exact Or.inl trivial
    · intro owed attempt
      apply quietServices runnerFrames
      rintro _ rfl
      exact Or.inl trivial
    · intro duty
      exact quietServices runnerFrames fun e ⟨id, seen⟩ =>
        Or.inr ⟨.base (.work (.enqueue id duty)), seen, trivial⟩
    · intro issue id
      apply quietServices runnerFrames
      rintro _ rfl
      exact Or.inl trivial
    · intro attempt
      apply quietServices runnerFrames
      rintro _ rfl
      exact Or.inl trivial
  · refine ⟨?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_⟩
    · intro label handled
      exact quietServices runnerFrames fun e seen => Or.inr ⟨label, seen, handlerDemand (Or.inr handled)⟩
    · intro id
      exact quietServices runnerFrames fun e seen =>
        Or.inr ⟨.base (.engine (.engine (.commitAsk id))), seen, trivial⟩
    · intro attempt sequence
      apply quietServices runnerFrames
      rintro _ ⟨_, rfl⟩
      exact Or.inl trivial
    · intro attempt since
      apply quietServices runnerFrames
      rintro _ ⟨_, rfl⟩
      exact Or.inl trivial
    · exact quietRecords pendingFrames
    · intro key outcome
      apply quietServices runnerFrames
      rintro _ rfl
      exact Or.inl trivial
    · intro issue
      apply quietServices runnerFrames
      rintro _ rfl
      exact Or.inl trivial
    · intro issue attached
      apply quietServices runnerFrames
      rintro _ rfl
      exact Or.inl trivial
    · intro key
      apply quietServices runnerFrames
      rintro _ ⟨_, rfl⟩
      exact Or.inl trivial
    · intro issue id
      apply quietServices runnerFrames
      rintro _ rfl
      exact Or.inl trivial
    · intro issue epoch
      apply quietServices runnerFrames
      intro e selected
      rcases selected with ⟨_, rfl⟩ | rfl | ⟨_, ⟨_, rfl⟩ | rfl⟩ <;> exact Or.inl trivial
    · constructor
      · intro issue epoch address source n recurrent
        obtain ⟨m, late, e, t, selected, _, _⟩ := recurrent (max n cut) (Nat.le_max_left _ _)
        obtain ⟨f, state⟩ := runnerFrames m (Nat.le_trans (Nat.le_max_right _ _) late)
        rw [state] at selected
        obtain ⟨⟨old, next, phase⟩, _⟩ := selected
        exact (quietPhase f issue old next phase).elim
      · intro issue epoch source n recurrent
        obtain ⟨m, late, e, t, selected, _, _⟩ := recurrent (max n cut) (Nat.le_max_left _ _)
        obtain ⟨f, state⟩ := runnerFrames m (Nat.le_trans (Nat.le_max_right _ _) late)
        rw [state] at selected
        cases selected.1
  · refine ⟨?_, ?_, ?_, fun _ => ⟨quietSenderService frames _ _, quietSenderService frames _ _,
      quietSenderService frames _ _⟩⟩
    · intro id
      apply quietServices runnerFrames
      rintro _ rfl
      exact Or.inl trivial
    · intro id
      apply quietServices runnerFrames
      rintro _ rfl
      exact Or.inl trivial
    · apply quietServices runnerFrames
      rintro _ ⟨_, rfl⟩
      exact Or.inl trivial

theorem temporal {variant : Variant} {r : Runner variant.rules} {cut : Nat}
    (frames : ∀ n ≥ cut, ∃ f : Frame, r.state n = f.state ∧ r.sender n = {} ∧ f.pendingRecord = none)
    (clock : ClockRuns r) (operator : ReleaseOperatorService r) : Temporal r := by
  apply temporalWithRecords (cut := cut) ?_ clock operator
  intro n late
  obtain ⟨f, state, sender, noDebt⟩ := frames n late
  exact ⟨f, state, sender, fun _ _ debt => by rw [noDebt] at debt; cases debt⟩

#print axioms temporal

end Engine.V7.Contracts.Proofs.R12a.QuietTail

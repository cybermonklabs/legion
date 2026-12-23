import Engine.Proofs.R12a.CounterexampleEffects

namespace Engine.V7.Contracts.Proofs.R12a

open Engine.V6
open TimedFleet
open RuleRunner (SenderAction RequestRef RequestRecorded DurableReply)

private def inertRow : V3.IssueRow := ⟨.todo, false, ⟨0, 0⟩⟩
private def inertIssue : Issue := { row := inertRow }
private def rankTable : Option Nat → Table IssueId Nat
  | none => fun _ => none
  | some value => put (fun _ => none) 0 (some value)

private def quietWorld (existsIssue : Bool) (proposal rank : Option Nat) : World :=
  { dispatch := {
      issues := if existsIssue then put (fun _ => none) 0 (some inertIssue) else fun _ => none
      parents := if existsIssue then put (fun _ => none) 0 none else fun _ => none
      creationOrdinals := if existsIssue then rankTable (some 0) else rankTable none
      nextCreationOrdinal := if existsIssue then 1 else 0
      rank := rankTable rank }
    controller := { proposedRank := rankTable proposal } }

private def rankSnapshot (w : World) (now : Nat) : RuleRunner.State :=
  { fleet := { fleet := { engine := { world := w } }, now }
    merge := OpaqueMerge.initial ⟨⟨0⟩, ⟨0⟩⟩ ⟨⟨0⟩, []⟩
    mode := OpaqueModeDrain.initial .a2
    native := { limits := some {} } }

private inductive RankLabel : TimedFleet.Event → Prop where
  | create : RankLabel (.base (.engine (.engine (.create 0))))
  | propose : RankLabel (.base (.engine (.engine (.rankProposed 0))))
  | commit : RankLabel (.base (.engine (.engine (.rankCommitted 0))))
  | tick : RankLabel .tick

private theorem rankQueueQuiet {before after : TimedFleet.State} {e} (label : RankLabel e)
    (d : NativeDrain.State) (issue : IssueId) (address : NativeDrain.Addr) :
    NativeDrain.captureQueue d before after e issue address = none := by
  obtain ⟨kind, id⟩ := address
  cases label <;> cases kind <;> rfl

private theorem rankCommitQuiet {before after : TimedFleet.State} {e} (label : RankLabel e)
    (issue : IssueId) (address : NativeDrain.Addr) : NativeDrain.captureCommit before after e issue address = false := by
  obtain ⟨kind, id⟩ := address
  cases label <;> cases kind <;> rfl

private theorem rankMove {rules : Rules} {w w' : World} {p e now later}
    (label : RankLabel e) (move : Audit.MoveWith rules.fleet (rankSnapshot w now).fleet p e (rankSnapshot w' later).fleet)
    (noWorkers : ∀ id, w.daemon.attempts id = none)
    (modes : ∀ i x, w.dispatch.issues i = some x → ∃ y, w'.dispatch.issues i = some y ∧
      y.modeEpoch = x.modeEpoch ∧ y.stepless = x.stepless) :
    RuleRunner.Step rules (rankSnapshot w now) p (.fleet e) (rankSnapshot w' later) := by
  let s := rankSnapshot w now
  let t := rankSnapshot w' later
  have permits : rules.permitsDrainFleet s e t.fleet :=
    NativeDrain.State.permitsUntracked (fun _ => rfl) (fun _ _ => rfl) (rankQueueQuiet label _) modes
  have drain : s.native.drain.afterFleet s.fleet e t.fleet = s.native.drain := by
    let d := s.native.drain
    have rows : (d.afterFleet s.fleet e t.fleet).rows = d.rows := by
      funext i
      exact NativeDrain.afterFleet_other (fun a => ⟨rankQueueQuiet label d i a, rankCommitQuiet label i a⟩)
    change { d with rows := (d.afterFleet s.fleet e t.fleet).rows } = d
    rw [rows]
  have allowed : rules.permitsNativeFleet s e t.fleet := by
    cases label <;> exact ⟨trivial, trivial⟩
  have native : s.native.captureFleet s.fleet e t.fleet = t.native := by
    have configured : s.native.limits.isSome = true := rfl
    simp only [RuleRunner.NativeState.captureFleet, configured, ite_true, drain]
    cases label <;> simp [RuleRunner.NativeState.afterFleet, s, t, rankSnapshot, NativeDuties.State.captureFleet]
    all_goals first
    | (refine ⟨?_, rfl⟩; funext id; simp [NativeTiming.meters, noWorkers])
    | (funext id; simp [NativeTiming.meters, noWorkers])
  let output : RuleRunner.State := { s with fleet := t.fleet, native := s.native.captureFleet s.fleet e t.fleet }
  have actual : RuleRunner.Step rules s p (.fleet e) output :=
    .fleet _ move (by intro _ missing; cases missing) rfl (by cases label <;> trivial)
      (Or.inr (by cases label <;> simp [TimedFleet.ParentCapacityControls.removedRule])) allowed permits
  have exactOutput : output = t := by
    change { s with fleet := t.fleet, native := s.native.captureFleet s.fleet e t.fleet } = t
    rw [native] <;> rfl
  rw [exactOutput] at actual
  exact actual

private def rankPolicy (bad : Bool) : Rules := { fleet := if bad then .writesForeignRank else .original }

private def rankState : Nat → RuleRunner.State
  | 0 => rankSnapshot (quietWorld false none none) 0
  | 1 => rankSnapshot (quietWorld true none none) 0
  | 2 => rankSnapshot (quietWorld true (some 1) none) 0
  | n + 3 => rankSnapshot (quietWorld true (some 1) (some 1)) n

private def rankOwner (bad : Bool) : Nat → Part
  | 0 => .dispatch
  | 1 => .controller
  | 2 => if bad then .daemon else .dispatch
  | _ => .daemon

private def rankEvent : Nat → RuleRunner.Event
  | 0 => .fleet (.base (.engine (.engine (.create 0))))
  | 1 => .fleet (.base (.engine (.engine (.rankProposed 0))))
  | 2 => .fleet (.base (.engine (.engine (.rankCommitted 0))))
  | _ => .fleet .tick

private theorem rankStep (bad : Bool) (n : Nat) :
    RuleRunner.Step (rankPolicy bad) (rankState n) (rankOwner bad n) (rankEvent n) (rankState (n + 1)) := by
  rcases n with _ | (_ | (_ | n))
  · exact rankMove .create
      (.native (.base _ _ _ _ (.engine _ _ _ _ (.engine _ _ _ _ (.create _ 0 none inertRow rfl rfl) rfl)
        trivial trivial) trivial trivial)) (fun _ => rfl) (fun _ _ missing => by cases missing)
  · exact rankMove .propose
      (.native (.base _ _ _ _ (.engine _ _ _ _ (.engine _ _ _ _ (.proposeRank _ 0 1) rfl)
        trivial trivial) trivial trivial)) (fun _ => rfl) (fun _ x found => ⟨x, found, rfl, rfl⟩)
  · cases bad
    · exact rankMove .commit
        (.native (.base _ _ _ _ (.engine _ _ _ _ (.engine _ _ _ _ (.commitRank _ 0 1 rfl) rfl)
          trivial trivial) trivial trivial)) (fun _ => rfl) (fun _ x found => ⟨x, found, rfl, rfl⟩)
    · exact rankMove .commit (.writesForeignRank _ 0 1 rfl rfl) (fun _ => rfl)
        (fun _ x found => ⟨x, found, rfl, rfl⟩)
  · exact rankMove .tick (.native (.tick _)) (fun _ => rfl) (fun _ x found => ⟨x, found, rfl, rfl⟩)

private def rankRun (bad : Bool) : Runner (rankPolicy bad) where
  state := rankState
  owner := rankOwner bad
  event := rankEvent
  sender _ := {}
  senderEvent _ := none
  valid n := by
    have empty : (rankState n).native.pendingInput = none := by rcases n with _ | (_ | (_ | n)) <;> rfl
    simp only [Nat.not_lt_zero, ite_false]
    exact ⟨rankStep bad n, rfl, Or.inr (Or.inl (by simp [RuleRunner.Rules.allowsNormal, empty]))⟩

private theorem rankBoot (bad : Bool) : Boots (rankRun bad) := by
  refine ⟨⟨_, _, _, rfl⟩, ⟨.a2, rfl⟩, ?_, ?_, rfl, rfl⟩
  · intro _ missing
    cases missing
  · intro _ missing
    cases missing

private def rankInputs : InputTrace where
  script
    | 0 => some (.dispatch (.base (.engine (.engine (.create 0)))))
    | 1 => some (.controller (.base (.engine (.engine (.rankProposed 0)))))
    | _ => none
  arrival
    | 0 => some 0
    | 1 => some 1
    | _ => none
  limits := {}

private theorem rankArrivalIdentity (n index : Nat) (arrived : rankInputs.arrival n = some index) : n = index := by
  rcases n with _ | (_ | n) <;> simp [rankInputs] at arrived ⊢ <;> exact arrived

private theorem rankFits (bad : Bool) : FitsInputs (rankRun bad) rankInputs := by
  refine ⟨⟨?_, ?_⟩, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_,
    ?delivered, ?listed, ?ordered, rfl⟩
  case delivered =>
    intro index entry scripted _
    refine ⟨index, ?_⟩
    rcases index with _ | (_ | index) <;> simp [rankInputs] at scripted ⊢
  case listed =>
    intro n index arrived
    have same := rankArrivalIdentity n index arrived
    subst index
    rcases n with _ | (_ | n) <;> simp [rankInputs] at arrived ⊢
  case ordered =>
    intro n m i j before atN atM
    rw [← rankArrivalIdentity n i atN, ← rankArrivalIdentity m j atM]
    exact before
  all_goals
    intro n
    rcases n with _ | (_ | (_ | n)) <;> cases bad <;>
      simp [rankRun, rankInputs, InputTrace.at, rankEvent, rankOwner, Seen, timedEvent,
        RuleRunner.Event.capturedFleet, nativeInputAt, Input.isNativeIntake, DispatchCommand]
  all_goals
    rintro entry typed rfl
    exact typed

private theorem rankCausal (bad : Bool) : CausalInputs (rankRun bad) rankInputs := by
  refine ⟨rankFits bad, ?_, ?_, ?_⟩
  all_goals
    intro n
    rcases n with _ | (_ | (_ | n)) <;> simp [rankRun, rankInputs, InputTrace.at, rankEvent]

private theorem rankClock (bad : Bool) : ClockRuns (rankRun bad) := by
  intro n deadline
  refine ⟨max n deadline + 3, by omega, ?_⟩
  change deadline ≤ max n deadline
  omega

private theorem rankOperator (bad : Bool) : ReleaseOperatorService (rankRun bad) := by
  intro n episode active
  rcases n with _ | (_ | (_ | n)) <;> cases active


private def rankTail (n : Nat) := rankSnapshot (quietWorld true (some 1) (some 1)) n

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

private theorem noManagedRankIssue {n issue x}
    (found : (world (rankTail n)).dispatch.issues issue = some x) : x.row.managed = false := by
  by_cases same : issue = 0
  · subst issue
    change some inertIssue = some x at found
    cases found
    rfl
  · simp [rankTail, rankSnapshot, quietWorld, put, same] at found

private theorem noRankParent (n i : Nat) : (world (rankTail n)).dispatch.parents i = none := by
  simp [rankTail, rankSnapshot, quietWorld, put]

private theorem rankBaseNeverDemanded {n p e next}
    (move : Fleet.Step (rankTail n).fleet.fleet p e next) (demand : DemandedBase e) : False := by
  cases move
  case engine =>
    cases ‹Engine.V7.Step _ _ _ _› <;> try exact demand
    all_goals first
    | (have current := (‹ParentDutyKey.current _ _›).1; rw [noRankParent] at current; cases current)
    | contradiction
    | (cases ‹Move _ _ _ _› <;> first | exact demand | contradiction)
  case admission =>
    cases ‹Admission.Step _ _ _ _› <;> try exact demand
    case reserve =>
      have candidate := ‹Admission.State.candidate _ _ _ _›
      have unmanaged := noManagedRankIssue (n := n) candidate.1.1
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
      · obtain ⟨_, _, _, _, _, absent, _⟩ := ready
        cases absent
    all_goals contradiction
  case terminal =>
    cases ‹TerminalStep _ _ _ _› <;> first | exact demand | contradiction
  all_goals exact demand

private theorem rankTimedNeverDemanded {n p e next}
    (move : TimedFleet.Step (rankTail n).fleet p e next) (demand : DemandedTimed e) : False := by
  cases move <;> try exact demand
  case base => exact rankBaseNeverDemanded (by assumption) demand
  case start =>
    cases ‹Fleet.Step _ _ _ _›
    obtain ⟨_, reservation, absent, _⟩ := ‹Fleet.State.engineGate _ (.retryArchitect _ _)›
    exact List.not_mem_nil absent
  case worker =>
    cases ‹Fleet.Step _ _ _ _›
    obtain ⟨_, reservation, absent, _⟩ := ‹Fleet.State.engineGate _ (.workerIntent _ _)›
    exact List.not_mem_nil absent
  case send =>
    cases (‹TimedFleet.State.pending _ _ _›).1
  case timeout =>
    cases (‹TimedFleet.State.pending _ _ _›).1
  case retire =>
    cases (‹TimedFleet.State.pending _ _ _›).1
  case finishRelease =>
    cases ‹Fleet.Step _ _ _ _›
    contradiction

private theorem rankTailAudit {bad : Bool} {n p e t}
    (move : Audit.MoveWith (rankPolicy bad).fleet (rankTail n).fleet p e t)
    (demand : DemandedTimed e) : False := by
  cases bad <;> cases move <;> first
  | exact rankTimedNeverDemanded (by assumption) demand
  | contradiction
  | exact demand
  | cases ‹Audit.CloseEvidenceWith _ _ _›

private theorem rankTailNoTimed {bad : Bool} {n p e t label}
    (move : RuleRunner.Step (rankPolicy bad) (rankTail n) p e t)
    (seen : timedEvent e = some label) (demand : DemandedTimed label) : False := by
  cases move <;> simp [timedEvent, RuleRunner.Event.capturedFleet, NativeDuties.Event.timedEvent] at seen
  case fleet =>
    subst label
    exact rankTailAudit (bad := bad) (by assumption) demand
  case admission =>
    subst label
    cases ‹AdmissionControls.MoveWith _ _ _ _ _› <;> first
    | exact rankTimedNeverDemanded (by assumption) demand
    | contradiction
    | cases ‹AdmissionControls.DispatchObservation _ _ _› <;> exact demand
  case gap => contradiction
  case parent =>
    subst label
    rcases ParentCapacityControls.originalMoves (by assumption) with native | ⟨_, observed⟩
    · exact rankTimedNeverDemanded native demand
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
  | .duties (.session ..) | .duties (.finalized ..)
  | .workerDueSource (.commit ..) | .finalization (.publish ..) | .drain (.boot _) => True
  | _ => False

private theorem rankTailNoNative {bad : Bool} {n p e t}
    (move : RuleRunner.Step (rankPolicy bad) (rankTail n) p e t) (demand : DemandedNative e) : False := by
  cases move <;> try exact demand <;> try contradiction
  case gap => cases ‹(rankTail n).gap = some _›
  case request => cases ‹(rankTail n).request = some _›
  case replaceSilent => cases ‹(world (rankTail n)).dispatch.obligations _ = some _›
  case expireQueue => cases (‹TimedFleet.State.pending _ _ _›).1
  case workerClock =>
    cases ‹NativeWorker.Step _ _ _ _ _ _ _ _ _› <;> first | exact demand | contradiction
  case workerDueSource =>
    cases ‹WorkerDueSource.Step _ _ _ _ _ _ _›
    contradiction
  case drain =>
    cases ‹NativeDrain.Step _ _ _ _ _ _› <;> try exact demand
    have running (i : IssueId) : ((rankTail n).native.drain.ledger (rankTail n).fleet i).process = .running := by
      change (((((quietWorld true (some 1) (some 1)).dispatch.issues i).map fun x =>
        ({ phase := .active (NativeDrain.issueMode x), epoch := x.modeEpoch } : NativeDrain.Control)).getD {}).process) =
        .running
      cases (quietWorld true (some 1) (some 1)).dispatch.issues i <;> rfl
    have crashed := ‹((rankTail n).native.drain.ledger (rankTail n).fleet _).process = .crashed›
    rw [running] at crashed
    cases crashed
  case duties =>
    cases ‹NativeDuties.Step _ _ _ _ _ _ _ _› <;> try exact demand <;> try contradiction
    case session => cases ‹(rankTail n).native.duties.failures _ = some _›
    case finalized =>
      cases ‹NativeFinalization.Step _ _ _ _ _ _›
      cases ‹(rankTail n).native.finalization.outcomes _ = some _›
  case finalization =>
    cases ‹NativeFinalization.Step _ _ _ _ _ _› <;> first | exact demand | contradiction

private theorem rankQuietServices (bad : Bool) {p selects}
    (guard : ∀ e, selects e → DemandedNative e ∨ ∃ label, timedEvent e = some label ∧ DemandedTimed label) :
    Services (rankRun bad) p selects := by
  intro n recurrent
  obtain ⟨m, atLeast, e, next, selected, move, _⟩ := recurrent (max n 3) (Nat.le_max_left _ _)
  have cutoff : 3 ≤ m := Nat.le_trans (Nat.le_max_right _ _) atLeast
  have policy : (rankRun bad).policy m = rankPolicy bad := by simp [Runner.policy, rankRun]
  rw [policy] at move
  rcases m with _ | (_ | (_ | m)) <;> try omega
  rcases guard e selected with native | ⟨label, seen, timed⟩
  · exact (rankTailNoNative (bad := bad) (n := m) move native).elim
  · exact (rankTailNoTimed (bad := bad) (n := m) move seen timed).elim

private theorem rankQuietDutyService (bad : Bool) (duty : NativeDuties.Duty) (attempt : SessionId) :
    DutyService (rankRun bad) duty attempt := by
  intro n recurrent
  obtain ⟨m, atLeast, ⟨_, _, _, move, _⟩, _⟩ := recurrent (max n 3) (Nat.le_max_left _ _)
  have cutoff : 3 ≤ m := Nat.le_trans (Nat.le_max_right _ _) atLeast
  rcases m with _ | (_ | (_ | m)) <;> try omega
  obtain ⟨_, _, key, _, _, authorized, _, _, rfl, _⟩ := move.deliveryExactly
  have found := authorized.1
  change (NativeDuties.world (NativeDuties.deliver (rankTail m).fleet duty attempt)).daemon.architectAuthority key =
    some attempt at found
  rw [NativeDuties.deliver_current] at found
  cases found

private theorem rankQuietSenderService (bad : Bool) (p : Part) (action : SenderAction) :
    SenderService (rankRun bad) p action := by
  intro n recurrent
  obtain ⟨m, atLeast, next, move, _⟩ := recurrent (max n 3) (Nat.le_max_left _ _)
  have cutoff : 3 ≤ m := Nat.le_trans (Nat.le_max_right _ _) atLeast
  rcases m with _ | (_ | (_ | m)) <;> try omega
  cases move <;> try contradiction
  all_goals
    cases ‹RequestRef› <;>
      simp [RequestRecorded, rankRun, rankState, rankSnapshot, quietWorld] at *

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

private theorem rankTemporal (bad : Bool) : Temporal (rankRun bad) := by
  refine ⟨?_, ?_, ?_, rankClock bad, rankOperator bad⟩
  · refine ⟨?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_,
      fun id attempt => rankQuietDutyService bad (.work id) attempt,
      fun id attempt => rankQuietDutyService bad (.refusal id) attempt, ?_,
      fun key attempt => rankQuietDutyService bad (.parent key) attempt⟩
    · intro label handled
      exact rankQuietServices bad fun e seen => Or.inr ⟨label, seen, handlerDemand (Or.inl handled)⟩
    · intro key
      exact rankQuietServices bad fun e ⟨id, seen⟩ => Or.inr ⟨.start key id, seen, trivial⟩
    · intro id
      apply rankQuietServices bad
      rintro _ rfl
      exact Or.inl trivial
    · intro id
      apply rankQuietServices bad
      rintro _ rfl
      exact Or.inl trivial
    · intro req
      exact rankQuietSenderService bad _ _
    · intro id
      apply rankQuietServices bad
      rintro _ rfl
      exact Or.inl trivial
    · intro id since
      apply rankQuietServices bad
      rintro _ rfl
      exact Or.inl trivial
    · intro id
      apply rankQuietServices bad
      rintro _ rfl
      exact Or.inl trivial
    · intro owed attempt
      apply rankQuietServices bad
      rintro _ rfl
      exact Or.inl trivial
    · intro duty
      exact rankQuietServices bad fun e ⟨id, seen⟩ =>
        Or.inr ⟨.base (.work (.enqueue id duty)), seen, trivial⟩
  · refine ⟨?_, ?_, ?_, ?_, ?_, ?_, ?_⟩
    · intro label handled
      exact rankQuietServices bad fun e seen => Or.inr ⟨label, seen, handlerDemand (Or.inr handled)⟩
    · intro id
      exact rankQuietServices bad fun e seen =>
        Or.inr ⟨.base (.engine (.engine (.commitAsk id))), seen, trivial⟩
    · intro attempt sequence
      apply rankQuietServices bad
      rintro _ ⟨_, rfl⟩
      exact Or.inl trivial
    · intro attempt since
      apply rankQuietServices bad
      rintro _ ⟨_, rfl⟩
      exact Or.inl trivial
    · intro key outcome
      apply rankQuietServices bad
      rintro _ ⟨_, rfl⟩
      exact Or.inl trivial
    · intro key outcome
      apply rankQuietServices bad
      rintro _ rfl
      exact Or.inl trivial
    · intro issue
      apply rankQuietServices bad
      rintro _ rfl
      exact Or.inl trivial
  · refine ⟨?_, ?_, ?_, fun _ => ⟨rankQuietSenderService bad _ _, rankQuietSenderService bad _ _,
      rankQuietSenderService bad _ _⟩⟩
    · intro id
      apply rankQuietServices bad
      rintro _ rfl
      exact Or.inl trivial
    · intro id
      apply rankQuietServices bad
      rintro _ rfl
      exact Or.inl trivial
    · apply rankQuietServices bad
      rintro _ ⟨_, rfl⟩
      exact Or.inl trivial

/-- Both arms create the same issue and record the same controller proposal.
The original Dispatch owner commits the rank; only the mutant daemon does. -/
theorem foreignRankConfiguredCounterexample :
    ∃ (good : Runner Original) (bad : Runner { fleet := .writesForeignRank }) (input : InputTrace),
      Boots good ∧ Boots bad ∧ CausalInputs good input ∧ CausalInputs bad input ∧
      Temporal good ∧ Temporal bad ∧
      (∀ n, good.state n = bad.state n) ∧
      (∀ n < 2, good.owner n = bad.owner n ∧ good.event n = bad.event n ∧ good.senderEvent n = bad.senderEvent n) ∧
      (world (good.state 2)).controller.proposedRank 0 = some 1 ∧
      (world (good.state 2)).dispatch.rank 0 = none ∧
      good.owner 2 = .dispatch ∧ (world (good.state 3)).dispatch.rank 0 = some 1 ∧
      bad.owner 2 = .daemon ∧ (world (bad.state 3)).dispatch.rank 0 = some 1 ∧ ¬ singleOwnership bad := by
  refine ⟨rankRun false, rankRun true, rankInputs, rankBoot false, rankBoot true, rankCausal false, rankCausal true,
    rankTemporal false, rankTemporal true, fun _ => rfl, ?_,
    rfl, rfl, rfl, rfl, rfl, rfl, foreignRankBreaksOwnership (r := rankRun true) (n := 2) (issue := 0)
      (rank := 1) (by decide) (by decide) rfl⟩
  intro n before
  rcases n with _ | (_ | n) <;> first | exact ⟨rfl, rfl, rfl⟩ | omega

private theorem rankOnlyFault : SingleFault { fleet := .writesForeignRank } := by
  unfold SingleFault
  left
  refine ⟨by decide, ?_⟩
  intro property member
  simp only [List.mem_cons, List.not_mem_nil, or_false] at member
  rcases member with same | same | same | same | same | same | same <;>
    subst property <;> exact fun mismatch => mismatch rfl

/-- Uses the shared original ownership theorem, not a separate authority
assumption on either of the two runs in the control. -/
theorem foreignRankControlOfOwnership (ownership : R9Ownership) : r12_04_foreignFact := by
  unfold r12_04_foreignFact RankWriteControl ExactControl
  refine ⟨rankOnlyFault, ?_, rankRun false, rankRun true, rankInputs, rankInputs, 2, (0, 1),
    rankBoot false, rankBoot true, rankCausal false, rankCausal true, rfl, ?_, ?_, ?_, ?_,
    rankTemporal false, rankTemporal true, ⟨rfl, by decide⟩, ⟨rfl, by decide⟩,
    ⟨2, Nat.le_refl _, rfl, rfl⟩, ⟨by decide, rfl⟩, ?_, ?_⟩
  · exact fun r input boot causal _ => ownership r input boot causal trivial
  · exact ⟨rfl, rfl, fun _ _ => rfl, fun impossible => by cases impossible⟩
  · refine ⟨?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_⟩ <;> intros <;> rfl
  · exact fun _ _ => ⟨rfl, rfl⟩
  · intro n before
    rcases n with _ | (_ | n) <;> first | exact ⟨rfl, rfl, rfl⟩ | omega
  · exact ownership _ _ (rankBoot false) (rankCausal false) trivial
  · exact foreignRankBreaksOwnership (r := rankRun true) (n := 2) (issue := 0) (rank := 1)
      (by decide) (by decide) rfl

#print axioms foreignRankControlOfOwnership

#print axioms foreignRankConfiguredCounterexample

end Engine.V7.Contracts.Proofs.R12a

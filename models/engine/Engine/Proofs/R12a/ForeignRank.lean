import Engine.Proofs.R12a.CounterexampleEffects
import Engine.Proofs.R12a.TrainTail

namespace Engine.V7.Contracts.Proofs.R12a

open Engine.V6
open TimedFleet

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
    (stillNoWorkers : ∀ id, w'.daemon.attempts id = none)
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
  have neverReady (key : EscalationKey) : ¬ NativeChoice.ready t.fleet key := by
    rintro ⟨_, id, _, found⟩
    change w'.daemon.attempts id = some _ at found
    rw [stillNoWorkers] at found
    cases found
  have choice : s.native.choice.capture s.fleet t.fleet = t.native.choice := by
    change ({} : NativeChoice.State).capture s.fleet t.fleet = {}
    simp [NativeChoice.State.capture, neverReady]
  have native : s.native.captureFleet s.fleet e t.fleet = t.native := by
    have configured : s.native.limits.isSome = true := rfl
    have captured : (if (s.native.limits.isSome && NativeChoice.observesFleet e) then
        s.native.choice.capture s.fleet t.fleet else s.native.choice) = t.native.choice := by
      split
      · exact choice
      · rfl
    unfold RuleRunner.NativeState.captureFleet
    rw [captured]
    simp only [configured, ite_true, drain]
    have metered : NativeTiming.meters s.fleet s.native.spent t.fleet.now = t.native.spent := by
      funext id
      simp [NativeTiming.meters, s, t, rankSnapshot, noWorkers]
    cases label <;> simp [RuleRunner.NativeState.afterFleet, s, t, rankSnapshot, NativeDuties.State.captureFleet]
    all_goals first | exact metered | exact ⟨metered, rfl, rfl, rfl⟩
  let output : RuleRunner.State := { s with fleet := t.fleet, native := s.native.captureFleet s.fleet e t.fleet }
  have actual : RuleRunner.Step rules s p (.fleet e) output :=
    .fleet _ move (by intro _ missing; cases missing) rfl (by cases label <;> trivial)
      (Or.inr (by cases rules.parent <;> cases label <;> simp [TimedFleet.ParentCapacityControls.removedRule]))
      allowed permits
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

/-- A configured empty boot and the unmanaged root after Dispatch creates it.
The same prefix is suitable for native train controls that owe no slot. -/
def emptyConfigured : RuleRunner.State := rankState 0
def unmanagedCreated : RuleRunner.State := rankState 1

theorem configuredCreateUnmanaged (rules : Rules) :
    RuleRunner.Step rules emptyConfigured .dispatch (.fleet (.base (.engine (.engine (.create 0))))) unmanagedCreated :=
  rankMove .create
    (.native (.base _ _ _ _ (.engine _ _ _ _ (.engine _ _ _ _ (.create _ 0 none inertRow rfl rfl) rfl)
      trivial trivial) trivial trivial)) (fun _ => rfl) (fun _ => rfl) (fun _ _ missing => by cases missing)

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
  · exact configuredCreateUnmanaged _
  · exact rankMove .propose
      (.native (.base _ _ _ _ (.engine _ _ _ _ (.engine _ _ _ _ (.proposeRank _ 0 1) rfl)
        trivial trivial) trivial trivial)) (fun _ => rfl) (fun _ => rfl) (fun _ x found => ⟨x, found, rfl, rfl⟩)
  · cases bad
    · exact rankMove .commit
        (.native (.base _ _ _ _ (.engine _ _ _ _ (.engine _ _ _ _ (.commitRank _ 0 1 rfl) rfl)
          trivial trivial) trivial trivial)) (fun _ => rfl) (fun _ => rfl) (fun _ x found => ⟨x, found, rfl, rfl⟩)
    · exact rankMove .commit (.writesForeignRank _ 0 1 rfl rfl) (fun _ => rfl) (fun _ => rfl)
        (fun _ x found => ⟨x, found, rfl, rfl⟩)
  · exact rankMove .tick (.native (.tick _)) (fun _ => rfl) (fun _ => rfl)
      (fun _ x found => ⟨x, found, rfl, rfl⟩)

private def rankRun (bad : Bool) : Runner (rankPolicy bad) where
  state := rankState
  owner := rankOwner bad
  event := rankEvent
  sender _ := {}
  senderEvent _ := none
  valid n := by
    have empty : (rankState n).native.pendingInput = none := by rcases n with _ | (_ | (_ | n)) <;> rfl
    simp only [Nat.not_lt_zero, ite_false]
    refine ⟨rankStep bad n, rfl, ?_⟩
    unfold RuleRunner.NativeUrgency.permits
    cases bad <;> exact Or.inr (Or.inl (by simp [RuleRunner.Rules.allowsNormal, empty]))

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


private def rankFrame (n : Nat) : TrainTail.Frame :=
  { merge := (rankSnapshot (quietWorld true (some 1) (some 1)) n).merge
    limits := {}
    now := n
    release := 0
    issues := (quietWorld true (some 1) (some 1)).dispatch.issues
    unmanaged := by
      intro issue x found
      by_cases same : issue = 0
      · subst issue
        change some inertIssue = some x at found
        cases found
        rfl
      · simp [quietWorld, put, same] at found
    parents := (quietWorld true (some 1) (some 1)).dispatch.parents
    noParent := by intro issue; simp [quietWorld, put]
    rank := rankTable (some 1)
    proposedRank := rankTable (some 1)
    creationOrdinals := rankTable (some 0)
    nextCreationOrdinal := 1 }

private theorem rankFrames (bad : Bool) (n : Nat) (later : 3 ≤ n) :
    ∃ f : TrainTail.Frame, (rankRun bad).state n = f.state ∧ (rankRun bad).sender n = {} ∧ f.pendingRecord = none := by
  rw [← Nat.sub_add_cancel later]
  exact ⟨rankFrame (n - 3), rfl, rfl, rfl⟩

private theorem rankTemporal (bad : Bool) : Temporal (rankRun bad) := by
  cases bad
  · exact TrainTail.temporal (variant := .original) (r := rankRun false) (cut := 3)
      (rankFrames false) (rankClock false) (rankOperator false)
  · exact TrainTail.temporal (variant := .foreignRank) (r := rankRun true) (cut := 3)
      (rankFrames true) (rankClock true) (rankOperator true)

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

private theorem rankOnlyFault : SingleFault { fleet := .writesForeignRank } :=
  fleetOnlyFault .writesForeignRank (by decide)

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

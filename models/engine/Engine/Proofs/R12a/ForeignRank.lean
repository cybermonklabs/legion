import Engine.Proofs.R12a.CounterexampleEffects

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
    cases label <;> simp [RuleRunner.NativeState.afterFleet, s, t, rankSnapshot, NativeTiming.meters,
      noWorkers, NativeDuties.State.captureFleet]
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

/-- Both arms create the same issue and record the same controller proposal.
The original Dispatch owner commits the rank; only the mutant daemon does. -/
theorem foreignRankConfiguredCounterexample :
    ∃ (good : Runner Original) (bad : Runner { fleet := .writesForeignRank }),
      Boots good ∧ Boots bad ∧ (∀ n, good.state n = bad.state n) ∧
      (∀ n < 2, good.owner n = bad.owner n ∧ good.event n = bad.event n ∧ good.senderEvent n = bad.senderEvent n) ∧
      (world (good.state 2)).controller.proposedRank 0 = some 1 ∧
      (world (good.state 2)).dispatch.rank 0 = none ∧
      good.owner 2 = .dispatch ∧ (world (good.state 3)).dispatch.rank 0 = some 1 ∧
      bad.owner 2 = .daemon ∧ (world (bad.state 3)).dispatch.rank 0 = some 1 ∧ ¬ singleOwnership bad := by
  refine ⟨rankRun false, rankRun true, rankBoot false, rankBoot true, fun _ => rfl, ?_, rfl, rfl,
    rfl, rfl, rfl, rfl, foreignRankBreaksOwnership (r := rankRun true) (n := 2) (issue := 0)
      (rank := 1) (by decide) (by decide) rfl⟩
  intro n before
  rcases n with _ | (_ | n) <;> first | exact ⟨rfl, rfl, rfl⟩ | omega

#print axioms foreignRankConfiguredCounterexample

end Engine.V7.Contracts.Proofs.R12a

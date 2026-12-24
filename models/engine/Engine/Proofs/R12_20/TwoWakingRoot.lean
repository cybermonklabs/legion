import Engine.Proofs.R12b.ParentScript
import Engine.Proofs.R12b.EarlyAnswerHistory
import Engine.Proofs.R12b.RootShutdown

/-! Row 20 `twoWakingParents`, part 1: the other parent's history.

The configured root issue 0 holds the single slot, waits on a person, the
person answers, and the daemon wakes it while no child issue exists. The
root is then stopped and its slot released, which frees the only slot for
the later target parent. Every edge is an actual `RuleRunner.Step`, taken
identically under the original rules and under the overdue-child fault. -/

namespace Engine.V7.Proofs.R12_20.TwoWaking

open Engine.V6 Contracts TimedFleet FairContinuation
open Engine.V7.Contracts.Proofs.R12a2

noncomputable section

def merge : OpaqueMerge.State := OpaqueMerge.initial ⟨⟨0⟩, ⟨0⟩⟩ ⟨⟨0⟩, []⟩

/-- The two policies compared by this control. -/
abbrev rules (v : ParentCapacityControls.Variant) : Rules := { parent := v }

def rootKey : EscalationKey := ⟨0, 0⟩

def capture (s : RuleRunner.State) (e : TimedFleet.Event) (t : TimedFleet.State) : RuleRunner.State :=
  { s with fleet := t, native := s.native.captureFleet s.fleet e t }

def withWorld (s : RuleRunner.State) (w : World) : TimedFleet.State :=
  { s.fleet with fleet := { (fleet s) with engine := { (fleet s).engine with world := w } } }

def wakeLabel (i : IssueId) : TimedFleet.Event := .base (.engine (.engine (.wakePersonWait i)))

/-! ### Lifting original edges to either parent variant -/

theorem keepsOrdinary (v : ParentCapacityControls.Variant) (e : TimedFleet.Event)
    (ordinary : ¬ ParentCapacityControls.removedRule e)
    (notFailure : ¬ ParentCapacityControls.childFailureEnqueue e)
    (notRearm : ParentCapacityControls.Variant.dropsRefusedParentRearm.keeps e) :
    v.keeps e := by
  cases v
  · exact Or.inl rfl
  · exact Or.inr ordinary
  · exact notRearm
  · exact Or.inr notFailure

theorem liftFleet (v : ParentCapacityControls.Variant) {s t : RuleRunner.State} {p e}
    (move : RuleRunner.Step Original s p (.fleet e) t) (kept : v.keeps e) :
    RuleRunner.Step (rules v) s p (.fleet e) t := by
  cases move with
  | fleet native mode gap guard _ allow drain => exact .fleet _ native mode gap guard kept allow drain
  | admission observed mode gap guard _ allow drain => exact .admission _ observed mode gap guard kept allow drain
  | parent native mode gap guard allow drain =>
    cases native with
    | native actual _ => exact .parent _ (.native actual kept) mode gap guard allow drain
    | observed observed => exact .parent _ (.observed observed) mode gap guard allow drain
    | dropsOverdueChildDuty _ _ fault => cases fault
  | dropChildFailureDuty => cases (‹RuleRunner.ChildFailureDrop _ _ _ _ _›).fault

theorem liftEligibility (v : ParentCapacityControls.Variant)
    {s t : RuleRunner.State} {verdict : RuleRunner.EligibilityVerdict}
    (edge : RuleRunner.Step Original s .dispatch (.eligibility verdict) t) :
    RuleRunner.Step (rules v) s .dispatch (.eligibility verdict) t := by
  cases edge
  exact .eligibility _ _ (by assumption) (by assumption) (by assumption) (by assumption)
    (by assumption) (by assumption)

theorem liftReady (v : ParentCapacityControls.Variant)
    {s t : RuleRunner.State} {id : SessionId}
    (edge : RuleRunner.Step Original s .daemon (.acceptReady id) t) :
    RuleRunner.Step (rules v) s .daemon (.acceptReady id) t := by
  cases edge
  exact .acceptReady _ _ _ _ (by assumption) (by assumption) (by assumption) (by assumption)
    (by assumption) (by assumption) (by assumption) (by assumption)

theorem liftDuties (v : ParentCapacityControls.Variant) {s t : RuleRunner.State} {p}
    {ask owed : Nat} (edge : RuleRunner.Step Original s p (.duties (.answer ask owed)) t) :
    RuleRunner.Step (rules v) s p (.duties (.answer ask owed)) t := by
  cases edge
  exact .duties _ (by assumption) (by assumption) (by assumption)

theorem liftNative (v : ParentCapacityControls.Variant) {s : RuleRunner.State} {p e t}
    (move : TimedFleet.Step s.fleet p e t) (unattached : s.modeIssue = none) (ungapped : s.gap = none)
    (ordinary : v.keeps e) (notice : (rules v).permitsFleetEvent s e)
    (native : (rules v).permitsNativeFleet s e t) (drain : (rules v).permitsDrainFleet s e t) :
    RuleRunner.Step (rules v) s p (.fleet e) (capture s e t) :=
  .fleet _ (.native move) (by intro i h; rw [unattached] at h; cases h) ungapped notice ordinary native drain

/-! ### The other parent: root launch, answered wait, wake, stop and release -/

def rootWoken : RuleRunner.State :=
  R12b.wakeResult (R12b.EarlyAnswerTrace.registered merge) 0 false

def rootReleased : RuleRunner.State := R12b.RootShutdown.released rootWoken

theorem rootWakeEdge :
    RuleRunner.Step Original (R12b.EarlyAnswerTrace.registered merge) .daemon (.fleet (wakeLabel 0)) rootWoken ∧
    (world rootWoken).daemon.personWaits 0 = none ∧ (fleet rootWoken).hasAdmittedSlot rootKey := by
  obtain ⟨_, _, _, _, _, _, _, _, _, _, _, wait, answered, held⟩ :=
    R12b.EarlyAnswerTrace.authoredAnswerBeforeRegistration merge false
  have edges := R12b.answeredWaitWakeResults (R12b.EarlyAnswerTrace.registered merge) rootKey 2 wait answered held
    rfl rfl rfl ⟨_, rfl, rfl, rfl, rfl, rfl⟩
  exact ⟨edges.1, edges.2.2.1, edges.2.2.2.1⟩

theorem rootStopContext : R12b.RootShutdown.Context Original rootWoken := by
  constructor <;> first
    | rfl
    | exact (fun h => by cases h)
    | exact ⟨(by intro h; cases h), rfl, rfl, rfl, rfl⟩

theorem rootApplyStop (v : ParentCapacityControls.Variant) :
    RuleRunner.Step (rules v) (R12b.RootShutdown.buffered rootWoken) .daemon
      (.applyStop R12b.RootShutdown.receipt) (R12b.RootShutdown.retired rootWoken) := by
  have noGap : (R12b.RootShutdown.buffered rootWoken).gap = none := rfl
  have gap : (rules v).stopGap (R12b.RootShutdown.buffered rootWoken) = none := by
    simp [RuleRunner.Rules.stopGap, noGap]
  have view : (rules v).stopFromView (R12b.RootShutdown.buffered rootWoken) R12b.RootShutdown.receipt =
      R12b.RootShutdown.receipt := by
    simp [RuleRunner.Rules.stopFromView]
  have move := RuleRunner.Step.applyStop (rules := rules v) (R12b.RootShutdown.buffered rootWoken)
    R12b.RootShutdown.receipt rfl
  simpa only [R12b.RootShutdown.retired, view, gap, noGap] using move

def rootSample : Nat → RuleRunner.State
  | 0 => RuleRunner.grantLaunchState merge 0
  | 1 => RuleRunner.grantLaunchState merge 1
  | 2 => RuleRunner.grantLaunchState merge 2
  | 3 => RuleRunner.grantLaunchState merge 3
  | 4 => RuleRunner.grantLaunchState merge 4
  | 5 => RuleRunner.grantLaunchState merge 5
  | 6 => RuleRunner.grantLaunchState merge 6
  | 7 => R12b.ReplayTrace.configuredReady merge
  | 8 => R12b.EarlyAnswerTrace.sample merge 0
  | 9 => R12b.EarlyAnswerTrace.sample merge 1
  | 10 => R12b.EarlyAnswerTrace.sample merge 2
  | 11 => R12b.EarlyAnswerTrace.sample merge 3
  | 12 => R12b.EarlyAnswerTrace.sample merge 4
  | 13 => R12b.EarlyAnswerTrace.sample merge 5
  | 14 => rootWoken
  | 15 => R12b.RootShutdown.submitted rootWoken
  | 16 => R12b.RootShutdown.stopped rootWoken
  | 17 => R12b.RootShutdown.buffered rootWoken
  | 18 => R12b.RootShutdown.retired rootWoken
  | _ => rootReleased

def rootOwner : Nat → Part
  | 0 | 1 | 3 | 9 | 11 | 15 => .dispatch
  | 8 | 10 | 14 => .agent
  | _ => .daemon

def rootEvent : Nat → RuleRunner.Event
  | 0 => RuleRunner.grantLaunchEvent 0
  | 1 => RuleRunner.grantLaunchEvent 1
  | 2 => RuleRunner.grantLaunchEvent 2
  | 3 => RuleRunner.grantLaunchEvent 3
  | 4 => RuleRunner.grantLaunchEvent 4
  | 5 => RuleRunner.grantLaunchEvent 5
  | 6 => .ingress (.ready 3)
  | 7 => .acceptReady 3
  | 8 => .fleet R12b.EarlyAnswerTrace.authorEvent
  | 9 => .fleet R12b.EarlyAnswerTrace.commitEvent
  | 10 => .fleet R12b.EarlyAnswerTrace.declareEvent
  | 11 => .duties (.answer 2 4)
  | 12 => .fleet R12b.EarlyAnswerTrace.registerEvent
  | 13 => .fleet (wakeLabel 0)
  | 14 => .fleet R12b.RootShutdown.submit
  | 15 => .fleet R12b.RootShutdown.answer
  | 16 => .ingress (.stopFeed R12b.RootShutdown.receipt)
  | 17 => .applyStop R12b.RootShutdown.receipt
  | _ => .fleet R12b.RootShutdown.release

local macro "plainKept" : term =>
  `(keepsOrdinary _ _ (fun h => h) (fun h => h) (Or.inr trivial))

private theorem grantEdge (v : ParentCapacityControls.Variant) (n : Nat) (within : n < 6) :
    RuleRunner.Step (rules v) (RuleRunner.grantLaunchState merge n) (RuleRunner.grantLaunchOwner n)
      (RuleRunner.grantLaunchEvent n) (RuleRunner.grantLaunchState merge (n + 1)) := by
  have move := RuleRunner.grantLaunchStep merge n within
  rcases n with _ | _ | _ | _ | _ | _ | later
  · exact liftFleet v move plainKept
  · exact liftEligibility v move
  · exact liftFleet v move plainKept
  · exact liftFleet v move plainKept
  · exact liftFleet v move plainKept
  · exact liftFleet v move plainKept
  · omega

private theorem askEdge (v : ParentCapacityControls.Variant) (n : Nat) (within : n < 5) :
    RuleRunner.Step (rules v) (R12b.EarlyAnswerTrace.sample merge n) (R12b.EarlyAnswerTrace.owner n)
      (R12b.EarlyAnswerTrace.event n) (R12b.EarlyAnswerTrace.sample merge (n + 1)) := by
  have move := R12b.EarlyAnswerTrace.authoredAskStep merge false n within
  rcases n with _ | _ | _ | _ | _ | later
  · exact liftFleet v move plainKept
  · exact liftFleet v move plainKept
  · exact liftFleet v move plainKept
  · exact liftDuties v move
  · exact liftFleet v move plainKept
  · omega

theorem rootStep (v : ParentCapacityControls.Variant) (n : Nat) (within : n < 19) :
    RuleRunner.Step (rules v) (rootSample n) (rootOwner n) (rootEvent n) (rootSample (n + 1)) := by
  have ctx := rootStopContext
  rcases n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | later
  · exact grantEdge v 0 (by decide)
  · exact grantEdge v 1 (by decide)
  · exact grantEdge v 2 (by decide)
  · exact grantEdge v 3 (by decide)
  · exact grantEdge v 4 (by decide)
  · exact grantEdge v 5 (by decide)
  · exact .ingress _ (.ready 3) rfl
  · exact liftReady v (R12b.ReplayTrace.configuredArchitectStarts merge).2
  · exact askEdge v 0 (by decide)
  · exact askEdge v 1 (by decide)
  · exact askEdge v 2 (by decide)
  · exact askEdge v 3 (by decide)
  · exact askEdge v 4 (by decide)
  · exact liftFleet v rootWakeEdge.1 plainKept
  · exact liftFleet v (R12b.RootShutdown.submitStop ctx) plainKept
  · exact liftFleet v (R12b.RootShutdown.commitStop ctx) plainKept
  · exact .ingress _ (.stopFeed R12b.RootShutdown.receipt) rfl
  · exact rootApplyStop v
  · exact liftFleet v (R12b.RootShutdown.releasesObsoleteSlot ctx (List.mem_cons_self ..)) plainKept
  · omega

/-- The other parent's history as a prefix: launch, answered wait, wake at
sample 13 before any child exists, stop, and slot release. -/
def rootPrefix (v : ParentCapacityControls.Variant) : Prefix (rules v) 19 where
  state := rootSample
  sender _ := {}
  owner := rootOwner
  event := rootEvent
  senderEvent _ := none
  valid n within := by
    refine ⟨rootStep v n within, rfl, ?_⟩
    rcases n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | later <;>
      first
        | exact Or.inr (Or.inl trivial)
        | exact Or.inr (Or.inr ⟨.ready 3, rfl, Or.inl rfl⟩)
        | exact Or.inr (Or.inr ⟨_, rfl, rfl⟩)
        | omega

theorem rootPrefixEnds (v : ParentCapacityControls.Variant) :
    (rootPrefix v).state 19 = rootReleased ∧ (rootPrefix v).sender 19 = {} := ⟨rfl, rfl⟩

/-- The real wake of the other parent at sample 13: its registered wait is
present, the wake label is taken, the wait is cleared and its slot is held. -/
theorem rootWakeFacts :
    (world (rootSample 13)).daemon.personWaits 0 = some 2 ∧
    (world (rootSample 14)).daemon.personWaits 0 = none ∧
    (fleet (rootSample 14)).hasAdmittedSlot rootKey ∧
    (world (rootSample 13)).dispatch.issues 2 = none :=
  ⟨rfl, rootWakeEdge.2.1, rootWakeEdge.2.2, rfl⟩

#print axioms keepsOrdinary
#print axioms liftFleet
#print axioms liftEligibility
#print axioms liftReady
#print axioms liftDuties
#print axioms liftNative
#print axioms rootWakeEdge
#print axioms rootStopContext
#print axioms rootApplyStop
#print axioms rootStep
#print axioms rootPrefix
#print axioms rootPrefixEnds
#print axioms rootWakeFacts

end

end Engine.V7.Proofs.R12_20.TwoWaking

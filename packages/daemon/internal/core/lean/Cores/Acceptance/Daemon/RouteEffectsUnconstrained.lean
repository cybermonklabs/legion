import Cores.Daemon.WorkflowProofs
import Cores.Daemon.Faults.RouteOwnerOnly
import Cores.Daemon.Faults.RouteLater

/-!
# Acceptance defect: the routed statements constrain only two kinds of table effect

At the head under review, the six registered statements over the routed step (`WorkflowCreated`,
`WorkflowKept`, `WorkflowOwnerTold`, `WorkflowOutageHolds`, `WorkflowNoticeKept`,
`WorkflowNoticeCarried`) read the step's effects only for `refuse_open` and `owner_notice`:
`routed_effects_free` proved that a route whose states are `stepWorkflow`'s and whose effects keep
exactly `stepWorkflow`'s owner notices and add no `refuse_open` satisfies all six.

Two such routes:

- `ownerOnly` answers no table effect but the owner notice: no `ask_point` (so the runner never
  sends a point event and nobody is ever told), no `controller_notice`, no `outage_join`, no
  `outage_end`. `owner_only_loses_points` shows the planner's pass making the implementer's entry
  and asking for none of its three points, and the outage and controller points of the delivering
  obligation answering nothing.
- `laterRoute` is v-live-rule's fault (d) at the routed step: it asks for no outage point when an
  entry is made, and asks for it at the work point event, from that event's runner time
  (`at + P - r`). `later_route_asks_late` shows the request computed from a work point event 5 ms
  late.

Each claim that the strengthened statements no longer accept is restated as its negation:
`routed_effects_not_free`, `ownerOnly_rejected` (by `WorkflowCreated`'s point requests),
`laterRoute_rejected` (by `WorkflowCreated`) and `laterRoute_breaks_deadline` (by
`WorkflowDeadlineMet`, `Cores.Daemon.WorkflowRun`). Each route is the registered planted fault of
`Faults/RouteOwnerOnly.lean` and `Faults/RouteLater.lean` (`ownerOnly_eq`, `laterRoute_eq`). Since
the decision of 2026-12-15 the route opens no notice obligation, and `WorkflowNoNotice` stands where
`WorkflowNoticeKept` and `WorkflowNoticeCarried` stood in each conjunction below.
-/

namespace AcceptDaemon.RouteEffects

open Daemon Core Daemon.WorkflowWitness

/-- `R`'s states are `stepWorkflow`'s, its effects add no `refuse_open`, and its owner notices are
exactly `stepWorkflow`'s. -/
def SameButEffects (R : RouteFn) : Prop :=
  ∀ l s e, (R l s e).1 = (stepWorkflow l s e).1 ∧
    (∀ f ∈ (R l s e).2, f.part = partTable → f.table.kind ≠ "refuse_open") ∧
    (∀ f ∈ (R l s e).2, f.part = partTable → f.table.kind = "owner_notice" →
      f ∈ (stepWorkflow l s e).2) ∧
    (∀ f ∈ (stepWorkflow l s e).2, f.part = partTable → f.table.kind = "owner_notice" →
      f ∈ (R l s e).2)

/-! ## `ownerOnly`: no table effect but the owner notice -/

def keepOwner (f : WorkflowEffect) : Bool := f.part != partTable || f.table.kind == "owner_notice"

def ownerOnly (l : Limits) (s : WorkflowState) (e : WorkflowEvent) : WorkflowState × List WorkflowEffect :=
  ((stepWorkflow l s e).1, (stepWorkflow l s e).2.filter keepOwner)

theorem ownerOnly_same : SameButEffects ownerOnly := by
  intro l s e
  refine ⟨rfl, ?_, ?_, ?_⟩
  · intro f hf hp
    have hk := (List.mem_filter.mp hf).2
    simp only [keepOwner, hp, bne_self_eq_false, Bool.false_or, beq_iff_eq] at hk
    rw [hk]
    decide
  · intro f hf _ _
    exact (List.mem_filter.mp hf).1
  · intro f hf _ hk
    exact List.mem_filter.mpr ⟨hf, by simp [keepOwner, hk]⟩

theorem ownerOnly_eq : ownerOnly = Daemon.Faults.RouteOwnerOnly.ownerOnly := rfl

theorem ownerOnly_rejected :
    ¬ (WorkflowCreated ownerOnly ∧ WorkflowKept ownerOnly ∧ WorkflowOwnerTold ownerOnly ∧
      WorkflowOutageHolds ownerOnly ∧ WorkflowNoNotice ownerOnly) := by
  rintro ⟨h, -⟩
  rw [ownerOnly_eq] at h
  exact Daemon.Faults.RouteOwnerOnly.owner_only_breaks_workflow_obligation_created h

/-- The claim `routed_effects_free`, negated: keeping the copy's states and owner notices and adding
no `refuse_open` no longer satisfies the routed statements. -/
theorem routed_effects_not_free :
    ¬ ∀ R : RouteFn, SameButEffects R →
      WorkflowCreated R ∧ WorkflowKept R ∧ WorkflowOwnerTold R ∧ WorkflowOutageHolds R ∧
        WorkflowNoNotice R :=
  fun h => ownerOnly_rejected (h ownerOnly ownerOnly_same)

/-- The controller point event of the delivering obligation (deadline 3890100 minus s/2 + n + 3r). -/
def controllerDue : WorkflowEvent := workflowTableEvent (pointEvent 2000100 owedID pointController)

def tableKinds (fs : List WorkflowEffect) : List String :=
  (fs.filter (·.part == partTable)).map (·.table.kind)

theorem owner_only_loses_points :
    tableKinds (stepWorkflow defaultLimits opening passed).2 = ["ask_point", "ask_point", "ask_point"] ∧
    (ownerOnly defaultLimits opening passed).1.table.entries.length = 1 ∧
    tableKinds (ownerOnly defaultLimits opening passed).2 = [] ∧
    tableKinds (stepWorkflow defaultLimits delivering outageDue).2 = ["outage_join"] ∧
    tableKinds (ownerOnly defaultLimits delivering outageDue).2 = [] ∧
    tableKinds (stepWorkflow defaultLimits delivering controllerDue).2 = ["controller_notice"] ∧
    tableKinds (ownerOnly defaultLimits delivering controllerDue).2 = [] := by
  decide

/-! ## `laterRoute`: v-live-rule's fault (d) at the routed step -/

def isOutageAsk (f : WorkflowEffect) : Bool :=
  f.part == partTable && f.table.kind == "ask_point" && f.table.point == pointOutage

def lateAsk (l : Limits) (e : WorkflowEvent) (n : Int64) : WorkflowEffect :=
  ofTable { id := n, kind := "ask_point", ref := e.table.ref, point := pointOutage,
            at_ := e.table.at_ + l.budget - l.runner }

/-- Asks for no outage point when an entry is made; at a work point event that the table answers,
asks for the outage point from that event's runner time. -/
def laterRoute (l : Limits) (s : WorkflowState) (e : WorkflowEvent) : WorkflowState × List WorkflowEffect :=
  if e.part = partTable ∧ reachesWork s.table e.table = true then
    ((stepWorkflow l s e).1, (stepWorkflow l s e).2.filter (fun f => !isOutageAsk f) ++
      [lateAsk l e ((stepWorkflow l s e).1.table.lastEffect + 1)])
  else ((stepWorkflow l s e).1, (stepWorkflow l s e).2.filter (fun f => !isOutageAsk f))

theorem laterRoute_same : SameButEffects laterRoute := by
  intro l s e
  unfold laterRoute
  split
  · refine ⟨rfl, ?_, ?_, ?_⟩
    · intro f hf hp
      rcases List.mem_append.mp hf with hf | hf
      · exact (workflow_obligation_created l s e).1 f (List.mem_filter.mp hf).1 hp
      · rw [List.mem_singleton.mp hf]
        simp [lateAsk, ofTable]
    · intro f hf _ hk
      rcases List.mem_append.mp hf with hf | hf
      · exact (List.mem_filter.mp hf).1
      · rw [List.mem_singleton.mp hf] at hk
        simp [lateAsk, ofTable] at hk
    · intro f hf _ hk
      refine List.mem_append.mpr (Or.inl (List.mem_filter.mpr ⟨hf, ?_⟩))
      simp [isOutageAsk, hk]
  · refine ⟨rfl, ?_, ?_, ?_⟩
    · intro f hf hp
      exact (workflow_obligation_created l s e).1 f (List.mem_filter.mp hf).1 hp
    · intro f hf _ _
      exact (List.mem_filter.mp hf).1
    · intro f hf _ hk
      exact List.mem_filter.mpr ⟨hf, by simp [isOutageAsk, hk]⟩

theorem laterRoute_eq : laterRoute = Daemon.Faults.RouteLater.laterRoute := rfl

theorem laterRoute_rejected :
    ¬ (WorkflowCreated laterRoute ∧ WorkflowKept laterRoute ∧ WorkflowOwnerTold laterRoute ∧
      WorkflowOutageHolds laterRoute ∧ WorkflowNoNotice laterRoute) := by
  rintro ⟨h, -⟩
  rw [laterRoute_eq] at h
  exact Daemon.Faults.RouteLater.later_route_breaks_workflow_obligation_created h

/-- v-live-rule's fault (d) now refutes the composed step's `deadline_met`. -/
theorem laterRoute_breaks_deadline : ¬ WorkflowDeadlineMet laterRoute := by
  rw [laterRoute_eq]
  exact Daemon.Faults.RouteLater.later_route_breaks_workflow_deadline_met

/-- The delivering obligation has its work point at 120100 and its deadline at 3890100. Its work
point event comes 5 ms late; `laterRoute` then asks for the outage point at 3880105, so its event
at r after that, 3890105, is past the deadline. -/
def lateWork : WorkflowEvent := workflowTableEvent (pointEvent 120105 owedID pointWork)

theorem later_route_asks_late :
    (find? owedID delivering.table.entries).map (·.deadline) = some 3890100 ∧
    ((laterRoute defaultLimits delivering lateWork).2.filter isOutageAsk).map (·.table.at_) =
      [3880105] ∧
    (3880105 : Int64) + defaultLimits.runner > 3890100 ∧
    ((laterRoute defaultLimits opening passed).2.filter isOutageAsk) = [] ∧
    ((stepWorkflow defaultLimits opening passed).2.filter isOutageAsk).length = 1 := by
  decide

/--
info: 'AcceptDaemon.RouteEffects.routed_effects_not_free' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms routed_effects_not_free
/--
info: 'AcceptDaemon.RouteEffects.ownerOnly_rejected' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms ownerOnly_rejected
/--
info: 'AcceptDaemon.RouteEffects.owner_only_loses_points' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms owner_only_loses_points
/--
info: 'AcceptDaemon.RouteEffects.laterRoute_rejected' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms laterRoute_rejected
/--
info: 'AcceptDaemon.RouteEffects.laterRoute_breaks_deadline' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms laterRoute_breaks_deadline
/--
info: 'AcceptDaemon.RouteEffects.later_route_asks_late' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms later_route_asks_late
/--
info: 'AcceptDaemon.RouteEffects.ownerOnly_same' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms ownerOnly_same
/--
info: 'AcceptDaemon.RouteEffects.ownerOnly_eq' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms ownerOnly_eq
/--
info: 'AcceptDaemon.RouteEffects.laterRoute_same' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms laterRoute_same
/--
info: 'AcceptDaemon.RouteEffects.laterRoute_eq' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms laterRoute_eq

end AcceptDaemon.RouteEffects

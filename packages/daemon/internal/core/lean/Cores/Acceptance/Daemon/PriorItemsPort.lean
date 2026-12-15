import Cores.Daemon.WorkflowProofs
import Cores.Daemon.TableWitnesses
import Cores.Daemon.Faults.WorkflowDropsOpen
import Cores.Daemon.Faults.WorkflowSkipsOutage

/-!
# Acceptance: the earlier acceptance's B5, B6 and C2 against the current statements

The earlier acceptance (`infra-6532/accept-workflow` 16c6d286, `Cores/Acceptance/RouteDropsOpen.lean`
and `RouteSkipsOutage.lean`) proved that `selectiveDrop` satisfied `WorkflowCreated` (B5) and that
`skipOutage` satisfied every routed statement (B6). Both definitions are copied here word for word.

- B5, CLOSED: `selectiveDrop_rejected` proves `¬ WorkflowCreated selectiveDrop`, the old lemma
  `selectiveDrop_satisfies_created` negated, through `WorkflowCreated`'s fourth clause.
- B6, CLOSED for `skipOutage`: `skipOutage_rejected` proves `¬ WorkflowOutageHolds skipOutage`.
  B6's wider point, that the routed step has no `deadline_met`, stays open: see
  `RouteEffectsUnconstrained.lean` and `RouteStateFaults.lean`.
- C2, OPEN: `deadline_met` encodes the runner allowance as "the outage point event comes within r
  of the time asked". For an entry whose outage point is within r of the largest `Int64`, the asked
  time plus r wraps, the hypothesis holds for no event, and `deadline_met` says nothing of that
  entry (`wrapped_outage_hypothesis_empty`). The copy still joins it (`wrapped_entry_joins`), and
  `Cores/Daemon/README.md:82` still says `deadline_met` "holds when they wrap".
-/

namespace AcceptDaemon.PriorItems

open Daemon Core

/-! ## B5 -/

def dropEntries (l : Limits) (s : WorkflowState) (e : WorkflowEvent) : WorkflowState × List WorkflowEffect :=
  let r := stepWorkflow l s e
  ({ r.1 with table := { r.1.table with entries := [] } }, r.2)

def selectiveDrop (l : Limits) (s : WorkflowState) (e : WorkflowEvent) : WorkflowState × List WorkflowEffect :=
  if e.issue = "DROP" ∧ s.table.entries = [] then dropEntries l s e else stepWorkflow l s e

theorem selectiveDrop_eq : selectiveDrop = Daemon.Faults.stepDropsOpen := rfl

theorem selectiveDrop_rejected : ¬ WorkflowCreated selectiveDrop := by
  rw [selectiveDrop_eq]
  exact Daemon.Faults.drops_open_breaks_workflow_obligation_created

/-! ## B6 -/

def isOutagePoint (e : WorkflowEvent) : Prop :=
  e.part = partTable ∧ e.table.kind = "point" ∧ e.table.point = pointOutage

instance (e : WorkflowEvent) : Decidable (isOutagePoint e) := by unfold isOutagePoint; infer_instance

def skipOutage (l : Limits) (s : WorkflowState) (e : WorkflowEvent) : WorkflowState × List WorkflowEffect :=
  if isOutagePoint e then (s, []) else stepWorkflow l s e

theorem skipOutage_eq : skipOutage = Daemon.Faults.stepSkipsOutage := rfl

theorem skipOutage_rejected : ¬ WorkflowOutageHolds skipOutage := by
  rw [skipOutage_eq]
  exact Daemon.Faults.skips_outage_breaks_workflow_outage_item_holds

/-! ## C2 -/

open Daemon.Witness in
/-- A deliver obligation whose worker-named `until` puts its deadline past the largest `Int64`. -/
def nearMax : List TableEvent :=
  [openEvent 1000 ⟨task.kind, task.subject, task.episode, architect, DeliverBound, 9223372036851010807⟩]

open Daemon.Witness in
def wrappedAsk : TableEffect :=
  { id := 3, kind := "ask_point", ref := task, point := pointOutage, at_ := 9223372036854770807 }

open Daemon.Witness in
theorem wrapped_outage_asked :
    wrappedAsk ∈ effectsAt stepTable defaultLimits nearMax 0 ∧
    (find? task (stateAt stepTable defaultLimits nearMax 1).entries).map (·.deadline) =
      some (-9223372036854770809) ∧
    wrappedAsk.at_ + defaultLimits.runner < wrappedAsk.at_ := by
  decide

/-- No runner time lies between the asked outage point and that point plus r. -/
theorem wrapped_outage_hypothesis_empty :
    ∀ t : Time, ¬ (wrappedAsk.at_ ≤ t ∧ t ≤ wrappedAsk.at_ + defaultLimits.runner) := by
  rintro t ⟨h1, h2⟩
  exact Int64.lt_irrefl (Int64.lt_of_le_of_lt h1 (Int64.lt_of_le_of_lt h2 wrapped_outage_asked.2.2))

open Daemon.Witness in
/-- The copy joins that entry to an outage item at its outage point event, which `deadline_met` no
longer covers. -/
theorem wrapped_entry_joins :
    (find? task (runOf stepTable defaultLimits Table.empty
      (nearMax ++ [pointEvent 9223372036854770807 task pointOutage])).entries).map (·.outage) =
      some 1 := by
  decide

/--
info: 'AcceptDaemon.PriorItems.selectiveDrop_rejected' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms selectiveDrop_rejected
/--
info: 'AcceptDaemon.PriorItems.skipOutage_rejected' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms skipOutage_rejected
/-- info: 'AcceptDaemon.PriorItems.wrapped_outage_asked' depends on axioms: [propext] -/
#guard_msgs in #print axioms wrapped_outage_asked
/-- info: 'AcceptDaemon.PriorItems.wrapped_outage_hypothesis_empty' depends on axioms: [propext] -/
#guard_msgs in #print axioms wrapped_outage_hypothesis_empty
/-- info: 'AcceptDaemon.PriorItems.wrapped_entry_joins' depends on axioms: [propext] -/
#guard_msgs in #print axioms wrapped_entry_joins

end AcceptDaemon.PriorItems

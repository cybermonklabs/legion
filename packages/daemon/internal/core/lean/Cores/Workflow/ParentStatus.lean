namespace Workflow

set_option warningAsError true

inductive ParentStatusDecision where
  | execution
  | wait_for_child
  | wait_for_checks
  | write_done
  | no_write
  deriving DecidableEq

def ParentStatusDecision.wireName : ParentStatusDecision → String
  | .execution => "execution"
  | .wait_for_child => "wait_for_child"
  | .wait_for_checks => "wait_for_checks"
  | .write_done => "write_done"
  | .no_write => "no_write"

/-- The exact copy of `DecideParentStatus`. An unknown graph cannot establish completion. -/
def decideParentStatus (ownTasksOpen graphKnown descendantsOpen checksPass alreadyDone : Bool) :
    ParentStatusDecision :=
  if alreadyDone then .no_write
  else if ownTasksOpen then .execution
  else if !graphKnown then .no_write
  else if descendantsOpen then .wait_for_child
  else if !checksPass then .wait_for_checks
  else .write_done

/-- The direct child is open, or its Dispatch subtree holds more issues than are done. -/
def incompleteSubtree (childDone : Bool) (subtreeDone subtreeTotal : Int) : Bool :=
  !childDone || decide (subtreeDone < subtreeTotal)

theorem incomplete_subtree_iff (childDone : Bool) (subtreeDone subtreeTotal : Int) :
    incompleteSubtree childDone subtreeDone subtreeTotal = true ↔
      childDone = false ∨ subtreeDone < subtreeTotal := by
  cases childDone with
  | false => exact ⟨fun _ => .inl rfl, fun _ => rfl⟩
  | true =>
    change decide (subtreeDone < subtreeTotal) = true ↔ true = false ∨ subtreeDone < subtreeTotal
    exact ⟨fun h => .inr (of_decide_eq_true h),
      fun h => h.elim (fun closed => Bool.noConfusion closed) decide_eq_true⟩

/-- Each result has exactly the listed conditions, including when earlier decisions take priority. -/
theorem parent_status_order (own graph descendants checks done : Bool) :
    let decision := decideParentStatus own graph descendants checks done
    (decision = .no_write ↔ done = true ∨ (own = false ∧ graph = false)) ∧
    (decision = .execution ↔ done = false ∧ own = true) ∧
    (decision = .wait_for_child ↔ done = false ∧ own = false ∧ graph = true ∧ descendants = true) ∧
    (decision = .wait_for_checks ↔
      done = false ∧ own = false ∧ graph = true ∧ descendants = false ∧ checks = false) ∧
    (decision = .write_done ↔
      done = false ∧ own = false ∧ graph = true ∧ descendants = false ∧ checks = true) := by
  cases own <;> cases graph <;> cases descendants <;> cases checks <;> cases done <;> decide

theorem parent_status_write_done (own graph descendants checks done : Bool) :
    decideParentStatus own graph descendants checks done = .write_done ↔
      done = false ∧ own = false ∧ graph = true ∧ descendants = false ∧ checks = true :=
  (parent_status_order own graph descendants checks done).2.2.2.2

/-- The parent's own work may still run without a graph, but it cannot write done. -/
theorem parent_status_unknown_never_done (own descendants checks done : Bool) :
    decideParentStatus own false descendants checks done ≠ .write_done := by
  intro h
  have known := ((parent_status_write_done own false descendants checks done).mp h).2.2.1
  exact Bool.noConfusion known

theorem parent_status_unknown_without_work (descendants checks done : Bool) :
    decideParentStatus false false descendants checks done = .no_write := by
  cases done <;> rfl

theorem parent_status_already_done (own graph descendants checks : Bool) :
    decideParentStatus own graph descendants checks true = .no_write := rfl

namespace ParentStatusFaults

def ignoresIncompleteSubtree (childDone : Bool) (_subtreeDone _subtreeTotal : Int) : Bool :=
  !childDone

theorem ignores_incomplete_subtree_refutes :
    ¬ ∀ childDone subtreeDone subtreeTotal,
      ignoresIncompleteSubtree childDone subtreeDone subtreeTotal = true ↔
        childDone = false ∨ subtreeDone < subtreeTotal := by
  intro rule
  exact Bool.noConfusion ((rule true 1 2).mpr (.inr (by decide)))

/-- Ignore an open descendant only when it would stop the write. -/
def doneWithOpenDescendant (own graph descendants checks done : Bool) : ParentStatusDecision :=
  decideParentStatus own graph (descendants && !checks) checks done

/-- Treat an unread graph as known when the other completion conditions would let it write. -/
def doneWithUnknownGraph (own graph descendants checks done : Bool) : ParentStatusDecision :=
  decideParentStatus own (graph || (!descendants && checks)) descendants checks done

theorem open_descendant_refutes :
    ¬ ∀ own graph descendants checks done,
      doneWithOpenDescendant own graph descendants checks done = .write_done → descendants = false := by
  intro rule
  exact Bool.noConfusion (rule false true true true false rfl)

theorem unknown_graph_refutes :
    ¬ ∀ own descendants checks done,
      doneWithUnknownGraph own false descendants checks done ≠ .write_done := by
  intro rule
  exact rule false false true false rfl

end ParentStatusFaults

/-- info: 'Workflow.parent_status_order' does not depend on any axioms -/
#guard_msgs in #print axioms parent_status_order
/-- info: 'Workflow.parent_status_write_done' does not depend on any axioms -/
#guard_msgs in #print axioms parent_status_write_done
/-- info: 'Workflow.parent_status_unknown_never_done' does not depend on any axioms -/
#guard_msgs in #print axioms parent_status_unknown_never_done
/-- info: 'Workflow.parent_status_unknown_without_work' does not depend on any axioms -/
#guard_msgs in #print axioms parent_status_unknown_without_work
/-- info: 'Workflow.parent_status_already_done' does not depend on any axioms -/
#guard_msgs in #print axioms parent_status_already_done
/-- info: 'Workflow.ParentStatusFaults.open_descendant_refutes' does not depend on any axioms -/
#guard_msgs in #print axioms ParentStatusFaults.open_descendant_refutes
/-- info: 'Workflow.ParentStatusFaults.unknown_graph_refutes' does not depend on any axioms -/
#guard_msgs in #print axioms ParentStatusFaults.unknown_graph_refutes
/-- info: 'Workflow.incomplete_subtree_iff' does not depend on any axioms -/
#guard_msgs in #print axioms incomplete_subtree_iff
/-- info: 'Workflow.ParentStatusFaults.ignores_incomplete_subtree_refutes' does not depend on any axioms -/
#guard_msgs in #print axioms ParentStatusFaults.ignores_incomplete_subtree_refutes

end Workflow

import Cores.Workflow.ProgressMemberWaits

/-!
# Planted faults: case 4 with a branch's record missing (INFRA-6532 PR-9)

Each mutant leaves a member owed its return in a tree that waits with no record of the five
(`MemberWaits.MemberWaitWith`), so case 4 refutes it (`refutes_*`); the record's own rule places the same root in its
branch (`control_*`, and `MemberWaits.member_waits_on_record` for every root).
- `lineDropsCleaned`, in line with no queue entry: the line drops a root whose tree's cleanup started, so the root
  waits in no line.
- `lineDropsNextChange`, stopped with no stopper: the line drops a root on its next change, which no person stopped.
- `asksWithoutAsk`, gated with no open ask: a root at awaiting_person reads as waiting on a person with no recorded ask.
- `lineDropsDone`, the merge read with no read: the line drops a root at done as if its request waited for its merge
  read, with no merge_read row standing.
- `lineDropsUnrecordedAuthority`, the operator's hold with no hold: the line drops a root whose tree has no lifecycle
  row, as if another authority held it, with no row naming that authority.
-/

namespace Workflow.Faults.ProgressMemberWaitsUnrecorded

open Workflow.MemberWaits

/-- A re-admitted root whose members are owed: handed over, todo, admitted, rooting its own tree with a member, no ask,
no merge read, its tree's cleanup started under the workflow, so its tree waits. -/
def owedRoot : RootRecord :=
  { found := true, key := "LEGION-300", tree := "LEGION-300", lingers := false, handedOver := true, status := "todo",
    phase := "admitted", awaitingAsk := "", mergeReadWaits := false, membersOwed := true, nextChange := 0,
    generation := 2, handedOverFrom := "", authority := "workflow", cleanupStarted := true, cleanupConfirmed := false,
    gateEverOpened := false, hasMember := true }

/-- The root on its next change (`record.OnNextChange`). -/
def onChange : RootRecord := { owedRoot with nextChange := 2 }

/-- The root at awaiting_person with no recorded ask. -/
def askless : RootRecord := { owedRoot with phase := "awaiting_person" }

/-- The root at done. -/
def atDone : RootRecord := { owedRoot with phase := "done" }

/-- The root whose tree has no lifecycle row. -/
def rowless : RootRecord := { owedRoot with authority := "", cleanupStarted := false }

/-- In line with no queue entry: the line drops a root whose tree's cleanup started. -/
def lineDropsCleaned (r : RootRecord) : Bool := queuedRoot r && openUnderWorkflow r

/-- Stopped with no stopper: the line drops a root on its next change. -/
def lineDropsNextChange (r : RootRecord) : Bool := queuedRoot r && !onNextChange r

/-- Gated with no open ask: the phase awaiting_person alone reads as a person's answer to wait on. -/
def asksWithoutAsk (r : RootRecord) : Bool := r.phase == "awaiting_person"

/-- The merge read with no read: the line drops a root at done. -/
def lineDropsDone (r : RootRecord) : Bool := queuedRoot r && r.phase != "done"

/-- The operator's hold with no hold: the line drops a root whose tree has no lifecycle row. -/
def lineDropsUnrecordedAuthority (r : RootRecord) : Bool := queuedRoot r && r.authority != ""

theorem refutes_inLine : ¬ CaseFourWith lineDropsCleaned awaitingPerson := by
  intro h
  have := h owedRoot (by unfold OwedRootsMemberWith; decide) rfl rfl (by decide)
  revert this; unfold MemberWaitWith; decide

theorem refutes_stopped : ¬ CaseFourWith lineDropsNextChange awaitingPerson := by
  intro h
  have := h onChange (by unfold OwedRootsMemberWith; decide) rfl rfl (by decide)
  revert this; unfold MemberWaitWith; decide

theorem refutes_gated : ¬ CaseFourWith queuedRoot asksWithoutAsk := by
  intro h
  have := h askless (by unfold OwedRootsMemberWith; decide) rfl rfl (by decide)
  revert this; unfold MemberWaitWith; decide

theorem refutes_mergeRead : ¬ CaseFourWith lineDropsDone awaitingPerson := by
  intro h
  have := h atDone (by unfold OwedRootsMemberWith; decide) rfl rfl (by decide)
  revert this; unfold MemberWaitWith; decide

theorem refutes_operatorHold : ¬ CaseFourWith lineDropsUnrecordedAuthority awaitingPerson := by
  intro h
  have := h rowless (by unfold OwedRootsMemberWith; decide) rfl rfl (by decide)
  revert this; unfold MemberWaitWith; decide

/-- The record's own rule: the root with its cleanup started waits in the line. -/
theorem control_inLine : treeWaitsRuled owedRoot = true ∧ MemberWaitWith queuedRoot owedRoot := by
  unfold MemberWaitWith; decide

/-- The record's own rule: the root on its next change waits in the line. -/
theorem control_stopped : treeWaitsRuled onChange = true ∧ MemberWaitWith queuedRoot onChange := by
  unfold MemberWaitWith; decide

/-- The record's own rule: a root at awaiting_person with no ask breaks the loader's contract, which a root waiting on a
person's answer meets with the ask it records. -/
theorem control_gated : ¬ OwedRootsMemberWith awaitingPerson askless ∧
    MemberWaitWith queuedRoot { askless with awaitingAsk := "ask-1" } := by
  unfold OwedRootsMemberWith MemberWaitWith; decide

/-- The record's own rule: the root at done with no merge read stands in the line. -/
theorem control_mergeRead : treeWaitsRuled atDone = true ∧ MemberWaitWith queuedRoot atDone := by
  unfold MemberWaitWith; decide

/-- The record's own rule: the root whose tree has no lifecycle row waits in the line. -/
theorem control_operatorHold : treeWaitsRuled rowless = true ∧ MemberWaitWith queuedRoot rowless := by
  unfold MemberWaitWith; decide

end Workflow.Faults.ProgressMemberWaitsUnrecorded

/-- info: 'Workflow.Faults.ProgressMemberWaitsUnrecorded.refutes_inLine' does not depend on any axioms -/
#guard_msgs in #print axioms Workflow.Faults.ProgressMemberWaitsUnrecorded.refutes_inLine

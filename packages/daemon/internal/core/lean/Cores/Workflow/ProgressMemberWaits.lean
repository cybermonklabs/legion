/-!
# Guarantee 1, case 4: a re-admitted root's members wait on a recorded next move (INFRA-6532 PR-9)

A re-admission owes each member of its tree its return (`record.Issue.MembersOwed`, `admit/admit.go:2404`) and
starts none of them: the start comes when the tree runs, at the promotion that opens it or at the pass that finds
it running, through admission's slots (LEGION, 2026-12-19 21:48:37Z; `admit/readmitted_members_test.go`). The core
reads one bit of a member's tree, `State.treeWaits` (`workflow.Engine.TreeWaits`, `workflow/core_doors.go:155-169`):
the record holds no root, or the root does not linger and `record.TreeRunning` is false. This module is that rule
over the facts of the root it reads (`RootRecord`): `record.TreeRunning`, `record.TreeRuns`, `record.QueuedRoot` and
`ran` (`record/project.go:2166-2321`), with `Issue.AwaitingPerson` (`record/record_holds.go:459`),
`Issue.CarriesRun` (`record/record.go:714-716`), `record.OnNextChange` (`record/project.go:172-174`) and the
lifecycle's `OpenUnderWorkflow` and `HeldByOperator` (`treelifecycle/lifecycle.go:147-158`).

`member_waits_on_record` states case 4 as the owner decided it (LEGION, 2026-12-20 04:05:04Z): a member owed its
return whose tree waits stands in exactly one of five recorded states, each with a next move already decided:
1. in admission's line for room (`inLine`): the owner's wait 4, 'the next issue in line, waiting for room to run',
   2 hours, on the controller's hourly list (dispatch://INFRA-3570/ask/d5dc55fd-17f2-4dea-82fb-7a42afd35a1e);
2. stopped by a person (`stopped`: the label off, or a status other than todo): the person's resume;
3. gated on a person's answer (`gated`, `Issue.AwaitingPerson`: the design gate's open ask): that answer;
4. waiting for its merge read (`mergeRead`, `Issue.MergeReadWaits`): the read's answer starts the change
   (`admit/merged_new_work.go:274-285`), and after its third failed attempt `MergeUnread` tells the controller and a
   person confirms (`workflow/merge_read.go:671-707`);
5. the operator's hold (`operatorHold`, `Lifecycle.HeldByOperator`): the operator's close
   (`api/operator.go:630`, `store/tree_lifecycle.go:236-256`), stated like the stop.
A request waits for its merge read only on a root at done (`workflow.Engine.RouteRequest`, `waitForRead`,
`workflow/merge_read.go:144-151, 184, 228-242`). Every write that puts a root at done goes through the leave, which
arms its linger (`beginLinger`, `workflow/linger.go:184-189`) or keeps an armed one (`:148-170`): every transition
into done (`workflow/engine_transition.go:347-348`), the root architect's close, the close on its checks, a person's
status and admission's leave; the take of a merge in a lingering tree finds the linger armed
(`workflow/pullrequest.go:1565-1615`); no other write of the issue's standing can put it at done, since the record
reads a plan's task that merges as its one task that no task needs, from the stored needs alone
(`record.StoredPlan.MergingTask`, `record/plan.go:568-585`), so only that task's merge closes the issue. That holds
for a loaded plan with exactly one task that no task needs. Plan validation checks it at intake only
(`plan/validate.go:831-835`, `api/plan.go:212`), so it is a premise: every loaded plan of an issue not at done has one
sink, pending t-one-sink (INFRA-6532's plan: the loader refuses such a plan on load, on boot and after `CarryPlan`).
Only a re-admission or a next change clears the linger (`admit/admit.go:2360`, `admit/merged_new_work.go:110`). So
such a root lingers, and `TreeWaits` reads its tree as the linger's, no wait: the
member stands in the linger hold, whose next move is the linger's end (`NextMove.startReady`'s M9; `NoHolds`' first
hold), as `TestReadmittedMembersOfAClosedRootWhoseRequestWaitsForItsMergeReadComeBackAfterTheRead`
(`admit/readmitted_member_waits_test.go`) shows in both lifecycle cases. The merge read is a waiting tree's branch on
the one leave that arms no linger, a root whose tree the operator holds (`leaveUnderOperator`,
`workflow/linger.go:178-183`), whose tree waits on its lifecycle.

Three other ways a tree can wait leave no owed member, so the statement excludes them by its contract
(`OwedRootsMember`), each backed:
- the record holds no root: `OweMembers` writes the root's own row (`record/store_issue_writes.go:320-321`), the
  members owed are those the root's re-admission walks, and no code deletes an issue row;
- the root is no longer its tree's root: an adoption moves every issue of the adopted root's tree into the adopting
  tree (`workflow/adopt.go:341-350, 386-426`), each member's tree then naming that tree's root;
- the root carries a run of its own (held, at work) in a tree that is not open: a re-admission other than a carried
  orphan's stands at admitted (`admit/admit.go:2322-2330`), a carried orphan moves alone into the tree it roots
  (`admit/merged_new_work.go:145-165`, `admit/admit.go:2310`; `TestACarriedOrphanHeldAtItsHandOverRootsATreeWithNoMemberToOwe`),
  and a tree architect's failed claim holds no phase (`workflow/hold_test.go`,
  `TestATreeArchitectsFailedClaimIsNoticedAndHoldsNoPhase`).
The member's tree-wait write is pending t-g1-ta (`EngineWrite.unlisted`).
-/

namespace Workflow
namespace MemberWaits

/-- What `workflow.Engine.TreeWaits` reads of a member's tree root: whether the record holds it, the root's own record
(`record.Issue`), its tree's lifecycle row (`treelifecycle.Lifecycle`; `authority` is "" where the tree has no row)
and whether its design gate ever opened at every step the deployment gates (`record.TreeGate.EverOpened`); and
whether the record holds an issue of the root's tree other than the root (`record.Store.TreeIssues`), a member. -/
structure RootRecord where
  found : Bool
  key : String
  tree : String
  lingers : Bool
  handedOver : Bool
  status : String
  phase : String
  /-- The ask of `Issue.Awaiting`, "" where the root waits on no person's answer. -/
  awaitingAsk : String
  mergeReadWaits : Bool
  membersOwed : Bool
  nextChange : Nat
  generation : Nat
  handedOverFrom : String
  authority : String
  cleanupStarted : Bool
  cleanupConfirmed : Bool
  gateEverOpened : Bool
  hasMember : Bool
  deriving Repr, DecidableEq, Inhabited

/-- `claim.IsTreeRoot(root.Key, root.Tree)`. -/
def isTreeRoot (r : RootRecord) : Bool := r.key == r.tree

/-- `Issue.AwaitingPerson`: the phase awaiting_person with a recorded ask. -/
def awaitingPerson (r : RootRecord) : Bool := r.phase == "awaiting_person" && r.awaitingAsk != ""

/-- `Issue.CarriesRun`: a phase that is neither admitted nor done. -/
def carriesRun (r : RootRecord) : Bool := r.phase != "" && r.phase != "admitted" && r.phase != "done"

/-- `Lifecycle.OpenUnderWorkflow`. -/
def openUnderWorkflow (r : RootRecord) : Bool := r.authority == "workflow" && !r.cleanupStarted

/-- `Lifecycle.HeldByOperator`. -/
def heldByOperator (r : RootRecord) : Bool := r.authority == "operator" && !r.cleanupConfirmed

/-- `record.OnNextChange`. -/
def onNextChange (r : RootRecord) : Bool := r.nextChange != 0 && r.nextChange == r.generation

/-- `record`'s `ran`. -/
def ran (r : RootRecord) : Bool :=
  r.handedOverFrom == "" &&
    (carriesRun r || (r.gateEverOpened && !(r.membersOwed && (!openUnderWorkflow r || onNextChange r))))

/-- `record.QueuedRoot`. -/
def queuedRoot (r : RootRecord) : Bool :=
  r.handedOver && isTreeRoot r && !r.mergeReadWaits && !ran r && !awaitingPerson r && r.status == "todo"

/-- `record.TreeRuns`. -/
def treeRuns (r : RootRecord) : Bool := openUnderWorkflow r && !r.lingers && !queuedRoot r

/-- `record.TreeRunning`. -/
def treeRunning (r : RootRecord) : Bool := isTreeRoot r && !r.lingers && treeRuns r

/-- `workflow.Engine.TreeWaits`: the record holds no root, or the root does not linger and its tree does not run. -/
def treeWaits (r : RootRecord) : Bool := !r.found || (!r.lingers && !treeRunning r)

/-- The record rule's cases for a root whose members are owed and whose tree waits: the root is a queued root, or it is
set aside by its label or its status, or it waits on a person's answer, or its request waits for its merge read, or it
carries a run of its own in a tree whose lifecycle is not open under the workflow. -/
theorem waits_cases (r : RootRecord) (hf : r.found = true) (ht : isTreeRoot r = true) (hl : r.lingers = false)
    (ho : r.membersOwed = true) (hw : treeWaits r = true) :
    queuedRoot r = true ∨ r.handedOver = false ∨ r.status ≠ "todo" ∨ awaitingPerson r = true ∨
      r.mergeReadWaits = true ∨ (r.handedOverFrom = "" ∧ carriesRun r = true ∧ openUnderWorkflow r = false) := by
  by_cases hq : queuedRoot r = true
  · exact Or.inl hq
  have hop : openUnderWorkflow r = false := by
    simp only [treeWaits, treeRunning, treeRuns, hf, ht, hl, Bool.not_true, Bool.false_or, Bool.not_false,
      Bool.true_and, Bool.not_eq_true'] at hw
    cases h : openUnderWorkflow r
    · rfl
    · simp [h, hq] at hw
  right
  simp only [queuedRoot, ht, Bool.and_true, Bool.and_eq_true, Bool.not_eq_true', not_and, beq_iff_eq] at hq
  by_cases hh : r.handedOver = true
  · by_cases hs : r.status = "todo"
    · right; right
      by_cases hm : r.mergeReadWaits = true
      · exact Or.inr (Or.inl hm)
      by_cases ha : awaitingPerson r = true
      · exact Or.inl ha
      have hr : ran r = true := by
        cases h : ran r
        · simp_all
        · rfl
      refine Or.inr (Or.inr ⟨?_, ?_, hop⟩)
      · simp only [ran, Bool.and_eq_true, beq_iff_eq] at hr; exact hr.1
      · simp only [ran, ho, hop, Bool.not_false, Bool.true_or, Bool.and_true, Bool.not_true, Bool.and_false,
          Bool.or_false, Bool.and_eq_true, beq_iff_eq] at hr
        exact hr.2
    · exact Or.inr (Or.inl hs)
  · exact Or.inl (by simpa using hh)

/-! ## The five recorded states -/

/-- `record.TreeRuns` over a line `queued`; the record's own is `queuedRoot`. -/
def treeRunsWith (queued : RootRecord → Bool) (r : RootRecord) : Bool :=
  openUnderWorkflow r && !r.lingers && !queued r

/-- `workflow.Engine.TreeWaits` over `treeRunsWith`. -/
def treeWaitsWith (queued : RootRecord → Bool) (r : RootRecord) : Bool :=
  !r.found || (!r.lingers && !(isTreeRoot r && !r.lingers && treeRunsWith queued r))

/-- Over the record's own line, `treeWaitsWith` is `TreeWaits`. -/
theorem treeWaitsWith_record (r : RootRecord) : treeWaitsWith queuedRoot r = treeWaits r := rfl

/-- The five recorded states of a member's tree that waits, over the line `queued`: in the line for room (wait 4), the
operator's hold, the person's stop, the open ask, the merge read. -/
def MemberWaitWith (queued : RootRecord → Bool) (r : RootRecord) : Prop :=
  (queued r = true ∧ heldByOperator r = false) ∨ (r.handedOver = false ∨ r.status ≠ "todo") ∨ awaitingPerson r = true ∨
    r.mergeReadWaits = true ∨ (queued r = true ∧ heldByOperator r = true)

/-- The loader's contract on a root whose members are owed and which has a member, with `asks` the reading of a person's
answer the root waits on: the record holds the root, it roots its own tree, and where it carries a run of its own in a
tree that is not open, with no tree it arrived from, it waits on a person's answer. Its three parts are the three ways
a tree can wait that leave no owed member (this module's docstring). -/
def OwedRootsMemberWith (asks : RootRecord → Bool) (r : RootRecord) : Prop :=
  r.membersOwed = true → r.hasMember = true →
    r.found = true ∧ isTreeRoot r = true ∧
      (carriesRun r = true → openUnderWorkflow r = false → r.handedOverFrom = "" → asks r = true)

/-- Case 4 over a line `queued` and a reading `asks`: a member owed its return whose tree waits stands in one of the five
recorded states. -/
def CaseFourWith (queued asks : RootRecord → Bool) : Prop :=
  ∀ r, OwedRootsMemberWith asks r → r.membersOwed = true → r.hasMember = true → treeWaitsWith queued r = true →
    MemberWaitWith queued r

/-- **Case 4 (guarantee 1, PR-9), as the owner decided it**: over the record's own line and its own reading of a
person's answer, a member owed its return whose tree waits stands in one of the five recorded states, each with a next
move the owner already decided (this module's docstring). Pending t-g1-ta for the member's tree-wait write. -/
theorem member_waits_on_record : CaseFourWith queuedRoot awaitingPerson := by
  intro r hc ho hm hw
  obtain ⟨hf, ht, hrun⟩ := hc ho hm
  have hl : r.lingers = false := by
    unfold treeWaitsWith at hw
    cases h : r.lingers
    · rfl
    · simp [hf, h] at hw
  rcases waits_cases r hf ht hl ho hw with hq | hh | hs | ha | hmr | ⟨hfrom, hcr, hop⟩
  · cases hho : heldByOperator r
    · exact Or.inl ⟨hq, hho⟩
    · exact Or.inr (Or.inr (Or.inr (Or.inr ⟨hq, hho⟩)))
  · exact Or.inr (Or.inl (Or.inl hh))
  · exact Or.inr (Or.inl (Or.inr hs))
  · exact Or.inr (Or.inr (Or.inl ha))
  · exact Or.inr (Or.inr (Or.inr (Or.inl hmr)))
  · exact Or.inr (Or.inr (Or.inl (hrun hcr hop hfrom)))

end MemberWaits
end Workflow

/-- info: 'Workflow.MemberWaits.member_waits_on_record' depends on axioms: [propext] -/
#guard_msgs in #print axioms Workflow.MemberWaits.member_waits_on_record
/-- info: 'Workflow.MemberWaits.treeWaitsWith_record' does not depend on any axioms -/
#guard_msgs in #print axioms Workflow.MemberWaits.treeWaitsWith_record

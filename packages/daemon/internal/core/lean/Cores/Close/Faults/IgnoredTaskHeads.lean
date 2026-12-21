import Cores.Close.TaskHeads

namespace Close.Faults.IgnoredTaskHeads

open Close.TaskHeads

private def currentHead : Head := ⟨"t", "owner/repo", 44, "head-t", "main"⟩

private def countedRead : PositiveRead := ⟨"LEG-1", 3, 101, []⟩

private inductive OwnPullRequest where
  | isOpen (head : Head)
  | isClosed (head : Head)
  | isMerged (head : Head)

private structure Selection where
  version : Nat
  ownPullRequests : List OwnPullRequest

-- This projects the selected state, not the plan version or any tester's pass.
private def factsFor (plan : Selection) (read : PositiveRead) : Facts :=
  let openHeads := plan.ownPullRequests.filterMap fun
    | .isOpen head => some head
    | _ => none
  ⟨"LEG-1", 3, 100, openHeads, some read⟩

-- The existing check gate has counted after m's pull request #42 merged. The tester's
-- pass at old-t is not ancestry evidence for t's current head on open pull request #44.
private def plan : Selection := ⟨7, [.isOpen currentHead]⟩
private def stale : Facts := factsFor plan countedRead
private def staleProof : Facts :=
  factsFor plan { countedRead with headsOnDefault := [{ currentHead with head := "old-t" }] }
private def exactProof : Facts := factsFor plan { countedRead with headsOnDefault := [currentHead] }
private def noOwn : Facts := factsFor { plan with ownPullRequests := [] } countedRead
private def explicitlyClosed : Facts :=
  factsFor { plan with ownPullRequests := [.isClosed currentHead] } countedRead
private def merged : Facts := factsFor { plan with ownPullRequests := [.isMerged currentHead] } countedRead

/-- The old rule drops the open-head term, leaving the already counted check gate alone. -/
def oldClose (f : Facts) : Bool := closeOnChecks { f with openTaskHeads := [] }

/-- The plant closes the stale case that the real guard holds. Both close the unchanged
controls: no own pull request, explicit unmerged closure, merge, and exact ancestry.
Positive evidence at old-t is also insufficient. Changing only the plan version neither
closes the pull request nor proves its head. -/
theorem control :
    oldClose stale = true ∧ closeOnChecks stale = false ∧
    oldClose noOwn = true ∧ closeOnChecks noOwn = true ∧
    oldClose explicitlyClosed = true ∧ closeOnChecks explicitlyClosed = true ∧
    oldClose merged = true ∧ closeOnChecks merged = true ∧
    oldClose exactProof = true ∧ closeOnChecks exactProof = true ∧
    closeOnChecks staleProof = false ∧
    closeOnChecks (factsFor { plan with version := plan.version + 1 } countedRead) = false := by
  decide +kernel

theorem refutes : ¬ NoCloseOverUnproved oldClose := by
  intro safe
  exact Bool.noConfusion (safe stale currentHead (by decide +kernel) (by decide +kernel))

/-- info: 'Close.Faults.IgnoredTaskHeads.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control
/-- info: 'Close.Faults.IgnoredTaskHeads.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes

end Close.Faults.IgnoredTaskHeads

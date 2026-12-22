import Cores.Workflow.MergedGate
import Cores.Workflow.Witnesses.MergedGate

/-!
# MergedGateWaits: a task that merges, whose own pull request merged, waits at the merge's gate forever

The review of cybermonklabs/legion#9982 found it in the copy at `1cb5b28d` and in the Go core: a task that merges,
waits for attestation at the merge's gate, whose own pull request merged and whose own head's read lacks an input. The
settle's last pass does not return it (`returnsLacking`: its own pull request merged), and its gate needs its own
coverage, which a read that lacks an input never gives; nothing else moves a task waiting there, so it waits forever.
LEGION's decision of 2026-12-17 04:13Z: it stands as merged at its gate, so its merge moves the issue to verifying.

`todayGate` is the copy's gate as it stood: the other tasks done or standing as on main, and the task's own coverage.
`stallCase` is `Witnesses.MergedGate.mergedLacking` before the settle (`m` merges, waits at the gate, its pull request
merged to main, the read of its head `h` lacking `a`; `a` done).

`refutes` reads `StandsMergedAtGate`. `control`: on `stallCase` the plant keeps the gate shut where the copy's gate opens,
the settle's last pass does not return `m`, so with the plant the settle leaves it waiting; on the same task with the
read holding `a` the plant's gate opens, so the plant is the gate as it stood, shut only on the lacking read.
-/

namespace Workflow.Faults.MergedGateWaits

open Workflow Workflow.MergedGate Workflow.Witnesses.MergedGate

/-- The merge's gate before LEGION's decision of 2026-12-17 04:13Z: no task stands as merged at it. -/
def todayGate (st : Stepping) (ti : Nat) : Bool × Stepping := Id.run do
  let mut st := finishAttested st
  let t := st.s.tasks.getD ti default
  st := queueAttestationRead st st.s t
  for u in st.s.tasks do
    if u.id != t.id && !inputDone u then
      return (false, st)
  return (passedHeadCurrent st.s t && inputsDone st.s.tasks t && joinedCurrent st.s.tasks t && taskAttested st.s t.id &&
    attesterCovered st.s t && containsAttestationHeads st.s t, st)

def stallCase : Stepping := { s := mergedLacking, effects := [], «at» := 100 }

def holdingCase : Stepping := { s := mergedHolding, effects := [], «at» := 100 }

/-- The control: on `stallCase` the plant keeps the gate shut and the copy's gate opens, and the settle's last pass
does not return `m`; with the read holding `a`, the plant's gate opens. -/
theorem control :
    (todayGate stallCase 1).1 = false ∧ (mergeAttested stallCase 1).1 = true ∧
    returnsLacking stallCase.s (stallCase.s.tasks.getD 1 default) = false ∧
    (todayGate holdingCase 1).1 = true := by
  decide +kernel

/-- An auxiliary debt holds an already merged task at the gate; none of the other
inputs changes between this case and the control above. -/
example :
    let pending := { stallCase with s.owed := [{ (default : Owed) with task := "m", auxiliary := true }] }
    (mergeAttested pending 1).1 = false ∧ (mergeAttested stallCase 1).1 = true := by
  decide +kernel

/-- An unrelated running merger does not block M, but the same merger blocks M
when it is one of M's ordinary needs. -/
example :
    let m := mTask holdingRead PullRequestOpen false
    let o := { m with id := "other", wait := "" }
    let s := { stallCase with s.tasks := [(stallCase.s.tasks.getD 0 default), m, o] }
    let needed := { s with s.tasks := s.s.tasks.set 1 { m with needs := ["a", "other"] } }
    (mergeAttested s 1).1 = true ∧ (mergeAttested needed 1).1 = false := by
  decide +kernel

/-- `mergeAttested_stands` refuses the plant: on `stallCase`, `m`'s own pull request merged to main and `a`, the other
task, is done, and the plant keeps the gate shut. -/
theorem refutes : ¬ StandsMergedAtGate todayGate := by
  intro h
  have hm : onMainByOwnPullRequest ((finishAttested stallCase).s.tasks.getD 1 default) = true := by decide +kernel
  have ho : ∀ u ∈ (finishAttested stallCase).s.tasks,
      u.id ≠ ((finishAttested stallCase).s.tasks.getD 1 default).id → inputDone u = true := by decide +kernel
  have hp : auxiliaryPending (finishAttested stallCase).s
      ((finishAttested stallCase).s.tasks.getD 1 default).id 0 = false := by decide +kernel
  have hg := h stallCase 1 hm ho hp
  rw [control.1] at hg
  exact absurd hg (by decide)

/-- info: 'Workflow.Faults.MergedGateWaits.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control
/-- info: 'Workflow.Faults.MergedGateWaits.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes

end Workflow.Faults.MergedGateWaits

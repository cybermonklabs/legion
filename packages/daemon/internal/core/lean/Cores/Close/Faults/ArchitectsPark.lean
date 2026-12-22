import Cores.Close.Doors

/-!
# ArchitectsPark: the owning architect's backlog or icebox on a merged child stands

The prior door (`owningArchitectsMove`, `engine_dispatch.go:461-466`): the owning architect's done on
a merged child is set back and its close judged, but its backlog, icebox or triage stands as the
architect's move, and the child leaves the workflow at done with its close wait dropped. `refutes`
shows that `DoorsSound` does not hold of it: the architect's backlog writes done while the child's
close waits. `control`: the engine's decision of the same door on the same facts writes no done.

The stopped-task case has a separate entry. The architect's done cannot take that child's
recorded merge. The merge, boot, task and link doors take it when the other tasks and links
allow verification, leaving a board park alone.
-/

namespace Close.Faults.ArchitectsPark

open Close Close.Doors

/-- The decision with the prior door: a move of the owning architect out of the workflow, but done,
is taken as a move that ends the wait. -/
def decide : Door → Action
  | .status .owningArchitect s =>
    if s == "done" then .setBackAndJudge else if outOfWorkflow s then .personsClose else .setBack
  | d => Doors.decide d

/-- A merged child whose close waits: it has no read of its checks yet. -/
def waits : Rules.Facts :=
  ⟨"o/r", ⟨1, "h1", "m1", "main", "o/r", Time.zero⟩, [], [], Time.zero, 0, [], [], [], none, 1, [], false, [], false,
    0, "", [], []⟩

def door : Door := .status .owningArchitect "backlog"

theorem refutes : ¬ DoorsSound decide := by
  intro h
  have := h door waits .personsClose rfl
  simp [door] at this

theorem control : writesDone (Doors.decide door) waits = none := by decide

private def readyStoppedChild : StoppedMergeEvidence := {
  isChild := true
  heldForStoppedTask := true
  boardStatus := "testing"
  ownMergedPullRequest := true
  otherTasksDone := true
  hasMergingPlace := true
  linksRead := true
  pullRequestHolds := false
  rowEntersVerifying := true
}

/-- An own merge takes a stopped child into verifying, live or at boot, but writes no done. -/
theorem stopped_merge_enters_verifying :
    Doors.decide (.stoppedMerge .liveMerge readyStoppedChild) = .enterVerifying ∧
    Doors.decide (.stoppedMerge .bootSweep readyStoppedChild) = .enterVerifying ∧
    writesDone (Doors.decide (.stoppedMerge .liveMerge readyStoppedChild)) waits = none := by
  decide

/-- Other work, unread links and pull request holds each keep the child where it stands.
The corresponding recheck can take the same recorded merge once the blocker clears. -/
theorem stopped_merge_waits_and_rechecks :
    Doors.decide (.stoppedMerge .liveMerge { readyStoppedChild with otherTasksDone := false }) =
      .keepStanding ∧
    Doors.decide (.stoppedMerge .taskCompletion readyStoppedChild) = .enterVerifying ∧
    Doors.decide (.stoppedMerge .attestationSettlement readyStoppedChild) = .enterVerifying ∧
    Doors.decide (.stoppedMerge .liveMerge { readyStoppedChild with linksRead := false }) =
      .waitForBootLinks ∧
    Doors.decide (.stoppedMerge .bootSweep readyStoppedChild) = .enterVerifying ∧
    Doors.decide (.stoppedMerge .liveMerge { readyStoppedChild with pullRequestHolds := true }) =
      .waitForPullRequestLinks ∧
    Doors.decide (.stoppedMerge .liveMerge
      { readyStoppedChild with linksRead := false, pullRequestHolds := true }) =
      .waitForPullRequestLinks ∧
    Doors.decide (.stoppedMerge .linkRelease readyStoppedChild) = .enterVerifying := by
  decide

/-- An earlier or stacked merge is not the child's own. The task's walk must have a merge
place and its merge row must enter verifying. -/
theorem stopped_merge_needs_own_merge_and_row :
    Doors.decide (.stoppedMerge .liveMerge { readyStoppedChild with ownMergedPullRequest := false }) =
      .keepStanding ∧
    Doors.decide (.stoppedMerge .bootSweep { readyStoppedChild with hasMergingPlace := false }) =
      .invalidMergeWalk ∧
    Doors.decide (.stoppedMerge .taskCompletion { readyStoppedChild with rowEntersVerifying := false }) =
      .keepStanding := by
  decide

/-- A board park remains untouched; an architect's done cannot take the stopped merge. -/
theorem parks_and_architect_done_do_not_take_stopped_merge :
    Doors.decide (.stoppedMerge .liveMerge { readyStoppedChild with boardStatus := "backlog" }) =
      .keepStanding ∧
    Doors.decide (.stoppedMerge .bootSweep
      { readyStoppedChild with heldForStoppedTask := false, boardStatus := "icebox" }) =
      .keepStanding ∧
    Doors.decide (.status .controller "icebox") = .parkWait ∧
    Doors.decide (.status .owningArchitect "done") = .setBackAndJudge ∧
    writesDone (Doors.decide (.status .owningArchitect "done")) waits = none := by
  decide

/-- info: 'Close.Faults.ArchitectsPark.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes
/-- info: 'Close.Faults.ArchitectsPark.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control

end Close.Faults.ArchitectsPark

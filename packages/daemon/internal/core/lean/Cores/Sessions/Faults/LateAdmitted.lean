import Cores.Sessions.Faults.Common

/-!
# The late admission answer

Today's `admitted` (`ops.go`) applies to an issue in backlog: an answer that arrives after the move
ends the draining park, gives back the park's allocation and keeps the new one, with nothing saved
and nobody working. The copy has that rule until LEGION's fix lands; this sequence refutes
`slot_holders_justified` on it, and Go's `TestLateAdmittedToBacklogIssueIsReturned` fails on it.
-/

namespace Sessions.Faults.LateAdmitted

def prefix_ : List Event := [issueIn 1 "I" Workflow 1, admit 2 "I" 7, issueIn 3 "I" Backlog 1]

def late : Event := admit 4 "I" 8

theorem refutes : ¬ SlotHoldersJustified step := by
  intro h
  have h1 := (h lf _ late (reach_of_events step lf prefix_)).1
  revert h1
  decide +kernel

/-- info: 'Sessions.Faults.LateAdmitted.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes

end Sessions.Faults.LateAdmitted

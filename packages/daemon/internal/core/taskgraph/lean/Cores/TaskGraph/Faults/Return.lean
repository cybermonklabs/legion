import Cores.TaskGraph.Faults.Loop

/-! An issue whose one slot has a CI failure to take back while a member of its round is not settled, for
the faults that lose or outrun that return. -/

namespace TaskGraph.Faults

def failedSlot : Slot := { key := "a", teamRun := "ours", attempt := "1", launchReady := true }

def failedRetry : Retry := { round := "r", ci := ["build"] }

def failedIssue : Issue :=
  { running with
    slots := [failedSlot]
    selectedWork := [{ finished := true }]
    failureRounds := [{ id := "r", members := ["m"], failed := ["1"] }]
    failureAttempts := [("1", { receipt := "result", current := true })]
    ciFailures := [("1", ["build"])] }

end TaskGraph.Faults

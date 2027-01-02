import Cores.TaskGraph.Faults.Loop

/-! Planted fault: `roundMemberSettled` does not ask for `Decision != "waiting" || LeftHead`, so the
findings go back while another member of the round still waits. -/

namespace TaskGraph.Faults.ReturnsWhileWaiting

def faulty : Issue → List Action := withLoop fun i s =>
  slotActions { i with failureAttempts := i.failureAttempts.map fun e => (e.1, { e.2 with leftHead := true }) } s

def slot : Slot := { key := "a", teamRun := "ours", attempt := "1" }

def retry : Retry := { round := "r", findings := ["f"] }

def issue : Issue :=
  { running with
    slots := [slot]
    failureRounds := [{ id := "r", members := ["m", "n"], failed := ["1"], reports := ["f", "g"] }]
    failureAttempts :=
      [("1", { receipt := "result", current := true }),
        ("m", { receipt := "f", decision := "fail", failed := ["1"] }),
        ("n", { receipt := "g", decision := "waiting" })] }

theorem breaks_returnOnlyWhenDue : ¬ ReturnOnlyWhenDue faulty := by
  intro h
  obtain ⟨round, hr, _, _, hs, _⟩ := (h issue (by decide) slot (.head _) retry (by decide)).returns.round
  obtain rfl := Option.some.inj hr
  obtain ⟨a, ha, hs⟩ := hs rfl "n" (by decide)
  obtain rfl := Option.some.inj ha
  revert hs; decide

/-- The control: what the copy and the fault do with the same issue. -/
theorem valid :
    Decide issue = [] ∧ faulty issue = [giveBack slot retry] := by
  decide

end TaskGraph.Faults.ReturnsWhileWaiting

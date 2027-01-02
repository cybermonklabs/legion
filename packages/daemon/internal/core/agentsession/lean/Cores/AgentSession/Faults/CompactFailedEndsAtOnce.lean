import Cores.AgentSession.Props

/-! Planted fault: a failed compaction ends a running turn at
once and kills nothing, so its started calls run on, and the next turn waits on them (the plan:
`CompactFailed{}` → `EndTurn{context_overflow}` if a turn is open; a failed repair of a refused
history ends it `history_refused` alike). -/

namespace AgentSession.Faults.CompactFailedEndsAtOnce

open AgentSession

def stepOldCompactFailed (s : State) (e : Event) : State × List Effect :=
  match e with
  | .compactFailed r =>
    if s.lost then (s, [])
    else if s.phase == .running then
      endTurn { s with compacting := false, method := "", coversTo := 0 }
        (if r then .historyRefused else .contextOverflow)
    else ({ s with compacting := false, method := "", coversTo := 0 }, [])
  | _ => step s e

/-- A running turn with call "a" started. -/
def running : State :=
  { (default : State) with
    seq := 5, turn := 1, phase := .running, step := 1, taken := [1],
    calls := [⟨"a", .executor, 1, .started, 3, 0, false⟩] }

theorem breaks_limitKillsRunning : ¬ LimitKillsRunning stepOldCompactFailed := by
  intro h
  have := (h.2.1 running false (by decide) (Or.inr (by decide)) (by decide)).2.1
    ⟨"a", .executor, 1, .started, 3, 0, false⟩ (by decide) (by decide)
  revert this
  decide

/-- The control: the copy stops the turn with the failure's code and kills "a"; the fault ends it
with the same code and leaves "a" running. -/
theorem valid :
    (step running (.compactFailed false)).2 = [.applyCancel 1 ["a"] .contextOverflow, .killTool "a"] ∧
      (step running (.compactFailed true)).2 = [.applyCancel 1 ["a"] .historyRefused, .killTool "a"] ∧
      (stepOldCompactFailed running (.compactFailed false)).2 = [.endTurn .contextOverflow [1] ""] ∧
      (stepOldCompactFailed running (.compactFailed true)).2 = [.endTurn .historyRefused [1] ""] := by
  decide

/--
info: 'AgentSession.Faults.CompactFailedEndsAtOnce.breaks_limitKillsRunning' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms breaks_limitKillsRunning
/-- info: 'AgentSession.Faults.CompactFailedEndsAtOnce.valid' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms valid

end AgentSession.Faults.CompactFailedEndsAtOnce

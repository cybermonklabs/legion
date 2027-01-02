import Cores.AgentSession.Props


namespace AgentSession.Faults.CompactFailedEndsAtOnce

open AgentSession

def stepOldCompactFailed (s : State) (e : Event) : State × List Effect :=
  match e with
  | .compactFailed r stopping _ =>
    if stopping then step s e
    else if s.lost then (s, [])
    else if s.phase == .running then
      endTurn { s with compacting := false, method := "", coversTo := 0 }
        (if r then .historyRefused else .contextOverflow)
    else ({ s with compacting := false, method := "", coversTo := 0 }, [])
  | _ => step s e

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

theorem valid :
    (step running (.compactFailed false false false)).2 = [.applyCancel 1 ["a"] .contextOverflow, .killTool "a"] ∧
      (step running (.compactFailed true false false)).2 = [.applyCancel 1 ["a"] .historyRefused, .killTool "a"] ∧
      (stepOldCompactFailed running (.compactFailed false false false)).2 = [.endTurn .contextOverflow [1] ""] ∧
      (stepOldCompactFailed running (.compactFailed true false false)).2 = [.endTurn .historyRefused [1] ""] := by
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

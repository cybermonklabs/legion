import Cores.AgentSession.Props

namespace AgentSession

private theorem runWith_append (st : State → Event → State × List Effect) (s : State) (a b : List Event) :
    runWith st s (a ++ b) =
      ((runWith st (runWith st s a).1 b).1,
        (runWith st s a).2 ++ (runWith st (runWith st s a).1 b).2) := by
  induction a generalizing s with
  | nil => simp [runWith]
  | cons e es ih => simp [runWith, ih, List.append_assoc]
private theorem step_of_lost (s : State) (e : Event) (h : s.lost = true) : step s e = (s, []) := by
  simp [step, h]
private theorem run_of_lost (s : State) (es : List Event) (h : s.lost = true) :
    runWith step s es = (s, []) := by
  induction es with
  | nil => rfl
  | cons e es ih => simp [runWith, step_of_lost s e h, ih]

private theorem step_leaseLost (s : State) :
    (step s .leaseLost).1.lost = true ∧ (step s .leaseLost).2 = [] := by
  unfold step; split <;> simp_all

theorem noEffectAfterLeaseLost : NoEffectAfterLeaseLost step := by
  intro s pre post
  rw [runWith_append]
  obtain ⟨hl, he⟩ := step_leaseLost (runWith step s pre).1
  simp only [runWith, he, run_of_lost _ _ hl, List.append_nil]
/-- info: 'AgentSession.noEffectAfterLeaseLost' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms noEffectAfterLeaseLost
end AgentSession

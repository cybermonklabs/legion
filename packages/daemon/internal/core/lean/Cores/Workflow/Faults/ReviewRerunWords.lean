import Cores.Workflow.Rows.Rerun

/-!
# Review of rule 4: a rerun notice may carry no role, no count and no words

`RerunRule` reads a rerun notice's kind, `to`, task and place, and nothing else: not its role, nor the count and
words of `rerunFreshWords` / `rerunControllerWords` (`rule-4-for-go.md`: "Still being pinned"). `garbled` is the
copy's `returnWork` with each rerun notice it adds stripped of its role and its words. It meets `RerunRule`
(`garbled_rerun`); `control` shows the copy's notice carries the role and words and `garbled`'s carries neither.
-/

namespace Workflow.Faults.ReviewRerunWords

open Workflow Workflow.Rows Workflow.Rows.ReturnRule Workflow.Rows.Rerun Workflow.Rows.Fixtures

/-- A rerun notice with no role and no words; any other effect as it is. -/
def garble (e : Effect) : Effect :=
  if isRerunNotice e = true then { e with notice.role := "", notice.why := "" } else e

/-- The copy's `returnWork`, each effect it adds garbled. -/
def garbled (st : Stepping) (ti : Nat) (returnTo : Int64) (carried : Handoff) (reason : String) (round : Bool)
    (ended : Notice) (worked : StepRecord) : Stepping :=
  { returnWork st ti returnTo carried reason round ended worked with
    effects := st.effects ++
      ((returnWork st ti returnTo carried reason round ended worked).effects.drop st.effects.length).map garble }

theorem garble_same (p : Effect → Bool)
    (hp : ∀ e : Effect, p { e with notice.role := "", notice.why := "" } = p e) (e : Effect) :
    p (garble e) = p e := by
  unfold garble
  split
  · exact hp e
  · rfl

theorem countP_garble (p : Effect → Bool)
    (hp : ∀ e : Effect, p { e with notice.role := "", notice.why := "" } = p e) (m : List Effect) :
    (m.map garble).countP p = m.countP p := by
  induction m with
  | nil => rfl
  | cons e m ih => simp only [List.map_cons, List.countP_cons, ih, garble_same p hp e]

theorem garble_cases (e : Effect) : garble e = { e with notice.role := "", notice.why := "" } ∨ garble e = e := by
  unfold garble
  split
  · exact Or.inl rfl
  · exact Or.inr rfl

theorem garbled_rerun : RerunRule garbled := by
  intro st ti rt c reason round ended worked h1 h2 h3 h4 h5 h6 h7 h8 h9 h10
  have h := rerun_rule st ti rt c reason round ended worked h1 h2 h3 h4 h5 h6 h7 h8 h9 h10
  simp only [] at h ⊢
  obtain ⟨hA, hB, hC, m, hm, c1, c2, c3, c4, c5, c6, c7, c8, c9, c10⟩ := h
  have hdrop : (returnWork st ti rt c reason round ended worked).effects.drop st.effects.length = m := by
    rw [hm]; simp
  refine ⟨hA, hB, hC, m.map garble, by show st.effects ++ _ = _; rw [hdrop],
    by rw [countP_garble _ (fun _ => rfl)]; exact c1,
    by rw [countP_garble _ (fun _ => rfl)]; exact c2, ?_, ?_, ?_,
    by rw [countP_garble _ (fun _ => rfl)]; exact c6, ?_,
    by rw [countP_garble _ (fun _ => rfl)]; exact c8, ?_, ?_⟩
  · intro e he
    obtain ⟨e0, he0, rfl⟩ := List.mem_map.mp he
    have := c3 e0 he0
    rcases garble_cases e0 with hg | hg <;> rw [hg] <;> exact this
  · intro e he
    obtain ⟨e0, he0, rfl⟩ := List.mem_map.mp he
    have := c4 e0 he0
    rcases garble_cases e0 with hg | hg <;> rw [hg] <;> exact this
  · intro e he
    obtain ⟨e0, he0, rfl⟩ := List.mem_map.mp he
    have := c5 e0 he0
    rcases garble_cases e0 with hg | hg <;> rw [hg] <;> exact this
  · intro e he
    obtain ⟨e0, he0, rfl⟩ := List.mem_map.mp he
    have := c7 e0 he0
    rcases garble_cases e0 with hg | hg <;> rw [hg] <;> exact this
  · intro e he
    obtain ⟨e0, he0, rfl⟩ := List.mem_map.mp he
    have := c9 e0 he0
    rcases garble_cases e0 with hg | hg <;> rw [hg] <;> exact this
  · intro e he hr
    obtain ⟨e0, he0, rfl⟩ := List.mem_map.mp he
    rw [garble_same isRerunNotice (fun _ => rfl)] at hr
    obtain ⟨pre, x, hpre, hx⟩ := c10 e0 he0 hr
    refine ⟨pre.map garble, garble x, by rw [hpre]; simp, ?_⟩
    rcases garble_cases x with hg | hg <;> rw [hg] <;> exact hx

/-- info: 'Workflow.Faults.ReviewRerunWords.garbled_rerun' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms garbled_rerun

/-- The outliner of task `a` fails with the limit 2 and one run again counted. -/
def failing : Stepping := { s := planState [outliner, implementer] 1 2, effects := [], «at» := 200 }

/-- The control: both tell the owner once, naming `a` at place 1; the copy's notice carries the outliner's role
and `rerunFreshWords`, `garbled`'s carries neither. -/
theorem control :
    toldOf NoticeRerunFresh owner (returnWork failing 0 0 default "" false default default).effects = 1 ∧
    toldOf NoticeRerunFresh owner (garbled failing 0 0 default "" false default default).effects = 1 ∧
    ((returnWork failing 0 0 default "" false default default).effects.filter (isNoticeOf NoticeRerunFresh)).map
      (fun e => (e.notice.role, e.notice.why)) =
      [("outliner", rerunFreshWords "LEG-7" "a" 1 "outliner" 2)] ∧
    ((garbled failing 0 0 default "" false default default).effects.filter (isNoticeOf NoticeRerunFresh)).map
      (fun e => (e.notice.role, e.notice.why)) = [("", "")] := by
  decide

end Workflow.Faults.ReviewRerunWords

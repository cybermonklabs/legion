import Cores.Workflow.Rows.Rerun

/-!
# Review of rule 4: a rerun notice may carry no role, no count and no words

At 8dde7084 `RerunRule` read a rerun notice's kind, `to`, task and place, and nothing else: not its role, nor the count
and words of `rerunFreshWords` / `rerunControllerWords` (`rule-4-for-go.md`: "Still being pinned"). `garbled` is the
copy's `returnWork` with each rerun notice it adds stripped of its role and its words. The review at 9be6a081 proved
it met that statement (`garbled_rerun`): garbling keeps every count that reads neither the role nor the words
(`countP_garble`), and each effect's kind, recipient, task and place (`garble_cases`). `control` shows the copy's
notice carries the role and words and `garbled`'s carries neither.

Since 80fd9bee `RerunRule` states each notice whole and refuses `garbled` (`refutes`).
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

/-- The statement refuses `garbled`: the owner's notice carries neither the step's role nor `rerunFreshWords`. -/
theorem refutes : ¬ RerunRule garbled := by
  intro h
  obtain ⟨m, hm, -, -, -, -, -, -, hfn, -⟩ := (h failing 0 0 default "" false default default (by decide)
    (by decide) (by decide) (by decide) (by decide) (by unfold ImplementsAtSteps; decide) (by unfold Working; decide)
    (fun h => absurd h (by decide)) (by decide) (by decide) (by decide) (by decide)).2.2.2.2.2
  have hm' : m = (garbled failing 0 0 default "" false default default).effects := by rw [hm]; rfl
  rw [hm'] at hfn
  exact absurd hfn (by decide)

/-- info: 'Workflow.Faults.ReviewRerunWords.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes

end Workflow.Faults.ReviewRerunWords

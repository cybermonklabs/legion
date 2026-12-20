import Cores.Workflow.Rows.ReturnRule
import Cores.Workflow.Rows.Fixtures

/-!
# The re-check's mutants of row 5 that meet `ReturnRule`

The re-check of row 5 built step functions that meet `ReturnRule` while getting the start wrong: `wrongReturnStarts`
owes the start at another place, role, claim and entry, its open dropped; `duplicateReturnStarts` owes every start
twice. `ReturnRule` fixes the whole output of a task whose work is already on main (R7: its defect recorded, it goes on
as after a pass), so each mutant is the copy's `returnWork` there and corrupts only the return of a task whose work is
not on main. `Faults/ReviewReturnRefused.lean` refuses each by `ReturnWhole`. `fixing` is the fixture they run on: task
`b` of `LEG-7` at its fixer's step 2, after its coder's step 1, both of the type implementation, before its implementer.
-/

namespace Workflow.Faults.ReviewReturnSol

open Workflow Workflow.Rows Workflow.Rows.Fixtures Workflow.Rows.ReturnRule

/-- The coder's passed row of step 1 of task `b`. -/
def coded : Row :=
  { (default : Row) with
    task := "b", place := 1, role := "coder", claim := "LEG-7/coder", commit := "h1", verdict := VerdictPass,
    summary := "coded", completed := 100 }

/-- Task `b` at its fixer's step 2, the coder's step 1 passed. -/
def fixing : Stepping :=
  { s := { issue [task "b" [coder, fixer, implementer] 2] [run "b" 1 "coder" 1, run "b" 2 "fixer" 1] with
            rows := [coded] },
    effects := [], «at» := 200 }

/-- Keep the kind and the task the rule reads; corrupt the rest of the start and drop its open's payload. -/
def wrongPayload (e : Effect) : Effect :=
  { e with owe := { e.owe with place := 99, role := "wrong-role", claim := "wrong-claim", entry := 99,
                                movedBack := false, failed := default },
           «open» := default }

/-- The return branch of a conclusion `ReturnRule` and the `ReturnExact` statements share, read where the task's work
is not on main: the refusals run on fixtures whose task is not on main. -/
theorem offMain {m : Bool} {A B : Prop} (h : (m = true ∧ A) ∨ (m = false ∧ B)) (hm : m = false) : B := by
  rcases h with ⟨h1, -⟩ | ⟨-, h2⟩
  · rw [hm] at h1
    cases h1
  · exact h2

/-- The copy's return where the task's work is on main; elsewhere every effect's start corrupted. -/
def wrongReturnStarts : ReturnFn := fun st ti rt c reason ended worked =>
  let out := returnWork st ti rt c reason ended worked
  if onMain (st.s.tasks.getD ti default) then out else { out with effects := out.effects.map wrongPayload }

theorem wrong_count (id : String) (l : List Effect) :
    (l.map wrongPayload).countP (isStart id) = l.countP (isStart id) := by
  simp only [List.countP_map]; rfl

theorem wrong_ends {l : List Effect} {d : Int64} (h : EndsFailed l d) : EndsFailed (l.map wrongPayload) d := by
  obtain ⟨e, he, hk, hr, hd⟩ := h
  exact ⟨wrongPayload e, by simp only [List.getLast?_map, he, Option.map_some], hk, hr, hd⟩

theorem wrong_starts_satisfy_return_rule : ReturnRule wrongReturnStarts := by
  intro st ti rt c reason ended worked hti hfirst himp hok hN hsteps hw hwrt
  simp only []
  rcases return_rule st ti rt c reason ended worked hti hfirst himp hok hN hsteps hw hwrt with
    ⟨hm, hout⟩ | ⟨hm, hd, hp, hs, hc0, he, hn⟩
  · exact Or.inl ⟨hm, (ite_eq_left hm).trans hout⟩
  have hW : wrongReturnStarts st ti rt c reason ended worked =
      { returnWork st ti rt c reason ended worked with
        effects := (returnWork st ti rt c reason ended worked).effects.map wrongPayload } :=
    ite_eq_right (Bool.eq_false_iff.mp hm)
  rw [hW]
  refine Or.inr ⟨hm, hd, hp, ?_, hc0, wrong_ends he, ?_⟩
  · change starts _ st < ((returnWork st ti rt c reason ended worked).effects.map wrongPayload).countP (isStart _)
    rw [wrong_count]
    exact hs
  · intro hkind
    obtain ⟨e, he, hk, hn⟩ := hn hkind
    exact ⟨wrongPayload e, List.mem_map.mpr ⟨e, he, rfl⟩, hk, hn⟩

theorem wrong_start_payloads :
    let out := wrongReturnStarts fixing 0 0 default "" default default
    out.effects.any (fun e => isStart "b" e && e.owe.place == 99 && e.owe.role == "wrong-role" &&
      e.owe.entry == 99 && e.owe.claim == "wrong-claim") = true ∧
    out.effects.any (fun e => isStart "b" e && e.owe.place == 1) = false := by
  decide

/-- Every start owed twice, every other effect kept. -/
def duplicateStarts : List Effect → List Effect
  | [] => []
  | e :: es =>
      if isStart e.owe.task e then e :: e :: duplicateStarts es else e :: duplicateStarts es

theorem duplicate_count (id : String) (l : List Effect) :
    (duplicateStarts l).countP (isStart id) = 2 * l.countP (isStart id) := by
  induction l with
  | nil => simp [duplicateStarts]
  | cons e es ih =>
    have hn : isStart e.owe.task e = false → isStart id e = false := by
      simp only [isStart, beq_self_eq_true, Bool.and_true]
      intro h
      rw [h, Bool.false_and]
    by_cases h : isStart e.owe.task e = true
    · simp only [duplicateStarts, h, ↓reduceIte, List.countP_cons, ih]
      split <;> omega
    · have hf : isStart e.owe.task e = false := by simpa using h
      simp only [duplicateStarts, hf, Bool.false_eq_true, ↓reduceIte, List.countP_cons, hn hf, ih]
      omega

theorem duplicate_keeps (l : List Effect) : ∀ e ∈ l, e ∈ duplicateStarts l := by
  induction l with
  | nil => simp
  | cons a l ih =>
    intro e he
    rcases List.mem_cons.mp he with rfl | he
    · simp [duplicateStarts]; split <;> simp
    · have := ih e he
      simp only [duplicateStarts]
      split <;> simp [this]

theorem duplicate_last {l : List Effect} {e : Effect} (hl : l.getLast? = some e) (hk : e.kind = EffectEndStep) :
    (duplicateStarts l).getLast? = some e := by
  induction l with
  | nil => cases hl
  | cons a l ih =>
    by_cases hnil : l = []
    · subst l
      simp only [List.getLast?_singleton, Option.some.injEq] at hl
      subst e
      simp [duplicateStarts, isStart, hk, EffectEndStep, EffectOweTask, EffectAwaitAgent, EffectAwaitChildren]
    · have htail : l.getLast? = some e := by simpa only [List.getLast?_cons_of_ne_nil hnil] using hl
      have hi := ih htail
      have hne : duplicateStarts l ≠ [] := by
        intro hz
        rw [hz] at hi
        cases hi
      rw [duplicateStarts]
      split
      · rw [List.getLast?_cons_cons, List.getLast?_cons_of_ne_nil hne]
        exact hi
      · rw [List.getLast?_cons_of_ne_nil hne]
        exact hi

/-- The copy's return where the task's work is on main; elsewhere every start owed twice. -/
def duplicateReturnStarts : ReturnFn := fun st ti rt c reason ended worked =>
  let out := returnWork st ti rt c reason ended worked
  if onMain (st.s.tasks.getD ti default) then out else { out with effects := duplicateStarts out.effects }

theorem duplicate_starts_satisfy_return_rule : ReturnRule duplicateReturnStarts := by
  intro st ti rt c reason ended worked hti hfirst himp hok hN hsteps hw hwrt
  simp only []
  rcases return_rule st ti rt c reason ended worked hti hfirst himp hok hN hsteps hw hwrt with
    ⟨hm, hout⟩ | ⟨hm, hd, hp, hs, hc0, ⟨e, he, hek, her, hed⟩, hn⟩
  · exact Or.inl ⟨hm, (ite_eq_left hm).trans hout⟩
  have hW : duplicateReturnStarts st ti rt c reason ended worked =
      { returnWork st ti rt c reason ended worked with
        effects := duplicateStarts (returnWork st ti rt c reason ended worked).effects } :=
    ite_eq_right (Bool.eq_false_iff.mp hm)
  rw [hW]
  refine Or.inr ⟨hm, hd, hp, ?_, hc0, ⟨e, duplicate_last he hek, hek, her, hed⟩, ?_⟩
  · change starts _ st < (duplicateStarts _).countP (isStart _)
    rw [duplicate_count]
    change count _ _ < count _ _ at hs
    simp only [count] at hs ⊢
    omega
  · intro hkind
    obtain ⟨e, he, hk, hn⟩ := hn hkind
    exact ⟨e, duplicate_keeps _ e he, hk, hn⟩

theorem two_return_starts :
    (returnWork fixing 0 0 default "" default default).effects.countP (isStart "b") = 1 ∧
    (duplicateReturnStarts fixing 0 0 default "" default default).effects.countP (isStart "b") = 2 := by
  decide

/--
info: 'Workflow.Faults.ReviewReturnSol.wrong_starts_satisfy_return_rule' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms wrong_starts_satisfy_return_rule
/-- info: 'Workflow.Faults.ReviewReturnSol.wrong_start_payloads' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms wrong_start_payloads
/--
info: 'Workflow.Faults.ReviewReturnSol.duplicate_starts_satisfy_return_rule' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms duplicate_starts_satisfy_return_rule
/-- info: 'Workflow.Faults.ReviewReturnSol.two_return_starts' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms two_return_starts

end Workflow.Faults.ReviewReturnSol

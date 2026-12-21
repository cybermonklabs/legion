import Cores.Workflow.SettleAttest
set_option maxErrors 100000

/-!
# FailReturns: wrong fails, refuted by clauses 8 and 22 of `valid_report_advances`

doc.go "To return": a fail returns its task to the place the report names, else to the first implementing step before
it, else to its own place, where its step runs again. Each planted step below is `Workflow.step` except on one valid
failed report:

- `returnsHere`: on a plan that does not attest, the tester's fail at `at_ 3` runs the test again, where the rule
  returns the task to its implementation at place 2 (`returns_here_refuted`, clause 8);
- `defectsOnNoInputs`: on an attesting plan, the fail of `Witness.noInputs`, whose step names no input and has no
  implementing step before it, records a defect (an effect of kind `record_defect`, the core's answer before the
  defect path left it) where the copy owes `d` the start of its step again (`no_inputs_defect_refuted`, clause 22).

`return_facts` and `no_inputs_facts` are the controls: the copy's own step does what the rule says on the same report.
-/

namespace Workflow.Faults.FailReturns

open Workflow Workflow.Witness SettleAttest

/-- `Workflow.step`, but on `(s0, e0)` the copy's output with its task at index 0 changed by `f`. -/
def plant (s0 : State) (e0 : Event) (f : Task → Task) (s : State) (e : Event) : State × List Effect :=
  if s = s0 ∧ e = e0 then
    ({ (step s e).1 with tasks := (step s e).1.tasks.set 0 (f ((step s e).1.tasks.getD 0 default)) }, (step s e).2)
  else step s e

theorem plant_at {s0 : State} {e0 : Event} {f : Task → Task} :
    plant s0 e0 f s0 e0 =
      ({ (step s0 e0).1 with tasks := (step s0 e0).1.tasks.set 0 (f ((step s0 e0).1.tasks.getD 0 default)) },
        (step s0 e0).2) := by
  simp only [plant, and_self, ↓reduceIte]

/-! ## The work run again where an implementing step stands before it -/

def e2 : Event := NewReport 200 (tester VerdictFail)

def returnsHere : State → Event → State × List Effect := plant (at_ 3) e2 fun t => { t with «at» := 3 }

theorem return_facts :
    Valid (at_ 3) (tester VerdictFail) ∧ Failed (at_ 3) 200 (tester VerdictFail) ∧ (at_ 3).attests = false ∧
    Case.index (at_ 3) (tester VerdictFail) = 0 ∧ 0 < (taken0 (at_ 3) 200 (tester VerdictFail)).s.tasks.length ∧
    target (at_ 3) (tester VerdictFail) = 2 ∧
    ((step (at_ 3) e2).1.tasks.getD 0 default).«at» = 2 := by
  decide +kernel

theorem returns_here_refuted : ¬ ValidReportAdvances returnsHere := by
  intro h
  obtain ⟨hv, hf, ha, hidx, hlen, htarget, -⟩ := return_facts
  have hc := h.at (at_ 3) 200 (tester VerdictFail) (by decide +kernel)
  unfold ValidReportAdvancesAt at hc
  rw [show returnsHere (at_ 3) (NewReport 200 (tester VerdictFail)) = _ from plant_at] at hc
  obtain ⟨-, -, -, -, -, -, -, -, -, -, -, -, -, c8, -⟩ := hc
  obtain ⟨-, hE⟩ := (c8 hv hf).1 ha
  unfold Returns EntersFrom at hE
  rw [hidx] at hE
  have hat := entry_task_at hE (by rw [LeavesFor_tasks]; exact hlen)
  simp only [SettleFrame.getD_set_self (show 0 < (step (at_ 3) e2).1.tasks.length by decide +kernel)] at hat
  change (3 : Int64) = target (at_ 3) (tester VerdictFail) at hat
  rw [htarget] at hat
  exact absurd hat (by decide)

/-! ## A failure with no input recorded as a defect -/

def e3 : Event := NewReport 200 noInputsTester

/-- The copy's answer at the no-input witness, its first effect (the start it owes `d`) turned into a
`record_defect`. -/
def defectFirst : State × List Effect :=
  let o := step noInputs e3
  (o.1, { (o.2.getD 0 default) with kind := "record_defect" } :: o.2.tail)

def defectsOnNoInputs (s : State) (e : Event) : State × List Effect :=
  if s = noInputs ∧ e = e3 then defectFirst else step s e

theorem defect_plant_at : defectsOnNoInputs noInputs (NewReport 200 noInputsTester) = defectFirst := by
  simp only [defectsOnNoInputs, e3, and_self, ↓reduceIte]

/-- The control: the no-input fail is a valid attesting fail of no late review; the copy's answer begins with the
start it owes `d`, the plant's with the `record_defect`, and the two differ. -/
theorem no_inputs_facts :
    noInputs.attests = true ∧ ¬ LateReviewed noInputs noInputsTester ∧
    (report noInputs 200 noInputsTester).2.head?.map (·.kind) = some EffectOweTask ∧
    defectFirst.2.head?.map (·.kind) = some "record_defect" ∧ defectFirst ≠ step noInputs e3 := by
  decide +kernel

/-- Clause 22 refuses the plant: the return `ReturnsFrom` states is the copy's (`SettleAttest.entry_unique`), whose
first effect is the start it owes `d`. -/
theorem no_inputs_defect_refuted : ¬ ValidReportAdvances defectsOnNoInputs := by
  intro h
  obtain ⟨hv, hf, hn, -⟩ := no_inputs_runs_its_step_again
  obtain ⟨ha, hnl, hrep, hplant, -⟩ := no_inputs_facts
  have hG : grouped (Case.task noInputs noInputsTester) = false := by decide +kernel
  obtain ⟨_, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, h22, _⟩ :=
    h.at noInputs 200 noInputsTester hG
  obtain ⟨pre, hS, hR⟩ := h22 hv ha hnl hf hn
  obtain ⟨pre0, hS0, hR0⟩ := clause_normalReturnAttest hG hv ha hnl hf hn
  have hu := entry_unique hR hR0
  obtain ⟨x, xs, hx⟩ := List.exists_cons_of_ne_nil (returnsFrom_ne rfl hR)
  obtain ⟨m, hm⟩ := settle_grows pre
  obtain ⟨m0, hm0⟩ := settle_grows pre0
  have h2 : defectFirst.2 = x :: (xs ++ m) := by
    have := congrArg Prod.snd hS
    simp only at this
    rw [defect_plant_at, hm, hx] at this
    exact this
  have h20 : (report noInputs 200 noInputsTester).2 = x :: (xs ++ m0) := by
    have := congrArg Prod.snd hS0
    simp only at this
    rw [hm0, ← hu.2, hx] at this
    exact this
  rw [h2] at hplant
  rw [h20] at hrep
  simp only [List.head?_cons, Option.map_some, Option.some.injEq] at hplant hrep
  rw [hplant] at hrep
  exact absurd hrep (by decide)

/-- The statement with its cases read from doc.go refuses it too. -/
theorem no_inputs_defect_refuted_rule : ¬ ValidReportAdvancesRule defectsOnNoInputs := fun h =>
  no_inputs_defect_refuted ((validReportAdvancesRule_iff defectsOnNoInputs).1 h)

/-- info: 'Workflow.Faults.FailReturns.return_facts' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms return_facts
/-- info: 'Workflow.Faults.FailReturns.returns_here_refuted' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms returns_here_refuted
/-- info: 'Workflow.Faults.FailReturns.no_inputs_facts' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms no_inputs_facts
/--
info: 'Workflow.Faults.FailReturns.no_inputs_defect_refuted' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms no_inputs_defect_refuted
/--
info: 'Workflow.Faults.FailReturns.no_inputs_defect_refuted_rule' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms no_inputs_defect_refuted_rule

end Workflow.Faults.FailReturns

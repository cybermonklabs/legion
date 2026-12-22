import Cores.Workflow.SettleAttest

/-!
# ReviewReportRefused: the reviewer's `badInput`, refuted by clause 23 of `valid_report_advances`

The review of the report path built `badInput`: on a failed step of a task that implements nothing, whose failed input
passed and is not done, it returns the input as the copy does, then gives the returned input a hold (awaiting its
children, waiting for its agent), other needs, and moves every owed start to place 99 under another role and claim.

`badInput` below is `Workflow.step` except at `returnInputsCase` and its tester's fail of `d` (`inputsFailReport`),
where it makes that change to the copy's answer. Clause 23 (`ReturnsInputs`) refuses it: the answer is the settle of a
stepping in which each revocable failed input is entered again at its last implementing place (`InputReturns`,
`Entry`), and an entry keeps the entered task's needs (`entry_task_kept`). The settle then leaves the input as it is,
done, or waiting for a verifying with nothing else changed (`RepeatedHold.eq_of_not_ordinary`), since it implements,
does not wait for its attestation and has no owner's acceptance on its line (`settle_moves_frame`,
`stepAt_not_accepting`). So the input keeps the needs it had, where `badInput` gives it `["unrelated"]`.

`bad_input_facts` is the control: the report is a valid attesting fail that clause 23 reads, the copy keeps `a`'s
needs, and the plant changes them.
-/

namespace Workflow.Faults.ReviewReportRefused

open Workflow Workflow.Witness SettleAttest

def ev : Event := NewReport 200 inputsFailReport

/-- Every owed start moved to place 99, under another role and claim. -/
def wrongEffect (e : Effect) : Effect :=
  if e.kind == EffectOweTask then
    { e with owe := { e.owe with place := 99, role := "wrong-role", claim := "wrong-claim" } }
  else e

/-- The copy's answer, with the returned input `a` (index 0) held for its children, waiting for its agent and needing
another task, and every owed start moved. -/
def badOut : State × List Effect :=
  let o := step returnInputsCase ev
  let a := { o.1.tasks.getD 0 default with state := TaskAwaitingChildren, wait := WaitAgent, needs := ["unrelated"] }
  ({ o.1 with tasks := o.1.tasks.set 0 a }, o.2.map wrongEffect)

def badInput (s : State) (e : Event) : State × List Effect :=
  if s = returnInputsCase ∧ e = ev then badOut else step s e

theorem plant_at : badInput returnInputsCase (NewReport 200 inputsFailReport) = badOut := by
  simp only [badInput, ev, and_self, ↓reduceIte]

/-- The fields of the entered task an entry keeps: its needs and its line, and its wait, or the agent wait of a busy
agent. -/
def EntryKept (T' X : Task) : Prop :=
  X.needs = T'.needs ∧ X.line = T'.line ∧ (X.wait = T'.wait ∨ X.wait = WaitAgent)

/-- An entry keeps the entered task's needs and line, and its wait unless its agent is busy. -/
theorem entry_task_kept {B : Stepping} {i : Nat} {T' : Task} {mb : Bool} {c : Handoff} {reason : String}
    {ended : Notice} {suffix : List Effect} {s' : State} {effs : List Effect}
    (h : Entry B i T' mb c reason ended suffix s' effs) (hi : i < B.s.tasks.length) :
    EntryKept T' (s'.tasks.getD i default) := by
  have hw : ∀ X : Task, EntryKept T' X → EntryKept T' ((B.s.tasks.set i X).getD i default) := fun X hX => by
    rw [getD_set_self hi]; exact hX
  have hwait : EntryKept T' (if HoldPoint T' then { T' with retroHeldTold := [] } else T') := by
    unfold EntryKept; split <;> exact ⟨rfl, rfl, Or.inl rfl⟩
  have hbusy : EntryKept T' { (if HoldPoint T' then { T' with retroHeldTold := [] } else T') with wait := WaitAgent } := by
    unfold EntryKept; split <;> exact ⟨rfl, rfl, Or.inr rfl⟩
  have hverify :
      EntryKept T' { (if HoldPoint T' then { T' with retroHeldTold := [] } else T') with state := TaskVerifying } := by
    unfold EntryKept; split <;> exact ⟨rfl, rfl, Or.inl rfl⟩
  have hout : ∀ {next : State} {last : Core.EffectID} {ra : List AgentOccupant} {pre suf : List Effect},
      EntryOutput next last ra pre suf s' effs → s'.tasks = next.tasks :=
    fun ho => by rw [ho.1]
  have hafter : ∀ {next : State} {last : Core.EffectID} {ra : List AgentOccupant} {pre : List Effect}
      {at' : Core.Time} {step : LineStep} {suf : List Effect},
      AfterOutput next last ra pre at' T' step suf s' effs → s'.tasks = next.tasks :=
    fun ho => by rw [ho.1]; exact Rows.afterEntry_tasks _ _ _
  unfold Entry at h
  dsimp only at h
  obtain ⟨h1, h2, h3, h4, h5, h6, h7⟩ := h
  cases hh : (retroHoldOf B.s T').2
  · cases hc : childrenHold B T' ended.phase
    · by_cases ha : (stepAt T' T'.«at»).1.phase = Accepting
      · rw [hout (h3 hh hc ha)]; exact hw _ ⟨rfl, rfl, Or.inl rfl⟩
      · refine by_prop (h4 hh hc ha)
          (fun hb => And.intro (h5 hh hc ha hb) (And.intro (h6 hh hc ha hb) (h7 hh hc ha hb)))
          (fun ho => by rw [hout ho]; exact hw _ hbusy) (fun hr => ?_)
        obtain ⟨i5, i6, i7⟩ := hr
        refine by_bool i5 (fun ht => And.intro (i6 ht) (i7 ht)) (fun ho => by rw [hout ho]; exact hw _ hverify)
          (fun hr => ?_)
        obtain ⟨j6, j7⟩ := hr
        exact by_bool j6 j7 (fun ho => by rw [hafter ho]; exact hw _ hwait)
          (fun ho => by rw [hafter ho]; exact hw _ hwait)
    · rw [hout (h2 hh hc)]; exact hw _ ⟨rfl, rfl, Or.inl rfl⟩
  · rw [hout (h1 hh)]; exact hw _ ⟨rfl, rfl, Or.inl rfl⟩

/-- A task whose line has no owner's acceptance stands at no acceptance, at any place. -/
theorem stepAt_not_accepting {X : Task} (h : ∀ x ∈ X.line, x.phase ≠ Accepting) (p : Int64) :
    (stepAt X p).1.phase ≠ Accepting := by
  have hd : ∀ n, (X.line.getD n default).phase ≠ Accepting := by
    intro n
    rw [List.getD_eq_getElem?_getD]
    cases hx : X.line[n]? with
    | none => exact (by decide +kernel : (default : LineStep).phase ≠ Accepting)
    | some x => exact h x (List.mem_of_getElem? hx)
  unfold stepAt
  split
  · exact (by decide +kernel : (default : LineStep).phase ≠ Accepting)
  · exact hd _

/-- The control: `d`'s tester fails `a` on an attesting plan, a valid fail of no late review whose one failed input
`a` passed, the case clause 23 reads; the copy returns `a` to its implementation at place 1 with its
needs kept, and the plant gives `a` other needs and a hold. -/
theorem bad_input_facts :
    Valid returnInputsCase inputsFailReport ∧ returnInputsCase.attests = true ∧
    ¬ LateReviewed returnInputsCase inputsFailReport ∧ FailedAttest returnInputsCase 200 inputsFailReport ∧
    implements (failTask returnInputsCase 200 inputsFailReport) = false ∧
    attestedInputs (failBase returnInputsCase 200 inputsFailReport).s (failTask returnInputsCase 200 inputsFailReport)
      (failTask returnInputsCase 200 inputsFailReport).«at» ≠ [] ∧
    failedOf (failBase returnInputsCase 200 inputsFailReport) (Case.index returnInputsCase inputsFailReport) = ["a"] ∧
    ((step returnInputsCase ev).1.tasks.getD 0 default).id = "a" ∧
    ((step returnInputsCase ev).1.tasks.getD 0 default).«at» = 1 ∧
    ((step returnInputsCase ev).1.tasks.getD 0 default).needs = (returnInputsCase.tasks.getD 0 default).needs ∧
    (badOut.1.tasks.getD 0 default).needs = ["unrelated"] ∧
    (badOut.1.tasks.getD 0 default).state = TaskAwaitingChildren ∧
    badOut ≠ step returnInputsCase ev := by
  decide +kernel

/-- Clause 23 refuses the plant: the settle of the inputs' return leaves `a` with the needs it had. -/
theorem badInput_refuted : ¬ ValidReportAdvances badInput := by
  intro h
  obtain ⟨hv, ha, hnl, hf, himp, hatt, hfailed, -, -, -, hbad, -, -⟩ := bad_input_facts
  obtain ⟨_, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, h23, _⟩ :=
    h.at returnInputsCase 200 inputsFailReport
  have hR := (h23 hv ha hnl hf himp hatt (by rw [hfailed]; exact List.cons_ne_nil _ _)).1 (by decide +kernel)
  rw [plant_at] at hR
  unfold ReturnsInputs ReturnsInputsWith at hR
  dsimp only at hR
  obtain ⟨pre, hS, -, -, hids, -, -, -, -, F, R, -, ⟨told, ra, last, O, hF⟩, -, hIR, ⟨L, hpre⟩, -⟩ := hR
  rw [hfailed] at hIR
  unfold InputReturns at hIR
  obtain ⟨s', effs, hI, hnil⟩ := hIR
  unfold InputReturns at hnil
  unfold InputReturn at hI
  rw [hF] at hI
  dsimp only at hI
  obtain ⟨-, hI⟩ := hI
  obtain ⟨s1, entered, hE, -, last', ws, hs'⟩ := hI (by decide +kernel) (by decide +kernel)
  have hk : (taskIndex ((failBase returnInputsCase 200 inputsFailReport).s.tasks.set
      (Case.index returnInputsCase inputsFailReport)
      { (failBase returnInputsCase 200 inputsFailReport).s.tasks.getD (Case.index returnInputsCase inputsFailReport)
          default with wait := WaitAttestation }) "a").1 = 0 := by
    decide +kernel
  have hkept := entry_task_kept hE (by rw [LeavesFor_tasks, hF, hk]; dsimp only; decide +kernel)
  rw [hk] at hkept
  have hpt : pre.s.tasks = s1.tasks := by rw [hpre, hnil.1, hs']
  have hN : (pre.s.tasks.map (·.id)).Nodup := by rw [hids]; decide +kernel
  obtain ⟨-, -, -, -, m, -, hj⟩ := settle_moves_frame pre hN
  have hout : (badOut.1.tasks.getD 0 default).needs = ((settleAttestations pre).s.tasks.getD 0 default).needs :=
    congrArg (fun o : State × List Effect => (o.1.tasks.getD 0 default).needs) hS
  rw [hbad] at hout
  rw [hpt] at hj
  obtain ⟨hneeds, hline, hwait⟩ := hkept
  have hn : ¬ ((s1.tasks.getD 0 default).wait = WaitAttestation ∨ implements (s1.tasks.getD 0 default) = false) := by
    rintro (hw | hi)
    · rcases hwait with h | h
      · rw [h] at hw
        exact absurd hw (by decide +kernel)
      · rw [h] at hw
        exact absurd hw (by decide)
    · unfold implements at hi
      rw [hline] at hi
      exact absurd hi (by decide +kernel)
  rcases hj 0 with h1 | h1 | ⟨hp, -⟩ | hhold
  · rw [h1, hneeds] at hout
    exact absurd hout (by decide +kernel)
  · rw [h1] at hout
    dsimp only at hout
    rw [hneeds] at hout
    exact absurd hout (by decide +kernel)
  · rcases hp with hp | hp | hp
    · exact hn (Or.inl hp)
    · exact hn (Or.inr hp)
    · obtain ⟨-, -, hph⟩ := hp
      exact stepAt_not_accepting (by rw [hline]; decide +kernel) _ hph
  · have h1 := hhold.eq_of_not_ordinary (by rw [hpt]; exact hn)
    rw [h1, hpt] at hout
    dsimp only at hout
    rw [hneeds] at hout
    exact absurd hout (by decide +kernel)

/-- The statement with its cases read from doc.go refuses it too. -/
theorem badInput_refuted_rule : ¬ ValidReportAdvancesRule badInput := fun h =>
  badInput_refuted ((validReportAdvancesRule_iff badInput).1 h)

/-- info: 'Workflow.Faults.ReviewReportRefused.entry_task_kept' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms entry_task_kept
/-- info: 'Workflow.Faults.ReviewReportRefused.stepAt_not_accepting' depends on axioms: [propext] -/
#guard_msgs in #print axioms stepAt_not_accepting
/-- info: 'Workflow.Faults.ReviewReportRefused.bad_input_facts' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms bad_input_facts
/-- info: 'Workflow.Faults.ReviewReportRefused.badInput_refuted' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms badInput_refuted
/--
info: 'Workflow.Faults.ReviewReportRefused.badInput_refuted_rule' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms badInput_refuted_rule

end Workflow.Faults.ReviewReportRefused

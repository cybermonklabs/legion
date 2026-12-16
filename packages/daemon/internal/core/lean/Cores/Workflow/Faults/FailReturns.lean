import Cores.Workflow.SettleAttest

/-!
# FailReturns: three wrong fails, each refuted by clause 8 of `valid_report_advances`

doc.go "To return" and "To record a defect": a fail records a defect and moves its task on where no return can take its
work back; otherwise it returns the task to the place the report names, else to the first implementing step before it,
else to its own place, counting the round where its step runs again. Each planted step below is `Workflow.step` except
on one valid failed report of a plan that does not attest, where it takes the copy's output and changes one task field:

- `defectStays`: `Witness.defecting`'s fail records its defect but leaves task `d` at its place, where the rule moves it
  on to its review (`defect_stays_refuted`);
- `returnsHere`: the tester's fail at `at_ 3` runs the test again, where the rule returns the task to its
  implementation at place 2 (`returns_here_refuted`);
- `selfReturnUncounted`: `Witness.auditing`'s fail runs the audit again without counting the round
  (`uncounted_refuted`).

The `*_facts` theorems are the controls: the copy's own step does what each rule says on the same report.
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

/-- An entry leaves the entered task with the review rounds it enters with. -/
theorem entry_task_rounds {B : Stepping} {i : Nat} {T' : Task} {mb : Bool} {c : Handoff} {reason : String}
    {ended : Notice} {fresh : Bool} {suffix : List Effect} {s' : State} {effs : List Effect}
    (h : Entry B i T' mb c reason ended fresh suffix s' effs) (hi : i < B.s.tasks.length) :
    (s'.tasks.getD i default).rounds = T'.rounds := by
  have hw : ∀ X : Task, X.rounds = T'.rounds → ((B.s.tasks.set i X).getD i default).rounds = T'.rounds :=
    fun X hX => by rw [SettleFrame.getD_set_self hi]; exact hX
  have hwait : (if HoldPoint T' then { T' with retroHeldTold := [] } else T').rounds = T'.rounds := by split <;> rfl
  have hout : ∀ {next : State} {last : Core.EffectID} {ra : List AgentOccupant} {pre suf : List Effect},
      EntryOutput next last ra pre suf s' effs → s'.tasks = next.tasks :=
    fun ho => by rw [ho.1]
  unfold Entry at h
  dsimp only at h
  obtain ⟨h1, h2, h3, h4, h5, h6, h7⟩ := h
  cases hh : (retroHoldOf B.s T').2
  · cases hc : childrenHold B T' ended.phase
    · by_cases ha : (stepAt T' T'.«at»).1.phase = Accepting
      · rw [hout (h3 hh hc ha)]; exact hw _ rfl
      · refine by_prop (h4 hh hc ha)
          (fun hb => And.intro (h5 hh hc ha hb) (And.intro (h6 hh hc ha hb) (h7 hh hc ha hb)))
          (fun ho => by rw [hout ho]; exact hw _ hwait) (fun hr => ?_)
        obtain ⟨i5, i6, i7⟩ := hr
        refine by_bool i5 (fun ht => And.intro (i6 ht) (i7 ht)) (fun ho => by rw [hout ho]; exact hw _ hwait)
          (fun hr => ?_)
        obtain ⟨j6, j7⟩ := hr
        exact by_bool j6 j7 (fun ho => by rw [hout ho]; exact hw _ hwait) (fun ho => by rw [hout ho]; exact hw _ hwait)
    · rw [hout (h2 hh hc)]; exact hw _ rfl
  · rw [hout (h1 hh)]; exact hw _ rfl

/-! ## The defect recorded, its task left in place -/

def e1 : Event := NewReport 200 defectTester

def defectStays : State → Event → State × List Effect := plant defecting e1 fun t => { t with «at» := 1 }

theorem defect_facts :
    Valid defecting defectTester ∧ Failed defecting 200 defectTester ∧ defecting.attests = false ∧
    DefectAt (taken0 defecting 200 defectTester) (Case.index defecting defectTester) (failRt defecting defectTester) ∧
    Case.index defecting defectTester = 0 ∧
    0 < (defected (taken0 defecting 200 defectTester) 0).s.tasks.length ∧
    ¬ (Case.task defecting defectTester).«at» + 1 > Int64.ofNat (Case.task defecting defectTester).line.length ∧
    ((step defecting e1).1.tasks.getD 0 default).«at» = 2 := by
  decide +kernel

theorem defect_stays_refuted : ¬ ValidReportAdvances defectStays := by
  intro h
  obtain ⟨hv, hf, ha, hd, hidx, hlen, hnl, -⟩ := defect_facts
  have hc := h.at defecting 200 defectTester
  unfold ValidReportAdvancesAt at hc
  rw [show defectStays defecting (NewReport 200 defectTester) = _ from plant_at] at hc
  obtain ⟨-, -, -, -, -, -, -, -, -, -, -, -, -, c8, -⟩ := hc
  obtain ⟨-, hR⟩ := (c8 hv hf (by decide +kernel) (by decide +kernel)).1 ha
  have hE := ((hR.1 hd).2 hnl)
  rw [hidx] at hE
  have hat := entry_task_at hE hlen
  exact absurd hat (by decide +kernel)

/-! ## The work run again where an implementing step stands before it -/

def e2 : Event := NewReport 200 (tester VerdictFail)

def returnsHere : State → Event → State × List Effect := plant (at_ 3) e2 fun t => { t with «at» := 3 }

theorem return_facts :
    Valid (at_ 3) (tester VerdictFail) ∧ Failed (at_ 3) 200 (tester VerdictFail) ∧ (at_ 3).attests = false ∧
    ¬ DefectAt (taken0 (at_ 3) 200 (tester VerdictFail)) (Case.index (at_ 3) (tester VerdictFail))
      (failRt (at_ 3) (tester VerdictFail)) ∧
    Case.index (at_ 3) (tester VerdictFail) = 0 ∧ 0 < (taken0 (at_ 3) 200 (tester VerdictFail)).s.tasks.length ∧
    (counted (at_ 3) (tester VerdictFail)).1.«at» = 2 ∧
    ((step (at_ 3) e2).1.tasks.getD 0 default).«at» = 2 := by
  decide +kernel

theorem returns_here_refuted : ¬ ValidReportAdvances returnsHere := by
  intro h
  obtain ⟨hv, hf, ha, hd, hidx, hlen, hcnt, -⟩ := return_facts
  have hc := h.at (at_ 3) 200 (tester VerdictFail)
  unfold ValidReportAdvancesAt at hc
  rw [show returnsHere (at_ 3) (NewReport 200 (tester VerdictFail)) = _ from plant_at] at hc
  obtain ⟨-, -, -, -, -, -, -, -, -, -, -, -, -, c8, -⟩ := hc
  obtain ⟨-, hR⟩ := (c8 hv hf (by decide +kernel) (by decide +kernel)).1 ha
  obtain ⟨m, -, hE⟩ := (hR.2 hd).2
  unfold Enters EntersFrom at hE
  rw [hidx] at hE
  have hat := entry_task_at hE hlen
  simp only [SettleFrame.getD_set_self (show 0 < (step (at_ 3) e2).1.tasks.length by decide +kernel)] at hat
  change (3 : Int64) = (counted (at_ 3) (tester VerdictFail)).1.«at» at hat
  rw [hcnt] at hat
  exact absurd hat (by decide)

/-! ## The step run again without counting the round -/

def e3 : Event := NewReport 200 (auditor VerdictFail)

def selfReturnUncounted : State → Event → State × List Effect := plant auditing e3 fun t => { t with rounds := 0 }

theorem self_facts :
    Valid auditing (auditor VerdictFail) ∧ Failed auditing 200 (auditor VerdictFail) ∧ auditing.attests = false ∧
    ¬ DefectAt (taken0 auditing 200 (auditor VerdictFail)) (Case.index auditing (auditor VerdictFail))
      (failRt auditing (auditor VerdictFail)) ∧
    recounts auditing (auditor VerdictFail) = true ∧
    Case.index auditing (auditor VerdictFail) = 0 ∧ 0 < (taken0 auditing 200 (auditor VerdictFail)).s.tasks.length ∧
    (counted auditing (auditor VerdictFail)).1.rounds = 1 ∧
    ((step auditing e3).1.tasks.getD 0 default).rounds = 1 := by
  decide +kernel

theorem uncounted_refuted : ¬ ValidReportAdvances selfReturnUncounted := by
  intro h
  obtain ⟨hv, hf, ha, hd, -, hidx, hlen, hcnt, -⟩ := self_facts
  have hc := h.at auditing 200 (auditor VerdictFail)
  unfold ValidReportAdvancesAt at hc
  rw [show selfReturnUncounted auditing (NewReport 200 (auditor VerdictFail)) = _ from plant_at] at hc
  obtain ⟨-, -, -, -, -, -, -, -, -, -, -, -, -, c8, -⟩ := hc
  obtain ⟨-, hR⟩ := (c8 hv hf (by decide +kernel) (by decide +kernel)).1 ha
  obtain ⟨m, -, hE⟩ := (hR.2 hd).2
  unfold Enters EntersFrom at hE
  rw [hidx] at hE
  have hr := entry_task_rounds hE hlen
  simp only [SettleFrame.getD_set_self (show 0 < (step auditing e3).1.tasks.length by decide +kernel)] at hr
  change (0 : Int64) = (counted auditing (auditor VerdictFail)).1.rounds at hr
  rw [hcnt] at hr
  exact absurd hr (by decide)

/-- info: 'Workflow.Faults.FailReturns.entry_task_rounds' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms entry_task_rounds
/-- info: 'Workflow.Faults.FailReturns.defect_facts' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms defect_facts
/-- info: 'Workflow.Faults.FailReturns.defect_stays_refuted' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms defect_stays_refuted
/-- info: 'Workflow.Faults.FailReturns.return_facts' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms return_facts
/-- info: 'Workflow.Faults.FailReturns.returns_here_refuted' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms returns_here_refuted
/-- info: 'Workflow.Faults.FailReturns.self_facts' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms self_facts
/-- info: 'Workflow.Faults.FailReturns.uncounted_refuted' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms uncounted_refuted

end Workflow.Faults.FailReturns

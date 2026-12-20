import Cores.Workflow.Faults.RefusingAttestation
import Cores.Workflow.MergedNeverBack
import Cores.Workflow.Witnesses.RevokeInputs
import Cores.Workflow.Witnesses.OwnMainFailure
import Cores.Workflow.Rows.Inputs

/-!
# MergedFailureRefusedPlant: #10082's refusal of a failure of work on main, refuted by R7

Astra's review of cybermonklabs/legion#10082 (F3) found that its copy refused 409 FAILED_INPUTS_ON_MAIN a current
failure every task of which is on main, and a failure of the step's own task on main, recording nothing. INFRA-3570's
spec v129 R7 takes such a failure: it stands, records a defect of each such task, and the step's task goes on.

`refusing` is the copy's `step` with #10082's refusing `attestationOf` (`RefusingAttestation.refusingAttestationOf`)
planted: where the copy takes a report and #10082's rule 14c refuses it FAILED_INPUTS_ON_MAIN, it refuses as #10082 did.
`refutes` refutes it on Astra's F3 trace (`f3State`): `t`'s tester fails `a` and `c`, `a` on main by its own merged
pull request and `c` by the loader's ancestry fact. `refutes_own` refutes it where a task's own tester fails it, on main
by the ancestry fact (`Witnesses/OwnMainFailure`). `controls` shows the copy takes both reports where the plant refuses.
-/

namespace Workflow.Faults.MergedFailureRefusedPlant

open Workflow Workflow.Faults.RefusingAttestation Workflow.Witnesses.DoneInputs Workflow.Witnesses.RevokeInputs
  Workflow.MergedNeverBack

/-- #10082's rule 14c on the report of `e`. -/
def refusalOf (s : State) (e : Event) : List Attestation × String × String :=
  let r := e.report
  refusingAttestationOf s (Case.task s r) (Case.row s r) (Case.entry s r) r (Case.current s r) (Case.late s r)

/-- The copy's `step`, but a report it takes that #10082 refused FAILED_INPUTS_ON_MAIN is refused, nothing recorded. -/
def refusing (s : State) (e : Event) : State × List Effect :=
  let out := step s e
  if e.kind == EventReport && out.2.all (fun f => f.kind != EffectRefuse) &&
      (refusalOf s e).2.1 == "FAILED_INPUTS_ON_MAIN" then
    refuse { s, effects := [], «at» := e.«at» } 409 (refusalOf s e).2.1 (refusalOf s e).2.2
  else out

/-- A step that answers with a refusal where R7's premises hold breaks R7's guarantee: the failure must stand, and no
refusal stands with it (`MergedFailureStands`, its first clause). -/
theorem refuted_at {P : State → Event → State × List Effect} {s : State} {e : Event} (hc : Rows.Contract s)
    (he : e.kind = EventReport) (hT : Workflow.Taken s e.report) (hC : Workflow.Current s e.report)
    (hl : Case.late s e.report = false) (hsr : SortedUniqueRows s) (hse : SortedUniqueEvidence s)
    (hn : reportedFailureNames s e.report ≠ [])
    (hall : ∀ id ∈ reportedFailureNames s e.report, onMain (taskOf s.tasks id).1 = true)
    (hr : (P s e).2.any (fun f => f.kind == EffectRefuse) = true) : ¬ StepMergedNeverBack P := by
  intro h
  have hS := (h s e hc).2 he hT hC hl hsr hse hn hall
  have href := hS.1.1
  obtain ⟨f, hf, hk⟩ := List.any_eq_true.1 hr
  exact href f hf (by simpa using hk)

/-- Astra's F3: `a` on main by its own merged pull request, `c` by the ancestry fact; `t`'s tester fails both. -/
def f3State : State :=
  let s := inputs TaskDone TaskDone PullRequestMerged ""
  { s with tasks := s.tasks.set 1 { s.tasks.getD 1 default with passedHeadOnMain := true } }

def f3Event : Event := NewReport 200 tReport

def ownState : State := Workflow.Witnesses.OwnMainFailure.state
def ownEvent : Event := NewReport 200 Workflow.Witnesses.OwnMainFailure.failure

/-- On Astra's F3 trace the premises of R7 hold, and #10082's rule refuses the report where the copy takes it: the copy
records a defect of `a` and of `c` and refuses nothing. -/
theorem controls_f3 :
    Rows.Contract f3State ∧ Workflow.Taken f3State tReport ∧ Workflow.Current f3State tReport ∧
    Case.late f3State tReport = false ∧ SortedUniqueRows f3State ∧ SortedUniqueEvidence f3State ∧
    reportedFailureNames f3State tReport = ["a", "c"] ∧
    onMainByOwnPullRequest (taskOf f3State.tasks "a").1 = true ∧
    onMainByOwnPullRequest (taskOf f3State.tasks "c").1 = false ∧ (taskOf f3State.tasks "c").1.passedHeadOnMain = true ∧
    (refusalOf f3State f3Event).2 = ("FAILED_INPUTS_ON_MAIN", refusingOnMainWords "t" ["a", "c"]) ∧
    (step f3State f3Event).2.all (fun f => f.kind != EffectRefuse) = true ∧
    ((step f3State f3Event).2.filter (fun f => f.kind == EffectRecordDefect)).map (fun f => f.defect.task) =
      ["a", "c"] := by
  unfold Rows.Contract Rows.ImplementsAtSteps
  decide +kernel

/-- Where a task's own tester fails it, on main by the ancestry fact, the premises of R7 hold, and #10082's rule refuses
the report where the copy takes it: the copy records the defect of `a` and refuses nothing. -/
theorem controls_own :
    Rows.Contract ownState ∧ Workflow.Taken ownState Workflow.Witnesses.OwnMainFailure.failure ∧
    Workflow.Current ownState Workflow.Witnesses.OwnMainFailure.failure ∧
    Case.late ownState Workflow.Witnesses.OwnMainFailure.failure = false ∧
    SortedUniqueRows ownState ∧ SortedUniqueEvidence ownState ∧
    reportedFailureNames ownState Workflow.Witnesses.OwnMainFailure.failure = ["a"] ∧
    (refusalOf ownState ownEvent).2 = ("FAILED_INPUTS_ON_MAIN", refusingOwnOnMainWords "a") ∧
    (step ownState ownEvent).2.all (fun f => f.kind != EffectRefuse) = true ∧
    ((step ownState ownEvent).2.filter (fun f => f.kind == EffectRecordDefect)).map (fun f => f.defect.task) =
      ["a"] := by
  unfold Rows.Contract Rows.ImplementsAtSteps
  decide +kernel

/-- The plant refuses both reports. -/
theorem plant_refuses :
    (refusing f3State f3Event).2.map (·.kind) = [EffectRefuse] ∧
    (refusing ownState ownEvent).2.map (·.kind) = [EffectRefuse] := by
  decide +kernel

/-- R7 refutes the plant on Astra's F3 trace: the failure of `a` and `c`, both on main, must stand, not be refused. -/
theorem refutes : ¬ StepMergedNeverBack refusing := by
  intro h
  obtain ⟨hc, hT, hC, hl, hsr, hse, hn, -⟩ := controls_f3
  have hn' : reportedFailureNames f3State f3Event.report = ["a", "c"] := hn
  have hS := (h f3State f3Event hc).2 rfl hT hC hl hsr hse (by rw [hn']; decide) (by rw [hn']; decide +kernel)
  have href := hS.1.1
  have hk := plant_refuses.1
  cases hout : (refusing f3State f3Event).2 with
  | nil => rw [hout] at hk; cases hk
  | cons f l =>
    rw [hout] at hk
    simp only [List.map_cons, List.cons.injEq] at hk
    exact href f (by rw [hout]; exact List.mem_cons_self) hk.1

/-- R7 refutes the plant where a task's own tester fails it, on main by the ancestry fact. -/
theorem refutes_own : ¬ StepMergedNeverBack refusing := by
  intro h
  obtain ⟨hc, hT, hC, hl, hsr, hse, hn, -⟩ := controls_own
  have hn' : reportedFailureNames ownState ownEvent.report = ["a"] := hn
  have hS := (h ownState ownEvent hc).2 rfl hT hC hl hsr hse (by rw [hn']; decide) (by rw [hn']; decide +kernel)
  have href := hS.1.1
  have hk := plant_refuses.2
  cases hout : (refusing ownState ownEvent).2 with
  | nil => rw [hout] at hk; cases hk
  | cons f l =>
    rw [hout] at hk
    simp only [List.map_cons, List.cons.injEq] at hk
    exact href f (by rw [hout]; exact List.mem_cons_self) hk.1

/--
info: 'Workflow.Faults.MergedFailureRefusedPlant.controls_f3' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms controls_f3
/--
info: 'Workflow.Faults.MergedFailureRefusedPlant.controls_own' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms controls_own
/--
info: 'Workflow.Faults.MergedFailureRefusedPlant.plant_refuses' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms plant_refuses
/-- info: 'Workflow.Faults.MergedFailureRefusedPlant.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes
/-- info: 'Workflow.Faults.MergedFailureRefusedPlant.refutes_own' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes_own

end Workflow.Faults.MergedFailureRefusedPlant

import Cores.Workflow.C5

namespace Workflow.Faults.OpenOnResend

def insertOpen (opened : Effect) : List Effect → List Effect
  | [] => []
  | f :: rest =>
    if f.kind == EffectOweEntry && f.owe.resent then f :: opened :: rest.map (fun g => { g with id := g.id + 1 })
    else f :: insertOpen opened rest

def step (s : State) (e : Event) : State × List Effect :=
  let (s', effects) := Workflow.step s e
  match effects.find? (fun f => f.kind == EffectOweEntry && f.owe.resent) with
  | none => (s', effects)
  | some f =>
    let opened : Effect := { (default : Effect) with
      id := f.id + 1, kind := EffectOpen
      «open» := { kind := ObligationStep, subject := subjectOf s'.issue f.owe.task f.owe.place f.owe.role f.owe.entry,
                  episode := f.id, owner := s'.owner, workLimit := Core.DeliverBound, «until» := 0 } }
    ({ s' with lastEffect := s'.lastEffect + 1 }, insertOpen opened effects)

open C5Witness in
theorem refutes_resend : ¬ ResendOpensNothing step := by
  intro h
  let s := (Workflow.step reentered (NewReport 200 staleTester)).1
  exact h s (NewReport 200 staleTester) 0 (by decide) (by decide) (by decide) (by decide) (by decide)

theorem refutes_open_once : ¬ OpenOnce step := by
  intro h
  apply refutes_resend
  intro s e
  dsimp only
  intro i hi hk hr hnext hopen
  obtain ⟨j, hj, o, hji, hex, _⟩ := (h s e).2.1 (i + 1) hnext hopen
  have hj0 : j = i := by omega
  subst j
  have ha : (step s e).2[i].kind ≠ EffectAwaitAgent := by
    rcases hk with hk | hk <;> rw [hk] <;> decide
  have hf : (step s e).2[i].kind ≠ EffectReadForward := by
    rcases hk with hk | hk <;> rw [hk] <;> decide
  have hn : expects s ((step s e).2[i]'hj) = none := by simp [expects, hr, ha, hf]
  rw [hn] at hex
  cases hex

/-- info: 'Workflow.Faults.OpenOnResend.refutes_open_once' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes_open_once

open C5Witness in
theorem refutes : ¬ RefusedAgainOpensNothing step := by
  intro h
  have hopen : (step (step reentered (NewReport 200 staleTester)).1 (NewReport 200 staleTester)).2.any
      (fun f => f.kind == EffectOpen) = true := by
    decide
  obtain ⟨f, hf, hk⟩ := List.any_eq_true.mp hopen
  exact h reentered (NewReport 200 staleTester) rfl (by decide) f hf (beq_iff_eq.mp hk)


/-- info: 'Workflow.Faults.OpenOnResend.refutes_resend' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes_resend
/-- info: 'Workflow.Faults.OpenOnResend.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes

end Workflow.Faults.OpenOnResend

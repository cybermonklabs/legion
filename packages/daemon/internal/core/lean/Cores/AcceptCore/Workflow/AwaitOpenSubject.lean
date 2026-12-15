import Cores.AcceptCore.Workflow.AwaitStartState

/-!
# The held start's `Open` under another task's subject: `AwaitAgentHoldsStart` misses it, `OpenOnce` catches it

doc.go:301-305: a held start's open has "Kind "start" ..., Subject "<issue>/<task>/<place>/<role>/agent-wait",
Episode the await_agent effect's id, WorkLimit core.StartBound ... Owner is the issue's Owner; Until is 0".
`AwaitAgentHoldsStart` (`C5Answers.lean:31-42`) names the open's kind, episode, owner and work limit, not its subject
or its until; `AwaitAgentOpensOneStart` (`C5.lean:3838-3842`) names kind, owner and work limit. `wrongSubject` is
`Workflow.step` except at one `AwaitAgent` (`AwaitStartState.sA`, `eA`): its `Open` names task `z`'s subject. It
satisfies both statements (`holds_start`, `opens_one_start`); `OpenOnce` rejects it (`open_once_refuted`), since
`expects` (`C5.lean:85-95`) pins the whole open after each `await_agent`, subject and until included. So the
entry states the subject and the until, through `OpenOnce`, not through the statements of the `AwaitAgent`.
-/

namespace AccCoreWf.AwaitOpenSubject

open Workflow AccCoreWf.AwaitStartState

def gA : Effect := (step sA eA).2.getD 0 default
def fA : Effect := (step sA eA).2.getD 1 default

/-- The copy's `Open`, under task `z`'s subject. -/
def fWrong : Effect := { fA with «open» := { fA.open with subject := "L-7/z/2/implementer/agent-wait" } }

def wrongSubject (s : State) (e : Event) : State × List Effect :=
  if s = sA ∧ e = eA then ((step s e).1, [gA, fWrong]) else step s e

theorem other {s : State} {e : Event} (h : ¬ (s = sA ∧ e = eA)) : wrongSubject s e = step s e := by
  simp only [wrongSubject, h, ↓reduceIte]

theorem at_point : wrongSubject sA eA = ((step sA eA).1, [gA, fWrong]) := by
  simp only [wrongSubject, and_self, ↓reduceIte]

/-- The case: the copy emits `await_agent` and its `Open` under `a`'s subject; `wrongSubject` the same `await_agent`
and the `Open` under `z`'s. -/
theorem case_facts :
    (step sA eA).2 = [gA, fA] ∧ fA.open.subject = "L-7/a/2/implementer/agent-wait" ∧
    fWrong.open.subject = "L-7/z/2/implementer/agent-wait" := by
  decide +kernel

theorem holds_start : AwaitAgentHoldsStart wrongSubject := by
  intro s e he hd t ht hid hat hrun hok hrole hphase hclaim hfree
  by_cases h : s = sA ∧ e = eA
  · obtain ⟨rfl, rfl⟩ := h
    rw [at_point, hid, hat]
    decide +kernel
  · rw [other h]
    exact await_agent_holds_start s e he hd t ht hid hat hrun hok hrole hphase hclaim hfree

theorem opens_one_start : AwaitAgentOpensOneStart wrongSubject := by
  intro s e he
  by_cases h : s = sA ∧ e = eA
  · obtain ⟨rfl, rfl⟩ := h
    rw [at_point]
    decide +kernel
  · rw [other h]
    exact await_agent_opens_one_start s e he

theorem open_once_refuted : ¬ OpenOnce wrongSubject := by
  intro h
  have h0 := h sA eA
  dsimp only at h0
  rw [at_point] at h0
  obtain ⟨g, hg, -, hgo⟩ := h0.1 0 (by decide) fA.open (by decide +kernel)
  simp only [List.getElem?_cons_succ, List.getElem?_cons_zero, Option.some.injEq] at hg
  subst hg
  exact absurd hgo (by decide +kernel)

/-- info: 'AccCoreWf.AwaitOpenSubject.case_facts' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms case_facts
/-- info: 'AccCoreWf.AwaitOpenSubject.holds_start' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms holds_start
/-- info: 'AccCoreWf.AwaitOpenSubject.opens_one_start' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms opens_one_start
/-- info: 'AccCoreWf.AwaitOpenSubject.open_once_refuted' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms open_once_refuted

end AccCoreWf.AwaitOpenSubject

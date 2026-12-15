import Cores.Workflow.Proofs
import Cores.Acceptance.Workflow.Transport

/-!
# An entry into the owner's acceptance that forgets another task's held start

doc.go:109-110: "The runner keeps a core-owned await_agent until its Close or Moot". `EntryForgetsHeldStart`
(042db34d) closed this for the entry paths that end in `EntryOutput` (`Proofs.lean:517-519`), whose last conjunct
pins the output's agent waits: the busy entry (`Proofs.lean:601-627`), the merge taken (628-637), the merge into the
issue base (638-642) and the ready entry (643-661). Three paths of `Entry` do not end in `EntryOutput` and state no
agent waits: the retro hold (571-576), the wait on open children (577-594) and the owner's acceptance (595-600).
Nor does the move past the last place (`AdvancesFrom`, 705-707).

`s0`: task `a` waits at reviewing for its reviewer, whom task `b` holds, under a held start (as in
`EntryForgetsHeldStart`), and `b`'s line is its reviewer's step then the owner's acceptance; `b`'s reviewer's row
approves the pull request's head. `broken` is `Workflow.step` except on one input, `b`'s reviewer's valid passing
report, which moves `b` on into its accepting place as the copy does and then empties `agentWaiters`, emitting no
moot. It satisfies `ValidReportAdvances` (`satisfies_report`) and every statement of `Transport.AllC5`
(`satisfies_c5`). After the copy's step, `a`'s held start starts at its work point (`close`, then `owe_task`); after
`broken`, the same work point does nothing, and the start obligation opened for it never closes (`held_start_lost`).
-/

namespace AccCoreWf.AwaitAcceptForgets

open Workflow Workflow.Witness

def busyAccept : State :=
  { at_ 3 with tasks := (at_ 3).tasks ++
      [{ (default : Task) with
          id := "b", «at» := 1, state := TaskRunning,
          line := [stepOf Reviewing Reviewer "v", stepOf Accepting Architect "o"] }] }

def s0 : State :=
  { (step busyAccept (NewReport 200 (tester VerdictPass))).1 with
    rows := (step busyAccept (NewReport 200 (tester VerdictPass))).1.rows ++
      [{ (default : Row) with task := "b", place := 1, role := Reviewer, decision := approved }] }

def rb : Report := { reviewer with key := "Reviewer-b", task := "b" }
def e0 : Event := NewReport 300 rb

def broken (s : State) (e : Event) : State × List Effect :=
  if s = s0 ∧ e = e0 then ({ (step s e).1 with agentWaiters := [] }, (step s e).2) else step s e

/-- The case: `b`'s reviewer's report is valid and passes on a plan that does not attest, and spends its key; it moves
`b` into its accepting place (place 2), whose entry keeps a run of the architect and owes nothing; `a`'s held start is
the one wait, and the copy keeps it. -/
theorem case_facts : Valid s0 rb ∧ Passing s0 300 rb ∧ s0.attests = false ∧
    (step s0 e0).1.applied ≠ s0.applied ∧ s0.agentWaiters.map (·.task) = ["a"] ∧
    (step s0 e0).1.agentWaiters = s0.agentWaiters ∧ ((step s0 e0).1.tasks.getD 1 default).«at» = 2 ∧
    (stepAt ((step s0 e0).1.tasks.getD 1 default) 2).1.phase = Accepting ∧
    (step s0 e0).2.all (fun f => f.kind != EffectMoot && f.kind != EffectOweTask) = true := by
  decide +kernel

theorem broken_other {s : State} {e : Event} (h : ¬ (s = s0 ∧ e = e0)) : broken s e = step s e := by
  simp only [broken, h, ↓reduceIte]

theorem satisfies_report : ValidReportAdvances broken := by
  intro s t r
  by_cases h : s = s0 ∧ NewReport t r = e0
  · obtain ⟨hs, he⟩ := h
    have ht : t = 300 := congrArg Event.at he
    have hr : r = rb := congrArg Event.report he
    subst hs ht hr
    have hc := valid_report_advances s0 300 rb
    have hb : broken s0 (NewReport 300 rb) = ({ (step s0 e0).1 with agentWaiters := [] }, (step s0 e0).2) := by
      simp only [broken, e0, and_self, ↓reduceIte]
    unfold ValidReportAdvancesAt at hc ⊢
    rw [hb]
    obtain ⟨c1, c2, c3, c4, c5, c6, c7, c8, c9, c10, c11, c12, c13, c14, c15, c16, c17, c18, c19, c20, c21, c22,
      c23, c24, c25, c26, c27, c28, c29, c30, c31, c32, c33, c34, c35, c36⟩ := hc
    refine ⟨?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_,
      ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_⟩
    all_goals first
      | exact fun h => absurd h (by decide +kernel)
      | exact fun _ h => absurd h (by decide +kernel)
      | exact fun _ _ h => absurd h (by decide +kernel)
      | exact fun _ _ _ h => absurd h (by decide +kernel)
      | skip
    · intro hv hst
      refine ⟨fun ha => ?_, fun ha => absurd ha (by decide)⟩
      obtain ⟨hT, hA⟩ := (c13 hv hst).1 ha
      refine ⟨hT, ?_⟩
      unfold Advances AdvancesFrom EntersFrom Entry at hA ⊢
      dsimp only at hA ⊢
      obtain ⟨-, -, a3⟩ := hA
      refine ⟨fun h => absurd h (by decide +kernel), fun _ h => absurd h (by decide +kernel), fun hn hl => ?_⟩
      obtain ⟨-, -, e3, -, -, -, -⟩ := a3 hn hl
      exact ⟨fun h => absurd h (by decide +kernel), fun _ h => absurd h (by decide +kernel), e3,
        fun _ _ h => (h (by decide +kernel)).elim, fun _ _ h => (h (by decide +kernel)).elim,
        fun _ _ h => (h (by decide +kernel)).elim, fun _ _ h => (h (by decide +kernel)).elim⟩
    · exact c23
  · have heq : broken s (NewReport t r) = step s (NewReport t r) := broken_other h
    have hc := valid_report_advances s t r
    unfold ValidReportAdvancesAt at hc ⊢
    rw [heq]
    exact hc

theorem satisfies_c5 : AccWf.Transport.AllC5 broken := by
  refine AccWf.Transport.c5_of_report_state broken (fun s e hk => broken_other fun h => hk (by rw [h.2]; rfl))
    (fun s e => ?_) (fun s e => ?_) (fun s e ha => broken_other fun h => ?_)
  · by_cases h : s = s0 ∧ e = e0
    · simp only [broken, h, and_self, ↓reduceIte]
    · rw [broken_other h]
  · by_cases h : s = s0 ∧ e = e0
    · simp only [broken, h, and_self, ↓reduceIte]
    · rw [broken_other h]
  · obtain ⟨rfl, rfl⟩ := h
    exact case_facts.2.2.2.1 ha

/-- The work point of `a`'s held start, after `b`'s report. -/
def startPointA : Event := NewWorkPoint 400 "start" "L-7/a/4/reviewer/agent-wait" 1

/-- After the copy's step, `a`'s held start closes `started` and `a`'s reviewer is owed at its work point; after
`broken`, nothing happens there. -/
theorem held_start_lost :
    (step (step s0 e0).1 startPointA).2.any
      (fun f => f.kind == EffectClose && f.close.kind == "start" && f.close.outcome == Core.Started) = true ∧
    (step (step s0 e0).1 startPointA).2.any (fun f => f.kind == EffectOweTask) = true ∧
    step (broken s0 e0).1 startPointA = ((broken s0 e0).1, []) := by
  decide +kernel

/-! ## The axioms check -/

/-- info: 'AccCoreWf.AwaitAcceptForgets.case_facts' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms case_facts
/-- info: 'AccCoreWf.AwaitAcceptForgets.satisfies_report' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms satisfies_report
/-- info: 'AccCoreWf.AwaitAcceptForgets.satisfies_c5' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms satisfies_c5
/-- info: 'AccCoreWf.AwaitAcceptForgets.held_start_lost' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms held_start_lost

end AccCoreWf.AwaitAcceptForgets

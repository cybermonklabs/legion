import Cores.Workflow.C5Settle
import Cores.Workflow.SettleRules
import Cores.Workflow.SettlePasses

/-!
# A run end that ends a run that is not over is no `SettleStart` and no `Settle`

doc.go "A Settle" and "A SettleStart": a `Settle`, and a `SettleStart`, end each run of `OpenRuns` that is over (another
generation, a task no longer in the state or standing in no step at the run's place, a linger, or, for a `SettleStart`,
the place starting again), and moot as run end only the tasks owed for such a run. A run whose task stands in its step
is not over and is not ended.

`broken` is the copy's `step` with one change at two inputs, the `SettleStart` of `a`'s place 2 (`e0`) and a `Settle`
(`eS`) of `s0` (`SettleRules.startState` with `b`'s current run owed): the run end also ends `b`'s run of place 1,
which is not over (`b` stands in that step), mooting `b`'s owed task as run end and writing its stopped `end_step`, as
the copy's run end ends a run that is over (`SettleRules.endRun`). `facts` is the control: the copy keeps `b`'s run
open and `b` owed at both events.

`settle_start_runs_end` and `settle_passes`, stated over a step function as `SettleStartRunsEnd` and `SettlePassesAt`
and proved for `step` (`settle_start_runs_end_step`, `settle_passes_step`), reject `broken` (`runs_end_rejects`,
`settle_passes_rejects`). The C5 statements over a step function that read a run's end do not: `broken` meets
`MootOnlyAtWithdrawal`, `SettleStartOnlyEnds`, `SettleStartLeavesNothingOwed` and `SettleRunEndOwes` (`moot_only`,
`only_ends`, `nothing_owed`, `run_end_owes`), since none of them reads whether the run was over.
-/

namespace Workflow.Acceptance.Settle.SettleRunEndNotOver

open Workflow SettleRules

/-- The task owed for `b`'s current run: its implementer's entry 2 at place 1, owed by effect 6. -/
def bOwed : Owed := { effect := 6, claim := "j", task := "b", place := 1, role := Implementer, entry := 2 }

/-- `startState` with `b`'s current run owed. -/
def s0 : State := { startState with owed := startState.owed ++ [bOwed] }

/-- The `SettleStart` of `a`'s place 2. -/
def e0 : Event := NewSettleStart 300 "a" 2

/-- A `Settle`. -/
def eS : Event := NewSettle 300

/-- `b`'s run: Generation 3, place 1, entry 2; `b` stands at place 1. -/
def bRun : OpenRun := s0.openRuns.getD 2 default

/-- The copy's step at `e`, then `b`'s run ended as the run end ends a run that is over: its owed task mooted as run
end, then its `end_step`, stopped; it leaves `OpenRuns`. -/
def endsB (e : Event) : State × List Effect :=
  let c := step s0 e
  let r := endRun s0.issue (c.2, c.1.owed, c.1.lastEffect) bRun
  ({ c.1 with openRuns := c.1.openRuns.filter (· != bRun), owed := r.2.1, lastEffect := r.2.2 }, r.1)

open Classical in
/-- The copy's `step`, but at `(s0, e0)` and `(s0, eS)`, where it also ends `b`'s run. -/
noncomputable def broken (s : State) (e : Event) : State × List Effect :=
  if s = s0 ∧ (e = e0 ∨ e = eS) then endsB e else step s e

theorem broken_at {e : Event} (h : e = e0 ∨ e = eS) : broken s0 e = endsB e := by
  unfold broken
  rw [ite_eq_left ⟨rfl, h⟩]

theorem broken_other {s : State} {e : Event} (h : ¬ (s = s0 ∧ (e = e0 ∨ e = eS))) : broken s e = step s e := by
  unfold broken
  rw [ite_eq_right h]

/-- The moots of `b`'s owed task as run end, and the `end_step`s of `b`'s run, stopped, that the planted run end adds
at each event. -/
def bMoot : Effect := { mootOf s0.issue Core.RunEnd bOwed with id := 11 }
def bEnd : Effect := { endOf bRun with id := 12 }
def bMootS : Effect := { mootOf s0.issue Core.RunEnd bOwed with id := 9 }
def bEndS : Effect := { endOf bRun with id := 10 }

/-- Controls: `b`'s run is not over for the `SettleStart` of `a`'s place 2, nor for a `Settle`; at both the copy keeps
it open and keeps `b` owed. The planted step adds the moot of `b`'s owed task and `b`'s `end_step`, and leaves owed
only the tester's task of `a`, owed for a run of another role. -/
theorem facts :
    ¬ RunOver s0 (some e0.starting) bRun ∧ ¬ RunOver s0 none bRun ∧ bRun.task = "b" ∧ bRun.place = 1 ∧
    bRun.entry = 2 ∧ bOwed ∈ s0.owed ∧
    bRun ∈ (step s0 e0).1.openRuns ∧ bOwed ∈ (step s0 e0).1.owed ∧
    bRun ∈ (step s0 eS).1.openRuns ∧ bOwed ∈ (step s0 eS).1.owed ∧
    (endsB e0).1.openRuns = [] ∧ (endsB e0).1.owed = [] ∧ (endsB e0).2 = (step s0 e0).2 ++ [bMoot, bEnd] ∧
    (endsB eS).1.owed = [s0.owed.getD 0 default] ∧ (endsB eS).2 = (step s0 eS).2 ++ [bMootS, bEndS] ∧
    (∀ g ∈ (endsB eS).2, ¬ ((s0.owed.getD 0 default).task = g.step.task ∧
      (s0.owed.getD 0 default).role = g.step.role ∧ (s0.owed.getD 0 default).entry = g.step.entry)) := by
  decide +kernel

theorem ne_events : eS ≠ e0 := fun h => absurd (congrArg Event.kind h) (by decide)

/-- `broken` meets C5 (c): each moot comes at a withdrawing event, by the cause of its word. -/
theorem moot_only : MootOnlyAtWithdrawal broken := by
  intro s e f hf hk
  by_cases h : s = s0 ∧ (e = e0 ∨ e = eS)
  · obtain ⟨rfl, he⟩ := h
    rw [broken_at he] at hf ⊢
    rcases he with rfl | rfl
    · rw [facts.2.2.2.2.2.2.2.2.2.2.2.2.1] at hf ⊢
      refine ⟨by unfold Withdrawing; decide, ?_⟩
      rcases List.mem_append.mp hf with hc | hx
      · exact MootOK.mono (fun g hg => List.mem_append_left _ hg) (moot_only_at_withdrawal s0 e0 f hc hk).2
      · simp only [List.mem_cons, List.not_mem_nil, or_false] at hx
        rcases hx with rfl | rfl
        · exact Or.inl ⟨bOwed, Or.inl facts.2.2.2.2.2.1, rfl,
            Or.inr (Or.inl ⟨rfl, by unfold RunEnded; decide +kernel⟩)⟩
        · exact absurd hk (by decide)
    · rw [facts.2.2.2.2.2.2.2.2.2.2.2.2.2.2.1] at hf ⊢
      refine ⟨by unfold Withdrawing; decide, ?_⟩
      rcases List.mem_append.mp hf with hc | hx
      · exact MootOK.mono (fun g hg => List.mem_append_left _ hg) (moot_only_at_withdrawal s0 eS f hc hk).2
      · simp only [List.mem_cons, List.not_mem_nil, or_false] at hx
        rcases hx with rfl | rfl
        · exact Or.inl ⟨bOwed, Or.inl facts.2.2.2.2.2.1, rfl,
            Or.inr (Or.inl ⟨rfl, by unfold RunEnded; decide +kernel⟩)⟩
        · exact absurd hk (by decide)
  · rw [broken_other h] at hf ⊢
    exact moot_only_at_withdrawal s e f hf hk

/-- `broken` meets `SettleStartOnlyEnds`: at a `SettleStart` it emits only run-end moots and stopped `end_step`s. -/
theorem only_ends : SettleStartOnlyEnds broken := by
  intro s e he f hf
  by_cases h : s = s0 ∧ (e = e0 ∨ e = eS)
  · obtain ⟨rfl, hev⟩ := h
    rcases hev with rfl | rfl
    · rw [broken_at (Or.inl rfl), facts.2.2.2.2.2.2.2.2.2.2.2.2.1] at hf
      rcases List.mem_append.mp hf with hc | hx
      · exact settle_start_only_ends s0 e0 he f hc
      · simp only [List.mem_cons, List.not_mem_nil, or_false] at hx
        rcases hx with rfl | rfl
        · exact Or.inl ⟨rfl, rfl, rfl⟩
        · exact Or.inr ⟨rfl, rfl⟩
    · exact absurd he (by decide)
  · rw [broken_other h] at hf
    exact settle_start_only_ends s e he f hf

/-- `broken` meets `SettleStartLeavesNothingOwed`: no task stays owed for a run it ended. -/
theorem nothing_owed : SettleStartLeavesNothingOwed broken := by
  intro s e he g hg hk hpos hnr o ho
  by_cases h : s = s0 ∧ (e = e0 ∨ e = eS)
  · obtain ⟨rfl, hev⟩ := h
    rcases hev with rfl | rfl
    · rw [broken_at (Or.inl rfl), facts.2.2.2.2.2.2.2.2.2.2.2.1] at ho
      simp at ho
    · exact absurd he (by decide)
  · rw [broken_other h] at hg ho
    exact settle_start_leaves_nothing_owed s e he g hg hk hpos hnr o ho

/-- `broken` meets `SettleRunEndOwes`: after its `Settle` no task is owed for a run it ended. -/
theorem run_end_owes : SettleRunEndOwes broken := by
  intro s e he i g hg hk hr hpos o ho hfor
  by_cases h : s = s0 ∧ (e = e0 ∨ e = eS)
  · obtain ⟨rfl, hev⟩ := h
    rcases hev with rfl | rfl
    · exact absurd he (by decide)
    · rw [broken_at (Or.inr rfl)] at hg ho
      rw [facts.2.2.2.2.2.2.2.2.2.2.2.2.2.1] at ho
      simp only [List.mem_singleton] at ho
      subst ho
      exact absurd hfor (facts.2.2.2.2.2.2.2.2.2.2.2.2.2.2.2 g (List.mem_of_getElem? hg))
  · rw [broken_other h] at hg ho ⊢
    exact settle_run_end_owes s e he i g hg hk hr hpos o ho hfor

/-- `settle_start_runs_end` over a step function rejects `broken`: at `e0` the rule's run end writes three effects,
`broken` five. -/
theorem runs_end_rejects : ¬ SettleStartRunsEnd broken := by
  intro h
  obtain ⟨B, hB, hS⟩ := h.at_newSettleStart s0 300 "a" 2
  have he : NewSettleStart 300 "a" 2 = e0 := rfl
  rw [he, broken_at (Or.inl rfl)] at hS
  have h1 : (endsB e0).2.length = 5 := by decide +kernel
  have h2 : (runEnds s0 [] (some { task := "a", place := 2 })).1.length = 3 := by decide +kernel
  have h3 := congrArg (fun p => p.2.length) hS
  simp only at h3
  rw [hB] at h3
  simp only [List.nil_append] at h3
  omega

/-- `settle_passes` over a step function rejects `broken`: on `s0`, which does not attest and holds no task at its
retro, the rule's `Settle` writes one effect, `broken` three. -/
theorem settle_passes_rejects : ¬ SettlePassesAt broken := by
  intro h
<<<<<<< HEAD
  obtain ⟨A, B, C, D, E, F, hA, hB, hC, hD, hE, hF, hS⟩ := h.at_newSettle s0 300 (by decide)
||||||| 78952305fa53
  obtain ⟨A, B, C, D, hA, hB, hC, hD, hS⟩ := h.at_newSettle s0 300 (by decide)
  have hK := hA.kept
=======
  obtain ⟨R, A, B, C, D, hR0, hA, hB, hC, hD, hS⟩ := h.at_newSettle s0 300 (by decide)
  rw [show R = releaseVerifying { s := s0, effects := [], «at» := 300 } from hR0,
    releaseVerifying_of_none _ (by decide +kernel)] at hA
  have hK := hA.kept
>>>>>>> origin/main
  have hA0 : A = { s := s0, effects := [], «at» := 300 } := hA.idle (Or.inl rfl)
  subst hA0
  have hB0 : B = endOverRuns { s := s0, effects := [], «at» := 300 } none :=
    hB.trans (runsEnded_endOverRuns _ none).symm
  subst B
  have hC0 : C = releaseHeldRetro (endOverRuns { s := s0, effects := [], «at» := 300 } none) :=
    SettlePasses.HeldReleased.unique hC (SettlePasses.heldReleased_releaseHeldRetro _ (by decide +kernel))
  subst C
  have hD0 : D = joinCarried (releaseHeldRetro (endOverRuns { s := s0, effects := [], «at» := 300 } none)) := by
    have hc := SettleKeeps.joinedAgain_joinCarried
      (releaseHeldRetro (endOverRuns { s := s0, effects := [], «at» := 300 } none))
    cases hl : (releaseHeldRetro (endOverRuns { s := s0, effects := [], «at» := 300 } none)).s.lingers
    · exact (hD.2 hl).trans (hc.2 hl).symm
    · exact (hD.1 hl).trans (hc.1 hl).symm
  subst D
  have hDa : (joinCarried (releaseHeldRetro (endOverRuns { s := s0, effects := [], «at» := 300 } none))).s.attests =
      false := by decide +kernel
  rw [returnLacking_not_attests hDa] at hE
  have hE0 := hE.eq_of_not_attests hDa
  subst E
  have hF0 : F = endOverRuns
      (joinCarried (releaseHeldRetro (endOverRuns { s := s0, effects := [], «at» := 300 } none))) none :=
    hF.trans (runsEnded_endOverRuns _ none).symm
  subst F
  have he : NewSettle 300 = eS := rfl
  rw [he, broken_at (Or.inr rfl)] at hS
  have hlen := congrArg (fun p => p.2.length) hS
  exact absurd hlen (by decide +kernel)

/-- info: 'Workflow.Acceptance.Settle.SettleRunEndNotOver.facts' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms facts
/--
info: 'Workflow.Acceptance.Settle.SettleRunEndNotOver.moot_only' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms moot_only
/--
info: 'Workflow.Acceptance.Settle.SettleRunEndNotOver.only_ends' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms only_ends
/--
info: 'Workflow.Acceptance.Settle.SettleRunEndNotOver.nothing_owed' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms nothing_owed
/--
info: 'Workflow.Acceptance.Settle.SettleRunEndNotOver.run_end_owes' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms run_end_owes
/--
info: 'Workflow.Acceptance.Settle.SettleRunEndNotOver.runs_end_rejects' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms runs_end_rejects
/--
info: 'Workflow.Acceptance.Settle.SettleRunEndNotOver.settle_passes_rejects' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms settle_passes_rejects

end Workflow.Acceptance.Settle.SettleRunEndNotOver

import Cores.Workflow.C5
import Cores.Workflow.SettleRules

/-!
# A relaunch keeps its owed start: the settle before a start that runs a run's own entry again

A relaunch on another role profile ends a run and starts the same step again under the same claim and entry (the
engine's `splitAtProfile` → `startAgainAt` → `startStep`), at the launch's `ClaimLaunched` fact, before the core's owed
task has reached its claim. `startStep` first settles the place (`SettleStart`). Before this rule the run end withdrew,
as run end, the task owed for the run it ended, the very start the new run carries: the lost start
(`TestARelaunchOnAnotherProfileKeepsTheOwedStartOfTheRunItStartsAgain`, red at 68f82fdc). LEGION accepted the rule at
2026-12-17T02:45Z (INFRA-3570 S2): the `SettleStart` names the entry and role it runs again (`StartPlace.entry`,
`StartPlace.role`), and the run end keeps the task owed for that run (`restartsEntry`, `SettleRules.RestartsEntry`).

- `SettleStartKeepsRerunOwed` (C5): from every state of the input contract (`C5Frames.RunEntryNamesRun`: a task,
  role and entry above 0 name one open run), a settle before a start is today's settle (the same event with no entry
  run again, `plainStart`) of the state without the rerun's owed task (`withoutRerunOwed`), with that owed task kept
  in its place: the same effects, the same runs ended, the same last effect id, every other owed task as today's
  settle leaves it. With `SettleStartLeavesNothingOwed` (`C5.lean`), whose one exception is this case (`RerunAt`), it
  says what a settle before a start does in every case. `settle_start_keeps_rerun_owed`: the copy meets it.
- `settle_rerun_keeps_owe`: such a settle withdraws no owed task of the entry it runs again at that task, role and
  entry, and still ends every run that is over: each leaves `OpenRuns`, and each has its `end_step`.
- `RelaunchSplit`: the table case, the state of the red test (LEGION-208's implementer start of step 2, owed with
  effect 2, its run open at entry 1): the split's settle ends the run, `stopped`, and keeps the owed task; today's
  settle of the same state withdraws it. `Faults/RerunWithdrawsOwe.lean` plants today's settle and is refuted.
-/

namespace Workflow

open SettleRules

/-- The task owed for the run a settle before a start at `p` runs again at its own entry: of `p`'s task, role and entry,
that entry not 0, where `s` holds an open run of `p`'s task, place, role and entry. -/
def RerunOwed (s : State) (p : StartPlace) (o : Owed) : Prop :=
  p.entry ≠ 0 ∧ o.task = p.task ∧ o.role = p.role ∧ o.entry = p.entry ∧
    ∃ r ∈ s.openRuns, r.task = p.task ∧ r.place = p.place ∧ r.role = p.role ∧ r.entry = p.entry

instance (s : State) (p : StartPlace) (o : Owed) : Decidable (RerunOwed s p o) := by
  unfold RerunOwed; infer_instance

/-- The same settle with no entry run again: today's settle before a start. -/
def plainStart (e : Event) : Event := { e with starting := { e.starting with entry := 0, role := "" } }

/-- `s` without the owed task of the run a settle at `p` runs again. -/
def withoutRerunOwed (s : State) (p : StartPlace) : State :=
  { s with owed := s.owed.filter (fun o => !decide (RerunOwed s p o)) }

/-- C5 at the run a settle before a start runs again at its own entry (`RerunAt`: the engine's `startAgainAt`, a
relaunch on another role profile, the rule LEGION accepted at 2026-12-17T02:45Z, INFRA-3570 S2). From every state of
the input contract (`C5Frames.RunEntryNamesRun`), the settle is today's settle (`plainStart`) of the state without the
rerun's owed task (`withoutRerunOwed`), with that owed task kept in its place: the same effects (so no moot of it), and
the same state but `Owed`, which is today's `Owed` with the rerun's owed task back where it stood. -/
def SettleStartKeepsRerunOwed (stepFn : State → Event → State × List Effect) : Prop :=
  ∀ (s : State) (e : Event), e.kind = EventSettleStart → C5Frames.RunEntryNamesRun s →
    (stepFn s e).2 = (stepFn (withoutRerunOwed s e.starting) (plainStart e)).2 ∧
    (stepFn s e).1 = { (stepFn (withoutRerunOwed s e.starting) (plainStart e)).1 with
      owed := s.owed.filter (fun o => decide (RerunOwed s e.starting o) ||
        (stepFn (withoutRerunOwed s e.starting) (plainStart e)).1.owed.contains o) }

namespace SettleRerun

theorem owedFor_iff (r : OpenRun) (o : Owed) :
    OwedFor r o = true ↔ r.entry > 0 ∧ o.task = r.task ∧ o.role = r.role ∧ o.entry = r.entry := by
  simp [OwedFor, and_assoc]

/-- A task owed for the run the settle runs again is the rerun's owed task. -/
theorem rerunOwed_of_owedFor {s : State} {p : StartPlace} {r : OpenRun} (hr : r ∈ s.openRuns)
    (hre : RestartsEntry (some p) r) {o : Owed} (hof : OwedFor r o = true) : RerunOwed s p o := by
  obtain ⟨he, ht, hpl, hro, hen⟩ := hre
  obtain ⟨-, hot, hor, hoe⟩ := (owedFor_iff r o).1 hof
  exact ⟨he, hot.trans ht, hor.trans hro, hoe.trans hen, r, hr, ht, hpl, hro, hen⟩

/-- Under the input contract, the rerun's owed task is owed for no other run. -/
theorem not_owedFor_of_rerunOwed {s : State} {p : StartPlace} (hc : C5Frames.RunEntryNamesRun s) {r : OpenRun}
    (hr : r ∈ s.openRuns) (hre : ¬ RestartsEntry (some p) r) {o : Owed} (hK : RerunOwed s p o) : OwedFor r o = false := by
  obtain ⟨he, hot, hor, hoe, r', hr', ht', hpl', hro', hen'⟩ := hK
  cases hof : OwedFor r o with
  | false => rfl
  | true =>
    obtain ⟨hpos, hrt, hrr, hre'⟩ := (owedFor_iff r o).1 hof
    have heq : r = r' := hc r hr r' hr' hpos (hrt.symm.trans (hot.trans ht'.symm))
      (hrr.symm.trans (hor.trans hro'.symm)) (hre'.symm.trans (hoe.trans hen'.symm))
    subst heq
    exact absurd ⟨he, ht', hpl', hro', hen'⟩ hre

/-- One run of the run end, today's from the state without the rerun's owed task, against the rule's from the state:
the same effects and last id, and the rule's `Owed` without the rerun's owed task. -/
theorem stepRun_rel (s : State) (p p0 : StartPlace) (hc : C5Frames.RunEntryNamesRun s) (hp0t : p0.task = p.task)
    (hp0p : p0.place = p.place) (hp0e : p0.entry = 0) (r : OpenRun) (hr : r ∈ s.openRuns)
    (acc : List Effect × List Owed × Core.EffectID) :
    stepRun (withoutRerunOwed s p) [] (some p0) (acc.1, acc.2.1.filter (fun o => !decide (RerunOwed s p o)), acc.2.2) r =
      ((stepRun s [] (some p) acc r).1,
        (stepRun s [] (some p) acc r).2.1.filter (fun o => !decide (RerunOwed s p o)),
        (stepRun s [] (some p) acc r).2.2) := by
  have hov : (RunOver (withoutRerunOwed s p) (some p0) r ∧ ¬ MoveEnded (withoutRerunOwed s p) [] r) ↔
      (RunOver s (some p) r ∧ ¬ MoveEnded s [] r) := by
    simp only [RunOver, Restarts, MoveEnded, hp0t, hp0p] <;> exact Iff.rfl
  have hre0 : ¬ RestartsEntry (some p0) r := fun h => h.1 hp0e
  have hiss : (withoutRerunOwed s p).issue = s.issue := rfl
  unfold stepRun
  by_cases h : RunOver s (some p) r ∧ ¬ MoveEnded s [] r
  · rw [if_pos (hov.mpr h), if_pos h, if_neg hre0, hiss]
    by_cases hre : RestartsEntry (some p) r
    · rw [if_pos hre]
      have hnone : (acc.2.1.filter (fun o => !decide (RerunOwed s p o))).filter (OwedFor r) = [] := by
        rw [List.filter_eq_nil_iff]
        intro o ho hof
        have h1 := (List.mem_filter.1 ho).2
        simp only [Bool.not_eq_true', decide_eq_false_iff_not] at h1
        exact h1 (rerunOwed_of_owedFor hr hre hof)
      have hkeep : (acc.2.1.filter (fun o => !decide (RerunOwed s p o))).filter (fun o => !OwedFor r o) =
          acc.2.1.filter (fun o => !decide (RerunOwed s p o)) := by
        rw [List.filter_eq_self]
        intro o ho
        have h1 : ¬ OwedFor r o = true := fun hof => by
          have := List.filter_eq_nil_iff.1 hnone o ho
          exact this hof
        simpa using h1
      simp only [endRun, restartRun, hnone, hkeep, emitted, lastAfter, List.append_nil]
    · rw [if_neg hre]
      have hsame : (acc.2.1.filter (fun o => !decide (RerunOwed s p o))).filter (OwedFor r) =
          acc.2.1.filter (OwedFor r) := by
        rw [List.filter_filter]
        refine List.filter_congr fun o _ => ?_
        by_cases hK : RerunOwed s p o
        · rw [not_owedFor_of_rerunOwed hc hr hre hK]
          simp
        · simp [hK]
      have hcomm : (acc.2.1.filter (fun o => !decide (RerunOwed s p o))).filter (fun o => !OwedFor r o) =
          (acc.2.1.filter (fun o => !OwedFor r o)).filter (fun o => !decide (RerunOwed s p o)) := by
        rw [List.filter_filter, List.filter_filter]
        refine List.filter_congr fun o _ => ?_
        exact Bool.and_comm _ _
      simp only [endRun, hsame, hcomm]
  · rw [if_neg (fun h' => h (hov.mp h')), if_neg h]

theorem fold_rel (s : State) (p p0 : StartPlace) (hc : C5Frames.RunEntryNamesRun s) (hp0t : p0.task = p.task)
    (hp0p : p0.place = p.place) (hp0e : p0.entry = 0) :
    ∀ (l : List OpenRun) (acc : List Effect × List Owed × Core.EffectID), (∀ r ∈ l, r ∈ s.openRuns) →
      l.foldl (stepRun (withoutRerunOwed s p) [] (some p0))
          (acc.1, acc.2.1.filter (fun o => !decide (RerunOwed s p o)), acc.2.2) =
        ((l.foldl (stepRun s [] (some p)) acc).1,
          (l.foldl (stepRun s [] (some p)) acc).2.1.filter (fun o => !decide (RerunOwed s p o)),
          (l.foldl (stepRun s [] (some p)) acc).2.2)
  | [], _, _ => rfl
  | r :: l, acc, hl => by
    rw [List.foldl_cons, List.foldl_cons, stepRun_rel s p p0 hc hp0t hp0p hp0e r (hl r List.mem_cons_self) acc]
    exact fold_rel s p p0 hc hp0t hp0p hp0e l _ (fun x hx => hl x (List.mem_cons_of_mem _ hx))

/-- The rule's run end keeps `Owed` as a filter of its start that keeps the rerun's owed task. -/
theorem fold_owed (s : State) (p : StartPlace) (hc : C5Frames.RunEntryNamesRun s) :
    ∀ (l : List OpenRun) (acc : List Effect × List Owed × Core.EffectID), (∀ r ∈ l, r ∈ s.openRuns) →
      ∃ Q : Owed → Bool, (∀ o, RerunOwed s p o → Q o = true) ∧
        (l.foldl (stepRun s [] (some p)) acc).2.1 = acc.2.1.filter Q
  | [], acc, _ => ⟨fun _ => true, fun _ _ => rfl, (List.filter_eq_self.2 fun _ _ => rfl).symm⟩
  | r :: l, acc, hl => by
    rw [List.foldl_cons]
    obtain ⟨Q, hQ, hfold⟩ := fold_owed s p hc l (stepRun s [] (some p) acc r)
      (fun x hx => hl x (List.mem_cons_of_mem _ hx))
    have hr := hl r List.mem_cons_self
    rw [hfold]
    unfold stepRun
    by_cases h : RunOver s (some p) r ∧ ¬ MoveEnded s [] r
    · rw [if_pos h]
      by_cases hre : RestartsEntry (some p) r
      · rw [if_pos hre]
        exact ⟨Q, hQ, rfl⟩
      · rw [if_neg hre]
        refine ⟨fun o => Q o && !OwedFor r o, fun o hK => ?_, ?_⟩
        · show (Q o && !OwedFor r o) = true
          rw [not_owedFor_of_rerunOwed hc hr hre hK, hQ o hK]
          rfl
        · simp only [endRun, List.filter_filter]
    · rw [if_neg h]
      exact ⟨Q, hQ, rfl⟩

/-- Each step of the run end only appends effects. -/
theorem fold_prefix (s : State) (p : StartPlace) :
    ∀ (l : List OpenRun) (acc : List Effect × List Owed × Core.EffectID),
      ∃ m, (l.foldl (stepRun s [] (some p)) acc).1 = acc.1 ++ m
  | [], acc => ⟨[], by simp⟩
  | r :: l, acc => by
    rw [List.foldl_cons]
    obtain ⟨m, hm⟩ := fold_prefix s p l (stepRun s [] (some p) acc r)
    rw [hm]
    unfold stepRun
    split
    · split
      · exact ⟨[{ endOf r with id := acc.2.2 + 1 }] ++ m, by simp only [restartRun, List.append_assoc]⟩
      · exact ⟨emitted (mootOf s.issue Core.RunEnd) acc.2.2 (acc.2.1.filter (OwedFor r)) ++
          [{ endOf r with id := lastAfter acc.2.2 (acc.2.1.filter (OwedFor r)) + 1 }] ++ m,
          by simp only [endRun, List.append_assoc]⟩
    · exact ⟨m, rfl⟩

/-- Every over run of the list gets its `end_step` from the run end of a settle before a start. -/
theorem fold_ends (s : State) (p : StartPlace) :
    ∀ (l : List OpenRun) (acc : List Effect × List Owed × Core.EffectID), ∀ r ∈ l, RunOver s (some p) r →
      ∃ g ∈ (l.foldl (stepRun s [] (some p)) acc).1, g.kind = EffectEndStep ∧ g.step = (endOf r).step
  | [], _, _, h, _ => absurd h List.not_mem_nil
  | x :: l, acc, r, hr, hov => by
    rw [List.foldl_cons]
    rcases List.mem_cons.1 hr with rfl | hr'
    · obtain ⟨m, hm⟩ := fold_prefix s p l (stepRun s [] (some p) acc r)
      rw [hm]
      have hme : ¬ MoveEnded s [] r := fun h => by simp [MoveEnded] at h
      unfold stepRun
      rw [if_pos ⟨hov, hme⟩]
      split
      · exact ⟨{ endOf r with id := acc.2.2 + 1 }, by simp [restartRun], rfl, rfl⟩
      · exact ⟨{ endOf r with id := lastAfter acc.2.2 (acc.2.1.filter (OwedFor r)) + 1 }, by simp [endRun], rfl, rfl⟩
    · exact fold_ends s p l _ r hr' hov

end SettleRerun

open SettleRerun

/-- The copy meets `SettleStartKeepsRerunOwed`: a settle before a start is today's settle of the state without the
rerun's owed task, with that task kept in its place. -/
theorem settle_start_keeps_rerun_owed : SettleStartKeepsRerunOwed step := by
  intro s e he hc
  have h0 : (plainStart e).kind = EventSettleStart := he
  rw [step_settleStart_eq he, step_settleStart_eq h0]
  obtain ⟨B, hB, hS⟩ := settle_start_runs_end s e.«at» e.starting
  obtain ⟨B0, hB0, hS0⟩ := settle_start_runs_end (withoutRerunOwed s e.starting) (plainStart e).«at»
    (plainStart e).starting
  rw [hS, hS0]
  unfold RunsEnded at hB hB0
  subst hB
  subst hB0
  have hrel := fold_rel s e.starting (plainStart e).starting hc rfl rfl rfl s.openRuns ([], s.owed, s.lastEffect)
    (fun _ h => h)
  obtain ⟨Q, hQ, hL⟩ := fold_owed s e.starting hc s.openRuns ([], s.owed, s.lastEffect) (fun _ h => h)
  unfold runEnds
  change (s.openRuns.foldl (stepRun (withoutRerunOwed s e.starting) [] (some (plainStart e).starting))
    ([], s.owed.filter (fun o => !decide (RerunOwed s e.starting o)), s.lastEffect)) = _ at hrel
  simp only [withoutRerunOwed] at hrel ⊢
  rw [hrel]
  generalize hR : s.openRuns.foldl (stepRun s [] (some e.starting)) ([], s.owed, s.lastEffect) = R at hL ⊢
  simp only at hL
  refine ⟨rfl, ?_⟩
  have hF : s.owed.filter (fun o => decide (RerunOwed s e.starting o) ||
      (R.2.1.filter (fun o => !decide (RerunOwed s e.starting o))).contains o) = R.2.1 := by
    rw [hL]
    refine List.filter_congr fun o ho => ?_
    by_cases hK : RerunOwed s e.starting o
    · simp [hK, hQ o hK]
    · simp [hK, List.mem_filter, ho]
  simp only [hF]
  rfl

/-- A settle before a start that runs a run's own entry again, from every state of the input contract, withdraws no
owed task of that task, role and entry (the rerun's, `RerunOwed`), and still ends every run that is over: each
leaves `OpenRuns`, and each has its `end_step`. -/
theorem settle_rerun_keeps_owe (s : State) (e : Event) (he : e.kind = EventSettleStart)
    (hc : C5Frames.RunEntryNamesRun s) :
    (∀ o ∈ s.owed, RerunOwed s e.starting o → o ∈ (step s e).1.owed) ∧
    (step s e).1.openRuns = s.openRuns.filter (fun r => !decide (RunOver s (some e.starting) r)) ∧
    ∀ r ∈ s.openRuns, RunOver s (some e.starting) r →
      ∃ g ∈ (step s e).2, g.kind = EffectEndStep ∧ g.step = (endOf r).step := by
  have hk := settle_start_keeps_rerun_owed s e he hc
  obtain ⟨B, hB, hS⟩ := settle_start_runs_end s e.«at» e.starting
  rw [step_settleStart_eq he] at hk ⊢
  refine ⟨fun o ho hK => ?_, ?_, ?_⟩
  · rw [congrArg State.owed hk.2]
    exact List.mem_filter.2 ⟨ho, by simp [hK]⟩
  · rw [hS]
    unfold RunsEnded at hB
    rw [hB]
  · intro r hr hov
    rw [hS]
    unfold RunsEnded at hB
    rw [hB]
    simp only [List.nil_append]
    exact fold_ends s e.starting s.openRuns _ r hr hov

/-! ## The table case: the relaunch of the red test -/

namespace RelaunchSplit

/-- LEGION-208's implementer run of step 2 (task `a`, place 2), opened with the owed entry 1 on claim `i`. -/
def run : OpenRun :=
  { generation := 3, task := "a", place := 2, role := Implementer, claim := "i", entry := 1, retroOpen := false }

/-- The implementer's start of step 2 the core owes, effect 2, not yet delivered. -/
def owedStart : Owed := { effect := 2, claim := "i", task := "a", place := 2, role := Implementer, entry := 1 }

/-- The state the split meets: the run open, its start owed. -/
def relaunched : State :=
  { (default : State) with
    issue := "LEGION-208"
    generation := 3
    openRuns := [run]
    owed := [owedStart]
    lastEffect := 2 }

/-- The split's settle (`startAgainAt` → `startStep` → `settleStart`): the run's own entry and role again. -/
def split : Event := NewSettleStartAgain 300 "a" 2 1 Implementer

/-- Today's settle of the same place, no entry run again. -/
def today : Event := NewSettleStart 300 "a" 2

theorem contract : C5Frames.RunEntryNamesRun relaunched := by
  unfold C5Frames.RunEntryNamesRun
  decide

/-- The split's settle ends the run, `stopped`, with its `end_step` alone, and keeps the owed start; today's settle of
the same state withdraws it as run end before the `end_step`. -/
theorem keeps_the_owed_start :
    (step relaunched split).2.map (fun g => (g.kind, g.step.task, g.step.place, g.step.role, g.step.result,
      g.step.entry)) = [(EffectEndStep, "a", 2, Implementer, ResultStopped, 1)] ∧
    (step relaunched split).1.owed = [owedStart] ∧ (step relaunched split).1.openRuns = [] ∧
    (step relaunched today).2.map (·.kind) = [EffectMoot, EffectEndStep] ∧
    ((step relaunched today).2.headD default).moot.episode = 2 ∧
    ((step relaunched today).2.headD default).moot.by_ = Core.RunEnd ∧ (step relaunched today).1.owed = [] := by
  decide +kernel

end RelaunchSplit

/-- info: 'Workflow.settle_start_keeps_rerun_owed' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms settle_start_keeps_rerun_owed
/-- info: 'Workflow.settle_rerun_keeps_owe' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms settle_rerun_keeps_owe
/-- info: 'Workflow.RelaunchSplit.contract' does not depend on any axioms -/
#guard_msgs in #print axioms RelaunchSplit.contract
/-- info: 'Workflow.RelaunchSplit.keeps_the_owed_start' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms RelaunchSplit.keeps_the_owed_start

end Workflow

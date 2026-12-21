import Cores.Daemon.WorkflowProofs
import Cores.Daemon.Faults.WorkflowStart

/-!
# R8's state frame of the routed step

`workflow_state_frame` states what the routed step writes to the workflow cores' states. R8: "The
composed step gives each event to the core that owns it, and applies each request of one core to
another in the same commit"; "The state holds the rows that the core reads". So the issues after a
step are the issues before, but for the one issue whose core takes an event in that step, whose
state becomes that core's next state:

- an event of the workflow core of issue `i` goes to `i`'s core (`workflow.go`, `StepWorkflow`: "An
  event of the workflow core goes to workflow.Step of its issue; an issue s does not hold changes
  nothing");
- a runner's point event that reaches a step, held-start, or technical-read work point goes to
  the entry's issue as `Workflow.NewWorkPoint`. For a technical read, delivery uses the retry
  point instead of the original work point once set; the table handles `retry_work` after the issue's step
  (`workflow.go`, `workPoint`);
- every other event changes no issue's state.

The table and the effects of the step are the other statements' (`WorkflowProofs.lean`,
`WorkflowRun.lean`): none of them reads the issues the step writes, so a route that kept the table
and the effects and dropped every state write met them all
(`Cores/Acceptance/Daemon/RouteStateForgotten.lean`). This statement refuses it.

The issues are held as `workflow.go:12-13` keeps them: "the state of each issue the runner loaded,
sorted by Issue" (`IssuesSorted`). Under that order the copy's binary search finds an issue exactly
when the state holds it (`issueIndex_found_iff`).
-/

namespace Daemon

open Core

/-! ## The order of the issues -/

/-- `workflow.go:12-13`: the issues, sorted by Issue, one state per issue. -/
def IssuesSorted (issues : List Workflow.State) : Prop :=
  issues.Pairwise fun a b => compare a.issue b.issue = .lt

instance (issues : List Workflow.State) : Decidable (IssuesSorted issues) := by
  unfold IssuesSorted; infer_instance

namespace Search

variable {α : Type} {β : Type} [Inhabited α]

/-- The body of the loop of `Workflow.binarySearchFunc`, as its `do` block writes it. -/
def body (x : List α) (v : β) (cmp : α → β → Ordering) (_ : α) (s : Nat × Nat) :
    Id (ForInStep (Nat × Nat)) :=
  if (!decide (s.fst < s.snd)) = true then pure (ForInStep.done (s.fst, s.snd))
  else
    if (cmp (x.getD ((s.fst + s.snd) / 2) default) v == Ordering.lt) = true then
      pure (ForInStep.yield ((s.fst + s.snd) / 2 + 1, s.snd))
    else pure (ForInStep.yield (s.fst, (s.fst + s.snd) / 2))

theorem unfold (x : List α) (v : β) (cmp : α → β → Ordering) :
    Workflow.binarySearchFunc x v cmp =
      ((Id.run (forIn x (0, x.length) (body x v cmp))).1,
        decide ((Id.run (forIn x (0, x.length) (body x v cmp))).1 < x.length) &&
          cmp (x.getD (Id.run (forIn x (0, x.length) (body x v cmp))).1 default) v == Ordering.eq) :=
  rfl

/-- The loop's invariant: below `i` the list is below the target, from `j` it is not. -/
def Inv (x : List α) (v : β) (cmp : α → β → Ordering) (s : Nat × Nat) : Prop :=
  s.1 ≤ s.2 ∧ s.2 ≤ x.length ∧ (∀ q, q < s.1 → cmp (x.getD q default) v = .lt) ∧
    (∀ q, s.2 ≤ q → q < x.length → cmp (x.getD q default) v ≠ .lt)

theorem loop (x : List α) (v : β) (cmp : α → β → Ordering)
    (hmono : ∀ q r, q ≤ r → r < x.length → cmp (x.getD r default) v = .lt →
      cmp (x.getD q default) v = .lt) :
    ∀ (ys : List α) (s : Nat × Nat), Inv x v cmp s → s.2 - s.1 ≤ ys.length →
      Inv x v cmp (Id.run (forIn ys s (body x v cmp))) ∧
        (Id.run (forIn ys s (body x v cmp))).1 = (Id.run (forIn ys s (body x v cmp))).2 := by
  intro ys
  induction ys with
  | nil =>
    intro s hs hm
    simp only [List.forIn_nil, Id.run_pure, List.length_nil] at *
    exact ⟨hs, by have := hs.1; omega⟩
  | cons a ys ih =>
    intro s hs hm
    obtain ⟨h1, h2, hlo, hhi⟩ := hs
    rw [List.forIn_cons]
    by_cases hlt : s.1 < s.2
    · have hb : body x v cmp a s =
          if (cmp (x.getD ((s.fst + s.snd) / 2) default) v == Ordering.lt) = true then
            pure (ForInStep.yield ((s.fst + s.snd) / 2 + 1, s.snd))
          else pure (ForInStep.yield (s.fst, (s.fst + s.snd) / 2)) := by
        simp [body, hlt]
      rw [hb]
      have hh1 : s.1 ≤ (s.1 + s.2) / 2 := by omega
      have hh2 : (s.1 + s.2) / 2 < s.2 := by omega
      by_cases hc : (cmp (x.getD ((s.fst + s.snd) / 2) default) v == Ordering.lt) = true
      · rw [ite_eq_left_iff.mpr (fun h => absurd hc h)]
        simp only [Id.run_bind, Id.run_pure] at *
        refine ih _ ⟨by simp; omega, by simpa using h2, ?_, ?_⟩ (by simp at hm ⊢; omega)
        · intro q hq
          have hc' : cmp (x.getD ((s.1 + s.2) / 2) default) v = .lt := by simpa using hc
          exact hmono q _ (by simp at hq; omega) (by omega) hc'
        · simpa using hhi
      · rw [ite_eq_right_iff.mpr (fun h => absurd h hc)]
        simp only [Id.run_bind, Id.run_pure] at *
        refine ih _ ⟨by simp; omega, by simp; omega, by simpa using hlo, ?_⟩ (by simp at hm ⊢; omega)
        · intro q hq hqn hql
          have : cmp (x.getD ((s.1 + s.2) / 2) default) v = .lt :=
            hmono _ q (by simpa using hq) hqn hql
          exact hc (by rw [this]; rfl)
    · have hb : body x v cmp a s = pure (ForInStep.done (s.1, s.2)) := by simp [body, hlt]
      rw [hb]
      simp only [Id.run_bind, Id.run_pure]
      exact ⟨⟨h1, h2, hlo, hhi⟩, by omega⟩

/-- On a list ordered for the target, the search ends at the first place not below it, and finds
the target exactly when that place holds it. -/
theorem spec (x : List α) (v : β) (cmp : α → β → Ordering)
    (hmono : ∀ q r, q ≤ r → r < x.length → cmp (x.getD r default) v = .lt →
      cmp (x.getD q default) v = .lt) :
    (Workflow.binarySearchFunc x v cmp).1 ≤ x.length ∧
      (∀ q, q < (Workflow.binarySearchFunc x v cmp).1 → cmp (x.getD q default) v = .lt) ∧
      (∀ q, (Workflow.binarySearchFunc x v cmp).1 ≤ q → q < x.length →
        cmp (x.getD q default) v ≠ .lt) ∧
      (Workflow.binarySearchFunc x v cmp).2 =
        (decide ((Workflow.binarySearchFunc x v cmp).1 < x.length) &&
          cmp (x.getD (Workflow.binarySearchFunc x v cmp).1 default) v == Ordering.eq) := by
  obtain ⟨⟨_, h2, hlo, hhi⟩, heq⟩ := loop x v cmp hmono x (0, x.length)
    ⟨Nat.zero_le _, Nat.le_refl _, fun q hq => absurd hq (Nat.not_lt_zero q),
      fun q hq hqn => absurd hqn (by omega)⟩ (by simp)
  rw [unfold]
  refine ⟨by rw [heq]; exact h2, hlo, fun q hq hqn => hhi q (by rw [← heq]; exact hq) hqn, rfl⟩

end Search

theorem getD_eq {l : List Workflow.State} {q : Nat} (h : q < l.length) : l.getD q default = l[q] := by
  simp [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem h]

/-- In sorted issues, an issue's place is below a later one's. -/
theorem sorted_lt {issues : List Workflow.State} (hs : IssuesSorted issues) {q r : Nat}
    (hq : q < issues.length) (hr : r < issues.length) (hqr : q < r) :
    compare issues[q].issue issues[r].issue = .lt :=
  List.pairwise_iff_getElem.1 hs q r hq hr hqr

/-- In sorted issues, two places hold one issue only when they are one place. -/
theorem sorted_key_unique {issues : List Workflow.State} (hs : IssuesSorted issues) {q r : Nat}
    (hq : q < issues.length) (hr : r < issues.length) (h : issues[q].issue = issues[r].issue) :
    q = r := by
  have self : ∀ a : String, compare a a = .eq := fun a => Std.LawfulEqCmp.compare_eq_iff_eq.2 rfl
  rcases Nat.lt_trichotomy q r with hqr | rfl | hqr
  · have := sorted_lt hs hq hr hqr
    rw [h, self] at this
    exact absurd this (by decide)
  · rfl
  · have := sorted_lt hs hr hq hqr
    rw [h, self] at this
    exact absurd this (by decide)

/-- On sorted issues, the copy's search for an issue finds it exactly when the issues hold it, and
then at its place. -/
theorem issueIndex_found_iff (issues : List Workflow.State) (k : String) (hs : IssuesSorted issues) :
    ((issueIndex issues k).2 = true ↔ ∃ p, ∃ hp : p < issues.length, issues[p].issue = k) ∧
      ((issueIndex issues k).2 = true → ∃ hp : (issueIndex issues k).1 < issues.length,
        issues[(issueIndex issues k).1].issue = k) := by
  have hmono : ∀ q r, q ≤ r → r < issues.length →
      compare (issues.getD r default).issue k = .lt → compare (issues.getD q default).issue k = .lt := by
    intro q r hqr hr hlt
    rcases Nat.lt_or_eq_of_le hqr with hqr | rfl
    · rw [getD_eq hr] at hlt
      rw [getD_eq (by omega)]
      exact Std.TransCmp.lt_trans (sorted_lt hs (by omega) hr hqr) hlt
    · exact hlt
  obtain ⟨hle, hlo, hhi, hfound⟩ :=
    Search.spec issues k (fun s issue => compare s.issue issue) hmono
  unfold issueIndex
  generalize Workflow.binarySearchFunc issues k (fun s issue => compare s.issue issue) = r at hle hlo hhi hfound ⊢
  obtain ⟨i, found⟩ := r
  dsimp only at hle hlo hhi hfound ⊢
  rw [hfound]
  have found_place : (decide (i < issues.length) &&
      compare (issues.getD i default).issue k == Ordering.eq) = true →
      ∃ hp : i < issues.length, issues[i].issue = k := by
    intro h
    simp only [Bool.and_eq_true, decide_eq_true_eq, beq_iff_eq] at h
    obtain ⟨hlt, heq⟩ := h
    refine ⟨hlt, ?_⟩
    rw [getD_eq hlt] at heq
    exact Std.LawfulEqCmp.compare_eq_iff_eq.1 heq
  refine ⟨⟨fun h => ?_, fun ⟨p, hp, hpk⟩ => ?_⟩, found_place⟩
  · obtain ⟨hp, hk⟩ := found_place h
    exact ⟨_, hp, hk⟩
  · have hpeq : compare (issues.getD p default).issue k = .eq := by
      rw [getD_eq hp, hpk]; exact Std.LawfulEqCmp.compare_eq_iff_eq.2 rfl
    have hge : i ≤ p := by
      apply Nat.le_of_not_lt
      intro hlt
      have := hlo p hlt
      rw [hpeq] at this
      exact absurd this (by decide)
    have hip : i = p := by
      apply Nat.le_antisymm hge
      apply Nat.le_of_not_lt
      intro hlt
      have hn := hhi i (Nat.le_refl _) (by omega)
      rw [getD_eq (by omega)] at hn
      have hl := sorted_lt hs (by omega) hp hlt
      rw [hpk] at hl
      exact hn hl
    subst hip
    simp [hp, hpk]

/-! ## The statement -/

/-- The core of issue `k` takes `ev`: `k`'s state becomes `Workflow.step` of it, and every other
issue's state stays. -/
def coreTakes (issues : List Workflow.State) (k : String) (ev : Workflow.Event) : List Workflow.State :=
  issues.map fun x => if x.issue = k then (Workflow.step x ev).1 else x

/-- The issues after the routed step of `e` in `s`, from R8's frame: the core that takes the event
writes its issue's next state, and nothing else writes an issue. -/
def framedIssues (s : WorkflowState) (e : WorkflowEvent) : List Workflow.State :=
  if e.part = partWorkflow then coreTakes s.issues e.issue e.workflow
  else if e.part = partTable ∧ reachesWork s.table e.table = true then
    match pointIssue e.table.ref with
    | some k => coreTakes s.issues k
        (Workflow.NewWorkPoint e.table.at_ e.table.ref.kind e.table.ref.subject e.table.ref.episode)
    | none => s.issues
  else s.issues

/-- `workflow_state_frame` (R8: "The composed step gives each event to the core that owns it, and
applies each request of one core to another in the same commit"; `workflow.go`, `StepWorkflow`):
from issues sorted as `workflow.go:12-13` keeps them, the routed step's issues are `framedIssues`.
An event of issue `i`'s workflow core sets `i`'s state to the core's next state, and an issue the
state does not hold changes nothing. A runner's point event that reaches a step, held-start, or
technical-read work point of issue `k` sets `k`'s state to the core's next state at that work point.
For a technical read, delivery waits for the retry point when set. Every other issue keeps its
state, and every other event keeps every issue's state. Its one hypothesis is
that order (`IssuesSorted`); tests `TestStepWorkflow` (`workflow_test.go`) and
`TestWorkflowStepAgreesWithLean` (`workflow_lean_test.go`) compare the whole state after each event. -/
def WorkflowStateFrame (R : RouteFn) : Prop :=
  ∀ l s e, IssuesSorted s.issues → (R l s e).1.issues = framedIssues s e

/-! ## The proof for `stepWorkflow` -/

theorem give_issues (l : Limits) (st : WorkflowRouting) (e : TableEvent) :
    (give l st e).s.issues = st.s.issues := rfl

theorem coreEffect_issues (l : Limits) (issue owner : String) (at_ : Time) (st : WorkflowRouting)
    (f : Workflow.Effect) : (coreEffect l issue owner at_ st f).s.issues = st.s.issues := by
  unfold coreEffect
  split
  · rfl
  · split
    · rfl
    · split <;> rfl

theorem fold_coreEffect_issues (l : Limits) (issue owner : String) (at_ : Time) :
    ∀ (fs : List Workflow.Effect) (st : WorkflowRouting),
      (fs.foldl (coreEffect l issue owner at_) st).s.issues = st.s.issues
  | [], _ => rfl
  | f :: fs, st => by
    rw [List.foldl_cons, fold_coreEffect_issues l issue owner at_ fs, coreEffect_issues]

theorem coreTakes_absent (issues : List Workflow.State) (k : String) (ev : Workflow.Event)
    (h : ∀ x ∈ issues, x.issue ≠ k) : coreTakes issues k ev = issues := by
  unfold coreTakes
  conv => rhs; rw [← List.map_id issues]
  exact List.map_congr_left fun x hx => by simp [h x hx]

theorem coreTakes_at (issues : List Workflow.State) (k : String) (ev : Workflow.Event)
    (hs : IssuesSorted issues) (p : Nat) (hp : p < issues.length) (hk : issues[p].issue = k) :
    coreTakes issues k ev = issues.set p (Workflow.step issues[p] ev).1 := by
  unfold coreTakes
  apply List.ext_getElem (by simp)
  intro q h1 h2
  simp only [List.getElem_map, List.getElem_set]
  by_cases hq : p = q
  · subst hq; simp [hk]
  · have hq1 : q < issues.length := by simpa using h1
    have hq' : issues[q].issue ≠ k := by
      intro hqk
      exact hq (sorted_key_unique hs hp hq1 (hk.trans hqk.symm))
    simp [hq, hq']

theorem core_issues (l : Limits) (st : WorkflowRouting) (k : String) (ev : Workflow.Event)
    (hs : IssuesSorted st.s.issues) : (core l st k ev).s.issues = coreTakes st.s.issues k ev := by
  obtain ⟨hiff, hplace⟩ := issueIndex_found_iff st.s.issues k hs
  unfold core
  rcases hb : issueIndex st.s.issues k with ⟨i, found⟩
  rw [hb] at hiff hplace
  cases found
  · simp only [Bool.not_false, ↓reduceIte]
    refine (coreTakes_absent _ k ev fun x hx hxk => ?_).symm
    obtain ⟨p, hp, rfl⟩ := List.getElem_of_mem hx
    have := hiff.2 ⟨p, hp, hxk⟩
    simp at this
  · obtain ⟨hp, hk⟩ := hplace rfl
    simp only [Bool.not_true, Bool.false_eq_true, ↓reduceIte]
    rw [fold_coreEffect_issues]
    dsimp only
    rw [coreTakes_at _ k ev hs i hp hk, getD_eq hp]

theorem workflow_state_frame : WorkflowStateFrame stepWorkflow := by
  intro l s e hs
  unfold stepWorkflow framedIssues
  by_cases hw : e.part = partWorkflow
  · simp only [hw, ↓reduceIte]
    exact core_issues l _ e.issue e.workflow hs
  · simp only [hw, ↓reduceIte]
    by_cases ht : e.part = partTable
    · simp only [ht, ↓reduceIte, true_and]
      rcases table_cases l { s, effects := [] } e.table with ⟨hn, heq⟩ | ⟨-, hnw, heq⟩ |
          ⟨x, hk, hpw, hx, hat, hdue, -, heq⟩
      · rw [heq]
        have : reachesWork s.table e.table = false := by
          cases h : reachesWork s.table e.table
          · rfl
          · exact absurd ((reachesWork_iff _ _).1 h).1 hn
        simp [this]
      · rw [heq]
        have : reachesWork s.table e.table = false := by
          cases h : reachesWork s.table e.table
          · rfl
          · obtain ⟨a, ha, hka⟩ := reaches_work_point l s.table e.table h
            exact absurd hka (hnw a ha)
        simp [this]
      · have hr : reachesWork s.table e.table = true :=
          (reachesWork_iff _ _).2 ⟨hk, hpw, x, hx, hat, hdue⟩
        simp only [hr, ↓reduceIte]
        -- The follow-up (`retry_work` or `owner_check`) changes only the table.
        rw [heq, give_issues]
        unfold pointRoute
        cases pointIssue e.table.ref with
        | none => rfl
        | some k => exact core_issues l _ k _ hs
    · simp only [ht, ↓reduceIte, false_and]

/-- info: 'Daemon.workflow_state_frame' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms workflow_state_frame

/-- info: 'Daemon.issueIndex_found_iff' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms issueIndex_found_iff
/-- info: 'Daemon.coreEffect_issues' depends on axioms: [propext] -/
#guard_msgs in #print axioms coreEffect_issues

/-! ## Coverage -/

namespace WorkflowWitness

/-- Issue L-7 at planning, beside issue L-9 at planning, sorted by Issue. -/
def twoIssues : WorkflowState := ⟨Table.empty, [issueAt 1, { issueAt 1 with issue := "L-9" }]⟩

/-- The planner's pass of L-7 moves L-7's task on and leaves L-9's state as it was, in the copy and
in the frame. -/
theorem workflow_state_frame_other_issue_coverage :
    IssuesSorted twoIssues.issues ∧
    framedIssues twoIssues passed ≠ twoIssues.issues ∧
    (stepWorkflow defaultLimits twoIssues passed).1.issues[0]? ≠ twoIssues.issues[0]? ∧
    (stepWorkflow defaultLimits twoIssues passed).1.issues[1]? = twoIssues.issues[1]? := by
  decide +kernel

/-- A runner's point event at the work point of a held start whose agent is free reaches the work
point, and the frame writes the issue's next state there: the core closes the start, owes the step
and opens its obligation. -/
theorem workflow_state_frame_point_coverage :
    IssuesSorted Faults.WorkflowStart.freeSt.issues ∧
    reachesWork Faults.WorkflowStart.freeSt.table Faults.WorkflowStart.point.table = true ∧
    pointIssue Faults.WorkflowStart.point.table.ref = some Faults.WorkflowStart.issueKey ∧
    framedIssues Faults.WorkflowStart.freeSt Faults.WorkflowStart.point ≠
      Faults.WorkflowStart.freeSt.issues := by
  decide +kernel

/--
info: 'Daemon.WorkflowWitness.workflow_state_frame_other_issue_coverage' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms workflow_state_frame_other_issue_coverage

/--
info: 'Daemon.WorkflowWitness.workflow_state_frame_point_coverage' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms workflow_state_frame_point_coverage

/-- A stale technical-read episode loaded without its row is cleared by the owning issue at the
retry point, not by a repeated delivery at the original work point. -/
theorem workflow_state_frame_technical_retry_coverage :
    let ref : ID := ⟨TechnicalReadBound, "L-7/a/3/technical-read", 1⟩
    let original : Time := 1800200
    let retry := original + 60000
    let oldPoint := workflowTableEvent (pointEvent original ref pointWork)
    let retryPoint := workflowTableEvent (pointEvent retry ref pointWork)
    let target : Workflow.State := { issueAt 1 with
      technicalReads := [⟨ref.kind, ref.subject, ref.episode⟩] }
    let opened := (stepTable defaultLimits Table.empty
      (openEvent 200 ⟨ref.kind, ref.subject, ref.episode, target.owner, TechnicalReadBound, 0⟩)).1
    let due := (stepTable defaultLimits opened oldPoint.table).1
    let rearmed := (stepTable defaultLimits due (retryWorkEvent original ref)).1
    let s : WorkflowState := ⟨rearmed, [target]⟩
    IssuesSorted s.issues ∧
      reachesWork s.table oldPoint.table = false ∧
      (stepWorkflow defaultLimits s oldPoint).1.issues = s.issues ∧
      reachesWork s.table retryPoint.table = true ∧
      pointIssue ref = some target.issue ∧
      framedIssues s retryPoint ≠ s.issues ∧
      ((stepWorkflow defaultLimits s retryPoint).1.issues.head?).map (·.technicalReads) = some [] := by
  decide +kernel

end WorkflowWitness

end Daemon

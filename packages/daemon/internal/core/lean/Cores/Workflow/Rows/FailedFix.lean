import Cores.Workflow.Rows.Fixtures
import Cores.Workflow.Rows.Return

/-!
# Row 5 of INFRA-3570's design: a failed fix is a counted return

The rule, with LEGION's ruling (INFRA-6532's plan, "Scope revised again"): a failed fix that names no
step returns its work to the implementation step before it, and to itself only where no step of the
type implementation stands before it (the task's only implementation step, or its first); either way
it is one counted return. A fix is a step of the type implementation that reports pass or fail (the
core's `fixing()` fixture); "counted" is doc.go's "To count a review round": `Rounds` rises, and the
round cap's tells follow from it. A fix that names a step returns there as any failed step does.

`FailedFixRule` states the rule over any function shaped as the copy's `returnWork`, the move every
failure of a testing or step place reaches (`report`, `step.go`), whatever round flag its caller
passes; `failed_fix_returns` proves it of the copy. `NonFixUncounted` is the rule's other side: a
failed step that is no fix, with a step of the type implementation before it, counts no round there.
`Faults/FailedFixUncounted.lean` refutes the rule for today's copy (cc1283c4), which counts no
return to an earlier step; `Faults/FailedFixCountsAll.lean` refutes `NonFixUncounted` for a copy
that counts every return.
-/

namespace Workflow.Rows.FailedFix

open Workflow Workflow.Rows Workflow.Rows.Fixtures

/-- The step `t` stands at is a step of the type implementation: a fix. -/
def FixAt (t : Task) : Prop := (stepAt t t.«at»).2 = true ∧ (stepAt t t.«at»).1.implements = true

/-- Where a failure of `t`'s step that names `rt` sends the work, by row 5 and R7: the step `rt` names
where it names one; else the first step of the type implementation before `t`'s; else, where none
stands before it, `t`'s own step, which runs again. -/
def ReturnsTo (t : Task) (rt dest : Int64) : Prop :=
  (0 < rt → dest = rt) ∧
  (¬ 0 < rt → (∃ j, ImplBefore t j) → ∃ j, dest = Int64.ofNat (j + 1) ∧ ImplBefore t j ∧ ∀ i < j, ¬ ImplBefore t i) ∧
  (¬ 0 < rt → (¬ ∃ j, ImplBefore t j) → dest = t.«at»)

/-- The step's last effect ends its run failed, returning to `dest`. -/
def EndsFailed (effects : List Effect) (dest : Int64) : Prop :=
  ∃ e, effects.getLast? = some e ∧ e.kind = EffectEndStep ∧ e.step.result = ResultFailed ∧ e.step.returnedTo = dest

/-- A function shaped as `returnWork`: the stepping, the failed task's index, the step the report names
(0 none), the report it carries, the move's reason, whether the caller counts a review round, the
phase-finished notice and the run's step record. -/
abbrev ReturnFn := Stepping → Nat → Int64 → Handoff → String → Bool → Notice → StepRecord → Stepping

/-- Row 5: a failed fix's work returns where `ReturnsTo` says, the task's count of returns rises by
one, a fix that names no step counts one round, and the fix's run ends failed, naming that place.
The task is the first of its id (the plan's ids are distinct), and its line is shorter than `2 ^ 62`
steps, so its places are the numbers of its steps. -/
def FailedFixRule (rw : ReturnFn) : Prop :=
  ∀ (st : Stepping) (ti : Nat) (rt : Int64) (c : Handoff) (reason : String) (round : Bool) (ended : Notice)
    (worked : StepRecord),
    ti < st.s.tasks.length → (taskIndex st.s.tasks (st.s.tasks.getD ti default).id).1 = ti →
    FixAt (st.s.tasks.getD ti default) → (st.s.tasks.getD ti default).line.length < 2 ^ 62 →
    let T := st.s.tasks.getD ti default
    let out := rw st ti rt c reason round ended worked
    let T' := out.s.tasks.getD ti default
    ReturnsTo T rt T'.«at» ∧ T'.pass = T.pass + 1 ∧ (¬ 0 < rt → T'.rounds = T.rounds + 1) ∧
      EndsFailed out.effects T'.«at»

/-- The rule's other side: a failed step at a step place that is no fix, of a task that implements,
with a step of the type implementation before it, naming no step and counting no review round,
returns there with its rounds as they were. -/
def NonFixUncounted (rw : ReturnFn) : Prop :=
  ∀ (st : Stepping) (ti : Nat) (rt : Int64) (c : Handoff) (reason : String) (ended : Notice) (worked : StepRecord),
    ti < st.s.tasks.length → (taskIndex st.s.tasks (st.s.tasks.getD ti default).id).1 = ti →
    (stepAt (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at»).2 = true →
    (stepAt (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at»).1.implements = false →
    implements (st.s.tasks.getD ti default) = true → (st.s.tasks.getD ti default).line.length < 2 ^ 62 →
    (∃ j, ImplBefore (st.s.tasks.getD ti default) j) → ¬ 0 < rt →
    ((rw st ti rt c reason false ended worked).s.tasks.getD ti default).rounds = (st.s.tasks.getD ti default).rounds

/-! ## The proofs -/

theorem defectOf_implements {s : State} {t : Task} (rt : Int64) (h : implements t = true) :
    defectOf s t rt = ("", false) := by
  unfold defectOf
  simp [h]

theorem returnAttested_implements {st : Stepping} {ti : Nat} (c : Handoff) (round : Bool)
    (h : implements (st.s.tasks.getD ti default) = true) : returnAttested st ti c round = (false, st) := by
  unfold returnAttested
  simp only [id_pure, id_run, h, Bool.or_true, Bool.true_or, ↓reduceIte]

/-- What the task at `ti` holds after a return that `returnWork_eq` writes, from the task the
count of the round leaves. -/
theorem returned_task (st : Stepping) (ti : Nat) (rt : Int64) (c : Handoff) (reason : String) (round : Bool)
    (ended : Notice) (worked : StepRecord) (hti : ti < st.s.tasks.length)
    (hfirst : (taskIndex st.s.tasks (st.s.tasks.getD ti default).id).1 = ti)
    (himp : implements (st.s.tasks.getD ti default) = true)
    (hne : (returnPlace (st.s.tasks.getD ti default) rt).1 ≠ 0) :
    let T := st.s.tasks.getD ti default
    let P := returnPlace T rt
    let out := returnWork st ti rt c reason round ended worked
    let T' := out.s.tasks.getD ti default
    T'.«at» = P.1 ∧ T'.pass = T.pass + 1 ∧
      ((round || P.2) = true → T'.rounds = T.rounds + 1) ∧ ((round || P.2) = false → T'.rounds = T.rounds) ∧
      EndsFailed out.effects P.1 := by
  intro T P out T'
  have heq := returnWork_eq st ti rt c reason round ended worked (defectOf_implements rt himp)
    (returnAttested_implements c round himp) hne
  let T2 : Task := { T with wait := "", «at» := P.1, pass := T.pass + 1,
                            reruns := if (P.1 == T.«at») = true then T.reruns + 1 else 0 }
  let ct := if (round || P.2) = true then countRound st.s T2 st.s.pullRequest T.«at» else (T2, [])
  have hct : ct.1.id = T.id ∧ ct.1.«at» = P.1 ∧ ct.1.pass = T.pass + 1 ∧
      ((round || P.2) = true → ct.1.rounds = T.rounds + 1) ∧ ((round || P.2) = false → ct.1.rounds = T.rounds) := by
    by_cases hc : (round || P.2) = true
    · have hk := countRound_key st.s T2 st.s.pullRequest T.«at»
      have hct : ct = countRound st.s T2 st.s.pullRequest T.«at» := by simp only [ct, hc, ↓reduceIte]
      rw [hct]
      exact ⟨hk.1, hk.2.1, hk.2.2.1, fun _ => hk.2.2.2.1, fun h => by rw [hc] at h; cases h⟩
    · have hct : ct = (T2, []) := by simp only [ct, hc, Bool.false_eq_true, ↓reduceIte]
      rw [hct]
      exact ⟨rfl, rfl, rfl, fun h => absurd h hc, fun _ => rfl⟩
  have hout : out = tailOf st ti ct.1 ct.2 (P.1 == T.«at») c reason ended
      { worked with result := ResultFailed, returnedTo := P.1 } :=
    heq
  obtain ⟨hkey, i, hlast⟩ := tailOf_spec st ti ct.1 ct.2 (P.1 == T.«at») c reason ended
    { worked with result := ResultFailed, returnedTo := P.1 } hti (hct.1.symm ▸ rfl) (by rw [hct.1]; exact hfirst)
  rw [← hout] at hkey hlast
  have hk : T'.id = ct.1.id ∧ T'.«at» = ct.1.«at» ∧ T'.pass = ct.1.pass ∧ T'.rounds = ct.1.rounds := by
    simp only [key, Prod.mk.injEq] at hkey
    exact ⟨hkey.1, hkey.2.1, hkey.2.2.1, hkey.2.2.2.1⟩
  refine ⟨hk.2.1.trans hct.2.1, hk.2.2.1.trans hct.2.2.1, fun h => hk.2.2.2.trans (hct.2.2.2.1 h),
    fun h => hk.2.2.2.trans (hct.2.2.2.2 h), _, hlast, rfl, rfl, rfl⟩

/-- `returnPlace` read as the rule, for a task that stands at a step place. -/
theorem returnPlace_spec (t : Task) (rt : Int64) (hok : (stepAt t t.«at»).2 = true) (hN : t.line.length < 2 ^ 62) :
    ReturnsTo t rt (returnPlace t rt).1 ∧ (returnPlace t rt).1 ≠ 0 ∧
      (¬ 0 < rt → (∃ j, ImplBefore t j) → (returnPlace t rt).2 = failedFix t) ∧
      (¬ 0 < rt → (¬ ∃ j, ImplBefore t j) → (returnPlace t rt).2 = true) ∧
      (0 < rt → (returnPlace t rt).2 = false) := by
  obtain ⟨hs1, hs2⟩ := returnTarget_spec t hN
  have hat := at_ne_zero_of_stepAt hok
  by_cases hr : 0 < rt
  · have hrp : returnPlace t rt = (rt, false) := by
      have hr' : rt > 0 := hr
      simp only [returnPlace, hr', ↓reduceIte]
    rw [hrp]
    refine ⟨⟨fun _ => rfl, fun h => absurd hr h, fun h => absurd hr h⟩, ?_, fun h => absurd hr h,
      fun h => absurd hr h, fun _ => rfl⟩
    intro h0
    have h0' : rt = 0 := h0
    rw [h0'] at hr
    exact absurd hr (by decide)
  · have hr' : ¬ rt > 0 := hr
    by_cases hex : ∃ j, ImplBefore t j
    · obtain ⟨j, hq, hjb, hfirst⟩ := hs1 hex
      have hj : (j : Nat) + 1 < 2 ^ 63 := by have := hjb.1; omega
      have hne : returnTarget t ≠ 0 := by rw [hq]; exact ofNat_ne_zero hj
      have hne' : (returnTarget t != 0) = true := by simpa using hne
      have hrp : returnPlace t rt = (returnTarget t, failedFix t) := by
        simp only [returnPlace, hr', hne', ↓reduceIte]
      rw [hrp]
      exact ⟨⟨fun h => absurd h hr, fun _ _ => ⟨j, hq, hjb, hfirst⟩, fun _ h => absurd hex h⟩, hne,
        fun _ _ => rfl, fun _ h => absurd hex h, fun h => absurd h hr⟩
    · have h0 : (returnTarget t != 0) = false := by simp [hs2 hex]
      have hrp : returnPlace t rt = (t.«at», true) := by
        simp only [returnPlace, hr', h0, Bool.false_eq_true, ↓reduceIte]
      rw [hrp]
      exact ⟨⟨fun h => absurd h hr, fun _ h => absurd h hex, fun _ _ => rfl⟩, hat, fun _ h => absurd h hex,
        fun _ _ => rfl, fun h => absurd h hr⟩

/-- Row 5 holds of the copy. -/
theorem failed_fix_returns : FailedFixRule returnWork := by
  intro st ti rt c reason round ended worked hti hfirst hfix hN
  intro T out T'
  have himp : implements T = true := implements_of_stepAt hfix.2
  obtain ⟨hspec, hne, hcf, hcn, -⟩ := returnPlace_spec T rt hfix.1 hN
  obtain ⟨hat, hpass, hcount, -, hend⟩ := returned_task st ti rt c reason round ended worked hti hfirst himp hne
  have hfix' : failedFix T = true := hfix.2
  refine ⟨hat ▸ hspec, hpass, fun hr => hcount ?_, hat ▸ hend⟩
  by_cases hex : ∃ j, ImplBefore T j
  · rw [hcf hr hex, hfix']; simp
  · rw [hcn hr hex]; simp

/-- The rule's other side holds of the copy. -/
theorem non_fix_uncounted : NonFixUncounted returnWork := by
  intro st ti rt c reason ended worked hti hfirst hok hnot himp hN hex hr
  obtain ⟨-, hne, hcf, -, -⟩ := returnPlace_spec _ rt hok hN
  obtain ⟨-, -, -, hcount, -⟩ := returned_task st ti rt c reason false ended worked hti hfirst himp hne
  apply hcount
  rw [hcf hr hex]
  show (false || (stepAt (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at»).1.implements) = false
  rw [hnot]
  rfl

/-- Corollary in the ruling's words: a failed fix that names no step and is its task's only step of the
type implementation runs again itself. -/
theorem only_fix_runs_again (st : Stepping) (ti : Nat) (c : Handoff) (reason : String) (round : Bool)
    (ended : Notice) (worked : StepRecord) (hti : ti < st.s.tasks.length)
    (hfirst : (taskIndex st.s.tasks (st.s.tasks.getD ti default).id).1 = ti)
    (hfix : FixAt (st.s.tasks.getD ti default)) (hN : (st.s.tasks.getD ti default).line.length < 2 ^ 62)
    (honly : ∀ j, j < (st.s.tasks.getD ti default).line.length →
      ((st.s.tasks.getD ti default).line.getD j default).implements = true →
      Int64.ofNat (j + 1) = (st.s.tasks.getD ti default).«at») :
    ((returnWork st ti 0 c reason round ended worked).s.tasks.getD ti default).«at» =
      (st.s.tasks.getD ti default).«at» := by
  obtain ⟨⟨-, -, h3⟩, -, -, -⟩ := failed_fix_returns st ti 0 c reason round ended worked hti hfirst hfix hN
  apply h3 (by decide)
  intro ⟨j, hj⟩
  have heq := honly j hj.1 hj.2.2.1
  have hlt := hj.2.1
  have hjl := hj.1
  rw [← heq, ofNat_toInt (by omega)] at hlt
  omega

/-! ## Examples -/

/-- The coder's passed row of step 1 of task `b`. -/
def coded : Row :=
  { (default : Row) with
    task := "b", place := 1, role := "coder", claim := "LEG-7/coder", commit := "h1", verdict := VerdictPass,
    summary := "coded", completed := 100 }

/-- Task `b` of `LEG-7`: the coder's step 1 and the fixer's step 2, both of the type
implementation, before its implementer; the coder passed and the fixer runs. -/
def refixing : State :=
  { (issue [task "b" [coder, fixer, implementer] 2] [run "b" 1 "coder" 1, run "b" 2 "fixer" 1]) with
    rows := [coded] }

def fixerFails : Report := reportOf "fixer-fail" "fixer" "b" 1 VerdictFail "fix fails"

/-- Reachable: the fixer's failure, a full `step`, returns task `b` to the coder's step, the
implementation step before it, as one counted return. -/
theorem refix_returns_counted :
    let out := step refixing (NewReport 200 fixerFails)
    (out.1.tasks.getD 0 default).«at» = 1 ∧ (out.1.tasks.getD 0 default).pass = 1 ∧
      (out.1.tasks.getD 0 default).rounds = 1 ∧
      out.2.any (fun e => e.kind == EffectEndStep && e.step.result == ResultFailed && e.step.returnedTo == 1) := by
  decide

/-- With the round cap at 1, that counted return reaches the cap: the cap's message is posted and the
owner told `pr-blocked`. -/
theorem refix_capped_tells :
    let out := step { refixing with roundCap := 1 } (NewReport 200 fixerFails)
    out.2.any (fun e => e.kind == EffectPost) ∧
      out.2.any (fun e => e.kind == EffectNotice && e.notice.kind == NoticePullRequestBlocked) := by
  decide

/-- Task `b` whose first step is a fix, with the implementer after it. -/
def fixing : State := issue [task "b" [coder, implementer] 1] [run "b" 1 "coder" 1]

/-- Reachable: a failed fix with no implementation step before it runs again itself, counted. -/
theorem first_fix_runs_again :
    let out := step fixing (NewReport 200 (reportOf "coder-fail" "coder" "b" 1 VerdictFail "fix fails"))
    (out.1.tasks.getD 0 default).«at» = 1 ∧ (out.1.tasks.getD 0 default).rounds = 1 := by
  decide

/-- Task `a` at its tester, after its implementer. -/
def testing : State := issue [task "a" [implementer, tester] 2] [run "a" 1 Implementer 1, run "a" 2 Tester 1]

/-- Reachable, the other side: a failed tester returns to the implementer and counts no round. -/
theorem tester_returns_uncounted :
    let out := step testing
      (NewReport 200 { reportOf "tester-fail" Tester "a" 1 VerdictFail "tests fail" with body := "{}" })
    (out.1.tasks.getD 0 default).«at» = 1 ∧ (out.1.tasks.getD 0 default).rounds = 0 := by
  decide

/-- info: 'Workflow.Rows.FailedFix.failed_fix_returns' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms failed_fix_returns
/-- info: 'Workflow.Rows.FailedFix.non_fix_uncounted' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms non_fix_uncounted
/-- info: 'Workflow.Rows.FailedFix.only_fix_runs_again' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms only_fix_runs_again
/--
info: 'Workflow.Rows.FailedFix.refix_returns_counted' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms refix_returns_counted

end Workflow.Rows.FailedFix

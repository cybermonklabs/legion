import Cores.Workflow.Step

/-!
# The judgement of the checks held at a tested head, read from doc.go

doc.go's section "The testing decision" judges each check of the set held at a report's tested head: it waits, passes
or fails. This module states that judgement in doc.go's words (`stateAt`, `entryAt`, `judge`, `waitsOn`, `failsOn`),
proves the copy's lookups and judging loop compute it (`checkStateOf_eq`, `testedStatesOf_eq`, `judgeStates_eq`), and
proves of the copy's `judgeStates` each rule of the judgement, a property of the judging function (`JudgeWaitsMissing`
and the rest, proved by `judge_waits_missing` and the rest), so that a plant of one changed condition, one
`Faults/Testing*.lean` each, is refuted by a concrete run of `Witnesses/Testing.lean`.
-/

namespace Workflow.TestingRules

/-! ## The rule's words -/

/-- doc.go: the state held of `check`, the first that names it. -/
def stateAt (states : List CheckState) (check : String) : Option CheckState :=
  states.find? (·.check == check)

/-- doc.go: "Tested holds ... an entry of T at head". -/
def entryAt (tested : List TestedStates) (task head : String) : Option TestedStates :=
  tested.find? fun ts => ts.task == task && ts.head == head

/-- doc.go: "a check whose state names a CICase, whose job has not Ended and whose Reason is no_result or
read_failed". -/
def Pending (c : CheckState) : Bool :=
  c.ciCase != "" && !c.ended && (c.reason == reasonNoResult || c.reason == reasonReadFailed)

/-- doc.go's judgement of one check of the set: `none` where it waits, `some none` where it passes or is not judged,
`some (some f)` where it fails as `f`. "a check with no state held waits; with LeavesCI, a check whose state names a
CICase is not judged; yes passes; a [Pending] check waits, but fails, naming former as its MovedTo, where observed;
every other state fails." `movedTo` is former where observed, else "". -/
def judge (states : List CheckState) (leavesCI : Bool) (movedTo : String) (check : String) :
    Option (Option FailingCheck) :=
  match stateAt states check with
  | none => none
  | some c =>
    if leavesCI && c.ciCase != "" then some none
    else if c.state == stateYes then some none
    else if Pending c then
      if movedTo == "" then none else some (some ⟨check, c.state, c.reason, movedTo⟩)
    else some (some ⟨check, c.state, c.reason, ""⟩)

/-- The checks of `checks`, in order, that wait. -/
def waitsIn (states : List CheckState) (leavesCI : Bool) (movedTo : String) (checks : List String) : List String :=
  checks.filter fun c => (judge states leavesCI movedTo c).isNone

/-- The checks of `checks`, in order, that fail. -/
def failsIn (states : List CheckState) (leavesCI : Bool) (movedTo : String) (checks : List String) :
    List FailingCheck :=
  checks.filterMap fun c => (judge states leavesCI movedTo c).join

/-- doc.go: "each of Checks in its order": the checks of the set held at the head that wait. -/
def waitsOn (ts : TestedStates) (leavesCI : Bool) (movedTo : String) : List String :=
  waitsIn ts.states leavesCI movedTo ts.checks

/-- The checks of the set held at the head that fail. -/
def failsOn (ts : TestedStates) (leavesCI : Bool) (movedTo : String) : List FailingCheck :=
  failsIn ts.states leavesCI movedTo ts.checks

/-! ## The copy's loops -/

theorem find_loop {α : Type} (c : α → Bool) : ∀ l : List α,
    (forIn (m := Id) l ((none : Option (α × Bool)), ()) fun w _ =>
      if c w = true then pure (ForInStep.done (some (w, true), ())) else pure (ForInStep.yield (none, ()))) =
      ((l.find? c).map (fun w => (w, true)), ())
  | [] => rfl
  | a :: l => by
    rw [List.forIn_cons]
    by_cases h : c a = true
    · simp [h]; rfl
    · simp only [h, Bool.false_eq_true, ↓reduceIte, pure_bind, List.find?_cons]
      exact find_loop c l

/-- The copy's `checkStateOf` is `stateAt`. -/
theorem checkStateOf_eq (states : List CheckState) (check : String) :
    checkStateOf states check = match stateAt states check with
      | some c => (c, true)
      | none => (default, false) := by
  unfold checkStateOf stateAt
  have h := find_loop (fun s : CheckState => s.check == check) states
  simp only [Id.run, h]
  cases states.find? (fun s => s.check == check) <;> rfl

/-- The copy's test that the set holds a check's state is the rule's. -/
theorem checkStateOf_held (states : List CheckState) (check : String) :
    (checkStateOf states check).2 = (stateAt states check).isSome := by
  rw [checkStateOf_eq]
  cases stateAt states check <;> rfl

/-- The copy's `testedStatesOf` is `entryAt`. -/
theorem testedStatesOf_eq (tested : List TestedStates) (task head : String) :
    testedStatesOf tested task head = match entryAt tested task head with
      | some ts => (ts, true)
      | none => (default, false) := by
  unfold testedStatesOf entryAt
  have h := find_loop (fun ts : TestedStates => ts.task == task && ts.head == head) tested
  simp only [Id.run, h]
  cases tested.find? (fun ts => ts.task == task && ts.head == head) <;> rfl

/-- One check's step of the copy's judging loop. -/
def judgeStep (states : List CheckState) (leavesCI : Bool) (movedTo : String) (check : String)
    (acc : List String × List FailingCheck) : List String × List FailingCheck :=
  match judge states leavesCI movedTo check with
  | none => (acc.1 ++ [check], acc.2)
  | some none => acc
  | some (some f) => (acc.1, acc.2 ++ [f])

theorem forIn_yield {β : Type} {B : String → β → Id (ForInStep β)} (g : String → β → β)
    (hB : ∀ c acc, B c acc = ForInStep.yield (g c acc)) :
    ∀ (cs : List String) (acc : β), forIn cs acc B = cs.foldl (fun acc c => g c acc) acc
  | [], _ => rfl
  | c :: cs, acc => by
    rw [List.forIn_cons, hB]
    exact forIn_yield g hB cs (g c acc)

theorem judge_foldl (states : List CheckState) (leavesCI : Bool) (movedTo : String) :
    ∀ (cs : List String) (w : List String) (f : List FailingCheck),
      cs.foldl (fun acc c => judgeStep states leavesCI movedTo c acc) (w, f) =
        (w ++ waitsIn states leavesCI movedTo cs, f ++ failsIn states leavesCI movedTo cs)
  | [], w, f => by simp [waitsIn, failsIn]
  | c :: cs, w, f => by
    rw [List.foldl_cons]
    rcases hj : judge states leavesCI movedTo c with _ | _ | x
    · have h : judgeStep states leavesCI movedTo c (w, f) = (w ++ [c], f) := by simp [judgeStep, hj]
      rw [h, judge_foldl states leavesCI movedTo cs]
      simp [waitsIn, failsIn, hj]
    · have h : judgeStep states leavesCI movedTo c (w, f) = (w, f) := by simp [judgeStep, hj]
      rw [h, judge_foldl states leavesCI movedTo cs]
      simp [waitsIn, failsIn, hj]
    · have h : judgeStep states leavesCI movedTo c (w, f) = (w, f ++ [x]) := by simp [judgeStep, hj]
      rw [h, judge_foldl states leavesCI movedTo cs]
      simp [waitsIn, failsIn, hj]

/-- The copy's `judgeStates` is the rule's judgement: the checks that wait and the checks that fail. -/
theorem judgeStates_eq (ts : TestedStates) (leavesCI : Bool) (movedTo : String) :
    judgeStates ts leavesCI movedTo = (waitsOn ts leavesCI movedTo, failsOn ts leavesCI movedTo) := by
  unfold judgeStates
  simp only [Id.run_bind]
  rw [forIn_yield (judgeStep ts.states leavesCI movedTo)]
  · rw [judge_foldl]
    rfl
  · intro c acc
    rcases acc with ⟨w, f⟩
    simp only
    rw [checkStateOf_eq]
    unfold judgeStep judge
    rcases hs : stateAt ts.states c with _ | x
    · simp <;> rfl
    · simp only [Pending]
      by_cases h1 : (leavesCI && x.ciCase != "") = true
      · simp [h1] <;> rfl
      · by_cases h2 : (x.state == stateYes) = true
        · simp [h1, h2] <;> rfl
        · by_cases h3 : (x.ciCase != "" && !x.ended && (x.reason == reasonNoResult || x.reason == reasonReadFailed)) = true
          · by_cases h4 : (movedTo == "") = true
            · simp [h1, h2, h3, h4] <;> rfl
            · simp [h1, h2, h3, h4] <;> rfl
          · simp [h1, h2, h3] <;> rfl

end TestingRules

open TestingRules

/-- doc.go: "a check with no state held waits". -/
def JudgeWaitsMissing (judgeFn : TestedStates → Bool → String → List String × List FailingCheck) : Prop :=
  ∀ (ts : TestedStates) (leavesCI : Bool) (movedTo check : String), check ∈ ts.checks →
    stateAt ts.states check = none → check ∈ (judgeFn ts leavesCI movedTo).1

/-- doc.go: "yes passes", and every other state of a judged check waits or fails: a judged check is neither waited
on nor failed exactly where its state is yes. -/
def JudgePassIffYes (judgeFn : TestedStates → Bool → String → List String × List FailingCheck) : Prop :=
  ∀ (ts : TestedStates) (leavesCI : Bool) (movedTo check : String) (c : CheckState), check ∈ ts.checks →
    stateAt ts.states check = some c → ¬ (leavesCI = true ∧ c.ciCase ≠ "") →
    ((check ∉ (judgeFn ts leavesCI movedTo).1 ∧ ∀ f ∈ (judgeFn ts leavesCI movedTo).2, f.check ≠ check) ↔
      c.state = stateYes)

/-- doc.go: "with LeavesCI, a check whose state names a CICase is not judged". -/
def JudgeLeavesCISkipsCI (judgeFn : TestedStates → Bool → String → List String × List FailingCheck) : Prop :=
  ∀ (ts : TestedStates) (movedTo check : String) (c : CheckState), stateAt ts.states check = some c → c.ciCase ≠ "" →
    check ∉ (judgeFn ts true movedTo).1 ∧ ∀ f ∈ (judgeFn ts true movedTo).2, f.check ≠ check

/-- doc.go: a judged check that is not yes and whose CI job has not ended with no result "waits, but fails, naming
former as its MovedTo, where observed": it waits where MovedTo is "", and fails naming MovedTo otherwise. -/
def JudgeFormerHeadFailsNotEnded (judgeFn : TestedStates → Bool → String → List String × List FailingCheck) :
    Prop :=
  ∀ (ts : TestedStates) (leavesCI : Bool) (movedTo check : String) (c : CheckState), check ∈ ts.checks →
    stateAt ts.states check = some c → ¬ (leavesCI = true ∧ c.ciCase ≠ "") → c.state ≠ stateYes →
    Pending c = true →
    (movedTo = "" → check ∈ (judgeFn ts leavesCI movedTo).1) ∧
    (movedTo ≠ "" → ⟨check, c.state, c.reason, movedTo⟩ ∈ (judgeFn ts leavesCI movedTo).2)

namespace TestingRules

/-! ## The judgement -/

theorem mem_waitsOn {ts : TestedStates} {l : Bool} {m c : String} :
    c ∈ waitsOn ts l m ↔ c ∈ ts.checks ∧ (judge ts.states l m c).isNone = true := by
  unfold waitsOn waitsIn
  exact List.mem_filter

theorem mem_failsOn {ts : TestedStates} {l : Bool} {m : String} {f : FailingCheck} :
    f ∈ failsOn ts l m ↔ ∃ c ∈ ts.checks, (judge ts.states l m c).join = some f := by
  unfold failsOn failsIn
  exact List.mem_filterMap

theorem judge_check {states : List CheckState} {l : Bool} {m c : String} {f : FailingCheck}
    (h : (judge states l m c).join = some f) : f.check = c := by
  unfold judge at h
  cases hs : stateAt states c with
  | none => simp [hs] at h
  | some x =>
    simp only [hs] at h
    by_cases h1 : (l && x.ciCase != "") = true
    · simp [h1] at h
    · by_cases h2 : (x.state == stateYes) = true
      · simp [h1, h2] at h
      · by_cases h3 : Pending x = true
        · by_cases h4 : (m == "") = true
          · simp [h1, h2, h3, h4] at h
          · simp only [h1, h2, h3, h4, Bool.false_eq_true, ↓reduceIte, Option.join_some, Option.some.injEq] at h
            rw [← h]
        · simp only [h1, h2, h3, Bool.false_eq_true, ↓reduceIte, Option.join_some, Option.some.injEq] at h
          rw [← h]

/-- A failing check of the judgement at `check` is judged there. -/
theorem failsOn_at {ts : TestedStates} {l : Bool} {m check : String} {f : FailingCheck} (hf : f ∈ failsOn ts l m)
    (heq : f.check = check) : (judge ts.states l m check).join = some f := by
  obtain ⟨c', -, hj⟩ := mem_failsOn.mp hf
  rwa [← (judge_check hj).symm.trans heq]

theorem judge_waits_missing : JudgeWaitsMissing judgeStates := by
  intro ts l m check hmem hnone
  rw [judgeStates_eq]
  exact mem_waitsOn.mpr ⟨hmem, by simp [judge, hnone]⟩

theorem judge_leavesCI_skips_ci : JudgeLeavesCISkipsCI judgeStates := by
  intro ts m check c hs hci
  rw [judgeStates_eq]
  have hj : judge ts.states true m check = some none := by simp [judge, hs, hci]
  refine ⟨fun h => ?_, fun f hf heq => ?_⟩
  · have := (mem_waitsOn.mp h).2
    simp [hj] at this
  · have := failsOn_at hf heq
    simp [hj] at this

theorem judge_pass_iff_yes : JudgePassIffYes judgeStates := by
  intro ts l m check c hmem hs hskip
  rw [judgeStates_eq]
  have hl : (l && c.ciCase != "") = false := by
    cases l <;> simp only [Bool.false_and, Bool.true_and, bne_eq_false_iff_eq] <;> simp_all
  constructor
  · rintro ⟨hw, hf⟩
    apply Classical.byContradiction
    intro hy
    have hy' : (c.state == stateYes) = false := by simpa using hy
    by_cases hp : Pending c = true
    · by_cases hm : (m == "") = true
      · exact hw (mem_waitsOn.mpr ⟨hmem, by simp [judge, hs, hl, hy', hp, hm]⟩)
      · have hm' : (m == "") = false := by simpa using hm
        exact hf ⟨check, c.state, c.reason, m⟩ (mem_failsOn.mpr ⟨check, hmem, by simp [judge, hs, hl, hy', hp, hm']⟩) rfl
    · have hp' : Pending c = false := by simpa using hp
      exact hf ⟨check, c.state, c.reason, ""⟩ (mem_failsOn.mpr ⟨check, hmem, by simp [judge, hs, hl, hy', hp']⟩) rfl
  · intro hy
    have hj : judge ts.states l m check = some none := by simp [judge, hs, hl, hy]
    refine ⟨fun h => ?_, fun f hf heq => ?_⟩
    · have := (mem_waitsOn.mp h).2
      simp [hj] at this
    · have := failsOn_at hf heq
      simp [hj] at this

theorem judge_former_head_fails_not_ended : JudgeFormerHeadFailsNotEnded judgeStates := by
  intro ts l m check c hmem hs hskip hny hp
  rw [judgeStates_eq]
  have hl : (l && c.ciCase != "") = false := by
    cases l <;> simp only [Bool.false_and, Bool.true_and, bne_eq_false_iff_eq] <;> simp_all
  have hy : (c.state == stateYes) = false := by simpa using hny
  refine ⟨fun hm => mem_waitsOn.mpr ⟨hmem, by simp [judge, hs, hl, hy, hp, hm]⟩, fun hm => ?_⟩
  have hm' : (m == "") = false := by simpa using hm
  exact mem_failsOn.mpr ⟨check, hmem, by simp [judge, hs, hl, hy, hp, hm']⟩

/-- info: 'Workflow.TestingRules.judge_waits_missing' depends on axioms: [propext, Quot.sound] -/
#guard_msgs in #print axioms judge_waits_missing
/-- info: 'Workflow.TestingRules.judge_pass_iff_yes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms judge_pass_iff_yes
/-- info: 'Workflow.TestingRules.judge_leavesCI_skips_ci' depends on axioms: [propext, Quot.sound] -/
#guard_msgs in #print axioms judge_leavesCI_skips_ci
/--
info: 'Workflow.TestingRules.judge_former_head_fails_not_ended' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms judge_former_head_fails_not_ended

end Workflow.TestingRules

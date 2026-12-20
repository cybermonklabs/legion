import Cores.ProgressLine.Workflow.ProgressCloseAvail
import Cores.ProgressLine.Workflow.Progress
import Cores.ProgressLine.Workflow.Proofs
import Cores.ProgressLine.Workflow.AgentWaitRules
import Cores.ProgressLine.Workflow.C5Frames
import Cores.ProgressLine.Workflow.ReportRuleSettle
import Cores.ProgressLine.Workflow.C5Queue
import Cores.ProgressLine.Workflow.LackingOnce
import Cores.ProgressLine.Workflow.ReviewHandler
import Cores.ProgressLine.Workflow.DoneOnlyWalk
import Cores.ProgressLine.Workflow.AwaitAgentRepeat
import Cores.ProgressLine.Workflow.SettleRules
import Cores.ProgressLine.Workflow.MainGateRules

namespace ProgressLine
open _root_.Workflow

/-!
# The inductive form of `SelfCovered`: the invariant, its library and the frame of the walk (INFRA-6532)

`SelfCovered` (`ProgressSelfCovered.lean`) is not inductive: a task running past an attesting place carries no
obligation and passes later in `moveOn`. Its inductive form, `SelfCoveredInd`, asks every task that implements to hold
its own current pass (`OwnAt`: found by `evidenceOf`, at its passed head, a pass) at each place its attestation reads
its work at (`AttAt`, `attestedInputs` of a task that implements, `Attest.lean:118-125`) that is behind it
(`Behind`): every such place where it passed, each place before its own, and its own place where it waits for its
attestation (the merge's gate, `passAttested`, `Attest.lean:902-907`). A passed task stands at its line's end (the
clause `Ledger` holds of every task, `Progress.lean:357-359`).

This module holds the definitions, the loader contracts in the form the walk reads (`SelfFrame`), the lemmas on the
evidence (`putAttestation` in key order), the joined inputs (`headOf` of `putInput` in key order) and `Int64`, and the
frame of the walk over every function of the step (`KS`, as `DoneOnlyWalk.lean`'s `KeepsDone`): a stepping keeps the
plan, the evidence and every task's shape of a reference, and each of its tasks keeps the clause in the reference's
evidence (`TaskOK`). The moves are in `ProgressSelfCoveredStep2.lean`.
-/

namespace Workflow

namespace Progress

/-- `p` is a place `t`'s attestation reads its own work at (`attestedInputs` of a task that implements,
`Attest.lean:118-125`): the plan attests, a step of `t`'s line stands at `p` and attests, and `p` is not before `t`'s
last implementation. -/
def AttAt (att : Bool) (t : Task) (p : Int64) : Prop :=
  att = true ∧ (stepAt t p).2 = true ∧ (stepAt t p).1.attests = true ∧ ¬ p < lastImplementation t

/-- `t`'s own evidence at `p` is a current pass: the row `evidenceOf` finds (`Attest.lean:163-167`) is a pass at `t`'s
passed head. -/
def OwnAt (ev : List Attestation) (t : Task) (p : Int64) : Prop :=
  (evidenceOf ev t.id t.id p).2 = true ∧ (evidenceOf ev t.id t.id p).1.sourceHead = t.passedHead ∧
    (evidenceOf ev t.id t.id p).1.verdict = VerdictPass

/-- `p` is behind `t`: `t` passed, `p` is before its place, or `t` waits for its attestation and `p` is not before its
place (a task waits for its attestation at the merge's gate, its line's last step place before the retro and the
merge, so no attesting place comes after it: `no_att_after`). -/
def Behind (t : Task) (p : Int64) : Prop :=
  t.state = TaskPassed ∨ p < t.«at» ∨ t.wait = WaitAttestation ∧ t.«at» ≤ p

/-- What `SelfCoveredInd` asks of one task, in the evidence `ev` of a plan whose attests is `att`: where it implements,
its own current pass at each place its attestation reads that is behind it, and, where it passed, its place at its
line's end. -/
def SelfClause (ev : List Attestation) (att : Bool) (t : Task) : Prop :=
  implements t = true →
    (∀ k < t.line.length, AttAt att t (Int64.ofNat (k + 1)) → Behind t (Int64.ofNat (k + 1)) →
      OwnAt ev t (Int64.ofNat (k + 1))) ∧
    (t.state = TaskPassed → Int64.ofNat t.line.length < t.«at» + 1)

/-- **The inductive invariant.** Each task keeps `SelfClause`. -/
def SelfCoveredInd (s : State) : Prop := ∀ t ∈ s.tasks, SelfClause s.evidence s.attests t

/-- The lines as the walk reads them: bounded (`Rows.Contract`), and each step that attests implements nothing and is
a tester's testing step, a reviewer's reviewing step or a step of a role that is not Legion's (`AttestingShape`). -/
def LinesOK (tasks : List Task) : Prop :=
  ∀ t ∈ tasks, t.line.length < 2 ^ 62 ∧ ∀ step ∈ t.line, step.attests = true → step.implements = false ∧
    (step.phase = Testing ∧ step.role = Tester ∨ step.phase = Reviewing ∧ step.role = Reviewer ∨
      step.phase = StepPhase ∧ isLegionRole step.role = false)

/-- The evidence's key order (`putAttestation`'s comparator, `Attest.lean:180-181`). -/
def evKey (a b : Attestation) : Ordering :=
  (compare a.task b.task).then ((compare a.attester b.attester).then (compare a.position b.position))

/-- The evidence in strictly ascending key order (`EvidenceSorted`). -/
def EvSorted (ev : List Attestation) : Prop := ev.Pairwise fun a b => evKey a b = .lt

/-- A list of inputs in strictly ascending key order. -/
def InputsSorted (l : List Input) : Prop := l.Pairwise fun a b => a.key < b.key

/-- **Loader contract (the joined inputs' order), kept by the Go.** Each task's joined inputs stand in strictly
ascending key order: the loader reads them from the task's map of joined heads (`corerun/workflowcore/load.go:239`,
`inputsOf`, `corerun/workflowcore/report.go:35-43`: one input per key of the map, sorted by key), at every load, so
every state an event reads holds it. -/
def JoinedSorted (s : State) : Prop := ∀ t ∈ s.tasks, InputsSorted t.joinedInputs

/-- **Loader contract (the step places come first), kept by the Go.** On a task's line, no step place
(`isStepPlace`: a step that is no retro and no merge) comes after a place that is none: the loader's line is the
phase each plan step runs as, then the retro and the merge where the task merges
(`corerun/workflowcore/line.go:10-16, 30-46`, `record.Line` `record/plan.go:731-741` at 1f57adef, `plan.Line`
`plan/plan.go:657-675`: "the retro and the merge end every line that holds them", `plan/plan.go:687-688`). -/
def StepsFirst (t : Task) : Prop :=
  ∀ j k : Nat, j < k → k < t.line.length → isStepPlace t (Int64.ofNat (k + 1)) = true →
    isStepPlace t (Int64.ofNat (j + 1)) = true

/-- What the walk reads of a state: distinct task ids, the lines, the evidence in key order, the joined inputs in key
order, and the invariant. -/
structure SelfFrame (s : State) : Prop where
  nodup : (s.tasks.map (·.id)).Nodup
  lines : LinesOK s.tasks
  sorted : EvSorted s.evidence
  joined : JoinedSorted s
  ind : SelfCoveredInd s
  steps : ∀ t ∈ s.tasks, StepsFirst t

end Progress

namespace SelfCovStep

open Progress DoneOnly

set_option linter.unusedSimpArgs false

/-! ## `Int64` -/

theorem toInt_succ (x : Int64) :
    (x + 1).toInt = if x.toInt + 1 < 2 ^ 63 then x.toInt + 1 else x.toInt + 1 - 2 ^ 64 := by
  have hlo := Int64.le_toInt x
  have hhi := Int64.toInt_lt x
  rw [Int64.toInt_add, Int64.toInt_one]
  simp only [Int.bmod]
  split <;> split <;> omega

theorem toInt_ofNat' {k : Nat} (h : k < 2 ^ 63) : (Int64.ofNat k).toInt = (k : Int) := Int64.toInt_ofNat_of_lt h

/-- A place below `x + 1` is below `x` or is `x`. -/
theorem lt_succ_cases {k : Nat} {x : Int64} (hk : k + 1 < 2 ^ 63) (h : Int64.ofNat (k + 1) < x + 1) :
    Int64.ofNat (k + 1) < x ∨ Int64.ofNat (k + 1) = x := by
  have h1 := toInt_ofNat' hk
  rw [Int64.lt_iff_toInt_lt, toInt_succ, h1] at h
  have hhi := Int64.toInt_lt x
  split at h
  · rcases Int.lt_or_eq_of_le (show ((k + 1 : Nat) : Int) ≤ x.toInt by omega) with h2 | h2
    · left; rw [Int64.lt_iff_toInt_lt, h1]; exact h2
    · right; rw [← Int64.toInt_inj, h1]; exact h2
  · omega

/-- Below the line's end, every place of the line is below `x` or is `x`, where the line's end is below `x + 1`. -/
theorem lt_of_end {n k : Nat} {x : Int64} (hn : n < 2 ^ 62) (hk : k < n) (h : Int64.ofNat n < x + 1) :
    Int64.ofNat (k + 1) < x ∨ Int64.ofNat (k + 1) = x := by
  refine lt_succ_cases (by omega) ?_
  have h1 := toInt_ofNat' (show k + 1 < 2 ^ 63 by omega)
  have h2 := toInt_ofNat' (show n < 2 ^ 63 by omega)
  rw [Int64.lt_iff_toInt_lt] at h ⊢
  rw [h1]
  rw [h2] at h
  omega

theorem ofNat_lt_ofNat {a b : Nat} (hb : b < 2 ^ 63) (h : a < b) : Int64.ofNat a < Int64.ofNat b := by
  rw [Int64.lt_iff_toInt_lt, toInt_ofNat' (by omega), toInt_ofNat' hb]
  omega

/-- A place of the line, `k + 1 ≤ n`, is no place above `n`. -/
theorem ofNat_le_ofNat {a b : Nat} (hb : b < 2 ^ 63) (h : a ≤ b) : Int64.ofNat a ≤ Int64.ofNat b := by
  rw [Int64.le_iff_toInt_le, toInt_ofNat' (by omega), toInt_ofNat' hb]
  omega

theorem not_lt_self {x : Int64} : ¬ x < x := Int64.lt_irrefl

/-! ## The lines -/

theorem stepAt_ok {t : Task} {p : Int64} (h : (stepAt t p).2 = true) :
    ¬ p < 1 ∧ ¬ p > Int64.ofNat t.line.length := by
  unfold stepAt at h
  by_cases h1 : p < 1
  · simp [h1] at h
  · by_cases h2 : p > Int64.ofNat t.line.length
    · simp [h2] at h
    · exact ⟨h1, h2⟩

/-- The step `stepAt` answers is a step of the line, or the zero step. -/
theorem stepAt_mem_or (t : Task) (p : Int64) : (stepAt t p).1 ∈ t.line ∨ (stepAt t p).1 = default := by
  unfold stepAt
  split
  · exact Or.inr rfl
  · dsimp only
    rw [List.getD_eq_getElem?_getD]
    rcases h : t.line[(p - 1).toNatClampNeg]? with _ | x
    · exact Or.inr rfl
    · exact Or.inl (List.mem_of_getElem? h)

/-- An attesting step `stepAt` answers is a step of the line. -/
theorem stepAt_mem_of_attests {t : Task} {p : Int64} (h : (stepAt t p).1.attests = true) : (stepAt t p).1 ∈ t.line := by
  rcases stepAt_mem_or t p with h1 | h1
  · exact h1
  · rw [h1] at h; exact absurd h (by decide)

/-- An implementing step `stepAt` answers is a step of the line. -/
theorem stepAt_mem_of_implements {t : Task} {p : Int64} (h : (stepAt t p).1.implements = true) :
    (stepAt t p).1 ∈ t.line := by
  rcases stepAt_mem_or t p with h1 | h1
  · exact h1
  · rw [h1] at h; exact absurd h (by decide)

theorem lines_of {tasks : List Task} (hL : LinesOK tasks) {t : Task} (ht : t ∈ tasks) :
    t.line.length < 2 ^ 62 ∧ ∀ step ∈ t.line, step.attests = true → step.implements = false ∧
      (step.phase = Testing ∧ step.role = Tester ∨ step.phase = Reviewing ∧ step.role = Reviewer ∨
        step.phase = StepPhase ∧ isLegionRole step.role = false) := hL t ht

/-- The step at a task's last implementation implements, so its attestation reads nothing there. -/
theorem not_att_lastImpl {att : Bool} {t : Task} (hN : t.line.length < 2 ^ 62)
    (hA : ∀ step ∈ t.line, step.attests = true → step.implements = false) : ¬ AttAt att t (lastImplementation t) := by
  rintro ⟨-, hok, hat, -⟩
  by_cases h0 : lastImplementation t = 0
  · rw [h0] at hok
    unfold stepAt at hok
    simp at hok
  · have hs := ((Rows.lastImplementation_spec t hN).1 h0).2
    have := hA _ (stepAt_mem_of_attests hat) hat
    rw [hs] at this
    exact absurd this (by decide)

/-- An attesting step is a testing, reviewing or plan role's step: no planning, implementing or retro step attests. -/
theorem att_phase {att : Bool} {t : Task} {p : Int64}
    (hA : ∀ step ∈ t.line, step.attests = true → step.implements = false ∧
      (step.phase = Testing ∧ step.role = Tester ∨ step.phase = Reviewing ∧ step.role = Reviewer ∨
        step.phase = StepPhase ∧ isLegionRole step.role = false)) (h : AttAt att t p) :
    (stepAt t p).1.phase = Testing ∧ (stepAt t p).1.role = Tester ∨
      (stepAt t p).1.phase = Reviewing ∧ (stepAt t p).1.role = Reviewer ∨
      (stepAt t p).1.phase = StepPhase ∧ isLegionRole (stepAt t p).1.role = false :=
  (hA _ (stepAt_mem_of_attests h.2.2.1) h.2.2.1).2

/-! ## What an attestation of a task that implements reads -/

theorem attested_of_att {s : State} {u : Task} {p : Int64} (himp : implements u = true) (h : AttAt s.attests u p) :
    attestedInputs s u p = [u.id] := by
  obtain ⟨h1, h2, h3, h4⟩ := h
  unfold attestedInputs
  rcases hst : stepAt u p with ⟨step, ok⟩
  rw [hst] at h2 h3
  simp only at h2 h3
  subst h2
  simp [h1, h3, himp, h4]

theorem attested_of_not {s : State} {u : Task} {p : Int64} (himp : implements u = true) (h : ¬ AttAt s.attests u p) :
    attestedInputs s u p = [] := by
  unfold attestedInputs
  unfold AttAt at h
  rcases hst : stepAt u p with ⟨step, ok⟩
  rw [hst] at h
  simp only at h
  by_cases h1 : s.attests = true
  · by_cases h2 : ok = true
    · by_cases h3 : step.attests = true
      · have h4 : p < lastImplementation u := Classical.byContradiction fun h4 => h ⟨h1, h2, h3, h4⟩
        simp [h1, h2, h3, himp, h4]
      · simp [h1, h2, h3]
    · simp [h1, h2]
  · simp [h1]

theorem mem_attested {s : State} {u : Task} {p : Int64} {id : String} (himp : implements u = true)
    (h : id ∈ attestedInputs s u p) : id = u.id ∧ AttAt s.attests u p := by
  by_cases ha : AttAt s.attests u p
  · rw [attested_of_att himp ha] at h
    exact ⟨List.mem_singleton.mp h, ha⟩
  · rw [attested_of_not himp ha] at h
    exact absurd h List.not_mem_nil

/-! ## The evidence in key order -/

/-- The row `evidenceOf` matches (`Attest.lean:165`). -/
def evMatch (task attester : String) (position : Int64) (a : Attestation) : Bool :=
  a.task == task && a.attester == attester && a.position == position

theorem evidenceOf_find (ev : List Attestation) (task attester : String) (position : Int64) :
    evidenceOf ev task attester position =
      ((ev.find? (evMatch task attester position)).getD default,
        (ev.find? (evMatch task attester position)).isSome) := by
  unfold evidenceOf
  simp only [Id.run]
  induction ev with
  | nil => rfl
  | cons x xs ih =>
    simp only [List.forIn_cons, List.find?_cons]
    by_cases hx : (x.task == task && x.attester == attester && x.position == position) = true
    · have hm : evMatch task attester position x = true := hx
      simp only [hx, ↓reduceIte, hm]
      rfl
    · have hm : evMatch task attester position x = false := by simpa [evMatch] using hx
      simp only [hx, Bool.false_eq_true, ↓reduceIte, hm]
      exact ih

theorem find?_set_ne {α : Type} {p : α → Bool} {a : α} (ha : p a = false) :
    ∀ (l : List α) (i : Nat), (∀ h : i < l.length, p l[i] = false) → (l.set i a).find? p = l.find? p
  | [], _, _ => rfl
  | x :: xs, 0, h => by
    have hx : p x = false := h (by simp)
    simp [List.find?_cons, ha, hx]
  | x :: xs, i + 1, h => by
    have ih := find?_set_ne ha xs i (fun hi => by
      have := h (by simp only [List.length_cons]; omega)
      rwa [List.getElem_cons_succ] at this)
    rw [List.set_cons_succ, List.find?_cons, List.find?_cons, ih]

theorem find?_insert_ne {α : Type} {p : α → Bool} {a : α} (ha : p a = false) (l : List α) (i : Nat) :
    (l.take i ++ a :: l.drop i).find? p = l.find? p := by
  conv => rhs; rw [← List.take_append_drop i l]
  rw [List.find?_append, List.find?_append, List.find?_cons, ha]

/-- `put` changes no first match of a key it does not write. -/
theorem find?_put_ne {α : Type} [Inhabited α] {l : List α} {v : α} {cmp : α → α → Ordering} {p : α → Bool}
    (hv : p v = false) (heq : ∀ x, cmp x v = .eq → p x = false) : (put l v cmp).find? p = l.find? p := by
  have hf := @binarySearchFunc_found _ _ _ l v cmp
  unfold put
  rcases hb : binarySearchFunc l v cmp with ⟨i, found⟩
  rw [hb] at hf
  dsimp only at hf ⊢
  cases found
  · simp only [Bool.false_eq_true, ↓reduceIte]
    exact find?_insert_ne hv l i
  · simp only [↓reduceIte]
    obtain ⟨-, hc⟩ := hf rfl
    refine find?_set_ne hv l i fun h => ?_
    have := heq _ hc
    rwa [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem h, Option.getD_some] at this

theorem evKey_eq {a b : Attestation} (h : evKey a b = .eq) :
    a.task = b.task ∧ a.attester = b.attester ∧ a.position = b.position := by
  unfold evKey at h
  simp only [Ordering.then_eq_eq] at h
  exact ⟨Std.LawfulEqCmp.eq_of_compare h.1, Std.LawfulEqCmp.eq_of_compare h.2.1,
    Std.LawfulEqCmp.eq_of_compare h.2.2⟩

theorem evKey_keys {a b c : Attestation} (h1 : a.task = b.task) (h2 : a.attester = b.attester)
    (h3 : a.position = b.position) : evKey a c = evKey b c ∧ evKey c a = evKey c b := by
  unfold evKey; rw [h1, h2, h3]; exact ⟨rfl, rfl⟩

theorem evKey_self (a : Attestation) : evKey a a = .eq := by
  unfold evKey
  simp only [Std.ReflCmp.compare_self, Ordering.then]

theorem evMatch_self (a : Attestation) : evMatch a.task a.attester a.position a = true := by
  simp [evMatch]

theorem evMatch_key {x a : Attestation} {task att : String} {pos : Int64} (h : evKey x a = .eq) :
    evMatch task att pos x = evMatch task att pos a := by
  obtain ⟨h1, h2, h3⟩ := evKey_eq h
  unfold evMatch; rw [h1, h2, h3]

theorem evMatch_lt {x a : Attestation} (h : evKey x a = .lt) : evMatch a.task a.attester a.position x = false := by
  cases hm : evMatch a.task a.attester a.position x with
  | false => rfl
  | true =>
    simp only [evMatch, Bool.and_eq_true, beq_iff_eq] at hm
    have := evKey_self a
    rw [← (evKey_keys hm.1.1 hm.1.2 hm.2 (c := a)).1] at this
    rw [h] at this
    exact absurd this (by decide)

/-- A lexicographic comparator is transitive where its parts are. -/
theorem then_lt_trans {α : Type} {f g : α → α → Ordering}
    (hf : ∀ a b c, f a b = .lt → f b c = .lt → f a c = .lt)
    (hfe : ∀ a b, f a b = .eq → ∀ c, f a c = f b c ∧ f c a = f c b)
    (hg : ∀ a b c, g a b = .lt → g b c = .lt → g a c = .lt) {a b c : α}
    (h1 : (f a b).then (g a b) = .lt) (h2 : (f b c).then (g b c) = .lt) : (f a c).then (g a c) = .lt := by
  rw [Ordering.then_eq_lt] at h1 h2 ⊢
  rcases h1 with h1 | ⟨h1, h1'⟩ <;> rcases h2 with h2 | ⟨h2, h2'⟩
  · exact Or.inl (hf a b c h1 h2)
  · left; rw [← (hfe b c h2 a).2]; exact h1
  · left; rw [(hfe a b h1 c).1]; exact h2
  · right; exact ⟨by rw [(hfe a b h1 c).1]; exact h2, hg a b c h1' h2'⟩

/-- A lexicographic comparator answers `.lt` the other way where it answers neither `.lt` nor `.eq`. -/
theorem then_swap {α : Type} {f g : α → α → Ordering} (hfo : ∀ a b, f a b = .gt → f b a = .lt)
    (hfe : ∀ a b, f a b = .eq → f b a = .eq) (hgo : ∀ a b, g a b ≠ .lt → g a b ≠ .eq → g b a = .lt) {a b : α}
    (h1 : (f a b).then (g a b) ≠ .lt) (h2 : (f a b).then (g a b) ≠ .eq) : (f b a).then (g b a) = .lt := by
  cases hf : f a b with
  | lt => rw [hf] at h1; exact absurd rfl h1
  | gt => rw [hfo a b hf]; rfl
  | eq =>
    rw [hfe a b hf]
    rw [hf] at h1 h2
    exact hgo a b h1 h2

theorem cmp_swap {α : Type} [Ord α] [Std.OrientedOrd α] [Std.LawfulEqOrd α] {a b : α}
    (h1 : compare a b ≠ .lt) (h2 : compare a b ≠ .eq) : compare b a = .lt := by
  cases hc : compare a b with
  | lt => exact absurd hc h1
  | eq => exact absurd hc h2
  | gt => exact Std.OrientedCmp.gt_iff_lt.mp hc

theorem cmp_eq_symm {α : Type} [Ord α] [Std.LawfulEqOrd α] {a b : α} (h : compare a b = .eq) :
    compare b a = .eq := by
  rw [Std.LawfulEqCmp.eq_of_compare h]
  exact Std.ReflCmp.compare_self

theorem inner_trans {a b c : Attestation}
    (h1 : (compare a.attester b.attester).then (compare a.position b.position) = .lt)
    (h2 : (compare b.attester c.attester).then (compare b.position c.position) = .lt) :
    (compare a.attester c.attester).then (compare a.position c.position) = .lt :=
  then_lt_trans (f := fun x y : Attestation => compare x.attester y.attester)
    (g := fun x y : Attestation => compare x.position y.position)
    (fun _ _ _ h h' => Std.TransCmp.lt_trans h h')
    (fun x y h z => by
      have := Std.LawfulEqCmp.eq_of_compare h
      exact ⟨by simp only [this], by simp only [this]⟩)
    (fun _ _ _ h h' => Std.TransCmp.lt_trans h h') h1 h2

theorem evKey_trans {a b c : Attestation} (h1 : evKey a b = .lt) (h2 : evKey b c = .lt) : evKey a c = .lt :=
  then_lt_trans (f := fun x y : Attestation => compare x.task y.task)
    (g := fun x y : Attestation => (compare x.attester y.attester).then (compare x.position y.position))
    (fun _ _ _ h h' => Std.TransCmp.lt_trans h h')
    (fun x y h z => by
      have := Std.LawfulEqCmp.eq_of_compare h
      exact ⟨by simp only [this], by simp only [this]⟩)
    (fun _ _ _ h h' => inner_trans h h') h1 h2

theorem evKey_swap {a b : Attestation} (h1 : evKey a b ≠ .lt) (h2 : evKey a b ≠ .eq) : evKey b a = .lt :=
  then_swap (f := fun x y : Attestation => compare x.task y.task)
    (g := fun x y : Attestation => (compare x.attester y.attester).then (compare x.position y.position))
    (fun _ _ h => Std.OrientedCmp.gt_iff_lt.mp h) (fun _ _ h => cmp_eq_symm h)
    (fun _ _ h h' => then_swap (f := fun x y : Attestation => compare x.attester y.attester)
      (g := fun x y : Attestation => compare x.position y.position)
      (fun _ _ h => Std.OrientedCmp.gt_iff_lt.mp h) (fun _ _ h => cmp_eq_symm h)
      (fun _ _ h h' => cmp_swap h h') h h') h1 h2

theorem putAttestation_eq (ev : List Attestation) (a : Attestation) :
    putAttestation ev a =
      if ((evidenceOf ev a.task a.attester a.position).2 &&
          ((compare a.attempt (evidenceOf ev a.task a.attester a.position).1.attempt).then
            (compare a.entry (evidenceOf ev a.task a.attester a.position).1.entry) == .lt)) = true then ev
      else put ev a evKey := rfl

/-- **`putAttestation` changes no row of another key**, in any order of the evidence. -/
theorem evidenceOf_put_ne {ev : List Attestation} {a : Attestation} {task att : String} {pos : Int64}
    (h : evMatch task att pos a = false) :
    evidenceOf (putAttestation ev a) task att pos = evidenceOf ev task att pos := by
  rw [putAttestation_eq]
  split
  · rfl
  · rw [evidenceOf_find, evidenceOf_find, find?_put_ne h (fun x hx => (evMatch_key hx).trans h)]

/-- **`putAttestation` keeps the evidence in key order.** -/
theorem putAttestation_sorted {ev : List Attestation} (hs : EvSorted ev) (a : Attestation) :
    EvSorted (putAttestation ev a) := by
  rw [putAttestation_eq]
  split
  · exact hs
  · refine put_pairwise (R := fun x y => evKey x y = .lt) (fun _ _ => Iff.rfl) (fun _ _ _ h h' => evKey_trans h h')
      (fun _ _ h h' => evKey_swap h h') ?_ hs a
    intro x y h z
    obtain ⟨h1, h2, h3⟩ := evKey_eq h
    have hk := evKey_keys h1 h2 h3 (c := z)
    exact ⟨fun h' => hk.2 ▸ h', fun h' => hk.1 ▸ h'⟩

/-- **`putAttestation` of a row it accepts makes it the row of its key**, over evidence in key order: no row before the
place `put` finds for it is of its key. -/
theorem evidenceOf_put_self {ev : List Attestation} {a : Attestation} (hs : EvSorted ev)
    (hacc : ¬ ((evidenceOf ev a.task a.attester a.position).2 = true ∧
      ((compare a.attempt (evidenceOf ev a.task a.attester a.position).1.attempt).then
        (compare a.entry (evidenceOf ev a.task a.attester a.position).1.entry)) = .lt)) :
    evidenceOf (putAttestation ev a) a.task a.attester a.position = (a, true) := by
  rw [putAttestation_eq]
  have hc : ((evidenceOf ev a.task a.attester a.position).2 &&
      ((compare a.attempt (evidenceOf ev a.task a.attester a.position).1.attempt).then
        (compare a.entry (evidenceOf ev a.task a.attester a.position).1.entry) == .lt)) = false := by
    cases h1 : (evidenceOf ev a.task a.attester a.position).2
    · rfl
    · simp only [Bool.true_and, beq_eq_false_iff_ne, ne_eq]
      exact fun h2 => hacc ⟨h1, h2⟩
  rw [hc]
  simp only [Bool.false_eq_true, ↓reduceIte]
  have hget : ∀ q (h : q < ev.length), ev.getD q default = ev[q] := fun q h => by
    rw [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem h, Option.getD_some]
  have hR : ∀ q r (hq : q < ev.length) (hr : r < ev.length), q < r → evKey ev[q] ev[r] = .lt :=
    fun q r hq hr hqr => List.pairwise_iff_getElem.1 hs q r hq hr hqr
  have hmono : ∀ q r, q ≤ r → r < ev.length → evKey (ev.getD r default) a = .lt →
      evKey (ev.getD q default) a = .lt := by
    intro q r hqr hr h
    rcases Nat.lt_or_eq_of_le hqr with hqr | rfl
    · rw [hget q (by omega)]
      rw [hget r hr] at h
      exact evKey_trans (hR q r (by omega) hr hqr) h
    · exact h
  obtain ⟨hle, hlo, -, -⟩ := Queue.spec ev a evKey hmono
  -- the list `put` leaves is the rows before the place it found, then `a`, then the rest
  have hshape : ∃ rest, put ev a evKey = ev.take (binarySearchFunc ev a evKey).1 ++ a :: rest := by
    have hf := @binarySearchFunc_found _ _ _ ev a evKey
    unfold put
    rcases hb : binarySearchFunc ev a evKey with ⟨i, found⟩
    rw [hb] at hf
    dsimp only at hf ⊢
    cases found
    · exact ⟨ev.drop i, by simp⟩
    · obtain ⟨hi, -⟩ := hf rfl
      refine ⟨ev.drop (i + 1), ?_⟩
      simp only [↓reduceIte]
      simp only [List.set_eq_take_append_cons_drop, hi, ↓reduceIte]
  obtain ⟨rest, hrest⟩ := hshape
  have hnone : (ev.take (binarySearchFunc ev a evKey).1).find? (evMatch a.task a.attester a.position) = none := by
    rw [List.find?_eq_none]
    intro x hx
    obtain ⟨q, hq, rfl⟩ := List.getElem_of_mem hx
    simp only [List.length_take] at hq
    have hq1 : q < (binarySearchFunc ev a evKey).1 := by omega
    have hq2 : q < ev.length := by omega
    have := hlo q hq1
    rw [hget q hq2] at this
    rw [List.getElem_take]
    simpa using evMatch_lt this
  rw [evidenceOf_find, hrest, List.find?_append, hnone, List.find?_cons, evMatch_self]
  rfl

/-! ## The joined inputs in key order -/

theorem putInput_sorted {l : List Input} (hl : InputsSorted l) (x : Input) : InputsSorted (putInput l x) := by
  have hlt : ∀ a b : Input, compare a.key b.key = .lt ↔ a.key < b.key := fun a b => string_compare_lt _ _
  refine put_pairwise (R := fun a b : Input => a.key < b.key) hlt (fun a b c => String.lt_trans) ?_ ?_ hl x
  · intro a b h1 h2
    cases hc : compare a.key b.key with
    | lt => exact absurd hc h1
    | eq => exact absurd hc h2
    | gt => exact (string_compare_gt _ _).1 hc
  · intro a b h c
    have hab : a.key = b.key := Std.LawfulEqOrd.eq_of_compare h
    exact ⟨fun h' => hab ▸ h', fun h' => hab ▸ h'⟩

/-- The joined inputs `completionInputs` keeps of a task that implements (`Attest.lean:148-152`): the keys of what was
read of them are left out (an attestation head, the head its own read covered, and the digest the read compared). -/
def joinedKeep (i : Input) : Bool :=
  !("attestation:".toList.isPrefixOf i.key.toList) && !("head:".toList.isPrefixOf i.key.toList) &&
    !("read:".toList.isPrefixOf i.key.toList)

theorem keepLoop (l acc : List Input) :
    Id.run (forIn l acc fun «in» r =>
      if (!"attestation:".toList.isPrefixOf «in».key.toList && !"head:".toList.isPrefixOf «in».key.toList &&
          !"read:".toList.isPrefixOf «in».key.toList) = true then
        pure (ForInStep.yield (r ++ [«in»]))
      else pure (ForInStep.yield r)) = acc ++ l.filter joinedKeep := by
  induction l generalizing acc with
  | nil => simp
  | cons x xs ih =>
    rw [List.forIn_cons]
    by_cases hx : joinedKeep x = true
    · have hx' : (!"attestation:".toList.isPrefixOf x.key.toList && !"head:".toList.isPrefixOf x.key.toList &&
          !"read:".toList.isPrefixOf x.key.toList) = true := hx
      simp only [hx', ↓reduceIte]
      show Id.run (forIn xs (acc ++ [x]) _) = _
      rw [ih, List.filter_cons_of_pos hx, List.append_assoc]
      rfl
    · have hx' : (!"attestation:".toList.isPrefixOf x.key.toList && !"head:".toList.isPrefixOf x.key.toList &&
          !"read:".toList.isPrefixOf x.key.toList) = false :=
        (Bool.eq_false_iff.mpr hx : joinedKeep x = false)
      simp only [hx', Bool.false_eq_true, ↓reduceIte]
      show Id.run (forIn xs acc _) = _
      rw [ih, List.filter_cons_of_neg hx]

/-- **What a completion of a task that implements must read at an attesting place** (`Attest.lean:141-157`): its
joined inputs but its read heads, with its own id put at its passed head. -/
theorem completionInputs_impl {s : State} {u : Task} {p : Int64} (himp : implements u = true)
    (ha : AttAt s.attests u p) (hh : (taskOf s.tasks u.id).1.passedHead ≠ "") :
    completionInputs s u p =
      (putInput (u.joinedInputs.filter joinedKeep) { key := u.id, head := (taskOf s.tasks u.id).1.passedHead },
        true) := by
  unfold completionInputs
  simp only [himp, ↓reduceIte, Id.run_bind]
  rw [keepLoop, attested_of_att himp ha]
  simp only [List.nil_append, List.forIn_cons, List.forIn_nil, bne_self_eq_false, Bool.and_false, Bool.or_false]
  have hh' : ((taskOf s.tasks u.id).1.passedHead == "") = false := by simpa using hh
  simp only [hh', Bool.false_eq_true, ↓reduceIte]
  rfl

/-- Over a list of inputs sorted by key, the input `putInput` writes is the one `headOf` finds at its key. A private
copy of `Progress.headOf_putInput` (`ProgressRelease.lean:344-397`, the same statement and proof), so this chain does
not import `ProgressRelease`. -/
private theorem headOf_putInput_sorted {l : List Input} (hl : l.Pairwise (fun a b => a.key < b.key)) (x : Input) :
    headOf (putInput l x) x.key = x.head := by
  have hlt : ∀ a b : Input, compare a.key b.key = .lt ↔ a.key < b.key := fun a b => string_compare_lt _ _
  have hsorted : (putInput l x).Pairwise (fun a b => a.key < b.key) := by
    refine put_pairwise (R := fun a b : Input => a.key < b.key) hlt (fun a b c => String.lt_trans) ?_ ?_ hl x
    · intro a b h1 h2
      have hne : compare a.key b.key ≠ .lt ∧ compare a.key b.key ≠ .eq := ⟨h1, h2⟩
      cases hc : compare a.key b.key with
      | lt => exact absurd hc hne.1
      | eq => exact absurd hc hne.2
      | gt => exact (string_compare_gt _ _).1 hc
    · intro a b h c
      have hab : a.key = b.key := Std.LawfulEqOrd.eq_of_compare h
      exact ⟨fun h' => hab ▸ h', fun h' => hab ▸ h'⟩
  generalize hL : putInput l x = L at hsorted
  have hmem : x ∈ L := by rw [← hL]; exact mem_put_self l x _
  have hget : ∀ q (h : q < L.length), L.getD q default = L[q] := fun q h => by
    rw [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem h, Option.getD_some]
  have hR : ∀ q r (hq : q < L.length) (hr : r < L.length), q < r → L[q].key < L[r].key :=
    fun q r hq hr hqr => List.pairwise_iff_getElem.1 hsorted q r hq hr hqr
  have hmono : ∀ q r, q ≤ r → r < L.length → compare (L.getD r default).key x.key = .lt →
      compare (L.getD q default).key x.key = .lt := by
    intro q r hqr hr h
    rcases Nat.lt_or_eq_of_le hqr with hqr | rfl
    · rw [hget q (by omega)]
      rw [hget r hr] at h
      exact (string_compare_lt _ _).2 (String.lt_trans (hR q r (by omega) hr hqr) ((string_compare_lt _ _).1 h))
    · exact h
  obtain ⟨-, hlo, hhi, hfound⟩ := Queue.spec L x.key (fun a k => compare a.key k) hmono
  obtain ⟨p, hp, hpx⟩ := List.getElem_of_mem hmem
  generalize hb : binarySearchFunc L x.key (fun a k => compare a.key k) = res at hlo hhi hfound
  obtain ⟨j, found⟩ := res
  dsimp only at hlo hhi hfound
  have hpj : j ≤ p := by
    refine Nat.le_of_not_lt fun hjp => ?_
    have := hlo p hjp
    rw [hget p hp, hpx] at this
    exact absurd ((string_compare_lt _ _).1 this) (String.lt_irrefl _)
  have hjp : p ≤ j := by
    refine Nat.le_of_not_lt fun hpj' => ?_
    have h1 := hhi j (Nat.le_refl j) (by omega)
    rw [hget j (by omega)] at h1
    have h2 := hR j p (by omega) hp hpj'
    rw [hpx] at h2
    exact h1 ((string_compare_lt _ _).2 h2)
  have hjeq : j = p := Nat.le_antisymm hpj hjp
  subst hjeq
  have hf : found = true := by
    rw [hfound, hget j hp, hpx]
    simp [hp]
  unfold headOf
  simp only [hb, hf, ↓reduceIte, hget j hp, hpx]

/-- The head a completion of a task that implements attests itself at: its passed head, where its joined inputs are
in key order. -/
theorem headOf_completion {s : State} {u : Task} {p : Int64} (himp : implements u = true)
    (ha : AttAt s.attests u p) (hh : (taskOf s.tasks u.id).1.passedHead ≠ "") (hj : InputsSorted u.joinedInputs) :
    headOf (completionInputs s u p).1 u.id = (taskOf s.tasks u.id).1.passedHead := by
  rw [completionInputs_impl himp ha hh]
  exact headOf_putInput_sorted (hj.filter _) { key := u.id, head := (taskOf s.tasks u.id).1.passedHead }

theorem taskOf_getD {l : List Task} (hN : (l.map (·.id)).Nodup) {j : Nat} (hj : j < l.length) :
    taskOf l (l.getD j default).id = (l.getD j default, true) := by
  unfold taskOf
  rw [C5Frames.taskIndex_nodup hN hj]
  rfl

/-! ## The clause reads a few fields of a task -/

theorem implements_line {t T : Task} (h : T.line = t.line) : implements T = implements t := by
  unfold implements; rw [h]

theorem lastImpl_line {t T : Task} (h : T.line = t.line) : lastImplementation T = lastImplementation t := by
  unfold lastImplementation; rw [h]

theorem att_line {att : Bool} {t T : Task} (h : T.line = t.line) (p : Int64) : AttAt att T p ↔ AttAt att t p := by
  unfold AttAt
  rw [Rows.stepAt_congr h, lastImpl_line h]

theorem own_eq {ev : List Attestation} {t T : Task} (hid : T.id = t.id) (hp : T.passedHead = t.passedHead) (p : Int64) :
    OwnAt ev T p ↔ OwnAt ev t p := by
  unfold OwnAt; rw [hid, hp]

/-- A task whose fields the clause reads are another's, where every place behind it is behind the other, keeps the
clause where the other does. -/
theorem clause_shrink {ev : List Attestation} {att : Bool} {t T : Task} (h : SelfClause ev att t)
    (hl : T.line = t.line) (hid : T.id = t.id) (hp : T.passedHead = t.passedHead)
    (hb : ∀ p, Behind T p → Behind t p)
    (hpass : implements T = true → T.state = TaskPassed → Int64.ofNat T.line.length < T.«at» + 1) :
    SelfClause ev att T := by
  intro himp
  have hpass' := hpass himp
  rw [implements_line hl] at himp
  obtain ⟨h1, -⟩ := h himp
  refine ⟨fun k hk ha hB => ?_, hpass'⟩
  rw [hl] at hk
  rw [own_eq hid hp]
  exact h1 k hk ((att_line hl _).1 ha) (hb _ hB)

theorem clause_congr {ev : List Attestation} {att : Bool} {t T : Task} (h : SelfClause ev att t)
    (hl : T.line = t.line) (hid : T.id = t.id) (hst : T.state = t.state) (hat : T.«at» = t.«at»)
    (hw : T.wait = t.wait) (hp : T.passedHead = t.passedHead) : SelfClause ev att T := by
  refine clause_shrink h hl hid hp (fun p hB => ?_) (fun himp hs => ?_)
  · unfold Behind at hB ⊢
    rw [hst, hat, hw] at hB
    exact hB
  · rw [hl, hat]
    rw [implements_line hl] at himp
    exact (h himp).2 (hst ▸ hs)

/-- A task not passed, at the same place, waiting as before or for no attestation, keeps the clause. -/
theorem clause_notPassed {ev : List Attestation} {att : Bool} {t T : Task} (h : SelfClause ev att t)
    (hl : T.line = t.line) (hid : T.id = t.id) (hp : T.passedHead = t.passedHead) (hst : T.state ≠ TaskPassed)
    (hat : T.«at» = t.«at») (hw : T.wait = t.wait ∨ T.wait ≠ WaitAttestation) : SelfClause ev att T := by
  refine clause_shrink h hl hid hp (fun p hB => ?_) (fun _ hs => absurd hs hst)
  unfold Behind at hB ⊢
  rcases hB with hB | hB | ⟨hw', hB⟩
  · exact absurd hB hst
  · exact Or.inr (Or.inl (hat ▸ hB))
  · rcases hw with hw | hw
    · exact Or.inr (Or.inr ⟨hw ▸ hw', hat ▸ hB⟩)
    · exact absurd hw' hw

/-- A task at its last implementation, running and waiting for nothing, holds the clause: no attesting place is behind
it. -/
theorem clause_atLast {ev : List Attestation} {att : Bool} {T : Task} (hst : T.state = TaskRunning)
    (hw : T.wait = "") (hat : T.«at» = lastImplementation T) : SelfClause ev att T := by
  intro _
  refine ⟨fun k _ ha hB => ?_, fun hs => by rw [hst] at hs; exact absurd hs (by decide)⟩
  exfalso
  unfold Behind at hB
  rw [hst, hw, hat] at hB
  rcases hB with hB | hB | ⟨hB, -⟩
  · exact absurd hB (by decide)
  · exact ha.2.2.2 hB
  · exact absurd hB (by decide)

/-- A task that implements nothing holds the clause. -/
theorem clause_nonImpl {ev : List Attestation} {att : Bool} {T : Task} (h : implements T = false) :
    SelfClause ev att T := fun himp => by rw [h] at himp; exact absurd himp (by decide)

theorem clause_default {ev : List Attestation} {att : Bool} : SelfClause ev att default :=
  clause_nonImpl (by decide)

/-! ## The frame of the walk -/

/-- `T` may stand at index `i` of a stepping from `a`: `a`'s task there in shape, its joined inputs in key order, and
keeping the clause in `a`'s evidence on `a`'s plan. -/
def TaskOK (a : State) (i : Nat) (T : Task) : Prop :=
  shape T = shape (a.tasks.getD i default) ∧ InputsSorted T.joinedInputs ∧ SelfClause a.evidence a.attests T

/-- `b` keeps `a`'s plan, evidence, task count and shapes, and each of its tasks keeps the clause (`TaskOK`). -/
def KS (a b : Stepping) : Prop :=
  (a.s.tasks.map (·.id)).Nodup ∧ b.s.attests = a.s.attests ∧ b.s.evidence = a.s.evidence ∧
    b.s.tasks.length = a.s.tasks.length ∧ ∀ i, TaskOK a.s i (b.s.tasks.getD i default)

/-- A task the stepping from `a` enters, at its id's index. -/
abbrev EnterOK (a : Stepping) (t : Task) : Prop := TaskOK a.s (taskIndex a.s.tasks t.id).1 t

theorem getD_cases (l : List Task) (i : Nat) : l.getD i default ∈ l ∨ l.getD i default = default := by
  rw [List.getD_eq_getElem?_getD]
  rcases h : l[i]? with _ | x
  · exact Or.inr rfl
  · exact Or.inl (List.mem_of_getElem? h)

theorem getD_mem' {l : List Task} {i : Nat} (h : i < l.length) : l.getD i default ∈ l := by
  rw [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem h, Option.getD_some]
  exact List.getElem_mem h

theorem KS.refl (a : Stepping) (hF : SelfFrame a.s) : KS a a := by
  refine ⟨hF.nodup, rfl, rfl, rfl, fun i => ⟨rfl, ?_, ?_⟩⟩
  · rcases getD_cases a.s.tasks i with h | h
    · exact hF.joined _ h
    · rw [h]; exact List.Pairwise.nil
  · rcases getD_cases a.s.tasks i with h | h
    · exact hF.ind _ h
    · rw [h]; exact clause_default

theorem KS.task {a b : Stepping} (h : KS a b) (i : Nat) : TaskOK a.s i (b.s.tasks.getD i default) :=
  h.2.2.2.2 i

theorem KS.shapes {a b : Stepping} (h : KS a b) : b.s.tasks.map shape = a.s.tasks.map shape := by
  refine List.ext_getElem (by simp [h.2.2.2.1]) fun i h1 h2 => ?_
  have := (h.task i).1
  simp only [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem (by simpa using h1),
    List.getElem?_eq_getElem (by simpa using h2), Option.getD_some] at this
  simpa using this

theorem KS.ids {a b : Stepping} (h : KS a b) : b.s.tasks.map (·.id) = a.s.tasks.map (·.id) :=
  ids_of_shape h.shapes

theorem KS.index {a b : Stepping} (h : KS a b) (id : String) : taskIndex b.s.tasks id = taskIndex a.s.tasks id :=
  SettleAttest.taskIndex_ids h.ids id

theorem KS.nodup {a b : Stepping} (h : KS a b) : (b.s.tasks.map (·.id)).Nodup := by
  rw [h.ids]; exact h.1

theorem KS.trans {a b c : Stepping} (hab : KS a b) (hbc : KS b c) : KS a c := by
  refine ⟨hab.1, hbc.2.1.trans hab.2.1, hbc.2.2.1.trans hab.2.2.1, hbc.2.2.2.1.trans hab.2.2.2.1, fun i => ?_⟩
  obtain ⟨h1, h2, h3⟩ := hbc.task i
  obtain ⟨g1, -, -⟩ := hab.task i
  refine ⟨h1.trans g1, h2, ?_⟩
  rw [← hab.2.1, ← hab.2.2.1]
  exact h3

theorem isStepPlace_line {t T : Task} (h : T.line = t.line) (p : Int64) : isStepPlace T p = isStepPlace t p := by
  unfold isStepPlace
  rw [Rows.stepAt_congr h]

theorem stepsFirst_line {t T : Task} (h : T.line = t.line) (hs : StepsFirst t) : StepsFirst T := by
  intro j k hjk hk hp
  rw [isStepPlace_line h] at hp ⊢
  exact hs j k hjk (h ▸ hk) hp

/-- A stepping that keeps the frame of a reference holds what the walk reads where the reference does. -/
theorem KS.frame {a b : Stepping} (hF : SelfFrame a.s) (h : KS a b) : SelfFrame b.s := by
  have hsh := h.shapes
  have hlen : b.s.tasks.length = a.s.tasks.length := h.2.2.2.1
  have hmem : ∀ t ∈ b.s.tasks, ∃ j, j < a.s.tasks.length ∧ t = b.s.tasks.getD j default := by
    intro t ht
    obtain ⟨j, hj, rfl⟩ := List.getElem_of_mem ht
    exact ⟨j, by omega, by rw [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hj, Option.getD_some]⟩
  refine ⟨h.nodup, fun t ht => ?_, by rw [h.2.2.1]; exact hF.sorted, fun t ht => ?_, fun t ht => ?_,
    fun t ht => ?_⟩
  · obtain ⟨j, hj, rfl⟩ := hmem t ht
    have hl := (shape_eq (h.task j).1).2.2
    rw [hl]
    exact hF.lines _ (getD_mem' hj)
  · obtain ⟨j, hj, rfl⟩ := hmem t ht
    exact (h.task j).2.1
  · obtain ⟨j, hj, rfl⟩ := hmem t ht
    rw [h.2.2.1, h.2.1]
    exact (h.task j).2.2
  · obtain ⟨j, hj, rfl⟩ := hmem t ht
    exact stepsFirst_line (shape_eq (h.task j).1).2.2 (hF.steps _ (getD_mem' hj))

/-- A record update that keeps the tasks, the evidence and the plan. -/
theorem KS.mk {a x : Stepping} {S : State} {E : List Effect} {t : Core.Time} (h : KS a x)
    (ht : S.tasks = x.s.tasks) (he : S.evidence = x.s.evidence) (hat : S.attests = x.s.attests) :
    KS a { s := S, effects := E, «at» := t } :=
  ⟨h.1, hat.trans h.2.1, he.trans h.2.2.1, by rw [ht]; exact h.2.2.2.1, fun i => by rw [ht]; exact h.task i⟩

/-- A record update that writes one task `TaskOK` holds of, keeping the evidence and the plan. -/
theorem KS.put {a x : Stepping} {S : State} {E : List Effect} {t : Core.Time} {i : Nat} {T : Task}
    (h : KS a x) (ht : S.tasks = putTask x.s.tasks i T) (he : S.evidence = x.s.evidence)
    (hat : S.attests = x.s.attests) (hT : TaskOK a.s i T) : KS a { s := S, effects := E, «at» := t } := by
  refine ⟨h.1, hat.trans h.2.1, he.trans h.2.2.1, by rw [ht, putTask, List.length_set]; exact h.2.2.2.1,
    fun j => ?_⟩
  rw [ht, putTask]
  by_cases hij : i = j
  · subst hij
    by_cases hi : i < x.s.tasks.length
    · rw [List.getD_eq_getElem?_getD, List.getElem?_set_self hi, Option.getD_some]
      exact hT
    · rw [List.set_eq_of_length_le (by omega)]
      exact h.task i
  · rw [List.getD_eq_getElem?_getD, List.getElem?_set_ne hij, ← List.getD_eq_getElem?_getD]
    exact h.task j

theorem KS.fresh_id {a x : Stepping} (h : KS a x) (id : String) :
    EnterOK a (x.s.tasks.getD (taskIndex x.s.tasks id).1 default) := by
  have hi := Rows.taskIndex_getD_self x.s.tasks id
  show TaskOK a.s (taskIndex a.s.tasks (x.s.tasks.getD (taskIndex x.s.tasks id).1 default).id).1 _
  rw [← h.index, hi]
  exact h.task _

theorem KS.fresh_at {a x : Stepping} (h : KS a x) {ti : Nat} (hti : ti < x.s.tasks.length) :
    EnterOK a (x.s.tasks.getD ti default) := by
  show TaskOK a.s (taskIndex a.s.tasks (x.s.tasks.getD ti default).id).1 _
  rw [← h.index, Rows.taskIndex_nodup h.nodup hti]
  exact h.task ti

/-! ### What may be written over a task -/

theorem TaskOK.congr {a : State} {i : Nat} {T T' : Task} (hT : TaskOK a i T) (hsh : shape T' = shape T)
    (hj : T'.joinedInputs = T.joinedInputs) (hst : T'.state = T.state) (hat : T'.«at» = T.«at»)
    (hw : T'.wait = T.wait) (hp : T'.passedHead = T.passedHead) : TaskOK a i T' :=
  ⟨hsh.trans hT.1, hj ▸ hT.2.1,
    clause_congr hT.2.2 (shape_eq hsh).2.2 (shape_eq hsh).1 hst hat hw hp⟩

theorem TaskOK.waitNe {a : State} {i : Nat} {T T' : Task} (hT : TaskOK a i T) (hsh : shape T' = shape T)
    (hj : T'.joinedInputs = T.joinedInputs) (hst : T'.state = T.state) (hat : T'.«at» = T.«at»)
    (hp : T'.passedHead = T.passedHead) (hw : T'.wait ≠ WaitAttestation) : TaskOK a i T' := by
  refine ⟨hsh.trans hT.1, hj ▸ hT.2.1, clause_shrink hT.2.2 (shape_eq hsh).2.2 (shape_eq hsh).1 hp ?_ ?_⟩
  · intro p hB
    unfold Behind at hB ⊢
    rw [hst, hat] at hB
    rcases hB with hB | hB | ⟨hB, -⟩
    · exact Or.inl hB
    · exact Or.inr (Or.inl hB)
    · exact absurd hB hw
  · intro himp hs
    have himp' : implements T = true := by rw [← implements_line (shape_eq hsh).2.2]; exact himp
    rw [(shape_eq hsh).2.2, hat]
    exact (hT.2.2 himp').2 (hst ▸ hs)

theorem TaskOK.notPassed {a : State} {i : Nat} {T T' : Task} (hT : TaskOK a i T) (hsh : shape T' = shape T)
    (hj : T'.joinedInputs = T.joinedInputs) (hp : T'.passedHead = T.passedHead) (hst : T'.state ≠ TaskPassed)
    (hat : T'.«at» = T.«at») (hw : T'.wait = T.wait ∨ T'.wait ≠ WaitAttestation) : TaskOK a i T' :=
  ⟨hsh.trans hT.1, hj ▸ hT.2.1, clause_notPassed hT.2.2 (shape_eq hsh).2.2 (shape_eq hsh).1 hp hst hat hw⟩

theorem EnterOK.congr {a : Stepping} {t t' : Task} (ht : EnterOK a t) (hsh : shape t' = shape t)
    (hj : t'.joinedInputs = t.joinedInputs) (hst : t'.state = t.state) (hat : t'.«at» = t.«at»)
    (hw : t'.wait = t.wait) (hp : t'.passedHead = t.passedHead) : EnterOK a t' := by
  show TaskOK a.s (taskIndex a.s.tasks t'.id).1 t'
  rw [(shape_eq hsh).1]
  exact TaskOK.congr ht hsh hj hst hat hw hp

theorem EnterOK.waitNe {a : Stepping} {t t' : Task} (ht : EnterOK a t) (hsh : shape t' = shape t)
    (hj : t'.joinedInputs = t.joinedInputs) (hst : t'.state = t.state) (hat : t'.«at» = t.«at»)
    (hp : t'.passedHead = t.passedHead) (hw : t'.wait ≠ WaitAttestation) : EnterOK a t' := by
  show TaskOK a.s (taskIndex a.s.tasks t'.id).1 t'
  rw [(shape_eq hsh).1]
  exact TaskOK.waitNe ht hsh hj hst hat hp hw

theorem EnterOK.notPassed {a : Stepping} {t t' : Task} (ht : EnterOK a t) (hsh : shape t' = shape t)
    (hj : t'.joinedInputs = t.joinedInputs) (hp : t'.passedHead = t.passedHead) (hst : t'.state ≠ TaskPassed)
    (hat : t'.«at» = t.«at») (hw : t'.wait = t.wait ∨ t'.wait ≠ WaitAttestation) : EnterOK a t' := by
  show TaskOK a.s (taskIndex a.s.tasks t'.id).1 t'
  rw [(shape_eq hsh).1]
  exact TaskOK.notPassed ht hsh hj hp hst hat hw

/-- A task read from one stepping from `a` at the index another finds for an id is entered as `EnterOK` reads it. -/
theorem EnterOK.fresh {a y z : Stepping} (hy : KS a y) (hz : KS a z) (id : String) :
    EnterOK a (y.s.tasks.getD (taskIndex z.s.tasks id).1 default) := by
  rw [hz.index, ← hy.index]
  exact KS.fresh_id hy id

theorem EnterOK.fresh_ref {s : State} {E : List Effect} {t : Core.Time} (hF : SelfFrame s) (id : String) :
    EnterOK { s, effects := E, «at» := t } (s.tasks.getD (taskIndex s.tasks id).1 default) :=
  KS.fresh_id (KS.refl { s, effects := E, «at» := t } hF) id

/-! ### The functions that keep the tasks -/

theorem KS.emit {a x : Stepping} {f : Effect} (h : KS a x) : KS a (emit x f).2 := by
  rw [emit_eq]; exact KS.mk h rfl rfl rfl

theorem KS.spend {a x : Stepping} {r : Report} (h : KS a x) : KS a (spend x r) := KS.mk h rfl rfl rfl

theorem KS.owe {a x : Stepping} {k : EffectKind} {o : Owe} (h : KS a x) : KS a (owe x k o) := by
  rw [owe_eq]; exact KS.mk h rfl rfl rfl

theorem KS.mootOwed {a x : Stepping} {m : Owed → Bool} {by_ : Core.Withdrawal} (h : KS a x) :
    KS a (mootOwed x m by_) := by
  rw [mootOwed_eq]; exact KS.mk h rfl rfl rfl

theorem KS.closeOwed {a x : Stepping} {m : Owed → Bool} {outcome : Core.Outcome} (h : KS a x) :
    KS a (closeOwed x m outcome) := by
  rw [closeOwed_eq]; exact KS.mk h rfl rfl rfl

theorem KS.tellEnded {a x : Stepping} {n : Notice} (h : KS a x) : KS a (tellEnded x n) := by
  unfold Workflow.tellEnded
  split
  · exact KS.emit h
  · exact h

theorem KS.forgetRunningAgent {a x : Stepping} {task : String} (h : KS a x) :
    KS a (forgetRunningAgent x task) := by
  obtain ⟨ra, hra⟩ := forgetRunningAgent_eq x task
  rw [hra]
  exact KS.mk h rfl rfl rfl

theorem KS.rememberRunningAgent {a x : Stepping} {t : Task} {step : LineStep} {claim : String}
    (h : KS a x) : KS a (rememberRunningAgent x t step claim) := by
  obtain ⟨ra, hra⟩ := rememberRunningAgent_eq x t step claim
  rw [hra]
  exact KS.mk h rfl rfl rfl

theorem KS.rememberHeldRetroAgent {a x : Stepping} {task : String} (h : KS a x) :
    KS a (rememberHeldRetroAgent x task) := by
  obtain ⟨ra, hra⟩ := rememberHeldRetroAgent_eq x task
  rw [hra]
  exact KS.mk h rfl rfl rfl

theorem KS.removeAgentWait {a x : Stepping} {i : Nat} (h : KS a x) : KS a (removeAgentWait x i) :=
  KS.mk h rfl rfl rfl

theorem KS.mootAgentWait {a x : Stepping} {i : Nat} {by_ : Core.Withdrawal} (h : KS a x) :
    KS a (mootAgentWait x i by_) := by
  unfold Workflow.mootAgentWait
  exact KS.removeAgentWait (KS.emit h)

theorem KS.setAgentWaitFailure {a x : Stepping} {episode : Core.EffectID} {failed : FailedInput}
    (h : KS a x) : KS a (setAgentWaitFailure x episode failed) := by
  rcases setAgentWaitFailure_spec x episode failed with he | ⟨j, w, -, -, he⟩
  · rw [he]; exact h
  · rw [he]; exact KS.mk h rfl rfl rfl

theorem KS.markAgentWait {a q : Stepping} {from_ : Nat} {id : String} {why : FailedInput}
    (h : KS a q) : KS a (markAgentWait q from_ id why) := by
  obtain ⟨ws, hws⟩ := markAgentWait_eq q from_ id why
  rw [hws]
  exact KS.mk h rfl rfl rfl

theorem KS.oweFailedFrom {a x : Stepping} {«from» : Nat} {id : String} {why : FailedInput}
    (h : KS a x) : KS a { x with effects := oweFailedFrom x.effects «from» id why } :=
  KS.mk h rfl rfl rfl

/-! ### Through the copy's `do` blocks: `DoneOnlyWalk`'s combinators, for `KS` -/

def KSP (a : Stepping) (p : Bool × Stepping) : Prop := KS a p.2

def KSStep (a : Stepping) : ForInStep Stepping → Prop
  | .yield y => KS a y
  | .done y => KS a y

def KSStepM (a : Stepping) {β : Type} : ForInStep (Stepping × β) → Prop
  | .yield z => KS a z.1
  | .done z => KS a z.1

def OptKS (a : Stepping) (o : Option (Bool × Stepping)) : Prop := ∀ r, o = some r → KSP a r

def OptKSStep (a : Stepping) {β : Type} : ForInStep (Option (Bool × Stepping) × β) → Prop
  | .yield z => OptKS a z.1
  | .done z => OptKS a z.1

theorem ks_ite {a x y : Stepping} {c : Prop} [Decidable c] (hx : KS a x) (hy : KS a y) :
    KS a (if c then x else y) := by
  split
  · exact hx
  · exact hy

theorem ks_bind {a : Stepping} {m : Id Stepping} {k : Stepping → Id Stepping} (hm : KS a m)
    (hk : ∀ y, KS a y → KS a (k y)) : KS a (m >>= k) := hk _ hm

theorem ksP_bind {a : Stepping} {m : Id Stepping} {k : Stepping → Id (Bool × Stepping)} (hm : KS a m)
    (hk : ∀ y, KS a y → KSP a (k y)) : KSP a (m >>= k : Id (Bool × Stepping)) := hk _ hm

theorem ks_pure {a x : Stepping} (h : KS a x) : KS a (Pure.pure x : Id Stepping) := h

theorem ks_run {a : Stepping} {x : Id Stepping} (h : KS a x) : KS a (Id.run x) := h

theorem ksP_run {a : Stepping} {x : Id (Bool × Stepping)} (h : KSP a x) : KSP a (Id.run x) := h

theorem ksP_pure {a x : Stepping} {b : Bool} (h : KS a x) : KSP a (Pure.pure (b, x) : Id (Bool × Stepping)) := h

theorem ksP_mk {a x : Stepping} {b : Bool} (h : KS a x) : KSP a (b, x) := h

theorem ksP_ite {a : Stepping} {x y : Id (Bool × Stepping)} {c : Prop} [Decidable c] (hx : KSP a x)
    (hy : KSP a y) : KSP a (if c then x else y) := by
  split
  · exact hx
  · exact hy

theorem ks_forIn {α : Type} {a init : Stepping} {l : List α} {f : α → Stepping → Id (ForInStep Stepping)}
    (h0 : KS a init) (hf : ∀ x ∈ l, ∀ y, KS a y → KSStep a (f x y)) : KS a (forIn l init f) := by
  induction l generalizing init with
  | nil => exact h0
  | cons x l ih =>
    rw [List.forIn_cons]
    have h1 := hf x List.mem_cons_self init h0
    generalize f x init = m at h1 ⊢
    cases m with
    | yield y => exact ih h1 fun b hb => hf b (List.mem_cons_of_mem _ hb)
    | done y => exact h1

theorem ks_forIn_range {a init : Stepping} {n : Nat} {f : Nat → Stepping → Id (ForInStep Stepping)}
    (h0 : KS a init) (hf : ∀ x, ∀ y, KS a y → KSStep a (f x y)) : KS a (forIn [:n] init f) := by
  rw [Std.Legacy.Range.forIn_eq_forIn_range']
  exact ks_forIn h0 fun x _ y hy => hf x y hy

theorem ks_forIn_fst {α β : Type} {a : Stepping} {init : Stepping × β} {l : List α}
    {f : α → Stepping × β → Id (ForInStep (Stepping × β))} (h0 : KS a init.1)
    (hf : ∀ x ∈ l, ∀ y : Stepping × β, KS a y.1 → KSStepM a (f x y)) : KS a (Id.run (forIn l init f)).1 := by
  induction l generalizing init with
  | nil => exact h0
  | cons x l ih =>
    rw [List.forIn_cons]
    have h1 := hf x List.mem_cons_self init h0
    generalize f x init = m at h1 ⊢
    cases m with
    | yield y => exact ih h1 fun b hb => hf b (List.mem_cons_of_mem _ hb)
    | done y => exact h1

theorem ks_bind_fst {β : Type} {a : Stepping} {m : Id (Stepping × β)} {k : Stepping × β → Id Stepping}
    (hm : KS a (Id.run m).1) (hk : ∀ y : Stepping × β, KS a y.1 → KS a (k y)) : KS a (m >>= k : Id Stepping) :=
  hk _ hm

theorem ksStepM_yield {β : Type} {a x : Stepping} {b : β} (h : KS a x) :
    KSStepM a (Pure.pure (ForInStep.yield ⟨x, b⟩) : Id _) := h

theorem ksStepM_done {β : Type} {a x : Stepping} {b : β} (h : KS a x) :
    KSStepM a (Pure.pure (ForInStep.done ⟨x, b⟩) : Id _) := h

theorem ksStepM_yield_var {β : Type} {a : Stepping} {y : Stepping × β} (h : KS a y.1) :
    KSStepM a (Pure.pure (ForInStep.yield y) : Id _) := h

theorem ksStepM_done_var {β : Type} {a : Stepping} {y : Stepping × β} (h : KS a y.1) :
    KSStepM a (Pure.pure (ForInStep.done y) : Id _) := h

theorem ksStep_bind {a : Stepping} {m : Id Stepping} {k : Stepping → Id (ForInStep Stepping)} (hm : KS a m)
    (hk : ∀ y, KS a y → KSStep a (k y)) : KSStep a (m >>= k : Id (ForInStep Stepping)) := hk _ hm

theorem ksStep_yield {a y : Stepping} (h : KS a y) : KSStep a (Pure.pure (ForInStep.yield y) : Id _) := h

theorem ksStep_done {a y : Stepping} (h : KS a y) : KSStep a (Pure.pure (ForInStep.done y) : Id _) := h

theorem ksStep_ite {a : Stepping} {x y : Id (ForInStep Stepping)} {c : Prop} [Decidable c] (hx : KSStep a x)
    (hy : KSStep a y) : KSStep a (if c then x else y) := by
  split
  · exact hx
  · exact hy

theorem optKs_forIn {α β : Type} {a : Stepping} {init : Option (Bool × Stepping) × β} {l : List α}
    {f : α → Option (Bool × Stepping) × β → Id (ForInStep (Option (Bool × Stepping) × β))}
    (h0 : OptKS a init.1)
    (hf : ∀ x ∈ l, ∀ y : Option (Bool × Stepping) × β, OptKS a y.1 → OptKSStep a (f x y)) :
    OptKS a (Id.run (forIn l init f)).1 := by
  induction l generalizing init with
  | nil => exact h0
  | cons x l ih =>
    rw [List.forIn_cons]
    have h1 := hf x List.mem_cons_self init h0
    generalize f x init = m at h1 ⊢
    cases m with
    | yield y => exact ih h1 fun b hb => hf b (List.mem_cons_of_mem _ hb)
    | done y => exact h1

theorem ksP_bind_early {β : Type} {a : Stepping} {m : Id (Option (Bool × Stepping) × β)}
    {k : Option (Bool × Stepping) × β → Id (Bool × Stepping)} (hm : OptKS a (Id.run m).1)
    (hk : ∀ y : Option (Bool × Stepping) × β, OptKS a y.1 → KSP a (k y)) :
    KSP a (m >>= k : Id (Bool × Stepping)) := hk _ hm

theorem optKsStep_done {β : Type} {a x : Stepping} {b : Bool} {c : β} (h : KS a x) :
    OptKSStep a (Pure.pure (ForInStep.done (some (b, x), c)) : Id _) := by
  intro r hr
  cases hr
  exact h

theorem optKsStep_yield_none {β : Type} {a : Stepping} {c : β} :
    OptKSStep a (Pure.pure (ForInStep.yield (none, c)) : Id _) := by
  intro r hr
  cases hr

theorem optKsStep_yield_same {β : Type} {a : Stepping} {o : Option (Bool × Stepping)} {c : β}
    (h : OptKS a o) : OptKSStep a (Pure.pure (ForInStep.yield (o, c)) : Id _) := h

theorem optKs_some {a : Stepping} {o : Option (Bool × Stepping)} {r : Bool × Stepping} (h : OptKS a o)
    (hr : o = some r) : KSP a (Pure.pure r : Id (Bool × Stepping)) := h r hr

theorem optKs_none {a : Stepping} : OptKS a none := by
  intro r hr
  cases hr

set_option hygiene false in
open Lean Elab Tactic Meta in
/-- One step of `KS`, `KSP`, `KSStep`, `KSStepM`, `OptKS` or `OptKSStep` by the head of the term the goal names
(`DoneOnlyWalk.lean`'s `kd_step`, for `KS`): the lemma `KS.f` for each function `f` of the copy, a record update by
`KS.mk` or, where it writes a task, `KS.put`, and a task `TaskOK` reads where it is read fresh from a stepping of the
walk, its wait set to one that is no attestation's or its state to one that is not passed. -/
elab "ks_step" : tactic => withMainContext do
  let tgt := (← instantiateMVars (← getMainTarget)).consumeMData
  if tgt.isForall then
    evalTactic (← `(tactic| intros))
    return
  unless tgt.isApp do throwError "ks_step: no step for the goal {tgt}"
  let pred := tgt.getAppFn.constName?
  if pred == some ``_root_.ProgressLine.Workflow.SelfCovStep.TaskOK then
    let T := tgt.appArg!.consumeMData
    let env ← getEnv
    let hd := T.getAppFn.constName?
    if T.isLet then
      evalTactic (← `(tactic| dsimp only))
      return
    if hd == some ``ite || hd == some ``dite || (hd.map (isMatcherCore env)).getD false then
      evalTactic (← `(tactic| split))
      return
    if hd == some ``List.getD then
      evalTactic (← `(tactic| refine KS.task ?_ _))
      return
    if hd == some ``Workflow.Task.mk then
      evalTactic (← `(tactic| first
        | (refine TaskOK.congr (KS.task ?_ _) rfl rfl rfl rfl rfl rfl)
        | (refine TaskOK.waitNe (KS.task ?_ _) rfl rfl rfl rfl rfl (by dsimp only; decide))
        | (refine TaskOK.notPassed (KS.task ?_ _) rfl rfl rfl (by dsimp only; decide) rfl (Or.inl rfl))
        | (refine TaskOK.notPassed (KS.task ?_ _) rfl rfl rfl (by dsimp only; decide) rfl
            (Or.inr (by dsimp only; decide)))
        | fail "ks_step: no closer"))
      return
    throwError "ks_step: no closer for {T}"
  if pred == some ``_root_.ProgressLine.Workflow.SelfCovStep.EnterOK then
    let T := tgt.appArg!.consumeMData
    let hd := T.getAppFn.constName?
    if hd == some ``List.getD then
      evalTactic (← `(tactic| first
        | refine EnterOK.fresh ?_ ?_ _
        | exact EnterOK.fresh_ref (by assumption) _
        | fail "ks_step: no closer"))
      return
    if hd == some ``Workflow.Task.mk then
      evalTactic (← `(tactic| first
        | (refine EnterOK.congr (EnterOK.fresh ?_ ?_ _) rfl rfl rfl rfl rfl rfl)
        | (refine EnterOK.waitNe (EnterOK.fresh ?_ ?_ _) rfl rfl rfl rfl rfl (by dsimp only; decide))
        | (refine EnterOK.notPassed (EnterOK.fresh ?_ ?_ _) rfl rfl rfl (by dsimp only; decide) rfl (Or.inl rfl))
        | (refine EnterOK.notPassed (EnterOK.fresh ?_ ?_ _) rfl rfl rfl (by dsimp only; decide) rfl
            (Or.inr (by dsimp only; decide)))
        | (refine EnterOK.congr (EnterOK.fresh_ref (by assumption) _) rfl rfl rfl rfl rfl rfl)
        | (refine EnterOK.waitNe (EnterOK.fresh_ref (by assumption) _) rfl rfl rfl rfl rfl (by dsimp only; decide))
        | (refine EnterOK.notPassed (EnterOK.fresh_ref (by assumption) _) rfl rfl rfl (by dsimp only; decide) rfl
            (Or.inl rfl))
        | fail "ks_step: no closer"))
      return
    throwError "ks_step: no closer for {T}"
  unless pred == some ``_root_.ProgressLine.Workflow.SelfCovStep.KS || pred == some ``_root_.ProgressLine.Workflow.SelfCovStep.KSP ||
      pred == some ``_root_.ProgressLine.Workflow.SelfCovStep.KSStep || pred == some ``_root_.ProgressLine.Workflow.SelfCovStep.KSStepM ||
      pred == some ``_root_.ProgressLine.Workflow.SelfCovStep.OptKS || pred == some ``_root_.ProgressLine.Workflow.SelfCovStep.OptKSStep do
    throwError "ks_step: no step for the goal {tgt}"
  let x := tgt.appArg!.consumeMData
  if x.isFVar then
    evalTactic (← `(tactic| assumption))
    return
  if pred == some ``_root_.ProgressLine.Workflow.SelfCovStep.KS && tgt.appFn!.appArg!.consumeMData == x then
    evalTactic (← `(tactic| exact KS.refl _ (by assumption)))
    return
  if x.isLet then
    evalTactic (← `(tactic| dsimp only))
    return
  if pred == some ``_root_.ProgressLine.Workflow.SelfCovStep.OptKS then
    evalTactic (← `(tactic| first | exact optKs_none | apply optKs_forIn))
    return
  if pred == some ``_root_.ProgressLine.Workflow.SelfCovStep.KSStepM then
    let hd := x.getAppFn.constName?
    let y := if hd == some ``Pure.pure then x.appArg! else x
    match y.getAppFn.constName? with
    | some ``ForInStep.done =>
      evalTactic (← `(tactic| first | (apply ksStepM_done_var; assumption) | apply ksStepM_done))
    | some ``ForInStep.yield =>
      evalTactic (← `(tactic| first | (apply ksStepM_yield_var; assumption) | apply ksStepM_yield))
    | _ => evalTactic (← `(tactic| split))
    return
  if pred == some ``_root_.ProgressLine.Workflow.SelfCovStep.OptKSStep then
    let y := x.appArg!
    match y.getAppFn.constName? with
    | some ``ForInStep.done => evalTactic (← `(tactic| apply optKsStep_done))
    | some ``ForInStep.yield =>
      evalTactic (← `(tactic| first | exact optKsStep_yield_none | apply optKsStep_yield_same))
    | _ => evalTactic (← `(tactic| split))
    return
  let n := match x with
    | .proj ``Prod 1 _ => some ``Prod.snd
    | _ => x.getAppFn.constName?
  let env ← getEnv
  let t ← (match n with
    | some ``ite =>
      if pred == some ``_root_.ProgressLine.Workflow.SelfCovStep.KS then `(tactic| first | split | apply ks_ite)
      else if pred == some ``_root_.ProgressLine.Workflow.SelfCovStep.KSP then `(tactic| first | split | apply ksP_ite)
      else if pred == some ``_root_.ProgressLine.Workflow.SelfCovStep.KSStep then `(tactic| first | split | apply ksStep_ite)
      else `(tactic| split)
    | some ``dite => `(tactic| split)
    | some c =>
      if isMatcherCore env c then `(tactic| split)
      else if c == ``Bind.bind then
        if pred == some ``_root_.ProgressLine.Workflow.SelfCovStep.KSP then `(tactic| first | apply ksP_bind | apply ksP_bind_early)
        else if pred == some ``_root_.ProgressLine.Workflow.SelfCovStep.KSStep then `(tactic| apply ksStep_bind)
        else `(tactic| first | apply ks_bind | apply ks_bind_fst)
      else if c == ``ForIn.forIn then `(tactic| first | apply ks_forIn | apply ks_forIn_range)
      else if c == ``Prod.fst then
        if x.appArg!.isFVar then `(tactic| assumption)
        else if x.appArg!.isAppOf ``Prod.mk then `(tactic| dsimp only)
        else `(tactic| apply ks_forIn_fst)
      else if c == ``Id.run then
        if pred == some ``_root_.ProgressLine.Workflow.SelfCovStep.KSP then `(tactic| apply ksP_run) else `(tactic| apply ks_run)
      else if c == ``Pure.pure then
        if pred == some ``_root_.ProgressLine.Workflow.SelfCovStep.KSStep then
          match x.appArg!.getAppFn.constName? with
          | some ``ForInStep.yield => `(tactic| apply ksStep_yield)
          | _ => `(tactic| apply ksStep_done)
        else if pred == some ``_root_.ProgressLine.Workflow.SelfCovStep.KSP then
          if x.appArg!.isFVar then `(tactic| (apply optKs_some <;> assumption)) else `(tactic| apply ksP_pure)
        else `(tactic| apply ks_pure)
      else if c == ``Prod.mk then `(tactic| apply ksP_mk)
      else if c == ``Prod.snd then do
        let inner := match x with
          | .proj _ _ e => e
          | _ => x.appArg!
        match inner.getAppFn.constName? with
        | some ``Workflow.emit => `(tactic| refine KS.emit ?_)
        | some c' =>
          let lemma := mkIdent (Name.str `_root_.ProgressLine.Workflow.SelfCovStep.KS c'.componentsRev.head!.toString)
          `(tactic| (show KSP _ _; apply $lemma))
        | none => throwError "ks_step: no step for {x}"
      else if c == ``Workflow.Stepping.mk then
        `(tactic| first
          | refine KS.mk ?_ rfl rfl rfl
          | refine KS.put ?_ rfl rfl rfl ?_
          | exact KS.mk (KS.refl _ (by assumption)) rfl rfl rfl
          | refine KS.put (KS.refl _ (by assumption)) rfl rfl rfl ?_
          | fail "ks_step: no closer")
      else do
        let lemma := mkIdent (Name.str `_root_.ProgressLine.Workflow.SelfCovStep.KS c.componentsRev.head!.toString)
        `(tactic| apply $lemma)
    | none => throwError "ks_step: no step for {x}" : TacticM (TSyntax `tactic))
  evalTactic t

/-! ### The functions of the copy, through their bodies -/

theorem KS.mootAgentTask {a x : Stepping} {task : String} {by_ : Core.Withdrawal} (h : KS a x) :
    KS a (mootAgentTask x task by_) := by
  ok_unfold [Workflow.mootAgentTask]
  repeat' ks_step

theorem KS.tellInputHead {a x : Stepping} {input source verdict head : String} (h : KS a x) :
    KS a (tellInputHead x input source verdict head) := by
  ok_unfold [Workflow.tellInputHead]
  repeat' ks_step

theorem KS.queueAttestationRead {a x : Stepping} {s' : State} {t : Task} (h : KS a x) :
    KS a (queueAttestationRead x s' t) := by
  ok_unfold [Workflow.queueAttestationRead]
  repeat' ks_step

theorem KS.joinCarried {a x : Stepping} (h : KS a x) : KS a (joinCarried x) := by
  ok_unfold [Workflow.joinCarried]
  repeat' ks_step

theorem KS.endOverRuns {a x : Stepping} {starting : Option StartPlace} (h : KS a x) :
    KS a (endOverRuns x starting) := by
  ok_unfold [Workflow.endOverRuns]
  repeat' ks_step

theorem KS.tellPullRequestAtAnotherHead {a x : Stepping} {t : Task} {c : String} {pr : PullRequest}
    (h : KS a x) : KS a (tellPullRequestAtAnotherHead x t c pr) := by
  ok_unfold [Workflow.tellPullRequestAtAnotherHead]
  repeat' ks_step

theorem KS.tellStuckMergeState {a x : Stepping} {t : Task} {row : Row} {r : Round} (h : KS a x) :
    KS a (tellStuckMergeState x t row r) := by
  ok_unfold [Workflow.tellStuckMergeState]
  repeat' ks_step

theorem KS.openRound {a x : Stepping} {ti : Nat} {w : StepRecord} (h : KS a x) : KS a (openRound x ti w) := by
  ok_unfold [Workflow.openRound]
  repeat' ks_step

theorem KS.stuckRound {a x : Stepping} {t : Task} {row : Row} {before r : Round} (h : KS a x) :
    KS a (stuckRound x t row before r) := by
  ok_unfold [Workflow.stuckRound]
  repeat' ks_step

theorem KS.tellReviewerOnce {a x : Stepping} {t : Task} {row : Row} {other : Nat} {kind : String}
    {words : String → String → String} (h : KS a x) : KS a (tellReviewerOnce x t row other kind words) := by
  ok_unfold [Workflow.tellReviewerOnce]
  repeat' ks_step

theorem KS.tellRejection {a x : Stepping} {t : Task} {row : Row} {other : Nat} (h : KS a x) :
    KS a (tellRejection x t row other) := by
  unfold Workflow.tellRejection
  split
  · exact KS.tellReviewerOnce h
  · exact h

theorem KS.engineTell {a x : Stepping} {e : Effect} (h : KS a x) : KS a (engineTell x e) := KS.mk h rfl rfl rfl

theorem KS.engineTellStuckMergeState {a x : Stepping} {t : Task} {row : Row} {r : Round} {said : String}
    (h : KS a x) : KS a (engineTellStuckMergeState x t row r said) := by
  ok_unfold [_root_.ProgressLine.Workflow.engineTellStuckMergeState]
  repeat' ks_step

theorem KS.engineStuckRound {a x : Stepping} {t : Task} {row : Row} {before r : Round} {answered : Bool}
    {said : String} (h : KS a x) : KS a (engineStuckRound x t row before r answered said) := by
  ok_unfold [_root_.ProgressLine.Workflow.engineStuckRound]
  repeat' ks_step

theorem KS.holdRetro {a x : Stepping} {ti : Nat} {t : Task} {hold : RetroHold} {n : Notice}
    (h : KS a x) (ht : TaskOK a.s ti t) : KS a (holdRetro x ti t hold n) := by
  ok_unfold [Workflow.holdRetro]
  repeat' ks_step
  all_goals first
    | exact TaskOK.notPassed ht rfl rfl rfl (by dsimp only; decide) rfl (Or.inl rfl)
    | (split <;> exact TaskOK.notPassed ht rfl rfl rfl (by dsimp only; decide) rfl (Or.inl rfl))

theorem KS.awaitChildren {a x : Stepping} {ti : Nat} {t : Task} {mb : Bool} {c : Handoff} {n : Notice}
    (h : KS a x) (ht : TaskOK a.s ti t) : KS a (awaitChildren x ti t mb c n) := by
  ok_unfold [Workflow.awaitChildren]
  repeat' ks_step
  all_goals exact TaskOK.notPassed ht rfl rfl rfl (by dsimp only; decide) rfl (Or.inl rfl)

theorem KS.holdsStart {a x : Stepping} {t : Task} {mb : Bool} {c : Handoff} {n : Notice}
    (h : KS a x) (ht : EnterOK a t) : KSP a (holdsStart x t mb c n) := by
  have hti : TaskOK a.s (taskIndex x.s.tasks t.id).1 t := by rw [h.index]; exact ht
  show KSP a _
  ok_unfold [Workflow.holdsStart]
  repeat' ks_step
  all_goals first
    | exact hti
    | exact TaskOK.congr hti rfl rfl rfl rfl rfl rfl

theorem KS.takeMerge {a x : Stepping} {t : Task} {step : LineStep} {claim : String} {n : Notice}
    (h : KS a x) (ht : EnterOK a t) : KS a (takeMerge x t step claim n) := by
  have hti : TaskOK a.s (taskIndex x.s.tasks t.id).1 t := by rw [h.index]; exact ht
  ok_unfold [Workflow.takeMerge]
  repeat' ks_step
  all_goals exact TaskOK.notPassed hti rfl rfl rfl (by dsimp only; decide) rfl (Or.inl rfl)

theorem KS.waitAgent {a x : Stepping} {t : Task} {step : LineStep} {start : Owe} {since : Core.Time}
    (h : KS a x) (ht : EnterOK a t) : KS a (waitAgent x t step start since) := by
  ok_unfold [Workflow.waitAgent]
  repeat' ks_step
  all_goals
    rw [(KS.emit (KS.mootAgentTask h)).index]
    exact TaskOK.waitNe ht rfl rfl rfl rfl rfl (by dsimp only; decide)

theorem KS.enterReady {a x : Stepping} {t : Task} {step : LineStep} {claim reason : String}
    {movedBack fromAgent : Bool} {carried : Handoff} {ended : Notice} {failed : FailedInput} (h : KS a x)
    (ht : EnterOK a t) : KS a (enterReady x t step claim movedBack carried reason ended fromAgent failed) := by
  ok_unfold [Workflow.enterReady]
  dsimp only
  repeat' ks_step
  all_goals exact ht

theorem KS.enter {a x : Stepping} {t : Task} {movedBack : Bool} {carried : Handoff} {reason : String}
    {ended : Notice} (h : KS a x) (ht : EnterOK a t) : KS a (enter x t movedBack carried reason ended) := by
  ok_unfold [Workflow.enter]
  repeat' ks_step
  all_goals first
    | (guard_target =ₛ EnterOK a t; exact ht)
    | exact KS.fresh_id (KS.holdsStart (KS.forgetRunningAgent h) ht) t.id

theorem ks_foldl {α : Type} {a init : Stepping} {l : List α} {f : Stepping → α → Stepping}
    (h0 : KS a init) (hf : ∀ y t, KS a y → KS a (f y t)) : KS a (l.foldl f init) := by
  induction l generalizing init with
  | nil => exact h0
  | cons t l ih => exact ih (hf _ _ h0)

/-- One pass of the settle's finish makes done only a passed task, at its place, waiting for nothing
(`SettleAttest.finishPass_eq`). -/
theorem KS.finishPass {a x : Stepping} (h : KS a x) : KS a (finishPass x) := by
  have hT : KS a (SettleAttest.roundTells x) := by
    unfold SettleAttest.roundTells
    refine ks_foldl h fun y t hy => ?_
    split
    · exact hy
    · exact ks_foldl hy fun z e hz => by
        split
        · exact KS.tellInputHead hz
        · exact hz
  have hR : KS a (SettleAttest.roundReads x.s (SettleAttest.roundTells x)) := by
    unfold SettleAttest.roundReads
    refine ks_foldl hT fun y t hy => ?_
    split
    · exact hy
    · exact KS.queueAttestationRead hy
  rw [SettleAttest.finishPass_eq]
  unfold SettleAttest.roundWritten SettleAttest.roundOf
  refine ⟨h.1, hR.2.1, hR.2.2.1, by simp [h.2.2.2.1], fun i => ?_⟩
  dsimp only
  have hx := h.task i
  by_cases hi : i < x.s.tasks.length
  · rw [SettleAttest.getD_map_task _ _ hi]
    unfold SettleAttest.finished
    split
    · exact TaskOK.notPassed hx rfl rfl rfl (by dsimp only; decide) rfl (Or.inr (by dsimp only; decide))
    · exact hx
  · have e1 : (x.s.tasks.map (SettleAttest.finished { x.s with tasks := x.s.tasks })).getD i default =
        x.s.tasks.getD i default := by
      simp only [List.getD_eq_getElem?_getD, List.getElem?_map]
      rw [List.getElem?_eq_none (by omega)]
      rfl
    rw [e1]
    exact hx

theorem KS.finishRounds {a : Stepping} :
    ∀ {n : Nat} {x : Stepping}, KS a x → KS a (finishRounds n x)
  | 0, _, h => h
  | n + 1, x, h => by
    unfold Workflow.finishRounds
    have h1 := KS.finishPass h
    dsimp only
    split
    · exact h1
    · exact KS.finishRounds h1

theorem KS.finishAttested {a x : Stepping} (h : KS a x) : KS a (finishAttested x) := KS.finishRounds h

theorem KS.mergeAttested {a x : Stepping} {ti : Nat} (h : KS a x) : KSP a (mergeAttested x ti) := by
  show KSP a _
  ok_unfold [Workflow.mergeAttested]
  repeat' ks_step

theorem KS.tellLateReview {a x : Stepping} {ti : Nat} {entry : Int64} {c : Handoff} {row : Row}
    (h : KS a x) : KS a (tellLateReview x ti entry c row) := by
  ok_unfold [Workflow.tellLateReview]
  repeat' ks_step

theorem KS.mergerCompleted {a x : Stepping} {r : Report} {entry : Run} (h : KS a x) :
    KS a (mergerCompleted x r entry) := by
  ok_unfold [Workflow.mergerCompleted]
  repeat' ks_step

end SelfCovStep

end Workflow

end ProgressLine

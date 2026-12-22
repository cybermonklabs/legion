import Cores.ProgressLine.Workflow.C5Starts
import Cores.ProgressLine.Workflow.SettleAttest

namespace ProgressLine
open _root_.Workflow

/-!
# A task is made done only through the settle of the attestations

LEGION's decision of 2026-12-16 16:46Z (INFRA-3570): a failure of an attester revokes each failed input, which goes
back to its last implementation step, and "it becomes done again only as any task does, through `finishAttested`".
This module holds what the statement over every step reads, and the gate's half of its proof: the gate of the settle
(`AttestationComplete`, whose `taskAttested` the copy's `finishPass` reads) gives a pass from every attester that reads
the task (`attested_of_taskAttested`), and what an attester reads depends only on the tasks' ids, needs and lines
(`shape`), the plan's attests, and the evidence (`attested_congr`). The walk over every function of the copy is
`DoneOnlyWalk.lean`.
-/

namespace Workflow

namespace DoneOnly

/-- The fields of a task that say what it attests and what attests it: its id, needs and line, and whether it was
carried from an ended change whose work did not merge, which no attester reads (`endedUnmerged`, LEGION 2026-12-19
07:25:55Z). -/
def shape (t : Task) : String × List String × List LineStep × Bool := (t.id, t.needs, t.line, t.endedUnmerged)

/-- Every attester of `s` that reads `id` at a place of its line, as the gate reads them (`attesterCovered`), holds a
pass for it there in `s`'s evidence. -/
def AttestedByAll (s : State) (id : String) : Prop :=
  ∀ X ∈ s.tasks, ∀ k < X.line.length, isStepPlace X (Int64.ofNat (k + 1)) = true →
    id ∈ attestedInputs s X (Int64.ofNat (k + 1)) →
    ∃ e ∈ s.evidence, e.task = id ∧ e.attester = X.id ∧ e.position = Int64.ofNat (k + 1) ∧ e.verdict = VerdictPass

/-! ## What an attester reads depends on the shapes alone -/

theorem shape_eq {u v : Task} (h : shape u = shape v) : u.id = v.id ∧ u.needs = v.needs ∧ u.line = v.line := by sorry

theorem shape_ended {u v : Task} (h : shape u = shape v) : u.endedUnmerged = v.endedUnmerged := by sorry

theorem ids_of_shape {a b : List Task} (h : a.map shape = b.map shape) : a.map (·.id) = b.map (·.id) := by sorry

theorem length_of_shape {a b : List Task} (h : a.map shape = b.map shape) : a.length = b.length := by sorry

theorem getD_shape {a b : List Task} (h : a.map shape = b.map shape) (i : Nat) :
    shape (a.getD i default) = shape (b.getD i default) := by sorry

theorem taskOf_shape {a b : List Task} (h : a.map shape = b.map shape) (id : String) :
    (taskOf a id).2 = (taskOf b id).2 ∧ shape (taskOf a id).1 = shape (taskOf b id).1 := by sorry

theorem implements_shape {u v : Task} (h : shape u = shape v) : implements u = implements v := by sorry

theorem visitInputs_shape {a b : List Task} (h : a.map shape = b.map shape) :
    ∀ (fuel : Nat) (id : String) (acc : List String × List String),
      visitInputs a fuel id acc = visitInputs b fuel id acc
  := by sorry

theorem implementationInputs_shape {a b : List Task} (h : a.map shape = b.map shape) {t u : Task}
    (htu : shape t = shape u) : implementationInputs a t = implementationInputs b u := by sorry

theorem stepAt_shape {u v : Task} (h : shape u = shape v) (p : Int64) : stepAt u p = stepAt v p := by sorry

theorem isStepPlace_shape {u v : Task} (h : shape u = shape v) (p : Int64) : isStepPlace u p = isStepPlace v p := by sorry

theorem lastImplementation_shape {u v : Task} (h : shape u = shape v) : lastImplementation u = lastImplementation v := by sorry

theorem attestedInputs_shape {s s' : State} (ha : s.attests = s'.attests) (h : s.tasks.map shape = s'.tasks.map shape)
    {t u : Task} (htu : shape t = shape u) (p : Int64) : attestedInputs s t p = attestedInputs s' u p := by sorry

/-- What every attester reads, and the passes it holds, are the same in two states of the same attests, shapes and
evidence. -/
theorem attested_congr {s s' : State} (ha : s.attests = s'.attests) (h : s.tasks.map shape = s'.tasks.map shape)
    (he : s.evidence = s'.evidence) {id : String} (hA : AttestedByAll s id) : AttestedByAll s' id := by sorry

/-! ## The gate gives a pass from every attester -/

/-! `evidenceOf_found`, `forIn_early_ne`, `forIn_bad`, `coverBad` and `attesterCovered_spec` stand in
`CoverSpec.lean`, which the settle's proof reads too. -/

/-- A loop of an `Option (Option γ)` early answer that never answers `some none` ran every pass, each keeping `P`. -/
theorem forIn_early_ne_none {α β γ : Type} [Inhabited α] {l : List α} {init : Option (Option γ) × β}
    {f : α → Option (Option γ) × β → Id (ForInStep (Option (Option γ) × β))}
    (P : Nat → Option (Option γ) × β → Prop)
    (hne : (Id.run (forIn l init f)).1 ≠ some none) (h0 : P 0 init)
    (hs : ∀ n, n < l.length → ∀ b, P n b →
      (∃ b', f (l.getD n default) b = pure (ForInStep.yield b') ∧ P (n + 1) b') ∨
      (∃ b', f (l.getD n default) b = pure (ForInStep.done b') ∧ b'.1 = some none)) :
    P l.length (Id.run (forIn l init f)) := by sorry

theorem ne_some_none_of_some_some {γ : Type} {o : Option (Option γ)} {x : γ} (h : o = some (some x)) :
    o ≠ some none := by sorry

theorem ne_some_none_of_none {γ : Type} {o : Option (Option γ)} (h : o = none) : o ≠ some none := by sorry

/-- The inner loop of `attestedPass`: each id of `L` not yet required is added. -/
def growReq (L req : List String) (g : Bool) : List String × Bool :=
  Id.run (forIn L (req, g) fun id (__s : List String × Bool) =>
    if (!__s.fst.contains id) = true then (pure (ForInStep.yield (__s.fst ++ [id], true)) : Id _)
    else pure (ForInStep.yield (__s.fst, __s.snd)))

theorem growReq_keeps (L req : List String) (g : Bool) : ∀ y ∈ req, y ∈ (growReq L req g).1 := by sorry

/-- The ids an attester's steps read, as `attestedPass` reads them: itself where it implements, else its
implementation inputs. -/
def readsOf (s : State) (X : Task) : List String :=
  if implements X then [X.id] else implementationInputs s.tasks X

theorem any_contains_mono {l r1 r2 : List String} (h : l.any (fun id => r1.contains id) = true)
    (hs : ∀ y ∈ r1, y ∈ r2) : l.any (fun id => r2.contains id) = true := by sorry

/-- What `attestedPass` answers where it answers: every attester that reads an id required at its start is
covered. -/
theorem attestedPass_covered {s : State} {required : List String} {x : List String × Bool}
    (h : attestedPass s required = some x) :
    ∀ X ∈ s.tasks, X.line.any (fun step => step.attests) = true →
      (readsOf s X).any (fun id => required.contains id) = true → attesterCovered s X = true := by sorry

/-- A step that attests: its line has an attesting step. -/
theorem stepAt_attests {X : Task} {p : Int64} (hok : (stepAt X p).2 = true) (ha : (stepAt X p).1.attests = true) :
    X.line.any (fun step => step.attests) = true := by sorry

/-- An id an attester's step reads: the attester has an attesting step, and the id is one `attestedPass` reads. -/
theorem attests_of_mem {s : State} {X : Task} {p : Int64} {id : String} (h : id ∈ attestedInputs s X p) :
    X.line.any (fun step => step.attests) = true ∧ id ∈ readsOf s X := by sorry

/-- The gate of the settle gives a pass from every attester that reads the task (`AttestationComplete` reads
`taskAttested`). -/
theorem attested_of_taskAttested {s : State} {id : String} (h : taskAttested s id = true) : AttestedByAll s id := by sorry

end DoneOnly

end Workflow

end ProgressLine

import Cores.Workflow.PlanIntake

/-!
# The names a re-admitted generation's starts give, and the unmerged heads an earlier run left on them (INFRA-6532)

Guarantee 8 ("no work is lost", R16), its disposition part: every unmerged head an issue's earlier run left has a
recorded disposition, or is kept for a task that names it. LEGION (2026-12-18 17:15Z) added the case of
cybermonklabs/legion#10349's deep audit (its report's finding 11): when a re-admitted issue's first step starts, whichever
task starts first takes the issue's branch, and with it any unmerged head the earlier run left there, with no
disposition recorded. Plan task p-disposition (dispatch://INFRA-3570/artifact/plan-md, version 122) decides that case:
that start "records a transfer disposition for that head, keyed by the earlier run's original task and bound to the new
task under R30's identity rules (not keyed by the new task, and not a cancellation)".

## The engine's transfer, cited

At daemon-cutover 1f57adef (`packages/daemon/internal/`, the head of #10082):

- A re-admission opens a new generation (`admit/admit.go:2242-2337`, `stored.Generation++` at `:2311`); only a carried
  orphan's plan is carried with its rows as they stood (`:2330-2334`).
- The gate's opening settles the plan (`workflow/engine_phase_start.go:415-419`, `planFirstStep`): a generation with no
  plan rows takes the owner's newest plan, carried without `carried` (`workflow/plan.go:164-188`,
  `record/plan.go:1538-1602`): each task waits at no act with no branch (`:1554-1556`), and no `plan_branches` row is
  copied (that copy is `carried`'s alone, `:1574-1575`). It queues the issue's branch row (`engine_phase_start.go:419`),
  which leaves a branch GitHub already has where it is (`daemon/outbox.go:7998-8002, 8055-8061, 8101-8109`): the
  earlier run's head stays on `legion/<KEY>`.
- `startReady` starts each task whose needs are done in the order the plan's rows are read (`workflow/tasks.go:96-105,
  139-156`), which is the task ids' order (`record/plan.go:1103-1104`), and each start gives its task its branch first
  (`startTaskCopy`, `workflow/task_copy.go:35-52`). The core's save does the same for a task its step starts
  (`corerun/workflowcore/save.go:188-196`).
- `AssignTaskBranch` (`record/plan_tasks.go:16-134`) keeps a branch the task's row holds (`:75-76`); else it counts as
  given each name another task's row holds (`:79-80`), each name the generation gave unless the plan holds this task
  alone and gave only to one task (`:86-117`), and each name a generation before the newest next change gave, save the
  issue's branch (`:86-88`); it gives the issue's branch where it is not given, else the first give of the task's slug
  that is not (`:118-121`, `claim/branch.go:20-22, 67-85`), and writes it on the row and among the generation's names
  (`:122-131`). It reads no earlier run's work and writes no disposition. A new generation has given nothing, so its
  first start takes `legion/<KEY>`, with the head the earlier run left there.

Main at 689380f4 does the same at the same points: `AssignTaskBranch` is the same function (`record/plan_tasks.go:16-134`),
and so are `startTaskCopy` (`workflow/task_copy.go:35-52`), `startReady` (`workflow/tasks.go:95-155`), the order of the
plan's rows (`record/plan.go:1095-1096`), `takeFirstPlan` (`workflow/plan.go:164-188`), `CarryPlan`
(`record/plan.go:1528-1592`), the branch row (`daemon/outbox.go:7919-7983, 8022-8030`) and `readmit`
(`admit/admit.go:2240-2335`). The transfer is shared; main's core has no save that gives a branch.

## The rule

The decided rule (`decided`) is Main's choice (1) of 2026-12-18, from plan version 122 and LEGION's words, which LEGION
confirmed at 17:48Z:

- a task that left an unmerged head in an earlier run takes that head's branch again, where the generation has not
  given it (LEGION's "the head kept for a task that names it"; `AssignTaskBranch`'s own doc says "a re-admission gives
  each task its name again", `record/plan_tasks.go:40-43`);
- every other start takes the name `AssignTaskBranch` gives today;
- a start that takes a name on which an earlier run left an unmerged head of another task records, in the same write,
  a transfer disposition of that head, keyed by its original task (the earlier generation and the task's id: spec line
  560, a task's logical identity is its issue and block, its attempt's generation is the run's) and bound to the task
  that starts (plan version 122). The original task taking its own head back records nothing: the head is kept for it.

The plan's rule alone (`planOnly`, Main's (2)) records the transfer but gives names as today. It loses a head: where the
first task to start held another name in the earlier run (`swap`, reachable as `swap_reachable` shows), it takes the
issue's branch and leaves its own head with no task and no disposition (`Faults/TransferLosesOwn.lean`). Today's rule
(`today`) records nothing (`Faults/TransferUnrecorded.lean`).

## What the model holds of the record

`Names` is the record of one issue at one generation that `AssignTaskBranch` reads and writes: the plan's rows in task
order, the names the generation gave (`plan_branches`), the earlier names it counts, and beside them the unmerged heads
earlier runs left (`Left`: GitHub keeps each branch at its head, `daemon/outbox_task_branch.go:43-50` and the branch row
above; the record keeps the step runs with their branch and the open pull requests, read by #10349's `issueWork.of`,
`workflow/plan_given.go:448-517` at 2dd525ec) and the dispositions recorded.

Known limits, each outside every statement here:
- A slug is the task's id (`plan.TaskSlug`, `plan/slug.go:18-33`, hashes an id of another shape); a name is the shape
  `claim` builds (`Name`), not its text.
- A started task of the release before with no branch on its row is not modelled: a carried generation's rows wait with
  no branch, and each start writes its branch first.
- A task that left unmerged heads on two branches is outside `WF`: one start takes one name. A run of today's rule can
  leave one (a task that took another name than its earlier one); that no run of the decided rule does is not proved here.

The names are in namespace `Workflow.DispositionTransfer`.
-/

namespace Workflow
namespace DispositionTransfer

/-! ## Names, rows and heads -/

/-- A branch of an issue's plan as `claim` builds it: the issue's own branch, `legion/<KEY>` (`claim.IssueBranch`,
`claim/branch.go:20-22`), or the `n`-th give of a slug, `legion/<KEY>.<slug>` for the first and
`legion/<KEY>.<slug>.<n>` from the second on (`claim.TaskBranchOfGive`, `:76-85`). `claim.BranchTask` (`:87-100`) reads
each back, so two names of different shapes are different branches. -/
inductive Name
  | issue
  | give (slug : String) (n : Nat)
  deriving DecidableEq, Repr, Inhabited

/-- The branch's text for the issue `key`. -/
def Name.text (key : String) : Name → String
  | .issue => "legion/" ++ key
  | .give slug n => if n ≤ 1 then "legion/" ++ key ++ "." ++ slug else "legion/" ++ key ++ "." ++ slug ++ "." ++ toString n

/-- A row of the plan at the generation, as `AssignTaskBranch` reads it (`record/plan_tasks.go:55-70`): the task and
the branch its row holds (none for `""`). -/
structure Row where
  task : String
  branch : Option Name
  deriving DecidableEq, Repr, Inhabited

/-- An unmerged head an earlier run left: its original task (that run's generation and the task's id), the branch it
stands on and the head. -/
structure Left where
  generation : Nat
  task : String
  branch : Name
  head : String
  deriving DecidableEq, Repr, Inhabited

/-- A task's identity across generations (spec line 560): the generation of the run and the task's id. -/
structure Original where
  generation : Nat
  task : String
  deriving DecidableEq, Repr, Inhabited

/-- The two dispositions of spec line 590: cancellation, with the owner's reason and an archival tag, and the move of the
original work under a new binding. -/
inductive Kind
  | cancelled
  | transferred
  deriving DecidableEq, Repr, Inhabited

/-- A recorded disposition of a head: keyed by its original task, with the head and its branch, its kind, and the task
of the generation it is bound to. -/
structure Disposition where
  original : Original
  head : String
  branch : Name
  kind : Kind
  bound : String
  deriving DecidableEq, Repr, Inhabited

/-- The record of one issue at one generation that `AssignTaskBranch` reads and writes, with the earlier runs' unmerged
heads and the dispositions beside it. -/
structure Names where
  /-- The plan's rows at the generation, in task order (`record/plan.go:1103-1104`). -/
  rows : List Row
  /-- The names the generation gave, each with whether the plan held its task alone (`plan_branches`). -/
  gave : List (Name × Bool)
  /-- The names a generation before the newest next change gave, save the issue's branch (`plan_tasks.go:86-88`). -/
  carried : List Name
  /-- The unmerged heads earlier runs left. -/
  left : List Left
  /-- The dispositions recorded. -/
  dispositions : List Disposition
  deriving DecidableEq, Repr, Inhabited

/-- The task whose row holds name `c`, the first in task order; none where no row holds it. -/
def holderIn : List Row → Name → Option String
  | [], _ => none
  | r :: rs, c => if r.branch = some c then some r.task else holderIn rs c

/-! ## `AssignTaskBranch`, and the two rules beside it -/

/-- The names `AssignTaskBranch` counts as given for task `id` (`plan_tasks.go:71-117`): each name another task's row
holds, the earlier names it counts, and the names the generation gave, unless the plan holds this task alone and the
generation gave only to the one task of a plan of one. -/
def givenOf (n : Names) (id : String) : List Name :=
  let rows := (n.rows.filter fun r => r.task != id).filterMap (·.branch)
  let gave := if n.rows.length != 1 || n.gave.any (fun g => !g.2) then n.gave.map (·.1) else []
  rows ++ n.carried ++ gave

/-- The first give of `slug` from the `k`-th that is not among `used` (`plan_tasks.go:119-121`). `fuel` names enough
gives: `used` holds at most its length of them. -/
def freeGive (used : List Name) (slug : String) : Nat → Nat → Name
  | 0, k => .give slug k
  | fuel + 1, k => if used.contains (.give slug k) then freeGive used slug fuel (k + 1) else .give slug k

/-- The name `AssignTaskBranch` gives where nothing is given to the row (`plan_tasks.go:118-121`): the issue's branch
where it is not among `used`, else the first give of the task's slug that is not. -/
def firstFree (used : List Name) (slug : String) : Name :=
  if used.contains .issue then freeGive used slug used.length 1 else .issue

/-- The rule a start gives names by. -/
structure Rule where
  /-- A task that left an unmerged head in an earlier run takes that head's branch again, where it is not given. -/
  own : Bool
  /-- The start records a transfer of each earlier head of another task on the name it takes. -/
  record : Bool
  deriving DecidableEq, Repr

/-- Today's `AssignTaskBranch`. -/
def today : Rule := ⟨false, false⟩

/-- Plan version 122's transfer disposition, with today's names (Main's (2)). -/
def planOnly : Rule := ⟨false, true⟩

/-- The decided rule (Main's (1)). -/
def decided : Rule := ⟨true, true⟩

/-- The branch of the unmerged head task `id` left in an earlier run, where it is not among `used`. -/
def ownName (n : Names) (id : String) (used : List Name) : Option Name :=
  (n.left.find? fun l => l.task == id && !used.contains l.branch).map (·.branch)

/-- The name a start of task `id` with no branch on its row takes under `rule`. -/
def choose (rule : Rule) (n : Names) (id : String) : Name :=
  let used := givenOf n id
  match (if rule.own then ownName n id used else none) with
  | some b => b
  | none => firstFree used id

/-- The transfer disposition of the earlier head `l`, on `b`, keyed by its original task and bound to task `id`. -/
def transferOf (l : Left) (id : String) (b : Name) : Disposition :=
  { original := ⟨l.generation, l.task⟩, head := l.head, branch := b, kind := .transferred, bound := id }

/-- The transfer of each unmerged head of another task an earlier run left on `b`, bound to task `id`. -/
def transfers (n : Names) (id : String) (b : Name) : List Disposition :=
  (n.left.filter fun l => l.branch == b && l.task != id).map fun l => transferOf l id b

/-- The rows with task `id`'s row, which holds no branch, given `b` (`plan_tasks.go:128-131`). -/
def setBranch (id : String) (b : Name) : List Row → List Row
  | [] => []
  | r :: rs => (if r.task = id ∧ r.branch = none then { r with branch := some b } else r) :: setBranch id b rs

/-- The write of a give of `b` to task `id` (`plan_tasks.go:122-131`): the row, the generation's name (kept as first
written where it stands), and under `rule.record` the transfers in the same write. -/
def write (rule : Rule) (n : Names) (id : String) (b : Name) : Names :=
  { n with rows := setBranch id b n.rows,
           gave := if n.gave.any (·.1 == b) then n.gave else n.gave ++ [(b, n.rows.length == 1)],
           dispositions := if rule.record then n.dispositions ++ transfers n id b else n.dispositions }

/-- The give of task `id`'s branch at its start (`AssignTaskBranch`): none where the plan holds no such task (`:83-85`),
the branch its row holds (`:75-76`), else the name `rule` chooses, written. -/
def assign (rule : Rule) (n : Names) (id : String) : Option (Names × Name) :=
  match n.rows.find? (·.task == id) with
  | none => none
  | some r =>
    match r.branch with
    | some b => some (n, b)
    | none => some (write rule n id (choose rule n id), choose rule n id)

/-- The starts of tasks `ids`, one after another; a refused give starts nothing. -/
def starts (rule : Rule) (n : Names) : List String → Names
  | [] => n
  | id :: ids =>
    match assign rule n id with
    | some (n', _) => starts rule n' ids
    | none => starts rule n ids

/-! ## Guarantee 8's disposition part over the names -/

/-- An earlier unmerged head is covered: no row holds its branch and its own task's row holds none yet (kept for the
task that names it, which has not started); or its own task holds its branch (kept for it); or the task that holds its
branch is bound to it by a transfer disposition keyed by its original task (not by the new task, and not a
cancellation). -/
def Covered (n : Names) (l : Left) : Prop :=
  match holderIn n.rows l.branch with
  | none => ∃ r ∈ n.rows, r.task = l.task ∧ r.branch = none
  | some t => t = l.task ∨ ∃ d ∈ n.dispositions,
      d.original = ⟨l.generation, l.task⟩ ∧ d.head = l.head ∧ d.branch = l.branch ∧ d.kind = .transferred ∧ d.bound = t

instance (n : Names) (l : Left) : Decidable (Covered n l) := by
  unfold Covered; split <;> infer_instance

/-- Every earlier unmerged head is covered. -/
def AllCovered (n : Names) : Prop := ∀ l ∈ n.left, Covered n l

instance (n : Names) : Decidable (AllCovered n) := by unfold AllCovered; infer_instance

/-- The record's shape a start keeps: each task left an unmerged head on one branch at most; no earlier unmerged head
stands on a name counted from before the newest next change (that work merged, and no generation from the change on
gives such a name, `plan_tasks.go:36-40`); and a name the generation gave is held by a row. -/
def WF (n : Names) : Prop :=
  (∀ l₁ ∈ n.left, ∀ l₂ ∈ n.left, l₁.task = l₂.task → l₁ = l₂) ∧
  (∀ l ∈ n.left, l.branch ∉ n.carried) ∧
  (∀ l ∈ n.left, l.branch ∈ n.gave.map (·.1) → holderIn n.rows l.branch ≠ none)

instance (n : Names) : Decidable (WF n) := by unfold WF; infer_instance

/-- A re-admitted generation before its first start: each row waits with no branch, the generation gave nothing
(`record/plan.go:1554-1556, 1574-1575`), each task that left an unmerged head stands in the plan (#10349 refuses a first
plan or a version that leaves it out, `workflow/plan_given.go:383-421` at 2dd525ec), each left one head, and none stands
on a name counted from before the newest next change. -/
def Readmitted (n : Names) : Prop :=
  (∀ r ∈ n.rows, r.branch = none) ∧ n.gave = [] ∧ (∀ l ∈ n.left, ∃ r ∈ n.rows, r.task = l.task) ∧
  (∀ l₁ ∈ n.left, ∀ l₂ ∈ n.left, l₁.task = l₂.task → l₁ = l₂) ∧ (∀ l ∈ n.left, l.branch ∉ n.carried)

instance (n : Names) : Decidable (Readmitted n) := by unfold Readmitted; infer_instance

/-- A give under `rule` keeps the shape and covers every earlier unmerged head it covered. -/
def StepCovers (rule : Rule) : Prop :=
  ∀ (n n' : Names) (id : String) (b : Name), WF n → AllCovered n → assign rule n id = some (n', b) →
    WF n' ∧ AllCovered n'

/-- Every run of starts of a re-admitted generation under `rule` covers every earlier unmerged head. -/
def StartsCover (rule : Rule) : Prop :=
  ∀ (n : Names) (ids : List String), Readmitted n → AllCovered (starts rule n ids)

/-! ## The proofs -/

theorem holderIn_ne_none {rs : List Row} {x : Row} {c : Name} (hx : x ∈ rs) (hb : x.branch = some c) :
    holderIn rs c ≠ none := by
  induction rs with
  | nil => cases hx
  | cons r rs ih =>
    unfold holderIn
    split
    · simp
    · next hr =>
      rcases List.mem_cons.mp hx with h | h
      · subst h; exact absurd hb hr
      · exact ih h

theorem holderIn_none_of {rs : List Row} {c : Name} (h : ∀ r ∈ rs, r.branch = none) : holderIn rs c = none := by
  induction rs with
  | nil => rfl
  | cons r rs ih =>
    unfold holderIn
    rw [h r (List.mem_cons_self ..)]
    simp only [reduceCtorEq, ite_false]
    exact ih fun x hx => h x (List.mem_cons_of_mem _ hx)

theorem setBranch_holder_ne (id : String) {b c : Name} (hc : c ≠ b) (rs : List Row) :
    holderIn (setBranch id b rs) c = holderIn rs c := by
  induction rs with
  | nil => rfl
  | cons r rs ih =>
    unfold setBranch holderIn
    split
    · next h =>
      have h1 : ¬ (some b = some c) := fun e => hc (Option.some.inj e).symm
      have h2 : ¬ (r.branch = some c) := by rw [h.2]; simp
      simp only [h1, h2, ite_false]
      exact ih
    · simp only [ih]

theorem setBranch_holder_b (id : String) (b : Name) {rs : List Row} (hw : ∃ x ∈ rs, x.task = id ∧ x.branch = none) :
    holderIn (setBranch id b rs) b = some id ∨
      (holderIn (setBranch id b rs) b = holderIn rs b ∧ holderIn rs b ≠ none) := by
  induction rs with
  | nil => obtain ⟨x, hx, _⟩ := hw; cases hx
  | cons r rs ih =>
    unfold setBranch holderIn
    split
    · next h => left; simp [h.1]
    · next h =>
      split
      · simp
      · next hr =>
        obtain ⟨x, hx, hxt, hxb⟩ := hw
        rcases List.mem_cons.mp hx with e | e
        · subst e; exact absurd ⟨hxt, hxb⟩ h
        · exact ih ⟨x, e, hxt, hxb⟩

theorem setBranch_mem (id : String) (b : Name) {rs : List Row} {x : Row} (hx : x ∈ rs)
    (hn : ¬ (x.task = id ∧ x.branch = none)) : x ∈ setBranch id b rs := by
  induction rs with
  | nil => cases hx
  | cons r rs ih =>
    unfold setBranch
    rcases List.mem_cons.mp hx with e | e
    · subst e; simp [hn]
    · exact List.mem_cons_of_mem _ (ih e)

/-- Under the decided rule, a task that left an unmerged head no row holds takes that head's branch. -/
theorem choose_own {n : Names} {id : String} {l : Left} (wf : WF n) (hl : l ∈ n.left) (ht : l.task = id)
    (hh : holderIn n.rows l.branch = none) : choose decided n id = l.branch := by
  obtain ⟨one, notCarried, gaveHeld⟩ := wf
  have hnot : l.branch ∉ givenOf n id := by
    unfold givenOf
    simp only [List.mem_append, not_or]
    refine ⟨⟨?_, notCarried l hl⟩, ?_⟩
    · intro hm
      obtain ⟨x, hx, hxb⟩ := List.mem_filterMap.mp hm
      exact holderIn_ne_none (List.mem_filter.mp hx).1 hxb hh
    · split
      · intro hm; exact gaveHeld l hl hm hh
      · simp
  have hsome : (n.left.find? fun l' => l'.task == id && !(givenOf n id).contains l'.branch).isSome :=
    List.find?_isSome.mpr ⟨l, hl, by simp [ht, hnot]⟩
  obtain ⟨l', hl'⟩ := Option.isSome_iff_exists.mp hsome
  have hp := List.find?_some hl'
  have hm := List.mem_of_find?_eq_some hl'
  simp only [Bool.and_eq_true, beq_iff_eq] at hp
  have := one l hl l' hm (by rw [ht, hp.1])
  subst this
  show (match (if decided.own then ownName n id (givenOf n id) else none) with
    | some b => b
    | none => firstFree (givenOf n id) id) = l.branch
  simp only [decided, ite_true, ownName, hl', Option.map_some]

/-- A give of `b` with the transfers recorded keeps the shape and the cover, where `b` is the branch of every unmerged
head of the task that starts that no row holds. -/
theorem write_covers {rule : Rule} (hrec : rule.record = true) {n : Names} {id : String} {b : Name}
    (wf : WF n) (cov : AllCovered n) (hw : ∃ x ∈ n.rows, x.task = id ∧ x.branch = none)
    (hown : ∀ l ∈ n.left, l.task = id → holderIn n.rows l.branch = none → l.branch = b) :
    WF (write rule n id b) ∧ AllCovered (write rule n id b) := by
  obtain ⟨one, notCarried, gaveHeld⟩ := wf
  have hb := setBranch_holder_b id b hw (rs := n.rows)
  have hdisp : ∀ d ∈ n.dispositions, d ∈ (write rule n id b).dispositions := by
    intro d hd; simp [write, hrec, hd]
  refine ⟨⟨one, notCarried, ?_⟩, ?_⟩
  · intro l hl hg
    show holderIn (setBranch id b n.rows) l.branch ≠ none
    by_cases e : l.branch = b
    · rw [e]
      rcases hb with h | h
      · rw [h]; simp
      · exact h.1 ▸ h.2
    · rw [setBranch_holder_ne id e]
      apply gaveHeld l hl
      simp only [write] at hg
      split at hg
      · exact hg
      · simp only [List.map_append, List.mem_append, List.map_cons, List.map_nil, List.mem_singleton] at hg
        rcases hg with hg | hg
        · exact hg
        · exact absurd hg e
  · intro l hl
    have hcov := cov l hl
    unfold Covered at hcov ⊢
    show match holderIn (setBranch id b n.rows) l.branch with
      | none => ∃ r ∈ setBranch id b n.rows, r.task = l.task ∧ r.branch = none
      | some t => t = l.task ∨ ∃ d ∈ (write rule n id b).dispositions,
          d.original = ⟨l.generation, l.task⟩ ∧ d.head = l.head ∧ d.branch = l.branch ∧ d.kind = .transferred ∧
            d.bound = t
    by_cases e : l.branch = b
    · rw [e] at hcov ⊢
      rcases hb with h | h
      · rw [h]
        by_cases ht : id = l.task
        · exact Or.inl ht
        · refine Or.inr ⟨transferOf l id b, ?_, rfl, rfl, rfl, rfl, rfl⟩
          simp only [write, hrec, ite_true, List.mem_append]
          refine Or.inr (List.mem_map.mpr ⟨l, List.mem_filter.mpr ⟨hl, ?_⟩, rfl⟩)
          have ht' : l.task ≠ id := fun h => ht h.symm
          simp [e, ht']
      · rw [h.1]
        revert hcov
        rcases hh : holderIn n.rows b with _ | t
        · exact absurd hh h.2
        · intro hcov
          rcases hcov with hc | ⟨d, hd, hd'⟩
          · exact Or.inl hc
          · exact Or.inr ⟨d, hdisp d hd, hd'⟩
    · rw [setBranch_holder_ne id e]
      revert hcov
      rcases hh : holderIn n.rows l.branch with _ | t
      · rintro ⟨x, hx, hxt, hxb⟩
        refine ⟨x, setBranch_mem id b hx ?_, hxt, hxb⟩
        rintro ⟨hxi, -⟩
        exact e (hown l hl (hxt ▸ hxi) hh)
      · rintro (hc | ⟨d, hd, hd'⟩)
        · exact Or.inl hc
        · exact Or.inr ⟨d, hdisp d hd, hd'⟩

/-- Every give under the decided rule keeps the shape and covers every earlier unmerged head it covered. -/
theorem decided_step : StepCovers decided := by
  intro n n' id b wf cov h
  unfold assign at h
  split at h
  · cases h
  · next r hr =>
    split at h
    · cases h; exact ⟨wf, cov⟩
    · next hrb =>
      cases h
      have hp := List.find?_some hr
      simp only [beq_iff_eq] at hp
      exact write_covers rfl wf cov ⟨r, List.mem_of_find?_eq_some hr, hp, hrb⟩
        fun l hl ht hh => (choose_own wf hl ht hh).symm

theorem starts_covers {n : Names} (ids : List String) (wf : WF n) (cov : AllCovered n) :
    WF (starts decided n ids) ∧ AllCovered (starts decided n ids) := by
  induction ids generalizing n with
  | nil => exact ⟨wf, cov⟩
  | cons id ids ih =>
    unfold starts
    split
    · next n' b h => obtain ⟨wf', cov'⟩ := decided_step n n' id b wf cov h; exact ih wf' cov'
    · exact ih wf cov

/-- A re-admitted generation before its first start has the shape and covers every earlier unmerged head. -/
theorem readmitted_covers {n : Names} (h : Readmitted n) : WF n ∧ AllCovered n := by
  obtain ⟨hrows, hgave, hstand, one, notCarried⟩ := h
  refine ⟨⟨one, notCarried, ?_⟩, ?_⟩
  · intro l _ hg; rw [hgave] at hg; cases hg
  · intro l hl
    unfold Covered
    rw [holderIn_none_of hrows]
    obtain ⟨r, hr, hrt⟩ := hstand l hl
    exact ⟨r, hr, hrt, hrows r hr⟩

/-- Guarantee 8's disposition part over a re-admitted generation's starts: under the decided rule, every run of starts
leaves every unmerged head an earlier run left kept for its own task (on its branch, or untaken while that task has not
started) or bound to the task holding its branch by a transfer disposition keyed by its original task. -/
theorem decided_starts_cover : StartsCover decided :=
  fun _ ids h => (starts_covers ids (readmitted_covers h).1 (readmitted_covers h).2).2

/-! ## The engine's start of the ready tasks, with each start's name -/

/-- The record `startReady` writes: the plan intake's world and the names beside it. -/
structure Record where
  w : PlanIntake.World
  n : Names

/-- `startReady` (`workflow/tasks.go:96-156`): each task that waits at no act whose needs are done starts at its first
step, in the order of the plan's rows (`PlanIntake.startReady`), its branch given first in the same transaction
(`startTaskCopy`, `task_copy.go:35-52`); a refused give starts nothing (the transaction fails). -/
def startReadyNamed (rule : Rule) (r : Record) : Record :=
  (List.range r.w.s.tasks.length).foldl (fun r i =>
    let t := r.w.s.tasks.getD i default
    if decide (Progress.Unstarted t) && PlanIntake.needsDone r.w.s t then
      match assign rule r.n t.id with
      | some (n', _) => { w := PlanIntake.startFirst r.w i t, n := n' }
      | none => r
    else r) r

/-- The engine's start of the ready tasks under the decided rule keeps the shape and the cover. -/
theorem startReadyNamed_covers (r : Record) (wf : WF r.n) (cov : AllCovered r.n) :
    WF (startReadyNamed decided r).n ∧ AllCovered (startReadyNamed decided r).n := by
  unfold startReadyNamed
  generalize List.range r.w.s.tasks.length = l
  induction l generalizing r with
  | nil => exact ⟨wf, cov⟩
  | cons i is ih =>
    rw [List.foldl_cons]
    apply ih
    · dsimp only; split
      · split
        · next n' b h => exact (decided_step _ _ _ _ wf cov h).1
        · exact wf
      · exact wf
    · dsimp only; split
      · split
        · next n' b h => exact (decided_step _ _ _ _ wf cov h).2
        · exact cov
      · exact cov

/-! ## The two cases, and the history that reaches the second -/

/-- LEGION's case (DeepAudit10349's finding 11): the earlier run's task `a` left `ha` on the issue's branch; the new
generation's plan holds task `0`, which sorts first and left nothing (the owner's first plan of the generation added
it, which #10349 takes), and `a`. -/
def addedFirst : Names :=
  { rows := [⟨"0", none⟩, ⟨"a", none⟩], gave := [], carried := [], left := [⟨1, "a", .issue, "ha"⟩], dispositions := [] }

/-- The swap: the earlier run's `a` left `ha` on the issue's branch, and `0` left `h0` on `legion/<KEY>.0`. -/
def swap : Names :=
  { rows := [⟨"0", none⟩, ⟨"a", none⟩], gave := [], carried := [],
    left := [⟨1, "0", .give "0" 1, "h0"⟩, ⟨1, "a", .issue, "ha"⟩], dispositions := [] }

/-- The earlier run before its later version: plan version 1 holds `a` alone. -/
def firstRun : Names := { rows := [⟨"a", none⟩], gave := [], carried := [], left := [], dispositions := [] }

/-- The earlier run, read as today's release ran it: `a` starts and takes the issue's branch; a later version adds `0`,
which waits at no act with no branch (`PlanIntake.addedTask`; the rows in task order), and it starts. -/
def earlierRun : Names :=
  let n1 := (assign today firstRun "a").map (·.1) |>.getD firstRun
  let n2 := { n1 with rows := ⟨"0", none⟩ :: n1.rows }
  (assign today n2 "0").map (·.1) |>.getD n2

/-- A re-admission of a generation whose rows holding a branch left the heads `heads` unmerged: the plan carried
without `carried` (each row waits with no branch, `record/plan.go:1554-1556`), the generation's names not copied
(`:1574-1575`), and each such row's head left on its branch. -/
def readmit (n : Names) (generation : Nat) (heads : List (String × String)) : Names :=
  { rows := n.rows.map fun r => { r with branch := none }, gave := [], carried := n.carried,
    left := n.rows.filterMap fun r => match r.branch, heads.lookup r.task with
      | some b, some h => some ⟨generation, r.task, b, h⟩
      | _, _ => none,
    dispositions := n.dispositions }

/-- The swap is reached: `a` took the issue's branch, the later version's `0` took `legion/<KEY>.0`, and the
re-admission leaves both heads there, `0` first in the plan's order. -/
theorem swap_reachable : readmit earlierRun 1 [("0", "h0"), ("a", "ha")] = swap := by decide

/-- Both cases are re-admitted generations before their first start. -/
theorem cases_readmitted : Readmitted addedFirst ∧ Readmitted swap := by decide

/-- The decided rule in LEGION's case: `0` starts first and takes the issue's branch, with the transfer of `ha` keyed
by `a` at generation 1 and bound to `0` (plan version 122); `a` takes `legion/<KEY>.a`. -/
theorem decided_addedFirst :
    starts decided addedFirst ["0", "a"] =
      { addedFirst with rows := [⟨"0", some .issue⟩, ⟨"a", some (.give "a" 1)⟩],
                        gave := [(.issue, false), (.give "a" 1, false)],
                        dispositions := [⟨⟨1, "a"⟩, "ha", .issue, .transferred, "0"⟩] } ∧
      AllCovered (starts decided addedFirst ["0", "a"]) := by decide

/-- The decided rule in the swap: each task takes its own branch again, and nothing is transferred. -/
theorem decided_swap :
    starts decided swap ["0", "a"] =
      { swap with rows := [⟨"0", some (.give "0" 1)⟩, ⟨"a", some .issue⟩],
                  gave := [(.give "0" 1, false), (.issue, false)] } ∧
      AllCovered (starts decided swap ["0", "a"]) := by decide

/-- The statement asks for a transfer, keyed by the original task: a cancellation bound to the holder, or a transfer
keyed by the new task, does not cover the head. -/
theorem cover_needs_transfer_by_original :
    ¬ Covered { (write today addedFirst "0" .issue) with
        dispositions := [⟨⟨1, "a"⟩, "ha", .issue, .cancelled, "0"⟩] } ⟨1, "a", .issue, "ha"⟩ ∧
    ¬ Covered { (write today addedFirst "0" .issue) with
        dispositions := [⟨⟨2, "0"⟩, "ha", .issue, .transferred, "0"⟩] } ⟨1, "a", .issue, "ha"⟩ := by decide

/-- info: 'Workflow.DispositionTransfer.decided_step' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms decided_step
/--
info: 'Workflow.DispositionTransfer.decided_starts_cover' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms decided_starts_cover
/--
info: 'Workflow.DispositionTransfer.startReadyNamed_covers' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms startReadyNamed_covers
/-- info: 'Workflow.DispositionTransfer.swap_reachable' depends on axioms: [propext] -/
#guard_msgs in #print axioms swap_reachable
/-- info: 'Workflow.DispositionTransfer.cases_readmitted' depends on axioms: [propext] -/
#guard_msgs in #print axioms cases_readmitted
/-- info: 'Workflow.DispositionTransfer.decided_addedFirst' does not depend on any axioms -/
#guard_msgs in #print axioms decided_addedFirst
/-- info: 'Workflow.DispositionTransfer.decided_swap' does not depend on any axioms -/
#guard_msgs in #print axioms decided_swap
/-- info: 'Workflow.DispositionTransfer.cover_needs_transfer_by_original' does not depend on any axioms -/
#guard_msgs in #print axioms cover_needs_transfer_by_original

end DispositionTransfer
end Workflow

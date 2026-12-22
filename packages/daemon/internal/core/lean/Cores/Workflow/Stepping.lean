import Cores.Workflow.Words

/-!
# `Workflow` stepping: the part of `internal/core/workflow/step.go` that moves no task

`step.go`'s helpers, its lists and lookups, and Go's `stepping` (`Stepping`) with the methods that
emit effects but move no task. The functions that move a task call into `attest.go`, `review.go`,
`tree.go` and `held.go`, whose copies call these, so they are in `Step.lean`, after every group.

One definition per Go function, of the same name in lowerCamel, with Go's branches in Go's order;
a helper comes before its first use. A Go `int` index is a `Nat`, and every `int64` an `Int64`,
whose arithmetic wraps as Go's does. A Go `(T, bool)` answer is `T × Bool`, with `T`'s zero value
where Go returns it. Where Go indexes a line itself (`t.Line[i-1]`), the copy reads
`(stepAt t i).1`: the same step wherever Go's index is in range, and the zero step where Go panics.
-/

namespace Workflow

/-! ## The constants of `tree.go` that `standing` reads -/

def AwaitingChildren : Phase := "awaiting_children"
def TaskHeldForChildren : TaskState := "held_for_children"
def TaskAwaitingChildren : TaskState := "awaiting_children"

/-! ## Sorted lists -/

/--
Go's `slices.BinarySearchFunc`. Each pass of Go's `for i < j` lowers `j - i` by at least one, so the
list's length bounds the passes, sorted or not.
-/
def binarySearchFunc [Inhabited α] (x : List α) (target : β) (cmp : α → β → Ordering) : Nat × Bool := Id.run do
  let n := x.length
  let mut i := 0
  let mut j := n
  for _ in x do
    if !(i < j) then
      break
    let h := (i + j) / 2
    if cmp (x.getD h default) target == .lt then
      i := h + 1
    else
      j := h
  return (i, i < n && cmp (x.getD i default) target == .eq)

def put [Inhabited α] (list : List α) (v : α) (compare : α → α → Ordering) : List α :=
  let (i, found) := binarySearchFunc list v compare
  if found then list.set i v
  else list.take i ++ v :: list.drop i

def putTask (tasks : List Task) (i : Nat) (t : Task) : List Task :=
  tasks.set i t

def putApplied (applied : List Applied) (a : Applied) : List Applied :=
  put applied a fun x y => compare x.key y.key

def putRow (rows : List Row) (row : Row) : List Row :=
  put rows row fun x y =>
    (compare x.task y.task).then <| (compare x.place y.place).then (compare x.role y.role)

def putRun (runs : List Run) (run : Run) : List Run :=
  put runs run fun x y =>
    (compare x.task y.task).then <| (compare x.place y.place).then <|
      (compare x.role y.role).then (compare x.entry y.entry)

/-- Go's `tookReport`: `t`'s group took the report of its member at `place`. -/
def tookReport (t : Task) (place : Int64) : Bool :=
  t.groupTaken.contains place

/-! ## Lookups -/

def taskIndex (tasks : List Task) (id : String) : Nat × Bool := Id.run do
  let mut i := 0
  for t in tasks do
    if t.id == id then
      return (i, true)
    i := i + 1
  return (0, false)

def rowOf (rows : List Row) (task : String) (place : Int64) (role : String) : Row × Bool := Id.run do
  for row in rows do
    if row.task == task && row.place == place && row.role == role then
      return (row, true)
  return (default, false)

def rowAt (rows : List Row) (task : String) (place : Int64) (role : String) : Row :=
  let (row, ok) := rowOf rows task place role
  if ok then row
  else { (default : Row) with task, place, role }

def entryRun (runs : List Run) (task : String) (place : Int64) (role : String) : Run × Bool := Id.run do
  let mut found : Run := default
  let mut ran := false
  for run in runs do
    if run.task == task && run.place == place && run.role == role && (!ran || run.entry > found.entry) then
      found := run
      ran := true
  return (found, ran)

/-- Go's `roleEntryRun`: `role`'s run of its highest entry on the issue; equal entries prefer the
later task, then the later place. -/
def roleEntryRun (runs : List Run) (role : String) : Run × Bool := Id.run do
  let mut found : Run := default
  let mut ran := false
  for run in runs do
    if run.role == role &&
        (!ran || ((compare run.entry found.entry).then <| (compare run.task found.task).then
          (compare run.place found.place)) == .gt) then
      found := run
      ran := true
  return (found, ran)

def highestEntry (runs : List Run) (role : String) : Int64 := Id.run do
  let mut high : Int64 := 0
  for run in runs do
    if run.role == role && run.entry > high then
      high := run.entry
  return high

def roleEntry (entries : List RoleEntry) (role : String) : Int64 :=
  let (i, found) := binarySearchFunc entries role fun e r => compare e.role r
  if found then (entries.getD i default).entry else 0

def owes (owed : List Owed) (claim : String) (run : Run) : Bool := Id.run do
  for o in owed do
    if o.claim == claim && o.task == run.task && o.place == run.place && o.entry == run.entry then
      return true
  return false

/-- Go's `supersedingEntry`: the highest entry above `entry` that `owed` holds for `task` at `place` and `role`, else
`entry`. A start the core owes there above the run the record holds is one whose run the record does not hold (the
core puts the run of each entry it owes beside the owe, `enterReady`, and the engine opens it with the owe): its start
was refused, its role or model gone (#10082 design row 3), and that start supersedes the run of `entry`. -/
def supersedingEntry (owed : List Owed) (task : String) (place : Int64) (role : String) (entry : Int64) : Int64 :=
  Id.run do
  let mut high := entry
  for o in owed do
    if o.task == task && o.place == place && o.role == role && o.entry > high then
      high := o.entry
  return high

/-! ## A task's line -/

def handoffOf (p : Phase) : String × String :=
  if p == Planning then ("plan", Planner)
  else if p == Implementing then ("implement", Implementer)
  else if p == Testing then ("test", Tester)
  else if p == Reviewing then ("review", Reviewer)
  else ("", "")

def stepAt (t : Task) (place : Int64) : LineStep × Bool :=
  if place < 1 || place > Int64.ofNat t.line.length then (default, false)
  else (t.line.getD (place - 1).toNatClampNeg default, true)

/-- The row of `t`'s step where it stands: its own row at its place, or the zero row `rowAt` answers where none is kept.
The settle of the attestations reads it, and so does a pull request event. -/
def stepRow (s : State) (t : Task) : Row := rowAt s.rows t.id t.«at» (stepAt t t.«at»).1.role

def isStepPlace (t : Task) (place : Int64) : Bool :=
  let (step, ok) := stepAt t place
  ok && step.phase != Retro && step.phase != Merging

/-- Go's `groupAfter` loop (`for p := place + 1; isStepPlace(t, p) && t.Line[p-1].Together; p++`) from `p`, at most
`fuel` turns. Each turn's place is a step place of the line, so Go's loop turns at most the line's length times. -/
def groupAfterLoop (t : Task) : Nat → Int64 → List Int64
  | 0, _ => []
  | fuel + 1, p => if isStepPlace t p && (stepAt t p).1.together then p :: groupAfterLoop t fuel (p + 1) else []

/-- Go's `groupAfter`: each step place after `place` on `t`'s line joined to the one before it, in order. -/
def groupAfter (t : Task) (place : Int64) : List Int64 :=
  groupAfterLoop t t.line.length (place + 1)

/-- Go's `groupOf`: the active group of `t`, its place and each step place after it joined to the one before it; a
place that is no step place is a group of its own. -/
def groupOf (t : Task) : List Int64 :=
  if !isStepPlace t t.«at» then [t.«at»] else t.«at» :: groupAfter t t.«at»

/-- Go's `groupStart` loop (`for first > 1 && isStepPlace(t, first) && isStepPlace(t, first-1) &&
t.Line[first-1].Together { first-- }`) from `first`, at most `fuel` turns: each turn's place is a step place above 1,
so Go's loop turns at most the line's length times. -/
def groupBackLoop (t : Task) : Nat → Int64 → Int64
  | 0, first => first
  | fuel + 1, first =>
    if first > 1 && isStepPlace t first && isStepPlace t (first - 1) && (stepAt t first).1.together then
      groupBackLoop t fuel (first - 1)
    else first

/-- Go's `groupStart`: the first member of the stored group that holds `t`'s place. -/
def groupStart (t : Task) : Int64 := groupBackLoop t t.line.length t.«at»

/-- Go's `memberView`: `t` read at `place`, a member of its group. -/
def memberView (t : Task) (place : Int64) : Task := { t with «at» := place }

/-- Go's `wholeGroupOf`: every member of the stored group that holds `t`'s place, from its first. -/
def wholeGroupOf (t : Task) : List Int64 := groupOf (memberView t (groupStart t))

/-- Go's `grouped`: `t` stands in a group of more than one step. -/
def grouped (t : Task) : Bool := (wholeGroupOf t).length > 1

/-- Go's `groupMember`: the place of the member of `t`'s group whose step `role` works, 0 for none: an active member
while `t` waits for nothing, and any member of the whole group while `t` waits. -/
def groupMember (t : Task) (role : String) : Int64 :=
  ((if t.wait != "" then wholeGroupOf t else groupOf t).find? fun p => (stepAt t p).1.role == role).getD 0

/-- A line that joins no step gives no step that is joined, at any place. -/
theorem stepAt_together_no_joins (t : Task) (p : Int64) (h : ∀ s ∈ t.line, s.together = false) :
    (stepAt t p).1.together = false := by
  unfold stepAt
  split
  · rfl
  · dsimp only
    rw [List.getD_eq_getElem?_getD]
    cases hx : t.line[(p - 1).toNatClampNeg]? with
    | none => rfl
    | some x => exact h x (List.mem_of_getElem? hx)

theorem groupAfterLoop_no_joins (t : Task) (n : Nat) (p : Int64) (h : ∀ s ∈ t.line, s.together = false) :
    groupAfterLoop t n p = [] := by
  cases n with
  | zero => rfl
  | succ n => simp [groupAfterLoop, stepAt_together_no_joins t p h]

theorem groupAfter_no_joins (t : Task) (place : Int64) (h : ∀ s ∈ t.line, s.together = false) :
    groupAfter t place = [] :=
  groupAfterLoop_no_joins _ _ _ h

/-- A task whose line joins no step is a group of its own place. -/
theorem groupOf_no_joins (t : Task) (h : ∀ s ∈ t.line, s.together = false) : groupOf t = [t.«at»] := by
  simp [groupOf, groupAfter_no_joins t _ h]

theorem groupBackLoop_no_joins (t : Task) (n : Nat) (first : Int64) (h : ∀ s ∈ t.line, s.together = false) :
    groupBackLoop t n first = first := by
  cases n with
  | zero => rfl
  | succ n => simp [groupBackLoop, stepAt_together_no_joins t first h]

theorem groupStart_no_joins (t : Task) (h : ∀ s ∈ t.line, s.together = false) : groupStart t = t.«at» :=
  groupBackLoop_no_joins _ _ _ h

/-- A task whose line joins no step stands in no group: every step of it runs alone, as before joins. -/
theorem grouped_no_joins (t : Task) (h : ∀ s ∈ t.line, s.together = false) : grouped t = false := by
  have hv : ∀ s ∈ (memberView t (groupStart t)).line, s.together = false := h
  simp [grouped, wholeGroupOf, groupOf_no_joins _ hv]

/-- A step place is a step of the line, neither the retro nor the merge. -/
theorem isStepPlace_eq_true {t : Task} {p : Int64} (h : isStepPlace t p = true) :
    (stepAt t p).2 = true ∧ (stepAt t p).1.phase ≠ Retro ∧ (stepAt t p).1.phase ≠ Merging := by
  unfold isStepPlace at h
  simp at h
  exact ⟨h.1.1, h.1.2, h.2⟩

/-- Each place the loop of `groupAfter` gives is a step place. -/
theorem mem_groupAfterLoop {t : Task} : ∀ {n : Nat} {p q : Int64}, q ∈ groupAfterLoop t n p → isStepPlace t q = true
  | 0, _, _, h => by simp [groupAfterLoop] at h
  | n + 1, p, q, h => by
    unfold groupAfterLoop at h
    split at h
    · rename_i hc
      rcases List.mem_cons.mp h with rfl | h
      · exact (Bool.and_eq_true _ _ ▸ hc).1
      · exact mem_groupAfterLoop h
    · simp at h

/-- Where `t` stands at a step place, each member of its active group is a step place. -/
theorem mem_groupOf_isStepPlace {t : Task} {q : Int64} (ht : isStepPlace t t.«at» = true) (h : q ∈ groupOf t) :
    isStepPlace t q = true := by
  unfold groupOf at h
  simp only [ht, Bool.not_true, Bool.false_eq_true, ↓reduceIte, List.mem_cons] at h
  rcases h with rfl | h
  · exact ht
  · exact mem_groupAfterLoop h

/-- The task's own place is the first member of its active group. -/
theorem groupOf_head (t : Task) : ∃ rest, groupOf t = t.«at» :: rest := by
  unfold groupOf
  split
  · exact ⟨[], rfl⟩
  · exact ⟨_, rfl⟩

/-- Two tasks of one line read one step at each place. -/
theorem stepAt_congr {u t : Task} (h : u.line = t.line) (p : Int64) : stepAt u p = stepAt t p := by
  unfold stepAt
  rw [h]

theorem isStepPlace_congr {u t : Task} (h : u.line = t.line) (p : Int64) : isStepPlace u p = isStepPlace t p := by
  unfold isStepPlace
  rw [stepAt_congr h]

theorem groupAfterLoop_congr {u t : Task} (h : u.line = t.line) :
    ∀ (n : Nat) (p : Int64), groupAfterLoop u n p = groupAfterLoop t n p
  | 0, _ => rfl
  | n + 1, p => by
    simp only [groupAfterLoop, isStepPlace_congr h, stepAt_congr h, groupAfterLoop_congr h n]

/-- A task's active group reads only its line and its place. -/
theorem groupOf_congr {u t : Task} (hl : u.line = t.line) (ha : u.«at» = t.«at») : groupOf u = groupOf t := by
  unfold groupOf groupAfter
  rw [isStepPlace_congr hl, groupAfterLoop_congr hl, ha, hl]

theorem groupBackLoop_congr {u t : Task} (h : u.line = t.line) :
    ∀ (n : Nat) (p : Int64), groupBackLoop u n p = groupBackLoop t n p
  | 0, _ => rfl
  | n + 1, p => by
    simp only [groupBackLoop, isStepPlace_congr h, stepAt_congr h, groupBackLoop_congr h n]

theorem groupStart_congr {u t : Task} (hl : u.line = t.line) (ha : u.«at» = t.«at») :
    groupStart u = groupStart t := by
  unfold groupStart
  rw [groupBackLoop_congr hl, hl, ha]

theorem wholeGroupOf_congr {u t : Task} (hl : u.line = t.line) (ha : u.«at» = t.«at») :
    wholeGroupOf u = wholeGroupOf t := by
  unfold wholeGroupOf
  exact groupOf_congr hl (show groupStart u = groupStart t from groupStart_congr hl ha)

/-- Whether a task stands in a group reads only its line and its place. -/
theorem grouped_congr {u t : Task} (hl : u.line = t.line) (ha : u.«at» = t.«at») : grouped u = grouped t := by
  unfold grouped
  rw [wholeGroupOf_congr hl ha]

theorem groupBackLoop_alone {t : Task} (h : (stepAt t t.«at»).1.together = false) :
    ∀ n, groupBackLoop t n t.«at» = t.«at»
  | 0 => rfl
  | n + 1 => by simp [groupBackLoop, h]

theorem groupAfterLoop_alone {t : Task} (h : (stepAt t (t.«at» + 1)).1.together = false) :
    ∀ n, groupAfterLoop t n (t.«at» + 1) = []
  | 0 => rfl
  | n + 1 => by simp [groupAfterLoop, h]

/-- A task whose step is not joined to the one before it, and whose next step is not joined to it, stands in no
group. -/
theorem grouped_alone {t : Task} (h1 : (stepAt t t.«at»).1.together = false)
    (h2 : (stepAt t (t.«at» + 1)).1.together = false) : grouped t = false := by
  have hs : groupStart t = t.«at» := groupBackLoop_alone h1 _
  unfold grouped wholeGroupOf
  rw [hs, groupOf_congr (u := memberView t t.«at») (t := t) rfl rfl]
  unfold groupOf groupAfter
  rw [groupAfterLoop_alone h2]
  split <;> simp

/-! ### A member's group lies inside the group from any member before it -/

/-- A step place is a place of the line, between 1 and its length. -/
theorem isStepPlace_bounds {t : Task} {x : Int64} (hN : t.line.length < 2 ^ 62) (h : isStepPlace t x = true) :
    1 ≤ x.toInt ∧ x.toInt ≤ t.line.length := by
  have h2 := (isStepPlace_eq_true h).1
  unfold stepAt at h2
  split at h2
  · exact absurd h2 (by decide)
  · rename_i hc
    simp only [Bool.or_eq_true, decide_eq_true_eq, not_or, Int64.not_lt] at hc
    rw [Int64.le_iff_toInt_le, Int64.le_iff_toInt_le, Int64.toInt_ofNat_of_lt (by omega)] at hc
    have h1 : (1 : Int64).toInt = 1 := by decide
    rw [h1] at hc
    omega

theorem step_toInt_add_one {x : Int64} (h1 : 0 ≤ x.toInt) (h2 : x.toInt < 2 ^ 62) : (x + 1).toInt = x.toInt + 1 := by
  rw [Int64.toInt_add, Int64.toInt_one]
  simp only [Int.bmod]
  split <;> omega

/-- Past the line's length, more fuel finds nothing more: the loop of `groupAfter` from `x` turns at most
`length + 1 - x` times. -/
theorem groupAfterLoop_fuel_succ {t : Task} (hN : t.line.length < 2 ^ 62) :
    ∀ (n : Nat) (x : Int64), 1 ≤ x.toInt → (t.line.length : Int) + 1 - x.toInt ≤ n →
      groupAfterLoop t (n + 1) x = groupAfterLoop t n x
  | 0, x, h1, hb => by
    have hx : isStepPlace t x = false := by
      cases hs : isStepPlace t x
      · rfl
      · have := isStepPlace_bounds hN hs; omega
    simp [groupAfterLoop, hx]
  | n + 1, x, h1, hb => by
    unfold groupAfterLoop
    by_cases hc : (isStepPlace t x && (stepAt t x).1.together) = true
    · have hb' := isStepPlace_bounds hN ((Bool.and_eq_true _ _).mp hc).1
      have hx1 := step_toInt_add_one (x := x) (by omega) (by omega)
      rw [if_pos hc, if_pos hc, groupAfterLoop_fuel_succ hN n (x + 1) (by omega) (by omega)]
    · rw [if_neg hc, if_neg hc]

theorem groupAfterLoop_fuel_add {t : Task} (hN : t.line.length < 2 ^ 62) (n : Nat) (x : Int64)
    (h1 : 1 ≤ x.toInt) (hb : (t.line.length : Int) + 1 - x.toInt ≤ n) :
    ∀ k, groupAfterLoop t (n + k) x = groupAfterLoop t n x
  | 0 => rfl
  | k + 1 => by
    rw [← Nat.add_assoc, groupAfterLoop_fuel_succ hN (n + k) x h1 (by omega), groupAfterLoop_fuel_add hN n x h1 hb k]

/-- Two fuels above the bound find one chain. -/
theorem groupAfterLoop_fuel {t : Task} (hN : t.line.length < 2 ^ 62) {a b : Nat} {x : Int64} (h1 : 1 ≤ x.toInt)
    (ha : (t.line.length : Int) + 1 - x.toInt ≤ a) (hb : (t.line.length : Int) + 1 - x.toInt ≤ b) :
    groupAfterLoop t a x = groupAfterLoop t b x := by
  rcases Nat.le_total a b with h | h
  · obtain ⟨k, rfl⟩ := Nat.exists_eq_add_of_le h
    exact (groupAfterLoop_fuel_add hN a x h1 ha k).symm
  · obtain ⟨k, rfl⟩ := Nat.exists_eq_add_of_le h
    exact groupAfterLoop_fuel_add hN b x h1 hb k

/-- The chain after a member of a chain lies inside the chain. -/
theorem groupAfterLoop_suffix {t : Task} (hN : t.line.length < 2 ^ 62) :
    ∀ (n : Nat) (x y : Int64), 1 ≤ x.toInt → (t.line.length : Int) + 1 - x.toInt ≤ n →
      y ∈ groupAfterLoop t n x → ∀ z ∈ groupAfterLoop t t.line.length (y + 1), z ∈ groupAfterLoop t n x
  | 0, _, _, _, _, hy => by simp [groupAfterLoop] at hy
  | n + 1, x, y, h1, hb, hy => by
    have e : groupAfterLoop t (n + 1) x =
        if (isStepPlace t x && (stepAt t x).1.together) = true then x :: groupAfterLoop t n (x + 1) else [] := rfl
    rw [e] at hy ⊢
    by_cases hc : (isStepPlace t x && (stepAt t x).1.together) = true
    · rw [if_pos hc] at hy ⊢
      have hbx := isStepPlace_bounds hN ((Bool.and_eq_true _ _).mp hc).1
      have hx1 := step_toInt_add_one (x := x) (by omega) (by omega)
      have hb1 : (t.line.length : Int) + 1 - (x + 1).toInt ≤ n := by omega
      have hl1 : (t.line.length : Int) + 1 - (x + 1).toInt ≤ t.line.length := by omega
      have h11 : 1 ≤ (x + 1).toInt := by omega
      intro z hz
      rcases List.mem_cons.mp hy with hyx | hy
      · subst hyx
        rw [groupAfterLoop_fuel hN (a := t.line.length) (b := n) h11 hl1 hb1] at hz
        exact List.mem_cons_of_mem _ hz
      · exact List.mem_cons_of_mem _ (groupAfterLoop_suffix hN n (x + 1) y h11 hb1 hy z hz)
    · rw [if_neg hc] at hy
      simp at hy

/-- The active group from a member of the active group from `q` lies inside it: entering at `q` enters every member
from `q` on, and so every member from any of them on. -/
theorem groupOf_suffix {t : Task} {q p : Int64} (hN : t.line.length < 2 ^ 62) (hp : p ∈ groupOf { t with «at» := q }) :
    ∀ z ∈ groupOf { t with «at» := p }, z ∈ groupOf { t with «at» := q } := by
  have hq' : ∀ x, isStepPlace { t with «at» := q } x = isStepPlace t x := fun x =>
    isStepPlace_congr (u := { t with «at» := q }) (t := t) rfl x
  have hp' : ∀ x, isStepPlace { t with «at» := p } x = isStepPlace t x := fun x =>
    isStepPlace_congr (u := { t with «at» := p }) (t := t) rfl x
  have lq : groupAfter { t with «at» := q } q = groupAfterLoop t t.line.length (q + 1) := by
    unfold groupAfter; exact groupAfterLoop_congr (u := { t with «at» := q }) (t := t) rfl _ _
  have lp : groupAfter { t with «at» := p } p = groupAfterLoop t t.line.length (p + 1) := by
    unfold groupAfter; exact groupAfterLoop_congr (u := { t with «at» := p }) (t := t) rfl _ _
  intro z hz
  unfold groupOf at hp hz ⊢
  simp only [hq', hp', lq, lp] at hp hz ⊢
  by_cases hsq : isStepPlace t q = true
  · simp only [hsq, Bool.not_true, Bool.false_eq_true, ↓reduceIte, List.mem_cons] at hp ⊢
    have hbq := isStepPlace_bounds hN hsq
    have hq1 := step_toInt_add_one (x := q) (by omega) (by omega)
    rcases hp with rfl | hp
    · simpa [hsq] using hz
    · have hsp := mem_groupAfterLoop hp
      simp only [hsp, Bool.not_true, Bool.false_eq_true, ↓reduceIte, List.mem_cons] at hz
      rcases hz with rfl | hz
      · exact Or.inr hp
      · exact Or.inr (groupAfterLoop_suffix hN t.line.length (q + 1) p (by omega) (by omega) hp z hz)
  · have hsq' : isStepPlace t q = false := by simpa using hsq
    simp only [hsq', Bool.not_false, ↓reduceIte, List.mem_singleton] at hp ⊢
    subst hp
    simpa [hsq'] using hz

/-! ### Groups, with no bound on the line's length

`stepAt` reads a place against `Int64.ofNat t.line.length`, so a step place lies between 1 and that bound's integer,
which is at most the line's length (`ofNat_length_toInt_le`) whatever the length. The chains of `groupAfter` and
`groupStart` keep inside it, so the facts below hold of every line. -/

theorem ofNat_length_toInt_le (n : Nat) : (Int64.ofNat n).toInt ≤ n := by
  by_cases h : n < 2 ^ 63
  · have := Int64.toInt_ofNat_of_lt h
    omega
  · have := Int64.toInt_le (Int64.ofNat n)
    have hm : Int64.maxValue.toInt = 2 ^ 63 - 1 := by decide
    omega

/-- A step place is a place between 1 and the line's bound as `stepAt` reads it. -/
theorem isStepPlace_toInt {t : Task} {x : Int64} (h : isStepPlace t x = true) :
    1 ≤ x.toInt ∧ x.toInt ≤ (Int64.ofNat t.line.length).toInt := by
  have h2 := (isStepPlace_eq_true h).1
  unfold stepAt at h2
  split at h2
  · exact absurd h2 (by decide)
  · rename_i hc
    simp only [Bool.or_eq_true, decide_eq_true_eq, not_or, Int64.not_lt] at hc
    rw [Int64.le_iff_toInt_le, Int64.le_iff_toInt_le] at hc
    have h1 : (1 : Int64).toInt = 1 := by decide
    rw [h1] at hc
    exact ⟨by omega, by omega⟩

/-- One place on from `x` is one more, or `x` is the greatest `Int64` and the next place wraps to the least. -/
theorem toInt_add_one_cases (x : Int64) :
    (x + 1).toInt = x.toInt + 1 ∨ (x.toInt = 2 ^ 63 - 1 ∧ (x + 1).toInt = -2 ^ 63) := by
  rw [Int64.toInt_add, Int64.toInt_one]
  have h1 := Int64.toInt_le x
  have h2 := Int64.le_toInt x
  have hmax : Int64.maxValue.toInt = 2 ^ 63 - 1 := by decide
  have hmin : Int64.minValue.toInt = -2 ^ 63 := by decide
  by_cases hx : x.toInt = 2 ^ 63 - 1
  · right
    refine ⟨hx, ?_⟩
    rw [hx]
    decide
  · left
    simp only [Int.bmod]
    split <;> omega

/-- A place that is no step place starts no chain. -/
theorem groupAfterLoop_notStep {t : Task} {y : Int64} (h : isStepPlace t y = false) :
    ∀ n, groupAfterLoop t n y = []
  | 0 => rfl
  | n + 1 => by simp [groupAfterLoop, h]

/-- Where the place after `x` is a step place, it is one more than `x`. -/
theorem next_toInt {t : Task} {x : Int64} (h : isStepPlace t (x + 1) = true) : (x + 1).toInt = x.toInt + 1 := by
  rcases toInt_add_one_cases x with e | ⟨-, e⟩
  · exact e
  · have := (isStepPlace_toInt h).1
    omega

/-- A chain that holds a place starts at a step place. -/
theorem head_of_mem_groupAfterLoop {t : Task} : ∀ {n : Nat} {x y : Int64}, y ∈ groupAfterLoop t n x →
    isStepPlace t x = true
  | 0, _, _, h => by simp [groupAfterLoop] at h
  | n + 1, x, _, h => by
    unfold groupAfterLoop at h
    by_cases hc : (isStepPlace t x && (stepAt t x).1.together) = true
    · exact ((Bool.and_eq_true _ _).mp hc).1
    · rw [if_neg hc] at h
      simp at h

/-- Each place of a chain is at or after the place it starts at. -/
theorem le_of_mem_groupAfterLoop {t : Task} : ∀ {n : Nat} {x y : Int64}, y ∈ groupAfterLoop t n x →
    x.toInt ≤ y.toInt
  | 0, _, _, h => by simp [groupAfterLoop] at h
  | n + 1, x, y, h => by
    unfold groupAfterLoop at h
    by_cases hc : (isStepPlace t x && (stepAt t x).1.together) = true
    · rw [if_pos hc] at h
      rcases List.mem_cons.mp h with h | h
      · rw [h]
        exact Int.le_refl _
      · have hx1 := next_toInt (head_of_mem_groupAfterLoop h)
        have := le_of_mem_groupAfterLoop h
        omega
    · rw [if_neg hc] at h
      simp at h

/-- A chain that holds `x` holds the next place too, with one more turn, where that place is a step joined to the one
before it. -/
theorem groupAfterLoop_extend {t : Task} : ∀ (n : Nat) (y x : Int64), x ∈ groupAfterLoop t n y →
    (isStepPlace t (x + 1) && (stepAt t (x + 1)).1.together) = true → x + 1 ∈ groupAfterLoop t (n + 1) y
  | 0, _, _, h, _ => by simp [groupAfterLoop] at h
  | n + 1, y, x, h, hn => by
    have e : ∀ m, groupAfterLoop t (m + 1) y =
        if (isStepPlace t y && (stepAt t y).1.together) = true then y :: groupAfterLoop t m (y + 1) else [] :=
      fun _ => rfl
    rw [e] at h
    rw [e]
    by_cases hc : (isStepPlace t y && (stepAt t y).1.together) = true
    · rw [if_pos hc] at h
      rw [if_pos hc]
      rcases List.mem_cons.mp h with hxy | h
      · subst hxy
        apply List.mem_cons_of_mem
        simp [groupAfterLoop, hn]
      · exact List.mem_cons_of_mem _ (groupAfterLoop_extend n (y + 1) x h hn)
    · rw [if_neg hc] at h
      simp at h

/-- The loop of `groupStart` from `f` stops at `f`, or at a step place from which the loop of `groupAfter`, with the
same fuel, reaches `f`. -/
theorem groupBackLoop_reaches {t : Task} : ∀ (n : Nat) (f : Int64), groupBackLoop t n f = f ∨
    (isStepPlace t (groupBackLoop t n f) = true ∧ f ∈ groupAfterLoop t n (groupBackLoop t n f + 1))
  | 0, _ => Or.inl rfl
  | n + 1, f => by
    have e : groupBackLoop t (n + 1) f =
        if (f > 1 && isStepPlace t f && isStepPlace t (f - 1) && (stepAt t f).1.together) = true then
          groupBackLoop t n (f - 1) else f := rfl
    rw [e]
    by_cases hc : (f > 1 && isStepPlace t f && isStepPlace t (f - 1) && (stepAt t f).1.together) = true
    · rw [if_pos hc]
      simp only [Bool.and_eq_true] at hc
      obtain ⟨⟨⟨-, hsf⟩, hsf1⟩, htog⟩ := hc
      have hn : (isStepPlace t (f - 1 + 1) && (stepAt t (f - 1 + 1)).1.together) = true := by
        rw [Int64.sub_add_cancel]
        simp [hsf, htog]
      right
      rcases groupBackLoop_reaches n (f - 1) with he | ⟨hs, hm⟩
      · rw [he]
        refine ⟨hsf1, ?_⟩
        rw [Int64.sub_add_cancel]
        simp [groupAfterLoop, hsf, htog]
      · refine ⟨hs, ?_⟩
        have := groupAfterLoop_extend n _ (f - 1) hm hn
        rwa [Int64.sub_add_cancel] at this
    · rw [if_neg hc]
      exact Or.inl rfl

/-- Past the bound, more fuel finds nothing more, with no bound on the line. -/
theorem groupAfterLoop_fuel_succ' {t : Task} :
    ∀ (n : Nat) (x : Int64), 1 ≤ x.toInt → (Int64.ofNat t.line.length).toInt + 1 - x.toInt ≤ n →
      groupAfterLoop t (n + 1) x = groupAfterLoop t n x
  | 0, x, h1, hb => by
    have hx : isStepPlace t x = false := by
      cases hs : isStepPlace t x
      · rfl
      · have := isStepPlace_toInt hs
        omega
    simp [groupAfterLoop, hx]
  | n + 1, x, h1, hb => by
    unfold groupAfterLoop
    by_cases hc : (isStepPlace t x && (stepAt t x).1.together) = true
    · rw [if_pos hc, if_pos hc]
      cases hs : isStepPlace t (x + 1)
      · rw [groupAfterLoop_notStep hs, groupAfterLoop_notStep hs]
      · have hx1 := next_toInt hs
        rw [groupAfterLoop_fuel_succ' n (x + 1) (by omega) (by omega)]
    · rw [if_neg hc, if_neg hc]

theorem groupAfterLoop_fuel_add' {t : Task} (n : Nat) (x : Int64) (h1 : 1 ≤ x.toInt)
    (hb : (Int64.ofNat t.line.length).toInt + 1 - x.toInt ≤ n) :
    ∀ k, groupAfterLoop t (n + k) x = groupAfterLoop t n x
  | 0 => rfl
  | k + 1 => by
    rw [← Nat.add_assoc, groupAfterLoop_fuel_succ' (n + k) x h1 (by omega), groupAfterLoop_fuel_add' n x h1 hb k]

/-- Two fuels above the bound find one chain, with no bound on the line. -/
theorem groupAfterLoop_fuel' {t : Task} {a b : Nat} {x : Int64} (h1 : 1 ≤ x.toInt)
    (ha : (Int64.ofNat t.line.length).toInt + 1 - x.toInt ≤ a)
    (hb : (Int64.ofNat t.line.length).toInt + 1 - x.toInt ≤ b) :
    groupAfterLoop t a x = groupAfterLoop t b x := by
  rcases Nat.le_total a b with h | h
  · obtain ⟨k, rfl⟩ := Nat.exists_eq_add_of_le h
    exact (groupAfterLoop_fuel_add' a x h1 ha k).symm
  · obtain ⟨k, rfl⟩ := Nat.exists_eq_add_of_le h
    exact groupAfterLoop_fuel_add' b x h1 hb k

/-- The chain after a member of a chain lies inside the chain, with no bound on the line. -/
theorem groupAfterLoop_suffix' {t : Task} :
    ∀ (n : Nat) (x y : Int64), 1 ≤ x.toInt → (Int64.ofNat t.line.length).toInt + 1 - x.toInt ≤ n →
      y ∈ groupAfterLoop t n x → ∀ z ∈ groupAfterLoop t t.line.length (y + 1), z ∈ groupAfterLoop t n x
  | 0, _, _, _, _, hy => by simp [groupAfterLoop] at hy
  | n + 1, x, y, h1, hb, hy => by
    have e : groupAfterLoop t (n + 1) x =
        if (isStepPlace t x && (stepAt t x).1.together) = true then x :: groupAfterLoop t n (x + 1) else [] := rfl
    rw [e] at hy ⊢
    by_cases hc : (isStepPlace t x && (stepAt t x).1.together) = true
    · rw [if_pos hc] at hy ⊢
      have hbx := isStepPlace_toInt ((Bool.and_eq_true _ _).mp hc).1
      have hL := ofNat_length_toInt_le t.line.length
      intro z hz
      cases hs : isStepPlace t (x + 1)
      · rw [groupAfterLoop_notStep hs] at hy
        rcases List.mem_cons.mp hy with hyx | hy
        · rw [hyx, groupAfterLoop_notStep hs] at hz
          simp at hz
        · simp at hy
      · have hx1 := next_toInt hs
        have hb1 : (Int64.ofNat t.line.length).toInt + 1 - (x + 1).toInt ≤ n := by omega
        have hl1 : (Int64.ofNat t.line.length).toInt + 1 - (x + 1).toInt ≤ t.line.length := by omega
        have h11 : 1 ≤ (x + 1).toInt := by omega
        rcases List.mem_cons.mp hy with hyx | hy
        · rw [hyx, groupAfterLoop_fuel' (a := t.line.length) (b := n) h11 hl1 hb1] at hz
          exact List.mem_cons_of_mem _ hz
        · exact List.mem_cons_of_mem _ (groupAfterLoop_suffix' n (x + 1) y h11 hb1 hy z hz)
    · rw [if_neg hc] at hy
      simp at hy

/-- The active group from a member of the active group from `q` lies inside it, with no bound on the line. -/
theorem groupOf_suffix' {t : Task} {q p : Int64} (hp : p ∈ groupOf { t with «at» := q }) :
    ∀ z ∈ groupOf { t with «at» := p }, z ∈ groupOf { t with «at» := q } := by
  have hq' : ∀ x, isStepPlace { t with «at» := q } x = isStepPlace t x := fun x =>
    isStepPlace_congr (u := { t with «at» := q }) (t := t) rfl x
  have hp' : ∀ x, isStepPlace { t with «at» := p } x = isStepPlace t x := fun x =>
    isStepPlace_congr (u := { t with «at» := p }) (t := t) rfl x
  have lq : groupAfter { t with «at» := q } q = groupAfterLoop t t.line.length (q + 1) := by
    unfold groupAfter; exact groupAfterLoop_congr (u := { t with «at» := q }) (t := t) rfl _ _
  have lp : groupAfter { t with «at» := p } p = groupAfterLoop t t.line.length (p + 1) := by
    unfold groupAfter; exact groupAfterLoop_congr (u := { t with «at» := p }) (t := t) rfl _ _
  intro z hz
  unfold groupOf at hp hz ⊢
  simp only [hq', hp', lq, lp] at hp hz ⊢
  by_cases hsq : isStepPlace t q = true
  · simp only [hsq, Bool.not_true, Bool.false_eq_true, ↓reduceIte, List.mem_cons] at hp ⊢
    have hbq := isStepPlace_toInt hsq
    have hL := ofNat_length_toInt_le t.line.length
    rcases hp with rfl | hp
    · simpa [hsq] using hz
    · have hsp := mem_groupAfterLoop hp
      simp only [hsp, Bool.not_true, Bool.false_eq_true, ↓reduceIte, List.mem_cons] at hz
      have hq1 := next_toInt (head_of_mem_groupAfterLoop hp)
      rcases hz with rfl | hz
      · exact Or.inr hp
      · exact Or.inr (groupAfterLoop_suffix' t.line.length (q + 1) p (by omega) (by omega) hp z hz)
  · have hsq' : isStepPlace t q = false := by simpa using hsq
    simp only [hsq', Bool.not_false, ↓reduceIte, List.mem_singleton] at hp ⊢
    subst hp
    simpa [hsq'] using hz

/-- A task's place is a member of its whole group (Go's `wholeGroupOf` from `groupStart`). -/
theorem at_mem_wholeGroupOf (t : Task) : t.«at» ∈ wholeGroupOf t := by
  have hb := groupBackLoop_reaches (t := t) t.line.length t.«at»
  unfold wholeGroupOf memberView groupStart
  generalize groupBackLoop t t.line.length t.«at» = b at hb ⊢
  have hq' : ∀ x, isStepPlace { t with «at» := b } x = isStepPlace t x := fun x =>
    isStepPlace_congr (u := { t with «at» := b }) (t := t) rfl x
  have lq : groupAfter { t with «at» := b } b = groupAfterLoop t t.line.length (b + 1) := by
    unfold groupAfter; exact groupAfterLoop_congr (u := { t with «at» := b }) (t := t) rfl _ _
  unfold groupOf
  simp only [hq', lq]
  rcases hb with hb | ⟨hs, hm⟩
  · rw [hb]
    split <;> simp
  · simp only [hs, Bool.not_true, Bool.false_eq_true, ↓reduceIte, List.mem_cons]
    exact Or.inr hm

/-- Each member of a task's active group is a member of its whole group. -/
theorem mem_wholeGroupOf_of_mem_groupOf {t : Task} {p : Int64} (h : p ∈ groupOf t) : p ∈ wholeGroupOf t := by
  have ht := at_mem_wholeGroupOf t
  unfold wholeGroupOf memberView at ht ⊢
  exact groupOf_suffix' (q := groupStart t) (p := t.«at») ht p h

/-- Each member of a task's active group stands at or after the task's place. -/
theorem at_toInt_le_of_mem_groupOf {t : Task} {p : Int64} (h : p ∈ groupOf t) : t.«at».toInt ≤ p.toInt := by
  unfold groupOf groupAfter at h
  by_cases hs : isStepPlace t t.«at» = true
  · simp only [hs, Bool.not_true, Bool.false_eq_true, ↓reduceIte, List.mem_cons] at h
    rcases h with h | h
    · rw [h]
      exact Int.le_refl _
    · have hx1 := next_toInt (head_of_mem_groupAfterLoop h)
      have := le_of_mem_groupAfterLoop h
      omega
  · have hs' : isStepPlace t t.«at» = false := by simpa using hs
    simp only [hs', Bool.not_false, ↓reduceIte, List.mem_singleton] at h
    rw [h]
    exact Int.le_refl _

theorem at_le_of_mem_groupOf {t : Task} {p : Int64} (h : p ∈ groupOf t) : t.«at» ≤ p :=
  Int64.le_iff_toInt_le.mpr (at_toInt_le_of_mem_groupOf h)

/-- A chain's places strictly increase. -/
theorem groupAfterLoop_pairwise {t : Task} : ∀ (n : Nat) (x : Int64),
    (groupAfterLoop t n x).Pairwise (fun a b => a.toInt < b.toInt)
  | 0, _ => by simp [groupAfterLoop]
  | n + 1, x => by
    unfold groupAfterLoop
    split
    · refine List.Pairwise.cons (fun y hy => ?_) (groupAfterLoop_pairwise n (x + 1))
      have hx1 := next_toInt (head_of_mem_groupAfterLoop hy)
      have := le_of_mem_groupAfterLoop hy
      omega
    · exact List.Pairwise.nil

/-- A task's active group lists its places in strictly increasing order. -/
theorem groupOf_pairwise (t : Task) : (groupOf t).Pairwise (fun a b => a.toInt < b.toInt) := by
  unfold groupOf groupAfter
  split
  · exact List.pairwise_singleton _ _
  · refine List.Pairwise.cons (fun y hy => ?_) (groupAfterLoop_pairwise _ _)
    have hx1 := next_toInt (head_of_mem_groupAfterLoop hy)
    have := le_of_mem_groupAfterLoop hy
    omega

/-- No place is twice in a task's active group, with no bound on the line. -/
theorem groupOf_nodup (t : Task) : (groupOf t).Nodup :=
  (groupOf_pairwise t).imp fun h e => by
    rw [e] at h
    exact Int.lt_irrefl _ h

def standing (t : Task) : Phase :=
  if t.state == TaskRunning || t.state == TaskPassed then
    let (step, ok) := stepAt t t.«at»
    if ok then step.phase else Admitted
  else if t.state == TaskHeldForChildren || t.state == TaskHeld then Held
  else if t.state == TaskAwaitingChildren then AwaitingChildren
  else if t.state == TaskVerifying then Verifying
  else Done

def stoodAt (t : Task) : Phase :=
  let (step, ok) := stepAt t t.«at»
  if ok && t.state == TaskHeldForChildren then step.phase else standing t

def workingRoles (tasks : List Task) (p : Phase) : List String := Id.run do
  let mut roles : List String := []
  for u in tasks do
    let (step, ok) := stepAt u u.«at»
    if ok && (u.state == TaskRunning || u.state == TaskHeldForChildren) && step.phase == p then
      roles := roles ++ [step.role]
  return roles

def rolePlace (t : Task) (role : String) : Int64 := Id.run do
  let (step, ok) := stepAt t t.«at»
  if ok && step.role == role then
    return t.«at»
  let mut p : Int64 := 1
  for step in t.line do
    if step.role == role then
      return p
    p := p + 1
  return 0

def stepOfRole (t : Task) (role : String) : Int64 := Id.run do
  let mut p : Int64 := 1
  for step in t.line do
    if step.role == role && isStepPlace t p then
      return p
    p := p + 1
  return 0

def stepCount (t : Task) : Int64 := Id.run do
  let mut n : Int64 := 0
  let mut p : Int64 := 1
  for _ in t.line do
    if isStepPlace t p then
      n := n + 1
    p := p + 1
  return n

def returnTarget (t : Task) : Int64 := Id.run do
  let mut p : Int64 := 1
  for step in t.line do
    if !(p < t.«at») then
      break
    if step.implements && isStepPlace t p then
      return p
    p := p + 1
  return 0

/-- Go's `returnRefusal`: why a fail that names step `n` to return to from `site` is refused, "" where it may. Each
step is named as the engine's `returnStep` names it: by its plan's word (`stepWord`), and in the list of the task's
steps as its plan writes it, with its key (`stepListWord`, `plan.Words`). -/
def returnRefusal (issue : String) (t : Task) (site : Int64) (reported : Phase) (n : Int64) : String := Id.run do
  if t.id == "" then
    return returnNoPlanWords n issue
  if site == 0 then
    let mut words : List String := []
    let mut p : Int64 := 1
    for step in t.line do
      if isStepPlace t p then
        words := words ++ [stepListWord step]
      p := p + 1
    return returnNoStepWords n t.id issue reported (" ".intercalate words)
  let mut sent := s!"step {site} ({stepWord (stepAt t site).1})"
  if (stepAt t site).1.phase == Retro then
    sent := "retro"
  else if (stepAt t site).1.phase == Merging then
    sent := "merge"
  let steps := stepCount t
  if n > steps then
    return returnPastWords n t.id issue steps sent
  else if n >= site then
    return returnNotBeforeWords n (stepWord (stepAt t n).1) t.id issue sent
  return ""

/-! ## The phase a report is of -/

def ranUnreported (row : Row) (entry : Run) (claim : String) : Bool :=
  claim != "" && row.completed == 0 && entry.given && !entry.beforeWait

def leftItsPhase (s : State) (t : Task) (row : Row) (entry : Run) (r : Report) : Bool := Id.run do
  let «at» := stoodAt t
  if r.role == Merger && «at» == Verifying && s.mergerOwed then
    return ranUnreported row entry r.claim
  if «at» == Admitted then
    return false
  let works := workingRoles s.tasks «at»
  if works.length == 0 || works.contains r.role then
    return false
  return ranUnreported row entry r.claim

def reportedRun (s : State) (r : Report) : Run × Bool := Id.run do
  if r.claim == "" then
    return (default, false)
  let mut found : Option Run := none
  for run in s.runs do
    if run.claim == r.claim && run.role == r.role && run.entry == r.entry && r.entry > 0 then
      found := some run
      break
  if found.isNone then
    for run in s.runs do
      if run.claim == r.claim && found.all (fun f => run.entry > f.entry) then
        found := some run
  match found with
  | none => return (default, false)
  | some run => return (run, true)

/-- Rule 9a reads the place of the task view that will take the report. For a joined report that is the selected
member's view (`memberStart`), so another member's run cannot serve in its place. -/
def activePlace (t : Task) (task : String) (place : Int64) : Bool :=
  task == t.id && decide (1 ≤ place) && place == t.«at»

def reportedPhase (s : State) (r : Report) (stands : Phase) : Phase := Id.run do
  let (found, ok) := reportedRun s r
  if !ok then
    return stands
  if found.phase != "" then
    return found.phase
  let (ti, ok) := taskIndex s.tasks found.task
  if ok then
    let (step, ok) := stepAt (s.tasks.getD ti default) found.place
    if ok then
      return step.phase
  return stands

def scopeTask (s : State) (r : Report) : String := Id.run do
  if s.tasks.length == 1 && (s.tasks.getD 0 default).id == "" then
    return ""
  if r.task != "" then
    return r.task
  if r.claim == "" then
    for t in s.tasks do
      let (step, ok) := stepAt t t.«at»
      if ok && t.state == TaskRunning && step.role == r.role then
        return t.id
    return ""
  let mut latest : Option Run := none
  for run in s.runs do
    if run.claim == r.claim && latest.all (fun l => run.entry > l.entry) then
      latest := some run
  if let some run := latest then
    return run.task
  for t in s.tasks do
    let (step, ok) := stepAt t t.«at»
    if ok && (t.state == TaskHeld || t.state == TaskHeldForChildren) && step.role == r.role then
      return t.id
  if r.ownClaim then
    for t in s.tasks do
      if t.line.any (fun step => step.phase == Merging) then
        return t.id
  return ""

def subjectOf (issue task : String) (place : Int64) (role : String) (entry : Int64) : String :=
  s!"{issue}/{task}/{place}/{role}/{entry}"

/-! ## One step under way -/

/-- Go's `groupTake`: what a member's report came to under the report's group: whether it reported at all (a pass or
a fail, which `moveOn` and `returnWork` take in place of moving), whether it failed, the step it named to return to and
its reason, and whether the report reached a settle of the attestations (`settle`), which the report owes once the
group took it (`afterMemberReport`), so no settle runs while a group is set. -/
structure GroupTake where
  place : Int64
  reported : Bool := false
  failed : Bool := false
  returnTo : Int64 := 0
  reason : String := ""
  settle : Bool := false
  deriving DecidableEq, Repr, Inhabited

/-- Go's `stepping`: the state the step writes, the effects it emitted in emission order, and the
time of its event; `group`, the report of a member of a group under way, whose moves the group takes in place of
making; `carry`, the report of each member of a group the move under way carries (`Owe.groupReports`). -/
structure Stepping where
  s : State
  effects : List Effect
  «at» : Core.Time
  group : Option GroupTake := none
  carry : List GroupReport := []

/-- What a step returns of a stepping: its state and its effects. -/
def Stepping.out (st : Stepping) : State × List Effect := (st.s, st.effects)

def emit (st : Stepping) (e : Effect) : Core.EffectID × Stepping :=
  let st := { st with s.lastEffect := st.s.lastEffect + 1 }
  let e := { e with id := st.s.lastEffect }
  (e.id, { st with effects := st.effects ++ [e] })

/-- Go's `forgetRunningAgent`: every agent `task` holds is forgotten, the members of a group among them. -/
def forgetRunningAgent (st : Stepping) (task : String) : Stepping :=
  if !st.s.runningAgentsKnown then st
  else if st.s.runningAgents.any (fun a => a.task == task) then
    { st with s.runningAgents := st.s.runningAgents.filter fun a => a.task != task }
  else st

def refuse (st : Stepping) (status : Int64) (code words : String) (unspent : Bool := false) :
    State × List Effect :=
  let (_, st) := emit st { (default : Effect) with kind := EffectRefuse, refuse := { status, code, words, unspent } }
  (st.s, st.effects)

def spend (st : Stepping) (r : Report) : Stepping :=
  { st with s.applied := putApplied st.s.applied { key := r.key, report := r.body } }

def refuseSpent (st : Stepping) (r : Report) (code words : String) : State × List Effect :=
  refuse (spend st r) 409 code words

def owe (st : Stepping) (kind : EffectKind) (o : Owe) : Stepping :=
  let (id, st) := emit st { (default : Effect) with kind, owe := o }
  let (_, st) := emit st { (default : Effect) with
    kind := EffectOpen
    «open» := { kind := ObligationStep, subject := subjectOf st.s.issue o.task o.place o.role o.entry,
                episode := id, owner := st.s.owner, workLimit := Core.DeliverBound, «until» := 0 } }
  { st with s.owed := st.s.owed ++ [{ effect := id, claim := o.claim, task := o.task, place := o.place,
                                      role := o.role, entry := o.entry }] }

def closeOwed (st : Stepping) («match» : Owed → Bool) (outcome : Core.Outcome) : Stepping := Id.run do
  let mut st := st
  let mut kept : List Owed := []
  for o in st.s.owed do
    if !«match» o then
      kept := kept ++ [o]
      continue
    st := (emit st { (default : Effect) with
      kind := EffectClose
      close := { kind := ObligationStep, subject := subjectOf st.s.issue o.task o.place o.role o.entry,
                 episode := o.effect, outcome } }).2
  if kept.length != st.s.owed.length then
    st := { st with s.owed := kept }
  return st

def mootOwed (st : Stepping) («match» : Owed → Bool) («by» : Core.Withdrawal) : Stepping := Id.run do
  let mut st := st
  let mut kept : List Owed := []
  for o in st.s.owed do
    if !«match» o then
      kept := kept ++ [o]
      continue
    st := (emit st { (default : Effect) with
      kind := EffectMoot
      moot := { kind := ObligationStep, subject := subjectOf st.s.issue o.task o.place o.role o.entry,
                episode := o.effect, by_ := «by» } }).2
  if kept.length != st.s.owed.length then
    st := { st with s.owed := kept }
  return st

/-- What the task `t` leaves when it moves to `dest`: to another place than its own, each start still owed to it at its
place is mooted, no longer wanted; to its own place, nothing (LEGION's decision of 2026-12-19 04:37:14Z, #10082 design
row 3: no obligation outlives its task's standing). Go writes it inline at `returnWork` and `returnInput`; `moveOn`
always leaves, and moots unconditionally. -/
def leftFrom (st : Stepping) (t : Task) (dest : Int64) : Stepping :=
  if dest != t.«at» then mootOwed st (fun o => o.task == t.id && o.place == t.«at») Core.NoLongerWanted else st

def tellEnded (st : Stepping) (ended : Notice) : Stepping :=
  if ended.kind != "" then (emit st { (default : Effect) with kind := EffectNotice, notice := ended }).2
  else st

def endingOf (s : State) (t : Task) (stands : Phase) (row : Row) (entry : Run) : Notice × StepRecord := Id.run do
  let (ending, _) := stepAt t t.«at»
  let ended : Notice := { (default : Notice) with
    to := s.owner, kind := NoticePhaseFinished, task := t.id, place := t.«at», role := ending.role, phase := stands,
    summary := row.summary, verdict := row.verdict }
  let mut endCommit := row.commit
  if stands == Reviewing && row.decision.state != "" then
    endCommit := row.decision.head
  return (ended, { (default : StepRecord) with
    task := t.id, place := t.«at», role := ending.role, claim := row.claim, entry := entry.entry, record := row.record,
    commit := endCommit })

namespace HandGroup

/-- A line that holds a step place has a step. -/
theorem length_succ_of_stepPlace {t : Task} {x : Int64} (h : isStepPlace t x = true) :
    ∃ m, t.line.length = m + 1 := by
  have hb := isStepPlace_toInt h
  have hL := ofNat_length_toInt_le t.line.length
  cases hlen : t.line.length with
  | zero => rw [hlen] at hL hb; omega
  | succ m => exact ⟨m, rfl⟩

/-- Each place of the chain of `groupAfterLoop` from `x`, where the place before `x` is a step place, is a step place
joined to the place before it, which is a step place too. -/
theorem groupAfterLoop_prev {t : Task} : ∀ {n : Nat} {x y : Int64}, isStepPlace t (x - 1) = true →
    y ∈ groupAfterLoop t n x →
    isStepPlace t (y - 1) = true ∧ isStepPlace t y = true ∧ (stepAt t y).1.together = true
  | 0, _, _, _, h => by simp [groupAfterLoop] at h
  | n + 1, x, y, hx, h => by
    unfold groupAfterLoop at h
    by_cases hc : (isStepPlace t x && (stepAt t x).1.together) = true
    · rw [if_pos hc] at h
      have hc' := (Bool.and_eq_true _ _).mp hc
      rcases List.mem_cons.mp h with h | h
      · subst h
        exact ⟨hx, hc'.1, hc'.2⟩
      · exact groupAfterLoop_prev (by rw [Int64.add_sub_cancel]; exact hc'.1) h
    · rw [if_neg hc] at h
      simp at h

/-- A chain that holds a place starts at a step joined to the one before it. -/
theorem head_together_of_mem_groupAfterLoop {t : Task} : ∀ {n : Nat} {x y : Int64}, y ∈ groupAfterLoop t n x →
    (stepAt t x).1.together = true
  | 0, _, _, h => by simp [groupAfterLoop] at h
  | n + 1, x, _, h => by
    unfold groupAfterLoop at h
    by_cases hc : (isStepPlace t x && (stepAt t x).1.together) = true
    · exact ((Bool.and_eq_true _ _).mp hc).2
    · rw [if_neg hc] at h
      simp at h

/-- A task at a step place whose next place is a step joined to it has an active group of two members at least. -/
theorem groupOf_two {v : Task} (hs : isStepPlace v v.«at» = true) (hn : isStepPlace v (v.«at» + 1) = true)
    (ht : (stepAt v (v.«at» + 1)).1.together = true) : 1 < (groupOf v).length := by
  obtain ⟨m, hm⟩ := length_succ_of_stepPlace hn
  have hl : groupAfterLoop v (m + 1) (v.«at» + 1) = (v.«at» + 1) :: groupAfterLoop v m (v.«at» + 1 + 1) := by
    show (if (isStepPlace v (v.«at» + 1) && (stepAt v (v.«at» + 1)).1.together) = true then
      (v.«at» + 1) :: groupAfterLoop v m (v.«at» + 1 + 1) else []) = _
    rw [hn, ht]
    rfl
  unfold groupOf groupAfter
  rw [hm, hl]
  simp only [hs, Bool.not_true, Bool.false_eq_true, ↓reduceIte, List.length_cons]
  omega

/-- Each member of a group, read at its own place, stands in a group (`grouped`): a member's entry withdraws its own
held starts alone (`enterReady`'s `mootAgentMember`), and leaves the other members'. -/
theorem grouped_member {t : Task} (hs : isStepPlace t t.«at» = true) (hg : grouped t = true) {q : Int64}
    (hq : q ∈ groupOf t) : grouped (memberView t q) = true := by
  show grouped { t with «at» := q } = true
  unfold groupOf at hq
  simp only [hs, Bool.not_true, Bool.false_eq_true, ↓reduceIte, List.mem_cons] at hq
  rcases hq with hq | hq
  · subst hq
    rw [grouped_congr (u := { t with «at» := t.«at» }) (t := t) rfl rfl]
    exact hg
  · unfold groupAfter at hq
    obtain ⟨hq1, hq2, hq3⟩ := groupAfterLoop_prev (by rw [Int64.add_sub_cancel]; exact hs) hq
    have hb1 := isStepPlace_toInt hq1
    have hnext : q.toInt = (q - 1).toInt + 1 := by
      have h := next_toInt (t := t) (x := q - 1) (by rw [Int64.sub_add_cancel]; exact hq2)
      rwa [Int64.sub_add_cancel] at h
    obtain ⟨m, hm⟩ := length_succ_of_stepPlace hq2
    have hc : (q > 1 && isStepPlace t q && isStepPlace t (q - 1) && (stepAt t q).1.together) = true := by
      simp only [Bool.and_eq_true, decide_eq_true_eq, hq1, hq2, hq3, eq_self_iff_true, and_true, gt_iff_lt]
      rw [Int64.lt_iff_toInt_lt, Int64.toInt_one]
      omega
    have hstep : groupBackLoop t (m + 1) q = groupBackLoop t m (q - 1) := by
      show (if (q > 1 && isStepPlace t q && isStepPlace t (q - 1) && (stepAt t q).1.together) = true then
        groupBackLoop t m (q - 1) else q) = _
      rw [if_pos hc]
    have hw : wholeGroupOf { t with «at» := q } = groupOf { t with «at» := groupBackLoop t m (q - 1) } := by
      unfold wholeGroupOf groupStart memberView
      refine groupOf_congr rfl ?_
      show groupBackLoop { t with «at» := q } t.line.length q = groupBackLoop t m (q - 1)
      rw [groupBackLoop_congr (u := { t with «at» := q }) (t := t) rfl, hm, hstep]
    unfold grouped
    rw [hw]
    simp only [decide_eq_true_eq, gt_iff_lt]
    generalize hgd : groupBackLoop t m (q - 1) = g
    rcases groupBackLoop_reaches (t := t) m (q - 1) with he | ⟨hgs, hgm⟩
    · rw [he] at hgd
      subst hgd
      refine groupOf_two ?_ ?_ ?_
      · show isStepPlace { t with «at» := q - 1 } (q - 1) = true
        rw [isStepPlace_congr (u := { t with «at» := q - 1 }) (t := t) rfl]
        exact hq1
      · show isStepPlace { t with «at» := q - 1 } (q - 1 + 1) = true
        rw [isStepPlace_congr (u := { t with «at» := q - 1 }) (t := t) rfl, Int64.sub_add_cancel]
        exact hq2
      · show (stepAt { t with «at» := q - 1 } (q - 1 + 1)).1.together = true
        rw [stepAt_congr (u := { t with «at» := q - 1 }) (t := t) rfl, Int64.sub_add_cancel]
        exact hq3
    · rw [hgd] at hgs hgm
      refine groupOf_two ?_ ?_ ?_
      · show isStepPlace { t with «at» := g } g = true
        rw [isStepPlace_congr (u := { t with «at» := g }) (t := t) rfl]
        exact hgs
      · show isStepPlace { t with «at» := g } (g + 1) = true
        rw [isStepPlace_congr (u := { t with «at» := g }) (t := t) rfl]
        exact head_of_mem_groupAfterLoop hgm
      · show (stepAt { t with «at» := g } (g + 1)).1.together = true
        rw [stepAt_congr (u := { t with «at» := g }) (t := t) rfl]
        exact head_together_of_mem_groupAfterLoop hgm

/-- info: 'Workflow.HandGroup.grouped_member' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms grouped_member

end HandGroup

/-- The notice and the run's end a move from the step `stands` names: `endingOf`'s, with no phase-finished notice from
the owner's acceptance, a sign-off: the move passes none (`default`), as the sign-off pass does (the engine's
`noticeFor` tells none of a sign-off, `workflow/engine.go:4802-4803`; LEGION, 2026-12-16 10:26Z). -/
def moveEnding (s : State) (t : Task) (stands : Phase) (row : Row) (entry : Run) : Notice × StepRecord :=
  (if stands == Accepting then default else (endingOf s t stands row entry).1, (endingOf s t stands row entry).2)

end Workflow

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

/-- Go's `putTaken`: `taken` in `reports`, in place order, in place of any report of its place. -/
def putTaken (reports : List TakenReport) (taken : TakenReport) : List TakenReport :=
  put reports taken fun x y => compare x.place y.place

/-- Go's `tookReport`: `t`'s group took the report of its member at `place`. -/
def tookReport (t : Task) (place : Int64) : Bool :=
  t.groupTaken.any (·.place == place)

/-- Go's `takenReturnTo`: the step the report `t`'s group took of its member at `place` named to return to, 0 for
none. -/
def takenReturnTo (t : Task) (place : Int64) : Int64 :=
  ((t.groupTaken.find? (·.place == place)).map (·.returnTo)).getD 0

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

/-- Go's `groupMember`: the place of the active member of `t`'s group whose step `role` works, 0 for none. -/
def groupMember (t : Task) (role : String) : Int64 :=
  ((groupOf t).find? fun p => (stepAt t p).1.role == role).getD 0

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

def returnRefusal (issue : String) (t : Task) (site : Int64) (reported : Phase) (n : Int64) : String := Id.run do
  if t.id == "" then
    return returnNoPlanWords n issue
  if site == 0 then
    let mut roles : List String := []
    let mut p : Int64 := 1
    for step in t.line do
      if isStepPlace t p then
        roles := roles ++ [step.role]
      p := p + 1
    return returnNoStepWords n t.id issue reported (" ".intercalate roles)
  let mut sent := s!"step {site} ({(stepAt t site).1.role})"
  if (stepAt t site).1.phase == Retro then
    sent := "retro"
  else if (stepAt t site).1.phase == Merging then
    sent := "merge"
  let steps := stepCount t
  if n > steps then
    return returnPastWords n t.id issue steps sent
  else if n >= site then
    return returnNotBeforeWords n (stepAt t n).1.role t.id issue sent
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

def refuse (st : Stepping) (status : Int64) (code words : String) : State × List Effect :=
  let (_, st) := emit st { (default : Effect) with kind := EffectRefuse, refuse := { status, code, words } }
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

end Workflow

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

/-- The consecutive joined steps after a group's first place, in place order. -/
def groupAfter (place : Int64) : List LineStep → List Int64
  | [] => []
  | step :: rest =>
    if step.together then
      (place + 1) :: groupAfter (place + 1) rest
    else []

/-- The group beginning at the task's standing place. A later step is joined to its predecessor. -/
def groupOf (t : Task) : List Int64 :=
  t.«at» :: groupAfter t.«at» (t.line.drop t.«at».toNatClampNeg)

theorem groupAfter_no_joins (place : Int64) (steps : List LineStep)
    (h : ∀ s ∈ steps, s.together = false) : groupAfter place steps = [] := by
  cases steps with
  | nil => rfl
  | cons s rest =>
    have hs : s.together = false := h s (by simp)
    simp [groupAfter, hs]

theorem groupOf_no_joins (t : Task) (h : ∀ s ∈ t.line, s.together = false) :
    groupOf t = [t.«at»] := by
  have hd : ∀ s ∈ t.line.drop t.«at».toNatClampNeg, s.together = false := by
    intro s hs
    exact h s (List.mem_of_mem_drop hs)
  simp [groupOf, groupAfter_no_joins _ _ hd]

/-- The original group's first place, including members before an active suffix. -/
def groupBefore (place : Int64) : List LineStep → Int64
  | [] => place
  | step :: rest =>
    if place > 1 && step.together then groupBefore (place - 1) rest else place

def groupStart (t : Task) : Int64 :=
  groupBefore t.«at» (t.line.take t.«at».toNatClampNeg).reverse

def wholeGroupOf (t : Task) : List Int64 :=
  let first := groupStart t
  first :: groupAfter first (t.line.drop first.toNatClampNeg)

theorem groupBefore_no_joins (place : Int64) (steps : List LineStep)
    (h : ∀ s ∈ steps, s.together = false) : groupBefore place steps = place := by
  cases steps with
  | nil => rfl
  | cons s rest =>
    have hs : s.together = false := h s (by simp)
    simp [groupBefore, hs]

theorem wholeGroupOf_no_joins (t : Task) (h : ∀ s ∈ t.line, s.together = false) :
    wholeGroupOf t = [t.«at»] := by
  have hb : ∀ s ∈ (t.line.take t.«at».toNatClampNeg).reverse, s.together = false := by
    intro s hs
    exact h s (List.mem_of_mem_take (List.mem_reverse.mp hs))
  have hs : groupStart t = t.«at» := groupBefore_no_joins _ _ hb
  have hd : ∀ s ∈ t.line.drop t.«at».toNatClampNeg, s.together = false := by
    intro s hm
    exact h s (List.mem_of_mem_drop hm)
  simp [wholeGroupOf, hs, groupAfter_no_joins _ _ hd]

/-- The group's decision keeps each member's report, in step order. -/
inductive GroupDecision where
  | waiting
  | rerun (places : List Int64)
  | passed (reports : List GroupReport)
  | returned (place : Int64) (reports : List GroupReport) (reviewChanges : Bool)
  deriving DecidableEq, Repr, Inhabited

def groupReportsOf (members : List Int64) (reports : List GroupReport) : List GroupReport :=
  members.filterMap fun place => reports.find? fun report => report.place == place

def groupFailed (report : GroupReport) : Bool :=
  report.verdict == VerdictFail || report.verdict == DecisionChangesRequested

/-- Members whose retained report is absent, stale or a failure. -/
def groupUnready (members : List Int64) (head : String) (reports : List GroupReport) : List Int64 :=
  members.filter fun place =>
    match reports.find? (fun report => report.place == place) with
    | none => true
    | some report => report.head != head || groupFailed report

def groupReturnTarget (fallback : Int64 → Int64) (reports : List GroupReport) : Int64 :=
  reports.foldl (fun earliest report =>
    if groupFailed report then
      let target := if report.returnTo > 0 then report.returnTo else fallback report.place
      if earliest == 0 || target < earliest then target else earliest
    else earliest) 0

/-- Decide a suffix only after its reports agree. Advancing additionally checks the whole original group. -/
def decideGroup (whole active : List Int64) (head : String) (fallback : Int64 → Int64)
    (reports : List GroupReport) : GroupDecision :=
  let found := groupReportsOf active reports
  if head == "" || whole.isEmpty || active.isEmpty ||
      !(active.all fun place => whole.contains place) || found.length != active.length then .waiting
  else
    let stale := found.filter fun report => report.head != head
    if !stale.isEmpty then .rerun (stale.map (·.place))
    else if found.any groupFailed then
      .returned (groupReturnTarget fallback found) found
        (found.any fun report => report.verdict == DecisionChangesRequested)
    else
      let unfinished := groupUnready whole head reports
      if !unfinished.isEmpty then .rerun unfinished
      else .passed (groupReportsOf whole reports)

theorem decideGroup_waits_for_every_report (whole active : List Int64) (head : String) (fallback : Int64 → Int64)
    (reports : List GroupReport) (h : (groupReportsOf active reports).length ≠ active.length) :
    decideGroup whole active head fallback reports = .waiting := by
  simp [decideGroup, h]

theorem decideGroup_returned_has_all_active (whole active : List Int64) (head : String) (fallback : Int64 → Int64) (target : Int64)
    (reports kept : List GroupReport) (reviewChanges : Bool)
    (h : decideGroup whole active head fallback reports = .returned target kept reviewChanges) :
    (groupReportsOf active reports).length = active.length := by
  apply Classical.byContradiction
  intro hn
  have hw := decideGroup_waits_for_every_report whole active head fallback reports hn
  rw [hw] at h
  contradiction

theorem decideGroup_returned_keeps_reports (whole active : List Int64) (head : String) (fallback : Int64 → Int64) (target : Int64)
    (reports kept : List GroupReport) (reviewChanges : Bool)
    (h : decideGroup whole active head fallback reports = .returned target kept reviewChanges) :
    kept = groupReportsOf active reports ∧ target = groupReturnTarget fallback kept ∧
      reviewChanges = (kept.any fun report => report.verdict == DecisionChangesRequested) := by
  simp only [decideGroup] at h
  repeat' split at h <;> simp_all
  rcases h with ⟨ht, hk, hr⟩
  subst kept
  exact ⟨ht.symm, hr.symm⟩

theorem decideGroup_returned_at_one_head (whole active : List Int64) (head : String) (fallback : Int64 → Int64)
    (target : Int64) (reports kept : List GroupReport) (reviewChanges : Bool)
    (h : decideGroup whole active head fallback reports = .returned target kept reviewChanges) :
    ∀ report ∈ kept, report.head = head := by
  simp only [decideGroup] at h
  repeat' split at h <;> simp_all

theorem decideGroup_passed_requires_whole (whole active : List Int64) (head : String) (fallback : Int64 → Int64)
    (reports kept : List GroupReport) (h : decideGroup whole active head fallback reports = .passed kept) :
    (groupUnready whole head reports).isEmpty = true := by
  simp only [decideGroup] at h
  repeat' split at h <;> simp_all

theorem groupUnready_empty_has_passes (members : List Int64) (head : String) (reports : List GroupReport)
    (h : (groupUnready members head reports).isEmpty = true) :
    ∀ place ∈ members, ∃ report ∈ reports, report.place = place ∧ report.head = head ∧ groupFailed report = false := by
  have hz : groupUnready members head reports = [] := by simpa using h
  intro place hp
  have hn : (match reports.find? (fun report => report.place == place) with
    | none => true
    | some report => report.head != head || groupFailed report) = false := by
    have hn : place ∉ groupUnready members head reports := by simp [hz]
    simpa [groupUnready, hp] using hn
  cases hf : reports.find? (fun report => report.place == place) with
  | none => simp [hf] at hn
  | some report =>
    have hm := List.mem_of_find?_eq_some hf
    have he := List.find?_some hf
    simp [hf, Bool.or_eq_false_iff] at hn
    exact ⟨report, hm, beq_iff_eq.mp he, hn.1, hn.2⟩

theorem decideGroup_passed_has_whole_head (whole active : List Int64) (head : String) (fallback : Int64 → Int64)
    (reports kept : List GroupReport) (h : decideGroup whole active head fallback reports = .passed kept) :
    ∀ place ∈ whole, ∃ report ∈ reports, report.place = place ∧ report.head = head ∧ groupFailed report = false :=
  groupUnready_empty_has_passes whole head reports (decideGroup_passed_requires_whole whole active head fallback reports kept h)

private def groupExampleReport (place : Int64) (head verdict : String) (target : Int64) : GroupReport :=
  { place, head, verdict, returnTo := target, report := "" }

example : decideGroup [2, 3] [2, 3] "h" (fun _ => 1) [groupExampleReport 2 "h" VerdictFail 1] = .waiting := by decide

example : decideGroup [2, 3] [2, 3] "h2" (fun _ => 1)
    [groupExampleReport 2 "h1" VerdictPass 0, groupExampleReport 3 "h2" VerdictPass 0] = .rerun [2] := by decide

example : decideGroup [2, 3] [2, 3] "h" (fun _ => 1)
    [groupExampleReport 2 "h" VerdictFail 2, groupExampleReport 3 "h" DecisionChangesRequested 1] =
      .returned 1 [groupExampleReport 2 "h" VerdictFail 2, groupExampleReport 3 "h" DecisionChangesRequested 1] true := by decide

example : decideGroup [2, 3, 4] [3, 4] "h2" (fun _ => 1)
    [groupExampleReport 2 "h1" VerdictPass 0, groupExampleReport 3 "h2" VerdictPass 0,
      groupExampleReport 4 "h2" VerdictPass 0] = .rerun [2] := by decide

example : decideGroup [2, 3, 4] [3, 4] "h" (fun _ => 1)
    [groupExampleReport 2 "h" VerdictPass 0, groupExampleReport 3 "h" VerdictPass 0,
      groupExampleReport 4 "h" VerdictPass 0] =
      .passed [groupExampleReport 2 "h" VerdictPass 0, groupExampleReport 3 "h" VerdictPass 0,
        groupExampleReport 4 "h" VerdictPass 0] := by decide

example : decideGroup [2, 3] [2, 3] "h" (fun place => if place == 2 then 2 else 1)
    [groupExampleReport 2 "h" VerdictFail 0, groupExampleReport 3 "h" VerdictFail 0] =
      .returned 1 [groupExampleReport 2 "h" VerdictFail 0, groupExampleReport 3 "h" VerdictFail 0] false := by decide

def isStepPlace (t : Task) (place : Int64) : Bool :=
  let (step, ok) := stepAt t place
  ok && step.phase != Retro && step.phase != Merging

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

/-- Go's `stepping`: the state the step writes, the effects it emitted in emission order, and the
time of its event. -/
structure Stepping where
  s : State
  effects : List Effect
  «at» : Core.Time

def emit (st : Stepping) (e : Effect) : Core.EffectID × Stepping :=
  let st := { st with s.lastEffect := st.s.lastEffect + 1 }
  let e := { e with id := st.s.lastEffect }
  (e.id, { st with effects := st.effects ++ [e] })

def forgetRunningAgent (st : Stepping) (task : String) : Stepping :=
  if !st.s.runningAgentsKnown then st
  else
    let (i, found) := taskIndex (st.s.runningAgents.map fun a => { (default : Task) with id := a.task }) task
    if found then { st with s.runningAgents := st.s.runningAgents.take i ++ st.s.runningAgents.drop (i + 1) }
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

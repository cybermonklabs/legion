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
    if run.auxiliaryRead.isNone && run.task == task && run.place == place && run.role == role &&
        (!ran || run.entry > found.entry) then
      found := run
      ran := true
  return (found, ran)

/-- Go's `roleEntryRun`: `role`'s run of its highest entry on the issue; equal entries prefer the later task, then the
later place. Where a role works no step of the report's task, rules 7 to 8 judge the report against it (`report`'s
`checked`); the plants of `Faults/` that copy an earlier `report`, and `Faults/PlaceZeroOwnRun.lean`'s, also read the
run and row there from it. -/
def roleEntryRun (runs : List Run) (role : String) : Run × Bool := Id.run do
  let mut found : Run := default
  let mut ran := false
  for run in runs do
    if run.auxiliaryRead.isNone && run.role == role &&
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
    if !o.auxiliary && o.task == task && o.place == place && o.role == role && o.entry > high then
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

/-- The report, settled-pull-request refusal and pull-request event use the same completion decision
(`step.go`, `attest.go`, `held.go`): a built-in implementation, or a pass of an implementation-type custom step. -/
def implementationCompletion (t : Task) (stands : Phase) (verdict : String) : Bool :=
  let step := stepAt t t.«at»
  stands == Implementing ||
    (stands == StepPhase && verdict == VerdictPass && step.2 && step.1.implements)

/-- The row of `t`'s step where it stands: its own row at its place, or the zero row `rowAt` answers where none is kept.
The settle of the attestations reads it, and so does a pull request event. -/
def stepRow (s : State) (t : Task) : Row := rowAt s.rows t.id t.«at» (stepAt t t.«at»).1.role

namespace SettleAttest

/-- doc.go line 653: a step's work stands once its row completed (Completed above 0, doc.go:16), or on a reviewer's
own approval: the row's Decision, which is the reviewer's of the round (doc.go:99), approved and not a person's. -/
def WorkStandsDoc (s : State) (t : Task) : Prop :=
  (stepRow s t).completed ≠ 0 ∨
    (stepRow s t).decision.state = DecisionApproved ∧ (stepRow s t).decision.person = false

instance (s : State) (t : Task) : Decidable (WorkStandsDoc s t) := by unfold WorkStandsDoc; infer_instance

end SettleAttest

def claimOf (s : State) (t : Task) (place : Int64) : String :=
  let (step, _) := stepAt t place
  if step.phase == Retro && t.ownersRetro then s.ownArchitect else step.claim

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

def lastImplementation (t : Task) : Int64 := Id.run do
  let mut p := Int64.ofNat t.line.length
  for step in t.line.reverse do
    if step.implements then
      return p
    p := p - 1
  return 0

/-- Pick the first or last ordinary implementation step strictly before the failed step. -/
def implementationBefore (t : Task) (last : Bool) : List LineStep → Int64 → Option Int64
  | [], _ => none
  | step :: rest, p =>
    if p < t.«at» then
      let here := if step.implements && isStepPlace t p then some p else none
      if last then (implementationBefore t last rest (p + 1)).or here
      else here.or (implementationBefore t last rest (p + 1))
    else none

def returnTarget (t : Task) : Int64 :=
  (implementationBefore t (stepAt t t.«at»).1.attests t.line 1).getD 0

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

/-- `workflow.owesMerger` (`merger.go:29–31` at `3e34672a`). -/
def owesMerger (s : State) (task : String) : Bool :=
  s.mergerOwed.any (fun d => d.task == task)

def leftItsPhase (s : State) (t : Task) (row : Row) (entry : Run) (r : Report) : Bool := Id.run do
  let «at» := stoodAt t
  if r.role == Merger && («at» == Verifying || «at» == Done) && owesMerger s t.id then
    return ranUnreported row entry r.claim
  if «at» == Admitted then
    return false
  let works := workingRoles s.tasks «at»
  if works.length == 0 || works.contains r.role then
    return false
  return ranUnreported row entry r.claim

def exactReportRun (runs : List Run) (r : Report) : Option Run :=
  if r.entry <= 0 || r.claim == "" then none
  else runs.find? (fun run => run.claim == r.claim && run.role == r.role && run.entry == r.entry)

def reportedRun (s : State) (r : Report) : Run × Bool := Id.run do
  if r.claim == "" then return (default, false)
  if let some run := exactReportRun s.runs r then
    if run.auxiliaryRead.isNone then return (run, true)
  let mut found : Option Run := none
  for run in s.runs do
    if run.auxiliaryRead.isNone && run.claim == r.claim && found.all (fun f => run.entry > f.entry) then
      found := some run
  match found with
  | none => return (default, false)
  | some run => return (run, true)
/-- For a positive entry and a claim, read its recorded place when that place still has the run's
role. The caller reads the latest run and the row at the selected place, not the old run itself. -/
def reportPlace (s : State) (t : Task) (r : Report) : Int64 :=
  let place := rolePlace t r.role
  let entry := (entryRun s.runs t.id place r.role).1
  if r.entry > 0 && r.claim != "" && (entry.entry != r.entry || entry.claim != r.claim) then
    let (run, found) := reportedRun s r
    let (step, ok) := stepAt t run.place
    if found && run.entry == r.entry && run.task == t.id && run.role == r.role &&
        run.place != place && ok && step.role == run.role then run.place else place
  else place

/-- Go's `ActivePlace`: the place `place` of task `task`'s line is one of `t`'s active places, where `t`'s current runs
stand: today `t`'s own place on `t`'s own line, the one place a task stands at, and never a place off its line (0). It
is rule 9a's one reading of where `t` stands (`reportPlaced` reads every place through it, and `runsStep` the place it
admitted), so a task that stands at several places at once widens this definition alone. -/
def activePlace (t : Task) (task : String) (place : Int64) : Bool :=
  task == t.id && decide (1 ≤ place) && place == t.«at»

/-- Go's `ownRunOn`: the run of a report whose role works no step of `task`: `r`'s own run (`reportedRun`) where it
is a run of `task` and of `r`'s role, else none, so the role's newer run of another task is never read. -/
def ownRunOn (s : State) (r : Report) (task : String) : Run × Bool :=
  let own := reportedRun s r
  if (own.2 && own.1.task == task && own.1.role == r.role) = true then (own.1, true) else (default, false)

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
                                      role := o.role, entry := o.entry, auxiliary := o.auxiliaryRead.isSome }] }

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

/-- The notice and the run's end a move from the step `stands` names: `endingOf`'s, with no phase-finished notice from
the owner's acceptance, a sign-off: the move passes none (`default`), as the sign-off pass does (the engine's
`noticeFor` tells none of a sign-off, `workflow/engine.go:4802-4803`; LEGION, 2026-12-16 10:26Z). -/
def moveEnding (s : State) (t : Task) (stands : Phase) (row : Row) (entry : Run) : Notice × StepRecord :=
  (if stands == Accepting then default else (endingOf s t stands row entry).1, (endingOf s t stands row entry).2)

end Workflow

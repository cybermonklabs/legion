import Cores.Workflow.Words

/-!
# `Workflow.step`: the exact copy of `internal/core/workflow/step.go`

One definition per Go function, of the same name in lowerCamel, with Go's branches in Go's order;
a helper comes before its first use. Go's `stepping` is `Stepping`, threaded through its methods.
A Go `int` index is a `Nat`, and every `int64` an `Int64`, whose arithmetic wraps as Go's does. A
Go `(T, bool)` answer is `T × Bool`, with `T`'s zero value where Go returns it.

Where Go indexes a line itself (`t.Line[i-1]`), the copy reads `(stepAt t i).1`: the same step
wherever Go's index is in range, and the zero step where Go panics.
-/

namespace Workflow

/-! ## Sorted lists -/

/--
Go's `slices.BinarySearchFunc`. Each pass of Go's `for i < j` lowers `j - i` by at least one, so the
list's length bounds the passes, sorted or not.
-/
def binarySearchFunc [Inhabited α] (x : List α) (target : α) (cmp : α → α → Ordering) : Nat × Bool := Id.run do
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

def appliedOf (applied : List Applied) (key : String) : Applied × Bool := Id.run do
  for a in applied do
    if a.key == key then
      return (a, true)
  return (default, false)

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

def highestEntry (runs : List Run) (role : String) : Int64 := Id.run do
  let mut high : Int64 := 0
  for run in runs do
    if run.role == role && run.entry > high then
      high := run.entry
  return high

def owes (owed : List Owed) (claim : String) (run : Run) : Bool := Id.run do
  for o in owed do
    if o.claim == claim && o.task == run.task && o.place == run.place && o.entry == run.entry then
      return true
  return false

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

def standing (t : Task) : Phase :=
  if t.state == TaskRunning || t.state == TaskPassed then
    let (step, ok) := stepAt t t.«at»
    if ok then step.phase else Admitted
  else if t.state == TaskStopped then Held
  else if t.state == TaskVerifying then Verifying
  else Done

def stoodAt (t : Task) : Phase :=
  let (step, ok) := stepAt t t.«at»
  if ok && t.state == TaskStopped then step.phase else standing t

def runsAt (tasks : List Task) (p : Phase) (role : String) : Bool := Id.run do
  for t in tasks do
    let (step, ok) := stepAt t t.«at»
    if ok && t.state == TaskRunning && step.phase == p && step.role == role then
      return true
  return false

def workingRoles (tasks : List Task) (t : Task) (p : Phase) : List String := Id.run do
  let mut roles : List String := []
  for u in tasks do
    let (step, ok) := stepAt u u.«at»
    if ok && u.state == TaskRunning && step.phase == p then
      roles := roles ++ [step.role]
  let (step, ok) := stepAt t t.«at»
  if ok && t.state == TaskStopped && step.phase == p then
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
  claim != "" && row.completed == 0 && entry.given

def leftItsPhase (s : State) (t : Task) (row : Row) (entry : Run) (r : Report) : Bool := Id.run do
  let «at» := stoodAt t
  if r.role == Merger && «at» == Verifying && s.mergerOwed then
    return ranUnreported row entry r.claim
  if «at» == Admitted then
    return false
  let works := workingRoles s.tasks t «at»
  if works.length == 0 || works.contains r.role then
    return false
  return ranUnreported row entry r.claim

def reportedPhase (s : State) (r : Report) (stands : Phase) : Phase := Id.run do
  if r.claim == "" then
    return stands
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
  | none => return stands
  | some run =>
    let (ti, ok) := taskIndex s.tasks run.task
    if ok then
      let (step, ok) := stepAt (s.tasks.getD ti default) run.place
      if ok then
        return step.phase
    return stands

def subjectOf (issue task : String) (place : Int64) (role : String) (entry : Int64) : String :=
  s!"{issue}/{task}/{place}/{role}/{entry}"

/-! ## One step under way -/

/-- Go's `stepping`: the state the step writes and the effects it emitted, in emission order. -/
structure Stepping where
  s : State
  effects : List Effect

def emit (st : Stepping) (e : Effect) : Core.EffectID × Stepping :=
  let st := { st with s.lastEffect := st.s.lastEffect + 1 }
  let e := { e with id := st.s.lastEffect }
  (e.id, { st with effects := st.effects ++ [e] })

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

def closeOwed (st : Stepping) («match» : Owed → Bool) (outcome : String) : Stepping := Id.run do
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

def mootOwed (st : Stepping) («match» : Owed → Bool) («by» : String) : Stepping := Id.run do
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

def enter (st : Stepping) (t : Task) (movedBack : Bool) (carried : Handoff) : Stepping := Id.run do
  let mut st := st
  let step := (stepAt t t.«at»).1
  if step.phase == Accepting then
    st := { st with s.runs := putRun st.s.runs { task := t.id, place := t.«at», role := step.role,
                                                 claim := step.claim, entry := 0, movedBack := false,
                                                 given := false } }
    return st
  let entry := highestEntry st.s.runs step.role + 1
  st := { st with s.runs := putRun st.s.runs { task := t.id, place := t.«at», role := step.role, claim := step.claim,
                                               entry, movedBack, given := true } }
  let (row, ok) := rowOf st.s.rows t.id t.«at» step.role
  if ok then
    st := { st with s.rows := putRow st.s.rows { (default : Row) with task := row.task, place := row.place,
                                                                      role := row.role, claim := row.claim } }
  st := mootOwed st (fun o => o.task == t.id && o.place == t.«at» && o.role == step.role) MootEntrySuperseded
  st := owe st EffectOweTask { claim := step.claim, role := step.role, task := t.id, place := t.«at»,
                               phase := step.phase, entry, movedBack, report := carried }
  return st

def moveOn (st : Stepping) (ti : Nat) (carried : Handoff) (ended : Notice) : Stepping := Id.run do
  let mut st := st
  let mut t := st.s.tasks.getD ti default
  if t.«at» + 1 > Int64.ofNat t.line.length then
    t := { t with state := TaskDone }
    st := { st with s.tasks := putTask st.s.tasks ti t }
  else
    t := { t with «at» := t.«at» + 1 }
    st := { st with s.tasks := putTask st.s.tasks ti t }
    st := enter st t false carried
  st := (emit st { (default : Effect) with kind := EffectNotice, notice := ended }).2
  return st

def returnWork (st : Stepping) (ti : Nat) (returnTo : Int64) (carried : Handoff) (ended : Notice) :
    Stepping := Id.run do
  let mut st := st
  let mut t := st.s.tasks.getD ti default
  let mut target := returnTo
  if target == 0 then
    target := returnTarget t
  if target == 0 then
    let why := unreturnedReason t.«at» (stepAt t t.«at»).1.role
    t := { t with state := TaskStopped, stoppedReason := why }
    st := { st with s.tasks := putTask st.s.tasks ti t }
    st := mootOwed st (fun o => o.task == t.id) MootTaskStopped
    let (stop, st') := emit st { (default : Effect) with
      kind := EffectStop
      notice := { (default : Notice) with
        to := st.s.owner, kind := NoticeTaskStopped, task := t.id, place := t.«at»,
        why := stoppedSentence st.s.issue t.id why } }
    st := st'
    st := (emit st { (default : Effect) with
      kind := EffectOpen
      «open» := { kind := ObligationNotice, subject := st.s.issue ++ "/" ++ t.id, episode := stop,
                  owner := st.s.owner, workLimit := Core.NoticeBound, «until» := 0 } }).2
    return st
  t := { t with «at» := target, pass := t.pass + 1 }
  st := { st with s.tasks := putTask st.s.tasks ti t }
  st := enter st t true carried
  st := (emit st { (default : Effect) with kind := EffectNotice, notice := ended }).2
  return st

/-! ## The step -/

def report (s : State) («at» : Core.Time) (r : Report) : State × List Effect := Id.run do
  let mut st : Stepping := { s, effects := [] }
  let (a, ok) := appliedOf s.applied r.key
  if ok then
    if a.report == r.body then
      return (s, [])
    return refuse st 409 "HANDOFF_RETRY_CHANGED" (retryChangedWords s.issue)
  if r.write == WriteKeyReused then
    return refuse st 409 "HANDOFF_RETRY_CHANGED" (retryChangedWords s.issue)
  else if r.write == WriteFailed then
    return refuse st 502 "DISPATCH_WRITE_FAILED" (writeFailedWords s.issue)
  if r.serving != s.generation || r.generation != s.generation then
    let mut reported := r.serving
    if reported == s.generation then
      reported := r.generation
    return refuseSpent st r "HANDOFF_STALE_GENERATION" (staleGenerationWords s.issue s.generation reported)
  if r.role == Architect then
    return refuseSpent st r "ACCEPTANCE_IS_SIGN_OFF" (signOffWords s.issue)
  let (ti, found) := taskIndex s.tasks r.task
  if !found then
    return refuseSpent st r "HANDOFF_NOT_CURRENT_PHASE" (noStepOfPlanWords r.role s.issue)
  let t := s.tasks.getD ti default
  if t.state == TaskPassed then
    return refuseSpent st r "HANDOFF_NOT_CURRENT_PHASE" (passedWords t.id s.issue)
  let stands := standing t
  let place := rolePlace t r.role
  let mut row := rowAt s.rows t.id place r.role
  let (entry, ran) := entryRun s.runs t.id place r.role
  let mut worker := entry.claim
  let (step, ok) := stepAt t place
  if ok && !ran then
    worker := step.claim
  if worker != "" && r.claim != "" && r.claim != worker then
    return refuse st 409 "HANDOFF_NOT_THE_STEPS_WORKER" (notTheStepsWorkerWords r.claim r.role s.issue worker)
  if r.entry != 0 && entry.entry != 0 && r.entry != entry.entry then
    if !runsAt s.tasks stands r.role then
      return refuse st 409 "HANDOFF_NOT_CURRENT_PHASE" (notCurrentPhaseWords r.role stands s.issue)
    else if r.entry > entry.entry then
      return refuse st 409 "HANDOFF_STALE_ENTRY" (unraisedEntryWords s.issue r.role stands entry.entry r.entry)
    let (word, _) := handoffOf stands
    let clause := behindClause (word != "") r.commit s.pullRequest.head entry.movedBack
    if clause != "" then
      if !owes s.owed r.claim entry then
        let (step, _) := stepAt t entry.place
        st := owe st EffectOweEntry { claim := r.claim, role := entry.role, task := entry.task, place := entry.place,
                                      phase := step.phase, entry := entry.entry, movedBack := entry.movedBack,
                                      report := default }
      return refuse st 409 "HANDOFF_STALE_ENTRY" (staleEntryWords s.issue r.role stands entry.entry r.entry clause)
  let reported := reportedPhase s r stands
  let current := reported == stands && (stands != StepPhase || runsAt s.tasks StepPhase r.role)
  let mut late := false
  if !current then
    let left := leftItsPhase s t row entry r
    late := !left && t.state == TaskStopped && stoodAt t == reported && stepOfRole t r.role == t.«at» &&
      isStepPlace t t.«at» && ranUnreported row entry r.claim
    if !left && !late then
      return refuseSpent st r "HANDOFF_NOT_CURRENT_PHASE" (notCurrentPhaseWords r.role stands s.issue)
  if s.lingers then
    return refuseSpent st r "TREE_LINGERING" (lingeringWords s.tree r.role reported s.issue)
  if late then
    st := (emit st { (default : Effect) with
      kind := EffectStop
      notice := { (default : Notice) with
        to := s.owner, kind := NoticeLateReport, task := t.id, place := t.«at»,
        why := lateReportNoticeWords s.issue t.id t.stoppedReason t.«at» r.role r.record r.version } }).2
    return refuseSpent st r "TASK_STOPPED"
      (lateReportWords s.issue t.id t.stoppedReason t.«at» (stepAt t t.«at»).1.role)
  if r.returnTo > 0 then
    let mut site := stepOfRole t r.role
    if current then
      site := t.«at»
    let words := returnRefusal s.issue t site reported r.returnTo
    if words != "" then
      return refuseSpent st r "RETURN_REFUSED" words
  if r.failedTasks.length > 0 && !(current && s.attests && isStepPlace t t.«at») then
    return refuse st 409 "FAILED_TASKS_UNEXPECTED" failedTasksUnexpectedWords
  let (word, writer) := handoffOf reported
  let mut word := word
  let takes := word != "" && writer == r.role
  if takes && r.body == "" then
    return refuse st 400 "HANDOFF_REPORT_REQUIRED" (reportRequiredWords r.role reported s.issue word)
  if !takes && r.body != "" then
    return refuse st 400 "HANDOFF_REPORT_UNEXPECTED" (reportUnexpectedWords r.role reported s.issue)
  let endsRetro := current && stands == Retro
  if endsRetro && r.rating == 0 && r.mustRate then
    return refuse st 400 "PLAN_RATING_REQUIRED" (ratingRequiredWords (completionOfWords reported s.issue))
  if !endsRetro && r.rating != 0 then
    return refuse st 400 "PLAN_RATING_UNEXPECTED" (ratingUnexpectedWords (completionOfWords reported s.issue))

  st := spend st r
  row := { row with claim := r.claim, commit := r.commit, verdict := r.verdict, summary := r.summary }
  row := { row with record := r.record, version := r.version, report := r.body, session := r.session }
  row := { row with completed := «at», failedTasks := r.failedTasks }
  if endsRetro then
    row := { row with rating := r.rating, reason := r.reason }
  st := { st with s.rows := putRow st.s.rows row }
  st := { st with s.movedAt := «at» }
  st := closeOwed st (fun o => o.task == t.id && o.place == place && o.role == r.role && o.entry == entry.entry)
    OutcomeAdvanced
  if !current then
    if r.role == Merger && stands == Verifying && s.mergerOwed then
      st := { st with s.mergerOwed := false }
    return (st.s, st.effects)
  if !takes then
    word := ""
  let carried : Handoff := { word, version := row.version, role := row.role, session := row.session,
                             head := row.commit, verdict := row.verdict, summary := row.summary, body := row.report }
  let (ending, _) := stepAt t t.«at»
  let ended : Notice := { (default : Notice) with
    to := s.owner, kind := NoticePhaseFinished, task := t.id, place := t.«at», role := ending.role, phase := stands,
    summary := row.summary, verdict := row.verdict }
  let pr := s.pullRequest
  if stands == Planning || stands == Retro then
    st := moveOn st ti carried ended
  else if stands == Implementing then
    if r.gitHubUnread && pr.state == PullRequestOpen && pr.head != r.commit then
      st := (emit st { (default : Effect) with
        kind := EffectNotice
        notice := { (default : Notice) with
          to := s.owner, kind := NoticePullRequestAtOther, task := t.id, place := t.«at»,
          why := pullRequestAtOtherWords t.id s.issue r.commit pr.head } }).2
    else if pr.state == PullRequestOpen || pr.state == PullRequestMerged then
      st := moveOn st ti carried ended
  else if stands == Testing || stands == StepPhase then
    if r.verdict == VerdictPass then
      st := moveOn st ti carried ended
    else if r.verdict == VerdictFail then
      st := returnWork st ti r.returnTo carried ended
  else if stands == Reviewing then
    if row.decision == DecisionChangesRequested then
      st := returnWork st ti 0 carried ended
    else if row.decision == DecisionApproved && row.decisionHead == pr.head then
      st := moveOn st ti carried ended
    else
      st := (emit st { (default : Effect) with
        kind := EffectNotice
        notice := { (default : Notice) with
          to := s.owner, kind := NoticeReviewStuck, task := t.id, place := t.«at»,
          why := reviewStuckWords t.id s.issue row.decision row.decisionHead pr.head } }).2
  return (st.s, st.effects)

/-- Go's `Step`. -/
def step (s : State) (e : Event) : State × List Effect :=
  if e.kind == EventReport then report s e.«at» e.report
  else if e.kind == EventDelivered then
    let st := closeOwed { s, effects := [] } (fun o => o.effect == e.effect) OutcomeDelivered
    (st.s, st.effects)
  else (s, [])

/-- Go's `Recorded`. -/
def recorded (s : State) (r : Report) : Bool :=
  let (a, ok) := appliedOf s.applied r.key
  ok && a.report == r.body

end Workflow

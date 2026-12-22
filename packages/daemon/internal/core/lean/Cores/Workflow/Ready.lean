import Cores.Workflow.Step

/-! The two ready doors and the ready operations appended after the workflow's inner transition. -/

namespace Workflow

def waitsAtMergeGate (t : Task) : Bool :=
  t.wait == WaitAttestation && merges t && isStepPlace t t.«at» && !isStepPlace t (t.«at» + 1) &&
    t.«at» < Int64.ofNat t.line.length

def attestsInput (s : State) (t : Task) (input : String) : Bool := Id.run do
  let mut place : Int64 := 1
  for _ in t.line do
    if (attestedInputs s t place).contains input then return true
    place := place + 1
  return false

def needLets (s : State) (t need : Task) : Bool :=
  if !merges need then isDone need || (s.attests && need.state == TaskPassed)
  else if attestsInput s t need.id then isDone need || waitsAtMergeGate need || need.«at» > stepCount need
  else onMain need

private def qualifiedPassed (need : QualifiedTask) : Bool :=
  isDone need.task || (need.attests && need.task.state == TaskPassed)

/-- `workflow.qualifiedLets` (`ready.go:184`): the needed task's own milestone. -/
def qualifiedLets (need : QualifiedTask) : Bool :=
  if need.task.recordLeft then false
  else if merges need.task then onMain need.task
  else qualifiedPassed need && (!need.sameRepository || need.task.passedHead != "")

/-- `workflow.qualifiedStuck` (`ready.go:198`): why the needed occurrence cannot arrive as recorded. -/
def qualifiedStuck (s : State) (ref : TaskRef) : String :=
  match qualifiedOf s ref with
  | none => s!"the selected plan of {ref.issue} holds no task {ref.task} at block {ref.block}"
  | some need =>
    if need.task.recordLeft then s!"task {ref.task} left the plan of {ref.issue}"
    else if !merges need.task && need.sameRepository && need.task.passedHead == "" && qualifiedPassed need then
      s!"task {ref.task} of {ref.issue} passed with no recorded head, so no join can take its work"
    else ""

/-- `workflow.qualifiedNeedsDone` (`ready.go:165`). -/
def qualifiedNeedsDone (s : State) (t : Task) : Bool :=
  t.qualified.all fun ref =>
    match qualifiedOf s ref with
    | none => false
    | some need => qualifiedLets need

/-- `workflow.NeedsDone` (`ready.go:150`). -/
def needsDone (s : State) (t : Task) : Bool :=
  (t.needs.all fun id =>
    let (need, found) := taskOf s.tasks id
    found && !need.recordLeft && needLets s t need) && qualifiedNeedsDone s t

def readyTasks (s : State) : List Task :=
  (s.tasks.filter fun t => t.waitingForNeeds && needsDone s t).mergeSort fun a b => compare a.id b.id != .gt

def restartWaits (s : State) (task : String) : Bool :=
  let (t, found) := taskOf s.tasks task
  !found || !t.needs.isEmpty || !t.qualified.isEmpty

def readyHeld (s : State) (source : String) : Bool :=
  aTaskVerifies s.tasks ||
    (s.ownState == "done" && (source == "pass" || source == "completion" || source == "qualified"))

private def readyEffects (r : Ready) (opening : Bool) (last : Core.EffectID) : List Task → List Effect
  | [] => []
  | t :: ts =>
    let lost := t.firstStepAvailability == "lost"
    let place := if stepCount t > 0 then 1 else 0
    let step := (stepAt t place).1
    let op : ReadyOp := { (default : ReadyOp) with
      act := if lost then "stop" else "prepare"
      task := t.id, place, role := step.role, phase := step.phase, source := r.source, trigger := r.trigger
      completedTask := r.completedTask, completedRole := r.completedRole, cause := r.cause
      opening := !lost && opening }
    { (default : Effect) with id := last + 1, kind := EffectStartReady, ready := op } ::
      readyEffects r (lost && opening) (last + 1) ts

def NoticeQualifiedNeedHeld : String := "qualified-need-held"

def qualifiedTold (s : State) (t : Task) (ref : TaskRef) : Told :=
  { kind := "qualified-need-held", key := s!"{s.issue}:{s.generation}:{t.id}:{ref.key}:{ref.block}" }

def qualifiedNotice (s : State) (t : Task) (ref : TaskRef) (why : String) : Notice :=
  let explanation := s!"Task {t.id} of {s.issue} waits for task {ref.task} of {ref.issue}, which cannot arrive: {why}. "
  let remedy := "Give a version of the plan that changes the need, or restore that task."
  { (default : Notice) with to := s.owner, kind := NoticeQualifiedNeedHeld, task := t.id, why := explanation ++ remedy }

private def qualifiedNotesFor (s : State) (t : Task) : List TaskRef → List Told → Core.EffectID →
    List Told × List Effect
  | [], told, _ => (told, [])
  | ref :: rest, told, last =>
    let why := qualifiedStuck s ref
    let mark := qualifiedTold s t ref
    if why == "" || told.contains mark then qualifiedNotesFor s t rest told last
    else
      let (told', notes) := qualifiedNotesFor s t rest (putTold told mark) (last + 1)
      let notice := qualifiedNotice s t ref why
      let effect := { (default : Effect) with id := last + 1, kind := EffectNotice, notice }
      (told', effect :: notes)

/-- `workflow.tellQualifiedStuck` (`ready.go:217`): before selecting ready tasks, tell their owner
about each unarrivable qualified need once, in task and reference order. -/
private def tellQualifiedStuck (s : State) : List Task → List Told → Core.EffectID → List Told × List Effect
  | [], told, _ => (told, [])
  | t :: rest, told, last =>
    if t.waitingForNeeds then
      let (marks, notes) := qualifiedNotesFor s t t.qualified told last
      let (told', later) := tellQualifiedStuck s rest marks (last + Int64.ofNat notes.length)
      (told', notes ++ later)
    else tellQualifiedStuck s rest told last

def selectReady (s : State) (effects : List Effect) (r : Ready) : State × List Effect :=
  let (told, notices) := tellQualifiedStuck s s.tasks s.told s.lastEffect
  let operations := readyEffects r (r.source == "gate") (s.lastEffect + Int64.ofNat notices.length) (readyTasks s)
  let suffix := notices ++ operations
  ({ s with told, lastEffect := s.lastEffect + Int64.ofNat suffix.length }, effects ++ suffix)

def ready (s : State) (r : Ready) : State × List Effect :=
  if r.generation != s.generation || readyHeld s r.source then (s, []) else selectReady s [] r

private def passedOrDone (t : Task) : Bool := t.state == TaskPassed || t.state == TaskDone

private def firstCompletion (before after : List Task) : Option (Task × Task) :=
  after.foldl (fun first t =>
    let was := (taskOf before t.id).1
    if (passedOrDone t && !passedOrDone was) || (merges t && onMain t && !onMain was) then
      match first with
      | none => some (t, was)
      | some (old, _) => if compare t.id old.id == .lt then some (t, was) else first
    else first) none

def selectAfter (s next : State) (effects : List Effect) : State × List Effect :=
  if readyHeld next "completion" then (next, effects)
  else match firstCompletion s.tasks next.tasks with
    | none => (next, effects)
    | some (t, was) => selectReady next effects { (default : Ready) with
        generation := next.generation, source := "completion", completedTask := t.id
        completedRole := (stepAt was was.«at»).1.role
        cause := s!"task {t.id} passed its last step" }

def readyFirstStart (s : State) (r : ReadyFirstStart) : State × List Effect := Id.run do
  let (t, found) := taskOf s.tasks r.task
  if r.generation != s.generation || !found || r.place < 1 || r.place > stepCount t then
    return (s, [])
  if r.origin == "restart" then
    let stands := if r.waiting then t.waitingForNeeds else t.state == TaskHeld
    if !stands || t.«at» != r.stoppedAt || t.pass != r.pass || restartWaits s t.id then
      return (s, [])
  else if !t.waitingForNeeds || !needsDone s t || readyHeld s r.source then
    return (s, [])
  let step := (stepAt t r.place).1
  let hold := r.source != "gate" && !s.openChildren.isEmpty && childrenAreTaskInputs s &&
    s.childrenWait.start == "" && openChildHolds step.phase
  let op : ReadyOp := { (default : ReadyOp) with
    act := if hold then "hold" else "start"
    task := t.id, place := r.place, role := step.role, phase := step.phase, origin := r.origin
    source := r.source, trigger := r.trigger, completedRole := r.completedRole, cause := r.cause
    opening := !hold && r.opening, stoppedAt := r.stoppedAt, waiting := r.waiting, pass := r.pass
    children := if hold then s.openChildren else [] }
  let last := s.lastEffect + 1
  return ({ s with lastEffect := last }, [{ (default : Effect) with id := last, kind := EffectStartReady, ready := op }])

/-- Adds the outer ready doors to an inner workflow transition, including those used by the fault comparisons. -/
def withReady (stepFn : State → Event → State × List Effect) (s : State) (e : Event) : State × List Effect :=
  if e.kind == EventReady then ready s e.ready
  else if e.kind == EventReadyFirstStart then readyFirstStart s e.firstStart
  else
    let (next, effects) := stepFn s e
    selectAfter s next effects

/-- Go's complete `Step`. -/
def stepWithReady : State → Event → State × List Effect := withReady step

private theorem readyEffects_kind (r : Ready) (opening : Bool) (last : Core.EffectID) (ts : List Task) :
    ∀ f ∈ readyEffects r opening last ts, f.kind = EffectStartReady := by
  induction ts generalizing opening last with
  | nil => simp [readyEffects]
  | cons t ts ih =>
    intro f hf
    simp only [readyEffects, List.mem_cons] at hf
    rcases hf with rfl | hf
    · rfl
    · exact ih _ _ _ hf

private theorem qualifiedNotesFor_kind (s : State) (t : Task) (refs : List TaskRef)
    (told : List Told) (last : Core.EffectID) :
    ∀ f ∈ (qualifiedNotesFor s t refs told last).2, f.kind = EffectNotice := by
  induction refs generalizing told last with
  | nil => simp [qualifiedNotesFor]
  | cons ref rest ih =>
    intro f hf
    simp only [qualifiedNotesFor] at hf
    split at hf
    · exact ih _ _ _ hf
    · rcases List.mem_cons.mp hf with rfl | hf
      · rfl
      · exact ih _ _ _ hf

private theorem tellQualifiedStuck_kind (s : State) (tasks : List Task) (told : List Told) (last : Core.EffectID) :
    ∀ f ∈ (tellQualifiedStuck s tasks told last).2, f.kind = EffectNotice := by
  induction tasks generalizing told last with
  | nil => simp [tellQualifiedStuck]
  | cons t ts ih =>
    intro f hf
    simp only [tellQualifiedStuck] at hf
    split at hf
    · rcases List.mem_append.mp hf with hf | hf
      · exact qualifiedNotesFor_kind _ _ _ _ _ _ hf
      · exact ih _ _ _ hf
    · exact ih _ _ _ hf

/-- Selection appends owner notices before ready operations. It changes only the notice marks and effect counter. -/
theorem selectAfter_frame (s next : State) (effects : List Effect) :
    ∃ told : List Told, ∃ notices operations : List Effect,
      selectAfter s next effects =
        ({ next with told, lastEffect := next.lastEffect + Int64.ofNat (notices ++ operations).length },
          effects ++ (notices ++ operations)) ∧
      (∀ f ∈ notices, f.kind = EffectNotice) ∧ (∀ f ∈ operations, f.kind = EffectStartReady) := by
  unfold selectAfter
  split
  · exact ⟨next.told, [], [], by simp, by simp, by simp⟩
  · split
    · exact ⟨next.told, [], [], by simp, by simp, by simp⟩
    · exact ⟨_, _, _, rfl, tellQualifiedStuck_kind _ _ _ _, readyEffects_kind _ _ _ _⟩

private theorem readyEffects_tasks (r : Ready) (opening : Bool) (last : Core.EffectID) (ts : List Task) :
    (readyEffects r opening last ts).map (·.ready.task) = ts.map (·.id) := by
  induction ts generalizing opening last with
  | nil => rfl
  | cons t ts ih => simp [readyEffects, ih]

/-- The ready effects name exactly the selected tasks in task key order. -/
theorem selectReady_tasks (s : State) (effects : List Effect) (r : Ready) :
    (((selectReady s effects r).2.drop effects.length).filter (·.kind == EffectStartReady)).map (·.ready.task) =
      (readyTasks s).map (·.id) := by
  unfold selectReady
  let notes := (tellQualifiedStuck s s.tasks s.told s.lastEffect).2
  let ops := readyEffects r (r.source == "gate") (s.lastEffect + Int64.ofNat notes.length) (readyTasks s)
  have hn : notes.filter (·.kind == EffectStartReady) = [] :=
    List.filter_eq_nil_iff.mpr fun f hf => by
      rw [tellQualifiedStuck_kind _ _ _ _ f hf]
      decide
  have ho : ops.filter (·.kind == EffectStartReady) = ops :=
    List.filter_eq_self.mpr fun f hf => by rw [readyEffects_kind _ _ _ _ f hf]; simp
  change (((effects ++ (notes ++ ops)).drop effects.length).filter (·.kind == EffectStartReady)).map (·.ready.task) = _
  simp only [List.drop_left, List.filter_append, hn, ho, List.nil_append, ops, readyEffects_tasks]

/-- The completion that made the task ready names its last role, without changing the task or its place. -/
example :
    let plan : LineStep := { (default : LineStep) with phase := Planning, role := Planner }
    let a : Task := { (default : Task) with
      id := "a", «at» := 1, state := TaskRunning, line := [plan] }
    let b : Task := { (default : Task) with
      id := "b", waitingForNeeds := true, state := TaskRunning, needs := ["a"], line := [plan] }
    let before : State := { (default : State) with tasks := [a, b], lastEffect := 20 }
    let after := { before with tasks := [{ a with state := TaskDone }, b] }
    let out := selectAfter before after []
    out.1 = { after with lastEffect := 21 } ∧
      out.2.map (fun f => (f.id, f.ready.act, f.ready.task, f.ready.completedTask, f.ready.completedRole)) =
        [(21, "prepare", "b", "a", Planner)] := by
  decide +kernel

/-- At this Go head the merge-gate pass admits the attester at a Ready selection, but does
not itself trigger a completion selection. The ordinary dependent still needs the merge. -/
example :
    let testing : LineStep := { (default : LineStep) with phase := Testing, role := Tester }
    let merging : LineStep := { (default : LineStep) with phase := Merging, role := Merger }
    let input : Task := { (default : Task) with
      id := "m", «at» := 1, state := TaskRunning, pullState := PullRequestOpen,
      line := [{ testing with implements := true }, merging] }
    let consumer : Task := { (default : Task) with
      id := "c", waitingForNeeds := true, state := TaskRunning, needs := ["m"], line := [testing] }
    let attester := { consumer with
      id := "t", line := [{ testing with attests := true }] }
    let before : State := { (default : State) with attests := true, tasks := [consumer, input, attester] }
    let next := { before with tasks := [consumer, { input with wait := WaitAttestation }, attester] }
    (selectAfter before next []).2 = [] ∧
      (selectReady next [] default).2.map (·.ready.task) = ["t"] := by
  decide +kernel

/-- At this Go head an unchanged, already-loaded merge triggers no completion selection.
A fresh on-main change selects the dependent. -/
example :
    let pr : PullRequest := { (default : PullRequest) with
      state := PullRequestMerged, task := "m", repo := "o/r", number := 12 }
    let input : Task := { (default : Task) with
      id := "m", state := TaskRunning, pullState := PullRequestMerged
      line := [{ (default : LineStep) with phase := Merging, role := Merger }] }
    let consumer : Task := { (default : Task) with
      id := "c", waitingForNeeds := true, state := TaskRunning, needs := ["m"] }
    let s : State := { (default : State) with tasks := [consumer, input], pullRequest := pr }
    let e := NewPullRequest 200 { (default : PullRequestEvent) with task := "m", pullRequest := pr }
    let before := { s with tasks := [consumer, { input with pullState := PullRequestOpen }] }
    (withReady (fun s _ => (s, [])) s e).2 = [] ∧
      (selectAfter before s []).2.map (fun f => (f.ready.task, f.ready.completedTask)) = [("c", "m")] := by
  decide +kernel

/-- A completion runs the qualified notice pass before preparing ready tasks. -/
example :
    let ref : TaskRef := ⟨"LEG-8", "b1@1", "build"⟩
    let a := { (default : Task) with id := "a", state := TaskRunning }
    let d := { (default : Task) with id := "d", state := TaskRunning, waitingForNeeds := true, qualified := [ref] }
    let e := { d with id := "e", qualified := [] }
    let before := { (default : State) with issue := "LEG-7", generation := 3, tasks := [a, d, e] }
    let after := { before with tasks := [{ a with state := TaskDone }, d, e] }
    let (next, effects) := selectAfter before after []
    effects.map (·.kind) = [EffectNotice, EffectStartReady] ∧
      next.told = [{ kind := "qualified-need-held", key := "LEG-7:3:d:LEG-8/build:b1@1" }] ∧
      (selectAfter before { after with told := next.told } []).2.map (·.kind) = [EffectStartReady] ∧
      (selectAfter before { after with tasks := [{ a with state := TaskDone }, e] } []).2.map (·.kind) =
        [EffectStartReady] := by
  decide +kernel

/-- A verifier holds ready selection even when the needed occurrence has passed with a head.
A place-zero task without the waiting flag is not at this ready door. -/
example :
    let ref : TaskRef := ⟨"LEG-8", "b1@1", "build"⟩
    let waiting := { (default : Task) with id := "d", state := TaskRunning, waitingForNeeds := true, qualified := [ref] }
    let ownVerifier := { (default : Task) with id := "v", state := TaskVerifying }
    let source := { (default : Task) with state := TaskPassed, passedHead := "pass" }
    let need : QualifiedTask := ⟨ref, source, true, true⟩
    let s := { (default : State) with generation := 3, tasks := [waiting], qualified := [need] }
    let request := { (default : Ready) with generation := 3, source := "qualified" }
    (ready { s with tasks := [waiting, ownVerifier] } request).2 = [] ∧
      (ready { s with tasks := [{ waiting with waitingForNeeds := false }] } request).2 = [] ∧
      (ready s request).2.map (fun f => (f.kind, f.ready.task)) = [(EffectStartReady, "d")] := by
  decide +kernel

end Workflow

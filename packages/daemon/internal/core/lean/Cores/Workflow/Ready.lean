import Cores.Workflow.Step

/-! The two ready doors and the ready operations appended after the workflow's inner transition. -/

namespace Workflow

def needLets (s : State) (t need : Task) : Bool :=
  if !merges need then isDone need || (s.attests && need.state == TaskPassed)
  else if taskAttestsInput s t need.id then isDone need || waitsAtMergeGate need || need.«at» > stepCount need
  else onMain need

def needsDone (s : State) (t : Task) : Bool :=
  t.needs.all fun id =>
    let (need, found) := taskOf s.tasks id
    found && !need.recordLeft && needLets s t need

def readyTasks (s : State) : List Task :=
  (s.tasks.filter fun t => t.waitingForNeeds && needsDone s t).mergeSort fun a b => compare a.id b.id != .gt

def restartWaits (needs : List String) : Bool := !needs.isEmpty

def readyHeld (s : State) (source : String) : Bool :=
  aTaskVerifies s.tasks || (s.ownState == "done" && (source == "pass" || source == "completion")) ||
    (s.ownState == "admitted" && source == "completion")

private def readyEffects (r : Ready) (opening : Bool) (last : Core.EffectID) : List Task → List Effect
  | [] => []
  | t :: ts =>
    let lost := t.firstStepAvailability == "lost"
    let op : ReadyOp := { (default : ReadyOp) with
      act := if lost then "stop" else "prepare"
      task := t.id, source := r.source, trigger := r.trigger
      completedTask := r.completedTask, completedRole := r.completedRole, cause := r.cause
      opening := !lost && opening }
    { (default : Effect) with id := last + 1, kind := EffectStartReady, ready := op } ::
      readyEffects r (lost && opening) (last + 1) ts

def selectReady (s : State) (effects : List Effect) (r : Ready) : State × List Effect :=
  let suffix := readyEffects r (r.source == "gate") s.lastEffect (readyTasks s)
  ({ s with lastEffect := s.lastEffect + Int64.ofNat suffix.length }, effects ++ suffix)

def ready (s : State) (r : Ready) : State × List Effect :=
  if r.generation != s.generation || readyHeld s r.source then (s, []) else selectReady s [] r

private def passedOrDone (t : Task) : Bool := t.state == TaskPassed || t.state == TaskDone

private def letsANewNeed (s next : State) (was need : Task) : Bool :=
  next.tasks.any fun t =>
    t.waitingForNeeds && t.needs.contains need.id && needLets next t need && !needLets s t was

private def firstCompletion (s next : State) : Option (Task × Task) :=
  next.tasks.foldl (fun (first : Option (Task × Task)) t =>
    if first.any (fun (old, _) => compare t.id old.id != .lt) then first
    else
      let was := (taskOf s.tasks t.id).1
      if (passedOrDone t && !passedOrDone was) || (merges t && onMain t && !onMain was) ||
          letsANewNeed s next was t then some (t, was)
      else first) none

def selectAfter (s next : State) (effects : List Effect) : State × List Effect :=
  if readyHeld next "completion" then (next, effects)
  else match firstCompletion s next with
    | none => (next, effects)
    | some (t, was) => selectReady next effects { (default : Ready) with
        generation := next.generation, source := "completion", completedTask := t.id
        completedRole := (stepAt was was.«at»).1.role
        cause := s!"task {t.id} passed its last step" }

def startJoins (t : Task) : Bool := !t.onIssueBranch || !t.needs.isEmpty

def readyFirstStart (s : State) (r : ReadyFirstStart) : State × List Effect := Id.run do
  let (t, found) := taskOf s.tasks r.task
  if r.generation != s.generation || !found || r.place < 1 || r.place > stepCount t then
    return (s, [])
  if r.origin == "restart" then
    let stands := if r.waiting then t.waitingForNeeds else t.state == TaskHeld
    if !stands || t.«at» != r.stoppedAt || t.pass != r.pass || restartWaits t.needs then
      return (s, [])
  else if !t.waitingForNeeds || !needsDone s t || readyHeld s r.source then
    return (s, [])
  let step := (stepAt t r.place).1
  let hold := r.source != "gate" && !s.openChildren.isEmpty && childrenAreTaskInputs s &&
    s.childrenWait.start == "" && openChildHolds step.phase
  let op : ReadyOp := { (default : ReadyOp) with
    act := if hold then "hold" else "start"
    task := t.id, origin := r.origin
    source := r.source, trigger := r.trigger, completedRole := r.completedRole, cause := r.cause
    opening := !hold && r.opening, stoppedAt := r.stoppedAt, waiting := r.waiting, pass := r.pass
    join := startJoins t
    children := if hold then s.openChildren else [] }
  let last := s.lastEffect + 1
  return ({ s with lastEffect := last }, [{ (default : Effect) with id := last, kind := EffectStartReady, ready := op }])

private def beforeMerge (s : State) (e : Event) : State :=
  let p := e.pullRequest
  if e.kind != EventPullRequest || !mergedToMain p.pullRequest || !s.ownsPullRequest p.pullRequest then s
  else
    let (i, found) := taskIndex s.tasks p.task
    let t := s.tasks.getD i default
    if !found || !onMainByOwnPullRequest t then s
    else { s with tasks := putTask s.tasks i { t with pullState := PullRequestOpen } }

/-- Adds the outer ready doors to an inner workflow transition, including those used by the fault comparisons. -/
def withReady (stepFn : State → Event → State × List Effect) (s : State) (e : Event) : State × List Effect :=
  if e.kind == EventReady then ready s e.ready
  else if e.kind == EventReadyFirstStart then readyFirstStart s e.firstStart
  else
    let (next, effects) := stepFn s e
    selectAfter (beforeMerge s e) next effects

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

/-- Selection appends only ready operations, advances the effect counter once per operation, and
keeps the entire state produced by the inner transition apart from that counter. -/
theorem selectAfter_frame (s next : State) (effects : List Effect) :
    ∃ suffix : List Effect,
      selectAfter s next effects =
        ({ next with lastEffect := next.lastEffect + Int64.ofNat suffix.length }, effects ++ suffix) ∧
      ∀ f ∈ suffix, f.kind = EffectStartReady := by
  unfold selectAfter
  split
  · exact ⟨[], by simp, by simp⟩
  · split
    · exact ⟨[], by simp, by simp⟩
    · exact ⟨_, rfl, readyEffects_kind _ _ _ _⟩

private theorem readyEffects_tasks (r : Ready) (opening : Bool) (last : Core.EffectID) (ts : List Task) :
    (readyEffects r opening last ts).map (·.ready.task) = ts.map (·.id) := by
  induction ts generalizing opening last with
  | nil => rfl
  | cons t ts ih => simp [readyEffects, ih]

/-- The ready effects name exactly the selected tasks in task key order. -/
theorem selectReady_tasks (s : State) (effects : List Effect) (r : Ready) :
    ((selectReady s effects r).2.drop effects.length).map (·.ready.task) = (readyTasks s).map (·.id) := by
  unfold selectReady
  simp only [List.drop_left, readyEffects_tasks]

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

/-- A merge-gate pass starts the attester, but the ordinary dependent still needs the merge. -/
example :
    let testing : LineStep := { (default : LineStep) with phase := Testing, role := Tester }
    let merging : LineStep := { (default : LineStep) with phase := Merging, role := Merger }
    let input : Task := { (default : Task) with
      id := "m", «at» := 1, state := TaskRunning, pullState := PullRequestOpen, line := [testing, merging] }
    let consumer : Task := { (default : Task) with
      id := "c", waitingForNeeds := true, state := TaskRunning, needs := ["m"], line := [testing] }
    let attester := { consumer with
      id := "t", attestationTargets := some ["m"], line := [{ testing with attests := true }] }
    let before : State := { (default : State) with attests := true, tasks := [consumer, input, attester] }
    let next := { before with tasks := [consumer, { input with wait := WaitAttestation }, attester] }
    (selectAfter before next []).2.map (fun f => (f.ready.task, f.ready.completedTask)) = [("t", "m")] := by
  decide +kernel

/-- The loader has already recorded the merge; the event still starts the ordinary dependent. -/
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
    (withReady (fun s _ => (s, [])) s e).2.map (fun f => (f.ready.task, f.ready.completedTask)) = [("c", "m")] ∧
      (selectAfter s s []).2 = [] ∧
      (withReady (fun s _ => (s, [])) { s with ownState := "admitted" } e).2 = [] ∧
      (withReady (fun s _ => (s, [])) s
        (NewPullRequest 200 { (default : PullRequestEvent) with task := "m", pullRequest := { pr with number := 13 } })).2 =
        [] := by
  decide +kernel

/-- Each local need must let the task start; adding an unfinished second need blocks both doors. -/
example :
    let line := [{ (default : LineStep) with phase := Planning, role := Planner }]
    let a : Task := { (default : Task) with id := "a", state := TaskDone }
    let b : Task := { (default : Task) with id := "b", state := TaskRunning }
    let t : Task := { (default : Task) with
      id := "t", line, state := TaskRunning, waitingForNeeds := true, needs := ["a"], onIssueBranch := true }
    let s : State := { (default : State) with generation := 3, tasks := [a, b, t] }
    let blocked := { s with tasks := [a, b, { t with needs := ["a", "b"] }] }
    let r := NewReady 200 { (default : Ready) with generation := 3, source := "version" }
    let first := NewReadyFirstStart 210 { (default : ReadyFirstStart) with
      generation := 3, source := "version", task := "t", place := 1 }
    (stepWithReady s r).2.map (·.ready.act) = ["prepare"] ∧
      (stepWithReady s first).2.map (fun f => (f.ready.act, f.ready.join)) = [("start", true)] ∧
      (stepWithReady blocked r).2 = [] ∧ (stepWithReady blocked first).2 = [] := by
  decide +kernel

/-- A restart matches the stopped place and pass; the ordinary door does not move a stopped task. -/
example :
    let line := [{ (default : LineStep) with phase := Planning, role := Planner }]
    let t : Task := { (default : Task) with
      id := "t", line, «at» := 1, pass := 2, state := TaskHeld, onIssueBranch := true }
    let s : State := { (default : State) with generation := 3, tasks := [t] }
    let r : ReadyFirstStart := { (default : ReadyFirstStart) with
      generation := 3, source := "restart", origin := "restart", task := "t", place := 1, stoppedAt := 1, pass := 2 }
    (stepWithReady s (NewReadyFirstStart 200 r)).2.map (fun f => (f.ready.act, f.ready.join)) = [("start", false)] ∧
      (stepWithReady s (NewReadyFirstStart 200 { r with pass := 1 })).2 = [] ∧
      (stepWithReady s (NewReadyFirstStart 200 { r with origin := "" })).2 = [] := by
  decide +kernel

end Workflow

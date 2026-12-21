import Cores.Workflow.CrossNeeds.Readiness
import Cores.Workflow.CrossNeeds.WaitGraph

namespace Workflow.CrossNeeds

structure ReportRef where
  task : TaskRef
  report : String
  deriving DecidableEq, BEq, Repr

structure PlanTask where
  task : Task
  availability : Availability := .active
  parent : Option TaskRef := none
  groups : List (List String) := []
  /-- `some` selects the sub-owner path, whose work passes when its selected parts are done. -/
  parts : Option (List TaskRef) := none
  explicitMerge : Bool := false
  /-- Exact own/input attester report positions that this task waits for, resolved before graph
  construction, including reports from a different task of the same repository. -/
  attesterReports : List ReportRef := []
  deriving DecidableEq, BEq, Repr

abbrev Composition := List PlanTask

def mergesByItself (tasks : Composition) (row : PlanTask) : Bool :=
  row.explicitMerge || (row.parent.isNone && !tasks.any fun consumer =>
    decide (consumer.task.selected.task ≠ row.task.selected.task) &&
    consumer.task.needs.any fun need => decide (need.task = row.task.selected.task))

theorem default_merge_exact (tasks : Composition) (row : PlanTask) :
    mergesByItself tasks row = true ↔ row.explicitMerge = true ∨ row.parent = none ∧
      ¬ ∃ consumer ∈ tasks, consumer.task.selected.task ≠ row.task.selected.task ∧
        ∃ need ∈ consumer.task.needs, need.task = row.task.selected.task := by
  simp [mergesByItself, List.any_eq_true]

private def planTaskOf (tasks : Composition) (ref : TaskRef) : Option PlanTask :=
  tasks.find? fun row => decide (row.task.selected.task = ref)

inductive Event where
  | start (task : TaskRef)
  | report (ref : ReportRef)
  | lastPass (task : TaskRef)
  | finish (task : TaskRef)
  | ownMerge (task : TaskRef)
  | done (task : TaskRef)
  deriving DecidableEq, BEq, Repr

private def reportWaits (ref : TaskRef) : List Event → List (List String) → List (Event × Event)
  | _, [] => []
  | prior, reports :: rest =>
    let events := reports.map fun report => Event.report ⟨ref, report⟩
    (events.flatMap fun event => prior.map (event, ·)) ++ reportWaits ref events rest

private def lastGroup (ref : TaskRef) (groups : List (List String)) : List Event :=
  (groups.getLast?).getD [] |>.map fun report => .report ⟨ref, report⟩

private def needEvent (tasks : Composition) (consumer : Task) (need : SelectedRef) : Event :=
  let own := (planTaskOf tasks need.task).any (mergesByItself tasks)
  match requiredMilestone own (attestsTask consumer.attests need.task) with
  | .lastPass => .lastPass need.task
  | .ownMain => .ownMerge need.task

private def taskWaits (tasks : Composition) (row : PlanTask) : List (Event × Event) :=
  let ref := row.task.selected.task
  let to (waiting : Event) (deps : List Event) := deps.map (waiting, ·)
  let needed := row.task.needs.map (needEvent tasks row.task)
  let merges := mergesByItself tasks row
  to (.start ref) ((row.parent.toList.map Event.start) ++ needed) ++
  reportWaits ref [.start ref] row.groups ++
  to (.lastPass ref) (match row.parts with
    | some parts => .start ref :: parts.map Event.done
    | none => lastGroup ref row.groups) ++
  to (.finish ref) (.lastPass ref :: (row.attesterReports.map Event.report) ++
    (row.task.attests.filter fun target => decide (target ≠ ref)).map Event.done) ++
  (if merges then to (.ownMerge ref) (.finish ref :: row.task.needs.map (fun n => .done n.task)) else []) ++
  [(.done ref, if merges then .ownMerge ref else .finish ref)]

/-- Edges point from the event that waits to the event it requires. Task order is by permanent
qualified key; group and report order come from the selected plans. -/
def waitGraph (tasks : Composition) : WaitGraph.Graph Event :=
  (tasks.mergeSort fun a b => compare a.task.selected.task b.task.selected.task != .gt).flatMap
    (taskWaits tasks)

inductive Validation where
  | accepted
  | invalidReference (consumer source : TaskRef)
  | duplicateTask (task : TaskRef)
  | invalidTask (task : TaskRef)
  | cycle (root : Event) (tail : List Event)
  deriving DecidableEq, BEq, Repr

def Validation.isCycle : Validation → Bool
  | .cycle .. => true
  | _ => false

private def readable (tasks : Composition) (ref : TaskRef) : Option PlanTask :=
  (planTaskOf tasks ref).filter fun row => decide (row.availability = .active)

private def validReport (tasks : Composition) (consumer : PlanTask) (report : ReportRef) : Bool :=
  (readable tasks report.task).any fun row =>
    decide (row.task.repository = consumer.task.repository) &&
    row.groups.any fun reports => decide (report.report ∈ reports)

private def checkTask (tasks : Composition) (row : PlanTask) : Option Validation :=
  let ref := row.task.selected.task
  let reports := row.groups.flatten
  if row.groups.any List.isEmpty || (row.parts.isNone && row.groups.isEmpty) ||
      reports.any (fun report => decide (reports.count report > 1)) then
    some (.invalidTask ref)
  else
    let refs := row.parent.toList ++ row.parts.getD [] ++ row.task.attests
    match row.task.needs.find? (fun need => !(readable tasks need.task).any (fun t =>
      decide (t.task.selected = need))) with
    | some need => some (.invalidReference ref need.task)
    | none =>
      match refs.find? (fun r => (readable tasks r).isNone) with
      | some missing => some (.invalidReference ref missing)
      | none =>
        (row.attesterReports.find? fun report => !validReport tasks row report).map
          (fun report => .invalidReference ref report.task)

private def checkComposition (tasks : Composition) : Option Validation :=
  let ordered := tasks.mergeSort fun a b => compare a.task.selected.task b.task.selected.task != .gt
  let refs := ordered.map (·.task.selected.task)
  match refs.find? (fun ref => decide (refs.count ref > 1)) with
  | some dup => some (.duplicateTask dup)
  | none => ordered.findSome? (checkTask tasks)

def validate (tasks : Composition) : Validation :=
  match checkComposition tasks with
  | some refusal => refusal
  | none =>
    match WaitGraph.validate (waitGraph tasks) with
    | .acyclic _ => .accepted
    | .cycle c => .cycle c.root c.tail

private theorem checkTask_refusal (tasks : Composition) (row : PlanTask) {x : Validation}
    (h : checkTask tasks row = some x) : x ≠ .accepted ∧ ∀ root tail, x ≠ .cycle root tail := by
  unfold checkTask at h
  split at h
  · cases h; simp
  · split at h
    · cases h; simp
    · split at h
      · cases h; simp
      · obtain ⟨_, _, rfl⟩ := Option.map_eq_some_iff.mp h
        simp

private theorem checks_refusal (tasks : Composition) {x : Validation}
    (h : checkComposition tasks = some x) : x ≠ .accepted ∧ ∀ root tail, x ≠ .cycle root tail := by
  unfold checkComposition at h
  split at h
  · cases h; simp
  · obtain ⟨row, _, hr⟩ := List.exists_of_findSome?_eq_some h
    exact checkTask_refusal tasks row hr

theorem accepted_acyclic (tasks : Composition) (h : validate tasks = .accepted) :
    WaitGraph.Acyclic (waitGraph tasks) := by
  cases hc : checkComposition tasks with
  | some x => exact ((checks_refusal tasks hc).1 (by simpa [validate, hc] using h)).elim
  | none =>
    cases hg : WaitGraph.validate (waitGraph tasks) with
    | acyclic proof => exact proof
    | cycle c => simp [validate, hc, hg] at h

theorem refused_cycle_real (tasks : Composition) (root : Event) (tail : List Event)
    (h : validate tasks = .cycle root tail) :
    tail ≠ [] ∧ WaitGraph.Walk (waitGraph tasks) root tail root := by
  cases hc : checkComposition tasks with
  | some x => exact ((checks_refusal tasks hc).2 root tail (by simpa [validate, hc] using h)).elim
  | none =>
    cases hg : WaitGraph.validate (waitGraph tasks) with
    | acyclic proof => simp [validate, hc, hg] at h
    | cycle c =>
      have he : Validation.cycle c.root c.tail = .cycle root tail := by simpa [validate, hc, hg] using h
      obtain ⟨rfl, rfl⟩ := Validation.cycle.inj he
      exact ⟨c.nonempty, c.walk⟩

structure StoredComposition where
  selected : Composition
  starts : List TaskRef
  deriving DecidableEq, BEq, Repr

/-- Registration changes the selection only after checking the whole candidate. Starts are a
separate transition; a refused candidate cannot release any starts. -/
def activate (s : StoredComposition) (candidate : Composition) : StoredComposition :=
  if validate candidate = .accepted then { s with selected := candidate } else s

theorem refused_activation_unchanged (s : StoredComposition) (candidate : Composition)
    (h : validate candidate ≠ .accepted) : activate s candidate = s := by
  simp [activate, h]

end Workflow.CrossNeeds

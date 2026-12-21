import Cores.Workflow.CrossNeeds.Readiness
import Cores.Workflow.CrossNeeds.WaitGraph

namespace Workflow.CrossNeeds

structure ReportRef where
  task : TaskRef
  report : String
  deriving DecidableEq, BEq, Repr

structure Report where
  id : String
  attests : List TaskRef := []
  deriving DecidableEq, BEq, Repr

/-- Selected executable work in the one supported parent-child composition. Alias, version,
execution scope, and each report's attested work are resolved by the plan loader. -/
structure PlanTask where
  selected : SelectedRef
  repository : String
  needs : List SelectedRef := []
  availability : Availability := .active
  groups : List (List Report) := []
  /-- `some` selects the sub-owner path, whose work passes when its selected parts are done. -/
  parts : Option (List TaskRef) := none
  explicitMerge : Bool := false
  deriving DecidableEq, BEq, Repr

abbrev Composition := List PlanTask

def PlanTask.toTask (row : PlanTask) : Task :=
  ⟨row.selected, row.repository, row.needs,
    (row.groups.flatten.flatMap (·.attests)).eraseDups⟩

private def parentsOf (tasks : Composition) (child : TaskRef) : List TaskRef :=
  tasks.filterMap fun row =>
    if (row.parts.getD []).contains child then some row.selected.task else none

def mergesByItself (tasks : Composition) (row : PlanTask) : Bool :=
  row.explicitMerge || ((parentsOf tasks row.selected.task).isEmpty && !tasks.any fun consumer =>
    decide (consumer.selected.task ≠ row.selected.task) &&
    consumer.needs.any fun need => decide (need.task = row.selected.task))

theorem default_merge_exact (tasks : Composition) (row : PlanTask) :
    mergesByItself tasks row = true ↔ row.explicitMerge = true ∨
      (parentsOf tasks row.selected.task) = [] ∧
      ¬ ∃ consumer ∈ tasks, consumer.selected.task ≠ row.selected.task ∧
        ∃ need ∈ consumer.needs, need.task = row.selected.task := by
  simp [mergesByItself, List.any_eq_true]

private def planTaskOf (tasks : Composition) (ref : TaskRef) : Option PlanTask :=
  tasks.find? fun row => decide (row.selected.task = ref)

/-- Visit each qualified task at most once. The selected composition bounds both closures:
from a part to its containing tasks, and from needs to their own needs and parts. -/
private def closure (next : TaskRef → List TaskRef) : Nat → List TaskRef → List TaskRef → List TaskRef
  | 0, visited, _ => visited
  | fuel + 1, visited, frontier =>
    let fresh := frontier.eraseDups.filter fun ref => !visited.contains ref
    if fresh.isEmpty then visited
    else closure next fuel (fresh ++ visited) (fresh.flatMap next)

def buildsOn (tasks : Composition) (task : TaskRef) : List TaskRef :=
  let needsOf := fun ref => (planTaskOf tasks ref).toList.flatMap fun row => row.needs.map (·.task)
  let ancestors := closure (parentsOf tasks) tasks.length [] [task]
  closure (fun ref => needsOf ref ++ ((planTaskOf tasks ref).bind (·.parts)).getD [])
    tasks.length [] (ancestors.flatMap needsOf)

inductive Event where
  | start (task : TaskRef)
  | report (ref : ReportRef)
  | lastPass (task : TaskRef)
  | finish (task : TaskRef)
  | ownMerge (task : TaskRef)
  | done (task : TaskRef)
  deriving DecidableEq, BEq, Repr

private def reportWaits (ref : TaskRef) : List Event → List (List Report) → List (Event × Event)
  | _, [] => []
  | prior, reports :: rest =>
    let events := reports.map fun report => Event.report ⟨ref, report.id⟩
    (events.flatMap fun event => prior.map (event, ·)) ++ reportWaits ref events rest

private def lastGroup (ref : TaskRef) (groups : List (List Report)) : List Event :=
  (groups.getLast?).getD [] |>.map fun report => .report ⟨ref, report.id⟩

private def needEvent (tasks : Composition) (consumer : Task) (need : SelectedRef) : Event :=
  let own := (planTaskOf tasks need.task).any (mergesByItself tasks)
  match requiredMilestone own (attestsTask consumer.attests need.task) with
  | .lastPass => .lastPass need.task
  | .ownMain => .ownMerge need.task

private def taskWaits (tasks : Composition) (reports : List (ReportRef × List TaskRef))
    (row : PlanTask) : List (Event × Event) :=
  let ref := row.selected.task
  let task := row.toTask
  let to (waiting : Event) (deps : List Event) := deps.map (waiting, ·)
  let needed := task.needs.map (needEvent tasks task)
  let merges := mergesByItself tasks row
  let work := ref :: buildsOn tasks ref
  let attesterReports := reports.filterMap fun (report, targets) =>
    if targets.any work.contains then some (Event.report report) else none
  to (.start ref) (((parentsOf tasks ref).map Event.start) ++ needed) ++
  reportWaits ref [.start ref] row.groups ++
  to (.lastPass ref) (match row.parts with
    | some parts => .start ref :: parts.map Event.done
    | none => lastGroup ref row.groups) ++
  to (.finish ref) (.lastPass ref :: attesterReports ++
    (task.attests.filter fun target => decide (target ≠ ref)).map Event.done) ++
  (if merges then to (.ownMerge ref) (.finish ref :: task.needs.map (fun n => .done n.task)) else []) ++
  [(.done ref, if merges then .ownMerge ref else .finish ref)]

private def mergeRows : Nat → Composition → Composition → Composition
  | _, [], ys => ys
  | _, xs, [] => xs
  | 0, xs, ys => xs ++ ys
  | fuel + 1, x :: xs, y :: ys =>
    if compare x.selected.task y.selected.task == .gt then
      y :: mergeRows fuel (x :: xs) ys
    else x :: mergeRows fuel xs (y :: ys)

-- Structural recursion lets the kernel evaluate the diagnostics of concrete selections.
-- Each split shrinks both lists; a merge consumes one row per unit of its combined length.
private def orderRows : Nat → Composition → Composition
  | _, [] => []
  | _, [row] => [row]
  | 0, xs => xs
  | fuel + 1, x :: y :: rest =>
    let xs := x :: y :: rest
    let length := xs.length
    let (left, right) := xs.splitAt (length / 2)
    mergeRows length (orderRows fuel left) (orderRows fuel right)

private def orderedTasks (tasks : Composition) : Composition :=
  orderRows tasks.length tasks

/-- Edges point from the event that waits to the event it requires. Containment edges and report
waits come from the same selected parts and report declarations, not separate, lossy lists. -/
def waitGraph (tasks : Composition) : WaitGraph.Graph Event :=
  let ordered := orderedTasks tasks
  let reports := ordered.flatMap fun row => row.groups.flatten.map fun report =>
    (ReportRef.mk row.selected.task report.id, report.attests)
  ordered.flatMap (taskWaits ordered reports)

inductive Invalid where
  | reference (consumer source : TaskRef)
  | need (consumer : TaskRef) (source : SelectedRef)
  | attestedWork (report : ReportRef) (target : TaskRef)
  | duplicateTask (task : TaskRef)
  | invalidTask (task : TaskRef)
  deriving DecidableEq, BEq, Repr

inductive Validation where
  | accepted
  | invalid (reason : Invalid)
  | cycle (root : Event) (tail : List Event)
  deriving DecidableEq, BEq, Repr

def Validation.isCycle : Validation → Bool
  | .cycle .. => true
  | _ => false

private def readable (tasks : Composition) (ref : TaskRef) : Option PlanTask :=
  (planTaskOf tasks ref).filter fun row => decide (row.availability = .active)

private def checkTask (tasks : Composition) (row : PlanTask) : Option Invalid :=
  let ref := row.selected.task
  let reports := row.groups.flatten
  let ids := reports.map (·.id)
  if row.groups.any List.isEmpty || decide (row.parts.isNone ≠ !row.groups.isEmpty) ||
      ids.any (fun id => decide (ids.count id > 1)) || decide ((parentsOf tasks ref).length > 1) then
    some (.invalidTask ref)
  else
    match row.needs.find? (fun need => !(readable tasks need.task).any (fun t =>
      decide (t.selected = need))) with
    | some need => some (.need ref need)
    | none =>
      match (row.parts.getD []).find? (fun r => (readable tasks r).isNone) with
      | some missing => some (.reference ref missing)
      | none => reports.findSome? fun report =>
        (report.attests.find? fun target => !(readable tasks target).any (fun src =>
          decide (src.repository = row.repository) &&
          (decide (target = ref) || row.needs.any (fun n => decide (n.task = target))))).map
          (Invalid.attestedWork ⟨ref, report.id⟩)

private def checkComposition (tasks : Composition) : Option Invalid :=
  let ordered := orderedTasks tasks
  let refs := ordered.map (·.selected.task)
  match refs.find? (fun ref => decide (refs.count ref > 1)) with
  | some dup => some (.duplicateTask dup)
  | none => ordered.findSome? (checkTask tasks)

def validate (tasks : Composition) : Validation :=
  match checkComposition tasks with
  | some reason => .invalid reason
  | none =>
    match WaitGraph.validate (waitGraph tasks) with
    | .acyclic _ => .accepted
    | .cycle c => .cycle c.root c.tail

theorem accepted_acyclic (tasks : Composition) (h : validate tasks = .accepted) :
    WaitGraph.Acyclic (waitGraph tasks) := by
  cases hc : checkComposition tasks with
  | some reason => simp [validate, hc] at h
  | none =>
    cases hg : WaitGraph.validate (waitGraph tasks) with
    | acyclic proof => exact proof
    | cycle c => simp [validate, hc, hg] at h

theorem refused_cycle_real (tasks : Composition) (root : Event) (tail : List Event)
    (h : validate tasks = .cycle root tail) :
    tail ≠ [] ∧ WaitGraph.Walk (waitGraph tasks) root tail root := by
  cases hc : checkComposition tasks with
  | some reason => simp [validate, hc] at h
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

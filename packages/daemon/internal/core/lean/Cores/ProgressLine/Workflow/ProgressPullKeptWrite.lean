import Cores.ProgressLine.Workflow.ProgressPullKeptEngine
import Cores.ProgressLine.Workflow.ProgressWrites

namespace ProgressLine
open _root_.Workflow

/-!
# `MergerKept` over every engine write (INFRA-6532)

`write_mergerKept`: every engine write (`EngineWrite`, `Fact.lean`) from a state that keeps `PullKept`, with distinct
task ids, to one whose lines name their merges (`MergeRoles`, the loader's contract `PullLoaded` reads after each write)
keeps `MergerKept`. A write keeps the pull request's state, the tasks that run at a merge and the completions of their
merger's rows, or writes the row of the task a move enters afresh (`clearHandoff`), or leaves no task running at a merge
(the end of every task, a new generation, a first start, a join's start at place 1), or reads rows the record held
(`rowWrite`, `replan`, `readmitCarried`, `startRun`, a sign-off taken: a sublist or a copy of the input's rows), or
clears every row's completion (`treeClear`), or writes a pull request the record holds where a task runs at its merge
(`gitHub`: `GitHubKeepsOwn`); the review handler and the round's settle are the walk (`KeepsPQ`,
`ProgressPullKeptEngine.lean`).
-/

namespace Workflow

open DoneOnly PassedNoMerge Progress PullKeptWalk

namespace PullKeptWrite

/-! ## Rows -/

theorem rowOf_mem : ∀ {l : List Row} {task : String} {p : Int64} {role : String},
    (rowOf l task p role).2 = true → (rowOf l task p role).1 ∈ l
  := by sorry

/-- A completed row read of rows each of which stands, with its key and its completion, among sorted rows: the same
completion there. -/
theorem completed_of_sub {rows rows' : List Row} (hs : Heads.RowsSorted rows)
    (hsub : ∀ w ∈ rows', ∃ v ∈ rows, v.task = w.task ∧ v.place = w.place ∧ v.role = w.role ∧ v.completed = w.completed)
    {task : String} {p : Int64} {role : String} (h : (rowAt rows' task p role).completed ≠ 0) :
    (rowAt rows task p role).completed ≠ 0 := by sorry

theorem sub_of_mem {rows rows' : List Row} (h : ∀ w ∈ rows', w ∈ rows) :
    ∀ w ∈ rows', ∃ v ∈ rows, v.task = w.task ∧ v.place = w.place ∧ v.role = w.role ∧ v.completed = w.completed := by sorry

/-- No row of a list holds a key: `rowOf` finds none. -/
theorem rowOf_none_of {task : String} {p : Int64} {role : String} : ∀ {l : List Row},
    (∀ w ∈ l, (w.task == task && w.place == p && w.role == role) = false) → (rowOf l task p role).2 = false
  := by sorry

/-- The rows a filter leaves of no key hold no row of a key it drops. -/
theorem rowAt_filterOut_completed (rows : List Row) (task : String) (p : Int64) (role : String) :
    (rowAt (rows.filter fun w => !(w.task == task && w.place == p && w.role == role)) task p role).completed = 0 := by sorry

/-- A fresh row of no completion leaves its key with none. -/
theorem rowAt_putFresh_self {rows : List Row} {w : Row} (hw : w.completed = 0) :
    (rowAt (putFresh rows w) w.task w.place w.role).completed = 0 := by sorry

/-- A fresh row of no completion completes no key: every completion of the rows it leaves is one of the rows'. -/
theorem completed_putFresh {rows : List Row} {w : Row} (hs : Heads.RowsSorted rows) (hw : w.completed = 0)
    {task : String} {p : Int64} {role : String} (h : (rowAt (putFresh rows w) task p role).completed ≠ 0) :
    (rowAt rows task p role).completed ≠ 0 := by sorry

/-- Rows each of which clears its completion complete no key. -/
theorem rowAt_cleared {rows : List Row} (h : ClearedRows rows) (task : String) (p : Int64) (role : String) :
    (rowAt rows task p role).completed = 0 := by sorry

/-! ## The clear of a handoff -/

theorem clearHandoff_tasks (s : State) (i : Nat) : (clearHandoff s i).tasks = s.tasks := by sorry

theorem clearHandoff_pullRequest (s : State) (i : Nat) : (clearHandoff s i).pullRequest = s.pullRequest := by sorry

/-- The clear of a handoff completes no key: it writes the step's row afresh, of no completion. -/
theorem clearHandoff_rows {s : State} {i : Nat} (hs : Heads.RowsSorted s.rows) {task : String} {p : Int64}
    {role : String} (h : (rowAt (clearHandoff s i).rows task p role).completed ≠ 0) :
    (rowAt s.rows task p role).completed ≠ 0 := by sorry

/-- A completed row is held (`handoffHeld`). -/
theorem handoffHeld_of_completed {r : Row} (h : r.completed ≠ 0) : handoffHeld r = true := by sorry

/-- The clear of the handoff of a task at a step of a working role leaves that step's row with no completion. -/
theorem clearHandoff_self {s : State} {i : Nat} (h1 : (stepAt (taskAt s i) (taskAt s i).«at»).1.role ≠ "")
    (h2 : (stepAt (taskAt s i) (taskAt s i).«at»).1.role ≠ Architect) :
    (rowAt (clearHandoff s i).rows (taskAt s i).id (taskAt s i).«at»
      (stepAt (taskAt s i) (taskAt s i).«at»).1.role).completed = 0 := by sorry

/-! ## Tasks -/

/-- A task at place 0 stands at no merge. -/
theorem phaseAt_zero {t : Task} (h : t.«at» = 0) : phaseAt t ≠ Merging := by sorry

/-- A task at place 1 stands at its line's first step, which is no merge where the line does not start with one. -/
theorem phaseAt_one {t : Task} (hl : (t.line.getD 0 default).phase ≠ Merging) (h : t.«at» = 1) :
    phaseAt t ≠ Merging := by sorry

/-- A task whose step at its place is a merge steps there. -/
theorem stepAt_ok_of_merging {t : Task} (h : phaseAt t = Merging) : (stepAt t t.«at»).2 = true := by sorry

theorem mergerKept_congr {s s' : State} (ht : s.tasks = s'.tasks) (hr : s.rows = s'.rows)
    (hp : s.pullRequest.state = s'.pullRequest.state) (h : MergerKept s') : MergerKept s := by sorry

/-- `MergerKept` of a write that keeps the pull request's state, each task it holds running at a merge of a task of the
input with its id, place, state and line, and the completions of the merger's rows at the input's. -/
theorem mk_of {s s' : State} (hK : MergerKept s) (hp : s'.pullRequest.state = s.pullRequest.state)
    (hrows : ∀ task p, (rowAt s'.rows task p Merger).completed ≠ 0 → (rowAt s.rows task p Merger).completed ≠ 0)
    (ht : ∀ u ∈ s'.tasks, u.state = TaskRunning → phaseAt u = Merging →
      ∃ v ∈ s.tasks, v.id = u.id ∧ v.«at» = u.«at» ∧ v.state = u.state ∧ v.line = u.line) : MergerKept s' := by sorry

/-- The tasks of a write of one task with the id, place, state and line of the task there. -/
theorem tasks_withTask_same {s : State} {i : Nat} {T : Task}
    (hT : T.id = (taskAt s i).id ∧ T.«at» = (taskAt s i).«at» ∧ T.state = (taskAt s i).state ∧
      T.line = (taskAt s i).line) :
    ∀ u ∈ (withTask s i T).tasks, u.state = TaskRunning → phaseAt u = Merging →
      ∃ v ∈ s.tasks, v.id = u.id ∧ v.«at» = u.«at» ∧ v.state = u.state ∧ v.line = u.line := by sorry

/-- Tasks each of a task of the input index by index, with its id, place, state and line. -/
theorem tasks_pointwise {l l' : List Task} (hlen : l'.length = l.length)
    (hk : ∀ k, k < l.length → (l'.getD k default).id = (l.getD k default).id ∧
      (l'.getD k default).«at» = (l.getD k default).«at» ∧ (l'.getD k default).state = (l.getD k default).state ∧
      (l'.getD k default).line = (l.getD k default).line) :
    ∀ u ∈ l', u.state = TaskRunning → phaseAt u = Merging →
      ∃ v ∈ l, v.id = u.id ∧ v.«at» = u.«at» ∧ v.state = u.state ∧ v.line = u.line := by sorry

/-- A merge a task stands at is the merger's step. -/
theorem role_of_merging {t : Task} (hM : ∀ st ∈ t.line, st.phase = Merging → st.role = Merger ∧ st.attests = false)
    (hN : t.line.length < 2 ^ 62) (h : phaseAt t = Merging) : (stepAt t t.«at»).1.role = Merger := by sorry

/-! ## A version of the plan -/

/-- A version keeps a started task's place within its line where the line changes, so the task stands at the step it
stood at, or at no step. -/
theorem replan_phase {t u : Task} (heq : u = { t with line := u.line }) (hpre : t.line <+: u.line)
    (hN : u.line.length < 2 ^ 62) (hle : u.line ≠ t.line → t.«at» ≤ Int64.ofNat t.line.length)
    (h : phaseAt u = Merging) : phaseAt t = Merging := by sorry

/-! ## Every engine write -/

set_option maxHeartbeats 800000 in
/-- **Every engine write keeps `MergerKept`**, from a state that keeps `PullKept` with distinct task ids, to one whose
lines name their merges. -/
theorem write_mergerKept {s s' : State} {Q R : List (String × Int64)} (hw : EngineWrite s s' Q R)
    (hK : PullKept s) (hN : (s.tasks.map (·.id)).Nodup) (hM' : MergeRoles s') : MergerKept s' := by sorry

end PullKeptWrite

end Workflow


end ProgressLine

import Cores.Workflow.Step

/-!
# The issue the design rows' examples run on

Issue `LEG-7`, generation 3, owned by its architect, with one plan task or a few. Each example of
`Rows/*.lean` builds its state from these and runs `Workflow.step` on it with `decide`.
-/

namespace Workflow.Rows.Fixtures

open Workflow

def owner : String := "LEG-7/architect"

/-- A step of the line: its phase, role and claim, whether it is of the type implementation and
whether it attests, and its type. -/
def lineStep (phase : Phase) (role : String) (implements attests : Bool) (type : String) : LineStep :=
  { (default : LineStep) with phase, role, claim := "LEG-7/" ++ role, implements, attests, type }

def coder : LineStep := lineStep StepPhase "coder" true false TypeImplementation
def fixer : LineStep := lineStep StepPhase "fixer" true false TypeImplementation
def implementer : LineStep := lineStep Implementing Implementer true false TypeImplementation
def tester : LineStep := lineStep Testing Tester false true TypeTesting
def outliner : LineStep := lineStep StepPhase "outliner" false false TypePlanning

/-- Task `id` running at `at_` of `line`. -/
def task (id : String) (line : List LineStep) (at_ : Int64) : Task :=
  { (default : Task) with id, line, «at» := at_, state := TaskRunning }

/-- The given run of `role`'s step at `place` of task `id`, entry `entry`. -/
def run (id : String) (place : Int64) (role : String) (entry : Int64) : Run :=
  { (default : Run) with task := id, place, role, claim := "LEG-7/" ++ role, entry, given := true }

/-- Issue `LEG-7` at generation 3 with `tasks` and `runs`. -/
def issue (tasks : List Task) (runs : List Run) : State :=
  { (default : State) with issue := "LEG-7", tree := "LEG-7", generation := 3, owner, tasks, runs }

/-- `role`'s report on task `id`, entry `entry`, at head `h2`, with `verdict`, naming no step to
return to. -/
def reportOf (key role id : String) (entry : Int64) (verdict summary : String) : Report :=
  { (default : Report) with
    key, claim := "LEG-7/" ++ role, role, task := id, generation := 3, serving := 3, entry, commit := "h2",
    verdict, summary }

end Workflow.Rows.Fixtures

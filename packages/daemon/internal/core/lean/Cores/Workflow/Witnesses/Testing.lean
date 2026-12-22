import Cores.Workflow.TestingRules

/-!
# Concrete runs of the testing decision

The fixtures the `Faults/Testing*.lean` modules run the copy and each plant on. Task `a` runs at its one step, a
testing step of `Tester`; its pull request is open at `h9`. `waiting` holds its tester's report taken at 100 on record
`rec`, serial 3, tested head `h1`, no verdict, so it waits on the check states (`TestingRules.Waits`); `started` holds
the same row before the report (Completed 0, no serial), and `rowNoHead` the waiting row with no tested head. The
states held at a head are `entry head fence checks`; `waitA` is the wait of the report at `h1`.
-/

namespace Workflow.Witnesses.Testing

open Workflow Workflow.TestingRules

def testStep : LineStep := { (default : LineStep) with phase := Testing, role := Tester, claim := "t" }

def taskA : Task :=
  { (default : Task) with id := "a", line := [testStep], «at» := 1, state := TaskRunning,
                          pullState := PullRequestOpen, pullHead := "h9", pullRepo := "o/r", pullNumber := 7 }

def runA : Run := { (default : Run) with task := "a", place := 1, role := Tester, claim := "t", entry := 1 }

def rowWaiting : Row :=
  { (default : Row) with task := "a", place := 1, role := Tester, claim := "t", record := "rec", completed := 100,
                         serial := 3, serialKnown := true, testedHead := "h1" }

def rowStarted : Row := { (default : Row) with task := "a", place := 1, role := Tester, claim := "t" }

/-- The states of `checks` held at `head`, each as `states` gives it. -/
def entry (head : String) (fence : Bool) (checks : List String) (states : List CheckState) : TestedStates :=
  { task := "a", repo := "o/r", head, fenceReached := fence, setKnown := true, checks, states }

def yes (check : String) : CheckState := { check, state := "yes", reason := "", ciCase := "", ended := true }
def no (check : String) : CheckState := { check, state := "no", reason := "failed", ciCase := "", ended := true }

/-- A state with task `a`'s tester row `row` and `tested` held. -/
def at_ (row : Row) (tested : List TestedStates) : Stepping :=
  { s := { (default : State) with issue := "LEG-1", generation := 2, tasks := [taskA], runs := [runA], rows := [row],
                                  tested },
    effects := [], «at» := 200 }

/-- `a`'s report waits, and the states at `h1` are held below the fence, all passing. -/
def belowFence : Stepping := at_ rowWaiting [entry "h1" false ["unit"] [yes "unit"]]

/-- As `belowFence`, and the states at the pull request's head `h9` are held past the fence, all passing. -/
def pullHeadPasses : Stepping :=
  at_ rowWaiting [entry "h1" false ["unit"] [yes "unit"], entry "h9" true ["unit"] [yes "unit"]]

/-- `a`'s tester has not reported, and a failing state is held at the pull request's head. -/
def earlyFail : Stepping := at_ rowStarted [entry "h9" true ["unit"] [no "unit"]]

/-- `a`'s waiting row with no tested head: its report named no commit, and its pull request named no head. -/
def rowNoHead : Row := { rowWaiting with testedHead := "" }

def noHead : Stepping := at_ rowNoHead []

/-- The wait of `a`'s report at `h1`. -/
def waitA : TestingWait := testingWaitOf taskA rowWaiting runA "h1"

/-- As `belowFence`, with the bound of `a`'s wait pending. -/
def boundPending : Stepping := { belowFence with s.waitBounds := [waitA] }

/-- `a` waiting for its agent. -/
def agentTask : Task := { taskA with wait := WaitAgent }

/-- `a`'s report stands while `a` waits for its agent, and the states at `h1` are held past the fence, all passing. -/
def agentPasses : Stepping := { at_ rowWaiting [entry "h1" true ["unit"] [yes "unit"]] with s.tasks := [agentTask] }

end Workflow.Witnesses.Testing

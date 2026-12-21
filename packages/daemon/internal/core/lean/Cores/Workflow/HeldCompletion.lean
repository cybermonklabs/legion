import Cores.Workflow.Fact
import Cores.Workflow.PullRequestRules

namespace Workflow

namespace Witness

def stepOf (phase role claim : String) (implements : Bool := false) : LineStep :=
  { (default : LineStep) with phase, role, claim, implements }

def line : List LineStep :=
  [stepOf Planning Planner "p", stepOf Implementing Implementer "i" true, stepOf Testing Tester "t",
   stepOf Reviewing Reviewer "v", stepOf Retro Implementer "i", stepOf Merging Merger "m"]

def run (place : Int64) (role claim : String) (entry : Int64) : Run :=
  { (default : Run) with task := "a", place, role, claim, entry, given := true }

def runs : List Run :=
  [run 1 Planner "p" 1, run 2 Implementer "i" 1, run 3 Tester "t" 1, run 4 Reviewer "v" 1,
   run 5 Implementer "i" 2, run 6 Merger "m" 1]

def task : Task := { (default : Task) with id := "a", line, state := TaskRunning }

/-- Task `a` running at `place`, each step before it and its own entered once; its pull request open at `h2`,
GitHub's merge state of it clean. -/
def at_ (place : Int64) : State :=
  { (default : State) with
    issue := "L-7", tree := "L-1", generation := 3, owner := "L-1/architect",
    pullRequest := { (default : PullRequest) with state := PullRequestOpen, head := "h2", mergeState := "clean" },
    tasks := [{ task with «at» := place }],
    runs := runs.take place.toNatClampNeg }

/-- The report of `role`'s claim at entry `entry`, its handoff record written where it writes one. -/
def by_ (role claim : String) (entry : Int64) (body : String) : Report :=
  { (default : Report) with
    key := role ++ "-" ++ toString entry, claim, role, task := "a", generation := 3, serving := 3, entry,
    commit := "h2", body, record := "rec",
    version := 1, session := "s" }

def planner : Report := by_ Planner "p" 1 "{}"
def implementer : Report := by_ Implementer "i" 1 "{}"
end Witness

namespace HeldCompletion

def HasNextMove (s : State) (id : String) (place : Int64) : Prop :=
  (∃ o ∈ s.owed, o.task = id ∧ o.place = place) ∨ (∃ w ∈ s.agentWaiters, w.task = id ∧ w.place = place)

instance (s : State) (id : String) (place : Int64) : Decidable (HasNextMove s id place) := by
  unfold HasNextMove; infer_instance


namespace Cases

open Workflow.Witness

/-- Task `a` at its implementing step, the state holding no pull request of it: none is known yet. -/
def noPull : State := { at_ 2 with pullRequest := default }

/-- The state the implementer's completion at `h2` leaves at `noPull`. -/
def held : State := (step noPull (NewReport 200 implementer)).1

/-- `a`'s own pull request #42, open at `head`. -/
def openAt (head : String) : PullRequest :=
  { (default : PullRequest) with
    state := PullRequestOpen, head := head, repo := "o/r", number := 42, branch := "legion/L-7", task := "a" }

/-- `a`'s own pull request #42, merged at `head`, into another issue's branch where `intoIssue`. -/
def mergedAt (head : String) (intoIssue : Bool) : PullRequest :=
  { openAt head with state := PullRequestMerged, mergedIntoIssueBase := intoIssue }

/-- The webhook of `a`'s own pull request #42, open at `head`. -/
def opened (head : String) : Event :=
  NewPullRequest 300 { task := "a", own := true, tells := true, pullRequest := openAt head }

/-- The webhook of `a`'s own pull request #42, merged at `head`. -/
def merged (head : String) (intoIssue : Bool) : Event :=
  NewPullRequest 300 { task := "a", own := true, tells := true, pullRequest := mergedAt head intoIssue }

/-- `a`'s own pull request #42, closed without merging at `head`. -/
def closedAt (head : String) : PullRequest := { openAt head with state := PullRequestClosed }

/-- The webhook of `a`'s own pull request #42, closed without merging at `head`. -/
def closed (head : String) : Event :=
  NewPullRequest 300 { task := "a", own := true, tells := true, pullRequest := closedAt head }

/-- `owe_task` effects of the answer `out`, as task and place. -/
def owedPlaces (out : State × List Effect) : List (String × Int64) :=
  (out.2.filter (·.kind == EffectOweTask)).map fun f => (f.owe.task, f.owe.place)


namespace JoinedPullRequest

def before (joined : Bool) (wait : String := "") : State :=
  let t := held.tasks.getD 0 default
  let tester := t.line.getD 2 default
  { held with tasks := [{ t with line := t.line.set 2 { tester with together := joined }, wait }] }

def memberCase (joined : Bool) (e : Event) (wait : String := "") : Prop :=
  let s := before joined wait
  let p := e.pullRequest
  let T := s.tasks.getD 0 default
  let row := PullRequestRules.implementerRow s T
  p.own = true ∧ PullRequestRules.namedTask s p = some 0 ∧ ¬ PullRequestRules.StandsOnMain T ∧
    PullRequestRules.Judged T row ∧ s.lingers = false

/-- The own merged head releases the implementer, but the task still waits for the grouped tester's report. -/
theorem same_head_witness :
    let s := before true
    let e := merged "h2" false
    let pr := e.pullRequest.pullRequest
    let T := s.tasks.getD 0 default
    let row := PullRequestRules.implementerRow s T
    memberCase true e ∧ row.commit = pr.head ∧ PullRequestRules.Applies pr ∧
      pr.state = PullRequestMerged ∧ ¬ PullRequestRules.SettledAt pr row.commit ∧
      (step s e).1.tasks.map (·.«at») = [2] ∧
      (PullRequestRules.moved s 300 e.pullRequest 0 T row).1.tasks.map (·.«at») = [3] := by
  unfold memberCase
  decide +kernel

theorem same_head_control :
    let s := before false
    let e := merged "h2" false
    (step s e).1.tasks.map (·.«at») = [3] ∧ owedPlaces (step s e) = [("a", 3)] := by
  decide +kernel

/-- A group that already waits does not reenter when the pull request closes. -/
theorem waiting_close_witness :
    let s := before true WaitAttestation
    let e := closed "h7"
    let T := s.tasks.getD 0 default
    memberCase true e WaitAttestation ∧ stepsPassed T = false ∧
      PullRequestRules.SettledAt e.pullRequest.pullRequest (PullRequestRules.implementerRow s T).commit ∧
      ¬ PullRequestRules.WorkOnMain T e.pullRequest ∧ Progress.IdsPositive (step s e).2 ∧
      0 ≤ s.lastEffect.toInt ∧ ¬ HasNextMove (step s e).1 "a" 2 := by
  unfold memberCase Progress.IdsPositive
  decide +kernel

theorem waiting_close_control : HasNextMove (step (before false WaitAttestation) (closed "h7")).1 "a" 2 := by
  decide +kernel

end JoinedPullRequest
end Cases

/--
info: 'Workflow.HeldCompletion.Cases.JoinedPullRequest.same_head_witness' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms Cases.JoinedPullRequest.same_head_witness
/--
info: 'Workflow.HeldCompletion.Cases.JoinedPullRequest.same_head_control' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms Cases.JoinedPullRequest.same_head_control
/--
info: 'Workflow.HeldCompletion.Cases.JoinedPullRequest.waiting_close_witness' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms Cases.JoinedPullRequest.waiting_close_witness
/--
info: 'Workflow.HeldCompletion.Cases.JoinedPullRequest.waiting_close_control' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms Cases.JoinedPullRequest.waiting_close_control

end HeldCompletion
end Workflow

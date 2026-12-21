import Cores.Workflow.Step
import Cores.Workflow.AttestRules
import Lean.Elab.Command
import Lean.Util.CollectAxioms

/- Exact source extraction for an isolated kernel check. No runtime definitions are replaced. -/
namespace Workflow

namespace Case

abbrev index (s : State) (r : Report) : Nat := (taskIndex s.tasks (scopeTask s r)).1
abbrev task (s : State) (r : Report) : Task := s.tasks.getD (index s r) default
abbrev stands (s : State) (r : Report) : Phase := standing (task s r)
abbrev place (s : State) (r : Report) : Int64 := rolePlace (task s r) r.role
/-- `entry`: the role's run at the task's place, or where the role runs no place of the task
(`place` is 0), its run of the highest entry on the issue. -/
abbrev entryAt (s : State) (r : Report) : Run × Bool := entryRun s.runs (task s r).id (place s r) r.role

abbrev entryOf (s : State) (r : Report) : Run × Bool :=
  if (place s r == 0) = true then roleEntryRun s.runs r.role else ((entryAt s r).1, (entryAt s r).2)

abbrev entry (s : State) (r : Report) : Run := (entryOf s r).1

abbrev row (s : State) (r : Report) : Row :=
  if place s r == 0 && (entryOf s r).2 then
    rowAt s.rows (entry s r).task (entry s r).place r.role
  else rowAt s.rows (task s r).id (place s r) r.role

def worker (s : State) (r : Report) : String :=
  if (stepAt (task s r) (place s r)).2 && !(entryOf s r).2 then claimOf s (task s r) (place s r)
  else (entry s r).claim

abbrev reported (s : State) (r : Report) : Phase := reportedPhase s r (stands s r)

/-- `current` (doc.go rule 9), as the copy tests it: past rule 9a, a report of its task's phase is of the task's own
current run. -/
abbrev current (s : State) (r : Report) : Bool := reported s r == stands s r

/-- `reportPlaced` (doc.go rule 9a), as the copy tests it. -/
abbrev placed (s : State) (r : Report) : Bool := reportPlaced s (task s r) (place s r) r

/-- `lateReview` (doc.go rule 14b), as the copy tests it. -/
abbrev late (s : State) (r : Report) : Bool := current s r && lateReviewReport s (task s r) (row s r) (entry s r) r

end Case

/-- Whether `applied` holds `key`, and the first entry that does: the runner's read of whether a report spent its key
(`Spent`, `corerun/workflowcore/workflowcore.go:206-210` at 0d2156a2). No rule of `report` reads `applied` since rule 1
went (INFRA-6532 (a)), and Go's `appliedOf` went with it; the theorems read it to say which reports spend their key. -/
def appliedOf (applied : List Applied) (key : String) : Applied × Bool := Id.run do
  for a in applied do
    if a.key == key then
      return (a, true)
  return (default, false)

/-- Before every rule: a `returnTo` below 0. -/
def InvalidReturnTo (r : Report) : Prop := r.returnTo < 0

instance (r : Report) : Decidable (InvalidReturnTo r) := by unfold InvalidReturnTo; infer_instance

section Cases

variable (s : State) (r : Report)

/-- Past the check before every rule: `returnTo` not below 0. It reads no state since rules 1 and 2 went, and keeps
the state argument every case takes. -/
def Fresh (_ : State) (r : Report) : Prop := 0 ≤ r.returnTo

def NoRun : Prop :=
  Fresh s r ∧ r.serving = 0 ∧ (taskIndex s.tasks r.task).2 = true

def StaleAttempt : Prop :=
  Fresh s r ∧ r.serving ≠ 0 ∧ (r.serving ≠ s.generation ∨ r.generation ≠ s.generation)

def Serves : Prop :=
  Fresh s r ∧ (r.serving = 0 ∧ (taskIndex s.tasks r.task).2 = false ∨
    r.serving ≠ 0 ∧ r.serving = s.generation ∧ r.generation = s.generation)

def OfTask : Prop :=
  Serves s r ∧ r.role ≠ Architect ∧ (taskIndex s.tasks (scopeTask s r)).2 = true ∧
    (Case.task s r).state ≠ TaskPassed

def AnotherAuthor : Prop :=
  OfTask s r ∧ (Case.task s r).id ≠ "" ∧ Case.worker s r ≠ "" ∧ r.claim ≠ "" ∧ r.claim ≠ Case.worker s r

/-- Rule 7a (LEGION 2026-12-19 04:37:14Z, #10082 design row 3): `Owed` holds a start of the report's task at its place
and role above the entry of the run the report is read against: that run is superseded. -/
def Supersedes : Prop :=
  supersedingEntry s.owed (Case.task s r).id (Case.place s r) r.role (Case.entry s r).entry > (Case.entry s r).entry

/-- The step's worker reports (rule 7), and the run it is read against is not superseded (rule 7a). -/
def OfTheWorker : Prop :=
  OfTask s r ∧ ((Case.task s r).id = "" ∨ Case.worker s r = "" ∨ r.claim = "" ∨ r.claim = Case.worker s r) ∧
    ¬ Supersedes s r

/-- Rule 7a refuses the report: the step's worker reports, and the run it is read against is superseded. -/
def RunSuperseded : Prop :=
  OfTask s r ∧ ((Case.task s r).id = "" ∨ Case.worker s r = "" ∨ r.claim = "" ∨ r.claim = Case.worker s r) ∧
    Supersedes s r

def EntryDiffers : Prop :=
  OfTheWorker s r ∧ r.entry ≠ 0 ∧ (Case.entry s r).entry ≠ 0 ∧ r.entry ≠ (Case.entry s r).entry

def StaleEntryAhead : Prop :=
  EntryDiffers s r ∧ (runsAt s (Case.stands s r) r.role = false ∨ r.entry > (Case.entry s r).entry)

def Answers : Prop :=
  (handoffOf (Case.stands s r)).1 ≠ "" ∧ (Case.entry s r).movedBack = false ∧ r.commit ≠ "" ∧
  r.commit = s.pullRequest.head

def StaleEntryBehind : Prop :=
  EntryDiffers s r ∧ runsAt s (Case.stands s r) r.role = true ∧ ¬ r.entry > (Case.entry s r).entry ∧
  ¬ Answers s r

/-- Rule 9a: `r` is of the phase its task stands at, and not of an active place of the task and that place's current
run (`reportPlaced`): phase alone would read it as current. -/
def OtherPlace : Prop := Case.reported s r = Case.stands s r ∧ Case.placed s r = false

/-- Past rules 8 and 9a. -/
def Judged : Prop :=
  OfTheWorker s r ∧ ¬ StaleEntryAhead s r ∧ ¬ StaleEntryBehind s r ∧ ¬ OtherPlace s r

/-- Rule 9a refuses the report: past rule 8, of its task's phase at another place, of another task's run or a run at
another place, or of a task with no current run there. -/
def StalePlace : Prop :=
  OfTheWorker s r ∧ ¬ StaleEntryAhead s r ∧ ¬ StaleEntryBehind s r ∧ OtherPlace s r

def Current : Prop := Case.current s r = true

def Left : Prop :=
  leftItsPhase s (Case.task s r) (Case.row s r) (Case.entry s r) r = true

def site : Int64 :=
  if Case.current s r then (Case.task s r).«at» else stepOfRole (Case.task s r) r.role

def ReturnRefused : Prop :=
  r.returnTo > 0 ∧ returnRefusal s.issue (Case.task s r) (site s r) (Case.reported s r) r.returnTo ≠ ""

def ForwardFenced : Prop :=
  (mergedForwardRefusal s (Case.task s r) r (Case.reported s r) (Case.current s r)).2 = true

/-- Rule 14c refuses `r` (doc.go lines 494-507, `AttestRules.attestCode`). -/
def AttestationRefused : Prop :=
  AttestRules.attestCode s (Case.task s r) (Case.row s r) (Case.entry s r) r (Case.current s r) (Case.late s r) ≠ ""

def Takes : Prop :=
  (handoffOf (Case.reported s r)).1 ≠ "" ∧ (handoffOf (Case.reported s r)).2 = r.role

def BodyMismatch : Prop :=
  Takes s r ∧ r.body = "" ∨ ¬ Takes s r ∧ r.body ≠ ""

def EndsRetro : Prop :=
  Current s r ∧ Case.stands s r = Retro

def RatingMismatch : Prop :=
  EndsRetro s r ∧ r.rating = 0 ∧ r.mustRate = true ∨ ¬ EndsRetro s r ∧ r.rating ≠ 0

/-- The acceptance report guard (INFRA-3570 S4, `writesAcceptance`): past rule 10, the report would write the row of
an acceptance, the reporting task's or, through the role's highest-entry run, another task's. Only the owner's
sign-off completes an acceptance's row; `report` refuses such a report, spent, `ACCEPTANCE_IS_SIGN_OFF`. -/
def WritesAcceptance : Prop := writesAcceptance s (Case.task s r) (Case.row s r) = true

/-- Rules 10 to 16 refuse `r`, with the acceptance report guard between rules 10 and 11.
A stopped task is not a running phase; rule 10 still decides whether its report is late. -/
def RefusedLater : Prop :=
  ¬ Current s r ∧ ¬ Left s r ∨ WritesAcceptance s r ∨ s.lingers = true ∨ ReturnRefused s r ∨ ForwardFenced s r ∨
  AttestationRefused s r ∨ BodyMismatch s r ∨ RatingMismatch s r

def Invalid : Prop :=
  Serves s r ∧
    (r.role = Architect ∨ (taskIndex s.tasks (scopeTask s r)).2 = false ∨ (Case.task s r).state = TaskPassed) ∨
  Judged s r ∧ RefusedLater s r

def Taken : Prop := Judged s r ∧ ¬ RefusedLater s r

instance : Decidable (Fresh s r) := by unfold Fresh; infer_instance
instance : Decidable (NoRun s r) := by unfold NoRun; infer_instance
instance : Decidable (StaleAttempt s r) := by unfold StaleAttempt; infer_instance
instance : Decidable (Serves s r) := by unfold Serves; infer_instance
instance : Decidable (OfTask s r) := by unfold OfTask; infer_instance
instance : Decidable (AnotherAuthor s r) := by unfold AnotherAuthor; infer_instance
instance : Decidable (Supersedes s r) := by unfold Supersedes; infer_instance
instance : Decidable (OfTheWorker s r) := by unfold OfTheWorker; infer_instance
instance : Decidable (RunSuperseded s r) := by unfold RunSuperseded; infer_instance
instance : Decidable (EntryDiffers s r) := by unfold EntryDiffers; infer_instance
instance : Decidable (StaleEntryAhead s r) := by unfold StaleEntryAhead; infer_instance
instance : Decidable (Answers s r) := by unfold Answers; infer_instance
instance : Decidable (StaleEntryBehind s r) := by unfold StaleEntryBehind; infer_instance
instance : Decidable (OtherPlace s r) := by unfold OtherPlace; infer_instance
instance : Decidable (Judged s r) := by unfold Judged; infer_instance
instance : Decidable (StalePlace s r) := by unfold StalePlace; infer_instance
instance : Decidable (Current s r) := by unfold Current; infer_instance
instance : Decidable (Left s r) := by unfold Left; infer_instance
instance : Decidable (WritesAcceptance s r) := by unfold WritesAcceptance; infer_instance
instance : Decidable (ReturnRefused s r) := by unfold ReturnRefused; infer_instance
instance : Decidable (ForwardFenced s r) := by unfold ForwardFenced; infer_instance
instance : Decidable (AttestationRefused s r) := by unfold AttestationRefused; infer_instance
instance : Decidable (Takes s r) := by unfold Takes; infer_instance
instance : Decidable (BodyMismatch s r) := by unfold BodyMismatch; infer_instance
instance : Decidable (EndsRetro s r) := by unfold EndsRetro; infer_instance
instance : Decidable (RatingMismatch s r) := by unfold RatingMismatch; infer_instance
instance : Decidable (RefusedLater s r) := by unfold RefusedLater; infer_instance
instance : Decidable (Invalid s r) := by unfold Invalid; infer_instance
instance : Decidable (Taken s r) := by unfold Taken; infer_instance
end Cases
section
variable (s : State) (r : Report)
/-- Clauses 7 and 8: taken, and of the phase `T` stands at. -/
def Valid : Prop := Taken s r ∧ Current s r
instance : Decidable (Valid s r) := by unfold Valid; infer_instance
end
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
end Workflow
namespace Workflow.HeldCompletion.Cases
open Workflow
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

/-- An unfinished implementing run may have a commit in its row without a completion.
Join it to the tester at place 3, leaving both runs live and neither start held or owed. -/
def groupHeld (completed : Core.Time) : State :=
  { held with
    tasks := held.tasks.map fun task => { task with line := task.line.modify 2 fun step => { step with together := true } },
    rows := held.rows.map fun row =>
      if row.task == "a" && row.place == 2 && row.role == Implementer then { row with completed } else row,
    openRuns := [
      { (default : OpenRun) with
        task := "a", place := 2, role := Implementer,
        claim := implementer.claim, generation := held.generation, entry := implementer.entry },
      { (default : OpenRun) with
        task := "a", place := 3, role := Tester,
        claim := "t", generation := held.generation, entry := 1 }] }
theorem grouped_intake_reads_its_member :
    let s := { groupHeld 0 with tasks := (groupHeld 0).tasks.map fun task => { task with wait := WaitAttestation } }
    let stoppedPull := { s with pullRequest := closedAt "h2" }
    let r := { implementer with key := "implementer-waiting-group" }
    grouped (Case.task s r) = true ∧ Case.stands s r = Implementing ∧
    Valid s r ∧ appliesImplementation s.pullRequest = false ∧ s.pullRequest.state ≠ PullRequestOpen ∧
    Judged stoppedPull r ∧ Current stoppedPull r ∧ stoppedPull.lingers = false ∧
    ¬ ReturnRefused stoppedPull r ∧ ¬ ForwardFenced stoppedPull r ∧
    Case.stands stoppedPull r = Implementing ∧ AttestRules.Settled stoppedPull.pullRequest r ∧
    ((step s (NewReport 400 r)).2.map (·.refuse.code)) = ["HANDOFF_NO_RUN"] ∧
    ((step stoppedPull (NewReport 400 r)).2.map (·.refuse.code)) = ["HANDOFF_NO_RUN"] := by
  decide +kernel
end Workflow.HeldCompletion.Cases

open Lean in
run_cmd do
  let dependencies ← collectAxioms ``Workflow.HeldCompletion.Cases.grouped_intake_reads_its_member
  for dependency in dependencies do
    unless #[``propext, ``Classical.choice, ``Quot.sound].contains dependency do
      throwError "Unexpected grouped intake witness dependency: {dependency}"

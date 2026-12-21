import Cores.Workflow.Fact
import Cores.Workflow.ProofsBase

namespace Workflow
def ratedRow (s : State) (t : Core.Time) (r : Report) : Row :=
  let row := Case.row s r
  let row := { row with reviews := reviewHistory s (Case.task s r) row r.role }
  let row := { row with claim := r.claim, commit := r.commit, verdict := r.verdict, summary := r.summary }
  let row := { row with record := r.record, version := r.version, report := r.body, session := r.session }
  let row := { row with completed := t, failedTasks := r.failedTasks }
  if (Case.current s r && Case.stands s r == Retro) = true then { row with rating := r.rating, reason := r.reason }
  else row

/-- A technical read is owed (rule 17, "Current at reviewing"). -/
def deferredRead (s : State) (t : Core.Time) (r : Report) : Bool :=
  Case.current s r && technicalReadOwed s (Case.task s r) (ratedRow s t r)

/-- The row of `r.role` at its place once rule 17 took `r`. -/
def completedRow (s : State) (t : Core.Time) (r : Report) : Row :=
  if deferredRead s t r = true then
    { ratedRow s t r with decision.deferred := deferredStuck s.pullRequest (ratedRow s t r) }
  else ratedRow s t r


def takenRows (s : State) (t : Core.Time) (r : Report) : List Row :=
  if Case.current s r = true ∧ Case.stands s r = StepPhase then
    putRow (putRow s.rows (completedRow s t r)) (reviewedHead s (completedRow s t r) (Case.entry s r) r)
  else putRow s.rows (completedRow s t r)

def RefusalAfter (last : Core.EffectID) (status : Int64) (code : String) (f : Effect) : Prop :=
  f.id = last + 1 ∧ f.kind = EffectRefuse ∧ f.refuse.status = status ∧ f.refuse.code = code

/-- A refusal that does not spend the key: the whole state as it was but for the allocator, which minted the one
effect, the refusal `status` `code`. -/
def Refused (s : State) (status : Int64) (code : String) (out : State × List Effect) : Prop :=
  out.1 = { s with lastEffect := s.lastEffect + 1 } ∧ ∃ f, out.2 = [f] ∧ RefusalAfter s.lastEffect status code f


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

namespace HeldCompletion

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


namespace LateImplementer

def before (joined : Bool) (pr : PullRequest) : State :=
  let s := Workflow.Witness.at_ 2
  let t := s.tasks.getD 0 default
  let tester := t.line.getD 2 default
  { s with
    pullRequest := pr,
    tasks := [{ t with line := t.line.set 2 { tester with together := joined }, wait := WaitAttestation }] }

def completion : Report := Workflow.Witness.implementer

def codes (s : State) : List String :=
  ((step s (NewReport 200 completion)).2.filter (·.kind == EffectRefuse)).map (·.refuse.code)

/-- The active-place predicates read an implementer at its own place, but the outer member dispatch refuses its report. -/
theorem held_witness :
    let s := before true default
    Valid s completion ∧ Case.stands s completion = Implementing ∧
      appliesImplementation s.pullRequest = false ∧ s.pullRequest.state ≠ PullRequestOpen ∧
      s.attests = false ∧ codes s = ["HANDOFF_NO_RUN"] ∧
      (step s (NewReport 200 completion)).1.rows ≠ takenRows s 200 completion := by
  decide +kernel

/-- Removing the join leaves the same report taken and the completion held for its pull request. -/
theorem held_control :
    let s := before false default
    Valid s completion ∧ codes s = [] ∧
      (step s (NewReport 200 completion)).1.rows = takenRows s 200 completion ∧
      (step s (NewReport 200 completion)).1.tasks = s.tasks := by
  decide +kernel

/-- The late member's refusal precedes the settled pull request's check. -/
theorem settled_witness :
    let s := before true (closedAt "h7")
    Judged s completion ∧ Current s completion ∧ s.lingers = false ∧
      ¬ ReturnRefused s completion ∧ ¬ ForwardFenced s completion ∧ Case.stands s completion = Implementing ∧
      AttestRules.Settled s.pullRequest completion ∧ codes s = ["HANDOFF_NO_RUN"] := by
  decide +kernel

/-- The otherwise identical serial report reaches the settled pull request's refusal. -/
theorem settled_control : codes (before false (closedAt "h7")) = ["HANDOFF_NO_PULL_REQUEST"] := by
  decide +kernel

theorem settled_refutes :
    ¬ (∀ (s : State) (t : Core.Time) (r : Report), Judged s r → Current s r → s.lingers = false →
      ¬ ReturnRefused s r → ¬ ForwardFenced s r → Case.stands s r = Implementing →
      AttestRules.Settled s.pullRequest r → Refused s 409 "HANDOFF_NO_PULL_REQUEST" (step s (NewReport t r))) := by
  intro keep
  obtain ⟨hj, hc, hl, hr, hf, hi, hp, hcode⟩ := settled_witness
  obtain ⟨-, f, he, _, hk, _, hmsg⟩ :=
    keep (before true (closedAt "h7")) 200 completion hj hc hl hr hf hi hp
  unfold codes at hcode
  simp [he, hk, hmsg] at hcode

end LateImplementer
end Cases

/-- info: 'Workflow.HeldCompletion.Cases.LateImplementer.held_witness' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Cases.LateImplementer.held_witness
/-- info: 'Workflow.HeldCompletion.Cases.LateImplementer.held_control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Cases.LateImplementer.held_control
/--
info: 'Workflow.HeldCompletion.Cases.LateImplementer.settled_witness' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms Cases.LateImplementer.settled_witness
/--
info: 'Workflow.HeldCompletion.Cases.LateImplementer.settled_control' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms Cases.LateImplementer.settled_control
/--
info: 'Workflow.HeldCompletion.Cases.LateImplementer.settled_refutes' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms Cases.LateImplementer.settled_refutes

end HeldCompletion
end Workflow

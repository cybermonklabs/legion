import Cores.Workflow.Witnesses.Round

/-!
# RerunReviewAnyEntry: an App review of the run before the reviewer's rerun decides the rerun

The planted fault of `reviewOn` before S3's Go 08819779 (2ee6ed66, "(A)"; Go `core/workflow/approval.go:556-562` and
`rerunEntryRaised`, `:365-375` at 08819779; `TestAnAppReviewOfAHeldOrLaterOwedRerunNamesTheRerunsOwnEntry` and
`abCases`' i3 and i4, `approval_bool_step_test.go`): while the reviewer's step runs again in place at the merge
(`reviewRerun`), an App review of the reviewer's claim decided wherever it named no entry, or the entry of the highest
run at the reviewer's place, even where that run is the run before the rerun: the rerun's start held for its busy agent
raises no entry, and an owe of a later entry is not raised yet. Since 08819779 such a review decides only where it names
the rerun's own raised entry: an entry, a run there, no start of the place held for its agent and no owe of the place of
a later entry (`rerunEntryRaised`).

Task `a` implements (1), tests (2), is reviewed (3) and merges (4); it stands at its merge, the reviewer's step at 3 owed
again for a new commit, the approval reading no, the merger told to hold; the runs raised are each step's of entry 1.

- `NamesRerunEntry`: where the reviewer's start of entry 2 is owed and not raised, a fresh App review of the head that
  names entry 1 leaves the approval reading no and the rerun at 3 owed.
- `fires`: the old `reviewOn` sets the approval yes. `refutes`: it breaks `NamesRerunEntry`.
- `control`: the copy meets it. `control_here`: the copy refuses the same review where the rerun's start is held for its
  agent, and a review that names no entry where the rerun's entry 2 is raised, both of which the old one takes; and it
  takes a review of the rerun's raised entry 2 with its start not yet told delivered.
-/

namespace Workflow.Faults.RerunReviewAnyEntry

open Workflow
open Workflow.Rows.Fixtures (implementer tester task run issue)
open Workflow.Witnesses.Round (reviewer merger pull stepping)

/-- The copy's `reviewOn` before 08819779: no guard for a review of the reviewer's rerun. -/
def reviewOnOld (st : Stepping) (ti : Nat) (rv : Review) : Stepping := Id.run do
  let t := st.s.tasks.getD ti default
  let own := st.s.pullRequest.state != "" && rv.repo == st.s.pullRequest.repo && rv.number == st.s.pullRequest.number
  let (li, linked) := linkedIndex st.s.linked rv.repo rv.number
  if !own && !linked then return st
  let place := rolePlace t Reviewer
  let (entry, ran) := entryRun st.s.runs t.id place Reviewer
  if rv.state == "dismissed" then
    if rv.id == 0 then return st
    let mut st := st
    let row := rowAt st.s.rows t.id place Reviewer
    if row.decision.review == rv.id then
      st := { st with s.rows := putRow st.s.rows { row with decision := takenBack row.decision } }
    let mut i := 0
    for other in st.s.linked do
      if other.decision.review == rv.id then
        st := { st with s.linked := st.s.linked.set i { other with decision := takenBack other.decision } }
      i := i + 1
    if own then
      st := resetOn st ti (.review rv)
    return st
  if rv.state != DecisionApproved && rv.state != DecisionChangesRequested then return st
  let pr := if own then st.s.pullRequest else st.s.linked.getD li default
  let consume := fun (st : Stepping) =>
    if own then { st with s.pullRequest := seenBy st.s.pullRequest rv }
    else { st with s.linked := st.s.linked.set li (seenBy pr rv) }
  if rv.byApp && t.wait == WaitAgent then return consume st
  if rv.byApp && rv.entry != 0 && ran && rv.entry != entry.entry then return st
  if !rv.byApp && rv.submitted != 0 && entry.raisedAt != 0 && rv.submitted + answerSkew < entry.raisedAt then return st
  if !reviewFresh pr rv then return st
  if rv.byApp then
    if pr.commentReviews then return st
    let reviewer := reviewerClaim st.s t
    if reviewer == "" || rv.claim != reviewer then return st
    if rv.head != pr.head then
      let st := consume st
      let why := s!"it was submitted at {rv.head}, not the head {pr.head}"
      if own then
        let row := rowAt st.s.rows t.id place Reviewer
        if row.decision.state == "" then
          return { st with s.rows := putRow st.s.rows { row with decision.refused := why } }
      else if pr.decision.state == "" then
        let cur := st.s.linked.getD li default
        return { st with s.linked := st.s.linked.set li { cur with decision.refused := why } }
      return st
  else if !rv.canWrite then return st
  let st := consume st
  let d : ReviewDecision := { (default : ReviewDecision) with
    state := rv.state, head := rv.head, body := rv.body, person := !rv.byApp, review := rv.id, entry := entry.entry,
    base := rv.base }
  let st := decideEach st t rv d own li linked entry
  let own' := own || mergesInRound pr own && d.head != "" && st.s.pullRequest.state == PullRequestOpen &&
    st.s.pullRequest.head == d.head
  if own' then return startApproval st d rv
  return st

/-- Implement (1), test (2), review (3), merge (4). -/
def line : List LineStep := [implementer, tester, reviewer, merger]

/-- `resetBy`'s words for new work (`core/workflow/approval.go:252` at 08819779). -/
def newWorkWhy : String := "the head changed without a forward merge of main"

/-- The runs of the first pass: the implementer's, the tester's and the reviewer's, each of entry 1. -/
def runs : List Run := [run "a" 1 Implementer 1, run "a" 2 Tester 1, run "a" 3 Reviewer 1]

/-- The reviewer's start of entry 2 owed at 3. -/
def owedTwo : Owed := { effect := 9, claim := "LEG-7/" ++ Reviewer, task := "a", place := 3, role := Reviewer, entry := 2 }

/-- The reviewer's start at 3 held for its busy agent, of the state's generation. -/
def heldStart : AgentWaiter :=
  { (default : AgentWaiter) with generation := 3, task := "a", place := 3, role := Reviewer,
                                 claim := "LEG-7/" ++ Reviewer, since := 280, episode := 9 }

/-- Task `a` at its merge, the reviewer's step at 3 owed again for a new commit, the runs `runs`, the starts owed `owed`
and held `waiters`, its own pull request `acme/app#7` open at `h2`, the approval reading no and the merger told to
hold. -/
def rerunAt (rs : List Run) (owed : List Owed) (waiters : List AgentWaiter) : Stepping :=
  stepping { issue [{ task "a" line 4 with reruns := [3], rerunWhy := newWorkWhy }] rs with
    pullRequest := { pull "h2" MergeStateClean with base := "main", resetWhy := newWorkWhy, mergerTold := "hold@h2" },
    owed, agentWaiters := waiters }

/-- An App review approving `h2` for the reviewer's claim, submitted at 400, naming `entry`. -/
def appApproves (entry : Int64) : Review :=
  { (default : Review) with repo := "acme/app", number := 7, id := 23, state := DecisionApproved, head := "h2",
                            byApp := true, claim := "LEG-7/" ++ Reviewer, entry, submitted := 400 }

/-- The reviewer's start of entry 2 owed and not raised: the highest run at 3 is entry 1's. -/
def laterOwed : Stepping := rerunAt runs [owedTwo] []

/-- The reviewer's start held for its agent: the highest run at 3 is entry 1's. -/
def heldRerun : Stepping := rerunAt runs [] [heldStart]

/-- The reviewer's rerun of entry 2 raised and delivered. -/
def raised : Stepping := rerunAt (runs ++ [run "a" 3 Reviewer 2]) [] []

/-- The reviewer's rerun of entry 2 raised, its start not yet told delivered. -/
def raisedOwed : Stepping := rerunAt (runs ++ [run "a" 3 Reviewer 2]) [owedTwo] []

/-- 08819779: an App review of the run before the reviewer's rerun decides nothing while a later entry is owed. -/
def NamesRerunEntry (ro : Stepping → Nat → Review → Stepping) : Prop :=
  (ro laterOwed 0 (appApproves 1)).s.pullRequest.approval.yes = false ∧
    (ro laterOwed 0 (appApproves 1)).s.tasks.map (·.reruns) = [[3]]

/-- The fault fires: the old `reviewOn` takes the review of entry 1 for the rerun's and sets the approval yes. -/
theorem fires : (reviewOnOld laterOwed 0 (appApproves 1)).s.pullRequest.approval.yes = true := by
  decide +kernel

/-- CLOSED: `NamesRerunEntry` refuses the old `reviewOn`. -/
theorem refutes : ¬ NamesRerunEntry reviewOnOld := fun h => absurd (h.1.symm.trans fires) (by decide)

/-- The control: the copy meets `NamesRerunEntry`. -/
theorem control : NamesRerunEntry reviewOn := by
  unfold NamesRerunEntry
  decide +kernel

/-- The control on the other cases of the Go test: the copy refuses the review of entry 1 while the rerun's start is
held, and a review naming no entry, both of which the old `reviewOn` takes; it takes a review of the rerun's raised
entry 2, its start delivered or not yet told delivered. -/
theorem control_here :
    (reviewOn heldRerun 0 (appApproves 1)).s.pullRequest.approval.yes = false ∧
      (reviewOnOld heldRerun 0 (appApproves 1)).s.pullRequest.approval.yes = true ∧
      (reviewOn raised 0 (appApproves 0)).s.pullRequest.approval.yes = false ∧
      (reviewOnOld raised 0 (appApproves 0)).s.pullRequest.approval.yes = true ∧
      (reviewOn raised 0 (appApproves 2)).s.pullRequest.approval.yes = true ∧
      (reviewOn raisedOwed 0 (appApproves 2)).s.pullRequest.approval.yes = true := by
  decide +kernel

/-- info: 'Workflow.Faults.RerunReviewAnyEntry.fires' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms fires
/-- info: 'Workflow.Faults.RerunReviewAnyEntry.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes
/-- info: 'Workflow.Faults.RerunReviewAnyEntry.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control
/-- info: 'Workflow.Faults.RerunReviewAnyEntry.control_here' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control_here

end Workflow.Faults.RerunReviewAnyEntry

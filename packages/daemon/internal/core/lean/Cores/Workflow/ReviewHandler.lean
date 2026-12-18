import Cores.Workflow.GateRules

/-!
# The engine's review handler, as a write the runner applies (INFRA-6532, #10082)

LEGION's decision of 2026-12-18 08:34Z, item (9), on the progress guarantee's exclusion `WorkNotStanding`: "no contract
left at the end: model the review handler as an engine write now, on the #10082 line, and change the rule".

A deciding GitHub review of a task's own pull request reaches the engine, not the core: `Engine.review`
(`workflow/engine.go:429-430`, `workflow/review.go:1049-1196` at daemon-cutover 3e5132c7). Where the task's review round
stands (`review.go:1172-1174`: the task stands in reviewing, its wait read nowhere, `record/plan.go:767-783`), the handler
writes the review's decision on the reviewer's row (`review.go:1175`, `:1189-1192`: its state, head, body, and whether a
person wrote it), completed or not, and settles the round (`review.go:1194`, `settleReview` at `:1737-1809`):

- a request for changes rejects the round whatever the row's completion (`review.go:1553-1560`, `pullRound`); for a
  task that implements nothing it writes a fail attestation of its one input (`review.go:1757-1761`,
  `rejectedAttestation`, `workflow/attestation.go:420-466`), then the transition returns the failed inputs and leaves
  the task waiting for its attestation (`review.go:1766`, `engine_transition.go:103-105`, `returnAttested`
  `attestation.go:224-337`, `waitAttestation` `:339-353`); a task that implements returns to its implementation;
- an approval passes the review step (`review.go:1767-1775`, `approveAttestation` `attestation.go:165-222`), through the
  merge's gate (`engine_transition.go:164-172`).

The base of this branch (`origin/infra-6532/settle-fixpoint` e35f4e35) holds no `Fact.lean`, whose `EngineWrite` is the
act shape of ProgressProof's branch, so the write is modelled here as a function the runner applies, as it applies a
core event: `reviewHandler` returns the state the record holds after the handler's transaction, and the fact closes with
the core's `Settle`. It reads the round and writes its outcome with the copy's own functions, which are the core's
copies of the engine's (`reviewRound` of `pullRound`, `rejectedAttestation`, `returnWork`/`returnAttested`,
`approveAttestation`, `moveOn`); the engine's notices and role messages, and the reviewed commit its own review moves
(`review.go:1182-1187`), are none of the core's and are left out.

`handler_leaves_unstood` is the route `WorkNotStanding` names, on `reviewing`: the reviewer's own request for changes,
before it completes, leaves the task that implements nothing waiting for its attestation at a row that is not
completed and holds no approval (`WorkStandsDoc` false), its input returned. The rule this branch changes reads that
row (`Step.lean`'s settle; `WorkUnstoodRules.lean`).
-/

namespace Workflow

/-- A deciding review of the task `task`'s own pull request, as the engine's review handler takes it
(`workflow/review.go:1175`): its state (`DecisionApproved` or `DecisionChangesRequested`), the head it names, its body,
and whether a person wrote it (`Person: !byApp`). -/
structure ReviewFact where
  task : String
  state : String
  head : String
  body : String
  person : Bool
  deriving DecidableEq, Repr, Inhabited

/-- The engine's review handler (`workflow/review.go:1049-1196`) on the state the record holds: where the task's review
round stands, the review's decision written on its reviewer's row, then the round settled. -/
def reviewHandler (s : State) («at» : Core.Time) (v : ReviewFact) : State × List Effect := Id.run do
  let (ti, found) := taskIndex s.tasks v.task
  let t := s.tasks.getD ti default
  if !found || standing t != Reviewing then
    return (s, [])
  let row := { rowAt s.rows t.id (rolePlace t Reviewer) Reviewer with
    decision := { (default : ReviewDecision) with state := v.state, head := v.head, body := v.body, person := v.person } }
  let st : Stepping := { s := { s with rows := putRow s.rows row }, effects := [], «at» }
  let carried : Handoff := { word := "", version := row.version, role := row.role, session := row.session,
                             head := row.commit, verdict := row.verdict, summary := row.summary, body := row.report }
  let r := reviewRound st.s t row «at»
  if r.outcome == .roundRejected then
    if s.lingers then
      return (st.s, st.effects)
    let (returns, st) := rejectedAttestation st t row
    if !returns then
      return (st.s, st.effects)
    let st := returnWork st ti 0 carried r.body default default
    return (st.s, st.effects)
  else if r.outcome == .roundApproved then
    let (approves, st) := approveAttestation st t row
    if !approves then
      return (st.s, st.effects)
    let st := moveOn st ti carried default default
    return (st.s, st.effects)
  return (st.s, st.effects)

/-- One fact of the review handler: its write, then the fact's close, the core's `Settle` at the same time. -/
def reviewFact (s : State) («at» : Core.Time) (v : ReviewFact) : State :=
  (step (reviewHandler s «at» v).1 (NewSettle «at»)).1

namespace ReviewHandler

open SettleAttest

/-! ## The route: the reviewer's own request for changes before it completes -/

def implStep : LineStep :=
  { (default : LineStep) with phase := Implementing, role := Implementer, claim := "LEG-9/impl", implements := true }

def reviewStep : LineStep :=
  { (default : LineStep) with phase := Reviewing, role := Reviewer, claim := "LEG-9/reviewer", attests := true }

def mergeStep : LineStep := { (default : LineStep) with phase := Merging, role := Merger, claim := "LEG-9/merger" }

/-- `a` implements; it passed at `a1`, and the read of its own head stands. -/
def inputA : Task :=
  { (default : Task) with
    id := "a", line := [implStep], «at» := 1, state := TaskPassed, passedHead := "a1", joinedHead := "a1",
    joinedInputs := [{ key := "head:a", head := "a1" }], pullState := PullRequestOpen, pullHead := "a1" }

/-- `m` implements nothing: it needs `a`, joined at `a1` on its head `m1`, and its line is a review that attests `a`,
then the merge. It stands at its review. -/
def reviewer : Task :=
  { (default : Task) with
    id := "m", line := [reviewStep, mergeStep], «at» := 1, state := TaskRunning, needs := ["a"],
    joinedHead := "m1", joinedInputs := [{ key := "a", head := "a1" }], joinAttempt := 1,
    pullState := PullRequestOpen, pullHead := "m1" }

/-- Generation 2 of an attesting plan: `m`'s reviewer runs entry 1 of its review, its run open, its row not written;
`a`'s implementer ran entry 1. The record holds `m`'s pull request as the pull request of the fact. -/
def reviewing : State :=
  { (default : State) with
    issue := "LEG-9", tree := "LEG-9", generation := 2, owner := "LEG-9/architect", attests := true,
    pullRequest := { (default : PullRequest) with state := PullRequestOpen, head := "m1", number := 9, task := "m" },
    tasks := [inputA, reviewer],
    runs := [{ (default : Run) with
               task := "a", place := 1, role := Implementer, claim := "LEG-9/impl", entry := 1, given := true },
             { (default : Run) with
               task := "m", place := 1, role := Reviewer, claim := "LEG-9/reviewer", entry := 1, given := true }],
    openRuns := [{ (default : OpenRun) with
                   task := "m", place := 1, role := Reviewer, claim := "LEG-9/reviewer", entry := 1,
                   generation := 2 }] }

/-- The reviewer's own review of `m1` requesting changes, before it completes. -/
def changesRequested : ReviewFact :=
  { task := "m", state := DecisionChangesRequested, head := "m1", body := "a is wrong", person := false }

/-- The state the review fact leaves. -/
def afterReview : State := reviewFact reviewing 200 changesRequested

/-- **The route.** The handler fails `a` at `a1` and returns it to its implementation, and leaves `m` waiting for its
attestation at its review, whose row holds the request for changes and is not completed: `m`'s work does not stand
(`WorkStandsDoc`), the configuration `WorkNotStanding` names. -/
theorem handler_leaves_unstood :
    (afterReview.tasks.getD 1 default).state = TaskRunning ∧
    (afterReview.tasks.getD 1 default).wait = WaitAttestation ∧
    (rowAt afterReview.rows "m" 1 Reviewer).completed = 0 ∧
    (rowAt afterReview.rows "m" 1 Reviewer).decision.state = DecisionChangesRequested ∧
    ¬ WorkStandsDoc afterReview (afterReview.tasks.getD 1 default) ∧
    (afterReview.tasks.getD 0 default).state = TaskRunning ∧ (afterReview.tasks.getD 0 default).«at» = 1 ∧
    (evidenceOf afterReview.evidence "a" "m" 1).1.verdict = VerdictFail := by
  decide +kernel

/-- info: 'Workflow.ReviewHandler.handler_leaves_unstood' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms handler_leaves_unstood

/-- `a`'s next pass, at `a2`, as its implementer's completion and the read of its own head write it: `a` passed at
`a2`, its join and its read at `a2`. -/
def inputPassesAgain (s : State) : State :=
  let a : Task :=
    { s.tasks.getD 0 default with
      «at» := 1, state := TaskPassed, wait := "", passedHead := "a2", joinedHead := "a2",
      joinedInputs := [{ key := "head:a", head := "a2" }], pullHead := "a2" }
  { s with tasks := s.tasks.set 0 a }

/-- The close of the fact that passes `a` again. -/
def afterPass : State := (step (inputPassesAgain afterReview) (NewSettle 300)).1

/-- **The rule on the route.** Once `a` passed again, `m`'s join is ready and its work still does not stand: the close
rejoins it, so its review runs again: running at its review, waiting for its join, its join attempt raised. -/
theorem route_rejoins :
    (afterPass.tasks.getD 1 default).state = TaskRunning ∧ (afterPass.tasks.getD 1 default).wait = WaitJoin ∧
    (afterPass.tasks.getD 1 default).«at» = 1 ∧ (afterPass.tasks.getD 1 default).joinAttempt = 2 ∧
    ((step (inputPassesAgain afterReview) (NewSettle 300)).2.any
      (fun f => f.kind == EffectJoin && f.join.task == "m")) = true := by
  decide +kernel

/-! ## The sheet's state (`WorkNotStanding`, `progress-open-exclusions.md`) -/

/-- ProgressProof's `doneImpl` (`ProgressCloseCx.lean`, `infra-6532/progress` 248b4b43): `a` implements, done at `h1`. -/
def doneImpl : Task :=
  { (default : Task) with
    id := "a", line := [{ (default : LineStep) with
                          phase := Implementing, role := Implementer, claim := "i", implements := true }],
    «at» := 1, state := TaskDone, passedHead := "h1", joinedHead := "h1" }

/-- ProgressProof's `unstoodWait`: `w` implements nothing, needs `a`, and waits for its attestation at its test, whose row
is not written. -/
def unstoodWait : Task :=
  { (default : Task) with
    id := "w", line := [{ (default : LineStep) with phase := Testing, role := Tester, claim := "t", attests := true }],
    «at» := 1, state := TaskRunning, wait := WaitAttestation, needs := ["a"] }

/-- ProgressProof's `workUnstood`. -/
def workUnstood : State :=
  { (default : State) with attests := true, tasks := [doneImpl, unstoodWait], runningAgentsKnown := true }

/-- **The sheet's state now moves.** Its close rejoins `w`: running at its test, waiting for its join, the join asked;
the move ProgressProof's `NextMove` names `join` (M5). -/
theorem sheet_state_moves :
    ¬ WorkStandsDoc workUnstood unstoodWait ∧
    ((step workUnstood (NewSettle 300)).1.tasks.getD 1 default).wait = WaitJoin ∧
    ((step workUnstood (NewSettle 300)).1.tasks.getD 1 default).state = TaskRunning ∧
    ((step workUnstood (NewSettle 300)).2.any (fun f => f.kind == EffectJoin && f.join.task == "w")) = true := by
  decide +kernel

/-- info: 'Workflow.ReviewHandler.route_rejoins' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms route_rejoins
/-- info: 'Workflow.ReviewHandler.sheet_state_moves' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms sheet_state_moves

end ReviewHandler

end Workflow

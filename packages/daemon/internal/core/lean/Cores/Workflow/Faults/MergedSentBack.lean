import Cores.Workflow.MergedNeverBackStep
import Cores.Workflow.Faults.OnMainOutside

/-!
# MergedSentBack: three steps that send work on main back or take a failure of main, refuted by the guarantee

Each plant is `Workflow.step` except at one input, where it answers as the copy did before LEGION's rules of
2026-12-17 22:52Z and 2026-12-18 00:51Z (INFRA-3570: no step changes a task whose work is on main, except to close it).
Its answer is the copy's own answer on the same input with the on-main fact taken away, the fact then written back
into the answer: the same trick as `RevokeOnMain.skipOut`.

- `returnsMerged` (the model-coverage report's row 7): `b` implements, its own pull request merged to main, and its own
  tester fails it. The plant returns `b` to its implementation step, place 1, its count of returns 1.
- `rejoinsMerged` (the stale-join rejoin), a control since LEGION's decision of 2026-12-18 20:16Z: `i` implements
  nothing, passed, its own pull request merged to main, and its join of `a` went stale when `a` passed again at `a2`.
  The plant's settle rejoins `i`: running, a join asked, its count raised. The decision made that rejoin the rule, as
  main's engine has it (`workflow/attestation.go:672-677` at 689380f4): the plant's answer is now the copy's own, and
  it meets the guarantee, `i` not sent back from its rejoin (`rejoins_control`).
- `dropsMainFailure` (R7's refusal): `t`'s tester fails naming `a` and `c`, each on main by its own pull request. The
  plant takes the report and does nothing: no refusal. It sends nothing back, so only the refusal half of the
  guarantee (`MergedFailureRefused`) refutes it.
- `returnsOutside` (`Faults/OnMainOutside`, SeveralMerges' trace): `a` is done and a person merged its branch to main
  outside its own pull request, which stays open (`passedHeadOnMain`); `t`'s tester fails naming `a`. The plant reads
  "on main" as the own pull request alone, so `a` goes back to its implementation step, its count of returns 1.

Each input meets the one contract the statement reads (`Rows.Contract`). Each `fires` theorem is the control that the
plant's answer fails the half of the guarantee that refutes it; each `copy_` theorem is the control that the copy's own
answer on the same input keeps the merged task, or refuses the failure, so the plant differs from the copy; `control` is
the copy meeting the guarantee over every event (`step_merged_never_back`).
-/

namespace Workflow.Faults.MergedSentBack

open Workflow Workflow.MergedNeverBack

/-- The control: the copy meets the guarantee over every event. -/
theorem control : StepMergedNeverBack Workflow.step := step_merged_never_back

def issueKey : String := "LEG-7"
def treeKey : String := "LEG-1"
def owner : String := "LEG-1/architect"
def cTester : String := "LEG-7/tester"
def cImplA : String := "LEG-7/impl-a"
def cImplB : String := "LEG-7/impl-b"
def failBody : String := "{\"head\":\"h2\",\"verdict\":\"fail\"}"

def implStep (claim : String) : LineStep :=
  { (default : LineStep) with
    phase := Implementing, role := Implementer, claim, implements := true, type := TypeImplementation }

def testStep : LineStep :=
  { (default : LineStep) with phase := Testing, role := Tester, claim := cTester, attests := true, type := TypeTesting }

/-- The failure of the tester at `place` of `task`, naming `failed`, its read holding `inputs` at their heads
(`Witnesses/DoneInputs.attesterFail`). -/
def attesterFail (task : String) (place : Int64) (head : String) (inputs : List Input) (failed : List String) :
    Report :=
  { (default : Report) with
    key := task ++ "-fail", claim := cTester, role := Tester, task, generation := 3, serving := 3, entry := 1,
    commit := head, verdict := VerdictFail, summary := "tests fail", body := failBody,
    record := "rec-" ++ task, version := 1, session := "s-tester", failedTasks := failed,
    read := { task := task, position := place, entry := 1, attempt := 1, head := head, inputs := inputs } }

/-! ## Row 7: a merged task's own tester fails it -/

/-- `b` implements, line [implementer, tester], stands at its tester, its own pull request `pull`. -/
def ownTester (pull : String) : State :=
  { (default : State) with
    issue := issueKey, tree := treeKey, generation := 3, owner, attests := true,
    pullRequest := { (default : PullRequest) with state := pull, head := "b1", number := 12, task := "b" },
    movedAt := 100, runningAgentsKnown := true,
    runningAgents := [{ task := "b", place := 2, agent := "", claimAgent := cTester, childrenHeld := false }],
    tasks := [{ (default : Task) with
      id := "b", line := [implStep cImplA, testStep], «at» := 2, state := TaskRunning, passedHead := "b1",
      joinedHead := "b1", joinAttempt := 1, pullState := pull, pullHead := "b1" }],
    runs := [{ (default : Run) with task := "b", place := 1, role := Implementer, claim := cImplA, entry := 1, given := true },
             { (default : Run) with task := "b", place := 2, role := Tester, claim := cTester, entry := 1, given := true }] }

def testerEvent : Event := NewReport 200 (attesterFail "b" 2 "b1" [{ key := "b", head := "b1" }] [])

theorem ownTester_contract : Rows.Contract (ownTester PullRequestMerged) := by
  unfold Rows.Contract Rows.ImplementsAtSteps
  decide +kernel

/-- The copy's answer with `b`'s pull request open, `b`'s merge written back. -/
def returnsOut : State × List Effect :=
  let o := step (ownTester PullRequestOpen) testerEvent
  ({ o.1 with tasks := o.1.tasks.map fun t => { t with pullState := PullRequestMerged } }, o.2)

def returnsMerged (s : State) (e : Event) : State × List Effect :=
  if s = ownTester PullRequestMerged ∧ e = testerEvent then returnsOut else step s e

theorem returns_at : returnsMerged (ownTester PullRequestMerged) testerEvent = returnsOut := by
  simp only [returnsMerged, and_self, ↓reduceIte]

/-- The plant fires: it sends `b` back to place 1, its count of returns 1, its pull request merged. -/
theorem returns_fires :
    onMain ((ownTester PullRequestMerged).tasks.getD 0 default) = true ∧
    (returnsOut.1.tasks.getD 0 default).«at» = 1 ∧ (returnsOut.1.tasks.getD 0 default).pass = 1 ∧
    (returnsOut.1.tasks.getD 0 default).state = TaskRunning ∧
    ¬ NoneSentBack (ownTester PullRequestMerged) returnsOut := by
  decide +kernel

/-- The copy refuses the failure (FAILED_INPUTS_ON_MAIN) and keeps `b`. -/
theorem copy_keeps_own :
    NoneSentBack (ownTester PullRequestMerged) (step (ownTester PullRequestMerged) testerEvent) ∧
    (step (ownTester PullRequestMerged) testerEvent).2.map (fun f => (f.kind, f.refuse.code)) =
      [(EffectRefuse, "FAILED_INPUTS_ON_MAIN")] := by
  decide +kernel

theorem returns_refuted : ¬ StepMergedNeverBack returnsMerged := by
  intro h
  have hn := (h _ testerEvent ownTester_contract).1
  rw [returns_at] at hn
  exact returns_fires.2.2.2.2 hn

/-! ## The settle rejoins a merged task whose join went stale -/

/-- `a` passed at a2; `i` implements nothing, needs `a`, its one step a tester that attests `a`, its join took `a` at
a1, it passed, its own pull request `pull`. -/
def staleJoin (pull : String) : State :=
  { (default : State) with
    issue := issueKey, tree := treeKey, generation := 3, owner, attests := true,
    pullRequest := { (default : PullRequest) with state := PullRequestOpen, head := "a2", number := 12, task := "a" },
    movedAt := 100, runningAgentsKnown := true,
    tasks := [{ (default : Task) with
        id := "a", line := [implStep cImplA], «at» := 1, state := TaskPassed, passedHead := "a2", joinedHead := "a2",
        joinedInputs := [{ key := "head:a", head := "a2" }], pullState := PullRequestOpen, pullHead := "a2" },
      { (default : Task) with
        id := "i", line := [testStep], «at» := 1, state := TaskPassed, needs := ["a"], passedHead := "i1",
        joinedHead := "i1", joinedInputs := [{ key := "a", head := "a1" }], joinAttempt := 1, pullState := pull,
        pullHead := "i1" }],
    runs := [{ (default : Run) with task := "a", place := 1, role := Implementer, claim := cImplA, entry := 2, given := true },
             { (default : Run) with task := "i", place := 1, role := Tester, claim := cTester, entry := 1, given := true }] }

def settleEvent : Event := NewSettle 300

theorem staleJoin_contract : Rows.Contract (staleJoin PullRequestMerged) := by
  unfold Rows.Contract Rows.ImplementsAtSteps
  decide +kernel

/-- The copy's settle with `i`'s pull request open, `i`'s merge written back. -/
def rejoinsOut : State × List Effect :=
  let o := step (staleJoin PullRequestOpen) settleEvent
  ({ o.1 with tasks := o.1.tasks.map fun t => if t.id == "i" then { t with pullState := PullRequestMerged } else t },
    o.2)

def rejoinsMerged (s : State) (e : Event) : State × List Effect :=
  if s = staleJoin PullRequestMerged ∧ e = settleEvent then rejoinsOut else step s e

theorem rejoins_at : rejoinsMerged (staleJoin PullRequestMerged) settleEvent = rejoinsOut := by
  simp only [rejoinsMerged, and_self, ↓reduceIte]

/-- Two states are equal where each field is. -/
private theorem state_eq {a b : State} (issue : a.issue = b.issue) (tree : a.tree = b.tree)
    (generation : a.generation = b.generation) (owner : a.owner = b.owner) (lingers : a.lingers = b.lingers)
    (mergerOwed : a.mergerOwed = b.mergerOwed) (receipts : a.receipts = b.receipts) (attests : a.attests = b.attests)
    (evidence : a.evidence = b.evidence) (told : a.told = b.told) (pullRequest : a.pullRequest = b.pullRequest)
    (implementer : a.implementer = b.implementer) (movedAt : a.movedAt = b.movedAt) (tasks : a.tasks = b.tasks)
    (runs : a.runs = b.runs) (rows : a.rows = b.rows) (applied : a.applied = b.applied) (owed : a.owed = b.owed)
    (lastEffect : a.lastEffect = b.lastEffect) (planRoles : a.planRoles = b.planRoles)
    (outOfWorkflow : a.outOfWorkflow = b.outOfWorkflow) (ownArchitect : a.ownArchitect = b.ownArchitect)
    (childrenWait : a.childrenWait = b.childrenWait) (childrenWaitedAt : a.childrenWaitedAt = b.childrenWaitedAt)
    (openChildren : a.openChildren = b.openChildren) (beneath : a.beneath = b.beneath) (resting : a.resting = b.resting)
    (linked : a.linked = b.linked) (closeHeld : a.closeHeld = b.closeHeld) (entries : a.entries = b.entries)
    (agentWaiters : a.agentWaiters = b.agentWaiters) (runningAgentsKnown : a.runningAgentsKnown = b.runningAgentsKnown)
    (runningAgents : a.runningAgents = b.runningAgents) (openRuns : a.openRuns = b.openRuns)
    (treeWaits : a.treeWaits = b.treeWaits) (mergeCannotLand : a.mergeCannotLand = b.mergeCannotLand) : a = b := by
  cases a; cases b
  try dsimp only at *
  subst_eqs
  rfl

/-- Two tasks are equal where each field is. -/
private theorem task_eq {a b : Task} (id : a.id = b.id) (line : a.line = b.line) («at» : a.«at» = b.«at»)
    (state : a.state = b.state) (pass : a.pass = b.pass) (ownersRetro : a.ownersRetro = b.ownersRetro)
    (retroHeldTold : a.retroHeldTold = b.retroHeldTold) (needs : a.needs = b.needs)
    (passedHead : a.passedHead = b.passedHead) (joinedHead : a.joinedHead = b.joinedHead)
    (joinedInputs : a.joinedInputs = b.joinedInputs) (joinAttempt : a.joinAttempt = b.joinAttempt)
    (wait : a.wait = b.wait) (joinBlocked : a.joinBlocked = b.joinBlocked)
    (joinUnqueued : a.joinUnqueued = b.joinUnqueued)
    (pullState : a.pullState = b.pullState) (pullHead : a.pullHead = b.pullHead)
    (pullMergeForward : a.pullMergeForward = b.pullMergeForward)
    (pullMergedIntoIssueBase : a.pullMergedIntoIssueBase = b.pullMergedIntoIssueBase)
    (agentHeldByChildren : a.agentHeldByChildren = b.agentHeldByChildren)
    (passedHeadOnMain : a.passedHeadOnMain = b.passedHeadOnMain) (readCompared : a.readCompared = b.readCompared)
    (readComparedKnown : a.readComparedKnown = b.readComparedKnown) (pullRepo : a.pullRepo = b.pullRepo)
    (pullNumber : a.pullNumber = b.pullNumber) (gateSnapshot : a.gateSnapshot = b.gateSnapshot)
    (forward : a.forward = b.forward) : a = b := by
  cases a; cases b
  try dsimp only at *
  subst_eqs
  rfl

/-- Two effects are equal where each field is. -/
private theorem effect_eq {a b : Effect} (id : a.id = b.id) (kind : a.kind = b.kind) (owe : a.owe = b.owe)
    (notice : a.notice = b.notice) (refuse : a.refuse = b.refuse) («open» : a.«open» = b.«open»)
    (close : a.close = b.close) (moot : a.moot = b.moot) (step : a.step = b.step) (read : a.read = b.read)
    (merge : a.merge = b.merge) (tell : a.tell = b.tell) (late : a.late = b.late) (inputs : a.inputs = b.inputs)
    (join : a.join = b.join) (agentWait : a.agentWait = b.agentWait) (message : a.message = b.message)
    (forward : a.forward = b.forward) : a = b := by
  cases a; cases b
  try dsimp only at *
  subst_eqs
  rfl

/-- Two lists of the same length are equal where each element is. -/
private theorem list_eq {α : Type} [Inhabited α] {l m : List α} (hlen : l.length = m.length)
    (h : ∀ i, i < l.length → l.getD i default = m.getD i default) : l = m :=
  List.ext_getElem hlen fun i h₁ _ => by
    rw [List.getElem_eq_getD (default : α), List.getElem_eq_getD (default : α)]
    exact h i h₁

/-- `i`'s join on its rejoin (`rejoinAttester`): its join's second attempt, at its tester's place 1, from its test, with
the rejoin's reason, not carried, and no gate snapshot. -/
private def iJoin : Join :=
  { task := "i", attempt := 2, role := Tester, place := 1, phase := Testing, «from» := Testing, reason := rejoinReason,
    carried := false, snapshot := { present := false, head := "", generation := 0, compared := [], needed := [] } }

/-- A join is `iJoin` where each of its fields, and each field of its snapshot, is `iJoin`'s. -/
private theorem join_iJoin {j : Join} (task : j.task = "i") (attempt : j.attempt = 2) (role : j.role = Tester)
    (place : j.place = 1) (phase : j.phase = Testing) («from» : j.«from» = Testing) (reason : j.reason = rejoinReason)
    (carried : j.carried = false) (present : j.snapshot.present = false) (head : j.snapshot.head = "")
    (generation : j.snapshot.generation = 0) (compared : j.snapshot.compared = [])
    (needed : j.snapshot.needed = []) : j = iJoin := by
  rcases j with ⟨_, _, _, _, _, _, _, _, ⟨_, _, _, _, _⟩⟩
  try dsimp only at *
  subst_eqs
  rfl

/-- The copy's settle with `i`'s pull request open, its merge written back, is the copy's settle with it merged, read
field by field: each field of the state, each field of each of its two tasks, and each field of each of the two
effects (the read of `a`'s head and `i`'s join), each by its own kernel check, not one check of the whole pair. The
kernel does not reduce a check of `i`'s join on one settle against the same join on the other, though both are equal
field by field, so each settle's join is checked against the literal join `iJoin`, field by field, instead. -/
private theorem rejoins_same : rejoinsOut = step (staleJoin PullRequestMerged) settleEvent := by
  refine Prod.ext ?_ ?_
  · apply state_eq
    case tasks =>
      have hl : rejoinsOut.1.tasks.length = 2 := by decide +kernel
      refine list_eq (by decide +kernel) fun i hi => ?_
      have hi2 : i < 2 := by omega
      match i, hi2 with
      | 0, _ => apply task_eq <;> decide +kernel
      | 1, _ => apply task_eq <;> decide +kernel
      | _ + 2, h => exact absurd h (by omega)
    all_goals decide +kernel
  · have hl : rejoinsOut.2.length = 2 := by decide +kernel
    refine list_eq (by decide +kernel) fun i hi => ?_
    have hi2 : i < 2 := by omega
    match i, hi2 with
    | 0, _ => apply effect_eq <;> decide +kernel
    | 1, _ =>
      apply effect_eq
      case join =>
        have h1 : (rejoinsOut.2.getD 1 default).join = iJoin := by apply join_iJoin <;> decide +kernel
        have h2 : ((step (staleJoin PullRequestMerged) settleEvent).2.getD 1 default).join = iJoin := by
          apply join_iJoin <;> decide +kernel
        exact h1.trans h2.symm
      all_goals decide +kernel
    | _ + 2, h => exact absurd h (by omega)

/-- **Control of LEGION's 2026-12-18 20:16Z rule**, the plant `rejoins_refuted` refuted before it: the copy's settle
rejoins the merged `i`, as the plant does, so the plant's answer is the copy's own; `i` runs, waits for its join, its
count raised, and it meets the guarantee: it implements nothing and is not sent back from its rejoin. -/
theorem rejoins_control :
    onMain ((staleJoin PullRequestMerged).tasks.getD 1 default) = true ∧
    rejoinsOut = step (staleJoin PullRequestMerged) settleEvent ∧
    (rejoinsOut.1.tasks.getD 1 default).state = TaskRunning ∧ (rejoinsOut.1.tasks.getD 1 default).wait = WaitJoin ∧
    (rejoinsOut.1.tasks.getD 1 default).pass = 1 ∧ NoneSentBack (staleJoin PullRequestMerged) rejoinsOut ∧
    RejoinedNotBack ((staleJoin PullRequestMerged).tasks.getD 1 default) (rejoinsOut.1.tasks.getD 1 default) := by
  refine ⟨?_, rejoins_same, ?_, ?_, ?_, ?_, ?_⟩ <;> decide +kernel

/-! ## R7's refusal: a failure that names only merged work -/

/-- `id`, done at `head` after its one implementation step, its own pull request merged to main. -/
def doneMerged (id claim head : String) : Task :=
  { (default : Task) with
    id, line := [implStep claim], «at» := 1, state := TaskDone, passedHead := head, joinedHead := head,
    joinedInputs := [{ key := "head:" ++ id, head := head }], pullState := PullRequestMerged }

/-- The integration task `t` implements nothing, reads `a` and `c`, both done and merged to main, and runs its one
tester, which attests both (`Witnesses/RevokeInputs.allOnMain`, with the running agents the loader gives). -/
def mainFailure : State :=
  { (default : State) with
    issue := issueKey, tree := treeKey, generation := 3, owner, attests := true,
    pullRequest := { (default : PullRequest) with state := PullRequestOpen, head := "t1", number := 12, task := "t" },
    movedAt := 100, runningAgentsKnown := true,
    runningAgents := [{ task := "t", place := 1, agent := "", claimAgent := cTester, childrenHeld := false }],
    tasks := [doneMerged "a" cImplA "a1", doneMerged "c" cImplB "c1",
      { (default : Task) with
        id := "t", line := [testStep], «at» := 1, state := TaskRunning, needs := ["a", "c"], joinedHead := "t0",
        joinedInputs := [{ key := "a", head := "a0" }, { key := "c", head := "c0" }], joinAttempt := 1,
        pullState := PullRequestOpen, pullHead := "t1" }],
    runs := [{ (default : Run) with task := "a", place := 1, role := Implementer, claim := cImplA, entry := 1, given := true },
             { (default : Run) with task := "c", place := 1, role := Implementer, claim := cImplB, entry := 1, given := true },
             { (default : Run) with task := "t", place := 1, role := Tester, claim := cTester, entry := 1, given := true }] }

/-- `t`'s tester fails naming `a` and `c`, its read holding them at `a1` and `c1`. -/
def tReport : Report :=
  attesterFail "t" 1 "t1" [{ key := "a", head := "a1" }, { key := "c", head := "c1" }] ["a", "c"]

def mainFailureEvent : Event := NewReport 200 tReport

theorem mainFailure_contract : Rows.Contract mainFailure := by
  unfold Rows.Contract Rows.ImplementsAtSteps
  decide +kernel

/-- What a rule with no refusal of a failure of main answers: the report taken, nothing done. -/
def dropsOut : State × List Effect := (mainFailure, [])

def dropsMainFailure (s : State) (e : Event) : State × List Effect :=
  if s = mainFailure ∧ e = mainFailureEvent then dropsOut else step s e

theorem drops_at : dropsMainFailure mainFailure mainFailureEvent = dropsOut := by
  simp only [dropsMainFailure, and_self, ↓reduceIte]

/-- The plant fires: the report is judged and current, it is no late review, its failure names `a` and `c`, both
merged to main, and the plant neither refuses it nor sends any task back. -/
theorem drops_fires :
    Workflow.Judged mainFailure tReport ∧ Workflow.Current mainFailure tReport ∧
    Case.late mainFailure tReport = false ∧
    failureNames mainFailure tReport = ["a", "c"] ∧
    (∀ id ∈ failureNames mainFailure tReport, onMain (taskOf mainFailure.tasks id).1 = true) ∧
    NoneSentBack mainFailure dropsOut ∧ dropsOut.2 = [] := by
  decide +kernel

/-- The copy refuses the failure (FAILED_INPUTS_ON_MAIN): its state as it was but for the effect allocator, the key not
spent. -/
theorem copy_refuses_main :
    (step mainFailure mainFailureEvent).1 = { mainFailure with lastEffect := mainFailure.lastEffect + 1 } ∧
    (step mainFailure mainFailureEvent).2.map (fun f => (f.kind, f.refuse.code)) =
      [(EffectRefuse, "FAILED_INPUTS_ON_MAIN")] := by
  decide +kernel

theorem drops_refuted : ¬ StepMergedNeverBack dropsMainFailure := by
  intro h
  obtain ⟨hJ, hC, hl, hn, hall, -, hnil⟩ := drops_fires
  have hR := (h _ mainFailureEvent mainFailure_contract).2 rfl hJ hC hl
    (by show failureNames mainFailure tReport ≠ []; rw [hn]; decide) hall
  rw [drops_at] at hR
  obtain ⟨-, f, hf, -⟩ := hR
  rw [hnil] at hf
  exact absurd hf (by simp)

/-! ## A person's merge outside the own pull request (`Faults/OnMainOutside`) -/

open Workflow.Faults.OnMainOutside in
theorem outside_contract : Rows.Contract onMainCase := by
  unfold Rows.Contract Rows.ImplementsAtSteps
  decide +kernel

open Workflow.Faults.OnMainOutside in
/-- The copy's answer with `a`'s outside merge unknown, `a`'s fact written back: "on main" read as the own pull request
alone. -/
def outsideOut : State × List Effect :=
  let o := step ownPullCase (NewReport 200 failsA)
  ({ o.1 with tasks := o.1.tasks.map fun t => if t.id == "a" then { t with passedHeadOnMain := true } else t }, o.2)

open Workflow.Faults.OnMainOutside in
def returnsOutside (s : State) (e : Event) : State × List Effect :=
  if s = onMainCase ∧ e = NewReport 200 failsA then outsideOut else step s e

open Workflow.Faults.OnMainOutside in
theorem outside_at : returnsOutside onMainCase (NewReport 200 failsA) = outsideOut := by
  simp only [returnsOutside, and_self, ↓reduceIte]

open Workflow.Faults.OnMainOutside in
/-- The plant fires: `a`, on main by the outside merge alone, goes back to its implementation step, running, its count
of returns 1. -/
theorem outside_fires :
    onMain (onMainCase.tasks.getD 0 default) = true ∧
    onMainByOwnPullRequest (onMainCase.tasks.getD 0 default) = false ∧
    (outsideOut.1.tasks.getD 0 default).state = TaskRunning ∧ (outsideOut.1.tasks.getD 0 default).pass = 1 ∧
    ¬ NoneSentBack onMainCase outsideOut := by
  decide +kernel

open Workflow.Faults.OnMainOutside in
/-- The copy refuses the failure (FAILED_INPUTS_ON_MAIN) and keeps `a`. -/
theorem copy_keeps_outside :
    NoneSentBack onMainCase (step onMainCase (NewReport 200 failsA)) ∧
    (step onMainCase (NewReport 200 failsA)).2.map (fun f => (f.kind, f.refuse.code)) =
      [(EffectRefuse, "FAILED_INPUTS_ON_MAIN")] := by
  decide +kernel

theorem outside_refuted : ¬ StepMergedNeverBack returnsOutside := by
  intro h
  have hn := (h _ (NewReport 200 OnMainOutside.failsA) outside_contract).1
  rw [outside_at] at hn
  exact outside_fires.2.2.2.2 hn

/-- info: 'Workflow.Faults.MergedSentBack.returns_refuted' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms returns_refuted
/-- info: 'Workflow.Faults.MergedSentBack.copy_keeps_own' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms copy_keeps_own
/-- info: 'Workflow.Faults.MergedSentBack.rejoins_control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms rejoins_control
/-- info: 'Workflow.Faults.MergedSentBack.drops_refuted' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms drops_refuted
/-- info: 'Workflow.Faults.MergedSentBack.copy_refuses_main' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms copy_refuses_main
/-- info: 'Workflow.Faults.MergedSentBack.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control
/-- info: 'Workflow.Faults.MergedSentBack.outside_refuted' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms outside_refuted
/-- info: 'Workflow.Faults.MergedSentBack.copy_keeps_outside' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms copy_keeps_outside

end Workflow.Faults.MergedSentBack

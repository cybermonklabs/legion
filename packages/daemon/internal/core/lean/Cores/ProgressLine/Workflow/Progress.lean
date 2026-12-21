import Cores.ProgressLine.Workflow.Fact
import Cores.ProgressLine.Workflow.Rows.Inputs

namespace ProgressLine
open _root_.Workflow

/-!
# Progress: after every fact, every open task of an issue that wants agents has a next move

INFRA-6532, shape A as LEGION agreed it on 2026-12-17 at 22:45Z (dispatch://INFRA-3570/comment/09acc0d3-4179-4a5c-b1ec-ff50373308a7,
the operator's frame of 22:17Z: "the model makes guarantees about the correctness of the system, and not just that it
happens to match the code"), with M8 as LEGION decided it at 23:07Z.

A **fact** is what the engine applies to one issue in one transaction (`Fact.lean`, shared with the no-obsolete-hold
invariant): its acts (the engine's writes, `EngineWrite`, and the core's events), then its close, in the order Go runs
it with LEGION's fix of the held start (`closeFact`: HeldReleaseFix 216cc20f, `HeldRelease.closeFact`; the hand-offs
before the `AgentAvailable` as on main, `workflow/run_end.go:125-144` at 6ad3bb3e; Main's decisions of 2026-12-18 and
2026-12-19): the core's `Settle`, the engine's acts at the end of that apply and the hand-offs they queued (`CloseAct`:
the starts and run ends the `Settle` queued, the start of each task it made ready, and the hand-off of each start
queued, a `SettleStart` then `AwaitAgent`), then `AgentAvailable` at the issue's generation (`workflow/run_end.go:121-165`
calls `corerun/workflowcore/events.go:68-87` at daemon-cutover 8ddf85a2), then that apply's own end (`AvailAct`: the
start of each held start the hand-on released, `corerun/workflowcore/carry.go:1051-1079` at 216cc20f).

A task is **open** when the core has not finished it: it is not verifying or done, and its own pull request did not
merge to main after its steps passed (`Finished`, which is the copy's `inputDone`: R7, R12, R24).

A **next move** (`NextMove`) is an act someone owes the task, which the spec names, and which moves it (the release
lemmas, `ProgressRelease.lean`):

- M1 `owed`: Legion owes the start of its step (R7; INFRA-6532 R7's `step` row): the delivery.
- M2 `held`: the start is held because its agent does another step (R6; the held start row of R7,
  dispatch://INFRA-6532/ask/bbf64aa1-900e-47bb-9c09-b7d4782148d2): something holds the agent (`Blocked`: a running step,
  or an earlier held start), and each task that holds that agent can move itself. A held start whose agent is free is
  no move (Main, 2026-12-19): the close's `AgentAvailable` leaves none (`HeldBlocked`).
- M3 `report`: the run of its step is open and its report is owed (R17, R34, R42's silence sweep). The task has
  started: a task waiting at no act stands at no step (`Retro.place_zero_no_step`), so an open run at its place 0 is
  no run of its step, and its report moves no step of it (Main, 2026-12-20, on RunStartCheck's 1f: the retro beside
  the merge left open under a stopped task that waits at no act for its needs, `plan_stop.go:484-491` at 1f57adef, a
  named gap pending t-retro-end, `infra-6532/retro-end-main` 1c68939d, `Engine.endRetroBesideMerge`; `Faults/RetroAtNoAct.lean`).
  The proofs build M3 only for a task that has started (`Close.idle_direct`); a task
  waiting at no act moves by M9 or M6 (`Close.byRank_next`).
- M4 `read`: the read of its own head is due (R24).
- M5 `join`: its join is asked (R8, R24).
- M6 `waitsOn`: it waits for another open task's milestone (R7, R24), and that task can move. `NextMove` is inductive,
  so a chain of waits is finite: a cycle has no next move (R29: "complete event waits have no cycle").
- M7 `notice`: a notice is owed to someone who can act (R13, R42), under the hypothesis `reaches` that the notice reaches
  them, which the notice core proves (t-notices).
- M8 `mergeQueued`: its merge waits in GitHub's merge queue (R13: "It waits for what GitHub waits for"; R40 and R42 put
  a queue entry still for 180 minutes on the controller's list). LEGION, 2026-12-17 23:07Z.
- M6 `needsWait` and M9 `startReady` (R7): a task that has not started waits on a need that can move, or, every need
  done, the engine starts it (Main, 2026-12-18).

`Progressing` is the guarantee. The input's contract (`Contract`), the writes the engine may make between events
(`EngineWrite`) and the contract on a fact's acts and close (`FactActs`, `CloseOK`) are its hypotheses, each with the
Go that keeps it.
-/

namespace Workflow
namespace Progress

/-! ## Open -/

/-- An open task: a task of the state that is not finished (`Finished`, `Fact.lean`). -/
def OpenTask (s : State) (t : Task) : Prop := t ∈ s.tasks ∧ Finished t = false

/-! ## The direct moves (`StartOwed`, `ReadDue`, `Attesting`, `OpenRunAt` are in `Fact.lean`) -/

/-- A step whose report the core may take and leave its task at the step, waiting for an act it tells: a review's round
(M7), an implementation whose pull request is at another head (M7), a merge (M8, or the engine's take). A planning,
retro, testing or plan step's report the core takes always moves its task (`report`, `Step.lean:656-671`; the verdict
is pass or fail by `EventOK`), and an acceptance takes no report (`ACCEPTANCE_IS_SIGN_OFF`). -/
def WaitsAfterReport (t : Task) : Prop :=
  phaseAt t = Reviewing ∨ phaseAt t = Implementing ∨ phaseAt t = Merging

instance (t : Task) : Decidable (WaitsAfterReport t) := by unfold WaitsAfterReport; infer_instance

/-- M3, R17 and R34: the run of the task's step at its place, of the issue's generation, is open, and its report is
owed: the row of its place and role is not completed (`report` writes `completed`, `Step.lean:617`), or the step is one
whose taken report always moves the task, so a completed row there is an earlier run's (the core writes a fresh row
only where `enter` enters the place, `enteredRow`; a rejoin's start after its join, `rejoinAttester`, enters none). -/
def ReportOwed (s : State) (t : Task) : Prop :=
  ∃ r ∈ s.openRuns, r.task = t.id ∧ r.place = t.«at» ∧ r.generation = s.generation ∧
    ((rowAt s.rows t.id t.«at» r.role).completed = 0 ∨ ¬ WaitsAfterReport t)

instance (s : State) (t : Task) : Decidable (ReportOwed s t) := by unfold ReportOwed; infer_instance

/-- The run of the task's step at its place, of the issue's generation, is open, the task stands at a step that may
wait after its report, and the core took that report: the row is completed. What that report left is read by the cases
M7 and M8. -/
def ReportTaken (s : State) (t : Task) : Prop :=
  ∃ r ∈ s.openRuns, r.task = t.id ∧ r.place = t.«at» ∧ r.generation = s.generation ∧
    (rowAt s.rows t.id t.«at» r.role).completed ≠ 0 ∧ WaitsAfterReport t

instance (s : State) (t : Task) : Decidable (ReportTaken s t) := by unfold ReportTaken; infer_instance

/-! ## M2: a held start and what holds its agent -/

/-- The agent the held start at index `i` waits for, as `agentWaitReady` reads it (`Step.lean:161-168`): the agent its
start runs under now, the stored claim of the task's own open run at that place where the record holds one. -/
def heldIdentity (s : State) (i : Nat) : AgentIdentity :=
  let w := s.agentWaiters.getD i default
  let t := s.tasks.getD (taskIndex s.tasks w.task).1 default
  if (stepAt t w.place).2 then startIdentity s t (stepAt t w.place).1 w.claim
  else { planned := w.agent, claim := w.claimAgent }

/-- The task waits for its agent on the core's held start at index `i` (R6; INFRA-6532 R7's held start row): the start
is the core's own (`episode ≠ 0`, `README.md`, "The input's contracts"), of the issue's generation, valid
(`invalidAgentWait`, `Step.lean:88-103`), and not held by children. -/
def HeldStart (s : State) (t : Task) (i : Nat) : Prop :=
  i < s.agentWaiters.length ∧ (s.agentWaiters.getD i default).task = t.id ∧
    (s.agentWaiters.getD i default).place = t.«at» ∧ (s.agentWaiters.getD i default).generation = s.generation ∧
    (s.agentWaiters.getD i default).episode ≠ 0 ∧ invalidAgentWait s (s.agentWaiters.getD i default) = "" ∧
    (s.agentWaiters.getD i default).childrenHeld = false

instance (s : State) (t : Task) (i : Nat) : Decidable (HeldStart s t i) := by unfold HeldStart; infer_instance

/-- An occupant of the running steps holds the agent the held start at index `i` waits for (`agentRunning`'s branch
over the record's running steps, `Step.lean:40-45`). -/
def OccupantHolds (s : State) (i : Nat) (a : AgentOccupant) : Prop :=
  a ∈ s.runningAgents ∧ a.task ≠ (s.agentWaiters.getD i default).task ∧ a.childrenHeld = false ∧
    agentsMatch (heldIdentity s i) { planned := a.agent, claim := a.claimAgent } = true

instance (s : State) (i : Nat) (a : AgentOccupant) : Decidable (OccupantHolds s i a) := by
  unfold OccupantHolds; infer_instance

/-- A held start before the one at index `i` holds the same agent (`agentWaitReady`, `Step.lean:170-174`). -/
def EarlierHolds (s : State) (i j : Nat) : Prop :=
  j < i ∧ (s.agentWaiters.getD j default).generation = s.generation ∧
    (s.agentWaiters.getD j default).childrenHeld = false ∧ invalidAgentWait s (s.agentWaiters.getD j default) = "" ∧
    (taskIndex s.tasks (s.agentWaiters.getD j default).task).2 = true ∧
    (s.tasks.getD (taskIndex s.tasks (s.agentWaiters.getD j default).task).1 default).state = TaskRunning ∧
    (s.tasks.getD (taskIndex s.tasks (s.agentWaiters.getD j default).task).1 default).agentHeldByChildren = false ∧
    agentsMatch (heldIdentity s i)
      { planned := (s.agentWaiters.getD j default).agent, claim := (s.agentWaiters.getD j default).claimAgent } = true

instance (s : State) (i j : Nat) : Decidable (EarlierHolds s i j) := by unfold EarlierHolds; infer_instance

/-- Something holds the agent the held start at index `i` waits for: an occupant of the running steps, or an earlier
held start of the generation (Go's `agentWaitReady` is false, `Step.lean:169-174`). -/
def Blocked (s : State) (i : Nat) : Prop := (∃ a, OccupantHolds s i a) ∨ ∃ j, EarlierHolds s i j

/-- Every held start of a task that waits for its agent has a blocker (`Blocked`): no held start's agent is free. The
close's `AgentAvailable` leaves this (`agentAvailable_blocked`, `ProgressHeldBlocked.lean`). -/
def HeldBlocked (s : State) : Prop :=
  ∀ t ∈ s.tasks, t.state = TaskRunning → t.wait = WaitAgent → ∀ i, HeldStart s t i → Blocked s i

/-! ## M6: what an attesting task waits for in another task -/

/-- The inputs an attester `u` reads at some attesting place: its own id where it implements, else the implementation
inputs of its needs (`attestedPass`, `Attest.lean:597-599`). -/
def attesterInputs (s : State) (u : Task) : List String :=
  if implements u then [u.id] else implementationInputs s.tasks u

/-- The ids `taskAttested s a` reads (`growAttested`, `Attest.lean:589-618`): `a` itself, and every input of an
attester that is covered and reads an id it reads. -/
inductive AttestReach (s : State) (a : String) : String → Prop
  | self : AttestReach s a a
  | via {v : Task} {x y : String} : v ∈ s.tasks → v.line.any (fun step => step.attests) = true →
      attesterCovered s v = true → AttestReach s a y → y ∈ attesterInputs s v → x ∈ attesterInputs s v →
      AttestReach s a x

/-- R7 and R24: what the attesting task `t` waits for in the other task `u`, each a term of the settle's gates. -/
inductive WaitsFor (s : State) (t : Task) : Task → Prop
  /-- R7, "Legion starts a task when each task that it needs passed its last step": an input its join takes has not
  passed (`joinInputs`, `Attest.lean:107-116`). -/
  | input {u : Task} : u ∈ s.tasks → u.id ∈ t.needs ++ implementationInputs s.tasks t →
      (stepsPassed u = false ∨ u.passedHead = "") → Finished u = false → WaitsFor s t u
  /-- R7, R24: a need is not done (`inputsDone`, `Attest.lean:554-555`), which the finish and the gate read. -/
  | need {u : Task} : u ∈ s.tasks → u.id ∈ t.needs → Finished u = false → WaitsFor s t u
  /-- R24, the merge's gate: another task is not done (`mergeAttested`, `Attest.lean:743-745`). -/
  | gate {u : Task} : merges t = true → t.wait = WaitAttestation → u ∈ s.tasks → u.id ≠ t.id → Finished u = false →
      WaitsFor s t u
  /-- R24: an attester that reads an id `t`'s attestation reads (`AttestReach`) has not covered it (`taskAttested`,
  `attesterCovered`, `Attest.lean:576-618`). -/
  | attester {u : Task} {x : String} : u ∈ s.tasks → u.id ≠ t.id → u.line.any (fun step => step.attests) = true →
      AttestReach s t.id x → x ∈ attesterInputs s u → attesterCovered s u = false → Finished u = false →
      WaitsFor s t u
  /-- R24: an attester that reads an id `t`'s attestation reads has not covered it, and is itself finished, so no
  rerun takes it (LEGION 2026-12-18, the done attester whose input went back to running): its coverage fails on an
  input `w` of its own that has not passed its steps (`attesterCovered`'s `id != u.id && !stepsPassed input`,
  `Attest.lean:650-661`), and `t` waits for that input. -/
  | throughFinished {u w : Task} {x : String} : u ∈ s.tasks → u.id ≠ t.id →
      u.line.any (fun step => step.attests) = true → AttestReach s t.id x → x ∈ attesterInputs s u →
      attesterCovered s u = false → Finished u = true →
      w ∈ s.tasks → w.id ∈ attesterInputs s u → w.id ≠ u.id → stepsPassed w = false → Finished w = false →
      WaitsFor s t w

/-! ## M7 and M8 -/

/-- The kind of the engine's notice to the architect at the close of the issue's own pull request unmerged
(`workflow/pullrequest.go:1937-1938` at daemon-cutover 3e5132c7). -/
def NoticePullRequestClosed : String := "pr-closed-unmerged"

/-- M7: a notice the core, or the engine for it, owes the recipient who can act, by the configuration the task stands
in. Each configuration names its notice by recipient, kind, task and place. -/
inductive NoticeOwed (s : State) (t : Task) : Notice → Prop
  /-- R13 and R42: an accepting step waits for its owner's sign-off (`enter`'s accepting branch, `Step.lean:267-269`;
  `report` refuses the architect's completion as `ACCEPTANCE_IS_SIGN_OFF`, `Step.lean:540-541`). -/
  | acceptance : Idle t → phaseAt t = Accepting →
      NoticeOwed s t { (default : Notice) with to := s.owner, kind := NoticePhaseFinished, task := t.id, place := t.«at» }
  /-- R13: the implementer completed at a commit its own pull request is not at, and the owner is told
  (`tellPullRequestAtAnotherHead`, `Held.lean:20-25`, from `report`, `Step.lean:659-660`, and `pullRequestEvent`,
  `Step.lean:506-507`). -/
  | pullRequestElsewhere : Idle t → phaseAt t = Implementing → ReportTaken s t →
      NoticeOwed s t { (default : Notice) with to := s.owner, kind := NoticePullRequestMissing, task := t.id, place := t.«at» }
  /-- R13 (LEGION 2026-12-18 08:34Z, decision 7): the task stands at its merge and the issue's own pull request closed
  unmerged: the engine tells the architect once at the close (`pr-closed-unmerged`, or `pr-closed-others-open` where
  another open pull request holds the close; `workflow/pullrequest.go:1663-1687, 1937-1938` at daemon-cutover
  3e5132c7), whose decision it is to reopen, reassign or cancel (`:1616-1618`). -/
  | pullRequestClosed : Idle t → phaseAt t = Merging → s.pullRequest.state = PullRequestClosed →
      NoticeOwed s t { (default : Notice) with to := s.owner, kind := NoticePullRequestClosed, task := t.id, place := t.«at» }
  /-- R13, R34: the reviewer's completion left the round at the reviewing step. The core opens the round
  (`openRound`, `Review.lean`, LEGION 2026-12-17 23:07Z): it emits the round effect to the reviewer where the task runs,
  waits for nothing and is owed to no one, and the composed route opens its `round` obligation, which tells the issue's
  owner at its work point (`Cores/Daemon/Workflow.lean`); a stuck round also tells the owner the review is stuck
  (`stuckRound`, `Step.lean`). The notice named is the owner's. -/
  | reviewRound : Idle t → phaseAt t = Reviewing → ReportTaken s t →
      NoticeOwed s t { (default : Notice) with to := s.owner, kind := NoticeReviewStuck, task := t.id, place := t.«at» }

example (s : State) :
    ∀ t ∈ s.tasks, ∀ n, NoticeOwed s t n → ∃ u ∈ s.tasks, u.id = n.task := by
  intro t ht n hn
  cases hn <;> exact ⟨t, ht, rfl⟩

example :
    ¬ (∀ u n, NoticeOwed (default : State) u n →
      ∃ v ∈ (default : State).tasks, v.id = n.task) := by
  intro h
  let u : Task := { (default : Task) with
    id := "absent", line := [{ (default : LineStep) with phase := Accepting }], «at» := 1, state := TaskRunning }
  let n : Notice :=
    { (default : Notice) with to := (default : State).owner, kind := NoticePhaseFinished, task := u.id, place := u.«at» }
  have hn : NoticeOwed (default : State) u n :=
    NoticeOwed.acceptance (by decide +kernel) (by decide +kernel)
  obtain ⟨v, hv, -⟩ := h u n hn
  change v ∈ ([] : List Task) at hv
  cases hv

/-- M8 (LEGION, 2026-12-17 23:07Z): the task stands at its merge and its own pull request is open, so its merge waits
for GitHub's merge queue (R13); a queue entry still for 180 minutes is on the controller's list (R40, R42). -/
def MergeQueued (s : State) (t : Task) : Prop :=
  Idle t ∧ phaseAt t = Merging ∧ s.pullRequest.state = PullRequestOpen

instance (s : State) (t : Task) : Decidable (MergeQueued s t) := by unfold MergeQueued; infer_instance

/-! ## The next move -/

/-- The next move of a task (M1-M9). `reaches n` is the hypothesis that the notice `n` reaches its recipient. -/
inductive NextMove (reaches : Notice → Prop) (s : State) : Task → Prop
  /-- M1 -/
  | owed {t : Task} : Idle t → StartOwed s t → NextMove reaches s t
  /-- M2: the held start's agent is held (`Blocked`: an occupant of the running steps, or an earlier held start, holds
  it; Main's decision of 2026-12-19, LEGION's held-start fix: a held start whose agent is free is no move, as no fact
  starts it before the next one), and each task that holds it can move. The blockers are well founded: an earlier held
  start that blocks `t` stands at a lower index (`EarlierHolds`: `j < i`), and its task's move is a smaller `NextMove`
  (the type is inductive), so every chain of held starts blocking each other is finite and ends in a held start a
  running step blocks, whose task moves (`HeldChain.chain_ends`); no held start blocks itself through a chain
  (`HeldChain.earlier_wf`, `ProgressHeldChain.lean`). -/
  | held {t : Task} (i : Nat) : t.state = TaskRunning → t.wait = WaitAgent → HeldStart s t i → Blocked s i →
      (∀ a, OccupantHolds s i a → ∃ u ∈ s.tasks, u.id = a.task) →
      (∀ a, OccupantHolds s i a → ∀ u ∈ s.tasks, u.id = a.task → NextMove reaches s u) →
      (∀ j, EarlierHolds s i j → ∀ u ∈ s.tasks, u.id = (s.agentWaiters.getD j default).task → NextMove reaches s u) →
      NextMove reaches s t
  /-- M3. Of a task that has started (Main's decision of 2026-12-20; the module's docstring): before it, M3 read
  `Idle t → ReportOwed s t → NextMove reaches s t`, which an open run at place 0 met for a task waiting at no act. -/
  | report {t : Task} : Idle t → ¬ Unstarted t → ReportOwed s t → NextMove reaches s t
  /-- M4 -/
  | read {t : Task} : Attesting t → ReadDue s t → NextMove reaches s t
  /-- M5 -/
  | join {t : Task} : t.state = TaskRunning → t.wait = WaitJoin → NextMove reaches s t
  /-- M6 -/
  | waitsOn {t u : Task} : Attesting t → WaitsFor s t u → NextMove reaches s u → NextMove reaches s t
  /-- M6 for a task that has not started (R7): a need not done, which can move. `NextMove` is inductive, so the chain
  of needs is finite (R29). -/
  | needsWait {t u : Task} : Unstarted t → u ∈ s.tasks → u.id ∈ t.needs → ¬ NeedDone s u → NextMove reaches s u →
      NextMove reaches s t
  /-- M7 -/
  | notice {t : Task} (n : Notice) : NoticeOwed s t n → reaches n → NextMove reaches s t
  /-- M8 -/
  | mergeQueued {t : Task} : MergeQueued s t → NextMove reaches s t
  /-- M9 (R7): a task that has not started, whose every need is done: the engine starts it (`startReady`,
  `workflow/tasks.go:96`), after each move of a task past its last step (`runReady`, `corerun/workflowcore/carry.go:
  703-724`), at the gate's opening and at a new plan version. -/
  | startReady {t : Task} : Unstarted t → (∀ n ∈ t.needs, ∃ u ∈ s.tasks, u.id = n ∧ NeedDone s u) →
      NextMove reaches s t

/-- The guarantee: an issue that wants agents (R36: "An issue in backlog wants no agents") has a next move for each of
its open tasks. -/
def Progressing (reaches : Notice → Prop) (s : State) : Prop :=
  s.outOfWorkflow = false → ∀ t, OpenTask s t → NextMove reaches s t

/-! ## The input's contract -/

/-- R14, R29: the plan's needs have no cycle. `plan.Validate` refuses a plan with a cycle of needs
(`packages/daemon/internal/plan/validate.go:329-332`, reason `needsItself`), and `register_plan` stores only plans it
takes. Stated as a rank that every need of a task of the state lowers. -/
def NeedsAcyclic (s : State) : Prop :=
  ∃ rank : String → Nat, ∀ t ∈ s.tasks, ∀ n ∈ t.needs, rank n < rank t.id

/-- At most one task merges, and no task needs one that merges: the issue's merge is the one task no task needs
(`Walk.Merges`, `workflow/pullrequest.go:1082-1084` at daemon-cutover 8ddf85a2; the adapter puts the merge on that
task's line alone, `corerun/workflowcore/line.go`). -/
def OneMerge (s : State) : Prop :=
  (∀ t ∈ s.tasks, ∀ u ∈ s.tasks, merges t = true → merges u = true → t.id = u.id) ∧
    ∀ t ∈ s.tasks, ∀ u ∈ s.tasks, merges u = true → u.id ∉ t.needs

/-- An owed start and an open run of the same task, role and positive entry are of the same place and of the issue's
generation: the run end withdraws the owes of a run it ends by task, role and entry (`endOverRuns`,
`Step.lean:808-809`), so an owe beside an over run of its entry would be withdrawn with it. The record's owes are kept
by the obligation table, whose subject holds no generation (`corerun/workflowcore/owed.go:24-60`). A re-admission
carries the old generation's open runs and owes into the new generation, or ends them (LEGION 2026-12-18 22:40Z,
OwesApart (a), remap form; `carriedRuns`, `carriedOwes` in `Fact.lean`), so it keeps this clause
(`owesApart_of_carried`); the copy before that ruling kept them apart and stalled (`Faults/ProgressReadmitOwes.lean`). -/
def OwesApart (s : State) : Prop :=
  ∀ o ∈ s.owed, ∀ r ∈ s.openRuns, r.task = o.task → r.role = o.role → r.entry = o.entry → 0 < r.entry →
    r.place = o.place ∧ r.generation = s.generation

/-- **A re-admission keeps owes and open runs apart**: where a state's open runs and owes are the ones a re-admission
carries (`carriedRuns`, `carriedOwes`) and its task ids are distinct, `OwesApart` holds of it. -/
theorem owesApart_of_carried (s' : State) (rs : List OpenRun) (os : List Owed)
    (hr : s'.openRuns = carriedRuns s' rs) (ho : s'.owed = carriedOwes s' os) (hnd : (s'.tasks.map (·.id)).Nodup) :
    OwesApart s' := by
  intro o hoo r hrr ht _ _ _
  rw [ho] at hoo
  rw [hr] at hrr
  exact carried_apart s' os rs hnd o hoo r hrr ht

/-- Every positive entry of an open run, and every owed entry, is at most its role's highest entry the state reads: the
highest of the current generation's runs (`highestEntry`) or of the role's entries over every generation (`roleEntry`;
`State.entries` is loaded as the highest entry of each role over all runs, `corerun/workflowcore/load.go:536-567`). So
the entry a move raises (`enterReady`, `Step.lean:242`) is above every entry of an open run or an owe. -/
def EntriesBelow (s : State) : Prop :=
  (∀ r ∈ s.openRuns, 0 < r.entry → r.entry ≤ max (highestEntry s.runs r.role) (roleEntry s.entries r.role)) ∧
    ∀ o ∈ s.owed, o.entry ≤ max (highestEntry s.runs o.role) (roleEntry s.entries o.role)

/-- An open run and a run of the generation's runs of the same task, role and positive entry are one run: of the same
place, in the issue's generation (entries are raised fresh for each role's start, `enterReady`, `Step.lean:242`, and the
loader reads both from the same run rows, `corerun/workflowcore/load.go:489-533`, `settle_inputs.go:32-93`). -/
def RunsApart (s : State) : Prop :=
  ∀ r ∈ s.openRuns, ∀ u ∈ s.runs, r.task = u.task → r.role = u.role → r.entry = u.entry → 0 < r.entry →
    r.place = u.place ∧ r.generation = s.generation

/-- The loader's contract on every state an event reads (README, "The input's contracts"): distinct task ids
(`plan.FromBlocks`, `plan_tasks`' key), implementation only at a step place and lines bounded (`Rows.Contract`), the
running steps known (`corerun/workflowcore/load.go:99-107`), effect ids not below 0 (the store's `check (id > 0)`), the
plan's needs acyclic and one merge, and every wait for an agent the core's own (its `Episode` the `await_agent` that
opened it, never 0: the loader skips a row whose mark names no open obligation,
`corerun/workflowcore/settle_inputs.go:99-157`, and `adoptWaits` hands the core every other wait,
`corerun/workflowcore/events.go:126-160`), and every need naming a task of the plan (`plan.Validate` refuses a `needs`
word that names no task, `plan/validate.go:179, 240`). -/
def Contract (s : State) : Prop :=
  Rows.Contract s ∧ s.runningAgentsKnown = true ∧ 0 ≤ s.lastEffect ∧ NeedsAcyclic s ∧ OneMerge s ∧
    (∀ w ∈ s.agentWaiters, w.episode ≠ 0) ∧ OwesApart s ∧ EntriesBelow s ∧ RunsApart s ∧
    (∀ t ∈ s.tasks, ∀ n ∈ t.needs, ∃ u ∈ s.tasks, u.id = n)

/-! ## The exclusion: the holds R29, R41 and R42 forbid (#10082) -/

/-- No hold the spec forbids stands, and none can start: the tree does not linger (R41), no issue beneath, resting root
or open Dispatch child holds a retro or a start (R5, R29, R37), and no task or held start is held: `held` (R42),
`held_for_children` and `awaiting_children` (R29), an agent held by children (R29). The copy still has each of these
holds. `ProgressHolds.lean` gives, for the linger, each retro hold (beneath, resting root, open child) and
`awaiting_children`, a state and a fact that leave an open task with no next move, each with its control. The task
states `held`, `held_for_children` and `awaiting_children` are already outside `Ledger []` (`ledger_unheld`), and no
write makes them. An agent held by children leaves its held start unreleased, but M2 still reads it as a move (nothing
holds the agent), so progress does not refute it: the no-obsolete-hold invariant would. A held start held by children
that a re-admission makes its task's only current start leaves the task waiting with no held start M2 reads; the
hand-off of its start changes nothing (its loop meets that start before the free branch), so the part
`w.childrenHeld = false` is what excludes that fact (`ProgressHolds.lean`, `stale_children_excluded`). HoldsRemoval
removes these holds from the copy; this exclusion then goes. -/
def NoHolds (s : State) : Prop :=
  s.lingers = false ∧ s.beneath = [] ∧ s.resting = [] ∧ s.openChildren = [] ∧
    (∀ t ∈ s.tasks, t.state ≠ TaskHeld ∧ t.state ≠ TaskHeldForChildren ∧ t.state ≠ TaskAwaitingChildren ∧
      t.agentHeldByChildren = false) ∧
    (∀ w ∈ s.agentWaiters, w.childrenHeld = false)

/-! ## What a task carries from one fact to the next -/

/-- What a running task that waits for nothing carries between facts, which the next fact's settle cannot recompute:
its owed start (M1), the open run of its step (M3, or the report taken that M7 and M8 read), its acceptance, its
merge into another issue's branch (Go leaves such a task at its merge with nothing owed by design,
`engine_phase_start.go:151-170`; this state alone gives no notice evidence), or that it has not started (place 0:
M6's wait on its needs, or the engine's start of it, M9). A new pull request that takes the own-pull-request place
of a task at its merge starts the
merger on it after the cutover (LEGION 2026-12-18 23:31Z; `infra-6532/merger-no-pull-refused`); until that lands, the
state is a named finding (`Writes.ReviewRoutes.gitHub_route_breaks`). -/
def IdleCarried (s : State) (t : Task) : Prop :=
  StartOwed s t ∨ OpenRunAt s t ∨ phaseAt t = Accepting ∨
    (phaseAt t = Merging ∧ t.pullState = PullRequestMerged ∧ t.pullMergedIntoIssueBase = true) ∨
    t.«at» = 0

/-- What each task carries: a state the core writes, a wait it writes, a running task at a step, a passed task or a wait
for attestation only on a plan that attests (`doneState`, `waitAttestation` is reached through `passAttested` and
`returnAttested` only where `attests` holds), and the history of an idle task (`IdleCarried`) and of a task waiting
for its agent (a held start, M2). -/
def Carried (s : State) (t : Task) : Prop :=
  (t.state = TaskRunning ∨ t.state = TaskPassed ∨ t.state = TaskVerifying ∨ t.state = TaskDone) ∧
    (t.wait = "" ∨ t.state = TaskRunning ∧ (t.wait = WaitAgent ∨ t.wait = WaitJoin ∨ t.wait = WaitAttestation)) ∧
    (t.state = TaskRunning → (stepAt t t.«at»).2 = true ∨ t.«at» = 0 ∧ t.wait = "") ∧
    (t.state = TaskPassed ∨ t.wait = WaitAttestation → s.attests = true) ∧
    (t.state = TaskPassed → Int64.ofNat t.line.length < t.«at» + 1 ∧ 0 < t.line.length) ∧
    (t.wait = WaitAttestation → implements t = true → merges t = true) ∧
    (Idle t → phaseAt t = Merging → t.pullState = PullRequestMerged →
      t.pullMergedIntoIssueBase = true ∨ s.closeHeld = true) ∧
    (Idle t → IdleCarried s t) ∧
    (t.state = TaskRunning → t.wait = WaitAgent → ∃ i, HeldStart s t i)

/-- Every task carries what it must, but a running task at a step whose start the fact still owes the core (`P`, task
and place): the engine hands it later in the same fact. A passed task stands at its line's end whether or not its
start is owed (an owed start is a running task's, and a running task passes only at its line's end, `moveOn`). -/
def Ledger (P : List (String × Int64)) (s : State) : Prop :=
  ∀ t ∈ s.tasks, (t.state = TaskPassed → Int64.ofNat t.line.length < t.«at» + 1 ∧ 0 < t.line.length) ∧
    ((t.id, t.«at») ∉ P → Carried s t)

/-- Each occupant of the running steps names a task of the state that runs at a step and waits for nothing, or for a
join the core asked after it ran (`rejoinAttester`, `Attest.lean:805-820`, leaves the occupant). A task that has not
started stands at no step and runs nothing, so it is no occupant. The record's running
steps (`pods.RunningColumn`, `pods/pods.go:385`, read at every load by `corerun/workflowcore/load.go:99-107`) list a
task whose `step_wait` is empty, and the core forgets an occupant where its task waits for its agent or its
attestation, or finishes. M2 reads the occupant's task as the one that holds the agent. The occupants are in strictly
ascending task order, one per task (the column orders by task; `put` and `forgetRunningAgent` find a task's occupant
only in such a list). Every occupant, one held for its children too (LEGION 2026-12-18 08:34Z, decision 11): the
loader drops every running step of the task the children wait holds before it marks a step held for children
(`record/record_holds.go:341-347`, `besidesChildrenWait`, through `record/store.go:632-638` and
`corerun/workflowcore/load.go:101-109` at daemon-cutover 3e5132c7), so Go never loads an occupant held for its
children. -/
def Occupants (s : State) : Prop :=
  s.runningAgents.Pairwise (fun a b => a.task < b.task) ∧
  ∀ a ∈ s.runningAgents,
    ∃ t ∈ s.tasks, t.id = a.task ∧
      (Idle t ∧ (stepAt t t.«at»).2 = true ∨ t.state = TaskRunning ∧ t.wait = WaitJoin)

/-- The invariant a fact keeps: the contract, no forbidden hold, every task's history, and the running steps. -/
def Inv (s : State) : Prop := Contract s ∧ NoHolds s ∧ Ledger [] s ∧ Occupants s

namespace PullRequestOwnershipWitness

local instance (s : State) (t : Task) : Decidable (IdleCarried s t) := by
  unfold IdleCarried
  infer_instance

local instance (s : State) (t : Task) : Decidable (∃ i, HeldStart s t i) :=
  decidable_of_iff (∃ i, i < s.agentWaiters.length ∧ HeldStart s t i)
    ⟨fun ⟨i, _, h⟩ => ⟨i, h⟩, fun ⟨i, h⟩ => ⟨i, h.1, h⟩⟩

local instance (s : State) (t : Task) : Decidable (Carried s t) := by
  unfold Carried
  infer_instance

-- Synthetic controls: the mirror does not yet record the pull request pinned to a merge run.
private def branchTask : Task :=
  { (default : Task) with
    id := "t",
    line := [{ (default : LineStep) with phase := Implementing, role := Implementer, implements := true },
             { (default : LineStep) with phase := Merging, role := Merger }],
    «at» := 2, state := TaskRunning, wait := "", pullState := PullRequestMerged, pullMergedIntoIssueBase := true,
    pullRepo := "repo", pullNumber := 1 }

def mainTask : Task := { branchTask with pullMergedIntoIssueBase := false }

private def issueMain : State :=
  { (default : State) with
    tasks := [branchTask], closeHeld := false, runningAgentsKnown := true,
    pullRequest := { (default : PullRequest) with state := PullRequestMerged, mergedIntoIssueBase := false } }

private def issueBranch : State :=
  { (default : State) with
    tasks := [mainTask], closeHeld := false, runningAgentsKnown := true,
    pullRequest := { (default : PullRequest) with state := PullRequestMerged, mergedIntoIssueBase := true } }

private def mergeRun : OpenRun :=
  { (default : OpenRun) with task := "t", place := 2, role := Merger, generation := 0, entry := 0 }

private def issueW : State := { issueMain with pullRequest := default }
private def issueN : State := { issueBranch with pullRequest := default, openRuns := [mergeRun] }

private def mergeRow : Row :=
  { (default : Row) with task := "t", place := 2, role := Merger, completed := 1 }

def closeCx : State := { issueBranch with closeHeld := true, openRuns := [mergeRun], rows := [mergeRow] }

-- Replacing only these two task fields makes the new predicate read the old issue-owned values.
private def oldPullView (s : State) (t : Task) : Task :=
  { t with pullState := s.pullRequest.state, pullMergedIntoIssueBase := s.pullRequest.mergedIntoIssueBase }

example : Carried issueMain branchTask ∧ ¬ Carried issueMain (oldPullView issueMain branchTask) := by
  decide +kernel

example : Carried issueBranch (oldPullView issueBranch mainTask) ∧ ¬ Carried issueBranch mainTask := by
  decide +kernel

example : Carried issueW branchTask ∧ ¬ Carried issueW (oldPullView issueW branchTask) := by
  decide +kernel

example : Carried issueN (oldPullView issueN mainTask) ∧ ¬ Carried issueN mainTask := by
  decide +kernel

/-- W's stacked merge carries its history but has no modelled notice or next move. -/
theorem stacked_merge_no_notice_cx :
    Carried issueW branchTask ∧ branchTask ∈ issueW.tasks ∧
    ¬ NextMove (fun _ => True) issueW branchTask := by
  refine ⟨by decide +kernel, by decide +kernel, ?_⟩
  intro h
  cases h with
  | owed _ ho => exact (by decide +kernel : ¬ StartOwed issueW branchTask) ho
  | held _ _ hw _ _ _ _ _ => exact (by decide +kernel : branchTask.wait ≠ WaitAgent) hw
  | report _ _ hr => exact (by decide +kernel : ¬ ReportOwed issueW branchTask) hr
  | read ha _ => exact (by decide +kernel : ¬ Attesting branchTask) ha
  | join _ hw => exact (by decide +kernel : branchTask.wait ≠ WaitJoin) hw
  | waitsOn ha _ _ => exact (by decide +kernel : ¬ Attesting branchTask) ha
  | needsWait hu _ _ _ _ => exact (by decide +kernel : ¬ Unstarted branchTask) hu
  | notice _ hn _ =>
      cases hn with
      | acceptance _ hp => exact (by decide +kernel : phaseAt branchTask ≠ Accepting) hp
      | pullRequestElsewhere _ hp _ => exact (by decide +kernel : phaseAt branchTask ≠ Implementing) hp
      | pullRequestClosed _ _ hs => exact (by decide +kernel : issueW.pullRequest.state ≠ PullRequestClosed) hs
      | reviewRound _ hp _ => exact (by decide +kernel : phaseAt branchTask ≠ Reviewing) hp
  | mergeQueued hm => exact (by decide +kernel : ¬ MergeQueued issueW branchTask) hm
  | startReady hu _ => exact (by decide +kernel : ¬ Unstarted branchTask) hu

example : Inv issueMain := by
  refine ⟨⟨by unfold Rows.Contract Rows.ImplementsAtSteps; decide +kernel, rfl, by decide,
    ⟨fun _ => 0, by decide +kernel⟩, by unfold OneMerge; decide +kernel, by decide +kernel,
    by unfold OwesApart; decide +kernel, by unfold EntriesBelow; decide +kernel,
    by unfold RunsApart; decide +kernel, by decide +kernel⟩,
    by unfold NoHolds; decide +kernel, by unfold Ledger; decide +kernel, by unfold Occupants; decide +kernel⟩

example : (∀ t ∈ issueBranch.tasks, Carried issueBranch (oldPullView issueBranch t)) ∧ ¬ Inv issueBranch := by
  refine ⟨?_, ?_⟩
  · intro t ht
    have he : t = mainTask := by simpa [issueBranch] using ht
    subst t
    decide +kernel
  · intro h
    have hc : Carried issueBranch mainTask :=
      (h.2.2.1 mainTask (by simp [issueBranch])).2 (by simp)
    exact (by decide +kernel : ¬ Carried issueBranch mainTask) hc

example : ¬ NextMove (fun _ => True) issueMain branchTask ∧ ¬ Progressing (fun _ => True) issueMain := by
  have hn : ¬ NextMove (fun _ => True) issueMain branchTask := by
    intro h
    cases h with
    | owed _ ho =>
        obtain ⟨o, ho, -⟩ := ho
        have he : issueMain.owed = [] := rfl
        rw [he] at ho
        cases ho
    | report _ _ hr =>
        obtain ⟨r, hr, -⟩ := hr
        have he : issueMain.openRuns = [] := rfl
        rw [he] at hr
        cases hr
    | notice _ h _ =>
        cases h <;> simp_all [issueMain, branchTask, Idle, phaseAt, stepAt, Merging,
          Implementing, Accepting, Reviewing, PullRequestMerged, PullRequestClosed]
    | _ =>
        simp_all [issueMain, branchTask, Idle, Unstarted, Attesting, MergeQueued, TaskRunning,
          TaskPassed, WaitAgent, WaitJoin, WaitAttestation, PullRequestMerged, PullRequestOpen]
  refine ⟨hn, ?_⟩
  intro h
  apply hn
  apply h rfl branchTask
  constructor
  · simp [issueMain]
  · decide +kernel

example : mainTask ∈ issueBranch.tasks ∧ Idle mainTask ∧ phaseAt mainTask = Merging ∧
    issueBranch.pullRequest.state = PullRequestMerged ∧ issueBranch.pullRequest.mergedIntoIssueBase = true := by
  decide +kernel


example : ¬ NextMove (fun _ => True) issueBranch mainTask ∧ ¬ Progressing (fun _ => True) issueBranch := by
  have hn : ¬ NextMove (fun _ => True) issueBranch mainTask := by
    intro h
    cases h with
    | owed _ ho =>
        obtain ⟨o, ho, -⟩ := ho
        have he : issueBranch.owed = [] := rfl
        rw [he] at ho
        cases ho
    | report _ _ hr =>
        obtain ⟨r, hr, -⟩ := hr
        have he : issueBranch.openRuns = [] := rfl
        rw [he] at hr
        cases hr
    | notice _ h _ =>
        cases h <;> simp_all [issueBranch, mainTask, branchTask, Idle, phaseAt, stepAt, Merging,
          Implementing, Accepting, Reviewing, PullRequestMerged, PullRequestClosed]
    | _ =>
        simp_all [issueBranch, mainTask, branchTask, Idle, Unstarted, Attesting, MergeQueued, TaskRunning,
          TaskPassed, WaitAgent, WaitJoin, WaitAttestation, PullRequestMerged, PullRequestOpen]
  refine ⟨hn, ?_⟩
  intro h
  apply hn
  apply h rfl mainTask
  constructor
  · simp [issueBranch]
  · decide +kernel

-- The old closeHeld guard holds, but it did not establish a notice or a next move.
-- The second conjunct is Close.NoMergeAtClosedPull unfolded.
theorem closeHeld_without_notice_stall : Inv closeCx ∧
    (∀ u ∈ closeCx.tasks, ¬ (Idle u ∧ ReportTaken closeCx u ∧ phaseAt u = Merging ∧
      closeCx.pullRequest.state ≠ PullRequestOpen ∧ closeCx.pullRequest.state ≠ PullRequestMerged ∧
      closeCx.pullRequest.state ≠ PullRequestClosed)) ∧
    (∀ u n, NoticeOwed closeCx u n → True) ∧ mainTask ∈ closeCx.tasks ∧ Idle mainTask ∧
    ¬ Unstarted mainTask ∧ mainTask.pullState = PullRequestMerged ∧
    mainTask.pullMergedIntoIssueBase = false ∧ closeCx.closeHeld = true ∧
    ¬ NextMove (fun _ => True) closeCx mainTask := by
  have hi : Inv closeCx := by
    refine ⟨⟨by unfold Rows.Contract Rows.ImplementsAtSteps; decide +kernel, rfl, by decide,
      ⟨fun _ => 0, by decide +kernel⟩, by unfold OneMerge; decide +kernel, by decide +kernel,
      by unfold OwesApart; decide +kernel, by unfold EntriesBelow; decide +kernel,
      by unfold RunsApart; decide +kernel, by decide +kernel⟩,
      by unfold NoHolds; decide +kernel, by unfold Ledger; decide +kernel, by unfold Occupants; decide +kernel⟩
  refine ⟨hi, ?_, fun _ _ _ => trivial, by simp [closeCx, issueBranch],
    by decide +kernel, by decide +kernel, rfl, rfl, rfl, ?_⟩
  · intro u _ h
    exact h.2.2.2.2.1 rfl
  · intro h
    cases h with
    | owed _ ho => exact (by decide +kernel : ¬ StartOwed closeCx mainTask) ho
    | held _ _ hw _ _ _ _ _ => exact (by decide +kernel : mainTask.wait ≠ WaitAgent) hw
    | report _ _ hr => exact (by decide +kernel : ¬ ReportOwed closeCx mainTask) hr
    | read ha _ => exact (by decide +kernel : ¬ Attesting mainTask) ha
    | join _ hw => exact (by decide +kernel : mainTask.wait ≠ WaitJoin) hw
    | waitsOn ha _ _ => exact (by decide +kernel : ¬ Attesting mainTask) ha
    | needsWait hu _ _ _ _ => exact (by decide +kernel : ¬ Unstarted mainTask) hu
    | notice _ hn _ =>
        cases hn with
        | acceptance _ hp => exact (by decide +kernel : phaseAt mainTask ≠ Accepting) hp
        | pullRequestElsewhere _ hp _ => exact (by decide +kernel : phaseAt mainTask ≠ Implementing) hp
        | pullRequestClosed _ _ hs => exact (by decide +kernel : closeCx.pullRequest.state ≠ PullRequestClosed) hs
        | reviewRound _ hp _ => exact (by decide +kernel : phaseAt mainTask ≠ Reviewing) hp
    | mergeQueued hm => exact (by decide +kernel : ¬ MergeQueued closeCx mainTask) hm
    | startReady hu _ => exact (by decide +kernel : ¬ Unstarted mainTask) hu

theorem closeHeld_entry_effects :
    let out := enterReady { s := closeCx, effects := [], «at» := 0 } mainTask
      (stepAt mainTask mainTask.«at»).1 "c" false default "" default false default
    out.effects.map (·.kind) = [EffectOweTask, EffectOpen, EffectTellCloseHolds] ∧
      (out.effects.getD 2 default).merge = { repo := "repo", number := 1 } := by
  decide +kernel

example :
    ((enterReady { s := closeCx, effects := [], «at» := 0 } mainTask
      (stepAt mainTask mainTask.«at»).1 "c" false default "" default false default).effects.filter
        (fun e => e.kind == EffectNotice)) = [] := by
  decide +kernel

end PullRequestOwnershipWitness

/-! ## The contract on a fact's events

The engine's writes (`EngineWrite`), the acts, the close and the fact (`closeFact`, `factOf`, `runFacts`) are in the
shared module `Fact.lean`. -/

/-- A start the engine hands the core is the start of the step at its place, as the core reads it, where its task runs
there (`Events.AwaitAgent`, `corerun/workflowcore/events.go:180-203`: `agentStart` of the line at that place), and the
engine hands only the start of a step that stands, waiting for nothing (`giveBusyStarts`), or that waits for its agent
(`adoptWaits`, `events.go:120-160`). It hands no merge's start: a merge never waits for an agent (`agentBusyUnder`,
`Step.lean:186-187`), so no busy start and no wait of a merge reaches the core. -/
def StartMatches (s : State) (start : Owe) : Prop :=
  start.phase ≠ Merging ∧
  ∀ t ∈ s.tasks, t.id = start.task → t.«at» = start.place →
    t.state = TaskRunning ∧ (t.wait = "" ∨ t.wait = WaitAgent) ∧
    (stepAt t start.place).2 = true ∧ (stepAt t start.place).1.role = start.role ∧
      (stepAt t start.place).1.phase = start.phase ∧ claimOf s t start.place = start.claim

/-- The contract on each event a fact applies, read in the state it is applied to. A hand-off is its step's start
(`corerun/workflowcore/events.go:180-199`); since LEGION's rule of 2026-12-18 08:34Z its free branch ends the task's wait
(`HandOffEndsWait`), so no exclusion of a stale hand-off remains here. The run of an owed task is open from the
transaction that applied its owe (`EngineWrite.startRun`; `corerun/workflowcore/carry.go:166-202`), before its delivery
(`daemon/outbox.go:5026-5038`, a later transaction) and before any report of its worker; so a delivery, and a report of
a role, find the run of each task owed to it open. The completion route takes a tester's report, and a plan role's, only
with the verdict pass or fail (`api/handoff.go:350-363`: `TESTER_VERDICT_REQUIRED`, `STEP_VERDICT_REQUIRED`). For an
own pull request event, the event's task selects the pull request the loader reads, and its identity, state and merge
destination agree with the event's payload. The second arm admits a separate merge-place route for `MergePullRules`;
main's open handler does not raise that event outside implementing, so this arm is an assumption beyond main. -/
def EventOK (s : State) (e : Event) : Prop :=
  (e.kind = EventAwaitAgent → StartMatches s e.agentStart) ∧
  (e.kind = EventDelivered → ∀ o ∈ s.owed, o.effect = e.effect →
    ∃ r ∈ s.openRuns, r.task = o.task ∧ r.place = o.place ∧ r.generation = s.generation) ∧
  (e.kind = EventReport → ∀ o ∈ s.owed, o.role = e.report.role →
    ∃ r ∈ s.openRuns, r.task = o.task ∧ r.place = o.place ∧ r.generation = s.generation) ∧
  (e.kind = EventReport → (e.report.role = Tester ∨ isLegionRole e.report.role = false) →
    e.report.verdict = VerdictPass ∨ e.report.verdict = VerdictFail) ∧
  (e.kind = EventPullRequest → e.pullRequest.own = true →
    (e.pullRequest.pullRequest.state = s.pullRequest.state ∧
        e.pullRequest.pullRequest.mergedIntoIssueBase = s.pullRequest.mergedIntoIssueBase ∧
        e.pullRequest.pullRequest.repo = s.pullRequest.repo ∧
        e.pullRequest.pullRequest.number = s.pullRequest.number) ∨
      ((taskIndex s.tasks e.pullRequest.task).2 &&
          standing (s.tasks.getD (taskIndex s.tasks e.pullRequest.task).1 default) == Merging) = true ∧
        (e.pullRequest.pullRequest.state = PullRequestOpen ∨
          e.pullRequest.pullRequest.state = PullRequestMerged ∧ e.pullRequest.pullRequest.mergedIntoIssueBase = true))

set_option synthInstance.maxHeartbeats 400000 in
set_option synthInstance.maxSize 1024 in
/-- `EventOK` decides; its instance search is larger than the default bound, so it is stated once here. -/
instance eventOK_decidable (s : State) (e : Event) : Decidable (EventOK s e) := by
  unfold EventOK StartMatches; infer_instance

example :
    let pr : PullRequest := { (default : PullRequest) with state := PullRequestOpen, repo := "repo", number := 1 }
    let s : State := { (default : State) with pullRequest := pr }
    let e := NewPullRequest 0 { (default : PullRequestEvent) with task := "t", pullRequest := pr, own := true }
    EventOK s e ∧ ¬ EventOK s { e with pullRequest.pullRequest.repo := "other" } := by
  decide +kernel

/-- The contract on a list of acts, from the state `s` with the starts `P` still owed: each act meets `guard` in the
state it is applied to; each event meets `EventOK` and mints ids above 0; each write is one of `EngineWrite`'s, after
which the state meets the loader's contract, no hold stands and the running steps hold; at the end every start owed
was given, and `final` holds of the state the acts leave. -/
def ActsOK (stepFn : State → Event → State × List Effect) (guard : State → Act → Prop) (final : State → Prop) :
    State → List (String × Int64) → List Act → Prop
  | s, P, [] => P = [] ∧ final s
  | s, P, .event e :: acts => guard s (.event e) ∧ EventOK s e ∧ IdsPositive (stepFn s e).2 ∧
      ActsOK stepFn guard final (stepFn s e).1 (pendAfter P e) acts
  | s, P, .write s' :: acts => guard s (.write s') ∧
    (∃ Q R, EngineWrite s s' Q R ∧ Contract s' ∧ NoHolds s' ∧ Occupants s' ∧
      ActsOK stepFn guard final s' ((P ++ Q).filter fun p => p ∉ R) acts)

/-- A list of acts the contract on acts admits under one guard is admitted under a wider one. -/
theorem ActsOK.mono {stepFn : State → Event → State × List Effect} {guard guard' : State → Act → Prop}
    {final final' : State → Prop} (hg : ∀ x a, guard x a → guard' x a) (hf : ∀ x, final x → final' x) :
    ∀ (acts : List Act) (s : State) (P : List (String × Int64)), ActsOK stepFn guard final s P acts →
      ActsOK stepFn guard' final' s P acts
  | [], _, _, h => ⟨h.1, hf _ h.2⟩
  | .event e :: acts, s, P, h => by
    obtain ⟨h1, h2, h3, h4⟩ := h
    exact ⟨hg _ _ h1, h2, h3, ActsOK.mono hg hf acts _ _ h4⟩
  | .write s' :: acts, s, P, h => by
    obtain ⟨h1, Q, R, h2, h3, h4, h5, h6⟩ := h
    exact ⟨hg _ _ h1, Q, R, h2, h3, h4, h5, ActsOK.mono hg hf acts _ _ h6⟩

/-- The contract on the close of a fact, from the state `s` its acts left (`closeFact`, `Fact.lean`), in the order of
LEGION's fix of the held start (Main's decision of 2026-12-19): the `Settle` mints ids above 0; the engine's acts inside
the close before the `AgentAvailable` (the end of its apply and every hand-off it queued) are `CloseAct`s meeting the
contract on acts, and give every start they leave owed before the `AgentAvailable` (`ActsOK`: none owed at its end);
the `AgentAvailable` mints ids above 0; and the engine's acts `post` after it (that apply's own end, the start of each
held start the hand-on released) are `AvailAct`s meeting the contract on acts, which give every start they owe before
the close ends (Main's option (a) of 2026-12-19; G1On10082's `origin/infra-6532/g1-on-head` 124b950f). -/
def CloseOK (stepFn : State → Event → State × List Effect) («at» : Core.Time) (mid post : List Act) (s : State) :
    Prop :=
  IdsPositive (stepFn s (NewSettle «at»)).2 ∧
    ActsOK stepFn CloseAct
      (fun x => IdsPositive (stepFn x (NewAgentAvailable «at» (stepFn s (NewSettle «at»)).1.generation)).2 ∧
        ActsOK stepFn AvailAct (fun _ => True)
          (stepFn x (NewAgentAvailable «at» (stepFn s (NewSettle «at»)).1.generation)).1 [] post)
      (stepFn s (NewSettle «at»)).1 [] mid

/-- The contract on a fact: its acts meet the contract on acts, with no start owed at its close, and its close meets
`CloseOK`. -/
def FactActs (stepFn : State → Event → State × List Effect) («at» : Core.Time) (mid post : List Act) :
    State → List (String × Int64) → List Act → Prop :=
  ActsOK stepFn (fun _ _ => True) (CloseOK stepFn «at» mid post)

/-- **Progress over a fact** for a step function: from a state that keeps the invariant, every fact whose acts meet the
contract leaves the invariant and, where each notice owed for a task of the result reaches its recipient, a next move
for every open task of an issue that wants agents. -/
def FactKeepsProgress (stepFn : State → Event → State × List Effect) : Prop :=
  ∀ (reaches : Notice → Prop) (s : State) (acts : List Act) («at» : Core.Time) (mid post : List Act),
    Inv s → FactActs stepFn «at» mid post s [] acts →
    (∀ t ∈ (factOf stepFn s acts «at» mid post).tasks, ∀ n,
      NoticeOwed (factOf stepFn s acts «at» mid post) t n → reaches n) →
    Inv (factOf stepFn s acts «at» mid post) ∧ Progressing reaches (factOf stepFn s acts «at» mid post)

/-- Every fact of a run meets the contract on its acts, from the state the facts before it left. -/
def FactsOK (stepFn : State → Event → State × List Effect) :
    State → List (List Act × Core.Time × List Act × List Act) → Prop
  | _, [] => True
  | s, (acts, «at», mid, post) :: facts =>
    FactActs stepFn «at» mid post s [] acts ∧ FactsOK stepFn (factOf stepFn s acts «at» mid post) facts

/-- **Progress over a run**: at every state a run of facts reaches from one that keeps the invariant, every open task of
an issue that wants agents has a next move, where each notice owed for a task there reaches its recipient. -/
def RunKeepsProgress (stepFn : State → Event → State × List Effect) : Prop :=
  ∀ (reaches : Notice → Prop) (s : State) (facts : List (List Act × Core.Time × List Act × List Act)), Inv s →
    FactsOK stepFn s facts → ∀ k, 0 < k → k ≤ facts.length →
      (∀ t ∈ (runFacts stepFn s (facts.take k)).tasks, ∀ n,
        NoticeOwed (runFacts stepFn s (facts.take k)) t n → reaches n) →
      Progressing reaches (runFacts stepFn s (facts.take k))

/-! ## The parts of the proof

The proof of `FactKeepsProgress step` (`ProgressWhole.lean`) puts three parts together: each core event keeps the
invariant with the starts still owed (`EventKeeps`), each write does (`WriteKeeps`), and the close of a fact leaves the
invariant and a next move for each open task (`CloseKeeps`). -/

/-- The invariant within a fact, the starts `P` still owed: every part of `Inv` but the history of a task whose start
the fact still owes. -/
def InvAt (P : List (String × Int64)) (s : State) : Prop := Contract s ∧ NoHolds s ∧ Ledger P s ∧ Occupants s

/-- An event of the kind `kind` keeps the invariant within a fact, wherever its contract holds. -/
def EventKeeps (stepFn : State → Event → State × List Effect) (kind : EventKind) : Prop :=
  ∀ (e : Event) (s : State) (P : List (String × Int64)), e.kind = kind → InvAt P s → EventOK s e →
    IdsPositive (stepFn s e).2 → InvAt (pendAfter P e) (stepFn s e).1

/-- Each write of the engine keeps the invariant within a fact: the starts it leaves owed are added, the starts it gives
leave the list. -/
def WriteKeeps : Prop :=
  ∀ (s s' : State) (P Q R : List (String × Int64)), InvAt P s → EngineWrite s s' Q R → Contract s' → NoHolds s' →
    Occupants s' → InvAt ((P ++ Q).filter fun p => p ∉ R) s'

/-- The close of a fact keeps the invariant and leaves a next move for each open task of an issue that wants agents. -/
def CloseKeeps (stepFn : State → Event → State × List Effect) : Prop :=
  ∀ (reaches : Notice → Prop) (s : State) («at» : Core.Time) (mid post : List Act), Inv s →
    CloseOK stepFn «at» mid post s →
    (∀ t ∈ (closeFact stepFn s «at» mid post).tasks, ∀ n,
      NoticeOwed (closeFact stepFn s «at» mid post) t n → reaches n) →
    Inv (closeFact stepFn s «at» mid post) ∧ Progressing reaches (closeFact stepFn s «at» mid post)

/-! ## Reading the cases -/

theorem WaitsFor.mem {s : State} {t u : Task} (h : WaitsFor s t u) : u ∈ s.tasks := by
  cases h <;> assumption

/-- A decidable test that holds wherever `WaitsFor` does (`waitsFor_cases`): its cases over a task of the state, the
attester's read of `t` left out. A refutation shows it false of every task. -/
def WaitsForCases (s : State) (t u : Task) : Prop :=
  (u.id ∈ t.needs ++ implementationInputs s.tasks t ∧ (stepsPassed u = false ∨ u.passedHead = "") ∧
      Finished u = false) ∨
    (u.id ∈ t.needs ∧ Finished u = false) ∨
    (merges t = true ∧ t.wait = WaitAttestation ∧ u.id ≠ t.id ∧ Finished u = false) ∨
    (u.id ≠ t.id ∧ u.line.any (fun step => step.attests) = true ∧ attesterCovered s u = false ∧
      Finished u = false) ∨
    (∃ v ∈ s.tasks, v.id ≠ t.id ∧ v.line.any (fun step => step.attests) = true ∧ attesterCovered s v = false ∧
      Finished v = true ∧ u.id ∈ attesterInputs s v ∧ u.id ≠ v.id ∧ stepsPassed u = false ∧ Finished u = false)

instance (s : State) (t u : Task) : Decidable (WaitsForCases s t u) := by unfold WaitsForCases; infer_instance

theorem waitsFor_cases {s : State} {t u : Task} (h : WaitsFor s t u) : u ∈ s.tasks ∧ WaitsForCases s t u := by
  refine ⟨h.mem, ?_⟩
  cases h with
  | input _ h1 h2 h3 => exact Or.inl ⟨h1, h2, h3⟩
  | need _ h1 h3 => exact Or.inr (Or.inl ⟨h1, h3⟩)
  | gate h1 h2 _ h4 h3 => exact Or.inr (Or.inr (Or.inl ⟨h1, h2, h4, h3⟩))
  | attester _ h1 h2 _ _ h5 h3 => exact Or.inr (Or.inr (Or.inr (Or.inl ⟨h1, h2, h5, h3⟩)))
  | throughFinished hv h1 h2 _ _ h5 h6 _ h8 h9 h10 h11 =>
    exact Or.inr (Or.inr (Or.inr (Or.inr ⟨_, hv, h1, h2, h5, h6, h8, h9, h10, h11⟩)))

/-- No case holds of a task that neither waits for nothing nor for its agent or a join, whose read is not due and that
waits for no other task (the decidable test `WaitsForCases` false of every task): the form each refutation of
progress reads. -/
theorem not_nextMove {reaches : Notice → Prop} {s : State} {t : Task} (hI : ¬ Idle t)
    (hA : ¬ (t.state = TaskRunning ∧ t.wait = WaitAgent)) (hJ : ¬ (t.state = TaskRunning ∧ t.wait = WaitJoin))
    (hR : ¬ (Attesting t ∧ ReadDue s t)) (hW : ∀ u ∈ s.tasks, ¬ WaitsForCases s t u) : ¬ NextMove reaches s t := by
  intro h
  cases h with
  | owed hi _ => exact hI hi
  | held _ hs hw _ _ _ _ _ => exact hA ⟨hs, hw⟩
  | report hi _ _ => exact hI hi
  | read ha hr => exact hR ⟨ha, hr⟩
  | join hs hw => exact hJ ⟨hs, hw⟩
  | waitsOn _ hw _ => exact hW _ (waitsFor_cases hw).1 (waitsFor_cases hw).2
  | notice _ hn _ => cases hn <;> exact hI ‹Idle t›
  | mergeQueued hm => exact hI hm.1
  | needsWait hu _ _ _ _ => exact hI hu.idle
  | startReady hu _ => exact hI hu.idle

/-! ## The next change a version opens (`EngineWrite.versionChange`) -/

/-- A task of the ended change as the next change carries it (`VersionRules.openChange`): marked where its steps passed
and its work did not merge (`endedUnmerged`), the verifying merging task done. -/
def carriedOf (t : Task) : Task :=
  { t with endedUnmerged := stepsPassed t && (t.passedHead == "" || !onMain t),
           state := if t.state == TaskVerifying then TaskDone else t.state }

/-- A task the version adds, as the next change holds it: waiting at no act (`VersionRules.written`). -/
def addedOf (t : Task) : Task :=
  { (default : Task) with id := t.id, line := t.line, needs := t.needs, state := TaskRunning }

theorem addedOf_unstarted (t : Task) : Unstarted (addedOf t) := ⟨rfl, rfl, rfl⟩

theorem stepsPassed_carriedOf (t : Task) : stepsPassed (carriedOf t) = stepsPassed t :=
  VersionRules.stepsPassed_carry t _

theorem isDone_carriedOf (t : Task) : isDone (carriedOf t) = isDone t := by
  unfold carriedOf isDone
  by_cases h : t.state = TaskVerifying
  · simp only [h, beq_self_eq_true, ↓reduceIte]
    decide
  · have h' : (t.state == TaskVerifying) = false := by simpa using h
    simp only [h', Bool.false_eq_true, ↓reduceIte]

/-- **Each task a version writes is a task of the plan in force, or waits at no act** (`VersionRules.written`): a
started task keeps where it stands, a task of the plan that waits at no act takes the version's steps and needs and
waits there still, and a task the version adds waits at no act. -/
theorem written_mem_or_unstarted {s : State} {v : VersionRules.Version} {w : Task}
    (hw : w ∈ VersionRules.written s v) : w ∈ s.tasks ∨ Unstarted w := by
  unfold VersionRules.written at hw
  obtain ⟨t, ht, he⟩ := List.mem_map.mp hw
  revert he
  cases hf : s.tasks.find? (fun u => u.id == t.id) with
  | some x =>
    intro he
    have hx := List.mem_of_find?_eq_some hf
    by_cases hun : VersionRules.unstarted x = true
    · right
      simp only [hun, ↓reduceIte] at he
      unfold VersionRules.unstarted at hun
      simp only [Bool.and_eq_true, beq_iff_eq] at hun
      exact ⟨by rw [← he]; exact hun.1.1, by rw [← he]; exact hun.1.2, by rw [← he]; exact hun.2⟩
    · left
      have hun' : VersionRules.unstarted x = false := by simpa using hun
      simp only [hun', Bool.false_eq_true, ↓reduceIte] at he
      exact he ▸ hx
  | none =>
    intro he
    right
    rw [← he]
    exact ⟨rfl, rfl, rfl⟩

/-- A task that waits at no act is carried waiting at no act: it does not stand verifying, so the change keeps its
state, place and wait. -/
theorem carriedOf_unstarted {t : Task} (h : Unstarted t) : Unstarted (carriedOf t) := by
  have hv : (t.state == TaskVerifying) = false := by rw [h.1]; decide
  refine ⟨?_, h.2.1, h.2.2⟩
  show (if t.state == TaskVerifying then TaskDone else t.state) = TaskRunning
  rw [hv]
  exact h.1

/-- A task the change carries waiting at no act waited at no act: the change writes done where a task stood
verifying, and keeps every other state, the place and the wait. -/
theorem unstarted_of_carriedOf {t : Task} (h : Unstarted (carriedOf t)) : Unstarted t := by
  have hs : (if t.state == TaskVerifying then TaskDone else t.state) = TaskRunning := h.1
  refine ⟨?_, h.2.1, h.2.2⟩
  split at hs
  · exact absurd hs (by decide)
  · exact hs

/-- A version writes the ids of its own tasks (`VersionRules.written`: each task it writes takes the version's id). -/
theorem written_ids (s : State) (v : VersionRules.Version) :
    (VersionRules.written s v).map (·.id) = v.tasks.map (·.id) := by
  unfold VersionRules.written
  rw [List.map_map]
  refine List.map_congr_left fun t ht => ?_
  simp only [Function.comp_apply]
  cases hf : s.tasks.find? (fun u => u.id == t.id) with
  | none => rfl
  | some x =>
    have hid : x.id = t.id := by simpa using List.find?_some hf
    simp only []
    split
    · exact hid
    · exact hid

/-- A task the version writes over a plan whose every task finished is a task of that plan, or one the version adds,
waiting at no act, whose id the plan does not hold (`VersionRules.written`: a started task keeps where it stands). -/
theorem written_mem {s : State} {v : VersionRules.Version}
    (hfin : ∀ t ∈ s.tasks, (t.state = TaskPassed ∨ isDone t = true) ∧ t.wait = "") {w : Task}
    (hw : w ∈ VersionRules.written s v) :
    w ∈ s.tasks ∨ ∃ t ∈ v.tasks, w = addedOf t ∧ ∀ x ∈ s.tasks, x.id ≠ t.id := by
  unfold VersionRules.written at hw
  obtain ⟨t, ht, he⟩ := List.mem_map.mp hw
  revert he
  cases hf : s.tasks.find? (fun u => u.id == t.id) with
  | some x =>
    intro he
    have hx := List.mem_of_find?_eq_some hf
    have hun : VersionRules.unstarted x = false := by
      obtain ⟨hs, -⟩ := hfin x hx
      unfold VersionRules.unstarted
      rcases hs with hp | hd
      · rw [hp]; simp [TaskPassed, TaskRunning]
      · unfold isDone at hd
        simp only [Bool.or_eq_true, beq_iff_eq] at hd
        rcases hd with hd | hd <;> (rw [hd]; simp [TaskVerifying, TaskDone, TaskRunning])
    dsimp only at he
    simp only [hun, Bool.false_eq_true, ↓reduceIte] at he
    exact Or.inl (he ▸ hx)
  | none =>
    intro he
    refine Or.inr ⟨t, ht, he.symm, fun x hx hxe => ?_⟩
    have := List.find?_eq_none.mp hf x hx
    simp [hxe] at this

/-- **Each task of the next change a version opens over an issue in verifying whose every task finished** is a task of
the ended change as the change carries it, or a task the version adds, waiting at no act, whose id the plan in force
does not hold. -/
theorem versionChange_task {s : State} {v : VersionRules.Version}
    (hfin : ∀ t ∈ s.tasks, (t.state = TaskPassed ∨ isDone t = true) ∧ t.wait = "") {u : Task}
    (hu : u ∈ (VersionRules.openChange s (VersionRules.written s v)).tasks) :
    (∃ t ∈ s.tasks, u = carriedOf t) ∨ (∃ t ∈ v.tasks, u = addedOf t ∧ ∀ x ∈ s.tasks, x.id ≠ t.id) := by
  obtain ⟨w, hw, rfl⟩ := List.mem_map.mp hu
  rcases written_mem hfin hw with hx | ⟨t, ht, rfl, hn⟩
  · exact Or.inl ⟨w, hx, rfl⟩
  · refine Or.inr ⟨t, ht, ?_, hn⟩
    have hs : stepsPassed (addedOf t) = false := by
      unfold stepsPassed addedOf; simp [TaskRunning, TaskPassed, TaskVerifying, TaskDone]
    have hv : ((addedOf t).state == TaskVerifying) = false := by
      unfold addedOf; simp [TaskRunning, TaskVerifying]
    simp only [hs, hv, Bool.false_and, Bool.false_eq_true, ↓reduceIte]
    rfl

end Progress
end Workflow

end ProgressLine

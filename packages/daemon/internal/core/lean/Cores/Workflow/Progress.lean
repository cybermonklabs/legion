import Cores.Workflow.RunsCurrent
import Cores.Workflow.Rows.Inputs
import Cores.Workflow.ProofsBase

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
- M3 `report`: the run of its step is open, its report is owed (R17, R34, R42's silence sweep), and the core's report
  step takes some completion that run can send (`ReportOpen`, LEGION 2026-12-20 11:08:59Z): an owed report every
  completion of whose run is refused is no move (a merger's report while the record holds no pull request, 409
  MERGE_NO_PULL_REQUEST, counted as one before). The task has started: a task waiting at no act stands at no step
  (`Retro.place_zero_no_step`), so an open run at its place 0 is no run of its step, and its report moves no step of it
  (Main, 2026-12-20, on RunStartCheck's 1f: the retro beside the merge left open under a stopped task that waits at no
  act for its needs, `plan_stop.go:484-491` at 1f57adef, a named gap pending t-retro-end, `infra-6532/retro-end-main`
  1c68939d, `Engine.endRetroBesideMerge`; `Faults/RetroAtNoAct.lean`). The proofs build M3 only for a task that has
  started (`Close.idle_direct`); a task waiting at no act moves by M9 or M6 (`Close.byRank_next`).
- M4 `read`: the read of its own head is due (R24).
- M5 `join`: its join is asked (R8, R24).
- M6 `waitsOn` and `waitsOnInput`: it waits for another open task's milestone (R7, R24), and that task can move.
  An idle attester whose completion inputs are not ready can wait on an unpassed join input. `joinIds` reads the direct
  needs and implementation inputs, excluding carried unmerged inputs (`Attest.lean:143-156`; Go's join reads needs
  and implementation inputs at `record/attestations.go:84-102`). The plan contract makes each such id a task, and
  `NeedsAcyclic` gives it a lower rank (`ReportSameRun.joinInput_exists`, `joinInputEdge_wellFounded`). A chain of these
  waits cannot cycle, and the input must itself have a next move.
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

/-- A completion the open run `o` can send (`handoff_complete`): the daemon stamps the run's task, role, claim and
entry, and the generation the claim serves (`api/handoff.go:576-581`; `:786`, `supervise.Claim.ServingAt`); every other
field (key, commit, verdict, summary, body, record, version, session, failed tasks, return place, rating, reason,
attestation read, and the daemon's write result) is the worker's or the daemon's to give. -/
def RunSends (o : OpenRun) (r : Report) : Prop :=
  r.task = o.task ∧ r.role = o.role ∧ r.claim = o.claim ∧ r.entry = o.entry ∧
    r.generation = o.generation ∧ r.serving = o.generation

instance (o : OpenRun) (r : Report) : Decidable (RunSends o r) := by unfold RunSends; infer_instance

/-- **The state Go loads for a report of `t`** (`corerun/workflowcore/load.go:150-152` at main c2d56297: a report
event loads `subjectOf (reportTask s e.Report)`, whose `pullRequestRow` reads, `:664-680`, the pull request named by
the latest run of the task's place, else the task's own, and `pullRequestOf`, `:682-700`, reads it into the state's one
`pullRequest`). The copy carries, per task, only the task's own pull request (`Task.pull*`, loaded by `task`,
`:277-284`, as `PullRequestRowOfTask`): its `state`, `head`, `mergeForward` and `mergedIntoIssueBase`. So for a report
of `t` whose loaded pull request is already `t`'s (`s.pullRequest.task = t.id`) the state is `s` unchanged; otherwise
the copy rebuilds `t`'s own pull request from its `pull*` fields, every other pull-request field (`draft`, `repo`,
`number`, `branch`, `workingCopy`, `pushes`, merge state and mergeability, the check runs, the review requests, the read
times, the conflict reads, and the review `decision`) at its default, and the issue's linked pull requests
(`State.linked`, `subjectOf` `:356-362`) empty.

**Limits (LEGION's option (a), the copy's single pull request).** Where the latest run of `t`'s place names a pull
request other than `t`'s own (`pullRequestRow` reads the run's first, `t`'s own only where that place has no run), the
copy holds only `t`'s own and so reconstructs that; and where the loaded pull request is `t`'s own but its record task
is unset (`s.pullRequest.task = ""`, as a merge pull request may be), the match `s.pullRequest.task = t.id` fails and
the copy rebuilds from `t.pull*` instead of keeping `s`. The defaulted fields (`decision`, merge state, checks) and the
empty `linked` are harmless for `Taken`: the report step reads the pull request only through `state`, `head`,
`mergeForward` and `mergedIntoIssueBase` (rule 14a `mergedForwardRefusal`, rule 14c `AttestRules.Settled`, rule 16a
`NoPullMerge`; `Step.lean:217-259`), each of which the copy holds, and no refusal rule reads `linked`, the review
`decision` of the state's pull request, its merge state, its checks or its draft flag. -/
def loadFor (s : State) (t : Task) : State :=
  if s.pullRequest.task = t.id then s
  else { s with
    pullRequest := { (default : PullRequest) with
      task := t.id, state := t.pullState, head := t.pullHead,
      mergeForward := t.pullMergeForward, mergedIntoIssueBase := t.pullMergedIntoIssueBase },
    linked := [] }

theorem loadFor_eq_self {s : State} {t : Task} (h : s.pullRequest.task = t.id) : loadFor s t = s := by
  unfold loadFor; rw [if_pos h]

theorem loadFor_tasks (s : State) (t : Task) : (loadFor s t).tasks = s.tasks := by unfold loadFor; split <;> rfl
theorem loadFor_openRuns (s : State) (t : Task) : (loadFor s t).openRuns = s.openRuns := by
  unfold loadFor; split <;> rfl
theorem loadFor_rows (s : State) (t : Task) : (loadFor s t).rows = s.rows := by unfold loadFor; split <;> rfl
theorem loadFor_runs (s : State) (t : Task) : (loadFor s t).runs = s.runs := by unfold loadFor; split <;> rfl
theorem loadFor_generation (s : State) (t : Task) : (loadFor s t).generation = s.generation := by
  unfold loadFor; split <;> rfl
theorem loadFor_lingers (s : State) (t : Task) : (loadFor s t).lingers = s.lingers := by unfold loadFor; split <;> rfl
theorem loadFor_owed (s : State) (t : Task) : (loadFor s t).owed = s.owed := by unfold loadFor; split <;> rfl
theorem loadFor_attests (s : State) (t : Task) : (loadFor s t).attests = s.attests := by unfold loadFor; split <;> rfl
theorem loadFor_applied (s : State) (t : Task) : (loadFor s t).applied = s.applied := by unfold loadFor; split <;> rfl
theorem loadFor_entries (s : State) (t : Task) : (loadFor s t).entries = s.entries := by unfold loadFor; split <;> rfl

theorem startOwed_loadFor {s : State} {t u : Task} : StartOwed (loadFor s t) u ↔ StartOwed s u := by
  unfold StartOwed; rw [loadFor_owed]

theorem runRolesAtSteps_loadFor {s : State} {t : Task} (h : RunRolesAtSteps s) : RunRolesAtSteps (loadFor s t) := by
  intro o ho hg u hu hid hok
  rw [loadFor_openRuns] at ho; rw [loadFor_generation] at hg; rw [loadFor_tasks] at hu
  exact h o ho hg u hu hid hok

theorem entriesApart_loadFor {s : State} {t : Task} (h : EntriesApart s) : EntriesApart (loadFor s t) := by
  intro u hu v hv hr he hp
  rw [loadFor_runs] at hu hv
  exact h u hu v hv hr he hp

theorem generationAbove_loadFor {s : State} {t : Task} (h : GenerationAbove s) : GenerationAbove (loadFor s t) := by
  unfold GenerationAbove at h ⊢; rw [loadFor_generation]; exact h

theorem namedTasks_loadFor {s : State} {t : Task} (h : NamedTasks s) : NamedTasks (loadFor s t) := by
  unfold NamedTasks CaseRules.NoPlanRows at h ⊢; rw [loadFor_tasks]; exact h

theorem openRunCurrent_loadFor {s : State} {t : Task} (h : OpenRunCurrent s) : OpenRunCurrent (loadFor s t) := by
  intro o ho hg u hu hid hpl hi hso hacc
  rw [loadFor_openRuns] at ho; rw [loadFor_generation] at hg; rw [loadFor_tasks] at hu
  have hso' : ¬ StartOwed s u := fun h => hso (startOwed_loadFor.mpr h)
  rw [loadFor_runs]
  exact h o ho hg u hu hid hpl hi hso' hacc

/-- M3, R17 and R34 (LEGION 2026-12-20 11:08:59Z, and option (a) of 14:46:47Z): the report of the open run of the task's
step is owed (`ReportOwed`'s clauses, on one open run), and the core's report step, **on the state loaded for a report
of `t`** (`loadFor`, so the run's refusal reads `t`'s own pull request as Go's loader does, not the last event's
subject's), takes some completion that run can send (`Taken`, `ProofsBase.lean`: rules 1 to 16a and 9a pass it and rule
17 takes it, `report_taken`). An owed report every completion of whose run `report` refuses on `t`'s own load is no
move. -/
def ReportOpen (s : State) (t : Task) : Prop :=
  ∃ o ∈ s.openRuns, o.task = t.id ∧ o.place = t.«at» ∧ o.generation = s.generation ∧
    ((rowAt s.rows t.id t.«at» o.role).completed = 0 ∨ ¬ WaitsAfterReport t) ∧
    ∃ r, RunSends o r ∧ Taken (loadFor s t) r

/-- **M3 asks more than it did** (LEGION 2026-12-20 11:08:59Z): an owed report that some completion of its run would
end is an owed report (`ReportOwed`). -/
theorem reportOpen_owed {s : State} {t : Task} (h : ReportOpen s t) : ReportOwed s t := by
  obtain ⟨o, ho, h1, h2, h3, hc, -⟩ := h
  exact ⟨o, ho, h1, h2, h3, hc⟩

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
  /-- R24: the task stands at its merge and its pull request merged into another issue's branch, which is no merge of
  its work; the engine tells the architect (`workflow/pullrequest.go:1062-1064` at daemon-cutover 8ddf85a2). -/
  | mergedIntoIssueBase : Idle t → phaseAt t = Merging → s.pullRequest.state = PullRequestMerged →
      s.pullRequest.mergedIntoIssueBase = true →
      NoticeOwed s t { (default : Notice) with to := s.owner, kind := NoticePhaseFinished, task := t.id, place := t.«at» }
  /-- R13: the task stands at its merge, its own pull request merged to main, and the issue's close is held by the
  other pull requests of its set: the core tells the engine to tell the holds (`tell_close_holds`, `Step.lean:252-255`),
  which tells their owners and takes the merge once nothing holds it (`workflow/pullrequest.go:1520-1531`
  `setHolds`, `tellHolds`). -/
  | closeHeld : Idle t → phaseAt t = Merging → s.pullRequest.state = PullRequestMerged →
      s.pullRequest.mergedIntoIssueBase = false → s.closeHeld = true →
      NoticeOwed s t { (default : Notice) with to := s.owner, kind := NoticePhaseFinished, task := t.id, place := t.«at» }
  /-- The task's own pull request closed unmerged. The engine tells the architect once, in every phase
  (`workflow/pullrequest.go:1616-1625,1659-1687,1922-1938`); redelivery tells nothing more (`:1659-1666`). Outside
  the merge the loaded pull request must name this task. At the merge this retains the existing own-pull-request case.
  Like that case, this state predicate counts the notice even after its one delivery. -/
  | pullRequestClosed : Idle t → (phaseAt t = Merging ∨ s.pullRequest.task = t.id) →
      s.pullRequest.state = PullRequestClosed →
      NoticeOwed s t { (default : Notice) with to := s.owner, kind := NoticePullRequestClosed, task := t.id, place := t.«at» }
  /-- R13, R34: the reviewer's completion left the round at the reviewing step. The core opens the round
  (`openRound`, `Review.lean`, LEGION 2026-12-17 23:07Z): it emits the round effect to the reviewer where the task runs,
  waits for nothing and is owed to no one, and the composed route opens its `round` obligation, which tells the issue's
  owner at its work point (`Cores/Daemon/Workflow.lean`); a stuck round also tells the owner the review is stuck
  (`stuckRound`, `Step.lean`). The notice named is the owner's. -/
  | reviewRound : Idle t → phaseAt t = Reviewing → ReportTaken s t →
      NoticeOwed s t { (default : Notice) with to := s.owner, kind := NoticeReviewStuck, task := t.id, place := t.«at» }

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
  /-- M3. Of a task that has started (Main's decision of 2026-12-20), whose owed report some completion of its run
  would end (`ReportOpen`, LEGION 2026-12-20 11:08:59Z). Before it, M3 read `Idle t → ¬ Unstarted t → ReportOwed s t →
  NextMove reaches s t`: a merger whose every completion gets 409 MERGE_NO_PULL_REQUEST counted as having a move
  (`Faults/ReportRefusedM3.lean`). Before Main's decision of 2026-12-20 it read `Idle t → ReportOwed s t → NextMove
  reaches s t`, which an open run at place 0 met for a task waiting at no act. -/
  | report {t : Task} : Idle t → ¬ Unstarted t → ReportOpen s t → NextMove reaches s t
  /-- M4 -/
  | read {t : Task} : Attesting t → ReadDue s t → NextMove reaches s t
  /-- M5 -/
  | join {t : Task} : t.state = TaskRunning → t.wait = WaitJoin → NextMove reaches s t
  /-- M6 -/
  | waitsOn {t u : Task} : Attesting t → WaitsFor s t u → NextMove reaches s u → NextMove reaches s t
  /-- M6 for an idle attester whose inputs are not ready: an unpassed join input has its own next move. `joinIds`
  takes direct needs and implementation inputs (`record/attestations.go:84-102`); the copy excludes carried unmerged
  inputs (`Attest.lean:143-156`). Each join-input edge descends the needs rank, so these waits have no cycle
  (`SameRun.joinInputEdge_wellFounded`). The settle rejoins a stale attester when its join is ready
  (`workflow/attestation.go:672-677`, as modelled by `Step.lean:505-509`). -/
  | waitsOnInput {t u : Task} : Idle t → ¬ Unstarted t → s.attests = true → isStepPlace t t.«at» = true →
      (stepAt t t.«at»).1.attests = true → (completionInputs s t t.«at»).2 = false →
      u ∈ s.tasks → u.id ∈ joinIds s.tasks t → u.id ≠ t.id → (stepsPassed u = false ∨ u.passedHead = "") →
      Finished u = false → NextMove reaches s u → NextMove reaches s t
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

/-- Every recorded approval names its head: each row whose decision approves, and each linked pull request whose
decision approves, holds a non-empty head (LEGION 2026-12-20 13:02:12Z). Go records a review's decision at the head
`reviewHead` gives (`workflow/review.go:1175`): an app's submission head, else the review's `commit_id`
(`:1323-1328`), which intake reads from the webhook unchecked (`intake/decode.go:1510`); the intake check that refuses
an approval naming no head is pending the intake fix's PR. -/
def ApprovalsHeaded (s : State) : Prop :=
  (∀ w ∈ s.rows, w.decision.state = DecisionApproved → w.decision.head ≠ "") ∧
    ∀ p ∈ s.linked, p.decision.state = DecisionApproved → p.decision.head ≠ ""

instance (s : State) : Decidable (ApprovalsHeaded s) := by unfold ApprovalsHeaded; infer_instance

/-- The recorded own pull request, when merged, names a head (LEGION 2026-12-20 14:12:38Z). There is no intake check;
the engine keeps the recorded head when a merge event names none (`workflow/pullrequest.go:1001-1006` at main c2d56297),
pinned by `TestAMergeThatNamesNoHeadMergesAtTheHeadTheRecordHolds` on branch infra-6532/headless-approval-main. -/
def MergedPullHeaded (s : State) : Prop :=
  s.pullRequest.state = PullRequestMerged → s.pullRequest.head ≠ ""

instance (s : State) : Decidable (MergedPullHeaded s) := by unfold MergedPullHeaded; infer_instance

/-- `MergedPullHeaded` carries forward where a state keeps the recorded pull request's state and head. -/
theorem mergedPullHeaded_of_eq {a b : State} (h : MergedPullHeaded a)
    (hs : b.pullRequest.state = a.pullRequest.state) (hh : b.pullRequest.head = a.pullRequest.head) :
    MergedPullHeaded b := fun hm => hh ▸ h (hs ▸ hm)

/-- The loader's contract on every state an event reads (README, "The input's contracts"): distinct task ids
(`plan.FromBlocks`, `plan_tasks`' key), implementation only at a step place and lines bounded (`Rows.Contract`), the
running steps known (`corerun/workflowcore/load.go:99-107`), effect ids not below 0 (the store's `check (id > 0)`), the
plan's needs acyclic and one merge, and every wait for an agent the core's own (its `Episode` the `await_agent` that
opened it, never 0: the loader skips a row whose mark names no open obligation,
`corerun/workflowcore/settle_inputs.go:99-157`, and `adoptWaits` hands the core every other wait,
`corerun/workflowcore/events.go:126-160`), the recorded own pull request, when merged, naming a head
(`MergedPullHeaded`), and every need naming a task of the plan (`plan.Validate` refuses a `needs` word that names no
task, `plan/validate.go:179, 240`), and the runs the core reads (`RunsCurrent.lean`, LEGION
2026-12-20 12:05:09Z): each open run of the generation of its step's role (`RunRolesAtSteps`), a role's positive entry
of one run (`EntriesApart`), the generation above 0 (`GenerationAbove`), one open run of a task, place and role in the
generation (`OpenRunsApart`), and every task of a plan named (`NamedTasks`, pending LEGION). -/
def Contract (s : State) : Prop :=
  Rows.Contract s ∧ s.runningAgentsKnown = true ∧ 0 ≤ s.lastEffect ∧ NeedsAcyclic s ∧ OneMerge s ∧
    (∀ w ∈ s.agentWaiters, w.episode ≠ 0) ∧ OwesApart s ∧ EntriesBelow s ∧ RunsApart s ∧
    MergedPullHeaded s ∧ (∀ t ∈ s.tasks, ∀ n ∈ t.needs, ∃ u ∈ s.tasks, u.id = n) ∧
    RunRolesAtSteps s ∧ EntriesApart s ∧ GenerationAbove s ∧ OpenRunsApart s ∧ NamedTasks s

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
merge into another issue's branch (M7; Go leaves such a task at its merge with nothing owed by design,
`engine_phase_start.go:151-170`, `doc.go:670-673`), or that it has not started (place 0: M6's wait on its needs, or the
engine's start of it, M9). A new pull request that takes the own-pull-request place of a task at its merge starts the
merger on it after the cutover (LEGION 2026-12-18 23:31Z; `infra-6532/merger-no-pull-refused`); until that lands, the
state is a named finding (`Writes.ReviewRoutes.gitHub_route_breaks`). -/
def IdleCarried (s : State) (t : Task) : Prop :=
  StartOwed s t ∨ OpenRunAt s t ∨ phaseAt t = Accepting ∨
    (phaseAt t = Merging ∧ s.pullRequest.state = PullRequestMerged ∧ s.pullRequest.mergedIntoIssueBase = true) ∨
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
    (Idle t → phaseAt t = Merging → s.pullRequest.state = PullRequestMerged →
      s.pullRequest.mergedIntoIssueBase = true ∨ s.closeHeld = true) ∧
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

/-- The run clauses `Inv` gives (`RunsCurrent.lean`): what M3's report path reads of the runs and the plan, but
`OpenRunCurrent`, which no core event keeps (`RunsCurrentFindings.lean`). -/
theorem inv_runs {s : State} (h : Inv s) :
    RunRolesAtSteps s ∧ EntriesApart s ∧ GenerationAbove s ∧ OpenRunsApart s ∧ NamedTasks s :=
  h.1.2.2.2.2.2.2.2.2.2.2.2

/-- `Inv` gives that the recorded own pull request, when merged, names a head (`MergedPullHeaded`). -/
theorem mergedPullHeaded_of_inv {s : State} (h : Inv s) : MergedPullHeaded s :=
  h.1.2.2.2.2.2.2.2.2.2.1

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

/-- The completion route's commit rule (`api/handoff.go:351-353` at c2acaa0c): a completion of the implementer, the
merger or a deployment role (`claim.IsDeploymentRole`, the copy's `isLegionRole = false`, as the verdict clause of
`EventOK` reads it) that names no commit is refused (`requireFailureFields`) before anything is read or recorded. Its
Go tests: the implementer's `TestHandoffCompleteReadsTheCommitOnlyForAPhaseCompletionAfterTheGrant`
(`api/handoff_test.go:1519`, the refusal asserted at `:1529`) and
`TestHandoffCompleteRecordsTheImplementersRecordAndTheOpenPullRequestGitHubShows` (`:429`, asserted at `:436`); a
deployment role's `TestADeploymentRoleReportsWithAVerdictAndACommit` (`api/handoff_deployment_role_test.go:73`, row
"no commit"). No Go test covers the merger's yet; Main is having one written. -/
def ReportCommits (r : Report) : Prop :=
  r.role = Implementer ∨ r.role = Merger ∨ isLegionRole r.role = false → r.commit ≠ ""

instance (r : Report) : Decidable (ReportCommits r) := by unfold ReportCommits; infer_instance

/-- The contract on each event a fact applies, read in the state it is applied to. A hand-off is its step's start
(`corerun/workflowcore/events.go:180-199`); since LEGION's rule of 2026-12-18 08:34Z its free branch ends the task's wait
(`HandOffEndsWait`), so no exclusion of a stale hand-off remains here. The run of an owed task is open from the
transaction that applied its owe (`EngineWrite.startRun`; `corerun/workflowcore/carry.go:166-202`, `record.StartRun` in
the owe's transaction), before its delivery (`daemon/outbox.go:5026-5038`, a later transaction) and before any report of
its worker; so a delivery finds the run of each owe its effect reads open, and a report finds it open only for the owes
it closes: those matching the newest run at the place, `Case.entry`, in its task, place, role and entry (`closeOwed`
closes only those owes, `Step.lean:795-796`, Go `core/workflow/step.go:208-211` with `:544-559`; `runMatch`). The run of each owe is of
that run's own entry (`OweRunOpen`, P2 and P3, LEGION 2026-12-20 12:01:17Z, 12:05:09Z and 14:23:26Z). The completion route takes a tester's report, and a plan role's, only
with the verdict pass or fail (`api/handoff.go:350-363`: `TESTER_VERDICT_REQUIRED`, `STEP_VERDICT_REQUIRED`), and the
implementer's, the merger's and a deployment role's only naming a commit (`ReportCommits`, `api/handoff.go:351-353`;
the owner withdrew the copy's rule 16b on 2026-12-20, LEGION 18:28Z, so this clause is what holds a task that
implements to a passed head, `Heads.headAt_report`). An own
pull request's event carries the pull request the record holds (the handler writes the row, then raises the event in the
same fact, `workflow/pullrequest.go:437` then `:522`), or, at a task that stands at its merge, rule 2's answer
(`MergePullRules`; its Go port raises the event at the merge, after the cutover, `merger-no-pull-refused-for-go.md` lines
290-294): a new own pull request, open, or that pull request merged into the issue's base, which the GitHub write
before it does not carry (`KeepsBranchMerge`). A merge elsewhere at the merge comes only through that write, after
which the event carries the record's pull request. An event that newly merged it elsewhere would leave the task idle at
its merge outside `Carried` (a task at its merge step with its merge run open, and that event: `atMergePull` moves
nothing; checked by decide +kernel when the clause was set, 2026-12-19). An own pull request's event that carries a
merged pull request names a head (LEGION 2026-12-20 14:12:38Z): no intake check refuses a merge that names none, but the
engine keeps the recorded head when a merge event names none (`workflow/pullrequest.go:1001-1006` at main c2d56297),
pinned by `TestAMergeThatNamesNoHeadMergesAtTheHeadTheRecordHolds` on branch infra-6532/headless-approval-main; so the
recorded pull request keeps `MergedPullHeaded`. -/
def EventOK (s : State) (e : Event) : Prop :=
  (e.kind = EventAwaitAgent → StartMatches s e.agentStart) ∧
  (e.kind = EventDelivered → ∀ o ∈ s.owed, o.effect = e.effect → OweRunOpen s o) ∧
  (e.kind = EventReport → ∀ o ∈ s.owed, runMatch s e.report o = true → OweRunOpen s o) ∧
  (e.kind = EventReport → (e.report.role = Tester ∨ isLegionRole e.report.role = false) →
    e.report.verdict = VerdictPass ∨ e.report.verdict = VerdictFail) ∧
  (e.kind = EventReport → ReportCommits e.report) ∧
  (e.kind = EventPullRequest → e.pullRequest.own = true →
    (e.pullRequest.pullRequest.state = s.pullRequest.state ∧
        e.pullRequest.pullRequest.mergedIntoIssueBase = s.pullRequest.mergedIntoIssueBase) ∨
      ((taskIndex s.tasks e.pullRequest.task).2 &&
          standing (s.tasks.getD (taskIndex s.tasks e.pullRequest.task).1 default) == Merging) = true ∧
        (e.pullRequest.pullRequest.state = PullRequestOpen ∨
          e.pullRequest.pullRequest.state = PullRequestMerged ∧ e.pullRequest.pullRequest.mergedIntoIssueBase = true)) ∧
  (e.kind = EventPullRequest → e.pullRequest.own = true → e.pullRequest.pullRequest.state = PullRequestMerged →
    e.pullRequest.pullRequest.head ≠ "")

set_option synthInstance.maxHeartbeats 400000 in
set_option synthInstance.maxSize 1024 in
/-- `EventOK` decides; its instance search is larger than the default bound, so it is stated once here. -/
instance eventOK_decidable (s : State) (e : Event) : Decidable (EventOK s e) := by
  unfold EventOK StartMatches ReportCommits; infer_instance

/-- The owe's own entry's run is an open run of its task and place in the generation. -/
theorem OweRunOpen.openRun {s : State} {w : Owed} (h : OweRunOpen s w) :
    ∃ r ∈ s.openRuns, r.task = w.task ∧ r.place = w.place ∧ r.generation = s.generation := by
  obtain ⟨r, hr, h1, h2, h3, -⟩ := h
  exact ⟨r, hr, h1, h2, h3⟩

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
contract leaves the invariant and, where each notice the state then owes reaches its recipient, a next move for every
open task of an issue that wants agents. -/
def FactKeepsProgress (stepFn : State → Event → State × List Effect) : Prop :=
  ∀ (reaches : Notice → Prop) (s : State) (acts : List Act) («at» : Core.Time) (mid post : List Act),
    Inv s → FactActs stepFn «at» mid post s [] acts →
    (∀ t n, NoticeOwed (factOf stepFn s acts «at» mid post) t n → reaches n) →
    Inv (factOf stepFn s acts «at» mid post) ∧ Progressing reaches (factOf stepFn s acts «at» mid post)

/-- Every fact of a run meets the contract on its acts, from the state the facts before it left. -/
def FactsOK (stepFn : State → Event → State × List Effect) :
    State → List (List Act × Core.Time × List Act × List Act) → Prop
  | _, [] => True
  | s, (acts, «at», mid, post) :: facts =>
    FactActs stepFn «at» mid post s [] acts ∧ FactsOK stepFn (factOf stepFn s acts «at» mid post) facts

/-- **Progress over a run**: at every state a run of facts reaches from one that keeps the invariant, every open task of
an issue that wants agents has a next move, where each notice owed there reaches its recipient. -/
def RunKeepsProgress (stepFn : State → Event → State × List Effect) : Prop :=
  ∀ (reaches : Notice → Prop) (s : State) (facts : List (List Act × Core.Time × List Act × List Act)), Inv s →
    FactsOK stepFn s facts → ∀ k, 0 < k → k ≤ facts.length →
      (∀ t n, NoticeOwed (runFacts stepFn s (facts.take k)) t n → reaches n) →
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
    (∀ t n, NoticeOwed (closeFact stepFn s «at» mid post) t n → reaches n) →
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
  | waitsOnInput hi _ _ _ _ _ _ _ _ _ _ _ => exact hI hi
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

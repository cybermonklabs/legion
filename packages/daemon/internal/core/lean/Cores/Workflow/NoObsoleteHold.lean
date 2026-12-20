import Cores.Workflow.AgentWaitRules
import Cores.Workflow.GateRules
import Cores.Workflow.Fact
import Cores.Workflow.ProofsBase
import Cores.Workflow.Rows.Inputs

/-!
# No obsolete hold on open work: the statement

The guarantee INFRA-6532 states from INFRA-3570's spec (R6, R7, R8, R13, R24, R29, R41, R42), agreed by LEGION at
2026-12-17 22:45Z from the draft of t-progress (section 8): every task that the workflow core holds has a current
reason that the spec names. A hold is the core's own: a task of the issue's plan that is not finished, of an issue in
the workflow, standing in any state but running, or running with a wait. The reasons are the waits the spec keeps:

- R6, the agent does another step: its held start, the core's own wait of the current generation at its place, cannot
  start, because the agent runs another task's step or an earlier held start of that agent waits first;
- R8, the join of its inputs, asked at a step of its line;
- R7 and R24, an input it joins has not passed at a recorded head, among them an input a failure returned;
- R13, at a review step, an approval of its pull request's head has not come;
- R7, R13 and R24, at the merge's gate, which is shut, and no read of its own head lacks an input;
- R24, passed, its attestation not complete, and the settle neither returns it nor rejoins it;
- the owner's stop and the lost role's stop, the two causes LEGION kept for the `held` state (2026-12-18 15:01Z), and a
  stop whose cause the record does not hold, read as unknown (LEGION's ruling of 2026-12-19, through Main): the
  controller is told it once, and it never restarts itself.

R29, R37, R41 and R42 delete every other hold: the lingering tree, the retro or merge held for children, the roots
resting on a design-gate approval, the start held while Dispatch shows an open child, the agent held by children, the
release that waits for the tree's promotion, and the `held` task state for any other cause (LEGION 22:45Z, 15:01Z). A
parent issue still waits for its open children before it closes (R41), which is a state of the issue, not a hold of a
task.

The guarantee is read after each fact as the runner applies it (`Progress.factOf`, `Fact.lean`, shared with the
progress guarantee): the fact's acts (core events and the engine's writes, `Progress.EngineWrite`), then its close in
the order of LEGION's fix of the held start: the `Settle`, the engine's acts at the end of that apply and every
hand-off they queued (`Progress.CloseAct`: runs started and ended, each start's `SettleStart`, the running steps read
again, each task the `Settle` made ready moved to its first step or to the wait for its join, a lost role's stop, the
move time, a handoff cleared, a merge forward, each start handed to the core), the `AgentAvailable` of the issue's
generation, and that apply's own end (`Progress.AvailAct`: a released start's `SettleStart` and its run's start, a run's
end). It holds from every state that meets the loader's contract (`HoldContract`), each engine write leaving that
contract, so the statement covers every write the contract allows. `EngineWrite.unlisted` and `EngineWrite.reviewWrite`
admit any state, so for a write the contract on acts asks, in effect, only that it leave the loader's contract.
`NoObsoleteHoldProof.lean` proves it; `Faults/Hold*.lean` plant each of the seven holds back and refute it, and
`Faults/StopUnreturned.lean` plants the stop of a failed step with no step to return to.

## The three exclusions on this branch

The statement proved here (`FactKeepsNoObsoleteHoldExcept`) is NOT the unconditional guarantee
(`FactKeepsNoObsoleteHold`). It carries three exclusions, each the absence on this branch (#10082's head
dd2687611432) of a change LEGION decided, whose fix stands on its own branch in both the copy and Go. Go cites are at
that head, under `packages/daemon/internal/`.

1. `Unsettled`, in the conclusion (`NoObsoleteHoldExcept`), until t-g1-sf merges (`infra-6532/g1-sf-main`
   8e555a8bef3d, the fix in copy and Go): the settle makes one pass of `settleAttestations`, so a task that pass moves
   to passed, or makes ready, after it read the task is not finished, rejoined or moved before the next fact (LEGION
   2026-12-18 01:41Z: the pass repeats until it changes nothing). Go backing: Go's settle makes the same single pass
   (`core/workflow/settle.go:34-42`, `settleAttestations` once, `core/workflow/attest.go:1012`), so the exclusion
   states what Go does today, and the next fact's settle acts on the task.
2. The report clause of `ForeignRow`, on the events of a fact (`ForeignReport`), until R2 merges
   (`infra-6532/report-place` e48a268e06da, LEGION's rule 9a, the fix in copy and Go): a report taken as current by its
   phase alone (`Case.current`, `Step.lean`'s `report`) while its role is not the role of the step its task stands at.
   A gap with no Go backing: it excludes real Go behaviour on this base, where Go's `report` takes such a report as
   current (`core/workflow/step.go:140`).
3. The pull request clause of `ForeignRow` (`ForeignPull`), until pr-own-row merges (`infra-6532/pr-own-row-main`
   bdaa8f68883f, the fix in copy and Go): a pull request event that reads the implementer role's row
   (`rowAt … (rolePlace t Implementer) Implementer`, `Step.lean`'s `pullRequestEvent`) for a task standing at an
   implementing step of another role (LEGION 2026-12-18 03:02Z: the event moves a task only on its own step's row). A
   gap with no Go backing: it excludes real Go behaviour on this base, where Go's `pullRequestEvent` reads that row
   (`core/workflow/held.go:31`).

Each `ForeignRow` clause can move a task on a row that is not its own step's row, to a wait for its attestation at a
step whose work does not stand, which breaks the loader's contract (`stands`) and which no settle reads as standing.
`Faults/CurrentNoPlace.lean` shows the copy's own step reaching each clause and breaking the contract without the
exclusion. When all three merge, `fact_keeps_no_obsolete_hold` reads `FactKeepsNoObsoleteHold` itself.
-/

namespace Workflow.NoObsoleteHold

open SettleAttest

/-! ## Held -/

/-- R7, R24: the core has finished `t`: verifying or done, or its steps passed and its own pull request merged to
main, so it stands as on main. -/
def Finished (t : Task) : Prop := isDone t = true ∨ standsOnMain t = true

instance (t : Task) : Decidable (Finished t) := by unfold Finished; infer_instance

/-- R36, R42: the issue is in the workflow, so it wants agents for its open work. -/
def Wants (s : State) : Prop := s.outOfWorkflow = false

instance (s : State) : Decidable (Wants s) := by unfold Wants; infer_instance

/-- `t`, a task of `s`, is held: it is not finished, its issue wants agents, and the core keeps its step from running:
it stands in a state other than running, or it runs with a wait. -/
def Held (s : State) (t : Task) : Prop :=
  Wants s ∧ ¬ Finished t ∧ (t.state ≠ TaskRunning ∨ t.wait ≠ "")

instance (s : State) (t : Task) : Decidable (Held s t) := by unfold Held; infer_instance

/-! ## The reasons the spec names -/

/-- The held start at index `j` is `t`'s: the core's own wait (its episode is the `await_agent` that opened it) of the
current generation, at `t`'s place, and not stale (`staleWait`: its task still waits for an agent there, running or
stopped, and its step there still wants it). -/
def HeldStartOf (s : State) (t : Task) (j : Nat) : Prop :=
  j < s.agentWaiters.length ∧ (s.agentWaiters.getD j default).task = t.id ∧
    (s.agentWaiters.getD j default).place = t.«at» ∧ (s.agentWaiters.getD j default).episode ≠ 0 ∧
    (s.agentWaiters.getD j default).generation = s.generation ∧ staleWait s (s.agentWaiters.getD j default) = ""

instance (s : State) (t : Task) (j : Nat) : Decidable (HeldStartOf s t j) := by unfold HeldStartOf; infer_instance

/-- R6: `t` waits for its agent: running, waiting for an agent, with a held start of its own that cannot start
(`WaitReady` false: the agent runs another task's step, or an earlier held start of the current generation, not
stale, of that agent waits first). -/
def AgentBusy (s : State) (t : Task) : Prop :=
  t.state = TaskRunning ∧ t.wait = WaitAgent ∧ ∃ j < s.agentWaiters.length, HeldStartOf s t j ∧ ¬ WaitReady s j

/-- R8: `t` waits for the join of its inputs, asked at a step of its line. -/
def JoinPending (t : Task) : Prop :=
  t.state = TaskRunning ∧ t.wait = WaitJoin ∧ (stepAt t t.«at»).2 = true

/-- R7, R24: `t` waits for its attestation while an input it joins (one it needs, or an implementation task it reads)
has not passed at a recorded head, among them an input that a failure returned to its implementation step. -/
def NeedsUnpassed (s : State) (t : Task) : Prop :=
  t.state = TaskRunning ∧ t.wait = WaitAttestation ∧ ¬ JoinReady s t

/-- R13: `t` waits for its attestation at a review step, and the review has not approved its pull request's head: an
approval counts only for the commit it approves, and a person's approval only where the reviewer's row holds a report
(`ReviewLets`, LEGION 2026-12-19 11:30:16Z). -/
def ApprovalPending (s : State) (t : Task) : Prop :=
  t.state = TaskRunning ∧ t.wait = WaitAttestation ∧ JoinReady s t ∧ ¬ ReviewLets s t

/-- R7, R13, R24: `t` waits at the merge's gate, which is shut (`GateOpen` false: a task of the issue is neither done
nor on main, or `t`'s own pull request did not merge to main and its attestation is not complete), and its own head's
read lacks no input it needs, nor does it lack every read (`returnsLacking` false: else it returns, R24). -/
def GateShut (s : State) (t : Task) : Prop :=
  t.state = TaskRunning ∧ t.wait = WaitAttestation ∧ JoinReady s t ∧ ReviewLets s t ∧ GateRead t ∧
    ¬ GateOpen s t ∧ returnsLacking s t = false

/-- R8, R24: the settle moves `t` now: it returns to its last implementation step, its own head's read lacking an
input or no read of it possible (`returnsLacking`), or it is rejoined, its join no longer current (`RejoinsIdle`) or no
read of it possible (`rejoinsUnread`). -/
def MovesNow (s : State) (t : Task) : Prop :=
  returnsLacking s t = true ∨ rejoinsUnread s t = true ∨ RejoinsIdle s t

/-- R24, R7: `t` passed and waits for its attestation, which is not complete (a need not done, its join not current,
an attester not covering it, its own head's read not standing for the inputs it needs now or lacking a head it needs,
or its pull request at another head), and the settle does not move it now. -/
def AttestationPending (s : State) (t : Task) : Prop :=
  t.state = TaskPassed ∧ ¬ AttestationComplete s t ∧ ¬ MovesNow s t

/-- The owner stopped `t`, which the loader gives held with that cause (`corerun/workflowcore/line.go`, `line.state`;
the record's `TaskStopped` from `workflow/plan_stop.go`'s `taskStopped`). LEGION's decision of 2026-12-18 15:01Z keeps
the stop until agents (B) turns a stopped issue into backlog; it is no obsolete hold, since the owner asked for it. -/
def OwnerStopped (t : Task) : Prop := t.state = TaskHeld ∧ t.stopCause = StopOwner

/-- `t`'s role or model is gone, so no agent may start its step, and the loader gives it held with that cause
(`workflow/engine_phase_start.go`, `stopLostRole` and `keepLostStop`; the engine's write `Progress.EngineWrite.stopTask`
and the close's `Progress.CloseAct.stop`). LEGION's decision of 2026-12-18 15:01Z keeps it until agents (A) gives
R42's "failed to start" its own claim state; R42 is met meanwhile, since the controller is told (INFRA-3570 spec v129,
design row 3). -/
def LostRoleStopped (t : Task) : Prop := t.state = TaskHeld ∧ t.stopCause = StopLostRole

/-- `t` stands stopped, and the record does not establish why, so the loader reads the cause as unknown (`StopUnknown`;
LEGION's ruling of 2026-12-19, Main's contract: the cause is stored beside the `stopped_reason` it was written for, and
the loader trusts a stopped row's cause only where the row's current reason is that stored reason, else unknown; a
cause is never inferred from the reason's text; a re-admission's `CarryPlan` copies its source's cause in the same
transaction). Such a task gets exactly one controller notice and a log, and never restarts itself: it is the
controller's to resolve, so it is no obsolete hold of the core. -/
def UnknownStopped (t : Task) : Prop := t.state = TaskHeld ∧ t.stopCause = StopUnknown

/-- The reasons the spec names for a hold, each read in `s` itself, so each is current. The last three are the named
cases of a stopped task (LEGION 2026-12-18 15:01Z, and the unknown cause of 2026-12-19): no other cause gives
`TaskHeld` (`HoldContract.stopped`), which every event keeps (`contract_kept`). That no event of the core writes
`TaskHeld` at all is `DoneOnly.step_keeps_held` of `b1b8cab5`, which this tree does not carry. -/
def HoldReason (s : State) (t : Task) : Prop :=
  AgentBusy s t ∨ JoinPending t ∨ NeedsUnpassed s t ∨ ApprovalPending s t ∨ GateShut s t ∨ AttestationPending s t ∨
    OwnerStopped t ∨ LostRoleStopped t ∨ UnknownStopped t

instance (s : State) (t : Task) : Decidable (AgentBusy s t) := by unfold AgentBusy; infer_instance
instance (t : Task) : Decidable (JoinPending t) := by unfold JoinPending; infer_instance
instance (s : State) (t : Task) : Decidable (NeedsUnpassed s t) := by unfold NeedsUnpassed; infer_instance
instance (s : State) (t : Task) : Decidable (ApprovalPending s t) := by unfold ApprovalPending; infer_instance
instance (s : State) (t : Task) : Decidable (GateShut s t) := by unfold GateShut; infer_instance
instance (s : State) (t : Task) : Decidable (MovesNow s t) := by unfold MovesNow; infer_instance
instance (t : Task) : Decidable (OwnerStopped t) := by unfold OwnerStopped; infer_instance
instance (t : Task) : Decidable (LostRoleStopped t) := by unfold LostRoleStopped; infer_instance
instance (t : Task) : Decidable (UnknownStopped t) := by unfold UnknownStopped; infer_instance
instance (s : State) (t : Task) : Decidable (AttestationPending s t) := by unfold AttestationPending; infer_instance
instance (s : State) (t : Task) : Decidable (HoldReason s t) := by unfold HoldReason; infer_instance

/-- No obsolete hold on open work: every task the core holds has a current reason the spec names. -/
def NoObsoleteHold (s : State) : Prop := ∀ t ∈ s.tasks, Held s t → HoldReason s t

instance (s : State) : Decidable (NoObsoleteHold s) := by unfold NoObsoleteHold; infer_instance

/-! ## The first exclusion, until t-g1-sf merges (`infra-6532/g1-sf-main` 8e555a8bef3d) -/

/-- The finish of the settle's pass would make passed `t` done: its attestation is complete (`finishAttested`). -/
def FinishMissed (s : State) (t : Task) : Prop := t.state = TaskPassed ∧ AttestationComplete s t

/-- The pass would rejoin passed `t`: its inputs passed at recorded heads, its join no longer current. -/
def RejoinMissed (s : State) (t : Task) : Prop := t.state = TaskPassed ∧ RejoinsIdle s t

/-- The pass would rejoin or move `t`, which waits for its attestation at a step whose work stands (the contract's
`stands`): its inputs passed at recorded heads, its review (if any) approved its pull request's head, and it does not
stand at a shut gate of the merge. -/
def MoveMissed (s : State) (t : Task) : Prop :=
  t.state = TaskRunning ∧ t.wait = WaitAttestation ∧ JoinReady s t ∧ ReviewLets s t ∧ (¬ GateRead t ∨ GateOpen s t)

/-- The exclusion, until t-g1-sf merges (`infra-6532/g1-sf-main` 8e555a8bef3d, the fix in copy and Go): the settle's
next pass of `settleAttestations` would act on `t`, which the single pass read before another task's move made it so
(LEGION 2026-12-18 01:41Z: the pass repeats until it changes nothing). Go backing: Go's settle makes the same single
pass (`core/workflow/settle.go:34-42` at dd2687611432). -/
def Unsettled (s : State) (t : Task) : Prop := FinishMissed s t ∨ RejoinMissed s t ∨ MoveMissed s t

instance (s : State) (t : Task) : Decidable (Unsettled s t) := by
  unfold Unsettled FinishMissed RejoinMissed MoveMissed; infer_instance

/-- `NoObsoleteHold` with the first exclusion: every task the core holds has a current reason the spec names, or the
settle's next pass would act on it. -/
def NoObsoleteHoldExcept (s : State) : Prop := ∀ t ∈ s.tasks, Held s t → HoldReason s t ∨ Unsettled s t

instance (s : State) : Decidable (NoObsoleteHoldExcept s) := by unfold NoObsoleteHoldExcept; infer_instance

theorem NoObsoleteHold.except {s : State} (h : NoObsoleteHold s) : NoObsoleteHoldExcept s :=
  fun t ht hh => Or.inl (h t ht hh)

/-! ## The second exclusion: its report clause until R2 merges (`infra-6532/report-place` e48a268e06da), its pull
request clause until pr-own-row merges (`infra-6532/pr-own-row-main` bdaa8f68883f) -/

/-- `role` is the role of the step `t` stands at, a step of its line. -/
def OfStep (t : Task) (role : String) : Prop := (stepAt t t.«at»).2 = true ∧ (stepAt t t.«at»).1.role = role

instance (t : Task) (role : String) : Decidable (OfStep t role) := by unfold OfStep; infer_instance

/-- The report clause, until R2 merges (`infra-6532/report-place` e48a268e06da, LEGION's rule 9a, the fix in copy and
Go): a report of a task the issue holds (`taskIndex` finds
its scope, `scopeTask`), not passed, that the copy takes as current (`Case.current`, `ProofsBase.lean`: its reported
phase is the phase its task stands at, and at a plan step a running task's step of its role runs, `Step.lean`'s
`report`) although its role is not the role of the step its task stands at (`OfStep`; LEGION 2026-12-18 03:24Z: such a
report is not current). A report of no such task, or of a passed one, is refused before the currency is read
(`HANDOFF_NOT_CURRENT_PHASE`), so it is not excluded. A gap with no Go backing: it excludes real Go behaviour on this
base, where Go's `report` takes such a report as current (`core/workflow/step.go:140` at dd2687611432). -/
def ForeignReport (s : State) (r : Report) : Prop :=
  (taskIndex s.tasks (scopeTask s r)).2 = true ∧ (Case.task s r).state ≠ TaskPassed ∧ Case.current s r = true ∧
    ¬ OfStep (Case.task s r) r.role

instance (s : State) (r : Report) : Decidable (ForeignReport s r) := by unfold ForeignReport; infer_instance

/-- The pull request clause, until pr-own-row merges (`infra-6532/pr-own-row-main` bdaa8f68883f, the fix in copy and
Go): a pull request event of the issue's own
pull request that names a task standing at an implementing step whose role is not the implementer's (`standing`,
`OfStep`). `pullRequestEvent` (`Step.lean`) reads the implementer role's row at `rolePlace t Implementer`, which is
then not the row of the task's step (LEGION 2026-12-18 03:02Z: the event moves a task only on its own step's row). A
gap with no Go backing: it excludes real Go behaviour on this base, where Go's `pullRequestEvent` reads that row
(`core/workflow/held.go:31` at dd2687611432). -/
def ForeignPull (s : State) (p : PullRequestEvent) : Prop :=
  p.own = true ∧ (taskIndex s.tasks p.task).2 = true ∧
    standing (s.tasks.getD (taskIndex s.tasks p.task).1 default) = Implementing ∧
    ¬ OfStep (s.tasks.getD (taskIndex s.tasks p.task).1 default) Implementer

instance (s : State) (p : PullRequestEvent) : Decidable (ForeignPull s p) := by unfold ForeignPull; infer_instance

/-- The second exclusion: an event that may move a task on a row that is not its own step's row, a report of another
role taken as current (`ForeignReport`, until R2 merges, `infra-6532/report-place` e48a268e06da) or a pull request
event read on the implementer's row of another role's step (`ForeignPull`, until pr-own-row merges,
`infra-6532/pr-own-row-main` bdaa8f68883f). Both clauses are gaps
with no Go backing: they exclude real Go behaviour on this base. -/
def ForeignRow (s : State) (e : Event) : Prop :=
  e.kind = EventReport ∧ ForeignReport s e.report ∨ e.kind = EventPullRequest ∧ ForeignPull s e.pullRequest

instance (s : State) (e : Event) : Decidable (ForeignRow s e) := by unfold ForeignRow; infer_instance

/-- An event that is no report and no pull request event is never excluded. -/
theorem ForeignRow.of_kind {s : State} {e : Event} (hr : e.kind ≠ EventReport) (hp : e.kind ≠ EventPullRequest) :
    ¬ ForeignRow s e := by
  rintro (⟨h, -⟩ | ⟨h, -⟩)
  · exact hr h
  · exact hp h

/-! ## The loader's contract -/

/-- The loader's contract the guarantee reads, each part the record's or the plan's:

- `ids`: distinct task ids (`plan.FromBlocks`, `plan_tasks`' key; Workflow/README.md, "The input's contracts");
- `states`: a task is running, passed, verifying, done or held; the loader gives no other state (LEGION 22:45Z: no
  `held_for_children` or `awaiting_children` is left to give; `held` only for the causes of `stopped`);
- `waits`: a running task waits for nothing, its agent, its join or its attestation;
- `backed`: a running task that waits for its agent has its held start, the core's own of the current generation at
  its place, not stale (a record wait row and its open `start` obligation are written and cleared together,
  `keepAgentWait`; README, "The input's contracts"). The record can hold a retro's legacy wait that the loader reads at
  place 0, at no step, so this part, like `waitsAtSteps`, holds after the deploy's conversion of the legacy waits
  (`LegacyWaits.lean`, `Migrated`), not of every raw record;
- `joins`: a running task that waits for its join stands at a step of its line (the core asks a join only there:
  `rejoinAttester`, `joinCarried`; the engine's `readyJoin` at the task's first step);
- `stands`: a running task that waits for its attestation stands at a step of its line whose work stands
  (`WorkStandsDoc`: the core sets that wait only on a completed or approved row, `passAttested`, `returnAttested`);
- `attesting`: a task is passed, or waits for its attestation, only on a plan that attests (the core writes passed only
  there, `doneState`, and the attestation's wait only there, `passAttested` and `returnAttested`). The run's attests
  flag is written at the run's first start (`Progress.RunStarted`), the core loads it from
  `run_retros.task_attestations`, and no plan version changes it;
- `merge`: at most one task merges, and no task needs it (`plan.Supported` refuses more than one sink and more than
  one merging task; the loader gives the merge to the one sink, `record.StoredPlan.MergingTask`);
- `episodes`: every held start is the core's own: its episode is the `await_agent` effect that opened it, never 0.
  This is S2's contract of the loader (`Workflow/README.md`, "The input's contracts"), stated as the proofs of held
  starts read it (`C5Starts.HeldStartsKept`, `AwaitAgentRepeat`). A held start the core opens takes the id of its
  `await_agent` effect, which the store keeps above 0 (`Progress.IdsPositive`, which each event of a fact meets);
- `reserves`: a held start is of a step that reserves an agent (the core holds a start only where `AgentBusyUnder`
  holds: a task with an id, a claim, neither the owner's step nor the merge);
- `apart`: a task that waits for its agent holds no running step (`pods.RunningColumn` lists a step only where its
  `step_wait` is empty; the core forgets a task's occupant before it holds its start);
- `lines`: a task's line has a step, fewer than `2 ^ 62` steps, and marks a step as implementing only where it is
  neither the acceptance, the retro nor the merge. With `ids` it is the rows' contract `Rows.Contract`
  (`Rows/Inputs.lean`): a task whose block names no step runs the project's default steps, `default_steps` that names no
  step is refused, the adapter marks `Implements` only on a step place (`corerun/workflowcore/line.go`, `lineSteps`),
  and `2 ^ 62` is the proofs' own bound on a place as an `Int64` (Workflow/README.md, row 5);
- `occupants`: the running agents come one per task in strictly ascending task order, and none where the record's
  running steps are not known (the loader gives one `AgentOccupant` for each running step, ordered by `t.task`, and
  sets `runningAgentsKnown`);
- `completed`: a step row with a commit or a record has a completion time: every writer of `phases.handoff_commit` and
  `handoff_record` sets `completed_at` in the same write or carries all three, and the handoff's clear empties all
  three (`Progress.clearedRow`); only a row written before migration `0026_phase_completed_at` and never written since
  could break it, which the deploy counts first (Main, 2026-12-18, `local/step-row-completion-check.md`);
- `sorted`: the rows come strictly in order of their key (task, place, role), the order `putRow` keeps. The loader sorts
  them so (`corerun/workflowcore/load.go`, `cmp.Or` over task, place and role), and the record's key holds one row per
  role and step (the `phases` key), so no two rows share a key;
- `waitsAtSteps`: a running task that waits for its agent stands at a step of its line. `backed` carries it (a held start
  that is not stale is wanted by the task's step at its place, `staleWait`), and the proofs lean on it there; it is named
  apart because, like `backed`, it holds after the legacy waits' conversion, and every fact keeps it;
- `stopped`: a held task is stopped by its owner, by its lost role, or for a cause the record does not establish, which
  the loader reads as unknown; no other cause gives `TaskHeld` (LEGION's decision of 2026-12-18 15:01Z, and its ruling
  of 2026-12-19 through Main: the cause is stored beside the `stopped_reason` it was written for, the loader trusts it
  only where the row's current reason is that stored reason and else reads `StopUnknown`, never guessing from the
  reason's text, and a re-admission's `CarryPlan` copies its source's cause in the same transaction). The loader reads
  the record's stop cause (`Task.stopCause`); of the
  three producers of a stop in the engine, the owner's stop (`workflow/plan_stop.go`, `taskStopped`) stays until
  agents (B) and the lost role's (`workflow/engine_phase_start.go`, `stopLostRole`, `keepLostStop`) until agents (A),
  while the third, the stop of a failed step with no implementation step to return to (`workflow/plan_stop.go`,
  `stopUnreturned`), is no rule: R7 (spec line 72) has that step run again itself, as one return, which the copy does
  (`returnPlace`, `Witnesses/NoFailedInputs.own_step_runs_again`), so its stop is deleted with this change
  (`Faults/StopUnreturned.lean`, `local/no-obsolete-hold-for-go.md`, section 8), and the store's migration releases
  every task an obsolete hold stops today. -/
structure HoldContract (s : State) : Prop where
  ids : (s.tasks.map (·.id)).Nodup
  states : ∀ t ∈ s.tasks,
    t.state = TaskRunning ∨ t.state = TaskPassed ∨ t.state = TaskVerifying ∨ t.state = TaskDone ∨
      t.state = TaskHeld
  waits : ∀ t ∈ s.tasks, t.state = TaskRunning →
    t.wait = "" ∨ t.wait = WaitAgent ∨ t.wait = WaitJoin ∨ t.wait = WaitAttestation
  backed : ∀ t ∈ s.tasks, t.state = TaskRunning → t.wait = WaitAgent →
    ∃ j < s.agentWaiters.length, HeldStartOf s t j
  joins : ∀ t ∈ s.tasks, t.state = TaskRunning → t.wait = WaitJoin → (stepAt t t.«at»).2 = true
  stands : ∀ t ∈ s.tasks, t.state = TaskRunning → t.wait = WaitAttestation →
    (stepAt t t.«at»).2 = true ∧ WorkStandsDoc s t
  attesting : ∀ t ∈ s.tasks, (t.state = TaskPassed ∨ t.state = TaskRunning ∧ t.wait = WaitAttestation) →
    s.attests = true
  merge : ∀ u ∈ s.tasks, merges u = true → (∀ v ∈ s.tasks, merges v = true → v.id = u.id) ∧
    ∀ v ∈ s.tasks, u.id ∉ v.needs
  episodes : ∀ w ∈ s.agentWaiters, w.episode ≠ 0
  reserves : ∀ w ∈ s.agentWaiters,
    w.task ≠ "" ∧ w.claim ≠ "" ∧ w.start.phase ≠ Merging ∧
      ∀ t ∈ s.tasks, t.id = w.task → (stepAt t w.place).1.owner = false
  apart : ∀ o ∈ s.runningAgents, ∀ t ∈ s.tasks, t.id = o.task → ¬ (t.state = TaskRunning ∧ t.wait = WaitAgent)
  lines : ∀ t ∈ s.tasks, 0 < t.line.length ∧ t.line.length < 2 ^ 62 ∧ Rows.ImplementsAtSteps t
  occupants : s.runningAgents.Pairwise (fun a b => a.task < b.task) ∧ (s.runningAgentsKnown = false → s.runningAgents = [])
  completed : ∀ r ∈ s.rows, (r.commit ≠ "" ∨ r.record ≠ "") → r.completed ≠ 0
  sorted : s.rows.Pairwise (fun a b =>
    ((compare a.task b.task).then ((compare a.place b.place).then (compare a.role b.role))) = .lt)
  waitsAtSteps : ∀ t ∈ s.tasks, t.state = TaskRunning → t.wait = WaitAgent → (stepAt t t.«at»).2 = true
  stopped : ∀ t ∈ s.tasks, t.state = TaskHeld →
    t.stopCause = StopOwner ∨ t.stopCause = StopLostRole ∨ t.stopCause = StopUnknown

instance (u : Task) : Decidable (Rows.ImplementsAtSteps u) := by unfold Rows.ImplementsAtSteps; infer_instance

/-- The runner's guard on an event: a hand-off (`AwaitAgent`) names a start the engine left owed, so its task stands
running at the start's place, waiting for nothing or for its agent (`Progress.handOffs`, `Fact.lean`;
`corerun/workflowcore/events.go`), and that place is no merge: the engine hands a start to the core only where its
agent is busy, and a merge reserves no agent (`AgentBusyUnder`, `AgentWaitRules.lean`, is false at a merge). Every
other event is unguarded. -/
def EventGuard (s : State) (e : Event) : Prop :=
  e.kind = EventAwaitAgent → ∀ t ∈ s.tasks, t.id = e.agentStart.task →
    t.state = TaskRunning ∧ t.«at» = e.agentStart.place ∧ (t.wait = "" ∨ t.wait = WaitAgent) ∧
      (stepAt t e.agentStart.place).1.phase ≠ Merging

instance (s : State) (e : Event) : Decidable (EventGuard s e) := by unfold EventGuard; infer_instance

theorem EventGuard.of_kind {s : State} {e : Event} (h : e.kind ≠ EventAwaitAgent) : EventGuard s e :=
  fun hk => absurd hk h

/-! ## The fact, and the guarantee -/

/-- The contract on a fact's acts for this guarantee, in the shape of `Progress.ActsOK` (`Progress.lean`): each act
meets `guard` in the state it is applied to; each event meets the runner's guard (`EventGuard`), is not excluded (`ex`:
`ForeignRow` for the statement proved here, nothing for the guarantee itself), is at a time of the runner (above 0: a
row's completion time 0 reads as not completed, doc.go:15-16) and mints ids above 0 (`Progress.IdsPositive`, the
store's `check (id > 0)`); each write is one of the engine's (`Progress.EngineWrite`, `Fact.lean`) and leaves the
loader's contract. -/
def HoldActsOK (stepFn : State → Event → State × List Effect) (ex : State → Event → Prop)
    (guard : State → Progress.Act → Prop) : State → List Progress.Act → Prop
  | _, [] => True
  | s, .event e :: acts => guard s (.event e) ∧ EventGuard s e ∧ ¬ ex s e ∧ e.«at» ≠ 0 ∧
      Progress.IdsPositive (stepFn s e).2 ∧ HoldActsOK stepFn ex guard (stepFn s e).1 acts
  | s, .write s' :: acts => guard s (.write s') ∧ (∃ Q R, Progress.EngineWrite s s' Q R) ∧ HoldContract s' ∧
      HoldActsOK stepFn ex guard s' acts

/-- The contract on the close of a fact for this guarantee, in the shape of `Progress.CloseOK`: the close's time is the
runner's, the `Settle` mints ids above 0, the engine's acts before the `AgentAvailable` are `Progress.CloseAct`s
meeting `HoldActsOK`, the `AgentAvailable` mints ids above 0, and the acts of its apply's own end are
`Progress.AvailAct`s meeting `HoldActsOK`. -/
def HoldCloseOK (stepFn : State → Event → State × List Effect) (ex : State → Event → Prop) («at» : Core.Time)
    (mid post : List Progress.Act) (s : State) : Prop :=
  «at» ≠ 0 ∧ Progress.IdsPositive (stepFn s (NewSettle «at»)).2 ∧
    HoldActsOK stepFn ex Progress.CloseAct (stepFn s (NewSettle «at»)).1 mid ∧
    Progress.IdsPositive (stepFn (Progress.runActs stepFn (stepFn s (NewSettle «at»)).1 mid)
      (NewAgentAvailable «at» (stepFn s (NewSettle «at»)).1.generation)).2 ∧
    HoldActsOK stepFn ex Progress.AvailAct
      (stepFn (Progress.runActs stepFn (stepFn s (NewSettle «at»)).1 mid)
        (NewAgentAvailable «at» (stepFn s (NewSettle «at»)).1.generation)).1 post

/-- A guarantee `Inv` over a step function, but for the events `Ex` excludes: every fact as the runner applies it
(`Progress.factOf`: its acts, then its close, the `Settle`, the engine's acts before the `AgentAvailable` of the
generation, it, and the acts of its apply's own end), from every state that meets the loader's contract, whose acts and
close meet `HoldActsOK` and `HoldCloseOK`, leaves `Inv` and keeps the contract. -/
def FactKeepsBut (Ex : State → Event → Prop) (Inv : State → Prop) (stepFn : State → Event → State × List Effect) :
    Prop :=
  ∀ (s : State) (acts : List Progress.Act) («at» : Core.Time) (mid post : List Progress.Act), HoldContract s →
    HoldActsOK stepFn Ex (fun _ _ => True) s acts → HoldCloseOK stepFn Ex «at» mid post (Progress.runActs stepFn s acts) →
      Inv (Progress.factOf stepFn s acts «at» mid post) ∧ HoldContract (Progress.factOf stepFn s acts «at» mid post)

/-- A guarantee `Inv` over every fact, no event excluded. -/
abbrev FactKeeps (Inv : State → Prop) (stepFn : State → Event → State × List Effect) : Prop :=
  FactKeepsBut (fun _ _ => False) Inv stepFn

/-- The guarantee: every fact leaves no obsolete hold. Not proved on this branch, which proves it only with the three
exclusions of `FactKeepsNoObsoleteHoldExcept`, each standing until its branch merges. -/
abbrev FactKeepsNoObsoleteHold := FactKeeps NoObsoleteHold

/-- The guarantee with its three exclusions, which `fact_keeps_no_obsolete_hold` proves on this branch: `Unsettled` in
the conclusion until t-g1-sf merges (`infra-6532/g1-sf-main` 8e555a8bef3d; Go backing: Go's settle makes the same
single pass), and on the events `ForeignRow`'s report clause until R2 merges (`infra-6532/report-place` e48a268e06da)
and its pull request clause until pr-own-row merges (`infra-6532/pr-own-row-main` bdaa8f68883f) (gaps with no Go
backing: they exclude real Go behaviour on this base; each fix is on its branch in copy and Go). -/
abbrev FactKeepsNoObsoleteHoldExcept := FactKeepsBut ForeignRow NoObsoleteHoldExcept

theorem FactKeepsBut.mono {Ex : State → Event → Prop} {I J : State → Prop}
    {stepFn : State → Event → State × List Effect} (hij : ∀ s, I s → J s) (h : FactKeepsBut Ex I stepFn) :
    FactKeepsBut Ex J stepFn :=
  fun s acts a mid post hs ha hc => ⟨hij _ (h s acts a mid post hs ha hc).1, (h s acts a mid post hs ha hc).2⟩

/-- The guarantee's first half over any loader's contract `C`: every fact from a state that meets `C` leaves `Inv`, but
for the events `Ex` excludes. A planted loader contract (`Faults/HoldHeldState.lean`) is refuted in this form. -/
def FactKeepsUnder (C : State → Prop) (Ex : State → Event → Prop) (Inv : State → Prop)
    (stepFn : State → Event → State × List Effect) : Prop :=
  ∀ (s : State) (acts : List Progress.Act) («at» : Core.Time) (mid post : List Progress.Act), C s →
    HoldActsOK stepFn Ex (fun _ _ => True) s acts → HoldCloseOK stepFn Ex «at» mid post (Progress.runActs stepFn s acts) →
      Inv (Progress.factOf stepFn s acts «at» mid post)

theorem FactKeepsBut.under {Ex : State → Event → Prop} {Inv : State → Prop}
    {stepFn : State → Event → State × List Effect} (h : FactKeepsBut Ex Inv stepFn) :
    FactKeepsUnder HoldContract Ex Inv stepFn :=
  fun s acts a mid post hs ha hc => (h s acts a mid post hs ha hc).1

/-- Each fact of a run meets `HoldActsOK` and `HoldCloseOK` from the state the facts before it left. -/
def RunOK (stepFn : State → Event → State × List Effect) (Ex : State → Event → Prop) :
    State → List (List Progress.Act × Core.Time × List Progress.Act × List Progress.Act) → Prop
  | _, [] => True
  | s, (acts, «at», mid, post) :: rest => HoldActsOK stepFn Ex (fun _ _ => True) s acts ∧
      HoldCloseOK stepFn Ex «at» mid post (Progress.runActs stepFn s acts) ∧
      RunOK stepFn Ex (Progress.factOf stepFn s acts «at» mid post) rest

/-- A guarantee `Inv` over every run of facts (`Progress.runFacts`), but for the events `Ex` excludes: from a state that
meets the loader's contract, through facts each meeting `RunOK`, every run ends with `Inv`. -/
def RunKeepsBut (Ex : State → Event → Prop) (Inv : State → Prop) (stepFn : State → Event → State × List Effect) :
    Prop :=
  ∀ (s : State) (fs : List (List Progress.Act × Core.Time × List Progress.Act × List Progress.Act)), HoldContract s →
    RunOK stepFn Ex s fs → fs ≠ [] → Inv (Progress.runFacts stepFn s fs)

abbrev RunKeeps (Inv : State → Prop) (stepFn : State → Event → State × List Effect) : Prop :=
  RunKeepsBut (fun _ _ => False) Inv stepFn

abbrev RunKeepsNoObsoleteHold := RunKeeps NoObsoleteHold
abbrev RunKeepsNoObsoleteHoldExcept := RunKeepsBut ForeignRow NoObsoleteHoldExcept

/-- The run form follows from the fact form. -/
theorem run_of_fact {Ex : State → Event → Prop} {Inv : State → Prop} {stepFn : State → Event → State × List Effect}
    (h : FactKeepsBut Ex Inv stepFn) : RunKeepsBut Ex Inv stepFn := by
  intro s fs hs hfs hne
  induction fs generalizing s with
  | nil => exact absurd rfl hne
  | cons p rest ih =>
    obtain ⟨acts, a, mid, post⟩ := p
    obtain ⟨ha, hc, hrest⟩ := hfs
    have h1 := h s acts a mid post hs ha hc
    cases rest with
    | nil => exact h1.1
    | cons q rest' => exact ih (Progress.factOf stepFn s acts a mid post) h1.2 hrest (by simp)

/-- info: 'Workflow.NoObsoleteHold.run_of_fact' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms run_of_fact

end Workflow.NoObsoleteHold

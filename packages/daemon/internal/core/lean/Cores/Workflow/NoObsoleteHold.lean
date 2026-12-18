import Cores.Workflow.AgentWaitRules
import Cores.Workflow.GateRules
import Cores.Workflow.Fact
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
- R24, passed, its attestation not complete, and the settle neither returns it nor rejoins it.

R29, R37, R41 and R42 delete every other hold: the lingering tree, the retro or merge held for children, the roots
resting on a design-gate approval, the start held while Dispatch shows an open child, the agent held by children, the
release that waits for the tree's promotion, and the `held` task state (LEGION 22:45Z). A parent issue still waits for
its open children before it closes (R41), which is a state of the issue, not a hold of a task.

The guarantee is read after each fact as the runner applies it (`Progress.factOf`, `Fact.lean`, shared with the
progress guarantee as of `63e7d2e0`): the fact's acts (core events and the engine's writes, `Progress.EngineWrite`),
then its close: the `Settle`, the engine's acts at the end of that apply (`Progress.CloseAct`: runs started and ended,
the running steps read again, each task the `Settle` made ready moved to its first step, its start handed to the core
where its agent is busy), then the `AgentAvailable` of the issue's generation. It holds from every state that meets
the loader's contract (`HoldContract`), each engine write leaving that contract, so the statement covers every write
the contract allows. `NoObsoleteHoldProof.lean` proves it; `Faults/Hold*.lean` plant each of the seven holds back and
refute it. LEGION agreed the event, `Settle`, `AgentAvailable` shape at 2026-12-17 22:45Z; Main's decision of
2026-12-18 refines it with the engine's writes between them, as the runner makes them.

One exclusion stands for now (`Unsettled`, `NoObsoleteHoldExcept`): the copy's settle makes one pass of
`settleAttestations`, so a task that pass moves to passed, or makes ready, after it read the task is not finished,
rejoined or moved before the next fact. LEGION decided at 2026-12-18 01:41Z (into #10082, model first) that the pass
repeats until it changes nothing; the worker SettleFixpoint models it on `infra-6532/settle-fixpoint`. When it lands
the exclusion goes and `fact_keeps_no_obsolete_hold` reads `NoObsoleteHold` itself.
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
current generation, at `t`'s place, and not stale (`staleWait`: its task still waits for an agent there, running, and
its step there still wants it). -/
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
approval counts only for the commit it approves. -/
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
an attester not covering it, its own head's read not standing or lacking a head it needs, or its pull request at
another head), and the settle does not move it now. -/
def AttestationPending (s : State) (t : Task) : Prop :=
  t.state = TaskPassed ∧ ¬ AttestationComplete s t ∧ ¬ MovesNow s t

/-- The owner stopped `t`, which the loader gives held with that cause (`line.state` at `23c0f740`, the record's
`TaskStopped` from `workflow/plan_stop.go`'s `taskStopped`). LEGION's decision of 2026-12-18 15:01Z keeps the stop
until agents (B) turns a stopped issue into backlog; it is no obsolete hold, since the owner asked for it. -/
def OwnerStopped (t : Task) : Prop := t.state = TaskHeld ∧ t.stopCause = StopOwner

/-- `t`'s role or model is gone, so no agent may start its step, and the loader gives it held with that cause
(`workflow/engine_phase_start.go`, `stopLostRole` and `keepLostStop`). LEGION's decision of 2026-12-18 15:01Z keeps it
until agents (A) gives R42's "failed to start" its own claim state; R42 is met meanwhile, since the controller is
told. -/
def LostRoleStopped (t : Task) : Prop := t.state = TaskHeld ∧ t.stopCause = StopLostRole

/-- The reasons the spec names for a hold, each read in `s` itself, so each is current. The last two are the one named
case of a stopped task (LEGION 2026-12-18 15:01Z): no other cause gives `TaskHeld` (`HoldContract.stopped`), and no
step of the core writes it (`DoneOnly.step_keeps_held`). -/
def HoldReason (s : State) (t : Task) : Prop :=
  AgentBusy s t ∨ JoinPending t ∨ NeedsUnpassed s t ∨ ApprovalPending s t ∨ GateShut s t ∨ AttestationPending s t ∨
    OwnerStopped t ∨ LostRoleStopped t

instance (s : State) (t : Task) : Decidable (AgentBusy s t) := by unfold AgentBusy; infer_instance
instance (t : Task) : Decidable (JoinPending t) := by unfold JoinPending; infer_instance
instance (s : State) (t : Task) : Decidable (NeedsUnpassed s t) := by unfold NeedsUnpassed; infer_instance
instance (s : State) (t : Task) : Decidable (ApprovalPending s t) := by unfold ApprovalPending; infer_instance
instance (s : State) (t : Task) : Decidable (GateShut s t) := by unfold GateShut; infer_instance
instance (s : State) (t : Task) : Decidable (MovesNow s t) := by unfold MovesNow; infer_instance
instance (t : Task) : Decidable (OwnerStopped t) := by unfold OwnerStopped; infer_instance
instance (t : Task) : Decidable (LostRoleStopped t) := by unfold LostRoleStopped; infer_instance
instance (s : State) (t : Task) : Decidable (AttestationPending s t) := by unfold AttestationPending; infer_instance
instance (s : State) (t : Task) : Decidable (HoldReason s t) := by unfold HoldReason; infer_instance

/-- No obsolete hold on open work: every task the core holds has a current reason the spec names. -/
def NoObsoleteHold (s : State) : Prop := ∀ t ∈ s.tasks, Held s t → HoldReason s t

instance (s : State) : Decidable (NoObsoleteHold s) := by unfold NoObsoleteHold; infer_instance

/-! ## The one exclusion, until the settle repeats its pass (LEGION 2026-12-18 01:41Z) -/

/-- The finish of the settle's pass would make passed `t` done: its attestation is complete (`finishAttested`). -/
def FinishMissed (s : State) (t : Task) : Prop := t.state = TaskPassed ∧ AttestationComplete s t

/-- The pass would rejoin passed `t`: its inputs passed at recorded heads, its join no longer current. -/
def RejoinMissed (s : State) (t : Task) : Prop := t.state = TaskPassed ∧ RejoinsIdle s t

/-- The pass would rejoin or move `t`, which waits for its attestation at a step whose work stands (the contract's
`stands`): its inputs passed at recorded heads, its review (if any) approved its pull request's head, and it does not
stand at a shut gate of the merge. -/
def MoveMissed (s : State) (t : Task) : Prop :=
  t.state = TaskRunning ∧ t.wait = WaitAttestation ∧ JoinReady s t ∧ ReviewLets s t ∧ (¬ GateRead t ∨ GateOpen s t)

/-- The exclusion: the settle's next pass of `settleAttestations` would act on `t`, which the copy's single pass read
before another task's move made it so. LEGION's decision of 2026-12-18 01:41Z removes it: the pass repeats until it
changes nothing (worker SettleFixpoint, branch `infra-6532/settle-fixpoint`). -/
def Unsettled (s : State) (t : Task) : Prop := FinishMissed s t ∨ RejoinMissed s t ∨ MoveMissed s t

instance (s : State) (t : Task) : Decidable (AttestationComplete s t) := by unfold AttestationComplete; infer_instance
instance (s : State) (t : Task) : Decidable (RejoinsIdle s t) := by unfold RejoinsIdle JoinReady; infer_instance
instance (s : State) (t : Task) : Decidable (ReviewLets s t) := by unfold ReviewLets; infer_instance
instance (t : Task) : Decidable (GateRead t) := by unfold GateRead; infer_instance
instance (s : State) (t : Task) : Decidable (Unsettled s t) := by
  unfold Unsettled FinishMissed RejoinMissed MoveMissed JoinReady; infer_instance

/-- `NoObsoleteHold` with the one exclusion: every task the core holds has a current reason the spec names, or the
settle's next pass would act on it. -/
def NoObsoleteHoldExcept (s : State) : Prop := ∀ t ∈ s.tasks, Held s t → HoldReason s t ∨ Unsettled s t

instance (s : State) : Decidable (NoObsoleteHoldExcept s) := by unfold NoObsoleteHoldExcept; infer_instance

theorem NoObsoleteHold.except {s : State} (h : NoObsoleteHold s) : NoObsoleteHoldExcept s :=
  fun t ht hh => Or.inl (h t ht hh)

/-! ## The loader's contract -/

/-- The loader's contract the guarantee reads, each part the record's or the plan's:

- `ids`: distinct task ids (`plan.FromBlocks`, `plan_tasks`' key; Workflow/README.md, "The input's contracts");
- `states`: a task is running, passed, verifying or done; the loader gives no other state (LEGION 22:45Z: no `held`,
  `held_for_children` or `awaiting_children` is left to give);
- `waits`: a running task waits for nothing, its agent, its join or its attestation;
- `backed`: a running task that waits for its agent has its held start, the core's own of the current generation at
  its place, not stale (a record wait row and its open `start` obligation are written and cleared together,
  `keepAgentWait`; README, "The input's contracts"). The record can hold a retro's legacy wait that the loader reads at
  place 0, at no step (`workflow/effects_starts.go:325-331`, `record/plan.go:814-819`, `corerun/workflowcore/
  line.go:76-90` on `3e5132c7`), so this part, like `waitsAtSteps`, holds after the boot event
  (`infra-6532/legacy-agent-waits`: `adopt_clears` clears such a wait, `adopt_backs` backs every other), not of the raw
  record;
- `joins`: a running task that waits for its join stands at a step of its line (the core asks a join only there:
  `rejoinAttester`, `joinCarried`);
- `stands`: a running task that waits for its attestation stands at a step of its line whose work stands
  (`WorkStandsDoc`: the core sets that wait only on a completed or approved row, `passAttested`, `returnAttested`);
- `attesting`: a task is passed, or waits for its attestation, only on a plan that attests (the core writes passed only
  there, `doneState`, and the attestation's wait only there, `passAttested` and `returnAttested`). The run's attests
  flag is written only at the run's first start (`record/run_retro.go:143-157`; the conflict update leaves it,
  `:144-147`), the core loads it from `run_retros.task_attestations` (`corerun/workflowcore/load.go:82`), and no plan
  version changes it, so a task the core made passed or left waiting for its attestation is loaded on a plan that
  attests;
- `merge`: at most one task merges, and no task needs it (`plan.Supported` refuses more than one sink and more than
  one merging task, `plan/validate.go:813-842`; the loader gives the merge to the one sink, `record.StoredPlan.
  MergingTask`, `corerun/workflowcore/line.go:24-46`);
- `episodes`: every held start is the core's own: its episode is the `await_agent` effect that opened it, never 0.
  This is S2's contract of the loader (`Workflow/README.md`, "The input's contracts": "Every wait for an agent the
  loader gives is the core's own: its `Episode` is the `await_agent` effect that opened it, never 0"), stated as the
  proofs of held starts read it (`C5Starts.HeldStartsKept`, `AwaitAgentRepeat`: "a core-owned wait (Episode above 0)").
  A held start the core opens takes the id of its `await_agent` effect, which the store keeps above 0
  (`Progress.IdsPositive`, which each event of a fact meets);
- `reserves`: a held start is of a step that reserves an agent (the core holds a start only where `agentBusyUnder`
  holds: a task with an id, a claim, neither the owner's step nor the merge);
- `apart`: a task that waits for its agent holds no running step (`pods.RunningColumn` lists a step only where its
  `step_wait` is empty; the core forgets a task's occupant before it holds its start);
- `lines`: a task's line has a step, fewer than `2 ^ 62` steps, and marks a step as implementing only where it is
  neither the acceptance, the retro nor the merge. With `ids` it is the rows' contract `Rows.Contract`
  (`Rows/Inputs.lean`), which the return pass's statements already take (`LackingRules.returnLacking_spec`): a task
  whose block names no step runs the project's default steps (`config/stage3.go:142-156`, `RunsByDefault`), and
  `default_steps` that names no step is refused (`config/stage3.go:409-411`); the adapter marks `Implements` only on a
  step place (`corerun/workflowcore/line.go`, `lineSteps`); and `2 ^ 62` is the proofs' own bound on a place as an
  `Int64` (Workflow/README.md, row 5). No event or write changes a task's line;
- `occupants`: the running agents come one per task in strictly ascending task order, and none where the record's
  running steps are not known (Workflow/README.md, "The input's contracts": the loader gives one `AgentOccupant` for
  each running step, `corerun/workflowcore/load.go:99-107`, ordered by `t.task`, and sets `runningAgentsKnown`);
- `completed`: a step row with a commit or a record has a completion time. Every writer of `phases.handoff_commit` and
  `handoff_record` on daemon-cutover `8ddf85a2` sets `completed_at` in the same write or carries all three: the core's
  report (`core/workflow/step.go:197-199`, saved by `corerun/workflowcore/save.go:145-149`), its entry reset, which
  clears all three (`core/workflow/review.go:555-564`), and the legacy handoff writes, whose one field list holds
  `completedAt` (`workflow/effects_handoffs.go:93-111`); the generation clear empties the commit and keeps the
  completion (`record/store_generation.go:400-402`), the other shape; the loader reads it as `rowAt` does
  (`corerun/workflowcore/load.go:447-456`, 698-703). Only a row written before migration `0026_phase_completed_at`
  and never written since could break it (`store/migrations/0026_phase_completed_at.up.sql:7-11`), which the deploy
  counts first (Main, 2026-12-18, `local/step-row-completion-check.md`);
- `sorted`: the rows come strictly in order of their key (task, place, role), the order `putRow` keeps. The loader sorts
  them so (`corerun/workflowcore/load.go:439-441`, `cmp.Or` over task, place and role, byte order on strings), and the
  record's key holds one row per role and step (`record/store_phases.go:46`, the `phases` key), so no two rows share a
  key;
- `waitsAtSteps`: a running task that waits for its agent stands at a step of its line. `backed` carries it (a held start
  that is not stale is wanted by the task's step at its place, `staleWait`), and the proofs lean on it there; it is named
  apart because it is no loader contract: like `backed`, it holds after the boot event (`adopt_clears`, `adopt_backs`,
  above), and every fact keeps it;
- `stopped`: a held task is stopped by its owner or by its lost role, and no other cause gives `TaskHeld` (LEGION's
  decision of 2026-12-18 15:01Z). The loader gives that state to the record's `TaskStopped` and to its `TaskHeld`
  whose reason is not `HoldForChildren` (`corerun/workflowcore/line.go`, `line.state` at `23c0f740`); of its three
  producers in the engine, the owner's stop (`workflow/plan_stop.go`, `taskStopped`) stays until agents (B) and the
  lost role's (`workflow/engine_phase_start.go`, `stopLostRole`, `keepLostStop`) until agents (A), while the third,
  the stop of a failed step with no implementation step to return to (`workflow/plan_stop.go:225`, `stopUnreturned`),
  is no rule: R7 (spec line 72) has that step run again itself, as one return, which the copy does (`returnPlace`,
  `Witnesses/NoFailedInputs.own_step_runs_again`), so its stop is deleted with this change
  (`Faults/StopUnreturned.lean`, `local/no-obsolete-hold-for-go.md`). -/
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
  stopped : ∀ t ∈ s.tasks, t.state = TaskHeld → t.stopCause = StopOwner ∨ t.stopCause = StopLostRole

instance (u : Task) : Decidable (Rows.ImplementsAtSteps u) := by unfold Rows.ImplementsAtSteps; infer_instance

/-- The runner's guard on an event: a hand-off (`AwaitAgent`) names a start the engine left owed, so its task stands
running at the start's place, waiting for nothing or for its agent (`Progress.handOffs`, `Fact.lean`;
`corerun/workflowcore/events.go:180-203`), and that place is no merge: the engine hands a start to the core only where
its agent is busy, and a merge reserves no agent (`agentBusyUnder`, `Step.lean:166-169`, is false at a merge). Every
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
meets `guard` in the state it is applied to; each event meets the runner's guard (`EventGuard`), is at a time of the
runner (above 0: a row's completion time 0 reads as not completed, doc.go:15-16) and mints ids above 0
(`Progress.IdsPositive`, the store's `check (id > 0)`); each write is one of the engine's (`Progress.EngineWrite`,
`Fact.lean`) and leaves the loader's contract. -/
def HoldActsOK (stepFn : State → Event → State × List Effect) (guard : State → Progress.Act → Prop) :
    State → List Progress.Act → Prop
  | _, [] => True
  | s, .event e :: acts => guard s (.event e) ∧ EventGuard s e ∧ e.«at» ≠ 0 ∧ Progress.IdsPositive (stepFn s e).2 ∧
      HoldActsOK stepFn guard (stepFn s e).1 acts
  | s, .write s' :: acts => guard s (.write s') ∧ (∃ Q R, Progress.EngineWrite s s' Q R) ∧ HoldContract s' ∧
      HoldActsOK stepFn guard s' acts

/-- The contract on the close of a fact for this guarantee, in the shape of `Progress.CloseOK`: the close's time is the
runner's, the `Settle` mints ids above 0, the engine's acts inside the close are `Progress.CloseAct`s meeting
`HoldActsOK`, and the `AgentAvailable` mints ids above 0. -/
def HoldCloseOK (stepFn : State → Event → State × List Effect) («at» : Core.Time) (mid : List Progress.Act)
    (s : State) : Prop :=
  «at» ≠ 0 ∧ Progress.IdsPositive (stepFn s (NewSettle «at»)).2 ∧
    HoldActsOK stepFn Progress.CloseAct (stepFn s (NewSettle «at»)).1 mid ∧
    Progress.IdsPositive (stepFn (Progress.runActs stepFn (stepFn s (NewSettle «at»)).1 mid)
      (NewAgentAvailable «at» (stepFn s (NewSettle «at»)).1.generation)).2

/-- A guarantee `Inv` over a step function: every fact as the runner applies it (`Progress.factOf`: its acts, then its
close, the `Settle`, the engine's acts inside it and the `AgentAvailable` of the generation), from every state that
meets the loader's contract, whose acts and close meet `HoldActsOK` and `HoldCloseOK`, leaves `Inv` and keeps the
contract. -/
def FactKeeps (Inv : State → Prop) (stepFn : State → Event → State × List Effect) : Prop :=
  ∀ (s : State) (acts : List Progress.Act) («at» : Core.Time) (mid : List Progress.Act), HoldContract s →
    HoldActsOK stepFn (fun _ _ => True) s acts → HoldCloseOK stepFn «at» mid (Progress.runActs stepFn s acts) →
      Inv (Progress.factOf stepFn s acts «at» mid) ∧ HoldContract (Progress.factOf stepFn s acts «at» mid)

/-- The guarantee: every fact leaves no obsolete hold. -/
abbrev FactKeepsNoObsoleteHold := FactKeeps NoObsoleteHold

/-- The guarantee with the one exclusion (LEGION 2026-12-18 01:41Z), which `fact_keeps_no_obsolete_hold` proves until
the settle repeats its pass. -/
abbrev FactKeepsNoObsoleteHoldExcept := FactKeeps NoObsoleteHoldExcept

theorem FactKeeps.mono {I J : State → Prop} {stepFn : State → Event → State × List Effect} (hij : ∀ s, I s → J s)
    (h : FactKeeps I stepFn) : FactKeeps J stepFn :=
  fun s acts a mid hs ha hc => ⟨hij _ (h s acts a mid hs ha hc).1, (h s acts a mid hs ha hc).2⟩

/-- The guarantee's first half over any loader's contract `C`: every fact from a state that meets `C` leaves `Inv`. A
planted loader contract (`Faults/HoldHeldState.lean`) is refuted in this form. -/
def FactKeepsUnder (C : State → Prop) (Inv : State → Prop) (stepFn : State → Event → State × List Effect) : Prop :=
  ∀ (s : State) (acts : List Progress.Act) («at» : Core.Time) (mid : List Progress.Act), C s →
    HoldActsOK stepFn (fun _ _ => True) s acts → HoldCloseOK stepFn «at» mid (Progress.runActs stepFn s acts) →
      Inv (Progress.factOf stepFn s acts «at» mid)

theorem FactKeeps.under {Inv : State → Prop} {stepFn : State → Event → State × List Effect}
    (h : FactKeeps Inv stepFn) : FactKeepsUnder HoldContract Inv stepFn :=
  fun s acts a mid hs ha hc => (h s acts a mid hs ha hc).1

/-- Each fact of a run meets `HoldActsOK` and `HoldCloseOK` from the state the facts before it left. -/
def RunOK (stepFn : State → Event → State × List Effect) :
    State → List (List Progress.Act × Core.Time × List Progress.Act) → Prop
  | _, [] => True
  | s, (acts, «at», mid) :: rest => HoldActsOK stepFn (fun _ _ => True) s acts ∧
      HoldCloseOK stepFn «at» mid (Progress.runActs stepFn s acts) ∧
      RunOK stepFn (Progress.factOf stepFn s acts «at» mid) rest

/-- A guarantee `Inv` over every run of facts (`Progress.runFacts`): from a state that meets the loader's contract,
through facts each meeting `RunOK`, every run ends with `Inv`. -/
def RunKeeps (Inv : State → Prop) (stepFn : State → Event → State × List Effect) : Prop :=
  ∀ (s : State) (fs : List (List Progress.Act × Core.Time × List Progress.Act)), HoldContract s → RunOK stepFn s fs →
    fs ≠ [] → Inv (Progress.runFacts stepFn s fs)

abbrev RunKeepsNoObsoleteHold := RunKeeps NoObsoleteHold
abbrev RunKeepsNoObsoleteHoldExcept := RunKeeps NoObsoleteHoldExcept

/-- The run form follows from the fact form. -/
theorem run_of_fact {Inv : State → Prop} {stepFn : State → Event → State × List Effect} (h : FactKeeps Inv stepFn) :
    RunKeeps Inv stepFn := by
  intro s fs hs hfs hne
  induction fs generalizing s with
  | nil => exact absurd rfl hne
  | cons p rest ih =>
    obtain ⟨acts, a, mid⟩ := p
    obtain ⟨ha, hc, hrest⟩ := hfs
    have h1 := h s acts a mid hs ha hc
    cases rest with
    | nil => exact h1.1
    | cons q rest' => exact ih (Progress.factOf stepFn s acts a mid) h1.2 hrest (by simp)

/-- info: 'Workflow.NoObsoleteHold.run_of_fact' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms run_of_fact

end Workflow.NoObsoleteHold

import Cores.ProgressLine.Workflow.ProgressClose
import Cores.ProgressLine.Workflow.ProofsReturn
import Cores.ProgressLine.Workflow.ProofsSettle
import Cores.ProgressLine.Workflow.C5
import Cores.ProgressLine.Workflow.GateRules
import Cores.ProgressLine.Workflow.Rows.EnterExact
import Cores.ProgressLine.Workflow.SettleFixpoint
import Cores.ProgressLine.Workflow.ProgressAttestPass
import Cores.ProgressLine.Workflow.ProgressSettle

namespace ProgressLine
open _root_.Workflow

/-!
# The close of a fact: its settle's last pass, and the state that pass reads (INFRA-6532)

`closeFact step s at mid post` is `Settle`, the engine's acts `mid`, `AgentAvailable` at the generation the settle
leaves, then the acts `post` after it (`Fact.closeFact`). The settle is
`returnLacking (joinCarried (releaseHeldRetro (endOverRuns (settleAttestations st) none)))` (`Step.lean:1030-1033`).
This file reads:

* `closeFact_eq`: the close as the last pass of the settle (`returnLacking`) of the state the passes before it leave,
  then the acts `mid`, then `agentAvailable` at the settled state's generation (`availOf_eq`), then the acts `post`;
* `settleInput_contract`: the state `returnLacking` reads keeps the rows' contract (`Rows.Contract`: distinct ids, steps
  of the type implementation at step places, bounded lines), the plan's attests and the tree's lingers of the input;
* `returnLacking_tasks`: what `returnLacking` leaves of each task: one it returns (`returnsLacking`) stands at its last
  implementation step, running, waiting for nothing or its agent, its count of returns raised, every other field kept
  (`Rows.returnInput_exact`); one it rejoins (`rejoinsUnread`) stands rejoined where its first attesting place is a
  step (`RejoinedBy`); every other task is as it was. It is `LackingRules.returnLacking_spec` with the exact form of
  the return.
-/

namespace Workflow
namespace Progress
namespace Close

open _root_.ProgressLine.Workflow.SettleFrame (frame_holdRetro frame_enter)

/-! ## The close, as the settle's last pass and the release of the agents -/

/-- The state the settle's last pass reads: the attestations settled, the runs over ended, the held retros released,
the carried joins made again. -/
def settleInput (s : State) («at» : Core.Time) : Stepping :=
  joinCarried (releaseHeldRetro (endOverRuns (settleAttestations { s, effects := [], «at» := «at» }) none))

/-- The state the settle leaves. -/
def settleOutput (s : State) («at» : Core.Time) : State := (returnLacking (settleInput s «at»)).s

theorem step_settle (s : State) («at» : Core.Time) : (step s (NewSettle «at»)).1 = settleOutput s «at» := by sorry

theorem step_agentAvailable (s : State) («at» : Core.Time) (g : Int64) :
    step s (NewAgentAvailable «at» g) = agentAvailable s «at» g none := by sorry

/-- **The close before its acts after the `AgentAvailable`** is the engine's acts `mid` on the state the settle leaves,
then the release of the agents (`agentAvailable`, no work point) at the generation of the state the settle leaves. -/
theorem availOf_eq (s : State) («at» : Core.Time) (mid : List Act) :
    availOf step s «at» mid =
      (agentAvailable (runActs step (settleOutput s «at») mid) «at» (settleOutput s «at»).generation none).1 := by sorry

/-- **The close** is the engine's acts `mid` on the state the settle leaves, the release of the agents
(`agentAvailable`, no work point) at the generation of the state the settle leaves, then the acts `post`. -/
theorem closeFact_eq (s : State) («at» : Core.Time) (mid post : List Act) :
    closeFact step s «at» mid post =
      runActs step
        (agentAvailable (runActs step (settleOutput s «at») mid) «at» (settleOutput s «at»).generation none).1 post := by sorry

/-! ## The state the last pass reads keeps the rows' contract -/

/-- The release of the held retros keeps every task's id. -/
theorem releaseHeldRetro_ids (st : Stepping) (hN : (st.s.tasks.map (·.id)).Nodup) :
    (releaseHeldRetro st).s.tasks.map (·.id) = st.s.tasks.map (·.id) := by sorry

/-- The carried joins keep every task's id. -/
theorem joinCarried_ids (st : Stepping) : (joinCarried st).s.tasks.map (·.id) = st.s.tasks.map (·.id) := by sorry

/-- The stepping the settle of the attestations leaves (`settleAttestations`): its pass (`settlePassDone`: the rerun of
the done attesters, then `settlePass`) repeated until a pass changes nothing, so a fixpoint of the rerun and of the
pass (`SettleFixpoint.settle_fixpoint_parts`, LEGION 2026-12-18 01:41Z and 15:08Z). -/
def settleFix (s : State) («at» : Core.Time) : Stepping := settleAttestations { s, effects := [], «at» := «at» }

/-- The settle of the attestations meets the contract of the event (`Ok`): the input's lines on each task, among them. -/
theorem ok_settleFix (s : State) («at» : Core.Time) : Ok s (NewSettle «at») s.applied (settleFix s «at») := by sorry

/-- The state the settle's last pass reads keeps the input's ids, a line of an input task on each task, the plan's
attests and the tree's lingers. -/
theorem settleInput_keeps (s : State) («at» : Core.Time) (hN : (s.tasks.map (·.id)).Nodup) :
    (settleInput s «at»).s.tasks.map (·.id) = s.tasks.map (·.id) ∧ C5Frames.LinesFrom s (settleInput s «at»).s.tasks ∧
      (settleInput s «at»).s.attests = s.attests ∧ (settleInput s «at»).s.lingers = s.lingers := by sorry

/-- The rows' contract, of a state whose tasks bear the input's ids and each a line of an input task. -/
theorem contract_of_lines {s x : State} (hc : Rows.Contract s) (hids : x.tasks.map (·.id) = s.tasks.map (·.id))
    (hlines : C5Frames.LinesFrom s x.tasks) : Rows.Contract x := by sorry

/-- The rows' contract of the state the settle's last pass reads, from the input's. -/
theorem settleInput_contract (s : State) («at» : Core.Time) (hc : Rows.Contract s) :
    Rows.Contract (settleInput s «at»).s := by sorry

/-- The rows' contract of the settle's fixpoint, from the input's. -/
theorem settleFix_contract (s : State) («at» : Core.Time) (hc : Rows.Contract s) : Rows.Contract (settleFix s «at»).s := by sorry

/-! ## The settle's last pass, task by task -/

/-- `Rows.Contract` reads each task's id and line alone. -/
theorem contract_congr {a b : State} (hc : Rows.Contract a) (hl : b.tasks.length = a.tasks.length)
    (h : ∀ j < a.tasks.length, (b.tasks.getD j default).id = (a.tasks.getD j default).id ∧
      (b.tasks.getD j default).line = (a.tasks.getD j default).line) :
    Rows.Contract b ∧ b.tasks.map (·.id) = a.tasks.map (·.id) := by sorry

theorem implements_of_returnsLacking {s : State} {t : Task} (h : returnsLacking s t = true) : implements t = true := by sorry

theorem not_implements_of_rejoinsUnread {s : State} {t : Task} (h : rejoinsUnread s t = true) :
    implements t = false := by sorry

/-- `Y` is `X` rejoined by the settle's last pass: where its first attesting place is on its line, back there, running,
waiting for the join of its next attempt (`Rejoined`); else as it was. -/
def RejoinedBy (X Y : Task) : Prop :=
  ((stepAt X (firstAttesting X)).2 = true → Y = SettleAttest.Rejoined X) ∧
    ((stepAt X (firstAttesting X)).2 = false → Y = X)

/-- `Y` is `X` returned by the settle's last pass: at its last implementation step, running, waiting for nothing or for
its agent, its count of returns raised; every other field kept. -/
def ReturnedBy (X Y : Task) : Prop :=
  ∃ w, (w = "" ∨ w = WaitAgent) ∧
    Y = { X with «at» := lastImplementation X, state := TaskRunning, wait := w, pass := X.pass + 1 }

/-- What a rejoin writes of the tasks: the task at `n` rejoined where it implements nothing and its first attesting
place is a step; else nothing. -/
theorem rejoinAttester_tasks (x : Stepping) (n : Nat) :
    (rejoinAttester x n).s.tasks =
      if implements (x.s.tasks.getD n default) = false ∧
          (stepAt (x.s.tasks.getD n default) (firstAttesting (x.s.tasks.getD n default))).2 = true
      then x.s.tasks.set n (SettleAttest.Rejoined (x.s.tasks.getD n default)) else x.s.tasks := by sorry

/-- The rejoin of the task at `n`, which implements nothing: only index `n` written (`RejoinedBy`). -/
theorem rejoinAttester_spec (x : Stepping) (n : Nat) (hn : n < x.s.tasks.length)
    (hi : implements (x.s.tasks.getD n default) = false) :
    (rejoinAttester x n).s.tasks.length = x.s.tasks.length ∧
    (∀ j, j ≠ n → (rejoinAttester x n).s.tasks.getD j default = x.s.tasks.getD j default) ∧
    RejoinedBy (x.s.tasks.getD n default) ((rejoinAttester x n).s.tasks.getD n default) := by sorry

/-- `markAgentWait` writes the held starts alone. -/
theorem rows_markAgentWait (q : Stepping) (n : Nat) (id : String) (why : FailedInput) :
    (markAgentWait q n id why).s.rows = q.s.rows := by sorry

/-- `returnInput`'s tail writes the rows of the input it enters alone. -/
theorem rowsOf_inputTail (st : Stepping) (id : String) (input : Task) (why : FailedInput) (carried : Handoff)
    (hidB : (st.s.tasks.getD (taskIndex st.s.tasks id).1 default).id = input.id)
    (hf : (taskIndex st.s.tasks id).2 = true) {x : String} (hx : input.id ≠ x) :
    SettleAttest.RowsOf x st (Rows.inputTail st id input why carried) := by sorry

/-- A return writes only the input's rows; leaving its old place writes no row. -/
theorem rowsOf_returnInput (st : Stepping) (id : String) (place : Int64) (why : FailedInput) (carried : Handoff)
    (hf : (taskIndex st.s.tasks id).2 = true) {x : String} (hx : id ≠ x) :
    SettleAttest.RowsOf x st (returnInput st id place why carried) := by sorry

/-- **The settle's last pass**, task by task: each task it returns stands returned (`ReturnedBy`), each it rejoins
stands rejoined (`RejoinedBy`), every other task is as it was; and the rows of each task it does not return stand. -/
theorem returnLacking_tasks (st : Stepping) (hc : Rows.Contract st.s) :
    let out := returnLacking st
    out.s.tasks.length = st.s.tasks.length ∧
    ∀ j < st.s.tasks.length,
      (returnsLacking st.s (st.s.tasks.getD j default) = true →
        ReturnedBy (st.s.tasks.getD j default) (out.s.tasks.getD j default)) ∧
      (rejoinsUnread st.s (st.s.tasks.getD j default) = true →
        RejoinedBy (st.s.tasks.getD j default) (out.s.tasks.getD j default)) ∧
      (returnsLacking st.s (st.s.tasks.getD j default) = false →
        rejoinsUnread st.s (st.s.tasks.getD j default) = false →
        out.s.tasks.getD j default = st.s.tasks.getD j default) ∧
      (returnsLacking st.s (st.s.tasks.getD j default) = false →
        SettleAttest.RowsOf (st.s.tasks.getD j default).id st out) := by sorry

/-! ## The settle of the attestations: a fixpoint of its rerun and of its pass -/

theorem settleFix_fixpoint (s : State) («at» : Core.Time) (hN : (s.tasks.map (·.id)).Nodup) :
    settlePass (settleFix s «at») = settleFix s «at» := by sorry

/-- The rerun of the done attesters, from the settle's fixpoint, takes no task (LEGION 2026-12-18 15:08Z). -/
theorem settleFix_rerun (s : State) («at» : Core.Time) (hN : (s.tasks.map (·.id)).Nodup) :
    rerunDone (settleFix s «at») = settleFix s «at» := by sorry

theorem settleFix_keeps (s : State) («at» : Core.Time) (hN : (s.tasks.map (·.id)).Nodup) :
    (settleFix s «at»).s.tasks.map (·.id) = s.tasks.map (·.id) ∧ (settleFix s «at»).s.attests = s.attests ∧
      (settleFix s «at»).s.lingers = s.lingers := by sorry

/-- **What the settle's fixpoint leaves of each task of its result** `Z`: a passed task whose attestation is complete
would be made done, a task the rule rejoins (its first attesting place a step) would be rejoined, a task the rule
moves on would move, unless its merge's gate is read and shut, and a task waiting at a review whose approval is not of
its pull request's head would enter that review again (`PullHeadRules.stale_review_leaves_wait`); the next pass changes
nothing (`hfix`), so none of these holds but the shut gate. The gate is read on `Z` itself: the pass moves no task
(`moves_lower_waits`), so the state it reads at the task is `Z` with some tasks rejoined, where a gate is open only if
it is open on `Z` (`RejoinMono.gateOpen_rej`). -/
theorem fix_rule (Z : Stepping) (hN : (Z.s.tasks.map (·.id)).Nodup) (hc : Rows.Contract Z.s) (ha : Z.s.attests = true)
    (hl : Z.s.lingers = false) (hfix : settlePass Z = Z) (j : Nat) (hj : j < Z.s.tasks.length) :
    ((Z.s.tasks.getD j default).state = TaskPassed →
        ¬ SettleAttest.AttestationComplete Z.s (Z.s.tasks.getD j default)) ∧
      ((SettleAttest.RejoinsIdle Z.s (Z.s.tasks.getD j default) ∨
          SettleAttest.RejoinsWaiting Z.s (Z.s.tasks.getD j default)) →
        (stepAt (Z.s.tasks.getD j default) (firstAttesting (Z.s.tasks.getD j default))).2 = false) ∧
      (SettleAttest.MovesOn Z.s (Z.s.tasks.getD j default) →
        SettleAttest.GateRead (Z.s.tasks.getD j default) ∧
          ¬ SettleAttest.GateOpen Z.s (Z.s.tasks.getD j default)) ∧
      ¬ SettleAttest.ReentersReview Z.s (Z.s.tasks.getD j default) := by sorry

/-- `returnLacking` only adds effects. -/
theorem returnLacking_grows (st : Stepping) : ProgressEntry.Grows st (returnLacking st) := by sorry

theorem step_settle_effects (s : State) («at» : Core.Time) :
    (step s (NewSettle «at»)).2 = (returnLacking (settleInput s «at»)).effects := by sorry

/-- **The release moves nothing in the close's settle**: from an input that keeps the invariant, the settle of the
attestations (`ProgressReport.settleAttestations_keeps`) and the run end keep it, unless the counter wrapped; the
settle mints ids above 0 (`CloseOK`), so it did not, and no task is held for its children. -/
theorem release_none (s : State) («at» : Core.Time) (hs : Inv s) (hid : IdsPositive (step s (NewSettle «at»)).2) :
    releaseHeldRetro (endOverRuns (settleFix s «at») none) = endOverRuns (settleFix s «at») none := by sorry

/-- **The state the settle's last pass reads, from the settle's fixpoint**: the run end and the release keep every
task (`release_none`), and the join of the carried joins writes only a task's `joinUnqueued` (`joinedTask`); the rows,
the evidence, the plan's attests, the tree's lingers and whether the issue is out of the workflow are the fixpoint's. -/
theorem settleInput_fix (s : State) («at» : Core.Time) (hs : Inv s) (hid : IdsPositive (step s (NewSettle «at»)).2) :
    (settleInput s «at»).s.tasks = (settleFix s «at»).s.tasks.map SettleKeeps.joinedTask ∧
      (settleInput s «at»).s.rows = (settleFix s «at»).s.rows ∧
      (settleInput s «at»).s.evidence = (settleFix s «at»).s.evidence ∧
      (settleInput s «at»).s.attests = (settleFix s «at»).s.attests ∧
      (settleInput s «at»).s.lingers = (settleFix s «at»).s.lingers ∧
      (settleInput s «at»).s.outOfWorkflow = (settleFix s «at»).s.outOfWorkflow := by sorry

/-- A task the carried joins wrote is the fixpoint's of the same view, running and waiting for its join. -/
theorem joinedTask_cases (t : Task) :
    SettleKeeps.joinedTask t = t ∨
      (SettleKeeps.joinedTask t = { t with joinUnqueued := false } ∧ t.state = TaskRunning ∧ t.wait = WaitJoin) := by sorry

end Close
end Progress
end Workflow

end ProgressLine

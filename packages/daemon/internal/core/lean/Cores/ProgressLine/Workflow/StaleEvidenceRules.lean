import Cores.ProgressLine.Workflow.SettleAttest
import Cores.ProgressLine.Workflow.SettleFixpoint

namespace ProgressLine
open _root_.Workflow

/-!
# Stale attestation evidence reruns the attester (INFRA-6532, #10082)

LEGION's decision of 2026-12-18 07:39Z (INFRA-3570), model first, which replaced its 06:36Z rule on ProgressProof's
route to a two-task stall (`Faults/StaleEvidenceStalls.lean` ports it): the settle rejoins an attester whose own
evidence for any input it reads, on main or not, is not a current pass at that input's current passed head, or is stale
(missing, or of another source head), so its attesting step runs again: the stale-evidence rerun R13 allows, not a new
step. Coverage (`attesterCovered`, `taskAttested`) is as it was: a task is done only when each step that attests it gave
it a current pass (R7). For an input on main, R7 closes the loop: a failure whose named tasks are all on main is refused
and the step passes ("the failure is main's"), so the rerun ends in a pass of that input.

The copy reads the rule as one predicate, `ownEvidenceStale`, in the two rejoins of the settle's pass (`settlePass`)
and in the rerun of the done attesters (`rerunDone`, LEGION 08:34Z), which runs first in each pass (15:08Z (b)) under
guard (a); the settle repeats the pass until a pass changes nothing (`settleAttestations`, LEGION 01:41Z).

- `ownEvidenceStale_iff`: the predicate is the rule's words (`HoldsStaleEvidence`).
- `pass_rejoins_stale`: one `settlePass` rejoins an attester that implements nothing, whose own work is not on main,
  whose join is ready, that passed or waits for its attestation where its work stands, and that holds stale own evidence
  for an input it reads, its join asked. `rerun_rejoins_done`: one rerun rejoins each done attester it takes.
- `settle_rejoins_stale` (i): the whole settle asks the join of every such attester of its input whose join is ready on
  the state the first pass's rerun leaves, and of every done one the rerun takes. `settle_waits_on_rerun_need` is the
  case the readiness leaves out: ready on the input but not after the rerun, where a need of the attester is a done
  tester the same pass reruns; the settle leaves that need running and waiting for its join and the attester waiting on
  it. Together they are the earlier statement (readiness on the input) on its domain plus LEGION's (b).
- `settle_leaves_no_stale` (i): the settle's result holds no passed or waiting such attester with stale evidence (it
  reads `SettleFixpoint.settle_fixpoint_parts`); `settle_leaves_no_stale_done`: nor a done one, under guard (a).
- `stale_once` (ii), the half that is about the predicate: a current pass of an input at its current passed head is no
  stale row, and stays none while that row and that head stand. The route shows the other half on the copy: the
  rerun's pass is a current pass, and no second rerun follows (`Faults/StaleEvidenceStalls.lean`, `route_open` and
  `route_finished`).
-/

namespace Workflow

namespace StaleEvidence

open SettleAttest SettleFrame DoneOnly SettleRepeat SettleFixpoint RejoinMono SettleWaits

/-! ## The rule's words -/

/-- `t`'s own evidence for the input `id` at the place `p` is missing, of another source head than `id`'s current
passed head, or not a pass. -/
def StaleRow (s : State) (t : Task) (p : Int64) (id : String) : Prop :=
  (evidenceOf s.evidence id t.id p).2 = false ∨
    (evidenceOf s.evidence id t.id p).1.sourceHead ≠ (taskOf s.tasks id).1.passedHead ∨
    (evidenceOf s.evidence id t.id p).1.verdict ≠ VerdictPass

/-- At an attesting place of `t`'s line, `t`'s own evidence for an input its step there reads is stale. -/
def HoldsStaleEvidence (s : State) (t : Task) : Prop :=
  ∃ k < t.line.length, isStepPlace t (Int64.ofNat (k + 1)) = true ∧
    ∃ id ∈ attestedInputs s t (Int64.ofNat (k + 1)), StaleRow s t (Int64.ofNat (k + 1)) id

/-- `t`'s own evidence for `id` at `p` is a pass at `id`'s current passed head. -/
def CurrentPass (s : State) (t : Task) (p : Int64) (id : String) : Prop :=
  (evidenceOf s.evidence id t.id p).2 = true ∧
    (evidenceOf s.evidence id t.id p).1.sourceHead = (taskOf s.tasks id).1.passedHead ∧
    (evidenceOf s.evidence id t.id p).1.verdict = VerdictPass

theorem staleAt_iff (s : State) (t : Task) (p : Int64) (id : String) :
    ownEvidenceStaleAt s t p id = true ↔ StaleRow s t p id := by sorry

/-- The copy's predicate is the rule's words. -/
theorem ownEvidenceStale_iff (s : State) (t : Task) : ownEvidenceStale s t = true ↔ HoldsStaleEvidence s t := by sorry

/-! ## (i) -/

/-- One pass of the settle rejoins every attester that implements nothing, whose own work is not on main, whose join is
ready, that passed past its first step (a task before it waits for the engine's start, LEGION's decision with CHECK,
2026-12-18 15:28Z) or waits for its attestation where its work stands (`WaitsSettled`), and that holds stale own
evidence for an input it reads (`HoldsStaleEvidence`), at its first attesting place, its join asked (`AsksJoin`). -/
theorem pass_rejoins_stale (st : Stepping) (hN : (st.s.tasks.map (·.id)).Nodup) (ha : st.s.attests = true)
    (hlin : st.s.lingers = false) :
    ∃ m, (settlePass st).effects = st.effects ++ m ∧ ∀ j, j < st.s.tasks.length →
      implements (st.s.tasks.getD j default) = false → onMain (st.s.tasks.getD j default) = false →
      JoinReady st.s (st.s.tasks.getD j default) →
      ((st.s.tasks.getD j default).state = TaskPassed ∧ (st.s.tasks.getD j default).«at» ≠ 0 ∨
        WaitsSettled st.s (st.s.tasks.getD j default)) →
      HoldsStaleEvidence st.s (st.s.tasks.getD j default) →
      (stepAt (st.s.tasks.getD j default) (firstAttesting (st.s.tasks.getD j default))).2 = true →
      (settlePass st).s.tasks.getD j default = Rejoined (st.s.tasks.getD j default) ∧
        AsksJoin (st.s.tasks.getD j default) m := by sorry

/-- The rerun of the done attesters rejoins every done attester `rerunsDone` takes (LEGION 2026-12-18 08:34Z, under
guard (a) of 15:08Z), at its first attesting place, its join asked. -/
theorem rerun_rejoins_done (st : Stepping) (hN : (st.s.tasks.map (·.id)).Nodup) (ha : st.s.attests = true)
    (hlin : st.s.lingers = false) :
    ∃ m, (rerunDone st).effects = st.effects ++ m ∧ ∀ j, j < st.s.tasks.length →
      rerunsDone st.s (st.s.tasks.getD j default) = true →
      (rerunDone st).s.tasks.getD j default = Rejoined (st.s.tasks.getD j default) ∧
        AsksJoin (st.s.tasks.getD j default) m := by sorry

/-- A rejoined task is neither passed nor waiting for its attestation where its work stands. -/
theorem rejoined_not_settled {s : State} {T : Task} (h : T = Rejoined T)
    (hs : T.state = TaskPassed ∨ WaitsSettled s T) : False := by sorry

/-- The passes only add effects. -/
theorem passes_effects : ∀ (k : Nat) (x : Stepping), (x.s.tasks.map (·.id)).Nodup →
    ∃ m, (passes k x).effects = x.effects ++ m
  := by sorry

/-- The rows a rejoin reads are the rerun's input's. -/
theorem rerun_rows (st : Stepping) : (rerunDone st).s.rows = st.s.rows := by sorry

/-- The join a pass of the settle asks of a task of its input it rejoins: the settle's effects hold it. -/
theorem settle_asks_of_pass (st : Stepping) (hN : (st.s.tasks.map (·.id)).Nodup) (T : Task) (j : Nat)
    (hT : st.s.tasks.getD j default = T)
    (hp : (settlePassDone st).s.tasks.getD j default ≠ T)
    (hm : ∃ m, (settlePassDone st).effects = st.effects ++ m ∧ AsksJoin T m) :
    ∃ m, (settleAttestations st).effects = st.effects ++ m ∧ AsksJoin T m := by sorry

/-- **(i)** The whole settle of the attestations asks the join of every attester of its input that implements nothing,
whose own work is not on main, that holds stale own evidence for an input it reads, and whose first attesting place is
on its line, where either
- it passed past its first step (LEGION's decision with CHECK, 2026-12-18 15:28Z: a task before its first step waits
  for the engine's start) or waits for its attestation where its work stands, and its join is ready on the state the
  first pass's rerun leaves (the pass's `settlePass` reads that state, LEGION 2026-12-18 15:08Z (b)); or
- it is done, its join is ready, its issue is in the workflow and no task of it verifies (the rerun of the done
  attesters, LEGION 08:34Z and 15:08Z (a)), whether or not its own work is on main (LEGION 20:55Z, (a)).
Where the join of a passed or waiting attester was ready on the settle's input but is not after the rerun,
`settle_waits_on_rerun_need` states what the settle does instead. -/
theorem settle_rejoins_stale (st : Stepping) (hN : (st.s.tasks.map (·.id)).Nodup) (ha : st.s.attests = true)
    (hlin : st.s.lingers = false) :
    ∀ j, j < st.s.tasks.length →
      implements (st.s.tasks.getD j default) = false →
      HoldsStaleEvidence st.s (st.s.tasks.getD j default) →
      (stepAt (st.s.tasks.getD j default) (firstAttesting (st.s.tasks.getD j default))).2 = true →
      ((onMain (st.s.tasks.getD j default) = false ∧ JoinReady (rerunDone st).s (st.s.tasks.getD j default) ∧
          ((st.s.tasks.getD j default).state = TaskPassed ∧ (st.s.tasks.getD j default).«at» ≠ 0 ∨
            WaitsSettled st.s (st.s.tasks.getD j default))) ∨
        ((st.s.tasks.getD j default).state = TaskDone ∧ JoinReady st.s (st.s.tasks.getD j default) ∧
          st.s.outOfWorkflow = false ∧ ∀ u ∈ st.s.tasks, u.state ≠ TaskVerifying)) →
      ∃ m, (settleAttestations st).effects = st.effects ++ m ∧ AsksJoin (st.s.tasks.getD j default) m := by sorry

/-! ## The case the rerun excludes: a need of the attester reruns -/

theorem joinInputs_congr {a b : List Task} (h : RejoinLe a b) (t : Task)
    (hids : ∀ id ∈ t.needs ++ implementationInputs a t, taskOf b id = taskOf a id) : joinInputs b t = joinInputs a t := by sorry

/-- **The companion of `settle_rejoins_stale`**: the case it leaves out. A task of the settle's input (an attester
that implements nothing and is not on main, passed or waiting for its attestation, holding stale own evidence, as
`settle_rejoins_stale` reads it; or any other, as `OnMainRejoin.rejoin_waits_on_rerun_need` reads a task on main whose
join went stale), whose join is ready on the input but not after the first pass's rerun: some need of it is a done
tester that the same pass reruns (LEGION 2026-12-18 15:08Z (b)), and the settle's result holds that need running and
waiting for its join (a next move); the task's join is not ready there, so the settle leaves it waiting on that need.
Once the need passes again and the task's join is ready after the rerun, `settle_rejoins_stale` asks its join while its
evidence is stale. With `settle_rejoins_stale` this is the old statement on its old domain plus LEGION's (b);
`Faults/RerunNeed.lean` runs the case. The task's state is no hypothesis: the proof reads only its join. -/
theorem settle_waits_on_rerun_need (st : Stepping) (hN : (st.s.tasks.map (·.id)).Nodup) (ha : st.s.attests = true)
    (hlin : st.s.lingers = false) (j : Nat) (_hj : j < st.s.tasks.length)
    (hr : JoinReady st.s (st.s.tasks.getD j default))
    (hnr : ¬ JoinReady (rerunDone st).s (st.s.tasks.getD j default)) :
    ∃ n, n < st.s.tasks.length ∧
      (st.s.tasks.getD n default).id ∈ (st.s.tasks.getD j default).needs ++
        implementationInputs st.s.tasks (st.s.tasks.getD j default) ∧
      rerunsDone st.s (st.s.tasks.getD n default) = true ∧
      (settleAttestations st).s.tasks.getD n default = Rejoined (st.s.tasks.getD n default) ∧
      (Rejoined (st.s.tasks.getD n default)).state = TaskRunning ∧
      (Rejoined (st.s.tasks.getD n default)).wait = WaitJoin ∧
      ¬ JoinReady (settleAttestations st).s (st.s.tasks.getD j default) := by sorry

/-- **(i)** After the settle of the attestations no attester that implements nothing, whose own work is not on main,
whose join is ready, and that passed past its first step or waits for its attestation where its work stands holds
stale own evidence for an input it reads: the settle's result is a fixpoint of its pass (`settle_fixpoint_parts`), and
the pass would rejoin it. -/
theorem settle_leaves_no_stale (st : Stepping) (hN : (st.s.tasks.map (·.id)).Nodup) (ha : st.s.attests = true)
    (hlin : st.s.lingers = false) (j : Nat) (hj : j < (settleAttestations st).s.tasks.length)
    (hi : implements ((settleAttestations st).s.tasks.getD j default) = false)
    (hmn : onMain ((settleAttestations st).s.tasks.getD j default) = false)
    (hjr : JoinReady (settleAttestations st).s ((settleAttestations st).s.tasks.getD j default))
    (hs : ((settleAttestations st).s.tasks.getD j default).state = TaskPassed ∧
        ((settleAttestations st).s.tasks.getD j default).«at» ≠ 0 ∨
      WaitsSettled (settleAttestations st).s ((settleAttestations st).s.tasks.getD j default))
    (hok : (stepAt ((settleAttestations st).s.tasks.getD j default)
      (firstAttesting ((settleAttestations st).s.tasks.getD j default))).2 = true) :
    ¬ HoldsStaleEvidence (settleAttestations st).s ((settleAttestations st).s.tasks.getD j default) := by sorry

/-- **(i), done attesters**: after the settle no done attester that implements nothing, whose join is ready and whose
first attesting place is on its line holds stale own evidence while its issue is in the workflow and no task of it
verifies, whether or not its own work is on main (LEGION 20:55Z, (a)): the settle's result is a fixpoint of the rerun
(`settle_fixpoint_parts`), which would take it. -/
theorem settle_leaves_no_stale_done (st : Stepping) (hN : (st.s.tasks.map (·.id)).Nodup) (ha : st.s.attests = true)
    (hlin : st.s.lingers = false) (j : Nat) (hj : j < (settleAttestations st).s.tasks.length)
    (hd : ((settleAttestations st).s.tasks.getD j default).state = TaskDone)
    (hi : implements ((settleAttestations st).s.tasks.getD j default) = false)
    (hjr : JoinReady (settleAttestations st).s ((settleAttestations st).s.tasks.getD j default))
    (hok : (stepAt ((settleAttestations st).s.tasks.getD j default)
      (firstAttesting ((settleAttestations st).s.tasks.getD j default))).2 = true)
    (ho : (settleAttestations st).s.outOfWorkflow = false)
    (hv : ∀ u ∈ (settleAttestations st).s.tasks, u.state ≠ TaskVerifying) :
    ¬ HoldsStaleEvidence (settleAttestations st).s ((settleAttestations st).s.tasks.getD j default) := by sorry

/-! ## (ii), the half about the predicate -/

/-- **(ii)** A current pass of an input at its current passed head is no stale row, in every state that keeps that row
and that head: the predicate turns true there again only through a new passed head of the input or a new row of the
attester, so the rerun the settle asks for it happens once per input per passed head. -/
theorem stale_once {s : State} {t : Task} {p : Int64} {id : String} (h : CurrentPass s t p id) :
    ∀ s' : State, evidenceOf s'.evidence id t.id p = evidenceOf s.evidence id t.id p →
      (taskOf s'.tasks id).1.passedHead = (taskOf s.tasks id).1.passedHead →
      ownEvidenceStaleAt s' t p id = false := by sorry

/-! ## (b): the gate of a task off main a pass reads never opens on a tester the same pass reruns -/

theorem ids_ne {l : List Task} (hN : (l.map (·.id)).Nodup) {j k : Nat} (hj : j < l.length) (hk : k < l.length)
    (hjk : j ≠ k) : (l.getD k default).id ≠ (l.getD j default).id := by sorry

theorem inputDone_rejoined (t : Task) : inputDone (Rejoined t) = false := by sorry

theorem onMain_doneOrSame {x y : Task} (h : DoneOrSame x y) : onMain y = onMain x := by sorry

/-- **LEGION's (b), 2026-12-18 15:08Z.** In a pass of the settle, the gate of a merge (`GateOpensAt`, read on the stepping
the pass's loop holds when it reaches the merge) never opens while another task is one the pass's rerun takes: the
rerun runs first (`settlePassDone`), the task it takes runs and waits for its join through the pass (`joins_settleAt`),
and the gate needs every other task done or standing on main (Go's gate, which LEGION's ruling (B) of 2026-12-19
21:37:45Z keeps). Under the exception of 2026-12-18 15:49Z, which ruling (B) superseded, a task on main passed its gate
whatever the other tasks, and this statement read the gate of a task off main alone. -/
theorem gate_shut_on_rerun (st : Stepping) (hN : (st.s.tasks.map (·.id)).Nodup) (ha : st.s.attests = true)
    (hlin : st.s.lingers = false) (j k : Nat) (hj : j < st.s.tasks.length) (hk : k < st.s.tasks.length)
    (hjk : j ≠ k) (hr : rerunsDone st.s (st.s.tasks.getD k default) = true) :
    ¬ GateOpensAt (settleAt (rerunDone st) j) j := by sorry

/-! ## The statement before the first-start rule joined it -/

/-- `pass_rejoins_stale` as it read before the merge with LEGION's decision with CHECK of 2026-12-18 15:28Z (a task
before its first step waits for the engine's start): a passed attester at any place. -/
def PassRejoinsStaleAnyPlace : Prop :=
  ∀ st : Stepping, (st.s.tasks.map (·.id)).Nodup → st.s.attests = true → st.s.lingers = false →
    ∀ j, j < st.s.tasks.length →
      implements (st.s.tasks.getD j default) = false → onMain (st.s.tasks.getD j default) = false →
      JoinReady st.s (st.s.tasks.getD j default) →
      ((st.s.tasks.getD j default).state = TaskPassed ∨ WaitsSettled st.s (st.s.tasks.getD j default)) →
      HoldsStaleEvidence st.s (st.s.tasks.getD j default) →
      (stepAt (st.s.tasks.getD j default) (firstAttesting (st.s.tasks.getD j default))).2 = true →
      (settlePass st).s.tasks.getD j default = Rejoined (st.s.tasks.getD j default)

def firstStartImpl : LineStep :=
  { (default : LineStep) with phase := Implementing, role := Implementer, claim := "i", implements := true }
def firstStartTest : LineStep :=
  { (default : LineStep) with phase := Testing, role := Tester, claim := "t", attests := true }

/-- `a` implements, passed at `h1`; its tester `t`, passed at place `at`, its join current at `h1`, holds a pass of `a`
at `h0` (stale). -/
def firstStartCase (at' : Int64) : Stepping :=
  { s := { (default : State) with
      attests := true, runningAgentsKnown := true,
      tasks := [
        { (default : Task) with
          id := "a", line := [firstStartImpl], «at» := 1, state := TaskPassed, passedHead := "h1", joinedHead := "h1" },
        { (default : Task) with
          id := "t", line := [firstStartTest], «at» := at', state := TaskPassed, needs := ["a"], passedHead := "ht",
          joinedHead := "ht", joinedInputs := [{ key := "a", head := "h1" }] }],
      evidence := [{ (default : Attestation) with
        task := "a", attester := "t", position := 1, sourceHead := "h0", readHead := "ht", verdict := VerdictPass }] },
    effects := [], «at» := 300 }

/-- **The old statement is false on the combined copy.** At `firstStartCase 0`, `t` passed before its first step holds
stale evidence, its join ready and current, implementing nothing, off main; the pass leaves it, as LEGION's first-start
rule says. The control: at place 1 the pass rejoins it. -/
theorem first_start_counterexample :
    ¬ PassRejoinsStaleAnyPlace ∧
      (settlePass (firstStartCase 1)).s.tasks.getD 1 default =
        Rejoined ((firstStartCase 1).s.tasks.getD 1 default) := by sorry

end StaleEvidence

end Workflow

end ProgressLine

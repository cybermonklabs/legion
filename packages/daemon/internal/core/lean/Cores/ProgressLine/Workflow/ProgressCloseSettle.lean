import Cores.ProgressLine.Workflow.ProgressCloseRead
import Cores.ProgressLine.Workflow.AttestHeadScope
import Cores.ProgressLine.Workflow.ProgressKept

namespace ProgressLine
open _root_.Workflow

/-!
# What the close leaves of the attesting tasks (INFRA-6532)

`attestSettled_of_rel`: where the close's result `S` keeps the invariant, records a read head with every pass in its
evidence (`PassReadHead`, a part of `Kept`), holds none of the excluded configurations (`Excluded`), stands to the
state `A` the settle's last pass read as the close leaves it (`CloseRel`: each task as `A` had it, or moved from a
running or passed task to a state that is neither passed nor waiting for its attestation, its view kept; an attesting
task of `S` not returned by the last pass, and not rejoined where a rejoin moves it), and stands to the settle's
fixpoint `Z` as `FixRel` says (each task as `Z` had it or moved, the evidence and the attesting tasks' rows kept, and
neither the rerun of the done attesters nor the next pass of `Z` changes anything), every open attesting task of `S`
has its read due or waits for a task as `AttestSettled` asks.

The proof reads each open attesting task `t`:

* a need that is not finished, or an input that has not passed at a head and is not finished, is a `WaitsFor` edge
  down the plan (`DownEdge`); a finished input with no head is `HeadsRecorded`'s finding. So the needs are done and the
  join is ready, and on `A` and on `Z` the join, its currency and the attestation heads read as on `S`.
* its own attestation covers its inputs: else an input fails the check on its own evidence. A current pass with no
  read head is no such failure (`PassReadHead`, `not_noReadHead`). Where the attester implements, the failure is a
  finding (`OwnAttestationStale`, `FailedAtHead`); where it implements nothing and is not on main, the fixpoint's pass
  would rejoin it (`uncovered_input`, `fix_rule`); where it is on main, it waits at a step (an open task on main has not
  passed), whose work stands (`WorkNotStanding`), so the fixpoint's pass would move it on, its gate open on main.
* every attester its attestation reaches covers: else that attester is open and waits as `AttestSettled` asks, or is
  finished and `t` waits for an input of its own that has not passed (`WaitsFor.throughFinished`), or is finished with
  every input passed: a done one the rerun takes would be rerun from the fixpoint (`rerun_back`), a passed one the
  settle's rejoin takes would be rejoined (`rejoin_back`), and any other is `FinishedAttesterUncovered`; so the
  attestation is complete on `Z` (`covered_back`, `reach_back`).
* passed: the last pass did not return or rejoin it, so its own head's read stands (or its read is due on `S`), its
  pull request did not move after the pass, and, where it implements, the read lacks no input. Then each finish
  condition holds on `Z`, or the task is a passed merge task, which `Kept` excludes (`PassedNoMerge`,
  `no_passed_merge`), and the fixpoint's pass would make it done. A
  task that neither implements nor merges passes the attestation-head fence (`AttestHeadScope.fence_scope`, LEGION
  2026-12-18 08:34Z), so the fixpoint's finish makes it done (`AttestHeadScope.tester_finishes`).
* waiting at a step that does not merge: its work does not stand where it implements or is on main
  (`WorkNotStanding`), it waits for an input that has not passed, or the fixpoint's pass would rejoin it, enter its
  review again or move it on.
* waiting at the merge's gate: another open task is a gate edge; else, on main its gate is open; off main, its read is
  due, or the last pass returns or rejoins it (a read that lacks an attestation head its gate needs, of a task that
  implements nothing, is rejoined: `gateReadLacksHead`, LEGION 2026-12-18 19:40Z), or its gate is open on `Z`, which
  the fixpoint's pass would read (`fix_rule`).
-/

namespace Workflow
namespace Progress
namespace Close

/-! ## What the close leaves of a task -/

/-- What the close leaves of a task after its settle's last pass read it: the task as it was, or, where it ran or
passed, the task of the same view moved to a state that is neither passed nor waiting for its attestation (returned,
rejoined, released from its wait for its agent), or verifying where it merges (its merge taken). -/
def CloseMoved (x y : Task) : Prop :=
  y = x ∨ (SameView x y ∧ (x.state = TaskRunning ∨ x.state = TaskPassed) ∧
    ((y.state = TaskRunning ∧ y.wait ≠ WaitAttestation) ∨ y.state = TaskAwaitingChildren ∨
      (y.state = TaskVerifying ∧ merges y = true)))

/-- The close's result `S` read against the state `A` its settle's last pass read. -/
structure CloseRel (A S : State) : Prop where
  length : S.tasks.length = A.tasks.length
  moved : ∀ j, CloseMoved (A.tasks.getD j default) (S.tasks.getD j default)
  attesting : ∀ j, Attesting (S.tasks.getD j default) →
    returnsLacking A (A.tasks.getD j default) = false ∧
    (rejoinsUnread A (A.tasks.getD j default) = true →
      (stepAt (A.tasks.getD j default) (firstAttesting (A.tasks.getD j default))).2 = false)
  evidence : S.evidence = A.evidence
  attests : S.attests = A.attests
  lingers : S.lingers = A.lingers
  outOfWorkflow : S.outOfWorkflow = A.outOfWorkflow
  runs : ∀ id p, (latestRunAt A.runs id p).2 = true → (latestRunAt S.runs id p).2 = true

theorem CloseMoved.view {x y : Task} (h : CloseMoved x y) : SameView x y := by sorry

theorem CloseRel.views {A S : State} (h : CloseRel A S) : ViewsAgree A.tasks S.tasks := by sorry

theorem passed_ne_running : TaskPassed ≠ TaskRunning := by sorry

theorem passed_ne_awaiting : TaskPassed ≠ TaskAwaitingChildren := by sorry

theorem passed_ne_verifying : TaskPassed ≠ TaskVerifying := by sorry

theorem running_ne_awaiting : TaskRunning ≠ TaskAwaitingChildren := by sorry

theorem running_ne_verifying : TaskRunning ≠ TaskVerifying := by sorry

theorem closeMoved_attesting {x y : Task} (h : CloseMoved x y) (ha : Attesting y) : y = x := by sorry

theorem closeMoved_passed {x y : Task} (h : CloseMoved x y) (hp : stepsPassed y = true) : y = x ∨ merges y = true := by sorry

/-- A done task the close leaves is the one it read: the close moves no task to done. -/
theorem closeMoved_done {x y : Task} (h : CloseMoved x y) (hd : y.state = TaskDone) : y = x := by sorry

/-- A verifying task the close read it leaves as it was: the close moves only a running or passed task. -/
theorem closeMoved_verifying {x y : Task} (h : CloseMoved x y) (hv : x.state = TaskVerifying) : y = x := by sorry

/-! ## Small readings -/

theorem stepsPassed_of_finished {u : Task} (h : Finished u = true) : stepsPassed u = true := by sorry

theorem onMain_false_of_open {t : Task} (hF : Finished t = false) (hp : stepsPassed t = true) :
    onMain t = false := by sorry

theorem stepsPassed_of_passed {t : Task} (h : t.state = TaskPassed) : stepsPassed t = true := by sorry

theorem taskOf_mem {tasks : List Task} (hN : (tasks.map (·.id)).Nodup) {u : Task} (hu : u ∈ tasks) :
    taskOf tasks u.id = (u, true) := by sorry

/-- A need of a task of the state, and an implementation input, does not merge. -/
theorem input_not_merges {s : State} (hI : Inv s) {t u : Task} (ht : t ∈ s.tasks) (hu : u ∈ s.tasks)
    (h : u.id ∈ t.needs ++ implementationInputs s.tasks t) : merges u = false := by sorry

/-- The id of an implementation input names a task of the state that implements. -/
theorem implInput_task {s : State} (hI : Inv s) {t : Task} {id : String} (h : id ∈ implementationInputs s.tasks t) :
    ∃ u ∈ s.tasks, u.id = id ∧ implements u = true := by sorry

theorem phase_merging_merges {t : Task} (h : phaseAt t = Merging) : merges t = true := by sorry

/-- `firstAttesting`'s loop. -/
def firstAttestingStep (step : LineStep) (r : Option Int64 × Int64) : Id (ForInStep (Option Int64 × Int64)) :=
  if step.attests = true then pure (ForInStep.done (some r.snd, r.snd)) else pure (ForInStep.yield (none, r.snd + 1))

theorem firstAttesting_loop (t : Task) : ∀ (l : List LineStep) (k : Nat), k + l.length ≤ t.line.length →
    (forIn (m := Id) l ((none : Option Int64), Int64.ofNat (k + 1)) firstAttestingStep).fst = none ∨
    ∃ j, j < t.line.length ∧
      (forIn (m := Id) l ((none : Option Int64), Int64.ofNat (k + 1)) firstAttestingStep).fst =
        some (Int64.ofNat (j + 1)) := by sorry

/-- The first attesting place of a task with a line is a place of its line. -/
theorem firstAttesting_ok (t : Task) (h0 : 0 < t.line.length) (hN : t.line.length < 2 ^ 62) :
    (stepAt t (firstAttesting t)).2 = true := by sorry

/-! ## An attestation that does not cover -/

/-- An id an attestation of `v` reads names a task of the state. -/
theorem attesterInput_task {S : State} (hI : Inv S) {v : Task} (hv : v ∈ S.tasks) {id : String}
    (h : id ∈ attesterInputs S v) : ∃ w ∈ S.tasks, w.id = id := by sorry

/-- A loop whose every step from an unanswered state yields an unanswered state answers nothing. -/
theorem forIn_none_fst {α β γ : Type} (l : List α) (p0 : γ) (f : α → Option β × γ → Id (ForInStep (Option β × γ)))
    (hf : ∀ x ∈ l, ∀ c, ∃ c', f x (none, c) = pure (ForInStep.yield (none, c'))) :
    (forIn l ((none : Option β), p0) f).fst = none := by sorry

/-- The same, for a loop that counts its places from `k0 + 1`, one up at each step. -/
theorem forIn_none_idx {α β : Type} (l : List α) (k0 : Nat)
    (f : α → Option β × Int64 → Id (ForInStep (Option β × Int64)))
    (hf : ∀ j < l.length, ∀ x ∈ l,
      f x (none, Int64.ofNat (k0 + j + 1)) = pure (ForInStep.yield (none, Int64.ofNat (k0 + j + 1) + 1))) :
    (forIn l ((none : Option β), Int64.ofNat (k0 + 1)) f).fst = none := by sorry

/-- The same, from place 1. -/
theorem forIn_none_one {α β : Type} (l : List α) (f : α → Option β × Int64 → Id (ForInStep (Option β × Int64)))
    (hf : ∀ j < l.length, ∀ x ∈ l,
      f x (none, Int64.ofNat (j + 1)) = pure (ForInStep.yield (none, Int64.ofNat (j + 1) + 1))) :
    (forIn l ((none : Option β), (1 : Int64)) f).fst = none := by sorry

theorem id_bind_eq {α β : Type} (m : Id α) (k : α → Id β) : (m >>= k) = k m := by sorry

/-- **What an attestation that does not cover names**: an attesting place of the task and an input its attestation
there reads where `attesterCovered`'s check fails (`coverFails`). -/
theorem attesterCovered_false {s : State} {t : Task} (h : attesterCovered s t = false) :
    AtAttestedInput s t (fun p id => coverFails s t p id = true) := by sorry

/-- An input of an attesting place is an input of the task's attestation. -/
theorem attestedInputs_sub {s : State} {t : Task} {p : Int64} {id : String} (h : id ∈ attestedInputs s t p) :
    id ∈ attesterInputs s t := by sorry

/-- An input of an attesting place is an id an attestation of the task attests (`Close.attestedIds`: a task carried
from an ended change whose work did not merge is no input, LEGION 2026-12-19 07:25:55Z). -/
theorem attestedInputs_ids {s : State} {t : Task} {p : Int64} {id : String} (h : id ∈ attestedInputs s t p) :
    id ∈ Close.attestedIds s t := by sorry

/-- An id an attestation of the task attests is an input of its attestation. -/
theorem attestedIds_sub {s : State} {t : Task} {id : String} (h : id ∈ Close.attestedIds s t) :
    id ∈ attesterInputs s t := by sorry

/-- A failed check whose input passed at a recorded head is stale evidence, or a verdict other than a pass at the
input's current head: where every pass records a read head (`PassReadHead`), a current pass fails no check
(`not_noReadHead`). -/
theorem stale_or_failAtHead {s : State} {t : Task} {p : Int64} {id : String} (hP : PassReadHead s)
    (hc : coverFails s t p id = true) (hph : (taskOf s.tasks id).1.passedHead ≠ "")
    (hsp : id ≠ t.id → stepsPassed (taskOf s.tasks id).1 = true) :
    EvidenceStale s t p id ∨ FailAtHead s t p id := by sorry

/-- A check `attesterCovered` makes that fails makes it answer false: `DoneOnly.attesterCovered_spec`'s converse. -/
theorem attesterCovered_false_of {s : State} {t : Task}
    (h : AtAttestedInput s t (fun p id => coverFails s t p id = true)) : attesterCovered s t = false := by sorry

/-- An attesting task's state reads the plan's attests (`Carried`). -/
theorem attests_of_attesting {s : State} (hI : Inv s) {t : Task} (ht : t ∈ s.tasks) (ha : Attesting t) :
    s.attests = true := by sorry

/-- An attesting task has a line: a passed task's line is not empty, and a waiting one stands at a step. -/
theorem line_pos_of_attesting {s : State} (hI : Inv s) {t : Task} (ht : t ∈ s.tasks) (ha : Attesting t) :
    0 < t.line.length := by sorry

/-! ## The close's result read against the settle's fixpoint -/

/-- The close's result `S` read against the stepping `Z` the settle of the attestations leaves, a fixpoint of the
rerun of the done attesters and of its pass (`settle_fixpoint_parts`): each task as `Z` had it or moved (`CloseMoved`:
the carried joins, the last pass's returns and rejoins, the engine's acts and the release), the evidence, the plan's
attests, the tree's lingers and whether the issue is out of the workflow kept, and the rows of each attesting task of
`S` kept; `Z` keeps the rows' contract. -/
structure FixRel (Z : Stepping) (S : State) : Prop where
  length : S.tasks.length = Z.s.tasks.length
  moved : ∀ j, CloseMoved (Z.s.tasks.getD j default) (S.tasks.getD j default)
  evidence : S.evidence = Z.s.evidence
  attests : S.attests = Z.s.attests
  lingers : S.lingers = Z.s.lingers
  outOfWorkflow : S.outOfWorkflow = Z.s.outOfWorkflow
  rows : ∀ j, Attesting (S.tasks.getD j default) → ∀ p r,
    rowOf S.rows (S.tasks.getD j default).id p r = rowOf Z.s.rows (S.tasks.getD j default).id p r
  contract : Rows.Contract Z.s
  rerun : rerunDone Z = Z
  fix : settlePass Z = Z

theorem FixRel.views {Z : Stepping} {S : State} (h : FixRel Z S) : ViewsAgree Z.s.tasks S.tasks := by sorry

/-- An attesting task of `S` is `Z`'s at its index. -/
theorem FixRel.attesting {Z : Stepping} {S : State} (h : FixRel Z S) {t : Task} (ht : t ∈ S.tasks)
    (ha : Attesting t) :
    ∃ j, j < Z.s.tasks.length ∧ S.tasks.getD j default = t ∧ Z.s.tasks.getD j default = t := by sorry

/-- The rows `S` keeps of an attesting task read alike on `Z`. -/
theorem FixRel.rowAt {Z : Stepping} {S : State} (h : FixRel Z S) {j : Nat}
    (ha : Attesting (S.tasks.getD j default)) (p : Int64) (r : String) :
    rowAt S.rows (S.tasks.getD j default).id p r = rowAt Z.s.rows (S.tasks.getD j default).id p r := by sorry

/-- A task of `b` whose steps passed and that does not merge is `a`'s task of its id, where each task of `b` is `a`'s
at its index or moved. -/
theorem taskOf_back {a b : List Task} (hl : b.length = a.length)
    (hm : ∀ j, CloseMoved (a.getD j default) (b.getD j default)) (hN : (b.map (·.id)).Nodup) {u : Task}
    (hu : u ∈ b) (hp : stepsPassed u = true) (hmu : merges u = false) : taskOf a u.id = taskOf b u.id := by sorry

/-- The join of `t`, where each id it joins names a task of `b` that passed and does not merge, reads alike on `a`. -/
theorem joinInputs_back {a b : List Task} (hl : b.length = a.length)
    (hm : ∀ j, CloseMoved (a.getD j default) (b.getD j default)) (hN : (b.map (·.id)).Nodup) {t : Task}
    (hIn : ∀ id ∈ t.needs ++ implementationInputs b t, ∃ u ∈ b, u.id = id ∧ stepsPassed u = true ∧ merges u = false) :
    joinInputs a t = joinInputs b t := by sorry

theorem stepAt_view {x y : Task} (h : SameView x y) (p : Int64) : stepAt y p = stepAt x p := by sorry

theorem isStepPlace_view {x y : Task} (h : SameView x y) (p : Int64) : isStepPlace y p = isStepPlace x p := by sorry

theorem implementationInputs_view (tasks : List Task) {x y : Task} (h : SameView x y) :
    implementationInputs tasks y = implementationInputs tasks x := by sorry

theorem lastImplementation_view {x y : Task} (h : SameView x y) : lastImplementation y = lastImplementation x := by sorry

theorem attestedInputs_view (s : State) {x y : Task} (h : SameView x y) (p : Int64) :
    attestedInputs s y p = attestedInputs s x p := by sorry

theorem attesterInputs_view (s : State) {x y : Task} (h : SameView x y) :
    attesterInputs s y = attesterInputs s x := by sorry

theorem attestedInputs_agree {a b : State} (h : ViewsAgree a.tasks b.tasks) (ha : b.attests = a.attests) (t : Task)
    (p : Int64) : attestedInputs b t p = attestedInputs a t p := by sorry

theorem attesterInputs_agree {a b : State} (h : ViewsAgree a.tasks b.tasks) (u : Task) :
    attesterInputs b u = attesterInputs a u := by sorry

/-- A check `attesterCovered` fails on `Z` fails on `S`, for the task of the same view there: the evidence and the
heads are `Z`'s, and an input of another task that passed on `S`, which does not merge, passed on `Z`. -/
theorem coverFails_back {Z : Stepping} {S : State} (hI : Inv S) (hF : FixRel Z S) {v v' : Task}
    (hv' : v' ∈ S.tasks) (hvv : SameView v v') {p : Int64} {id : String} (hid : id ∈ attestedInputs S v' p)
    (hc : coverFails Z.s v p id = true) : coverFails S v' p id = true := by sorry

/-- An attester `Z` holds uncovered is uncovered on `S`, at its index. -/
theorem covered_back {Z : Stepping} {S : State} (hI : Inv S) (hF : FixRel Z S) {j : Nat} (hj : j < S.tasks.length)
    (hc : attesterCovered Z.s (Z.s.tasks.getD j default) = false) :
    attesterCovered S (S.tasks.getD j default) = false := by sorry

/-- An id `Z`'s attestation readers reach from `a`: `S`'s reach it too, or `S` holds an attester that does not cover
its inputs on the way, reached from `a`. -/
theorem reach_back {Z : Stepping} {S : State} (hF : FixRel Z S) {a x : String}
    (h : AttestReach Z.s a x) :
    AttestReach S a x ∨ ∃ v ∈ S.tasks, v.line.any (fun step => step.attests) = true ∧ ∃ y, AttestReach S a y ∧
      y ∈ attesterInputs S v ∧ attesterCovered S v = false := by sorry

/-- The work `S` reads of a waiting task stands on `Z`, where it stands on `S`. -/
theorem workStands_of {s : State} {Zs : State} {v : Task} (h : SettleAttest.stepRow Zs v = rowHere s v)
    (hns : ¬ WorkUnstood s v) : SettleAttest.WorkStandsDoc Zs v := by sorry

/-- The work `S` reads of a waiting task does not stand on `Z`, where it does not stand on `S`. -/
theorem not_workStands_of {s : State} {Zs : State} {v : Task} (h : SettleAttest.stepRow Zs v = rowHere s v)
    (hu : WorkUnstood s v) : ¬ SettleAttest.WorkStandsDoc Zs v := by sorry

/-- A task that runs and waits for its attestation stands at a step (`Carried`). -/
theorem stepAt_of_waiting {s : State} (hI : Inv s) {v : Task} (hv : v ∈ s.tasks) (hrun : v.state = TaskRunning)
    (hwt : v.wait = WaitAttestation) : (stepAt v v.«at»).2 = true := by sorry

/-- The row of an attesting task's step reads alike on `Z`. -/
theorem FixRel.stepRow {Z : Stepping} {S : State} (hF : FixRel Z S) {v : Task} (hv : v ∈ S.tasks)
    (ha : Attesting v) : SettleAttest.stepRow Z.s v = rowHere S v := by sorry

/-- A ready join of a task of `S` reads alike on `Z`: each id it joins names a task that passed, which does not merge,
so the close did not move it. -/
theorem FixRel.joinInputs_eq {Z : Stepping} {S : State} (hI : Inv S) (hF : FixRel Z S) {v : Task} (hv : v ∈ S.tasks)
    (hready : (joinInputs S.tasks v).2 = true) : joinInputs Z.s.tasks v = joinInputs S.tasks v := by sorry

/-- The stale-evidence test reads alike on `Z`: the evidence, the plan's attests and each task's passed head are `Z`'s.
-/
theorem FixRel.ownEvidenceStale_eq {Z : Stepping} {S : State} (hF : FixRel Z S) (t : Task) :
    ownEvidenceStale Z.s t = ownEvidenceStale S t := by sorry

/-- **A done attester the rerun takes on `S` is none.** The close moves no task to done and none from verifying, and
keeps whether the issue is out of the workflow, the evidence, the heads and the joins the rerun reads; so the rerun of
the done attesters would take it on `Z`, which is a fixpoint of the rerun (`FixRel.rerun`). -/
theorem rerun_back {Z : Stepping} {S : State} (hI : Inv S) (hF : FixRel Z S) (ha : S.attests = true) {u : Task}
    (hu : u ∈ S.tasks) (h : rerunsDone S u = true) : False := by sorry

/-- A passed task of a state that keeps the invariant stands past place 0: it stands at its line's end, which is not
empty, and its line is shorter than `2 ^ 62` steps (`Ledger`, `Rows.Contract`). -/
theorem passed_at_ne_zero {s : State} (hI : Inv s) {t : Task} (ht : t ∈ s.tasks) (hp : t.state = TaskPassed) :
    t.«at» ≠ 0 := by sorry

/-- **A passed attester the settle's rejoin takes on `S` is none.** Its join and its evidence read alike on `Z`, where
the rejoin of a passed attester (`RejoinsIdle`, LEGION 2026-12-18 20:16Z: on main or not) would take it, and `Z` is a
fixpoint of the pass (`fix_rule`). -/
theorem rejoin_back {Z : Stepping} {S : State} (hI : Inv S) (hF : FixRel Z S) {u : Task} (hu : u ∈ S.tasks)
    (h : RejoinsPassed S u) : False := by sorry

/-- `neededAttestationHeads` reads of the tasks only their views, and the evidence. -/
theorem neededAttestationHeads_agree {a b : State} (h : ViewsAgree a.tasks b.tasks) (he : b.evidence = a.evidence)
    (t : Task) : neededAttestationHeads b t = neededAttestationHeads a t := by sorry

/-- What a read of a task's head compares (`readInputs`) reads its join and its attestation heads. -/
theorem readInputs_agree {a b : State} (h : ViewsAgree a.tasks b.tasks) (he : b.evidence = a.evidence) {t : Task}
    (hj : joinInputs b.tasks t = joinInputs a.tasks t) : readInputs b t = readInputs a t := by sorry

/-- Whether a read of a task's head stands (`readStands`) reads what it compares and the task. -/
theorem readStands_agree {a b : State} (h : ViewsAgree a.tasks b.tasks) (he : b.evidence = a.evidence) {t : Task}
    (hj : joinInputs b.tasks t = joinInputs a.tasks t) : readStands b t = readStands a t := by sorry

/-- A read of a task's head compares ready inputs exactly where its join is ready. -/
theorem readInputs_ready (s : State) (t : Task) : (readInputs s t).2 = (joinInputs s.tasks t).2 := by sorry

/-- **Outside the findings, an open attesting task whose own attestation does not cover, and whose join is ready,
reads an input of another task that has not passed.** Else an input that passed at a recorded head fails the check on
the attester's own evidence: a stale row, or a verdict other than a pass at the input's current head, since every pass
records a read head (`stale_or_failAtHead`). Of an attester that implements, that is `OwnAttestationStale` or
`FailedAtHead`. Of one that implements nothing and is not on main, the settle's fixpoint would rejoin it (`fix_rule`):
it passed, or waits, its join ready. One on main has not passed, so it waits at a step; its work stands
(`WorkNotStanding`), so the fixpoint's pass would move it on, and its gate opens on main (`fix_rule`). -/
theorem uncovered_input {Z : Stepping} {S : State} (hI : Inv S) (hP : PassReadHead S) (hX : Excluded S)
    (hF : FixRel Z S) {v : Task} (hv : OpenAttesting S v) (hcov : attesterCovered S v = false)
    (hready : (joinInputs S.tasks v).2 = true) :
    ∃ w ∈ S.tasks, w.id ∈ attesterInputs S v ∧ w.id ≠ v.id ∧ stepsPassed w = false := by sorry

/-! ## The attesting tasks the close leaves -/

/-- **What the close leaves of the attesting tasks**, read against the state its settle's last pass read (`CloseRel`)
and against the settle's fixpoint (`FixRel`), which leaves no finish, no rejoin, no review to enter again and no move
but at a shut gate (`fix_rule`), and no done attester to rerun (`rerun_back`). -/
theorem attestSettled_of_rel {Z : Stepping} {A S : State} (hI : Inv S) (hP : PassReadHead S)
    (hPNM : PassedNoMerge S) (hX : Excluded S) (hR : CloseRel A S) (hF : FixRel Z S) : AttestSettled S := by sorry

end Close
end Progress
end Workflow

end ProgressLine

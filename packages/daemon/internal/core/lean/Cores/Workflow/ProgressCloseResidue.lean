import Cores.Workflow.ProgressCloseCx3

/-!
# What the close leaves of a finished attester no rerun takes, and the window where a task verifies (INFRA-6532)

The close's guarantee (`ProgressCloseWhole.closeProgress_step`) splits on `FinishedAttesterUncovered`
(`ProgressClose.lean`): an open attesting task's attestation reaches a finished attester that does not cover its inputs,
whose every other input passed, that no verifying holds, and that the copy's rerun (`rerunsDone`) and rejoin
(`SettleAttest.RejoinsIdle`) do not take. Each case of its last conjunct is a counterexample to the close here
(`Cx.CloseCx`): a state that keeps `Inv` and `Kept`, that the close at time 300 with no engine acts leaves as it is
(`Cx.closeCx_static`), and whose open task `t` has no next move. Every state is decided by the kernel
(`decide +kernel`); each theorem also decides which disjuncts hold of its attester `u`.

* `cx_implements` (i): `u` implements and tests its own work at a head older than its pass. No rerun or rejoin takes a
  task that implements. t-g1-tb removes it (`SelfCovered`, read of done tasks too).
* `cx_noHead` (ii): `u`'s own evidence is current, each pass with a read head (`PassReadHead`), and its check fails only
  on an input that passed at no head. `u` implements nothing, so its join reads that input too and is not ready, as
  every uncovered attester that implements nothing and whose own evidence is current reads such an input or one that
  has not passed (`stale_of_uncovered`). `HeadsRecorded` holds: no open attesting task reads that input. t-g1-rhc
  removes it (its heads invariant records a done implementing task's passed head). `cx_gateHeld` is the same case at
  the merge's gate (`GateHeldStale`): a done attester that implements nothing, with stale own evidence, holds the gate
  (`gateInputBlocked`), and its join waits on an input that passed at no head, so no rerun takes it.
* `cx_joinOpen` (iii): `u`'s evidence is stale and its join waits on a need of its own that is open. That need waits for
  its join (M5), and no case of `WaitsFor` leads from `t` through the finished `u` to it. t-g1-stmt removes it (the
  statement's edge to that need).

An attester that verifies, once case (iv), is LEGION's (B') (2026-12-20 00:57:40Z): `t` waits for it
(`WaitsFor.verifyingAttester`) and its move is the end of its verifying (M10, the owner's wait 1). `verifying_moves`:
the close leaves that state as it is and every open task has a next move. Its planted fault `verifying_edge_only`:
every move of `t` there takes that edge, so without it `t` has none.

While a task verifies, the settle's rejoin holds a passed attester waiting for that verifying (`waitVerifying`), its
wait naming the reason (`WaitVerifying`), and M10 reads it. `w1_staleJoin` (a passed reviewer whose join is stale,
`SettleAttest.RejoinsIdle`) and `w2_unread` (one whose head no read can reach, `rejoinsUnread`): the close holds the
reviewer and every open task of the result has a next move. Their planted faults `w1_unrecorded` and `w2_unrecorded`
are the states the close left before (B'): the reviewer held with an empty wait, which does not verify, has no next
move. `w_control` is `w1_staleJoin` with the merge task done: the close rejoins the reviewer, which waits for its join.
-/

namespace Workflow
namespace Progress
namespace Close
namespace Residue

open Stalls Cx

set_option maxRecDepth 8192
set_option maxHeartbeats 4000000

/-! ## The open task whose attestation reaches the finished attester -/

/-- Task `t` implements and passed at `h1`, the read of its own head standing (it compared no input: `t` needs
nothing); its run stands. -/
def passedInput : Task :=
  { (default : Task) with
    id := "t", line := [implStep], «at» := 1, state := TaskPassed, passedHead := "h1", joinedHead := "h1",
    joinedInputs := [{ key := "head:t", head := "h1" }], readComparedKnown := true }

/-! ## (i) The finished attester implements -/

/-- Task `u` implements at place 1 and tests its own work at place 2; it is done, its implementation passed at `hu`. -/
def selfTester : Task :=
  { (default : Task) with
    id := "u", line := [implStep, testStep], «at» := 2, state := TaskDone, passedHead := "hu", joinedHead := "hu",
    joinedInputs := [{ key := "head:u", head := "hu" }] }

/-- Task `v` tests `t` and `u`, implements nothing, and is done, joined at their passed heads. -/
def bothTester : Task :=
  { (default : Task) with
    id := "v", line := [testStep], «at» := 1, state := TaskDone, needs := ["t", "u"], passedHead := "hv",
    joinedHead := "hv", joinedInputs := [{ key := "t", head := "h1" }, { key := "u", head := "hu" }] }

/-- `v`'s evidence passes `t` at `h1` and `u` at `hu`; `u`'s own test passes `u` at `hu0`, older than its passed
head. -/
def selfDone : State :=
  { (default : State) with
    attests := true, tasks := [passedInput, selfTester, bothTester], runningAgentsKnown := true,
    runs := [ran "t" Implementer "i" 1 1],
    evidence := [
      { (default : Attestation) with
        task := "t", attester := "v", position := 1, sourceHead := "h1", readHead := "rv", verdict := VerdictPass },
      { (default : Attestation) with
        task := "u", attester := "u", position := 2, sourceHead := "hu0", readHead := "ru", verdict := VerdictPass },
      { (default : Attestation) with
        task := "u", attester := "v", position := 1, sourceHead := "hu", readHead := "rv", verdict := VerdictPass }] }

/-- `v` needs `t` and `u`. -/
def selfRank (x : String) : Nat := if x = "v" then 1 else 0

/-- **Case (i) of `FinishedAttesterUncovered`: the finished attester implements.** Task `u` implements, tests its own
work and is done; its own test passes it at `hu0`, not at its passed head `hu`, so `u` does not cover itself. The tester
`v` covers `t` and `u`, so `t`'s attestation reaches `u` (`AttestReach.via`). The close changes nothing:
`finishAttested` skips `t` (`taskAttested` reaches `u`), `rerunsDone` and `rejoinAttester` take no task that
implements, and `returnLacking` does not return `t` (its read stands and lacks nothing). `u` and `v` are done and `t`'s
read stands, so no task has a next move (`no_move_all`). Of the disjuncts only (i) holds of `u`: its join is ready
and it is done. t-g1-tb removes this case: its `SelfCovered` must read done tasks too, as it reads passed ones. -/
theorem cx_implements :
    CloseCx selfDone 300 FinishedAttesterUncovered ∧ implements selfTester = true ∧
      ownEvidenceStale selfDone selfTester = true ∧ (joinInputs selfDone.tasks selfTester).2 = true ∧
      selfTester.state = TaskDone := by
  have hc : closeFact step selfDone 300 [] [] = selfDone := by decide +kernel
  refine ⟨closeCx_static hc (by inv_dec selfRank) (by decide +kernel) (by decide +kernel)
      ⟨by decide +kernel, by decide +kernel, by decide +kernel⟩
      ⟨passedInput, selfTester, "u", by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel,
        AttestReach.via (v := bothTester) (y := "t") (by decide +kernel) (by decide +kernel) (by decide +kernel)
          AttestReach.self (by decide +kernel) (by decide +kernel),
        by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel,
        by decide +kernel⟩ ?_,
    by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel⟩
  exact not_progressing_of (t := passedInput) (by decide +kernel) (by decide +kernel) (by decide +kernel)
    (no_move_all (by decide +kernel) _ · (by decide +kernel))

/-! ## (ii) An input passed at no head -/

/-- Task `w` implements and is done; its implementation passed at no commit and with no pull request, so its passed
head is empty. -/
def headlessW : Task := { (default : Task) with id := "w", line := [implStep], «at» := 1, state := TaskDone }

/-- Task `u` tests `w` and `t`, implements nothing, and is done. -/
def headTester : Task :=
  { (default : Task) with
    id := "u", line := [testStep], «at» := 1, state := TaskDone, needs := ["w", "t"], passedHead := "hu",
    joinedHead := "hu", joinedInputs := [{ key := "t", head := "h1" }] }

/-- `u`'s evidence passes `t` at `h1` and `w` at `w`'s empty passed head, each with a read head. -/
def noHeadDone : State :=
  { (default : State) with
    attests := true, tasks := [headlessW, passedInput, headTester], runningAgentsKnown := true,
    runs := [ran "t" Implementer "i" 1 1],
    evidence := [
      { (default : Attestation) with
        task := "t", attester := "u", position := 1, sourceHead := "h1", readHead := "ru", verdict := VerdictPass },
      { (default : Attestation) with
        task := "w", attester := "u", position := 1, sourceHead := "", readHead := "ru", verdict := VerdictPass }] }

/-- `u` needs `w` and `t`. -/
def noHeadRank (x : String) : Nat := if x = "u" then 1 else 0

/-- **Case (ii) of `FinishedAttesterUncovered`: an input passed at no head.** Task `u` implements nothing and is done;
its evidence passes `t` at `h1` and `w` at `w`'s passed head, which is empty, each pass with a read head, so
`ownEvidenceStale` is false and `attesterCovered` fails only on `w`'s empty head. The close changes nothing:
`finishAttested` skips `t` (`taskAttested` reaches `u`), `rerunsDone` needs `u`'s evidence stale and its join ready, and
`returnLacking` does not return `t`. `HeadsRecorded` holds: the one open attesting task, `t`, reads only itself. `u`'s
join reads `w` too, so it is not ready: of the predicate's disjuncts only the unready join holds of `u`, as
`stale_of_uncovered` says of every such attester. t-g1-rhc removes this case: its heads invariant records the passed
head of a done implementing task such as `w`. -/
theorem cx_noHead :
    CloseCx noHeadDone 300 FinishedAttesterUncovered ∧ implements headTester = false ∧
      ownEvidenceStale noHeadDone headTester = false ∧ (joinInputs noHeadDone.tasks headTester).2 = false ∧
      headTester.state = TaskDone ∧ HeadsRecorded noHeadDone := by
  have hc : closeFact step noHeadDone 300 [] [] = noHeadDone := by decide +kernel
  refine ⟨closeCx_static hc (by inv_dec noHeadRank) (by decide +kernel) (by decide +kernel)
      ⟨by decide +kernel, by decide +kernel, by decide +kernel⟩
      ⟨passedInput, headTester, "t", by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel,
        AttestReach.self, by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel,
        by decide +kernel, by decide +kernel⟩ ?_,
    by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel⟩
  exact not_progressing_of (t := passedInput) (by decide +kernel) (by decide +kernel) (by decide +kernel)
    (no_move_all (by decide +kernel) _ · (by decide +kernel))

/-! ## (ii) at the merge's gate: the gate held by a done attester no rerun takes -/

/-- Task `t` of `Stalls.gateDeadlock`, done. -/
def doneGateInput : Task := { gateInput with state := TaskDone }

/-- The merge task `m` of `Stalls.gateDeadlock`, the read of its own head standing: it compared `t` at `h1`. -/
def gateMergeRead : Task :=
  { gateMerge with readCompared := [{ key := "t", head := "h1" }], readComparedKnown := true }

/-- Task `u` tests `w`, implements nothing, and is done; it holds no evidence of `w`. -/
def gateTester : Task :=
  { (default : Task) with
    id := "u", line := [testStep], «at» := 1, state := TaskDone, needs := ["w"], passedHead := "hu",
    joinedHead := "hu" }

/-- `Stalls.gateDeadlock` with `t` done, `m`'s read standing and its evidence of `t` current (at `h1`, read at `hm`),
the headless done `w` and its done tester `u`. -/
def gateHeld : State :=
  { gateDeadlock with
    tasks := [doneGateInput, gateMergeRead, headlessW, gateTester],
    runs := [ran "m" Reviewer "r" 1 2],
    evidence := [{ (default : Attestation) with
      task := "t", attester := "m", position := 1, sourceHead := "h1", readHead := "hm", verdict := VerdictPass }] }

/-- `m` needs `t`; `u` needs `w`. -/
def gateHeldRank (x : String) : Nat := if x = "m" ∨ x = "u" then 1 else 0

/-- **Case (ii) at the merge's gate (`GateHeldStale`).** The merge task `m` waits at its gate at its review, its own
evidence of `t` current and the read of its own head standing; every other task is done. The done tester `u`
implements nothing and holds no evidence of `w`, so its own evidence is stale and it holds the gate
(`gateInputBlocked`); its join reads `w`, which passed at no head, so it is not ready and the rerun (`rerunsDone`)
skips it. The close changes nothing: the gate stays shut on `u`, and no read of `m` is asked as its read stands. `m`
has no next move: the gate's `WaitsFor` edge needs an open task, and every other task is done. t-g1-rhc removes this
case: its heads invariant records `w`'s passed head. -/
theorem cx_gateHeld :
    CloseCx gateHeld 300 GateHeldStale ∧ gateInputBlocked gateHeld gateTester = true ∧
      (joinInputs gateHeld.tasks gateTester).2 = false := by
  have hc : closeFact step gateHeld 300 [] [] = gateHeld := by decide +kernel
  refine ⟨closeCx_static hc (by inv_dec gateHeldRank) (by decide +kernel) (by decide +kernel)
      ⟨by decide +kernel, by decide +kernel, by decide +kernel⟩ (by decide +kernel) ?_, by decide +kernel,
      by decide +kernel⟩
  exact not_progressing_of (t := gateMergeRead) (by decide +kernel) (by decide +kernel) (by decide +kernel)
    (no_move_all (by decide +kernel) _ · (by decide +kernel))

/-! ## (iii) The finished attester's join is not ready -/

/-- Task `n` reviews `t`, attests and implements nothing, and waits for its join at its first step, place 1, as the
engine's start of a ready task leaves it. -/
def joinWaiter : Task :=
  { (default : Task) with
    id := "n", line := [reviewPlain], «at» := 1, state := TaskRunning, wait := WaitJoin, needs := ["t"] }

/-- Task `u` tests `t` and needs `n`; it implements nothing and is done, joined at `t`'s old head `h0`. -/
def joinTester : Task :=
  { (default : Task) with
    id := "u", line := [testStep], «at» := 1, state := TaskDone, needs := ["t", "n"], passedHead := "hu",
    joinedHead := "hu", joinedInputs := [{ key := "t", head := "h0" }] }

/-- `u`'s evidence passes `t` at `h0`, older than `t`'s passed head `h1`. -/
def needOpen : State :=
  { (default : State) with
    attests := true, tasks := [passedInput, joinWaiter, joinTester], runningAgentsKnown := true,
    runs := [ran "t" Implementer "i" 1 1],
    evidence := [{ (default : Attestation) with
      task := "t", attester := "u", position := 1, sourceHead := "h0", readHead := "ru", verdict := VerdictPass }] }

/-- `n` needs `t`; `u` needs `t` and `n`. -/
def needOpenRank (x : String) : Nat := if x = "u" then 2 else if x = "n" then 1 else 0

/-- **Case (iii) of `FinishedAttesterUncovered`: the finished attester's join is not ready.** Task `u` implements
nothing and is done, and its evidence passes `t` at `h0`, not at `t`'s passed head `h1`; it needs `n`, which waits for
its join, so `u`'s join is not ready and `rerunsDone` skips it. The close changes nothing: `finishAttested` skips `t`,
the settle's rejoin reads no done task, and `returnLacking` reads neither `n`, which waits for its join, nor `t`, whose
read stands and lacks nothing. `n` has a next move (M5), but `t` has none (`stuck_of`): `WaitsFor.attester` needs the
attester open, `WaitsFor.throughFinished` an input of it that has not passed, and `n` attests nothing and is no input
of `u`'s attestation (it implements nothing). Of the disjuncts only (iii) holds of `u`. t-g1-stmt removes this case:
the statement's `WaitsFor` gains an edge from `t` through the finished attester to its open need. -/
theorem cx_joinOpen :
    CloseCx needOpen 300 FinishedAttesterUncovered ∧ implements joinTester = false ∧
      ownEvidenceStale needOpen joinTester = true ∧ (joinInputs needOpen.tasks joinTester).2 = false ∧
      joinTester.state = TaskDone ∧ ∀ reaches, NextMove reaches needOpen joinWaiter := by
  have hc : closeFact step needOpen 300 [] [] = needOpen := by decide +kernel
  refine ⟨closeCx_static hc (by inv_dec needOpenRank) (by decide +kernel) (by decide +kernel)
      ⟨by decide +kernel, by decide +kernel, by decide +kernel⟩
      ⟨passedInput, joinTester, "t", by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel,
        AttestReach.self, by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel,
        by decide +kernel, by decide +kernel⟩ ?_,
    by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel,
    fun _ => NextMove.join (by decide +kernel) (by decide +kernel)⟩
  exact not_progressing_of (t := passedInput) (by decide +kernel) (by decide +kernel) (by decide +kernel)
    (stuck_of (s := needOpen) (t := passedInput) (by decide +kernel) (by decide +kernel) (by decide +kernel)
      (by decide +kernel) (by decide +kernel) (by decide +kernel) _)

/-! ## The finished attester verifies: LEGION's (B') -/

/-- The merge task `u` tests `t` at place 1 and merges at place 2; it took its merge and verifies, joined at `t`'s old
head `h0`. -/
def verMerge : Task :=
  { (default : Task) with
    id := "u", line := [testStep, mergeStep], «at» := 2, state := TaskVerifying, needs := ["t"], passedHead := "hu",
    joinedHead := "hu", joinedInputs := [{ key := "head:u", head := "hu" }, { key := "t", head := "h0" }] }

/-- `u`'s evidence passes `t` at `h0`, older than `t`'s passed head `h1`. -/
def verifyingStale : State :=
  { (default : State) with
    attests := true, tasks := [passedInput, verMerge], runningAgentsKnown := true,
    runs := [ran "t" Implementer "i" 1 1],
    evidence := [{ (default : Attestation) with
      task := "t", attester := "u", position := 1, sourceHead := "h0", readHead := "ru", verdict := VerdictPass }] }

/-- `u` needs `t`. -/
def verRank (x : String) : Nat := if x = "u" then 1 else 0

/-- **An attester that verifies holds `t` waiting for the end of its verifying** (LEGION's (B'), 2026-12-20 00:57:40Z;
once case (iv) of `FinishedAttesterUncovered`). The merge task `u` implements nothing, its evidence of `t` is at `h0`,
not at `t`'s passed head `h1`, and its join is ready, but it verifies: `rerunsDone` and `rejoinAttester` take nothing
while a task verifies, and the settle's rejoins read only a passed, idle or waiting attester, so the close leaves the
state as it is. `t` waits for `u` (`WaitsFor.verifyingAttester`), and `u`'s move is the end of its verifying (M10):
every open task has a next move. The predicate leaves `u` out, as a verifying holds it. -/
theorem verifying_moves :
    Inv verifyingStale ∧ Kept verifyingStale ∧ closeFact step verifyingStale 300 [] [] = verifyingStale ∧
      ¬ FinishedAttesterUncovered verifyingStale ∧ implements verMerge = false ∧
      ownEvidenceStale verifyingStale verMerge = true ∧ (joinInputs verifyingStale.tasks verMerge).2 = true ∧
      ∀ reaches, Progressing reaches verifyingStale := by
  have hl : verifyingStale.tasks = [passedInput, verMerge] := rfl
  refine ⟨by inv_dec verRank, ⟨by decide +kernel, by decide +kernel, by decide +kernel⟩, by decide +kernel, ?_,
    by decide +kernel, by decide +kernel, by decide +kernel, fun reaches => ?_⟩
  · rintro ⟨-, u, -, -, hu, -, hatt, -, -, -, -, -, hV, -⟩
    rw [hl, List.mem_cons, List.mem_singleton] at hu
    rcases hu with rfl | rfl
    · exact absurd hatt (by decide +kernel)
    · exact hV ⟨Or.inr rfl, verMerge, by rw [hl]; simp, rfl⟩
  · have hu : NextMove reaches verifyingStale verMerge :=
      NextMove.heldByVerifying (Or.inr rfl) ⟨verMerge, by rw [hl]; simp, rfl⟩
    intro _ x ⟨hx, hF⟩
    rw [hl, List.mem_cons, List.mem_singleton] at hx
    rcases hx with rfl | rfl
    · exact NextMove.waitsOn (Or.inl rfl)
        (WaitsFor.verifyingAttester (u := verMerge) (x := "t") (by rw [hl]; simp) (by decide +kernel)
          (by decide +kernel) AttestReach.self (by decide +kernel) (by decide +kernel) (by decide +kernel)
          (Or.inr rfl)) hu
    · exact absurd hF (by decide +kernel)

/-- **Planted fault of `WaitsFor.verifyingAttester`.** In `verifyingStale` no task waits for nothing, for its agent,
for a join or for a verifying, and no read is due, so every next move of `t` waits, at some link, on a finished task
(`moves_through_finished`), and only `WaitsFor.verifyingAttester` leads to a finished task (`waitsFor_finished`). With
that edge removed, `t` has no next move: the stall the close left before (B'). -/
theorem verifying_edge_only (reaches : Notice → Prop) (h : NextMove reaches verifyingStale passedInput) :
    ∃ y ∈ verifyingStale.tasks, ∃ z, WaitsFor verifyingStale y z ∧ Finished z = true ∧
      (z.wait = WaitVerifying ∨ z.state = TaskVerifying) := by
  rcases moves_through_finished (by decide +kernel) _ h (by decide +kernel) with hv | ⟨y, hy, z, hw, hF⟩
  · exact absurd hv (by decide +kernel)
  · exact ⟨y, hy, z, hw, hF, waitsFor_finished hw hF⟩

/-- The tester `u` of `t` once the verifying that held it ended: passed at `hu`, its passed head on main, so finished
(`standsOnMain`), its wait still naming the verifying, as the loader may give it before the next `Settle` releases it
(`releaseVerifying`). -/
def staleHoldMerge : Task :=
  { (default : Task) with
    id := "u", line := [testStep], «at» := 1, state := TaskPassed, wait := WaitVerifying, needs := ["t"],
    passedHead := "hu", joinedHead := "hu", passedHeadOnMain := true,
    joinedInputs := [{ key := "head:u", head := "hu" }, { key := "t", head := "h0" }] }

/-- `verifyingStale` with no task verifying and `u`'s held wait not yet released. -/
def staleHold : State := { verifyingStale with tasks := [passedInput, staleHoldMerge] }

/-- **"No task verifies" alone does not release a held wait** (why `Progress.waitsOn_releases_noHold` also reads every
task's wait): `staleHold` keeps `Inv` and `Kept`, no task of it verifies, `u` is finished, and `t` still waits for it
through `WaitsFor.verifyingAttester`, as `u`'s wait names a verifying. Neither `Inv` nor `Kept` (`PassReadHead`, and
`VerifyingGuardIdle` and `VerifyingMerges`, which read only a task that verifies) says that a wait for a verifying has
a task that verifies; the close leaves that (`VerifyingStands`, `close_verifying`), the fact's first state need not. -/
theorem stale_hold_keeps_wait :
    Inv staleHold ∧ Kept staleHold ∧ (staleHold.tasks.any fun v => v.state == TaskVerifying) = false ∧
      Finished staleHoldMerge = true ∧ WaitsFor staleHold passedInput staleHoldMerge :=
  ⟨by inv_dec verRank, ⟨by decide +kernel, by decide +kernel, by decide +kernel⟩, by decide +kernel, by decide +kernel,
    WaitsFor.verifyingAttester (x := "t") (by simp [staleHold]) (by decide +kernel) (by decide +kernel)
      AttestReach.self (by decide +kernel) (by decide +kernel) (by decide +kernel) (Or.inl rfl)⟩

/-! ## The verifying's hold of a passed attester: its reason recorded -/

/-- The planted faults below are the states the copy's settle left before (B'): a passed attester that the verifying
holds, its wait empty. Task `i` implements and is done at `i2`. -/
def doneI : Task :=
  { (default : Task) with
    id := "i", line := [implStep], «at» := 1, state := TaskDone, passedHead := "i2", joinedHead := "i2",
    joinedInputs := [{ key := "head:i", head := "i2" }] }

/-- Reviewer `a` reviews `i`, implements nothing, and passed at `ha`; it joined `i` at `i1`, older than `i`'s passed
head, and the read of its own head stands, having compared `i` at `i2`. -/
def staleReviewer : Task :=
  { (default : Task) with
    id := "a", line := [reviewStep], «at» := 1, state := TaskPassed, needs := ["i"], passedHead := "ha",
    joinedHead := "ha", joinedInputs := [{ key := "head:a", head := "ha" }, { key := "i", head := "i1" }],
    readCompared := [{ key := "i", head := "i2" }], readComparedKnown := true }

/-- The merge task `m` took its merge and verifies. -/
def verifyingM : Task :=
  { (default : Task) with
    id := "m", line := [mergeStep], «at» := 1, state := TaskVerifying, passedHead := "hm", joinedHead := "hm" }

/-- `a`'s evidence passes `i` at `i2`, `i`'s passed head, with a read head; no run of the generation stands. -/
def staleJoinVerifying : State :=
  { (default : State) with
    attests := true, tasks := [doneI, staleReviewer, verifyingM], runningAgentsKnown := true,
    evidence := [{ (default : Attestation) with
      task := "i", attester := "a", position := 1, sourceHead := "i2", readHead := "ra", verdict := VerdictPass }] }

/-- `a` needs `i`. -/
def guardRank (x : String) : Nat := if x = "a" then 1 else 0

/-- `a` held by the verifying: it waits for it (`waitVerifying`). -/
def heldReviewer : Task := { staleReviewer with wait := WaitVerifying }

/-- **A stale join while the merge task verifies: the settle holds the reviewer.** Reviewer `a` implements nothing and
passed; it joined `i` at `i1`, not at `i`'s passed head `i2`, while its own evidence of `i` is a current pass and the
read of its own head stands: `SettleAttest.RejoinsIdle` holds of it, and `rejoinsUnread` does not. The merge task `m`
verifies, so the settle's `rejoinAttester` holds `a` waiting for that verifying (`waitVerifying`), and `a`'s next move
is the end of `m`'s verifying (M10). `VerifyingGuardIdle` holds: every task but `m` is done or passed, and the rerun
takes no task. -/
theorem w1_staleJoin :
    Inv staleJoinVerifying ∧ PassReadHead staleJoinVerifying ∧ VerifyingGuardIdle staleJoinVerifying ∧
      CloseOK step 300 [] [] staleJoinVerifying ∧ SettleAttest.RejoinsIdle staleJoinVerifying staleReviewer ∧
      rejoinsUnread staleJoinVerifying staleReviewer = false ∧
      (closeFact step staleJoinVerifying 300 [] []).tasks = [doneI, heldReviewer, verifyingM] ∧
      ∀ reaches, Progressing reaches (closeFact step staleJoinVerifying 300 [] []) := by
  have hl : (closeFact step staleJoinVerifying 300 [] []).tasks = [doneI, heldReviewer, verifyingM] := by
    decide +kernel
  refine ⟨by inv_dec guardRank, by decide +kernel, by decide +kernel,
    closeOK_nil (by decide +kernel) (by decide +kernel), by decide +kernel, by decide +kernel, hl,
    fun reaches => ?_⟩
  intro _ x ⟨hx, hF⟩
  rw [hl, List.mem_cons, List.mem_cons, List.mem_singleton] at hx
  rcases hx with rfl | rfl | rfl
  · exact absurd hF (by decide +kernel)
  · exact NextMove.heldByVerifying (Or.inl rfl) ⟨verifyingM, by rw [hl]; simp, rfl⟩
  · exact absurd hF (by decide +kernel)

/-- **Planted fault of the recorded reason: the hold with an empty wait.** `staleJoinVerifying` is the state the close
left before (B'): `m` verifies and `a`, passed, is held, but its wait is empty and it does not verify, so M10 does not
read it; its read stands, `i` is done and `m` attests nothing, so `a` waits for no task: `a` has no next move. -/
theorem w1_unrecorded :
    staleReviewer.state = TaskPassed ∧ staleReviewer.wait = "" ∧ verifyingM ∈ staleJoinVerifying.tasks ∧
      verifyingM.state = TaskVerifying ∧ ¬ Progressing (fun _ => True) staleJoinVerifying :=
  ⟨rfl, rfl, by decide +kernel, rfl,
    not_progressing_of (t := staleReviewer) (by decide +kernel) (by decide +kernel) (by decide +kernel)
      (stuck_of (by decide +kernel) (by decide +kernel) (by decide +kernel) (by decide +kernel) (by decide +kernel)
        (by decide +kernel) _)⟩

/-- `a` joined `i` at `i2`, `i`'s passed head; no read of its own head stands. -/
def unreadReviewer : Task :=
  { staleReviewer with
    joinedInputs := [{ key := "head:a", head := "ha" }, { key := "i", head := "i2" }], readCompared := [],
    readComparedKnown := false }

/-- `staleJoinVerifying` with `a`'s join current and no read of its head standing. -/
def unreadJoin : State := { staleJoinVerifying with tasks := [doneI, unreadReviewer, verifyingM] }

/-- `a` of `unreadJoin` held by the verifying. -/
def heldUnread : Task := { unreadReviewer with wait := WaitVerifying }

/-- **An attester no read can reach while the merge task verifies: the settle holds it.** As `w1_staleJoin`, but `a`
joined `i` at `i2` and no read of its own head stands, while no run of the generation stands at its place:
`rejoinsUnread` holds of `a` and `SettleAttest.RejoinsIdle` does not. `returnLacking`'s rejoin holds `a` waiting for
`m`'s verifying (`waitVerifying`), and `a`'s next move is its end (M10). No read of `a` is due (`ReadDue` needs a run
at its place). -/
theorem w2_unread :
    Inv unreadJoin ∧ PassReadHead unreadJoin ∧ VerifyingGuardIdle unreadJoin ∧ CloseOK step 300 [] [] unreadJoin ∧
      rejoinsUnread unreadJoin unreadReviewer = true ∧ ¬ SettleAttest.RejoinsIdle unreadJoin unreadReviewer ∧
      ¬ ReadDue unreadJoin unreadReviewer ∧
      (closeFact step unreadJoin 300 [] []).tasks = [doneI, heldUnread, verifyingM] ∧
      ∀ reaches, Progressing reaches (closeFact step unreadJoin 300 [] []) := by
  have hl : (closeFact step unreadJoin 300 [] []).tasks = [doneI, heldUnread, verifyingM] := by decide +kernel
  refine ⟨by inv_dec guardRank, by decide +kernel, by decide +kernel,
    closeOK_nil (by decide +kernel) (by decide +kernel), by decide +kernel, by decide +kernel, by decide +kernel, hl,
    fun reaches => ?_⟩
  intro _ x ⟨hx, hF⟩
  rw [hl, List.mem_cons, List.mem_cons, List.mem_singleton] at hx
  rcases hx with rfl | rfl | rfl
  · exact absurd hF (by decide +kernel)
  · exact NextMove.heldByVerifying (Or.inl rfl) ⟨verifyingM, by rw [hl]; simp, rfl⟩
  · exact absurd hF (by decide +kernel)

/-- **Planted fault of the recorded reason, for the unread attester.** `unreadJoin` as the close left it before (B'):
`a` passed and held, its wait empty, no read of it due and no task it waits for: `a` has no next move. -/
theorem w2_unrecorded :
    unreadReviewer.state = TaskPassed ∧ unreadReviewer.wait = "" ∧ verifyingM ∈ unreadJoin.tasks ∧
      ¬ Progressing (fun _ => True) unreadJoin :=
  ⟨rfl, rfl, by decide +kernel,
    not_progressing_of (t := unreadReviewer) (by decide +kernel) (by decide +kernel) (by decide +kernel)
      (stuck_of (by decide +kernel) (by decide +kernel) (by decide +kernel) (by decide +kernel) (by decide +kernel)
        (by decide +kernel) _)⟩

/-- The merge task `m` done. -/
def doneM : Task := { verifyingM with state := TaskDone }

/-- `staleJoinVerifying` with `m` done. -/
def staleJoinControl : State := { staleJoinVerifying with tasks := [doneI, staleReviewer, doneM] }

/-- `a` after the settle rejoined it: it waits for its join at its review, its pass and join attempt raised. -/
def rejoinedReviewer : Task :=
  { staleReviewer with state := TaskRunning, wait := WaitJoin, pass := 1, joinAttempt := 1 }

/-- **The control of the hold.** As `w1_staleJoin` with `m` done: no task verifies, while `SettleAttest.RejoinsIdle`
still holds of `a`. The settle rejoins `a` (`rejoinAttester`), so it waits for its join (M5), and `i` and `m` are done:
every open task of the result has a next move. -/
theorem w_control :
    Inv staleJoinControl ∧ PassReadHead staleJoinControl ∧ VerifyingGuardIdle staleJoinControl ∧
      CloseOK step 300 [] [] staleJoinControl ∧ SettleAttest.RejoinsIdle staleJoinControl staleReviewer ∧
      (closeFact step staleJoinControl 300 [] []).tasks = [doneI, rejoinedReviewer, doneM] ∧
      ∀ reaches, Progressing reaches (closeFact step staleJoinControl 300 [] []) := by
  have hl : (closeFact step staleJoinControl 300 [] []).tasks = [doneI, rejoinedReviewer, doneM] := by
    decide +kernel
  refine ⟨by inv_dec guardRank, by decide +kernel, by decide +kernel,
    closeOK_nil (by decide +kernel) (by decide +kernel), by decide +kernel, hl, fun reaches => ?_⟩
  intro _ x ⟨hx, hF⟩
  rw [hl, List.mem_cons, List.mem_cons, List.mem_singleton] at hx
  rcases hx with rfl | rfl | rfl
  · exact absurd hF (by decide +kernel)
  · exact NextMove.join (by decide +kernel) (by decide +kernel)
  · exact absurd hF (by decide +kernel)

/-- info: 'Workflow.Progress.Close.Residue.cx_implements' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms cx_implements
/-- info: 'Workflow.Progress.Close.Residue.cx_noHead' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms cx_noHead
/-- info: 'Workflow.Progress.Close.Residue.cx_gateHeld' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms cx_gateHeld
/-- info: 'Workflow.Progress.Close.Residue.cx_joinOpen' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms cx_joinOpen
/-- info: 'Workflow.Progress.Close.Residue.verifying_moves' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms verifying_moves
/-- info: 'Workflow.Progress.Close.Residue.verifying_edge_only' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms verifying_edge_only
/-- info: 'Workflow.Progress.Close.Residue.stale_hold_keeps_wait' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms stale_hold_keeps_wait
/-- info: 'Workflow.Progress.Close.Residue.w1_staleJoin' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms w1_staleJoin
/-- info: 'Workflow.Progress.Close.Residue.w1_unrecorded' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms w1_unrecorded
/-- info: 'Workflow.Progress.Close.Residue.w2_unread' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms w2_unread
/-- info: 'Workflow.Progress.Close.Residue.w2_unrecorded' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms w2_unrecorded
/-- info: 'Workflow.Progress.Close.Residue.w_control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms w_control

end Residue
end Close
end Progress
end Workflow

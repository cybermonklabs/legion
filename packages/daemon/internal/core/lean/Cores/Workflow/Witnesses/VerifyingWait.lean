import Cores.Workflow.VerifyingStill

/-!
# VerifyingWait: a task the verifying guard holds records why it waits, and moves when the verifying ends

LEGION's (B') (Envoy 2026-12-20 00:57:40Z): nothing re-attests while a task verifies (`rejoinAttester`'s guard), and a
task the guard holds has as its next move the end of the issue's verifying. The guard records the reason in the task
(`waitVerifying`: its wait is `WaitVerifying`), and `NextMove.waitsVerifying` reads it, naming the merge task that
verifies.

The two cases the guard holds, each at the `Settle` that closes a fact while `m`, the merge task, verifies:

- `unread` (G1SE's `fact_finish_unread`): `t`, a reviewer that attests `x`, passed with no run in the generation, so no
  read of its head can be asked (`unreadable`). The settle finishes `x`, and its last pass would rejoin `t`
  (`returnLacking`'s `rejoinsUnread`).
- `stale` (G1SE's `fact_pull_then_retro`): `x`'s own pull request merged at a new head `x9`, so `t`'s join of `x1` is
  stale. The settle's pass would rejoin `t` (`settlePass`, inside the loop whose quiet test counts the wait).

For each: before the settle the state keeps `Inv`; after it `t` passed and waits for the verifying, `m` verifies, and
`t` has its next move (`*_waits`, `*_moves`). The planted fault: the same state with `t`'s wait unrecorded, as the copy
left it before (B'), has no next move for any `reaches` (`*_unrecorded_stalls`). When the verifying ends (`m` done), the
next settle rejoins `t`, which ends the wait and waits for its join (`*_ends`).
-/

namespace Workflow.Witnesses.VerifyingWait

open Workflow Workflow.Progress Workflow.VerifyingStill

set_option maxRecDepth 8192
set_option maxHeartbeats 4000000

/-- `x` implements and passed at `head`; its own read of `x1` stands. -/
def wX (head : String) : Task :=
  { (default : Task) with
    id := "x", line := [vsImpl "LEG-7/impl-x"], «at» := 1, state := TaskPassed, passedHead := head, joinedHead := head,
    joinedInputs := [{ key := "head:x", head := "x1" }], readComparedKnown := true, readCompared := [] }

/-- `x` passed at `x9` with its own pull request merged to main there. -/
def wXMerged : Task :=
  { wX "x9" with pullState := PullRequestMerged, pullHead := "x9", pullRepo := "o/r", pullNumber := 33 }

/-- `t` reviews `x`, joined at `x1`, and passed at `t1`; no run of it stands in the generation. -/
def wT : Task :=
  { (default : Task) with
    id := "t", line := [vsAttest], «at» := 1, state := TaskPassed, needs := ["x"], passedHead := "t1", joinedHead := "t1",
    joinedInputs := [{ key := "x", head := "x1" }] }

/-- `m`, the merge task, needs `t` and verifies at its merge: its own pull request merged to main at `m1`. -/
def wM : Task :=
  { (default : Task) with
    id := "m", line := [vsImpl "LEG-7/impl-m", vsMerge], «at» := 2, state := TaskVerifying, needs := ["t"],
    passedHead := "m1", joinedHead := "m1", pullState := PullRequestMerged, pullHead := "m1", pullRepo := "o/r",
    pullNumber := 32 }

/-- `t`'s pass of `x` at `x1`, read at `t1`. -/
def tPass : Attestation :=
  { (default : Attestation) with
    task := "x", attester := "t", position := 1, verdict := VerdictPass, sourceHead := "x1", readHead := "t1" }

def wRank (id : String) : Nat := if id == "m" then 2 else if id == "t" then 1 else 0

def settleEv : Event := NewSettle 400

/-- `s` with the task at `i` waiting for nothing: what the copy's settle left before (B'). -/
def unrecorded (s : State) (i : Nat) : State :=
  { s with tasks := s.tasks.set i { s.tasks.getD i default with wait := "" } }

/-- `s` with its verifying ended: the merge task at `i` done, as the loader reads it once the issue leaves verifying. -/
def ended (s : State) (i : Nat) : State :=
  { s with tasks := s.tasks.set i { s.tasks.getD i default with state := TaskDone } }

/-! ## `unread`: the finish leaves `t` passed with no run while `m` verifies -/

def unreadPre : State := { vsIssue true [wX "x1", wT, wM] [] [] with evidence := [tPass] }

def unreadPost : State := (step unreadPre settleEv).1

theorem unreadPre_inv : Inv unreadPre := by
  refine ⟨⟨?_, ?_, ?_, ⟨wRank, ?_⟩, ?_⟩, ?_⟩ <;> vs_inv_decide

/-- The settle finishes `x`, and its last pass then reads `t` as one to rejoin (`rejoinsUnread`, true of `t` as the
settle leaves it); `m` verifies, so `t` is not rejoined: it stays passed, open, and waits for the verifying. -/
theorem unread_waits :
    Inv unreadPre ∧ EventOK unreadPre settleEv ∧ rejoinsUnread unreadPost (unreadPost.tasks.getD 1 default) = true ∧
      (unreadPost.tasks.getD 0 default).state = TaskDone ∧
      (unreadPost.tasks.getD 1 default).state = TaskPassed ∧
      (unreadPost.tasks.getD 1 default).wait = WaitVerifying ∧
      (unreadPost.tasks.getD 2 default).state = TaskVerifying ∧
      OpenTask unreadPost (unreadPost.tasks.getD 1 default) ∧
      (step unreadPre settleEv).2.any (fun f => f.kind == EffectJoin) = false :=
  ⟨unreadPre_inv, by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel,
    by decide +kernel, ⟨by decide +kernel, by decide +kernel⟩, by decide +kernel⟩

/-- `t`'s next move is the end of `m`'s verifying, whatever notices reach. -/
theorem unread_moves (reaches : Notice → Prop) : NextMove reaches unreadPost (unreadPost.tasks.getD 1 default) :=
  NextMove.waitsVerifying (v := unreadPost.tasks.getD 2 default) unread_waits.2.2.2.2.2.2.2.1.1
    (Or.inl unread_waits.2.2.2.2.2.1) (by decide +kernel) unread_waits.2.2.2.2.2.2.1

/-- The planted fault: `t` held by the guard with no recorded reason, the state the copy's settle left before (B'), has
no next move. -/
theorem unread_unrecorded_stalls (reaches : Notice → Prop) :
    ¬ NextMove reaches (unrecorded unreadPost 1) ((unrecorded unreadPost 1).tasks.getD 1 default) :=
  not_nextMove (by decide +kernel) (by decide +kernel) (by decide +kernel) (by decide +kernel) (by decide +kernel)
    (by decide +kernel)

/-- When the verifying ends, the next settle rejoins `t`: its wait for the verifying ends, and it waits for its join. -/
theorem unread_ends :
    ((step (ended unreadPost 2) settleEv).1.tasks.getD 1 default).state = TaskRunning ∧
      ((step (ended unreadPost 2) settleEv).1.tasks.getD 1 default).wait = WaitJoin ∧
      (step (ended unreadPost 2) settleEv).2.any (fun f => f.kind == EffectJoin && f.join.task == "t") = true := by
  refine ⟨?_, ?_, ?_⟩ <;> decide +kernel

/-! ## `stale`: `x` passed again at a new head while `m` verifies -/

def stalePre : State := { vsIssue true [wXMerged, wT, wM] [] [] with evidence := [tPass] }

def stalePost : State := (step stalePre settleEv).1

theorem stalePre_inv : Inv stalePre := by
  refine ⟨⟨?_, ?_, ?_, ⟨wRank, ?_⟩, ?_⟩, ?_⟩ <;> vs_inv_decide

/-- `t`'s join of `x1` is stale beside `x` at `x9`, so the settle's pass reads `t` as one to rejoin; `m` verifies, so
`t` is not rejoined: it stays passed, open, and waits for the verifying. -/
theorem stale_waits :
    Inv stalePre ∧ EventOK stalePre settleEv ∧ joinedCurrent stalePre.tasks (stalePre.tasks.getD 1 default) = false ∧
      (stalePost.tasks.getD 1 default).state = TaskPassed ∧
      (stalePost.tasks.getD 1 default).wait = WaitVerifying ∧
      (stalePost.tasks.getD 2 default).state = TaskVerifying ∧
      OpenTask stalePost (stalePost.tasks.getD 1 default) ∧
      (step stalePre settleEv).2.any (fun f => f.kind == EffectJoin) = false :=
  ⟨stalePre_inv, by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel,
    ⟨by decide +kernel, by decide +kernel⟩, by decide +kernel⟩

theorem stale_moves (reaches : Notice → Prop) : NextMove reaches stalePost (stalePost.tasks.getD 1 default) :=
  NextMove.waitsVerifying (v := stalePost.tasks.getD 2 default) stale_waits.2.2.2.2.2.2.1.1
    (Or.inl stale_waits.2.2.2.2.1) (by decide +kernel) stale_waits.2.2.2.2.2.1

theorem stale_unrecorded_stalls (reaches : Notice → Prop) :
    ¬ NextMove reaches (unrecorded stalePost 1) ((unrecorded stalePost 1).tasks.getD 1 default) :=
  not_nextMove (by decide +kernel) (by decide +kernel) (by decide +kernel) (by decide +kernel) (by decide +kernel)
    (by decide +kernel)

theorem stale_ends :
    ((step (ended stalePost 2) settleEv).1.tasks.getD 1 default).state = TaskRunning ∧
      ((step (ended stalePost 2) settleEv).1.tasks.getD 1 default).wait = WaitJoin ∧
      (step (ended stalePost 2) settleEv).2.any (fun f => f.kind == EffectJoin && f.join.task == "t") = true := by
  refine ⟨?_, ?_, ?_⟩ <;> decide +kernel

/-! ## The settle's quiet test counts the wait -/

/-- In `stale` the wait is written by the settle's own pass: that pass emits no effect and makes no task done, so only
its count of waits for a verifying (`verifyingWaits`) keeps it from reading as a pass that changes nothing. -/
theorem stale_pass_writes_only_the_wait :
    (settlePassDone { s := stalePre, effects := [], «at» := 400 }).effects.length = 0 ∧
      doneTasks (settlePassDone { s := stalePre, effects := [], «at» := 400 }).s.tasks = doneTasks stalePre.tasks ∧
      verifyingWaits (settlePassDone { s := stalePre, effects := [], «at» := 400 }).s.tasks = 1 ∧
      verifyingWaits stalePre.tasks = 0 := by
  refine ⟨?_, ?_, ?_, ?_⟩ <;> decide +kernel

/-- info: 'Workflow.Witnesses.VerifyingWait.unread_moves' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms unread_moves
/-- info: 'Workflow.Witnesses.VerifyingWait.stale_moves' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms stale_moves

end Workflow.Witnesses.VerifyingWait

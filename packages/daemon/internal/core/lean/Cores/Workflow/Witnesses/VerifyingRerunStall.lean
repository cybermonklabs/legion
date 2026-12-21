import Cores.Workflow.ProgressCloseResidue

/-!
# The close's reading without `Kept.verifyingGuardIdle` is false (INFRA-6532, t-g1-se)

`ProgressCloseWhole.close_progress` reads the close's result through `Kept`. Its part `verifyingGuardIdle`
(`ProgressKept.lean`: while a task verifies, every other task is done or passed, and the done-attester rerun's test,
read without its guard, holds of no task) is not kept by a fact (`VerifyingDoneInputs.pull_repass_breaks`,
`VerifyingDoneInputs.fact_pull_then_merge`). The close's proof reads that part only through
`ProgressCloseSettle.rerun_back`, which `attestSettled_of_rel` calls in two places: where an open attesting task's
attestation reaches a done attester (`ProgressCloseSettle.lean:1375`), and where the merge task waits at its gate and a
done attester holds that gate (`:1532`). In both places a task verifies, so the copy's rerun of a done attester
(`rerunsDone`) skips every task.

Each place is a counterexample here. The state keeps `Inv` and `PassReadHead`, the close at time 300 with no engine
acts leaves it as it is and meets its contract (`CloseOK`), each wait for a verifying has a task that verifies
(`VerifyingStands`), and none of the stalls the close's guarantee splits on holds (`Excluded`). But an open task has
no next move, and `AttestSettled`, the conclusion of `attestSettled_of_rel`, is false. So `CloseReadNoGuard`, which is
`close_progress` with `PassReadHead` in place of `Kept`, is false: no proof of the close's reading can drop the part
`verifyingGuardIdle` from `Kept` with the statements as they are. Every state is decided by the kernel
(`decide +kernel`).

* `attester_stalls` and `attester_refutes` (the call at `:1375`): the merge task `m` took its merge and verifies. Task
  `t` implements and passed off main at `h1`. Its tester `u` is done, implements nothing, and its join is ready, but it
  tested `t` at the older head `h0`, so its own evidence is stale and it does not cover `t`. The verifying task is the
  issue's merge task, as a person's merge taken beside an open task leaves it
  (`VerifyingDoneInputs.merge_beside_running`), so an invariant that only a task that merges verifies does not remove
  this case.
* `gate_stalls` and `gate_refutes` (the call at `:1532`): the merge task `m` waits at its merge's gate, and the done
  tester `u` of `t`, whose join is ready, holds no evidence of `t`, so it holds the gate (`gateInputBlocked`). The task
  `v` that verifies has no merge on its line. `Inv` admits such a task: `Carried` reads only a verifying task's wait,
  and `OneMerge` reads lines, not states. The copy makes only a task that merges verify (`takeMerge`). As at most one
  task merges (`OneMerge`) and `m` runs at its gate, an invariant that every verifying task merges would close this
  call. No such invariant is in `Inv` or `Kept`.
* `attester_control` and `gate_control`: the same states with the verifying task done. The close reruns the done
  tester, which then waits for its join (M5), and every open task has a next move. So the verifying task alone makes
  the stall.
* `gate_breaks_verifyingMerges`, `engineMove_verifies` and `write_breaks_verifyingMerges`: that invariant
  (`VerifyingMerges`) is not kept by the engine writes as `EngineWrite` states them. `engineMove` admits the move of a
  task that does not merge into verifying, and `reviewWrite` and `unlisted` admit any state, so one fact from a state
  that keeps `Inv`, `Kept` and the invariant leaves `gate_stalls`' state.
-/

open Workflow Workflow.Progress Workflow.Progress.Close Workflow.Progress.Stalls Workflow.Progress.Close.Cx
  Workflow.Progress.Close.Residue

namespace Workflow.Witnesses.VerifyingRerunStall

set_option maxRecDepth 8192
set_option maxHeartbeats 4000000

/-! ## The statement the counterexamples refute -/

/-- `ProgressCloseWhole.close_progress` with `PassReadHead` in place of `Kept`: the reading of the close where `Kept`
has no part `verifyingGuardIdle`. -/
def CloseReadNoGuard : Prop :=
  ∀ (reaches : Notice → Prop) (s : State) («at» : Core.Time) (mid post : List Act), Inv s →
    Inv (runActs step (step s (NewSettle «at»)).1 mid) → Inv (closeFact step s «at» mid post) →
    Progress.CloseOK step «at» mid post s → PassReadHead (closeFact step s «at» mid post) →
    Excluded (closeFact step s «at» mid post) →
    (∀ t n, NoticeOwed (closeFact step s «at» mid post) t n → reaches n) →
    Progressing reaches (closeFact step s «at» mid post)

/-- A state that keeps `Inv` and `PassReadHead`, that the close at time 300 with no engine acts leaves as it is, that
holds no stall of `Excluded`, and that does not progress refutes `CloseReadNoGuard`. -/
theorem refutes_of {s : State} (hc : closeFact step s 300 [] [] = s) (hI : Inv s)
    (hX : Inv (runActs step (step s (NewSettle 300)).1 []))
    (h1 : IdsPositive (step s (NewSettle 300)).2)
    (h2 : IdsPositive (step (step s (NewSettle 300)).1 (NewAgentAvailable 300 (step s (NewSettle 300)).1.generation)).2)
    (hP : PassReadHead s) (hE : Excluded s) (hN : ¬ Progressing (fun _ => True) s) : ¬ CloseReadNoGuard := by
  intro h
  have hp := h (fun _ => True) s 300 [] [] hI hX (by rw [hc]; exact hI) (closeOK_nil h1 h2) (by rw [hc]; exact hP)
    (by rw [hc]; exact hE) (fun _ _ _ => trivial)
  rw [hc] at hp
  exact hN hp

/-! ## Reading the stalls of `Excluded` that are not decided -/

/-- `FinishedAttesterUncovered` is false where each finished attester that does not cover implements nothing and has
a ready join: these are the attesters the rerun and the rejoin take, which the predicate leaves out. -/
theorem not_finishedAttesterUncovered_of {s : State}
    (h : ∀ u ∈ s.tasks, u.line.any (fun step => step.attests) = true → attesterCovered s u = false →
      Finished u = true → implements u = false ∧ (joinInputs s.tasks u).2 = true) :
    ¬ FinishedAttesterUncovered s := by
  rintro ⟨_, u, _, -, hu, -, ha, -, -, hc, hf, -, -, hres⟩
  obtain ⟨hi, hj⟩ := h u hu ha hc hf
  rcases hres with h1 | h1
  · rw [hi] at h1; exact absurd h1 (by decide)
  · rw [hj] at h1; exact absurd h1 (by decide)

/-- `PullMovedAfterPass` is false where no task has a pull request of its own. -/
theorem not_pullMovedAfterPass_of {s : State} (h : ∀ t ∈ s.tasks, t.pullState = "") : ¬ PullMovedAfterPass s := by
  rintro ⟨t, ⟨ht, -, -⟩, -, -, -, hps, -⟩
  exact hps (h t ht)

/-- `AttestSettled` is false where an open attesting task has no read due, is not held by a verifying, and waits for
no task (the decidable test `WaitsForCases` is false of every task). -/
theorem not_attestSettled_of {s : State} {t : Task} (ht : t ∈ s.tasks) (hF : Finished t = false) (ha : Attesting t)
    (hR : ¬ ReadDue s t) (hV : ¬ HeldByVerifying s t) (hW : ∀ u ∈ s.tasks, ¬ WaitsForCases s t u) :
    ¬ AttestSettled s := fun h => by
  rcases h t ht hF ha with h1 | h1 | ⟨u, hw, -⟩
  · exact hR h1
  · exact hV h1
  · exact hW u (waitsFor_cases hw).1 (waitsFor_cases hw).2

/-- A state of three tasks progresses where each task, if open, has a next move. -/
theorem progressing_three {reaches : Notice → Prop} {s : State}
    (hl : s.tasks = [s.tasks.getD 0 default, s.tasks.getD 1 default, s.tasks.getD 2 default])
    (h0 : Finished (s.tasks.getD 0 default) = false → NextMove reaches s (s.tasks.getD 0 default))
    (h1 : Finished (s.tasks.getD 1 default) = false → NextMove reaches s (s.tasks.getD 1 default))
    (h2 : Finished (s.tasks.getD 2 default) = false → NextMove reaches s (s.tasks.getD 2 default)) :
    Progressing reaches s := by
  intro _ x ⟨hx, hF⟩
  rw [hl, List.mem_cons, List.mem_cons, List.mem_singleton] at hx
  rcases hx with rfl | rfl | rfl
  · exact h0 hF
  · exact h1 hF
  · exact h2 hF

/-- A state of four tasks progresses where each task, if open, has a next move. -/
theorem progressing_four {reaches : Notice → Prop} {s : State}
    (hl : s.tasks = [s.tasks.getD 0 default, s.tasks.getD 1 default, s.tasks.getD 2 default, s.tasks.getD 3 default])
    (h0 : Finished (s.tasks.getD 0 default) = false → NextMove reaches s (s.tasks.getD 0 default))
    (h1 : Finished (s.tasks.getD 1 default) = false → NextMove reaches s (s.tasks.getD 1 default))
    (h2 : Finished (s.tasks.getD 2 default) = false → NextMove reaches s (s.tasks.getD 2 default))
    (h3 : Finished (s.tasks.getD 3 default) = false → NextMove reaches s (s.tasks.getD 3 default)) :
    Progressing reaches s := by
  intro _ x ⟨hx, hF⟩
  rw [hl, List.mem_cons, List.mem_cons, List.mem_cons, List.mem_singleton] at hx
  rcases hx with rfl | rfl | rfl | rfl
  · exact h0 hF
  · exact h1 hF
  · exact h2 hF
  · exact h3 hF

/-! ## The finished attester's call (`ProgressCloseSettle.lean:1375`) -/

/-- Task `u` tests `t`, implements nothing, and is done, joined at `t`'s old head `h0`. -/
def staleDoneTester : Task :=
  { (default : Task) with
    id := "u", line := [testStep], «at» := 1, state := TaskDone, needs := ["t"], passedHead := "hu",
    joinedHead := "hu", joinedInputs := [{ key := "t", head := "h0" }] }

/-- `t` passed at `h1` (`Residue.passedInput`); `u`'s evidence passes `t` at `h0`, older than `t`'s passed head, with a
read head; the merge task `m` took its merge and verifies (`Residue.verifyingM`). -/
def attesterHeld : State :=
  { (default : State) with
    attests := true, tasks := [passedInput, staleDoneTester, verifyingM], runningAgentsKnown := true,
    runs := [ran "t" Implementer "i" 1 1],
    evidence := [{ (default : Attestation) with
      task := "t", attester := "u", position := 1, sourceHead := "h0", readHead := "ru", verdict := VerdictPass }] }

/-- `u` needs `t`. -/
def heldRank (x : String) : Nat := if x = "u" then 1 else 0

theorem attester_excluded : Excluded attesterHeld :=
  ⟨by decide +kernel, by decide +kernel, not_finishedAttesterUncovered_of (by decide +kernel), by decide +kernel,
    not_pullMovedAfterPass_of (by decide +kernel), by decide +kernel, by decide +kernel, by decide +kernel,
    by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel⟩

/-- **The finished attester's call, while the merge task verifies.** `t`'s attestation reaches `u`, which does not
cover `t`, so `taskAttested` is false and the settle's finish skips `t`. The rerun would rejoin `u`: it is done,
implements nothing, its join is ready and its own evidence is stale (`RerunsUnguarded`). But `rerunsDone` is false
while `m` verifies. No rejoin of the settle reads a done task. `rejoinAttester` skips `t`, which implements, and
`returnLacking` does not return `t`: its read stands and lacks nothing. So the close leaves the state as it is.
`t` has no next move. Its read stands. No verifying holds it: its wait is empty and it passed. It waits for no task:
`u` is finished and neither verifies nor waits for a verifying (`WaitsFor.verifyingAttester`), the one input of `u`'s
attestation is `t`, which passed (`WaitsFor.throughFinished` needs one that has not passed), and `m` attests nothing.
`VerifyingGuardIdle` is false, through `u`. -/
theorem attester_stalls :
    closeFact step attesterHeld 300 [] [] = attesterHeld ∧ Inv attesterHeld ∧ PassReadHead attesterHeld ∧
      Progress.CloseOK step 300 [] [] attesterHeld ∧ VerifyingStands attesterHeld ∧ Excluded attesterHeld ∧
      ¬ VerifyingGuardIdle attesterHeld ∧ RerunsUnguarded attesterHeld staleDoneTester ∧
      rerunsDone attesterHeld staleDoneTester = false ∧ attesterCovered attesterHeld staleDoneTester = false ∧
      merges verifyingM = true ∧ ¬ AttestSettled attesterHeld ∧ ¬ Progressing (fun _ => True) attesterHeld := by
  have hW : ∀ u ∈ attesterHeld.tasks, ¬ WaitsForCases attesterHeld passedInput u := by decide +kernel
  refine ⟨by decide +kernel, by inv_dec heldRank, by decide +kernel, closeOK_nil (by decide +kernel) (by decide +kernel),
    by unfold VerifyingStands; decide +kernel, attester_excluded, by decide +kernel, by decide +kernel,
    by decide +kernel, by decide +kernel, by decide +kernel,
    not_attestSettled_of (by decide +kernel) (by decide +kernel) (by decide +kernel) (by decide +kernel)
      (by decide +kernel) hW, ?_⟩
  exact not_progressing_of (t := passedInput) (by decide +kernel) (by decide +kernel) (by decide +kernel)
    (stuck_of (by decide +kernel) (by decide +kernel) (by decide +kernel) (by decide +kernel) hW (by decide +kernel) _)

/-- **`CloseReadNoGuard` is false at the finished attester's call.** -/
theorem attester_refutes : ¬ CloseReadNoGuard := by
  obtain ⟨hc, hI, hP, -, -, hE, -, -, -, -, -, -, hN⟩ := attester_stalls
  exact refutes_of hc hI (by inv_dec heldRank) (by decide +kernel) (by decide +kernel) hP hE hN

/-- `attesterHeld` with the merge task `m` done (`Residue.doneM`). -/
def attesterFree : State := { attesterHeld with tasks := [passedInput, staleDoneTester, doneM] }

/-- **The control of the finished attester's call.** As `attester_stalls` with `m` done: no task verifies, so
`rerunsDone` takes `u`. The close rejoins `u`, which waits for its join (M5), and `t` waits for `u`, open and not
covering `t` (M6, `WaitsFor.attester`): every open task of the result has a next move. -/
theorem attester_control :
    Inv attesterFree ∧ PassReadHead attesterFree ∧ Progress.CloseOK step 300 [] [] attesterFree ∧
      rerunsDone attesterFree staleDoneTester = true ∧
      ((closeFact step attesterFree 300 [] []).tasks.getD 1 default).state = TaskRunning ∧
      ((closeFact step attesterFree 300 [] []).tasks.getD 1 default).wait = WaitJoin ∧
      ∀ reaches, Progressing reaches (closeFact step attesterFree 300 [] []) := by
  refine ⟨by inv_dec heldRank, by decide +kernel, closeOK_nil (by decide +kernel) (by decide +kernel),
    by decide +kernel, by decide +kernel, by decide +kernel, fun reaches => ?_⟩
  have hu : NextMove reaches (closeFact step attesterFree 300 [] [])
      ((closeFact step attesterFree 300 [] []).tasks.getD 1 default) :=
    NextMove.join (by decide +kernel) (by decide +kernel)
  refine progressing_three (by decide +kernel) (fun _ => ?_) (fun _ => hu) (fun hF => absurd hF (by decide +kernel))
  exact NextMove.waitsOn (by decide +kernel)
    (WaitsFor.attester (x := ((closeFact step attesterFree 300 [] []).tasks.getD 0 default).id)
      (Rows.getD_mem (by decide +kernel)) (by decide +kernel) (by decide +kernel) AttestReach.self
      (by decide +kernel) (by decide +kernel) (by decide +kernel)) hu

/-! ## The merge's gate call (`ProgressCloseSettle.lean:1532`) -/

/-- Task `v` implements and verifies; its line holds no merge. -/
def verifyingImpl : Task :=
  { (default : Task) with
    id := "v", line := [implStep], «at» := 1, state := TaskVerifying, passedHead := "hv", joinedHead := "hv" }

/-- Task `u` tests `t`, implements nothing, and is done; it holds no evidence of `t`. -/
def gateDoneTester : Task :=
  { (default : Task) with
    id := "u", line := [testStep], «at» := 1, state := TaskDone, needs := ["t"], passedHead := "hu",
    joinedHead := "hu" }

/-- `Stalls.gateDeadlock` with `t` done (`Residue.doneGateInput`), `m` waiting at its gate with its read standing and
its evidence of `t` current (`Residue.gateMergeRead`, as `Residue.gateHeld`), the done tester `u` of `t`, and `v`, which
verifies. -/
def gateVerifying : State :=
  { gateDeadlock with
    tasks := [doneGateInput, gateMergeRead, gateDoneTester, verifyingImpl],
    runs := [ran "m" Reviewer "r" 1 2],
    evidence := [{ (default : Attestation) with
      task := "t", attester := "m", position := 1, sourceHead := "h1", readHead := "hm", verdict := VerdictPass }] }

/-- `m` and `u` need `t`. -/
def gateVRank (x : String) : Nat := if x = "m" ∨ x = "u" then 1 else 0

theorem gate_excluded : Excluded gateVerifying :=
  ⟨by decide +kernel, by decide +kernel, not_finishedAttesterUncovered_of (by decide +kernel), by decide +kernel,
    not_pullMovedAfterPass_of (by decide +kernel), by decide +kernel, by decide +kernel, by decide +kernel,
    by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel⟩

/-- **The merge's gate call, while a task that does not merge verifies.** `m` merges, runs at its gate, and every
other task is finished. `u` is done, implements nothing and holds no evidence of `t`, so its own evidence is stale and
it holds the gate (`gateInputBlocked`). Its join is ready, so the stall is not `GateHeldStale`, and the rerun would
rejoin `u`, but `rerunsDone` is false while `v` verifies. `m`'s read stands, its evidence of `t` is current and its
review stands, so the settle neither rejoins nor returns it. So the close leaves the state as it is. `m` has no next
move: its read stands, no verifying holds it, and it waits for no task. Every other task is finished, so the gate's
`WaitsFor` edge has no task. `u` neither verifies nor waits for a verifying, and `m`'s attestation reads only `t`.
`VerifyingGuardIdle` is false: `m` runs while `v` verifies. -/
theorem gate_stalls :
    closeFact step gateVerifying 300 [] [] = gateVerifying ∧ Inv gateVerifying ∧ PassReadHead gateVerifying ∧
      Progress.CloseOK step 300 [] [] gateVerifying ∧ VerifyingStands gateVerifying ∧ Excluded gateVerifying ∧
      ¬ VerifyingGuardIdle gateVerifying ∧ merges gateMergeRead = true ∧ merges verifyingImpl = false ∧
      gateInputBlocked gateVerifying gateDoneTester = true ∧
      (joinInputs gateVerifying.tasks gateDoneTester).2 = true ∧ rerunsDone gateVerifying gateDoneTester = false ∧
      ¬ AttestSettled gateVerifying ∧ ¬ Progressing (fun _ => True) gateVerifying := by
  have hW : ∀ u ∈ gateVerifying.tasks, ¬ WaitsForCases gateVerifying gateMergeRead u := by decide +kernel
  refine ⟨by decide +kernel, by inv_dec gateVRank, by decide +kernel, closeOK_nil (by decide +kernel) (by decide +kernel),
    by unfold VerifyingStands; decide +kernel, gate_excluded, by decide +kernel, by decide +kernel, by decide +kernel,
    by decide +kernel, by decide +kernel, by decide +kernel,
    not_attestSettled_of (by decide +kernel) (by decide +kernel) (by decide +kernel) (by decide +kernel)
      (by decide +kernel) hW, ?_⟩
  exact not_progressing_of (t := gateMergeRead) (by decide +kernel) (by decide +kernel) (by decide +kernel)
    (stuck_of (by decide +kernel) (by decide +kernel) (by decide +kernel) (by decide +kernel) hW (by decide +kernel) _)

/-- **`CloseReadNoGuard` is false at the merge's gate call.** -/
theorem gate_refutes : ¬ CloseReadNoGuard := by
  obtain ⟨hc, hI, hP, -, -, hE, -, -, -, -, -, -, -, hN⟩ := gate_stalls
  exact refutes_of hc hI (by inv_dec gateVRank) (by decide +kernel) (by decide +kernel) hP hE hN

/-- `gateVerifying` with `v` done. -/
def gateFree : State :=
  { gateVerifying with tasks := [doneGateInput, gateMergeRead, gateDoneTester, { verifyingImpl with state := TaskDone }] }

/-- **The control of the merge's gate call.** As `gate_stalls` with `v` done: no task verifies, so `rerunsDone` takes
`u`. The close rejoins `u`, which waits for its join (M5), and `m` waits at its gate for `u`, now open (M6,
`WaitsFor.gate`): every open task of the result has a next move. -/
theorem gate_control :
    Inv gateFree ∧ PassReadHead gateFree ∧ Progress.CloseOK step 300 [] [] gateFree ∧
      rerunsDone gateFree gateDoneTester = true ∧
      ((closeFact step gateFree 300 [] []).tasks.getD 2 default).state = TaskRunning ∧
      ((closeFact step gateFree 300 [] []).tasks.getD 2 default).wait = WaitJoin ∧
      ∀ reaches, Progressing reaches (closeFact step gateFree 300 [] []) := by
  refine ⟨by inv_dec gateVRank, by decide +kernel, closeOK_nil (by decide +kernel) (by decide +kernel),
    by decide +kernel, by decide +kernel, by decide +kernel, fun reaches => ?_⟩
  have hu : NextMove reaches (closeFact step gateFree 300 [] [])
      ((closeFact step gateFree 300 [] []).tasks.getD 2 default) :=
    NextMove.join (by decide +kernel) (by decide +kernel)
  refine progressing_four (by decide +kernel) (fun hF => absurd hF (by decide +kernel)) (fun _ => ?_) (fun _ => hu)
    (fun hF => absurd hF (by decide +kernel))
  exact NextMove.waitsOn (by decide +kernel)
    (WaitsFor.gate (by decide +kernel) (by decide +kernel) (Rows.getD_mem (by decide +kernel)) (by decide +kernel)
      (by decide +kernel)) hu

/-! ## "A task that verifies merges": the engine writes do not keep it

An invariant that every task that verifies merges would close the merge's gate call (with `FixRel.oneMerge`, the
running merge task is the one task that merges, so no task verifies). The copy's core makes a task verify only in
`takeMerge`, at a step whose phase is `Merging` (`Step.lean:244-245`). But three constructors of `EngineWrite` admit a
write that makes a task that does not merge verify, so no proof over every engine write exists with the constructors
as they are:
- `engineMove` asks of the moved task `isDone t = true ∧ t.wait = ""` (or a running task at a step), the same id and
  the same line. Its docstring names the take of a merge into verifying, but `isDone` holds of a verifying task
  whatever its line, so the constructor does not ask that the task merges (`engineMove_verifies`).
- `reviewWrite` and `unlisted` admit any state.
`write_breaks_verifyingMerges` is one fact of one such write from `gateFree`, which keeps `Inv`, `Kept` and the
invariant, to `gate_stalls`' state, which the close leaves as it is and which breaks the invariant. -/

/-- Every task that verifies merges: its line holds a merge step. -/
def VerifyingMerges (s : State) : Prop := ∀ t ∈ s.tasks, t.state = TaskVerifying → merges t = true

instance (s : State) : Decidable (VerifyingMerges s) := by unfold VerifyingMerges; infer_instance

/-- **`gate_stalls`' state breaks `VerifyingMerges`**: `v` verifies and its line holds no merge. -/
theorem gate_breaks_verifyingMerges : ¬ VerifyingMerges gateVerifying := by decide +kernel

/-- **`engineMove` admits the move of a task that does not merge into verifying**: `v` of `gateFree`, done, moved to
verifying with the same id and line, waiting for nothing. The move leaves `gateVerifying`. As `v` is finished, the
write owes no start and gives the start owed at `v`'s place (`("v", 1)`), which no fact here owes. -/
theorem engineMove_verifies : EngineWrite gateFree gateVerifying [] [("v", 1)] := by
  have h := EngineWrite.engineMove gateFree 3 verifyingImpl (by decide +kernel) (by decide +kernel)
    (by decide +kernel) (by decide +kernel)
  have hw : withTask gateFree 3 verifyingImpl = gateVerifying := by decide +kernel
  have hQ : (if Finished verifyingImpl = true then [] else [(verifyingImpl.id, verifyingImpl.«at»)]) =
      ([] : List (String × Int64)) := by decide +kernel
  have hR : (if Finished verifyingImpl = true then
      [((gateFree.tasks.getD 3 default).id, (gateFree.tasks.getD 3 default).«at»)] else []) =
      [("v", (1 : Int64))] := by decide +kernel
  rw [hw, hQ, hR] at h
  exact h

/-- One fact of one engine write `s'`, its close with no engine acts. -/
theorem factActs_write {s s' : State} {tm : Core.Time} {Q R : List (String × Int64)} (hw : EngineWrite s s' Q R)
    (hq : ((([] : List (String × Int64)) ++ Q).filter fun p => p ∉ R) = []) (hc : Progress.Contract s')
    (hn : NoHolds s') (ho : Occupants s') (hM : Progress.CloseOK step tm [] [] s') :
    FactActs step tm [] [] s [] [Act.write s'] :=
  (⟨trivial, Q, R, hw, hc, hn, ho, hq, hM⟩ : (fun (_ : State) (_ : Act) => True) s (Act.write s') ∧
    ∃ Q R, EngineWrite s s' Q R ∧ Progress.Contract s' ∧ NoHolds s' ∧ Occupants s' ∧
      ((([] : List (String × Int64)) ++ Q).filter fun p => p ∉ R) = [] ∧ Progress.CloseOK step tm [] [] s')

/-- **No fact keeps `VerifyingMerges` with `EngineWrite` as it is.** `gateFree` keeps `Inv`, `Kept` and
`VerifyingMerges` (no task verifies). The write to `gate_stalls`' state is an `engineMove`, and also a `reviewWrite`
and an `unlisted`; through `engineMove` it meets the contract on acts, and the close leaves its state as it is, so the
fact's result is `gateVerifying`, where `v` verifies and does not merge. -/
theorem write_breaks_verifyingMerges :
    Inv gateFree ∧ Progress.Kept gateFree ∧ VerifyingMerges gateFree ∧
      EngineWrite gateFree gateVerifying [] [("v", 1)] ∧ EngineWrite gateFree gateVerifying [] [] ∧
      EngineWrite gateFree gateVerifying [] [] ∧ FactActs step 300 [] [] gateFree [] [Act.write gateVerifying] ∧
      factOf step gateFree [Act.write gateVerifying] 300 [] [] = gateVerifying ∧
      ¬ VerifyingMerges (factOf step gateFree [Act.write gateVerifying] 300 [] []) := by
  have hf : factOf step gateFree [Act.write gateVerifying] 300 [] [] = gateVerifying := by decide +kernel
  refine ⟨by inv_dec gateVRank, by decide +kernel, by decide +kernel, engineMove_verifies,
    EngineWrite.reviewWrite _ _, EngineWrite.unlisted _ _,
    factActs_write engineMove_verifies (by decide +kernel) (by contract_dec gateVRank) (by decide +kernel)
      (by decide +kernel) (closeOK_nil (by decide +kernel) (by decide +kernel)), hf, ?_⟩
  rw [hf]
  exact gate_breaks_verifyingMerges

/-- info: 'Workflow.Witnesses.VerifyingRerunStall.attester_stalls' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms attester_stalls
/-- info: 'Workflow.Witnesses.VerifyingRerunStall.attester_refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms attester_refutes
/-- info: 'Workflow.Witnesses.VerifyingRerunStall.attester_control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms attester_control
/-- info: 'Workflow.Witnesses.VerifyingRerunStall.gate_stalls' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms gate_stalls
/-- info: 'Workflow.Witnesses.VerifyingRerunStall.gate_refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms gate_refutes
/-- info: 'Workflow.Witnesses.VerifyingRerunStall.gate_control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms gate_control
/-- info: 'Workflow.Witnesses.VerifyingRerunStall.gate_breaks_verifyingMerges' does not depend on any axioms -/
#guard_msgs in #print axioms gate_breaks_verifyingMerges
/-- info: 'Workflow.Witnesses.VerifyingRerunStall.engineMove_verifies' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms engineMove_verifies
/--
info: 'Workflow.Witnesses.VerifyingRerunStall.write_breaks_verifyingMerges' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms write_breaks_verifyingMerges

end Workflow.Witnesses.VerifyingRerunStall

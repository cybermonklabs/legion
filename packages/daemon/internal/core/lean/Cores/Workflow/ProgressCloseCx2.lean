import Cores.Workflow.ProgressClose
import Cores.Workflow.ProgressWhole

/-!
# Five configurations the close leaves with no next move (INFRA-6532)

`CloseProgress step` (`ProgressWhole.lean`) is false over today's copy. `ProgressClose.lean` names each configuration of
the close's result that has no next move (`Excluded`). This file builds a counterexample for five of them. Each has the
shape: the state `s` keeps the invariant (`Inv`), the close with no engine acts between its events (`closeFact step s 5
[]`, `mid = []`: `Settle`, then `AgentAvailable`) keeps it and meets its contract (`CloseOK step 5 [] s`: both events
mint ids above 0), the named configuration holds of the close's result, and the issue, which wants agents, does not
progress there.

Three of them come from the order of the passes in the settle (`settle`, `Step.lean:926-929`). `settleAttestations`
finishes first (`finishAttested`, `Step.lean:454`), takes the snapshot `settled` (`Step.lean:455`), and reads each task's
readiness on that snapshot (`Step.lean:458`). A move later in the same loop (`moveOn`, `Step.lean:486`) can pass a task
that another task needs. That other task is then not finished (`FinishOwed`), not rejoined (`StaleJoinUnrejoined`), or
not released from its wait (`AttestationReleasable`), and `returnLacking` (`Step.lean:912-923`) does not cover these
cases. One more settle acts on each of them (`settle_again`), but no next move leads to one. Each of the three comes from
an applied fact, and the state before that fact progresses (`fact_finishOwed`, `fact_staleJoinUnrejoined`,
`fact_attestationReleasable`). The fact is an own pull-request event that passes an implementation input. That event
runs no settle of its own (`pullRequestEvent`, `Step.lean:490-517`), so the close's settle sees the pass first.

The other two are not orderings. No pass of the settle handles them, and the close changes no task (`close_static`):
`MissingAttestationHead` (an attestation that arrived after the join) and `HeadsRecorded` (an input that passed with no
head).

* `cx_finishOwed`, `fact_finishOwed`: a need that stands as on main passes in the close's settle after the finish.
* `cx_staleJoinUnrejoined`, `fact_staleJoinUnrejoined`: the same pass leaves a join stale after the settle's rejoin check.
* `cx_attestationReleasable`, `fact_attestationReleasable`: the same pass leaves a failed tester waiting after the
  settle has read its wait.
* `cx_missingAttestationHead`: a tester's join lacks the head another attester read.
* `cx_headsRecorded`: a need passed at no commit and with no pull request.
* `settle_again`, `close_static`: the controls that tell an ordering from a static configuration.
* `closeProgress_false_ordering`: `¬ CloseProgress step`, from `cx_finishOwed`.
* `factKeepsProgress_false_ordering`: `¬ FactKeepsProgress step`, from `fact_finishOwed`.
-/

namespace Workflow
namespace Progress
namespace Close
namespace CxOrdering

/-! ## Deciding the statement's parts -/

instance heldStartExists (s : State) (t : Task) : Decidable (∃ i, HeldStart s t i) :=
  decidable_of_iff (∃ i, i < s.agentWaiters.length ∧ HeldStart s t i)
    ⟨fun ⟨i, _, h⟩ => ⟨i, h⟩, fun ⟨i, h⟩ => ⟨i, h.1, h⟩⟩

instance (u : Task) : Decidable (Rows.ImplementsAtSteps u) := by unfold Rows.ImplementsAtSteps; infer_instance
instance (s : State) : Decidable (Rows.Contract s) := by unfold Rows.Contract; infer_instance
instance (s : State) : Decidable (OneMerge s) := by unfold OneMerge; infer_instance
instance (s : State) : Decidable (OwesApart s) := by unfold OwesApart; infer_instance
instance (s : State) : Decidable (EntriesBelow s) := by unfold EntriesBelow; infer_instance
instance (s : State) : Decidable (RunsApart s) := by unfold RunsApart; infer_instance
instance (s : State) (o : Owe) : Decidable (StartMatches s o) := by unfold StartMatches; infer_instance
instance (s : State) (e : Event) : Decidable (HandOffNotStale s e) := by unfold HandOffNotStale; infer_instance
instance (s : State) (e : Event) : Decidable (EventOK s e) := by unfold EventOK; infer_instance
instance (l : List Effect) : Decidable (IdsPositive l) := by unfold IdsPositive; infer_instance
instance (s : State) (t : Task) : Decidable (IdleCarried s t) := by unfold IdleCarried; infer_instance
instance (s : State) (t : Task) : Decidable (Carried s t) := by unfold Carried; infer_instance
instance (P : List (String × Int64)) (s : State) : Decidable (Ledger P s) := by unfold Ledger; infer_instance
instance (s : State) : Decidable (Occupants s) := by unfold Occupants; infer_instance
instance (s : State) : Decidable (NoHolds s) := by unfold NoHolds; infer_instance
instance (s : State) (t : Task) : Decidable (OpenTask s t) := by unfold OpenTask; infer_instance
instance (s : State) (t : Task) : Decidable (OpenAttesting s t) := by unfold OpenAttesting; infer_instance
instance (s : State) (t : Task) : Decidable (WorkUnstood s t) := by unfold WorkUnstood; infer_instance
instance (s : State) (t : Task) : Decidable (GateOpens s t) := by unfold GateOpens; infer_instance
instance (s : State) : Decidable (FinishOwed s) := by unfold FinishOwed; infer_instance
instance (s : State) : Decidable (StaleJoinUnrejoined s) := by unfold StaleJoinUnrejoined; infer_instance
instance (s : State) : Decidable (AttestationReleasable s) := by unfold AttestationReleasable; infer_instance

/-- `Inv` of a concrete state: the needs are acyclic under the rank `r`, and every other part is decided. -/
macro "inv_dec " r:term : tactic =>
  `(tactic| (unfold Inv; exact ⟨by unfold Contract; refine ⟨?_, ?_, ?_, ⟨$r, ?_⟩, ?_⟩ <;> decide +kernel,
    by decide +kernel, by decide +kernel, by decide +kernel⟩))

/-- The close with no engine acts between its events (`mid = []`) meets its contract where its `Settle` and its
`AgentAvailable` each mint ids above 0. -/
theorem closeOK_nil {s : State} {tm : Core.Time} (h1 : IdsPositive (step s (NewSettle tm)).2)
    (h2 : IdsPositive (step (step s (NewSettle tm)).1 (NewAgentAvailable tm (step s (NewSettle tm)).1.generation)).2) :
    CloseOK step tm [] s :=
  ⟨h1, rfl, h2⟩

/-! ## Reading progress -/

/-- An issue that wants agents with an open task that has no next move does not progress. -/
theorem not_progressing_at {reaches : Notice → Prop} {s : State} {t : Task} (hout : s.outOfWorkflow = false)
    (ho : OpenTask s t) (h : ¬ NextMove reaches s t) : ¬ Progressing reaches s :=
  fun hp => h (hp hout t ho)

/-- The state before each of the three facts progresses: `w` stands idle at its implementation, whose report was taken
while the pull request stood at another head (M7, `pullRequestElsewhere`); `u` waits for `w` to pass (M6), and `t`
waits for `u` (M6). -/
theorem pre_progressing {s : State} {w u t : Task} (hs : s.tasks = [w, u, t]) (hwI : Idle w)
    (hwP : phaseAt w = Implementing) (hwT : ReportTaken s w) (huA : Attesting u) (huW : WaitsFor s u w)
    (htA : Attesting t) (htW : WaitsFor s t u) : Progressing (fun _ => True) s := by
  have mw : NextMove (fun _ => True) s w :=
    NextMove.notice _ (NoticeOwed.pullRequestElsewhere hwI hwP hwT) trivial
  have mu : NextMove (fun _ => True) s u := NextMove.waitsOn huA huW mw
  have mt : NextMove (fun _ => True) s t := NextMove.waitsOn htA htW mu
  intro _ x hx
  have hm := hx.1
  rw [hs] at hm
  simp only [List.mem_cons, List.not_mem_nil, or_false] at hm
  rcases hm with rfl | rfl | rfl
  · exact mw
  · exact mu
  · exact mt

/-! ## The steps -/

def implStep : LineStep :=
  { (default : LineStep) with phase := Implementing, role := Implementer, claim := "i", implements := true }

def testStep : LineStep :=
  { (default : LineStep) with phase := Testing, role := Tester, claim := "q", attests := true }

def reviewStep : LineStep := { (default : LineStep) with phase := Reviewing, role := Reviewer, claim := "r" }

/-! ## The three orderings: one history, three dependents

The plan attests. `w` implements. `u` tests `w`, so it needs `w` and implements nothing. The third task `t` needs `u`, so
its implementation input is `w` (`implementationInputs` walks through `u`). The state before the fact (`pre`) stands
for this history, which is argued here and not proved: `u` passed at `hu`, `t` joined it, and `w` was done; a
re-admission came before the read of `u`'s own head was answered, so the settle rejoined `u` (`rejoinsUnread`,
`Step.lean:896-897`); `u` ran its test again and failed `w` at `hw`, so it waits for its attestation (`returnAttested`,
`Step.lean:357-374`, the only wait for attestation of a task that does not merge) and `w` went back to its
implementation step (`returnInputs`); then the own pull requests of `u` and `w` merged to main; and `w`'s implementer
completed again at the same head `hw` while the issue's pull request stood at another head (the report is taken, M7).
Each settle since then left `u` waiting, because `w` did not pass (`Step.lean:467`). The fact is the pull request's
event at `hw`. It passes `w` at `hw`, so `t`'s join stays current (`pullRequestEvent`'s `moveOn`, `Step.lean:513`), and
it settles nothing. The close's `settleAttestations` finishes first, while `u` still waits, and then moves `u` on: `u`'s
row failed, but its own pull request merged to main, so it is not rejoined (`Step.lean:475`). `u` passes and stands as
on main (`inputDone`). Its own attestation of `w` failed and is never asked again, which is why `w` stands as on main
too: otherwise `w` would be left with no move as well (the finding `FinishedAttesterUncovered`). -/

/-- `w` at its implementation step, its run open, its own pull request merged to main. -/
def w0 : Task := { (default : Task) with
  id := "w", line := [implStep], «at» := 1, state := TaskRunning,
  passedHead := "hw", joinedHead := "hw", joinedInputs := [{ key := "head:w", head := "hw" }],
  pullState := PullRequestMerged, pullHead := "hw" }

/-- `u` waits for its attestation at its test step. The join of its rejoin was answered at `joined`, and its own pull
request merged to main. -/
def u0 (joined : String) : Task := { (default : Task) with
  id := "u", line := [testStep], «at» := 1, state := TaskRunning, wait := WaitAttestation, needs := ["w"],
  passedHead := "hu", joinedHead := joined, joinedInputs := [{ key := "w", head := "hw" }],
  pullState := PullRequestMerged, pullHead := joined }

/-- `w`'s implementer completed at `hw`. -/
def wRow : Row := { (default : Row) with
  task := "w", place := 1, role := Implementer, claim := "i", commit := "hw", completed := 2 }

/-- `u`'s tester failed. -/
def uRow : Row := { (default : Row) with
  task := "u", place := 1, role := Tester, claim := "q", commit := "hu", verdict := VerdictFail, completed := 3 }

/-- `u` attested `w` at `hw` failing. -/
def uFails : Attestation := { (default : Attestation) with
  task := "w", attester := "u", position := 1, entry := 2, sourceHead := "hw", readHead := "ru",
  verdict := VerdictFail }

/-- `w`'s run at its implementation step. -/
def wRun : Run := { (default : Run) with
  task := "w", place := 1, role := Implementer, claim := "i", entry := 1, given := true }

/-- `u`'s run at its test step. -/
def uRun : Run := { (default : Run) with
  task := "u", place := 1, role := Tester, claim := "q", entry := 2, given := true }

/-- The state before the fact, with the dependent `t`, its rows and its evidence. -/
def pre (joined : String) (t : Task) (rows : List Row) (evidence : List Attestation) : State :=
  { (default : State) with
    attests := true, tasks := [w0, u0 joined, t], rows := [wRow, uRow] ++ rows, evidence := evidence ++ [uFails],
    pullRequest := { (default : PullRequest) with state := PullRequestOpen, head := "hw" },
    runs := [wRun, uRun],
    runningAgentsKnown := true,
    openRuns := [{ generation := 0, task := "w", place := 1, role := Implementer, claim := "i", entry := 1,
                   retroOpen := false }] }

/-- The issue's own pull request's event at `hw`, for `w`. -/
def passes : Event := NewPullRequest 4 {
  task := "w", own := true, tells := false,
  pullRequest := { (default : PullRequest) with state := PullRequestOpen, head := "hw" } }

/-- The rank of the needs `t → u → w`. -/
def rank3 (x : String) : Nat := if x = "t" then 2 else if x = "u" then 1 else 0

/-! ### `FinishOwed` -/

/-- `t` implements and passed, its join current at `u`'s and `w`'s passed heads, its own head read. -/
def tA : Task := { (default : Task) with
  id := "t", line := [implStep], «at» := 1, state := TaskPassed, needs := ["u"],
  passedHead := "h", joinedHead := "h",
  joinedInputs := [{ key := "head:t", head := "h" }, { key := "u", head := "hu" }, { key := "w", head := "hw" }] }

def sA0 : State := pre "hu" tA [] []

/-- The state the fact's event leaves, which the close settles. -/
def sA : State := (step sA0 passes).1

/-- **Finding `FinishOwed`, an ordering inside the settle that a fact reaches (a copy defect).** In `sA`, `w` has just
passed at `hw`. `u` waits for its attestation, its test failed, and its own pull request merged to main. `t` implements
and passed, its join current. The close's `finishAttested` runs first and does not finish `t`, because its need `u` is
not done (`Attest.lean:762-763`). The loop then moves `u` on (`Step.lean:475, 486`), and `u` stands as on main.
`returnLacking` does not return `t`: the read of its head lacks nothing (`readLacksInput`, `Attest.lean:710-712`).
So `t` passed and meets every condition of the finish, and nothing finishes it until another fact settles. `u` and `w`
are finished, so `t` waits for no task (M6), its own head's read stands (no M4), and it has no next move.
`fact_finishOwed` gives the fact that reaches `sA`. -/
theorem cx_finishOwed :
    Inv sA ∧ Inv (closeFact step sA 5 []) ∧ CloseOK step 5 [] sA ∧
      FinishOwed (closeFact step sA 5 []) ∧ ¬ Progressing (fun _ => True) (closeFact step sA 5 []) := by
  refine ⟨by inv_dec rank3, by inv_dec rank3, closeOK_nil (by decide +kernel) (by decide +kernel), by decide +kernel,
    ?_⟩
  exact not_progressing_at (t := (closeFact step sA 5 []).tasks.getD 2 default) (by decide +kernel)
    (by decide +kernel)
    (not_nextMove (by decide +kernel) (by decide +kernel) (by decide +kernel) (by decide +kernel) (by decide +kernel))

/-- **The fact that reaches `FinishOwed`.** `sA0` keeps the invariant and progresses (`pre_progressing`), and the close
with no engine acts leaves its tasks as they are, because `w` has not passed. The fact, the pull request's event at
`hw` (`passes`), with that close meets the contract on a fact's acts (`FactActs`). After it, the issue does not
progress. -/
theorem fact_finishOwed :
    Inv sA0 ∧ Progressing (fun _ => True) sA0 ∧ (closeFact step sA0 5 []).tasks = sA0.tasks ∧
      FactActs step 5 [] sA0 [] [.event passes] ∧
      FinishOwed (factOf step sA0 [.event passes] 5 []) ∧
      ¬ Progressing (fun _ => True) (factOf step sA0 [.event passes] 5 []) := by
  refine ⟨by inv_dec rank3, ?_, by decide +kernel, ?_, cx_finishOwed.2.2.2.1, cx_finishOwed.2.2.2.2⟩
  · exact pre_progressing (w := w0) (u := u0 "hu") (t := tA) rfl (by decide +kernel) (by decide +kernel)
      (by decide +kernel) (by decide +kernel)
      (WaitsFor.input (by decide +kernel) (by decide +kernel) (Or.inl (by decide +kernel)) (by decide +kernel))
      (by decide +kernel) (WaitsFor.need (by decide +kernel) (by decide +kernel) (by decide +kernel))
  · simp only [FactActs, ActsOK, CloseOK]
    decide +kernel

/-! ### `StaleJoinUnrejoined` -/

/-- `t` tests `w`, implements nothing, and passed. Its join holds `u`'s and `w`'s passed heads, and its own head read
stands. It has no `work:u` input: `u`'s join was answered at `hj` after `t` joined. -/
def tB : Task := { (default : Task) with
  id := "t", line := [testStep], «at» := 1, state := TaskPassed, needs := ["u"],
  passedHead := "h", joinedHead := "h",
  joinedInputs := [{ key := "head:t", head := "h" }, { key := "u", head := "hu" }, { key := "w", head := "hw" }] }

/-- `t` attested `w` at `hw` passing. -/
def tPasses : Attestation := { (default : Attestation) with
  task := "w", attester := "t", position := 1, entry := 3, sourceHead := "hw", readHead := "rt",
  verdict := VerdictPass }

def sB0 : State := pre "hj" tB [] [tPasses]

def sB : State := (step sB0 passes).1

/-- **Finding `StaleJoinUnrejoined`, an ordering inside the settle that a fact reaches (a copy defect).** This is
`sA` with `t` a tester that implements nothing. `u`'s rejoin was answered at the merged head `hj`, so `u`'s joined head
is no longer its passed head `hu`. In the close's loop, `t` is not rejoined, because its join is not ready on `settled`:
`u` still waits there (`Step.lean:458, 461-465`). The same loop then moves `u` on, which makes `t`'s join ready. That
join now also takes `work:u` at `hj` (`joinInputs`, `Attest.lean:119-120`), which `t`'s join does not hold, so the
join is stale. `returnLacking` rejoins only a task that cannot be read (`rejoinsUnread`), and `t`'s own head's read
stands. So `t` stays passed and nothing rejoins it until another fact settles. `u` and `w` are finished, so `t` has no
next move. `fact_staleJoinUnrejoined` gives the fact that reaches `sB`. -/
theorem cx_staleJoinUnrejoined :
    Inv sB ∧ Inv (closeFact step sB 5 []) ∧ CloseOK step 5 [] sB ∧
      StaleJoinUnrejoined (closeFact step sB 5 []) ∧ ¬ Progressing (fun _ => True) (closeFact step sB 5 []) := by
  refine ⟨by inv_dec rank3, by inv_dec rank3, closeOK_nil (by decide +kernel) (by decide +kernel), by decide +kernel,
    ?_⟩
  exact not_progressing_at (t := (closeFact step sB 5 []).tasks.getD 2 default) (by decide +kernel)
    (by decide +kernel)
    (not_nextMove (by decide +kernel) (by decide +kernel) (by decide +kernel) (by decide +kernel) (by decide +kernel))

/-- **The fact that reaches `StaleJoinUnrejoined`**: as `fact_finishOwed`, from `sB0`. -/
theorem fact_staleJoinUnrejoined :
    Inv sB0 ∧ Progressing (fun _ => True) sB0 ∧ (closeFact step sB0 5 []).tasks = sB0.tasks ∧
      FactActs step 5 [] sB0 [] [.event passes] ∧
      StaleJoinUnrejoined (factOf step sB0 [.event passes] 5 []) ∧
      ¬ Progressing (fun _ => True) (factOf step sB0 [.event passes] 5 []) := by
  refine ⟨by inv_dec rank3, ?_, by decide +kernel, ?_, cx_staleJoinUnrejoined.2.2.2.1,
    cx_staleJoinUnrejoined.2.2.2.2⟩
  · exact pre_progressing (w := w0) (u := u0 "hj") (t := tB) rfl (by decide +kernel) (by decide +kernel)
      (by decide +kernel) (by decide +kernel)
      (WaitsFor.input (by decide +kernel) (by decide +kernel) (Or.inl (by decide +kernel)) (by decide +kernel))
      (by decide +kernel) (WaitsFor.need (by decide +kernel) (by decide +kernel) (by decide +kernel))
  · simp only [FactActs, ActsOK, CloseOK]
    decide +kernel

/-! ### `AttestationReleasable` -/

/-- `t` tests `w` and implements nothing. Its test failed `w` too, so it waits for its attestation. Its join is current
and its own head read stands. -/
def tC : Task := { (default : Task) with
  id := "t", line := [testStep], «at» := 1, state := TaskRunning, wait := WaitAttestation, needs := ["u"],
  passedHead := "h", joinedHead := "h",
  joinedInputs := [{ key := "head:t", head := "h" }, { key := "u", head := "hu" }, { key := "w", head := "hw" }] }

/-- `t`'s tester failed. -/
def tRow : Row := { (default : Row) with
  task := "t", place := 1, role := Tester, claim := "q", commit := "h", verdict := VerdictFail, completed := 3 }

/-- `t` attested `w` at `hw` failing. -/
def tFails : Attestation := { (default : Attestation) with
  task := "w", attester := "t", position := 1, entry := 3, sourceHead := "hw", readHead := "rt",
  verdict := VerdictFail }

def sC0 : State := pre "hu" tC [tRow] [tFails]

def sC : State := (step sC0 passes).1

/-- **Finding `AttestationReleasable`, an ordering inside the settle that a fact reaches (a copy defect).** This is
`sA` with `t` a tester that implements nothing and that also failed `w`, so it waits for its attestation and its own
pull request did not merge. In the close's loop, `t`'s wait is skipped, because its join is not ready on `settled`:
`u` still waits there (`Step.lean:467`). The same loop then moves `u` on. On the close's result, `t`'s join is ready,
its work stands, and its row failed, so the settle would rejoin it (`Step.lean:474-477`). `returnLacking` returns only
a task that passed or that waits at the merge's gate (`returnsLacking`, `Step.lean:887-890`), and rejoins only a passed
one. So `t` waits until another fact settles. `u` and `w` are finished, `t` does not merge (no gate), and its own head's
read stands, so `t` has no next move. `fact_attestationReleasable` gives the fact that reaches `sC`. -/
theorem cx_attestationReleasable :
    Inv sC ∧ Inv (closeFact step sC 5 []) ∧ CloseOK step 5 [] sC ∧
      AttestationReleasable (closeFact step sC 5 []) ∧ ¬ Progressing (fun _ => True) (closeFact step sC 5 []) := by
  refine ⟨by inv_dec rank3, by inv_dec rank3, closeOK_nil (by decide +kernel) (by decide +kernel), by decide +kernel,
    ?_⟩
  exact not_progressing_at (t := (closeFact step sC 5 []).tasks.getD 2 default) (by decide +kernel)
    (by decide +kernel)
    (not_nextMove (by decide +kernel) (by decide +kernel) (by decide +kernel) (by decide +kernel) (by decide +kernel))

/-- **The fact that reaches `AttestationReleasable`**: as `fact_finishOwed`, from `sC0`. -/
theorem fact_attestationReleasable :
    Inv sC0 ∧ Progressing (fun _ => True) sC0 ∧ (closeFact step sC0 5 []).tasks = sC0.tasks ∧
      FactActs step 5 [] sC0 [] [.event passes] ∧
      AttestationReleasable (factOf step sC0 [.event passes] 5 []) ∧
      ¬ Progressing (fun _ => True) (factOf step sC0 [.event passes] 5 []) := by
  refine ⟨by inv_dec rank3, ?_, by decide +kernel, ?_, cx_attestationReleasable.2.2.2.1,
    cx_attestationReleasable.2.2.2.2⟩
  · exact pre_progressing (w := w0) (u := u0 "hu") (t := tC) rfl (by decide +kernel) (by decide +kernel)
      (by decide +kernel) (by decide +kernel)
      (WaitsFor.input (by decide +kernel) (by decide +kernel) (Or.inl (by decide +kernel)) (by decide +kernel))
      (by decide +kernel) (WaitsFor.need (by decide +kernel) (by decide +kernel) (by decide +kernel))
  · simp only [FactActs, ActsOK, CloseOK]
    decide +kernel

/-! ## `MissingAttestationHead` -/

/-- `w` implements and is done at `hw`. -/
def wDone : Task := { (default : Task) with
  id := "w", line := [implStep], «at» := 1, state := TaskDone, passedHead := "hw", joinedHead := "hw",
  joinedInputs := [{ key := "head:w", head := "hw" }] }

/-- `v` tests `w`, does not read `t`, and is done. -/
def vDone : Task := { (default : Task) with
  id := "v", line := [testStep], «at» := 1, state := TaskDone, needs := ["w"], passedHead := "hv", joinedHead := "hv",
  joinedInputs := [{ key := "head:v", head := "hv" }, { key := "w", head := "hw" }] }

/-- `t` tests `w`, implements nothing, and passed. Its join holds `w` at `hw` and its own head, and no
`attestation:w:v:1`. -/
def tD : Task := { (default : Task) with
  id := "t", line := [testStep], «at» := 1, state := TaskPassed, needs := ["w"], passedHead := "h", joinedHead := "h",
  joinedInputs := [{ key := "head:t", head := "h" }, { key := "w", head := "hw" }] }

/-- `t` and `v` each attested `w` at `hw` passing. `v` read at `r`. -/
def sD : State := { (default : State) with
  attests := true, tasks := [wDone, vDone, tD], runningAgentsKnown := true,
  evidence := [{ (default : Attestation) with
                  task := "w", attester := "t", position := 1, entry := 1, sourceHead := "hw", readHead := "rt",
                  verdict := VerdictPass },
               { (default : Attestation) with
                  task := "w", attester := "v", position := 1, entry := 2, sourceHead := "hw", readHead := "r",
                  verdict := VerdictPass }] }

/-- The rank of the needs `t → w`, `v → w`. -/
def rankD (x : String) : Nat := if x = "w" then 0 else 1

/-- **Finding `MissingAttestationHead`, reachable by facts (a copy defect), not an ordering.** `t` passed its test of
`w` before `v` attested `w`. `t` was not finished then, because `w` was not yet done: `v`'s coverage was missing. So
`t`'s join holds no `attestation:w:v:1`. Then `v`'s pass of `w`, at read head `r`, made `w` done, and the finish now
waits for `t`'s join to hold `r` (`containsAttestationHeads`, `Attest.lean:692-703`). Nothing gives it that head.
`returnLacking` returns only a task that implements (`readLacksInput`, `Attest.lean:710-712`) and rejoins only one that
cannot be read (`rejoinsUnread`), and the settle rejoins only a stale join (`Step.lean:461-465`), while `t`'s join is
current. The close changes no task (`close_static`). `w` and `v` are done, and `v`'s attestation covers `w`, so `t`
waits for no task. Its own head's read stands, so it has no next move. -/
theorem cx_missingAttestationHead :
    Inv sD ∧ Inv (closeFact step sD 5 []) ∧ CloseOK step 5 [] sD ∧
      MissingAttestationHead (closeFact step sD 5 []) ∧ ¬ Progressing (fun _ => True) (closeFact step sD 5 []) := by
  refine ⟨by inv_dec rankD, by inv_dec rankD, closeOK_nil (by decide +kernel) (by decide +kernel),
    ⟨(closeFact step sD 5 []).tasks.getD 2 default, by decide +kernel⟩, ?_⟩
  exact not_progressing_at (t := (closeFact step sD 5 []).tasks.getD 2 default) (by decide +kernel)
    (by decide +kernel)
    (not_nextMove (by decide +kernel) (by decide +kernel) (by decide +kernel) (by decide +kernel) (by decide +kernel))

/-! ## `HeadsRecorded` -/

/-- `u` implements and is done. Its implementation step passed at no commit and with no pull request, so its passed
head is empty. Its review step, which attests nothing, set its joined head. -/
def uE : Task := { (default : Task) with
  id := "u", line := [implStep, reviewStep], «at» := 2, state := TaskDone, passedHead := "", joinedHead := "hr",
  joinedInputs := [{ key := "head:u", head := "hr" }] }

/-- `t` implements, needs `u`, and passed. Its own head read stands. -/
def tE : Task := { (default : Task) with
  id := "t", line := [implStep], «at» := 1, state := TaskPassed, needs := ["u"], passedHead := "h", joinedHead := "h",
  joinedInputs := [{ key := "head:t", head := "h" }, { key := "u", head := "hu" }] }

def sE : State := { (default : State) with attests := true, tasks := [uE, tE], runningAgentsKnown := true }

/-- The rank of the need `t → u`. -/
def rankE (x : String) : Nat := if x = "t" then 1 else 0

/-- **Finding `HeadsRecorded`, not an ordering. It is reachable where a step can pass at no commit and with no pull
request.** The copy's `passAttested` takes the row's commit, else the task's own pull request's head, else nothing
(`Attest.lean:831-837`). The copy's `report` moves an implementer's completion that has no commit while the issue's pull
request lets an implementation move (`Step.lean:667-671`). Whether the API takes such a completion is not read here.
ProgressProof classes this as a finding. `u` is done with an empty passed head. So `t`'s join is never ready
(`joinInputs`, `Attest.lean:116`), its finish waits for a current join, and `returnLacking` returns it only where its
join is ready or its head cannot be read. The close changes no task (`close_static`). `u` is done, so `t` waits for no
task (M6 needs `u` open). Its own head's read stands, so it has no next move. -/
theorem cx_headsRecorded :
    Inv sE ∧ Inv (closeFact step sE 5 []) ∧ CloseOK step 5 [] sE ∧
      ¬ HeadsRecorded (closeFact step sE 5 []) ∧ ¬ Progressing (fun _ => True) (closeFact step sE 5 []) := by
  refine ⟨by inv_dec rankE, by inv_dec rankE, closeOK_nil (by decide +kernel) (by decide +kernel), fun h => ?_, ?_⟩
  · exact h ((closeFact step sE 5 []).tasks.getD 1 default) (by decide +kernel)
      ((closeFact step sE 5 []).tasks.getD 0 default) (by decide +kernel) (Or.inl (by decide +kernel))
      (by decide +kernel)
  · exact not_progressing_at (t := (closeFact step sE 5 []).tasks.getD 1 default) (by decide +kernel)
      (by decide +kernel)
      (not_nextMove (by decide +kernel) (by decide +kernel) (by decide +kernel) (by decide +kernel)
        (by decide +kernel))

/-! ## Controls: an ordering or a static configuration -/

/-- **The three orderings need only one more settle.** A second close, with no act between and no engine acts inside,
finishes `t` in `sA`'s result and rejoins it (a join asked, M5) in `sB`'s and `sC`'s. -/
theorem settle_again :
    ((closeFact step (closeFact step sA 5 []) 6 []).tasks.getD 2 default).state = TaskDone ∧
      ((closeFact step (closeFact step sB 5 []) 6 []).tasks.getD 2 default).wait = WaitJoin ∧
      ((closeFact step (closeFact step sC 5 []) 6 []).tasks.getD 2 default).wait = WaitJoin := by
  decide +kernel

/-- **The two static configurations: the close changes no task.** -/
theorem close_static : (closeFact step sD 5 []).tasks = sD.tasks ∧ (closeFact step sE 5 []).tasks = sE.tasks := by
  decide +kernel

/-! ## The part and the whole are false -/

/-- **`CloseProgress step` is false**, by `cx_finishOwed`, at the close with no engine acts (`mid = []`). -/
theorem closeProgress_false_ordering : ¬ CloseProgress step := by
  intro h
  obtain ⟨h0, h1, hC, -, hn⟩ := cx_finishOwed
  exact hn (h (fun _ => True) sA 5 [] h0 h1 hC (fun _ _ _ => trivial))

/-- **`FactKeepsProgress step` is false** at a fact from a state that progresses, by `fact_finishOwed`, its close with
no engine acts (`mid = []`). -/
theorem factKeepsProgress_false_ordering : ¬ FactKeepsProgress step := by
  intro h
  obtain ⟨h0, -, -, hF, -, hn⟩ := fact_finishOwed
  exact hn (h (fun _ => True) sA0 [.event passes] 5 [] h0 hF (fun _ _ _ => trivial)).2

/--
info: 'Workflow.Progress.Close.CxOrdering.cx_finishOwed' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms cx_finishOwed

/--
info: 'Workflow.Progress.Close.CxOrdering.fact_finishOwed' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms fact_finishOwed

/--
info: 'Workflow.Progress.Close.CxOrdering.cx_staleJoinUnrejoined' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms cx_staleJoinUnrejoined

/--
info: 'Workflow.Progress.Close.CxOrdering.fact_staleJoinUnrejoined' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms fact_staleJoinUnrejoined

/--
info: 'Workflow.Progress.Close.CxOrdering.cx_attestationReleasable' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms cx_attestationReleasable

/--
info: 'Workflow.Progress.Close.CxOrdering.fact_attestationReleasable' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms fact_attestationReleasable

/--
info: 'Workflow.Progress.Close.CxOrdering.cx_missingAttestationHead' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms cx_missingAttestationHead

/--
info: 'Workflow.Progress.Close.CxOrdering.cx_headsRecorded' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms cx_headsRecorded

/-- info: 'Workflow.Progress.Close.CxOrdering.settle_again' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms settle_again

/-- info: 'Workflow.Progress.Close.CxOrdering.close_static' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms close_static

/--
info: 'Workflow.Progress.Close.CxOrdering.closeProgress_false_ordering' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms closeProgress_false_ordering

/--
info: 'Workflow.Progress.Close.CxOrdering.factKeepsProgress_false_ordering' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms factKeepsProgress_false_ordering

end CxOrdering
end Close
end Progress
end Workflow

import Cores.Workflow.ProgressStalls

/-!
# The close of a fact against progress on #10082's core: b66fed97's counterexamples, ported (INFRA-6532)

b66fed97's `ProgressCloseCx.lean` read the close over the copy with the SHARED fixes. This module reads the same states
over #10082's copy, where those fixes are absent. Each counterexample has the close's shape (`CloseCx`): the state `s`
keeps the invariant (`Inv`), the close at time 300 with no engine acts between its events (`closeFact step s 300 [] []`,
`mid = post = []`) keeps it and meets its contract (`CloseOK`), its result keeps `Kept` and holds the configuration
named, and the issue, which wants agents, has an open task with no next move (`¬ Progressing`). These are the
hypotheses of the close's guarantee (`ProgressCloseWhole.lean`), so each refutes it at the branch of its
configuration. Every state is decided by the kernel (`decide +kernel`).

- `cx_mergeAtClosedPull` (the stall `MergeAtClosedPull`, its fact `Stalls.mergeAtClosedPull_stalls`) and
  `factKeepsProgress_false : ¬ FactKeepsProgress step`.
- `cx_finishedAttesterOnMain`: a done attester on main (the stall `FinishedAttesterUncovered`; the off-main case is
  `Stalls.finishedAttester_stalls`).
- `cx_ownAttestationStale`: one implementing task whose own attestation went stale (the gap `SelfCovered`,
  `OwnAttestationStale`); `ProgressCloseCx3.cx_selfFail` is its other case.
- `cx_workNotStandingImpl` and `cx_workNotStandingMain`: a wait whose work does not stand, of a task that implements and
  of one on main (the stall `WorkNotStanding`; its non-implementing off-main case is `Stalls.workNotStanding_stalls`).
- `gate_cycle`, `gate_no_moves`: the deadlock of `Stalls.gateDeadlock` (the stall `StaleOwnEvidence`).
- The controls of rules #10082 carries, each read by the kernel: `gate_stale_control` (the settle's stale-join rejoin),
  `read_after_return_control` (a read answered after its need returned leaves no deadlock), `unreadableGate_control`
  (the gate-unreadable rejoin of the merge task), `pullMoved_answer_taken` (E1's guard takes a read answer of the
  joined head wherever the task's pull request stands), and `cx_mainUnjoined_rejoins` and
  `workNotStanding_unjoined_rejoins` (the settle rejoins a wait before its first join whose work does not stand,
  `SettleAttest.RejoinsUnjoined`, on main and off).

Dropped from b66fed97, each a control of a SHARED fix #10082 lacks, whose state now stalls and is that stall's control
in `ProgressStalls.lean`: `pullMoved_control` (`Stalls.pullMoved_stalls`), `approvalBehind_control`
(`Stalls.approvalNotAtHead_stalls`), `workUnstood_control` (`Stalls.workNotStanding_stalls`) and `gate_rerun_control`
(`Stalls.staleEvidence_stalls`). `fact_mergeAtClosedPull` is `Stalls.mergeAtClosedPull_stalls`. `closeProgress_false`
read `ProgressWhole.CloseProgress`, which the close's guarantee no longer is (`ProgressCloseWhole.lean` states it over
`Kept`); `factKeepsProgress_false` refutes the guarantee itself.
-/

namespace Workflow
namespace Progress
namespace Close
namespace Cx

open Stalls

/-! ## The close's shape -/

/-- The close with no engine acts between its events (`mid = post = []`) meets its contract where its `Settle` and its
`AgentAvailable` each mint ids above 0. -/
theorem closeOK_nil {s : State} {tm : Core.Time} (h1 : IdsPositive (step s (NewSettle tm)).2)
    (h2 : IdsPositive (step (step s (NewSettle tm)).1 (NewAgentAvailable tm (step s (NewSettle tm)).1.generation)).2) :
    CloseOK step tm [] [] s :=
  ⟨h1, rfl, h2, rfl, trivial⟩

/-- **A counterexample to the close**: `s` and its close at `tm` with no engine acts keep the invariant, the close meets
its contract, its result keeps `Kept` and holds `P`, and the issue does not progress there, whatever notices reach. -/
def CloseCx (s : State) (tm : Core.Time) (P : State → Prop) : Prop :=
  Inv s ∧ Inv (closeFact step s tm [] []) ∧ CloseOK step tm [] [] s ∧ Kept (closeFact step s tm [] []) ∧
    P (closeFact step s tm [] []) ∧ ¬ Progressing (fun _ => True) (closeFact step s tm [] [])

/-- An issue that wants agents with an open task that has no next move does not progress. -/
theorem not_progressing_of {reaches : Notice → Prop} {s : State} {t : Task} (hout : s.outOfWorkflow = false)
    (ht : t ∈ s.tasks) (hF : Finished t = false) (h : ¬ NextMove reaches s t) : ¬ Progressing reaches s :=
  fun hp => h (hp hout t ⟨ht, hF⟩)

/-- A close that changes nothing: the counterexample is read on `s` itself. -/
theorem closeCx_static {s : State} {tm : Core.Time} {P : State → Prop} (hc : closeFact step s tm [] [] = s) (hI : Inv s)
    (h1 : IdsPositive (step s (NewSettle tm)).2)
    (h2 : IdsPositive (step (step s (NewSettle tm)).1 (NewAgentAvailable tm (step s (NewSettle tm)).1.generation)).2)
    (hK : Kept s) (hP : P s) (hN : ¬ Progressing (fun _ => True) s) : CloseCx s tm P := by
  refine ⟨hI, ?_, closeOK_nil h1 h2, ?_, ?_, ?_⟩ <;> rw [hc] <;> assumption

/-- A state of one task progresses where that task, if open, has a next move. -/
theorem progressing_one {reaches : Notice → Prop} {s : State} (hl : s.tasks = [s.tasks.getD 0 default])
    (h0 : Finished (s.tasks.getD 0 default) = false → NextMove reaches s (s.tasks.getD 0 default)) :
    Progressing reaches s := by
  intro _ x ⟨hx, hF⟩
  rw [hl, List.mem_singleton] at hx
  subst hx
  exact h0 hF

/-- A state of two tasks progresses where each, if open, has a next move. -/
theorem progressing_two {reaches : Notice → Prop} {s : State}
    (hl : s.tasks = [s.tasks.getD 0 default, s.tasks.getD 1 default])
    (h0 : Finished (s.tasks.getD 0 default) = false → NextMove reaches s (s.tasks.getD 0 default))
    (h1 : Finished (s.tasks.getD 1 default) = false → NextMove reaches s (s.tasks.getD 1 default)) :
    Progressing reaches s := by
  intro _ x ⟨hx, hF⟩
  rw [hl, List.mem_cons, List.mem_singleton] at hx
  rcases hx with rfl | rfl
  · exact h0 hF
  · exact h1 hF

/-- `FinishedAttesterUncovered` reads a reach (`AttestReach`) that is not decided; it fails where no finished attester
other than an open attesting task leaves its inputs uncovered, whatever it reaches. -/
theorem not_finishedAttesterUncovered {s : State}
    (h : ∀ t ∈ s.tasks, ∀ u ∈ s.tasks, OpenAttesting s t → u.id ≠ t.id →
      u.line.any (fun step => step.attests) = true → attesterCovered s u = false → Finished u = false) :
    ¬ FinishedAttesterUncovered s := by
  rintro ⟨t, u, x, ht, hu, hne, ha, -, -, hc, hf, -⟩
  have := h t ht.1 u hu ht hne ha hc
  rw [hf] at this
  exact absurd this (by decide)

/-- The finding that quantifies over any task reads only a task of the state (`OpenAttesting` names one), so it is
decided over the state's tasks. -/
instance (s : State) : Decidable (HeadsRecorded s) :=
  decidable_of_iff (∀ t ∈ s.tasks, OpenAttesting s t → ∀ u ∈ s.tasks,
      (u.id ∈ t.needs ++ implementationInputs s.tasks t ∧ stepsPassed u = true ∨ u.id ∈ attesterInputs s t ∧
        (stepsPassed u = true ∨ u.id = t.id)) → u.passedHead ≠ "")
    ⟨fun h t ho => h t ho.1 ho, fun h t _ ho => h t ho⟩

/-! ## The merge at rest on no pull request of its own (`MergeAtClosedPull`; the classification's row "Merger report
with no pull request") -/

/-- The merge at rest is a fixpoint of the close. -/
theorem mergeAtRest_close : closeFact step mergeAtRest 300 [] [] = mergeAtRest := by decide +kernel

/-- **Stall `MergeAtClosedPull`, at the close** (the `classification-2026-12-18` row "Merger report with no pull
request", SHARED, after the cutover: `infra-6532/merger-no-pull-refused` 1921529e, `infra-6532/merge-closed-pull`
990193e6).
`mergeAtRest`, the state the merger's report leaves (`Stalls.mergeAtClosedPull_stalls`): `m` idle at its merge, its
report taken, its own pull request neither open, merged nor closed. The close changes nothing and `m` has no next
move. -/
theorem cx_mergeAtClosedPull : CloseCx mergeAtRest 300 (fun x => ¬ NoMergeAtClosedPull x) := by
  obtain ⟨-, -, hI, hK, -, hX⟩ := mergeAtClosedPull_stalls
  refine closeCx_static mergeAtRest_close hI (by decide +kernel) (by decide +kernel) hK hX ?_
  exact not_progressing_of (t := Stalls.mergeTask) (by decide +kernel) (by decide +kernel) (by decide +kernel)
    (idle_merge_no_move (by decide +kernel) (by decide +kernel) (by decide +kernel) (by decide +kernel)
      (by decide +kernel) (by decide +kernel) (by decide +kernel) (by decide +kernel) (by decide +kernel))

/-- **Guarantee 1 over a fact is false over #10082's copy**: the merger's report while the merge task holds no pull
request of its own (`Stalls.mergeAtClosedPull_stalls`). -/
theorem factKeepsProgress_false : ¬ FactKeepsProgress step := mergeAtClosedPull_stalls.1.refutes

/-! ## A pull request that moved after the pass: E1's guard takes the answer at the joined head -/

/-- Before the read of `a`'s head is answered: `a` passed at `h1`, its own pull request at `h2` (closed, as
`Stalls.movedTask` holds it), no read of it standing. -/
def pullMovedUnread : State :=
  { pullMoved with tasks := [{ movedTask with joinedInputs := [], readComparedKnown := false }] }

/-- **E1's guard takes the answer of the read of the joined head wherever the pull request stands.** The read of `a`'s
head at `h1`, while `a`'s own pull request stands at `h2`, is inside the engine's guard (`ReadAnswerOK`, `Fact.lean`):
the read is of the joined head, a commit that does not change, and whether `a`'s pass at `h1` stands at `h2` is the
core's to read (`carriedTo`). A guard that refused the answer once the pull request left the joined head would strand
the merge's gate of a task whose pull request moved after its pass. -/
theorem pullMoved_answer_taken : ReadAnswerOK pullMovedUnread 0 [{ key := "head:a", head := "h1" }] := by
  decide +kernel

/-! ## A done attester on main (`FinishedAttesterUncovered`) -/

/-- `b`, `a`'s tester, done, its last passed head on main (`passedHeadOnMain`, the engine's ancestry read). -/
def mainTester : Task := { doneTester with passedHeadOnMain := true }

/-- `Stalls.testerDone` with `b` on main. -/
def testerOnMain : State := { testerDone with tasks := [inputAgain, mainTester] }

/-- **Stall `FinishedAttesterUncovered`, its on-main case** (the classification's row "Stale-evidence rerun", its
done-attester rerun incl. on main, `infra-6532/reach-rules` 383d1656). Task `a` passed again at `h1`, its read
standing; its tester `b` is done, its last passed head on main, and attests `a` at `h0`. The close changes nothing:
`finishAttested` skips `a` (`taskAttested` reaches `b`, which does not cover it at `h1`), #10082's settle reruns no
done attester, and `returnLacking` does not return `a`. `WaitsFor.attester` needs the attester open and
`WaitsFor.throughFinished` an input of it that has not passed, so `a` has no next move. The off-main case is
`Stalls.finishedAttester_stalls`; `Witnesses/ReachFinishedOnMain.lean` reaches this one by facts. -/
theorem cx_finishedAttesterOnMain : CloseCx testerOnMain 300 FinishedAttesterUncovered := by
  have hc : closeFact step testerOnMain 300 [] [] = testerOnMain := by decide +kernel
  refine closeCx_static hc (by inv_dec testerRank) (by decide +kernel) (by decide +kernel) (by decide +kernel)
    ⟨inputAgain, mainTester, "a", by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel,
      AttestReach.self, by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel⟩ ?_
  exact not_progressing_of (t := inputAgain) (by decide +kernel) (by decide +kernel) (by decide +kernel)
    (no_move_all (by decide +kernel) _ · (by decide +kernel))

/-! ## An attestation that went stale in a task that implements (`OwnAttestationStale`, the gap `SelfCovered`) -/

/-- Task `a` implements at place 1 and attests itself at its test, place 2; it passed at `h1`, the read of its own
head standing; the run of its test stands. -/
def staleSelf : Task :=
  { (default : Task) with
    id := "a", line := [implStep, testStep], «at» := 2, state := TaskPassed, passedHead := "h1", joinedHead := "h1",
    joinedInputs := [{ key := "head:a", head := "h1" }], readComparedKnown := true }

/-- `a`'s test's evidence attests `a` at `h0`. -/
def selfStale : State :=
  { (default : State) with
    attests := true, tasks := [staleSelf], runningAgentsKnown := true, runs := [ran "a" Tester "t" 2 2],
    evidence := [{ (default : Attestation) with
      task := "a", attester := "a", position := 2, sourceHead := "h0", readHead := "r0", verdict := VerdictPass }] }

/-- The close leaves `selfStale` as it is. -/
theorem selfStale_close : closeFact step selfStale 300 [] [] = selfStale := by decide +kernel

/-- **Gap `SelfCovered` (one implementing task whose own attestation went stale).** Task `a` passed at `h1`, its own
head read, while its own test's evidence attests it at `h0`. The close changes nothing (`selfStale_close`):
`finishAttested` skips `a` (its own attestation is not covered), `rejoinAttester` returns at once for a task that
implements, and `returnLacking` does not return it (its read stands and lacks nothing). Facts the copy's contract
accepts reach it only through acts wider than the Go (`ProgressSelfCovered.lean`'s routes); the invariant that
excludes it is that each passed implementing task holds its own current pass at each attesting place
(`SelfCovered`), proved over every engine write on `infra-6532/progress` (05e22ad4:
`ProgressSelfCoveredStep10.runFacts_selfCovered`, with `KeptAll.frame` in `ProgressKeptAll.lean`), to be ported to
#10082 after the cutover. -/
theorem cx_ownAttestationStale : CloseCx selfStale 300 OwnAttestationStale := by
  refine closeCx_static selfStale_close (by inv_dec (fun _ => 0)) (by decide +kernel) (by decide +kernel)
    (by decide +kernel) (by decide +kernel) ?_
  exact not_progressing_of (t := staleSelf) (by decide +kernel) (by decide +kernel) (by decide +kernel)
    (no_move_all (by decide +kernel) _ · (by decide +kernel))

/-! ## The deadlock of an attester's stale evidence (`StaleOwnEvidence`) -/

/-- In `Stalls.gateDeadlock` each of `t` and `m` waits for the other: `t`'s attestation reads its attester `m`, which
does not cover `t` at `h1` (`WaitsFor.attester`), and `m`'s gate waits for `t`, which is not done (`WaitsFor.gate`). -/
theorem gate_cycle : WaitsFor gateDeadlock gateInput gateMerge ∧ WaitsFor gateDeadlock gateMerge gateInput :=
  ⟨WaitsFor.attester (x := "t") (by decide +kernel) (by decide +kernel) (by decide +kernel) AttestReach.self
      (by decide +kernel) (by decide +kernel) (by decide +kernel),
    WaitsFor.gate (by decide +kernel) (by decide +kernel) (by decide +kernel) (by decide +kernel) (by decide +kernel)⟩

/-- In `Stalls.gateDeadlock` neither `t` nor `m` has a next move, by induction on `NextMove` (`no_move_all`). -/
theorem gate_no_moves (reaches : Notice → Prop) :
    ¬ NextMove reaches gateDeadlock gateInput ∧ ¬ NextMove reaches gateDeadlock gateMerge :=
  ⟨(no_move_all (by decide +kernel) _ · (by decide +kernel)),
    (no_move_all (by decide +kernel) _ · (by decide +kernel))⟩

/-! ## The controls of the rules #10082 carries -/

/-- `m` of `Stalls.gateDeadlock`, its join reading `t` at `h0`, older than `t`'s passed head. -/
def staleJoinMerge : Task :=
  { gateMerge with joinedInputs := [{ key := "head:m", head := "hm" }, { key := "t", head := "h0" }] }

def gateStale : State := { gateDeadlock with tasks := [gateInput, staleJoinMerge] }

/-- `m` after the settle rejoined it: it waits for its join at its review, its pass and join attempt raised. -/
def rejoinedMerge : Task := { staleJoinMerge with wait := WaitJoin, pass := 1, joinAttempt := 1 }

/-- **The control of the stale-join rejoin** (#10082's settle, `Step.lean:496-498`). As `Stalls.gateDeadlock`, with
`m`'s join reading `t` at `h0`: the settle finds `m`'s join stale and rejoins it (`rejoinAttester`), so `m` waits for
its join (M5), and `t` waits for its attester `m` (M6). -/
theorem gate_stale_control :
    Inv gateStale ∧ (closeFact step gateStale 300 [] []).tasks = [gateInput, rejoinedMerge] ∧
      ∀ reaches, Progressing reaches (closeFact step gateStale 300 [] []) := by
  have hl : (closeFact step gateStale 300 [] []).tasks = [gateInput, rejoinedMerge] := by decide +kernel
  refine ⟨by inv_dec gateRank, hl, fun reaches => ?_⟩
  have hm : NextMove reaches (closeFact step gateStale 300 [] []) rejoinedMerge :=
    NextMove.join (by decide +kernel) (by decide +kernel)
  intro _ x ⟨hx, _⟩
  rw [hl, List.mem_cons, List.mem_singleton] at hx
  rcases hx with rfl | rfl
  · refine NextMove.waitsOn (u := rejoinedMerge) (Or.inl (by decide +kernel)) ?_ hm
    exact WaitsFor.attester (x := "t") (by rw [hl]; decide +kernel) (by decide +kernel) (by decide +kernel)
      AttestReach.self (by decide +kernel) (by decide +kernel) (by decide +kernel)
  · exact hm

/-- Task `t` after its return: it runs again at its implementation, its old pass at `h0` kept. -/
def returnedInput : Task :=
  { gateInput with
    state := TaskRunning, pass := 1, passedHead := "h0", joinedHead := "h0",
    joinedInputs := [{ key := "head:t", head := "h0" }], readComparedKnown := false }

/-- The state after the read answer that followed `t`'s return: `t`'s start is owed (entry 2); `m` still waits at its
gate, its joined inputs the read's answer (its own head `hm`, and `t` at `h0`). -/
def readAfterReturn : State :=
  { gateStale with
    tasks := [returnedInput, staleJoinMerge], lastEffect := 1,
    owed := [{ effect := 1, claim := "i", task := "t", place := 1, role := Implementer, entry := 2 }],
    entries := [{ role := Implementer, entry := 2 }] }

/-- **A read answered after its task's need returned leaves no deadlock.** The history: `m`'s read is due and asked;
`m`'s need `t` returns; the outbox answers the read anyway, writing `m`'s joined inputs as read, `t` at `h0`. That state
and its close keep the invariant, and every open task has a next move: `t` waits for nothing with its start owed (M1),
and `m` waits on its need `t` (M6). When `t` passes again at `h1`, `m`'s join is stale and the settle rejoins `m`
(`gate_stale_control`). -/
theorem read_after_return_control :
    Inv readAfterReturn ∧ Inv (closeFact step readAfterReturn 300 [] []) ∧
      ∀ reaches, Progressing reaches (closeFact step readAfterReturn 300 [] []) := by
  have hc : closeFact step readAfterReturn 300 [] [] = readAfterReturn := by decide +kernel
  rw [hc]
  refine ⟨by inv_dec gateRank, by inv_dec gateRank, fun reaches => ?_⟩
  have ht : NextMove reaches readAfterReturn returnedInput := NextMove.owed (by decide +kernel) (by decide +kernel)
  intro _ x ⟨hx, _⟩
  have hl : readAfterReturn.tasks = [returnedInput, staleJoinMerge] := rfl
  rw [hl, List.mem_cons, List.mem_singleton] at hx
  rcases hx with rfl | rfl
  · exact ht
  · exact NextMove.waitsOn (u := returnedInput) (Or.inr (by decide +kernel))
      (WaitsFor.need (by decide +kernel) (by decide +kernel) (by decide +kernel)) ht

/-- The merge task `m` implements nothing; it waits at its merge's gate at its test, place 1, whose row passed; it
needs nothing, and no read of its own head stands. -/
def unreadMerge : Task :=
  { (default : Task) with
    id := "m", line := [testPlain, mergeStep], «at» := 1, state := TaskRunning, wait := WaitAttestation }

def testerRow : Row :=
  { (default : Row) with task := "m", place := 1, role := Tester, completed := 5, verdict := VerdictPass }

/-- Generation 4, after a re-admission: no run of the generation stands at `m`'s place. -/
def unreadableGate : State :=
  { (default : State) with
    attests := true, generation := 4, tasks := [unreadMerge], runningAgentsKnown := true, rows := [testerRow] }

/-- **The control of the gate-unreadable rejoin** (a REGRESSION rule #10082 carries: `rejoinsUnread` at the gate,
`Step.lean:974-977`). The merge task `m` implements nothing and waits at its gate; its needs are done, no read of its
own head stands, and no run of the generation stands at its place: the settle's last pass rejoins it, so it waits for
its join (M5). -/
theorem unreadableGate_control :
    Inv unreadableGate ∧ ((closeFact step unreadableGate 300 [] []).tasks.getD 0 default).wait = WaitJoin ∧
      ∀ reaches, Progressing reaches (closeFact step unreadableGate 300 [] []) := by
  refine ⟨by inv_dec (fun _ => 0), by decide +kernel, fun reaches => ?_⟩
  exact progressing_one (by decide +kernel) fun _ => NextMove.join (by decide +kernel) (by decide +kernel)

/-! ## A wait whose work does not stand, of a task that implements or is on main (`WorkNotStanding`) -/

/-- Task `a` implements at place 1, reviews at place 2 (attesting) and merges at place 3; it waits for its attestation
at its review, joined at `ha`, the read of its own head standing; the run of its review stands; its reviewer's row is
not written. -/
def implWaits : Task :=
  { (default : Task) with
    id := "a", line := [implStep, reviewStep, mergeStep], «at» := 2, state := TaskRunning, wait := WaitAttestation,
    joinedHead := "ha", joinedInputs := [{ key := "head:a", head := "ha" }], readComparedKnown := true }

def implUnstood : State :=
  { (default : State) with
    attests := true, owner := "L-1/architect", tasks := [implWaits], runningAgentsKnown := true,
    runs := [ran "a" Reviewer "r" 2 1] }

/-- The close leaves `implUnstood` as it is. -/
theorem implUnstood_close : closeFact step implUnstood 300 [] [] = implUnstood := by decide +kernel

/-- **Stall `WorkNotStanding`, of a task that implements** (the classification's row "Review handler: ..., the unstood
rejoin"). Task `a` implements and waits for its attestation at its review, its read standing, while its reviewer's row
is not completed and holds no approval. The close changes nothing: #10082's settle skips a wait whose work does not
stand (`Step.lean:493-494`), and `returnLacking` does not return it (its read stands and lacks nothing). Its read is not
due and it waits for no task. Without the run and the standing read, #10082's `returnLacking` returns `a` as
unreadable (main's #9982 rule), which b66fed97's state lacked. -/
theorem cx_workNotStandingImpl : CloseCx implUnstood 300 WorkNotStanding := by
  refine closeCx_static implUnstood_close (by inv_dec (fun _ => 0)) (by decide +kernel) (by decide +kernel)
    (by decide +kernel) (by decide +kernel) ?_
  exact not_progressing_of (t := implWaits) (by decide +kernel) (by decide +kernel) (by decide +kernel)
    (no_move_all (by decide +kernel) _ · (by decide +kernel))

/-- The merge task `m` implements nothing; it waits for its attestation at its test, place 1, its own pull request
merged to main; its tester's row is not written, and no read of its own head stands. It joined once (its joined head
`hm`): the settle's rejoin before a first join (LEGION 2026-12-19 11:30:16Z, `SettleAttest.RejoinsUnjoined`) takes only
a task with no joined head and no run at its first attesting place. -/
def mainWaits : Task :=
  { (default : Task) with
    id := "m", line := [testStep, mergeStep], «at» := 1, state := TaskRunning, wait := WaitAttestation,
    pullState := PullRequestMerged, pullHead := "hm", joinedHead := "hm", joinAttempt := 1 }

def mainUnstood : State :=
  { (default : State) with attests := true, owner := "L-1/architect", tasks := [mainWaits], runningAgentsKnown := true }

/-- The close leaves `mainUnstood` as it is. -/
theorem mainUnstood_close : closeFact step mainUnstood 300 [] [] = mainUnstood := by decide +kernel

/-- **Stall `WorkNotStanding`, of a task on main.** The merge task `m` implements nothing, its own pull request merged
to main, has joined once, and waits for its attestation at its test, whose row is not completed and holds no approval.
The close changes nothing: the settle skips a wait whose work does not stand unless it waits before its first join
(`cx_mainUnjoined_rejoins`), and `returnLacking` takes no task on main. No run stands at its place, so no read is due,
and it waits for no task. -/
theorem cx_workNotStandingMain : CloseCx mainUnstood 300 WorkNotStanding := by
  refine closeCx_static mainUnstood_close (by inv_dec (fun _ => 0)) (by decide +kernel) (by decide +kernel)
    (by decide +kernel) (by decide +kernel) ?_
  exact not_progressing_of (t := mainWaits) (by decide +kernel) (by decide +kernel) (by decide +kernel)
    (no_move_all (by decide +kernel) _ · (by decide +kernel))

/-- `m` of `cx_workNotStandingMain` before its first join, no joined head and no run: the case
`SettleAttest.RejoinsUnjoined`. -/
def mainUnjoinedWaits : Task := { mainWaits with joinedHead := "", joinAttempt := 0 }

def mainUnjoined : State :=
  { (default : State) with
    attests := true, owner := "L-1/architect", tasks := [mainUnjoinedWaits], runningAgentsKnown := true }

/-- **The part of `WorkNotStanding` that the settle moves, on main** (LEGION 2026-12-19 11:30:16Z, option (a),
`FirstJoinRules`): before its first join, `m` waits for attestation in the case `SettleAttest.RejoinsUnjoined`, whether or
not its work is on main, so the close's settle rejoins it at its test, waiting for its join at the next attempt with its
pass counted: no stall. -/
theorem cx_mainUnjoined_rejoins :
    SettleAttest.RejoinsUnjoined mainUnjoined mainUnjoinedWaits ∧ WorkNotStanding mainUnjoined ∧
      onMain mainUnjoinedWaits = true ∧
      ((step mainUnjoined (NewSettle 300)).1.tasks.getD 0 default).«at» = 1 ∧
      ((step mainUnjoined (NewSettle 300)).1.tasks.getD 0 default).state = TaskRunning ∧
      ((step mainUnjoined (NewSettle 300)).1.tasks.getD 0 default).wait = WaitJoin ∧
      ((step mainUnjoined (NewSettle 300)).1.tasks.getD 0 default).joinAttempt = 1 ∧
      ((step mainUnjoined (NewSettle 300)).1.tasks.getD 0 default).pass = 1 := by
  decide +kernel

/-- `w` of `Stalls.workNotStanding_stalls` before its first join, no joined head and no run: the case
`SettleAttest.RejoinsUnjoined`. -/
def unjoinedWait : Task := { unstoodWait with joinedHead := "", joinedInputs := [], joinAttempt := 0 }

def workUnjoined : State :=
  { (default : State) with attests := true, tasks := [doneImpl, unjoinedWait], runningAgentsKnown := true }

/-- **The part of `WorkNotStanding` that the settle moves, off main** (LEGION 2026-12-19 11:30:16Z, option (a),
`FirstJoinRules`): before its first join, `w` waits for attestation in the case `SettleAttest.RejoinsUnjoined`, so the
close's settle rejoins it at its test, waiting for its join at the next attempt with its pass counted: no stall. -/
theorem workNotStanding_unjoined_rejoins :
    SettleAttest.RejoinsUnjoined workUnjoined unjoinedWait ∧ WorkNotStanding workUnjoined ∧
      ((step workUnjoined (NewSettle 300)).1.tasks.getD 1 default).«at» = 1 ∧
      ((step workUnjoined (NewSettle 300)).1.tasks.getD 1 default).state = TaskRunning ∧
      ((step workUnjoined (NewSettle 300)).1.tasks.getD 1 default).wait = WaitJoin ∧
      ((step workUnjoined (NewSettle 300)).1.tasks.getD 1 default).joinAttempt = 1 ∧
      ((step workUnjoined (NewSettle 300)).1.tasks.getD 1 default).pass = 1 := by
  decide +kernel

/-! ## The axioms check -/

/-- info: 'Workflow.Progress.Close.Cx.closeCx_static' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms closeCx_static
/-- info: 'Workflow.Progress.Close.Cx.cx_mergeAtClosedPull' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms cx_mergeAtClosedPull
/--
info: 'Workflow.Progress.Close.Cx.factKeepsProgress_false' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms factKeepsProgress_false
/--
info: 'Workflow.Progress.Close.Cx.pullMoved_answer_taken' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms pullMoved_answer_taken
/--
info: 'Workflow.Progress.Close.Cx.cx_finishedAttesterOnMain' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms cx_finishedAttesterOnMain
/--
info: 'Workflow.Progress.Close.Cx.cx_ownAttestationStale' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms cx_ownAttestationStale
/-- info: 'Workflow.Progress.Close.Cx.gate_cycle' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms gate_cycle
/-- info: 'Workflow.Progress.Close.Cx.gate_no_moves' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms gate_no_moves
/-- info: 'Workflow.Progress.Close.Cx.gate_stale_control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms gate_stale_control
/--
info: 'Workflow.Progress.Close.Cx.read_after_return_control' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms read_after_return_control
/--
info: 'Workflow.Progress.Close.Cx.unreadableGate_control' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms unreadableGate_control
/--
info: 'Workflow.Progress.Close.Cx.cx_workNotStandingImpl' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms cx_workNotStandingImpl
/--
info: 'Workflow.Progress.Close.Cx.cx_workNotStandingMain' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms cx_workNotStandingMain
/-- info: 'Workflow.Progress.Close.Cx.cx_mainUnjoined_rejoins' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms cx_mainUnjoined_rejoins
/--
info: 'Workflow.Progress.Close.Cx.workNotStanding_unjoined_rejoins' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms workNotStanding_unjoined_rejoins

end Cx
end Close
end Progress
end Workflow

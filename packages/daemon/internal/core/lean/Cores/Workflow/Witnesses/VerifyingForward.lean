import Cores.Workflow.Rows.Inputs
import Cores.Workflow.UnreadRules
import Cores.Workflow.GateUnreadRules
import Cores.Workflow.MergesOfMain
import Cores.Workflow.Witnesses.OwnHeadRead

/-!
# Forward reads beside a verifying task

These are concrete executions of the workflow copy, not assumptions about its helpers. The
last-pass counterexamples also name the branch guards: a due forward read is not selected when a
return or a nonempty rejoin takes precedence, even if verifying holds that move. An empty line has
no rejoin to take and falls through to the read.

The related Go regressions are `TestEmptyLineStillAsksForForwardRead`,
`TestAnUnansweredForwardReadIsAskedOncePerSettle`, `TestVerifyingReturnsLackingTable`,
`TestTheReturnPassRecordsTheVerifyingItHolds`, and
`TestATaskTheVerifyingGuardHoldsWaitsForTheVerifying`. The fixtures below combine the cases those
tests exercise; they do not claim that any one of those tests has the combined fixture.
-/

namespace Workflow.Witnesses.VerifyingForward

open Workflow

set_option autoImplicit false
set_option maxRecDepth 100000

private def implStep : LineStep :=
  { (default : LineStep) with phase := Implementing, role := Implementer, claim := "i", implements := true }

private def reviewStep : LineStep :=
  { (default : LineStep) with phase := Reviewing, role := Reviewer, claim := "r", attests := true }

private def mergeStep : LineStep :=
  { (default : LineStep) with phase := Merging, role := Merger, claim := "m" }

private def verifier : Task :=
  { (default : Task) with
    id := "v", line := [mergeStep], «at» := 1, state := TaskVerifying,
    passedHead := "hv", joinedHead := "hv", pullState := PullRequestMerged, pullHead := "hv" }

private def emptyP : Task :=
  { (default : Task) with
    id := "p", state := TaskPassed, passedHead := "h1", joinedHead := "h1",
    pullState := PullRequestOpen, pullHead := "h2" }

private def unreadX : Task :=
  { (default : Task) with
    id := "x", line := [implStep], «at» := 1, state := TaskPassed,
    passedHead := "h1", joinedHead := "h1", pullState := PullRequestOpen, pullHead := "h2" }

private def attesterQ : Task :=
  { (default : Task) with
    id := "q", line := [reviewStep], «at» := 1, state := TaskPassed,
    passedHead := "h1", joinedHead := "h1", pullState := PullRequestOpen, pullHead := "h2" }

/-- `r` has a current-generation run and a standing own-head read, but no answer for h1..h2. -/
private def readableR : Task :=
  { (default : Task) with
    id := "r", line := [implStep], «at» := 1, state := TaskPassed,
    passedHead := "h1", joinedHead := "h1", joinedInputs := [{ key := "head:r", head := "h1" }],
    readComparedKnown := true, pullState := PullRequestOpen, pullHead := "h2" }

private def runR : Run :=
  { (default : Run) with task := "r", place := 1, role := Implementer, claim := "i", entry := 1, given := true }

private def stateWith (t : Task) : State :=
  { (default : State) with attests := true, runningAgentsKnown := true, lastEffect := 7, tasks := [t, verifier] }

private def forwardEffect (id : Core.EffectID) (task : String) : Effect :=
  { (default : Effect) with id, kind := EffectReadForward, forward := { task, «from» := "h1", to := "h2" } }

private def emptyStart : Stepping := { s := stateWith emptyP, effects := [], «at» := 100 }
private def heldStart : Stepping := { s := stateWith unreadX, effects := [], «at» := 100 }
private def heldX : Task := { unreadX with wait := WaitVerifying }

/-! ## The empty line falls through

The corresponding Go case is `TestEmptyLineStillAsksForForwardRead`; the verifier is added here.
-/

/-- The rejoin predicate is true, but the actual rejoin guard is false because the line is empty. -/
theorem empty_line_fallback_guards :
    aTaskVerifies emptyStart.s.tasks = true ∧ emptyP.line = [] ∧
    returnsLacking emptyStart.s emptyP = false ∧ rejoinsUnread emptyStart.s emptyP = true ∧
    (rejoinsUnread emptyStart.s emptyP && !emptyP.line.isEmpty) = false ∧
    forwardWaits emptyStart.s emptyP = ("h1", true) := by
  decide +kernel

/-- A whole settle leaves `p` and `v` unchanged and emits precisely one numbered forward read. -/
theorem empty_line_asks_while_verifying :
    let out := step (stateWith emptyP) (NewSettle 100)
    out.1.tasks = [emptyP, verifier] ∧ out.1.rows = [] ∧ out.1.lastEffect = 8 ∧
    out.2 = [forwardEffect 8 "p"] := by
  decide +kernel

/-! ## A return is held, then released

The matching Go controls are `TestVerifyingReturnsLackingTable`'s `unreadable_while_verifying_stays_passed`
and `unreadable_returns`, and `TestTheReturnPassRecordsTheVerifyingItHolds`.
-/

/-- No run or own-head read serves `x`; the return branch wins over its due forward read. -/
theorem unread_return_guards :
    aTaskVerifies heldStart.s.tasks = true ∧ heldStart.s.runs = [] ∧
    unreadable heldStart.s unreadX = true ∧ readStands heldStart.s unreadX = false ∧
    returnsLacking heldStart.s unreadX = true ∧ lastImplementation unreadX = 1 ∧
    forwardWaits heldStart.s unreadX = ("h1", true) := by
  decide +kernel

private def heldOut : State × List Effect := step (stateWith unreadX) (NewSettle 100)

/-- The held task stays passed and records the verifying; no read, join or return is emitted. -/
theorem unread_return_is_held :
    heldOut.1.tasks = [heldX, verifier] ∧ heldOut.1.lastEffect = 7 ∧ heldOut.2 = [] := by
  decide +kernel

private def releasedState : State :=
  { heldOut.1 with tasks := [heldOut.1.tasks.getD 0 default, { verifier with state := TaskDone }] }

private def unreadFailure : FailedInput :=
  { (default : FailedInput) with task := "x", place := 1, input := "x", head := "h1", unread := true }

/-- Once `v` is done, the next whole settle releases and returns `x`, carrying `Unread`. -/
theorem unread_return_after_release :
    aTaskVerifies releasedState.tasks = false ∧
    let out := step releasedState (NewSettle 200)
    out.1.tasks = [{ unreadX with state := TaskRunning, pass := 1 }, { verifier with state := TaskDone }] ∧
    out.1.lastEffect = 9 ∧ out.2.map (·.kind) = [EffectOweTask, EffectOpen] ∧
    (out.2.getD 0 default).owe.task = "x" ∧ (out.2.getD 0 default).owe.place = 1 ∧
    (out.2.getD 0 default).owe.movedBack = true ∧ (out.2.getD 0 default).owe.failed = unreadFailure := by
  decide +kernel

/-! ## A readable task falls through, and a negative answer later makes it returnable

The related Go read and hold controls are `TestAnUnansweredForwardReadIsAskedOncePerSettle` and
`TestTheReturnPassRecordsTheVerifyingItHolds`.
-/

private def readableState : State := { stateWith readableR with runs := [runR] }
private def readableOut : State × List Effect := step readableState (NewSettle 100)

/-- The own-head answer stands and the run exists. Neither hold branch is selected. -/
theorem readable_fallback_guards :
    aTaskVerifies readableState.tasks = true ∧ (latestRunAt readableState.runs "r" 1).2 = true ∧
    readStands readableState readableR = true ∧ unreadable readableState readableR = false ∧
    returnsLacking readableState readableR = false ∧ rejoinsUnread readableState readableR = false ∧
    forwardWaits readableState readableR = ("h1", true) := by
  decide +kernel

/-- During verifying the readable implementation task stays passed and asks the forward read. -/
theorem readable_forward_asks_while_verifying :
    readableOut.1.tasks = [readableR, verifier] ∧ readableOut.1.lastEffect = 8 ∧
    readableOut.2 = [forwardEffect 8 "r"] := by
  decide +kernel

/-- A faulty last pass that holds the due forward read instead of asking it. -/
private def holdForwardPlant (st : Stepping) : Stepping :=
  let t := st.s.tasks.getD 0 default
  if (forwardWaits st.s t).2 then waitVerifying st 0 else returnLacking st

/-- The control rejects the plant: it holds `r` and emits nothing, unlike the real pass. -/
theorem readable_forward_rejects_hold_plant :
    let st : Stepping := { s := readableState, effects := [], «at» := 100 }
    let planted := holdForwardPlant st
    let actual := returnLacking st
    (forwardWaits st.s readableR).2 = true ∧ returnsLacking st.s readableR = false ∧
    rejoinsUnread st.s readableR = false ∧
    planted.s.tasks = [{ readableR with wait := WaitVerifying }, verifier] ∧ planted.effects = [] ∧
    actual.s.tasks = [readableR, verifier] ∧ actual.effects = [forwardEffect 8 "r"] := by
  decide +kernel

private def movedR : Task :=
  { readableR with forward := { «from» := "h1", to := "h2", carries := false } }

private def answeredState : State := { readableOut.1 with tasks := [movedR, verifier] }

/-- An answer that the change is not only merges of main makes the next return wait for verifying. -/
theorem negative_forward_answer_is_held :
    readStands answeredState movedR = true ∧ passMoved answeredState movedR = true ∧
    returnsLacking answeredState movedR = true ∧ (forwardWaits answeredState movedR).2 = false ∧
    let out := step answeredState (NewSettle 200)
    out.1.tasks = [{ movedR with wait := WaitVerifying }, verifier] ∧ out.1.lastEffect = 8 ∧ out.2 = [] := by
  decide +kernel

/-- If the own-head answer is missing too, the current run permits its read and the forward read. -/
theorem missing_own_head_also_asks :
    let t := { readableR with joinedInputs := [], readComparedKnown := false }
    let s := { readableState with tasks := [t, verifier] }
    (latestRunAt s.runs "r" 1).2 = true ∧ readStands s t = false ∧ unreadable s t = false ∧
    returnsLacking s t = false ∧ rejoinsUnread s t = false ∧ (forwardWaits s t).2 = true ∧
    let out := step s (NewSettle 100)
    out.1.tasks = [t, verifier] ∧ out.1.lastEffect = 9 ∧
    out.2 = [{ (default : Effect) with
                id := 8, kind := EffectReadInputs,
                inputs := { task := "r", attempt := 0, position := 1, entry := 1 } },
              forwardEffect 9 "r"] := by
  decide +kernel

/-! ## The nonempty rejoin branch is held

The related Go control is `TestATaskTheVerifyingGuardHoldsWaitsForTheVerifying`'s `unread` case.
-/

/-- `q` would rejoin and has an attesting place, so the due forward read does not get selected. -/
theorem nonempty_rejoin_is_held :
    let s := stateWith attesterQ
    aTaskVerifies s.tasks = true ∧ returnsLacking s attesterQ = false ∧
    rejoinsUnread s attesterQ = true ∧ attesterQ.line.isEmpty = false ∧
    (stepAt attesterQ (firstAttesting attesterQ)).2 = true ∧ (forwardWaits s attesterQ).2 = true ∧
    let out := step s (NewSettle 100)
    out.1.tasks = [{ attesterQ with wait := WaitVerifying }, verifier] ∧ out.1.lastEffect = 7 ∧ out.2 = [] := by
  decide +kernel

/-- Both held branches and both fallback branches in the same settle; reads follow task order. -/
theorem mixed_branches_one_settle :
    let s : State := { (default : State) with
      attests := true, runningAgentsKnown := true, lastEffect := 7,
      tasks := [emptyP, unreadX, attesterQ, readableR, verifier], runs := [runR] }
    aTaskVerifies s.tasks = true ∧ returnsLacking s unreadX = true ∧ rejoinsUnread s attesterQ = true ∧
    rejoinsUnread s emptyP = true ∧ emptyP.line = [] ∧ returnsLacking s readableR = false ∧
    rejoinsUnread s readableR = false ∧ (forwardWaits s emptyP).2 = true ∧
    (forwardWaits s unreadX).2 = true ∧ (forwardWaits s attesterQ).2 = true ∧
    (forwardWaits s readableR).2 = true ∧
    let out := step s (NewSettle 100)
    out.1.tasks = [emptyP, heldX, { attesterQ with wait := WaitVerifying }, readableR, verifier] ∧
    out.1.lastEffect = 9 ∧ out.2 = [forwardEffect 8 "p", forwardEffect 9 "r"] := by
  decide +kernel

/-! ## Deduplication within a stepping

The related Go test is `TestAnUnansweredForwardReadIsAskedOncePerSettle`. A later, separate settle
starts with a fresh effects list. The engine's outbox deduplication is outside this workflow copy.
-/

private def emptyZ : Task := { emptyP with id := "z" }
private def twoEmpty : State := { stateWith emptyP with tasks := [emptyP, emptyZ, verifier] }

/-- Two due pairs are emitted once each, in task order, with consecutive effect ids. -/
theorem two_fallback_reads_in_order :
    let out := returnLacking { s := twoEmpty, effects := [], «at» := 100 }
    out.s.tasks = [emptyP, emptyZ, verifier] ∧ out.s.lastEffect = 9 ∧
    out.effects = [forwardEffect 8 "p", forwardEffect 9 "z"] := by
  decide +kernel

/-- A prior matching read is retained and not repeated; the other pair is still emitted. -/
theorem prior_read_is_deduplicated :
    let previous := forwardEffect 3 "p"
    let out := returnLacking { s := twoEmpty, effects := [previous], «at» := 100 }
    out.s.tasks = [emptyP, emptyZ, verifier] ∧ out.s.lastEffect = 8 ∧
    out.effects = [previous, forwardEffect 8 "z"] := by
  decide +kernel

/-- Repeating the last pass in one stepping keeps the existing reads and effect counter. -/
theorem repeated_pass_keeps_reads :
    let first := returnLacking { s := twoEmpty, effects := [], «at» := 100 }
    let second := returnLacking first
    first.effects = [forwardEffect 8 "p", forwardEffect 9 "z"] ∧
    second.s.tasks = first.s.tasks ∧ second.s.lastEffect = first.s.lastEffect ∧
    second.effects = first.effects := by
  decide +kernel

/-- A separate settle has fresh effects and asks the still-unanswered pair again. -/
theorem separate_settle_reasks :
    let first := step (stateWith emptyP) (NewSettle 100)
    let second := step first.1 (NewSettle 200)
    first.1.tasks = [emptyP, verifier] ∧ first.1.lastEffect = 8 ∧ first.2 = [forwardEffect 8 "p"] ∧
    second.1.tasks = [emptyP, verifier] ∧ second.1.lastEffect = 9 ∧ second.2 = [forwardEffect 9 "p"] := by
  decide +kernel

/-! ## Counterexamples to the two old helper forms -/

/-- The held-return counterexample satisfies the helper's input contract, not just its Boolean guards. -/
private theorem held_contract : Rows.Contract heldStart.s := by
  unfold Rows.Contract Rows.ImplementsAtSteps
  decide +kernel

/-- Refutes the old `returnLacking_forward_asked_of_flags`: its contract, flag frames, membership
and due-read premises hold, but the held return has not emitted that read. -/
theorem old_due_read_was_asked_refuted :
    Rows.Contract heldStart.s ∧
    (returnLacking heldStart).s.attests = heldStart.s.attests ∧
    (returnLacking heldStart).s.lingers = heldStart.s.lingers ∧
    heldX ∈ (returnLacking heldStart).s.tasks ∧
    (forwardWaits (returnLacking heldStart).s heldX).2 = true ∧
    (returnLacking heldStart).effects.any (fun e => e.kind == EffectReadForward &&
      e.forward == { task := heldX.id, «from» := (forwardWaits (returnLacking heldStart).s heldX).1,
                     to := heldX.pullHead }) = false := by
  refine ⟨held_contract, ?_⟩
  decide +kernel

/-- Refutes the old whole-stepping equality in `returnLacking_verifying_full`, even with distinct ids
and a verifier: no replacement task list can account for the newly emitted effect. -/
theorem old_tasks_only_frame_refuted :
    (emptyStart.s.tasks.map (·.id)).Nodup ∧ aTaskVerifies emptyStart.s.tasks = true ∧
    ¬ ∃ L : List Task, returnLacking emptyStart = { emptyStart with s.tasks := L } := by
  refine ⟨by decide +kernel, by decide +kernel, ?_⟩
  rintro ⟨L, h⟩
  have different : (returnLacking emptyStart).effects ≠ emptyStart.effects := by decide +kernel
  have heq := congrArg (fun st : Stepping => st.effects) h
  change (returnLacking emptyStart).effects = emptyStart.effects at heq
  exact different heq

/-! ## The old unread frame needs the no-verifier premise

This is `Witnesses.OwnHeadRead.withC` with its own-head read lacking `a`, plus the distinct verifier
`v`. The related Go cases are `TestVerifyingReturnsLackingTable`'s
`read_lacking_while_verifying_stays_passed` and `TestTheReturnPassRecordsTheVerifyingItHolds`.
`SettleAttest.returnLacking_verifying_full` covers the actual hold at index 1, with the distinct ids
and verifying witness shown below.
-/

private def lackingC : Task :=
  Workflow.Witnesses.OwnHeadRead.cTask Workflow.Witnesses.OwnHeadRead.lacking PullRequestOpen

private def lackingFrameStart : Stepping :=
  let s := Workflow.Witnesses.OwnHeadRead.withC Workflow.Witnesses.OwnHeadRead.lacking PullRequestOpen
  { s := { s with tasks := s.tasks ++ [verifier] }, effects := [], «at» := 100 }

/-- All four old frame premises hold for every task, although a distinct task verifies and `c`
has a standing read that lacks `a`. -/
theorem lacking_frame_old_premises_with_verifier :
    (lackingFrameStart.s.tasks.map (·.id)).Nodup ∧ aTaskVerifies lackingFrameStart.s.tasks = true ∧
    (∀ t ∈ lackingFrameStart.s.tasks,
      UnreadRules.unreadCase lackingFrameStart.s t = false ∧ rejoinsUnread lackingFrameStart.s t = false ∧
      passMoved lackingFrameStart.s t = false ∧ (forwardWaits lackingFrameStart.s t).2 = false) ∧
    readStands lackingFrameStart.s lackingC = true ∧ readLacksInput lackingFrameStart.s lackingC = true ∧
    UnreadRules.lackingCase lackingFrameStart.s lackingC = true ∧
    returnsLacking lackingFrameStart.s lackingC = true ∧ lastImplementation lackingC = 1 := by
  decide +kernel

/-- The old pass returns `c` with its missing input; the actual pass holds it and emits nothing. -/
theorem lacking_frame_passes_diverge_while_verifying :
    let old := UnreadRules.lackingPass lackingFrameStart
    let actual := returnLacking lackingFrameStart
    old.s.tasks = [Workflow.Witnesses.OwnHeadRead.aTask, { lackingC with state := TaskRunning, pass := 1 }, verifier] ∧
    old.effects.map (·.kind) = [EffectOweTask, EffectOpen] ∧
    (old.effects.getD 0 default).owe.task = "c" ∧
    (old.effects.getD 0 default).owe.failed = Workflow.Witnesses.OwnHeadRead.cFailed ∧
    actual.s.tasks = [Workflow.Witnesses.OwnHeadRead.aTask, { lackingC with wait := WaitVerifying }, verifier] ∧
    actual.s.rows = lackingFrameStart.s.rows ∧ actual.s.lastEffect = lackingFrameStart.s.lastEffect ∧
    actual.effects = [] := by
  decide +kernel

/-- Thus the old frame conclusion is false on a state satisfying its four task premises. -/
theorem lacking_frame_old_conclusion_refuted :
    ¬ returnLacking lackingFrameStart = UnreadRules.lackingPass lackingFrameStart := by
  intro h
  have different :
      ((returnLacking lackingFrameStart).s.tasks.getD 1 default).state ≠
        ((UnreadRules.lackingPass lackingFrameStart).s.tasks.getD 1 default).state := by
    decide +kernel
  exact different (congrArg (fun st : Stepping => (st.s.tasks.getD 1 default).state) h)

/-! ## The old gate-unread frame also needs the no-verifier premise

The same `lackingFrameStart` has no gate rejoin, moved pass or due forward read. Its own-head read
lacks `a`, so the old gate pass returns `c` while the actual pass holds it. The related Go cases
are `TestVerifyingReturnsLackingTable`'s `read_lacking_while_verifying_stays_passed` and
`TestTheReturnPassRecordsTheVerifyingItHolds`.
-/

/-- All three old gate-frame premises hold for every task, but `v` verifies. -/
theorem gate_frame_old_premises_with_verifier :
    aTaskVerifies lackingFrameStart.s.tasks = true ∧
    (∀ t ∈ lackingFrameStart.s.tasks,
      GateUnreadRules.gateRejoins lackingFrameStart.s t = false ∧ passMoved lackingFrameStart.s t = false ∧
      (forwardWaits lackingFrameStart.s t).2 = false) ∧
    returnsLacking lackingFrameStart.s lackingC = true ∧ lastImplementation lackingC = 1 := by
  decide +kernel

/-- The old gate pass returns `c`; the actual pass holds the same `c` and emits no effect. -/
theorem gate_frame_passes_diverge_while_verifying :
    let old := GateUnreadRules.passedRejoinPass lackingFrameStart
    let actual := returnLacking lackingFrameStart
    old.s.tasks = [Workflow.Witnesses.OwnHeadRead.aTask, { lackingC with state := TaskRunning, pass := 1 }, verifier] ∧
    old.effects.map (·.kind) = [EffectOweTask, EffectOpen] ∧
    (old.effects.getD 0 default).owe.task = "c" ∧
    (old.effects.getD 0 default).owe.failed = Workflow.Witnesses.OwnHeadRead.cFailed ∧
    actual.s.tasks = [Workflow.Witnesses.OwnHeadRead.aTask, { lackingC with wait := WaitVerifying }, verifier] ∧
    actual.effects = [] := by
  decide +kernel

/-- Thus the gate frame's old conclusion is false on this state. -/
theorem gate_frame_old_conclusion_refuted :
    ¬ returnLacking lackingFrameStart = GateUnreadRules.passedRejoinPass lackingFrameStart := by
  intro h
  have different :
      ((returnLacking lackingFrameStart).s.tasks.getD 1 default).state ≠
        ((GateUnreadRules.passedRejoinPass lackingFrameStart).s.tasks.getD 1 default).state := by
    decide +kernel
  exact different (congrArg (fun st : Stepping => (st.s.tasks.getD 1 default).state) h)

/-! ## A moved pass is a rejoin case outside the old unread cases

The related Go hold control is `TestATaskTheVerifyingGuardHoldsWaitsForTheVerifying`. Here the
attester's own-head read stands, and the negative forward answer moves its pass instead.
-/

private def movedAttester : Task :=
  { attesterQ with
    joinedInputs := [{ key := "head:q", head := "h1" }], readComparedKnown := true,
    forward := { «from» := "h1", to := "h2", carries := false } }

/-- Refutes the unconditional old form of `GateUnreadRules.rejoinsUnread_iff`: the pass moved,
so the rejoin is selected although neither unread case holds. -/
theorem moved_attester_refutes_unconditional_rejoin_cases :
    let s := stateWith movedAttester
    aTaskVerifies s.tasks = true ∧ movedAttester.state = TaskPassed ∧ implements movedAttester = false ∧
    readStands s movedAttester = true ∧ unreadable s movedAttester = false ∧
    passMoved s movedAttester = true ∧ rejoinsUnread s movedAttester = true ∧
    GateUnreadRules.passedRejoins s movedAttester = false ∧
    GateUnreadRules.gateRejoins s movedAttester = false ∧
    rejoinsUnread s movedAttester ≠
      (GateUnreadRules.passedRejoins s movedAttester || GateUnreadRules.gateRejoins s movedAttester) := by
  decide +kernel

/-- The selected rejoin records the verifier, rather than joining while it verifies. -/
theorem moved_attester_rejoin_is_held :
    let st : Stepping := { s := stateWith movedAttester, effects := [], «at» := 100 }
    let out := returnLacking st
    out.s.tasks = [{ movedAttester with wait := WaitVerifying }, verifier] ∧
    out.s.lastEffect = 7 ∧ out.effects = [] := by
  decide +kernel

/-- Refutes the unconditional old form of `UnreadRules.returnsLacking_iff`: this implementing
task's own-head read stands and lacks nothing, but its pass moved. The related Go control is
`TestReadableImplementerAsksForwardWhileAnotherTaskVerifies`, followed by a negative answer. -/
theorem moved_implementer_refutes_unconditional_return_cases :
    let s := { stateWith movedR with runs := [runR] }
    aTaskVerifies s.tasks = true ∧ movedR.state = TaskPassed ∧ implements movedR = true ∧
    (latestRunAt s.runs movedR.id movedR.«at»).2 = true ∧ readStands s movedR = true ∧
    unreadable s movedR = false ∧ readLacksInput s movedR = false ∧ passMoved s movedR = true ∧
    returnsLacking s movedR = true ∧ UnreadRules.lackingCase s movedR = false ∧
    UnreadRules.unreadCase s movedR = false ∧
    (UnreadRules.lackingCase s movedR || UnreadRules.unreadCase s movedR) = false ∧
    returnsLacking s movedR ≠ (UnreadRules.lackingCase s movedR || UnreadRules.unreadCase s movedR) := by
  decide +kernel

/-! ## Forward reads and moved passes without a verifier

These one-task states have no verifier, so the counterexamples are independent of the verifying
hold. The related Go read control is `TestAnUnansweredForwardReadIsAskedOncePerSettle`.
-/

private def soloReadableState : State :=
  { (default : State) with
    attests := true, runningAgentsKnown := true, lastEffect := 7,
    tasks := [readableR], runs := [runR] }

private def soloReadable : Stepping := { s := soloReadableState, effects := [], «at» := 100 }

/-- The old no-return and own-head-read premises hold for the only task, but a forward read is due. -/
theorem solo_readable_old_guards :
    aTaskVerifies soloReadable.s.tasks = false ∧
    (latestRunAt soloReadable.s.runs readableR.id readableR.«at»).2 = true ∧
    readStands soloReadable.s readableR = true ∧ joinedCurrent soloReadable.s.tasks readableR = true ∧
    implementationInputs soloReadable.s.tasks readableR = [] ∧
    forwardWaits soloReadable.s readableR = ("h1", true) ∧
    (∀ t ∈ soloReadable.s.tasks,
      returnsLacking soloReadable.s t = false ∧ rejoinsUnread soloReadable.s t = false ∧
      UnreadRules.unreadCase soloReadable.s t = false ∧ GateUnreadRules.gateRejoins soloReadable.s t = false ∧
      passMoved soloReadable.s t = false ∧ ownHeadCovered t = true ∧ t.readComparedKnown = true ∧
      t.readCompared = (joinInputs soloReadable.s.tasks t).1 ∧
      joinedCurrent soloReadable.s.tasks t = true ∧ implementationInputs soloReadable.s.tasks t = []) := by
  decide +kernel

/-- The last pass emits the read; both old comparison passes leave the effects empty. -/
theorem solo_readable_forward_effect :
    (returnLacking soloReadable).s.tasks = [readableR] ∧ (returnLacking soloReadable).s.lastEffect = 8 ∧
    (returnLacking soloReadable).effects = [forwardEffect 8 "r"] ∧
    (UnreadRules.lackingPass soloReadable).s.tasks = [readableR] ∧
    (UnreadRules.lackingPass soloReadable).s.lastEffect = 7 ∧ (UnreadRules.lackingPass soloReadable).effects = [] ∧
    (GateUnreadRules.passedRejoinPass soloReadable).s.tasks = [readableR] ∧
    (GateUnreadRules.passedRejoinPass soloReadable).s.lastEffect = 7 ∧
    (GateUnreadRules.passedRejoinPass soloReadable).effects = [] := by
  decide +kernel

/-- The old no-op conclusion and both old frame equalities fail on that one-task state. -/
theorem solo_readable_refutes_old_noop_frames :
    returnLacking soloReadable ≠ soloReadable ∧
    returnLacking soloReadable ≠ UnreadRules.lackingPass soloReadable ∧
    returnLacking soloReadable ≠ GateUnreadRules.passedRejoinPass soloReadable := by
  have d0 : (returnLacking soloReadable).effects ≠ soloReadable.effects := by decide +kernel
  have d1 : (returnLacking soloReadable).effects ≠ (UnreadRules.lackingPass soloReadable).effects := by decide +kernel
  have d2 : (returnLacking soloReadable).effects ≠ (GateUnreadRules.passedRejoinPass soloReadable).effects := by
    decide +kernel
  exact ⟨fun h => d0 (congrArg Stepping.effects h), fun h => d1 (congrArg Stepping.effects h),
    fun h => d2 (congrArg Stepping.effects h)⟩

/-- A negative answer moves an implementing pass even with a current join and a standing read;
this refutes the old `SettlePasses.returnsLacking_read` without its moved-pass premise. -/
theorem solo_moved_refutes_old_returnsLacking_read :
    let s := { soloReadableState with tasks := [movedR] }
    aTaskVerifies s.tasks = false ∧ (latestRunAt s.runs movedR.id movedR.«at»).2 = true ∧
    readStands s movedR = true ∧ joinedCurrent s.tasks movedR = true ∧
    implementationInputs s.tasks movedR = [] ∧ unreadable s movedR = false ∧
    readLacksInput s movedR = false ∧ passMoved s movedR = true ∧
    returnsLacking s movedR = true ∧ rejoinsUnread s movedR = false := by
  decide +kernel

/-! ## A review approval carried beyond its original head

The fixture and its whole-settle control are `MergesOfMain.reviewState`,
`MergesOfMain.approvedMerge` and `MergesOfMain.review_carried_moves`. The Go parity test for that
control is `TestLean_MergesOfMain_review_carried_moves`.
-/

/-- The rule lets the review move on with a carried approval, but the old equality-based
`SettleAttest.moves_r3` guard would have blocked it. -/
theorem carried_review_refutes_old_moves_r3 :
    let s := MergesOfMain.reviewState MergesOfMain.carriedPair
    let t := MergesOfMain.approvedMerge MergesOfMain.carriedPair
    let row := SettleAttest.stepRow s t
    SettleAttest.MovesOn s t ∧ row.decision.head = "h1" ∧ t.pullHead = "h2" ∧
    (row.decision.head == t.pullHead) = false ∧ carriedTo t row.decision.head = true ∧
    ((stepAt t t.«at»).1.phase == Reviewing && !onMain t &&
      !(row.decision.state == DecisionApproved && row.decision.head == t.pullHead &&
        (!row.decision.person || row.commit != "" || row.record != ""))) = true ∧
    ((stepAt t t.«at»).1.phase == Reviewing && !onMain t &&
      !(row.decision.state == DecisionApproved && carriedTo t row.decision.head &&
        (!row.decision.person || row.commit != "" || row.record != ""))) = false := by
  decide +kernel

/-- The old head-equality premise of `lets_of_r3` implies the new carried-head premise. -/
theorem equal_head_implies_carried (t : Task) (head : String) (h : (head == t.pullHead) = true) :
    carriedTo t head = true := by
  simp [carriedTo, h]

end Workflow.Witnesses.VerifyingForward

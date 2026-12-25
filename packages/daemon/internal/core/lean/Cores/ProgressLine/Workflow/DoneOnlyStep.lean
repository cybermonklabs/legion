import Cores.ProgressLine.Workflow.DoneOnlyWalk

namespace ProgressLine
open _root_.Workflow

/-!
# Over every step: a task is made done only through the settle of the attestations

LEGION's decision of 2026-12-16 16:46Z (INFRA-3570): a revoked input "becomes done again only as any task does, through
`finishAttested`". `done_only_through_attestation` states it over every event of the copy's `step`, from every state
with distinct task ids on a plan that attests: a task that does not merge, done in the output and not done in the
input, holds a pass from every attester that reads it, in the output's evidence (`AttestedByAll`, the passes the
gate of the settle reads).

The proof: before a step makes any task done it may write evidence (`keepAttestations` in rule 17, a reviewer's
approval or rejection in `settleRound`), and it makes no task done that does not merge (`NoNew`); from there every
function keeps `KeepsDone` (`DoneOnlyWalk.lean`), whose only maker of done tasks is the settle's finish, through its
gate (`KeepsDone.finishPass`). A report reaches its move through `C5Reach.ReachAt` (`C5Reach.lean`).
-/

namespace Workflow

set_option linter.unusedSimpArgs false

open DoneOnly

namespace DoneOnly

/-- `x` keeps the step's input `s`'s plan and task shapes, and holds no task done that `s` does not hold done, but
where it merges or the plan does not attest: what a step writes before it makes any task done. -/
def NoNew (s : State) (x : Stepping) : Prop :=
  (s.tasks.map (·.id)).Nodup ∧ x.s.attests = s.attests ∧ x.s.tasks.map shape = s.tasks.map shape ∧
    ∀ i, (x.s.tasks.getD i default).state = TaskDone →
      (s.tasks.getD i default).state = TaskDone ∨ merges (x.s.tasks.getD i default) = true ∨ s.attests = false

/-- What the statement reads of a step's stepping `x` from its input `s`: `s`'s plan and shapes, and each task done
in `x` that is not done in `s` merges, or the plan does not attest, or every attester reading it holds a pass for it
in `x`'s evidence. -/
def DoneSince (s : State) (x : Stepping) : Prop :=
  x.s.attests = s.attests ∧ x.s.tasks.map shape = s.tasks.map shape ∧
    ∀ i, (x.s.tasks.getD i default).state = TaskDone →
      (s.tasks.getD i default).state = TaskDone ∨ merges (x.s.tasks.getD i default) = true ∨ s.attests = false ∨
        AttestedByAll x.s (x.s.tasks.getD i default).id

theorem NoNew.refl {s : State} (hN : (s.tasks.map (·.id)).Nodup) (E : List Effect) (t : Core.Time) :
    NoNew s { s, effects := E, «at» := t } := by sorry

theorem NoNew.same {s : State} {x y : Stepping} (h : NoNew s x) (ht : y.s.tasks = x.s.tasks)
    (hat : y.s.attests = x.s.attests) : NoNew s y := by sorry

theorem NoNew.put {s : State} {x y : Stepping} {i : Nat} {T : Task} (h : NoNew s x)
    (ht : y.s.tasks = putTask x.s.tasks i T) (hat : y.s.attests = x.s.attests)
    (hsh : shape T = shape (x.s.tasks.getD i default)) (hst : T.state = (x.s.tasks.getD i default).state) :
    NoNew s y := by sorry

theorem NoNew.doneSince {s : State} {x : Stepping} (h : NoNew s x) : DoneSince s x := by sorry

/-- The stepping a step writes before it makes any task done is a reference for the walk. -/
theorem NoNew.toKeeps {s : State} {x : Stepping} (h : NoNew s x) : KeepsDone x x := by sorry

theorem DoneSince.keeps {s : State} {y z : Stepping} (h : DoneSince s y) (hk : KeepsDone y z) : DoneSince s z := by sorry

theorem NoNew.keeps {s : State} {x y : Stepping} (h : NoNew s x) (hk : KeepsDone x y) : DoneSince s y := by sorry

end DoneOnly

/-! ## What a step writes before it makes a task done -/

theorem joinedOf_ok (u : Task) (r : Report) : shape (joinedOf u r) = shape u ∧ (joinedOf u r).state = u.state := by sorry

theorem NoNew.keepAttestations {s : State} {x : Stepping} {ti : Nat} {r : Report} {kept : List Attestation}
    (h : NoNew s x) : NoNew s (keepAttestations x ti r kept) := by sorry

theorem pre_noNew {s : State} {t : Core.Time} {r : Report} {st : Stepping} (hN : (s.tasks.map (·.id)).Nodup)
    (h : C5Reach.Pre s t r st) : NoNew s st := by sorry

/-- A reviewer's round: its approval or rejection writes evidence before any task is made done, then the move or the
return keeps `KeepsDone` from there; a stuck round writes no task. -/
theorem settleRound_doneSince {s : State} {x : Stepping} {ti : Nat} {row : Row} {before : Round} {at' : Core.Time}
    {c : Handoff} {n : Notice} {w : StepRecord} (h : NoNew s x) (hti : ti < x.s.tasks.length) :
    DoneSince s (settleRound x ti row before at' c n w) := by sorry

/-- A taken report's stepping before the settle: what rule 17 writes, then at most one move of its own task. -/
theorem reachAt_doneSince {s : State} {t : Core.Time} {r : Report} {st : Stepping}
    (hN : (s.tasks.map (·.id)).Nodup) (hti : Case.index s r < s.tasks.length) (h : C5Reach.ReachAt s t r st) :
    DoneSince s st := by sorry

/-! ## The events -/

/-- What the statement reads of a step's output: a stepping whose state it is, `DoneSince` from the input. -/
def DoneOut (s : State) (out : State × List Effect) : Prop := ∃ x : Stepping, out.1 = x.s ∧ DoneSince s x

theorem doneOut_same {s : State} (hN : (s.tasks.map (·.id)).Nodup) (E : List Effect) : DoneOut s (s, E) := by sorry

theorem doneOut_of {s : State} {X : Stepping} (h : DoneSince s X) : DoneOut s (X.s, X.effects) := by sorry

theorem doneOut_keeps {s : State} {a X : Stepping} (ha : NoNew s a) (h : KeepsDone a X) :
    DoneOut s (X.s, X.effects) := by sorry

theorem doneOut_refuse {s : State} {a X : Stepping} {status : Int64} {code w : String} (ha : NoNew s a)
    (h : KeepsDone a X) : DoneOut s (refuse X status code w) := by sorry

theorem doneOut_refuseSpent {s : State} {a X : Stepping} {r : Report} {code w : String} (ha : NoNew s a)
    (h : KeepsDone a X) : DoneOut s (refuseSpent X r code w) := by sorry

theorem doneOut_report (s : State) (t : Core.Time) (r : Report) (hN : (s.tasks.map (·.id)).Nodup) :
    DoneOut s (report s t r) := by sorry

set_option maxHeartbeats 1000000 in
theorem doneOut_pullRequestEvent (s : State) (t : Core.Time) (p : PullRequestEvent)
    (hN : (s.tasks.map (·.id)).Nodup) : DoneOut s (pullRequestEvent s t p) := by sorry

theorem doneOut_agentAvailable (s : State) (at_ : Core.Time) (g : Int64) (point : Option WorkPoint)
    (hN : (s.tasks.map (·.id)).Nodup) : DoneOut s (agentAvailable s at_ g point) := by sorry

/-- An `AwaitAgent` changes nothing, ends the task's wait (and owes its start at once, `enterReady`, where the core
does not owe it yet), or holds it in a wait (`waitAgent`): S2's answers (`AwaitAgentRepeat.awaitAgent_cases`), none of
which makes a task done. -/
theorem doneOut_awaitAgent (s : State) (t : Core.Time) (start : Owe) (hN : (s.tasks.map (·.id)).Nodup) :
    DoneOut s (awaitAgent s t start) := by sorry

/-- Every step of the copy, from a state with distinct task ids, writes what `DoneSince` reads. -/
theorem step_doneOut (s : State) (e : Event) (hN : (s.tasks.map (·.id)).Nodup) : DoneOut s (step s e) := by sorry

/-! ## The statement -/

/-- Over every event, from every state with distinct task ids on a plan that attests: a task the step leaves done,
that does not merge and that the input does not hold done, holds a pass from every attester that reads it, in the
output's evidence (`AttestedByAll`, the passes the gate of the settle reads). So a revoked input (or any task) is done
again only as the settle of the attestations makes it done, once each attester of it attested it again. -/
def DoneOnlyThroughAttestation (stepFn : State → Event → State × List Effect) : Prop :=
  ∀ (s : State) (e : Event), (s.tasks.map (·.id)).Nodup → s.attests = true →
    ∀ T ∈ (stepFn s e).1.tasks, T.state = TaskDone → merges T = false →
      (∀ U ∈ s.tasks, U.id = T.id → U.state ≠ TaskDone) → AttestedByAll (stepFn s e).1 T.id

/-- The copy's `step` makes a task done only through the settle of the attestations. -/
theorem done_only_through_attestation : DoneOnlyThroughAttestation step := by sorry

/-- The statement's case occurs: a settle makes done a passed task, which does not merge, whose attestation is
complete (`SettleAttest.completeCase`). -/
theorem done_only_through_attestation_coverage :
    (SettleAttest.completeCase.s.tasks.map (·.id)).Nodup ∧ SettleAttest.completeCase.s.attests = true ∧
    (SettleAttest.completeCase.s.tasks.getD 0 default).state = TaskPassed ∧
    ((step SettleAttest.completeCase.s (NewSettle 300)).1.tasks.getD 0 default).state = TaskDone ∧
    merges ((step SettleAttest.completeCase.s (NewSettle 300)).1.tasks.getD 0 default) = false := by sorry

end Workflow

end ProgressLine

import Cores.Workflow.ProgressClose
import Cores.Workflow.ProgressWhole
import Cores.Workflow.ProgressKept

/-!
# Two configurations the close leaves with no next move (INFRA-6532)

`CloseProgress step` (`ProgressWhole.lean`) is false over today's copy. `ProgressClose.lean` names each configuration of
the close's result that has no next move (`Excluded`). This file builds two states the close leaves with no next move:
the state `s` keeps the invariant (`Inv`), the close with no engine acts between its events (`closeFact step s 5 []`,
`mid = []`: `Settle`, then `AgentAvailable`) keeps it and meets its contract (`CloseOK step 5 [] s`: both events mint
ids above 0), and the issue, which wants agents, does not progress there.

Neither is an ordering inside the settle: no pass of the settle handles them, and the close changes no task
(`close_static`).

* `passedMerge_control`: a passed merge task, which implements nothing, holds in its read no head a tester read. No
  exclusion names it now: the result breaks `Kept` (`PassedNoMerge`), which every fact keeps
  (`ProgressPassedNoMerge.lean`), so no state a fact reaches from `Kept` holds it. It was `cx_mergeMissingAttestationHead`.
* `cx_headsRecorded`: a need passed at no commit and with no pull request; the result keeps `Kept`.

The three ordering configurations this file once held (`FinishOwed`, `StaleJoinUnrejoined`, `AttestationReleasable`,
each from one pull-request event over the fixture `w`, `u`, `t`) are gone: the settle now runs its pass until a pass
changes nothing (`settleAttestations`, `Step.lean`), so its result is a fixpoint of the pass (`settle_fixpoint`,
`SettleFixpoint.lean`, LEGION 2026-12-18 01:41Z) and holds none of the three. Their states and facts are planted
against the old single pass in `Faults/FinishOwed.lean`, `Faults/StaleJoinUnrejoined.lean` and
`Faults/AttestationReleasable.lean`.

`cx_missingAttestationHead` (a tester's join lacks the head another attester read, over the state `sD`) is gone: LEGION's
decision of 2026-12-18 08:34Z (#10082) applies the attestation-head fence only to a task that implements or merges
(`AttestHeadScope.fence_scope`), so the copy's finish now makes that tester done (`AttestHeadScope.tester_finishes`).
Its state is planted against the old fence in `Faults/SiblingHeadsWait.lean`, its route in
`Witnesses/SiblingTesters.lean`.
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
instance (l : List Effect) : Decidable (IdsPositive l) := by unfold IdsPositive; infer_instance
instance (s : State) (t : Task) : Decidable (IdleCarried s t) := by unfold IdleCarried; infer_instance
instance (s : State) (t : Task) : Decidable (Carried s t) := by unfold Carried; infer_instance
instance (P : List (String × Int64)) (s : State) : Decidable (Ledger P s) := by unfold Ledger; infer_instance
instance (s : State) : Decidable (Occupants s) := by unfold Occupants; infer_instance
instance (s : State) : Decidable (NoHolds s) := by unfold NoHolds; infer_instance
instance (s : State) (t : Task) : Decidable (OpenTask s t) := by unfold OpenTask; infer_instance
instance (s : State) (t : Task) : Decidable (OpenAttesting s t) := by unfold OpenAttesting; infer_instance

/-- `Inv` of a concrete state: the needs are acyclic under the rank `r`, and every other part is decided. -/
macro "inv_dec " r:term : tactic =>
  `(tactic| (unfold Inv; exact ⟨by unfold Contract; refine ⟨?_, ?_, ?_, ⟨$r, ?_⟩, ?_⟩ <;> decide +kernel,
    by decide +kernel, by decide +kernel, by decide +kernel⟩))

/-- The close with no engine acts between its events (`mid = post = []`) meets its contract where its `Settle` and its
`AgentAvailable` each mint ids above 0. -/
theorem closeOK_nil {s : State} {tm : Core.Time} (h1 : IdsPositive (step s (NewSettle tm)).2)
    (h2 : IdsPositive (step (step s (NewSettle tm)).1 (NewAgentAvailable tm (step s (NewSettle tm)).1.generation)).2) :
    CloseOK step tm [] [] s :=
  ⟨h1, rfl, h2, rfl, trivial⟩

/-! ## Reading progress -/

/-- An issue that wants agents with an open task that has no next move does not progress. -/
theorem not_progressing_at {reaches : Notice → Prop} {s : State} {t : Task} (hout : s.outOfWorkflow = false)
    (ho : OpenTask s t) (h : ¬ NextMove reaches s t) : ¬ Progressing reaches s :=
  fun hp => h (hp hout t ho)

/-! ## The steps -/

def implStep : LineStep :=
  { (default : LineStep) with phase := Implementing, role := Implementer, claim := "i", implements := true }

def testStep : LineStep :=
  { (default : LineStep) with phase := Testing, role := Tester, claim := "q", attests := true }

def reviewStep : LineStep := { (default : LineStep) with phase := Reviewing, role := Reviewer, claim := "r" }

def mergeStep : LineStep := { (default : LineStep) with phase := Merging, role := Merger, claim := "m" }

/-! ## A passed merge task: `Kept` excludes it -/

/-- `w` implements and is done at `hw`. -/
def wDone : Task := { (default : Task) with
  id := "w", line := [implStep], «at» := 1, state := TaskDone, passedHead := "hw", joinedHead := "hw",
  joinedInputs := [{ key := "head:w", head := "hw" }] }

/-- `v` tests `w`, does not read `t`, and is done. -/
def vDone : Task := { (default : Task) with
  id := "v", line := [testStep], «at» := 1, state := TaskDone, needs := ["w"], passedHead := "hv", joinedHead := "hv",
  joinedInputs := [{ key := "head:v", head := "hv" }, { key := "w", head := "hw" }] }

/-- `t` is the merge task, the plan's one sink: it tests `w`, then merges, implements nothing, needs `w` and `v`, and
passed. Its join holds `v` at `hv`, `w` at `hw` and its own head, and no `attestation:w:v:1`. Its read of its own head
compared what it needs now (`readInputs`: `attestation:w:v:1` at `r`, `v` at `hv`, `w` at `hw`), so it stands. -/
def tM : Task := { (default : Task) with
  id := "t", line := [testStep, mergeStep], «at» := 2, state := TaskPassed, needs := ["w", "v"], passedHead := "h",
  joinedHead := "h",
  joinedInputs := [{ key := "head:t", head := "h" }, { key := "v", head := "hv" }, { key := "w", head := "hw" }],
  readComparedKnown := true,
  readCompared := [{ key := "attestation:w:v:1", head := "r" }, { key := "v", head := "hv" }, { key := "w", head := "hw" }] }

/-- `t` and `v` each attested `w` at `hw` passing. `v` read at `r`. -/
def sM : State := { (default : State) with
  generation := 1, attests := true, tasks := [wDone, vDone, tM], runningAgentsKnown := true,
  evidence := [{ (default : Attestation) with
                  task := "w", attester := "t", position := 1, entry := 1, sourceHead := "hw", readHead := "rt",
                  verdict := VerdictPass },
               { (default : Attestation) with
                  task := "w", attester := "v", position := 1, entry := 2, sourceHead := "hw", readHead := "r",
                  verdict := VerdictPass }] }

/-- The rank of the needs `v → w`, `t → w`, `t → v`. -/
def rankM (x : String) : Nat := if x = "w" then 0 else if x = "v" then 1 else 2

/-- **A passed merge task, which `Kept` excludes.** LEGION's decision of 2026-12-18 08:34Z (#10082) keeps the
attestation-head fence for a task that merges (`containsAttestationHeads`, `Attest.lean`), and its decision of 19:40Z
rejoins the merge task that waits at its gate with a read lacking such a head (`gateReadLacksHead`;
`Witnesses/ReachMergeMissing.lean`'s route now moves). Here the merge task `t` implements nothing, needs both `w` and
`v` (one sink, as Go's plan check asks, `plan/validate.go:831`), and has passed. Its join is current and its own
evidence covers `w`, but its read holds no `attestation:w:v:1`: `v`, which does not read `t`, read `w` at `r`. So the
finish waits for `t`'s read to hold `r`, no rule takes `t`, the close changes no task (`close_static`), `t` waits for no
task and has no next move. The state keeps `Inv`, and breaks `PassedNoMerge` (a passed task that merges): the copy
passes a task only through `doneState`, which gives done to a task that merges, and the engine's move to passed takes
a task that does not merge, so every fact keeps `PassedNoMerge` (`factOf_passedNoMerge`) and no state a fact reaches
from `Kept` is this one. It was the exclusion `MergeMissingAttestationHead`'s counterexample
(`cx_mergeMissingAttestationHead` at `infra-6532/progress-b` f790b3b4). -/
theorem passedMerge_control :
    Inv sM ∧ Inv (closeFact step sM 5 [] []) ∧ CloseOK step 5 [] [] sM ∧ ¬ PassedNoMerge sM ∧
      ¬ Kept (closeFact step sM 5 [] []) ∧ ¬ Progressing (fun _ => True) (closeFact step sM 5 [] []) := by
  refine ⟨by inv_dec rankM, by inv_dec rankM, closeOK_nil (by decide +kernel) (by decide +kernel),
    by unfold PassedNoMerge; decide +kernel,
    fun hK => absurd hK.passedNoMerge (by unfold PassedNoMerge; decide +kernel), ?_⟩
  exact not_progressing_at (t := (closeFact step sM 5 [] []).tasks.getD 2 default) (by decide +kernel)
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

def sE : State :=
  { (default : State) with generation := 1, attests := true, tasks := [uE, tE], runningAgentsKnown := true }

/-- The rank of the need `t → u`. -/
def rankE (x : String) : Nat := if x = "t" then 1 else 0

/-- **Finding `HeadsRecorded`, not an ordering. It is reachable where a step can pass at no commit and with no pull
request.** The copy's `passAttested` takes the row's commit, else the review's approved head, else the task's own pull
request's head. The copy's `report` moves an implementer's completion that has no commit while the issue's pull
request lets an implementation move. Whether the API takes such a completion is not read here; the daemon's completion
route refuses a blank commit from an implementer (`api/handoff.go:351` at daemon-cutover 3e5132c7). ProgressProof
classes this as a finding. `u` is done with an empty passed head. So `t`'s join is never ready (`joinInputs`), its
finish waits for a current join, and `returnLacking` returns it only where its join is ready or its head cannot be
read. The close changes no task (`close_static`). `u` is done, so `t` waits for no task (M6 needs `u` open). Its own
head's read stands, so it has no next move. -/
theorem cx_headsRecorded :
    Inv sE ∧ Inv (closeFact step sE 5 [] []) ∧ CloseOK step 5 [] [] sE ∧ Kept (closeFact step sE 5 [] []) ∧
      ¬ HeadsRecorded (closeFact step sE 5 [] []) ∧ ¬ Progressing (fun _ => True) (closeFact step sE 5 [] []) := by
  refine ⟨by inv_dec rankE, by inv_dec rankE, closeOK_nil (by decide +kernel) (by decide +kernel),
    ⟨by unfold PassReadHead; decide +kernel, by unfold PassedNoMerge; decide +kernel⟩, fun h => ?_, ?_⟩
  · exact h ((closeFact step sE 5 [] []).tasks.getD 1 default) (by decide +kernel)
      ((closeFact step sE 5 [] []).tasks.getD 0 default) (by decide +kernel) (Or.inl (by decide +kernel))
      (by decide +kernel)
  · exact not_progressing_at (t := (closeFact step sE 5 [] []).tasks.getD 1 default) (by decide +kernel)
      (by decide +kernel)
      (not_nextMove (by decide +kernel) (by decide +kernel) (by decide +kernel) (by decide +kernel)
        (by decide +kernel))

/-! ## The control: the close changes no task -/

/-- **The two configurations are static: the close changes no task.** -/
theorem close_static : (closeFact step sM 5 [] []).tasks = sM.tasks ∧ (closeFact step sE 5 [] []).tasks = sE.tasks := by
  decide +kernel

/-! ## The part is false -/

/-- **`CloseProgress step` is false**, by `passedMerge_control` (a state of `Inv`), at the close with no engine acts
(`mid = post = []`). -/
theorem closeProgress_false_heads : ¬ CloseProgress step := by
  intro h
  obtain ⟨h0, h1, hC, -, -, hn⟩ := passedMerge_control
  exact hn (h (fun _ => True) sM 5 [] [] h0 h1 hC (fun _ _ _ => trivial))

/-- info: 'Workflow.Progress.Close.CxOrdering.passedMerge_control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms passedMerge_control

/--
info: 'Workflow.Progress.Close.CxOrdering.cx_headsRecorded' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms cx_headsRecorded

/-- info: 'Workflow.Progress.Close.CxOrdering.close_static' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms close_static

/--
info: 'Workflow.Progress.Close.CxOrdering.closeProgress_false_heads' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms closeProgress_false_heads

end CxOrdering
end Close
end Progress
end Workflow

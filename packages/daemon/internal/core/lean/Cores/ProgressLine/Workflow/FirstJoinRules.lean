import Cores.ProgressLine.Workflow.SettleAttest

namespace ProgressLine
open _root_.Workflow

/-!
# A wait for attestation before a first join is rejoined (LEGION 2026-12-19 11:30:16Z, option (a), INFRA-6532)

ClassifyJoinWait's case (iii), ProgressProof's `fj_moves` (`scratch/ReportG2/FJ.lean` on `infra-6532/progress-e`): a
maintainer requests changes at an attester's first join. `x` implements nothing and waits for its first join, with no
run of its reviewer, so the fail evidence of its input `a` is written at entry 0, `a` goes back to its implementation,
and the attestation wait replaces `x`'s join wait (`returnAttested`), its joined head "". After `a` passes again, the
settle skipped `x`: its reviewer's row holds a person's request for changes and no completion, so its work does not
stand (the core's `core/workflow/attest.go:1026-1027` on #10082's 6f689188; main's `workflow/attestation.go:712-716` on
fe34fe7a). On 1921529e the rejoin of a task whose work stands and was rejected could not apply: `x` has no report of
its own, and its reviewer's start was the one held behind the join. LEGION ruled option (a): once its inputs pass
again, the settle rejoins a task that waits for attestation with an empty joined head (`RejoinsUnjoined`). It does not
change what a rejection does to the waiting task. On this copy the settle already rejoins every attester waiting ready
whose work does not stand (LEGION 2026-12-18 08:34Z, item (9), #10082, cb2c4582: `RejoinsWaiting`, `Step.lean`'s
`settlePass`), of which `RejoinsUnjoined` is a case (`rejoinsWaiting_of_unjoined`), so the ruling needs no clause of
its own here.

- `UnjoinedIn p`: the rule over a pass `p`. The copy's pass keeps it (`unjoined_in`, from `SettleAttest.unjoined_rejoins`).
- `fjCase`: `fj_moves`'s state in the copy's words after the request for changes and `a`'s pass again (`fjState`). The
  pass rejoins `x` at its review, running, waiting for its join at attempt 2 with its pass counted, and asks the join
  (`fj_rejoins`); the whole settle does the same (`fj_settle_rejoins`). `Faults/FirstJoinStalls.lean` plants the skip.
- Controls: `x` with a joined head is in no case of `RejoinsUnjoined` and is rejoined all the same, by the rejoin of an
  attester whose work does not stand (`joined_rejoins`; 9610de69's control, which left it waiting, is false on this
  copy: `joined_waits_old_false`); `x` while `a` is back at its implementation is left as it was by the pass and by
  the whole settle (`not_ready_waits`: its join is not ready, so the rejection's wait stands until `a` passes again).
-/

namespace Workflow.FirstJoinRules

open Workflow _root_.ProgressLine.Workflow.SettleAttest

/-! ## The rule over a pass -/

/-- LEGION's ruling of 2026-12-19 11:30:16Z over a pass `p`: where the tasks' ids are distinct, on a plan that attests
and a tree that does not linger, each task waiting for attestation before its first join whose join is ready
(`RejoinsUnjoined`), its first attesting place on its line, is rejoined by `p` (back at that place, running, waiting for
its join at the next attempt, its Pass raised) and its join is asked. -/
def UnjoinedIn (p : Stepping → Stepping) : Prop :=
  ∀ st : Stepping, (st.s.tasks.map (·.id)).Nodup → st.s.attests = true → st.s.lingers = false →
    ∀ j, j < st.s.tasks.length → RejoinsUnjoined st.s (st.s.tasks.getD j default) →
      (stepAt (st.s.tasks.getD j default) (firstAttesting (st.s.tasks.getD j default))).2 = true →
      (p st).s.tasks.getD j default = Rejoined (st.s.tasks.getD j default) ∧
        ∃ m, (p st).effects = st.effects ++ m ∧ AsksJoin (st.s.tasks.getD j default) m

/-- The copy's pass keeps the rule. -/
theorem unjoined_in : UnjoinedIn settlePass := fun st hN ha hl j hj hR hok => unjoined_rejoins st hN ha hl j hj hR hok

/-! ## `fj_moves`'s state, `a` passed again -/

def implStep : LineStep :=
  { (default : LineStep) with
    phase := Implementing, role := Implementer, claim := "LEG-9/impl", implements := true, type := TypeImplementation }

def reviewStep : LineStep :=
  { (default : LineStep) with phase := Reviewing, role := Reviewer, claim := "LEG-9/rev", attests := true, type := TypeReview }

def acceptStep : LineStep :=
  { (default : LineStep) with
    phase := Accepting, role := Architect, claim := "LEG-9/architect", type := "acceptance", owner := true }

/-- `a` implements; the request for changes sent it back once, and its implementer passed it again at `a1`. -/
def aPassed : Task :=
  { (default : Task) with
    id := "a", line := [implStep], «at» := 1, state := TaskPassed, pass := 1, passedHead := "a1", joinedHead := "a1",
    joinedInputs := [{ key := "head:a", head := "a1" }], pullState := PullRequestOpen, pullHead := "a1" }

/-- `a` back at its implementation, not passed again. -/
def aReturned : Task := { aPassed with state := TaskRunning }

/-- `x` implements nothing, needs `a`, and its line is a review that attests `a`, then the owner's acceptance. The
request for changes at its first join wrote its attestation wait over its join wait: it runs at its review and waits
for attestation at join attempt 1, with the joined head `joined` ("" before any join). Its own pull request stands open
at `a1`. -/
def xWaiting (joined : String) : Task :=
  { (default : Task) with
    id := "x", line := [reviewStep, acceptStep], «at» := 1, state := TaskRunning, wait := WaitAttestation,
    needs := ["a"], joinedHead := joined, joinAttempt := 1, pullState := PullRequestOpen, pullHead := "a1" }

/-- `x`'s reviewer's row: the maintainer's request for changes at `a1`, a person's, and no completion. -/
def xRow : Row :=
  { (default : Row) with
    task := "x", place := 1, role := Reviewer,
    decision := { (default : ReviewDecision) with
      state := DecisionChangesRequested, head := "a1", body := "a is wrong", person := true } }

/-- The fail evidence of `a` the request for changes wrote, at entry 0: `x`'s reviewer has no run. -/
def aFails : Attestation :=
  { (default : Attestation) with
    task := "a", attester := "x", position := 1, entry := 0, attempt := 1, sourceHead := "a1", readHead := "a1",
    verdict := VerdictFail }

/-- `a`'s implementer's run of entry `n` at place 1. -/
def aRun (n : Int64) : Run :=
  { (default : Run) with task := "a", place := 1, role := Implementer, claim := "LEG-9/impl", entry := n, given := true }

/-- The issue's state after the request for changes, with `a` as `a` and `x`'s joined head `joined`. -/
def fjState (a : Task) (joined : String) : State :=
  { (default : State) with
    issue := "LEG-9", tree := "LEG-9", generation := 2, owner := "LEG-9/architect", attests := true,
    pullRequest := { (default : PullRequest) with state := PullRequestOpen, head := "a1", number := 9, task := "x" },
    tasks := [a, xWaiting joined], rows := [xRow], evidence := [aFails],
    runs := [aRun 1, aRun 2] }

/-- The settle's input after `a`'s pass again. -/
def fjCase : Stepping := { s := fjState aPassed "", effects := [], «at» := 300 }

/-- Control: `x` with a joined head. -/
def joinedCase : Stepping := { fjCase with s := fjState aPassed "x0" }

/-- Control: `a` back at its implementation. -/
def returnedCase : Stepping := { fjCase with s := fjState aReturned "" }

theorem fj_ids : (fjCase.s.tasks.map (·.id)).Nodup := by decide +kernel

/-- **The rule on `fj_moves`'s state.** `x` waits for attestation before its first join and `a` passed again, so the pass
rejoins `x`: at its review (place 1), running, waiting for its join at attempt 2 with its pass counted, and the join is
asked. -/
theorem fj_rejoins :
    RejoinsUnjoined fjCase.s (fjCase.s.tasks.getD 1 default) ∧
    (settlePass fjCase).s.tasks.getD 1 default = Rejoined (fjCase.s.tasks.getD 1 default) ∧
    (∃ m, (settlePass fjCase).effects = fjCase.effects ++ m ∧ AsksJoin (fjCase.s.tasks.getD 1 default) m) ∧
    ((settlePass fjCase).s.tasks.getD 1 default).«at» = 1 ∧
    ((settlePass fjCase).s.tasks.getD 1 default).state = TaskRunning ∧
    ((settlePass fjCase).s.tasks.getD 1 default).wait = WaitJoin ∧
    ((settlePass fjCase).s.tasks.getD 1 default).joinAttempt = 2 ∧
    ((settlePass fjCase).s.tasks.getD 1 default).pass = 1 := by
  have hR : RejoinsUnjoined fjCase.s (fjCase.s.tasks.getD 1 default) := by decide +kernel
  obtain ⟨h1, h2⟩ := unjoined_in fjCase fj_ids rfl rfl 1 (by decide) hR (by decide +kernel)
  refine ⟨hR, h1, h2, ?_⟩
  rw [h1]
  decide +kernel

/-- The whole settle, its pass repeated until a pass changes nothing, leaves `x` rejoined the same way. -/
theorem fj_settle_rejoins :
    ((settleAttestations fjCase).s.tasks.getD 1 default).«at» = 1 ∧
    ((settleAttestations fjCase).s.tasks.getD 1 default).state = TaskRunning ∧
    ((settleAttestations fjCase).s.tasks.getD 1 default).wait = WaitJoin ∧
    ((settleAttestations fjCase).s.tasks.getD 1 default).joinAttempt = 2 ∧
    ((settleAttestations fjCase).s.tasks.getD 1 default).pass = 1 ∧
    (settleAttestations fjCase).effects.any
      (fun f => f.kind == EffectJoin && f.join.task == "x" && f.join.attempt == 2 && f.join.place == 1) = true := by
  decide +kernel

/-- **Control: a joined head.** The same state with `x`'s joined head `x0`: it is in no case of the ruled clause
(`RejoinsUnjoined`), but on this copy the pass rejoins it all the same, and the whole settle leaves it waiting for its
join: the settle rejoins every attester waiting ready whose work does not stand (`RejoinsWaiting`; LEGION 2026-12-18
08:34Z, item (9), #10082, cb2c4582, `WorkUnstoodRules.lean`), of which `RejoinsUnjoined` is a case
(`rejoinsWaiting_of_unjoined`). -/
theorem joined_rejoins :
    ¬ RejoinsUnjoined joinedCase.s (joinedCase.s.tasks.getD 1 default) ∧
    RejoinsWaiting joinedCase.s (joinedCase.s.tasks.getD 1 default) ∧
    (settlePass joinedCase).s.tasks.getD 1 default = Rejoined (joinedCase.s.tasks.getD 1 default) ∧
    ((settleAttestations joinedCase).s.tasks.getD 1 default).wait = WaitJoin := by
  decide +kernel

/-- The control as 9610de69 stated it on 1921529e, before cb2c4582's rule: `x` with a joined head left waiting for its
attestation. False on this copy, where the settle rejoins every attester whose work does not stand (`joined_rejoins`). -/
theorem joined_waits_old_false :
    ¬ (¬ RejoinsUnjoined joinedCase.s (joinedCase.s.tasks.getD 1 default) ∧
      (settlePass joinedCase).s.tasks.getD 1 default = joinedCase.s.tasks.getD 1 default ∧
      (settleAttestations joinedCase).s.tasks.getD 1 default = joinedCase.s.tasks.getD 1 default ∧
      ((settleAttestations joinedCase).s.tasks.getD 1 default).wait = WaitAttestation) := by
  decide +kernel

/-- **Control: inputs not all passed again.** The same state with `a` back at its implementation: `x`'s join is not
ready, and the pass and the whole settle leave `x` waiting for its attestation as the rejection left it. -/
theorem not_ready_waits :
    ¬ JoinReady returnedCase.s (returnedCase.s.tasks.getD 1 default) ∧
    ¬ RejoinsUnjoined returnedCase.s (returnedCase.s.tasks.getD 1 default) ∧
    (settlePass returnedCase).s.tasks.getD 1 default = returnedCase.s.tasks.getD 1 default ∧
    (settleAttestations returnedCase).s.tasks.getD 1 default = returnedCase.s.tasks.getD 1 default ∧
    ((settleAttestations returnedCase).s.tasks.getD 1 default).wait = WaitAttestation := by
  decide +kernel

/-- info: 'ProgressLine.Workflow.FirstJoinRules.unjoined_in' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms unjoined_in
/-- info: 'ProgressLine.Workflow.FirstJoinRules.fj_rejoins' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms fj_rejoins
/-- info: 'ProgressLine.Workflow.FirstJoinRules.fj_settle_rejoins' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms fj_settle_rejoins
/-- info: 'ProgressLine.Workflow.FirstJoinRules.joined_rejoins' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms joined_rejoins
/-- info: 'ProgressLine.Workflow.FirstJoinRules.joined_waits_old_false' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms joined_waits_old_false
/-- info: 'ProgressLine.Workflow.FirstJoinRules.not_ready_waits' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms not_ready_waits

end Workflow.FirstJoinRules

end ProgressLine

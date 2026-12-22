import Cores.Workflow.Proofs

/-!
# SilentRound: a review round that answers nothing and tells no one

LEGION's progress decision of 2026-12-17 23:07Z (INFRA-3570): a reviewer's completion whose review round answers
nothing moves no task and returns none, so the step opens the round (`openRound`): since c2101c3a the core opens the
round obligation itself (the generic `EffectOpen` of kind `round`), whose points tell the issue's architect.

`settleRoundSilent` is the copy's `settleRound` with its one change from f3e2446f (`origin/infra-6532/row7-row8-fix`),
which opened no round: every exit that moves nothing leaves the stepping as it is (no `roundOpens`), so the completion
is taken with no effect at all and nothing ever wakes the round (ProgressProof's case (ii)). The rest follows the copy's
current text (S3: the fact that caused the settle, `by_`; the work on main; a review step's rerun at the merge).
`RoundOpens` states the rule over any such function: at the reviewer's completion (`byCompletion`; S3: a round settled
at another fact opens nothing, the completion's round already stands for it), where the task runs, waits for nothing
and is owed to no one (`roundDue`), its round stands (`roundStands`) and does not wait on GitHub (`roundWaits`;
INFRA-6532 spec R7, revised 2026-12-19: a round waiting on GitHub's merge-state answer holds no obligation, so it asks
none), a round that answers nothing emits an effect.

`openRoundRule` proves it of the copy; `refutes_open` refutes the plant at a reachable stepping, `controls` shows the
copy emits the round there and after a linked rejection's tell, and that neither emits one while the task is owed.
-/

namespace Workflow.Faults.SilentRound

open Workflow

/-- The copy's `settleRound` with f3e2446f's change: no round opened at any exit; the rest as at c2101c3a. -/
def settleRoundSilent (st : Stepping) (ti : Nat) (row : Row) (by_ : String) («at» : Core.Time) (carried : Handoff)
    (ended : Notice) (worked : StepRecord) : Stepping := Id.run do
  let mut st := st
  let t := st.s.tasks.getD ti default
  let r := reviewRound st.s t row «at»
  if r.outcome == .roundRejected then
    if onMain t then
      let told := tellRejection st t row r.other by_
      if by_ != byCompletion then
        return told
      if reviewRerun t then
        return rerunPassed told ti (rolePlace t Reviewer) worked
      return moveOn told ti carried ended worked
    let (returns, st') := rejectedAttestation st t row
    st := st'
    if !returns then
      return tellRejection st t row r.other by_
    if reviewRerun t then
      st := clearReruns st ti
    let carried := if row.commit == "" && row.record == "" then (default : Handoff) else carried
    st := returnWork st ti 0 carried r.body ended worked
    return if by_ != byCompletion && heldInput st.s ti then waitVerifying st ti else st
  else if r.outcome == .roundApproved then
    if reviewRerun t then
      return rerunPassed st ti (rolePlace t Reviewer) worked
    let (approves, st') := approveAttestation st t row
    st := st'
    if !approves then
      return st
    return moveOnWithApproval st ti carried ended worked row.decision.head st.s.pullRequest.number
  else if r.outcome == .roundStuck then
    return tellStuck st t row r by_
  return st

/-- At the reviewer's completion, a round that answers nothing emits an effect, where its task runs, waits for nothing
and is owed to no one, and its round stands and does not wait on GitHub. Restated for INFRA-6532 spec R7, revised
2026-12-19 (changed by the rule): a round that waits on GitHub, or a task whose round no longer stands, asks no round
effect. -/
def RoundOpens (f : Stepping → Nat → Row → String → Core.Time → Handoff → Notice → StepRecord → Stepping) : Prop :=
  ∀ st ti row at' c n w, roundDue st ti = true → roundStands (st.s.tasks.getD ti default) = true →
    roundWaits st.s (st.s.tasks.getD ti default) = false →
    (reviewRound st.s (st.s.tasks.getD ti default) row at').outcome = .roundOpen →
      (f st ti row byCompletion at' c n w).effects ≠ st.effects

/-- The copy's `settleRound` on a round that is open, at the reviewer's completion: its last exit, `roundOpens`. -/
theorem settleRound_open_completion {st : Stepping} {ti : Nat} {row : Row} {at' : Core.Time} {c : Handoff}
    {n : Notice} {w : StepRecord}
    (ho : (reviewRound st.s (st.s.tasks.getD ti default) row at').outcome = .roundOpen) :
    settleRound st ti row byCompletion at' c n w = roundOpens st ti byCompletion := by
  have e1 : (RoundOutcome.roundOpen == RoundOutcome.roundRejected) = false := by decide
  have e2 : (RoundOutcome.roundOpen == RoundOutcome.roundApproved) = false := by decide
  have e3 : (RoundOutcome.roundOpen == RoundOutcome.roundStuck) = false := by decide
  unfold settleRound
  simp only [Id.run, ho, e1, e2, e3, Bool.false_eq_true, ↓reduceIte]
  all_goals rfl

/-- The copy keeps the rule: an open round emits exactly its round's open. -/
theorem openRoundRule : RoundOpens settleRound := by
  intro st ti row at' c n w hdue hstands hwait hopen
  rw [settleRound_open_completion hopen]
  unfold roundOpens
  simp only [beq_self_eq_true, ↓reduceIte]
  unfold openRound
  dsimp only
  simp only [hdue, hstands, hwait, Bool.not_false, Bool.and_self, ↓reduceIte]
  show st.effects ++ [_] ≠ st.effects
  intro he
  have := congrArg List.length he
  simp at this

/-! ## The steppings -/

def reviewStep : LineStep :=
  { (default : LineStep) with phase := Reviewing, role := Reviewer, claim := "v", attests := true, type := TypeReview }
def mergeStep : LineStep := { (default : LineStep) with phase := Merging, role := Merger, claim := "merger" }
def implStep : LineStep :=
  { (default : LineStep) with phase := Implementing, role := Implementer, claim := "i", implements := true,
                              type := TypeImplementation }

def aTask : Task :=
  { (default : Task) with
    id := "a", line := [implStep], «at» := 1, state := TaskPassed, passedHead := "a1", joinedHead := "a1",
    joinedInputs := [{ key := "head:a", head := "a1" }], pullState := PullRequestOpen, pullHead := "a1" }

/-- Integration task `c` at its reviewer's place, its own pull request open at `c1`. -/
def cTask : Task :=
  { (default : Task) with
    id := "c", line := [reviewStep, mergeStep], «at» := 1, state := TaskRunning, needs := ["a"], joinedHead := "c1",
    joinedInputs := [{ key := "a", head := "a1" }], joinAttempt := 1, pullState := PullRequestOpen, pullHead := "c1" }

def linkedRejected : PullRequest :=
  { (default : PullRequest) with
    state := PullRequestOpen, head := "l1", repo := "o/r", number := 13, mergeState := "clean",
    decision := { (default : ReviewDecision) with state := DecisionChangesRequested, head := "l1", body := "L: fix" } }

def reviewerRow (d : ReviewDecision) : Row :=
  { (default : Row) with task := "c", place := 1, role := Reviewer, decision := d }

def base (linked : List PullRequest) (owed : List Owed) : Stepping :=
  { s := { (default : State) with
      issue := "L-7", tree := "L-1", generation := 3, owner := "L-1/architect", attests := true,
      pullRequest := { (default : PullRequest) with
        state := PullRequestOpen, head := "c1", repo := "o/r", number := 12, task := "c", mergeState := "clean" },
      tasks := [aTask, cTask],
      runs := [
        { (default : Run) with task := "a", place := 1, role := Implementer, claim := "i", entry := 1, given := true },
        { (default : Run) with task := "c", place := 1, role := Reviewer, claim := "v", entry := 1, given := true }],
      rows := [reviewerRow default], linked, owed },
    effects := [], «at» := 200 }

/-- (ii-b) The open round: no decision anywhere, nothing owed. -/
def openCase : Stepping := base [] []
/-- (ii-a) ProgressProof's case: a linked pull request requests changes while the own row holds no decision, so the
round is rejected and the rejection returns nothing (LEGION 2026-12-17 22:48Z (iv)). -/
def undecidedCase : Stepping := base [linkedRejected] []
/-- The control: the same open round while `c` is owed to its reviewer, so no round opens. -/
def owedCase : Stepping := base [] [{ (default : Owed) with effect := 7, claim := "v", task := "c" }]

def worked : StepRecord :=
  { (default : StepRecord) with task := "c", place := 1, role := Reviewer, claim := "v", entry := 1 }

/-! ## The facts, the controls and the refutation -/

theorem facts :
    roundDue openCase 1 = true ∧ roundStands cTask = true ∧ roundWaits openCase.s cTask = false ∧
    (reviewRound openCase.s cTask (reviewerRow default) 200).outcome = .roundOpen ∧
    roundDue undecidedCase 1 = true ∧
    (reviewRound undecidedCase.s cTask (reviewerRow default) 200).outcome = .roundRejected ∧
    (rejectedAttestation undecidedCase cTask (reviewerRow default)).1 = false ∧
    roundDue owedCase 1 = false := by
  decide +kernel

/-- The controls: the copy opens the round at the open round and after the linked rejection's tell, where the plant
opens none; where `c` is owed, neither opens one. Restated for c2101c3a (old form: the kinds `[EffectRound]` and
`[EffectRoleMessage, EffectRound]`, and the round effect's words to the reviewer, `(·.message.role) = [Reviewer]`):
the core's round open is the generic `EffectOpen` of kind `round` and carries no words to the reviewer (`roundWords`
is gone; the planted fault `Faults/RoundOpenRouted.lean`), so the last conjunct reads the obligation's kind. -/
theorem controls :
    ((settleRound openCase 1 (reviewerRow default) byCompletion 200 default default worked).effects.map (·.kind)) =
      [EffectOpen] ∧
    ((settleRound undecidedCase 1 (reviewerRow default) byCompletion 200 default default worked).effects.map
      (·.kind)) = [EffectRoleMessage, EffectOpen] ∧
    (settleRoundSilent openCase 1 (reviewerRow default) byCompletion 200 default default worked).effects = [] ∧
    ((settleRoundSilent undecidedCase 1 (reviewerRow default) byCompletion 200 default default worked).effects.map
      (·.kind)) = [EffectRoleMessage] ∧
    (settleRound owedCase 1 (reviewerRow default) byCompletion 200 default default worked).effects = [] ∧
    (settleRoundSilent owedCase 1 (reviewerRow default) byCompletion 200 default default worked).effects = [] ∧
    ((settleRound openCase 1 (reviewerRow default) byCompletion 200 default default worked).effects.map
      (·.«open».kind)) = [ObligationRound] := by
  decide +kernel

theorem refutes_open : ¬ RoundOpens settleRoundSilent := by
  intro h
  exact h openCase 1 (reviewerRow default) 200 default default worked facts.1 facts.2.1 facts.2.2.1 facts.2.2.2.1
    controls.2.2.1

/-- info: 'Workflow.Faults.SilentRound.settleRound_open_completion' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms settleRound_open_completion
/-- info: 'Workflow.Faults.SilentRound.openRoundRule' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms openRoundRule
/-- info: 'Workflow.Faults.SilentRound.facts' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms facts
/-- info: 'Workflow.Faults.SilentRound.controls' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms controls
/-- info: 'Workflow.Faults.SilentRound.refutes_open' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes_open

end Workflow.Faults.SilentRound

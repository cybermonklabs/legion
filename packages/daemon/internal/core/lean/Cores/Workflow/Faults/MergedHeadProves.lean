import Cores.Workflow.OwnHeadRead
import Cores.Workflow.Witnesses.OwnHeadRead

/-!
# MergedHeadProves: a merged pull request taken for the read of a task's head, refuted by
`finishAttested_reads_own_head`

The copy at `infra-6532/input-return` 611406bf, the Go core at `infra-3570/daemon-cutover` 9cfcd6d2
(`core/workflow/attest.go:1026-1031`), and main's engine before cybermonklabs/legion#9982 all take a pull request merged
at a task's joined head as proof that the head is covered (`oldOwnHeadCovered`, its pull request read).
`oldFinishAttested` is the copy's finish with that proof, as it stood.

On #9982's first case (`Witnesses.OwnHeadRead`: `c` passed at `head-c`, its pass carrying its join's input `a@head-a`,
its pull request merged at `head-c`, no read of `head-c`), the planted finish makes `c` done, and `c`'s record names no
read of `head-c`: `c` is finalized at a head no read showed holds `a`. `refutes` reads `FinishesOnOwnHeadRead`;
`control`: the copy's finish leaves `c` passed and asks the read of `head-c`, the planted one makes `c` done and asks
none.
-/

namespace Workflow.Faults.MergedHeadProves

open Workflow Workflow.OwnHeadRead Workflow.Witnesses.OwnHeadRead

/-- The copy's `ownHeadCovered` at 611406bf: a read of `t`'s joined head, or, with its pull request read, the pull
request merged at that head. -/
def oldOwnHeadCovered (t : Task) (withPull : Bool) : Bool :=
  t.joinedHead != "" && (headOf t.joinedInputs ("head:" ++ t.id) == t.joinedHead ||
    withPull && t.pullState == PullRequestMerged && t.pullHead == t.joinedHead)

def oldPassedHeadCurrent (t : Task) : Bool :=
  t.joinedHead != "" && (t.pullState == "" || t.pullHead == t.joinedHead) && oldOwnHeadCovered t true

def oldQueueAttestationRead (st : Stepping) (s : State) (t : Task) : Stepping :=
  if !inputsDone s.tasks t ||
      t.joinedHead != "" && joinedCurrent s.tasks t && containsAttestationHeads s t && oldOwnHeadCovered t true then st
  else
    let (run, ok) := latestRunAt s.runs t.id t.«at»
    if !ok then st
    else
      let read : ReadInputs := { task := t.id, attempt := t.joinAttempt, position := t.«at», entry := run.entry }
      if st.effects.any (fun e => e.kind == EffectReadInputs && e.inputs == read) then st
      else (emit st { (default : Effect) with kind := EffectReadInputs, inputs := read }).2

/-- The copy's `finishPass` at 611406bf. -/
def oldFinishPass (st : Stepping) : Stepping := Id.run do
  let round := st.s
  let mut st := st
  for t in round.tasks do
    if !implements t || !stepsPassed t then
      continue
    for a in round.evidence do
      if a.task == t.id && a.sourceHead == t.passedHead && a.verdict == VerdictPass then
        st := tellInputHead st t.id t.passedHead "passed" a.readHead
  let mut i := 0
  for t in round.tasks do
    if t.state != TaskPassed then
      i := i + 1
      continue
    st := oldQueueAttestationRead st round t
    if !inputsDone round.tasks t || !joinedCurrent round.tasks t || !taskAttested round t.id ||
        !attesterCovered round t || !containsAttestationHeads round t || !oldPassedHeadCurrent t then
      i := i + 1
      continue
    let done := st.s.tasks.getD i default
    st := { st with s.tasks := putTask st.s.tasks i { done with state := TaskDone, wait := "" } }
    i := i + 1
  return st

def oldFinishRounds : Nat → Stepping → Stepping
  | 0, st => st
  | fuel + 1, st =>
    let round := st.s
    let st := oldFinishPass st
    if doneTasks st.s.tasks == doneTasks round.tasks then st else oldFinishRounds fuel st

/-- The copy's `finishAttested` at 611406bf. -/
def oldFinishAttested (st : Stepping) : Stepping :=
  oldFinishRounds (st.s.tasks.length + 1) st

/-- The control: on #9982's first case (`OwnHeadRead.unreadCase`) the copy's finish leaves `c` passed and asks the read
of `head-c`; the planted finish makes `c` done, asks no read, and `c`'s record holds only the input its pass carried. -/
theorem control :
    ((finishAttested unreadCase).s.tasks.getD 1 default).state = TaskPassed ∧
    (finishAttested unreadCase).effects.map (·.inputs) = [cRead] ∧
    ((oldFinishAttested unreadCase).s.tasks.getD 1 default).state = TaskDone ∧
    (oldFinishAttested unreadCase).effects = [] ∧
    ((oldFinishAttested unreadCase).s.tasks.getD 1 default).joinedInputs = Witnesses.OwnHeadRead.carried ∧
    ((oldFinishAttested unreadCase).s.tasks.getD 1 default).joinedHead = "head-c" ∧
    ((oldFinishAttested unreadCase).s.tasks.getD 1 default).id = "c" ∧
    (unreadCase.s.tasks.getD 1 default).state = TaskPassed := by
  decide +kernel

/-- `finishAttested_reads_own_head` refuses the planted finish: it makes `c`, ordinary work, done, `c` was passed, and
`c`'s record names no read of its joined head `head-c`. -/
theorem refutes : ¬ FinishesOnOwnHeadRead oldFinishAttested := by
  intro h
  obtain ⟨-, -, hd, -, hji, hjh, hid, hp⟩ := control
  have hpr : ((oldFinishAttested unreadCase).s.tasks.getD 1 default).pullRequestWork = false := by decide +kernel
  have hR := ((h unreadCase 1 hd (by rw [hp]; decide)).read hpr).2.1
  unfold ownKey at hR
  rw [hji, hjh, hid] at hR
  exact absurd hR (by decide +kernel)

/-- info: 'Workflow.Faults.MergedHeadProves.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control
/-- info: 'Workflow.Faults.MergedHeadProves.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes

end Workflow.Faults.MergedHeadProves

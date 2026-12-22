import Cores.Workflow.Step

/-!
# A pass carries across merges of main

Each pass of a step that attests a task, and the owner's
acceptance, stand at the head the step read and at each later head to which only merges of main lead from it, whatever
such a merge changes; any other new commit on the task's branch makes them stale, so that those steps run again.
Dispatch decides which commits are merges of main (the merge window's conflict worker, `base_merges_only`); the core
asks it for the pair it needs (`read_forward`, `ReadForward`) and the loader gives the answer back (`Task.forward`).

The copy reads one rule, `carriedTo t head` (`PassStands`), at both places a pass meets the pull request's head: the
merge's gate at the task's joined head (`passedHeadCurrent`), and the settle at a review's approved head
(`settleAttestations`, `Step.lean`).

- `carriedTo_iff`: the copy's `carriedTo` is the rule `PassStands`.
- `gate_reads_rule`: the merge's gate is current exactly where the joined head is not empty, the task has no pull
  request or the rule holds at the joined head, and the read of the joined head stands.
- `moved_gate_shut`: where Dispatch answered that a commit that is no merge of main leads from the joined head to the
  pull request's head (`movedFrom`), the gate is not current.
- `moved_returns`: and the settle's last pass returns such a task that implements to its last implementation step
  (`returnsLacking`), and rejoins one that implements nothing (`rejoinsUnread`), passed or waiting at the merge's
  gate, wherever the read of its joined head stands.
- Kernel-checked runs of the copy's `step` on a `Settle`, at the gate (a passed task whose pull request moved after
  its pass) and at the review (a merge task waiting at its gate at its review, approved behind the pull request's
  head): carried by a merge of main, the task goes on (`passed_carried_done`, `review_carried_moves`); moved by a
  commit that is no merge of main, it returns or rejoins (`passed_moved_returns`, `review_moved_rejoins`); with no
  answer yet, the read is asked and the task waits (`passed_unanswered_asks`, `review_unanswered_asks`).

A stale approval at a review step that is not the merge's gate is not entered again: the review keeps waiting.
-/

namespace Workflow

namespace MergesOfMain

/-- The rule: a pass at `head` stands at the head `t`'s own pull request holds: `head` is that head, or Dispatch answered
that only merges of main lead from `head` to it. -/
def PassStands (t : Task) (head : String) : Prop :=
  head = t.pullHead ∨ (head ≠ "" ∧ t.forward = ({ «from» := head, to := t.pullHead, carries := true } : Forward))

/-- The copy's `carriedTo` is the rule. -/
theorem carriedTo_iff (t : Task) (head : String) : carriedTo t head = true ↔ PassStands t head := by
  unfold carriedTo PassStands
  simp only [Bool.or_eq_true, Bool.and_eq_true, beq_iff_eq, bne_iff_ne, ne_eq]

/-- The merge's gate reads the rule at the task's joined head. -/
theorem gate_reads_rule (s : State) (t : Task) :
    passedHeadCurrent s t = true ↔
      t.joinedHead ≠ "" ∧ (t.pullState = "" ∨ PassStands t t.joinedHead) ∧ readStands s t = true := by
  rw [← carriedTo_iff]
  unfold passedHeadCurrent
  simp only [Bool.and_eq_true, Bool.or_eq_true, bne_iff_ne, ne_eq, beq_iff_eq, and_assoc]

/-- The rule a merge's gate `gate` meets: it is current on `t` exactly where `t`'s joined head is not empty, its pull
request, where it has one, stands at that head or at a head to which only merges of main lead from it (`PassStands`),
and the read of its joined head stands. The rule says nothing of how a review, a dismissal or a request for changes on
GitHub acts: the copy reads the review row as it is. -/
def GateCarries (gate : State → Task → Bool) : Prop :=
  ∀ s t, gate s t = true ↔ t.joinedHead ≠ "" ∧ (t.pullState = "" ∨ PassStands t t.joinedHead) ∧ readStands s t = true

/-- **The carry.** The copy's merge's gate meets the rule. -/
theorem gate_carries : GateCarries passedHeadCurrent := gate_reads_rule

/-- A commit that is no merge of main shuts the gate: where Dispatch answered that one leads from the joined head to the
pull request's head, the gate is not current. -/
theorem moved_gate_shut (s : State) (t : Task) (h : movedFrom t t.joinedHead = true) :
    passedHeadCurrent s t = false := by
  unfold movedFrom at h
  simp only [Bool.and_eq_true, beq_iff_eq, bne_iff_ne, ne_eq] at h
  obtain ⟨⟨⟨hs, -⟩, hne⟩, hf⟩ := h
  cases hp : passedHeadCurrent s t
  · rfl
  · exfalso
    obtain ⟨-, hc, -⟩ := (gate_reads_rule s t).1 hp
    rcases hc with hc | hc | ⟨-, hc⟩
    · rw [hs] at hc
      exact absurd hc (by decide)
    · exact hne hc
    · rw [hf] at hc
      exact Bool.false_ne_true (congrArg Forward.carries hc)

/-- A task that waits at its merge's gate waits for its attestation, and merges. -/
theorem waitsAtMergeGate_wait {t : Task} (h : waitsAtMergeGate t = true) : t.wait = WaitAttestation ∧ merges t = true := by
  unfold waitsAtMergeGate at h
  simp only [Bool.and_eq_true, beq_iff_eq] at h
  exact ⟨h.1.1.1.1, h.1.1.1.2⟩

/-- The steps run again: on a plan that attests, in a tree that does not linger, a task whose work is not on main,
passed or waiting at its merge's gate, the read of whose joined head stands, and whose pull request a commit that is no
merge of main moved off that head, is returned by the settle's last pass where it implements and rejoined where it
implements nothing. -/
theorem moved_returns (s : State) (t : Task) (ha : s.attests = true) (hl : s.lingers = false) (hm : onMain t = false)
    (hw : t.state = TaskPassed ∨ t.state = TaskRunning ∧ waitsAtMergeGate t = true)
    (hr : readStands s t = true) (hmv : movedFrom t t.joinedHead = true) :
    (implements t = true → returnsLacking s t = true) ∧ (implements t = false → rejoinsUnread s t = true) := by
  have hg : (t.state == TaskPassed || waitsAtMergeGate t) = true := by
    rcases hw with hw | ⟨-, h2⟩
    · simp [hw]
    · simp [h2]
  have hp : passMoved s t = true := by
    unfold passMoved
    rw [hg, hr, hmv]
    rfl
  have hst : (t.state == TaskPassed || t.state == TaskRunning && t.wait == WaitAttestation && merges t) = true := by
    rcases hw with hw | ⟨h1, h2⟩
    · simp [hw]
    · obtain ⟨h3, h4⟩ := waitsAtMergeGate_wait h2
      simp [h1, h3, h4]
  refine ⟨fun hi => ?_, fun hi => ?_⟩
  · unfold returnsLacking
    simp [ha, hl, hm, hst, hi, hp]
  · unfold rejoinsUnread
    simp [ha, hl, hm, hst, hi, hp]

/-! ## At the gate: a passed task whose pull request moved after its pass -/

def implStep : LineStep := { (default : LineStep) with phase := Implementing, role := Implementer, claim := "i", implements := true }

/-- Task `a` implements, passed at `h1`, joined at `h1`, and the read of its own head `h1` stands; its own pull request is
open at `h2`, and the loader gives the answer `f` to the read of the pair. -/
def passedTask (f : Forward) : Task :=
  { (default : Task) with
    id := "a", line := [implStep], «at» := 1, state := TaskPassed, passedHead := "h1", joinedHead := "h1",
    joinedInputs := [{ key := "head:a", head := "h1" }], pullState := PullRequestOpen, pullHead := "h2",
    readComparedKnown := true, forward := f }

def passedState (f : Forward) : State :=
  { (default : State) with
    attests := true, tasks := [passedTask f], runningAgentsKnown := true,
    runs := [{ (default : Run) with task := "a", place := 1, role := Implementer, claim := "i", entry := 1, given := true }] }

/-- Only merges of main lead from `h1` to `h2`. -/
def carriedPair : Forward := { «from» := "h1", to := "h2", carries := true }

/-- A commit that is no merge of main leads from `h1` to `h2`. -/
def movedPair : Forward := { «from» := "h1", to := "h2", carries := false }

/-- Carried by a merge of main, the passed task is done on the read of `h1`. -/
theorem passed_carried_done :
    ((Workflow.step (passedState carriedPair) (NewSettle 300)).1.tasks.getD 0 default).state = TaskDone := by
  decide +kernel

/-- Moved by a commit that is no merge of main, the passed task returns to its implementation step, one pass counted,
its implementer's start owed naming the head the pull request moved to. -/
theorem passed_moved_returns :
    let out := Workflow.step (passedState movedPair) (NewSettle 300)
    (out.1.tasks.getD 0 default).state = TaskRunning ∧ (out.1.tasks.getD 0 default).«at» = 1 ∧
      (out.1.tasks.getD 0 default).pass = 1 ∧
      (out.2.any fun e => e.kind == EffectOweTask && e.owe.failed.moved == "h2") = true := by
  decide +kernel

/-- With no answer yet, the passed task waits, and the read of the pair is asked. -/
theorem passed_unanswered_asks :
    let out := Workflow.step (passedState default) (NewSettle 300)
    (out.1.tasks.getD 0 default).state = TaskPassed ∧
      (out.2.any fun e => e.kind == EffectReadForward &&
        e.forward == ({ task := "a", «from» := "h1", to := "h2" } : ReadForward)) = true := by
  decide +kernel

/-! ## At the review: a merge task waiting at its gate at its review, approved behind the head -/

def reviewStep : LineStep := { (default : LineStep) with phase := Reviewing, role := Reviewer, claim := "r" }

def mergeStep : LineStep := { (default : LineStep) with phase := Merging, role := Merger, claim := "m" }

/-- Task `d` implements and is done at `hd`. -/
def doneInput : Task :=
  { (default : Task) with id := "d", line := [implStep], «at» := 1, state := TaskDone, passedHead := "hd", joinedHead := "hd" }

/-- The merge task `m` needs `d`; it waits at its merge's gate at its review, place 1, joined at `h1` (its own head's
read stands for `d` at `hd`); its own pull request is open at `h2`, and the loader gives the answer `f`. -/
def approvedMerge (f : Forward) : Task :=
  { (default : Task) with
    id := "m", line := [reviewStep, mergeStep], «at» := 1, state := TaskRunning, wait := WaitAttestation,
    needs := ["d"], joinedHead := "h1", joinedInputs := [{ key := "d", head := "hd" }, { key := "head:m", head := "h1" }],
    pullState := PullRequestOpen, pullHead := "h2", readCompared := [{ key := "d", head := "hd" }],
    readComparedKnown := true, forward := f }

/-- `m`'s review row is completed and approved at `h1`; the run of its review stands. -/
def reviewState (f : Forward) : State :=
  { (default : State) with
    attests := true, tasks := [doneInput, approvedMerge f], runningAgentsKnown := true,
    runs := [{ (default : Run) with task := "m", place := 1, role := Reviewer, claim := "r", entry := 1, given := true }],
    rows := [{ (default : Row) with
      task := "m", place := 1, role := Reviewer, claim := "r", completed := 5, commit := "h1", verdict := VerdictPass,
      decision := { (default : ReviewDecision) with state := DecisionApproved, head := "h1", entry := 1 } }] }

/-- Carried by a merge of main, the approval at `h1` stands at `h2`: `m` passes its review and its gate, and goes on
to its merge. -/
theorem review_carried_moves :
    ((Workflow.step (reviewState carriedPair) (NewSettle 300)).1.tasks.getD 1 default).«at» = 2 := by
  decide +kernel

/-- Moved by a commit that is no merge of main, `m` is joined again: its review runs again on a new join. -/
theorem review_moved_rejoins :
    let out := Workflow.step (reviewState movedPair) (NewSettle 300)
    (out.1.tasks.getD 1 default).«at» = 1 ∧ (out.1.tasks.getD 1 default).wait = WaitJoin ∧
      (out.1.tasks.getD 1 default).pass = 1 := by
  decide +kernel

/-- With no answer yet, `m` waits at its review, and the read of the pair is asked. -/
theorem review_unanswered_asks :
    let out := Workflow.step (reviewState default) (NewSettle 300)
    (out.1.tasks.getD 1 default).wait = WaitAttestation ∧
      (out.2.any fun e => e.kind == EffectReadForward &&
        e.forward == ({ task := "m", «from» := "h1", to := "h2" } : ReadForward)) = true := by
  decide +kernel

end MergesOfMain

end Workflow

/-- info: 'Workflow.MergesOfMain.carriedTo_iff' depends on axioms: [propext] -/
#guard_msgs in #print axioms Workflow.MergesOfMain.carriedTo_iff
/-- info: 'Workflow.MergesOfMain.gate_reads_rule' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.MergesOfMain.gate_reads_rule
/-- info: 'Workflow.MergesOfMain.gate_carries' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.MergesOfMain.gate_carries
/-- info: 'Workflow.MergesOfMain.moved_gate_shut' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.MergesOfMain.moved_gate_shut
/-- info: 'Workflow.MergesOfMain.waitsAtMergeGate_wait' depends on axioms: [propext] -/
#guard_msgs in #print axioms Workflow.MergesOfMain.waitsAtMergeGate_wait
/-- info: 'Workflow.MergesOfMain.moved_returns' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.MergesOfMain.moved_returns
/-- info: 'Workflow.MergesOfMain.passed_carried_done' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.MergesOfMain.passed_carried_done
/-- info: 'Workflow.MergesOfMain.passed_moved_returns' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.MergesOfMain.passed_moved_returns
/-- info: 'Workflow.MergesOfMain.passed_unanswered_asks' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.MergesOfMain.passed_unanswered_asks
/-- info: 'Workflow.MergesOfMain.review_carried_moves' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.MergesOfMain.review_carried_moves
/-- info: 'Workflow.MergesOfMain.review_moved_rejoins' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.MergesOfMain.review_moved_rejoins
/-- info: 'Workflow.MergesOfMain.review_unanswered_asks' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.MergesOfMain.review_unanswered_asks

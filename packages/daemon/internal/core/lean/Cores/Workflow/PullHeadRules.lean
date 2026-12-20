import Cores.Workflow.UnreadRules
import Cores.Workflow.SettlePasses
import Cores.Workflow.SettleAttest

/-!
# A pull request that moved after the pass, and an approval that is not at the head

LEGION's decisions of 2026-12-18 08:34Z on #10082 (INFRA-3570), for the progress guarantee's exclusions
`PullMovedAfterPass` and `ApprovalNotAtHead` (`local/progress-open-exclusions.md`, items 1 and 2).

A push moves a task's own pull request after its pass. The read of its own head stands, of its joined head, so no read
is asked again (`queueAttestationRead`), and `passedHeadCurrent` is false: the finish never makes the task done and the
merge's gate never opens on it. Before the decisions the task waited forever (`Faults/PullMovedStays.lean`). And a task
waiting for its attestation at a review whose row holds no approval of its pull request's head was skipped by the
settle's loop (`Step.lean`, the review guard), and no step asked a review of the new head
(`Faults/ApprovalBehindWaits.lean`).

The decided rules:

- `returnsLacking` gains a third case: a task that implements, passed or waiting at the merge's gate, whose own pull
  request moved after its pass (`pullMovedAfterPass`), returns to its last implementation step through the ordinary
  start where its join is ready (`moved_returns`), and through a join wait where it is not (`moved_joins`, LEGION's
  ruling of 2026-12-20 01:54:16Z: #9982's join-ready check, no work reads inputs that have not passed).
- `rejoinsUnread` takes a task that implements nothing, passed or waiting at the merge's gate, whose own pull request
  moved after its pass: R13's stale-pass rerun, a new join asked (M5) and its own step run again
  (`moved_attester_rejoins`). The merge task at its gate is the task `rejoinsUnread` looks at since GateRules' change
  for `GateUnreadable` (`GateUnreadRules.lean`), merged here; `Witnesses.PullHead.gate_moved_rejoins` is the trace.
- A task waiting for its attestation at a review, its own pull request not merged to main, whose row holds no approval
  of its pull request's head, enters that review again (`reenterReview`, R13's stale-pass rerun): its wait ends, and the
  reviewer's start is owed or held (`stale_review_reenters`).

`ReadAnswerOK` is the engine's guard on the answer of the read of a task's head (`attestationJoined`), the condition
`EngineWrite.readAnswer` (`Fact.lean`, on `infra-6532/progress`) is to read: the read of the joined head, at the pull
request's head where the task has a pull request, of the heads the join expects, merged into the joined inputs
(`answered`).
-/

namespace Workflow

namespace PullHeadRules

open Rows OwnHeadRead LackingRules SettleAttest UnreadRules SettleFrame

/-! ## A pull request that moved after the pass -/

/-- The part the moved cases share, of task `t` in state `s`: the plan attests and the tree does not linger, the read
of `t`'s own head stands and its own pull request stands at another head than its joined head (`pullMovedAfterPass`),
and that pull request did not merge to main. -/
def Moved (s : State) (t : Task) : Prop :=
  s.attests = true ∧ s.lingers = false ∧ pullMovedAfterPass t = true ∧ onMain t = false

/-- The decided return case: `t` is `Moved`, implements, passed or waits for attestation at the merge's gate, and its
join is ready: it returns through the ordinary start. -/
def MovedCase (s : State) (t : Task) : Prop :=
  Moved s t ∧ implements t = true ∧
    (t.state = TaskPassed ∨ t.state = TaskRunning ∧ t.wait = WaitAttestation ∧ merges t = true) ∧
    (readInputs s t).2 = true

/-- The return case of LEGION's ruling of 2026-12-20 01:54:16Z: `t` is `Moved`, implements, passed or waits for
attestation at the merge's gate, and its join is not ready: it returns through a join wait (`returnToJoin`). -/
def MovedJoinCase (s : State) (t : Task) : Prop :=
  Moved s t ∧ implements t = true ∧
    (t.state = TaskPassed ∨ t.state = TaskRunning ∧ t.wait = WaitAttestation ∧ merges t = true) ∧
    (readInputs s t).2 = false

/-- The decided rejoin case: `t` is `Moved`, passed or waiting for attestation at the merge's gate, implements nothing,
and its first attesting place is on its line (the place `rejoinAttester` sends it back to). -/
def MovedAttesterCase (s : State) (t : Task) : Prop :=
  Moved s t ∧ (t.state = TaskPassed ∨ t.state = TaskRunning ∧ t.wait = WaitAttestation ∧ merges t = true) ∧
    implements t = false ∧ (stepAt t (firstAttesting t)).2 = true

instance (s : State) (t : Task) : Decidable (Moved s t) := by unfold Moved; infer_instance
instance (s : State) (t : Task) : Decidable (MovedCase s t) := by unfold MovedCase; infer_instance
instance (s : State) (t : Task) : Decidable (MovedJoinCase s t) := by unfold MovedJoinCase; infer_instance
instance (s : State) (t : Task) : Decidable (MovedAttesterCase s t) := by unfold MovedAttesterCase; infer_instance

/-- The statement over a settle pass and a case: from every stepping whose tasks keep the rows' contract, each task in
the case goes back to its last implementation step through a join wait: running, waiting for its join, its Pass and
JoinAttempt raised, owed nothing and no start of it emitted (`JoinWaitedBy`). -/
def JoinsIn (case : State → Task → Prop) (pass : Stepping → Stepping) : Prop :=
  ∀ st : Stepping, Contract st.s → ∀ j < st.s.tasks.length, case st.s (st.s.tasks.getD j default) →
    JoinWaitedBy st (pass st) (st.s.tasks.getD j default) ((pass st).s.tasks.getD j default)

/-- The copy's pass names each task of a moved return case, its join ready or not. -/
theorem returnsLacking_of_moved {s : State} {t : Task} (hM : Moved s t) (hi : implements t = true)
    (hs : t.state = TaskPassed ∨ t.state = TaskRunning ∧ t.wait = WaitAttestation ∧ merges t = true) :
    returnsLacking s t = true := by
  obtain ⟨ha, hl, hp, hm⟩ := hM
  unfold returnsLacking
  rcases hs with hs | ⟨hr, hw, hg⟩
  · simp [ha, hl, hp, hm, hi, hs]
  · simp [ha, hl, hp, hm, hi, hr, hw, hg]

/-- The copy's pass names each task of the return case. -/
theorem returnsLacking_of_movedCase {s : State} {t : Task} (h : MovedCase s t) : returnsLacking s t = true :=
  returnsLacking_of_moved h.1 h.2.1 h.2.2.1

/-- The copy's pass names each task of the join wait's case. -/
theorem returnsLacking_of_movedJoinCase {s : State} {t : Task} (h : MovedJoinCase s t) : returnsLacking s t = true :=
  returnsLacking_of_moved h.1 h.2.1 h.2.2.1

/-- The copy's pass rejoins each task of the rejoin case. -/
theorem rejoinsUnread_of_movedAttesterCase {s : State} {t : Task} (h : MovedAttesterCase s t) :
    rejoinsUnread s t = true := by
  obtain ⟨⟨ha, hl, hp, hm⟩, hs, hi, -⟩ := h
  unfold rejoinsUnread
  rcases hs with hs | ⟨hr, hw, hg⟩
  · simp [ha, hl, hp, hm, hi, hs]
  · simp [ha, hl, hp, hm, hi, hr, hw, hg]

/-- The copy's settle returns each task that implements, passed or at the merge's gate, whose own pull request moved
after its pass and whose join is ready: from every stepping whose tasks keep the rows' contract, to its last
implementation step, its count of returns raised, entered there with its start owed or held (LEGION 2026-12-18
08:34Z). -/
theorem moved_returns :
    ReturnsIn (fun s t => MovedCase s t ∧ aTaskVerifies s.tasks = false) returnLacking :=
  fun st hc j hj ⟨hu, hv⟩ => ((returnLacking_spec st hc).2.1 j hj).1 (returnsLacking_of_movedCase hu) hv hu.2.2.2

/-- The copy's settle returns each such task whose join is not ready through a join wait (LEGION 2026-12-20
01:54:16Z): from every stepping whose tasks keep the rows' contract, it stands at its last implementation step, running
and waiting for its join, its Pass and JoinAttempt raised, owed nothing and no start of it emitted, so its next start
reads no input that has not passed. -/
theorem moved_joins :
    JoinsIn (fun s t => MovedJoinCase s t ∧ aTaskVerifies s.tasks = false) returnLacking :=
  fun st hc j hj ⟨hu, hv⟩ =>
    ((returnLacking_spec st hc).2.1 j hj).2.2.2.1 (returnsLacking_of_movedJoinCase hu) hv hu.2.2.2

/-- The copy's settle rejoins each task that implements nothing, passed or at the merge's gate, whose own pull request
moved after its pass: back at its first attesting place, running, waiting for the join of its next attempt, its Pass
and JoinAttempt raised (R13's stale-pass rerun, LEGION 2026-12-18 08:34Z). -/
theorem moved_attester_rejoins :
    RejoinsIn (fun s t => MovedAttesterCase s t ∧ aTaskVerifies s.tasks = false) returnLacking :=
  fun st hc j hj ⟨hu, hv⟩ =>
    (((returnLacking_spec st hc).2.1 j hj).2.1 (rejoinsUnread_of_movedAttesterCase hu) hv).1 hu.2.2.2

/-- The return case as the copy's pass reads it (`UnreadRules.movedCase`) is the decided cases: the return through the
ordinary start where the task's join is ready, the return through a join wait where it is not. -/
theorem movedCase_iff (s : State) (t : Task) : movedCase s t = true ↔ MovedCase s t ∨ MovedJoinCase s t := by
  constructor
  · intro h
    unfold movedCase at h
    simp only [Bool.and_eq_true] at h
    obtain ⟨⟨⟨⟨⟨ha, hl⟩, hm⟩, hs⟩, hi⟩, hp⟩ := h
    have hM : Moved s t := ⟨ha, by simpa using hl, hp, by simpa using hm⟩
    have hs' : t.state = TaskPassed ∨ t.state = TaskRunning ∧ t.wait = WaitAttestation ∧ merges t = true := by
      simp only [Bool.or_eq_true, Bool.and_eq_true, beq_iff_eq] at hs
      rcases hs with hs | ⟨⟨hr, hw⟩, hg⟩
      · exact Or.inl hs
      · exact Or.inr ⟨hr, hw, hg⟩
    cases hy : (readInputs s t).2
    · exact Or.inr ⟨hM, hi, hs', hy⟩
    · exact Or.inl ⟨hM, hi, hs', hy⟩
  · rintro (⟨⟨ha, hl, hp, hm⟩, hi, hs, -⟩ | ⟨⟨ha, hl, hp, hm⟩, hi, hs, -⟩)
    · unfold movedCase
      rcases hs with hs | ⟨hr, hw, hg⟩
      · simp [ha, hl, hp, hm, hi, hs]
      · simp [ha, hl, hp, hm, hi, hr, hw, hg]
    · unfold movedCase
      rcases hs with hs | ⟨hr, hw, hg⟩
      · simp [ha, hl, hp, hm, hi, hs]
      · simp [ha, hl, hp, hm, hi, hr, hw, hg]

/-- The rejoin case as the copy's pass reads it (`UnreadRules.movedRejoins`), where the task's first attesting place
is on its line, is the decided case; elsewhere the rejoin leaves the task (`LackingRules.RejoinedBy`). -/
theorem movedRejoins_iff (s : State) (t : Task) (hok : (stepAt t (firstAttesting t)).2 = true) :
    movedRejoins s t = true ↔ MovedAttesterCase s t := by
  constructor
  · intro h
    unfold movedRejoins at h
    simp only [Bool.and_eq_true] at h
    obtain ⟨⟨⟨⟨⟨ha, hl⟩, hm⟩, hs⟩, hi⟩, hp⟩ := h
    refine ⟨⟨ha, by simpa using hl, hp, by simpa using hm⟩, ?_, by simpa using hi, hok⟩
    simp only [Bool.or_eq_true, Bool.and_eq_true, beq_iff_eq] at hs
    rcases hs with hs | ⟨⟨hr, hw⟩, hg⟩
    · exact Or.inl hs
    · exact Or.inr ⟨hr, hw, hg⟩
  · rintro ⟨⟨ha, hl, hp, hm⟩, hs, hi, -⟩
    unfold movedRejoins
    rcases hs with hs | ⟨hr, hw, hg⟩
    · simp [ha, hl, hp, hm, hi, hs]
    · simp [ha, hl, hp, hm, hi, hr, hw, hg]

/-- **The companion of `SettlePasses.returnsLacking_read`**, which reads a task whose own pull request did not move
after its pass: for a task whose read stands, whose join is current and that reads no implementation
input, the pass's return case is exactly the decided return case and its rejoin case exactly the decided rejoin case,
whether or not its pull request moved. With `pullMovedAfterPass t = false` both are false, as `returnsLacking_read`
says; with it true, `moved_returns` and `moved_attester_rejoins` say what the pass does. -/
theorem moved_read_cases {s : State} {t : Task} (hc : readStands s t = true) (hj : joinedCurrent s.tasks t = true)
    (hi : implementationInputs s.tasks t = []) :
    returnsLacking s t = movedCase s t ∧ rejoinsUnread s t = movedRejoins s t := by
  have hl : readLacksInput s t = false := by
    unfold readLacksInput
    simp [hj, containsAttestationHeads_of_noInputs hi]
  have hu : unreadable s t = false := by
    unfold unreadable
    simp [hc]
  unfold returnsLacking rejoinsUnread movedCase movedRejoins
  rw [hl, hu]
  generalize (t.state == TaskPassed || t.state == TaskRunning && t.wait == WaitAttestation && merges t) = g
  generalize s.attests = a
  generalize s.lingers = l
  generalize onMain t = m
  generalize implements t = i
  generalize pullMovedAfterPass t = v
  revert a l m i v g
  decide

/-- A non-standing read is unreadable only when inputs are ready and there is no run. -/
def unreadRejoins (s : State) (t : Task) : Bool :=
  s.attests && !s.lingers && !onMain t &&
    (t.state == TaskPassed || t.state == TaskRunning && t.wait == WaitAttestation && merges t) &&
    !implements t && unreadable s t

/-- The complete cases, including a covered head whose compared-input read does not stand.
Unreadable implementations return; unreadable attesters rejoin under the same conditions as the settle. -/
theorem moved_read_cases_complete (s : State) (t : Task) :
    unreadable s t = (inputsDone s.tasks t && (readInputs s t).2 && !readStands s t &&
      !(latestRunAt s.runs t.id t.«at»).2) ∧
    returnsLacking s t = (lackingCase s t || unreadCase s t || movedCase s t) ∧
    rejoinsUnread s t = (unreadRejoins s t || movedRejoins s t) ∧
    ReturnsIn UnreadCase returnLacking ∧ ReturnsIn UnreadGateCase returnLacking ∧
    RejoinsIn UnreadAttesterCase returnLacking ∧ RejoinsIn UnreadGateAttesterCase returnLacking := by
  refine ⟨rfl, returnsLacking_iff s t, ?_, unread_returns, gate_unread_returns,
    attester_unread_rejoins, gate_attester_unread_rejoins⟩
  unfold rejoinsUnread unreadRejoins movedRejoins
  generalize s.attests = a
  generalize s.lingers = l
  generalize onMain t = m
  generalize (t.state == TaskPassed || t.state == TaskRunning && t.wait == WaitAttestation && merges t) = g
  generalize implements t = i
  generalize unreadable s t = u
  generalize pullMovedAfterPass t = v
  revert a l m g i u v
  decide

/-! ## An approval that is not at the head -/

/-- The statement over a settle pass `pass`: from every stepping whose tasks keep the rows' contract, on a plan that
attests and a tree that does not linger, each task the rule enters at its review again (`ReentersReview`: waiting for
its attestation at a review, its work standing, not sent back by the rejoin, its row holding no approval of its pull
request's head) no longer waits for its attestation after the pass. -/
def ReentersIn (pass : Stepping → Stepping) : Prop :=
  ∀ st : Stepping, Contract st.s → st.s.attests = true → st.s.lingers = false → ∀ j < st.s.tasks.length,
    ReentersReview st.s (st.s.tasks.getD j default) → ((pass st).s.tasks.getD j default).wait ≠ WaitAttestation

/-- R13's stale-pass rerun of a review (LEGION 2026-12-18 08:34Z): from every stepping whose tasks keep the rows'
contract, on a plan that attests and a tree that does not linger, each task in `ReentersReview` enters its review
again as any entry is (`ReenteredAt`: its wait ended, not moved back, carrying nothing, the start of its reviewer owed
or held), and after the pass stands at its place, no longer waiting for its attestation. -/
theorem stale_review_reenters (st : Stepping) (hc : Contract st.s) (ha : st.s.attests = true)
    (hl : st.s.lingers = false) (j : Nat) (hj : j < st.s.tasks.length)
    (hR : ReentersReview st.s (st.s.tasks.getD j default)) :
    ReenteredAt st j ((settlePass st).s.tasks.getD j default) (settlePass st).effects ∧
      ((settlePass st).s.tasks.getD j default).wait ≠ WaitAttestation ∧
      ((settlePass st).s.tasks.getD j default).«at» = (st.s.tasks.getD j default).«at» :=
  reenters_after_pass st hc.1 ha hl j hj hR

/-- The copy's settle pass leaves no task of the rule waiting for its attestation. -/
theorem stale_review_leaves_wait : ReentersIn settlePass := fun st hc ha hl j hj hR =>
  (stale_review_reenters st hc ha hl j hj hR).2.1

/-- An unreported person's approval survives on each entered row of the same key. -/
theorem kept_approval_mem (held r : Row) (rows : List Row)
    (hu : unreported held = true) (ha : held.decision.state = DecisionApproved)
    (hr : r ∈ rows) (ht : r.task = held.task) (hp : r.place = held.place) (hl : r.role = held.role) :
    { r with decision := held.decision } ∈ keepHeldApproval held rows := by
  simp only [keepHeldApproval, hu, ha, beq_self_eq_true, Bool.true_and, ↓reduceIte]
  apply List.mem_map.mpr
  exact ⟨r, hr, by simp [ht, hp, hl]⟩

/-! ## The answer of the read of a task's head -/

/-- Go's `NeededAttestationHeads` (`record/attestations.go:211-225`): for each passing attestation of an
implementation input of `t` by an attester that does not read `t`, at the input's passed head, the head it read, keyed
`attestation:<input>:<attester>:<position>`. -/
def neededAttestationHeads (s : State) (t : Task) : List Input := Id.run do
  let inputs := implementationInputs s.tasks t
  let mut heads : List Input := []
  for a in s.evidence do
    if !inputs.contains a.task || a.verdict != VerdictPass || reads s.tasks a.attester t.id then
      continue
    let (input, ok) := taskOf s.tasks a.task
    if !ok || input.passedHead != a.sourceHead then
      continue
    heads := putInput heads { key := s!"attestation:{a.task}:{a.attester}:{a.position}", head := a.readHead }
  return heads

/-- The heads the engine expects a read of `t`'s head to hold (`workflow/attestation.go:527-531`): the join's inputs
(`StoredPlan.JoinInputs`, the copy's `joinInputs`), then the attestation heads it needs over them. -/
def readExpected (s : State) (t : Task) : List Input :=
  (neededAttestationHeads s t).foldl putInput (joinInputs s.tasks t).1

/-- The engine's guard on the answer `inputs` of the read of the head of the task at `i` (`attestationJoined`,
`workflow/attestation.go:507-560` at daemon-cutover 3e5132c7). The engine records nothing for an answer outside it:
- the read is of a head (`:509`, `fact.Head == ""` is ignored), the task's joined head (`:520-522`,
  `ATTESTATION_STALE_READ`);
- the join is ready: no input runs (`:527-530`);
- each input of the answer is the task's own head at its joined head, or a head the join expects (`:531-542`;
  `:532-534` compares the source heads the read was asked with, which the copy's read does not carry);
- where the task has a pull request (the loader reads `pullState` and `pullHead` from one row,
  `corerun/workflowcore/load.go:249-256`, the row `scopePullRequestRow` reads, `workflow/scope.go:952-961`), it stands
  at the read's head (`:543-550`, `ATTESTATION_STALE_READ`). The copy reads a pull request as present where its state is
  not empty, as `passedHeadCurrent` does.
`:508-519` (the plan attests, the join attempt, branch and needs, the task passed or waiting for its attestation, the
run the read names) are the read being due and asked. -/
def ReadAnswerOK (s : State) (i : Nat) (inputs : List Input) : Prop :=
  let t := s.tasks.getD i default
  t.joinedHead ≠ "" ∧ (joinInputs s.tasks t).2 = true ∧
    (∀ x ∈ inputs, (x.key = ownKey t ∧ x.head = t.joinedHead) ∨ x ∈ readExpected s t) ∧
    (t.pullState = "" ∨ t.pullHead = t.joinedHead)

instance (s : State) (i : Nat) (inputs : List Input) : Decidable (ReadAnswerOK s i inputs) := by
  unfold ReadAnswerOK; infer_instance

/-- What the engine writes for an answer it takes (`workflow/attestation.go:551-556`): the task's joined inputs with
the answer's inputs put over them (`maps.Copy`), its joined head kept. -/
def answered (t : Task) (inputs : List Input) : List Input := inputs.foldl putInput t.joinedInputs

/-- No answer the guard takes leaves the task's pull request at another head than its joined head: the task the
engine writes (`answered`, its joined head, pull request state and head kept) is not `pullMovedAfterPass`. So the guard
refuses the read answer that reached `PullMovedAfterPass` in the progress proof's fact (`fact_pullMovedAfterPass`). -/
theorem readAnswer_not_moved {s : State} {i : Nat} {inputs : List Input} (h : ReadAnswerOK s i inputs) :
    pullMovedAfterPass { s.tasks.getD i default with joinedInputs := answered (s.tasks.getD i default) inputs } =
      false := by
  obtain ⟨-, -, -, hp⟩ := h
  generalize s.tasks.getD i default = T at hp ⊢
  unfold pullMovedAfterPass
  rcases hp with hp | hp <;> simp [hp]

/-- info: 'Workflow.PullHeadRules.moved_returns' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms moved_returns
/-- info: 'Workflow.PullHeadRules.moved_attester_rejoins' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms moved_attester_rejoins
/-- info: 'Workflow.PullHeadRules.moved_joins' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms moved_joins
/-- info: 'Workflow.PullHeadRules.movedCase_iff' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms movedCase_iff
/-- info: 'Workflow.PullHeadRules.movedRejoins_iff' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms movedRejoins_iff
/-- info: 'Workflow.PullHeadRules.moved_read_cases' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms moved_read_cases
/-- info: 'Workflow.PullHeadRules.moved_read_cases_complete' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms moved_read_cases_complete
/-- info: 'Workflow.PullHeadRules.stale_review_reenters' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms stale_review_reenters
/-- info: 'Workflow.PullHeadRules.stale_review_leaves_wait' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms stale_review_leaves_wait
/-- info: 'Workflow.PullHeadRules.kept_approval_mem' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms kept_approval_mem
/-- info: 'Workflow.PullHeadRules.readAnswer_not_moved' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms readAnswer_not_moved

end PullHeadRules

end Workflow

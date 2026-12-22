import Cores.Workflow.LackingRules

/-!
# A task the settle cannot read returns, or rejoins

LEGION's decisions of 2026-12-17 (INFRA-3570, after cybermonklabs/legion#9982). At 06:33Z: a passed task that cannot
be read because its place has no run in the current generation returns to its implementation step through the ordinary
start, as a passed task whose own-head read lacks an input does. At 08:05Z: a task that merges, waiting for attestation
at its merge's gate, its own pull request not merged to main, with no run in the current generation, returns the same
way; and a passed task that implements nothing (an attester) with no run is rejoined through `rejoinAttester` (a new
join, its own step runs again), a second action of the pass.

`State.runs` holds the runs of the issue's current generation alone (the runner's `runs`,
`corerun/workflowcore/load.go`), and a re-admission that carries the plan (`record.CarryPlan` with `carried`) copies a
task with its place, its state and its joined head but no run. The read of a task's head names the entry of its run at
its place (`queueAttestationRead`), so no read of such a task is ever asked (`unreadable`). Before the decisions each
such task waited forever: not done (no read of its own head stands, so `passedHeadCurrent` is false), its gate shut,
not returned (`readLacksInput` needs a read that stands), and its read never asked; a `Settle` left the state as it was
(`Faults/UnreadWaits.lean`, `Faults/GateUnreadWaits.lean`, `Faults/AttesterUnreadWaits.lean`).

- `unread_returns` (06:33Z) and `gate_unread_returns` (08:05Z): over every stepping whose tasks keep the rows'
  contract, a task in `UnreadCase` (passed) or `UnreadGateCase` (waiting for attestation at its merge's gate) is
  returned by the settle's last pass to its last implementation step, its count of returns raised, entered there with
  its start owed or held (`ReturnsIn`). `Unread` requires that no task verifies; otherwise the pass holds the task
  waiting for that verifying.
- `attester_unread_rejoins` (08:05Z): over every such stepping, a task in `UnreadAttesterCase` (passed integration
  task, its first attesting place on its line) is rejoined: back at its first attesting place, running, waiting for
  the join of its next attempt, its Pass and JoinAttempt raised (`RejoinsIn`); `rejoinAttester` asks that join.
- `gate_attester_unread_rejoins` (main's merged #9982 at 22fa0ba1, `workflow/attestation.go:774` and `:800-804`; its
  test `TestATaskThatMergesWithNoImplementationAndNoStoredRunJoinsAgain`): so is such a task waiting for attestation at
  its merge's gate (`UnreadGateAttesterCase`). Before, the pass rejoined only a passed task and left it waiting forever
  (`Faults/GateAttesterUnreadWaits.lean`). LEGION decided the same rule at 2026-12-18 08:34Z (#10082);
  `GateUnreadRules.lean` states it with what the rejoin leads to and that the pass is otherwise the pass of 08:05Z.
- `returnsLacking_iff`, `cases_disjoint` and `returnLacking_frame`: where the task's pass is not stale (`passMoved`),
  the pass returns it exactly where the pass before the decisions (`lackingPass`, whose case is `lackingCase`) returns
  it or where it is in a new return case (`unreadCase`), and the two cases never meet. Where no task verifies and no
  task is in a new case (`unreadCase`, `rejoinsUnread`), stale, or waiting for a forward read (`forwardWaits`), the
  pass is the pass before, state and effects.
- `merged_unread_stands`: a passed task no read of whose own head stands, whose own pull request merged to main, is
  not returned, not rejoined, not made done by the finish, and holds no task: it stands as on main (LEGION's decision
  of 2026-12-16 22:42Z), whether or not a run of it stands.
-/

namespace Workflow

namespace UnreadRules

open Rows OwnHeadRead LackingRules SettleAttest

set_option linter.unusedSimpArgs false

/-! ## The cases and their statements -/

/-- The part the decided cases share, of task `t` in state `s`: the plan attests and the tree does not linger, `t`'s
needs are done and its join is ready (its read would be due; main's `unreadable` reads `ReadInputs` ready,
`workflow/attestation.go:1045-1047` at 22fa0ba1), no read of its own current head stands for the inputs it needs now
(`readStands`), no run of it at its place stands in the current generation (the runs `s` holds), its work is not on
main, and no task of `s` verifies (`aTaskVerifies`: nothing returns or re-attests while a task verifies, LEGION's
rule). -/
def Unread (s : State) (t : Task) : Prop :=
  s.attests = true ∧ s.lingers = false ∧ inputsDone s.tasks t = true ∧ (readInputs s t).2 = true ∧
    readStands s t = false ∧ (latestRunAt s.runs t.id t.«at»).2 = false ∧ onMain t = false ∧
    aTaskVerifies s.tasks = false

/-- No task verifies where a task is `Unread`. -/
theorem Unread.calm {s : State} {t : Task} (h : Unread s t) : aTaskVerifies s.tasks = false := h.2.2.2.2.2.2.2

/-- LEGION's case of 2026-12-17 06:33Z: `t` is `Unread`, passed, and implements. -/
def UnreadCase (s : State) (t : Task) : Prop :=
  Unread s t ∧ t.state = TaskPassed ∧ implements t = true

/-- LEGION's first case of 2026-12-17 08:05Z: `t` is `Unread`, implements, merges, and waits for attestation at the
merge's gate (running, its wait `attestation`). -/
def UnreadGateCase (s : State) (t : Task) : Prop :=
  Unread s t ∧ t.state = TaskRunning ∧ t.wait = WaitAttestation ∧ merges t = true ∧ implements t = true

/-- A passed integration task is `Unread` and has its first attesting place on its line. -/
def UnreadAttesterCase (s : State) (t : Task) : Prop :=
  Unread s t ∧ t.state = TaskPassed ∧ ownsWork t = false ∧ (stepAt t (firstAttesting t)).2 = true

/-- An integration task is `Unread`, merges, waits for attestation at the merge's gate, and has its first attesting
place on its line. -/
def UnreadGateAttesterCase (s : State) (t : Task) : Prop :=
  Unread s t ∧ t.state = TaskRunning ∧ t.wait = WaitAttestation ∧ merges t = true ∧ ownsWork t = false ∧
    (stepAt t (firstAttesting t)).2 = true

instance (s : State) (t : Task) : Decidable (Unread s t) := by unfold Unread; infer_instance
instance (s : State) (t : Task) : Decidable (UnreadCase s t) := by unfold UnreadCase; infer_instance
instance (s : State) (t : Task) : Decidable (UnreadGateCase s t) := by unfold UnreadGateCase; infer_instance
instance (s : State) (t : Task) : Decidable (UnreadAttesterCase s t) := by unfold UnreadAttesterCase; infer_instance
instance (s : State) (t : Task) : Decidable (UnreadGateAttesterCase s t) := by
  unfold UnreadGateAttesterCase; infer_instance

/-- The statement over a settle pass `pass` (the copy's `returnLacking`, or a planted one) and a case: from every
stepping whose tasks keep the rows' contract, each task in the case is returned to its last implementation step, its
count of returns raised, entered there with its start owed or held: none is left waiting. -/
def ReturnsIn (case : State → Task → Prop) (pass : Stepping → Stepping) : Prop :=
  ∀ st : Stepping, Contract st.s → ∀ j < st.s.tasks.length, case st.s (st.s.tasks.getD j default) →
    ReturnedBy st (pass st) (st.s.tasks.getD j default) ((pass st).s.tasks.getD j default)

/-- The statement over a settle pass and a case: from every stepping whose tasks keep the rows' contract, each task in
the case is rejoined: back at its first attesting place, running, waiting for the join of its next attempt, its Pass
and JoinAttempt raised. -/
def RejoinsIn (case : State → Task → Prop) (pass : Stepping → Stepping) : Prop :=
  ∀ st : Stepping, Contract st.s → ∀ j < st.s.tasks.length, case st.s (st.s.tasks.getD j default) →
    (pass st).s.tasks.getD j default = Rejoined (st.s.tasks.getD j default)

theorem unreadable_of_unread {s : State} {t : Task} (h : Unread s t) : unreadable s t = true := by
  obtain ⟨-, -, hd, hj, ho, hr, -, -⟩ := h
  unfold unreadable
  simp [hd, hj, ho, hr]

/-- The copy's pass names each task of the passed case. -/
theorem returnsLacking_of_unreadCase {s : State} {t : Task} (h : UnreadCase s t) : returnsLacking s t = true := by
  obtain ⟨hU, hp, hi⟩ := h
  have hu := unreadable_of_unread hU
  obtain ⟨ha, hl, -, -, -, -, hm, hv⟩ := hU
  unfold returnsLacking
  simp [ha, hl, hp, hi, hu, hm, hv]

/-- The copy's pass names each task of the gate's case. -/
theorem returnsLacking_of_unreadGateCase {s : State} {t : Task} (h : UnreadGateCase s t) :
    returnsLacking s t = true := by
  obtain ⟨hU, hr, hw, hmg, hi⟩ := h
  have hu := unreadable_of_unread hU
  obtain ⟨ha, hl, -, -, -, -, hm, hv⟩ := hU
  unfold returnsLacking
  simp [ha, hl, hr, hw, hmg, hi, hu, hm, hv]

/-- The copy's pass rejoins each task of the attester's case. -/
theorem rejoinsUnread_of_unreadAttesterCase {s : State} {t : Task} (h : UnreadAttesterCase s t) :
    rejoinsUnread s t = true := by
  obtain ⟨hU, hp, hown, -⟩ := h
  have hu := unreadable_of_unread hU
  obtain ⟨ha, hl, -, -, -, -, hm, hv⟩ := hU
  unfold rejoinsUnread
  simp [ha, hl, hp, hown, hu, hm, hv]

/-- The copy's pass rejoins each task of the gate attester's case. -/
theorem rejoinsUnread_of_unreadGateAttesterCase {s : State} {t : Task} (h : UnreadGateAttesterCase s t) :
    rejoinsUnread s t = true := by
  obtain ⟨hU, hr, hw, hmg, hown, -⟩ := h
  have hu := unreadable_of_unread hU
  obtain ⟨ha, hl, -, -, -, -, hm, hv⟩ := hU
  unfold rejoinsUnread
  simp [ha, hl, hr, hw, hmg, hown, hu, hm, hv]

/-- The copy's settle returns each passed task that implements and that it cannot read (06:33Z). -/
theorem unread_returns : ReturnsIn UnreadCase returnLacking := fun st hc j hj hu =>
  ((returnLacking_spec st hc).2.1 j hj).1 (returnsLacking_of_unreadCase hu) hu.1.calm

/-- The copy's settle returns each task waiting at its merge's gate that it cannot read (08:05Z). -/
theorem gate_unread_returns : ReturnsIn UnreadGateCase returnLacking := fun st hc j hj hu =>
  ((returnLacking_spec st hc).2.1 j hj).1 (returnsLacking_of_unreadGateCase hu) hu.1.calm

/-- The copy's settle rejoins each passed integration task that it cannot read. -/
theorem attester_unread_rejoins : RejoinsIn UnreadAttesterCase returnLacking := fun st hc j hj hu =>
  (((returnLacking_spec st hc).2.1 j hj).2.1 (rejoinsUnread_of_unreadAttesterCase hu) hu.1.calm).1 hu.2.2.2

/-- The copy's settle rejoins each integration task that waits at its merge's gate and that it cannot read. -/
theorem gate_attester_unread_rejoins : RejoinsIn UnreadGateAttesterCase returnLacking := fun st hc j hj hu =>
  (((returnLacking_spec st hc).2.1 j hj).2.1 (rejoinsUnread_of_unreadGateAttesterCase hu) hu.1.calm).1
    hu.2.2.2.2.2

private def unreadReview (prWork gate : Bool) : Task :=
  let review : LineStep := { default with phase := Reviewing, role := Reviewer, claim := "reviewer", attests := true }
  let merge : LineStep := { default with phase := Merging, role := Merger, claim := "merger" }
  { default with
    id := "r", line := if gate then [review, merge] else [review], «at» := if gate then 2 else 1,
    state := if gate then TaskRunning else TaskPassed, wait := if gate then WaitAttestation else "",
    pullState := PullRequestOpen, pullHead := "h2", passedHead := "h2", pullRequestWork := prWork }

private def unreadReviewCase (prWork gate : Bool) : Stepping :=
  { s := { default with attests := true, tasks := [unreadReview prWork gate] }, effects := [], «at» := 100 }

private def mergedUnreadCase (prWork : Bool) : Stepping :=
  { (unreadReviewCase prWork false) with
    s.tasks := [{ unreadReview prWork false with pullState := PullRequestMerged }] }

/-- An unread task already on main stays passed for ordinary work and finishes for existing pull-request work. -/
theorem merged_unread_existing_pull_request :
    ownHeadCovered ((mergedUnreadCase false).s.tasks.getD 0 default) = false ∧
    ownHeadCovered ((mergedUnreadCase true).s.tasks.getD 0 default) = false ∧
    ((finishAttested (mergedUnreadCase false)).s.tasks.getD 0 default).state = TaskPassed ∧
    ((finishAttested (mergedUnreadCase true)).s.tasks.getD 0 default).state = TaskDone := by
  decide +kernel

/-- With no run in the current generation, a passed integration task rejoins. An existing pull request retries its
missing own review without requesting a join. -/
theorem unread_review_retries_existing_pull_request :
    UnreadAttesterCase (unreadReviewCase false false).s (unreadReview false false) ∧
    ((returnLacking (unreadReviewCase false false)).s.tasks.getD 0 default).wait = WaitJoin ∧
    Unread (unreadReviewCase true false).s (unreadReview true false) ∧
    ¬ UnreadAttesterCase (unreadReviewCase true false).s (unreadReview true false) ∧
    (returnLacking (unreadReviewCase true false)).s.tasks.getD 0 default = unreadReview true false ∧
    ((settlePass (unreadReviewCase true false)).s.tasks.getD 0 default).state = TaskRunning ∧
    ((settlePass (unreadReviewCase true false)).s.tasks.getD 0 default).«at» = 1 ∧
    (settlePass (unreadReviewCase true false)).effects.any (fun f => f.kind == EffectOweTask) = true ∧
    (settlePass (unreadReviewCase true false)).effects.any (fun f => f.kind == EffectJoin) = false := by
  decide +kernel

/-- The lacking pass rejoins the unread integration task at its merge gate, not the existing pull-request task. -/
theorem unread_gate_does_not_rejoin_existing_pull_request :
    UnreadGateAttesterCase (unreadReviewCase false true).s (unreadReview false true) ∧
    ((returnLacking (unreadReviewCase false true)).s.tasks.getD 0 default).wait = WaitJoin ∧
    Unread (unreadReviewCase true true).s (unreadReview true true) ∧
    ¬ UnreadGateAttesterCase (unreadReviewCase true true).s (unreadReview true true) ∧
    (returnLacking (unreadReviewCase true true)).s.tasks.getD 0 default = unreadReview true true ∧
    (returnLacking (unreadReviewCase true true)).effects = [] := by
  decide +kernel

/-! ## Every other case is as it was -/

/-- The case of the pass before the decisions (the copy at 953bf344): the plan attests, the tree does not linger, the
task's own head's read stands and lacks an input, its own pull request did not merge to main, and it passed or waits
for attestation at the merge's gate (LEGION's decisions of 2026-12-16 22:36Z and 22:53Z; "to main", the spec's v105). -/
def lackingCase (s : State) (t : Task) : Bool :=
  s.attests && !s.lingers && readLacksInput s t && !onMain t &&
    (t.state == TaskPassed || t.state == TaskRunning && t.wait == WaitAttestation && merges t)

/-- The return cases the decisions add (06:33Z passed, 08:05Z at the merge's gate), as the copy reads them. -/
def unreadCase (s : State) (t : Task) : Bool :=
  s.attests && !s.lingers && !onMain t &&
    (t.state == TaskPassed || t.state == TaskRunning && t.wait == WaitAttestation && merges t) &&
    implements t && unreadable s t

/-- The settle's last pass before the decisions: the copy's `returnLacking` at 953bf344, whose case is `lackingCase`,
with no rejoin. -/
def lackingPass (st : Stepping) : Stepping := Id.run do
  if !st.s.attests || st.s.lingers then
    return st
  let s0 := st.s
  let mut st := st
  for t in s0.tasks do
    let u := st.s.tasks.getD (taskIndex st.s.tasks t.id).1 default
    if lackingCase s0 t && lastImplementation u != 0 then
      st := returnInput st t.id (lastImplementation u) (lackingWhy s0 t u) default
  return st

/-- The pass's return cases are the case before the decisions and the decided cases, where the task's pass did not go
stale (`passMoved`). -/
theorem returnsLacking_iff (s : State) (t : Task) (hm : passMoved s t = false) :
    returnsLacking s t = (lackingCase s t || unreadCase s t) := by
  unfold returnsLacking lackingCase unreadCase
  rw [hm]
  simp only [Bool.and_false, Bool.or_false]
  generalize s.attests = a
  generalize s.lingers = l
  generalize readLacksInput s t = r
  generalize unreadable s t = u
  generalize implements t = i
  generalize onMain t = m
  generalize (t.state == TaskPassed) = p
  generalize (t.state == TaskRunning && t.wait == WaitAttestation && merges t) = g
  revert a l r u i m p g
  decide

/-- No task is in both return cases: a read of its own current head stands for the inputs it needs now in the first and
not in the second. -/
theorem cases_disjoint (s : State) (t : Task) : (lackingCase s t && unreadCase s t) = false := by
  unfold lackingCase unreadCase readLacksInput unreadable
  cases readStands s t <;> simp

/-- A loop whose bodies agree on the list's elements gives the same answer. -/
theorem forIn_congr_mem {α β : Type} (l : List α) (init : β) {f g : α → β → Id (ForInStep β)}
    (h : ∀ a ∈ l, ∀ b, f a b = g a b) : forIn l init f = forIn l init g := by
  induction l generalizing init with
  | nil => rfl
  | cons x xs ih =>
    rw [List.forIn_cons, List.forIn_cons, h x List.mem_cons_self init]
    have hrest : ∀ b, forIn xs b f = forIn xs b g := fun b =>
      ih b fun a ha => h a (List.mem_cons_of_mem _ ha)
    simp only [hrest]

/-- From every stepping no task of which verifies, and no task of which is in a decided case, neither returned as one
the settle cannot read nor rejoined, stale, or waiting for the read of whether only merges of main lead to its pull
request's head, the settle's last pass is the pass before the decisions: the same state and the same effects. The
no-verifying condition is main's (`UnreadRules.lean:229` at b57518e80412); where a task verifies,
`SettleAttest.returnLacking_verifying` states the pass. -/
theorem returnLacking_frame (st : Stepping) (hv : aTaskVerifies st.s.tasks = false)
    (h : ∀ t ∈ st.s.tasks, unreadCase st.s t = false ∧ rejoinsUnread st.s t = false ∧ passMoved st.s t = false ∧
      (forwardWaits st.s t).2 = false) :
    returnLacking st = lackingPass st := by
  rw [returnLacking_eq]
  unfold lackingPass
  simp only [Id.run_bind, Id.run_pure]
  split
  · rfl
  · refine congrArg Id.run (forIn_congr_mem _ _ fun t ht p => ?_)
    unfold lackingStep
    rw [returnsLacking_iff _ _ (h t ht).2.2.1, (h t ht).1, Bool.or_false, (h t ht).2.1, (h t ht).2.2.2, hv]
    simp only [Bool.false_eq_true, ↓reduceIte]
    split
    · rw [← returnInput_moved]
    · rfl

/-! ## A task whose own pull request merged to main -/

/-- A passed task no read of whose own current head stands and whose own pull request merged to main, whether it
implements or not: the settle's last pass neither returns nor rejoins it, the finish does not make it done, and it
holds no task, as it counts as done for every task that needs it and for the merge's gate (`inputDone`): it stands as
on main (LEGION's decision of 2026-12-16 22:42Z), whether or not a run of it stands in the current generation. -/
theorem merged_unread_stands (st : Stepping) (hc : Contract st.s) (j : Nat) (hj : j < st.s.tasks.length)
    (hp : (st.s.tasks.getD j default).state = TaskPassed)
    (hm : onMain (st.s.tasks.getD j default) = true)
    (ho : ownHeadCovered (st.s.tasks.getD j default) = false) :
    (returnLacking st).s.tasks.getD j default = st.s.tasks.getD j default ∧
    ((finishAttested st).s.tasks.getD j default).state ≠ TaskDone ∧
    inputDone (st.s.tasks.getD j default) = true ∧
    ∀ u, inputsDone (st.s.tasks.set j { st.s.tasks.getD j default with state := TaskDone }) u =
      inputsDone st.s.tasks u := by
  have hr : returnsLacking st.s (st.s.tasks.getD j default) = false := by
    unfold returnsLacking
    rw [hm]
    simp
  have hu : rejoinsUnread st.s (st.s.tasks.getD j default) = false := by
    unfold rejoinsUnread
    rw [hm]
    simp
  have hs : standsOnMain (st.s.tasks.getD j default) = true := by
    unfold standsOnMain stepsPassed
    rw [hp, hm]
    simp
  have hnd : ((finishAttested st).s.tasks.getD j default).state ≠ TaskDone := by
    intro hd
    obtain ⟨h1, h2, -⟩ := finishAttested_reads_own_head st j hd (by rw [hp]; decide)
    obtain ⟨-, -, hf⟩ := finishAttested_keeps_read st
    obtain ⟨f1, -, f3, f4⟩ := hf j
    have hcov : ownHeadCovered (st.s.tasks.getD j default) = true := by
      unfold ownKey at h2
      rw [f1, f3, f4] at h2
      rw [f3] at h1
      unfold ownHeadCovered
      generalize st.s.tasks.getD j default = T at h1 h2
      simp [h1, h2]
    rw [ho] at hcov
    exact absurd hcov (by decide)
  exact ⟨((returnLacking_spec st hc).2.1 j hj).2.2 hr hu, hnd, inputDone_of_standsOnMain hs,
    fun u => inputsDone_holds_no_dependent st.s.tasks j u hj hs⟩

/-- info: 'Workflow.UnreadRules.unread_returns' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms unread_returns
/-- info: 'Workflow.UnreadRules.gate_unread_returns' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms gate_unread_returns
/-- info: 'Workflow.UnreadRules.attester_unread_rejoins' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms attester_unread_rejoins
/-- info: 'Workflow.UnreadRules.returnsLacking_iff' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms returnsLacking_iff
/-- info: 'Workflow.UnreadRules.cases_disjoint' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms cases_disjoint
/-- info: 'Workflow.UnreadRules.returnLacking_frame' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms returnLacking_frame
/-- info: 'Workflow.UnreadRules.merged_unread_stands' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms merged_unread_stands
/--
info: 'Workflow.UnreadRules.gate_attester_unread_rejoins' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms gate_attester_unread_rejoins

end UnreadRules

end Workflow

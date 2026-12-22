import Cores.Workflow.Proofs
import Cores.Acceptance.Workflow.Transport
import Cores.Acceptance.Workflow.StillDropsMergerOwed

/-!
# Acceptance (R5): on a plan that attests, a valid report that moves nothing and clears `MergerOwed` is refused

W1 was closed by stating the whole output state of a report that moves nothing (`Stays`, `DeferOutcome`:
`∃ L, s' = TakenState s t r L`) and of a stuck round (`StuckOutcome`), the `s.attests = false` halves of the clauses.
The attesting halves now state the stepping `pre` before the settle whole as well: `StaysAttest`'s `AttestTaken`
(rule 17's taken state but for the evidence kept, `T`'s joined head and inputs and the last effect id), and the same
for `StuckAttest`, `HeldAnyOutcome`, `GateHoldOutcome` and `LateReviewOutcome`. At 4426a10b6bae they pinned only
`applied`, `movedAt`, `runs`, `owed`, the task places and the effects, and this planted step met them.

`s1` is W1b's `twoTasks` (`Cores/Acceptance/Workflow/StillDropsMergerOwed.lean`) on a plan that attests: task `a`
is done, its merger owed for entry 1; task `b`'s tester reports no verdict (valid, still). `broken` is `Workflow.step`
with one change, W1b's: at that report it clears `mergerOwed`. `refutes` shows that `ValidReportAdvances` rejects it, by
clause 28 (`StaysAttest`): its `pre` keeps `s1`'s MergerOwed, no task of `pre` waits for its attestation or stands at
its owner's acceptance waiting for nothing, so the copy's settle moves no task on and keeps MergerOwed
(`settle_keeps_mergerOwed`), and the planted answer has it cleared. The second premise is needed: each round of the
settle begins with the owner's sign-off pass. Taking the merge after a sign-off can clear that task's old debt
(`settle_drops_mergerOwed_of_signedOff`).
`satisfies_c5`: the other step-function statements still hold. `merger_completion_lost`: the merger's completion of `a`
then is refused, where after the copy it asks `judge_close`.
-/

namespace AccWf.AttestingStillDropsMergerOwed

open Workflow Workflow.Witness AccWf.StillDropsMergerOwed

def s1 : State := { twoTasks with attests := true }
def e1 : Event := NewReport 200 stillB

def broken (s : State) (e : Event) : State × List Effect :=
  if s = s1 ∧ e = e1 then ({ (step s e).1 with mergerOwed := [] }, (step s e).2) else step s e

/-- The stepping before the settle that `broken`'s answer settles from. -/
def pre' : Stepping := { afterTaken s1 200 stillB with s.mergerOwed := [] }

theorem case_facts : Valid s1 stillB ∧ s1.attests = true ∧ ¬ LateReviewed s1 stillB ∧ Still s1 200 stillB ∧
    StillAttest s1 200 stillB ∧ s1.mergerOwed = [{ task := "a", entry := 1 }] ∧
    (step s1 e1).1.mergerOwed = [{ task := "a", entry := 1 }] ∧
    (step s1 e1).1.applied ≠ s1.applied := by
  decide +kernel

theorem broken_other {s : State} {e : Event} (h : ¬ (s = s1 ∧ e = e1)) : broken s e = step s e := by
  simp only [broken, h, ↓reduceIte]

theorem planted : broken s1 (NewReport 200 stillB) = ({ (step s1 e1).1 with mergerOwed := [] }, (step s1 e1).2) := by
  simp only [broken, e1, and_self, ↓reduceIte]

theorem pre_settles : Settles pre' ({ (step s1 e1).1 with mergerOwed := [] }, (step s1 e1).2) := by
  unfold Settles; decide +kernel

/-! The copy's settle of the attestations writes MergerOwed only where it moves a task on into a merge that takes the
merge (`takeMerge`, `Step.lean:220-224`): the pass moves on only a task that waits for its attestation, and the
owner's sign-off pass only a task signed off at its acceptance, which stands there waiting for nothing. -/

theorem forIn_yields_mem {α β : Type} (I : β → Prop) (f : α → β → Id (ForInStep β)) :
    ∀ (xs : List α), (∀ a ∈ xs, ∀ x, I x → ∃ y, f a x = pure (ForInStep.yield y) ∧ I y) →
      ∀ (b : β), I b → I (forIn xs b f).run
  | [], _, _, hb => hb
  | a :: xs, hf, b, hb => by
    obtain ⟨y, hy, hI⟩ := hf a List.mem_cons_self b hb
    rw [List.forIn_cons, hy]
    exact forIn_yields_mem I f xs (fun a' ha' => hf a' (List.mem_cons_of_mem _ ha')) y hI

theorem rejoinAttester_mergerOwed (st : Stepping) (ti : Nat) :
    (rejoinAttester st ti).s.mergerOwed = st.s.mergerOwed := by
  unfold rejoinAttester
  dsimp only [Id.run, pure, bind]
  split
  · rfl
  split
  -- while a task verifies the rejoin is the wait for that verifying, which writes one task's wait
  · rcases waitVerifying_cases st ti with e | ⟨-, e⟩ <;> rw [e] <;> try rfl
  · simp only [emit_eq, mootOwed_eq, clearRejoinedRound_eq]

/-- A rejoin leaves no task waiting for its attestation where none did: the task it rejoins waits for its join, and the
task it holds while a task verifies waits for that verifying. -/
theorem rejoinAttester_no_wait (st : Stepping) (ti : Nat) (h : ∀ u ∈ st.s.tasks, u.wait ≠ WaitAttestation) :
    ∀ u ∈ (rejoinAttester st ti).s.tasks, u.wait ≠ WaitAttestation := by
  unfold rejoinAttester
  dsimp only [Id.run, pure, bind]
  split
  · exact h
  split
  · intro u hu
    rcases waitVerifying_cases st ti with e | ⟨-, e⟩ <;> rw [e] at hu
    · exact h u hu
    · simp only [putTask] at hu
      rcases List.mem_or_eq_of_mem_set hu with hu | rfl
      · exact h u hu
      · show WaitVerifying ≠ WaitAttestation
        decide
  · simp only [emit_eq, mootOwed_eq, clearRejoinedRound_eq, putTask]
    intro u hu
    rcases List.mem_or_eq_of_mem_set hu with hu | rfl
    · exact h u hu
    · simp [WaitJoin, WaitAttestation]

theorem finishAttested_mergerOwed (st : Stepping) : (finishAttested st).s.mergerOwed = st.s.mergerOwed := by
  obtain ⟨_, _, _, _, h⟩ := finishRounds_held (st.s.tasks.length + 1) st
  unfold finishAttested
  rw [h]

/-- The finish leaves no task waiting for its attestation where none did: it makes tasks done, waiting for nothing. -/
theorem finish_no_wait (st : Stepping) (h : ∀ u ∈ st.s.tasks, u.wait ≠ WaitAttestation) :
    ∀ u ∈ (finishAttested st).s.tasks, u.wait ≠ WaitAttestation := by
  intro u hu
  obtain ⟨hlen, -, hd⟩ := finishAttested_tasks st
  obtain ⟨i, hi, rfl⟩ := List.mem_iff_getElem.mp hu
  have hg : (finishAttested st).s.tasks[i] = (finishAttested st).s.tasks.getD i default := by
    simp [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hi]
  rw [hg]
  have hi' : i < st.s.tasks.length := hlen ▸ hi
  have hmem : st.s.tasks.getD i default ∈ st.s.tasks := by
    simp [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hi']
  rcases hd i with e | ⟨-, e⟩ <;> rw [e]
  · exact h _ hmem
  · simp [WaitAttestation]

/-- The finish leaves no task at its owner's acceptance waiting for nothing where none stood there: it makes tasks
done. -/
theorem finish_off_acceptance (st : Stepping) (h : ∀ u ∈ st.s.tasks, ¬ SettleFrame.AtAcceptance u) :
    ∀ u ∈ (finishAttested st).s.tasks, ¬ SettleFrame.AtAcceptance u := by
  intro u hu
  obtain ⟨hlen, -, hd⟩ := finishAttested_tasks st
  obtain ⟨i, hi, rfl⟩ := List.mem_iff_getElem.mp hu
  have hg : (finishAttested st).s.tasks[i] = (finishAttested st).s.tasks.getD i default := by
    simp [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hi]
  rw [hg]
  have hi' : i < st.s.tasks.length := hlen ▸ hi
  have hmem : st.s.tasks.getD i default ∈ st.s.tasks := by
    simp [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hi']
  rcases hd i with e | ⟨-, e⟩ <;> rw [e]
  · exact h _ hmem
  · rintro ⟨hr, -⟩
    exact absurd hr (by dsimp only; decide)

/-- A rejoin leaves no task at its owner's acceptance waiting for nothing where none stood there: the task it rejoins
waits for its join, and the task it holds while a task verifies waits for that verifying. -/
theorem rejoinAttester_off_acceptance (st : Stepping) (ti : Nat)
    (h : ∀ u ∈ st.s.tasks, ¬ SettleFrame.AtAcceptance u) :
    ∀ u ∈ (rejoinAttester st ti).s.tasks, ¬ SettleFrame.AtAcceptance u := by
  unfold rejoinAttester
  dsimp only [Id.run, pure, bind]
  split
  · exact h
  split
  · intro u hu
    rcases waitVerifying_cases st ti with e | ⟨-, e⟩ <;> rw [e] at hu
    · exact h u hu
    · simp only [putTask] at hu
      rcases List.mem_or_eq_of_mem_set hu with hu | rfl
      · exact h u hu
      · rintro ⟨-, hw, -⟩
        exact absurd hw (by dsimp only; decide)
  · simp only [emit_eq, mootOwed_eq, clearRejoinedRound_eq, putTask]
    intro u hu
    rcases List.mem_or_eq_of_mem_set hu with hu | rfl
    · exact h u hu
    · rintro ⟨-, hw, -⟩
      simp [WaitJoin] at hw

/-- Where no task waits for its attestation, one pass of the copy's settle moves no task on, so MergerOwed stays and
still no task waits for its attestation. -/
theorem pass_keeps_mergerOwed (st : Stepping) (h : ∀ u ∈ st.s.tasks, u.wait ≠ WaitAttestation) :
    (settlePass st).s.mergerOwed = st.s.mergerOwed ∧ ∀ u ∈ (settlePass st).s.tasks, u.wait ≠ WaitAttestation := by
  have hW := finish_no_wait st h
  unfold settlePass
  dsimp only [Id.run, pure, bind]
  split
  · exact ⟨rfl, h⟩
  · refine forIn_yields_mem (fun x : Stepping => x.s.mergerOwed = st.s.mergerOwed ∧
      ∀ u ∈ x.s.tasks, u.wait ≠ WaitAttestation) _ _ ?_ _ ⟨finishAttested_mergerOwed st, hW⟩
    intro u hu x hx
    have hwu := hW u hu
    repeat' split
    all_goals first
      | exact ⟨_, rfl, hx⟩
      | exact ⟨_, rfl, (rejoinAttester_mergerOwed _ _).trans hx.1, rejoinAttester_no_wait _ _ hx.2⟩
      | (exfalso; simp_all)

/-- Where no task waits for its attestation or stands at its owner's acceptance waiting for nothing, one pass of the
copy's settle leaves none so: it only finishes and rejoins. -/
theorem pass_off_acceptance (st : Stepping) (h : ∀ u ∈ st.s.tasks, u.wait ≠ WaitAttestation)
    (ha : ∀ u ∈ st.s.tasks, ¬ SettleFrame.AtAcceptance u) :
    ∀ u ∈ (settlePass st).s.tasks, ¬ SettleFrame.AtAcceptance u := by
  have hW := finish_no_wait st h
  have hA := finish_off_acceptance st ha
  unfold settlePass
  dsimp only [Id.run, pure, bind]
  split
  · exact ha
  · refine (forIn_yields_mem (fun x : Stepping => (∀ u ∈ x.s.tasks, u.wait ≠ WaitAttestation) ∧
      ∀ u ∈ x.s.tasks, ¬ SettleFrame.AtAcceptance u) _ _ ?_ _ ⟨hW, hA⟩).2
    intro u hu x hx
    have hwu := hW u hu
    repeat' split
    all_goals first
      | exact ⟨_, rfl, hx⟩
      | exact ⟨_, rfl, rejoinAttester_no_wait _ _ hx.1, rejoinAttester_off_acceptance _ _ hx.2⟩
      | (exfalso; simp_all)

/-- Where no task waits for its attestation and none stands at its owner's acceptance waiting for nothing, the copy's
settle, its round repeated, moves no task on, so MergerOwed stays: each round's sign-off pass finds no task signed
off (`SettleFrame.atAcceptance_of_signedOff`), and its pass only finishes and rejoins, which leave no task waiting for
its attestation or at an acceptance waiting for nothing. -/
theorem settle_keeps_mergerOwed (st : Stepping) (h : ∀ u ∈ st.s.tasks, u.wait ≠ WaitAttestation)
    (ha : ∀ u ∈ st.s.tasks, ¬ SettleFrame.AtAcceptance u) :
    (settleAttestations st).s.mergerOwed = st.s.mergerOwed :=
  (SettleRepeat.settle_inv_of (fun x => x.s.mergerOwed = st.s.mergerOwed ∧
      (∀ u ∈ x.s.tasks, u.wait ≠ WaitAttestation) ∧ ∀ u ∈ x.s.tasks, ¬ SettleFrame.AtAcceptance u)
    (fun x hx => ⟨(pass_keeps_mergerOwed x hx.2.1).1.trans hx.1, (pass_keeps_mergerOwed x hx.2.1).2,
      pass_off_acceptance x hx.2.1 hx.2.2⟩)
    (fun x hx => by
      have hn : ∀ k, k < x.s.tasks.length → signedOff x.s (x.s.tasks.getD k default) = false := fun k hk =>
        Bool.eq_false_iff.mpr fun hs => hx.2.2 _
          (by simp [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hk])
          (SettleFrame.atAcceptance_of_signedOff hs)
      rw [SignOffRest.settleSignOffs_none x hn]
      exact hx)
    (fun _ hx => by unfold verifyUnmerged; split <;> exact hx)
    st ⟨rfl, h, ha⟩).1

/-- Task `x` signed off at its owner's acceptance, the step before its merge, its own pull request merged to main. -/
def xSignedBeforeMerge : Task :=
  { (default : Task) with
    id := "x", «at» := 1, state := TaskRunning, pullState := PullRequestMerged,
    line := [{ (default : LineStep) with
               phase := Accepting, role := Architect, claim := "L-1/architect", owner := true },
             { (default : LineStep) with phase := Merging, role := Merger, claim := "m" }] }

/-- A plan that does not attest: `x` has signed off and owes its merger for the run at entry 1.
Its newer entry 2 was not given. -/
def mergeSignedState : State :=
  { (default : State) with
    issue := "L-7", tree := "L-1", generation := 1, owner := "L-1/architect",
    mergerOwed := [{ task := "x", entry := 1 }],
    tasks := [xSignedBeforeMerge],
    runs := [{ (run 2 Merger "m" 1) with task := "x" },
             { (run 2 Merger "m" 2) with task := "x", given := false }],
    rows := [{ (default : Row) with task := "x", place := 1, role := Architect, completed := 200 }] }

/-- Why `settle_keeps_mergerOwed` reads the acceptance: no task waits for its attestation, yet the settle clears
`x`'s old merger debt. Its first round's sign-off pass moves `x` into its merge, which takes the merge of its own
pull request (`takesMergeAtMove`). The newer run was not given, so the take adds no debt to replace the old one. -/
theorem settle_drops_mergerOwed_of_signedOff :
    (∀ u ∈ mergeSignedState.tasks, u.wait ≠ WaitAttestation) ∧
    mergeSignedState.mergerOwed = [{ task := "x", entry := 1 }] ∧
    (settleAttestations { s := mergeSignedState, effects := [], «at» := 300 }).s.mergerOwed = [] := by
  decide +kernel

/-- `broken`'s answer meets no `StaysAttest`: every stepping the clause admits keeps `s1`'s MergerOwed and has no task
waiting for its attestation or at its owner's acceptance waiting for nothing, so its settle keeps MergerOwed, which the
planted answer clears. -/
theorem stays_refuted :
    ¬ StaysAttest s1 200 stillB ({ (step s1 e1).1 with mergerOwed := [] }, (step s1 e1).2) [] := by
  rintro ⟨pre, hS, ⟨L, ev, hpre⟩, -, -, -, -, -, -⟩
  have hT : pre.s.tasks = s1.tasks := by
    rw [hpre]
    show joinedTasks s1 stillB = s1.tasks
    decide +kernel
  have hW : ∀ u ∈ pre.s.tasks, u.wait ≠ WaitAttestation := by
    rw [hT]
    decide +kernel
  have hA : ∀ u ∈ pre.s.tasks, ¬ SettleFrame.AtAcceptance u := by
    rw [hT]
    unfold SettleFrame.AtAcceptance
    decide +kernel
  have hm : pre.s.mergerOwed = [{ task := "a", entry := 1 }] := by
    rw [hpre]
    exact case_facts.2.2.2.2.2.1
  have h1 := congrArg (fun o : State × List Effect => o.1.mergerOwed) hS
  simp only at h1
  rw [settle_keeps_mergerOwed pre hW hA, hm] at h1
  cases h1

theorem refutes : ¬ ValidReportAdvances broken := by
  intro h
  have hc := h.at s1 200 stillB
  unfold ValidReportAdvancesAt at hc
  rw [planted] at hc
  obtain ⟨-, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, c28, -⟩ := hc
  exact stays_refuted (c28 case_facts.1 case_facts.2.1 case_facts.2.2.1 case_facts.2.2.2.2.1)

theorem satisfies_c5 : AccWf.Transport.AllC5 broken := by
  refine AccWf.Transport.c5_of_report_state broken (fun s e hk => broken_other fun h => hk (by rw [h.2]; rfl))
    (fun s e => ?_) (fun s e => ?_) (fun s e ha => broken_other fun h => ?_) (fun s e => ?_)
  · by_cases h : s = s1 ∧ e = e1
    · simp only [broken, h, and_self, ↓reduceIte]
    · rw [broken_other h]
  · by_cases h : s = s1 ∧ e = e1
    · simp only [broken, h, and_self, ↓reduceIte]
    · rw [broken_other h]
  · obtain ⟨rfl, rfl⟩ := h
    exact case_facts.2.2.2.2.2.2.2 ha
  · by_cases h : s = s1 ∧ e = e1
    · simp only [broken, h, and_self, ↓reduceIte]
    · rw [broken_other h]

/-- After the copy, the merger's completion of `a` asks `judge_close`; after `broken` it is refused. -/
theorem merger_completion_lost :
    (step (step s1 e1).1 (NewReport 300 merger)).2.map (·.kind) = [EffectJudgeClose, EffectReportStep] ∧
    (step (broken s1 e1).1 (NewReport 300 merger)).2.map (·.kind) = [EffectRefuse] := by
  decide +kernel

/-- The statement with its cases read from doc.go rejects it too. -/
theorem refutes_rule : ¬ ValidReportAdvancesRule broken := fun h => refutes ((validReportAdvancesRule_iff broken).1 h)

/-- info: 'AccWf.AttestingStillDropsMergerOwed.forIn_yields_mem' depends on axioms: [propext, Quot.sound] -/
#guard_msgs in #print axioms forIn_yields_mem
/--
info: 'AccWf.AttestingStillDropsMergerOwed.rejoinAttester_mergerOwed' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms rejoinAttester_mergerOwed
/--
info: 'AccWf.AttestingStillDropsMergerOwed.finishAttested_mergerOwed' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms finishAttested_mergerOwed
/-- info: 'AccWf.AttestingStillDropsMergerOwed.case_facts' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms case_facts
/-- info: 'AccWf.AttestingStillDropsMergerOwed.pre_settles' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms pre_settles
/--
info: 'AccWf.AttestingStillDropsMergerOwed.settle_keeps_mergerOwed' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms settle_keeps_mergerOwed
/--
info: 'AccWf.AttestingStillDropsMergerOwed.settle_drops_mergerOwed_of_signedOff' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms settle_drops_mergerOwed_of_signedOff
/--
info: 'AccWf.AttestingStillDropsMergerOwed.stays_refuted' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms stays_refuted
/-- info: 'AccWf.AttestingStillDropsMergerOwed.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes
/-- info: 'AccWf.AttestingStillDropsMergerOwed.refutes_rule' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes_rule
/-- info: 'AccWf.AttestingStillDropsMergerOwed.satisfies_c5' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms satisfies_c5
/--
info: 'AccWf.AttestingStillDropsMergerOwed.merger_completion_lost' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms merger_completion_lost

end AccWf.AttestingStillDropsMergerOwed

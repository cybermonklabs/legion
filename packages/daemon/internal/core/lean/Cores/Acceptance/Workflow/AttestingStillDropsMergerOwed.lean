import Cores.Workflow.Proofs
import Cores.Acceptance.Workflow.Transport
import Cores.Acceptance.Workflow.StillDropsMergerOwed

/-!
# Acceptance (R5): on a plan that attests, a valid report that moves nothing and clears `MergerOwed` is refused

W1 was closed by stating the whole output state of a report that moves nothing (`Stays`, `DeferOutcome`:
`∃ L, s' = TakenState s t r L`) and of a stuck round (`StuckOutcome`), the `s.attests = false` halves of the clauses.
The attesting halves now state the stepping `pre` before the settle whole as well: `StaysAttest`'s `AttestTakenR`
(rule 17's taken state but for the evidence kept, `T`'s joined head and inputs, the last effect id and, at a reviewer's
completion, `T`'s round, `RoundOn`, INFRA-6532 spec R7 revised 2026-12-19), and the same
for `StuckAttest`, `HeldAnyOutcome`, `GateHoldOutcome` and `LateReviewOutcome`. At 4426a10b6bae they pinned only
`applied`, `movedAt`, `runs`, `owed`, the task places and the effects, and this planted step met them.

`s1` is W1b's `twoTasks` (`Cores/Acceptance/Workflow/StillDropsMergerOwed.lean`) on a plan that attests: task `a`
verifies, its merger owed; task `b`'s tester reports no verdict (valid, still). `broken` is `Workflow.step` with one
change, W1b's: at that report it clears `mergerOwed`. `refutes` shows the registered `ValidReportAdvances` rejects it, by
clause 28 (`StaysAttest`): its `pre` keeps `s1`'s MergerOwed, no task of `pre` waits for its attestation, so the copy's
settle moves no task on and keeps MergerOwed (`settle_keeps_mergerOwed`), and the planted answer has it cleared.
`satisfies_c5`: the other step-function statements still hold. `merger_completion_lost`: the merger's completion of `a`
then is refused, where after the copy it asks `judge_close`.
-/

namespace AccWf.AttestingStillDropsMergerOwed

open Workflow Workflow.Witness AccWf.StillDropsMergerOwed

def s1 : State := { twoTasks with attests := true }
def e1 : Event := NewReport 200 stillB

def broken (s : State) (e : Event) : State × List Effect :=
  if s = s1 ∧ e = e1 then ({ (step s e).1 with mergerOwed := false }, (step s e).2) else step s e

/-- The stepping before the settle that `broken`'s answer settles from. -/
def pre' : Stepping := { afterTaken s1 200 stillB with s.mergerOwed := false }

theorem case_facts : Valid s1 stillB ∧ s1.attests = true ∧ ¬ LateReviewed s1 stillB ∧ Still s1 200 stillB ∧
    StillAttest s1 200 stillB ∧ s1.mergerOwed = true ∧ (step s1 e1).1.mergerOwed = true ∧
    (step s1 e1).1.applied ≠ s1.applied := by
  decide +kernel

theorem broken_other {s : State} {e : Event} (h : ¬ (s = s1 ∧ e = e1)) : broken s e = step s e := by
  simp only [broken, h, ↓reduceIte]

theorem planted : broken s1 (NewReport 200 stillB) = ({ (step s1 e1).1 with mergerOwed := false }, (step s1 e1).2) := by
  simp only [broken, e1, and_self, ↓reduceIte]

theorem pre_settles : Settles pre' ({ (step s1 e1).1 with mergerOwed := false }, (step s1 e1).2) := by
  unfold Settles; decide +kernel

/-! The copy's settle of the attestations writes MergerOwed only where it moves a task on, and it moves on only a task
that waits for its attestation (`Step.lean`, `settleAttestations`). -/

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
    split <;> rfl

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
    -- S3's rejoin moots the round it held first (`t.round ≠ 0`); either way it writes the task at `ti` alone
    split
    all_goals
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

/-- Where no task waits for its attestation, the copy's settle, its pass repeated, moves no task on, so MergerOwed
stays. -/
theorem settle_keeps_mergerOwed (st : Stepping) (h : ∀ u ∈ st.s.tasks, u.wait ≠ WaitAttestation) :
    (settleAttestations st).s.mergerOwed = st.s.mergerOwed :=
  (SettleRepeat.settle_inv (fun x => x.s.mergerOwed = st.s.mergerOwed ∧ ∀ u ∈ x.s.tasks, u.wait ≠ WaitAttestation)
    (fun x hx => ⟨(pass_keeps_mergerOwed x hx.2).1.trans hx.1, (pass_keeps_mergerOwed x hx.2).2⟩) st ⟨rfl, h⟩).1

/-- `broken`'s answer meets no `StaysAttest` with clause 28's notices (the round, `roundOf`): every stepping the clause
admits keeps `s1`'s MergerOwed and has no task waiting for its attestation, so its settle keeps MergerOwed, which the
planted answer clears. -/
theorem stays_refuted :
    ¬ StaysAttest s1 200 stillB ({ (step s1 e1).1 with mergerOwed := false }, (step s1 e1).2)
      (roundOf s1 200 stillB) := by
  rintro ⟨pre, hS, ⟨⟨L, ev, hpre⟩, hRO⟩, -, -, -, -, -, -⟩
  have hJ : joinedTasks s1 stillB = s1.tasks := by decide +kernel
  have hW0 : ∀ u ∈ s1.tasks, u.wait ≠ WaitAttestation := by decide +kernel
  have hW : ∀ u ∈ pre.s.tasks, u.wait ≠ WaitAttestation := by
    unfold RoundOn at hRO
    rw [hJ] at hRO
    split at hRO
    · obtain ⟨k, -, ht⟩ := hRO
      intro u hu
      rw [ht] at hu
      rcases List.mem_or_eq_of_mem_set hu with hu | rfl
      · exact hW0 u hu
      · show (s1.tasks.getD (Case.index s1 stillB) default).wait ≠ WaitAttestation
        decide +kernel
    · rw [hRO]; exact hW0
  have hm : pre.s.mergerOwed = true := (congrArg State.mergerOwed hpre).trans case_facts.2.2.2.2.2.1
  have h1 := congrArg (fun o : State × List Effect => o.1.mergerOwed) hS
  simp only at h1
  rw [settle_keeps_mergerOwed pre hW, hm] at h1
  exact Bool.false_ne_true h1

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

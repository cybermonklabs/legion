import Cores.Workflow.SettlePasses

/-!
# Acceptance of e6eeae09: the registered settle statements as predicates of a planted pass

`SettleMovesFor p` is the statement of `Workflow.settle_moves` (SettleAttest.lean) with the copy's
`settleAttestations` replaced by a pass `p`, through `MovesBody` (defined beside `settle_moves`, with
`moves_of_settled` and `copy_settled` in SettlePasses.lean, so that `Workflow.SettleDetermined` reads them without
importing an acceptance module); `SettlePassesFor f` is the statement of `Workflow.settle_passes`
(SettlePasses.lean:369-372) with the copy's `settle` replaced by `f`. The controls `settleMovesFor_copy` and
`settlePassesFor_copy` are the registered theorems' own proof terms: they type-check only because the predicates are
the registered statements word for word.

`patched bad out` is the copy's pass everywhere but at the one input `bad`, where it gives `out`. Where
`AttestationsSettled bad out` holds (the first pass of `settle_passes`), `patched bad out` satisfies `settle_moves`'s
statement for every input, and `settle` with that first pass satisfies `settle_passes`' statement for every input.
-/

namespace Workflow.Acceptance.Settle

open Workflow SettleFrame SettleAttest SettleRules SettleKeeps SettlePasses

/-- `Workflow.settle_moves`' statement for a settle of the attestations `p`. -/
def SettleMovesFor (p : Stepping → Stepping) : Prop :=
  ∀ st : Stepping, (st.s.tasks.map (·.id)).Nodup → MovesBody st (p st)

/-- Control: the registered theorem's proof term proves `SettleMovesFor` of the copy. -/
theorem settleMovesFor_copy : SettleMovesFor settleAttestations := fun st hN => settle_moves st hN

/-- `Workflow.settle_passes`' statement for a settle `f`. -/
def SettlePassesFor (f : State → Core.Time → State × List Effect) : Prop :=
  ∀ (s : State) (t : Core.Time), (s.tasks.map (·.id)).Nodup →
    ∃ A B C D : Stepping,
      AttestationsSettled { s, effects := [], «at» := t } A ∧ RunsEnded none A B ∧ HeldReleased B C ∧
        JoinedAgain C D ∧ f s t = ((returnLacking D).s, (returnLacking D).effects)

/-- Control: the registered theorem's proof term proves `SettlePassesFor` of the copy's `settle`. -/
theorem settlePassesFor_copy : SettlePassesFor settle := fun s t hN => settle_passes s t hN

/-- The copy's `settle` (Step.lean) with its first pass `p`. -/
def settleWith (p : Stepping → Stepping) (s : State) (at_ : Core.Time) : State × List Effect :=
  let st := returnLacking (joinCarried (releaseHeldRetro (endOverRuns (p { s, effects := [], «at» := at_ }) none)))
  (st.s, st.effects)

/-- Control: with the copy's first pass, `settleWith` is the copy's `settle`. -/
theorem settleWith_copy : settleWith settleAttestations = settle := rfl

/-- A first pass that meets `AttestationsSettled` for every input makes `settleWith` meet `settle_passes`. -/
theorem settleWith_passes (p : Stepping → Stepping)
    (hp : ∀ st : Stepping, (st.s.tasks.map (·.id)).Nodup → AttestationsSettled st (p st)) :
    SettlePassesFor (settleWith p) := by
  intro s t hN
  have hA := hp { s, effects := [], «at» := t } hN
  have hR := runsEnded_endOverRuns (p { s, effects := [], «at» := t }) none
  have hNB : ((endOverRuns (p { s, effects := [], «at» := t }) none).s.tasks.map (·.id)).Nodup := by
    rw [hR]
    show ((p { s, effects := [], «at» := t }).s.tasks.map (·.id)).Nodup
    rw [hA.2.2.2.2.1]
    exact hN
  exact ⟨_, _, _, _, hA, hR, heldReleased_releaseHeldRetro _ hNB, joinedAgain_joinCarried _, rfl⟩

open Classical in
/-- The copy's settle of the attestations, except at the input `bad`, where it gives `out`. -/
noncomputable def patched (bad out : Stepping) (st : Stepping) : Stepping :=
  if st = bad then out else settleAttestations st

theorem patched_bad (bad out : Stepping) : patched bad out bad = out := by
  unfold patched
  simp

theorem patched_settled {bad out : Stepping} (hb : AttestationsSettled bad out) :
    ∀ st : Stepping, (st.s.tasks.map (·.id)).Nodup → AttestationsSettled st (patched bad out st) := by
  intro st hN
  unfold patched
  split
  · rename_i h
    subst h
    exact hb
  · exact copy_settled st hN

/-- The planted pass meets `settle_moves`' statement for every input. -/
theorem patched_moves {bad out : Stepping} (hb : AttestationsSettled bad out) : SettleMovesFor (patched bad out) :=
  fun st hN => moves_of_settled (patched_settled hb st hN)

/-- The copy's `settle` with the planted first pass meets `settle_passes`' statement for every input. -/
theorem patched_passes {bad out : Stepping} (hb : AttestationsSettled bad out) :
    SettlePassesFor (settleWith (patched bad out)) :=
  settleWith_passes _ (patched_settled hb)

/-- At `bad` (an input with no effects yet), the planted `settle` runs the copy's later passes on `out`. -/
theorem settleWith_patched_at (bad out : Stepping) (hb : bad = { s := bad.s, effects := [], «at» := bad.«at» }) :
    settleWith (patched bad out) bad.s bad.«at» =
      ((returnLacking (joinCarried (releaseHeldRetro (endOverRuns out none)))).s,
       (returnLacking (joinCarried (releaseHeldRetro (endOverRuns out none)))).effects) := by
  unfold settleWith
  rw [← hb, patched_bad]

instance (T : Task) (m : List Effect) : Decidable (AsksJoin T m) := by
  unfold AsksJoin
  infer_instance

instance (s x : State) (T : Task) (m : List Effect) : Decidable (EndsStep s x T m) := by
  unfold EndsStep
  infer_instance

instance (s x : State) (t : Task) : Decidable (WorkRejected s x t) := by unfold WorkRejected; infer_instance

/-- The parts of `WaitsSettled` that do not read the settle's stepping: whether GitHub decides the step, which
`WorkStandsDoc` reads on the stepping, read as far as `t`'s own work (`githubDecides` reads it first: a task whose own
work is on main is decided by no GitHub approval on any stepping). -/
def SettledParts (s : State) (t : Task) : Prop :=
  t.state = TaskRunning ∧ t.wait = WaitAttestation ∧ JoinReady s t ∧ (stepAt t t.«at»).2 = true ∧
    ((stepRow s t).completed ≠ 0 ∨
      onMain t = false ∧ (stepRow s t).decision.state = DecisionApproved ∧ (stepRow s t).decision.person = false)

/-- A task `WaitsSettled` on any stepping holds its `SettledParts`. -/
theorem settledParts_of {s x : State} {t : Task} (h : WaitsSettled s x t) : SettledParts s t := by
  obtain ⟨a, b, c, d, e⟩ := h
  refine ⟨a, b, c, d, e.imp_right fun ⟨g, h1, h2⟩ => ⟨?_, h1, h2⟩⟩
  simp only [githubDecides, Bool.and_eq_true, Bool.not_eq_true'] at g
  exact g.1

/-- The parts of `ReviewLeft` that do not read the settle's stepping: a review whose task's own pull request moved past
the head the review read, whether or not GitHub decides it. -/
def LeftParts (t : Task) : Prop :=
  (stepAt t t.«at»).1.phase = Reviewing ∧ t.pullState ≠ "" ∧ t.joinedHead ≠ "" ∧ t.pullHead ≠ t.joinedHead

/-- A `ReviewLeft` on any stepping holds its `LeftParts`. -/
theorem leftParts_of {x : State} {t : Task} (h : ReviewLeft x t) : LeftParts t :=
  ⟨h.1, h.2.2.1, h.2.2.2.1, h.2.2.2.2⟩

/-- The parts of `RejoinsWaiting` that do not read the settle's stepping: its work standing as far as `SettledParts`
reads it, its rejection read without the stepping's verdict and request reads (`rowRejects_parts`: a rejection failed
or requested changes) and without R7's `MergedRow`, and its failure, unreported row or left review (as far as
`LeftParts` reads it) without R7's `MayRejoin`. -/
def WaitingParts (s : State) (t : Task) : Prop :=
  implements t = false ∧ SettledParts s t ∧
    (joinedCurrent s.tasks t = false ∨
      ((stepRow s t).verdict = VerdictFail ∨ (stepRow s t).decision.state = DecisionChangesRequested) ∨
      WorkUnreported s t ∨ LeftParts t)

/-- A step at reviewing that attests no input, off main, whose row holds no mark of a failure recorded as defects
(`mainFailureRecorded`) and no approval that lets it on: GitHub decides it on every stepping (`githubDecides` reads only
`t`'s own work where the step attests no input), so `ReviewLets` fails on every stepping, as `MergedRow` reads the row's
mark first. -/
def ReviewRefuses (s : State) (t : Task) : Prop :=
  (stepAt t t.«at»).1.phase = Reviewing ∧ (stepAt t t.«at»).1.attests = false ∧ onMain t = false ∧
    (stepRow s t).mainFailureRecorded = false ∧
    ¬ ((stepRow s t).decision.state = DecisionApproved ∧ (stepRow s t).decision.head = t.pullHead ∧
      ((stepRow s t).decision.person = true → (stepRow s t).commit ≠ "" ∨ (stepRow s t).record ≠ ""))

/-- A task the settle's rule neither rejoins nor moves on, read without the settle's stepping. -/
def LeftByRule (s : State) (t : Task) : Prop :=
  ¬ RejoinsIdle s t ∧ ¬ WaitingParts s t ∧ (¬ SettledParts s t ∨ ReviewRefuses s t)

instance (s : State) (t : Task) : Decidable (SettledParts s t) := by unfold SettledParts; infer_instance
instance (t : Task) : Decidable (LeftParts t) := by unfold LeftParts; infer_instance
instance (s : State) (t : Task) : Decidable (WaitingParts s t) := by unfold WaitingParts; infer_instance
instance (s : State) (t : Task) : Decidable (ReviewRefuses s t) := by unfold ReviewRefuses; infer_instance
instance (s : State) (t : Task) : Decidable (LeftByRule s t) := by unfold LeftByRule; infer_instance

/-- A step that attests no input attests none on any stepping. -/
theorem attestedInputs_noAttest {x : State} {t : Task} (h : (stepAt t t.«at»).1.attests = false) :
    attestedInputs x t t.«at» = [] := by
  unfold attestedInputs
  cases x.attests <;> simp [h]

/-- A row with no mark of a failure recorded as defects is no `MergedRow` on any stepping. -/
theorem not_mergedRow {s x : State} {t : Task} (h : (stepRow s t).mainFailureRecorded = false) :
    ¬ MergedRow s x t := by
  unfold MergedRow mergedFailure
  generalize entryRun x.runs t.id (stepRow s t).place (stepRow s t).role = p
  obtain ⟨e, ok⟩ := p
  simp [h]

/-- A task `LeftByRule` is neither rejoined nor moved on, whatever stepping the settle holds at it: `chain_left`'s
hypothesis for that task. -/
theorem left_by_rule {s : State} {t : Task} (h : LeftByRule s t) (x : State) :
    ¬ (RejoinsIdle s t ∨ RejoinsWaiting s x t) ∧ ¬ SettleAttest.MovesOn s x t := by
  obtain ⟨hi, hw, hm⟩ := h
  refine ⟨?_, ?_⟩
  · rintro (c | ⟨a, b, c⟩)
    · exact hi c
    · exact hw ⟨a, settledParts_of b,
        c.imp_right fun ⟨_, r⟩ => r.imp (fun w => rowRejects_parts w.1) (Or.imp_right leftParts_of)⟩
  · rintro ⟨w, -, l⟩
    rcases hm with hm | ⟨p, na, o, f, n⟩
    · exact hm (settledParts_of w)
    · refine n (l p ?_ (not_mergedRow f))
      rw [attestedInputs_noAttest na]
      simp [githubDecides, onMainFailure, o]

/-- `AttestationsSettled st A` on an attesting plan whose tree does not linger, from its parts, the frame, the rule
checked for each task of `st`, and the chain of its steps. -/
theorem settled_of (st A : Stepping) (m : List Effect) (hK : SettleKeeps.Kept st A) (ha : st.s.attests = true)
    (hl : st.s.lingers = false) (happ : A.s.applied = st.s.applied) (hmv : A.s.movedAt = st.s.movedAt)
    (hid : A.s.tasks.map (·.id) = st.s.tasks.map (·.id)) (he : A.effects = st.effects ++ m)
    (hF : ∀ j, j < st.s.tasks.length →
      (A.s.tasks.getD j default = st.s.tasks.getD j default ∨
       A.s.tasks.getD j default = { st.s.tasks.getD j default with state := TaskDone, wait := "" } ∨
       (((st.s.tasks.getD j default).wait = WaitAttestation ∨ implements (st.s.tasks.getD j default) = false) ∧
        ((A.s.tasks.getD j default).wait = WaitAttestation ∨
         ∃ f ∈ m, (f.kind = EffectEndStep ∧ f.step.task = (st.s.tasks.getD j default).id) ∨
                  (f.kind = EffectJoin ∧ f.join.task = (st.s.tasks.getD j default).id)))))
    (hR : ∀ j, j < st.s.tasks.length →
      AttestRule st j (A.s.tasks.getD j default) m)
    (hC : SettleChain st A) :
    AttestationsSettled st A := by
  have hlen : A.s.tasks.length = st.s.tasks.length := by
    simpa using congrArg List.length hid
  refine ⟨hK, fun h => ?_, happ, hmv, hid, m, he, fun j => ?_, fun _ _ => ⟨hR, hC⟩⟩
  · rcases h with h | h
    · rw [ha] at h; exact absurd h (by decide)
    · rw [hl] at h; exact absurd h (by decide)
  · by_cases hj : j < st.s.tasks.length
    · exact hF j hj
    · left
      have h1 : st.s.tasks.length ≤ j := by omega
      have h2 : A.s.tasks.length ≤ j := by omega
      simp [List.getD_eq_getElem?_getD, List.getElem?_eq_none h1, List.getElem?_eq_none h2]

end Workflow.Acceptance.Settle

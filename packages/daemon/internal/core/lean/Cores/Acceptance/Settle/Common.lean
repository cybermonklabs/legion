import Cores.Workflow.SettlePasses

/-!
# Acceptance of e6eeae09: the registered settle statements as predicates of a planted pass

`SettleMovesFor p` is the statement of `Workflow.settle_moves` (SettleAttest.lean) with the copy's pass of the settle
(`settlePass`, which `settleAttestations` repeats until a pass changes nothing) replaced by a
pass `p`, through `MovesBody` (defined beside `settle_moves`, with `moves_of_settled` and `copy_settled` in
SettlePasses.lean, so that `Workflow.SettleDetermined` reads them without importing an acceptance module);
`SettlePassesFor f` is the statement of `Workflow.settle_passes` (SettlePasses.lean) with the copy's `settle` replaced by
`f`. The controls `settleMovesFor_copy` and `settlePassesFor_copy` are the registered theorems' own proof terms: they
type-check only because the predicates are the registered statements word for word.

`patched bad out` is the copy's pass everywhere but at the one input `bad`, where it gives `out`. Where
`AttestationsSettled bad out` holds (a pass of `settle_passes`' attestations settle), `patched bad out` satisfies
`settle_moves`'s statement for every input. `patchedSettle bad out` is the copy's settle of the attestations everywhere
but at `bad`, where it gives `out`; where `AttestationsRepeated bad out` holds (`settle_passes`' attestations settle,
after the release of the waits for a verifying), `settle` with that settle of the attestations satisfies
`settle_passes`' statement for every input.

The copy's settle of the attestations repeats its pass, so `patched` is the planted pass and `patchedSettle` the planted
settle.
-/

namespace Workflow.Acceptance.Settle

open Workflow SettleFrame SettleAttest SettleRules SettleKeeps SettlePasses

/-- `Workflow.settle_moves`' statement for a settle of the attestations `p`. -/
def SettleMovesFor (p : Stepping → Stepping) : Prop :=
  ∀ st : Stepping, (st.s.tasks.map (·.id)).Nodup → MovesBody st (p st)

/-- Control: the registered theorem's proof term proves `SettleMovesFor` of the copy's pass. -/
theorem settleMovesFor_copy : SettleMovesFor settlePass := fun st hN => settle_moves st hN

/-- `Workflow.settle_passes`' statement for a settle `f`. -/
def SettlePassesFor (f : State → Core.Time → State × List Effect) : Prop :=
  ∀ (s : State) (t : Core.Time), (s.tasks.map (·.id)).Nodup →
    ∃ R A B C D : Stepping,
      VerifyingReleased { s, effects := [], «at» := t } R ∧
      AttestationsRepeated R A ∧ RunsEnded none A B ∧ HeldReleased B C ∧
        JoinedAgain C D ∧ f s t = ((returnLacking D).s, (returnLacking D).effects)

/-- Control: the registered theorem's proof term proves `SettlePassesFor` of the copy's `settle`. -/
theorem settlePassesFor_copy : SettlePassesFor settle := fun s t hN => settle_passes s t hN

/-- The copy's `settle` (Step.lean) with its settle of the attestations `p`, after the release of the verifying
waits. -/
def settleWith (p : Stepping → Stepping) (s : State) (at_ : Core.Time) : State × List Effect :=
  let st := returnLacking (joinCarried (releaseHeldRetro
    (endOverRuns (p (releaseVerifying { s, effects := [], «at» := at_ })) none)))
  (st.s, st.effects)

/-- Control: with the copy's settle of the attestations, `settleWith` is the copy's `settle`. -/
theorem settleWith_copy : settleWith settleAttestations = settle := rfl

/-- A settle of the attestations that meets `AttestationsRepeated` for every input makes `settleWith` meet
`settle_passes`. -/
theorem settleWith_passes (p : Stepping → Stepping)
    (hp : ∀ st : Stepping, (st.s.tasks.map (·.id)).Nodup → AttestationsRepeated st (p st)) :
    SettlePassesFor (settleWith p) := by
  intro s t hN
  have hNR : ((releaseVerifying { s, effects := [], «at» := t }).s.tasks.map (·.id)).Nodup := by
    rw [releaseVerifying_ids]
    exact hN
  have hA := hp (releaseVerifying { s, effects := [], «at» := t }) hNR
  have hR := runsEnded_endOverRuns (p (releaseVerifying { s, effects := [], «at» := t })) none
  have hNB : ((endOverRuns (p (releaseVerifying { s, effects := [], «at» := t })) none).s.tasks.map (·.id)).Nodup := by
    rw [hR]
    show ((p (releaseVerifying { s, effects := [], «at» := t })).s.tasks.map (·.id)).Nodup
    rw [hA.ids]
    exact hNR
  exact ⟨_, _, _, _, _, rfl, hA, hR, heldReleased_releaseHeldRetro _ hNB, joinedAgain_joinCarried _, rfl⟩

open Classical in
/-- The copy's pass of the settle of the attestations, except at the input `bad`, where it gives `out`. -/
noncomputable def patched (bad out : Stepping) (st : Stepping) : Stepping :=
  if st = bad then out else settlePass st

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

open Classical in
/-- The copy's settle of the attestations, except at the input `bad`, where it gives `out`. -/
noncomputable def patchedSettle (bad out : Stepping) (st : Stepping) : Stepping :=
  if st = bad then out else settleAttestations st

theorem patchedSettle_bad (bad out : Stepping) : patchedSettle bad out bad = out := by
  unfold patchedSettle
  simp

theorem patchedSettle_repeated {bad out : Stepping} (hb : AttestationsRepeated bad out) :
    ∀ st : Stepping, (st.s.tasks.map (·.id)).Nodup → AttestationsRepeated st (patchedSettle bad out st) := by
  intro st hN
  unfold patchedSettle
  split
  · rename_i h
    subst h
    exact hb
  · exact copy_repeated st hN

/-- The copy's `settle` with the planted settle of the attestations meets `settle_passes`' statement for every
input. -/
theorem patched_passes {bad out : Stepping} (hb : AttestationsRepeated bad out) :
    SettlePassesFor (settleWith (patchedSettle bad out)) :=
  settleWith_passes _ (patchedSettle_repeated hb)

/-- At `bad`, with no effects yet and unchanged by the release of verifying waits, `settleWith` runs the later
passes on `out` when `p bad = out`. -/
theorem settleWith_at (p : Stepping → Stepping) (bad out : Stepping) (hp : p bad = out)
    (hb : bad = { s := bad.s, effects := [], «at» := bad.«at» }) (hr : releaseVerifying bad = bad) :
    settleWith p bad.s bad.«at» =
      ((returnLacking (joinCarried (releaseHeldRetro (endOverRuns out none)))).s,
       (returnLacking (joinCarried (releaseHeldRetro (endOverRuns out none)))).effects) := by
  unfold settleWith
  rw [← hb, hr, hp]

/-- At `bad`, the planted `settle` with the planted pass runs the copy's later passes on `out`. -/
theorem settleWith_patched_at (bad out : Stepping) (hb : bad = { s := bad.s, effects := [], «at» := bad.«at» })
    (hr : releaseVerifying bad = bad) :
    settleWith (patched bad out) bad.s bad.«at» =
      ((returnLacking (joinCarried (releaseHeldRetro (endOverRuns out none)))).s,
       (returnLacking (joinCarried (releaseHeldRetro (endOverRuns out none)))).effects) :=
  settleWith_at _ bad out (patched_bad bad out) hb hr

/-- At `bad`, the planted `settle` with the planted settle of the attestations runs the copy's later passes on `out`. -/
theorem settleWith_patchedSettle_at (bad out : Stepping)
    (hb : bad = { s := bad.s, effects := [], «at» := bad.«at» }) (hr : releaseVerifying bad = bad) :
    settleWith (patchedSettle bad out) bad.s bad.«at» =
      ((returnLacking (joinCarried (releaseHeldRetro (endOverRuns out none)))).s,
       (returnLacking (joinCarried (releaseHeldRetro (endOverRuns out none)))).effects) :=
  settleWith_at _ bad out (patchedSettle_bad bad out) hb hr

/-- Control: the planted settle can run with a verifier and an existing verifying wait. -/
example (out : Stepping) :
    let bad : Stepping :=
      { s := { (default : State) with tasks := [
          { (default : Task) with id := "v", state := TaskVerifying },
          { (default : Task) with id := "w", state := TaskPassed, wait := WaitVerifying }] },
        effects := [], «at» := 0 }
    let later := returnLacking (joinCarried (releaseHeldRetro (endOverRuns out none)))
    (bad.s.tasks.getD 1 default).wait = WaitVerifying ∧
      settleWith (patchedSettle bad out) bad.s bad.«at» = (later.s, later.effects) := by
  intro bad later
  have hv : aTaskVerifies bad.s.tasks = true := by simp [bad, aTaskVerifies]
  have hr : releaseVerifying bad = bad := by rw [releaseVerifying_eq, if_pos hv]
  exact ⟨rfl, settleWith_patchedSettle_at bad out rfl hr⟩

instance (T : Task) (m : List Effect) : Decidable (AsksJoin T m) := by
  unfold AsksJoin
  infer_instance

instance (s x : State) (T : Task) (m : List Effect) : Decidable (EndsStep s x T m) := by
  unfold EndsStep
  infer_instance

instance (s x : State) (t : Task) : Decidable (WorkRejected s x t) := by unfold WorkRejected; infer_instance

/-- The parts of `RejoinsWaiting` that do not read the settle's stepping: its rejection read without R7's `MergedRow`,
and its failure or unreported row without R7's `MayRejoin`. -/
def WaitingParts (s : State) (t : Task) : Prop :=
  implements t = false ∧ WaitsSettled s t ∧
    (joinedCurrent s.tasks t = false ∨
      ((stepRow s t).verdict = VerdictFail ∨ (stepRow s t).decision.state = DecisionChangesRequested) ∨
      WorkUnreported s t)

/-- A step at reviewing off main whose row holds no mark of a failure recorded as defects (`mainFailureRecorded`)
and no approval that lets it on: `ReviewLets` fails on every stepping, as `MergedRow` reads the row's mark first. -/
def ReviewRefuses (s : State) (t : Task) : Prop :=
  (stepAt t t.«at»).1.phase = Reviewing ∧ onMain t = false ∧ (stepRow s t).mainFailureRecorded = false ∧
    ¬ ((stepRow s t).decision.state = DecisionApproved ∧ (stepRow s t).decision.head = t.pullHead ∧
      ((stepRow s t).decision.person = true → (stepRow s t).commit ≠ "" ∨ (stepRow s t).record ≠ ""))

/-- A task the settle's rule neither rejoins nor moves on, read without the settle's stepping: neither rejoin that
reads no stepping (`RejoinsIdle`, `RejoinsUnjoined`), nor the waiting rejoin's stepping-free parts, and its wait is
not settled or its review refuses it. -/
def LeftByRule (s : State) (t : Task) : Prop :=
  ¬ RejoinsIdle s t ∧ ¬ RejoinsUnjoined s t ∧ ¬ WaitingParts s t ∧ (¬ WaitsSettled s t ∨ ReviewRefuses s t)

instance (s : State) (t : Task) : Decidable (WaitingParts s t) := by unfold WaitingParts; infer_instance
instance (s : State) (t : Task) : Decidable (ReviewRefuses s t) := by unfold ReviewRefuses; infer_instance
instance (s : State) (t : Task) : Decidable (LeftByRule s t) := by unfold LeftByRule; infer_instance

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
    ¬ Rejoins s x t ∧ ¬ SettleAttest.MovesOn s x t := by
  obtain ⟨hi, hu, hw, hm⟩ := h
  refine ⟨?_, ?_⟩
  · rintro (c | ⟨a, b, c⟩ | c)
    · exact hi c
    · exact hw ⟨a, b, c.imp_right fun ⟨_, r⟩ => r.imp_left fun w => w.1⟩
    · exact hu c
  · rintro ⟨w, -, l⟩
    rcases hm with hm | ⟨p, o, f, n⟩
    · exact hm w
    · exact n (l p o (not_mergedRow f))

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
                  (f.kind = EffectJoin ∧ f.join.task = (st.s.tasks.getD j default).id))) ∨
       (holdable (st.s.tasks.getD j default) = true ∧
        A.s.tasks.getD j default = { st.s.tasks.getD j default with wait := WaitVerifying })))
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

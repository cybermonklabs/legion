import Cores.Workflow.ProgressJoinedHeadWalk

/-!
# The core events keep `JoinedHeadKept` (INFRA-6532)

The statement-level reading of `ProgressJoinedHeadWalk.lean`'s walk: each core event's output, read against its input
(`TaskOut`, `JHOut`), keeps `Progress.JoinedHead.JoinedHeadKept` (`step_joinedHeadKept`), and so does each engine write of
the review handler (`jhOut_reviewHandler`, `jhOut_roundSettle`).
-/

namespace Workflow

set_option linter.unusedSimpArgs false

open DoneOnly
open JHWalk
open Progress.JoinedHead (Reads)

/-! ### The events -/

namespace JHWalk

/-- `T`, at index `i` of a state an event reaches from `s`: `s`'s task there in shape; where the field reads it, out
of `Unjoined` (read in `s`) only with a joined head, and with no joined head only where `s`'s task had none, with `s`'s
task's joined inputs, no run of `s` of its id at or before its place, and done only where `s`'s task was. -/
def TaskOut (s : State) (i : Nat) (T : Task) : Prop :=
  shape T = shape (s.tasks.getD i default) ∧
    (Reads s.attests (s.tasks.getD i default) →
      (¬ Unjoined s T → T.joinedHead ≠ "") ∧
        (T.joinedHead = "" → (s.tasks.getD i default).joinedHead = "" ∧
          T.joinedInputs = (s.tasks.getD i default).joinedInputs ∧
          (∀ r ∈ s.runs, r.task = (s.tasks.getD i default).id → r.place ≤ T.«at» → False) ∧
          (isDone T = true → isDone (s.tasks.getD i default) = true)))

/-- What the statement reads of a step's output from its input `s`: the task count, each task as `TaskOut` says, and
each run a run of `s` in its task and place, or of a task with a joined head where the field reads it. -/
def JHOut (s : State) (out : State × List Effect) : Prop :=
  out.1.tasks.length = s.tasks.length ∧ (∀ i, TaskOut s i (out.1.tasks.getD i default)) ∧
    ∀ r ∈ out.1.runs, (∃ r0 ∈ s.runs, r0.task = r.task ∧ r0.place = r.place) ∨
      ∀ u ∈ out.1.tasks, u.id = r.task → Reads s.attests u → u.joinedHead ≠ ""

/-- A stepping the walk anchors at, reached from `s`: `s`'s plan, runs and task count, each task as `TaskOut` says. -/
def AnchorOut (s : State) (b : Stepping) : Prop :=
  b.s.attests = s.attests ∧ b.s.runs = s.runs ∧ b.s.tasks.length = s.tasks.length ∧
    ∀ i, TaskOut s i (b.s.tasks.getD i default)

/-- Index-wise shapes of two lists of a length make one list of shapes. -/
theorem shapes_of_index {L L' : List Task} (hlen : L'.length = L.length)
    (h : ∀ i, shape (L'.getD i default) = shape (L.getD i default)) : L'.map shape = L.map shape := by
  refine List.ext_getElem (by simp [hlen]) fun i h1 h2 => ?_
  have := h i
  simp only [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem (by simpa using h1),
    List.getElem?_eq_getElem (by simpa using h2), Option.getD_some] at this
  simpa using this

/-- `Unjoined` in states of one plan whose tasks have the same shapes: the attested inputs read the plan's attests and
the tasks' shapes alone (`DoneOnly.attestedInputs_shape`). -/
theorem unjoined_transfer {s s' : State} (ha : s'.attests = s.attests) (hsh : s'.tasks.map shape = s.tasks.map shape)
    {T : Task} (h : Unjoined s T) : Unjoined s' T := by
  rcases h with h | ⟨h1, h2, h3, h4⟩ | h
  · exact Or.inl h
  · refine Or.inr (Or.inl ⟨h1, h2, h3, ?_⟩)
    rw [attestedInputs_shape ha hsh rfl]
    exact h4
  · exact Or.inr (Or.inr h)

/-- A task out of `Unjoined` has a joined head where the field reads it, in a reference that keeps the field. -/
theorem hasHead_of_starts {a : Stepping} (hS : StartsJH a) {i : Nat} (h : ¬ Unjoined a.s (a.s.tasks.getD i default)) :
    HasHead a.s i :=
  fun hr => ((hS i).1 hr).resolve_right h

/-- The input anchors its own walk. -/
theorem anchor_refl {s : State} {E : List Effect} {t : Core.Time} (hS : StartsJH { s, effects := E, «at» := t }) :
    AnchorOut s { s, effects := E, «at» := t } :=
  ⟨rfl, rfl, rfl, fun i => ⟨rfl, fun hr => ⟨fun hnu => ((hS i).1 hr).resolve_right hnu,
    fun hj => ⟨hj, rfl, ((hS i).2 hr).2 hj, id⟩⟩⟩⟩

/-- An anchor keeps the field, so the walk starts there: its tasks keep `JGt` (`TaskOut`); one the field reads with no
joined head has `s`'s joined inputs, none where `s` keeps the field, and no run at or before its place; and its needs
are `s`'s (its shape). -/
theorem AnchorOut.starts {s : State} {b : Stepping} (hb : AnchorOut s b) (hS : StartsJH { s, effects := [], «at» := 0 }) :
    StartsJH b := by
  intro i
  have hT := hb.2.2.2 i
  have hR : Reads b.s.attests (b.s.tasks.getD i default) → Reads s.attests (s.tasks.getD i default) := fun hr => by
    rw [hb.1] at hr
    exact (reads_shape hT.1).1 hr
  have hsh : b.s.tasks.map shape = s.tasks.map shape := shapes_of_index hb.2.2.1 fun j => (hb.2.2.2 j).1
  refine ⟨fun hr => ?_, fun hr => ⟨⟨fun hj => ?_, ?_⟩, fun hj r hr' he hp => ?_⟩⟩
  · by_cases hU : Unjoined s (b.s.tasks.getD i default)
    · exact Or.inr (unjoined_transfer hb.1 hsh hU)
    · exact Or.inl ((hT.2 (hR hr)).1 hU)
  · obtain ⟨hs, hji, -, -⟩ := (hT.2 (hR hr)).2 hj
    rw [hji]
    exact ((hS i).2 (hR hr)).1.1 hs
  · rw [(shape_eq hT.1).2.1]
    exact ((hS i).2 (hR hr)).1.2
  · rw [hb.2.1] at hr'
    exact ((hT.2 (hR hr)).2 hj).2.2.1 r hr' (he.trans (shape_eq hT.1).1) hp

/-- An anchor's task ids are `s`'s. -/
theorem AnchorOut.nodup {s : State} {b : Stepping} (hb : AnchorOut s b) (hN : (s.tasks.map (·.id)).Nodup) :
    (b.s.tasks.map (·.id)).Nodup := by
  have hsh : b.s.tasks.map shape = s.tasks.map shape := shapes_of_index hb.2.2.1 fun j => (hb.2.2.2 j).1
  rw [ids_of_shape hsh]
  exact hN

/-- **The walk from an anchor gives `JHOut`**: each task the walk writes keeps the anchor's joined head and inputs
where the field reads it (`TaskJH`), so it keeps what the anchor's task kept of `s`'s (`TaskOut`); a run the walk adds
is of a task whose head the anchor holds. -/
theorem jhOut_ofR {s : State} {b : Stepping} {out : State × List Effect} (hL : ListJH b out.1.tasks)
    (hRn : RunsJH b out.1.runs) (hb : AnchorOut s b) : JHOut s out := by
  have hsh : s.tasks.map shape = b.s.tasks.map shape := (shapes_of_index hb.2.2.1 fun j => (hb.2.2.2 j).1).symm
  have hTX : ∀ i, TaskOut s i (out.1.tasks.getD i default) := fun i => by
    have hT := hL.2 i
    have hO := hb.2.2.2 i
    refine ⟨hT.1.trans hO.1, fun hr => ?_⟩
    have hrb : Reads b.s.attests (b.s.tasks.getD i default) := by
      rw [hb.1]; exact (reads_shape hO.1).2 hr
    obtain ⟨h1, h2, h3, -⟩ := hT.2 hrb
    refine ⟨fun hnu hj => h1 (fun hU => hnu (unjoined_transfer hb.1.symm hsh hU)) (h2.2 hj), fun hj => ?_⟩
    obtain ⟨hs, hji, hrn, hdn⟩ := (hO.2 hr).2 (h2.2 hj)
    obtain ⟨k1, k3, k4⟩ := h3 (h2.2 hj)
    refine ⟨hs, k1.trans hji, fun r hr' he hp => ?_, fun hd => hdn (k4 hd)⟩
    rw [← hb.2.1] at hr'
    exact k3 r hr' (he.trans (shape_eq hO.1).1.symm) hp
  refine ⟨hL.1.trans hb.2.2.1, hTX, fun r hr => ?_⟩
  rcases hRn r hr with ⟨r0, hr0, he⟩ | hH
  · exact Or.inl ⟨r0, hb.2.1 ▸ hr0, he⟩
  · refine Or.inr fun u hu hid hRu => ?_
    obtain ⟨j, hj, rfl⟩ := List.getElem_of_mem hu
    have hjl : j < b.s.tasks.length := by rw [← hL.1]; exact hj
    have hg : out.1.tasks.getD j default = out.1.tasks[j] := by
      rw [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hj, Option.getD_some]
    have hT := hL.2 j
    rw [hg] at hT
    have hrb : Reads b.s.attests (b.s.tasks.getD j default) := by
      rw [hb.1]; exact (reads_shape hT.1).1 hRu
    intro h0
    exact hH j hjl (by rw [← (shape_eq hT.1).1]; exact hid) hrb ((hT.2 hrb).2.1.2 h0)

theorem jhOut_of {s : State} {b X : Stepping} (h : KeepsJH b X) (hb : AnchorOut s b) (E : List Effect) :
    JHOut s (X.s, E) :=
  jhOut_ofR (out := (X.s, E)) (listJH_of h) h.runs hb

theorem jhOut_refuse {s : State} {b X : Stepping} {status : Int64} {code w : String} (h : KeepsJH b X)
    (hb : AnchorOut s b) : JHOut s (refuse X status code w) :=
  jhOut_of (KeepsJH.emit (f := { (default : Effect) with kind := EffectRefuse, refuse := { status, code, words := w } })
    h) hb _

theorem jhOut_refuseSpent {s : State} {b X : Stepping} {r : Report} {code w : String} (h : KeepsJH b X)
    (hb : AnchorOut s b) : JHOut s (refuseSpent X r code w) :=
  jhOut_refuse (KeepsJH.spend h) hb

/-- An output that keeps the state's tasks and runs. -/
theorem jhOut_same {s : State} {out : State × List Effect} (hS : StartsJH { s, effects := [], «at» := 0 })
    (h : out.1 = s) : JHOut s out := by
  obtain ⟨S, E⟩ := out
  dsimp only at h
  subst h
  exact ⟨rfl, fun i => (anchor_refl hS).2.2.2 i, fun r hr => Or.inl ⟨r, hr, rfl, rfl⟩⟩

/-- An anchor that keeps the tasks, the plan and the runs. -/
theorem anchor_same {s : State} {b : Stepping} (hS : StartsJH { s, effects := [], «at» := 0 })
    (ha : b.s.attests = s.attests) (hr : b.s.runs = s.runs) (ht : b.s.tasks = s.tasks) : AnchorOut s b :=
  ⟨ha, hr, by rw [ht], fun i => by rw [ht]; exact (anchor_refl hS).2.2.2 i⟩

/-- One task written with a joined head and its shape kept, the others, the plan and the runs kept: an anchor. -/
theorem anchor_put {s : State} {b : Stepping} (hS : StartsJH { s, effects := [], «at» := 0 })
    (ha : b.s.attests = s.attests) (hr : b.s.runs = s.runs) {L : List Task} {i : Nat} {T : Task}
    (ht : b.s.tasks = putTask L i T) (hL : L = s.tasks) (hsh : shape T = shape (s.tasks.getD i default))
    (hj : T.joinedHead ≠ "") : AnchorOut s b := by
  subst hL
  refine ⟨ha, hr, by rw [ht, putTask, List.length_set], fun j => ?_⟩
  rw [ht, putTask]
  by_cases hij : i = j
  · subst hij
    by_cases hi : i < s.tasks.length
    · rw [List.getD_eq_getElem?_getD, List.getElem?_set_self hi, Option.getD_some]
      exact ⟨hsh, fun _ => ⟨fun _ => hj, fun h => absurd h hj⟩⟩
    · rw [List.set_eq_of_length_le (by omega)]
      exact (anchor_refl hS).2.2.2 i
  · rw [List.getD_eq_getElem?_getD, List.getElem?_set_ne hij, ← List.getD_eq_getElem?_getD]
    exact (anchor_refl hS).2.2.2 j

/-- A report's evidence kept, and its task's joins read where the report read a head (`joinedOf`), the head the
report's commit (`hrc`: the read names the commit, `ReadsCommit`), so not empty: an anchor. -/
theorem anchor_keepAttestations {s : State} {x : Stepping} {ti : Nat} {r : Report} {kept : List Attestation}
    (hS : StartsJH { s, effects := [], «at» := 0 }) (ha : x.s.attests = s.attests) (hr : x.s.runs = s.runs)
    (ht : x.s.tasks = s.tasks) (hrc : r.read.head = "" ∨ r.read.head = r.commit) :
    AnchorOut s (keepAttestations x ti r kept) := by
  obtain ⟨k1, k2, -⟩ := keepEvidence_only x kept
  obtain ⟨-, -, k3⟩ := Progress.Heads.keepEvidence_facts x kept
  rw [keepAttestations_eq]
  split
  · exact anchor_same hS (k3.trans ha) (k2.trans hr) (k1.trans ht)
  · rename_i hne
    have hc : r.commit ≠ "" := by
      rcases hrc with h0 | h0
      · exact absurd (by rw [h0]; rfl) hne
      · rw [← h0]; intro h1; exact hne (by rw [h1]; rfl)
    obtain ⟨hsh, -⟩ := joinedOf_ok ((keepEvidence x kept).s.tasks.getD ti default) r
    obtain ⟨hj, -⟩ := joinedOf_fields ((keepEvidence x kept).s.tasks.getD ti default) r
    have hsh' : shape (joinedOf ((keepEvidence x kept).s.tasks.getD ti default) r) = shape (s.tasks.getD ti default) := by
      rw [hsh, k1, ht]
    exact anchor_put hS (k3.trans ha) (k2.trans hr) rfl (k1.trans ht) hsh' (hj ▸ hc)

/-- **Rule 17's taking anchors the report's walk** (`takenSt`): the key spent, the row written, the owed task closed,
and where the report is current on a plan that attests, its evidence kept and its commit written as its task's
joined head. -/
theorem anchor_takenSt {s : State} {t : Core.Time} {r : Report} (hS : StartsJH { s, effects := [], «at» := 0 })
    (hrc : r.read.head = "" ∨ r.read.head = r.commit) : AnchorOut s (Workflow.takenSt s t r) := by
  unfold Workflow.takenSt
  simp only [Id.run_pure, Id.run_bind]
  split
  · exact anchor_keepAttestations hS (by rw [closeOwed_eq]; rfl) (by rw [closeOwed_eq]; rfl)
      (by rw [closeOwed_eq]; rfl) hrc
  · exact anchor_same hS (by rw [closeOwed_eq]; rfl) (by rw [closeOwed_eq]; rfl) (by rw [closeOwed_eq]; rfl)

/-- An anchor keeps the joined head of a task whose head `s` holds where the field reads it. -/
theorem AnchorOut.hasHead {s : State} {b : Stepping} (hb : AnchorOut s b) {i : Nat} (hH : HasHead s i) :
    HasHead b.s i := fun hr hj => by
  have hO := hb.2.2.2 i
  have hrs : Reads s.attests (s.tasks.getD i default) := by
    rw [hb.1] at hr; exact (reads_shape hO.1).1 hr
  exact hH hrs ((hO.2 hrs).2 hj).1

/-- The invariant's `DoneNoRun` at each index: past the tasks the default task stands, which the field does not read. -/
theorem doneNoRunI_of {a : State} (hD : Progress.JoinedHead.DoneNoRun a) : DoneNoRunI a := by
  intro i hr hj hd
  by_cases hi : i < a.tasks.length
  · have hm : a.tasks.getD i default ∈ a.tasks := by
      rw [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hi, Option.getD_some]
      exact List.getElem_mem hi
    exact hD _ hm hr hj hd
  · rw [getD_default_of_le (by omega)] at hr
    obtain ⟨-, -, ⟨p, hp⟩, -⟩ := hr
    rw [isStepPlace_default] at hp
    exact absurd hp (by decide)

/-- An anchor keeps `DoneNoRunI`: a task it reads with no joined head had none in `s`, done there where it is done, and
the anchor's runs are `s`'s. -/
theorem doneNoRun_anchor {s : State} {b : Stepping} (hb : AnchorOut s b) (hD : DoneNoRunI s) : DoneNoRunI b.s := by
  intro i hr hj hd r hr' he
  have hT := hb.2.2.2 i
  have hrs : Reads s.attests (s.tasks.getD i default) := by rw [hb.1] at hr; exact (reads_shape hT.1).1 hr
  obtain ⟨hs, -, -, hdn⟩ := (hT.2 hrs).2 hj
  rw [hb.2.1] at hr'
  exact hD i hrs hs (hdn hd) r hr' (he.trans (shape_eq hT.1).1)

/-- Rule 17's taking keeps the issue's place in or out of the workflow: the report keeps it (`report_owKept`), it is the
settle of the taking's stepping (`report_afterTaken`), and the settle keeps it (`Ow.settleAttestations`). -/
theorem afterTaken_ow {s : State} {t : Core.Time} {r : Report} (h : Taken s r) :
    (Workflow.afterTaken s t r).s.outOfWorkflow = s.outOfWorkflow := by
  have h1 := report_owKept s t r
  rw [report_afterTaken h] at h1
  have h2 : Ow (Workflow.afterTaken s t r).s.outOfWorkflow (settleAttestations (Workflow.afterTaken s t r)) :=
    Ow.settleAttestations (O := (Workflow.afterTaken s t r).s.outOfWorkflow) rfl
  exact h2.symm.trans h1

/-- A report, from a state that keeps `JoinedHeadKept`, under the report's contracts (`ReportOK`) and its read naming
its commit (`ReadsCommit`): a refusal writes no task, and a taken report's stepping keeps the walk
(`keepsJH_afterTaken`) that the settle of the attestations keeps. -/
theorem jhOut_report (s : State) (t : Core.Time) (r : Report) (hN : (s.tasks.map (·.id)).Nodup)
    (hK : Progress.JoinedHead.JoinedHeadKept s) (hR : SelfCovStep.ReportOK s r)
    (hrc : r.read.head = "" ∨ r.read.head = r.commit) : JHOut s (report s t r) := by
  have hRS : Progress.JoinedHead.RerunSafe s := hK.2.2.2.2.2.2
  have hS : ∀ t, StartsJH { s, effects := [], «at» := t } := fun t => startsJH_of_kept hK [] t
  have hk : KeepsJH { s, effects := [], «at» := t } { s, effects := [], «at» := t } := KeepsJH.refl _ hN (hS t)
  have hA : AnchorOut s { s, effects := [], «at» := t } := anchor_refl (hS t)
  have hS0 := hS 0
  rcases report_cases s r with h | h | h | h | h | h | h | h | h | h | ⟨hJ, hRL⟩ | h
  · rw [report_invalidReturnTo h]
    exact jhOut_refuse hk hA
  · rw [report_appliedSame h]
    exact jhOut_same hS0 rfl
  · rw [report_changedRetry h]
    exact jhOut_refuse hk hA
  · rw [report_writeFailed h]
    exact jhOut_refuse hk hA
  · rw [report_noRun h]
    rcases servesNoRun_shape (s := s) (t := t) (T := s.tasks.getD (taskIndex s.tasks r.task).1 default) (r := r)
      with h1 | ⟨code, w, h1⟩
    · rw [h1]
      exact jhOut_same hS0 rfl
    · rw [h1]
      exact jhOut_refuse hk hA
  · obtain ⟨w, hw⟩ := report_stale (t := t) h
    rw [hw]
    exact jhOut_refuseSpent hk hA
  · obtain ⟨code, w, hw⟩ := report_noTask (t := t) h
    rw [hw]
    exact jhOut_refuseSpent hk hA
  · obtain ⟨w, hw⟩ := report_author (t := t) h
    rw [hw]
    exact jhOut_refuse hk hA
  · obtain ⟨code, w, hw⟩ := report_ahead (t := t) h
    rw [hw]
    exact jhOut_refuse hk hA
  · obtain ⟨w, hw⟩ := report_behind (t := t) h
    rw [hw]
    exact jhOut_refuse (kj_ite (kj_ite (KeepsJH.emit hk) (KeepsJH.owe hk)) hk) hA
  · rcases report_later (t := t) hJ hRL with ⟨code, w, hw⟩ | ⟨status, code, w, hw⟩
    · rw [hw]
      exact jhOut_refuseSpent hk hA
    · rw [hw]
      exact jhOut_refuse hk hA
  · have hb := anchor_takenSt (t := t) (r := r) hS0 hrc
    rw [report_afterTaken h]
    have hB : (Workflow.afterTaken s t r).s.outOfWorkflow = true ∨
        Progress.Heads.EndedState (Workflow.afterTaken s t r).s ∨ DoneNoRunI (Workflow.takenSt s t r).s := by
      rcases hRS with ho | hE | hD
      · exact Or.inl ((afterTaken_ow h).trans ho)
      · obtain ⟨hv, ho⟩ := Progress.Heads.afterTaken_ended hE t r
        exact Or.inr (Or.inl (Progress.Heads.ended_of_view hE hv ho))
      · exact Or.inr (Or.inr (doneNoRun_anchor hb (doneNoRunI_of hD)))
    exact jhOut_of (KeepsJH.settleAttestations (keepsJH_afterTaken hK h hR (hb.nodup hN) (hb.starts hS0) hb.2.2.1
      hb.hasHead) hB) hb _

/-- A step at an implementing phase that `stepAt` answers is a step of the line: a place past the line answers the
default step, whose phase is none. -/
theorem implementing_mem {t : Task} {p : Int64} (h : (stepAt t p).1.phase = Implementing) : (stepAt t p).1 ∈ t.line := by
  unfold stepAt at h ⊢
  split at h
  · exact absurd h (by decide)
  · rename_i hc
    rw [ite_eq_right hc]
    dsimp only at h ⊢
    generalize (p - 1).toNatClampNeg = k at h ⊢
    by_cases hk : k < t.line.length
    · rw [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hk, Option.getD_some]
      exact List.getElem_mem hk
    · rw [List.getD_eq_getElem?_getD, List.getElem?_eq_none (by omega), Option.getD_none] at h
      exact absurd h (by decide)

/-- A task standing at an implementing step implements, under the plan contract (`ImplementingImplements`), so the
field reads it not: its joined head is held vacuously. -/
theorem hasHead_of_implementing {s : State} {ti : Nat} (hI : ∀ u ∈ s.tasks, Progress.ImplementingImplements u)
    (h : standing (s.tasks.getD ti default) = Implementing) : HasHead s ti := by
  intro hr _
  have hst : (stepAt (s.tasks.getD ti default) (s.tasks.getD ti default).«at»).1.phase = Implementing := by
    unfold standing at h
    split at h
    · dsimp only at h
      split at h
      · exact h
      · exact absurd h (by decide)
    · split at h
      · exact absurd h (by decide)
      · split at h
        · exact absurd h (by decide)
        · split at h
          · exact absurd h (by decide)
          · exact absurd h (by decide)
  by_cases hti : ti < s.tasks.length
  · have hm : s.tasks.getD ti default ∈ s.tasks := by
      rw [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hti, Option.getD_some]
      exact List.getElem_mem hti
    have himp : implements (s.tasks.getD ti default) = true :=
      List.any_eq_true.mpr ⟨_, implementing_mem hst, hI _ hm _ (implementing_mem hst) hst⟩
    rw [hr.2.1] at himp
    exact absurd himp (by decide)
  · rw [getD_default_of_le (by omega)] at hst
    exact absurd hst (by decide)

/-- The core's pull-request event moves the implementation of a task that stands at an implementing step. -/
theorem hasHead_of_cond {s : State} {ti : Nat} {found : Bool} (hI : ∀ u ∈ s.tasks, Progress.ImplementingImplements u)
    (hc : ¬(!found || standing (s.tasks.getD ti default) != Implementing) = true) : HasHead s ti :=
  hasHead_of_implementing hI (by
    simp only [Bool.or_eq_true, Bool.not_eq_true', bne_iff_ne, ne_eq, not_or, Classical.not_not] at hc
    exact hc.2)

/-- A task found where a guard refuses its absence stands at an index of the list. -/
theorem lt_of_found_cond {l : List Task} {id : String} {X : Bool} (hc : ¬(!(taskIndex l id).2 || X) = true) :
    (taskIndex l id).1 < l.length := by
  have h : (taskIndex l id).2 = true := by
    cases h' : (taskIndex l id).2
    · rw [h'] at hc; exact absurd (by simp) hc
    · rfl
  exact (taskIndex_found_proof h).1

/-- A task found where the guard of the merge branch holds stands at an index of the list. -/
theorem lt_of_found_and {l : List Task} {id : String} {X : Bool} (hc : ((taskIndex l id).2 && X) = true) :
    (taskIndex l id).1 < l.length := by
  simp only [Bool.and_eq_true] at hc
  exact (taskIndex_found_proof hc.1).1

/-- A task that stands at its merge, running and waiting for nothing, stands out of `Unjoined` (its merge step is past
place 0), so its index held a joined head. -/
theorem hasHead_of_merging {a : Stepping} (hS : StartsJH a) {i : Nat} {found : Bool}
    (hc : (found && standing (a.s.tasks.getD i default) == Merging) = true)
    (hst : (a.s.tasks.getD i default).state = TaskRunning) (hw : (a.s.tasks.getD i default).wait = "") :
    HasHead a.s i := by
  simp only [Bool.and_eq_true, beq_iff_eq] at hc
  have hok := (Progress.Heads.standing_ok hc.2 (by decide) (by decide) (by decide) (by decide) (by decide)).1
  refine hasHead_of_starts hS ?_
  rintro (⟨h, -⟩ | ⟨h, -⟩ | ⟨-, -, h0⟩ | h | h)
  · rw [hw] at h; exact absurd h (by decide)
  · rw [hw] at h; exact absurd h (by decide)
  · exact Progress.Heads.ne_zero_of_stepOk hok h0
  · rw [hst] at h; exact absurd h (by decide)
  · rw [hst] at h; exact absurd h (by decide)

set_option maxHeartbeats 4000000 in
theorem jhOut_pullRequestEvent (s : State) (t : Core.Time) (p : PullRequestEvent)
    (hN : (s.tasks.map (·.id)).Nodup) (hS : StartsJH { s, effects := [], «at» := t })
    (hI : ∀ u ∈ s.tasks, Progress.ImplementingImplements u) :
    JHOut s (pullRequestEvent s t p) := by
  have hR : KeepsJHR { s, effects := [], «at» := t } (pullRequestEvent s t p) := by
    ok_unfold [Workflow.pullRequestEvent]
    repeat' kj_step cond
    all_goals first
      | exact hasHead_of_cond hI (by assumption)
      | exact KeepsJH.fresh_at (KeepsJH.refl _ hN hS) (lt_of_found_and (by assumption))
      | exact EnterHead.fresh_at (KeepsJH.refl _ hN hS) (lt_of_found_and (by assumption))
          (hasHead_of_merging hS (by assumption) (by assumption) (by assumption))
      | exact EnterHead.fresh_at (KeepsJH.refl _ hN hS) (lt_of_found_cond (by assumption))
          (hasHead_of_cond hI (by assumption))
  exact jhOut_ofR hR.1 hR.2 (anchor_refl hS)

/-- A valid agent wait's task waits for its agent and has not ended (`invalidAgentWait`). -/
theorem invalidAgentWait_facts {s : State} {w : AgentWaiter} (hv : invalidAgentWait s w = "") :
    (s.tasks.getD (taskIndex s.tasks w.task).1 default).wait = WaitAgent ∧
      (s.tasks.getD (taskIndex s.tasks w.task).1 default).state ≠ TaskDone ∧
      (s.tasks.getD (taskIndex s.tasks w.task).1 default).state ≠ TaskVerifying := by
  unfold invalidAgentWait at hv
  generalize taskIndex s.tasks w.task = p at hv ⊢
  obtain ⟨ti, ok⟩ := p
  dsimp only [Id.run] at hv ⊢
  split at hv
  · exact absurd hv (by decide)
  split at hv
  · exact absurd hv (by decide)
  split at hv
  · exact absurd hv (by decide)
  rename_i hw
  split at hv
  · exact absurd hv (by decide)
  rename_i hst
  simp only [Bool.or_eq_true, bne_iff_ne, ne_eq, not_or, Classical.not_not] at hw
  refine ⟨hw.1, fun hd => hst ?_, fun hd => hst ?_⟩
  · rw [hd]; decide
  · rw [hd]; decide

/-- The task of a valid agent wait stands out of `Unjoined`, so its index held a joined head in the reference. -/
theorem hasHead_of_avail {a y : Stepping} (hy : KeepsJH a y) {w : AgentWaiter} {A B C D : Bool}
    (hc : ¬(A || B || (invalidAgentWait y.s w != "") || C || D) = true) :
    HasHead a.s (taskIndex y.s.tasks w.task).1 := by
  have hv : invalidAgentWait y.s w = "" := by
    simp only [Bool.or_eq_true, bne_iff_ne, ne_eq, not_or, Classical.not_not] at hc
    exact hc.1.1.2
  obtain ⟨hw, hd, hv'⟩ := invalidAgentWait_facts hv
  refine (hy.task _).hasHead ?_
  rintro (⟨h, -⟩ | ⟨h, -⟩ | ⟨-, h, -⟩ | h | h)
  · rw [hw] at h; exact absurd h (by decide)
  · rw [hw] at h; exact absurd h (by decide)
  · rw [hw] at h; exact absurd h (by decide)
  · exact hd h
  · exact hv' h

/-- The task the reference entered at a valid agent wait's index. -/
theorem enterHead_of_avail {a y : Stepping} (hy : KeepsJH a y) {w : AgentWaiter} {A B C D : Bool}
    (hc : ¬(A || B || (invalidAgentWait y.s w != "") || C || D) = true) :
    EnterHead a (y.s.tasks.getD (taskIndex y.s.tasks w.task).1 default) :=
  EnterHead.fresh_id hy (by rw [← hy.index]; exact hasHead_of_avail hy hc)

/-- The task at a valid agent wait's index, its wait ended: its index held a joined head in the reference. -/
theorem avail_taskJH {a y : Stepping} (hy : KeepsJH a y) {w : AgentWaiter} {A B C D : Bool}
    (hc : ¬(A || B || (invalidAgentWait y.s w != "") || C || D) = true) :
    TaskJH a.s (taskIndex y.s.tasks w.task).1
      { y.s.tasks.getD (taskIndex y.s.tasks w.task).1 default with wait := "" } :=
  TaskJH.headed (hy.task _) rfl rfl (hasHead_of_avail hy hc)

/-- The task a later stepping of the walk reads at a valid agent wait's index (the entry after the wait ends, past the
start's hold, `holdsStart`): the wait's task stands at an index of the list, and the reference held its head. -/
theorem enterHead_avail_at {a y z : Stepping} (hy : KeepsJH a y) {w : AgentWaiter} {A B C D : Bool}
    (hc : ¬(A || B || (invalidAgentWait y.s w != "") || C || D) = true) (hz : KeepsJH a z) :
    EnterHead a (z.s.tasks.getD (taskIndex y.s.tasks w.task).1 default) := by
  have hv : invalidAgentWait y.s w = "" := by
    simp only [Bool.or_eq_true, bne_iff_ne, ne_eq, not_or, Classical.not_not] at hc
    exact hc.1.1.2
  have hw := (invalidAgentWait_facts hv).1
  have hlt : (taskIndex y.s.tasks w.task).1 < y.s.tasks.length := by
    refine Classical.byContradiction fun hn => ?_
    rw [getD_default_of_le (by omega)] at hw
    exact absurd hw (by decide)
  refine EnterHead.fresh_at hz ?_ (hasHead_of_avail hy hc)
  rw [hz.2.1, ← hy.2.1]
  exact hlt

set_option maxHeartbeats 4000000 in
theorem jhOut_agentAvailable (s : State) (at_ : Core.Time) (g : Int64) (point : Option WorkPoint)
    (hN : (s.tasks.map (·.id)).Nodup) (hS : StartsJH { s, effects := [], «at» := at_ })
    (hS0 : StartsJH { s, effects := [], «at» := 0 }) : JHOut s (agentAvailable s at_ g point) := by
  unfold agentAvailable
  split
  · exact jhOut_same hS0 rfl
  · simp only [Id.run_bind, id_bind, id_pure, id_run]
    repeat' split
    all_goals first
      | exact jhOut_same hS0 rfl
      | (refine jhOut_of (b := { s, effects := [], «at» := at_ }) ?_ (anchor_refl hS) _
         repeat' kj_step
         all_goals first
           | with_reducible exact hasHead_of_avail (by assumption) (by assumption)
           | with_reducible exact enterHead_of_avail (by assumption) (by assumption)
           | with_reducible exact avail_taskJH (by assumption) (by assumption)
           | with_reducible
               exact EnterJH.headed (EnterJH.fresh (by assumption) (by assumption) _) rfl rfl
                 (enterHead_of_avail (by assumption) (by assumption))
           | (refine enterHead_avail_at (by assumption) (by assumption) ?_
              repeat' kj_step
              all_goals first
                | with_reducible exact enterHead_of_avail (by assumption) (by assumption)
                | with_reducible exact avail_taskJH (by assumption) (by assumption)
                | with_reducible
                    exact EnterJH.headed (EnterJH.fresh (by assumption) (by assumption) _) rfl rfl
                      (enterHead_of_avail (by assumption) (by assumption))))

/-- The task an `AwaitAgent` takes, which waits for nothing or for its agent at a step of its line, keeps the walk with
its wait ended, and has a joined head where the field reads it (it is out of `Unjoined`). -/
theorem awaitTaken {s : State} {E : List Effect} {t : Core.Time} {start : Owe} {ti : Nat} {step : LineStep}
    (hN : (s.tasks.map (·.id)).Nodup) (hS : StartsJH { s, effects := E, «at» := t })
    (hM : Progress.StartMatches s start) (hT : AwaitAgentRepeat.Takes s start ti step) :
    TaskJH s ti { s.tasks.getD ti default with wait := "" } ∧ HasHead s ti := by
  obtain ⟨hti, hst, hat, hrun, -, -, -⟩ := hT
  have hfound := taskIndex_found_proof (show (taskIndex s.tasks start.task).2 = true by rw [hti])
  rw [hti] at hfound
  obtain ⟨hlt, hid⟩ := hfound
  have hmem : s.tasks.getD ti default ∈ s.tasks := by
    rw [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hlt, Option.getD_some]
    exact List.getElem_mem hlt
  obtain ⟨-, hw, hok, -⟩ := hM.2 _ hmem hid hat
  have h0 : (s.tasks.getD ti default).«at» ≠ 0 := by
    intro h0
    rw [hat] at h0
    rw [h0] at hst
    have h1 := congrArg Prod.snd hst
    have hz : (stepAt (s.tasks.getD ti default) 0).2 = false := by simp [stepAt]
    rw [hz] at h1
    simp at h1
  have hnu : ¬ Unjoined s (s.tasks.getD ti default) := by
    rintro (⟨hj, -⟩ | ⟨hj, -⟩ | ⟨-, -, h0'⟩ | hd | hd)
    · rcases hw with hw | hw <;> rw [hw] at hj <;> exact absurd hj (by decide)
    · rcases hw with hw | hw <;> rw [hw] at hj <;> exact absurd hj (by decide)
    · exact h0 h0'
    · rw [hrun] at hd; exact absurd hd (by decide)
    · rw [hrun] at hd; exact absurd hd (by decide)
  have hH : HasHead s ti := hasHead_of_starts (a := { s, effects := E, «at» := t }) hS hnu
  exact ⟨TaskJH.headed ((KeepsJH.refl { s, effects := E, «at» := t } hN hS).task ti) rfl rfl hH, hH⟩

/-- An `AwaitAgent` changes nothing, ends the task's wait (and owes its start at once, `enterReady`), or holds it in
a wait (`waitAgent`): S2's answers (`AwaitAgentRepeat.awaitAgent_cases`), each of a task out of `Unjoined`. -/
theorem jhOut_awaitAgent (s : State) (t : Core.Time) (start : Owe) (hN : (s.tasks.map (·.id)).Nodup)
    (hS : StartsJH { s, effects := [], «at» := t }) (hS0 : StartsJH { s, effects := [], «at» := 0 })
    (hM : Progress.StartMatches s start) : JHOut s (awaitAgent s t start) := by
  have hE : ∀ ti, taskIndex s.tasks start.task = (ti, true) →
      EnterJH { s, effects := [], «at» := t } (s.tasks.getD ti default) := fun ti hti => by
    have h := EnterJH.fresh_ref (E := []) (t := t) hN hS start.task
    rwa [hti] at h
  have hEH : ∀ ti, (s.tasks.map (·.id)).Nodup → ti < s.tasks.length →
      HasHead s ti → EnterHead { s, effects := [], «at» := t } (s.tasks.getD ti default) := fun ti hN' hlt hH => by
    show HasHead s (taskIndex s.tasks (s.tasks.getD ti default).id).1
    rw [Rows.taskIndex_nodup hN' hlt]
    exact hH
  have hlt : ∀ {ti : Nat} {step : LineStep}, AwaitAgentRepeat.Takes s start ti step → ti < s.tasks.length :=
    fun hT => by
      have h := taskIndex_found_proof (show (taskIndex s.tasks start.task).2 = true by rw [hT.1])
      rw [hT.1] at h
      exact h.1
  have hKE : ∀ {ti : Nat} {step : LineStep}, AwaitAgentRepeat.Takes s start ti step → KeepsJH { s, effects := [], «at» := t }
      { s := AwaitAgentRepeat.endWait s ti, effects := [], «at» := t } := fun hT =>
    KeepsJH.put (KeepsJH.refl _ hN hS) rfl rfl (awaitTaken hN hS hM hT).1
  rcases AwaitAgentRepeat.awaitAgent_cases s t start with h | ⟨ti, stp, hT, -, -, h⟩ | ⟨ti, stp, hT, -, -, h⟩ |
      ⟨ti, stp, since, hT, -, h⟩ <;> rw [h]
  · exact jhOut_same hS0 rfl
  · exact jhOut_of (X := { s := AwaitAgentRepeat.endWait s ti, effects := [], «at» := t }) (hKE hT) (anchor_refl hS) []
  · refine jhOut_of (b := { s, effects := [], «at» := t }) ?_ (anchor_refl hS) _
    exact KeepsJH.enterReady (hKE hT)
      (EnterJH.headed (hE ti hT.1) rfl rfl (hEH ti hN (hlt hT) (awaitTaken hN hS hM hT).2))
      (hEH ti hN (hlt hT) (awaitTaken hN hS hM hT).2)
  · refine jhOut_of (b := { s, effects := [], «at» := t }) ?_ (anchor_refl hS) _
    exact KeepsJH.waitAgent (KeepsJH.forgetRunningAgent (KeepsJH.mootOwed (KeepsJH.refl _ hN hS))) (hE ti hT.1)
      (hEH ti hN (hlt hT) (awaitTaken hN hS hM hT).2)

/-- Every step of the copy, from a state with distinct task ids that keeps `JoinedHeadKept`, under the event's contract
(`EventOK`: the start an `AwaitAgent` hands is of a task waiting for nothing or for its agent), a report's (`ReportOK`)
and its read naming its commit (`ReadsCommit`), writes what `JHOut` reads. -/
theorem step_jhOut (s : State) (e : Event) (hN : (s.tasks.map (·.id)).Nodup)
    (hK : Progress.JoinedHead.JoinedHeadKept s)
    (hM : e.kind = EventAwaitAgent → Progress.StartMatches s e.agentStart)
    (hR : e.kind = EventReport → SelfCovStep.ReportOK s e.report)
    (hC : e.kind = EventReport → e.report.read.head = "" ∨ e.report.read.head = e.report.commit) :
    JHOut s (step s e) := by
  have hS : ∀ t, StartsJH { s, effects := [], «at» := t } := fun t => startsJH_of_kept hK [] t
  unfold step
  by_cases h1 : (e.kind == EventReport) = true
  · simp only [h1, ↓reduceIte]
    have hk : e.kind = EventReport := by simpa using h1
    exact jhOut_report _ _ _ hN hK (hR hk) (hC hk)
  by_cases h2 : (e.kind == EventDelivered) = true
  · simp only [h1, h2, Bool.false_eq_true, ↓reduceIte]
    exact jhOut_of (KeepsJH.closeOwed (KeepsJH.refl { s, effects := [], «at» := 0 } hN (hS 0))) (anchor_refl (hS 0)) _
  by_cases h3 : (e.kind == EventPullRequest) = true
  · simp only [h1, h2, h3, Bool.false_eq_true, ↓reduceIte]
    exact jhOut_pullRequestEvent _ _ _ hN (hS _) hK.2.2.2.2.1
  by_cases h4 : (e.kind == EventAgentAvailable) = true
  · simp only [h1, h2, h3, h4, Bool.false_eq_true, ↓reduceIte]
    exact jhOut_agentAvailable _ _ _ _ hN (hS _) (hS 0)
  by_cases h7 : (e.kind == EventAwaitAgent) = true
  · simp only [h1, h2, h3, h4, h7, Bool.false_eq_true, ↓reduceIte]
    exact jhOut_awaitAgent _ _ _ hN (hS _) (hS 0) (hM (by simpa using h7))
  by_cases h8 : (e.kind == EventSettle) = true
  · simp only [h1, h2, h3, h4, h7, h8, Bool.false_eq_true, ↓reduceIte]
    unfold settle
    exact jhOut_of (KeepsJH.returnLacking (KeepsJH.joinCarried (KeepsJH.releaseHeldRetro (KeepsJH.endOverRuns
      (KeepsJH.settleAttestations (KeepsJH.refl { s, effects := [], «at» := e.«at» } hN (hS _))
        (hK.2.2.2.2.2.2.imp id (Or.imp id doneNoRunI_of))))))) (anchor_refl (hS _)) _
  by_cases h9 : (e.kind == EventSettleStart) = true
  · simp only [h1, h2, h3, h4, h7, h8, h9, Bool.false_eq_true, ↓reduceIte]
    unfold settleStart
    exact jhOut_of (KeepsJH.endOverRuns (KeepsJH.refl { s, effects := [], «at» := e.«at» } hN (hS _))) (anchor_refl (hS _)) _
  by_cases h6 : (e.kind == EventWorkPoint && e.point.kind == "start") = true
  · simp only [h1, h2, h3, h4, h7, h8, h9, h6, Bool.false_eq_true, ↓reduceIte]
    exact jhOut_agentAvailable _ _ _ _ hN (hS _) (hS 0)
  · simp only [h1, h2, h3, h4, h7, h8, h9, h6, Bool.false_eq_true, ↓reduceIte]
    exact jhOut_same (hS 0) rfl

/-- An output `JHOut` reads keeps the input's shapes. -/
theorem JHOut.shapes {s : State} {out : State × List Effect} (h : JHOut s out) :
    out.1.tasks.map shape = s.tasks.map shape := by
  obtain ⟨hlen, hT, -⟩ := h
  refine List.ext_getElem (by simpa using hlen) fun i h1 h2 => ?_
  have := (hT i).1
  simp only [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem (by simpa using h1),
    List.getElem?_eq_getElem (by simpa using h2), Option.getD_some] at this
  simpa using this

/-- A task's shape names whether it was carried unmerged. -/
theorem endedUnmerged_shape {u v : Task} (h : shape u = shape v) : u.endedUnmerged = v.endedUnmerged := by
  have h4 : u.id = v.id ∧ u.needs = v.needs ∧ u.line = v.line ∧ u.endedUnmerged = v.endedUnmerged := by
    simpa [shape] using h
  exact h4.2.2.2

/-- `TaskOut` without its reading of done: what `JoinedHeadKept` reads of a task written at index `i` from `s` (the end
of every task, `EngineWrite.endTasks`, ends a task done that `s` had not, and leaves an ended state). -/
def TaskOutW (s : State) (i : Nat) (T : Task) : Prop :=
  shape T = shape (s.tasks.getD i default) ∧
    (Reads s.attests (s.tasks.getD i default) →
      (¬ Unjoined s T → T.joinedHead ≠ "") ∧
        (T.joinedHead = "" → (s.tasks.getD i default).joinedHead = "" ∧
          T.joinedInputs = (s.tasks.getD i default).joinedInputs ∧
          (∀ r ∈ s.runs, r.task = (s.tasks.getD i default).id → r.place ≤ T.«at» → False)))

theorem TaskOut.w {s : State} {i : Nat} {T : Task} (h : TaskOut s i T) : TaskOutW s i T :=
  ⟨h.1, fun hr => ⟨(h.2 hr).1, fun hj => ⟨((h.2 hr).2 hj).1, ((h.2 hr).2 hj).2.1, ((h.2 hr).2 hj).2.2.1⟩⟩⟩

/-- **A state whose tasks `TaskOutW` reads from `s`'s, on `s`'s plan, keeps `JoinedHeadKept`** where the settle's rerun
stays safe (`RerunSafe`, the event's or write's own): each task keeps its shape, so the plan contract and what the field
reads; a task out of `Unjoined` where the field reads it has a joined head; a run at or before a task's place is a run
of `s` there, which the task with no joined head never had at or before its place, or of a task with a head; and a task
with no joined head has the input's joined inputs, none (the input's `InputsJ`). -/
theorem kept_of_parts {s s' : State} (hK : Progress.JoinedHead.JoinedHeadKept s) (ha : s'.attests = s.attests)
    (hlen : s'.tasks.length = s.tasks.length) (hT : ∀ i, TaskOutW s i (s'.tasks.getD i default))
    (hRn : ∀ r ∈ s'.runs, (∃ r0 ∈ s.runs, r0.task = r.task ∧ r0.place = r.place) ∨
      ∀ u ∈ s'.tasks, u.id = r.task → Reads s.attests u → u.joinedHead ≠ "")
    (hRS : Progress.JoinedHead.RerunSafe s') : Progress.JoinedHead.JoinedHeadKept s' := by
  have hat : ∀ u ∈ s'.tasks, ∃ i, i < s.tasks.length ∧ s'.tasks.getD i default = u := fun u hu => by
    obtain ⟨i, hi, rfl⟩ := List.getElem_of_mem hu
    exact ⟨i, lt_of_lt_of_eq hi hlen, by rw [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hi,
      Option.getD_some]⟩
  have hmem : ∀ i, i < s.tasks.length → s.tasks.getD i default ∈ s.tasks := fun i hi => by
    rw [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hi, Option.getD_some]
    exact List.getElem_mem hi
  have hsh : s'.tasks.map shape = s.tasks.map shape := shapes_of_index hlen fun j => (hT j).1
  refine ⟨fun u hu hi => ?_, fun r hr u hu hid hp hRd => ?_, fun u hu hRd => ?_, fun u hu hRd hj => ?_, fun u hu => ?_,
    fun u hu => ?_, hRS⟩
  · obtain ⟨i, hi', rfl⟩ := hat u hu
    have hsh := (hT i).1
    rw [implements_shape hsh] at hi
    rw [(shape_eq hsh).2.1]
    exact hK.1 _ (hmem i hi') hi
  · rw [ha] at hRd
    rcases hRn r hr with ⟨r0, hr0, he, hpl⟩ | hH
    · obtain ⟨i, hi', rfl⟩ := hat u hu
      have hRs := (reads_shape (hT i).1).1 hRd
      intro hj
      refine (((hT i).2 hRs).2 hj).2.2 r0 hr0 ?_ (by rw [hpl]; exact hp)
      rw [he, ← hid, (shape_eq (hT i).1).1]
    · exact hH u hu hid hRd
  · obtain ⟨i, hi', rfl⟩ := hat u hu
    rw [ha] at hRd
    have hRs := (reads_shape (hT i).1).1 hRd
    by_cases hU : Unjoined s (s'.tasks.getD i default)
    · exact Or.inr (unjoined_transfer ha hsh hU)
    · exact Or.inl (((hT i).2 hRs).1 hU)
  · obtain ⟨i, hi', rfl⟩ := hat u hu
    rw [ha] at hRd
    have hRs := (reads_shape (hT i).1).1 hRd
    obtain ⟨hs, hji, -⟩ := ((hT i).2 hRs).2 hj
    rw [hji]
    exact hK.2.2.2.1 _ (hmem i hi') hRs hs
  · obtain ⟨i, hi', rfl⟩ := hat u hu
    unfold Progress.ImplementingImplements
    rw [(shape_eq (hT i).1).2.2]
    exact hK.2.2.2.2.1 _ (hmem i hi')
  · obtain ⟨i, hi', rfl⟩ := hat u hu
    unfold Rows.ImplementsAtSteps
    rw [(shape_eq (hT i).1).2.2]
    exact hK.2.2.2.2.2.1 _ (hmem i hi')

/-- **An output `JHOut` reads, on the input's plan, keeps `JoinedHeadKept`** where the settle's rerun stays safe. -/
theorem JHOut.kept {s : State} {out : State × List Effect} (hO : JHOut s out) (ha : out.1.attests = s.attests)
    (hK : Progress.JoinedHead.JoinedHeadKept s) (hRS : Progress.JoinedHead.RerunSafe out.1) :
    Progress.JoinedHead.JoinedHeadKept out.1 :=
  kept_of_parts hK ha hO.1 (fun i => (hO.2.1 i).w) hO.2.2 hRS

/-- An output `JHOut` reads, on the input's plan, keeps `DoneNoRun`: a done task the field reads with no joined head
had none in the input and was done there, so it had no run there, and the output's runs are the input's in task and
place or of tasks with a joined head. -/
theorem JHOut.doneNoRun {s : State} {out : State × List Effect} (hO : JHOut s out) (ha : out.1.attests = s.attests)
    (hD : Progress.JoinedHead.DoneNoRun s) : Progress.JoinedHead.DoneNoRun out.1 := by
  obtain ⟨hlen, hT, hRn⟩ := hO
  intro u hu hRd hj hd r hr hid
  obtain ⟨i, hi, rfl⟩ := List.getElem_of_mem hu
  have hg : out.1.tasks.getD i default = out.1.tasks[i] := by
    rw [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hi, Option.getD_some]
  have hTi := hT i
  rw [hg] at hTi
  rw [ha] at hRd
  have hRs := (reads_shape hTi.1).1 hRd
  obtain ⟨hs, -, -, hdn⟩ := (hTi.2 hRs).2 hj
  have hil : i < s.tasks.length := by rw [← hlen]; exact hi
  have hm : s.tasks.getD i default ∈ s.tasks := by
    rw [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hil, Option.getD_some]
    exact List.getElem_mem hil
  rcases hRn r hr with ⟨r0, hr0, he, -⟩ | hH
  · exact hD _ hm hRs hs (hdn hd) r0 hr0 (by rw [he, hid, (shape_eq hTi.1).1])
  · exact hH _ hu hid.symm hRd hj

/-- **Every core event keeps `JoinedHeadKept`** and distinct task ids, under the event's contracts: the step's output
is what `JHOut` reads, no event changes the plan (`DoneOnly.step_doneOut`), and the settle's rerun stays safe (out of
the workflow it stays out, `step_outOfWorkflow`; an ended state stays ended, `Heads.step_ended`; else `DoneNoRun`). -/
theorem step_joinedHeadKept (s : State) (e : Event) (hN : (s.tasks.map (·.id)).Nodup)
    (hK : Progress.JoinedHead.JoinedHeadKept s)
    (hM : e.kind = EventAwaitAgent → Progress.StartMatches s e.agentStart)
    (hR : e.kind = EventReport → SelfCovStep.ReportOK s e.report)
    (hC : e.kind = EventReport → e.report.read.head = "" ∨ e.report.read.head = e.report.commit) :
    Progress.JoinedHead.JoinedHeadKept (step s e).1 ∧ ((step s e).1.tasks.map (·.id)).Nodup := by
  have hO := step_jhOut s e hN hK hM hR hC
  have ha : (step s e).1.attests = s.attests := by
    obtain ⟨x, hx, hD⟩ := step_doneOut s e hN
    rw [hx]
    exact hD.1
  have hRS : Progress.JoinedHead.RerunSafe (step s e).1 := by
    rcases hK.2.2.2.2.2.2 with ho | hE | hD
    · exact Or.inl ((step_outOfWorkflow s e).trans ho)
    · obtain ⟨hv, ho⟩ := Progress.Heads.step_ended s e hE hN
      exact Or.inr (Or.inl (Progress.Heads.ended_of_view hE hv ho))
    · exact Or.inr (Or.inr (hO.doneNoRun ha hD))
  exact ⟨hO.kept ha hK hRS, by rw [ids_of_shape hO.shapes]; exact hN⟩

/-- The review handler's gate on the reviewed task of `s`: its joined head held where the field reads it, or it
attests an input and waits (no approval moves it), or it ended (no round). -/
def RevGate (s : State) (task : String) : Prop :=
  HasHead s (taskIndex s.tasks task).1 ∨
    ((s.attests = true ∧ implements (s.tasks.getD (taskIndex s.tasks task).1 default) = false ∧
        attestedInputs s (s.tasks.getD (taskIndex s.tasks task).1 default)
          (s.tasks.getD (taskIndex s.tasks task).1 default).«at» ≠ []) ∧
      (s.tasks.getD (taskIndex s.tasks task).1 default).wait ≠ "") ∨
    (s.tasks.getD (taskIndex s.tasks task).1 default).state = TaskDone ∨
    (s.tasks.getD (taskIndex s.tasks task).1 default).state = TaskVerifying

/-- The gate of a write of the review handler, from a state that keeps `JoinedHeadKept` and the write's contract
`AttestsAnInput`: a task with no joined head that the field reads stands in `Unjoined`; a wait of its, for its join or
its attestation, leaves the gate's second case (it attests an input, by the contract); place 0 attests none; an ended
task is the third. -/
theorem revGate_of_kept {s : State} {task : String} (hK : Progress.JoinedHead.JoinedHeadKept s)
    (hA : Progress.AttestsAnInput s task) : RevGate s task := by
  by_cases hH : HasHead s (taskIndex s.tasks task).1
  · exact Or.inl hH
  · unfold HasHead at hH
    have hr : Reads s.attests (s.tasks.getD (taskIndex s.tasks task).1 default) := Classical.byContradiction fun h =>
      hH fun h' => absurd h' h
    have hj : (s.tasks.getD (taskIndex s.tasks task).1 default).joinedHead = "" :=
      Classical.byContradiction fun h => hH fun _ => h
    have hS := startsJH_of_kept hK [] 0 (taskIndex s.tasks task).1
    have hin : attestedInputs s (s.tasks.getD (taskIndex s.tasks task).1 default)
        (s.tasks.getD (taskIndex s.tasks task).1 default).«at» ≠ [] := hA hr.1 hr.2.1
    rcases hS.1 hr with h | ⟨hw, -⟩ | ⟨hw, -⟩ | hU | hd | hv
    · exact absurd hj h
    · exact Or.inr (Or.inl ⟨⟨hr.1, hr.2.1, hin⟩, by rw [hw]; decide⟩)
    · exact Or.inr (Or.inl ⟨⟨hr.1, hr.2.1, hin⟩, by rw [hw]; decide⟩)
    · exfalso
      apply hin
      have h0 : stepAt (s.tasks.getD (taskIndex s.tasks task).1 default) 0 = (default, false) := by
        unfold stepAt; simp
      unfold attestedInputs
      rw [hU.2.2, h0]
      simp
    · exact Or.inr (Or.inr (Or.inl hd))
    · exact Or.inr (Or.inr (Or.inr hv))

/-- The attested inputs read the plan's attests and the tasks alone. -/
theorem attestedInputs_congr {x s : State} (ht : x.tasks = s.tasks) (ha : x.attests = s.attests) (t : Task)
    (p : Int64) : attestedInputs x t p = attestedInputs s t p := by
  unfold attestedInputs
  rw [ht, ha]

/-- A stepping of `s`'s core: its tasks, plan and runs, and the issue's place in or out of the workflow. -/
def HCoreJ (x : Stepping) (s : State) : Prop :=
  x.s.tasks = s.tasks ∧ x.s.attests = s.attests ∧ x.s.runs = s.runs ∧ x.s.outOfWorkflow = s.outOfWorkflow

theorem HCoreJ.of {x y : Stepping} {s : State} (h : HCoreJ x s) (ht : y.s.tasks = x.s.tasks)
    (ha : y.s.attests = x.s.attests) (hr : y.s.runs = x.s.runs)
    (ho : y.s.outOfWorkflow = x.s.outOfWorkflow := by rfl) : HCoreJ y s :=
  ⟨ht.trans h.1, ha.trans h.2.1, hr.trans h.2.2.1, ho.trans h.2.2.2⟩

/-- A stepping of `s`'s core writes what `JHOut` reads. -/
theorem HCoreJ.out {x : Stepping} {s : State} (hK : Progress.JoinedHead.JoinedHeadKept s) (h : HCoreJ x s) :
    JHOut s (x.s, []) :=
  ⟨by show x.s.tasks.length = _; rw [h.1],
    fun i => by show TaskOut s i (x.s.tasks.getD i default); rw [h.1]; exact (anchor_refl (startsJH_of_kept hK [] 0)).2.2.2 i,
    fun r hr => Or.inl ⟨r, by rw [← h.2.2.1]; exact hr, rfl, rfl⟩⟩

/-- `JoinedHeadKept` on a stepping of `s`'s core. -/
theorem HCoreJ.kept {x : Stepping} {s : State} (hK : Progress.JoinedHead.JoinedHeadKept s) (h : HCoreJ x s) :
    Progress.JoinedHead.JoinedHeadKept x.s := by
  have hO := HCoreJ.out hK h
  refine kept_of_parts hK h.2.1 hO.1 (fun i => (hO.2.1 i).w) hO.2.2 ?_
  rcases hK.2.2.2.2.2.2 with ho | hE | hD
  · exact Or.inl (h.2.2.2.trans ho)
  · refine Or.inr (Or.inl ?_)
    unfold Progress.Heads.EndedState at hE ⊢
    rw [h.1, h.2.2.2]
    exact hE
  · refine Or.inr (Or.inr ?_)
    unfold Progress.JoinedHead.DoneNoRun at hD ⊢
    rw [h.1, h.2.1, h.2.2.1]
    exact hD

/-- `JHOut` from a stepping of `s`'s core is `JHOut` from `s`. -/
theorem HCoreJ.out_of {x : Stepping} {s : State} (h : HCoreJ x s) {out : State × List Effect} (hO : JHOut x.s out) :
    JHOut s out := by
  obtain ⟨hlen, hT, hR⟩ := hO
  have hsh : x.s.tasks.map shape = s.tasks.map shape := by rw [h.1]
  refine ⟨by rw [hlen, h.1], fun i => ?_, fun r hr => ?_⟩
  · obtain ⟨h1, h2⟩ := hT i
    rw [h.1] at h1
    refine ⟨h1, fun hr => ?_⟩
    have hr' : Reads x.s.attests (x.s.tasks.getD i default) := by rw [h.1, h.2.1]; exact hr
    obtain ⟨k1, k2⟩ := h2 hr'
    refine ⟨fun hnu => k1 (fun hU => hnu (unjoined_transfer h.2.1.symm hsh.symm hU)), fun hj => ?_⟩
    obtain ⟨a1, a2, a3, a4⟩ := k2 hj
    rw [h.1] at a1 a2 a4
    rw [h.2.2.1, h.1] at a3
    exact ⟨a1, a2, a3, a4⟩
  · rcases hR r hr with ⟨r0, hr0, he⟩ | hH
    · exact Or.inl ⟨r0, by rw [← h.2.2.1]; exact hr0, he⟩
    · exact Or.inr fun u hu hid hrd => hH u hu hid (by rw [h.2.1]; exact hrd)

/-- Each index of a list of lines shorter than `2 ^ 62` reads such a line (past the list, the default task's empty one). -/
theorem lineB_getD {l : List Task} (hLn : ∀ u ∈ l, u.line.length < 2 ^ 62) (i : Nat) :
    (l.getD i default).line.length < 2 ^ 62 := by
  by_cases hi : i < l.length
  · rw [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hi, Option.getD_some]
    exact hLn _ (List.getElem_mem hi)
  · rw [getD_default_of_le (by omega)]
    show ([] : List LineStep).length < 2 ^ 62
    decide

/-- The settle of a round from a stepping of `s`'s core, at the index of a task the write's contract `AttestsAnInput`
reads, writes what `JHOut` reads (`KeepsJH.engineSettleReview`, the gate by `revGate_of_kept`). -/
theorem settleOut {x st : Stepping} {s : State} {task : String} {ti : Nat} {row : Row} {before : Round}
    {said : String} {answered : Bool} (hK : Progress.JoinedHead.JoinedHeadKept s) (hN : (s.tasks.map (·.id)).Nodup)
    (hLn : ∀ u ∈ s.tasks, u.line.length < 2 ^ 62)
    (hA : Progress.AttestsAnInput s task) (h : HCoreJ x s) (hti : (taskIndex s.tasks task).1 = ti)
    (hst : engineSettleReview x ti row before said answered = some st) : JHOut s (st.s, []) := by
  have hKx := h.kept hK
  have hAx : Progress.AttestsAnInput x.s task := by
    show x.s.attests = true → implements (x.s.tasks.getD (taskIndex x.s.tasks task).1 default) = false →
      attestedInputs x.s (x.s.tasks.getD (taskIndex x.s.tasks task).1 default)
        (x.s.tasks.getD (taskIndex x.s.tasks task).1 default).«at» ≠ []
    rw [attestedInputs_congr h.1 h.2.1, h.1, h.2.1]
    exact hA
  have hG := revGate_of_kept hKx hAx
  have hti' : (taskIndex x.s.tasks task).1 = ti := by rw [h.1]; exact hti
  unfold RevGate at hG
  rw [hti'] at hG
  have hNx : (x.s.tasks.map (·.id)).Nodup := by rw [h.1]; exact hN
  have hSx : StartsJH x := startsJH_of_kept hKx x.effects x.«at»
  have hk := KeepsJH.engineSettleReview (row := row) (before := before) (said := said) (answered := answered)
    (KeepsJH.refl x hNx hSx) (by rw [h.1]; exact lineB_getD hLn ti) hG st hst
  exact h.out_of (jhOut_of hk (anchor_refl hSx) [])

set_option maxHeartbeats 1000000 in
/-- The engine's review handler, from a state that keeps `JoinedHeadKept`, its write's contract `AttestsAnInput`:
each exit is the state it read, a stepping of its core (its writes of rows, linked pull requests and tells), or the
settle of the round from one (the proof follows `Heads.write_reviewHandler`). -/
theorem jhOut_reviewHandler (s : State) (at_ : Core.Time) (v : ReviewFact) (hN : (s.tasks.map (·.id)).Nodup)
    (hLn : ∀ u ∈ s.tasks, u.line.length < 2 ^ 62)
    (hK : Progress.JoinedHead.JoinedHeadKept s) (hA : Progress.AttestsAnInput s v.task) :
    JHOut s (Workflow.reviewHandler s at_ v) := by
  change (fun s' => JHOut s (s', [])) (Workflow.reviewHandler s at_ v).1
  unfold Workflow.reviewHandler
  generalize hx : taskIndex s.tasks v.task = x
  obtain ⟨ti, found⟩ := x
  have hti : (taskIndex s.tasks v.task).1 = ti := by rw [hx]
  generalize hb : ({ s := s, effects := [], «at» := at_ } : Stepping) = b
  have hC : HCoreJ b s := by rw [← hb]; exact ⟨rfl, rfl, rfl, rfl⟩
  dsimp only [Id.run, pure, bind]
  have hC2 : HCoreJ (seeReview b v) s := by
    unfold Workflow.seeReview
    split
    · exact hC.of rfl rfl rfl
    · exact hC
  generalize seeReview b v = b2 at hC2
  generalize s.tasks.getD ti default = t
  generalize rowAt s.rows t.id (rolePlace t Reviewer) Reviewer = row0
  generalize (entryRun s.runs t.id (rolePlace t Reviewer) Reviewer).1 = en
  have hs : (fun s' => JHOut s (s', [])) s := jhOut_same (startsJH_of_kept hK [] 0) rfl
  cases found
  · simp only [Bool.not_false, Bool.true_or, ↓reduceIte]
    exact hs
  · repeat' (first
      | with_reducible refine Progress.Heads.hk_fst_ite (P := fun s' => JHOut s (s', [])) ?_ ?_
      | refine Progress.Heads.hk_settleMatch (P := fun s' => JHOut s (s', [])) hs
          fun st hst => settleOut hK hN hLn hA ?_ hti hst)
    all_goals first
      | with_reducible exact hs
      | with_reducible exact hC.out hK
      | with_reducible exact hC2.out hK
      | with_reducible exact hC
      | with_reducible exact hC2
      | with_reducible exact hC.of rfl rfl rfl
      | with_reducible exact hC2.of rfl rfl rfl
      | with_reducible exact (hC.of rfl rfl rfl).out hK
      | with_reducible exact (hC2.of rfl rfl rfl).out hK

/-- The engine's settle of a task's review round, from a state that keeps `JoinedHeadKept`, its write's contract
`AttestsAnInput`. -/
theorem jhOut_roundSettle (s : State) (at_ : Core.Time) (task : String) (before : Round) (said : String)
    (answered : Bool) (hN : (s.tasks.map (·.id)).Nodup) (hLn : ∀ u ∈ s.tasks, u.line.length < 2 ^ 62)
    (hK : Progress.JoinedHead.JoinedHeadKept s) (hA : Progress.AttestsAnInput s task) :
    JHOut s (Progress.roundSettle s at_ task before said answered) := by
  have hs : JHOut s (s, []) := jhOut_same (startsJH_of_kept hK [] 0) rfl
  unfold Progress.roundSettle
  generalize hx : taskIndex s.tasks task = x
  obtain ⟨ti, found⟩ := x
  have hti : (taskIndex s.tasks task).1 = ti := by rw [hx]
  dsimp only
  split
  · exact hs
  · split
    · rename_i st hst
      exact settleOut hK hN hLn hA ⟨rfl, rfl, rfl, rfl⟩ hti hst
    · exact hs

/-- The handoff cleared at a move keeps the tasks (`clearHandoff`). -/
theorem clearHandoff_tasks (s : State) (i : Nat) : (Progress.clearHandoff s i).tasks = s.tasks := by
  unfold Progress.clearHandoff
  dsimp only
  split
  · rfl
  · split <;> rfl

/-- The engine's move writes the task alone (`moveWrite`). -/
theorem moveWrite_tasks (s : State) (i : Nat) (t : Task) (merger : Bool) :
    (Progress.moveWrite s i t merger).tasks = s.tasks.set i t := by
  unfold Progress.moveWrite
  dsimp only
  split
  · rw [clearHandoff_tasks]
    split <;> rfl
  · split <;> rfl

end JHWalk
end Workflow

/-- info: 'Workflow.JHWalk.step_joinedHeadKept' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.JHWalk.step_joinedHeadKept

import Cores.Workflow.ProgressEntry
import Cores.Workflow.MergeDoneWalk

/-!
# What the attestation functions keep of the invariant within a fact

INFRA-6532. The `Attest.lean` functions a move runs (`queueAttestationRead`, `tellInputHead`, `finishAttested`,
`mergeAttested`, `waitAttestation`, `passAttested`), each with what it keeps of `InvAt` (`ProgressEntry.Keeps`) and
`Grows`.

- The read and the tells only emit effects and write the tells told: they keep every field the invariant reads (`Fr`).
- `finishAttested` makes passed tasks done with no wait: a done task carries all it must, and a passed task has no
  occupant (`Occupants` names only a task that runs).
- `mergeAttested`'s stepping is `finishAttested`, then the read, whatever the gate answers (a task on main passes it
  first, LEGION 2026-12-18 15:49Z; `SettleAttest.mergeAttested_reads`).
- `waitAttestation` withdraws the starts owed at the task's place and role, forgets its occupant and makes it wait for
  its attestation: where it runs at a step, the plan attests and it merges if it implements, it is carried.
- `passAttested` leaves its task waiting for its attestation (held: carried), or waiting for nothing at its place (not
  held: the task's own pair exempt, since an idle task may carry nothing yet).
-/

namespace Workflow.ProgressEntry

open Workflow Progress

set_option linter.unusedSimpArgs false

/-! ## The read and the tells -/

theorem fr_queueAttestationRead (st : Stepping) (s : State) (t : Task) : Fr st (queueAttestationRead st s t) := by
  unfold queueAttestationRead
  dsimp only
  repeat' split
  all_goals first
    | exact Fr.refl _
    | exact fr_emit _ _

theorem fr_tellInputHead (st : Stepping) (input source verdict head : String) :
    Fr st (tellInputHead st input source verdict head) := by
  unfold tellInputHead
  simp only [Id.run_pure, Id.run_bind]
  refine forIn_invariant _ st _ (Fr st) (Fr.refl _) ?_
  rintro id p h
  repeat' split
  all_goals first
    | exact h
    | exact h.trans ((fr_told _ _).trans (fr_emit _ _))

/-! ## A relation the parts of `finishAttested` keep -/

/-- `b` grows from `a`, keeps every invariant `a` keeps (whatever starts are exempt), and keeps the plan's attesting. -/
def AttestKR (a b : Stepping) : Prop := Grows a b ∧ (∀ P, Keeps P a → Keeps P b) ∧ b.s.attests = a.s.attests

theorem AttestKR.refl (a : Stepping) : AttestKR a a := ⟨Grows.refl a, fun _ h => h, rfl⟩

theorem AttestKR.trans {a b c : Stepping} (h1 : AttestKR a b) (h2 : AttestKR b c) : AttestKR a c :=
  ⟨h1.1.trans h2.1, fun P h => h2.2.1 P (h1.2.1 P h), h2.2.2.trans h1.2.2⟩

theorem Fr.attestKR {a b : Stepping} (h : Fr a b) : AttestKR a b := ⟨h.2, fun _ hk => hk.fr h, h.1.attests⟩

/-- A done task that waits for nothing carries all `Carried` asks. -/
theorem carried_doneTask (s : State) (u : Task) (hs : u.state = TaskDone) (hw : u.wait = "") : Carried s u := by
  refine ⟨Or.inr (Or.inr (Or.inr hs)), Or.inl hw, fun h => ?_, fun h => ?_, fun h => ?_, fun h => ?_,
    fun h => ?_, fun h => ?_, fun h => ?_, fun _ h => ?_⟩
  · exact absurd (hs.symm.trans h) (by decide)
  · rcases h with h | h | h
    · exact absurd (hs.symm.trans h) (by decide)
    · exact absurd (hw.symm.trans h) (by decide)
    · exact absurd (hw.symm.trans h) (by decide)
  · exact absurd (hs.symm.trans h) (by decide)
  · rcases h with h | ⟨h, -⟩
    · exact absurd (hw.symm.trans h) (by decide)
    · exact absurd (hs.symm.trans h) (by decide)
  · exact absurd (hs.symm.trans h.1) (by decide)
  · exact absurd (hs.symm.trans h.1) (by decide)
  · exact absurd (hs.symm.trans h) (by decide)
  · exact absurd (hs.symm.trans h.1.1) (by decide)

/-- `finishAttested`'s write: the passed task at `i` made done, waiting for nothing. -/
theorem doneTask_keeps {P : List (String × Int64)} {st : Stepping} (h : Keeps P st) {i : Nat}
    (hi : i < st.s.tasks.length) (hp : (st.s.tasks.getD i default).state = TaskPassed) :
    Keeps P
      { st with
        s.tasks := putTask st.s.tasks i { st.s.tasks.getD i default with state := TaskDone, wait := "" } } := by
  have hTm : st.s.tasks.getD i default ∈ st.s.tasks := getD_mem hi
  refine putTask_keeps h hi _ rfl rfl rfl ?_ ?_ ?_ (fun x hx _ => hx) (Or.inr fun _ => carried_doneTask _ _ rfl rfl)
    (hE := fun hI => Or.inr fun h => absurd ((invAt_iff.mp hI).1.contract.passed_reruns_nil hTm hp) h)
  · intro hI
    exact ⟨by dsimp only; decide, by dsimp only; decide, by dsimp only; decide,
      ((invAt_iff.mp hI).1.noHolds.2.2.2.2.1 _ hTm).2.2.2⟩
  · intro hs
    exact absurd hs (by dsimp only; decide)
  · intro hI o ho hid
    exfalso
    have hc := (invAt_iff.mp hI).1
    obtain ⟨t, htm, htid, hti⟩ := hc.occupants.2 o ho
    have he : t = st.s.tasks.getD i default := C5Frames.eq_of_ids_nodup hc.contract.nodup htm hTm (htid.trans hid)
    rw [he] at hti
    rcases hti with hti | hti
    · exact absurd (hp.symm.trans hti.1.1) (by decide)
    · exact absurd (hp.symm.trans hti.1) (by decide)

theorem attestKR_doneTask (st : Stepping) {i : Nat} (hi : i < st.s.tasks.length)
    (hp : (st.s.tasks.getD i default).state = TaskPassed) :
    AttestKR st
      { st with
        s.tasks := putTask st.s.tasks i { st.s.tasks.getD i default with state := TaskDone, wait := "" } } :=
  ⟨grows_putTask _ _ _, fun _ h => doneTask_keeps h hi hp, rfl⟩

/-! ## `finishAttested` -/

theorem start_of_fr {st X : Stepping} (h : Fr st X) :
    (X, 0).2 = 0 ∧ AttestKR st (X, 0).1 ∧ (X, 0).1.s.tasks.length = st.s.tasks.length ∧
      ∀ k, 0 ≤ k → (((X, 0).1.s.tasks.getD k default).state = (st.s.tasks.getD k default).state) :=
  ⟨rfl, h.attestKR, length_of_view h.1.tasks, fun k _ => (view_eq (view_getD h.1.tasks k)).2.2.2.2.1⟩

theorem attestKR_finishPass (st : Stepping) : AttestKR st (finishPass st) := by
  unfold finishPass
  refine (SettleFrame.forIn_pos (P := fun n (p : Stepping × Nat) => p.2 = n ∧ AttestKR st p.1 ∧
      p.1.s.tasks.length = st.s.tasks.length ∧
      ∀ k, n ≤ k → (p.1.s.tasks.getD k default).state = (st.s.tasks.getD k default).state) _ _ _ ?_ ?_).2.1
  · refine start_of_fr ?_
    refine forIn_invariant _ st _ (Fr st) (Fr.refl _) ?_
    intro _ x hx
    dsimp only
    split
    · exact hx
    · refine forIn_invariant _ x _ (Fr st) hx ?_
      intro _ y hy
      split
      · exact hy.trans (fr_tellInputHead _ _ _ _ _)
      · exact hy
  · rintro n hn ⟨x, i⟩ ⟨hi, hK, hlen, hpos⟩
    dsimp only at hi hK hlen hpos ⊢
    subst hi
    split
    · exact ⟨_, rfl, rfl, hK, hlen, fun k hk => hpos k (by omega)⟩
    · rename_i hp
      have hp' : (st.s.tasks.getD i default).state = TaskPassed := by simpa using hp
      have hq := fr_queueAttestationRead x st.s (st.s.tasks.getD i default)
      have hql : (queueAttestationRead x st.s (st.s.tasks.getD i default)).s.tasks.length = st.s.tasks.length := by
        rw [length_of_view hq.1.tasks, hlen]
      have hqs : ∀ k, ((queueAttestationRead x st.s (st.s.tasks.getD i default)).s.tasks.getD k default).state =
          (x.s.tasks.getD k default).state := fun k => (view_eq (view_getD hq.1.tasks k)).2.2.2.2.1
      split
      · exact ⟨_, rfl, rfl, hK.trans hq.attestKR, hql, fun k hk => by rw [hqs]; exact hpos k (by omega)⟩
      · refine ⟨_, rfl, rfl, hK.trans (hq.attestKR.trans (attestKR_doneTask _ (by rw [hql]; exact hn)
          (by rw [hqs, hpos i (Nat.le_refl i)]; exact hp'))), ?_, ?_⟩
        · show (putTask _ i _).length = _
          rw [putTask, List.length_set, hql]
        · intro k hk
          show ((putTask _ i _).getD k default).state = _
          rw [putTask, SettleFrame.getD_set_ne (by omega), hqs]
          exact hpos k (by omega)

theorem attestKR_finishRounds : ∀ (fuel : Nat) (st : Stepping), AttestKR st (finishRounds fuel st)
  | 0, st => AttestKR.refl st
  | fuel + 1, st => by
    unfold finishRounds
    dsimp only
    split
    · exact attestKR_finishPass st
    · exact (attestKR_finishPass st).trans (attestKR_finishRounds fuel _)

theorem attestKR_finishAttested (st : Stepping) : AttestKR st (finishAttested st) := attestKR_finishRounds _ st

theorem grows_finishAttested (st : Stepping) : Grows st (finishAttested st) := (attestKR_finishAttested st).1

/-- `finishAttested` keeps the invariant: a passed task becomes done with wait `""` (a passed task has no occupant by
`Occupants`); every other field the invariant reads but the tasks is kept. -/
theorem finishAttested_keeps {P : List (String × Int64)} {st : Stepping} (h : Keeps P st) :
    Keeps P (finishAttested st) := (attestKR_finishAttested st).2.1 P h

/-! ## `mergeAttested` -/

/-- `mergeAttested`'s stepping is `finishAttested`'s, then, where the task is not on main, the read of the task's head,
whatever the gate answers: `SettleAttest.mergeAttested_reads`. -/
theorem mergeAttested_snd (st : Stepping) (ti : Nat) :
    (mergeAttested st ti).2 =
      if onMain ((finishAttested st).s.tasks.getD ti default) = true then finishAttested st
      else queueAttestationRead (finishAttested st) (finishAttested st).s
        ((finishAttested st).s.tasks.getD ti default) :=
  SettleAttest.mergeAttested_reads st ti

theorem attestKR_mergeAttested (st : Stepping) (ti : Nat) : AttestKR st (mergeAttested st ti).2 := by
  rw [mergeAttested_snd]
  split
  · exact attestKR_finishAttested st
  · exact (attestKR_finishAttested st).trans (fr_queueAttestationRead _ _ _).attestKR

theorem grows_mergeAttested (st : Stepping) (ti : Nat) : Grows st (mergeAttested st ti).2 :=
  (attestKR_mergeAttested st ti).1

theorem mergeAttested_keeps {P : List (String × Int64)} {st : Stepping} (h : Keeps P st) (ti : Nat) :
    Keeps P (mergeAttested st ti).2 := (attestKR_mergeAttested st ti).2.1 P h

theorem mergeAttested_task (st : Stepping) (ti : Nat) (hp : (st.s.tasks.getD ti default).state ≠ TaskPassed) :
    ((mergeAttested st ti).2.s.tasks.getD ti default) = st.s.tasks.getD ti default ∧
      (mergeAttested st ti).2.s.tasks.length = st.s.tasks.length := by
  have hW := SettleFrame.whole_mergeAttested st ti
  exact ⟨(hW.2 ti).of_ne hp, hW.1.length⟩

/-! ## `waitAttestation` -/

theorem grows_waitAttestation (st : Stepping) (ti : Nat) : Grows st (waitAttestation st ti) := by
  unfold waitAttestation
  dsimp only
  split
  · exact (grows_mootOwed _ _ _).trans ((grows_forgetRunningAgent _ _).trans (grows_putTask _ _ _))
  · exact Grows.refl _

/-- A running task at a step that waits for its attestation, on a plan that attests, merging if it implements,
carries all `Carried` asks. -/
theorem carried_waitAttestation (s : State) (u : Task) (hs : u.state = TaskRunning) (hw : u.wait = WaitAttestation)
    (hstep : (stepAt u u.«at»).2 = true) (hatt : s.attests = true) (hmer : implements u = true → merges u = true) :
    Carried s u := by
  refine ⟨Or.inl hs, Or.inr (Or.inl ⟨hs, Or.inr (Or.inr hw)⟩), fun _ => Or.inl hstep, fun _ => hatt, fun h => ?_,
    fun _ => hmer,
    fun h => ?_, fun h => ?_, fun _ h => ?_, fun _ h => ?_⟩
  · exact absurd (hs.symm.trans h) (by decide)
  · exact absurd (hw.symm.trans h.2) (by decide)
  · exact absurd (hw.symm.trans h.2) (by decide)
  · exact absurd (hw.symm.trans h) (by decide)
  · exact absurd (hw.symm.trans h.1.2) (by decide)

theorem waitAttestation_keeps {P : List (String × Int64)} {st : Stepping} (h : Keeps P st) {ti : Nat}
    (hi : ti < st.s.tasks.length) (hrun : (st.s.tasks.getD ti default).state = TaskRunning)
    (hstep : (stepAt (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at»).2 = true)
    (hnm : (stepAt (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at»).1.phase ≠ Merging)
    (hatt : st.s.attests = true)
    (hmer : implements (st.s.tasks.getD ti default) = true → merges (st.s.tasks.getD ti default) = true) :
    Keeps P (waitAttestation st ti) := by
  rcases h with hb | hI
  · exact Or.inl (hb.grows (grows_waitAttestation st ti))
  have hc := (invAt_iff.mp hI).1
  unfold waitAttestation
  dsimp only
  split
  · generalize hT : st.s.tasks.getD ti default = T at hrun hstep hnm hmer ⊢
    have hTm : T ∈ st.s.tasks := hT ▸ getD_mem hi
    -- the task is exempt while its owed starts go and its occupant is forgotten
    have h1 : Keeps ((T.id, T.«at») :: P)
        (mootOwed st (fun o => o.task == T.id && o.place == T.«at» && o.role == (stepAt T T.«at»).1.role)
          Core.EntrySuperseded) := by
      refine mootOwed_keeps (Keeps.mono (Or.inr hI) fun x hx => List.mem_cons_of_mem _ hx) _ _ ?_ ?_
      · intro o _ hm t ht hid _ _
        left
        simp only [Bool.and_eq_true, beq_iff_eq] at hm
        rw [C5Frames.eq_of_ids_nodup hc.contract.nodup ht hTm (hid.trans hm.1.1)]
        exact List.mem_cons_self
      · intro o _ hm t ht hid _
        left
        simp only [Bool.and_eq_true, beq_iff_eq] at hm
        rw [C5Frames.eq_of_ids_nodup hc.contract.nodup ht hTm (hid.trans hm.1.1)]
        exact List.mem_cons_self
    have h2 := forgetRunningAgent_keeps h1 T.id
    have hmt : (forgetRunningAgent (mootOwed st (fun o => o.task == T.id && o.place == T.«at» &&
        o.role == (stepAt T T.«at»).1.role) Core.EntrySuperseded) T.id).s.tasks = st.s.tasks := by
      rw [SettleFrame.forgetRunningAgent_tasks, SettleFrame.mootOwed_tasks]
    have hat : (forgetRunningAgent (mootOwed st (fun o => o.task == T.id && o.place == T.«at» &&
        o.role == (stepAt T T.«at»).1.role) Core.EntrySuperseded) T.id).s.attests = st.s.attests := by
      obtain ⟨ra, hra⟩ := forgetRunningAgent_eq (mootOwed st (fun o => o.task == T.id && o.place == T.«at» &&
        o.role == (stepAt T T.«at»).1.role) Core.EntrySuperseded) T.id
      rw [hra, mootOwed_eq]
    have hk : (mootOwed st (fun o => o.task == T.id && o.place == T.«at» &&
        o.role == (stepAt T T.«at»).1.role) Core.EntrySuperseded).s.runningAgentsKnown = true := by
      rw [mootOwed_eq]; exact hc.contract.parts.2.1
    have hps : (mootOwed st (fun o => o.task == T.id && o.place == T.«at» &&
        o.role == (stepAt T T.«at»).1.role) Core.EntrySuperseded).s.runningAgents.Pairwise
        (fun a b => a.task < b.task) := by
      rw [mootOwed_eq]; exact hc.occupants.1
    refine putTask_keeps h2 (by rw [hmt]; exact hi) _ (by rw [hmt, hT]) (by rw [hmt, hT]) (by rw [hmt, hT]) ?_ ?_ ?_
      ?_ ?_ (hE := fun _ => Or.inl ⟨by rw [hmt, hT], by rw [hmt, hT], by rw [hmt, hT]⟩)
      (hpm := fun _ => Or.inl (by rw [hmt, hT]))
      (hwm := fun _ hm => (hnm hm).elim)
    · intro _
      refine ⟨?_, ?_, ?_, (hc.noHolds.2.2.2.2.1 T hTm).2.2.2⟩ <;> (dsimp only; rw [hrun]; decide)
    · intro hs
      dsimp only at hs
      rw [hrun] at hs
      exact absurd hs (by decide)
    · intro _ o ho hid
      exact absurd hid (forgetRunningAgent_gone _ T.id hk hps o ho)
    · intro x hx hne
      rcases List.mem_cons.mp hx with rfl | hx
      · exact absurd rfl hne
      · exact hx
    · right
      intro _
      exact carried_waitAttestation _ _ hrun rfl (by rw [Rows.stepAt_congr rfl]; exact hstep)
        (by dsimp only; rw [hat]; exact hatt) hmer
  · exact Or.inr hI

/-! ## `passAttested` -/

/-- A running task at a step stands at that step's phase. -/
theorem rerun_standing {t : Task} (hrun : t.state = TaskRunning) (hstep : (stepAt t t.«at»).2 = true) :
    standing t = (stepAt t t.«at»).1.phase := by
  unfold standing
  obtain ⟨sp, hsp⟩ : ∃ sp, stepAt t t.«at» = (sp, true) := ⟨(stepAt t t.«at»).1, by rw [← hstep]⟩
  rw [hsp, hrun]
  simp

/-- `passAttested`'s first part writes only the task's heads, which the invariant does not read. -/
theorem passRecorded_view (st : Stepping) (ti : Nat) :
    view (SettleFrame.passRecorded st ti).1 = view (st.s.tasks.getD ti default) := by
  unfold SettleFrame.passRecorded
  dsimp only
  split
  · split <;> split <;> split <;> rfl
  · rfl

/-- Where `passAttested`'s first part changed no wait, the task waited for nothing. -/
theorem passRecorded_wait (st : Stepping) (ti : Nat) :
    (SettleFrame.passRecorded st ti).2 = false → (st.s.tasks.getD ti default).wait = "" := by
  unfold SettleFrame.passRecorded
  dsimp only
  split
  · split <;> split <;> split <;> intro h <;> simp at h
  · intro h
    simpa using h

/-- No place stands strictly between `x` and `x + 1`, also where `x + 1` wraps. -/
theorem i64_not_between {x y : Int64} (h1 : x < y) (h2 : y < x + 1) : False := by
  rw [Int64.lt_iff_toInt_lt] at h1 h2
  rw [Int64.toInt_add] at h2
  simp only [Int64.toInt_one] at h2
  have := Int64.toInt_le x
  have := Int64.le_toInt x
  have := Int64.toInt_le y
  have := Int64.le_toInt y
  have hmax : Int64.maxValue.toInt = 9223372036854775807 := by decide
  have hmin : Int64.minValue.toInt = -9223372036854775808 := by decide
  simp only [Int.bmod] at h2
  split at h2 <;> omega

theorem grows_passAttested (st : Stepping) (ti : Nat) : Grows st (passAttested st ti).2 := by
  rw [SettleFrame.passAttested_eq, SettleFrame.recordThen_eq, SettleFrame.passGate_eq]
  generalize SettleFrame.passRecorded st ti = R
  obtain ⟨t, ch⟩ := R
  dsimp only
  have hM := (grows_putTask st ti t).trans (grows_mergeAttested { st with s.tasks := putTask st.s.tasks ti t } ti)
  generalize mergeAttested { st with s.tasks := putTask st.s.tasks ti t } ti = M at hM ⊢
  split
  · split
    · exact hM.trans (grows_waitAttestation _ ti)
    · split
      · exact hM.trans (grows_putTask _ _ _)
      · exact hM
  · split
    · exact grows_putTask _ _ _
    · exact Grows.refl _

/-- `passAttested` keeps the invariant with the task exempt at its place, and where the gate holds it, without: the
task, its wait cleared, stands where it stood, and at its merge it owes no rerun (`hmr`: a task moves on from its
merge only so), so it is no task waiting for its join there while an occupant runs its first stale step. -/
theorem passAttested_keeps {P : List (String × Int64)} {st : Stepping} (h : Keeps P st) {ti : Nat}
    (hi : ti < st.s.tasks.length)
    (hT : (st.s.tasks.getD ti default).state = TaskRunning ∧
        (stepAt (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at»).2 = true ∨
      (st.s.tasks.getD ti default).state = TaskPassed ∧
        Int64.ofNat (st.s.tasks.getD ti default).line.length < (st.s.tasks.getD ti default).«at» + 1 ∧
        0 < (st.s.tasks.getD ti default).line.length)
    (hmr : standing (st.s.tasks.getD ti default) = Merging → (st.s.tasks.getD ti default).reruns = []) :
    Keeps (((st.s.tasks.getD ti default).id, (st.s.tasks.getD ti default).«at») :: P) (passAttested st ti).2 ∧
      ((passAttested st ti).1 = true → Keeps P (passAttested st ti).2) := by
  have hv := passRecorded_view st ti
  rw [SettleFrame.passAttested_eq, SettleFrame.recordThen_eq]
  generalize SettleFrame.passRecorded st ti = R at hv ⊢
  obtain ⟨t, ch⟩ := R
  dsimp only at hv ⊢
  have hS : Fr st { st with s.tasks := putTask st.s.tasks ti t } := fr_task st ti t hv
  have hSt : ({ st with s.tasks := putTask st.s.tasks ti t } : Stepping).s.tasks.getD ti default = t :=
    getD_putTask_self hi t
  have hW := SettleFrame.whole_mergeAttested { st with s.tasks := putTask st.s.tasks ti t } ti
  have hKR := attestKR_mergeAttested { st with s.tasks := putTask st.s.tasks ti t } ti
  have hTm : st.s.tasks.getD ti default ∈ st.s.tasks := getD_mem hi
  have hmono : ∀ x ∈ P, x ∈ ((st.s.tasks.getD ti default).id, (st.s.tasks.getD ti default).«at») :: P :=
    fun x hx => List.mem_cons_of_mem _ hx
  have hQ := h.mono hmono
  rw [SettleFrame.passGate_eq]
  generalize mergeAttested { st with s.tasks := putTask st.s.tasks ti t } ti = M at hW hKR ⊢
  have hWt : SettleFrame.DoneOrSame t (M.2.s.tasks.getD ti default) := by
    have := hW.2 ti
    rw [hSt] at this
    exact this
  have hiM : ti < M.2.s.tasks.length := by
    rw [hW.1.length]; simpa [putTask] using hi
  generalize hT0 : st.s.tasks.getD ti default = T at hT hv hTm hmono hQ hmr ⊢
  obtain ⟨hid, hline, hneeds, hat, hst, -, -, hheld, -⟩ := view_eq hv
  split
  · -- the merge's gate is read: the task runs (a passed task stands past its line's end)
    rename_i hg
    simp only [Bool.and_eq_true, decide_eq_true_eq] at hg
    obtain ⟨⟨⟨hatt, hmer⟩, hls⟩, hlt⟩ := hg
    -- the gate is read at the last step place before the merge (`lastStepOf`): a step place, so no merge
    have hnm : phaseAt T ≠ Merging := by
      unfold SettleFrame.lastStepOf isStepPlace at hls
      simp only [Bool.and_eq_true, Bool.not_eq_true'] at hls
      intro hm
      unfold phaseAt at hm
      have h1 := hls.1
      revert h1 hm
      generalize stepAt T T.«at» = p
      obtain ⟨step, ok⟩ := p
      simp only [Bool.and_eq_true, bne_iff_ne, ne_eq]
      intro hm h1
      exact h1.2 hm
    have hrun : T.state = TaskRunning ∧ (stepAt T T.«at»).2 = true := by
      rcases hT with hT | ⟨-, hlt2, -⟩
      · exact hT
      · exfalso
        rw [hat, hline] at hlt
        exact i64_not_between hlt hlt2
    have hMt : M.2.s.tasks.getD ti default = t :=
      hWt.of_ne (by rw [hst, hrun.1]; exact SettleFrame.running_ne_passed)
    have hKM : ∀ Q : List (String × Int64), Keeps Q st → Keeps Q M.2 := fun Q hq => hKR.2.1 Q (hq.fr hS)
    split
    · -- held: it waits for its attestation, carried
      have hk : Keeps P (waitAttestation M.2 ti) := by
        refine waitAttestation_keeps (hKM P h) hiM (by rw [hMt, hst]; exact hrun.1)
          (by rw [hMt, Rows.stepAt_congr hline, hat]; exact hrun.2)
          (by rw [hMt, Rows.stepAt_congr hline, hat]; exact hnm) (by rw [hKR.2.2]; exact hatt)
          (fun _ => by rw [hMt]; exact hmer)
      exact ⟨hk.mono fun x hx => List.mem_cons_of_mem _ hx, fun _ => hk⟩
    · split
      · -- not held, its wait cleared: idle at its place, its pair exempt
        refine ⟨?_, fun hb => Bool.noConfusion hb⟩
        rw [hMt]
        refine putTask_keeps (hKM _ hQ) hiM { t with wait := "" } (by rw [hMt]) (by rw [hMt]) (by rw [hMt]) ?_ ?_
          ?_ (fun x hx _ => hx) (Or.inl ?_)
        · intro hI
          have hn := (invAt_iff.mp hI).1.noHolds.2.2.2.2.1 _ (getD_mem hiM)
          rw [hMt] at hn
          exact hn
        · intro hs
          dsimp only at hs
          rw [hst, hrun.1] at hs
          exact absurd hs (by decide)
        · intro _ _ _ _
          have hs : (stepAt t t.«at»).2 = true := by rw [Rows.stepAt_congr hline, hat]; exact hrun.2
          have hph : phaseAt { t with wait := "" } ≠ Merging := by
            unfold phaseAt
            rw [Rows.stepAt_congr (show ({ t with wait := "" } : Task).line = T.line from hline), hat]; exact hnm
          exact Or.inl ⟨⟨by dsimp only; rw [hst]; exact hrun.1, rfl⟩, hs,
            fun w _ hc => noRerun (Or.inl hph) hc.1⟩
        · refine ⟨show (t.id, t.«at») ∈ _ by rw [hid, hat]; exact List.mem_cons_self, by dsimp only; decide⟩
      · exact ⟨hKM _ hQ, fun hb => Bool.noConfusion hb⟩
  · split
    · -- not held, its wait cleared: idle (or passed) at its place, its pair exempt
      refine ⟨?_, fun hb => Bool.noConfusion hb⟩
      refine putTask_keeps hQ hi { t with wait := "" } (by rw [hT0]; exact hid) (by rw [hT0]; exact hline)
        (by rw [hT0]; exact hneeds) ?_ ?_ ?_ (fun x hx _ => hx) (Or.inl ?_)
        (Or.inl (by obtain ⟨-, -, -, -, -, -, -, -, -, -, hr⟩ := view_eq hv; rw [hT0]; exact hr))
        (hE := fun _ => Or.inl ⟨by obtain ⟨-, -, -, -, -, -, -, -, -, -, hr⟩ := view_eq hv; rw [hT0]; exact hr,
          by rw [hT0]; exact hst, by rw [hT0]; exact hat⟩)
        (hpm := fun _ => Or.inl (by rw [hT0]; exact hst))
      · intro hI
        have hn := (invAt_iff.mp hI).1.noHolds.2.2.2.2.1 _ hTm
        dsimp only
        rw [hst, hheld]
        exact hn
      · intro hs
        dsimp only at hs
        rw [hst] at hs
        rcases hT with hT | hT
        · exact absurd (hT.1.symm.trans hs) (by decide)
        · rw [hline, hat]
          exact hT.2
      · intro hI o ho hoid
        have hc := (invAt_iff.mp hI).1
        obtain ⟨u, hum, huid, hui⟩ := hc.occupants.2 o ho
        have he : u = T := C5Frames.eq_of_ids_nodup hc.contract.nodup hum hTm (huid.trans (hoid.trans hid))
        rw [he] at hui
        have hr : T.state = TaskRunning := by
          rcases hui with hui | hui
          · exact hui.1.1
          · exact hui.1
        have hs : (stepAt t t.«at»).2 = true := by
          rcases hT with hT | hT
          · rw [Rows.stepAt_congr hline, hat]; exact hT.2
          · exact absurd (hT.1.symm.trans hr) (by decide)
        obtain ⟨-, -, -, -, -, hwv, -, -, -, -, hrrv⟩ := view_eq hv
        -- the cleared task stands where `T` stands and owes `T`'s reruns
        have hph : phaseAt { t with wait := "" } = phaseAt T := by
          unfold phaseAt
          rw [Rows.stepAt_congr (show ({ t with wait := "" } : Task).line = T.line from hline), hat]
        refine Or.inl ⟨⟨by dsimp only; rw [hst]; exact hr, rfl⟩, hs, fun w hw hcl => ?_⟩
        obtain ⟨⟨-, hm, hh⟩, hW⟩ := hcl
        rcases hui with ⟨hidle, -, hn⟩ | -
        · -- `T` was idle: the cleared task is `T`'s view, so the held start was valid for `T`
          have htw : t.wait = "" := hwv.trans hidle.2
          have hteq : ({ t with wait := "" } : Task) = t := by rw [← htw]
          rw [hteq] at hm hh hW
          obtain ⟨e1, e2, e3, e4, e5, e6⟩ := hW
          refine hn w hw ⟨⟨hidle, by rw [← hph, hteq]; exact hm, by rw [← hrrv]; exact hh⟩,
            e1.trans hid, e2, e3, e4, ?_, e6⟩
          rw [← e5]
          exact (invalidAgentWait_view (a := st.s) (b := { st.s with tasks := putTask st.s.tasks ti t }) rfl rfl
            (map_view_set (by rw [hT0]; exact hv)) w).symm
        · -- `T` waited for its join: at its merge it owes no rerun (`hmr`)
          have hokT : (stepAt T T.«at»).2 = true := by
            rcases hT with hT | hT
            · exact hT.2
            · exact absurd (hT.1.symm.trans hr) (by decide)
          have hrr : T.reruns = [] :=
            hmr (by rw [rerun_standing hr hokT]; exact (hph ▸ hm : phaseAt T = Merging))
          rw [show ({ t with wait := "" } : Task).reruns = T.reruns from hrrv, hrr] at hh
          exact absurd hh (by simp)
      · refine ⟨show (t.id, t.«at») ∈ _ by rw [hid, hat]; exact List.mem_cons_self, by dsimp only; decide⟩
    · exact ⟨hQ, fun hb => Bool.noConfusion hb⟩

theorem passAttested_task (st : Stepping) (ti : Nat) (hi : ti < st.s.tasks.length)
    (hT : (st.s.tasks.getD ti default).state = TaskRunning ∧
        (stepAt (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at»).2 = true ∨
      (st.s.tasks.getD ti default).state = TaskPassed ∧
        Int64.ofNat (st.s.tasks.getD ti default).line.length < (st.s.tasks.getD ti default).«at» + 1 ∧
        0 < (st.s.tasks.getD ti default).line.length) :
    (passAttested st ti).2.s.tasks.length = st.s.tasks.length ∧
      ((passAttested st ti).1 = false →
        let T' := (passAttested st ti).2.s.tasks.getD ti default
        T'.wait = "" ∧ T'.id = (st.s.tasks.getD ti default).id ∧ T'.line = (st.s.tasks.getD ti default).line ∧
          T'.needs = (st.s.tasks.getD ti default).needs ∧ T'.«at» = (st.s.tasks.getD ti default).«at» ∧
          T'.state = (st.s.tasks.getD ti default).state ∧
          T'.ownersRetro = (st.s.tasks.getD ti default).ownersRetro ∧
          T'.agentHeldByChildren = (st.s.tasks.getD ti default).agentHeldByChildren ∧
          T'.reruns = (st.s.tasks.getD ti default).reruns) := by
  refine ⟨(SettleFrame.passAttested_frame st ti).1.1.length, ?_⟩
  have hv := passRecorded_view st ti
  have hw0 := passRecorded_wait st ti
  rw [SettleFrame.passAttested_eq, SettleFrame.recordThen_eq]
  generalize SettleFrame.passRecorded st ti = R at hv hw0 ⊢
  obtain ⟨t, ch⟩ := R
  dsimp only at hv hw0 ⊢
  have hSt : ({ st with s.tasks := putTask st.s.tasks ti t } : Stepping).s.tasks.getD ti default = t :=
    getD_putTask_self hi t
  have hW := SettleFrame.whole_mergeAttested { st with s.tasks := putTask st.s.tasks ti t } ti
  rw [SettleFrame.passGate_eq]
  generalize mergeAttested { st with s.tasks := putTask st.s.tasks ti t } ti = M at hW ⊢
  have hWt : SettleFrame.DoneOrSame t (M.2.s.tasks.getD ti default) := by
    have := hW.2 ti
    rw [hSt] at this
    exact this
  have hiM : ti < M.2.s.tasks.length := by
    rw [hW.1.length]; simpa [putTask] using hi
  generalize hT0 : st.s.tasks.getD ti default = T at hT hv hw0 ⊢
  obtain ⟨hid, hline, hneeds, hat, hst, -, hretro, hheld, -, -, hrr⟩ := view_eq hv
  split
  · rename_i hg
    simp only [Bool.and_eq_true, decide_eq_true_eq] at hg
    obtain ⟨-, hlt⟩ := hg
    have hrun : T.state = TaskRunning := by
      rcases hT with hT | ⟨-, hlt2, -⟩
      · exact hT.1
      · exfalso
        rw [hat, hline] at hlt
        exact i64_not_between hlt hlt2
    have hMt : M.2.s.tasks.getD ti default = t :=
      hWt.of_ne (by rw [hst, hrun]; exact SettleFrame.running_ne_passed)
    split
    · intro hb
      exact Bool.noConfusion hb
    · split
      · intro _
        dsimp only
        rw [getD_putTask_self hiM, hMt]
        exact ⟨rfl, hid, hline, hneeds, hat, hst, hretro, hheld, hrr⟩
      · rename_i hw
        intro _
        dsimp only
        rw [hMt] at hw ⊢
        simp only [bne_iff_ne, ne_eq, Decidable.not_not] at hw
        exact ⟨hw, hid, hline, hneeds, hat, hst, hretro, hheld, hrr⟩
  · split
    · intro _
      dsimp only
      rw [getD_putTask_self hi]
      exact ⟨rfl, hid, hline, hneeds, hat, hst, hretro, hheld, hrr⟩
    · rename_i hch
      intro _
      dsimp only
      rw [hT0]
      exact ⟨hw0 (by simpa using hch), rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl⟩

/-! ## The axioms check -/

/-- info: 'Workflow.ProgressEntry.fr_queueAttestationRead' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms fr_queueAttestationRead
/-- info: 'Workflow.ProgressEntry.fr_tellInputHead' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms fr_tellInputHead
/-- info: 'Workflow.ProgressEntry.grows_finishAttested' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms grows_finishAttested
/-- info: 'Workflow.ProgressEntry.finishAttested_keeps' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms finishAttested_keeps
/-- info: 'Workflow.ProgressEntry.grows_mergeAttested' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms grows_mergeAttested
/-- info: 'Workflow.ProgressEntry.mergeAttested_keeps' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms mergeAttested_keeps
/-- info: 'Workflow.ProgressEntry.mergeAttested_task' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms mergeAttested_task
/-- info: 'Workflow.ProgressEntry.grows_waitAttestation' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms grows_waitAttestation
/-- info: 'Workflow.ProgressEntry.waitAttestation_keeps' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms waitAttestation_keeps
/-- info: 'Workflow.ProgressEntry.grows_passAttested' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms grows_passAttested
/-- info: 'Workflow.ProgressEntry.rerun_standing' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms rerun_standing
/-- info: 'Workflow.ProgressEntry.passAttested_keeps' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms passAttested_keeps
/-- info: 'Workflow.ProgressEntry.passAttested_task' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms passAttested_task

end Workflow.ProgressEntry

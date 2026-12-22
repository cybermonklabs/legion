import Cores.Workflow.ProgressReportRound
import Cores.Workflow.ProgressReportTaken
import Cores.Workflow.ProgressReportFrame
import Cores.Workflow.ProgressAttestPass
import Cores.Workflow.C5

/-!
# A report keeps the invariant within a fact (`reportKeeps`)

`report` (`Step.lean:601-767` on #10082's core) refuses, repeats, owes a run's entry again, or takes the report. A
refusal and a repeat write only the applied keys and add a refusal (`refuse`, `refuseSpent`). A report behind its
role's entry owes that entry again where the entry's task runs free at its place (LEGION 2026-12-16 16:31Z): the owe
is of a run of the record (`entry_spec`), so it keeps `OwesApart` (`RunsApart`) and `EntriesBelow`. A taken report
writes its row, its key, the time, its evidence, its task's joined head and inputs, the merger's receipt and tells, and
closes the owed tasks of its run (`C5Reach.Pre`), each of whose task has its run open (`EventOK`'s report clause);
then it moves its task where its task runs at a step and the report is of its current run (`Moves`, `Current`), and
settles the attestations (`ProgressAttestPass`). #10082's report has no `HANDOFF_HEAD_REQUIRED` refusal, writes its
completion at the event's time, and moves an implementation where its pull request `appliesImplementation`; the
refusals of a completion on a settled pull request and of a current failure of merged inputs are among the later
refusals (`RefusedLater`), so the proof reads them through `C5Reach.report_takenAt` and `report_later`. Since S3 a move
is also the return out of the merge's reruns (`keeps_rerunReturn`) and the pass of a rerun (`rerunPassed`), the round
settles once its obligation is cleared (`keeps_clearRound`) and ends with the end of that obligation (`fr_endRound`); the
pass of a rerun is the one move `reportKeeps` takes as a hypothesis (`hPass`, see `parts`). A move on and a return come
at a phase that is no merge, and the round settles at the merge only as its review step's rerun (`ReviewingIsReviewer`,
`reviewRerun_of_settle`), so no move leaves a rerun off the merge (`RerunsAtMerge`).
-/

namespace Workflow.ProgressReport

open Workflow Progress ProgressEntry C5Reach

set_option linter.unusedSimpArgs false

variable {P : List (String × Int64)}

/-! ## The writes that keep every field the invariant reads -/

theorem same_emit (st : Stepping) (f : Effect) : ProgressEntry.Same st.s (emit st f).2.s := by constructor <;> rfl

theorem keeps_emit {st : Stepping} (h : ProgressEntry.Keeps P st) (f : Effect) :
    ProgressEntry.Keeps P (emit st f).2 :=
  h.frame (same_emit st f) (ProgressEntry.grows_emit st f)

theorem keeps_spend {st : Stepping} (h : ProgressEntry.Keeps P st) (r : Report) :
    ProgressEntry.Keeps P (spend st r) :=
  h.frame (by constructor <;> rfl) (ProgressEntry.grows_of_eq rfl rfl)

theorem keeps_rows {st : Stepping} (h : ProgressEntry.Keeps P st) (rows : List Row) :
    ProgressEntry.Keeps P { st with s.rows := rows } :=
  h.frame (by constructor <;> rfl) (ProgressEntry.grows_of_eq rfl rfl)

theorem keeps_mergerOwed {st : Stepping} (h : ProgressEntry.Keeps P st) (b : Bool) :
    ProgressEntry.Keeps P { st with s.mergerOwed := b } :=
  h.frame (by constructor <;> rfl) (ProgressEntry.grows_of_eq rfl rfl)

theorem keeps_mergerCompleted {st : Stepping} (h : ProgressEntry.Keeps P st) (r : Report) (entry : Run) :
    ProgressEntry.Keeps P (mergerCompleted st r entry) := by
  unfold mergerCompleted
  exact keeps_emit (h.frame (by constructor <;> rfl) (ProgressEntry.grows_of_eq rfl rfl)) _

theorem keeps_tellPullRequestAtAnotherHead {st : Stepping} (h : ProgressEntry.Keeps P st) (T : Task)
    (commit : String) (pr : PullRequest) : ProgressEntry.Keeps P (tellPullRequestAtAnotherHead st T commit pr) := by
  unfold tellPullRequestAtAnotherHead
  exact keeps_emit h _

/-- `tellLateReview` only adds tells. -/
theorem keeps_tellLateReview {st : Stepping} (h : ProgressEntry.Keeps P st) (ti : Nat) (entry : Int64) (c : Handoff)
    (row : Row) :
    ProgressEntry.Keeps P (tellLateReview st ti entry c row) := by
  unfold tellLateReview
  simp only [Id.run_bind]
  refine C5Reach.forIn_keep (fun q : Stepping => ProgressEntry.Keeps P q) h ?_
  intro _ _ b hb
  repeat' split
  all_goals first | exact hb | exact keeps_emit hb _

/-- Keeping a report's attestations writes the evidence, and of the task at `ti` only its joined head and inputs. -/
theorem keeps_keepAttestations {st : Stepping} (h : ProgressEntry.Keeps P st) (ti : Nat) (r : Report)
    (kept : List Attestation) :
    ProgressEntry.Keeps P (keepAttestations st ti r kept) := by
  unfold keepAttestations
  simp only [Id.run_bind]
  generalize hX : Id.run (forIn kept st fun a r' =>
    ForInStep.yield { r' with s.evidence := putAttestation r'.s.evidence a }) = X
  have hX' : ProgressEntry.Keeps P X := by
    rw [← hX]
    exact C5Reach.forIn_keep (fun q : Stepping => ProgressEntry.Keeps P q) h fun _ _ b hb =>
      hb.frame (by constructor <;> rfl) (ProgressEntry.grows_of_eq rfl rfl)
  split
  · exact hX'
  · refine hX'.frame ⟨?_, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl⟩
      (ProgressEntry.grows_of_eq rfl rfl)
    show (X.s.tasks.set ti _).map view = X.s.tasks.map view
    rw [List.map_set]
    conv => rhs; rw [← C5Frames.set_getD_self X.s.tasks ti, List.map_set]
    congr 1
    refine C5Reach.forIn_keep (fun x : Task => view x = view (X.s.tasks.getD ti default)) rfl ?_
    intro _ _ b hb
    split
    · exact hb
    · exact hb

/-! ## The refusals -/

theorem invAt_refuse {st : Stepping} (h : ProgressEntry.Keeps P st) {status : Int64} {code words : String}
    (hp : IdsPositive (refuse st status code words).2) : InvAt P (refuse st status code words).1 :=
  ProgressEntry.Keeps.invAt (keeps_emit h _) hp

theorem invAt_refuseSpent {st : Stepping} (h : ProgressEntry.Keeps P st) {r : Report} {code words : String}
    (hp : IdsPositive (refuseSpent st r code words).2) : InvAt P (refuseSpent st r code words).1 :=
  invAt_refuse (keeps_spend h r) hp

theorem invAt_refShape {s : State} {t : Core.Time} {r : Report} {out : State × List Effect} (h : InvAt P s)
    (hs : RefShape s t r out) (hp : IdsPositive out.2) : InvAt P out.1 := by
  rcases hs with ⟨code, w, rfl⟩ | ⟨status, code, w, rfl⟩
  · exact invAt_refuseSpent (ProgressEntry.Keeps.start h) hp
  · exact invAt_refuse (ProgressEntry.Keeps.start h) hp

/-! ## The run a report behind its entry owes again -/

/-- `Contract`'s run coherence (`RunsApart`). -/
theorem contract_runsApart {s : State} (h : Contract s) : RunsApart s := by
  obtain ⟨-, -, -, -, -, -, -, -, h9, -⟩ := h
  exact h9.1

theorem runsApart_of {s : State} (h : InvAt P s) : RunsApart s := contract_runsApart h.1

theorem int64_le_max_left {a b c : Int64} (h : a ≤ b) : a ≤ max b c := by
  show a ≤ (if b ≤ c then c else b)
  split
  · exact Int64.le_trans h ‹_›
  · exact h

/-- No run of the task, place and role of the run a report is read against holds an entry above it, where that run has
an entry: `entryRun` reads the highest there, and `roleEntryRun` (where the role has no place) the role's latest, of
the highest entry. -/
theorem caseEntry_top {s : State} {r : Report} (h0 : (Case.entry s r).entry ≠ 0) {x : Run} (hx : x ∈ s.runs)
    (ht : x.task = (Case.entry s r).task) (hp : x.place = (Case.entry s r).place)
    (hr : x.role = (Case.entry s r).role) : x.entry ≤ (Case.entry s r).entry := by
  unfold Case.entry Case.entryOf at h0 ht hp hr ⊢
  by_cases hz : (Case.place s r == 0) = true
  · simp only [if_pos hz] at h0 hr ⊢
    rw [CaseRules.roleEntryRun_rule] at h0 hr ⊢
    cases hl : CaseRules.latestOfRole s.runs r.role with
    | none => rw [hl] at h0; exact absurd rfl h0
    | some v =>
      rw [hl] at hr
      have hv := List.find?_some (by unfold CaseRules.latestOfRole at hl; exact hl)
      simp only [decide_eq_true_eq] at hv
      have hn := hv.2 x hx (hr.trans hv.1)
      unfold CaseRules.Later at hn
      exact Int64.not_lt.mp fun hlt => hn (Or.inl hlt)
  · simp only [if_neg hz] at h0 ht hp hr ⊢
    cases hran : (Case.entryAt s r).2
    · have he := (entryRun_spec s.runs (Case.task s r).id (Case.place s r) r.role).1 hran
      rw [show (Case.entryAt s r).1 = default from he] at h0
      exact absurd rfl h0
    · obtain ⟨-, e1, e2, e3⟩ := (entryRun_spec s.runs (Case.task s r).id (Case.place s r) r.role).2 hran
      exact Workflow.entryRun_ge hx (ht.trans e1) (hp.trans e2) (hr.trans e3)

/-! ## The round at the merge -/

/-- A step-and-place pair of `placed l (k + 1)` is the step of `l` at its index, its place one above that past `k`. -/
theorem placed_mem : ∀ (l : List LineStep) (k : Nat) (x : LineStep) (q : Int64),
    (x, q) ∈ CaseRules.placed l (Int64.ofNat (k + 1)) →
      ∃ j, j < l.length ∧ q = Int64.ofNat (k + 1 + j) ∧ l.getD j default = x
  | [], _, _, _, h => by simp [CaseRules.placed] at h
  | step :: rest, k, x, q, h => by
    unfold CaseRules.placed at h
    rw [Rows.ofNat_succ k] at h
    rcases List.mem_cons.mp h with h | h
    · obtain ⟨rfl, rfl⟩ := Prod.mk.inj h
      exact ⟨0, by simp, by simp, rfl⟩
    · obtain ⟨j, hj, rfl, hx⟩ := placed_mem rest (k + 1) x q h
      exact ⟨j + 1, by simp; omega, by congr 1; omega, by simpa using hx⟩

/-- Off the task's own place, the place `rolePlace` names, where it names one, is a step of the line of the role. -/
theorem rolePlace_step {t : Task} {role : String} (hN : t.line.length < 2 ^ 62) (hat : rolePlace t role ≠ t.«at»)
    (h0 : rolePlace t role ≠ 0) :
    (stepAt t (rolePlace t role)).2 = true ∧ (stepAt t (rolePlace t role)).1 ∈ t.line ∧
      (stepAt t (rolePlace t role)).1.role = role := by
  rw [CaseRules.rolePlace_rule] at hat h0 ⊢
  unfold CaseRules.rolePlaceOf at hat h0 ⊢
  by_cases hc : (CaseRules.stepOf t t.«at»).any (fun step => step.role == role) = true
  · rw [if_pos hc] at hat
    exact absurd rfl hat
  · rw [if_neg hc] at h0 ⊢
    cases hf : (CaseRules.places t).find? (fun sp => sp.1.role == role) with
    | none => rw [hf] at h0; exact absurd rfl h0
    | some sp =>
      obtain ⟨x, q⟩ := sp
      have hmem := List.mem_of_find?_eq_some hf
      have hx := List.find?_some hf
      unfold CaseRules.places at hmem
      obtain ⟨j, hj, hq, hxj⟩ := placed_mem t.line 0 x q (by simpa using hmem)
      show (stepAt t q).2 = true ∧ (stepAt t q).1 ∈ t.line ∧ (stepAt t q).1.role = role
      rw [hq, show 0 + 1 + j = j + 1 by omega, Rows.stepAt_place t hj hN]
      refine ⟨rfl, ProgressEntry.getD_mem hj, ?_⟩
      rw [hxj]
      simpa using hx

/-- `rolePlace` reads of a task its place and its line. -/
theorem rolePlace_congr {a b : Task} (hat : a.«at» = b.«at») (hl : a.line = b.line) (role : String) :
    rolePlace a role = rolePlace b role := by
  rw [CaseRules.rolePlace_rule, CaseRules.rolePlace_rule]
  unfold CaseRules.rolePlaceOf CaseRules.places CaseRules.stepOf
  rw [hat, hl]

/-- `reviewRerun` reads of a task where it stands, its reruns, its place and its line. -/
theorem reviewRerun_congr {a b : Task} (hs : standing a = standing b) (hr : a.reruns = b.reruns)
    (hat : a.«at» = b.«at») (hl : a.line = b.line) : reviewRerun a = reviewRerun b := by
  unfold reviewRerun
  rw [hs, hr, rolePlace_congr hat hl]

/-- At its merge a report's round settles only as its review step's rerun: the rerun's step reviews, so its role is the
reviewer (`ReviewingIsReviewer`) and its place the reviewer's (`reviewRerun`). -/
theorem reviewRerun_of_settle {s : State} {r : Report} (hR : ReviewingIsReviewer s) (hRP : RerunPlaces s)
    (hT : Case.task s r ∈ s.tasks) (hN : (Case.task s r).line.length < 2 ^ 62)
    (hg : Case.stands s r = Merging → Case.rerun s r = true ∧
      (stepAt (Case.task s r) (Case.place s r)).1.phase = Reviewing)
    (hm : Case.stands s r = Merging) : reviewRerun (Case.task s r) = true := by
  obtain ⟨hrr, hph⟩ := hg hm
  simp only [Case.rerun, Bool.and_eq_true, beq_iff_eq, bne_iff_ne, ne_eq] at hrr
  obtain ⟨⟨⟨⟨⟨-, -⟩, hat⟩, hhd⟩, -⟩, -⟩ := hrr
  have hp0 : Case.place s r ≠ 0 := by
    intro h0
    have hs := (hRP _ hT _ (List.mem_of_mem_head? hhd)).1
    rw [h0] at hs
    have h01 : (0 : Int64) < 1 := by decide
    simp [stepAt, h01] at hs
  obtain ⟨-, hmem, hrole⟩ := rolePlace_step (role := r.role) hN hat hp0
  have hrev : r.role = Reviewer := hrole.symm.trans (hR _ hT _ hmem hph)
  unfold reviewRerun
  simp only [Bool.and_eq_true, beq_iff_eq]
  refine ⟨hm, ?_⟩
  rw [hhd, ← hrev]

/-! ## What a report asks of the functions it calls -/

/-- The lemmas a report reads of the functions it calls that move its task (`ProgressEntry`), each as it reads it:
the facts it has of the task it moves; and the settle of the attestations (`ProgressAttestPass`). Since S3 the round
settles once its obligation is cleared (`clearRound`), and the pass of a stale step that runs again at the merge
(`rerunPassed`, where the report is a rerun's: its task stands at its merge) is a move. A move on or a return of a task
at its merge reads that it owes no rerun there, and the round's settle at the merge that, off its review step's rerun,
it owes none. -/
structure Parts : Prop where
  moveOn : ∀ (P : List (String × Int64)) (st : Stepping) (ti : Nat) (c : Handoff) (n : Notice) (w : StepRecord),
    ProgressEntry.Keeps P st → ti < st.s.tasks.length → (st.s.tasks.getD ti default).state = TaskRunning →
    (stepAt (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at»).2 = true →
    (standing (st.s.tasks.getD ti default) = Merging → (st.s.tasks.getD ti default).reruns = []) →
    ProgressEntry.Keeps P (moveOn st ti c n w)
  returnWork : ∀ (P : List (String × Int64)) (st : Stepping) (ti : Nat) (rt : Int64) (c : Handoff) (reason : String)
    (n : Notice) (w : StepRecord), ProgressEntry.Keeps P st → ti < st.s.tasks.length →
    (st.s.tasks.getD ti default).state = TaskRunning →
    (stepAt (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at»).2 = true →
    (0 < rt → (stepAt (st.s.tasks.getD ti default) rt).2 = true) →
    (standing (st.s.tasks.getD ti default) = Merging → (st.s.tasks.getD ti default).reruns = []) →
    ProgressEntry.Keeps P (returnWork st ti rt c reason n w)
  settleRound : ∀ (P : List (String × Int64)) (st : Stepping) (ti : Nat) (row : Row) (by_ : String)
    (at' : Core.Time) (c : Handoff) (n : Notice) (w : StepRecord) (rt : Int64), ProgressEntry.Keeps P st →
    ti < st.s.tasks.length → (st.s.tasks.getD ti default).state = TaskRunning →
    (stepAt (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at»).2 = true →
    (0 < rt → (stepAt (st.s.tasks.getD ti default) rt).2 = true) →
    (standing (st.s.tasks.getD ti default) = Merging → reviewRerun (st.s.tasks.getD ti default) = false →
      (st.s.tasks.getD ti default).reruns = []) →
    ProgressEntry.Keeps P (settleRound st ti row by_ at' c n w rt)
  settle : ∀ (P : List (String × Int64)) (st : Stepping), ProgressEntry.Keeps P st →
    ProgressEntry.Keeps P (settleAttestations st)
  rerunPassed : ∀ (P : List (String × Int64)) (st : Stepping) (ti : Nat) (place : Int64) (w : StepRecord),
    ProgressEntry.Keeps P st → ti < st.s.tasks.length → (st.s.tasks.getD ti default).state = TaskRunning →
    (stepAt (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at»).2 = true →
    standing (st.s.tasks.getD ti default) = Merging →
    ProgressEntry.Keeps P (rerunPassed st ti place w)

/-- A report behind its role's entry keeps the invariant: a refusal, after an owe of a run of the record again. -/
theorem invAt_behind {s : State} {t : Core.Time} {r : Report} (h : InvAt P s)
    (hb : StaleEntryBehind s r) {w : String}
    (hp : IdsPositive (refuse (if runsFreeAt s.tasks (Case.entry s r).task (Case.entry s r).place then
          if owes s.owed r.claim (Case.entry s r) then
            (emit { s, effects := [], «at» := t } { (default : Effect) with
              kind := EffectOweEntry, owe := { staleOwe s r with resent := true } }).2
          else owe { s, effects := [], «at» := t } EffectOweEntry (staleOwe s r)
        else { s, effects := [], «at» := t }) 409 "HANDOFF_STALE_ENTRY" w).2) :
    InvAt P (refuse (if runsFreeAt s.tasks (Case.entry s r).task (Case.entry s r).place then
          if owes s.owed r.claim (Case.entry s r) then
            (emit { s, effects := [], «at» := t } { (default : Effect) with
              kind := EffectOweEntry, owe := { staleOwe s r with resent := true } }).2
          else owe { s, effects := [], «at» := t } EffectOweEntry (staleOwe s r)
        else { s, effects := [], «at» := t }) 409 "HANDOFF_STALE_ENTRY" w).1 := by
  have h0 : ProgressEntry.Keeps P ({ s, effects := [], «at» := t } : Stepping) := ProgressEntry.Keeps.start h
  refine invAt_refuse ?_ hp
  split
  · split
    · exact keeps_emit h0 _
    · obtain ⟨hrun, -⟩ := entry_spec s r hb.1.2.2.1
      refine ProgressEntry.owe_keeps h0 _ _ ?_ ?_ fun x hx h1 h2 h3 _ => caseEntry_top hb.1.2.2.1 hx h1 h2 h3
      · exact int64_le_max_left (le_highestEntry hrun _ rfl)
      · intro x hx h1 h2 h3 h4
        exact runsApart_of h x hx (Case.entry s r) hrun h1 h2 h3 h4
  · exact h0

/-! ## A taken report -/

/-- The task at an index of a stepping rule 17 reaches before a move stands as the input's at that index. -/
theorem kept_getD {s : State} {st : Stepping} (h : C5Reach.Kept s st) (i : Nat) :
    (st.s.tasks.getD i default).«at» = (s.tasks.getD i default).«at» ∧
      (st.s.tasks.getD i default).line = (s.tasks.getD i default).line ∧
      (st.s.tasks.getD i default).state = (s.tasks.getD i default).state := by
  have h1 := congrArg (fun l => l[i]?) h.1
  simp only [C5Reach.Places, List.getElem?_map] at h1
  rw [List.getD_eq_getElem?_getD, List.getD_eq_getElem?_getD]
  cases ha : st.s.tasks[i]? <;> cases hb : s.tasks[i]? <;> simp_all

/-- The report's own task, in a stepping rule 17 reaches before a move, where it runs at a step. -/
theorem moved_task {s : State} {t : Core.Time} {r : Report} {st : Stepping} (h : Taken s r) (hM : Moves s r)
    (hp : Pre s t r st) :
    Case.index s r < st.s.tasks.length ∧ (st.s.tasks.getD (Case.index s r) default).state = TaskRunning ∧
      (stepAt (st.s.tasks.getD (Case.index s r) default) (st.s.tasks.getD (Case.index s r) default).«at»).2 = true ∧
      (st.s.tasks.getD (Case.index s r) default).«at» = (Case.task s r).«at» := by
  have hk := hp.kept
  obtain ⟨h1, h2, h3⟩ := kept_getD hk (Case.index s r)
  have hlt : Case.index s r < s.tasks.length := (C5Frames.taskIndex_found h.1.1.1.2.2.1).1
  refine ⟨by rw [SettleFrame.length_of_ids hk.ids]; exact hlt, by rw [h3]; exact hM.1, ?_, h1⟩
  rw [h1, Rows.stepAt_congr h2]
  exact hM.2

/-- What rule 17 does before a move keeps the invariant: it closes only owed tasks of the reporting role whose task,
place and entry are its run's, so each has its run open (`EventOK`): an owe of row 3's wait (`RefusedStart`) has no run
at its entry, so the report closes none of them. -/
theorem pre_keeps {s : State} {t : Core.Time} {r : Report} (h : InvAt P s)
    (hown : ∀ o ∈ s.owed, o.role = r.role → (∃ x ∈ s.openRuns, x.task = o.task ∧ x.place = o.place ∧
      x.generation = s.generation) ∨ RefusedStart s o) {st : Stepping} (hp : Pre s t r st) :
    ProgressEntry.Keeps P st := by
  refine Pre.keeps_of (ProgressEntry.Keeps P) (fun row => ?_) (fun _ ti kept hk => keeps_keepAttestations hk ti r kept)
    (fun _ entry hk => keeps_mergerCompleted (keeps_mergerOwed hk false) r entry) (fun _ f hk => keeps_emit hk f)
    (fun _ rows hk => keeps_rows hk rows) (fun _ ti e c row hk => keeps_tellLateReview hk ti e c row)
    (fun _ T c pr hk => keeps_tellPullRequestAtAnotherHead hk T c pr) hp
  have h0 : ProgressEntry.Keeps P ({ s, effects := [], «at» := t } : Stepping) := ProgressEntry.Keeps.start h
  unfold takenWith
  refine ProgressEntry.closeOwed_keeps_runs ?_ _ _ ?_
  · exact h0.frame (by constructor <;> rfl) (ProgressEntry.grows_of_eq rfl rfl)
  intro o ho hm
  simp only [runMatch, Bool.and_eq_true, beq_iff_eq] at hm
  rcases hown o ho hm.1.2 with hx | ⟨hne, -, hno⟩
  · exact hx
  · exfalso
    by_cases h0e : (Case.entry s r).entry = 0
    · exact hne (hm.2.trans h0e)
    · exact hno _ (entry_spec s r h0e).1 ⟨hm.1.1.1.symm, hm.1.1.2.symm, hm.2.symm⟩

/-- **A report keeps the invariant within a fact.** -/
theorem report_invAt (parts : Parts) {s : State} {t : Core.Time} {r : Report} (h : InvAt P s)
    (hown : ∀ o ∈ s.owed, o.role = r.role → (∃ x ∈ s.openRuns, x.task = o.task ∧ x.place = o.place ∧
      x.generation = s.generation) ∨ RefusedStart s o) (hp : IdsPositive (report s t r).2) :
    InvAt P (report s t r).1 := by
  have h0 : ProgressEntry.Keeps P ({ s, effects := [], «at» := t } : Stepping) := ProgressEntry.Keeps.start h
  rcases report_cases s r with hc | hc | hc | hc | hc | hc | hc | hc | ⟨hJ, hRL⟩ | hc
  · rw [report_invalidReturnTo hc] at hp ⊢; exact invAt_refuse h0 hp
  · rw [report_noRun hc] at hp ⊢
    obtain ⟨code, w, he⟩ :=
      servesNoRun_shape (s := s) (t := t) (T := s.tasks.getD (taskIndex s.tasks r.task).1 default) (r := r)
    rw [he] at hp ⊢; exact invAt_refuse h0 hp
  · obtain ⟨w, hw⟩ := report_stale (t := t) hc
    rw [hw] at hp ⊢; exact invAt_refuseSpent h0 hp
  · obtain ⟨code, w, hw⟩ := report_noTask (t := t) hc
    rw [hw] at hp ⊢; exact invAt_refuseSpent h0 hp
  · obtain ⟨w, hw⟩ := report_author (t := t) hc
    rw [hw] at hp ⊢; exact invAt_refuse h0 hp
  · -- a superseded run's report (LEGION 2026-12-19 04:37:14Z): refused, its key unspent
    obtain ⟨w, hw⟩ := report_superseded (t := t) hc
    rw [hw] at hp ⊢; exact invAt_refuse h0 hp
  · obtain ⟨code, w, hw⟩ := report_ahead (t := t) hc
    rw [hw] at hp ⊢; exact invAt_refuse h0 hp
  · obtain ⟨w, hw⟩ := report_behind (t := t) hc
    rw [hw] at hp ⊢; exact invAt_behind h hc hp
  · exact invAt_refShape h (report_later hJ hRL) hp
  · have hpre := fun st (hq : Pre s t r st) => pre_keeps h hown hq
    have hTm : Case.task s r ∈ s.tasks := ProgressEntry.getD_mem (C5Frames.taskIndex_found hc.1.1.1.2.2.1).1
    have hc0 := (invAt_iff.mp h).1
    have hrerun : Case.rerun s r = true → (stepAt (Case.task s r) (Case.place s r)).2 = true := by
      intro hr
      simp only [Case.rerun, Bool.and_eq_true, beq_iff_eq] at hr
      have hh := hr.1.1.2
      exact (hc0.contract.rerunPlaces _ hTm _ (List.mem_of_mem_head? hh)).1
    have hreturn {X : Stepping} (hC : Current s r) (hM : Moves s r) (hq : Pre s t r X)
        (hr : 0 < r.returnTo) :
        (stepAt (X.s.tasks.getD (Case.index s r) default) r.returnTo).2 = true := by
      rw [Rows.stepAt_congr (hq.kept.getD (Case.index s r)).2.2]
      exact returnTo_step hc hC hr hM.2 hrerun
    obtain ⟨st, hK, hout⟩ := taken_keeps_of (ProgressEntry.Keeps P) (t := t) hpre (fun _ f hk => keeps_emit hk f)
      (fun _ hM _ c n w hq hg hk => by
        obtain ⟨m1, m2, m3, -⟩ := moved_task hc hM hq
        exact parts.moveOn P _ _ c n w hk m1 m2 m3
          fun hm => absurd ((C5Reach.standing_of_places hq.kept.1 _).symm.trans hm) hg)
      (fun hC hM _ c reason n w hq hg hk => by
        obtain ⟨m1, m2, m3, -⟩ := moved_task hc hM hq
        exact parts.returnWork P _ _ _ c reason n w hk m1 m2 m3 (hreturn hC hM hq)
          fun hm => absurd ((C5Reach.standing_of_places hq.kept.1 _).symm.trans hm) hg)
      (fun hC hM X row by_ at' c n w hq hg hk => by
        obtain ⟨m1, m2, m3, -⟩ := moved_task hc hM hq
        have f := fr_clearRound X (Case.index s r)
        obtain ⟨c1, c2, c3, c4⟩ := fr_moves f m1 m2 m3
        obtain ⟨-, vl, -, vat, -⟩ := view_eq (view_getD f.1.tasks (Case.index s r))
        refine parts.settleRound P _ _ row by_ at' c n w r.returnTo (keeps_clearRound hk _) c1 c2 c3
          (fun hr => by rw [Rows.stepAt_congr vl]; exact hreturn hC hM hq hr) fun hm hnr => ?_
        -- at its merge the round is its review step's rerun (`reviewRerun_of_settle`), which `hnr` denies
        exfalso
        have hK := hq.kept
        obtain ⟨-, ka, kl⟩ := hK.getD (Case.index s r)
        have hs0 : Case.stands s r = Merging :=
          ((C5Reach.standing_of_places hK.1 _).symm.trans c4.symm).trans hm
        have hrv := reviewRerun_of_settle hc0.contract.reviewingIsReviewer hc0.contract.rerunPlaces hTm
          (hc0.contract.parts.1.1.2.2 _ hTm) hg hs0
        have he : reviewRerun ((clearRound X (Case.index s r)).2.s.tasks.getD (Case.index s r) default) =
            reviewRerun (Case.task s r) :=
          reviewRerun_congr (c4.trans (C5Reach.standing_of_places hK.1 _))
            (((view_eq (view_getD f.1.tasks (Case.index s r))).2.2.2.2.2.2.2.2.2.2).trans (hq.keptReruns.getD _))
            (vat.trans ka) (vl.trans kl)
        rw [he, hrv] at hnr
        exact Bool.noConfusion hnr)
      (fun _ hM _ place w hq hr hk => by
        obtain ⟨m1, m2, m3, -⟩ := moved_task hc hM hq
        refine parts.rerunPassed P _ _ place w hk m1 m2 m3 ?_
        rw [C5Reach.standing_of_places hq.kept.1]
        simp only [Case.rerun, Bool.and_eq_true] at hr
        exact beq_iff_eq.mp hr.1.1.1.1.1)
      (fun hC hM _ c reason n w hq hk => by
        obtain ⟨m1, m2, m3, -⟩ := moved_task hc hM hq
        exact keeps_rerunReturn hk m1 ⟨m2, m3⟩ (hreturn hC hM hq) c reason n w)
      (fun _ _ _ hk => hk.fr (fr_endRound _ _))
      (parts.settle P) hc
    rw [hout] at hp ⊢
    exact ProgressEntry.Keeps.invAt hK hp

/-- `EventOK`'s report clause: each owed task of the reporting role has its run open, or is row 3's wait. -/
theorem eventOK_report {s : State} {e : Event} (h : EventOK s e) (hk : e.kind = EventReport) :
    ∀ o ∈ s.owed, o.role = e.report.role →
      (∃ x ∈ s.openRuns, x.task = o.task ∧ x.place = o.place ∧ x.generation = s.generation) ∨ RefusedStart s o := by
  obtain ⟨-, -, h4, -⟩ := h
  exact h4 hk

/-- **`reportKeeps` from the lemmas of the functions a report calls.** -/
theorem reportKeeps_of (parts : Parts) : EventKeeps step EventReport := by
  intro e s P hk h hok hp
  have hstep : step s e = report s e.«at» e.report := by
    unfold step
    simp [hk]
  have hpend : pendAfter P e = P := by
    simp [pendAfter, hk, EventReport, EventAwaitAgent, EventSettleStart]
  rw [hpend, hstep]
  rw [hstep] at hp
  exact report_invAt parts h (eventOK_report hok hk) hp

/-- info: 'Workflow.ProgressReport.report_invAt' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms report_invAt
/-- info: 'Workflow.ProgressReport.reportKeeps_of' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms reportKeeps_of

/-- The lemmas a report reads of the functions it calls (`ProgressEntryMoves`, `ProgressReportRound`,
`ProgressAttestPass`), given what the pass of a rerun keeps (`hPass`, `settleRound_keeps`'s hypothesis). `hPass` is
pending the copy's mirror of S3's Go 1d26d7c0 (the last rerun's pass takes a merge already made): until it, the last
rerun's pass of a task whose own pull request a person merged to main leaves that task idle at its merge with no rerun
owed, which `Carried` refuses. -/
theorem parts
    (hPass : ∀ {P : List (String × Int64)} {st : Stepping} {ti : Nat}, ProgressEntry.Keeps P st →
      ti < st.s.tasks.length → (st.s.tasks.getD ti default).state = TaskRunning →
      (stepAt (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at»).2 = true →
      standing (st.s.tasks.getD ti default) = Merging →
      ∀ place w, ProgressEntry.Keeps P (rerunPassed st ti place w)) : Parts :=
  ⟨fun _ _ _ c n w h hi hr hok hmr =>
     ProgressEntry.moveOn_keeps h hi (Or.inl ⟨hr, hok⟩) hmr (fun _ hx _ => hx) c n w,
   fun _ _ _ _ c reason n w h hi hr hok hto hmr =>
     ProgressEntry.returnWork_keeps h hi ⟨hr, hok⟩ hto hmr (fun _ hx _ => hx) c reason n w,
   fun _ _ _ row by_ at' c n w rt h hi hr hok hto hmr =>
     settleRound_keeps_at hPass h hi hr hok hmr row by_ at' c n w rt hto,
   fun _ st h => settleAttestations_keeps st h,
   fun _ _ _ place w h hi hr hok hm => hPass h hi hr hok hm place w⟩

/-- **A report keeps the invariant within a fact** (INFRA-6532): `EventKeeps step EventReport`, given what the pass of
a rerun keeps (`hPass`, pending the copy's mirror of S3's Go 1d26d7c0: the last rerun's pass takes a merge already
made; see `parts`). -/
theorem reportKeeps
    (hPass : ∀ {P : List (String × Int64)} {st : Stepping} {ti : Nat}, ProgressEntry.Keeps P st →
      ti < st.s.tasks.length → (st.s.tasks.getD ti default).state = TaskRunning →
      (stepAt (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at»).2 = true →
      standing (st.s.tasks.getD ti default) = Merging →
      ∀ place w, ProgressEntry.Keeps P (rerunPassed st ti place w)) :
    EventKeeps step EventReport := reportKeeps_of (parts hPass)

/-- info: 'Workflow.ProgressReport.reportKeeps' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms reportKeeps

end Workflow.ProgressReport


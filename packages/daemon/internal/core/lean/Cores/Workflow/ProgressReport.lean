import Cores.Workflow.ProgressReportRound
import Cores.Workflow.ProgressReportTaken
import Cores.Workflow.ProgressReportFrame
import Cores.Workflow.ProgressAttestPass
import Cores.Workflow.C5
import Cores.Workflow.DoneOnlyStep
set_option maxErrors 100000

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
refusals (`RefusedLater`), so the proof reads them through `C5Reach.report_takenAt` and `report_later`.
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
theorem contract_runsApart {s : State} (h : ContractBase s) : RunsApart s := by
  obtain ⟨-, -, -, -, -, -, -, -, h9, -⟩ := h
  exact h9.1

theorem runsApart_of {s : State} (h : InvAt P s) : RunsApart s := contract_runsApart h.1

theorem int64_le_max_left {a b c : Int64} (h : a ≤ b) : a ≤ max b c := by
  show a ≤ (if b ≤ c then c else b)
  split
  · exact Int64.le_trans h ‹_›
  · exact h

/-! ## What a report asks of the functions it calls -/

/-- The lemmas a report reads of the functions it calls that move its task (`ProgressEntry`), each as it reads it:
the facts it has of the task it moves; and the settle of the attestations (`ProgressAttestPass`). -/
structure Parts : Prop where
  moveOn : ∀ (P : List (String × Int64)) (st : Stepping) (ti : Nat) (c : Handoff) (n : Notice) (w : StepRecord),
    ProgressEntry.Keeps P st → ti < st.s.tasks.length → (st.s.tasks.getD ti default).state = TaskRunning →
    (stepAt (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at»).2 = true →
    ProgressEntry.Keeps P (moveOn st ti c n w)
  returnWork : ∀ (P : List (String × Int64)) (st : Stepping) (ti : Nat) (rt : Int64) (c : Handoff) (reason : String)
    (n : Notice) (w : StepRecord), ProgressEntry.Keeps P st → ti < st.s.tasks.length →
    (st.s.tasks.getD ti default).state = TaskRunning →
    (stepAt (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at»).2 = true →
    (0 < rt → (stepAt (st.s.tasks.getD ti default) rt).2 = true) →
    ProgressEntry.Keeps P (returnWork st ti rt c reason n w)
  settleRound : ∀ (P : List (String × Int64)) (st : Stepping) (ti : Nat) (row : Row) (before : Round)
    (at' : Core.Time) (c : Handoff) (n : Notice) (w : StepRecord), ProgressEntry.Keeps P st →
    ti < st.s.tasks.length → (st.s.tasks.getD ti default).state = TaskRunning →
    (stepAt (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at»).2 = true →
    ProgressEntry.Keeps P (settleRound st ti row before at' c n w)
  settle : ∀ (P : List (String × Int64)) (st : Stepping), ProgressEntry.Keeps P st →
    ProgressEntry.Keeps P (settleAttestations st)

/-- A report behind its role's entry keeps the invariant: a refusal, after an owe of a run of the record again. -/
theorem invAt_behind {s : State} {t : Core.Time} {r : Report} (h : InvAt P s)
    (hb : StaleEntryBehind s r) {w : String}
    (hp : IdsPositive (refuse (if runsFreeAt s (Case.entry s r).task (Case.entry s r).place then
          if owes s.owed r.claim (Case.entry s r) then
            (emit { s, effects := [], «at» := t } { (default : Effect) with
              kind := EffectOweEntry, owe := { staleOwe s r with resent := true } }).2
          else owe { s, effects := [], «at» := t } EffectOweEntry (staleOwe s r)
        else { s, effects := [], «at» := t }) 409 "HANDOFF_STALE_ENTRY" w).2) :
    InvAt P (refuse (if runsFreeAt s (Case.entry s r).task (Case.entry s r).place then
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
      refine ProgressEntry.owe_keeps h0 _ _ ?_ ?_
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
  refine Pre.keeps_of (ProgressEntry.Keeps P) (fun row g => ?_) (fun _ ti kept hk => keeps_keepAttestations hk ti r kept)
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

/-- A report read from the input keeps the invariant without changing to a member's view. -/
private theorem reportOn_invAt_with {s : State} {t : Core.Time} {r : Report} (h : InvAt P s)
    (hown : ∀ o ∈ s.owed, o.role = r.role → (∃ x ∈ s.openRuns, x.task = o.task ∧ x.place = o.place ∧
      x.generation = s.generation) ∨ RefusedStart s o)
    (hTaken : Taken s r → IdsPositive (reportOn { s, effects := [], «at» := t } r).out.2 →
      InvAt P (reportOn { s, effects := [], «at» := t } r).out.1)
    (hp : IdsPositive (reportOn { s, effects := [], «at» := t } r).out.2) :
    InvAt P (reportOn { s, effects := [], «at» := t } r).out.1 := by
  have h0 : ProgressEntry.Keeps P ({ s, effects := [], «at» := t } : Stepping) := ProgressEntry.Keeps.start h
  rcases report_cases s r with hc | hc | hc | hc | hc | hc | hc | hc | hc | ⟨hJ, hRL⟩ | hc
  · rw [reportOn_invalidReturnTo hc] at hp ⊢; exact invAt_refuse h0 hp
  · rw [reportOn_noRun hc] at hp ⊢
    obtain ⟨code, w, he⟩ :=
      servesNoRun_shape (s := s) (t := t) (T := s.tasks.getD (taskIndex s.tasks r.task).1 default) (r := r)
    rw [he] at hp ⊢; exact invAt_refuse h0 hp
  · obtain ⟨w, hw⟩ := reportOn_stale (t := t) (g := none) hc
    rw [hw] at hp ⊢; exact invAt_refuseSpent h0 hp
  · obtain ⟨code, w, hw⟩ := reportOn_noTask (t := t) (g := none) hc
    rw [hw] at hp ⊢; exact invAt_refuseSpent h0 hp
  · obtain ⟨w, hw⟩ := reportOn_author (t := t) (g := none) hc
    rw [hw] at hp ⊢; exact invAt_refuse h0 hp
  · -- a superseded run's report (LEGION 2026-12-19 04:37:14Z): refused, its key unspent
    obtain ⟨w, hw⟩ := reportOn_superseded (t := t) (g := none) hc
    rw [hw] at hp ⊢; exact invAt_refuse h0 hp
  · obtain ⟨code, w, hw⟩ := reportOn_ahead (t := t) (g := none) hc
    rw [hw] at hp ⊢; exact invAt_refuse h0 hp
  · obtain ⟨w, hw⟩ := reportOn_behind (t := t) (g := none) hc
    rw [hw] at hp ⊢; exact invAt_behind h hc hp
  · -- another place's report (rule 9a): refused, its key unspent
    obtain ⟨w, hw⟩ := reportOn_stalePlace (t := t) (g := none) hc
    rw [hw] at hp ⊢; exact invAt_refuse h0 hp
  · exact invAt_refShape h (reportOn_later hJ hRL) hp
  · exact hTaken hc hp

theorem reportOn_invAt (parts : Parts) {s : State} {t : Core.Time} {r : Report} (h : InvAt P s)
    (hown : ∀ o ∈ s.owed, o.role = r.role → (∃ x ∈ s.openRuns, x.task = o.task ∧ x.place = o.place ∧
      x.generation = s.generation) ∨ RefusedStart s o)
    (hp : IdsPositive (reportOn { s, effects := [], «at» := t } r).out.2) :
    InvAt P (reportOn { s, effects := [], «at» := t } r).out.1 :=
  reportOn_invAt_with h hown (fun hc hp => by
    have hpre := fun st (hq : Pre s t r st) => pre_keeps h hown hq
    obtain ⟨st, hK, hout⟩ := taken_keeps_of (ProgressEntry.Keeps P) (t := t) hpre (fun _ f hk => keeps_emit hk f)
      (fun _ hM _ c n w hq hk => by
        obtain ⟨m1, m2, m3, -⟩ := moved_task hc hM hq
        exact parts.moveOn P _ _ c n w hk m1 m2 m3)
      (fun hC hM _ c reason n w hq hk => by
        obtain ⟨m1, m2, m3, m4⟩ := moved_task hc hM hq
        exact parts.returnWork P _ _ _ c reason n w hk m1 m2 m3
          (fun hr => stepAt_before m3 hr (by rw [m4]; exact returnTo_lt hc hC hr)))
      (fun _ hM _ row before at' c n w hq hk => by
        obtain ⟨m1, m2, m3, -⟩ := moved_task hc hM hq
        exact parts.settleRound P _ _ row before at' c n w hk m1 m2 m3)
      (parts.settle P) hc
    rw [hout] at hp ⊢
    exact ProgressEntry.Keeps.invAt hK hp) hp

/-- info: 'Workflow.ProgressReport.reportOn_invAt' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms reportOn_invAt

/-- The standing-member report branch needs a join in the reporting task's line. -/
theorem report_member_has_join {s : State} {ti : Nat} {m : Int64}
    (hs : memberStanding (s.tasks.getD ti default) m = true) :
    ∃ lineStep ∈ (s.tasks.getD ti default).line, lineStep.together = true :=
  grouped_has_join (C5Frames.memberStanding_parts hs).2.2.1

/-- info: 'Workflow.ProgressReport.report_member_has_join' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms report_member_has_join

private theorem find_set_hit {α β : Type} (p : α → Bool) (f : α → β) (d : β) (v : α) (hv : p v = true) :
    ∀ (l : List α) (i : Nat), f v = ((l.find? p).map f).getD d →
      (((l.set i v).find? p).map f).getD d = ((l.find? p).map f).getD d
  | [], _, _ => rfl
  | x :: xs, 0, h => by simpa only [List.set_cons_zero, List.find?_cons, hv, Option.map_some, Option.getD_some] using h
  | x :: xs, i + 1, h => by
    cases hx : p x
    · simp only [List.set_cons_succ, List.find?_cons, hx] at h ⊢
      exact find_set_hit p f d v hv xs i h
    · simp only [List.set_cons_succ, List.find?_cons, hx]

private theorem find_set_map {α β : Type} [Inhabited α] (p : α → Bool) (f : α → β) (v : α) :
    ∀ (l : List α) (i : Nat), p v = p (l.getD i default) → f v = f (l.getD i default) →
      ((l.set i v).find? p).map f = (l.find? p).map f
  | [], _, _, _ => rfl
  | x :: xs, 0, hp, hf => by
    simp only [List.getD_cons_zero] at hp hf
    cases hx : p x <;> simp only [List.set_cons_zero, List.find?_cons, hp, hx, Option.map_some, hf]
  | x :: xs, i + 1, hp, hf => by
    cases hx : p x
    · simp only [List.set_cons_succ, List.find?_cons, hx, List.getD_cons_succ] at hp hf ⊢
      exact find_set_map p f v xs i hp hf
    · simp only [List.set_cons_succ, List.find?_cons, hx]

private theorem noPlanRows_ids {s : State} :
    CaseRules.NoPlanRows s ↔ (s.tasks.map Task.id).length = 1 ∧ ∀ id ∈ s.tasks.map Task.id, id = "" := by
  constructor
  · intro h
    refine ⟨by simpa only [List.length_map] using h.1, ?_⟩
    intro id hi
    obtain ⟨u, hu, rfl⟩ := List.mem_map.mp hi
    exact h.2 u hu
  · intro h
    refine ⟨by simpa only [List.length_map] using h.1, fun u hu => ?_⟩
    exact h.2 u.id (List.mem_map_of_mem hu)

private theorem memberStart_scopeTask {s : State} {r : Report} {t : Core.Time} {ti : Nat} {m : Int64}
    (hid : (s.tasks.getD ti default).id = scopeTask s r)
    (hr : (s.tasks.getD ti default).state = TaskRunning)
    (hm : (stepAt (s.tasks.getD ti default) m).2 = true)
    (hrole : (stepAt (s.tasks.getD ti default) m).1.role = r.role) :
    scopeTask (memberStart s t ti m).s r = scopeTask s r := by
  let T := s.tasks.getD ti default
  let V := memberView T m
  let S := (memberStart s t ti m).s
  have hids : S.tasks.map Task.id = s.tasks.map Task.id := map_id_set' (show V.id = T.id from rfl)
  have hPlan : CaseRules.NoPlanRows S ↔ CaseRules.NoPlanRows s := by
    rw [noPlanRows_ids, noPlanRows_ids, hids]
  change scopeTask S r = scopeTask s r
  rw [CaseRules.scopeTask_rule, CaseRules.scopeTask_rule]
  unfold CaseRules.scopeOf
  rw [propext hPlan]
  by_cases hp : CaseRules.NoPlanRows s
  · simp only [hp, ↓reduceIte]
  · simp only [hp, ↓reduceIte]
    by_cases he : r.task ≠ ""
    · simp only [he, ↓reduceIte]
    · simp only [he, ↓reduceIte]
      by_cases hc : r.claim = ""
      · let p := fun u : Task =>
          u.state == TaskRunning && (CaseRules.stepOf u u.«at»).any (fun step => step.role == r.role)
        have hv : p V = true := by
          have hsp := CaseRules.stepAt_rule V V.«at»
          have hb : (stepAt V V.«at»).2 = true := hm
          have hrole' : (stepAt V V.«at»).1.role = r.role := hrole
          rw [hsp] at hb hrole'
          cases hv' : CaseRules.stepOf V V.«at» with
          | none => simp [hv'] at hb
          | some step =>
            simp only [hv', Option.getD_some] at hrole'
            simp [p, hv', show V.state = TaskRunning from hr, hrole']
        have hKey : V.id = ((s.tasks.find? p).map Task.id).getD "" := by
          rw [show V.id = scopeTask s r from hid, CaseRules.scopeTask_rule, CaseRules.scopeOf]
          simpa only [hp, he, hc, ↓reduceIte]
        simpa only [hc, ↓reduceIte] using find_set_hit p Task.id "" V hv s.tasks ti hKey
      · simp only [hc, ↓reduceIte]
        have hRuns : S.runs = s.runs := rfl
        rw [hRuns]
        cases hh : CaseRules.highest s.runs (fun run => run.claim = r.claim)
        · let ph := fun u : Task => (u.state == TaskHeld || u.state == TaskHeldForChildren) &&
            (CaseRules.stepOf u u.«at»).any (fun step => step.role == r.role)
          let pm := fun u : Task => u.line.any (fun step => step.phase == Merging)
          have hHeld := find_set_map ph Task.id V s.tasks ti
            (by simp [ph, show V.state = TaskRunning from hr, hr]) rfl
          have hMerge := find_set_map pm Task.id V s.tasks ti rfl rfl
          change (match (S.tasks.find? ph) with
            | some u => some u.id
            | none => if r.ownClaim = true then (S.tasks.find? pm).map Task.id else none).getD "" =
            (match (s.tasks.find? ph) with
            | some u => some u.id
            | none => if r.ownClaim = true then (s.tasks.find? pm).map Task.id else none).getD ""
          change (S.tasks.find? ph).map Task.id = (s.tasks.find? ph).map Task.id at hHeld
          change (S.tasks.find? pm).map Task.id = (s.tasks.find? pm).map Task.id at hMerge
          cases hf : S.tasks.find? ph <;> cases hf' : s.tasks.find? ph <;>
            simp only [hf, hf', Option.map_some, Option.map_none, Option.some.injEq] at hHeld ⊢
          all_goals first | simp [hMerge] | contradiction | exact hHeld
        · rfl

private theorem groupMember_role {t : Task} {role : String} {m : Int64}
    (hm : groupMember t role = m) (h0 : m ≠ 0) : (stepAt t m).1.role = role := by
  unfold groupMember at hm
  cases hf : ((if t.wait != "" then wholeGroupOf t else groupOf t).find?
      fun p => (stepAt t p).1.role == role) with
  | none =>
    rw [hf] at hm
    exact (h0 hm.symm).elim
  | some p =>
    rw [hf, Option.getD_some] at hm
    subst m
    exact beq_iff_eq.mp (_root_.List.find?_some hf)

private theorem lateReview_member_read {s : State} {t : Core.Time} {r : Report} {ti : Nat} {m : Int64}
    (hm : reportMember s r = (ti, m)) (h0 : m ≠ 0) (hr : (s.tasks.getD ti default).state = TaskRunning)
    (hl : lateMemberReview s (s.tasks.getD ti default) m r = true) :
    let S := (memberStart s t ti m).s
    lateReviewReport S (Case.task S r) (Case.row S r) (Case.entry S r) r = true := by
  let T := s.tasks.getD ti default
  let V := memberView T m
  let S := (memberStart s t ti m).s
  have hf := reportMember_found hm h0
  have ⟨hi, _, hid⟩ := C5Frames.taskIndex_found (show (taskIndex s.tasks (scopeTask s r)).2 = true by rw [hf])
  rw [hf] at hi hid
  have hrole := groupMember_role (reportMember_place hm h0) h0
  have hLate := (Bool.and_eq_true_iff.mp hl).2
  have hp : isStepPlace T m = true := by
    have hx := hLate
    simp only [lateReviewReport, Bool.and_eq_true, and_assoc] at hx
    exact hx.2.2.2.2.2.2.1
  have hst := (isStepPlace_eq_true hp).1
  have hscope := memberStart_scopeTask (t := t) (ti := ti) (m := m) (r := r) hid hr hst hrole
  have hids : S.tasks.map Task.id = s.tasks.map Task.id := map_id_set' (show V.id = T.id from rfl)
  have htask : Case.task S r = V := by
    unfold Case.task Case.index
    rw [show scopeTask S r = scopeTask s r from hscope, C5Frames.taskIndex_ids hids, hf]
    exact getD_putTask_self hi _
  have hplace : Case.place S r = m := by
    unfold Case.place
    rw [htask]
    have hov : (stepAt V V.«at»).2 = true := hst
    have hor : (stepAt V V.«at»).1.role = r.role := hrole
    unfold rolePlace
    simp only [hov, hor, beq_self_eq_true, Bool.and_self, ↓reduceIte, Id.run_pure, Id.run_bind] <;> rfl
  have hEntry : Case.entry S r = (entryRun s.runs T.id m r.role).1 := by
    simp only [Case.entry, Case.entryOf, Case.entryAt, hplace, htask, beq_eq_false_iff_ne.mpr h0, Bool.false_eq_true,
      ↓reduceIte] <;> rfl
  have hRow : Case.row S r = rowAt s.rows T.id m r.role := by
    simp only [Case.row, hplace, htask, beq_eq_false_iff_ne.mpr h0, Bool.false_and, Bool.false_eq_true, ↓reduceIte] <;>
      rfl
  change lateReviewReport S (Case.task S r) (Case.row S r) (Case.entry S r) r = true
  rw [hEntry, hRow, htask]
  exact hLate

private def LateReportFinishes (s : State) (t : Core.Time) (r : Report) (g : GroupTake) (st : Stepping) : Prop :=
  ∃ q, PreG s t r (some g) q ∧ st = reportOn.settleOwed q

private theorem lateReport_ite {s : State} {t : Core.Time} {r : Report} {g : GroupTake} {p : Prop} [Decidable p]
    {a b : Id Stepping} (ha : LateReportFinishes s t r g a.run) (hb : LateReportFinishes s t r g b.run) :
    LateReportFinishes s t r g (if p then a else b).run := by
  split <;> assumption

private theorem lateReport_owed {s : State} {t : Core.Time} {r : Report} {g : GroupTake} {q : Stepping}
    (h : PreG s t r (some g) q) : LateReportFinishes s t r g (reportOn.settleOwed q) :=
  ⟨q, h, rfl⟩

set_option maxHeartbeats 1000000 in
/-- A late review that is taken only records or tells its report before owing the settle; it has no move to record. -/
private theorem lateReport_taken {s : State} {t : Core.Time} {r : Report} (g : GroupTake) (h : Taken s r)
    (hLate : lateReviewReport s (Case.task s r) (Case.row s r) (Case.entry s r) r = true) :
    LateReportFinishes s t r g (reportOn { s, effects := [], «at» := t, group := some g } r) := by
  obtain ⟨hJ, hR⟩ := h
  have f0 := Fresh.bools hJ.1.1.1.1
  obtain ⟨g1, g2, g3⟩ := OfTask.bools hJ.1.1
  obtain ⟨fw1, fw2⟩ := hJ.1.bools
  have fwk := OfTheWorker.bool hJ.1
  simp only [Case.worker] at fwk
  obtain ⟨l1, l2, l3, l4, l5, l6, l7, l8⟩ := RefusedLater.bools hR
  cases fc : Case.current s r
  · have hC : ¬ Current s r := by simp [Current, fc]
    have hlf := RefusedLater.left hR hC
    have hsite : site s r = stepOfRole (Case.task s r) r.role := by simp only [site, fc, Bool.false_eq_true, ↓reduceIte]
    rw [hsite] at l2
    simp only [Case.late, fc, Bool.false_and, Bool.not_false, Bool.true_and] at l3 l4 l7 l8
    simp (config := { zeta := false, zetaHave := false }) only [↓zetaData, ite_app, ite_app2, reportOn]
    simp only [↓ite_serves hJ.1.1.1, ↓ite_worker fw1 fw2, ↓ite_entry hJ.entry_bools, ↓ite_return l2,
      Bool.false_eq_true, ↓reduceIte, Bool.not_true, Bool.not_false, Bool.true_and, Bool.and_true,
      Bool.false_and, Bool.and_false, Bool.true_or, Bool.or_true, Bool.false_or, Bool.or_false,
      Bool.and_self, bne_self_eq_false, Option.isSome_some, Option.any_some, f0, g1, g2, g3, fc, l1, l3, l4, l5, l6,
      l7, l8, fwk, hlf]
    repeat' (with_reducible apply lateReport_ite)
    all_goals (with_reducible apply lateReport_owed)
    all_goals repeat' reach_g_step
    all_goals (apply PreG.base'; rfl)
  · have hsite : site s r = (Case.task s r).«at» := by simp only [site, fc, ↓reduceIte]
    rw [hsite] at l2
    simp only [Case.late, fc, Bool.true_and] at l3 l4 l7 l8
    simp (config := { zeta := false, zetaHave := false }) only [↓zetaData, ite_app, ite_app2, reportOn]
    simp only [↓ite_serves hJ.1.1.1, ↓ite_worker fw1 fw2, ↓ite_entry hJ.entry_bools, ↓ite_return l2,
      Bool.false_eq_true, ↓reduceIte, Bool.not_true, Bool.not_false, Bool.true_and, Bool.and_true,
      Bool.false_and, Bool.and_false, Bool.true_or, Bool.or_true, Bool.false_or, Bool.or_false,
      Bool.and_self, bne_self_eq_false, Option.isSome_some, Option.any_some, f0, g1, g2, g3, fc, l1, l3, l4, l5, l6,
      l7, l8, fwk, hLate]
    repeat' (with_reducible apply lateReport_ite)
    all_goals (with_reducible apply lateReport_owed)
    all_goals repeat' reach_g_step
    all_goals (apply PreG.base'; rfl)

/-- Looking at another place of a task already waiting for attestation moves neither its own start nor any occupant. -/
private theorem reviewPlace_keeps {st : Stepping} (h : ProgressEntry.Keeps P st) {i : Nat}
    (hi : i < st.s.tasks.length) (p : Int64)
    (hr : (st.s.tasks.getD i default).state = TaskRunning)
    (hw : (st.s.tasks.getD i default).wait = WaitAttestation)
    (hc : ((st.s.tasks.getD i default).id, p) ∈ P ∨
      ((stepAt (st.s.tasks.getD i default) p).2 = true ∧ st.s.attests = true ∧
        implements (st.s.tasks.getD i default) = false)) :
    ProgressEntry.Keeps P { st with
      s.tasks := putTask st.s.tasks i (memberView (st.s.tasks.getD i default) p) } := by
  let T := st.s.tasks.getD i default
  let V := memberView T p
  have hT : T ∈ st.s.tasks := Rows.getD_mem hi
  refine putTask_keeps h hi V rfl rfl rfl ?_ ?_ ?_ (fun x hx _ => hx) ?_
  · intro hI
    exact hI.2.1.2.2.2.2.1 T hT
  · intro hp
    have hn : TaskRunning ≠ TaskPassed := by decide
    exact (hn (hr.symm.trans hp)).elim
  · intro hI o ho hid
    obtain ⟨u, hu, hui, hoc⟩ := hI.2.2.2.2 o ho
    have he := C5Frames.eq_of_ids_nodup hI.1.1.1 hu hT (hui.trans hid)
    rw [he] at hoc
    rcases hoc with ⟨hIdle, -⟩ | ⟨-, hJoin⟩
    · exact ((by decide : WaitAttestation ≠ "") (hw.symm.trans hIdle.2)).elim
    · exact ((by decide : WaitAttestation ≠ WaitJoin) (hw.symm.trans hJoin)).elim
  · rcases hc with hP | ⟨hstep, hatt, hn⟩
    · exact Or.inl ⟨hP, fun hwa => (by decide : WaitAttestation ≠ WaitAgent) (hw.symm.trans hwa)⟩
    · right
      intro _
      exact carried_waitAttestation _ V hr hw hstep hatt fun he => by
        change implements T = true at he
        rw [hn] at he
        cases he

private theorem lateReview_input {s : State} {t : Core.Time} {r : Report} {ti : Nat} {m : Int64} (h : InvAt P s)
    (hm : reportMember s r = (ti, m)) (h0 : m ≠ 0)
    (hl : lateMemberReview s (s.tasks.getD ti default) m r = true) :
    ∃ hi : ti < s.tasks.length, (s.tasks.getD ti default).state = TaskRunning ∧
      (s.tasks.getD ti default).wait = WaitAttestation ∧ s.attests = true ∧
      implements (s.tasks.getD ti default) = false ∧ InvAt P (memberStart s t ti m).s := by
  have hf := reportMember_found hm h0
  have hfound : (taskIndex s.tasks (scopeTask s r)).2 = true := by rw [hf]
  have hi := (C5Frames.taskIndex_found hfound).1
  rw [hf] at hi
  have hr : (s.tasks.getD ti default).state = TaskRunning := by
    by_contra hn
    have hz : (reportMember s r).2 = 0 := by simp [reportMember, hf, hn]
    rw [hm] at hz
    exact h0 hz
  have hreview := (Bool.and_eq_true_iff.mp hl).2
  simp only [lateReviewReport, Bool.and_eq_true, Bool.not_eq_true', beq_iff_eq, and_assoc, memberView] at hreview
  obtain ⟨hatt, hImpl, -, -, -, -, hstep, hw, -⟩ := hreview
  let initial : Stepping := { s, effects := [], «at» := t, group := some { place := m } }
  have hK : ProgressEntry.Keeps P initial := Or.inr h
  have hK' := reviewPlace_keeps hK hi m hr hw (Or.inr ⟨(isStepPlace_eq_true hstep).1, hatt, hImpl⟩)
  exact ⟨hi, hr, hw, hatt, hImpl, hK'.invAt (fun _ he => (List.not_mem_nil he).elim)⟩

private theorem lateReview_restore_keeps (parts : Parts) {s : State} {t : Core.Time} {ti : Nat} {m : Int64}
    (h : InvAt P s) (hi : ti < s.tasks.length) (hr : (s.tasks.getD ti default).state = TaskRunning)
    (hw : (s.tasks.getD ti default).wait = WaitAttestation) (ha : s.attests = true)
    (hn : implements (s.tasks.getD ti default) = false) {q : Stepping} {settle : Bool}
    (hq : ProgressEntry.Keeps P q) (hg : q.group = some { place := m, settle })
    (hf : JoinFrame (memberStart s t ti m).s.tasks q.s.tasks) (hat : q.s.attests = s.attests) :
    IdsPositive (afterMemberReport q ti (s.tasks.getD ti default).«at» s.agentWaiters).effects →
      InvAt P (afterMemberReport q ti (s.tasks.getD ti default).«at» s.agentWaiters).s := by
  let T := s.tasks.getD ti default
  let V := q.s.tasks.getD ti default
  have hl : q.s.tasks.length = s.tasks.length := by
    have he := congrArg List.length hf
    simpa only [List.length_map, memberStart, putTask, List.length_set] using he
  have hqI : ti < q.s.tasks.length := by rw [hl]; exact hi
  have hv := hf.getD ti
  have hp : (memberStart s t ti m).s.tasks.getD ti default = memberView T m :=
    getD_putTask_self hi _
  rw [hp] at hv
  have hId : V.id = T.id := congrArg Task.id hv
  have hState : V.state = TaskRunning := (congrArg Task.state hv).trans hr
  have hWait : V.wait = WaitAttestation := (congrArg Task.wait hv).trans hw
  have hLine : V.line = T.line := congrArg Task.line hv
  have hImpl : implements V = false := by unfold implements; rw [hLine]; exact hn
  have hLoc : (V.id, T.«at») ∈ P ∨
      ((stepAt V T.«at»).2 = true ∧ q.s.attests = true ∧ implements V = false) := by
    by_cases hm : (T.id, T.«at») ∈ P
    · exact Or.inl (by rw [hId]; exact hm)
    · have hC := (h.2.2.1 T (Rows.getD_mem hi)).2.2 hm
      have hst : (stepAt T T.«at»).2 = true := by
        rcases hC.2.2.1 hr with he | ⟨-, he⟩
        · exact he
        · exact ((by decide : WaitAttestation ≠ "") (hw.symm.trans he)).elim
      exact Or.inr ⟨by rw [Rows.stepAt_congr hLine]; exact hst, hat.trans ha, hImpl⟩
  let cleared : Stepping := { q with group := none }
  have hclear : ProgressEntry.Keeps P cleared := hq.frame (by constructor <;> rfl) (grows_of_eq rfl rfl)
  have hR := reviewPlace_keeps hclear hqI T.«at» hState hWait hLoc
  let restored : Stepping := { cleared with s.tasks := putTask q.s.tasks ti (memberView V T.«at») }
  have hE : afterMemberReport q ti T.«at» s.agentWaiters = if settle then settleAttestations restored else restored := by
    unfold afterMemberReport
    rw [hg]
    rfl
  rw [hE]
  split
  · exact (parts.settle P restored hR).invAt
  · exact hR.invAt

private theorem lateReview_keepRead {s : State} {t : Core.Time} {r : Report} (m : Int64) (h : InvAt P s)
    (hown : ∀ o ∈ s.owed, o.role = r.role → (∃ x ∈ s.openRuns, x.task = o.task ∧ x.place = o.place ∧
      x.generation = s.generation) ∨ RefusedStart s o)
    (hLate : lateReviewReport s (Case.task s r) (Case.row s r) (Case.entry s r) r = true) :
    let q := reportOn { s, effects := [], «at» := t, group := some { place := m } } r
    ∃ settle, ProgressEntry.Keeps P q ∧ q.group = some { place := m, settle } := by
  let B : Stepping := { s, effects := [], «at» := t, group := some { place := m } }
  have hB : ProgressEntry.Keeps P B := Or.inr h
  change ∃ settle, ProgressEntry.Keeps P (reportOn B r) ∧ (reportOn B r).group = some { place := m, settle }
  have finish {q : Stepping} (hq : ProgressEntry.Keeps P q) (hg : q.group = some { place := m })
      (status : Int64) (code w : String) :
      ∃ settle, ProgressEntry.Keeps P (reportOn.fin q (refuse q status code w)) ∧
        (reportOn.fin q (refuse q status code w)).group = some { place := m, settle } :=
    ⟨false, keeps_emit hq _, hg⟩
  have spent (code w : String) :
      ∃ settle, ProgressEntry.Keeps P (reportOn.fin B (refuseSpent B r code w)) ∧
        (reportOn.fin B (refuseSpent B r code w)).group = some { place := m, settle } :=
    ⟨false, keeps_emit (keeps_spend hB r) _, rfl⟩
  rcases report_cases s r with hc | hc | hc | hc | hc | hc | hc | hc | hc | ⟨hJ, hRL⟩ | hc
  · rw [show reportOn B r = reportOn.fin B
      (refuse B 400 "INVALID_RETURN_TO" (invalidReturnToWords r.returnTo)) from reportOn_invalidReturnTo_fin hc]
    exact finish hB rfl _ _ _
  · obtain ⟨code, w, he⟩ := servesNoRun_shape_on (s := s) (t := t) (g := B.group)
      (T := s.tasks.getD (taskIndex s.tasks r.task).1 default) (r := r)
    change servesNoRun B (s.tasks.getD (taskIndex s.tasks r.task).1 default) r = refuse B 409 code w at he
    rw [show reportOn B r = reportOn.fin B (servesNoRun B (s.tasks.getD (taskIndex s.tasks r.task).1 default) r)
      from reportOn_noRun_fin hc, he]
    exact finish hB rfl _ _ _
  · obtain ⟨w, hw⟩ := reportOn_stale_fin (t := t) (g := B.group) hc
    change reportOn B r = reportOn.fin B (refuseSpent B r "HANDOFF_STALE_GENERATION" w) at hw
    rw [hw]
    exact spent _ _
  · obtain ⟨code, w, hw⟩ := reportOn_noTask_fin (t := t) (g := B.group) hc
    change reportOn B r = reportOn.fin B (refuseSpent B r code w) at hw
    rw [hw]
    exact spent _ _
  · obtain ⟨w, hw⟩ := reportOn_author_fin (t := t) (g := B.group) hc
    change reportOn B r = reportOn.fin B (refuse B 409 "HANDOFF_NOT_THE_STEPS_WORKER" w) at hw
    rw [hw]
    exact finish hB rfl _ _ _
  · obtain ⟨w, hw⟩ := reportOn_superseded_fin (t := t) (g := B.group) hc
    change reportOn B r = reportOn.fin B (refuse B 409 "HANDOFF_RUN_SUPERSEDED" w) at hw
    rw [hw]
    exact finish hB rfl _ _ _
  · obtain ⟨code, w, hw⟩ := reportOn_ahead_fin (t := t) (g := B.group) hc
    change reportOn B r = reportOn.fin B (refuse B 409 code w) at hw
    rw [hw]
    exact finish hB rfl _ _ _
  · let Q := if runsFreeAt s (Case.entry s r).task (Case.entry s r).place then
        if owes s.owed r.claim (Case.entry s r) then
          (emit B { (default : Effect) with kind := EffectOweEntry, owe := { staleOwe s r with resent := true } }).2
        else owe B EffectOweEntry (staleOwe s r)
      else B
    obtain ⟨w, hw⟩ := reportOn_behind_fin (t := t) (g := B.group) hc
    change reportOn B r = reportOn.fin Q (refuse Q 409 "HANDOFF_STALE_ENTRY" w) at hw
    rw [hw]
    have hg : Q.group = some { place := m } := by unfold Q; split <;> (try split) <;> rfl
    refine finish ?_ hg _ _ _
    unfold Q
    split
    · split
      · exact keeps_emit hB _
      · obtain ⟨hrun, -⟩ := entry_spec s r hc.1.2.2.1
        refine owe_keeps hB _ _ (int64_le_max_left (le_highestEntry hrun _ rfl)) ?_
        intro x hx h1 h2 h3 h4
        exact runsApart_of h x hx (Case.entry s r) hrun h1 h2 h3 h4
    · exact hB
  · obtain ⟨w, hw⟩ := reportOn_stalePlace_fin (t := t) (g := B.group) hc
    change reportOn B r = reportOn.fin B (refuse B 409 "HANDOFF_NOT_CURRENT_STEP" w) at hw
    rw [hw]
    exact finish hB rfl _ _ _
  · rcases reportOn_later_fin (t := t) (g := B.group) hJ hRL with ⟨code, w, hw⟩ | ⟨status, code, w, hw⟩
    · change reportOn B r = reportOn.fin B (refuseSpent B r code w) at hw
      rw [hw]
      exact spent _ _
    · change reportOn B r = reportOn.fin B (refuse B status code w) at hw
      rw [hw]
      exact finish hB rfl _ _ _
  · obtain ⟨q, hq, he⟩ := lateReport_taken (t := t) { place := m } hc hLate
    change reportOn B r = reportOn.settleOwed q at he
    rw [he]
    refine ⟨true, (pre_keeps h hown hq.pre).frame (by constructor <;> rfl) (grows_of_eq rfl rfl), ?_⟩
    simp only [reportOn.settleOwed, hq.group, Option.map_some]

theorem lateReview_invAt (parts : Parts) {s : State} {t : Core.Time} {r : Report} {ti : Nat} {m : Int64}
    (h : InvAt P s) (hown : ∀ o ∈ s.owed, o.role = r.role →
      (∃ x ∈ s.openRuns, x.task = o.task ∧ x.place = o.place ∧ x.generation = s.generation) ∨ RefusedStart s o)
    (hm : reportMember s r = (ti, m)) (h0 : m ≠ 0)
    (hl : lateMemberReview s (s.tasks.getD ti default) m r = true) :
    IdsPositive (afterMemberReport (reportOn (memberStart s t ti m) r) ti
      (s.tasks.getD ti default).«at» s.agentWaiters).effects →
      InvAt P (afterMemberReport (reportOn (memberStart s t ti m) r) ti
        (s.tasks.getD ti default).«at» s.agentWaiters).s := by
  obtain ⟨hi, hr, hw, ha, hn, hI⟩ := lateReview_input (t := t) h hm h0 hl
  have hLate := lateReview_member_read (t := t) hm h0 hr hl
  obtain ⟨settle, hK, hg⟩ := lateReview_keepRead (t := t) m hI hown hLate
  have hf := DoneOnly.reportOn_member_frame (memberStart s t ti m).s t r { place := m } rfl
  exact lateReview_restore_keeps (t := t) (m := m) parts h hi hr hw ha hn hK hg hf.1 hf.2

/-- info: 'Workflow.ProgressReport.lateReview_invAt' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms lateReview_invAt

/-- **A report keeps the invariant within a fact.** -/
theorem report_invAt (parts : Parts) {s : State} {t : Core.Time} {r : Report} (h : InvAt P s)
    (hown : ∀ o ∈ s.owed, o.role = r.role → (∃ x ∈ s.openRuns, x.task = o.task ∧ x.place = o.place ∧
      x.generation = s.generation) ∨ RefusedStart s o) (hp : IdsPositive (report s t r).2) :
    InvAt P (report s t r).1 := by
  refine report_by_member (fun out => IdsPositive out.2 → InvAt P out.1)
    (fun _ hp => reportOn_invAt parts h hown hp) ?_ ?_ hp
  · intro ti m hm h0 _
    by_cases hg : (decide (r.returnTo < 0) || r.serving == 0 || r.serving != s.generation ||
        r.generation != s.generation) = true
    · unfold lateMember
      rw [ite_eq_left hg]
      exact reportOn_invAt parts h hown
    · have hg' := Bool.eq_false_iff.mpr hg
      cases hReview : lateMemberReview s (s.tasks.getD ti default) m r
      · rw [lateMember_refuse hg' (by rw [reportMember_place hm h0]; exact hReview)]
        exact invAt_refuse (ProgressEntry.Keeps.start h)
      · rw [lateMember_review hm h0 hg' hReview]
        exact lateReview_invAt parts h hown hm h0 hReview
  · -- PROOF EXCEPTION (INFRA-3570 joins): t-progress-groups. A standing member's report can settle its group and
    -- start another group whose first member waits for its agent (`HeldChain.GH.reached`). `Carried` and `NextMove`
    -- need to read the other members' runs (`HeldChain.GH.cycle`).
    sorry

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

/--
info: 'Workflow.ProgressReport.report_invAt' depends on axioms: [propext, sorryAx, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms report_invAt
/--
info: 'Workflow.ProgressReport.reportKeeps_of' depends on axioms: [propext, sorryAx, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms reportKeeps_of

/-- The lemmas a report reads of the functions it calls (`ProgressEntryMoves`, `ProgressReportRound`,
`ProgressAttestPass`). -/
theorem parts : Parts :=
  ⟨fun _ _ _ c n w h hi hr hok => by
      simpa only [ite_self] using ProgressEntry.moveOn_keeps h hi (Or.inl ⟨hr, hok⟩) (fun _ hx _ => hx) c n w,
   fun _ _ _ _ c reason n w h hi hr hok hto => by
      simpa only [ite_self] using ProgressEntry.returnWork_keeps h hi ⟨hr, hok⟩ hto (fun _ hx _ => hx) c reason n w,
   fun _ _ _ row before at' c n w h hi hr hok => settleRound_keeps h hi hr hok row before at' c n w,
   fun _ st h => settleAttestations_keeps st h⟩

private theorem reportOn_invAt_no_joins {s : State} {t : Core.Time} {r : Report} (h : InvAt P s) (hj : NoJoinedLines s)
    (hown : ∀ o ∈ s.owed, o.role = r.role → (∃ x ∈ s.openRuns, x.task = o.task ∧ x.place = o.place ∧
      x.generation = s.generation) ∨ RefusedStart s o)
    (hp : IdsPositive (reportOn { s, effects := [], «at» := t } r).out.2) :
    InvAt P (reportOn { s, effects := [], «at» := t } r).out.1 := by
  refine reportOn_invAt_with h hown (fun hc hp => ?_) hp
  let K (st : Stepping) := ProgressEntry.Keeps P st ∧ NoJoinedLines st.s ∧ (st.s.tasks.map (·.id)).Nodup
  have hpre : ∀ st, Pre s t r st → K st := fun st hq =>
    ⟨pre_keeps h hown hq, hj.of_getD fun i => (kept_getD hq.kept i).2.1,
      by rw [hq.kept.ids]; exact invAt_nodup h⟩
  have hplain : ∀ st f, K st → K (emit st f).2 := fun _ f hx =>
    ⟨keeps_emit hx.1 f, hx.2⟩
  have hmove : Current s r → Moves s r → ∀ st c n w, Pre s t r st → K st →
      K (moveOn st (Case.index s r) c n w) := by
    intro _ hM st c n w hq hk
    obtain ⟨m1, m2, m3, -⟩ := moved_task hc hM hq
    have hf := DoneOnly.KeepsDone.moveOn (ti := Case.index s r) (c := c) (n := n) (w := w)
      (DoneOnly.KeepsDone.refl st hk.2.2) (DoneOnly.DoneBefore.self st.s _)
    have hm := moveOn_keeps_with hk.1 m1 (Or.inl ⟨m2, m3⟩) (fun _ hx _ => hx) c n w
      (Or.inl (hk.2.1.getD _))
    exact ⟨by simpa only [ite_self] using hm, noJoins_of_shapes hk.2.1 hf.shapes, hf.nodup⟩
  have hret : Current s r → Moves s r → ∀ st c reason n w, Pre s t r st → K st →
      K (returnWork st (Case.index s r) r.returnTo c reason n w) := by
    intro hC hM st c reason n w hq hk
    obtain ⟨m1, m2, m3, m4⟩ := moved_task hc hM hq
    have hf := DoneOnly.KeepsDone.returnWork (rt := r.returnTo) (c := c) (reason := reason) (n := n) (w := w)
      (DoneOnly.KeepsDone.refl st hk.2.2) m1
    have hr := returnWork_keeps_with hk.1 m1 ⟨m2, m3⟩
      (fun hr => stepAt_before m3 hr (by rw [m4]; exact returnTo_lt hc hC hr))
      (fun _ hx _ => hx) c reason n w (Or.inl hk.2.1)
    exact ⟨by simpa only [ite_self] using hr, noJoins_of_shapes hk.2.1 hf.shapes, hf.nodup⟩
  have hround : Current s r → Moves s r → ∀ st row before at' c n w, Pre s t r st → K st →
      K (settleRound st (Case.index s r) row before at' c n w) := by
    intro _ hM st row before at' c n w hq hk
    obtain ⟨m1, m2, m3, -⟩ := moved_task hc hM hq
    have hself : DoneOnly.NoNew st.s st := ⟨hk.2.2, rfl, rfl, fun _ hd => Or.inl hd⟩
    obtain ⟨a, ha, hb⟩ := DoneOnly.settleRound_reached
      (row := row) (before := before) (at' := at') (c := c) (n := n) (w := w) hself m1
    have hshape := hb.shapes.trans ha.2.2.1
    exact ⟨settleRound_keeps_no_joins hk.1 hk.2.1 m1 m2 m3 row before at' c n w, noJoins_of_shapes hk.2.1 hshape,
      by rw [DoneOnly.ids_of_shape hshape]; exact hk.2.2⟩
  obtain ⟨st, hK, hout⟩ := taken_keeps_of K hpre hplain hmove hret hround
    (fun st hk => settleAttestations_keeps_no_joins st hk.1 hk.2.1 hk.2.2) hc
  rw [hout] at hp ⊢
  exact hK.1.invAt hp

/-- A report on a plan with no joined steps keeps the progress invariant. -/
theorem reportKeeps_no_joins : EventKeepsNoJoins step EventReport := by
  intro e s P hk hj h hok hp
  have hstep : step s e = report s e.«at» e.report := by simp [step, hk]
  have hpend : pendAfter P e = P := by simp [pendAfter, hk, EventReport, EventAwaitAgent, EventSettleStart]
  have hg : grouped (Case.task s e.report) = false := grouped_no_joins _ (hj.getD (Case.index s e.report))
  rw [hpend, hstep, report_serial hg]
  rw [hstep, report_serial hg] at hp
  exact reportOn_invAt_no_joins h hj (eventOK_report hok hk) hp

/--
info: 'Workflow.ProgressReport.reportKeeps_no_joins' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms reportKeeps_no_joins

/-- **A report keeps the invariant within a fact** (INFRA-6532): `EventKeeps step EventReport`. -/
theorem reportKeeps : EventKeeps step EventReport := reportKeeps_of parts

/-- info: 'Workflow.ProgressReport.reportKeeps' depends on axioms: [propext, sorryAx, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms reportKeeps

end Workflow.ProgressReport


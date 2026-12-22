import Cores.Workflow.ProgressEntryMoves

/-!
# The review round keeps the invariant within a fact (`settleRound_keeps`)

`settleRound` (`Step.lean:655-689`) reads the round of the reviewer's completion. A rejection on work already on main
(`onMain`) tells the reviewer that the failure is main's (`tellRejection`) and passes the step: at a review step that
runs again at the merge (`reviewRerun`) it passes that rerun (`rerunPassed`), else the task moves on (`moveOn`). A
rejection that returns work writes the failing evidence (`rejectedAttestation`) and returns the task (`returnWork`, to
the step `returnPlace` names), at a rerun out of the merge's reruns first (`clearReruns`); one that returns nothing
tells the reviewer once (`tellRejection`, the clarification included). An approval passes a rerun (`rerunPassed`), or
writes the passing evidence (`approveAttestation`) and moves the task on (`moveOnWithApproval`), or waits. A stuck round tells the
owner and the reviewer, and writes the round's row or linked pull request (`tellStuckMergeState`, `stuckRound`). Each
exit that moves no task opens the round at the reviewer's completion (`roundOpens`, `openRound`: an effect and the
task's `round`, which the invariant does not read). Each write but the moves keeps every field the invariant reads
(`ProgressEntry.Fr`); the moves are `ProgressEntry`'s, of the round's task, which the writes before them leave as it
was. The return out of the merge's reruns holds the task exempt between the clear and the return
(`clearReruns_keepsEx`).

The pass of a rerun is the one move this module takes as a hypothesis (`settleRound_keeps`'s `hPass`): after the last
rerun of a task whose own pull request a person merged to main passes, no write of the report takes that merge, so the
task is idle at its merge with its pull request merged, no rerun owed and no close held, which `Carried` refuses until
the fact's settle takes the merge (S3OnMain to Main 2026-12-20; LEGION's yes at 22:11Z to `rerunPassed` taking the merge
there). Its lemma comes with that change of the copy.

The round's other writes that `C5Reach.ReachAt` reads are here too: the clear of the round's obligation
(`keeps_clearRound`), the end of the round's obligation (`fr_endRound`), and the return out of the merge's reruns at a
rerun's report (`keeps_rerunReturn`). A move off the merge reads that the task owes no rerun there: the round's moves
on and returns are off its review step's rerun, which at the merge is where its round stands (`roundStands`).
-/

namespace Workflow.ProgressReport

open Workflow Progress ProgressEntry

set_option linter.unusedSimpArgs false

theorem fr_evidenceOnly {a b : Stepping} (h : EvidenceOnly a b) : Fr a b := by
  obtain ⟨he, hs⟩ := h
  refine ⟨?_, ProgressEntry.grows_of_eq he (by rw [hs])⟩
  rw [hs]
  constructor <;> rfl

/-- One step of a frame by the last write of the stepping the goal names. -/
macro "fr_step" : tactic => `(tactic| first
  | exact Fr.refl _
  | with_reducible refine Fr.trans ?_ (fr_emit _ _)
  | with_reducible refine Fr.trans ?_ (fr_rows _ _)
  | with_reducible refine Fr.trans ?_ (fr_linked _ _)
  | with_reducible refine Fr.trans ?_ (fr_told _ _)
  | with_reducible refine Fr.trans ?_ (fr_evidence _ _))

theorem fr_tellReviewerOnce (st : Stepping) (t : Task) (row : Row) (other : Nat) (kind : String)
    (words : String → String → String) : Fr st (tellReviewerOnce st t row other kind words) := by
  unfold tellReviewerOnce
  dsimp only [Id.run, pure, bind]
  repeat' split
  all_goals repeat' fr_step

/-- The clarification asked of the reviewer writes its told record and a role message. -/
theorem fr_tellClarification (st : Stepping) (t : Task) (row : Row) (inputs : List String) :
    Fr st (tellClarification st t row inputs) := by
  unfold tellClarification
  dsimp only [Id.run, pure, bind]
  repeat' split
  all_goals repeat' fr_step

theorem fr_tellRejection (st : Stepping) (t : Task) (row : Row) (other : Nat) (by_ : String) :
    Fr st (tellRejection st t row other by_) := by
  unfold tellRejection
  split
  · split
    · split
      · exact fr_tellClarification _ _ _ _
      · exact Fr.refl _
    · exact fr_tellReviewerOnce _ _ _ _ _ _
  · exact Fr.refl _

theorem fr_tellStuckMergeState (st : Stepping) (t : Task) (row : Row) (rd : Round) (by_ : String) :
    Fr st (tellStuckMergeState st t row rd by_) := by
  unfold tellStuckMergeState
  dsimp only [Id.run, pure, bind]
  repeat' split
  all_goals repeat' fr_step

/-- A write of the rows, the linked pull requests, the told records and the evidence, which no part of the invariant
reads. -/
theorem fr_rec (a : Stepping) (rows : List Row) (linked : List PullRequest) (told : List Told) (ev : List Attestation) :
    Fr a { a with s.rows := rows, s.linked := linked, s.told := told, s.evidence := ev } :=
  ⟨by same_rfl, ProgressEntry.grows_of_eq rfl rfl⟩

theorem fr_ite {a x y : Stepping} {c : Prop} [Decidable c] (hx : Fr a x) (hy : Fr a y) :
    Fr a (if c then x else y) := by
  split
  · exact hx
  · exact hy

/-- `stuckRound` writes at most the round's row or linked pull request and tells the owner: a frame. Its body is a
choice of record writes of `st`, each at most followed by the owner's notice. -/
theorem fr_stuckRound (st : Stepping) (t : Task) (row : Row) (rd : Round) (by_ : String) :
    Fr st (stuckRound st t row rd by_) := by
  unfold stuckRound
  dsimp only [Id.run, pure, bind]
  repeat' (with_reducible apply fr_ite)
  all_goals first
    | with_reducible exact fr_rec _ _ _ _ _
    | with_reducible exact (fr_rec _ _ _ _ _).trans (fr_emit _ _)

/-- The round effect and its episode recorded as the task's `round`, which no part of the invariant reads. -/
theorem fr_openRound (st : Stepping) (ti : Nat) : Fr st (openRound st ti) := by
  unfold openRound
  dsimp only
  split
  · exact (fr_emit st (roundEffect st.s (st.s.tasks.getD ti default))).trans (fr_task _ ti _ rfl)
  · exact Fr.refl _

theorem fr_roundOpens (st : Stepping) (ti : Nat) (by_ : String) : Fr st (roundOpens st ti by_) := by
  unfold roundOpens
  split
  · exact fr_openRound st ti
  · exact Fr.refl _

/-- The completion's clear of the task's round obligation writes the task's `round` alone. -/
theorem fr_clearRound (st : Stepping) (ti : Nat) : Fr st (clearRound st ti).2 := by
  unfold clearRound
  split
  · exact Fr.refl _
  · exact fr_task st ti _ rfl

/-- The end of the round obligation: a moot, and the task's `round` cleared. -/
theorem fr_endRound (st : Stepping) (ti : Nat) : Fr st (endRound st ti) := by
  unfold endRound
  dsimp only
  split
  · exact (fr_emit _ _).trans (fr_task _ ti _ rfl)
  · exact Fr.refl _

theorem keeps_clearRound {P : List (String × Int64)} {st : Stepping} (h : ProgressEntry.Keeps P st) (ti : Nat) :
    ProgressEntry.Keeps P (clearRound st ti).2 := h.fr (fr_clearRound st ti)

/-- A frame keeps what the round's moves read of the task at each index. -/
theorem fr_moves {a b : Stepping} (f : Fr a b) {ti : Nat} (hi : ti < a.s.tasks.length)
    (hr : (a.s.tasks.getD ti default).state = TaskRunning)
    (hok : (stepAt (a.s.tasks.getD ti default) (a.s.tasks.getD ti default).«at»).2 = true) :
    ti < b.s.tasks.length ∧ (b.s.tasks.getD ti default).state = TaskRunning ∧
      (stepAt (b.s.tasks.getD ti default) (b.s.tasks.getD ti default).«at»).2 = true ∧
      standing (b.s.tasks.getD ti default) = standing (a.s.tasks.getD ti default) := by
  obtain ⟨-, hl, -, hat, hst, -⟩ := view_eq (view_getD f.1.tasks ti)
  refine ⟨by rw [length_of_view f.1.tasks]; exact hi, by rw [hst]; exact hr,
    by rw [hat, Rows.stepAt_congr hl]; exact hok, ?_⟩
  unfold standing
  rw [hst, hat, Rows.stepAt_congr hl]

/-! ## The return out of the merge's reruns -/

theorem stepAt_reruns (t : Task) (rr : List Int64) (p : Int64) : stepAt { t with reruns := rr } p = stepAt t p :=
  Rows.stepAt_congr rfl p

theorem getD_clearReruns {st : Stepping} {ti : Nat} (hi : ti < st.s.tasks.length) :
    (clearReruns st ti).s.tasks.getD ti default = { st.s.tasks.getD ti default with reruns := [] } :=
  getD_putTask_self hi

theorem length_clearReruns (st : Stepping) (ti : Nat) : (clearReruns st ti).s.tasks.length = st.s.tasks.length := by
  simp only [clearReruns, putTask, List.length_set]

/-- A held start of a task waiting for its agent at the start's place is valid whatever reruns the task owes: the
validity reads the reruns only through `rerunWaits`, past the task's own wait for its agent there. -/
theorem invalidAgentWait_reruns {a b : State} (hg : b.generation = a.generation) (ho : b.ownArchitect = a.ownArchitect)
    (hids : b.tasks.map (·.id) = a.tasks.map (·.id)) (w : AgentWaiter) (rr : List Int64)
    (ht : b.tasks.getD (taskIndex a.tasks w.task).1 default =
      { a.tasks.getD (taskIndex a.tasks w.task).1 default with reruns := rr })
    (hw : (a.tasks.getD (taskIndex a.tasks w.task).1 default).wait = WaitAgent)
    (hp : (a.tasks.getD (taskIndex a.tasks w.task).1 default).«at» = w.place) :
    invalidAgentWait b w = invalidAgentWait a w := by
  have hi : taskIndex b.tasks w.task = taskIndex a.tasks w.task := C5Frames.taskIndex_ids hids w.task
  have hs : ∀ p, stepAt (b.tasks.getD (taskIndex a.tasks w.task).1 default) p =
      stepAt (a.tasks.getD (taskIndex a.tasks w.task).1 default) p := fun p => by
    rw [ht]; exact stepAt_reruns _ _ p
  have hat : (b.tasks.getD (taskIndex a.tasks w.task).1 default).«at» =
      (a.tasks.getD (taskIndex a.tasks w.task).1 default).«at» := by rw [ht]
  have hst : (b.tasks.getD (taskIndex a.tasks w.task).1 default).state =
      (a.tasks.getD (taskIndex a.tasks w.task).1 default).state := by rw [ht]
  have hwb : (b.tasks.getD (taskIndex a.tasks w.task).1 default).wait = WaitAgent := by rw [ht]; exact hw
  have hr : (b.tasks.getD (taskIndex a.tasks w.task).1 default).ownersRetro =
      (a.tasks.getD (taskIndex a.tasks w.task).1 default).ownersRetro := by rw [ht]
  unfold invalidAgentWait claimOf rerunWaits
  simp only [hi, hg, ho, hat, hst, hwb, hw, hr, hs, hp, beq_self_eq_true, Bool.true_and, Bool.and_true, Bool.true_or]

/-- The reruns of the running task at `ti` cleared (`clearReruns`) keep the invariant with that task exempt at its place:
it keeps its state, wait, place and line, so its held start and its occupant's clause stand, and only its carried merge
clause may fail (a task idle at its merge whose own pull request merged to main owes no rerun after it). -/
theorem clearReruns_keepsEx {P : List (String × Int64)} {st : Stepping} (h : ProgressEntry.Keeps P st) {ti : Nat}
    (hi : ti < st.s.tasks.length) (hrun : (st.s.tasks.getD ti default).state = TaskRunning) :
    ProgressEntry.Keeps (((st.s.tasks.getD ti default).id, (st.s.tasks.getD ti default).«at») :: P)
      (clearReruns st ti) := by
  have hT : st.s.tasks.getD ti default ∈ st.s.tasks := getD_mem hi
  have h' : ProgressEntry.Keeps (((st.s.tasks.getD ti default).id, (st.s.tasks.getD ti default).«at») :: P) st :=
    h.mono fun x hx => List.mem_cons_of_mem _ hx
  refine h'.step (ProgressEntry.grows_of_eq rfl rfl) fun hI => Or.inr ?_
  have hc := (invAt_iff.mp hI).1
  have hN := hc.contract.nodup
  refine core_task (u := { st.s.tasks.getD ti default with reruns := [] }) hc hi rfl (by same_rfl) rfl rfl rfl
    (hc.noHolds.2.2.2.2.1 (st.s.tasks.getD ti default) hT) (fun hp => absurd (hrun.symm.trans hp) (by decide)) ?_
    (fun x hx _ => hx)
    (Or.inl ⟨List.mem_cons_self, ?_⟩) (Or.inr fun p hp => by simp at hp)
  · intro o ho hot
    obtain ⟨u, hu, huid, hcase⟩ := hc.occupants.2 o ho
    have he : u = st.s.tasks.getD ti default := C5Frames.eq_of_ids_nodup hN hu hT (huid.trans hot)
    rw [he] at hcase
    rcases hcase with ⟨hidle, hstp, -⟩ | ⟨hs, hw, -⟩
    · exact Or.inl ⟨hidle, by rw [stepAt_reruns]; exact hstp, fun w _ hcl => noRerun (Or.inr rfl) hcl.1⟩
    · exact Or.inr ⟨hs, hw, fun _ => rfl⟩
  · intro _ hwa
    obtain ⟨w, hw, h1, h2, h3, h4, h5, h6⟩ := heldStart_iff.mp (Ledger.waits hc.ledger _ hT hrun hwa)
    have hti : (taskIndex st.s.tasks w.task).1 = ti := by rw [h1, C5Frames.taskIndex_nodup hN hi]
    have hv : invalidAgentWait (clearReruns st ti).s w = invalidAgentWait st.s w :=
      invalidAgentWait_reruns (a := st.s) (b := (clearReruns st ti).s) rfl rfl
        (map_id_set' (l := st.s.tasks) (i := ti) rfl) w [] (by rw [hti]; exact getD_putTask_self hi)
        (by rw [hti]; exact hwa) (by rw [hti]; exact h2.symm)
    exact heldStart_iff.mpr ⟨w, hw, h1, h2, h3, h4, hv.trans h5, h6⟩

/-- The return out of the merge's reruns (`returnWork` after `clearReruns`, a rerun's failing report, `C5Reach.ReachAt`'s
`rerunReturn`) keeps the invariant: the cleared task is exempt between the clear and the return, and the return
discharges it (`returnWork_keeps`). -/
theorem keeps_rerunReturn {P : List (String × Int64)} {st : Stepping} (h : ProgressEntry.Keeps P st) {ti : Nat}
    (hi : ti < st.s.tasks.length)
    (hT : (st.s.tasks.getD ti default).state = TaskRunning ∧
      (stepAt (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at»).2 = true)
    {returnTo : Int64} (hto : 0 < returnTo → (stepAt (st.s.tasks.getD ti default) returnTo).2 = true)
    (c : Handoff) (reason : String) (n : Notice) (w : StepRecord) :
    ProgressEntry.Keeps P (returnWork (clearReruns st ti) ti returnTo c reason n w) := by
  have hg := getD_clearReruns (st := st) hi
  refine returnWork_keeps (clearReruns_keepsEx h hi hT.1) (by rw [length_clearReruns]; exact hi)
    ⟨by rw [hg]; exact hT.1, by rw [hg, stepAt_reruns]; exact hT.2⟩
    (fun hr => by rw [hg, stepAt_reruns]; exact hto hr) (fun _ => by rw [hg]; all_goals rfl) ?_ c reason n w
  intro x hx hne
  rcases List.mem_cons.mp hx with rfl | hx
  · exact (hne (by rw [hg])).elim
  · exact hx

/-! ## The pass of a rerun -/

/-- The pass of a stale step drops it from its task's reruns once the task's running agent is forgotten (the first
writes of `rerunPassed`, the forget read first, `forget_withTasks`): the task keeps its state, wait and places, and is
exempt at its place until what follows owes its next rerun or takes its merge. The task may wait at its merge (for its
attestation, or a sink's join: LEGION's A2), but not for its agent there; it stands at its merge (`hstand`), so the
reruns it keeps stand there (`RerunsAtMerge`). -/
theorem dropRerun_keepsEx {P : List (String × Int64)} {st : Stepping} (h : ProgressEntry.Keeps P st) {ti : Nat}
    (hi : ti < st.s.tasks.length) (hrun : (st.s.tasks.getD ti default).state = TaskRunning)
    (hw : (st.s.tasks.getD ti default).wait ≠ WaitAgent) (hstand : standing (st.s.tasks.getD ti default) = Merging) :
    ProgressEntry.Keeps (((st.s.tasks.getD ti default).id, (st.s.tasks.getD ti default).«at») :: P)
      { forgetRunningAgent st (st.s.tasks.getD ti default).id with
        s.tasks := putTask st.s.tasks ti { st.s.tasks.getD ti default with
          reruns := (st.s.tasks.getD ti default).reruns.drop 1 } } := by
  rcases h with hb | hI
  · exact Or.inl (hb.grows (ProgressEntry.grows_withTasks
      (ProgressEntry.grows_forgetRunningAgent st (st.s.tasks.getD ti default).id) _))
  have hc := (invAt_iff.mp hI).1
  have hT : st.s.tasks.getD ti default ∈ st.s.tasks := getD_mem hi
  have hgone := forgetRunningAgent_gone st (st.s.tasks.getD ti default).id hc.contract.parts.2.1 hc.occupants.1
  obtain ⟨ra, hra⟩ := forgetRunningAgent_eq st (st.s.tasks.getD ti default).id
  have hF : ProgressEntry.Keeps P { st with s.runningAgents := ra } := by
    rw [← hra]; exact forgetRunningAgent_keeps (Or.inr hI) _
  rw [hra] at hgone ⊢
  exact putTask_keeps (hF.mono fun x hx => List.mem_cons_of_mem _ hx) hi
    { st.s.tasks.getD ti default with reruns := (st.s.tasks.getD ti default).reruns.drop 1 } rfl rfl rfl
    (fun _ => hc.noHolds.2.2.2.2.1 (st.s.tasks.getD ti default) hT) (fun hp => absurd (hrun.symm.trans hp) (by decide))
    (fun _ o ho he => absurd he (hgone o ho)) (fun x hx _ => hx)
    (Or.inl ⟨List.mem_cons_self, hw⟩)
    (Or.inr fun p hp => by
      rw [stepAt_reruns]; exact hc.contract.rerunPlaces _ hT p (List.mem_of_mem_drop hp))
    (hE := fun _ => Or.inr fun _ => hstand)

/-! ## The round -/

set_option backward.split false in
/-- **The review round keeps the invariant within a fact**, from what `moveOn`, `returnWork` (its exemptions leaving
the list) and `rerunPassed` keep of the round's task, running at a step; at the pass of a rerun the task stands at its
merge (`reviewRerun`). Off its review step's rerun the task owes no rerun at its merge (`hmr`: there the round stands
only as that rerun, `roundStands`), so its moves on and returns leave no rerun off the merge. -/
private theorem settleRound_keeps_of_at (rt : Int64)
    (hMove : ∀ {P : List (String × Int64)} {st : Stepping} {ti : Nat}, ProgressEntry.Keeps P st → ti < st.s.tasks.length →
      (st.s.tasks.getD ti default).state = TaskRunning →
      (stepAt (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at»).2 = true →
      (standing (st.s.tasks.getD ti default) = Merging → (st.s.tasks.getD ti default).reruns = []) →
      ∀ c n w, ProgressEntry.Keeps P (moveOn st ti c n w))
    (hRet : ∀ {P Q : List (String × Int64)} {st : Stepping} {ti : Nat}, ProgressEntry.Keeps P st →
      ti < st.s.tasks.length → (st.s.tasks.getD ti default).state = TaskRunning →
      (stepAt (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at»).2 = true →
      (standing (st.s.tasks.getD ti default) = Merging → (st.s.tasks.getD ti default).reruns = []) →
      (∀ x ∈ P, x.1 ≠ (st.s.tasks.getD ti default).id → x ∈ Q) →
      (0 < rt → (stepAt (st.s.tasks.getD ti default) rt).2 = true) →
      ∀ c reason n w, ProgressEntry.Keeps Q (returnWork st ti rt c reason n w))
    (hPass : ∀ {P : List (String × Int64)} {st : Stepping} {ti : Nat}, ProgressEntry.Keeps P st →
      ti < st.s.tasks.length → (st.s.tasks.getD ti default).state = TaskRunning →
      (stepAt (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at»).2 = true →
      standing (st.s.tasks.getD ti default) = Merging →
      ∀ place w, ProgressEntry.Keeps P (rerunPassed st ti place w))
    {P : List (String × Int64)} {st : Stepping} {ti : Nat} (h : ProgressEntry.Keeps P st) (hi : ti < st.s.tasks.length)
    (hr : (st.s.tasks.getD ti default).state = TaskRunning)
    (hok : (stepAt (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at»).2 = true)
    (hmr : standing (st.s.tasks.getD ti default) = Merging → reviewRerun (st.s.tasks.getD ti default) = false →
      (st.s.tasks.getD ti default).reruns = [])
    (row : Row) (by_ : String) (at' : Core.Time) (c : Handoff) (n : Notice) (w : StepRecord)
    (hto : 0 < rt → (stepAt (st.s.tasks.getD ti default) rt).2 = true) :
    ProgressEntry.Keeps P (settleRound st ti row by_ at' c n w rt) := by
  have hstand : reviewRerun (st.s.tasks.getD ti default) = true → standing (st.s.tasks.getD ti default) = Merging := by
    intro hrr
    unfold reviewRerun at hrr
    simp only [Bool.and_eq_true, beq_iff_eq] at hrr
    exact hrr.1
  -- off its review step's rerun the task, in a frame of `st`, owes no rerun at its merge
  have hoff : ∀ X : Stepping, Fr st X → ¬ reviewRerun (st.s.tasks.getD ti default) = true →
      standing (X.s.tasks.getD ti default) = Merging → (X.s.tasks.getD ti default).reruns = [] := by
    intro X f hnr hm
    obtain ⟨-, -, -, m4⟩ := fr_moves f hi hr hok
    rw [(view_eq (view_getD f.1.tasks ti)).2.2.2.2.2.2.2.2.2.2]
    exact hmr (m4.symm.trans hm) (Bool.of_not_eq_true hnr)
  have htoFr (X : Stepping) (f : Fr st X) (hrt : 0 < rt) :
      (stepAt (X.s.tasks.getD ti default) rt).2 = true := by
    rw [Rows.stepAt_congr (view_eq (view_getD f.1.tasks ti)).2.1]
    exact hto hrt
  have hM : ∀ X : Stepping, Fr st X → ¬ reviewRerun (st.s.tasks.getD ti default) = true →
      ∀ c' n' w', ProgressEntry.Keeps P (moveOn X ti c' n' w') := by
    intro X f hnr c' n' w'
    obtain ⟨m1, m2, m3, -⟩ := fr_moves f hi hr hok
    exact hMove (h.fr f) m1 m2 m3 (hoff X f hnr) c' n' w'
  have hP : ∀ X : Stepping, Fr st X → standing (st.s.tasks.getD ti default) = Merging → ∀ place w',
      ProgressEntry.Keeps P (rerunPassed X ti place w') := by
    intro X f hs place w'
    obtain ⟨m1, m2, m3, m4⟩ := fr_moves f hi hr hok
    exact hPass (h.fr f) m1 m2 m3 (m4.trans hs) place w'
  have hRt : ∀ X : Stepping, Fr st X → ¬ reviewRerun (st.s.tasks.getD ti default) = true → ∀ reason,
      ProgressEntry.Keeps P (returnWork X ti rt c reason n w) := by
    intro X f hnr reason
    obtain ⟨m1, m2, m3, -⟩ := fr_moves f hi hr hok
    exact hRet (h.fr f) m1 m2 m3 (hoff X f hnr) (fun x hx _ => hx) (htoFr X f) c reason n w
  have hB : ∀ X : Stepping, Fr st X → ∀ reason,
      ProgressEntry.Keeps P (returnWork (clearReruns X ti) ti rt c reason n w) := by
    intro X f reason
    obtain ⟨m1, m2, m3, -⟩ := fr_moves f hi hr hok
    have hg := getD_clearReruns (st := X) m1
    refine hRet (clearReruns_keepsEx (h.fr f) m1 m2) (by rw [length_clearReruns]; exact m1) (by rw [hg]; exact m2)
      (by rw [hg, stepAt_reruns]; exact m3) (fun _ => by rw [hg]; all_goals rfl) ?_
      (fun hrt => by rw [hg, stepAt_reruns]; exact htoFr X f hrt) c reason n w
    intro x hx hne
    rcases List.mem_cons.mp hx with rfl | hx
    · exact (hne (by rw [hg])).elim
    · exact hx
  have frj := fr_evidenceOnly (rejectedAttestation_shape st (st.s.tasks.getD ti default) row).1
  have fra := fr_evidenceOnly (approveAttestation_shape st (st.s.tasks.getD ti default) row).1
  unfold settleRound tellStuck
  dsimp only [Id.run, pure, bind]
  generalize rejectedAttestation st (st.s.tasks.getD ti default) row = R at frj ⊢
  generalize approveAttestation st (st.s.tasks.getD ti default) row = A at fra ⊢
  obtain ⟨rb, R2⟩ := R
  obtain ⟨ab, A2⟩ := A
  dsimp only at frj fra ⊢
  repeat' split
  -- a rejection on work on main: the pass of its rerun, or the move on, after the reviewer is told
  · exact h.fr (fr_tellRejection _ _ _ _ _)
  · exact hP _ (fr_tellRejection _ _ _ _ _) (hstand ‹_›) _ _
  · exact hM _ (fr_tellRejection _ _ _ _ _) ‹_› _ _ _
  -- a rejection that returns nothing tells the reviewer; one that returns work returns the task, at a rerun out of the
  -- merge's reruns first
  · exact (h.fr frj).fr ((fr_tellRejection _ _ _ _ _).trans (fr_roundOpens _ _ _))
  · exact hB _ frj _
  · exact hRt _ frj ‹_› _
  -- an approval: wait, pass a rerun, or bind the approval and move on
  · exact (h.fr fra).fr (fr_roundOpens _ _ _)
  · exact hP _ fra (hstand ‹_›) _ _
  · obtain ⟨m1, m2, m3, -⟩ := fr_moves fra hi hr hok
    exact moveOnWithApproval_keeps (h.fr fra) m1 (Or.inl ⟨m2, m3⟩) (hoff _ fra ‹_›) (fun _ hx _ => hx) _ _ _ _ _
  · exact h.fr ((fr_tellStuckMergeState _ _ _ _ _).trans (fr_roundOpens _ _ _))
  · exact h.fr ((fr_stuckRound _ _ _ _ _).trans (fr_roundOpens _ _ _))
  · exact h.fr (fr_roundOpens _ _ _)

theorem settleRound_keeps_of
    (hMove : ∀ {P : List (String × Int64)} {st : Stepping} {ti : Nat}, ProgressEntry.Keeps P st → ti < st.s.tasks.length →
      (st.s.tasks.getD ti default).state = TaskRunning →
      (stepAt (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at»).2 = true →
      (standing (st.s.tasks.getD ti default) = Merging → (st.s.tasks.getD ti default).reruns = []) →
      ∀ c n w, ProgressEntry.Keeps P (moveOn st ti c n w))
    (hRet : ∀ {P Q : List (String × Int64)} {st : Stepping} {ti : Nat}, ProgressEntry.Keeps P st →
      ti < st.s.tasks.length → (st.s.tasks.getD ti default).state = TaskRunning →
      (stepAt (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at»).2 = true →
      (standing (st.s.tasks.getD ti default) = Merging → (st.s.tasks.getD ti default).reruns = []) →
      (∀ x ∈ P, x.1 ≠ (st.s.tasks.getD ti default).id → x ∈ Q) →
      ∀ c reason n w, ProgressEntry.Keeps Q (returnWork st ti 0 c reason n w))
    (hPass : ∀ {P : List (String × Int64)} {st : Stepping} {ti : Nat}, ProgressEntry.Keeps P st →
      ti < st.s.tasks.length → (st.s.tasks.getD ti default).state = TaskRunning →
      (stepAt (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at»).2 = true →
      standing (st.s.tasks.getD ti default) = Merging →
      ∀ place w, ProgressEntry.Keeps P (rerunPassed st ti place w))
    {P : List (String × Int64)} {st : Stepping} {ti : Nat} (h : ProgressEntry.Keeps P st) (hi : ti < st.s.tasks.length)
    (hr : (st.s.tasks.getD ti default).state = TaskRunning)
    (hok : (stepAt (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at»).2 = true)
    (hmr : standing (st.s.tasks.getD ti default) = Merging → reviewRerun (st.s.tasks.getD ti default) = false →
      (st.s.tasks.getD ti default).reruns = [])
    (row : Row) (by_ : String) (at' : Core.Time) (c : Handoff) (n : Notice) (w : StepRecord) :
    ProgressEntry.Keeps P (settleRound st ti row by_ at' c n w) :=
  settleRound_keeps_of_at 0 hMove (fun h hi hr hok hmr hPQ _ => hRet h hi hr hok hmr hPQ)
    hPass h hi hr hok hmr row by_ at' c n w (fun h0 => absurd h0 (by decide))

/-- info: 'Workflow.ProgressReport.settleRound_keeps_of' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms settleRound_keeps_of

/-- **The review round keeps the invariant within a fact**, given what the pass of a rerun keeps (`hPass`, the one move
not proved here; see the module's note): the moves on and the returns are `ProgressEntry`'s. Off its review step's
rerun the task owes no rerun at its merge (`hmr`), as where the round stands (`roundStands`). -/
theorem settleRound_keeps_at
    (hPass : ∀ {P : List (String × Int64)} {st : Stepping} {ti : Nat}, ProgressEntry.Keeps P st →
      ti < st.s.tasks.length → (st.s.tasks.getD ti default).state = TaskRunning →
      (stepAt (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at»).2 = true →
      standing (st.s.tasks.getD ti default) = Merging →
      ∀ place w, ProgressEntry.Keeps P (rerunPassed st ti place w))
    {P : List (String × Int64)} {st : Stepping} {ti : Nat} (h : ProgressEntry.Keeps P st)
    (hi : ti < st.s.tasks.length) (hr : (st.s.tasks.getD ti default).state = TaskRunning)
    (hok : (stepAt (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at»).2 = true)
    (hmr : standing (st.s.tasks.getD ti default) = Merging → reviewRerun (st.s.tasks.getD ti default) = false →
      (st.s.tasks.getD ti default).reruns = [])
    (row : Row) (by_ : String) (at' : Core.Time) (c : Handoff) (n : Notice) (w : StepRecord)
    (rt : Int64) (hto : 0 < rt → (stepAt (st.s.tasks.getD ti default) rt).2 = true) :
    ProgressEntry.Keeps P (settleRound st ti row by_ at' c n w rt) :=
  settleRound_keeps_of_at rt
    (fun h hi hr hok hmr c n w => moveOn_keeps h hi (Or.inl ⟨hr, hok⟩) hmr (fun _ hx _ => hx) c n w)
    (fun h hi hr hok hmr hPQ hto c reason n w =>
      returnWork_keeps h hi ⟨hr, hok⟩ hto hmr hPQ c reason n w)
    hPass h hi hr hok hmr row by_ at' c n w hto

theorem settleRound_keeps
    (hPass : ∀ {P : List (String × Int64)} {st : Stepping} {ti : Nat}, ProgressEntry.Keeps P st →
      ti < st.s.tasks.length → (st.s.tasks.getD ti default).state = TaskRunning →
      (stepAt (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at»).2 = true →
      standing (st.s.tasks.getD ti default) = Merging →
      ∀ place w, ProgressEntry.Keeps P (rerunPassed st ti place w))
    {P : List (String × Int64)} {st : Stepping} {ti : Nat} (h : ProgressEntry.Keeps P st)
    (hi : ti < st.s.tasks.length) (hr : (st.s.tasks.getD ti default).state = TaskRunning)
    (hok : (stepAt (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at»).2 = true)
    (hmr : standing (st.s.tasks.getD ti default) = Merging → reviewRerun (st.s.tasks.getD ti default) = false →
      (st.s.tasks.getD ti default).reruns = [])
    (row : Row) (by_ : String) (at' : Core.Time) (c : Handoff) (n : Notice) (w : StepRecord) :
    ProgressEntry.Keeps P (settleRound st ti row by_ at' c n w) :=
  settleRound_keeps_at hPass h hi hr hok hmr row by_ at' c n w 0 (fun h0 => absurd h0 (by decide))

/-- info: 'Workflow.ProgressReport.settleRound_keeps' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms settleRound_keeps

end Workflow.ProgressReport

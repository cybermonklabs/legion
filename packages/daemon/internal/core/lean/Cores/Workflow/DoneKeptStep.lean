import Cores.Workflow.DoneKeptWalk

/-!
# 7a(3) over every step and every run: on a plan that does not attest, a task is made done only past its last step

`unattested_done_past_last`: every event of the copy's `step`, from every state with distinct task ids, on a plan that
does not attest, makes a task done only where it stands past its last step (`DoneKept.UnattestedDonePastLast`). Each
event's output is a stepping the walk (`DoneKeptWalk.lean`) reaches from the input (`PastOut`): before a taken report
moves its task, rule 17 changes no task's place or state (`C5Reach.Pre.kept`), so the move's return reads its task as
the input holds it. `run_done_as_r7` is 7a(1) and 7a(3) at each step of every run.
-/

namespace Workflow

set_option linter.unusedSimpArgs false

open DoneOnly DoneKept

namespace DoneKept

/-- The input's stepping, the walk's reference. -/
abbrev ref (s : State) : Stepping := { s, effects := [], «at» := 0 }

/-- What the statement reads of a step's output: a stepping the walk reached from the input. -/
def PastOut (s : State) (out : State × List Effect) : Prop := ∃ x : Stepping, out.1 = x.s ∧ KeepsPast (ref s) x

theorem pastOut_of {s : State} {X : Stepping} (h : KeepsPast (ref s) X) : PastOut s (X.s, X.effects) := ⟨X, rfl, h⟩

theorem pastOut_same {s : State} (hN : (s.tasks.map (·.id)).Nodup) (E : List Effect) : PastOut s (s, E) :=
  ⟨{ s, effects := E, «at» := 0 }, rfl, KeepsPast.refl (ref s) hN⟩

/-- The statement, of an output the walk reached. -/
theorem pastLastAt_of {s : State} {out : State × List Effect} (h : PastOut s out) : PastLastAt s out := by
  intro ha T hT hd hU
  obtain ⟨x, hx, hk⟩ := h
  rw [hx] at hT
  obtain ⟨i, hi, rfl⟩ := List.getElem_of_mem hT
  have hgi : x.s.tasks.getD i default = x.s.tasks[i] := by
    rw [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hi, Option.getD_some]
  have hlen : i < s.tasks.length := by
    have := hk.2.2.1
    simp only [ref] at this
    omega
  have hsi : s.tasks.getD i default = s.tasks[i] := by
    rw [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hlen, Option.getD_some]
  obtain ⟨hsh, hT'⟩ := hk.task i
  simp only [ref, hgi, hsi] at hsh hT'
  rcases hT' hd with h1 | h1 | h1
  · exact absurd h1 (hU s.tasks[i] (List.getElem_mem hlen) (shape_eq hsh).1.symm)
  · rw [ha] at h1; exact absurd h1 (by decide)
  · exact h1

end DoneKept

open DoneKept

/-- A write of the task at `i` in the state it stood in keeps its state. -/
theorem put_state {l : List Task} {i : Nat} {u : Task} (hu : u.state = (l.getD i default).state) :
    ((putTask l i u).getD i default).state = (l.getD i default).state := by
  unfold putTask
  by_cases hi : i < l.length
  · rw [getD_set_self hi]; exact hu
  · rw [List.set_eq_of_length_le (by omega)]

theorem clearRound_state (x : Stepping) (i : Nat) :
    ((clearRound x i).s.tasks.getD i default).state = (x.s.tasks.getD i default).state :=
  put_state rfl

theorem clearReruns_state (x : Stepping) (i : Nat) :
    ((clearReruns x i).s.tasks.getD i default).state = (x.s.tasks.getD i default).state :=
  put_state rfl

theorem clearRound_length (x : Stepping) (i : Nat) : (clearRound x i).s.tasks.length = x.s.tasks.length := by
  simp only [Workflow.clearRound, putTask, List.length_set]

theorem clearReruns_length (x : Stepping) (i : Nat) : (clearReruns x i).s.tasks.length = x.s.tasks.length := by
  simp only [Workflow.clearReruns, putTask, List.length_set]

set_option maxHeartbeats 1000000 in
/-- A reviewer's round of the task at `ti`, which stands in the list: the writers of evidence keep the tasks, then the
move, the return (S3: out of the merge's reruns first at a rerun, `clearReruns`), the pass of a rerun (`rerunPassed`),
or a word to the owner; on work on main the reviewer is told first (`tellRejection`, which writes no task). A return on
a fact of GitHub that holds a passed input for a verifying holds the attester too (`waitVerifying`, a9cc8390), which
writes its wait alone. -/
theorem KeepsPast.settleRound {a x : Stepping} {ti : Nat} {row : Row} {by_ : String} {at' : Core.Time}
    {c : Handoff} {n : Notice} {w : StepRecord} (h : KeepsPast a x) (hti : ti < x.s.tasks.length)
    (hst : (x.s.tasks.getD ti default).state = TaskDone →
      (a.s.tasks.getD ti default).state = TaskDone ∨ a.s.attests = true) :
    KeepsPast a (settleRound x ti row by_ at' c n w) := by
  have hT : ∀ (y : Stepping) (o : Nat) (b : String), KeepsPast a y →
      KeepsPast a (tellRejection y (x.s.tasks.getD ti default) row o b) := fun y o b hy => by
    obtain ⟨⟨told, last, hs⟩, -, -⟩ := tellRejection_prompts y (x.s.tasks.getD ti default) row o b
    exact KeepsPast.same hy (by rw [hs]) (by rw [hs])
  unfold Workflow.settleRound
  dsimp only
  obtain ⟨⟨-, heR⟩, -⟩ := rejectedAttestation_shape x (x.s.tasks.getD ti default) row
  obtain ⟨⟨-, heA⟩, -⟩ := approveAttestation_shape x (x.s.tasks.getD ti default) row
  have htR : (rejectedAttestation x (x.s.tasks.getD ti default) row).2.s.tasks = x.s.tasks := by rw [heR]
  have hR : KeepsPast a (rejectedAttestation x (x.s.tasks.getD ti default) row).2 :=
    KeepsPast.same h htR (by rw [heR])
  have hA : KeepsPast a (approveAttestation x (x.s.tasks.getD ti default) row).2 :=
    KeepsPast.same h (by rw [heA]) (by rw [heA])
  have hti' : ti < (rejectedAttestation x (x.s.tasks.getD ti default) row).2.s.tasks.length := by
    rw [htR]; exact hti
  have hstR : ((rejectedAttestation x (x.s.tasks.getD ti default) row).2.s.tasks.getD ti default).state = TaskDone →
      (a.s.tasks.getD ti default).state = TaskDone ∨ a.s.attests = true := by
    rw [htR]; exact hst
  generalize rejectedAttestation x (x.s.tasks.getD ti default) row = R at hR hti' hstR ⊢
  generalize approveAttestation x (x.s.tasks.getD ti default) row = P at hA ⊢
  obtain ⟨rb, R2⟩ := R
  obtain ⟨pb, P2⟩ := P
  dsimp only at hR hti' hstR hA ⊢
  have hti'' : ti < (Workflow.clearReruns R2 ti).s.tasks.length := by rw [clearReruns_length]; exact hti'
  have hstC : ((Workflow.clearReruns R2 ti).s.tasks.getD ti default).state = TaskDone →
      (a.s.tasks.getD ti default).state = TaskDone ∨ a.s.attests = true := by
    rw [clearReruns_state]; exact hstR
  repeat' split
  all_goals first
    | exact hT x _ _ h
    | exact KeepsPast.rerunPassed (hT x _ _ h)
    | exact KeepsPast.moveOn (hT x _ _ h)
    | exact KeepsPast.roundOpens (hT R2 _ _ hR)
    | exact KeepsPast.returnWork (KeepsPast.clearReruns hR) hti'' hstC
    | exact KeepsPast.returnWork hR hti' hstR
    | exact KeepsPast.waitVerifying (KeepsPast.returnWork (KeepsPast.clearReruns hR) hti'' hstC)
    | exact KeepsPast.waitVerifying (KeepsPast.returnWork hR hti' hstR)
    | exact KeepsPast.rerunPassed h
    | exact KeepsPast.roundOpens hA
    | exact KeepsPast.moveOn hA
    | exact KeepsPast.roundOpens (KeepsPast.tellStuckMergeState h)
    | exact KeepsPast.roundOpens (KeepsPast.stuckRound h)
    | exact KeepsPast.roundOpens h

set_option maxHeartbeats 1000000 in
/-- S3: the round after a pull-request event: the row's deferral read, then the round settles where the task's round
stands (`settleRound`), or, where its step waits for a verifying (a9cc8390), no round settles and a read that ends the
deferral tells why the round is stuck (`tellStuck`), then its obligation ends where the round may no longer hold one
(`endRound`; CoreDeletions-2's 4acf7572 deleted the round's own read of GitHub's merge state). -/
theorem KeepsPast.roundAfter {a x : Stepping} {ti : Nat} {by_ : String} (h : KeepsPast a x)
    (hti : ti < x.s.tasks.length)
    (hst : (x.s.tasks.getD ti default).state = TaskDone →
      (a.s.tasks.getD ti default).state = TaskDone ∨ a.s.attests = true) :
    KeepsPast a (roundAfter x ti by_) := by
  have hT : ∀ y : Stepping, KeepsPast a y → KeepsPast a (Workflow.endRound y ti) :=
    fun _ hy => KeepsPast.endRound hy
  have hS : ∀ (y : Stepping) (t' : Task) (row' : Row) (r' : Round) (b : String), KeepsPast a y →
      KeepsPast a (Workflow.tellStuck y t' row' r' b) := fun y _ _ _ _ hy => by
    unfold Workflow.tellStuck
    split
    · exact KeepsPast.tellStuckMergeState hy
    · exact KeepsPast.stuckRound hy
  unfold Workflow.roundAfter
  dsimp only [Id.run]
  repeat' split
  all_goals first
    | exact hT _ (KeepsPast.settleRound h hti hst)
    | exact hT _ (KeepsPast.settleRound (KeepsPast.mk h rfl rfl) hti hst)
    | exact hT _ (hS _ _ _ _ _ h)
    | exact hT _ (hS _ _ _ _ _ (KeepsPast.mk h rfl rfl))
    | exact hT _ (KeepsPast.mk h rfl rfl)
    | exact hT _ h

/-- A lost worker's point (`keepLost`) writes the lost workers alone. -/
theorem KeepsPast.keepLost {a x : Stepping} {l : Option LostWorker} (h : KeepsPast a x) :
    KeepsPast a (keepLost x l) := by
  obtain ⟨lw, hk⟩ := S6Judge.keepLost_eq x l
  rw [hk]
  exact KeepsPast.mk h rfl rfl

namespace DoneKept

/-- Each task's place and state of a stepping whose `Places` are the input's. -/
theorem state_of_places {a b : List Task} (h : C5Reach.Places a = C5Reach.Places b) (i : Nat) :
    (a.getD i default).state = (b.getD i default).state := by
  have h1 := congrArg (fun l => l[i]?) h
  simp only [C5Reach.Places, List.getElem?_map] at h1
  rw [List.getD_eq_getElem?_getD, List.getD_eq_getElem?_getD]
  cases ha : a[i]? <;> cases hb : b[i]? <;> simp_all

/-- Rule 17 before a taken report moves its task: the walk from the input reaches it, each task in the input's
state. -/
theorem pre_past {s : State} {t : Core.Time} {r : Report} {st : Stepping} (hN : (s.tasks.map (·.id)).Nodup)
    (h : C5Reach.Pre s t r st) :
    KeepsPast (ref s) st ∧ ∀ i, (st.s.tasks.getD i default).state = (s.tasks.getD i default).state := by
  have hn := pre_noNew hN h
  have hk := C5Reach.Pre.kept h
  have hs : ∀ i, (st.s.tasks.getD i default).state = (s.tasks.getD i default).state := state_of_places hk.1
  exact ⟨⟨hN, hn.2.1, length_of_shape hn.2.2.1, fun i => ⟨getD_shape hn.2.2.1 i, fun hd => Or.inl ((hs i) ▸ hd)⟩⟩,
    hs⟩

/-- A taken report's stepping before the settle: what rule 17 writes, then at most one move of its own task, which
stands in the list (S3: the reviewer's round after the clear of the task's round obligation, the pass of a step that
runs again at the merge, the return out of the merge's reruns, and the round's wait on GitHub). -/
theorem reachAt_past {s : State} {t : Core.Time} {r : Report} {st : Stepping} (hN : (s.tasks.map (·.id)).Nodup)
    (hlt : Case.index s r < s.tasks.length) (h : C5Reach.ReachAt s t r st) : KeepsPast (ref s) st := by
  induction h with
  | pre hp => exact (pre_past hN hp).1
  | moveOn c n w hp => exact KeepsPast.moveOn (pre_past hN hp).1
  | returnWork c reason n w hp =>
    obtain ⟨hk, hs⟩ := pre_past hN hp
    exact KeepsPast.returnWork hk (by rw [hk.2.2.1]; exact hlt) fun hd => Or.inl ((hs _) ▸ hd)
  | settleRound row by_ at' c n w hp =>
    obtain ⟨hk, hs⟩ := pre_past hN hp
    exact KeepsPast.settleRound (KeepsPast.clearRound hk) (by rw [clearRound_length, hk.2.2.1]; exact hlt)
      fun hd => Or.inl (by rw [clearRound_state, hs] at hd; exact hd)
  | rerunPassed place w hp => exact KeepsPast.rerunPassed (pre_past hN hp).1
  | rerunReturn c reason n w hp =>
    obtain ⟨hk, hs⟩ := pre_past hN hp
    exact KeepsPast.returnWork (KeepsPast.clearReruns hk) (by rw [clearReruns_length, hk.2.2.1]; exact hlt)
      fun hd => Or.inl (by rw [clearReruns_state, hs] at hd; exact hd)
  | endRound _ ih => exact KeepsPast.endRound ih
  | plain f hq hr ih => exact KeepsPast.emit ih
  | ite _ _ iha ihb =>
    split
    · exact iha ‹_›
    · exact ihb ‹_›

/-- A stepping that keeps the input's plan and shapes (`KeepsDone`) and holds each task done only where a task of the
input of its id is done (`AllDoneIn`) holds it done only where the input holds it done. -/
theorem done_of_doneIn {s : State} {t : Core.Time} {y : Stepping} (hN : (s.tasks.map (·.id)).Nodup)
    (hk : KeepsDone { s, effects := [], «at» := t } y) (hd : AllDoneIn s.tasks y.s.tasks) (i : Nat)
    (hy : (y.s.tasks.getD i default).state = TaskDone) : (s.tasks.getD i default).state = TaskDone := by
  have hl : y.s.tasks.length = s.tasks.length := hk.2.2.2.1
  rcases Nat.lt_or_ge i y.s.tasks.length with hi | hi
  · have hmem : y.s.tasks.getD i default ∈ y.s.tasks := by
      rw [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hi, Option.getD_some]
      exact List.getElem_mem hi
    obtain ⟨U, hU, hid, hst⟩ := hd _ hmem hy
    have hix : i < s.tasks.length := by omega
    have hgi : s.tasks.getD i default = s.tasks[i] := by
      rw [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hix, Option.getD_some]
    have hsh : shape (y.s.tasks.getD i default) = shape (s.tasks.getD i default) := (hk.task i).1
    obtain ⟨j, hj, rfl⟩ := List.getElem_of_mem hU
    have heq : s.tasks[j].id = s.tasks[i].id := by
      rw [← hgi]; exact hid.trans (shape_eq hsh).1
    have hP := List.pairwise_iff_getElem.mp hN
    have hji : j = i := by
      rcases Nat.lt_trichotomy j i with hlt | h' | hlt
      · exact ((hP j i (by simpa using hj) (by simpa using hix) hlt) (by simpa using heq)).elim
      · exact h'
      · exact ((hP i j (by simpa using hix) (by simpa using hj) hlt) (by simpa using heq.symm)).elim
    subst hji
    rw [hgi]
    exact hst
  · rw [List.getD_eq_getElem?_getD, List.getElem?_eq_none hi, Option.getD_none] at hy
    exact absurd hy (by decide)

/-- Such a stepping is one the walk from the input reaches. -/
theorem past_of_doneIn {s : State} {t : Core.Time} {y : Stepping} (hN : (s.tasks.map (·.id)).Nodup)
    (hk : KeepsDone { s, effects := [], «at» := t } y) (hd : AllDoneIn s.tasks y.s.tasks) : KeepsPast (ref s) y :=
  ⟨hN, hk.2.1, hk.2.2.2.1, fun i => ⟨(hk.task i).1, fun hy => Or.inl (done_of_doneIn hN hk hd i hy)⟩⟩

/-! ## The events -/

theorem pastOut_keeps {s : State} {X : Stepping} (h : KeepsPast (ref s) X) : PastOut s (X.s, X.effects) :=
  pastOut_of h

theorem pastOut_refuse {s : State} {X : Stepping} {status : Int64} {code w : String} {unspent : Bool}
    (h : KeepsPast (ref s) X) : PastOut s (refuse X status code w unspent) :=
  pastOut_keeps (KeepsPast.emit
    (f := { (default : Effect) with kind := EffectRefuse, refuse := { status, code, words := w, unspent } }) h)

theorem pastOut_refuseSpent {s : State} {X : Stepping} {r : Report} {code w : String} (h : KeepsPast (ref s) X) :
    PastOut s (refuseSpent X r code w) :=
  pastOut_refuse (KeepsPast.spend h)

theorem pastOut_report (s : State) (t : Core.Time) (r : Report) (hN : (s.tasks.map (·.id)).Nodup) :
    PastOut s (report s t r) := by
  have hk : KeepsPast (ref s) { s, effects := [], «at» := t } := KeepsPast.refl _ hN
  rcases report_cases s r with h | h | h | h | h | h | h | h | h | ⟨hJ, hRL⟩ | h
  · rw [report_invalidReturnTo h]
    exact pastOut_refuse hk
  · rw [report_noRun h]
    obtain ⟨code, w, h1⟩ :=
      servesNoRun_shape (s := s) (t := t) (T := s.tasks.getD (taskIndex s.tasks r.task).1 default) (r := r)
    rw [h1]
    exact pastOut_refuse hk
  · obtain ⟨w, hw⟩ := report_stale (t := t) h
    rw [hw]
    exact pastOut_refuseSpent hk
  · obtain ⟨code, w, hw⟩ := report_noTask (t := t) h
    rw [hw]
    exact pastOut_refuseSpent hk
  · obtain ⟨w, hw⟩ := report_author (t := t) h
    rw [hw]
    exact pastOut_refuse hk
  · obtain ⟨w, hw⟩ := report_superseded (t := t) h
    rw [hw]
    exact pastOut_refuse hk
  · obtain ⟨code, w, hw⟩ := report_ahead (t := t) h
    rw [hw]
    exact pastOut_refuse hk
  · obtain ⟨w, hw⟩ := report_behind (t := t) h
    rw [hw]
    exact pastOut_refuse (kp_ite (kp_ite (KeepsPast.emit hk) (KeepsPast.owe hk)) hk)
  · obtain ⟨w, hw⟩ := report_stalePlace (t := t) h
    rw [hw]
    exact pastOut_refuse hk
  · rcases report_later (t := t) hJ hRL with ⟨code, w, hw⟩ | ⟨status, code, w, hw⟩
    · rw [hw]
      exact pastOut_refuseSpent hk
    · rw [hw]
      exact pastOut_refuse hk
  · obtain ⟨st, hR, hout⟩ := C5Reach.report_takenAt (t := t) h
    rw [hout]
    exact pastOut_of (KeepsPast.settleAttestations
      (reachAt_past hN (C5Frames.taskIndex_found (OfTask.bools h.1.1.1).2.1).1 hR))

/-- The implementing gate's own event: the task's own pull request takes the place of the state's (`gatePull`); off
implementing the merger is told (`tellMerger`, which writes no task); at implementing the implementer's record moves
the task it names on, or ends its hold (`endHold`, `applyOnMain`). -/
theorem pastOut_pullRequestEvent (s : State) (t : Core.Time) (p : PullRequestEvent)
    (hN : (s.tasks.map (·.id)).Nodup) : PastOut s (pullRequestEvent s t p) := by
  have ha : KeepsPast (ref s) { s := { s with pullRequest := gatePull s.pullRequest p }, effects := [], «at» := t } :=
    KeepsPast.mk (KeepsPast.refl (ref s) hN) rfl rfl
  unfold pullRequestEvent
  simp (config := { zeta := false, zetaHave := false }) only [↓zetaData, ↓pairMatch, ite_app, ite_app2, Id.run_pure,
    Id.run_bind]
  -- `split` on the expanded event exceeds `simp`'s steps with the stepping written out; name it first.
  generalize hst : ({ s := { s with pullRequest := gatePull s.pullRequest p }, effects := [], «at» := t } :
    Stepping) = st0
  repeat' split
  all_goals subst hst
  all_goals (try dsimp only)
  all_goals first
    | exact pastOut_same hN []
    | exact ⟨_, rfl, ha⟩
    | (refine pastOut_keeps (X := _) ?_
       repeat' kp_step
       all_goals exact (C5Frames.taskIndex_found (l := s.tasks) (id := p.task) (by simp_all)).1)

/-- S3: the widened `pull_request` event: nothing at a fact only the round reads where no round stands or is held
(`roundOnly`), else the review event or the change, which make no task done (`din_reviewOn`, `din_changeOn`), then the
round, which a passed task on main skips (`roundEvent`'s guard, LEGION 2026-12-17 22:52Z). -/
theorem pastOut_roundEvent (s : State) (t : Core.Time) (p : PullRequestEvent) (hN : (s.tasks.map (·.id)).Nodup) :
    PastOut s (roundEvent s t p) := by
  have hk0 : KeepsDone { s, effects := [], «at» := t } { s, effects := [], «at» := t } := KeepsDone.refl _ hN
  unfold roundEvent
  simp (config := { zeta := false, zetaHave := false }) only [↓zetaData, ↓pairMatch, Id.run_pure, Id.run_bind]
  split
  · exact pastOut_same hN []
  · rename_i hf
    have hfound : (taskIndex s.tasks p.task).2 = true := by simpa using hf
    have hti : (taskIndex s.tasks p.task).1 < s.tasks.length := (taskIndex_found_proof hfound).1
    split
    · exact pastOut_same hN []
    split
    · exact pastOut_pullRequestEvent _ _ _ hN
    · try dsimp only
      have hY : ∀ Y : Stepping, KeepsDone { s, effects := [], «at» := t } Y → AllDoneIn s.tasks Y.s.tasks →
          ∀ by_ (c : Prop) [Decidable c],
          PastOut s ((if c then Y else roundAfter Y (taskIndex s.tasks p.task).1 by_).s,
            (if c then Y else roundAfter Y (taskIndex s.tasks p.task).1 by_).effects) :=
        fun Y hk hd by_ c _ => by
          have hP : KeepsPast (ref s) Y := past_of_doneIn hN hk hd
          split
          · exact pastOut_of hP
          · exact pastOut_of (KeepsPast.roundAfter hP (by rw [hk.2.2.2.1]; exact hti)
              fun hy => Or.inl (done_of_doneIn hN hk hd _ hy))
      apply hY
      · split
        · exact KeepsDone.reviewOn hk0 hti
        · exact KeepsDone.changeOn hk0
      · split
        · exact din_reviewOn (AllDoneIn.refl _)
        · exact din_changeOn (AllDoneIn.refl _)

/-- Go's `Step` at a `pull_request` event: the implementing gate's own event, or the widened one (S3). -/
theorem pastOut_pullRequestStep (s : State) (t : Core.Time) (p : PullRequestEvent)
    (hN : (s.tasks.map (·.id)).Nodup) : PastOut s (pullRequestStep s t p) := by
  unfold pullRequestStep
  split
  · exact pastOut_pullRequestEvent _ _ _ hN
  · exact pastOut_roundEvent _ _ _ hN

set_option maxHeartbeats 1000000 in
/-- One start pass keeps the walk: the old start loop of `agentAvailable`, pass by pass. -/
theorem _root_.Workflow.KeepsPast.startPass {a x : Stepping} {g : Int64} {p : Option WorkPoint}
    (h : KeepsPast a x) : KeepsPast a (startPass x g p) := by
  unfold Workflow.startPass
  simp only [Id.run_bind, id_bind, id_pure, id_run]
  repeat' kp_step

/-- The start passes (`startPasses`, LEGION 2026-12-19 11:23:24Z) keep the walk; `kp_step` takes them by this lemma. -/
theorem _root_.Workflow.KeepsPast.startPasses {a x : Stepping} {g : Int64} {p : Option WorkPoint} {n : Nat}
    (h : KeepsPast a x) : KeepsPast a (startPasses g p n x) :=
  StartPasses.startPasses_induct (P := KeepsPast a) g p (fun _ hy => KeepsPast.startPass hy) n x h

set_option maxHeartbeats 1000000 in
theorem pastOut_agentAvailable (s : State) (at_ : Core.Time) (g : Int64) (point : Option WorkPoint)
    (hN : (s.tasks.map (·.id)).Nodup) : PastOut s (agentAvailable s at_ g point) := by
  have ha : KeepsPast (ref s) { s, effects := [], «at» := at_ } := KeepsPast.refl _ hN
  unfold agentAvailable
  split
  · exact pastOut_same hN []
  · simp only [Id.run_bind, id_bind, id_pure, id_run]
    repeat' split
    all_goals first
      | exact pastOut_same hN []
      | (refine pastOut_keeps (X := _) ?_
         repeat' kp_step)

/-- An `AwaitAgent` changes nothing, owes its start at once (`enterReady`), or holds it in a wait (`waitAgent`):
`AwaitAgentRepeat.awaitAgent_cases`. -/
theorem pastOut_awaitAgent (s : State) (t : Core.Time) (start : Owe) (hN : (s.tasks.map (·.id)).Nodup) :
    PastOut s (awaitAgent s t start) := by
  have hE : ∀ ti, taskIndex s.tasks start.task = (ti, true) →
      EnterPast { s, effects := [], «at» := t } (s.tasks.getD ti default) := fun ti hti => by
    have h := EnterPast.fresh_ref (E := []) (t := t) hN start.task
    rwa [hti] at h
  rcases AwaitAgentRepeat.awaitAgent_cases s t start with h | ⟨ti, stp, hT, -, -, h⟩ | ⟨ti, stp, since, hT, -, h⟩ <;>
    rw [h]
  · exact pastOut_same hN []
  · exact pastOut_keeps (KeepsPast.enterReady (KeepsPast.refl _ hN) (hE ti hT.1))
  · exact pastOut_keeps (KeepsPast.waitAgent
      (KeepsPast.forgetRunningAgent (KeepsPast.mootOwed (KeepsPast.refl _ hN))) (hE ti hT.1))

/-- A move back of the task at `ti`, which stands in the list and is not done: written at an earlier place, its wait
cleared and its count raised, in its state, then entered there. -/
theorem KeepsPast.moveBack {a x : Stepping} {ti : Nat} {target : Int64} {reason : String} {n : Notice}
    {w : StepRecord} (h : KeepsPast a x) (hti : ti < x.s.tasks.length)
    (hnd : (x.s.tasks.getD ti default).state ≠ TaskDone) : KeepsPast a (moveBack x ti target reason n w) := by
  have hT : TaskPast a.s ti { x.s.tasks.getD ti default with
      wait := "", «at» := target, pass := (x.s.tasks.getD ti default).pass + 1 } :=
    TaskPast.notDone (h.task ti) rfl hnd
  have hP : KeepsPast a { x with s.tasks := putTask x.s.tasks ti { x.s.tasks.getD ti default with
      wait := "", «at» := target, pass := (x.s.tasks.getD ti default).pass + 1 } } :=
    KeepsPast.put h rfl rfl hT
  have hE : EnterPast a { x.s.tasks.getD ti default with
      wait := "", «at» := target, pass := (x.s.tasks.getD ti default).pass + 1 } :=
    EnterPast.notDone (KeepsPast.fresh_at h hti) rfl hnd
  unfold Workflow.moveBack
  exact KeepsPast.emit (KeepsPast.enter hP hE)

/-- A move back makes no task done: its refusal writes none, and its move enters a running task at an earlier place. -/
theorem pastOut_backward (s : State) (t : Core.Time) (b : Backward) (hN : (s.tasks.map (·.id)).Nodup) :
    PastOut s (backward s t b) := by
  have hk : KeepsPast (ref s) { s, effects := [], «at» := t } := KeepsPast.refl _ hN
  unfold backward
  split
  · exact pastOut_refuse hk
  · rename_i ti target hj
    have hM := S6Judge.backwardJudge_applied hj
    have hnd : (s.tasks.getD ti default).state ≠ TaskDone := by rw [hM.running]; decide
    refine pastOut_keeps ?_
    unfold applyBackward
    dsimp only
    refine kp_ite ?_ (KeepsPast.emit ?_) <;> refine KeepsPast.moveBack ?_ ?_ ?_ <;> split
    all_goals first
      | exact KeepsPast.emit (KeepsPast.mk hk rfl rfl)
      | exact KeepsPast.mk hk rfl rfl
      | (rw [emit_eq]; exact hM.index)
      | exact hM.index
      | (rw [emit_eq]; exact hnd)
      | exact hnd

/-- What a retry's or a lost worker's decision does makes no task done: a start held again sets only its task's
wait, a start held for the children writes its task awaiting them, a step entered enters a running task as a move's
entry does, and an owe, a re-send or the notice of a stop writes no task. -/
theorem pastOut_restartOut (s : State) (t : Core.Time) (j : Restart) (hN : (s.tasks.map (·.id)).Nodup)
    (hrh : ∀ ti start since, j = .rehold ti start since → ti < s.tasks.length)
    (hen : ∀ ti fresh reason, j = .enter ti fresh reason → ti < s.tasks.length) :
    PastOut s (restartOut s t j) := by
  have hk : KeepsPast (ref s) { s, effects := [], «at» := t } := KeepsPast.refl _ hN
  cases j with
  | refused status code words => exact pastOut_refuse hk
  | nothing => exact pastOut_same hN []
  | rehold ti start since =>
    exact pastOut_keeps (KeepsPast.waitAgent (KeepsPast.forgetRunningAgent (KeepsPast.mootOwed hk))
      (KeepsPast.fresh_at hk (hrh ti start since rfl)))
  | reowe o lost =>
    rw [S6Judge.restartOut_reowe_eq]
    exact pastOut_keeps (KeepsPast.owe (KeepsPast.keepLost hk))
  | resend o => exact pastOut_keeps (KeepsPast.emit hk)
  | enter ti fresh reason =>
    rw [S6Judge.restartOut_enter_eq]
    exact pastOut_keeps (KeepsPast.enter hk (KeepsPast.fresh_at hk (hen ti fresh reason rfl)))
  | stopped o lost limit =>
    rw [S6Judge.restartOut_stopped_eq]
    exact pastOut_keeps (KeepsPast.emit (KeepsPast.keepLost hk))
  | awaitChildren ti reason =>
    rw [S6Judge.restartOut_awaitChildren_eq]
    exact pastOut_keeps (KeepsPast.awaitChildren hk (hk.task ti))

/-- Every step of the copy, from a state with distinct task ids, writes a stepping the walk reaches. -/
theorem step_pastOut (s : State) (e : Event) (hN : (s.tasks.map (·.id)).Nodup) : PastOut s (step s e) := by
  unfold step
  by_cases h1 : (e.kind == EventReport) = true
  · simp only [h1, ↓reduceIte]
    exact pastOut_report _ _ _ hN
  by_cases h2 : (e.kind == EventDelivered) = true
  · simp only [h1, h2, Bool.false_eq_true, ↓reduceIte]
    exact pastOut_keeps (KeepsPast.closeOwed (KeepsPast.refl _ hN))
  by_cases h3 : (e.kind == EventPullRequest) = true
  · simp only [h1, h2, h3, Bool.false_eq_true, ↓reduceIte]
    exact pastOut_pullRequestStep _ _ _ hN
  by_cases h4 : (e.kind == EventAgentAvailable) = true
  · simp only [h1, h2, h3, h4, Bool.false_eq_true, ↓reduceIte]
    exact pastOut_agentAvailable _ _ _ _ hN
  by_cases h7 : (e.kind == EventAwaitAgent) = true
  · simp only [h1, h2, h3, h4, h7, Bool.false_eq_true, ↓reduceIte]
    exact pastOut_awaitAgent _ _ _ hN
  by_cases h8 : (e.kind == EventSettle) = true
  · simp only [h1, h2, h3, h4, h7, h8, Bool.false_eq_true, ↓reduceIte]
    unfold settle
    exact pastOut_keeps (KeepsPast.returnLacking (Rows.oweCarriedReruns_induct _ (KeepsPast.joinCarried
      (KeepsPast.releaseHeldRetro (KeepsPast.endOverRuns (KeepsPast.settleAttestations
        (KeepsPast.releaseVerifying (KeepsPast.refl _ hN))))))
      (fun _ _ _ hx => KeepsPast.oweRerun hx)))
  by_cases h9 : (e.kind == EventSettleStart) = true
  · simp only [h1, h2, h3, h4, h7, h8, h9, Bool.false_eq_true, ↓reduceIte]
    unfold settleStart
    exact pastOut_keeps (KeepsPast.endOverRuns (KeepsPast.refl _ hN))
  by_cases h6 : (e.kind == EventWorkPoint && e.point.kind == "start") = true
  · simp only [h1, h2, h3, h4, h7, h8, h9, h6, Bool.false_eq_true, ↓reduceIte]
    exact pastOut_agentAvailable _ _ _ _ hN
  by_cases h10 : (e.kind == EventBackward) = true
  · simp only [h1, h2, h3, h4, h7, h8, h9, h6, h10, Bool.false_eq_true, ↓reduceIte]
    exact pastOut_backward _ _ _ hN
  by_cases h11 : (e.kind == EventRetry) = true
  · simp only [h1, h2, h3, h4, h7, h8, h9, h6, h10, h11, Bool.false_eq_true, ↓reduceIte]
    exact pastOut_restartOut _ _ _ hN (fun _ _ _ hj => (S6Judge.retryJudge_rehold hj).index)
      (fun _ _ _ hj => (S6Judge.retryJudge_enter hj).index)
  by_cases h12 : (e.kind == EventWorkerLost) = true
  · simp only [h1, h2, h3, h4, h7, h8, h9, h6, h10, h11, h12, Bool.false_eq_true, ↓reduceIte]
    exact pastOut_restartOut _ _ _ hN
      (fun _ _ _ hj => by exact absurd hj (S6Judge.workerLostJudge_ne_rehold _ _ _ _ _ _))
      (fun _ _ _ hj => by exact absurd hj (S6Judge.workerLostJudge_ne_enter _ _ _ _ _ _))
  · simp only [h1, h2, h3, h4, h7, h8, h9, h6, h10, h11, h12, Bool.false_eq_true, ↓reduceIte]
    exact pastOut_same hN []

end DoneKept

open DoneKept

/-- 7a(3): on a plan that does not attest, the copy's `step` makes a task done only past its last step. -/
theorem unattested_done_past_last : UnattestedDonePastLast step :=
  fun s e hN => pastLastAt_of (step_pastOut s e hN)

/-- 7a(1) and 7a(3) at each step of every run of the copy's `step` from a state with distinct task ids. -/
theorem run_done_as_r7 : RunDoneAsR7 step := by
  intro s es hN k _
  have hNx := run_nodup (es.take k) hN
  exact ⟨attestedAt_of hNx, unattested_done_past_last _ _ hNx⟩

/-- info: 'Workflow.unattested_done_past_last' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms unattested_done_past_last
/-- info: 'Workflow.run_done_as_r7' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms run_done_as_r7

end Workflow

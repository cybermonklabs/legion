import Cores.Workflow.DoneOnlyWalk
import Cores.Workflow.S6Judge

/-!
# Over every step: a task is made done only through the settle of the attestations

LEGION's decision of 2026-12-16 16:46Z (INFRA-3570): a revoked input "becomes done again only as any task does, through
`finishAttested`". `done_only_through_attestation` states it over every event of the copy's `step`, from every state
with distinct task ids on a plan that attests: a task that does not merge, done in the output and not done in the
input, holds a pass from every attester that reads it, in the output's evidence, at the task's passed head in the
output and read at a head of the attester's (`AttestedByAll`, the passes the gate of the settle reads): guarantee 7a(1)
of INFRA-3570's plan, CHECK's assumption DK-6.

The proof: before a step makes any task done it may write evidence (`keepAttestations` in rule 17, a reviewer's
approval or rejection in `settleRound`), and it makes no task done that does not merge (`NoNew`); from there every
function keeps `KeepsDone` (`DoneOnlyWalk.lean`), whose only maker of done tasks is the settle's finish, through its
gate (`KeepsDone.finishPass`), and whose only writer of a passed head (`passAttested`) is a move of a task that no gate
of the walk made done: the reference's own task in rule 17 and the reviewer's round (`Reached`), the task an own pull
request's event names, which stands at its implementation step, and the settle's move of a task that runs. A report
reaches its move through `C5Reach.ReachAt` (`C5Reach.lean`).
-/

namespace Workflow

set_option linter.unusedSimpArgs false

open DoneOnly

namespace DoneOnly

/-- `x` keeps the step's input `s`'s plan and task shapes, and holds no task done that `s` does not hold done, but
where it merges or the plan does not attest: what a step writes before it makes any task done. -/
def NoNew (s : State) (x : Stepping) : Prop :=
  (s.tasks.map (·.id)).Nodup ∧ x.s.attests = s.attests ∧ x.s.tasks.map shape = s.tasks.map shape ∧
    ∀ i, (x.s.tasks.getD i default).state = TaskDone →
      (s.tasks.getD i default).state = TaskDone ∨ merges (x.s.tasks.getD i default) = true ∨ s.attests = false

/-- What the statement reads of a step's stepping `x` from its input `s`: `s`'s plan and shapes, and each task done
in `x` that is not done in `s` merges, or the plan does not attest, or every attester reading it holds a pass for it
in `x`'s evidence at its passed head in `x` (`AttestedAtHead`). -/
def DoneSince (s : State) (x : Stepping) : Prop :=
  x.s.attests = s.attests ∧ x.s.tasks.map shape = s.tasks.map shape ∧
    ∀ i, (x.s.tasks.getD i default).state = TaskDone →
      (s.tasks.getD i default).state = TaskDone ∨ merges (x.s.tasks.getD i default) = true ∨ s.attests = false ∨
        AttestedAtHead x.s (x.s.tasks.getD i default).id (x.s.tasks.getD i default).passedHead

theorem NoNew.refl {s : State} (hN : (s.tasks.map (·.id)).Nodup) (E : List Effect) (t : Core.Time) :
    NoNew s { s, effects := E, «at» := t } :=
  ⟨hN, rfl, rfl, fun _ hd => Or.inl hd⟩

theorem NoNew.same {s : State} {x y : Stepping} (h : NoNew s x) (ht : y.s.tasks = x.s.tasks)
    (hat : y.s.attests = x.s.attests) : NoNew s y :=
  ⟨h.1, hat.trans h.2.1, by rw [ht]; exact h.2.2.1, fun i hd => by rw [ht] at hd ⊢; exact h.2.2.2 i hd⟩

theorem NoNew.put {s : State} {x y : Stepping} {i : Nat} {T : Task} (h : NoNew s x)
    (ht : y.s.tasks = putTask x.s.tasks i T) (hat : y.s.attests = x.s.attests)
    (hsh : shape T = shape (x.s.tasks.getD i default)) (hst : T.state = (x.s.tasks.getD i default).state) :
    NoNew s y := by
  refine ⟨h.1, hat.trans h.2.1, ?_, fun j hd => ?_⟩
  · rw [ht, putTask, ← h.2.2.1]
    refine List.ext_getElem (by simp) fun j h1 h2 => ?_
    simp only [List.getElem_map, List.getElem_set]
    split
    · rename_i hij
      subst hij
      have := hsh
      simp only [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem (by simpa using h1), Option.getD_some]
        at this
      exact this
    · rfl
  · rw [ht, putTask] at hd ⊢
    by_cases hij : i = j
    · subst hij
      by_cases hi : i < x.s.tasks.length
      · have e : (x.s.tasks.set i T).getD i default = T := by
          rw [List.getD_eq_getElem?_getD, List.getElem?_set_self hi, Option.getD_some]
        rw [e] at hd ⊢
        rcases h.2.2.2 i (hst ▸ hd) with h1 | h1 | h1
        · exact Or.inl h1
        · exact Or.inr (Or.inl ((merges_shape hsh).trans h1))
        · exact Or.inr (Or.inr h1)
      · rw [List.set_eq_of_length_le (by omega)] at hd ⊢
        exact h.2.2.2 i hd
    · have e : (x.s.tasks.set i T).getD j default = x.s.tasks.getD j default := by
        rw [List.getD_eq_getElem?_getD, List.getElem?_set_ne hij, ← List.getD_eq_getElem?_getD]
      rw [e] at hd ⊢
      exact h.2.2.2 j hd

theorem NoNew.doneSince {s : State} {x : Stepping} (h : NoNew s x) : DoneSince s x := by
  refine ⟨h.2.1, h.2.2.1, fun i hd => ?_⟩
  rcases h.2.2.2 i hd with h1 | h1 | h1
  · exact Or.inl h1
  · exact Or.inr (Or.inl h1)
  · exact Or.inr (Or.inr (Or.inl h1))

/-- The stepping a step writes before it makes any task done is a reference for the walk. -/
theorem NoNew.toKeeps {s : State} {x : Stepping} (h : NoNew s x) : KeepsDone x x :=
  KeepsDone.refl x (by rw [ids_of_shape h.2.2.1]; exact h.1)

/-- A stepping the walk reached from one that makes no task done that does not merge holds what the statement reads:
its done tasks are the reference's, merge, or were made done by the gate at their passed head. -/
theorem NoNew.keeps {s : State} {x y : Stepping} (h : NoNew s x) (hk : KeepsDone x y) : DoneSince s y := by
  have hsh : y.s.tasks.map shape = s.tasks.map shape := hk.shapes.trans h.2.2.1
  refine ⟨hk.2.1.trans h.2.1, hsh, fun i hd => ?_⟩
  have hyx : shape (y.s.tasks.getD i default) = shape (x.s.tasks.getD i default) := getD_shape hk.shapes i
  rcases (hk.task i).2 hd with h1 | h1 | h1 | h1
  · rcases h.2.2.2 i h1 with h2 | h2 | h2
    · exact Or.inl h2
    · exact Or.inr (Or.inl ((merges_shape hyx).trans h2))
    · exact Or.inr (Or.inr (Or.inl h2))
  · exact Or.inr (Or.inl h1)
  · exact Or.inr (Or.inr (Or.inl (h.2.1.symm.trans h1)))
  · exact Or.inr (Or.inr (Or.inr (attested_congr hk.2.1.symm hk.shapes.symm hk.2.2.1.symm h1)))

/-- What a step reaches before the settle: a stepping the walk reached from one that makes no task done that does not
merge. -/
def Reached (s : State) (st : Stepping) : Prop := ∃ a, NoNew s a ∧ KeepsDone a st

theorem NoNew.reached {s : State} {x : Stepping} (h : NoNew s x) : Reached s x := ⟨x, h, h.toKeeps⟩

end DoneOnly

/-! ## What a step writes before it makes a task done -/

theorem joinedOf_ok (u : Task) (r : Report) : shape (joinedOf u r) = shape u ∧ (joinedOf u r).state = u.state := by
  unfold joinedOf
  refine forIn_inv (fun t : Task => shape t = shape u ∧ t.state = u.state) ⟨rfl, rfl⟩ ?_
  intro a _ b hb
  dsimp only
  split
  · exact hb
  · exact hb

theorem NoNew.keepAttestations {s : State} {x : Stepping} {ti : Nat} {r : Report} {kept : List Attestation}
    (h : NoNew s x) : NoNew s (keepAttestations x ti r kept) := by
  have hE := keepEvidence_only x kept
  have hA : (keepEvidence x kept).s.attests = x.s.attests := by
    have := keepAttestations_attests x ti r kept
    rw [keepAttestations_eq] at this
    split at this
    · exact this
    · exact this
  have hK : NoNew s (keepEvidence x kept) := NoNew.same h hE.1 hA
  rw [keepAttestations_eq]
  split
  · exact hK
  · obtain ⟨hsh, hst⟩ := joinedOf_ok ((keepEvidence x kept).s.tasks.getD ti default) r
    exact NoNew.put hK rfl rfl hsh hst

theorem pre_noNew {s : State} {t : Core.Time} {r : Report} {st : Stepping} (hN : (s.tasks.map (·.id)).Nodup)
    (h : C5Reach.Pre s t r st) : NoNew s st := by
  induction h with
  | base row h =>
    subst h
    unfold takenWith
    rw [closeOwed_eq]
    exact NoNew.same (NoNew.refl hN [] t) rfl rfl
  | keep _ _ _ ih => exact NoNew.keepAttestations ih
  | merger _ _ ih =>
    unfold mergerCompleted
    dsimp only
    rw [emit_eq]
    exact NoNew.same ih rfl rfl
  | plain f hq hp ih =>
    rw [emit_eq]
    exact NoNew.same ih rfl rfl
  | rows rows hp ih => exact NoNew.same ih rfl rfl
  | lateReview ti entry c row hp ih =>
    rename_i st
    obtain ⟨L, hL⟩ := tellLateReview_state st ti entry c row
    exact NoNew.same ih (by rw [hL]) (by rw [hL])
  | pullRequest T commit pr hp ih =>
    unfold tellPullRequestAtAnotherHead
    rw [emit_eq]
    exact NoNew.same ih rfl rfl
  | ite _ _ iha ihb =>
    split
    · exact iha
    · exact ihb

set_option maxHeartbeats 1000000 in
/-- A reviewer's round: its approval or rejection writes evidence before any task is made done, then the move (of the
round's own task, the reference's), the return or the pass of a rerun keeps `KeepsDone` from there; a stuck round
writes no task. Since S3 a rejection of work on main tells the reviewer first (`tellRejection`, which writes no task and
no evidence). A return on a fact of GitHub that holds a passed input for a verifying holds the attester too
(`waitVerifying`, a9cc8390), which writes its wait alone. -/
theorem settleRound_reached {s : State} {x : Stepping} {ti : Nat} {row : Row} {by_ : String} {at' : Core.Time}
    {c : Handoff} {n : Notice} {w : StepRecord} (h : NoNew s x) (hti : ti < x.s.tasks.length) :
    Reached s (settleRound x ti row by_ at' c n w) := by
  have hx : KeepsDone x x := NoNew.toKeeps h
  have hT : ∀ (y : Stepping) (o : Nat) (b : String), NoNew s y →
      NoNew s (tellRejection y (x.s.tasks.getD ti default) row o b) :=
    fun y o b hy => by
      obtain ⟨⟨told, last, hs⟩, -, -⟩ := tellRejection_prompts y (x.s.tasks.getD ti default) row o b
      exact NoNew.same hy (by rw [hs]) (by rw [hs])
  unfold Workflow.settleRound
  dsimp only
  obtain ⟨⟨-, heR⟩, -⟩ := rejectedAttestation_shape x (x.s.tasks.getD ti default) row
  obtain ⟨⟨-, heA⟩, -⟩ := approveAttestation_shape x (x.s.tasks.getD ti default) row
  have htR : (rejectedAttestation x (x.s.tasks.getD ti default) row).2.s.tasks = x.s.tasks := by rw [heR]
  have hR : NoNew s (rejectedAttestation x (x.s.tasks.getD ti default) row).2 := NoNew.same h htR (by rw [heR])
  have hA : NoNew s (approveAttestation x (x.s.tasks.getD ti default) row).2 :=
    NoNew.same h (by rw [heA]) (by rw [heA])
  have hti' : ti < (rejectedAttestation x (x.s.tasks.getD ti default) row).2.s.tasks.length := by
    rw [htR]; exact hti
  generalize rejectedAttestation x (x.s.tasks.getD ti default) row = R at hR hti' ⊢
  generalize approveAttestation x (x.s.tasks.getD ti default) row = P at hA ⊢
  obtain ⟨rb, R2⟩ := R
  obtain ⟨pb, P2⟩ := P
  dsimp only at hR hti' hA ⊢
  have hti'' : ti < (clearReruns R2 ti).s.tasks.length := by
    simp only [Workflow.clearReruns, putTask, List.length_set]; exact hti'
  repeat' split
  all_goals first
    | exact (hT x _ _ h).reached
    | exact ⟨_, hT x _ _ h, KeepsDone.rerunPassed (hT x _ _ h).toKeeps⟩
    | exact ⟨_, hT x _ _ h, KeepsDone.moveOn (hT x _ _ h).toKeeps (DoneBefore.self _ _)⟩
    | exact ⟨_, hT R2 _ _ hR, KeepsDone.roundOpens (hT R2 _ _ hR).toKeeps⟩
    | exact ⟨_, hR, KeepsDone.returnWork (KeepsDone.clearReruns hR.toKeeps) hti''⟩
    | exact ⟨_, hR, KeepsDone.returnWork hR.toKeeps hti'⟩
    | exact ⟨_, hR, KeepsDone.waitVerifying (KeepsDone.returnWork (KeepsDone.clearReruns hR.toKeeps) hti'')⟩
    | exact ⟨_, hR, KeepsDone.waitVerifying (KeepsDone.returnWork hR.toKeeps hti')⟩
    | exact ⟨_, h, KeepsDone.rerunPassed hx⟩
    | exact ⟨_, hA, KeepsDone.roundOpens hA.toKeeps⟩
    | exact ⟨_, hA, KeepsDone.moveOn hA.toKeeps (DoneBefore.self _ _)⟩
    | exact ⟨_, h, KeepsDone.roundOpens (KeepsDone.tellStuckMergeState hx)⟩
    | exact ⟨_, h, KeepsDone.roundOpens (KeepsDone.stuckRound hx)⟩
    | exact ⟨_, h, KeepsDone.roundOpens hx⟩

/-- A taken report's stepping before the settle: what rule 17 writes, then at most one move of its own task, the
reference's own task. -/
theorem reachAt_reached {s : State} {t : Core.Time} {r : Report} {st : Stepping}
    (hN : (s.tasks.map (·.id)).Nodup) (hti : Case.index s r < s.tasks.length) (h : C5Reach.ReachAt s t r st) :
    Reached s st := by
  induction h with
  | pre hp => exact (pre_noNew hN hp).reached
  | moveOn c n w hp =>
    have hP := pre_noNew hN hp
    exact ⟨_, hP, KeepsDone.moveOn hP.toKeeps (DoneBefore.self _ _)⟩
  | returnWork c reason n w hp =>
    have hP := pre_noNew hN hp
    exact ⟨_, hP, KeepsDone.returnWork hP.toKeeps (by rw [length_of_shape hP.2.2.1]; exact hti)⟩
  | settleRound row by_ at' c n w hp =>
    rename_i X
    have hP := pre_noNew hN hp
    have hC : NoNew s (clearRound X (Case.index s r)) := NoNew.put hP rfl rfl rfl rfl
    exact settleRound_reached hC
      (by simp only [Workflow.clearRound, putTask, List.length_set]; rw [length_of_shape hP.2.2.1]; exact hti)
  | rerunPassed place w hp =>
    have hP := pre_noNew hN hp
    exact ⟨_, hP, KeepsDone.rerunPassed hP.toKeeps⟩
  | rerunReturn c reason n w hp =>
    have hP := pre_noNew hN hp
    exact ⟨_, hP, KeepsDone.returnWork (KeepsDone.clearReruns hP.toKeeps)
      (by simp only [Workflow.clearReruns, putTask, List.length_set]; rw [length_of_shape hP.2.2.1]; exact hti)⟩
  | endRound _ ih =>
    obtain ⟨a, ha, hk⟩ := ih
    exact ⟨a, ha, KeepsDone.endRound hk⟩
  | plain f hq hr ih =>
    obtain ⟨a, ha, hk⟩ := ih
    exact ⟨a, ha, KeepsDone.emit hk⟩
  | ite _ _ iha ihb =>
    split
    · exact iha ‹_›
    · exact ihb ‹_›

/-! ## The events -/

/-- What the statement reads of a step's output: a stepping whose state it is, `DoneSince` from the input. -/
def DoneOut (s : State) (out : State × List Effect) : Prop := ∃ x : Stepping, out.1 = x.s ∧ DoneSince s x

theorem doneOut_same {s : State} (hN : (s.tasks.map (·.id)).Nodup) (E : List Effect) : DoneOut s (s, E) :=
  ⟨{ s, effects := E, «at» := 0 }, rfl, (NoNew.refl hN E 0).doneSince⟩

theorem doneOut_of {s : State} {X : Stepping} (h : DoneSince s X) : DoneOut s (X.s, X.effects) := ⟨X, rfl, h⟩

theorem doneOut_keeps {s : State} {a X : Stepping} (ha : NoNew s a) (h : KeepsDone a X) :
    DoneOut s (X.s, X.effects) :=
  doneOut_of (ha.keeps h)

theorem doneOut_refuse {s : State} {a X : Stepping} {status : Int64} {code w : String} {unspent : Bool}
    (ha : NoNew s a) (h : KeepsDone a X) : DoneOut s (refuse X status code w unspent) :=
  doneOut_keeps ha (KeepsDone.emit
    (f := { (default : Effect) with kind := EffectRefuse, refuse := { status, code, words := w, unspent } }) h)

theorem doneOut_refuseSpent {s : State} {a X : Stepping} {r : Report} {code w : String} (ha : NoNew s a)
    (h : KeepsDone a X) : DoneOut s (refuseSpent X r code w) :=
  doneOut_refuse ha (KeepsDone.spend h)

theorem doneOut_report (s : State) (t : Core.Time) (r : Report) (hN : (s.tasks.map (·.id)).Nodup) :
    DoneOut s (report s t r) := by
  have ha : NoNew s { s, effects := [], «at» := t } := NoNew.refl hN [] t
  have hk : KeepsDone { s, effects := [], «at» := t } { s, effects := [], «at» := t } := ha.toKeeps
  rcases report_cases s r with h | h | h | h | h | h | h | h | h | ⟨hJ, hRL⟩ | h
  · rw [report_invalidReturnTo h]
    exact doneOut_refuse ha hk
  · rw [report_noRun h]
    obtain ⟨code, w, h1⟩ :=
      servesNoRun_shape (s := s) (t := t) (T := s.tasks.getD (taskIndex s.tasks r.task).1 default) (r := r)
    rw [h1]
    exact doneOut_refuse ha hk
  · obtain ⟨w, hw⟩ := report_stale (t := t) h
    rw [hw]
    exact doneOut_refuseSpent ha hk
  · obtain ⟨code, w, hw⟩ := report_noTask (t := t) h
    rw [hw]
    exact doneOut_refuseSpent ha hk
  · obtain ⟨w, hw⟩ := report_author (t := t) h
    rw [hw]
    exact doneOut_refuse ha hk
  · obtain ⟨w, hw⟩ := report_superseded (t := t) h
    rw [hw]
    exact doneOut_refuse ha hk
  · obtain ⟨code, w, hw⟩ := report_ahead (t := t) h
    rw [hw]
    exact doneOut_refuse ha hk
  · obtain ⟨w, hw⟩ := report_behind (t := t) h
    rw [hw]
    exact doneOut_refuse ha (kd_ite (kd_ite (KeepsDone.emit hk) (KeepsDone.owe hk)) hk)
  · obtain ⟨w, hw⟩ := report_stalePlace (t := t) h
    rw [hw]
    exact doneOut_refuse ha hk
  · rcases report_later (t := t) hJ hRL with ⟨code, w, hw⟩ | ⟨status, code, w, hw⟩
    · rw [hw]
      exact doneOut_refuseSpent ha hk
    · rw [hw]
      exact doneOut_refuse ha hk
  · obtain ⟨st, hR, hout⟩ := C5Reach.report_takenAt (t := t) h
    have hti : Case.index s r < s.tasks.length :=
      (taskIndex_found_proof (OfTask.bools h.1.1.1).2.1).1
    rw [hout]
    obtain ⟨a, ha, hk⟩ := reachAt_reached hN hti hR
    exact doneOut_of (ha.keeps (KeepsDone.settleAttestations hk))

/-- The implementing gate's own event: the task's own pull request takes the place of the state's (`gatePull`); off
implementing the merger is told (`tellMerger`, which writes no task); at implementing the implementer's record moves
at most the task it names, from the walk's reference itself (its tasks are the input's), so the move is of a task no
gate of the walk made done (`DoneBefore`). -/
theorem doneOut_pullRequestEvent (s : State) (t : Core.Time) (p : PullRequestEvent)
    (hN : (s.tasks.map (·.id)).Nodup) : DoneOut s (pullRequestEvent s t p) := by
  have ha : NoNew s { s := { s with pullRequest := gatePull s.pullRequest p }, effects := [], «at» := t } :=
    NoNew.same (NoNew.refl hN [] t) rfl rfl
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
    | exact doneOut_same hN []
    | exact ⟨_, rfl, ha.doneSince⟩
    | (refine doneOut_keeps ha ?_
       repeat' kd_step
       all_goals first
         | exact fun hd => Or.inl hd
         | exact (C5Frames.taskIndex_found (l := s.tasks) (id := p.task) (by simp_all)).1)

/-! ### S3's round event: no task is made done before the round settles

`settleRound` writes evidence (a reviewer's approval or rejection), so the round event reaches it through a stepping
that keeps `NoNew`: the review event or the change keeps the plan and the shapes (`KeepsDone`) and makes no task done
(`AllDoneIn`: each task done is done in the stepping it started from). -/

namespace DoneOnly

/-- `u` is done only where a task of `x` of its id is done. -/
def DoneIn (x : List Task) (u : Task) : Prop := u.state = TaskDone → ∃ U ∈ x, U.id = u.id ∧ U.state = TaskDone

/-- Each task of `l` is done only where a task of `x` of its id is done. -/
def AllDoneIn (x l : List Task) : Prop := ∀ u ∈ l, DoneIn x u

theorem DoneIn.fields {x : List Task} {t u : Task} (h : DoneIn x t) (h1 : u.id = t.id)
    (h2 : u.state = TaskDone → t.state = TaskDone) : DoneIn x u := fun hd => by
  obtain ⟨U, hU, hid, hst⟩ := h (h2 hd)
  exact ⟨U, hU, hid.trans h1.symm, hst⟩

theorem DoneIn.notDone {x : List Task} {u : Task} (h : u.state ≠ TaskDone) : DoneIn x u := fun hd => absurd hd h

theorem doneIn_default (x : List Task) : DoneIn x (default : Task) := DoneIn.notDone (by decide)

theorem AllDoneIn.refl (x : List Task) : AllDoneIn x x := fun u hu hd => ⟨u, hu, rfl, hd⟩

theorem AllDoneIn.getD {x l : List Task} (h : AllDoneIn x l) (i : Nat) : DoneIn x (l.getD i default) := by
  rw [List.getD_eq_getElem?_getD]
  cases hi : l[i]? with
  | none => exact doneIn_default x
  | some T => exact h T (List.mem_of_getElem? hi)

theorem AllDoneIn.set {x l : List Task} {i : Nat} {u : Task} (h : AllDoneIn x l) (hu : DoneIn x u) :
    AllDoneIn x (l.set i u) := by
  intro T hT
  rcases List.mem_or_eq_of_mem_set hT with hT | rfl
  · exact h T hT
  · exact hu

/-- From a stepping that made no task done since the step's input, through a stepping that keeps its plan and shapes
and makes no task done. -/
theorem NoNew.doneIn {s : State} {x y : Stepping} (h : NoNew s x) (hk : KeepsDone x y)
    (hd : AllDoneIn x.s.tasks y.s.tasks) : NoNew s y := by
  refine ⟨h.1, hk.2.1.trans h.2.1, hk.shapes.trans h.2.2.1, fun i hy => ?_⟩
  have hsh : shape (y.s.tasks.getD i default) = shape (x.s.tasks.getD i default) := getD_shape hk.shapes i
  have hxi : (x.s.tasks.getD i default).state = TaskDone := by
    rcases Nat.lt_or_ge i y.s.tasks.length with hi | hi
    · have hmem : y.s.tasks.getD i default ∈ y.s.tasks := by
        rw [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hi, Option.getD_some]
        exact List.getElem_mem hi
      obtain ⟨U, hU, hid, hst⟩ := hd _ hmem hy
      have hix : i < x.s.tasks.length := by rw [← hk.2.2.2.1]; exact hi
      have hgi : x.s.tasks.getD i default = x.s.tasks[i] := by
        rw [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hix, Option.getD_some]
      obtain ⟨j, hj, rfl⟩ := List.getElem_of_mem hU
      have heq : x.s.tasks[j].id = x.s.tasks[i].id := by
        rw [← hgi]; exact hid.trans (shape_eq hsh).1
      have hN : (x.s.tasks.map (·.id)).Nodup := by rw [ids_of_shape h.2.2.1]; exact h.1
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
  rcases h.2.2.2 i hxi with h1 | h1 | h1
  · exact Or.inl h1
  · exact Or.inr (Or.inl ((merges_shape hsh).trans h1))
  · exact Or.inr (Or.inr h1)

theorem running_ne_done : TaskRunning ≠ TaskDone := by decide
theorem verifying_ne_done : TaskVerifying ≠ TaskDone := by decide
theorem heldForChildren_ne_done : TaskHeldForChildren ≠ TaskDone := by decide
theorem awaitingChildren_ne_done : TaskAwaitingChildren ≠ TaskDone := by decide

set_option hygiene false in
/-- Closes a `DoneIn` goal of a task the step helpers write. -/
macro "dinok" : tactic => `(tactic| first
  | assumption
  | exact DoneIn.fields (by assumption) rfl id
  | exact DoneIn.fields (AllDoneIn.getD (by assumption) _) rfl id
  | exact AllDoneIn.getD (by assumption) _
  | exact DoneIn.notDone running_ne_done
  | exact DoneIn.notDone verifying_ne_done
  | exact DoneIn.notDone heldForChildren_ne_done
  | exact DoneIn.notDone awaitingChildren_ne_done)

set_option hygiene false in
/-- Closes an `AllDoneIn` goal on a list built from an `AllDoneIn` list by the step helpers. -/
macro "din_close" : tactic => `(tactic| (
  (try simp only [C5Reach.emit_tasks, C5Reach.tellEnded_tasks, C5Reach.mootOwed_tasks, C5Reach.owe_tasks,
    C5Reach.forget_tasks, C5Reach.remember_tasks, C5Reach.rememberHeld_tasks, C5Reach.mootAgentTask_tasks', putTask])
  repeat (first
    | assumption
    | (apply AllDoneIn.set (by assumption); dinok)
    | (apply AllDoneIn.set; dinok))))

end DoneOnly

section
open C5Reach
variable {X : List Task}

theorem din_holdsStart {x : Stepping} {t : Task} {mb : Bool} {c : Handoff} {reason : String} {n : Notice}
    (h : AllDoneIn X x.s.tasks) (ht : DoneIn X t) : AllDoneIn X (holdsStart x t mb c reason n).2.s.tasks := by
  unfold holdsStart holdRetro awaitChildren
  dsimp only [Id.run, pure, bind]
  repeat' split
  all_goals din_close

theorem din_waitAgent {x : Stepping} {t : Task} {step : LineStep} {start : Owe} {since : Core.Time}
    (h : AllDoneIn X x.s.tasks) (ht : DoneIn X t) : AllDoneIn X (waitAgent x t step start since).s.tasks := by
  unfold waitAgent
  dsimp only [Id.run, pure, bind]
  simp only [emit_tasks, mootAgentTask_tasks', putTask]
  exact h.set (DoneIn.fields ht rfl id)

theorem din_takeMerge {x : Stepping} {t : Task} {step : LineStep} {claim : String} {n : Notice}
    (h : AllDoneIn X x.s.tasks) (_ht : DoneIn X t) : AllDoneIn X (takeMerge x t step claim n).s.tasks := by
  unfold takeMerge
  dsimp only [Id.run, pure, bind]
  din_close

set_option backward.split false in
theorem din_enterReady {x : Stepping} {t : Task} {step : LineStep} {claim reason : String} {mb fromAgent : Bool}
    {c : Handoff} {n : Notice} {failed : FailedInput} (h : AllDoneIn X x.s.tasks) (ht : DoneIn X t) :
    AllDoneIn X (enterReady x t step claim mb c reason n fromAgent failed).s.tasks := by
  unfold enterReady
  dsimp only [Id.run, pure, bind]
  repeat' split
  all_goals (try simp only [emit_tasks, tellEnded_tasks, mootOwed_tasks, owe_tasks, remember_tasks,
    mootAgentTask_tasks'])
  all_goals first
    | exact h
    | exact din_takeMerge (by (try simp only [mootOwed_tasks, mootAgentTask_tasks']); exact h) ht

theorem din_enter {x : Stepping} {t : Task} {mb : Bool} {c : Handoff} {reason : String} {n : Notice}
    (h : AllDoneIn X x.s.tasks) (ht : DoneIn X t) : AllDoneIn X (enter x t mb c reason n).s.tasks := by
  have h1 : AllDoneIn X (holdsStart (forgetRunningAgent x t.id) t mb c reason n).2.s.tasks :=
    din_holdsStart (by rw [forget_tasks]; exact h) ht
  unfold enter
  simp only []
  generalize holdsStart (forgetRunningAgent x t.id) t mb c reason n = q at h1 ⊢
  obtain ⟨b, st'⟩ := q
  cases b <;> dsimp only [Id.run, pure, bind] at h1 ⊢
  · simp only [Bool.false_eq_true, ↓reduceIte]
    repeat' split
    all_goals (try simp only [tellEnded_tasks, Rows.afterEntry_tasks])
    all_goals first
      | with_reducible exact h1
      | with_reducible exact din_waitAgent (by (try simp only [mootOwed_tasks]); exact h1) (AllDoneIn.getD h1 _)
      | with_reducible exact din_enterReady h1 (AllDoneIn.getD h1 _)
  · simp only [↓reduceIte]
    rw [rememberHeld_tasks]
    exact h1

theorem din_waitAttestation {st : Stepping} {ti : Nat} (h : AllDoneIn X st.s.tasks) :
    AllDoneIn X (waitAttestation st ti).s.tasks := by
  unfold waitAttestation
  dsimp only
  split
  · show AllDoneIn X ((forgetRunningAgent _ _).s.tasks.set ti _)
    rw [forget_tasks, mootOwed_tasks]
    exact h.set (DoneIn.fields (h.getD ti) rfl id)
  · exact h

theorem din_returnInputStep {p : Stepping} {t : Task} {row : Row} {c : Handoff} {i : String}
    (h : AllDoneIn X p.s.tasks) : AllDoneIn X (returnInputStep p t row c i).s.tasks := by
  unfold returnInputStep
  dsimp only
  split
  · exact h
  · have hw : DoneIn X (returnedInput p.s i) := DoneIn.notDone (by unfold returnedInput; exact running_ne_done)
    generalize returnedInput p.s i = mv at hw ⊢
    generalize hL : leftFrom p (p.s.tasks.getD (taskIndex p.s.tasks i).1 default)
      (lastImplementation (p.s.tasks.getD (taskIndex p.s.tasks i).1 default)) = L
    have hLt : L.s.tasks = p.s.tasks := by rw [← hL]; exact (SettleFrame.same_leftFrom _ _ _).1
    have h1 : AllDoneIn X (enter { L with s.tasks := putTask L.s.tasks (taskIndex p.s.tasks i).1 mv } mv true c ""
        default).s.tasks :=
      din_enter (by rw [hLt]; exact h.set hw) hw
    generalize enter { L with s.tasks := putTask L.s.tasks (taskIndex p.s.tasks i).1 mv } mv true c "" default
      = P at h1 ⊢
    obtain ⟨ws, hws⟩ := markAgentWait_eq
      { P with effects := (oweFailedFrom P.effects L.effects.length i (returnWhy p.s t row i)) }
      L.effects.length i (returnWhy p.s t row i)
    rw [hws]
    exact h1

theorem din_returnAttested {st : Stepping} {ti : Nat} {c : Handoff} (h : AllDoneIn X st.s.tasks) :
    AllDoneIn X (returnAttested st ti c).2.s.tasks := by
  by_cases hg : (!st.s.attests || implements (st.s.tasks.getD ti default) ||
      (attestedInputs st.s (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at»).length == 0) = true
  · unfold Workflow.returnAttested
    simp only [Id.run_pure, hg, ↓reduceIte]
    exact h
  by_cases hf : (failedFor st ti).length == 0
  · unfold Workflow.returnAttested
    simp only [hg, Bool.false_eq_true, ↓reduceIte]
    simp only [failedFor] at hf
    simp only [hf, ↓reduceIte]
    exact h
  have hg' := Bool.of_not_eq_true hg
  simp only [Bool.or_eq_false_iff, Bool.not_eq_false', beq_eq_false_iff_ne, ne_eq, List.length_eq_zero_iff] at hg'
  obtain ⟨⟨ha, himp⟩, hins⟩ := hg'
  have hf' : failedFor st ti ≠ [] := by
    intro hn; rw [hn] at hf; exact hf rfl
  rw [returnAttested_input_trace st ti c ha himp hins hf']
  rw [returnInputTrace_loop]
  refine forIn_keep (fun q : Stepping => AllDoneIn X q.s.tasks) ?_ fun _ _ p hp => din_returnInputStep hp
  unfold failedTells
  refine forIn_keep (fun q : Stepping => AllDoneIn X q.s.tasks) (din_waitAttestation h) fun _ _ p hp => ?_
  show AllDoneIn X (tellInputHead p _ _ _ _).s.tasks
  rw [(SettleFrame.same_tellInputHead _ _ _ _ _).1]
  exact hp

set_option backward.split false in
/-- A return makes no task done: it writes each task it moves from the task it read, as it stood, or running. -/
theorem din_returnWork {st : Stepping} {ti : Nat} {rt : Int64} {c : Handoff} {reason : String}
    {n : Notice} {w : StepRecord} (h : AllDoneIn X st.s.tasks) :
    AllDoneIn X (returnWork st ti rt c reason n w).s.tasks := by
  have hr := din_returnAttested (ti := ti) (c := c) h
  unfold returnWork
  dsimp only [Id.run, pure, bind]
  generalize hra : returnAttested st ti c = p at hr ⊢
  obtain ⟨returned, P⟩ := p
  dsimp only at hr ⊢
  cases returned
  · have hP : P = st := by
      have := returnAttested_false (c := c) (st := st) (ti := ti) (by rw [hra])
      rw [hra] at this
      exact this
    subst hP
    simp only [Bool.false_eq_true, ↓reduceIte]
    repeat' split
    -- The returned task is written running (Go 3b377c07), so it is done nowhere (`DoneIn.notDone`).
    all_goals repeat' (first
      | with_reducible exact h
      | with_reducible refine din_enter ?_ (DoneIn.fields (h.getD ti) rfl id)
      | with_reducible refine AllDoneIn.set ?_ (DoneIn.fields (h.getD ti) rfl id)
      | with_reducible refine din_enter ?_ (DoneIn.notDone (by dsimp only; decide))
      | with_reducible refine AllDoneIn.set ?_ (DoneIn.notDone (by dsimp only; decide))
      | rw [(SettleFrame.same_leftFrom _ _ _).1]
      | simp only [emit_tasks, putTask])
  · simp only [↓reduceIte]
    split <;> (try simp only [emit_tasks]) <;> exact hr

theorem din_clearReruns {st : Stepping} {ti : Nat} (h : AllDoneIn X st.s.tasks) :
    AllDoneIn X (clearReruns st ti).s.tasks :=
  h.set (DoneIn.fields (h.getD ti) rfl id)

theorem din_resetApproval {st : Stepping} {ti : Nat} {why : String} {stale : List Int64} {newCommit : Bool}
    (h : AllDoneIn X st.s.tasks) : AllDoneIn X (resetApproval st ti why stale newCommit).s.tasks := by
  rcases Rows.resetApproval_tasks st ti why stale newCommit with hr | hr <;> rw [hr]
  · exact h
  · exact h.set (DoneIn.fields (h.getD ti) rfl id)

theorem din_resetOn {st : Stepping} {ti : Nat} {o : OwnEvent} (h : AllDoneIn X st.s.tasks) :
    AllDoneIn X (resetOn st ti o).s.tasks := by
  unfold resetOn
  split
  · dsimp only
    split
    · exact din_resetApproval h
    · split
      · rw [Rows.rerunAgain_tasks]
        exact h.set (DoneIn.fields (h.getD ti) rfl id)
      · exact h
  · exact h

set_option maxHeartbeats 1000000 in
/-- A change of the task's own pull request resets the approval where `resetBy` names it (`resetOn`) and tells the
merger (`tellMerger`, which writes no task); a linked one writes no task. -/
theorem din_changeOn {st : Stepping} {ti : Nat} {p : PullRequestEvent} (h : AllDoneIn X st.s.tasks) :
    AllDoneIn X (changeOn st ti p).s.tasks := by
  unfold changeOn
  dsimp only [Id.run, pure, bind]
  repeat' split
  all_goals first
    | (rw [Rows.tellMerger_tasks]; exact din_resetOn h)
    | with_reducible exact h

/-- `y`'s tasks are each done only where a task of `X` of its id is done. -/
def DinOf (X : List Task) (y : Stepping) : Prop := AllDoneIn X y.s.tasks

/-- `DinOf` of a stepping a condition chooses, from both choices: no split of the whole goal. -/
theorem dinOf_ite {c : Prop} [Decidable c] {a b : Stepping} (ha : DinOf X a) (hb : DinOf X b) :
    DinOf X (if c then a else b) := by
  split
  · exact ha
  · exact hb

set_option maxHeartbeats 2000000 in
theorem din_reviewOn {st : Stepping} {ti : Nat} {rv : Review} (h : AllDoneIn X st.s.tasks) :
    AllDoneIn X (reviewOn st ti rv).s.tasks := by
  have hret : ∀ (Y : Stepping) (d : ReviewDecision) (rt : Int64) (c : Handoff) (reason : String) (n : Notice)
      (w : StepRecord), Y.s.tasks = st.s.tasks →
      DinOf X (returnWork (clearReruns (startApproval Y d rv) ti) ti rt c reason n w) :=
    fun Y d rt c reason n w hY => din_returnWork (din_clearReruns (by rw [startApproval_frame, hY]; exact h))
  have hsame : ∀ Y : Stepping, Y.s.tasks = st.s.tasks → DinOf X Y := fun Y hY => by
    show AllDoneIn X Y.s.tasks
    rw [hY]; exact h
  show DinOf X (reviewOn st ti rv)
  unfold reviewOn
  dsimp only [Id.run, pure, bind]
  repeat' (with_reducible apply dinOf_ite)
  all_goals first
    | with_reducible exact (hret _ _ _ _ _ _ _
        (by first | rfl | (simp only [Rows.ite_s_tasks, ite_self]) | (split <;> rfl)))
    | (apply hsame
       first
         | with_reducible rfl
         | (simp only [Rows.ite_s_tasks, ite_self]; done)
         | ((rw [startApproval_frame, (decideEach_frame _ _ _ _ _ _ _ _).1]) <;>
             first | rfl | (simp only [Rows.ite_s_tasks, ite_self]; done) | (split <;> rfl))
         | ((rw [(decideEach_frame _ _ _ _ _ _ _ _).1]) <;>
             first | rfl | (simp only [Rows.ite_s_tasks, ite_self]; done) | (split <;> rfl))
         | ((rw [tellRejection_tasks]) <;>
             first | rfl | (simp only [Rows.ite_s_tasks, ite_self]; done) | (split <;> rfl))
         | ((rw [tellRejection_tasks, startApproval_frame]) <;>
             first | rfl | (simp only [Rows.ite_s_tasks, ite_self]; done) | (split <;> rfl))
         | (refine (forIn_tasks ?_).trans ?_
            · intro a b; (try dsimp only [Id.run, pure, bind]); first | rfl | (split <;> rfl)
            · first | rfl | (split <;> rfl)))
    | (show AllDoneIn X _
       refine din_resetOn (hsame _ ?_)
       first
         | with_reducible rfl
         | (simp only [Rows.ite_s_tasks, ite_self]; done)
         | (split <;> rfl)
         | (refine (forIn_tasks ?_).trans ?_
            · intro a b; (try dsimp only [Id.run, pure, bind]); first | rfl | (split <;> rfl)
            · first | rfl | (split <;> rfl)))

end

set_option maxHeartbeats 1000000 in
/-- S3: the round after a pull-request event settles from a stepping that made no task done since the step's input
(`settleRound_reached`), or, where its task's step waits for a verifying (a9cc8390), settles no round and at most tells
why it is stuck (`tellStuck`, which writes no task), then its obligation ends (`endRound`; 4acf7572 deleted the round's
own read of GitHub's merge state), and writes no task. -/
theorem roundAfter_doneSince {s : State} {y : Stepping} {ti : Nat} {by_ : String} (h : NoNew s y)
    (hti : ti < y.s.tasks.length) : DoneSince s (roundAfter y ti by_) := by
  have hT : ∀ z : Stepping, Reached s z → DoneSince s (endRound z ti) :=
    fun _ ⟨_, ha, hk⟩ => ha.keeps (KeepsDone.endRound hk)
  have hS : ∀ (z : Stepping) (t' : Task) (row' : Row) (r' : Round) (b : String), NoNew s z →
      Reached s (Workflow.tellStuck z t' row' r' b) := fun z _ _ _ _ hz => by
    unfold Workflow.tellStuck
    split
    · exact ⟨_, hz, KeepsDone.tellStuckMergeState hz.toKeeps⟩
    · exact ⟨_, hz, KeepsDone.stuckRound hz.toKeeps⟩
  unfold roundAfter
  dsimp only [Id.run]
  repeat' split
  all_goals first
    | exact hT _ (settleRound_reached (NoNew.same h rfl rfl) hti)
    | exact hT _ (hS _ _ _ _ _ (NoNew.same h rfl rfl))
    | exact hT _ (NoNew.same h rfl rfl).reached
    | exact hT _ h.reached

/-- S3: the widened `pull_request` event: nothing at a fact only the round reads where no round stands or is held
(`roundOnly`), else the review event or the change, then the round, which a passed task on main skips (`roundEvent`'s
guard, LEGION 2026-12-17 22:52Z). -/
theorem doneOut_roundEvent (s : State) (t : Core.Time) (p : PullRequestEvent) (hN : (s.tasks.map (·.id)).Nodup) :
    DoneOut s (roundEvent s t p) := by
  have h0 : NoNew s { s, effects := [], «at» := t } := NoNew.refl hN [] t
  have hk0 : KeepsDone { s, effects := [], «at» := t } { s, effects := [], «at» := t } := h0.toKeeps
  unfold roundEvent
  simp (config := { zeta := false, zetaHave := false }) only [↓zetaData, ↓pairMatch, Id.run_pure, Id.run_bind]
  split
  · exact doneOut_same hN []
  · rename_i hf
    have hfound : (taskIndex s.tasks p.task).2 = true := by simpa using hf
    have hti : (taskIndex s.tasks p.task).1 < s.tasks.length := (taskIndex_found_proof hfound).1
    split
    · exact doneOut_same hN []
    split
    · exact doneOut_pullRequestEvent _ _ _ hN
    · try dsimp only
      have hY : ∀ Y : Stepping, KeepsDone { s, effects := [], «at» := t } Y → AllDoneIn s.tasks Y.s.tasks →
          ∀ by_ (c : Prop) [Decidable c],
          DoneOut s ((if c then Y else roundAfter Y (taskIndex s.tasks p.task).1 by_).s,
            (if c then Y else roundAfter Y (taskIndex s.tasks p.task).1 by_).effects) :=
        fun Y hk hd by_ c _ => by
          split
          · exact doneOut_of (NoNew.doneIn h0 hk hd).doneSince
          · exact doneOut_of (roundAfter_doneSince (NoNew.doneIn h0 hk hd) (by rw [hk.2.2.2.1]; exact hti))
      apply hY
      · split
        · exact KeepsDone.reviewOn hk0 hti
        · exact KeepsDone.changeOn hk0
      · split
        · exact din_reviewOn (AllDoneIn.refl _)
        · exact din_changeOn (AllDoneIn.refl _)

theorem doneOut_pullRequestStep (s : State) (t : Core.Time) (p : PullRequestEvent)
    (hN : (s.tasks.map (·.id)).Nodup) : DoneOut s (pullRequestStep s t p) := by
  unfold pullRequestStep
  split
  · exact doneOut_pullRequestEvent _ _ _ hN
  · exact doneOut_roundEvent _ _ _ hN

set_option maxHeartbeats 1000000 in
/-- One start pass keeps the walk: the old start loop of `agentAvailable`, pass by pass. -/
theorem KeepsDone.startPass {a x : Stepping} {g : Int64} {p : Option WorkPoint} (h : KeepsDone a x) :
    KeepsDone a (startPass x g p) := by
  unfold Workflow.startPass
  simp only [Id.run_bind, id_bind, id_pure, id_run]
  repeat' kd_step

/-- The start passes (`startPasses`, LEGION 2026-12-19 11:23:24Z) keep the walk; `kd_step` takes them by this lemma. -/
theorem KeepsDone.startPasses {a x : Stepping} {g : Int64} {p : Option WorkPoint} {n : Nat} (h : KeepsDone a x) :
    KeepsDone a (startPasses g p n x) :=
  StartPasses.startPasses_induct (P := KeepsDone a) g p (fun _ hy => KeepsDone.startPass hy) n x h

set_option maxHeartbeats 1000000 in
theorem doneOut_agentAvailable (s : State) (at_ : Core.Time) (g : Int64) (point : Option WorkPoint)
    (hN : (s.tasks.map (·.id)).Nodup) : DoneOut s (agentAvailable s at_ g point) := by
  unfold agentAvailable
  split
  · exact doneOut_same hN []
  · simp only [Id.run_bind, id_bind, id_pure, id_run]
    repeat' split
    all_goals first
      | exact doneOut_same hN []
      | (refine doneOut_keeps (a := { s, effects := [], «at» := at_ }) (NoNew.refl hN [] at_) ?_
         repeat' kd_step)

/-- An `AwaitAgent` changes nothing, owes its start at once (`enterReady`), or holds it in a wait (`waitAgent`): S2's
three answers (`AwaitAgentRepeat.awaitAgent_cases`), none of which makes a task done. -/
theorem doneOut_awaitAgent (s : State) (t : Core.Time) (start : Owe) (hN : (s.tasks.map (·.id)).Nodup) :
    DoneOut s (awaitAgent s t start) := by
  have hE : ∀ ti, taskIndex s.tasks start.task = (ti, true) →
      EnterOK { s, effects := [], «at» := t } (s.tasks.getD ti default) := fun ti hti => by
    have h := EnterOK.fresh_ref (E := []) (t := t) hN start.task
    rwa [hti] at h
  rcases AwaitAgentRepeat.awaitAgent_cases s t start with h | ⟨ti, stp, hT, -, -, h⟩ | ⟨ti, stp, since, hT, -, h⟩ <;>
    rw [h]
  · exact doneOut_same hN []
  · exact doneOut_keeps (NoNew.refl hN [] t) (KeepsDone.enterReady (KeepsDone.refl _ hN) (hE ti hT.1))
  · exact doneOut_keeps (NoNew.refl hN [] t) (KeepsDone.waitAgent
      (KeepsDone.forgetRunningAgent (KeepsDone.mootOwed (KeepsDone.refl _ hN))) (hE ti hT.1))

theorem KeepsDone.moveBack {a x : Stepping} {ti : Nat} {target : Int64} {reason : String} {n : Notice}
    {w : StepRecord} (h : KeepsDone a x) (hti : ti < x.s.tasks.length) :
    KeepsDone a (moveBack x ti target reason n w) := by
  ok_unfold [Workflow.moveBack]
  repeat' kd_step
  all_goals exact EnterOK.congr (KeepsDone.fresh_at h hti) rfl rfl rfl

/-- A move back makes no task done: its refusal writes none, and its move enters the task at an earlier place. -/
theorem doneOut_backward (s : State) (t : Core.Time) (b : Backward) (hN : (s.tasks.map (·.id)).Nodup) :
    DoneOut s (backward s t b) := by
  have ha : NoNew s { s, effects := [], «at» := t } := NoNew.refl hN [] t
  have hk : KeepsDone { s, effects := [], «at» := t } { s, effects := [], «at» := t } := ha.toKeeps
  unfold backward
  split
  · exact doneOut_refuse ha hk
  · rename_i ti target hj
    have hti := (S6Judge.backwardJudge_applied hj).index
    refine doneOut_keeps ha ?_
    unfold applyBackward
    dsimp only
    refine kd_ite ?_ (KeepsDone.emit ?_) <;> refine KeepsDone.moveBack ?_ ?_ <;> split
    all_goals first
      | exact KeepsDone.emit (KeepsDone.mk hk rfl rfl rfl)
      | exact KeepsDone.mk hk rfl rfl rfl
      | (rw [emit_eq]; exact hti)
      | exact hti

/-- A lost worker's point (`keepLost`) writes the lost workers alone. -/
theorem KeepsDone.keepLost {a x : Stepping} {l : Option LostWorker} (h : KeepsDone a x) :
    KeepsDone a (keepLost x l) := by
  obtain ⟨lw, hk⟩ := S6Judge.keepLost_eq x l
  rw [hk]
  exact KeepsDone.mk h rfl rfl rfl

/-- What a retry's or a lost worker's decision does makes no task done: a start held again sets only its task's
wait, a start held for the children writes its task awaiting them, a step entered enters a running task as a move's
entry does, and an owe, a re-send or the notice of a stop writes no task. -/
theorem doneOut_restartOut (s : State) (t : Core.Time) (j : Restart) (hN : (s.tasks.map (·.id)).Nodup)
    (hrh : ∀ ti start since, j = .rehold ti start since → ti < s.tasks.length)
    (hen : ∀ ti fresh reason, j = .enter ti fresh reason → ti < s.tasks.length) :
    DoneOut s (restartOut s t j) := by
  have ha : NoNew s { s, effects := [], «at» := t } := NoNew.refl hN [] t
  have hk : KeepsDone { s, effects := [], «at» := t } { s, effects := [], «at» := t } := ha.toKeeps
  cases j with
  | refused status code words => exact doneOut_refuse ha hk
  | nothing => exact doneOut_same hN []
  | rehold ti start since =>
    have hE : EnterOK { s, effects := [], «at» := t } (s.tasks.getD ti default) :=
      KeepsDone.fresh_at hk (hrh ti start since rfl)
    exact doneOut_keeps ha (KeepsDone.waitAgent (KeepsDone.forgetRunningAgent (KeepsDone.mootOwed hk)) hE)
  | reowe o lost =>
    rw [S6Judge.restartOut_reowe_eq]
    exact doneOut_keeps ha (KeepsDone.owe (KeepsDone.keepLost hk))
  | resend o => exact doneOut_keeps ha (KeepsDone.emit hk)
  | enter ti fresh reason =>
    have hE : EnterOK { s, effects := [], «at» := t } (s.tasks.getD ti default) :=
      KeepsDone.fresh_at hk (hen ti fresh reason rfl)
    rw [S6Judge.restartOut_enter_eq]
    exact doneOut_keeps ha (KeepsDone.enter hk hE)
  | stopped o lost limit =>
    rw [S6Judge.restartOut_stopped_eq]
    exact doneOut_keeps ha (KeepsDone.emit (KeepsDone.keepLost hk))
  | awaitChildren ti reason =>
    rw [S6Judge.restartOut_awaitChildren_eq]
    exact doneOut_keeps ha (KeepsDone.awaitChildren hk (hk.task ti))

/-- Every step of the copy, from a state with distinct task ids, writes what `DoneSince` reads. -/
theorem step_doneOut (s : State) (e : Event) (hN : (s.tasks.map (·.id)).Nodup) : DoneOut s (step s e) := by
  unfold step
  by_cases h1 : (e.kind == EventReport) = true
  · simp only [h1, ↓reduceIte]
    exact doneOut_report _ _ _ hN
  by_cases h2 : (e.kind == EventDelivered) = true
  · simp only [h1, h2, Bool.false_eq_true, ↓reduceIte]
    exact doneOut_keeps (NoNew.refl hN [] 0) (KeepsDone.closeOwed (KeepsDone.refl _ hN))
  by_cases h3 : (e.kind == EventPullRequest) = true
  · simp only [h1, h2, h3, Bool.false_eq_true, ↓reduceIte]
    exact doneOut_pullRequestStep _ _ _ hN
  by_cases h4 : (e.kind == EventAgentAvailable) = true
  · simp only [h1, h2, h3, h4, Bool.false_eq_true, ↓reduceIte]
    exact doneOut_agentAvailable _ _ _ _ hN
  by_cases h7 : (e.kind == EventAwaitAgent) = true
  · simp only [h1, h2, h3, h4, h7, Bool.false_eq_true, ↓reduceIte]
    exact doneOut_awaitAgent _ _ _ hN
  by_cases h8 : (e.kind == EventSettle) = true
  · simp only [h1, h2, h3, h4, h7, h8, Bool.false_eq_true, ↓reduceIte]
    unfold settle
    exact doneOut_keeps (NoNew.refl hN [] _) (KeepsDone.returnLacking (Rows.oweCarriedReruns_induct _
      (KeepsDone.joinCarried (KeepsDone.releaseHeldRetro (KeepsDone.endOverRuns
        (KeepsDone.settleAttestations (KeepsDone.releaseVerifying (KeepsDone.refl _ hN))))))
      (fun _ _ _ hx => KeepsDone.oweRerun hx)))
  by_cases h9 : (e.kind == EventSettleStart) = true
  · simp only [h1, h2, h3, h4, h7, h8, h9, Bool.false_eq_true, ↓reduceIte]
    unfold settleStart
    exact doneOut_keeps (NoNew.refl hN [] _) (KeepsDone.endOverRuns (KeepsDone.refl _ hN))
  by_cases h6 : (e.kind == EventWorkPoint && e.point.kind == "start") = true
  · simp only [h1, h2, h3, h4, h7, h8, h9, h6, Bool.false_eq_true, ↓reduceIte]
    exact doneOut_agentAvailable _ _ _ _ hN
  by_cases h10 : (e.kind == EventBackward) = true
  · simp only [h1, h2, h3, h4, h7, h8, h9, h6, h10, Bool.false_eq_true, ↓reduceIte]
    exact doneOut_backward _ _ _ hN
  by_cases h11 : (e.kind == EventRetry) = true
  · simp only [h1, h2, h3, h4, h7, h8, h9, h6, h10, h11, Bool.false_eq_true, ↓reduceIte]
    exact doneOut_restartOut _ _ _ hN (fun _ _ _ hj => (S6Judge.retryJudge_rehold hj).index)
      (fun _ _ _ hj => (S6Judge.retryJudge_enter hj).index)
  by_cases h12 : (e.kind == EventWorkerLost) = true
  · simp only [h1, h2, h3, h4, h7, h8, h9, h6, h10, h11, h12, Bool.false_eq_true, ↓reduceIte]
    exact doneOut_restartOut _ _ _ hN
      (fun _ _ _ hj => by exact absurd hj (S6Judge.workerLostJudge_ne_rehold _ _ _ _ _ _))
      (fun _ _ _ hj => by exact absurd hj (S6Judge.workerLostJudge_ne_enter _ _ _ _ _ _))
  · simp only [h1, h2, h3, h4, h7, h8, h9, h6, h10, h11, h12, Bool.false_eq_true, ↓reduceIte]
    exact doneOut_same hN []

/-! ## The statement -/

/-- Over every event, from every state with distinct task ids on a plan that attests: a task the step leaves done,
that does not merge and that the input does not hold done, holds a pass from every attester that reads it, in the
output's evidence, at its passed head in the output and read at a head of the attester's (`AttestedByAll`, the passes
the gate of the settle reads). So a revoked input (or any task) is done again only as the settle of the attestations
makes it done, once each attester of it attested it again at the head it passed at. -/
def DoneOnlyThroughAttestation (stepFn : State → Event → State × List Effect) : Prop :=
  ∀ (s : State) (e : Event), (s.tasks.map (·.id)).Nodup → s.attests = true →
    ∀ T ∈ (stepFn s e).1.tasks, T.state = TaskDone → merges T = false →
      (∀ U ∈ s.tasks, U.id = T.id → U.state ≠ TaskDone) → AttestedByAll (stepFn s e).1 T.id

/-- The copy's `step` makes a task done only through the settle of the attestations. -/
theorem done_only_through_attestation : DoneOnlyThroughAttestation step := by
  intro s e hN ha T hT hd hm hU
  obtain ⟨x, hx, hD⟩ := step_doneOut s e hN
  rw [hx] at hT ⊢
  obtain ⟨i, hi, rfl⟩ := List.getElem_of_mem hT
  have hgi : x.s.tasks.getD i default = x.s.tasks[i] := by
    rw [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hi, Option.getD_some]
  have hlen : i < s.tasks.length := by rw [← length_of_shape hD.2.1]; exact hi
  have hsi : s.tasks.getD i default = s.tasks[i] := by
    rw [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hlen, Option.getD_some]
  have hsh := getD_shape hD.2.1 i
  rw [hgi, hsi] at hsh
  rcases hD.2.2 i (by rw [hgi]; exact hd) with h1 | h1 | h1 | h1
  · rw [hsi] at h1
    exact absurd h1 (hU s.tasks[i] (List.getElem_mem hlen) (shape_eq hsh).1.symm)
  · rw [hgi] at h1
    exact absurd h1 (by rw [hm]; decide)
  · rw [ha] at h1
    exact absurd h1 (by decide)
  · have hNx : (x.s.tasks.map (·.id)).Nodup := by rw [ids_of_shape hD.2.1]; exact hN
    rw [attestedByAll_iff, ← hgi, taskOf_at hNx hi]
    exact h1

/-- The statement's case occurs: a settle makes done a passed task, which does not merge, whose attestation is
complete (`SettleAttest.completeCase`). -/
theorem done_only_through_attestation_coverage :
    (SettleAttest.completeCase.s.tasks.map (·.id)).Nodup ∧ SettleAttest.completeCase.s.attests = true ∧
    (SettleAttest.completeCase.s.tasks.getD 0 default).state = TaskPassed ∧
    ((step SettleAttest.completeCase.s (NewSettle 300)).1.tasks.getD 0 default).state = TaskDone ∧
    merges ((step SettleAttest.completeCase.s (NewSettle 300)).1.tasks.getD 0 default) = false := by
  decide +kernel

/-- info: 'Workflow.done_only_through_attestation' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms done_only_through_attestation
/--
info: 'Workflow.done_only_through_attestation_coverage' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms done_only_through_attestation_coverage

end Workflow

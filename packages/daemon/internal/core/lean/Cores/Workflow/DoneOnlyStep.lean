import Cores.Workflow.DoneOnlyWalk
import Cores.Workflow.TestingFrame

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
request's event names, which stands at its implementation step, and the settle's move of a task that runs. The testing
decision (`decideTesting`) moves on or back only a task that runs, and the tester's evidence it writes
(`settleTesterEvidence`) sets a verdict only on an entry that holds none, so it keeps every pass the walk reads
(`Reached.testerEvidence`). A report reaches its move through `C5Reach.ReachAt` (`C5Reach.lean`).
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

/-- A stepping the walk reached, after a write that keeps the walk from every reference. -/
theorem Reached.of_keeps {s : State} {x y : Stepping} (h : Reached s x) (hk : ∀ a, KeepsDone a x → KeepsDone a y) :
    Reached s y := by
  obtain ⟨a, ha, hx⟩ := h
  exact ⟨a, ha, hk a hx⟩

/-- Every attester's pass a state holds stays in evidence that keeps each of its passes. -/
theorem attested_of_passes {s : State} {E : List Attestation}
    (he : ∀ e ∈ s.evidence, e.verdict = VerdictPass → e ∈ E) {id head : String} (hA : AttestedAtHead s id head) :
    AttestedAtHead { s with evidence := E } id head := by
  intro X hX k hk hp hin
  obtain ⟨e, he', h1, h2, h3, h4, h5, h6⟩ := hA X hX k hk hp
    (by first
      | exact hin
      | rwa [attestedInputs_shape (s := { s with evidence := E }) (s' := s) rfl rfl rfl] at hin)
  exact ⟨e, he e he' h4, h1, h2, h3, h4, h5, h6⟩

/-- The tester's evidence (`settleTesterEvidence`) writes a verdict only on an entry that holds none: each entry that
holds one stays at its index. -/
theorem settleTesterEvidence_verdict (q : Stepping) (ti : Nat) (row : Row) (entry : Run) (fails : Bool) (k : Nat)
    (x : Attestation) (hk : q.s.evidence[k]? = some x) (hx : x.verdict ≠ "") :
    (settleTesterEvidence q ti row entry fails).s.evidence[k]? = some x := by
  unfold settleTesterEvidence
  simp only [Id.run_bind, Id.run_pure]
  refine (SettleFrame.forIn_pos (β := Stepping × Nat) _ _ _
    (fun n y => y.2 = n ∧ ∀ k (x : Attestation), q.s.evidence[k]? = some x → x.verdict ≠ "" →
      y.1.s.evidence[k]? = some x) ?h0 ?hs).2 k x hk hx
  case h0 => exact ⟨rfl, fun _ _ h _ => h⟩
  case hs =>
    rintro n _ ⟨st', i⟩ ⟨hi, hb⟩
    dsimp only at hi hb ⊢
    subst hi
    split
    · exact ⟨_, rfl, rfl, hb⟩
    · rename_i hc
      have hv : (q.s.evidence.getD i default).verdict = "" :=
        TestingFrame.eq_of_not_bne fun h' => hc (by rw [h', Bool.or_true])
      refine ⟨_, rfl, rfl, fun j y hj hy => ?_⟩
      try dsimp only
      by_cases hji : j = i
      · subst hji
        rw [List.getD_eq_getElem?_getD, hj, Option.getD_some] at hv
        exact absurd hv hy
      · rw [List.getElem?_set_ne (Ne.symm hji)]
        exact hb j y hj hy

/-- The tester's evidence keeps a stepping the walk reached: the walk reaches it from the reference with that
evidence, which holds every pass the reference holds (`settleTesterEvidence_verdict`), so a task the gate made done
keeps its attesters' passes. -/
theorem Reached.testerEvidence {s : State} {q : Stepping} (h : Reached s q) (ti : Nat) (row : Row) (entry : Run)
    (fails : Bool) : Reached s (settleTesterEvidence q ti row entry fails) := by
  obtain ⟨a, ha, hk⟩ := h
  obtain ⟨E, hE⟩ := TestingFrame.settleTesterEvidence_eq q ti row entry fails
  have hpass : ∀ e ∈ a.s.evidence, e.verdict = VerdictPass → e ∈ E := by
    intro e he hp
    rw [← hk.2.2.1] at he
    obtain ⟨j, hj, rfl⟩ := List.getElem_of_mem he
    have h1 := settleTesterEvidence_verdict q ti row entry fails j _ (List.getElem?_eq_getElem hj)
      fun h0 => absurd (hp.symm.trans h0) (by decide)
    rw [hE] at h1
    exact List.mem_of_getElem? h1
  rw [hE]
  refine ⟨{ a with s.evidence := E }, NoNew.same ha rfl rfl, hk.1, hk.2.1, rfl, hk.2.2.2.1, fun i => ?_⟩
  obtain ⟨hsh, hd⟩ := hk.task i
  refine ⟨hsh, fun hD => ?_⟩
  rcases hd hD with h1 | h1 | h1 | h1
  · exact Or.inl h1
  · exact Or.inr (Or.inl h1)
  · exact Or.inr (Or.inr (Or.inl h1))
  · exact Or.inr (Or.inr (Or.inr (attested_of_passes hpass h1)))

/-- Each write of the testing decision of the task at `ti` keeps a stepping the walk reached: its notices, asks, told
marks, pending bounds and the time a task moved keep the tasks, the evidence and the plan; the tester's evidence keeps
every pass (`Reached.testerEvidence`); and it moves on or back a task whose tester's report stands, which runs
(`TestingFrame.standingTester_ok`), so no gate of the walk made it done. -/
theorem testingReached (s : State) (st : Stepping) (ti : Nat) : TestingFrame.Keeps (Reached s) st ti where
  emit := fun _ _ _ h => h.of_keeps fun _ hx => KeepsDone.emit hx
  told := fun _ _ h => h.of_keeps fun _ hx => KeepsDone.mk hx rfl rfl rfl
  bounds := fun _ _ h => h.of_keeps fun _ hx => KeepsDone.mk hx rfl rfl rfl
  evidence := fun _ row entry fails _ h => h.testerEvidence ti row entry fails
  movedAt := fun _ _ h => h.of_keeps fun _ hx => KeepsDone.mk hx rfl rfl rfl
  moveOn := fun q _ _ _ hq hS _ h => by
    have hrun := (TestingFrame.standingTester_ok hS).2.1
    rw [← hq] at hrun
    exact h.of_keeps fun _ hx => KeepsDone.moveOn hx fun hd => absurd (hrun.symm.trans hd) (by decide)
  returnWork := fun q _ _ _ _ _ hq hS _ _ _ h => by
    have hlt := TestingFrame.standing_lt hS
    rw [← hq] at hlt
    exact h.of_keeps fun _ hx => KeepsDone.returnWork hx hlt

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

/-- A reviewer's round: its approval or rejection writes evidence before any task is made done, then the move (of the
round's own task, the reference's) or the return keeps `KeepsDone` from there; a stuck round writes no task. -/
theorem settleRound_reached {s : State} {x : Stepping} {ti : Nat} {row : Row} {before : Round} {at' : Core.Time}
    {c : Handoff} {n : Notice} {w : StepRecord} (h : NoNew s x) (hti : ti < x.s.tasks.length) :
    Reached s (settleRound x ti row before at' c n w) := by
  have hx : KeepsDone x x := NoNew.toKeeps h
  unfold Workflow.settleRound
  dsimp only
  generalize hrr : reviewRound x.s (x.s.tasks.getD ti default) row at' = rr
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
  have hO : ∀ {y : Stepping}, NoNew s y → Reached s (openRound y ti w) := fun hy =>
    (NoNew.same hy (openRound_tasks _ _ _) (by obtain ⟨last, he⟩ := openRound_state _ ti w; rw [he])).reached
  by_cases c1 : (rr.outcome == RoundOutcome.roundRejected) = true
  · rw [ite_eq_left c1]
    by_cases c2 : (!R.1) = true
    · rw [ite_eq_left c2]
      obtain ⟨⟨told, last, hs⟩, -, -⟩ := tellRejection_shape R.2 (x.s.tasks.getD ti default) row rr.other
      exact hO (NoNew.same hR (by simp only [Id.run_pure, hs]) (by simp only [Id.run_pure, hs]))
    · rw [ite_eq_right c2]; exact ⟨_, hR, KeepsDone.returnWork hR.toKeeps hti'⟩
  · rw [ite_eq_right c1]
    by_cases c3 : (rr.outcome == RoundOutcome.roundApproved) = true
    · rw [ite_eq_left c3]
      by_cases c4 : (!P.1) = true
      · rw [ite_eq_left c4]; exact hO hA
      · rw [ite_eq_right c4]; exact ⟨_, hA, KeepsDone.moveOn hA.toKeeps (DoneBefore.self _ _)⟩
    · rw [ite_eq_right c3]
      refine ⟨x, h, ?_⟩
      repeat' first
        | exact KeepsDone.openRound (KeepsDone.tellStuckMergeState hx)
        | exact KeepsDone.openRound (KeepsDone.stuckRound hx)
        | exact KeepsDone.openRound hx
        | kd_step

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
  | settleRound row before at' c n w hp =>
    have hP := pre_noNew hN hp
    exact settleRound_reached hP (by rw [length_of_shape hP.2.2.1]; exact hti)
  | testing hp => exact TestingFrame.decideTesting_keeps (testingReached s _ _) (pre_noNew hN hp).reached _
  | plain f hq hr ih =>
    obtain ⟨a, ha, hk⟩ := ih
    exact ⟨a, ha, KeepsDone.emit hk⟩
  | ite _ _ iha ihb =>
    split
    · exact iha
    · exact ihb

/-! ## The events -/

/-- What the statement reads of a step's output: a stepping whose state it is, `DoneSince` from the input. -/
def DoneOut (s : State) (out : State × List Effect) : Prop := ∃ x : Stepping, out.1 = x.s ∧ DoneSince s x

theorem doneOut_same {s : State} (hN : (s.tasks.map (·.id)).Nodup) (E : List Effect) : DoneOut s (s, E) :=
  ⟨{ s, effects := E, «at» := 0 }, rfl, (NoNew.refl hN E 0).doneSince⟩

theorem doneOut_of {s : State} {X : Stepping} (h : DoneSince s X) : DoneOut s (X.s, X.effects) := ⟨X, rfl, h⟩

theorem doneOut_keeps {s : State} {a X : Stepping} (ha : NoNew s a) (h : KeepsDone a X) :
    DoneOut s (X.s, X.effects) :=
  doneOut_of (ha.keeps h)

theorem doneOut_refuse {s : State} {a X : Stepping} {status : Int64} {code w : String} (ha : NoNew s a)
    (h : KeepsDone a X) : DoneOut s (refuse X status code w) :=
  doneOut_keeps ha (KeepsDone.emit (f := { (default : Effect) with kind := EffectRefuse, refuse := { status, code, words := w } }) h)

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

/-- An own pull request's event moves at most the task it names, from the walk's reference itself (its tasks are the
input's), so the move is of a task no gate of the walk made done (`DoneBefore`). -/
theorem doneOut_pullRequestEvent (s : State) (t : Core.Time) (p : PullRequestEvent)
    (hN : (s.tasks.map (·.id)).Nodup) : DoneOut s (pullRequestEvent s t p) := by
  have ha : NoNew s { s := { s with pullRequest := p.pullRequest }, effects := [], «at» := t } :=
    NoNew.same (NoNew.refl hN [] t) rfl rfl
  unfold pullRequestEvent
  simp (config := { zeta := false, zetaHave := false }) only [↓zetaData, ↓pairMatch, ite_app, ite_app2, Id.run_pure,
    Id.run_bind]
  repeat' split
  all_goals first
    | exact doneOut_same hN []
    | exact ⟨_, rfl, ha.doneSince⟩
    | (refine doneOut_keeps (a := { s := { s with pullRequest := p.pullRequest }, effects := [], «at» := t }) ha ?_
       repeat' kd_step
       all_goals first
         | exact fun hd => Or.inl hd
         | exact (C5Frames.taskIndex_found (l := s.tasks) (id := p.task) (by simp_all)).1)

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

/-- The `testing` event: each write of its decisions keeps a stepping the walk reached from the input
(`testingReached`), as do the settle of the attestations and the drop of a pending bound. -/
theorem doneOut_testing (s : State) (at_ : Core.Time) (e : TestingEvent) (hN : (s.tasks.map (·.id)).Nodup) :
    DoneOut s (testingEvent s at_ e) :=
  TestingFrame.testingEvent_keeps (Reached s) (DoneOut s) s at_ e (NoNew.refl hN [] at_).reached
    (fun st ti _ => testingReached s st ti) (fun _ h => h.of_keeps fun _ hx => KeepsDone.settleAttestations hx)
    (fun _ _ h => h.of_keeps fun _ hx => KeepsDone.mk hx rfl rfl rfl)
    (fun _ h => by obtain ⟨a, ha, hk⟩ := h; exact doneOut_keeps ha hk)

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
    exact doneOut_pullRequestEvent _ _ _ hN
  by_cases h4 : (e.kind == EventAgentAvailable) = true
  · simp only [h1, h2, h3, h4, Bool.false_eq_true, ↓reduceIte]
    exact doneOut_agentAvailable _ _ _ _ hN
  by_cases h7 : (e.kind == EventAwaitAgent) = true
  · simp only [h1, h2, h3, h4, h7, Bool.false_eq_true, ↓reduceIte]
    exact doneOut_awaitAgent _ _ _ hN
  by_cases h8 : (e.kind == EventSettle) = true
  · simp only [h1, h2, h3, h4, h7, h8, Bool.false_eq_true, ↓reduceIte]
    unfold settle
    exact doneOut_keeps (NoNew.refl hN [] _) (KeepsDone.returnLacking (KeepsDone.joinCarried
      (KeepsDone.releaseHeldRetro (KeepsDone.endOverRuns (KeepsDone.settleAttestations
        (KeepsDone.releaseVerifying (KeepsDone.refl _ hN)))))))
  by_cases h9 : (e.kind == EventSettleStart) = true
  · simp only [h1, h2, h3, h4, h7, h8, h9, Bool.false_eq_true, ↓reduceIte]
    unfold settleStart
    exact doneOut_keeps (NoNew.refl hN [] _) (KeepsDone.endOverRuns (KeepsDone.refl _ hN))
  by_cases h6 : (e.kind == EventWorkPoint && e.point.kind == "start") = true
  · simp only [h1, h2, h3, h4, h7, h8, h9, h6, Bool.false_eq_true, ↓reduceIte]
    exact doneOut_agentAvailable _ _ _ _ hN
  by_cases h10 : (e.kind == EventTesting) = true
  · simp only [h1, h2, h3, h4, h7, h8, h9, h6, h10, Bool.false_eq_true, ↓reduceIte]
    exact doneOut_testing _ _ _ hN
  · simp only [h1, h2, h3, h4, h7, h8, h9, h6, h10, Bool.false_eq_true, ↓reduceIte]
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
/-- info: 'Workflow.DoneOnly.testingReached' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms DoneOnly.testingReached
/-- info: 'Workflow.doneOut_testing' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms doneOut_testing

end Workflow

import Cores.ProgressLine.Workflow.ProgressCloseRead
import Cores.ProgressLine.Workflow.AttestHeadScope
import Cores.ProgressLine.Workflow.ProgressKept

namespace ProgressLine
open _root_.Workflow

/-!
# What the close leaves of the attesting tasks (INFRA-6532)

`attestSettled_of_rel`: where the close's result `S` keeps the invariant, records a read head with every pass in its
evidence (`PassReadHead`, a part of `Kept`), holds none of the excluded configurations (`Excluded`), stands to the
state `A` the settle's last pass read as the close leaves it (`CloseRel`: each task as `A` had it, or moved from a
running or passed task to a state that is neither passed nor waiting for its attestation, its view kept; an attesting
task of `S` not returned by the last pass, and not rejoined where a rejoin moves it), and stands to the settle's
fixpoint `Z` as `FixRel` says (each task as `Z` had it or moved, the evidence and the attesting tasks' rows kept, and
neither the rerun of the done attesters nor the next pass of `Z` changes anything), every open attesting task of `S`
has its read due or waits for a task as `AttestSettled` asks.

The proof reads each open attesting task `t`:

* a need that is not finished, or an input that has not passed at a head and is not finished, is a `WaitsFor` edge
  down the plan (`DownEdge`); a finished input with no head is `HeadsRecorded`'s finding. So the needs are done and the
  join is ready, and on `A` and on `Z` the join, its currency and the attestation heads read as on `S`.
* its own attestation covers its inputs: else an input fails the check on its own evidence. A current pass with no
  read head is no such failure (`PassReadHead`, `not_noReadHead`). Where the attester implements, the failure is a
  finding (`OwnAttestationStale`, `FailedAtHead`); where it implements nothing and is not on main, the fixpoint's pass
  would rejoin it (`uncovered_input`, `fix_rule`); where it is on main, it waits at a step (an open task on main has not
  passed), whose work stands (`WorkNotStanding`), so the fixpoint's pass would move it on, its gate open on main.
* every attester its attestation reaches covers: else that attester is open and waits as `AttestSettled` asks, or is
  finished and `t` waits for an input of its own that has not passed (`WaitsFor.throughFinished`), or is finished with
  every input passed: a done one the rerun takes would be rerun from the fixpoint (`rerun_back`), a passed one the
  settle's rejoin takes would be rejoined (`rejoin_back`), and any other is `FinishedAttesterUncovered`; so the
  attestation is complete on `Z` (`covered_back`, `reach_back`).
* passed: the last pass did not return or rejoin it, so its own head's read stands (or its read is due on `S`), its
  pull request did not move after the pass, and, where it implements, the read lacks no input. Then each finish
  condition holds on `Z`, or the task is a passed merge task, which `Kept` excludes (`PassedNoMerge`,
  `no_passed_merge`), and the fixpoint's pass would make it done. A
  task that neither implements nor merges passes the attestation-head fence (`AttestHeadScope.fence_scope`, LEGION
  2026-12-18 08:34Z), so the fixpoint's finish makes it done (`AttestHeadScope.tester_finishes`).
* waiting at a step that does not merge: its work does not stand where it implements or is on main
  (`WorkNotStanding`), it waits for an input that has not passed, or the fixpoint's pass would rejoin it, enter its
  review again or move it on.
* waiting at the merge's gate: another open task is a gate edge; else, on main its gate is open; off main, its read is
  due, or the last pass returns or rejoins it (a read that lacks an attestation head its gate needs, of a task that
  implements nothing, is rejoined: `gateReadLacksHead`, LEGION 2026-12-18 19:40Z), or its gate is open on `Z`, which
  the fixpoint's pass would read (`fix_rule`).
-/

namespace Workflow
namespace Progress
namespace Close

/-! ## What the close leaves of a task -/

/-- What the close leaves of a task after its settle's last pass read it: the task as it was, or, where it ran or
passed, the task of the same view moved to a state that is neither passed nor waiting for its attestation (returned,
rejoined, released from its wait for its agent), or verifying where it merges (its merge taken). -/
def CloseMoved (x y : Task) : Prop :=
  y = x ∨ (SameView x y ∧ (x.state = TaskRunning ∨ x.state = TaskPassed) ∧
    ((y.state = TaskRunning ∧ y.wait ≠ WaitAttestation) ∨ y.state = TaskAwaitingChildren ∨
      (y.state = TaskVerifying ∧ merges y = true)))

/-- The close's result `S` read against the state `A` its settle's last pass read. -/
structure CloseRel (A S : State) : Prop where
  length : S.tasks.length = A.tasks.length
  moved : ∀ j, CloseMoved (A.tasks.getD j default) (S.tasks.getD j default)
  attesting : ∀ j, Attesting (S.tasks.getD j default) →
    returnsLacking A (A.tasks.getD j default) = false ∧
    (rejoinsUnread A (A.tasks.getD j default) = true →
      (stepAt (A.tasks.getD j default) (firstAttesting (A.tasks.getD j default))).2 = false)
  evidence : S.evidence = A.evidence
  attests : S.attests = A.attests
  lingers : S.lingers = A.lingers
  outOfWorkflow : S.outOfWorkflow = A.outOfWorkflow
  runs : ∀ id p, (latestRunAt A.runs id p).2 = true → (latestRunAt S.runs id p).2 = true

theorem CloseMoved.view {x y : Task} (h : CloseMoved x y) : SameView x y := by
  rcases h with rfl | ⟨h, -⟩
  · exact SameView.refl _
  · exact h

theorem CloseRel.views {A S : State} (h : CloseRel A S) : ViewsAgree A.tasks S.tasks :=
  ⟨h.length, fun j => (h.moved j).view⟩

theorem passed_ne_running : TaskPassed ≠ TaskRunning := by decide
theorem passed_ne_awaiting : TaskPassed ≠ TaskAwaitingChildren := by decide
theorem passed_ne_verifying : TaskPassed ≠ TaskVerifying := by decide
theorem running_ne_awaiting : TaskRunning ≠ TaskAwaitingChildren := by decide
theorem running_ne_verifying : TaskRunning ≠ TaskVerifying := by decide

theorem closeMoved_attesting {x y : Task} (h : CloseMoved x y) (ha : Attesting y) : y = x := by
  rcases h with h | ⟨-, -, ⟨hr, hw⟩ | hs | ⟨hs, -⟩⟩
  · exact h
  · rcases ha with hp | ⟨-, hw'⟩
    · rw [hp] at hr; exact absurd hr passed_ne_running
    · exact absurd hw' hw
  · rcases ha with hp | ⟨hr, -⟩
    · rw [hp] at hs; exact absurd hs passed_ne_awaiting
    · rw [hr] at hs; exact absurd hs running_ne_awaiting
  · rcases ha with hp | ⟨hr, -⟩
    · rw [hp] at hs; exact absurd hs passed_ne_verifying
    · rw [hr] at hs; exact absurd hs running_ne_verifying

theorem closeMoved_passed {x y : Task} (h : CloseMoved x y) (hp : stepsPassed y = true) : y = x ∨ merges y = true := by
  rcases h with h | ⟨-, -, ⟨hr, -⟩ | hs | ⟨-, hm⟩⟩
  · exact Or.inl h
  · simp [stepsPassed, hr, TaskRunning, TaskPassed, TaskVerifying, TaskDone] at hp
  · simp [stepsPassed, hs, TaskAwaitingChildren, TaskPassed, TaskVerifying, TaskDone] at hp
  · exact Or.inr hm

/-- A done task the close leaves is the one it read: the close moves no task to done. -/
theorem closeMoved_done {x y : Task} (h : CloseMoved x y) (hd : y.state = TaskDone) : y = x := by
  rcases h with h | ⟨-, -, ⟨hr, -⟩ | hs | ⟨hs, -⟩⟩
  · exact h
  · rw [hr] at hd; exact absurd hd (by decide)
  · rw [hs] at hd; exact absurd hd (by decide)
  · rw [hs] at hd; exact absurd hd (by decide)

/-- A verifying task the close read it leaves as it was: the close moves only a running or passed task. -/
theorem closeMoved_verifying {x y : Task} (h : CloseMoved x y) (hv : x.state = TaskVerifying) : y = x := by
  rcases h with h | ⟨-, hx | hx, -⟩
  · exact h
  · rw [hv] at hx; exact absurd hx (by decide)
  · rw [hv] at hx; exact absurd hx (by decide)

/-! ## Small readings -/

theorem stepsPassed_of_finished {u : Task} (h : Finished u = true) : stepsPassed u = true := by
  unfold Finished inputDone isDone standsOnMain at h
  unfold stepsPassed
  simp only [Bool.or_eq_true, Bool.and_eq_true, beq_iff_eq] at h ⊢
  rcases h with (h | h) | ⟨h, -⟩
  · exact Or.inl (Or.inr h)
  · exact Or.inr h
  · simpa [stepsPassed] using h

theorem onMain_false_of_open {t : Task} (hF : Finished t = false) (hp : stepsPassed t = true) :
    onMain t = false := by
  cases h : onMain t
  · rfl
  · have : Finished t = true := by simp [Finished, inputDone, standsOnMain, hp, h]
    rw [hF] at this; exact absurd this (by decide)

theorem stepsPassed_of_passed {t : Task} (h : t.state = TaskPassed) : stepsPassed t = true := by
  simp [stepsPassed, h]

theorem taskOf_mem {tasks : List Task} (hN : (tasks.map (·.id)).Nodup) {u : Task} (hu : u ∈ tasks) :
    taskOf tasks u.id = (u, true) := by
  have h1 := Rows.taskOf_getD hN hu
  have h2 : (taskOf tasks u.id).2 = true := by
    unfold taskOf
    have hf : (taskIndex tasks u.id).2 = true := (_root_.ProgressLine.Workflow.taskIndex_found (List.mem_map_of_mem hu)).1
    simp [hf]
  exact Prod.ext h1 h2

/-- A need of a task of the state, and an implementation input, does not merge. -/
theorem input_not_merges {s : State} (hI : Inv s) {t u : Task} (ht : t ∈ s.tasks) (hu : u ∈ s.tasks)
    (h : u.id ∈ t.needs ++ implementationInputs s.tasks t) : merges u = false := by
  have hM := hI.1.2.2.2.2.1
  obtain ⟨rank, hrank⟩ := hI.1.2.2.2.1
  cases hmu : merges u
  · rfl
  · exfalso
    rcases List.mem_append.mp h with h | h
    · exact hM.2 t ht u hu hmu h
    · obtain ⟨-, w, hw, hn⟩ := implementationInputs_rank hrank ht _ h
      exact hM.2 w hw u hu hmu hn

/-- The id of an implementation input names a task of the state that implements. -/
theorem implInput_task {s : State} (hI : Inv s) {t : Task} {id : String} (h : id ∈ implementationInputs s.tasks t) :
    ∃ u ∈ s.tasks, u.id = id ∧ implements u = true :=
  (Rows.implementationInputs_spec s.tasks t (nodup_of_inv hI)).2 id h

theorem phase_merging_merges {t : Task} (h : phaseAt t = Merging) : merges t = true := by
  unfold phaseAt stepAt at h
  unfold merges
  split at h
  · exact absurd h (by decide)
  · rw [List.getD_eq_getElem?_getD] at h
    rcases hx : t.line[((t.«at» - 1).toNatClampNeg)]? with _ | x
    · rw [hx] at h; exact absurd h (by decide)
    · rw [hx] at h
      exact List.any_eq_true.mpr ⟨x, List.mem_of_getElem? hx, by simpa using h⟩

/-- `firstAttesting`'s loop. -/
def firstAttestingStep (step : LineStep) (r : Option Int64 × Int64) : Id (ForInStep (Option Int64 × Int64)) :=
  if step.attests = true then pure (ForInStep.done (some r.snd, r.snd)) else pure (ForInStep.yield (none, r.snd + 1))

theorem firstAttesting_loop (t : Task) : ∀ (l : List LineStep) (k : Nat), k + l.length ≤ t.line.length →
    (forIn (m := Id) l ((none : Option Int64), Int64.ofNat (k + 1)) firstAttestingStep).fst = none ∨
    ∃ j, j < t.line.length ∧
      (forIn (m := Id) l ((none : Option Int64), Int64.ofNat (k + 1)) firstAttestingStep).fst =
        some (Int64.ofNat (j + 1)) := by
  intro l
  induction l with
  | nil => intro _ _; exact Or.inl rfl
  | cons x xs ih =>
    intro k hk
    simp only [List.length_cons] at hk
    rw [List.forIn_cons]
    by_cases hx : x.attests = true
    · simp only [firstAttestingStep, hx, ↓reduceIte]
      exact Or.inr ⟨k, by omega, rfl⟩
    · simp only [firstAttestingStep, hx, Bool.false_eq_true, ↓reduceIte]
      have e : Int64.ofNat (k + 1) + 1 = Int64.ofNat (k + 1 + 1) := by
        rw [Int64.ofNat_add (k + 1) 1]; rfl
      show (forIn xs ((none : Option Int64), Int64.ofNat (k + 1) + 1) firstAttestingStep).fst = none ∨ _
      rw [e]
      exact ih (k + 1) (by omega)

/-- The first attesting place of a task with a line is a place of its line. -/
theorem firstAttesting_ok (t : Task) (h0 : 0 < t.line.length) (hN : t.line.length < 2 ^ 62) :
    (stepAt t (firstAttesting t)).2 = true := by
  have hp : ∃ j, j < t.line.length ∧ firstAttesting t = Int64.ofNat (j + 1) := by
    unfold firstAttesting
    simp only [Id.run]
    have hb : (fun step (r : Option Int64 × Int64) =>
        if step.attests = true then (pure (ForInStep.done (some r.snd, r.snd)) : Id _)
        else pure (ForInStep.yield (none, r.snd + 1))) = firstAttestingStep := rfl
    rw [hb]
    have hk := firstAttesting_loop t t.line 0 (by omega)
    have e1 : Int64.ofNat (0 + 1) = 1 := rfl
    rw [e1] at hk
    generalize forIn (m := Id) t.line ((none : Option Int64), (1 : Int64)) firstAttestingStep = st at hk ⊢
    rcases st with ⟨o, p⟩
    rcases hk with h | ⟨j, hj, h⟩
    · simp only at h; subst h; exact ⟨0, h0, rfl⟩
    · simp only at h; subst h; exact ⟨j, hj, rfl⟩
  obtain ⟨j, hj, he⟩ := hp
  rw [he, Rows.stepAt_place t hj hN]

/-! ## An attestation that does not cover -/

/-- An id an attestation of `v` reads names a task of the state. -/
theorem attesterInput_task {S : State} (hI : Inv S) {v : Task} (hv : v ∈ S.tasks) {id : String}
    (h : id ∈ attesterInputs S v) : ∃ w ∈ S.tasks, w.id = id := by
  unfold attesterInputs at h
  split at h
  · rw [List.mem_singleton.mp h]; exact ⟨v, hv, rfl⟩
  · obtain ⟨w, hw, hid, -⟩ := implInput_task hI h; exact ⟨w, hw, hid⟩

/-- A loop whose every step from an unanswered state yields an unanswered state answers nothing. -/
theorem forIn_none_fst {α β γ : Type} (l : List α) (p0 : γ) (f : α → Option β × γ → Id (ForInStep (Option β × γ)))
    (hf : ∀ x ∈ l, ∀ c, ∃ c', f x (none, c) = pure (ForInStep.yield (none, c'))) :
    (forIn l ((none : Option β), p0) f).fst = none := by
  induction l generalizing p0 with
  | nil => rfl
  | cons x xs ih =>
    rw [List.forIn_cons]
    obtain ⟨c', hc⟩ := hf x List.mem_cons_self p0
    simp only [hc, pure_bind]
    exact ih c' fun y hy c => hf y (List.mem_cons_of_mem _ hy) c

/-- The same, for a loop that counts its places from `k0 + 1`, one up at each step. -/
theorem forIn_none_idx {α β : Type} (l : List α) (k0 : Nat)
    (f : α → Option β × Int64 → Id (ForInStep (Option β × Int64)))
    (hf : ∀ j < l.length, ∀ x ∈ l,
      f x (none, Int64.ofNat (k0 + j + 1)) = pure (ForInStep.yield (none, Int64.ofNat (k0 + j + 1) + 1))) :
    (forIn l ((none : Option β), Int64.ofNat (k0 + 1)) f).fst = none := by
  induction l generalizing k0 with
  | nil => rfl
  | cons x xs ih =>
    rw [List.forIn_cons]
    have h0 := hf 0 (by simp) x List.mem_cons_self
    simp only [Nat.add_zero] at h0
    simp only [h0, pure_bind]
    have e : Int64.ofNat (k0 + 1) + 1 = Int64.ofNat (k0 + 1 + 1) := by rw [Int64.ofNat_add (k0 + 1) 1]; rfl
    rw [e]
    refine ih (k0 + 1) fun j hj y hy => ?_
    have := hf (j + 1) (by simp; omega) y (List.mem_cons_of_mem _ hy)
    rw [show k0 + (j + 1) + 1 = k0 + 1 + j + 1 by omega] at this
    exact this

/-- The same, from place 1. -/
theorem forIn_none_one {α β : Type} (l : List α) (f : α → Option β × Int64 → Id (ForInStep (Option β × Int64)))
    (hf : ∀ j < l.length, ∀ x ∈ l,
      f x (none, Int64.ofNat (j + 1)) = pure (ForInStep.yield (none, Int64.ofNat (j + 1) + 1))) :
    (forIn l ((none : Option β), (1 : Int64)) f).fst = none :=
  forIn_none_idx l 0 f fun j hj x hx => by rw [Nat.zero_add]; exact hf j hj x hx

theorem id_bind_eq {α β : Type} (m : Id α) (k : α → Id β) : (m >>= k) = k m := rfl

/-- **What an attestation that does not cover names**: an attesting place of the task and an input its attestation
there reads where `attesterCovered`'s check fails (`coverFails`). -/
theorem attesterCovered_false {s : State} {t : Task} (h : attesterCovered s t = false) :
    AtAttestedInput s t (fun p id => coverFails s t p id = true) := by
  refine Classical.byContradiction fun hno => ?_
  have H : ∀ k < t.line.length, isStepPlace t (Int64.ofNat (k + 1)) = true →
      ∀ id ∈ attestedInputs s t (Int64.ofNat (k + 1)), coverFails s t (Int64.ofNat (k + 1)) id = false :=
    fun k hk hp id hid => by
      cases hc : coverFails s t (Int64.ofNat (k + 1)) id
      · rfl
      · exact absurd ⟨k, hk, hp, id, hid, hc⟩ hno
  revert h
  unfold attesterCovered
  simp only [Id.run]
  rw [id_bind_eq, forIn_none_one]
  · simp
  · intro j hj x _
    by_cases hp : isStepPlace t (Int64.ofNat (j + 1)) = true
    · simp only [hp, ↓reduceIte]
      rw [id_bind_eq, forIn_none_fst]
      intro id hid u
      have := H j hj hp id hid
      unfold coverFails at this
      exact ⟨(), by simp only [this, Bool.false_eq_true, ↓reduceIte]⟩
    · have hp' : isStepPlace t (Int64.ofNat (j + 1)) = false := by simpa using hp
      simp only [hp', Bool.false_eq_true, ↓reduceIte]

/-- An input of an attesting place is an input of the task's attestation. -/
theorem attestedInputs_sub {s : State} {t : Task} {p : Int64} {id : String} (h : id ∈ attestedInputs s t p) :
    id ∈ attesterInputs s t := by
  unfold attestedInputs at h
  unfold attesterInputs
  by_cases ha : s.attests = true
  · by_cases hok : (stepAt t p).2 = true ∧ (stepAt t p).1.attests = true
    · by_cases hi : implements t = true
      · simp only [ha, hok.1, hok.2, hi, Bool.not_true, Bool.or_false, Bool.false_eq_true, ↓reduceIte] at h ⊢
        split at h
        · simp at h
        · exact h
      · simp only [ha, hok.1, hok.2, hi, Bool.not_true, Bool.or_false, Bool.false_eq_true, ↓reduceIte] at h ⊢
        exact (List.mem_filter.1 h).1
    · exfalso
      have : ((stepAt t p).2 = false ∨ (stepAt t p).1.attests = false) := by
        by_cases h1 : (stepAt t p).2 = true
        · exact Or.inr (by simpa using fun h2 => hok ⟨h1, h2⟩)
        · exact Or.inl (by simpa using h1)
      rcases this with h1 | h1 <;> simp [ha, h1] at h
  · simp [ha] at h

/-- An input of an attesting place is an id an attestation of the task attests (`Close.attestedIds`: a task carried
from an ended change whose work did not merge is no input, LEGION 2026-12-19 07:25:55Z). -/
theorem attestedInputs_ids {s : State} {t : Task} {p : Int64} {id : String} (h : id ∈ attestedInputs s t p) :
    id ∈ Close.attestedIds s t := by
  unfold attestedInputs at h
  unfold Close.attestedIds
  by_cases ha : s.attests = true
  · by_cases hok : (stepAt t p).2 = true ∧ (stepAt t p).1.attests = true
    · by_cases hi : implements t = true
      · simp only [ha, hok.1, hok.2, hi, Bool.not_true, Bool.or_false, Bool.false_eq_true, ↓reduceIte] at h ⊢
        split at h
        · simp at h
        · exact h
      · simp only [ha, hok.1, hok.2, hi, Bool.not_true, Bool.or_false, Bool.false_eq_true, ↓reduceIte] at h ⊢
        exact h
    · exfalso
      have : ((stepAt t p).2 = false ∨ (stepAt t p).1.attests = false) := by
        by_cases h1 : (stepAt t p).2 = true
        · exact Or.inr (by simpa using fun h2 => hok ⟨h1, h2⟩)
        · exact Or.inl (by simpa using h1)
      rcases this with h1 | h1 <;> simp [ha, h1] at h
  · simp [ha] at h

/-- An id an attestation of the task attests is an input of its attestation. -/
theorem attestedIds_sub {s : State} {t : Task} {id : String} (h : id ∈ Close.attestedIds s t) :
    id ∈ attesterInputs s t := by
  unfold Close.attestedIds at h
  unfold attesterInputs
  cases hi : implements t
  · simp only [hi, Bool.false_eq_true, ↓reduceIte] at h ⊢
    exact (List.mem_filter.1 h).1
  · simpa [hi] using h

/-- A failed check whose input passed at a recorded head is stale evidence, or a verdict other than a pass at the
input's current head: where every pass records a read head (`PassReadHead`), a current pass fails no check
(`not_noReadHead`). -/
theorem stale_or_failAtHead {s : State} {t : Task} {p : Int64} {id : String} (hP : PassReadHead s)
    (hc : coverFails s t p id = true) (hph : (taskOf s.tasks id).1.passedHead ≠ "")
    (hsp : id ≠ t.id → stepsPassed (taskOf s.tasks id).1 = true) :
    EvidenceStale s t p id ∨ FailAtHead s t p id := by
  have hnr := not_noReadHead (t := t) (p := p) (id := id) hP
  unfold coverFails at hc
  unfold EvidenceStale FailAtHead
  generalize evidenceOf s.evidence id t.id p = e at hc hnr ⊢
  rcases e with ⟨a, ok⟩
  cases ok
  · exact Or.inl (Or.inl rfl)
  · by_cases hs : a.sourceHead = (taskOf s.tasks id).1.passedHead
    · by_cases hv : a.verdict = VerdictPass
      · refine absurd ⟨rfl, hs, hv, ?_⟩ hnr
        have hph' : ((taskOf s.tasks id).1.passedHead == "") = false := by simpa using hph
        have hs' : (a.sourceHead != (taskOf s.tasks id).1.passedHead) = false := by simpa using hs
        have hv' : (a.verdict != VerdictPass) = false := by simpa using hv
        have hid' : (id != t.id && !stepsPassed (taskOf s.tasks id).1) = false := by
          by_cases hid : id = t.id
          · simp [hid]
          · simp [hsp hid]
        simp only [Bool.not_true, Bool.false_or, hph', hid', hs', hv', Bool.or_false] at hc
        simpa using hc
      · exact Or.inr ⟨rfl, hs, hv⟩
    · exact Or.inl (Or.inr hs)

/-- A check `attesterCovered` makes that fails makes it answer false: `DoneOnly.attesterCovered_spec`'s converse. -/
theorem attesterCovered_false_of {s : State} {t : Task}
    (h : AtAttestedInput s t (fun p id => coverFails s t p id = true)) : attesterCovered s t = false := by
  obtain ⟨k, hk, hp, id, hid, hc⟩ := h
  cases hcov : attesterCovered s t
  · rfl
  · have := DoneOnly.attesterCovered_spec hcov k hk hp id hid
    unfold DoneOnly.coverBad at this
    unfold coverFails at hc
    rw [this] at hc
    exact absurd hc (by decide)

/-- An attesting task's state reads the plan's attests (`Carried`). -/
theorem attests_of_attesting {s : State} (hI : Inv s) {t : Task} (ht : t ∈ s.tasks) (ha : Attesting t) :
    s.attests = true := by
  obtain ⟨-, -, -, hatt, -, -, -, -, -⟩ := carried_of_inv hI ht
  apply hatt
  rcases ha with h | ⟨-, h⟩
  · exact Or.inl h
  · exact Or.inr h

/-- An attesting task has a line: a passed task's line is not empty, and a waiting one stands at a step. -/
theorem line_pos_of_attesting {s : State} (hI : Inv s) {t : Task} (ht : t ∈ s.tasks) (ha : Attesting t) :
    0 < t.line.length := by
  obtain ⟨-, -, hst, -, hend, -, -, -, -⟩ := carried_of_inv hI ht
  rcases ha with hp | ⟨hr, hw⟩
  · exact (hend hp).2
  · rcases hst hr with hs | ⟨-, hw'⟩
    · refine Classical.byContradiction fun h0 => ?_
      have hl : t.line = [] := List.eq_nil_of_length_eq_zero (by omega)
      rw [stepAt_nil hl] at hs
      exact absurd hs (by decide)
    · rw [hw] at hw'; exact absurd hw' (by decide)

/-! ## The close's result read against the settle's fixpoint -/

/-- The close's result `S` read against the stepping `Z` the settle of the attestations leaves, a fixpoint of the
rerun of the done attesters and of its pass (`settle_fixpoint_parts`): each task as `Z` had it or moved (`CloseMoved`:
the carried joins, the last pass's returns and rejoins, the engine's acts and the release), the evidence, the plan's
attests, the tree's lingers and whether the issue is out of the workflow kept, and the rows of each attesting task of
`S` kept; `Z` keeps the rows' contract. -/
structure FixRel (Z : Stepping) (S : State) : Prop where
  length : S.tasks.length = Z.s.tasks.length
  moved : ∀ j, CloseMoved (Z.s.tasks.getD j default) (S.tasks.getD j default)
  evidence : S.evidence = Z.s.evidence
  attests : S.attests = Z.s.attests
  lingers : S.lingers = Z.s.lingers
  outOfWorkflow : S.outOfWorkflow = Z.s.outOfWorkflow
  rows : ∀ j, Attesting (S.tasks.getD j default) → ∀ p r,
    rowOf S.rows (S.tasks.getD j default).id p r = rowOf Z.s.rows (S.tasks.getD j default).id p r
  contract : Rows.Contract Z.s
  rerun : rerunDone Z = Z
  fix : settlePass Z = Z

theorem FixRel.views {Z : Stepping} {S : State} (h : FixRel Z S) : ViewsAgree Z.s.tasks S.tasks :=
  ⟨h.length, fun j => (h.moved j).view⟩

/-- An attesting task of `S` is `Z`'s at its index. -/
theorem FixRel.attesting {Z : Stepping} {S : State} (h : FixRel Z S) {t : Task} (ht : t ∈ S.tasks)
    (ha : Attesting t) :
    ∃ j, j < Z.s.tasks.length ∧ S.tasks.getD j default = t ∧ Z.s.tasks.getD j default = t := by
  obtain ⟨j, hj, hjt⟩ := List.getElem_of_mem ht
  have hSj : S.tasks.getD j default = t := by simp [List.getD_eq_getElem?_getD, hj, hjt]
  refine ⟨j, by rw [← h.length]; exact hj, hSj, ?_⟩
  have := closeMoved_attesting (h.moved j) (hSj ▸ ha)
  rw [hSj] at this
  exact this.symm

/-- The rows `S` keeps of an attesting task read alike on `Z`. -/
theorem FixRel.rowAt {Z : Stepping} {S : State} (h : FixRel Z S) {j : Nat}
    (ha : Attesting (S.tasks.getD j default)) (p : Int64) (r : String) :
    rowAt S.rows (S.tasks.getD j default).id p r = rowAt Z.s.rows (S.tasks.getD j default).id p r :=
  SettleAttest.rowAt_of (h.rows j ha) p r

/-- A task of `b` whose steps passed and that does not merge is `a`'s task of its id, where each task of `b` is `a`'s
at its index or moved. -/
theorem taskOf_back {a b : List Task} (hl : b.length = a.length)
    (hm : ∀ j, CloseMoved (a.getD j default) (b.getD j default)) (hN : (b.map (·.id)).Nodup) {u : Task}
    (hu : u ∈ b) (hp : stepsPassed u = true) (hmu : merges u = false) : taskOf a u.id = taskOf b u.id := by
  obtain ⟨j, hj, hju⟩ := List.getElem_of_mem hu
  have hbj : b.getD j default = u := by simp [List.getD_eq_getElem?_getD, hj, hju]
  have hja : j < a.length := by rw [← hl]; exact hj
  have hmv := hm j
  rw [hbj] at hmv
  have haj : a.getD j default = u := by
    rcases closeMoved_passed hmv hp with h | h
    · exact h.symm
    · rw [hmu] at h; exact absurd h (by decide)
  have hV : ViewsAgree a b := ⟨hl, fun j => (hm j).view⟩
  have hNa : (a.map (·.id)).Nodup := by rw [← hV.ids]; exact hN
  have hamem : u ∈ a := by rw [← haj]; exact Rows.getD_mem hja
  rw [taskOf_mem hNa hamem, taskOf_mem hN hu]

/-- The join of `t`, where each id it joins names a task of `b` that passed and does not merge, reads alike on `a`. -/
theorem joinInputs_back {a b : List Task} (hl : b.length = a.length)
    (hm : ∀ j, CloseMoved (a.getD j default) (b.getD j default)) (hN : (b.map (·.id)).Nodup) {t : Task}
    (hIn : ∀ id ∈ t.needs ++ implementationInputs b t, ∃ u ∈ b, u.id = id ∧ stepsPassed u = true ∧ merges u = false) :
    joinInputs a t = joinInputs b t :=
  joinInputs_congr (implementationInputs_agree ⟨hl, fun j => (hm j).view⟩ t).symm fun id hid => by
    obtain ⟨u, hu, rfl, hp, hmu⟩ := hIn id hid
    exact taskOf_back hl hm hN hu hp hmu

theorem stepAt_view {x y : Task} (h : SameView x y) (p : Int64) : stepAt y p = stepAt x p := by
  unfold stepAt; rw [h.2.1]

theorem isStepPlace_view {x y : Task} (h : SameView x y) (p : Int64) : isStepPlace y p = isStepPlace x p := by
  unfold isStepPlace; rw [stepAt_view h]

theorem implementationInputs_view (tasks : List Task) {x y : Task} (h : SameView x y) :
    implementationInputs tasks y = implementationInputs tasks x := by
  unfold implementationInputs needsFuel; rw [h.2.2.1]

theorem lastImplementation_view {x y : Task} (h : SameView x y) : lastImplementation y = lastImplementation x := by
  unfold lastImplementation; rw [h.2.1]

theorem attestedInputs_view (s : State) {x y : Task} (h : SameView x y) (p : Int64) :
    attestedInputs s y p = attestedInputs s x p := by
  unfold attestedInputs
  rw [stepAt_view h, implements_of_view h, lastImplementation_view h, h.1, implementationInputs_view _ h]

theorem attesterInputs_view (s : State) {x y : Task} (h : SameView x y) :
    attesterInputs s y = attesterInputs s x := by
  unfold attesterInputs
  rw [implements_of_view h, h.1, implementationInputs_view _ h]

theorem attestedInputs_agree {a b : State} (h : ViewsAgree a.tasks b.tasks) (ha : b.attests = a.attests) (t : Task)
    (p : Int64) : attestedInputs b t p = attestedInputs a t p := by
  have hf : ∀ id, (taskOf b.tasks id).1.endedUnmerged = (taskOf a.tasks id).1.endedUnmerged := fun id =>
    (h.find id).2.2.2.2.2.2.2.2.2.2.2
  unfold attestedInputs; rw [ha, implementationInputs_agree h t]; simp only [hf]

theorem attesterInputs_agree {a b : State} (h : ViewsAgree a.tasks b.tasks) (u : Task) :
    attesterInputs b u = attesterInputs a u := by
  unfold attesterInputs; rw [implementationInputs_agree h u]

/-- A check `attesterCovered` fails on `Z` fails on `S`, for the task of the same view there: the evidence and the
heads are `Z`'s, and an input of another task that passed on `S`, which does not merge, passed on `Z`. -/
theorem coverFails_back {Z : Stepping} {S : State} (hI : Inv S) (hF : FixRel Z S) {v v' : Task}
    (hv' : v' ∈ S.tasks) (hvv : SameView v v') {p : Int64} {id : String} (hid : id ∈ attestedInputs S v' p)
    (hc : coverFails Z.s v p id = true) : coverFails S v' p id = true := by
  have hV := hF.views
  have hN := nodup_of_inv hI
  obtain ⟨-, hsv⟩ := hV.find id
  have hph : (taskOf S.tasks id).1.passedHead = (taskOf Z.s.tasks id).1.passedHead := hsv.2.2.2.1
  have hsp : id ≠ v'.id → stepsPassed (taskOf S.tasks id).1 = true →
      stepsPassed (taskOf Z.s.tasks id).1 = true := by
    intro hne hs
    have hii : id ∈ implementationInputs S.tasks v' := by
      have h := attestedInputs_sub hid
      unfold attesterInputs at h
      split at h
      · exact absurd (List.mem_singleton.mp h) hne
      · exact h
    obtain ⟨u, hu, rfl, -⟩ := implInput_task hI hii
    rw [taskOf_mem hN hu] at hs
    rw [taskOf_back hV.1 hF.moved hN hu hs (input_not_merges hI hv' hu (List.mem_append_right _ hii)),
      taskOf_mem hN hu]
    exact hs
  unfold coverFails at hc ⊢
  rw [hF.evidence, hvv.1, hph]
  simp only [Bool.or_eq_true, Bool.and_eq_true, bne_iff_ne, ne_eq, Bool.not_eq_true'] at hc ⊢
  rcases hc with ((((h | h) | ⟨h1, h2⟩) | h) | h) | h
  · exact Or.inl (Or.inl (Or.inl (Or.inl (Or.inl h))))
  · exact Or.inl (Or.inl (Or.inl (Or.inl (Or.inr h))))
  · refine Or.inl (Or.inl (Or.inl (Or.inr ⟨h1, ?_⟩)))
    cases hs : stepsPassed (taskOf S.tasks id).1
    · rfl
    · rw [hsp (by rw [hvv.1]; exact h1) hs] at h2; exact absurd h2 (by decide)
  · exact Or.inl (Or.inl (Or.inr h))
  · exact Or.inl (Or.inr h)
  · exact Or.inr h

/-- An attester `Z` holds uncovered is uncovered on `S`, at its index. -/
theorem covered_back {Z : Stepping} {S : State} (hI : Inv S) (hF : FixRel Z S) {j : Nat} (hj : j < S.tasks.length)
    (hc : attesterCovered Z.s (Z.s.tasks.getD j default) = false) :
    attesterCovered S (S.tasks.getD j default) = false := by
  have hvv : SameView (Z.s.tasks.getD j default) (S.tasks.getD j default) := (hF.moved j).view
  have hv' : S.tasks.getD j default ∈ S.tasks := Rows.getD_mem hj
  obtain ⟨k, hk, hp, id, hid, hcf⟩ := attesterCovered_false hc
  have hid' : id ∈ attestedInputs S (S.tasks.getD j default) (Int64.ofNat (k + 1)) := by
    rw [attestedInputs_view _ hvv, attestedInputs_agree hF.views hF.attests]; exact hid
  exact attesterCovered_false_of ⟨k, by rw [hvv.2.1]; exact hk, by rw [isStepPlace_view hvv]; exact hp, id, hid',
    coverFails_back hI hF hv' hvv hid' hcf⟩

/-- An id `Z`'s attestation readers reach from `a`: `S`'s reach it too, or `S` holds an attester that does not cover
its inputs on the way, reached from `a`. -/
theorem reach_back {Z : Stepping} {S : State} (hF : FixRel Z S) {a x : String}
    (h : AttestReach Z.s a x) :
    AttestReach S a x ∨ ∃ v ∈ S.tasks, v.line.any (fun step => step.attests) = true ∧ ∃ y, AttestReach S a y ∧
      y ∈ attesterInputs S v ∧ attesterCovered S v = false := by
  induction h with
  | self => exact Or.inl AttestReach.self
  | @via v x y hv hl _ _ hy hx ih =>
    obtain ⟨j, hj, hjv⟩ := List.getElem_of_mem hv
    have hZj : Z.s.tasks.getD j default = v := by simp [List.getD_eq_getElem?_getD, hj, hjv]
    have hjS : j < S.tasks.length := by rw [hF.length]; exact hj
    have hvv : SameView v (S.tasks.getD j default) := hZj ▸ (hF.moved j).view
    have hv' : S.tasks.getD j default ∈ S.tasks := Rows.getD_mem hjS
    have hl' : (S.tasks.getD j default).line.any (fun step => step.attests) = true := by rw [hvv.2.1]; exact hl
    have hai : attesterInputs S (S.tasks.getD j default) = attesterInputs Z.s v := by
      rw [attesterInputs_view _ hvv, attesterInputs_agree hF.views]
    rcases ih with hrS | hU
    · cases hcS : attesterCovered S (S.tasks.getD j default)
      · exact Or.inr ⟨_, hv', hl', y, hrS, by rw [hai]; exact hy, hcS⟩
      · exact Or.inl (AttestReach.via hv' hl' hcS hrS (by rw [hai]; exact hy) (by rw [hai]; exact hx))
    · exact Or.inr hU

/-- The work `S` reads of a waiting task stands on `Z`, where it stands on `S`. -/
theorem workStands_of {s : State} {Zs : State} {v : Task} (h : SettleAttest.stepRow Zs v = rowHere s v)
    (hns : ¬ WorkUnstood s v) : SettleAttest.WorkStandsDoc Zs v := by
  unfold SettleAttest.WorkStandsDoc
  rw [h]
  unfold WorkUnstood at hns
  by_cases hc : (rowHere s v).completed = 0
  · right
    by_cases hd : (rowHere s v).decision.state = DecisionApproved
    · refine ⟨hd, ?_⟩
      cases hp : (rowHere s v).decision.person
      · rfl
      · exact absurd ⟨hc, Or.inr hp⟩ hns
    · exact absurd ⟨hc, Or.inl hd⟩ hns
  · exact Or.inl hc

/-- The work `S` reads of a waiting task does not stand on `Z`, where it does not stand on `S`. -/
theorem not_workStands_of {s : State} {Zs : State} {v : Task} (h : SettleAttest.stepRow Zs v = rowHere s v)
    (hu : WorkUnstood s v) : ¬ SettleAttest.WorkStandsDoc Zs v := by
  unfold SettleAttest.WorkStandsDoc
  rw [h]
  obtain ⟨hc, hd⟩ := hu
  rintro (h0 | ⟨ha, hp⟩)
  · exact h0 hc
  · rcases hd with hd | hd
    · exact hd ha
    · rw [hp] at hd; exact absurd hd (by decide)

/-- A task that runs and waits for its attestation stands at a step (`Carried`). -/
theorem stepAt_of_waiting {s : State} (hI : Inv s) {v : Task} (hv : v ∈ s.tasks) (hrun : v.state = TaskRunning)
    (hwt : v.wait = WaitAttestation) : (stepAt v v.«at»).2 = true := by
  obtain ⟨-, -, hst, -, -, -, -, -, -⟩ := carried_of_inv hI hv
  rcases hst hrun with h | ⟨-, hw'⟩
  · exact h
  · rw [hwt] at hw'; exact absurd hw' (by decide)

/-- The row of an attesting task's step reads alike on `Z`. -/
theorem FixRel.stepRow {Z : Stepping} {S : State} (hF : FixRel Z S) {v : Task} (hv : v ∈ S.tasks)
    (ha : Attesting v) : SettleAttest.stepRow Z.s v = rowHere S v := by
  obtain ⟨j, -, hSj, -⟩ := hF.attesting hv ha
  unfold SettleAttest.stepRow rowHere
  have := hF.rowAt (j := j) (hSj ▸ ha) v.«at» (stepAt v v.«at»).1.role
  rw [hSj] at this
  exact this.symm

/-- A ready join of a task of `S` reads alike on `Z`: each id it joins names a task that passed, which does not merge,
so the close did not move it. -/
theorem FixRel.joinInputs_eq {Z : Stepping} {S : State} (hI : Inv S) (hF : FixRel Z S) {v : Task} (hv : v ∈ S.tasks)
    (hready : (joinInputs S.tasks v).2 = true) : joinInputs Z.s.tasks v = joinInputs S.tasks v := by
  have hN := nodup_of_inv hI
  refine joinInputs_back hF.views.1 hF.moved hN fun id hid => ?_
  have hfound : ∃ u ∈ S.tasks, u.id = id := by
    rcases List.mem_append.mp hid with h | h
    · exact hI.1.2.2.2.2.2.2.2.2.2 v hv id h
    · obtain ⟨u, hu, hid', -⟩ := implInput_task hI h; exact ⟨u, hu, hid'⟩
  obtain ⟨u, hu, rfl⟩ := hfound
  have := RejoinMono.joinInputs_passed S.tasks v hready u.id hid
  rw [taskOf_mem hN hu] at this
  exact ⟨u, hu, rfl, this, input_not_merges hI hv hu hid⟩

/-- The stale-evidence test reads alike on `Z`: the evidence, the plan's attests and each task's passed head are `Z`'s.
-/
theorem FixRel.ownEvidenceStale_eq {Z : Stepping} {S : State} (hF : FixRel Z S) (t : Task) :
    ownEvidenceStale Z.s t = ownEvidenceStale S t := by
  have hat : ∀ p, ownEvidenceStaleAt Z.s t p = ownEvidenceStaleAt S t p := by
    intro p
    funext id
    obtain ⟨-, hsv⟩ := hF.views.find id
    unfold ownEvidenceStaleAt
    rw [← hF.evidence, ← hsv.2.2.2.1]
  unfold ownEvidenceStale
  simp only [← attestedInputs_agree hF.views hF.attests, hat]

/-- **A done attester the rerun takes on `S` is none.** The close moves no task to done and none from verifying, and
keeps whether the issue is out of the workflow, the evidence, the heads and the joins the rerun reads; so the rerun of
the done attesters would take it on `Z`, which is a fixpoint of the rerun (`FixRel.rerun`). -/
theorem rerun_back {Z : Stepping} {S : State} (hI : Inv S) (hF : FixRel Z S) (ha : S.attests = true) {u : Task}
    (hu : u ∈ S.tasks) (h : rerunsDone S u = true) : False := by
  have hN := nodup_of_inv hI
  obtain ⟨hd, himp, hjr, hfa, hst, hout, hver⟩ := (RerunDone.rerunsDone_iff S u).mp h
  obtain ⟨j, hj, hju⟩ := List.getElem_of_mem hu
  have hSj : S.tasks.getD j default = u := by simp [List.getD_eq_getElem?_getD, hj, hju]
  have hjZ : j < Z.s.tasks.length := by rw [← hF.length]; exact hj
  have hZj : Z.s.tasks.getD j default = u := by
    have := closeMoved_done (hF.moved j) (by rw [hSj]; exact hd)
    rw [hSj] at this
    exact this.symm
  have hZN : (Z.s.tasks.map (·.id)).Nodup := by rw [← hF.views.ids]; exact hN
  have hZa : Z.s.attests = true := hF.attests ▸ ha
  have hZl : Z.s.lingers = false := hF.lingers ▸ hI.2.1.1
  have hZr : rerunsDone Z.s u = true := by
    refine (RerunDone.rerunsDone_iff Z.s u).mpr ⟨hd, himp, ?_, hfa, ?_, ?_, ?_⟩
    · rw [hF.joinInputs_eq hI hu hjr]; exact hjr
    · rw [hF.ownEvidenceStale_eq]; exact hst
    · rw [← hF.outOfWorkflow]; exact hout
    · cases hz : Z.s.tasks.any (fun w => w.state == TaskVerifying)
      · rfl
      · exfalso
        obtain ⟨w, hw, hwv⟩ := List.any_eq_true.mp hz
        obtain ⟨i, hi, hiw⟩ := List.getElem_of_mem hw
        have hZi : Z.s.tasks.getD i default = w := by simp [List.getD_eq_getElem?_getD, hi, hiw]
        have hiS : i < S.tasks.length := by rw [hF.length]; exact hi
        have hwv' : w.state = TaskVerifying := by simpa using hwv
        have hSi := closeMoved_verifying (hF.moved i) (by rw [hZi]; exact hwv')
        rw [hZi] at hSi
        have hany : S.tasks.any (fun w => w.state == TaskVerifying) = true :=
          List.any_eq_true.mpr ⟨w, by rw [← hSi]; exact Rows.getD_mem hiS, by simpa using hwv'⟩
        rw [hver] at hany
        exact absurd hany (by decide)
  have htasks := (RerunDone.rerunDone_tasks Z hZN (by simp [hZa, hZl])).1
  rw [hF.rerun] at htasks
  have hjj := congrArg (fun l => l.getD j default) htasks
  simp only [List.getD_eq_getElem?_getD, List.getElem?_map, List.getElem?_eq_getElem hjZ, Option.map_some,
    Option.getD_some] at hjj
  have hZj' : Z.s.tasks[j] = u := by
    simpa [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hjZ] using hZj
  rw [hZj'] at hjj
  unfold RerunDone.rerunOf at hjj
  simp only [hZr, ↓reduceIte] at hjj
  have h2 := congrArg Task.state hjj
  simp only [SettleAttest.Rejoined] at h2
  rw [hd] at h2
  exact absurd h2 (by decide)

/-- A passed task of a state that keeps the invariant stands past place 0: it stands at its line's end, which is not
empty, and its line is shorter than `2 ^ 62` steps (`Ledger`, `Rows.Contract`). -/
theorem passed_at_ne_zero {s : State} (hI : Inv s) {t : Task} (ht : t ∈ s.tasks) (hp : t.state = TaskPassed) :
    t.«at» ≠ 0 := by
  intro h0
  obtain ⟨hend, hlen⟩ := (hI.2.2.1 t ht).1 hp
  have hN : t.line.length < 2 ^ 62 := hI.1.1.2.2 t ht
  rw [h0] at hend
  have h1 := Int64.lt_iff_toInt_lt.mp hend
  rw [Int64.toInt_ofNat_of_lt (by omega)] at h1
  have h2 : ((0 : Int64) + 1).toInt = 1 := by decide
  rw [h2] at h1
  omega

/-- **A passed attester the settle's rejoin takes on `S` is none.** Its join and its evidence read alike on `Z`, where
the rejoin of a passed attester (`RejoinsIdle`, LEGION 2026-12-18 20:16Z: on main or not) would take it, and `Z` is a
fixpoint of the pass (`fix_rule`). -/
theorem rejoin_back {Z : Stepping} {S : State} (hI : Inv S) (hF : FixRel Z S) {u : Task} (hu : u ∈ S.tasks)
    (h : RejoinsPassed S u) : False := by
  have hN := nodup_of_inv hI
  obtain ⟨hp, himp, hjr, hst, h0⟩ := h
  have ha : Attesting u := Or.inl hp
  obtain ⟨j, hjZ, -, hZj⟩ := hF.attesting hu ha
  have hZN : (Z.s.tasks.map (·.id)).Nodup := by rw [← hF.views.ids]; exact hN
  have hZa : Z.s.attests = true := hF.attests ▸ attests_of_attesting hI hu ha
  have hZl : Z.s.lingers = false := hF.lingers ▸ hI.2.1.1
  have hrule := fix_rule Z hZN hF.contract hZa hZl hF.fix j hjZ
  rw [hZj] at hrule
  have hfa := firstAttesting_ok u (line_pos_of_attesting hI hu ha) (hI.1.1.2.2 u hu)
  have hrj := hrule.2.1
  rw [hfa] at hrj
  have hJZ := hF.joinInputs_eq hI hu hjr
  refine absurd (hrj (Or.inl ⟨himp, ?_, ?_, Or.inl hp, h0⟩)) (by decide)
  · unfold SettleAttest.JoinReady; rw [hJZ]; exact hjr
  · rcases hst with hjc | hst
    · exact Or.inl ((joinedCurrent_congr hJZ).trans hjc)
    · exact Or.inr ⟨hp, by rw [hF.ownEvidenceStale_eq]; exact hst⟩

/-- `neededAttestationHeads` reads of the tasks only their views, and the evidence. -/
theorem neededAttestationHeads_agree {a b : State} (h : ViewsAgree a.tasks b.tasks) (he : b.evidence = a.evidence)
    (t : Task) : neededAttestationHeads b t = neededAttestationHeads a t := by
  have hI := implementationInputs_agree h t
  have hR : ∀ x y, reads b.tasks x y = reads a.tasks x y := reads_agree h
  have hok : ∀ id, (Workflow.taskOf b.tasks id).2 = (Workflow.taskOf a.tasks id).2 := fun id => (h.find id).1
  have hph : ∀ id, (Workflow.taskOf b.tasks id).1.passedHead = (Workflow.taskOf a.tasks id).1.passedHead :=
    fun id => (h.find id).2.2.2.2.1
  unfold neededAttestationHeads
  simp only [Id.run, hI, hR, hok, hph, he]

/-- What a read of a task's head compares (`readInputs`) reads its join and its attestation heads. -/
theorem readInputs_agree {a b : State} (h : ViewsAgree a.tasks b.tasks) (he : b.evidence = a.evidence) {t : Task}
    (hj : joinInputs b.tasks t = joinInputs a.tasks t) : readInputs b t = readInputs a t := by
  unfold readInputs
  simp only [Id.run, hj, neededAttestationHeads_agree h he t]

/-- Whether a read of a task's head stands (`readStands`) reads what it compares and the task. -/
theorem readStands_agree {a b : State} (h : ViewsAgree a.tasks b.tasks) (he : b.evidence = a.evidence) {t : Task}
    (hj : joinInputs b.tasks t = joinInputs a.tasks t) : readStands b t = readStands a t := by
  unfold readStands
  rw [readInputs_agree h he hj]

/-- A read of a task's head compares ready inputs exactly where its join is ready. -/
theorem readInputs_ready (s : State) (t : Task) : (readInputs s t).2 = (joinInputs s.tasks t).2 := by
  unfold readInputs
  simp only [Id.run]
  by_cases h : (joinInputs s.tasks t).2 = false
  · simp [h]
    rfl
  · simp only [h]
    cases h' : (joinInputs s.tasks t).2
    · exact absurd h' h
    · rfl

/-- **Outside the findings, an open attesting task whose own attestation does not cover, and whose join is ready,
reads an input of another task that has not passed.** Else an input that passed at a recorded head fails the check on
the attester's own evidence: a stale row, or a verdict other than a pass at the input's current head, since every pass
records a read head (`stale_or_failAtHead`). Of an attester that implements, that is `OwnAttestationStale` or
`FailedAtHead`. Of one that implements nothing and is not on main, the settle's fixpoint would rejoin it (`fix_rule`):
it passed, or waits, its join ready. One on main has not passed, so it waits at a step; its work stands
(`WorkNotStanding`), so the fixpoint's pass would move it on, and its gate opens on main (`fix_rule`). -/
theorem uncovered_input {Z : Stepping} {S : State} (hI : Inv S) (hP : PassReadHead S) (hX : Excluded S)
    (hF : FixRel Z S) {v : Task} (hv : OpenAttesting S v) (hcov : attesterCovered S v = false)
    (hready : (joinInputs S.tasks v).2 = true) :
    ∃ w ∈ S.tasks, w.id ∈ attesterInputs S v ∧ w.id ≠ v.id ∧ stepsPassed w = false := by
  have hN := nodup_of_inv hI
  refine Classical.byContradiction fun hno => ?_
  have hH : InputsHeaded S v := by
    intro id hid
    have hid' := attestedIds_sub hid
    obtain ⟨w, hw, rfl⟩ := attesterInput_task hI hv.1 hid'
    rw [taskOf_mem hN hw]
    refine ⟨fun h0 => ?_, fun hne => ?_⟩
    · by_cases hsp : stepsPassed w = true
      · exact hX.headsRecorded v hv w hw (Or.inr ⟨hid, Or.inl hsp⟩) h0
      · by_cases hidv : w.id = v.id
        · exact hX.headsRecorded v hv w hw (Or.inr ⟨hid, Or.inr hidv⟩) h0
        · exact hno ⟨w, hw, hid', hidv, by simpa using hsp⟩
    · show stepsPassed w = true
      cases hsp : stepsPassed w
      · exact absurd ⟨w, hw, hid', hne, hsp⟩ hno
      · rfl
  obtain ⟨k, hk, hp, id, hid, hc⟩ := attesterCovered_false hcov
  obtain ⟨hph, hsp⟩ := hH id (attestedInputs_ids hid)
  have hcases := stale_or_failAtHead hP hc hph hsp
  cases himp : implements v
  · obtain ⟨j, hjZ, -, hZj⟩ := hF.attesting hv.1 hv.2.2
    have hZN : (Z.s.tasks.map (·.id)).Nodup := by rw [← hF.views.ids]; exact hN
    have hZa : Z.s.attests = true := hF.attests ▸ attests_of_attesting hI hv.1 hv.2.2
    have hZl : Z.s.lingers = false := hF.lingers ▸ hI.2.1.1
    have hreadyZ : SettleAttest.JoinReady Z.s v := by
      unfold SettleAttest.JoinReady
      rw [hF.joinInputs_eq hI hv.1 hready]
      exact hready
    have hrule := fix_rule Z hZN hF.contract hZa hZl hF.fix j hjZ
    rw [hZj] at hrule
    -- the evidence is a stale row, and the fixpoint's pass would rejoin the attester, on main or not (LEGION
    -- 2026-12-18 20:16Z for a passed one, 2026-12-19 02:28:59Z for a waiting one)
    have hrow : ownEvidenceStaleAt S v (Int64.ofNat (k + 1)) id = true := by
      unfold ownEvidenceStaleAt
      unfold EvidenceStale FailAtHead at hcases
      simp only [Bool.or_eq_true, Bool.not_eq_true', bne_iff_ne, ne_eq]
      rcases hcases with (h | h) | ⟨-, -, h⟩
      · exact Or.inl (Or.inl h)
      · exact Or.inl (Or.inr h)
      · exact Or.inr h
    have hstale : ownEvidenceStale Z.s v = true := by
      rw [hF.ownEvidenceStale_eq]
      unfold ownEvidenceStale
      rw [List.any_eq_true]
      refine ⟨k, List.mem_range.mpr hk, ?_⟩
      rw [Bool.and_eq_true, List.any_eq_true]
      exact ⟨hp, id, hid, hrow⟩
    have hfa : (stepAt v (firstAttesting v)).2 = true :=
      firstAttesting_ok v (line_pos_of_attesting hI hv.1 hv.2.2) (hI.1.1.2.2 v hv.1)
    have hrj := hrule.2.1
    rw [hfa] at hrj
    rcases hv.2.2 with hpass | ⟨hrun, hwt⟩
    · exact absurd (hrj (Or.inl ⟨himp, hreadyZ, Or.inr ⟨hpass, hstale⟩, Or.inl hpass,
        passed_at_ne_zero hI hv.1 hpass⟩)) (by decide)
    · exact absurd (hrj (Or.inr ⟨himp, ⟨hrun, hwt, hreadyZ, stepAt_of_waiting hI hv.1 hrun hwt⟩,
        Or.inr (Or.inr (Or.inr hstale))⟩)) (by decide)
  · rcases hcases with h | h
    · exact hX.ownAttestationStale ⟨v, hv.1, hv, hH, himp, k, hk, hp, id, hid, h⟩
    · exact hX.failedAtHead ⟨v, hv.1, hv, hH, himp, k, hk, hp, id, hid, h⟩

/-! ## The attesting tasks the close leaves -/

/-- **What the close leaves of the attesting tasks**, read against the state its settle's last pass read (`CloseRel`)
and against the settle's fixpoint (`FixRel`), which leaves no finish, no rejoin, no review to enter again and no move
but at a shut gate (`fix_rule`), and no done attester to rerun (`rerun_back`). -/
theorem attestSettled_of_rel {Z : Stepping} {A S : State} (hI : Inv S) (hP : PassReadHead S)
    (hPNM : PassedNoMerge S) (hX : Excluded S) (hR : CloseRel A S) (hF : FixRel Z S) : AttestSettled S := by
  have hN := nodup_of_inv hI
  have hl : S.lingers = false := hI.2.1.1
  have hNK : ∀ t ∈ S.tasks, ∀ n ∈ t.needs, ∃ u ∈ S.tasks, u.id = n := hI.1.2.2.2.2.2.2.2.2.2
  have hV := hR.views
  have hVZ := hF.views
  have hZN : (Z.s.tasks.map (·.id)).Nodup := by rw [← hVZ.ids]; exact hN
  have hZl : Z.s.lingers = false := hF.lingers ▸ hl
  -- what the settle's fixpoint leaves of an attesting task
  have rule : ∀ t ∈ S.tasks, Attesting t →
      (t.state = TaskPassed → ¬ SettleAttest.AttestationComplete Z.s t) ∧
      ¬ SettleAttest.RejoinsIdle Z.s t ∧ ¬ SettleAttest.RejoinsWaiting Z.s t ∧
      (SettleAttest.MovesOn Z.s t → SettleAttest.GateRead t ∧ ¬ SettleAttest.GateOpen Z.s t) ∧
      ¬ SettleAttest.ReentersReview Z.s t := by
    intro t ht ha
    obtain ⟨j, hj, -, hZj⟩ := hF.attesting ht ha
    have hZa : Z.s.attests = true := hF.attests ▸ attests_of_attesting hI ht ha
    obtain ⟨r1, r2, r3, r4⟩ := fix_rule Z hZN hF.contract hZa hZl hF.fix j hj
    rw [hZj] at r1 r2 r3 r4
    have hfa := firstAttesting_ok t (line_pos_of_attesting hI ht ha) (hI.1.1.2.2 t ht)
    rw [hfa] at r2
    exact ⟨r1, fun h => absurd (r2 (Or.inl h)) (by decide), fun h => absurd (r2 (Or.inr h)) (by decide), r3, r4⟩
  intro t ht hF0 ha
  refine Classical.byContradiction fun hno => ?_
  have noRead : ¬ ReadDue S t := fun h => hno (Or.inl h)
  have hOA : OpenAttesting S t := ⟨ht, hF0, ha⟩
  have hFound : ∀ id ∈ t.needs ++ implementationInputs S.tasks t, ∃ u ∈ S.tasks, u.id = id := fun id hid => by
    rcases List.mem_append.mp hid with h | h
    · exact hNK t ht id h
    · obtain ⟨u, hu, hid', -⟩ := implInput_task hI h; exact ⟨u, hu, hid'⟩
  obtain ⟨r1, rI, rW, r3, rR⟩ := rule t ht ha
  have hfa : (stepAt t (firstAttesting t)).2 = true :=
    firstAttesting_ok t (line_pos_of_attesting hI ht ha) (hI.1.1.2.2 t ht)
  have hattS : S.attests = true := attests_of_attesting hI ht ha
  -- the join `Z` reads of a ready join of `S`, and the row of its step
  have joinZ : (joinInputs S.tasks t).2 = true → joinInputs Z.s.tasks t = joinInputs S.tasks t :=
    hF.joinInputs_eq hI ht
  have hrowZ : SettleAttest.stepRow Z.s t = rowHere S t := hF.stepRow ht ha
  -- waiting for its attestation with its join ready: outside the findings, the rule moves it on, since it neither
  -- rejoins it nor enters its review again
  have movesZ : t.state = TaskRunning → t.wait = WaitAttestation → (joinInputs S.tasks t).2 = true →
      SettleAttest.WaitsSettled Z.s t ∧ SettleAttest.MovesOn Z.s t := by
    intro hrun hwt hRd
    have hRdZ : SettleAttest.JoinReady Z.s t := by unfold SettleAttest.JoinReady; rw [joinZ hRd]; exact hRd
    have hwr : SettleAttest.WaitsReady Z.s t := ⟨hrun, hwt, hRdZ, stepAt_of_waiting hI ht hrun hwt⟩
    have hstands : SettleAttest.WorkStandsDoc Z.s t := by
      by_cases hns : WorkUnstood S t
      · exfalso
        cases himp : implements t
        · exact rW ⟨himp, hwr, Or.inl (not_workStands_of hrowZ hns)⟩
        · exact hX.workNotStanding ⟨t, ht, hF0, hrun, hwt, hns, himp⟩
      · exact workStands_of hrowZ hns
    have hws : SettleAttest.WaitsSettled Z.s t := ⟨hrun, hwt, hRdZ, hwr.2.2.2, hstands⟩
    have hnr : ¬ (implements t = false ∧ (SettleAttest.WorkRejected Z.s t ∨
        joinedCurrent Z.s.tasks t = false ∨ ownEvidenceStale Z.s t = true)) :=
      fun ⟨h1, h3⟩ => rW ⟨h1, hwr, Or.inr h3⟩
    exact ⟨hws, hws, hnr, Classical.byContradiction fun hlets => rR ⟨hws, hnr, hlets⟩⟩
  -- a task that waits for its attestation and does not merge: its join is ready, or it waits for an input that has not
  -- passed
  by_cases hwn : t.state = TaskRunning ∧ t.wait = WaitAttestation ∧ merges t = false
  · obtain ⟨hrun, hwt, hmt⟩ := hwn
    by_cases hRd : (joinInputs S.tasks t).2 = true
    · have hg := (r3 (movesZ hrun hwt hRd).2).1
      rw [hg.1] at hmt
      exact absurd hmt (by decide)
    · obtain ⟨id, hid, hbad⟩ : ∃ id ∈ joinIds S.tasks t,
          ¬ ((taskOf S.tasks id).2 = true ∧ stepsPassed (taskOf S.tasks id).1 = true ∧
            (taskOf S.tasks id).1.passedHead ≠ "") :=
        Classical.byContradiction fun h => hRd (joinInputs_ready fun id hid =>
          Classical.byContradiction fun hno => h ⟨id, hid, hno⟩)
      have hid' := (List.mem_filter.1 hid).1
      obtain ⟨u, hu, rfl⟩ := hFound id hid'
      rw [taskOf_mem hN hu] at hbad
      simp only [true_and] at hbad
      cases hsp : stepsPassed u
      · have hFu : Finished u = false := by
          cases h : Finished u
          · rfl
          · rw [stepsPassed_of_finished h] at hsp; exact absurd hsp (by decide)
        have hnp : u.state ≠ TaskPassed := fun hp => by rw [stepsPassed_of_passed hp] at hsp; exact absurd hsp (by decide)
        exact hno (Or.inr ⟨u, WaitsFor.input hu hid' (Or.inl hsp) hFu, Or.inr (Or.inl ⟨hid', hnp⟩)⟩)
      · exact hbad ⟨hsp, hX.headsRecorded t hOA u hu (Or.inl ⟨hid, hsp⟩)⟩
  -- passed, or waiting at the merge's gate
  have hPM : t.state = TaskPassed ∨ merges t = true := by
    rcases ha with hp | ⟨hrun, hwt⟩
    · exact Or.inl hp
    · cases hm : merges t
      · exact absurd ⟨hrun, hwt, hm⟩ hwn
      · exact Or.inr rfl
  have noEdge : ∀ u, WaitsFor S t u →
      (¬ Attesting u ∨ DownEdge S t u ∨ ReadDue S u ∨ ∃ w, WaitsFor S u w ∧
        (¬ Attesting w ∨ (w.state = TaskRunning ∧ w.wait = WaitAttestation ∧ merges w = false))) → False :=
    fun u hw hu => hno (Or.inr ⟨u, hw, Or.inr (Or.inr ⟨hPM, hu⟩)⟩)
  -- the needs are finished, the inputs passed at a head
  have hNeeds : ∀ u ∈ S.tasks, u.id ∈ t.needs → Finished u = true := fun u hu hn => by
    cases hf : Finished u
    · exact (noEdge u (WaitsFor.need hu hn hf) (Or.inr (Or.inl (Or.inl (List.mem_append_left _ hn))))).elim
    · rfl
  have hIn : ∀ u ∈ S.tasks, u.id ∈ t.needs ++ implementationInputs S.tasks t →
      stepsPassed u = true ∧ (u.id ∈ joinIds S.tasks t → u.passedHead ≠ "") := fun u hu hm => by
    by_cases hok : stepsPassed u = true ∧ u.passedHead ≠ ""
    · exact ⟨hok.1, fun _ => hok.2⟩
    · have hbad : stepsPassed u = false ∨ u.passedHead = "" := by
        by_cases h1 : stepsPassed u = true
        · exact Or.inr (Classical.byContradiction fun h2 => hok ⟨h1, h2⟩)
        · exact Or.inl (by simpa using h1)
      cases hf : Finished u
      · exact (noEdge u (WaitsFor.input hu hm hbad hf) (Or.inr (Or.inl (Or.inl hm)))).elim
      · have hsp := stepsPassed_of_finished hf
        exact ⟨hsp, fun hj => hX.headsRecorded t hOA u hu (Or.inl ⟨hj, hsp⟩)⟩
  have hDone : inputsDone S.tasks t = true := by
    unfold inputsDone
    rw [List.all_eq_true]
    intro id hid
    obtain ⟨u, hu, rfl⟩ := hNK t ht id hid
    rw [taskOf_mem hN hu]
    simp only [Bool.true_and]
    exact hNeeds u hu hid
  have hReady : (joinInputs S.tasks t).2 = true := joinInputs_ready fun id hid => by
    have hid' := (List.mem_filter.1 hid).1
    obtain ⟨u, hu, rfl⟩ := hFound id hid'
    rw [taskOf_mem hN hu]
    exact ⟨rfl, (hIn u hu hid').1, (hIn u hu hid').2 hid⟩
  -- the join, its currency and the attestation heads read as on the last pass's input
  have hTk : ∀ id ∈ t.needs ++ implementationInputs S.tasks t, taskOf A.tasks id = taskOf S.tasks id := by
    intro id hid
    obtain ⟨u, hu, rfl⟩ := hFound id hid
    exact taskOf_back hR.length hR.moved hN hu (hIn u hu hid).1 (input_not_merges hI ht hu hid)
  have hImpl : implementationInputs A.tasks t = implementationInputs S.tasks t :=
    (implementationInputs_agree hV t).symm
  have hJoin : joinInputs A.tasks t = joinInputs S.tasks t := joinInputs_congr hImpl hTk
  have hJC : joinedCurrent A.tasks t = joinedCurrent S.tasks t := joinedCurrent_congr hJoin
  have hCAH : containsAttestationHeads A t = containsAttestationHeads S t :=
    (containsAttestationHeads_agree hV hR.evidence t).symm
  have hDoneA : inputsDone A.tasks t = true := by
    rw [inputsDone_congr fun id hid => hTk id (List.mem_append_left _ hid)]; exact hDone
  have hReadyA : (joinInputs A.tasks t).2 = true := by rw [hJoin]; exact hReady
  -- and on the settle's fixpoint
  have hJCZ : joinedCurrent Z.s.tasks t = joinedCurrent S.tasks t := joinedCurrent_congr (joinZ hReady)
  have hReadyZ : SettleAttest.JoinReady Z.s t := by
    unfold SettleAttest.JoinReady; rw [joinZ hReady]; exact hReady
  have hDoneZ : inputsDone Z.s.tasks t = true := by
    rw [inputsDone_congr fun id hid => ?_]
    · exact hDone
    · obtain ⟨u, hu, rfl⟩ := hNK t ht id hid
      exact taskOf_back hVZ.1 hF.moved hN hu (stepsPassed_of_finished (hNeeds u hu hid))
        (input_not_merges hI ht hu (List.mem_append_left _ hid))
  have hCAHZ : containsAttestationHeads Z.s t = containsAttestationHeads S t :=
    (containsAttestationHeads_agree hVZ hF.evidence t).symm
  -- the read of its own head, as the last pass and the fixpoint read it (`readStands`)
  have hRSA : readStands A t = readStands S t := (readStands_agree hV hR.evidence hJoin.symm).symm
  have hRSZ : readStands Z.s t = readStands S t := (readStands_agree hVZ hF.evidence (joinZ hReady).symm).symm
  -- the task, as the last pass read it
  obtain ⟨k, hk, hkt⟩ := List.getElem_of_mem ht
  have hSk : S.tasks.getD k default = t := by simp [List.getD_eq_getElem?_getD, hk, hkt]
  have haS : Attesting (S.tasks.getD k default) := hSk ▸ ha
  have hAk : A.tasks.getD k default = t := by
    have := closeMoved_attesting (hR.moved k) haS
    rw [hSk] at this; exact this.symm
  obtain ⟨hRL, hRJ⟩ := hR.attesting k haS
  rw [hAk] at hRL hRJ
  have hattA : A.attests = true := hR.attests ▸ hattS
  have hlA : A.lingers = false := hR.lingers ▸ hl
  have hNoRun : (latestRunAt S.runs t.id t.«at»).2 = false → (latestRunAt A.runs t.id t.«at»).2 = false := by
    intro h
    cases h' : (latestRunAt A.runs t.id t.«at»).2
    · rfl
    · rw [hR.runs _ _ h'] at h; exact absurd h (by decide)
  have hLack : implements t = true → readStands S t = true →
      (joinedCurrent S.tasks t = false ∨ containsAttestationHeads S t = false) → readLacksInput A t = true := by
    intro himp hrs h
    unfold readLacksInput
    rw [himp, hDoneA, hRSA, hrs, hJC, hCAH]
    rcases h with h | h <;> simp [h]
  -- its own attestation covers
  have noCoverS : attesterCovered S t = false → False := by
    intro hc
    obtain ⟨w, hw, hwi, hne, hsp⟩ := uncovered_input hI hP hX hF hOA hc hReady
    unfold attesterInputs at hwi
    split at hwi
    · exact hne (List.mem_singleton.mp hwi)
    · rw [(hIn w hw (List.mem_append_right _ hwi)).1] at hsp; exact absurd hsp (by decide)
  have hACZ : attesterCovered Z.s t = true := by
    cases hc : attesterCovered Z.s t
    · exfalso
      obtain ⟨j, hj, hSj, hZj⟩ := hF.attesting ht ha
      have := covered_back hI hF (j := j) (by rw [hF.length]; exact hj) (by rw [hZj]; exact hc)
      rw [hSj] at this
      exact noCoverS this
    · rfl
  -- no attester its attestation reaches leaves its inputs uncovered
  have noReach : ∀ u ∈ S.tasks, u.line.any (fun step => step.attests) = true → ∀ x, AttestReach S t.id x →
      x ∈ attesterInputs S u → attesterCovered S u = false → False := by
    intro u hu hatu x hx hxi hcu
    by_cases hut : u.id = t.id
    · have : u = t := C5Frames.eq_of_ids_nodup hN hu ht hut
      subst this
      exact noCoverS hcu
    · cases hFu : Finished u
      · have hw : WaitsFor S t u := WaitsFor.attester hu hut hatu hx hxi hcu hFu
        by_cases hau : Attesting u
        · by_cases hRu : (joinInputs S.tasks u).2 = true
          · obtain ⟨w, hw', hwi, hne, hsp⟩ := uncovered_input hI hP hX hF ⟨hu, hFu, hau⟩ hcu hRu
            unfold attesterInputs at hwi
            split at hwi
            · exact hne (List.mem_singleton.mp hwi)
            · have hFw : Finished w = false := by
                cases h : Finished w
                · rfl
                · rw [stepsPassed_of_finished h] at hsp; exact absurd hsp (by decide)
              have hWuw : WaitsFor S u w := WaitsFor.input hw' (List.mem_append_right _ hwi) (Or.inl hsp) hFw
              have hnaw : ¬ Attesting w := by
                intro haw
                rcases haw with hp | ⟨-, hwa⟩
                · rw [stepsPassed_of_passed hp] at hsp; exact absurd hsp (by decide)
                · obtain ⟨-, -, -, -, -, hgw', -, -, -⟩ := carried_of_inv hI hw'
                  obtain ⟨w', hw'', hid', himpw⟩ := implInput_task hI hwi
                  have : w' = w := C5Frames.eq_of_ids_nodup hN hw'' hw' (hid'.trans rfl)
                  subst this
                  have hmw := hgw' hwa himpw
                  rw [input_not_merges hI hu hw' (List.mem_append_right _ hwi)] at hmw
                  exact absurd hmw (by decide)
              exact noEdge u hw (Or.inr (Or.inr (Or.inr ⟨w, hWuw, Or.inl hnaw⟩)))
          · -- a need or an input of `u` has not passed: `u` waits for it
            obtain ⟨id, hidj, hbad⟩ : ∃ id ∈ joinIds S.tasks u,
                ¬ ((taskOf S.tasks id).2 = true ∧ stepsPassed (taskOf S.tasks id).1 = true ∧
                  (taskOf S.tasks id).1.passedHead ≠ "") :=
              Classical.byContradiction fun h => hRu (joinInputs_ready fun id hid =>
                Classical.byContradiction fun hno => h ⟨id, hid, hno⟩)
            have hid := (List.mem_filter.1 hidj).1
            have hfound : ∃ w ∈ S.tasks, w.id = id := by
              rcases List.mem_append.mp hid with h | h
              · exact hNK u hu id h
              · obtain ⟨w, hw, hid', -⟩ := implInput_task hI h; exact ⟨w, hw, hid'⟩
            obtain ⟨w, hw', rfl⟩ := hfound
            rw [taskOf_mem hN hw'] at hbad
            simp only [true_and] at hbad
            have hsp : stepsPassed w = false := by
              cases h : stepsPassed w
              · rfl
              · exact absurd ⟨h, hX.headsRecorded u ⟨hu, hFu, hau⟩ w hw' (Or.inl ⟨hidj, h⟩)⟩ hbad
            have hFw : Finished w = false := by
              cases h : Finished w
              · rfl
              · rw [stepsPassed_of_finished h] at hsp; exact absurd hsp (by decide)
            refine noEdge u hw (Or.inr (Or.inr (Or.inr ⟨w, WaitsFor.input hw' hid (Or.inl hsp) hFw, ?_⟩)))
            by_cases haw : Attesting w
            · rcases haw with hp | ⟨hr', hw''⟩
              · rw [stepsPassed_of_passed hp] at hsp; exact absurd hsp (by decide)
              · exact Or.inr ⟨hr', hw'', input_not_merges hI hu hw' hid⟩
            · exact Or.inl haw
        · exact noEdge u hw (Or.inl hau)
      · -- a finished attester: an input of its own that has not passed is what `t` waits for; else the rerun of the
        -- done attesters does not take it (`rerun_back`), and it is a finding
        by_cases hall : ∀ w ∈ S.tasks, w.id ∈ attesterInputs S u → w.id ≠ u.id → stepsPassed w = true
        · cases hrd : rerunsDone S u
          · by_cases hrp : RejoinsPassed S u
            · exact rejoin_back hI hF hu hrp
            · exact hX.finishedAttesterUncovered ⟨t, u, x, hOA, hu, hut, hatu, hx, hxi, hcu, hFu, hall, hrd, hrp⟩
          · exact rerun_back hI hF hattS hu hrd
        · obtain ⟨w, hw', hwi, hne, hsp⟩ : ∃ w ∈ S.tasks, w.id ∈ attesterInputs S u ∧ w.id ≠ u.id ∧
              stepsPassed w = false := by
            refine Classical.byContradiction fun h => hall fun w hw hwi hne => ?_
            cases hs : stepsPassed w
            · exact absurd ⟨w, hw, hwi, hne, hs⟩ h
            · rfl
          have hFw : Finished w = false := by
            cases h : Finished w
            · rfl
            · rw [stepsPassed_of_finished h] at hsp; exact absurd hsp (by decide)
          have hwI : w.id ∈ implementationInputs S.tasks u := by
            unfold attesterInputs at hwi
            split at hwi
            · exact absurd (List.mem_singleton.mp hwi) hne
            · exact hwi
          have hnaw : ¬ Attesting w := by
            intro haw
            rcases haw with hp | ⟨-, hwa⟩
            · rw [stepsPassed_of_passed hp] at hsp; exact absurd hsp (by decide)
            · obtain ⟨-, -, -, -, -, hgw', -, -, -⟩ := carried_of_inv hI hw'
              obtain ⟨w', hw'', hid', himpw⟩ := implInput_task hI hwI
              have : w' = w := C5Frames.eq_of_ids_nodup hN hw'' hw' (hid'.trans rfl)
              subst this
              have hmw := hgw' hwa himpw
              rw [input_not_merges hI hu hw' (List.mem_append_right _ hwI)] at hmw
              exact absurd hmw (by decide)
          exact noEdge w (WaitsFor.throughFinished hu hut hatu hx hxi hcu hFu hw' hwi hne hsp hFw) (Or.inl hnaw)
  -- the attestation of it is complete on the settle's fixpoint
  have hTAZ : taskAttested Z.s t.id = true := by
    cases htA : taskAttested Z.s t.id
    · exfalso
      obtain ⟨u, hu, hatu, x, hx, hxi, hcu⟩ := uncovered_of_taskAttested htA
      obtain ⟨j, hj, hju⟩ := List.getElem_of_mem hu
      have hZj : Z.s.tasks.getD j default = u := by simp [List.getD_eq_getElem?_getD, hj, hju]
      have hjS : j < S.tasks.length := by rw [hF.length]; exact hj
      have hvv : SameView u (S.tasks.getD j default) := hZj ▸ (hF.moved j).view
      have hu' : S.tasks.getD j default ∈ S.tasks := Rows.getD_mem hjS
      have hcu' := covered_back hI hF hjS (by rw [hZj]; exact hcu)
      have hai : attesterInputs S (S.tasks.getD j default) = attesterInputs Z.s u := by
        rw [attesterInputs_view _ hvv, attesterInputs_agree hVZ]
      rcases reach_back hF hx with hxS | ⟨v, hv, hatv, y, hyS, hyi, hcv⟩
      · exact noReach _ hu' (by rw [hvv.2.1]; exact hatu) x hxS (by rw [hai]; exact hxi) hcu'
      · exact noReach v hv hatv y hyS hyi hcv
    · rfl
  -- the last pass's guard of a task it returns or rejoins: passed, or waiting at the merge's gate
  have hGuard : (t.state = TaskPassed ∨ t.state = TaskRunning ∧ t.wait = WaitAttestation ∧ merges t = true) →
      (t.state == TaskPassed || t.state == TaskRunning && t.wait == WaitAttestation && merges t) = true := by
    rintro (h | ⟨h1, h2, h3⟩)
    · simp [h]
    · simp [h1, h2, h3]
  -- the last pass neither returns nor rejoins it, so where it is not on main a read that would send it back is none
  have noBack : onMain t = false →
      (t.state = TaskPassed ∨ t.state = TaskRunning ∧ t.wait = WaitAttestation ∧ merges t = true) →
      unreadable A t = false ∧ pullMovedAfterPass t = false := by
    intro hOn hst
    have hg := hGuard hst
    have back : unreadable A t = true ∨ pullMovedAfterPass t = true → False := by
      intro hb
      cases himp : implements t
      · have hrj : rejoinsUnread A t = true := by
          unfold rejoinsUnread
          rcases hb with hb | hb <;> simp [hattA, hlA, hOn, himp, hb, hg]
        have := hRJ hrj
        rw [hfa] at this
        exact absurd this (by decide)
      · have hrl : returnsLacking A t = true := by
          unfold returnsLacking
          rcases hb with hb | hb <;> simp [hattA, hlA, hOn, himp, hb, hg]
        rw [hRL] at hrl; exact absurd hrl (by decide)
    refine ⟨?_, ?_⟩
    · cases h : unreadable A t
      · rfl
      · exact (back (Or.inl h)).elim
    · cases h : pullMovedAfterPass t
      · rfl
      · exact (back (Or.inr h)).elim
  -- a read of its own head stands for the inputs it needs now: else its read is due, or it cannot be read and the last
  -- pass sends it back
  have hRSt : onMain t = false →
      (t.state = TaskPassed ∨ t.state = TaskRunning ∧ t.wait = WaitAttestation ∧ merges t = true) →
      readStands S t = true := by
    intro hOn hst
    cases hc : readStands S t
    · exfalso
      cases hrn : (latestRunAt S.runs t.id t.«at»).2
      · have hunr : unreadable A t = true := by
          unfold unreadable
          rw [hDoneA, readInputs_ready, hReadyA, hRSA, hc, hNoRun hrn]; rfl
        rw [(noBack hOn hst).1] at hunr
        exact absurd hunr (by decide)
      · exact noRead ⟨hDone, hc, hrn⟩
    · rfl
  -- its pull request stands at its joined head, else it moved after the pass and the last pass sends it back
  have hPHC : onMain t = false →
      (t.state = TaskPassed ∨ t.state = TaskRunning ∧ t.wait = WaitAttestation ∧ merges t = true) →
      passedHeadCurrent Z.s t = true := by
    intro hOn hst
    have hrs := hRSt hOn hst
    have hohc : ownHeadCovered t = true := by
      unfold readStands at hrs
      simp only [Bool.and_eq_true] at hrs
      exact hrs.1.1.2
    have hjh : t.joinedHead ≠ "" := by
      unfold ownHeadCovered at hohc
      simp only [Bool.and_eq_true, bne_iff_ne, ne_eq] at hohc
      exact hohc.1
    cases hpull : (t.pullState == "" || t.pullHead == t.joinedHead)
    · exfalso
      simp only [Bool.or_eq_false_iff, beq_eq_false_iff_ne] at hpull
      have hmv : pullMovedAfterPass t = true := by
        simp [pullMovedAfterPass, hohc, bne_iff_ne, hpull.1, hpull.2]
      rw [(noBack hOn hst).2] at hmv
      exact absurd hmv (by decide)
    · unfold passedHeadCurrent
      rw [hRSZ, hrs, hpull]
      simp [hjh]
  rcases ha with hp | ⟨hrun, hwt⟩
  · -- passed
    have hsp := stepsPassed_of_passed hp
    have hOn := onMain_false_of_open hF0 hsp
    have hRS : readStands S t = true := hRSt hOn (Or.inl hp)
    have hJCt : joinedCurrent S.tasks t = true := by
      cases hj : joinedCurrent S.tasks t
      · exfalso
        cases himp : implements t
        · exact rI ⟨himp, hReadyZ, Or.inl (hJCZ.trans hj), Or.inl hp, passed_at_ne_zero hI ht hp⟩
        · have hrl : returnsLacking A t = true := by
            unfold returnsLacking; simp [hattA, hlA, hOn, hp, hLack himp hRS (Or.inl hj)]
          rw [hRL] at hrl; exact absurd hrl (by decide)
      · rfl
    have hCAHt : containsAttestationHeads S t = true := by
      cases hc : containsAttestationHeads S t
      · exfalso
        cases himp : implements t
        · cases hm : merges t
          · rw [AttestHeadScope.fence_scope himp hm] at hc; exact absurd hc (by decide)
          · exact no_passed_merge hPNM ⟨t, ht, hp, hm⟩
        · have hrl : returnsLacking A t = true := by
            unfold returnsLacking; simp [hattA, hlA, hOn, hp, hLack himp hRS (Or.inr hc)]
          rw [hRL] at hrl; exact absurd hrl (by decide)
      · rfl
    exact r1 hp ⟨hDoneZ, hJCZ.trans hJCt, hTAZ, hACZ, hCAHZ.trans hCAHt, hPHC hOn (Or.inl hp)⟩
  · -- waiting at the merge's gate
    have hm : merges t = true := by
      cases h : merges t
      · exact absurd ⟨hrun, hwt, h⟩ hwn
      · rfl
    obtain ⟨hws, hmv⟩ := movesZ hrun hwt hReady
    obtain ⟨-, hshut⟩ := r3 hmv
    have hAll : ∀ u ∈ S.tasks, u.id ≠ t.id → inputDone u = true := fun u hu hne => by
      cases hf : Finished u
      · exact (noEdge u (WaitsFor.gate hm hwt hu hne hf) (Or.inr (Or.inl (Or.inr ⟨hm, hne⟩)))).elim
      · exact hf
    have hAllZ : ∀ u ∈ Z.s.tasks, u.id ≠ t.id → inputDone u = true := by
      intro u hu hne
      obtain ⟨j, hj, hju⟩ := List.getElem_of_mem hu
      have hZj : Z.s.tasks.getD j default = u := by simp [List.getD_eq_getElem?_getD, hj, hju]
      have hjS : j < S.tasks.length := by rw [hF.length]; exact hj
      have hmvj := hF.moved j
      rw [hZj] at hmvj
      have hSu : S.tasks.getD j default ∈ S.tasks := Rows.getD_mem hjS
      have hne' : (S.tasks.getD j default).id ≠ t.id := by rw [hmvj.view.1]; exact hne
      have hdone := hAll _ hSu hne'
      rcases closeMoved_passed hmvj (stepsPassed_of_finished hdone) with h | h
      · rw [← h]; exact hdone
      · exact absurd (hI.1.2.2.2.2.1.1 t ht _ hSu hm h).symm hne'
    cases hOn : onMain t
    · have hRS : readStands S t = true := hRSt hOn (Or.inr ⟨hrun, hwt, hm⟩)
      have hJCt : joinedCurrent S.tasks t = true := by
        cases hj : joinedCurrent S.tasks t
        · exfalso
          cases himp : implements t
          · exact rW ⟨himp, ⟨hws.1, hws.2.1, hws.2.2.1, hws.2.2.2.1⟩, Or.inr (Or.inr (Or.inl (hJCZ.trans hj)))⟩
          · have hrl : returnsLacking A t = true := by
              unfold returnsLacking; simp [hattA, hlA, hOn, hrun, hwt, hm, hLack himp hRS (Or.inl hj)]
            rw [hRL] at hrl; exact absurd hrl (by decide)
        · rfl
      have hCAHt : containsAttestationHeads S t = true := by
        cases hc : containsAttestationHeads S t
        · exfalso
          cases himp : implements t
          · -- the read of its own head stands and lacks an attestation head its gate needs: the last pass rejoins it
            -- (`gateReadLacksHead`, LEGION 2026-12-18 19:40Z; `GateLackRules.gate_lacking_rejoins`)
            have hg : gateReadLacksHead A t = true := by
              unfold gateReadLacksHead; simp [hrun, hwt, hm, hDoneA, hRSA, hRS, hCAH, hc]
            have hrj : rejoinsUnread A t = true := by
              unfold rejoinsUnread; simp [hattA, hlA, hOn, hrun, hwt, hm, himp, hg]
            have := hRJ hrj
            rw [hfa] at this
            exact absurd this (by decide)
          · have hrl : returnsLacking A t = true := by
              unfold returnsLacking; simp [hattA, hlA, hOn, hrun, hwt, hm, hLack himp hRS (Or.inr hc)]
            rw [hRL] at hrl; exact absurd hrl (by decide)
        · rfl
      exact hshut ⟨hAllZ, Or.inr ⟨hDoneZ, hJCZ.trans hJCt, hTAZ, hACZ, hCAHZ.trans hCAHt,
        hPHC hOn (Or.inr ⟨hrun, hwt, hm⟩)⟩⟩
    · exact hshut ⟨hAllZ, Or.inl hOn⟩

/-- info: 'ProgressLine.Workflow.Progress.Close.attestSettled_of_rel' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms attestSettled_of_rel

end Close
end Progress
end Workflow

end ProgressLine

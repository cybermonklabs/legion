import Cores.Workflow.ProgressCloseRead

/-!
# What the close leaves of the attesting tasks (INFRA-6532)

`attestSettled_of_rel`: where the close's result `S` keeps the invariant, holds none of the excluded configurations
(`Excluded`), and stands to the state `A` the settle's last pass read as the close leaves it (`CloseRel`: each task as
`A` had it, or moved to a state that is neither passed nor waiting for its attestation, its view kept; an attesting task
of `S` not returned by the last pass, and not rejoined where a rejoin moves it), every open attesting task of `S` has its
read due or waits for a task as `AttestSettled` asks.

The proof reads each open attesting task `t`:

* a need that is not finished, or an input that has not passed at a head and is not finished, is a `WaitsFor` edge
  down the plan (`DownEdge`); a finished input with no head is `HeadsRecorded`'s finding. So the needs are done and the
  join is ready, and on `A` the join, its currency and the attestation heads read as on `S` (`ProgressCloseRead`).
* passed: the last pass did not return or rejoin it, so its own head's read stands, or its read is due on `S`; where it
  implements, the read lacks no input. Then each finish condition holds, or is a finding (`StaleJoinUnrejoined`,
  `MissingAttestationHead`, `PullMovedAfterPass`, `OwnAttestationStale`, `FinishedAttesterUncovered`), or names an
  attester that is open and does not attest, or attests and waits for an input that does not; all of them together is
  `FinishOwed`.
* waiting at a step that does not merge: its work does not stand (`WorkNotStanding`), its approval is not at its head
  (`ApprovalNotAtHead`), or the settle would release it (`AttestationReleasable`).
* waiting at the merge's gate: another open task is a gate edge; else, its read is due, or it is returned by the last
  pass or `GateUnreadable`; else its gate is shut by a finding, or would open (`AttestationReleasable`).
-/

namespace Workflow
namespace Progress
namespace Close

/-! ## What the close leaves of a task -/

/-- What the close leaves of a task after its settle's last pass read it: the task as it was, or the task of the same
view moved to a state that is neither passed nor waiting for its attestation (returned, rejoined, released from its wait
for its agent), or verifying where it merges (its merge taken). -/
def CloseMoved (x y : Task) : Prop :=
  y = x ∨ (SameView x y ∧ ((y.state = TaskRunning ∧ y.wait ≠ WaitAttestation) ∨ y.state = TaskAwaitingChildren ∨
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
  rcases h with h | ⟨-, ⟨hr, hw⟩ | hs | ⟨hs, -⟩⟩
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
  rcases h with h | ⟨-, ⟨hr, -⟩ | hs | ⟨-, hm⟩⟩
  · exact Or.inl h
  · simp [stepsPassed, hr, TaskRunning, TaskPassed, TaskVerifying, TaskDone] at hp
  · simp [stepsPassed, hs, TaskAwaitingChildren, TaskPassed, TaskVerifying, TaskDone] at hp
  · exact Or.inr hm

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
    onMainByOwnPullRequest t = false := by
  cases h : onMainByOwnPullRequest t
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
    have hf : (taskIndex tasks u.id).2 = true := (Workflow.taskIndex_found (List.mem_map_of_mem hu)).1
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
        exact h
    · exfalso
      have : ((stepAt t p).2 = false ∨ (stepAt t p).1.attests = false) := by
        by_cases h1 : (stepAt t p).2 = true
        · exact Or.inr (by simpa using fun h2 => hok ⟨h1, h2⟩)
        · exact Or.inl (by simpa using h1)
      rcases this with h1 | h1 <;> simp [ha, h1] at h
  · simp [ha] at h

/-- A failed check whose input passed at a recorded head is stale evidence, or a verdict other than a pass at the
input's current head. -/
theorem stale_or_failAtHead {s : State} {t : Task} {p : Int64} {id : String} (hc : coverFails s t p id = true)
    (hph : (taskOf s.tasks id).1.passedHead ≠ "") (hsp : id ≠ t.id → stepsPassed (taskOf s.tasks id).1 = true) :
    EvidenceStale s t p id ∨ FailAtHead s t p id := by
  unfold coverFails at hc
  unfold EvidenceStale FailAtHead
  generalize evidenceOf s.evidence id t.id p = e at hc ⊢
  rcases e with ⟨a, ok⟩
  cases ok
  · exact Or.inl (Or.inl rfl)
  · by_cases hs : a.sourceHead = (taskOf s.tasks id).1.passedHead
    · by_cases hv : a.verdict = VerdictPass
      · refine Or.inl (Or.inr (Or.inr ⟨hv, ?_⟩))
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
    · exact Or.inl (Or.inr (Or.inl hs))

/-- Outside the findings, an open attesting task whose own attestation does not cover reads an input of another task
that has not passed: an input that passed at a recorded head with no cover is stale evidence (`OwnAttestationStale`)
or a verdict other than a pass at its current head (`FailedAtHead`). -/
theorem uncovered_input {S : State} (hI : Inv S) (hX : Excluded S) {v : Task} (hv : OpenAttesting S v)
    (hcov : attesterCovered S v = false) :
    ∃ w ∈ S.tasks, w.id ∈ attesterInputs S v ∧ w.id ≠ v.id ∧ stepsPassed w = false := by
  have hN := nodup_of_inv hI
  refine Classical.byContradiction fun hno => ?_
  have hH : InputsHeaded S v := by
    intro id hid
    obtain ⟨w, hw, rfl⟩ := attesterInput_task hI hv.1 hid
    rw [taskOf_mem hN hw]
    refine ⟨fun h0 => ?_, fun hne => ?_⟩
    · by_cases hsp : stepsPassed w = true
      · exact hX.headsRecorded v hv w hw (Or.inr ⟨hid, Or.inl hsp⟩) h0
      · by_cases hidv : w.id = v.id
        · exact hX.headsRecorded v hv w hw (Or.inr ⟨hid, Or.inr hidv⟩) h0
        · exact hno ⟨w, hw, hid, hidv, by simpa using hsp⟩
    · show stepsPassed w = true
      cases hsp : stepsPassed w
      · exact absurd ⟨w, hw, hid, hne, hsp⟩ hno
      · rfl
  obtain ⟨k, hk, hp, id, hid, hc⟩ := attesterCovered_false hcov
  obtain ⟨hph, hsp⟩ := hH id (attestedInputs_sub hid)
  rcases stale_or_failAtHead hc hph hsp with h | h
  · exact hX.ownAttestationStale ⟨v, hv.1, hv, hH, k, hk, hp, id, hid, h⟩
  · exact hX.failedAtHead ⟨v, hv.1, hv, hH, k, hk, hp, id, hid, h⟩

/-! ## The attesting tasks the close leaves -/

/-- **What the close leaves of the attesting tasks**, read against the state its settle's last pass read. -/
theorem attestSettled_of_rel {A S : State} (hI : Inv S) (hX : Excluded S) (hR : CloseRel A S) :
    AttestSettled S := by
  have hN := nodup_of_inv hI
  have hl : S.lingers = false := hI.2.1.1
  have hNK : ∀ t ∈ S.tasks, ∀ n ∈ t.needs, ∃ u ∈ S.tasks, u.id = n := hI.1.2.2.2.2.2.2.2.2.2
  have hV := hR.views
  intro t ht hF ha
  refine Classical.byContradiction fun hno => ?_
  have noRead : ¬ ReadDue S t := fun h => hno (Or.inl h)
  have hOA : OpenAttesting S t := ⟨ht, hF, ha⟩
  have hFound : ∀ id ∈ t.needs ++ implementationInputs S.tasks t, ∃ u ∈ S.tasks, u.id = id := fun id hid => by
    rcases List.mem_append.mp hid with h | h
    · exact hNK t ht id h
    · obtain ⟨u, hu, hid', -⟩ := implInput_task hI h; exact ⟨u, hu, hid'⟩
  -- a task that waits for its attestation and does not merge: its join is ready, or it waits for an input that has not
  -- passed
  by_cases hwn : t.state = TaskRunning ∧ t.wait = WaitAttestation ∧ merges t = false
  · obtain ⟨hrun, hwt, hmt⟩ := hwn
    by_cases hRd : (joinInputs S.tasks t).2 = true
    · have hns : ¬ WorkUnstood S t := fun h => hX.workNotStanding ⟨t, ht, hF, hrun, hwt, h⟩
      have hrev : ¬ (phaseAt t = Reviewing ∧ onMainByOwnPullRequest t = false ∧
          ¬ ((rowHere S t).decision.state = DecisionApproved ∧ (rowHere S t).decision.head = t.pullHead)) :=
        fun ⟨h1, h2, h3⟩ => hX.approvalNotAtHead ⟨t, ht, hF, hrun, hwt, h1, h2, h3⟩
      exact hX.attestationReleasable ⟨t, ht, hF, hrun, hwt, hRd, hns, Or.inr ⟨hrev, Or.inl hmt⟩⟩
    · obtain ⟨id, hid, hbad⟩ : ∃ id ∈ t.needs ++ implementationInputs S.tasks t,
          ¬ ((taskOf S.tasks id).2 = true ∧ stepsPassed (taskOf S.tasks id).1 = true ∧
            (taskOf S.tasks id).1.passedHead ≠ "") :=
        Classical.byContradiction fun h => hRd (joinInputs_ready fun id hid =>
          Classical.byContradiction fun hno => h ⟨id, hid, hno⟩)
      obtain ⟨u, hu, rfl⟩ := hFound id hid
      rw [taskOf_mem hN hu] at hbad
      simp only [true_and] at hbad
      cases hsp : stepsPassed u
      · have hFu : Finished u = false := by
          cases h : Finished u
          · rfl
          · rw [stepsPassed_of_finished h] at hsp; exact absurd hsp (by decide)
        have hnp : u.state ≠ TaskPassed := fun hp => by rw [stepsPassed_of_passed hp] at hsp; exact absurd hsp (by decide)
        exact hno (Or.inr ⟨u, WaitsFor.input hu hid (Or.inl hsp) hFu, Or.inr (Or.inl ⟨hid, hnp⟩)⟩)
      · exact hbad ⟨hsp, hX.headsRecorded t hOA u hu (Or.inl ⟨hid, hsp⟩)⟩
  -- passed, or waiting at the merge's gate
  have hPM : t.state = TaskPassed ∨ merges t = true := by
    rcases ha with hp | ⟨hrun, hwt⟩
    · exact Or.inl hp
    · cases hm : merges t
      · exact absurd ⟨hrun, hwt, hm⟩ hwn
      · exact Or.inr rfl
  have noEdge : ∀ u, WaitsFor S t u →
      (¬ Attesting u ∨ DownEdge S t u ∨ ReadDue S u ∨ ∃ w, WaitsFor S u w ∧ ¬ Attesting w) → False :=
    fun u hw hu => hno (Or.inr ⟨u, hw, Or.inr (Or.inr ⟨hPM, hu⟩)⟩)
  -- the needs are finished, the inputs passed at a head
  have hNeeds : ∀ u ∈ S.tasks, u.id ∈ t.needs → Finished u = true := fun u hu hn => by
    cases hf : Finished u
    · exact (noEdge u (WaitsFor.need hu hn hf) (Or.inr (Or.inl (Or.inl (List.mem_append_left _ hn))))).elim
    · rfl
  have hIn : ∀ u ∈ S.tasks, u.id ∈ t.needs ++ implementationInputs S.tasks t →
      stepsPassed u = true ∧ u.passedHead ≠ "" := fun u hu hm => by
    by_cases hok : stepsPassed u = true ∧ u.passedHead ≠ ""
    · exact hok
    · have hbad : stepsPassed u = false ∨ u.passedHead = "" := by
        by_cases h1 : stepsPassed u = true
        · exact Or.inr (Classical.byContradiction fun h2 => hok ⟨h1, h2⟩)
        · exact Or.inl (by simpa using h1)
      cases hf : Finished u
      · exact (noEdge u (WaitsFor.input hu hm hbad hf) (Or.inr (Or.inl (Or.inl hm)))).elim
      · have hsp := stepsPassed_of_finished hf
        exact ⟨hsp, hX.headsRecorded t hOA u hu (Or.inl ⟨hm, hsp⟩)⟩
  have hDone : inputsDone S.tasks t = true := by
    unfold inputsDone
    rw [List.all_eq_true]
    intro id hid
    obtain ⟨u, hu, rfl⟩ := hNK t ht id hid
    rw [taskOf_mem hN hu]
    simp only [Bool.true_and]
    exact hNeeds u hu hid
  have hReady : (joinInputs S.tasks t).2 = true := joinInputs_ready fun id hid => by
    obtain ⟨u, hu, rfl⟩ := hFound id hid
    rw [taskOf_mem hN hu]
    exact ⟨rfl, hIn u hu hid⟩
  -- the join, its currency and the attestation heads read as on the last pass's input
  have hTk : ∀ id ∈ t.needs ++ implementationInputs S.tasks t, taskOf A.tasks id = taskOf S.tasks id := by
    intro id hid
    obtain ⟨u, hu, rfl⟩ := hFound id hid
    obtain ⟨j, hj, hju⟩ := List.getElem_of_mem hu
    have hSj : S.tasks.getD j default = u := by simp [List.getD_eq_getElem?_getD, hj, hju]
    have hjA : j < A.tasks.length := hR.length ▸ hj
    have hmv := hR.moved j
    rw [hSj] at hmv
    have hAj : A.tasks.getD j default = u := by
      rcases closeMoved_passed hmv (hIn u hu hid).1 with h | h
      · exact h.symm
      · rw [input_not_merges hI ht hu hid] at h; exact absurd h (by decide)
    have hAmem : u ∈ A.tasks := by rw [← hAj]; exact Rows.getD_mem hjA
    have hNA : (A.tasks.map (·.id)).Nodup := by rw [← hV.ids]; exact hN
    rw [taskOf_mem hNA hAmem, taskOf_mem hN hu]
  have hImpl : implementationInputs A.tasks t = implementationInputs S.tasks t :=
    (implementationInputs_agree hV t).symm
  have hJoin : joinInputs A.tasks t = joinInputs S.tasks t := joinInputs_congr hImpl hTk
  have hJC : joinedCurrent A.tasks t = joinedCurrent S.tasks t := joinedCurrent_congr hJoin
  have hCAH : containsAttestationHeads A t = containsAttestationHeads S t :=
    (containsAttestationHeads_agree hV hR.evidence t).symm
  have hDoneA : inputsDone A.tasks t = true := by
    rw [inputsDone_congr fun id hid => hTk id (List.mem_append_left _ hid)]; exact hDone
  have hReadyA : (joinInputs A.tasks t).2 = true := by rw [hJoin]; exact hReady
  -- the task, as the last pass read it
  obtain ⟨k, hk, hkt⟩ := List.getElem_of_mem ht
  have hSk : S.tasks.getD k default = t := by simp [List.getD_eq_getElem?_getD, hk, hkt]
  have haS : Attesting (S.tasks.getD k default) := hSk ▸ ha
  have hAk : A.tasks.getD k default = t := by
    have := closeMoved_attesting (hR.moved k) haS
    rw [hSk] at this; exact this.symm
  obtain ⟨hRL, hRJ⟩ := hR.attesting k haS
  rw [hAk] at hRL hRJ
  obtain ⟨-, -, -, hatt, hend, hgw, -, -, -⟩ := carried_of_inv hI ht
  have hattS : S.attests = true := by
    apply hatt
    rcases ha with h | ⟨-, h⟩
    · exact Or.inl h
    · exact Or.inr h
  have hattA : A.attests = true := hR.attests ▸ hattS
  have hlA : A.lingers = false := hR.lingers ▸ hl
  have hNoRun : (latestRunAt S.runs t.id t.«at»).2 = false → (latestRunAt A.runs t.id t.«at»).2 = false := by
    intro h
    cases h' : (latestRunAt A.runs t.id t.«at»).2
    · rfl
    · rw [hR.runs _ _ h'] at h; exact absurd h (by decide)
  have hLack : implements t = true → ownHeadCovered t = true →
      (joinedCurrent S.tasks t = false ∨ containsAttestationHeads S t = false) → readLacksInput A t = true := by
    intro himp hohc h
    unfold readLacksInput
    rw [himp, hDoneA, hReadyA, hohc, hJC, hCAH]
    rcases h with h | h <;> simp [h]
  -- its own attestation covers, and the attestation of it is complete
  have hAC : attesterCovered S t = true := by
    cases hc : attesterCovered S t
    · exfalso
      obtain ⟨w, hw, hwi, hne, hsp⟩ := uncovered_input hI hX hOA hc
      unfold attesterInputs at hwi
      split at hwi
      · exact hne (List.mem_singleton.mp hwi)
      · rw [(hIn w hw (List.mem_append_right _ hwi)).1] at hsp; exact absurd hsp (by decide)
    · rfl
  have hTA : taskAttested S t.id = true := by
    cases htA : taskAttested S t.id
    · exfalso
      obtain ⟨u, hu, hatu, x, hx, hxi, hcu⟩ := uncovered_of_taskAttested htA
      by_cases hut : u.id = t.id
      · have : u = t := C5Frames.eq_of_ids_nodup hN hu ht hut
        rw [this, hAC] at hcu; exact absurd hcu (by decide)
      · cases hFu : Finished u
        · have hw : WaitsFor S t u := WaitsFor.attester hu hut hatu hx hxi hcu hFu
          by_cases hau : Attesting u
          · obtain ⟨w, hw', hwi, hne, hsp⟩ := uncovered_input hI hX ⟨hu, hFu, hau⟩ hcu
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
              exact noEdge u hw (Or.inr (Or.inr (Or.inr ⟨w, hWuw, hnaw⟩)))
          · exact noEdge u hw (Or.inl hau)
        · exact hX.finishedAttesterUncovered ⟨t, u, x, hOA, hu, hut, hatu, hx, hxi, hcu, hFu⟩
    · rfl
  -- a read of its own head stands: its head moved, or it is current
  have hPHC : ownHeadCovered t = true → passedHeadCurrent t = true := by
    intro hohc
    cases hp : passedHeadCurrent t
    · exfalso
      have hjh : t.joinedHead ≠ "" := by
        unfold ownHeadCovered at hohc
        simp only [Bool.and_eq_true, bne_iff_ne, ne_eq] at hohc
        exact hohc.1
      unfold passedHeadCurrent at hp
      rw [hohc] at hp
      simp [hjh] at hp
      exact hX.pullMovedAfterPass ⟨t, hOA, hohc, hp.1, hp.2⟩
    · rfl
  rcases ha with hp | ⟨hrun, hwt⟩
  · -- passed
    have hsp := stepsPassed_of_passed hp
    have hOn := onMain_false_of_open hF hsp
    have hline : 0 < t.line.length := (hend hp).2
    have hOHC : ownHeadCovered t = true := by
      cases hc : ownHeadCovered t
      · exfalso
        cases hrn : (latestRunAt S.runs t.id t.«at»).2
        · have hunr : unreadable A t = true := by
            unfold unreadable; rw [hDoneA, hc, hNoRun hrn]; rfl
          cases himp : implements t
          · have hrj : rejoinsUnread A t = true := by
              unfold rejoinsUnread; simp [hattA, hlA, hOn, hp, himp, hunr]
            have := hRJ hrj
            rw [firstAttesting_ok t hline (hI.1.1.2.2 t ht)] at this
            exact absurd this (by decide)
          · have hrl : returnsLacking A t = true := by
              unfold returnsLacking; simp [hattA, hlA, hOn, hp, himp, hunr]
            rw [hRL] at hrl; exact absurd hrl (by decide)
        · exact noRead ⟨hDone, hc, hrn⟩
      · rfl
    have hJCt : joinedCurrent S.tasks t = true := by
      cases hj : joinedCurrent S.tasks t
      · exfalso
        cases himp : implements t
        · exact hX.staleJoinUnrejoined ⟨t, ht, hp, hF, himp, hReady, hj⟩
        · have hrl : returnsLacking A t = true := by
            unfold returnsLacking; simp [hattA, hlA, hOn, hp, hLack himp hOHC (Or.inl hj)]
          rw [hRL] at hrl; exact absurd hrl (by decide)
      · rfl
    have hCAHt : containsAttestationHeads S t = true := by
      cases hc : containsAttestationHeads S t
      · exfalso
        cases himp : implements t
        · exact hX.missingAttestationHead ⟨t, hOA, himp, hc⟩
        · have hrl : returnsLacking A t = true := by
            unfold returnsLacking; simp [hattA, hlA, hOn, hp, hLack himp hOHC (Or.inr hc)]
          rw [hRL] at hrl; exact absurd hrl (by decide)
      · rfl
    exact hX.finishOwed ⟨t, ht, hp, hF, hDone, hJCt, hTA, hAC, hCAHt, hPHC hOHC⟩
  · -- waiting for its attestation
    have hns : ¬ WorkUnstood S t := fun h => hX.workNotStanding ⟨t, ht, hF, hrun, hwt, h⟩
    have hrev : ¬ (phaseAt t = Reviewing ∧ onMainByOwnPullRequest t = false ∧
        ¬ ((rowHere S t).decision.state = DecisionApproved ∧ (rowHere S t).decision.head = t.pullHead)) :=
      fun ⟨h1, h2, h3⟩ => hX.approvalNotAtHead ⟨t, ht, hF, hrun, hwt, h1, h2, h3⟩
    cases hm : merges t
    · exact hX.attestationReleasable ⟨t, ht, hF, hrun, hwt, hReady, hns, Or.inr ⟨hrev, Or.inl hm⟩⟩
    · -- the merge's gate
      have hAll : ∀ u ∈ S.tasks, u.id ≠ t.id → inputDone u = true := fun u hu hne => by
        cases hf : Finished u
        · exact (noEdge u (WaitsFor.gate hm hwt hu hne hf) (Or.inr (Or.inl (Or.inr ⟨hm, hne⟩)))).elim
        · exact hf
      have hGate : ¬ GateOpens S t := fun h =>
        hX.attestationReleasable ⟨t, ht, hF, hrun, hwt, hReady, hns, Or.inr ⟨hrev, Or.inr h⟩⟩
      have hOn : onMainByOwnPullRequest t = false := by
        cases h : onMainByOwnPullRequest t
        · rfl
        · exact (hGate ⟨hAll, Or.inl h⟩).elim
      have hOHC : ownHeadCovered t = true := by
        cases hc : ownHeadCovered t
        · exfalso
          cases hrn : (latestRunAt S.runs t.id t.«at»).2
          · cases himp : implements t
            · exact hX.gateUnreadable ⟨t, ht, hF, hrun, hwt, hm, himp,
                by unfold unreadable; rw [hDone, hc, hrn]; rfl⟩
            · have hunr : unreadable A t = true := by
                unfold unreadable; rw [hDoneA, hc, hNoRun hrn]; rfl
              have hrl : returnsLacking A t = true := by
                unfold returnsLacking; simp [hattA, hlA, hOn, hrun, hwt, hm, himp, hunr]
              rw [hRL] at hrl; exact absurd hrl (by decide)
          · exact noRead ⟨hDone, hc, hrn⟩
        · rfl
      have hJCt : joinedCurrent S.tasks t = true := by
        cases hj : joinedCurrent S.tasks t
        · exfalso
          cases himp : implements t
          · exact hX.attestationReleasable ⟨t, ht, hF, hrun, hwt, hReady, hns, Or.inl ⟨himp, hOn, Or.inr (Or.inr hj)⟩⟩
          · have hrl : returnsLacking A t = true := by
              unfold returnsLacking; simp [hattA, hlA, hOn, hrun, hwt, hm, hLack himp hOHC (Or.inl hj)]
            rw [hRL] at hrl; exact absurd hrl (by decide)
        · rfl
      have hCAHt : containsAttestationHeads S t = true := by
        cases hc : containsAttestationHeads S t
        · exfalso
          cases himp : implements t
          · exact hX.missingAttestationHead ⟨t, hOA, himp, hc⟩
          · have hrl : returnsLacking A t = true := by
              unfold returnsLacking; simp [hattA, hlA, hOn, hrun, hwt, hm, hLack himp hOHC (Or.inr hc)]
            rw [hRL] at hrl; exact absurd hrl (by decide)
        · rfl
      exact hGate ⟨hAll, Or.inr ⟨hPHC hOHC, hDone, hJCt, hTA, hAC, hCAHt⟩⟩

/-- info: 'Workflow.Progress.Close.attestSettled_of_rel' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms attestSettled_of_rel

end Close
end Progress
end Workflow

import Cores.Workflow.ProgressCloseRead
import Cores.Workflow.ProgressPassHead

/-!
# What the close leaves of the attesting tasks (INFRA-6532)

`attestSettled_of_rel`: where the close's result `S` keeps the invariant, records a read head with every pass in its
evidence (`PassReadHead`, a part of `Kept`), holds none of the stalls #10082's copy leaves (`Excluded`), stands to the
state `A` the settle's last pass read as the close leaves it (`CloseRel`: each task as `A` had it, or moved from a
running or passed task to a state that is neither passed nor waiting for its attestation, its view kept, or, while a
task verifies, held by the last pass for that verifying, its wait alone written; an attesting task of `S` that waits
for no verifying not returned by the last pass, and not rejoined where a rejoin moves it), and stands to the settle's
stepping `Z` as `FixRel` says (each task as `Z` had it or moved, the evidence and the attesting tasks' rows kept, and
one more pass of the settle changes nothing of `Z`), every open
attesting task of `S` has its read due, is held by a verifying, or waits for a task as `AttestSettled` asks.

The proof reads each open attesting task `t`:

* a task that waits for a verifying is held by it: a task verifies (`VerifyingStands`, what the close leaves).
* a need that is not finished, or an input that has not passed at a head and is not finished, is a `WaitsFor` edge
  down the plan (`DownEdge`); a finished input with no head is the stall `¬ HeadsRecorded`. So the needs are done and
  the join is ready, and on `A` and on `Z` the join, its currency, the attestation heads and the inputs a read
  compares (`readInputs`) read as on `S`.
* its own attestation covers its inputs: else an input fails the check on its own evidence. A current pass with no
  read head is no such failure (`PassReadHead`, `not_noReadHead`). Where the attester implements, the failure is the
  gap `OwnAttestationStale` or `FailedAtHead`; where it implements nothing and is not on main, the stall
  `StaleOwnEvidence`; where it is on main, it waits at a step (an open task on main has not passed), whose work stands
  (else `WorkNotStanding`), so the settle's next pass would move it on, unless its gate is read and waits for another
  task (`MainGateWaits`).
* every attester its attestation reaches covers: else that attester is open and waits as `AttestSettled` asks, or is
  finished and `t` waits for an input of its own that has not passed (`WaitsFor.throughFinished`), or is finished with
  every input passed: the stall `FinishedAttesterUncovered`; so the attestation is complete on `Z` (`covered_back`,
  `reach_back`).
* passed: the last pass did not return or rejoin it, so the read of its own head stands for the inputs it needs now
  (`readStands`, or its read is due on `S`), its pull request did not move after the pass (else `PullMovedAfterPass`),
  and, where it implements, the read lacks no input. Then each finish condition holds on `Z`, or is a stall
  (`TesterMissingAttestationHead`, `MergeMissingAttestationHead`), and the settle's next pass would make it done.
* waiting at a step that does not merge: its work does not stand (`WorkNotStanding`), it waits for an input that has
  not passed, its review's approval is not at its pull request's head (`ApprovalNotAtHead`), or the settle's next pass
  would rejoin it or move it on.
* waiting at the merge's gate: another open task is a gate edge; else, on main its gate is open; off main, its read is
  due, or the last pass returns or rejoins it, or its gate is open on `Z`, which the settle's next pass would read
  (`fix_rule`).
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

/-- What the close leaves of a task after its settle's last pass read it, the last pass's hold counted: moved as
`CloseMoved` says, or, while a task verifies, a task the verifying guard holds (`holdable`) waiting for that verifying,
its wait alone written (`verifyingHeld`: the last pass holds a task it would return or rejoin, LEGION's rule and ruling
(a); no act after it moves such a task but as `CloseMoved` says). -/
def CloseLeaves (x y : Task) : Prop := CloseMoved x y ∨ (holdable x = true ∧ y = { x with wait := WaitVerifying })

/-- The close's result `S` read against the state `A` its settle's last pass read. Where no task of `A` verifies, the
last pass holds no task, so each task is `A`'s or moved as `CloseMoved` says, and none waits for a verifying
(`unverified`). -/
structure CloseRel (A S : State) : Prop where
  length : S.tasks.length = A.tasks.length
  moved : ∀ j, CloseLeaves (A.tasks.getD j default) (S.tasks.getD j default)
  attesting : ∀ j, Attesting (S.tasks.getD j default) → (S.tasks.getD j default).wait ≠ WaitVerifying →
    returnsLacking A (A.tasks.getD j default) = false ∧
    (rejoinsUnread A (A.tasks.getD j default) = true →
      (stepAt (A.tasks.getD j default) (firstAttesting (A.tasks.getD j default))).2 = false)
  unverified : aTaskVerifies A.tasks = false → ∀ j, CloseMoved (A.tasks.getD j default) (S.tasks.getD j default) ∧
    (S.tasks.getD j default).wait ≠ WaitVerifying
  evidence : S.evidence = A.evidence
  attests : S.attests = A.attests
  lingers : S.lingers = A.lingers
  outOfWorkflow : S.outOfWorkflow = A.outOfWorkflow
  runs : ∀ id p, (latestRunAt A.runs id p).2 = true → (latestRunAt S.runs id p).2 = true

theorem CloseMoved.view {x y : Task} (h : CloseMoved x y) : SameView x y := by
  rcases h with rfl | ⟨h, -⟩
  · exact SameView.refl _
  · exact h

theorem CloseLeaves.view {x y : Task} (h : CloseLeaves x y) : SameView x y := by
  rcases h with h | ⟨-, rfl⟩
  · exact h.view
  · exact SameView.wait x _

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

/-- `CloseMoved` composes. -/
theorem CloseMoved.trans {x y z : Task} (h1 : CloseMoved x y) (h2 : CloseMoved y z) : CloseMoved x z := by
  rcases h1 with rfl | ⟨hv1, hx1, hs1⟩
  · exact h2
  · rcases h2 with rfl | ⟨hv2, -, hs2⟩
    · exact Or.inr ⟨hv1, hx1, hs1⟩
    · exact Or.inr ⟨hv1.trans hv2, hx1, hs2⟩

/-- An attesting task the close leaves, waiting for no verifying, is the one it read. -/
theorem closeLeaves_attesting {x y : Task} (h : CloseLeaves x y) (ha : Attesting y) (hw : y.wait ≠ WaitVerifying) :
    y = x := by
  rcases h with h | ⟨-, rfl⟩
  · exact closeMoved_attesting h ha
  · exact (hw rfl).elim

/-- A task the close leaves whose steps passed is the one it read but perhaps its wait, or the task that merges. -/
theorem closeLeaves_passed {x y : Task} (h : CloseLeaves x y) (hp : stepsPassed y = true) :
    (∃ w, y = { x with wait := w }) ∨ merges y = true := by
  rcases h with h | ⟨-, rfl⟩
  · rcases closeMoved_passed h hp with h | h
    · exact Or.inl ⟨x.wait, h⟩
    · exact Or.inr h
  · exact Or.inl ⟨_, rfl⟩

/-- The engine's acts after the last pass move a task it held as they move any passed or running task, or keep it. -/
theorem CloseLeaves.trans_moved {x y z : Task} (h1 : CloseLeaves x y) (h2 : CloseMoved y z) : CloseLeaves x z := by
  rcases h1 with h1 | ⟨hh, rfl⟩
  · exact Or.inl (h1.trans h2)
  · rcases h2 with rfl | ⟨hv, -, hs⟩
    · exact Or.inr ⟨hh, rfl⟩
    · refine Or.inl (Or.inr ⟨(SameView.wait x _).trans hv, ?_, hs⟩)
      rcases holdable_state hh with hp | ⟨hr, -⟩
      · exact Or.inr hp
      · exact Or.inl hr

/-- A move before the last pass leaves no task it moved holdable: the last pass holds only a task the move kept. -/
theorem CloseMoved.trans_leaves {x y z : Task} (h1 : CloseMoved x y) (h2 : CloseLeaves y z) : CloseLeaves x z := by
  rcases h2 with h2 | ⟨hh, rfl⟩
  · exact Or.inl (h1.trans h2)
  · rcases h1 with rfl | ⟨-, -, ⟨hr, hw⟩ | hs | ⟨hs, -⟩⟩
    · exact Or.inr ⟨hh, rfl⟩
    · exfalso
      rcases holdable_state hh with hp | ⟨-, hw'⟩
      · rw [hr] at hp; exact absurd hp (by decide)
      · exact hw hw'
    · exfalso
      rcases holdable_state hh with hp | ⟨hr, -⟩
      · rw [hs] at hp; exact absurd hp (by decide)
      · rw [hs] at hr; exact absurd hr (by decide)
    · exfalso
      rcases holdable_state hh with hp | ⟨hr, -⟩
      · rw [hs] at hp; exact absurd hp (by decide)
      · rw [hs] at hr; exact absurd hr (by decide)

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

theorem attestationTarget_join {s : State} {t : Task} {id : String}
    (hplan : LoadedAttestationTargets s) (ht : t ∈ s.tasks)
    (h : id ∈ attestationTargets s.tasks t) (hne : id ≠ t.id) :
    id ∈ t.needs ++ implementationInputs s.tasks t := by
  unfold attestationTargets at h
  have hlisted : id ∈ integrationAttestationTargets s.tasks t := by
    split at h
    · exact (List.mem_cons.mp h).resolve_left hne
    · exact h
  exact hplan t ht id (integrationAttestationTargets_selected hlisted).1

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

private abbrev WindowState := Option (Int64 × Int64) × Int64 × Int64

private def windowStep (last : Int64) (step : LineStep) (a : WindowState) : Id (ForInStep WindowState) :=
  let p := a.2.1
  let first := a.2.2
  if step.attests then
    if p ≥ last then pure (.done (some (p, last), p, first))
    else pure (.yield (none, p + 1, if first == 0 then p else first))
  else pure (.yield (none, p + 1, first))

private def windowResult (last : Int64) (a : WindowState) : Int64 × Int64 :=
  a.1.getD (a.2.2, last)

private theorem window_eq (t : Task) :
    attestationWindow t =
      windowResult (lastImplementation t)
        (Id.run (forIn t.line (none, 1, 0) (windowStep (lastImplementation t)))) := by
  unfold attestationWindow windowStep windowResult
  simp only [Id.run]
  rfl

private theorem window_scan {limit : Nat} (hbound : limit < 2 ^ 62) (last : Int64) :
    ∀ (line : List LineStep) (k : Nat) (first : Int64), k + line.length ≤ limit →
      (first = 0 ∨ ∃ j < k, first = Int64.ofNat (j + 1)) →
      let w := windowResult last (Id.run (forIn line (none, Int64.ofNat (k + 1), first) (windowStep last)))
      w.2 = last ∧ (w.1 = 0 ∨ ∃ j < limit, w.1 = Int64.ofNat (j + 1)) ∧
      (first ≠ 0 ∨ line.any (·.attests) = true → w.1 ≠ 0) := by
  intro line
  induction line with
  | nil =>
      intro k first hk hf
      refine ⟨rfl, hf.imp id ?_, ?_⟩
      · rintro ⟨j, hj, he⟩
        exact ⟨j, by simp at hk; omega, he⟩
      · rintro (h | h)
        · exact h
        · contradiction
  | cons step rest ih =>
      intro k first hk hf
      have hk' : k + 1 + rest.length ≤ limit := by simp only [List.length_cons] at hk; omega
      have hklt : k < limit := by omega
      have hfirst : first = 0 ∨ ∃ j < k + 1, first = Int64.ofNat (j + 1) :=
        hf.imp id (fun ⟨j, hj, he⟩ => ⟨j, by omega, he⟩)
      have hp : Int64.ofNat (k + 1) ≠ 0 := Rows.ofNat_ne_zero (by omega)
      have hsuc : Int64.ofNat (k + 1) + 1 = Int64.ofNat (k + 1 + 1) := Rows.ofNat_succ _
      simp only [List.forIn_cons, windowStep]
      by_cases ha : step.attests = true
      · by_cases hb : Int64.ofNat (k + 1) ≥ last
        · simp only [ha, hb, ↓reduceIte, Id.run_pure, Id.run_bind]
          exact ⟨rfl, Or.inr ⟨k, hklt, rfl⟩, fun _ => hp⟩
        · by_cases hzero : first = 0
          · simp only [ha, hb, hzero, beq_self_eq_true, ↓reduceIte, Id.run_pure, Id.run_bind, hsuc]
            obtain ⟨hl, hpos, hn⟩ := ih (k + 1) (Int64.ofNat (k + 1)) hk' (Or.inr ⟨k, by omega, rfl⟩)
            exact ⟨hl, hpos, fun _ => hn (Or.inl hp)⟩
          · simp only [ha, hb, beq_eq_false_iff_ne.mpr hzero, Bool.false_eq_true, ↓reduceIte,
              Id.run_pure, Id.run_bind, hsuc]
            obtain ⟨hl, hpos, hn⟩ := ih (k + 1) first hk' hfirst
            exact ⟨hl, hpos, fun _ => hn (Or.inl hzero)⟩
      · have hb : step.attests = false := Bool.of_not_eq_true ha
        simp only [hb, Bool.false_eq_true, ↓reduceIte, Id.run_pure, Id.run_bind, hsuc,
          List.any_cons, Bool.false_or]
        exact ih (k + 1) first hk' hfirst

theorem attestationWindow_bounds (t : Task) (hN : t.line.length < 2 ^ 62) :
    (attestationWindow t).2 = lastImplementation t ∧
    ((attestationWindow t).1 = 0 ∨ ∃ j < t.line.length, (attestationWindow t).1 = Int64.ofNat (j + 1)) ∧
    (t.line.any (·.attests) = true → (attestationWindow t).1 ≠ 0) := by
  rw [window_eq]
  obtain ⟨hl, hr, hp⟩ := window_scan hN (lastImplementation t) t.line 0 0 (by omega) (Or.inl rfl)
  exact ⟨hl, hr, fun h => hp (Or.inr h)⟩

/-- A selected attester is on its line. With no implementation and no attester, Go uses step 1. -/
theorem firstAttesting_ok (t : Task) (h0 : 0 < t.line.length) (hN : t.line.length < 2 ^ 62)
    (hfirst : (attestationWindow t).1 ≠ 0 ∨ lastImplementation t = 0) :
    (stepAt t (firstAttesting t)).2 = true := by
  obtain ⟨hl, hz | ⟨j, hj, he⟩, _⟩ := attestationWindow_bounds t hN
  · have hlast := hfirst.resolve_left (fun h => h hz)
    have hh : attestationWindow t = (0, 0) := Prod.ext hz (hl.trans hlast)
    simpa [firstAttesting, firstAttestingPlace, hh] using Rows.stepAt_place t h0 hN
  · have hz : (attestationWindow t).1 ≠ 0 := by rw [he]; exact Rows.ofNat_ne_zero (by omega)
    have hp : firstAttesting t = Int64.ofNat (j + 1) := by
      unfold firstAttesting firstAttestingPlace
      rcases hw : attestationWindow t with ⟨first, last⟩
      simp only [hw] at hz he ⊢
      simp [hz, he]
    rw [hp, Rows.stepAt_place t hj hN]

/-! ## An attestation that does not cover -/

/-- An id an attestation of `v` reads names a task of the state. -/
theorem attesterInput_task {S : State} {v : Task} (hv : v ∈ S.tasks) {id : String}
    (h : id ∈ attestationTargets S.tasks v) : ∃ w ∈ S.tasks, w.id = id := by
  unfold attestationTargets at h
  split at h
  · rcases List.mem_cons.mp h with he | hil
    · exact ⟨v, hv, he.symm⟩
    · exact List.mem_map.mp (integrationAttestationTargets_mem hil)
  · exact List.mem_map.mp (integrationAttestationTargets_mem h)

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
    id ∈ attestationTargets s.tasks t :=
  attestedInputs_target_mem h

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
  · exact Or.inr (Or.inl h)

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

/-! ## The close's result read against the settle's stepping -/

/-- The close's result `S` read against the stepping `Z` the settle of the attestations leaves, where one more pass of
the settle changes nothing of `Z` (`fix`, `settleFix_fixpoint`): each task as `Z` had it, moved, or held by the last
pass for a verifying (`CloseLeaves`: the carried joins, the last pass's returns, rejoins and holds, the engine's acts
and the release), the evidence, the plan's attests, the tree's lingers and whether the issue is out of the workflow
kept, and the rows of each attesting task of `S` kept. Where no task of `Z` verifies, no task is held and none waits
for a verifying (`unverified`). -/
structure FixRel (Z : Stepping) (S : State) : Prop where
  length : S.tasks.length = Z.s.tasks.length
  moved : ∀ j, CloseLeaves (Z.s.tasks.getD j default) (S.tasks.getD j default)
  evidence : S.evidence = Z.s.evidence
  attests : S.attests = Z.s.attests
  lingers : S.lingers = Z.s.lingers
  outOfWorkflow : S.outOfWorkflow = Z.s.outOfWorkflow
  rows : ∀ j, Attesting (S.tasks.getD j default) → ∀ p r,
    rowOf S.rows (S.tasks.getD j default).id p r = rowOf Z.s.rows (S.tasks.getD j default).id p r
  fix : settlePass Z = Z
  unverified : aTaskVerifies Z.s.tasks = false → ∀ j,
    CloseMoved (Z.s.tasks.getD j default) (S.tasks.getD j default) ∧ (S.tasks.getD j default).wait ≠ WaitVerifying
  entry : ∀ j, Attesting (S.tasks.getD j default) →
    let t := S.tasks.getD j default
    let role := (stepAt t t.«at»).1.role
    (entryRun S.runs t.id t.«at» role).1.entry = (entryRun Z.s.runs t.id t.«at» role).1.entry

theorem FixRel.views {Z : Stepping} {S : State} (h : FixRel Z S) : ViewsAgree Z.s.tasks S.tasks :=
  ⟨h.length, fun j => (h.moved j).view⟩

/-- The one merge of `S` (`Inv`'s `OneMerge`) is the one merge of `Z`: the close keeps each task's view. -/
theorem FixRel.oneMerge {Z : Stepping} {S : State} (hI : Inv S) (h : FixRel Z S) :
    ∀ t ∈ Z.s.tasks, ∀ u ∈ Z.s.tasks, merges t = true → merges u = true → t.id = u.id := by
  intro t ht u hu hmt hmu
  obtain ⟨j, hj, hjt⟩ := List.getElem_of_mem ht
  obtain ⟨k, hk, hku⟩ := List.getElem_of_mem hu
  have hZj : Z.s.tasks.getD j default = t := by simp [List.getD_eq_getElem?_getD, hj, hjt]
  have hZk : Z.s.tasks.getD k default = u := by simp [List.getD_eq_getElem?_getD, hk, hku]
  have hvj := (h.moved j).view
  have hvk := (h.moved k).view
  rw [hZj] at hvj
  rw [hZk] at hvk
  have hSj : S.tasks.getD j default ∈ S.tasks := Rows.getD_mem (by rw [h.length]; exact hj)
  have hSk : S.tasks.getD k default ∈ S.tasks := Rows.getD_mem (by rw [h.length]; exact hk)
  have := hI.1.2.2.2.2.1.1 _ hSj _ hSk (by rw [merges_of_view hvj]; exact hmt) (by rw [merges_of_view hvk]; exact hmu)
  rw [hvj.1, hvk.1] at this
  exact this

/-- An attesting task of `S` that waits for no verifying is `Z`'s at its index. -/
theorem FixRel.attesting {Z : Stepping} {S : State} (h : FixRel Z S) {t : Task} (ht : t ∈ S.tasks)
    (ha : Attesting t) (hw : t.wait ≠ WaitVerifying) :
    ∃ j, j < Z.s.tasks.length ∧ S.tasks.getD j default = t ∧ Z.s.tasks.getD j default = t := by
  obtain ⟨j, hj, hjt⟩ := List.getElem_of_mem ht
  have hSj : S.tasks.getD j default = t := by simp [List.getD_eq_getElem?_getD, hj, hjt]
  refine ⟨j, by rw [← h.length]; exact hj, hSj, ?_⟩
  have := closeLeaves_attesting (h.moved j) (hSj ▸ ha) (hSj ▸ hw)
  rw [hSj] at this
  exact this.symm

/-- The rows `S` keeps of an attesting task read alike on `Z`. -/
theorem FixRel.rowAt {Z : Stepping} {S : State} (h : FixRel Z S) {j : Nat}
    (ha : Attesting (S.tasks.getD j default)) (p : Int64) (r : String) :
    rowAt S.rows (S.tasks.getD j default).id p r = rowAt Z.s.rows (S.tasks.getD j default).id p r :=
  SettleAttest.rowAt_of (h.rows j ha) p r

private theorem taskOf_back_index {a b : List Task} (hV : ViewsAgree a b) (hN : (b.map (·.id)).Nodup)
    {u : Task} (hu : u ∈ b) :
    ∃ j, b.getD j default = u ∧ taskOf a u.id = (a.getD j default, true) := by
  obtain ⟨j, hj, hju⟩ := List.getElem_of_mem hu
  have hbj : b.getD j default = u := by simp [List.getD_eq_getElem?_getD, hj, hju]
  have hja : j < a.length := by rw [← hV.1]; exact hj
  have hNa : (a.map (·.id)).Nodup := by rw [← hV.ids]; exact hN
  have hid : (a.getD j default).id = u.id := by rw [← hbj]; exact (hV.2 j).1.symm
  refine ⟨j, hbj, ?_⟩
  rw [← hid]
  exact taskOf_mem hNa (Rows.getD_mem hja)

/-- A passed, non-merging task lookup is unchanged, or differs only by setting a holdable source task's wait
to `WaitVerifying`. Both lookups preserve the found flag. The unchanged case may already carry that wait. -/
theorem taskOf_back {a b : List Task} (hl : b.length = a.length)
    (hm : ∀ j, CloseLeaves (a.getD j default) (b.getD j default)) (hN : (b.map (·.id)).Nodup) {u : Task}
    (hu : u ∈ b) (hp : stepsPassed u = true) (hmu : merges u = false) :
    taskOf a u.id = taskOf b u.id ∨
      ((taskOf b u.id).2 = (taskOf a u.id).2 ∧ holdable (taskOf a u.id).1 = true ∧
        (taskOf b u.id).1 = RejoinMono.Waited (taskOf a u.id).1) := by
  obtain ⟨j, hbj, hlook⟩ := taskOf_back_index ⟨hl, fun j => (hm j).view⟩ hN hu
  have hmv := hm j
  rw [hbj] at hmv
  rw [hlook, taskOf_mem hN hu]
  rcases hmv with hmj | ⟨hh, he⟩
  · rcases closeMoved_passed hmj hp with he | hmerge
    · exact Or.inl (congrArg (fun x => (x, true)) he.symm)
    · rw [hmu] at hmerge
      exact absurd hmerge (by decide)
  · exact Or.inr ⟨rfl, hh, he⟩

/-- With only `CloseMoved`, a passed, non-merging task lookup is unchanged. -/
theorem taskOf_back_of_moved {a b : List Task} (hl : b.length = a.length)
    (hm : ∀ j, CloseMoved (a.getD j default) (b.getD j default)) (hN : (b.map (·.id)).Nodup) {u : Task}
    (hu : u ∈ b) (hp : stepsPassed u = true) (hmu : merges u = false) :
    taskOf a u.id = taskOf b u.id := by
  obtain ⟨j, hbj, hlook⟩ := taskOf_back_index ⟨hl, fun j => (hm j).view⟩ hN hu
  have hmj := hm j
  rw [hbj] at hmj
  rw [hlook, taskOf_mem hN hu]
  rcases closeMoved_passed hmj hp with he | hmerge
  · rw [he]
  · rw [hmu] at hmerge
    exact absurd hmerge (by decide)

private theorem taskOf_back_alike {a b : List Task} (hl : b.length = a.length)
    (hm : ∀ j, CloseLeaves (a.getD j default) (b.getD j default)) (hN : (b.map (·.id)).Nodup) {u : Task}
    (hu : u ∈ b) (hp : stepsPassed u = true) (hmu : merges u = false) :
    FoundAlike (taskOf a u.id) (taskOf b u.id) := by
  rcases taskOf_back hl hm hN hu hp hmu with h | ⟨hf, -, he⟩
  · exact FoundAlike.of_eq h
  · exact ⟨hf, WaitVerifying, he⟩

/-- The join of `t`, where each id it joins names a task of `b` that passed and does not merge, reads alike on `a`. -/
theorem joinInputs_back {a b : List Task} (hl : b.length = a.length)
    (hm : ∀ j, CloseLeaves (a.getD j default) (b.getD j default)) (hN : (b.map (·.id)).Nodup) {t : Task}
    (hIn : ∀ id ∈ t.needs ++ implementationInputs b t, ∃ u ∈ b, u.id = id ∧ stepsPassed u = true ∧ merges u = false) :
    joinInputs a t = joinInputs b t :=
  joinInputs_congr (implementationInputs_agree ⟨hl, fun j => (hm j).view⟩ t).symm fun id hid => by
    obtain ⟨u, hu, rfl, hp, hmu⟩ := hIn id hid
    exact taskOf_back_alike hl hm hN hu hp hmu

theorem stepAt_view {x y : Task} (h : SameView x y) (p : Int64) : stepAt y p = stepAt x p := by
  unfold stepAt; rw [h.2.1]

theorem isStepPlace_view {x y : Task} (h : SameView x y) (p : Int64) : isStepPlace y p = isStepPlace x p := by
  unfold isStepPlace; rw [stepAt_view h]

theorem implementationInputs_view (tasks : List Task) {x y : Task} (h : SameView x y) :
    implementationInputs tasks y = implementationInputs tasks x := by
  unfold implementationInputs needsFuel; rw [h.2.2.1]

theorem integrationAttestationTargets_view (tasks : List Task) {x y : Task} (h : SameView x y) :
    integrationAttestationTargets tasks y = integrationAttestationTargets tasks x :=
  integrationAttestationTargets_congr rfl h.1 h.targets (fun _ => rfl)

theorem integrationAttestationTargets_agree {a b : List Task} (h : ViewsAgree a b) (t : Task) :
    integrationAttestationTargets b t = integrationAttestationTargets a t :=
  integrationAttestationTargets_congr h.ids rfl rfl (fun id => implements_of_view (h.find id).2)

theorem lastImplementation_view {x y : Task} (h : SameView x y) : lastImplementation y = lastImplementation x := by
  unfold lastImplementation; rw [h.2.1]

theorem attestedInputs_view (s : State) {x y : Task} (h : SameView x y) (p : Int64) :
    attestedInputs s y p = attestedInputs s x p := by
  unfold attestedInputs
  rw [stepAt_view h, attestationWindow_line h.2.2.1, integrationAttestationTargets_view _ h]
  unfold attestationTargets
  rw [implements_of_view h, h.1, integrationAttestationTargets_view _ h]

theorem attestationTargets_view (s : State) {x y : Task} (h : SameView x y) :
    attestationTargets s.tasks y = attestationTargets s.tasks x := by
  unfold attestationTargets
  rw [implements_of_view h, h.1, integrationAttestationTargets_view _ h]

theorem attestedInputs_agree {a b : State} (h : ViewsAgree a.tasks b.tasks) (ha : b.attests = a.attests) (t : Task)
    (p : Int64) : attestedInputs b t p = attestedInputs a t p := by
  unfold attestedInputs; rw [ha, integrationAttestationTargets_agree h t]

theorem FixRel.retry_same {Z : Stepping} {S : State} (hF : FixRel Z S) {t : Task}
    (ht : t ∈ S.tasks) (ha : Attesting t) :
    retriesListedInput S t (stepAt t t.«at»).1.role = retriesListedInput Z.s t (stepAt t t.«at»).1.role := by
  obtain ⟨j, hj, hjt⟩ := List.getElem_of_mem ht
  have hSj : S.tasks.getD j default = t := by simp [List.getD_eq_getElem?_getD, hj, hjt]
  have ha' : Attesting (S.tasks.getD j default) := by simpa only [hSj] using ha
  have he := hF.entry j ha'
  simp only [hSj] at he
  exact retriesListedInput_congr t (stepAt t t.«at»).1.role
    (attestedInputs_agree hF.views hF.attests t t.«at») hF.evidence he

theorem completionInputs_ready_implementing {s : State} {t : Task} {p : Int64}
    (hi : implements t = true)
    (h : ∀ id ∈ attestedInputs s t p, (taskOf s.tasks id).1.passedHead ≠ "" ∧
      (id ≠ t.id → stepsPassed (taskOf s.tasks id).1 = true)) : (completionInputs s t p).2 = true := by
  let L := attestedInputs s t p
  let F := fun id (out : Option (List Input × Bool) × List Input) =>
    let u := (taskOf s.tasks id).1
    if u.passedHead == "" || id != t.id && !stepsPassed u then
      ForInStep.done (some ([], false), out.2)
    else ForInStep.yield (none, putInput out.2 { key := id, head := u.passedHead })
  have hbody : ∀ id ∈ L, ∀ out, ∃ out', F id (none, out) = ForInStep.yield (none, out') := by
    intro id hm out
    obtain ⟨hh, hpass⟩ := h id hm
    unfold F
    have hg : ((taskOf s.tasks id).1.passedHead == "" || id != t.id &&
        !stepsPassed (taskOf s.tasks id).1) = false := by
      by_cases he : id = t.id
      · simp [he, hh]
      · simp [he, hh, hpass he]
    simp only [hg, Bool.false_eq_true, ↓reduceIte]
    exact ⟨_, rfl⟩
  unfold completionInputs
  simp only [Id.run_bind, Id.run_pure, hi, ↓reduceIte]
  rw [forIn_none_fst L _ F hbody]


theorem attestationTargets_agree {a b : State} (h : ViewsAgree a.tasks b.tasks) (u : Task) :
    attestationTargets b.tasks u = attestationTargets a.tasks u := by
  unfold attestationTargets; rw [integrationAttestationTargets_agree h u]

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
    have hii := attestationTarget_join hI.1.loadedAttestationTargets hv' (attestedInputs_sub hid) hne
    obtain ⟨u, hu, rfl⟩ := attesterInput_task hv' (attestedInputs_sub hid)
    rw [taskOf_mem hN hu] at hs
    have hfa := taskOf_back_alike hV.1 hF.moved hN hu hs (input_not_merges hI hv' hu hii)
    rw [← hfa.steps_eq, taskOf_mem hN hu]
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
      y ∈ attestationTargets S.tasks v ∧ attesterCovered S v = false := by
  induction h with
  | self => exact Or.inl AttestReach.self
  | @via v x y hv hl _ _ hy hx ih =>
    obtain ⟨j, hj, hjv⟩ := List.getElem_of_mem hv
    have hZj : Z.s.tasks.getD j default = v := by simp [List.getD_eq_getElem?_getD, hj, hjv]
    have hjS : j < S.tasks.length := by rw [hF.length]; exact hj
    have hvv : SameView v (S.tasks.getD j default) := hZj ▸ (hF.moved j).view
    have hv' : S.tasks.getD j default ∈ S.tasks := Rows.getD_mem hjS
    have hl' : (S.tasks.getD j default).line.any (fun step => step.attests) = true := by rw [hvv.2.1]; exact hl
    have hai : attestationTargets S.tasks (S.tasks.getD j default) = attestationTargets Z.s.tasks v := by
      rw [attestationTargets_view _ hvv, attestationTargets_agree hF.views]
    rcases ih with hrS | hU
    · cases hcS : attesterCovered S (S.tasks.getD j default)
      · exact Or.inr ⟨_, hv', hl', y, hrS, by rw [hai]; exact hy, hcS⟩
      · exact Or.inl (AttestReach.via hv' hl' hcS hrS (by rw [hai]; exact hy) (by rw [hai]; exact hx))
    · exact Or.inr hU

/-- The work `S` reads of a waiting task stands on `Z`, where it stands on `S`. -/
theorem workStands_of {s : State} {Zs : State} {v : Task} (h : Workflow.stepRow Zs v = rowHere s v)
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
theorem not_workStands_of {s : State} {Zs : State} {v : Task} (h : Workflow.stepRow Zs v = rowHere s v)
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
    (ha : Attesting v) : Workflow.stepRow Z.s v = rowHere S v := by
  obtain ⟨j, hj, hjv⟩ := List.getElem_of_mem hv
  have hSj : S.tasks.getD j default = v := by simp [List.getD_eq_getElem?_getD, hj, hjv]
  unfold Workflow.stepRow rowHere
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
    · exact hI.1.knownNeeds v hv id h
    · obtain ⟨u, hu, hid', -⟩ := implInput_task hI h; exact ⟨u, hu, hid'⟩
  obtain ⟨u, hu, rfl⟩ := hfound
  have := joinInputs_passed S.tasks v hready u.id hid
  rw [taskOf_mem hN hu] at this
  exact ⟨u, hu, rfl, this, input_not_merges hI hv hu hid⟩

/-- Where every task of `S` but `t`, the task that merges, is done, every task of `Z` but `t` is done: the close moves
no task to done, and keeps a passed task that does not merge. -/
theorem allDone_back {Z : Stepping} {S : State} (hI : Inv S) (hF : FixRel Z S) {t : Task} (ht : t ∈ S.tasks)
    (hm : merges t = true) (hAll : ∀ u ∈ S.tasks, u.id ≠ t.id → inputDone u = true) :
    ∀ u ∈ Z.s.tasks, u.id ≠ t.id → inputDone u = true := by
  intro u hu hne
  obtain ⟨j, hj, hju⟩ := List.getElem_of_mem hu
  have hZj : Z.s.tasks.getD j default = u := by simp [List.getD_eq_getElem?_getD, hj, hju]
  have hjS : j < S.tasks.length := by rw [hF.length]; exact hj
  have hmvj := hF.moved j
  rw [hZj] at hmvj
  have hSu : S.tasks.getD j default ∈ S.tasks := Rows.getD_mem hjS
  have hne' : (S.tasks.getD j default).id ≠ t.id := by rw [hmvj.view.1]; exact hne
  have hdone := hAll _ hSu hne'
  rcases closeLeaves_passed hmvj (stepsPassed_of_finished hdone) with ⟨w, hw⟩ | h
  · rw [hw] at hdone; exact hdone
  · exact absurd (hI.1.2.2.2.2.1.1 t ht _ hSu hm h).symm hne'

/-- **Outside the stalls, an open attesting task whose own attestation does not cover, and whose join is ready, reads
an input of another task that has not passed.** Else an input that passed at a recorded head fails the check on the
attester's own evidence: a stale row, or a verdict other than a pass at the input's current head, since every pass
records a read head (`stale_or_failAtHead`). Of an attester that implements, that is the gap `OwnAttestationStale` or
`FailedAtHead`. Of one that implements nothing and is not on main, it is the SHARED stall `StaleOwnEvidence`: #10082's
settle has no rerun for it. One on main has not passed, so it waits at a step; its work stands (else
`WorkNotStanding`), so the settle's next pass would move it on (`fix_rule`), unless its merge's gate is read and shut:
on main that gate waits only for another task not done, the SHARED stall `MainGateWaits`. -/
theorem uncovered_input {Z : Stepping} {S : State} (hI : Inv S) (hP : PassReadHead S) (hX : Excluded S)
    (hF : FixRel Z S) {v : Task} (hv : OpenAttesting S v) (hcov : attesterCovered S v = false)
    (hready : (joinInputs S.tasks v).2 = true) :
    ∃ w ∈ S.tasks, w.id ∈ attestationTargets S.tasks v ∧ w.id ≠ v.id ∧ stepsPassed w = false := by
  have hN := nodup_of_inv hI
  refine Classical.byContradiction fun hno => ?_
  have hH : InputsHeaded S v := by
    intro id hid
    obtain ⟨w, hw, rfl⟩ := attesterInput_task hv.1 hid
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
  have hcases := stale_or_failAtHead hP hc hph hsp
  cases himp : implements v
  · cases hon : onMain v
    · -- off main: its own evidence is stale or not a pass, and the copy reruns no such attester
      exact hX.staleOwnEvidence ⟨v, hv.1, hv, hH, himp, hon, k, hk, hp, id, hid, hcases⟩
    · -- on main: open, so not passed; it waits where its work stands, and the settle's next pass would move it on
      have hnp : stepsPassed v = false := by
        cases h : stepsPassed v
        · rfl
        · rw [onMain_false_of_open hv.2.1 h] at hon; exact absurd hon (by decide)
      obtain ⟨hrun, hwt⟩ : v.state = TaskRunning ∧ v.wait = WaitAttestation := by
        rcases hv.2.2 with hpass | h
        · rw [stepsPassed_of_passed hpass] at hnp; exact absurd hnp (by decide)
        · exact h
      have hwv : v.wait ≠ WaitVerifying := by rw [hwt]; decide
      obtain ⟨j, hjZ, -, hZj⟩ := hF.attesting hv.1 hv.2.2 hwv
      have hZN : (Z.s.tasks.map (·.id)).Nodup := by rw [← hF.views.ids]; exact hN
      have hZa : Z.s.attests = true := hF.attests ▸ attests_of_attesting hI hv.1 hv.2.2
      have hZl : Z.s.lingers = false := hF.lingers ▸ hI.2.1.1
      have hreadyZ : SettleAttest.JoinReady Z.s v := by
        unfold SettleAttest.JoinReady
        rw [hF.joinInputs_eq hI hv.1 hready]
        exact hready
      have hrule := fix_rule Z hZN hZa hZl hF.fix (hF.oneMerge hI) j hjZ
      rw [hZj] at hrule
      have hns : ¬ WorkUnstood S v := fun h => hX.workNotStanding ⟨v, hv.1, hv.2.1, hrun, hwt, hready, h⟩
      have hws : SettleAttest.WaitsSettled Z.s v :=
        ⟨hrun, hwt, hreadyZ, stepAt_of_waiting hI hv.1 hrun hwt, workStands_of (hF.stepRow hv.1 hv.2.2) hns⟩
      have hfaV (hno : implements v = false) : (stepAt v (firstAttesting v)).2 = true :=
        firstAttesting_ok v (line_pos_of_attesting hI hv.1 hv.2.2) (hI.1.1.2.2 v hv.1)
          (Or.inr (lastImplementation_of_implements hno))
      -- the waiting rejoin takes an attester on main too (`Step.lean:500`): at the fixpoint it does not stand here,
      -- nor is it held for a verifying, since it waits for its attestation
      have hmv : SettleAttest.MovesOn Z.s v := by
        have hret : ¬ SettleAttest.ListedRetry Z.s v := by
          unfold SettleAttest.ListedRetry retriesListedInput
          simp [hon]
        refine ⟨hws, ⟨fun h => ?_, hret⟩, fun _ h => by rw [hon] at h; exact absurd h (by decide)⟩
        rcases hrule.2.1 (SettleAttest.Rejoins.waiting ⟨h.1, hws, h.2⟩) with h' | h'
        · exact Bool.false_ne_true (h'.symm.trans (hfaV h.1))
        · exact verifyingHeld_ne (holdable_of_attesting hv.2.2) hwv h'.2
      obtain ⟨hg, hshut⟩ := hrule.2.2 hmv
      refine hX.mainGateWaits ⟨v, hv.1, hv.2.1, hon, hrun, hwt, hg.1, hcov, ?_⟩
      refine Classical.byContradiction fun hall => hshut ⟨allDone_back hI hF hv.1 hg.1 fun u hu hne => ?_, Or.inl hon⟩
      cases hd : inputDone u
      · exact absurd ⟨u, hu, hne, hd⟩ hall
      · rfl
  · rcases hcases with h | h
    · exact hX.ownAttestationStale ⟨v, hv.1, hv, hH, himp, k, hk, hp, id, hid, h⟩
    · exact hX.failedAtHead ⟨v, hv.1, hv, hH, himp, k, hk, hp, id, hid, h⟩

/-! ## The read of a task's own head -/

/-- A ready join gives the inputs a read compares (`readInputs`), ready. -/
theorem readInputs_ready {s : State} {t : Task} (h : (joinInputs s.tasks t).2 = true) :
    (readInputs s t).2 = true := by
  unfold readInputs
  generalize joinInputs s.tasks t = p at h ⊢
  obtain ⟨ins, r⟩ := p
  simp only at h
  subst h
  simp

/-- A read that stands covered a joined head. -/
theorem joinedHead_of_readStands {s : State} {t : Task} (h : readStands s t = true) : t.joinedHead ≠ "" := by
  unfold readStands ownHeadCovered at h
  intro he
  simp [he] at h

/-- A passed task stands past its line's first place (`Carried`): the settle's stale-join rejoin, whose first-start
guard (`t.«at» != 0`, a REGRESSION fix #10082 carries) leaves a task at place 0, reads it. -/
theorem at_ne_zero_of_passed {s : State} (hI : Inv s) {t : Task} (ht : t ∈ s.tasks) (hp : t.state = TaskPassed) :
    t.«at» ≠ 0 := by
  obtain ⟨-, -, -, -, hend, -⟩ := carried_of_inv hI ht
  obtain ⟨hlt, hpos⟩ := hend hp
  have hN : t.line.length < 2 ^ 62 := hI.1.1.2.2 t ht
  intro h0
  rw [h0, Int64.lt_iff_toInt_lt] at hlt
  rw [Int64.toInt_ofNat_of_lt (by omega)] at hlt
  simp at hlt
  omega

/-! ## The attesting tasks the close leaves -/

/-- **What the close leaves of the attesting tasks**, read against the state its settle's last pass read (`CloseRel`)
and against the settle's stepping (`FixRel`), where one more pass of the settle leaves no finish, no rejoin and no move
but at a shut gate or a hold already recorded (`fix_rule`), outside the stalls #10082's copy leaves (`Excluded`), and
where each wait for a verifying has a task that verifies (`VerifyingStands`, what the close leaves). -/
theorem attestSettled_of_rel {Z : Stepping} {A S : State} (hI : Inv S) (hP : PassReadHead S) (hX : Excluded S)
    (hR : CloseRel A S) (hF : FixRel Z S) (hVS : VerifyingStands S) : AttestSettled S := by
  have hN := nodup_of_inv hI
  have hl : S.lingers = false := hI.2.1.1
  have hNK := hI.1.knownNeeds
  have hV := hR.views
  have hVZ := hF.views
  have hZN : (Z.s.tasks.map (·.id)).Nodup := by rw [← hVZ.ids]; exact hN
  have hZl : Z.s.lingers = false := hF.lingers ▸ hl
  -- what one more pass of the settle leaves of an attesting task that waits for no verifying
  have rule : ∀ t ∈ S.tasks, Attesting t → t.wait ≠ WaitVerifying →
      (t.state = TaskPassed → ¬ SettleAttest.AttestationComplete Z.s t) ∧
      ¬ SettleAttest.RejoinsIdle Z.s t ∧ ¬ SettleAttest.RejoinsWaiting Z.s t ∧
      ¬ SettleAttest.RejoinsListed Z.s t ∧
      (SettleAttest.MovesOn Z.s t → SettleAttest.GateRead t ∧ ¬ SettleAttest.GateOpen Z.s t) := by
    intro t ht ha hw
    obtain ⟨j, hj, -, hZj⟩ := hF.attesting ht ha hw
    have hZa : Z.s.attests = true := hF.attests ▸ attests_of_attesting hI ht ha
    obtain ⟨r1, r2, r3⟩ := fix_rule Z hZN hZa hZl hF.fix (hF.oneMerge hI) j hj
    rw [hZj] at r1 r2 r3
    have hfa := firstAttesting_ok t (line_pos_of_attesting hI ht ha) (hI.1.1.2.2 t ht)
    have hne := verifyingHeld_ne (holdable_of_attesting ha) hw
    have noR : ¬ SettleAttest.Rejoins Z.s t := fun h => by
      have hp : (stepAt t (SettleAttest.rejoinPlace t)).2 = true := hfa
      rcases r2 h with h' | h'
      · exact Bool.false_ne_true (h'.symm.trans hp)
      · exact hne h'.2
    exact ⟨r1, fun h => noR (SettleAttest.Rejoins.idle h), fun h => noR (SettleAttest.Rejoins.waiting h),
      fun h => noR (SettleAttest.Rejoins.listed h), r3⟩
  have hFound : ∀ t ∈ S.tasks, ∀ id ∈ t.needs ++ implementationInputs S.tasks t, ∃ u ∈ S.tasks, u.id = id :=
    fun t ht id hid => by
      rcases List.mem_append.mp hid with h | h
      · exact hNK t ht id h
      · obtain ⟨u, hu, hid', -⟩ := implInput_task hI h; exact ⟨u, hu, hid'⟩
  have joinBlocked : ∀ t, OpenAttesting S t → ¬ ((joinInputs S.tasks t).2 = true) →
      ∃ u ∈ S.tasks, u.id ∈ t.needs ++ implementationInputs S.tasks t ∧ stepsPassed u = false ∧
        WaitsFor S t u := by
    intro t ht hj
    obtain ⟨id, hid, hbad⟩ : ∃ id ∈ t.needs ++ implementationInputs S.tasks t,
        ¬ ((taskOf S.tasks id).2 = true ∧ stepsPassed (taskOf S.tasks id).1 = true ∧
          (taskOf S.tasks id).1.passedHead ≠ "") :=
      Classical.byContradiction fun h => hj (joinInputs_ready fun id hid =>
        Classical.byContradiction fun hno => h ⟨id, hid, hno⟩)
    obtain ⟨u, hu, rfl⟩ := hFound t ht.1 id hid
    rw [taskOf_mem hN hu] at hbad
    cases hsp : stepsPassed u
    · have hf : Finished u = false := by
        cases h : Finished u
        · rfl
        · exact absurd (hsp.symm.trans (stepsPassed_of_finished h)) (by decide)
      exact ⟨u, hu, hid, hsp, WaitsFor.input hu hid (Or.inl hsp) hf⟩
    · exact (hbad ⟨rfl, hsp, hX.headsRecorded t ht u hu (Or.inl ⟨hid, hsp⟩)⟩).elim
  have unpassedInput : ∀ t ∈ S.tasks, ∀ u ∈ S.tasks,
      u.id ∈ t.needs ++ implementationInputs S.tasks t → stepsPassed u = false →
      ¬ Attesting u ∨ (u.state = TaskRunning ∧ u.wait = WaitAttestation ∧ merges u = false) := by
    intro t ht u hu hid hsp
    by_cases ha : Attesting u
    · rcases ha with hp | ⟨hr, hw⟩
      · exact absurd (hsp.symm.trans (stepsPassed_of_passed hp)) (by decide)
      · exact Or.inr ⟨hr, hw, input_not_merges hI ht hu hid⟩
    · exact Or.inl ha
  -- Outside the stalls, the rule moves on a task waiting for attestation whose join is ready.
  have movesZ : ∀ t ∈ S.tasks, Finished t = false →
      t.state = TaskRunning → t.wait = WaitAttestation → (joinInputs S.tasks t).2 = true →
      SettleAttest.WaitsSettled Z.s t ∧ SettleAttest.MovesOn Z.s t := by
    intro t ht hF0 hrun hwt hRd
    have ha : Attesting t := Or.inr ⟨hrun, hwt⟩
    have hwV : t.wait ≠ WaitVerifying := by rw [hwt]; decide
    have rW := (rule t ht ha hwV).2.2.1
    have joinZ := hF.joinInputs_eq hI ht
    have hrowZ := hF.stepRow ht ha
    have hRdZ : SettleAttest.JoinReady Z.s t := by unfold SettleAttest.JoinReady; rw [joinZ hRd]; exact hRd
    have hJCZ' : joinedCurrent Z.s.tasks t = joinedCurrent S.tasks t := joinedCurrent_congr (joinZ hRd)
    have hns : ¬ WorkUnstood S t := fun hns => hX.workNotStanding ⟨t, ht, hF0, hrun, hwt, hRd, hns⟩
    have hws : SettleAttest.WaitsSettled Z.s t :=
      ⟨hrun, hwt, hRdZ, stepAt_of_waiting hI ht hrun hwt, workStands_of hrowZ hns⟩
    have hnr : ¬ (implements t = false ∧ (SettleAttest.WorkRejected Z.s t ∨ SettleAttest.WorkUnreported Z.s t ∨
        joinedCurrent Z.s.tasks t = false)) := fun ⟨h1, h3⟩ => rW ⟨h1, hws, h3⟩
    have hnoRetry : ¬ SettleAttest.ListedRetry Z.s t := by
      intro hretry
      have hguard : retriesListedInput S t (stepAt t t.«at»).1.role = true :=
        (hF.retry_same ht ha).trans hretry
      have hImpl : implements t = true := by
        unfold retriesListedInput at hguard
        simp only [Bool.and_eq_true] at hguard
        exact hguard.1.1.2
      have hReady : (completionInputs Z.s t t.«at»).2 = true := by
        apply completionInputs_ready_implementing hImpl
        intro id hid
        have hin : id ∈ attestedInputs S t t.«at» := by
          rwa [attestedInputs_agree hF.views hF.attests t t.«at»]
        have hlisted := attestedInputs_sub hin
        obtain ⟨u, hu, rfl⟩ := attesterInput_task ht hlisted
        obtain ⟨-, huv⟩ := hF.views.find u.id
        have hhead := huv.2.2.2.1
        have huRead : (taskOf S.tasks u.id).1 = u := by rw [taskOf_mem hN hu]
        have hpass (hne : u.id ≠ t.id) : stepsPassed u = true := by
          have hk := attestationTarget_join hI.1.loadedAttestationTargets ht hlisted hne
          have h := joinInputs_passed S.tasks t hRd u.id hk
          rwa [huRead] at h
        refine ⟨?_, fun hne => ?_⟩
        · rw [← hhead, huRead]
          apply hX.headsRecorded t ⟨ht, hF0, ha⟩ u hu
          exact Or.inr ⟨hin, by
            by_cases he : u.id = t.id
            · exact Or.inr he
            · exact Or.inl (hpass he)⟩
        · have hk := attestationTarget_join hI.1.loadedAttestationTargets ht hlisted hne
          have hv := taskOf_back_alike hF.views.1 hF.moved hN hu (hpass hne) (input_not_merges hI ht hu hk)
          rw [← hv.steps_eq, huRead]
          exact hpass hne
      exact (rule t ht ha hwV).2.2.2.1 ⟨hrun, hwt, hRdZ, hws.2.2.2.1, hretry, hReady⟩
    refine ⟨hws, hws, ⟨hnr, hnoRetry⟩, fun hph hon => Classical.byContradiction fun hno => hX.approvalNotAtHead
      ⟨t, ht, hF0, hrun, hwt, hRd, hns, fun ⟨h1, h2⟩ => hnr ⟨h1, ?_⟩, hph, hon, by rw [← hrowZ]; exact hno⟩⟩
    unfold SettleAttest.WorkRejected SettleAttest.WorkUnreported
    rw [hrowZ, hJCZ']
    rcases h2 with h | h | h | h
    · exact Or.inl (Or.inl h)
    · exact Or.inl (Or.inr h)
    · exact Or.inr (Or.inl h)
    · exact Or.inr (Or.inr h)
  have waitingInput : ∀ t ∈ S.tasks, Finished t = false →
      t.state = TaskRunning → t.wait = WaitAttestation → merges t = false →
      ∃ u ∈ S.tasks, u.id ∈ t.needs ++ implementationInputs S.tasks t ∧ stepsPassed u = false ∧
        WaitsFor S t u := by
    intro t ht hf hr hw hm
    have ha : Attesting t := Or.inr ⟨hr, hw⟩
    refine joinBlocked t ⟨ht, hf, ha⟩ fun hRd => ?_
    have hwV : t.wait ≠ WaitVerifying := by rw [hw]; decide
    have hg := ((rule t ht ha hwV).2.2.2.2 (movesZ t ht hf hr hw hRd).2).1
    exact absurd hg.1 (by rw [hm]; decide)
  intro t ht hF0 ha
  by_cases hwV : t.wait = WaitVerifying
  · exact Or.inr (Or.inl ⟨hwV, hVS t ht hwV⟩)
  refine Classical.byContradiction fun hno => ?_
  have noRead : ¬ ReadDue S t := fun h => hno (Or.inl h)
  have hOA : OpenAttesting S t := ⟨ht, hF0, ha⟩
  obtain ⟨r1, rI, rW, _, r3⟩ := rule t ht ha hwV
  have hfa (hno : implements t = false) : (stepAt t (firstAttesting t)).2 = true :=
    firstAttesting_ok t (line_pos_of_attesting hI ht ha) (hI.1.1.2.2 t ht)
      (Or.inr (lastImplementation_of_implements hno))
  have hattS := attests_of_attesting hI ht ha
  have joinZ := hF.joinInputs_eq hI ht
  by_cases hwn : t.state = TaskRunning ∧ t.wait = WaitAttestation ∧ merges t = false
  · obtain ⟨u, _, hid, hsp, hw⟩ := waitingInput t ht hF0 hwn.1 hwn.2.1 hwn.2.2
    exact hno (Or.inr (Or.inr ⟨u, hw, Or.inr (Or.inl ⟨hid, fun hp =>
      Bool.false_ne_true (hsp.symm.trans (stepsPassed_of_passed hp))⟩)⟩))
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
    fun u hw hu => hno (Or.inr (Or.inr ⟨u, hw, Or.inr (Or.inr ⟨hPM, hu⟩)⟩))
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
    obtain ⟨u, hu, rfl⟩ := hFound t ht id hid
    rw [taskOf_mem hN hu]
    exact ⟨rfl, hIn u hu hid⟩
  -- the join, its currency and the attestation heads read as on the last pass's input
  have hTk : ∀ id ∈ t.needs ++ implementationInputs S.tasks t, FoundAlike (taskOf A.tasks id) (taskOf S.tasks id) := by
    intro id hid
    obtain ⟨u, hu, rfl⟩ := hFound t ht id hid
    exact taskOf_back_alike hR.length hR.moved hN hu (hIn u hu hid).1 (input_not_merges hI ht hu hid)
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
      exact taskOf_back_alike hVZ.1 hF.moved hN hu (stepsPassed_of_finished (hNeeds u hu hid))
        (input_not_merges hI ht hu (List.mem_append_left _ hid))
  have hCAHZ : containsAttestationHeads Z.s t = containsAttestationHeads S t :=
    (containsAttestationHeads_agree hVZ hF.evidence t).symm
  -- the inputs a read of its own head compares read alike on the last pass's input and on the settle's stepping
  have hRI : readInputs A t = readInputs S t :=
    readInputs_congr hJoin (neededAttestationHeads_agree hV hR.evidence t).symm
  have hRS : readStands A t = readStands S t := readStands_congr hRI
  have hRIZ : readInputs Z.s t = readInputs S t :=
    readInputs_congr (joinZ hReady) (neededAttestationHeads_agree hVZ hF.evidence t).symm
  have hPCZ : passedHeadCurrent Z.s t = passedHeadCurrent S t := by
    unfold passedHeadCurrent
    rw [readStands_congr hRIZ]
  -- the task, as the last pass read it
  obtain ⟨k, hk, hkt⟩ := List.getElem_of_mem ht
  have hSk : S.tasks.getD k default = t := by simp [List.getD_eq_getElem?_getD, hk, hkt]
  have haS : Attesting (S.tasks.getD k default) := hSk ▸ ha
  have hwS : (S.tasks.getD k default).wait ≠ WaitVerifying := hSk ▸ hwV
  have hAk : A.tasks.getD k default = t := by
    have := closeLeaves_attesting (hR.moved k) haS hwS
    rw [hSk] at this; exact this.symm
  obtain ⟨hRL, hRJ⟩ := hR.attesting k haS hwS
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
    rw [himp, hDoneA, hRS, hrs, hJC, hCAH]
    rcases h with h | h <;> simp [h]
  -- its own attestation covers
  have noCoverS : attesterCovered S t = false → False := by
    intro hc
    obtain ⟨w, hw, hwi, hne, hsp⟩ := uncovered_input hI hP hX hF hOA hc hReady
    rw [(hIn w hw (attestationTarget_join hI.1.loadedAttestationTargets ht hwi hne)).1] at hsp
    exact absurd hsp (by decide)
  have hACZ : attesterCovered Z.s t = true := by
    cases hc : attesterCovered Z.s t
    · exfalso
      obtain ⟨j, hj, hSj, hZj⟩ := hF.attesting ht ha hwV
      have := covered_back hI hF (j := j) (by rw [hF.length]; exact hj) (by rw [hZj]; exact hc)
      rw [hSj] at this
      exact noCoverS this
    · rfl
  -- no attester its attestation reaches leaves its inputs uncovered
  have noReach : ∀ u ∈ S.tasks, u.line.any (fun step => step.attests) = true → ∀ x, AttestReach S t.id x →
      x ∈ attestationTargets S.tasks u → attesterCovered S u = false → False := by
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
            have hp := joinInputs_passed S.tasks u hRu w.id (attestationTarget_join hI.1.loadedAttestationTargets hu hwi hne)
            rw [taskOf_mem hN hw', hsp] at hp
            cases hp
          · obtain ⟨w, hw', hid, hsp, hWuw⟩ := joinBlocked u ⟨hu, hFu, hau⟩ hRu
            exact noEdge u hw (Or.inr (Or.inr (Or.inr ⟨w, hWuw, unpassedInput u hu w hw' hid hsp⟩)))
        · exact noEdge u hw (Or.inl hau)
      · -- a finished attester: an input of its own that has not passed is what `t` waits for; else the copy, which
        -- reruns no done attester, leaves the stall `FinishedAttesterUncovered`
        by_cases hall : ∀ w ∈ S.tasks, w.id ∈ attestationTargets S.tasks u → w.id ≠ u.id → stepsPassed w = true
        · exact hX.finishedAttesterUncovered ⟨t, u, x, hOA, hu, hut, hatu, hx, hxi, hcu, hFu, hall⟩
        · obtain ⟨w, hw', hwi, hne, hsp⟩ : ∃ w ∈ S.tasks, w.id ∈ attestationTargets S.tasks u ∧ w.id ≠ u.id ∧
              stepsPassed w = false := by
            refine Classical.byContradiction fun h => hall fun w hw hwi hne => ?_
            cases hs : stepsPassed w
            · exact absurd ⟨w, hw, hwi, hne, hs⟩ h
            · rfl
          have hFw : Finished w = false := by
            cases h : Finished w
            · rfl
            · rw [stepsPassed_of_finished h] at hsp; exact absurd hsp (by decide)
          -- A non-implementing target can itself wait for attestation. Its blocked join leads to a lower input.
          have hW := WaitsFor.throughFinished hu hut hatu hx hxi hcu hFu hw' hwi hne hsp hFw
          rcases unpassedInput u hu w hw' (attestationTarget_join hI.1.loadedAttestationTargets hu hwi hne) hsp with hnaw | ⟨hrw, hww, hmw⟩
          · exact noEdge w hW (Or.inl hnaw)
          · obtain ⟨v, hv, hvI, hvP, hWwv⟩ := waitingInput w hw' hFw hrw hww hmw
            exact noEdge w hW (Or.inr (Or.inr (Or.inr ⟨v, hWwv, unpassedInput w hw' v hv hvI hvP⟩)))
  -- the attestation of it is complete on the settle's stepping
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
      have hai : attestationTargets S.tasks (S.tasks.getD j default) = attestationTargets Z.s.tasks u := by
        rw [attestationTargets_view _ hvv, attestationTargets_agree hVZ]
      rcases reach_back hF hx with hxS | ⟨v, hv, hatv, y, hyS, hyi, hcv⟩
      · exact noReach _ hu' (by rw [hvv.2.1]; exact hatu) x hxS (by rw [hai]; exact hxi) hcu'
      · exact noReach v hv hatv y hyS hyi hcv
    · rfl
  -- where the read of its own head stands, its pull request did not move after its pass: else the stall
  -- `PullMovedAfterPass`, since the copy's last pass returns or rejoins it only where the read lacks an input or none
  -- can be asked
  have hPHC : onMain t = false →
      (t.state = TaskPassed ∨ t.state = TaskRunning ∧ t.wait = WaitAttestation ∧ merges t = true) →
      readStands S t = true → passedHeadCurrent S t = true := by
    intro hOn hst hrs
    cases hp : passedHeadCurrent S t
    · exfalso
      have hjh := joinedHead_of_readStands hrs
      have h2 : (t.pullState == "" || carriedTo t t.joinedHead) = false := by
        unfold passedHeadCurrent at hp
        rw [hrs] at hp
        simpa [hjh] using hp
      simp only [Bool.or_eq_false_iff, beq_eq_false_iff_ne, ne_eq] at h2
      have h3 : t.pullHead ≠ t.joinedHead := by
        intro he
        have hc := h2.2
        unfold carriedTo at hc
        simp [he] at hc
      exact hX.pullMovedAfterPass ⟨t, hOA, hOn, hst, hrs, h2.1, h3⟩
    · rfl
  -- the read of its own head stands for the inputs it needs now, where it passed or waits at the merge's gate off
  -- main: else its read is due, or no read can be asked and the last pass returns it (it implements) or rejoins it
  have hRSt : onMain t = false →
      (t.state = TaskPassed ∨ t.state = TaskRunning ∧ t.wait = WaitAttestation ∧ merges t = true) →
      readStands S t = true := by
    intro hOn hst
    have hg : (t.state == TaskPassed || t.state == TaskRunning && t.wait == WaitAttestation && merges t) = true := by
      rcases hst with h | ⟨h1, h2, h3⟩
      · simp [h]
      · simp [h1, h2, h3]
    cases hc : readStands S t
    · exfalso
      cases hrn : (latestRunAt S.runs t.id t.«at»).2
      · have hunr : unreadable A t = true := by
          unfold unreadable
          rw [hDoneA, hRI, readInputs_ready hReady, hRS, hc, hNoRun hrn]
          rfl
        cases himp : implements t
        · have hrj : rejoinsUnread A t = true := by
            unfold rejoinsUnread
            simp only [hattA, hlA, hOn, himp, hunr, hg]
            rfl
          have := hRJ hrj
          rw [hfa himp] at this
          exact absurd this (by decide)
        · have hrl : returnsLacking A t = true := by
            unfold returnsLacking
            simp [hattA, hlA, hOn, himp, hunr, hg]
          rw [hRL] at hrl; exact absurd hrl (by decide)
      · exact noRead ⟨hDone, hc, hrn⟩
    · rfl
  rcases ha with hp | ⟨hrun, hwt⟩
  · -- passed
    have hsp := stepsPassed_of_passed hp
    have hOn := onMain_false_of_open hF0 hsp
    have hrs := hRSt hOn (Or.inl hp)
    have hJCt : joinedCurrent S.tasks t = true := by
      cases hj : joinedCurrent S.tasks t
      · exfalso
        cases himp : implements t
        · exact rI ⟨himp, hReadyZ, hJCZ.trans hj, Or.inl hp, at_ne_zero_of_passed hI ht hp⟩
        · have hrl : returnsLacking A t = true := by
            unfold returnsLacking; simp [hattA, hlA, hOn, hp, hLack himp hrs (Or.inl hj)]
          rw [hRL] at hrl; exact absurd hrl (by decide)
      · rfl
    have hCAHt : containsAttestationHeads S t = true := by
      cases hc : containsAttestationHeads S t
      · exfalso
        cases himp : implements t
        · cases hm : merges t
          · exact hX.testerMissingAttestationHead ⟨t, ht, hOA, hp, himp, hm, hc⟩
          · exact hX.mergeMissingAttestationHead ⟨t, ht, hOA, himp, hm, hc⟩
        · have hrl : returnsLacking A t = true := by
            unfold returnsLacking; simp [hattA, hlA, hOn, hp, hLack himp hrs (Or.inr hc)]
          rw [hRL] at hrl; exact absurd hrl (by decide)
      · rfl
    exact r1 hp ⟨hDoneZ, hJCZ.trans hJCt, hTAZ, hACZ, hCAHZ.trans hCAHt, hPCZ.trans (hPHC hOn (Or.inl hp) hrs)⟩
  · -- waiting at the merge's gate
    have hm : merges t = true := by
      cases h : merges t
      · exact absurd ⟨hrun, hwt, h⟩ hwn
      · rfl
    obtain ⟨hws, hmv⟩ := movesZ t ht hF0 hrun hwt hReady
    obtain ⟨-, hshut⟩ := r3 hmv
    have hAll : ∀ u ∈ S.tasks, u.id ≠ t.id → inputDone u = true := fun u hu hne => by
      cases hf : Finished u
      · exact (noEdge u (WaitsFor.gate hm hwt hu hne hf) (Or.inr (Or.inl (Or.inr ⟨hm, hne⟩)))).elim
      · exact hf
    have hAllZ := allDone_back hI hF ht hm hAll
    cases hOn : onMain t
    · have hrs := hRSt hOn (Or.inr ⟨hrun, hwt, hm⟩)
      have hJCt : joinedCurrent S.tasks t = true := by
        cases hj : joinedCurrent S.tasks t
        · exfalso
          cases himp : implements t
          · exact rW ⟨himp, hws, Or.inr (Or.inr (hJCZ.trans hj))⟩
          · have hrl : returnsLacking A t = true := by
              unfold returnsLacking; simp [hattA, hlA, hOn, hrun, hwt, hm, hLack himp hrs (Or.inl hj)]
            rw [hRL] at hrl; exact absurd hrl (by decide)
        · rfl
      have hCAHt : containsAttestationHeads S t = true := by
        cases hc : containsAttestationHeads S t
        · exfalso
          cases himp : implements t
          · exact hX.mergeMissingAttestationHead ⟨t, ht, hOA, himp, hm, hc⟩
          · have hrl : returnsLacking A t = true := by
              unfold returnsLacking; simp [hattA, hlA, hOn, hrun, hwt, hm, hLack himp hrs (Or.inr hc)]
            rw [hRL] at hrl; exact absurd hrl (by decide)
        · rfl
      exact hshut ⟨hAllZ, Or.inr ⟨hDoneZ, hJCZ.trans hJCt, hTAZ, hACZ, hCAHZ.trans hCAHt,
        hPCZ.trans (hPHC hOn (Or.inr ⟨hrun, hwt, hm⟩) hrs)⟩⟩
    · exact hshut ⟨hAllZ, Or.inl hOn⟩

/-- info: 'Workflow.Progress.Close.attestSettled_of_rel' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms attestSettled_of_rel

end Close
end Progress
end Workflow

import Cores.Workflow.ProgressCloseRead
import Cores.Workflow.ProgressPassHead
import Cores.Workflow.AttestHeadScope

/-!
# What the close leaves of the attesting tasks (INFRA-6532)

`attestSettled_of_rel`: where the close's result `S` keeps the invariant, records a read head with every pass in its
evidence (`PassReadHead`, a part of `Kept`), holds none of the stalls #10082's copy leaves (`Excluded`), stands to the
state `A` the settle's last pass read as the close leaves it (`CloseRel`: each task as `A` had it, or moved from a
running or passed task to a state that is neither passed nor waiting for its attestation, its view kept, or, while a
task verifies, held by the last pass for that verifying, its wait alone written; an attesting task of `S` that waits
for no verifying not returned by the last pass, and not rejoined where a rejoin moves it, unless, no task verifying, it
stalls at its merge's gate), and stands to the settle's stepping `Z` as `FixRel` says (each task as `Z` had it, moved
or held, the evidence, the generation and the attesting tasks' rows kept, and one more pass of the settle changes
nothing of `Z`), every open attesting task of `S` has its read due, stalls at its merge's gate (`GateStalled`), has its
stall told by the settle where no task verifies (`SettleAttest.TellsUnreadStalled`, `SettleAttest.TellsWorkStalled`),
is held by a verifying, has the settle's hold pending for a task that verifies in place of that tell, or waits for a
task as `AttestSettled` asks.

The proof reads each open attesting task `t`:

* a task that waits for a verifying is held by it: a task verifies (`VerifyingStands`, what the close leaves).
* a need that is not finished, or an input that has not passed at a head and is not finished, is a `WaitsFor` edge
  down the plan (`DownEdge`); a finished input with no head is the stall `¬ HeadsRecorded`. So the needs are done and
  the join is ready, and on `A` and on `Z` the work inputs (`workInputs`), the join, the currency of the work inputs
  (`joinedCurrent`), the attestation heads and the inputs a read compares (`readInputs`) read as on `S`.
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
  and, where it implements, the read lacks no input. Then each finish condition holds on `Z`, or is the stall
  `MergeMissingAttestationHead`: a task that neither implements nor merges passes the attestation-head fence
  (`AttestHeadScope.fence_scope`). So the settle's next pass would make it done.
* waiting at a step that does not merge: its work does not stand (`WorkNotStanding`), it waits for an input that has
  not passed, its review's approval is not at its pull request's head (`ApprovalNotAtHead`), or the settle's next pass
  would rejoin it or move it on, or, where a rejoin would ask the same join again (`settlePass` in Step.lean),
  queue its read or tell its stall: its read is then due on `S`, or `S` tells that stall (`settle_back`; the rounds
  make no task of `S` done, `finished_close`).
* waiting at the merge's gate: another open task is a gate edge; else, on main its gate is open; off main, its read is
  due, or the last pass returns or rejoins it, or it stalls at its gate (`GateStalled`: the last pass leaves it and
  tells the stall), or its gate is open on `Z`, which the settle's next pass would read (`fix_rule`).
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
(`unverified`). Where none verifies, the last pass rejoins a task of its rejoin case (`rejoinsUnread`) unless the task
stalls at its merge's gate: it runs, its pass has not moved, and its last join carried the gate snapshot its gate reads
now (`gateSnapshotSame`); such a task it leaves as it was and tells the stall. The inner premise of `attesting`'s second
part is `LackingRules.stallsAtGate A x = false` where no task of `A` verifies, unfolded. -/
structure CloseRel (A S : State) : Prop where
  length : S.tasks.length = A.tasks.length
  moved : ∀ j, CloseLeaves (A.tasks.getD j default) (S.tasks.getD j default)
  attesting : ∀ j, Attesting (S.tasks.getD j default) → (S.tasks.getD j default).wait ≠ WaitVerifying →
    returnsLacking A (A.tasks.getD j default) = false ∧
    (rejoinsUnread A (A.tasks.getD j default) = true →
      (aTaskVerifies A.tasks = false →
        (((A.tasks.getD j default).state == TaskRunning && !passMoved A (A.tasks.getD j default)) &&
          gateSnapshotSame A (A.tasks.getD j default)) = false) →
      (stepAt (A.tasks.getD j default) (firstAttesting (A.tasks.getD j default))).2 = false)
  unverified : aTaskVerifies A.tasks = false → ∀ j, CloseMoved (A.tasks.getD j default) (S.tasks.getD j default) ∧
    (S.tasks.getD j default).wait ≠ WaitVerifying
  evidence : S.evidence = A.evidence
  attests : S.attests = A.attests
  lingers : S.lingers = A.lingers
  outOfWorkflow : S.outOfWorkflow = A.outOfWorkflow
  runs : ∀ id p, (latestRunAt A.runs id p).2 = true → (latestRunAt S.runs id p).2 = true
  generation : S.generation = A.generation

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
  simp only [attestedInputs_eq] at h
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
and the release), the evidence, the plan's attests, the tree's lingers, whether the issue is out of the workflow and the
generation kept, the rows of each attesting task of `S` kept, and each run `Z` holds at a task's place held by `S`.
Where no task of `Z` verifies, no task is held and none waits for a verifying (`unverified`). The generation is what
`gateSnapshotSame` reads beside the inputs a read compares, and the run what the settle's queued read names. -/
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
  generation : S.generation = Z.s.generation
  runs : ∀ id p, (latestRunAt Z.s.runs id p).2 = true → (latestRunAt S.runs id p).2 = true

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

/-- Each task of `Z` has a line shorter than `2 ^ 62` steps (`Inv`'s bound on `S`): the close keeps each task's
line. -/
theorem FixRel.lineBound {Z : Stepping} {S : State} (hI : Inv S) (h : FixRel Z S) :
    ∀ u ∈ Z.s.tasks, u.line.length < 2 ^ 62 := by
  intro u hu
  obtain ⟨j, hj, hju⟩ := List.getElem_of_mem hu
  have hZj : Z.s.tasks.getD j default = u := by simp [List.getD_eq_getElem?_getD, hj, hju]
  have hvj := (h.moved j).view
  rw [hZj] at hvj
  have hSj : S.tasks.getD j default ∈ S.tasks := Rows.getD_mem (by rw [h.length]; exact hj)
  rw [← hvj.2.1]
  exact hI.1.1.2.2 _ hSj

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

/-- The work inputs of `t`, where each id it joins names a task of `b` that passed and does not merge, read alike on
`a`: such a task is `a`'s but perhaps its wait, which `workInputs` does not read (`FoundAlike`). -/
theorem workInputs_back {a b : List Task} (hl : b.length = a.length)
    (hm : ∀ j, CloseLeaves (a.getD j default) (b.getD j default)) (hN : (b.map (·.id)).Nodup) {t : Task}
    (hIn : ∀ id ∈ t.needs ++ implementationInputs b t, ∃ u ∈ b, u.id = id ∧ stepsPassed u = true ∧ merges u = false) :
    workInputs a t = workInputs b t :=
  workInputs_congr (implementationInputs_agree ⟨hl, fun j => (hm j).view⟩ t).symm fun id hid => by
    obtain ⟨u, hu, rfl, hp, hmu⟩ := hIn id hid
    exact taskOf_back_alike hl hm hN hu hp hmu

/-- A task's join inputs are equal where its work inputs are equal. -/
theorem joinInputs_back {a b : List Task} (hl : b.length = a.length)
    (hm : ∀ j, CloseLeaves (a.getD j default) (b.getD j default)) (hN : (b.map (·.id)).Nodup) {t : Task}
    (hIn : ∀ id ∈ t.needs ++ implementationInputs b t, ∃ u ∈ b, u.id = id ∧ stepsPassed u = true ∧ merges u = false) :
    joinInputs a t = joinInputs b t :=
  joinInputs_of_workInputs (workInputs_back hl hm hN hIn)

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
  simp only [attestedInputs_eq]
  rw [stepAt_view h, implements_of_view h, lastImplementation_view h, h.1, implementationInputs_view _ h]

theorem attesterInputs_view (s : State) {x y : Task} (h : SameView x y) :
    attesterInputs s y = attesterInputs s x := by
  unfold attesterInputs
  rw [implements_of_view h, h.1, implementationInputs_view _ h]

theorem attestedInputs_agree {a b : State} (h : ViewsAgree a.tasks b.tasks) (ha : b.attests = a.attests) (t : Task)
    (p : Int64) : attestedInputs b t p = attestedInputs a t p := by
  simp only [attestedInputs_eq]; rw [ha, implementationInputs_agree h t]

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
    have hfa := taskOf_back_alike hV.1 hF.moved hN hu hs (input_not_merges hI hv' hu (List.mem_append_right _ hii))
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

/-- Ready work inputs of a task of `S` read alike on `Z`: each id they join names a task that passed, which does not
merge, so the close did not move it. -/
theorem FixRel.workInputs_eq {Z : Stepping} {S : State} (hI : Inv S) (hF : FixRel Z S) {v : Task} (hv : v ∈ S.tasks)
    (hready : (workInputs S.tasks v).2 = true) : workInputs Z.s.tasks v = workInputs S.tasks v := by
  have hN := nodup_of_inv hI
  refine workInputs_back hF.views.1 hF.moved hN fun id hid => ?_
  have hfound : ∃ u ∈ S.tasks, u.id = id := by
    rcases List.mem_append.mp hid with h | h
    · exact hI.1.2.2.2.2.2.2.2.2.2 v hv id h
    · obtain ⟨u, hu, hid', -⟩ := implInput_task hI h; exact ⟨u, hu, hid'⟩
  obtain ⟨u, hu, rfl⟩ := hfound
  have := workInputs_passed S.tasks v hready u.id hid
  rw [taskOf_mem hN hu] at this
  exact ⟨u, hu, rfl, this, input_not_merges hI hv hu hid⟩

/-- A ready join of a task of `S` reads alike on `Z`: its work inputs do (`FixRel.workInputs_eq`), and it adds to them
the task's own gate snapshot. -/
theorem FixRel.joinInputs_eq {Z : Stepping} {S : State} (hI : Inv S) (hF : FixRel Z S) {v : Task} (hv : v ∈ S.tasks)
    (hready : (joinInputs S.tasks v).2 = true) : joinInputs Z.s.tasks v = joinInputs S.tasks v :=
  joinInputs_of_workInputs (hF.workInputs_eq hI hv ((joinInputs_snd S.tasks v).symm.trans hready))

/-- The inputs a read of a task's head compares (`readInputs`), where its join is ready on `S`, read alike on `Z`: its
work inputs do, and the heads its inputs were attested at read the views and the evidence alone. -/
theorem FixRel.readInputs_eq {Z : Stepping} {S : State} (hI : Inv S) (hF : FixRel Z S) {v : Task} (hv : v ∈ S.tasks)
    (hready : (joinInputs S.tasks v).2 = true) : readInputs Z.s v = readInputs S v :=
  readInputs_congr (hF.workInputs_eq hI hv ((joinInputs_snd S.tasks v).symm.trans hready))
    (neededAttestationHeads_agree hF.views hF.evidence v).symm

/-- Whether the read of a task's head stands (`readStands`), where its join is ready on `S`, reads alike on `Z`. -/
theorem FixRel.readStands_eq {Z : Stepping} {S : State} (hI : Inv S) (hF : FixRel Z S) {v : Task} (hv : v ∈ S.tasks)
    (hready : (joinInputs S.tasks v).2 = true) : readStands Z.s v = readStands S v :=
  readStands_congr (hF.readInputs_eq hI hv hready)

/-- Whether the snapshot a task's last join carried is the one its gate reads now (`gateSnapshotSame`), where its join
is ready on `S`, reads alike on `Z`: it reads the generation and `readInputs` alone. -/
theorem FixRel.gateSnapshotSame_eq {Z : Stepping} {S : State} (hI : Inv S) (hF : FixRel Z S) {v : Task}
    (hv : v ∈ S.tasks) (hready : (joinInputs S.tasks v).2 = true) : gateSnapshotSame Z.s v = gateSnapshotSame S v :=
  gateSnapshotSame_congr hF.generation.symm (hF.readInputs_eq hI hv hready)

/-- Whether the needs of a task are done (`inputsDone`), where its join is ready on `S`, reads alike on `Z`: each need
passed, does not merge, and so the close did not move it but perhaps held it, writing its wait, which `inputsDone` does
not read (`FoundAlike`). -/
theorem FixRel.inputsDone_eq {Z : Stepping} {S : State} (hI : Inv S) (hF : FixRel Z S) {v : Task} (hv : v ∈ S.tasks)
    (hready : (joinInputs S.tasks v).2 = true) : inputsDone Z.s.tasks v = inputsDone S.tasks v := by
  have hN := nodup_of_inv hI
  have hW : (workInputs S.tasks v).2 = true := (joinInputs_snd S.tasks v).symm.trans hready
  refine inputsDone_congr fun id hid => ?_
  obtain ⟨u, hu, rfl⟩ := hI.1.2.2.2.2.2.2.2.2.2 v hv id hid
  have hp := workInputs_passed S.tasks v hW u.id (List.mem_append_left _ hid)
  rw [taskOf_mem hN hu] at hp
  exact taskOf_back_alike hF.views.1 hF.moved hN hu hp (input_not_merges hI hv hu (List.mem_append_left _ hid))

/-- A current join reads ready work inputs. -/
theorem workInputs_ready_of_joinedCurrent {ts : List Task} {t : Task} (h : joinedCurrent ts t = true) :
    (workInputs ts t).2 = true := by
  unfold joinedCurrent at h
  generalize workInputs ts t = p at h ⊢
  obtain ⟨ins, r⟩ := p
  cases r
  · simp at h
  · rfl

/-! ## The attestation of a task of `S`, on `Z`

`taskAttested` (`growAttested`) reads of each attester its line, the inputs it attests and whether it covers them. The
close keeps each task's view and moves no attester that does not cover on `Z` to one that covers on `S`
(`covered_back`), so an attestation `S` holds `Z` holds too (`taskAttested_back`). -/

/-- Two lists of attesters `growAttested` reads alike, index by index, but where one of the first covers its inputs on
`a`, the one of the second covers on `b` too. -/
def CoverLe (a b : State) : List Task → List Task → Prop
  | [], [] => True
  | x :: xs, y :: ys =>
    (x.line = y.line ∧ attesterInputs a x = attesterInputs b y ∧
      (attesterCovered a x = true → attesterCovered b y = true)) ∧ CoverLe a b xs ys
  | _, _ => False

theorem coverLe_index {a b : State} : ∀ (xs ys : List Task), xs.length = ys.length →
    (∀ j < xs.length, (xs.getD j default).line = (ys.getD j default).line ∧
      attesterInputs a (xs.getD j default) = attesterInputs b (ys.getD j default) ∧
      (attesterCovered a (xs.getD j default) = true → attesterCovered b (ys.getD j default) = true)) →
    CoverLe a b xs ys
  | [], [], _, _ => trivial
  | x :: xs, y :: ys, hl, h =>
    ⟨by simpa using h 0 (by simp),
      coverLe_index xs ys (by simpa using hl) fun j hj => by
        simpa using h (j + 1) (by simp only [List.length_cons]; omega)⟩
  | [], _ :: _, hl, _ => by simp at hl
  | _ :: _, [], hl, _ => by simp at hl

/-- One attester's step of `attestedPass`: on `b` it does what it does on `a`, unless on `a` it stops the pass. -/
theorem passBody_le {a b : State} {x y : Task} (hl : x.line = y.line) (hi : attesterInputs a x = attesterInputs b y)
    (hc : attesterCovered a x = true → attesterCovered b y = true)
    (st : Option (Option (List String × Bool)) × List String × Bool) :
    passBody a x st = ForInStep.done (some none, st.2.1, st.2.2) ∨ passBody b y st = passBody a x st := by
  unfold passBody
  rw [← hl, ← hi]
  cases hca : attesterCovered a x
  · by_cases h1 : (!x.line.any fun step => step.attests) = true
    · right
      rw [if_pos h1, if_pos h1]
    · by_cases h2 : (!(attesterInputs a x).any fun id => st.snd.fst.contains id) = true
      · right
        rw [if_neg h1, if_neg h1, if_pos h2, if_pos h2]
      · left
        rw [if_neg h1, if_neg h2, if_pos (show (!false) = true from rfl)] <;> rfl
  · right
    rw [hc hca]

/-- `attestedPass`'s loop over the attesters: on `b` it leaves what it leaves on `a`, where no attester stops it on
`a`. -/
theorem passLoop_le {a b : State} : ∀ (xs ys : List Task), CoverLe a b xs ys →
    ∀ (st : Option (Option (List String × Bool)) × List String × Bool),
      (Id.run (forIn xs st (passBody a))).1 ≠ some none →
      Id.run (forIn ys st (passBody b)) = Id.run (forIn xs st (passBody a))
  | [], [], _, _, _ => rfl
  | x :: xs, y :: ys, h, st, hres => by
    obtain ⟨⟨hl, hi, hc⟩, h⟩ := h
    rcases passBody_le hl hi hc st with hd | he
    · rw [List.forIn_cons, hd] at hres
      exact (hres rfl).elim
    · rw [List.forIn_cons, List.forIn_cons, he]
      cases hr : passBody a x st with
      | done r => rfl
      | yield r =>
        rw [List.forIn_cons, hr] at hres
        exact passLoop_le xs ys h r hres
  | [], _ :: _, h, _, _ => (show False from h).elim
  | _ :: _, [], h, _, _ => (show False from h).elim

theorem attestedPass_le {a b : State} (h : CoverLe a b a.tasks b.tasks) (r : List String) {x : List String × Bool}
    (hx : attestedPass a r = some x) : attestedPass b r = some x := by
  rw [attestedPass_eq] at hx ⊢
  by_cases hs : (Id.run (forIn a.tasks ((none : Option (Option (List String × Bool))), r, false)
      (passBody a))).1 = some none
  · rw [hs] at hx
    exact absurd hx (by simp)
  · rw [passLoop_le a.tasks b.tasks h _ hs]
    exact hx

theorem growAttested_le {a b : State} (h : CoverLe a b a.tasks b.tasks) :
    ∀ (fuel : Nat) (r : List String), growAttested a fuel r = true → growAttested b fuel r = true
  | 0, _, _ => rfl
  | fuel + 1, r, hg => by
    unfold growAttested at hg ⊢
    cases hp : attestedPass a r with
    | none => rw [hp] at hg; exact absurd hg (by simp)
    | some p =>
      rw [hp] at hg
      rw [attestedPass_le h r hp]
      obtain ⟨r', g⟩ := p
      cases g
      · simp
      · simpa using growAttested_le h fuel r' (by simpa using hg)

/-- An attester of `S` that covers is `Z`'s of the same view, at its index, that covers too. -/
theorem coverLe_close {Z : Stepping} {S : State} (hI : Inv S) (hF : FixRel Z S) : CoverLe S Z.s S.tasks Z.s.tasks :=
  coverLe_index S.tasks Z.s.tasks hF.length fun j hj => by
    have hvv : SameView (Z.s.tasks.getD j default) (S.tasks.getD j default) := (hF.moved j).view
    refine ⟨hvv.2.1, by rw [attesterInputs_view _ hvv, attesterInputs_agree hF.views], fun hc => ?_⟩
    cases hcz : attesterCovered Z.s (Z.s.tasks.getD j default)
    · rw [covered_back hI hF hj hcz] at hc
      exact absurd hc (by decide)
    · rfl

/-- **An attestation `S` holds, `Z` holds** (`taskAttested`). -/
theorem taskAttested_back {Z : Stepping} {S : State} (hI : Inv S) (hF : FixRel Z S) {id : String}
    (h : taskAttested S id = true) : taskAttested Z.s id = true := by
  unfold taskAttested at h ⊢
  rw [← hF.length]
  exact growAttested_le (coverLe_close hI hF) _ _ h

/-- Whether a task's attestation is complete (`AttestationComplete`) does not read its wait: the readers read its
needs, line, heads, joined and compared inputs, and of the other tasks what `FoundAlike` names. -/
theorem attestationComplete_wait (s : State) (x : Task) (w : String) :
    SettleAttest.AttestationComplete s { x with wait := w } ↔ SettleAttest.AttestationComplete s x :=
  Iff.rfl

/-- **A task of `S` whose attestation is complete on `S` is complete on `Z`**, where `Z` holds it at its index but
perhaps its wait (the last pass's hold for a verifying writes the wait alone): its needs and its join read alike, its
attestation and its own coverage hold on `Z` (`taskAttested_back`, `covered_back`), and the heads its join holds and the
read of its own head read alike. -/
theorem complete_back {Z : Stepping} {S : State} (hI : Inv S) (hF : FixRel Z S) {T : Task} (hT : T ∈ S.tasks)
    {j : Nat} (hj : j < S.tasks.length) (hSj : S.tasks.getD j default = T)
    (hZj : Z.s.tasks.getD j default = T ∨ T = { Z.s.tasks.getD j default with wait := WaitVerifying })
    (hc : SettleAttest.AttestationComplete S T) : SettleAttest.AttestationComplete Z.s T := by
  obtain ⟨hD, hJ, hA, hC, hH, hP⟩ := hc
  have hW : (workInputs S.tasks T).2 = true := workInputs_ready_of_joinedCurrent hJ
  have hready : (joinInputs S.tasks T).2 = true := (joinInputs_snd S.tasks T).trans hW
  refine ⟨?_, ?_, taskAttested_back hI hF hA, ?_, ?_, ?_⟩
  · rw [hF.inputsDone_eq hI hT hready]; exact hD
  · rw [joinedCurrent_congr (hF.workInputs_eq hI hT hW)]; exact hJ
  · cases hcz : attesterCovered Z.s T
    · have hcz' : attesterCovered Z.s (Z.s.tasks.getD j default) = false := by
        have e : attesterCovered Z.s T = attesterCovered Z.s (Z.s.tasks.getD j default) := by
          rcases hZj with h | h
          · rw [h]
          · rw [h]; rfl
        rw [← e]; exact hcz
      have h := covered_back hI hF hj hcz'
      rw [hSj, hC] at h
      exact absurd h (by decide)
    · rfl
  · rw [← containsAttestationHeads_agree hF.views hF.evidence T]; exact hH
  · unfold passedHeadCurrent at hP ⊢
    rw [hF.readStands_eq hI hT hready]; exact hP

/-- **The close leaves no passed task whose attestation is complete**: `Z` holds it at its index but perhaps its wait
(the close moves no task to passed, and the last pass's hold writes the wait alone), complete there too
(`complete_back`, `attestationComplete_wait`), and one more pass of the settle would make it done (`fix_rule`), which
`FixRel.fix` refutes. -/
theorem no_complete_close {Z : Stepping} {S : State} (hI : Inv S) (hF : FixRel Z S) {T : Task} (hT : T ∈ S.tasks)
    (hp : T.state = TaskPassed) (hc : SettleAttest.AttestationComplete S T) : False := by
  have hN := nodup_of_inv hI
  obtain ⟨j, hj, hjt⟩ := List.getElem_of_mem hT
  have hSj : S.tasks.getD j default = T := by simp [List.getD_eq_getElem?_getD, hj, hjt]
  have hjZ : j < Z.s.tasks.length := by rw [← hF.length]; exact hj
  -- `Z` holds `T` at `j`, or `T` but its wait: the close moves no task to passed, and the last pass's hold writes the wait
  -- alone
  have hZT : Z.s.tasks.getD j default = T ∨ T = { Z.s.tasks.getD j default with wait := WaitVerifying } := by
    have hm := hF.moved j
    rw [hSj] at hm
    rcases hm with hm | ⟨-, he⟩
    · exact Or.inl (closeMoved_attesting hm (Or.inl hp)).symm
    · exact Or.inr he
  have hZN : (Z.s.tasks.map (·.id)).Nodup := by rw [← hF.views.ids]; exact hN
  have hZa : Z.s.attests = true := hF.attests ▸ attests_of_attesting hI hT (Or.inl hp)
  have hZl : Z.s.lingers = false := hF.lingers ▸ hI.2.1.1
  have r1 := (fix_rule Z hZN hZa hZl hF.fix (hF.oneMerge hI) (hF.lineBound hI) j hjZ).1
  have hcZ := complete_back hI hF hT hj hSj hZT hc
  rcases hZT with h | h
  · rw [h] at r1
    exact r1 hp hcZ
  · have hpZ : (Z.s.tasks.getD j default).state = TaskPassed := by
      have e : T.state = (Z.s.tasks.getD j default).state := by rw [h]
      rw [← e]; exact hp
    rw [h] at hcZ
    exact r1 hpZ ((attestationComplete_wait Z.s _ WaitVerifying).mp hcZ)

/-- **The rounds make no task of the close's result done** (`finishedTasks`): no passed task of it is complete
(`no_complete_close`), so the first round leaves every task, and the rounds stop there. -/
theorem finished_close {Z : Stepping} {S : State} (hI : Inv S) (hF : FixRel Z S) :
    SettleAttest.finishedTasks S = S.tasks := by
  have hfin : ∀ T ∈ S.tasks, SettleAttest.finished S T = T := fun T hT => by
    unfold SettleAttest.finished
    rw [if_neg]
    rintro ⟨hp, hc⟩
    exact no_complete_close hI hF hT hp hc
  have hround : SettleAttest.roundOf S S.tasks = S.tasks := by
    show S.tasks.map (SettleAttest.finished S) = S.tasks
    calc S.tasks.map (SettleAttest.finished S) = S.tasks.map id := List.map_congr_left hfin
      _ = S.tasks := List.map_id _
  show SettleAttest.roundsOf S (S.tasks.length + 1) S.tasks = S.tasks
  rw [SettleAttest.roundsOf, hround, if_pos rfl]

/-- A waiting task that implements nothing, whose work failed, requested changes, is unreported or whose join is no
longer current, and that the settle does not rejoin (`RejoinsWaiting`), has its read queued (`QueuesRead`) or its stall
told (`TellsUnreadStalled`, `TellsWorkStalled`): its work is reported and not rejected, its join is no longer current,
the snapshot its last join carried is the one its gate reads now, and either its read does not stand and can be asked,
or its join is blocked and its pass has not moved (`settlePass` in Step.lean). -/
theorem queues_or_tells {s : State} {t : Task} (hi : implements t = false) (hw : SettleAttest.WaitsSettled s t)
    (hr : SettleAttest.WorkRejected s t ∨ SettleAttest.WorkUnreported s t ∨ joinedCurrent s.tasks t = false)
    (hn : ¬ SettleAttest.RejoinsWaiting s t) :
    SettleAttest.QueuesRead s t ∨ SettleAttest.TellsUnreadStalled s t ∨ SettleAttest.TellsWorkStalled s t := by
  have hrj : ¬ SettleAttest.WorkRejected s t := fun h => hn ⟨hi, hw, Or.inl h⟩
  have hun : ¬ SettleAttest.WorkUnreported s t := fun h => hn ⟨hi, hw, Or.inr (Or.inl h)⟩
  have hst : joinedCurrent s.tasks t = false := by
    rcases hr with h | h | h
    · exact absurd h hrj
    · exact absurd h hun
    · exact h
  cases hg : gateSnapshotSame s t
  · exact absurd ⟨hi, hw, Or.inr (Or.inr ⟨hst, Or.inl hg⟩)⟩ hn
  · cases hrs : readStands s t
    · cases hd : inputsDone (SettleAttest.finishedTasks s) t
      · cases hb : t.joinBlocked
        · exact absurd ⟨hi, hw, Or.inr (Or.inr ⟨hst, Or.inr ⟨Or.inl hb, Or.inr (Or.inl hd)⟩⟩)⟩ hn
        · exact Or.inr (Or.inl ⟨hi, hw, hrj, hun, hst, hg, hrs, Or.inl hd, hb⟩)
      · cases hrun : (latestRunAt s.runs t.id t.«at»).2
        · cases hb : t.joinBlocked
          · exact absurd ⟨hi, hw, Or.inr (Or.inr ⟨hst, Or.inr ⟨Or.inl hb, Or.inr (Or.inr hrun)⟩⟩)⟩ hn
          · exact Or.inr (Or.inl ⟨hi, hw, hrj, hun, hst, hg, hrs, Or.inr hrun, hb⟩)
        · exact Or.inl ⟨hi, hw, hrj, hun, hst, hg, hrs, hd, hrun⟩
    · cases hb : t.joinBlocked
      · exact absurd ⟨hi, hw, Or.inr (Or.inr ⟨hst, Or.inr ⟨Or.inl hb, Or.inl hrs⟩⟩)⟩ hn
      · cases hm : passMoved s t
        · exact Or.inr (Or.inr ⟨hi, hw, hrj, hun, hst, hg, hrs, hb, hm⟩)
        · exact absurd ⟨hi, hw, Or.inr (Or.inr ⟨hst, Or.inr ⟨Or.inr hm, Or.inl hrs⟩⟩)⟩ hn

/-- **The settle's outcome on `Z`, read on `S`**, for an attesting task of `S` whose join is ready on `S` and that the
settle neither rejoins nor moves on (`settlePass` in Step.lean): a read it queues is due on `S` (the needs read
alike, done on the tasks the rounds leave, `fix_finished`, and the run stands on `S`); a stall it tells is the stall
`S` tells, or the read became due on `S` (a run of the task stands there, and its needs are done on the tasks the
rounds leave, which are `S`'s, `finished_close`). -/
theorem settle_back {Z : Stepping} {S : State} (hI : Inv S) (hF : FixRel Z S) {x : Task} (hx : x ∈ S.tasks)
    (ha : Attesting x) (hready : (joinInputs S.tasks x).2 = true)
    (h : SettleAttest.QueuesRead Z.s x ∨ SettleAttest.TellsUnreadStalled Z.s x ∨ SettleAttest.TellsWorkStalled Z.s x) :
    ReadDue S x ∨ SettleAttest.TellsUnreadStalled S x ∨ SettleAttest.TellsWorkStalled S x := by
  have hN := nodup_of_inv hI
  have hZN : (Z.s.tasks.map (·.id)).Nodup := by rw [← hF.views.ids]; exact hN
  have hZa : Z.s.attests = true := hF.attests ▸ attests_of_attesting hI hx ha
  have hZl : Z.s.lingers = false := hF.lingers ▸ hI.2.1.1
  have hdZ : inputsDone (SettleAttest.finishedTasks Z.s) x = inputsDone S.tasks x := by
    rw [fix_finished Z hZN hZa hZl hF.fix]
    exact hF.inputsDone_eq hI hx hready
  have hdS : inputsDone (SettleAttest.finishedTasks S) x = inputsDone S.tasks x := by
    rw [finished_close hI hF]
  have hrow : Workflow.stepRow Z.s x = Workflow.stepRow S x := hF.stepRow hx ha
  have hjc : joinedCurrent Z.s.tasks x = joinedCurrent S.tasks x :=
    joinedCurrent_congr (hF.workInputs_eq hI hx ((joinInputs_snd S.tasks x).symm.trans hready))
  have hrs : readStands Z.s x = readStands S x := hF.readStands_eq hI hx hready
  have hpm : passMoved Z.s x = passMoved S x := by
    unfold passMoved
    rw [hrs]
  have hgs : gateSnapshotSame Z.s x = gateSnapshotSame S x := hF.gateSnapshotSame_eq hI hx hready
  have hws : SettleAttest.WaitsSettled Z.s x → SettleAttest.WaitsSettled S x := by
    rintro ⟨h1, h2, -, h4, h5⟩
    refine ⟨h1, h2, hready, h4, ?_⟩
    unfold SettleAttest.WorkStandsDoc at h5 ⊢
    rw [← hrow]
    exact h5
  have hrej : ¬ SettleAttest.WorkRejected Z.s x → ¬ SettleAttest.WorkRejected S x := fun h h' => h (by
    unfold SettleAttest.WorkRejected at h' ⊢
    rw [hrow]
    exact h')
  have hunr : ¬ SettleAttest.WorkUnreported Z.s x → ¬ SettleAttest.WorkUnreported S x := fun h h' => h (by
    unfold SettleAttest.WorkUnreported at h' ⊢
    rw [hrow]
    exact h')
  have hjcS : joinedCurrent Z.s.tasks x = false → joinedCurrent S.tasks x = false := fun h => by rw [← hjc]; exact h
  have hgsS : gateSnapshotSame Z.s x = true → gateSnapshotSame S x = true := fun h => by rw [← hgs]; exact h
  have hrsS : ∀ b, readStands Z.s x = b → readStands S x = b := fun b h => by rw [← hrs]; exact h
  rcases h with ⟨h1, h2, h3, h4, h5, h6, h7, h8, h9⟩ | ⟨h1, h2, h3, h4, h5, h6, h7, -, h9⟩ |
      ⟨h1, h2, h3, h4, h5, h6, h7, h8, h9⟩
  · -- the read the settle queues is due on `S`
    exact Or.inl ⟨by rw [← hdZ]; exact h8, hrsS _ h7, hF.runs _ _ h9⟩
  · -- the stall of a read the settle cannot ask is told on `S`, unless the read is due there
    cases hrun : (latestRunAt S.runs x.id x.«at»).2
    · exact Or.inr (Or.inl ⟨h1, hws h2, hrej h3, hunr h4, hjcS h5, hgsS h6, hrsS _ h7, Or.inr hrun, h9⟩)
    · cases hd : inputsDone (SettleAttest.finishedTasks S) x
      · exact Or.inr (Or.inl ⟨h1, hws h2, hrej h3, hunr h4, hjcS h5, hgsS h6, hrsS _ h7, Or.inl hd, h9⟩)
      · exact Or.inl ⟨by rw [← hdS]; exact hd, hrsS _ h7, hrun⟩
  · exact Or.inr (Or.inr ⟨h1, hws h2, hrej h3, hunr h4, hjcS h5, hgsS h6, hrsS _ h7, h8, hpm ▸ h9⟩)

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
an input of another task that has not passed, or its read is due, or its stall the settle tells.** Else an input that
passed at a recorded head fails the check on the attester's own evidence: a stale row, or a verdict other than a pass
at the input's current head, since every pass records a read head (`stale_or_failAtHead`). Of an attester that
implements, that is the gap `OwnAttestationStale` or `FailedAtHead`. Of one that implements nothing and is not on main,
it is the SHARED stall `StaleOwnEvidence`: the settle has no rerun for it. One on main has not passed, so it waits
at a step; its work stands (else `WorkNotStanding`), so the settle's next pass would move it on (`fix_rule`), unless its
merge's gate is read and shut (on main that gate waits only for another task not done, the SHARED stall
`MainGateWaits`), or the settle queues its read or tells its stall in place of a rejoin
(`settlePass` in Step.lean): then its read is due, or the stall is told, on `S` too (`settle_back`). Before the queued read
the conclusion was the input alone, and that last case was a rejoin `fix_rule` ruled out. -/
theorem uncovered_input {Z : Stepping} {S : State} (hI : Inv S) (hP : PassReadHead S) (hX : Excluded S)
    (hF : FixRel Z S) {v : Task} (hv : OpenAttesting S v) (hcov : attesterCovered S v = false)
    (hready : (joinInputs S.tasks v).2 = true) :
    (∃ w ∈ S.tasks, w.id ∈ attesterInputs S v ∧ w.id ≠ v.id ∧ stepsPassed w = false) ∨
      ReadDue S v ∨ SettleAttest.TellsUnreadStalled S v ∨ SettleAttest.TellsWorkStalled S v := by
  have hN := nodup_of_inv hI
  by_cases hset : ReadDue S v ∨ SettleAttest.TellsUnreadStalled S v ∨ SettleAttest.TellsWorkStalled S v
  · exact Or.inr hset
  refine Or.inl (Classical.byContradiction fun hno => ?_)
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
      have hrule := fix_rule Z hZN hZa hZl hF.fix (hF.oneMerge hI) (hF.lineBound hI) j hjZ
      rw [hZj] at hrule
      have hns : ¬ WorkUnstood S v := fun h => hX.workNotStanding ⟨v, hv.1, hv.2.1, hrun, hwt, hready, h⟩
      have hws : SettleAttest.WaitsSettled Z.s v :=
        ⟨hrun, hwt, hreadyZ, stepAt_of_waiting hI hv.1 hrun hwt, workStands_of (hF.stepRow hv.1 hv.2.2) hns⟩
      have hfaV : (stepAt v (firstAttesting v)).2 = true :=
        firstAttesting_ok v (line_pos_of_attesting hI hv.1 hv.2.2) (hI.1.1.2.2 v hv.1)
      -- the waiting rejoin takes an attester on main too (`Step.lean:500`): at the fixpoint it does not stand here, nor
      -- is it held for a verifying, since it waits for its attestation; the read the settle queues in its place, or the
      -- stall it tells, holds on `S` too
      have hnr : ¬ SettleAttest.RejoinsWaiting Z.s v := fun h => by
        rcases hrule.2.1 (SettleAttest.Rejoins.waiting h) with h' | h'
        · exact Bool.false_ne_true (h'.symm.trans hfaV)
        · exact verifyingHeld_ne (holdable_of_attesting hv.2.2) hwv h'.2
      have hmv : SettleAttest.MovesOn Z.s v :=
        ⟨hws, fun h => hset (settle_back hI hF hv.1 hv.2.2 hready (queues_or_tells h.1 hws h.2 hnr)),
          fun _ h => by rw [hon] at h; exact absurd h (by decide)⟩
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

/-- Ready work inputs give the inputs a read compares (`readInputs`), ready. -/
theorem readInputs_ready {s : State} {t : Task} (h : (workInputs s.tasks t).2 = true) :
    (readInputs s t).2 = true := by
  unfold readInputs
  generalize workInputs s.tasks t = p at h ⊢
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
where each wait for a verifying has a task that verifies (`VerifyingStands`, what the close leaves). A task the settle
sends back but does not rejoin, where a rejoin would ask the same join again, has its read queued or its stall told:
its read is due on `S`, or `S` reads that stall (`settle_back`); where no task of `S` verifies the stall's notice is
owed, and where one does the settle's hold for it is pending (`pendingHold`). -/
theorem attestSettled_of_rel {Z : Stepping} {A S : State} (hI : Inv S) (hP : PassReadHead S) (hX : Excluded S)
    (hR : CloseRel A S) (hF : FixRel Z S) (hVS : VerifyingStands S) : AttestSettled S := by
  have hN := nodup_of_inv hI
  have hl : S.lingers = false := hI.2.1.1
  have hNK : ∀ t ∈ S.tasks, ∀ n ∈ t.needs, ∃ u ∈ S.tasks, u.id = n := hI.1.2.2.2.2.2.2.2.2.2
  have hV := hR.views
  have hVZ := hF.views
  have hZN : (Z.s.tasks.map (·.id)).Nodup := by rw [← hVZ.ids]; exact hN
  have hZl : Z.s.lingers = false := hF.lingers ▸ hl
  -- what one more pass of the settle leaves of an attesting task that waits for no verifying
  have rule : ∀ t ∈ S.tasks, Attesting t → t.wait ≠ WaitVerifying →
      (t.state = TaskPassed → ¬ SettleAttest.AttestationComplete Z.s t) ∧
      ¬ SettleAttest.RejoinsIdle Z.s t ∧ ¬ SettleAttest.RejoinsWaiting Z.s t ∧
      (SettleAttest.MovesOn Z.s t → SettleAttest.GateRead t ∧ ¬ SettleAttest.GateOpen Z.s t) := by
    intro t ht ha hw
    obtain ⟨j, hj, -, hZj⟩ := hF.attesting ht ha hw
    have hZa : Z.s.attests = true := hF.attests ▸ attests_of_attesting hI ht ha
    obtain ⟨r1, r2, r3⟩ := fix_rule Z hZN hZa hZl hF.fix (hF.oneMerge hI) (hF.lineBound hI) j hj
    rw [hZj] at r1 r2 r3
    have hfa := firstAttesting_ok t (line_pos_of_attesting hI ht ha) (hI.1.1.2.2 t ht)
    have hne := verifyingHeld_ne (holdable_of_attesting ha) hw
    have noR : ¬ SettleAttest.Rejoins Z.s t := fun h => by
      rcases r2 h with h' | h'
      · rw [hfa] at h'; exact absurd h' (by decide)
      · exact hne h'.2
    exact ⟨r1, fun h => noR (SettleAttest.Rejoins.idle h), fun h => noR (SettleAttest.Rejoins.waiting h), r3⟩
  intro t ht hF0 ha
  -- a task that waits for a verifying is held by it: a task verifies
  by_cases hwV : t.wait = WaitVerifying
  · exact Or.inr (Or.inl ⟨hwV, hVS t ht hwV⟩)
  refine Classical.byContradiction fun hno => ?_
  have noRead : ¬ ReadDue S t := fun h => hno (Or.inl (Or.inl h))
  have noGate : ¬ GateStalled S t := fun h => hno (Or.inl (Or.inr (Or.inl h)))
  -- a stall the settle tells is a move of `t`: its notice where no task of `S` verifies, else the settle's pending hold
  -- for that verifying (`pendingHold`)
  have noTellU : ¬ SettleAttest.TellsUnreadStalled S t := fun h => by
    cases hv : aTaskVerifies S.tasks
    · exact hno (Or.inl (Or.inr (Or.inr (Or.inl ⟨h, hv⟩))))
    · exact hno (Or.inr (Or.inr (Or.inl ⟨Or.inl h, hv⟩)))
  have noTellW : ¬ SettleAttest.TellsWorkStalled S t := fun h => by
    cases hv : aTaskVerifies S.tasks
    · exact hno (Or.inl (Or.inr (Or.inr (Or.inr ⟨h, hv⟩))))
    · exact hno (Or.inr (Or.inr (Or.inl ⟨Or.inr h, hv⟩)))
  -- the settle's read or tell in place of a rejoin is a move of `t` on `S` (`settle_back`)
  have noSettle : (ReadDue S t ∨ SettleAttest.TellsUnreadStalled S t ∨ SettleAttest.TellsWorkStalled S t) → False := by
    rintro (h | h | h)
    · exact noRead h
    · exact noTellU h
    · exact noTellW h
  -- the stall the settle tells of a task `t` waits for, read on `S`: its notice where no task verifies, else the
  -- settle's pending hold
  have tellsChain : ∀ u, (SettleAttest.TellsUnreadStalled S u ∨ SettleAttest.TellsWorkStalled S u) →
      ((SettleAttest.TellsUnreadStalled S u ∧ aTaskVerifies S.tasks = false) ∨
        (SettleAttest.TellsWorkStalled S u ∧ aTaskVerifies S.tasks = false) ∨
        ((SettleAttest.TellsUnreadStalled S u ∨ SettleAttest.TellsWorkStalled S u) ∧
          aTaskVerifies S.tasks = true) ∨
        ∃ w, WaitsFor S u w ∧
          (¬ Attesting w ∨ (w.state = TaskRunning ∧ w.wait = WaitAttestation ∧ merges w = false))) := by
    intro u h
    cases hv : aTaskVerifies S.tasks
    · rcases h with h | h
      · exact Or.inl ⟨h, rfl⟩
      · exact Or.inr (Or.inl ⟨h, rfl⟩)
    · exact Or.inr (Or.inr (Or.inl ⟨h, rfl⟩))
  have hOA : OpenAttesting S t := ⟨ht, hF0, ha⟩
  have hFound : ∀ id ∈ t.needs ++ implementationInputs S.tasks t, ∃ u ∈ S.tasks, u.id = id := fun id hid => by
    rcases List.mem_append.mp hid with h | h
    · exact hNK t ht id h
    · obtain ⟨u, hu, hid', -⟩ := implInput_task hI h; exact ⟨u, hu, hid'⟩
  obtain ⟨r1, rI, rW, r3⟩ := rule t ht ha hwV
  have hfa : (stepAt t (firstAttesting t)).2 = true :=
    firstAttesting_ok t (line_pos_of_attesting hI ht ha) (hI.1.1.2.2 t ht)
  have hattS : S.attests = true := attests_of_attesting hI ht ha
  -- the join and the work inputs `Z` reads of a ready join of `S`, and the row of its step
  have joinZ : (joinInputs S.tasks t).2 = true → joinInputs Z.s.tasks t = joinInputs S.tasks t :=
    hF.joinInputs_eq hI ht
  have workZ : (joinInputs S.tasks t).2 = true → workInputs Z.s.tasks t = workInputs S.tasks t := fun h =>
    hF.workInputs_eq hI ht ((joinInputs_snd S.tasks t).symm.trans h)
  have hrowZ : Workflow.stepRow Z.s t = rowHere S t := hF.stepRow ht ha
  -- waiting for its attestation with its join ready: outside the stalls, the rule moves it on, since its work stands,
  -- it is not rejoined, and its review's approval is at its pull request's head
  have movesZ : t.state = TaskRunning → t.wait = WaitAttestation → (joinInputs S.tasks t).2 = true →
      SettleAttest.WaitsSettled Z.s t ∧ SettleAttest.MovesOn Z.s t := by
    intro hrun hwt hRd
    have hRdZ : SettleAttest.JoinReady Z.s t := by unfold SettleAttest.JoinReady; rw [joinZ hRd]; exact hRd
    have hJCZ' : joinedCurrent Z.s.tasks t = joinedCurrent S.tasks t := joinedCurrent_congr (workZ hRd)
    have hns : ¬ WorkUnstood S t := fun hns => hX.workNotStanding ⟨t, ht, hF0, hrun, hwt, hRd, hns⟩
    have hws : SettleAttest.WaitsSettled Z.s t :=
      ⟨hrun, hwt, hRdZ, stepAt_of_waiting hI ht hrun hwt, workStands_of hrowZ hns⟩
    have hnr : ¬ (implements t = false ∧ (SettleAttest.WorkRejected Z.s t ∨ SettleAttest.WorkUnreported Z.s t ∨
        joinedCurrent Z.s.tasks t = false)) := fun ⟨h1, h3⟩ =>
      noSettle (settle_back hI hF ht ha hRd (queues_or_tells h1 hws h3 rW))
    refine ⟨hws, hws, hnr, fun hph hon => Classical.byContradiction fun hno => hX.approvalNotAtHead
      ⟨t, ht, hF0, hrun, hwt, hRd, hns, fun ⟨h1, h2⟩ => hnr ⟨h1, ?_⟩, hph, hon, by rw [← hrowZ]; exact hno⟩⟩
    unfold SettleAttest.WorkRejected SettleAttest.WorkUnreported
    rw [hrowZ, hJCZ']
    rcases h2 with h | h | h | h
    · exact Or.inl (Or.inl h)
    · exact Or.inl (Or.inr h)
    · exact Or.inr (Or.inl h)
    · exact Or.inr (Or.inr h)
  -- a task that waits for its attestation and does not merge: its join is ready, or it waits for an input that has not
  -- passed
  by_cases hwn : t.state = TaskRunning ∧ t.wait = WaitAttestation ∧ merges t = false
  · obtain ⟨hrun, hwt, hmt⟩ := hwn
    by_cases hRd : (joinInputs S.tasks t).2 = true
    · have hg := (r3 (movesZ hrun hwt hRd).2).1
      rw [hg.1] at hmt
      exact absurd hmt (by decide)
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
        exact hno (Or.inr (Or.inr (Or.inr ⟨u, WaitsFor.input hu hid (Or.inl hsp) hFu, Or.inr (Or.inl ⟨hid, hnp⟩)⟩)))
      · exact hbad ⟨hsp, hX.headsRecorded t hOA u hu (Or.inl ⟨hid, hsp⟩)⟩
  -- passed, or waiting at the merge's gate
  have hPM : t.state = TaskPassed ∨ merges t = true := by
    rcases ha with hp | ⟨hrun, hwt⟩
    · exact Or.inl hp
    · cases hm : merges t
      · exact absurd ⟨hrun, hwt, hm⟩ hwn
      · exact Or.inr rfl
  have noEdge : ∀ u, WaitsFor S t u →
      (¬ Attesting u ∨ DownEdge S t u ∨ ReadDue S u ∨
        (SettleAttest.TellsUnreadStalled S u ∧ aTaskVerifies S.tasks = false) ∨
        (SettleAttest.TellsWorkStalled S u ∧ aTaskVerifies S.tasks = false) ∨
        ((SettleAttest.TellsUnreadStalled S u ∨ SettleAttest.TellsWorkStalled S u) ∧
          aTaskVerifies S.tasks = true) ∨
        ∃ w, WaitsFor S u w ∧
          (¬ Attesting w ∨ (w.state = TaskRunning ∧ w.wait = WaitAttestation ∧ merges w = false))) → False :=
    fun u hw hu => hno (Or.inr (Or.inr (Or.inr ⟨u, hw, Or.inr (Or.inr ⟨hPM, hu⟩)⟩)))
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
  have hWReady : (workInputs S.tasks t).2 = true := (joinInputs_snd S.tasks t).symm.trans hReady
  -- the work inputs, their currency and the attestation heads read as on the last pass's input: each input is `A`'s but
  -- perhaps its wait (`FoundAlike`)
  have hTk : ∀ id ∈ t.needs ++ implementationInputs S.tasks t, FoundAlike (taskOf A.tasks id) (taskOf S.tasks id) := by
    intro id hid
    obtain ⟨u, hu, rfl⟩ := hFound id hid
    exact taskOf_back_alike hR.length hR.moved hN hu (hIn u hu hid).1 (input_not_merges hI ht hu hid)
  have hImpl : implementationInputs A.tasks t = implementationInputs S.tasks t :=
    (implementationInputs_agree hV t).symm
  have hWork : workInputs A.tasks t = workInputs S.tasks t := workInputs_congr hImpl hTk
  have hJC : joinedCurrent A.tasks t = joinedCurrent S.tasks t := joinedCurrent_congr hWork
  have hCAH : containsAttestationHeads A t = containsAttestationHeads S t :=
    (containsAttestationHeads_agree hV hR.evidence t).symm
  have hDoneA : inputsDone A.tasks t = true := by
    rw [inputsDone_congr fun id hid => hTk id (List.mem_append_left _ hid)]; exact hDone
  -- and on the settle's fixpoint
  have hJCZ : joinedCurrent Z.s.tasks t = joinedCurrent S.tasks t := joinedCurrent_congr (workZ hReady)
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
    readInputs_congr hWork (neededAttestationHeads_agree hV hR.evidence t).symm
  have hRS : readStands A t = readStands S t := readStands_congr hRI
  have hRIZ : readInputs Z.s t = readInputs S t :=
    readInputs_congr (workZ hReady) (neededAttestationHeads_agree hVZ hF.evidence t).symm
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
  -- where no task of `A` verifies, no task of `S` does: the close moves only the task that merges, `t`, to verifying,
  -- and `t` attests
  have hvS : aTaskVerifies A.tasks = false → merges t = true → aTaskVerifies S.tasks = false := fun hvA hm =>
    Rows.aTaskVerifies_of_each hR.length hvA fun j hj => by
      obtain ⟨hmj, -⟩ := hR.unverified hvA j
      rcases hmj with h | ⟨-, -, ⟨hr, -⟩ | hs | ⟨hs, hmS⟩⟩
      · exact Or.inl h
      · right; rw [hr]; decide
      · right; rw [hs]; decide
      · exfalso
        have hSj : S.tasks.getD j default ∈ S.tasks := Rows.getD_mem (by rw [hR.length]; exact hj)
        have hid := hI.1.2.2.2.2.1.1 t ht _ hSj hm hmS
        have heq : S.tasks.getD j default = t := C5Frames.eq_of_ids_nodup hN hSj ht hid.symm
        rw [heq] at hs
        rcases ha with hp | ⟨hr, -⟩
        · rw [hp] at hs; exact absurd hs (by decide)
        · rw [hr] at hs; exact absurd hs (by decide)
  -- a task the last pass would rejoin, but leaves because, no task verifying, it stalls at its merge's gate, is
  -- `GateStalled` on `S`
  have noStall : (t.state = TaskPassed ∨ t.state = TaskRunning ∧ t.wait = WaitAttestation ∧ merges t = true) →
      rejoinsUnread S t = true → aTaskVerifies A.tasks = false →
      ((t.state == TaskRunning && !passMoved A t) && gateSnapshotSame A t) = false := by
    intro hst hrjS hvA
    cases hmove : passMoved A t
    · have hmoveS : passMoved S t = false := by
        unfold passMoved at hmove ⊢
        rw [hRS] at hmove
        exact hmove
      rcases hst with hp | ⟨hrun, hwt, hm⟩
      · have hr : (t.state == TaskRunning) = false := by rw [hp]; decide
        simp [hr]
      · have hr : (t.state == TaskRunning) = true := by simp [hrun]
        simp only [hr, hmove, Bool.not_false, Bool.true_and]
        cases hsame : gateSnapshotSame A t
        · rfl
        · exact (noGate ⟨hrun, hwt, hrjS, (gateSnapshotSame_congr hR.generation hRI.symm).trans hsame,
            noTellW, hvS hvA hm, hmoveS⟩).elim
    · simp [hmove]
  -- its own attestation covers
  have noCoverS : attesterCovered S t = false → False := by
    intro hc
    rcases uncovered_input hI hP hX hF hOA hc hReady with ⟨w, hw, hwi, hne, hsp⟩ | hset
    · unfold attesterInputs at hwi
      split at hwi
      · exact hne (List.mem_singleton.mp hwi)
      · rw [(hIn w hw (List.mem_append_right _ hwi)).1] at hsp; exact absurd hsp (by decide)
    · exact noSettle hset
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
          · rcases uncovered_input hI hP hX hF ⟨hu, hFu, hau⟩ hcu hRu with ⟨w, hw', hwi, hne, hsp⟩ | hrd | htu | htw
            rotate_left
            · exact noEdge u hw (Or.inr (Or.inr (Or.inl hrd)))
            · exact noEdge u hw (Or.inr (Or.inr (Or.inr (tellsChain u (Or.inl htu)))))
            · exact noEdge u hw (Or.inr (Or.inr (Or.inr (tellsChain u (Or.inr htw)))))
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
                  have hmw := hgw' (Or.inl hwa) himpw
                  rw [input_not_merges hI hu hw' (List.mem_append_right _ hwi)] at hmw
                  exact absurd hmw (by decide)
              exact noEdge u hw (Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inr ⟨w, hWuw, Or.inl hnaw⟩))))))
          · -- a need or an input of `u` has not passed: `u` waits for it
            obtain ⟨id, hid, hbad⟩ : ∃ id ∈ u.needs ++ implementationInputs S.tasks u,
                ¬ ((taskOf S.tasks id).2 = true ∧ stepsPassed (taskOf S.tasks id).1 = true ∧
                  (taskOf S.tasks id).1.passedHead ≠ "") :=
              Classical.byContradiction fun h => hRu (joinInputs_ready fun id hid =>
                Classical.byContradiction fun hno => h ⟨id, hid, hno⟩)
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
              · exact absurd ⟨h, hX.headsRecorded u ⟨hu, hFu, hau⟩ w hw' (Or.inl ⟨hid, h⟩)⟩ hbad
            have hFw : Finished w = false := by
              cases h : Finished w
              · rfl
              · rw [stepsPassed_of_finished h] at hsp; exact absurd hsp (by decide)
            refine noEdge u hw
              (Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inr ⟨w, WaitsFor.input hw' hid (Or.inl hsp) hFw, ?_⟩))))))
            by_cases haw : Attesting w
            · rcases haw with hp | ⟨hr', hw''⟩
              · rw [stepsPassed_of_passed hp] at hsp; exact absurd hsp (by decide)
              · exact Or.inr ⟨hr', hw'', input_not_merges hI hu hw' hid⟩
            · exact Or.inl haw
        · exact noEdge u hw (Or.inl hau)
      · -- a finished attester: an input of its own that has not passed is what `t` waits for; else the copy, which
        -- reruns no done attester, leaves the stall `FinishedAttesterUncovered`
        by_cases hall : ∀ w ∈ S.tasks, w.id ∈ attesterInputs S u → w.id ≠ u.id → stepsPassed w = true
        · exact hX.finishedAttesterUncovered ⟨t, u, x, hOA, hu, hut, hatu, hx, hxi, hcu, hFu, hall⟩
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
              have hmw := hgw' (Or.inl hwa) himpw
              rw [input_not_merges hI hu hw' (List.mem_append_right _ hwI)] at hmw
              exact absurd hmw (by decide)
          exact noEdge w (WaitsFor.throughFinished hu hut hatu hx hxi hcu hFu hw' hwi hne hsp hFw) (Or.inl hnaw)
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
      have hai : attesterInputs S (S.tasks.getD j default) = attesterInputs Z.s u := by
        rw [attesterInputs_view _ hvv, attesterInputs_agree hVZ]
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
  -- main: else its read is due, or no read can be asked and the last pass returns it (it implements), rejoins it, or
  -- leaves it stalled at its merge's gate (`GateStalled`)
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
      · have hunrS : unreadable S t = true := by
          unfold unreadable
          rw [hDone, readInputs_ready hWReady, hc, hrn]
          rfl
        have hunr : unreadable A t = true := by
          unfold unreadable
          rw [hDoneA, hRI, readInputs_ready hWReady, hRS, hc, hNoRun hrn]
          rfl
        cases himp : implements t
        · have hrj : rejoinsUnread A t = true := by
            unfold rejoinsUnread
            simp only [hattA, hlA, hOn, himp, hunr, hg, Bool.true_or]
            rfl
          have hrjS : rejoinsUnread S t = true := by
            unfold rejoinsUnread
            simp only [hattS, hl, hOn, himp, hunrS, hg, Bool.true_or]
            rfl
          have := hRJ hrj (noStall hst hrjS)
          rw [hfa] at this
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
          · rw [AttestHeadScope.fence_scope himp hm] at hc
            exact absurd hc (by decide)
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
    obtain ⟨hws, hmv⟩ := movesZ hrun hwt hReady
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
          · exact hmv.2.1 ⟨himp, Or.inr (Or.inr (hJCZ.trans hj))⟩
          · have hrl : returnsLacking A t = true := by
              unfold returnsLacking; simp [hattA, hlA, hOn, hrun, hwt, hm, hLack himp hrs (Or.inl hj)]
            rw [hRL] at hrl; exact absurd hrl (by decide)
        · rfl
      have hCAHt : containsAttestationHeads S t = true := by
        cases hc : containsAttestationHeads S t
        · exfalso
          cases himp : implements t
          · have hg : gateReadLacksHead A t = true := by
              unfold gateReadLacksHead
              simp [hrun, hwt, hm, hDoneA, hRS, hrs, hCAH, hc]
            have hgS : gateReadLacksHead S t = true := by
              unfold gateReadLacksHead
              simp [hrun, hwt, hm, hDone, hrs, hc]
            have hrj : rejoinsUnread A t = true := by
              unfold rejoinsUnread
              simp [hattA, hlA, hOn, hrun, hwt, hm, himp, hg]
            have hrjS : rejoinsUnread S t = true := by
              unfold rejoinsUnread
              simp [hattS, hl, hOn, hrun, hwt, hm, himp, hgS]
            have := hRJ hrj (noStall (Or.inr ⟨hrun, hwt, hm⟩) hrjS)
            rw [hfa] at this
            exact absurd this (by decide)
          · have hrl : returnsLacking A t = true := by
              unfold returnsLacking; simp [hattA, hlA, hOn, hrun, hwt, hm, hLack himp hrs (Or.inr hc)]
            rw [hRL] at hrl; exact absurd hrl (by decide)
        · rfl
      exact hshut ⟨hAllZ, Or.inr ⟨hDoneZ, hJCZ.trans hJCt, hTAZ, hACZ, hCAHZ.trans hCAHt,
        hPCZ.trans (hPHC hOn (Or.inr ⟨hrun, hwt, hm⟩) hrs)⟩⟩
    · exact hshut ⟨hAllZ, Or.inl hOn⟩

/-! ## The settle's pending hold, made by the next settle -/

/-- **The next `Settle` holds a task whose stall the settle would tell while a task verifies** (the transition of
`NextMove.pendingHold`): where a task of `s` verifies, a task whose stall the settle of the attestations would
tell (`SettleAttest.TellsUnreadStalled`, `SettleAttest.TellsWorkStalled`) is, after the next `Settle`, that task
waiting for the verifying (`WaitVerifying`), all else of it kept. The settle's first pass (`releaseVerifying`) changes
nothing while a task verifies; the first pass of the settle of the attestations holds the task in place of the tell
(`SettleAttest.settlePass_holdsPending`); each later pass leaves a running task that waits for a verifying as it is
(`SettleAttest.settlePass_waitingHeld`); the carried joins write only a task waiting for its join (`joinedTask_cases`);
and the settle's last pass, a task still verifying (`SettleAttest.settleAttestations_verifying`), keeps or holds each
task (`returnLacking_tasks_verifying`), and the hold of a task already waiting for the verifying is that task. In Go:
the hold, `workflow/line.go:619-630`; the close that leaves the waiter to the hold, `close_wait.go:1293-1296`; the
test `TestTheHoldWhileATaskVerifiesStandsTheIssueInVerifyingAndCloses`. `hid` is the settle event's id contract
(`release_none`, `settleInput_fix`). -/
theorem settle_holds_pending (s : State) («at» : Core.Time) (hI : Inv s)
    (hid : IdsPositive (step s (NewSettle «at»)).2) {j : Nat} (hj : j < s.tasks.length)
    (hv : aTaskVerifies s.tasks = true)
    (ht : SettleAttest.TellsUnreadStalled s (s.tasks.getD j default) ∨
      SettleAttest.TellsWorkStalled s (s.tasks.getD j default)) :
    (step s (NewSettle «at»)).1.tasks.getD j default = { s.tasks.getD j default with wait := WaitVerifying } := by
  have hN := nodup_of_inv hI
  have hl : s.lingers = false := hI.2.1.1
  have hws : SettleAttest.WaitsSettled s (s.tasks.getD j default) := by
    rcases ht with h | h
    · exact h.2.1
    · exact h.2.1
  have ha : s.attests = true := attests_of_attesting hI (Rows.getD_mem hj) (Or.inr ⟨hws.1, hws.2.1⟩)
  -- the held task waits for the verifying and runs, so the verifying guard holds it no more (`holdable`)
  have hnh : holdable { s.tasks.getD j default with wait := WaitVerifying } = false := by
    unfold holdable
    show ((s.tasks.getD j default).state == TaskPassed ||
      (s.tasks.getD j default).state == TaskRunning && WaitVerifying == WaitAttestation) = false
    rw [hws.1]
    decide
  have hheld : verifyingHeld { s.tasks.getD j default with wait := WaitVerifying } =
      { s.tasks.getD j default with wait := WaitVerifying } := by
    unfold verifyingHeld
    rw [if_neg (show ¬ (holdable { s.tasks.getD j default with wait := WaitVerifying } = true) by
      rw [hnh]; decide)]
  -- the settle's first pass ends no wait while a task verifies
  have hv0 : aTaskVerifies ({ s, effects := [], «at» := «at» } : Stepping).s.tasks = true := hv
  have hrel : releaseVerifying { s, effects := [], «at» := «at» } = { s, effects := [], «at» := «at» } := by
    rw [releaseVerifying_eq, if_pos hv0]
  -- the settle of the attestations: its first pass holds the task, every later pass keeps it
  have hfix : (settleFix s «at»).s.tasks.getD j default = { s.tasks.getD j default with wait := WaitVerifying } := by
    show (settleAttestations (releaseVerifying { s, effects := [], «at» := «at» })).s.tasks.getD j default = _
    rw [hrel]
    have h1 : (settlePass { s, effects := [], «at» := «at» }).s.tasks.getD j default =
        { s.tasks.getD j default with wait := WaitVerifying } :=
      SettleAttest.settlePass_holdsPending { s, effects := [], «at» := «at» } hN ha hl hj hv0 ht
        (firstAttesting_ok_of_waits hws (hI.1.1.2.2 _ (Rows.getD_mem hj)))
    have hstep : ∀ x : Stepping, ((x.s.tasks.map (·.id)).Nodup ∧
        x.s.tasks.getD j default = { s.tasks.getD j default with wait := WaitVerifying }) →
        ((settlePass x).s.tasks.map (·.id)).Nodup ∧
          (settlePass x).s.tasks.getD j default = { s.tasks.getD j default with wait := WaitVerifying } := by
      rintro x ⟨hxN, hxj⟩
      refine ⟨by rw [(SettleFrame.settled_pass x hxN).2.2.1]; exact hxN, ?_⟩
      rw [SettleAttest.settlePass_waitingHeld x hxN (by rw [hxj]; exact hws.1) (by rw [hxj]), hxj]
    have hI1 : ((settlePass { s, effects := [], «at» := «at» }).s.tasks.map (·.id)).Nodup ∧
        (settlePass { s, effects := [], «at» := «at» }).s.tasks.getD j default =
          { s.tasks.getD j default with wait := WaitVerifying } :=
      ⟨by rw [(SettleFrame.settled_pass _ hN).2.2.1]; exact hN, h1⟩
    unfold settleAttestations
    simp only [settleRounds]
    split
    · exact h1
    · exact (SettleRepeat.settleRounds_inv (fun x : Stepping => (x.s.tasks.map (·.id)).Nodup ∧
        x.s.tasks.getD j default = { s.tasks.getD j default with wait := WaitVerifying }) hstep _ _ hI1).2
  -- the state the last pass reads: the carried joins write only a task waiting for its join
  obtain ⟨ht5, -⟩ := settleInput_fix s «at» hI hid
  have hlenF : (settleFix s «at»).s.tasks.length = s.tasks.length := by
    simpa using congrArg List.length (settleFix_keeps s «at» hN).1
  have hj5 : j < (settleInput s «at»).s.tasks.length := by rw [ht5, List.length_map, hlenF]; exact hj
  have hin : (settleInput s «at»).s.tasks.getD j default =
      { s.tasks.getD j default with wait := WaitVerifying } := by
    have e : (settleInput s «at»).s.tasks.getD j default =
        SettleKeeps.joinedTask ((settleFix s «at»).s.tasks.getD j default) := by
      rw [ht5]
      simp [List.getD_eq_getElem?_getD, show j < (settleFix s «at»).s.tasks.length by rw [hlenF]; exact hj]
    rw [e, hfix]
    rcases joinedTask_cases { s.tasks.getD j default with wait := WaitVerifying } with h | ⟨-, -, hw⟩
    · exact h
    · exact absurd (show WaitVerifying = WaitJoin from hw) (by decide)
  -- a task still verifies there: the settle keeps each verifying task, and the carried joins write no state
  obtain ⟨m, hm, hmv⟩ := verifying_at hv
  have hv5 : aTaskVerifies (settleInput s «at»).s.tasks = true := by
    have hmF : (settleFix s «at»).s.tasks.getD m default = s.tasks.getD m default := by
      show (settleAttestations (releaseVerifying { s, effects := [], «at» := «at» })).s.tasks.getD m default = _
      rw [hrel]
      exact SettleAttest.settleAttestations_verifying _ hN hmv
    have hm5 : m < (settleInput s «at»).s.tasks.length := by rw [ht5, List.length_map, hlenF]; exact hm
    refine verifies_at hm5 ?_
    have e : (settleInput s «at»).s.tasks.getD m default =
        SettleKeeps.joinedTask ((settleFix s «at»).s.tasks.getD m default) := by
      rw [ht5]
      simp [List.getD_eq_getElem?_getD, show m < (settleFix s «at»).s.tasks.length by rw [hlenF]; exact hm]
    rw [e, hmF]
    rcases joinedTask_cases (s.tasks.getD m default) with h | ⟨h, -, -⟩
    · rw [h]; exact hmv
    · rw [h]; exact hmv
  -- the last pass keeps or holds the task, and its hold is the task
  have hc5 : Rows.Contract (settleInput s «at»).s := settleInput_contract s «at» hI.1.1
  rw [step_settle]
  show (returnLacking (settleInput s «at»)).s.tasks.getD j default = _
  rcases (returnLacking_tasks_verifying (settleInput s «at») hc5 hv5 j hj5).1 with h | h
  · rw [h, hin]
  · rw [h, hin, hheld]

/-- info: 'Workflow.Progress.Close.settle_holds_pending' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms settle_holds_pending

/-- info: 'Workflow.Progress.Close.attestSettled_of_rel' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms attestSettled_of_rel

end Close
end Progress
end Workflow

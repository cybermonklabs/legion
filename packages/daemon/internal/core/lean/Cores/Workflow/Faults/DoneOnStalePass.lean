import Cores.Workflow.DoneOnlyStep

/-!
# DoneOnStalePass: a settle that makes a task done on a stale pass, refuted by 7a(1) at the passed head

Guarantee 7a(1) of INFRA-3570's plan (CHECK's assumption DK-6): a task becomes done only with every attester's pass at
its passed head. #10082's Lean reviewer found (finding B2) that the statement at #10082's head d7cf9976 read a pass at no
head; LEGION asked at 2026-12-18 23:14Z for the head, as the copy's gate reads it (`attesterCovered`, `Attest.lean`:
`a.sourceHead != input.passedHead`, with `input := taskOf s.tasks id`, the attested task, refuses), and for this plant.

`stale` is an attesting plan: `a` implements and passed at `a2`, its own head read; `t`, a tester that implements
nothing, needs `a` and reads it at its step 1, has joined it at `a2` and runs that step again. `t` passed last at `a1`,
the head of `a` it tested before `a` passed again, and its pass of `a` in the evidence is at `a1` (`passAt "a1"`). The
copy's settle leaves `a` passed (`copy_keeps_passed`): its gate refuses the stale pass.

`marksDone` is `Workflow.step` but at `stale`'s settle, where it answers the copy's output with `a` made done, as a gate
that read the pass at no head would (`fires`). The statement at d7cf9976 (`DoneThrough PassesByAll`) holds of the plant
over every event (`meets_no_head`); a reading that compares the pass with the attester's own passed head
(`PassesAtAttesterHead`: `t` passed at `a1`) accepts the plant at its settle too (`attester_head_accepts`). The statement
at the passed head of the attested task, `DoneOnlyThroughAttestation`, refutes it (`refuted`).

The controls: `control`, the copy meeting the statement over every event (`done_only_through_attestation`); and
`control_here`, the same state with the pass at `a`'s passed head `a2` (`current`): there the plant is the copy, the
copy's settle makes `a` done, and the statement allows it, `t` reading `a` at its step 1.
-/

namespace Workflow.Faults.DoneOnStalePass

open Workflow Workflow.DoneOnly

def implStep : LineStep := { (default : LineStep) with phase := Implementing, role := Implementer, implements := true }

def testStep : LineStep := { (default : LineStep) with phase := Testing, role := Tester, attests := true }

/-- `a`: implements, passed at `a2`, a read of its own head standing. -/
def taskA : Task :=
  { (default : Task) with
    id := "a", line := [implStep], «at» := 1, state := TaskPassed, passedHead := "a2", joinedHead := "a2",
    joinedInputs := [{ key := "head:a", head := "a2" }], readComparedKnown := true }

/-- `t`: a tester that implements nothing, needs `a`, joined it at `a2` and runs its step again; passed last at `a1`. -/
def taskT : Task :=
  { (default : Task) with
    id := "t", line := [testStep], «at» := 1, state := TaskRunning, needs := ["a"], passedHead := "a1",
    joinedInputs := [{ key := "a", head := "a2" }] }

/-- `t`'s pass of `a` at its step 1, at the head `head` of `a`, read at `t1`. -/
def passAt (head : String) : Attestation :=
  { (default : Attestation) with
    task := "a", attester := "t", position := 1, sourceHead := head, readHead := "t1", verdict := VerdictPass }

def stateWith (head : String) : State :=
  { (default : State) with attests := true, tasks := [taskA, taskT], evidence := [passAt head] }

/-- `t`'s pass of `a` is at `a1`, not at `a`'s passed head `a2`. -/
def stale : State := stateWith "a1"

/-- The control's state: `t`'s pass of `a` is at `a`'s passed head `a2`. -/
def current : State := stateWith "a2"

def settleEvent : Event := NewSettle 300

/-- The plant's answer at `stale`'s settle: the copy's, with `a` made done. -/
def marked : State × List Effect :=
  let o := step stale settleEvent
  ({ o.1 with tasks := o.1.tasks.set 0 { o.1.tasks.getD 0 default with state := TaskDone, wait := "" } }, o.2)

/-- `Workflow.step`, but at `stale`'s settle, `a` made done on `t`'s stale pass. -/
def marksDone (s : State) (e : Event) : State × List Effect :=
  if s = stale ∧ e = settleEvent then marked else step s e

theorem plant_at : marksDone stale settleEvent = marked := by
  unfold marksDone
  exact ite_eq_left ⟨rfl, rfl⟩

theorem plant_elsewhere {s : State} {e : Event} (h : ¬ (s = stale ∧ e = settleEvent)) : marksDone s e = step s e := by
  unfold marksDone
  exact ite_eq_right h

/-! ## The readings the plant meets -/

/-- 7a(1)'s reading at #10082's head d7cf9976 (`DoneOnly.AttestedByAll` there): a pass from every attester that reads
the task, at no head. -/
abbrev PassesByAll (s : State) (id : String) : Prop :=
  ∀ X ∈ s.tasks, ∀ k < X.line.length, isStepPlace X (Int64.ofNat (k + 1)) = true →
    id ∈ attestedInputs s X (Int64.ofNat (k + 1)) →
    ∃ e ∈ s.evidence, e.task = id ∧ e.attester = X.id ∧ e.position = Int64.ofNat (k + 1) ∧ e.verdict = VerdictPass

/-- The reading with the attester's own passed head (`X.passedHead`) in place of the attested task's: a pass at a head
the copy's gate does not read. -/
abbrev PassesAtAttesterHead (s : State) (id : String) : Prop :=
  ∀ X ∈ s.tasks, ∀ k < X.line.length, isStepPlace X (Int64.ofNat (k + 1)) = true →
    id ∈ attestedInputs s X (Int64.ofNat (k + 1)) →
    ∃ e ∈ s.evidence, e.task = id ∧ e.attester = X.id ∧ e.position = Int64.ofNat (k + 1) ∧ e.verdict = VerdictPass ∧
      e.sourceHead = X.passedHead ∧ e.readHead ≠ ""

/-- `DoneOnlyThroughAttestation`'s statement at one input `s` and output `out`, with a reading `R` of the passes of
ordinary work in place of `AttestedByAll`; work that is an existing pull request reads `OwnDone`, as there. -/
abbrev DoneThroughAt (R : State → String → Prop) (s : State) (out : State × List Effect) : Prop :=
  s.attests = true → ∀ T ∈ out.1.tasks, T.state = TaskDone → merges T = false →
    (∀ U ∈ s.tasks, U.id = T.id → U.state ≠ TaskDone) →
      if T.pullRequestWork then OwnDone out.1 T else R out.1 T.id

/-- `DoneOnlyThroughAttestation` with a reading `R` of the passes in place of `AttestedByAll`:
`DoneThrough PassesByAll` is 7a(1) at #10082's head d7cf9976. -/
def DoneThrough (R : State → String → Prop) (stepFn : State → Event → State × List Effect) : Prop :=
  ∀ (s : State) (e : Event), (s.tasks.map (·.id)).Nodup → DoneThroughAt R s (stepFn s e)

theorem passesByAll_of {s : State} {id : String} (h : AttestedByAll s id) : PassesByAll s id := by
  intro X hX k hk hp hin
  obtain ⟨e, he, h1, h2, h3, h4, -⟩ := h X hX k hk hp hin
  exact ⟨e, he, h1, h2, h3, h4⟩

/-! ## The copy, and the plant -/

/-- The copy's settle of `stale` leaves `a` passed: its gate refuses `t`'s pass at `a1`. -/
theorem copy_keeps_passed :
    ((step stale settleEvent).1.tasks.getD 0 default).id = "a" ∧
    ((step stale settleEvent).1.tasks.getD 0 default).state = TaskPassed := by
  decide +kernel

/-- The plant fires: at `stale`'s settle `a`, passed in the input, is done, does not merge, and `t` reads it at its
step 1, where the evidence holds `t`'s pass of `a` at `a1` alone, while `a`'s passed head is `a2`; `t` passed last at
`a1`. -/
theorem fires :
    (stale.tasks.map (·.id)).Nodup ∧ stale.attests = true ∧ marked ≠ step stale settleEvent ∧
    marked.1.tasks.getD 0 default ∈ marked.1.tasks ∧ (marked.1.tasks.getD 0 default).id = "a" ∧
    (marked.1.tasks.getD 0 default).state = TaskDone ∧ merges (marked.1.tasks.getD 0 default) = false ∧
    (∀ U ∈ stale.tasks, U.id = "a" → U.state ≠ TaskDone) ∧
    marked.1.tasks.getD 1 default ∈ marked.1.tasks ∧ 0 < (marked.1.tasks.getD 1 default).line.length ∧
    isStepPlace (marked.1.tasks.getD 1 default) (Int64.ofNat (0 + 1)) = true ∧
    "a" ∈ attestedInputs marked.1 (marked.1.tasks.getD 1 default) (Int64.ofNat (0 + 1)) ∧
    (marked.1.tasks.getD 1 default).id = "t" ∧ (marked.1.tasks.getD 1 default).passedHead = "a1" ∧
    (taskOf marked.1.tasks "a").1.passedHead = "a2" ∧
    (∀ e ∈ marked.1.evidence, e.task = "a" → e.sourceHead = "a1") := by
  decide +kernel

/-- At its settle, the plant meets 7a(1)'s reading at d7cf9976: `t`'s pass of `a` is in the evidence, at no head
read. (The decision procedure of the reading is larger than instance search's default size.) -/
theorem planted_no_head : DoneThroughAt PassesByAll stale marked := by
  set_option synthInstance.maxSize 2048 in decide +kernel

/-- 7a(1) at d7cf9976 holds of the plant over every event: at `stale`'s settle by `planted_no_head`; elsewhere the plant
is the copy, which meets the statement at the passed head (`done_only_through_attestation`). -/
theorem meets_no_head : DoneThrough PassesByAll marksDone := by
  intro s e hN ha T hT hd hm hU
  by_cases hp : s = stale ∧ e = settleEvent
  · obtain ⟨rfl, rfl⟩ := hp
    rw [plant_at] at hT ⊢
    exact planted_no_head ha T hT hd hm hU
  · rw [plant_elsewhere hp] at hT ⊢
    have hA := done_only_through_attestation s e hN ha T hT hd hm hU
    by_cases hf : T.pullRequestWork = true
    · rw [if_pos hf] at hA ⊢
      exact hA
    · rw [if_neg hf] at hA ⊢
      exact passesByAll_of hA

/-- The control on the reading: one that compares the pass with the attester's own passed head accepts the plant at its
settle, since `t` passed at `a1`. -/
theorem attester_head_accepts : DoneThroughAt PassesAtAttesterHead stale (marksDone stale settleEvent) := by
  rw [plant_at]
  set_option synthInstance.maxSize 2048 in decide +kernel

/-- `done_only_through_attestation`'s statement, at the passed head of the attested task, refutes the plant: `a` is done
in the output and not in the input, does not merge, and `t`'s only pass of it is at `a1`, not at `a`'s passed head
`a2`. -/
theorem refuted : ¬ DoneOnlyThroughAttestation marksDone := by
  intro h
  obtain ⟨hN, ha, -, hmem, hid, hd, hm, hU, hmemT, hk, hp, hin, -, -, hph, hev⟩ := fires
  have hpr : (marked.1.tasks.getD 0 default).pullRequestWork = false := by decide +kernel
  have hA := h stale settleEvent hN ha (marked.1.tasks.getD 0 default) (by rw [plant_at]; exact hmem) hd hm
    (by rw [hid]; exact hU)
  simp only [hpr, Bool.false_eq_true, ↓reduceIte] at hA
  rw [plant_at, hid] at hA
  obtain ⟨e, he, h1, -, -, -, h5, -⟩ := hA (marked.1.tasks.getD 1 default) hmemT 0 hk hp hin
  rw [hph] at h5
  exact absurd (h5.symm.trans (hev e he h1)) (by decide)

/-! ## The controls -/

/-- The control: the copy meets the statement over every event. -/
theorem control : DoneOnlyThroughAttestation step := done_only_through_attestation

theorem current_facts :
    (current.tasks.map (·.id)).Nodup ∧ current.attests = true ∧ current ≠ stale ∧
    (step current settleEvent).1.tasks.getD 0 default ∈ (step current settleEvent).1.tasks ∧
    ((step current settleEvent).1.tasks.getD 0 default).id = "a" ∧
    ((step current settleEvent).1.tasks.getD 0 default).state = TaskDone ∧
    merges ((step current settleEvent).1.tasks.getD 0 default) = false ∧
    (∀ U ∈ current.tasks, U.id = "a" → U.state ≠ TaskDone) ∧
    (current.tasks.getD 0 default).state = TaskPassed ∧
    ((step current settleEvent).1.tasks.getD 1 default).id = "t" ∧
    "a" ∈ attestedInputs (step current settleEvent).1 ((step current settleEvent).1.tasks.getD 1 default)
      (Int64.ofNat (0 + 1)) := by
  decide +kernel

/-- The control on the same state with `t`'s pass at `a`'s passed head `a2`: the plant is the copy, whose settle makes
`a` done from passed; `a` does not merge, `t` reads it at its step 1, and the statement allows it. -/
theorem control_here :
    marksDone current settleEvent = step current settleEvent ∧
    (current.tasks.getD 0 default).state = TaskPassed ∧
    ((step current settleEvent).1.tasks.getD 0 default).state = TaskDone ∧
    merges ((step current settleEvent).1.tasks.getD 0 default) = false ∧
    ((step current settleEvent).1.tasks.getD 1 default).id = "t" ∧
    "a" ∈ attestedInputs (step current settleEvent).1 ((step current settleEvent).1.tasks.getD 1 default)
      (Int64.ofNat (0 + 1)) ∧
    AttestedByAll (step current settleEvent).1 "a" := by
  obtain ⟨hN, ha, hne, hmem, hid, hd, hm, hU, h0, ht, hin⟩ := current_facts
  refine ⟨plant_elsewhere fun h => hne h.1, h0, hd, hm, ht, hin, ?_⟩
  have hpr : ((step current settleEvent).1.tasks.getD 0 default).pullRequestWork = false := by decide +kernel
  have hA := done_only_through_attestation current settleEvent hN ha _ hmem hd hm (by rw [hid]; exact hU)
  simp only [hpr, Bool.false_eq_true, ↓reduceIte] at hA
  rwa [hid] at hA

/-- info: 'Workflow.Faults.DoneOnStalePass.copy_keeps_passed' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms copy_keeps_passed
/-- info: 'Workflow.Faults.DoneOnStalePass.fires' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms fires
/-- info: 'Workflow.Faults.DoneOnStalePass.meets_no_head' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms meets_no_head
/--
info: 'Workflow.Faults.DoneOnStalePass.attester_head_accepts' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms attester_head_accepts
/-- info: 'Workflow.Faults.DoneOnStalePass.refuted' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refuted
/-- info: 'Workflow.Faults.DoneOnStalePass.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control
/-- info: 'Workflow.Faults.DoneOnStalePass.control_here' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control_here

end Workflow.Faults.DoneOnStalePass

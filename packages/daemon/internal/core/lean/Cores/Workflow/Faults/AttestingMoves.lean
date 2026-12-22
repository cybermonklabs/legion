import Cores.Workflow.Proofs

/-!
# An attesting plan's report that moves nothing, made to move its task

Four faulted steps, each `Workflow.step` except on one valid report of an attesting plan, which they take (the key
spent, `movedAt` the time) and then answer by moving every task one place on, emitting nothing:

- `heldMoves`: an implementer's completion with no pull request known yet, which is held (clause 19; LEGION's ruling
  of 2026-12-18 09:36Z: it is not refused, and it waits for a pull request at its own head);
- `stillMoves`: a tester's report with no verdict (clause 19);
- `stuckMoves`: a reviewer's approval of other code, a stuck round (clause 20);
- `deferMoves`: a reviewer's completion at the head GitHub reports conflicting, a deferred technical read
  (clause 21).

Each clause states no task moved before the attestations settle, and `SettleFacts` states what the settle may move: a
task waiting for its attestation or not implementing, and only by waiting or by an emitted end of its run or join. A
step that moves a task and emits nothing fails each.
-/

namespace Workflow.Faults.AttestingMoves

open Workflow Workflow.Witness

/-- `s` with the report taken and every task one place on, and no effect. -/
def moved (s : State) (r : Report) : State × List Effect :=
  ({ s with
      applied := putApplied s.applied { key := r.key, report := r.body }, movedAt := 200,
      tasks := s.tasks.map fun u => { u with «at» := u.«at» + 1 } }, [])

def heldPlan : State := { at_ 2 with attests := true, pullRequest := default }
def stillPlan : State := { at_ 3 with attests := true }
def stuckPlan : State := { reviewing { approved with head := "h1" } with attests := true }
def deferPlan : State := { conflicting with attests := true }

def heldMoves (s : State) (e : Event) : State × List Effect :=
  if s = heldPlan ∧ e = NewReport 200 implementer then moved s implementer else step s e
def stillMoves (s : State) (e : Event) : State × List Effect :=
  if s = stillPlan ∧ e = NewReport 200 (tester "") then moved s (tester "") else step s e
def stuckMoves (s : State) (e : Event) : State × List Effect :=
  if s = stuckPlan ∧ e = NewReport 200 reviewer then moved s reviewer else step s e
def deferMoves (s : State) (e : Event) : State × List Effect :=
  if s = deferPlan ∧ e = NewReport 200 reviewer then moved s reviewer else step s e

theorem getD_at_of_noTaskMoves {a b : List Task} (h : NoTaskMoves a b) (i : Nat) :
    (b.getD i default).«at» = (a.getD i default).«at» := by
  have h' := congrArg (fun m => (m[i]?).map fun p : String × Int64 × String × String × Int64 => p.2.1) h
  simp only [List.getElem?_map, Option.map_map] at h'
  simp only [List.getD_eq_getElem?_getD]
  cases hb : b[i]? <;> cases ha : a[i]? <;> simp_all [Function.comp]

/-- The cases: valid reports of each clause on a plan whose one task's id is distinct; `moved` moves its task on,
leaves it running and not waiting, and emits nothing. -/
theorem cases :
    (Valid stillPlan (tester "") ∧ ¬ LateReviewed stillPlan (tester "") ∧ StillAttest stillPlan 200 (tester "") ∧
      (stillPlan.tasks.map (·.id)).Nodup ∧
      ((moved stillPlan (tester "")).1.tasks.getD 0 default).«at» = (stillPlan.tasks.getD 0 default).«at» + 1 ∧
      (stillPlan.tasks.getD 0 default).«at» + 1 ≠ (stillPlan.tasks.getD 0 default).«at» ∧
      ((moved stillPlan (tester "")).1.tasks.getD 0 default).state ≠ TaskDone ∧
      ((moved stillPlan (tester "")).1.tasks.getD 0 default).wait ≠ WaitAttestation ∧
      ((moved stillPlan (tester "")).1.tasks.getD 0 default).wait ≠ WaitVerifying) ∧
    (Valid stuckPlan reviewer ∧ ¬ LateReviewed stuckPlan reviewer ∧ Case.stands stuckPlan reviewer = Reviewing ∧
      (reviewRound (takenSt stuckPlan 200 reviewer).s (reviewTask stuckPlan 200 reviewer)
        (completedRow stuckPlan 200 reviewer) 200).outcome = .roundStuck ∧
      (stuckPlan.tasks.map (·.id)).Nodup ∧
      ((moved stuckPlan reviewer).1.tasks.getD 0 default).«at» = (stuckPlan.tasks.getD 0 default).«at» + 1 ∧
      (stuckPlan.tasks.getD 0 default).«at» + 1 ≠ (stuckPlan.tasks.getD 0 default).«at» ∧
      ((moved stuckPlan reviewer).1.tasks.getD 0 default).state ≠ TaskDone ∧
      ((moved stuckPlan reviewer).1.tasks.getD 0 default).wait ≠ WaitAttestation ∧
      ((moved stuckPlan reviewer).1.tasks.getD 0 default).wait ≠ WaitVerifying) ∧
    (Valid deferPlan reviewer ∧ ¬ LateReviewed deferPlan reviewer ∧ DeferredRoundAttest deferPlan 200 reviewer ∧
      (deferPlan.tasks.map (·.id)).Nodup ∧
      ((moved deferPlan reviewer).1.tasks.getD 0 default).«at» = (deferPlan.tasks.getD 0 default).«at» + 1 ∧
      (deferPlan.tasks.getD 0 default).«at» + 1 ≠ (deferPlan.tasks.getD 0 default).«at» ∧
      ((moved deferPlan reviewer).1.tasks.getD 0 default).state ≠ TaskDone ∧
      ((moved deferPlan reviewer).1.tasks.getD 0 default).wait ≠ WaitAttestation ∧
      ((moved deferPlan reviewer).1.tasks.getD 0 default).wait ≠ WaitVerifying) := by
  decide +kernel

/-- The held case: an implementer's completion with no pull request known yet on an attesting plan is valid and moves
nothing (clause 19); `moved` moves its task on, leaves it running and not waiting, and emits nothing. -/
theorem held_case :
    Valid heldPlan implementer ∧ ¬ LateReviewed heldPlan implementer ∧ StillAttest heldPlan 200 implementer ∧
      (heldPlan.tasks.map (·.id)).Nodup ∧
      ((moved heldPlan implementer).1.tasks.getD 0 default).«at» = (heldPlan.tasks.getD 0 default).«at» + 1 ∧
      (heldPlan.tasks.getD 0 default).«at» + 1 ≠ (heldPlan.tasks.getD 0 default).«at» ∧
      ((moved heldPlan implementer).1.tasks.getD 0 default).state ≠ TaskDone ∧
      ((moved heldPlan implementer).1.tasks.getD 0 default).wait ≠ WaitAttestation ∧
      ((moved heldPlan implementer).1.tasks.getD 0 default).wait ≠ WaitVerifying := by
  decide +kernel

/-- What `SettleFacts` forbids: a task moved, not made done, not waiting, with no effect emitted. -/
theorem moved_breaks {s : State} {r : Report} {pre : Stepping} (hNT : NoTaskMoves s.tasks pre.s.tasks)
    (hF : SettleFacts pre (moved s r))
    (hat : ((moved s r).1.tasks.getD 0 default).«at» = (s.tasks.getD 0 default).«at» + 1)
    (hne : (s.tasks.getD 0 default).«at» + 1 ≠ (s.tasks.getD 0 default).«at»)
    (hst : ((moved s r).1.tasks.getD 0 default).state ≠ TaskDone)
    (hw : ((moved s r).1.tasks.getD 0 default).wait ≠ WaitAttestation)
    (hwv : ((moved s r).1.tasks.getD 0 default).wait ≠ WaitVerifying) : False := by
  obtain ⟨-, m, hm, hall⟩ := hF
  have hm0 : m = [] := (List.append_eq_nil_iff.mp hm.symm).2
  have hpre := getD_at_of_noTaskMoves hNT 0
  rcases hall 0 with h | h | ⟨-, h | ⟨f, hf, -⟩⟩ | hhold
  · have := congrArg Task.«at» h
    rw [hat, hpre] at this
    exact hne this
  · exact hst (by rw [h])
  · exact hw h
  · rw [hm0] at hf
    exact absurd hf (by simp)
  · exact hwv hhold.wait_eq

theorem refutes_held : ¬ ValidReportAdvances heldMoves := by
  intro h
  obtain ⟨hv, hnl, hs, hN, hat, hne, hst, hw, hwv⟩ := held_case
  obtain ⟨-, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, h19, -⟩ :=
    h.at heldPlan 200 implementer (by decide +kernel)
  obtain ⟨pre, -, -, -, -, -, hNT, -, hSF⟩ := h19 hv rfl hnl hs
  have hout : heldMoves heldPlan (NewReport 200 implementer) = moved heldPlan implementer := by
    simp only [heldMoves, and_self, ↓reduceIte]
  rw [hout] at hSF
  exact moved_breaks hNT (hSF hN) hat hne hst hw hwv

theorem refutes_still : ¬ ValidReportAdvances stillMoves := by
  intro h
  obtain ⟨⟨hv, hnl, hs, hN, hat, hne, hst, hw, hwv⟩, -, -⟩ := cases
  obtain ⟨-, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, h19, -⟩ :=
    h.at stillPlan 200 (tester "") (by decide +kernel)
  obtain ⟨pre, -, -, -, -, -, hNT, -, hSF⟩ := h19 hv rfl hnl hs
  have hout : stillMoves stillPlan (NewReport 200 (tester "")) = moved stillPlan (tester "") := by
    simp only [stillMoves, and_self, ↓reduceIte]
  rw [hout] at hSF
  exact moved_breaks hNT (hSF hN) hat hne hst hw hwv

theorem refutes_stuck : ¬ ValidReportAdvances stuckMoves := by
  intro h
  obtain ⟨-, ⟨hv, hnl, hR, hround, hN, hat, hne, hst, hw, hwv⟩, -⟩ := cases
  obtain ⟨-, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, h20, -⟩ :=
    h.at stuckPlan 200 reviewer (by decide +kernel)
  obtain ⟨pre, -, -, -, -, -, hNT, -, hSF⟩ := h20 hv rfl hnl hR hround
  have hout : stuckMoves stuckPlan (NewReport 200 reviewer) = moved stuckPlan reviewer := by
    simp only [stuckMoves, and_self, ↓reduceIte]
  rw [hout] at hSF
  exact moved_breaks hNT (hSF hN) hat hne hst hw hwv

theorem refutes_defer : ¬ ValidReportAdvances deferMoves := by
  intro h
  obtain ⟨-, -, ⟨hv, hnl, hd, hN, hat, hne, hst, hw, hwv⟩⟩ := cases
  obtain ⟨-, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, h21, -⟩ :=
    h.at deferPlan 200 reviewer (by decide +kernel)
  obtain ⟨pre, -, -, -, -, -, hNT, -, hSF⟩ := h21 hv rfl hnl hd
  have hout : deferMoves deferPlan (NewReport 200 reviewer) = moved deferPlan reviewer := by
    simp only [deferMoves, and_self, ↓reduceIte]
  rw [hout] at hSF
  exact moved_breaks hNT (hSF hN) hat hne hst hw hwv

/-- info: 'Workflow.Faults.AttestingMoves.refutes_held' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes_held
/-- info: 'Workflow.Faults.AttestingMoves.held_case' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms held_case
/-- info: 'Workflow.Faults.AttestingMoves.refutes_still' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes_still
/-- info: 'Workflow.Faults.AttestingMoves.refutes_stuck' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes_stuck
/-- info: 'Workflow.Faults.AttestingMoves.refutes_defer' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes_defer
/-- info: 'Workflow.Faults.AttestingMoves.cases' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms cases

end Workflow.Faults.AttestingMoves

import Cores.Workflow.OwnHeadRead
import Cores.Workflow.Rows.Inputs

/-!
# A head whose read lacks an input: its task returns, or stands as on main

LEGION's decisions of 2026-12-16 (INFRA-3570), after cybermonklabs/legion#9982: coverage is only what the read of a
task's own current head found, and a head cannot change, so a read that lacks an input says what that head will always
lack. At 22:36Z: a passed task whose own head's read lacks an input is not done; it returns to its last implementation
step by the return of a failed input, so its implementer brings the input in. At 22:53Z: a task that merges and waits
at the merge's gate with such a read has not merged; it returns the same way, and the gate opens only after a read of
its new head finds every input. At 22:42Z: a task whose own pull request merged outside Legion cannot be returned
(its work is on main), so the settle does not return it, and it holds no task that needs it nor the gate: it stands as
on main (`standsOnMain`), the issue reaches verifying, and the checks there raise the defect; the shell refuses such a
read's answer (tested in Go). On 2026-12-17 (the spec's R7 and R24 at v104 and v105): a task that merges and whose own
pull request merged to main stands as merged at its gate (`MergedGate.lean`), and a merge into another issue's branch
is no merge of the task's work, so such a task returns as one whose pull request did not merge. At 06:33Z: a passed
task that cannot be read, because its place has no run in the current generation, returns the same way through the
ordinary start (`unreadable`). At 08:05Z: so does such a task that merges and waits for attestation at the merge's
gate, and such a passed task that implements nothing is rejoined (`rejoinsUnread`, `rejoinAttester`), a second action
of the pass. On 2026-12-18 at 08:34Z (#10082): so is such a task that implements nothing, merges, and waits for
attestation at the merge's gate. `UnreadRules.lean` and `GateUnreadRules.lean` state those cases and that the pass is
otherwise as before.

- `returnLacking_spec`: the settle's last pass (`returnLacking`) returns each task `returnsLacking` names to its last
  implementation step, its count of returns raised, entered with its start owed or held; rejoins each task
  `rejoinsUnread` names (`RejoinedBy`); and leaves every other task as it was. `returnLacking_returns` is the
  statement over a pass (`ReturnsLacking`), which the copy's meets.
- `gate_shut_on_lacking`: off main, ordinary work needs an ancestry read that found every input. An existing pull
  request needs a nonempty current head equal to its passed head. Work on main still stands as merged at its gate
  (`MergedGate.lean`).
- `merged_outside_stands`: a passed task whose own pull request merged and whose own head's read lacks an input is not
  returned by the settle, is not made done by its finish, and holds no task (`inputsDone_holds_no_dependent`: every
  task that needs it reads its inputs as if it were done, and the gate's other tasks clause reads it as done).
-/

namespace Workflow

namespace LackingRules

open Rows OwnHeadRead SettleAttest

set_option linter.unusedSimpArgs false

/-! ## A read that found every input lacks none -/

/-- A loop whose every pass from `(none, ())` leaves with `some false` where `bad` names its element, and goes on with
`(none, ())` where it does not, ends with `(none, ())` where no element is bad. -/
theorem forIn_good {α : Type} (l : List α) (f : α → Option Bool × Unit → Id (ForInStep (Option Bool × Unit)))
    (bad : α → Bool)
    (hf : ∀ a ∈ l, f a (none, ()) =
      if bad a = true then pure (ForInStep.done (some false, ())) else pure (ForInStep.yield (none, ())))
    (hg : ∀ a ∈ l, bad a = false) :
    Id.run (forIn l ((none : Option Bool), ()) f) = (none, ()) := by
  induction l with
  | nil => rfl
  | cons x xs ih =>
    rw [List.forIn_cons, hf x List.mem_cons_self, hg x List.mem_cons_self]
    simp only [Bool.false_eq_true, ↓reduceIte]
    exact ih (fun a ha => hf a (List.mem_cons_of_mem _ ha)) (fun a ha => hg a (List.mem_cons_of_mem _ ha))

theorem joinedCurrent_of {tasks : List Task} {t : Task} (hr : (joinInputs tasks t).2 = true)
    (hi : ∀ i ∈ (joinInputs tasks t).1, t.joinedHead = i.head ∨ headOf t.joinedInputs i.key = i.head) :
    joinedCurrent tasks t = true := by
  unfold joinedCurrent
  generalize joinInputs tasks t = p at hr hi ⊢
  obtain ⟨inputs, ready⟩ := p
  dsimp only at hr hi
  subst hr
  simp only [Bool.not_true, Bool.false_eq_true, ↓reduceIte, Id.run_bind]
  rw [forIn_good inputs (fun i (_ : Option Bool × Unit) =>
      if (headOf t.joinedInputs i.key != i.head && t.joinedHead != i.head) = true then
        pure (ForInStep.done (some false, ()))
      else pure (ForInStep.yield (none, ())))
    (fun i => headOf t.joinedInputs i.key != i.head && t.joinedHead != i.head) (fun _ _ => rfl) (fun i hi' => by
      rcases hi i hi' with h | h
      · simp [h]
      · simp [h])]
  rfl

private theorem heldAttestationHeads_of_named {s : State} {t : Task}
    (h : ∀ a ∈ s.evidence, a.task ∈ implementationInputs s.tasks t → a.verdict = VerdictPass →
      reads s.tasks a.attester t.id = false → (taskOf s.tasks a.task).2 = true →
      (taskOf s.tasks a.task).1.passedHead = a.sourceHead → attestationNamed s.tasks a = true →
      t.joinedHead = a.readHead ∨ headOf t.joinedInputs (attestationKey a) = a.readHead) :
    heldAttestationHeads s t = true := by
  unfold heldAttestationHeads
  simp only [Id.run_bind]
  rw [forIn_good s.evidence (fun a (_ : Option Bool × Unit) =>
        if (!(implementationInputs s.tasks t).contains a.task || a.verdict != VerdictPass ||
            reads s.tasks a.attester t.id || !attestationNamed s.tasks a) = true then pure (ForInStep.yield (none, ()))
        else if (!(taskOf s.tasks a.task).2 || (taskOf s.tasks a.task).1.passedHead != a.sourceHead) = true then
          pure (ForInStep.yield (none, ()))
        else if (t.joinedHead != a.readHead &&
            headOf t.joinedInputs s!"attestation:{a.task}:{a.attester}:{a.position}" != a.readHead) = true then
          pure (ForInStep.done (some false, ()))
        else pure (ForInStep.yield (none, ())))
      (headBad s t) (fun a _ => by
        unfold headBad attestationKey
        generalize (!(implementationInputs s.tasks t).contains a.task || a.verdict != VerdictPass ||
          reads s.tasks a.attester t.id || !attestationNamed s.tasks a) = c1
        generalize (!(taskOf s.tasks a.task).2 || (taskOf s.tasks a.task).1.passedHead != a.sourceHead) = c2
        generalize (t.joinedHead != a.readHead &&
          headOf t.joinedInputs s!"attestation:{a.task}:{a.attester}:{a.position}" != a.readHead) = c3
        cases c1 <;> cases c2 <;> cases c3 <;> rfl) (fun a ha => by
        unfold headBad
        cases hn : attestationNamed s.tasks a
        · simp [hn]
        cases h1 : (implementationInputs s.tasks t).contains a.task
        · simp
        cases h2 : (a.verdict == VerdictPass)
        · simp [bne, h2]
        cases h3 : reads s.tasks a.attester t.id
        · cases h4 : (taskOf s.tasks a.task).2
          · simp [h4]
          cases h5 : ((taskOf s.tasks a.task).1.passedHead == a.sourceHead)
          · simp [bne, h5]
          rcases h a ha (List.contains_iff_mem.mp h1) (by simpa using h2) h3 h4 (by simpa using h5) hn with h6 | h6
          · simp [h6]
          · simp [h6]
        · simp [h3])]
  rfl

theorem heldAttestationHeads_of {s : State} {t : Task}
    (h : ∀ a ∈ s.evidence, a.task ∈ implementationInputs s.tasks t → a.verdict = VerdictPass →
      reads s.tasks a.attester t.id = false → (taskOf s.tasks a.task).2 = true →
      (taskOf s.tasks a.task).1.passedHead = a.sourceHead →
      t.joinedHead = a.readHead ∨ headOf t.joinedInputs (attestationKey a) = a.readHead) :
    heldAttestationHeads s t = true :=
  heldAttestationHeads_of_named fun a ha hi hp hr hf hh _ => h a ha hi hp hr hf hh

theorem containsAttestationHeads_of {s : State} {t : Task}
    (h : ∀ a ∈ s.evidence, a.task ∈ implementationInputs s.tasks t → a.verdict = VerdictPass →
      reads s.tasks a.attester t.id = false → (taskOf s.tasks a.task).2 = true →
      (taskOf s.tasks a.task).1.passedHead = a.sourceHead →
      t.joinedHead = a.readHead ∨ headOf t.joinedInputs (attestationKey a) = a.readHead) :
    containsAttestationHeads s t = true := by
  unfold containsAttestationHeads
  rw [heldAttestationHeads_of h, Bool.or_true]

/-- A task whose own head's read found every input its attesters need lacks none. -/
theorem readFound_not_lacking {s : State} {T : Task} (h : ReadFound s T) : readLacksInput s T = false := by
  obtain ⟨-, -, h3, h4, h5⟩ := h
  cases hi : implements T
  · simp [readLacksInput, hi]
  · have hj := joinedCurrent_of h3 h4
    have hc := heldAttestationHeads_of_named (h5 (by simp [hi]))
    simp [readLacksInput, hi, hj, containsAttestationHeads, hc]

/-! ## What the finish keeps -/

/-- The finish keeps the evidence, the tasks' views, and each task's id, needs and record. -/
theorem finishAttested_keeps_read (st : Stepping) :
    (finishAttested st).s.evidence = st.s.evidence ∧ (finishAttested st).s.tasks.map view = st.s.tasks.map view ∧
    ∀ j, ((finishAttested st).s.tasks.getD j default).id = (st.s.tasks.getD j default).id ∧
      ((finishAttested st).s.tasks.getD j default).needs = (st.s.tasks.getD j default).needs ∧
      ((finishAttested st).s.tasks.getD j default).joinedHead = (st.s.tasks.getD j default).joinedHead ∧
      ((finishAttested st).s.tasks.getD j default).joinedInputs = (st.s.tasks.getD j default).joinedInputs := by
  unfold finishAttested
  refine finishRounds_inv (fun x => x.s.evidence = st.s.evidence ∧ x.s.tasks.map view = st.s.tasks.map view ∧
    ∀ j, (x.s.tasks.getD j default).id = (st.s.tasks.getD j default).id ∧
      (x.s.tasks.getD j default).needs = (st.s.tasks.getD j default).needs ∧
      (x.s.tasks.getD j default).joinedHead = (st.s.tasks.getD j default).joinedHead ∧
      (x.s.tasks.getD j default).joinedInputs = (st.s.tasks.getD j default).joinedInputs) ?_ _ _
    ⟨rfl, rfl, fun _ => ⟨rfl, rfl, rfl, rfl⟩⟩
  rintro x ⟨he, hv, hf⟩
  obtain ⟨ht, -⟩ := SettleAttest.finishPass_tasks x
  have hev : (finishPass x).s.evidence = x.s.evidence := by
    have := congrArg State.evidence (keeps3_finishPass x)
    simpa using this
  refine ⟨hev.trans he, by rw [ht, map_view_finished, hv], fun j => ?_⟩
  by_cases hj : j < x.s.tasks.length
  · rw [ht, getD_map_task _ _ hj]
    obtain ⟨f1, f2, f3, f4⟩ := finished_fields x.s (x.s.tasks.getD j default)
    obtain ⟨g1, g2, g3, g4⟩ := hf j
    exact ⟨f1.trans g1, f2.trans g2, f3.trans g3, f4.trans g4⟩
  · have hlen : (finishPass x).s.tasks.length = x.s.tasks.length := by rw [ht, List.length_map]
    have hx : x.s.tasks.getD j default = default := by
      rw [List.getD_eq_getElem?_getD, List.getElem?_eq_none (by omega), Option.getD_none]
    have hy : (finishPass x).s.tasks.getD j default = default := by
      rw [List.getD_eq_getElem?_getD, List.getElem?_eq_none (by omega), Option.getD_none]
    have := hf j
    rw [hx] at this
    rw [hy]
    exact this

/-- A newly done ordinary task has a successful own-head read in the finish's output. -/
theorem finishAttested_reads_ordinary (st : Stepping) (j : Nat)
    (hd : ((finishAttested st).s.tasks.getD j default).state = TaskDone)
    (hp : (st.s.tasks.getD j default).state ≠ TaskDone)
    (hpr : (st.s.tasks.getD j default).pullRequestWork = false) :
    ReadFound (finishAttested st).s ((finishAttested st).s.tasks.getD j default) := by
  exact FinishedOnOwnHead.read (finishAttested_reads_own_head st j hd hp)
    ((finishAttested_pullRequestWork st j).trans hpr)

/-- The settle's finish makes no ordinary task done whose own head's read lacks an input. -/
theorem finishAttested_not_lacking (st : Stepping) (j : Nat)
    (hp : (st.s.tasks.getD j default).state ≠ TaskDone)
    (hpr : (st.s.tasks.getD j default).pullRequestWork = false)
    (hl : readLacksInput st.s (st.s.tasks.getD j default) = true) :
    ((finishAttested st).s.tasks.getD j default).state ≠ TaskDone := by
  intro hd
  obtain ⟨he, hv, hf⟩ := finishAttested_keeps_read st
  obtain ⟨f1, f2, f3, f4⟩ := hf j
  have hR := finishAttested_reads_ordinary st j hd hp hpr
  have hR' := ReadFound.congr hv he f1 f2 f3 f4 (view_eq (getD_view hv j)).2.2.1 hR
  rw [readFound_not_lacking hR'] at hl
  exact absurd hl (by decide)

/-! ## The merge's gate -/

/-- An open gate off main needs a read that lacks no input for ordinary work, or a nonempty current head equal
to the passed head for existing pull-request work. -/
theorem gate_shut_on_lacking (st : Stepping) (ti : Nat) (h : (mergeAttested st ti).1 = true)
    (hm : onMain ((finishAttested st).s.tasks.getD ti default) = false) :
    let T := (finishAttested st).s.tasks.getD ti default
    if T.pullRequestWork then T.pullHead ≠ "" ∧ T.passedHead = T.pullHead
    else readLacksInput (finishAttested st).s T = false := by
  have hg := ((gate_iff st ti).1 h).2
  dsimp only at hg ⊢
  by_cases hpr : ((finishAttested st).s.tasks.getD ti default).pullRequestWork = true
  · simpa [hm, hpr, PullRequestHeadCurrent] using hg
  · have hc : AttestationComplete (finishAttested st).s ((finishAttested st).s.tasks.getD ti default) := by
      simpa [hm, hpr] using hg
    simpa [hpr] using readFound_not_lacking (readFound_of_complete hc)

private def lackingMergeCase (prWork : Bool) (pullState : String) : Stepping :=
  let impl : LineStep := { default with phase := Implementing, role := Implementer, implements := true }
  let a : Task := { default with id := "a", line := [impl], «at» := 1, state := TaskDone, passedHead := "a1" }
  let m : Task :=
    { default with
      id := "m", «at» := 1, state := TaskRunning, wait := WaitAttestation,
      line := [impl, { default with phase := Merging, role := Merger }], needs := ["a"],
      joinedHead := "h2", joinedInputs := [{ key := "head:m", head := "h2" }],
      readComparedKnown := true, readCompared := [{ key := "a", head := "a1" }],
      pullState, pullHead := "h2", passedHead := "h2", pullRequestWork := prWork }
  { s := { default with attests := true, tasks := [a, m] }, effects := [], «at» := 100 }

/-- `m`'s ancestry read lacks `a@a1`. Off main, the ordinary gate shuts and the existing pull request at its own
passed head gets through. -/
theorem gate_lacking_existing_pull_request :
    let ordinary := lackingMergeCase false PullRequestOpen
    let existing := lackingMergeCase true PullRequestOpen
    let postOrdinary := (finishAttested ordinary).s
    let postExisting := (finishAttested existing).s
    readLacksInput postOrdinary (postOrdinary.tasks.getD 1 default) = true ∧
    readLacksInput postExisting (postExisting.tasks.getD 1 default) = true ∧
    onMain (postExisting.tasks.getD 1 default) = false ∧
    (mergeAttested ordinary 1).1 = false ∧ (mergeAttested existing 1).1 = true := by
  decide +kernel

private def lackingMergedCase (prWork : Bool) : Stepping :=
  let st := lackingMergeCase prWork PullRequestMerged
  { st with s.tasks := st.s.tasks.set 1 { st.s.tasks.getD 1 default with state := TaskPassed, wait := "" } }

/-- A merged pull-request task finishes despite a lacking ancestry read; ordinary work with that read stays passed. -/
theorem merged_lacking_existing_pull_request :
    readLacksInput (lackingMergedCase false).s ((lackingMergedCase false).s.tasks.getD 1 default) = true ∧
    readLacksInput (lackingMergedCase true).s ((lackingMergedCase true).s.tasks.getD 1 default) = true ∧
    ((finishAttested (lackingMergedCase false)).s.tasks.getD 1 default).state = TaskPassed ∧
    ((finishAttested (lackingMergedCase true)).s.tasks.getD 1 default).state = TaskDone := by
  decide +kernel

/-! ## The settle's last pass -/

/-- `Contract` reads each task's id and line alone. -/
theorem contract_congr {a b : State} (hc : Contract a) (hl : b.tasks.length = a.tasks.length)
    (h : ∀ j < a.tasks.length, (b.tasks.getD j default).id = (a.tasks.getD j default).id ∧
      (b.tasks.getD j default).line = (a.tasks.getD j default).line) :
    Contract b ∧ b.tasks.map (·.id) = a.tasks.map (·.id) := by
  obtain ⟨hnd, hsteps, hN⟩ := hc
  have hids : b.tasks.map (·.id) = a.tasks.map (·.id) :=
    ids_of_getD hl fun j hj => (h j hj).1
  refine ⟨⟨by rw [hids]; exact hnd, fun u hu => ?_, fun u hu => ?_⟩, hids⟩
  · obtain ⟨j, hj, rfl⟩ := List.getElem_of_mem hu
    have hj' : j < a.tasks.length := by omega
    have hline := (h j hj').2
    simp only [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hj, List.getElem?_eq_getElem hj',
      Option.getD_some] at hline
    intro step hs himp
    exact hsteps a.tasks[j] (List.getElem_mem hj') step (hline ▸ hs) himp
  · obtain ⟨j, hj, rfl⟩ := List.getElem_of_mem hu
    have hj' : j < a.tasks.length := by omega
    have hline := (h j hj').2
    simp only [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hj, List.getElem?_eq_getElem hj',
      Option.getD_some] at hline
    rw [hline]
    exact hN a.tasks[j] (List.getElem_mem hj')

/-- Each task the settle's last pass returns implements: each of its cases reads it (`readLacksInput`, and `implements`
beside `unreadable`). -/
theorem implements_of_returnsLacking {s : State} {t : Task} (h : returnsLacking s t = true) : implements t = true := by
  cases hi : implements t
  · have hl : readLacksInput s t = false := by
      unfold readLacksInput
      simp [hi]
    unfold returnsLacking at h
    simp [hl, hi] at h
  · rfl

/-- The settle's last pass rejoins only integration tasks. -/
theorem ownsWork_of_rejoinsUnread {s : State} {t : Task} (h : rejoinsUnread s t = true) : ownsWork t = false := by
  cases hw : ownsWork t
  · rfl
  · unfold rejoinsUnread at h
    simp [hw] at h

/-- Each task the settle's last pass rejoins implements nothing. -/
theorem not_implements_of_rejoinsUnread {s : State} {t : Task} (h : rejoinsUnread s t = true) :
    implements t = false := by
  cases hi : implements t
  · rfl
  · have hw := ownsWork_of_rejoinsUnread h
    simp [ownsWork, hi] at hw

/-- `Y` is `X` returned by the settle's last pass: at its last implementation step, its count of returns raised, on
its line (`Returned`), entered there with its passed head (`InputEntered`), its start owed or held. -/
def ReturnedBy (st out : Stepping) (X Y : Task) : Prop :=
  Returned X Y ∧ Rows.starts X.id st < Rows.starts X.id out ∧ InputEntered X Y

/-- `Y` is `X` rejoined by the settle's last pass (`rejoinAttester`, LEGION's decision of 2026-12-17 08:05Z): where its
first attesting place is on its line, back there, running, waiting for the join of its next attempt, its Pass and
JoinAttempt raised (`Rejoined`); else as it was. -/
def RejoinedBy (X Y : Task) : Prop :=
  ((stepAt X (firstAttesting X)).2 = true → Y = Rejoined X) ∧ ((stepAt X (firstAttesting X)).2 = false → Y = X)

/-- The rejoin of the integration task at `n`, where no task verifies: only index `n` is written (`RejoinedBy`),
and no start is removed. -/
theorem rejoinAttester_spec (x : Stepping) (n : Nat) (hn : n < x.s.tasks.length)
    (hown : ownsWork (x.s.tasks.getD n default) = false) (hv : aTaskVerifies x.s.tasks = false) :
    (rejoinAttester x n).s.tasks.length = x.s.tasks.length ∧
    (∀ j, j ≠ n → (rejoinAttester x n).s.tasks.getD j default = x.s.tasks.getD j default) ∧
    RejoinedBy (x.s.tasks.getD n default) ((rejoinAttester x n).s.tasks.getD n default) ∧
    ∀ i, Rows.starts i x ≤ Rows.starts i (rejoinAttester x n) := by
  by_cases hok : (stepAt (x.s.tasks.getD n default) (firstAttesting (x.s.tasks.getD n default))).2 = true
  · rw [rejoin_full x n hown hok]
    refine ⟨by simp [rejoinedFrom, hv], fun j hj => ?_, ⟨fun _ => ?_, fun h => absurd hok (by rw [h]; decide)⟩,
      fun i => ?_⟩
    · simp [rejoinedFrom, hv, List.getD_eq_getElem?_getD, List.getElem?_set_ne (Ne.symm hj)]
    · simp [rejoinedFrom, hv, List.getD_eq_getElem?_getD, hn]
    · simp only [rejoinedFrom, hv, Bool.false_eq_true, ↓reduceIte, Rows.starts, Rows.count, List.countP_append]
      omega
  · rw [rejoin_noop x n (Bool.eq_false_iff.mpr hok)]
    exact ⟨rfl, fun _ _ => rfl, ⟨fun h => absurd h hok, fun _ => rfl⟩, fun _ => Nat.le_refl _⟩

/-- What the settle's last pass leaves, for a state whose tasks keep the rows' contract: where no task verifies, each
task it returns (`returnsLacking`: its own head's read lacks an input, or it implements and cannot be read in the
current generation, passed or at the merge's gate) stands returned to its last implementation step, its start owed or
held; each task it rejoins (`rejoinsUnread`: a task that implements nothing and cannot be read, passed, LEGION's
decision of 2026-12-17 08:05Z, or waiting for attestation at the merge's gate, 2026-12-18 08:34Z) stands rejoined
(`RejoinedBy`); every other task is as it was, also while a task verifies; no start is removed. While a task verifies
the pass returns and rejoins nothing (`SettleAttest.returnLacking_verifying`, LEGION's rule). -/
theorem returnLacking_spec (st : Stepping) (hc : Contract st.s) :
    let out := returnLacking st
    out.s.tasks.length = st.s.tasks.length ∧
    (∀ j < st.s.tasks.length,
      (returnsLacking st.s (st.s.tasks.getD j default) = true → aTaskVerifies st.s.tasks = false →
        ReturnedBy st out (st.s.tasks.getD j default) (out.s.tasks.getD j default)) ∧
      (rejoinsUnread st.s (st.s.tasks.getD j default) = true → aTaskVerifies st.s.tasks = false →
        RejoinedBy (st.s.tasks.getD j default) (out.s.tasks.getD j default)) ∧
      (returnsLacking st.s (st.s.tasks.getD j default) = false →
        rejoinsUnread st.s (st.s.tasks.getD j default) = false →
        out.s.tasks.getD j default = st.s.tasks.getD j default)) ∧
    ∀ i, Rows.starts i st ≤ Rows.starts i out := by
  dsimp only
  cases hv : aTaskVerifies st.s.tasks
  case true =>
    obtain ⟨L, hL, -, hids, hall, hframe⟩ := returnLacking_verifying st hc.1 hv
    rw [hL]
    refine ⟨by simpa using congrArg List.length hids, fun j hj => ⟨fun _ h => absurd h (by decide),
      fun _ h => absurd h (by decide), fun hr hu => (hall j hj).2.2 hr hu⟩, fun i => ?_⟩
    simp only [Rows.starts, Rows.count, hframe.1, List.countP_append]
    omega
  have hnd := hc.1
  let X := fun j => st.s.tasks.getD j default
  let P : Nat → Stepping → Prop := fun n x =>
    Contract x.s ∧ x.s.tasks.map (·.id) = st.s.tasks.map (·.id) ∧
    (∀ j < st.s.tasks.length,
      (j < n → returnsLacking st.s (X j) = true → ReturnedBy st x (X j) (x.s.tasks.getD j default)) ∧
      (j < n → rejoinsUnread st.s (X j) = true → RejoinedBy (X j) (x.s.tasks.getD j default)) ∧
      (¬ (j < n ∧ (returnsLacking st.s (X j) = true ∨ rejoinsUnread st.s (X j) = true)) →
        x.s.tasks.getD j default = X j)) ∧
    ∀ i, Rows.starts i st ≤ Rows.starts i x
  have hfin : ∀ x, P st.s.tasks.length x →
      x.s.tasks.length = st.s.tasks.length ∧
      (∀ j < st.s.tasks.length,
        (returnsLacking st.s (X j) = true → false = false → ReturnedBy st x (X j) (x.s.tasks.getD j default)) ∧
        (rejoinsUnread st.s (X j) = true → false = false → RejoinedBy (X j) (x.s.tasks.getD j default)) ∧
        (returnsLacking st.s (X j) = false → rejoinsUnread st.s (X j) = false → x.s.tasks.getD j default = X j)) ∧
      ∀ i, Rows.starts i st ≤ Rows.starts i x := by
    rintro x ⟨-, hids, hall, hst⟩
    refine ⟨by simpa using congrArg List.length hids, fun j hj => ⟨fun hr _ => (hall j hj).1 hj hr,
      fun hu _ => (hall j hj).2.1 hj hu, fun hr hu => (hall j hj).2.2 (by simp [hr, hu])⟩, hst⟩
  rw [returnLacking_eq]
  split
  · rename_i hg
    simp only [Bool.or_eq_true, Bool.not_eq_true'] at hg
    refine ⟨rfl, fun j hj => ⟨fun hr _ => ?_, fun hu _ => ?_, fun _ _ => rfl⟩, fun _ => Nat.le_refl _⟩
    · exfalso
      unfold returnsLacking at hr
      rcases hg with hg | hg <;> simp [hg] at hr
    · exfalso
      unfold rejoinsUnread at hu
      rcases hg with hg | hg <;> simp [hg] at hu
  · refine hfin _ (SettleFrame.forIn_pos st.s.tasks st _ P ⟨hc, rfl, fun j _ => ⟨fun h => absurd h (Nat.not_lt_zero _),
      fun h => absurd h (Nat.not_lt_zero _), fun _ => rfl⟩, fun _ => Nat.le_refl _⟩ ?_)
    intro n hn x hx
    refine ⟨lackingStep st.s (st.s.tasks.getD n default) x, rfl, ?_⟩
    obtain ⟨hcx, hids, hall, hst⟩ := hx
    have hlenx : x.s.tasks.length = st.s.tasks.length := by simpa using congrArg List.length hids
    have hxn : x.s.tasks.getD n default = X n := (hall n hn).2.2 (by omega)
    have hidn : (x.s.tasks.getD n default).id = (st.s.tasks.getD n default).id := by rw [hxn]
    have hkk : (taskIndex x.s.tasks (st.s.tasks.getD n default).id).1 = n := by
      rw [← hidn]
      exact taskIndex_nodup hcx.1 (by omega)
    have hlt : lackingTask x (st.s.tasks.getD n default) = X n := by
      show x.s.tasks.getD (taskIndex x.s.tasks (st.s.tasks.getD n default).id).1 default = X n
      rw [hkk, hxn]
    by_cases hr : returnsLacking st.s (X n) = true
    · -- the pass returns the task at `n`
      have himp : implements (X n) = true := implements_of_returnsLacking hr
      have hXmem : X n ∈ st.s.tasks := getD_mem hn
      have h0 : lastImplementation (X n) ≠ 0 := (lastImplementation_spec (X n) (hc.2.2 _ hXmem)).2 himp
      have hstep := (lastImplementation_spec (X n) (hc.2.2 _ hXmem)).1 h0
      obtain ⟨ha, hrr, hm⟩ := hc.2.1 _ hXmem _ (mem_of_stepAt hstep.2) hstep.2
      have hguard : (returnsLacking st.s (st.s.tasks.getD n default) &&
          lastImplementation (lackingTask x (st.s.tasks.getD n default)) != 0) = true := by
        rw [hlt]
        simp only [Bool.and_eq_true, bne_iff_ne, ne_eq]
        exact ⟨hr, h0⟩
      have hstepEq : lackingStep st.s (st.s.tasks.getD n default) x =
          returnInput x (st.s.tasks.getD n default).id (lastImplementation (X n))
            (lackingWhy st.s (st.s.tasks.getD n default) (X n)) default := by
        unfold lackingStep
        simp only [hguard, hv, Bool.false_eq_true, ↓reduceIte]
        rw [← returnInput_moved, hlt]
        show returnInput x _ (lastImplementation (x.s.tasks.getD (taskIndex x.s.tasks _).1 default)) _ default = _
        rw [hkk, hxn]
      rw [hstepEq]
      obtain ⟨hlen', hothers, hkey, hstl, hge, hent⟩ := returnInput_spec x (st.s.tasks.getD n default).id
        (lastImplementation (X n)) (lackingWhy st.s (st.s.tasks.getD n default) (X n)) default n hkk (by omega) hidn
        (by rw [hxn]; exact ha) (by rw [hxn]; exact hrr) (by rw [hxn]; exact hm)
      rw [hxn] at hkey hent
      have hkeyR : Returned (X n) ((returnInput x (st.s.tasks.getD n default).id (lastImplementation (X n))
          (lackingWhy st.s (st.s.tasks.getD n default) (X n)) default).s.tasks.getD n default) := hkey
      generalize returnInput x (st.s.tasks.getD n default).id (lastImplementation (X n))
        (lackingWhy st.s (st.s.tasks.getD n default) (X n)) default = y at hlen' hothers hkeyR hstl hge hent ⊢
      have hyx : ∀ j, j ≠ n → y.s.tasks.getD j default = x.s.tasks.getD j default := hothers
      have hcy := contract_congr hcx hlen' fun j hj => by
        by_cases hjn : j = n
        · subst hjn
          have hk : key (y.s.tasks.getD j default) = ((X j).id, lastImplementation (X j), (X j).pass + 1, (X j).line) :=
            hkeyR
          simp only [key, Prod.mk.injEq] at hk
          rw [hxn]
          exact ⟨hk.1, hk.2.2.2⟩
        · rw [hyx j hjn]
          exact ⟨rfl, rfl⟩
      refine ⟨hcy.1, hcy.2.trans hids, fun j hj => ⟨fun hjn hrj => ?_, fun hjn huj => ?_, fun hnot => ?_⟩,
        fun i => Nat.le_trans (hst i) (hge i)⟩
      · by_cases hjn' : j = n
        · subst hjn'
          refine ⟨hkeyR, ?_, hent⟩
          have h1 := hst (X j).id
          have h2 : Rows.starts (X j).id x < Rows.starts (X j).id y := by
            rw [← hidn] at hstl
            rw [hxn] at hstl
            exact hstl
          omega
        · obtain ⟨r1, r2, r3⟩ := (hall j hj).1 (by omega) hrj
          rw [hyx j hjn']
          exact ⟨r1, Nat.lt_of_lt_of_le r2 (hge _), r3⟩
      · by_cases hjn' : j = n
        · subst hjn'
          rw [not_implements_of_rejoinsUnread huj] at himp
          exact absurd himp (by decide)
        · rw [hyx j hjn']
          exact (hall j hj).2.1 (by omega) huj
      · by_cases hjn' : j = n
        · subst hjn'
          exact absurd ⟨Nat.lt_succ_self _, Or.inl hr⟩ hnot
        · rw [hyx j hjn']
          exact (hall j hj).2.2 fun ⟨h1, h2⟩ => hnot ⟨by omega, h2⟩
    · have hr' : returnsLacking st.s (st.s.tasks.getD n default) = false := Bool.eq_false_iff.mpr hr
      have hguard : (returnsLacking st.s (st.s.tasks.getD n default) &&
          lastImplementation (lackingTask x (st.s.tasks.getD n default)) != 0) = false := by
        rw [hr', Bool.false_and]
      by_cases hq : (rejoinsUnread st.s (X n) && !(X n).line.isEmpty) = true
      · have hu : rejoinsUnread st.s (X n) = true := by
          simp only [Bool.and_eq_true] at hq
          exact hq.1
        have hown : ownsWork (X n) = false := ownsWork_of_rejoinsUnread hu
        have hq' : (rejoinsUnread st.s (st.s.tasks.getD n default) &&
            !(lackingTask x (st.s.tasks.getD n default)).line.isEmpty) = true := by
          rw [hlt]
          exact hq
        have hstepEq : lackingStep st.s (st.s.tasks.getD n default) x = rejoinAttester x n := by
          unfold lackingStep
          simp only [hguard, hq', Bool.false_eq_true, ↓reduceIte]
          rw [hkk]
        rw [hstepEq]
        have hvx : aTaskVerifies x.s.tasks = false := by
          have hv0 : aTaskVerifies st.s.tasks = false := hv
          refine Rows.aTaskVerifies_of_each hlenx hv0 fun j hj => ?_
          by_cases hc : j < n ∧ (returnsLacking st.s (X j) = true ∨ rejoinsUnread st.s (X j) = true)
          · rcases hc.2 with hr' | hu''
            · right
              obtain ⟨-, -, -, hs, -⟩ := (hall j hj).1 hc.1 hr'
              rcases hs with hs | hs <;> rw [hs] <;> decide
            · obtain ⟨h1, h2⟩ := (hall j hj).2.1 hc.1 hu''
              cases hok : (stepAt (X j) (firstAttesting (X j))).2
              · left
                exact h2 hok
              · right
                rw [h1 hok]
                show TaskRunning ≠ TaskVerifying
                decide
          · left
            exact (hall j hj).2.2 hc
        obtain ⟨hlen', hothers, hrej, hge⟩ := rejoinAttester_spec x n (by omega) (by rw [hxn]; exact hown) hvx
        rw [hxn] at hrej
        generalize rejoinAttester x n = y at hlen' hothers hrej hge ⊢
        have hcy := contract_congr hcx hlen' fun j hj => by
          by_cases hjn : j = n
          · subst hjn
            obtain ⟨h1, h2⟩ := hrej
            rw [hxn]
            cases hok : (stepAt (X j) (firstAttesting (X j))).2
            · rw [h2 hok]
              exact ⟨rfl, rfl⟩
            · rw [h1 hok]
              exact ⟨rfl, rfl⟩
          · rw [hothers j hjn]
            exact ⟨rfl, rfl⟩
        refine ⟨hcy.1, hcy.2.trans hids, fun j hj => ⟨fun hjn hrj => ?_, fun hjn huj => ?_, fun hnot => ?_⟩,
          fun i => Nat.le_trans (hst i) (hge i)⟩
        · by_cases hjn' : j = n
          · subst hjn'
            exact absurd hrj hr
          · obtain ⟨r1, r2, r3⟩ := (hall j hj).1 (by omega) hrj
            rw [hothers j hjn']
            exact ⟨r1, Nat.lt_of_lt_of_le r2 (hge _), r3⟩
        · by_cases hjn' : j = n
          · subst hjn'
            exact hrej
          · rw [hothers j hjn']
            exact (hall j hj).2.1 (by omega) huj
        · by_cases hjn' : j = n
          · subst hjn'
            exact absurd ⟨Nat.lt_succ_self _, Or.inr hu⟩ hnot
          · rw [hothers j hjn']
            exact (hall j hj).2.2 fun ⟨h1, h2⟩ => hnot ⟨by omega, h2⟩
      · -- With no rejoinable line, the pass may ask a forward read; it writes no task and removes no start.
        have hq' : (rejoinsUnread st.s (st.s.tasks.getD n default) &&
            !(lackingTask x (st.s.tasks.getD n default)).line.isEmpty) = false := by
          rw [hlt]
          exact Bool.eq_false_iff.mpr hq
        have hstepEq : ∃ y, lackingStep st.s (st.s.tasks.getD n default) x = y ∧ y.s.tasks = x.s.tasks ∧
            (∀ i, Rows.starts i x ≤ Rows.starts i y) := by
          unfold lackingStep
          simp only [hguard, hq', Bool.false_eq_true, ↓reduceIte]
          split
          · refine ⟨_, rfl, readForward_tasks _ _ _, fun i => ?_⟩
            rcases readForward_eq x (st.s.tasks.getD n default) (forwardWaits st.s (st.s.tasks.getD n default)).1 with
              e | ⟨f, e, -⟩ <;> rw [e]
            · exact Nat.le_refl _
            · simp only [Rows.starts, Rows.count, emit, List.countP_append]
              omega
          · exact ⟨x, rfl, rfl, fun _ => Nat.le_refl _⟩
        obtain ⟨y, hy, hyt, hys⟩ := hstepEq
        rw [hy]
        have hgy : ∀ j, y.s.tasks.getD j default = x.s.tasks.getD j default := fun j => by rw [hyt]
        have hcy := contract_congr (b := y.s) hcx (by rw [hyt]) fun j _ => by rw [hgy]; exact ⟨rfl, rfl⟩
        refine ⟨hcy.1, hcy.2.trans hids, fun j hj => ⟨fun hjn hrj => ?_, fun hjn huj => ?_, fun hnot => ?_⟩,
          fun i => Nat.le_trans (hst i) (hys i)⟩
        · rw [hgy]
          by_cases hjn' : j = n
          · subst hjn'; exact absurd hrj hr
          · obtain ⟨h1, h2, h3⟩ := (hall j hj).1 (by omega) hrj
            exact ⟨h1, Nat.lt_of_lt_of_le h2 (hys _), h3⟩
        · rw [hgy]
          by_cases hjn' : j = n
          · subst hjn'
            have hl : (X j).line = [] := by
              cases hline : (X j).line with
              | nil => simp [hline]
              | cons a as =>
                exfalso
                apply hq
                simp [huj, hline]
            have hok : (stepAt (X j) (firstAttesting (X j))).2 = false := stepAt_nil hl
            rw [hxn]
            exact ⟨fun h => by rw [hok] at h; contradiction, fun _ => rfl⟩
          · exact (hall j hj).2.1 (by omega) huj
        · rw [hgy]
          by_cases hjn' : j = n
          · subst hjn'; exact hxn
          · exact (hall j hj).2.2 fun ⟨h1, h2⟩ => hnot ⟨by omega, h2⟩

/-- The statement over a settle pass `pass` (the copy's `returnLacking`, or a planted one): from every stepping whose
tasks keep the rows' contract and none of which verifies, each task the pass's return cases name (`returnsLacking`: its
own pull request did not merge to main, it passed or waits for attestation at the merge's gate, and its own head's read
lacks an input, or it implements and no run of it at its place stands in the current generation, LEGION's decisions of
2026-12-17 06:33Z and 08:05Z) is returned to its last implementation step, its start owed or held: no such task is left
neither done nor returned. While a task verifies the pass returns nothing (`HeldRecorded`). -/
def ReturnsLacking (pass : Stepping → Stepping) : Prop :=
  ∀ st : Stepping, Contract st.s → aTaskVerifies st.s.tasks = false → ∀ j < st.s.tasks.length,
    returnsLacking st.s (st.s.tasks.getD j default) = true →
    ReturnedBy st (pass st) (st.s.tasks.getD j default) ((pass st).s.tasks.getD j default)

/-- The copy's settle returns each task whose own head's read lacks an input, and each task that implements and that
it cannot read, passed or at the merge's gate, where no task verifies. -/
theorem returnLacking_returns : ReturnsLacking returnLacking := fun st hc hv j hj hr =>
  ((returnLacking_spec st hc).2.1 j hj).1 hr hv

/-- The companion while a task verifies (LEGION's rule), over a settle pass: from every stepping whose tasks
keep the rows' contract and a task of which verifies, each task the pass's return cases name stays where it stands and
records the verifying it waits for (`verifyingHeld`): it is neither returned nor held with no wait to read. -/
def HeldRecorded (pass : Stepping → Stepping) : Prop :=
  ∀ st : Stepping, Contract st.s → aTaskVerifies st.s.tasks = true → ∀ j < st.s.tasks.length,
    returnsLacking st.s (st.s.tasks.getD j default) = true →
    (pass st).s.tasks.getD j default = verifyingHeld (st.s.tasks.getD j default)

/-- The copy's settle holds each task its return cases name while a task verifies, the task's wait recorded. -/
theorem returnLacking_holds : HeldRecorded returnLacking := by
  intro st hc hv j hj hr
  obtain ⟨L, hL, -, -, hall, -⟩ := returnLacking_verifying st hc.1 hv
  rw [hL]
  have h0 : lastImplementation (st.s.tasks.getD j default) ≠ 0 :=
    (lastImplementation_spec _ (hc.2.2 _ (getD_mem hj))).2 (implements_of_returnsLacking hr)
  exact (hall j hj).1 hr h0

/-- While a task verifies, an integration task with an attesting step to go back to stays where it stands and
records the verifying it waits for (`verifyingHeld`). -/
def RejoinRecordsHold (rj : Stepping → Nat → Stepping) : Prop :=
  ∀ x n, n < x.s.tasks.length → aTaskVerifies x.s.tasks = true → ownsWork (x.s.tasks.getD n default) = false →
    (stepAt (x.s.tasks.getD n default) (firstAttesting (x.s.tasks.getD n default))).2 = true →
    (rj x n).s.tasks.getD n default = verifyingHeld (x.s.tasks.getD n default)

/-- The copy's rejoin holds such a task while a task verifies, its wait recorded. -/
theorem rejoinAttester_records : RejoinRecordsHold rejoinAttester := by
  intro x n hn hv hown hok
  show (rejoinAttester x n).s.tasks.getD n default = _
  rw [rejoin_verifying x n hown hok hv]
  exact waitVerifying_getD_self x n hn

private def rejoinVerifyingCase (prWork : Bool) : Stepping :=
  let r : Task :=
    { default with
      id := "r", «at» := 1, state := TaskRunning, wait := WaitAttestation,
      line := [{ default with phase := Reviewing, role := Reviewer, attests := true }],
      pullState := PullRequestOpen, pullHead := "h2", pullRequestWork := prWork }
  let m : Task := { default with id := "m", state := TaskVerifying }
  { s := { default with attests := true, tasks := [r, m] }, effects := [], «at» := 100 }

/-- The rejoin records the verifying hold only for the integration task. -/
theorem rejoin_attester_verifying_ownership :
    ((rejoinAttester (rejoinVerifyingCase false) 0).s.tasks.getD 0 default).wait = WaitVerifying ∧
    ((rejoinAttester (rejoinVerifyingCase true) 0).s.tasks.getD 0 default).wait = WaitAttestation := by
  decide +kernel

/-! ## A task whose own pull request merged -/

/-- A task that stands as on main holds no task that needs it nor the merge's gate. -/
theorem inputDone_of_standsOnMain {X : Task} (h : standsOnMain X = true) : inputDone X = true := by
  unfold inputDone
  simp [h]

/-- The statement over a reading of a task's inputs `fn` (the copy's `inputsDone`, or a planted one): a task that stands
as on main holds no task: each task reads its inputs as if it were done. -/
def HoldsNoDependent (fn : List Task → Task → Bool) : Prop :=
  ∀ (ts : List Task) (j : Nat) (u : Task), j < ts.length → standsOnMain (ts.getD j default) = true →
    fn (ts.set j { ts.getD j default with state := TaskDone }) u = fn ts u

theorem inputsDone_holds_no_dependent : HoldsNoDependent inputsDone := by
  intro ts j u hj hs
  have hids : (ts.set j { ts.getD j default with state := TaskDone }).map (·.id) = ts.map (·.id) := by
    refine ids_of_getD (by simp) fun k hk => ?_
    by_cases hkj : k = j
    · subst hkj
      rw [List.getD_eq_getElem?_getD, List.getElem?_set_self hk, Option.getD_some]
    · rw [List.getD_eq_getElem?_getD, List.getElem?_set_ne (Ne.symm hkj), ← List.getD_eq_getElem?_getD]
  unfold inputsDone
  congr 1
  funext id
  unfold taskOf
  rw [taskIndex_ids hids id]
  generalize taskIndex ts id = p
  obtain ⟨i, ok⟩ := p
  cases ok
  · rfl
  · simp only [↓reduceIte, Bool.true_and]
    by_cases hij : i = j
    · subst hij
      rw [inputDone_of_standsOnMain hs, List.getD_eq_getElem?_getD, List.getElem?_set_self hj, Option.getD_some]
      unfold inputDone isDone
      simp
    · rw [List.getD_eq_getElem?_getD, List.getElem?_set_ne (Ne.symm hij), ← List.getD_eq_getElem?_getD]

/-- A passed task whose own pull request merged to main, outside Legion or not, and whose own head's read lacks an
input: the settle does not return it, its finish does not make it done, and it holds no task (LEGION's decision of
2026-12-16 22:42Z): it counts for the merge's gate as done (`inputDone`), and every task reads its inputs as if it were
done. The issue reaches verifying, whose checks raise the defect. -/
theorem merged_outside_stands (st : Stepping) (hc : Contract st.s) (j : Nat) (hj : j < st.s.tasks.length)
    (hp : (st.s.tasks.getD j default).state = TaskPassed)
    (hm : onMain (st.s.tasks.getD j default) = true)
    (hl : readLacksInput st.s (st.s.tasks.getD j default) = true) :
    (returnLacking st).s.tasks.getD j default = st.s.tasks.getD j default ∧
    ((finishAttested st).s.tasks.getD j default).state ≠ TaskDone ∧
    inputDone (st.s.tasks.getD j default) = true ∧
    ∀ u, inputsDone (st.s.tasks.set j { st.s.tasks.getD j default with state := TaskDone }) u =
      inputsDone st.s.tasks u := by
  have hr : returnsLacking st.s (st.s.tasks.getD j default) = false := by
    unfold returnsLacking
    rw [hm]
    simp
  have hu : rejoinsUnread st.s (st.s.tasks.getD j default) = false := by
    unfold rejoinsUnread
    rw [hm]
    simp
  have hs : standsOnMain (st.s.tasks.getD j default) = true := by
    unfold standsOnMain stepsPassed
    rw [hp, hm]
    simp
  refine ⟨((returnLacking_spec st hc).2.1 j hj).2.2 hr hu, finishAttested_not_lacking st j (by rw [hp]; decide) hl,
    inputDone_of_standsOnMain hs, fun u => inputsDone_holds_no_dependent st.s.tasks j u hj hs⟩

/-- info: 'Workflow.LackingRules.returnLacking_spec' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms returnLacking_spec
/-- info: 'Workflow.LackingRules.returnLacking_returns' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms returnLacking_returns
/-- info: 'Workflow.LackingRules.returnLacking_holds' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms returnLacking_holds
/-- info: 'Workflow.LackingRules.rejoinAttester_records' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms rejoinAttester_records
/-- info: 'Workflow.LackingRules.gate_shut_on_lacking' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms gate_shut_on_lacking
/--
info: 'Workflow.LackingRules.inputsDone_holds_no_dependent' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms inputsDone_holds_no_dependent
/-- info: 'Workflow.LackingRules.merged_outside_stands' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms merged_outside_stands

end LackingRules

end Workflow

import Cores.Workflow.LackingTold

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
otherwise as before. So is such a task whose standing read lacks an attestation head its merge's gate needs
(`gateReadLacksHead`). The rejoin writes the task as before (`Rejoined`); where the rejoin is the gate's, the join it
asks carries the gate's snapshot and its captured head (`Join.snapshot`), which the carrier writes before it enqueues
the join. A running task with an unchanged gate snapshot and a pass that has not moved stalls instead of rejoining
(`stallsAtGate`): a new join would carry the same snapshot. The pass tells its architect once per issue, generation,
task and join attempt (`tellGateStalled`, `gateStalledTold`). It leaves the task as it was, then asks any due read of
whether only merges of main lead from its joined head to its pull request's head (`forwardWaits`, `readForward`).
`LackingTold.lean` states what the tell and each move of the pass keep beside the tasks
(`ToldKept`). While a task of the state the pass begins with verifies (`aTaskVerifies`), the pass returns, rejoins and
tells nothing (LEGION's rule): each task it would return, rejoin or tell stalled stays where it stands, and a passed
one, or one that waits for its attestation, records the verifying it waits for (`waitVerifying`); the hold comes before
the stall's tell.

- `returnLacking_spec`: where no task verifies, the settle's last pass (`returnLacking`) returns each task
  `returnsLacking` names to its last implementation step, its count of returns raised, entered with its start owed or
  held; rejoins each task `rejoinsUnread` names that does not stall at its gate (`RejoinedBy`); leaves each such task
  that stalls as it was, the told record of its stall standing after the pass (`StalledBy`). It leaves every other task
  as it was, also while a task verifies; it removes no start and no told record, and keeps the issue and the generation
  (`ToldKept`). `returnLacking_returns` and `returnLacking_stalls` are the statements over a pass (`ReturnsLacking`,
  `StallsLacking`), which the copy's meets. `returnLacking_holds` and `rejoinAttester_records` state the hold while a
  task verifies over a pass and over a rejoin (`HeldRecorded`, `RejoinRecordsHold`).
- `tellGateStalled_spec` (`LackingTold.lean`): where the stall's told record stands, the tell changes nothing; else it
  puts the record and emits the architect's notice (`gateStalledNotice`) as its one effect. It writes no task.
- `rejoinAttester_spec`: where no task verifies, a rejoin writes the task at its index alone (`RejoinedBy`), removes no
  start and no told record, and asks the join of the task's next attempt at its first attesting place (`AsksJoin`).
- `gate_shut_on_lacking`: the merge's gate never opens on a read that lacks an input for a task whose own pull request
  did not merge to main: where it opens, the task's own head's read found every input (`gate_opens_on_own_head_read`).
  An implementing task that waits there is returned by `returnLacking_spec`; one that only merges rejoins or is
  told stalled. A task whose own pull request merged to main stands as merged at its gate (LEGION's
  decision of 2026-12-17 04:13Z, the spec's R7 and R24 at v104 and v105; `MergedGate.lean`).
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

theorem joinedCurrent_of {tasks : List Task} {t : Task} (hr : (workInputs tasks t).2 = true)
    (hi : ∀ i ∈ (workInputs tasks t).1, t.joinedHead = i.head ∨ headOf t.joinedInputs i.key = i.head) :
    joinedCurrent tasks t = true := by
  unfold joinedCurrent
  generalize workInputs tasks t = p at hr hi ⊢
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

<<<<<<< HEAD
theorem heldAttestationHeads_of {s : State} {t : Task}
    (h : ∀ a ∈ s.evidence, a.task ∈ implementationInputs s.tasks t → a.verdict = VerdictPass →
      reads s.tasks a.attester t.id = false → (taskOf s.tasks a.task).2 = true →
      (taskOf s.tasks a.task).1.passedHead = a.sourceHead →
      t.joinedHead = a.readHead ∨ headOf t.joinedInputs (attestationKey a) = a.readHead) :
    heldAttestationHeads s t = true :=
  heldAttestationHeads_of_named fun a ha hi hp hr hf hh _ => h a ha hi hp hr hf hh

||||||| parent of 1bf5146b19f66 (proof(daemon): compose gate progress with sg5)
=======
theorem heldAttestationHeads_of {s : State} {t : Task}
    (h : ∀ a ∈ s.evidence, a.task ∈ implementationInputs s.tasks t → a.verdict = VerdictPass →
      reads s.tasks a.attester t.id = false → (taskOf s.tasks a.task).2 = true →
      (taskOf s.tasks a.task).1.passedHead = a.sourceHead →
      t.joinedHead = a.readHead ∨ headOf t.joinedInputs (attestationKey a) = a.readHead) :
    heldAttestationHeads s t = true :=
  heldAttestationHeads_of_named fun a ha hi hp hr hf hh _ => h a ha hi hp hr hf hh

private theorem containsAttestationHeads_of_named {s : State} {t : Task}
    (h : ∀ a ∈ s.evidence, a.task ∈ implementationInputs s.tasks t → a.verdict = VerdictPass →
      reads s.tasks a.attester t.id = false → (taskOf s.tasks a.task).2 = true →
      (taskOf s.tasks a.task).1.passedHead = a.sourceHead → attestationNamed s.tasks a = true →
      t.joinedHead = a.readHead ∨ headOf t.joinedInputs (attestationKey a) = a.readHead) :
    containsAttestationHeads s t = true := by
  unfold containsAttestationHeads
  rw [heldAttestationHeads_of_named h, Bool.or_true]

>>>>>>> 1bf5146b19f66 (proof(daemon): compose gate progress with sg5)
theorem containsAttestationHeads_of {s : State} {t : Task}
    (h : ∀ a ∈ s.evidence, a.task ∈ implementationInputs s.tasks t → a.verdict = VerdictPass →
      reads s.tasks a.attester t.id = false → (taskOf s.tasks a.task).2 = true →
      (taskOf s.tasks a.task).1.passedHead = a.sourceHead →
      t.joinedHead = a.readHead ∨ headOf t.joinedInputs (attestationKey a) = a.readHead) :
    containsAttestationHeads s t = true :=
  containsAttestationHeads_of_named fun a ha hi hp hr hf hh _ => h a ha hi hp hr hf hh

/-- A task whose own head's read found every input its attesters need lacks none. -/
theorem readFound_not_lacking {s : State} {T : Task} (h : ReadFound s T) : readLacksInput s T = false := by
  obtain ⟨-, -, h3, h4, h5⟩ := h
  cases hi : implements T
  · simp [readLacksInput, hi]
  · have hj := joinedCurrent_of h3 h4
<<<<<<< HEAD
    have hc := heldAttestationHeads_of_named (h5 (by simp [hi]))
    simp [readLacksInput, hi, hj, containsAttestationHeads, hc]
||||||| parent of 1bf5146b19f66 (proof(daemon): compose gate progress with sg5)
    have hc := containsAttestationHeads_of (h5 (by simp [hi]))
    unfold readLacksInput
    simp [hj, hc]
=======
    have hc := containsAttestationHeads_of_named (h5 (by simp [hi]))
    unfold readLacksInput
    simp [hj, hc]
>>>>>>> 1bf5146b19f66 (proof(daemon): compose gate progress with sg5)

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

/-- The settle's finish makes no task done whose own head's read lacks an input. -/
theorem finishAttested_not_lacking (st : Stepping) (j : Nat)
    (hp : (st.s.tasks.getD j default).state ≠ TaskDone)
    (hl : readLacksInput st.s (st.s.tasks.getD j default) = true) :
    ((finishAttested st).s.tasks.getD j default).state ≠ TaskDone := by
  intro hd
  have hR := finishAttested_reads_own_head st j hd hp
  obtain ⟨he, hv, hf⟩ := finishAttested_keeps_read st
  obtain ⟨f1, f2, f3, f4⟩ := hf j
  have hR' := ReadFound.congr hv he f1 f2 f3 f4 (view_eq (getD_view hv j)).2.2.1 hR
  rw [readFound_not_lacking hR'] at hl
  exact absurd hl (by decide)

/-! ## The merge's gate -/

/-- The merge's gate never opens on a read that lacks an input for a task whose own pull request did not merge to
main: where the copy's `mergeAttested` lets such a task at `ti` through, its own head's read, as the gate reads it after
the finish, lacks none. A task whose own pull request merged to main stands as merged at its gate whatever its read
says (LEGION's decision of 2026-12-17 04:13Z, the spec's R7 and R24 at v104 and v105). -/
theorem gate_shut_on_lacking (st : Stepping) (ti : Nat) (h : (mergeAttested st ti).1 = true)
    (hm : onMain ((finishAttested st).s.tasks.getD ti default) = false) :
    readLacksInput (finishAttested st).s ((finishAttested st).s.tasks.getD ti default) = false := by
  rcases gate_opens_on_own_head_read st ti h with h' | h'
  · rw [hm] at h'; exact absurd h' (by decide)
  · exact readFound_not_lacking h'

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

/-- Each task the settle's last pass rejoins implements nothing. -/
theorem not_implements_of_rejoinsUnread {s : State} {t : Task} (h : rejoinsUnread s t = true) :
    implements t = false := by
  cases hi : implements t
  · rfl
  · unfold rejoinsUnread at h
    simp [hi] at h

/-! ## The settle's last pass, task by task -/

/-- `Y` is `X` returned by the settle's last pass: at its last implementation step, its count of returns raised, on
its line (`Returned`), entered there with its passed head (`InputEntered`), its start owed or held. -/
def ReturnedBy (st out : Stepping) (X Y : Task) : Prop :=
  Returned X Y ∧ Rows.starts X.id st < Rows.starts X.id out ∧ InputEntered X Y

/-- `Y` is `X` rejoined by the settle's last pass (`rejoinAttester`, LEGION's decision of 2026-12-17 08:05Z): where its
first attesting place is on its line, back there, running, waiting for the join of its next attempt, its Pass and
JoinAttempt raised (`Rejoined`); else as it was. Every other field is kept: where the rejoin is the gate's, its head
and snapshot ride on the join the rejoin asks, not on the task. -/
def RejoinedBy (X Y : Task) : Prop :=
  ((stepAt X (firstAttesting X)).2 = true → Y = Rejoined X) ∧ ((stepAt X (firstAttesting X)).2 = false → Y = X)

/-- The rejoin of the task at `n`, which implements nothing, where no task verifies (`aTaskVerifies`): only index `n`
written (`RejoinedBy`), no start and no told record removed, the issue and the generation kept; where its first
attesting place is on its line, the join of its next attempt asked there (`AsksJoin`). While a task verifies the rejoin
holds the task instead (`rejoinAttester_records`). -/
theorem rejoinAttester_spec (x : Stepping) (n : Nat) (hn : n < x.s.tasks.length)
    (hi : implements (x.s.tasks.getD n default) = false) (hv : aTaskVerifies x.s.tasks = false) :
    (rejoinAttester x n).s.tasks.length = x.s.tasks.length ∧
    (∀ j, j ≠ n → (rejoinAttester x n).s.tasks.getD j default = x.s.tasks.getD j default) ∧
    RejoinedBy (x.s.tasks.getD n default) ((rejoinAttester x n).s.tasks.getD n default) ∧
    (∀ i, Rows.starts i x ≤ Rows.starts i (rejoinAttester x n)) ∧ ToldKept x (rejoinAttester x n) ∧
    ((stepAt (x.s.tasks.getD n default) (firstAttesting (x.s.tasks.getD n default))).2 = true →
      ∃ l, (rejoinAttester x n).effects = x.effects ++ l ∧ AsksJoin (x.s.tasks.getD n default) l) := by
  have ht := rejoin_tasks x n hv
  obtain ⟨-, -, -, hl⟩ := rejoin_keeps x n
  have hasks := fun hok => (rejoin_exact x n hn hi hok hv).2
  by_cases hok : (stepAt (x.s.tasks.getD n default) (firstAttesting (x.s.tasks.getD n default))).2 = true
  · rw [ite_eq_left_of_eq_true _ _ (eq_true ⟨hi, hok⟩)] at ht
    rw [ht]
    refine ⟨by simp, fun j hj => ?_, ⟨fun _ => ?_, fun h => absurd hok (by rw [h]; decide)⟩,
      starts_le_of_prefix hl, toldKept_rejoin x n, hasks⟩
    · simp [List.getD_eq_getElem?_getD, List.getElem?_set_ne (Ne.symm hj)]
    · simp [List.getD_eq_getElem?_getD, hn]
  · rw [ite_eq_right_of_eq_false _ _ (eq_false (fun h => hok h.2))] at ht
    rw [ht]
    exact ⟨rfl, fun _ _ => rfl, ⟨fun h => absurd h hok, fun _ => rfl⟩, starts_le_of_prefix hl,
      toldKept_rejoin x n, hasks⟩

/-- What the settle's last pass leaves, for a state whose tasks keep the rows' contract: where no task verifies, each
task it returns (`returnsLacking`: its own head's read lacks an input, or it implements and cannot be read in the
current generation, passed or at the merge's gate) stands returned to its last implementation step, its start owed or
held; each task its rejoin case names (`rejoinsUnread`: a task that implements nothing and cannot be read, passed,
LEGION's decision of 2026-12-17 08:05Z, or waiting for attestation at the merge's gate, 2026-12-18 08:34Z, or waiting
there with a standing read that lacks an attestation head its gate needs) stands rejoined (`RejoinedBy`),
unless it stalls at its gate (`stallsAtGate`): then it stands as it was, the told record of its stall standing
(`StalledBy`), and the pass may ask its due forward read after the tell, which writes no task; every other task is as
it was, also while a task verifies; no start and no told record is removed, and the issue and the generation are kept
(`ToldKept`). While a task verifies the pass returns, rejoins and tells nothing:
the hold comes before the stall's tell, and each task the pass names stays where it stands or waits for that verifying
(`SettleAttest.returnLacking_verifying`, LEGION's rule). -/
theorem returnLacking_spec (st : Stepping) (hc : Contract st.s) :
    let out := returnLacking st
    out.s.tasks.length = st.s.tasks.length ∧
    (∀ j < st.s.tasks.length,
      (returnsLacking st.s (st.s.tasks.getD j default) = true → aTaskVerifies st.s.tasks = false →
        ReturnedBy st out (st.s.tasks.getD j default) (out.s.tasks.getD j default)) ∧
      (rejoinsUnread st.s (st.s.tasks.getD j default) = true → aTaskVerifies st.s.tasks = false →
        stallsAtGate st.s (st.s.tasks.getD j default) = false →
        RejoinedBy (st.s.tasks.getD j default) (out.s.tasks.getD j default)) ∧
      (rejoinsUnread st.s (st.s.tasks.getD j default) = true → aTaskVerifies st.s.tasks = false →
        stallsAtGate st.s (st.s.tasks.getD j default) = true →
        StalledBy st.s out (st.s.tasks.getD j default) (out.s.tasks.getD j default)) ∧
      (returnsLacking st.s (st.s.tasks.getD j default) = false →
        rejoinsUnread st.s (st.s.tasks.getD j default) = false →
        out.s.tasks.getD j default = st.s.tasks.getD j default)) ∧
    (∀ i, Rows.starts i st ≤ Rows.starts i out) ∧ ToldKept st out := by
  dsimp only
  cases hv : aTaskVerifies st.s.tasks
  case true =>
    -- A verifier holds the returned and rejoined tasks; only forward-read effects can be appended.
    obtain ⟨L, hL, -, hids, hall, hframe⟩ := returnLacking_verifying st hc.1 hv
    rw [hL]
    refine ⟨by simpa using congrArg List.length hids, fun j hj => ⟨fun _ h => absurd h (by decide),
      fun _ h => absurd h (by decide), fun _ h => absurd h (by decide), fun hr hu => (hall j hj).2.2 hr hu⟩,
      fun i => ?_, ?_⟩
    · simp only [Rows.starts, Rows.count, hframe.1, List.countP_append]
      omega
    · rw [hframe.2.2.2]
      exact ⟨fun _ h => h, rfl, rfl⟩
  have hnd := hc.1
  let X := fun j => st.s.tasks.getD j default
  let P : Nat → Stepping → Prop := fun n x =>
    Contract x.s ∧ x.s.tasks.map (·.id) = st.s.tasks.map (·.id) ∧
    (∀ j < st.s.tasks.length,
      (j < n → returnsLacking st.s (X j) = true → ReturnedBy st x (X j) (x.s.tasks.getD j default)) ∧
      (j < n → rejoinsUnread st.s (X j) = true → stallsAtGate st.s (X j) = false →
        RejoinedBy (X j) (x.s.tasks.getD j default)) ∧
      (j < n → rejoinsUnread st.s (X j) = true → stallsAtGate st.s (X j) = true →
        StalledBy st.s x (X j) (x.s.tasks.getD j default)) ∧
      (¬ (j < n ∧ (returnsLacking st.s (X j) = true ∨ rejoinsUnread st.s (X j) = true)) →
        x.s.tasks.getD j default = X j)) ∧
    (∀ i, Rows.starts i st ≤ Rows.starts i x) ∧ ToldKept st x
  have hfin : ∀ x, P st.s.tasks.length x →
      x.s.tasks.length = st.s.tasks.length ∧
      (∀ j < st.s.tasks.length,
        (returnsLacking st.s (X j) = true → false = false → ReturnedBy st x (X j) (x.s.tasks.getD j default)) ∧
        (rejoinsUnread st.s (X j) = true → false = false → stallsAtGate st.s (X j) = false →
          RejoinedBy (X j) (x.s.tasks.getD j default)) ∧
        (rejoinsUnread st.s (X j) = true → false = false → stallsAtGate st.s (X j) = true →
          StalledBy st.s x (X j) (x.s.tasks.getD j default)) ∧
        (returnsLacking st.s (X j) = false → rejoinsUnread st.s (X j) = false → x.s.tasks.getD j default = X j)) ∧
      (∀ i, Rows.starts i st ≤ Rows.starts i x) ∧ ToldKept st x := by
    rintro x ⟨-, hids, hall, hst, htk⟩
    refine ⟨by simpa using congrArg List.length hids, fun j hj => ⟨fun hr _ => (hall j hj).1 hj hr,
      fun hu _ hs => (hall j hj).2.1 hj hu hs, fun hu _ hs => (hall j hj).2.2.1 hj hu hs,
      fun hr hu => (hall j hj).2.2.2 (by simp [hr, hu])⟩, hst, htk⟩
  rw [returnLacking_eq]
  split
  · rename_i hg
    simp only [Bool.or_eq_true, Bool.not_eq_true'] at hg
    refine ⟨rfl, fun j hj => ⟨fun hr _ => ?_, fun hu _ _ => ?_, fun hu _ _ => ?_, fun _ _ => rfl⟩,
      fun _ => Nat.le_refl _, ToldKept.refl _⟩
    · exfalso
      unfold returnsLacking at hr
      rcases hg with hg | hg <;> simp [hg] at hr
    · exfalso
      unfold rejoinsUnread at hu
      rcases hg with hg | hg <;> simp [hg] at hu
    · exfalso
      unfold rejoinsUnread at hu
      rcases hg with hg | hg <;> simp [hg] at hu
  · refine hfin _ (SettleFrame.forIn_pos st.s.tasks st _ P ⟨hc, rfl, fun j _ => ⟨fun h => absurd h (Nat.not_lt_zero _),
      fun h => absurd h (Nat.not_lt_zero _), fun h => absurd h (Nat.not_lt_zero _), fun _ => rfl⟩,
      fun _ => Nat.le_refl _, ToldKept.refl _⟩ ?_)
    intro n hn x hx
    refine ⟨lackingStep st.s (st.s.tasks.getD n default) x, rfl, ?_⟩
    obtain ⟨hcx, hids, hall, hst, htk⟩ := hx
    have hlenx : x.s.tasks.length = st.s.tasks.length := by simpa using congrArg List.length hids
    have hxn : x.s.tasks.getD n default = X n := (hall n hn).2.2.2 (by omega)
    have hidn : (x.s.tasks.getD n default).id = (st.s.tasks.getD n default).id := by rw [hxn]
    have hkk : (taskIndex x.s.tasks (st.s.tasks.getD n default).id).1 = n := by
      rw [← hidn]
      exact taskIndex_nodup hcx.1 (by omega)
    have hlt : lackingTask x (st.s.tasks.getD n default) = X n := by
      show x.s.tasks.getD (taskIndex x.s.tasks (st.s.tasks.getD n default).id).1 default = X n
      rw [hkk, hxn]
    have htk' : ToldKept x (lackingStep st.s (st.s.tasks.getD n default) x) :=
      toldKept_lackingStep _ _ x (by rw [hkk]; omega)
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
      rw [hstepEq] at htk'
      rw [hstepEq]
      obtain ⟨hlen', hothers, hkey, hstl, hge, hent⟩ := returnInput_spec x (st.s.tasks.getD n default).id
        (lastImplementation (X n)) (lackingWhy st.s (st.s.tasks.getD n default) (X n)) default n hkk (by omega) hidn
        (by rw [hxn]; exact ha) (by rw [hxn]; exact hrr) (by rw [hxn]; exact hm)
      rw [hxn] at hkey hent
      have hkeyR : Returned (X n) ((returnInput x (st.s.tasks.getD n default).id (lastImplementation (X n))
          (lackingWhy st.s (st.s.tasks.getD n default) (X n)) default).s.tasks.getD n default) := hkey
      generalize returnInput x (st.s.tasks.getD n default).id (lastImplementation (X n))
        (lackingWhy st.s (st.s.tasks.getD n default) (X n)) default = y at hlen' hothers hkeyR hstl hge hent htk' ⊢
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
      refine ⟨hcy.1, hcy.2.trans hids, fun j hj => ⟨fun hjn hrj => ?_, fun hjn huj hsj => ?_,
        fun hjn huj hsj => ?_, fun hnot => ?_⟩, fun i => Nat.le_trans (hst i) (hge i), htk.trans htk'⟩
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
          exact (hall j hj).2.1 (by omega) huj hsj
      · by_cases hjn' : j = n
        · subst hjn'
          rw [not_implements_of_rejoinsUnread huj] at himp
          exact absurd himp (by decide)
        · exact StalledBy.step ((hall j hj).2.2.1 (by omega) huj hsj) (hyx j hjn') htk'
      · by_cases hjn' : j = n
        · subst hjn'
          exact absurd ⟨Nat.lt_succ_self _, Or.inl hr⟩ hnot
        · rw [hyx j hjn']
          exact (hall j hj).2.2.2 fun ⟨h1, h2⟩ => hnot ⟨by omega, h2⟩
    · have hr' : returnsLacking st.s (st.s.tasks.getD n default) = false := Bool.eq_false_iff.mpr hr
      have hguard : (returnsLacking st.s (st.s.tasks.getD n default) &&
          lastImplementation (lackingTask x (st.s.tasks.getD n default)) != 0) = false := by
        rw [hr', Bool.false_and]
      by_cases hq : (rejoinsUnread st.s (X n) && !(X n).line.isEmpty) = true
      · have hu : rejoinsUnread st.s (X n) = true := by
          simp only [Bool.and_eq_true] at hq
          exact hq.1
        have hi : implements (X n) = false := not_implements_of_rejoinsUnread hu
        have hq' : (rejoinsUnread st.s (st.s.tasks.getD n default) &&
            !(lackingTask x (st.s.tasks.getD n default)).line.isEmpty) = true := by
          rw [hlt]
          exact hq
        by_cases hs : stallsAtGate st.s (X n) = true
        · -- An unchanged, non-moved snapshot is told once, then any due forward read is asked; its task stays as
          -- it was, and neither move writes a task.
          have hs' : (((st.s.tasks.getD n default).state == TaskRunning &&
              !passMoved st.s (st.s.tasks.getD n default)) &&
              gateSnapshotSame st.s (st.s.tasks.getD n default)) = true := hs
          have hstepEq : ∃ y, lackingStep st.s (st.s.tasks.getD n default) x = y ∧ y.s.tasks = x.s.tasks ∧
              gateStalledTold st.s (st.s.tasks.getD n default) ∈ y.s.told ∧
              (∀ i, Rows.starts i x ≤ Rows.starts i y) := by
            obtain ⟨g1, -, g3, -, -, g6, -, -⟩ := tellGateStalled_spec x (st.s.tasks.getD n default)
            rw [gateStalledTold_congr _ htk.2.1 htk.2.2] at g3
            unfold lackingStep
            simp only [hguard, hq', hv, hs', Bool.not_false, Bool.true_and, Bool.and_true, Bool.false_and,
              Bool.false_eq_true, ↓reduceIte]
            split
            · refine ⟨_, rfl, (readForward_tasks _ _ _).trans g1,
                (toldKept_readForward (tellGateStalled x (st.s.tasks.getD n default)) _ _).1 _ g3,
                fun i => Nat.le_trans (starts_le_of_prefix g6 i) ?_⟩
              rcases readForward_eq (tellGateStalled x (st.s.tasks.getD n default)) (st.s.tasks.getD n default)
                (forwardWaits st.s (st.s.tasks.getD n default)).1 with e | ⟨f, e, -⟩ <;> rw [e]
              · exact Nat.le_refl _
              · simp only [Rows.starts, Rows.count, emit, List.countP_append]
                omega
            · exact ⟨_, rfl, g1, g3, starts_le_of_prefix g6⟩
          obtain ⟨y, hy, hyt, hyg, hys⟩ := hstepEq
          rw [hy] at htk'
          rw [hy]
          have hlen' : y.s.tasks.length = x.s.tasks.length := by rw [hyt]
          have hcy := contract_congr hcx hlen' fun j _ => by
            rw [hyt]
            exact ⟨rfl, rfl⟩
          refine ⟨hcy.1, hcy.2.trans hids, fun j hj => ⟨fun hjn hrj => ?_, fun hjn huj hsj => ?_,
            fun hjn huj hsj => ?_, fun hnot => ?_⟩,
            fun i => Nat.le_trans (hst i) (hys i), htk.trans htk'⟩
          · by_cases hjn' : j = n
            · subst hjn'
              exact absurd hrj hr
            · obtain ⟨r1, r2, r3⟩ := (hall j hj).1 (by omega) hrj
              rw [hyt]
              exact ⟨r1, Nat.lt_of_lt_of_le r2 (hys _), r3⟩
          · by_cases hjn' : j = n
            · subst hjn'
              rw [hs] at hsj
              exact absurd hsj (by decide)
            · rw [hyt]
              exact (hall j hj).2.1 (by omega) huj hsj
          · by_cases hjn' : j = n
            · subst hjn'
              exact ⟨by rw [hyt]; exact hxn, hyg⟩
            · exact StalledBy.step ((hall j hj).2.2.1 (by omega) huj hsj) (by rw [hyt]) htk'
          · rw [hyt]
            by_cases hjn' : j = n
            · subst hjn'
              exact hxn
            · exact (hall j hj).2.2.2 fun ⟨h1, h2⟩ => hnot ⟨by omega, h2⟩
        · -- Otherwise the pass rejoins the task.
          have hs' : (((st.s.tasks.getD n default).state == TaskRunning &&
              !passMoved st.s (st.s.tasks.getD n default)) &&
              gateSnapshotSame st.s (st.s.tasks.getD n default)) = false := Bool.eq_false_iff.mpr hs
          have hstepEq : lackingStep st.s (st.s.tasks.getD n default) x = rejoinAttester x n := by
            unfold lackingStep
            simp only [hguard, hq', hv, hs', Bool.not_false, Bool.true_and, Bool.and_true, Bool.false_and,
              Bool.false_eq_true, ↓reduceIte]
            rw [hkk]
          rw [hstepEq] at htk'
          rw [hstepEq]
          -- no task of `x` verifies either: each task the loop already passed is returned (running), rejoined
          -- (running) or as it was, or told stalled (as it was)
          have hvx : aTaskVerifies x.s.tasks = false := by
            have hv0 : aTaskVerifies st.s.tasks = false := hv
            refine Rows.aTaskVerifies_of_each hlenx hv0 fun j hj => ?_
            by_cases hc : j < n ∧ (returnsLacking st.s (X j) = true ∨ rejoinsUnread st.s (X j) = true)
            · rcases hc.2 with hr' | hu''
              · right
                obtain ⟨-, -, -, hs, -⟩ := (hall j hj).1 hc.1 hr'
                rcases hs with hs | hs <;> rw [hs] <;> decide
              · cases hsj : stallsAtGate st.s (X j)
                · obtain ⟨h1, h2⟩ := (hall j hj).2.1 hc.1 hu'' hsj
                  cases hok : (stepAt (X j) (firstAttesting (X j))).2
                  · left
                    exact h2 hok
                  · right
                    rw [h1 hok]
                    show TaskRunning ≠ TaskVerifying
                    decide
                · left
                  exact ((hall j hj).2.2.1 hc.1 hu'' hsj).1
            · left
              exact (hall j hj).2.2.2 hc
          obtain ⟨hlen', hothers, hrej, hge, -, -⟩ :=
            rejoinAttester_spec x n (by omega) (by rw [hxn]; exact hi) hvx
          rw [hxn] at hrej
          generalize rejoinAttester x n = y at hlen' hothers hrej hge htk' ⊢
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
          refine ⟨hcy.1, hcy.2.trans hids, fun j hj => ⟨fun hjn hrj => ?_, fun hjn huj hsj => ?_,
            fun hjn huj hsj => ?_, fun hnot => ?_⟩, fun i => Nat.le_trans (hst i) (hge i), htk.trans htk'⟩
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
              exact (hall j hj).2.1 (by omega) huj hsj
          · by_cases hjn' : j = n
            · subst hjn'
              exact absurd hsj hs
            · exact StalledBy.step ((hall j hj).2.2.1 (by omega) huj hsj) (hothers j hjn') htk'
          · by_cases hjn' : j = n
            · subst hjn'
              exact absurd ⟨Nat.lt_succ_self _, Or.inr hu⟩ hnot
            · rw [hothers j hjn']
              exact (hall j hj).2.2.2 fun ⟨h1, h2⟩ => hnot ⟨by omega, h2⟩
      · -- Without a rejoinable line, only a forward read may be emitted.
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
        rw [hy] at htk'
        rw [hy]
        have hgy : ∀ j, y.s.tasks.getD j default = x.s.tasks.getD j default := fun j => by rw [hyt]
        have hcy := contract_congr (b := y.s) hcx (by rw [hyt]) fun j _ => by rw [hgy]; exact ⟨rfl, rfl⟩
        refine ⟨hcy.1, hcy.2.trans hids, fun j hj => ⟨fun hjn hrj => ?_, fun hjn huj hsj => ?_,
          fun hjn huj hsj => ?_, fun hnot => ?_⟩, fun i => Nat.le_trans (hst i) (hys i), htk.trans htk'⟩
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
          · exact (hall j hj).2.1 (by omega) huj hsj
        · by_cases hjn' : j = n
          · subst hjn'
            exfalso
            apply hq
            have hr : (X j).state = TaskRunning := by
              unfold stallsAtGate at hsj
              simp only [Bool.and_eq_true, beq_iff_eq] at hsj
              exact hsj.1.1
            have hl : (X j).line.isEmpty = false := by
              cases hline : (X j).line with
              | nil =>
                have hm : merges (X j) = false := by simp [merges, hline]
                have hwaiting := huj
                simp only [rejoinsUnread, Bool.and_eq_true] at hwaiting
                have hg := hwaiting.1.1.2
                simp only [hr, hm, Bool.and_false, Bool.or_false] at hg
                exact absurd hg (by decide)
              | cons a as => simp [hline]
            simp [huj, hl]
          · exact StalledBy.step ((hall j hj).2.2.1 (by omega) huj hsj) (hgy j) htk'
        · rw [hgy]
          by_cases hjn' : j = n
          · subst hjn'; exact hxn
          · exact (hall j hj).2.2.2 fun ⟨h1, h2⟩ => hnot ⟨by omega, h2⟩

/-- The statement over a settle pass `pass` (the copy's `returnLacking`, or a planted one): from every stepping whose
tasks keep the rows' contract and none of which verifies, each task the pass's return cases name (`returnsLacking`: its
own pull request did not merge to main, it passed or waits for attestation at the merge's gate, and its own head's read
lacks an input, or it implements and cannot be read in the current generation or its pass has moved) is returned to
its last implementation step, its start owed or held: no such task is left
neither done nor returned. While a task verifies the pass returns nothing (`HeldRecorded`). -/
def ReturnsLacking (pass : Stepping → Stepping) : Prop :=
  ∀ st : Stepping, Contract st.s → aTaskVerifies st.s.tasks = false → ∀ j < st.s.tasks.length,
    returnsLacking st.s (st.s.tasks.getD j default) = true →
    ReturnedBy st (pass st) (st.s.tasks.getD j default) ((pass st).s.tasks.getD j default)

/-- Where no task verifies, the copy's settle returns each implementing task that has passed or waits at the merge's
gate and whose read lacks an input, cannot be made in this generation, or no longer reads its pull request's pass. -/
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

/-- The same companion over a rejoin `rj` (the copy's `rejoinAttester`, or a planted one): while a task verifies, a
task that implements nothing and has an attesting step to go back to, passed or waiting for its attestation, stays
where it stands and records the verifying it waits for (`verifyingHeld`). -/
def RejoinRecordsHold (rj : Stepping → Nat → Stepping) : Prop :=
  ∀ x n, n < x.s.tasks.length → aTaskVerifies x.s.tasks = true → implements (x.s.tasks.getD n default) = false →
    (stepAt (x.s.tasks.getD n default) (firstAttesting (x.s.tasks.getD n default))).2 = true →
    (rj x n).s.tasks.getD n default = verifyingHeld (x.s.tasks.getD n default)

/-- The copy's rejoin holds such a task while a task verifies, its wait recorded. -/
theorem rejoinAttester_records : RejoinRecordsHold rejoinAttester := by
  intro x n hn hv hi hok
  show (rejoinAttester x n).s.tasks.getD n default = _
  rw [rejoin_verifying x n hi hok hv]
  exact waitVerifying_getD_self x n hn

/-- The statement over a settle pass `pass` (the copy's `returnLacking`, or a planted one): from every stepping whose
tasks keep the rows' contract and none of which verifies, each task the pass's rejoin case names (`rejoinsUnread`) that
stalls at its merge's gate (`stallsAtGate`: it runs, its pass has not moved, and its last join carried the snapshot its
gate reads now) is not rejoined: it stands as it was, and the told record of its stall stands after the pass
(`StalledBy`). While a task verifies the hold comes first: such a task waits for that verifying and no stall is told
(`SettleAttest.returnLacking_verifying_full`, `RejoinRecordsHold`). -/
def StallsLacking (pass : Stepping → Stepping) : Prop :=
  ∀ st : Stepping, Contract st.s → aTaskVerifies st.s.tasks = false → ∀ j < st.s.tasks.length,
    rejoinsUnread st.s (st.s.tasks.getD j default) = true → stallsAtGate st.s (st.s.tasks.getD j default) = true →
    StalledBy st.s (pass st) (st.s.tasks.getD j default) ((pass st).s.tasks.getD j default)

/-- The copy's settle does not rejoin a task that stalls at its merge's gate where no task verifies: it leaves it as it
was, the told record of its stall standing. -/
theorem returnLacking_stalls : StallsLacking returnLacking := fun st hc hv j hj hu hs =>
  ((returnLacking_spec st hc).2.1 j hj).2.2.1 hu hv hs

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
  refine ⟨((returnLacking_spec st hc).2.1 j hj).2.2.2 hr hu, finishAttested_not_lacking st j (by rw [hp]; decide) hl,
    inputDone_of_standsOnMain hs, fun u => inputsDone_holds_no_dependent st.s.tasks j u hj hs⟩

/-- info: 'Workflow.LackingRules.returnLacking_spec' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms returnLacking_spec
/-- info: 'Workflow.LackingRules.returnLacking_returns' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms returnLacking_returns
/-- info: 'Workflow.LackingRules.returnLacking_stalls' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms returnLacking_stalls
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

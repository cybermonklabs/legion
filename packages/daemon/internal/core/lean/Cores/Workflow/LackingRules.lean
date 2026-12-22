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
otherwise as before. INFRA-6532 (the change note `pr11504`): so is such a task whose standing read lacks an attestation
head its merge's gate needs (`gateReadLacksHead`). The rejoin writes the task as before (`Rejoined`); where the rejoin
is the gate's, the join it asks carries the head the task was joined at and the gate's snapshot (`Join.head`,
`Join.snapshot`), which the carrier writes before it enqueues the join. A task that runs, and whose last join already
carried the snapshot its gate reads now (`stallsAtGate`, `gateSnapshotSame`), is not rejoined: unless the told record of
its stall stands (one per issue, generation, task and join attempt, `gateStalledTold`), the pass tells its architect
the stall and puts that record (`tellGateStalled`); it leaves the task as it was. While a task of the state the pass
begins with verifies (`aTaskVerifies`), the pass returns, rejoins and tells nothing (LEGION's rule, #11141): each task
it would return, rejoin or tell stalled stays where it stands, and a passed one, or one that waits for its attestation,
records the verifying it waits for (`waitVerifying`); the hold comes before the stall's tell.

- `returnLacking_spec`: where no task verifies, the settle's last pass (`returnLacking`) returns each task
  `returnsLacking` names to its last implementation step, its count of returns raised, entered with its start owed or
  held; rejoins each task `rejoinsUnread` names that does not stall at its gate (`RejoinedBy`); leaves each such task
  that stalls as it was, the told record of its stall standing after the pass (`StalledBy`). It leaves every other task
  as it was, also while a task verifies; it removes no start and no told record, and keeps the issue and the generation
  (`ToldKept`). `returnLacking_returns` and `returnLacking_stalls` are the statements over a pass (`ReturnsLacking`,
  `StallsLacking`), which the copy's meets. `returnLacking_holds` and `rejoinAttester_records` state the hold while a
  task verifies over a pass and over a rejoin (`HeldRecorded`, `RejoinRecordsHold`).
- `tellGateStalled_spec`: where the stall's told record stands, the tell changes nothing; else it puts the record and
  emits the architect's notice (`gateStalledNotice`) as its one effect. It writes no task.
- `rejoinAttester_spec`: where no task verifies, a rejoin writes the task at its index alone (`RejoinedBy`), removes no
  start and no told record, and asks the join of the task's next attempt at its first attesting place (`AsksJoin`).
- `gate_shut_on_lacking`: the merge's gate never opens on a read that lacks an input for a task whose own pull request
  did not merge to main: where it opens, the task's own head's read found every input (`gate_opens_on_own_head_read`).
  A task that merges and waits there is returned by `returnLacking_spec`; it reaches the gate again only at the head of
  a new pass, whose read is new. A task whose own pull request merged to main stands as merged at its gate (LEGION's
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

theorem containsAttestationHeads_of {s : State} {t : Task}
    (h : ∀ a ∈ s.evidence, a.task ∈ implementationInputs s.tasks t → a.verdict = VerdictPass →
      reads s.tasks a.attester t.id = false → (taskOf s.tasks a.task).2 = true →
      (taskOf s.tasks a.task).1.passedHead = a.sourceHead →
      t.joinedHead = a.readHead ∨ headOf t.joinedInputs (attestationKey a) = a.readHead) :
    containsAttestationHeads s t = true := by
  unfold containsAttestationHeads
  simp only [Id.run_bind]
  rw [forIn_good s.evidence (fun a (_ : Option Bool × Unit) =>
        if (!(implementationInputs s.tasks t).contains a.task || a.verdict != VerdictPass ||
            reads s.tasks a.attester t.id) = true then pure (ForInStep.yield (none, ()))
        else if (!(taskOf s.tasks a.task).2 || (taskOf s.tasks a.task).1.passedHead != a.sourceHead) = true then
          pure (ForInStep.yield (none, ()))
        else if (t.joinedHead != a.readHead &&
            headOf t.joinedInputs s!"attestation:{a.task}:{a.attester}:{a.position}" != a.readHead) = true then
          pure (ForInStep.done (some false, ()))
        else pure (ForInStep.yield (none, ())))
      (headBad s t) (fun a _ => by
        unfold headBad attestationKey
        generalize (!(implementationInputs s.tasks t).contains a.task || a.verdict != VerdictPass ||
          reads s.tasks a.attester t.id) = c1
        generalize (!(taskOf s.tasks a.task).2 || (taskOf s.tasks a.task).1.passedHead != a.sourceHead) = c2
        generalize (t.joinedHead != a.readHead &&
          headOf t.joinedInputs s!"attestation:{a.task}:{a.attester}:{a.position}" != a.readHead) = c3
        cases c1 <;> cases c2 <;> cases c3 <;> rfl) (fun a ha => by
        unfold headBad
        cases h1 : (implementationInputs s.tasks t).contains a.task
        · simp
        cases h2 : (a.verdict == VerdictPass)
        · simp [bne, h2]
        cases h3 : reads s.tasks a.attester t.id
        · cases h4 : (taskOf s.tasks a.task).2
          · simp [h4]
          cases h5 : ((taskOf s.tasks a.task).1.passedHead == a.sourceHead)
          · simp [bne, h5]
          rcases h a ha (List.contains_iff_mem.mp h1) (by simpa using h2) h3 h4 (by simpa using h5) with h6 | h6
          · simp [h6]
          · simp [h6]
        · simp [h3])]
  rfl

/-- A task whose own head's read found every input its attesters need lacks none. -/
theorem readFound_not_lacking {s : State} {T : Task} (h : ReadFound s T) : readLacksInput s T = false := by
  obtain ⟨-, -, h3, h4, h5⟩ := h
  have hj := joinedCurrent_of h3 h4
  have hc := containsAttestationHeads_of h5
  unfold readLacksInput
  simp [hj, hc]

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
  have hR' := ReadFound.congr hv he f1 f2 f3 f4 hR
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

/-! ## The stall at the merge's gate (INFRA-6532) -/

/-- The settle's last pass tells task `t` of `s` stalled at its merge's gate instead of rejoining it (`returnLacking`,
`tellGateStalled`): `t` runs, and the snapshot its last join carried is the one its gate reads now
(`gateSnapshotSame`), so a new join would bring in nothing new. The pass tells it only where no task of `s` verifies;
while one does, it holds `t` as it holds every task it would rejoin (`rejoinAttester`). -/
def stallsAtGate (s : State) (t : Task) : Bool :=
  t.state == TaskRunning && gateSnapshotSame s t

/-- A passed task never stalls at the gate. -/
theorem stallsAtGate_passed {s : State} {t : Task} (h : t.state = TaskPassed) : stallsAtGate s t = false := by
  have hr : (t.state == TaskRunning) = false := by rw [h]; decide
  unfold stallsAtGate
  rw [hr, Bool.false_and]

/-- A running task stalls at the gate exactly where its last join's snapshot is the one its gate reads now. -/
theorem stallsAtGate_running {s : State} {t : Task} (h : t.state = TaskRunning) :
    stallsAtGate s t = gateSnapshotSame s t := by
  have hr : (t.state == TaskRunning) = true := by simp [h]
  unfold stallsAtGate
  rw [hr, Bool.true_and]

/-- The told record of the stall of `t` in `s` (`tellGateStalled`): one per issue, generation, task and join
attempt. -/
def gateStalledTold (s : State) (t : Task) : Told :=
  { kind := ToldGateStalled, key := s!"{s.issue}:{s.generation}:{t.id}:{t.joinAttempt}" }

theorem gateStalledTold_congr {a b : State} (t : Task) (h1 : a.issue = b.issue) (h2 : a.generation = b.generation) :
    gateStalledTold a t = gateStalledTold b t := by
  unfold gateStalledTold
  rw [h1, h2]

/-- `y` keeps every told record of `x`, and `x`'s issue and generation, so a told record of `x` names the same stall
in `y`. -/
def ToldKept (x y : Stepping) : Prop :=
  (∀ m ∈ x.s.told, m ∈ y.s.told) ∧ y.s.issue = x.s.issue ∧ y.s.generation = x.s.generation

theorem ToldKept.refl (x : Stepping) : ToldKept x x := ⟨fun _ h => h, rfl, rfl⟩

theorem ToldKept.trans {x y z : Stepping} (h1 : ToldKept x y) (h2 : ToldKept y z) : ToldKept x z :=
  ⟨fun m hm => h2.1 m (h1.1 m hm), h2.2.1.trans h1.2.1, h2.2.2.trans h1.2.2⟩

/-- `Y` is `X` told stalled at its merge's gate by the settle's last pass, which left `out`: as it was, not rejoined,
and `out` holds the told record of that stall. While that record stands, a later tell of the stall at the same issue,
generation and join attempt changes nothing (`tellGateStalled_spec`). -/
def StalledBy (s : State) (out : Stepping) (X Y : Task) : Prop :=
  Y = X ∧ gateStalledTold s X ∈ out.s.told

theorem StalledBy.step {s : State} {x y : Stepping} {X : Task} {j : Nat}
    (h : StalledBy s x X (x.s.tasks.getD j default)) (ht : y.s.tasks.getD j default = x.s.tasks.getD j default)
    (hk : ToldKept x y) : StalledBy s y X (y.s.tasks.getD j default) :=
  ⟨ht.trans h.1, hk.1 _ h.2⟩

theorem mem_putTold_here (l : List Told) (v : Told) : v ∈ putTold l v := mem_put_self _ _ _

/-- `tellGateStalled` writes no task and tells the stall of `t` once: where its told record stands, it changes
nothing; else it puts the record and emits the architect's notice (`gateStalledNotice`) as its one effect. It removes
no told record and keeps the issue and the generation. -/
theorem tellGateStalled_spec (x : Stepping) (t : Task) :
    (tellGateStalled x t).s.tasks = x.s.tasks ∧
    (∀ m ∈ x.s.told, m ∈ (tellGateStalled x t).s.told) ∧
    gateStalledTold x.s t ∈ (tellGateStalled x t).s.told ∧
    (tellGateStalled x t).s.issue = x.s.issue ∧ (tellGateStalled x t).s.generation = x.s.generation ∧
    (∃ l, (tellGateStalled x t).effects = x.effects ++ l) ∧
    (gateStalledTold x.s t ∈ x.s.told → tellGateStalled x t = x) ∧
    (gateStalledTold x.s t ∉ x.s.told → ∃ f, (tellGateStalled x t).effects = x.effects ++ [f] ∧
      f.kind = EffectNotice ∧ f.notice = gateStalledNotice x.s t) := by
  unfold tellGateStalled
  dsimp only [Id.run, pure, bind]
  split
  · rename_i hc
    have hm : gateStalledTold x.s t ∈ x.s.told := List.contains_iff_mem.mp hc
    exact ⟨rfl, fun _ h => h, hm, rfl, rfl, ⟨[], (List.append_nil _).symm⟩, fun _ => rfl, fun hn => absurd hm hn⟩
  · rename_i hc
    have hn : gateStalledTold x.s t ∉ x.s.told := fun hm => hc (List.contains_iff_mem.mpr hm)
    rw [emit_eq]
    exact ⟨rfl, fun m h => (mem_putTold_of_mem h : m ∈ putTold x.s.told (gateStalledTold x.s t)),
      mem_putTold_here x.s.told (gateStalledTold x.s t), rfl, rfl, ⟨_, rfl⟩, fun hm => absurd hm hn,
      fun _ => ⟨_, rfl, rfl, rfl⟩⟩

theorem toldKept_tellGateStalled (x : Stepping) (t : Task) : ToldKept x (tellGateStalled x t) := by
  obtain ⟨-, h2, -, h4, h5, -, -, -⟩ := tellGateStalled_spec x t
  exact ⟨h2, h4, h5⟩

/-! ## What a rejoin and a return write beside the tasks -/

/-- What a rejoin writes of the tasks where no task verifies: the task at `n` rejoined where it implements nothing and
its first attesting place is a step; else nothing. The gate's head and snapshot ride on the join the rejoin asks, so no
field of the task holds them (INFRA-6532); a carried join (`c`) writes the task the same way. -/
theorem rejoin_tasks (x : Stepping) (n : Nat) (hv : aTaskVerifies x.s.tasks = false) (c : Bool := false) :
    (rejoinAttester x n c).s.tasks =
      if implements (x.s.tasks.getD n default) = false ∧
          (stepAt (x.s.tasks.getD n default) (firstAttesting (x.s.tasks.getD n default))).2 = true
      then x.s.tasks.set n (Rejoined (x.s.tasks.getD n default)) else x.s.tasks := by
  unfold rejoinAttester
  dsimp only [Id.run, pure, bind]
  generalize hT : x.s.tasks.getD n default = T
  generalize hS : stepAt T (firstAttesting T) = p
  obtain ⟨step, ok⟩ := p
  dsimp only
  by_cases hi : implements T = true
  · simp [hi]
  · have hi' : implements T = false := by simpa using hi
    cases ok
    · simp [hi']
    · simp only [hi', hv, Bool.not_true, Bool.or_false, Bool.false_eq_true, ↓reduceIte, and_self,
        emit, clearRejoinedRound_eq]
      show (putTask (mootOwed x (fun o => o.task == T.id) Core.EntrySuperseded).s.tasks n _) = _
      rw [SettleFrame.mootOwed_tasks]
      rfl

/-- The wait for a verifying writes one task's wait alone: it keeps the told records, the issue and the generation, and
adds no effect. -/
theorem waitVerifying_told (x : Stepping) (n : Nat) :
    (waitVerifying x n).s.told = x.s.told ∧ (waitVerifying x n).s.issue = x.s.issue ∧
      (waitVerifying x n).s.generation = x.s.generation ∧ ∃ l, (waitVerifying x n).effects = x.effects ++ l := by
  rcases waitVerifying_cases x n with e | ⟨-, e⟩ <;> rw [e] <;> exact ⟨rfl, rfl, rfl, [], (List.append_nil _).symm⟩

theorem toldKept_waitVerifying (x : Stepping) (n : Nat) : ToldKept x (waitVerifying x n) := by
  obtain ⟨w1, w2, w3, -⟩ := waitVerifying_told x n
  exact ⟨fun m hm => by rw [w1]; exact hm, w2, w3⟩

/-- A rejoin, carried (`c`) or not, removes no told record, keeps the issue and the generation, and only adds effects;
while a task verifies it is the wait for that verifying (`waitVerifying_told`), or nothing. -/
theorem rejoin_keeps (x : Stepping) (n : Nat) (c : Bool := false) :
    (rejoinAttester x n c).s.told = x.s.told ∧ (rejoinAttester x n c).s.issue = x.s.issue ∧
      (rejoinAttester x n c).s.generation = x.s.generation ∧
      ∃ l, (rejoinAttester x n c).effects = x.effects ++ l := by
  unfold rejoinAttester
  dsimp only [Id.run, pure, bind]
  generalize x.s.tasks.getD n default = T
  generalize stepAt T (firstAttesting T) = p
  obtain ⟨step, ok⟩ := p
  dsimp only
  -- the task implements or has no attesting step, the hold while a task verifies, or the rejoin
  split
  all_goals (try split)
  all_goals first
    | (rw [emit_eq, clearRejoinedRound_eq, mootOwed_eq]; exact ⟨rfl, rfl, rfl, _, List.append_assoc _ _ _⟩)
    | exact waitVerifying_told x n
    | exact ⟨rfl, rfl, rfl, [], (List.append_nil _).symm⟩

theorem toldKept_rejoin (x : Stepping) (n : Nat) (c : Bool := false) : ToldKept x (rejoinAttester x n c) := by
  obtain ⟨k1, k2, k3, -⟩ := rejoin_keeps x n c
  exact ⟨fun m hm => by rw [k1]; exact hm, k2, k3⟩

/-- An entry keeps the told records, the issue and the generation: each case of `Entry` states its whole output from
`B`'s state and writes none of them. -/
theorem entry_told {B : Stepping} {i : Nat} {T' : Task} {mb : Bool} {c : Handoff} {reason : String}
    {ended : Notice} {suffix : List Effect} {s' : State} {effs : List Effect}
    (h : Entry B i T' mb c reason ended suffix s' effs) :
    s'.told = B.s.told ∧ s'.issue = B.s.issue ∧ s'.generation = B.s.generation := by
  have fin : ∀ {next : State} {last : Core.EffectID} {ra : List AgentOccupant} {pre suf : List Effect},
      EntryOutput next last ra pre suf s' effs → next.told = B.s.told → next.issue = B.s.issue →
      next.generation = B.s.generation →
      s'.told = B.s.told ∧ s'.issue = B.s.issue ∧ s'.generation = B.s.generation := by
    intro next last ra pre suf ho h1 h2 h3
    rw [ho.1]
    exact ⟨h1, h2, h3⟩
  unfold Entry at h
  dsimp only at h
  obtain ⟨h1, h2, h3, h4, h5, h6, h7⟩ := h
  cases hh : (retroHoldOf B.s T').2
  · cases hc : childrenHold B T' ended.phase
    · by_cases ha : (stepAt T' T'.«at»).1.phase = Accepting
      · exact fin (h3 hh hc ha) rfl rfl rfl
      · refine by_prop (h4 hh hc ha)
          (fun hb => And.intro (h5 hh hc ha hb) (And.intro (h6 hh hc ha hb) (h7 hh hc ha hb)))
          (fun ho => fin ho rfl rfl rfl) (fun hr => ?_)
        obtain ⟨i5, i6, i7⟩ := hr
        refine by_bool i5 (fun ht => And.intro (i6 ht) (i7 ht)) (fun ho => fin ho rfl rfl rfl) (fun hr => ?_)
        obtain ⟨j6, j7⟩ := hr
        exact by_bool j6 j7 (fun ho => fin ho rfl rfl rfl) (fun ho => fin ho rfl rfl rfl)
    · exact fin (h2 hh hc) rfl rfl rfl
  · exact fin (h1 hh) rfl rfl rfl

/-- `enter` of the task `T'` put at its index keeps the told records, the issue and the generation (`enters`). -/
theorem enter_told {B : Stepping} {i : Nat} {T' : Task} (hidB : (B.s.tasks.getD i default).id = T'.id)
    (hti : (taskIndex B.s.tasks T'.id).1 = i) (hlt : i < B.s.tasks.length) (mb : Bool) (c : Handoff)
    (reason : String) (ended : Notice) :
    (enter { B with s.tasks := putTask B.s.tasks i T' } T' mb c reason ended).s.told = B.s.told ∧
      (enter { B with s.tasks := putTask B.s.tasks i T' } T' mb c reason ended).s.issue = B.s.issue ∧
      (enter { B with s.tasks := putTask B.s.tasks i T' } T' mb c reason ended).s.generation =
        B.s.generation := by
  obtain ⟨-, -, -, hE⟩ := enters hidB hti hlt mb c reason ended
  exact entry_told hE

/-- Leaving a place writes the owed starts and the effect counter alone. -/
theorem leftFrom_told (x : Stepping) (t : Task) (d : Int64) :
    (leftFrom x t d).s.told = x.s.told ∧ (leftFrom x t d).s.issue = x.s.issue ∧
      (leftFrom x t d).s.generation = x.s.generation ∧ (leftFrom x t d).s.tasks = x.s.tasks := by
  unfold leftFrom
  split
  · rw [mootOwed_eq]
    exact ⟨rfl, rfl, rfl, rfl⟩
  · exact ⟨rfl, rfl, rfl, rfl⟩

/-- The return of the input `id` by the settle's last pass (`returnMoved`) keeps the told records, the issue and the
generation: it leaves the input's place, enters it, and marks its held start. -/
theorem returnMoved_told (x : Stepping) (id : String) (why : FailedInput)
    (hlt : (taskIndex x.s.tasks id).1 < x.s.tasks.length) :
    (returnMoved x id why).s.told = x.s.told ∧ (returnMoved x id why).s.issue = x.s.issue ∧
      (returnMoved x id why).s.generation = x.s.generation := by
  have key : ∀ (q : Stepping) (i : Nat) (T' : Task) (k : Nat), (q.s.tasks.getD i default).id = T'.id →
      (taskIndex q.s.tasks T'.id).1 = i → i < q.s.tasks.length →
      ∀ p : Stepping, p = enter { q with s.tasks := putTask q.s.tasks i T' } T' true default "" default →
        (markAgentWait { p with effects := oweFailedFrom p.effects k id why } k id why).s.told = q.s.told ∧
        (markAgentWait { p with effects := oweFailedFrom p.effects k id why } k id why).s.issue = q.s.issue ∧
        (markAgentWait { p with effects := oweFailedFrom p.effects k id why } k id why).s.generation =
          q.s.generation := by
    intro q i T' k hidB hti hi p hp
    obtain ⟨ws, hw⟩ := markAgentWait_eq { p with effects := oweFailedFrom p.effects k id why } k id why
    rw [hw, hp]
    dsimp only
    exact enter_told hidB hti hi true default "" default
  have hX : (returnedInput x.s id).id = (x.s.tasks.getD (taskIndex x.s.tasks id).1 default).id := rfl
  obtain ⟨q1, q2, q3, q4⟩ := leftFrom_told x (x.s.tasks.getD (taskIndex x.s.tasks id).1 default)
    (lastImplementation (x.s.tasks.getD (taskIndex x.s.tasks id).1 default))
  obtain ⟨k1, k2, k3⟩ := key (leftFrom x (x.s.tasks.getD (taskIndex x.s.tasks id).1 default)
      (lastImplementation (x.s.tasks.getD (taskIndex x.s.tasks id).1 default)))
    (taskIndex x.s.tasks id).1 (returnedInput x.s id)
    (leftFrom x (x.s.tasks.getD (taskIndex x.s.tasks id).1 default)
      (lastImplementation (x.s.tasks.getD (taskIndex x.s.tasks id).1 default))).effects.length
    (by rw [q4, hX]) (by rw [q4, hX]; exact Rows.taskIndex_getD_self x.s.tasks id) (by rw [q4]; exact hlt) _ rfl
  unfold returnMoved
  exact ⟨k1.trans q1, k2.trans q2, k3.trans q3⟩

theorem toldKept_returnMoved (x : Stepping) (id : String) (why : FailedInput)
    (hlt : (taskIndex x.s.tasks id).1 < x.s.tasks.length) : ToldKept x (returnMoved x id why) := by
  obtain ⟨k1, k2, k3⟩ := returnMoved_told x id why hlt
  exact ⟨fun m hm => by rw [k1]; exact hm, k2, k3⟩

/-- One pass of `returnLacking`'s loop removes no told record and keeps the issue and the generation, whichever of its
branches it takes: the return, the hold while a task verifies, the stall's tell, the rejoin, or none. -/
theorem toldKept_lackingStep (s0 : State) (t : Task) (x : Stepping)
    (hlt : (taskIndex x.s.tasks t.id).1 < x.s.tasks.length) : ToldKept x (lackingStep s0 t x) := by
  unfold lackingStep
  repeat' split
  all_goals first
    | with_reducible exact toldKept_returnMoved x _ _ hlt
    | with_reducible exact toldKept_waitVerifying x _
    | with_reducible exact toldKept_tellGateStalled x t
    | with_reducible exact toldKept_rejoin x _
    | with_reducible exact ToldKept.refl x

theorem starts_le_of_prefix {x y : Stepping} (h : ∃ l, y.effects = x.effects ++ l) (i : String) :
    Rows.starts i x ≤ Rows.starts i y := by
  obtain ⟨l, hl⟩ := h
  simp only [Rows.starts, Rows.count, hl, List.countP_append]
  omega

/-! ## The settle's last pass, task by task -/

/-- `Y` is `X` returned by the settle's last pass: at its last implementation step, its count of returns raised, on
its line (`Returned`), entered there with its passed head (`InputEntered`), its start owed or held. -/
def ReturnedBy (st out : Stepping) (X Y : Task) : Prop :=
  Returned X Y ∧ Rows.starts X.id st < Rows.starts X.id out ∧ InputEntered X Y

/-- `Y` is `X` rejoined by the settle's last pass (`rejoinAttester`, LEGION's decision of 2026-12-17 08:05Z): where its
first attesting place is on its line, back there, running, waiting for the join of its next attempt, its Pass and
JoinAttempt raised (`Rejoined`); else as it was. Every other field is kept: where the rejoin is the gate's, its head
and snapshot ride on the join the rejoin asks, not on the task (INFRA-6532). -/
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
there with a standing read that lacks an attestation head its gate needs, INFRA-6532) stands rejoined (`RejoinedBy`),
unless it stalls at its gate (`stallsAtGate`): then it stands as it was, the told record of its stall standing
(`StalledBy`); every other task is as it was, also while a task verifies; no start and no told record is removed, and
the issue and the generation are kept (`ToldKept`). While a task verifies the pass returns, rejoins and tells nothing:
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
    -- a task verifies: the pass writes the tasks alone (`returnLacking_verifying`), so it removes no start and no told
    -- record, and no clause with no task verifying applies
    obtain ⟨L, hL, hids, hall⟩ := returnLacking_verifying st hc.1 hv
    rw [hL]
    refine ⟨by simpa using congrArg List.length hids, fun j hj => ⟨fun _ h => absurd h (by decide),
      fun _ h => absurd h (by decide), fun _ h => absurd h (by decide), fun hr hu => (hall j hj).2.2 hr hu⟩,
      fun i => Nat.le_of_eq rfl, ⟨fun _ h => h, rfl, rfl⟩⟩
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
      by_cases hu : rejoinsUnread st.s (X n) = true
      · have hi : implements (X n) = false := not_implements_of_rejoinsUnread hu
        have hu' : rejoinsUnread st.s (st.s.tasks.getD n default) = true := hu
        by_cases hs : stallsAtGate st.s (X n) = true
        · -- no task verifying, the pass tells the stall of the task at `n` and leaves it (INFRA-6532)
          have hs' : ((st.s.tasks.getD n default).state == TaskRunning &&
              gateSnapshotSame st.s (st.s.tasks.getD n default)) = true := hs
          have hstepEq : lackingStep st.s (st.s.tasks.getD n default) x =
              tellGateStalled x (st.s.tasks.getD n default) := by
            unfold lackingStep
            simp only [hguard, hu', hv, hs', Bool.not_false, Bool.true_and, Bool.and_true, Bool.false_and,
              Bool.false_eq_true, ↓reduceIte]
          rw [hstepEq] at htk'
          rw [hstepEq]
          obtain ⟨g1, -, g3, -, -, g6, -, -⟩ := tellGateStalled_spec x (st.s.tasks.getD n default)
          rw [gateStalledTold_congr _ htk.2.1 htk.2.2] at g3
          generalize tellGateStalled x (st.s.tasks.getD n default) = y at g1 g3 g6 htk' ⊢
          have hlen' : y.s.tasks.length = x.s.tasks.length := by rw [g1]
          have hcy := contract_congr hcx hlen' fun j _ => by
            rw [g1]
            exact ⟨rfl, rfl⟩
          refine ⟨hcy.1, hcy.2.trans hids, fun j hj => ⟨fun hjn hrj => ?_, fun hjn huj hsj => ?_,
            fun hjn huj hsj => ?_, fun hnot => ?_⟩,
            fun i => Nat.le_trans (hst i) (starts_le_of_prefix g6 i), htk.trans htk'⟩
          · by_cases hjn' : j = n
            · subst hjn'
              exact absurd hrj hr
            · obtain ⟨r1, r2, r3⟩ := (hall j hj).1 (by omega) hrj
              rw [g1]
              exact ⟨r1, Nat.lt_of_lt_of_le r2 (starts_le_of_prefix g6 _), r3⟩
          · by_cases hjn' : j = n
            · subst hjn'
              rw [hs] at hsj
              exact absurd hsj (by decide)
            · rw [g1]
              exact (hall j hj).2.1 (by omega) huj hsj
          · by_cases hjn' : j = n
            · subst hjn'
              exact ⟨by rw [g1]; exact hxn, g3⟩
            · exact StalledBy.step ((hall j hj).2.2.1 (by omega) huj hsj) (by rw [g1]) htk'
          · rw [g1]
            by_cases hjn' : j = n
            · subst hjn'
              exact hxn
            · exact (hall j hj).2.2.2 fun ⟨h1, h2⟩ => hnot ⟨by omega, h2⟩
        · -- the pass rejoins the task at `n` (LEGION's decision of 2026-12-17 08:05Z), no task verifying
          have hs' : ((st.s.tasks.getD n default).state == TaskRunning &&
              gateSnapshotSame st.s (st.s.tasks.getD n default)) = false := Bool.eq_false_iff.mpr hs
          have hstepEq : lackingStep st.s (st.s.tasks.getD n default) x = rejoinAttester x n := by
            unfold lackingStep
            simp only [hguard, hu', hv, hs', Bool.not_false, Bool.true_and, Bool.and_true, Bool.false_and,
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
      · -- the pass leaves the task at `n`
        have hu' : rejoinsUnread st.s (st.s.tasks.getD n default) = false := Bool.eq_false_iff.mpr hu
        have hstepEq : lackingStep st.s (st.s.tasks.getD n default) x = x := by
          unfold lackingStep
          simp only [hguard, hu', Bool.false_eq_true, ↓reduceIte]
        rw [hstepEq] at htk'
        rw [hstepEq]
        refine ⟨hcx, hids, fun j hj => ⟨fun hjn hrj => ?_, fun hjn huj hsj => ?_, fun hjn huj hsj => ?_,
          fun hnot => ?_⟩, hst, htk.trans htk'⟩
        · by_cases hjn' : j = n
          · subst hjn'; exact absurd hrj hr
          · exact (hall j hj).1 (by omega) hrj
        · by_cases hjn' : j = n
          · subst hjn'; exact absurd huj hu
          · exact (hall j hj).2.1 (by omega) huj hsj
        · by_cases hjn' : j = n
          · subst hjn'; exact absurd huj hu
          · exact (hall j hj).2.2.1 (by omega) huj hsj
        · by_cases hjn' : j = n
          · subst hjn'; exact hxn
          · exact (hall j hj).2.2.2 fun ⟨h1, h2⟩ => hnot ⟨by omega, h2⟩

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
  obtain ⟨L, hL, -, hall⟩ := returnLacking_verifying st hc.1 hv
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
stalls at its merge's gate (`stallsAtGate`: it runs, and its last join carried the snapshot its gate reads now) is not
rejoined: it stands as it was, and the told record of its stall stands after the pass (`StalledBy`, INFRA-6532). While a
task verifies the hold comes first: such a task waits for that verifying and no stall is told
(`SettleAttest.returnLacking_verifying_rejoin`, `RejoinRecordsHold`). -/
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

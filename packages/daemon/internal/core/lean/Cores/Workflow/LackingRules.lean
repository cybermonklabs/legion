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
otherwise as before. On 2026-12-20 at 01:54:16Z (#9982: no work reads inputs that have not passed): a task the pass
returns whose join is not ready goes back through a join wait (`returnToJoin`), so its start waits for its join.

- `returnLacking_spec`: the settle's last pass (`returnLacking`) returns each task `returnsLacking` names to its last
  implementation step, its count of returns raised: where its join is ready entered with its start owed or held
  (`ReturnedBy`), else running and waiting for its join, owed nothing and no start of it emitted (`JoinWaitedBy`);
  rejoins each task `rejoinsUnread` names (`RejoinedBy`), owed nothing where it enters a step (`OwesNone`); and leaves
  every other task as it was. Those moves require no verifier. `returnLacking_returns` states the two return cases
  over a pass (`ReturnsLacking`); `returnLacking_holds` states what the pass does instead while a task verifies.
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

/-- `Y` is `X` returned by the settle's last pass: at its last implementation step, its count of returns raised, on
its line (`Returned`), entered there with its passed head (`InputEntered`), its start owed or held. -/
def ReturnedBy (st out : Stepping) (X Y : Task) : Prop :=
  Returned X Y ∧ Rows.starts X.id st < Rows.starts X.id out ∧ InputEntered X Y

/-- `Y` is `X` rejoined by the settle's last pass (`rejoinAttester`, LEGION's decision of 2026-12-17 08:05Z): where its
first attesting place is on its line, back there, running, waiting for the join of its next attempt, its Pass and
JoinAttempt raised (`Rejoined`); else as it was. -/
def RejoinedBy (X Y : Task) : Prop :=
  ((stepAt X (firstAttesting X)).2 = true → Y = Rejoined X) ∧ ((stepAt X (firstAttesting X)).2 = false → Y = X)

/-- The rejoin of the task at `n`, which implements nothing, where no task verifies (`aTaskVerifies`): only index `n`
written (`RejoinedBy`), no start removed. -/
theorem rejoinAttester_spec (x : Stepping) (n : Nat) (hn : n < x.s.tasks.length)
    (hi : implements (x.s.tasks.getD n default) = false) (hv : aTaskVerifies x.s.tasks = false) :
    (rejoinAttester x n).s.tasks.length = x.s.tasks.length ∧
    (∀ j, j ≠ n → (rejoinAttester x n).s.tasks.getD j default = x.s.tasks.getD j default) ∧
    RejoinedBy (x.s.tasks.getD n default) ((rejoinAttester x n).s.tasks.getD n default) ∧
    ∀ i, Rows.starts i x ≤ Rows.starts i (rejoinAttester x n) := by
  by_cases hok : (stepAt (x.s.tasks.getD n default) (firstAttesting (x.s.tasks.getD n default))).2 = true
  · rw [rejoin_full x n hi hok]
    refine ⟨by simp [rejoinedFrom, hv], fun j hj => ?_, ⟨fun _ => ?_, fun h => absurd hok (by rw [h]; decide)⟩,
      fun i => ?_⟩
    · simp [rejoinedFrom, hv, List.getD_eq_getElem?_getD, List.getElem?_set_ne (Ne.symm hj)]
    · simp [rejoinedFrom, hv, List.getD_eq_getElem?_getD, hn]
    · simp only [rejoinedFrom, hv, Bool.false_eq_true, ↓reduceIte, Rows.starts, Rows.count, List.countP_append]
      omega
  · rw [rejoin_noop x n (Bool.eq_false_iff.mpr hok)]
    exact ⟨rfl, fun _ _ => rfl, ⟨fun h => absurd h hok, fun _ => rfl⟩, fun _ => Nat.le_refl _⟩

/-! ## The return through a join wait

LEGION's ruling of 2026-12-20 01:54:16Z (#9982: no work reads inputs that have not passed): a task the pass returns
whose join is not ready goes back to its last implementation step through a join wait (`returnToJoin`): its start waits
for the join of its inputs instead of being owed at once. Only a task whose own pull request moved after its pass can be
one: the read the other return cases name needs a ready join (`readLacksInput`, `unreadable`). -/

/-- `X` returned through a join wait to `place`: there, running, waiting for its join, its Pass and JoinAttempt raised;
every other field kept. -/
def WaitsAtJoin (X : Task) (place : Int64) : Task :=
  { X with «at» := place, state := TaskRunning, wait := WaitJoin, pass := X.pass + 1, joinAttempt := X.joinAttempt + 1 }

/-- The return through a join wait of the task at `k` to `place` (`returnToJoin`), where `place` is a step of its line:
each task owed for it mooted as entry superseded; then it waits for its join at `place` (`WaitsAtJoin`); then its join is
asked there, from where it stood. -/
def waitsAtJoinFrom (X : Stepping) (k : Nat) (place : Int64) : Stepping :=
  let T := X.s.tasks.getD k default
  let owedT := X.s.owed.filter fun o => o.task == T.id
  let L := lastAfter X.s.lastEffect owedT
  let step := (stepAt T place).1
  { s := { X.s with
      tasks := X.s.tasks.set k (WaitsAtJoin T place), owed := X.s.owed.filter (fun o => !(o.task == T.id)),
      lastEffect := L + 1 },
    effects := X.effects ++ emitted (mootOf X.s.issue Core.EntrySuperseded) X.s.lastEffect owedT ++
      [{ (default : Effect) with
          id := L + 1, kind := EffectJoin,
          join := { task := T.id, attempt := T.joinAttempt + 1, role := step.role, place, phase := step.phase,
                    «from» := standing T, reason := movedHeadJoinReason } }],
    «at» := X.«at» }

theorem returnToJoin_waits (x : Stepping) (n : Nat) (place : Int64)
    (hok : (stepAt (x.s.tasks.getD n default) place).2 = true) :
    returnToJoin x n place = waitsAtJoinFrom x n place := by
  unfold returnToJoin waitsAtJoinFrom WaitsAtJoin
  dsimp only [Id.run, pure, bind]
  generalize hT : x.s.tasks.getD n default = T at hok ⊢
  generalize hS : stepAt T place = p at hok ⊢
  obtain ⟨step, ok⟩ := p
  dsimp only at hok ⊢
  subst hok
  simp only [Bool.not_true, Bool.false_eq_true, ↓reduceIte, Workflow.emit_eq, Workflow.mootOwed_eq, putTask,
    List.append_assoc, List.singleton_append]

theorem returnToJoin_stays (x : Stepping) (n : Nat) (place : Int64)
    (hok : (stepAt (x.s.tasks.getD n default) place).2 = false) : returnToJoin x n place = x := by
  unfold returnToJoin
  dsimp only [Id.run, pure, bind]
  generalize x.s.tasks.getD n default = T at hok ⊢
  generalize stepAt T place = p at hok ⊢
  obtain ⟨step, ok⟩ := p
  dsimp only at hok ⊢
  subst hok
  simp

/-- The withdrawals of a pass over owed tasks are no start. -/
theorem countP_moots (i issue : String) (by_ : Core.Withdrawal) (last : Core.EffectID) (l : List Owed) :
    (emitted (mootOf issue by_) last l).countP (isStart i) = 0 :=
  List.countP_eq_zero.2 fun f hf => by simp [moot_not_start i f (mem_emitted_moot hf).1]

/-- A return through a join wait appends its withdrawals and its join alone: no start. -/
theorem waitsAtJoinFrom_effects (x : Stepping) (n : Nat) (place : Int64) :
    (∃ rest, (waitsAtJoinFrom x n place).effects = x.effects ++ rest) ∧
      ∀ i, Rows.starts i (waitsAtJoinFrom x n place) = Rows.starts i x := by
  refine ⟨⟨_, List.append_assoc _ _ _⟩, fun i => ?_⟩
  show (x.effects ++ _ ++ _).countP (isStart i) = x.effects.countP (isStart i)
  rw [List.countP_append, List.countP_append, countP_moots]
  simp [isStart, EffectJoin, EffectOweTask, EffectAwaitAgent, EffectAwaitChildren]

/-- A rejoin of a task that implements nothing appends its withdrawals and its join alone: no start. -/
theorem rejoinAttester_effects (x : Stepping) (n : Nat) (hi : implements (x.s.tasks.getD n default) = false) :
    (∃ rest, (rejoinAttester x n).effects = x.effects ++ rest) ∧
      ∀ i, Rows.starts i (rejoinAttester x n) = Rows.starts i x := by
  by_cases hok : (stepAt (x.s.tasks.getD n default) (firstAttesting (x.s.tasks.getD n default))).2 = true
  · rw [rejoin_full x n hi hok]
    cases hv : aTaskVerifies x.s.tasks
    · simp only [rejoinedFrom, hv, Bool.false_eq_true, ↓reduceIte]
      refine ⟨⟨_, List.append_assoc _ _ _⟩, fun i => ?_⟩
      show (x.effects ++ _ ++ _).countP (isStart i) = x.effects.countP (isStart i)
      rw [List.countP_append, List.countP_append, countP_moots]
      simp [isStart, EffectJoin, EffectOweTask, EffectAwaitAgent, EffectAwaitChildren]
    · simp only [rejoinedFrom, hv, ↓reduceIte]
      rcases waitVerifying_cases x n with e | ⟨-, e⟩ <;>
        rw [e] <;> exact ⟨⟨[], (List.append_nil _).symm⟩, fun _ => rfl⟩
  · rw [rejoin_noop x n (Bool.eq_false_iff.mpr hok)]
    exact ⟨⟨[], (List.append_nil _).symm⟩, fun _ => rfl⟩

/-- A rejoin of a task that implements nothing owes no task its input did not; where it enters a step, it owes that
task nothing. -/
theorem rejoinAttester_owed (x : Stepping) (n : Nat) (hi : implements (x.s.tasks.getD n default) = false) :
    (∀ o ∈ (rejoinAttester x n).s.owed, o ∈ x.s.owed) ∧
      (aTaskVerifies x.s.tasks = false →
        (stepAt (x.s.tasks.getD n default) (firstAttesting (x.s.tasks.getD n default))).2 = true →
        ∀ o ∈ (rejoinAttester x n).s.owed, o.task ≠ (x.s.tasks.getD n default).id) := by
  by_cases hok : (stepAt (x.s.tasks.getD n default) (firstAttesting (x.s.tasks.getD n default))).2 = true
  · rw [rejoin_full x n hi hok]
    cases hv : aTaskVerifies x.s.tasks
    · simp only [rejoinedFrom, hv, Bool.false_eq_true, ↓reduceIte]
      refine ⟨fun o ho => (List.mem_filter.1 ho).1, fun _ _ o ho he => ?_⟩
      have h := (List.mem_filter.1 ho).2
      simp [he] at h
    · refine ⟨?_, fun h => absurd h (by decide)⟩
      simp only [rejoinedFrom, hv, ↓reduceIte]
      rcases waitVerifying_cases x n with e | ⟨-, e⟩ <;> rw [e] <;> exact fun o ho => ho
  · rw [rejoin_noop x n (Bool.eq_false_iff.mpr hok)]
    exact ⟨fun o ho => ho, fun _ h => absurd h hok⟩

/-- A task's leaving of its place owes no task its input did not. -/
theorem leftFrom_owed_sub (st : Stepping) (t : Task) (d : Int64) :
    ∀ o ∈ (leftFrom st t d).s.owed, o ∈ st.s.owed := by
  unfold leftFrom
  split
  · rw [Workflow.mootOwed_eq]
    intro o ho
    exact (List.mem_filter.1 ho).1
  · exact fun o ho => ho

/-- An entry owes no task but the entered one anew: each task its state owes, `B` owed, or it is the entered task's. -/
theorem entry_owes_only {B : Stepping} {i : Nat} {T' : Task} {mb : Bool} {c : Handoff} {reason : String}
    {ended : Notice} {suffix : List Effect} {s' : State} {effs : List Effect}
    (h : Entry B i T' mb c reason ended suffix s' effs) : ∀ o ∈ s'.owed, o ∈ B.s.owed ∨ o.task = T'.id := by
  have hout : ∀ {next : State} {last : Core.EffectID} {ra : List AgentOccupant} {pre suf : List Effect},
      EntryOutput next last ra pre suf s' effs → s'.owed = next.owed :=
    fun ho => by rw [ho.1]
  have same : ∀ {next : State} {last : Core.EffectID} {ra : List AgentOccupant} {pre suf : List Effect},
      EntryOutput next last ra pre suf s' effs → next.owed = B.s.owed →
        ∀ o ∈ s'.owed, o ∈ B.s.owed ∨ o.task = T'.id :=
    fun ho hn o hm => Or.inl (by rw [← hn, ← hout ho]; exact hm)
  have filt : ∀ {next : State} {last : Core.EffectID} {ra : List AgentOccupant} {pre suf : List Effect}
      (extra : List Owed), (∀ o ∈ extra, o.task = T'.id) → EntryOutput next last ra pre suf s' effs →
      next.owed = B.s.owed.filter (fun o =>
        !(o.task == T'.id && o.place == T'.«at» && o.role == (stepAt T' T'.«at»).1.role)) ++ extra →
      ∀ o ∈ s'.owed, o ∈ B.s.owed ∨ o.task = T'.id :=
    fun extra hx ho hn o hm => by
      rw [hout ho, hn] at hm
      rcases List.mem_append.1 hm with h' | h'
      · exact Or.inl (List.mem_filter.1 h').1
      · exact Or.inr (hx o h')
  unfold Entry at h
  dsimp only at h
  obtain ⟨h1, h2, h3, h4, h5, h6, h7⟩ := h
  cases hh : (retroHoldOf B.s T').2
  · cases hc : childrenHold B T' ended.phase
    · by_cases ha : (stepAt T' T'.«at»).1.phase = Accepting
      · exact same (h3 hh hc ha) rfl
      · refine by_prop (h4 hh hc ha)
          (fun hb => And.intro (h5 hh hc ha hb) (And.intro (h6 hh hc ha hb) (h7 hh hc ha hb)))
          (fun ho => filt [] (by simp) ho (List.append_nil _).symm) (fun hr => ?_)
        obtain ⟨i5, i6, i7⟩ := hr
        refine by_bool i5 (fun ht => And.intro (i6 ht) (i7 ht))
          (fun ho => filt [] (by simp) ho (List.append_nil _).symm) (fun hr => ?_)
        obtain ⟨j6, j7⟩ := hr
        exact by_bool j6 j7 (fun ho => filt [] (by simp) ho (List.append_nil _).symm)
          (fun ho => filt _ (fun o ho' => by rw [List.mem_singleton.1 ho']) ho rfl)
    · exact same (h2 hh hc) rfl
  · exact same (h1 hh) rfl

/-- One return of the settle's last pass to the last implementation step of the task `id` at index `k`, that step no
acceptance, retro or merge (`returnInput`, as `returnMoved` writes it): it appends effects only, among them one start of
`id` and none of another task, and owes no task anew but `id`. -/
theorem returnInput_frame (st : Stepping) (id : String) (why : FailedInput) (k : Nat)
    (hkk : (taskIndex st.s.tasks id).1 = k) (hk : k < st.s.tasks.length) (hid : (st.s.tasks.getD k default).id = id)
    (ha : (stepAt (st.s.tasks.getD k default) (lastImplementation (st.s.tasks.getD k default))).1.phase ≠ Accepting)
    (hr : (stepAt (st.s.tasks.getD k default) (lastImplementation (st.s.tasks.getD k default))).1.phase ≠ Retro)
    (hm : (stepAt (st.s.tasks.getD k default) (lastImplementation (st.s.tasks.getD k default))).1.phase ≠ Merging) :
    let out := returnInput st id (lastImplementation (st.s.tasks.getD k default)) why default
    (∃ rest, out.effects = st.effects ++ rest) ∧ (∀ i, Rows.starts i out = Rows.starts i st + Rows.one id i) ∧
      ∀ o ∈ out.s.owed, o ∈ st.s.owed ∨ o.task = id := by
  intro out
  have hout : out = returnMoved st id why := by
    show returnInput st id (lastImplementation (st.s.tasks.getD k default)) why default = _
    rw [← hkk, returnInput_moved]
  rw [hout]
  unfold returnMoved returnedInput
  simp only [hkk]
  generalize hX : st.s.tasks.getD k default = X at ha hr hm hid ⊢
  have hS := SettleFrame.same_leftFrom st X (lastImplementation X)
  have hqo := leftFrom_owed_sub st X (lastImplementation X)
  have hqs : ∀ i, Rows.starts i (leftFrom st X (lastImplementation X)) = Rows.starts i st := fun i =>
    count_leftFrom _ (moot_not_start i) st X _
  generalize leftFrom st X (lastImplementation X) = q at hS hqo hqs ⊢
  obtain ⟨hqt, -, -, l1, hqe⟩ := hS
  have hMid : ({ X with «at» := lastImplementation X, state := TaskRunning, wait := "", pass := X.pass + 1 } : Task).id =
      id := hid
  have hMs : stepAt ({ X with «at» := lastImplementation X, state := TaskRunning, wait := "", pass := X.pass + 1 } : Task)
      ({ X with «at» := lastImplementation X, state := TaskRunning, wait := "", pass := X.pass + 1 } : Task).«at» =
      stepAt X (lastImplementation X) := rfl
  generalize ({ X with «at» := lastImplementation X, state := TaskRunning, wait := "", pass := X.pass + 1 } : Task) = M
    at hMid hMs ⊢
  have hqk : k < q.s.tasks.length := by rw [hqt]; exact hk
  have hidB : (q.s.tasks.getD k default).id = M.id := by rw [hqt, hX, hMid, hid]
  have hti : (taskIndex q.s.tasks M.id).1 = k := by rw [hqt, hMid, hkk]
  obtain ⟨-, -, -, hE⟩ := enters hidB hti hqk true (default : Handoff) "" (default : Notice)
  have hkey : key M = key ((putTask q.s.tasks k M).getD (taskIndex (putTask q.s.tasks k M) M.id).1 default) := by
    unfold putTask
    rw [Workflow.taskIndex_set hidB, hti, Workflow.getD_set_self hqk]
  have hEs := fun i => starts_enter_exact i { q with s.tasks := putTask q.s.tasks k M } M true (default : Handoff) ""
    (default : Notice) hkey (by rw [hMs]; exact ha) (by rw [hMs]; exact hr) (by rw [hMs]; exact hm)
  obtain ⟨-, -, m, hEe⟩ := enter_append { q with s.tasks := putTask q.s.tasks k M } M true (default : Handoff) ""
    (default : Notice)
  have hEe' : (enter { q with s.tasks := putTask q.s.tasks k M } M true (default : Handoff) "" (default : Notice)).effects =
      q.effects ++ m := hEe
  have hEo : ∀ o ∈ (enter { q with s.tasks := putTask q.s.tasks k M } M true (default : Handoff) ""
      (default : Notice)).s.owed, o ∈ q.s.owed ∨ o.task = id :=
    fun o ho => (entry_owes_only hE o ho).imp_right fun h => h.trans hMid
  generalize enter { q with s.tasks := putTask q.s.tasks k M } M true (default : Handoff) "" (default : Notice) = E
    at hEs hEe' hEo ⊢
  obtain ⟨ws, hw⟩ := markAgentWait_eq { E with effects := oweFailedFrom E.effects q.effects.length id why }
    q.effects.length id why
  rw [hw]
  obtain ⟨m', hm'⟩ := oweFailedFrom_prefix E.effects q.effects.length id why
  refine ⟨⟨l1 ++ m', ?_⟩, fun i => ?_, fun o ho => ?_⟩
  · show oweFailedFrom E.effects q.effects.length id why = _
    rw [hm', hEe', List.take_left, hqe, List.append_assoc]
  · show (oweFailedFrom E.effects q.effects.length id why).countP (isStart i) = _
    rw [countP_oweFailedFrom (isStart i) (isStart_failed i)]
    have h1 := hEs i
    rw [hMid] at h1
    have h2 : Rows.starts i ({ q with s.tasks := putTask q.s.tasks k M } : Stepping) = Rows.starts i q := rfl
    rw [h2, hqs i] at h1
    exact h1
  · rcases hEo o ho with h | h
    · exact Or.inl (hqo o h)
    · exact Or.inr h

/-- The pass from `st` to `out` leaves `X` owed nothing and emits no start of it: as many starts of `X`'s id among the
effects as `st` had, and none owed. -/
def OwesNone (st out : Stepping) (X : Task) : Prop :=
  Rows.starts X.id out = Rows.starts X.id st ∧ ∀ o ∈ out.s.owed, o.task ≠ X.id

/-- A further pass that adds no start of another task than `id`'s and owes no task anew but `id` keeps `OwesNone` of
each task of another id. -/
theorem OwesNone.keep {st x y : Stepping} {X : Task} {id : String} (hne : id ≠ X.id)
    (hs : ∀ i, i ≠ id → Rows.starts i y = Rows.starts i x) (ho : ∀ o ∈ y.s.owed, o ∈ x.s.owed ∨ o.task = id)
    (h : OwesNone st x X) : OwesNone st y X := by
  refine ⟨(hs X.id (Ne.symm hne)).trans h.1, fun o hoy => ?_⟩
  rcases ho o hoy with hx | he
  · exact h.2 o hx
  · rw [he]; exact hne

/-- `Y` is `X` returned by the settle's last pass through a join wait (`returnToJoin`, LEGION 2026-12-20 01:54:16Z):
at its last implementation step, running, waiting for its join, its Pass and JoinAttempt raised, every other field kept
(`WaitsAtJoin`); owed nothing, and no start of it emitted (`OwesNone`): its start waits for its join. -/
def JoinWaitedBy (st out : Stepping) (X Y : Task) : Prop :=
  Y = WaitsAtJoin X (lastImplementation X) ∧ OwesNone st out X

/-- With no verifier, the last pass returns a task through an ordinary start if its join is ready or through a
join wait otherwise, and rejoins an attester at its first attesting place. A task in neither case is unchanged
even while a task verifies. The pass only appends effects and never removes a start; `returnLacking_verifying`
describes the holds. -/
theorem returnLacking_spec (st : Stepping) (hc : Contract st.s) :
    let out := returnLacking st
    out.s.tasks.length = st.s.tasks.length ∧
    (∀ j < st.s.tasks.length,
      (returnsLacking st.s (st.s.tasks.getD j default) = true → aTaskVerifies st.s.tasks = false →
        (readInputs st.s (st.s.tasks.getD j default)).2 = true →
        ReturnedBy st out (st.s.tasks.getD j default) (out.s.tasks.getD j default)) ∧
      (rejoinsUnread st.s (st.s.tasks.getD j default) = true → aTaskVerifies st.s.tasks = false →
        RejoinedBy (st.s.tasks.getD j default) (out.s.tasks.getD j default)) ∧
      (returnsLacking st.s (st.s.tasks.getD j default) = false →
        rejoinsUnread st.s (st.s.tasks.getD j default) = false →
        out.s.tasks.getD j default = st.s.tasks.getD j default) ∧
      (returnsLacking st.s (st.s.tasks.getD j default) = true → aTaskVerifies st.s.tasks = false →
        (readInputs st.s (st.s.tasks.getD j default)).2 = false →
        JoinWaitedBy st out (st.s.tasks.getD j default) (out.s.tasks.getD j default)) ∧
      (rejoinsUnread st.s (st.s.tasks.getD j default) = true → aTaskVerifies st.s.tasks = false →
        (stepAt (st.s.tasks.getD j default) (firstAttesting (st.s.tasks.getD j default))).2 = true →
        OwesNone st out (st.s.tasks.getD j default))) ∧
    (∀ i, Rows.starts i st ≤ Rows.starts i out) ∧ ∃ rest, out.effects = st.effects ++ rest := by
  dsimp only
  cases hv : aTaskVerifies st.s.tasks
  case true =>
    obtain ⟨L, hL, hids, hall⟩ := returnLacking_verifying st hc.1 hv
    rw [hL]
    refine ⟨by simpa using congrArg List.length hids, fun j hj => ⟨fun _ h => absurd h (by decide),
      fun _ h => absurd h (by decide), fun hr hu => (hall j hj).2.2 hr hu,
      fun _ h => absurd h (by decide), fun _ h => absurd h (by decide)⟩,
      fun _ => Nat.le_refl _, [], (List.append_nil _).symm⟩
  have hnd := hc.1
  let X := fun j => st.s.tasks.getD j default
  have hne : ∀ j n, j < st.s.tasks.length → n < st.s.tasks.length → j ≠ n → (X n).id ≠ (X j).id := by
    intro j n hj hn hjn he
    have h1 := taskIndex_nodup hnd hj
    have h2 := taskIndex_nodup hnd hn
    have : (taskIndex st.s.tasks (X n).id).1 = (taskIndex st.s.tasks (X j).id).1 := by rw [he]
    exact hjn (h1.symm.trans (this.symm.trans h2))
  let P : Nat → Stepping → Prop := fun n x =>
    Contract x.s ∧ x.s.tasks.map (·.id) = st.s.tasks.map (·.id) ∧
    (∀ j < st.s.tasks.length,
      (j < n → returnsLacking st.s (X j) = true → (readInputs st.s (X j)).2 = true →
        ReturnedBy st x (X j) (x.s.tasks.getD j default)) ∧
      (j < n → rejoinsUnread st.s (X j) = true → RejoinedBy (X j) (x.s.tasks.getD j default)) ∧
      (¬ (j < n ∧ (returnsLacking st.s (X j) = true ∨ rejoinsUnread st.s (X j) = true)) →
        x.s.tasks.getD j default = X j) ∧
      (j < n → returnsLacking st.s (X j) = true → (readInputs st.s (X j)).2 = false →
        JoinWaitedBy st x (X j) (x.s.tasks.getD j default)) ∧
      (j < n → rejoinsUnread st.s (X j) = true → (stepAt (X j) (firstAttesting (X j))).2 = true →
        OwesNone st x (X j)) ∧
      (n ≤ j → Rows.starts (X j).id x = Rows.starts (X j).id st)) ∧
    (∀ i, Rows.starts i st ≤ Rows.starts i x) ∧ ∃ rest, x.effects = st.effects ++ rest
  have hfin : ∀ x, P st.s.tasks.length x →
      x.s.tasks.length = st.s.tasks.length ∧
      (∀ j < st.s.tasks.length,
        (returnsLacking st.s (X j) = true → false = false → (readInputs st.s (X j)).2 = true →
          ReturnedBy st x (X j) (x.s.tasks.getD j default)) ∧
        (rejoinsUnread st.s (X j) = true → false = false → RejoinedBy (X j) (x.s.tasks.getD j default)) ∧
        (returnsLacking st.s (X j) = false → rejoinsUnread st.s (X j) = false → x.s.tasks.getD j default = X j) ∧
        (returnsLacking st.s (X j) = true → false = false → (readInputs st.s (X j)).2 = false →
          JoinWaitedBy st x (X j) (x.s.tasks.getD j default)) ∧
        (rejoinsUnread st.s (X j) = true → false = false →
          (stepAt (X j) (firstAttesting (X j))).2 = true → OwesNone st x (X j))) ∧
      (∀ i, Rows.starts i st ≤ Rows.starts i x) ∧ ∃ rest, x.effects = st.effects ++ rest := by
    rintro x ⟨-, hids, hall, hst, hpre⟩
    refine ⟨by simpa using congrArg List.length hids, fun j hj => ⟨fun hr _ hy => (hall j hj).1 hj hr hy,
      fun hu _ => (hall j hj).2.1 hj hu, fun hr hu => (hall j hj).2.2.1 (by simp [hr, hu]),
      fun hr _ hy => (hall j hj).2.2.2.1 hj hr hy, fun hu _ hok => (hall j hj).2.2.2.2.1 hj hu hok⟩, hst, hpre⟩
  rw [returnLacking_eq]
  split
  · rename_i hg
    simp only [Bool.or_eq_true, Bool.not_eq_true'] at hg
    have hr0 : ∀ j, returnsLacking st.s (st.s.tasks.getD j default) = false := fun j => by
      unfold returnsLacking
      rcases hg with hg | hg <;> simp [hg]
    have hu0 : ∀ j, rejoinsUnread st.s (st.s.tasks.getD j default) = false := fun j => by
      unfold rejoinsUnread
      rcases hg with hg | hg <;> simp [hg]
    refine ⟨rfl, fun j _ => ⟨fun hr _ _ => ?_, fun hu _ => ?_, fun _ _ => rfl, fun hr _ _ => ?_, fun hu _ _ => ?_⟩,
      fun _ => Nat.le_refl _, [], (List.append_nil _).symm⟩
    · exact absurd ((hr0 j).symm.trans hr) (by decide)
    · exact absurd ((hu0 j).symm.trans hu) (by decide)
    · exact absurd ((hr0 j).symm.trans hr) (by decide)
    · exact absurd ((hu0 j).symm.trans hu) (by decide)
  · refine hfin _ (SettleFrame.forIn_pos st.s.tasks st _ P ⟨hc, rfl, fun j _ => ⟨fun h => absurd h (Nat.not_lt_zero _),
      fun h => absurd h (Nat.not_lt_zero _), fun _ => rfl, fun h => absurd h (Nat.not_lt_zero _),
      fun h => absurd h (Nat.not_lt_zero _), fun _ => rfl⟩, fun _ => Nat.le_refl _, [], (List.append_nil _).symm⟩ ?_)
    intro n hn x hx
    refine ⟨lackingStep st.s (st.s.tasks.getD n default) x, rfl, ?_⟩
    obtain ⟨hcx, hids, hall, hst, hpre⟩ := hx
    have hlenx : x.s.tasks.length = st.s.tasks.length := by simpa using congrArg List.length hids
    have hxn : x.s.tasks.getD n default = X n := (hall n hn).2.2.1 (by omega)
    have hidn : (x.s.tasks.getD n default).id = (st.s.tasks.getD n default).id := by rw [hxn]
    have hkk : (taskIndex x.s.tasks (st.s.tasks.getD n default).id).1 = n := by
      rw [← hidn]
      exact taskIndex_nodup hcx.1 (by omega)
    have hlt : lackingTask x (st.s.tasks.getD n default) = X n := by
      show x.s.tasks.getD (taskIndex x.s.tasks (st.s.tasks.getD n default).id).1 default = X n
      rw [hkk, hxn]
    have hsn : Rows.starts (X n).id x = Rows.starts (X n).id st := (hall n hn).2.2.2.2.2 (Nat.le_refl _)
    -- a pass of the loop that writes index `n` alone, adds no start of another task, owes no other task anew, removes
    -- no start and appends its effects keeps what the loop says of every other task
    have keep : ∀ y : Stepping, Contract y.s → y.s.tasks.map (·.id) = st.s.tasks.map (·.id) →
        (∀ j, j ≠ n → y.s.tasks.getD j default = x.s.tasks.getD j default) →
        (∀ i, i ≠ (X n).id → Rows.starts i y = Rows.starts i x) →
        (∀ o ∈ y.s.owed, o ∈ x.s.owed ∨ o.task = (X n).id) →
        (∀ i, Rows.starts i x ≤ Rows.starts i y) → (∃ rest, y.effects = x.effects ++ rest) →
        (returnsLacking st.s (X n) = true → (readInputs st.s (X n)).2 = true →
          ReturnedBy st y (X n) (y.s.tasks.getD n default)) →
        (rejoinsUnread st.s (X n) = true → RejoinedBy (X n) (y.s.tasks.getD n default)) →
        (returnsLacking st.s (X n) = false → rejoinsUnread st.s (X n) = false → y.s.tasks.getD n default = X n) →
        (returnsLacking st.s (X n) = true → (readInputs st.s (X n)).2 = false →
          JoinWaitedBy st y (X n) (y.s.tasks.getD n default)) →
        (rejoinsUnread st.s (X n) = true → (stepAt (X n) (firstAttesting (X n))).2 = true →
          OwesNone st y (X n)) →
        P (n + 1) y := by
      intro y hcy hidy hoth hs ho hge hy k1 k2 k3 k4 k5
      obtain ⟨r1, e1⟩ := hpre
      obtain ⟨r2, e2⟩ := hy
      refine ⟨hcy, hidy, fun j hj => ⟨fun hjn hrj hyj => ?_, fun hjn huj => ?_, fun hnot => ?_,
        fun hjn hrj hyj => ?_, fun hjn huj hok => ?_, fun hjn => ?_⟩, fun i => Nat.le_trans (hst i) (hge i),
        r1 ++ r2, by rw [e2, e1, List.append_assoc]⟩
      · by_cases hjn' : j = n
        · subst hjn'; exact k1 hrj hyj
        · obtain ⟨q1, q2, q3⟩ := (hall j hj).1 (by omega) hrj hyj
          rw [hoth j hjn']
          exact ⟨q1, Nat.lt_of_lt_of_le q2 (hge _), q3⟩
      · by_cases hjn' : j = n
        · subst hjn'; exact k2 huj
        · rw [hoth j hjn']; exact (hall j hj).2.1 (by omega) huj
      · by_cases hjn' : j = n
        · subst hjn'
          have hr0 : returnsLacking st.s (X j) = false := by
            cases h : returnsLacking st.s (X j)
            · rfl
            · exact absurd ⟨Nat.lt_succ_self _, Or.inl h⟩ hnot
          have hu0 : rejoinsUnread st.s (X j) = false := by
            cases h : rejoinsUnread st.s (X j)
            · rfl
            · exact absurd ⟨Nat.lt_succ_self _, Or.inr h⟩ hnot
          exact k3 hr0 hu0
        · rw [hoth j hjn']; exact (hall j hj).2.2.1 fun ⟨h1, h2⟩ => hnot ⟨by omega, h2⟩
      · by_cases hjn' : j = n
        · subst hjn'; exact k4 hrj hyj
        · obtain ⟨q1, q2⟩ := (hall j hj).2.2.2.1 (by omega) hrj hyj
          rw [hoth j hjn']
          exact ⟨q1, OwesNone.keep (hne j n hj hn hjn') hs ho q2⟩
      · by_cases hjn' : j = n
        · subst hjn'; exact k5 huj hok
        · exact OwesNone.keep (hne j n hj hn hjn') hs ho ((hall j hj).2.2.2.2.1 (by omega) huj hok)
      · rw [hs _ (Ne.symm (hne j n hj hn (by omega)))]
        exact (hall j hj).2.2.2.2.2 (by omega)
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
      have k2 : rejoinsUnread st.s (X n) = true → False := fun huj => by
        rw [not_implements_of_rejoinsUnread huj] at himp
        exact absurd himp (by decide)
      by_cases hy : (readInputs st.s (X n)).2 = true
      · -- its join is ready: it returns through the ordinary start
        have hy' : (readInputs st.s (st.s.tasks.getD n default)).2 = true := hy
        have hstepEq : lackingStep st.s (st.s.tasks.getD n default) x =
            returnInput x (st.s.tasks.getD n default).id (lastImplementation (X n))
              (lackingWhy st.s (st.s.tasks.getD n default) (X n)) default := by
          unfold lackingStep
          simp only [hguard, hv, hy', Bool.false_eq_true, ↓reduceIte]
          rw [← returnInput_moved, hlt]
          show returnInput x _ (lastImplementation (x.s.tasks.getD (taskIndex x.s.tasks _).1 default)) _ default = _
          rw [hkk, hxn]
        rw [hstepEq]
        obtain ⟨hlen', hothers, hkey, hstl, hge, hent⟩ := returnInput_spec x (st.s.tasks.getD n default).id
          (lastImplementation (X n)) (lackingWhy st.s (st.s.tasks.getD n default) (X n)) default n hkk (by omega) hidn
          (by rw [hxn]; exact ha) (by rw [hxn]; exact hrr) (by rw [hxn]; exact hm)
        obtain ⟨hpre', hS, hO⟩ := returnInput_frame x (st.s.tasks.getD n default).id
          (lackingWhy st.s (st.s.tasks.getD n default) (X n)) n hkk (by omega) hidn
          (by rw [hxn]; exact ha) (by rw [hxn]; exact hrr) (by rw [hxn]; exact hm)
        rw [hxn] at hkey hent hpre' hS hO
        have hkeyR : Returned (X n) ((returnInput x (st.s.tasks.getD n default).id (lastImplementation (X n))
            (lackingWhy st.s (st.s.tasks.getD n default) (X n)) default).s.tasks.getD n default) := hkey
        generalize returnInput x (st.s.tasks.getD n default).id (lastImplementation (X n))
          (lackingWhy st.s (st.s.tasks.getD n default) (X n)) default = y
          at hlen' hothers hkeyR hstl hge hent hpre' hS hO ⊢
        have hyx : ∀ j, j ≠ n → y.s.tasks.getD j default = x.s.tasks.getD j default := hothers
        have hcy := contract_congr hcx hlen' fun j hj => by
          by_cases hjn : j = n
          · subst hjn
            have hk : key (y.s.tasks.getD j default) =
                ((X j).id, lastImplementation (X j), (X j).pass + 1, (X j).line) := hkeyR
            simp only [key, Prod.mk.injEq] at hk
            rw [hxn]
            exact ⟨hk.1, hk.2.2.2⟩
          · rw [hyx j hjn]
            exact ⟨rfl, rfl⟩
        exact keep y hcy.1 (hcy.2.trans hids) hyx
          (fun i hi => by rw [hS i, Rows.one, ite_eq_right (fun h => hi h.symm), Nat.add_zero]) hO hge hpre'
          (fun _ _ => ⟨hkeyR, Nat.lt_of_le_of_lt (hst _) hstl, hent⟩) (fun huj => (k2 huj).elim)
          (fun hr0 _ => absurd (hr0.symm.trans hr) (by decide)) (fun _ hy0 => absurd (hy0.symm.trans hy) (by decide))
          (fun huj _ => (k2 huj).elim)
      · -- its join is not ready: it returns through a join wait (LEGION 2026-12-20 01:54:16Z)
        have hy0 : (readInputs st.s (X n)).2 = false := Bool.eq_false_iff.mpr hy
        have hy' : (readInputs st.s (st.s.tasks.getD n default)).2 = false := hy0
        have hstepEq : lackingStep st.s (st.s.tasks.getD n default) x =
            returnToJoin x n (lastImplementation (X n)) := by
          unfold lackingStep
          simp only [hguard, hv, hy', Bool.false_eq_true, ↓reduceIte]
          rw [hlt, hkk]
        have hok : (stepAt (x.s.tasks.getD n default) (lastImplementation (X n))).2 = true := by
          rw [hxn]; exact hstep.1
        rw [hstepEq, returnToJoin_waits x n _ hok]
        obtain ⟨hpre', hS⟩ := waitsAtJoinFrom_effects x n (lastImplementation (X n))
        have hyt : (waitsAtJoinFrom x n (lastImplementation (X n))).s.tasks =
            x.s.tasks.set n (WaitsAtJoin (X n) (lastImplementation (X n))) := by
          show x.s.tasks.set n (WaitsAtJoin (x.s.tasks.getD n default) _) = _
          rw [hxn]
        have hyo : ∀ o ∈ (waitsAtJoinFrom x n (lastImplementation (X n))).s.owed,
            o ∈ x.s.owed ∧ o.task ≠ (X n).id := by
          intro o ho
          have h := List.mem_filter.1 ho
          refine ⟨h.1, fun he => ?_⟩
          have h2 := h.2
          rw [hxn] at h2
          simp [he] at h2
        generalize waitsAtJoinFrom x n (lastImplementation (X n)) = y at hpre' hS hyt hyo ⊢
        have hlen' : y.s.tasks.length = x.s.tasks.length := by rw [hyt, List.length_set]
        have hyx : ∀ j, j ≠ n → y.s.tasks.getD j default = x.s.tasks.getD j default := fun j hj => by
          rw [hyt, List.getD_eq_getElem?_getD, List.getElem?_set_ne (Ne.symm hj), ← List.getD_eq_getElem?_getD]
        have hyn : y.s.tasks.getD n default = WaitsAtJoin (X n) (lastImplementation (X n)) := by
          rw [hyt]; exact Workflow.getD_set_self (by omega)
        have hcy := contract_congr hcx hlen' fun j hj => by
          by_cases hjn : j = n
          · subst hjn
            rw [hyn, hxn]
            exact ⟨rfl, rfl⟩
          · rw [hyx j hjn]
            exact ⟨rfl, rfl⟩
        exact keep y hcy.1 (hcy.2.trans hids) hyx (fun i _ => hS i) (fun o ho => Or.inl (hyo o ho).1)
          (fun i => Nat.le_of_eq (hS i).symm) hpre' (fun _ hy1 => absurd (hy0.symm.trans hy1) (by decide))
          (fun huj => (k2 huj).elim) (fun hr0 _ => absurd (hr0.symm.trans hr) (by decide))
          (fun _ _ => ⟨hyn, (hS _).trans hsn, fun o ho => (hyo o ho).2⟩) (fun huj _ => (k2 huj).elim)
    · have hr' : returnsLacking st.s (st.s.tasks.getD n default) = false := Bool.eq_false_iff.mpr hr
      have hguard : (returnsLacking st.s (st.s.tasks.getD n default) &&
          lastImplementation (lackingTask x (st.s.tasks.getD n default)) != 0) = false := by
        rw [hr', Bool.false_and]
      by_cases hu : rejoinsUnread st.s (X n) = true
      · -- the pass rejoins the task at `n` (LEGION's decision of 2026-12-17 08:05Z)
        have hi : implements (X n) = false := not_implements_of_rejoinsUnread hu
        have hu' : rejoinsUnread st.s (st.s.tasks.getD n default) = true := hu
        have hstepEq : lackingStep st.s (st.s.tasks.getD n default) x = rejoinAttester x n := by
          unfold lackingStep
          simp only [hguard, hu', Bool.false_eq_true, ↓reduceIte]
          rw [hkk]
        rw [hstepEq]
        have hvx : aTaskVerifies x.s.tasks = false := by
          refine Rows.aTaskVerifies_of_each hlenx hv fun j hj => ?_
          by_cases hcj : j < n ∧ (returnsLacking st.s (X j) = true ∨ rejoinsUnread st.s (X j) = true)
          · rcases hcj.2 with hrj | huj
            · right
              cases hready : (readInputs st.s (X j)).2
              · rw [((hall j hj).2.2.2.1 hcj.1 hrj hready).1]
                show TaskRunning ≠ TaskVerifying
                decide
              · obtain ⟨-, -, -, hs, -⟩ := (hall j hj).1 hcj.1 hrj hready
                rcases hs with hs | hs <;> rw [hs] <;> decide
            · obtain ⟨h1, h2⟩ := (hall j hj).2.1 hcj.1 huj
              cases hok : (stepAt (X j) (firstAttesting (X j))).2
              · exact Or.inl (h2 hok)
              · right
                rw [h1 hok]
                show TaskRunning ≠ TaskVerifying
                decide
          · exact Or.inl ((hall j hj).2.2.1 hcj)
        have hix : implements (x.s.tasks.getD n default) = false := by rw [hxn]; exact hi
        obtain ⟨hlen', hothers, hrej, hge⟩ := rejoinAttester_spec x n (by omega) hix hvx
        obtain ⟨hpre', hS⟩ := rejoinAttester_effects x n hix
        obtain ⟨hO1, hO2⟩ := rejoinAttester_owed x n hix
        rw [hxn] at hrej hO2
        generalize rejoinAttester x n = y at hlen' hothers hrej hge hpre' hS hO1 hO2 ⊢
        specialize hO2 hvx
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
        exact keep y hcy.1 (hcy.2.trans hids) hothers (fun i _ => hS i) (fun o ho => Or.inl (hO1 o ho)) hge hpre'
          (fun hr1 _ => absurd hr1 hr) (fun _ => hrej) (fun _ hu0 => absurd (hu0.symm.trans hu) (by decide))
          (fun hr1 _ => absurd hr1 hr) (fun _ hok => ⟨(hS _).trans hsn, hO2 hok⟩)
      · -- the pass leaves the task at `n`
        have hu' : rejoinsUnread st.s (st.s.tasks.getD n default) = false := Bool.eq_false_iff.mpr hu
        have hstepEq : lackingStep st.s (st.s.tasks.getD n default) x = x := by
          unfold lackingStep
          simp only [hguard, hu', Bool.false_eq_true, ↓reduceIte]
        rw [hstepEq]
        exact keep x hcx hids (fun _ _ => rfl) (fun _ _ => rfl) (fun o ho => Or.inl ho) (fun _ => Nat.le_refl _)
          ⟨[], (List.append_nil _).symm⟩ (fun hr1 _ => absurd hr1 hr) (fun hu1 => absurd hu1 hu) (fun _ _ => hxn)
          (fun hr1 _ => absurd hr1 hr) (fun hu1 _ => absurd hu1 hu)

/-- The statement over a settle pass `pass` (the copy's `returnLacking`, or a planted one): from every stepping whose
tasks keep the rows' contract and none verifies, each task named for return starts at its last implementation step
if its join is ready, or waits there for its join if not. `HeldRecorded` covers the verifying pass. -/
def ReturnsLacking (pass : Stepping → Stepping) : Prop :=
  ∀ st : Stepping, Contract st.s → aTaskVerifies st.s.tasks = false → ∀ j < st.s.tasks.length,
    returnsLacking st.s (st.s.tasks.getD j default) = true →
    ((readInputs st.s (st.s.tasks.getD j default)).2 = true →
      ReturnedBy st (pass st) (st.s.tasks.getD j default) ((pass st).s.tasks.getD j default)) ∧
    ((readInputs st.s (st.s.tasks.getD j default)).2 = false →
      JoinWaitedBy st (pass st) (st.s.tasks.getD j default) ((pass st).s.tasks.getD j default))

/-- The copy returns each named task through the ordinary start or a join wait when no task verifies. -/
theorem returnLacking_returns : ReturnsLacking returnLacking := fun st hc hv j hj hr =>
  ⟨((returnLacking_spec st hc).2.1 j hj).1 hr hv, ((returnLacking_spec st hc).2.1 j hj).2.2.2.1 hr hv⟩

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
  refine ⟨((returnLacking_spec st hc).2.1 j hj).2.2.1 hr hu, finishAttested_not_lacking st j (by rw [hp]; decide) hl,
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
/-- info: 'Workflow.LackingRules.returnToJoin_waits' depends on axioms: [propext, Quot.sound] -/
#guard_msgs in #print axioms returnToJoin_waits
/-- info: 'Workflow.LackingRules.returnInput_frame' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms returnInput_frame

end LackingRules

end Workflow

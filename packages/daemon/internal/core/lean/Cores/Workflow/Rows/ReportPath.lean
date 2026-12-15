import Cores.Workflow.Rows.HeadFailed
import Cores.Workflow.Rows.FailedFix
import Lean.Elab.Tactic.ElabTerm

/-!
# Row 1a of INFRA-3570's design: a failed step of an integration task, and row 6's frame for its defect

A task that implements nothing (an integration task) reports a fail at a step that attests, naming no step to return
to (row 1 with LEGION's ruling, "1a"):

- where the work of every task the fail failed is on main (done, with its own merge), no return can take it back: the
  step records one defect at that step, naming those tasks;
- otherwise each failed task that may go back (passed, or done with no merge of its own) returns to its last
  implementing place, and the integration task waits for their attestation.

`ReportPathRule` states this over any function shaped as the copy's `returnWork`; `report_path_rule` proves it of the
copy. Row 6 asks that a recorded defect change no running attempt; `DefectFrame` states that for case (a), and
`defect_frame` proves it.

The stricter frame `StrictFrame` (no task but the integration task changes, and no effect names another task) fails
of the copy: where the failed step is the task's last step place and its line merges, the move on runs the merge's
gate, whose finish of the attestations makes other passed tasks done, tells tasks waiting on a passed input, and asks
reads of attestations (`strict_frame_fails`, `gate_writes_reachable`). None of them changes a running task.
`Faults/DefectReadsDone.lean` refutes `ReportPathRule` for the rule before 1a, which read a done input as merged.
-/

namespace Workflow.Rows.ReportPath

open Workflow Workflow.Rows Workflow.Rows.HeadFailed Workflow.Rows.FailedFix

set_option linter.unusedSimpArgs false

/-! ## The rules -/

/-- The inputs the failed run of `T`'s step failed: `failedInputs` at `T`'s place, for the entry of the run of its
step's role there. -/
abbrev failedOf (s : State) (T : Task) : List String :=
  failedInputs s T T.«at» (entryRun s.runs T.id T.«at» (stepAt T T.«at»).1.role).1.entry

/-- The defect design row 1a records for the step of `T`: at its place, naming each failed input, with the summary
of the step's row. -/
def defectFor (s : State) (T : Task) : Defect :=
  { task := T.id, place := T.«at»,
    why := doneInputsDefectWords s.issue T.id T.«at» (stepAt T T.«at»).1.role
      (rowAt s.rows T.id T.«at» (stepAt T T.«at»).1.role).summary (failedOf s T) }

/-- The report path judges a fail of the step of task `T` at index `ti`: `T` implements nothing and stands at a step
place whose step attests, in a state that attests, and the step reads inputs. -/
def Attesting (s : State) (ti : Nat) : Prop :=
  ti < s.tasks.length ∧ implements (s.tasks.getD ti default) = false ∧
    (stepAt (s.tasks.getD ti default) (s.tasks.getD ti default).«at»).2 = true ∧
    (stepAt (s.tasks.getD ti default) (s.tasks.getD ti default).«at»).1.attests = true ∧
    s.attests = true ∧ attestedInputs s (s.tasks.getD ti default) (s.tasks.getD ti default).«at» ≠ []

instance (s : State) (ti : Nat) : Decidable (Attesting s ti) := by unfold Attesting; infer_instance

/-- `y` is the task `x`, or `x` made done from passed (`finishAttested`). -/
def DoneOrSame (x y : Task) : Prop :=
  y = x ∨ x.state = TaskPassed ∧ y = { x with state := TaskDone, wait := "" }

/-- The task an effect names, for the kinds whose record carries one. -/
def named (e : Effect) : Option String :=
  if e.kind == EffectOweTask || e.kind == EffectOweEntry || e.kind == EffectAwaitAgent ||
      e.kind == EffectAwaitChildren then some e.owe.task
  else if e.kind == EffectNotice then some e.notice.task
  else if e.kind == EffectEndStep || e.kind == EffectReportStep || e.kind == EffectRateRetro ||
      e.kind == EffectTakeMerge then some e.step.task
  else if e.kind == EffectTell then some e.tell.task
  else if e.kind == EffectLateReview then some e.late.task
  else if e.kind == EffectReadInputs then some e.inputs.task
  else if e.kind == EffectJoin then some e.join.task
  else if e.kind == EffectRecordDefect || e.kind == EffectCancelTask then some e.defect.task
  else none

/-- Design row 1a (INFRA-3570, LEGION's ruling), for a failed step of a task `T` that implements nothing, at a step
that attests, whose report names no step:

(a) where it failed inputs and the work of each is on main (`OnMain`: done, with its own merge), the step records
exactly one defect, at `T`'s step, naming the failed inputs with the summary of the step's row (`defectFor`); every
other task stays, or is made done from passed (`DoneOrSame`); and no start of another task is owed or held;

(b) where the work of some failed input is not on main, no defect is recorded; `T` waits for attestation at its place;
each failed input that may go back (`Goes`) returns (`Returned`, its round counted where the caller counts one or it
was done), entered again, its start owed or held; every other task stays. -/
def ReportPathRule (rw : ReturnFn) : Prop :=
  ∀ (st : Stepping) (ti : Nat) (c : Handoff) (reason : String) (round : Bool) (ended : Notice) (worked : StepRecord),
    Contract st.s → Attesting st.s ti →
    let T := st.s.tasks.getD ti default
    let failed := failedOf st.s T
    let out := rw st ti 0 c reason round ended worked
    (failed ≠ [] → (∀ x ∈ failed, OnMain (taskOf st.s.tasks x).1) →
      (∃ l, out.effects = st.effects ++ l ∧ l.countP isDefect = 1 ∧
        ∃ e ∈ l, e.kind = EffectRecordDefect ∧ e.defect = defectFor st.s T) ∧
      out.s.tasks.length = st.s.tasks.length ∧
      (∀ j, j ≠ ti → DoneOrSame (st.s.tasks.getD j default) (out.s.tasks.getD j default)) ∧
      ∀ i, i ≠ T.id → starts i out = starts i st) ∧
    ((¬ ∀ x ∈ failed, OnMain (taskOf st.s.tasks x).1) →
      defects out = defects st ∧ out.s.tasks.length = st.s.tasks.length ∧
      out.s.tasks.getD ti default = { T with wait := WaitAttestation } ∧
      ∀ j < st.s.tasks.length, j ≠ ti →
        (Goes failed (st.s.tasks.getD j default) →
          Returned (round || isDone (st.s.tasks.getD j default)) (st.s.tasks.getD j default)
            (out.s.tasks.getD j default) ∧
          InputEntered (st.s.tasks.getD j default) (out.s.tasks.getD j default) ∧
          starts (st.s.tasks.getD j default).id st < starts (st.s.tasks.getD j default).id out) ∧
        (¬ Goes failed (st.s.tasks.getD j default) → out.s.tasks.getD j default = st.s.tasks.getD j default))

/-- Design row 6's frame for case (a), in the row's words, "no running attempt changes": the step's own notice and
record name `T`; then no running task other than `T` changes, and every other task stays or is made done from passed,
its id, place, counts and line kept; every run of another task and every open run stays; an effect the step adds that
names another task is a tell or a read of attestations; and no start of another task is owed or held. -/
def DefectFrame (rw : ReturnFn) : Prop :=
  ∀ (st : Stepping) (ti : Nat) (c : Handoff) (reason : String) (round : Bool) (ended : Notice) (worked : StepRecord),
    Contract st.s → Attesting st.s ti →
    let T := st.s.tasks.getD ti default
    let failed := failedOf st.s T
    let out := rw st ti 0 c reason round ended worked
    failed ≠ [] → (∀ x ∈ failed, OnMain (taskOf st.s.tasks x).1) → ended.task = T.id → worked.task = T.id →
    out.s.tasks.length = st.s.tasks.length ∧
    (∀ j, j ≠ ti → (st.s.tasks.getD j default).state = TaskRunning →
      out.s.tasks.getD j default = st.s.tasks.getD j default) ∧
    (∀ j, j ≠ ti → key (out.s.tasks.getD j default) = key (st.s.tasks.getD j default) ∧
      (out.s.tasks.getD j default = st.s.tasks.getD j default ∨ (st.s.tasks.getD j default).state = TaskPassed ∧
        out.s.tasks.getD j default = { st.s.tasks.getD j default with state := TaskDone, wait := "" })) ∧
    out.s.runs.filter (fun r => r.task != T.id) = st.s.runs.filter (fun r => r.task != T.id) ∧
    out.s.openRuns = st.s.openRuns ∧
    (∃ l, out.effects = st.effects ++ l ∧
      ∀ e ∈ l, ∀ n, named e = some n → n ≠ T.id → e.kind = EffectTell ∨ e.kind = EffectReadInputs) ∧
    ∀ i, i ≠ T.id → starts i out = starts i st

/-- The frame as first stated for row 6: no task other than `T` changes, and no effect the step adds names another
task. `strict_frame_fails` shows the copy does not meet it. -/
def StrictFrame (rw : ReturnFn) : Prop :=
  ∀ (st : Stepping) (ti : Nat) (c : Handoff) (reason : String) (round : Bool) (ended : Notice) (worked : StepRecord),
    Contract st.s → Attesting st.s ti →
    let T := st.s.tasks.getD ti default
    let failed := failedOf st.s T
    let out := rw st ti 0 c reason round ended worked
    failed ≠ [] → (∀ x ∈ failed, OnMain (taskOf st.s.tasks x).1) → ended.task = T.id → worked.task = T.id →
    (∀ j, j ≠ ti → out.s.tasks.getD j default = st.s.tasks.getD j default) ∧
    ∃ l, out.effects = st.effects ++ l ∧ ∀ e ∈ l, ∀ n, named e = some n → n = T.id

/-! ## Effects added -/

/-- `b` adds to `a`'s effects, and each effect it adds is one `p` passes over. -/
def Adds (p : Effect → Bool) (a b : Stepping) : Prop := ∃ l, b.effects = a.effects ++ l ∧ ∀ e ∈ l, p e = false

theorem Adds.refl (p : Effect → Bool) (a : Stepping) : Adds p a a := ⟨[], by simp, by simp⟩

theorem Adds.trans {p : Effect → Bool} {a b c : Stepping} (h1 : Adds p a b) (h2 : Adds p b c) : Adds p a c := by
  obtain ⟨l1, e1, k1⟩ := h1
  obtain ⟨l2, e2, k2⟩ := h2
  refine ⟨l1 ++ l2, by rw [e2, e1, List.append_assoc], fun e he => ?_⟩
  rcases List.mem_append.mp he with he | he
  · exact k1 e he
  · exact k2 e he

theorem Adds.of_eq {p : Effect → Bool} {a b : Stepping} (h : b.effects = a.effects) : Adds p a b :=
  ⟨[], by simp [h], by simp⟩

theorem Adds.emit {p : Effect → Bool} {a b : Stepping} (h : Adds p a b) (e : Effect)
    (he : p { e with id := b.s.lastEffect + 1 } = false) : Adds p a (Workflow.emit b e).2 :=
  h.trans ⟨[_], rfl, fun f hf => by rw [List.mem_singleton.mp hf]; exact he⟩

/-- `p` passes over the effects that name no task's work: a tell and a read of attestations. -/
def Quiet (p : Effect → Bool) : Prop := ∀ e : Effect, e.kind = EffectTell ∨ e.kind = EffectReadInputs → p e = false

/-! ## What the merge's gate writes -/

theorem DoneOrSame.refl (x : Task) : DoneOrSame x x := Or.inl rfl

theorem DoneOrSame.trans {x y z : Task} (h1 : DoneOrSame x y) (h2 : DoneOrSame y z) : DoneOrSame x z := by
  rcases h1 with rfl | ⟨hx, rfl⟩
  · exact h2
  · rcases h2 with rfl | ⟨hy, -⟩
    · exact Or.inr ⟨hx, rfl⟩
    · exact absurd (show TaskDone = TaskPassed from hy) (by decide)

theorem DoneOrSame.key_eq {x y : Task} (h : DoneOrSame x y) : key y = key x := by
  rcases h with rfl | ⟨-, rfl⟩ <;> rfl

/-- What the merge's gate (`mergeAttested`, and each part it runs) keeps of a stepping: its runs, its open runs and
its number of tasks; each task as it was or made done from passed; and it adds only effects `p` passes over. -/
def Gate (p : Effect → Bool) (a b : Stepping) : Prop :=
  Adds p a b ∧ b.s.runs = a.s.runs ∧ b.s.openRuns = a.s.openRuns ∧ b.s.tasks.length = a.s.tasks.length ∧
    ∀ i, DoneOrSame (a.s.tasks.getD i default) (b.s.tasks.getD i default)

theorem Gate.refl (p : Effect → Bool) (a : Stepping) : Gate p a a :=
  ⟨Adds.refl p a, rfl, rfl, rfl, fun _ => DoneOrSame.refl _⟩

theorem Gate.trans {p : Effect → Bool} {a b c : Stepping} (h1 : Gate p a b) (h2 : Gate p b c) : Gate p a c :=
  ⟨h1.1.trans h2.1, h2.2.1.trans h1.2.1, h2.2.2.1.trans h1.2.2.1, h2.2.2.2.1.trans h1.2.2.2.1,
    fun i => (h1.2.2.2.2 i).trans (h2.2.2.2.2 i)⟩

theorem Gate.keep {p : Effect → Bool} {a b : Stepping} (ha : Adds p a b) (hr : b.s.runs = a.s.runs)
    (ho : b.s.openRuns = a.s.openRuns) (ht : b.s.tasks = a.s.tasks) : Gate p a b :=
  ⟨ha, hr, ho, by rw [ht], fun i => by rw [ht]; exact DoneOrSame.refl _⟩

theorem Gate.emit {p : Effect → Bool} {a b : Stepping} (h : Gate p a b) (e : Effect)
    (he : p { e with id := b.s.lastEffect + 1 } = false) : Gate p a (Workflow.emit b e).2 :=
  h.trans (Gate.keep ((Adds.refl p b).emit e he) rfl rfl rfl)

/-- `b` keeps `a`'s tasks, runs and open runs, and adds only effects `p` passes over. -/
def Keeps (p : Effect → Bool) (a b : Stepping) : Prop :=
  Adds p a b ∧ b.s.runs = a.s.runs ∧ b.s.openRuns = a.s.openRuns ∧ b.s.tasks = a.s.tasks

theorem Keeps.refl (p : Effect → Bool) (a : Stepping) : Keeps p a a := ⟨Adds.refl p a, rfl, rfl, rfl⟩

theorem Keeps.trans {p : Effect → Bool} {a b c : Stepping} (h1 : Keeps p a b) (h2 : Keeps p b c) : Keeps p a c :=
  ⟨h1.1.trans h2.1, h2.2.1.trans h1.2.1, h2.2.2.1.trans h1.2.2.1, h2.2.2.2.trans h1.2.2.2⟩

theorem Keeps.emit {p : Effect → Bool} {a b : Stepping} (h : Keeps p a b) (e : Effect)
    (he : p { e with id := b.s.lastEffect + 1 } = false) : Keeps p a (Workflow.emit b e).2 :=
  ⟨h.1.emit e he, h.2.1, h.2.2.1, h.2.2.2⟩

theorem Keeps.gate {p : Effect → Bool} {a b : Stepping} (h : Keeps p a b) : Gate p a b :=
  Gate.keep h.1 h.2.1 h.2.2.1 h.2.2.2

theorem tellInputHead_keeps {p : Effect → Bool} (hq : Quiet p) (st : Stepping) (input source verdict head : String) :
    Keeps p st (tellInputHead st input source verdict head) := by
  unfold tellInputHead
  simp only [Id.run_bind, id_run]
  refine forIn_inv _ st _ (Keeps p st) (Keeps.refl p st) ?_
  intro a b hb
  try dsimp only
  repeat' split
  all_goals first
    | exact hb
    | exact (show Keeps p st { b with s.told := _ } from ⟨hb.1, hb.2.1, hb.2.2.1, hb.2.2.2⟩).emit _
        (hq _ (Or.inl rfl))

theorem queue_keeps {p : Effect → Bool} (hq : Quiet p) (st : Stepping) (s : State) (t : Task) :
    Keeps p st (queueAttestationRead st s t) := by
  unfold queueAttestationRead
  dsimp only
  repeat' split
  all_goals first
    | exact Keeps.refl p st
    | (refine (Keeps.refl p st).emit _ ?_; exact hq _ (Or.inr rfl))

/-- A loop that never leaves early keeps an invariant that each pass, at its place in the list, keeps. -/
theorem forIn_pos {α β : Type} [Inhabited α] (l : List α) (init : β) (f : α → β → Id (ForInStep β))
    (P : Nat → β → Prop) (h0 : P 0 init)
    (hs : ∀ n, n < l.length → ∀ b, P n b →
      ∃ b', f (l.getD n default) b = pure (ForInStep.yield b') ∧ P (n + 1) b') :
    P l.length (forIn l init f).run := by
  suffices key : ∀ (rest pre : List α) (b : β), pre ++ rest = l → P pre.length b →
      P l.length (forIn rest b f).run from key l [] init rfl h0
  intro rest
  induction rest with
  | nil =>
    intro pre b hl hb
    simp only [List.append_nil] at hl
    subst hl
    exact hb
  | cons a rest ih =>
    intro pre b hl hb
    have hn : pre.length < l.length := by rw [← hl]; simp
    have ha : l.getD pre.length default = a := by rw [← hl]; simp
    obtain ⟨b', hf, hb'⟩ := hs pre.length hn b hb
    rw [ha] at hf
    rw [List.forIn_cons, hf]
    exact ih (pre ++ [a]) b' (by rw [← hl]; simp) (by simpa using hb')

/-- A loop that may leave early keeps an invariant every pass keeps. -/
theorem forIn_inv' {α β : Type} (I : β → Prop) (f : α → β → Id (ForInStep β))
    (hf : ∀ a x, I x → ∃ y, (f a x = pure (ForInStep.yield y) ∨ f a x = pure (ForInStep.done y)) ∧ I y) :
    ∀ (xs : List α) (b : β), I b → I (forIn xs b f).run
  | [], _, hb => hb
  | a :: xs, b, hb => by
    obtain ⟨y, hy | hy, hI⟩ := hf a b hb
    · rw [List.forIn_cons, hy]
      exact forIn_inv' I f hf xs y hI
    · rw [List.forIn_cons, hy]
      exact hI

theorem getD_set_self {α : Type} [Inhabited α] {l : List α} {i : Nat} {a : α} (h : i < l.length) :
    (l.set i a).getD i default = a := by
  simp [List.getD_eq_getElem?_getD, h]

theorem getD_set_ne {α : Type} [Inhabited α] {l : List α} {i j : Nat} {x : α} (h : i ≠ j) :
    (l.set j x).getD i default = l.getD i default := by
  simp [List.getD_eq_getElem?_getD, List.getElem?_set_ne (Ne.symm h)]

/-- One pass of `finishPass`'s second loop that makes the passed task at `n` done. -/
theorem pass_done_step {p : Effect → Bool} (st x q : Stepping) (n : Nat) (hn : n < st.s.tasks.length)
    (hW : Gate p st x) (hpos : ∀ k, n ≤ k → x.s.tasks.getD k default = st.s.tasks.getD k default)
    (hq : Keeps p x q) (hp : (st.s.tasks.getD n default).state = TaskPassed) :
    Gate p st { q with s.tasks := putTask q.s.tasks n { q.s.tasks.getD n default with state := TaskDone, wait := "" } } ∧
    ∀ k, n + 1 ≤ k →
      (putTask q.s.tasks n { q.s.tasks.getD n default with state := TaskDone, wait := "" }).getD k default =
        st.s.tasks.getD k default := by
  have hqx : q.s.tasks = x.s.tasks := hq.2.2.2
  have hln : n < q.s.tasks.length := by rw [hqx, hW.2.2.2.1]; exact hn
  have hqn : q.s.tasks.getD n default = st.s.tasks.getD n default := by rw [hqx]; exact hpos n (Nat.le_refl n)
  refine ⟨⟨hW.1.trans hq.1, hq.2.1.trans hW.2.1, hq.2.2.1.trans hW.2.2.1, ?_, fun i => ?_⟩, fun k hk => ?_⟩
  · show (q.s.tasks.set n _).length = _
    rw [List.length_set, hqx, hW.2.2.2.1]
  · by_cases hi : i = n
    · subst hi
      show DoneOrSame _ ((q.s.tasks.set i _).getD i default)
      rw [getD_set_self hln, hqn]
      exact Or.inr ⟨hp, rfl⟩
    · show DoneOrSame _ ((q.s.tasks.set n _).getD i default)
      rw [getD_set_ne hi, hqx]
      exact hW.2.2.2.2 i
  · show (q.s.tasks.set n _).getD k default = _
    rw [getD_set_ne (by omega), hqx]
    exact hpos k (by omega)

theorem start_keeps {p : Effect → Bool} {st X : Stepping} (h : Keeps p st X) :
    (X, 0).2 = 0 ∧ Gate p st (X, 0).1 ∧ ∀ k, 0 ≤ k → (X, 0).1.s.tasks.getD k default = st.s.tasks.getD k default :=
  ⟨rfl, h.gate, fun _ _ => by rw [h.2.2.2]⟩

theorem finishPass_gate {p : Effect → Bool} (hq : Quiet p) (st : Stepping) : Gate p st (finishPass st) := by
  unfold finishPass
  refine (forIn_pos (P := fun n (q : Stepping × Nat) => q.2 = n ∧ Gate p st q.1 ∧
      ∀ k, n ≤ k → q.1.s.tasks.getD k default = st.s.tasks.getD k default) _ _ _ ?_ ?_).2.1
  · refine start_keeps ?_
    refine forIn_inv _ st _ (Keeps p st) (Keeps.refl p st) ?_
    intro t x hx
    split
    · exact hx
    · refine forIn_inv _ x _ (Keeps p st) hx ?_
      intro a y hy
      split
      · exact hy.trans (tellInputHead_keeps hq _ _ _ _ _)
      · exact hy
  · rintro n hn ⟨x, i⟩ ⟨hi, hW, hpos⟩
    dsimp only at hi hW hpos ⊢
    subst hi
    split
    · exact ⟨_, rfl, rfl, hW, fun k hk => hpos k (by omega)⟩
    · rename_i hp
      have hp' : (st.s.tasks.getD i default).state = TaskPassed := by simpa using hp
      split
      · exact ⟨_, rfl, rfl, hW.trans (queue_keeps hq _ _ _).gate,
          fun k hk => by rw [(queue_keeps hq _ _ _).2.2.2]; exact hpos k (by omega)⟩
      · obtain ⟨h1, h2⟩ := pass_done_step st x _ i hn hW hpos (queue_keeps hq _ _ _) hp'
        exact ⟨_, rfl, rfl, h1, h2⟩

theorem finishRounds_gate {p : Effect → Bool} (hq : Quiet p) : ∀ (fuel : Nat) (st : Stepping),
    Gate p st (finishRounds fuel st)
  | 0, st => Gate.refl p st
  | fuel + 1, st => by
    unfold finishRounds
    dsimp only
    split
    · exact finishPass_gate hq st
    · exact (finishPass_gate hq st).trans (finishRounds_gate hq fuel _)

theorem mergeAttested_gate {p : Effect → Bool} (hq : Quiet p) (st : Stepping) (ti : Nat) :
    Gate p st (mergeAttested st ti).2 := by
  have hF : Gate p st (finishAttested st) := finishRounds_gate hq _ st
  unfold mergeAttested
  simp only [Id.run_bind]
  split
  · rename_i r heq
    revert heq
    refine forIn_inv' (fun x : Option (Bool × Stepping) × Unit => x.1 = some r → Gate p st r.2) _ ?_ _ _ ?_
    · intro _ x _
      split
      · refine ⟨_, Or.inr rfl, fun h => ?_⟩
        cases h
        exact hF
      · exact ⟨_, Or.inl rfl, fun h => by cases h⟩
    · intro h
      cases h
  · exact hF.trans (queue_keeps hq _ _ _).gate

/-! ## What `passAttested` writes -/

/-- `b` is `a` with each task but the one at `ti` as it was or made done from passed, and that one keeping its id;
the runs, the open runs and the number of tasks kept; and only effects `p` passes over added. -/
def Moves (p : Effect → Bool) (ti : Nat) (a b : Stepping) : Prop :=
  Adds p a b ∧ b.s.runs = a.s.runs ∧ b.s.openRuns = a.s.openRuns ∧ b.s.tasks.length = a.s.tasks.length ∧
    (∀ i, i ≠ ti → DoneOrSame (a.s.tasks.getD i default) (b.s.tasks.getD i default)) ∧
    (b.s.tasks.getD ti default).id = (a.s.tasks.getD ti default).id

theorem Moves.refl (p : Effect → Bool) (ti : Nat) (a : Stepping) : Moves p ti a a :=
  ⟨Adds.refl p a, rfl, rfl, rfl, fun _ _ => DoneOrSame.refl _, rfl⟩

theorem Moves.trans {p : Effect → Bool} {ti : Nat} {a b c : Stepping} (h1 : Moves p ti a b) (h2 : Moves p ti b c) :
    Moves p ti a c :=
  ⟨h1.1.trans h2.1, h2.2.1.trans h1.2.1, h2.2.2.1.trans h1.2.2.1, h2.2.2.2.1.trans h1.2.2.2.1,
    fun i hi => (h1.2.2.2.2.1 i hi).trans (h2.2.2.2.2.1 i hi), h2.2.2.2.2.2.trans h1.2.2.2.2.2⟩

theorem Gate.moves {p : Effect → Bool} {a b : Stepping} (h : Gate p a b) (ti : Nat) : Moves p ti a b :=
  ⟨h.1, h.2.1, h.2.2.1, h.2.2.2.1, fun i _ => h.2.2.2.2 i, congrArg Prod.fst (h.2.2.2.2 ti).key_eq⟩

theorem putTask_id {l : List Task} {j : Nat} {u : Task} (h : u.id = (l.getD j default).id) :
    ((putTask l j u).getD j default).id = (l.getD j default).id := by
  unfold putTask
  by_cases hj : j < l.length
  · rw [getD_set_self hj, h]
  · rw [List.set_eq_of_length_le (by omega)]

theorem moves_put (p : Effect → Bool) (a : Stepping) (j : Nat) (u : Task) (h : u.id = (a.s.tasks.getD j default).id) :
    Moves p j a { a with s.tasks := putTask a.s.tasks j u } :=
  ⟨Adds.of_eq rfl, rfl, rfl, List.length_set, fun _ hi => Or.inl (getD_set_ne hi), putTask_id h⟩

theorem keeps_forget (p : Effect → Bool) (st : Stepping) (task : String) : Keeps p st (forgetRunningAgent st task) := by
  unfold forgetRunningAgent
  repeat' split
  all_goals exact ⟨Adds.of_eq rfl, rfl, rfl, rfl⟩

theorem Keeps.moves {p : Effect → Bool} {a b : Stepping} (h : Keeps p a b) (ti : Nat) : Moves p ti a b :=
  (Keeps.gate h).moves ti

theorem waitAttestation_moves (p : Effect → Bool) (st : Stepping) (j : Nat) : Moves p j st (waitAttestation st j) := by
  unfold waitAttestation
  dsimp only
  split
  · exact ((keeps_forget p st _).moves j).trans (moves_put p _ j _ (by rw [forgetRunningAgent_tasks]))
  · exact Moves.refl p j st

/-- `passAttested`'s first part: the task with the pass recorded, and whether its wait changed. -/
def passRecorded (st : Stepping) (ti : Nat) : Task × Bool := Id.run do
  let mut t := st.s.tasks.getD ti default
  let lastStep := isStepPlace t t.«at» && !isStepPlace t (t.«at» + 1)
  let implemented := t.«at» == lastImplementation t
  let mut changed := t.wait != ""
  if st.s.attests && isStepPlace t t.«at» && t.wait != WaitAttestation && (implemented || lastStep) then
    let step := (stepAt t t.«at»).1
    let row := rowAt st.s.rows t.id t.«at» step.role
    let mut head := row.commit
    if step.phase == Reviewing && row.decision.state == DecisionApproved then
      head := row.decision.head
    if head == "" && t.pullState != "" then
      head := t.pullHead
    if implemented || !implements t then
      t := { t with passedHead := head }
    t := { t with joinedHead := head }
    changed := true
  return (t, changed)

/-- `passAttested`'s second part: the merge's gate, then the wait left behind. -/
def passGate (st : Stepping) (ti : Nat) (lastStep : Bool) (t : Task) (changed : Bool) : Bool × Stepping := Id.run do
  let mut st := st
  let mut t := t
  let mut changed := changed
  if st.s.attests && merges t && lastStep && t.«at» < Int64.ofNat t.line.length then
    st := { st with s.tasks := putTask st.s.tasks ti t }
    let (attested, st') := mergeAttested st ti
    st := st'
    if !attested then
      return (true, waitAttestation st ti)
    t := st.s.tasks.getD ti default
    changed := t.wait != ""
  if changed then
    t := { t with wait := "" }
    st := { st with s.tasks := putTask st.s.tasks ti t }
  return (false, st)

def lastStepOf (t : Task) : Bool := isStepPlace t t.«at» && !isStepPlace t (t.«at» + 1)

/-- `passAttested`'s first part, then `k` of the task and whether its wait changed. -/
def recordThen {α : Type} (st : Stepping) (ti : Nat) (k : Task → Bool → α) : α := Id.run do
  let mut t := st.s.tasks.getD ti default
  let lastStep := isStepPlace t t.«at» && !isStepPlace t (t.«at» + 1)
  let implemented := t.«at» == lastImplementation t
  let mut changed := t.wait != ""
  if st.s.attests && isStepPlace t t.«at» && t.wait != WaitAttestation && (implemented || lastStep) then
    let step := (stepAt t t.«at»).1
    let row := rowAt st.s.rows t.id t.«at» step.role
    let mut head := row.commit
    if step.phase == Reviewing && row.decision.state == DecisionApproved then
      head := row.decision.head
    if head == "" && t.pullState != "" then
      head := t.pullHead
    if implemented || !implements t then
      t := { t with passedHead := head }
    t := { t with joinedHead := head }
    changed := true
  return k t changed

theorem recordThen_eq {α : Type} (st : Stepping) (ti : Nat) (k : Task → Bool → α) :
    recordThen st ti k = k (passRecorded st ti).1 (passRecorded st ti).2 := by
  unfold recordThen passRecorded
  dsimp only
  split
  · split <;> split <;> split <;> rfl
  · rfl

theorem passAttested_eq (st : Stepping) (ti : Nat) :
    passAttested st ti = recordThen st ti (passGate st ti (lastStepOf (st.s.tasks.getD ti default))) := by
  unfold passAttested recordThen passGate lastStepOf
  rfl

theorem passRecorded_id (st : Stepping) (ti : Nat) :
    (passRecorded st ti).1.id = (st.s.tasks.getD ti default).id := by
  unfold passRecorded
  dsimp only
  split
  · split <;> split <;> split <;> rfl
  · rfl

theorem passGate_eq (st : Stepping) (j : Nat) (ls : Bool) (t : Task) (ch : Bool) :
    passGate st j ls t ch =
      if (st.s.attests && merges t && ls && decide (t.«at» < Int64.ofNat t.line.length)) = true then
        if (!(mergeAttested { st with s.tasks := putTask st.s.tasks j t } j).1) = true then
          (true, waitAttestation (mergeAttested { st with s.tasks := putTask st.s.tasks j t } j).2 j)
        else if (((mergeAttested { st with s.tasks := putTask st.s.tasks j t } j).2.s.tasks.getD j default).wait != "")
            = true then
          (false, { (mergeAttested { st with s.tasks := putTask st.s.tasks j t } j).2 with
            s.tasks := putTask (mergeAttested { st with s.tasks := putTask st.s.tasks j t } j).2.s.tasks j
              { (mergeAttested { st with s.tasks := putTask st.s.tasks j t } j).2.s.tasks.getD j default with
                wait := "" } })
        else (false, (mergeAttested { st with s.tasks := putTask st.s.tasks j t } j).2)
      else if ch = true then (false, { st with s.tasks := putTask st.s.tasks j { t with wait := "" } })
      else (false, st) := by
  unfold passGate
  rfl

theorem passGate_moves {p : Effect → Bool} (hq : Quiet p) (st : Stepping) (j : Nat) (ls : Bool) (t : Task) (ch : Bool)
    (ht : t.id = (st.s.tasks.getD j default).id) : Moves p j st (passGate st j ls t ch).2 := by
  have hM : Moves p j st (mergeAttested { st with s.tasks := putTask st.s.tasks j t } j).2 :=
    (moves_put p st j t ht).trans ((mergeAttested_gate hq _ j).moves j)
  rw [passGate_eq]
  generalize mergeAttested { st with s.tasks := putTask st.s.tasks j t } j = R at hM ⊢
  split
  · split
    · exact hM.trans (waitAttestation_moves p _ j)
    · split
      · exact hM.trans (moves_put p _ j _ rfl)
      · exact hM
  · split
    · exact moves_put p st j _ ht
    · exact Moves.refl p j st

/-- `passAttested` writes the task at `j` keeping its id; every other task stays or is made done from passed; it
keeps the runs, the open runs and the number of tasks, and adds only tells and reads of attestations. -/
theorem passAttested_moves {p : Effect → Bool} (hq : Quiet p) (st : Stepping) (j : Nat) :
    Moves p j st (passAttested st j).2 := by
  rw [passAttested_eq, recordThen_eq]
  exact passGate_moves hq _ _ _ _ _ (passRecorded_id st j)

/-! ## What entering the task writes -/

/-- `p` passes over each effect that entering task `id` emits but the move's notice: a moot, an open, a tell that a
close holds, and an owe, a held start, a notice or a merge that names `id`. -/
structure Clean (p : Effect → Bool) (id : String) : Prop where
  moot : ∀ e : Effect, e.kind = EffectMoot → p e = false
  opens : ∀ e : Effect, e.kind = EffectOpen → p e = false
  holds : ∀ e : Effect, e.kind = EffectTellCloseHolds → p e = false
  owes : ∀ e : Effect, e.kind = EffectOweTask ∨ e.kind = EffectAwaitAgent ∨ e.kind = EffectAwaitChildren →
    e.owe.task = id → p e = false
  notice : ∀ e : Effect, e.kind = EffectNotice → e.notice.task = id → p e = false
  merge : ∀ e : Effect, e.kind = EffectTakeMerge → e.step.task = id → p e = false

/-- `b` adds to `a` only effects `p` passes over, and keeps its open runs and every run of a task but `id`. -/
def Enters (p : Effect → Bool) (id : String) (a b : Stepping) : Prop :=
  Adds p a b ∧ b.s.runs.filter (fun r => r.task != id) = a.s.runs.filter (fun r => r.task != id) ∧
    b.s.openRuns = a.s.openRuns

theorem Enters.refl (p : Effect → Bool) (id : String) (a : Stepping) : Enters p id a a := ⟨Adds.refl p a, rfl, rfl⟩

theorem Enters.trans {p : Effect → Bool} {id : String} {a b c : Stepping} (h1 : Enters p id a b)
    (h2 : Enters p id b c) : Enters p id a c :=
  ⟨h1.1.trans h2.1, h2.2.1.trans h1.2.1, h2.2.2.trans h1.2.2⟩

theorem Keeps.enters {p : Effect → Bool} {id : String} {a b : Stepping} (h : Keeps p a b) : Enters p id a b :=
  ⟨h.1, by rw [h.2.1], h.2.2.1⟩

theorem Enters.ite {p : Effect → Bool} {id : String} {a A B : Stepping} {c : Prop} {d : Decidable c}
    (hA : c → Enters p id a A) (hB : ¬c → Enters p id a B) : Enters p id a (@ite _ c d A B) := by
  cases d with
  | isTrue h => exact hA h
  | isFalse h => exact hB h

theorem Enters.emit1 {p : Effect → Bool} {id : String} (b : Stepping) (e : Effect)
    (he : p { e with id := b.s.lastEffect + 1 } = false) : Enters p id b (Workflow.emit b e).2 :=
  ⟨(Adds.refl p b).emit e he, rfl, rfl⟩

theorem Enters.record {p : Effect → Bool} {id : String} {a b : Stepping} (he : b.effects = a.effects)
    (hr : b.s.runs = a.s.runs) (ho : b.s.openRuns = a.s.openRuns) : Enters p id a b :=
  ⟨Adds.of_eq he, by rw [hr], ho⟩

theorem filter_set_same {α : Type} [Inhabited α] (q : α → Bool) :
    ∀ (l : List α) (i : Nat) (v : α), q v = false → q (l.getD i default) = false → (l.set i v).filter q = l.filter q
  | [], _, _, _, _ => rfl
  | x :: xs, 0, v, hv, hx => by
    change q x = false at hx
    simp [List.filter_cons, hv, hx]
  | x :: xs, i + 1, v, hv, hx => by
    simp only [List.getD_cons_succ] at hx
    simp only [List.set_cons_succ, List.filter_cons]
    rw [filter_set_same q xs i v hv hx]

theorem bsearch_found {α β : Type} [Inhabited α] (x : List α) (t : β) (c : α → β → Ordering)
    (h : (binarySearchFunc x t c).2 = true) : c (x.getD (binarySearchFunc x t c).1 default) t = .eq := by
  revert h
  unfold binarySearchFunc
  simp only [Id.run_bind, Id.run_pure]
  intro h
  rw [Bool.and_eq_true] at h
  exact beq_iff_eq.mp h.2

/-- A run put among the runs, of task `id`, leaves every run of another task as it was. -/
theorem putRun_filter (runs : List Run) (r : Run) (id : String) (h : r.task = id) :
    (putRun runs r).filter (fun x => x.task != id) = runs.filter (fun x => x.task != id) := by
  unfold putRun put
  dsimp only
  split
  · rename_i hf
    have hb := bsearch_found _ _ _ hf
    have hc := (Ordering.then_eq_eq.mp hb).1
    have hx : (runs.getD (binarySearchFunc runs r _).1 default).task = r.task := Std.LawfulEqOrd.eq_of_compare hc
    refine filter_set_same _ _ _ _ (by simp [h]) ?_
    show ((runs.getD _ default).task != id) = false
    rw [hx, h, bne_self_eq_false]
  · rw [List.filter_append, List.filter_cons]
    simp only [h, bne_self_eq_false, Bool.false_eq_true, ↓reduceIte]
    rw [← List.filter_append, List.take_append_drop]

theorem Enters.record_run {p : Effect → Bool} {id : String} {a b : Stepping} (he : b.effects = a.effects)
    (ho : b.s.openRuns = a.s.openRuns) (hr : ∃ r, b.s.runs = putRun a.s.runs r ∧ r.task = id) : Enters p id a b := by
  obtain ⟨r, hb, ht⟩ := hr
  exact ⟨Adds.of_eq he, by rw [hb]; exact putRun_filter _ _ _ ht, ho⟩

theorem keeps_remember (p : Effect → Bool) (st : Stepping) (t : Task) (step : LineStep) (claim : String) :
    Keeps p st (rememberRunningAgent st t step claim) := by
  unfold rememberRunningAgent
  split
  all_goals exact ⟨Adds.of_eq rfl, rfl, rfl, rfl⟩

theorem keeps_rememberHeld (p : Effect → Bool) (st : Stepping) (task : String) :
    Keeps p st (rememberHeldRetroAgent st task) := by
  unfold rememberHeldRetroAgent
  simp only [Id.run_bind, Id.run_pure]
  repeat' split
  all_goals first | exact Keeps.refl p st | exact keeps_remember p _ _ _ _

theorem keeps_tellEnded {p : Effect → Bool} (st : Stepping) (n : Notice)
    (hn : ∀ e : Effect, e.kind = EffectNotice → e.notice = n → p e = false) : Keeps p st (tellEnded st n) := by
  unfold tellEnded
  split
  · exact (Keeps.refl p st).emit _ (hn _ rfl rfl)
  · exact Keeps.refl p st

theorem keeps_mootOwed {p : Effect → Bool} (st : Stepping) (m : Owed → Bool) (by_ : Core.Withdrawal)
    (hm : ∀ e : Effect, e.kind = EffectMoot → p e = false) : Keeps p st (mootOwed st m by_) := by
  unfold mootOwed
  simp only [Id.run_bind]
  split
  all_goals
    exact forIn_inv (β := Stepping × List Owed) _ _ _ (fun q => Keeps p st q.1) (Keeps.refl p st)
      (fun o q hq => by
        split
        · exact hq
        · exact hq.emit _ (hm _ rfl))

theorem keeps_mootAgentTask {p : Effect → Bool} (st : Stepping) (task : String) (by_ : Core.Withdrawal)
    (hm : ∀ e : Effect, e.kind = EffectMoot → p e = false) : Keeps p st (mootAgentTask st task by_) := by
  unfold mootAgentTask
  simp only [Id.run_bind, Id.run_pure]
  refine forIn_inv (β := Stepping × Nat) _ _ _ (fun q => Keeps p st q.1) (Keeps.refl p st) ?_
  intro _ q hq
  split
  · exact hq
  · split
    · exact hq
    · show Keeps p st (removeAgentWait (Workflow.emit q.1 _).2 q.2)
      exact hq.emit _ (hm _ rfl)

/-- The owe of a task's start and the open of its wait. -/
def oweEffect (st : Stepping) (o : Owe) : Effect :=
  { (default : Effect) with id := st.s.lastEffect + 1, kind := EffectOweTask, owe := o }

def oweOpen (st : Stepping) (o : Owe) : Effect :=
  { (default : Effect) with
    id := st.s.lastEffect + 1 + 1, kind := EffectOpen,
    «open» := { kind := ObligationStep, subject := subjectOf st.s.issue o.task o.place o.role o.entry,
                episode := st.s.lastEffect + 1, owner := st.s.owner, workLimit := Core.DeliverBound, «until» := 0 } }

theorem owe_effects (st : Stepping) (o : Owe) :
    (owe st EffectOweTask o).effects = st.effects ++ [oweEffect st o, oweOpen st o] := by
  unfold owe Workflow.emit
  simp only [List.append_assoc, List.cons_append, List.nil_append]
  rfl

theorem keeps_owe {p : Effect → Bool} {id : String} (C : Clean p id) (st : Stepping) (o : Owe)
    (ho : o.task = id) : Keeps p st (owe st EffectOweTask o) := by
  refine ⟨⟨_, owe_effects st o, fun e he => ?_⟩, rfl, rfl, rfl⟩
  simp only [List.mem_cons, List.not_mem_nil, or_false] at he
  rcases he with rfl | rfl
  · exact C.owes _ (Or.inl rfl) ho
  · exact C.opens _ rfl

theorem enters_owe {p : Effect → Bool} {id : String} (C : Clean p id) (st : Stepping) (o : Owe)
    (ho : o.task = id) : Enters p id st (owe st EffectOweTask o) :=
  (keeps_owe C st o ho).enters

open Lean in
/-- The stepping a record `Stepping.mk` was updated from: an update copies its source's effects. -/
def recordBase? (x : Expr) : Option Expr :=
  match x.getArg! 1 with
  | .proj ``Workflow.Stepping 1 b => some b
  | e => if e.isAppOfArity ``Workflow.Stepping.effects 1 then some e.appArg! else none

set_option hygiene false in
open Lean Elab Tactic Meta in
/-- One step of `Enters p id a b` by the head of `b`: `a` itself, an `if`, a record update of a base, or a call
whose lemma below says what it keeps. Choosing by the head keeps the unifier from unfolding the calls; the lemmas
are named unhygienically because they follow the tactic. -/
elab "enters_step" : tactic => do
  let tgt ← withTransparency .none <| whnf (← instantiateMVars (← getMainTarget))
  unless tgt.isAppOfArity ``Enters 4 do
    throwError "enters_step: the goal is not `Enters p id a b`"
  let a := tgt.getArg! 2
  let x ← withTransparency .none <| whnf (tgt.getArg! 3)
  if x == a then
    evalTactic (← `(tactic| exact Enters.refl _ _ _))
    return
  if x.isAppOfArity ``ite 5 then
    evalTactic (← `(tactic| refine Enters.ite (fun _ => ?_) (fun _ => ?_)))
    return
  if x.isAppOfArity ``Workflow.Stepping.mk 3 then
    let some base := recordBase? x | throwError "enters_step: record effects have no base"
    withMainContext do
      let p := tgt.getArg! 0
      let id := tgt.getArg! 1
      let h1 ← mkFreshExprSyntheticOpaqueMVar (mkAppN (mkConst ``Enters) #[p, id, a, base])
      let h2 ← mkFreshExprSyntheticOpaqueMVar (mkAppN (mkConst ``Enters) #[p, id, base, x])
      (← getMainGoal).assign (mkAppN (mkConst ``Enters.trans) #[p, id, a, base, x, h1, h2])
      replaceMainGoal [h2.mvarId!, h1.mvarId!]
      evalTactic (← `(tactic| first
        | exact Enters.record rfl rfl rfl
        | refine Enters.record_run rfl rfl ⟨_, rfl, ?_⟩))
    return
  let inner : Expr := match x with
    | .proj ``Prod 1 e => e
    | _ => if x.isAppOfArity ``Prod.snd 3 then x.appArg! else x
  let tac ← (match inner.getAppFn.constName? with
    | some ``Workflow.emit => `(tactic| refine Enters.trans ?_ (Enters.emit1 _ _ ?_))
    | some ``Workflow.holdsStart => `(tactic| refine Enters.trans ?_ (holdsStart_enters ?_ _ _ _ _ _ ?_ ?_ ?_))
    | some ``Workflow.tellEnded => `(tactic| refine Enters.trans ?_ (Keeps.enters (keeps_tellEnded _ _ ?_)))
    | some ``Workflow.mootOwed => `(tactic| refine Enters.trans ?_ (Keeps.enters (keeps_mootOwed _ _ _ ?_)))
    | some ``Workflow.mootAgentTask =>
      `(tactic| refine Enters.trans ?_ (Keeps.enters (keeps_mootAgentTask _ _ _ ?_)))
    | some ``Workflow.forgetRunningAgent => `(tactic| refine Enters.trans ?_ (Keeps.enters (keeps_forget _ _ _)))
    | some ``Workflow.rememberRunningAgent =>
      `(tactic| refine Enters.trans ?_ (Keeps.enters (keeps_remember _ _ _ _ _)))
    | some ``Workflow.rememberHeldRetroAgent =>
      `(tactic| refine Enters.trans ?_ (Keeps.enters (keeps_rememberHeld _ _ _)))
    | some ``Workflow.owe => `(tactic| refine Enters.trans ?_ (enters_owe ?_ _ _ ?_))
    | some ``Workflow.waitAgent => `(tactic| refine Enters.trans ?_ (waitAgent_enters ?_ _ _ _ _ _ ?_))
    | some ``Workflow.takeMerge => `(tactic| refine Enters.trans ?_ (takeMerge_enters ?_ _ _ _ _ _ ?_ ?_))
    | some ``Workflow.enterReady =>
      `(tactic| refine Enters.trans ?_ (enterReady_enters ?_ _ _ _ _ _ _ _ _ _ _ ?_ ?_))
    | some ``Workflow.holdRetro => `(tactic| refine Enters.trans ?_ (holdRetro_enters ?_ _ _ _ _ _ ?_ ?_))
    | _ => throwError "enters_step: no rule for {inner.getAppFn}" : TacticM (TSyntax `tactic))
  evalTactic tac

/-- Closes what `enters_step` leaves: that `p` passes over a literal effect, and the hypotheses of its lemmas. -/
macro "enters_close" : tactic => `(tactic| first
  | assumption
  | exact Enters.refl _ _ _
  | exact Clean.moot (by assumption)
  | exact Clean.moot (by assumption) _ rfl
  | exact Clean.opens (by assumption) _ rfl
  | exact Clean.holds (by assumption) _ rfl
  | exact Clean.owes (by assumption) _ (Or.inl rfl) (by assumption)
  | exact Clean.owes (by assumption) _ (Or.inr (Or.inl rfl)) (by assumption)
  | exact Clean.owes (by assumption) _ (Or.inr (Or.inr rfl)) (by assumption)
  | exact Clean.notice (by assumption) _ rfl (by assumption)
  | exact Clean.merge (by assumption) _ rfl (by assumption))

theorem waitAgent_enters {p : Effect → Bool} {id : String} (C : Clean p id) (st : Stepping) (t : Task)
    (step : LineStep) (start : Owe) (since : Core.Time) (ht : t.id = id) :
    Enters p id st (waitAgent st t step start since) := by
  unfold waitAgent
  dsimp only [Id.run, pure, bind]
  repeat' enters_step
  all_goals enters_close

theorem takeMerge_enters {p : Effect → Bool} {id : String} (C : Clean p id) (st : Stepping) (t : Task)
    (step : LineStep) (claim : String) (n : Notice)
    (hn : ∀ e : Effect, e.kind = EffectNotice → e.notice = n → p e = false) (ht : t.id = id) :
    Enters p id st (takeMerge st t step claim n) := by
  unfold takeMerge
  dsimp only [Id.run, pure, bind]
  repeat' enters_step
  all_goals enters_close

set_option maxHeartbeats 1000000 in
theorem enterReady_enters {p : Effect → Bool} {id : String} (C : Clean p id) (st : Stepping) (t : Task)
    (step : LineStep) (claim : String) (mb : Bool) (c : Handoff) (reason : String) (n : Notice) (fromAgent : Bool)
    (failed : FailedInput) (hn : ∀ e : Effect, e.kind = EffectNotice → e.notice = n → p e = false) (ht : t.id = id) :
    Enters p id st (enterReady st t step claim mb c reason n fromAgent failed) := by
  unfold enterReady
  dsimp only [Id.run, pure, bind]
  repeat' enters_step
  all_goals enters_close

theorem holdRetro_enters {p : Effect → Bool} {id : String} (C : Clean p id) (st : Stepping) (ti : Nat) (t : Task)
    (hold : RetroHold) (n : Notice) (hn : ∀ e : Effect, e.kind = EffectNotice → e.notice = n → p e = false)
    (ht : t.id = id) : Enters p id st (holdRetro st ti t hold n) := by
  unfold holdRetro
  dsimp only [Id.run, pure, bind]
  repeat' enters_step
  all_goals enters_close

/-- Where the state has two tasks or more, no start waits on open children (`childrenHold`), so a hold keeps every
run. -/
theorem holdsStart_enters {p : Effect → Bool} {id : String} (C : Clean p id) (st : Stepping) (t : Task) (mb : Bool)
    (c : Handoff) (n : Notice) (hn : ∀ e : Effect, e.kind = EffectNotice → e.notice = n → p e = false)
    (ht : t.id = id) (h2 : 1 < st.s.tasks.length) : Enters p id st (holdsStart st t mb c n).2 := by
  have hch : childrenHold st t n.phase = false := by
    unfold childrenHold
    simp [show ¬ st.s.tasks.length ≤ 1 by omega]
  unfold holdsStart
  dsimp only [Id.run, pure, bind]
  split
  · exact holdRetro_enters C _ _ _ _ _ hn ht
  · split
    · rename_i h
      rw [hch] at h
      exact absurd h Bool.false_ne_true
    · split
      all_goals
        dsimp only
        repeat' enters_step
        all_goals enters_close

/-- Entering task `t` in a state of two tasks or more adds only effects `p` passes over, and keeps the open runs and
every run of another task. -/
theorem enter_enters {p : Effect → Bool} (st : Stepping) (t : Task) (mb : Bool) (c : Handoff) (reason : String)
    (n : Notice) (C : Clean p t.id) (hn : ∀ e : Effect, e.kind = EffectNotice → e.notice = n → p e = false)
    (hk : key t = key (st.s.tasks.getD (taskIndex st.s.tasks t.id).1 default)) (h2 : 1 < st.s.tasks.length) :
    Enters p t.id st (enter st t mb c reason n) := by
  have hF := holdsStart_frame (forgetRunningAgent st t.id) t mb c n (by rw [forgetRunningAgent_tasks]; exact hk)
  rw [forgetRunningAgent_tasks] at hF
  have hSH : Enters p t.id st (holdsStart (forgetRunningAgent st t.id) t mb c n).2 :=
    (keeps_forget p st t.id).enters.trans
      (holdsStart_enters C _ t mb c n hn rfl (by rw [forgetRunningAgent_tasks]; exact h2))
  unfold enter
  dsimp only [Id.run, pure, bind]
  generalize holdsStart (forgetRunningAgent st t.id) t mb c n = q at hF hSH ⊢
  obtain ⟨holds, H⟩ := q
  dsimp only at hF hSH ⊢
  have hi : taskIndex H.s.tasks t.id = taskIndex st.s.tasks t.id := hF.taskIndex t.id
  have hu : (H.s.tasks.getD (taskIndex H.s.tasks t.id).1 default).id = t.id := by
    rw [hi]
    exact congrArg Prod.fst ((hF.key_eq _).trans hk.symm)
  generalize H.s.tasks.getD (taskIndex H.s.tasks t.id).1 default = u at hu ⊢
  refine Enters.trans (b := H) hSH ?_
  repeat' enters_step
  all_goals enters_close

/-! ## What a move on writes -/

/-- What a move on of the task at `ti`, of id `id`, keeps: it adds only effects `p` passes over, keeps the open runs,
every run of another task and the number of tasks, and leaves every other task as it was or made done from passed. -/
def MovesOn (p : Effect → Bool) (ti : Nat) (id : String) (a b : Stepping) : Prop :=
  Enters p id a b ∧ b.s.tasks.length = a.s.tasks.length ∧
    ∀ i, i ≠ ti → DoneOrSame (a.s.tasks.getD i default) (b.s.tasks.getD i default)

theorem Moves.movesOn {p : Effect → Bool} {ti : Nat} {a b : Stepping} (h : Moves p ti a b) (id : String) :
    MovesOn p ti id a b :=
  ⟨⟨h.1, by rw [h.2.1], h.2.2.1⟩, h.2.2.2.1, h.2.2.2.2.1⟩

theorem MovesOn.emit {p : Effect → Bool} {ti : Nat} {id : String} {a b : Stepping} (h : MovesOn p ti id a b)
    (e : Effect) (he : p { e with id := b.s.lastEffect + 1 } = false) : MovesOn p ti id a (Workflow.emit b e).2 :=
  ⟨h.1.trans (Enters.emit1 b e he), h.2.1, h.2.2⟩

theorem MovesOn.trans {p : Effect → Bool} {ti : Nat} {id : String} {a b c : Stepping} (h1 : MovesOn p ti id a b)
    (h2 : MovesOn p ti id b c) : MovesOn p ti id a c :=
  ⟨h1.1.trans h2.1, h2.2.1.trans h1.2.1, fun i hi => (h1.2.2 i hi).trans (h2.2.2 i hi)⟩

theorem Moves.ids {p : Effect → Bool} {ti : Nat} {a b : Stepping} (h : Moves p ti a b) :
    b.s.tasks.map (·.id) = a.s.tasks.map (·.id) := by
  refine ids_of_getD h.2.2.2.1 (fun j _ => ?_)
  by_cases hj : j = ti
  · subst hj; exact h.2.2.2.2.2
  · exact congrArg Prod.fst (h.2.2.2.2.1 j hj).key_eq

/-- The step's end, whose record names the move's run. -/
theorem end_off {p : Effect → Bool} {w : StepRecord}
    (hw : ∀ e : Effect, e.kind = EffectEndStep → e.step.task = w.task → p e = false) (i : Core.EffectID) :
    p { (default : Effect) with
      id := i, kind := EffectEndStep,
      step := if (w.result == "") = true then { w with result := ResultPassed } else w } = false :=
  hw _ rfl (by dsimp only; split <;> rfl)

/-- A move on of the task at `ti` in a state of distinct ids and two tasks or more: every other task stays or is made
done from passed, the open runs and every run of another task stay, and only effects `p` passes over are added. -/
theorem moveOn_movesOn {p : Effect → Bool} (hq : Quiet p) (st : Stepping) (ti : Nat) (c : Handoff) (n : Notice)
    (w : StepRecord) (C : Clean p (st.s.tasks.getD ti default).id)
    (hn : ∀ e : Effect, e.kind = EffectNotice → e.notice = n → p e = false)
    (hw : ∀ e : Effect, e.kind = EffectEndStep → e.step.task = w.task → p e = false)
    (hti : ti < st.s.tasks.length) (hnd : (st.s.tasks.map (·.id)).Nodup) (h2 : 1 < st.s.tasks.length) :
    MovesOn p ti (st.s.tasks.getD ti default).id st (moveOn st ti c n w) := by
  have hP := passAttested_moves hq st ti
  unfold moveOn
  dsimp only [Id.run, pure, bind]
  generalize passAttested st ti = q at hP ⊢
  obtain ⟨held, P⟩ := q
  dsimp only at hP ⊢
  have hPM := hP.movesOn (st.s.tasks.getD ti default).id
  have hPids := hP.ids
  have hPlen : P.s.tasks.length = st.s.tasks.length := hP.2.2.2.1
  have hid : (P.s.tasks.getD ti default).id = (st.s.tasks.getD ti default).id := hP.2.2.2.2.2
  split
  · split
    · exact hPM.emit _ (end_off hw _)
    · exact hPM
  · generalize hT : P.s.tasks.getD ti default = T at hid ⊢
    split
    · refine MovesOn.emit ?_ _ (end_off hw _)
      refine hPM.trans (((((keeps_forget p P T.id).moves ti).trans
        (moves_put p _ ti { T with state := doneState P.s T } ?_)).movesOn _).trans ?_)
      · rw [forgetRunningAgent_tasks, hT]
      · exact ((keeps_tellEnded _ n hn).moves ti).movesOn _
    · refine MovesOn.emit ?_ _ (end_off hw _)
      let T' : Task := { T with «at» := T.«at» + 1 }
      let X : Stepping := { P with s.tasks := putTask P.s.tasks ti T' }
      have hXM : MovesOn p ti (st.s.tasks.getD ti default).id st X :=
        hPM.trans ((moves_put p P ti T' (by rw [hT])).movesOn _)
      have hl : ti < P.s.tasks.length := by rw [hPlen]; exact hti
      have hXids : X.s.tasks.map (·.id) = st.s.tasks.map (·.id) := by
        show (putTask P.s.tasks ti T').map (·.id) = _
        rw [ids_put (by rw [hT]), hPids]
      have hXnd : (X.s.tasks.map (·.id)).Nodup := by rw [hXids]; exact hnd
      have hXget : X.s.tasks.getD ti default = T' := putTask_getD_self hl
      have hXl : ti < X.s.tasks.length := by show ti < (putTask P.s.tasks ti T').length; simpa [putTask] using hl
      have hidx : (taskIndex X.s.tasks T'.id).1 = ti := by
        have := taskIndex_nodup hXnd hXl
        rwa [hXget] at this
      have hk : key T' = key (X.s.tasks.getD (taskIndex X.s.tasks T'.id).1 default) := by rw [hidx, hXget]
      have hT'id : T'.id = (st.s.tasks.getD ti default).id := hid
      have hXlen : X.s.tasks.length = st.s.tasks.length := by
        have := congrArg List.length hXids
        simpa using this
      have hE := enter_enters X T' false c "" n (hT'id ▸ C) hn hk (by rw [hXlen]; exact h2)
      have hF := enter_frame X T' false c "" n hk
      rw [hidx] at hF
      rw [hT'id] at hE
      exact hXM.trans ⟨hE, hF.1, fun i hi => Or.inl (hF.2.1 i hi)⟩

/-! ## The failed inputs, and the defect the copy reads -/

/-- A loop that leaves with `v` at the first element `bad` marks. -/
theorem forIn_first {α β : Type} (bad : α → Bool) (v : β) : ∀ l : List α,
    (forIn (m := Id) l ((none : Option β), ()) fun a _ =>
      if bad a = true then pure (ForInStep.done (some v, ())) else pure (ForInStep.yield (none, ()))).run.1 =
      if l.any bad then some v else none
  | [] => rfl
  | a :: l => by
    rw [List.forIn_cons]
    by_cases h : bad a = true
    · simp [h]
    · simp only [h, Bool.false_eq_true, ↓reduceIte, List.any_cons, Bool.false_or]
      exact forIn_first bad v l

/-- A loop that appends each element `c` marks. -/
theorem forIn_filter {α : Type} (c : α → Bool) : ∀ (l init : List α),
    (forIn (m := Id) l init fun a r =>
      if c a = true then pure (ForInStep.yield (r ++ [a])) else pure (ForInStep.yield r)).run =
      init ++ l.filter c
  | [], init => by simp
  | a :: l, init => by
    rw [List.forIn_cons]
    by_cases h : c a = true
    · simp only [h, ↓reduceIte, List.filter_cons]
      rw [show init ++ a :: l.filter c = (init ++ [a]) ++ l.filter c by simp]
      exact forIn_filter c l (init ++ [a])
    · simp only [h, Bool.false_eq_true, ↓reduceIte, List.filter_cons]
      exact forIn_filter c l init

theorem failedInputs_sublist (s : State) (t : Task) (p e : Int64) :
    (failedInputs s t p e).Sublist (attestedInputs s t p) := by
  unfold failedInputs
  simp only [Id.run_bind]
  rw [Id.run_pure, forIn_filter _ _ [], List.nil_append]
  exact List.filter_sublist

/-- The failed inputs of a step that attests, of a task that implements nothing, are distinct tasks of the state, each
of which implements, and `T` is none of them. -/
theorem failedOf_spec (s : State) (ti : Nat) (hc : Contract s) (ha : Attesting s ti) :
    (failedOf s (s.tasks.getD ti default)).Nodup ∧
      (∀ x ∈ failedOf s (s.tasks.getD ti default), ∃ u ∈ s.tasks, u.id = x ∧ implements u = true) ∧
      (s.tasks.getD ti default).id ∉ failedOf s (s.tasks.getD ti default) := by
  obtain ⟨hti, himp, hok, hat, hatt, -⟩ := ha
  have hTmem := getD_mem hti
  generalize s.tasks.getD ti default = T at himp hok hat hTmem ⊢
  have hin : attestedInputs s T T.«at» = implementationInputs s.tasks T := by
    unfold attestedInputs
    simp [hatt, hok, hat, himp]
  have hsub := failedInputs_sublist s T T.«at» (entryRun s.runs T.id T.«at» (stepAt T T.«at»).1.role).1.entry
  rw [hin] at hsub
  obtain ⟨hnd, hmem⟩ := implementationInputs_spec s.tasks T hc.1
  have hm : ∀ x ∈ failedOf s T, ∃ u ∈ s.tasks, u.id = x ∧ implements u = true := fun x hx => hmem x (hsub.subset hx)
  refine ⟨hnd.sublist hsub, hm, fun hT => ?_⟩
  obtain ⟨u, hu, hue, huimp⟩ := hm T.id hT
  have h1 := taskOf_getD hc.1 hu
  have h2 := taskOf_getD hc.1 hTmem
  rw [hue] at h1
  rw [h1] at h2
  rw [h2, himp] at huimp
  cases huimp

/-- A task whose work is on main is a task of the state: `taskOf` finds it. -/
theorem found_of_onMain {tasks : List Task} {x : String} (h : OnMain (taskOf tasks x).1) : (taskOf tasks x).2 = true := by
  unfold taskOf at h ⊢
  generalize taskIndex tasks x = q at h ⊢
  obtain ⟨i, ok⟩ := q
  cases ok
  · simp only [Bool.false_eq_true, ↓reduceIte] at h
    exact absurd h (by decide)
  · rfl

theorem defectOf_eq (s : State) (ti : Nat) (ha : Attesting s ti) :
    defectOf s (s.tasks.getD ti default) 0 =
      if (failedOf s (s.tasks.getD ti default)).any
          (fun id => !(taskOf s.tasks id).2 || !onMain (taskOf s.tasks id).1) then ("", false)
      else ((defectFor s (s.tasks.getD ti default)).why, decide ((failedOf s (s.tasks.getD ti default)).length > 0)) := by
  obtain ⟨-, himp, hok, hat, -, hne⟩ := ha
  generalize s.tasks.getD ti default = T at himp hok hat hne ⊢
  have h4 : ((attestedInputs s T T.«at»).length == 0) = false := by simpa using hne
  unfold defectOf
  simp only [Id.run_bind, himp, hok, hat, h4, Bool.not_true, Bool.or_false, Bool.false_or, Bool.false_eq_true,
    ↓reduceIte]
  rw [forIn_first]
  cases h : (failedOf s T).any (fun id => !(taskOf s.tasks id).2 || !onMain (taskOf s.tasks id).1)
  all_goals
    simp only [failedOf] at h
    simp only [h, Bool.false_eq_true, ↓reduceIte]
    rfl

theorem defectOf_onMain (s : State) (ti : Nat) (ha : Attesting s ti)
    (hne : failedOf s (s.tasks.getD ti default) ≠ [])
    (hall : ∀ x ∈ failedOf s (s.tasks.getD ti default), OnMain (taskOf s.tasks x).1) :
    defectOf s (s.tasks.getD ti default) 0 = ((defectFor s (s.tasks.getD ti default)).why, true) := by
  rw [defectOf_eq s ti ha]
  have hany : (failedOf s (s.tasks.getD ti default)).any
      (fun id => !(taskOf s.tasks id).2 || !onMain (taskOf s.tasks id).1) = false := by
    rw [List.any_eq_false]
    intro x hx
    simp [found_of_onMain (hall x hx), show onMain (taskOf s.tasks x).1 = true from hall x hx]
  have hlen : decide ((failedOf s (s.tasks.getD ti default)).length > 0) = true := by
    simpa [List.length_pos_iff] using hne
  simp only [hany, Bool.false_eq_true, ↓reduceIte, hlen]

theorem defectOf_notOnMain (s : State) (ti : Nat) (ha : Attesting s ti)
    (hnot : ¬ ∀ x ∈ failedOf s (s.tasks.getD ti default), OnMain (taskOf s.tasks x).1) :
    defectOf s (s.tasks.getD ti default) 0 = ("", false) := by
  rw [defectOf_eq s ti ha]
  have hany : (failedOf s (s.tasks.getD ti default)).any
      (fun id => !(taskOf s.tasks id).2 || !onMain (taskOf s.tasks id).1) = true := by
    rw [List.any_eq_true]
    refine Classical.byContradiction fun h => hnot fun x hx => Classical.byContradiction fun hx' => h ⟨x, hx, ?_⟩
    cases ho : onMain (taskOf s.tasks x).1
    · simp
    · exact absurd ho hx'
  simp only [hany, ↓reduceIte]

/-! ## Effects that name another task -/

/-- The effect names a task other than `id`, and is neither a tell nor a read of attestations. -/
def strays (id : String) (e : Effect) : Bool :=
  match named e with
  | some n => n != id && e.kind != EffectTell && e.kind != EffectReadInputs
  | none => false

/-- The effect owes or holds a task's start. -/
def startKind (e : Effect) : Bool :=
  e.kind == EffectOweTask || e.kind == EffectAwaitAgent || e.kind == EffectAwaitChildren

/-- The effect records a defect, or owes or holds the start of a task other than `id`. -/
def foreign (id : String) (e : Effect) : Bool := isDefect e || startKind e && e.owe.task != id

macro "kind_off" : tactic => `(tactic| simp (config := { decide := true }) [strays, foreign, startKind, named, isDefect,
  EffectMoot, EffectOpen, EffectTellCloseHolds, EffectOweTask, EffectOweEntry, EffectAwaitAgent, EffectAwaitChildren,
  EffectNotice, EffectEndStep, EffectReportStep, EffectRateRetro, EffectTakeMerge, EffectTell, EffectLateReview,
  EffectReadInputs, EffectJoin, EffectRecordDefect, EffectCancelTask, *])

theorem strays_clean (id : String) : Clean (strays id) id where
  moot e h := by kind_off
  opens e h := by kind_off
  holds e h := by kind_off
  owes e h ht := by rcases h with h | h | h <;> kind_off
  notice e h ht := by kind_off
  merge e h ht := by kind_off

theorem strays_quiet (id : String) : Quiet (strays id) := by
  intro e h
  rcases h with h | h <;> kind_off

theorem foreign_clean (id : String) : Clean (foreign id) id where
  moot e h := by kind_off
  opens e h := by kind_off
  holds e h := by kind_off
  owes e h ht := by rcases h with h | h | h <;> kind_off
  notice e h ht := by kind_off
  merge e h ht := by kind_off

theorem foreign_quiet (id : String) : Quiet (foreign id) := by
  intro e h
  rcases h with h | h <;> kind_off

/-- An effect that owes or holds the start of task `i`, other than `id`, is foreign to `id`. -/
theorem foreign_of_start {id i : String} {e : Effect} (hi : i ≠ id) (h : isStart i e = true) : foreign id e = true := by
  unfold isStart at h
  unfold foreign startKind
  simp only [Bool.and_eq_true, beq_iff_eq] at h
  simp only [h.1, h.2, Bool.true_and, Bool.or_eq_true, bne_iff_ne, ne_eq]
  exact Or.inr hi

/-- An effect that owes or holds the start of task `i`, other than `id`, strays from `id`. -/
theorem strays_of_start {id i : String} {e : Effect} (hi : i ≠ id) (h : isStart i e = true) : strays id e = true := by
  unfold isStart at h
  simp only [Bool.and_eq_true, beq_iff_eq, Bool.or_eq_true] at h
  obtain ⟨hk, ht⟩ := h
  rcases hk with (hk | hk) | hk <;> kind_off

/-- Where `b` adds only effects `q` passes over, it adds none that `p` selects, for `p` below `q`. -/
theorem count_adds {p q : Effect → Bool} {a b : Stepping} (h : Adds q a b) (hpq : ∀ e, p e = true → q e = true) :
    count p b = count p a := by
  obtain ⟨l, he, hl⟩ := h
  have h0 : l.countP p = 0 := List.countP_eq_zero.mpr fun e he' hp => by
    have := hl e he'
    rw [hpq e hp] at this
    cases this
  unfold count
  rw [he, List.countP_append, h0, Nat.add_zero]

/-! ## The two cases of the copy's report path -/

theorem returnWork_defect (st : Stepping) (ti : Nat) (rt : Int64) (c : Handoff) (reason : String) (round : Bool)
    (ended : Notice) (worked : StepRecord) (why : String)
    (h : defectOf st.s (st.s.tasks.getD ti default) rt = (why, true)) :
    returnWork st ti rt c reason round ended worked =
      moveOn (Workflow.emit st { (default : Effect) with
        kind := EffectRecordDefect,
        defect := { task := (st.s.tasks.getD ti default).id, place := (st.s.tasks.getD ti default).«at», why } }).2
        ti c ended { worked with result := ResultFailed } := by
  unfold returnWork
  simp only [Id.run_bind, h, ↓reduceIte]
  rfl

/-- Two different members make a list of two elements or more. -/
theorem two_le {α : Type} {l : List α} {a b : α} (ha : a ∈ l) (hb : b ∈ l) (hab : a ≠ b) : 1 < l.length := by
  match l, ha, hb with
  | [x], ha, hb =>
    simp only [List.mem_singleton] at ha hb
    exact absurd (ha.trans hb.symm) hab
  | _ :: _ :: _, _, _ => simp

/-- Case (a): the copy records the defect, then moves the task on (`moveOn`), which adds only effects `p` passes
over and keeps every run of another task, the open runs, the number of tasks, and every other task but as it makes
one done from passed. -/
theorem defect_moves {p : Effect → Bool} (st : Stepping) (ti : Nat) (c : Handoff) (reason : String) (round : Bool)
    (ended : Notice) (worked : StepRecord) (hc : Contract st.s) (ha : Attesting st.s ti)
    (hne : failedOf st.s (st.s.tasks.getD ti default) ≠ [])
    (hall : ∀ x ∈ failedOf st.s (st.s.tasks.getD ti default), OnMain (taskOf st.s.tasks x).1)
    (hq : Quiet p) (C : Clean p (st.s.tasks.getD ti default).id)
    (hn : ∀ e : Effect, e.kind = EffectNotice → e.notice = ended → p e = false)
    (hw : ∀ e : Effect, e.kind = EffectEndStep → e.step.task = worked.task → p e = false) :
    let T := st.s.tasks.getD ti default
    let out := returnWork st ti 0 c reason round ended worked
    (∃ l, out.effects = st.effects ++
        { (default : Effect) with id := st.s.lastEffect + 1, kind := EffectRecordDefect, defect := defectFor st.s T } :: l ∧
        ∀ e ∈ l, p e = false) ∧
      out.s.runs.filter (fun r => r.task != T.id) = st.s.runs.filter (fun r => r.task != T.id) ∧
      out.s.openRuns = st.s.openRuns ∧ out.s.tasks.length = st.s.tasks.length ∧
      ∀ j, j ≠ ti → DoneOrSame (st.s.tasks.getD j default) (out.s.tasks.getD j default) := by
  intro T out
  have hti := ha.1
  obtain ⟨-, hmem, hTnot⟩ := failedOf_spec st.s ti hc ha
  obtain ⟨x, hx⟩ := List.exists_mem_of_ne_nil _ hne
  obtain ⟨u, hu, hux, -⟩ := hmem x hx
  have h2 : 1 < st.s.tasks.length := by
    refine two_le hu (getD_mem hti) (fun h => hTnot ?_)
    have hid : (st.s.tasks.getD ti default).id = x := by rw [← hux, h]
    rw [hid]
    exact hx
  have hout : out = moveOn (Workflow.emit st { (default : Effect) with
      kind := EffectRecordDefect, defect := defectFor st.s T }).2 ti c ended { worked with result := ResultFailed } :=
    returnWork_defect st ti 0 c reason round ended worked _ (defectOf_onMain st.s ti ha hne hall)
  let st1 := (Workflow.emit st { (default : Effect) with kind := EffectRecordDefect, defect := defectFor st.s T }).2
  have hM := moveOn_movesOn hq st1 ti c ended { worked with result := ResultFailed } C hn hw hti hc.1 h2
  rw [← hout] at hM
  obtain ⟨⟨⟨l, hl, hp⟩, hr, ho⟩, hlen, hd⟩ := hM
  exact ⟨⟨l, by rw [hl]; simp [st1, Workflow.emit], hp⟩, hr, ho, hlen, hd⟩

theorem set_getD_self {α : Type} [Inhabited α] : ∀ (l : List α) (i : Nat), l.set i (l.getD i default) = l
  | [], _ => rfl
  | a :: l, 0 => by simp
  | a :: l, i + 1 => by
    show (a :: l).set (i + 1) ((a :: l).getD (i + 1) default) = a :: l
    rw [List.getD_cons_succ, List.set_cons_succ, set_getD_self l i]

theorem forget_effects (st : Stepping) (task : String) : (forgetRunningAgent st task).effects = st.effects := by
  unfold forgetRunningAgent
  repeat' split
  all_goals rfl

/-- `waitAttestation` emits nothing and makes the task at `ti` wait for attestation. -/
theorem waitAttestation_spec (st : Stepping) (ti : Nat) :
    (waitAttestation st ti).effects = st.effects ∧
      (waitAttestation st ti).s.tasks =
        putTask st.s.tasks ti { st.s.tasks.getD ti default with wait := WaitAttestation } := by
  unfold waitAttestation
  dsimp only
  split
  · exact ⟨forget_effects _ _, by rw [forgetRunningAgent_tasks]⟩
  · rename_i hw
    simp only [bne_iff_ne, ne_eq, Decidable.not_not] at hw
    refine ⟨rfl, ?_⟩
    rw [← hw]
    exact (set_getD_self _ _).symm

/-- Case (b): `returnAttested` makes the task wait for attestation, tells the tasks waiting on each failed input
(tells only), and returns the failed inputs (`returnInputs`). -/
theorem returnAttested_inputs {q : Effect → Bool} (hq : Quiet q) (st : Stepping) (ti : Nat) (c : Handoff)
    (round : Bool) (ha : Attesting st.s ti) (hne : failedOf st.s (st.s.tasks.getD ti default) ≠ []) :
    ∃ Y base, Keeps q (waitAttestation st ti) Y ∧
      returnAttested st ti c round =
        (true, returnInputs Y (failedOf st.s (st.s.tasks.getD ti default)) base round c "") := by
  obtain ⟨-, himp, -, -, hatt, hin⟩ := ha
  have h1 : (!st.s.attests || implements (st.s.tasks.getD ti default) ||
      (attestedInputs st.s (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at»).length == 0) = false := by
    have hl : ((attestedInputs st.s (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at»).length == 0)
        = false := by simpa using hin
    simp only [hatt, himp, hl, Bool.not_true, Bool.false_or, Bool.or_false]
  have h2 : ((failedOf st.s (st.s.tasks.getD ti default)).length == 0) = false := by simpa using hne
  refine ⟨?Y, ?base, ?k, ?e⟩
  case e =>
    unfold returnAttested
    simp only [Id.run_bind, h1, h2, Bool.false_eq_true, ↓reduceIte]
    rfl
  case k =>
    refine forIn_inv _ _ _ (Keeps q (waitAttestation st ti)) (Keeps.refl _ _) ?_
    intro a b hb
    exact hb.trans (tellInputHead_keeps hq _ _ _ _ _)

/-- The effect owes or holds a start, or records a defect. -/
def startOrDefect (e : Effect) : Bool := isDefect e || startKind e

theorem startOrDefect_quiet : Quiet startOrDefect := by
  intro e h
  rcases h with h | h <;> simp (config := { decide := true }) [startOrDefect, isDefect, startKind, h, EffectTell,
    EffectReadInputs, EffectRecordDefect, EffectOweTask, EffectAwaitAgent, EffectAwaitChildren]

theorem start_startOrDefect (i : String) (e : Effect) (h : isStart i e = true) : startOrDefect e = true := by
  unfold isStart at h
  unfold startOrDefect startKind
  simp only [Bool.and_eq_true] at h
  simp [h.1]

theorem defect_startOrDefect (e : Effect) (h : isDefect e = true) : startOrDefect e = true := by
  simp [startOrDefect, h]

theorem end_not_start (i : String) (st : Stepping) (w : StepRecord) :
    isStart i { (default : Effect) with id := st.s.lastEffect + 1, kind := EffectEndStep, step := w } = false ∧
      isDefect { (default : Effect) with id := st.s.lastEffect + 1, kind := EffectEndStep, step := w } = false := by
  constructor <;> simp (config := { decide := true }) [isStart, isDefect, EffectEndStep, EffectOweTask, EffectAwaitAgent,
    EffectAwaitChildren, EffectRecordDefect]

/-- Case (b): no defect; the task waits for attestation at its place; each failed input that may go back returns, its
start owed or held; every other task stays. -/
theorem inputs_case (st : Stepping) (ti : Nat) (c : Handoff) (reason : String) (round : Bool) (ended : Notice)
    (worked : StepRecord) (hc : Contract st.s) (ha : Attesting st.s ti)
    (hnot : ¬ ∀ x ∈ failedOf st.s (st.s.tasks.getD ti default), OnMain (taskOf st.s.tasks x).1) :
    let T := st.s.tasks.getD ti default
    let failed := failedOf st.s T
    let out := returnWork st ti 0 c reason round ended worked
    defects out = defects st ∧ out.s.tasks.length = st.s.tasks.length ∧
      out.s.tasks.getD ti default = { T with wait := WaitAttestation } ∧
      ∀ j < st.s.tasks.length, j ≠ ti →
        (Goes failed (st.s.tasks.getD j default) →
          Returned (round || isDone (st.s.tasks.getD j default)) (st.s.tasks.getD j default)
            (out.s.tasks.getD j default) ∧
          InputEntered (st.s.tasks.getD j default) (out.s.tasks.getD j default) ∧
          starts (st.s.tasks.getD j default).id st < starts (st.s.tasks.getD j default).id out) ∧
        (¬ Goes failed (st.s.tasks.getD j default) → out.s.tasks.getD j default = st.s.tasks.getD j default) := by
  intro T failed out
  have hti := ha.1
  have hne : failed ≠ [] := by
    intro h
    apply hnot
    intro x hx
    rw [show failedOf st.s (st.s.tasks.getD ti default) = failed from rfl, h] at hx
    cases hx
  obtain ⟨hnd, hmem, hTnot⟩ := failedOf_spec st.s ti hc ha
  have hdef := defectOf_notOnMain st.s ti ha hnot
  obtain ⟨Y, base, hY, hRA⟩ := returnAttested_inputs startOrDefect_quiet st ti c round ha hne
  obtain ⟨hWe, hWt⟩ := waitAttestation_spec st ti
  have hYt : Y.s.tasks = putTask st.s.tasks ti { T with wait := WaitAttestation } := by rw [hY.2.2.2, hWt]
  have hYc : Contract Y.s := contract_put st.s hc (T := T) (u := { T with wait := WaitAttestation }) rfl rfl rfl
    (getD_mem hti) Y.s hYt
  have hYin : ∀ id ∈ failed, id ∈ Y.s.tasks.map (·.id) := by
    intro id hid
    rw [hYt, ids_put (by rfl)]
    obtain ⟨u, hu, rfl, -⟩ := hmem id hid
    exact List.mem_map_of_mem hu
  have hYlen : Y.s.tasks.length = st.s.tasks.length := by rw [hYt]; simp [putTask]
  have hYti : Y.s.tasks.getD ti default = { T with wait := WaitAttestation } := by rw [hYt]; exact putTask_getD_self hti
  have hYj : ∀ j, j ≠ ti → Y.s.tasks.getD j default = st.s.tasks.getD j default := fun j hj => by
    rw [hYt]; exact putTask_getD_ne hj
  have hYd : defects Y = defects st := (count_adds hY.1 defect_startOrDefect).trans (by simp only [defects, count, hWe])
  have hYs : ∀ i, starts i Y = starts i st := fun i =>
    (count_adds hY.1 (start_startOrDefect i)).trans (by simp only [starts, count, hWe])
  obtain ⟨hlen, hjs, hdR, hge⟩ := returnInputs_spec Y failed base round c "" hYc hnd hYin
  let R := returnInputs Y failed base round c ""
  let endE : Effect := { (default : Effect) with kind := EffectEndStep, step := { worked with result := ResultFailed } }
  have hout : out = if (!(T.wait == WaitAttestation)) = true then (Workflow.emit R endE).2 else R := by
    show returnWork st ti 0 c reason round ended worked = _
    unfold returnWork
    simp only [Id.run_bind, hdef, hRA, Bool.false_eq_true, ↓reduceIte]
    rfl
  have hoT : out.s.tasks = R.s.tasks := by rw [hout]; split <;> rfl
  have hoD : defects out = defects R := by
    rw [hout]
    split
    · simp only [defects, count_emit, (end_not_start "" R _).2]; rfl
    · rfl
  have hoS : ∀ i, starts i R ≤ starts i out := fun i => by
    rw [hout]
    split
    · simp only [starts, count_emit, (end_not_start i R _).1]; omega
    · exact Nat.le_refl _
  have hTng : ¬ Goes failed (Y.s.tasks.getD ti default) := fun hg => hTnot (by rw [hYti] at hg; exact hg.1)
  refine ⟨by rw [hoD, hdR, hYd], by rw [hoT, hlen, hYlen], by rw [hoT, (hjs ti (by rw [hYlen]; exact hti)).2 hTng, hYti],
    fun j hj hne' => ?_⟩
  have hjY := hjs j (by rw [hYlen]; exact hj)
  rw [hYj j hne'] at hjY
  refine ⟨fun hg => ?_, fun hg => by rw [hoT]; exact hjY.2 hg⟩
  obtain ⟨hret, hst, hent⟩ := hjY.1 hg
  refine ⟨by rw [hoT]; exact hret, by rw [hoT]; exact hent, ?_⟩
  rw [hYs] at hst
  exact Nat.lt_of_lt_of_le hst (hoS _)

theorem record_defect_named (st : Stepping) (T : Task) (s : State) :
    named { (default : Effect) with id := st.s.lastEffect + 1, kind := EffectRecordDefect, defect := defectFor s T } =
      some T.id := by
  simp (config := { decide := true }) [named, defectFor, EffectRecordDefect, EffectOweTask, EffectOweEntry,
    EffectAwaitAgent, EffectAwaitChildren, EffectNotice, EffectEndStep, EffectReportStep, EffectRateRetro,
    EffectTakeMerge, EffectTell, EffectLateReview, EffectReadInputs, EffectJoin]

theorem record_defect_counts (st : Stepping) (s : State) (T : Task) (i : String) :
    isDefect { (default : Effect) with id := st.s.lastEffect + 1, kind := EffectRecordDefect, defect := defectFor s T }
      = true ∧
    isStart i { (default : Effect) with id := st.s.lastEffect + 1, kind := EffectRecordDefect, defect := defectFor s T }
      = false := by
  constructor <;> simp (config := { decide := true }) [isDefect, isStart, EffectRecordDefect, EffectOweTask,
    EffectAwaitAgent, EffectAwaitChildren]

theorem strays_end {id : String} (e : Effect) (h : e.kind = EffectEndStep) (ht : e.step.task = id) :
    strays id e = false := by
  kind_off

/-- Row 1a holds of the copy's `returnWork`. -/
theorem report_path_rule : ReportPathRule returnWork := by
  intro st ti c reason round ended worked hc ha
  refine ⟨fun hne hall => ?_, fun hnot => inputs_case st ti c reason round ended worked hc ha hnot⟩
  obtain ⟨⟨l, hl, hp⟩, -, -, hlen, hd⟩ := defect_moves (p := foreign (st.s.tasks.getD ti default).id) st ti c reason
    round ended worked hc ha hne hall (foreign_quiet _) (foreign_clean _) (fun e h _ => by kind_off)
    (fun e h _ => by kind_off)
  have hrec := record_defect_counts st st.s (st.s.tasks.getD ti default)
  have hl0 : ∀ i, i ≠ (st.s.tasks.getD ti default).id → l.countP (isStart i) = 0 := fun i hi =>
    List.countP_eq_zero.mpr fun e he hs => by
      have := hp e he
      rw [foreign_of_start hi hs] at this
      cases this
  have hd0 : l.countP isDefect = 0 := List.countP_eq_zero.mpr fun e he hs => by
    have := hp e he
    rw [foreign, hs, Bool.true_or] at this
    cases this
  refine ⟨⟨_, hl, ?_, _, List.mem_cons_self, rfl, rfl⟩, hlen, hd, fun i hi => ?_⟩
  · rw [List.countP_cons, hd0, (hrec "").1]
    rfl
  · show count (isStart i) _ = count (isStart i) st
    unfold count
    rw [hl, List.countP_append, List.countP_cons, hl0 i hi, (hrec i).2]
    rfl

/-- Row 6's frame holds of the copy's `returnWork`, in case (a). -/
theorem defect_frame : DefectFrame returnWork := by
  intro st ti c reason round ended worked hc ha T failed out hne hall hended hworked
  obtain ⟨⟨l, hl, hp⟩, hr, ho, hlen, hd⟩ := defect_moves (p := strays T.id) st ti c reason
    round ended worked hc ha hne hall (strays_quiet _) (strays_clean _)
    (fun e h he => (strays_clean _).notice e h (by rw [he]; exact hended))
    (fun e h he => strays_end e h (by rw [he]; exact hworked))
  have hrec := record_defect_counts st st.s (st.s.tasks.getD ti default)
  refine ⟨hlen, fun j hj hrun => ?_, fun j hj => ⟨(hd j hj).key_eq, hd j hj⟩, hr, ho, ⟨_, hl, fun e he n hn hne' => ?_⟩,
    fun i hi => ?_⟩
  · rcases hd j hj with h | ⟨hp', -⟩
    · exact h
    · rw [hrun] at hp'
      exact absurd hp' (by decide)
  · rcases List.mem_cons.mp he with rfl | he
    · rw [record_defect_named] at hn
      cases hn
      exact absurd rfl hne'
    · have := hp e he
      unfold strays at this
      rw [hn] at this
      simp only [Bool.and_eq_false_iff, bne_eq_false_iff_eq] at this
      rcases this with (h | h) | h
      · exact absurd h hne'
      · exact Or.inl h
      · exact Or.inr h
  · have hl0 : l.countP (isStart i) = 0 := List.countP_eq_zero.mpr fun e he hs => by
      have := hp e he
      rw [strays_of_start hi hs] at this
      cases this
    show count (isStart i) _ = count (isStart i) st
    unfold count
    rw [hl, List.countP_append, List.countP_cons, hl0, (hrec i).2]
    rfl

/-! ## The strict frame fails: the merge's gate at a defect's move on -/

section Gate

open Workflow.Rows.Fixtures

def mergeStep : LineStep := lineStep Merging Merger false false ""

/-- Input `a`, on main: done, merged on its own. -/
def aMerged : Task :=
  { (task "a" [implementer, mergeStep] 2) with state := TaskDone, passedHead := "a1", joinedHead := "a1" }

def headX : Input := { key := "head:x", head := "x1" }

/-- Task `x`, passed, its own head covered, read by no task: a pass of `finishAttested` makes it done. -/
def xFinishable : Task :=
  { (task "x" [implementer] 1) with
    state := TaskPassed, passedHead := "x1", joinedHead := "x1", joinedInputs := [headX] }

/-- Integration task `f`: it tests `a`, then merges. -/
def fGate : Task := { (task "f" [tester, mergeStep] 1) with needs := ["a"], joinAttempt := 1 }

/-- `f`'s tester failed `a` in its run's entry and `f`'s join attempt. -/
def failA : Attestation :=
  { task := "a", attester := "f", position := 1, entry := 1, attempt := 1, sourceHead := "a1", readHead := "f1",
    verdict := VerdictFail, report := "" }

def gateState : State :=
  { (issue [aMerged, xFinishable, fGate] [run "a" 1 Implementer 1, run "f" 1 Tester 1]) with
    attests := true, evidence := [failA] }

def gateStepping : Stepping := { s := gateState, effects := [], «at» := 200 }

def fEnded : Notice := { (default : Notice) with kind := NoticePhaseFinished, task := "f" }

def fWorked : StepRecord := { (default : StepRecord) with task := "f", place := 1, role := Tester, entry := 1 }

/-- The copy does not meet the strict frame. In case (a) the failed step of `f` is its last step place and its line
merges, so `moveOn` runs the merge's gate (`passAttested`), which runs `mergeAttested` and so `finishAttested`. A pass
of `finishAttested` (`finishPass`) writes three things of other tasks: (1) it makes a passed task done, (2) it tells
each task waiting on a passed input that the input passed (`tellInputHead`, an effect `tell`), and (3) it asks the
read of the attestations of a passed task (`queueAttestationRead`, an effect `read_attestations`). Here write (1)
makes `x` done; `gate_writes_reachable` shows writes (2) and (3) through `step`. None changes a running task. -/
theorem strict_frame_fails : ¬ StrictFrame returnWork := by
  intro h
  have hc : Contract gateState := by unfold Contract ImplementsAtSteps; decide
  have hx := (h gateStepping 2 default "" false fEnded fWorked hc (by decide) (by decide) (by decide) rfl rfl).1 1
    (by decide)
  exact absurd hx (by decide)

/-- Task `x`, passed, its read of attestations due. -/
def xWaits : Task := { (task "x" [implementer] 1) with state := TaskPassed, passedHead := "x1" }

def joinedA : Input := { key := "a", head := "a1" }

def joinedX : Input := { key := "x", head := "x1" }

/-- Integration task `f`: it tests `a` and `x`, then merges; its pull request's head is `f1`. -/
def fTestsBoth : Task :=
  { (task "f" [tester, mergeStep] 1) with
    needs := ["a", "x"], pullState := PullRequestOpen, pullHead := "f1", joinedHead := "f1",
    joinedInputs := [joinedA, joinedX], joinAttempt := 1 }

/-- Task `d`, which needs `f`, runs its implementer. -/
def dNeedsF : Task := { (task "d" [implementer] 1) with needs := ["f"] }

def gateIssue : State :=
  { (issue [aMerged, xWaits, fTestsBoth, dNeedsF]
      [run "a" 1 Implementer 1, run "x" 1 Implementer 1, run "f" 1 Tester 1, run "d" 1 Implementer 1]) with
    attests := true }

/-- `f`'s tester fails `a` (and so passes `x`). -/
def failsA : Report :=
  { reportOf "f-fail" Tester "f" 1 VerdictFail "a breaks" with commit := "f1", failedTasks := ["a"], body := "{}" }

/-- Reachable: the tester of `f` fails `a`, which is on main. The step's effects, in order: the defect; the tell to
`d` and the read of `x`'s attestations, which `f`'s move on writes at the merge's gate; `f`'s end of run; and the
settle's rejoin of `f`. `d` still runs at its place. -/
theorem gate_writes_reachable :
    let out := step gateIssue (NewReport 200 failsA)
    out.2.map (·.kind) = [EffectRecordDefect, EffectTell, EffectReadInputs, EffectEndStep, EffectJoin] ∧
      out.2.any (fun e => e.kind == EffectTell && e.tell.task == "d") ∧
      out.2.any (fun e => e.kind == EffectReadInputs && e.inputs.task == "x") ∧
      out.1.tasks.getD 3 default = dNeedsF := by
  decide

end Gate

/-- info: 'Workflow.Rows.ReportPath.report_path_rule' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms report_path_rule
/-- info: 'Workflow.Rows.ReportPath.defect_frame' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms defect_frame
/-- info: 'Workflow.Rows.ReportPath.strict_frame_fails' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms strict_frame_fails
/--
info: 'Workflow.Rows.ReportPath.gate_writes_reachable' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms gate_writes_reachable

end Workflow.Rows.ReportPath

import Cores.Workflow.ProofsSettle
import Cores.Workflow.AgentWaitRules

/-!
# The run end of a `Settle`, and a `SettleStart`, read from doc.go

doc.go's "A Settle at time t" (lines 671-695) settles in four passes; "A SettleStart at time t" (701-704) runs the
second alone. This module states the second pass (`RunsEnded`) from the rule, proves the copy's `endOverRuns` meets
it, and states the `SettleStart` with it. The planted fault [Faults/RunEndOwnEnds.lean](Faults/RunEndOwnEnds.lean)
puts back the reading that took the pass's own stopped `end_step`s for a move's.
-/

namespace Workflow

namespace SettleRules

set_option linter.unusedSimpArgs false

/-! ## The run end -/

/-- doc.go: a task stands in a step at `place` where it is running, or held for a cause other than its children, its
Wait is "", and `place` is its At and a place of its line. -/
def StandsAt (t : Task) (place : Int64) : Prop :=
  (t.state = TaskRunning ∨ t.state = TaskHeld) ∧ t.wait = "" ∧ t.«at» = place ∧ (stepAt t place).2 = true

instance (t : Task) (place : Int64) : Decidable (StandsAt t place) := by unfold StandsAt; infer_instance

/-- The run of the place a `SettleStart` names: over whatever its Generation and whether or not its retro is open. -/
def Restarts (starting : Option StartPlace) (r : OpenRun) : Prop :=
  match starting with
  | some p => r.task = p.task ∧ r.place = p.place
  | none => False

instance (starting : Option StartPlace) (r : OpenRun) : Decidable (Restarts starting r) := by
  cases starting <;> unfold Restarts <;> infer_instance

/-- The task `t` stands at its merge and runs the first of its stale steps, at `p`, again in place there (S3; Go
`settle.go`'s `runOver` at CoreDeletions-2's fa84a527, `rerunsAt`; INFRA-3570 spec R13). -/
def RerunsAt (t : Task) (p : Int64) : Prop :=
  StandsAt t t.«at» ∧ (stepAt t t.«at»).1.phase = Merging ∧ t.reruns.head? = some p

instance (t : Task) (p : Int64) : Decidable (RerunsAt t p) := by unfold RerunsAt; infer_instance

/-- doc.go: of a run of the issue's Generation, its task is no task of the state, stands in no step at its Place, or
stands there while Lingers, unless that step is the task's merge and MergeCannotLand is false. Restated for S3 (old
form: `¬ StandsAt t r.place ∨ s.lingers = true ∧ ¬ ((stepAt t r.place).1.phase = Merging ∧ s.mergeCannotLand =
false)`): the run of the first stale step of a task that stands at its merge is not left, since the task runs that
step again in place there (`RerunsAt`; Go `settle.go`'s `runOver` at CoreDeletions-2's fa84a527), and the lingering
clause reads the step the task stands at, which is the run's own where it stands at the run's place. -/
def LeftItsStep (s : State) (r : OpenRun) : Prop :=
  match taskWithId s r.task with
  | none => True
  | some t => ¬ (StandsAt t r.place ∨ RerunsAt t r.place) ∨
      s.lingers = true ∧ ¬ ((stepAt t t.«at»).1.phase = Merging ∧ s.mergeCannotLand = false)

instance (s : State) (r : OpenRun) : Decidable (LeftItsStep s r) := by
  unfold LeftItsStep; split <;> infer_instance

/-- doc.go: the open run `r` is over, `starting` the place a `SettleStart` names, `none` for a `Settle`. -/
def RunOver (s : State) (starting : Option StartPlace) (r : OpenRun) : Prop :=
  Restarts starting r ∨ r.retroOpen = false ∧ (r.generation ≠ s.generation ∨ LeftItsStep s r)

instance (s : State) (starting : Option StartPlace) (r : OpenRun) : Decidable (RunOver s starting r) := by
  unfold RunOver; infer_instance

/-- doc.go: a move of the same step already ended `r`, writing an `end_step` of its Task and Place among the effects
`before` the run end. A move ends only a run of the issue's Generation. -/
def MoveEnded (s : State) (before : List Effect) (r : OpenRun) : Prop :=
  r.generation = s.generation ∧
    ∃ e ∈ before, e.kind = EffectEndStep ∧ e.step.task = r.task ∧ e.step.place = r.place

instance (s : State) (before : List Effect) (r : OpenRun) : Decidable (MoveEnded s before r) := by
  unfold MoveEnded; infer_instance

/-- doc.go: a task `Owed` still holds for the run `r`: of its Task, Role and Entry, where Entry is above 0. -/
def OwedFor (r : OpenRun) (o : Owed) : Bool :=
  decide (r.entry > 0) && o.task == r.task && o.role == r.role && o.entry == r.entry

/-- doc.go: the `end_step` that names the run `r`: its Task, Place, Role, Claim, Entry and Generation, Result
stopped. -/
def endOf (r : OpenRun) : Effect :=
  { (default : Effect) with
    kind := EffectEndStep
    step := { (default : StepRecord) with
      task := r.task, place := r.place, role := r.role, claim := r.claim, entry := r.entry, result := ResultStopped,
      generation := r.generation } }

/-- The end of the run `r` after what the pass wrote (its effects, what `Owed` still holds, the last effect id): each
task still owed for `r` mooted as run end, then `r`'s `end_step`. -/
def endRun (issue : String) (acc : List Effect × List Owed × Core.EffectID) (r : OpenRun) :
    List Effect × List Owed × Core.EffectID :=
  let owedFor := acc.2.1.filter (OwedFor r)
  let last := lastAfter acc.2.2 owedFor
  (acc.1 ++ emitted (mootOf issue Core.RunEnd) acc.2.2 owedFor ++ [{ endOf r with id := last + 1 }],
   acc.2.1.filter (fun o => !OwedFor r o), last + 1)

/-- doc.go: the run a `SettleStart` runs again at its own entry (the engine's `startAgainAt`, a relaunch on another
role profile; LEGION accepted the rule at 2026-12-17T02:45Z): of `starting`'s task, place, role and entry, that entry
not 0. Its owed task is the new run's, so the run end does not withdraw it. -/
def RestartsEntry (starting : Option StartPlace) (r : OpenRun) : Prop :=
  match starting with
  | some p => p.entry ≠ 0 ∧ r.task = p.task ∧ r.place = p.place ∧ r.role = p.role ∧ r.entry = p.entry
  | none => False

instance (starting : Option StartPlace) (r : OpenRun) : Decidable (RestartsEntry starting r) := by
  cases starting <;> unfold RestartsEntry <;> infer_instance

/-- The end of the run `r` that a start runs again at its own entry: its `end_step` alone, every owed task kept. -/
def restartRun (acc : List Effect × List Owed × Core.EffectID) (r : OpenRun) :
    List Effect × List Owed × Core.EffectID :=
  (acc.1 ++ [{ endOf r with id := acc.2.2 + 1 }], acc.2.1, acc.2.2 + 1)

/-- One run of the run end: `r` ends where it is over and no move of the step ended it, keeping its owed task where
the start runs its entry again. -/
def stepRun (s : State) (before : List Effect) (starting : Option StartPlace)
    (acc : List Effect × List Owed × Core.EffectID) (r : OpenRun) : List Effect × List Owed × Core.EffectID :=
  if RunOver s starting r ∧ ¬ MoveEnded s before r then
    if RestartsEntry starting r then restartRun acc r else endRun s.issue acc r
  else acc

/-- The run end over `s`'s open runs, in `OpenRuns`' order, after the effects `before`. -/
def runEnds (s : State) (before : List Effect) (starting : Option StartPlace) :
    List Effect × List Owed × Core.EffectID :=
  s.openRuns.foldl (stepRun s before starting) ([], s.owed, s.lastEffect)

/-- doc.go's run end from the stepping `A`: the runs `runEnds` ends end, and every run that is over leaves
`OpenRuns`. -/
def RunsEnded (starting : Option StartPlace) (A B : Stepping) : Prop :=
  B = { s := { A.s with
          openRuns := A.s.openRuns.filter (fun r => !decide (RunOver A.s starting r)),
          owed := (runEnds A.s A.effects starting).2.1,
          lastEffect := (runEnds A.s A.effects starting).2.2 },
        effects := A.effects ++ (runEnds A.s A.effects starting).1,
        «at» := A.«at» }

/-! ### The copy's run end meets the rule -/

theorem stepStanding_iff (t : Task) (place : Int64) :
    ((stepStanding t).2 = true ∧ (stepStanding t).1 = place) ↔ StandsAt t place := by
  unfold stepStanding StandsAt
  by_cases h1 : (t.state != TaskRunning && t.state != TaskHeld || t.wait != "") = true
  · simp only [h1, ↓reduceIte]
    simp only [Bool.or_eq_true, Bool.and_eq_true, bne_iff_ne, ne_eq] at h1
    constructor
    · rintro ⟨h, -⟩; exact absurd h (by decide)
    · rintro ⟨hs, hw, -, -⟩
      rcases h1 with ⟨ha, hb⟩ | h
      · rcases hs with hs | hs
        · exact absurd hs ha
        · exact absurd hs hb
      · exact absurd hw h
  · simp only [h1, Bool.false_eq_true, ↓reduceIte]
    simp only [Bool.or_eq_true, Bool.and_eq_true, bne_iff_ne, ne_eq, not_or, not_and, Decidable.not_not] at h1
    by_cases h2 : (stepAt t t.«at»).2 = true
    · simp only [h2, Bool.not_true, Bool.false_eq_true, ↓reduceIte, true_and]
      constructor
      · rintro rfl
        refine ⟨?_, h1.2, rfl, h2⟩
        by_cases hr : t.state = TaskRunning
        · exact Or.inl hr
        · exact Or.inr (h1.1 hr)
      · rintro ⟨-, -, h, -⟩; exact h
    · simp only [h2, Bool.not_false, ↓reduceIte, Bool.false_eq_true, false_and, false_iff]
      rintro ⟨-, -, rfl, h⟩
      exact h2 h

theorem runOver_true_iff (s : State) (r : OpenRun) (starting : Option StartPlace) :
    runOver s r starting = true ↔ RunOver s starting r := by
  have hR : starting.any (fun p => r.task == p.task && r.place == p.place) = true ↔ Restarts starting r := by
    cases starting <;> simp [Restarts]
  unfold runOver RunOver LeftItsStep
  rw [taskWithId_eq]
  by_cases h0 : starting.any (fun p => r.task == p.task && r.place == p.place) = true
  · simp only [h0, ↓reduceIte, true_iff]
    exact Or.inl (hR.mp h0)
  · have h0' : ¬ Restarts starting r := fun h => h0 (hR.mpr h)
    simp only [h0, Bool.false_eq_true, ↓reduceIte, h0', false_or]
    cases hro : r.retroOpen
    · simp only [Bool.false_eq_true, ↓reduceIte, true_and]
      by_cases hg : r.generation = s.generation
      · simp only [hg, bne_self_eq_false, Bool.false_eq_true, ↓reduceIte, ne_eq, not_true_eq_false, false_or]
        cases hok : (taskIndex s.tasks r.task).2
        · simp
        · simp only [Bool.not_true, Bool.false_eq_true, ↓reduceIte]
          generalize s.tasks.getD (taskIndex s.tasks r.task).1 default = T
          rcases hst : stepStanding T with ⟨place, stands⟩
          have hS : ∀ q, StandsAt T q ↔ stands = true ∧ place = q := fun q => by
            rw [← stepStanding_iff, hst]
          simp only [RerunsAt, hS]
          cases stands
          · simp
          · have hat : T.«at» = place := ((hS place).mpr ⟨rfl, rfl⟩).2.2.1
            subst hat
            by_cases hp : T.«at» = r.place
            · simp [hp, Bool.and_eq_true, Bool.or_eq_true, bne_iff_ne]
              intro _
              by_cases hA : (stepAt T r.place).1.phase = Merging <;> simp [hA]
            · by_cases hm : (stepAt T T.«at»).1.phase = Merging <;>
                by_cases hh : T.reruns.head? = some r.place <;>
                simp [hp, hm, hh, Bool.and_eq_true, Bool.or_eq_true, bne_iff_ne]
      · simp only [bne_iff_ne, ne_eq, hg, not_false_eq_true, ↓reduceIte, true_or]
    · simp

theorem runOver_iff (s : State) (r : OpenRun) (starting : Option StartPlace) :
    runOver s r starting = decide (RunOver s starting r) := by
  by_cases h : RunOver s starting r
  · rw [decide_eq_true h]; exact (runOver_true_iff s r starting).mpr h
  · rw [decide_eq_false h]; exact Bool.eq_false_iff.mpr fun h' => h ((runOver_true_iff s r starting).mp h')

/-- A settle with no start keeps the run of the first stale step of a task that stands at its merge (S3; INFRA-3570 spec
R13: that step runs again in place there; Go `settle.go`'s `runOver` at CoreDeletions-2's fa84a527, `rerunsAt`): a run
of the state's generation and no retro run, the tree not lingering, whose task runs that step again in place
(`RerunsAt`) is not over. Since S3's Go c2101c3a the loader no longer marks the run of an ordinary stale step
`retroOpen` (`corerun/workflowcore/settle_inputs.go:52-58`, `rerunOpen` deleted), so this clause alone keeps that run,
and a lingering tree whose merge cannot land ends it (`LeftItsStep`; Go `TestSettleEndsOrdinaryRerunWhenMergeCannotLand`;
`Faults/RerunRunMarked.lean`). The copy's `runOver` is unchanged, and no statement here reads the loader's marking. -/
def RerunRunKept (over : State → OpenRun → Option StartPlace → Bool) : Prop :=
  ∀ (s : State) (r : OpenRun) (t : Task), r.retroOpen = false → r.generation = s.generation → s.lingers = false →
    taskWithId s r.task = some t → RerunsAt t r.place → over s r none = false

/-- The copy's run end keeps the run of the stale step that runs again at the merge. -/
theorem rerun_run_kept : RerunRunKept runOver := by
  intro s r t hro hg hl ht hr
  rw [runOver_iff]
  simp only [decide_eq_false_iff_not]
  unfold RunOver LeftItsStep
  rw [ht]
  simp [Restarts, hro, hg, hl, hr]

theorem forIn_yield_mem {α β : Type} (l : List α) (init : β) (f : α → β → Id (ForInStep β))
    (P : List α → β → Prop) (h0 : P [] init)
    (hs : ∀ done a b, a ∈ l → P done b → ∃ b', f a b = ForInStep.yield b' ∧ P (done ++ [a]) b') :
    P l (forIn l init f) := by
  suffices ∀ (rest done : List α) (b : β), done ++ rest = l → P done b → P (done ++ rest) (forIn rest b f) by
    simpa using this l [] init (by simp) h0
  intro rest
  induction rest with
  | nil => intro done b _ h; simp only [List.append_nil]; exact h
  | cons a rest ih =>
    intro done b hl h
    obtain ⟨b', hf, hP⟩ := hs done a b (by rw [← hl]; simp) h
    rw [List.forIn_cons, hf]
    have := ih (done ++ [a]) b' (by rw [← hl]; simp) hP
    rw [List.append_assoc, List.singleton_append] at this
    exact this

theorem endedInStep_eq {A x : Stepping} {E : List Effect} (hx : x.s.generation = A.s.generation)
    (he : x.effects = A.effects ++ E) (r : OpenRun) :
    endedInStep x r A.effects.length = decide (MoveEnded A.s A.effects r) := by
  unfold endedInStep MoveEnded
  rw [he, hx, List.take_left' rfl]
  by_cases h : r.generation = A.s.generation ∧
      ∃ e ∈ A.effects, e.kind = EffectEndStep ∧ e.step.task = r.task ∧ e.step.place = r.place
  · rw [decide_eq_true h]
    obtain ⟨hg, e, hm, h1, h3, h4⟩ := h
    simp only [hg, beq_self_eq_true, Bool.true_and, List.any_eq_true, Bool.and_eq_true, beq_iff_eq]
    exact ⟨e, hm, ⟨h1, h3⟩, h4⟩
  · rw [decide_eq_false h]
    simp only [Bool.and_eq_false_iff, beq_eq_false_iff_ne, ne_eq, List.any_eq_false, Bool.and_eq_true,
      beq_iff_eq, not_and]
    by_cases hg : r.generation = A.s.generation
    · right
      intro e hm h1 h2
      exact h ⟨hg, e, hm, h1.1, h1.2, h2⟩
    · exact Or.inl hg

theorem owedFor_pos {r : OpenRun} (h : r.entry > 0) :
    OwedFor r = fun o => o.task == r.task && o.role == r.role && o.entry == r.entry := by
  funext o
  simp [OwedFor, h, Bool.and_assoc]

theorem owedFor_nonpos {r : OpenRun} (h : ¬ r.entry > 0) (l : List Owed) :
    l.filter (OwedFor r) = [] ∧ l.filter (fun o => !OwedFor r o) = l := by
  simp [OwedFor, h]

theorem restartsEntry_iff (starting : Option StartPlace) (r : OpenRun) :
    restartsEntry starting r = true ↔ RestartsEntry starting r := by
  cases starting with
  | none => simp [restartsEntry, RestartsEntry]
  | some p =>
    simp only [restartsEntry, RestartsEntry, Option.any_some, Bool.and_eq_true, bne_iff_ne, ne_eq, beq_iff_eq,
      and_assoc]

/-- The run end's loop, after the runs `done`: the stepping the rule gives, and the runs kept open. -/
def LoopAt (A : Stepping) (starting : Option StartPlace) (done : List OpenRun) (b : Stepping × List OpenRun) : Prop :=
  b.1 = { s := { A.s with
            owed := (done.foldl (stepRun A.s A.effects starting) ([], A.s.owed, A.s.lastEffect)).2.1,
            lastEffect := (done.foldl (stepRun A.s A.effects starting) ([], A.s.owed, A.s.lastEffect)).2.2 },
          effects := A.effects ++ (done.foldl (stepRun A.s A.effects starting) ([], A.s.owed, A.s.lastEffect)).1,
          «at» := A.«at» } ∧
    b.2 = done.filter (fun r => !decide (RunOver A.s starting r))

theorem runsEnded_endOverRuns (A : Stepping) (starting : Option StartPlace) :
    RunsEnded starting A (endOverRuns A starting) := by
  unfold endOverRuns
  simp only [Id.run_bind]
  generalize hres : (forIn A.s.openRuns (A, ([] : List OpenRun)) _ : Id (Stepping × List OpenRun)) = res
  have hL : LoopAt A starting A.s.openRuns res := by
    rw [← hres]
    refine forIn_yield_mem _ _ _ (LoopAt A starting) ⟨by simp only [List.foldl_nil, List.append_nil], rfl⟩ ?_
    rintro done a ⟨x, kept⟩ _ ⟨hx, hk⟩
    dsimp only at hx hk ⊢
    have hro : runOver x.s a starting = decide (RunOver A.s starting a) := by
      rw [hx, ← runOver_iff]; rfl
    have hen : endedInStep x a A.effects.length = decide (MoveEnded A.s A.effects a) :=
      endedInStep_eq (by rw [hx]) (by rw [hx]) a
    simp only [LoopAt, List.foldl_append, List.foldl_cons, List.foldl_nil, List.filter_append, List.filter_cons,
      List.filter_nil]
    by_cases hov : RunOver A.s starting a
    · have hov' : (!runOver x.s a starting) = false := by rw [hro, decide_eq_true hov]; rfl
      simp only [hov', Bool.false_eq_true, ↓reduceIte, decide_eq_true hov, Bool.not_true, List.append_nil]
      by_cases hme : MoveEnded A.s A.effects a
      · simp only [hen, decide_eq_true hme, ↓reduceIte]
        refine ⟨_, rfl, ?_⟩
        simp only [stepRun, hov, hme, not_true_eq_false, and_false, ↓reduceIte]
        exact ⟨hx, hk⟩
      · simp only [hen, decide_eq_false hme, Bool.false_eq_true, ↓reduceIte]
        simp only [stepRun, hov, hme, not_false_eq_true, and_self, ↓reduceIte]
        by_cases hrs : RestartsEntry starting a
        · have hr' : restartsEntry starting a = true := (restartsEntry_iff starting a).mpr hrs
          simp only [hrs, ↓reduceIte, hr', Bool.not_true, Bool.and_false, Bool.false_eq_true]
          refine ⟨_, rfl, ?_, hk⟩
          simp only [hx, emit_eq, restartRun, endOf, List.append_assoc]
        · have hr' : restartsEntry starting a = false :=
            Bool.eq_false_iff.mpr fun h => hrs ((restartsEntry_iff starting a).mp h)
          simp only [hrs, ↓reduceIte, hr', Bool.not_false, Bool.and_true]
          by_cases hp : a.entry > 0
          · simp only [hp, ↓reduceIte]
            refine ⟨_, rfl, ?_, hk⟩
            simp only [hx, mootOwed_eq, emit_eq, endRun, owedFor_pos hp, endOf, List.append_assoc]
          · simp only [hp, ↓reduceIte]
            refine ⟨_, rfl, ?_, hk⟩
            simp only [hx, emit_eq, endRun, (owedFor_nonpos hp _).1, (owedFor_nonpos hp _).2, endOf, emitted,
              lastAfter, List.append_assoc, List.nil_append, List.append_nil]
    · have hov' : (!runOver x.s a starting) = true := by rw [hro, decide_eq_false hov]; rfl
      simp only [hov', ↓reduceIte, decide_eq_false hov, Bool.not_false]
      refine ⟨_, rfl, ?_⟩
      simp only [stepRun, hov, false_and, ↓reduceIte]
      exact ⟨hx, by rw [hk]⟩
  obtain ⟨h1, h2⟩ := hL
  obtain ⟨x, kept⟩ := res
  dsimp only [Id.run] at h1 h2 ⊢
  subst h1 h2
  unfold RunsEnded runEnds
  by_cases hlen : (A.s.openRuns.filter (fun r => !decide (RunOver A.s starting r))).length = A.s.openRuns.length
  · have hall : A.s.openRuns.filter (fun r => !decide (RunOver A.s starting r)) = A.s.openRuns :=
      List.filter_eq_self.mpr (List.length_filter_eq_length_iff.mp hlen)
    simp only [hlen, bne_self_eq_false, Bool.false_eq_true, ↓reduceIte, hall]
    rfl
  · simp only [bne_iff_ne, ne_eq, hlen, not_false_eq_true, ↓reduceIte]
    rfl

theorem endRun_kinds (issue : String) (acc : List Effect × List Owed × Core.EffectID) (r : OpenRun)
    (h : ∀ e ∈ acc.1, e.kind = EffectMoot ∧ e.moot.by_ = Core.RunEnd ∨
      e.kind = EffectEndStep ∧ e.step.result = ResultStopped) :
    ∀ e ∈ (endRun issue acc r).1, e.kind = EffectMoot ∧ e.moot.by_ = Core.RunEnd ∨
      e.kind = EffectEndStep ∧ e.step.result = ResultStopped := by
  intro e he
  simp only [endRun, List.mem_append, List.mem_singleton] at he
  rcases he with (he | he) | rfl
  · exact h e he
  · exact Or.inl (mem_emitted_moot he)
  · exact Or.inr ⟨rfl, rfl⟩

/-- The run end writes only run-end moots and stopped `end_step`s. -/
theorem runEnds_kinds (s : State) (before : List Effect) (starting : Option StartPlace) :
    ∀ e ∈ (runEnds s before starting).1, e.kind = EffectMoot ∧ e.moot.by_ = Core.RunEnd ∨
      e.kind = EffectEndStep ∧ e.step.result = ResultStopped := by
  unfold runEnds
  suffices ∀ (l : List OpenRun) (acc : List Effect × List Owed × Core.EffectID),
      (∀ e ∈ acc.1, e.kind = EffectMoot ∧ e.moot.by_ = Core.RunEnd ∨
        e.kind = EffectEndStep ∧ e.step.result = ResultStopped) →
      ∀ e ∈ (l.foldl (stepRun s before starting) acc).1, e.kind = EffectMoot ∧ e.moot.by_ = Core.RunEnd ∨
        e.kind = EffectEndStep ∧ e.step.result = ResultStopped from this _ _ (by simp)
  intro l
  induction l with
  | nil => intro acc h; exact h
  | cons r l ih =>
    intro acc h
    refine ih _ ?_
    unfold stepRun
    split
    · split
      · intro e he
        simp only [restartRun, List.mem_append, List.mem_singleton] at he
        rcases he with he | rfl
        · exact h e he
        · exact Or.inr ⟨rfl, rfl⟩
      · exact endRun_kinds _ _ _ h
    · exact h

/-! ### Fixtures -/

def lineStep (phase role claim : String) (impl : Bool := false) : LineStep :=
  { (default : LineStep) with phase, role, claim, implements := impl }

/-- Task `a` stands at its testing place, 2, and `b` at its implementing place, 1. Three runs are open: the tester's
at `a`'s place 2, its retro open; an implementer's of `a` of the earlier generation 2; and `b`'s, where `b` stands.
The tester's task is owed. -/
def startState : State := { (default : State) with
  issue := "L-7", tree := "L-1", generation := 3, owner := "L-1/architect", lastEffect := 7,
  tasks := [
    { (default : Task) with
      id := "a", «at» := 2, state := TaskRunning,
      line := [lineStep Implementing Implementer "i" true, lineStep Testing Tester "t",
        lineStep Reviewing Reviewer "r"] },
    { (default : Task) with
      id := "b", «at» := 1, state := TaskRunning, line := [lineStep Implementing Implementer "j" true] }],
  owed := [{ effect := 7, claim := "t", task := "a", place := 2, role := Tester, entry := 1 }],
  openRuns := [
    { generation := 3, task := "a", place := 2, role := Tester, claim := "t", entry := 1, retroOpen := true },
    { generation := 2, task := "a", place := 1, role := Implementer, claim := "i", entry := 1, retroOpen := false },
    { generation := 3, task := "b", place := 1, role := Implementer, claim := "j", entry := 2, retroOpen := false }] }

/-- Two open runs of Generation 0 of `a`'s place 1, in a state of Generation 0. -/
def gen0State : State := { (default : State) with
  tasks := [{ (default : Task) with id := "a", «at» := 1, state := TaskRunning, line := [lineStep Testing Tester "t"] }],
  openRuns := [
    { (default : OpenRun) with task := "a", place := 1, role := Tester, claim := "t" },
    { (default : OpenRun) with task := "a", place := 1, role := Tester, claim := "u" }] }

end SettleRules

open SettleRules

/-! ## A `SettleStart` -/

/--
doc.go "A SettleStart at time t": the run end of a `Settle`'s second pass alone, where the run of `starting`'s task
at `starting`'s place is over whatever its Generation and whether or not its retro is open. It ends, in `OpenRuns`'
order, each run that is over: each task `Owed` still holds for it mooted as run end, then its `end_step`, Result
stopped; but the run the start runs again at its own entry (`RestartsEntry`: the engine's `startAgainAt`, the rule
LEGION accepted at 2026-12-17T02:45Z) gets its `end_step` alone, its owed task kept (`restartRun`). Every run that is
over leaves `OpenRuns`.
-/
theorem settle_start_runs_end (s : State) (t : Core.Time) (starting : StartPlace) :
    ∃ B, RunsEnded (some starting) { s, effects := [], «at» := t } B ∧ settleStart s t starting = (B.s, B.effects) :=
  ⟨_, runsEnded_endOverRuns _ _, rfl⟩

/-- doc.go: a `SettleStart` runs no other pass of a `Settle`: no attestation settle, no release and no join. Of the
state only `OpenRuns`, `Owed` and the last effect id change, and it writes only run-end moots and stopped
`end_step`s. -/
theorem settle_start_no_other_pass (s : State) (t : Core.Time) (starting : StartPlace) :
    (∃ runs owed last, (settleStart s t starting).1 = { s with openRuns := runs, owed := owed, lastEffect := last }) ∧
    ∀ e ∈ (settleStart s t starting).2, e.kind = EffectMoot ∧ e.moot.by_ = Core.RunEnd ∨
      e.kind = EffectEndStep ∧ e.step.result = ResultStopped := by
  obtain ⟨B, hB, hS⟩ := settle_start_runs_end s t starting
  rw [hS]
  unfold RunsEnded at hB
  subst hB
  exact ⟨⟨_, _, _, rfl⟩, by simpa using runEnds_kinds s [] (some starting)⟩

/-- `settle_start_runs_end` over a step function `f`: doc.go "A SettleStart at time t", at every state and every event
of kind `SettleStart`, whatever its other fields, `f`'s answer to it is the run end alone at the event's time and start
(`RunsEnded` from the input, nothing emitted before it), so a run that is not over keeps its run, its owed tasks and its
`end_step`, and the run the start runs again at its own entry keeps its owed task (`RestartsEntry`, the rule LEGION
accepted at 2026-12-17T02:45Z). -/
def SettleStartRunsEnd (f : State → Event → State × List Effect) : Prop :=
  ∀ (s : State) (e : Event), e.kind = EventSettleStart →
    ∃ B, RunsEnded (some e.starting) { s, effects := [], «at» := e.«at» } B ∧ f s e = (B.s, B.effects)

/-- `SettleStartRunsEnd` read at `NewSettleStart t task place`, a start of no entry run again. -/
theorem SettleStartRunsEnd.at_newSettleStart {f : State → Event → State × List Effect} (h : SettleStartRunsEnd f)
    (s : State) (t : Core.Time) (task : String) (place : Int64) :
    ∃ B, RunsEnded (some { task, place }) { s, effects := [], «at» := t } B ∧
      f s (NewSettleStart t task place) = (B.s, B.effects) :=
  h s (NewSettleStart t task place) rfl

theorem step_settleStart_at (s : State) (t : Core.Time) (task : String) (place : Int64) :
    step s (NewSettleStart t task place) = settleStart s t { task, place } := by
  simp [step, NewSettleStart, EventSettleStart, EventReport, EventDelivered, EventPullRequest, EventAgentAvailable,
    EventAwaitAgent, EventSettle]

/-- The copy's `step` answers every event of kind `SettleStart` with `settleStart` at the event's time and start,
reading no other field. -/
theorem step_settleStart_kind {s : State} {e : Event} (he : e.kind = EventSettleStart) :
    step s e = settleStart s e.«at» e.starting := by
  simp [step, he, EventSettleStart, EventReport, EventDelivered, EventPullRequest, EventAgentAvailable,
    EventAwaitAgent, EventSettle]

/-- The copy's `step` meets `SettleStartRunsEnd`. -/
theorem settle_start_runs_end_step : SettleStartRunsEnd step := fun s e he => by
  obtain ⟨B, hB, hS⟩ := settle_start_runs_end s e.«at» e.starting
  exact ⟨B, hB, (step_settleStart_kind he).trans hS⟩

/-- The `SettleStart` of `a`'s place 2 in `startState`: the tester's run, its retro open, is over as the place
starting again; the implementer's of Generation 2 is over; `b`'s stands. The tester's owed task is mooted as run end
before its `end_step`, which names Generation 3; `b`'s run stays open. -/
theorem settle_start_coverage :
    (startState.openRuns.getD 0 default).retroOpen = true ∧
    RunOver startState (some { task := "a", place := 2 }) (startState.openRuns.getD 0 default) ∧
    let out := step startState (NewSettleStart 300 "a" 2)
    out.2.map (·.kind) = [EffectMoot, EffectEndStep, EffectEndStep] ∧
    (out.2.getD 0 default).moot.by_ = Core.RunEnd ∧ (out.2.getD 0 default).moot.episode = 7 ∧
    (out.2.getD 1 default).step.generation = 3 ∧ (out.2.getD 1 default).step.claim = "t" ∧
    (out.2.getD 2 default).step.generation = 2 ∧
    out.1.openRuns = [startState.openRuns.getD 2 default] ∧ out.1.owed = [] ∧ out.1.tasks = startState.tasks := by
  decide +kernel

/-- The `SettleStart` of `a`'s place 1 in `gen0State`, whose two open runs of that place are of Generation 0: both
end, each with its own `end_step`, and both leave `OpenRuns`. -/
theorem settle_start_gen0_coverage :
    let out := step gen0State (NewSettleStart 300 "a" 1)
    out.2.map (·.kind) = [EffectEndStep, EffectEndStep] ∧ (out.2.getD 0 default).step.claim = "t" ∧
    (out.2.getD 1 default).step.claim = "u" ∧ out.1.openRuns = [] := by
  decide +kernel

/-- info: 'Workflow.settle_start_runs_end' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms settle_start_runs_end
/-- info: 'Workflow.settle_start_no_other_pass' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms settle_start_no_other_pass
/-- info: 'Workflow.settle_start_coverage' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms settle_start_coverage
/-- info: 'Workflow.settle_start_gen0_coverage' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms settle_start_gen0_coverage
/-- info: 'Workflow.SettleRules.runsEnded_endOverRuns' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms runsEnded_endOverRuns
/-- info: 'Workflow.SettleRules.runOver_iff' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms runOver_iff
/-- info: 'Workflow.SettleRules.rerun_run_kept' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms rerun_run_kept
/-- info: 'Workflow.step_settleStart_at' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms step_settleStart_at
/-- info: 'Workflow.step_settleStart_kind' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms step_settleStart_kind
/-- info: 'Workflow.SettleStartRunsEnd.at_newSettleStart' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms SettleStartRunsEnd.at_newSettleStart
/-- info: 'Workflow.settle_start_runs_end_step' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms settle_start_runs_end_step

end Workflow

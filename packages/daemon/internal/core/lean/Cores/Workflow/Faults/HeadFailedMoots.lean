import Cores.Workflow.C5

/-!
# HeadFailedMoots: a `head_failed` that withdraws owed work its cause does not name

C5's cause `HeadFailedAt` (`C5.lean`) lets a `head_failed` moot, as entry superseded, the work owed of the task whose
current head failed, and nothing else. Three planted steps go past it:

- `mootsOther` is the copy's step, but at a `head_failed` it also withdraws every task owed of another task. On
  `twoOwed`, task `b`'s current head fails and task `z`, a second auditor task, is owed too (effect 10); `mootsOther`
  moots both, the copy only `b`'s (episode 9). `refutes_other`: `MootOnlyAtWithdrawal` refuses the moot of `z`'s
  work, which no owe, held start, join or merge answers for and which no `head_failed` of `z` names.
- `staleMoots` is the copy's step, but at a `head_failed` the copy answers with nothing, it withdraws the named task's
  owed work all the same. On `cancelling` at `staleHead` (a head `b`'s pull request no longer has) the copy changes
  nothing; `staleMoots` moots `b`'s work. `refutes_stale`: `HeadFailedAt` asks for the task's current head.
- `phantomMerge` (the cross-family reviewer's step) withdraws owed work and emits a take-merge of it, so only
  `MergeTakeCause` could answer, which asks the event to enter that task there (`C5Frames.HeadFailedEntry`). At the
  stale head it withdraws `b`'s work (`refutes_stale_merge`: a stale head enters nothing); on `readsRunning`, at `b`'s
  current head, it withdraws the work of `x`, a task `b` reads that runs and so may not go back
  (`refutes_input_merge`: only a returnable input is entered).

`unchanged` is the control that the copy withdraws only `b`'s work at the current head and nothing at the stale one,
and keeps `x`'s work owed; `fires` shows each planted step emits the moot the copy does not.
-/

namespace Workflow.Faults.HeadFailedMoots

open C5Witness

/-- Task `z`'s owed run (effect 10), beside `b`'s in `cancelling`. -/
def zOwed : Owed := { effect := 10, claim := "z", task := "z", place := 1, role := "auditor", entry := 1 }

def twoOwed : State :=
  { cancelling with
    tasks := cancelling.tasks ++ [{ cancelling.tasks.getD 0 default with id := "z" }]
    owed := cancelling.owed ++ [zOwed], lastEffect := 10 }

def mootsOther (s : State) (e : Event) : State × List Effect :=
  if e.kind == EventHeadFailed then
    let other := s.owed.filter (·.task != e.headFailed.task)
    ({ (step s e).1 with owed := (step s e).1.owed.filter (fun o => !other.contains o) },
      (step s e).2 ++ other.map (mootOf s.issue Core.EntrySuperseded))
  else step s e

def staleMoots (s : State) (e : Event) : State × List Effect :=
  if e.kind == EventHeadFailed && (step s e).2.isEmpty then
    ({ s with owed := s.owed.filter (·.task != e.headFailed.task) },
      (s.owed.filter (·.task == e.headFailed.task)).map (mootOf s.issue Core.EntrySuperseded))
  else step s e

/-- Task `x`'s owed implementer run (effect 10). -/
def xOwed : Owed := { effect := 10, claim := "ix", task := "x", place := 1, role := Implementer, entry := 1 }

/-- Task `x`, running at its implementer step, the one step of its line. -/
def runningInput : Task :=
  { (default : Task) with
    id := "x", «at» := 1, state := TaskRunning,
    line := [{ (default : LineStep) with phase := Implementing, role := Implementer, claim := "ix", implements := true }] }

/-- `cancelling`, but task `b` reads `x`, which runs and is owed its run. -/
def readsRunning : State :=
  { cancelling with
    tasks := [{ cancelling.tasks.getD 0 default with needs := ["x"] }, runningInput]
    owed := cancelling.owed ++ [xOwed], lastEffect := 10 }

/-- The moot of `o`'s run and a take-merge of its task, place and role. -/
def phantom (s : State) (o : Owed) : List Effect :=
  [{ mootOf s.issue Core.EntrySuperseded o with id := s.lastEffect + 1 },
   { (default : Effect) with
     id := s.lastEffect + 2, kind := EffectTakeMerge,
     step := { (default : StepRecord) with task := o.task, place := o.place, role := o.role } }]

def phantomMerge (s : State) (e : Event) : State × List Effect :=
  if s = cancelling ∧ e = staleHead then ({ s with owed := [] }, phantom s (owedAt 1 "auditor" "x" "b"))
  else if s = readsRunning ∧ e = failedHead then
    ({ s with owed := s.owed.filter (· != xOwed) }, phantom s xOwed)
  else step s e

/-- The control: at `b`'s current head the copy withdraws `b`'s work alone (episode 9), keeping `z`'s and the running
input `x`'s work owed, and at a stale head it changes nothing. -/
theorem unchanged :
    ((step twoOwed failedHead).2.filter (·.kind == EffectMoot)).map (·.moot.episode) = [9] ∧
    zOwed ∈ (step twoOwed failedHead).1.owed ∧
    step cancelling staleHead = (cancelling, []) ∧
    ((step readsRunning failedHead).2.filter (·.kind == EffectMoot)).map (·.moot.episode) = [9] ∧
    xOwed ∈ (step readsRunning failedHead).1.owed := by
  decide +kernel

/-- Each planted step emits the moot the copy does not: `z`'s work at `b`'s failure, `b`'s work at a stale head, and
`x`'s work beside a take-merge of it. -/
theorem fires :
    ((mootsOther twoOwed failedHead).2.filter (·.kind == EffectMoot)).map (·.moot.episode) = [9, 10] ∧
    ((staleMoots cancelling staleHead).2.filter (·.kind == EffectMoot)).map (·.moot.episode) = [9] ∧
    (phantomMerge cancelling staleHead).2 = phantom cancelling (owedAt 1 "auditor" "x" "b") ∧
    (phantomMerge readsRunning failedHead).2 = phantom readsRunning xOwed := by
  refine ⟨by decide +kernel, by decide +kernel, ?_, ?_⟩
  · simp only [phantomMerge, and_self, ↓reduceIte]
  · have hn : ¬ (readsRunning = cancelling ∧ failedHead = staleHead) := by decide +kernel
    simp only [phantomMerge, hn, and_self, ↓reduceIte]

/-- No cause answers for a step moot of `o` in `effs` at `e`: no owe, held start or join of `o`'s task among `effs`, no
take-merge or merge into the issue base, no `head_failed` at `o`'s task's current head, no run end. -/
theorem no_cause {s : State} {e : Event} {effs : List Effect} {f : Effect} {o : Owed}
    (hown : ∀ g ∈ effs, ¬ ((g.kind = EffectOweTask ∨ g.kind = EffectAwaitAgent) ∨ g.kind = EffectJoin ∨
      g.kind = EffectTakeMerge))
    (hpull : (EventPull s e).state ≠ PullRequestMerged) (hhf : ¬ HeadFailedAt s e o.task)
    (hby : f.moot.by_ = Core.EntrySuperseded)
    (hc : f.moot.by_ = Core.EntrySuperseded ∧
       ((∃ g ∈ effs, (g.kind = EffectOweTask ∨ g.kind = EffectAwaitAgent) ∧ g.owe.task = o.task ∧
           g.owe.place = o.place ∧ g.owe.role = o.role ∧
           (g.kind = EffectAwaitAgent → MergeEntered s e o.task o.place) ∨
         g.kind = EffectJoin ∧ g.join.task = o.task) ∨
        MergeTakeCause effs o ∧ MergeEntered s e o.task o.place ∨
        MergeBaseCause s e o ∧ MergeEntered s e o.task o.place ∨
        HeadFailedAt s e o.task) ∨
     f.moot.by_ = Core.RunEnd ∧ RunEnded e effs o) : False := by
  rcases hc with ⟨-, ⟨g, hg, hk⟩ | ⟨⟨g, hg, hk, -, -, -⟩, -⟩ | ⟨hbase, -⟩ | h⟩ | ⟨h1, -⟩
  · exact hown g hg ((hk.imp (fun h => h.1) (fun h => h.1)).imp id Or.inl)
  · exact hown g hg (Or.inr (Or.inr hk))
  · exact hpull hbase.1
  · exact hhf h
  · rw [hby] at h1; exact absurd h1 (by decide)

theorem refutes_other : ¬ MootOnlyAtWithdrawal mootsOther := by
  intro h
  have hf : mootOf twoOwed.issue Core.EntrySuperseded zOwed ∈ (mootsOther twoOwed failedHead).2 := by
    decide +kernel
  obtain ⟨-, ⟨o, ho, hm, hc⟩ | ⟨hs, -⟩⟩ := h twoOwed failedHead _ hf (by decide)
  · have hep : o.effect = 10 := (congrArg Core.Moot.episode hm).symm
    have hown : ∀ g ∈ (mootsOther twoOwed failedHead).2, ¬ ((g.kind = EffectOweTask ∨ g.kind = EffectAwaitAgent) ∨
        g.kind = EffectJoin ∨ g.kind = EffectTakeMerge) := by decide +kernel
    have hnoOwe : ∀ g ∈ (mootsOther twoOwed failedHead).2, ¬ (g.kind = EffectOweTask ∨ g.kind = EffectOweEntry) := by
      decide +kernel
    have hoz : o = zOwed := by
      rcases ho with ho | ⟨g, hg, hk, -⟩
      · have hall : ∀ x ∈ twoOwed.owed, x.effect = 10 → x = zOwed := by decide +kernel
        exact hall o ho hep
      · exact absurd hk (hnoOwe g hg)
    subst hoz
    refine no_cause hown (by decide +kernel) ?_ rfl hc
    unfold HeadFailedAt C5Frames.HeadFailedCurrent
    decide +kernel
  · exact absurd hs (by decide)

theorem refutes_stale : ¬ MootOnlyAtWithdrawal staleMoots := by
  intro h
  have hf : mootOf cancelling.issue Core.EntrySuperseded (owedAt 1 "auditor" "x" "b") ∈
      (staleMoots cancelling staleHead).2 := by
    decide +kernel
  obtain ⟨-, ⟨o, ho, hm, hc⟩ | ⟨hs, -⟩⟩ := h cancelling staleHead _ hf (by decide)
  · have hown : ∀ g ∈ (staleMoots cancelling staleHead).2, ¬ ((g.kind = EffectOweTask ∨ g.kind = EffectAwaitAgent) ∨
        g.kind = EffectJoin ∨ g.kind = EffectTakeMerge) := by decide +kernel
    have hnoOwe : ∀ g ∈ (staleMoots cancelling staleHead).2, ¬ (g.kind = EffectOweTask ∨ g.kind = EffectOweEntry) := by
      decide +kernel
    have hob : o ∈ cancelling.owed := by
      rcases ho with ho | ⟨g, hg, hk, -⟩
      · exact ho
      · exact absurd hk (hnoOwe g hg)
    have hall : ∀ x ∈ cancelling.owed, x.task = "b" := by decide +kernel
    refine no_cause hown (by decide +kernel) ?_ rfl hc
    rw [hall o hob]
    unfold HeadFailedAt C5Frames.HeadFailedCurrent
    decide +kernel
  · exact absurd hs (by decide)

/-- A `head_failed` enters only what `HeadFailedEntry` names. -/
theorem not_entered {s : State} {e : Event} {task : String} {place : Int64} (he : e.kind = EventHeadFailed)
    (hn : ¬ C5Frames.HeadFailedEntry s e.headFailed task place) : ¬ C5Frames.EnteredByEvent s e task place := by
  rintro (⟨hk, -⟩ | ⟨hk, -⟩ | ⟨hk, -⟩ | ⟨hk, -⟩ | ⟨hk, -⟩ | ⟨-, h⟩)
  · rw [he] at hk; exact absurd hk (by decide)
  · rw [he] at hk; exact absurd hk (by decide)
  · rcases hk with hk | ⟨hk, -⟩ <;> rw [he] at hk <;> exact absurd hk (by decide)
  · rw [he] at hk; exact absurd hk (by decide)
  · rw [he] at hk; exact absurd hk (by decide)
  · exact hn h

/-- A step moot of `o` beside a take-merge of it, where the event enters no task there, and no other cause. -/
theorem no_merge_cause {s : State} {e : Event} {effs : List Effect} {f : Effect} {o : Owed}
    (hown : ∀ g ∈ effs, ¬ ((g.kind = EffectOweTask ∨ g.kind = EffectAwaitAgent) ∨ g.kind = EffectJoin))
    (hd : C5Frames.DistinctTasks s) (hent : ¬ C5Frames.EnteredByEvent s e o.task o.place)
    (hpull : (EventPull s e).state ≠ PullRequestMerged) (hhf : ¬ HeadFailedAt s e o.task)
    (hby : f.moot.by_ = Core.EntrySuperseded)
    (hc : f.moot.by_ = Core.EntrySuperseded ∧
       ((∃ g ∈ effs, (g.kind = EffectOweTask ∨ g.kind = EffectAwaitAgent) ∧ g.owe.task = o.task ∧
           g.owe.place = o.place ∧ g.owe.role = o.role ∧
           (g.kind = EffectAwaitAgent → MergeEntered s e o.task o.place) ∨
         g.kind = EffectJoin ∧ g.join.task = o.task) ∨
        MergeTakeCause effs o ∧ MergeEntered s e o.task o.place ∨
        MergeBaseCause s e o ∧ MergeEntered s e o.task o.place ∨
        HeadFailedAt s e o.task) ∨
     f.moot.by_ = Core.RunEnd ∧ RunEnded e effs o) : False := by
  rcases hc with ⟨-, ⟨g, hg, hk⟩ | ⟨-, hme⟩ | ⟨hbase, -⟩ | h⟩ | ⟨h1, -⟩
  · exact hown g hg (hk.imp (fun h => h.1) (fun h => h.1))
  · exact hent (hme hd)
  · exact hpull hbase.1
  · exact hhf h
  · rw [hby] at h1; exact absurd h1 (by decide)

theorem refutes_stale_merge : ¬ MootOnlyAtWithdrawal phantomMerge := by
  intro h
  have hf : (phantom cancelling (owedAt 1 "auditor" "x" "b")).getD 0 default ∈
      (phantomMerge cancelling staleHead).2 := by
    rw [fires.2.2.1]; decide +kernel
  obtain ⟨-, ⟨o, ho, hm, hc⟩ | ⟨hs, -⟩⟩ := h cancelling staleHead _ hf (by decide +kernel)
  · rw [fires.2.2.1] at ho hc
    have hep : o.effect = 9 := (congrArg Core.Moot.episode hm).symm.trans (by decide +kernel)
    have hob : o = owedAt 1 "auditor" "x" "b" := by
      rcases ho with ho | ⟨g, hg, hk, -⟩
      · have hall : ∀ y ∈ cancelling.owed, y.effect = 9 → y = owedAt 1 "auditor" "x" "b" := by decide +kernel
        exact hall o ho hep
      · exact absurd hk ((by decide +kernel : ∀ g' ∈ phantom cancelling (owedAt 1 "auditor" "x" "b"),
          ¬ (g'.kind = EffectOweTask ∨ g'.kind = EffectOweEntry)) g hg)
    subst hob
    refine no_merge_cause (by decide +kernel) (by unfold C5Frames.DistinctTasks; decide +kernel)
      (not_entered rfl (by unfold C5Frames.HeadFailedEntry C5Frames.HeadFailedCurrent; decide +kernel))
      (by decide +kernel) (by unfold HeadFailedAt C5Frames.HeadFailedCurrent; decide +kernel) (by decide +kernel) hc
  · exact absurd hs (by decide +kernel)

theorem refutes_input_merge : ¬ MootOnlyAtWithdrawal phantomMerge := by
  intro h
  have hf : (phantom readsRunning xOwed).getD 0 default ∈ (phantomMerge readsRunning failedHead).2 := by
    rw [fires.2.2.2]; decide +kernel
  obtain ⟨-, ⟨o, ho, hm, hc⟩ | ⟨hs, -⟩⟩ := h readsRunning failedHead _ hf (by decide +kernel)
  · rw [fires.2.2.2] at ho hc
    have hep : o.effect = 10 := (congrArg Core.Moot.episode hm).symm.trans (by decide +kernel)
    have hox : o = xOwed := by
      rcases ho with ho | ⟨g, hg, hk, -⟩
      · have hall : ∀ y ∈ readsRunning.owed, y.effect = 10 → y = xOwed := by decide +kernel
        exact hall o ho hep
      · exact absurd hk ((by decide +kernel : ∀ g' ∈ phantom readsRunning xOwed,
          ¬ (g'.kind = EffectOweTask ∨ g'.kind = EffectOweEntry)) g hg)
    subst hox
    refine no_merge_cause (by decide +kernel) (by unfold C5Frames.DistinctTasks; decide +kernel)
      (not_entered rfl (by unfold C5Frames.HeadFailedEntry C5Frames.HeadFailedCurrent; decide +kernel))
      (by decide +kernel) (by unfold HeadFailedAt C5Frames.HeadFailedCurrent; decide +kernel) (by decide +kernel) hc
  · exact absurd hs (by decide +kernel)

/-- info: 'Workflow.Faults.HeadFailedMoots.unchanged' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms unchanged
/-- info: 'Workflow.Faults.HeadFailedMoots.fires' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms fires
/-- info: 'Workflow.Faults.HeadFailedMoots.no_cause' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms no_cause
/-- info: 'Workflow.Faults.HeadFailedMoots.refutes_other' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes_other
/-- info: 'Workflow.Faults.HeadFailedMoots.refutes_stale' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes_stale
/-- info: 'Workflow.Faults.HeadFailedMoots.not_entered' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms not_entered
/-- info: 'Workflow.Faults.HeadFailedMoots.no_merge_cause' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms no_merge_cause
/--
info: 'Workflow.Faults.HeadFailedMoots.refutes_stale_merge' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms refutes_stale_merge
/--
info: 'Workflow.Faults.HeadFailedMoots.refutes_input_merge' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms refutes_input_merge

end Workflow.Faults.HeadFailedMoots

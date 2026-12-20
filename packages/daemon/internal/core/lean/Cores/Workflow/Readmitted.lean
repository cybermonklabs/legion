import Cores.Workflow.ProofsBase

/-!
# Reading `Workflow.readmitted`: the opening of a generation

INFRA-6532 (PR-9, the re-admission as a workflow-core event). `readmitted` (`Step.lean`, Go's `readmitted`,
`core/workflow/settle.go`) passes once over the owes its load reads, the owes the generations the issue left made
(`corerun/workflowcore/owed.go`, `owedOn`): each owe whose task the state holds running at the owe's place is carried
(`carry_owe`, its episode kept), and every other is withdrawn as run end (`moot`, `run_end`). Nothing else of the state
changes but the effect ids it mints.

`readmitted_eq` is the pass in closed form; the rest read it: what the opening keeps (`readmitted_owed_iff`), the
fields it does not write (`readmitted_state`), and the effects it emits (`mem_readmitted_effects`).
-/

namespace Workflow

/-- The effect `readmitted` emits for the owe `o` of `s`, but for its id: the carry of an owe whose task `s` holds running
at its place, else its withdrawal as run end. -/
def readmitOf (s : State) (o : Owed) : Effect :=
  if carries s o.task o.place then
    { (default : Effect) with
      kind := EffectCarryOwe,
      owe := { (default : Owe) with claim := o.claim, role := o.role, task := o.task, place := o.place,
                                    entry := o.entry } }
  else mootOf s.issue Core.RunEnd o

/-- **The opening in closed form**: the owes whose task the state holds running at their place stay, in their order; one
effect per owe the load read, in that order, each minted the next id (`readmitOf`). -/
theorem readmitted_eq (s : State) (at_ : Core.Time) :
    readmitted s at_ =
      ({ s with owed := s.owed.filter (fun o => carries s o.task o.place),
                lastEffect := lastAfter s.lastEffect s.owed },
       emitted (readmitOf s) s.lastEffect s.owed) := by
  unfold readmitted
  simp only [Id.run_bind]
  generalize hres : (forIn s.owed (({ s, effects := [], «at» := at_ } : Stepping), ([] : List Owed)) _ :
    Id (Stepping × List Owed)) = res
  obtain ⟨h1, h2⟩ : res.run.1 =
        { s := { s with lastEffect := lastAfter s.lastEffect s.owed },
          effects := emitted (readmitOf s) s.lastEffect s.owed, «at» := at_ } ∧
      res.run.2 = s.owed.filter (fun o => carries s o.task o.place) := by
    rw [← hres]
    refine forIn_yield_induct (P := fun done (b : Stepping × List Owed) =>
      b.1 =
        { s := { s with lastEffect := lastAfter s.lastEffect done },
          effects := emitted (readmitOf s) s.lastEffect done, «at» := at_ } ∧
      b.2 = done.filter (fun o => carries s o.task o.place)) _ _ _ ⟨by simp [lastAfter, emitted], by simp⟩ ?_
    rintro done a ⟨b1, b2⟩ ⟨h1, h2⟩
    simp only at h1 h2
    subst h1 h2
    obtain ⟨he, hl⟩ := emitted_append (readmitOf s) s.lastEffect done a
    by_cases hc : carries s a.task a.place = true
    · refine ⟨_, by simp only [hc, Bool.not_true, Bool.false_eq_true, ↓reduceIte]; rfl, ?_⟩
      simp [List.filter_append, hc, he, hl, emit, readmitOf]
    · refine ⟨_, by simp only [hc, Bool.not_false, ↓reduceIte]; rfl, ?_⟩
      simp [List.filter_append, hc, he, hl, emit, readmitOf, mootOf]
  rw [h1, h2]
  by_cases hlen : (s.owed.filter (fun o => carries s o.task o.place)).length = s.owed.length
  · have hall : s.owed.filter (fun o => carries s o.task o.place) = s.owed :=
      List.filter_eq_self.mpr (List.length_filter_eq_length_iff.mp hlen)
    simp only [bne_self_eq_false, Bool.false_eq_true, ↓reduceIte, Id.run_pure, hall]
  · simp only [bne_iff_ne, ne_eq, hlen, not_false_eq_true, ↓reduceIte, Id.run_pure]

/-- The state the opening leaves: its own with only the owes it carries and the last id it minted. -/
theorem readmitted_state (s : State) (at_ : Core.Time) :
    (readmitted s at_).1 = { s with owed := s.owed.filter (fun o => carries s o.task o.place),
                                    lastEffect := lastAfter s.lastEffect s.owed } := by
  rw [readmitted_eq]

/-- **The carried generation**: an owe stays after the opening exactly where it was owed and the state holds its task
running at its place. -/
theorem readmitted_owed_iff (s : State) (at_ : Core.Time) (o : Owed) :
    o ∈ (readmitted s at_).1.owed ↔ o ∈ s.owed ∧ carries s o.task o.place = true := by
  rw [readmitted_state]
  simp only [List.mem_filter]

/-- The opening reads and writes no task. -/
theorem readmitted_tasks (s : State) (at_ : Core.Time) : (readmitted s at_).1.tasks = s.tasks := by
  rw [readmitted_state]

/-- Each effect the opening emits is, but for its id, the carry or the withdrawal of an owe its load read. -/
theorem mem_readmitted_effects {s : State} {at_ : Core.Time} {f : Effect} (h : f ∈ (readmitted s at_).2) :
    ∃ o ∈ s.owed, f = { readmitOf s o with id := f.id } := by
  rw [readmitted_eq] at h
  exact mem_emitted h

/-- Each owe the load read has its effect among the opening's: its carry where the state holds its task running at its
place, its withdrawal as run end otherwise. -/
theorem readmitted_effect_of {s : State} {at_ : Core.Time} {o : Owed} (h : o ∈ s.owed) :
    ∃ f ∈ (readmitted s at_).2, f = { readmitOf s o with id := f.id } := by
  rw [readmitted_eq]
  exact emitted_mem h

/-- An effect of the opening is a carry or a withdrawal as run end. -/
theorem readmitted_kinds {s : State} {at_ : Core.Time} {f : Effect} (h : f ∈ (readmitted s at_).2) :
    f.kind = EffectCarryOwe ∨ f.kind = EffectMoot ∧ f.moot.by_ = Core.RunEnd := by
  obtain ⟨o, -, hf⟩ := mem_readmitted_effects h
  rw [hf]
  unfold readmitOf
  split
  · exact Or.inl rfl
  · exact Or.inr ⟨rfl, rfl⟩

end Workflow

/-- info: 'Workflow.readmitted_eq' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.readmitted_eq
/-- info: 'Workflow.readmitted_owed_iff' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.readmitted_owed_iff

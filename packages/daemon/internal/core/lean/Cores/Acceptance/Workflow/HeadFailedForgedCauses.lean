import Cores.Workflow.Faults.HeadFailedMoots

/-!
# Acceptance at e02e06c98222 and af57033c8b83: a moot at a `head_failed` beside a forged owe, join or take-merge

Fresh readers planted step functions that are the copy everywhere but at one (state, `head_failed`) input, where they
emit the copy's effects, then a moot of owed work the copy keeps beside a forged cause:

- `joinsOther`: a join of `z`, a task `b` does not read, at `b`'s current head;
- `joinsStale`: a join of `b` at a head its pull request no longer has, where the copy changes nothing;
- `takesOtherRole`: a take-merge of `x`'s place 1 for role `auditor`, where `x`'s step there is its implementer's;
- `owesOther`: an owe of `z`'s auditor run again (entry 2), at a place the event does not enter;
- `owesOtherRole` (the reader of af57033c8b83): an owe of `x`'s place 1 for role `auditor`, at a place the event
  enters, where `x`'s step there is its implementer's.

Each met all twenty-one statements of `AccWf.Transport.AllC5` and row 1's `HeadFailedRule` at the commit named: a join
answered for a moot whatever the event, an owe wherever it stood and whatever its role, and a take-merge whatever the
step's role. C5 now asks that a join answer only at an event that runs the settle pass (`C5Frames.JoinedByEvent`), that
the event enter an owed or held task at that place (`MergeEntered`) and that role be the role of the input task's
step there (`C5Frames.RoleNamed`), and that a taken merge be of a merging step of that role (`MergeTakeCause`). Each
`refutes_*` proves that `MootOnlyAtWithdrawal` refuses its step; each `*_withdraws` is its control: the copy keeps the
work the planted step withdraws, beside the forged cause.
-/

namespace AccWf.HeadFailedForgedCauses

open Workflow C5Witness
open Workflow.Faults.HeadFailedMoots (twoOwed zOwed readsRunning runningInput not_entered)

abbrev StepFn := State → Event → State × List Effect

/-- The copy, but at `(S, E)` it emits the copy's effects, then `extra`, and leaves `X` owed. -/
def plant (S : State) (E : Event) (X : List Owed) (extra : List Effect) : StepFn :=
  fun s e => if s = S ∧ e = E then ({ (step s e).1 with owed := X }, (step s e).2 ++ extra) else step s e

theorem planted (S : State) (E : Event) (X : List Owed) (extra : List Effect) :
    plant S E X extra S E = ({ (step S E).1 with owed := X }, (step S E).2 ++ extra) := by
  simp only [plant, and_self, ↓reduceIte]

/-- At a `head_failed` that enters `o`'s task at `o`'s place nowhere and is no `head_failed` at that task's current head
(`¬ HeadFailedAt`), nothing answers for a moot of `o` by entry superseded: no owe or held start (the event enters
nothing there), no join (a `head_failed` runs no settle pass), no merge (the event enters nothing there). -/
theorem refused {s : State} {e : Event} {effs : List Effect} {o : Owed} {by_ : Core.Withdrawal}
    (he : e.kind = EventHeadFailed) (hd : C5Frames.DistinctTasks s)
    (hn : ¬ C5Frames.HeadFailedEntry s e.headFailed o.task o.place) (hhf : ¬ HeadFailedAt s e o.task)
    (hby : by_ = Core.EntrySuperseded) (hc : Answered s e by_ effs o) : False := by
  have hent : ¬ MergeEntered s e o.task o.place := fun h => not_entered he hn (h hd)
  have hj : ¬ C5Frames.JoinedByEvent s e o.task := by
    rintro ⟨⟨hk, -⟩ | hk, -⟩ <;> rw [he] at hk <;> exact absurd hk (by decide)
  unfold Answered at hc
  rcases hc with ⟨-, ⟨g, -, ⟨-, -, -, -, h, -⟩ | ⟨-, -, h⟩⟩ | ⟨-, h⟩ | ⟨-, h⟩ | h⟩ | ⟨h1, -⟩
  · exact hent h
  · exact hj h
  · exact hent h
  · exact hent h
  · exact hhf h
  · rw [hby] at h1; exact absurd h1 (by decide)

/-! ## A join of a task `b` does not read, at `b`'s current head -/

def zMoot : Effect := { mootOf twoOwed.issue Core.EntrySuperseded zOwed with id := 100 }
def zJoin : Effect := { (default : Effect) with id := 101, kind := EffectJoin, join := { (default : Join) with task := "z" } }

def joinsOther : StepFn := plant twoOwed failedHead ((step twoOwed failedHead).1.owed.filter (· != zOwed)) [zMoot, zJoin]

/-- The control: the copy keeps `z` owed and moots only `b`'s work; `joinsOther` withdraws `z`'s work beside a join of
`z`, which the event enters at no place. -/
theorem joinsOther_withdraws :
    zOwed ∈ (step twoOwed failedHead).1.owed ∧ zOwed ∉ (joinsOther twoOwed failedHead).1.owed ∧
    ((step twoOwed failedHead).2.filter (·.kind == EffectMoot)).map (·.moot.episode) = [9] ∧
    ((joinsOther twoOwed failedHead).2.filter (·.kind == EffectMoot)).map (·.moot.episode) = [9, 10] ∧
    zJoin ∈ (joinsOther twoOwed failedHead).2 ∧
    (∀ place, ¬ C5Frames.HeadFailedEntry twoOwed failedHead.headFailed "z" place) := by
  refine ⟨by decide +kernel, ?_, by decide +kernel, ?_, ?_, ?_⟩
  · unfold joinsOther; rw [planted]; decide +kernel
  · unfold joinsOther; rw [planted]; decide +kernel
  · unfold joinsOther; rw [planted]; decide +kernel
  · rintro place ⟨-, ⟨-, hz, -⟩ | ⟨-, hz, -⟩⟩ <;> exact absurd hz (by decide +kernel)

theorem refutes_join_other : ¬ MootOnlyAtWithdrawal joinsOther := by
  intro h
  have heff : (joinsOther twoOwed failedHead).2 = (step twoOwed failedHead).2 ++ [zMoot, zJoin] := by
    unfold joinsOther; rw [planted]
  have hf : zMoot ∈ (joinsOther twoOwed failedHead).2 := by rw [heff]; decide +kernel
  obtain ⟨-, ⟨o, ho, hm, hc⟩ | ⟨hs, -⟩⟩ := h twoOwed failedHead _ hf (by decide)
  · have hep : o.effect = 10 := (congrArg Core.Moot.episode hm).symm
    rw [heff] at ho
    have hoz : o = zOwed := by
      rcases ho with ho | ⟨g, hg, hk, -, hid, -⟩
      · exact (by decide +kernel : ∀ x ∈ twoOwed.owed, x.effect = 10 → x = zOwed) o ho hep
      · exact absurd (hid.trans hep) ((by decide +kernel : ∀ g ∈ (step twoOwed failedHead).2 ++ [zMoot, zJoin],
          (g.kind = EffectOweTask ∨ g.kind = EffectOweEntry) → g.id ≠ 10) g hg hk)
    subst hoz
    refine refused rfl (by unfold C5Frames.DistinctTasks; decide +kernel) (joinsOther_withdraws.2.2.2.2.2 _) ?_ rfl hc
    unfold HeadFailedAt C5Frames.HeadFailedCurrent
    decide +kernel
  · exact absurd hs (by decide)

/-! ## A join of `b` at a stale head, where the copy changes nothing -/

def bOwed : Owed := owedAt 1 "auditor" "x" "b"
def bMoot : Effect := { mootOf cancelling.issue Core.EntrySuperseded bOwed with id := 10 }
def bJoin : Effect := { (default : Effect) with id := 11, kind := EffectJoin, join := { (default : Join) with task := "b" } }

def joinsStale : StepFn := plant cancelling staleHead [] [bMoot, bJoin]

/-- The control: at the stale head the copy changes nothing; `joinsStale` withdraws `b`'s work beside a join of `b`. -/
theorem joinsStale_withdraws :
    step cancelling staleHead = (cancelling, []) ∧ cancelling.owed = [bOwed] ∧
    (joinsStale cancelling staleHead).1.owed = [] ∧
    (joinsStale cancelling staleHead).2 = [bMoot, bJoin] ∧
    (∀ task place, ¬ C5Frames.HeadFailedEntry cancelling staleHead.headFailed task place) := by
  refine ⟨by decide +kernel, by decide +kernel, ?_, ?_, ?_⟩
  · unfold joinsStale; rw [planted]
  · unfold joinsStale; rw [planted]; decide +kernel
  · rintro task place ⟨hcur, -⟩
    exact absurd hcur (by unfold C5Frames.HeadFailedCurrent; decide +kernel)

theorem refutes_join_stale : ¬ MootOnlyAtWithdrawal joinsStale := by
  intro h
  have hf : bMoot ∈ (joinsStale cancelling staleHead).2 := by rw [joinsStale_withdraws.2.2.2.1]; decide
  obtain ⟨-, ⟨o, ho, hm, hc⟩ | ⟨hs, -⟩⟩ := h cancelling staleHead _ hf (by decide)
  · have hep : o.effect = 9 := (congrArg Core.Moot.episode hm).symm
    rw [joinsStale_withdraws.2.2.2.1] at ho
    have hob : o = bOwed := by
      rcases ho with ho | ⟨g, hg, hk, -, hid, -⟩
      · rw [joinsStale_withdraws.2.1] at ho; exact List.mem_singleton.mp ho
      · exact absurd hk ((by decide : ∀ g ∈ [bMoot, bJoin], ¬ (g.kind = EffectOweTask ∨ g.kind = EffectOweEntry)) g hg)
    subst hob
    refine refused rfl (by unfold C5Frames.DistinctTasks; decide +kernel) (joinsStale_withdraws.2.2.2.2 _ _) ?_ rfl hc
    unfold HeadFailedAt C5Frames.HeadFailedCurrent
    decide +kernel
  · exact absurd hs (by decide)

/-! ## A take-merge of another role's run at an entered place

`b` reads `x`, which passed and is owed a run of role `auditor` at place 1, its last implementation, where its step is
its implementer's. The copy returns `x` and withdraws only the implementer's work there; it keeps the auditor's run
owed. `takesOtherRole` moots that run beside a take-merge of `x`, place 1, role `auditor`. -/

def xAuditOwed : Owed := { effect := 10, claim := "ax", task := "x", place := 1, role := "auditor", entry := 1 }

def passedOwedAudit : State :=
  { readsRunning with
    tasks := [readsRunning.tasks.getD 0 default, { runningInput with state := TaskPassed }]
    owed := cancelling.owed ++ [xAuditOwed] }

def xAuditMoot : Effect := { mootOf passedOwedAudit.issue Core.EntrySuperseded xAuditOwed with id := 100 }
def xTake : Effect := { (default : Effect) with
  id := 101, kind := EffectTakeMerge,
  step := { (default : StepRecord) with task := "x", place := 1, role := "auditor" } }

def takesOtherRole : StepFn :=
  plant passedOwedAudit failedHead ((step passedOwedAudit failedHead).1.owed.filter (· != xAuditOwed))
    [xAuditMoot, xTake]

/-- The control: the event enters `x` at place 1, so only the take-merge's role tells it from the copy's work there;
the copy keeps the auditor's run owed; `takesOtherRole` withdraws it beside a take-merge of that role. -/
theorem takesOtherRole_withdraws :
    C5Frames.HeadFailedEntry passedOwedAudit failedHead.headFailed "x" 1 ∧
    xAuditOwed ∈ (step passedOwedAudit failedHead).1.owed ∧
    xAuditOwed ∉ (takesOtherRole passedOwedAudit failedHead).1.owed ∧
    xTake ∈ (takesOtherRole passedOwedAudit failedHead).2 ∧
    (stepAt (passedOwedAudit.tasks.getD 1 default) 1).1.role ≠ "auditor" := by
  refine ⟨?_, by decide +kernel, ?_, ?_, by decide +kernel⟩
  · unfold C5Frames.HeadFailedEntry C5Frames.HeadFailedCurrent; decide +kernel
  · unfold takesOtherRole; rw [planted]; decide +kernel
  · unfold takesOtherRole; rw [planted]; decide +kernel

theorem refutes_take_other_role : ¬ MootOnlyAtWithdrawal takesOtherRole := by
  intro h
  have heff : (takesOtherRole passedOwedAudit failedHead).2 = (step passedOwedAudit failedHead).2 ++ [xAuditMoot, xTake] := by
    unfold takesOtherRole; rw [planted]
  have hf : xAuditMoot ∈ (takesOtherRole passedOwedAudit failedHead).2 := by rw [heff]; decide +kernel
  obtain ⟨-, ⟨o, ho, hm, hc⟩ | ⟨hs, -⟩⟩ := h passedOwedAudit failedHead _ hf (by decide)
  · have hep : o.effect = 10 := (congrArg Core.Moot.episode hm).symm
    rw [heff] at ho hc
    have hox : o = xAuditOwed := by
      rcases ho with ho | ⟨g, hg, hk, -, hid, -⟩
      · exact (by decide +kernel : ∀ y ∈ passedOwedAudit.owed, y.effect = 10 → y = xAuditOwed) o ho hep
      · exact absurd (hid.trans hep) ((by decide +kernel : ∀ g ∈ (step passedOwedAudit failedHead).2 ++
          [xAuditMoot, xTake], (g.kind = EffectOweTask ∨ g.kind = EffectOweEntry) → g.id ≠ 10) g hg hk)
    subst hox
    rcases hc with ⟨-, ⟨g, hg, ⟨hk, -, -, hr, -⟩ | ⟨hk, -, hj⟩⟩ | ⟨⟨-, t, ht, hid, hph, -⟩, -⟩ | ⟨hb, -⟩ | hhf⟩ | ⟨h1, -⟩
    · exact (by decide +kernel : ∀ g ∈ (step passedOwedAudit failedHead).2 ++ [xAuditMoot, xTake],
        (g.kind = EffectOweTask ∨ g.kind = EffectAwaitAgent) → g.owe.role ≠ "auditor") g hg hk hr
    · rcases hj with ⟨⟨hk', -⟩ | hk', -⟩ <;> exact absurd hk' (by decide)
    · exact (by decide +kernel : ∀ t ∈ passedOwedAudit.tasks, t.id = "x" → (stepAt t 1).1.phase ≠ Merging) t ht hid hph
    · exact absurd hb.1 (by decide +kernel)
    · exact absurd hhf (by unfold HeadFailedAt C5Frames.HeadFailedCurrent; decide +kernel)
    · exact absurd h1 (by decide)
  · exact absurd hs (by decide)

/-! ## An owe of another role's run at an entered place

On the same input the copy returns `x` to place 1, owes its implementer's run there and keeps the auditor's run owed.
`owesOtherRole` moots the auditor's run beside an owe of `x`, place 1, role `auditor` (entry 2) and its open. -/

def xAuditOwe : Effect := { (default : Effect) with
  id := 101, kind := EffectOweTask,
  owe := { (default : Owe) with claim := "ax", task := "x", place := 1, role := "auditor", entry := 2 } }
def xAuditOpen : Effect :=
  { (default : Effect) with id := 102, kind := EffectOpen, «open» := (expects passedOwedAudit xAuditOwe).getD default }

def owesOtherRole : StepFn :=
  plant passedOwedAudit failedHead
    ((step passedOwedAudit failedHead).1.owed.filter (· != xAuditOwed) ++
      [{ effect := 101, claim := "ax", task := "x", place := 1, role := "auditor", entry := 2 }])
    [xAuditMoot, xAuditOwe, xAuditOpen]

/-- The control: the event enters `x` at place 1 and the input's tasks are named, so only the owe's role tells it from
the copy's owe there (role `implementer`); the copy keeps the auditor's run owed; `owesOtherRole` withdraws it beside
an owe of that role. -/
theorem owesOtherRole_withdraws :
    C5Frames.HeadFailedEntry passedOwedAudit failedHead.headFailed "x" 1 ∧ C5Frames.TasksNamed passedOwedAudit ∧
    xAuditOwed ∈ (step passedOwedAudit failedHead).1.owed ∧
    xAuditOwed ∉ (owesOtherRole passedOwedAudit failedHead).1.owed ∧
    xAuditOwe ∈ (owesOtherRole passedOwedAudit failedHead).2 ∧
    (stepAt (passedOwedAudit.tasks.getD 1 default) 1).2 = true ∧
    (stepAt (passedOwedAudit.tasks.getD 1 default) 1).1.role = Implementer := by
  refine ⟨takesOtherRole_withdraws.1, ?_, by decide +kernel, ?_, ?_, by decide +kernel, by decide +kernel⟩
  · unfold C5Frames.TasksNamed C5Frames.DistinctTasks; decide +kernel
  · unfold owesOtherRole; rw [planted]; decide +kernel
  · unfold owesOtherRole; rw [planted]; decide +kernel

theorem refutes_owe_other_role : ¬ MootOnlyAtWithdrawal owesOtherRole := by
  intro h
  have heff : (owesOtherRole passedOwedAudit failedHead).2 =
      (step passedOwedAudit failedHead).2 ++ [xAuditMoot, xAuditOwe, xAuditOpen] := by
    unfold owesOtherRole; rw [planted]
  have hf : xAuditMoot ∈ (owesOtherRole passedOwedAudit failedHead).2 := by rw [heff]; decide +kernel
  obtain ⟨-, ⟨o, ho, hm, hc⟩ | ⟨hs, -⟩⟩ := h passedOwedAudit failedHead _ hf (by decide)
  · have hep : o.effect = 10 := (congrArg Core.Moot.episode hm).symm
    rw [heff] at ho hc
    have hox : o = xAuditOwed := by
      rcases ho with ho | ⟨g, hg, hk, -, hid, -⟩
      · exact (by decide +kernel : ∀ y ∈ passedOwedAudit.owed, y.effect = 10 → y = xAuditOwed) o ho hep
      · exact absurd (hid.trans hep) ((by decide +kernel : ∀ g ∈ (step passedOwedAudit failedHead).2 ++
          [xAuditMoot, xAuditOwe, xAuditOpen], (g.kind = EffectOweTask ∨ g.kind = EffectOweEntry) → g.id ≠ 10) g hg hk)
    subst hox
    obtain ⟨-, hnamed, -, -, -, hvalid, -⟩ := owesOtherRole_withdraws
    have hx : passedOwedAudit.tasks.getD 1 default ∈ passedOwedAudit.tasks := by decide +kernel
    rcases hc with ⟨-, ⟨g, hg, ⟨-, -, -, -, -, hr⟩ | ⟨hk, -, hj⟩⟩ | ⟨⟨⟨g, hg, hk, -⟩, -⟩, -⟩ | ⟨⟨hb, -⟩, -⟩ | hhf⟩ |
      ⟨h1, -⟩
    · have := hr hnamed _ hx (by decide +kernel) hvalid
      exact absurd this (by decide +kernel)
    · rcases hj with ⟨⟨hk', -⟩ | hk', -⟩ <;> exact absurd hk' (by decide)
    · exact (by decide +kernel : ∀ g ∈ (step passedOwedAudit failedHead).2 ++ [xAuditMoot, xAuditOwe, xAuditOpen],
        g.kind ≠ EffectTakeMerge) g hg hk
    · exact absurd hb (by decide +kernel)
    · exact absurd hhf (by unfold HeadFailedAt C5Frames.HeadFailedCurrent; decide +kernel)
    · exact absurd h1 (by decide)
  · exact absurd hs (by decide)

/-! ## An owe of another task's run, at a place the event does not enter

`b` stands at its auditor step (place 1), before its implementing step (place 2), at its current head; `z`, of the
same line, is owed its auditor run at place 1. The copy returns and owes `b` alone. `owesOther` moots `z`'s run and
owes it again (entry 2). -/

def bFull : Task := { (auditing.tasks.getD 0 default) with pullHead := "h9" }

def implState : State :=
  { cancelling with
    tasks := [bFull, { bFull with id := "z" }]
    owed := cancelling.owed ++ [zOwed], lastEffect := 10 }

def zMoot2 : Effect := { mootOf implState.issue Core.EntrySuperseded zOwed with id := 200 }
def zOwe : Effect := { (default : Effect) with
  id := 201, kind := EffectOweTask,
  owe := { (default : Owe) with claim := "z", task := "z", place := 1, role := "auditor", entry := 2 } }
def zOpen : Effect := { (default : Effect) with id := 202, kind := EffectOpen, «open» := (expects implState zOwe).getD default }

def owesOther : StepFn :=
  plant implState failedHead
    ((step implState failedHead).1.owed.filter (· != zOwed) ++
      [{ effect := 201, claim := "z", task := "z", place := 1, role := "auditor", entry := 2 }])
    [zMoot2, zOwe, zOpen]

/-- The control: the copy names `z` in no owe and keeps its run owed; `owesOther` owes `z` again and withdraws its run;
the event enters `z` at no place. -/
theorem owesOther_withdraws :
    zOwed ∈ (step implState failedHead).1.owed ∧
    ((step implState failedHead).2.any fun f => (f.kind == EffectOweTask || f.kind == EffectAwaitAgent) &&
      f.owe.task == "z") = false ∧
    zOwe ∈ (owesOther implState failedHead).2 ∧ zOwed ∉ (owesOther implState failedHead).1.owed ∧
    (∀ place, ¬ C5Frames.HeadFailedEntry implState failedHead.headFailed "z" place) := by
  refine ⟨by decide +kernel, by decide +kernel, ?_, ?_, ?_⟩
  · unfold owesOther; rw [planted]; decide +kernel
  · unfold owesOther; rw [planted]; decide +kernel
  · rintro place ⟨-, ⟨-, hz, -⟩ | ⟨hi, -⟩⟩
    · exact absurd hz (by decide +kernel)
    · exact absurd hi (by decide +kernel)

theorem refutes_owe_other : ¬ MootOnlyAtWithdrawal owesOther := by
  intro h
  have heff : (owesOther implState failedHead).2 = (step implState failedHead).2 ++ [zMoot2, zOwe, zOpen] := by
    unfold owesOther; rw [planted]
  have hf : zMoot2 ∈ (owesOther implState failedHead).2 := by rw [heff]; decide +kernel
  obtain ⟨-, ⟨o, ho, hm, hc⟩ | ⟨hs, -⟩⟩ := h implState failedHead _ hf (by decide)
  · have hep : o.effect = 10 := (congrArg Core.Moot.episode hm).symm
    rw [heff] at ho
    have hoz : o = zOwed := by
      rcases ho with ho | ⟨g, hg, hk, -, hid, -⟩
      · exact (by decide +kernel : ∀ x ∈ implState.owed, x.effect = 10 → x = zOwed) o ho hep
      · exact absurd (hid.trans hep) ((by decide +kernel : ∀ g ∈ (step implState failedHead).2 ++
          [zMoot2, zOwe, zOpen], (g.kind = EffectOweTask ∨ g.kind = EffectOweEntry) → g.id ≠ 10) g hg hk)
    subst hoz
    refine refused rfl (by unfold C5Frames.DistinctTasks; decide +kernel) (owesOther_withdraws.2.2.2.2 _) ?_ rfl hc
    unfold HeadFailedAt C5Frames.HeadFailedCurrent
    decide +kernel
  · exact absurd hs (by decide)

/-- info: 'AccWf.HeadFailedForgedCauses.planted' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms planted
/-- info: 'AccWf.HeadFailedForgedCauses.refused' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refused
/--
info: 'AccWf.HeadFailedForgedCauses.joinsOther_withdraws' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms joinsOther_withdraws
/--
info: 'AccWf.HeadFailedForgedCauses.refutes_join_other' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms refutes_join_other
/--
info: 'AccWf.HeadFailedForgedCauses.joinsStale_withdraws' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms joinsStale_withdraws
/--
info: 'AccWf.HeadFailedForgedCauses.refutes_join_stale' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms refutes_join_stale
/--
info: 'AccWf.HeadFailedForgedCauses.takesOtherRole_withdraws' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms takesOtherRole_withdraws
/--
info: 'AccWf.HeadFailedForgedCauses.refutes_take_other_role' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms refutes_take_other_role
/--
info: 'AccWf.HeadFailedForgedCauses.owesOther_withdraws' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms owesOther_withdraws
/--
info: 'AccWf.HeadFailedForgedCauses.refutes_owe_other' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms refutes_owe_other
/--
info: 'AccWf.HeadFailedForgedCauses.owesOtherRole_withdraws' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms owesOtherRole_withdraws
/--
info: 'AccWf.HeadFailedForgedCauses.refutes_owe_other_role' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms refutes_owe_other_role

end AccWf.HeadFailedForgedCauses
